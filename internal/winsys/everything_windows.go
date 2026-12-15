package winsys

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"
)

// EverythingStatus reports whether a running or installed Everything instance was detected.
type EverythingStatus struct {
	Available       bool     `json:"available"`
	Installed       bool     `json:"installed"`
	Indexing        bool     `json:"indexing,omitempty"`
	ExecutablePath  string   `json:"executablePath,omitempty"`
	Instance        string   `json:"instance,omitempty"`
	Label           string   `json:"label"`
	UnindexedDrives []string `json:"unindexedDrives,omitempty"`
}

// FileSearchItem represents a single file or folder returned by Everything.
type FileSearchItem struct {
	Name       string `json:"name"`
	Dir        string `json:"dir"`
	Path       string `json:"path"`
	IsDir      bool   `json:"isDir"`
	Size       int64  `json:"size"`                 // -1 when unavailable (e.g. folders)
	ModifiedAt int64  `json:"modifiedAt,omitempty"` // Unix seconds
}

// FileSearchResult holds the paginated results of an Everything IPC query.
type FileSearchResult struct {
	Available bool             `json:"available"`
	Indexing  bool             `json:"indexing,omitempty"`
	Instance  string           `json:"instance,omitempty"`
	Total     int              `json:"total"`
	Items     []FileSearchItem `json:"items"`
}

var (
	procFindWindowW                = user32DLL.NewProc("FindWindowW")
	procRegisterClassExW           = user32DLL.NewProc("RegisterClassExW")
	procCreateWindowExW            = user32DLL.NewProc("CreateWindowExW")
	procDestroyWindow              = user32DLL.NewProc("DestroyWindow")
	procDefWindowProcW             = user32DLL.NewProc("DefWindowProcW")
	procSendMessageTimeoutW        = user32DLL.NewProc("SendMessageTimeoutW")
	procPeekMessageW               = user32DLL.NewProc("PeekMessageW")
	procTranslateMessage           = user32DLL.NewProc("TranslateMessage")
	procDispatchMessageW           = user32DLL.NewProc("DispatchMessageW")
	procMsgWaitForMultipleObjects  = user32DLL.NewProc("MsgWaitForMultipleObjects")
	procChangeWindowMessageFilterE = user32DLL.NewProc("ChangeWindowMessageFilterEx")
	kernel32DLL                    = windows.NewLazySystemDLL("kernel32.dll")
	procGetModuleHandleW           = kernel32DLL.NewProc("GetModuleHandleW")
	procRtlMoveMemory              = kernel32DLL.NewProc("RtlMoveMemory")
)

const (
	wmUser                         = 0x0400
	wmCopyData                     = 0x004A
	msgfltAllow                    = 1
	smtoAbortIfHung                = 0x0002
	pmRemove                       = 0x0001
	qsAllInput                     = 0x04FF
	everythingIPCIsDBLoaded        = 401
	everythingIPCIsDBBusy          = 402
	everythingIPCCopyDataQuery2W   = 18
	everythingIPCRequestName       = 0x00000001
	everythingIPCRequestPath       = 0x00000002
	everythingIPCRequestFullPath   = 0x00000004
	everythingIPCRequestExtension  = 0x00000008
	everythingIPCRequestSize       = 0x00000010
	everythingIPCRequestDateCreate = 0x00000020
	everythingIPCRequestDateMod    = 0x00000040
	everythingIPCSortNameAsc       = 1
	everythingIPCSortDateModDesc   = 14
	everythingIPCFlagFolder        = 0x00000001
	everythingIPCFlagDrive         = 0x00000002
	everythingMaxReplyBytes        = 16 << 20 // 16 MB safety cap (supports bulk Hanzi index fetch)
	everythingMaxReplyItems        = 10000
)

type copyDataStruct struct {
	dwData uintptr
	cbData uint32
	lpData uintptr
}

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type winMsg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	ptX     int32
	ptY     int32
}

// DetectEverything probes for a running Everything 1.4 or 1.5a IPC window
// (and local installation when not running) without displaying any Everything UI.
func DetectEverything(customInstance string) EverythingStatus {
	hwnd, inst := findEverythingWindow(customInstance)
	if hwnd == 0 {
		exePath := FindInstalledEverything()
		if exePath != "" {
			return EverythingStatus{
				Available:      false,
				Installed:      true,
				ExecutablePath: exePath,
				Instance:       strings.TrimSpace(customInstance),
				Label:          "已安装 Everything（未运行）",
			}
		}
		if trimmed := strings.TrimSpace(customInstance); trimmed != "" {
			return EverythingStatus{
				Available: false,
				Installed: false,
				Instance:  trimmed,
				Label:     fmt.Sprintf("未检测到 Everything 实例（%s）运行", trimmed),
			}
		}
		return EverythingStatus{
			Available: false,
			Installed: false,
			Label:     "未安装 Everything",
		}
	}
	label := "已连接 Everything"
	if inst != "" {
		label = fmt.Sprintf("已连接 Everything (%s)", inst)
	}
	dbLoaded, dbBusy := queryEverythingDBState(hwnd)
	indexing := !dbLoaded || dbBusy
	if indexing {
		label += "（正在建索引）"
	}
	return EverythingStatus{
		Available:       true,
		Installed:       true,
		Indexing:        indexing,
		Instance:        inst,
		Label:           label,
		UnindexedDrives: ListUnindexedDriveLabels(inst),
	}
}

type evDBStateCacheEntry struct {
	hwnd   uintptr
	loaded bool
	busy   bool
	at     time.Time
}

var (
	evDBStateMu    sync.Mutex
	evDBStateCache evDBStateCacheEntry
)

const evDBStateCacheTTL = 450 * time.Millisecond

// queryEverythingDBState probes Everything's IPC flags (IS_DB_LOADED=401 and
// IS_DB_BUSY=402) with a short TTL cache to avoid redundant cross-process
// SendMessageTimeoutW round-trips on every keystroke.
func queryEverythingDBState(hwnd uintptr) (loaded bool, busy bool) {
	if hwnd == 0 {
		return false, false
	}
	now := time.Now()
	evDBStateMu.Lock()
	if evDBStateCache.hwnd == hwnd && now.Sub(evDBStateCache.at) < evDBStateCacheTTL {
		l, b := evDBStateCache.loaded, evDBStateCache.busy
		evDBStateMu.Unlock()
		return l, b
	}
	evDBStateMu.Unlock()
	return queryEverythingDBStateFresh(hwnd)
}

func queryEverythingDBStateFresh(hwnd uintptr) (loaded bool, busy bool) {
	if hwnd == 0 {
		return false, false
	}
	loaded = true
	var dbLoaded uintptr
	ok1, _, _ := procSendMessageTimeoutW.Call(hwnd, wmUser, everythingIPCIsDBLoaded, 0, smtoAbortIfHung, 150, uintptr(unsafe.Pointer(&dbLoaded)))
	if ok1 != 0 && dbLoaded == 0 {
		loaded = false
	}
	var dbBusy uintptr
	ok2, _, _ := procSendMessageTimeoutW.Call(hwnd, wmUser, everythingIPCIsDBBusy, 0, smtoAbortIfHung, 150, uintptr(unsafe.Pointer(&dbBusy)))
	if ok2 != 0 && dbBusy != 0 {
		busy = true
	}
	evDBStateMu.Lock()
	evDBStateCache = evDBStateCacheEntry{hwnd: hwnd, loaded: loaded, busy: busy, at: time.Now()}
	evDBStateMu.Unlock()
	return loaded, busy
}

