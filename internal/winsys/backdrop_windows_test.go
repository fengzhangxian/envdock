//go:build windows

package winsys

import (
	"runtime"
	"syscall"
	"testing"
	"unsafe"
)

func TestKeepBackdropActiveRewritesNCActivate(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	const (
		wsOverlappedWindow = 0x00CF0000
		wmNCActivate       = 0x0086
	)

	user32 := syscall.NewLazyDLL("user32.dll")
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	registerClassExW := user32.NewProc("RegisterClassExW")
	unregisterClassW := user32.NewProc("UnregisterClassW")
	createWindowExW := user32.NewProc("CreateWindowExW")
	destroyWindow := user32.NewProc("DestroyWindow")
	defWindowProcW := user32.NewProc("DefWindowProcW")
	sendMessageW := user32.NewProc("SendMessageW")
	getModuleHandleW := kernel32.NewProc("GetModuleHandleW")

	var seenNCActivate []uintptr
	wndProc := syscall.NewCallback(func(hwnd, msg, wParam, lParam uintptr) uintptr {
		if msg == wmNCActivate {
			seenNCActivate = append(seenNCActivate, wParam)
		}
		ret, _, _ := defWindowProcW.Call(hwnd, msg, wParam, lParam)
		return ret
	})

	type wndClassExW struct {
		cbSize        uint32
		style         uint32
		lpfnWndProc   uintptr
		cbClsExtra    int32
		cbWndExtra    int32
		hInstance     uintptr
		hIcon         uintptr
		hCursor       uintptr
		hbrBackground uintptr
		lpszMenuName  *uint16
		lpszClassName *uint16
		hIconSm       uintptr
	}

	hInst, _, _ := getModuleHandleW.Call(0)
	clsName, err := syscall.UTF16PtrFromString("EnvDockBackdropTestClass")
	if err != nil {
		t.Fatalf("utf16 class name: %v", err)
	}
	wc := wndClassExW{
		cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		lpfnWndProc:   wndProc,
		hInstance:     hInst,
		lpszClassName: clsName,
	}
	atom, _, callErr := registerClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	if atom == 0 {
		t.Fatalf("RegisterClassExW failed: %v", callErr)
	}
	defer unregisterClassW.Call(uintptr(unsafe.Pointer(clsName)), hInst)

	hwnd, _, callErr := createWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(clsName)),
		uintptr(unsafe.Pointer(clsName)),
		wsOverlappedWindow,
		0, 0, 200, 150,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		t.Fatalf("CreateWindowExW failed: %v", callErr)
	}
	defer destroyWindow.Call(hwnd)

	KeepBackdropActive(hwnd)
	seenNCActivate = nil

	ret, _, _ := sendMessageW.Call(hwnd, wmNCActivate, 0, 0)
	if ret == 0 {
		t.Fatalf("WM_NCACTIVATE(0) returned 0, expected non-zero so deactivation proceeds")
	}
	if len(seenNCActivate) != 1 || seenNCActivate[0] != 1 {
		t.Fatalf("expected underlying WndProc to receive WM_NCACTIVATE wParam=1, got %v", seenNCActivate)
	}
}
