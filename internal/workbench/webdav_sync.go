package workbench

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"envdock/internal/store"
	"envdock/internal/webdav"
)

const (
	webdavSyncRecordID      = "webdav"
	webdavSyncStateFile     = "webdav-sync-state.json"
	webdavManifestFile      = "manifest.enc"
	webdavSyncBundleVersion = 1
	webdavTombstoneTTL      = 90 * 24 * time.Hour
	defaultWebDAVDebounce   = 5 * time.Second
	defaultWebDAVStartDelay = 3 * time.Second
	defaultWebDAVInterval   = 15

	webdavBitConfig     uint32 = 1 << 0
	webdavBitFavorite   uint32 = 1 << 1
	webdavBitSettings   uint32 = 1 << 2
	webdavBitMiddleware uint32 = 1 << 3
	webdavBitScene      uint32 = 1 << 4
	webdavBitAll        uint32 = webdavBitConfig | webdavBitFavorite | webdavBitSettings | webdavBitMiddleware | webdavBitScene
)

// WebDAVSyncScopes controls which EnvDock record types participate in sync.
type WebDAVSyncScopes struct {
	Config     bool `json:"config"`
	Favorite   bool `json:"favorite"`
	Settings   bool `json:"settings"`
	Middleware bool `json:"middleware"`
	Scene      bool `json:"scene"`
}

// WebDAVConfigFilter filters environment configs by their Environment field.
type WebDAVConfigFilter struct {
	Mode         string   `json:"mode"`         // "exclude" (default) | "include"
	Environments []string `json:"environments"` // e.g. ["本机"] when excluding
}

// WebDAVSyncConfig holds user-facing WebDAV sync settings (without secrets).
type WebDAVSyncConfig struct {
	Enabled               bool               `json:"enabled"`
	URL                   string             `json:"url"`
	Username              string             `json:"username"`
	RemotePath            string             `json:"remotePath"`
	HasPassword           bool               `json:"hasPassword"`
	HasEncryptionPassword bool               `json:"hasEncryptionPassword"`
	Scopes                WebDAVSyncScopes   `json:"scopes"`
	ConfigFilter          WebDAVConfigFilter `json:"configFilter"`
	AutoSyncOnStartup     bool               `json:"autoSyncOnStartup"`
	AutoSyncOnChange      bool               `json:"autoSyncOnChange"`
	AutoSyncIntervalMins  int                `json:"autoSyncIntervalMins"`
}

type webdavSyncSecrets struct {
	Password           string `json:"password,omitempty"`
	EncryptionPassword string `json:"encryptionPassword,omitempty"`
}

// WebDAVScopeReport summarizes sync operations for one scope.
type WebDAVScopeReport struct {
	Scope         string `json:"scope"`
	Uploaded      int    `json:"uploaded"`
	Downloaded    int    `json:"downloaded"`
	DeletedLocal  int    `json:"deletedLocal"`
	DeletedRemote int    `json:"deletedRemote"`
	Conflicts     int    `json:"conflicts"`
	Skipped       int    `json:"skipped"`
}

// WebDAVSyncReport summarizes one complete sync/push/pull run.
type WebDAVSyncReport struct {
	Mode       string              `json:"mode"` // "sync" | "push" | "pull"
	Trigger    string              `json:"trigger"`
	StartedAt  string              `json:"startedAt"`
	FinishedAt string              `json:"finishedAt"`
	Scopes     []WebDAVScopeReport `json:"scopes"`
	Uploaded   int                 `json:"uploaded"`
	Downloaded int                 `json:"downloaded"`
	Deleted    int                 `json:"deleted"`
	Conflicts  int                 `json:"conflicts"`
	Notice     string              `json:"notice,omitempty"`
}

// WebDAVSyncStatus is returned to the UI for displaying config and sync state.
type WebDAVSyncStatus struct {
	Config        WebDAVSyncConfig  `json:"config"`
	AvailableEnvs []string          `json:"availableEnvs"`
	Running       bool              `json:"running"`
	DeviceID      string            `json:"deviceId"`
	LastSyncAt    string            `json:"lastSyncAt,omitempty"`
	LastTrigger   string            `json:"lastTrigger,omitempty"`
	LastMode      string            `json:"lastMode,omitempty"`
	LastError     string            `json:"lastError,omitempty"`
	LastReport    *WebDAVSyncReport `json:"lastReport,omitempty"`
}

type webdavBaselineEntry struct {
	Hash      string `json:"hash"`
	LocalHash string `json:"localHash,omitempty"` // set when local diverges intentionally (e.g. hotkey rollback)
	UpdatedAt int64  `json:"updatedAt"`
	Deleted   bool   `json:"deleted,omitempty"`
	DeletedAt int64  `json:"deletedAt,omitempty"`
}

type webdavSyncDiskState struct {
	DeviceID    string                                    `json:"deviceId"`
	Baselines   map[string]map[string]webdavBaselineEntry `json:"baselines"`
	LastSyncAt  string                                    `json:"lastSyncAt,omitempty"`
	LastTrigger string                                    `json:"lastTrigger,omitempty"`
	LastMode    string                                    `json:"lastMode,omitempty"`
	LastError   string                                    `json:"lastError,omitempty"`
	LastReport  *WebDAVSyncReport                         `json:"lastReport,omitempty"`
}

type remoteSyncRecord struct {
	ID        string          `json:"id"`
	Data      json.RawMessage `json:"data,omitempty"`
	Secret    []byte          `json:"secret,omitempty"`
	Hash      string          `json:"hash"`
	UpdatedAt int64           `json:"updatedAt"`
	Deleted   bool            `json:"deleted,omitempty"`
	DeletedAt int64           `json:"deletedAt,omitempty"`
}

type remoteScopeBundle struct {
	Version   int                `json:"version"`
	Scope     string             `json:"scope"`
	UpdatedAt int64              `json:"updatedAt"`
	DeviceID  string             `json:"deviceId"`
	Items     []remoteSyncRecord `json:"items"`
}

type remoteManifestScope struct {
	UpdatedAt int64 `json:"updatedAt"`
	Count     int   `json:"count"`
}

type remoteManifest struct {
	Version   int                            `json:"version"`
	UpdatedAt int64                          `json:"updatedAt"`
	DeviceID  string                         `json:"deviceId"`
	Scopes    map[string]remoteManifestScope `json:"scopes"`
}

// portableSettings holds cross-machine settings synced via WebDAV.
// Machine-local fields (Autostart, EverythingInstance, FileSearchPriorityDirs,
// FileSearchExcludeDirs) are intentionally excluded.
type portableSettings struct {
	Theme                       string   `json:"theme"`
	Accent                      string   `json:"accent"`
	Glass                       int      `json:"glass"`
	GlassTransparency           int      `json:"glassTransparency"`
	Font                        string   `json:"font"`
	FontSize                    int      `json:"fontSize"`
	LineHeight                  float64  `json:"lineHeight"`
	StartMinimized              bool     `json:"startMinimized"`
	Hotkey                      string   `json:"hotkey"`
	QuickSearchHotkey           string   `json:"quickSearchHotkey"`
	QuickSearchHotkey2          string   `json:"quickSearchHotkey2"`
	MinimizeToTray              bool     `json:"minimizeToTray"`
	CloseToTray                 bool     `json:"closeToTray"`
	AuditRetentionDays          int      `json:"auditRetentionDays"`
	AuditMaxEntries             int      `json:"auditMaxEntries"`
	FavoriteSyncEnabled         bool     `json:"favoriteSyncEnabled"`
	FavoriteSyncMode            string   `json:"favoriteSyncMode"`
	FavoriteSyncIntervalMinutes int      `json:"favoriteSyncIntervalMinutes"`
	FavoriteSyncBrowsers        []string `json:"favoriteSyncBrowsers"`
	FavoriteSyncChromeBookmarks bool     `json:"favoriteSyncChromeBookmarks"`
	FavoriteSyncChromeInfinity  bool     `json:"favoriteSyncChromeInfinity"`
	QuickSearchAppsEnabled      bool     `json:"quickSearchAppsEnabled"`
	QuickSearchFilesEnabled     bool     `json:"quickSearchFilesEnabled"`
	QuickSwitchEnabled          bool     `json:"quickSwitchEnabled"`
	ExplorerTypeToSearchEnabled bool     `json:"explorerTypeToSearchEnabled"`
	FileSearchExcludeNoise      bool     `json:"fileSearchExcludeNoise"`
	AutoCheckUpdates            bool     `json:"autoCheckUpdates"`
}