func everythingWindowClassName(instance string) string {
	instance = strings.TrimSpace(instance)
	if instance == "" {
		return "EVERYTHING_TASKBAR_NOTIFICATION"
	}
	return "EVERYTHING_TASKBAR_NOTIFICATION_(" + instance + ")"
}

func findEverythingWindow(customInstance string) (uintptr, string) {
	customInstance = strings.TrimSpace(customInstance)
	candidates := []string{"", "1.5a"}
	if customInstance != "" {
		candidates = []string{customInstance}
	}
	for _, inst := range candidates {
		className, err := windows.UTF16PtrFromString(everythingWindowClassName(inst))
		if err != nil {
			continue
		}
		hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(className)), 0)
		if hwnd != 0 {
			return hwnd, inst
		}
	}
	return 0, ""
}

// everythingSlowDateSort switches to fast name-ascending sort automatically if
// the user disabled "Fast date modified sort" in Everything settings.
var everythingSlowDateSort atomic.Bool

// QueryEverything performs a headless IPC file search against a running
// Everything instance without displaying any Everything window.
func QueryEverything(ctx context.Context, query string, offset, maxResults int, customInstance string) (FileSearchResult, error) {
	return QueryEverythingWithRules(ctx, query, offset, maxResults, customInstance, FileSearchRules{})
}

