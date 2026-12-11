package winsys

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procEnumWindows  = user32DLL.NewProc("EnumWindows")
	procVariantClear = oleaut32DLL.NewProc("VariantClear")
	procSysStringLen = oleaut32DLL.NewProc("SysStringLen")
)

var (
	clsidCUIAutomation = windows.GUID{Data1: 0xFF48DBA4, Data2: 0x60EF, Data3: 0x4201, Data4: [8]byte{0xAA, 0x87, 0x54, 0x10, 0x3E, 0xEF, 0x59, 0x4E}}
	iidIUIAutomation   = windows.GUID{Data1: 0x30CBE57D, Data2: 0xD9D0, Data3: 0x452A, Data4: [8]byte{0xAB, 0x13, 0x7A, 0xC5, 0xAC, 0x48, 0x25, 0xEE}}
)

const (
	uiaTreeScopeDescendants   = 0x4
	uiaControlTypePropertyID  = 30003
	uiaValueValuePropertyID   = 30045
	uiaComboBoxControlTypeID  = 50003
	uiaEditControlTypeID      = 50004
	uiaHyperlinkControlTypeID = 50005
	uiaToolBarControlTypeID   = 50021
	uiaDocumentControlTypeID  = 50030
)

// Exact vtable slot layouts verified against Windows 11 SDK 10.0.26100.0 UIAutomationClient.h.
type iUIAutomationVtbl struct {
	iUnknownVtbl
	compareElements          uintptr // [3]
	compareRuntimeIds        uintptr // [4]
	getRootElement           uintptr // [5]
	elementFromHandle        uintptr // [6]
	elementFromPoint         uintptr // [7]
	getFocusedElement        uintptr // [8]
	getRootElementBuildCache uintptr // [9]
	elemFromHandleBuildCache uintptr // [10]
	elemFromPointBuildCache  uintptr // [11]
	getFocusedElemBuildCache uintptr // [12]
	createTreeWalker         uintptr // [13]
	getControlViewWalker     uintptr // [14]
	getContentViewWalker     uintptr // [15]
	getRawViewWalker         uintptr // [16]
	getRawViewCondition      uintptr // [17]
	getControlViewCondition  uintptr // [18]
	getContentViewCondition  uintptr // [19]
	createCacheRequest       uintptr // [20]
	createTrueCondition      uintptr // [21]
	createFalseCondition     uintptr // [22]
	createPropertyCondition  uintptr // [23]
}

type iUIAutomation struct{ vtbl *iUIAutomationVtbl }

type iUIAutomationElementVtbl struct {
	iUnknownVtbl
	setFocus                     uintptr // [3]
	getRuntimeId                 uintptr // [4]
	findFirst                    uintptr // [5]
	findAll                      uintptr // [6]
	findFirstBuildCache          uintptr // [7]
	findAllBuildCache            uintptr // [8]
	buildUpdatedCache            uintptr // [9]
	getCurrentPropertyValue      uintptr // [10]
	getCurrentPropertyValueEx    uintptr // [11]
	getCachedPropertyValue       uintptr // [12]
	getCachedPropertyValueEx     uintptr // [13]
	getCurrentPatternAs          uintptr // [14]
	getCachedPatternAs           uintptr // [15]
	getCurrentPattern            uintptr // [16]
	getCachedPattern             uintptr // [17]
	getCachedParent              uintptr // [18]
	getCachedChildren            uintptr // [19]
	getCurrentProcessId          uintptr // [20]
	getCurrentControlType        uintptr // [21]
	getCurrentLocalizedCtrlType  uintptr // [22]
	getCurrentName               uintptr // [23]
}

type iUIAutomationElement struct{ vtbl *iUIAutomationElementVtbl }

type iUIAutomationElementArrayVtbl struct {
	iUnknownVtbl
	getLength  uintptr // [3]
	getElement uintptr // [4]
}

type iUIAutomationElementArray struct{ vtbl *iUIAutomationElementArrayVtbl }

var (
	reDriveInLabel = regexp.MustCompile(`\(([A-Za-z]:)\)`)
	reAbsDirInText = regexp.MustCompile(`([A-Za-z]:\\[^<>|"?*\r\n]+)`)
)

