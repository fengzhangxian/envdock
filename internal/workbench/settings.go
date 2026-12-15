package workbench

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"envdock/internal/store"
	"envdock/internal/winsys"
)

var errCorruptSettings = errors.New("设置记录损坏")

type cachedSettingsEntry struct {
	seq uint64
	cfg Settings
}

func cloneSettings(cfg Settings) Settings {
	if len(cfg.FileSearchPriorityDirs) > 0 {
		p := make([]string, len(cfg.FileSearchPriorityDirs))
		copy(p, cfg.FileSearchPriorityDirs)
		cfg.FileSearchPriorityDirs = p
	}
	if len(cfg.FileSearchExcludeDirs) > 0 {
		e := make([]string, len(cfg.FileSearchExcludeDirs))
		copy(e, cfg.FileSearchExcludeDirs)
		cfg.FileSearchExcludeDirs = e
	}
	if len(cfg.FavoriteSyncBrowsers) > 0 {
		b := make([]string, len(cfg.FavoriteSyncBrowsers))
		copy(b, cfg.FavoriteSyncBrowsers)
		cfg.FavoriteSyncBrowsers = b
	}
	return cfg
}

func (s *Service) readStoredSettings(ctx context.Context) (Settings, error) {
	curSeq := s.store.WriteSeq()
	if cached := s.settingsCache.Load(); cached != nil && cached.seq == curSeq {
		return cloneSettings(cached.cfg), nil
	}
	cfg := Defaults()
	rec, e := s.store.Get(ctx, "settings", "desktop")
	if e != nil && !errors.Is(e, store.ErrNotFound) {
		return cfg, e
	}
	if e == nil {
		decoded, decodeErr := decodeSettings(rec.Data)
		if decodeErr != nil {
			return Defaults(), fmt.Errorf("%w：%v", errCorruptSettings, decodeErr)
		}
		cfg = decoded
	}
	s.settingsCache.Store(&cachedSettingsEntry{seq: curSeq, cfg: cloneSettings(cfg)})
	return cfg, nil
}

// StartupSettings returns persisted settings without spawning schtasks.exe,
// keeping application cold startup fast.
func (s *Service) StartupSettings(ctx context.Context) (Settings, error) {
	cfg, e := s.readStoredSettings(ctx)
	if errors.Is(e, errCorruptSettings) {
		return Defaults(), nil
	}
	return cfg, e
}

const autostartCacheTTL = 15 * time.Second

func (s *Service) cachedAutostart() (bool, error) {
	s.autostartMu.Lock()
	if !s.autostartAt.IsZero() && time.Since(s.autostartAt) < autostartCacheTTL {
		v := s.autostartVal
		s.autostartMu.Unlock()
		return v, nil
	}
	s.autostartMu.Unlock()

	v, err := winsys.Autostart()
	if err == nil {
		s.autostartMu.Lock()
		s.autostartVal = v
		s.autostartAt = time.Now()
		s.autostartMu.Unlock()
	}
	return v, err
}

func (s *Service) setCachedAutostart(v bool) {
	s.autostartMu.Lock()
	s.autostartVal = v
	s.autostartAt = time.Now()
	s.autostartMu.Unlock()
}

// readSettings reports a corrupt settings record instead of silently using
// defaults, so background pruning is never run with a policy the user did not
// choose.
func (s *Service) readSettings(ctx context.Context) (Settings, error) {
	cfg, e := s.readStoredSettings(ctx)
	if e != nil {
		return cfg, e
	}
	// 自动启动状态只是展示信息；查询失败不应阻止应用启动。
	if autostart, autostartErr := s.cachedAutostart(); autostartErr == nil {
		cfg.Autostart = autostart
	}
	return cfg, nil
}

