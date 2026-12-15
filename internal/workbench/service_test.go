package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"envdock/internal/middleware"
	"envdock/internal/store"
	"envdock/internal/winsys"
)

func TestMCPCopyCarriesCustomDataRoot(t *testing.T) {
	s, p := setup(t)
	root := filepath.Join(t.TempDir(), "custom-data")
	t.Setenv("ENVDOCK_DATA_DIR", root)
	must(t, s, false, "mcp.copy", map[string]any{"id": "stdio"})
	var payload struct {
		MCPServers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(p.clipboard), &payload); err != nil {
		t.Fatal(err)
	}
	entry, ok := payload.MCPServers["envdock"]
	if !ok || !reflect.DeepEqual(entry.Args, []string{"mcp"}) {
		t.Fatalf("MCP entry = %+v", entry)
	}
	if got := entry.Env["ENVDOCK_DATA_DIR"]; !strings.EqualFold(filepath.Clean(got), filepath.Clean(root)) {
		t.Fatalf("ENVDOCK_DATA_DIR = %q, want %q", got, root)
	}
}

func TestAIListCapsEncodedSize(t *testing.T) {
	s, _ := setup(t)
	fields := make([]ConfigField, 0, 30)
	for i := range 30 {
		fields = append(fields, ConfigField{Name: fmt.Sprintf("field%d", i), Value: strings.Repeat("x", 16000)})
	}
	for i := range 2 {
		must(t, s, true, "config_save", map[string]any{
			"name": fmt.Sprintf("large-%d", i), "type": "redis", "environment": "test",
			"address": "http://127.0.0.1:1", "fields": fields,
		})
	}
	got := must(t, s, true, "config_list", map[string]any{}).(map[string]any)
	if truncated, _ := got["truncated"].(bool); !truncated {
		t.Fatalf("large list was not marked truncated: %+v", got)
	}
	if total, _ := got["total"].(int); total != 2 {
		t.Fatalf("total = %v, want 2", got["total"])
	}
	if items, _ := got["items"].([]Config); len(items) != 1 {
		t.Fatalf("returned %d items, want a size-capped single item", len(items))
	}
}

func TestCallRecoversHandlerPanic(t *testing.T) {
	// A handler panic must become an error; the desktop process keeps running.
	s := &Service{}
	value, err := s.call(context.Background(), "config.list", json.RawMessage(`{}`), false)
	if err == nil || value != nil {
		t.Fatalf("panic was not converted to an error: value=%v err=%v", value, err)
	}
	if !strings.Contains(err.Error(), "内部异常") {
		t.Fatalf("unexpected error text: %v", err)
	}
}

type fakePlatform struct {
	clipboard, path               string
	hotkey, quickHotkey           string
	quickHotkey2                  string
	hotkeyRecording               bool
	hotkeyErr                     error
	quickHotkeyErr                error
	quickHotkeyErrText            string
	quickHidden                   bool
	quickW, quickH                int
	openedPage, openedQ           string
	openedScope                   string
	settingsNotified              int
	updateNotifiedVersion         string
	favoritesSyncedAdded          int
	quitCalled                    int
	setHotkeysCalls               int
}

