package winsys

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// InstalledEditor describes a local code/text editor detected on the machine.
type InstalledEditor struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"`
}

var (
	procSHObjectProperties = shell32DLL.NewProc("SHObjectProperties")
	procGetDriveTypeW      = kernel32DLL.NewProc("GetDriveTypeW")
	procCreatePopupMenu    = user32DLL.NewProc("CreatePopupMenu")
	procDestroyMenu        = user32DLL.NewProc("DestroyMenu")
	procTrackPopupMenuEx   = user32DLL.NewProc("TrackPopupMenuEx")
	procSetForegroundWin2  = user32DLL.NewProc("SetForegroundWindow")
	procPostMessageCtx     = user32DLL.NewProc("PostMessageW")
	procDefWindowProcCtx   = user32DLL.NewProc("DefWindowProcW")
	procRegisterClassCtx   = user32DLL.NewProc("RegisterClassExW")
	procCreateWindowCtx    = user32DLL.NewProc("CreateWindowExW")
	procDestroyWindowCtx   = user32DLL.NewProc("DestroyWindow")
)

const (
	driveFixed           = 3
	fofSilent            = 0x0004
	fofNoConfirmation    = 0x0010
	fofAllowUndo         = 0x0040
	fofNoErrorUI         = 0x0400
	fofxRecycleOnDelete  = 0x00080000
	fofxEarlyFailure     = 0x00100000
	shopFilePath         = 0x00000002
	cmfNormal            = 0x00000000
	cmfExplore           = 0x00000004
	tpmReturnCmd         = 0x0100
	tpmRightButton       = 0x0002
	tpmLeftAlign         = 0x0000
	tpmTopAlign          = 0x0000
	wmInitMenuPopup      = 0x0117
	wmDrawItem           = 0x002B
	wmMeasureItem        = 0x002C
	wmMenuChar           = 0x0120
	wmNull               = 0x0000
	ctxMenuFirstID       = 1
	ctxMenuLastID        = 0x7FFF
)

