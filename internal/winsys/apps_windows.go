package winsys

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"image/png"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// InstalledApp describes a locally installed Windows desktop, Store, or built-in
// system component/setting discoverable by EnvDock quick search.
type InstalledApp struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Kind        string `json:"kind"` // "desktop", "store", or "system"
	Launch      string `json:"launch"`
	Args        string `json:"args,omitempty"`
	TargetPath  string `json:"targetPath,omitempty"`
	SourcePath  string `json:"sourcePath,omitempty"`
	IconTarget  string `json:"-"`
	Description string `json:"description,omitempty"`
	Keywords    string `json:"keywords,omitempty"`
}

var (
	shell32DLL                      = windows.NewLazySystemDLL("shell32.dll")
	gdi32DLL                        = windows.NewLazySystemDLL("gdi32.dll")
	procSHGetKnownFolderItem        = shell32DLL.NewProc("SHGetKnownFolderItem")
	procSHCreateItemFromParsingName = shell32DLL.NewProc("SHCreateItemFromParsingName")
	procCoTaskMemFree               = ole32DLL.NewProc("CoTaskMemFree")
	procGetObjectW                  = gdi32DLL.NewProc("GetObjectW")
	procGetDIBits                   = gdi32DLL.NewProc("GetDIBits")
	procDeleteObject                = gdi32DLL.NewProc("DeleteObject")
	procGetDC                       = user32DLL.NewProc("GetDC")
	procReleaseDC                   = user32DLL.NewProc("ReleaseDC")
)

const (
	sigdnNormalDisplay         = uint32(0x00000000)
	sigdnParentRelativeParsing = uint32(0x80018001)
	siigbfBiggerSizeOK         = uint32(0x00000001)
	siigbfIconOnly             = uint32(0x00000004)
	clsctxInprocServer         = 0x1
	stgmRead                   = uint32(0x00000000)
	slgpRawPath                = uint32(0x00000004)
	dibRGBColors               = uint32(0)
	biRGB                      = uint32(0)
)