func (p *fakePlatform) WriteClipboard(_ context.Context, s string) error { p.clipboard = s; return nil }
func (p *fakePlatform) SaveFile(context.Context, string) (string, error) { return p.path, nil }
func (p *fakePlatform) OpenFile(context.Context) (string, error)         { return p.path, nil }
func (p *fakePlatform) OpenFileWithFilters(context.Context, string, string, []string) (string, error) {
	return p.path, nil
}
func (p *fakePlatform) PickFolder(context.Context, string) (string, error) {
	return p.path, nil
}
func (p *fakePlatform) SetHotkey(_ context.Context, h string) error {
	if p.hotkeyErr != nil {
		return p.hotkeyErr
	}
	p.hotkey = h
	return nil
}
func (p *fakePlatform) SetQuickSearchHotkey(_ context.Context, h string) error {
	if p.quickHotkeyErr != nil {
		return p.quickHotkeyErr
	}
	p.quickHotkey = h
	return nil
}
func (p *fakePlatform) SetHotkeys(_ context.Context, mainH, quickH, quickH2 string) error {
	p.setHotkeysCalls++
	if p.hotkeyErr != nil {
		return p.hotkeyErr
	}
	if p.quickHotkeyErr != nil {
		return p.quickHotkeyErr
	}
	p.hotkey = mainH
	p.quickHotkey = quickH
	p.quickHotkey2 = quickH2
	p.quickHotkeyErrText = ""
	return nil
}
func (p *fakePlatform) SetHotkeyRecording(active bool) { p.hotkeyRecording = active }
func (p *fakePlatform) QuickSearchHotkeyError() string            { return p.quickHotkeyErrText }
func (p *fakePlatform) SetTrayBehavior(bool, bool)                {}
func (p *fakePlatform) SetWindowTheme(string)                     {}
func (p *fakePlatform) SetShellAssistantOptions(bool, bool)       {}
func (p *fakePlatform) LastExplorerHWND() uintptr                 { return 0 }
func (p *fakePlatform) ActiveDialogInfo() (winsys.FileDialogInfo, bool) {
	return winsys.FileDialogInfo{}, false
}
func (p *fakePlatform) HideQuickSearch(uint64) { p.quickHidden = true }
func (p *fakePlatform) ResizeQuickSearch(w, h int, _, _ uint64) bool {
	p.quickW, p.quickH = w, h
	return true
}
func (p *fakePlatform) ExpandDialogDock(w, h int, _ uint64) (int, bool) {
	p.quickW, p.quickH = w, h
	return 620, true
}
func (p *fakePlatform) CollapseDialogDock(uint64) bool        { p.quickHidden = true; return true }
func (p *fakePlatform) RestoreDialogDockAfterNavigate(uintptr) {}
func (p *fakePlatform) OpenMainWindow(page, q, scope string)      { p.openedPage, p.openedQ, p.openedScope = page, q, scope }
func (p *fakePlatform) NotifyQuickSearchSettingsChanged()         { p.settingsNotified++ }
func (p *fakePlatform) NotifyUpdateAvailable(version string)      { p.updateNotifiedVersion = version }
func (p *fakePlatform) NotifyFavoritesSynced(added int)           { p.favoritesSyncedAdded += added }
func (p *fakePlatform) QuitApp()                                  { p.quitCalled++ }
func (p *fakePlatform) MarkQuickDragPending()                     {}
func (p *fakePlatform) BeginQuickDrag()                           {}
func (p *fakePlatform) EndQuickDrag(bool)                         {}

func setup(t *testing.T) (*Service, *fakePlatform) {
	t.Helper()
	db, e := store.Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = db.Close() })
	p := new(fakePlatform)
	return New(db, middleware.New(), p), p
}
func invoke(t *testing.T, s *Service, ai bool, name string, data any) (any, error) {
	t.Helper()
	b, e := json.Marshal(data)
	if e != nil {
		t.Fatal(e)
	}
	if ai {
		return s.MCPCall(context.Background(), name, b)
	}
	return s.Call(context.Background(), name, b)
}
func must(t *testing.T, s *Service, ai bool, name string, data any) any {
	t.Helper()
	r, e := invoke(t, s, ai, name, data)
	if e != nil {
		t.Fatal(name, e)
	}
	return r
}
func payload(v Config) map[string]any {
	return map[string]any{"id": v.ID, "name": v.Name, "type": v.Type, "environment": v.Environment, "address": v.Address, "aiBlocked": v.AIBlocked}
}