func extractPortableSettings(cfg Settings) portableSettings {
	browsers := make([]string, len(cfg.FavoriteSyncBrowsers))
	copy(browsers, cfg.FavoriteSyncBrowsers)
	return portableSettings{
		Theme:                       cfg.Theme,
		Accent:                      cfg.Accent,
		Glass:                       cfg.Glass,
		GlassTransparency:           cfg.GlassTransparency,
		Font:                        cfg.Font,
		FontSize:                    cfg.FontSize,
		LineHeight:                  cfg.LineHeight,
		StartMinimized:              cfg.StartMinimized,
		Hotkey:                      cfg.Hotkey,
		QuickSearchHotkey:           cfg.QuickSearchHotkey,
		QuickSearchHotkey2:          cfg.QuickSearchHotkey2,
		MinimizeToTray:              cfg.MinimizeToTray,
		CloseToTray:                 cfg.CloseToTray,
		AuditRetentionDays:          cfg.AuditRetentionDays,
		AuditMaxEntries:             cfg.AuditMaxEntries,
		FavoriteSyncEnabled:         cfg.FavoriteSyncEnabled,
		FavoriteSyncMode:            cfg.FavoriteSyncMode,
		FavoriteSyncIntervalMinutes: cfg.FavoriteSyncIntervalMinutes,
		FavoriteSyncBrowsers:        browsers,
		FavoriteSyncChromeBookmarks: cfg.FavoriteSyncChromeBookmarks,
		FavoriteSyncChromeInfinity:  cfg.FavoriteSyncChromeInfinity,
		QuickSearchAppsEnabled:      cfg.QuickSearchAppsEnabled,
		QuickSearchFilesEnabled:     cfg.QuickSearchFilesEnabled,
		QuickSwitchEnabled:          cfg.QuickSwitchEnabled,
		ExplorerTypeToSearchEnabled: cfg.ExplorerTypeToSearchEnabled,
		FileSearchExcludeNoise:      cfg.FileSearchExcludeNoise,
		AutoCheckUpdates:            cfg.AutoCheckUpdates,
	}
}

func mergePortableSettings(local Settings, p portableSettings) Settings {
	merged := local
	merged.Theme = p.Theme
	merged.Accent = p.Accent
	merged.Glass = p.Glass
	merged.GlassTransparency = p.GlassTransparency
	merged.Font = p.Font
	merged.FontSize = p.FontSize
	merged.LineHeight = p.LineHeight
	merged.StartMinimized = p.StartMinimized
	merged.Hotkey = normalizeSavedHotkey(p.Hotkey)
	merged.QuickSearchHotkey = normalizeSavedHotkey(p.QuickSearchHotkey)
	merged.QuickSearchHotkey2 = normalizeSavedHotkey(p.QuickSearchHotkey2)
	merged.MinimizeToTray = p.MinimizeToTray
	merged.CloseToTray = p.CloseToTray
	merged.AuditRetentionDays = p.AuditRetentionDays
	merged.AuditMaxEntries = p.AuditMaxEntries
	merged.FavoriteSyncEnabled = p.FavoriteSyncEnabled
	merged.FavoriteSyncMode = normalizeFavoriteSyncMode(p.FavoriteSyncMode)
	merged.FavoriteSyncIntervalMinutes = p.FavoriteSyncIntervalMinutes
	merged.FavoriteSyncBrowsers = normalizeFavoriteSyncBrowsers(p.FavoriteSyncBrowsers)
	merged.FavoriteSyncChromeBookmarks = p.FavoriteSyncChromeBookmarks
	merged.FavoriteSyncChromeInfinity = p.FavoriteSyncChromeInfinity
	merged.QuickSearchAppsEnabled = p.QuickSearchAppsEnabled
	merged.QuickSearchFilesEnabled = p.QuickSearchFilesEnabled
	merged.QuickSwitchEnabled = p.QuickSwitchEnabled
	merged.ExplorerTypeToSearchEnabled = p.ExplorerTypeToSearchEnabled
	merged.FileSearchExcludeNoise = p.FileSearchExcludeNoise
	merged.AutoCheckUpdates = p.AutoCheckUpdates
	return merged
}

func defaultWebDAVSyncConfig() WebDAVSyncConfig {
	return WebDAVSyncConfig{
		Enabled:    false,
		RemotePath: "/EnvDock",
		Scopes: WebDAVSyncScopes{
			Config:     true,
			Favorite:   true,
			Settings:   true,
			Middleware: false,
			Scene:      false,
		},
		ConfigFilter: WebDAVConfigFilter{
			Mode:         "exclude",
			Environments: []string{"本机"},
		},
		AutoSyncOnStartup:    true,
		AutoSyncOnChange:     true,
		AutoSyncIntervalMins: defaultWebDAVInterval,
	}
}

func normalizeWebDAVConfigFilter(f WebDAVConfigFilter) WebDAVConfigFilter {
	mode := strings.ToLower(strings.TrimSpace(f.Mode))
	if mode != "include" {
		mode = "exclude"
	}
	seen := make(map[string]bool, len(f.Environments))
	envs := make([]string, 0, len(f.Environments))
	for _, raw := range f.Environments {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || len(trimmed) > 100 || strings.ContainsRune(trimmed, 0) {
			continue
		}
		key := strings.ToLower(trimmed)
		if seen[key] {
			continue
		}
		seen[key] = true
		envs = append(envs, trimmed)
		if len(envs) >= 100 {
			break
		}
	}
	return WebDAVConfigFilter{Mode: mode, Environments: envs}
}

func matchesConfigFilter(env string, filter WebDAVConfigFilter) bool {
	normEnv := strings.ToLower(strings.TrimSpace(env))
	inList := false
	for _, item := range filter.Environments {
		if strings.ToLower(strings.TrimSpace(item)) == normEnv {
			inList = true
			break
		}
	}
	if filter.Mode == "include" {
		return inList
	}
	return !inList
}

func (sc WebDAVSyncScopes) enabledList() []string {
	// Order matters: middleware before scene so referenced middleware exists when scenes arrive.
	var list []string
	if sc.Config {
		list = append(list, "config")
	}
	if sc.Favorite {
		list = append(list, "favorite")
	}
	if sc.Settings {
		list = append(list, "settings")
	}
	if sc.Middleware {
		list = append(list, "middleware")
	}
	if sc.Scene {
		list = append(list, "scene")
	}
	return list
}

func (s *Service) readWebDAVConfig(ctx context.Context) (WebDAVSyncConfig, webdavSyncSecrets, error) {
	cfg := defaultWebDAVSyncConfig()
	var secrets webdavSyncSecrets

	rec, err := s.store.Get(ctx, store.KindSyncConfig, webdavSyncRecordID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return cfg, secrets, nil
		}
		return cfg, secrets, err
	}
	if err := json.Unmarshal(rec.Data, &cfg); err != nil {
		return defaultWebDAVSyncConfig(), secrets, fmt.Errorf("WebDAV 同步配置损坏：%w", err)
	}
	cfg.ConfigFilter = normalizeWebDAVConfigFilter(cfg.ConfigFilter)
	if cfg.RemotePath == "" {
		cfg.RemotePath = "/EnvDock"
	}

	rawSecret, err := s.store.Reveal(ctx, store.KindSyncConfig, webdavSyncRecordID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return cfg, secrets, err
	}
	if rawSecret != "" {
		_ = json.Unmarshal([]byte(rawSecret), &secrets)
	}
	cfg.HasPassword = secrets.Password != ""
	cfg.HasEncryptionPassword = secrets.EncryptionPassword != ""
	return cfg, secrets, nil
}

func (s *Service) webdavStatePath() string {
	dir := s.store.Dir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, webdavSyncStateFile)
}

func (s *Service) loadWebDAVStateLocked() {
	if s.webdavStateLoaded {
		return
	}
	s.webdavStateLoaded = true
	s.webdavState = webdavSyncDiskState{
		Baselines: make(map[string]map[string]webdavBaselineEntry),
	}
	path := s.webdavStatePath()
	if path != "" {
		if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
			var parsed webdavSyncDiskState
			if json.Unmarshal(data, &parsed) == nil {
				s.webdavState = parsed
				if s.webdavState.Baselines == nil {
					s.webdavState.Baselines = make(map[string]map[string]webdavBaselineEntry)
				}
			}
		}
	}
	if strings.TrimSpace(s.webdavState.DeviceID) == "" {
		s.webdavState.DeviceID = newID()[:16]
		s.saveWebDAVStateLocked()
	}
}

func (s *Service) saveWebDAVStateLocked() {
	path := s.webdavStatePath()
	if path == "" {
		return
	}
	data, err := json.MarshalIndent(s.webdavState, "", "  ")
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".envdock-webdav-state-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	_, wErr := tmp.Write(data)
	cErr := tmp.Close()
	if wErr != nil || cErr != nil {
		_ = os.Remove(tmpName)
		return
	}
	if err := replaceFileAtomic(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
	}
}

func (sc WebDAVSyncScopes) bitMask() uint32 {
	var m uint32
	if sc.Config {
		m |= webdavBitConfig
	}
	if sc.Favorite {
		m |= webdavBitFavorite
	}
	if sc.Settings {
		m |= webdavBitSettings
	}
	if sc.Middleware {
		m |= webdavBitMiddleware
	}
	if sc.Scene {
		m |= webdavBitScene
	}
	return m
}

func webdavScopeBit(scope string) uint32 {
	switch scope {
	case "config":
		return webdavBitConfig
	case "favorite":
		return webdavBitFavorite
	case "settings":
		return webdavBitSettings
	case "middleware":
		return webdavBitMiddleware
	case "scene":
		return webdavBitScene
	case "*":
		return webdavBitAll
	default:
		return 0
	}
}