// QueryEverythingWithRules performs a headless Everything search with:
//   - fast literal-first IPC execution (avoiding slow full-disk PCRE scans),
//   - O(log N) exact/prefix anchor recall so older files are never lost past DateMod top windows,
//   - sub-millisecond in-memory Hanzi Pinyin matching backed by a background-warmed index,
//   - prefix-narrowing cache for near-zero-latency incremental typing,
//   - noise-exclusion fallback when an explicit filename exists only under excluded noise paths,
//   - English subsequence fuzzy fallback and priority/usage re-ranking.
func QueryEverythingWithRules(ctx context.Context, query string, offset, maxResults int, customInstance string, rules FileSearchRules) (FileSearchResult, error) {
	query = strings.TrimSpace(query)
	scope := normalizeRuleDir(rules.ScopeDir)
	if query == "" && scope == "" {
		st := DetectEverything(customInstance)
		return FileSearchResult{Available: st.Available, Instance: st.Instance, Items: []FileSearchItem{}}, nil
	}
	if offset < 0 {
		offset = 0
	}
	if maxResults <= 0 {
		maxResults = 30
	}
	if maxResults > 100 {
		maxResults = 100
	}
	targetHwnd, inst := findEverythingWindow(customInstance)
	if targetHwnd == 0 {
		if scope != "" && offset == 0 && ctx.Err() == nil {
			fb := ScanLocalScopeFallback(ctx, scope, query, maxResults, rules)
			fb.Instance = strings.TrimSpace(customInstance)
			return fb, nil
		}
		return FileSearchResult{Available: false, Instance: strings.TrimSpace(customInstance), Items: []FileSearchItem{}}, nil
	}

	// If Everything is currently rebuilding or merging its index (e.g. first scan
	// of a newly added network/FUSE drive), avoid queueing a doomed IPC request
	// that would stall the worker and surface a scary timeout error.
	if dbLoaded, dbBusy := queryEverythingDBState(targetHwnd); !dbLoaded || dbBusy {
		if scope != "" && offset == 0 && ctx.Err() == nil {
			fb := ScanLocalScopeFallback(ctx, scope, query, maxResults, rules)
			fb.Instance = inst
			return fb, nil
		}
		return FileSearchResult{Available: true, Indexing: true, Instance: inst, Items: []FileSearchItem{}}, nil
	}

	// Keep the background in-memory Hanzi Pinyin index warm after serving this
	// interactive query so cold-start warmup never contends with an active keystroke.
	defer triggerHanziIndexWarmup(targetHwnd, inst)

	fetchMax := maxResults
	shouldRank := offset == 0 && (len(rules.PriorityDirs) > 0 || rules.ExcludeNoise || scope != "" || len(rules.Usage) > 0 || isPureASCIIQuery(query))
	if shouldRank && maxResults < 50 {
		fetchMax = min(max(maxResults*3, 64), 100)
	}
	sortType := uint32(everythingIPCSortDateModDesc)
	if everythingSlowDateSort.Load() {
		sortType = everythingIPCSortNameAsc
	}

	// Paginated follow-ups (offset > 0), empty-query scoped listings, or explicit
	// advanced Everything syntax go straight to Everything untouched.
	if offset > 0 || query == "" || isAdvancedEverythingQuery(query) {
		searchQuery := BuildEverythingFilteredQuery(query, rules)
		if searchQuery != query {
			shouldRank = offset == 0
		}
		res, ipcDur, err := queryEverythingWindow(ctx, targetHwnd, inst, searchQuery, uint32(offset), fetchMax, sortType)
		isRegexQuery := strings.Contains(searchQuery, "regex:")
		canceled := errors.Is(err, context.Canceled)
		if sortType == everythingIPCSortDateModDesc && !isRegexQuery && !canceled && err == nil && ipcDur > 300*time.Millisecond {
			everythingSlowDateSort.Store(true)
		} else if sortType == everythingIPCSortDateModDesc && isRegexQuery && err != nil && !canceled && ctx.Err() == nil {
			// Fall back to fast literal query if an advanced/paginated regex timed out.
			litQ := BuildEverythingLiteralQuery(query, rules)
			retryCtx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
			res, _, err = queryEverythingWindow(retryCtx, targetHwnd, inst, litQ, uint32(offset), fetchMax, everythingIPCSortNameAsc)
			cancel()
		}
		if err != nil && !canceled {
			if dbLoaded, dbBusy := queryEverythingDBStateFresh(targetHwnd); !dbLoaded || dbBusy || isRecentlyReloadedEverything() {
				if scope != "" && offset == 0 && ctx.Err() == nil {
					fb := ScanLocalScopeFallback(ctx, scope, query, maxResults, rules)
					fb.Instance = inst
					return fb, nil
				}
				return FileSearchResult{Available: true, Indexing: true, Instance: inst, Items: []FileSearchItem{}}, nil
			}
		}
		if err == nil && shouldRank && len(res.Items) > 0 {
			res.Items = RankFileSearchItems(res.Items, query, rules)
			if len(res.Items) > maxResults {
				res.Items = res.Items[:maxResults]
			}
		}
		if err == nil && offset == 0 && scope != "" && len(res.Items) == 0 && ctx.Err() == nil {
			if query == "" || isScopeUnindexedByEverything(ctx, targetHwnd, inst, scope) {
				fb := ScanLocalScopeFallback(ctx, scope, query, maxResults, rules)
				if len(fb.Items) > 0 {
					fb.Instance = inst
					return fb, nil
				}
			}
		}
		return res, err
	}

	// Step 1: Fast literal-first query (zero PCRE regex overhead).
	// Check prefix-narrowing cache first for sub-millisecond incremental typing.
	rulesKey := buildRulesCacheKey(rules)
	var res FileSearchResult
	var err error
	usedNarrowCache := false
	if narrowed, ok := lookupPrefixNarrowCache(targetHwnd, inst, rulesKey, query, rules); ok {
		res = narrowed
		usedNarrowCache = true
	} else {
		litQuery := BuildEverythingLiteralQuery(query, rules)
		var ipcDur time.Duration
		res, ipcDur, err = queryEverythingWindow(ctx, targetHwnd, inst, litQuery, 0, fetchMax, sortType)
		canceled := errors.Is(err, context.Canceled)
		// Only demote DateModDesc when a completed query was actually slow, never
		// because Everything was temporarily busy indexing a newly added folder.
		if sortType == everythingIPCSortDateModDesc && !canceled && err == nil && ipcDur > 300*time.Millisecond {
			everythingSlowDateSort.Store(true)
			sortType = everythingIPCSortNameAsc
		}
		if err != nil && !canceled {
			if dbLoaded, dbBusy := queryEverythingDBStateFresh(targetHwnd); !dbLoaded || dbBusy || isRecentlyReloadedEverything() {
				if scope != "" && ctx.Err() == nil {
					fb := ScanLocalScopeFallback(ctx, scope, query, maxResults, rules)
					fb.Instance = inst
					return fb, nil
				}
				return FileSearchResult{Available: true, Indexing: true, Instance: inst, Items: []FileSearchItem{}}, nil
			}
			if sortType == everythingIPCSortDateModDesc && ctx.Err() == nil {
				retryCtx, cancel := context.WithTimeout(ctx, 1000*time.Millisecond)
				res, _, err = queryEverythingWindow(retryCtx, targetHwnd, inst, litQuery, 0, fetchMax, everythingIPCSortNameAsc)
				cancel()
			}
		}
		if err == nil && res.Total <= len(res.Items) && len(res.Items) <= 100 && !strings.ContainsAny(query, ":!") {
			storePrefixNarrowCache(targetHwnd, inst, rulesKey, query, res)
		}
	}
	if err != nil {
		return res, err
	}

	seen := make(map[string]bool, len(res.Items)+32)
	for _, it := range res.Items {
		seen[strings.ToLower(it.Path)] = true
	}
	mergeItems := func(extra []FileSearchItem) int {
		added := 0
		for _, it := range extra {
			key := strings.ToLower(it.Path)
			if seen[key] {
				continue
			}
			seen[key] = true
			res.Items = append(res.Items, it)
			added++
		}
		return added
	}

	// Step 2: O(log N) exact/prefix anchor recall whenever Everything truncated
	// the literal window (res.Total > len(res.Items)), so older exact/prefix
	// files like geek.exe or Code.exe are never pushed out by newer matches.
	qLow := strings.ToLower(query)
	if !usedNarrowCache && res.Total > len(res.Items) && ctx.Err() == nil {
		exactHits := 0
		for _, it := range res.Items {
			nameLow := strings.ToLower(it.Name)
			stemLow := strings.TrimSuffix(nameLow, strings.ToLower(filepath.Ext(nameLow)))
			if nameLow == qLow || stemLow == qLow {
				exactHits++
			}
		}
		if exactHits < 3 {
			if anchorQ, ok := BuildEverythingAnchorQuery(query, rules); ok {
				anchorCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
				anchorRes, _, anchorErr := queryEverythingWindow(anchorCtx, targetHwnd, inst, anchorQ, 0, 24, everythingIPCSortNameAsc)
				cancel()
				if anchorErr == nil && len(anchorRes.Items) > 0 {
					mergeItems(anchorRes.Items)
				}
			}
		}
	}

	// Step 3: Fast Hanzi Pinyin recall (<0.2ms in memory via warmed Hanzi index;
	// gracefully falls back to Everything regex only while warming or if >50k Hanzi files).
	compiledPinyin, hasPinyin := CompileHanziPinyinQuery(query)
	pinyinMatched := 0
	if hasPinyin && ctx.Err() == nil {
		if pyItems, pyTotal, usable := searchHanziIndex(targetHwnd, &compiledPinyin, query, rules, max(fetchMax, 60)); usable {
			shouldRank = true
			pinyinMatched = pyTotal
			added := mergeItems(pyItems)
			if pyTotal > 0 {
				res.Total += max(added, pyTotal-min(pyTotal, len(pyItems)))
			}
		} else {
			// Cold start fallback: run Everything Pinyin regex with bounded budget;
			// never discard already-fetched literal results if the regex times out.
			pyQuery := BuildEverythingFilteredQuery(query, rules)
			if pyQuery != "" && strings.Contains(pyQuery, "regex:") {
				shouldRank = true
				pyCtx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
				pyRes, _, pyErr := queryEverythingWindow(pyCtx, targetHwnd, inst, pyQuery, 0, fetchMax, sortType)
				cancel()
				if pyErr != nil && sortType == everythingIPCSortDateModDesc && ctx.Err() == nil {
					pyCtx2, cancel2 := context.WithTimeout(ctx, 500*time.Millisecond)
					pyRes, _, pyErr = queryEverythingWindow(pyCtx2, targetHwnd, inst, pyQuery, 0, fetchMax, everythingIPCSortNameAsc)
					cancel2()
				}
				if pyErr == nil && len(pyRes.Items) > 0 {
					added := mergeItems(pyRes.Items)
					pinyinMatched = pyRes.Total
					if pyRes.Total > res.Total {
						res.Total = pyRes.Total
					} else if added > 0 && len(res.Items) > res.Total {
						res.Total = len(res.Items)
					}
				}
			}
		}
	}

	// Step 4: Default-noise fallback when an explicit filename returned zero hits
	// (or a dotted filename like geek64.exe has no exact-name hit outside noise
	// directories, e.g. running out of AppData\Local\Temp).
	if rules.ExcludeNoise && scope == "" && len(query) >= 3 && ctx.Err() == nil {
		if len(res.Items) == 0 && (hasLikelyFileExtension(query) || !hasPinyin || pinyinMatched == 0) {
			noNoiseRules := rules
			noNoiseRules.ExcludeNoise = false
			noNoiseQ := BuildEverythingLiteralQuery(query, noNoiseRules)
			if noNoiseQ != "" {
				nnCtx, cancel := context.WithTimeout(ctx, 350*time.Millisecond)
				nnRes, _, nnErr := queryEverythingWindow(nnCtx, targetHwnd, inst, noNoiseQ, 0, fetchMax, sortType)
				cancel()
				if nnErr == nil && len(nnRes.Items) > 0 {
					mergeItems(nnRes.Items)
					res.Total = nnRes.Total
				}
			}
		} else if hasLikelyFileExtension(query) && !strings.ContainsAny(query, " \t:!") {
			hasExactFilename := false
			for _, it := range res.Items {
				if strings.EqualFold(it.Name, query) {
					hasExactFilename = true
					break
				}
			}
			if !hasExactFilename {
				noNoiseRules := rules
				noNoiseRules.ExcludeNoise = false
				if wfnQ, ok := BuildEverythingAnchorQuery(query, noNoiseRules); ok {
					nnCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
					nnRes, _, nnErr := queryEverythingWindow(nnCtx, targetHwnd, inst, wfnQ, 0, 12, everythingIPCSortNameAsc)
					cancel()
					if nnErr == nil && len(nnRes.Items) > 0 {
						mergeItems(nnRes.Items)
					}
				}
			}
		}
	}

	// Step 5: Tier 2 English fuzzy subsequence supplement on page 0 whenever a
	// pure-ASCII query has no exact filename hit, no Pinyin hits, and fewer than
	// 12 strong literal matches (skipping unnecessary wildcard scans for exact
	// hits like geek.exe and Chinese Pinyin queries like zhoubao/zb).
	if ctx.Err() == nil && pinyinMatched == 0 {
		if q3, ok := BuildEverythingEnglishFuzzyQuery(query, rules, EnglishFuzzyAnchor3); ok {
			literalHits := 0
			hasExactName := false
			for _, it := range res.Items {
				nameLow := strings.ToLower(it.Name)
				if nameLow == qLow || strings.TrimSuffix(nameLow, strings.ToLower(filepath.Ext(nameLow))) == qLow {
					hasExactName = true
					break
				}
				if HasStrongLiteralFileMatch(it.Name, query) {
					literalHits++
				}
			}
			if !hasExactName && !(hasLikelyFileExtension(query) && literalHits > 0) && literalHits < 12 {
				mergeFuzzy := func(fq string, limit int, budget time.Duration) int {
					if ctx.Err() != nil {
						return 0
					}
					fuzzyCtx, cancel := context.WithTimeout(ctx, budget)
					fuzzyRes, _, fuzzyErr := queryEverythingWindow(fuzzyCtx, targetHwnd, inst, fq, 0, limit, sortType)
					cancel()
					if fuzzyErr != nil || len(fuzzyRes.Items) == 0 {
						return 0
					}
					added := 0
					for _, it := range fuzzyRes.Items {
						key := strings.ToLower(it.Path)
						if seen[key] {
							continue
						}
						if _, ok := ScoreEnglishFuzzy(it.Name, query); !ok {
							continue
						}
						seen[key] = true
						res.Items = append(res.Items, it)
						added++
					}
					return added
				}
				added := mergeFuzzy(q3, 150, 220*time.Millisecond)
				if added < 10 {
					if q1, ok1 := BuildEverythingEnglishFuzzyQuery(query, rules, EnglishFuzzyAnchor1); ok1 && q1 != q3 {
						added += mergeFuzzy(q1, 150, 220*time.Millisecond)
					}
				}
				if added < 10 {
					if q0, ok0 := BuildEverythingEnglishFuzzyQuery(query, rules, EnglishFuzzyUnanchored); ok0 {
						added += mergeFuzzy(q0, 150, 220*time.Millisecond)
					}
				}
				if added > 0 && len(res.Items) > res.Total {
					res.Total = len(res.Items)
				}
			}
		}
	}

	// Step 6: Recall matching frequently-clicked files on page 0 so older favorites
	// never fall off Everything's top window.
	if len(rules.Usage) > 0 {
		existing := make(map[string]bool, len(res.Items))
		for _, it := range res.Items {
			existing[strings.ToLower(filepath.Clean(it.Path))] = true
		}
		if recalled := CollectMatchingFrequentFiles(query, rules, existing, 12); len(recalled) > 0 {
			res.Items = append(res.Items, recalled...)
			if len(res.Items) > res.Total {
				res.Total = len(res.Items)
			}
		}
	}

	if scope != "" && len(res.Items) == 0 && ctx.Err() == nil {
		if isScopeUnindexedByEverything(ctx, targetHwnd, inst, scope) {
			fb := ScanLocalScopeFallback(ctx, scope, query, maxResults, rules)
			if len(fb.Items) > 0 {
				fb.Instance = inst
				return fb, nil
			}
		}
	}

	if shouldRank && len(res.Items) > 0 {
		res.Items = RankFileSearchItems(res.Items, query, rules)
		if len(res.Items) > maxResults {
			res.Items = res.Items[:maxResults]
		}
	}
	if len(res.Items) > res.Total {
		res.Total = len(res.Items)
	}
	return res, nil
}

