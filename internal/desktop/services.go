package desktop

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"envdock/internal/winsys"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
)

const (
	minimizeToTray = 1 << iota
	closeToTray
)

var errNotRunning = errors.New("desktop: application window is not available")

// Services provides the native capabilities used by the business layer. The
// zero value is usable once passed to Run and the main window is ready.
type Services struct {
	window          atomic.Pointer[mygo.Window]
	quickWindow     atomic.Pointer[mygo.Window]
	shellWatcher    atomic.Pointer[winsys.ShellWatcher]
	trayBehavior    atomic.Uint32
	dialogBusy      atomic.Bool
	quickShownAt    atomic.Int64
	quickSessionGen atomic.Uint64
	quickHideGen    atomic.Uint64
	quickHiding          atomic.Bool
	quickDragging        atomic.Bool
	dialogDockedActive   atomic.Bool
	dialogExpanded       atomic.Bool
	dialogDockedHWND     atomic.Uintptr
	quickHotkeyErr       atomic.Value // string
	quickResizeSeq       uint64       // only accessed on MyGo's UI thread
	quickAnchorActive    bool         // only accessed on MyGo's UI thread
	quickAnchorX         int          // only accessed on MyGo's UI thread
	quickAnchorY         int          // only accessed on MyGo's UI thread
	quickAnchorMaxH      int          // only accessed on MyGo's UI thread
	hotkey               string       // only accessed on MyGo's UI thread
	quickHotkey          string       // only accessed on MyGo's UI thread
	quickHotkey2         string       // only accessed on MyGo's UI thread
	explorerOpenMu       sync.Mutex
	explorerOpenHWND     uintptr
	explorerOpenAt       time.Time
	explorerOpenPending  bool
	explorerPendingChars string
	quickEvalMu          sync.Mutex
	quickEvalClosed      bool
	quickEvalCh          chan quickEvalJob
}

func NewServices() *Services { return &Services{} }

func (s *Services) SetTrayBehavior(minimize, close bool) {
	var flags uint32
	if minimize {
		flags |= minimizeToTray
	}
	if close {
		flags |= closeToTray
	}
	s.trayBehavior.Store(flags)
}

func isLightThemeID(theme string) bool {
	switch strings.ToLower(strings.TrimSpace(theme)) {
	case "light", "sand", "mint", "sakura", "slate", "lavender":
		return true
	default:
		return false
	}
}

func resolveDarkTitleBar(theme string) bool {
	norm := strings.ToLower(strings.TrimSpace(theme))
	if norm == "" || norm == "system" {
		return winsys.SystemPrefersDarkTheme()
	}
	return !isLightThemeID(norm)
}

func (s *Services) setWindowThemeOnMain(theme string) {
	win := s.window.Load()
	if win == nil || win.IsDestroyed() {
		return
	}
	dark := resolveDarkTitleBar(theme)
	winsys.SetWindowDarkTitleBar(win.NativeHandle(), dark)
	if dark {
		win.SetWindowButtonsTheme(mygo.ThemeDark)
	} else {
		win.SetWindowButtonsTheme(mygo.ThemeLight)
	}
}

// SetWindowTheme syncs the native OS titlebar (e.g. Windows DWM dark/light bar)
// with the currently active or previewed EnvDock theme.
func (s *Services) SetWindowTheme(theme string) {
	dark := resolveDarkTitleBar(theme)
	go mygo.RunOnMain(func() {
		win := s.window.Load()
		if win == nil || win.IsDestroyed() {
			return
		}
		winsys.SetWindowDarkTitleBar(win.NativeHandle(), dark)
		if dark {
			win.SetWindowButtonsTheme(mygo.ThemeDark)
		} else {
			win.SetWindowButtonsTheme(mygo.ThemeLight)
		}
	})
}

func (s *Services) liveWindow(ctx context.Context) (*mygo.Window, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	win := s.window.Load()
	if win == nil || win.IsDestroyed() {
		return nil, errNotRunning
	}
	return win, nil
}

func (s *Services) WriteClipboard(ctx context.Context, text string) error {
	if _, err := s.liveWindow(ctx); err != nil {
		return err
	}
	return mygo.Clipboard.Write(transfer.TextData(text))
}