func TestMCPConfigPermissionAndRedaction(t *testing.T) {
	s, p := setup(t)
	secret := "测试-unique-password"
	base := Config{Name: "开发测试", Type: "web", Environment: "dev", Address: "https://example.invalid", Password: &secret}
	entry := must(t, s, true, "config_save", base).(Config)
	if !entry.HasSecret || entry.Password != nil {
		t.Fatal("保存响应暴露内容")
	}
	id := map[string]string{"id": entry.ID}
	result := must(t, s, true, "config_get", id).(Config)
	if result.Password == nil || *result.Password != secret {
		t.Fatal("解密结果不一致")
	}
	must(t, s, false, "config.copy", id)
	if !strings.Contains(p.clipboard, entry.ID) || strings.Contains(p.clipboard, secret) {
		t.Fatal("片段处理错误")
	}
	entry.AIBlocked = true
	must(t, s, false, "config.save", payload(entry))
	for _, tc := range []struct {
		name string
		p    any
	}{{"config_get", id}, {"config_save", payload(entry)}, {"config_delete", map[string]any{"ids": []string{entry.ID}}}} {
		if _, e := invoke(t, s, true, tc.name, tc.p); e == nil {
			t.Fatal("未阻止", tc.name)
		}
	}
	v := must(t, s, true, "config_list", map[string]string{"query": "开发"}).(map[string]any)["items"].([]Config)
	if len(v) != 0 {
		t.Fatal("列表暴露禁用项")
	}
	rows, e := s.store.Logs(context.Background(), 100, 0)
	if e != nil || len(rows) < 6 {
		t.Fatalf("日志 %d，%v", len(rows), e)
	}
	b, _ := json.Marshal(rows)
	if strings.Contains(string(b), secret) || !strings.Contains(string(b), "已脱敏") {
		t.Fatal("审计脱敏错误")
	}
	must(t, s, false, "audit.clear", map[string]any{})
	rows, e = s.store.Logs(context.Background(), 100, 0)
	if e != nil || len(rows) > 0 {
		t.Fatal("未清空审计")
	}
}

func TestConfigCustomFields(t *testing.T) {
	s, _ := setup(t)
	password := "config-password"
	entry := must(t, s, true, "config_save", map[string]any{
		"name": "MQTT", "type": "mqtt", "environment": "dev", "address": "127.0.0.1:1883",
		"username": "app", "password": password,
		"fields": []map[string]any{
			{"name": "clientId", "value": "dev-01"},
			{"name": "appSecret", "value": "s3cr3t-value", "secret": true},
		},
	}).(Config)
	if !entry.HasSecret || len(entry.Fields) != 2 || !entry.Fields[1].Secret || entry.Fields[1].Value != "" {
		t.Fatalf("save response exposed or lost fields: %+v", entry)
	}
	id := map[string]string{"id": entry.ID}
	got := must(t, s, true, "config_get", id).(Config)
	if got.Password == nil || *got.Password != password || got.Fields[0].Value != "dev-01" || got.Fields[1].Value != "s3cr3t-value" {
		t.Fatalf("config_get: %+v", got)
	}
	list := must(t, s, true, "config_list", map[string]string{"query": "clientid"}).(map[string]any)["items"].([]Config)
	if len(list) != 1 || list[0].Fields[1].Value != "" {
		t.Fatalf("config_list leaked or lost fields: %+v", list)
	}
	// An omitted password and an empty secret value keep the stored values.
	updated := must(t, s, false, "config.save", map[string]any{
		"id": entry.ID, "name": "MQTT", "type": "mqtt", "environment": "dev", "address": "127.0.0.1:1883",
		"username": "app",
		"fields": []map[string]any{
			{"name": "clientId", "value": "dev-02"},
			{"name": "appSecret", "secret": true},
		},
	}).(Config)
	if !updated.HasSecret {
		t.Fatal("secret was dropped by an update")
	}
	got = must(t, s, true, "config_get", id).(Config)
	if *got.Password != password || got.Fields[0].Value != "dev-02" || got.Fields[1].Value != "s3cr3t-value" {
		t.Fatalf("kept values: %+v", got)
	}
	// Clearing the password and removing the secret field clears the secret.
	cleared := must(t, s, false, "config.save", map[string]any{
		"id": entry.ID, "name": "MQTT", "type": "mqtt", "environment": "dev", "address": "127.0.0.1:1883",
		"password": "",
		"fields":   []map[string]any{{"name": "clientId", "value": "dev-02"}},
	}).(Config)
	if cleared.HasSecret {
		t.Fatal("secret not cleared")
	}
	if _, e := invoke(t, s, false, "config.save", map[string]any{
		"name": "duplicate", "type": "tcp", "environment": "dev", "address": "127.0.0.1:1",
		"fields": []map[string]any{{"name": "token", "value": "1"}, {"name": "Token", "value": "2"}},
	}); e == nil {
		t.Fatal("duplicate custom field names accepted")
	}
}

