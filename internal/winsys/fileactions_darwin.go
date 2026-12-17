//go:build darwin

package winsys

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

// InstalledEditor describes a local code/text editor detected on macOS.
type InstalledEditor struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"`
}

var (
	priorityDirsOnce   sync.Once
	cachedPriorityDirs []string

	editorsMu     sync.RWMutex
	cachedEditors []InstalledEditor
)

// DefaultPriorityDirs returns the standard macOS user folders (Desktop, Documents, Downloads).
func DefaultPriorityDirs() []string {
	priorityDirsOnce.Do(func() {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return
		}
		for _, sub := range []string{"Desktop", "Documents", "Downloads"} {
			p := filepath.Join(home, sub)
			if st, err := os.Stat(p); err == nil && st.IsDir() {
				cachedPriorityDirs = append(cachedPriorityDirs, p)
			}
		}
	})
	if len(cachedPriorityDirs) == 0 {
		return []string{}
	}
	out := make([]string, len(cachedPriorityDirs))
	copy(out, cachedPriorityDirs)
	return out
}

// OpenURL opens a validated HTTP(S) URL in the default macOS browser.
func OpenURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return errors.New("无效的 HTTP/HTTPS 网址")
	}
	return exec.Command("/usr/bin/open", u.String()).Start()
}

// LaunchDesktopTarget launches a macOS .app bundle, system URI, or executable.
func LaunchDesktopTarget(target, args, workDir string, _ bool) error {
	raw := strings.TrimSpace(target)
	if raw == "" {
		return errors.New("缺少目标程序路径")
	}
	lowRaw := strings.ToLower(raw)
	if strings.HasPrefix(lowRaw, "x-apple.") || strings.Contains(raw, "://") {
		return exec.Command("/usr/bin/open", raw).Start()
	}
	clean := filepath.Clean(raw)
	if strings.HasSuffix(strings.ToLower(clean), ".app") {
		cmdArgs := []string{"-a", clean}
		if strings.TrimSpace(args) != "" {
			cmdArgs = append(cmdArgs, "--args")
			cmdArgs = append(cmdArgs, strings.Fields(args)...)
		}
		return exec.Command("/usr/bin/open", cmdArgs...).Start()
	}
	cmd := exec.Command(clean, strings.Fields(args)...)
	if strings.TrimSpace(workDir) != "" {
		cmd.Dir = workDir
	}
	return cmd.Start()
}

// OpenPath opens a file or folder with its default macOS handler.
func OpenPath(path string) error {
	clean := filepath.Clean(strings.TrimSpace(path))
	if clean == "" {
		return errors.New("路径为空")
	}
	return exec.Command("/usr/bin/open", clean).Start()
}

// RevealInExplorer reveals and selects a file or folder in macOS Finder.
func RevealInExplorer(path string) error {
	clean := filepath.Clean(strings.TrimSpace(path))
	if clean == "" {
		return errors.New("路径为空")
	}
	return exec.Command("/usr/bin/open", "-R", clean).Start()
}

// OpenInTerminal opens the target directory (or file's parent directory) in a macOS terminal.
func OpenInTerminal(path string) error {
	clean := filepath.Clean(strings.TrimSpace(path))
	if info, err := os.Stat(clean); err == nil && !info.IsDir() {
		clean = filepath.Dir(clean)
	}
	for _, app := range []string{"/Applications/Ghostty.app", "/Applications/Warp.app", "/Applications/iTerm.app", "/System/Applications/Utilities/Terminal.app"} {
		if st, err := os.Stat(app); err == nil && st.IsDir() {
			return exec.Command("/usr/bin/open", "-a", app, clean).Start()
		}
	}
	return exec.Command("/usr/bin/open", "-a", "Terminal", clean).Start()
}

func detectMacEditors() []InstalledEditor {
	candidates := []struct {
		id      string
		name    string
		bundles []string
	}{
		{"vscode", "VS Code", []string{"/Applications/Visual Studio Code.app", "Visual Studio Code.app"}},
		{"cursor", "Cursor", []string{"/Applications/Cursor.app", "Cursor.app"}},
		{"windsurf", "Windsurf", []string{"/Applications/Windsurf.app", "Windsurf.app"}},
		{"trae", "Trae", []string{"/Applications/Trae.app", "Trae.app"}},
		{"zed", "Zed", []string{"/Applications/Zed.app", "Zed.app"}},
		{"sublime", "Sublime Text", []string{"/Applications/Sublime Text.app", "Sublime Text.app"}},
		{"idea", "IntelliJ IDEA", []string{"/Applications/IntelliJ IDEA.app", "/Applications/IntelliJ IDEA CE.app"}},
		{"goland", "GoLand", []string{"/Applications/GoLand.app"}},
		{"webstorm", "WebStorm", []string{"/Applications/WebStorm.app"}},
		{"pycharm", "PyCharm", []string{"/Applications/PyCharm.app", "/Applications/PyCharm CE.app"}},
		{"xcode", "Xcode", []string{"/Applications/Xcode.app"}},
	}
	home, _ := os.UserHomeDir()
	var out []InstalledEditor
	for _, c := range candidates {
		for _, b := range c.bundles {
			p := b
			if !filepath.IsAbs(p) && home != "" {
				p = filepath.Join(home, "Applications", p)
			}
			if st, err := os.Stat(p); err == nil && st.IsDir() {
				out = append(out, InstalledEditor{ID: c.id, Name: c.name, Path: p})
				break
			}
		}
	}
	return out
}

