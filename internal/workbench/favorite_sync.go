package workbench

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

const (
	favoriteSyncStateFile     = "favorite-sync-state.json"
	defaultFavoriteSyncMins   = 30
	watchFallbackSyncInterval = 15 * time.Minute
	defaultWatchDebounce      = 1500 * time.Millisecond
	leveldbMinSyncCooldown    = 4 * time.Second
	maxFavoriteSyncStateURLs  = 20000
)

type favoriteSyncDiskState struct {
	SyncedURLs  map[string]bool `json:"syncedUrls"`
	IgnoredURLs map[string]bool `json:"ignoredUrls"`
	LastSyncAt  string          `json:"lastSyncAt,omitempty"`
	LastTrigger string          `json:"lastTrigger,omitempty"`
	LastAdded   int             `json:"lastAdded"`
	LastUpdated int             `json:"lastUpdated"`
	LastSkipped int             `json:"lastSkipped"`
	LastTotal   int             `json:"lastTotal"`
	LastError   string          `json:"lastError,omitempty"`
}

// SyncBrowserInfo describes a Chromium-based browser detected on this machine.
type SyncBrowserInfo struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	ProfileCount  int    `json:"profileCount"`
	HasBookmarks  bool   `json:"hasBookmarks"`
	HasInfinity   bool   `json:"hasInfinity"`
	BookmarkCount int    `json:"bookmarkCount"`
	InfinityCount int    `json:"infinityCount"`
}

type FavoriteSyncStatus struct {
	Enabled           bool              `json:"enabled"`
	Mode              string            `json:"mode"` // "watch" | "interval"
	IntervalMinutes   int               `json:"intervalMinutes"`
	Browsers          []string          `json:"browsers"`
	AvailableBrowsers []SyncBrowserInfo `json:"availableBrowsers"`
	ChromeBookmarks   bool              `json:"chromeBookmarks"`
	ChromeInfinity    bool              `json:"chromeInfinity"`
	Running           bool              `json:"running"`
	Watching          bool              `json:"watching"`
	WatchedDirs       int               `json:"watchedDirs"`
	LastSyncAt        string            `json:"lastSyncAt,omitempty"`
	LastTrigger       string            `json:"lastTrigger,omitempty"`
	LastAdded         int               `json:"lastAdded"`
	LastUpdated       int               `json:"lastUpdated"`
	LastSkipped       int               `json:"lastSkipped"`
	LastTotal         int               `json:"lastTotal"`
	LastError         string            `json:"lastError,omitempty"`
	IgnoredCount      int               `json:"ignoredCount"`
	DuplicateCount    int               `json:"duplicateCount"`
	LastDeduplicated  int               `json:"lastDeduplicated,omitempty"`
}

func syncedFavoriteID(canonicalKey string) string {
	sum := sha256.Sum256([]byte("envdock:favorite-sync:v1:" + canonicalKey))
	return hex.EncodeToString(sum[:16])
}

func hasFavoriteTag(tags []string, target string) bool {
	for _, t := range tags {
		if strings.EqualFold(strings.TrimSpace(t), target) {
			return true
		}
	}
	return false
}

func normalizeFavoriteSyncMode(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), "interval") {
		return "interval"
	}
	return "watch"
}

func normalizeFavoriteSyncBrowsers(raw []string) []string {
	if len(raw) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		id := strings.ToLower(strings.TrimSpace(item))
		if id == "" || len(id) > 64 || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
		if len(out) >= 32 {
			break
		}
	}
	return out
}

func discoverSyncBrowsers(localAppData string) []SyncBrowserInfo {
	roots := chromiumBrowserRoots(localAppData)
	out := make([]SyncBrowserInfo, 0, len(roots))
	for _, b := range roots {
		profs := browserProfileDirs(b)
		if len(profs) == 0 {
			continue
		}
		info := SyncBrowserInfo{
			ID:           b.ID,
			Name:         b.Name,
			ProfileCount: len(profs),
		}
		infSeen := make(map[string]bool)
		for _, profPath := range profs {
			bmPath := filepath.Join(profPath, "Bookmarks")
			if data, err := readImportFile(bmPath); err == nil {
				if items, _, err := parseChromiumBookmarks(data); err == nil && len(items) > 0 {
					info.HasBookmarks = true
					info.BookmarkCount += len(items)
				}
			}
			ldbDir := filepath.Join(profPath, "Local Storage", "leveldb")
			if st, err := os.Stat(ldbDir); err == nil && st.IsDir() {
				if vals, err := readLevelDBLatestValues(ldbDir, isInfinityStoreSiteKey); err == nil && len(vals) > 0 {
					for _, raw := range vals {
						txt := strings.TrimSpace(decodeChromeLocalStorageValue(raw))
						if txt == "" {
							continue
						}
						if items, _, err := parseInfinityBackup([]byte(txt)); err == nil && len(items) > 0 {
							for _, item := range items {
								if key := canonicalURL(item.URL); key != "" {
									infSeen[key] = true
								}
							}
						}
					}
					if len(infSeen) > 0 {
						info.HasInfinity = true
						info.InfinityCount = len(infSeen)
					}
				}
			}
		}
		out = append(out, info)
	}
	return out
}

