//go:build windows

package winsys

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// IndexedVolume describes a mounted local, FUSE/virtual, removable, or mapped
// network volume on Windows and whether Everything indexes it automatically or
// via its Folders index list.
type IndexedVolume struct {
	Drive             string   `json:"drive"`                       // e.g. "H:"
	Root              string   `json:"root"`                        // e.g. "H:\"
	Label             string   `json:"label"`                       // e.g. "极空间-个人"
	FileSystem        string   `json:"fileSystem"`                  // e.g. "FUSE-rclone", "exFAT", "NTFS"
	DriveType         string   `json:"driveType"`                   // "fixed" | "remote" | "removable"
	RemotePath        string   `json:"remotePath,omitempty"`        // UNC share target for mapped network drives
	Accessible        bool     `json:"accessible"`                  // whether root responded within timeout
	AutoIndexed       bool     `json:"autoIndexed"`                 // true for auto-included NTFS/ReFS fixed volumes
	FolderIndexed     bool     `json:"folderIndexed"`               // true if root itself is in Everything folders=
	IndexedSubfolders []string `json:"indexedSubfolders,omitempty"` // subfolders under this drive in Everything folders=
}

// EverythingFolderEntry describes one folder index entry configured in Everything.ini.
type EverythingFolderEntry struct {
	Path                string `json:"path"`
	MonitorChanges      bool   `json:"monitorChanges"`
	UpdateIntervalHours int    `json:"updateIntervalHours"` // 0 = manual only; >0 = hours interval
	Available           bool   `json:"available"`
}

// EverythingIndexOverview summarizes non-NTFS/network volumes on this machine
// and the folder index entries currently configured in Everything.ini.
type EverythingIndexOverview struct {
	Supported         bool                    `json:"supported"`
	EverythingRunning bool                    `json:"everythingRunning"`
	ConfigPath        string                  `json:"configPath,omitempty"`
	Volumes           []IndexedVolume         `json:"volumes"`
	Folders           []EverythingFolderEntry `json:"folders"`
}

// EverythingFolderSyncRequest adds or removes folder index entries in Everything.ini
// and reloads the running Everything instance cleanly.
type EverythingFolderSyncRequest struct {
	Instance            string   `json:"instance"`
	AddPaths            []string `json:"addPaths,omitempty"`
	RemovePaths         []string `json:"removePaths,omitempty"`
	UpdateIntervalHours int      `json:"updateIntervalHours,omitempty"` // 0 = manual, 1..168 = hours (default 6 when adding)
	MonitorChanges      *bool    `json:"monitorChanges,omitempty"`
}

var (
	mprDLL                      = windows.NewLazySystemDLL("mpr.dll")
	procWNetGetConnectionW      = mprDLL.NewProc("WNetGetConnectionW")
	procGetLogicalDriveStringsW = kernel32DLL.NewProc("GetLogicalDriveStringsW")
	procGetVolumeInformationW   = kernel32DLL.NewProc("GetVolumeInformationW")

	everythingFoldersMu sync.Mutex

	unindexedDriveCacheMu sync.Mutex
	unindexedDriveCacheAt time.Time
	unindexedDriveCacheIn string
	unindexedDriveCache   []string

	everythingReloadedUnix atomic.Int64
)

const (
	everythingReloadGraceWindow = 3 * time.Minute
)

func markEverythingReloaded() {
	everythingReloadedUnix.Store(time.Now().Unix())
}

func isRecentlyReloadedEverything() bool {
	ts := everythingReloadedUnix.Load()
	if ts <= 0 {
		return false
	}
	return time.Since(time.Unix(ts, 0)) < everythingReloadGraceWindow
}

const (
	driveRemovable = 2
	driveRemote    = 4

	everythingFolderDefaultBufferSize   = 65536
	everythingFolderDefaultUpdateHours  = 6
	unindexedDriveCacheTTL              = 20 * time.Second
	volumeProbeTimeout                  = 650 * time.Millisecond
)

type everythingINIFolderRow struct {
	Path               string
	MonitorChanges     int
	BufferSize         int
	RescanIfFull       int
	UpdateType         int // 0=never, 1=interval, 2=scheduled day
	UpdateDay          int
	UpdateAt           int
	UpdateInterval     int
	UpdateIntervalType int // 0=minutes, 1=hours
}

type everythingINIConfig struct {
	AutoIncludeFixedNTFS bool
	AutoIncludeFixedReFS bool
	Folders              []everythingINIFolderRow
}

// InvalidateEverythingVolumeCache clears the cached list of unindexed drive labels.
func InvalidateEverythingVolumeCache() {
	unindexedDriveCacheMu.Lock()
	unindexedDriveCacheAt = time.Time{}
	unindexedDriveCache = nil
	unindexedDriveCacheMu.Unlock()
}

