package winsys

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// ExplorerFolder describes an open File Explorer window or tab.
type ExplorerFolder struct {
	HWND      uintptr `json:"hwnd"`
	TabHWND   uintptr `json:"tabHwnd,omitempty"`
	Path      string  `json:"path"`
	Name      string  `json:"name"`
	ActiveTab bool    `json:"activeTab"`
}

// FileDialogInfo describes a detected Windows Open/Save file dialog (#32770).
type FileDialogInfo struct {
	HWND       uintptr `json:"hwnd"`
	Title      string  `json:"title"`
	RectLeft   int32   `json:"left"`
	RectTop    int32   `json:"top"`
	RectRight  int32   `json:"right"`
	RectBottom int32   `json:"bottom"`
}

// WindowRect describes a Win32 window's screen bounding rectangle.
type WindowRect struct {
	Left   int32 `json:"left"`
	Top    int32 `json:"top"`
	Right  int32 `json:"right"`
	Bottom int32 `json:"bottom"`
}

// MonitorPhysInfo describes a display monitor's physical pixel geometry.
type MonitorPhysInfo struct {
	MonitorRect WindowRect
	WorkRect    WindowRect
	IsPrimary   bool
}

// DirectoryItem represents a direct child entry of a local directory for
// Explorer Find-as-you-type filtering.
type DirectoryItem struct {
	Name       string `json:"name"`
	Dir        string `json:"dir"`
	Path       string `json:"path"`
	IsDir      bool   `json:"isDir"`
	Size       int64  `json:"size"`
	ModifiedAt int64  `json:"modifiedAt,omitempty"`
}

var (
	dwmapiDLL                = windows.NewLazySystemDLL("dwmapi.dll")
	procDwmGetWindowAttr     = dwmapiDLL.NewProc("DwmGetWindowAttribute")
	procDwmSetWindowAttr     = dwmapiDLL.NewProc("DwmSetWindowAttribute")
	procSetWindowPosWin      = user32DLL.NewProc("SetWindowPos")
	procSHGetPathFromIDListW = shell32DLL.NewProc("SHGetPathFromIDListW")
	procGetAncestor          = user32DLL.NewProc("GetAncestor")
	procIsWindow             = user32DLL.NewProc("IsWindow")
	procIsWindowVisible      = user32DLL.NewProc("IsWindowVisible")
	procGetWindowRect        = user32DLL.NewProc("GetWindowRect")
	procGetClassNameW        = user32DLL.NewProc("GetClassNameW")
	procGetWindowTextW       = user32DLL.NewProc("GetWindowTextW")
	procGetDlgItem           = user32DLL.NewProc("GetDlgItem")
	procGetDlgCtrlID         = user32DLL.NewProc("GetDlgCtrlID")
	procGetParent            = user32DLL.NewProc("GetParent")
	procFindWindowExW        = user32DLL.NewProc("FindWindowExW")
	procEnumChildWindows     = user32DLL.NewProc("EnumChildWindows")
	procSendMessageW         = user32DLL.NewProc("SendMessageW")
	procGetForegroundWindow  = user32DLL.NewProc("GetForegroundWindow")
	procGetWindowThreadPID   = user32DLL.NewProc("GetWindowThreadProcessId")
	procMonitorFromRect      = user32DLL.NewProc("MonitorFromRect")
	procGetMonitorInfoW      = user32DLL.NewProc("GetMonitorInfoW")
	procILFindLastID         = shell32DLL.NewProc("ILFindLastID")
)

const (
	dwmwaExtendedFrameBounds    = 9
	dwmwaUseImmersiveDarkMode19 = 19
	dwmwaUseImmersiveDarkMode20 = 20
	swpFrameChanged             = 0x0020
	swpNoMove                   = 0x0002
	swpNoSize                   = 0x0001
	swpNoZOrder                 = 0x0004
	swpNoActivate               = 0x0010
	gaRoot                      = 2
	sbspSameBrowser    = 0x0001
	sbspAbsolute       = 0x0000
	svsiSelect         = 0x00000001
	svsiDeselectOthers = 0x00000004
	svsiEnsureVisible  = 0x00000008
	svsiFocused        = 0x00000010
	wmGetText          = 0x000D
	wmGetTextLength    = 0x000E
	wmSetText          = 0x000C
	wmCommand          = 0x0111
	enChange           = 0x0300
	cbnEditChange      = 5
	wmChar             = 0x0102
	vkReturn           = 0x0D
	emSetSel           = 0x00B1
	idOK               = 1
)

var (
	iidIFolderView     = windows.GUID{Data1: 0xCDE725B0, Data2: 0xCCC9, Data3: 0x4519, Data4: [8]byte{0x91, 0x7E, 0x32, 0x5D, 0x72, 0xFA, 0xB4, 0xCE}}
	iidIPersistFolder2 = windows.GUID{Data1: 0x1AC3D9F0, Data2: 0x175C, Data3: 0x11D1, Data4: [8]byte{0x95, 0xBE, 0x00, 0x60, 0x97, 0x97, 0xEA, 0x4F}}
)

type iFolderViewVtbl struct {
	iUnknownVtbl
	getCurrentViewMode uintptr
	setCurrentViewMode uintptr
	getFolder          uintptr
}