var (
	folderIDAppsFolder        = windows.GUID{Data1: 0x1E87508D, Data2: 0x89C2, Data3: 0x42F0, Data4: [8]byte{0x8A, 0x7E, 0x64, 0x5A, 0x0F, 0x50, 0xCA, 0x58}}
	bhidEnumItems             = windows.GUID{Data1: 0x94F60519, Data2: 0x2850, Data3: 0x4924, Data4: [8]byte{0xAA, 0x5A, 0xD1, 0x5E, 0x84, 0x86, 0x80, 0x39}}
	iidIShellItem             = windows.GUID{Data1: 0x43826D1E, Data2: 0xE718, Data3: 0x42EE, Data4: [8]byte{0xBC, 0x55, 0xA1, 0xE2, 0x61, 0xC3, 0x7B, 0xFE}}
	iidIEnumShellItems        = windows.GUID{Data1: 0x70629033, Data2: 0xE363, Data3: 0x4A28, Data4: [8]byte{0xA5, 0x67, 0x0D, 0xB7, 0x80, 0x06, 0xE6, 0xD7}}
	iidIShellItemImageFactory = windows.GUID{Data1: 0xBCC18B79, Data2: 0xBA16, Data3: 0x442F, Data4: [8]byte{0x80, 0xC4, 0x8A, 0x59, 0xC3, 0x0C, 0x46, 0x3B}}
	clsidShellLink            = windows.GUID{Data1: 0x00021401, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIShellLinkW            = windows.GUID{Data1: 0x000214F9, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIPersistFile           = windows.GUID{Data1: 0x0000010B, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
)

type iShellItemVtbl struct {
	iUnknownVtbl
	bindToHandler  uintptr
	getParent      uintptr
	getDisplayName uintptr
	getAttributes  uintptr
	compare        uintptr
}

type iEnumShellItemsVtbl struct {
	iUnknownVtbl
	next  uintptr
	skip  uintptr
	reset uintptr
	clone uintptr
}

type iShellItemImageFactoryVtbl struct {
	iUnknownVtbl
	getImage uintptr
}

type iShellLinkWVtbl struct {
	iUnknownVtbl
	getPath             uintptr
	getIDList           uintptr
	setIDList           uintptr
	getDescription      uintptr
	setDescription      uintptr
	getWorkingDirectory uintptr
	setWorkingDirectory uintptr
	getArguments        uintptr
}

type iPersistFileVtbl struct {
	iUnknownVtbl
	getClassID uintptr
	isDirty    uintptr
	load       uintptr
}

type iShellItem struct{ vtbl *iShellItemVtbl }
type iEnumShellItems struct{ vtbl *iEnumShellItemsVtbl }
type iShellItemImageFactory struct{ vtbl *iShellItemImageFactoryVtbl }
type iShellLinkW struct{ vtbl *iShellLinkWVtbl }
type iPersistFile struct{ vtbl *iPersistFileVtbl }

type gdiBitmap struct {
	bmType       int32
	bmWidth      int32
	bmHeight     int32
	bmWidthBytes int32
	bmPlanes     uint16
	bmBitsPixel  uint16
	bmBits       uintptr
}

type bitmapInfoHeader struct {
	biSize          uint32
	biWidth         int32
	biHeight        int32
	biPlanes        uint16
	biBitCount      uint16
	biCompression   uint32
	biSizeImage     uint32
	biXPelsPerMeter int32
	biYPelsPerMeter int32
	biClrUsed       uint32
	biClrImportant  uint32
}

// DiscoverInstalledApps scans Windows Start Menu shortcuts, shell:AppsFolder
// (Store / UWP and registered desktop apps), and App Paths registry entries.
func DiscoverInstalledApps() ([]InstalledApp, error) {
	type result struct {
		apps []InstalledApp
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		apps, err := discoverInstalledAppsSTA()
		ch <- result{apps: apps, err: err}
	}()
	res := <-ch
	return res.apps, res.err
}

func discoverInstalledAppsSTA() ([]InstalledApp, error) {
	r1, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded|coinitDisableOLE1DDE)
	hrInit := int32(r1)
	if hrInit >= 0 {
		defer procCoUninitialize.Call()
	}

	byTarget := make(map[string]int)
	byName := make(map[string]int)
	apps := make([]InstalledApp, 0, 220)

	addOrMerge := func(candidate InstalledApp, dedupeKey string) {
		candidate.Name = strings.TrimSpace(candidate.Name)
		candidate.Launch = strings.TrimSpace(candidate.Launch)
		if candidate.Name == "" || candidate.Launch == "" || isNoiseAppName(candidate.Name) {
			return
		}
		targetKey := dedupeKey
		if targetKey == "" {
			targetKey = canonicalAppPath(candidate.TargetPath)
		}
		nameKey := strings.ToLower(candidate.Name)

		mergeInto := func(existing *InstalledApp, idx int) {
			existing.Keywords = mergeAppKeywords(existing.Keywords, candidate.Name, candidate.Keywords)
			if existing.SourcePath == "" && candidate.SourcePath != "" {
				existing.SourcePath = candidate.SourcePath
			}
			if existing.Description == "" && candidate.Description != "" {
				existing.Description = candidate.Description
			}
			if existing.IconTarget == "" && candidate.IconTarget != "" {
				existing.IconTarget = candidate.IconTarget
			}
			if candidate.Kind == "system" {
				existing.Kind = "system"
			}
			// Prefer concrete non-.lnk target path over empty or virtual shell .lnk target.
			existingIsVirtualLnk := strings.HasSuffix(strings.ToLower(existing.TargetPath), ".lnk")
			candidateIsConcrete := candidate.TargetPath != "" && !strings.HasSuffix(strings.ToLower(candidate.TargetPath), ".lnk")
			if (existing.TargetPath == "" || existingIsVirtualLnk) && candidateIsConcrete {
				existing.TargetPath = candidate.TargetPath
				if existingIsVirtualLnk || strings.HasPrefix(strings.ToLower(existing.Launch), "shell:") {
					existing.Launch = candidate.Launch
					if candidate.Args != "" {
						existing.Args = candidate.Args
					}
				}
			} else if existing.TargetPath == "" && candidate.TargetPath != "" {
				existing.TargetPath = candidate.TargetPath
				if existing.Kind == "desktop" && candidate.Launch != "" {
					existing.Launch = candidate.Launch
				}
			}
			if targetKey != "" {
				byTarget[targetKey] = idx
			}
		}

		if targetKey != "" {
			if idx, ok := byTarget[targetKey]; ok {
				mergeInto(&apps[idx], idx)
				return
			}
		}
		if idx, ok := byName[nameKey]; ok {
			mergeInto(&apps[idx], idx)
			return
		}

		candidate.ID = makeAppID(candidate.Kind, dedupeKey, candidate.Launch, candidate.TargetPath, candidate.Args, candidate.Name)
		idx := len(apps)
		apps = append(apps, candidate)
		byName[nameKey] = idx
		if targetKey != "" {
			byTarget[targetKey] = idx
		}
	}

	// 1. Start Menu shortcuts (full Start Menu root + Programs, localized display names + .exe targets).
	for _, root := range startMenuDirs() {
		for _, sc := range scanShortcutDir(root, 5, true) {
			addOrMerge(sc.app, sc.dedupeKey)
		}
	}

	// 2. Desktop top-level shortcuts (covers portable/green apps pinned only to Desktop).
	for _, root := range desktopDirs() {
		for _, sc := range scanShortcutDir(root, 0, false) {
			addOrMerge(sc.app, sc.dedupeKey)
		}
	}

	// 3. shell:AppsFolder (UWP / Microsoft Store / Windows built-in apps + registered Win32 apps).
	if hrInit >= 0 || hrInit == rpcEChangedMode {
		for _, entry := range enumerateAppsFolder() {
			addOrMerge(entry.app, entry.dedupeKey)
		}
		// 4. Control Panel applets (dynamically enumerated from FOLDERID_ControlPanelFolder).
		for _, entry := range enumerateControlPanelApplets() {
			addOrMerge(entry.app, entry.dedupeKey)
		}
	}

	// 5. Built-in Windows system tools, MMC snap-ins, CPL applets, and shell folders.
	for _, entry := range discoverWindowsSystemTools() {
		addOrMerge(entry.app, entry.dedupeKey)
	}

	// 6. Commonly used Windows Settings (ms-settings:) pages.
	for _, entry := range discoverWindowsSettingsPages() {
		addOrMerge(entry.app, entry.dedupeKey)
	}

	// 7. Registry App Paths (additional registered executables like notepad/mstsc/etc.).
	for _, app := range scanRegistryAppPaths() {
		addOrMerge(app, "")
	}

	sort.Slice(apps, func(i, j int) bool {
		return strings.ToLower(apps[i].Name) < strings.ToLower(apps[j].Name)
	})
	return apps, nil
}

type scannedShortcut struct {
	app       InstalledApp
	dedupeKey string
}

func startMenuDirs() []string {
	var dirs []string
	seen := make(map[string]bool)
	add := func(p string) {
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		key := strings.ToLower(clean)
		if seen[key] {
			return
		}
		if info, err := os.Stat(clean); err == nil && info.IsDir() {
			seen[key] = true
			dirs = append(dirs, clean)
		}
	}
	if appData := os.Getenv("APPDATA"); appData != "" {
		add(filepath.Join(appData, "Microsoft", "Windows", "Start Menu"))
	}
	if progData := os.Getenv("ProgramData"); progData != "" {
		add(filepath.Join(progData, "Microsoft", "Windows", "Start Menu"))
	}
	return dirs
}

func desktopDirs() []string {
	var dirs []string
	seen := make(map[string]bool)
	add := func(p string) {
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		key := strings.ToLower(clean)
		if seen[key] {
			return
		}
		if info, err := os.Stat(clean); err == nil && info.IsDir() {
			seen[key] = true
			dirs = append(dirs, clean)
		}
	}
	if home := os.Getenv("USERPROFILE"); home != "" {
		add(filepath.Join(home, "Desktop"))
	}
	if pub := os.Getenv("PUBLIC"); pub != "" {
		add(filepath.Join(pub, "Desktop"))
	}
	return dirs
}

func scanShortcutDir(root string, maxDepth int, localize bool) []scannedShortcut {
	var out []scannedShortcut
	rootClean := filepath.Clean(root)
	winDir, sys32Dir, _ := windowsDirs()
	desktopIniCache := make(map[string]bool, 32)
	dirHasDesktopIni := func(dir string) bool {
		key := strings.ToLower(dir)
		if v, ok := desktopIniCache[key]; ok {
			return v
		}
		_, err := os.Stat(filepath.Join(dir, "desktop.ini"))
		has := err == nil
		desktopIniCache[key] = has
		return has
	}
	_ = filepath.WalkDir(rootClean, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if path == rootClean {
				return nil
			}
			rel, relErr := filepath.Rel(rootClean, path)
			depth := 1
			if relErr == nil && rel != "." {
				depth = strings.Count(rel, string(filepath.Separator)) + 1
			}
			if depth > maxDepth {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if ext != ".lnk" && ext != ".appref-ms" {
			return nil
		}
		rawName := strings.TrimSpace(strings.TrimSuffix(d.Name(), filepath.Ext(d.Name())))
		if rawName == "" || isNoiseAppName(rawName) {
			return nil
		}
		name := rawName
		if localize && ext == ".lnk" && (dirHasDesktopIni(filepath.Dir(path)) || isSystemStartMenuShortcut(path, "")) {
			if localized := localizedShellDisplayName(path); localized != "" {
				name = localized
			}
		}
		if name == "" || isNoiseAppName(name) {
			return nil
		}

		var target, args string
		if ext == ".lnk" {
			target, args = resolveShortcutTargetAndArgs(path)
			if target != "" {
				if isNoiseTargetPath(target, args) {
					return nil
				}
				targetExt := strings.ToLower(filepath.Ext(target))
				switch targetExt {
				case "", ".exe", ".com", ".bat", ".cmd", ".msc", ".cpl", ".lnk":
				default:
					// Skip documentation/web/help shortcuts (.chm, .html, .pdf, .txt, .url).
					return nil
				}
			}
		}

		var kwParts []string
		if !strings.EqualFold(rawName, name) {
			kwParts = append(kwParts, rawName)
		}
		relDir := filepath.Dir(path)
		if rel, relErr := filepath.Rel(rootClean, relDir); relErr == nil && rel != "." {
			cleanedRel := strings.TrimPrefix(rel, "Programs"+string(filepath.Separator))
			cleanedRel = strings.TrimPrefix(cleanedRel, "Programs")
			if cleanedRel != "" {
				kwParts = append(kwParts, strings.ReplaceAll(cleanedRel, string(filepath.Separator), " "))
			}
		}
		if target != "" {
			base := strings.TrimSuffix(filepath.Base(target), filepath.Ext(target))
			if base != "" && !strings.EqualFold(base, name) {
				kwParts = append(kwParts, base)
			}
		}

		kind := "desktop"
		if localize && isSystemStartMenuShortcut(path, target) {
			kind = "system"
		}

		dedupeKey := canonicalAppPath(target)
		if normArgs := strings.ToLower(strings.TrimSpace(args)); dedupeKey != "" && normArgs != "" {
			// Preserve distinct shortcuts that share a host executable (cmd.exe, powershell.exe,
			// chrome_proxy.exe, mmc.exe, Update.exe --processStart ...) with different arguments.
			dedupeKey = dedupeKey + "|" + normArgs
		}
		var description string
		targetPath := firstNonEmpty(target, path)
		if dedupeKey == "" && localize {
			switch strings.ToLower(rawName) {
			case "control panel":
				dedupeKey = canonicalAppPath(filepath.Join(sys32Dir, "control.exe"))
				kind = "system"
			case "file explorer":
				dedupeKey = canonicalAppPath(filepath.Join(winDir, "explorer.exe"))
				kind = "system"
			case "run":
				kind = "system"
				targetPath = ""
				description = "Windows 系统工具 · 运行对话框 (Win+R)"
				kwParts = append(kwParts, "win+r", "运行")
			}
		}

		out = append(out, scannedShortcut{
			app: InstalledApp{
				Name:        name,
				Kind:        kind,
				Launch:      path,
				TargetPath:  targetPath,
				SourcePath:  path,
				Description: description,
				Keywords:    strings.Join(kwParts, " "),
			},
			dedupeKey: dedupeKey,
		})
		return nil
	})
	return out
}

func resolveShortcutTargetAndArgs(lnkPath string) (string, string) {
	var linkPtr unsafe.Pointer
	r1, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidShellLink)),
		0,
		clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidIShellLinkW)),
		uintptr(unsafe.Pointer(&linkPtr)),
	)
	if int32(r1) < 0 || linkPtr == nil {
		return "", ""
	}
	defer comRelease(linkPtr)

	pfPtr, err := comQueryInterface(linkPtr, &iidIPersistFile)
	if err != nil {
		return "", ""
	}
	defer comRelease(pfPtr)

	wpath, err := windows.UTF16PtrFromString(lnkPath)
	if err != nil {
		return "", ""
	}
	pf := (*iPersistFile)(pfPtr)
	r1, _, _ = syscall.SyscallN(pf.vtbl.load, uintptr(pfPtr), uintptr(unsafe.Pointer(wpath)), uintptr(stgmRead))
	if int32(r1) < 0 {
		return "", ""
	}

	link := (*iShellLinkW)(linkPtr)
	buf := make([]uint16, 1024)
	r1, _, _ = syscall.SyscallN(
		link.vtbl.getPath,
		uintptr(linkPtr),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
		0,
		uintptr(slgpRawPath),
	)
	var target string
	if int32(r1) >= 0 {
		if raw := strings.TrimSpace(windows.UTF16ToString(buf)); raw != "" {
			target = filepath.Clean(expandEnvVars(raw))
		}
	}

	argBuf := make([]uint16, 1024)
	r1, _, _ = syscall.SyscallN(
		link.vtbl.getArguments,
		uintptr(linkPtr),
		uintptr(unsafe.Pointer(&argBuf[0])),
		uintptr(len(argBuf)),
	)
	var args string
	if int32(r1) >= 0 {
		args = strings.TrimSpace(windows.UTF16ToString(argBuf))
	}
	return target, args
}

