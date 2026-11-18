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
	errBackupSize    = errors.New("EnvDock backup exceeds size limits")
)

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

func (s *Store) backupData(ctx context.Context) (plaintext []byte, err error) {
	// A single SQLite statement provides a consistent snapshot.
	rows, err := s.db.QueryContext(ctx, `SELECT kind, id, data, secret FROM records ORDER BY kind, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	plaintext = append(plaintext, '[')
	defer func() {
		if err != nil {
			clear(plaintext)
			plaintext = nil
		}
	}()
	for count := 0; rows.Next(); count++ {
		if count == maxBackupRows {
			return plaintext, errBackupSize
		}
		if count > 0 {
			plaintext = append(plaintext, ',')
		}
		encoded, err := encodeBackupRow(rows)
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
	if err := rows.Err(); err != nil {
		return plaintext, err
	}
	return append(plaintext, ']'), nil
}

func encodeBackupRow(rows *sql.Rows) ([]byte, error) {
	var record backupRecord
	var ciphertext []byte
	if err := rows.Scan(&record.Kind, &record.ID, &record.Data, &ciphertext); err != nil {
		return nil, err
	}
	if !validRecord(record.Kind, record.ID, record.Data) {
		return nil, ErrInvalidRecord
	}
	if len(record.Data) > maxBackupData || len(ciphertext) > maxBackupData {
		return nil, errBackupSize
	}
	var err error
	record.Secret, err = unprotectSecret(ciphertext)
	if err != nil {
		return nil, err
	}
	defer clear(record.Secret)
	return json.Marshal(record)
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
	if path == "" || password == "" {
		return errors.New("backup path and password are required")
	}
	records, err := readBackup(ctx, path, password)
	if err != nil {
		return err
	}
	defer clearBackupSecrets(records)
	if validate != nil {
		for index, record := range records {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := validate(Record{Kind: record.Kind, ID: record.ID, Data: bytes.Clone(record.Data), Secret: string(record.Secret)}); err != nil {
				return fmt.Errorf("%w: validator rejected record %d", ErrInvalidBackup, index+1)
			}
		}
	}
	return s.transact(ctx, func(tx *sql.Tx) error {
		for _, record := range records {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := insertBackupRecord(ctx, tx, record); err != nil {
				return err
			}
		}
		return nil
	})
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

func insertBackupRecord(ctx context.Context, tx *sql.Tx, record backupRecord) error {
	ciphertext, err := protectSecret(record.Secret)
	if err != nil {
		return err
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
		return ErrConflict
	}
	return nil
}