type iFolderView struct{ vtbl *iFolderViewVtbl }

type iPersistFolder2Vtbl struct {
	iUnknownVtbl
	getClassID   uintptr
	initialize   uintptr
	getCurFolder uintptr
}

type iPersistFolder2 struct{ vtbl *iPersistFolder2Vtbl }

func windowClassName(hwnd uintptr) string {
	if hwnd == 0 {
		return ""
	}
	var buf [128]uint16
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

func windowText(hwnd uintptr) string {
	if hwnd == 0 {
		return ""
	}
	var buf [256]uint16
	n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

func getWindowRectWin(hwnd uintptr) (WindowRect, bool) {
	var rc winRect
	// Prefer DWMWA_EXTENDED_FRAME_BOUNDS so invisible Win10/11 DWM shadow borders
	// (~7-11px at 150% DPI) never skew horizontal centering or vertical docking gaps.
	r1, _, _ := procDwmGetWindowAttr.Call(
		hwnd,
		dwmwaExtendedFrameBounds,
		uintptr(unsafe.Pointer(&rc)),
		unsafe.Sizeof(rc),
	)
	if int32(r1) >= 0 && rc.right > rc.left && rc.bottom > rc.top {
		return WindowRect{Left: rc.left, Top: rc.top, Right: rc.right, Bottom: rc.bottom}, true
	}
	ok, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
	if ok == 0 {
		return WindowRect{}, false
	}
	return WindowRect{Left: rc.left, Top: rc.top, Right: rc.right, Bottom: rc.bottom}, true
}

func pidlToPath(pidl uintptr) string {
	if pidl == 0 {
		return ""
	}
	var buf [windows.MAX_LONG_PATH]uint16
	ok, _, _ := procSHGetPathFromIDListW.Call(pidl, uintptr(unsafe.Pointer(&buf[0])))
	if ok == 0 {
		return ""
	}
	return filepath.Clean(windows.UTF16ToString(buf[:]))
}

type shellBrowserEntry struct {
	rootHWND  uintptr
	tabHWND   uintptr
	activeTab bool
	path      string
	browser   *iShellBrowser
	view      *iShellView
}

// withExplorerBrowsers enumerates open File Explorer windows and Windows 11
// tabs via COM IShellWindows, calling fn on a locked COM STA thread.
func withExplorerBrowsers(fn func(entries []shellBrowserEntry) error) error {
	errCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		r1, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded|coinitDisableOLE1DDE)
		hrInit := int32(r1)
		if hrInit < 0 && hrInit != rpcEChangedMode {
			errCh <- formatHRESULT("CoInitializeEx", hrInit)
			return
		}
		if hrInit >= 0 {
			defer procCoUninitialize.Call()
		}

		var swPtr unsafe.Pointer
		r1, _, _ = procCoCreateInstance.Call(
			uintptr(unsafe.Pointer(&clsidShellWindows)),
			0,
			clsctxLocalServer,
			uintptr(unsafe.Pointer(&iidIShellWindows)),
			uintptr(unsafe.Pointer(&swPtr)),
		)
		if int32(r1) < 0 || swPtr == nil {
			errCh <- formatHRESULT("CoCreateInstance(ShellWindows)", int32(r1))
			return
		}
		defer comRelease(swPtr)
		sw := (*iShellWindows)(swPtr)

		var count int32
		r1, _, _ = syscall.SyscallN(sw.vtbl.getCount, uintptr(swPtr), uintptr(unsafe.Pointer(&count)))
		if int32(r1) < 0 || count <= 0 {
			errCh <- fn(nil)
			return
		}
		if count > 128 {
			count = 128
		}

		entries := make([]shellBrowserEntry, 0, int(count))
		var cleanup []unsafe.Pointer
		defer func() {
			for i := len(cleanup) - 1; i >= 0; i-- {
				comRelease(cleanup[i])
			}
		}()

		for i := int32(0); i < count; i++ {
			idxVar := comVariant{vt: vtI4, val: uintptr(uint32(i))}
			var dispPtr unsafe.Pointer
			r1, _, _ = syscall.SyscallN(
				sw.vtbl.item,
				uintptr(swPtr),
				uintptr(unsafe.Pointer(&idxVar)),
				uintptr(unsafe.Pointer(&dispPtr)),
			)
			runtime.KeepAlive(idxVar)
			if int32(r1) < 0 || dispPtr == nil {
				continue
			}
			spPtr, err := comQueryInterface(dispPtr, &iidIServiceProvider)
			comRelease(dispPtr)
			if err != nil {
				continue
			}
			sp := (*iServiceProvider)(spPtr)
			var sbPtr unsafe.Pointer
			r1, _, _ = syscall.SyscallN(
				sp.vtbl.queryService,
				uintptr(spPtr),
				uintptr(unsafe.Pointer(&sidSTopLevelBrowser)),
				uintptr(unsafe.Pointer(&iidIShellBrowser)),
				uintptr(unsafe.Pointer(&sbPtr)),
			)
			comRelease(spPtr)
			if int32(r1) < 0 || sbPtr == nil {
				continue
			}
			sb := (*iShellBrowser)(sbPtr)

			var tabHwnd uintptr
			_, _, _ = syscall.SyscallN(sb.vtbl.getWindow, uintptr(sbPtr), uintptr(unsafe.Pointer(&tabHwnd)))
			if tabHwnd == 0 {
				comRelease(sbPtr)
				continue
			}
			rootHwnd, _, _ := procGetAncestor.Call(tabHwnd, gaRoot)
			if rootHwnd == 0 {
				rootHwnd = tabHwnd
			}
			cls := windowClassName(rootHwnd)
			if cls != "CabinetWClass" && cls != "ExploreWClass" {
				comRelease(sbPtr)
				continue
			}

			var svPtr unsafe.Pointer
			r1, _, _ = syscall.SyscallN(sb.vtbl.queryActiveShellView, uintptr(sbPtr), uintptr(unsafe.Pointer(&svPtr)))
			if int32(r1) < 0 || svPtr == nil {
				comRelease(sbPtr)
				continue
			}

			path := ""
			if fvPtr, err := comQueryInterface(svPtr, &iidIFolderView); err == nil {
				fv := (*iFolderView)(fvPtr)
				var pfPtr unsafe.Pointer
				r1, _, _ = syscall.SyscallN(
					fv.vtbl.getFolder,
					uintptr(fvPtr),
					uintptr(unsafe.Pointer(&iidIPersistFolder2)),
					uintptr(unsafe.Pointer(&pfPtr)),
				)
				comRelease(fvPtr)
				if int32(r1) >= 0 && pfPtr != nil {
					pf := (*iPersistFolder2)(pfPtr)
					var pidl uintptr
					r1, _, _ = syscall.SyscallN(pf.vtbl.getCurFolder, uintptr(pfPtr), uintptr(unsafe.Pointer(&pidl)))
					comRelease(pfPtr)
					if int32(r1) >= 0 && pidl != 0 {
						path = pidlToPath(pidl)
						_, _, _ = procCoTaskMemFree.Call(pidl)
					}
				}
			}

			// On Windows 11 tabbed Explorer, IShellBrowser::GetWindow returns the
			// child ShellTabWindowClass (tabHwnd != rootHwnd), and all tabs stay
			// WS_VISIBLE with the active tab topmost in Z-order. On Windows 10
			// (non-tabbed), tabHwnd == rootHwnd and is always the active view.
			activeTab := false
			if tabHwnd != rootHwnd {
				if topTab := topmostExplorerTabHWND(rootHwnd); topTab != 0 {
					activeTab = (tabHwnd == topTab)
				} else {
					vis, _, _ := procIsWindowVisible.Call(tabHwnd)
					activeTab = vis != 0
				}
			} else {
				vis, _, _ := procIsWindowVisible.Call(tabHwnd)
				activeTab = vis != 0
			}

			// Keep virtual-folder active tabs (path == "") in entries so callers
			// know the active tab is Home/This PC and never fall through to a hidden
			// background tab in the same Explorer window.
			if path == "" && !activeTab {
				comRelease(svPtr)
				comRelease(sbPtr)
				continue
			}

			cleanup = append(cleanup, sbPtr, svPtr)
			entries = append(entries, shellBrowserEntry{
				rootHWND:  rootHwnd,
				tabHWND:   tabHwnd,
				activeTab: activeTab,
				path:      path,
				browser:   sb,
				view:      (*iShellView)(svPtr),
			})
		}

		errCh <- fn(entries)
	}()
	return <-errCh
}

