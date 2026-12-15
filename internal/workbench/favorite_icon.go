package workbench

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"
	_ "modernc.org/sqlite"
)

const (
	faviconCacheDirName    = "favicons"
	maxFaviconBatchIDs     = 64
	maxFaviconBytes        = 128 << 10 // 128 KB
	maxFaviconHTMLBytes    = 64 << 10  // 64 KB (<head> scan only)
	maxBrowserFaviconDB    = 64 << 20  // 64 MB safety cap
	maxFaviconDiskFiles    = 600
	pruneFaviconTarget     = 500
	faviconBatchTimeout    = 8 * time.Second
	faviconHTTPTimeout     = 3000 * time.Millisecond
	faviconMissTTL         = 15 * time.Minute
	browserFaviconIndexTTL = 10 * time.Minute
	faviconFetchWorkers    = 6
)

var sharedFaviconHTTPClient = &http.Client{
	Timeout: faviconHTTPTimeout,
	Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   1500 * time.Millisecond,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   2000 * time.Millisecond,
		ResponseHeaderTimeout: 2500 * time.Millisecond,
		MaxIdleConns:          24,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       60 * time.Second,
	},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 4 {
			return errors.New("too many redirects")
		}
		if validURL(req.URL.String()) != nil {
			return errors.New("disallowed redirect scheme")
		}
		// 允许原本就是本机/内网的收藏，但禁止公网域名重定向到本机回环或链路本地地址。
		if len(via) > 0 && !isLoopbackOrLinkLocalHost(via[0].URL.Hostname()) && isLoopbackOrLinkLocalHost(req.URL.Hostname()) {
			return errors.New("disallowed cross-zone redirect")
		}
		return nil
	},
}

func isLoopbackOrLinkLocalHost(host string) bool {
	h := strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	if h == "" || h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()
}

type browserFaviconEntry struct {
	data  []byte
	width int
}

type faviconTarget struct {
	key       string
	rawURL    string
	urlKey    string
	originKey string
}

func (s *Service) favoriteFavicons(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		IDs         []string `json:"ids"`
		FetchRemote bool     `json:"fetchRemote"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if len(p.IDs) == 0 {
		return map[string]any{"icons": map[string]string{}}, nil
	}
	if len(p.IDs) > maxFaviconBatchIDs {
		p.IDs = p.IDs[:maxFaviconBatchIDs]
	}

	_, favs, _, _, err := s.cachedStoreRecords(ctx)
	if err != nil {
		return nil, err
	}
	favByID := make(map[string]Favorite, len(favs))
	for _, f := range favs {
		favByID[f.ID] = f
	}
	targets := make([]faviconTarget, 0, len(p.IDs))
	seenID := make(map[string]bool, len(p.IDs))
	for _, id := range p.IDs {
		id = strings.TrimSpace(id)
		if id == "" || seenID[id] {
			continue
		}
		seenID[id] = true
		fav, ok := favByID[id]
		if !ok || validURL(fav.URL) != nil {
			continue
		}
		if t, ok := buildFaviconTarget(id, fav.URL); ok {
			targets = append(targets, t)
		}
	}
	return map[string]any{"icons": s.resolveStoredFavicons(ctx, targets, p.FetchRemote)}, nil
}

func (s *Service) configFavicons(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		IDs         []string `json:"ids"`
		FetchRemote bool     `json:"fetchRemote"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if len(p.IDs) == 0 {
		return map[string]any{"icons": map[string]string{}}, nil
	}
	if len(p.IDs) > maxFaviconBatchIDs {
		p.IDs = p.IDs[:maxFaviconBatchIDs]
	}

	cfgs, _, _, _, err := s.cachedStoreRecords(ctx)
	if err != nil {
		return nil, err
	}
	cfgByID := make(map[string]Config, len(cfgs))
	for _, c := range cfgs {
		cfgByID[c.ID] = c
	}
	targets := make([]faviconTarget, 0, len(p.IDs))
	seenID := make(map[string]bool, len(p.IDs))
	for _, id := range p.IDs {
		id = strings.TrimSpace(id)
		if id == "" || seenID[id] {
			continue
		}
		seenID[id] = true
		cfg, ok := cfgByID[id]
		if !ok || validURL(cfg.Address) != nil {
			continue
		}
		if t, ok := buildFaviconTarget(id, cfg.Address); ok {
			targets = append(targets, t)
		}
	}
	return map[string]any{"icons": s.resolveStoredFavicons(ctx, targets, p.FetchRemote)}, nil
}

