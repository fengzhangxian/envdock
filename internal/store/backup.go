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
	"io"
	"os"
	"path/filepath"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/scrypt"
)

const (
	backupMagic     = "ENVDCK"
	backupVersion   = 1
	backupSaltSize  = 16
	backupNonceSize = 12
	backupTagSize   = 16
	backupHeaderLen = len(backupMagic) + 1 + backupSaltSize + backupNonceSize
	maxBackupData   = 64 << 20
	maxBackupFile   = backupHeaderLen + maxBackupData + backupTagSize
	maxBackupRows   = 100_000
)

var (
	ErrInvalidBackup = errors.New("invalid EnvDock backup")
	ErrBackupAuth    = errors.New("incorrect backup password or modified backup")
	ErrBackupSize    = errors.New("EnvDock backup exceeds size limits")
	errBackupSize    = ErrBackupSize
)

// RestoreMode controls how RestoreWithMode handles records whose (kind, id)
// already exist in the destination store.
type RestoreMode string

const (
	RestoreStrict    RestoreMode = "strict"
	RestoreSkip      RestoreMode = "skip"
	RestoreOverwrite RestoreMode = "overwrite"
)

// RestoreReport summarizes how many records were added, updated, or skipped.
type RestoreReport struct {
	Added   int `json:"added"`
	Updated int `json:"updated"`
	Skipped int `json:"skipped"`
}

// backupRecord is encrypted as a whole. Encoding the secret as bytes preserves
// its original bytes even when it is not UTF-8.
type backupRecord struct {
	Kind   string          `json:"kind"`
	ID     string          `json:"id"`
	Data   json.RawMessage `json:"data"`
	Secret []byte          `json:"secret,omitempty"`
}

// Export publishes a backup of all records and their credentials in one step,
// without replacing an existing destination. Audit history is excluded.
func (s *Store) Export(ctx context.Context, path, password string) error {
	if path == "" || password == "" {
		return errors.New("backup path and password are required")
	}
	plaintext, err := s.backupData(ctx)
	if err != nil {
		return err
	}
	defer clear(plaintext)
	header := make([]byte, backupHeaderLen)
	copy(header, backupMagic)
	header[len(backupMagic)] = backupVersion
	if _, err := rand.Read(header[len(backupMagic)+1:]); err != nil {
		return err
	}
	aead, err := backupCipher(ctx, password, header)
	if err != nil {
		return err
	}
	ciphertext := aead.Seal(nil, header[len(header)-backupNonceSize:], plaintext, header)
	return writeBackup(ctx, path, header, ciphertext)
}

// backupSnapshotRow holds the record and its still-DPAPI-protected credential.
// Do not populate backupRecord.Secret until the SQLite rows have been closed.
type backupSnapshotRow struct {
	kind, id  string
	data      json.RawMessage
	protected []byte
}

func (s *Store) backupData(ctx context.Context) ([]byte, error) {
	snapshot, err := s.backupSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	return encodeBackupData(ctx, snapshot)
}

