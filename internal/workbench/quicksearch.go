package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"envdock/internal/middleware"
	"envdock/internal/winsys"
)

const (
	quickUsageFileName          = "quicksearch-usage.json"
	maxQuickUsageItems          = 600
	maxQuickUsageQueriesPerItem = 12
)

// UsageStat tracks local quick-search usage frequency, recency, and learned
// query affinity for ranking. Keys are opaque identifiers (e.g. "config:<id>"),
// never secret values.
type UsageStat struct {
	Count    int            `json:"count"`
	LastUsed int64          `json:"lastUsed"`
	Queries  map[string]int `json:"queries,omitempty"`
	Path     string         `json:"path,omitempty"` // original-cased local path for file: entries
}

func (s *Service) quickSearch(ctx context.Context, action string, raw json.RawMessage) (any, error) {
	switch action {
	case "quick.snapshot":
		return s.quickSnapshotRequest(ctx, raw)
	case "quick.middlewareStatus":
		return s.listMiddleware(ctx)
	case "quick.favicons":
		return s.quickFavicons(ctx, raw)
	case "quick.appIcons":
		return s.quickAppIcons(raw)
	case "quick.fileIcons":
		return s.quickFileIcons(raw)
	case "quick.filePreview":
		return s.quickFilePreview(raw)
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
	case "quick.everythingIndexOverview":
		return s.quickEverythingIndexOverview(ctx, raw)
	case "quick.syncEverythingFolders":
		return s.quickSyncEverythingFolders(ctx, raw)
	case "quick.recordUse":
		p, err := decode[struct {
			Key   string `json:"key"`
			Query string `json:"query"`
		}](raw)
		if err != nil {
			return nil, err
		}
		key := strings.TrimSpace(p.Key)
		if !validateText(key, 600, true) {
			return nil, errors.New("无效的使用统计标识")
		}
		stat := s.recordQuickUse(key, p.Query)
		return stat, nil
	case "quick.resetUse":
		p, err := decode[struct {
			Key string `json:"key"`
		}](raw)
		if err != nil {
			return nil, err
		}
		key := strings.TrimSpace(p.Key)
		if !validateText(key, 600, true) {
			return nil, errors.New("无效的使用统计标识")
		}
		s.resetQuickUse(key)
		return done, nil
	case "quick.excludeDir":
		return s.quickExcludeDir(ctx, raw)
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
		if p.Width < 320 || p.Width > 1400 || p.Height < 44 || p.Height > 1000 {
			return nil, errors.New("快速搜索窗口尺寸超出允许范围")
		}
		applied := s.platform.ResizeQuickSearch(p.Width, p.Height, p.Seq, p.Gen)
		return map[string]any{"ok": true, "applied": applied}, nil
	case "quick.expandDialogDock":
		p, err := decode[struct {
			Width  int    `json:"width"`
			Height int    `json:"height"`
			Gen    uint64 `json:"gen"`
		}](raw)
		if err != nil {
			return nil, err
		}
		maxH, applied := s.platform.ExpandDialogDock(p.Width, p.Height, p.Gen)
		return map[string]any{"ok": true, "applied": applied, "maxHeight": maxH}, nil
	case "quick.collapseDialogDock":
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
		collapsed := s.platform.CollapseDialogDock(p.Gen)
		return map[string]any{"ok": true, "collapsed": collapsed}, nil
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

const (
	quickEnvCacheTTL        = 30 * time.Second
	quickEverythingCacheTTL = 5 * time.Second
	quickRecentFilesTTL     = 30 * time.Second
)

type quickUsageSnapshot struct {
	usage       map[string]UsageStat
	fileUsage   map[string]winsys.FileUsageStat
	recentFiles []winsys.FileSearchItem
	recentAt    time.Time
}

func (s *Service) invalidateEnvCache() {
	s.envCacheMu.Lock()
	s.envCacheAt = time.Time{}
	s.envCacheMu.Unlock()
	s.snapshotEpoch.Add(1)
}

func (s *Service) cachedEnvLists() ([]winsys.Variable, []winsys.Variable) {
	s.envCacheMu.Lock()
	if !s.envCacheAt.IsZero() && time.Since(s.envCacheAt) < quickEnvCacheTTL {
		u, sys := s.envUserCache, s.envSystemCache
		s.envCacheMu.Unlock()
		return u, sys
	}
	s.envCacheMu.Unlock()

	var envUser, envSystem []winsys.Variable
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if items, err := winsys.ListEnv("user", ""); err == nil && items != nil {
			envUser = items
		} else {
			envUser = []winsys.Variable{}
		}
	}()
	go func() {
		defer wg.Done()
		if items, err := winsys.ListEnv("system", ""); err == nil && items != nil {
			envSystem = items
		} else {
			envSystem = []winsys.Variable{}
		}
	}()
	wg.Wait()

	s.envCacheMu.Lock()
	s.envUserCache = envUser
	s.envSystemCache = envSystem
	s.envCacheAt = time.Now()
	s.envCacheMu.Unlock()
	return envUser, envSystem
}

func (s *Service) cachedEverythingStatus(customInstance string, force bool) winsys.EverythingStatus {
	inst := strings.TrimSpace(customInstance)
	if !force {
		s.evStatusMu.Lock()
		if !s.evStatusAt.IsZero() && s.evStatusInst == inst && time.Since(s.evStatusAt) < quickEverythingCacheTTL {
			st := s.evStatusCache
			s.evStatusMu.Unlock()
			return st
		}
		s.evStatusMu.Unlock()
	}
	st := winsys.DetectEverything(inst)
	s.evStatusMu.Lock()
	changed := s.evStatusCache.Available != st.Available ||
		s.evStatusCache.Installed != st.Installed ||
		s.evStatusCache.Instance != st.Instance ||
		strings.Join(s.evStatusCache.UnindexedDrives, "\x00") != strings.Join(st.UnindexedDrives, "\x00")
	s.evStatusCache = st
	s.evStatusInst = inst
	s.evStatusAt = time.Now()
	s.evStatusMu.Unlock()
	if changed {
		s.snapshotEpoch.Add(1)
	}
	return st
}

func (s *Service) currentQuickSnapshotEpoch() uint64 {
	// Combine monotonic counters cleanly so any mutation immediately invalidates client cache.
	return (s.store.WriteSeq() << 24) ^ (s.snapshotEpoch.Load() << 8) ^ (s.faviconEpoch.Load() & 0xff) ^ 1
}

func (s *Service) cachedStoreRecords(ctx context.Context) ([]Config, []Favorite, []middlewareRow, []Scene, error) {
	if s.store == nil {
		// Panic on the caller goroutine (not inside child goroutines) so Service.call's
		// top-level recover() cleanly converts a nil store into an error instead of crashing.
		panic("workbench: store is nil")
	}
	seq := s.store.WriteSeq()
	s.snapshotCacheMu.Lock()
	if s.snapshotStoreSeq == seq && s.snapshotConfigs != nil {
		cfgs, favs, mws, scs := s.snapshotConfigs, s.snapshotFavorites, s.snapshotMiddlewares, s.snapshotScenes
		s.snapshotCacheMu.Unlock()
		return cfgs, favs, mws, scs, nil
	}
	s.snapshotCacheMu.Unlock()

	var (
		configs     []Config
		favorites   []Favorite
		middlewares []middlewareRow
		scenes      []Scene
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
	wg.Add(4)
	go func() {
		defer wg.Done()
		s.configMu.RLock()
		defer s.configMu.RUnlock()
		items, err := list[Config](ctx, s.store, "config")
		if err != nil {
			recordErr(err)
			return
		}
		if items == nil {
			items = []Config{}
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
		if items == nil {
			items = []Favorite{}
		}
		favorites = items
	}()
	go func() {
		defer wg.Done()
		instances, err := list[middleware.Instance](ctx, s.store, "middleware")
		if err != nil {
			middlewares = []middlewareRow{}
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
		middlewares = rows
	}()
	go func() {
		defer wg.Done()
		items, err := list[Scene](ctx, s.store, "scene")
		if err != nil || items == nil {
			scenes = []Scene{}
			return
		}
		scenes = items
	}()
	wg.Wait()
	if firstErr != nil {
		return nil, nil, nil, nil, firstErr
	}

	s.snapshotCacheMu.Lock()
	if s.store.WriteSeq() == seq {
		s.snapshotStoreSeq = seq
		s.snapshotConfigs = configs
		s.snapshotFavorites = favorites
		s.snapshotMiddlewares = middlewares
		s.snapshotScenes = scenes
	}
	s.snapshotCacheMu.Unlock()
	return configs, favorites, middlewares, scenes, nil
}

func (s *Service) quickSnapshotRequest(ctx context.Context, raw json.RawMessage) (any, error) {
	var sinceEpoch uint64
	if len(raw) > 2 {
		if p, err := decode[struct {
			SinceEpoch uint64 `json:"sinceEpoch"`
		}](raw); err == nil {
			sinceEpoch = p.SinceEpoch
		}
	}
	if sinceEpoch != 0 {
		var activeDialog *winsys.FileDialogInfo
		if info, ok := s.platform.ActiveDialogInfo(); ok {
			activeDialog = &info
		}
		curEpoch := s.currentQuickSnapshotEpoch()
		if sinceEpoch == curEpoch {
			return map[string]any{
				"unchanged":              true,
				"snapshotEpoch":          curEpoch,
				"faviconEpoch":           s.faviconEpoch.Load(),
				"activeDialog":           activeDialog,
				"quickSearchHotkeyError": s.platform.QuickSearchHotkeyError(),
			}, nil
		}
	}
	return s.quickSnapshot(ctx)
}

func (s *Service) quickSnapshot(ctx context.Context) (any, error) {
	settings := s.storedSettingsFallback(ctx)

	var (
		configs          []Config
		favorites        []Favorite
		mwItems          []middlewareRow
		scenes           []Scene
		envUser          []winsys.Variable
		envSystem        []winsys.Variable
		apps             []winsys.InstalledApp
		everythingStatus winsys.EverythingStatus
		usageSnap        *quickUsageSnapshot
		firstErr         error
		wg               sync.WaitGroup
	)

	wg.Add(4)
	go func() {
		defer wg.Done()
		if !settings.QuickSearchAppsEnabled {
			apps = []winsys.InstalledApp{}
			return
		}
		if items, err := s.getInstalledApps(false); err == nil && items != nil {
			apps = items
		} else {
			apps = []winsys.InstalledApp{}
		}
	}()
	go func() {
		defer wg.Done()
		var err error
		configs, favorites, mwItems, scenes, err = s.cachedStoreRecords(ctx)
		if err != nil {
			firstErr = err
		}
	}()
	go func() {
		defer wg.Done()
		envUser, envSystem = s.cachedEnvLists()
	}()
	go func() {
		defer wg.Done()
		if settings.QuickSearchFilesEnabled {
			everythingStatus = s.cachedEverythingStatus(settings.EverythingInstance, false)
			if everythingStatus.Available {
				winsys.WarmEverythingIndex(settings.EverythingInstance)
			}
		} else {
			everythingStatus = winsys.EverythingStatus{Available: false, Label: "已关闭"}
		}
		usageSnap = s.loadQuickUsageSnapshot(settings.QuickSearchFilesEnabled)
	}()
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}

	editors := winsys.DetectInstalledEditorsWithApps(apps)
	var activeDialog *winsys.FileDialogInfo
	if info, ok := s.platform.ActiveDialogInfo(); ok {
		activeDialog = &info
	}

	recentFiles := []winsys.FileSearchItem{}
	var usage map[string]UsageStat
	if usageSnap != nil {
		usage = usageSnap.usage
		if settings.QuickSearchFilesEnabled && len(usageSnap.recentFiles) > 0 {
			recentFiles = usageSnap.recentFiles
		}
	}
	if usage == nil {
		usage = map[string]UsageStat{}
	}

	return map[string]any{
		"platform":               runtime.GOOS,
		"snapshotEpoch":          s.currentQuickSnapshotEpoch(),
		"configs":                configs,
		"favorites":              favorites,
		"middlewares":            mwItems,
		"scenes":                 scenes,
		"envUser":                envUser,
		"envSystem":              envSystem,
		"apps":                   apps,
		"recentFiles":            recentFiles,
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

func normalizeQuickUsageKey(raw string) (normKey, rawFilePath string) {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "file:") {
		p := strings.TrimSpace(trimmed[len("file:"):])
		if p != "" {
			clean := filepath.Clean(p)
			return "file:" + strings.ToLower(clean), clean
		}
	}
	return trimmed, ""
}

func normalizeQuickUsageQuery(raw string) string {
	q := strings.ToLower(strings.TrimSpace(raw))
	if q == "" {
		return ""
	}
	runes := []rune(q)
	if len(runes) > 48 {
		q = string(runes[:48])
	}
	return q
}

func cloneUsageStat(v UsageStat) UsageStat {
	out := UsageStat{
		Count:    v.Count,
		LastUsed: v.LastUsed,
		Path:     v.Path,
	}
	if len(v.Queries) > 0 {
		out.Queries = make(map[string]int, len(v.Queries))
		for q, c := range v.Queries {
			out.Queries[q] = c
		}
	}
	return out
}

func buildQuickUsageSnapshotLocked(usage map[string]UsageStat, prevRecent []winsys.FileSearchItem, prevRecentAt time.Time, refreshRecent bool) *quickUsageSnapshot {
	copied := make(map[string]UsageStat, len(usage))
	fileUsage := make(map[string]winsys.FileUsageStat)
	for k, v := range usage {
		cloned := cloneUsageStat(v)
		copied[k] = cloned
		if strings.HasPrefix(k, "file:") && cloned.Count > 0 {
			lowPath := strings.TrimPrefix(k, "file:")
			if lowPath != "" {
				fileUsage[lowPath] = winsys.FileUsageStat{
					Count:    cloned.Count,
					LastUsed: cloned.LastUsed,
					Queries:  cloned.Queries,
					RawPath:  cloned.Path,
				}
			}
		}
	}
	recent := prevRecent
	recentAt := prevRecentAt
	if refreshRecent {
		recent = quickRecentFiles(copied, 12)
		if recent == nil {
			recent = []winsys.FileSearchItem{}
		}
		recentAt = time.Now()
	}
	return &quickUsageSnapshot{
		usage:       copied,
		fileUsage:   fileUsage,
		recentFiles: recent,
		recentAt:    recentAt,
	}
}

func (s *Service) ensureQuickUsageLoadedLocked() {
	if s.usageLoaded {
		return
	}
	s.usage = make(map[string]UsageStat)
	s.usageLoaded = true
	if path := s.quickUsagePath(); path != "" {
		if data, err := os.ReadFile(path); err == nil && len(data) <= 1<<20 {
			var parsed map[string]UsageStat
			if json.Unmarshal(data, &parsed) == nil && parsed != nil {
				for k, v := range parsed {
					nk, fp := normalizeQuickUsageKey(k)
					if nk == "" || v.Count <= 0 {
						continue
					}
					existing := s.usage[nk]
					existing.Count += v.Count
					if v.LastUsed > existing.LastUsed {
						existing.LastUsed = v.LastUsed
					}
					if existing.Path == "" {
						if v.Path != "" {
							existing.Path = filepath.Clean(v.Path)
						} else if fp != "" {
							existing.Path = fp
						}
					}
					if len(v.Queries) > 0 {
						if existing.Queries == nil {
							existing.Queries = make(map[string]int, len(v.Queries))
						}
						for q, c := range v.Queries {
							nq := normalizeQuickUsageQuery(q)
							if nq != "" && c > 0 {
								existing.Queries[nq] += c
							}
						}
					}
					s.usage[nk] = existing
				}
			}
		}
	}
}

// loadQuickUsageSnapshot returns an immutable copy-on-write snapshot of usage,
// pre-built fileUsage ranking map, and TTL-cached recentFiles with zero locks
// or allocations on the hot path.
func (s *Service) loadQuickUsageSnapshot(needRecentFiles bool) *quickUsageSnapshot {
	if snap := s.usageSnap.Load(); snap != nil {
		if !needRecentFiles || (!snap.recentAt.IsZero() && time.Since(snap.recentAt) < quickRecentFilesTTL) {
			return snap
		}
	}
	s.usageMu.Lock()
	s.ensureQuickUsageLoadedLocked()
	prev := s.usageSnap.Load()
	var prevRecent []winsys.FileSearchItem
	var prevAt time.Time
	if prev != nil {
		prevRecent = prev.recentFiles
		prevAt = prev.recentAt
	}
	refreshRecent := needRecentFiles && (prevAt.IsZero() || time.Since(prevAt) >= quickRecentFilesTTL)
	snap := buildQuickUsageSnapshotLocked(s.usage, prevRecent, prevAt, refreshRecent)
	s.usageSnap.Store(snap)
	s.usageMu.Unlock()
	return snap
}

func (s *Service) loadQuickUsage() map[string]UsageStat {
	return s.loadQuickUsageSnapshot(false).usage
}

func (s *Service) persistQuickUsageBytes(path string, data []byte) {
	if path == "" || len(data) == 0 {
		return
	}
	tmp := path + ".tmp"
	if os.WriteFile(tmp, data, 0600) == nil {
		_ = os.Rename(tmp, path)
	}
}

func trimUsageQueries(queries map[string]int) {
	if len(queries) <= maxQuickUsageQueriesPerItem {
		return
	}
	type qe struct {
		q string
		c int
	}
	list := make([]qe, 0, len(queries))
	for q, c := range queries {
		list = append(list, qe{q, c})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].c != list[j].c {
			return list[i].c > list[j].c
		}
		return list[i].q < list[j].q
	})
	for _, drop := range list[maxQuickUsageQueriesPerItem:] {
		delete(queries, drop.q)
	}
}

func (s *Service) recordQuickUse(rawKey, rawQuery string) UsageStat {
	normKey, filePath := normalizeQuickUsageKey(rawKey)
	if normKey == "" {
		return UsageStat{}
	}
	normQuery := normalizeQuickUsageQuery(rawQuery)
	now := time.Now().Unix()

	s.usageMu.Lock()
	s.ensureQuickUsageLoadedLocked()
	stat := s.usage[normKey]
	stat.Count++
	stat.LastUsed = now
	if filePath != "" {
		stat.Path = filePath
	}
	if normQuery != "" {
		if stat.Queries == nil {
			stat.Queries = make(map[string]int, 4)
		}
		stat.Queries[normQuery]++
		trimUsageQueries(stat.Queries)
	}
	s.usage[normKey] = stat

	if len(s.usage) > maxQuickUsageItems {
		type entry struct {
			key   string
			score float64
		}
		entries := make([]entry, 0, len(s.usage))
		for k, v := range s.usage {
			ageDays := float64(max(0, now-v.LastUsed)) / 86400.0
			frecency := math.Log2(float64(v.Count)+1)*18.0 + 30.0/(1.0+ageDays/7.0)
			entries = append(entries, entry{k, frecency})
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].score > entries[j].score })
		trimmed := make(map[string]UsageStat, maxQuickUsageItems)
		for _, e := range entries[:maxQuickUsageItems] {
			trimmed[e.key] = s.usage[e.key]
		}
		s.usage = trimmed
	}

	// Mark recentFiles stale when a file entry changed so next snapshot refreshes cleanly.
	var prevRecent []winsys.FileSearchItem
	var prevAt time.Time
	if prev := s.usageSnap.Load(); prev != nil && !strings.HasPrefix(normKey, "file:") {
		prevRecent = prev.recentFiles
		prevAt = prev.recentAt
	}
	snap := buildQuickUsageSnapshotLocked(s.usage, prevRecent, prevAt, false)
	s.usageSnap.Store(snap)
	s.snapshotEpoch.Add(1)
	s.scheduleUsageFlushLocked()
	result := cloneUsageStat(stat)
	s.usageMu.Unlock()
	return result
}

