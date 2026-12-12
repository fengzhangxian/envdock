package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"envdock/internal/store"
	"golang.org/x/net/html"
	"golang.org/x/sys/windows/registry"
)

const (
	maxImportFileBytes = 16 << 20
	maxImportItems     = 5000
)

type BrowserBookmarkSource struct {
	ID      string `json:"id"`
	Browser string `json:"browser"`
	Profile string `json:"profile"`
	Path    string `json:"path"`
	Count   int    `json:"count"`
}

type InfinityImportSource struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"` // "extension" | "file"
	Label   string `json:"label"`
	Browser string `json:"browser,omitempty"`
	Profile string `json:"profile,omitempty"`
	Path    string `json:"path"`
	Key     string `json:"key,omitempty"`
	Count   int    `json:"count"`
}

type ImportCandidate struct {
	Name        string   `json:"name"`
	URL         string   `json:"url"`
	Group       string   `json:"group"`
	Tags        []string `json:"tags"`
	Description string   `json:"description,omitempty"`
	Duplicate   bool     `json:"duplicate"`
}

type ImportPreview struct {
	SourceLabel    string            `json:"sourceLabel"`
	DefaultTag     string            `json:"defaultTag"`
	Items          []ImportCandidate `json:"items"`
	DuplicateCount int               `json:"duplicateCount"`
	SkippedInvalid int               `json:"skippedInvalid"`
	Cancelled      bool              `json:"cancelled,omitempty"`
}

func (s *Service) favoriteImport(ctx context.Context, action string, raw json.RawMessage) (any, error) {
	switch action {
	case "favorite.importSources":
		localAppData := os.Getenv("LOCALAPPDATA")
		sources := discoverBrowserBookmarkSources(localAppData)
		infinitySources := discoverInfinitySources(localAppData, userInfinitySearchDirs())
		return map[string]any{"items": sources, "infinitySources": infinitySources}, nil
	case "favorite.importParse":
		return s.parseFavoriteImport(ctx, raw)
	case "favorite.importCommit":
		return s.commitFavoriteImport(ctx, raw)
	default:
		return nil, errors.New("未知收藏导入操作")
	}
}

func (s *Service) parseFavoriteImport(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		Source string `json:"source"` // "browser", "infinity_ext", "infinity_file", "infinity", "file"
		Path   string `json:"path"`
		Key    string `json:"key"`
	}](raw)
	if err != nil {
		return nil, err
	}

	var (
		filePath    string
		sourceLabel string
		defaultTag  string
		candidates  []ImportCandidate
		skipped     int
	)

	switch p.Source {
	case "browser":
		browserName, profileName, ok := matchTrustedBrowserBookmarkPath(os.Getenv("LOCALAPPDATA"), p.Path)
		if !ok {
			return nil, errors.New("未找到所选浏览器书签文件，请刷新后重试")
		}
		data, err := readImportFile(p.Path)
		if err != nil {
			return nil, fmt.Errorf("读取浏览器书签失败：%w", err)
		}
		candidates, skipped, err = parseChromiumBookmarks(data)
		if err != nil {
			return nil, fmt.Errorf("解析浏览器书签失败：%w", err)
		}
		sourceLabel = fmt.Sprintf("%s（%s）", browserName, profileName)
		defaultTag = browserName + " 书签"

	case "infinity_ext":
		browserName, profileName, ok := matchTrustedBrowserLocalStorageDir(os.Getenv("LOCALAPPDATA"), p.Path)
		if !ok {
			return nil, errors.New("未找到所选浏览器中的 Infinity 插件数据，请刷新后重试")
		}
		rawJSON, err := readInfinityExtensionStoreSite(p.Path, p.Key)
		if err != nil {
			return nil, fmt.Errorf("读取 Infinity 插件数据失败：%w", err)
		}
		candidates, skipped, err = parseInfinityBackup(rawJSON)
		if err != nil {
			return nil, fmt.Errorf("解析 Infinity 插件数据失败：%w", err)
		}
		sourceLabel = fmt.Sprintf("%s · Infinity（%s）", browserName, profileName)
		defaultTag = "Infinity"

	case "infinity_file":
		if !isDiscoveredInfinityFile(p.Path, userInfinitySearchDirs()) {
			return nil, errors.New("未找到所选 .infinity 备份文件，请刷新或手动选择文件")
		}
		data, err := readImportFile(p.Path)
		if err != nil {
			return nil, fmt.Errorf("读取 Infinity 备份文件失败：%w", err)
		}
		candidates, skipped, err = parseInfinityBackup(data)
		if err != nil {
			return nil, fmt.Errorf("解析 Infinity 备份失败：%w", err)
		}
		sourceLabel = "Infinity 备份 · " + filepath.Base(p.Path)
		defaultTag = "Infinity"

	case "infinity":
		filePath, err = s.platform.OpenFileWithFilters(ctx, "选择 Infinity 备份文件", "Infinity 备份文件 (*.infinity; *.json)", []string{"infinity", "json"})
		if err != nil {
			return nil, err
		}
		if filePath == "" {
			return ImportPreview{Cancelled: true}, nil
		}
		data, err := readImportFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("读取 Infinity 备份文件失败：%w", err)
		}
		candidates, skipped, err = parseInfinityBackup(data)
		if err != nil {
			return nil, fmt.Errorf("解析 Infinity 备份失败：%w", err)
		}
		sourceLabel = "Infinity 备份 · " + filepath.Base(filePath)
		defaultTag = "Infinity"

	case "file":
		filePath, err = s.platform.OpenFileWithFilters(ctx, "选择浏览器书签或备份文件", "书签与备份文件 (*.html; *.htm; *.json; *.infinity)", []string{"html", "htm", "json", "infinity"})
		if err != nil {
			return nil, err
		}
		if filePath == "" {
			return ImportPreview{Cancelled: true}, nil
		}
		data, err := readImportFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("读取文件失败：%w", err)
		}
		var detectedTag string
		candidates, skipped, detectedTag, err = parseAutoImportFile(data)
		if err != nil {
			return nil, err
		}
		sourceLabel = filepath.Base(filePath)
		defaultTag = detectedTag

	default:
		return nil, errors.New("不支持的导入来源")
	}

	existing, err := list[Favorite](ctx, s.store, "favorite")
	if err != nil {
		return nil, err
	}
	existingURLs := make(map[string]bool, len(existing))
	for _, fav := range existing {
		existingURLs[canonicalURL(fav.URL)] = true
	}

	deduped := make([]ImportCandidate, 0, len(candidates))
	seen := make(map[string]bool, len(candidates))
	dupCount := 0
	for _, item := range candidates {
		key := canonicalURL(item.URL)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		item.Duplicate = existingURLs[key]
		if item.Duplicate {
			dupCount++
		}
		deduped = append(deduped, item)
		if len(deduped) >= maxImportItems {
			break
		}
	}

	return ImportPreview{
		SourceLabel:    sourceLabel,
		DefaultTag:     defaultTag,
		Items:          deduped,
		DuplicateCount: dupCount,
		SkippedInvalid: skipped,
	}, nil
}