// storedSettingsFallback returns persisted settings without spawning schtasks,
// using the in-memory WriteSeq-validated cache for near-zero-cost reads.
func (s *Service) storedSettingsFallback(ctx context.Context) Settings {
	curSeq := s.store.WriteSeq()
	if cached := s.settingsCache.Load(); cached != nil && cached.seq == curSeq {
		return cached.cfg
	}
	cfg, err := s.readStoredSettings(ctx)
	if err != nil {
		return Defaults()
	}
	return cfg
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
// 未写入 quickSearchHotkey 时沿用默认 Alt+Space；已显式保存的空值或 0 保持不变。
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
	if _, ok := fields["quickSearchHotkey"]; !ok {
		cfg.QuickSearchHotkey = DefaultQuickSearchHotkey
	}
	if _, ok := fields["favoriteSyncMode"]; !ok {
		cfg.FavoriteSyncMode = "watch"
	}
	if _, ok := fields["favoriteSyncBrowsers"]; !ok {
		cfg.FavoriteSyncBrowsers = []string{"chrome"}
	}
	if _, ok := fields["favoriteSyncIntervalMinutes"]; !ok {
		cfg.FavoriteSyncIntervalMinutes = 30
	}
	if _, ok := fields["favoriteSyncChromeBookmarks"]; !ok {
		cfg.FavoriteSyncChromeBookmarks = true
	}
	if _, ok := fields["favoriteSyncChromeInfinity"]; !ok {
		cfg.FavoriteSyncChromeInfinity = true
	}
	if _, ok := fields["quickSearchAppsEnabled"]; !ok {
		cfg.QuickSearchAppsEnabled = true
	}
	if _, ok := fields["quickSearchFilesEnabled"]; !ok {
		cfg.QuickSearchFilesEnabled = true
	}
	if _, ok := fields["quickSwitchEnabled"]; !ok {
		cfg.QuickSwitchEnabled = true
	}
	if _, ok := fields["explorerTypeToSearchEnabled"]; !ok {
		cfg.ExplorerTypeToSearchEnabled = true
	}
	if _, ok := fields["fileSearchExcludeNoise"]; !ok {
		cfg.FileSearchExcludeNoise = true
	}
	if _, ok := fields["autoCheckUpdates"]; !ok {
		cfg.AutoCheckUpdates = true
	}
	if _, ok := fields["fileSearchPriorityDirs"]; !ok {
		cfg.FileSearchPriorityDirs = winsys.DefaultPriorityDirs()
	}
	if cfg.FileSearchPriorityDirs == nil {
		cfg.FileSearchPriorityDirs = []string{}
	}
	if cfg.FileSearchExcludeDirs == nil {
		cfg.FileSearchExcludeDirs = []string{}
	}
	if cfg.FavoriteSyncBrowsers == nil {
		cfg.FavoriteSyncBrowsers = []string{}
	}
	cfg.FavoriteSyncMode = normalizeFavoriteSyncMode(cfg.FavoriteSyncMode)
	return cfg, nil
}
func (s *Service) saveSettings(ctx context.Context, raw json.RawMessage) (any, error) {
	cfg, err := s.saveSettingsLocked(ctx, raw)
	if err != nil {
		return nil, err
	}
	// 释放 settingsMu 后异步通知快速搜索窗口，避免持锁期间阻塞或重入 UI 消息循环。
	winsys.InvalidateEverythingCache()
	s.platform.NotifyQuickSearchSettingsChanged()
	s.wakeFavoriteSync()
	s.wakeUpdateCheck()
	return cfg, nil
}

