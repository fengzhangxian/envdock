//go:build darwin

package winsys

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// ExplorerFolder describes an open macOS Finder window folder.
type ExplorerFolder struct {
	HWND      uintptr `json:"hwnd"`
	TabHWND   uintptr `json:"tabHwnd,omitempty"`
	Path      string  `json:"path"`
	Name      string  `json:"name"`
	ActiveTab bool    `json:"activeTab"`
}

// FileDialogInfo describes a detected native file dialog (Windows-only today).
type FileDialogInfo struct {
	HWND       uintptr `json:"hwnd"`
	Title      string  `json:"title"`
	RectLeft   int32   `json:"left"`
	RectTop    int32   `json:"top"`
	RectRight  int32   `json:"right"`
	RectBottom int32   `json:"bottom"`
}

// WindowRect describes a screen bounding rectangle.
type WindowRect struct {
	Left   int32 `json:"left"`
	Top    int32 `json:"top"`
	Right  int32 `json:"right"`
	Bottom int32 `json:"bottom"`
}

// MonitorPhysInfo describes a monitor's bounding rectangle.
type MonitorPhysInfo struct {
	MonitorRect WindowRect
	WorkRect    WindowRect
	IsPrimary   bool
}

// DirectoryItem represents a direct child entry of a local directory.
type DirectoryItem struct {
	Name       string `json:"name"`
	Dir        string `json:"dir"`
	Path       string `json:"path"`
	IsDir      bool   `json:"isDir"`
	Size       int64  `json:"size"`
	ModifiedAt int64  `json:"modifiedAt,omitempty"`
}

type ShellEventKind int

const (
	ShellEventExplorerType ShellEventKind = iota + 1
	ShellEventQuickSwitch
	ShellEventDialogActive
	ShellEventDialogMoved
	ShellEventDialogInactive
	ShellEventDoubleCtrlQuick
	ShellEventDoubleCtrlMain
)

type DoubleCtrlTarget int32

const (
	DoubleCtrlNone  DoubleCtrlTarget = 0
	DoubleCtrlQuick DoubleCtrlTarget = 1
	DoubleCtrlMain  DoubleCtrlTarget = 2
)

// IsDoubleCtrlHotkey reports whether raw represents the double-tap Ctrl shortcut.
func IsDoubleCtrlHotkey(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "double+ctrl", "double+control", "ctrl+ctrl", "control+control", "双击 ctrl", "双击ctrl":
		return true
	default:
		return false
	}
}

type ShellEvent struct {
	Kind        ShellEventKind
	TargetHWND  uintptr
	Char        rune
	Instant     bool
	AutoSyncDir string
}

// ShellWatcher is a lightweight macOS shell lifecycle stub (global shortcuts are handled natively by MyGo).
type ShellWatcher struct{}

func StartShellWatcher(_, _ bool, _ func(ShellEvent)) *ShellWatcher { return &ShellWatcher{} }
func (*ShellWatcher) SetOptions(_, _ bool)                          {}
func (*ShellWatcher) SetDoubleCtrlTarget(DoubleCtrlTarget)          {}
func (*ShellWatcher) SetHotkeyRecording(bool)                       {}
func (*ShellWatcher) LastExplorerHWND() uintptr                     { return 0 }
func (*ShellWatcher) MarkExplorerVirtual(uintptr)                   {}
func (*ShellWatcher) ActiveDialogInfo() (FileDialogInfo, bool)      { return FileDialogInfo{}, false }
func (*ShellWatcher) Stop()                                         {}

// ListExplorerFolders queries open macOS Finder windows via AppleScript.
func ListExplorerFolders(_ uintptr) []ExplorerFolder {
	script := `tell application "Finder"
	if not running then return ""
	set out to {}
	repeat with w in Finder windows
		try
			set p to POSIX path of (target of w as alias)
			set end of out to p
		end try
	end repeat
	set AppleScript's text item delimiters to linefeed
	return out as text
end tell`
	raw, err := exec.Command("/usr/bin/osascript", "-e", script).Output()
	if err != nil {
		return []ExplorerFolder{}
	}
	seen := make(map[string]bool)
	var out []ExplorerFolder
	for idx, line := range strings.Split(string(raw), "\n") {
		p := filepath.Clean(strings.TrimSpace(line))
		if p == "" || !filepath.IsAbs(p) {
			continue
		}
		key := strings.ToLower(p)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, ExplorerFolder{
			HWND:      uintptr(idx + 1),
			Path:      p,
			Name:      filepath.Base(p),
			ActiveTab: idx == 0,
		})
	}
	return out
}

// ListDirectoryItems lists direct children of a local directory, folders first.
func ListDirectoryItems(dir string, maxItems int) ([]DirectoryItem, error) {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" {
		return nil, errors.New("目录为空")
	}
	entries, err := os.ReadDir(clean)
	if err != nil {
		return nil, err
	}
	if maxItems <= 0 {
		maxItems = 2000
	}
	out := make([]DirectoryItem, 0, min(len(entries), maxItems))
	for _, entry := range entries {
		if len(out) >= maxItems {
			break
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		info, infoErr := entry.Info()
		var size int64 = -1
		var mod int64
		if infoErr == nil {
			if !info.IsDir() {
				size = info.Size()
			}
			mod = info.ModTime().Unix()
		}
		out = append(out, DirectoryItem{
			Name:       name,
			Dir:        clean,
			Path:       filepath.Join(clean, name),
			IsDir:      entry.IsDir(),
			Size:       size,
			ModifiedAt: mod,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

func ExplorerFolderForHWND(_ uintptr) string {
	folders := ListExplorerFolders(0)
	if len(folders) > 0 {
		return folders[0].Path
	}
	return ""
}

func SelectItemInExplorer(_ uintptr, path string) error  { return RevealInExplorer(path) }
func NavigateExplorer(_ uintptr, path string) error      { return OpenPath(path) }
func InspectFileDialog(_ uintptr) (FileDialogInfo, bool) { return FileDialogInfo{}, false }
func FileDialogCurrentDir(_ uintptr) string              { return "" }
func NavigateFileDialog(_ uintptr, _ string) error       { return errors.New("macOS 暂不支持自动跳转系统文件对话框") }
func ForceForegroundWindow(_ uintptr)                    {}
func SetWindowDarkTitleBar(_ uintptr, _ bool)            {}
func SystemPrefersDarkTheme() bool                       { return false }
func ForegroundWindow() uintptr                          { return 0 }
func ReleaseMouseCapture()                               {}
func GetWindowBounds(_ uintptr) (WindowRect, bool)       { return WindowRect{}, false }
func MonitorInfoForRect(_ WindowRect) (MonitorPhysInfo, bool) {
	return MonitorPhysInfo{}, false
}