func (s *Service) commitFavoriteImport(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		Items      []ImportCandidate `json:"items"`
		Mode       string            `json:"mode"` // "skip" (default) | "overwrite"
		DefaultTag string            `json:"defaultTag"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if len(p.Items) == 0 {
		return nil, errors.New("请至少选择一条要导入的收藏")
	}
	if len(p.Items) > maxImportItems {
		return nil, fmt.Errorf("单次最多导入 %d 条收藏", maxImportItems)
	}
	mode := strings.TrimSpace(p.Mode)
	if mode == "" {
		mode = "skip"
	}
	if mode != "skip" && mode != "overwrite" {
		return nil, errors.New("不支持的重复网址处理方式")
	}
	extraTag := truncateUTF8(strings.TrimSpace(p.DefaultTag), 100)

	existing, err := list[Favorite](ctx, s.store, "favorite")
	if err != nil {
		return nil, err
	}
	existingByURL := make(map[string]Favorite, len(existing))
	for _, fav := range existing {
		existingByURL[canonicalURL(fav.URL)] = fav
	}

	var (
		batch        []store.Record
		importedURLs []string
		added        int
		updated      int
		skipped      int
		seen         = make(map[string]bool, len(p.Items))
	)

	for _, item := range p.Items {
		rawURL := strings.TrimSpace(item.URL)
		if !validateText(rawURL, 2048, true) || validURL(rawURL) != nil {
			skipped++
			continue
		}
		key := canonicalURL(rawURL)
		if seen[key] {
			skipped++
			continue
		}
		seen[key] = true

		name := sanitizeImportText(item.Name, 200)
		if name == "" {
			name = hostFromURL(rawURL)
		}
		group := sanitizeImportText(item.Group, 100)
		desc := sanitizeImportText(item.Description, 8192)
		tags := normalizeImportTags(item.Tags, extraTag)

		if prev, exists := existingByURL[key]; exists {
			if mode == "skip" {
				skipped++
				continue
			}
			fav := Favorite{
				ID:          prev.ID,
				Name:        name,
				URL:         rawURL,
				Group:       group,
				Tags:        mergeTags(prev.Tags, tags),
				Description: desc,
			}
			if fav.Description == "" {
				fav.Description = prev.Description
			}
			rec, err := record("favorite", fav.ID, fav)
			if err != nil {
				return nil, err
			}
			batch = append(batch, rec)
			importedURLs = append(importedURLs, rawURL)
			updated++
			continue
		}

		fav := Favorite{
			ID:          newID(),
			Name:        name,
			URL:         rawURL,
			Group:       group,
			Tags:        tags,
			Description: desc,
		}
		rec, err := record("favorite", fav.ID, fav)
		if err != nil {
			return nil, err
		}
		batch = append(batch, rec)
		importedURLs = append(importedURLs, rawURL)
		added++
	}

	if err := s.store.PutBatch(ctx, batch); err != nil {
		return nil, err
	}
	s.clearFavoriteSyncIgnored(importedURLs)
	return map[string]any{
		"ok":      true,
		"added":   added,
		"updated": updated,
		"skipped": skipped,
	}, nil
}

func readImportFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, errors.New("所选路径是文件夹而非文件")
	}
	if info.Size() > maxImportFileBytes {
		return nil, errors.New("导入文件超过 16 MB 大小限制")
	}
	return os.ReadFile(path)
}

type chromiumBrowserRoot struct {
	ID          string
	Name        string
	UserData    string
	FlatProfile bool // true for Opera / Opera GX where Bookmarks lives directly inside UserData
}

func browserProfileDirs(b chromiumBrowserRoot) []string {
	if b.FlatProfile {
		if info, err := os.Stat(b.UserData); err == nil && info.IsDir() {
			return []string{b.UserData}
		}
		return nil
	}
	entries, err := os.ReadDir(b.UserData)
	if err != nil {
		return nil
	}
	var out []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == "Default" || strings.HasPrefix(name, "Profile ") {
			out = append(out, filepath.Join(b.UserData, name))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		bi, bj := filepath.Base(out[i]), filepath.Base(out[j])
		if bi == "Default" && bj != "Default" {
			return true
		}
		if bj == "Default" && bi != "Default" {
			return false
		}
		return bi < bj
	})
	return out
}

func sanitizeBrowserSlug(name string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func hasChromiumProfileData(userData string, flat bool) bool {
	if flat {
		if info, err := os.Stat(filepath.Join(userData, "Bookmarks")); err == nil && !info.IsDir() {
			return true
		}
		if info, err := os.Stat(filepath.Join(userData, "Local Storage", "leveldb")); err == nil && info.IsDir() {
			return true
		}
		return false
	}
	for _, prof := range browserProfileDirs(chromiumBrowserRoot{UserData: userData}) {
		if info, err := os.Stat(filepath.Join(prof, "Bookmarks")); err == nil && !info.IsDir() {
			return true
		}
		if info, err := os.Stat(filepath.Join(prof, "Local Storage", "leveldb")); err == nil && info.IsDir() {
			return true
		}
	}
	return false
}

func chromiumBrowserRoots(localAppData string) []chromiumBrowserRoot {
	localAppData = strings.TrimSpace(localAppData)
	if localAppData == "" {
		return nil
	}

	out := make([]chromiumBrowserRoot, 0, 12)
	seenPath := make(map[string]bool, 16)
	seenID := make(map[string]bool, 16)

	addKnown := func(id, name, userData string, flat bool) bool {
		clean := filepath.Clean(userData)
		key := strings.ToLower(clean)
		if seenPath[key] || seenID[id] {
			return false
		}
		if info, err := os.Stat(clean); err != nil || !info.IsDir() {
			return false
		}
		seenPath[key] = true
		seenID[id] = true
		out = append(out, chromiumBrowserRoot{
			ID:          id,
			Name:        name,
			UserData:    clean,
			FlatProfile: flat,
		})
		return true
	}

	// 1. Well-known Chromium browsers (ordered by popularity/priority).
	addKnown("chrome", "Chrome", filepath.Join(localAppData, "Google", "Chrome", "User Data"), false)
	addKnown("edge", "Edge", filepath.Join(localAppData, "Microsoft", "Edge", "User Data"), false)
	if !addKnown("ego-lite", "Ego Lite", filepath.Join(localAppData, "Citro Labs", "ego lite", "User Data"), false) {
		addKnown("ego-lite", "Ego Lite", filepath.Join(localAppData, "ego lite", "User Data"), false)
	}
	addKnown("brave", "Brave", filepath.Join(localAppData, "BraveSoftware", "Brave-Browser", "User Data"), false)
	addKnown("vivaldi", "Vivaldi", filepath.Join(localAppData, "Vivaldi", "User Data"), false)
	if !addKnown("arc", "Arc", filepath.Join(localAppData, "Arc", "User Data"), false) {
		if matches, err := filepath.Glob(filepath.Join(localAppData, "Packages", "TheBrowserCompany.Arc_*", "LocalCache", "Local", "Arc", "User Data")); err == nil && len(matches) > 0 {
			addKnown("arc", "Arc", matches[0], false)
		}
	}
	addKnown("chromium", "Chromium", filepath.Join(localAppData, "Chromium", "User Data"), false)
	addKnown("cent", "Cent Browser", filepath.Join(localAppData, "CentBrowser", "User Data"), false)
	addKnown("yandex", "Yandex", filepath.Join(localAppData, "Yandex", "YandexBrowser", "User Data"), false)
	addKnown("thorium", "Thorium", filepath.Join(localAppData, "Thorium", "User Data"), false)
	if !addKnown("360chromex", "360 极速浏览器", filepath.Join(localAppData, "360ChromeX", "Chrome", "User Data"), false) {
		addKnown("360chromex", "360 极速浏览器", filepath.Join(localAppData, "360Chrome", "Chrome", "User Data"), false)
	}

	// Opera / Opera GX store profiles under %APPDATA%\Opera Software\...; only scan
	// APPDATA when it shares the same AppData parent as localAppData (keeps unit tests hermetic).
	if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" &&
		strings.EqualFold(filepath.Dir(filepath.Clean(localAppData)), filepath.Dir(filepath.Clean(appData))) {
		addKnown("opera", "Opera", filepath.Join(appData, "Opera Software", "Opera Stable"), true)
		addKnown("opera-gx", "Opera GX", filepath.Join(appData, "Opera Software", "Opera GX Stable"), true)
	}

	// 2. Auto-discover any other Chromium-based browsers under %LOCALAPPDATA% (1-2 levels deep).
	skipTop := map[string]bool{
		"temp": true, "packages": true, "programs": true, "microsoft": true,
		"envdock": true, "crashdumps": true, "d3dscache": true, "cache": true,
		"npm-cache": true, "pip": true, "jetbrains": true, "elevateddiagnostics": true,
		"squirreltemp": true, "publishers": true, "connecteddevicesplatform": true,
	}
	tryAutoDiscover := func(displayName, userData string) {
		clean := filepath.Clean(userData)
		key := strings.ToLower(clean)
		if seenPath[key] {
			return
		}
		lower := strings.ToLower(displayName)
		if strings.Contains(lower, "webview") || strings.Contains(lower, "edgewebview") {
			return
		}
		if info, err := os.Stat(filepath.Join(clean, "Local State")); err != nil || info.IsDir() {
			return
		}
		if !hasChromiumProfileData(clean, false) {
			return
		}
		slug := sanitizeBrowserSlug(displayName)
		if slug == "" {
			return
		}
		id := slug
		for n := 2; seenID[id]; n++ {
			id = fmt.Sprintf("%s-%d", slug, n)
		}
		seenPath[key] = true
		seenID[id] = true
		out = append(out, chromiumBrowserRoot{
			ID:       id,
			Name:     displayName,
			UserData: clean,
		})
	}

	if topEntries, err := os.ReadDir(localAppData); err == nil {
		for _, top := range topEntries {
			if !top.IsDir() {
				continue
			}
			topName := top.Name()
			if strings.HasPrefix(topName, ".") || skipTop[strings.ToLower(topName)] {
				continue
			}
			topPath := filepath.Join(localAppData, topName)
			// Level 1: %LOCALAPPDATA%\<Browser>\User Data
			tryAutoDiscover(topName, filepath.Join(topPath, "User Data"))

			// Level 2: %LOCALAPPDATA%\<Vendor>\<Browser>\User Data
			subEntries, err := os.ReadDir(topPath)
			if err != nil || len(subEntries) > 32 {
				continue
			}
			for _, sub := range subEntries {
				if !sub.IsDir() || strings.HasPrefix(sub.Name(), ".") || strings.EqualFold(sub.Name(), "User Data") {
					continue
				}
				tryAutoDiscover(sub.Name(), filepath.Join(topPath, sub.Name(), "User Data"))
			}
		}
	}

	return out
}

func discoverBrowserBookmarkSources(localAppData string) []BrowserBookmarkSource {
	if strings.TrimSpace(localAppData) == "" {
		return []BrowserBookmarkSource{}
	}
	out := make([]BrowserBookmarkSource, 0)
	for _, b := range chromiumBrowserRoots(localAppData) {
		for _, profPath := range browserProfileDirs(b) {
			dirName := filepath.Base(profPath)
			if b.FlatProfile {
				dirName = "Default"
			}
			bmPath := filepath.Join(profPath, "Bookmarks")
			data, err := readImportFile(bmPath)
			if err != nil {
				continue
			}
			items, _, err := parseChromiumBookmarks(data)
			if err != nil || len(items) == 0 {
				continue
			}
			profileName := readChromiumProfileName(filepath.Join(profPath, "Preferences"), dirName)
			out = append(out, BrowserBookmarkSource{
				ID:      b.ID + ":" + dirName,
				Browser: b.Name,
				Profile: profileName,
				Path:    bmPath,
				Count:   len(items),
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Browser != out[j].Browser {
			return out[i].Browser < out[j].Browser
		}
		return out[i].Profile < out[j].Profile
	})
	return out
}

func matchTrustedBrowserLocalStorageDir(localAppData, targetDir string) (browser, profile string, ok bool) {
	if strings.TrimSpace(localAppData) == "" || strings.TrimSpace(targetDir) == "" {
		return "", "", false
	}
	cleanTarget := filepath.Clean(targetDir)
	for _, b := range chromiumBrowserRoots(localAppData) {
		for _, profPath := range browserProfileDirs(b) {
			expected := filepath.Clean(filepath.Join(profPath, "Local Storage", "leveldb"))
			if !strings.EqualFold(cleanTarget, expected) {
				continue
			}
			if info, err := os.Stat(cleanTarget); err != nil || !info.IsDir() {
				continue
			}
			fallback := filepath.Base(profPath)
			if b.FlatProfile {
				fallback = "Default"
			}
			return b.Name, readChromiumProfileName(filepath.Join(profPath, "Preferences"), fallback), true
		}
	}
	return "", "", false
}

func isInfinityStoreSiteKey(userKey []byte) bool {
	return bytes.HasPrefix(userKey, []byte("_chrome-extension://")) &&
		bytes.HasSuffix(userKey, []byte("\x00\x01store-site"))
}

func readInfinityExtensionStoreSite(leveldbDir, exactKey string) ([]byte, error) {
	values, err := readLevelDBLatestValues(leveldbDir, func(userKey []byte) bool {
		if !isInfinityStoreSiteKey(userKey) {
			return false
		}
		if exactKey != "" {
			return string(userKey) == exactKey
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	for _, raw := range values {
		txt := strings.TrimSpace(decodeChromeLocalStorageValue(raw))
		if txt == "" {
			continue
		}
		b := []byte(txt)
		if items, _, err := parseInfinityBackup(b); err == nil && len(items) > 0 {
			return b, nil
		}
	}
	return nil, errors.New("未在浏览器本地存储中找到有效的 Infinity 站点记录")
}

func userInfinitySearchDirs() []string {
	seen := make(map[string]bool)
	var dirs []string
	add := func(raw string) {
		p := strings.TrimSpace(raw)
		if p == "" {
			return
		}
		if expanded, err := registry.ExpandString(p); err == nil && strings.TrimSpace(expanded) != "" {
			p = expanded
		}
		p = os.Expand(p, func(name string) string { return os.Getenv(name) })
		p = filepath.Clean(p)
		k := strings.ToLower(p)
		if seen[k] {
			return
		}
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			seen[k] = true
			dirs = append(dirs, p)
		}
	}
	if key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Explorer\User Shell Folders`, registry.QUERY_VALUE); err == nil {
		defer key.Close()
		for _, valName := range []string{"{374DE290-123F-4565-9164-39C4925E467B}", "Desktop", "Personal"} {
			if v, _, err := key.GetStringValue(valName); err == nil {
				add(v)
			}
		}
	}
	if home := os.Getenv("USERPROFILE"); home != "" {
		add(filepath.Join(home, "Downloads"))
		add(filepath.Join(home, "Desktop"))
		add(filepath.Join(home, "Documents"))
	}
	return dirs
}