func (s *Service) saveSettingsLocked(ctx context.Context, raw json.RawMessage) (Settings, error) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	p, e := decode[struct {
		Patch json.RawMessage `json:"patch"`
	}](raw)
	if e != nil {
		return Settings{}, e
	}
	old, e := s.Settings(ctx)
	if e != nil {
		return Settings{}, e
	}
	cfg := old
	if len(p.Patch) == 0 || json.Unmarshal(p.Patch, &cfg) != nil {
		return Settings{}, errors.New("设置格式不正确")
	}
	cfg.Hotkey = normalizeSavedHotkey(cfg.Hotkey)
	cfg.QuickSearchHotkey = normalizeSavedHotkey(cfg.QuickSearchHotkey)
	cfg.QuickSearchHotkey2 = normalizeSavedHotkey(cfg.QuickSearchHotkey2)
	cfg.EverythingInstance = strings.TrimSpace(cfg.EverythingInstance)
	cfg.FavoriteSyncMode = normalizeFavoriteSyncMode(cfg.FavoriteSyncMode)
	cfg.FavoriteSyncBrowsers = normalizeFavoriteSyncBrowsers(cfg.FavoriteSyncBrowsers)
	var dirErr error
	cfg.FileSearchPriorityDirs, dirErr = normalizeDirRuleList(cfg.FileSearchPriorityDirs)
	if dirErr != nil {
		return Settings{}, dirErr
	}
	cfg.FileSearchExcludeDirs, dirErr = normalizeDirRuleList(cfg.FileSearchExcludeDirs)
	if dirErr != nil {
		return Settings{}, dirErr
	}
	if e = validateSettings(cfg); e != nil {
		return Settings{}, e
	}
	hotkeysChanged := cfg.Hotkey != old.Hotkey || cfg.QuickSearchHotkey != old.QuickSearchHotkey || cfg.QuickSearchHotkey2 != old.QuickSearchHotkey2 || s.platform.QuickSearchHotkeyError() != ""
	if hotkeysChanged {
		s.platform.SetHotkeyRecording(false)
		if e = s.platform.SetHotkeys(ctx, cfg.Hotkey, cfg.QuickSearchHotkey, cfg.QuickSearchHotkey2); e != nil {
			return Settings{}, e
		}
	}
	if cfg.Autostart != old.Autostart {
		if e = winsys.SetAutostart(cfg.Autostart); e != nil {
			if hotkeysChanged {
				_ = s.platform.SetHotkeys(context.WithoutCancel(ctx), old.Hotkey, old.QuickSearchHotkey, old.QuickSearchHotkey2)
			}
			return Settings{}, e
		}
		s.setCachedAutostart(cfg.Autostart)
	}
	if e = put(ctx, s.store, "settings", "desktop", cfg); e != nil {
		if cfg.Autostart != old.Autostart {
			e = errors.Join(e, winsys.SetAutostart(old.Autostart))
		}
		if hotkeysChanged {
			e = errors.Join(e, s.platform.SetHotkeys(context.WithoutCancel(ctx), old.Hotkey, old.QuickSearchHotkey, old.QuickSearchHotkey2))
		}
		return Settings{}, fmt.Errorf("设置未保存，且运行时状态可能已改变，请重启工作台：%w", e)
	}
	s.platform.SetTrayBehavior(cfg.MinimizeToTray, cfg.CloseToTray)
	s.platform.SetWindowTheme(cfg.Theme)
	s.platform.SetShellAssistantOptions(cfg.QuickSwitchEnabled, cfg.ExplorerTypeToSearchEnabled)
	if cfg.AuditRetentionDays != old.AuditRetentionDays || cfg.AuditMaxEntries != old.AuditMaxEntries {
		if e = s.store.Prune(ctx, cfg.AuditRetentionDays, cfg.AuditMaxEntries); e != nil {
			// 新策略已经保存成功；清理失败不应把这次保存报成失败，
			// 后台保留任务每小时会按已保存的策略重试。
			fmt.Fprintln(os.Stderr, "EnvDock audit prune:", e)
		}
	}
	return cfg, nil
}

func normalizeSavedHotkey(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if winsys.IsDoubleCtrlHotkey(trimmed) {
		return "Double+Ctrl"
	}
	return trimmed
}

// canonicalHotkey normalizes modifier aliases and ordering (e.g. "Alt+Control+E"
// -> "alt+ctrl+e", "Double+Ctrl" -> "double+ctrl") and verifies either
// Double+Ctrl or at least one modifier and one non-empty primary key.
func canonicalHotkey(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", true
	}
	if winsys.IsDoubleCtrlHotkey(trimmed) {
		return "double+ctrl", true
	}
	parts := strings.Split(trimmed, "+")
	if len(parts) < 2 {
		return "", false
	}
	modSet := make(map[string]bool, 4)
	var key string
	for _, part := range parts {
		token := strings.ToLower(strings.TrimSpace(part))
		if token == "" {
			return "", false
		}
		switch token {
		case "ctrl", "control", "commandorcontrol", "cmdorctrl":
			modSet["ctrl"] = true
		case "alt", "option":
			modSet["alt"] = true
		case "shift":
			modSet["shift"] = true
		case "super", "meta", "win", "cmd", "command":
			modSet["super"] = true
		default:
			if key != "" {
				return "", false
			}
			key = token
		}
	}
	if len(modSet) == 0 || key == "" {
		return "", false
	}
	mods := make([]string, 0, len(modSet))
	for m := range modSet {
		mods = append(mods, m)
	}
	sort.Strings(mods)
	return strings.Join(append(mods, key), "+"), true
}

