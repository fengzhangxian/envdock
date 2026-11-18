package workbench

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"envdock/internal/winsys"
	"golang.org/x/sys/windows"
)

func (s *Service) Settings(ctx context.Context) (Settings, error) {
	cfg := Defaults()
	rs, e := s.store.List(ctx, "settings")
	if e != nil {
		return cfg, e
	}
	for _, r := range rs {
		if r.ID == "desktop" {
			if e = json.Unmarshal(r.Data, &cfg); e != nil {
				return Defaults(), e
			}
			break
		}
	}
	cfg.Autostart, e = winsys.Autostart()
	return cfg, e
}
func (s *Service) saveSettings(ctx context.Context, raw json.RawMessage) (any, error) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	p, e := decode[struct {
		Patch json.RawMessage `json:"patch"`
	}](raw)
	if e != nil {
		return nil, e
	}
	old, e := s.Settings(ctx)
	if e != nil {
		return nil, e
	}
	cfg := old
	if len(p.Patch) == 0 || json.Unmarshal(p.Patch, &cfg) != nil {
		return nil, errors.New("设置格式不正确")
	}
	if e = validateSettings(cfg); e != nil {
		return nil, e
	}
	if cfg.Hotkey != old.Hotkey {
		if e = s.platform.SetHotkey(ctx, cfg.Hotkey); e != nil {
			return nil, e
		}
	}
	if cfg.Autostart != old.Autostart {
		if e = winsys.SetAutostart(cfg.Autostart); e != nil {
			_ = s.platform.SetHotkey(context.WithoutCancel(ctx), old.Hotkey)
			return nil, e
		}
	}
	if e = put(ctx, s.store, "settings", "desktop", cfg); e != nil {
		if cfg.Autostart != old.Autostart {
			e = errors.Join(e, winsys.SetAutostart(old.Autostart))
		}
		if cfg.Hotkey != old.Hotkey {
			e = errors.Join(e, s.platform.SetHotkey(context.WithoutCancel(ctx), old.Hotkey))
		}
		return nil, e
	}
	s.platform.SetTrayBehavior(cfg.MinimizeToTray, cfg.CloseToTray)
	if cfg.AuditRetentionDays != old.AuditRetentionDays || cfg.AuditMaxEntries != old.AuditMaxEntries {
		if e = s.store.Prune(ctx, cfg.AuditRetentionDays, cfg.AuditMaxEntries); e != nil {
			return nil, e
		}
	}
	return cfg, nil
}

func validateSettings(cfg Settings) error {
	if cfg.Theme != "system" && cfg.Theme != "light" && cfg.Theme != "dark" {
		return errors.New("主题无效")
	}
	if cfg.Glass < 0 || cfg.Glass > 100 || cfg.FontSize < 11 || cfg.FontSize > 28 || cfg.LineHeight < 1.1 || cfg.LineHeight > 2.2 || cfg.AuditRetentionDays < 1 || cfg.AuditRetentionDays > 3650 || cfg.AuditMaxEntries < 10 || cfg.AuditMaxEntries > 500000 || !validateText(cfg.Font, 100, true) || !validateText(cfg.Hotkey, 60, false) {
		return errors.New("设置值超出允许范围")
	}
	return nil
}

func (s *Service) localData(ctx context.Context, action string, raw json.RawMessage) (any, error) {
	switch action {
	case "audit.list":
		p, e := decode[struct {
			Limit  int `json:"limit"`
			Offset int `json:"offset"`
		}](raw)
		if e != nil {
			return nil, e
		}
		if p.Limit <= 0 {
			p.Limit = 50
		}
		if p.Limit > 100 || p.Offset < 0 {
			return nil, errors.New("分页参数无效")
		}
		rs, e := s.store.Logs(ctx, p.Limit+1, p.Offset)
		if e != nil {
			return nil, e
		}
		more := len(rs) > p.Limit
		if more {
			rs = rs[:p.Limit]
		}
		type row struct {
			ID      int64             `json:"id"`
			Time    string            `json:"time"`
			Action  string            `json:"action"`
			Target  string            `json:"target"`
			Result  string            `json:"result"`
			Details map[string]string `json:"details"`
		}
		out := make([]row, 0, len(rs))
		for _, r := range rs {
			out = append(out, row{r.ID, r.Time.Format("2006-01-02T15:04:05.999Z07:00"), r.Action, r.TargetID, r.Result, r.Details})
		}
		return map[string]any{"items": out, "hasMore": more}, nil
	case "audit.clear":
		return done, s.store.ClearLogs(ctx)
	case "audit.export":
		path, e := s.platform.SaveFile(ctx, "envdock-audit.jsonl")
		if e != nil || path == "" {
			return map[string]bool{"cancelled": true}, e
		}
		f, e := os.CreateTemp(filepath.Dir(path), ".envdock-audit-*.tmp")
		if e != nil {
			return nil, e
		}
		defer os.Remove(f.Name())
		writer := bufio.NewWriterSize(f, 32<<10)
		e = s.store.ExportAudit(ctx, writer)
		if e == nil {
			e = writer.Flush()
		}
		if e == nil {
			e = f.Sync()
		}
		if e = errors.Join(e, f.Close()); e != nil {
			return nil, e
		}
		src, e := windows.UTF16PtrFromString(f.Name())
		if e != nil {
			return nil, e
		}
		dst, e := windows.UTF16PtrFromString(path)
		if e != nil {
			return nil, e
		}
		return done, windows.MoveFileEx(src, dst, windows.MOVEFILE_WRITE_THROUGH)
	case "backup.export", "backup.import":
		p, e := decode[struct {
			Password string `json:"password"`
		}](raw)
		if e != nil {
			return nil, e
		}
		if len(strings.TrimSpace(p.Password)) < 8 || len(p.Password) > 4096 {
			return nil, errors.New("备份密码请输入至少 8 个字符")
		}
		if action == "backup.export" {
			path, e := s.platform.SaveFile(ctx, "envdock-backup.envdock")
			if e != nil || path == "" {
				return map[string]bool{"cancelled": true}, e
			}
			return done, s.store.Export(ctx, path, p.Password)
		}
		path, e := s.platform.OpenFile(ctx)
		if e != nil || path == "" {
			return map[string]bool{"cancelled": true}, e
		}
		if e = s.lockMiddleware(ctx); e != nil {
			return nil, e
		}
		defer s.unlockMiddleware()
		s.configMu.Lock()
		defer s.configMu.Unlock()
		s.settingsMu.Lock()
		defer s.settingsMu.Unlock()
		previous, e := s.Settings(ctx)
		if e != nil {
			return nil, e
		}
		if e = s.store.RestoreValidated(ctx, path, p.Password, validateBackupRecord); e != nil {
			return nil, e
		}
		restored, e := s.Settings(ctx)
		if e != nil {
			return nil, e
		}
		s.platform.SetTrayBehavior(restored.MinimizeToTray, restored.CloseToTray)
		err := s.store.Prune(ctx, restored.AuditRetentionDays, restored.AuditMaxEntries)
		if restored.Hotkey != previous.Hotkey {
			err = errors.Join(err, s.platform.SetHotkey(ctx, restored.Hotkey))
		}
		if err != nil {
			return nil, errors.New("备份已导入；部分运行设置未能应用，请重新打开设置检查")
		}
		return done, nil
	}
	return nil, errors.New("未知数据操作")
}