var (
	everythingReplyMu       sync.Mutex
	everythingClassOnce     sync.Once
	everythingClassErr      error
	everythingClassNameUTF16 *uint16
	everythingReplySeq      atomic.Uint32

	everythingActiveMu    sync.Mutex
	everythingActiveReqID uint32
	everythingActiveReply []byte
	everythingActiveDone  bool
)

var everythingWndProcCB = syscall.NewCallback(func(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	if msg == wmCopyData && lParam != 0 {
		var cds copyDataStruct
		_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&cds)), lParam, unsafe.Sizeof(cds))
		everythingActiveMu.Lock()
		if everythingActiveReqID != 0 && uint32(cds.dwData) == everythingActiveReqID {
			if cds.cbData > 0 && cds.cbData <= everythingMaxReplyBytes && cds.lpData != 0 {
				buf := make([]byte, int(cds.cbData))
				_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), cds.lpData, uintptr(cds.cbData))
				everythingActiveReply = buf
			} else {
				everythingActiveReply = nil
			}
			everythingActiveDone = true
			everythingActiveMu.Unlock()
			return 1
		}
		everythingActiveMu.Unlock()
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return r
})

func ensureEverythingReplyClass() error {
	everythingClassOnce.Do(func() {
		name, err := windows.UTF16PtrFromString("EnvDockEverythingIPCReceiver")
		if err != nil {
			everythingClassErr = err
			return
		}
		hInst, _, _ := procGetModuleHandleW.Call(0)
		wc := wndClassExW{
			cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			lpfnWndProc:   everythingWndProcCB,
			hInstance:     hInst,
			lpszClassName: name,
		}
		atom, _, callErr := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		if atom == 0 {
			everythingClassErr = fmt.Errorf("RegisterClassExW: %w", callErr)
			return
		}
		everythingClassNameUTF16 = name
	})
	return everythingClassErr
}

type everythingIPCReq struct {
	ctx        context.Context
	targetHwnd uintptr
	instance   string
	query      string
	offset     uint32
	maxResults int
	sortType   uint32
	timeout    time.Duration
	replyCh    chan everythingIPCResp
}

type everythingIPCResp struct {
	res    FileSearchResult
	ipcDur time.Duration
	err    error
}

type everythingCachedRes struct {
	at  time.Time
	res FileSearchResult
}

type everythingPrefixEntry struct {
	targetHwnd uintptr
	instance   string
	rulesKey   string
	queryLower string
	items      []FileSearchItem
	at         time.Time
}

var (
	everythingWorkerOnce sync.Once
	everythingWorkerErr  error
	everythingHiCh       chan everythingIPCReq
	everythingLoCh       chan everythingIPCReq

	everythingCacheMu sync.Mutex
	everythingCache   = make(map[string]everythingCachedRes, 256)

	everythingPrefixMu    sync.Mutex
	everythingPrefixCache []everythingPrefixEntry
)

const (
	everythingQueryCacheTTL  = 12 * time.Second
	everythingQueryCacheCap  = 256
	everythingPrefixCacheTTL = 12 * time.Second
	everythingPrefixCacheCap = 32

	hanziIndexMaxItems  = 50000
	hanziIndexBatchSize = 5000
	hanziIndexFullTTL   = 5 * time.Minute
	hanziIndexDeltaTTL  = 25 * time.Second
)

type everythingHanziIndexState struct {
	mu             sync.RWMutex
	targetHwnd     uintptr
	instance       string
	ready          bool
	truncated      bool
	refreshing     bool
	fullRefreshAt  time.Time
	deltaRefreshAt time.Time
	files          []IndexedHanziFile
	byPath         map[string]int
}

var everythingHanziIdx everythingHanziIndexState

