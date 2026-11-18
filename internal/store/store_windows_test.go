package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWindowsDPAPICredentialLifecycle(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(dir)
	must(t, err)
	t.Cleanup(func() {
		if s != nil {
			_ = s.Close()
		}
	})
	const secret = "synthetic-dpapi-secret-凭据\x00\xff"
	record := Record{Kind: "config", ID: "project", Data: json.RawMessage(`{}`), Secret: secret}
	must(t, s.Put(ctx, record))

	var blob []byte
	must(t, s.db.QueryRowContext(ctx, `SELECT secret FROM records WHERE kind = ? AND id = ?`, record.Kind, record.ID).Scan(&blob))
	if len(blob) == 0 || bytes.Contains(blob, []byte(secret)) {
		t.Fatal("credential was not encrypted")
	}
	must(t, s.Close())
	fileData, err := os.ReadFile(filepath.Join(dir, "envdock.db"))
	must(t, err)
	if bytes.Contains(fileData, []byte(secret)) {
		t.Fatal("database contains plaintext credential")
	}
	s, err = Open(dir)
	must(t, err)

	record.Secret, record.KeepSecret = "", true
	must(t, s.Put(ctx, record))
	listed, err := s.List(ctx, record.Kind)
	must(t, err)
	got, err := s.Get(ctx, record.Kind, record.ID)
	must(t, err)
	if len(listed) != 1 || listed[0].Secret != "" || got.Secret != "" {
		t.Fatal("ordinary record reads exposed the credential")
	}
	revealed, err := s.Reveal(ctx, record.Kind, record.ID)
	must(t, err)
	if revealed != secret {
		t.Fatal("DPAPI credential did not survive reopening and metadata update")
	}
	blob[len(blob)-1] ^= 1
	if _, err := unprotectSecret(blob); err == nil {
		t.Fatal("DPAPI accepted modified ciphertext")
	}
	record.Secret = "ambiguous"
	if err := s.Put(ctx, record); err == nil {
		t.Fatal("ambiguous credential update was allowed")
	}
	record.Secret, record.KeepSecret = "replacement", false
	must(t, s.Put(ctx, record))
	revealed, err = s.Reveal(ctx, record.Kind, record.ID)
	must(t, err)
	if revealed != "replacement" {
		t.Fatal("credential replacement failed")
	}
	record.Secret = ""
	must(t, s.Put(ctx, record))
	revealed, err = s.Reveal(ctx, record.Kind, record.ID)
	must(t, err)
	if revealed != "" {
		t.Fatal("credential was not cleared")
	}
}

func TestWindowsBackupRestoresCredentialsAndRollsBackOnConflict(t *testing.T) {
	ctx := context.Background()
	source, destination := openTestStore(t), openTestStore(t)
	const secret = "portable-synthetic-credential-密钥\x00\xff"
	must(t, source.Put(ctx, Record{Kind: "config", ID: "a-new", Data: json.RawMessage(`{"source":true}`), Secret: secret}))
	must(t, source.Put(ctx, Record{Kind: "config", ID: "z-existing", Data: json.RawMessage(`{"source":true}`), Secret: "source-only"}))
	must(t, source.Audit(ctx, Entry{Action: "excluded"}))
	must(t, destination.Put(ctx, Record{Kind: "config", ID: "z-existing", Data: json.RawMessage(`{"destination":true}`), Secret: "destination-only"}))
	path := filepath.Join(t.TempDir(), "portable.envdock")
	must(t, source.Export(ctx, path, "test password"))
	validateCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var inspected int
	if err := destination.RestoreValidated(validateCtx, path, "test password", func(record Record) error {
		inspected++
		if _, err := destination.Get(validateCtx, "config", "a-new"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("validator must run before any database writes, got %v", err)
		}
		if record.ID == "a-new" && record.Secret != secret {
			t.Fatal("validator did not receive the decoded credential")
		}
		if record.ID == "z-existing" {
			return errors.New(record.Secret) // Even a careless callback error must not leak a credential.
		}
		return nil
	}); !errors.Is(err, ErrInvalidBackup) || strings.Contains(err.Error(), "source-only") || inspected != 2 {
		t.Fatalf("expected redacted validation rejection after inspecting both records, got %v", err)
	}
	if _, err := destination.Get(ctx, "config", "a-new"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("validation rejection left partial import: %v", err)
	}
	if err := destination.Restore(ctx, path, "test password"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected collision, got %v", err)
	}
	if _, err := destination.Get(ctx, "config", "a-new"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("conflict left partial import: %v", err)
	}
	existing, err := destination.Get(ctx, "config", "z-existing")
	must(t, err)
	revealed, err := destination.Reveal(ctx, "config", "z-existing")
	must(t, err)
	if string(existing.Data) != `{"destination":true}` || revealed != "destination-only" {
		t.Fatal("restore replaced an existing record on conflict")
	}
	must(t, destination.Delete(ctx, "config", []string{"z-existing"}))
	must(t, destination.Put(ctx, Record{Kind: "other", ID: "z-existing", Data: json.RawMessage(`null`)}))
	must(t, destination.Restore(ctx, path, "test password"))
	revealed, err = destination.Reveal(ctx, "config", "a-new")
	must(t, err)
	if revealed != secret {
		t.Fatal("import did not restore the portable credential")
	}
	logs, err := destination.Logs(ctx, 0, 0)
	must(t, err)
	if len(logs) != 0 {
		t.Fatal("record backup restored audit history")
	}
}