func enumerateAppsFolder() []discoveredAppEntry {
	var folderPtr unsafe.Pointer
	r1, _, _ := procSHGetKnownFolderItem.Call(
		uintptr(unsafe.Pointer(&folderIDAppsFolder)),
		0,
		0,
		uintptr(unsafe.Pointer(&iidIShellItem)),
		uintptr(unsafe.Pointer(&folderPtr)),
	)
	if int32(r1) < 0 || folderPtr == nil {
		return nil
	}
	defer comRelease(folderPtr)
	folder := (*iShellItem)(folderPtr)

	var enumPtr unsafe.Pointer
	r1, _, _ = syscall.SyscallN(
		folder.vtbl.bindToHandler,
		uintptr(folderPtr),
		0,
		uintptr(unsafe.Pointer(&bhidEnumItems)),
		uintptr(unsafe.Pointer(&iidIEnumShellItems)),
		uintptr(unsafe.Pointer(&enumPtr)),
	)
	if int32(r1) < 0 || enumPtr == nil {
		return nil
	}
	defer comRelease(enumPtr)
	enum := (*iEnumShellItems)(enumPtr)

	winDir, sys32Dir, _ := windowsDirs()
	var out []discoveredAppEntry
	const batchSize = 64
	var batch [batchSize]*iShellItem
	for len(out) < 2000 {
		var fetched uint32
		r1, _, _ := syscall.SyscallN(
			enum.vtbl.next,
			uintptr(enumPtr),
			batchSize,
			uintptr(unsafe.Pointer(&batch[0])),
			uintptr(unsafe.Pointer(&fetched)),
		)
		if int32(r1) < 0 || fetched == 0 {
			break
		}
		for i := uint32(0); i < fetched; i++ {
			item := batch[i]
			batch[i] = nil
			if item == nil {
				continue
			}
			name := shellItemDisplayName(item, sigdnNormalDisplay)
			parsing := shellItemDisplayName(item, sigdnParentRelativeParsing)
			comRelease(unsafe.Pointer(item))

			if len(out) >= 2000 {
				continue
			}
			name = strings.TrimSpace(name)
			parsing = strings.TrimSpace(parsing)
			if name == "" || parsing == "" || isNoiseAppName(name) || isNoiseTargetPath(parsing, "") {
				continue
			}

			kind := "desktop"
			var targetPath, dedupeKey, description string
			var kwParts []string

			lowParsing := strings.ToLower(parsing)
			switch lowParsing {
			case "microsoft.windows.controlpanel":
				kind = "system"
				dedupeKey = canonicalAppPath(filepath.Join(sys32Dir, "control.exe"))
				description = "Windows 控制面板"
				kwParts = append(kwParts, "Control Panel", "control.exe", "cpl")
			case "microsoft.windows.explorer":
				kind = "system"
				dedupeKey = canonicalAppPath(filepath.Join(winDir, "explorer.exe"))
				description = "Windows 系统组件 · explorer.exe"
				kwParts = append(kwParts, "File Explorer", "explorer.exe")
			case "microsoft.windows.remotedesktop":
				kind = "system"
				dedupeKey = canonicalAppPath(filepath.Join(sys32Dir, "mstsc.exe"))
				description = "Windows 系统工具 · mstsc.exe"
				kwParts = append(kwParts, "Remote Desktop Connection", "mstsc", "rdp")
			case "windows.immersivecontrolpanel_cw5n1h2txyewy!microsoft.windows.immersivecontrolpanel":
				kind = "system"
				dedupeKey = "ms-settings:"
				description = "Windows 设置 · Settings"
				kwParts = append(kwParts, "Settings", "Windows Settings", "ms-settings:")
			default:
				if strings.Contains(parsing, "!") {
					kind = "store"
					if prefix, _, ok := strings.Cut(parsing, "_"); ok {
						prefix = strings.TrimPrefix(prefix, "Microsoft.")
						if prefix != "" && !strings.EqualFold(prefix, name) {
							kwParts = append(kwParts, prefix)
						}
					}
				} else if resolved := resolveKnownFolderPrefix(parsing); resolved != "" {
					targetPath = resolved
					dedupeKey = canonicalAppPath(resolved)
					base := strings.TrimSuffix(filepath.Base(targetPath), filepath.Ext(targetPath))
					if base != "" && !strings.EqualFold(base, name) {
						kwParts = append(kwParts, base)
					}
					ext := strings.ToLower(filepath.Ext(targetPath))
					if ext == ".msc" || ext == ".cpl" || strings.HasPrefix(strings.ToLower(targetPath), strings.ToLower(winDir)+`\`) {
						kind = "system"
					}
				} else if filepath.IsAbs(parsing) {
					targetPath = filepath.Clean(parsing)
					base := strings.TrimSuffix(filepath.Base(targetPath), filepath.Ext(targetPath))
					if base != "" && !strings.EqualFold(base, name) {
						kwParts = append(kwParts, base)
					}
				} else if idx := strings.LastIndexAny(parsing, `\/`); idx >= 0 {
					base := strings.TrimSuffix(parsing[idx+1:], filepath.Ext(parsing[idx+1:]))
					if base != "" && !strings.EqualFold(base, name) {
						kwParts = append(kwParts, base)
					}
				}
			}

			out = append(out, discoveredAppEntry{
				app: InstalledApp{
					Name:        name,
					Kind:        kind,
					Launch:      `shell:AppsFolder\` + parsing,
					TargetPath:  targetPath,
					Description: description,
					Keywords:    strings.Join(kwParts, " "),
				},
				dedupeKey: dedupeKey,
			})
		}
		if fetched < batchSize {
			break
		}
	}
	return out
}

func shellItemDisplayName(item *iShellItem, sigdn uint32) string {
	var ptr *uint16
	r1, _, _ := syscall.SyscallN(
		item.vtbl.getDisplayName,
		uintptr(unsafe.Pointer(item)),
		uintptr(sigdn),
		uintptr(unsafe.Pointer(&ptr)),
	)
	if int32(r1) < 0 || ptr == nil {
		return ""
	}
	defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(ptr)))
	return windows.UTF16PtrToString(ptr)
}

func scanRegistryAppPaths() []InstalledApp {
	const subKey = `SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths`
	var out []InstalledApp
	for _, root := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
		k, err := registry.OpenKey(root, subKey, registry.ENUMERATE_SUB_KEYS|registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		names, err := k.ReadSubKeyNames(-1)
		k.Close()
		if err != nil {
			continue
		}
		for _, sub := range names {
			if !strings.HasSuffix(strings.ToLower(sub), ".exe") {
				continue
			}
			sk, err := registry.OpenKey(root, subKey+`\`+sub, registry.QUERY_VALUE)
			if err != nil {
				continue
			}
			rawPath, _, valErr := sk.GetStringValue("")
			sk.Close()
			if valErr != nil {
				continue
			}
			target := strings.Trim(strings.TrimSpace(rawPath), `"`)
			if target == "" {
				continue
			}
			target = filepath.Clean(expandEnvVars(target))
			if !filepath.IsAbs(target) || isNoiseTargetPath(target, "") {
				continue
			}
			info, statErr := os.Stat(target)
			if statErr != nil || info.IsDir() {
				continue
			}
			baseName := strings.TrimSuffix(sub, filepath.Ext(sub))
			if baseName == "" || isNoiseAppName(baseName) {
				continue
			}
			out = append(out, InstalledApp{
				Name:       baseName,
				Kind:       "desktop",
				Launch:     target,
				TargetPath: target,
				Keywords:   sub,
			})
		}
	}
	return out
}

type pngEncoderPool struct {
	pool sync.Pool
}

func (p *pngEncoderPool) Get() *png.EncoderBuffer {
	if v := p.pool.Get(); v != nil {
		return v.(*png.EncoderBuffer)
	}
	return nil
}

func (p *pngEncoderPool) Put(b *png.EncoderBuffer) {
	if b != nil {
		p.pool.Put(b)
	}
}

var iconPNGBufPool = &pngEncoderPool{}

// ExtractShellIconsPNG extracts square RGBA PNG icons (e.g. 48x48) for a batch
// of Windows shell parsing paths (.lnk, .exe, or shell:AppsFolder\<AUMID>).
// Deduplicates identical parsing paths and fans out across up to 4 concurrent
// COM STA workers, reusing each worker's screen DC and PNG encoder buffer pool.
func ExtractShellIconsPNG(targets map[string]string, size int) map[string][]byte {
	if len(targets) == 0 {
		return nil
	}
	if size < 16 || size > 128 {
		size = 48
	}

	type uniqueJob struct {
		target string
		keys   []string
	}
	byTarget := make(map[string]int, len(targets))
	jobs := make([]uniqueJob, 0, len(targets))
	for key, rawTarget := range targets {
		t := strings.TrimSpace(rawTarget)
		if t == "" {
			continue
		}
		tLow := strings.ToLower(t)
		if idx, exists := byTarget[tLow]; exists {
			jobs[idx].keys = append(jobs[idx].keys, key)
		} else {
			byTarget[tLow] = len(jobs)
			jobs = append(jobs, uniqueJob{target: t, keys: []string{key}})
		}
	}
	if len(jobs) == 0 {
		return nil
	}

	workerCount := 1
	if len(jobs) >= 4 {
		workerCount = min(4, len(jobs))
	}
	jobIdxCh := make(chan int, len(jobs))
	for i := range jobs {
		jobIdxCh <- i
	}
	close(jobIdxCh)

	extracted := make([][]byte, len(jobs))
	var wg sync.WaitGroup
	wg.Add(workerCount)
	for w := 0; w < workerCount; w++ {
		go func() {
			defer wg.Done()
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()

			r1, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded|coinitDisableOLE1DDE)
			hrInit := int32(r1)
			if hrInit < 0 && hrInit != rpcEChangedMode {
				return
			}
			if hrInit >= 0 {
				defer procCoUninitialize.Call()
			}
			hdc, _, _ := procGetDC.Call(0)
			if hdc == 0 {
				return
			}
			defer procReleaseDC.Call(0, hdc)

			enc := png.Encoder{CompressionLevel: png.BestSpeed, BufferPool: iconPNGBufPool}
			var buf bytes.Buffer
			buf.Grow(4096)

			for idx := range jobIdxCh {
				if data, err := extractSingleShellIconPNGWithDC(jobs[idx].target, size, hdc, &enc, &buf); err == nil && len(data) > 0 {
					extracted[idx] = data
				}
			}
		}()
	}
	wg.Wait()

	out := make(map[string][]byte, len(targets))
	for i, data := range extracted {
		if len(data) == 0 {
			continue
		}
		for _, k := range jobs[i].keys {
			out[k] = data
		}
	}
	return out
}

func extractSingleShellIconPNGWithDC(parsingPath string, size int, hdc uintptr, enc *png.Encoder, buf *bytes.Buffer) ([]byte, error) {
	wpath, err := windows.UTF16PtrFromString(parsingPath)
	if err != nil {
		return nil, err
	}
	var factoryPtr unsafe.Pointer
	r1, _, _ := procSHCreateItemFromParsingName.Call(
		uintptr(unsafe.Pointer(wpath)),
		0,
		uintptr(unsafe.Pointer(&iidIShellItemImageFactory)),
		uintptr(unsafe.Pointer(&factoryPtr)),
	)
	if hr := int32(r1); hr < 0 || factoryPtr == nil {
		return nil, formatHRESULT("SHCreateItemFromParsingName", hr)
	}
	defer comRelease(factoryPtr)
	factory := (*iShellItemImageFactory)(factoryPtr)

	sizeArg := uintptr(uint32(size)) | (uintptr(uint32(size)) << 32)
	var hbm uintptr
	r1, _, _ = syscall.SyscallN(
		factory.vtbl.getImage,
		uintptr(factoryPtr),
		sizeArg,
		uintptr(siigbfBiggerSizeOK|siigbfIconOnly),
		uintptr(unsafe.Pointer(&hbm)),
	)
	if int32(r1) < 0 || hbm == 0 {
		if hbm != 0 {
			_, _, _ = procDeleteObject.Call(hbm)
			hbm = 0
		}
		r1, _, _ = syscall.SyscallN(
			factory.vtbl.getImage,
			uintptr(factoryPtr),
			sizeArg,
			uintptr(siigbfBiggerSizeOK),
			uintptr(unsafe.Pointer(&hbm)),
		)
		if hr := int32(r1); hr < 0 || hbm == 0 {
			if hbm != 0 {
				_, _, _ = procDeleteObject.Call(hbm)
			}
			return nil, formatHRESULT("IShellItemImageFactory.GetImage", hr)
		}
	}
	defer procDeleteObject.Call(hbm)
	return hbitmapToPNGWithDC(hbm, hdc, enc, buf)
}

func hbitmapToPNGWithDC(hbm, hdc uintptr, enc *png.Encoder, buf *bytes.Buffer) ([]byte, error) {
	var bm gdiBitmap
	n, _, _ := procGetObjectW.Call(hbm, unsafe.Sizeof(bm), uintptr(unsafe.Pointer(&bm)))
	if n == 0 || bm.bmWidth <= 0 || bm.bmHeight <= 0 || bm.bmWidth > 512 || bm.bmHeight > 512 {
		return nil, errors.New("invalid icon bitmap dimensions")
	}
	w, h := int(bm.bmWidth), int(bm.bmHeight)
	bmi := bitmapInfoHeader{
		biSize:        uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		biWidth:       int32(w),
		biHeight:      -int32(h), // top-down DIB
		biPlanes:      1,
		biBitCount:    32,
		biCompression: biRGB,
	}
	pixels := make([]byte, w*h*4)
	rows, _, _ := procGetDIBits.Call(
		hdc,
		hbm,
		0,
		uintptr(h),
		uintptr(unsafe.Pointer(&pixels[0])),
		uintptr(unsafe.Pointer(&bmi)),
		uintptr(dibRGBColors),
	)
	if rows == 0 {
		return nil, errors.New("GetDIBits failed")
	}

	hasAlpha := false
	for i := 3; i < len(pixels); i += 4 {
		if pixels[i] != 0 {
			hasAlpha = true
			break
		}
	}

	// Swizzle BGRA -> RGBA in place to avoid allocating a second full pixel buffer.
	for i := 0; i < len(pixels); i += 4 {
		b, g, r, a := pixels[i], pixels[i+1], pixels[i+2], pixels[i+3]
		if !hasAlpha {
			if r != 0 || g != 0 || b != 0 {
				a = 255
			}
		} else if a > 0 && a < 255 {
			if r <= a && g <= a && b <= a {
				r = uint8(min(255, int(r)*255/int(a)))
				g = uint8(min(255, int(g)*255/int(a)))
				b = uint8(min(255, int(b)*255/int(a)))
			}
		}
		pixels[i] = r
		pixels[i+1] = g
		pixels[i+2] = b
		pixels[i+3] = a
	}

	img := &image.NRGBA{Pix: pixels, Stride: w * 4, Rect: image.Rect(0, 0, w, h)}
	buf.Reset()
	if err := enc.Encode(buf, img); err != nil {
		return nil, err
	}
	out := make([]byte, buf.Len())
	copy(out, buf.Bytes())
	return out, nil
}

func expandEnvVars(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	in, err := windows.UTF16PtrFromString(s)
	if err != nil {
		return s
	}
	buf := make([]uint16, 1024)
	n, err := windows.ExpandEnvironmentStrings(in, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || int(n) > len(buf) {
		return s
	}
	return windows.UTF16ToString(buf[:n])
}

func canonicalAppPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	return strings.ToLower(filepath.Clean(p))
}

func makeAppID(kind, dedupeKey, launch, target, args, name string) string {
	idKey := strings.ToLower(strings.TrimSpace(firstNonEmpty(dedupeKey, target, launch, name)))
	if a := strings.ToLower(strings.TrimSpace(args)); a != "" && !strings.Contains(idKey, "|") {
		idKey += "|" + a
	}
	sum := sha256.Sum256([]byte(kind + "|" + idKey))
	return hex.EncodeToString(sum[:8])
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func mergeAppKeywords(existing string, extras ...string) string {
	seen := make(map[string]bool)
	var parts []string
	add := func(raw string) {
		for _, tok := range strings.Fields(raw) {
			low := strings.ToLower(tok)
			if low == "" || seen[low] {
				continue
			}
			seen[low] = true
			parts = append(parts, tok)
		}
	}
	add(existing)
	for _, extra := range extras {
		add(extra)
	}
	return strings.Join(parts, " ")
}

func isNoiseAppName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return true
	}
	for _, bad := range []string{
		"uninstall", "卸载", "readme", "自述", "release notes", "changelog",
		"license", "许可证", "帮助文档", "manual", "用户手册",
		"website", "homepage", "官网", "check for updates", "check for ", "检查更新",
	} {
		if strings.Contains(low, bad) {
			if bad == "check for " && !strings.Contains(low, "update") {
				continue
			}
			return true
		}
	}
	if strings.HasSuffix(low, " help") || low == "help" {
		return true
	}
	return false
}

func isNoiseTargetPath(target, args string) bool {
	low := strings.ToLower(filepath.Base(target))
	if low == "" {
		return false
	}
	if strings.HasPrefix(low, "unins") || strings.HasPrefix(low, "uninstall") {
		return true
	}
	lowArgs := strings.ToLower(args)
	if low == "msiexec.exe" && (strings.Contains(lowArgs, "/x") || strings.Contains(lowArgs, "/uninstall")) {
		return true
	}
	// Squirrel/Electron apps launch via Update.exe --processStart <app.exe>; keep those,
	// only filter standalone updater shortcuts without --processStart.
	if (low == "updater.exe" || low == "update.exe") && !strings.Contains(lowArgs, "--processstart") {
		return true
	}
	return false
}