// WarmEverythingIndex asynchronously populates the compact in-memory Hanzi
// filename index so subsequent Pinyin searches complete in <0.2ms without
// scanning the entire filesystem via Everything PCRE regexes.
func WarmEverythingIndex(customInstance string) {
	targetHwnd, inst := findEverythingWindow(customInstance)
	if targetHwnd == 0 {
		return
	}
	triggerHanziIndexWarmup(targetHwnd, inst)
}

// InvalidateEverythingCache clears cached Everything query results and marks
// the incremental Hanzi index for immediate background refresh after file
// mutations or exclusion rule changes.
func InvalidateEverythingCache() {
	everythingCacheMu.Lock()
	clear(everythingCache)
	everythingCacheMu.Unlock()

	everythingPrefixMu.Lock()
	everythingPrefixCache = nil
	everythingPrefixMu.Unlock()

	everythingScopeProbeMu.Lock()
	clear(everythingScopeProbeCache)
	everythingScopeProbeMu.Unlock()

	evDBStateMu.Lock()
	evDBStateCache = evDBStateCacheEntry{}
	evDBStateMu.Unlock()

	InvalidateEverythingVolumeCache()

	everythingHanziIdx.mu.Lock()
	everythingHanziIdx.deltaRefreshAt = time.Time{}
	everythingHanziIdx.mu.Unlock()
}

type scopeProbeEntry struct {
	unindexed bool
	at        time.Time
}

var (
	everythingScopeProbeMu    sync.Mutex
	everythingScopeProbeCache = make(map[string]scopeProbeEntry, 32)
)

const everythingScopeProbeTTL = 15 * time.Second