func (s *Service) quickFavicons(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		Keys        []string `json:"keys"`
		FetchRemote bool     `json:"fetchRemote"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if len(p.Keys) == 0 {
		return map[string]any{"icons": map[string]string{}}, nil
	}
	if len(p.Keys) > maxFaviconBatchIDs {
		p.Keys = p.Keys[:maxFaviconBatchIDs]
	}

	cfgs, favs, _, _, err := s.cachedStoreRecords(ctx)
	if err != nil {
		return nil, err
	}
	cfgByID := make(map[string]Config, len(cfgs))
	for _, c := range cfgs {
		cfgByID[c.ID] = c
	}
	favByID := make(map[string]Favorite, len(favs))
	for _, f := range favs {
		favByID[f.ID] = f
	}
	targets := make([]faviconTarget, 0, len(p.Keys))
	seen := make(map[string]bool, len(p.Keys))
	for _, key := range p.Keys {
		key = strings.TrimSpace(key)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		switch {
		case strings.HasPrefix(key, "favorite:"):
			id := strings.TrimPrefix(key, "favorite:")
			if fav, ok := favByID[id]; ok {
				if t, ok := buildFaviconTarget(key, fav.URL); ok {
					targets = append(targets, t)
				}
			}
		case strings.HasPrefix(key, "config:"):
			id := strings.TrimPrefix(key, "config:")
			if cfg, ok := cfgByID[id]; ok {
				if t, ok := buildFaviconTarget(key, cfg.Address); ok {
					targets = append(targets, t)
				}
			}
		}
	}
	return map[string]any{"icons": s.resolveStoredFavicons(ctx, targets, p.FetchRemote)}, nil
}

func buildFaviconTarget(key, rawURL string) (faviconTarget, bool) {
	rawURL = strings.TrimSpace(rawURL)
	if validURL(rawURL) != nil {
		return faviconTarget{}, false
	}
	urlKey := canonicalURL(rawURL)
	originKey := favoriteOriginKey(rawURL)
	if urlKey == "" || originKey == "" {
		return faviconTarget{}, false
	}
	return faviconTarget{
		key:       key,
		rawURL:    rawURL,
		urlKey:    urlKey,
		originKey: originKey,
	}, true
}

func (s *Service) readFaviconMem(epoch uint64, urlKey, originKey string) string {
	s.faviconMu.Lock()
	defer s.faviconMu.Unlock()
	if s.faviconMemEpoch != epoch || len(s.faviconMem) == 0 {
		return ""
	}
	if v := s.faviconMem[urlKey]; v != "" {
		return v
	}
	return s.faviconMem[originKey]
}

func (s *Service) writeFaviconMem(epoch uint64, cacheKey, dataURL string) {
	if cacheKey == "" || dataURL == "" {
		return
	}
	s.faviconMu.Lock()
	defer s.faviconMu.Unlock()
	if s.faviconMemEpoch != epoch || s.faviconMem == nil {
		s.faviconMem = make(map[string]string, 128)
		s.faviconMemEpoch = epoch
	}
	if len(s.faviconMem) >= 512 {
		clear(s.faviconMem)
	}
	s.faviconMem[cacheKey] = dataURL
}

func (s *Service) resolveStoredFavicons(ctx context.Context, targets []faviconTarget, fetchRemote bool) map[string]string {
	icons := make(map[string]string, len(targets))
	if len(targets) == 0 {
		return icons
	}
	epoch := s.faviconEpoch.Load()

	// Tier 0: in-memory DataURL cache (0 disk reads, 0 Base64 encodes).
	cacheDir := s.faviconCacheDir()
	var afterDisk []faviconTarget
	for _, t := range targets {
		if dataURL := s.readFaviconMem(epoch, t.urlKey, t.originKey); dataURL != "" {
			icons[t.key] = dataURL
			continue
		}
		if dataURL := readFaviconDiskCache(cacheDir, t.urlKey, t.originKey); dataURL != "" {
			icons[t.key] = dataURL
			s.writeFaviconMem(epoch, t.originKey, dataURL)
			continue
		}
		afterDisk = append(afterDisk, t)
	}
	if len(afterDisk) == 0 {
		return icons
	}

	// Tier 2: 本地 Chrome / Edge / Brave 的 Favicons SQLite 缓存（含 WAL，毫秒级且支持内网/VPN 站点）
	byURL, byOrigin := s.loadBrowserFaviconIndex(browserDataBaseDir())
	var afterBrowser []faviconTarget
	type diskWriteItem struct {
		cacheKey string
		blob     []byte
	}
	var diskWrites []diskWriteItem
	for _, t := range afterDisk {
		var blob []byte
		cacheKey := t.originKey
		if b, ok := byURL[t.urlKey]; ok && len(b) > 0 {
			blob = b
			cacheKey = t.urlKey
		} else if b, ok := byOrigin[t.originKey]; ok && len(b) > 0 {
			blob = b
		}
		if len(blob) > 0 {
			if dataURL := encodeSafeFaviconDataURL(blob); dataURL != "" {
				icons[t.key] = dataURL
				s.writeFaviconMem(epoch, cacheKey, dataURL)
				if s.faviconEpoch.Load() == epoch {
					cp := make([]byte, len(blob))
					copy(cp, blob)
					diskWrites = append(diskWrites, diskWriteItem{cacheKey: cacheKey, blob: cp})
				}
				continue
			}
		}
		afterBrowser = append(afterBrowser, t)
	}

	if len(diskWrites) > 0 {
		go func() {
			wrote := false
			for _, w := range diskWrites {
				if s.faviconEpoch.Load() != epoch {
					return
				}
				if writeFaviconDiskCache(cacheDir, w.cacheKey, w.blob) {
					wrote = true
				}
			}
			if wrote && s.faviconEpoch.Load() == epoch {
				pruneFaviconDiskCache(cacheDir)
			}
		}()
	}

	if !fetchRemote || len(afterBrowser) == 0 {
		return icons
	}

	// Tier 3: 对仍未命中的站点按 origin 去重后并发直连抓取，整批受 8 秒预算约束
	type originGroup struct {
		sampleURL string
		keys      []string
	}
	groups := make(map[string]*originGroup)
	order := make([]string, 0, len(afterBrowser))
	now := time.Now()
	s.faviconMu.Lock()
	for k, ts := range s.faviconMiss {
		if now.Sub(ts) >= faviconMissTTL {
			delete(s.faviconMiss, k)
		}
	}
	for _, t := range afterBrowser {
		if ts, missed := s.faviconMiss[t.originKey]; missed && now.Sub(ts) < faviconMissTTL {
			continue
		}
		if g, ok := groups[t.originKey]; ok {
			g.keys = append(g.keys, t.key)
		} else {
			groups[t.originKey] = &originGroup{sampleURL: t.rawURL, keys: []string{t.key}}
			order = append(order, t.originKey)
		}
	}
	s.faviconMu.Unlock()

	if len(order) == 0 {
		return icons
	}

	batchCtx, cancel := context.WithTimeout(ctx, faviconBatchTimeout)
	defer cancel()

	type fetchRes struct {
		originKey string
		blob      []byte
		dataURL   string
		timedOut  bool
	}
	jobs := make(chan string, len(order))
	results := make(chan fetchRes, len(order))
	workers := faviconFetchWorkers
	if len(order) < workers {
		workers = len(order)
	}
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for originKey := range jobs {
				if batchCtx.Err() != nil {
					return
				}
				g := groups[originKey]
				blob := fetchRemoteFavicon(batchCtx, sharedFaviconHTTPClient, g.sampleURL, originKey)
				dataURL := encodeSafeFaviconDataURL(blob)
				results <- fetchRes{
					originKey: originKey,
					blob:      blob,
					dataURL:   dataURL,
					timedOut:  batchCtx.Err() != nil,
				}
			}
		}()
	}
	for _, originKey := range order {
		jobs <- originKey
	}
	close(jobs)
	wg.Wait()
	close(results)

	type diskWrite struct {
		originKey string
		blob      []byte
	}
	var pendingWrites []diskWrite

	s.faviconMu.Lock()
	epochValid := s.faviconEpoch.Load() == epoch
	if epochValid && s.faviconMiss == nil {
		s.faviconMiss = make(map[string]time.Time)
	}
	for res := range results {
		if res.dataURL != "" {
			if epochValid {
				delete(s.faviconMiss, res.originKey)
				if s.faviconMemEpoch != epoch || s.faviconMem == nil {
					s.faviconMem = make(map[string]string, 128)
					s.faviconMemEpoch = epoch
				}
				if len(s.faviconMem) >= 512 {
					clear(s.faviconMem)
				}
				s.faviconMem[res.originKey] = res.dataURL
				pendingWrites = append(pendingWrites, diskWrite{originKey: res.originKey, blob: res.blob})
			}
			for _, key := range groups[res.originKey].keys {
				icons[key] = res.dataURL
			}
		} else if epochValid && !res.timedOut && ctx.Err() == nil {
			if len(s.faviconMiss) >= 512 {
				cutoff := time.Now()
				for k, ts := range s.faviconMiss {
					if cutoff.Sub(ts) >= faviconMissTTL {
						delete(s.faviconMiss, k)
					}
				}
				if len(s.faviconMiss) >= 512 {
					clear(s.faviconMiss)
				}
			}
			s.faviconMiss[res.originKey] = time.Now()
		}
	}
	s.faviconMu.Unlock()

	if len(pendingWrites) > 0 {
		go func() {
			wrote := false
			for _, w := range pendingWrites {
				if s.faviconEpoch.Load() != epoch {
					return
				}
				if writeFaviconDiskCache(cacheDir, w.originKey, w.blob) {
					wrote = true
				}
			}
			if wrote && s.faviconEpoch.Load() == epoch {
				pruneFaviconDiskCache(cacheDir)
			}
		}()
	}
	return icons
}

func (s *Service) clearFaviconCache() {
	s.faviconEpoch.Add(1)
	s.faviconMu.Lock()
	clear(s.faviconMiss)
	clear(s.faviconMem)
	s.browserFaviconAt = time.Time{}
	s.browserFaviconByURL = nil
	s.browserFaviconByOrigin = nil
	s.faviconMu.Unlock()

	if dir := s.faviconCacheDir(); dir != "" {
		_ = os.RemoveAll(dir)
	}
}

func (s *Service) faviconCacheDir() string {
	dir := s.store.Dir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, faviconCacheDirName)
}

func favoriteOriginKey(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

func faviconDiskKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:16]) + ".ico"
}

func readFaviconDiskCache(cacheDir, urlKey, originKey string) string {
	if cacheDir == "" {
		return ""
	}
	for _, k := range []string{urlKey, originKey} {
		if k == "" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(cacheDir, faviconDiskKey(k)))
		if err != nil || len(data) == 0 || len(data) > maxFaviconBytes {
			continue
		}
		if dataURL := encodeSafeFaviconDataURL(data); dataURL != "" {
			return dataURL
		}
	}
	return ""
}

func writeFaviconDiskCache(cacheDir, key string, data []byte) bool {
	if cacheDir == "" || key == "" || len(data) == 0 || len(data) > maxFaviconBytes {
		return false
	}
	if err := os.MkdirAll(cacheDir, 0700); err != nil {
		return false
	}
	tmp, err := os.CreateTemp(cacheDir, ".fav-*.tmp")
	if err != nil {
		return false
	}
	tmpPath := tmp.Name()
	_, wErr := tmp.Write(data)
	cErr := tmp.Close()
	if wErr != nil || cErr != nil {
		_ = os.Remove(tmpPath)
		return false
	}
	dst := filepath.Join(cacheDir, faviconDiskKey(key))
	if err := os.Rename(tmpPath, dst); err != nil {
		_ = os.Remove(tmpPath)
		return false
	}
	return true
}

func pruneFaviconDiskCache(cacheDir string) {
	if cacheDir == "" {
		return
	}
	entries, err := os.ReadDir(cacheDir)
	if err != nil || len(entries) <= maxFaviconDiskFiles {
		return
	}
	type item struct {
		name string
		mod  time.Time
	}
	files := make([]item, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".ico") {
			continue
		}
		if info, err := e.Info(); err == nil {
			files = append(files, item{name: e.Name(), mod: info.ModTime()})
		}
	}
	if len(files) <= maxFaviconDiskFiles {
		return
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	toRemove := len(files) - pruneFaviconTarget
	for i := 0; i < toRemove; i++ {
		_ = os.Remove(filepath.Join(cacheDir, files[i].name))
	}
}

func detectSafeFaviconMIME(data []byte) string {
	if len(data) < 4 || len(data) > maxFaviconBytes {
		return ""
	}
	switch {
	case bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}):
		return "image/png"
	case bytes.HasPrefix(data, []byte{0x00, 0x00, 0x01, 0x00}), bytes.HasPrefix(data, []byte{0x00, 0x00, 0x02, 0x00}):
		return "image/x-icon"
	case bytes.HasPrefix(data, []byte{0xFF, 0xD8, 0xFF}):
		return "image/jpeg"
	case bytes.HasPrefix(data, []byte("GIF87a")), bytes.HasPrefix(data, []byte("GIF89a")):
		return "image/gif"
	case len(data) >= 12 && bytes.HasPrefix(data, []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		return "image/webp"
	default:
		return ""
	}
}

func encodeSafeFaviconDataURL(data []byte) string {
	mime := detectSafeFaviconMIME(data)
	if mime == "" {
		return ""
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}

func (s *Service) loadBrowserFaviconIndex(localAppData string) (map[string][]byte, map[string][]byte) {
	epoch := s.faviconEpoch.Load()
	s.faviconMu.Lock()
	if !s.browserFaviconAt.IsZero() && time.Since(s.browserFaviconAt) < browserFaviconIndexTTL {
		byURL, byOrigin := s.browserFaviconByURL, s.browserFaviconByOrigin
		s.faviconMu.Unlock()
		return byURL, byOrigin
	}
	s.faviconMu.Unlock()

	s.browserFaviconBuildMu.Lock()
	defer s.browserFaviconBuildMu.Unlock()

	// Double-check after acquiring build lock to avoid thundering herd.
	s.faviconMu.Lock()
	if !s.browserFaviconAt.IsZero() && time.Since(s.browserFaviconAt) < browserFaviconIndexTTL {
		byURL, byOrigin := s.browserFaviconByURL, s.browserFaviconByOrigin
		s.faviconMu.Unlock()
		return byURL, byOrigin
	}
	s.faviconMu.Unlock()

	byURLBest := make(map[string]browserFaviconEntry)
	byOriginBest := make(map[string]browserFaviconEntry)
	for _, b := range chromiumBrowserRoots(localAppData) {
		for _, profPath := range browserProfileDirs(b) {
			dbPath := filepath.Join(profPath, "Favicons")
			readChromiumFaviconsDB(dbPath, byURLBest, byOriginBest)
		}
	}

	byURL := make(map[string][]byte, len(byURLBest))
	for k, v := range byURLBest {
		byURL[k] = v.data
	}
	byOrigin := make(map[string][]byte, len(byOriginBest))
	for k, v := range byOriginBest {
		byOrigin[k] = v.data
	}

	loadedAt := time.Now()
	s.faviconMu.Lock()
	if s.faviconEpoch.Load() == epoch {
		s.browserFaviconAt = loadedAt
		s.browserFaviconByURL = byURL
		s.browserFaviconByOrigin = byOrigin
		// Automatically release multi-MB Chromium favicon snapshots after TTL
		// so they never stay pinned in the tray process heap indefinitely.
		time.AfterFunc(browserFaviconIndexTTL, func() {
			s.faviconMu.Lock()
			if s.browserFaviconAt.Equal(loadedAt) {
				s.browserFaviconAt = time.Time{}
				s.browserFaviconByURL = nil
				s.browserFaviconByOrigin = nil
			}
			s.faviconMu.Unlock()
		})
	}
	s.faviconMu.Unlock()

	return byURL, byOrigin
}

func sqliteFileURI(path, query string) string {
	escaped := strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23").Replace(filepath.ToSlash(path))
	if query != "" {
		return "file:" + escaped + "?" + query
	}
	return "file:" + escaped
}

func copyBoundedFile(src, dst string, limit int64) bool {
	info, err := os.Stat(src)
	if err != nil || info.IsDir() || info.Size() <= 0 || info.Size() > limit {
		return false
	}
	in, err := os.Open(src)
	if err != nil {
		return false
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return false
	}
	n, copyErr := io.Copy(out, io.LimitReader(in, limit+1))
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil || n == 0 || n > limit {
		_ = os.Remove(dst)
		return false
	}
	return true
}

func readChromiumFaviconsDB(dbPath string, byURL, byOrigin map[string]browserFaviconEntry) {
	tmpDir, err := os.MkdirTemp("", "envdock-fav-*")
	if err != nil {
		return
	}
	defer os.RemoveAll(tmpDir)

	tmpDB := filepath.Join(tmpDir, "Favicons")
	if !copyBoundedFile(dbPath, tmpDB, maxBrowserFaviconDB) {
		return
	}
	// 连同 WAL 一起复制到临时目录（不复制正在被浏览器改写的 -shm，让 SQLite 从 -wal 安全重建索引）。
	hasWAL := copyBoundedFile(dbPath+"-wal", tmpDB+"-wal", maxBrowserFaviconDB)

	dsn := sqliteFileURI(tmpDB, "mode=ro&immutable=1")
	if hasWAL {
		dsn = sqliteFileURI(tmpDB, "")
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return
	}
	defer db.Close()

	rows, err := db.Query(`
		SELECT m.page_url, b.icon_id, b.image_data, COALESCE(b.width, 0)
		FROM icon_mapping m
		JOIN favicon_bitmaps b ON m.icon_id = b.icon_id
		WHERE length(b.image_data) > 0 AND length(b.image_data) <= ?
	`, maxFaviconBytes)
	if err != nil {
		return
	}
	defer rows.Close()

	preferWidth := func(next, cur int) bool {
		// 优先 32~128px 的清晰图标；过小或过大时选更贴近 64px 的尺寸。
		score := func(w int) int {
			if w <= 0 {
				return 1
			}
			if w >= 32 && w <= 128 {
				return 1000 + w
			}
			if w > 128 {
				return 900 - (w - 128)
			}
			return w
		}
		return score(next) > score(cur)
	}

	type iconBlobKey struct {
		iconID int64
		width  int
	}
	sharedBlobs := make(map[iconBlobKey][]byte)

	for rows.Next() {
		var (
			pageURL string
			iconID  int64
			blob    []byte
			width   int
		)
		if err := rows.Scan(&pageURL, &iconID, &blob, &width); err != nil {
			continue
		}
		uKey := canonicalURL(pageURL)
		oKey := favoriteOriginKey(pageURL)
		wantURL := uKey != ""
		if wantURL {
			if cur, ok := byURL[uKey]; ok && !preferWidth(width, cur.width) {
				wantURL = false
			}
		}
		wantOrigin := oKey != ""
		if wantOrigin {
			if cur, ok := byOrigin[oKey]; ok && !preferWidth(width, cur.width) {
				wantOrigin = false
			}
		}
		if !wantURL && !wantOrigin {
			continue
		}
		bk := iconBlobKey{iconID: iconID, width: width}
		copied, cached := sharedBlobs[bk]
		if !cached {
			if detectSafeFaviconMIME(blob) == "" {
				continue
			}
			copied = append([]byte(nil), blob...)
			sharedBlobs[bk] = copied
		}
		if wantURL {
			byURL[uKey] = browserFaviconEntry{data: copied, width: width}
		}
		if wantOrigin {
			byOrigin[oKey] = browserFaviconEntry{data: copied, width: width}
		}
	}
}

func fetchRemoteFavicon(ctx context.Context, client *http.Client, pageURL, originKey string) []byte {
	// 1. 先尝试根路径 /favicon.ico（最快，一次请求）；若是网络/DNS/超时错误则直接短路，不重复等页面 HTML 超时。
	blob, networkErr := fetchImageBytes(ctx, client, originKey+"/favicon.ico")
	if len(blob) > 0 || networkErr {
		return blob
	}
	// 2. 站点可达但 /favicon.ico 404 或非图，拉取页面前 64 KB HTML 解析 <link rel="icon">
	iconURLs := discoverIconURLsFromHTML(ctx, client, pageURL)
	for _, iconURL := range iconURLs {
		if b, netErr := fetchImageBytes(ctx, client, iconURL); len(b) > 0 {
			return b
		} else if netErr {
			break
		}
	}
	return nil
}

func fetchImageBytes(ctx context.Context, client *http.Client, targetURL string) ([]byte, bool) {
	if validURL(targetURL) != nil {
		return nil, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) EnvDock/0.2")
	req.Header.Set("Accept", "image/png,image/webp,image/x-icon,image/jpeg,image/gif,*/*;q=0.5")
	resp, err := client.Do(req)
	if err != nil {
		return nil, true
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxFaviconBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxFaviconBytes {
		return nil, false
	}
	if detectSafeFaviconMIME(data) == "" {
		return nil, false
	}
	return data, false
}

func discoverIconURLsFromHTML(ctx context.Context, client *http.Client, pageURL string) []string {
	if validURL(pageURL) != nil {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) EnvDock/0.2")
	req.Header.Set("Accept", "text/html,application/xhtml+xml;q=0.9,*/*;q=0.1")
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if ct != "" && !strings.Contains(ct, "html") && !strings.Contains(ct, "xml") {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFaviconHTMLBytes))
	if err != nil || len(body) == 0 {
		return nil
	}
	baseURL := resp.Request.URL
	if baseURL == nil {
		baseURL, _ = url.Parse(pageURL)
	}
	return extractIconLinksFromHTML(body, baseURL)
}

func extractIconLinksFromHTML(htmlBytes []byte, baseURL *url.URL) []string {
	if baseURL == nil {
		return nil
	}
	tokenizer := html.NewTokenizer(bytes.NewReader(htmlBytes))
	var high, normal []string
	seen := make(map[string]bool)

	for {
		tt := tokenizer.Next()
		if tt == html.ErrorToken {
			break
		}
		if tt == html.EndTagToken {
			name, _ := tokenizer.TagName()
			if strings.EqualFold(string(name), "head") {
				break
			}
			continue
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			continue
		}
		name, hasAttr := tokenizer.TagName()
		if strings.EqualFold(string(name), "body") {
			break
		}
		if !strings.EqualFold(string(name), "link") || !hasAttr {
			continue
		}
		var rel, href, typ string
		for {
			k, v, more := tokenizer.TagAttr()
			switch strings.ToLower(string(k)) {
			case "rel":
				rel = strings.ToLower(strings.TrimSpace(string(v)))
			case "href":
				href = strings.TrimSpace(string(v))
			case "type":
				typ = strings.ToLower(strings.TrimSpace(string(v)))
			}
			if !more {
				break
			}
		}
		if href == "" || rel == "" || strings.Contains(typ, "svg") || strings.HasSuffix(strings.ToLower(href), ".svg") {
			continue
		}
		isTouch := strings.Contains(rel, "apple-touch-icon")
		isIcon := isTouch || rel == "icon" || rel == "shortcut icon" || strings.Contains(" "+rel+" ", " icon ")
		if !isIcon {
			continue
		}
		ref, err := url.Parse(href)
		if err != nil {
			continue
		}
		resolvedURL := baseURL.ResolveReference(ref)
		if !isLoopbackOrLinkLocalHost(baseURL.Hostname()) && isLoopbackOrLinkLocalHost(resolvedURL.Hostname()) {
			continue
		}
		resolved := resolvedURL.String()
		if validURL(resolved) != nil || seen[resolved] {
			continue
		}
		seen[resolved] = true
		if isTouch {
			high = append(high, resolved)
		} else {
			normal = append(normal, resolved)
		}
	}
	out := append(high, normal...)
	if len(out) > 4 {
		out = out[:4]
	}
	return out
}
