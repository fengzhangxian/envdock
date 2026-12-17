package winsys

import (
	"errors"
	"fmt"
	"net/url"
	"runtime"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	ole32DLL                 = windows.NewLazySystemDLL("ole32.dll")
	oleaut32DLL              = windows.NewLazySystemDLL("oleaut32.dll")
	user32DLL                = windows.NewLazySystemDLL("user32.dll")
	procCoInitializeEx       = ole32DLL.NewProc("CoInitializeEx")
	procCoUninitialize       = ole32DLL.NewProc("CoUninitialize")
	procCoCreateInstance     = ole32DLL.NewProc("CoCreateInstance")
	procSysAllocString       = oleaut32DLL.NewProc("SysAllocString")
	procSysFreeString        = oleaut32DLL.NewProc("SysFreeString")
	procAllowSetForeground   = user32DLL.NewProc("AllowSetForegroundWindow")
)

const (
	coinitApartmentThreaded = 0x2
	coinitDisableOLE1DDE    = 0x4
	clsctxLocalServer       = 0x4
	rpcEChangedMode         = int32(-2147417850) // 0x80010106
	swcDesktop              = int32(0x08)
	swfoNeedDispatch        = int32(0x01)
	svgioBackground         = uint32(0)
	vtEmpty                 = uint16(0)
	vtI4                    = uint16(3)
	vtBSTR                  = uint16(8)
	dispatchMethod          = uint16(1)
	localeUserDefault       = uint32(0x0400)
	asfwAny                 = ^uint32(0)
)