func validateSettings(cfg Settings) error {
	switch cfg.Theme {
	case "system", "light", "dark", "midnight", "forest", "violet", "sand",
		"obsidian", "nord", "tokyo", "rosepine", "ember", "ocean",
		"mint", "sakura", "slate", "lavender":
	default:
		return errors.New("主题无效")
	}
	if cfg.Glass < 0 || cfg.Glass > 100 || cfg.GlassTransparency < 0 || cfg.GlassTransparency > 100 || cfg.FontSize < 11 || cfg.FontSize > 28 || cfg.LineHeight < 1.1 || cfg.LineHeight > 2.2 || cfg.AuditRetentionDays < 1 || cfg.AuditRetentionDays > 3650 || cfg.AuditMaxEntries < 10 || cfg.AuditMaxEntries > 500000 || (cfg.FavoriteSyncIntervalMinutes != 0 && (cfg.FavoriteSyncIntervalMinutes < 5 || cfg.FavoriteSyncIntervalMinutes > 1440)) || !validateText(cfg.Font, 100, true) || !validateText(cfg.Hotkey, 60, false) || !validateText(cfg.QuickSearchHotkey, 60, false) || !validateText(cfg.QuickSearchHotkey2, 60, false) || !validateText(cfg.EverythingInstance, 64, false) || strings.ContainsAny(cfg.EverythingInstance, "\r\n") {
		return errors.New("设置值超出允许范围")
	}
	quickCanon, quickOK := canonicalHotkey(cfg.QuickSearchHotkey)
	if !quickOK {
		return errors.New("快速搜索快捷键 1 必须包含修饰键与主键（如 Alt+Space），或使用双击 Ctrl")
	}
	quick2Canon, quick2OK := canonicalHotkey(cfg.QuickSearchHotkey2)
	if !quick2OK {
		return errors.New("快速搜索快捷键 2 必须包含修饰键与主键（如 Alt+Space），或使用双击 Ctrl")
	}
	mainCanon, mainOK := canonicalHotkey(cfg.Hotkey)
	if !mainOK {
		return errors.New("主窗口快捷键必须包含修饰键与主键（如 Alt+E），或使用双击 Ctrl")
	}
	if quickCanon != "" && quick2Canon != "" && quickCanon == quick2Canon {
		return errors.New("两组快速搜索快捷键不能重复")
	}
	if mainCanon != "" && ((quickCanon != "" && mainCanon == quickCanon) || (quick2Canon != "" && mainCanon == quick2Canon)) {
		return errors.New("快速搜索快捷键不能与全局快捷键重复")
	}
	return nil
}

func normalizeDirRuleList(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return []string{}, nil
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		if len(trimmed) > 512 || strings.ContainsAny(trimmed, "\x00\r\n\"") {
			return nil, errors.New("目录规则路径包含无效字符或过长")
		}
		clean := filepath.Clean(trimmed)
		if !filepath.IsAbs(clean) {
			return nil, fmt.Errorf("目录规则必须使用本机绝对路径：%s", trimmed)
		}
		key := strings.ToLower(clean)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, clean)
		if len(out) > 40 {
			return nil, errors.New("目录规则最多支持 40 条")
		}
	}
	return out, nil
}