func TestConfigLegacySecret(t *testing.T) {
	s, _ := setup(t)
	id := newID()
	rec, e := record("config", id, Config{ID: id, Name: "legacy", Type: "tcp", Environment: "dev", Address: "127.0.0.1:1", HasSecret: true})
	if e != nil {
		t.Fatal(e)
	}
	rec.Secret = "old-password"
	if e := s.store.Put(context.Background(), rec); e != nil {
		t.Fatal(e)
	}
	got := must(t, s, false, "config.get", map[string]string{"id": id}).(Config)
	if got.Password == nil || *got.Password != "old-password" {
		t.Fatalf("legacy secret: %+v", got)
	}
}

func TestConfigDuplicate(t *testing.T) {
	s, _ := setup(t)
	password, token := "original-test-password", "original-test-token"
	input := Config{
		Name: "开发 MQTT", Type: "mqtt", Environment: "dev", Address: "127.0.0.1:1883",
		Username: "app", Password: &password, Note: "for testing", AIBlocked: true,
		Fields: []ConfigField{{Name: "token", Value: token, Secret: true}, {Name: "clientId", Value: "dev-01"}, {Name: "emptySecret", Secret: true}},
	}
	original := must(t, s, false, "config.save", input).(Config)
	duplicate := func(id string) (any, error) {
		t.Helper()
		return invoke(t, s, false, "config.duplicate", selection{ID: id})
	}
	assertRedacted := func(value any) {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), `"password":`) || strings.Contains(string(data), password) || strings.Contains(string(data), token) {
			t.Fatal("duplicate response or list exposed credentials")
		}
	}

	seen := map[string]bool{original.ID: true}
	var copyID string
	for i, name := range []string{"开发 MQTT 副本", "开发 MQTT 副本 2", "开发 MQTT 副本 3"} {
		result, err := duplicate(original.ID)
		if err != nil {
			t.Fatal(err)
		}
		copy := result.(Config)
		if copy.ID == "" || seen[copy.ID] {
			t.Fatal("copy did not get a new ID")
		}
		seen[copy.ID] = true
		want := original
		want.ID, want.Name = copy.ID, name
		if !reflect.DeepEqual(copy, want) {
			t.Fatalf("copy metadata does not match, expected name %q", name)
		}
		assertRedacted(copy)
		if i == 0 {
			copyID = copy.ID
		}
	}
	getConfig := func(id string) Config {
		return must(t, s, false, "config.get", selection{ID: id}).(Config)
	}
	wantOriginal := input
	wantOriginal.ID, wantOriginal.HasSecret = original.ID, true
	wantCopy := wantOriginal
	wantCopy.ID, wantCopy.Name = copyID, "开发 MQTT 副本"
	if !reflect.DeepEqual(getConfig(copyID), wantCopy) {
		t.Fatal("copy did not decrypt to the original values")
	}
	list := must(t, s, false, "config.list", selection{}).(map[string]any)["items"].([]Config)
	if len(list) != len(seen) {
		t.Fatalf("listed %d configurations, expected %d", len(list), len(seen))
	}
	assertRedacted(list)

	updated := getConfig(copyID)
	newPassword := "copy-only-password"
	updated.Name, updated.Password, updated.Fields[0].Value = "独立配置", &newPassword, "copy-only-token"
	must(t, s, false, "config.save", updated)
	if !reflect.DeepEqual(getConfig(copyID), updated) || !reflect.DeepEqual(getConfig(original.ID), wantOriginal) {
		t.Fatal("editing the copy did not persist independently")
	}
	if _, err := duplicate(newID()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown ID: got %v, want %v", err, store.ErrNotFound)
	}
}

func TestConfigDuplicateWithoutSecret(t *testing.T) {
	s, _ := setup(t)
	original := must(t, s, false, "config.save", Config{
		Name: "MQTT", Type: "mqtt", Environment: "dev", Address: "127.0.0.1:1883",
		Fields: []ConfigField{{Name: "emptySecret", Secret: true}},
	}).(Config)
	copy := must(t, s, false, "config.duplicate", selection{ID: original.ID}).(Config)
	if copy.HasSecret || copy.Password != nil || !reflect.DeepEqual(copy.Fields, original.Fields) {
		t.Fatal("duplicate changed the empty secret field or reported a stored secret")
	}
}