func findInfinityFilesInDirs(searchDirs []string) []string {
	seen := make(map[string]bool)
	var out []string
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if depth > 2 || len(out) >= 20 {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, entry := range entries {
			if len(out) >= 20 {
				return
			}
			full := filepath.Join(dir, entry.Name())
			if entry.IsDir() {
				if depth < 2 && !strings.HasPrefix(entry.Name(), ".") {
					walk(full, depth+1)
				}
				continue
			}
			if !strings.EqualFold(filepath.Ext(entry.Name()), ".infinity") {
				continue
			}
			k := strings.ToLower(filepath.Clean(full))
			if !seen[k] {
				seen[k] = true
				out = append(out, full)
			}
		}
	}
	for _, d := range searchDirs {
		walk(d, 0)
	}
	return out
}

func isDiscoveredInfinityFile(target string, searchDirs []string) bool {
	if strings.TrimSpace(target) == "" || !strings.EqualFold(filepath.Ext(target), ".infinity") {
		return false
	}
	cleanTarget := filepath.Clean(target)
	for _, candidate := range findInfinityFilesInDirs(searchDirs) {
		if strings.EqualFold(filepath.Clean(candidate), cleanTarget) {
			return true
		}
	}
	return false
}

func discoverInfinitySources(localAppData string, searchDirs []string) []InfinityImportSource {
	out := make([]InfinityImportSource, 0)

	// 1. 直接扫描本机所有已安装 Chromium 浏览器（Chrome / Edge / Ego Lite / Brave 等）中的 Infinity 插件本地存储
	for _, b := range chromiumBrowserRoots(localAppData) {
		for _, profPath := range browserProfileDirs(b) {
			dirName := filepath.Base(profPath)
			if b.FlatProfile {
				dirName = "Default"
			}
			leveldbDir := filepath.Join(profPath, "Local Storage", "leveldb")
			values, err := readLevelDBLatestValues(leveldbDir, isInfinityStoreSiteKey)
			if err != nil || len(values) == 0 {
				continue
			}
			profileName := readChromiumProfileName(filepath.Join(profPath, "Preferences"), dirName)
			for k, raw := range values {
				txt := strings.TrimSpace(decodeChromeLocalStorageValue(raw))
				if txt == "" {
					continue
				}
				items, _, err := parseInfinityBackup([]byte(txt))
				if err != nil || len(items) == 0 {
					continue
				}
				out = append(out, InfinityImportSource{
					ID:      "ext:" + b.ID + ":" + dirName + ":" + k,
					Kind:    "extension",
					Label:   fmt.Sprintf("%s · %s", b.Name, profileName),
					Browser: b.Name,
					Profile: profileName,
					Path:    leveldbDir,
					Key:     k,
					Count:   len(items),
				})
			}
		}
	}

	// 2. 自动扫描用户下载 / 桌面 / 文档目录里的 .infinity 备份文件
	for _, filePath := range findInfinityFilesInDirs(searchDirs) {
		data, err := readImportFile(filePath)
		if err != nil {
			continue
		}
		items, _, err := parseInfinityBackup(data)
		if err != nil || len(items) == 0 {
			continue
		}
		out = append(out, InfinityImportSource{
			ID:    "file:" + filePath,
			Kind:  "file",
			Label: filepath.Base(filePath),
			Path:  filePath,
			Count: len(items),
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind // "extension" before "file"
		}
		return out[i].Label < out[j].Label
	})
	return out
}