var (
	iidIContextMenu    = windows.GUID{Data1: 0x000214E4, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIContextMenu2   = windows.GUID{Data1: 0x000214F4, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIContextMenu3   = windows.GUID{Data1: 0xBCFCE0A0, Data2: 0xEC17, Data3: 0x11D0, Data4: [8]byte{0x8D, 0x10, 0x00, 0xA0, 0xC9, 0x0F, 0x27, 0x19}}
	clsidFileOperation = windows.GUID{Data1: 0x3AD05575, Data2: 0x8857, Data3: 0x4850, Data4: [8]byte{0x92, 0x77, 0x11, 0xB8, 0x5B, 0xDB, 0x8E, 0x09}}
	iidIFileOperation  = windows.GUID{Data1: 0x947AAB5F, Data2: 0x0A5C, Data3: 0x4C13, Data4: [8]byte{0xB4, 0xD6, 0x4B, 0xF7, 0x83, 0x6F, 0xC9, 0xF8}}
)

type iFileOperationVtbl struct {
	iUnknownVtbl
	advise                  uintptr
	unadvise                uintptr
	setOperationFlags       uintptr
	setProgressMessage      uintptr
	setProgressDialog       uintptr
	setProperties           uintptr
	setOwnerWindow          uintptr
	applyPropertiesToItem   uintptr
	applyPropertiesToItems  uintptr
	renameItem              uintptr
	renameItems             uintptr
	moveItem                uintptr
	moveItems               uintptr
	copyItem                uintptr
	copyItems               uintptr
	deleteItem              uintptr
	deleteItems             uintptr
	newItem                 uintptr
	performOperations       uintptr
	getAnyOperationsAborted uintptr
}

type iFileOperation struct{ vtbl *iFileOperationVtbl }

type iContextMenuVtbl struct {
	iUnknownVtbl
	queryContextMenu uintptr
	invokeCommand    uintptr
	getCommandString uintptr
}

type iContextMenu struct{ vtbl *iContextMenuVtbl }

type iContextMenu2Vtbl struct {
	iContextMenuVtbl
	handleMenuMsg uintptr
}

type iContextMenu2 struct{ vtbl *iContextMenu2Vtbl }

type iContextMenu3Vtbl struct {
	iContextMenu2Vtbl
	handleMenuMsg2 uintptr
}

type iContextMenu3 struct{ vtbl *iContextMenu3Vtbl }

type cmInvokeCommandInfoEx struct {
	cbSize       uint32
	fMask        uint32
	hwnd         uintptr
	lpVerb       uintptr
	lpParameters uintptr
	lpDirectory  uintptr
	nShow        int32
	dwHotKey     uint32
	hIcon        uintptr
	lpTitle      uintptr
	lpVerbW      uintptr
	lpParamsW    uintptr
	lpDirW       uintptr
	lpTitleW     uintptr
	ptInvokeX    int32
	ptInvokeY    int32
}

const cmicMaskUnicode = 0x00004000

var (
	defaultPriorityDirsOnce sync.Once
	defaultPriorityDirsVal  []string
)

// DefaultPriorityDirs returns existing standard user folders (Desktop,
// Documents, Downloads) for initial file-search ranking defaults.
func DefaultPriorityDirs() []string {
	defaultPriorityDirsOnce.Do(func() {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return
		}
		candidates := []string{
			filepath.Join(home, "Desktop"),
			filepath.Join(home, "Documents"),
			filepath.Join(home, "Downloads"),
		}
		out := make([]string, 0, len(candidates))
		seen := make(map[string]bool)
		for _, dir := range candidates {
			clean := filepath.Clean(dir)
			key := strings.ToLower(clean)
			if seen[key] {
				continue
			}
			if st, err := os.Stat(clean); err == nil && st.IsDir() {
				seen[key] = true
				out = append(out, clean)
			}
		}
		defaultPriorityDirsVal = out
	})
	if len(defaultPriorityDirsVal) == 0 {
		return nil
	}
	cp := make([]string, len(defaultPriorityDirsVal))
	copy(cp, defaultPriorityDirsVal)
	return cp
}

var (
	editorsCacheMu    sync.Mutex
	editorsCached     bool
	editorsAppsSeeded bool
	editorsList       []InstalledEditor
)

// DetectInstalledEditors finds commonly used code and text editors available on
// this machine (VS Code, Cursor, Antigravity, Windsurf, Trae, Notepad++, Sublime Text, Notepad).
func DetectInstalledEditors() []InstalledEditor {
	editorsCacheMu.Lock()
	if editorsCached {
		cp := make([]InstalledEditor, len(editorsList))
		copy(cp, editorsList)
		editorsCacheMu.Unlock()
		return cp
	}
	editorsCacheMu.Unlock()
	return detectInstalledEditors(nil, false)
}

// DetectInstalledEditorsWithApps returns cached editors immediately once seeded
// with discovered apps, avoiding repeated os.Stat / PATH scans on every Alt+Space.
func DetectInstalledEditorsWithApps(apps []InstalledApp) []InstalledEditor {
	editorsCacheMu.Lock()
	if editorsCached && (len(apps) == 0 || editorsAppsSeeded) {
		cp := make([]InstalledEditor, len(editorsList))
		copy(cp, editorsList)
		editorsCacheMu.Unlock()
		return cp
	}
	editorsCacheMu.Unlock()
	return detectInstalledEditors(apps, true)
}

// RefreshInstalledEditorsWithApps forces a fresh editor probe whenever the
// background installed-app index refreshes.
func RefreshInstalledEditorsWithApps(apps []InstalledApp) []InstalledEditor {
	return detectInstalledEditors(apps, true)
}

func detectInstalledEditors(apps []InstalledApp, forceRefresh bool) []InstalledEditor {
	if !forceRefresh {
		editorsCacheMu.Lock()
		if editorsCached {
			cp := make([]InstalledEditor, len(editorsList))
			copy(cp, editorsList)
			editorsCacheMu.Unlock()
			return cp
		}
		editorsCacheMu.Unlock()
	}

	localAppData := os.Getenv("LOCALAPPDATA")
	progFiles := os.Getenv("ProgramFiles")
	progFiles86 := os.Getenv("ProgramFiles(x86)")
	winDir := os.Getenv("WINDIR")
	if winDir == "" {
		winDir = `C:\Windows`
	}

	type spec struct {
		id         string
		name       string
		exeNames   []string
		pathBins   []string
		candidates []string
	}
	specs := []spec{
		{
			id:       "vscode",
			name:     "VS Code",
			exeNames: []string{"code.exe"},
			pathBins: []string{"code.exe", "code.cmd"},
			candidates: []string{
				filepath.Join(localAppData, `Programs\Microsoft VS Code\Code.exe`),
				filepath.Join(progFiles, `Microsoft VS Code\Code.exe`),
			},
		},
		{
			id:       "cursor",
			name:     "Cursor",
			exeNames: []string{"cursor.exe"},
			pathBins: []string{"cursor.exe", "cursor.cmd"},
			candidates: []string{
				filepath.Join(localAppData, `Programs\cursor\Cursor.exe`),
				filepath.Join(progFiles, `cursor\Cursor.exe`),
			},
		},
		{
			id:       "antigravity",
			name:     "Antigravity",
			exeNames: []string{"antigravity.exe"},
			pathBins: []string{"antigravity.exe", "antigravity.cmd"},
			candidates: []string{
				filepath.Join(localAppData, `Programs\antigravity\Antigravity.exe`),
				filepath.Join(progFiles, `antigravity\Antigravity.exe`),
			},
		},
		{
			id:       "windsurf",
			name:     "Windsurf",
			exeNames: []string{"windsurf.exe"},
			pathBins: []string{"windsurf.exe", "windsurf.cmd"},
			candidates: []string{
				filepath.Join(localAppData, `Programs\Windsurf\Windsurf.exe`),
			},
		},
		{
			id:       "trae",
			name:     "Trae",
			exeNames: []string{"trae.exe"},
			pathBins: []string{"trae.exe", "trae.cmd"},
			candidates: []string{
				filepath.Join(localAppData, `Programs\Trae\Trae.exe`),
				filepath.Join(progFiles, `Trae\Trae.exe`),
			},
		},
		{
			id:       "notepadpp",
			name:     "Notepad++",
			exeNames: []string{"notepad++.exe"},
			pathBins: []string{"notepad++.exe"},
			candidates: []string{
				filepath.Join(progFiles, `Notepad++\notepad++.exe`),
				filepath.Join(progFiles86, `Notepad++\notepad++.exe`),
			},
		},
		{
			id:       "sublime",
			name:     "Sublime Text",
			exeNames: []string{"sublime_text.exe"},
			pathBins: []string{"subl.exe", "sublime_text.exe"},
			candidates: []string{
				filepath.Join(progFiles, `Sublime Text\sublime_text.exe`),
				filepath.Join(progFiles, `Sublime Text 3\sublime_text.exe`),
			},
		},
		{
			id:       "notepad",
			name:     "记事本",
			exeNames: []string{"notepad.exe"},
			pathBins: []string{"notepad.exe"},
			candidates: []string{
				filepath.Join(winDir, `System32\notepad.exe`),
			},
		},
	}

	// Filter discovered apps to only known editor basenames before calling os.Stat.
	wantedExes := make(map[string]bool, len(specs))
	for _, sp := range specs {
		for _, exe := range sp.exeNames {
			wantedExes[exe] = true
		}
	}
	appByExe := make(map[string]string, len(specs))
	for _, a := range apps {
		for _, raw := range []string{a.TargetPath, a.Launch} {
			p := strings.TrimSpace(raw)
			if p == "" || !filepath.IsAbs(p) {
				continue
			}
			base := strings.ToLower(filepath.Base(p))
			if !wantedExes[base] {
				continue
			}
			if _, exists := appByExe[base]; exists {
				continue
			}
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				appByExe[base] = p
			}
		}
	}

	found := make([]InstalledEditor, 0, len(specs))
	for _, sp := range specs {
		var resolved string
		for _, cand := range sp.candidates {
			if cand == "" {
				continue
			}
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				resolved = cand
				break
			}
		}
		if resolved == "" {
			for _, exe := range sp.exeNames {
				if p, ok := appByExe[exe]; ok && p != "" {
					resolved = p
					break
				}
			}
		}
		if resolved == "" {
			for _, exe := range sp.exeNames {
				if p := lookupRegistryAppPath(exe); p != "" {
					resolved = p
					break
				}
			}
		}
		if resolved == "" {
			for _, bin := range sp.pathBins {
				if p, err := exec.LookPath(bin); err == nil && p != "" {
					// Resolve Electron CLI shims (e.g. bin\code.cmd or resources\app\bin\cursor.cmd)
					// to the real GUI executable when present so launching avoids a console flash.
					if strings.HasSuffix(strings.ToLower(p), ".cmd") {
						if guiExe := resolveCmdShimToExe(p, sp.exeNames); guiExe != "" {
							resolved = guiExe
							break
						}
					}
					resolved = p
					break
				}
			}
		}
		if resolved != "" {
			found = append(found, InstalledEditor{ID: sp.id, Name: sp.name, Path: resolved})
		}
	}

	editorsCacheMu.Lock()
	editorsList = found
	editorsCached = true
	if len(apps) > 0 {
		editorsAppsSeeded = true
	}
	cp := make([]InstalledEditor, len(found))
	copy(cp, found)
	editorsCacheMu.Unlock()
	return cp
}

