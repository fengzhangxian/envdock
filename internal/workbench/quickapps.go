package workbench

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"envdock/internal/winsys"
)

const (
	appIndexRefreshTTL  = 5 * time.Minute
	appIconCacheDirName = "appicon-cache"
	maxAppIconBatchIDs  = 64
	maxAppIconBytes     = 128 << 10
	maxAppIconMemCount  = 256
	maxAppIconDiskCount = 400
)

// WarmQuickApps populates the local installed-application index in the background
// so the first Alt+Space quick search opens with zero scan delay.
func (s *Service) WarmQuickApps() {
	_, _ = s.getInstalledApps(false)
}

func (s *Service) cachedAppCount() int {
	s.appsMu.RLock()
	defer s.appsMu.RUnlock()
	return len(s.apps)
}

func (s *Service) getInstalledApps(forceRefresh bool) ([]winsys.InstalledApp, error) {
	s.appsMu.RLock()
	loaded := s.appsLoaded
	stale := time.Since(s.appsLoadedAt) > appIndexRefreshTTL
	refreshing := s.appsRefreshing
	snapshot := make([]winsys.InstalledApp, len(s.apps))
	copy(snapshot, s.apps)
	s.appsMu.RUnlock()

	if loaded && !forceRefresh {
		if stale && !refreshing {
			go s.refreshInstalledAppsAsync()
		}
		return snapshot, nil
	}

	return s.refreshInstalledAppsSync()
}

func (s *Service) refreshInstalledAppsAsync() {
	_, _ = s.refreshInstalledAppsSync()
}

func (s *Service) refreshInstalledAppsSync() ([]winsys.InstalledApp, error) {
	s.appsMu.Lock()
	if s.appsRefreshing {
		loaded := s.appsLoaded
		waitCh := s.appsRefreshDone
		snapshot := make([]winsys.InstalledApp, len(s.apps))
		copy(snapshot, s.apps)
		s.appsMu.Unlock()
		// If the very first warmup scan is still running, wait for it so the first
		// Alt+Space snapshot does not receive an empty app list.
		if !loaded && waitCh != nil {
			<-waitCh
			s.appsMu.RLock()
			snapshot = make([]winsys.InstalledApp, len(s.apps))
			copy(snapshot, s.apps)
			s.appsMu.RUnlock()
		}
		return snapshot, nil
	}
	s.appsRefreshing = true
	doneCh := make(chan struct{})
	s.appsRefreshDone = doneCh
	s.appsMu.Unlock()

	apps, err := winsys.DiscoverInstalledApps()
	if err == nil && len(apps) > 0 {
		winsys.RefreshInstalledEditorsWithApps(apps)
	}

	s.appsMu.Lock()
	s.appsRefreshing = false
	s.appsRefreshDone = nil
	if err == nil {
		if apps == nil {
			apps = []winsys.InstalledApp{}
		}
		byID := make(map[string]winsys.InstalledApp, len(apps))
		for _, a := range apps {
			byID[a.ID] = a
		}
		s.apps = apps
		s.appsByID = byID
		s.appsLoaded = true
		s.appsLoadedAt = time.Now()
		// Prune stale app icon cache entries for uninstalled/updated apps.
		if len(apps) > 0 {
			activeKeys := make(map[string]bool, len(apps))
			for _, a := range apps {
				activeKeys[appIconCacheKey(a)] = true
			}
			s.appIconMu.Lock()
			for k := range s.appIconMem {
				if !activeKeys[k] {
					delete(s.appIconMem, k)
				}
			}
			s.appIconMu.Unlock()
		}
	}
	snapshot := make([]winsys.InstalledApp, len(s.apps))
	copy(snapshot, s.apps)
	close(doneCh)
	s.appsMu.Unlock()

	return snapshot, err
}

func (s *Service) lookupInstalledApp(id string) (winsys.InstalledApp, bool) {
	s.appsMu.RLock()
	loaded := s.appsLoaded
	app, ok := s.appsByID[id]
	s.appsMu.RUnlock()
	if ok {
		return app, true
	}
	if !loaded {
		_, _ = s.getInstalledApps(false)
		s.appsMu.RLock()
		app, ok = s.appsByID[id]
		s.appsMu.RUnlock()
	}
	return app, ok
}