// IsThirdPartyFileManagerHWND identifies supported third-party Windows file
// managers (Arke, Directory Opus, Total Commander, OneCommander, XYplorer, Files).
func IsThirdPartyFileManagerHWND(hwnd uintptr) (string, bool) {
	if hwnd == 0 {
		return "", false
	}
	cls := windowClassName(hwnd)
	switch {
	case cls == "ArkeWindow":
		return "Arke", true
	case cls == "dopus.lister":
		return "Directory Opus", true
	case cls == "TTOTAL_CMD":
		return "Total Commander", true
	case strings.HasPrefix(cls, "HwndWrapper[OneCommander"):
		return "OneCommander", true
	case cls == "ThunderRT6FormDC":
		if strings.EqualFold(processBaseNameForHWND(hwnd), "xyplorer.exe") {
			return "XYplorer", true
		}
	case cls == "WinUIDesktopWin32WindowClass":
		if strings.EqualFold(processBaseNameForHWND(hwnd), "files.exe") {
			return "Files", true
		}
	}
	return "", false
}

// IsFileManagerHWND returns true for either native Windows File Explorer or any
// supported third-party file manager window.
func IsFileManagerHWND(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	cls := windowClassName(hwnd)
	if cls == "CabinetWClass" || cls == "ExploreWClass" {
		return true
	}
	_, ok := IsThirdPartyFileManagerHWND(hwnd)
	return ok
}

func processBaseNameForHWND(hwnd uintptr) string {
	var pid uint32
	_, _, _ = procGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == 0 {
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	var buf [windows.MAX_LONG_PATH]uint16
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil || size == 0 {
		return ""
	}
	return filepath.Base(windows.UTF16ToString(buf[:size]))
}

// ThirdPartyFMFolderForHWND resolves the active local directory path shown by a
// supported third-party file manager window (such as Arke, Files, OneCommander,
// Directory Opus, Total Commander, or XYplorer).
func ThirdPartyFMFolderForHWND(hwnd uintptr) string {
	if hwnd == 0 {
		return ""
	}
	if alive, _, _ := procIsWindow.Call(hwnd); alive == 0 {
		return ""
	}
	// 1. UI Automation address-bar breadcrumb / edit inspection (Arke, Files, OneCommander).
	if dir := resolveThirdPartyFMPathViaUIA(hwnd); dir != "" {
		return dir
	}
	// 2. Win32 child control text scan (Total Commander, Directory Opus, XYplorer).
	if dir := resolveThirdPartyFMPathViaChildControls(hwnd); dir != "" {
		return dir
	}
	// 3. Window title absolute path fallback.
	if dir := extractExistingDirFromText(windowText(hwnd)); dir != "" {
		return dir
	}
	return ""
}

// IsThirdPartyFMFocusEditable reports whether the currently focused UIA control
// inside a third-party file manager window is an editable text input (search
// box, address bar edit, or inline rename box).
func IsThirdPartyFMFocusEditable(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	var targetPID uint32
	_, _, _ = procGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&targetPID)))
	if targetPID == 0 {
		return false
	}

	resCh := make(chan bool, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		r1, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded|coinitDisableOLE1DDE)
		hrInit := int32(r1)
		if hrInit < 0 && hrInit != rpcEChangedMode {
			resCh <- false
			return
		}
		if hrInit >= 0 {
			defer procCoUninitialize.Call()
		}

		uia, err := createUIAutomation()
		if err != nil {
			resCh <- false
			return
		}
		defer comRelease(unsafe.Pointer(uia))

		var focPtr unsafe.Pointer
		r1, _, _ = syscall.SyscallN(uia.vtbl.getFocusedElement, uintptr(unsafe.Pointer(uia)), uintptr(unsafe.Pointer(&focPtr)))
		if int32(r1) < 0 || focPtr == nil {
			resCh <- false
			return
		}
		defer comRelease(focPtr)
		foc := (*iUIAutomationElement)(focPtr)

		var pid int32
		r1, _, _ = syscall.SyscallN(foc.vtbl.getCurrentProcessId, uintptr(focPtr), uintptr(unsafe.Pointer(&pid)))
		if int32(r1) < 0 || uint32(pid) != targetPID {
			resCh <- false
			return
		}

		var ctrlType int32
		r1, _, _ = syscall.SyscallN(foc.vtbl.getCurrentControlType, uintptr(focPtr), uintptr(unsafe.Pointer(&ctrlType)))
		if int32(r1) < 0 {
			resCh <- false
			return
		}
		resCh <- (ctrlType == uiaEditControlTypeID || ctrlType == uiaComboBoxControlTypeID || ctrlType == uiaDocumentControlTypeID)
	}()
	return <-resCh
}