// isScopeUnindexedByEverything checks with a lightweight 1-result Everything
// query whether scopeDir has any entries in Everything's index at all, caching
// the verdict briefly so repeated keystrokes inside an unindexed network/FUSE
// directory go straight to local fallback without redundant IPC probes.
func isScopeUnindexedByEverything(ctx context.Context, targetHwnd uintptr, inst, scope string) bool {
	if targetHwnd == 0 || scope == "" {
		return true
	}
	key := fmt.Sprintf("%d|%s", targetHwnd, strings.ToLower(scope))
	now := time.Now()
	everythingScopeProbeMu.Lock()
	if ent, ok := everythingScopeProbeCache[key]; ok && now.Sub(ent.at) < everythingScopeProbeTTL {
		everythingScopeProbeMu.Unlock()
		return ent.unindexed
	}
	everythingScopeProbeMu.Unlock()

	probeDir := scope
	if !strings.HasSuffix(probeDir, `\`) {
		probeDir += `\`
	}
	probeCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	probeRes, _, probeErr := queryEverythingWindow(probeCtx, targetHwnd, inst, `path:"`+probeDir+`"`, 0, 1, everythingIPCSortNameAsc)
	cancel()
	if probeErr != nil {
		return false
	}
	unindexed := probeRes.Total == 0 && len(probeRes.Items) == 0

	everythingScopeProbeMu.Lock()
	if len(everythingScopeProbeCache) >= 64 {
		clear(everythingScopeProbeCache)
	}
	everythingScopeProbeCache[key] = scopeProbeEntry{unindexed: unindexed, at: now}
	everythingScopeProbeMu.Unlock()
	return unindexed
}

func triggerHanziIndexWarmup(targetHwnd uintptr, instance string) {
	if targetHwnd == 0 {
		return
	}
	now := time.Now()
	everythingHanziIdx.mu.Lock()
	if everythingHanziIdx.refreshing {
		everythingHanziIdx.mu.Unlock()
		return
	}
	needFull := !everythingHanziIdx.ready ||
		everythingHanziIdx.targetHwnd != targetHwnd ||
		now.Sub(everythingHanziIdx.fullRefreshAt) >= hanziIndexFullTTL
	needDelta := !needFull && !everythingHanziIdx.truncated &&
		now.Sub(everythingHanziIdx.deltaRefreshAt) >= hanziIndexDeltaTTL
	if !needFull && !needDelta {
		everythingHanziIdx.mu.Unlock()
		return
	}
	everythingHanziIdx.refreshing = true
	everythingHanziIdx.mu.Unlock()

	// Never compete with an active Everything initial/folder index build.
	if dbLoaded, dbBusy := queryEverythingDBState(targetHwnd); !dbLoaded || dbBusy || isRecentlyReloadedEverything() {
		everythingHanziIdx.mu.Lock()
		everythingHanziIdx.refreshing = false
		everythingHanziIdx.mu.Unlock()
		return
	}

	if needFull {
		go runHanziIndexFullRefresh(targetHwnd, instance)
	} else {
		go runHanziIndexDeltaRefresh(targetHwnd, instance)
	}
}

func runHanziIndexFullRefresh(targetHwnd uintptr, instance string) {
	defer func() {
		everythingHanziIdx.mu.Lock()
		everythingHanziIdx.refreshing = false
		everythingHanziIdx.mu.Unlock()
	}()

	// Exclude noisy OS/cache directories during warmup so high-volume system
	// trees never exhaust the 50k cap and force a fallback to slow PCRE regexes.
	const hanziRegex = `regex:[\x{4e00}-\x{9fff}] !"\$Recycle.Bin\" !"\Windows\WinSxS\" !"\Windows\Prefetch\" !"\Windows\Temp\" !"\AppData\Local\Temp\" !"\node_modules\" !"\.git\objects\" !"\__pycache__\"`
	var collected []IndexedHanziFile
	byPath := make(map[string]int, 4096)
	truncated := false
	totalExpected := 0

	for offset := 0; offset < hanziIndexMaxItems; offset += hanziIndexBatchSize {
		// Abort background warmup promptly if Everything starts indexing or a user
		// interactive query is waiting on the high-priority channel.
		if dbLoaded, dbBusy := queryEverythingDBState(targetHwnd); !dbLoaded || dbBusy {
			return
		}
		if len(everythingHiCh) > 0 {
			time.Sleep(150 * time.Millisecond)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 1800*time.Millisecond)
		res, _, err := queryEverythingWindowPriority(ctx, targetHwnd, instance, hanziRegex, uint32(offset), hanziIndexBatchSize, everythingIPCSortDateModDesc, false)
		cancel()
		if err != nil {
			// If DateModDesc is slow/disabled, retry once with NameAsc on first page.
			if offset == 0 {
				if dbLoaded, dbBusy := queryEverythingDBState(targetHwnd); !dbLoaded || dbBusy {
					return
				}
				ctx2, cancel2 := context.WithTimeout(context.Background(), 1800*time.Millisecond)
				res, _, err = queryEverythingWindowPriority(ctx2, targetHwnd, instance, hanziRegex, 0, hanziIndexBatchSize, everythingIPCSortNameAsc, false)
				cancel2()
			}
			if err != nil {
				return
			}
		}
		if offset == 0 {
			totalExpected = res.Total
			if totalExpected > hanziIndexMaxItems {
				truncated = true
			}
			capHint := min(max(totalExpected, len(res.Items)), hanziIndexMaxItems)
			collected = make([]IndexedHanziFile, 0, capHint)
			byPath = make(map[string]int, capHint)
		}
		for _, it := range res.Items {
			if idxItem, ok := PrepareIndexedHanziFile(it); ok {
				if _, exists := byPath[idxItem.PathLower]; !exists {
					byPath[idxItem.PathLower] = len(collected)
					collected = append(collected, idxItem)
				}
			}
		}
		if len(res.Items) < hanziIndexBatchSize || offset+len(res.Items) >= totalExpected {
			break
		}
	}

	now := time.Now()
	everythingHanziIdx.mu.Lock()
	everythingHanziIdx.targetHwnd = targetHwnd
	everythingHanziIdx.instance = instance
	everythingHanziIdx.files = collected
	everythingHanziIdx.byPath = byPath
	everythingHanziIdx.truncated = truncated
	everythingHanziIdx.ready = true
	everythingHanziIdx.fullRefreshAt = now
	everythingHanziIdx.deltaRefreshAt = now
	everythingHanziIdx.mu.Unlock()
}

func runHanziIndexDeltaRefresh(targetHwnd uintptr, instance string) {
	defer func() {
		everythingHanziIdx.mu.Lock()
		everythingHanziIdx.refreshing = false
		everythingHanziIdx.mu.Unlock()
	}()

	const deltaQuery = `dm:today regex:[\x{4e00}-\x{9fff}]`
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	res, _, err := queryEverythingWindowPriority(ctx, targetHwnd, instance, deltaQuery, 0, 2000, everythingIPCSortDateModDesc, false)
	cancel()
	if err != nil {
		return
	}

	// Prepare Hanzi items outside the write lock so readers never stall.
	prepared := make([]IndexedHanziFile, 0, len(res.Items))
	for _, it := range res.Items {
		if idxItem, ok := PrepareIndexedHanziFile(it); ok {
			prepared = append(prepared, idxItem)
		}
	}

	now := time.Now()
	everythingHanziIdx.mu.Lock()
	defer everythingHanziIdx.mu.Unlock()
	if !everythingHanziIdx.ready || everythingHanziIdx.targetHwnd != targetHwnd {
		return
	}
	for _, idxItem := range prepared {
		if pos, exists := everythingHanziIdx.byPath[idxItem.PathLower]; exists {
			everythingHanziIdx.files[pos] = idxItem
		} else if len(everythingHanziIdx.files) < hanziIndexMaxItems {
			everythingHanziIdx.byPath[idxItem.PathLower] = len(everythingHanziIdx.files)
			everythingHanziIdx.files = append(everythingHanziIdx.files, idxItem)
		} else {
			everythingHanziIdx.truncated = true
		}
	}
	everythingHanziIdx.deltaRefreshAt = now
}

func searchHanziIndex(targetHwnd uintptr, compiled *CompiledHanziQuery, rawQuery string, rules FileSearchRules, maxCollect int) ([]FileSearchItem, int, bool) {
	everythingHanziIdx.mu.RLock()
	if !everythingHanziIdx.ready || everythingHanziIdx.targetHwnd != targetHwnd || everythingHanziIdx.truncated {
		everythingHanziIdx.mu.RUnlock()
		return nil, 0, false
	}
	files := everythingHanziIdx.files
	everythingHanziIdx.mu.RUnlock()

	if maxCollect < 60 {
		maxCollect = 60
	}
	compiledRules := compileFileSearchRules(rawQuery, rules)
	out := make([]FileSearchItem, 0, min(maxCollect, 64))
	total := 0
	for i := range files {
		f := &files[i]
		if !compiled.Match(f) {
			continue
		}
		if !compiledRules.match(f.PathLower) {
			continue
		}
		total++
		if len(out) < maxCollect {
			out = append(out, f.Item)
		}
	}
	return out, total, true
}

func buildRulesCacheKey(rules FileSearchRules) string {
	var b strings.Builder
	b.WriteString(normalizeRuleDir(rules.ScopeDir))
	b.WriteByte('|')
	if rules.ExcludeNoise {
		b.WriteByte('1')
	} else {
		b.WriteByte('0')
	}
	for _, d := range rules.ExcludeDirs {
		if c := normalizeRuleDir(d); c != "" {
			b.WriteByte('|')
			b.WriteString(strings.ToLower(c))
		}
	}
	return b.String()
}

func lookupPrefixNarrowCache(targetHwnd uintptr, instance, rulesKey, query string, rules FileSearchRules) (FileSearchResult, bool) {
	qLow := strings.ToLower(strings.TrimSpace(query))
	if qLow == "" || strings.ContainsAny(qLow, ":!") || isAdvancedEverythingQuery(qLow) {
		return FileSearchResult{}, false
	}
	now := time.Now()
	everythingPrefixMu.Lock()
	var best *everythingPrefixEntry
	for i := range everythingPrefixCache {
		e := &everythingPrefixCache[i]
		if e.targetHwnd != targetHwnd || e.rulesKey != rulesKey || now.Sub(e.at) >= everythingPrefixCacheTTL {
			continue
		}
		if !canNarrowFromParent(e.queryLower, qLow, rules) {
			continue
		}
		if best == nil || len(e.queryLower) > len(best.queryLower) {
			best = e
		}
	}
	var srcItems []FileSearchItem
	if best != nil {
		srcItems = best.items
	}
	everythingPrefixMu.Unlock()
	if best == nil {
		return FileSearchResult{}, false
	}
	filtered := make([]FileSearchItem, 0, len(srcItems))
	for _, it := range srcItems {
		if HasLiteralFileMatch(it.Name, query) {
			filtered = append(filtered, it)
		}
	}
	return FileSearchResult{
		Available: true,
		Instance:  instance,
		Total:     len(filtered),
		Items:     filtered,
	}, true
}

func storePrefixNarrowCache(targetHwnd uintptr, instance, rulesKey, query string, res FileSearchResult) {
	qLow := strings.ToLower(strings.TrimSpace(query))
	if qLow == "" {
		return
	}
	copied := make([]FileSearchItem, len(res.Items))
	copy(copied, res.Items)
	entry := everythingPrefixEntry{
		targetHwnd: targetHwnd,
		instance:   instance,
		rulesKey:   rulesKey,
		queryLower: qLow,
		items:      copied,
		at:         time.Now(),
	}
	everythingPrefixMu.Lock()
	defer everythingPrefixMu.Unlock()
	for i := range everythingPrefixCache {
		if everythingPrefixCache[i].targetHwnd == targetHwnd &&
			everythingPrefixCache[i].rulesKey == rulesKey &&
			everythingPrefixCache[i].queryLower == qLow {
			everythingPrefixCache[i] = entry
			return
		}
	}
	if len(everythingPrefixCache) >= everythingPrefixCacheCap {
		copy(everythingPrefixCache, everythingPrefixCache[1:])
		everythingPrefixCache[len(everythingPrefixCache)-1] = entry
		return
	}
	everythingPrefixCache = append(everythingPrefixCache, entry)
}

func ensureEverythingWorker() error {
	everythingWorkerOnce.Do(func() {
		if err := ensureEverythingReplyClass(); err != nil {
			everythingWorkerErr = err
			return
		}
		everythingHiCh = make(chan everythingIPCReq, 16)
		everythingLoCh = make(chan everythingIPCReq, 4)
		ready := make(chan error, 1)
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()

			hInst, _, _ := procGetModuleHandleW.Call(0)
			replyHwnd, _, callErr := procCreateWindowExW.Call(
				0,
				uintptr(unsafe.Pointer(everythingClassNameUTF16)),
				0,
				0,
				0, 0, 0, 0,
				0, 0, hInst, 0,
			)
			if replyHwnd == 0 {
				ready <- fmt.Errorf("create Everything reply window: %w", callErr)
				return
			}
			// Crucial when EnvDock runs elevated (High Integrity) and Everything runs
			// at Medium Integrity: allow WM_COPYDATA replies through Windows UIPI.
			_, _, _ = procChangeWindowMessageFilterE.Call(replyHwnd, wmCopyData, msgfltAllow, 0)
			ready <- nil

			for {
				var req everythingIPCReq
				select {
				case req = <-everythingHiCh:
				default:
					select {
					case req = <-everythingHiCh:
					case req = <-everythingLoCh:
					}
				}
				if req.ctx.Err() != nil {
					req.replyCh <- everythingIPCResp{
						res: FileSearchResult{Available: true, Instance: req.instance, Items: []FileSearchItem{}},
						err: req.ctx.Err(),
					}
					continue
				}
				resp := executeEverythingIPCOnWorker(replyHwnd, req)
				req.replyCh <- resp
			}
		}()
		everythingWorkerErr = <-ready
	})
	return everythingWorkerErr
}