// ListUnindexedDriveLabels returns compact human-readable labels for currently
// mounted non-NTFS/network drives that are neither auto-indexed nor configured
// in Everything's folder index list (e.g. "H: (极空间-个人)", "F: (exFAT)").
func ListUnindexedDriveLabels(customInstance string) []string {
	inst := strings.TrimSpace(customInstance)
	unindexedDriveCacheMu.Lock()
	if !unindexedDriveCacheAt.IsZero() && unindexedDriveCacheIn == inst && time.Since(unindexedDriveCacheAt) < unindexedDriveCacheTTL {
		out := make([]string, len(unindexedDriveCache))
		copy(out, unindexedDriveCache)
		unindexedDriveCacheMu.Unlock()
		return out
	}
	unindexedDriveCacheMu.Unlock()

	// Skip probing individual folder os.Stat availability for passive hints so
	// offline network shares never stall DetectEverything or quick.snapshot.
	ov := inspectEverythingIndexOverview(inst, false)
	labels := unindexedDriveLabelsFromVolumes(ov.Volumes)

	unindexedDriveCacheMu.Lock()
	unindexedDriveCacheIn = inst
	unindexedDriveCacheAt = time.Now()
	unindexedDriveCache = make([]string, len(labels))
	copy(unindexedDriveCache, labels)
	unindexedDriveCacheMu.Unlock()
	return labels
}

func unindexedDriveLabelsFromVolumes(volumes []IndexedVolume) []string {
	labels := make([]string, 0, len(volumes))
	for _, v := range volumes {
		if v.AutoIndexed || v.FolderIndexed || len(v.IndexedSubfolders) > 0 || !v.Accessible {
			continue
		}
		// Only surface fixed non-NTFS (e.g. FUSE/exFAT/FAT32) and remote network
		// drives in quick-search hints; keep transient USB sticks out of passive hints.
		if v.DriveType != "fixed" && v.DriveType != "remote" {
			continue
		}
		desc := v.Drive
		switch {
		case v.Label != "":
			desc = fmt.Sprintf("%s (%s)", v.Drive, v.Label)
		case v.RemotePath != "":
			desc = fmt.Sprintf("%s (%s)", v.Drive, v.RemotePath)
		case v.FileSystem != "":
			desc = fmt.Sprintf("%s (%s)", v.Drive, v.FileSystem)
		}
		labels = append(labels, desc)
	}
	return labels
}

// InspectEverythingIndexOverview probes Windows logical drives and parses
// Everything.ini to report which non-NTFS/network drives are unindexed and what
// folder indexes Everything currently holds.
func InspectEverythingIndexOverview(customInstance string) EverythingIndexOverview {
	return inspectEverythingIndexOverview(customInstance, true)
}

func inspectEverythingIndexOverview(customInstance string, probeFolderAvailability bool) EverythingIndexOverview {
	hwnd, inst := findEverythingWindow(customInstance)
	effectiveInst := inst
	if hwnd == 0 {
		effectiveInst = strings.TrimSpace(customInstance)
	}

	iniPath, _, _ := resolveEverythingINIPath(hwnd, effectiveInst)
	iniCfg := everythingINIConfig{
		AutoIncludeFixedNTFS: true,
		AutoIncludeFixedReFS: true,
	}
	if iniPath != "" {
		if data, err := os.ReadFile(iniPath); err == nil {
			iniCfg = parseEverythingINIConfig(string(data))
		}
	}

	folders := make([]EverythingFolderEntry, 0, len(iniCfg.Folders))
	for _, row := range iniCfg.Folders {
		normPath := normalizeFolderDisplayPath(row.Path)
		if normPath == "" {
			continue
		}
		hours := rowToIntervalHours(row)
		folders = append(folders, EverythingFolderEntry{
			Path:                normPath,
			MonitorChanges:      row.MonitorChanges != 0,
			UpdateIntervalHours: hours,
			Available:           true,
		})
	}

	// Probe volumes and (optionally) configured folder paths concurrently so
	// offline NAS/network folders never compound serially.
	var volumes []IndexedVolume
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		volumes = enumerateWindowsVolumes(iniCfg, folders)
	}()
	if probeFolderAvailability && len(folders) > 0 {
		for i := range folders {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				folders[idx].Available = probePathAccessible(folders[idx].Path, 450*time.Millisecond)
			}(i)
		}
	}
	wg.Wait()

	return EverythingIndexOverview{
		Supported:         true,
		EverythingRunning: hwnd != 0,
		ConfigPath:        iniPath,
		Volumes:           volumes,
		Folders:           folders,
	}
}