func selectedSyncBrowserRoots(localAppData string, selectedIDs []string) []chromiumBrowserRoot {
	all := chromiumBrowserRoots(localAppData)
	if len(all) == 0 {
		return nil
	}
	ids := normalizeFavoriteSyncBrowsers(selectedIDs)
	if len(ids) == 0 {
		// Backward-compatible fallback: default to Chrome if browser list wasn't set.
		ids = []string{"chrome"}
	}
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	var out []chromiumBrowserRoot
	for _, b := range all {
		if wanted[strings.ToLower(b.ID)] {
			out = append(out, b)
		}
	}
	return out
}

func (s *Service) favoriteSyncAction(ctx context.Context, action string) (any, error) {
	switch action {
	case "favorite.syncStatus":
		return s.getFavoriteSyncStatus(ctx), nil
	case "favorite.syncNow":
		return s.SyncFavoritesNow(ctx)
	case "favorite.syncResetIgnored":
		s.resetFavoriteSyncIgnored()
		return s.getFavoriteSyncStatus(ctx), nil
	case "favorite.syncDeduplicate":
		return s.DeduplicateFavorites(ctx)
	default:
		return nil, errors.New("未知收藏同步操作")
	}
}

func (s *Service) wakeFavoriteSync() {
	if s.syncWake == nil {
		return
	}
	select {
	case s.syncWake <- struct{}{}:
	default:
	}
}

func (s *Service) favoriteSyncStatePath() string {
	dir := s.store.Dir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, favoriteSyncStateFile)
}

func (s *Service) loadFavoriteSyncStateLocked() {
	if s.syncStateLoaded {
		return
	}
	s.syncStateLoaded = true
	s.syncState = favoriteSyncDiskState{
		SyncedURLs:  make(map[string]bool),
		IgnoredURLs: make(map[string]bool),
	}
	path := s.favoriteSyncStatePath()
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) > 8<<20 {
		return
	}
	var loaded favoriteSyncDiskState
	if json.Unmarshal(data, &loaded) != nil {
		return
	}
	if loaded.SyncedURLs == nil {
		loaded.SyncedURLs = make(map[string]bool)
	}
	if loaded.IgnoredURLs == nil {
		loaded.IgnoredURLs = make(map[string]bool)
	}
	s.syncState = loaded
	s.syncStatus.LastSyncAt = loaded.LastSyncAt
	s.syncStatus.LastTrigger = loaded.LastTrigger
	s.syncStatus.LastAdded = loaded.LastAdded
	s.syncStatus.LastUpdated = loaded.LastUpdated
	s.syncStatus.LastSkipped = loaded.LastSkipped
	s.syncStatus.LastTotal = loaded.LastTotal
	s.syncStatus.LastError = loaded.LastError
}

func (s *Service) saveFavoriteSyncStateLocked() {
	path := s.favoriteSyncStatePath()
	if path == "" {
		return
	}
	if len(s.syncState.SyncedURLs) > maxFavoriteSyncStateURLs {
		trimmed := make(map[string]bool, maxFavoriteSyncStateURLs/2)
		n := 0
		for k := range s.syncState.SyncedURLs {
			trimmed[k] = true
			if n++; n >= maxFavoriteSyncStateURLs/2 {
				break
			}
		}
		s.syncState.SyncedURLs = trimmed
	}
	if len(s.syncState.IgnoredURLs) > maxFavoriteSyncStateURLs {
		trimmed := make(map[string]bool, maxFavoriteSyncStateURLs/2)
		n := 0
		for k := range s.syncState.IgnoredURLs {
			trimmed[k] = true
			if n++; n >= maxFavoriteSyncStateURLs/2 {
				break
			}
		}
		s.syncState.IgnoredURLs = trimmed
	}
	data, err := json.Marshal(s.syncState)
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if os.WriteFile(tmp, data, 0600) == nil {
		_ = os.Rename(tmp, path)
	}
}

