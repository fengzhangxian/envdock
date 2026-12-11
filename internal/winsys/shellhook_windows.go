package winsys

import (
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ShellEventKind identifies an asynchronous shell trigger from ShellWatcher.
type ShellEventKind int

const (
	ShellEventExplorerType ShellEventKind = iota + 1
	ShellEventQuickSwitch
	ShellEventDialogActive
	ShellEventDialogMoved
	ShellEventDialogInactive
)

// ShellEvent carries a lightweight trigger dispatched off the Win32 hook thread.
type ShellEvent struct {
	Kind        ShellEventKind
	TargetHWND  uintptr
	Char        rune
	Instant     bool   // true when Shift+Ctrl+G requests immediate jump without menu
	AutoSyncDir string // non-empty when returning to a file dialog from a file manager
}

var (
	procSetWinEventHook    = user32DLL.NewProc("SetWinEventHook")
	procUnhookWinEvent     = user32DLL.NewProc("UnhookWinEvent")
	procSetWindowsHookExW  = user32DLL.NewProc("SetWindowsHookExW")
	procUnhookWindowsHook  = user32DLL.NewProc("UnhookWindowsHookEx")
	procCallNextHookEx     = user32DLL.NewProc("CallNextHookEx")
	procGetMessageW        = user32DLL.NewProc("GetMessageW")
)

const (
	eventSystemForeground     = 0x0003
	eventObjectDestroy        = 0x8001
	eventObjectFocus          = 0x8005
	eventObjectLocationChange = 0x800B
	wineventOutOfContext      = 0x0000
	whKeyboardLL              = 13
	wmSysKeyDown              = 0x0104
	wmQuit                    = 0x0012
	llkhfInjected             = 0x00000010
	vkMenu                    = 0x12 // Alt
	vkLWin                    = 0x5B
	vkRWin                    = 0x5C
	vkF2                      = 0x71
	guiInMoveSize             = 0x00000002
	guiInMenuMode             = 0x00000004
	guiPopupMenuMode          = 0x00000010
)

const (
	fgKindNone int32 = iota
	fgKindExplorer
	fgKindThirdPartyFM
	fgKindDialogPending
	fgKindFileDialog
)

type virtualExplorerState struct {
	hwnd  uintptr
	title string
}

type kbdLLHookStruct struct {
	vkCode      uint32
	scanCode    uint32
	flags       uint32
	time        uint32
	dwExtraInfo uintptr
}

// ShellWatcher observes foreground transitions (File Explorer & Open/Save file
// dialogs) via SetWinEventHook and listens via a strictly scoped WH_KEYBOARD_LL
// hook for:
//   - Ctrl+G (and Ctrl+Shift+G) inside Windows Open/Save file dialogs
//   - Direct typing of letters/digits when focused on a File Explorer file list
//
// Desktop windows (Progman/WorkerW) and mouse double-clicks are intentionally
// never hooked.
type ShellWatcher struct {
	ownPID              uint32
	quickSwitchEnabled  atomic.Bool
	explorerTypeEnabled atomic.Bool

	fgKind                  atomic.Int32
	fgHWND                  atomic.Uintptr
	fgThreadID              atomic.Uint32
	lastExplorerHWND        atomic.Uintptr
	lastDialogHWND          atomic.Uintptr
	dockedDialogHWND        atomic.Uintptr
	syncCandidateFMHWND     atomic.Uintptr
	syncCandidateAtMs       atomic.Int64
	lastDialogMoveMs        atomic.Int64
	dialogMoveSettleRunning atomic.Bool
	thirdPartyFocusEditable atomic.Bool
	focusProbeRunning       atomic.Bool
	virtualProbeRunning     atomic.Bool
	virtualExplorer         atomic.Pointer[virtualExplorerState]

	emitMu   sync.RWMutex
	stopped  atomic.Bool
	events   chan ShellEvent
	stopOnce sync.Once
	threadID atomic.Uint32
	done     chan struct{}
}

func (w *ShellWatcher) emitEvent(ev ShellEvent) {
	if w == nil || w.stopped.Load() {
		return
	}
	w.emitMu.RLock()
	defer w.emitMu.RUnlock()
	if w.stopped.Load() {
		return
	}
	select {
	case w.events <- ev:
	default:
	}
}

var (
	activeWatcherMu sync.RWMutex
	activeWatcher   *ShellWatcher

	winEventHookCB = syscall.NewCallback(func(hWinEventHook uintptr, event uint32, hwnd uintptr, idObject, idChild int32, idEventThread, dwmsEventTime uint32) uintptr {
		activeWatcherMu.RLock()
		w := activeWatcher
		activeWatcherMu.RUnlock()
		if w == nil {
			return 0
		}
		switch event {
		case eventSystemForeground:
			w.onForegroundChanged(hwnd)
		case eventObjectLocationChange:
			if idObject == 0 && idChild == 0 && hwnd != 0 && hwnd == w.dockedDialogHWND.Load() {
				now := time.Now().UnixMilli()
				prev := w.lastDialogMoveMs.Load()
				if now-prev >= 28 && w.lastDialogMoveMs.CompareAndSwap(prev, now) {
					w.emitEvent(ShellEvent{Kind: ShellEventDialogMoved, TargetHWND: hwnd})
				}
				// Schedule a single coalesced trailing-edge settle update so the
				// final resting position/size after open animation or drag always centers accurately.
				if w.dialogMoveSettleRunning.CompareAndSwap(false, true) {
					go func(target uintptr) {
						defer w.dialogMoveSettleRunning.Store(false)
						time.Sleep(65 * time.Millisecond)
						if !w.stopped.Load() && w.dockedDialogHWND.Load() == target {
							w.emitEvent(ShellEvent{Kind: ShellEventDialogMoved, TargetHWND: target})
						}
					}(hwnd)
				}
			}
		case eventObjectDestroy:
			if idObject == 0 && idChild == 0 && hwnd != 0 && hwnd == w.dockedDialogHWND.Load() {
				w.dockedDialogHWND.Store(0)
				w.lastDialogHWND.CompareAndSwap(hwnd, 0)
				w.syncCandidateFMHWND.Store(0)
				w.emitEvent(ShellEvent{Kind: ShellEventDialogInactive, TargetHWND: hwnd})
			}
		case eventObjectFocus:
			if w.fgKind.Load() == fgKindThirdPartyFM && w.explorerTypeEnabled.Load() && hwnd != 0 {
				fg := w.fgHWND.Load()
				if fg != 0 && (hwnd == fg || rootHWND(hwnd) == fg) {
					w.scheduleThirdPartyFocusProbe(fg)
				}
			}
		}
		return 0
	})

	kbdLLHookCB = syscall.NewCallback(func(nCode int32, wParam, lParam uintptr) uintptr {
		if nCode == 0 && (wParam == wmKeyDown || wParam == wmSysKeyDown) && lParam != 0 {
			activeWatcherMu.RLock()
			w := activeWatcher
			activeWatcherMu.RUnlock()
			if w != nil && w.handleLowLevelKey(lParam) {
				return 1
			}
		}
		r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
		return r
	})
)

// StartShellWatcher starts the singleton event-driven Windows shell watcher.
func StartShellWatcher(quickSwitchEnabled, explorerTypeEnabled bool, handler func(ShellEvent)) *ShellWatcher {
	w := &ShellWatcher{
		ownPID: uint32(os.Getpid()),
		events: make(chan ShellEvent, 16),
		done:   make(chan struct{}),
	}
	w.quickSwitchEnabled.Store(quickSwitchEnabled)
	w.explorerTypeEnabled.Store(explorerTypeEnabled)

	activeWatcherMu.Lock()
	activeWatcher = w
	activeWatcherMu.Unlock()

	go func() {
		for ev := range w.events {
			if handler != nil {
				handler(ev)
			}
		}
	}()

	ready := make(chan struct{})
	go func() {
		defer close(w.done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		w.threadID.Store(windows.GetCurrentThreadId())

		// Ensure the thread message queue exists before signaling ready so an
		// immediate Stop() -> PostThreadMessageW(WM_QUIT) can never fail or deadlock.
		var initMsg winMsg
		_, _, _ = procPeekMessageW.Call(uintptr(unsafe.Pointer(&initMsg)), 0, 0, 0, 0)

		// Seed current foreground window before installing hooks.
		if curFg, _, _ := procGetForegroundWindow.Call(); curFg != 0 {
			w.onForegroundChanged(curFg)
		}

		hWinEventFg, _, _ := procSetWinEventHook.Call(
			eventSystemForeground,
			eventSystemForeground,
			0,
			winEventHookCB,
			0,
			0,
			wineventOutOfContext,
		)
		hWinEventDestroy, _, _ := procSetWinEventHook.Call(
			eventObjectDestroy,
			eventObjectDestroy,
			0,
			winEventHookCB,
			0,
			0,
			wineventOutOfContext,
		)
		hWinEventFocus, _, _ := procSetWinEventHook.Call(
			eventObjectFocus,
			eventObjectFocus,
			0,
			winEventHookCB,
			0,
			0,
			wineventOutOfContext,
		)
		hWinEventLoc, _, _ := procSetWinEventHook.Call(
			eventObjectLocationChange,
			eventObjectLocationChange,
			0,
			winEventHookCB,
			0,
			0,
			wineventOutOfContext,
		)
		hMod, _, _ := procGetModuleHandleW.Call(0)
		hKbd, _, _ := procSetWindowsHookExW.Call(whKeyboardLL, kbdLLHookCB, hMod, 0)

		close(ready)

		var m winMsg
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(r) <= 0 {
				break
			}
			_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}

		if hKbd != 0 {
			_, _, _ = procUnhookWindowsHook.Call(hKbd)
		}
		for _, h := range []uintptr{hWinEventLoc, hWinEventFocus, hWinEventDestroy, hWinEventFg} {
			if h != 0 {
				_, _, _ = procUnhookWinEvent.Call(h)
			}
		}
	}()
	<-ready
	return w
}

// SetOptions updates feature toggles live without recreating Win32 hooks.
func (w *ShellWatcher) SetOptions(quickSwitchEnabled, explorerTypeEnabled bool) {
	if w == nil {
		return
	}
	w.quickSwitchEnabled.Store(quickSwitchEnabled)
	w.explorerTypeEnabled.Store(explorerTypeEnabled)
}

// LastExplorerHWND returns the most recently focused File Explorer window HWND.
func (w *ShellWatcher) LastExplorerHWND() uintptr {
	if w == nil {
		return 0
	}
	return w.lastExplorerHWND.Load()
}

// MarkExplorerVirtual records that explorerHWND is currently showing a virtual
// folder (Home / This PC) with its current window title so typing passes through
// natively until the user navigates to a real filesystem folder (title changes).
func (w *ShellWatcher) MarkExplorerVirtual(hwnd uintptr) {
	if w == nil || hwnd == 0 {
		return
	}
	w.virtualExplorer.Store(&virtualExplorerState{
		hwnd:  hwnd,
		title: windowText(hwnd),
	})
}

// ActiveDialogInfo returns metadata for the currently active (or just-active
// prior to EnvDock taking focus) Windows Open/Save file dialog, if still open.
func (w *ShellWatcher) ActiveDialogInfo() (FileDialogInfo, bool) {
	if w == nil {
		return FileDialogInfo{}, false
	}
	// Check live foreground first in case the hook missed an update.
	if curFg, _, _ := procGetForegroundWindow.Call(); curFg != 0 {
		var pid uint32
		_, _, _ = procGetWindowThreadPID.Call(curFg, uintptr(unsafe.Pointer(&pid)))
		if pid != w.ownPID {
			if info, ok := InspectFileDialog(curFg); ok {
				w.lastDialogHWND.Store(curFg)
				return info, true
			}
			// Another non-EnvDock window became foreground, so no dialog is active.
			return FileDialogInfo{}, false
		}
	}
	// Foreground is currently EnvDock itself: reuse the dialog that was just active.
	if prev := w.lastDialogHWND.Load(); prev != 0 {
		if info, ok := InspectFileDialog(prev); ok {
			return info, true
		}
		w.lastDialogHWND.Store(0)
	}
	return FileDialogInfo{}, false
}

// Stop unhooks Windows listeners and shuts down the watcher thread cleanly.
func (w *ShellWatcher) Stop() {
	if w == nil {
		return
	}
	w.stopOnce.Do(func() {
		w.stopped.Store(true)
		activeWatcherMu.Lock()
		if activeWatcher == w {
			activeWatcher = nil
		}
		activeWatcherMu.Unlock()

		if tid := w.threadID.Load(); tid != 0 {
			_, _, _ = procPostThreadMessageW.Call(uintptr(tid), wmQuit, 0, 0)
		}
		<-w.done
		w.emitMu.Lock()
		close(w.events)
		w.emitMu.Unlock()
	})
}

func rootHWND(hwnd uintptr) uintptr {
	if hwnd == 0 {
		return 0
	}
	r, _, _ := procGetAncestor.Call(hwnd, gaRoot)
	if r != 0 {
		return r
	}
	return hwnd
}

func (w *ShellWatcher) scheduleThirdPartyFocusProbe(target uintptr) {
	if !w.focusProbeRunning.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer w.focusProbeRunning.Store(false)
		if w.stopped.Load() {
			return
		}
		editable := IsThirdPartyFMFocusEditable(target)
		if w.fgHWND.Load() == target {
			w.thirdPartyFocusEditable.Store(editable)
		}
	}()
}

