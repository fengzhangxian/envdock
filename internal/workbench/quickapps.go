package workbench

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"envdock/internal/winsys"
)

const (
	appIndexRefreshTTL  = 5 * time.Minute
	appIconCacheDirName = "appicon-cache"
	maxAppIconBatchIDs  = 64
	maxAppIconBytes     = 128 << 10
	maxAppIconMemCount  = 512
	maxAppIconDiskCount = 600
)

// WarmQuickApps populates the local installed-application index and
// Everything Hanzi Pinyin index in the background so the first Alt+Space quick
// search opens with zero scan delay.
func (s *Service) WarmQuickApps() {
	go func() {
		cfg := s.storedSettingsFallback(context.Background())
		if cfg.QuickSearchFilesEnabled {
			winsys.WarmEverythingIndex(cfg.EverythingInstance)
		}
	}()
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
	shared := s.apps
	s.appsMu.RUnlock()

	if loaded && !forceRefresh {
		if stale && !refreshing {
			go s.refreshInstalledAppsAsync()
		}
		return shared, nil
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
		s.snapshotEpoch.Add(1)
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
	// Deduplicate shell icon extraction by cacheKey so shared icons (e.g.
	// Windows Settings ms-settings:* entries) are extracted only once per batch.
	missingTargets := make(map[string]string)   // cacheKey -> shell target
	missingIDsByKey := make(map[string][]string) // cacheKey -> app IDs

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
		if s.isAppIconMiss(cacheKey) {
			continue
		}
		target := strings.TrimSpace(app.IconTarget)
		if target == "" {
			target = app.Launch
		}
		if target == "" {
			target = app.TargetPath
		}
		if target != "" {
			if _, exists := missingTargets[cacheKey]; !exists {
				missingTargets[cacheKey] = target
			}
			missingIDsByKey[cacheKey] = append(missingIDsByKey[cacheKey], id)
		}
	}

	if len(missingTargets) > 0 {
		extracted := winsys.ExtractShellIconsPNG(missingTargets, 48)
		for cacheKey := range missingTargets {
			pngBytes := extracted[cacheKey]
			if len(pngBytes) == 0 || len(pngBytes) > maxAppIconBytes {
				s.markAppIconMiss(cacheKey)
				continue
			}
			dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
			s.writeAppIconCache(cacheKey, pngBytes, dataURL)
			for _, id := range missingIDsByKey[cacheKey] {
				icons[id] = dataURL
			}
		}
	}

	return map[string]any{"icons": icons}, nil
}

const maxFileIconBatchPaths = 32

func supportsNativeFileIcon(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".exe", ".lnk", ".ico", ".scr", ".appref-ms", ".app", ".icns":
		return true
	default:
		return false
	}
}