func matchTrustedBrowserBookmarkPath(localAppData, targetPath string) (browser, profile string, ok bool) {
	if strings.TrimSpace(localAppData) == "" || strings.TrimSpace(targetPath) == "" {
		return "", "", false
	}
	cleanTarget := filepath.Clean(targetPath)
	for _, b := range chromiumBrowserRoots(localAppData) {
		for _, profPath := range browserProfileDirs(b) {
			expected := filepath.Clean(filepath.Join(profPath, "Bookmarks"))
			if !strings.EqualFold(cleanTarget, expected) {
				continue
			}
			if info, err := os.Stat(cleanTarget); err != nil || info.IsDir() {
				continue
			}
			fallback := filepath.Base(profPath)
			if b.FlatProfile {
				fallback = "Default"
			}
			return b.Name, readChromiumProfileName(filepath.Join(profPath, "Preferences"), fallback), true
		}
	}
	return "", "", false
}

func readChromiumProfileName(prefPath, fallback string) string {
	info, err := os.Stat(prefPath)
	if err != nil || info.IsDir() || info.Size() > 8<<20 {
		return fallback
	}
	data, err := os.ReadFile(prefPath)
	if err != nil {
		return fallback
	}
	var pref struct {
		Profile struct {
			Name string `json:"name"`
		} `json:"profile"`
	}
	if json.Unmarshal(data, &pref) == nil && strings.TrimSpace(pref.Profile.Name) != "" {
		return strings.TrimSpace(pref.Profile.Name)
	}
	return fallback
}

