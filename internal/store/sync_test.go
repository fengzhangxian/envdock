package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestSyncMetaAndBatch(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	if err := s.Put(ctx, Record{Kind: "config", ID: "c1", Data: json.RawMessage(`{"id":"c1"}`), Secret: "top-secret"}); err != nil {
		t.Fatalf("Put c1: %v", err)
	}
	if err := s.Put(ctx, Record{Kind: KindSyncConfig, ID: "webdav", Data: json.RawMessage(`{"url":"https://dav.example"}`), Secret: "dav-pass"}); err != nil {
		t.Fatalf("Put sync_config: %v", err)
	}

	// Offline backup export must exclude KindSyncConfig.
	backupPath := filepath.Join(t.TempDir(), "out.envdock")
	if err := s.Export(ctx, backupPath, "backup-password-123"); err != nil {
		t.Fatalf("Export: %v", err)
	}
	s2, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open s2: %v", err)
	}
	defer s2.Close()
	if err := s2.Restore(ctx, backupPath, "backup-password-123"); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if _, err := s2.Get(ctx, KindSyncConfig, "webdav"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected KindSyncConfig excluded from backup, got err=%v", err)
	}
	if _, err := s2.Get(ctx, "config", "c1"); err != nil {
		t.Fatalf("expected c1 restored: %v", err)
	}

	// ListWithSecrets should return decrypted secret and non-zero updatedAt.
	recs, err := s.ListWithSecrets(ctx, "config")
	if err != nil {
		t.Fatalf("ListWithSecrets: %v", err)
	}
	defer ClearSyncRecords(recs)
	if len(recs) != 1 || string(recs[0].Secret) != "top-secret" || recs[0].UpdatedAt <= 0 {
		t.Fatalf("unexpected sync records: %+v", recs)
	}

	// Delete should create tombstone in sync_record_meta.
	if err := s.Delete(ctx, "config", []string{"c1"}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	metas, err := s.ListMeta(ctx, "config")
	if err != nil {
		t.Fatalf("ListMeta: %v", err)
	}
	if len(metas) != 1 || metas[0].ID != "c1" || metas[0].DeletedAt <= 0 {
		t.Fatalf("expected deletion tombstone for c1, got %+v", metas)
	}

	// ApplySyncBatch preserves remote timestamps accurately.
	remoteTS := int64(1700000123456)
	delTS := int64(1700000223456)
	err = s.ApplySyncBatch(ctx, "config",
		[]SyncRecord{{Kind: "config", ID: "c2", Data: json.RawMessage(`{"id":"c2"}`), Secret: []byte("sec2"), UpdatedAt: remoteTS}},
		[]RecordMeta{{Kind: "config", ID: "c3", DeletedAt: delTS}},
	)
	if err != nil {
		t.Fatalf("ApplySyncBatch: %v", err)
	}
	recs2, err := s.ListWithSecrets(ctx, "config")
	if err != nil {
		t.Fatalf("ListWithSecrets after batch: %v", err)
	}
	defer ClearSyncRecords(recs2)
	if len(recs2) != 1 || recs2[0].ID != "c2" || recs2[0].UpdatedAt != remoteTS || string(recs2[0].Secret) != "sec2" {
		t.Fatalf("unexpected records after batch: %+v", recs2)
	}
	metas2, err := s.ListMeta(ctx, "config")
	if err != nil {
		t.Fatalf("ListMeta after batch: %v", err)
	}
	foundC3 := false
	for _, m := range metas2 {
		if m.ID == "c3" && m.DeletedAt == delTS {
			foundC3 = true
		}
	}
	if !foundC3 {
		t.Fatalf("expected c3 tombstone with ts=%d, got %+v", delTS, metas2)
	}

	// PruneSyncTombstones removes old tombstones only.
	if err := s.PruneSyncTombstones(ctx, "config", time.Now().UnixMilli()-1000); err != nil {
		t.Fatalf("PruneSyncTombstones: %v", err)
	}
	metas3, err := s.ListMeta(ctx, "config")
	if err != nil {
		t.Fatalf("ListMeta after prune: %v", err)
	}
	for _, m := range metas3 {
		if m.ID == "c3" {
			t.Fatalf("expected old c3 tombstone to be pruned")
		}
	}
}

func TestSyncCipherSessionRoundTrip(t *testing.T) {
	ctx := context.Background()
	enc, err := NewSyncCipherSession("strong-sync-passphrase")
	if err != nil {
		t.Fatalf("NewSyncCipherSession: %v", err)
	}
	defer enc.Clear()

	plain1 := []byte(`{"scope":"config","items":[{"id":"1"}]}`)
	blob1, err := enc.Seal(ctx, plain1)
	if err != nil {
		t.Fatalf("Seal 1: %v", err)
	}
	blob2, err := enc.Seal(ctx, plain1)
	if err != nil {
		t.Fatalf("Seal 2: %v", err)
	}
	if bytes.Equal(blob1, blob2) {
		t.Fatalf("expected distinct nonces for repeated seals")
	}

	// Fresh session decrypts both blobs independently.
	dec, err := NewSyncCipherSession("strong-sync-passphrase")
	if err != nil {
		t.Fatalf("NewSyncCipherSession dec: %v", err)
	}
	defer dec.Clear()
	got1, err := dec.Open(ctx, blob1)
	if err != nil || !bytes.Equal(got1, plain1) {
		t.Fatalf("Open 1 failed: err=%v got=%q", err, got1)
	}
	got2, err := dec.Open(ctx, blob2)
	if err != nil || !bytes.Equal(got2, plain1) {
		t.Fatalf("Open 2 failed: err=%v got=%q", err, got2)
	}

	// Wrong password fails with ErrBackupAuth.
	wrong, _ := NewSyncCipherSession("wrong-sync-passphrase")
	defer wrong.Clear()
	if _, err := wrong.Open(ctx, blob1); !errors.Is(err, ErrBackupAuth) {
		t.Fatalf("expected ErrBackupAuth for wrong password, got %v", err)
	}

	// Tampered header or payload fails authentication.
	tampered := bytes.Clone(blob1)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := dec.Open(ctx, tampered); !errors.Is(err, ErrBackupAuth) {
		t.Fatalf("expected ErrBackupAuth for tampered ciphertext, got %v", err)
	}
}

func TestV2ToV3SyncMetaMigration(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "envdock.db")

	// Construct a realistic v2 SQLite database before opening with v3 Store.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, schema+auditPolicySchema); err != nil {
		rawDB.Close()
		t.Fatalf("init v2 schema: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO audit_policy (id, days, max_entries, entry_count) VALUES (1, 30, 10000, 0)`); err != nil {
		rawDB.Close()
		t.Fatalf("insert audit_policy: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO records (kind, id, data, secret) VALUES ('favorite', 'f1', '{"id":"f1"}', NULL)`); err != nil {
		rawDB.Close()
		t.Fatalf("insert v2 record: %v", err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close v2 db: %v", err)
	}

	// Opening with current Store must migrate cleanly to v3 and backfill sync_record_meta.
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open v2 db: %v", err)
	}
	defer s.Close()
	metas, err := s.ListMeta(ctx, "favorite")
	if err != nil {
		t.Fatalf("ListMeta after v2->v3 migration: %v", err)
	}
	if len(metas) != 1 || metas[0].ID != "f1" || metas[0].UpdatedAt != 0 || metas[0].DeletedAt != 0 {
		t.Fatalf("unexpected migrated sync meta: %+v", metas)
	}
}