// SyncEverythingFolders safely updates Everything.ini's folder index list
// (closing any running Everything client cleanly beforehand, backing up the INI,
// preserving all unrelated settings and existing folders, then silently
// restarting Everything with -startup) and invalidates EnvDock's search caches.
func SyncEverythingFolders(ctx context.Context, req EverythingFolderSyncRequest) (EverythingIndexOverview, EverythingStatus, error) {
	everythingFoldersMu.Lock()
	defer everythingFoldersMu.Unlock()

	hwnd, runningInst := findEverythingWindow(req.Instance)
	effectiveInst := runningInst
	if hwnd == 0 {
		effectiveInst = strings.TrimSpace(req.Instance)
	}

	iniPath, exePath, err := resolveEverythingINIPath(hwnd, effectiveInst)
	if err != nil {
		return InspectEverythingIndexOverview(req.Instance), DetectEverything(req.Instance), err
	}
	if iniPath == "" {
		return InspectEverythingIndexOverview(req.Instance), DetectEverything(req.Instance), errors.New("未找到 Everything 配置文件（Everything.ini），请先安装或启动一次 Everything")
	}

	addClean := make([]string, 0, len(req.AddPaths))
	for _, raw := range req.AddPaths {
		norm, normErr := normalizeEverythingFolderInput(raw)
		if normErr != nil {
			return InspectEverythingIndexOverview(req.Instance), DetectEverything(req.Instance), normErr
		}
		addClean = append(addClean, norm)
	}
	removeSet := make(map[string]bool, len(req.RemovePaths))
	for _, raw := range req.RemovePaths {
		if norm, normErr := normalizeEverythingFolderInput(raw); normErr == nil {
			removeSet[canonicalFolderKey(norm)] = true
		}
	}
	if len(addClean) == 0 && len(removeSet) == 0 {
		return InspectEverythingIndexOverview(req.Instance), DetectEverything(req.Instance), nil
	}

	wasRunning := hwnd != 0
	if wasRunning {
		if exePath == "" {
			exePath = FindInstalledEverything()
		}
		if exePath == "" {
			return InspectEverythingIndexOverview(req.Instance), DetectEverything(req.Instance), errors.New("已检测到 Everything 运行中，但无法定位 Everything.exe，无法安全重载配置")
		}
		if err := stopEverythingClientGracefully(ctx, exePath, effectiveInst, hwnd); err != nil {
			return InspectEverythingIndexOverview(req.Instance), DetectEverything(req.Instance), err
		}
	}

	rawBytes, err := os.ReadFile(iniPath)
	if err != nil {
		if wasRunning && exePath != "" {
			_ = launchEverythingSilent(exePath, effectiveInst)
		}
		return InspectEverythingIndexOverview(req.Instance), DetectEverything(req.Instance), fmt.Errorf("读取 Everything 配置失败：%w", err)
	}

	// Keep a fresh backup before mutating the user's Everything.ini.
	_ = os.WriteFile(iniPath+".envdock.bak", rawBytes, 0600)

	intervalHours := req.UpdateIntervalHours
	if intervalHours < 0 {
		intervalHours = 0
	}
	if intervalHours > 168 {
		intervalHours = 168
	}
	if len(addClean) > 0 && req.UpdateIntervalHours == 0 && req.MonitorChanges == nil {
		// Default to 6-hour interval when caller omitted explicit schedule.
		intervalHours = everythingFolderDefaultUpdateHours
	}
	monitorFn := func(p string) bool {
		if req.MonitorChanges != nil {
			return *req.MonitorChanges
		}
		return defaultMonitorChangesForPath(p)
	}

	updatedContent := applyEverythingFolderChangesWithMonitor(string(rawBytes), addClean, removeSet, monitorFn, intervalHours)
	if err := writeFileAtomic(iniPath, []byte(updatedContent)); err != nil {
		if wasRunning && exePath != "" {
			_ = launchEverythingSilent(exePath, effectiveInst)
		}
		return InspectEverythingIndexOverview(req.Instance), DetectEverything(req.Instance), fmt.Errorf("写入 Everything 配置失败（请确认配置文件可写）：%w", err)
	}

	if wasRunning || exePath != "" {
		if exePath == "" {
			exePath = FindInstalledEverything()
		}
		if exePath != "" {
			if err := launchEverythingSilent(exePath, effectiveInst); err != nil {
				return InspectEverythingIndexOverview(req.Instance), DetectEverything(req.Instance), fmt.Errorf("配置已写入，但重启 Everything 失败：%w", err)
			}
			_, _ = waitForEverythingReady(ctx, req.Instance, 8*time.Second)
		}
	}

	if len(addClean) > 0 {
		markEverythingReloaded()
	}
	InvalidateEverythingCache()
	InvalidateEverythingVolumeCache()

	ov := InspectEverythingIndexOverview(req.Instance)
	// Populate volume cache from the overview we just collected so DetectEverything
	// below does not trigger a second full drive enumeration.
	labels := unindexedDriveLabelsFromVolumes(ov.Volumes)
	unindexedDriveCacheMu.Lock()
	unindexedDriveCacheIn = strings.TrimSpace(req.Instance)
	unindexedDriveCacheAt = time.Now()
	unindexedDriveCache = labels
	unindexedDriveCacheMu.Unlock()

	return ov, DetectEverything(req.Instance), nil
}

