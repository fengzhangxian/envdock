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
	"unsafe"

	"golang.org/x/sys/windows"
)

// EverythingStatus reports whether a running or installed Everything instance was detected.
type EverythingStatus struct {
	Available      bool   `json:"available"`
	Installed      bool   `json:"installed"`
	ExecutablePath string `json:"executablePath,omitempty"`
	Instance       string `json:"instance,omitempty"`
	Label          string `json:"label"`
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
	everythingMaxReplyBytes        = 4 << 20 // 4 MB safety cap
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
	var dbLoaded uintptr
	ok, _, _ := procSendMessageTimeoutW.Call(hwnd, wmUser, everythingIPCIsDBLoaded, 0, smtoAbortIfHung, 250, uintptr(unsafe.Pointer(&dbLoaded)))
	if ok != 0 && dbLoaded == 0 {
		label += "（正在建索引）"
	}
	return EverythingStatus{
		Available: true,
		Installed: true,
		Instance:  inst,
		Label:     label,
	}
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

// QueryEverythingWithRules performs a headless Everything search with Pinyin
// fuzzy expansion, English subsequence fuzzy fallback, directory exclusion
// clauses, and priority-folder re-ranking.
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
		return FileSearchResult{Available: false, Instance: strings.TrimSpace(customInstance), Items: []FileSearchItem{}}, nil
	}
	searchQuery := BuildEverythingFilteredQuery(query, rules)
	fetchMax := maxResults
	// On page 0, rank results in place. Only widen the fetch window when the
	// caller asked for a small non-paginated preview (e.g. "All" tab limit=25);
	// for full paginated file-tab queries (limit>=50), keep fetchMax == maxResults
	// so page 1 (offset=60) has zero dropped items and zero overlap.
	shouldRank := offset == 0 && (len(rules.PriorityDirs) > 0 || rules.ExcludeNoise || scope != "" || len(rules.Usage) > 0 || searchQuery != query || isPureASCIIQuery(query))
	if shouldRank && maxResults < 50 {
		fetchMax = min(max(maxResults*3, 64), 100)
	}
	sortType := uint32(everythingIPCSortDateModDesc)
	if everythingSlowDateSort.Load() {
		sortType = everythingIPCSortNameAsc
	}
	res, ipcDur, err := queryEverythingWindow(ctx, targetHwnd, inst, searchQuery, uint32(offset), fetchMax, sortType)
	// Only latch everythingSlowDateSort permanently when actual IPC execution
	// (excluding lock queue wait and caller cancellation) for a non-regex query
	// is slow or timed out; a heavy Pinyin regex query retries once with NameAsc
	// without permanently disabling date-modified sorting.
	isRegexQuery := strings.Contains(searchQuery, "regex:")
	canceled := errors.Is(err, context.Canceled)
	if sortType == everythingIPCSortDateModDesc && !isRegexQuery && !canceled && (err != nil || ipcDur > 450*time.Millisecond) {
		everythingSlowDateSort.Store(true)
		if err != nil && ctx.Err() == nil {
			retryCtx, cancel := context.WithTimeout(ctx, 600*time.Millisecond)
			res, _, err = queryEverythingWindow(retryCtx, targetHwnd, inst, searchQuery, uint32(offset), fetchMax, everythingIPCSortNameAsc)
			cancel()
		}
	} else if sortType == everythingIPCSortDateModDesc && isRegexQuery && err != nil && !canceled && ctx.Err() == nil {
		retryCtx, cancel := context.WithTimeout(ctx, 600*time.Millisecond)
		res, _, err = queryEverythingWindow(retryCtx, targetHwnd, inst, searchQuery, uint32(offset), fetchMax, everythingIPCSortNameAsc)
		cancel()
	}

	// Tier 2: English fuzzy subsequence supplement on page 0 whenever a pure-ASCII
	// query got fewer than 12 strong literal English filename matches (e.g. "buildwin",
	// "envsetup", "quickjs", "shhook", "pjson", "edsetup", "dockexe", "readmd").
	// Cascade from tightest/fastest to broadest:
	//   1) 3-char prefix anchor ("bui*l*d*w*i*n*") — ultra-fast & highest precision
	//   2) 1-char prefix anchor ("p*j*s*o*n*", "s*h*h*o*o*k*") if < 10 hits
	//   3) unanchored ("*d*o*c*k*e*x*e*") if still < 10 hits
	if err == nil && offset == 0 && query != "" && ctx.Err() == nil {
		if q3, ok := BuildEverythingEnglishFuzzyQuery(query, rules, EnglishFuzzyAnchor3); ok {
			literalHits := 0
			for _, it := range res.Items {
				if HasStrongLiteralFileMatch(it.Name, query) {
					literalHits++
				}
			}
			if literalHits < 12 {
				seen := make(map[string]bool, len(res.Items))
				for _, it := range res.Items {
					seen[strings.ToLower(it.Path)] = true
				}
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
				added := mergeFuzzy(q3, 150, 250*time.Millisecond)
				if added < 10 {
					if q1, ok1 := BuildEverythingEnglishFuzzyQuery(query, rules, EnglishFuzzyAnchor1); ok1 && q1 != q3 {
						added += mergeFuzzy(q1, 150, 250*time.Millisecond)
					}
				}
				if added < 10 {
					if q0, ok0 := BuildEverythingEnglishFuzzyQuery(query, rules, EnglishFuzzyUnanchored); ok0 {
						added += mergeFuzzy(q0, 150, 250*time.Millisecond)
					}
				}
				if added > 0 && len(res.Items) > res.Total {
					res.Total = len(res.Items)
				}
			}
		}
	}

	// Recall matching frequently-clicked files on page 0 so older favorites never
	// fall off Everything's DateModified top window.
	if err == nil && offset == 0 && query != "" && len(rules.Usage) > 0 {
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

	if err == nil && shouldRank && len(res.Items) > 0 {
		res.Items = RankFileSearchItems(res.Items, query, rules)
		if len(res.Items) > maxResults {
			res.Items = res.Items[:maxResults]
		}
	}
	return res, err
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

var (
	everythingWorkerOnce sync.Once
	everythingWorkerErr  error
	everythingWorkerCh   chan everythingIPCReq

	everythingCacheMu sync.Mutex
	everythingCache   = make(map[string]everythingCachedRes, 64)
)

const everythingQueryCacheTTL = 2500 * time.Millisecond

func ensureEverythingWorker() error {
	everythingWorkerOnce.Do(func() {
		if err := ensureEverythingReplyClass(); err != nil {
			everythingWorkerErr = err
			return
		}
		everythingWorkerCh = make(chan everythingIPCReq, 8)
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

			for req := range everythingWorkerCh {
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
			_, _, _ = procDestroyWindow.Call(replyHwnd)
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
		return everythingIPCResp{
			res:    FileSearchResult{Available: true, Instance: req.instance, Items: []FileSearchItem{}},
			ipcDur: time.Since(ipcStart),
			err:    fmt.Errorf("Everything IPC 查询无响应：%w", sendErr),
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
		waitMs := uint32(rem.Milliseconds())
		if waitMs > 30 {
			waitMs = 30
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
	cacheKey := fmt.Sprintf("%d|%s|%d|%d|%d|%s", targetHwnd, instance, offset, maxResults, sortType, query)
	everythingCacheMu.Lock()
	if entry, ok := everythingCache[cacheKey]; ok && time.Since(entry.at) < everythingQueryCacheTTL {
		res := cloneFileSearchResult(entry.res)
		everythingCacheMu.Unlock()
		return res, 0, nil
	}
	everythingCacheMu.Unlock()

	if err := ensureEverythingWorker(); err != nil {
		return FileSearchResult{Available: true, Instance: instance, Items: []FileSearchItem{}}, 0, err
	}

	timeout := 900 * time.Millisecond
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

	select {
	case everythingWorkerCh <- req:
	case <-ctx.Done():
		return FileSearchResult{Available: true, Instance: instance, Items: []FileSearchItem{}}, 0, ctx.Err()
	}

	select {
	case resp := <-req.replyCh:
		if resp.err == nil && len(query) <= 512 {
			everythingCacheMu.Lock()
			if len(everythingCache) >= 64 {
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

	if numItems < 0 || numItems > 500 || 20+numItems*8 > len(data) {
		return nil, 0, errors.New("Everything 返回结果条目数无效")
	}

	items := make([]FileSearchItem, 0, numItems)
	utf16Scratch := make([]uint16, 0, 256)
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
			if cap(utf16Scratch) < charLen {
				utf16Scratch = make([]uint16, charLen)
			}
			units := utf16Scratch[:charLen]
			for j := 0; j < charLen; j++ {
				units[j] = binary.LittleEndian.Uint16(data[cursor+j*2 : cursor+j*2+2])
			}
			cursor += byteLen
			return string(utf16.Decode(units)), true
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
