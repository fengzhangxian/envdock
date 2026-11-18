package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "space # 数据"))
	must(t, err)
	t.Cleanup(func() { must(t, s.Close()) })
	return s
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestRecordCRUD(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	r := Record{Kind: "local", ID: "b", Data: json.RawMessage(`{"label":"before"}`)}
	must(t, s.Put(ctx, r))
	must(t, s.Put(ctx, Record{Kind: "local", ID: "a", Data: json.RawMessage(`null`)}))
	must(t, s.Put(ctx, Record{Kind: "config", ID: "a", Data: json.RawMessage(`true`)}))

	r.Data, r.KeepSecret = json.RawMessage(`{"label":"after"}`), true
	must(t, s.Put(ctx, r))
	got, err := s.Get(ctx, r.Kind, r.ID)
	must(t, err)
	if string(got.Data) != `{"label":"after"}` || got.KeepSecret || got.Secret != "" {
		t.Fatalf("unexpected record: %+v", got)
	}
	rows, err := s.List(ctx, "local")
	must(t, err)
	if len(rows) != 2 || rows[0].ID != "a" || rows[1].ID != "b" {
		t.Fatalf("unexpected listing: %+v", rows)
	}
	must(t, s.Delete(ctx, "local", []string{"a", "b", "missing"}))
	if _, err := s.Get(ctx, "local", "a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected missing record, got %v", err)
	}
	if _, err := s.Reveal(ctx, "local", "a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected missing credential, got %v", err)
	}
	_, err = s.Get(ctx, "config", "a")
	must(t, err)
	if err := s.Put(ctx, Record{Kind: "config", ID: "a", Data: json.RawMessage(`{`)}); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("expected invalid JSON, got %v", err)
	}
	got, err = s.Get(ctx, "config", "a")
	must(t, err)
	if string(got.Data) != `true` {
		t.Fatal("invalid update changed existing data")
	}
}

func TestPutBatchRollsBackThenUpserts(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	original := Record{Kind: "config", ID: "existing", Data: json.RawMessage(`true`)}
	must(t, s.Put(ctx, original))
	update := Record{Kind: "config", ID: "existing", Data: json.RawMessage(`false`), KeepSecret: true}
	added := Record{Kind: "config", ID: "new", Data: json.RawMessage(`null`)}
	bad := Record{Kind: "config", ID: "bad", Data: json.RawMessage(`{`)}
	if err := s.PutBatch(ctx, []Record{update, added, bad}); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("expected invalid record, got %v", err)
	}
	got, err := s.List(ctx, "config")
	must(t, err)
	if len(got) != 1 || string(got[0].Data) != `true` {
		t.Fatalf("failed upsert batch partially modified data: %+v", got)
	}
	must(t, s.PutBatch(ctx, []Record{update, added}))
	got, err = s.List(ctx, "config")
	must(t, err)
	if len(got) != 2 || string(got[0].Data) != `false` || got[1].ID != "new" {
		t.Fatalf("successful upsert batch did not apply all records: %+v", got)
	}
}

func TestDeleteRollsBackOnFailure(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	for _, id := range []string{"a", "b"} {
		must(t, s.Put(ctx, Record{Kind: "local", ID: id, Data: json.RawMessage(`{}`)}))
	}
	_, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_test_delete BEFORE DELETE ON records
		WHEN OLD.id = 'b' BEGIN SELECT RAISE(ABORT, 'test rejection'); END`)
	must(t, err)
	if err := s.Delete(ctx, "local", []string{"a", "b"}); err == nil {
		t.Fatal("expected deletion failure")
	}
	rows, err := s.List(ctx, "local")
	must(t, err)
	if len(rows) != 2 {
		t.Fatalf("partial deletion: %+v", rows)
	}
}

func TestAuditOrderRetentionAndClear(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	must(t, s.Audit(ctx, Entry{Action: "expired", Time: now.AddDate(0, 0, -31)}))
	must(t, s.Audit(ctx, Entry{Action: "outsideCustomRetention", Time: now.AddDate(0, 0, -2)}))
	for _, action := range []string{"create", "edit", "delete"} {
		must(t, s.Audit(ctx, Entry{Action: action, Time: now, TargetID: "test-id", Details: map[string]string{"durationMs": "12"}}))
	}
	logs, err := s.Logs(ctx, 1, 1)
	must(t, err)
	if len(logs) != 1 || logs[0].Action != "edit" || logs[0].ID == 0 || !logs[0].Time.Equal(now) || logs[0].Details["durationMs"] != "12" {
		t.Fatalf("unexpected log page: %+v", logs)
	}
	encoded, err := json.Marshal(logs[0])
	must(t, err)
	if !strings.Contains(string(encoded), `"targetId"`) {
		t.Fatalf("unexpected audit JSON: %s", encoded)
	}
	var count int
	must(t, s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE action = 'expired'`).Scan(&count))
	if count != 0 {
		t.Fatal("expired log was not removed from database")
	}
	must(t, s.Prune(ctx, 1, 10))
	logs, err = s.Logs(ctx, 0, 0)
	must(t, err)
	if len(logs) != 3 {
		t.Fatalf("age prune retained %d logs, expected 3", len(logs))
	}
	must(t, s.Prune(ctx, 0, 2))
	logs, err = s.Logs(ctx, 0, 0)
	must(t, err)
	if len(logs) != 2 || logs[0].Action != "delete" || logs[1].Action != "edit" {
		t.Fatalf("unexpected retained audit logs: %+v", logs)
	}
	must(t, s.ClearLogs(ctx))
	logs, err = s.Logs(ctx, 0, 0)
	must(t, err)
	if len(logs) != 0 {
		t.Fatalf("audit log was not cleared: %+v", logs)
	}
}