var (
	clsidShellWindows       = windows.GUID{Data1: 0x9BA05972, Data2: 0xF6A8, Data3: 0x11CF, Data4: [8]byte{0xA4, 0x42, 0x00, 0xA0, 0xC9, 0x0A, 0x8F, 0x39}}
	iidIShellWindows        = windows.GUID{Data1: 0x85CB6900, Data2: 0x4D95, Data3: 0x11CF, Data4: [8]byte{0x96, 0x0C, 0x00, 0x80, 0xC7, 0xF4, 0xEE, 0x85}}
	iidIServiceProvider     = windows.GUID{Data1: 0x6D5140C1, Data2: 0x7436, Data3: 0x11CE, Data4: [8]byte{0x80, 0x34, 0x00, 0xAA, 0x00, 0x60, 0x09, 0xFA}}
	sidSTopLevelBrowser     = windows.GUID{Data1: 0x4C96BE40, Data2: 0x915C, Data3: 0x11CF, Data4: [8]byte{0x99, 0xD3, 0x00, 0xAA, 0x00, 0x4A, 0xE8, 0x37}}
	iidIShellBrowser        = windows.GUID{Data1: 0x000214E2, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIDispatch            = windows.GUID{Data1: 0x00020400, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIShellFolderViewDual = windows.GUID{Data1: 0xE7A1AF80, Data2: 0x4D96, Data3: 0x11CF, Data4: [8]byte{0x96, 0x0C, 0x00, 0x80, 0xC7, 0xF4, 0xEE, 0x85}}
	iidIShellDispatch2      = windows.GUID{Data1: 0xA4C6892C, Data2: 0x3BA9, Data3: 0x11D2, Data4: [8]byte{0x9D, 0xEA, 0x00, 0xC0, 0x4F, 0xB1, 0x61, 0x62}}
	iidNull                 = windows.GUID{}
)

// OpenURL opens an absolute, credential-free HTTP(S) URL in the default browser.
func OpenURL(rawURL string) error {
	address, err := browserURL(rawURL)
	if err != nil {
		return err
	}
	if IsElevated() {
		// Delegate through the desktop explorer.exe shell's COM automation
		// interface (IShellDispatch2::ShellExecute) so the browser launches
		// with the interactive user's unelevated token, without passing the
		// URL through explorer.exe's command-line parser (which misparses
		// query strings, fragments, commas, or long URLs and opens File Explorer).
		if err := shellExecuteViaDesktop(address, "", "", "open", windows.SW_SHOWNORMAL); err != nil {
			return fmt.Errorf("open URL through the desktop shell: %w", err)
		}
		return nil
	}
	if err := windows.ShellExecute(0, windows.StringToUTF16Ptr("open"), windows.StringToUTF16Ptr(address), nil, nil, windows.SW_SHOWNORMAL); err != nil {
		return fmt.Errorf("open URL in default browser: %w", err)
	}
	return nil
}

// LaunchDesktopTarget launches an installed application, shortcut, or
// shell:AppsFolder target. When asAdmin is false and EnvDock is elevated, it
// delegates through the desktop explorer.exe COM object so the target runs at
// medium integrity instead of inheriting administrator privileges.
func LaunchDesktopTarget(target, args, workDir string, asAdmin bool) error {
	target = strings.TrimSpace(target)
	if target == "" || strings.ContainsAny(target, "\x00\r\n") {
		return errors.New("启动目标无效")
	}
	if strings.ContainsAny(args, "\x00\r\n") || strings.ContainsAny(workDir, "\x00\r\n") {
		return errors.New("启动参数或工作目录无效")
	}
	if asAdmin {
		lowTarget := strings.ToLower(target)
		if strings.HasPrefix(lowTarget, "shell:") || strings.HasPrefix(lowTarget, "ms-settings:") || strings.HasSuffix(lowTarget, ".cpl") {
			return errors.New("该系统组件或应用不支持以管理员身份运行")
		}
		var argsPtr, dirPtr *uint16
		var err error
		if args != "" {
			if argsPtr, err = windows.UTF16PtrFromString(args); err != nil {
				return err
			}
		}
		if workDir != "" {
			if dirPtr, err = windows.UTF16PtrFromString(workDir); err != nil {
				return err
			}
		}
		targetPtr, err := windows.UTF16PtrFromString(target)
		if err != nil {
			return err
		}
		if err := windows.ShellExecute(0, windows.StringToUTF16Ptr("runas"), targetPtr, argsPtr, dirPtr, windows.SW_SHOWNORMAL); err != nil {
			return fmt.Errorf("以管理员身份运行失败：%w", err)
		}
		return nil
	}
	if IsElevated() {
		// Pass empty verb so Explorer invokes the target's default shell verb
		// (e.g. "cplopen" for .cpl Control Panel files and "open" for .exe/.msc/.lnk/URIs).
		if err := shellExecuteViaDesktop(target, args, workDir, "", windows.SW_SHOWNORMAL); err != nil {
			return fmt.Errorf("通过桌面启动应用失败：%w", err)
		}
		return nil
	}
	var argsPtr, dirPtr *uint16
	var err error
	if args != "" {
		if argsPtr, err = windows.UTF16PtrFromString(args); err != nil {
			return err
		}
	}
	if workDir != "" {
		if dirPtr, err = windows.UTF16PtrFromString(workDir); err != nil {
			return err
		}
	}
	targetPtr, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	// Pass nil verb so ShellExecute uses the registered default verb (required for .cpl
	// files which register "cplopen" rather than "open", while preserving "open" fallback).
	if err := windows.ShellExecute(0, nil, targetPtr, argsPtr, dirPtr, windows.SW_SHOWNORMAL); err != nil {
		return fmt.Errorf("启动应用失败：%w", err)
	}
	return nil
}

// OpenPath opens a local file or folder with its default handler without
// propagating administrator privileges when EnvDock is elevated.
func OpenPath(path string) error {
	path = strings.TrimSpace(path)
	if path == "" || strings.ContainsAny(path, "\x00\r\n") {
		return errors.New("路径无效")
	}
	return LaunchDesktopTarget(path, "", "", false)
}

// RevealInExplorer opens File Explorer and highlights the given file or folder.
func RevealInExplorer(path string) error {
	path = strings.TrimSpace(path)
	if path == "" || strings.ContainsAny(path, "\x00\r\n\"") {
		return errors.New("路径无效")
	}
	winDir, err := windows.GetWindowsDirectory()
	if err != nil {
		return fmt.Errorf("定位 Windows 目录失败：%w", err)
	}
	explorer := winDir + `\explorer.exe`
	arg := `/select,"` + path + `"`
	if IsElevated() {
		if err := shellExecuteViaDesktop(explorer, arg, "", "open", windows.SW_SHOWNORMAL); err != nil {
			return fmt.Errorf("打开所在文件夹失败：%w", err)
		}
		return nil
	}
	if err := windows.ShellExecute(0, windows.StringToUTF16Ptr("open"), windows.StringToUTF16Ptr(explorer), windows.StringToUTF16Ptr(arg), nil, windows.SW_SHOWNORMAL); err != nil {
		return fmt.Errorf("打开所在文件夹失败：%w", err)
	}
	return nil
}

func browserURL(rawURL string) (string, error) {
	if !utf8.ValidString(rawURL) || strings.ContainsAny(rawURL, "\\\"") || strings.ContainsFunc(rawURL, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return "", errors.New("invalid browser URL")
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil {
		return "", errors.New("browser URL must be an absolute HTTP(S) URL without credentials")
	}
	return parsed.String(), nil
}

type comVariant struct {
	vt        uint16
	reserved1 uint16
	reserved2 uint16
	reserved3 uint16
	val       uintptr
	val2      uintptr
}

type comDispParams struct {
	rgvarg            *comVariant
	rgdispidNamedArgs *int32
	cArgs             uint32
	cNamedArgs        uint32
}

type iUnknownVtbl struct {
	queryInterface uintptr
	addRef         uintptr
	release        uintptr
}

type iDispatchVtbl struct {
	iUnknownVtbl
	getTypeInfoCount uintptr
	getTypeInfo      uintptr
	getIDsOfNames    uintptr
	invoke           uintptr
}

type iShellWindowsVtbl struct {
	iDispatchVtbl
	getCount        uintptr
	item            uintptr
	newEnum         uintptr
	register        uintptr
	registerPending uintptr
	revoke          uintptr
	onNavigate      uintptr
	onActivated     uintptr
	findWindowSW    uintptr
}

type iServiceProviderVtbl struct {
	iUnknownVtbl
	queryService uintptr
}

type iShellBrowserVtbl struct {
	iUnknownVtbl
	getWindow            uintptr
	contextSensitiveHelp uintptr
	insertMenusSB        uintptr
	setMenuSB            uintptr
	removeMenusSB        uintptr
	setStatusTextSB      uintptr
	enableModelessSB     uintptr
	translateAccelerator uintptr
	browseObject         uintptr
	getViewStateStream   uintptr
	getControlWindow     uintptr
	sendControlMsg       uintptr
	queryActiveShellView uintptr
}

type iShellViewVtbl struct {
	iUnknownVtbl
	getWindow            uintptr
	contextSensitiveHelp uintptr
	translateAccelerator uintptr
	enableModeless       uintptr
	uiActivate           uintptr
	refresh              uintptr
	createViewWindow     uintptr
	destroyViewWindow    uintptr
	getCurrentInfo       uintptr
	addPropertySheetPage uintptr
	saveViewState        uintptr
	selectItem           uintptr
	getItemObject        uintptr
}

type iShellFolderViewDualVtbl struct {
	iDispatchVtbl
	getApplication uintptr
}

type iUnknown struct{ vtbl *iUnknownVtbl }
type iDispatch struct{ vtbl *iDispatchVtbl }
type iShellWindows struct{ vtbl *iShellWindowsVtbl }
type iServiceProvider struct{ vtbl *iServiceProviderVtbl }
type iShellBrowser struct{ vtbl *iShellBrowserVtbl }
type iShellView struct{ vtbl *iShellViewVtbl }
type iShellFolderViewDual struct{ vtbl *iShellFolderViewDualVtbl }

func comRelease(obj unsafe.Pointer) {
	if obj == nil {
		return
	}
	u := (*iUnknown)(obj)
	_, _, _ = syscall.SyscallN(u.vtbl.release, uintptr(obj))
}

func comQueryInterface(obj unsafe.Pointer, riid *windows.GUID) (unsafe.Pointer, error) {
	u := (*iUnknown)(obj)
	var out unsafe.Pointer
	r1, _, _ := syscall.SyscallN(
		u.vtbl.queryInterface,
		uintptr(obj),
		uintptr(unsafe.Pointer(riid)),
		uintptr(unsafe.Pointer(&out)),
	)
	if hr := int32(r1); hr < 0 {
		return nil, formatHRESULT("QueryInterface", hr)
	}
	if out == nil {
		return nil, errors.New("QueryInterface returned nil object")
	}
	return out, nil
}

func formatHRESULT(op string, hr int32) error {
	return fmt.Errorf("%s failed (HRESULT 0x%08X)", op, uint32(hr))
}

func allocBSTR(s string) (uintptr, error) {
	p, err := windows.UTF16PtrFromString(s)
	if err != nil {
		return 0, err
	}
	bstr, _, _ := procSysAllocString.Call(uintptr(unsafe.Pointer(p)))
	if bstr == 0 {
		return 0, errors.New("SysAllocString returned null")
	}
	return bstr, nil
}

func freeBSTR(bstr uintptr) {
	if bstr != 0 {
		_, _, _ = procSysFreeString.Call(bstr)
	}
}

func shellExecuteViaDesktop(target, args, workDir, verb string, show int32) error {
	errCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		errCh <- withDesktopShellDispatch(func(shellDisp *iDispatch, execDispID int32) error {
			// Allow the target window launched by explorer.exe to take foreground focus.
			_, _, _ = procAllowSetForeground.Call(uintptr(asfwAny))
			return invokeDesktopShellExecuteFull(shellDisp, execDispID, target, args, workDir, verb, show)
		})
	}()
	return <-errCh
}

// withDesktopShellDispatch connects to the active desktop explorer.exe's
// IShellDispatch2 automation object and resolves its ShellExecute DISPID on
// the current COM STA thread.
func withDesktopShellDispatch(fn func(shellDisp *iDispatch, execDispID int32) error) error {
	r1, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded|coinitDisableOLE1DDE)
	hrInit := int32(r1)
	if hrInit < 0 && hrInit != rpcEChangedMode {
		return formatHRESULT("CoInitializeEx", hrInit)
	}
	if hrInit >= 0 {
		defer procCoUninitialize.Call()
	}

	var shellWindowsPtr unsafe.Pointer
	r1, _, _ = procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidShellWindows)),
		0,
		clsctxLocalServer,
		uintptr(unsafe.Pointer(&iidIShellWindows)),
		uintptr(unsafe.Pointer(&shellWindowsPtr)),
	)
	if hr := int32(r1); hr < 0 {
		return formatHRESULT("CoCreateInstance(ShellWindows)", hr)
	}
	if shellWindowsPtr == nil {
		return errors.New("ShellWindows instance is nil")
	}
	defer comRelease(shellWindowsPtr)
	shellWindows := (*iShellWindows)(shellWindowsPtr)

	var vtLoc, vtRoot comVariant
	var hwnd int32
	var desktopDisp *iDispatch
	r1, _, _ = syscall.SyscallN(
		shellWindows.vtbl.findWindowSW,
		uintptr(shellWindowsPtr),
		uintptr(unsafe.Pointer(&vtLoc)),
		uintptr(unsafe.Pointer(&vtRoot)),
		uintptr(swcDesktop),
		uintptr(unsafe.Pointer(&hwnd)),
		uintptr(swfoNeedDispatch),
		uintptr(unsafe.Pointer(&desktopDisp)),
	)
	if hr := int32(r1); hr != 0 {
		return formatHRESULT("IShellWindows.FindWindowSW(SWC_DESKTOP)", hr)
	}
	if desktopDisp == nil {
		return errors.New("desktop shell window dispatch is nil")
	}
	defer comRelease(unsafe.Pointer(desktopDisp))

	spPtr, err := comQueryInterface(unsafe.Pointer(desktopDisp), &iidIServiceProvider)
	if err != nil {
		return fmt.Errorf("desktop IServiceProvider: %w", err)
	}
	defer comRelease(spPtr)
	sp := (*iServiceProvider)(spPtr)

	var browserPtr unsafe.Pointer
	r1, _, _ = syscall.SyscallN(
		sp.vtbl.queryService,
		uintptr(spPtr),
		uintptr(unsafe.Pointer(&sidSTopLevelBrowser)),
		uintptr(unsafe.Pointer(&iidIShellBrowser)),
		uintptr(unsafe.Pointer(&browserPtr)),
	)
	if hr := int32(r1); hr < 0 {
		return formatHRESULT("IServiceProvider.QueryService(SID_STopLevelBrowser)", hr)
	}
	if browserPtr == nil {
		return errors.New("desktop IShellBrowser is nil")
	}
	defer comRelease(browserPtr)
	browser := (*iShellBrowser)(browserPtr)

	var view *iShellView
	r1, _, _ = syscall.SyscallN(
		browser.vtbl.queryActiveShellView,
		uintptr(browserPtr),
		uintptr(unsafe.Pointer(&view)),
	)
	if hr := int32(r1); hr < 0 {
		return formatHRESULT("IShellBrowser.QueryActiveShellView", hr)
	}
	if view == nil {
		return errors.New("desktop IShellView is nil")
	}
	defer comRelease(unsafe.Pointer(view))

	var bgDispPtr unsafe.Pointer
	r1, _, _ = syscall.SyscallN(
		view.vtbl.getItemObject,
		uintptr(unsafe.Pointer(view)),
		uintptr(svgioBackground),
		uintptr(unsafe.Pointer(&iidIDispatch)),
		uintptr(unsafe.Pointer(&bgDispPtr)),
	)
	if hr := int32(r1); hr < 0 {
		return formatHRESULT("IShellView.GetItemObject(IDispatch)", hr)
	}
	if bgDispPtr == nil {
		return errors.New("desktop background IDispatch is nil")
	}
	defer comRelease(bgDispPtr)

	folderViewPtr, err := comQueryInterface(bgDispPtr, &iidIShellFolderViewDual)
	if err != nil {
		return fmt.Errorf("desktop IShellFolderViewDual: %w", err)
	}
	defer comRelease(folderViewPtr)
	folderView := (*iShellFolderViewDual)(folderViewPtr)

	var appDisp *iDispatch
	r1, _, _ = syscall.SyscallN(
		folderView.vtbl.getApplication,
		uintptr(folderViewPtr),
		uintptr(unsafe.Pointer(&appDisp)),
	)
	if hr := int32(r1); hr < 0 {
		return formatHRESULT("IShellFolderViewDual.get_Application", hr)
	}
	if appDisp == nil {
		return errors.New("desktop Shell Application dispatch is nil")
	}
	defer comRelease(unsafe.Pointer(appDisp))

	shellDispPtr, err := comQueryInterface(unsafe.Pointer(appDisp), &iidIShellDispatch2)
	if err != nil {
		return fmt.Errorf("desktop IShellDispatch2: %w", err)
	}
	defer comRelease(shellDispPtr)
	shellDisp := (*iDispatch)(shellDispPtr)

	methodName, err := windows.UTF16PtrFromString("ShellExecute")
	if err != nil {
		return err
	}
	var dispID int32
	r1, _, _ = syscall.SyscallN(
		shellDisp.vtbl.getIDsOfNames,
		uintptr(shellDispPtr),
		uintptr(unsafe.Pointer(&iidNull)),
		uintptr(unsafe.Pointer(&methodName)),
		1,
		uintptr(localeUserDefault),
		uintptr(unsafe.Pointer(&dispID)),
	)
	if hr := int32(r1); hr < 0 {
		return formatHRESULT("IShellDispatch2.GetIDsOfNames(ShellExecute)", hr)
	}

	return fn(shellDisp, dispID)
}

