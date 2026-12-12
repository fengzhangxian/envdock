package workbench

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"envdock/internal/store"
	"envdock/internal/winsys"
)

// Config 将连接地址与认证信息分开；列表及审计记录不解密密码。
type Config struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	Type        string        `json:"type"`
	Environment string        `json:"environment"`
	Address     string        `json:"address"`
	Username    string        `json:"username"`
	Password    *string       `json:"password,omitempty"`
	HasSecret   bool          `json:"hasSecret"`
	AIBlocked   bool          `json:"aiBlocked"`
	Note        string        `json:"note"`
	Fields      []ConfigField `json:"fields,omitempty"`
}

// ConfigField 是连接地址和认证之外的额外配置。Secret 为真时，值只保存在
// DPAPI 加密的秘密区，列表与普通记录只保留名称和标记。
type ConfigField struct {
	Name   string `json:"name"`
	Value  string `json:"value,omitempty"`
	Secret bool   `json:"secret,omitempty"`
}

type Favorite struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	URL         string   `json:"url"`
	Description string   `json:"description"`
	Group       string   `json:"group"`
	Tags        []string `json:"tags"`
}

type Scene struct {
	ID   string   `json:"id"`
	Name string   `json:"name"`
	IDs  []string `json:"ids"`
}

const DefaultQuickSearchHotkey = "Alt+Space"

type Settings struct {
	Theme  string `json:"theme"`
	Accent string `json:"accent"`
	// Glass 控制模糊强度；GlassTransparency 控制透明度。两者相互独立，取值范围均为 0–100。
	Glass              int     `json:"glass"`
	GlassTransparency  int     `json:"glassTransparency"`
	Font               string  `json:"font"`
	FontSize           int     `json:"fontSize"`
	LineHeight         float64 `json:"lineHeight"`
	Autostart          bool    `json:"autostart"`
	StartMinimized     bool    `json:"startMinimized"`
	Hotkey             string  `json:"hotkey"`
	QuickSearchHotkey  string  `json:"quickSearchHotkey"`
	QuickSearchHotkey2 string  `json:"quickSearchHotkey2"`
	MinimizeToTray     bool    `json:"minimizeToTray"`
	CloseToTray        bool    `json:"closeToTray"`
	AuditRetentionDays          int     `json:"auditRetentionDays"`
	AuditMaxEntries             int     `json:"auditMaxEntries"`
	FavoriteSyncEnabled         bool     `json:"favoriteSyncEnabled"`
	FavoriteSyncMode            string   `json:"favoriteSyncMode"` // "watch" (real-time file watcher, default) | "interval"
	FavoriteSyncIntervalMinutes int      `json:"favoriteSyncIntervalMinutes"`
	FavoriteSyncBrowsers        []string `json:"favoriteSyncBrowsers"` // selected browser IDs, e.g. ["chrome","edge","ego-lite"]
	FavoriteSyncChromeBookmarks bool     `json:"favoriteSyncChromeBookmarks"`
	FavoriteSyncChromeInfinity  bool     `json:"favoriteSyncChromeInfinity"`
	QuickSearchAppsEnabled      bool     `json:"quickSearchAppsEnabled"`
	QuickSearchFilesEnabled     bool     `json:"quickSearchFilesEnabled"`
	EverythingInstance          string   `json:"everythingInstance"`
	QuickSwitchEnabled          bool     `json:"quickSwitchEnabled"`
	ExplorerTypeToSearchEnabled bool     `json:"explorerTypeToSearchEnabled"`
	FileSearchExcludeNoise      bool     `json:"fileSearchExcludeNoise"`
	FileSearchPriorityDirs      []string `json:"fileSearchPriorityDirs"`
	FileSearchExcludeDirs       []string `json:"fileSearchExcludeDirs"`
	AutoCheckUpdates            bool     `json:"autoCheckUpdates"`
}

func Defaults() Settings {
	priorityDirs := winsys.DefaultPriorityDirs()
	if priorityDirs == nil {
		priorityDirs = []string{}
	}
	cfg := Settings{
		Theme: "dark", Accent: "teal", Glass: 36, Font: "system", FontSize: 14, LineHeight: 1.5,
		QuickSearchHotkey: DefaultQuickSearchHotkey, CloseToTray: true, AuditRetentionDays: 30, AuditMaxEntries: 10000,
		FavoriteSyncEnabled: false, FavoriteSyncMode: "watch", FavoriteSyncIntervalMinutes: 30, FavoriteSyncBrowsers: []string{"chrome"}, FavoriteSyncChromeBookmarks: true, FavoriteSyncChromeInfinity: true,
		QuickSearchAppsEnabled: true, QuickSearchFilesEnabled: true, EverythingInstance: "",
		QuickSwitchEnabled: true, ExplorerTypeToSearchEnabled: true, FileSearchExcludeNoise: true,
		FileSearchPriorityDirs: priorityDirs, FileSearchExcludeDirs: []string{},
		AutoCheckUpdates: true,
	}
	cfg.GlassTransparency = cfg.Glass
	return cfg
}

func decode[T any](raw json.RawMessage) (T, error) {
	var v T
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, errors.New("请求字段无效")
	}
	return v, nil
}

func newID() string { var p [16]byte; _, _ = rand.Read(p[:]); return hex.EncodeToString(p[:]) }

func record(kind, id string, v any) (store.Record, error) {
	b, err := json.Marshal(v)
	return store.Record{Kind: kind, ID: id, Data: b}, err
}

func put(ctx context.Context, s *store.Store, kind, id string, v any) error {
	r, err := record(kind, id, v)
	if err != nil {
		return err
	}
	return s.Put(ctx, r)
}

func get[T any](ctx context.Context, s *store.Store, kind, id string) (T, error) {
	var zero T
	if strings.TrimSpace(id) == "" {
		return zero, errors.New("缺少条目标识")
	}
	r, err := s.Get(ctx, kind, id)
	if err != nil {
		return zero, err
	}
	return decode[T](r.Data)
}

func list[T any](ctx context.Context, s *store.Store, kind string) ([]T, error) {
	rows, err := s.List(ctx, kind)
	if err != nil {
		return nil, err
	}
	vs := make([]T, 0, len(rows))
	for _, r := range rows {
		v, e := decode[T](r.Data)
		if e != nil {
			return nil, e
		}
		vs = append(vs, v)
	}
	return vs, nil
}

func validateText(s string, n int, required bool) bool {
	return len(s) <= n && (!required || strings.TrimSpace(s) != "") && !strings.ContainsRune(s, 0)
}

func validURL(input string) error {
	u, err := url.Parse(input)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return errors.New("请输入不含账号密码的 HTTP 或 HTTPS 地址")
	}
	return nil
}

func idForSave(ctx context.Context, s *store.Store, kind, id string) (string, error) {
	if id == "" {
		return newID(), nil
	}
	if _, err := s.Get(ctx, kind, id); err != nil {
		return "", err
	}
	return id, nil
}

func match(q string, values ...string) bool {
	for _, term := range strings.Fields(strings.ToLower(q)) {
		found := false
		for _, value := range values {
			if strings.Contains(strings.ToLower(value), term) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func validIDs(ids []string) error {
	if len(ids) == 0 || len(ids) > 200 {
		return errors.New("请选择 1 至 200 个条目")
	}
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !validateText(id, 128, true) || set[id] {
			return fmt.Errorf("无效或重复的条目标识")
		}
		set[id] = true
	}
	return nil
}

func wrapItems[T any](v []T) any { return map[string]any{"items": v} }