func parseAutoImportFile(data []byte) ([]ImportCandidate, int, string, error) {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF}))
	if len(trimmed) == 0 {
		return nil, 0, "", errors.New("导入文件为空")
	}
	if trimmed[0] == '<' || bytes.Contains(bytes.ToLower(trimmed[:min(len(trimmed), 2048)]), []byte("netscape-bookmark-file")) {
		items, skipped, err := parseNetscapeBookmarkHTML(trimmed)
		return items, skipped, "浏览器书签", err
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		var probe map[string]json.RawMessage
		if json.Unmarshal(trimmed, &probe) == nil {
			if _, hasRoots := probe["roots"]; hasRoots {
				items, skipped, err := parseChromiumBookmarks(trimmed)
				return items, skipped, "浏览器书签", err
			}
		}
		items, skipped, err := parseInfinityBackup(trimmed)
		if err == nil {
			return items, skipped, "Infinity", nil
		}
		return nil, 0, "", fmt.Errorf("无法识别该 JSON 文件格式：%w", err)
	}
	return nil, 0, "", errors.New("不支持的文件格式；请选择 .infinity、浏览器导出的 .html 书签或 Chromium Bookmarks 文件")
}

// parseChromiumBookmarks parses Chrome/Edge/Brave Bookmarks JSON.
func parseChromiumBookmarks(data []byte) ([]ImportCandidate, int, error) {
	var doc struct {
		Roots map[string]chromiumBookmarkNode `json:"roots"`
	}
	if err := json.Unmarshal(bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF}), &doc); err != nil {
		return nil, 0, errors.New("不是有效的 Chromium 书签 JSON")
	}
	if len(doc.Roots) == 0 {
		return nil, 0, errors.New("书签文件中未包含 roots 节点")
	}

	var (
		items   []ImportCandidate
		skipped int
	)
	rootOrder := []string{"bookmark_bar", "other", "synced"}
	seenRoots := make(map[string]bool)
	var walk func(node chromiumBookmarkNode, path []string, isRoot bool)
	walk = func(node chromiumBookmarkNode, path []string, isRoot bool) {
		kind := strings.ToLower(strings.TrimSpace(node.Type))
		if kind == "url" {
			rawURL := strings.TrimSpace(node.URL)
			if validURL(rawURL) != nil || !validateText(rawURL, 2048, true) {
				skipped++
				return
			}
			name := truncateUTF8(strings.TrimSpace(node.Name), 200)
			if name == "" {
				name = hostFromURL(rawURL)
			}
			group := truncateUTF8(strings.Join(path, " / "), 100)
			items = append(items, ImportCandidate{
				Name:  name,
				URL:   rawURL,
				Group: group,
			})
			return
		}
		nextPath := path
		if !isRoot {
			folder := strings.TrimSpace(node.Name)
			if folder != "" {
				nextPath = append(append([]string(nil), path...), folder)
			}
		}
		for _, child := range node.Children {
			walk(child, nextPath, false)
		}
	}

	for _, key := range rootOrder {
		if root, ok := doc.Roots[key]; ok {
			seenRoots[key] = true
			walk(root, nil, true)
		}
	}
	for key, root := range doc.Roots {
		if !seenRoots[key] && (root.Type == "folder" || len(root.Children) > 0) {
			walk(root, nil, true)
		}
	}
	return items, skipped, nil
}

