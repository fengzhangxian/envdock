// Package store persists EnvDock records, credentials and audit entries locally.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound      = sql.ErrNoRows
	ErrConflict      = errors.New("backup record already exists")
	ErrInvalidRecord = errors.New("record requires nonblank kind and ID and valid UTF-8 JSON data")
)

// Record.Data is public metadata. Put credentials only in Secret, never in Data.
// Secret is write-only here; callers must use Reveal to read it.
type Record struct {
	Kind       string          `json:"kind"`
	ID         string          `json:"id"`
	Data       json.RawMessage `json:"data"`
	Secret     string          `json:"secret,omitempty"`
	KeepSecret bool            `json:"keepSecret,omitempty"`
}

type Store struct {
	dir       string
	db        *sql.DB
	readDB    *sql.DB
	auditRead *sql.DB
	writeSeq  atomic.Uint64
}

// WriteSeq returns a monotonically increasing sequence number bumped on every
// committed store write, enabling zero-cost read cache invalidation.
func (s *Store) WriteSeq() uint64 {
	if s == nil {
		return 0
	}
	return s.writeSeq.Load()
}

// Dir returns the absolute data directory backing this store.
func (s *Store) Dir() string {
	if s == nil {
		return ""
	}
	return s.dir
}

const schema = `
CREATE TABLE records (
	kind TEXT NOT NULL,
	id TEXT NOT NULL,
	data BLOB NOT NULL,
	secret BLOB,
	PRIMARY KEY (kind, id)
) WITHOUT ROWID;
CREATE TABLE audit_log (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	at INTEGER NOT NULL,
	action TEXT NOT NULL,
	kind TEXT NOT NULL,
	target_id TEXT NOT NULL,
	result TEXT NOT NULL,
	details BLOB NOT NULL
);
CREATE INDEX audit_log_order ON audit_log(at DESC, id DESC);
PRAGMA user_version = 1;
`

const auditPolicySchema = `
CREATE TABLE audit_policy (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	days INTEGER NOT NULL CHECK (days > 0),
	max_entries INTEGER NOT NULL CHECK (max_entries > 0),
	entry_count INTEGER NOT NULL CHECK (entry_count >= 0)
);
CREATE TRIGGER audit_count_insert AFTER INSERT ON audit_log BEGIN
	UPDATE audit_policy SET entry_count = entry_count + 1 WHERE id = 1;
END;
CREATE TRIGGER audit_count_delete AFTER DELETE ON audit_log BEGIN
	UPDATE audit_policy SET entry_count = entry_count - 1 WHERE id = 1;
END;
PRAGMA user_version = 2;
`

const syncMetaSchema = `
CREATE TABLE sync_record_meta (
	kind TEXT NOT NULL,
	id TEXT NOT NULL,
	updated_at INTEGER NOT NULL,
	deleted_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (kind, id)
) WITHOUT ROWID;
INSERT OR IGNORE INTO sync_record_meta (kind, id, updated_at, deleted_at)
	SELECT kind, id, 0, 0 FROM records;
PRAGMA user_version = 3;
`

// Open creates or opens envdock.db in dir.
func Open(dir string) (*Store, error) {
	if dir == "" {
		return nil, errors.New("store directory is required")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.ToSlash(filepath.Join(dir, "envdock.db"))
	if !strings.HasPrefix(path, "/") {
		path = "/" + path // SQLite file URI for a Windows drive path.
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_pragma=cache_size(-16000)&_pragma=temp_store(MEMORY)&_pragma=mmap_size(67108864)&_txlock=immediate"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	store := &Store{dir: dir, db: db}
	ctx := context.Background()
	if err := store.initialize(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize store: %w", err)
	}
	// WAL allows concurrent readers and audit export snapshots without blocking
	// commits. Keep writes on the existing single, immediate-transaction pool.
	var journal string
	if err := db.QueryRowContext(ctx, `PRAGMA journal_mode = WAL`).Scan(&journal); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("enable store WAL: %w", err)
	}
	if journal != "wal" {
		_ = db.Close()
		return nil, fmt.Errorf("enable store WAL: SQLite returned journal mode %q", journal)
	}
	dsn.RawQuery = "mode=ro&_pragma=busy_timeout(5000)&_pragma=cache_size(-16000)&_pragma=temp_store(MEMORY)&_pragma=mmap_size(67108864)"
	readPool, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	readPool.SetMaxOpenConns(4)
	readPool.SetMaxIdleConns(4)
	store.readDB = readPool

	auditReader, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		_ = readPool.Close()
		_ = db.Close()
		return nil, err
	}
	auditReader.SetMaxOpenConns(1)
	store.auditRead = auditReader
	return store, nil
}