func (s *Service) markSyncedFavoritesDeleted(urls []string) {
	if len(urls) == 0 {
		return
	}
	s.syncStateMu.Lock()
	defer s.syncStateMu.Unlock()
	s.loadFavoriteSyncStateLocked()
	changed := false
	for _, raw := range urls {
		key := canonicalURL(raw)
		if key != "" && s.syncState.SyncedURLs[key] && !s.syncState.IgnoredURLs[key] {
			s.syncState.IgnoredURLs[key] = true
			changed = true
		}
	}
	if changed {
		s.saveFavoriteSyncStateLocked()
	}
}

func (s *Service) clearFavoriteSyncIgnored(urls []string) {
	if len(urls) == 0 {
		return
	}
	s.syncStateMu.Lock()
	defer s.syncStateMu.Unlock()
	s.loadFavoriteSyncStateLocked()
	changed := false
	for _, raw := range urls {
		key := canonicalURL(raw)
		if key != "" && s.syncState.IgnoredURLs[key] {
			delete(s.syncState.IgnoredURLs, key)
			changed = true
		}
	}
	if changed {
		s.saveFavoriteSyncStateLocked()
	}
}

func (s *Service) resetFavoriteSyncIgnored() {
	s.syncStateMu.Lock()
	defer s.syncStateMu.Unlock()
	s.loadFavoriteSyncStateLocked()
	clear(s.syncState.IgnoredURLs)
	s.saveFavoriteSyncStateLocked()
}

func (s *Service) getFavoriteSyncStatus(ctx context.Context) FavoriteSyncStatus {
	cfg := s.storedSettingsFallback(ctx)
	interval := cfg.FavoriteSyncIntervalMinutes
	if interval < 5 || interval > 1440 {
		interval = defaultFavoriteSyncMins
	}
	browsers := normalizeFavoriteSyncBrowsers(cfg.FavoriteSyncBrowsers)
	available := discoverSyncBrowsers(browserDataBaseDir())
	dupCount := s.countDuplicateFavorites(ctx)

	s.syncStateMu.Lock()
	defer s.syncStateMu.Unlock()
	s.loadFavoriteSyncStateLocked()
	st := s.syncStatus
	st.Enabled = cfg.FavoriteSyncEnabled
	st.Mode = normalizeFavoriteSyncMode(cfg.FavoriteSyncMode)
	st.IntervalMinutes = interval
	st.Browsers = browsers
	st.AvailableBrowsers = available
	st.ChromeBookmarks = cfg.FavoriteSyncChromeBookmarks
	st.ChromeInfinity = cfg.FavoriteSyncChromeInfinity
	st.IgnoredCount = len(s.syncState.IgnoredURLs)
	st.DuplicateCount = dupCount
	return st
}

func (s *Service) countDuplicateFavorites(ctx context.Context) int {
	favs, err := list[Favorite](ctx, s.store, "favorite")
	if err != nil || len(favs) <= 1 {
		return 0
	}
	seen := make(map[string]bool, len(favs))
	dups := 0
	for _, fav := range favs {
		key := canonicalURL(fav.URL)
		if key == "" {
			continue
		}
		if seen[key] {
			dups++
		} else {
			seen[key] = true
		}
	}
	return dups
}

func pickPrimaryFavorite(canonicalKey string, group []Favorite) int {
	detID := syncedFavoriteID(canonicalKey)
	score := func(f Favorite) int {
		sc := 0
		cleanName := sanitizeImportText(f.Name, 200)
		if cleanName != "" && !hasInvisibleFormatRunes(f.Name) {
			sc += 20
		}
		if cleanName != "" && !strings.EqualFold(cleanName, hostFromURL(f.URL)) {
			sc += 10
		}
		if strings.TrimSpace(f.Description) != "" {
			sc += 15
		}
		grp := strings.TrimSpace(f.Group)
		if grp != "" && !strings.EqualFold(grp, "Infinity") {
			sc += 8
		} else if grp != "" {
			sc += 2
		}
		if !hasFavoriteTag(f.Tags, "Infinity") && len(f.Tags) > 0 {
			sc += 6
		}
		sc += min(len(f.Tags), 5)
		if f.ID == detID {
			sc += 4
		}
		return sc
	}
	bestIdx := 0
	bestScore := score(group[0])
	for i := 1; i < len(group); i++ {
		sc := score(group[i])
		if sc > bestScore || (sc == bestScore && group[i].ID < group[bestIdx].ID) {
			bestIdx = i
			bestScore = sc
		}
	}
	return bestIdx
}

