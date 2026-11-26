package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"envdock/internal/store"
)

const (
	favoriteSyncStateFile    = "favorite-sync-state.json"
	defaultFavoriteSyncMins  = 30
	maxFavoriteSyncStateURLs = 20000
)

type favoriteSyncDiskState struct {
	SyncedURLs  map[string]bool `json:"syncedUrls"`
	IgnoredURLs map[string]bool `json:"ignoredUrls"`
	LastSyncAt  string          `json:"lastSyncAt,omitempty"`
	LastAdded   int             `json:"lastAdded"`
	LastSkipped int             `json:"lastSkipped"`
	LastTotal   int             `json:"lastTotal"`
	LastError   string          `json:"lastError,omitempty"`
}

type FavoriteSyncStatus struct {
	Enabled         bool   `json:"enabled"`
	IntervalMinutes int    `json:"intervalMinutes"`
	ChromeBookmarks bool   `json:"chromeBookmarks"`
	ChromeInfinity  bool   `json:"chromeInfinity"`
	Running         bool   `json:"running"`
	LastSyncAt      string `json:"lastSyncAt,omitempty"`
	LastAdded       int    `json:"lastAdded"`
	LastSkipped     int    `json:"lastSkipped"`
	LastTotal       int    `json:"lastTotal"`
	LastError       string `json:"lastError,omitempty"`
	IgnoredCount    int    `json:"ignoredCount"`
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
	s.syncStatus.LastAdded = loaded.LastAdded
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
	s.syncStateMu.Lock()
	defer s.syncStateMu.Unlock()
	s.loadFavoriteSyncStateLocked()
	st := s.syncStatus
	st.Enabled = cfg.FavoriteSyncEnabled
	st.IntervalMinutes = interval
	st.ChromeBookmarks = cfg.FavoriteSyncChromeBookmarks
	st.ChromeInfinity = cfg.FavoriteSyncChromeInfinity
	st.IgnoredCount = len(s.syncState.IgnoredURLs)
	return st
}