// SaveFile returns the chosen path. An empty path and nil error mean canceled.
func (s *Services) SaveFile(ctx context.Context, suggestedName string) (string, error) {
	parent, err := s.beginDialog(ctx)
	if err != nil {
		return "", err
	}
	defer s.dialogBusy.Store(false)
	if suggestedName != "" {
		suggestedName = filepath.Base(suggestedName)
	}
	path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
		Parent: parent, Title: "保存文件", DefaultPath: suggestedName,
	})
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return "", err
	}
	return path, nil
}

// OpenFile returns the chosen path. An empty path and nil error mean canceled.
func (s *Services) OpenFile(ctx context.Context) (string, error) {
	return s.OpenFileWithFilters(ctx, "打开文件", "", nil)
}

// OpenFileWithFilters opens a file picker with an optional extension filter.
func (s *Services) OpenFileWithFilters(ctx context.Context, title, filterName string, extensions []string) (string, error) {
	parent, err := s.beginDialog(ctx)
	if err != nil {
		return "", err
	}
	defer s.dialogBusy.Store(false)
	if strings.TrimSpace(title) == "" {
		title = "打开文件"
	}
	opts := mygo.OpenDialogOptions{Parent: parent, Title: title}
	if strings.TrimSpace(filterName) != "" && len(extensions) > 0 {
		opts.Filters = []mygo.FileFilter{{Name: filterName, Extensions: extensions}}
	}
	paths, err := mygo.Dialog.Open(opts)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil || len(paths) == 0 {
		return "", err
	}
	return paths[0], nil
}

// PickFolder opens a native folder picker dialog and returns the selected path.
func (s *Services) PickFolder(ctx context.Context, title string) (string, error) {
	parent, err := s.beginDialog(ctx)
	if err != nil {
		return "", err
	}
	defer s.dialogBusy.Store(false)
	if strings.TrimSpace(title) == "" {
		title = "选择文件夹"
	}
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent:    parent,
		Title:     title,
		Directory: true,
	})
	if err == nil {
		err = ctx.Err()
	}
	if err != nil || len(paths) == 0 {
		return "", err
	}
	return paths[0], nil
}

// SetShellAssistantOptions updates live Quick Switch and Explorer type-to-search toggles.
func (s *Services) SetShellAssistantOptions(quickSwitchEnabled, explorerTypeEnabled bool) {
	if w := s.shellWatcher.Load(); w != nil {
		w.SetOptions(quickSwitchEnabled, explorerTypeEnabled)
	}
}

// SetHotkeyRecording temporarily suppresses global double-Ctrl firing while
// the user is actively recording a shortcut in the Settings UI.
func (s *Services) SetHotkeyRecording(active bool) {
	if w := s.shellWatcher.Load(); w != nil {
		w.SetHotkeyRecording(active)
	}
}

// LastExplorerHWND returns the most recently focused File Explorer window HWND.
func (s *Services) LastExplorerHWND() uintptr {
	if w := s.shellWatcher.Load(); w != nil {
		return w.LastExplorerHWND()
	}
	return 0
}

// ActiveDialogInfo reports an active Windows Open/Save file dialog if present.
func (s *Services) ActiveDialogInfo() (winsys.FileDialogInfo, bool) {
	if w := s.shellWatcher.Load(); w != nil {
		return w.ActiveDialogInfo()
	}
	return winsys.FileDialogInfo{}, false
}

func (s *Services) beginDialog(ctx context.Context) (*mygo.Window, error) {
	win, err := s.liveWindow(ctx)
	if err != nil {
		return nil, err
	}
	if !s.dialogBusy.CompareAndSwap(false, true) {
		return nil, errors.New("desktop: another file dialog is already open")
	}
	return win, nil
}

type hotkeyKind uint8

const (
	hotkeyKindMain hotkeyKind = iota + 1
	hotkeyKindQuick
)

type osHotkeyEntry struct {
	raw  string
	kind hotkeyKind
}

func isOSHotkey(hk string) bool {
	return hk != "" && !winsys.IsDoubleCtrlHotkey(hk)
}