func createUIAutomation() (*iUIAutomation, error) {
	var ptr unsafe.Pointer
	r1, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidCUIAutomation)),
		0,
		clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidIUIAutomation)),
		uintptr(unsafe.Pointer(&ptr)),
	)
	if hr := int32(r1); hr < 0 || ptr == nil {
		return nil, formatHRESULT("CoCreateInstance(CUIAutomation)", hr)
	}
	return (*iUIAutomation)(ptr), nil
}

func uiaCreateControlTypeCond(uia *iUIAutomation, ctrlType int32) unsafe.Pointer {
	v := comVariant{vt: vtI4, val: uintptr(uint32(ctrlType))}
	var cond unsafe.Pointer
	r1, _, _ := syscall.SyscallN(
		uia.vtbl.createPropertyCondition,
		uintptr(unsafe.Pointer(uia)),
		uintptr(uint32(uiaControlTypePropertyID)),
		uintptr(unsafe.Pointer(&v)),
		uintptr(unsafe.Pointer(&cond)),
	)
	runtime.KeepAlive(v)
	if int32(r1) < 0 {
		return nil
	}
	return cond
}

func uiaElementName(el *iUIAutomationElement) string {
	var bstr uintptr
	r1, _, _ := syscall.SyscallN(el.vtbl.getCurrentName, uintptr(unsafe.Pointer(el)), uintptr(unsafe.Pointer(&bstr)))
	if int32(r1) < 0 || bstr == 0 {
		return ""
	}
	defer freeBSTR(bstr)
	return bstrToString(bstr)
}

func uiaElementValue(el *iUIAutomationElement) string {
	var v comVariant
	r1, _, _ := syscall.SyscallN(
		el.vtbl.getCurrentPropertyValue,
		uintptr(unsafe.Pointer(el)),
		uintptr(uint32(uiaValueValuePropertyID)),
		uintptr(unsafe.Pointer(&v)),
	)
	if int32(r1) < 0 {
		return ""
	}
	defer procVariantClear.Call(uintptr(unsafe.Pointer(&v)))
	if v.vt == vtBSTR && v.val != 0 {
		return bstrToString(v.val)
	}
	return ""
}

func bstrToString(bstr uintptr) string {
	if bstr == 0 {
		return ""
	}
	n, _, _ := procSysStringLen.Call(bstr)
	if n == 0 || n > 16384 {
		return ""
	}
	units := make([]uint16, int(n))
	_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&units[0])), bstr, n*2)
	runtime.KeepAlive(units)
	return windows.UTF16ToString(units)
}

func uiaFindAll(el *iUIAutomationElement, cond unsafe.Pointer) []*iUIAutomationElement {
	if el == nil || cond == nil {
		return nil
	}
	var arrPtr unsafe.Pointer
	r1, _, _ := syscall.SyscallN(
		el.vtbl.findAll,
		uintptr(unsafe.Pointer(el)),
		uintptr(uiaTreeScopeDescendants),
		uintptr(cond),
		uintptr(unsafe.Pointer(&arrPtr)),
	)
	if int32(r1) < 0 || arrPtr == nil {
		return nil
	}
	defer comRelease(arrPtr)
	arr := (*iUIAutomationElementArray)(arrPtr)
	var n int32
	r1, _, _ = syscall.SyscallN(arr.vtbl.getLength, uintptr(arrPtr), uintptr(unsafe.Pointer(&n)))
	if int32(r1) < 0 || n <= 0 {
		return nil
	}
	if n > 64 {
		n = 64
	}
	out := make([]*iUIAutomationElement, 0, int(n))
	for i := int32(0); i < n; i++ {
		var childPtr unsafe.Pointer
		r1, _, _ = syscall.SyscallN(arr.vtbl.getElement, uintptr(arrPtr), uintptr(i), uintptr(unsafe.Pointer(&childPtr)))
		if int32(r1) >= 0 && childPtr != nil {
			out = append(out, (*iUIAutomationElement)(childPtr))
		}
	}
	return out
}

func releaseUIElements(els []*iUIAutomationElement) {
	for _, el := range els {
		if el != nil {
			comRelease(unsafe.Pointer(el))
		}
	}
}