func stopEverythingClientGracefully(ctx context.Context, exePath, instance string, hwnd uintptr) error {
	var pid uint32
	if hwnd != 0 {
		_, _, _ = procGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	}
	args := []string{"-exit"}
	if strings.TrimSpace(instance) != "" {
		args = []string{"-instance", strings.TrimSpace(instance), "-exit"}
	}
	exitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(exitCtx, exePath, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Run()

	deadline := time.Now().Add(5 * time.Second)
	for {
		curHwnd, _ := findEverythingWindow(instance)
		pidAlive := pid != 0 && isEverythingProcessAlive(pid)
		if curHwnd == 0 && !pidAlive {
			// Give Everything a brief moment to finish flushing Everything.ini / db.
			time.Sleep(180 * time.Millisecond)
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("等待 Everything 退出超时，已取消修改配置以避免覆盖；请手动退出 Everything 托盘图标后重试")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(120 * time.Millisecond):
		}
	}
}

func isEverythingProcessAlive(pid uint32) bool {
	if pid == 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	ev, err := windows.WaitForSingleObject(h, 0)
	if err != nil {
		return false
	}
	return ev == uint32(windows.WAIT_TIMEOUT)
}

func launchEverythingSilent(exePath, instance string) error {
	args := "-startup"
	if inst := strings.TrimSpace(instance); inst != "" {
		args = fmt.Sprintf(`-instance "%s" -startup`, strings.ReplaceAll(inst, `"`, ""))
	}
	return LaunchDesktopTarget(exePath, args, filepath.Dir(exePath), false)
}

func writeFileAtomic(target string, data []byte) error {
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".envdock-ev-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		// Windows os.Rename fails if target exists in some Go/OS edge cases;
		// use ReplaceFile-like MoveFileExW(MOVEFILE_REPLACE_EXISTING).
		fromPtr, pErr1 := windows.UTF16PtrFromString(tmpPath)
		toPtr, pErr2 := windows.UTF16PtrFromString(target)
		if pErr1 == nil && pErr2 == nil {
			if mErr := windows.MoveFileEx(fromPtr, toPtr, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH); mErr == nil {
				return nil
			}
		}
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func resolveEverythingINIPath(hwnd uintptr, instance string) (iniPath, exePath string, err error) {
	if hwnd != 0 {
		exePath = processImagePathForHWND(hwnd)
	}
	if exePath == "" {
		exePath = FindInstalledEverything()
	}
	fileName := "Everything.ini"
	if inst := strings.TrimSpace(instance); inst != "" {
		fileName = "Everything-" + inst + ".ini"
	}

	appDataDir := ""
	if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
		appDataDir = filepath.Join(appData, "Everything")
	}

	useAppData := false
	exeDir := ""
	if exePath != "" {
		exeDir = filepath.Dir(exePath)
		localINI := filepath.Join(exeDir, "Everything.ini")
		if raw, rErr := os.ReadFile(localINI); rErr == nil {
			if readINIBoolKey(string(raw), "app_data", false) {
				useAppData = true
			}
		}
	}

	var candidates []string
	if useAppData && appDataDir != "" {
		candidates = append(candidates, filepath.Join(appDataDir, fileName))
	}
	if exeDir != "" {
		candidates = append(candidates, filepath.Join(exeDir, fileName))
	}
	if !useAppData && appDataDir != "" {
		candidates = append(candidates, filepath.Join(appDataDir, fileName))
	}

	for _, p := range candidates {
		if info, statErr := os.Stat(p); statErr == nil && !info.IsDir() {
			return p, exePath, nil
		}
	}
	// If Everything is installed with app_data=1 but the user hasn't exited it yet
	// to create the INI, check AppData target as fallback only if it exists.
	return "", exePath, nil
}

func processImagePathForHWND(hwnd uintptr) string {
	if hwnd == 0 {
		return ""
	}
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
	buf := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil || size == 0 {
		return ""
	}
	return filepath.Clean(windows.UTF16ToString(buf[:size]))
}

func readINIBoolKey(content, key string, fallback bool) bool {
	prefix := strings.ToLower(key) + "="
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if strings.HasPrefix(strings.ToLower(trimmed), prefix) {
			val := strings.TrimSpace(trimmed[len(prefix):])
			return val == "1" || strings.EqualFold(val, "true")
		}
	}
	return fallback
}