func (s *Services) syncDoubleCtrlTargetOnMain() {
	w := s.shellWatcher.Load()
	if w == nil {
		return
	}
	switch {
	case winsys.IsDoubleCtrlHotkey(s.hotkey):
		w.SetDoubleCtrlTarget(winsys.DoubleCtrlMain)
	case winsys.IsDoubleCtrlHotkey(s.quickHotkey) || winsys.IsDoubleCtrlHotkey(s.quickHotkey2):
		w.SetDoubleCtrlTarget(winsys.DoubleCtrlQuick)
	default:
		w.SetDoubleCtrlTarget(winsys.DoubleCtrlNone)
	}
}

func (s *Services) clearAllHotkeysOnMain() {
	for _, hk := range []string{s.hotkey, s.quickHotkey, s.quickHotkey2} {
		if isOSHotkey(hk) {
			mygo.GlobalShortcut.Unregister(hk)
		}
	}
	s.hotkey = ""
	s.quickHotkey = ""
	s.quickHotkey2 = ""
	s.syncDoubleCtrlTargetOnMain()
}

// applyHotkeysOnMain atomically reconciles main + dual quick-search shortcuts
// (both OS-registered combinations and low-level Double+Ctrl) with full rollback.
func (s *Services) applyHotkeysOnMain(mainHK, quick1HK, quick2HK string, win *mygo.Window) error {
	mainHK = strings.TrimSpace(mainHK)
	quick1HK = strings.TrimSpace(quick1HK)
	quick2HK = strings.TrimSpace(quick2HK)

	callbackFor := func(k hotkeyKind) func() {
		if k == hotkeyKindMain {
			return func() {
				if win != nil && !win.IsDestroyed() {
					showWindow(win)
				}
			}
		}
		return func() { s.toggleQuickSearchOnMain() }
	}

	buildMap := func(m, q1, q2 string) map[string]osHotkeyEntry {
		out := make(map[string]osHotkeyEntry, 3)
		if isOSHotkey(m) {
			out[strings.ToLower(m)] = osHotkeyEntry{raw: m, kind: hotkeyKindMain}
		}
		if isOSHotkey(q1) {
			out[strings.ToLower(q1)] = osHotkeyEntry{raw: q1, kind: hotkeyKindQuick}
		}
		if isOSHotkey(q2) {
			out[strings.ToLower(q2)] = osHotkeyEntry{raw: q2, kind: hotkeyKindQuick}
		}
		return out
	}

	oldMap := buildMap(s.hotkey, s.quickHotkey, s.quickHotkey2)
	newMap := buildMap(mainHK, quick1HK, quick2HK)

	// Pre-unregister any OS key that is changing ownership between main and quick search.
	var swapped []osHotkeyEntry
	for k, oldItem := range oldMap {
		if newItem, exists := newMap[k]; exists && newItem.kind != oldItem.kind {
			mygo.GlobalShortcut.Unregister(oldItem.raw)
			swapped = append(swapped, oldItem)
		}
	}

	var registered []string
	for k, newItem := range newMap {
		oldItem, existed := oldMap[k]
		if existed && oldItem.kind == newItem.kind {
			continue
		}
		if err := mygo.GlobalShortcut.Register(newItem.raw, callbackFor(newItem.kind)); err != nil {
			for _, reg := range registered {
				mygo.GlobalShortcut.Unregister(reg)
			}
			for _, sw := range swapped {
				_ = mygo.GlobalShortcut.Register(sw.raw, callbackFor(sw.kind))
			}
			if newItem.kind == hotkeyKindMain {
				return fmt.Errorf("快捷键「%s」注册失败，可能已被其他程序占用：%w", newItem.raw, err)
			}
			return fmt.Errorf("快速搜索快捷键「%s」注册失败，可能已被其他程序占用（如 Listary / PowerToys / uTools），请在设置中更换", newItem.raw)
		}
		registered = append(registered, newItem.raw)
	}

	// Unregister old OS keys that are no longer needed.
	for k, oldItem := range oldMap {
		if _, keep := newMap[k]; !keep {
			mygo.GlobalShortcut.Unregister(oldItem.raw)
		}
	}

	s.hotkey = mainHK
	s.quickHotkey = quick1HK
	s.quickHotkey2 = quick2HK
	s.syncDoubleCtrlTargetOnMain()
	return nil
}