func TestAuditEnforcesDefaultCountOnWrite(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	_, err := s.db.ExecContext(ctx, `WITH RECURSIVE seed(n) AS (
		SELECT 1 UNION ALL SELECT n+1 FROM seed WHERE n < ?
	) INSERT INTO audit_log(at,action,kind,target_id,result,details)
		SELECT ?, 'seed','','','', 'null' FROM seed`, DefaultAuditMax, time.Now().UnixMilli())
	must(t, err)
	must(t, s.Audit(ctx, Entry{Action: "newest"}))
	var count, earliestID int
	must(t, s.db.QueryRowContext(ctx, `SELECT COUNT(*), MIN(id) FROM audit_log`).Scan(&count, &earliestID))
	if count != DefaultAuditMax || earliestID != 2 {
		t.Fatalf("default retention retained %d logs starting at ID %d", count, earliestID)
	}
}

func TestCustomAuditRetentionSurvivesWritesAndReopen(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(dir)
	must(t, err)
	t.Cleanup(func() {
		if s != nil {
			_ = s.Close()
		}
	})
	maxEntries := DefaultAuditMax + 1
	older := time.Now().AddDate(0, 0, -35)
	must(t, s.Prune(ctx, 45, maxEntries))
	must(t, s.Audit(ctx, Entry{Action: "older", Time: older}))
	_, err = s.db.ExecContext(ctx, `WITH RECURSIVE seed(n) AS (
		SELECT 1 UNION ALL SELECT n+1 FROM seed WHERE n < ?
	) INSERT INTO audit_log(at,action,kind,target_id,result,details)
		SELECT ?, 'seed','','','', 'null' FROM seed`, DefaultAuditMax-1, time.Now().UnixMilli())
	must(t, err)
	must(t, s.Close())
	s, err = Open(dir)
	must(t, err)
	must(t, s.Audit(ctx, Entry{Action: "newest"}))
	logs, err := s.Logs(ctx, 1, DefaultAuditMax)
	must(t, err)
	if len(logs) != 1 || logs[0].Action != "older" {
		t.Fatalf("custom policy was not respected after reopening and adding a log: %+v", logs)
	}
	must(t, s.Audit(ctx, Entry{Action: "overflow"}))
	var count, earliestID int
	must(t, s.db.QueryRowContext(ctx, `SELECT COUNT(*), MIN(id) FROM audit_log`).Scan(&count, &earliestID))
	if count != maxEntries || earliestID != 2 {
		t.Fatalf("custom retention retained %d logs starting at ID %d", count, earliestID)
	}
	must(t, s.Prune(ctx, 0, 0))
	must(t, s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log`).Scan(&count))
	if count != DefaultAuditMax {
		t.Fatalf("reset policy retained %d logs, expected %d", count, DefaultAuditMax)
	}
}

func TestAuditPolicyMigrationCountsV1Logs(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "envdock.db"))
	must(t, err)
	defer db.Close()
	_, err = db.ExecContext(ctx, schema)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO audit_log(at,action,kind,target_id,result,details)
		VALUES (?, 'existing', '', '', '', 'null')`, time.Now().UnixMilli())
	must(t, err)
	must(t, db.Close())
	s, err := Open(dir)
	must(t, err)
	defer s.Close()
	must(t, s.Prune(ctx, 30, 1))
	must(t, s.Audit(ctx, Entry{Action: "new"}))
	logs, err := s.Logs(ctx, 0, 0)
	must(t, err)
	if len(logs) != 1 || logs[0].Action != "new" {
		t.Fatalf("migrated v1 logs were omitted from retention count: %+v", logs)
	}
}