func webdavScopeForAction(action string) string {
	switch {
	case strings.HasPrefix(action, "config."):
		return "config"
	case strings.HasPrefix(action, "favorite."):
		return "favorite"
	case strings.HasPrefix(action, "settings."):
		return "settings"
	case strings.HasPrefix(action, "middleware."):
		return "middleware"
	case strings.HasPrefix(action, "scene."):
		return "scene"
	case action == "backup.import":
		return "*"
	default:
		return ""
	}
}

func (s *Service) wakeWebDAVSync() {
	if s.webdavWake == nil {
		return
	}
	select {
	case s.webdavWake <- struct{}{}:
	default:
	}
}

func (s *Service) wakeWebDAVSyncFor(scope string) {
	if bit := webdavScopeBit(scope); bit != 0 {
		for {
			old := s.webdavDirtyMask.Load()
			if old&bit == bit || s.webdavDirtyMask.CompareAndSwap(old, old|bit) {
				break
			}
		}
	}
	s.wakeWebDAVSync()
}

func (s *Service) clearWebDAVDirtyBits(mask uint32) {
	for {
		old := s.webdavDirtyMask.Load()
		next := old &^ mask
		if next == old || s.webdavDirtyMask.CompareAndSwap(old, next) {
			break
		}
	}
}

func (s *Service) collectAvailableEnvs(ctx context.Context) []string {
	cfgs, _, _, _, err := s.cachedStoreRecords(ctx)
	if err != nil {
		return []string{"本机"}
	}
	seen := map[string]bool{}
	envs := make([]string, 0, 8)
	for _, c := range cfgs {
		env := strings.TrimSpace(c.Environment)
		if env == "" {
			continue
		}
		key := strings.ToLower(env)
		if seen[key] {
			continue
		}
		seen[key] = true
		envs = append(envs, env)
	}
	sort.Strings(envs)
	return envs
}

func (s *Service) getWebDAVStatus(ctx context.Context) (WebDAVSyncStatus, error) {
	cfg, _, err := s.readWebDAVConfig(ctx)
	if err != nil {
		return WebDAVSyncStatus{}, err
	}
	availableEnvs := s.collectAvailableEnvs(ctx)
	s.webdavStateMu.Lock()
	s.loadWebDAVStateLocked()
	st := WebDAVSyncStatus{
		Config:        cfg,
		AvailableEnvs: availableEnvs,
		Running:       s.webdavRunning.Load(),
		DeviceID:      s.webdavState.DeviceID,
		LastSyncAt:    s.webdavState.LastSyncAt,
		LastTrigger:   s.webdavState.LastTrigger,
		LastMode:      s.webdavState.LastMode,
		LastError:     s.webdavState.LastError,
	}
	if s.webdavState.LastReport != nil {
		repCopy := *s.webdavState.LastReport
		st.LastReport = &repCopy
	}
	s.webdavStateMu.Unlock()
	return st, nil
}

func (s *Service) webdavAction(ctx context.Context, action string, raw json.RawMessage) (any, error) {
	switch action {
	case "webdav.status":
		return s.getWebDAVStatus(ctx)
	case "webdav.save":
		return s.saveWebDAVConfig(ctx, raw)
	case "webdav.test":
		return s.testWebDAVConnection(ctx, raw)
	case "webdav.sync":
		p, err := decode[struct {
			Mode string `json:"mode"` // "sync" | "push" | "pull"
		}](raw)
		if err != nil {
			return nil, err
		}
		mode := strings.ToLower(strings.TrimSpace(p.Mode))
		if mode == "" {
			mode = "sync"
		}
		switch mode {
		case "sync", "push", "pull":
		default:
			return nil, errors.New("不支持的同步模式")
		}
		return s.SyncWebDAVNow(ctx, mode, "manual")
	default:
		return nil, errors.New("未知 WebDAV 同步操作")
	}
}

func (s *Service) saveWebDAVConfig(ctx context.Context, raw json.RawMessage) (WebDAVSyncStatus, error) {
	p, err := decode[struct {
		Enabled              *bool               `json:"enabled"`
		URL                  *string             `json:"url"`
		Username             *string             `json:"username"`
		Password             *string             `json:"password"`
		RemotePath           *string             `json:"remotePath"`
		EncryptionPassword   *string             `json:"encryptionPassword"`
		Scopes               *WebDAVSyncScopes   `json:"scopes"`
		ConfigFilter         *WebDAVConfigFilter `json:"configFilter"`
		AutoSyncOnStartup    *bool               `json:"autoSyncOnStartup"`
		AutoSyncOnChange     *bool               `json:"autoSyncOnChange"`
		AutoSyncIntervalMins *int                `json:"autoSyncIntervalMins"`
	}](raw)
	if err != nil {
		return WebDAVSyncStatus{}, err
	}

	oldCfg, secrets, err := s.readWebDAVConfig(ctx)
	if err != nil {
		oldCfg = defaultWebDAVSyncConfig()
		secrets = webdavSyncSecrets{}
	}
	cfg := oldCfg
	if p.Enabled != nil {
		cfg.Enabled = *p.Enabled
	}
	if p.URL != nil {
		cfg.URL = strings.TrimSpace(*p.URL)
	}
	if p.Username != nil {
		cfg.Username = strings.TrimSpace(*p.Username)
	}
	if p.RemotePath != nil {
		cfg.RemotePath = strings.TrimSpace(*p.RemotePath)
	}
	if p.Password != nil {
		secrets.Password = *p.Password
	}
	if p.EncryptionPassword != nil {
		secrets.EncryptionPassword = *p.EncryptionPassword
	}
	if p.Scopes != nil {
		cfg.Scopes = *p.Scopes
	}
	if p.ConfigFilter != nil {
		cfg.ConfigFilter = *p.ConfigFilter
	}
	if p.AutoSyncOnStartup != nil {
		cfg.AutoSyncOnStartup = *p.AutoSyncOnStartup
	}
	if p.AutoSyncOnChange != nil {
		cfg.AutoSyncOnChange = *p.AutoSyncOnChange
	}
	if p.AutoSyncIntervalMins != nil {
		cfg.AutoSyncIntervalMins = *p.AutoSyncIntervalMins
	}

	if cfg.URL != "" {
		if _, err := webdav.ValidateURL(cfg.URL); err != nil {
			return WebDAVSyncStatus{}, err
		}
	}
	normPath, _, err := webdav.NormalizeRemotePath(cfg.RemotePath)
	if err != nil {
		return WebDAVSyncStatus{}, err
	}
	cfg.RemotePath = normPath
	if !validateText(cfg.Username, 512, false) {
		return WebDAVSyncStatus{}, errors.New("WebDAV 账号长度超出限制或包含非法字符")
	}
	if !validateText(secrets.Password, 4096, false) {
		return WebDAVSyncStatus{}, errors.New("WebDAV 密码长度超出限制或包含非法字符")
	}
	if secrets.EncryptionPassword != "" && (len(strings.TrimSpace(secrets.EncryptionPassword)) < 8 || len(secrets.EncryptionPassword) > 4096) {
		return WebDAVSyncStatus{}, errors.New("同步加密密码至少需要 8 个字符")
	}
	if cfg.AutoSyncIntervalMins != 0 && (cfg.AutoSyncIntervalMins < 5 || cfg.AutoSyncIntervalMins > 1440) {
		return WebDAVSyncStatus{}, errors.New("定时同步间隔需为 0（关闭）或 5 至 1440 分钟")
	}
	cfg.ConfigFilter = normalizeWebDAVConfigFilter(cfg.ConfigFilter)
	cfg.HasPassword = secrets.Password != ""
	cfg.HasEncryptionPassword = secrets.EncryptionPassword != ""

	if cfg.Enabled {
		if cfg.URL == "" {
			return WebDAVSyncStatus{}, errors.New("启用同步前请填写 WebDAV 服务器地址")
		}
		if secrets.EncryptionPassword == "" {
			return WebDAVSyncStatus{}, errors.New("启用同步前请设置同步加密密码（至少 8 位）")
		}
		if len(cfg.Scopes.enabledList()) == 0 {
			return WebDAVSyncStatus{}, errors.New("请至少选择一种需要同步的数据类型")
		}
	}

	dataBytes, err := json.Marshal(cfg)
	if err != nil {
		return WebDAVSyncStatus{}, err
	}
	secretBytes, err := json.Marshal(secrets)
	if err != nil {
		return WebDAVSyncStatus{}, err
	}
	defer clear(secretBytes)

	if err := s.store.Put(ctx, store.Record{
		Kind:   store.KindSyncConfig,
		ID:     webdavSyncRecordID,
		Data:   dataBytes,
		Secret: string(secretBytes),
	}); err != nil {
		return WebDAVSyncStatus{}, err
	}
	// Reset baseline if the remote endpoint or directory changed.
	if !strings.EqualFold(strings.TrimRight(oldCfg.URL, "/"), strings.TrimRight(cfg.URL, "/")) || oldCfg.RemotePath != cfg.RemotePath {
		s.webdavStateMu.Lock()
		s.loadWebDAVStateLocked()
		s.webdavState.Baselines = make(map[string]map[string]webdavBaselineEntry)
		s.webdavState.LastError = ""
		s.saveWebDAVStateLocked()
		s.webdavStateMu.Unlock()
	}
	if s.webdavDirtyMask.Load() == 0 {
		s.webdavLastSyncedSeq.Store(s.store.WriteSeq())
	}
	s.wakeWebDAVSync()
	return s.getWebDAVStatus(ctx)
}