func (s *Service) quickAppIcons(raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		IDs []string `json:"ids"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if len(p.IDs) == 0 {
		return map[string]any{"icons": map[string]string{}}, nil
	}
	if len(p.IDs) > maxAppIconBatchIDs {
		p.IDs = p.IDs[:maxAppIconBatchIDs]
	}

	icons := make(map[string]string, len(p.IDs))
	missingTargets := make(map[string]string)
	missingKeys := make(map[string]string)

	for _, id := range p.IDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		app, ok := s.lookupInstalledApp(id)
		if !ok {
			continue
		}
		cacheKey := appIconCacheKey(app)
		if dataURL := s.readAppIconCache(cacheKey); dataURL != "" {
			icons[id] = dataURL
			continue
		}
		target := app.Launch
		if target == "" {
			target = app.TargetPath
		}
		if target != "" {
			missingTargets[id] = target
			missingKeys[id] = cacheKey
		}
	}

	if len(missingTargets) > 0 {
		extracted := winsys.ExtractShellIconsPNG(missingTargets, 48)
		for id, pngBytes := range extracted {
			if len(pngBytes) == 0 || len(pngBytes) > maxAppIconBytes {
				continue
			}
			dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
			icons[id] = dataURL
			s.writeAppIconCache(missingKeys[id], pngBytes, dataURL)
		}
	}

	return map[string]any{"icons": icons}, nil
}

func appIconCacheKey(app winsys.InstalledApp) string {
	sum := sha256.Sum256([]byte("v1|" + strings.ToLower(strings.TrimSpace(app.Launch)) + "|" + strings.ToLower(strings.TrimSpace(app.TargetPath))))
	return hex.EncodeToString(sum[:12])
}

func (s *Service) appIconCacheDir() string {
	dir := s.store.Dir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, appIconCacheDirName)
}

func (s *Service) readAppIconCache(key string) string {
	s.appIconMu.Lock()
	if s.appIconMem != nil {
		if v, ok := s.appIconMem[key]; ok {
			s.appIconMu.Unlock()
			return v
		}
	}
	s.appIconMu.Unlock()

	dir := s.appIconCacheDir()
	if dir == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(dir, key+".png"))
	if err != nil || len(raw) < 8 || len(raw) > maxAppIconBytes {
		return ""
	}
	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(raw)
	s.appIconMu.Lock()
	if s.appIconMem == nil {
		s.appIconMem = make(map[string]string)
	}
	if len(s.appIconMem) >= maxAppIconMemCount {
		s.evictAppIconMemLocked()
	}
	s.appIconMem[key] = dataURL
	s.appIconMu.Unlock()
	return dataURL
}

func (s *Service) evictAppIconMemLocked() {
	drop := len(s.appIconMem) - maxAppIconMemCount/2
	if drop <= 0 {
		drop = 1
	}
	for k := range s.appIconMem {
		delete(s.appIconMem, k)
		drop--
		if drop <= 0 {
			break
		}
	}
}

func (s *Service) writeAppIconCache(key string, pngBytes []byte, dataURL string) {
	s.appIconMu.Lock()
	if s.appIconMem == nil {
		s.appIconMem = make(map[string]string)
	}
	if len(s.appIconMem) >= maxAppIconMemCount {
		s.evictAppIconMemLocked()
	}
	s.appIconMem[key] = dataURL
	s.appIconMu.Unlock()

	dir := s.appIconCacheDir()
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return
	}
	dst := filepath.Join(dir, key+".png")
	tmpFile, err := os.CreateTemp(dir, ".appicon-*.tmp")
	if err != nil {
		return
	}
	tmpPath := tmpFile.Name()
	if _, err := tmpFile.Write(pngBytes); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	pruneAppIconDiskCache(dir)
}

func pruneAppIconDiskCache(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) <= maxAppIconDiskCount {
		return
	}
	type item struct {
		name  string
		mtime time.Time
	}
	files := make([]item, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".png") {
			continue
		}
		if info, err := e.Info(); err == nil {
			files = append(files, item{name: e.Name(), mtime: info.ModTime()})
		}
	}
	if len(files) <= maxAppIconDiskCount {
		return
	}
	// Remove oldest icons down to 300 entries.
	const keep = 300
	for i := 0; i < len(files)-1; i++ {
		for j := i + 1; j < len(files); j++ {
			if files[j].mtime.Before(files[i].mtime) {
				files[i], files[j] = files[j], files[i]
			}
		}
	}
	for _, f := range files[:len(files)-keep] {
		_ = os.Remove(filepath.Join(dir, f.name))
	}
}

func (s *Service) quickLaunchApp(raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		ID      string `json:"id"`
		AsAdmin bool   `json:"asAdmin"`
	}](raw)
	if err != nil {
		return nil, err
	}
	id := strings.TrimSpace(p.ID)
	if id == "" {
		return nil, errors.New("缺少应用标识")
	}
	app, ok := s.lookupInstalledApp(id)
	if !ok {
		return nil, errors.New("未找到该应用，请尝试刷新应用索引")
	}
	target := app.Launch
	if p.AsAdmin && app.TargetPath != "" {
		target = app.TargetPath
	}
	return done, winsys.LaunchDesktopTarget(target, "", "", p.AsAdmin)
}

func validateExistingLocalPath(rawPath string) (string, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || len(trimmed) > 4096 || strings.ContainsAny(trimmed, "\x00\r\n\"") {
		return "", errors.New("文件路径无效")
	}
	clean := filepath.Clean(trimmed)
	if !filepath.IsAbs(clean) {
		return "", errors.New("仅支持打开本机绝对路径")
	}
	if _, err := os.Stat(clean); err != nil {
		return "", errors.New("文件或目录不存在，可能已被移动或删除")
	}
	return clean, nil
}

func (s *Service) quickOpenPath(raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		Path string `json:"path"`
	}](raw)
	if err != nil {
		return nil, err
	}
	clean, err := validateExistingLocalPath(p.Path)
	if err != nil {
		return nil, err
	}
	return done, winsys.OpenPath(clean)
}

func (s *Service) quickRevealPath(raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		Path string `json:"path"`
	}](raw)
	if err != nil {
		return nil, err
	}
	clean, err := validateExistingLocalPath(p.Path)
	if err != nil {
		return nil, err
	}
	return done, winsys.RevealInExplorer(clean)
}

func validateExistingLocalPaths(paths []string, maxCount int) ([]string, error) {
	if len(paths) == 0 {
		return nil, errors.New("文件路径无效")
	}
	if maxCount <= 0 {
		maxCount = 200
	}
	seen := make(map[string]bool, len(paths))
	out := make([]string, 0, min(len(paths), maxCount))
	for _, raw := range paths {
		clean, err := validateExistingLocalPath(raw)
		if err != nil {
			return nil, err
		}
		key := strings.ToLower(clean)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, clean)
		if len(out) >= maxCount {
			break
		}
	}
	if len(out) == 0 {
		return nil, errors.New("文件路径无效")
	}
	return out, nil
}

func (s *Service) quickStartFileDrag(raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		Path  string   `json:"path"`
		Paths []string `json:"paths"`
	}](raw)
	if err != nil {
		return nil, err
	}
	inputPaths := p.Paths
	if len(inputPaths) == 0 && strings.TrimSpace(p.Path) != "" {
		inputPaths = []string{p.Path}
	}
	cleanPaths, err := validateExistingLocalPaths(inputPaths, 200)
	if err != nil {
		return nil, err
	}
	// Grant foreground rights while quickWindow is still active, then hide it
	// synchronously so WebView2 drops capture and exposes the target window
	// before SHDoDragDrop starts pumping mouse coordinates.
	s.platform.MarkQuickDragPending()
	if err := winsys.PrepareFileDrag(); err != nil {
		s.platform.EndQuickDrag(false)
		return nil, err
	}
	s.platform.BeginQuickDrag()
	dropped, dragErr := winsys.StartFilesDrag(cleanPaths)
	s.platform.EndQuickDrag(dropped)
	if dragErr != nil {
		return nil, dragErr
	}
	return map[string]any{"ok": true, "dropped": dropped}, nil
}

func (s *Service) quickCopyFile(raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		Path  string   `json:"path"`
		Paths []string `json:"paths"`
	}](raw)
	if err != nil {
		return nil, err
	}
	inputPaths := p.Paths
	if len(inputPaths) == 0 && strings.TrimSpace(p.Path) != "" {
		inputPaths = []string{p.Path}
	}
	cleanPaths, err := validateExistingLocalPaths(inputPaths, 500)
	if err != nil {
		return nil, err
	}
	return done, winsys.CopyFilesToClipboard(cleanPaths)
}

func (s *Service) quickFileAction(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		Action     string   `json:"action"`
		Path       string   `json:"path"`
		Paths      []string `json:"paths"`
		EditorID   string   `json:"editorId"`
		TargetHWND uint64   `json:"targetHwnd"`
	}](raw)
	if err != nil {
		return nil, err
	}
	inputPaths := p.Paths
	if len(inputPaths) == 0 && strings.TrimSpace(p.Path) != "" {
		inputPaths = []string{p.Path}
	}
	cleanPaths, err := validateExistingLocalPaths(inputPaths, 200)
	if err != nil {
		return nil, err
	}
	clean := cleanPaths[0]
	switch strings.TrimSpace(p.Action) {
	case "open":
		if len(cleanPaths) > 1 {
			limit := min(len(cleanPaths), 10)
			for _, itemPath := range cleanPaths[:limit] {
				if err := winsys.OpenPath(itemPath); err != nil {
					return nil, err
				}
			}
			return done, nil
		}
		return done, winsys.OpenPath(clean)
	case "reveal":
		return done, winsys.RevealInExplorer(clean)
	case "openTerminal":
		return done, winsys.OpenInTerminal(clean)
	case "openEditor":
		return done, winsys.OpenFilesWithEditor(strings.TrimSpace(p.EditorID), cleanPaths)
	case "openWith":
		return done, winsys.OpenWithDialog(clean)
	case "properties":
		return done, winsys.OpenFileProperties(clean)
	case "contextMenu":
		// Grant foreground activation to the Medium-Integrity broker while
		// quickWindow is still foreground, hide quickWindow synchronously so
		// it never blocks clicks over the native menu, and restore on error.
		s.platform.MarkQuickDragPending()
		if err := winsys.PrepareFileDrag(); err != nil {
			s.platform.EndQuickDrag(false)
			return nil, err
		}
		s.platform.BeginQuickDrag()
		err := winsys.ShowNativeContextMenu(clean, 0, 0)
		s.platform.EndQuickDrag(err == nil)
		return done, err
	case "recycle":
		return done, winsys.MoveFilesToRecycleBin(cleanPaths)
	case "copyFile":
		return done, winsys.CopyFilesToClipboard(cleanPaths)
	case "copyPath":
		return done, s.platform.WriteClipboard(ctx, strings.Join(cleanPaths, "\r\n"))
	case "copyName":
		names := make([]string, 0, len(cleanPaths))
		for _, itemPath := range cleanPaths {
			names = append(names, filepath.Base(itemPath))
		}
		return done, s.platform.WriteClipboard(ctx, strings.Join(names, "\r\n"))
	case "copyDir":
		return done, s.platform.WriteClipboard(ctx, filepath.Dir(clean))
	case "selectInExplorer":
		hwnd := uintptr(p.TargetHWND)
		if hwnd == 0 {
			hwnd = s.platform.LastExplorerHWND()
		}
		if hwnd == 0 {
			return done, winsys.RevealInExplorer(clean)
		}
		if err := winsys.SelectItemInExplorer(hwnd, clean); err != nil {
			return done, winsys.RevealInExplorer(clean)
		}
		return done, nil
	case "navigateExplorer":
		hwnd := uintptr(p.TargetHWND)
		if hwnd == 0 {
			hwnd = s.platform.LastExplorerHWND()
		}
		if hwnd == 0 {
			return done, winsys.OpenPath(clean)
		}
		return done, winsys.NavigateExplorer(hwnd, clean)
	case "navigateDialog":
		hwnd := uintptr(p.TargetHWND)
		if hwnd == 0 {
			if info, ok := s.platform.ActiveDialogInfo(); ok {
				hwnd = info.HWND
			}
		}
		if hwnd == 0 {
			return nil, errors.New("当前没有活跃的打开/保存文件对话框")
		}
		s.platform.HideQuickSearch(0)
		return done, winsys.NavigateFileDialog(hwnd, clean)
	default:
		return nil, errors.New("不支持的文件动作")
	}
}

func (s *Service) quickExplorerContext(raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		HWND uint64 `json:"hwnd"`
		Dir  string `json:"dir"`
	}](raw)
	if err != nil {
		return nil, err
	}
	hwnd := uintptr(p.HWND)
	if hwnd == 0 {
		hwnd = s.platform.LastExplorerHWND()
	}
	dir := strings.TrimSpace(p.Dir)
	if dir == "" && hwnd != 0 {
		dir = winsys.ExplorerFolderForHWND(hwnd)
	}
	if dir == "" {
		return map[string]any{
			"hwnd":    uint64(hwnd),
			"dir":     "",
			"dirName": "",
			"items":   []winsys.DirectoryItem{},
		}, nil
	}
	clean, err := validateExistingLocalPath(dir)
	if err != nil {
		return nil, err
	}
	items, err := winsys.ListDirectoryItems(clean, 2500)
	if err != nil {
		return nil, err
	}
	dirName := filepath.Base(clean)
	if dirName == "" || dirName == "." || dirName == `\` {
		dirName = clean
	}
	return map[string]any{
		"hwnd":    uint64(hwnd),
		"dir":     clean,
		"dirName": dirName,
		"items":   items,
	}, nil
}

func (s *Service) quickSwitchContext(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		DialogHWND uint64 `json:"dialogHwnd"`
	}](raw)
	if err != nil {
		return nil, err
	}
	var dlg *winsys.FileDialogInfo
	if p.DialogHWND != 0 {
		if info, ok := winsys.InspectFileDialog(uintptr(p.DialogHWND)); ok {
			dlg = &info
		}
	}
	if dlg == nil {
		if info, ok := s.platform.ActiveDialogInfo(); ok {
			dlg = &info
		}
	}
	settings := s.storedSettingsFallback(ctx)
	explorers := winsys.ListExplorerFolders(s.platform.LastExplorerHWND())
	if explorers == nil {
		explorers = []winsys.ExplorerFolder{}
	}
	priority := settings.FileSearchPriorityDirs
	if priority == nil {
		priority = []string{}
	}
	return map[string]any{
		"dialog":          dlg,
		"explorerFolders": explorers,
		"priorityDirs":    priority,
	}, nil
}

func (s *Service) quickSearchFiles(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		Query    string `json:"query"`
		Offset   int    `json:"offset"`
		Limit    int    `json:"limit"`
		ScopeDir string `json:"scopeDir"`
	}](raw)
	if err != nil {
		return nil, err
	}
	settings := s.storedSettingsFallback(ctx)
	if !settings.QuickSearchFilesEnabled {
		return map[string]any{
			"enabled":   false,
			"available": false,
			"offset":    0,
			"hasMore":   false,
			"total":     0,
			"items":     []winsys.FileSearchItem{},
		}, nil
	}
	query := strings.TrimSpace(p.Query)
	if !validateText(query, 512, false) {
		return nil, errors.New("文件搜索关键词无效或过长")
	}
	offset := p.Offset
	if offset < 0 {
		offset = 0
	}
	if offset > 5000 {
		offset = 5000
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 30
	}
	if limit > 80 {
		limit = 80
	}

	rules := winsys.FileSearchRules{
		PriorityDirs: settings.FileSearchPriorityDirs,
		ExcludeDirs:  settings.FileSearchExcludeDirs,
		ExcludeNoise: settings.FileSearchExcludeNoise,
	}
	effectiveQuery := query
	if scope := strings.TrimSpace(p.ScopeDir); scope != "" {
		cleanScope, scopeErr := validateExistingLocalPath(scope)
		if scopeErr != nil {
			return nil, scopeErr
		}
		if !strings.HasSuffix(cleanScope, `\`) {
			cleanScope += `\`
		}
		// Scope Everything recursively under cleanScope without global excludes.
		// Wrap expanded query in <...> so user OR operators ('|') cannot escape scope.
		rules = winsys.FileSearchRules{}
		if query != "" {
			effectiveQuery = `path:"` + cleanScope + `" <` + winsys.ExpandEverythingPinyinQuery(query) + `>`
		} else {
			effectiveQuery = `path:"` + cleanScope + `"`
		}
	}

	qctx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	res, err := winsys.QueryEverythingWithRules(qctx, effectiveQuery, offset, limit, settings.EverythingInstance, rules)
	if err != nil {
		return nil, err
	}
	hasMore := offset+len(res.Items) < res.Total
	return map[string]any{
		"enabled":   true,
		"available": res.Available,
		"instance":  res.Instance,
		"offset":    offset,
		"hasMore":   hasMore,
		"total":     res.Total,
		"items":     res.Items,
	}, nil
}

func (s *Service) quickEverythingStatus(ctx context.Context, raw json.RawMessage) (any, error) {
	inst := s.resolveEverythingInstance(ctx, raw)
	return winsys.DetectEverything(inst), nil
}

func (s *Service) quickStartEverything(ctx context.Context, raw json.RawMessage) (any, error) {
	inst := s.resolveEverythingInstance(ctx, raw)
	st, err := winsys.StartEverything(ctx, inst)
	if err != nil {
		return nil, err
	}
	return st, nil
}

func (s *Service) quickInstallEverything(ctx context.Context, raw json.RawMessage) (any, error) {
	inst := s.resolveEverythingInstance(ctx, raw)
	// Use background context for the install so hiding the quick search bar does
	// not abort an in-progress silent installation mid-way.
	st, err := winsys.InstallEverything(context.Background(), inst)
	if err != nil {
		return nil, err
	}
	return st, nil
}

func (s *Service) resolveEverythingInstance(ctx context.Context, raw json.RawMessage) string {
	if len(raw) > 0 {
		if decoded, err := decode[struct {
			Instance *string `json:"instance"`
		}](raw); err == nil && decoded.Instance != nil {
			return strings.TrimSpace(*decoded.Instance)
		}
	}
	return s.storedSettingsFallback(ctx).EverythingInstance
}