func TestBackupNoOverwriteAndRejectsInvalidInputs(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	path := filepath.Join(t.TempDir(), "backup.envdock")
	must(t, s.Put(ctx, Record{Kind: "config", ID: "a", Data: json.RawMessage(`{"marker":"synthetic-private-metadata"}`)}))
	must(t, s.Export(ctx, path, "test password"))
	original, err := os.ReadFile(path)
	must(t, err)
	if strings.Contains(string(original), "synthetic-private-metadata") {
		t.Fatal("portable backup exposed plaintext")
	}
	if err := s.Export(ctx, path, "other password"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("expected existing backup error, got %v", err)
	}
	after, err := os.ReadFile(path)
	must(t, err)
	if string(after) != string(original) {
		t.Fatal("export overwrote the previous backup")
	}
	files, err := os.ReadDir(filepath.Dir(path))
	must(t, err)
	if len(files) != 1 {
		t.Fatal("failed export left a temporary file behind")
	}
	fresh := openTestStore(t)
	if err := fresh.Restore(ctx, path, "wrong password"); !errors.Is(err, ErrBackupAuth) {
		t.Fatalf("expected authentication failure, got %v", err)
	}
	tampered := filepath.Join(t.TempDir(), "tampered.envdock")
	after[len(after)-1] ^= 1
	must(t, os.WriteFile(tampered, after, 0600))
	if err := fresh.Restore(ctx, tampered, "test password"); !errors.Is(err, ErrBackupAuth) {
		t.Fatalf("expected authentication failure, got %v", err)
	}
	after[len(backupMagic)]++
	must(t, os.WriteFile(tampered, after, 0600))
	if err := fresh.Restore(ctx, tampered, "test password"); !errors.Is(err, ErrInvalidBackup) {
		t.Fatalf("expected unsupported version failure, got %v", err)
	}
	must(t, os.WriteFile(tampered, original[:backupHeaderLen], 0600))
	if err := fresh.Restore(ctx, tampered, "test password"); !errors.Is(err, ErrInvalidBackup) {
		t.Fatalf("expected truncated backup failure, got %v", err)
	}
	rows, err := fresh.List(ctx, "config")
	must(t, err)
	if len(rows) != 0 {
		t.Fatalf("bad backup inserted records: %+v", rows)
	}
}

func TestUnsupportedStoreSchemaIsNotRecreated(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(dir)
	must(t, err)
	must(t, s.Put(ctx, Record{Kind: "local", ID: "saved", Data: json.RawMessage(`true`)}))
	_, err = s.db.ExecContext(ctx, `PRAGMA user_version = 3`)
	must(t, err)
	must(t, s.Close())
	if incompatible, err := Open(dir); err == nil {
		_ = incompatible.Close()
		t.Fatal("opened a store with a newer schema")
	}
	// The failed open did not recreate or clear the existing database.
	db, err := sql.Open("sqlite", filepath.Join(dir, "envdock.db"))
	must(t, err)
	defer db.Close()
	var count int
	must(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM records WHERE id = 'saved'`).Scan(&count))
	if count != 1 {
		t.Fatal("existing record was removed by a failed open")
	}
}

func TestBackupRejectedBeforeFileWrite(t *testing.T) {
	s := openTestStore(t)
	path := filepath.Join(t.TempDir(), "canceled.envdock")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Export(ctx, path, "test password"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled export, got %v", err)
	}
	if err := s.Restore(ctx, path, "test password"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled restore, got %v", err)
	}
	if err := s.Export(context.Background(), path, ""); err == nil {
		t.Fatal("empty backup password was accepted")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rejected export wrote a file: %v", err)
	}
}

func TestDecodeBackupRejectsMalformedPayloads(t *testing.T) {
	for _, input := range []string{
		`null`,
		`[] true`,
		`[{"kind":"k","id":"","data":{}}]`,
		`[{"kind":"k","id":"i"}]`,
		`[{"kind":"k","id":"i","data":{},"keepSecret":true}]`,
		`[{"kind":"k","id":"i","data":{},"id":"other"}]`,
		`[{"Kind":"k","id":"i","data":{}}]`,
		`[{"kind":"k","id":"i","data":{},"secret":"not/base64?"}]`,
		`[{"kind":"k","id":"i","data":{}},{"kind":"k","id":"i","data":{}}]`,
	} {
		if _, err := decodeBackupRecords(context.Background(), []byte(input)); !errors.Is(err, ErrInvalidBackup) {
			t.Errorf("payload %s: expected validation failure, got %v", input, err)
		}
	}
}