func TestSettingsFavoritesAndBackup(t *testing.T) {
	s, p := setup(t)
	cfg := must(t, s, false, "settings.save", map[string]any{"patch": map[string]any{"glass": 0, "fontSize": 18, "theme": "dark"}}).(Settings)
	if cfg.Glass != 0 || cfg.FontSize != 18 || cfg.AuditRetentionDays != 30 {
		t.Fatal(cfg)
	}
	v := must(t, s, false, "favorite.save", Favorite{Name: "开发文档", URL: "https://example.invalid", Group: "文档", Tags: []string{"开发"}}).(Favorite)
	cfgEntry := must(t, s, false, "config.save", map[string]any{
		"name": "备份配置", "type": "mqtt", "environment": "dev", "address": "127.0.0.1:1883",
		"password": "backup-secret",
		"fields":   []map[string]any{{"name": "appSecret", "value": "s3", "secret": true}, {"name": "tenant", "value": "t1"}},
	}).(Config)
	must(t, s, false, "favorite.clearCache", map[string]any{})
	p.path = filepath.Join(t.TempDir(), "backup.envdock")
	password := map[string]string{"password": "testing-only-backup"}
	must(t, s, false, "backup.export", password)
	s2, p2 := setup(t)
	p2.path = p.path
	res := must(t, s2, false, "backup.import", password).(map[string]any)
	if res["added"].(int) < 2 {
		t.Fatalf("expected imported records count, got %+v", res)
	}
	if _, e := invoke(t, s2, false, "backup.import", password); e == nil || !strings.Contains(e.Error(), "跳过已存在") {
		t.Fatalf("备份重复导入应返回中文冲突说明，实际：%v", e)
	}
	if _, e := invoke(t, s2, false, "backup.import", map[string]string{"password": "wrong-password-123"}); e == nil || !strings.Contains(e.Error(), "解锁密码不正确") {
		t.Fatalf("密码错误应返回中文提示，实际：%v", e)
	}
	skipRes := must(t, s2, false, "backup.import", map[string]string{"password": "testing-only-backup", "mode": "skip"}).(map[string]any)
	if skipRes["added"].(int) != 0 || skipRes["skipped"].(int) < 2 {
		t.Fatalf("skip mode unexpected result: %+v", skipRes)
	}
	overRes := must(t, s2, false, "backup.import", map[string]string{"password": "testing-only-backup", "mode": "overwrite"}).(map[string]any)
	if overRes["updated"].(int) < 2 {
		t.Fatalf("overwrite mode unexpected result: %+v", overRes)
	}
	restored, e := get[Favorite](context.Background(), s2.store, "favorite", v.ID)
	if e != nil || restored.URL != v.URL {
		t.Fatal(restored, e)
	}
	restoredCfg := must(t, s2, false, "config.get", map[string]string{"id": cfgEntry.ID}).(Config)
	if restoredCfg.Password == nil || *restoredCfg.Password != "backup-secret" || restoredCfg.Fields[0].Value != "s3" || restoredCfg.Fields[1].Value != "t1" {
		t.Fatalf("backup did not restore custom fields: %+v", restoredCfg)
	}
}

func TestMCPDoesNotExposeLocalControlSurfaces(t *testing.T) {
	s, _ := setup(t)
	for _, name := range []string{"middleware_save", "settings_save", "backup_export", "favorite_capture", "audit_clear", "config_duplicate"} {
		if _, e := invoke(t, s, true, name, map[string]any{}); e == nil {
			t.Fatal("工具不应开放", name)
		}
	}
	if _, e := invoke(t, s, true, "env_save", map[string]string{"scope": "system", "name": "ENVDOCK_TEST_NOT_WRITTEN", "value": "never-written"}); e == nil {
		t.Fatal("不应通过 MCP 提权")
	}
}

func TestMCPSystemEnvironmentDefaultsToRedacted(t *testing.T) {
	s, _ := setup(t)
	response := must(t, s, true, "env_list", map[string]any{"scope": "system"}).(map[string]any)
	rows := response["items"].([]winsys.Variable)
	if len(rows) == 0 {
		t.Fatal("未读取到真实系统环境变量")
	}
	for _, r := range rows {
		if r.Value != "[已脱敏]" {
			t.Fatal("系统环境列表默认不应返回原值")
		}
	}
	if _, err := invoke(t, s, true, "env_list", map[string]any{"scope": "system", "includeValues": true}); err == nil {
		t.Fatal("不允许批量读取系统变量原值")
	}
	response = must(t, s, true, "env_list", map[string]any{"scope": "system", "query": rows[0].Name, "includeValues": true}).(map[string]any)
	for _, r := range response["items"].([]winsys.Variable) {
		if strings.EqualFold(r.Name, rows[0].Name) && r.Value != "[已脱敏]" {
			return
		}
	}
	t.Fatal("无法精确读取指定系统变量")
}