type chromiumBookmarkNode struct {
	Type     string                 `json:"type"`
	Name     string                 `json:"name"`
	URL      string                 `json:"url"`
	Children []chromiumBookmarkNode `json:"children"`
}

// parseInfinityBackup supports both Infinity New Tab and Infinity Pro backup JSON schemas.
func parseInfinityBackup(data []byte) ([]ImportCandidate, int, error) {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF}))
	var root any
	if err := json.Unmarshal(trimmed, &root); err != nil {
		return nil, 0, errors.New("不是有效的 JSON 备份文件")
	}

	siteRoot := locateInfinitySites(root)
	if siteRoot == nil {
		return nil, 0, errors.New("未在备份中找到 Infinity 站点列表（sites）")
	}

	var (
		items   []ImportCandidate
		skipped int
	)

	var walk func(node any, folderPath []string)
	walk = func(node any, folderPath []string) {
		switch v := node.(type) {
		case []any:
			for _, elem := range v {
				walk(elem, folderPath)
			}
		case map[string]any:
			kind := strings.ToLower(mapStringField(v, "type"))
			rawURL := strings.TrimSpace(mapStringField(v, "target", "url", "href"))
			childrenArr, hasNonEmptyChildren := nonEmptyArray(v["children"])
			if kind == "folder" || (hasNonEmptyChildren && rawURL == "") {
				folderName := sanitizeImportText(mapStringField(v, "name", "title"), 100)
				nextPath := folderPath
				if folderName != "" {
					nextPath = append(append([]string(nil), folderPath...), folderName)
				}
				if hasNonEmptyChildren {
					walk(childrenArr, nextPath)
				} else if v["children"] != nil {
					walk(v["children"], nextPath)
				}
				return
			}
			// 过滤 Infinity 内建功能图标（如添加、天气、待办、设置等）
			if kind == "app" || kind == "widget" || kind == "add" || kind == "blank" || kind == "builtin" {
				skipped++
				return
			}
			if rawURL == "" {
				return
			}
			if !strings.Contains(rawURL, "://") && strings.Contains(rawURL, ".") && !strings.ContainsAny(rawURL, " \t\r\n") {
				rawURL = "https://" + rawURL
			}
			if validURL(rawURL) != nil || !validateText(rawURL, 2048, true) {
				skipped++
				return
			}
			name := sanitizeImportText(mapStringField(v, "name", "title"), 200)
			if name == "" {
				name = hostFromURL(rawURL)
			}
			group := "Infinity"
			if len(folderPath) > 0 {
				group = truncateUTF8(strings.Join(folderPath, " / "), 100)
			}
			items = append(items, ImportCandidate{
				Name:  name,
				URL:   rawURL,
				Group: group,
			})
		}
	}

	walk(siteRoot, nil)
	if len(items) == 0 {
		return nil, skipped, errors.New("备份中没有可导入的有效 HTTP/HTTPS 网址")
	}
	return items, skipped, nil
}

