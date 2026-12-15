//go:build darwin

package winsys

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// EverythingStatus reports the local file search index status.
// On macOS, EnvDock uses the built-in Spotlight metadata index (mdfind) as the
// native zero-install equivalent of Everything on Windows.
type EverythingStatus struct {
	Available       bool     `json:"available"`
	Installed       bool     `json:"installed"`
	Indexing        bool     `json:"indexing,omitempty"`
	ExecutablePath  string   `json:"executablePath,omitempty"`
	Instance        string   `json:"instance,omitempty"`
	Label           string   `json:"label"`
	UnindexedDrives []string `json:"unindexedDrives,omitempty"`
}

// FileSearchItem represents a single file or folder returned by Spotlight / file search.
type FileSearchItem struct {
	Name       string `json:"name"`
	Dir        string `json:"dir"`
	Path       string `json:"path"`
	IsDir      bool   `json:"isDir"`
	Size       int64  `json:"size"`
	ModifiedAt int64  `json:"modifiedAt,omitempty"`
}

// FileSearchResult holds the paginated results of a file search query.
type FileSearchResult struct {
	Available bool             `json:"available"`
	Indexing  bool             `json:"indexing,omitempty"`
	Instance  string           `json:"instance,omitempty"`
	Total     int              `json:"total"`
	Items     []FileSearchItem `json:"items"`
}

type spotlightCacheEntry struct {
	at    time.Time
	items []FileSearchItem
}

var (
	spotlightCacheMu sync.Mutex
	spotlightCache   = make(map[string]spotlightCacheEntry)
)

const (
	spotlightCacheTTL     = 2500 * time.Millisecond
	spotlightCacheMaxSize = 64
	spotlightMaxRawPaths  = 240
)