// DeduplicateFavorites merges duplicate favorite records that share the same
// canonical URL, preserving tags/descriptions/groups and deleting redundant IDs
// without adding their URLs to the sync ignored list.
func (s *Service) DeduplicateFavorites(ctx context.Context) (FavoriteSyncStatus, error) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	removed, _, err := s.deduplicateFavoritesLocked(ctx)
	st := s.getFavoriteSyncStatus(ctx)
	st.LastDeduplicated = removed
	return st, err
}

// deduplicateFavoritesAuto runs deterministic canonical-URL deduplication after
// remote WebDAV pulls so legacy/cross-device duplicate favorite IDs converge to
// a single record automatically across machines.
func (s *Service) deduplicateFavoritesAuto(ctx context.Context) (int, error) {
	s.syncMu.Lock()
	removed, _, err := s.deduplicateFavoritesLocked(ctx)
	s.syncMu.Unlock()
	if err == nil && removed > 0 && s.platform != nil {
		s.platform.NotifyFavoritesSynced(removed)
	}
	return removed, err
}

func (s *Service) deduplicateFavoritesLocked(ctx context.Context) (removed int, updated int, err error) {
	favs, err := list[Favorite](ctx, s.store, "favorite")
	if err != nil {
		return 0, 0, err
	}
	byURL := make(map[string][]Favorite, len(favs))
	var urlOrder []string
	for _, fav := range favs {
		key := canonicalURL(fav.URL)
		if key == "" {
			continue
		}
		if _, ok := byURL[key]; !ok {
			urlOrder = append(urlOrder, key)
		}
		byURL[key] = append(byURL[key], fav)
	}

	var (
		updates   []store.Record
		removeIDs []string
	)
	for _, key := range urlOrder {
		group := byURL[key]
		if len(group) <= 1 {
			continue
		}
		keepIdx := pickPrimaryFavorite(key, group)
		kept := group[keepIdx]
		changed := false
		for i, dup := range group {
			if i == keepIdx {
				continue
			}
			removeIDs = append(removeIDs, dup.ID)
			mergedTags := mergeTags(kept.Tags, dup.Tags)
			if len(mergedTags) != len(kept.Tags) {
				kept.Tags = mergedTags
				changed = true
			}
			if strings.TrimSpace(kept.Description) == "" && strings.TrimSpace(dup.Description) != "" {
				kept.Description = sanitizeImportText(dup.Description, 8192)
				changed = true
			}
			if (strings.TrimSpace(kept.Group) == "" || strings.EqualFold(strings.TrimSpace(kept.Group), "Infinity")) &&
				strings.TrimSpace(dup.Group) != "" && !strings.EqualFold(strings.TrimSpace(dup.Group), "Infinity") {
				kept.Group = sanitizeImportText(dup.Group, 100)
				changed = true
			}
			if hasInvisibleFormatRunes(kept.Name) && !hasInvisibleFormatRunes(dup.Name) && strings.TrimSpace(dup.Name) != "" {
				kept.Name = sanitizeImportText(dup.Name, 200)
				changed = true
			}
		}
		if changed {
			rec, recErr := record("favorite", kept.ID, kept)
			if recErr != nil {
				return 0, 0, recErr
			}
			updates = append(updates, rec)
		}
	}

	if len(updates) > 0 {
		if err := s.store.PutBatch(ctx, updates); err != nil {
			return 0, 0, err
		}
	}
	if len(removeIDs) > 0 {
		sort.Strings(removeIDs)
		if err := s.store.Delete(ctx, "favorite", removeIDs); err != nil {
			return 0, 0, err
		}
	}
	if len(updates) > 0 || len(removeIDs) > 0 {
		s.wakeWebDAVSyncFor("favorite")
	}
	return len(removeIDs), len(updates), nil
}

// SyncFavoritesNow performs a one-way incremental deduplicated sync from all
// selected Chromium browsers' bookmarks and/or Infinity extension data into
// EnvDock favorites. It never writes back to any browser, never overwrites
// existing favorites, and skips URLs explicitly deleted by the user in EnvDock.
func (s *Service) SyncFavoritesNow(ctx context.Context) (FavoriteSyncStatus, error) {
	return s.syncFavoritesWithTrigger(ctx, "manual")
}