func locateInfinitySites(root any) any {
	if arr, ok := root.([]any); ok {
		return arr
	}
	obj, ok := root.(map[string]any)
	if !ok {
		return nil
	}
	if dataObj, ok := obj["data"].(map[string]any); ok {
		if siteObj, ok := dataObj["site"].(map[string]any); ok {
			if sites, ok := siteObj["sites"]; ok {
				return sites
			}
		}
		if sites, ok := dataObj["sites"]; ok {
			return sites
		}
	}
	if siteObj, ok := obj["site"].(map[string]any); ok {
		if sites, ok := siteObj["sites"]; ok {
			return sites
		}
	}
	if sites, ok := obj["sites"]; ok {
		return sites
	}
	return nil
}

// parseNetscapeBookmarkHTML parses standard browser exported HTML bookmarks.
func parseNetscapeBookmarkHTML(data []byte) ([]ImportCandidate, int, error) {
	doc, err := html.Parse(bytes.NewReader(data))
	if err != nil {
		return nil, 0, errors.New("HTML 书签格式无法解析")
	}

	var (
		items   []ImportCandidate
		skipped int
	)

	ignoreRootFolder := func(name string) bool {
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "", "bookmarks", "bookmarks bar", "bookmarks toolbar", "bookmarks menu", "other bookmarks",
			"书签", "书签栏", "收藏夹", "收藏夹栏", "其他书签", "其他收藏夹":
			return true
		default:
			return false
		}
	}

	var walkDL func(dl *html.Node, folderPath []string)
	walkDL = func(dl *html.Node, folderPath []string) {
		var pendingFolder string
		for child := dl.FirstChild; child != nil; child = child.NextSibling {
			if child.Type != html.ElementNode {
				continue
			}
			switch strings.ToLower(child.Data) {
			case "dt":
				var h3Text string
				var anchor *html.Node
				var nestedDL *html.Node
				for sub := child.FirstChild; sub != nil; sub = sub.NextSibling {
					if sub.Type != html.ElementNode {
						continue
					}
					switch strings.ToLower(sub.Data) {
					case "h3":
						h3Text = strings.TrimSpace(nodeText(sub))
					case "a":
						anchor = sub
					case "dl":
						nestedDL = sub
					}
				}
				if anchor != nil {
					rawURL := strings.TrimSpace(attrValue(anchor, "href"))
					if validURL(rawURL) != nil || !validateText(rawURL, 2048, true) {
						skipped++
					} else {
						name := truncateUTF8(strings.TrimSpace(nodeText(anchor)), 200)
						if name == "" {
							name = hostFromURL(rawURL)
						}
						items = append(items, ImportCandidate{
							Name:  name,
							URL:   rawURL,
							Group: truncateUTF8(strings.Join(folderPath, " / "), 100),
						})
					}
				}
				if h3Text != "" {
					if nestedDL != nil {
						nextPath := folderPath
						if !(len(folderPath) == 0 && ignoreRootFolder(h3Text)) {
							nextPath = append(append([]string(nil), folderPath...), h3Text)
						}
						walkDL(nestedDL, nextPath)
					} else {
						pendingFolder = h3Text
					}
				} else if nestedDL != nil {
					walkDL(nestedDL, folderPath)
				}
			case "dl":
				nextPath := folderPath
				if pendingFolder != "" && !(len(folderPath) == 0 && ignoreRootFolder(pendingFolder)) {
					nextPath = append(append([]string(nil), folderPath...), pendingFolder)
				}
				pendingFolder = ""
				walkDL(child, nextPath)
			case "p":
				walkDL(child, folderPath)
			}
		}
	}

	var findTopDL func(n *html.Node)
	findTopDL = func(n *html.Node) {
		if n.Type == html.ElementNode && strings.ToLower(n.Data) == "dl" {
			walkDL(n, nil)
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			findTopDL(c)
		}
	}
	findTopDL(doc)

	if len(items) == 0 {
		return nil, skipped, errors.New("未在 HTML 书签文件中找到有效的 HTTP/HTTPS 链接")
	}
	return items, skipped, nil
}