func resolveCmdShimToExe(cmdPath string, exeNames []string) string {
	dir := filepath.Dir(cmdPath)
	for up := 0; up < 4; up++ {
		parent := filepath.Dir(dir)
		if parent == "" || parent == dir {
			break
		}
		dir = parent
		for _, exe := range exeNames {
			cand := filepath.Join(dir, exe)
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				return cand
			}
		}
	}
	return ""
}

func lookupRegistryAppPath(exeName string) string {
	sub := `SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\` + exeName
	for _, root := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
		k, err := registry.OpenKey(root, sub, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		val, _, err := k.GetStringValue("")
		k.Close()
		if err != nil {
			continue
		}
		p := strings.Trim(strings.TrimSpace(val), `"`)
		if p == "" {
			continue
		}
		if expanded, expErr := registry.ExpandString(p); expErr == nil && expanded != "" {
			p = expanded
		}
		if filepath.IsAbs(p) {
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p
			}
		}
	}
	return ""
}

// quoteWinArg quotes a filesystem path for CommandLineToArgvW, doubling any
// trailing backslashes (such as drive roots "C:\") so they do not escape the
// closing quote.
func quoteWinArg(s string) string {
	backslashes := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\\'; i-- {
		backslashes++
	}
	if backslashes == 0 {
		return `"` + s + `"`
	}
	return `"` + s + strings.Repeat(`\`, backslashes) + `"`
}