func (s *Service) newWebDAVClient(urlStr, username, password, remotePath string) (*webdav.Client, error) {
	var hc *http.Client
	if s.webdavHTTPClient != nil {
		hc = s.webdavHTTPClient
	}
	return webdav.New(webdav.Config{
		BaseURL:    urlStr,
		Username:   username,
		Password:   password,
		RemotePath: remotePath,
		HTTPClient: hc,
	})
}

func (s *Service) testWebDAVConnection(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		URL        *string `json:"url"`
		Username   *string `json:"username"`
		Password   *string `json:"password"`
		RemotePath *string `json:"remotePath"`
	}](raw)
	if err != nil {
		return nil, err
	}
	savedCfg, savedSecrets, err := s.readWebDAVConfig(ctx)
	if err != nil {
		savedCfg = defaultWebDAVSyncConfig()
		savedSecrets = webdavSyncSecrets{}
	}
	urlStr := savedCfg.URL
	if p.URL != nil {
		urlStr = strings.TrimSpace(*p.URL)
	}
	username := savedCfg.Username
	if p.Username != nil {
		username = strings.TrimSpace(*p.Username)
	}
	password := savedSecrets.Password
	if p.Password != nil && *p.Password != "" {
		password = *p.Password
	}
	remotePath := savedCfg.RemotePath
	if p.RemotePath != nil {
		remotePath = strings.TrimSpace(*p.RemotePath)
	}
	client, err := s.newWebDAVClient(urlStr, username, password, remotePath)
	if err != nil {
		return nil, err
	}
	if err := client.TestConnection(ctx); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "message": "连接成功，远端目录可正常访问"}, nil
}

// SyncWebDAVNow executes one WebDAV sync run (mode: "sync", "push", or "pull").
func (s *Service) SyncWebDAVNow(ctx context.Context, mode, trigger string) (WebDAVSyncReport, error) {
	if !s.webdavSyncMu.TryLock() {
		return WebDAVSyncReport{}, errors.New("WebDAV 同步正在进行中，请稍候")
	}
	defer s.webdavSyncMu.Unlock()
	s.webdavRunning.Store(true)
	defer s.webdavRunning.Store(false)

	startedAt := time.Now()
	cfg, secrets, err := s.readWebDAVConfig(ctx)
	if err != nil {
		return WebDAVSyncReport{}, err
	}
	if cfg.URL == "" {
		return WebDAVSyncReport{}, errors.New("请先配置 WebDAV 服务器地址")
	}
	if secrets.EncryptionPassword == "" {
		return WebDAVSyncReport{}, errors.New("请先设置同步加密密码（至少 8 位）")
	}
	scopes := cfg.Scopes.enabledList()
	if len(scopes) == 0 {
		return WebDAVSyncReport{}, errors.New("请至少选择一种需要同步的数据类型")
	}

	client, err := s.newWebDAVClient(cfg.URL, cfg.Username, secrets.Password, cfg.RemotePath)
	if err != nil {
		return WebDAVSyncReport{}, err
	}
	cipherSession, err := store.NewSyncCipherSession(secrets.EncryptionPassword)
	if err != nil {
		return WebDAVSyncReport{}, err
	}
	defer cipherSession.Clear()

	seqBefore := s.store.WriteSeq()
	var selfWrites uint64
	enabledMask := cfg.Scopes.bitMask()

	// Concurrently prefetch all enabled remote scope bundles + manifest to cut RTT to 1x.
	type prefetchedBlob struct {
		blob  []byte
		found bool
		err   error
	}
	prefetched := make([]prefetchedBlob, len(scopes))
	var manifestBlob []byte
	var manifestFound bool
	fetchCtx, cancelFetch := context.WithCancel(ctx)
	var wg sync.WaitGroup
	for i, scope := range scopes {
		wg.Add(1)
		go func(idx int, sc string) {
			defer wg.Done()
			b, _, found, gErr := client.Get(fetchCtx, scopeFileName(sc))
			prefetched[idx] = prefetchedBlob{blob: b, found: found, err: gErr}
			if gErr != nil {
				cancelFetch()
			}
		}(i, scope)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		b, _, found, gErr := client.Get(fetchCtx, webdavManifestFile)
		if gErr == nil {
			manifestBlob = b
			manifestFound = found
		}
	}()
	wg.Wait()
	cancelFetch()

	anyRemoteExists := manifestFound
	anyEnabledScopeRemote := false
	for _, pf := range prefetched {
		if pf.err != nil {
			if !errors.Is(pf.err, context.Canceled) || ctx.Err() == nil {
				s.recordWebDAVOutcome(mode, trigger, nil, pf.err.Error())
			}
			return WebDAVSyncReport{}, pf.err
		}
		if pf.found {
			anyRemoteExists = true
			anyEnabledScopeRemote = true
		}
	}
	if mode == "pull" && !anyEnabledScopeRemote {
		err := errors.New("云端尚无已勾选模块的同步数据，已取消强制拉取以免清空本机数据")
		s.recordWebDAVOutcome(mode, trigger, nil, err.Error())
		return WebDAVSyncReport{}, err
	}
	dirEnsured := anyRemoteExists

	s.webdavStateMu.Lock()
	s.loadWebDAVStateLocked()
	deviceID := s.webdavState.DeviceID
	baselinesCopy := cloneBaselines(s.webdavState.Baselines)
	s.webdavStateMu.Unlock()

	report := WebDAVSyncReport{
		Mode:      mode,
		Trigger:   trigger,
		StartedAt: startedAt.Format(time.RFC3339),
		Scopes:    make([]WebDAVScopeReport, 0, len(scopes)),
	}
	var notices []string
	manifestUpdates := make(map[string]remoteManifestScope, len(scopes))
	anyRemoteWrite := false

	ensureDirOnce := func() error {
		if dirEnsured {
			return nil
		}
		if err := client.EnsureDir(ctx); err != nil {
			return err
		}
		dirEnsured = true
		return nil
	}

	for i, scope := range scopes {
		if err := ctx.Err(); err != nil {
			if !errors.Is(err, context.Canceled) {
				s.recordWebDAVOutcome(mode, trigger, nil, err.Error())
			}
			return WebDAVSyncReport{}, err
		}
		prevScopeBase := baselinesCopy[scope]
		scopeRep, updatedBaseline, remoteCount, wroteRemote, localWriteCount, notice, scopeErr := s.syncOneScope(
			ctx, client, cipherSession, scope, mode, deviceID, cfg.ConfigFilter, prevScopeBase,
			prefetched[i].blob, prefetched[i].found, ensureDirOnce,
		)
		selfWrites += localWriteCount
		if scopeErr != nil {
			if !errors.Is(scopeErr, context.Canceled) || ctx.Err() == nil {
				s.recordWebDAVOutcome(mode, trigger, nil, scopeErr.Error())
				s.auditWebDAVSync(ctx, mode, trigger, "failed", report)
			}
			return WebDAVSyncReport{}, scopeErr
		}
		// Persist each changed scope's baseline immediately so a failure in a later
		// scope never discards state, while avoiding extra disk writes for no-op scopes.
		baselinesCopy[scope] = updatedBaseline
		if wroteRemote || localWriteCount > 0 || !baselineMapsEqual(prevScopeBase, updatedBaseline) {
			s.webdavStateMu.Lock()
			s.loadWebDAVStateLocked()
			s.webdavState.Baselines[scope] = updatedBaseline
			s.saveWebDAVStateLocked()
			s.webdavStateMu.Unlock()
		}

		manifestUpdates[scope] = remoteManifestScope{UpdatedAt: time.Now().UnixMilli(), Count: remoteCount}
		if wroteRemote {
			anyRemoteWrite = true
		}
		if notice != "" {
			notices = append(notices, notice)
		}
		report.Scopes = append(report.Scopes, scopeRep)
		report.Uploaded += scopeRep.Uploaded
		report.Downloaded += scopeRep.Downloaded
		report.Deleted += scopeRep.DeletedLocal + scopeRep.DeletedRemote
		report.Conflicts += scopeRep.Conflicts

		// Automatically collapse cross-device duplicate favorite IDs sharing the
		// same canonical URL after bidirectional sync/pull so all machines
		// deterministically converge to one record per URL.
		if scope == "favorite" && mode != "push" {
			if dedupRemoved, dedupErr := s.deduplicateFavoritesAuto(ctx); dedupErr == nil && dedupRemoved > 0 {
				report.Deleted += dedupRemoved
			}
		}
	}

	if anyRemoteWrite {
		_ = s.updateRemoteManifest(ctx, client, cipherSession, deviceID, manifestUpdates, manifestBlob, manifestFound)
	}

	report.FinishedAt = time.Now().Format(time.RFC3339)
	report.Notice = strings.Join(notices, "；")

	s.webdavStateMu.Lock()
	s.loadWebDAVStateLocked()
	s.webdavState.Baselines = baselinesCopy
	s.webdavState.LastSyncAt = report.FinishedAt
	s.webdavState.LastTrigger = trigger
	s.webdavState.LastMode = mode
	s.webdavState.LastError = ""
	repCopy := report
	s.webdavState.LastReport = &repCopy
	s.saveWebDAVStateLocked()
	s.webdavStateMu.Unlock()

	curSeq := s.store.WriteSeq()
	if curSeq == seqBefore+selfWrites {
		s.clearWebDAVDirtyBits(enabledMask)
		s.webdavLastSyncedSeq.Store(curSeq)
	} else {
		// Another local write happened concurrently while this sync was in flight;
		// preserve the pending change and schedule a follow-up sync.
		s.webdavLastSyncedSeq.Store(seqBefore + selfWrites)
		s.wakeWebDAVSyncFor("*")
	}
	s.auditWebDAVSync(ctx, mode, trigger, "ok", report)
	return report, nil
}