// SetHotkey registers the new shortcut before giving up the old registration.
// An empty string disables the shortcut.
func (s *Services) SetHotkey(ctx context.Context, hotkey string) error {
	if _, err := s.liveWindow(ctx); err != nil {
		return err
	}
	hotkey = strings.TrimSpace(hotkey)
	err := errNotRunning
	mygo.RunOnMain(func() {
		var win *mygo.Window
		win, err = s.liveWindow(ctx)
		if err == nil {
			err = s.applyHotkeysOnMain(hotkey, s.quickHotkey, s.quickHotkey2, win)
		}
	})
	return err
}

// SetQuickSearchHotkey registers the primary global shortcut that toggles the quick
// search bar, keeping the secondary slot untouched.
func (s *Services) SetQuickSearchHotkey(ctx context.Context, hotkey string) error {
	if _, err := s.liveWindow(ctx); err != nil {
		return err
	}
	hotkey = strings.TrimSpace(hotkey)
	err := errNotRunning
	var hasActiveQuick bool
	mygo.RunOnMain(func() {
		win, liveErr := s.liveWindow(ctx)
		if liveErr != nil {
			err = liveErr
			return
		}
		err = s.applyHotkeysOnMain(s.hotkey, hotkey, s.quickHotkey2, win)
		hasActiveQuick = s.quickHotkey != "" || s.quickHotkey2 != ""
	})
	if err != nil {
		if !hasActiveQuick && hotkey != "" {
			s.quickHotkeyErr.Store(err.Error())
		}
	} else {
		s.quickHotkeyErr.Store("")
	}
	return err
}

// SetQuickSearchHotkeys registers both quick-search hotkey slots at startup.
// Each slot is attempted independently so a conflict on one slot does not block
// the other slot (such as Double+Ctrl) from activating.
func (s *Services) SetQuickSearchHotkeys(ctx context.Context, hotkey1, hotkey2 string) error {
	if _, err := s.liveWindow(ctx); err != nil {
		return err
	}
	hotkey1 = strings.TrimSpace(hotkey1)
	hotkey2 = strings.TrimSpace(hotkey2)
	err := errNotRunning
	mygo.RunOnMain(func() {
		win, liveErr := s.liveWindow(ctx)
		if liveErr != nil {
			err = liveErr
			return
		}
		var errs []error
		if e := s.applyHotkeysOnMain(s.hotkey, hotkey1, s.quickHotkey2, win); e != nil {
			errs = append(errs, e)
		}
		if e := s.applyHotkeysOnMain(s.hotkey, s.quickHotkey, hotkey2, win); e != nil {
			errs = append(errs, e)
		}
		err = errors.Join(errs...)
	})
	if err != nil {
		s.quickHotkeyErr.Store(err.Error())
	} else {
		s.quickHotkeyErr.Store("")
	}
	return err
}

// SetHotkeys atomically updates main and both quick-search hotkeys on the UI
// thread, allowing swapping shortcuts across slots without self-conflict.
func (s *Services) SetHotkeys(ctx context.Context, mainHotkey, quickHotkey, quickHotkey2 string) error {
	if _, err := s.liveWindow(ctx); err != nil {
		return err
	}
	mainHotkey = strings.TrimSpace(mainHotkey)
	quickHotkey = strings.TrimSpace(quickHotkey)
	quickHotkey2 = strings.TrimSpace(quickHotkey2)
	err := errNotRunning
	var hasActiveQuick bool
	mygo.RunOnMain(func() {
		win, liveErr := s.liveWindow(ctx)
		if liveErr != nil {
			err = liveErr
			return
		}
		err = s.applyHotkeysOnMain(mainHotkey, quickHotkey, quickHotkey2, win)
		hasActiveQuick = s.quickHotkey != "" || s.quickHotkey2 != ""
	})
	if err == nil {
		s.quickHotkeyErr.Store("")
	} else if !hasActiveQuick && (quickHotkey != "" || quickHotkey2 != "") {
		s.quickHotkeyErr.Store(err.Error())
	}
	return err
}

func (s *Services) QuickSearchHotkeyError() string {
	if v, ok := s.quickHotkeyErr.Load().(string); ok {
		return v
	}
	return ""
}