func (s *Service) localData(ctx context.Context, action string, raw json.RawMessage) (any, error) {
	switch action {
	case "audit.list":
		p, e := decode[struct {
			Limit        int    `json:"limit"`
			Offset       int    `json:"offset"`
			Category     string `json:"category"`
			Result       string `json:"result"`
			HideReadOnly bool   `json:"hideReadOnly"`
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
		rs, total, e := s.store.LogsFiltered(ctx, p.Limit+1, p.Offset, store.AuditFilter{
			Category:     p.Category,
			Result:       p.Result,
			HideReadOnly: p.HideReadOnly,
		})
		if e != nil {
			return nil, e
		}
		more := len(rs) > p.Limit
		if more {
			rs = rs[:p.Limit]
		}
		// 优先复用 cachedStoreRecords 批量解析对象名称，避免 N+1 SQLite 查询。
		targetNames := make(map[string]string, len(rs))
		cfgs, _, mws, scs, cacheErr := s.cachedStoreRecords(ctx)
		if cacheErr == nil {
			cfgMap := make(map[string]Config, len(cfgs))
			for _, c := range cfgs {
				cfgMap[c.ID] = c
			}
			mwMap := make(map[string]string, len(mws))
			for _, m := range mws {
				mwMap[m.ID] = m.Name
			}
			scMap := make(map[string]string, len(scs))
			for _, sc := range scs {
				scMap[sc.ID] = sc.Name
			}
			for _, r := range rs {
				if r.TargetID == "" {
					continue
				}
				if _, ok := targetNames[r.TargetID]; ok {
					continue
				}
				switch {
				case strings.HasPrefix(r.Action, "config_"):
					if c, ok := cfgMap[r.TargetID]; ok {
						if c.Environment != "" {
							targetNames[r.TargetID] = fmt.Sprintf("%s（%s）", c.Name, c.Environment)
						} else {
							targetNames[r.TargetID] = c.Name
						}
					}
				case strings.HasPrefix(r.Action, "middleware_"):
					if name, ok := mwMap[r.TargetID]; ok {
						targetNames[r.TargetID] = name
					}
				case strings.HasPrefix(r.Action, "scene_"):
					if name, ok := scMap[r.TargetID]; ok {
						targetNames[r.TargetID] = name
					}
				}
			}
		}

		type row struct {
			ID         int64             `json:"id"`
			Time       string            `json:"time"`
			Action     string            `json:"action"`
			Target     string            `json:"target"`
			TargetName string            `json:"targetName,omitempty"`
			Result     string            `json:"result"`
			Details    map[string]string `json:"details"`
		}
		out := make([]row, 0, len(rs))
		for _, r := range rs {
			out = append(out, row{
				ID:         r.ID,
				Time:       r.Time.Format("2006-01-02T15:04:05.999Z07:00"),
				Action:     r.Action,
				Target:     r.TargetID,
				TargetName: targetNames[r.TargetID],
				Result:     r.Result,
				Details:    r.Details,
			})
		}
		return map[string]any{"items": out, "hasMore": more, "total": total}, nil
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
		return done, replaceFileAtomic(f.Name(), path)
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
		s.platform.SetWindowTheme(restored.Theme)
		s.platform.SetShellAssistantOptions(restored.QuickSwitchEnabled, restored.ExplorerTypeToSearchEnabled)
		var hotkeyErr error
		if restored.Hotkey != previous.Hotkey || restored.QuickSearchHotkey != previous.QuickSearchHotkey || restored.QuickSearchHotkey2 != previous.QuickSearchHotkey2 {
			if e := s.platform.SetHotkeys(ctx, restored.Hotkey, restored.QuickSearchHotkey, restored.QuickSearchHotkey2); e != nil {
				// 注册失败时把热键退回原值，但仍继续同步外观与审计保留策略。
				restored.Hotkey = previous.Hotkey
				restored.QuickSearchHotkey = previous.QuickSearchHotkey
				restored.QuickSearchHotkey2 = previous.QuickSearchHotkey2
				if rollbackErr := put(ctx, s.store, "settings", "desktop", restored); rollbackErr != nil {
					hotkeyErr = fmt.Errorf("备份已导入，但新热键无法注册且设置记录未能回滚；请重启工作台后在设置中重新保存热键：%w", errors.Join(e, rollbackErr))
				} else {
					hotkeyErr = fmt.Errorf("备份已导入；新热键无法注册，已保留原热键：%w", e)
				}
			}
		}
		if e := s.store.Prune(ctx, restored.AuditRetentionDays, restored.AuditMaxEntries); e != nil && hotkeyErr == nil {
			hotkeyErr = errors.New("备份已导入；审计日志清理未能完成，可稍后在设置中重新保存保留策略")
		}
		s.platform.NotifyQuickSearchSettingsChanged()
		s.wakeFavoriteSync()
		if hotkeyErr != nil {
			return nil, hotkeyErr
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