func (s *Service) recordWebDAVOutcome(mode, trigger string, report *WebDAVSyncReport, errMsg string) {
	s.webdavStateMu.Lock()
	defer s.webdavStateMu.Unlock()
	s.loadWebDAVStateLocked()
	s.webdavState.LastTrigger = trigger
	s.webdavState.LastMode = mode
	s.webdavState.LastError = errMsg
	if report != nil {
		cp := *report
		s.webdavState.LastReport = &cp
		s.webdavState.LastSyncAt = report.FinishedAt
	}
	s.saveWebDAVStateLocked()
}

func (s *Service) auditWebDAVSync(ctx context.Context, mode, trigger, result string, report WebDAVSyncReport) {
	_ = s.store.Audit(ctx, store.Entry{
		Action:   "webdav_sync",
		Kind:     "webdav",
		TargetID: mode,
		Result:   result,
		Details: map[string]string{
			"trigger":    trigger,
			"uploaded":   strconv.Itoa(report.Uploaded),
			"downloaded": strconv.Itoa(report.Downloaded),
			"deleted":    strconv.Itoa(report.Deleted),
			"conflicts":  strconv.Itoa(report.Conflicts),
		},
	})
}

func cloneBaselines(src map[string]map[string]webdavBaselineEntry) map[string]map[string]webdavBaselineEntry {
	out := make(map[string]map[string]webdavBaselineEntry, len(src))
	for scope, m := range src {
		sub := make(map[string]webdavBaselineEntry, len(m))
		for k, v := range m {
			sub[k] = v
		}
		out[scope] = sub
	}
	return out
}

func baselineMapsEqual(a, b map[string]webdavBaselineEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		if vb, ok := b[k]; !ok || va != vb {
			return false
		}
	}
	return true
}

func defaultPortableSettingsHash() string {
	data, _ := json.Marshal(extractPortableSettings(Defaults()))
	return computeSyncHash(data, nil)
}

func scopeFileName(scope string) string {
	return "scope-" + scope + ".enc"
}

func scopeDisplayName(scope string) string {
	switch scope {
	case "config":
		return "环境配置"
	case "favorite":
		return "网页收藏"
	case "settings":
		return "通用设置"
	case "middleware":
		return "中间件"
	case "scene":
		return "组合场景"
	default:
		return scope
	}
}

func computeSyncHash(data []byte, secret []byte) string {
	var compact bytes.Buffer
	if json.Compact(&compact, data) == nil {
		data = compact.Bytes()
	}
	h := sha256.New()
	_, _ = h.Write(data)
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(secret)
	return hex.EncodeToString(h.Sum(nil))
}

type localSyncItem struct {
	id        string
	data      json.RawMessage
	secret    []byte
	hash      string
	updatedAt int64
	inFilter  bool
}

func (s *Service) readLocalScopeItems(ctx context.Context, scope string, cfgFilter WebDAVConfigFilter) (map[string]localSyncItem, map[string]store.RecordMeta, error) {
	metas, err := s.store.ListMeta(ctx, scope)
	if err != nil {
		return nil, nil, err
	}
	metaMap := make(map[string]store.RecordMeta, len(metas))
	for _, m := range metas {
		metaMap[m.ID] = m
	}

	if scope == "settings" {
		cfg, err := s.readStoredSettings(ctx)
		if err != nil && !errors.Is(err, errCorruptSettings) {
			return nil, nil, err
		}
		portable := extractPortableSettings(cfg)
		data, err := json.Marshal(portable)
		if err != nil {
			return nil, nil, err
		}
		ts := int64(0)
		if m, ok := metaMap["desktop"]; ok {
			ts = m.UpdatedAt
		}
		items := map[string]localSyncItem{
			"desktop": {
				id:        "desktop",
				data:      data,
				hash:      computeSyncHash(data, nil),
				updatedAt: ts,
				inFilter:  true,
			},
		}
		return items, metaMap, nil
	}

	rawRecs, err := s.store.ListWithSecrets(ctx, scope)
	if err != nil {
		return nil, nil, err
	}
	items := make(map[string]localSyncItem, len(rawRecs))
	for _, r := range rawRecs {
		inFilter := true
		if scope == "config" {
			var cfgRec Config
			if json.Unmarshal(r.Data, &cfgRec) == nil {
				inFilter = matchesConfigFilter(cfgRec.Environment, cfgFilter)
			}
		}
		items[r.ID] = localSyncItem{
			id:        r.ID,
			data:      r.Data,
			secret:    r.Secret,
			hash:      computeSyncHash(r.Data, r.Secret),
			updatedAt: r.UpdatedAt,
			inFilter:  inFilter,
		}
	}
	return items, metaMap, nil
}

func clearLocalSyncItems(items map[string]localSyncItem) {
	for id, item := range items {
		clear(item.secret)
		item.secret = nil
		items[id] = item
	}
}

func clearRemoteBundleSecrets(bundle *remoteScopeBundle) {
	if bundle == nil {
		return
	}
	for i := range bundle.Items {
		clear(bundle.Items[i].Secret)
		bundle.Items[i].Secret = nil
	}
}

func clearRemoteMapSecrets(items map[string]remoteSyncRecord) {
	for id, item := range items {
		clear(item.Secret)
		item.Secret = nil
		items[id] = item
	}
}

func (s *Service) decodeRemoteBundle(ctx context.Context, cs *store.SyncCipherSession, scope string, blob []byte, found bool) (*remoteScopeBundle, error) {
	if !found {
		return &remoteScopeBundle{Version: webdavSyncBundleVersion, Scope: scope}, nil
	}
	plain, err := cs.Open(ctx, blob)
	if err != nil {
		if errors.Is(err, store.ErrBackupAuth) {
			return nil, errors.New("同步加密密码不正确，或云端同步文件已被篡改")
		}
		if errors.Is(err, store.ErrInvalidBackup) {
			return nil, fmt.Errorf("云端同步文件（%s）格式无效或已损坏", scope)
		}
		return nil, err
	}
	defer clear(plain)
	var bundle remoteScopeBundle
	if err := json.Unmarshal(plain, &bundle); err != nil {
		return nil, fmt.Errorf("解析云端同步数据（%s）失败：%w", scope, err)
	}
	if bundle.Version != webdavSyncBundleVersion || (bundle.Scope != "" && bundle.Scope != scope) {
		return nil, fmt.Errorf("云端同步数据（%s）版本不兼容", scope)
	}
	for i := range bundle.Items {
		if !bundle.Items[i].Deleted && bundle.Items[i].Hash == "" {
			bundle.Items[i].Hash = computeSyncHash(bundle.Items[i].Data, bundle.Items[i].Secret)
		}
	}
	return &bundle, nil
}

func remoteConfigMatchesFilter(item remoteSyncRecord, filter WebDAVConfigFilter) bool {
	if item.Deleted || len(item.Data) == 0 {
		return true
	}
	var cfgRec Config
	if json.Unmarshal(item.Data, &cfgRec) != nil {
		return true
	}
	return matchesConfigFilter(cfgRec.Environment, filter)
}