func executeEverythingIPCOnWorker(replyHwnd uintptr, req everythingIPCReq) everythingIPCResp {
	// Drain any stale queued messages before starting a fresh request.
	var staleMsg winMsg
	for {
		hasMsg, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&staleMsg)), replyHwnd, 0, 0, pmRemove)
		if hasMsg == 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&staleMsg)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&staleMsg)))
	}

	reqID := everythingReplySeq.Add(1)
	if reqID == 0 {
		reqID = everythingReplySeq.Add(1)
	}

	everythingActiveMu.Lock()
	everythingActiveReqID = reqID
	everythingActiveReply = nil
	everythingActiveDone = false
	everythingActiveMu.Unlock()

	defer func() {
		everythingActiveMu.Lock()
		everythingActiveReqID = 0
		everythingActiveReply = nil
		everythingActiveDone = false
		everythingActiveMu.Unlock()
	}()

	const reqFlags = everythingIPCRequestName | everythingIPCRequestPath | everythingIPCRequestSize | everythingIPCRequestDateMod
	payload := encodeEverythingQuery2(uint32(replyHwnd), reqID, 0, req.offset, uint32(req.maxResults), reqFlags, req.sortType, req.query)
	cds := copyDataStruct{
		dwData: everythingIPCCopyDataQuery2W,
		cbData: uint32(len(payload)),
		lpData: uintptr(unsafe.Pointer(&payload[0])),
	}

	var sendResult uintptr
	timeoutMs := uint32(req.timeout.Milliseconds())
	if timeoutMs < 100 {
		timeoutMs = 100
	}
	ipcStart := time.Now()
	ok, _, sendErr := procSendMessageTimeoutW.Call(
		req.targetHwnd,
		wmCopyData,
		replyHwnd,
		uintptr(unsafe.Pointer(&cds)),
		smtoAbortIfHung,
		uintptr(timeoutMs),
		uintptr(unsafe.Pointer(&sendResult)),
	)
	runtime.KeepAlive(payload)
	runtime.KeepAlive(cds)
	if ok == 0 {
		errMsg := fmt.Errorf("Everything IPC 查询无响应：%w", sendErr)
		if errors.Is(sendErr, windows.ERROR_ACCESS_DENIED) {
			errMsg = errors.New("无法向 Everything 发送查询（权限不匹配：请取消 Everything 的「以管理员身份运行」，或以管理员身份运行 EnvDock）")
		}
		return everythingIPCResp{
			res:    FileSearchResult{Available: true, Instance: req.instance, Items: []FileSearchItem{}},
			ipcDur: time.Since(ipcStart),
			err:    errMsg,
		}
	}

	deadline := time.Now().Add(req.timeout)
	for {
		everythingActiveMu.Lock()
		done := everythingActiveDone
		reply := everythingActiveReply
		everythingActiveMu.Unlock()
		if done {
			items, total, decErr := decodeEverythingList2(reply)
			if decErr != nil {
				return everythingIPCResp{
					res:    FileSearchResult{Available: true, Instance: req.instance, Items: []FileSearchItem{}},
					ipcDur: time.Since(ipcStart),
					err:    decErr,
				}
			}
			return everythingIPCResp{
				res:    FileSearchResult{Available: true, Instance: req.instance, Total: total, Items: items},
				ipcDur: time.Since(ipcStart),
			}
		}
		if req.ctx.Err() != nil {
			return everythingIPCResp{
				res:    FileSearchResult{Available: true, Instance: req.instance, Items: []FileSearchItem{}},
				ipcDur: time.Since(ipcStart),
				err:    req.ctx.Err(),
			}
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return everythingIPCResp{
				res:    FileSearchResult{Available: true, Instance: req.instance, Items: []FileSearchItem{}},
				ipcDur: time.Since(ipcStart),
				err:    errors.New("等待 Everything 返回结果超时"),
			}
		}
		var m winMsg
		for {
			hasMsg, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), replyHwnd, 0, 0, pmRemove)
			if hasMsg == 0 {
				break
			}
			_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
		everythingActiveMu.Lock()
		doneNow := everythingActiveDone
		everythingActiveMu.Unlock()
		if doneNow {
			continue
		}
		waitMs := uint32(rem.Milliseconds())
		if waitMs > 15 {
			waitMs = 15
		}
		_, _, _ = procMsgWaitForMultipleObjects.Call(0, 0, 0, uintptr(waitMs), qsAllInput)
	}
}

func cloneFileSearchResult(in FileSearchResult) FileSearchResult {
	out := in
	if len(in.Items) > 0 {
		items := make([]FileSearchItem, len(in.Items))
		copy(items, in.Items)
		out.Items = items
	} else {
		out.Items = []FileSearchItem{}
	}
	return out
}

func queryEverythingWindow(ctx context.Context, targetHwnd uintptr, instance, query string, offset uint32, maxResults int, sortType uint32) (FileSearchResult, time.Duration, error) {
	return queryEverythingWindowPriority(ctx, targetHwnd, instance, query, offset, maxResults, sortType, true)
}

func queryEverythingWindowPriority(ctx context.Context, targetHwnd uintptr, instance, query string, offset uint32, maxResults int, sortType uint32, highPriority bool) (FileSearchResult, time.Duration, error) {
	useCache := highPriority && len(query) <= 512 && maxResults <= 200
	var cacheKey string
	if useCache {
		cacheKey = fmt.Sprintf("%d|%s|%d|%d|%d|%s", targetHwnd, instance, offset, maxResults, sortType, query)
		everythingCacheMu.Lock()
		if entry, ok := everythingCache[cacheKey]; ok && time.Since(entry.at) < everythingQueryCacheTTL {
			res := cloneFileSearchResult(entry.res)
			everythingCacheMu.Unlock()
			return res, 0, nil
		}
		everythingCacheMu.Unlock()
	}

	if err := ensureEverythingWorker(); err != nil {
		return FileSearchResult{Available: true, Instance: instance, Items: []FileSearchItem{}}, 0, err
	}

	timeout := 1800 * time.Millisecond
	if !highPriority {
		timeout = 1800 * time.Millisecond
	}
	if deadline, ok := ctx.Deadline(); ok {
		rem := time.Until(deadline)
		if rem <= 0 {
			return FileSearchResult{Available: true, Instance: instance, Items: []FileSearchItem{}}, 0, context.DeadlineExceeded
		}
		if rem < timeout {
			timeout = rem
		}
	}

	req := everythingIPCReq{
		ctx:        ctx,
		targetHwnd: targetHwnd,
		instance:   instance,
		query:      query,
		offset:     offset,
		maxResults: maxResults,
		sortType:   sortType,
		timeout:    timeout,
		replyCh:    make(chan everythingIPCResp, 1),
	}

	ch := everythingHiCh
	if !highPriority {
		ch = everythingLoCh
	}
	select {
	case ch <- req:
	case <-ctx.Done():
		return FileSearchResult{Available: true, Instance: instance, Items: []FileSearchItem{}}, 0, ctx.Err()
	}

	select {
	case resp := <-req.replyCh:
		if resp.err == nil && useCache {
			everythingCacheMu.Lock()
			if len(everythingCache) >= everythingQueryCacheCap {
				clear(everythingCache)
			}
			everythingCache[cacheKey] = everythingCachedRes{at: time.Now(), res: cloneFileSearchResult(resp.res)}
			everythingCacheMu.Unlock()
		}
		return resp.res, resp.ipcDur, resp.err
	case <-ctx.Done():
		return FileSearchResult{Available: true, Instance: instance, Items: []FileSearchItem{}}, 0, ctx.Err()
	}
}

