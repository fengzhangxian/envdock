package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"envdock/internal/middleware"
	"envdock/internal/winsys"
)

const (
	quickUsageFileName = "quicksearch-usage.json"
	maxQuickUsageItems = 500
)

// UsageStat tracks local quick-search usage frequency and recency for ranking.
// Keys are opaque identifiers (e.g. "config:<id>"), never secret values.
type UsageStat struct {
	Count    int   `json:"count"`
	LastUsed int64 `json:"lastUsed"`
}

func (s *Service) quickSearch(ctx context.Context, action string, raw json.RawMessage) (any, error) {
	switch action {
	case "quick.snapshot":
		return s.quickSnapshot(ctx)
	case "quick.middlewareStatus":
		return s.listMiddleware(ctx)
	case "quick.favicons":
		return s.quickFavicons(ctx, raw)
	case "quick.appIcons":
		return s.quickAppIcons(raw)
	case "quick.searchFiles":
		return s.quickSearchFiles(ctx, raw)
	case "quick.launchApp":
		return s.quickLaunchApp(raw)
	case "quick.openPath":
		return s.quickOpenPath(raw)
	case "quick.revealPath":
		return s.quickRevealPath(raw)
	case "quick.startFileDrag":
		return s.quickStartFileDrag(raw)
	case "quick.copyFile":
		return s.quickCopyFile(raw)
	case "quick.fileAction":
		return s.quickFileAction(ctx, raw)
	case "quick.explorerContext":
		return s.quickExplorerContext(raw)
	case "quick.quickSwitchContext":
		return s.quickSwitchContext(ctx, raw)
	case "quick.refreshApps":
		apps, err := s.getInstalledApps(true)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "count": len(apps)}, nil
	case "quick.everythingStatus":
		return s.quickEverythingStatus(ctx, raw)
	case "quick.startEverything":
		return s.quickStartEverything(ctx, raw)
	case "quick.installEverything":
		return s.quickInstallEverything(ctx, raw)
	case "quick.recordUse":
		p, err := decode[struct {
			Key string `json:"key"`
		}](raw)
		if err != nil {
			return nil, err
		}
		key := strings.TrimSpace(p.Key)
		if !validateText(key, 256, true) {
			return nil, errors.New("无效的使用统计标识")
		}
		stat := s.recordQuickUse(key)
		return stat, nil
	case "quick.openURL":
		p, err := decode[struct {
			URL string `json:"url"`
		}](raw)
		if err != nil {
			return nil, err
		}
		target, err := normalizeQuickURL(p.URL)
		if err != nil {
			return nil, err
		}
		return done, openURL(target)
	case "quick.copy":
		return s.quickCopy(ctx, raw)
	case "quick.hide":
		var p struct {
			Gen uint64 `json:"gen"`
		}
		if len(raw) > 0 {
			if decoded, err := decode[struct {
				Gen uint64 `json:"gen"`
			}](raw); err == nil {
				p = decoded
			}
		}
		s.platform.HideQuickSearch(p.Gen)
		return done, nil
	case "quick.resize":
		p, err := decode[struct {
			Width  int    `json:"width"`
			Height int    `json:"height"`
			Seq    uint64 `json:"seq"`
			Gen    uint64 `json:"gen"`
		}](raw)
		if err != nil {
			return nil, err
		}
		if p.Width < 320 || p.Width > 1400 || p.Height < 48 || p.Height > 1000 {
			return nil, errors.New("快速搜索窗口尺寸超出允许范围")
		}
		applied := s.platform.ResizeQuickSearch(p.Width, p.Height, p.Seq, p.Gen)
		return map[string]any{"ok": true, "applied": applied}, nil
	case "quick.openMain":
		p, err := decode[struct {
			Page  string `json:"page"`
			Query string `json:"query"`
			Scope string `json:"scope"`
		}](raw)
		if err != nil {
			return nil, err
		}
		if p.Page != "" {
			switch p.Page {
			case "middleware", "config", "env", "favorite", "mcp", "audit", "backup", "settings":
			default:
				return nil, errors.New("目标页面无效")
			}
		}
		if p.Scope != "" && p.Scope != "user" && p.Scope != "system" {
			return nil, errors.New("环境变量作用域无效")
		}
		if !validateText(p.Query, 200, false) {
			return nil, errors.New("搜索词过长或无效")
		}
		s.platform.OpenMainWindow(p.Page, p.Query, p.Scope)
		return done, nil
	default:
		return nil, errors.New("未知快速搜索操作")
	}
}