func enumerateWindowsVolumes(iniCfg everythingINIConfig, folders []EverythingFolderEntry) []IndexedVolume {
	var buf [512]uint16
	n, _, _ := procGetLogicalDriveStringsW.Call(uintptr(len(buf)-1), uintptr(unsafe.Pointer(&buf[0])))
	if n == 0 || int(n) >= len(buf) {
		return []IndexedVolume{}
	}

	var roots []string
	start := 0
	for i := 0; i < int(n); i++ {
		if buf[i] == 0 {
			if i > start {
				roots = append(roots, windows.UTF16ToString(buf[start:i]))
			}
			start = i + 1
		}
	}

	// Probe each drive concurrently with a short timeout so offline network mounts
	// never stall the settings panel.
	results := make([]IndexedVolume, len(roots))
	valid := make([]bool, len(roots))
	var wg sync.WaitGroup
	for i, root := range roots {
		rootPtr, err := windows.UTF16PtrFromString(root)
		if err != nil {
			continue
		}
		dt, _, _ := procGetDriveTypeW.Call(uintptr(unsafe.Pointer(rootPtr)))
		var dtStr string
		switch dt {
		case driveFixed:
			dtStr = "fixed"
		case driveRemote:
			dtStr = "remote"
		case driveRemovable:
			dtStr = "removable"
		default:
			continue
		}
		valid[i] = true
		wg.Add(1)
		go func(idx int, r, driveType string) {
			defer wg.Done()
			results[idx] = probeSingleVolume(r, driveType, iniCfg, folders)
		}(i, root, dtStr)
	}
	wg.Wait()

	out := make([]IndexedVolume, 0, len(roots))
	for i, ok := range valid {
		if !ok {
			continue
		}
		out = append(out, results[i])
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].AutoIndexed != out[j].AutoIndexed {
			return !out[i].AutoIndexed // non-auto-indexed drives first
		}
		return out[i].Drive < out[j].Drive
	})
	return out
}