func mapStringField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func attrValue(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func nodeText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		if cur.Type == html.TextNode {
			b.WriteString(cur.Data)
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

func canonicalURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	if u.Path == "/" && u.RawQuery == "" && u.Fragment == "" {
		u.Path = ""
	}
	return u.String()
}

func hostFromURL(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
		return truncateUTF8(u.Hostname(), 200)
	}
	return truncateUTF8(raw, 200)
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	for len(s) > maxBytes {
		_, size := utf8.DecodeLastRuneInString(s)
		if size <= 0 {
			break
		}
		s = s[:len(s)-size]
	}
	return strings.TrimSpace(s)
}

func nonEmptyArray(v any) ([]any, bool) {
	arr, ok := v.([]any)
	return arr, ok && len(arr) > 0
}

func sanitizeImportText(s string, maxBytes int) string {
	s = strings.ReplaceAll(s, "\x00", "")
	return truncateUTF8(strings.TrimSpace(s), maxBytes)
}

func normalizeImportTags(tags []string, extra string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, len(tags)+1)
	add := func(t string) {
		t = sanitizeImportText(t, 100)
		if t == "" || len(out) >= 30 {
			return
		}
		k := strings.ToLower(t)
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, t)
	}
	for _, t := range tags {
		add(t)
	}
	if extra != "" {
		replaced := strings.ReplaceAll(extra, "，", ",")
		for _, part := range strings.Split(replaced, ",") {
			add(part)
		}
	}
	return out
}

func mergeTags(a, b []string) []string {
	merged := make([]string, 0, len(a)+len(b))
	merged = append(merged, a...)
	merged = append(merged, b...)
	return normalizeImportTags(merged, "")
}