func (s *Service) quickFileIcons(raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		Paths []string `json:"paths"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if len(p.Paths) == 0 {
		return map[string]any{"icons": map[string]string{}}, nil
	}
	if len(p.Paths) > maxFileIconBatchPaths {
		p.Paths = p.Paths[:maxFileIconBatchPaths]
	}

	icons := make(map[string]string, len(p.Paths))
	missingTargets := make(map[string]string)
	missingKeys := make(map[string]string)

	for _, rawPath := range p.Paths {
		trimmed := strings.TrimSpace(rawPath)
		if trimmed == "" || !supportsNativeFileIcon(trimmed) {
			continue
		}
		clean, info, pathErr := validateExistingLocalPathWithInfo(trimmed)
		if pathErr != nil || (info.IsDir() && !strings.EqualFold(filepath.Ext(clean), ".app")) {
			continue
		}
		cacheKey := fileIconCacheKey(clean, info.ModTime().Unix())
		if dataURL := s.readAppIconCache(cacheKey); dataURL != "" {
			icons[trimmed] = dataURL
			continue
		}
		if s.isAppIconMiss(cacheKey) {
			continue
		}
		missingTargets[trimmed] = clean
		missingKeys[trimmed] = cacheKey
	}

	if len(missingTargets) > 0 {
		extracted := winsys.ExtractShellIconsPNG(missingTargets, 48)
		for rawPath, cacheKey := range missingKeys {
			pngBytes := extracted[rawPath]
			if len(pngBytes) == 0 || len(pngBytes) > maxAppIconBytes {
				s.markAppIconMiss(cacheKey)
				continue
			}
			dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
			icons[rawPath] = dataURL
			s.writeAppIconCache(cacheKey, pngBytes, dataURL)
		}
	}

	return map[string]any{"icons": icons}, nil
}

func fileIconCacheKey(cleanPath string, modUnix int64) string {
	sum := sha256.Sum256([]byte("file-v1|" + strings.ToLower(cleanPath) + "|" + strconv.FormatInt(modUnix, 10)))
	return hex.EncodeToString(sum[:12])
}

const (
	maxPreviewImageBytes    = 3 << 20  // 3 MB cap for inline image preview
	maxPreviewTextBytes     = 8192     // 8 KB sample for plain text/code preview
	maxPreviewMarkdownBytes = 64 << 10 // 64 KB scan for Markdown/Mermaid preview
	maxPreviewTextLines     = 36
	maxPreviewTextRunes     = 4000
	maxPreviewMarkdownRunes = 16000
	maxPreviewMermaidBlocks = 6
	maxPreviewMermaidChars  = 12000
)

var previewImageMIME = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
	".bmp":  "image/bmp",
	".ico":  "image/x-icon",
	".svg":  "image/svg+xml",
}

var previewTextExts = map[string]bool{
	".md": true, ".mdx": true, ".markdown": true, ".mmd": true, ".mermaid": true, ".rst": true, ".adoc": true,
	".txt": true, ".log": true, ".out": true, ".diff": true, ".patch": true, ".srt": true, ".vtt": true,
	".sql": true, ".json": true, ".jsonc": true, ".yaml": true, ".yml": true, ".toml": true, ".xml": true,
	".ini": true, ".conf": true, ".cfg": true, ".env": true, ".properties": true, ".gradle": true, ".url": true,
	".csv": true, ".tsv": true, ".gitignore": true, ".editorconfig": true,
	".go": true, ".js": true, ".mjs": true, ".cjs": true, ".ts": true, ".tsx": true, ".jsx": true,
	".py": true, ".java": true, ".kt": true, ".kts": true, ".c": true, ".cpp": true, ".cc": true, ".h": true, ".hpp": true,
	".cs": true, ".rs": true, ".rb": true, ".php": true, ".swift": true, ".scala": true, ".lua": true,
	".vue": true, ".svelte": true, ".html": true, ".htm": true, ".css": true, ".scss": true, ".less": true,
	".sh": true, ".bash": true, ".zsh": true, ".ps1": true, ".bat": true, ".cmd": true, ".vbs": true, ".reg": true,
}

func isPreviewableTextFile(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	if ext != "" && previewTextExts[ext] {
		return true
	}
	base := strings.ToLower(filepath.Base(name))
	switch base {
	case "readme", "changelog", "license", "notice", "makefile", "dockerfile":
		return true
	}
	return strings.HasPrefix(base, ".env")
}

func extractMermaidBlocks(markdown string) []string {
	lines := strings.Split(markdown, "\n")
	var blocks []string
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	var cur []string
	for _, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if !inFence {
			if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
				ch := trimmed[0]
				n := 0
				for n < len(trimmed) && trimmed[n] == ch {
					n++
				}
				lang := strings.ToLower(strings.TrimSpace(trimmed[n:]))
				if lang == "mermaid" || strings.HasPrefix(lang, "mermaid ") {
					inFence = true
					fenceChar = ch
					fenceLen = n
					cur = cur[:0]
				}
			}
			continue
		}
		// Closing fence: at least fenceLen of the same fenceChar and nothing else.
		if len(trimmed) >= fenceLen && trimmed[0] == fenceChar {
			allSame := true
			for i := 0; i < len(trimmed); i++ {
				if trimmed[i] != fenceChar {
					allSame = false
					break
				}
			}
			if allSame {
				inFence = false
				code := strings.TrimSpace(strings.Join(cur, "\n"))
				if code != "" && len(code) <= maxPreviewMermaidChars {
					blocks = append(blocks, code)
					if len(blocks) >= maxPreviewMermaidBlocks {
						break
					}
				}
				continue
			}
		}
		cur = append(cur, rawLine)
	}
	return blocks
}

type cachedFilePreview struct {
	modUnix int64
	size    int64
	value   map[string]any
}

func (s *Service) quickFilePreview(raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		Path string `json:"path"`
	}](raw)
	if err != nil {
		return nil, err
	}
	clean, info, err := validateExistingLocalPathWithInfo(p.Path)
	if err != nil || info.IsDir() {
		return map[string]any{"kind": "none"}, nil
	}
	cacheKey := strings.ToLower(clean)
	modUnix := info.ModTime().Unix()
	size := info.Size()
	s.previewMu.Lock()
	if ent, ok := s.previewCache[cacheKey]; ok && ent.modUnix == modUnix && ent.size == size {
		val := ent.value
		s.previewMu.Unlock()
		return val, nil
	}
	s.previewMu.Unlock()

	res := buildQuickFilePreview(clean, info)
	s.previewMu.Lock()
	if s.previewCache == nil {
		s.previewCache = make(map[string]cachedFilePreview, 32)
	}
	if len(s.previewCache) >= 32 {
		clear(s.previewCache)
	}
	s.previewCache[cacheKey] = cachedFilePreview{modUnix: modUnix, size: size, value: res}
	s.previewMu.Unlock()
	return res, nil
}

func buildQuickFilePreview(clean string, info os.FileInfo) map[string]any {
	ext := strings.ToLower(filepath.Ext(clean))
	if mime, ok := previewImageMIME[ext]; ok {
		if info.Size() == 0 {
			return map[string]any{"kind": "none"}
		}
		if info.Size() > maxPreviewImageBytes {
			return map[string]any{
				"kind":    "tooLarge",
				"size":    info.Size(),
				"message": "图片超过 3 MB，请直接打开查看",
			}
		}
		data, readErr := os.ReadFile(clean)
		if readErr != nil || len(data) == 0 {
			return map[string]any{"kind": "none"}
		}
		return map[string]any{
			"kind":    "image",
			"mime":    mime,
			"size":    info.Size(),
			"dataURL": "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data),
		}
	}

	if !isPreviewableTextFile(clean) {
		return map[string]any{"kind": "none"}
	}
	isStandaloneMermaid := ext == ".mmd" || ext == ".mermaid"
	isMarkdown := ext == ".md" || ext == ".mdx" || ext == ".markdown"
	readLimit := maxPreviewTextBytes
	if isStandaloneMermaid || isMarkdown {
		readLimit = maxPreviewMarkdownBytes
	}
	f, err := os.Open(clean)
	if err != nil {
		return map[string]any{"kind": "none"}
	}
	defer f.Close()
	buf := make([]byte, readLimit+1)
	n, readErr := io.ReadFull(f, buf)
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		return map[string]any{"kind": "none"}
	}
	if n == 0 {
		return map[string]any{
			"kind":      "text",
			"text":      "",
			"truncated": false,
			"lines":     0,
			"size":      info.Size(),
		}
	}
	truncatedByBytes := n > readLimit
	sample := buf[:min(n, readLimit)]
	for _, b := range sample {
		if b == 0 {
			return map[string]any{"kind": "none"}
		}
	}
	if len(sample) >= 3 && sample[0] == 0xEF && sample[1] == 0xBB && sample[2] == 0xBF {
		sample = sample[3:]
	}
	if truncatedByBytes {
		for trim := 0; trim < 4 && len(sample) > 0 && !utf8.Valid(sample); trim++ {
			sample = sample[:len(sample)-1]
		}
	}
	if !utf8.Valid(sample) {
		return map[string]any{"kind": "none"}
	}
	fullText := strings.ReplaceAll(string(sample), "\r\n", "\n")
	fullText = strings.ReplaceAll(fullText, "\r", "\n")

	var mermaidBlocks []string
	if isStandaloneMermaid {
		if code := strings.TrimSpace(fullText); code != "" && len(code) <= maxPreviewMermaidChars {
			mermaidBlocks = []string{code}
		}
	} else if isMarkdown {
		mermaidBlocks = extractMermaidBlocks(fullText)
	}

	if isMarkdown {
		truncated := truncatedByBytes
		mdText := fullText
		if runes := []rune(mdText); len(runes) > maxPreviewMarkdownRunes {
			mdText = string(runes[:maxPreviewMarkdownRunes])
			if idx := strings.LastIndex(mdText, "\n"); idx > len(mdText)/2 {
				mdText = mdText[:idx]
			}
			truncated = true
		}
		out := map[string]any{
			"kind":      "markdown",
			"text":      mdText,
			"truncated": truncated,
			"lines":     strings.Count(mdText, "\n") + 1,
			"size":      info.Size(),
		}
		if len(mermaidBlocks) > 0 {
			out["mermaidBlocks"] = mermaidBlocks
		}
		return out
	}

	if isStandaloneMermaid && len(mermaidBlocks) > 0 {
		return map[string]any{
			"kind":          "mermaid",
			"text":          mermaidBlocks[0],
			"truncated":     truncatedByBytes,
			"lines":         strings.Count(mermaidBlocks[0], "\n") + 1,
			"size":          info.Size(),
			"mermaidBlocks": mermaidBlocks,
		}
	}

	truncated := truncatedByBytes
	lines := strings.Split(fullText, "\n")
	if len(lines) > maxPreviewTextLines {
		lines = lines[:maxPreviewTextLines]
		truncated = true
	}
	joined := strings.Join(lines, "\n")
	runes := []rune(joined)
	if len(runes) > maxPreviewTextRunes {
		joined = string(runes[:maxPreviewTextRunes])
		truncated = true
	}
	return map[string]any{
		"kind":      "text",
		"text":      joined,
		"truncated": truncated,
		"lines":     len(lines),
		"size":      info.Size(),
	}
}

func (s *Service) quickExcludeDir(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		Dir string `json:"dir"`
	}](raw)
	if err != nil {
		return nil, err
	}
	clean := filepath.Clean(strings.TrimSpace(p.Dir))
	if clean == "" || !filepath.IsAbs(clean) || len(clean) > 512 || strings.ContainsAny(clean, "\x00\r\n\"") {
		return nil, errors.New("排除目录必须使用本机绝对路径")
	}
	if strings.HasPrefix(clean, `\\`) {
		return nil, errors.New("不支持排除网络共享路径")
	}
	if filepath.Dir(clean) == clean {
		return nil, errors.New("不能排除整个磁盘根目录")
	}

	s.settingsMu.Lock()
	cfg, err := s.Settings(ctx)
	if err != nil {
		s.settingsMu.Unlock()
		return nil, err
	}
	nextDirs := append(append([]string{}, cfg.FileSearchExcludeDirs...), clean)
	normalized, err := normalizeDirRuleList(nextDirs)
	if err != nil {
		s.settingsMu.Unlock()
		return nil, err
	}
	cfg.FileSearchExcludeDirs = normalized
	if err := put(ctx, s.store, "settings", "desktop", cfg); err != nil {
		s.settingsMu.Unlock()
		return nil, err
	}
	s.settingsMu.Unlock()
	winsys.InvalidateEverythingCache()
	s.platform.NotifyQuickSearchSettingsChanged()
	return map[string]any{
		"dir":  clean,
		"dirs": normalized,
	}, nil
}

func appIconCacheKey(app winsys.InstalledApp) string {
	if iconSrc := strings.TrimSpace(app.IconTarget); iconSrc != "" {
		sum := sha256.Sum256([]byte("v2|icon|" + strings.ToLower(iconSrc)))
		return hex.EncodeToString(sum[:12])
	}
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

var lastIconDiskPruneUnix atomic.Int64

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
	buf := make([]byte, len(pngBytes))
	copy(buf, pngBytes)
	go func() {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return
		}
		dst := filepath.Join(dir, key+".png")
		tmpFile, err := os.CreateTemp(dir, ".appicon-*.tmp")
		if err != nil {
			return
		}
		tmpPath := tmpFile.Name()
		if _, err := tmpFile.Write(buf); err != nil {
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
		now := time.Now().Unix()
		prev := lastIconDiskPruneUnix.Load()
		if now-prev >= 30 && lastIconDiskPruneUnix.CompareAndSwap(prev, now) {
			pruneAppIconDiskCache(dir)
		}
	}()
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
	// Remove oldest icons down to 450 entries in O(N log N).
	const keep = 450
	sort.Slice(files, func(i, j int) bool {
		return files[i].mtime.Before(files[j].mtime)
	})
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
	return done, winsys.LaunchDesktopTarget(target, app.Args, "", p.AsAdmin)
}

const appIconMissTTL = 5 * time.Minute

func (s *Service) isAppIconMiss(key string) bool {
	s.appIconMu.Lock()
	defer s.appIconMu.Unlock()
	if s.appIconMiss == nil {
		return false
	}
	ts, ok := s.appIconMiss[key]
	if !ok {
		return false
	}
	if time.Since(ts) >= appIconMissTTL {
		delete(s.appIconMiss, key)
		return false
	}
	return true
}

func (s *Service) markAppIconMiss(key string) {
	s.appIconMu.Lock()
	defer s.appIconMu.Unlock()
	if s.appIconMiss == nil {
		s.appIconMiss = make(map[string]time.Time, 64)
	}
	if len(s.appIconMiss) >= 256 {
		clear(s.appIconMiss)
	}
	s.appIconMiss[key] = time.Now()
}

func validateExistingLocalPathWithInfo(rawPath string) (string, os.FileInfo, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || len(trimmed) > 4096 || strings.ContainsAny(trimmed, "\x00\r\n\"") {
		return "", nil, errors.New("文件路径无效")
	}
	clean := filepath.Clean(trimmed)
	if !filepath.IsAbs(clean) {
		return "", nil, errors.New("仅支持打开本机绝对路径")
	}
	info, err := os.Stat(clean)
	if err != nil {
		return "", nil, errors.New("文件或目录不存在，可能已被移动或删除")
	}
	return clean, info, nil
}

func validateExistingLocalPath(rawPath string) (string, error) {
	clean, _, err := validateExistingLocalPathWithInfo(rawPath)
	return clean, err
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
		err := winsys.MoveFilesToRecycleBin(cleanPaths)
		if err == nil {
			winsys.InvalidateEverythingCache()
		}
		return done, err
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
		err := winsys.NavigateFileDialog(hwnd, clean)
		if err == nil {
			s.platform.RestoreDialogDockAfterNavigate(hwnd)
		}
		return done, err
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

	fileUsage := s.loadQuickUsageSnapshot(false).fileUsage

	rules := winsys.FileSearchRules{
		PriorityDirs: settings.FileSearchPriorityDirs,
		ExcludeDirs:  settings.FileSearchExcludeDirs,
		ExcludeNoise: settings.FileSearchExcludeNoise,
		Usage:        fileUsage,
	}
	if scope := strings.TrimSpace(p.ScopeDir); scope != "" {
		cleanScope, scopeErr := validateExistingLocalPath(scope)
		if scopeErr != nil {
			return nil, scopeErr
		}
		// Scope Everything recursively under cleanScope without global excludes,
		// while preserving Pinyin + English fuzzy search, usage boost, and ranking.
		rules = winsys.FileSearchRules{
			ScopeDir: cleanScope,
			Usage:    fileUsage,
		}
	}

	qctx, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
	if offset == 0 {
		s.fileSearchMu.Lock()
		prevCancel := s.fileSearchCancel
		s.fileSearchGen++
		gen := s.fileSearchGen
		s.fileSearchCancel = cancel
		s.fileSearchMu.Unlock()
		if prevCancel != nil {
			prevCancel()
		}
		defer func() {
			s.fileSearchMu.Lock()
			if s.fileSearchGen == gen {
				s.fileSearchCancel = nil
			}
			s.fileSearchMu.Unlock()
			cancel()
		}()
	} else {
		defer cancel()
	}
	res, err := winsys.QueryEverythingWithRules(qctx, query, offset, limit, settings.EverythingInstance, rules)
	if err != nil {
		return nil, err
	}
	hasMore := offset+len(res.Items) < res.Total
	return map[string]any{
		"enabled":   true,
		"available": res.Available,
		"indexing":  res.Indexing,
		"instance":  res.Instance,
		"offset":    offset,
		"hasMore":   hasMore,
		"total":     res.Total,
		"items":     res.Items,
	}, nil
}

func (s *Service) quickEverythingStatus(ctx context.Context, raw json.RawMessage) (any, error) {
	inst := s.resolveEverythingInstance(ctx, raw)
	return s.cachedEverythingStatus(inst, true), nil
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

func (s *Service) quickEverythingIndexOverview(ctx context.Context, raw json.RawMessage) (any, error) {
	inst := s.resolveEverythingInstance(ctx, raw)
	winsys.InvalidateEverythingVolumeCache()
	return winsys.InspectEverythingIndexOverview(inst), nil
}

func (s *Service) quickSyncEverythingFolders(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		Instance            *string  `json:"instance"`
		AddPaths            []string `json:"addPaths"`
		RemovePaths         []string `json:"removePaths"`
		UpdateIntervalHours int      `json:"updateIntervalHours"`
		MonitorChanges      *bool    `json:"monitorChanges"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if len(p.AddPaths)+len(p.RemovePaths) == 0 {
		return nil, errors.New("请指定需要添加或移除的索引目录")
	}
	if len(p.AddPaths) > 64 || len(p.RemovePaths) > 64 {
		return nil, errors.New("单次最多变更 64 个索引目录")
	}
	inst := s.storedSettingsFallback(ctx).EverythingInstance
	if p.Instance != nil {
		inst = strings.TrimSpace(*p.Instance)
	}
	ov, st, syncErr := winsys.SyncEverythingFolders(ctx, winsys.EverythingFolderSyncRequest{
		Instance:            inst,
		AddPaths:            p.AddPaths,
		RemovePaths:         p.RemovePaths,
		UpdateIntervalHours: p.UpdateIntervalHours,
		MonitorChanges:      p.MonitorChanges,
	})
	if syncErr != nil {
		return nil, syncErr
	}
	s.cachedEverythingStatus(inst, true)
	s.snapshotEpoch.Add(1)
	s.platform.NotifyQuickSearchSettingsChanged()
	return map[string]any{
		"overview":         ov,
		"everythingStatus": st,
	}, nil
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