// SyncFavoritesNow performs a one-way incremental deduplicated sync from Chrome
// bookmarks and/or Chrome Infinity extension data into EnvDock favorites.
// It never writes back to Chrome, never overwrites existing favorites, and skips
// URLs that the user previously synced and explicitly deleted in EnvDock.
func (s *Service) SyncFavoritesNow(ctx context.Context) (FavoriteSyncStatus, error) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	cfg := s.storedSettingsFallback(ctx)
	if !cfg.FavoriteSyncChromeBookmarks && !cfg.FavoriteSyncChromeInfinity {
		return s.getFavoriteSyncStatus(ctx), errors.New("请至少勾选一个同步来源（Chrome 书签或 Chrome Infinity）")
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

	localAppData := os.Getenv("LOCALAPPDATA")
	type mergedCandidate struct {
		name  string
		url   string
		group string
		tags  []string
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
		tags := normalizeImportTags(item.Tags, sourceTag)

		if existing, ok := mergedByURL[key]; ok {
			if preferMeta {
				if name != "" {
					existing.name = name
				}
				if group != "" {
					existing.group = group
				}
			}
			existing.tags = mergeTags(existing.tags, tags)
			return
		}
		mergedByURL[key] = &mergedCandidate{
			name:  name,
			url:   rawURL,
			group: group,
			tags:  tags,
		}
		order = append(order, key)
	}

	// 直接遍历 Chrome Profile，单次读取解析，不重复扫描 Edge/Brave 或二次解析文件。
	var chromeProfiles []string
	if strings.TrimSpace(localAppData) != "" {
		chromeUserData := filepath.Join(localAppData, "Google", "Chrome", "User Data")
		if entries, err := os.ReadDir(chromeUserData); err == nil {
			for _, entry := range entries {
				if !entry.IsDir() {
					continue
				}
				name := entry.Name()
				if name == "Default" || strings.HasPrefix(name, "Profile ") {
					chromeProfiles = append(chromeProfiles, filepath.Join(chromeUserData, name))
				}
			}
		}
	}

	// 1. 优先采集 Chrome Infinity（文件夹分组更贴近用户日常快捷入口）
	if cfg.FavoriteSyncChromeInfinity {
		for _, profDir := range chromeProfiles {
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

	// 2. 采集 Chrome 书签
	if cfg.FavoriteSyncChromeBookmarks {
		for _, profDir := range chromeProfiles {
			data, err := readImportFile(filepath.Join(profDir, "Bookmarks"))
			if err != nil {
				continue
			}
			items, _, err := parseChromiumBookmarks(data)
			if err != nil {
				continue
			}
			for _, item := range items {
				addCandidate(item, "Chrome 书签", false)
			}
		}
	}

	existingFavs, err := list[Favorite](ctx, s.store, "favorite")
	if err != nil {
		s.recordSyncOutcome(0, 0, len(order), err.Error())
		return s.getFavoriteSyncStatus(ctx), err
	}
	existingURLs := make(map[string]bool, len(existingFavs))
	for _, fav := range existingFavs {
		existingURLs[canonicalURL(fav.URL)] = true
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
		matchedExisting []string
		skipped         int
	)
	for _, key := range order {
		if existingURLs[key] {
			matchedExisting = append(matchedExisting, key)
			skipped++
			continue
		}
		if ignoredSnapshot[key] {
			skipped++
			continue
		}
		cand := mergedByURL[key]
		fav := Favorite{
			ID:    newID(),
			Name:  cand.name,
			URL:   cand.url,
			Group: cand.group,
			Tags:  cand.tags,
		}
		rec, recErr := record("favorite", fav.ID, fav)
		if recErr != nil {
			s.recordSyncOutcome(0, skipped, len(order), recErr.Error())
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
			s.recordSyncOutcome(0, skipped, len(order), err.Error())
			return s.getFavoriteSyncStatus(ctx), err
		}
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

	s.recordSyncOutcome(len(batch), skipped, len(order), "")
	return s.getFavoriteSyncStatus(ctx), nil
}

func (s *Service) recordSyncOutcome(added, skipped, total int, errMsg string) {
	now := time.Now().Format(time.RFC3339)
	s.syncStateMu.Lock()
	defer s.syncStateMu.Unlock()
	s.loadFavoriteSyncStateLocked()
	s.syncStatus.Running = false
	s.syncStatus.LastSyncAt = now
	s.syncStatus.LastAdded = added
	s.syncStatus.LastSkipped = skipped
	s.syncStatus.LastTotal = total
	s.syncStatus.LastError = errMsg
	s.syncState.LastSyncAt = now
	s.syncState.LastAdded = added
	s.syncState.LastSkipped = skipped
	s.syncState.LastTotal = total
	s.syncState.LastError = errMsg
	s.saveFavoriteSyncStateLocked()
}

// RunFavoriteSync runs periodic incremental one-way sync while enabled in settings.
func (s *Service) RunFavoriteSync(ctx context.Context) {
	var (
		wasEnabled bool
		lastRun    time.Time
	)
	runSafe := func() {
		defer func() {
			if r := recover(); r != nil {
				fmt.Fprintf(os.Stderr, "EnvDock favorite sync panic: %v\n", r)
			}
		}()
		if _, err := s.SyncFavoritesNow(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "EnvDock favorite sync:", err)
		}
	}
	check := func() time.Duration {
		cfg := s.storedSettingsFallback(ctx)
		if !cfg.FavoriteSyncEnabled || (!cfg.FavoriteSyncChromeBookmarks && !cfg.FavoriteSyncChromeInfinity) {
			wasEnabled = false
			return time.Hour
		}
		mins := cfg.FavoriteSyncIntervalMinutes
		if mins < 5 || mins > 1440 {
			mins = defaultFavoriteSyncMins
		}
		interval := time.Duration(mins) * time.Minute
		now := time.Now()
		// 首次启动或刚开启同步开关时立即同步一次；之后严格按设定间隔执行。
		if !wasEnabled || lastRun.IsZero() || now.Sub(lastRun) >= interval {
			wasEnabled = true
			lastRun = now
			runSafe()
			return interval
		}
		return interval - now.Sub(lastRun)
	}

	// 启动后稍等 3 秒再执行首次检查，避开应用冷启动峰值。
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			next := check()
			timer.Reset(next)
		case <-s.syncWake:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			next := check()
			timer.Reset(next)
		}
	}
}