func (s *Store) backupSnapshot(ctx context.Context) ([]backupSnapshotRow, error) {
	// One statement fixes the snapshot. Guard oversized rows in SQL so the
	// driver never has to materialize a value we already know cannot fit.
	rows, err := s.db.QueryContext(ctx, `WITH sized AS (
		SELECT kind, id, data, secret,
			octet_length(kind) + octet_length(id) + octet_length(data) + COALESCE(octet_length(secret), 0) AS size
		FROM records
		WHERE kind != ?3
	) SELECT size, CASE WHEN size <= ?1 THEN kind END, CASE WHEN size <= ?1 THEN id END,
		CASE WHEN size <= ?1 THEN data END, CASE WHEN size <= ?1 THEN secret END
		FROM sized ORDER BY sized.kind, sized.id LIMIT ?2`, maxBackupData, maxBackupRows+1, KindSyncConfig)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var snapshot []backupSnapshotRow
	remaining := int64(maxBackupData)
	for rows.Next() {
		var size int64
		var kind, id, data, protected sql.RawBytes
		if err := rows.Scan(&size, &kind, &id, &data, &protected); err != nil {
			return nil, err
		}
		if len(snapshot) == maxBackupRows || size > remaining {
			return nil, errBackupSize
		}
		remaining -= size
		snapshot = append(snapshot, backupSnapshotRow{string(kind), string(id), bytes.Clone(data), bytes.Clone(protected)})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return snapshot, nil
}

func encodeBackupData(ctx context.Context, snapshot []backupSnapshotRow) (plaintext []byte, err error) {
	plaintext = append(plaintext, '[')
	defer func() {
		if err != nil {
			clear(plaintext)
			plaintext = nil
		}
	}()
	for index, row := range snapshot {
		if err := ctx.Err(); err != nil {
			return plaintext, err
		}
		if index > 0 {
			plaintext = append(plaintext, ',')
		}
		encoded, err := encodeBackupRow(row)
		if err != nil {
			return plaintext, err
		}
		if len(encoded) > maxBackupData-len(plaintext)-1 {
			clear(encoded)
			return plaintext, errBackupSize
		}
		plaintext = append(plaintext, encoded...)
		clear(encoded)
	}
	return append(plaintext, ']'), nil
}

func encodeBackupRow(row backupSnapshotRow) ([]byte, error) {
	if !validRecord(row.kind, row.id, row.data) {
		return nil, ErrInvalidRecord
	}
	secret, err := unprotectSecret(row.protected)
	if err != nil {
		return nil, err
	}
	defer clear(secret)
	return json.Marshal(backupRecord{Kind: row.kind, ID: row.id, Data: row.data, Secret: secret})
}

func writeBackup(ctx context.Context, path string, header, ciphertext []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".envdock-backup-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	defer temp.Close()
	if _, err := temp.Write(header); err != nil {
		return err
	}
	if _, err := temp.Write(ciphertext); err != nil {
		return err
	}
	if err := temp.Sync(); err != nil {
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return publishBackup(temp.Name(), path)
}

// Restore validates and authenticates the entire backup before writing. All
// records are inserted together or none are, and existing records are untouched.
func (s *Store) Restore(ctx context.Context, path, password string) error {
	return s.RestoreValidated(ctx, path, password, nil)
}

// RestoreValidated also applies a caller's business validation to each decoded
// record before starting the import. Validators may inspect Secret but must not
// retain or log it. A rejection is reported without exposing validator errors.
func (s *Store) RestoreValidated(ctx context.Context, path, password string, validate func(Record) error) error {
	_, err := s.RestoreWithMode(ctx, path, password, RestoreStrict, validate)
	return err
}

// RestoreWithMode validates, authenticates, and applies a backup atomically
// using the requested conflict policy (strict, skip, or overwrite).
func (s *Store) RestoreWithMode(ctx context.Context, path, password string, mode RestoreMode, validate func(Record) error) (RestoreReport, error) {
	if path == "" || password == "" {
		return RestoreReport{}, errors.New("backup path and password are required")
	}
	if mode == "" {
		mode = RestoreStrict
	}
	switch mode {
	case RestoreStrict, RestoreSkip, RestoreOverwrite:
	default:
		return RestoreReport{}, fmt.Errorf("unsupported restore mode %q", mode)
	}
	records, err := readBackup(ctx, path, password)
	if err != nil {
		return RestoreReport{}, err
	}
	defer clearBackupSecrets(records)
	if validate != nil {
		for index, record := range records {
			if err := ctx.Err(); err != nil {
				return RestoreReport{}, err
			}
			if err := validate(Record{Kind: record.Kind, ID: record.ID, Data: bytes.Clone(record.Data), Secret: string(record.Secret)}); err != nil {
				return RestoreReport{}, fmt.Errorf("%w: validator rejected record %d", ErrInvalidBackup, index+1)
			}
		}
	}
	var report RestoreReport
	err = s.transact(ctx, func(tx *sql.Tx) error {
		report = RestoreReport{}
		for _, record := range records {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := applyBackupRecord(ctx, tx, record, mode, &report); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return RestoreReport{}, err
	}
	return report, nil
}

func readBackup(ctx context.Context, path, password string) ([]backupRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > int64(maxBackupFile) {
		return nil, ErrInvalidBackup
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(maxBackupFile)+1))
	if err != nil {
		return nil, err
	}
	if len(data) < backupHeaderLen+backupTagSize || len(data) > maxBackupFile || string(data[:len(backupMagic)]) != backupMagic {
		return nil, ErrInvalidBackup
	}
	if version := data[len(backupMagic)]; version != backupVersion {
		return nil, fmt.Errorf("%w: unsupported version %d", ErrInvalidBackup, version)
	}
	header := data[:backupHeaderLen]
	aead, err := backupCipher(ctx, password, header)
	if err != nil {
		return nil, err
	}
	plaintext, err := aead.Open(nil, header[len(header)-backupNonceSize:], data[backupHeaderLen:], header)
	if err != nil {
		return nil, ErrBackupAuth
	}
	defer clear(plaintext)
	return decodeBackupRecords(ctx, plaintext)
}

func backupCipher(ctx context.Context, password string, header []byte) (cipher.AEAD, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	passwordBytes := []byte(password)
	defer clear(passwordBytes)
	saltStart := len(backupMagic) + 1
	// V1 uses fixed scrypt parameters (128 MiB), never supplied by the file.
	key, err := scrypt.Key(passwordBytes, header[saltStart:saltStart+backupSaltSize], 1<<17, 8, 1, 32)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func decodeBackupRecords(ctx context.Context, plaintext []byte) (records []backupRecord, err error) {
	if !utf8.Valid(plaintext) {
		return nil, ErrInvalidBackup
	}
	decoder := json.NewDecoder(bytes.NewReader(plaintext))
	if token, err := decoder.Token(); err != nil || token != json.Delim('[') {
		return nil, ErrInvalidBackup
	}
	defer func() {
		if err != nil {
			clearBackupSecrets(records)
			records = nil
		}
	}()
	seen := make(map[[2]string]struct{})
	for decoder.More() {
		if err := ctx.Err(); err != nil {
			return records, err
		}
		if len(records) == maxBackupRows {
			return records, errBackupSize
		}
		record, err := decodeBackupRecord(decoder)
		if err != nil {
			return records, err
		}
		key := [2]string{record.Kind, record.ID}
		if _, exists := seen[key]; exists {
			clear(record.Secret)
			return records, fmt.Errorf("%w: duplicate record", ErrInvalidBackup)
		}
		seen[key] = struct{}{}
		records = append(records, record)
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim(']') {
		return records, ErrInvalidBackup
	}
	if _, err := decoder.Token(); err != io.EOF {
		return records, ErrInvalidBackup
	}
	return records, nil
}

func decodeBackupRecord(decoder *json.Decoder) (backupRecord, error) {
	var record backupRecord
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return backupRecord{}, ErrInvalidBackup
	}
	fields := map[string]any{"kind": &record.Kind, "id": &record.ID, "data": &record.Data, "secret": &record.Secret}
	for decoder.More() {
		token, err := decoder.Token()
		name, ok := token.(string)
		field, known := fields[name]
		if err != nil || !ok || !known || decoder.Decode(field) != nil {
			clear(record.Secret)
			return backupRecord{}, ErrInvalidBackup
		}
		delete(fields, name)
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') || !validRecord(record.Kind, record.ID, record.Data) {
		clear(record.Secret)
		return backupRecord{}, ErrInvalidBackup
	}
	return record, nil
}

func clearBackupSecrets(records []backupRecord) {
	for _, record := range records {
		clear(record.Secret)
	}
}

func applyBackupRecord(ctx context.Context, tx *sql.Tx, record backupRecord, mode RestoreMode, report *RestoreReport) error {
	ciphertext, err := protectSecret(record.Secret)
	if err != nil {
		return err
	}
	nowMs := time.Now().UnixMilli()
	if mode == RestoreOverwrite {
		var exists int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM records WHERE kind = ? AND id = ?`, record.Kind, record.ID).Scan(&exists)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		existed := err == nil
		if _, err := tx.ExecContext(ctx, `INSERT INTO records (kind, id, data, secret) VALUES (?, ?, ?, ?)
			ON CONFLICT(kind, id) DO UPDATE SET data = excluded.data, secret = excluded.secret`,
			record.Kind, record.ID, []byte(record.Data), ciphertext); err != nil {
			return err
		}
		if err := upsertSyncMeta(ctx, tx, record.Kind, record.ID, nowMs, 0); err != nil {
			return err
		}
		if existed {
			report.Updated++
		} else {
			report.Added++
		}
		return nil
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO records (kind, id, data, secret) VALUES (?, ?, ?, ?)
		ON CONFLICT(kind, id) DO NOTHING`, record.Kind, record.ID, []byte(record.Data), ciphertext)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		if mode == RestoreSkip {
			report.Skipped++
			return nil
		}
		return fmt.Errorf("%w (%s)", ErrConflict, record.Kind)
	}
	if err := upsertSyncMeta(ctx, tx, record.Kind, record.ID, nowMs, 0); err != nil {
		return err
	}
	report.Added++
	return nil
}