func (s *Service) scheduleUsageFlushLocked() {
	if s.quickUsagePath() == "" {
		return
	}
	if s.usageFlushTimer != nil {
		s.usageFlushTimer.Reset(500 * time.Millisecond)
		return
	}
	s.usageFlushTimer = time.AfterFunc(500*time.Millisecond, func() {
		s.usageMu.Lock()
		path := s.quickUsagePath()
		var data []byte
		if path != "" && s.usageLoaded {
			data, _ = json.Marshal(s.usage)
		}
		s.usageMu.Unlock()
		if len(data) > 0 {
			s.persistQuickUsageBytes(path, data)
		}
	})
}

func (s *Service) resetQuickUse(rawKey string) {
	normKey, _ := normalizeQuickUsageKey(rawKey)
	if normKey == "" {
		return
	}
	s.usageMu.Lock()
	s.ensureQuickUsageLoadedLocked()
	if _, existed := s.usage[normKey]; !existed {
		s.usageMu.Unlock()
		return
	}
	delete(s.usage, normKey)
	snap := buildQuickUsageSnapshotLocked(s.usage, nil, time.Time{}, false)
	s.usageSnap.Store(snap)
	s.snapshotEpoch.Add(1)
	path := s.quickUsagePath()
	var data []byte
	if path != "" {
		data, _ = json.Marshal(s.usage)
	}
	s.usageMu.Unlock()

	if len(data) > 0 {
		s.persistQuickUsageBytes(path, data)
	}
}

