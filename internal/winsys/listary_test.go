//go:build windows

package winsys

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestFileSearchRulesExclusionAndRanking(t *testing.T) {
	rules := FileSearchRules{
		PriorityDirs: []string{`D:\projects`, `C:\Users\Alice\Desktop`},
		ExcludeDirs:  []string{`D:\archive`},
		ExcludeNoise: true,
	}

	// 1. Exclusion query builder appends noise & custom exclusions.
	q := BuildEverythingFilteredQuery("zhoubao", rules)
	for _, want := range []string{`<zhoubao|regex:`, `!"\$Recycle.Bin\"`, `!"\node_modules\"`, `!"\Windows\WinSxS\"`, `!"D:\archive\"`} {
		if !strings.Contains(q, want) {
			t.Errorf("filtered query missing %q: %s", want, q)
		}
	}

	// Explicitly searching for "node_modules" must NOT exclude node_modules.
	qNode := BuildEverythingFilteredQuery("node_modules", rules)
	if strings.Contains(qNode, `!"\node_modules\"`) {
		t.Errorf("explicit node_modules query should not exclude node_modules: %s", qNode)
	}

	// 2. Priority ranking puts priority-dir / clean filename hits above system artifacts.
	now := time.Now().Unix()
	items := []FileSearchItem{
		{Name: "Everything.ini", Dir: `C:\Users\Alice\AppData\Roaming\Everything`, Path: `C:\Users\Alice\AppData\Roaming\Everything\Everything.ini`, ModifiedAt: now},
		{Name: "yt_cache.tmp", Dir: `C:\Windows\Temp`, Path: `C:\Windows\Temp\yt_cache.tmp`, ModifiedAt: now},
		{Name: "云台IoT平台方案.md", Dir: `D:\projects`, Path: `D:\projects\云台IoT平台方案.md`, ModifiedAt: now - 7200},
	}
	ranked := RankFileSearchItems(items, "yt", rules)
	if ranked[0].Name != "云台IoT平台方案.md" {
		t.Fatalf("expected priority-dir Hanzi file first, got %q (order: %+v)", ranked[0].Name, ranked)
	}
	if ranked[len(ranked)-1].Name != "yt_cache.tmp" {
		t.Fatalf("expected Windows temp artifact last, got %q", ranked[len(ranked)-1].Name)
	}
}