// encodeEverythingQuery2 builds an EVERYTHING_IPC_QUERY2 buffer (UTF-16LE query).
func encodeEverythingQuery2(replyHwnd, replyMsg, searchFlags, offset, maxResults, requestFlags, sortType uint32, query string) []byte {
	units := utf16.Encode([]rune(query))
	buf := make([]byte, 28+(len(units)+1)*2)
	binary.LittleEndian.PutUint32(buf[0:4], replyHwnd)
	binary.LittleEndian.PutUint32(buf[4:8], replyMsg)
	binary.LittleEndian.PutUint32(buf[8:12], searchFlags)
	binary.LittleEndian.PutUint32(buf[12:16], offset)
	binary.LittleEndian.PutUint32(buf[16:20], maxResults)
	binary.LittleEndian.PutUint32(buf[20:24], requestFlags)
	binary.LittleEndian.PutUint32(buf[24:28], sortType)
	pos := 28
	for _, u := range units {
		binary.LittleEndian.PutUint16(buf[pos:pos+2], u)
		pos += 2
	}
	// Trailing NUL WCHAR is already zero.
	return buf
}

// decodeEverythingList2 parses an EVERYTHING_IPC_LIST2 payload returned by Everything.
func decodeEverythingList2(data []byte) ([]FileSearchItem, int, error) {
	if len(data) < 20 {
		return nil, 0, errors.New("Everything 返回数据过短")
	}
	totItems := int(binary.LittleEndian.Uint32(data[0:4]))
	numItems := int(binary.LittleEndian.Uint32(data[4:8]))
	requestFlags := binary.LittleEndian.Uint32(data[12:16])

	if numItems < 0 || numItems > everythingMaxReplyItems || 20+numItems*8 > len(data) {
		return nil, 0, errors.New("Everything 返回结果条目数无效")
	}

	items := make([]FileSearchItem, 0, numItems)
	utf8Scratch := make([]byte, 0, 512)
	for i := 0; i < numItems; i++ {
		itemOff := 20 + i*8
		flags := binary.LittleEndian.Uint32(data[itemOff : itemOff+4])
		dataOff := int(binary.LittleEndian.Uint32(data[itemOff+4 : itemOff+8]))
		if dataOff < 20 || dataOff > len(data) {
			continue
		}
		cursor := dataOff
		var name, dir, fullPath string
		var size int64 = -1
		var modAt int64

		readLenUTF16 := func() (string, bool) {
			if cursor+4 > len(data) {
				return "", false
			}
			charLen := int(binary.LittleEndian.Uint32(data[cursor : cursor+4]))
			cursor += 4
			byteLen := (charLen + 1) * 2
			if charLen < 0 || byteLen < 2 || cursor+byteLen > len(data) {
				return "", false
			}
			// Decode UTF-16LE directly to UTF-8 without intermediate []rune allocation.
			utf8Scratch = utf8Scratch[:0]
			base := cursor
			for j := 0; j < charLen; j++ {
				u := binary.LittleEndian.Uint16(data[base+j*2 : base+j*2+2])
				if u < 0x80 {
					utf8Scratch = append(utf8Scratch, byte(u))
					continue
				}
				if u >= 0xD800 && u <= 0xDBFF && j+1 < charLen {
					u2 := binary.LittleEndian.Uint16(data[base+(j+1)*2 : base+(j+1)*2+2])
					if u2 >= 0xDC00 && u2 <= 0xDFFF {
						r := utf16.DecodeRune(rune(u), rune(u2))
						utf8Scratch = utf8.AppendRune(utf8Scratch, r)
						j++
						continue
					}
				}
				utf8Scratch = utf8.AppendRune(utf8Scratch, rune(u))
			}
			cursor += byteLen
			return string(utf8Scratch), true
		}

		if requestFlags&everythingIPCRequestName != 0 {
			if s, ok := readLenUTF16(); ok {
				name = s
			} else {
				continue
			}
		}
		if requestFlags&everythingIPCRequestPath != 0 {
			if s, ok := readLenUTF16(); ok {
				dir = s
			} else {
				continue
			}
		}
		if requestFlags&everythingIPCRequestFullPath != 0 {
			if s, ok := readLenUTF16(); ok {
				fullPath = s
			} else {
				continue
			}
		}
		if requestFlags&everythingIPCRequestExtension != 0 {
			if _, ok := readLenUTF16(); !ok {
				continue
			}
		}
		if requestFlags&everythingIPCRequestSize != 0 {
			if cursor+8 > len(data) {
				continue
			}
			rawSize := int64(binary.LittleEndian.Uint64(data[cursor : cursor+8]))
			cursor += 8
			size = rawSize
		}
		if requestFlags&everythingIPCRequestDateCreate != 0 {
			if cursor+8 > len(data) {
				continue
			}
			cursor += 8
		}
		if requestFlags&everythingIPCRequestDateMod != 0 {
			if cursor+8 > len(data) {
				continue
			}
			ft := binary.LittleEndian.Uint64(data[cursor : cursor+8])
			cursor += 8
			modAt = filetimeToUnixSeconds(ft)
		}

		if fullPath == "" {
			switch {
			case dir != "" && name != "":
				if strings.HasSuffix(dir, `\`) {
					fullPath = dir + name
				} else {
					fullPath = dir + `\` + name
				}
			case name != "":
				fullPath = name
			default:
				fullPath = dir
			}
		}
		if name == "" && fullPath != "" {
			name = filepath.Base(fullPath)
		}
		if dir == "" && fullPath != "" {
			dir = filepath.Dir(fullPath)
		}
		if fullPath == "" {
			continue
		}

		isDir := (flags & (everythingIPCFlagFolder | everythingIPCFlagDrive)) != 0
		if isDir {
			size = -1
		}
		items = append(items, FileSearchItem{
			Name:       name,
			Dir:        dir,
			Path:       fullPath,
			IsDir:      isDir,
			Size:       size,
			ModifiedAt: modAt,
		})
	}
	return items, totItems, nil
}

func filetimeToUnixSeconds(ft uint64) int64 {
	const (
		unknownFiletime = ^uint64(0)
		ticksPerSecond  = 10_000_000
		epochDiffTicks  = 11644473600 * ticksPerSecond
	)
	if ft == 0 || ft == unknownFiletime || ft < epochDiffTicks {
		return 0
	}
	return int64((ft - epochDiffTicks) / ticksPerSecond)
}
