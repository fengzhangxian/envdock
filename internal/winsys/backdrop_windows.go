//go:build windows

package winsys

import (
	"sync"
	"syscall"

	"golang.org/x/sys/windows"
)

const (
	wmNCActivateBackdrop       = 0x0086
	wmNCDestroyBackdrop        = 0x0082
	wmShowWindowBackdrop       = 0x0018
	wmDwmCompositionChanged    = 0x031E
	backdropKeepActiveSubclass = 0x4544424B // "EDBK"
)

var (
	comctl32BackdropDLL    = windows.NewLazySystemDLL("comctl32.dll")
	procSetWindowSubclass  = comctl32BackdropDLL.NewProc("SetWindowSubclass")
	procRemoveWinSubclass  = comctl32BackdropDLL.NewProc("RemoveWindowSubclass")
	procDefSubclassProc    = comctl32BackdropDLL.NewProc("DefSubclassProc")
	user32BackdropDLL      = windows.NewLazySystemDLL("user32.dll")
	procBackdropIsIconic   = user32BackdropDLL.NewProc("IsIconic")
	procBackdropIsVisible  = user32BackdropDLL.NewProc("IsWindowVisible")
	procBackdropPostMsgW   = user32BackdropDLL.NewProc("PostMessageW")
	procBackdropSendMsgW   = user32BackdropDLL.NewProc("SendMessageW")
	backdropSubclassOnce   sync.Once
	backdropSubclassCBAddr uintptr
)

func backdropSubclassCallback(hwnd, msg, wParam, lParam, subclassID, _ uintptr) uintptr {
	switch msg {
	case wmNCActivateBackdrop:
		// Windows 11 DWM deactivates Acrylic/Mica system backdrops into a solid
		// opaque fallback fill whenever DefWindowProc handles WM_NCACTIVATE with
		// wParam == 0. Rewriting wParam to 1 preserves live frosted translucency
		// while still returning TRUE so normal deactivation and WM_ACTIVATE blur
		// events proceed unaffected.
		if wParam == 0 && !isWindowIconic(hwnd) {
			ret, _, _ := procDefSubclassProc.Call(hwnd, msg, 1, lParam)
			return ret
		}
	case wmShowWindowBackdrop:
		ret, _, _ := procDefSubclassProc.Call(hwnd, msg, wParam, lParam)
		if wParam != 0 && !isWindowIconic(hwnd) {
			// Ensure windows shown without focus (e.g. ShowInactive) immediately
			// render active Acrylic instead of the inactive solid fallback.
			_, _, _ = procBackdropPostMsgW.Call(hwnd, wmNCActivateBackdrop, 1, 0)
		}
		return ret
	case wmDwmCompositionChanged:
		ret, _, _ := procDefSubclassProc.Call(hwnd, msg, wParam, lParam)
		if isWindowVisible(hwnd) && !isWindowIconic(hwnd) {
			_, _, _ = procBackdropPostMsgW.Call(hwnd, wmNCActivateBackdrop, 1, 0)
		}
		return ret
	case wmNCDestroyBackdrop:
		_, _, _ = procRemoveWinSubclass.Call(hwnd, backdropSubclassCBAddr, subclassID)
	}
	ret, _, _ := procDefSubclassProc.Call(hwnd, msg, wParam, lParam)
	return ret
}

func isWindowIconic(hwnd uintptr) bool {
	r, _, _ := procBackdropIsIconic.Call(hwnd)
	return r != 0
}

func isWindowVisible(hwnd uintptr) bool {
	r, _, _ := procBackdropIsVisible.Call(hwnd)
	return r != 0
}

// KeepBackdropActive subclasses hwnd on Windows so its DWM Acrylic/Mica
// frosted glass backdrop stays live even when the window loses focus.
// Must be called on the UI thread that owns hwnd.
func KeepBackdropActive(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	backdropSubclassOnce.Do(func() {
		backdropSubclassCBAddr = syscall.NewCallback(backdropSubclassCallback)
	})
	if backdropSubclassCBAddr == 0 {
		return
	}
	r, _, _ := procSetWindowSubclass.Call(hwnd, backdropSubclassCBAddr, backdropKeepActiveSubclass, 0)
	if r != 0 && isWindowVisible(hwnd) && !isWindowIconic(hwnd) {
		_, _, _ = procBackdropSendMsgW.Call(hwnd, wmNCActivateBackdrop, 1, 0)
	}
}