func TestListDirectoryEditorsAndShellWatcher(t *testing.T) {
	// 1. ListDirectoryItems sorts folders first then files alphabetically.
	tmp := t.TempDir()
	if err := os.Mkdir(filepath.Join(tmp, "b_folder"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(tmp, "a_folder"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "周报.docx"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	items, err := ListDirectoryItems(tmp, 100)
	if err != nil {
		t.Fatalf("ListDirectoryItems: %v", err)
	}
	if len(items) != 3 || !items[0].IsDir || items[0].Name != "a_folder" || !items[1].IsDir || items[2].Name != "周报.docx" {
		t.Fatalf("unexpected ListDirectoryItems order: %+v", items)
	}

	// 2. DetectInstalledEditors always finds at least Windows Notepad.
	editors := DetectInstalledEditors()
	if len(editors) == 0 {
		t.Fatal("expected at least notepad in DetectInstalledEditors")
	}

	// 3. MoveToRecycleBin refuses drive roots, UNC shares, and missing files safely,
	//    and recycles a real local temp file via COM IFileOperation.
	if err := MoveToRecycleBin(`C:\`); err == nil {
		t.Fatal("MoveToRecycleBin accepted drive root")
	}
	if err := MoveToRecycleBin(`\\server\share\secret.txt`); err == nil {
		t.Fatal("MoveToRecycleBin accepted UNC share path")
	}
	if err := MoveToRecycleBin(filepath.Join(tmp, "missing.txt")); err == nil {
		t.Fatal("MoveToRecycleBin accepted missing file")
	}
	recycleTarget := filepath.Join(tmp, "envdock_recycle_verify.txt")
	if err := os.WriteFile(recycleTarget, []byte("recycle-me"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := MoveToRecycleBin(recycleTarget); err != nil {
		t.Fatalf("MoveToRecycleBin(temp file) failed: %v", err)
	}
	if _, err := os.Stat(recycleTarget); !os.IsNotExist(err) {
		t.Fatalf("expected recycled temp file to be removed from original path, stat err=%v", err)
	}

	// 4. Frequent-file ranking & page-0 recall for older frequently-clicked files.
	now := time.Now().Unix()
	freqDir := t.TempDir()
	freqFile := filepath.Join(freqDir, "发货区库存遗留.sql")
	if err := os.WriteFile(freqFile, []byte("SELECT 1;"), 0600); err != nil {
		t.Fatal(err)
	}
	deletedFile := filepath.Join(freqDir, "已删除发货.sql")
	usage := map[string]FileUsageStat{
		strings.ToLower(filepath.Clean(freqFile)): {
			Count:    5,
			LastUsed: now - 300,
			Queries:  map[string]int{"发": 3, "fhq": 2},
			RawPath:  freqFile,
		},
		strings.ToLower(filepath.Clean(deletedFile)): {
			Count:    9,
			LastUsed: now - 60,
			Queries:  map[string]int{"发": 5},
			RawPath:  deletedFile,
		},
	}
	recalled := CollectMatchingFrequentFiles("发", FileSearchRules{Usage: usage}, map[string]bool{}, 10)
	if len(recalled) != 1 || !strings.EqualFold(recalled[0].Path, freqFile) {
		t.Fatalf("CollectMatchingFrequentFiles(发) = %+v, want only existing %s", recalled, freqFile)
	}
	recalledByLearned := CollectMatchingFrequentFiles("fh", FileSearchRules{Usage: usage}, map[string]bool{}, 10)
	if len(recalledByLearned) != 1 || !strings.EqualFold(recalledByLearned[0].Path, freqFile) {
		t.Fatalf("CollectMatchingFrequentFiles(fh learned prefix) = %+v, want %s", recalledByLearned, freqFile)
	}
	ranked := RankFileSearchItems([]FileSearchItem{
		{Name: "开发.url", Dir: `C:\Users\Alice\Documents`, Path: `C:\Users\Alice\Documents\开发.url`, ModifiedAt: now - 10},
		{Name: "发货区库存遗留.sql", Dir: freqDir, Path: freqFile, ModifiedAt: now - 365*86400},
	}, "发", FileSearchRules{PriorityDirs: []string{`C:\Users\Alice\Documents`}, Usage: usage})
	if len(ranked) != 2 || !strings.EqualFold(ranked[0].Path, freqFile) {
		t.Fatalf("expected frequently clicked file to rank #1 over newer priority-dir file, got %+v", ranked)
	}

	// 3b. quoteWinArg escapes trailing backslashes on drive roots cleanly.
	if got := quoteWinArg(`C:\`); got != `"C:\\"` {
		t.Fatalf("quoteWinArg(C:\\) = %q; want %q", got, `"C:\\"`)
	}
	if got := quoteWinArg(`D:\mywork\envdock`); got != `"D:\mywork\envdock"` {
		t.Fatalf("quoteWinArg(normal) = %q", got)
	}

	// 4. ShellWatcher starts, toggles options, and stops cleanly without leaking/hanging.
	w := StartShellWatcher(true, true, nil)
	w.SetOptions(false, false)
	w.SetOptions(true, true)
	done := make(chan struct{})
	go func() {
		w.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ShellWatcher.Stop timed out")
	}

	// 5. ListExplorerFolders does not error or panic even if 0 Explorer windows are open.
	_ = ListExplorerFolders(0)
}

// TestLiveAcceptanceEndToEnd runs real-machine Win11 acceptance probes against
// production winsys functions when ENVDOCK_LIVE_ACCEPTANCE=1 is set.
func TestLiveAcceptanceEndToEnd(t *testing.T) {
	if os.Getenv("ENVDOCK_LIVE_ACCEPTANCE") != "1" {
		t.Skip("set ENVDOCK_LIVE_ACCEPTANCE=1 to run interactive Win11 live acceptance probes")
	}

	// 1. Installed app discovery & icon extraction latency.
	t0 := time.Now()
	apps, err := DiscoverInstalledApps()
	if err != nil {
		t.Fatalf("DiscoverInstalledApps: %v", err)
	}
	t.Logf("DiscoverInstalledApps: %d apps in %v", len(apps), time.Since(t0).Round(time.Millisecond))
	if len(apps) < 10 {
		t.Fatalf("expected >=10 discovered apps on Windows host, got %d", len(apps))
	}
	iconTargets := make(map[string]string, 12)
	for _, a := range apps {
		if len(iconTargets) >= 12 {
			break
		}
		if src := firstNonEmpty(a.IconTarget, a.Launch); src != "" {
			iconTargets[a.ID] = src
		}
	}
	t1 := time.Now()
	icons := ExtractShellIconsPNG(iconTargets, 48)
	t.Logf("ExtractShellIconsPNG: %d/%d icons in %v", len(icons), len(iconTargets), time.Since(t1).Round(time.Millisecond))

	// 2. Installed editors (including custom-drive apps) & Explorer folders.
	editors := DetectInstalledEditorsWithApps(apps)
	t.Logf("DetectInstalledEditorsWithApps: %d editors -> %+v", len(editors), editors)
	explorers := ListExplorerFolders(0)
	t.Logf("ListExplorerFolders: %d open folders -> %+v", len(explorers), explorers)

	// 3. Live Everything Pinyin + Priority/Exclusion + English non-blowup latencies.
	if st := DetectEverything(""); st.Available {
		rules := FileSearchRules{
			PriorityDirs: DefaultPriorityDirs(),
			ExcludeNoise: true,
		}
		for _, q := range []string{"zhoubao", "zb", "zhoub", "yinta", "zb docx", "docker", "chrome"} {
			ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
			qs := time.Now()
			res, err := QueryEverythingWithRules(ctx, q, 0, 25, "", rules)
			dur := time.Since(qs).Round(time.Millisecond)
			cancel()
			if err != nil {
				t.Fatalf("QueryEverythingWithRules(%q): %v", q, err)
			}
			first := ""
			if len(res.Items) > 0 {
				first = res.Items[0].Path
			}
			t.Logf("Everything(%-8q): total=%-6d items=%-2d time=%-6v top=%q", q, res.Total, len(res.Items), dur, first)
		}
	}

	// 4. Live Windows 11 Save File Dialog: InspectFileDialog + NavigateFileDialog + Save As filename preservation!
	comdlg32 := windows.NewLazySystemDLL("comdlg32.dll")
	pGetSaveFileNameW := comdlg32.NewProc("GetSaveFileNameW")
	type openFileNameW struct {
		lStructSize       uint32
		hwndOwner         uintptr
		hInstance         uintptr
		lpstrFilter       *uint16
		lpstrCustomFilter *uint16
		nMaxCustFilter    uint32
		nFilterIndex      uint32
		lpstrFile         *uint16
		nMaxFile          uint32
		lpstrFileTitle    *uint16
		nMaxFileTitle     uint32
		lpstrInitialDir   *uint16
		lpstrTitle        *uint16
		flags             uint32
		nFileOffset       uint16
		nFileExtension    uint16
		lpstrDefExt       *uint16
		lCustData         uintptr
		lpfnHook          uintptr
		lpTemplateName    *uint16
		pvReserved        uintptr
		dwReserved        uint32
		flagsEx           uint32
	}

	targetDir := t.TempDir()
	titleStr := "EnvDockProdSaveAcceptTest"
	titlePtr, _ := windows.UTF16PtrFromString(titleStr)
	initDir, _ := windows.UTF16PtrFromString(os.TempDir())
	dlgDone := make(chan struct{})
	go func() {
		defer close(dlgDone)
		runtime.LockOSThread()
		procOleInitialize.Call(0)
		defer procOleUninitialize.Call()
		var buf [1024]uint16
		copy(buf[:], windows.StringToUTF16("quarterly_report.pdf"))
		ofn := openFileNameW{
			lStructSize:     uint32(unsafe.Sizeof(openFileNameW{})),
			lpstrFile:       &buf[0],
			nMaxFile:        uint32(len(buf)),
			lpstrInitialDir: initDir,
			lpstrTitle:      titlePtr,
			flags:           0x00080000 | 0x00000008,
		}
		pGetSaveFileNameW.Call(uintptr(unsafe.Pointer(&ofn)))
	}()

	cls32770, _ := windows.UTF16PtrFromString("#32770")
	var dlgHwnd uintptr
	for dl := time.Now().Add(4 * time.Second); time.Now().Before(dl); time.Sleep(30 * time.Millisecond) {
		h, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(cls32770)), uintptr(unsafe.Pointer(titlePtr)))
		if h != 0 {
			dlgHwnd = h
			break
		}
	}
	if dlgHwnd == 0 {
		t.Fatal("live Save File Dialog did not appear")
	}
	defer func() {
		procPostMessageW.Call(dlgHwnd, 0x0010, 0, 0) // WM_CLOSE
		<-dlgDone
	}()

	var info FileDialogInfo
	var ok bool
	for dl := time.Now().Add(3 * time.Second); time.Now().Before(dl); time.Sleep(60 * time.Millisecond) {
		vis, _, _ := procIsWindowVisible.Call(dlgHwnd)
		if vis == 0 {
			continue
		}
		info, ok = InspectFileDialog(dlgHwnd)
		if ok && getFileDialogAddressText(dlgHwnd) != "" {
			break
		}
	}
	if !ok {
		t.Fatalf("production InspectFileDialog failed to detect real Win11 Save dialog 0x%x (edit=0x%x shellView=%v)", dlgHwnd, findFileDialogEdit(dlgHwnd), hasFileDialogShellView(dlgHwnd))
	}
	t.Logf("InspectFileDialog: title=%q rect=(%d,%d)-(%d,%d)", info.Title, info.RectLeft, info.RectTop, info.RectRight, info.RectBottom)

	if err := NavigateFileDialog(dlgHwnd, targetDir); err != nil {
		t.Fatalf("production NavigateFileDialog(dir): %v", err)
	}
	if alive, _, _ := procIsWindow.Call(dlgHwnd); alive == 0 {
		t.Fatal("Save File Dialog unexpectedly closed during folder navigation")
	}
	addrAfter := getFileDialogAddressText(dlgHwnd)
	edAfter := findFileDialogEdit(dlgHwnd)
	textAfter := getEditText(edAfter)
	t.Logf("After NavigateFileDialog(dir): addr=%q preservedFile=%q", addrAfter, textAfter)
	if !strings.Contains(strings.ToLower(addrAfter), strings.ToLower(filepath.Base(targetDir))) {
		t.Fatalf("dialog address %q did not navigate to %q", addrAfter, targetDir)
	}
	if !strings.Contains(textAfter, "quarterly_report") {
		t.Fatalf("Save As filename was not preserved: got %q", textAfter)
	}
}

func TestWaitOverlappedCloseCancelsImmediately(t *testing.T) {
	ioEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		t.Fatalf("CreateEvent ioEv: %v", err)
	}
	defer windows.CloseHandle(ioEv)

	closeEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		t.Fatalf("CreateEvent closeEv: %v", err)
	}
	defer windows.CloseHandle(closeEv)

	go func() {
		time.Sleep(25 * time.Millisecond)
		_ = windows.SetEvent(closeEv)
	}()

	start := time.Now()
	cancelled, timedOut, werr := waitOverlapped(ioEv, closeEv, windows.INFINITE)
	elapsed := time.Since(start)
	if werr != nil || !cancelled || timedOut {
		t.Fatalf("expected immediate cancellation, got cancelled=%v timedOut=%v err=%v", cancelled, timedOut, werr)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("expected fast cancel, took %v", elapsed)
	}
}

func TestDetectInstalledEditorsWithCustomDriveApps(t *testing.T) {
	dir := t.TempDir()
	fakeTrae := filepath.Join(dir, "Trae.exe")
	if err := os.WriteFile(fakeTrae, []byte("stub"), 0o600); err != nil {
		t.Fatalf("write fakeTrae: %v", err)
	}

	// Preserve and restore cache after test so other tests see real host state.
	editorsCacheMu.Lock()
	prevCached := editorsCached
	prevSeeded := editorsAppsSeeded
	prevList := editorsList
	editorsCached = false
	editorsAppsSeeded = false
	editorsList = nil
	editorsCacheMu.Unlock()
	defer func() {
		editorsCacheMu.Lock()
		editorsCached = prevCached
		editorsAppsSeeded = prevSeeded
		editorsList = prevList
		editorsCacheMu.Unlock()
	}()

	editors := DetectInstalledEditorsWithApps([]InstalledApp{
		{ID: "app-trae", Name: "Trae", TargetPath: fakeTrae, Launch: fakeTrae},
	})
	found := false
	for _, ed := range editors {
		if ed.ID == "trae" && strings.EqualFold(ed.Path, fakeTrae) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected custom-drive Trae editor %q in %+v", fakeTrae, editors)
	}
}

// TestLiveExplorerAndOpenDialogAcceptance exercises real Win11 File Explorer
// (ListExplorerFolders, ExplorerFolderForHWND, SelectItemInExplorer,
// NavigateExplorer), real Open File Dialog (GetOpenFileNameW), and safe COM
// MoveToRecycleBin when ENVDOCK_LIVE_ACCEPTANCE=1 is set.
func TestLiveExplorerAndOpenDialogAcceptance(t *testing.T) {
	if os.Getenv("ENVDOCK_LIVE_ACCEPTANCE") != "1" {
		t.Skip("set ENVDOCK_LIVE_ACCEPTANCE=1 to run interactive Win11 live acceptance probes")
	}

	// 1. Safe MoveToRecycleBin: refuse UNC and recycle a real temp file silently.
	if err := MoveToRecycleBin(`\\nonexistent-server\share\file.txt`); err == nil {
		t.Fatal("MoveToRecycleBin should reject UNC paths")
	}
	recycleDir := t.TempDir()
	recycleFile := filepath.Join(recycleDir, "envdock_live_recycle_probe.txt")
	if err := os.WriteFile(recycleFile, []byte("envdock recycle test"), 0o600); err != nil {
		t.Fatalf("write recycle probe: %v", err)
	}
	if err := MoveToRecycleBin(recycleFile); err != nil {
		t.Fatalf("MoveToRecycleBin(real file): %v", err)
	}
	if _, err := os.Stat(recycleFile); !os.IsNotExist(err) {
		t.Fatalf("expected recycled file to be gone, stat err=%v", err)
	}
	t.Logf("MoveToRecycleBin: safely recycled temp file and rejected UNC")

	// 2. Real File Explorer / Directory listing acceptance.
	// Note: If the host replaces explorer.exe with a 3rd-party file manager (e.g. Arke),
	// we verify ListDirectoryItems and skip launching a native CabinetWClass window.
	expRoot := t.TempDir()
	subDir := filepath.Join(expRoot, "SubFolder_Accept")
	if err := os.Mkdir(subDir, 0o755); err != nil {
		t.Fatalf("mkdir subDir: %v", err)
	}
	probeFile := filepath.Join(expRoot, "周报_验收测试.txt")
	if err := os.WriteFile(probeFile, []byte("hello"), 0o600); err != nil {
		t.Fatalf("write probeFile: %v", err)
	}

	items, err := ListDirectoryItems(expRoot, 100)
	if err != nil || len(items) != 2 || !items[0].IsDir {
		t.Fatalf("ListDirectoryItems unexpected: items=%+v err=%v", items, err)
	}
	t.Logf("ListDirectoryItems: %d items (dir first: %q, file: %q)", len(items), items[0].Name, items[1].Name)

	// If any native Windows File Explorer window is open on the host, verify ExplorerFolderForHWND.
	if openFolders := ListExplorerFolders(0); len(openFolders) > 0 {
		got := ExplorerFolderForHWND(openFolders[0].HWND)
		t.Logf("Open native Explorer(0x%x): ListExplorerFolders=%q ExplorerFolderForHWND=%q", openFolders[0].HWND, openFolders[0].Path, got)
	}

	// 3. Real Win11 Open File Dialog (GetOpenFileNameW): InspectFileDialog + NavigateFileDialog.
	comdlg32 := windows.NewLazySystemDLL("comdlg32.dll")
	pGetOpenFileNameW := comdlg32.NewProc("GetOpenFileNameW")
	type openFileNameW struct {
		lStructSize       uint32
		hwndOwner         uintptr
		hInstance         uintptr
		lpstrFilter       *uint16
		lpstrCustomFilter *uint16
		nMaxCustFilter    uint32
		nFilterIndex      uint32
		lpstrFile         *uint16
		nMaxFile          uint32
		lpstrFileTitle    *uint16
		nMaxFileTitle     uint32
		lpstrInitialDir   *uint16
		lpstrTitle        *uint16
		flags             uint32
		nFileOffset       uint16
		nFileExtension    uint16
		lpstrDefExt       *uint16
		lCustData         uintptr
		lpfnHook          uintptr
		lpTemplateName    *uint16
		pvReserved        uintptr
		dwReserved        uint32
		flagsEx           uint32
	}

	openTarget := t.TempDir()
	titlePtr, _ := windows.UTF16PtrFromString("EnvDockProdOpenAcceptTest")
	initDir, _ := windows.UTF16PtrFromString(os.TempDir())
	dlgDone := make(chan struct{})
	go func() {
		defer close(dlgDone)
		runtime.LockOSThread()
		procOleInitialize.Call(0)
		defer procOleUninitialize.Call()
		var buf [1024]uint16
		ofn := openFileNameW{
			lStructSize:     uint32(unsafe.Sizeof(openFileNameW{})),
			lpstrFile:       &buf[0],
			nMaxFile:        uint32(len(buf)),
			lpstrInitialDir: initDir,
			lpstrTitle:      titlePtr,
			flags:           0x00080000 | 0x00000008,
		}
		pGetOpenFileNameW.Call(uintptr(unsafe.Pointer(&ofn)))
	}()

	cls32770, _ := windows.UTF16PtrFromString("#32770")
	var openDlgHwnd uintptr
	for dl := time.Now().Add(4 * time.Second); time.Now().Before(dl); time.Sleep(30 * time.Millisecond) {
		h, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(cls32770)), uintptr(unsafe.Pointer(titlePtr)))
		if h != 0 {
			openDlgHwnd = h
			break
		}
	}
	if openDlgHwnd == 0 {
		t.Fatal("live Open File Dialog did not appear")
	}
	defer func() {
		procPostMessageW.Call(openDlgHwnd, 0x0010, 0, 0)
		<-dlgDone
		time.Sleep(150 * time.Millisecond) // allow Win11 ShellView to release folder watch handle before TempDir cleanup
	}()

	var openOK bool
	for dl := time.Now().Add(3 * time.Second); time.Now().Before(dl); time.Sleep(60 * time.Millisecond) {
		vis, _, _ := procIsWindowVisible.Call(openDlgHwnd)
		if vis == 0 {
			continue
		}
		if _, ok := InspectFileDialog(openDlgHwnd); ok && getFileDialogAddressText(openDlgHwnd) != "" {
			openOK = true
			break
		}
	}
	if !openOK {
		t.Fatalf("InspectFileDialog failed on real Win11 Open dialog 0x%x (edit=0x%x shellView=%v)", openDlgHwnd, findFileDialogEdit(openDlgHwnd), hasFileDialogShellView(openDlgHwnd))
	}
	if err := NavigateFileDialog(openDlgHwnd, openTarget); err != nil {
		t.Fatalf("NavigateFileDialog on Open dialog: %v", err)
	}
	if alive, _, _ := procIsWindow.Call(openDlgHwnd); alive == 0 {
		t.Fatal("Open File Dialog unexpectedly closed during folder navigation")
	}
	addrAfter := getFileDialogAddressText(openDlgHwnd)
	if !strings.Contains(strings.ToLower(addrAfter), strings.ToLower(filepath.Base(openTarget))) {
		t.Fatalf("Open dialog address %q did not navigate to %q", addrAfter, openTarget)
	}
	t.Logf("Real Win11 Open Dialog(0x%x): InspectFileDialog + NavigateFileDialog -> addr=%q", openDlgHwnd, addrAfter)
}

func TestResolveBreadcrumbSegmentsAndExtractDir(t *testing.T) {
	winDir := os.Getenv("WINDIR")
	if winDir == "" {
		winDir = `C:\Windows`
	}
	vol := filepath.VolumeName(winDir)
	sub := strings.TrimPrefix(winDir, vol+`\`)
	got := resolveBreadcrumbSegments([]string{vol, sub})
	if !strings.EqualFold(got, filepath.Clean(winDir)) {
		t.Fatalf("resolveBreadcrumbSegments(%q, %q) = %q, want %q", vol, sub, got, winDir)
	}
	if gotTC := extractExistingDirFromText(winDir + `\*.*`); !strings.EqualFold(gotTC, filepath.Clean(winDir)) {
		t.Fatalf("extractExistingDirFromText TC = %q, want %q", gotTC, winDir)
	}
	if gotTitle := extractExistingDirFromText("FileMgr - " + winDir); !strings.EqualFold(gotTitle, filepath.Clean(winDir)) {
		t.Fatalf("extractExistingDirFromText title = %q, want %q", gotTitle, winDir)
	}
}

func TestMultiFileNormalizeAndDropPayload(t *testing.T) {
	d1 := t.TempDir()
	d2 := t.TempDir()
	f1 := filepath.Join(d1, "alpha.txt")
	f2 := filepath.Join(d2, "beta.txt")
	if err := os.WriteFile(f1, []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f2, []byte("b"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := normalizeExistingLocalPaths([]string{f1, f2, f1}, 50)
	if err != nil || len(got) != 2 {
		t.Fatalf("normalizeExistingLocalPaths = %v, err=%v", got, err)
	}
	payload := buildDropFilesPayload(got...)
	if len(payload) <= 24 {
		t.Fatalf("unexpected short DROPFILES payload: %d", len(payload))
	}
}

// TestLiveArkeAndMultiFileAcceptance verifies real ArkeWindow UIA path & focus
// detection plus multi-directory Shell IDataObject and atomic batch Recycle Bin
// on this Win11 host when ENVDOCK_LIVE_ACCEPTANCE=1 is set.
func TestLiveArkeAndMultiFileAcceptance(t *testing.T) {
	if os.Getenv("ENVDOCK_LIVE_ACCEPTANCE") != "1" {
		t.Skip("set ENVDOCK_LIVE_ACCEPTANCE=1 to run interactive Win11 live acceptance probes")
	}

	// 1. Cross-directory multi-file Shell IDataObject + atomic batch MoveFilesToRecycleBin.
	d1 := t.TempDir()
	d2 := t.TempDir()
	f1 := filepath.Join(d1, "envdock_multi_1.txt")
	f2 := filepath.Join(d2, "envdock_multi_2.txt")
	if err := os.WriteFile(f1, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f2, []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}

	objErrCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		r1, _, _ := procOleInitialize.Call(0)
		if int32(r1) >= 0 {
			defer procOleUninitialize.Call()
		}
		dataObj, err := createShellFilesDataObject([]string{f1, f2})
		if err != nil {
			objErrCh <- err
			return
		}
		_ = attachShellDragImage(dataObj, f1)
		comRelease(unsafe.Pointer(dataObj))
		objErrCh <- nil
	}()
	if err := <-objErrCh; err != nil {
		t.Fatalf("createShellFilesDataObject(cross-dir): %v", err)
	}
	t.Logf("Cross-directory multi-file Shell IDataObject + drag preview image: OK")

	if err := MoveFilesToRecycleBin([]string{f1, f2}); err != nil {
		t.Fatalf("MoveFilesToRecycleBin: %v", err)
	}
	if _, err := os.Stat(f1); !os.IsNotExist(err) {
		t.Fatalf("expected f1 recycled, stat err=%v", err)
	}
	if _, err := os.Stat(f2); !os.IsNotExist(err) {
		t.Fatalf("expected f2 recycled, stat err=%v", err)
	}
	t.Logf("Atomic batch MoveFilesToRecycleBin (2 cross-dir files): OK")

	// 2. Real Arke third-party file manager UIA resolution (if Arke is installed).
	arkeExe := `D:\Arke\arke.exe`
	if _, err := os.Stat(arkeExe); err == nil {
		target := `C:\Windows\Temp`
		if err := exec.Command(arkeExe, target).Start(); err != nil {
			t.Fatalf("launch Arke: %v", err)
		}
		var arkeHwnd uintptr
		for dl := time.Now().Add(5 * time.Second); time.Now().Before(dl); time.Sleep(180 * time.Millisecond) {
			for _, f := range ListExplorerFolders(0) {
				if strings.EqualFold(filepath.Clean(f.Path), filepath.Clean(target)) {
					arkeHwnd = f.HWND
					break
				}
			}
			if arkeHwnd != 0 {
				break
			}
		}
		if arkeHwnd == 0 {
			t.Fatalf("ArkeWindow for %q was not detected by ListExplorerFolders", target)
		}
		defer func() {
			_, _, _ = procPostMessageW.Call(arkeHwnd, 0x0010, 0, 0) // WM_CLOSE
		}()
		gotDir := ExplorerFolderForHWND(arkeHwnd)
		if !strings.EqualFold(filepath.Clean(gotDir), filepath.Clean(target)) {
			t.Fatalf("ExplorerFolderForHWND(Arke 0x%x) = %q, want %q", arkeHwnd, gotDir, target)
		}
		editable := IsThirdPartyFMFocusEditable(arkeHwnd)
		t.Logf("Real ArkeWindow(0x%x): ListExplorerFolders + ExplorerFolderForHWND=%q focusEditable=%v -> OK", arkeHwnd, gotDir, editable)
	}
}

// TestLiveDialogDockGeometryAndAutoSync exercises the full end-to-end Win11
// dialog bottom-dock + drag-follow (EVENT_OBJECT_LOCATIONCHANGE) + Arke
// click-to-sync (Dialog -> Arke -> Dialog auto-navigation) + destroy hide flow
// when ENVDOCK_LIVE_ACCEPTANCE=1 is set.
func TestLiveDialogDockGeometryAndAutoSync(t *testing.T) {
	if os.Getenv("ENVDOCK_LIVE_ACCEPTANCE") != "1" {
		t.Skip("set ENVDOCK_LIVE_ACCEPTANCE=1 to run interactive Win11 live acceptance probes")
	}

	eventsCh := make(chan ShellEvent, 64)
	watcher := StartShellWatcher(true, true, func(ev ShellEvent) {
		select {
		case eventsCh <- ev:
		default:
		}
	})
	defer watcher.Stop()

	// 1. Spawn a real Win11 Open File Dialog in a SEPARATE process (so pid != ownPID,
	// matching real-world apps like Chrome/Notepad/WeChat/Cursor).
	pMoveWindow := user32DLL.NewProc("MoveWindow")
	const dlgTitle = "EnvDockDialogDockLiveTest"
	titlePtr, _ := windows.UTF16PtrFromString(dlgTitle)
	dlgCmd := exec.Command(
		"pwsh", "-NoProfile", "-STA", "-Command",
		`Add-Type -AssemblyName System.Windows.Forms; $d = New-Object System.Windows.Forms.OpenFileDialog; $d.Title = '`+dlgTitle+`'; $d.InitialDirectory = $env:TEMP; [void]$d.ShowDialog()`,
	)
	if err := dlgCmd.Start(); err != nil {
		t.Fatalf("spawn external OpenFileDialog process: %v", err)
	}
	dlgDone := make(chan struct{})
	go func() {
		defer close(dlgDone)
		_ = dlgCmd.Wait()
	}()

	cls32770, _ := windows.UTF16PtrFromString("#32770")
	var dlgHwnd uintptr
	for dl := time.Now().Add(6 * time.Second); time.Now().Before(dl); time.Sleep(40 * time.Millisecond) {
		h, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(cls32770)), uintptr(unsafe.Pointer(titlePtr)))
		if h != 0 {
			dlgHwnd = h
			break
		}
	}
	if dlgHwnd == 0 {
		_ = dlgCmd.Process.Kill()
		<-dlgDone
		t.Fatal("external live Open File Dialog did not appear")
	}
	closed := false
	closeDlg := func() {
		if closed {
			return
		}
		closed = true
		procPostMessageW.Call(dlgHwnd, 0x0010, 0, 0)
		select {
		case <-dlgDone:
		case <-time.After(2 * time.Second):
			_ = dlgCmd.Process.Kill()
			<-dlgDone
		}
	}
	defer closeDlg()

	waitForEvent := func(want ShellEventKind, timeout time.Duration) (ShellEvent, bool) {
		dl := time.After(timeout)
		for {
			select {
			case ev := <-eventsCh:
				if ev.Kind == want && (ev.TargetHWND == 0 || ev.TargetHWND == dlgHwnd) {
					return ev, true
				}
			case <-dl:
				return ShellEvent{}, false
			}
		}
	}

	// Wait for visible dialog and confirm ShellEventDialogActive fired.
	for dl := time.Now().Add(3 * time.Second); time.Now().Before(dl); time.Sleep(50 * time.Millisecond) {
		vis, _, _ := procIsWindowVisible.Call(dlgHwnd)
		if vis != 0 && getFileDialogAddressText(dlgHwnd) != "" {
			break
		}
	}
	_, _, _ = procSetForegroundWin2.Call(dlgHwnd)
	evActive, ok := waitForEvent(ShellEventDialogActive, 3*time.Second)
	if !ok {
		t.Fatalf("ShellWatcher did not emit ShellEventDialogActive for live Open dialog (fg=0x%x docked=0x%x)", ForegroundWindow(), watcher.dockedDialogHWND.Load())
	}
	info1, ok := InspectFileDialog(dlgHwnd)
	if !ok {
		t.Fatal("InspectFileDialog failed on active live Open dialog")
	}
	var rawRc winRect
	procGetWindowRect.Call(dlgHwnd, uintptr(unsafe.Pointer(&rawRc)))
	t.Logf("Dialog active(0x%x): DWM_frame=(%d,%d)-(%d,%d) raw_GetWindowRect=(%d,%d)-(%d,%d) autoSync=%q",
		evActive.TargetHWND, info1.RectLeft, info1.RectTop, info1.RectRight, info1.RectBottom,
		rawRc.left, rawRc.top, rawRc.right, rawRc.bottom, evActive.AutoSyncDir)

	// 2. Move the dialog and verify ShellEventDialogMoved fires with updated DWM bounds.
	newW := rawRc.right - rawRc.left
	newH := rawRc.bottom - rawRc.top
	_, _, _ = pMoveWindow.Call(dlgHwnd, uintptr(rawRc.left+80), uintptr(rawRc.top+60), uintptr(newW), uintptr(newH), 1)
	if _, ok := waitForEvent(ShellEventDialogMoved, 2*time.Second); !ok {
		t.Fatal("ShellWatcher did not emit ShellEventDialogMoved after MoveWindow")
	}
	time.Sleep(90 * time.Millisecond)
	info2, ok := InspectFileDialog(dlgHwnd)
	if !ok || info2.RectLeft-info1.RectLeft < 60 || info2.RectTop-info1.RectTop < 40 {
		t.Fatalf("DWM bounds did not track dialog move: before=(%d,%d) after=(%d,%d)", info1.RectLeft, info1.RectTop, info2.RectLeft, info2.RectTop)
	}
	t.Logf("Dialog move-follow: shifted by dx=%d dy=%d -> OK", info2.RectLeft-info1.RectLeft, info2.RectTop-info1.RectTop)

	// 3. Switch to real Arke on C:\Windows\Temp, then return to dialog -> verify AutoSyncDir!
	arkeExe := `D:\Arke\arke.exe`
	if _, err := os.Stat(arkeExe); err == nil {
		syncTarget := `C:\Windows\Temp`
		if err := exec.Command(arkeExe, syncTarget).Start(); err != nil {
			t.Fatalf("launch Arke: %v", err)
		}
		var arkeHwnd uintptr
		for dl := time.Now().Add(5 * time.Second); time.Now().Before(dl); time.Sleep(150 * time.Millisecond) {
			for _, f := range ListExplorerFolders(0) {
				if strings.EqualFold(filepath.Clean(f.Path), filepath.Clean(syncTarget)) {
					arkeHwnd = f.HWND
					break
				}
			}
			if arkeHwnd != 0 {
				break
			}
		}
		if arkeHwnd == 0 {
			t.Fatalf("ArkeWindow for %q did not appear", syncTarget)
		}
		defer procPostMessageW.Call(arkeHwnd, 0x0010, 0, 0)

		// Activate Arke -> should emit ShellEventDialogInactive and record syncCandidateFMHWND.
		_, _, _ = procSetForegroundWin2.Call(arkeHwnd)
		if _, ok := waitForEvent(ShellEventDialogInactive, 2*time.Second); !ok {
			t.Fatal("expected ShellEventDialogInactive when switching from dialog to Arke")
		}
		time.Sleep(120 * time.Millisecond)

		// Minimize Arke and bring dlgHwnd back to foreground (via AttachThreadInput so
		// Windows foreground lockout never blocks the automated test harness).
		pShowWindow := user32DLL.NewProc("ShowWindow")
		pAttachThreadInput := user32DLL.NewProc("AttachThreadInput")
		_, _, _ = pShowWindow.Call(arkeHwnd, 6) // SW_MINIMIZE
		time.Sleep(80 * time.Millisecond)
		curFg := ForegroundWindow()
		var dummyPID uint32
		fgTID, _, _ := procGetWindowThreadPID.Call(curFg, uintptr(unsafe.Pointer(&dummyPID)))
		curTID := uintptr(windows.GetCurrentThreadId())
		if fgTID != 0 && fgTID != curTID {
			_, _, _ = pAttachThreadInput.Call(curTID, fgTID, 1)
		}
		_, _, _ = pShowWindow.Call(dlgHwnd, 9) // SW_RESTORE
		_, _, _ = procSetForegroundWin2.Call(dlgHwnd)
		if fgTID != 0 && fgTID != curTID {
			_, _, _ = pAttachThreadInput.Call(curTID, fgTID, 0)
		}
		evSync, ok := waitForEvent(ShellEventDialogActive, 3*time.Second)
		if !ok {
			fg := ForegroundWindow()
			t.Fatalf("expected ShellEventDialogActive when returning to dialog from Arke (dlg=0x%x arke=0x%x fg=0x%x fgCls=%q fgTitle=%q docked=0x%x syncCand=0x%x)",
				dlgHwnd, arkeHwnd, fg, windowClassName(fg), windowText(fg), watcher.dockedDialogHWND.Load(), watcher.syncCandidateFMHWND.Load())
		}
		if !strings.EqualFold(filepath.Clean(evSync.AutoSyncDir), filepath.Clean(syncTarget)) {
			t.Fatalf("expected AutoSyncDir=%q, got %q", syncTarget, evSync.AutoSyncDir)
		}
		if err := NavigateFileDialog(dlgHwnd, evSync.AutoSyncDir); err != nil {
			t.Fatalf("NavigateFileDialog(AutoSyncDir): %v", err)
		}
		addr := FileDialogCurrentDir(dlgHwnd)
		if !strings.EqualFold(filepath.Clean(addr), filepath.Clean(syncTarget)) {
			t.Fatalf("dialog did not auto-sync to %q, current=%q", syncTarget, addr)
		}
		t.Logf("Arke -> Dialog Auto-Sync end-to-end: AutoSyncDir=%q -> navigated dialog to %q -> OK", evSync.AutoSyncDir, addr)
	}

	// 4. Close the Open dialog and verify ShellEventDialogInactive fires on destroy.
	closeDlg()
	if _, ok := waitForEvent(ShellEventDialogInactive, 2*time.Second); !ok {
		t.Fatal("expected ShellEventDialogInactive when closing Open dialog")
	}
	t.Logf("Dialog destroy -> ShellEventDialogInactive -> OK")
}

func TestIsDoubleCtrlHotkey(t *testing.T) {
	for _, yes := range []string{"Double+Ctrl", "double+ctrl", "Ctrl+Ctrl", "Control+Control", "双击 Ctrl", "双击ctrl"} {
		if !IsDoubleCtrlHotkey(yes) {
			t.Fatalf("IsDoubleCtrlHotkey(%q) = false, want true", yes)
		}
	}
	for _, no := range []string{"", "Alt+Space", "Ctrl+C", "Ctrl+Alt+D"} {
		if IsDoubleCtrlHotkey(no) {
			t.Fatalf("IsDoubleCtrlHotkey(%q) = true, want false", no)
		}
	}
}

func TestDoubleCtrlDetector(t *testing.T) {
	t.Run("clean left ctrl double tap fires on second keyup", func(t *testing.T) {
		var d doubleCtrlDetector
		if d.onKey(true, vkLControl, 1000, false) {
			t.Fatal("unexpected fire on first down")
		}
		if d.onKey(false, vkLControl, 1070, false) {
			t.Fatal("unexpected fire on first up")
		}
		if d.onKey(true, vkLControl, 1220, false) {
			t.Fatal("unexpected fire on second down")
		}
		if !d.onKey(false, vkLControl, 1290, false) {
			t.Fatal("expected double-ctrl fire on second up")
		}
		// Immediate third tap within cooldown must NOT fire again.
		if d.onKey(true, vkLControl, 1380, false) || d.onKey(false, vkLControl, 1440, false) {
			t.Fatal("triple-tap within cooldown should not double-fire")
		}
	})

	t.Run("clean right ctrl double tap fires", func(t *testing.T) {
		var d doubleCtrlDetector
		d.onKey(true, vkRControl, 500, false)
		d.onKey(false, vkRControl, 560, false)
		d.onKey(true, vkRControl, 700, false)
		if !d.onKey(false, vkRControl, 760, false) {
			t.Fatal("expected right ctrl double tap to fire")
		}
	})

	t.Run("fast Ctrl+C then Ctrl+V never fires", func(t *testing.T) {
		var d doubleCtrlDetector
		d.onKey(true, vkLControl, 100, false)
		d.onKey(true, 'C', 120, false)
		d.onKey(false, 'C', 140, false)
		d.onKey(false, vkLControl, 160, false)
		d.onKey(true, vkLControl, 220, false)
		d.onKey(true, 'V', 240, false)
		d.onKey(false, 'V', 260, false)
		if d.onKey(false, vkLControl, 280, false) {
			t.Fatal("Ctrl+C followed by Ctrl+V must not trigger double-ctrl")
		}
	})

	t.Run("intervening letter cancels first tap", func(t *testing.T) {
		var d doubleCtrlDetector
		d.onKey(true, vkLControl, 100, false)
		d.onKey(false, vkLControl, 150, false)
		d.onKey(true, 'A', 200, false)
		d.onKey(false, 'A', 220, false)
		d.onKey(true, vkLControl, 260, false)
		if d.onKey(false, vkLControl, 310, false) {
			t.Fatal("Ctrl, A, Ctrl must not trigger double-ctrl")
		}
	})

	t.Run("long hold with key auto-repeat never fires", func(t *testing.T) {
		var d doubleCtrlDetector
		d.onKey(true, vkLControl, 100, false)
		d.onKey(true, vkLControl, 350, false) // auto-repeat
		d.onKey(true, vkLControl, 500, false) // auto-repeat
		d.onKey(false, vkLControl, 550, false)
		d.onKey(true, vkLControl, 620, false)
		if d.onKey(false, vkLControl, 680, false) {
			t.Fatal("long hold followed by tap must not trigger double-ctrl")
		}
	})

	t.Run("slow gap resets and third tap completes pair", func(t *testing.T) {
		var d doubleCtrlDetector
		d.onKey(true, vkLControl, 100, false)
		d.onKey(false, vkLControl, 150, false)
		// Gap 500ms > 380ms: starts a fresh tap 1
		d.onKey(true, vkLControl, 650, false)
		if d.onKey(false, vkLControl, 700, false) {
			t.Fatal("gap > 380ms should not fire")
		}
		// Next tap within 150ms completes the pair
		d.onKey(true, vkLControl, 850, false)
		if !d.onKey(false, vkLControl, 910, false) {
			t.Fatal("expected fire after fresh pair")
		}
	})

	t.Run("simultaneous L+R ctrl and otherDown (AltGr/Ctrl+Click) never fire", func(t *testing.T) {
		var d doubleCtrlDetector
		d.onKey(true, vkLControl, 100, false)
		d.onKey(true, vkRControl, 120, false)
		d.onKey(false, vkRControl, 140, false)
		d.onKey(false, vkLControl, 160, false)
		d.onKey(true, vkLControl, 220, false)
		if d.onKey(false, vkLControl, 260, false) {
			t.Fatal("simultaneous L+R ctrl must not count as tap 1")
		}

		d.reset()
		d.onKey(true, vkLControl, 1000, true) // Alt/Shift/Mouse held
		d.onKey(false, vkLControl, 1050, false)
		d.onKey(true, vkLControl, 1150, false)
		if d.onKey(false, vkLControl, 1200, false) {
			t.Fatal("tainted ctrl tap with otherDown must not trigger")
		}
	})

	t.Run("uint32 tick wraparound fires cleanly", func(t *testing.T) {
		var d doubleCtrlDetector
		d.onKey(true, vkLControl, 0xFFFFFF90, false)
		d.onKey(false, vkLControl, 0xFFFFFFC0, false)
		d.onKey(true, vkLControl, 0x00000030, false)
		if !d.onKey(false, vkLControl, 0x00000070, false) {
			t.Fatal("expected double-ctrl across uint32 wraparound to fire")
		}
	})
}

func TestForceForegroundWindow(t *testing.T) {
	if sz := unsafe.Sizeof(winKeybdInput{}); sz != 40 {
		t.Fatalf("sizeof(winKeybdInput) = %d, want 40", sz)
	}
	if ForceForegroundWindow(0) {
		t.Fatal("ForceForegroundWindow(0) should return false")
	}

	origFg := ForegroundWindow()
	defer func() {
		if origFg != 0 {
			_ = ForceForegroundWindow(origFg)
		}
	}()

	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		clsName, _ := windows.UTF16PtrFromString("STATIC")
		title, _ := windows.UTF16PtrFromString("EnvDockFocusTestWindow")
		hInst, _, _ := procGetModuleHandleW.Call(0)
		const (
			wsPopup         = 0x80000000
			wsExTopmost     = 0x00000008
			wsExToolWindow  = 0x00000080
			swShowNoAct     = 4
		)
		hwnd, _, callErr := procCreateWindowExW.Call(
			wsExTopmost|wsExToolWindow,
			uintptr(unsafe.Pointer(clsName)),
			uintptr(unsafe.Pointer(title)),
			wsPopup,
			20, 20, 120, 40,
			0, 0, hInst, 0,
		)
		if hwnd == 0 {
			done <- callErr
			return
		}
		defer procDestroyWindow.Call(hwnd)

		// Show without activating (reproduces foreground-locked visible topmost bar).
		_, _, _ = procShowWindowWin.Call(hwnd, swShowNoAct)
		var m winMsg
		for {
			r, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, pmRemove)
			if r == 0 {
				break
			}
			_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
		if !ForceForegroundWindow(hwnd) {
			done <- errors.New("ForceForegroundWindow returned false")
			return
		}
		if cur := ForegroundWindow(); cur != hwnd {
			done <- fmt.Errorf("ForegroundWindow = 0x%x, want 0x%x", cur, hwnd)
			return
		}
		done <- nil
	}()

	if err := <-done; err != nil {
		t.Fatalf("ForceForegroundWindow live check failed: %v", err)
	}
}

func TestDropSourceAllowsFinalHoverMoveBeforeDrop(t *testing.T) {
	// Verify QueryContinueDrag allows initial entry + final WM_MOUSEMOVE
	// (with primaryMK set) to update IDropTarget at release coordinates before
	// WM_LBUTTONUP (primaryMK cleared) triggers DRAGDROP_S_DROP.
	src := &goDropSource{
		vtbl:      ensureDropSourceVtbl(),
		refCount:  1,
		primaryVK: 0xFE, // unassigned virtual key (always physically UP)
		primaryMK: mkLButton,
	}
	var pinner runtime.Pinner
	pinner.Pin(src.vtbl)
	pinner.Pin(src)
	defer pinner.Unpin()
	unregister := registerDropSource(src)
	defer unregister()

	callQ := func(esc uintptr, keyState uintptr) int32 {
		r1, _, _ := syscall.SyscallN(src.vtbl.queryContinueDrag, uintptr(unsafe.Pointer(src)), esc, keyState)
		return int32(r1)
	}

	// 1st call (entry): always S_OK so OLE initializes drop target.
	if hr := callQ(0, 0); hr != 0 {
		t.Fatalf("entry QueryContinueDrag = 0x%x, want S_OK", uint32(hr))
	}
	// 2nd call (final WM_MOUSEMOVE with MK_LBUTTON): S_OK so target gets DragEnter/DragOver.
	if hr := callQ(0, uintptr(mkLButton)); hr != 0 {
		t.Fatalf("final move QueryContinueDrag = 0x%x, want S_OK", uint32(hr))
	}
	// 3rd call (WM_LBUTTONUP with keyState=0): DRAGDROP_S_DROP.
	if hr := callQ(0, 0); hr != dragDropSDrop {
		t.Fatalf("button-up QueryContinueDrag = 0x%x, want DRAGDROP_S_DROP (0x%x)", uint32(hr), uint32(dragDropSDrop))
	}
	// Escape always cancels immediately.
	if hr := callQ(1, uintptr(mkLButton)); hr != dragDropSCancel {
		t.Fatalf("escape QueryContinueDrag = 0x%x, want DRAGDROP_S_CANCEL (0x%x)", uint32(hr), uint32(dragDropSCancel))
	}
}

func TestPrintableSearchRuneForExplorer(t *testing.T) {
	cases := []struct {
		vk    uint32
		shift bool
		want  rune
		ok    bool
	}{
		{'A', false, 'a', true},
		{'A', true, 'A', true},
		{'5', false, '5', true},
		{'8', true, '*', true},
		{vkNumpad0, false, '0', true},
		{vkNumpad9, false, '9', true},
		{vkDecimal, false, '.', true},
		{vkMultiply, false, '*', true},
		{vkOemPeriod, false, '.', true},
		{vkOemMinus, false, '-', true},
		{vkOemMinus, true, '_', true},
		{vkEscape, false, 0, false},
		{vkReturnKey, false, 0, false},
		{0x20, false, 0, false}, // Space must not trigger
	}
	for _, tc := range cases {
		got, ok := printableSearchRune(tc.vk, tc.shift)
		if ok != tc.ok || got != tc.want {
			t.Errorf("printableSearchRune(0x%x, shift=%v) = (%q, %v); want (%q, %v)", tc.vk, tc.shift, got, ok, tc.want, tc.ok)
		}
	}
}