func probeSingleVolume(root, driveType string, iniCfg everythingINIConfig, folders []EverythingFolderEntry) IndexedVolume {
	drive := strings.TrimRight(root, `\`)
	vol := IndexedVolume{
		Drive:     drive,
		Root:      drive + `\`,
		DriveType: driveType,
	}

	type volMeta struct {
		label      string
		fs         string
		remotePath string
		accessible bool
	}
	ch := make(chan volMeta, 1)
	go func() {
		var m volMeta
		rootPtr, err := windows.UTF16PtrFromString(vol.Root)
		if err == nil {
			var volName [261]uint16
			var fsName [261]uint16
			ok, _, _ := procGetVolumeInformationW.Call(
				uintptr(unsafe.Pointer(rootPtr)),
				uintptr(unsafe.Pointer(&volName[0])),
				uintptr(len(volName)),
				0, 0, 0,
				uintptr(unsafe.Pointer(&fsName[0])),
				uintptr(len(fsName)),
			)
			if ok != 0 {
				m.accessible = true
				m.label = strings.TrimSpace(windows.UTF16ToString(volName[:]))
				m.fs = strings.TrimSpace(windows.UTF16ToString(fsName[:]))
			}
		}
		if driveType == "remote" {
			m.remotePath = queryWNetConnection(drive)
		}
		if !m.accessible {
			if _, err := os.Stat(vol.Root); err == nil {
				m.accessible = true
			}
		}
		ch <- m
	}()

	select {
	case m := <-ch:
		vol.Label = m.label
		vol.FileSystem = m.fs
		vol.RemotePath = m.remotePath
		vol.Accessible = m.accessible
	case <-time.After(volumeProbeTimeout):
		vol.Accessible = false
	}

	fsUpper := strings.ToUpper(vol.FileSystem)
	if driveType == "fixed" {
		if (fsUpper == "NTFS" && iniCfg.AutoIncludeFixedNTFS) || (fsUpper == "REFS" && iniCfg.AutoIncludeFixedReFS) {
			vol.AutoIndexed = true
		}
	}

	rootKey := canonicalFolderKey(vol.Root)
	drivePrefix := strings.ToLower(vol.Root)
	for _, f := range folders {
		fk := canonicalFolderKey(f.Path)
		if fk == rootKey {
			vol.FolderIndexed = true
		} else if strings.HasPrefix(strings.ToLower(normalizeFolderDisplayPath(f.Path)), drivePrefix) {
			vol.IndexedSubfolders = append(vol.IndexedSubfolders, f.Path)
		}
	}
	return vol
}

func queryWNetConnection(localDrive string) string {
	localPtr, err := windows.UTF16PtrFromString(localDrive)
	if err != nil {
		return ""
	}
	buf := make([]uint16, 512)
	bufLen := uint32(len(buf))
	r1, _, _ := procWNetGetConnectionW.Call(
		uintptr(unsafe.Pointer(localPtr)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bufLen)),
	)
	if r1 != 0 {
		return ""
	}
	return strings.TrimSpace(windows.UTF16ToString(buf))
}

func probePathAccessible(path string, timeout time.Duration) bool {
	ch := make(chan bool, 1)
	go func() {
		_, err := os.Stat(path)
		ch <- err == nil
	}()
	select {
	case ok := <-ch:
		return ok
	case <-time.After(timeout):
		return false
	}
}

// normalizeEverythingFolderInput validates and normalizes a Windows drive root,
// directory path, or UNC share path for Everything's folder index list.
func normalizeEverythingFolderInput(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 512 || strings.ContainsAny(s, "\x00\r\n\"") {
		return "", errors.New("索引目录路径无效")
	}
	// Handle bare drive letter like "h:" BEFORE filepath.Clean (which turns "h:" into "h:.").
	if len(s) == 2 && s[1] == ':' && ((s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z')) {
		return strings.ToUpper(s[:1]) + `:\`, nil
	}
	clean := filepath.Clean(s)
	if !filepath.IsAbs(clean) {
		return "", fmt.Errorf("索引目录必须为绝对路径或网络共享路径：%s", raw)
	}
	if len(clean) >= 2 && clean[1] == ':' {
		clean = strings.ToUpper(clean[:1]) + clean[1:]
	}
	return clean, nil
}

// normalizeFolderDisplayPath returns a clean display path (keeping trailing
// backslash for drive roots like "H:\", stripping it for subfolders).
func normalizeFolderDisplayPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if len(s) == 2 && s[1] == ':' {
		return strings.ToUpper(s[:1]) + `:\`
	}
	clean := filepath.Clean(s)
	if len(clean) == 2 && clean[1] == ':' {
		return strings.ToUpper(clean[:1]) + `:\`
	}
	if len(clean) >= 2 && clean[1] == ':' {
		clean = strings.ToUpper(clean[:1]) + clean[1:]
	}
	return clean
}

// formatPathForEverythingINI converts a normalized Windows path into Everything
// 1.4's canonical folder value (drive roots have no trailing slash, e.g. "H:",
// matching how Everything itself saves folders in Everything.ini).
func formatPathForEverythingINI(norm string) string {
	if len(norm) == 3 && norm[1] == ':' && norm[2] == '\\' {
		return strings.ToUpper(norm[:2])
	}
	return strings.TrimRight(norm, `\`)
}

// canonicalFolderKey produces a case-insensitive key treating "H:" and "H:\" as equal.
func canonicalFolderKey(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "/", `\`)
	if strings.HasPrefix(s, `\\`) {
		return strings.TrimRight(s, `\`)
	}
	if len(s) == 2 && s[1] == ':' {
		return s + `\`
	}
	clean := strings.ToLower(filepath.Clean(s))
	if len(clean) == 2 && clean[1] == ':' {
		return clean + `\`
	}
	return clean
}

func rowToIntervalHours(r everythingINIFolderRow) int {
	if r.UpdateType == 0 {
		return 0
	}
	if r.UpdateType == 2 {
		return 24
	}
	if r.UpdateIntervalType == 0 {
		// Minutes -> round up to at least 1 hour for simple UI representation
		if r.UpdateInterval <= 0 {
			return 1
		}
		h := (r.UpdateInterval + 59) / 60
		if h < 1 {
			h = 1
		}
		return h
	}
	if r.UpdateInterval <= 0 {
		return everythingFolderDefaultUpdateHours
	}
	return r.UpdateInterval
}

func parseEverythingINIConfig(content string) everythingINIConfig {
	cfg := everythingINIConfig{
		AutoIncludeFixedNTFS: true,
		AutoIncludeFixedReFS: true,
	}
	kv := make(map[string]string, 16)
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		if line == "" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "[") {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(line[:eq]))
		v := strings.TrimSpace(line[eq+1:])
		switch k {
		case "auto_include_fixed_volumes":
			cfg.AutoIncludeFixedNTFS = v != "0"
		case "auto_include_fixed_refs_volumes":
			cfg.AutoIncludeFixedReFS = v != "0"
		case "folders",
			"folder_monitor_changes",
			"folder_buffer_size_list",
			"folder_rescan_if_full_list",
			"folder_update_types",
			"folder_update_days",
			"folder_update_ats",
			"folder_update_intervals",
			"folder_update_interval_types":
			kv[k] = v
		}
	}

	paths := parseEverythingINIStringList(kv["folders"])
	if len(paths) == 0 {
		return cfg
	}
	monitors := parseEverythingINIIntList(kv["folder_monitor_changes"])
	bufs := parseEverythingINIIntList(kv["folder_buffer_size_list"])
	rescans := parseEverythingINIIntList(kv["folder_rescan_if_full_list"])
	uTypes := parseEverythingINIIntList(kv["folder_update_types"])
	uDays := parseEverythingINIIntList(kv["folder_update_days"])
	uAts := parseEverythingINIIntList(kv["folder_update_ats"])
	uIntervals := parseEverythingINIIntList(kv["folder_update_intervals"])
	uIntTypes := parseEverythingINIIntList(kv["folder_update_interval_types"])

	getInt := func(arr []int, i, def int) int {
		if i < len(arr) {
			return arr[i]
		}
		return def
	}

	cfg.Folders = make([]everythingINIFolderRow, 0, len(paths))
	for i, p := range paths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		cfg.Folders = append(cfg.Folders, everythingINIFolderRow{
			Path:               p,
			MonitorChanges:     getInt(monitors, i, 1),
			BufferSize:         getInt(bufs, i, everythingFolderDefaultBufferSize),
			RescanIfFull:       getInt(rescans, i, 0),
			UpdateType:         getInt(uTypes, i, 1),
			UpdateDay:          getInt(uDays, i, 0),
			UpdateAt:           getInt(uAts, i, 3),
			UpdateInterval:     getInt(uIntervals, i, everythingFolderDefaultUpdateHours),
			UpdateIntervalType: getInt(uIntTypes, i, 1),
		})
	}
	return cfg
}

// parseEverythingINIStringList parses Everything.ini's comma-separated list of
// quoted (C/JSON backslash-escaped) or unquoted folder paths.
func parseEverythingINIStringList(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var out []string
	n := len(raw)
	i := 0
	for i < n {
		for i < n && (raw[i] == ' ' || raw[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		if raw[i] == '"' {
			i++
			var b strings.Builder
			for i < n {
				ch := raw[i]
				if ch == '\\' && i+1 < n {
					next := raw[i+1]
					if next == '\\' || next == '"' {
						b.WriteByte(next)
						i += 2
						continue
					}
				}
				if ch == '"' {
					i++
					break
				}
				b.WriteByte(ch)
				i++
			}
			out = append(out, b.String())
			for i < n && raw[i] != ',' {
				i++
			}
			if i < n && raw[i] == ',' {
				i++
			}
		} else {
			start := i
			for i < n && raw[i] != ',' {
				i++
			}
			tok := strings.TrimSpace(raw[start:i])
			if tok != "" {
				out = append(out, tok)
			}
			if i < n && raw[i] == ',' {
				i++
			}
		}
	}
	return out
}

func formatEverythingINIStringList(items []string) string {
	if len(items) == 0 {
		return ""
	}
	parts := make([]string, len(items))
	for i, s := range items {
		escaped := strings.ReplaceAll(s, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		parts[i] = `"` + escaped + `"`
	}
	return strings.Join(parts, ",")
}

func parseEverythingINIIntList(raw string) []int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		v, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			out = append(out, 0)
			continue
		}
		out = append(out, v)
	}
	return out
}

func formatEverythingINIIntList(vals []int) string {
	if len(vals) == 0 {
		return ""
	}
	parts := make([]string, len(vals))
	for i, v := range vals {
		parts[i] = strconv.Itoa(v)
	}
	return strings.Join(parts, ",")
}

func applyEverythingFolderChanges(content string, addPaths []string, removeKeys map[string]bool, monitorChanges bool, intervalHours int) string {
	return applyEverythingFolderChangesWithMonitor(content, addPaths, removeKeys, func(string) bool { return monitorChanges }, intervalHours)
}

// defaultMonitorChangesForPath disables ReadDirectoryChangesW monitoring by
// default on UNC shares, mapped network drives, and virtual/FUSE/WebDAV mounts
// so Everything relies on scheduled rescans instead of spinning CPU or holding
// database write locks on remote filesystems.
func defaultMonitorChangesForPath(normPath string) bool {
	if strings.HasPrefix(normPath, `\\`) {
		return false
	}
	vol := filepath.VolumeName(normPath)
	if len(vol) != 2 || vol[1] != ':' {
		return false
	}
	root := strings.ToUpper(vol) + `\`
	rootPtr, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return false
	}
	dt, _, _ := procGetDriveTypeW.Call(uintptr(unsafe.Pointer(rootPtr)))
	if dt == driveRemote {
		return false
	}
	var fsName [261]uint16
	ok, _, _ := procGetVolumeInformationW.Call(
		uintptr(unsafe.Pointer(rootPtr)),
		0, 0, 0, 0, 0,
		uintptr(unsafe.Pointer(&fsName[0])),
		uintptr(len(fsName)),
	)
	if ok == 0 {
		return false
	}
	return isLocalPhysicalFileSystem(windows.UTF16ToString(fsName[:]))
}

func isLocalPhysicalFileSystem(fs string) bool {
	u := strings.ToUpper(strings.TrimSpace(fs))
	switch u {
	case "NTFS", "REFS", "EXFAT", "FAT32", "FAT", "UDF":
		return true
	default:
		return false
	}
}

func applyEverythingFolderChangesWithMonitor(content string, addPaths []string, removeKeys map[string]bool, monitorFn func(string) bool, intervalHours int) string {
	parsed := parseEverythingINIConfig(content)
	rows := make([]everythingINIFolderRow, 0, len(parsed.Folders)+len(addPaths))
	existingIdx := make(map[string]int, len(parsed.Folders))

	for _, r := range parsed.Folders {
		k := canonicalFolderKey(r.Path)
		if k == "" || removeKeys[k] {
			continue
		}
		if _, dup := existingIdx[k]; dup {
			continue
		}
		existingIdx[k] = len(rows)
		rows = append(rows, r)
	}

	uType := 1
	uInterval := intervalHours
	if intervalHours <= 0 {
		uType = 0
		uInterval = everythingFolderDefaultUpdateHours
	}

	for _, p := range addPaths {
		k := canonicalFolderKey(p)
		if k == "" {
			continue
		}
		monVal := 0
		if monitorFn != nil && monitorFn(p) {
			monVal = 1
		}
		iniPathVal := formatPathForEverythingINI(p)
		newRow := everythingINIFolderRow{
			Path:               iniPathVal,
			MonitorChanges:     monVal,
			BufferSize:         everythingFolderDefaultBufferSize,
			RescanIfFull:       0,
			UpdateType:         uType,
			UpdateDay:          0,
			UpdateAt:           3,
			UpdateInterval:     uInterval,
			UpdateIntervalType: 1, // hours
		}
		if idx, exists := existingIdx[k]; exists {
			rows[idx] = newRow
		} else {
			existingIdx[k] = len(rows)
			rows = append(rows, newRow)
		}
	}

	pathList := make([]string, len(rows))
	monList := make([]int, len(rows))
	bufList := make([]int, len(rows))
	rescanList := make([]int, len(rows))
	typeList := make([]int, len(rows))
	dayList := make([]int, len(rows))
	atList := make([]int, len(rows))
	intList := make([]int, len(rows))
	intTypeList := make([]int, len(rows))
	for i, r := range rows {
		pathList[i] = r.Path
		monList[i] = r.MonitorChanges
		bufList[i] = r.BufferSize
		rescanList[i] = r.RescanIfFull
		typeList[i] = r.UpdateType
		dayList[i] = r.UpdateDay
		atList[i] = r.UpdateAt
		intList[i] = r.UpdateInterval
		intTypeList[i] = r.UpdateIntervalType
	}

	updates := map[string]string{
		"folders":                      formatEverythingINIStringList(pathList),
		"folder_monitor_changes":       formatEverythingINIIntList(monList),
		"folder_buffer_size_list":      formatEverythingINIIntList(bufList),
		"folder_rescan_if_full_list":   formatEverythingINIIntList(rescanList),
		"folder_update_types":          formatEverythingINIIntList(typeList),
		"folder_update_days":           formatEverythingINIIntList(dayList),
		"folder_update_ats":            formatEverythingINIIntList(atList),
		"folder_update_intervals":      formatEverythingINIIntList(intList),
		"folder_update_interval_types": formatEverythingINIIntList(intTypeList),
	}
	orderedKeys := []string{
		"folders",
		"folder_monitor_changes",
		"folder_buffer_size_list",
		"folder_rescan_if_full_list",
		"folder_update_types",
		"folder_update_days",
		"folder_update_ats",
		"folder_update_intervals",
		"folder_update_interval_types",
	}

	lineEnding := "\r\n"
	if !strings.Contains(content, "\r\n") && strings.Contains(content, "\n") {
		lineEnding = "\n"
	}
	hadTrailingNL := strings.HasSuffix(content, "\n")
	rawLines := strings.Split(strings.TrimRight(content, "\r\n"), "\n")

	seenKeys := make(map[string]bool, len(updates))
	outLines := make([]string, 0, len(rawLines)+len(updates))
	for _, rawLine := range rawLines {
		line := strings.TrimSuffix(rawLine, "\r")
		if eq := strings.IndexByte(line, '='); eq > 0 && !strings.HasPrefix(line, ";") && !strings.HasPrefix(line, "[") {
			k := strings.ToLower(strings.TrimSpace(line[:eq]))
			if newVal, ok := updates[k]; ok {
				seenKeys[k] = true
				outLines = append(outLines, k+"="+newVal)
				continue
			}
		}
		outLines = append(outLines, line)
	}
	for _, k := range orderedKeys {
		if !seenKeys[k] {
			outLines = append(outLines, k+"="+updates[k])
		}
	}

	res := strings.Join(outLines, lineEnding)
	if hadTrailingNL {
		res += lineEnding
	}
	return res
}