func (s *Service) quickSnapshot(ctx context.Context) (any, error) {
	var (
		configs     []Config
		favorites   []Favorite
		middlewares any
		scenes      []Scene
		envUser     []winsys.Variable
		envSystem   []winsys.Variable
		settings    Settings
		usage       map[string]UsageStat
		apps        []winsys.InstalledApp
		firstErr    error
		errMu       sync.Mutex
		wg          sync.WaitGroup
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		errMu.Unlock()
	}

	wg.Add(8)
	go func() {
		defer wg.Done()
		if items, err := s.getInstalledApps(false); err == nil && items != nil {
			apps = items
		} else {
			apps = []winsys.InstalledApp{}
		}
	}()
	go func() {
		defer wg.Done()
		s.configMu.RLock()
		defer s.configMu.RUnlock()
		items, err := list[Config](ctx, s.store, "config")
		if err != nil {
			recordErr(err)
			return
		}
		configs = items
	}()
	go func() {
		defer wg.Done()
		items, err := list[Favorite](ctx, s.store, "favorite")
		if err != nil {
			recordErr(err)
			return
		}
		favorites = items
	}()
	go func() {
		defer wg.Done()
		// 秒开：先直接读已登记中间件元数据，不阻塞在 SCM/TCP 探活上；
		// 前端随后异步调用 quick.middlewareStatus 补充实时运行状态与端口。
		instances, err := list[middleware.Instance](ctx, s.store, "middleware")
		if err != nil {
			middlewares = map[string]any{"items": []middlewareRow{}}
			return
		}
		rows := make([]middlewareRow, 0, len(instances))
		for _, inst := range instances {
			rows = append(rows, middlewareRow{
				Instance: inst,
				Status:   "unknown",
				Ports:    []int{},
			})
		}
		middlewares = map[string]any{"items": rows}
	}()
	go func() {
		defer wg.Done()
		items, err := list[Scene](ctx, s.store, "scene")
		if err != nil {
			scenes = []Scene{}
			return
		}
		scenes = items
	}()
	go func() {
		defer wg.Done()
		if items, err := winsys.ListEnv("user", ""); err == nil && items != nil {
			envUser = items
		} else {
			envUser = []winsys.Variable{}
		}
		if items, err := winsys.ListEnv("system", ""); err == nil && items != nil {
			envSystem = items
		} else {
			envSystem = []winsys.Variable{}
		}
	}()
	go func() {
		defer wg.Done()
		// 跳过 winsys.Autostart()/schtasks.exe 派生，保证快速搜索低延迟。
		settings = s.storedSettingsFallback(ctx)
	}()
	go func() {
		defer wg.Done()
		usage = s.loadQuickUsage()
	}()
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}

	var mwItems any = []middlewareRow{}
	if wrapped, ok := middlewares.(map[string]any); ok {
		if listVal, ok := wrapped["items"]; ok && listVal != nil {
			mwItems = listVal
		}
	}

	editors := winsys.DetectInstalledEditorsWithApps(apps)
	if !settings.QuickSearchAppsEnabled {
		apps = []winsys.InstalledApp{}
	}
	everythingStatus := winsys.EverythingStatus{Available: false, Label: "已关闭"}
	if settings.QuickSearchFilesEnabled {
		everythingStatus = winsys.DetectEverything(settings.EverythingInstance)
	}

	var activeDialog *winsys.FileDialogInfo
	if info, ok := s.platform.ActiveDialogInfo(); ok {
		activeDialog = &info
	}

	return map[string]any{
		"configs":                configs,
		"favorites":              favorites,
		"middlewares":            mwItems,
		"scenes":                 scenes,
		"envUser":                envUser,
		"envSystem":              envSystem,
		"apps":                   apps,
		"editors":                editors,
		"activeDialog":           activeDialog,
		"everythingStatus":       everythingStatus,
		"settings":               settings,
		"usage":                  usage,
		"faviconEpoch":           s.faviconEpoch.Load(),
		"quickSearchHotkeyError": s.platform.QuickSearchHotkeyError(),
	}, nil
}