func (s *Service) syncFavoritesWithTrigger(ctx context.Context, trigger string) (FavoriteSyncStatus, error) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	cfg := s.storedSettingsFallback(ctx)
	if !cfg.FavoriteSyncChromeBookmarks && !cfg.FavoriteSyncChromeInfinity {
		return s.getFavoriteSyncStatus(ctx), errors.New("请至少勾选一种同步内容（浏览器书签或 Infinity 新标签页）")
	}

	s.syncStateMu.Lock()
	s.loadFavoriteSyncStateLocked()
	s.syncStatus.Running = true
	s.syncStateMu.Unlock()

	defer func() {
		s.syncStateMu.Lock()
		s.syncStatus.Running = false
		s.syncStateMu.Unlock()
	}()

	localAppData := browserDataBaseDir()
	selectedRoots := selectedSyncBrowserRoots(localAppData, cfg.FavoriteSyncBrowsers)

	type mergedCandidate struct {
		name         string
		url          string
		group        string
		description  string
		tags         []string
		fromInfinity bool
	}
	mergedByURL := make(map[string]*mergedCandidate)
	order := make([]string, 0)

	addCandidate := func(item ImportCandidate, sourceTag string, preferMeta bool) {
		rawURL := sanitizeImportText(item.URL, 2048)
		if validURL(rawURL) != nil {
			return
		}
		key := canonicalURL(rawURL)
		if key == "" {
			return
		}
		name := sanitizeImportText(item.Name, 200)
		if name == "" {
			name = hostFromURL(rawURL)
		}
		group := sanitizeImportText(item.Group, 100)
		desc := sanitizeImportText(item.Description, 8192)
		tags := normalizeImportTags(item.Tags, sourceTag)

		if existing, ok := mergedByURL[key]; ok {
			if preferMeta {
				if existing.fromInfinity {
					// Preserve richer Infinity custom bgText/description and specific folder groups across browsers.
					if desc != "" || existing.description == "" {
						if name != "" {
							existing.name = name
						}
						if desc != "" {
							existing.description = desc
						}
					}
					if group != "" && (!strings.EqualFold(group, "Infinity") || existing.group == "") {
						existing.group = group
					}
				} else {
					if name != "" {
						existing.name = name
					}
					if group != "" {
						existing.group = group
					}
					if desc != "" {
						existing.description = desc
					}
					existing.fromInfinity = true
				}
			} else if existing.description == "" && desc != "" {
				existing.description = desc
			}
			existing.tags = mergeTags(existing.tags, tags)
			return
		}
		mergedByURL[key] = &mergedCandidate{
			name:         name,
			url:          rawURL,
			group:        group,
			description:  desc,
			tags:         tags,
			fromInfinity: preferMeta,
		}
		order = append(order, key)
	}

	// 1. 优先采集各已选浏览器的 Infinity 扩展数据（文件夹分组更贴近常用快捷入口）
	if cfg.FavoriteSyncChromeInfinity {
		for _, browser := range selectedRoots {
			for _, profDir := range browserProfileDirs(browser) {
				ldbDir := filepath.Join(profDir, "Local Storage", "leveldb")
				if info, err := os.Stat(ldbDir); err != nil || !info.IsDir() {
					continue
				}
				values, err := readLevelDBLatestValues(ldbDir, isInfinityStoreSiteKey)
				if err != nil {
					continue
				}
				for _, raw := range values {
					txt := strings.TrimSpace(decodeChromeLocalStorageValue(raw))
					if txt == "" {
						continue
					}
					items, _, err := parseInfinityBackup([]byte(txt))
					if err != nil {
						continue
					}
					for _, item := range items {
						addCandidate(item, "Infinity", true)
					}
				}
			}
		}
	}

	// 2. 采集各已选浏览器书签
	if cfg.FavoriteSyncChromeBookmarks {
		for _, browser := range selectedRoots {
			tag := browser.Name + " 书签"
			for _, profDir := range browserProfileDirs(browser) {
				data, err := readImportFile(filepath.Join(profDir, "Bookmarks"))
				if err != nil {
					continue
				}
				items, _, err := parseChromiumBookmarks(data)
				if err != nil {
					continue
				}
				for _, item := range items {
					addCandidate(item, tag, false)
				}
			}
		}
	}

	// Collapse any pre-existing duplicate canonical URLs before enriching so
	// we never bump timestamps on doomed duplicate IDs (which would resurrect
	// them during bidirectional WebDAV sync).
	autoDedupRemoved, _, dedupErr := s.deduplicateFavoritesLocked(ctx)
	if dedupErr != nil {
		s.recordSyncOutcome(0, 0, 0, len(order), trigger, dedupErr.Error())
		return s.getFavoriteSyncStatus(ctx), dedupErr
	}

	existingFavs, err := list[Favorite](ctx, s.store, "favorite")
	if err != nil {
		s.recordSyncOutcome(0, 0, 0, len(order), trigger, err.Error())
		return s.getFavoriteSyncStatus(ctx), err
	}
	existingByURL := make(map[string][]Favorite, len(existingFavs))
	for _, fav := range existingFavs {
		if key := canonicalURL(fav.URL); key != "" {
			existingByURL[key] = append(existingByURL[key], fav)
		}
	}

	s.syncStateMu.Lock()
	ignoredSnapshot := make(map[string]bool, len(s.syncState.IgnoredURLs))
	for k := range s.syncState.IgnoredURLs {
		ignoredSnapshot[k] = true
	}
	s.syncStateMu.Unlock()

	var (
		batch           []store.Record
		newlyAdded      []string
		updatedCount    int
		matchedExisting []string
		skipped         int
	)
	for _, key := range order {
		cand := mergedByURL[key]
		if existingList, exists := existingByURL[key]; exists {
			matchedExisting = append(matchedExisting, key)
			enrichedAny := false
			for _, prev := range existingList {
				if upgraded, ok := enrichSyncedFavorite(prev, cand.name, cand.description, cand.tags, cand.fromInfinity); ok {
					rec, recErr := record("favorite", upgraded.ID, upgraded)
					if recErr != nil {
						s.recordSyncOutcome(0, 0, skipped, len(order), trigger, recErr.Error())
						return s.getFavoriteSyncStatus(ctx), recErr
					}
					batch = append(batch, rec)
					enrichedAny = true
				}
			}
			if enrichedAny {
				updatedCount++
			} else {
				skipped++
			}
			continue
		}
		if ignoredSnapshot[key] {
			skipped++
			continue
		}
		fav := Favorite{
			ID:          syncedFavoriteID(key),
			Name:        cand.name,
			URL:         cand.url,
			Group:       cand.group,
			Tags:        cand.tags,
			Description: cand.description,
		}
		rec, recErr := record("favorite", fav.ID, fav)
		if recErr != nil {
			s.recordSyncOutcome(0, 0, skipped, len(order), trigger, recErr.Error())
			return s.getFavoriteSyncStatus(ctx), recErr
		}
		batch = append(batch, rec)
		newlyAdded = append(newlyAdded, key)
		if len(batch) >= maxImportItems {
			break
		}
	}

	if len(batch) > 0 {
		if err := s.store.PutBatch(ctx, batch); err != nil {
			s.recordSyncOutcome(0, 0, skipped, len(order), trigger, err.Error())
			return s.getFavoriteSyncStatus(ctx), err
		}
		s.wakeWebDAVSyncFor("favorite")
	}
	if len(newlyAdded) > 0 || len(matchedExisting) > 0 {
		s.syncStateMu.Lock()
		for _, key := range newlyAdded {
			s.syncState.SyncedURLs[key] = true
		}
		for _, key := range matchedExisting {
			s.syncState.SyncedURLs[key] = true
		}
		s.syncStateMu.Unlock()
	}

	s.recordSyncOutcome(len(newlyAdded), updatedCount, skipped, len(order), trigger, "")
	if (len(newlyAdded) > 0 || updatedCount > 0 || autoDedupRemoved > 0) && trigger != "manual" && s.platform != nil {
		s.platform.NotifyFavoritesSynced(len(newlyAdded) + updatedCount + autoDedupRemoved)
	}
	st := s.getFavoriteSyncStatus(ctx)
	st.LastDeduplicated = autoDedupRemoved
	return st, nil
}