func quickRecentFiles(usage map[string]UsageStat, maxCount int) []winsys.FileSearchItem {
	if len(usage) == 0 || maxCount <= 0 {
		return nil
	}
	now := time.Now().Unix()
	type cand struct {
		path  string
		score float64
	}
	var cands []cand
	for k, v := range usage {
		if !strings.HasPrefix(k, "file:") || v.Count <= 0 {
			continue
		}
		p := v.Path
		if p == "" {
			p = strings.TrimPrefix(k, "file:")
		}
		if p == "" {
			continue
		}
		ageDays := float64(max(0, now-v.LastUsed)) / 86400.0
		score := math.Log2(float64(v.Count)+1)*18.0 + 30.0/(1.0+ageDays/7.0)
		cands = append(cands, cand{path: p, score: score})
	}
	if len(cands) == 0 {
		return nil
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].score > cands[j].score })
	if len(cands) > maxCount*2 {
		cands = cands[:maxCount*2]
	}
	out := make([]winsys.FileSearchItem, 0, min(maxCount, len(cands)))
	for _, c := range cands {
		if len(out) >= maxCount {
			break
		}
		info, err := os.Stat(c.path)
		if err != nil {
			continue
		}
		size := info.Size()
		if info.IsDir() {
			size = -1
		}
		out = append(out, winsys.FileSearchItem{
			Name:       filepath.Base(c.path),
			Dir:        filepath.Dir(c.path),
			Path:       c.path,
			IsDir:      info.IsDir(),
			Size:       size,
			ModifiedAt: info.ModTime().Unix(),
		})
	}
	return out
}