// OpenWithEditor launches the requested detected editor with targetPath.
func OpenWithEditor(editorID, targetPath string) error {
	return OpenFilesWithEditor(editorID, []string{targetPath})
}

// OpenFilesWithEditor launches the requested detected editor with one or more
// target files/folders.
func OpenFilesWithEditor(editorID string, targetPaths []string) error {
	cleanPaths, err := normalizeExistingLocalPaths(targetPaths, 50)
	if err != nil {
		return err
	}
	for _, p := range cleanPaths {
		if strings.ContainsRune(p, '"') {
			return errors.New("文件路径无效")
		}
	}
	editors := DetectInstalledEditors()
	var chosen *InstalledEditor
	for i := range editors {
		if editors[i].ID == editorID {
			chosen = &editors[i]
			break
		}
	}
	if chosen == nil {
		return errors.New("未找到指定的编辑器")
	}
	workDir := cleanPaths[0]
	if st, err := os.Stat(cleanPaths[0]); err == nil && !st.IsDir() {
		workDir = filepath.Dir(cleanPaths[0])
	}
	quoted := make([]string, 0, len(cleanPaths))
	for _, p := range cleanPaths {
		quoted = append(quoted, quoteWinArg(p))
	}
	return LaunchDesktopTarget(chosen.Path, strings.Join(quoted, " "), workDir, false)
}

// OpenInTerminal opens Windows Terminal, PowerShell 7, or cmd.exe in dir
// (or the parent directory if path is a file) at Medium Integrity.
func OpenInTerminal(path string) error {
	clean := filepath.Clean(strings.TrimSpace(path))
	if clean == "" || !filepath.IsAbs(clean) || strings.ContainsAny(clean, "\x00\r\n\"") {
		return errors.New("路径无效")
	}
	st, err := os.Stat(clean)
	if err != nil {
		return errors.New("路径不存在")
	}
	dir := clean
	if !st.IsDir() {
		dir = filepath.Dir(clean)
	}
	if wt, err := exec.LookPath("wt.exe"); err == nil && wt != "" {
		return LaunchDesktopTarget(wt, `-d `+quoteWinArg(dir), dir, false)
	}
	if pwsh, err := exec.LookPath("pwsh.exe"); err == nil && pwsh != "" {
		return LaunchDesktopTarget(pwsh, `-NoExit`, dir, false)
	}
	comspec := os.Getenv("COMSPEC")
	if comspec == "" {
		comspec = `C:\Windows\System32\cmd.exe`
	}
	return LaunchDesktopTarget(comspec, `/K`, dir, false)
}