func (s *Service) syncOneScope(
	ctx context.Context,
	client *webdav.Client,
	cs *store.SyncCipherSession,
	scope, mode, deviceID string,
	cfgFilter WebDAVConfigFilter,
	prevBaseline map[string]webdavBaselineEntry,
	remoteBlob []byte,
	remoteFound bool,
	ensureDirOnce func() error,
) (WebDAVScopeReport, map[string]webdavBaselineEntry, int, bool, uint64, string, error) {
	report := WebDAVScopeReport{Scope: scope}
	if prevBaseline == nil {
		prevBaseline = map[string]webdavBaselineEntry{}
	}

	var rebuildNotice string
	remoteBundle, err := s.decodeRemoteBundle(ctx, cs, scope, remoteBlob, remoteFound)
	if err != nil {
		if mode == "push" {
			// Allow force push to rotate encryption passphrase or rebuild a corrupted remote bundle.
			remoteBundle = &remoteScopeBundle{Version: webdavSyncBundleVersion, Scope: scope}
			remoteFound = false
			rebuildNotice = fmt.Sprintf("已使用当前加密密码重建云端 %s 同步文件", scopeDisplayName(scope))
		} else {
			return report, prevBaseline, 0, false, 0, "", err
		}
	}
	defer clearRemoteBundleSecrets(remoteBundle)

	if mode == "pull" && !remoteFound {
		// Protect local records when the remote server does not yet have a bundle for this scope.
		return report, prevBaseline, 0, false, 0, fmt.Sprintf("云端尚无 %s 同步文件，已保留本机数据", scopeDisplayName(scope)), nil
	}

	localItems, localMeta, err := s.readLocalScopeItems(ctx, scope, cfgFilter)
	if err != nil {
		return report, prevBaseline, 0, false, 0, "", err
	}
	defer clearLocalSyncItems(localItems)

	remoteByID := make(map[string]remoteSyncRecord, len(remoteBundle.Items))
	preservedOutOfFilterRemote := make(map[string]remoteSyncRecord)
	for _, r := range remoteBundle.Items {
		if scope == "config" && !r.Deleted && !remoteConfigMatchesFilter(r, cfgFilter) {
			preservedOutOfFilterRemote[r.ID] = r
			report.Skipped++
			continue
		}
		remoteByID[r.ID] = r
	}

	nowMs := time.Now().UnixMilli()
	cutoffTombstone := nowMs - int64(webdavTombstoneTTL/time.Millisecond)

	allIDs := make(map[string]struct{})
	for id, item := range localItems {
		if item.inFilter {
			allIDs[id] = struct{}{}
		}
	}
	for id := range remoteByID {
		allIDs[id] = struct{}{}
	}
	for id := range prevBaseline {
		if _, preserved := preservedOutOfFilterRemote[id]; !preserved {
			allIDs[id] = struct{}{}
		}
	}

	nextRemote := make(map[string]remoteSyncRecord, len(allIDs)+len(preservedOutOfFilterRemote))
	defer clearRemoteMapSecrets(nextRemote)
	for id, r := range preservedOutOfFilterRemote {
		nextRemote[id] = r
	}
	nextBaseline := make(map[string]webdavBaselineEntry, len(allIDs))

	var localUpserts []store.SyncRecord
	var localDeletes []store.RecordMeta
	var pulledPortableSettings *portableSettings
	var pulledSettingsTS int64
	remoteDirty := rebuildNotice != "" || (!remoteFound && len(allIDs) > 0)

	// Sort IDs for deterministic processing and reproducible outputs.
	sortedIDs := make([]string, 0, len(allIDs))
	for id := range allIDs {
		sortedIDs = append(sortedIDs, id)
	}
	sort.Strings(sortedIDs)

	for _, id := range sortedIDs {
		localItem, hasLocalAny := localItems[id]
		hasLocal := hasLocalAny && localItem.inFilter
		localOutOfFilter := hasLocalAny && !localItem.inFilter
		remoteItem, hasRemote := remoteByID[id]
		baseItem, hasBase := prevBaseline[id]
		metaItem, hasMeta := localMeta[id]

		// If the item exists locally but is currently outside the config environment filter,
		// do not push it and do not propagate a false deletion to the cloud.
		if localOutOfFilter {
			if hasRemote {
				nextRemote[id] = remoteItem
			}
			continue
		}

		// Force PUSH: local wins for every in-filter record.
		if mode == "push" {
			if hasLocal {
				ts := localItem.updatedAt
				if ts <= 0 {
					ts = nowMs
				}
				rec := remoteSyncRecord{
					ID:        id,
					Data:      bytes.Clone(localItem.data),
					Secret:    bytes.Clone(localItem.secret),
					Hash:      localItem.hash,
					UpdatedAt: ts,
				}
				nextRemote[id] = rec
				nextBaseline[id] = webdavBaselineEntry{Hash: rec.Hash, UpdatedAt: ts}
				if !hasRemote || remoteItem.Deleted || remoteItem.Hash != rec.Hash {
					report.Uploaded++
					remoteDirty = true
				}
			} else if hasRemote && !remoteItem.Deleted {
				delTS := nowMs
				if hasMeta && metaItem.DeletedAt > 0 {
					delTS = metaItem.DeletedAt
				}
				nextRemote[id] = remoteSyncRecord{ID: id, UpdatedAt: delTS, Deleted: true, DeletedAt: delTS}
				nextBaseline[id] = webdavBaselineEntry{UpdatedAt: delTS, Deleted: true, DeletedAt: delTS}
				report.DeletedRemote++
				remoteDirty = true
			} else if hasRemote && remoteItem.Deleted && remoteItem.DeletedAt >= cutoffTombstone {
				nextRemote[id] = remoteItem
				nextBaseline[id] = webdavBaselineEntry{UpdatedAt: remoteItem.UpdatedAt, Deleted: true, DeletedAt: remoteItem.DeletedAt}
			}
			continue
		}

		// Force PULL: remote wins for every in-filter record.
		if mode == "pull" {
			if hasRemote && !remoteItem.Deleted {
				nextRemote[id] = remoteItem
				nextBaseline[id] = webdavBaselineEntry{Hash: remoteItem.Hash, UpdatedAt: remoteItem.UpdatedAt}
				if !hasLocal || localItem.hash != remoteItem.Hash {
					if scope == "settings" {
						var ps portableSettings
						if err := json.Unmarshal(remoteItem.Data, &ps); err != nil {
							return report, prevBaseline, 0, false, 0, "", fmt.Errorf("云端设置数据无效：%w", err)
						}
						pulledPortableSettings = &ps
						pulledSettingsTS = remoteItem.UpdatedAt
					} else {
						localUpserts = append(localUpserts, store.SyncRecord{
							Kind:      scope,
							ID:        id,
							Data:      bytes.Clone(remoteItem.Data),
							Secret:    bytes.Clone(remoteItem.Secret),
							UpdatedAt: remoteItem.UpdatedAt,
						})
					}
					report.Downloaded++
				}
			} else {
				if hasRemote && remoteItem.Deleted && remoteItem.DeletedAt >= cutoffTombstone {
					nextRemote[id] = remoteItem
					nextBaseline[id] = webdavBaselineEntry{UpdatedAt: remoteItem.UpdatedAt, Deleted: true, DeletedAt: remoteItem.DeletedAt}
				}
				if hasLocal && scope != "settings" {
					delTS := nowMs
					if hasRemote && remoteItem.DeletedAt > 0 {
						delTS = remoteItem.DeletedAt
					}
					localDeletes = append(localDeletes, store.RecordMeta{Kind: scope, ID: id, DeletedAt: delTS})
					report.DeletedLocal++
				}
			}
			continue
		}

		// Bidirectional smart merge ("sync").
		remoteAlive := hasRemote && !remoteItem.Deleted
		remoteDeleted := hasRemote && remoteItem.Deleted
		localDeletedAt := int64(0)
		if !hasLocal && hasMeta && metaItem.DeletedAt > 0 {
			localDeletedAt = metaItem.DeletedAt
		}

		switch {
		case hasLocal && remoteAlive:
			if localItem.hash == remoteItem.Hash {
				ts := max(localItem.updatedAt, remoteItem.UpdatedAt)
				if ts <= 0 {
					ts = nowMs
				}
				rec := remoteItem
				rec.UpdatedAt = ts
				nextRemote[id] = rec
				nextBaseline[id] = webdavBaselineEntry{Hash: localItem.hash, UpdatedAt: ts}
				break
			}
			baseLocalHash := baseItem.LocalHash
			if baseLocalHash == "" {
				baseLocalHash = baseItem.Hash
			}
			localChanged := !hasBase || baseItem.Deleted || baseLocalHash != localItem.hash
			remoteChanged := !hasBase || baseItem.Deleted || baseItem.Hash != remoteItem.Hash
			// Neither side changed since last sync (e.g. intentional local hotkey rollback): keep steady.
			if hasBase && !localChanged && !remoteChanged {
				nextRemote[id] = remoteItem
				nextBaseline[id] = baseItem
				break
			}
			chooseLocal := false
			switch {
			case localChanged && !remoteChanged:
				chooseLocal = true
			case !localChanged && remoteChanged:
				chooseLocal = false
			default:
				// Both sides changed or no prior baseline: LWW by updatedAt (ties favor remote).
				if hasBase {
					report.Conflicts++
				}
				if scope == "settings" && !hasBase && localItem.hash == defaultPortableSettingsHash() {
					// Fresh device only touched machine-local settings (e.g. autostart / search dirs)
					// while portable preferences remain factory defaults: prefer cloud preferences.
					chooseLocal = false
				} else {
					chooseLocal = localItem.updatedAt > remoteItem.UpdatedAt
				}
			}
			if chooseLocal {
				ts := localItem.updatedAt
				if ts <= 0 {
					ts = nowMs
				}
				rec := remoteSyncRecord{
					ID:        id,
					Data:      bytes.Clone(localItem.data),
					Secret:    bytes.Clone(localItem.secret),
					Hash:      localItem.hash,
					UpdatedAt: ts,
				}
				nextRemote[id] = rec
				nextBaseline[id] = webdavBaselineEntry{Hash: rec.Hash, UpdatedAt: ts}
				report.Uploaded++
				remoteDirty = true
			} else {
				nextRemote[id] = remoteItem
				nextBaseline[id] = webdavBaselineEntry{Hash: remoteItem.Hash, UpdatedAt: remoteItem.UpdatedAt}
				if scope == "settings" {
					var ps portableSettings
					if err := json.Unmarshal(remoteItem.Data, &ps); err != nil {
						return report, prevBaseline, 0, false, 0, "", fmt.Errorf("云端设置数据无效：%w", err)
					}
					pulledPortableSettings = &ps
					pulledSettingsTS = remoteItem.UpdatedAt
				} else {
					localUpserts = append(localUpserts, store.SyncRecord{
						Kind:      scope,
						ID:        id,
						Data:      bytes.Clone(remoteItem.Data),
						Secret:    bytes.Clone(remoteItem.Secret),
						UpdatedAt: remoteItem.UpdatedAt,
					})
				}
				report.Downloaded++
			}

		case hasLocal && !remoteAlive:
			// Local exists; remote is either missing or marked deleted.
			remoteWasDeleted := remoteDeleted || (hasBase && !baseItem.Deleted && remoteFound)
			remoteDelTS := int64(0)
			if remoteDeleted {
				remoteDelTS = remoteItem.DeletedAt
			}
			localModifiedAfterDelete := hasBase && !baseItem.Deleted && localItem.hash != baseItem.Hash && localItem.updatedAt > remoteDelTS
			if scope != "settings" && remoteWasDeleted && !localModifiedAfterDelete {
				// Apply remote deletion locally.
				delTS := remoteDelTS
				if delTS <= 0 {
					delTS = nowMs
				}
				localDeletes = append(localDeletes, store.RecordMeta{Kind: scope, ID: id, DeletedAt: delTS})
				report.DeletedLocal++
				if delTS >= cutoffTombstone {
					nextRemote[id] = remoteSyncRecord{ID: id, UpdatedAt: delTS, Deleted: true, DeletedAt: delTS}
					nextBaseline[id] = webdavBaselineEntry{UpdatedAt: delTS, Deleted: true, DeletedAt: delTS}
				}
			} else {
				// Local addition or resurrection after remote delete -> upload.
				ts := localItem.updatedAt
				if ts <= 0 {
					ts = nowMs
				}
				if remoteDeleted && ts <= remoteDelTS {
					ts = nowMs
				}
				rec := remoteSyncRecord{
					ID:        id,
					Data:      bytes.Clone(localItem.data),
					Secret:    bytes.Clone(localItem.secret),
					Hash:      localItem.hash,
					UpdatedAt: ts,
				}
				nextRemote[id] = rec
				nextBaseline[id] = webdavBaselineEntry{Hash: rec.Hash, UpdatedAt: ts}
				report.Uploaded++
				remoteDirty = true
			}

		case !hasLocal && remoteAlive:
			// Remote exists; local is missing. Determine if deleted locally or newly added remotely.
			deletedLocally := (hasBase && !baseItem.Deleted) || localDeletedAt > 0
			remoteModifiedAfterLocalDel := localDeletedAt > 0 && remoteItem.UpdatedAt > localDeletedAt
			if scope != "settings" && deletedLocally && !remoteModifiedAfterLocalDel && (!hasBase || baseItem.Hash == remoteItem.Hash || localDeletedAt >= remoteItem.UpdatedAt) {
				delTS := localDeletedAt
				if delTS <= 0 {
					delTS = nowMs
				}
				nextRemote[id] = remoteSyncRecord{ID: id, UpdatedAt: delTS, Deleted: true, DeletedAt: delTS}
				nextBaseline[id] = webdavBaselineEntry{UpdatedAt: delTS, Deleted: true, DeletedAt: delTS}
				report.DeletedRemote++
				remoteDirty = true
			} else {
				// Pull remote record to local.
				nextRemote[id] = remoteItem
				nextBaseline[id] = webdavBaselineEntry{Hash: remoteItem.Hash, UpdatedAt: remoteItem.UpdatedAt}
				if scope == "settings" {
					var ps portableSettings
					if err := json.Unmarshal(remoteItem.Data, &ps); err != nil {
						return report, prevBaseline, 0, false, 0, "", fmt.Errorf("云端设置数据无效：%w", err)
					}
					pulledPortableSettings = &ps
					pulledSettingsTS = remoteItem.UpdatedAt
				} else {
					localUpserts = append(localUpserts, store.SyncRecord{
						Kind:      scope,
						ID:        id,
						Data:      bytes.Clone(remoteItem.Data),
						Secret:    bytes.Clone(remoteItem.Secret),
						UpdatedAt: remoteItem.UpdatedAt,
					})
				}
				report.Downloaded++
			}

		default:
			// Neither side has a live item; keep non-expired tombstone so other devices see the delete.
			delTS := int64(0)
			if remoteDeleted {
				delTS = max(delTS, remoteItem.DeletedAt)
			}
			if localDeletedAt > 0 {
				delTS = max(delTS, localDeletedAt)
			}
			if delTS >= cutoffTombstone {
				nextRemote[id] = remoteSyncRecord{ID: id, UpdatedAt: delTS, Deleted: true, DeletedAt: delTS}
				nextBaseline[id] = webdavBaselineEntry{UpdatedAt: delTS, Deleted: true, DeletedAt: delTS}
			} else if remoteDeleted {
				remoteDirty = true
			}
		}
	}

	// Validate all incoming local records before touching SQLite.
	for i, rec := range localUpserts {
		if err := validateBackupRecord(store.Record{
			Kind:   rec.Kind,
			ID:     rec.ID,
			Data:   rec.Data,
			Secret: string(rec.Secret),
		}); err != nil {
			store.ClearSyncRecords(localUpserts)
			return report, prevBaseline, 0, false, 0, "", fmt.Errorf("云端 %s 记录 #%d 校验未通过，已中止写入本机", scope, i+1)
		}
	}

	var notice string
	if rebuildNotice != "" {
		notice = rebuildNotice
	}
	var localWrites uint64
	// Apply local changes atomically under consistent lock order.
	if scope == "settings" && pulledPortableSettings != nil {
		actualLocalHash, writes, applyNotice, applyErr := s.applySyncedPortableSettings(ctx, *pulledPortableSettings, pulledSettingsTS)
		localWrites += writes
		if applyErr != nil {
			return report, prevBaseline, 0, false, localWrites, "", applyErr
		}
		if applyNotice != "" {
			notice = applyNotice
		}
		if entry, ok := nextBaseline["desktop"]; ok && actualLocalHash != "" && actualLocalHash != entry.Hash {
			entry.LocalHash = actualLocalHash
			nextBaseline["desktop"] = entry
		}
	} else if len(localUpserts) > 0 || len(localDeletes) > 0 {
		applyErr := s.applySyncedScopeRecords(ctx, scope, localUpserts, localDeletes)
		store.ClearSyncRecords(localUpserts)
		if applyErr != nil {
			return report, prevBaseline, 0, false, localWrites, "", applyErr
		}
		localWrites++
		if scope == "scene" {
			if scNotice := s.checkMissingSceneMiddlewares(ctx); scNotice != "" {
				notice = scNotice
			}
		}
	} else {
		store.ClearSyncRecords(localUpserts)
	}

	// Upload updated remote bundle if anything changed.
	liveRemoteCount := 0
	if remoteDirty {
		if ensureDirOnce != nil {
			if err := ensureDirOnce(); err != nil {
				return report, prevBaseline, 0, false, localWrites, notice, err
			}
		}
		outItems := make([]remoteSyncRecord, 0, len(nextRemote))
		for _, item := range nextRemote {
			if !item.Deleted {
				liveRemoteCount++
			}
			outItems = append(outItems, item)
		}
		sort.Slice(outItems, func(i, j int) bool { return outItems[i].ID < outItems[j].ID })
		bundle := remoteScopeBundle{
			Version:   webdavSyncBundleVersion,
			Scope:     scope,
			UpdatedAt: nowMs,
			DeviceID:  deviceID,
			Items:     outItems,
		}
		plain, err := json.Marshal(bundle)
		if err != nil {
			return report, prevBaseline, 0, false, localWrites, notice, err
		}
		defer clear(plain)
		encrypted, err := cs.Seal(ctx, plain)
		if err != nil {
			return report, prevBaseline, 0, false, localWrites, notice, err
		}
		if _, err := client.Put(ctx, scopeFileName(scope), encrypted); err != nil {
			return report, prevBaseline, 0, false, localWrites, notice, err
		}
	} else {
		for _, item := range nextRemote {
			if !item.Deleted {
				liveRemoteCount++
			}
		}
	}

	_ = s.store.PruneSyncTombstones(ctx, scope, cutoffTombstone)
	return report, nextBaseline, liveRemoteCount, remoteDirty, localWrites, notice, nil
}

