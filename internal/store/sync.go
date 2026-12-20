package store

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"golang.org/x/crypto/scrypt"
)

// KindSyncConfig stores local-only sync configuration and credentials (excluded
// from offline .envdock backup exports).
const KindSyncConfig = "sync_config"

const (
	syncEnvelopeMagic   = "ENVDSY"
	syncEnvelopeVersion = 1
	syncSaltSize        = 16
	syncNonceSize       = 12
	syncTagSize         = 16
	syncHeaderLen       = len(syncEnvelopeMagic) + 1 + syncSaltSize + syncNonceSize
	maxSyncPlaintext    = 64 << 20
	maxSyncBlob         = syncHeaderLen + maxSyncPlaintext + syncTagSize
)

// RecordMeta tracks the last local modification or deletion timestamp (Unix ms)
// for a record, enabling accurate bidirectional sync and tombstone propagation.
type RecordMeta struct {
	Kind      string
	ID        string
	UpdatedAt int64
	DeletedAt int64
}

// SyncRecord is an in-memory decrypted snapshot of a store record with its
// modification timestamp for synchronization. Callers must clear Secret bytes
// or discard after use and never log them.
type SyncRecord struct {
	Kind      string
	ID        string
	Data      json.RawMessage
	Secret    []byte
	UpdatedAt int64
	DeletedAt int64
}

func upsertSyncMeta(ctx context.Context, writer recordWriter, kind, id string, updatedAt, deletedAt int64) error {
	_, err := writer.ExecContext(ctx, `INSERT INTO sync_record_meta (kind, id, updated_at, deleted_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(kind, id) DO UPDATE SET updated_at = excluded.updated_at, deleted_at = excluded.deleted_at`,
		kind, id, updatedAt, deletedAt)
	return err
}