// OpenWithDialog opens the native Windows "Open with" dialog for a file.
func OpenWithDialog(path string) error {
	clean := filepath.Clean(strings.TrimSpace(path))
	if clean == "" || !filepath.IsAbs(clean) || strings.ContainsAny(clean, "\x00\r\n\"") {
		return errors.New("文件路径无效")
	}
	if _, err := os.Stat(clean); err != nil {
		return errors.New("文件不存在")
	}
	winDir := os.Getenv("WINDIR")
	if winDir == "" {
		winDir = `C:\Windows`
	}
	rundll := filepath.Join(winDir, `System32\rundll32.exe`)
	return LaunchDesktopTarget(rundll, `shell32.dll,OpenAs_RunDLL `+clean, filepath.Dir(clean), false)
}

// OpenFileProperties opens the native Windows Properties dialog for a file or folder.
func OpenFileProperties(path string) error {
	clean := filepath.Clean(strings.TrimSpace(path))
	if clean == "" || !filepath.IsAbs(clean) || strings.ContainsAny(clean, "\x00\r\n\"") {
		return errors.New("路径无效")
	}
	if _, err := os.Stat(clean); err != nil {
		return errors.New("文件或目录不存在")
	}
	if IsElevated() {
		return defaultDragBroker.openProperties(clean)
	}
	return openPropertiesInCurrentProcess(clean)
}

func openPropertiesInCurrentProcess(clean string) error {
	errCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		r1, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded|coinitDisableOLE1DDE)
		if int32(r1) >= 0 {
			defer procCoUninitialize.Call()
		}
		wpath, err := windows.UTF16PtrFromString(clean)
		if err != nil {
			errCh <- err
			return
		}
		ok, _, _ := procSHObjectProperties.Call(0, shopFilePath, uintptr(unsafe.Pointer(wpath)), 0)
		runtime.KeepAlive(wpath)
		if ok == 0 {
			errCh <- errors.New("打开系统属性窗口失败")
			return
		}
		errCh <- nil
	}()
	return <-errCh
}

// MoveToRecycleBin safely moves a single file or folder to the Windows Recycle Bin.
func MoveToRecycleBin(path string) error {
	return MoveFilesToRecycleBin([]string{path})
}