func resolveThirdPartyFMPathViaUIA(hwnd uintptr) string {
	resCh := make(chan string, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		r1, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded|coinitDisableOLE1DDE)
		hrInit := int32(r1)
		if hrInit < 0 && hrInit != rpcEChangedMode {
			resCh <- ""
			return
		}
		if hrInit >= 0 {
			defer procCoUninitialize.Call()
		}

		uia, err := createUIAutomation()
		if err != nil {
			resCh <- ""
			return
		}
		defer comRelease(unsafe.Pointer(uia))

		var rootPtr unsafe.Pointer
		r1, _, _ = syscall.SyscallN(uia.vtbl.elementFromHandle, uintptr(unsafe.Pointer(uia)), hwnd, uintptr(unsafe.Pointer(&rootPtr)))
		if int32(r1) < 0 || rootPtr == nil {
			resCh <- ""
			return
		}
		defer comRelease(rootPtr)
		root := (*iUIAutomationElement)(rootPtr)

		tbCond := uiaCreateControlTypeCond(uia, uiaToolBarControlTypeID)
		if tbCond != nil {
			defer comRelease(tbCond)
		}
		linkCond := uiaCreateControlTypeCond(uia, uiaHyperlinkControlTypeID)
		if linkCond != nil {
			defer comRelease(linkCond)
		}
		editCond := uiaCreateControlTypeCond(uia, uiaEditControlTypeID)
		if editCond != nil {
			defer comRelease(editCond)
		}

		// 1. Inspect address-bar ToolBars (Arke "地址栏", Files / Explorer-like "Address Bar").
		if tbCond != nil {
			toolbars := uiaFindAll(root, tbCond)
			defer releaseUIElements(toolbars)
			for _, tb := range toolbars {
				tbName := strings.ToLower(strings.TrimSpace(uiaElementName(tb)))
				if !strings.Contains(tbName, "地址") && !strings.Contains(tbName, "address") && !strings.Contains(tbName, "path") && !strings.Contains(tbName, "位置") {
					continue
				}
				// Check an active Edit inside the address bar first (e.g. Ctrl+L edit mode).
				if editCond != nil {
					edits := uiaFindAll(tb, editCond)
					for _, ed := range edits {
						if dir := extractExistingDirFromText(uiaElementValue(ed)); dir != "" {
							releaseUIElements(edits)
							resCh <- dir
							return
						}
					}
					releaseUIElements(edits)
				}
				// Reconstruct full path from breadcrumb Hyperlinks (e.g. ["C:", "Windows", "Temp"]).
				if linkCond != nil {
					links := uiaFindAll(tb, linkCond)
					segs := make([]string, 0, len(links))
					for _, lk := range links {
						if name := strings.TrimSpace(uiaElementName(lk)); name != "" {
							segs = append(segs, name)
						}
					}
					releaseUIElements(links)
					if dir := resolveBreadcrumbSegments(segs); dir != "" {
						resCh <- dir
						return
					}
				}
			}
		}

		// 2. Fallback: inspect top-level Edit boxes with an absolute directory value (e.g. OneCommander / Files).
		if editCond != nil {
			edits := uiaFindAll(root, editCond)
			defer releaseUIElements(edits)
			for _, ed := range edits {
				if dir := extractExistingDirFromText(uiaElementValue(ed)); dir != "" {
					resCh <- dir
					return
				}
			}
		}

		resCh <- ""
	}()
	return <-resCh
}