// ListWithSecrets returns all live records of kind together with their
// decrypted secrets and sync timestamps. Secrets are only decrypted after the
// SQLite cursor is closed.
func (s *Store) ListWithSecrets(ctx context.Context, kind string) ([]SyncRecord, error) {
	rows, err := s.readerDB().QueryContext(ctx, `SELECT r.id, r.data, r.secret, COALESCE(m.updated_at, 0)
		FROM records r
		LEFT JOIN sync_record_meta m ON m.kind = r.kind AND m.id = r.id
		WHERE r.kind = ?
		ORDER BY r.id`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type rawRow struct {
		id        string
		data      json.RawMessage
		protected []byte
		updatedAt int64
	}
	var raw []rawRow
	for rows.Next() {
		var id string
		var data, protected sql.RawBytes
		var updatedAt int64
		if err := rows.Scan(&id, &data, &protected, &updatedAt); err != nil {
			return nil, err
		}
		raw = append(raw, rawRow{
			id:        id,
			data:      bytes.Clone(data),
			protected: bytes.Clone(protected),
			updatedAt: updatedAt,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()

	out := make([]SyncRecord, 0, len(raw))
	for _, item := range raw {
		if err := ctx.Err(); err != nil {
			ClearSyncRecords(out)
			return nil, err
		}
		secret, err := unprotectSecret(item.protected)
		if err != nil {
			ClearSyncRecords(out)
			return nil, err
		}
		out = append(out, SyncRecord{
			Kind:      kind,
			ID:        item.id,
			Data:      item.data,
			Secret:    secret,
			UpdatedAt: item.updatedAt,
		})
	}
	return out, nil
}

// ClearSyncRecords wipes decrypted secret buffers in place.
func ClearSyncRecords(records []SyncRecord) {
	for i := range records {
		clear(records[i].Secret)
		records[i].Secret = nil
	}
}

// ListMeta returns all sync metadata rows (including deletion tombstones) for kind.
func (s *Store) ListMeta(ctx context.Context, kind string) ([]RecordMeta, error) {
	rows, err := s.readerDB().QueryContext(ctx, `SELECT id, updated_at, deleted_at
		FROM sync_record_meta
		WHERE kind = ?
		ORDER BY id`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RecordMeta, 0)
	for rows.Next() {
		m := RecordMeta{Kind: kind}
		if err := rows.Scan(&m.ID, &m.UpdatedAt, &m.DeletedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// ApplySyncBatch atomically writes merged upserts and deletes for a single kind,
// preserving exact remote timestamps in sync_record_meta so subsequent syncs
// do not treat pulled records as freshly modified locally.
func (s *Store) ApplySyncBatch(ctx context.Context, kind string, upserts []SyncRecord, deletes []RecordMeta) error {
	if len(upserts) == 0 && len(deletes) == 0 {
		return nil
	}
	nowMs := time.Now().UnixMilli()
	return s.transact(ctx, func(tx *sql.Tx) error {
		for _, rec := range upserts {
			if err := ctx.Err(); err != nil {
				return err
			}
			if rec.Kind == "" {
				rec.Kind = kind
			}
			if rec.Kind != kind || !validRecord(rec.Kind, rec.ID, rec.Data) {
				return ErrInvalidRecord
			}
			ciphertext, err := protectSecret(rec.Secret)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO records (kind, id, data, secret) VALUES (?, ?, ?, ?)
				ON CONFLICT(kind, id) DO UPDATE SET data = excluded.data, secret = excluded.secret`,
				rec.Kind, rec.ID, []byte(rec.Data), ciphertext); err != nil {
				return err
			}
			ts := rec.UpdatedAt
			if ts <= 0 {
				ts = nowMs
			}
			if err := upsertSyncMeta(ctx, tx, rec.Kind, rec.ID, ts, 0); err != nil {
				return err
			}
		}
		for _, del := range deletes {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !validKey(del.ID) {
				return ErrInvalidRecord
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM records WHERE kind = ? AND id = ?`, kind, del.ID); err != nil {
				return err
			}
			ts := del.DeletedAt
			if ts <= 0 {
				ts = nowMs
			}
			if err := upsertSyncMeta(ctx, tx, kind, del.ID, ts, ts); err != nil {
				return err
			}
		}
		return nil
	})
}

// PruneSyncTombstones deletes tombstones older than olderThanMs whose records
// are no longer present in records.
func (s *Store) PruneSyncTombstones(ctx context.Context, kind string, olderThanMs int64) error {
	if olderThanMs <= 0 {
		return nil
	}
	return s.transactNoSeq(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM sync_record_meta
			WHERE kind = ? AND deleted_at > 0 AND deleted_at < ?
			AND NOT EXISTS (SELECT 1 FROM records r WHERE r.kind = sync_record_meta.kind AND r.id = sync_record_meta.id)`,
			kind, olderThanMs)
		return err
	})
}

// SyncCipherSession encrypts and decrypts WebDAV sync blobs using AES-256-GCM
// with scrypt key derivation. Derived keys are cached per 16-byte salt within a
// single sync run (so syncing multiple scopes performs scrypt only once) and
// wiped when Clear is called. Every sealed blob still uses a fresh random nonce
// and carries its own header so each file can be decrypted independently.
type SyncCipherSession struct {
	password      []byte
	preferredSalt [syncSaltSize]byte
	hasSalt       bool
	keys          map[[syncSaltSize]byte][]byte
}

func NewSyncCipherSession(password string) (*SyncCipherSession, error) {
	if password == "" {
		return nil, errors.New("同步加密密码不能为空")
	}
	return &SyncCipherSession{
		password: []byte(password),
		keys:     make(map[[syncSaltSize]byte][]byte),
	}, nil
}

// Clear wipes password and all derived keys from memory.
func (c *SyncCipherSession) Clear() {
	if c == nil {
		return
	}
	clear(c.password)
	c.password = nil
	for k, v := range c.keys {
		clear(v)
		delete(c.keys, k)
	}
}

func (c *SyncCipherSession) aeadForSalt(ctx context.Context, salt [syncSaltSize]byte) (cipher.AEAD, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key, ok := c.keys[salt]
	if !ok {
		if len(c.password) == 0 {
			return nil, errors.New("同步加密会话已清除")
		}
		derived, err := scrypt.Key(c.password, salt[:], 1<<17, 8, 1, 32)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			clear(derived)
			return nil, err
		}
		c.keys[salt] = derived
		key = derived
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (c *SyncCipherSession) ensureSalt() ([syncSaltSize]byte, error) {
	if c.hasSalt {
		return c.preferredSalt, nil
	}
	var salt [syncSaltSize]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return salt, err
	}
	c.preferredSalt = salt
	c.hasSalt = true
	return salt, nil
}

// Seal encrypts plaintext into an authenticated ENVDSY v1 binary envelope.
func (c *SyncCipherSession) Seal(ctx context.Context, plaintext []byte) ([]byte, error) {
	if len(plaintext) > maxSyncPlaintext {
		return nil, ErrBackupSize
	}
	salt, err := c.ensureSalt()
	if err != nil {
		return nil, err
	}
	header := make([]byte, syncHeaderLen)
	copy(header, syncEnvelopeMagic)
	header[len(syncEnvelopeMagic)] = syncEnvelopeVersion
	copy(header[len(syncEnvelopeMagic)+1:], salt[:])
	nonceStart := syncHeaderLen - syncNonceSize
	if _, err := rand.Read(header[nonceStart:]); err != nil {
		return nil, err
	}
	aead, err := c.aeadForSalt(ctx, salt)
	if err != nil {
		return nil, err
	}
	out := make([]byte, syncHeaderLen, syncHeaderLen+len(plaintext)+syncTagSize)
	copy(out, header)
	return aead.Seal(out, header[nonceStart:], plaintext, header), nil
}

// Open validates and decrypts an ENVDSY v1 binary envelope.
func (c *SyncCipherSession) Open(ctx context.Context, blob []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(blob) > maxSyncBlob {
		return nil, ErrBackupSize
	}
	if len(blob) < syncHeaderLen+syncTagSize || string(blob[:len(syncEnvelopeMagic)]) != syncEnvelopeMagic {
		return nil, ErrInvalidBackup
	}
	if version := blob[len(syncEnvelopeMagic)]; version != syncEnvelopeVersion {
		return nil, fmt.Errorf("%w: unsupported sync version %d", ErrInvalidBackup, version)
	}
	header := blob[:syncHeaderLen]
	var salt [syncSaltSize]byte
	copy(salt[:], header[len(syncEnvelopeMagic)+1:len(syncEnvelopeMagic)+1+syncSaltSize])
	aead, err := c.aeadForSalt(ctx, salt)
	if err != nil {
		return nil, err
	}
	plaintext, err := aead.Open(nil, header[syncHeaderLen-syncNonceSize:], blob[syncHeaderLen:], header)
	if err != nil {
		return nil, ErrBackupAuth
	}
	if !c.hasSalt {
		c.preferredSalt = salt
		c.hasSalt = true
	}
	return plaintext, nil
}