func (s *Service) quickCopy(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		Kind  string `json:"kind"`
		ID    string `json:"id"`
		Field string `json:"field"`
		Text  string `json:"text"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if p.Kind == "configSecret" {
		s.configMu.RLock()
		defer s.configMu.RUnlock()
		v, err := get[Config](ctx, s.store, "config", p.ID)
		if err != nil {
			return nil, err
		}
		if !v.HasSecret {
			return nil, errors.New("此配置未保存秘密内容")
		}
		blob, err := s.store.Reveal(ctx, "config", v.ID)
		if err != nil {
			return nil, err
		}
		secret := decodeConfigSecret(blob)
		if p.Field == "" {
			if secret.Password == "" {
				return nil, errors.New("此配置未设置密码")
			}
			return done, s.platform.WriteClipboard(ctx, secret.Password)
		}
		value, ok := secret.Fields[p.Field]
		if !ok || value == "" {
			return nil, fmt.Errorf("未找到敏感字段「%s」的值", p.Field)
		}
		return done, s.platform.WriteClipboard(ctx, value)
	}
	if !validateText(p.Text, 1<<20, false) {
		return nil, errors.New("复制内容无效或过长")
	}
	return done, s.platform.WriteClipboard(ctx, p.Text)
}

func normalizeQuickURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("请输入网址")
	}
	if !strings.Contains(trimmed, "://") {
		if strings.ContainsAny(trimmed, " \t\r\n") {
			return "", errors.New("请输入不含空格的有效网址")
		}
		lower := strings.ToLower(trimmed)
		hostPart := trimmed
		if idx := strings.IndexAny(hostPart, "/?#"); idx >= 0 {
			hostPart = hostPart[:idx]
		}
		hostOnly := hostPart
		if h, _, err := net.SplitHostPort(hostPart); err == nil {
			hostOnly = h
		}
		ip := net.ParseIP(strings.Trim(hostOnly, "[]"))
		switch {
		case lower == "localhost" || strings.HasPrefix(lower, "localhost:") || strings.HasPrefix(lower, "localhost/") || strings.HasPrefix(lower, "localhost?"):
			trimmed = "http://" + trimmed
		case ip != nil && (ip.IsLoopback() || ip.IsPrivate()):
			trimmed = "http://" + trimmed
		case strings.Contains(hostOnly, "."):
			trimmed = "https://" + trimmed
		}
	}
	if err := validURL(trimmed); err != nil {
		return "", err
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

func (s *Service) quickUsagePath() string {
	dir := s.store.Dir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, quickUsageFileName)
}

func (s *Service) loadQuickUsage() map[string]UsageStat {
	s.usageMu.Lock()
	defer s.usageMu.Unlock()
	if !s.usageLoaded {
		s.usage = make(map[string]UsageStat)
		s.usageLoaded = true
		if path := s.quickUsagePath(); path != "" {
			if data, err := os.ReadFile(path); err == nil && len(data) <= 512<<10 {
				var parsed map[string]UsageStat
				if json.Unmarshal(data, &parsed) == nil && parsed != nil {
					s.usage = parsed
				}
			}
		}
	}
	copied := make(map[string]UsageStat, len(s.usage))
	for k, v := range s.usage {
		copied[k] = v
	}
	return copied
}

func (s *Service) recordQuickUse(key string) UsageStat {
	_ = s.loadQuickUsage()
	s.usageMu.Lock()
	defer s.usageMu.Unlock()
	stat := s.usage[key]
	stat.Count++
	stat.LastUsed = time.Now().Unix()
	s.usage[key] = stat

	if len(s.usage) > maxQuickUsageItems {
		type entry struct {
			key  string
			last int64
		}
		entries := make([]entry, 0, len(s.usage))
		for k, v := range s.usage {
			entries = append(entries, entry{k, v.LastUsed})
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].last > entries[j].last })
		trimmed := make(map[string]UsageStat, maxQuickUsageItems)
		for _, e := range entries[:maxQuickUsageItems] {
			trimmed[e.key] = s.usage[e.key]
		}
		s.usage = trimmed
	}

	if path := s.quickUsagePath(); path != "" {
		if data, err := json.Marshal(s.usage); err == nil {
			tmp := path + ".tmp"
			if os.WriteFile(tmp, data, 0600) == nil {
				_ = os.Rename(tmp, path)
			}
		}
	}
	return stat
}