func (s *Service) applySyncedScopeRecords(ctx context.Context, scope string, upserts []store.SyncRecord, deletes []store.RecordMeta) error {
	switch scope {
	case "middleware", "scene":
		if err := s.lockMiddleware(ctx); err != nil {
			return err
		}
		defer s.unlockMiddleware()
	case "config":
		s.configMu.Lock()
		defer s.configMu.Unlock()
	}
	return s.store.ApplySyncBatch(ctx, scope, upserts, deletes)
}

func (s *Service) applySyncedPortableSettings(ctx context.Context, portable portableSettings, ts int64) (string, uint64, string, error) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()

	previous, err := s.Settings(ctx)
	if err != nil {
		return "", 0, "", err
	}
	merged := mergePortableSettings(previous, portable)
	if err := validateSettings(merged); err != nil {
		return "", 0, "", fmt.Errorf("云端设置校验未通过：%w", err)
	}
	data, err := json.Marshal(merged)
	if err != nil {
		return "", 0, "", err
	}
	if err := s.store.ApplySyncBatch(ctx, "settings", []store.SyncRecord{{
		Kind:      "settings",
		ID:        "desktop",
		Data:      data,
		UpdatedAt: ts,
	}}, nil); err != nil {
		return "", 0, "", err
	}
	var writes uint64 = 1

	var notice string
	if s.platform != nil {
		s.platform.SetTrayBehavior(merged.MinimizeToTray, merged.CloseToTray)
		s.platform.SetWindowTheme(merged.Theme)
		s.platform.SetShellAssistantOptions(merged.QuickSwitchEnabled, merged.ExplorerTypeToSearchEnabled)
		if merged.Hotkey != previous.Hotkey || merged.QuickSearchHotkey != previous.QuickSearchHotkey || merged.QuickSearchHotkey2 != previous.QuickSearchHotkey2 {
			if err := s.platform.SetHotkeys(ctx, merged.Hotkey, merged.QuickSearchHotkey, merged.QuickSearchHotkey2); err != nil {
				merged.Hotkey = previous.Hotkey
				merged.QuickSearchHotkey = previous.QuickSearchHotkey
				merged.QuickSearchHotkey2 = previous.QuickSearchHotkey2
				if rbData, mErr := json.Marshal(merged); mErr == nil {
					if rbErr := s.store.ApplySyncBatch(ctx, "settings", []store.SyncRecord{{
						Kind:      "settings",
						ID:        "desktop",
						Data:      rbData,
						UpdatedAt: ts,
					}}, nil); rbErr == nil {
						writes++
					}
				}
				notice = "已同步通用设置，但远端快捷键在本机注册失败，已保留本机原快捷键"
			}
		}
		s.platform.NotifyQuickSearchSettingsChanged()
	}
	if merged.AuditRetentionDays != previous.AuditRetentionDays || merged.AuditMaxEntries != previous.AuditMaxEntries {
		_ = s.store.Prune(ctx, merged.AuditRetentionDays, merged.AuditMaxEntries)
	}
	s.wakeFavoriteSync()
	s.wakeUpdateCheck()

	actualPortableBytes, _ := json.Marshal(extractPortableSettings(merged))
	actualHash := computeSyncHash(actualPortableBytes, nil)
	return actualHash, writes, notice, nil
}