// enrichSyncedFavorite updates previously auto-synced Infinity favorites when
// Infinity provides a custom bgText label (or cleans DingTalk zero-width
// watermarks / empty hostname fallbacks) without ever overwriting manually
// authored favorites.
func enrichSyncedFavorite(prev Favorite, candName, candDesc string, candTags []string, fromInfinity bool) (Favorite, bool) {
	isInfinityFav := hasFavoriteTag(prev.Tags, "Infinity") || strings.EqualFold(strings.TrimSpace(prev.Group), "Infinity")
	hasCorruptName := hasInvisibleFormatRunes(prev.Name)
	if !hasCorruptName && (!fromInfinity || !isInfinityFav) {
		return prev, false
	}

	next := prev
	changed := false
	prevNameFold := compactFold(prev.Name)
	prevDescTrim := strings.TrimSpace(prev.Description)
	prevHost := hostFromURL(prev.URL)

	if hasCorruptName && candName != "" {
		next.Name = candName
		if prevDescTrim == "" && candDesc != "" {
			next.Description = candDesc
		}
		changed = true
	} else if fromInfinity && isInfinityFav {
		switch {
		case candDesc != "" && prevDescTrim == "" &&
			(prevNameFold == compactFold(candDesc) || strings.EqualFold(strings.TrimSpace(prev.Name), prevHost) || prevNameFold == ""):
			// Upgrade legacy Infinity import from webpage title to custom bgText + original title in description.
			next.Name = candName
			next.Description = candDesc
			changed = true
		case candDesc != "" && prevDescTrim != "" && compactFold(prevDescTrim) == compactFold(candDesc) && prev.Name != candName:
			// Reflect user edits to Infinity custom bgText when description still matches the webpage title.
			next.Name = candName
			changed = true
		case strings.EqualFold(strings.TrimSpace(prev.Name), prevHost) && candName != "" && !strings.EqualFold(candName, prevHost):
			// Upgrade hostname fallback (when Infinity page name was empty) to bgText/title.
			next.Name = candName
			if prevDescTrim == "" && candDesc != "" {
				next.Description = candDesc
			}
			changed = true
		}
	}

	if !changed {
		return prev, false
	}
	next.Tags = mergeTags(prev.Tags, candTags)
	return next, true
}