// RefreshInstalledEditorsWithApps updates the cached macOS editor list.
func RefreshInstalledEditorsWithApps(_ []InstalledApp) {
	ed := detectMacEditors()
	editorsMu.Lock()
	cachedEditors = ed
	editorsMu.Unlock()
}

// DetectInstalledEditorsWithApps returns installed macOS editors for quick actions.
func DetectInstalledEditorsWithApps(_ []InstalledApp) []InstalledEditor {
	editorsMu.RLock()
	if cachedEditors != nil {
		out := append([]InstalledEditor(nil), cachedEditors...)
		editorsMu.RUnlock()
		return out
	}
	editorsMu.RUnlock()
	ed := detectMacEditors()
	editorsMu.Lock()
	cachedEditors = ed
	editorsMu.Unlock()
	return append([]InstalledEditor(nil), ed...)
}

// OpenFilesWithEditor opens one or more paths in the selected macOS editor.
func OpenFilesWithEditor(editorID string, paths []string) error {
	if len(paths) == 0 {
		return errors.New("未指定要打开的文件")
	}
	editors := DetectInstalledEditorsWithApps(nil)
	var targetApp string
	for _, ed := range editors {
		if strings.EqualFold(ed.ID, strings.TrimSpace(editorID)) {
			targetApp = ed.Path
			break
		}
	}
	if targetApp == "" && len(editors) > 0 {
		targetApp = editors[0].Path
	}
	if targetApp == "" {
		return errors.New("未找到所选编辑器")
	}
	args := append([]string{"-a", targetApp}, paths...)
	return exec.Command("/usr/bin/open", args...).Start()
}

// OpenWithDialog reveals the file in Finder on macOS so the user can pick an app via Open With.
func OpenWithDialog(path string) error {
	return RevealInExplorer(path)
}

// OpenFileProperties opens Finder's "Get Info" inspector window for path on macOS.
func OpenFileProperties(path string) error {
	clean := filepath.Clean(strings.TrimSpace(path))
	script := `on run argv
	set p to POSIX file (item 1 of argv)
	tell application "Finder"
		activate
		open information window of (p as alias)
	end tell
end run`
	return exec.Command("/usr/bin/osascript", "-e", script, clean).Start()
}

// ShowNativeContextMenu reveals the item in Finder on macOS (macOS does not expose Windows Explorer's shell popup menu API).
func ShowNativeContextMenu(path string, _, _ int32) error {
	return RevealInExplorer(path)
}

// MoveFilesToRecycleBin moves files safely to the macOS Trash via Finder.
func MoveFilesToRecycleBin(paths []string) error {
	if len(paths) == 0 {
		return errors.New("未指定要删除的文件")
	}
	script := `on run argv
	tell application "Finder"
		repeat with f in argv
			delete (POSIX file (f as text) as alias)
		end repeat
	end tell
end run`
	args := append([]string{"-e", script}, paths...)
	if out, err := exec.Command("/usr/bin/osascript", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("移至废纸篓失败：%s", strings.TrimSpace(string(out)))
	}
	return nil
}

// CopyFilesToClipboard copies file references to the macOS pasteboard (Cmd+V pastes the files in Finder/apps).
func CopyFilesToClipboard(paths []string) error {
	if len(paths) == 0 {
		return errors.New("未指定要复制的文件")
	}
	script := `on run argv
	set fileList to {}
	repeat with f in argv
		set end of fileList to (POSIX file (f as text))
	end repeat
	if (count of fileList) is 1 then
		set the clipboard to (item 1 of fileList)
	else
		set the clipboard to fileList
	end if
end run`
	args := append([]string{"-e", script}, paths...)
	if out, err := exec.Command("/usr/bin/osascript", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("复制文件到剪贴板失败：%s", strings.TrimSpace(string(out)))
	}
	return nil
}

// PrepareFileDrag is a no-op on macOS.
func PrepareFileDrag() error { return nil }

// StartFilesDrag copies the files to the macOS pasteboard as a graceful fallback on macOS.
func StartFilesDrag(paths []string) (bool, error) {
	if err := CopyFilesToClipboard(paths); err != nil {
		return false, err
	}
	return false, nil
}

// WarmDragBroker / CloseDragBroker / HandleDragBrokerArgs are Windows OLE broker no-ops on macOS.
func WarmDragBroker()                  {}
func CloseDragBroker()                 {}
func HandleDragBrokerArgs([]string) (bool, int) { return false, 0 }