func topmostExplorerTabHWND(rootHwnd uintptr) uintptr {
	cls, _ := windows.UTF16PtrFromString("ShellTabWindowClass")
	h, _, _ := procFindWindowExW.Call(rootHwnd, 0, uintptr(unsafe.Pointer(cls)), 0)
	return h
}

// ListExplorerFolders returns all currently open local File Explorer folders
// (including Windows 11 tabs) as well as supported third-party file managers
// (such as Arke, Directory Opus, Total Commander, OneCommander, XYplorer, Files),
// ordered with active tabs and recentHWND first.
func ListExplorerFolders(recentHWND uintptr) []ExplorerFolder {
	var out []ExplorerFolder
	seen := make(map[string]bool)
	_ = withExplorerBrowsers(func(entries []shellBrowserEntry) error {
		// Sort: recentHWND active tab first, then other active tabs, then background tabs.
		sort.SliceStable(entries, func(i, j int) bool {
			ri := entries[i].rootHWND == recentHWND && recentHWND != 0
			rj := entries[j].rootHWND == recentHWND && recentHWND != 0
			if ri != rj {
				return ri
			}
			if entries[i].activeTab != entries[j].activeTab {
				return entries[i].activeTab
			}
			return false
		})
		for _, e := range entries {
			if e.path == "" {
				continue
			}
			key := strings.ToLower(e.path)
			if seen[key] {
				continue
			}
			seen[key] = true
			name := filepath.Base(e.path)
			if name == "" || name == "." || name == `\` {
				name = e.path
			}
			out = append(out, ExplorerFolder{
				HWND:      e.rootHWND,
				TabHWND:   e.tabHWND,
				Path:      e.path,
				Name:      name,
				ActiveTab: e.activeTab,
			})
		}
		return nil
	})
	for _, fm := range ListThirdPartyFMFolders(recentHWND) {
		key := strings.ToLower(fm.Path)
		if seen[key] {
			continue
		}
		seen[key] = true
		if fm.HWND == recentHWND && recentHWND != 0 {
			out = append([]ExplorerFolder{fm}, out...)
		} else {
			out = append(out, fm)
		}
	}
	return out
}

// ExplorerFolderForHWND resolves the active tab's filesystem path for a given
// File Explorer or supported third-party file manager top-level HWND. Returns ""
// when the active tab is a virtual folder (Home / This PC).
func ExplorerFolderForHWND(explorerHWND uintptr) string {
	if explorerHWND == 0 {
		return ""
	}
	if _, ok := IsThirdPartyFileManagerHWND(explorerHWND); ok {
		return ThirdPartyFMFolderForHWND(explorerHWND)
	}
	var found string
	_ = withExplorerBrowsers(func(entries []shellBrowserEntry) error {
		for _, e := range entries {
			if e.rootHWND == explorerHWND && e.activeTab {
				found = e.path
				return nil
			}
		}
		// Only fall back when no active tab record was matched (e.g. non-tabbed single window).
		for _, e := range entries {
			if e.rootHWND == explorerHWND {
				found = e.path
				return nil
			}
		}
		return nil
	})
	return found
}

// SelectItemInExplorer highlights and focuses itemPath inside the active tab of
// explorerHWND (used by Explorer Find-as-you-type). Returns an error when
// itemPath is in a different directory (e.g. recursive subfolder search) so the
// caller falls back to RevealInExplorer.
func SelectItemInExplorer(explorerHWND uintptr, itemPath string) error {
	clean := filepath.Clean(strings.TrimSpace(itemPath))
	if clean == "" || !filepath.IsAbs(clean) {
		return errors.New("文件路径无效")
	}
	if _, ok := IsThirdPartyFileManagerHWND(explorerHWND); ok {
		return RevealInExplorer(clean)
	}
	return withExplorerBrowsers(func(entries []shellBrowserEntry) error {
		var match *shellBrowserEntry
		for i := range entries {
			if entries[i].rootHWND == explorerHWND && entries[i].activeTab {
				match = &entries[i]
				break
			}
		}
		if match == nil || match.view == nil || match.path == "" {
			return errors.New("未找到对应的资源管理器窗口")
		}
		if !strings.EqualFold(filepath.Clean(filepath.Dir(clean)), filepath.Clean(match.path)) {
			return errors.New("目标文件不在当前资源管理器目录内")
		}
		wpath, err := windows.UTF16PtrFromString(clean)
		if err != nil {
			return err
		}
		var fullPidl uintptr
		r1, _, _ := procSHParseDisplayName.Call(uintptr(unsafe.Pointer(wpath)), 0, uintptr(unsafe.Pointer(&fullPidl)), 0, 0)
		if int32(r1) < 0 || fullPidl == 0 {
			return formatHRESULT("SHParseDisplayName(select)", int32(r1))
		}
		defer procCoTaskMemFree.Call(fullPidl)
		childPidl, _, _ := procILFindLastID.Call(fullPidl)
		if childPidl == 0 {
			return errors.New("定位条目 PIDL 失败")
		}
		flags := uintptr(svsiSelect | svsiDeselectOthers | svsiEnsureVisible | svsiFocused)
		r1, _, _ = syscall.SyscallN(match.view.vtbl.selectItem, uintptr(unsafe.Pointer(match.view)), childPidl, flags)
		if int32(r1) < 0 {
			return formatHRESULT("IShellView.SelectItem", int32(r1))
		}
		_, _, _ = procSetForegroundWin2.Call(explorerHWND)
		return nil
	})
}

// NavigateExplorer navigates the active tab of explorerHWND directly to
// folderPath without opening a new File Explorer window.
func NavigateExplorer(explorerHWND uintptr, folderPath string) error {
	clean := filepath.Clean(strings.TrimSpace(folderPath))
	if clean == "" || !filepath.IsAbs(clean) {
		return errors.New("目录路径无效")
	}
	st, err := os.Stat(clean)
	if err != nil || !st.IsDir() {
		return errors.New("目标目录不存在")
	}
	if _, ok := IsThirdPartyFileManagerHWND(explorerHWND); ok {
		return OpenPath(clean)
	}
	return withExplorerBrowsers(func(entries []shellBrowserEntry) error {
		var match *shellBrowserEntry
		for i := range entries {
			if entries[i].rootHWND == explorerHWND && entries[i].activeTab {
				match = &entries[i]
				break
			}
		}
		if match == nil || match.browser == nil {
			return OpenPath(clean)
		}
		wpath, err := windows.UTF16PtrFromString(clean)
		if err != nil {
			return err
		}
		var pidl uintptr
		r1, _, _ := procSHParseDisplayName.Call(uintptr(unsafe.Pointer(wpath)), 0, uintptr(unsafe.Pointer(&pidl)), 0, 0)
		if int32(r1) < 0 || pidl == 0 {
			return formatHRESULT("SHParseDisplayName(navigate)", int32(r1))
		}
		defer procCoTaskMemFree.Call(pidl)
		r1, _, _ = syscall.SyscallN(
			match.browser.vtbl.browseObject,
			uintptr(unsafe.Pointer(match.browser)),
			pidl,
			uintptr(sbspSameBrowser|sbspAbsolute),
		)
		if int32(r1) < 0 {
			return formatHRESULT("IShellBrowser.BrowseObject", int32(r1))
		}
		_, _, _ = procSetForegroundWin2.Call(explorerHWND)
		return nil
	})
}

// ListDirectoryItems reads immediate children of dir for fast Explorer
// Find-as-you-type filtering (folders first, then files by name).
func ListDirectoryItems(dir string, limit int) ([]DirectoryItem, error) {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" || !filepath.IsAbs(clean) {
		return nil, errors.New("目录路径无效")
	}
	if limit <= 0 || limit > 4000 {
		limit = 2000
	}
	entries, err := os.ReadDir(clean)
	if err != nil {
		return nil, err
	}
	type sortRow struct {
		item    DirectoryItem
		nameLow string
	}
	rows := make([]sortRow, 0, min(len(entries), limit))
	for _, entry := range entries {
		if len(rows) >= limit {
			break
		}
		name := entry.Name()
		full := filepath.Join(clean, name)
		isDir := entry.IsDir()
		var size int64 = -1
		var modAt int64
		if info, err := entry.Info(); err == nil {
			modAt = info.ModTime().Unix()
			if !isDir {
				size = info.Size()
			}
		}
		rows = append(rows, sortRow{
			item: DirectoryItem{
				Name:       name,
				Dir:        clean,
				Path:       full,
				IsDir:      isDir,
				Size:       size,
				ModifiedAt: modAt,
			},
			nameLow: fastToLowerASCII(name),
		})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].item.IsDir != rows[j].item.IsDir {
			return rows[i].item.IsDir
		}
		return rows[i].nameLow < rows[j].nameLow
	})
	items := make([]DirectoryItem, len(rows))
	for i := range rows {
		items[i] = rows[i].item
	}
	return items, nil
}

// --- Windows Open/Save File Dialog Detection & Quick Switch Navigation ---

// InspectFileDialog checks whether hwnd is a standard Windows Open/Save file
// dialog (#32770 containing both a shell file list view and a filename edit box).
func InspectFileDialog(hwnd uintptr) (FileDialogInfo, bool) {
	if hwnd == 0 {
		return FileDialogInfo{}, false
	}
	if alive, _, _ := procIsWindow.Call(hwnd); alive == 0 {
		return FileDialogInfo{}, false
	}
	if windowClassName(hwnd) != "#32770" {
		return FileDialogInfo{}, false
	}
	editHwnd, hasShell := inspectFileDialogChildren(hwnd)
	if editHwnd == 0 || !hasShell {
		return FileDialogInfo{}, false
	}
	rc, ok := getWindowRectWin(hwnd)
	if !ok {
		return FileDialogInfo{}, false
	}
	return FileDialogInfo{
		HWND:       hwnd,
		Title:      windowText(hwnd),
		RectLeft:   rc.Left,
		RectTop:    rc.Top,
		RectRight:  rc.Right,
		RectBottom: rc.Bottom,
	}, true
}

var (
	enumDialogEditMu        sync.Mutex
	enumDialogEditResult    uintptr
	enumDialogComboRes      uintptr
	enumDialogEditScore     int
	enumDialogShellFound    bool
	enumDialogCheckShell    bool
	enumDialogEditCB        = syscall.NewCallback(func(child uintptr, _ uintptr) uintptr {
		cls := windowClassName(child)
		if enumDialogCheckShell && !enumDialogShellFound {
			if cls == "SHELLDLL_DefView" || cls == "DUIViewWndClassName" || cls == "DirectUIHWND" {
				enumDialogShellFound = true
				if enumDialogEditScore == 13 {
					return 0
				}
				return 1
			}
		}
		if cls != "Edit" {
			return 1
		}
		id, _, _ := procGetDlgCtrlID.Call(child)
		// Reject top Address Bar / Search Box edits (control ID 41477 or inside
		// Address Band Root / ReBarWindow32 / TravelBand / SearchEditBoxWrapperClass).
		if id == 41477 {
			return 1
		}
		anc := child
		for hop := 0; hop < 5; hop++ {
			anc, _, _ = procGetParent.Call(anc)
			if anc == 0 {
				break
			}
			ancID, _, _ := procGetDlgCtrlID.Call(anc)
			if ancID == 41477 {
				return 1
			}
			switch windowClassName(anc) {
			case "Address Band Root", "ReBarWindow32", "TravelBand", "SearchEditBoxWrapperClass":
				return 1
			}
		}
		par, _, _ := procGetParent.Call(child)
		parCls := windowClassName(par)
		gp, _, _ := procGetParent.Call(par)
		gpCls := windowClassName(gp)
		score := 0
		switch {
		case parCls == "ComboBox" && gpCls == "FloatNotifySink":
			score = 3
		case id == 1148 || id == 1152 || (parCls == "ComboBox" && gpCls == "ComboBoxEx32"):
			score = 2
		case id == 1001 && parCls == "ComboBox":
			score = 1
		}
		if score == 0 {
			return 1
		}
		if vis, _, _ := procIsWindowVisible.Call(child); vis != 0 {
			score += 10
		}
		if score > enumDialogEditScore {
			enumDialogEditScore = score
			enumDialogEditResult = child
			if parCls == "ComboBox" {
				enumDialogComboRes = par
			} else {
				enumDialogComboRes = 0
			}
			if score == 13 && (!enumDialogCheckShell || enumDialogShellFound) {
				return 0
			}
		}
		return 1
	})
)

// inspectFileDialogChildren finds both the filename Edit control and the shell
// list view in a single EnumChildWindows walk, halving Win32 enumeration cost.
func inspectFileDialogChildren(dlgHwnd uintptr) (uintptr, bool) {
	if ed, _ := findLegacyFileDialogEdit(dlgHwnd); ed != 0 {
		return ed, hasFileDialogShellView(dlgHwnd)
	}
	enumDialogEditMu.Lock()
	defer enumDialogEditMu.Unlock()
	enumDialogEditResult = 0
	enumDialogComboRes = 0
	enumDialogEditScore = 0
	enumDialogShellFound = false
	enumDialogCheckShell = true
	_, _, _ = procEnumChildWindows.Call(dlgHwnd, enumDialogEditCB, 0)
	return enumDialogEditResult, enumDialogShellFound
}

func findLegacyFileDialogEdit(dlgHwnd uintptr) (uintptr, uintptr) {
	for _, ctrlID := range []uintptr{1148, 1152} {
		ctrl, _, _ := procGetDlgItem.Call(dlgHwnd, ctrlID)
		if ctrl == 0 {
			continue
		}
		cls := windowClassName(ctrl)
		if cls == "Edit" {
			return ctrl, 0
		}
		if cls == "ComboBoxEx32" {
			cbCls, _ := windows.UTF16PtrFromString("ComboBox")
			cb, _, _ := procFindWindowExW.Call(ctrl, 0, uintptr(unsafe.Pointer(cbCls)), 0)
			if cb != 0 {
				edCls, _ := windows.UTF16PtrFromString("Edit")
				if ed, _, _ := procFindWindowExW.Call(cb, 0, uintptr(unsafe.Pointer(edCls)), 0); ed != 0 {
					return ed, cb
				}
			}
		}
		if cls == "ComboBox" {
			edCls, _ := windows.UTF16PtrFromString("Edit")
			if ed, _, _ := procFindWindowExW.Call(ctrl, 0, uintptr(unsafe.Pointer(edCls)), 0); ed != 0 {
				return ed, ctrl
			}
		}
	}
	return 0, 0
}

func findFileDialogEdit(dlgHwnd uintptr) uintptr {
	ed, _ := findFileDialogEditAndCombo(dlgHwnd)
	return ed
}

func findFileDialogEditAndCombo(dlgHwnd uintptr) (uintptr, uintptr) {
	if ed, cb := findLegacyFileDialogEdit(dlgHwnd); ed != 0 {
		return ed, cb
	}
	enumDialogEditMu.Lock()
	defer enumDialogEditMu.Unlock()
	enumDialogEditResult = 0
	enumDialogComboRes = 0
	enumDialogEditScore = 0
	enumDialogShellFound = false
	enumDialogCheckShell = false
	_, _, _ = procEnumChildWindows.Call(dlgHwnd, enumDialogEditCB, 0)
	return enumDialogEditResult, enumDialogComboRes
}

var (
	enumShellViewMu    sync.Mutex
	enumShellViewFound atomic.Bool
	enumShellViewCB    = syscall.NewCallback(func(child uintptr, _ uintptr) uintptr {
		cls := windowClassName(child)
		if cls == "SHELLDLL_DefView" || cls == "DUIViewWndClassName" || cls == "DirectUIHWND" {
			enumShellViewFound.Store(true)
			return 0 // stop enumeration
		}
		return 1
	})
)

func hasFileDialogShellView(dlgHwnd uintptr) bool {
	enumShellViewMu.Lock()
	defer enumShellViewMu.Unlock()
	enumShellViewFound.Store(false)
	_, _, _ = procEnumChildWindows.Call(dlgHwnd, enumShellViewCB, 0)
	return enumShellViewFound.Load()
}

func sendMsgTimeout(hwnd uintptr, msg uint32, wParam, lParam uintptr, timeoutMs uint32) (uintptr, bool) {
	var res uintptr
	ok, _, _ := procSendMessageTimeoutW.Call(
		hwnd,
		uintptr(msg),
		wParam,
		lParam,
		smtoAbortIfHung,
		uintptr(timeoutMs),
		uintptr(unsafe.Pointer(&res)),
	)
	return res, ok != 0
}

func getEditText(editHwnd uintptr) string {
	length, ok := sendMsgTimeout(editHwnd, wmGetTextLength, 0, 0, 250)
	if !ok || length == 0 || length > 8192 {
		return ""
	}
	buf := make([]uint16, length+1)
	if _, ok := sendMsgTimeout(editHwnd, wmGetText, uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])), 250); !ok {
		return ""
	}
	return windows.UTF16ToString(buf)
}

func setEditText(editHwnd uintptr, text string) error {
	w, err := windows.UTF16PtrFromString(text)
	if err != nil {
		return err
	}
	_, ok := sendMsgTimeout(editHwnd, wmSetText, 0, uintptr(unsafe.Pointer(w)), 300)
	runtime.KeepAlive(w)
	if !ok {
		return errors.New("目标文件对话框无响应")
	}
	return nil
}

var (
	enumDlgAddrMu  sync.Mutex
	enumDlgAddrRes string
	enumDlgAddrCB  = syscall.NewCallback(func(child uintptr, _ uintptr) uintptr {
		if windowClassName(child) == "ToolbarWindow32" {
			par, _, _ := procGetParent.Call(child)
			if windowClassName(par) == "Breadcrumb Parent" {
				var buf [512]uint16
				if _, ok := sendMsgTimeout(child, wmGetText, uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])), 200); ok {
					enumDlgAddrRes = windows.UTF16ToString(buf[:])
				}
				return 0
			}
		}
		return 1
	})
)

// ForegroundWindow returns the current Win32 foreground top-level HWND.
func ForegroundWindow() uintptr {
	h, _, _ := procGetForegroundWindow.Call()
	return h
}

// FileDialogCurrentDir returns the current local filesystem directory shown in
// an active Windows Open/Save file dialog's address bar, if resolvable.
func FileDialogCurrentDir(dlgHwnd uintptr) string {
	if dlgHwnd == 0 {
		return ""
	}
	return extractExistingDirFromText(getFileDialogAddressText(dlgHwnd))
}

func getFileDialogAddressText(dlgHwnd uintptr) string {
	enumDlgAddrMu.Lock()
	defer enumDlgAddrMu.Unlock()
	enumDlgAddrRes = ""
	_, _, _ = procEnumChildWindows.Call(dlgHwnd, enumDlgAddrCB, 0)
	return enumDlgAddrRes
}

// NavigateFileDialog switches an active Windows Open/Save file dialog to
// targetPath. When targetPath is a directory, any existing filename typed in
// the dialog (e.g. during Save As) is preserved; when targetPath is a file,
// the dialog navigates to its parent directory and fills in the filename.
func NavigateFileDialog(dlgHwnd uintptr, targetPath string) error {
	clean := filepath.Clean(strings.TrimSpace(targetPath))
	if clean == "" || !filepath.IsAbs(clean) || strings.ContainsAny(clean, "\x00\r\n") {
		return errors.New("目标路径无效")
	}
	st, err := os.Stat(clean)
	if err != nil {
		return errors.New("目标路径不存在")
	}
	if _, ok := InspectFileDialog(dlgHwnd); !ok {
		return errors.New("文件对话框已关闭或不再可用")
	}
	editHwnd, comboHwnd := findFileDialogEditAndCombo(dlgHwnd)
	if editHwnd == 0 {
		return errors.New("未找到文件对话框的路径输入框")
	}

	isFile := !st.IsDir()
	folderPath := clean
	fileName := ""
	if isFile {
		folderPath = filepath.Dir(clean)
		fileName = filepath.Base(clean)
	}

	// Preserve existing filename (important for Save As dialogs) before switching folders.
	savedText := strings.TrimSpace(getEditText(editHwnd))
	if strings.ContainsAny(savedText, `\/:`) {
		savedText = ""
	}
	addrBefore := getFileDialogAddressText(dlgHwnd)
	curDir := extractExistingDirFromText(addrBefore)

	ForceForegroundWindow(dlgHwnd)

	alreadyInDir := curDir != "" && strings.EqualFold(filepath.Clean(curDir), filepath.Clean(folderPath))
	if !alreadyInDir {
		// Append trailing backslash and notify EN_CHANGE / CBN_EDITCHANGE so Windows 11
		// Common Item Dialog (DirectUI FloatNotifySink) commits the folder navigation
		// instead of accepting the old Save As filename and closing the dialog.
		navPath := folderPath
		if !strings.HasSuffix(navPath, `\`) {
			navPath += `\`
		}
		if err := setEditText(editHwnd, navPath); err != nil {
			return err
		}
		if comboHwnd != 0 {
			edID, _, _ := procGetDlgCtrlID.Call(editHwnd)
			_, _ = sendMsgTimeout(comboHwnd, wmCommand, uintptr((enChange<<16)|(edID&0xFFFF)), editHwnd, 250)
			if cbPar, _, _ := procGetParent.Call(comboHwnd); cbPar != 0 {
				cbID, _, _ := procGetDlgCtrlID.Call(comboHwnd)
				_, _ = sendMsgTimeout(cbPar, wmCommand, uintptr((cbnEditChange<<16)|(cbID&0xFFFF)), comboHwnd, 250)
			}
		}
		okBtn, _, _ := procGetDlgItem.Call(dlgHwnd, idOK)
		_, _, _ = procPostMessageW.Call(dlgHwnd, wmCommand, idOK, okBtn)

		// Poll up to 450ms for the shell view address bar or edit box to reflect navigation.
		wantBase := strings.ToLower(filepath.Base(folderPath))
		time.Sleep(60 * time.Millisecond)
		deadline := time.Now().Add(400 * time.Millisecond)
		for time.Now().Before(deadline) {
			if alive, _, _ := procIsWindow.Call(dlgHwnd); alive == 0 {
				return nil
			}
			addrNow := getFileDialogAddressText(dlgHwnd)
			if addrNow != "" && addrNow != addrBefore && (wantBase == "" || strings.Contains(strings.ToLower(addrNow), wantBase)) {
				break
			}
			curEd := strings.TrimSpace(getEditText(editHwnd))
			if curEd == "" {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
	}

	if alive, _, _ := procIsWindow.Call(dlgHwnd); alive == 0 {
		return nil
	}
	// Re-acquire edit control in case dialog refreshed its child controls.
	if refreshed, refreshedCombo := findFileDialogEditAndCombo(dlgHwnd); refreshed != 0 {
		editHwnd = refreshed
		comboHwnd = refreshedCombo
	}
	if isFile {
		_ = setEditText(editHwnd, fileName)
		if comboHwnd != 0 {
			edID, _, _ := procGetDlgCtrlID.Call(editHwnd)
			_, _ = sendMsgTimeout(comboHwnd, wmCommand, uintptr((enChange<<16)|(edID&0xFFFF)), editHwnd, 250)
		}
		_, _ = sendMsgTimeout(editHwnd, emSetSel, 0, ^uintptr(0), 200)
	} else if savedText != "" {
		// Restore the original Save As filename once navigation has cleared/updated the edit box.
		cur := strings.TrimSpace(getEditText(editHwnd))
		if cur == "" || strings.EqualFold(filepath.Clean(cur), folderPath) {
			_ = setEditText(editHwnd, savedText)
			if comboHwnd != 0 {
				edID, _, _ := procGetDlgCtrlID.Call(editHwnd)
				_, _ = sendMsgTimeout(comboHwnd, wmCommand, uintptr((enChange<<16)|(edID&0xFFFF)), editHwnd, 250)
			}
			_, _ = sendMsgTimeout(editHwnd, emSetSel, 0, ^uintptr(0), 200)
		}
	} else if !alreadyInDir {
		// Clear leftover folder path from the filename box if the dialog didn't clear it.
		cur := strings.TrimSpace(getEditText(editHwnd))
		if cur != "" && strings.EqualFold(filepath.Clean(cur), folderPath) {
			_ = setEditText(editHwnd, "")
		}
	}
	return nil
}

type monitorInfoW struct {
	cbSize    uint32
	rcMonitor winRect
	rcWork    winRect
	dwFlags   uint32
}

// MonitorInfoForRect returns the physical pixel geometry of the monitor
// containing physRect (using MONITOR_DEFAULTTONEAREST).
func MonitorInfoForRect(physRect WindowRect) (MonitorPhysInfo, bool) {
	const monitorDefaultToNearest = 2
	const monitorInfoPrimary = 1
	r := winRect{left: physRect.Left, top: physRect.Top, right: physRect.Right, bottom: physRect.Bottom}
	hMon, _, _ := procMonitorFromRect.Call(uintptr(unsafe.Pointer(&r)), monitorDefaultToNearest)
	if hMon == 0 {
		return MonitorPhysInfo{}, false
	}
	var mi monitorInfoW
	mi.cbSize = uint32(unsafe.Sizeof(mi))
	ok, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi)))
	if ok == 0 {
		return MonitorPhysInfo{}, false
	}
	return MonitorPhysInfo{
		MonitorRect: WindowRect{Left: mi.rcMonitor.left, Top: mi.rcMonitor.top, Right: mi.rcMonitor.right, Bottom: mi.rcMonitor.bottom},
		WorkRect:    WindowRect{Left: mi.rcWork.left, Top: mi.rcWork.top, Right: mi.rcWork.right, Bottom: mi.rcWork.bottom},
		IsPrimary:   mi.dwFlags&monitorInfoPrimary != 0,
	}, true
}

// SetWindowDarkTitleBar toggles the Windows DWM dark/light titlebar attribute
// so native window chrome matches the active EnvDock theme immediately.
func SetWindowDarkTitleBar(hwnd uintptr, dark bool) {
	if hwnd == 0 {
		return
	}
	var val uint32
	if dark {
		val = 1
	}
	r, _, _ := procDwmSetWindowAttr.Call(hwnd, dwmwaUseImmersiveDarkMode20, uintptr(unsafe.Pointer(&val)), unsafe.Sizeof(val))
	if r != 0 {
		_, _, _ = procDwmSetWindowAttr.Call(hwnd, dwmwaUseImmersiveDarkMode19, uintptr(unsafe.Pointer(&val)), unsafe.Sizeof(val))
	}
	_, _, _ = procSetWindowPosWin.Call(hwnd, 0, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoZOrder|swpNoActivate|swpFrameChanged)
}

// SystemPrefersDarkTheme reads Windows' AppsUseLightTheme preference.
func SystemPrefersDarkTheme() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue("AppsUseLightTheme")
	if err != nil {
		return false
	}
	return v == 0
}

// ForegroundWindowInfo inspects the current foreground window and reports
// whether it is a File Explorer window or an Open/Save file dialog.
func ForegroundWindowInfo() (hwnd uintptr, className string, dlg *FileDialogInfo) {
	hwnd, _, _ = procGetForegroundWindow.Call()
	if hwnd == 0 {
		return 0, "", nil
	}
	className = windowClassName(hwnd)
	if info, ok := InspectFileDialog(hwnd); ok {
		return hwnd, className, &info
	}
	return hwnd, className, nil
}
