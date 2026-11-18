package desktop

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"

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
	window       atomic.Pointer[mygo.Window]
	trayBehavior atomic.Uint32
	dialogBusy   atomic.Bool
	captureBusy  atomic.Bool
	hotkey       string // only accessed on MyGo's UI thread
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
	parent, err := s.beginDialog(ctx)
	if err != nil {
		return "", err
	}
	defer s.dialogBusy.Store(false)
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: parent, Title: "打开文件"})
	if err == nil {
		err = ctx.Err()
	}
	if err != nil || len(paths) == 0 {
		return "", err
	}
	return paths[0], nil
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
	if hotkey == s.hotkey || (hotkey != "" && s.hotkey != "" && mygo.GlobalShortcut.IsRegistered(hotkey)) {
		return nil
	}
	if hotkey != "" {
		if err := mygo.GlobalShortcut.Register(hotkey, show); err != nil {
			return fmt.Errorf("desktop: register global hotkey %q: %w", hotkey, err)
		}
	}
	if s.hotkey != "" {
		mygo.GlobalShortcut.Unregister(s.hotkey)
	}
	s.hotkey = hotkey
	return nil
}
