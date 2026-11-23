package workbench

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"envdock/internal/store"
	"envdock/internal/winsys"
	"golang.org/x/sys/windows"
)

var errCorruptSettings = errors.New("设置记录损坏")

// readSettings reports a corrupt settings record instead of silently using
// defaults, so background pruning is never run with a policy the user did not
// choose.
func (s *Service) readSettings(ctx context.Context) (Settings, error) {
	cfg := Defaults()
	rs, e := s.store.List(ctx, "settings")
	if e != nil {
		return cfg, e
	}
	for _, r := range rs {
		if r.ID == "desktop" {
			decoded, decodeErr := decodeSettings(r.Data)
			if decodeErr != nil {
				return Defaults(), fmt.Errorf("%w：%v", errCorruptSettings, decodeErr)
			}
			cfg = decoded
			break
		}
	}
	// 自动启动状态只是展示信息；查询失败不应阻止应用启动。
	if autostart, autostartErr := winsys.Autostart(); autostartErr == nil {
		cfg.Autostart = autostart
	}
	return cfg, nil
}

func (s *Service) Settings(ctx context.Context) (Settings, error) {
	cfg, e := s.readSettings(ctx)
	if errors.Is(e, errCorruptSettings) {
		// 设置记录损坏时界面仍可用默认值启动，下次保存会覆盖损坏记录；
		// 后台保留任务改用 readSettings，不会据此裁剪审计日志。
		return Defaults(), nil
	}
	return cfg, e
}

// decodeSettings 兼容旧记录：未写入 glassTransparency 时沿用 glass 的值，
// 已显式保存的 0 保持不变。
func decodeSettings(data []byte) (Settings, error) {
	cfg := Defaults()
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Defaults(), err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return Defaults(), err
	}
	if _, ok := fields["glassTransparency"]; !ok {
		cfg.GlassTransparency = cfg.Glass
	}
	return cfg, nil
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
		return nil, fmt.Errorf("设置未保存，且运行时状态可能已改变，请重启工作台：%w", e)
	}
	s.platform.SetTrayBehavior(cfg.MinimizeToTray, cfg.CloseToTray)
	if cfg.AuditRetentionDays != old.AuditRetentionDays || cfg.AuditMaxEntries != old.AuditMaxEntries {
		if e = s.store.Prune(ctx, cfg.AuditRetentionDays, cfg.AuditMaxEntries); e != nil {
			// 新策略已经保存成功；清理失败不应把这次保存报成失败，
			// 后台保留任务每小时会按已保存的策略重试。
			fmt.Fprintln(os.Stderr, "EnvDock audit prune:", e)
		}
	}
	return cfg, nil
}

func validateSettings(cfg Settings) error {
	switch cfg.Theme {
	case "system", "light", "dark", "midnight", "forest", "violet", "sand":
	default:
		return errors.New("主题无效")
	}
	if cfg.Glass < 0 || cfg.Glass > 100 || cfg.GlassTransparency < 0 || cfg.GlassTransparency > 100 || cfg.FontSize < 11 || cfg.FontSize > 28 || cfg.LineHeight < 1.1 || cfg.LineHeight > 2.2 || cfg.AuditRetentionDays < 1 || cfg.AuditRetentionDays > 3650 || cfg.AuditMaxEntries < 10 || cfg.AuditMaxEntries > 500000 || !validateText(cfg.Font, 100, true) || !validateText(cfg.Hotkey, 60, false) {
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
		return done, windows.MoveFileEx(src, dst, windows.MOVEFILE_WRITE_THROUGH|windows.MOVEFILE_REPLACE_EXISTING)
	case "backup.export", "backup.import":
		p, e := decode[struct {
			Password string `json:"password"`
			Mode     string `json:"mode"`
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
			return done, formatBackupError(s.store.Export(ctx, path, p.Password))
		}
		mode := store.RestoreMode(strings.TrimSpace(p.Mode))
		if mode == "" {
			mode = store.RestoreStrict
		}
		switch mode {
		case store.RestoreStrict, store.RestoreSkip, store.RestoreOverwrite:
		default:
			return nil, errors.New("不支持的导入冲突处理方式")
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
		report, e := s.store.RestoreWithMode(ctx, path, p.Password, mode, validateBackupRecord)
		if e != nil {
			return nil, formatBackupError(e)
		}
		restored, e := s.Settings(ctx)
		if e != nil {
			return nil, e
		}
		s.platform.SetTrayBehavior(restored.MinimizeToTray, restored.CloseToTray)
		if restored.Hotkey != previous.Hotkey {
			if e := s.platform.SetHotkey(ctx, restored.Hotkey); e != nil {
				// 注册失败时把设置退回原热键，避免界面显示的热键实际未生效。
				restored.Hotkey = previous.Hotkey
				if rollbackErr := put(ctx, s.store, "settings", "desktop", restored); rollbackErr != nil {
					return nil, fmt.Errorf("备份已导入，但新热键无法注册且设置记录未能回滚；请重启工作台后在设置中重新保存热键：%w", errors.Join(e, rollbackErr))
				}
				return nil, fmt.Errorf("备份已导入；新热键无法注册，已保留原热键：%w", e)
			}
		}
		if e := s.store.Prune(ctx, restored.AuditRetentionDays, restored.AuditMaxEntries); e != nil {
			return nil, errors.New("备份已导入；审计日志清理未能完成，可稍后在设置中重新保存保留策略")
		}
		return map[string]any{
			"ok":      true,
			"added":   report.Added,
			"updated": report.Updated,
			"skipped": report.Skipped,
		}, nil
	}
	return nil, errors.New("未知数据操作")
}

func formatBackupError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, store.ErrConflict):
		return errors.New("导入中止：备份中存在与本机重复的记录（例如界面设置或已有条目）。如需保留本机已有项请选择「跳过已存在」，如需用备份替换请选择「覆盖已存在」。")
	case errors.Is(err, store.ErrBackupAuth):
		return errors.New("解锁密码不正确，或备份文件已被篡改。")
	case errors.Is(err, store.ErrInvalidBackup):
		return errors.New("无效的 EnvDock 备份文件，或文件已损坏。")
	case errors.Is(err, store.ErrBackupSize):
		return errors.New("备份数据超出允许的大小或条数限制。")
	default:
		return err
	}
}
