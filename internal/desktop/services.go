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
	dialogDockedHWND     atomic.Uintptr
	quickHotkeyErr       atomic.Value // string
	quickResizeSeq       uint64       // only accessed on MyGo's UI thread
	hotkey               string       // only accessed on MyGo's UI thread
	quickHotkey          string       // only accessed on MyGo's UI thread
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
			err = s.replaceHotkey(hotkey, func() { showWindow(win) })
		}
	})
	return err
}

func (s *Services) replaceHotkey(hotkey string, show func()) error {
	if hotkey == s.hotkey {
		return nil
	}
	if hotkey != "" {
		if err := mygo.GlobalShortcut.Register(hotkey, show); err != nil {
			return fmt.Errorf("快捷键「%s」注册失败，可能已被其他程序占用：%w", hotkey, err)
		}
	}
	if s.hotkey != "" {
		mygo.GlobalShortcut.Unregister(s.hotkey)
	}
	s.hotkey = hotkey
	return nil
}

// SetQuickSearchHotkey registers the global shortcut that toggles the quick
// search bar. An empty string disables the shortcut. Only updates the startup
// error banner when no quick search hotkey remains registered.
func (s *Services) SetQuickSearchHotkey(ctx context.Context, hotkey string) error {
	if _, err := s.liveWindow(ctx); err != nil {
		return err
	}
	hotkey = strings.TrimSpace(hotkey)
	err := errNotRunning
	var activeAfter string
	mygo.RunOnMain(func() {
		if _, liveErr := s.liveWindow(ctx); liveErr != nil {
			err = liveErr
			return
		}
		err = s.replaceQuickHotkey(hotkey, func() { s.toggleQuickSearchOnMain() })
		activeAfter = s.quickHotkey
	})
	if err != nil {
		// 仅当目标热键非空且当前没有任何快速搜索热键实际生效（如启动时默认热键被占）才展示冲突提示，
		// 避免用户试探一个被占用的新热键失败后污染仍正常工作的旧热键状态。
		if activeAfter == "" && hotkey != "" {
			s.quickHotkeyErr.Store(err.Error())
		}
	} else {
		s.quickHotkeyErr.Store("")
	}
	return err
}

// SetHotkeys atomically updates both main and quick-search hotkeys on the UI
// thread, allowing swapping shortcuts between the two without self-conflict.
func (s *Services) SetHotkeys(ctx context.Context, mainHotkey, quickHotkey string) error {
	if _, err := s.liveWindow(ctx); err != nil {
		return err
	}
	mainHotkey = strings.TrimSpace(mainHotkey)
	quickHotkey = strings.TrimSpace(quickHotkey)
	err := errNotRunning
	var activeQuickAfter string
	mygo.RunOnMain(func() {
		win, liveErr := s.liveWindow(ctx)
		if liveErr != nil {
			err = liveErr
			return
		}
		oldMain := s.hotkey
		oldQuick := s.quickHotkey
		showMain := func() { showWindow(win) }
		toggleQuick := func() { s.toggleQuickSearchOnMain() }

		// 若一方的新热键恰好等于另一方即将释放的旧热键，先注销待释放者避免自冲突。
		preReleasedMain := false
		preReleasedQuick := false
		if mainHotkey != "" && oldQuick != "" && strings.EqualFold(mainHotkey, oldQuick) && !strings.EqualFold(quickHotkey, oldQuick) {
			mygo.GlobalShortcut.Unregister(oldQuick)
			s.quickHotkey = ""
			preReleasedQuick = true
		}
		if quickHotkey != "" && oldMain != "" && strings.EqualFold(quickHotkey, oldMain) && !strings.EqualFold(mainHotkey, oldMain) {
			mygo.GlobalShortcut.Unregister(oldMain)
			s.hotkey = ""
			preReleasedMain = true
		}

		if e := s.replaceHotkey(mainHotkey, showMain); e != nil {
			if preReleasedQuick {
				_ = s.replaceQuickHotkey(oldQuick, toggleQuick)
			}
			if preReleasedMain {
				_ = s.replaceHotkey(oldMain, showMain)
			}
			err = e
			activeQuickAfter = s.quickHotkey
			return
		}
		if e := s.replaceQuickHotkey(quickHotkey, toggleQuick); e != nil {
			_ = s.replaceHotkey(oldMain, showMain)
			if preReleasedQuick {
				_ = s.replaceQuickHotkey(oldQuick, toggleQuick)
			}
			err = e
			activeQuickAfter = s.quickHotkey
			return
		}
		err = nil
		activeQuickAfter = s.quickHotkey
	})
	if err == nil {
		s.quickHotkeyErr.Store("")
	} else if activeQuickAfter == "" && quickHotkey != "" {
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

func (s *Services) replaceQuickHotkey(hotkey string, toggle func()) error {
	if hotkey == s.quickHotkey {
		return nil
	}
	if hotkey != "" {
		if err := mygo.GlobalShortcut.Register(hotkey, toggle); err != nil {
			return fmt.Errorf("快速搜索快捷键「%s」注册失败，可能已被其他程序占用（如 Listary / PowerToys / uTools），请在设置中更换", hotkey)
		}
	}
	if s.quickHotkey != "" {
		mygo.GlobalShortcut.Unregister(s.quickHotkey)
	}
	s.quickHotkey = hotkey
	return nil
}