func invokeDesktopShellExecute(shellDisp *iDispatch, execDispID int32, target string, show int32) error {
	return invokeDesktopShellExecuteFull(shellDisp, execDispID, target, "", "", "open", show)
}

func invokeDesktopShellExecuteFull(shellDisp *iDispatch, execDispID int32, target, cmdArgs, workDir, verb string, show int32) error {
	bstrFile, err := allocBSTR(target)
	if err != nil {
		return err
	}
	defer freeBSTR(bstrFile)

	var vArgs comVariant
	if cmdArgs != "" {
		bstrArgs, err := allocBSTR(cmdArgs)
		if err != nil {
			return err
		}
		defer freeBSTR(bstrArgs)
		vArgs = comVariant{vt: vtBSTR, val: bstrArgs}
	}

	var vDir comVariant
	if workDir != "" {
		bstrDir, err := allocBSTR(workDir)
		if err != nil {
			return err
		}
		defer freeBSTR(bstrDir)
		vDir = comVariant{vt: vtBSTR, val: bstrDir}
	}

	var vVerb comVariant
	if verb != "" {
		bstrVerb, err := allocBSTR(verb)
		if err != nil {
			return err
		}
		defer freeBSTR(bstrVerb)
		vVerb = comVariant{vt: vtBSTR, val: bstrVerb}
	}

	// IDispatch::Invoke receives arguments in reverse order of:
	// ShellExecute(File, vArgs, vDir, vOperation, vShow)
	args := [5]comVariant{
		{vt: vtI4, val: uintptr(uint32(show))},
		vVerb,
		vDir,
		vArgs,
		{vt: vtBSTR, val: bstrFile},
	}
	params := comDispParams{
		rgvarg: &args[0],
		cArgs:  uint32(len(args)),
	}
	var argErr uint32
	r1, _, _ := syscall.SyscallN(
		shellDisp.vtbl.invoke,
		uintptr(unsafe.Pointer(shellDisp)),
		uintptr(uint32(execDispID)),
		uintptr(unsafe.Pointer(&iidNull)),
		uintptr(localeUserDefault),
		uintptr(dispatchMethod),
		uintptr(unsafe.Pointer(&params)),
		0,
		0,
		uintptr(unsafe.Pointer(&argErr)),
	)
	runtime.KeepAlive(args)
	if hr := int32(r1); hr < 0 {
		return fmt.Errorf("IShellDispatch2.ShellExecute failed (HRESULT 0x%08X, argErr %d)", uint32(hr), argErr)
	}
	return nil
}