func findMdfind() string {
	for _, p := range []string{"/usr/bin/mdfind", "/bin/mdfind"} {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	if p, err := exec.LookPath("mdfind"); err == nil {
		return p
	}
	return ""
}

// DetectEverything reports macOS Spotlight index availability (native equivalent of Everything).
func DetectEverything(_ string) EverythingStatus {
	mdfind := findMdfind()
	if mdfind == "" {
		return EverythingStatus{
			Available: false,
			Installed: false,
			Instance:  "spotlight",
			Label:     "未检测到 macOS Spotlight (mdfind)",
		}
	}
	return EverythingStatus{
		Available:      true,
		Installed:      true,
		ExecutablePath: mdfind,
		Instance:       "spotlight",
		Label:          "已连接 macOS Spotlight 索引",
	}
}

// StartEverything verifies macOS Spotlight availability (Spotlight is managed by macOS).
func StartEverything(_ context.Context, customInstance string) (EverythingStatus, error) {
	st := DetectEverything(customInstance)
	if !st.Available {
		return st, errors.New("未检测到 macOS Spotlight（mdfind），请在系统设置中启用聚焦搜索")
	}
	return st, nil
}

// InstallEverything is a no-op on macOS because Spotlight is built into the OS.
func InstallEverything(_ context.Context, customInstance string) (EverythingStatus, error) {
	return DetectEverything(customInstance), nil
}

// WarmEverythingIndex is a no-op on macOS where Spotlight manages indexing natively.
func WarmEverythingIndex(_ string) {}

// InvalidateEverythingCache clears cached Spotlight query results.
func InvalidateEverythingCache() {
	spotlightCacheMu.Lock()
	clear(spotlightCache)
	spotlightCacheMu.Unlock()
}

// QueryEverything runs a Spotlight (mdfind) search with default rules.
func QueryEverything(ctx context.Context, query string, offset, limit int, customInstance string) (FileSearchResult, error) {
	return QueryEverythingWithRules(ctx, query, offset, limit, customInstance, FileSearchRules{})
}

// QueryEverythingWithRules runs a Spotlight (mdfind) search on macOS, combines it with
// learned frequent files and optional priority-dir Pinyin scan, filters noise paths,
// and ranks results with RankFileSearchItems.
func QueryEverythingWithRules(ctx context.Context, query string, offset, limit int, _ string, rules FileSearchRules) (FileSearchResult, error) {
	st := DetectEverything("")
	if !st.Available {
		return FileSearchResult{Available: false, Instance: "spotlight", Items: []FileSearchItem{}}, nil
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return FileSearchResult{Available: true, Instance: "spotlight", Items: []FileSearchItem{}}, nil
	}
	if limit <= 0 {
		limit = 30
	}
	if offset < 0 {
		offset = 0
	}

	cacheKey := strings.ToLower(fmt.Sprintf("%s|%s|%v|%s|%s",
		q, rules.ScopeDir, rules.ExcludeNoise,
		strings.Join(rules.PriorityDirs, ";"),
		strings.Join(rules.ExcludeDirs, ";"),
	))

	var rawItems []FileSearchItem
	now := time.Now()
	spotlightCacheMu.Lock()
	if ent, ok := spotlightCache[cacheKey]; ok && now.Sub(ent.at) < spotlightCacheTTL {
		rawItems = append([]FileSearchItem(nil), ent.items...)
	}
	spotlightCacheMu.Unlock()

	if rawItems == nil {
		var err error
		rawItems, err = runSpotlightSearch(ctx, st.ExecutablePath, q, rules)
		if err != nil && len(rawItems) == 0 {
			return FileSearchResult{Available: true, Instance: "spotlight", Items: []FileSearchItem{}}, err
		}
		spotlightCacheMu.Lock()
		if len(spotlightCache) >= spotlightCacheMaxSize {
			clear(spotlightCache)
		}
		spotlightCache[cacheKey] = spotlightCacheEntry{at: time.Now(), items: append([]FileSearchItem(nil), rawItems...)}
		spotlightCacheMu.Unlock()
	}

	// Merge frequently used matching files so learned files always surface cleanly.
	seen := make(map[string]bool, len(rawItems)+16)
	for _, it := range rawItems {
		seen[strings.ToLower(it.Path)] = true
	}
	if freq := CollectMatchingFrequentFiles(q, rules, seen, 12); len(freq) > 0 {
		rawItems = append(rawItems, freq...)
	}

	ranked := RankFileSearchItems(rawItems, q, rules)
	total := len(ranked)
	if offset >= total {
		return FileSearchResult{Available: true, Instance: "spotlight", Total: total, Items: []FileSearchItem{}}, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return FileSearchResult{
		Available: true,
		Instance:  "spotlight",
		Total:     total,
		Items:     ranked[offset:end],
	}, nil
}

func escapeSpotlightLiteral(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `'`, `\'`)
	return s
}

func buildSpotlightQueryExpr(query string) string {
	tokens := strings.Fields(strings.TrimSpace(query))
	if len(tokens) == 0 {
		return ""
	}
	parts := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		escaped := escapeSpotlightLiteral(tok)
		parts = append(parts, fmt.Sprintf("kMDItemFSName == '*%s*'cd", escaped))
	}
	return strings.Join(parts, " && ")
}

func isDarwinNoisePath(path string) bool {
	low := strings.ToLower(path)
	for _, seg := range []string{
		"/library/caches/",
		"/library/logs/",
		"/library/containers/",
		"/library/group containers/",
		"/library/application support/crashreporter/",
		"/.trash/",
		"/node_modules/",
		"/.git/objects/",
		"/__pycache__/",
		"/private/var/folders/",
		"/system/volumes/preboot/",
	} {
		if strings.Contains(low, seg) {
			return true
		}
	}
	return false
}

func isExcludedByRules(path string, rules FileSearchRules, queryLower string) bool {
	if rules.ScopeDir != "" {
		return false
	}
	low := strings.ToLower(filepath.Clean(path))
	for _, ex := range rules.ExcludeDirs {
		exClean := strings.ToLower(filepath.Clean(strings.TrimSpace(ex)))
		if exClean == "" {
			continue
		}
		if low == exClean || strings.HasPrefix(low, exClean+string(filepath.Separator)) {
			return true
		}
	}
	if rules.ExcludeNoise && !strings.Contains(queryLower, "node_modules") && !strings.Contains(queryLower, "cache") {
		if isDarwinNoisePath(low) {
			return true
		}
	}
	return false
}