func (s *Service) recordSyncOutcome(added, updated, skipped, total int, trigger, errMsg string) {
	now := time.Now().Format(time.RFC3339)
	s.syncStateMu.Lock()
	defer s.syncStateMu.Unlock()
	s.loadFavoriteSyncStateLocked()
	s.syncStatus.Running = false
	s.syncStatus.LastSyncAt = now
	s.syncStatus.LastTrigger = trigger
	s.syncStatus.LastAdded = added
	s.syncStatus.LastUpdated = updated
	s.syncStatus.LastSkipped = skipped
	s.syncStatus.LastTotal = total
	s.syncStatus.LastError = errMsg
	s.syncState.LastSyncAt = now
	s.syncState.LastTrigger = trigger
	s.syncState.LastAdded = added
	s.syncState.LastUpdated = updated
	s.syncState.LastSkipped = skipped
	s.syncState.LastTotal = total
	s.syncState.LastError = errMsg
	s.saveFavoriteSyncStateLocked()
}

func buildFavoriteWatchTargets(localAppData string, cfg Settings) []winsys.DirWatchTarget {
	roots := selectedSyncBrowserRoots(localAppData, cfg.FavoriteSyncBrowsers)
	targets := make([]winsys.DirWatchTarget, 0, len(roots)*3)

	matchBookmark := func(name string) bool {
		return strings.EqualFold(name, "Bookmarks")
	}
	matchLevelDB := func(name string) bool {
		lower := strings.ToLower(name)
		return strings.HasSuffix(lower, ".log") ||
			strings.HasSuffix(lower, ".ldb") ||
			strings.HasPrefix(lower, "manifest-") ||
			lower == "current"
	}
	matchProfileDir := func(name string) bool {
		return name == "Default" || strings.HasPrefix(name, "Profile ")
	}

	for _, browser := range roots {
		if !browser.FlatProfile {
			targets = append(targets, winsys.DirWatchTarget{
				Dir:   browser.UserData,
				Match: matchProfileDir,
			})
		}
		for _, profDir := range browserProfileDirs(browser) {
			if cfg.FavoriteSyncChromeBookmarks {
				targets = append(targets, winsys.DirWatchTarget{
					Dir:   profDir,
					Match: matchBookmark,
				})
			}
			if cfg.FavoriteSyncChromeInfinity {
				ldbDir := filepath.Join(profDir, "Local Storage", "leveldb")
				if st, err := os.Stat(ldbDir); err == nil && st.IsDir() {
					targets = append(targets, winsys.DirWatchTarget{
						Dir:   ldbDir,
						Match: matchLevelDB,
					})
				}
			}
		}
	}
	return targets
}