func (w *ShellWatcher) onForegroundChanged(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	var pid uint32
	tid, _, _ := procGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == w.ownPID {
		// Keep lastExplorerHWND / lastDialogHWND / dockedDialogHWND intact while EnvDock UI is open.
		w.fgKind.Store(fgKindNone)
		w.fgHWND.Store(hwnd)
		w.fgThreadID.Store(uint32(tid))
		return
	}

	cls := windowClassName(hwnd)
	isNativeExplorer := cls == "CabinetWClass" || cls == "ExploreWClass"
	_, isThirdPartyFM := IsThirdPartyFileManagerHWND(hwnd)

	switch {
	case isNativeExplorer || isThirdPartyFM:
		if isNativeExplorer {
			w.fgKind.Store(fgKindExplorer)
		} else {
			w.fgKind.Store(fgKindThirdPartyFM)
			w.thirdPartyFocusEditable.Store(false)
			w.scheduleThirdPartyFocusProbe(hwnd)
		}
		w.fgHWND.Store(hwnd)
		w.fgThreadID.Store(uint32(tid))
		w.lastExplorerHWND.Store(hwnd)
		w.lastDialogHWND.Store(0)
		w.virtualExplorer.Store(nil)
		// If a file dialog is currently open on screen, record this file manager
		// so returning to the dialog (even via Taskbar, Alt+Tab, or clicking the
		// dialog's owner window) automatically syncs it to the visited folder.
		if dlg := w.dockedDialogHWND.Load(); dlg != 0 {
			if alive, _, _ := procIsWindow.Call(dlg); alive != 0 {
				w.syncCandidateFMHWND.Store(hwnd)
				w.syncCandidateAtMs.Store(time.Now().UnixMilli())
			} else {
				w.dockedDialogHWND.Store(0)
				w.syncCandidateFMHWND.Store(0)
			}
			// Hide the docked bar while the user browses inside Explorer/Arke;
			// it reappears and auto-syncs the moment they click back to the dialog.
			w.emitEvent(ShellEvent{Kind: ShellEventDialogInactive, TargetHWND: dlg})
		}
		if w.virtualProbeRunning.CompareAndSwap(false, true) {
			go func(target uintptr) {
				defer w.virtualProbeRunning.Store(false)
				if w.stopped.Load() {
					return
				}
				if ExplorerFolderForHWND(target) == "" {
					if cur, _, _ := procGetForegroundWindow.Call(); cur == target {
						w.MarkExplorerVirtual(target)
					}
				}
			}(hwnd)
		}
	case cls == "#32770":
		// Offload EnumChildWindows dialog inspection off the hook thread so
		// WH_KEYBOARD_LL can never hit LowLevelHooksTimeout under mutex contention.
		// Re-check over ~700ms because Win11 Common Item Dialog child controls
		// (FloatNotifySink -> ComboBox -> Edit) can mount asynchronously under load.
		w.fgKind.Store(fgKindDialogPending)
		w.fgHWND.Store(hwnd)
		w.fgThreadID.Store(uint32(tid))
		w.lastDialogHWND.Store(0)
		go func(target uintptr, targetTID uint32) {
			delays := []time.Duration{0, 80 * time.Millisecond, 180 * time.Millisecond, 360 * time.Millisecond}
			for _, d := range delays {
				if w.stopped.Load() {
					return
				}
				if d > 0 {
					time.Sleep(d)
				}
				if cur, _, _ := procGetForegroundWindow.Call(); cur != target {
					return
				}
				if _, ok := InspectFileDialog(target); ok {
					// Re-verify foreground AFTER inspection so a rapid focus change
					// cannot be clobbered by a stale async result.
					if curAfter, _, _ := procGetForegroundWindow.Call(); curAfter != target {
						return
					}
					w.fgKind.Store(fgKindFileDialog)
					w.fgHWND.Store(target)
					w.fgThreadID.Store(targetTID)
					w.lastDialogHWND.Store(target)
					prevDocked := w.dockedDialogHWND.Swap(target)
					var syncDir string
					if w.quickSwitchEnabled.Load() && prevDocked == target {
						if fmHwnd := w.syncCandidateFMHWND.Swap(0); fmHwnd != 0 {
							if time.Now().UnixMilli()-w.syncCandidateAtMs.Load() <= 90_000 {
								syncDir = ExplorerFolderForHWND(fmHwnd)
							}
						}
					} else {
						w.syncCandidateFMHWND.Store(0)
					}
					if w.quickSwitchEnabled.Load() {
						w.emitEvent(ShellEvent{
							Kind:        ShellEventDialogActive,
							TargetHWND:  target,
							AutoSyncDir: syncDir,
						})
					}
					return
				}
			}
			// Not a file dialog: clear pending state so Ctrl+G passes through
			// untouched to non-file #32770 dialogs (e.g. Notepad Go To Line).
			if w.fgHWND.Load() == target {
				w.fgKind.CompareAndSwap(fgKindDialogPending, fgKindNone)
			}
			if prev := w.dockedDialogHWND.Load(); prev != 0 && prev != target {
				w.syncCandidateFMHWND.Store(0)
				w.emitEvent(ShellEvent{Kind: ShellEventDialogInactive, TargetHWND: prev})
			}
		}(hwnd, uint32(tid))
	default:
		w.fgKind.Store(fgKindNone)
		w.fgHWND.Store(hwnd)
		w.fgThreadID.Store(uint32(tid))
		w.lastDialogHWND.Store(0)
		// Do NOT wipe syncCandidateFMHWND on transient windows (Taskbar, Alt+Tab,
		// or the modal dialog's owner window forwarding focus back to #32770).
		// Only clear it if the tracked file dialog itself has closed.
		if prev := w.dockedDialogHWND.Load(); prev != 0 {
			if alive, _, _ := procIsWindow.Call(prev); alive == 0 {
				w.dockedDialogHWND.Store(0)
				w.syncCandidateFMHWND.Store(0)
			}
			w.emitEvent(ShellEvent{Kind: ShellEventDialogInactive, TargetHWND: prev})
		}
	}
}