func (s *Service) checkMissingSceneMiddlewares(ctx context.Context) string {
	_, _, mws, scenes, err := s.cachedStoreRecords(ctx)
	if err != nil || len(scenes) == 0 {
		return ""
	}
	mwIDs := make(map[string]bool, len(mws))
	for _, m := range mws {
		mwIDs[m.ID] = true
	}
	missing := 0
	for _, sc := range scenes {
		for _, id := range sc.IDs {
			if !mwIDs[id] {
				missing++
				break
			}
		}
	}
	if missing > 0 {
		return fmt.Sprintf("有 %d 个组合场景引用的中间件在本机尚未登记，建议同时勾选中间件同步或在本机登记对应中间件", missing)
	}
	return ""
}

func (s *Service) updateRemoteManifest(ctx context.Context, client *webdav.Client, cs *store.SyncCipherSession, deviceID string, updates map[string]remoteManifestScope, existingBlob []byte, existingFound bool) error {
	manifest := remoteManifest{
		Version:   webdavSyncBundleVersion,
		UpdatedAt: time.Now().UnixMilli(),
		DeviceID:  deviceID,
		Scopes:    make(map[string]remoteManifestScope),
	}
	if existingFound && len(existingBlob) > 0 {
		if plain, decErr := cs.Open(ctx, existingBlob); decErr == nil {
			var existing remoteManifest
			if json.Unmarshal(plain, &existing) == nil && existing.Scopes != nil {
				for k, v := range existing.Scopes {
					manifest.Scopes[k] = v
				}
			}
			clear(plain)
		}
	}
	for k, v := range updates {
		manifest.Scopes[k] = v
	}
	plain, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	defer clear(plain)
	encrypted, err := cs.Seal(ctx, plain)
	if err != nil {
		return err
	}
	_, err = client.Put(ctx, webdavManifestFile, encrypted)
	return err
}

// RunWebDAVSync runs the background WebDAV auto-sync scheduler:
//   - optional startup pull/merge after a short delay
//   - optional debounced push/merge when local store records change
//   - optional periodic interval sync
func (s *Service) RunWebDAVSync(ctx context.Context) {
	s.webdavLastSyncedSeq.Store(s.store.WriteSeq())

	startupDelay := s.webdavStartupDelay
	if startupDelay <= 0 {
		startupDelay = defaultWebDAVStartDelay
	}
	debounceDur := s.webdavChangeDebounce
	if debounceDur <= 0 {
		debounceDur = defaultWebDAVDebounce
	}

	// Optional startup sync.
	startupTimer := time.NewTimer(startupDelay)
	select {
	case <-ctx.Done():
		startupTimer.Stop()
		return
	case <-startupTimer.C:
		if cfg, secrets, err := s.readWebDAVConfig(ctx); err == nil && cfg.Enabled && cfg.AutoSyncOnStartup && cfg.URL != "" && secrets.EncryptionPassword != "" && len(cfg.Scopes.enabledList()) > 0 {
			if _, err := s.SyncWebDAVNow(ctx, "sync", "startup"); err != nil && !errors.Is(err, context.Canceled) {
				fmt.Fprintln(os.Stderr, "EnvDock WebDAV startup sync:", err)
			}
		}
	}

	var (
		intervalTimer *time.Timer
		intervalC     <-chan time.Time
		debounceTimer *time.Timer
		debounceC     <-chan time.Time
		lastInterval  int
	)

	resetInterval := func(mins int) {
		if mins == lastInterval && (mins == 0 || intervalTimer != nil) {
			return
		}
		lastInterval = mins
		if intervalTimer != nil {
			if !intervalTimer.Stop() {
				select {
				case <-intervalTimer.C:
				default:
				}
			}
			intervalTimer = nil
			intervalC = nil
		}
		if mins > 0 {
			intervalTimer = time.NewTimer(time.Duration(mins) * time.Minute)
			intervalC = intervalTimer.C
		}
	}

	stopDebounce := func() {
		if debounceTimer != nil {
			if !debounceTimer.Stop() {
				select {
				case <-debounceTimer.C:
				default:
				}
			}
			debounceTimer = nil
			debounceC = nil
		}
	}

	defer func() {
		resetInterval(0)
		stopDebounce()
	}()

	refreshSchedule := func() (WebDAVSyncConfig, bool) {
		cfg, secrets, err := s.readWebDAVConfig(ctx)
		if err != nil || !cfg.Enabled || cfg.URL == "" || secrets.EncryptionPassword == "" || len(cfg.Scopes.enabledList()) == 0 {
			resetInterval(0)
			stopDebounce()
			return cfg, false
		}
		resetInterval(cfg.AutoSyncIntervalMins)
		return cfg, true
	}

	refreshSchedule()

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.webdavWake:
			cfg, ready := refreshSchedule()
			if !ready {
				continue
			}
			curSeq := s.store.WriteSeq()
			dirtyMask := s.webdavDirtyMask.Load()
			if cfg.AutoSyncOnChange && curSeq != s.webdavLastSyncedSeq.Load() && (dirtyMask&cfg.Scopes.bitMask()) != 0 {
				stopDebounce()
				debounceTimer = time.NewTimer(debounceDur)
				debounceC = debounceTimer.C
			}
		case <-debounceC:
			debounceTimer = nil
			debounceC = nil
			cfg, ready := refreshSchedule()
			if !ready || !cfg.AutoSyncOnChange {
				continue
			}
			if s.store.WriteSeq() == s.webdavLastSyncedSeq.Load() || (s.webdavDirtyMask.Load()&cfg.Scopes.bitMask()) == 0 {
				continue
			}
			if _, err := s.SyncWebDAVNow(ctx, "sync", "change"); err != nil && !errors.Is(err, context.Canceled) {
				fmt.Fprintln(os.Stderr, "EnvDock WebDAV change sync:", err)
			}
		case <-intervalC:
			intervalTimer = nil
			intervalC = nil
			lastInterval = 0
			cfg, secrets, err := s.readWebDAVConfig(ctx)
			if err != nil || !cfg.Enabled || cfg.URL == "" || secrets.EncryptionPassword == "" || len(cfg.Scopes.enabledList()) == 0 {
				resetInterval(0)
				stopDebounce()
				continue
			}
			if cfg.AutoSyncIntervalMins > 0 {
				if _, err := s.SyncWebDAVNow(ctx, "sync", "interval"); err != nil && !errors.Is(err, context.Canceled) {
					fmt.Fprintln(os.Stderr, "EnvDock WebDAV interval sync:", err)
				}
				resetInterval(cfg.AutoSyncIntervalMins)
			}
		}
	}
}