// RunFavoriteSync runs real-time Win32 file-change watching (default) or periodic
// incremental one-way sync while enabled in settings.
func (s *Service) RunFavoriteSync(ctx context.Context) {
	var (
		wasEnabled          bool
		lastRun             time.Time
		lastLevelDBSync     time.Time
		pendingLevelDBRetry bool
		watcher             *winsys.DirWatcher
		watchSig            string
		watchTriggerCh      = make(chan string, 8)
	)

	setWatchStatus := func(watching bool, count int) {
		s.syncStateMu.Lock()
		s.syncStatus.Watching = watching
		s.syncStatus.WatchedDirs = count
		s.syncStateMu.Unlock()
	}

	closeWatcher := func() {
		if watcher != nil {
			watcher.Close()
			watcher = nil
		}
		watchSig = ""
		setWatchStatus(false, 0)
	}
	defer closeWatcher()

	runSafe := func(trigger string) {
		defer func() {
			if r := recover(); r != nil {
				fmt.Fprintf(os.Stderr, "EnvDock favorite sync panic: %v\n", r)
			}
		}()
		if _, err := s.syncFavoritesWithTrigger(ctx, trigger); err != nil {
			fmt.Fprintln(os.Stderr, "EnvDock favorite sync:", err)
		}
	}

	rebuildWatcher := func(cfg Settings) {
		localAppData := browserDataBaseDir()
		sig := fmt.Sprintf("%s|%v|%v|%s",
			strings.Join(normalizeFavoriteSyncBrowsers(cfg.FavoriteSyncBrowsers), ","),
			cfg.FavoriteSyncChromeBookmarks,
			cfg.FavoriteSyncChromeInfinity,
			strings.ToLower(filepath.Clean(localAppData)),
		)
		if watcher != nil && watchSig == sig {
			return
		}
		closeWatcher()
		targets := buildFavoriteWatchTargets(localAppData, cfg)
		debounce := s.syncWatchDebounce
		if debounce <= 0 {
			debounce = defaultWatchDebounce
		}
		w, err := winsys.StartDirWatcher(targets, debounce, func(changedPath string) {
			select {
			case watchTriggerCh <- changedPath:
			default:
			}
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, "EnvDock favorite watcher:", err)
			return
		}
		watcher = w
		watchSig = sig
		setWatchStatus(w.WatchedCount() > 0, w.WatchedCount())
	}

	reconcile := func() time.Duration {
		cfg := s.storedSettingsFallback(ctx)
		if !cfg.FavoriteSyncEnabled || (!cfg.FavoriteSyncChromeBookmarks && !cfg.FavoriteSyncChromeInfinity) {
			wasEnabled = false
			closeWatcher()
			return time.Hour
		}
		mode := normalizeFavoriteSyncMode(cfg.FavoriteSyncMode)
		now := time.Now()

		if mode == "watch" {
			rebuildWatcher(cfg)
			if !wasEnabled || lastRun.IsZero() || now.Sub(lastRun) >= watchFallbackSyncInterval {
				trigger := "interval"
				if !wasEnabled || lastRun.IsZero() {
					trigger = "startup"
				}
				wasEnabled = true
				lastRun = now
				runSafe(trigger)
			}
			// Re-evaluate watcher targets on fallback interval in case new profiles were created.
			return watchFallbackSyncInterval
		}

		// Periodic interval-only mode.
		closeWatcher()
		mins := cfg.FavoriteSyncIntervalMinutes
		if mins < 5 || mins > 1440 {
			mins = defaultFavoriteSyncMins
		}
		interval := time.Duration(mins) * time.Minute
		if !wasEnabled || lastRun.IsZero() || now.Sub(lastRun) >= interval {
			trigger := "interval"
			if !wasEnabled || lastRun.IsZero() {
				trigger = "startup"
			}
			wasEnabled = true
			lastRun = now
			runSafe(trigger)
			return interval
		}
		return interval - now.Sub(lastRun)
	}

	// 启动后稍等 2 秒再启动监听与首次检查，避开应用冷启动峰值。
	initialDelay := 2 * time.Second
	if s.syncWatchDebounce > 0 && s.syncWatchDebounce < initialDelay {
		initialDelay = s.syncWatchDebounce
	}
	timer := time.NewTimer(initialDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			// In watch mode, refresh watcher handles in case new browser profiles appeared.
			if watchSig != "" {
				watchSig = ""
			}
			next := reconcile()
			timer.Reset(next)
		case <-s.syncWake:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			next := reconcile()
			timer.Reset(next)
		case changedPath := <-watchTriggerCh:
			cfg := s.storedSettingsFallback(ctx)
			if !cfg.FavoriteSyncEnabled || normalizeFavoriteSyncMode(cfg.FavoriteSyncMode) != "watch" {
				continue
			}
			lower := strings.ToLower(filepath.ToSlash(changedPath))
			isLevelDB := strings.Contains(lower, `/local storage/leveldb`)
			isProfileDir := !isLevelDB && !strings.HasSuffix(lower, `/bookmarks`)
			if isProfileDir {
				// New profile directory created: refresh watched directories immediately.
				watchSig = ""
				rebuildWatcher(cfg)
			}
			if isLevelDB {
				if elapsed := time.Since(lastLevelDBSync); elapsed < leveldbMinSyncCooldown {
					if !pendingLevelDBRetry {
						pendingLevelDBRetry = true
						wait := leveldbMinSyncCooldown - elapsed + 100*time.Millisecond
						pathCopy := changedPath
						time.AfterFunc(wait, func() {
							select {
							case watchTriggerCh <- pathCopy:
							default:
							}
						})
					}
					continue
				}
				pendingLevelDBRetry = false
				lastLevelDBSync = time.Now()
			}
			lastRun = time.Now()
			runSafe("watch")
		}
	}
}