// resolveBreadcrumbSegments reconstructs a verified local directory path from
// breadcrumb segment labels such as ["C:", "Windows", "Temp"] or ["桌面", "文档"].
func resolveBreadcrumbSegments(segs []string) string {
	if len(segs) == 0 {
		return ""
	}
	first := strings.TrimSpace(segs[0])
	rest := segs[1:]

	var base string
	switch {
	case len(first) == 2 && first[1] == ':' && ((first[0] >= 'A' && first[0] <= 'Z') || (first[0] >= 'a' && first[0] <= 'z')):
		base = strings.ToUpper(first) + `\`
	case len(first) == 3 && first[1] == ':' && (first[2] == '\\' || first[2] == '/'):
		base = strings.ToUpper(first[:2]) + `\`
	default:
		if m := reDriveInLabel.FindStringSubmatch(first); len(m) == 2 {
			base = strings.ToUpper(m[1]) + `\`
		} else {
			base = resolveKnownFolderLabel(first)
		}
	}
	if base == "" {
		return ""
	}
	parts := append([]string{base}, rest...)
	cand := filepath.Clean(filepath.Join(parts...))
	if st, err := os.Stat(cand); err == nil && st.IsDir() {
		return cand
	}
	return ""
}

func resolveKnownFolderLabel(label string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	low := strings.ToLower(strings.TrimSpace(label))
	switch low {
	case "桌面", "desktop":
		return filepath.Join(home, "Desktop")
	case "下载", "downloads":
		return filepath.Join(home, "Downloads")
	case "文档", "documents":
		return filepath.Join(home, "Documents")
	case "图片", "pictures":
		return filepath.Join(home, "Pictures")
	case "音乐", "music":
		return filepath.Join(home, "Music")
	case "视频", "videos":
		return filepath.Join(home, "Videos")
	}
	if strings.EqualFold(label, filepath.Base(home)) {
		return home
	}
	return ""
}

func extractExistingDirFromText(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Strip common Total Commander / shell trailing wildcard masks like `C:\foo\*.*` or `C:\foo\>`.
	s = strings.TrimSuffix(s, `\*.*`)
	s = strings.TrimSuffix(s, `>`)
	s = strings.TrimSpace(s)
	if filepath.IsAbs(s) {
		clean := filepath.Clean(s)
		if st, err := os.Stat(clean); err == nil && st.IsDir() {
			return clean
		}
	}
	if m := reAbsDirInText.FindStringSubmatch(s); len(m) >= 2 {
		cand := strings.TrimRight(strings.TrimSpace(m[1]), ` >|*`)
		clean := filepath.Clean(cand)
		if st, err := os.Stat(clean); err == nil && st.IsDir() {
			return clean
		}
	}
	return ""
}

var (
	enumFMChildMu  sync.Mutex
	enumFMChildDir string
	enumFMChildCB  = syscall.NewCallback(func(child uintptr, _ uintptr) uintptr {
		cls := windowClassName(child)
		switch cls {
		case "Edit", "Static", "TMyPanel", "TPathPanel", "Window", "dopus.filedisplay":
			if dir := extractExistingDirFromText(windowText(child)); dir != "" {
				enumFMChildDir = dir
				return 0
			}
		}
		return 1
	})
)

func resolveThirdPartyFMPathViaChildControls(hwnd uintptr) string {
	enumFMChildMu.Lock()
	defer enumFMChildMu.Unlock()
	enumFMChildDir = ""
	_, _, _ = procEnumChildWindows.Call(hwnd, enumFMChildCB, 0)
	return enumFMChildDir
}

var (
	enumTopFMMu    sync.Mutex
	enumTopFMHwnds []uintptr
	enumTopFMCB    = syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		if vis, _, _ := procIsWindowVisible.Call(hwnd); vis == 0 {
			return 1
		}
		if _, ok := IsThirdPartyFileManagerHWND(hwnd); ok {
			enumTopFMHwnds = append(enumTopFMHwnds, hwnd)
		}
		return 1
	})
)

// ListThirdPartyFMFolders enumerates visible third-party file manager windows
// (such as Arke, Directory Opus, Total Commander, OneCommander, XYplorer, Files)
// and resolves each window's active local directory.
func ListThirdPartyFMFolders(recentHWND uintptr) []ExplorerFolder {
	enumTopFMMu.Lock()
	enumTopFMHwnds = enumTopFMHwnds[:0]
	_, _, _ = procEnumWindows.Call(enumTopFMCB, 0)
	hwnds := make([]uintptr, len(enumTopFMHwnds))
	copy(hwnds, enumTopFMHwnds)
	enumTopFMMu.Unlock()

	if len(hwnds) == 0 {
		return nil
	}
	out := make([]ExplorerFolder, 0, len(hwnds))
	for _, h := range hwnds {
		dir := ThirdPartyFMFolderForHWND(h)
		if dir == "" {
			continue
		}
		name := filepath.Base(dir)
		if name == "" || name == "." || name == `\` {
			name = dir
		}
		out = append(out, ExplorerFolder{
			HWND:      h,
			Path:      dir,
			Name:      name,
			ActiveTab: true,
		})
	}
	if recentHWND != 0 && len(out) > 1 {
		for i := range out {
			if out[i].HWND == recentHWND && i > 0 {
				item := out[i]
				copy(out[1:i+1], out[0:i])
				out[0] = item
				break
			}
		}
	}
	return out
}