func (s *Store) initialize(ctx context.Context) error {
	return s.transact(ctx, func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
			return err
		}
		switch version {
		case 0:
			if _, err := tx.ExecContext(ctx, schema); err != nil {
				return err
			}
			fallthrough
		case 1:
			if _, err := tx.ExecContext(ctx, auditPolicySchema); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO audit_policy (id, days, max_entries, entry_count)
				VALUES (1, ?, ?, (SELECT COUNT(*) FROM audit_log))`, DefaultAuditDays, DefaultAuditMax); err != nil {
				return err
			}
			fallthrough
		case 2:
			if _, err := tx.ExecContext(ctx, syncMetaSchema); err != nil {
				return err
			}
		case 3:
		default:
			return fmt.Errorf("unsupported store schema version %d", version)
		}
		return prune(ctx, tx, time.Now())
	})
}

func (s *Store) Close() error {
	var readErr error
	if s.readDB != nil {
		readErr = s.readDB.Close()
	}
	return errors.Join(s.auditRead.Close(), readErr, s.db.Close())
}

func (s *Store) readerDB() *sql.DB {
	if s.readDB != nil {
		return s.readDB
	}
	return s.db
}

func (s *Store) transact(ctx context.Context, run func(*sql.Tx) error) error {
	if err := s.transactNoSeq(ctx, run); err != nil {
		return err
	}
	s.writeSeq.Add(1)
	return nil
}

// transactNoSeq commits a transaction without bumping writeSeq. Used for audit
// log inserts and retention prunes so read-only MCP/audit operations never
// invalidate in-memory record caches (configs, favorites, settings, snapshots).
func (s *Store) transactNoSeq(ctx context.Context, run func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := run(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func validKey(value string) bool {
	return utf8.ValidString(value) && strings.TrimSpace(value) != "" && !strings.ContainsRune(value, '\x00')
}

func validRecord(kind, id string, data json.RawMessage) bool {
	return validKey(kind) && validKey(id) && utf8.Valid(data) && json.Valid(data)
}

func (s *Store) List(ctx context.Context, kind string) ([]Record, error) {
	rows, err := s.readerDB().QueryContext(ctx, `SELECT id, data FROM records WHERE kind = ? ORDER BY id`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := make([]Record, 0)
	for rows.Next() {
		record := Record{Kind: kind}
		if err := rows.Scan(&record.ID, &record.Data); err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return records, nil
}

func (s *Store) Get(ctx context.Context, kind, id string) (Record, error) {
	record := Record{Kind: kind, ID: id}
	if err := s.readerDB().QueryRowContext(ctx, `SELECT data FROM records WHERE kind = ? AND id = ?`, kind, id).Scan(&record.Data); err != nil {
		return Record{}, err
	}
	return record, nil
}

// Put upserts by (kind, id). An empty Secret clears the stored credential
// unless KeepSecret is true; a new record with KeepSecret has no credential.
func (s *Store) Put(ctx context.Context, record Record) error {
	return s.transact(ctx, func(tx *sql.Tx) error {
		return putRecord(ctx, tx, record)
	})
}

// PutBatch applies Put semantics to each record in order, atomically.
func (s *Store) PutBatch(ctx context.Context, records []Record) error {
	if len(records) == 0 {
		return nil
	}
	return s.transact(ctx, func(tx *sql.Tx) error {
		for _, record := range records {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := putRecord(ctx, tx, record); err != nil {
				return err
			}
		}
		return nil
	})
}

type recordWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func putRecord(ctx context.Context, writer recordWriter, record Record) error {
	if !validRecord(record.Kind, record.ID, record.Data) {
		return ErrInvalidRecord
	}
	if record.KeepSecret && record.Secret != "" {
		return errors.New("keepSecret and secret are mutually exclusive")
	}
	plaintext := []byte(record.Secret)
	defer clear(plaintext)
	ciphertext, err := protectSecret(plaintext)
	if err != nil {
		return err
	}
	_, err = writer.ExecContext(ctx, `INSERT INTO records (kind, id, data, secret) VALUES (?, ?, ?, ?)
		ON CONFLICT(kind, id) DO UPDATE SET data = excluded.data,
		secret = CASE WHEN ? THEN records.secret ELSE excluded.secret END`,
		record.Kind, record.ID, []byte(record.Data), ciphertext, record.KeepSecret)
	if err != nil {
		return err
	}
	return upsertSyncMeta(ctx, writer, record.Kind, record.ID, time.Now().UnixMilli(), 0)
}

func (s *Store) Reveal(ctx context.Context, kind, id string) (string, error) {
	var ciphertext []byte
	if err := s.readerDB().QueryRowContext(ctx, `SELECT secret FROM records WHERE kind = ? AND id = ?`, kind, id).Scan(&ciphertext); err != nil {
		return "", err
	}
	plaintext, err := unprotectSecret(ciphertext)
	defer clear(plaintext)
	return string(plaintext), err
}

// Delete atomically removes the given IDs. Missing IDs are ignored.
func (s *Store) Delete(ctx context.Context, kind string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	return s.transact(ctx, func(tx *sql.Tx) error {
		nowMs := time.Now().UnixMilli()
		const chunkSize = 200
		for start := 0; start < len(ids); start += chunkSize {
			end := min(start+chunkSize, len(ids))
			chunk := ids[start:end]
			args := make([]any, 0, len(chunk)+1)
			args = append(args, kind)
			var ph strings.Builder
			ph.Grow(len(chunk) * 2)
			for i, id := range chunk {
				if i > 0 {
					ph.WriteByte(',')
				}
				ph.WriteByte('?')
				args = append(args, id)
			}
			// Record deletion tombstones only for records that actually existed.
			existingRows, err := tx.QueryContext(ctx, `SELECT id FROM records WHERE kind = ? AND id IN (`+ph.String()+`)`, args...)
			if err != nil {
				return err
			}
			var existedIDs []string
			for existingRows.Next() {
				var id string
				if err := existingRows.Scan(&id); err != nil {
					existingRows.Close()
					return err
				}
				existedIDs = append(existedIDs, id)
			}
			if err := existingRows.Err(); err != nil {
				existingRows.Close()
				return err
			}
			existingRows.Close()
			if len(existedIDs) == 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM records WHERE kind = ? AND id IN (`+ph.String()+`)`, args...); err != nil {
				return err
			}
			for _, id := range existedIDs {
				if err := upsertSyncMeta(ctx, tx, kind, id, nowMs, nowMs); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