func TestRepairMissingMiddlewareKeepsSceneReferences(t *testing.T) {
	s, _ := setup(t)
	ctx := context.Background()
	dir := t.TempDir()
	v := middleware.Instance{ID: newID(), Name: "fixture", Kind: "redis", Mode: middleware.ModeExecutable, Executable: filepath.Join(dir, "missing.exe")}
	if err := put(ctx, s.store, "middleware", v.ID, v); err != nil {
		t.Fatal(err)
	}
	scene := must(t, s, false, "scene.save", Scene{Name: "test", IDs: []string{v.ID}}).(Scene)
	v.Executable = filepath.Join(dir, "fixture.exe")
	if err := os.WriteFile(v.Executable, []byte("not launched"), 0600); err != nil {
		t.Fatal(err)
	}
	updated := must(t, s, false, "middleware.save", v).(middleware.Instance)
	members, err := get[Scene](ctx, s.store, "scene", scene.ID)
	if err != nil || updated.ID != v.ID || len(members.IDs) != 1 || members.IDs[0] != v.ID {
		t.Fatalf("场景引用发生变化: %v", err)
	}
}

func TestAuditExportReplacesConfirmedFile(t *testing.T) {
	s, p := setup(t)
	must(t, s, true, "config_list", map[string]any{})
	p.path = filepath.Join(t.TempDir(), "audit.jsonl")
	must(t, s, false, "audit.export", map[string]any{})
	b, err := os.ReadFile(p.path)
	if err != nil || !strings.Contains(string(b), `"action":"config_list"`) {
		t.Fatalf("审计导出不正确: %v", err)
	}
	if _, err = invoke(t, s, false, "audit.export", map[string]any{}); err != nil {
		t.Fatalf("覆盖确认后的审计导出失败: %v", err)
	}
	after, err := os.ReadFile(p.path)
	if err != nil || !strings.Contains(string(after), `"action":"config_list"`) {
		t.Fatalf("覆盖后的审计导出不正确: %v", err)
	}
}

