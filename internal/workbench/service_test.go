package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"envdock/internal/middleware"
	"envdock/internal/store"
	"envdock/internal/winsys"
)

type fakePlatform struct{ clipboard, path string }

func (p *fakePlatform) WriteClipboard(_ context.Context, s string) error { p.clipboard = s; return nil }
func (p *fakePlatform) SaveFile(context.Context, string) (string, error) { return p.path, nil }
func (p *fakePlatform) OpenFile(context.Context) (string, error)         { return p.path, nil }
func (p *fakePlatform) CapturePNG(context.Context, string) ([]byte, error) {
	return []byte("preview fixture"), nil
}
func (p *fakePlatform) SetHotkey(context.Context, string) error { return nil }
func (p *fakePlatform) SetTrayBehavior(bool, bool)              {}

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

func TestSettingsFavoritesAndBackup(t *testing.T) {
	s, p := setup(t)
	cfg := must(t, s, false, "settings.save", map[string]any{"patch": map[string]any{"glass": 0, "fontSize": 18, "theme": "dark"}}).(Settings)
	if cfg.Glass != 0 || cfg.FontSize != 18 || cfg.AuditRetentionDays != 30 {
		t.Fatal(cfg)
	}
	v := must(t, s, false, "favorite.save", Favorite{Name: "开发文档", URL: "https://example.invalid", Group: "文档", Tags: []string{"开发"}}).(Favorite)
	id := map[string]string{"id": v.ID}
	d := must(t, s, false, "favorite.capture", id).(map[string]string)
	if !strings.HasPrefix(d["thumbnail"], "data:image/png;base64,") {
		t.Fatal(d)
	}
	must(t, s, false, "favorite.clearCache", map[string]any{})
	p.path = filepath.Join(t.TempDir(), "backup.envdock")
	password := map[string]string{"password": "testing-only-backup"}
	must(t, s, false, "backup.export", password)
	s2, p2 := setup(t)
	p2.path = p.path
	must(t, s2, false, "backup.import", password)
	if _, e := invoke(t, s2, false, "backup.import", password); e == nil {
		t.Fatal("备份重复导入未拒绝")
	}
	restored, e := get[Favorite](context.Background(), s2.store, "favorite", v.ID)
	if e != nil || restored.URL != v.URL {
		t.Fatal(restored, e)
	}
}

func TestMCPDoesNotExposeLocalControlSurfaces(t *testing.T) {
	s, _ := setup(t)
	for _, name := range []string{"middleware_save", "settings_save", "backup_export", "favorite_capture", "audit_clear"} {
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

func TestAuditExportUsesNewFile(t *testing.T) {
	s, p := setup(t)
	must(t, s, true, "config_list", map[string]any{})
	p.path = filepath.Join(t.TempDir(), "audit.jsonl")
	must(t, s, false, "audit.export", map[string]any{})
	b, err := os.ReadFile(p.path)
	if err != nil || !strings.Contains(string(b), `"action":"config_list"`) {
		t.Fatalf("审计导出不正确: %v", err)
	}
	if _, err = invoke(t, s, false, "audit.export", map[string]any{}); err == nil {
		t.Fatal("覆盖了已有文件")
	}
	after, err := os.ReadFile(p.path)
	if err != nil || string(b) != string(after) {
		t.Fatal("原文件发生变化")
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