func (w *ShellWatcher) handleLowLevelKey(lParam uintptr) bool {
	qsOn := w.quickSwitchEnabled.Load()
	expOn := w.explorerTypeEnabled.Load()
	if !qsOn && !expOn {
		return false
	}

	kind := w.fgKind.Load()
	var kb kbdLLHookStruct
	_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&kb)), lParam, unsafe.Sizeof(kb))
	if kb.flags&llkhfInjected != 0 {
		return false
	}
	// Ultra-fast exit for normal system-wide typing: zero extra Win32 calls when
	// neither Explorer nor a file dialog is foreground.
	if kind == fgKindNone {
		return false
	}

	curFg, _, _ := procGetForegroundWindow.Call()
	if curFg == 0 {
		return false
	}

	ctrlDown := isKeyPhysicallyDown(vkControl)
	altDown := isKeyPhysicallyDown(vkMenu)
	winDown := isKeyPhysicallyDown(vkLWin) || isKeyPhysicallyDown(vkRWin)

	// 1. Quick Switch inside Windows Open/Save file dialog: Ctrl+G (or Ctrl+Shift+G).
	// Only intercept confirmed file dialogs or freshly focused #32770 dialogs whose
	// async inspection is still in flight; non-file #32770 dialogs stay untouched.
	if qsOn && kb.vkCode == 'G' && ctrlDown && !altDown && !winDown {
		if (kind == fgKindFileDialog || kind == fgKindDialogPending) && curFg == w.fgHWND.Load() {
			instant := isKeyPhysicallyDown(vkShift)
			w.emitEvent(ShellEvent{Kind: ShellEventQuickSwitch, TargetHWND: curFg, Instant: instant})
			return true
		}
		return false
	}

	if (kind != fgKindExplorer && kind != fgKindThirdPartyFM) || !expOn || curFg != w.fgHWND.Load() {
		return false
	}
	// Proactively mark third-party file manager focus as editable when the user
	// triggers Search (Ctrl+F), Address Bar (Ctrl+L), or Rename (F2) so rapid
	// follow-up typing is never hijacked before EVENT_OBJECT_FOCUS fires.
	if kind == fgKindThirdPartyFM {
		if (ctrlDown && !altDown && !winDown && (kb.vkCode == 'F' || kb.vkCode == 'L')) || (!ctrlDown && !altDown && !winDown && kb.vkCode == vkF2) {
			w.thirdPartyFocusEditable.Store(true)
			return false
		}
		if w.thirdPartyFocusEditable.Load() {
			return false
		}
	}
	if v := w.virtualExplorer.Load(); v != nil && v.hwnd == curFg {
		if windowText(curFg) == v.title {
			return false
		}
		w.virtualExplorer.Store(nil)
	}

	// 2. Find-as-you-type inside File Explorer or supported third-party file managers: printable A-Z / 0-9 only.
	if ctrlDown || altDown || winDown || isKeyPhysicallyDown(vkShift) {
		return false
	}
	ch, ok := printableSearchRune(kb.vkCode)
	if !ok {
		return false
	}
	tid := w.fgThreadID.Load()
	if tid == 0 {
		return false
	}
	var gti guiThreadInfo
	gti.cbSize = uint32(unsafe.Sizeof(gti))
	if okInfo, _, _ := procGetGUIThreadInfo.Call(uintptr(tid), uintptr(unsafe.Pointer(&gti))); okInfo == 0 {
		return false
	}
	// Never intercept while a menu is open or window is moving/resizing.
	if gti.flags&(guiInMenuMode|guiPopupMenuMode|guiInMoveSize) != 0 {
		return false
	}
	if kind == fgKindExplorer {
		// Never intercept while focus is in an Edit / rename box / address bar / search box / folder tree.
		focusCls := windowClassName(gti.hwndFocus)
		if focusCls != "DirectUIHWND" && focusCls != "SysListView32" {
			return false
		}
		// Crucial on Win10/11 Explorer: the Search Box also hosts a DirectUIHWND
		// inside SearchEditBoxWrapperClass. Only intercept the actual file list
		// whose parent is SHELLDLL_DefView!
		focusParent, _, _ := procGetParent.Call(gti.hwndFocus)
		if windowClassName(focusParent) != "SHELLDLL_DefView" {
			return false
		}
	} else {
		// Third-party file manager (e.g. Arke): reject Win32 Edit/ComboBox controls as well.
		focusCls := windowClassName(gti.hwndFocus)
		if focusCls == "Edit" || focusCls == "ComboBox" || focusCls == "RichEditD2DPT" {
			return false
		}
	}
	w.emitEvent(ShellEvent{Kind: ShellEventExplorerType, TargetHWND: curFg, Char: ch})
	return true
}

func printableSearchRune(vk uint32) (rune, bool) {
	if vk >= 'A' && vk <= 'Z' {
		return rune(vk + ('a' - 'A')), true
	}
	if vk >= '0' && vk <= '9' {
		// Ignore Shift+digit symbols like !@#$%
		if isKeyPhysicallyDown(vkShift) {
			return 0, false
		}
		return rune(vk), true
	}
	return 0, false
}

// GetWindowBounds returns the screen bounding box of hwnd.
func GetWindowBounds(hwnd uintptr) (WindowRect, bool) {
	return getWindowRectWin(hwnd)
}