// MoveFilesToRecycleBin safely moves one or more files/folders to the Windows
// Recycle Bin in a single atomic COM IFileOperation batch (single Undo entry).
// Refuses UNC shares, drive roots, and non-fixed drives so items are never
// silently permanently deleted.
func MoveFilesToRecycleBin(paths []string) error {
	cleanPaths, err := normalizeExistingLocalPaths(paths, 200)
	if err != nil {
		return err
	}
	for _, clean := range cleanPaths {
		if strings.HasPrefix(clean, `\\`) {
			return errors.New("网络共享路径不支持回收站，为防止永久删除已中止")
		}
		if len(clean) <= 3 && strings.HasSuffix(clean, `\`) {
			return errors.New("不支持删除磁盘根目录")
		}
		vol := filepath.VolumeName(clean)
		if len(vol) == 2 && vol[1] == ':' {
			rootPtr, _ := windows.UTF16PtrFromString(vol + `\`)
			dt, _, _ := procGetDriveTypeW.Call(uintptr(unsafe.Pointer(rootPtr)))
			if dt != driveFixed {
				return errors.New("该磁盘不支持回收站，为防止永久删除已中止")
			}
		}
	}

	errCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		r1, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded|coinitDisableOLE1DDE)
		hrInit := int32(r1)
		if hrInit < 0 && hrInit != rpcEChangedMode {
			errCh <- formatHRESULT("CoInitializeEx(recycle)", hrInit)
			return
		}
		if hrInit >= 0 {
			defer procCoUninitialize.Call()
		}

		var opPtr unsafe.Pointer
		r1, _, _ = procCoCreateInstance.Call(
			uintptr(unsafe.Pointer(&clsidFileOperation)),
			0,
			clsctxInprocServer,
			uintptr(unsafe.Pointer(&iidIFileOperation)),
			uintptr(unsafe.Pointer(&opPtr)),
		)
		if int32(r1) < 0 || opPtr == nil {
			errCh <- formatHRESULT("CoCreateInstance(IFileOperation)", int32(r1))
			return
		}
		defer comRelease(opPtr)
		op := (*iFileOperation)(opPtr)

		flags := uintptr(fofAllowUndo | fofxRecycleOnDelete | fofNoConfirmation | fofSilent | fofNoErrorUI | fofxEarlyFailure)
		r1, _, _ = syscall.SyscallN(op.vtbl.setOperationFlags, uintptr(opPtr), flags)
		if int32(r1) < 0 {
			errCh <- formatHRESULT("IFileOperation.SetOperationFlags", int32(r1))
			return
		}

		for _, clean := range cleanPaths {
			wpath, err := windows.UTF16PtrFromString(clean)
			if err != nil {
				errCh <- err
				return
			}
			var itemPtr unsafe.Pointer
			r1, _, _ = procSHCreateItemFromParsingName.Call(
				uintptr(unsafe.Pointer(wpath)),
				0,
				uintptr(unsafe.Pointer(&iidIShellItem)),
				uintptr(unsafe.Pointer(&itemPtr)),
			)
			runtime.KeepAlive(wpath)
			if int32(r1) < 0 || itemPtr == nil {
				errCh <- formatHRESULT("SHCreateItemFromParsingName(recycle)", int32(r1))
				return
			}
			r1, _, _ = syscall.SyscallN(op.vtbl.deleteItem, uintptr(opPtr), uintptr(itemPtr), 0)
			comRelease(itemPtr)
			if int32(r1) < 0 {
				errCh <- formatHRESULT("IFileOperation.DeleteItem", int32(r1))
				return
			}
		}
		r1, _, _ = syscall.SyscallN(op.vtbl.performOperations, uintptr(opPtr))
		if int32(r1) < 0 {
			errCh <- fmt.Errorf("移至回收站失败（未永久删除）：%w", formatHRESULT("IFileOperation.PerformOperations", int32(r1)))
			return
		}
		var aborted int32
		_, _, _ = syscall.SyscallN(op.vtbl.getAnyOperationsAborted, uintptr(opPtr), uintptr(unsafe.Pointer(&aborted)))
		if aborted != 0 {
			errCh <- errors.New("移至回收站操作已中止")
			return
		}
		errCh <- nil
	}()
	return <-errCh
}

// ShowNativeContextMenu displays the native Windows Shell right-click menu
// (including third-party extensions such as 7-Zip, Git, Bandizip, Properties)
// at the current cursor position (or specified screen coordinates).
func ShowNativeContextMenu(path string, screenX, screenY int32) error {
	clean := filepath.Clean(strings.TrimSpace(path))
	if clean == "" || !filepath.IsAbs(clean) || strings.ContainsAny(clean, "\x00\r\n\"") {
		return errors.New("路径无效")
	}
	if _, err := os.Stat(clean); err != nil {
		return errors.New("文件或目录不存在")
	}
	if screenX == 0 && screenY == 0 {
		var pt winPoint
		_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
		screenX, screenY = pt.x, pt.y
	}
	if IsElevated() {
		return defaultDragBroker.showContextMenu(clean, screenX, screenY)
	}
	return showContextMenuInCurrentProcess(clean, screenX, screenY)
}

var (
	ctxMenuClassOnce sync.Once
	ctxMenuClassErr  error
	ctxMenuClassName *uint16

	ctxMenuRunMu   sync.Mutex
	activeCtxMu    sync.Mutex
	activeCtxMenu2 *iContextMenu2
	activeCtxMenu3 *iContextMenu3
)

var ctxMenuWndProcCB = syscall.NewCallback(func(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	activeCtxMu.Lock()
	cm3 := activeCtxMenu3
	cm2 := activeCtxMenu2
	activeCtxMu.Unlock()

	if cm3 != nil && (msg == wmInitMenuPopup || msg == wmDrawItem || msg == wmMeasureItem || msg == wmMenuChar) {
		var lResult uintptr
		r, _, _ := syscall.SyscallN(cm3.vtbl.handleMenuMsg2, uintptr(unsafe.Pointer(cm3)), uintptr(msg), wParam, lParam, uintptr(unsafe.Pointer(&lResult)))
		if int32(r) >= 0 {
			return lResult
		}
	} else if cm2 != nil && (msg == wmInitMenuPopup || msg == wmDrawItem || msg == wmMeasureItem) {
		r, _, _ := syscall.SyscallN(cm2.vtbl.handleMenuMsg, uintptr(unsafe.Pointer(cm2)), uintptr(msg), wParam, lParam)
		if int32(r) >= 0 {
			if msg == wmDrawItem || msg == wmMeasureItem {
				return 1 // TRUE required by Win32 for owner-drawn menu items
			}
			return 0
		}
	}
	r, _, _ := procDefWindowProcCtx.Call(hwnd, uintptr(msg), wParam, lParam)
	return r
})

func ensureCtxMenuWindowClass() error {
	ctxMenuClassOnce.Do(func() {
		name, err := windows.UTF16PtrFromString("EnvDockShellContextMenuHost")
		if err != nil {
			ctxMenuClassErr = err
			return
		}
		hInst, _, _ := procGetModuleHandleW.Call(0)
		wc := wndClassExW{
			cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			lpfnWndProc:   ctxMenuWndProcCB,
			hInstance:     hInst,
			lpszClassName: name,
		}
		atom, _, callErr := procRegisterClassCtx.Call(uintptr(unsafe.Pointer(&wc)))
		if atom == 0 {
			ctxMenuClassErr = fmt.Errorf("RegisterClassExW(ctxMenu): %w", callErr)
			return
		}
		ctxMenuClassName = name
	})
	return ctxMenuClassErr
}

func showContextMenuInCurrentProcess(clean string, screenX, screenY int32) error {
	if err := ensureCtxMenuWindowClass(); err != nil {
		return err
	}
	ctxMenuRunMu.Lock()
	defer ctxMenuRunMu.Unlock()

	errCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		r1, _, _ := procOleInitialize.Call(0)
		if int32(r1) >= 0 {
			defer procOleUninitialize.Call()
		}

		hInst, _, _ := procGetModuleHandleW.Call(0)
		const wsPopupStyle = 0x80000000
		const wsExTool = 0x00000080
		hwnd, _, callErr := procCreateWindowCtx.Call(
			wsExTool,
			uintptr(unsafe.Pointer(ctxMenuClassName)),
			0,
			wsPopupStyle,
			uintptr(int32(screenX)), uintptr(int32(screenY)), 1, 1,
			0, 0, hInst, 0,
		)
		if hwnd == 0 {
			errCh <- fmt.Errorf("创建菜单宿主窗口失败：%w", callErr)
			return
		}
		defer procDestroyWindowCtx.Call(hwnd)

		wpath, err := windows.UTF16PtrFromString(clean)
		if err != nil {
			errCh <- err
			return
		}
		var pidl uintptr
		r1, _, _ = procSHParseDisplayName.Call(uintptr(unsafe.Pointer(wpath)), 0, uintptr(unsafe.Pointer(&pidl)), 0, 0)
		if int32(r1) < 0 || pidl == 0 {
			errCh <- formatHRESULT("SHParseDisplayName(ctxMenu)", int32(r1))
			return
		}
		defer procCoTaskMemFree.Call(pidl)

		var parentPtr unsafe.Pointer
		var childPidl uintptr
		r1, _, _ = procSHBindToParent.Call(pidl, uintptr(unsafe.Pointer(&iidIShellFolder)), uintptr(unsafe.Pointer(&parentPtr)), uintptr(unsafe.Pointer(&childPidl)))
		if int32(r1) < 0 || parentPtr == nil || childPidl == 0 {
			errCh <- formatHRESULT("SHBindToParent(ctxMenu)", int32(r1))
			return
		}
		defer comRelease(parentPtr)
		folder := (*iShellFolder)(parentPtr)

		var cmPtr unsafe.Pointer
		r1, _, _ = syscall.SyscallN(
			folder.vtbl.getUIObjectOf,
			uintptr(parentPtr),
			hwnd,
			1,
			uintptr(unsafe.Pointer(&childPidl)),
			uintptr(unsafe.Pointer(&iidIContextMenu)),
			0,
			uintptr(unsafe.Pointer(&cmPtr)),
		)
		if int32(r1) < 0 || cmPtr == nil {
			errCh <- formatHRESULT("GetUIObjectOf(IContextMenu)", int32(r1))
			return
		}
		defer comRelease(cmPtr)
		cm := (*iContextMenu)(cmPtr)

		var cm2Ptr unsafe.Pointer
		if r, _, _ := syscall.SyscallN(cm.vtbl.queryInterface, uintptr(cmPtr), uintptr(unsafe.Pointer(&iidIContextMenu2)), uintptr(unsafe.Pointer(&cm2Ptr))); int32(r) >= 0 && cm2Ptr != nil {
			defer comRelease(cm2Ptr)
		}
		var cm3Ptr unsafe.Pointer
		if r, _, _ := syscall.SyscallN(cm.vtbl.queryInterface, uintptr(cmPtr), uintptr(unsafe.Pointer(&iidIContextMenu3)), uintptr(unsafe.Pointer(&cm3Ptr))); int32(r) >= 0 && cm3Ptr != nil {
			defer comRelease(cm3Ptr)
		}

		hMenu, _, _ := procCreatePopupMenu.Call()
		if hMenu == 0 {
			errCh <- errors.New("创建系统右键菜单失败")
			return
		}
		defer procDestroyMenu.Call(hMenu)

		r1, _, _ = syscall.SyscallN(
			cm.vtbl.queryContextMenu,
			uintptr(cmPtr),
			hMenu,
			0,
			ctxMenuFirstID,
			ctxMenuLastID,
			cmfNormal|cmfExplore,
		)
		if int32(r1) < 0 {
			errCh <- formatHRESULT("QueryContextMenu", int32(r1))
			return
		}

		activeCtxMu.Lock()
		if cm2Ptr != nil {
			activeCtxMenu2 = (*iContextMenu2)(cm2Ptr)
		}
		if cm3Ptr != nil {
			activeCtxMenu3 = (*iContextMenu3)(cm3Ptr)
		}
		activeCtxMu.Unlock()
		defer func() {
			activeCtxMu.Lock()
			activeCtxMenu2 = nil
			activeCtxMenu3 = nil
			activeCtxMu.Unlock()
		}()

		_, _, _ = procSetForegroundWin2.Call(hwnd)
		cmd, _, _ := procTrackPopupMenuEx.Call(
			hMenu,
			tpmReturnCmd|tpmRightButton|tpmLeftAlign|tpmTopAlign,
			uintptr(int32(screenX)),
			uintptr(int32(screenY)),
			hwnd,
			0,
		)
		_, _, _ = procPostMessageCtx.Call(hwnd, wmNull, 0, 0)

		if cmd >= ctxMenuFirstID {
			verb := uintptr(cmd - ctxMenuFirstID)
			dir := filepath.Dir(clean)
			wDir, _ := windows.UTF16PtrFromString(dir)
			ici := cmInvokeCommandInfoEx{
				cbSize:    uint32(unsafe.Sizeof(cmInvokeCommandInfoEx{})),
				fMask:     cmicMaskUnicode,
				hwnd:      0, // independent top-level owner so async dialogs (Properties/7-Zip) outlive popup host
				lpVerb:    verb,
				lpVerbW:   verb,
				lpDirW:    uintptr(unsafe.Pointer(wDir)),
				nShow:     1, // SW_SHOWNORMAL
				ptInvokeX: screenX,
				ptInvokeY: screenY,
			}
			r1, _, _ = syscall.SyscallN(cm.vtbl.invokeCommand, uintptr(cmPtr), uintptr(unsafe.Pointer(&ici)))
			runtime.KeepAlive(wDir)
			runtime.KeepAlive(ici)
			if hr := int32(r1); hr < 0 && hr != int32(-2147023673) { // ignore ERROR_CANCELLED
				errCh <- formatHRESULT("InvokeCommand", hr)
				return
			}
		}
		errCh <- nil
	}()
	return <-errCh
}