func runSpotlightSearch(ctx context.Context, mdfindBin, query string, rules FileSearchRules) ([]FileSearchItem, error) {
	expr := buildSpotlightQueryExpr(query)
	if expr == "" {
		return []FileSearchItem{}, nil
	}

	args := make([]string, 0, 6)
	if scope := strings.TrimSpace(rules.ScopeDir); scope != "" {
		args = append(args, "-onlyin", scope)
	}
	args = append(args, expr)

	cmd := exec.CommandContext(ctx, mdfindBin, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	qLower := strings.ToLower(query)
	seen := make(map[string]bool, 128)
	items := make([]FileSearchItem, 0, 64)

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 32<<10), 256<<10)
	for scanner.Scan() {
		p := strings.TrimSpace(scanner.Text())
		if p == "" {
			continue
		}
		if isExcludedByRules(p, rules, qLower) {
			continue
		}
		low := strings.ToLower(p)
		if seen[low] {
			continue
		}
		info, statErr := os.Stat(p)
		if statErr != nil {
			continue
		}
		seen[low] = true
		size := info.Size()
		if info.IsDir() {
			size = -1
		}
		items = append(items, FileSearchItem{
			Name:       filepath.Base(p),
			Dir:        filepath.Dir(p),
			Path:       p,
			IsDir:      info.IsDir(),
			Size:       size,
			ModifiedAt: info.ModTime().Unix(),
		})
		if len(items) >= spotlightMaxRawPaths {
			break
		}
	}
	if cmd.Process != nil && len(items) >= spotlightMaxRawPaths {
		_ = cmd.Process.Kill()
	}
	_ = cmd.Wait()

	// If query is pure ASCII (possible Chinese Pinyin like "zhoubao" or "zb") and Spotlight
	// returned few hits, also scan priority directories / scopeDir so Pinyin filenames match seamlessly!
	if isPureASCIIQuery(query) && len(items) < 20 {
		scanDirs := rules.PriorityDirs
		if rules.ScopeDir != "" {
			scanDirs = []string{rules.ScopeDir}
		} else if len(scanDirs) == 0 {
			scanDirs = DefaultPriorityDirs()
		}
		extra := scanDarwinDirsForPinyin(ctx, scanDirs, query, rules, seen, 60)
		items = append(items, extra...)
	}

	return items, nil
}

func scanDarwinDirsForPinyin(ctx context.Context, dirs []string, query string, rules FileSearchRules, seen map[string]bool, maxAdd int) []FileSearchItem {
	var out []FileSearchItem
	qLower := strings.ToLower(strings.TrimSpace(query))
	var pyRegexes []*regexp.Regexp
	for _, tok := range strings.Fields(qLower) {
		if branches := buildPinyinRegexBranches(tok); len(branches) > 0 {
			if re, err := regexp.Compile("(?i)" + strings.Join(branches, "|")); err == nil {
				pyRegexes = append(pyRegexes, re)
			}
		}
	}
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if depth > 3 || len(out) >= maxAdd || ctx.Err() != nil {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, entry := range entries {
			if len(out) >= maxAdd || ctx.Err() != nil {
				return
			}
			name := entry.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			full := filepath.Join(dir, name)
			if isExcludedByRules(full, rules, qLower) {
				continue
			}
			low := strings.ToLower(full)
			if !seen[low] && nameMatchesPinyinOrFuzzy(name, qLower, pyRegexes) {
				if info, err := entry.Info(); err == nil {
					seen[low] = true
					size := info.Size()
					if info.IsDir() {
						size = -1
					}
					out = append(out, FileSearchItem{
						Name:       name,
						Dir:        dir,
						Path:       full,
						IsDir:      info.IsDir(),
						Size:       size,
						ModifiedAt: info.ModTime().Unix(),
					})
				}
			}
			if entry.IsDir() && depth < 3 && !strings.HasSuffix(strings.ToLower(name), ".app") {
				walk(full, depth+1)
			}
		}
	}
	for _, d := range dirs {
		if strings.TrimSpace(d) != "" {
			walk(filepath.Clean(d), 0)
		}
	}
	return out
}

func nameMatchesPinyinOrFuzzy(name, qLower string, pyRegexes []*regexp.Regexp) bool {
	if strings.Contains(strings.ToLower(name), qLower) {
		return true
	}
	if len(pyRegexes) > 0 {
		allMatched := true
		for _, re := range pyRegexes {
			if !re.MatchString(name) {
				allMatched = false
				break
			}
		}
		if allMatched {
			return true
		}
	}
	_, ok := ScoreEnglishFuzzy(name, qLower)
	return ok
}