func TestMiddlewareLockIsCancelable(t *testing.T) {
	s, _ := setup(t)
	if err := s.lockMiddleware(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer s.unlockMiddleware()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := s.lockMiddleware(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("等待中间件锁没有服从截止时间: %v", err)
	}
}

func TestMergeRegisteredEntriesFoldsProgramIntoService(t *testing.T) {
	entry := filepath.Join("D:", "local-service", "redis", "redis-server.exe")
	entries := []middleware.Instance{
		{ID: "svc", Name: "Redis 服务", Mode: middleware.ModeService, Service: "CodexRedis810"},
		{ID: "exe", Name: "Redis", Mode: middleware.ModeExecutable, Executable: entry},
	}
	resolve := func(service string) []string {
		if service == "CodexRedis810" {
			return []string{entry}
		}
		return nil
	}
	merged := mergeRegisteredEntries(entries, resolve)
	if len(merged) != 1 || merged[0].ID != "svc" || merged[0].Entry != entry {
		t.Fatalf("merged = %+v, want the service row carrying %s", merged, entry)
	}
}

func TestMergeRegisteredEntriesKeepsDifferentInstall(t *testing.T) {
	service := middleware.Instance{ID: "svc", Name: "MySQL 服务", Mode: middleware.ModeService, Service: "CodexMySQL84"}
	program := middleware.Instance{ID: "exe", Name: "MySQL", Mode: middleware.ModeExecutable,
		Executable: filepath.Join("C:", "Program Files", "MySQL", "MySQL Server 8.4", "bin", "mysqld.exe")}
	resolve := func(string) []string {
		return []string{filepath.Join("D:", "local-service", "mysql", "bin", "mysqld.exe")}
	}
	if merged := mergeRegisteredEntries([]middleware.Instance{service, program}, resolve); len(merged) != 2 {
		t.Fatalf("merged = %+v, want both installations", merged)
	}
}

func TestDuplicateRegisteredTargetBlocksCoveredProgram(t *testing.T) {
	entry := filepath.Join("D:", "local-service", "mysql", "bin", "mysqld.exe")
	entries := []middleware.Instance{
		{ID: "svc", Name: "MySQL 服务", Mode: middleware.ModeService, Service: "CodexMySQL84"},
	}
	resolve := func(service string) []string {
		if service == "CodexMySQL84" {
			return []string{entry}
		}
		return nil
	}
	candidate := middleware.Instance{Mode: middleware.ModeExecutable, Executable: strings.ToUpper(entry)}
	if owner := duplicateRegisteredTarget(entries, candidate, resolve); owner != "MySQL 服务" {
		t.Fatalf("owner = %q, want the covering service", owner)
	}
	other := middleware.Instance{Mode: middleware.ModeExecutable, Executable: filepath.Join("C:", "other", "mysqld.exe")}
	if owner := duplicateRegisteredTarget(entries, other, resolve); owner != "" {
		t.Fatalf("owner = %q, want no duplicate", owner)
	}
	duplicates := []middleware.Instance{{ID: "a", Name: "Redis", Mode: middleware.ModeExecutable,
		Executable: filepath.Join("D:", "local-service", "redis", "redis-server.exe")}}
	duplicate := middleware.Instance{ID: "b", Mode: middleware.ModeExecutable, Executable: filepath.Join("D:", "local-service", "redis", "redis-server.exe")}
	if owner := duplicateRegisteredTarget(duplicates, duplicate, resolve); owner != "Redis" {
		t.Fatalf("owner = %q, want the existing program entry", owner)
	}
	self := middleware.Instance{ID: "a", Mode: middleware.ModeExecutable, Executable: duplicates[0].Executable}
	if owner := duplicateRegisteredTarget(duplicates, self, resolve); owner != "" {
		t.Fatalf("owner = %q, editing an entry must not conflict with itself", owner)
	}
}

func TestConfigUpdateWithoutFieldsKeepsStoredFields(t *testing.T) {
	s, _ := setup(t)
	saved := must(t, s, false, "config.save", map[string]any{
		"name": "示例", "type": "web", "environment": "本机", "address": "http://127.0.0.1:8080",
		"fields": []map[string]any{{"name": "appKey", "value": "abc", "secret": true}, {"name": "region", "value": "cn"}},
	})
	item := saved.(Config)
	if len(item.Fields) != 2 {
		t.Fatalf("saved fields = %+v", item.Fields)
	}
	updated := must(t, s, false, "config.save", map[string]any{
		"id": item.ID, "name": "示例改", "type": "web", "environment": "本机", "address": "http://127.0.0.1:8080",
	})
	after := updated.(Config)
	if len(after.Fields) != 2 || after.Fields[0].Name != "appKey" {
		t.Fatalf("omitted fields cleared stored ones: %+v", after.Fields)
	}
	revealed := must(t, s, false, "config.get", map[string]any{"id": item.ID}).(Config)
	found := false
	for _, field := range revealed.Fields {
		if field.Name == "appKey" && field.Value == "abc" {
			found = true
		}
	}
	if !found {
		t.Fatalf("secret field lost: %+v", revealed.Fields)
	}
}

func TestConfigRejectsSchemeLessCredentials(t *testing.T) {
	s, _ := setup(t)
	for _, address := range []string{"user:pass@host:3306/db", "mysql://user:pass@host/db"} {
		if _, err := invoke(t, s, false, "config.save", map[string]any{
			"name": "带凭据", "type": "MySQL", "environment": "本机", "address": address,
		}); err == nil {
			t.Fatalf("credentials in %q were accepted", address)
		}
	}
	must(t, s, false, "config.save", map[string]any{
		"name": "邮箱地址", "type": "钉钉", "environment": "本机", "address": "bot@example.com",
	})
}

func TestEnvSaveRequiresExplicitValue(t *testing.T) {
	s, _ := setup(t)
	if _, err := invoke(t, s, true, "env.save", map[string]any{"scope": "user", "name": "ENVDOCK_TEST_MISSING"}); err == nil {
		t.Fatal("env.save without value was accepted")
	}
}
