package winsys

import (
	"bufio"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const dragBrokerFlag = "--envdock-drag-broker-v1"

var (
	procOleInitialize         = ole32DLL.NewProc("OleInitialize")
	procOleUninitialize       = ole32DLL.NewProc("OleUninitialize")
	procSHParseDisplayName            = shell32DLL.NewProc("SHParseDisplayName")
	procSHBindToParent                = shell32DLL.NewProc("SHBindToParent")
	procSHCreateShellItemArrayFromIDs = shell32DLL.NewProc("SHCreateShellItemArrayFromIDLists")
	procSHDoDragDrop                  = shell32DLL.NewProc("SHDoDragDrop")
	procReleaseCapture        = user32DLL.NewProc("ReleaseCapture")
	procGetAsyncKeyState      = user32DLL.NewProc("GetAsyncKeyState")
	procGetCursorPos          = user32DLL.NewProc("GetCursorPos")
	procScreenToClient        = user32DLL.NewProc("ScreenToClient")
	procGetGUIThreadInfo      = user32DLL.NewProc("GetGUIThreadInfo")
	procPostMessageW          = user32DLL.NewProc("PostMessageW")
	procPostThreadMessageW    = user32DLL.NewProc("PostThreadMessageW")
	procGetSystemMetrics      = user32DLL.NewProc("GetSystemMetrics")
	procOpenClipboard         = user32DLL.NewProc("OpenClipboard")
	procCloseClipboard        = user32DLL.NewProc("CloseClipboard")
	procEmptyClipboard        = user32DLL.NewProc("EmptyClipboard")
	procSetClipboardData      = user32DLL.NewProc("SetClipboardData")
	procGlobalAlloc           = kernel32DLL.NewProc("GlobalAlloc")
	procGlobalLock            = kernel32DLL.NewProc("GlobalLock")
	procGlobalUnlock             = kernel32DLL.NewProc("GlobalUnlock")
	procGlobalFree               = kernel32DLL.NewProc("GlobalFree")
)

const (
	vkLButton                  = 0x01
	vkRButton                  = 0x02
	vkShift                    = 0x10
	vkControl                  = 0x11
	vkEscape                   = 0x1B
	smSwapButton               = 23
	dropEffectCopy             = uint32(1)
	dropEffectLink             = uint32(4)
	dragDropSDrop              = int32(0x00040100)
	dragDropSCancel            = int32(0x00040101)
	dragDropSUseDefaultCursors = int32(0x00040102)
	eNoInterface               = uintptr(0x80004002)
	cfUnicodeText              = 13
	cfHDrop                    = 15
	gmemMoveable               = 0x0002
	wmKeyDown                  = 0x0100
	wmMouseMove                = 0x0200
	wmLButtonUp                = 0x0202
	wmRButtonUp                = 0x0205
	mkLButton                  = uint32(0x0001)
	mkRButton                  = uint32(0x0002)
	mkShift                    = uint32(0x0004)
	mkControl                  = uint32(0x0008)
	dshAllowDropDescText       = uint32(0x0001)
	colorKeyNone               = uint32(0xFFFFFFFF)
	tymedHGlobal               = uint32(1)
	dvAspectContent            = uint32(1)
	siigbfInCacheOnly          = uint32(0x00000100)
	dragFastFlickMinDistSq     = int64(40 * 40)
)

var (
	iidIUnknown          = windows.GUID{Data1: 0x00000000, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIDropSource       = windows.GUID{Data1: 0x00000121, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIShellFolder      = windows.GUID{Data1: 0x000214E6, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIDataObject       = windows.GUID{Data1: 0x0000010E, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	bhidDataObject       = windows.GUID{Data1: 0xB8C0BD9F, Data2: 0xED24, Data3: 0x455C, Data4: [8]byte{0x83, 0xE6, 0xD5, 0x39, 0x0C, 0x4F, 0xE8, 0xC4}}
	clsidDragDropHelper  = windows.GUID{Data1: 0x4657278A, Data2: 0x411B, Data3: 0x11D2, Data4: [8]byte{0x83, 0x9A, 0x00, 0xC0, 0x4F, 0xD9, 0x18, 0xD0}}
	iidIDragSourceHelper = windows.GUID{Data1: 0xDE5BF786, Data2: 0x477A, Data3: 0x11D2, Data4: [8]byte{0x83, 0x9D, 0x00, 0xC0, 0x4F, 0xD9, 0x18, 0xD0}}
	iidIDragSourceHelp2  = windows.GUID{Data1: 0x83E07D0D, Data2: 0x0C5F, Data3: 0x4163, Data4: [8]byte{0xBF, 0x1A, 0x60, 0xB2, 0x74, 0x05, 0x1E, 0x40}}
)

type iShellFolderVtbl struct {
	iUnknownVtbl
	parseDisplayName uintptr
	enumObjects      uintptr
	bindToObject     uintptr
	bindToStorage    uintptr
	compareIDs       uintptr
	createViewObject uintptr
	getAttributesOf  uintptr
	getUIObjectOf    uintptr
}

type iShellFolder struct{ vtbl *iShellFolderVtbl }

type iDataObjectVtbl struct {
	iUnknownVtbl
	getData               uintptr
	getDataHere           uintptr
	queryGetData          uintptr
	getCanonicalFormatEtc uintptr
	setData               uintptr
	enumFormatEtc         uintptr
	dAdvise               uintptr
	dUnadvise             uintptr
	enumDAdvise           uintptr
}

type iDataObject struct{ vtbl *iDataObjectVtbl }

type iShellItemArrayVtbl struct {
	iUnknownVtbl
	bindToHandler            uintptr
	getPropertyStore         uintptr
	getPropertyDescriptionL  uintptr
	getAttributes            uintptr
	getCount                 uintptr
	getItemAt                uintptr
	enumItems                uintptr
}

type iShellItemArray struct{ vtbl *iShellItemArrayVtbl }

type formatEtc struct {
	cfFormat uint16
	pad1     uint16
	pad2     uint32
	ptd      uintptr
	dwAspect uint32
	lindex   int32
	tymed    uint32
	pad3     uint32
}

// ReleaseMouseCapture releases any active Win32 mouse capture on the calling thread.
func ReleaseMouseCapture() {
	_, _, _ = procReleaseCapture.Call()
}

// CopyFileToClipboard writes a single file handle + path to the clipboard.
func CopyFileToClipboard(path string) error {
	return CopyFilesToClipboard([]string{path})
}

// CopyFilesToClipboard writes real Windows shell file handles (CF_HDROP) and
// newline-separated plain paths (CF_UNICODETEXT) to the clipboard for one or
// more local files/folders.
func CopyFilesToClipboard(paths []string) error {
	cleanPaths, err := normalizeExistingLocalPaths(paths, 500)
	if err != nil {
		return err
	}

	dropBytes := buildDropFilesPayload(cleanPaths...)
	textBytes := buildUTF16NullPayload(strings.Join(cleanPaths, "\r\n"))

	// OpenClipboard may briefly fail if another app is reading the clipboard.
	opened := false
	for i := 0; i < 6; i++ {
		ok, _, _ := procOpenClipboard.Call(0)
		if ok != 0 {
			opened = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !opened {
		return errors.New("剪贴板正被其他程序占用，请重试")
	}
	defer procCloseClipboard.Call()

	_, _, _ = procEmptyClipboard.Call()

	hDrop, err := allocGlobalBytes(dropBytes)
	if err != nil {
		return err
	}
	r, _, callErr := procSetClipboardData.Call(cfHDrop, hDrop)
	if r == 0 {
		_, _, _ = procGlobalFree.Call(hDrop)
		return fmt.Errorf("写入文件句柄到剪贴板失败：%w", callErr)
	}

	hText, err := allocGlobalBytes(textBytes)
	if err == nil {
		r2, _, _ := procSetClipboardData.Call(cfUnicodeText, hText)
		if r2 == 0 {
			_, _, _ = procGlobalFree.Call(hText)
		}
	}
	return nil
}

// buildDropFilesPayload encodes a standard 20-byte Win32 DROPFILES header
// followed by a double-NUL-terminated UTF-16LE file path list.
func buildDropFilesPayload(paths ...string) []byte {
	const headerSize = 20
	var units []uint16
	for _, p := range paths {
		units = append(units, utf16.Encode([]rune(p))...)
		units = append(units, 0)
	}
	units = append(units, 0) // double NUL terminator

	buf := make([]byte, headerSize+len(units)*2)
	binary.LittleEndian.PutUint32(buf[0:4], headerSize) // pFiles
	binary.LittleEndian.PutUint32(buf[16:20], 1)        // fWide = TRUE
	pos := headerSize
	for _, u := range units {
		binary.LittleEndian.PutUint16(buf[pos:pos+2], u)
		pos += 2
	}
	return buf
}

func buildUTF16NullPayload(s string) []byte {
	units := append(utf16.Encode([]rune(s)), 0)
	buf := make([]byte, len(units)*2)
	for i, u := range units {
		binary.LittleEndian.PutUint16(buf[i*2:i*2+2], u)
	}
	return buf
}

func allocGlobalBytes(data []byte) (uintptr, error) {
	hMem, _, callErr := procGlobalAlloc.Call(gmemMoveable, uintptr(len(data)))
	if hMem == 0 {
		return 0, fmt.Errorf("GlobalAlloc: %w", callErr)
	}
	ptr, _, lockErr := procGlobalLock.Call(hMem)
	if ptr == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return 0, fmt.Errorf("GlobalLock: %w", lockErr)
	}
	_, _, _ = procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)))
	runtime.KeepAlive(data)
	_, _, _ = procGlobalUnlock.Call(hMem)
	return hMem, nil
}

// createShellFileDataObject obtains the exact Shell IDataObject used by Windows
// Explorer for a real local file or folder (providing CF_HDROP, Shell IDList
// Array, FileNameW, and native drag preview icons).
func createShellFileDataObject(path string) (*iDataObject, error) {
	wpath, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	var pidl uintptr
	r1, _, _ := procSHParseDisplayName.Call(
		uintptr(unsafe.Pointer(wpath)),
		0,
		uintptr(unsafe.Pointer(&pidl)),
		0,
		0,
	)
	if hr := int32(r1); hr < 0 || pidl == 0 {
		return nil, formatHRESULT("SHParseDisplayName", hr)
	}
	defer procCoTaskMemFree.Call(pidl)

	var parentPtr unsafe.Pointer
	var childPidl uintptr
	r1, _, _ = procSHBindToParent.Call(
		pidl,
		uintptr(unsafe.Pointer(&iidIShellFolder)),
		uintptr(unsafe.Pointer(&parentPtr)),
		uintptr(unsafe.Pointer(&childPidl)),
	)
	if hr := int32(r1); hr < 0 || parentPtr == nil || childPidl == 0 {
		return nil, formatHRESULT("SHBindToParent", hr)
	}
	defer comRelease(parentPtr)
	folder := (*iShellFolder)(parentPtr)

	var dataObjPtr unsafe.Pointer
	r1, _, _ = syscall.SyscallN(
		folder.vtbl.getUIObjectOf,
		uintptr(parentPtr),
		0,
		1,
		uintptr(unsafe.Pointer(&childPidl)),
		uintptr(unsafe.Pointer(&iidIDataObject)),
		0,
		uintptr(unsafe.Pointer(&dataObjPtr)),
	)
	if hr := int32(r1); hr < 0 || dataObjPtr == nil {
		return nil, formatHRESULT("IShellFolder.GetUIObjectOf(IDataObject)", hr)
	}
	return (*iDataObject)(dataObjPtr), nil
}

// createShellFilesDataObject builds a genuine Windows Shell IDataObject for one
// or more files across any mix of directories via SHCreateShellItemArrayFromIDLists
// and IShellItemArray::BindToHandler(BHID_DataObject).
func createShellFilesDataObject(paths []string) (*iDataObject, error) {
	if len(paths) == 0 {
		return nil, errors.New("缺少拖拽文件")
	}
	if len(paths) == 1 {
		return createShellFileDataObject(paths[0])
	}
	pidls := make([]uintptr, 0, len(paths))
	defer func() {
		for _, p := range pidls {
			if p != 0 {
				_, _, _ = procCoTaskMemFree.Call(p)
			}
		}
	}()
	for _, p := range paths {
		wp, err := windows.UTF16PtrFromString(p)
		if err != nil {
			return nil, err
		}
		var pidl uintptr
		r1, _, _ := procSHParseDisplayName.Call(
			uintptr(unsafe.Pointer(wp)),
			0,
			uintptr(unsafe.Pointer(&pidl)),
			0,
			0,
		)
		runtime.KeepAlive(wp)
		if hr := int32(r1); hr < 0 || pidl == 0 {
			return nil, formatHRESULT("SHParseDisplayName(multi)", hr)
		}
		pidls = append(pidls, pidl)
	}

	var siaPtr unsafe.Pointer
	r1, _, _ := procSHCreateShellItemArrayFromIDs.Call(
		uintptr(len(pidls)),
		uintptr(unsafe.Pointer(&pidls[0])),
		uintptr(unsafe.Pointer(&siaPtr)),
	)
	runtime.KeepAlive(pidls)
	if hr := int32(r1); hr < 0 || siaPtr == nil {
		return nil, formatHRESULT("SHCreateShellItemArrayFromIDLists", hr)
	}
	defer comRelease(siaPtr)
	sia := (*iShellItemArray)(siaPtr)

	var dataObjPtr unsafe.Pointer
	r1, _, _ = syscall.SyscallN(
		sia.vtbl.bindToHandler,
		uintptr(siaPtr),
		0,
		uintptr(unsafe.Pointer(&bhidDataObject)),
		uintptr(unsafe.Pointer(&iidIDataObject)),
		uintptr(unsafe.Pointer(&dataObjPtr)),
	)
	if hr := int32(r1); hr < 0 || dataObjPtr == nil {
		return nil, formatHRESULT("IShellItemArray.BindToHandler(BHID_DataObject)", hr)
	}
	return (*iDataObject)(dataObjPtr), nil
}

func normalizeExistingLocalPaths(paths []string, maxCount int) ([]string, error) {
	if len(paths) == 0 {
		return nil, errors.New("文件路径无效")
	}
	if maxCount <= 0 {
		maxCount = 200
	}
	seen := make(map[string]bool, len(paths))
	out := make([]string, 0, min(len(paths), maxCount))
	for _, raw := range paths {
		clean := filepath.Clean(strings.TrimSpace(raw))
		if clean == "" || !filepath.IsAbs(clean) || strings.ContainsAny(clean, "\x00\r\n") {
			return nil, errors.New("文件路径无效")
		}
		key := strings.ToLower(clean)
		if seen[key] {
			continue
		}
		if _, err := os.Stat(clean); err != nil {
			return nil, errors.New("文件或目录不存在")
		}
		seen[key] = true
		out = append(out, clean)
		if len(out) >= maxCount {
			break
		}
	}
	if len(out) == 0 {
		return nil, errors.New("文件路径无效")
	}
	return out, nil
}

type iDragSourceHelper2Vtbl struct {
	iUnknownVtbl
	initializeFromBitmap uintptr
	initializeFromWindow uintptr
	setFlags             uintptr
}

type iDragSourceHelper2 struct{ vtbl *iDragSourceHelper2Vtbl }

type shDragImage struct {
	width         int32
	height        int32
	offsetX       int32
	offsetY       int32
	hbmpDragImage uintptr
	crColorKey    uint32
	pad           uint32
}

// attachShellDragImage binds the native Windows file icon / image thumbnail
// and drop-description tooltip ("Copy to Desktop", etc.) onto the Shell
// IDataObject via CLSID_DragDropHelper.
func attachShellDragImage(dataObj *iDataObject, filePath string) error {
	wpath, err := windows.UTF16PtrFromString(filePath)
	if err != nil {
		return err
	}
	var factoryPtr unsafe.Pointer
	r1, _, _ := procSHCreateItemFromParsingName.Call(
		uintptr(unsafe.Pointer(wpath)),
		0,
		uintptr(unsafe.Pointer(&iidIShellItemImageFactory)),
		uintptr(unsafe.Pointer(&factoryPtr)),
	)
	if hr := int32(r1); hr < 0 || factoryPtr == nil {
		return formatHRESULT("SHCreateItemFromParsingName(dragImage)", hr)
	}
	defer comRelease(factoryPtr)
	factory := (*iShellItemImageFactory)(factoryPtr)

	const iconSize = 96
	sizeArg := uintptr(uint32(iconSize)) | (uintptr(uint32(iconSize)) << 32)
	var hbm uintptr
	// Try the instant Shell thumbnail cache first; never block SHDoDragDrop on
	// slow on-disk decoding of large images/videos/PDFs/cloud files.
	r1, _, _ = syscall.SyscallN(
		factory.vtbl.getImage,
		uintptr(factoryPtr),
		sizeArg,
		uintptr(siigbfBiggerSizeOK|siigbfInCacheOnly),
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
			uintptr(siigbfBiggerSizeOK|siigbfIconOnly),
			uintptr(unsafe.Pointer(&hbm)),
		)
		if hr := int32(r1); hr < 0 || hbm == 0 {
			if hbm != 0 {
				_, _, _ = procDeleteObject.Call(hbm)
			}
			return formatHRESULT("IShellItemImageFactory.GetImage(dragImage)", hr)
		}
	}

	var bm gdiBitmap
	n, _, _ := procGetObjectW.Call(hbm, unsafe.Sizeof(bm), uintptr(unsafe.Pointer(&bm)))
	if n == 0 || bm.bmWidth <= 0 || bm.bmHeight <= 0 {
		_, _, _ = procDeleteObject.Call(hbm)
		return errors.New("invalid drag preview bitmap")
	}

	var helperPtr unsafe.Pointer
	r1, _, _ = procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidDragDropHelper)),
		0,
		clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidIDragSourceHelp2)),
		uintptr(unsafe.Pointer(&helperPtr)),
	)
	hasHelper2 := int32(r1) >= 0 && helperPtr != nil
	if !hasHelper2 {
		r1, _, _ = procCoCreateInstance.Call(
			uintptr(unsafe.Pointer(&clsidDragDropHelper)),
			0,
			clsctxInprocServer,
			uintptr(unsafe.Pointer(&iidIDragSourceHelper)),
			uintptr(unsafe.Pointer(&helperPtr)),
		)
		if hr := int32(r1); hr < 0 || helperPtr == nil {
			_, _, _ = procDeleteObject.Call(hbm)
			return formatHRESULT("CoCreateInstance(DragDropHelper)", hr)
		}
	}
	defer comRelease(helperPtr)
	helper := (*iDragSourceHelper2)(helperPtr)

	if hasHelper2 {
		_, _, _ = syscall.SyscallN(helper.vtbl.setFlags, uintptr(helperPtr), uintptr(dshAllowDropDescText))
	}

	shdi := shDragImage{
		width:         bm.bmWidth,
		height:        bm.bmHeight,
		offsetX:       bm.bmWidth / 2,
		offsetY:       bm.bmHeight / 2,
		hbmpDragImage: hbm,
		crColorKey:    colorKeyNone,
	}
	r1, _, _ = syscall.SyscallN(
		helper.vtbl.initializeFromBitmap,
		uintptr(helperPtr),
		uintptr(unsafe.Pointer(&shdi)),
		uintptr(unsafe.Pointer(dataObj)),
	)
	runtime.KeepAlive(shdi)
	if hr := int32(r1); hr < 0 {
		// MSDN: caller frees hbm only on failure; on S_OK the helper owns it.
		_, _, _ = procDeleteObject.Call(hbm)
		return formatHRESULT("IDragSourceHelper.InitializeFromBitmap", hr)
	}
	return nil
}

type winPoint struct {
	x int32
	y int32
}

type winRect struct {
	left   int32
	top    int32
	right  int32
	bottom int32
}

type guiThreadInfo struct {
	cbSize        uint32
	flags         uint32
	hwndActive    uintptr
	hwndFocus     uintptr
	hwndCapture   uintptr
	hwndMenuOwner uintptr
	hwndMoveSize  uintptr
	hwndCaret     uintptr
	rcCaret       winRect
}

type iDropSourceVtbl struct {
	iUnknownVtbl
	queryContinueDrag uintptr
	giveFeedback      uintptr
}

// goDropSource implements COM IDropSource using real physical mouse button
// state (GetAsyncKeyState) instead of thread-queue GetKeyState. This is
// essential when drag-broker initiates SHDoDragDrop after the WM_LBUTTONDOWN
// originally occurred in EnvDock's WebView2 process.
type goDropSource struct {
	vtbl         *iDropSourceVtbl
	refCount     int32
	primaryVK    uint32
	primaryMK    uint32
	queryCount   int32
	releaseMoves int32
}

var (
	goDropSourceVtblOnce sync.Once
	goDropSourceVtblInst iDropSourceVtbl
	dropSourceRegMu      sync.RWMutex
	dropSourceRegistry   = make(map[uintptr]*goDropSource)
)

func registerDropSource(src *goDropSource) func() {
	ptr := uintptr(unsafe.Pointer(src))
	dropSourceRegMu.Lock()
	dropSourceRegistry[ptr] = src
	dropSourceRegMu.Unlock()
	return func() {
		dropSourceRegMu.Lock()
		delete(dropSourceRegistry, ptr)
		dropSourceRegMu.Unlock()
	}
}

func lookupDropSource(this uintptr) *goDropSource {
	dropSourceRegMu.RLock()
	src := dropSourceRegistry[this]
	dropSourceRegMu.RUnlock()
	return src
}

func primaryMouseButtonVK() uint32 {
	swapped, _, _ := procGetSystemMetrics.Call(smSwapButton)
	if swapped != 0 {
		return vkRButton
	}
	return vkLButton
}

func isKeyPhysicallyDown(vk uint32) bool {
	state, _, _ := procGetAsyncKeyState.Call(uintptr(vk))
	return state&0x8000 != 0
}

func ensureDropSourceVtbl() *iDropSourceVtbl {
	goDropSourceVtblOnce.Do(func() {
		goDropSourceVtblInst = iDropSourceVtbl{
			iUnknownVtbl: iUnknownVtbl{
				queryInterface: syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
					if ppv == 0 || riid == 0 {
						return eNoInterface
					}
					var guid windows.GUID
					_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&guid)), riid, unsafe.Sizeof(guid))
					if guid == iidIUnknown || guid == iidIDropSource {
						var selfPtr = this
						_, _, _ = procRtlMoveMemory.Call(ppv, uintptr(unsafe.Pointer(&selfPtr)), unsafe.Sizeof(selfPtr))
						if s := lookupDropSource(this); s != nil {
							atomic.AddInt32(&s.refCount, 1)
						} else {
							var rc int32
							_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&rc)), this+unsafe.Offsetof(goDropSource{}.refCount), 4)
							rc++
							_, _, _ = procRtlMoveMemory.Call(this+unsafe.Offsetof(goDropSource{}.refCount), uintptr(unsafe.Pointer(&rc)), 4)
						}
						return 0
					}
					var zero uintptr
					_, _, _ = procRtlMoveMemory.Call(ppv, uintptr(unsafe.Pointer(&zero)), unsafe.Sizeof(zero))
					return eNoInterface
				}),
				addRef: syscall.NewCallback(func(this uintptr) uintptr {
					if s := lookupDropSource(this); s != nil {
						return uintptr(uint32(atomic.AddInt32(&s.refCount, 1)))
					}
					var rc int32
					_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&rc)), this+unsafe.Offsetof(goDropSource{}.refCount), 4)
					rc++
					_, _, _ = procRtlMoveMemory.Call(this+unsafe.Offsetof(goDropSource{}.refCount), uintptr(unsafe.Pointer(&rc)), 4)
					return uintptr(uint32(rc))
				}),
				release: syscall.NewCallback(func(this uintptr) uintptr {
					if s := lookupDropSource(this); s != nil {
						for {
							cur := atomic.LoadInt32(&s.refCount)
							if cur <= 0 {
								return 0
							}
							if atomic.CompareAndSwapInt32(&s.refCount, cur, cur-1) {
								return uintptr(uint32(cur - 1))
							}
						}
					}
					var rc int32
					_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&rc)), this+unsafe.Offsetof(goDropSource{}.refCount), 4)
					if rc > 0 {
						rc--
					}
					_, _, _ = procRtlMoveMemory.Call(this+unsafe.Offsetof(goDropSource{}.refCount), uintptr(unsafe.Pointer(&rc)), 4)
					return uintptr(uint32(rc))
				}),
			},
			queryContinueDrag: syscall.NewCallback(func(this uintptr, fEscapePressed uintptr, grfKeyState uintptr) uintptr {
				if fEscapePressed != 0 || isKeyPhysicallyDown(vkEscape) {
					return uintptr(uint32(dragDropSCancel))
				}
				var vk uint32
				var primaryMK uint32
				var qc int32
				var s *goDropSource
				if s = lookupDropSource(this); s != nil {
					vk = s.primaryVK
					primaryMK = s.primaryMK
					qc = atomic.AddInt32(&s.queryCount, 1)
				} else {
					_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&vk)), this+unsafe.Offsetof(goDropSource{}.primaryVK), 4)
					_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&primaryMK)), this+unsafe.Offsetof(goDropSource{}.primaryMK), 4)
					_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&qc)), this+unsafe.Offsetof(goDropSource{}.queryCount), 4)
					qc++
					_, _, _ = procRtlMoveMemory.Call(this+unsafe.Offsetof(goDropSource{}.queryCount), uintptr(unsafe.Pointer(&qc)), 4)
				}
				if vk == 0 {
					vk = vkLButton
				}
				if primaryMK == 0 {
					primaryMK = mkLButton
				}
				if !isKeyPhysicallyDown(vk) {
					// On initial entry, let OLE finish initializing and allow up to
					// 2 final WM_MOUSEMOVE updates (carrying primaryMK) to run
					// IDropTarget::DragEnter/DragOver at the release coordinates
					// before WM_LBUTTONUP (primaryMK cleared) triggers Drop.
					if qc <= 1 {
						return 0
					}
					if uint32(grfKeyState)&primaryMK != 0 {
						var rm int32
						if s != nil {
							rm = atomic.AddInt32(&s.releaseMoves, 1)
						} else {
							_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&rm)), this+unsafe.Offsetof(goDropSource{}.releaseMoves), 4)
							rm++
							_, _, _ = procRtlMoveMemory.Call(this+unsafe.Offsetof(goDropSource{}.releaseMoves), uintptr(unsafe.Pointer(&rm)), 4)
						}
						if rm <= 2 {
							return 0
						}
					}
					return uintptr(uint32(dragDropSDrop))
				}
				return 0 // S_OK: keep dragging while physical mouse button is held
			}),
			giveFeedback: syscall.NewCallback(func(this, dwEffect uintptr) uintptr {
				return uintptr(uint32(dragDropSUseDefaultCursors))
			}),
		}
	})
	return &goDropSourceVtblInst
}

// startDragInputPump feeds real-time mouse movement, modifier keys, Escape,
// and mouse-release messages directly into ole32!DoDragDrop's capture window
// from a helper goroutine. Because WM_LBUTTONDOWN originated in EnvDock's
// WebView2 process rather than drag-broker, Win32 SetCapture in drag-broker
// does not receive global mouse messages on its own, and ole32!DoDragDrop's
// modal loop filters out WM_TIMER messages. Posting WM_MOUSEMOVE/WM_LBUTTONUP
// to GetGUIThreadInfo(dragTID).hwndCapture drives live SysDragImage tracking
// and instant drop on mouse release with zero foreground focus stealing.
func startDragInputPump(dragTID uint32, primaryVK uint32) func() {
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		ticker := time.NewTicker(6 * time.Millisecond)
		defer ticker.Stop()

		upMsg := uint32(wmLButtonUp)
		btnFlag := mkLButton
		if primaryVK == vkRButton {
			upMsg = wmRButtonUp
			btnFlag = mkRButton
		}

		postAt := func(target uintptr, msg uint32, wParam uintptr, pt winPoint) {
			if target != 0 {
				clientPt := pt
				_, _, _ = procScreenToClient.Call(target, uintptr(unsafe.Pointer(&clientPt)))
				lp := uintptr(uint16(int16(clientPt.x))) | (uintptr(uint16(int16(clientPt.y))) << 16)
				_, _, _ = procPostMessageW.Call(target, uintptr(msg), wParam, lp)
			} else {
				_, _, _ = procPostThreadMessageW.Call(uintptr(dragTID), uintptr(msg), wParam, 0)
			}
		}

		var lastPt winPoint
		var lastMods uint32
		sentMove := false
		upPosts := 0
		var lastUpAt time.Time

		step := func() {
			var gti guiThreadInfo
			gti.cbSize = uint32(unsafe.Sizeof(gti))
			_, _, _ = procGetGUIThreadInfo.Call(uintptr(dragTID), uintptr(unsafe.Pointer(&gti)))
			target := gti.hwndCapture
			if target == 0 {
				// Either SHDoDragDrop has not yet acquired capture, or OLE has
				// already released capture to execute IDropTarget::Drop.
				return
			}

			var pt winPoint
			_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))

			mods := uint32(0)
			if isKeyPhysicallyDown(vkControl) {
				mods |= mkControl
			}
			if isKeyPhysicallyDown(vkShift) {
				mods |= mkShift
			}

			if isKeyPhysicallyDown(vkEscape) {
				_, _, _ = procPostMessageW.Call(target, uintptr(wmKeyDown), uintptr(vkEscape), 0)
				return
			}

			if isKeyPhysicallyDown(primaryVK) {
				upPosts = 0
				if !sentMove || pt != lastPt || mods != lastMods {
					postAt(target, wmMouseMove, uintptr(btnFlag|mods), pt)
					lastPt = pt
					lastMods = mods
					sentMove = true
				}
				return
			}

			// Physical mouse button released: deliver final hover coordinates
			// (if changed or not yet sent) followed by button-up retries until
			// SHDoDragDrop exits (even if the target's DragEnter is slow).
			if !sentMove || pt != lastPt || mods != lastMods {
				postAt(target, wmMouseMove, uintptr(btnFlag|mods), pt)
				lastPt = pt
				lastMods = mods
				sentMove = true
			}
			if upPosts == 0 || (upPosts < 150 && time.Since(lastUpAt) >= 40*time.Millisecond) {
				postAt(target, upMsg, uintptr(mods), pt)
				upPosts++
				lastUpAt = time.Now()
			}
		}

		time.Sleep(1 * time.Millisecond)
		step()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
			}
			step()
		}
	}()
	return func() {
		close(stopCh)
		<-doneCh
	}
}

// dragFilesOnOLEThread runs a native Windows Shell SHDoDragDrop session on the
// caller's already-initialized OLE STA thread.
func dragFilesOnOLEThread(cleanPaths []string, hasStartPt bool, startPt winPoint) (bool, error) {
	dragTID := windows.GetCurrentThreadId()
	primaryVK := primaryMouseButtonVK()
	primaryMK := mkLButton
	if primaryVK == vkRButton {
		primaryMK = mkRButton
	}
	if !isKeyPhysicallyDown(primaryVK) {
		// Allow a deliberate fast flick-drop where the user already dragged
		// >=40px away onto another window and released during IPC handoff,
		// while still aborting accidental in-place clicks/cancels.
		if !hasStartPt {
			return false, nil
		}
		var curPt winPoint
		_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&curPt)))
		dx := int64(curPt.x) - int64(startPt.x)
		dy := int64(curPt.y) - int64(startPt.y)
		if dx*dx+dy*dy < dragFastFlickMinDistSq {
			return false, nil
		}
	}

	dataObj, err := createShellFilesDataObject(cleanPaths)
	if err != nil {
		return false, err
	}
	defer comRelease(unsafe.Pointer(dataObj))

	// Attach instant cached thumbnail or native shell icon + drop description.
	_ = attachShellDragImage(dataObj, cleanPaths[0])

	src := &goDropSource{
		vtbl:      ensureDropSourceVtbl(),
		refCount:  1,
		primaryVK: primaryVK,
		primaryMK: primaryMK,
	}
	var pinner runtime.Pinner
	pinner.Pin(src.vtbl)
	pinner.Pin(src)
	defer pinner.Unpin()
	unregister := registerDropSource(src)
	defer unregister()

	stopPump := startDragInputPump(dragTID, primaryVK)
	defer stopPump()

	var effect uint32
	r1, _, _ := procSHDoDragDrop.Call(
		0,
		uintptr(unsafe.Pointer(dataObj)),
		uintptr(unsafe.Pointer(src)),
		uintptr(dropEffectCopy|dropEffectLink),
		uintptr(unsafe.Pointer(&effect)),
	)
	runtime.KeepAlive(src)
	hr := int32(r1)
	if hr == dragDropSDrop {
		// ole32!DoDragDrop returns DRAGDROP_S_DROP only after DragOver accepted
		// the target and IDropTarget::Drop returned S_OK. Async targets (such as
		// Chromium/Electron/WeChat) may leave *pdwEffect == 0 on S_OK.
		return true, nil
	}
	if hr == dragDropSCancel || hr == 0 {
		return false, nil
	}
	return false, formatHRESULT("SHDoDragDrop", hr)
}

// dragFilesInCurrentProcess runs a native Windows Shell SHDoDragDrop session for
// one or more local files/folders on an OLE STA thread at Medium Integrity.
func dragFilesInCurrentProcess(paths []string, hasStartPt bool, startPt winPoint) (bool, error) {
	cleanPaths, err := normalizeExistingLocalPaths(paths, 200)
	if err != nil {
		return false, err
	}

	type result struct {
		dropped bool
		err     error
	}
	ch := make(chan result, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		r1, _, _ := procOleInitialize.Call(0)
		hrOle := int32(r1)
		if hrOle < 0 && hrOle != rpcEChangedMode {
			ch <- result{err: formatHRESULT("OleInitialize", hrOle)}
			return
		}
		if hrOle >= 0 {
			defer procOleUninitialize.Call()
		}

		dropped, err := dragFilesOnOLEThread(cleanPaths, hasStartPt, startPt)
		ch <- result{dropped: dropped, err: err}
	}()
	res := <-ch
	return res.dropped, res.err
}

// --- Medium-Integrity Drag Broker (bridges elevated EnvDock -> medium apps) ---

type dragBrokerRequest struct {
	Op         string   `json:"op,omitempty"` // "" or "drag", "contextMenu", "properties"
	Path       string   `json:"path,omitempty"`
	Paths      []string `json:"paths,omitempty"`
	X          int32    `json:"x,omitempty"`
	Y          int32    `json:"y,omitempty"`
	HasStartPt bool     `json:"hasStartPt,omitempty"`
	StartX     int32    `json:"startX,omitempty"`
	StartY     int32    `json:"startY,omitempty"`
}

type dragBrokerResponse struct {
	Dropped bool   `json:"dropped"`
	Error   string `json:"error,omitempty"`
}

type dragBrokerHello struct {
	PID uint32 `json:"pid"`
}

type dragBrokerHost struct {
	mu             sync.Mutex
	closed         atomic.Bool
	closeEventOnce sync.Once
	closeEvent     windows.Handle
	pipeName       string
	pipe           windows.Handle
	reader         *bufio.Reader
	brokerPID      uint32
}

var (
	defaultDragBroker dragBrokerHost
	dragStartMu       sync.Mutex
	dragStartPt       winPoint
	dragStartAt       time.Time
)

func recordDragStartCursor() {
	var pt winPoint
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	dragStartMu.Lock()
	dragStartPt = pt
	dragStartAt = time.Now()
	dragStartMu.Unlock()
}

func consumeDragStartCursor() (winPoint, bool) {
	dragStartMu.Lock()
	defer dragStartMu.Unlock()
	if dragStartAt.IsZero() || time.Since(dragStartAt) > 3*time.Second {
		dragStartAt = time.Time{}
		return winPoint{}, false
	}
	pt := dragStartPt
	dragStartAt = time.Time{}
	return pt, true
}

func (b *dragBrokerHost) getCloseEvent() windows.Handle {
	b.closeEventOnce.Do(func() {
		if ev, err := windows.CreateEvent(nil, 1, 0, nil); err == nil {
			b.closeEvent = ev
		}
	})
	return b.closeEvent
}

// WarmDragBroker pre-starts the lightweight Medium-Integrity drag helper when
// EnvDock runs elevated, so the very first file drag starts in <5ms.
func WarmDragBroker() {
	if !IsElevated() {
		return
	}
	backoffs := []time.Duration{0, 1500 * time.Millisecond, 4 * time.Second}
	for _, d := range backoffs {
		if defaultDragBroker.closed.Load() {
			return
		}
		if d > 0 {
			time.Sleep(d)
			if defaultDragBroker.closed.Load() {
				return
			}
		}
		if err := defaultDragBroker.ensureConnected(); err == nil {
			return
		}
	}
}

// CloseDragBroker closes the broker pipe so the helper process exits cleanly.
func CloseDragBroker() {
	defaultDragBroker.close()
}

// PrepareFileDrag ensures the Medium-Integrity drag broker is connected and
// grants it foreground activation rights BEFORE the quick search window hides.
func PrepareFileDrag() error {
	recordDragStartCursor()
	if !IsElevated() {
		return nil
	}
	return defaultDragBroker.prepareForeground()
}

// StartFileDrag initiates a native Windows file drag-and-drop operation for one path.
func StartFileDrag(path string) (bool, error) {
	return StartFilesDrag([]string{path})
}

// StartFilesDrag initiates a native Windows multi-file drag-and-drop operation
// for one or more local files or folders across any directories.
func StartFilesDrag(paths []string) (bool, error) {
	cleanPaths, err := normalizeExistingLocalPaths(paths, 200)
	if err != nil {
		return false, err
	}
	startPt, hasStartPt := consumeDragStartCursor()
	if !IsElevated() {
		return dragFilesInCurrentProcess(cleanPaths, hasStartPt, startPt)
	}
	return defaultDragBroker.drag(cleanPaths, hasStartPt, startPt)
}

func (b *dragBrokerHost) close() {
	// Mark closed and signal closeEvent BEFORE taking b.mu so any in-flight
	// overlapped pipe wait unblocks immediately, cancels its own I/O under b.mu,
	// and releases b.mu without any cross-thread handle close or reuse race.
	b.closed.Store(true)
	if ev := b.getCloseEvent(); ev != 0 {
		_ = windows.SetEvent(ev)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.resetLocked()
	if b.closeEvent != 0 {
		_ = windows.CloseHandle(b.closeEvent)
		b.closeEvent = 0
	}
}

func (b *dragBrokerHost) resetLocked() {
	if b.pipe != 0 && b.pipe != windows.InvalidHandle {
		_ = windows.CancelIoEx(b.pipe, nil)
		_ = windows.DisconnectNamedPipe(b.pipe)
		_ = windows.CloseHandle(b.pipe)
	}
	b.pipe = 0
	b.reader = nil
	b.brokerPID = 0
	b.pipeName = ""
}

func (b *dragBrokerHost) ensureConnected() error {
	if b.closed.Load() {
		return errors.New("拖拽代理已关闭")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed.Load() {
		return errors.New("拖拽代理已关闭")
	}
	if b.pipe != 0 && b.pipe != windows.InvalidHandle && b.brokerPID != 0 && isProcessAlive(b.brokerPID) {
		return nil
	}
	return b.spawnLocked()
}

func isProcessAlive(pid uint32) bool {
	if pid == 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	r, _ := windows.WaitForSingleObject(h, 0)
	return r == uint32(windows.WAIT_TIMEOUT)
}

func createUserMediumPipe(pipeName string) (windows.Handle, error) {
	sid, err := currentUserSID()
	if err != nil {
		return windows.InvalidHandle, err
	}
	pipeAccess := windows.FILE_GENERIC_READ | windows.FILE_GENERIC_WRITE
	sddl := fmt.Sprintf("O:%sD:P(A;;0x%x;;;%s)S:(ML;;NW;;;ME)", sid, pipeAccess, sid)
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return windows.InvalidHandle, fmt.Errorf("drag pipe security: %w", err)
	}
	sa := windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
	}
	namePtr, err := windows.UTF16PtrFromString(pipeName)
	if err != nil {
		return windows.InvalidHandle, err
	}
	h, err := windows.CreateNamedPipe(
		namePtr,
		windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_FIRST_PIPE_INSTANCE|windows.FILE_FLAG_OVERLAPPED,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT|windows.PIPE_REJECT_REMOTE_CLIENTS,
		1,
		16<<10,
		16<<10,
		0,
		&sa,
	)
	if err != nil {
		return windows.InvalidHandle, fmt.Errorf("create drag pipe: %w", err)
	}
	return h, nil
}

func (b *dragBrokerHost) spawnLocked() error {
	b.resetLocked()
	if b.closed.Load() {
		return errors.New("拖拽代理已关闭")
	}
	closeEv := b.getCloseEvent()
	var suffix [12]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	pipeName := `\\.\pipe\EnvDock-Drag-` + hex.EncodeToString(suffix[:])
	h, err := createUserMediumPipe(pipeName)
	if err != nil {
		return err
	}

	exe, err := os.Executable()
	if err != nil {
		_ = windows.CloseHandle(h)
		return err
	}
	args := fmt.Sprintf("%s %d %s", dragBrokerFlag, os.Getpid(), pipeName)

	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(h)
		return err
	}
	defer windows.CloseHandle(ev)

	ov := windows.Overlapped{HEvent: ev}
	connErr := windows.ConnectNamedPipe(h, &ov)
	pending := errors.Is(connErr, windows.ERROR_IO_PENDING)
	alreadyConnected := errors.Is(connErr, windows.ERROR_PIPE_CONNECTED)
	if connErr != nil && !pending && !alreadyConnected {
		_ = windows.CloseHandle(h)
		return fmt.Errorf("准备文件拖拽代理管道失败：%w", connErr)
	}

	if err := shellExecuteViaDesktop(exe, args, "", "open", windows.SW_HIDE); err != nil {
		if pending {
			_ = windows.CancelIoEx(h, &ov)
			var dummy uint32
			_ = windows.GetOverlappedResult(h, &ov, &dummy, true)
		}
		_ = windows.CloseHandle(h)
		return fmt.Errorf("启动文件拖拽代理失败：%w", err)
	}

	if pending {
		cancelled, timedOut, waitErr := waitOverlapped(ev, closeEv, 6000)
		if waitErr != nil || cancelled || timedOut {
			_ = windows.CancelIoEx(h, &ov)
			var dummy uint32
			_ = windows.GetOverlappedResult(h, &ov, &dummy, true)
			_ = windows.CloseHandle(h)
			if cancelled {
				return errors.New("拖拽代理已关闭")
			}
			return errors.New("等待文件拖拽代理就绪超时")
		}
		var transferred uint32
		if err := windows.GetOverlappedResult(h, &ov, &transferred, false); err != nil {
			_ = windows.CloseHandle(h)
			return fmt.Errorf("连接文件拖拽代理失败：%w", err)
		}
	}

	prw := overlappedPipeRW{h: h, closeEv: closeEv, readTimeoutMs: 3000}
	rd := bufio.NewReader(prw)
	line, err := rd.ReadBytes('\n')
	if err != nil {
		_ = windows.DisconnectNamedPipe(h)
		_ = windows.CloseHandle(h)
		return fmt.Errorf("读取文件拖拽代理握手失败：%w", err)
	}
	var hello dragBrokerHello
	if err := json.Unmarshal(line, &hello); err != nil || hello.PID == 0 {
		_ = windows.DisconnectNamedPipe(h)
		_ = windows.CloseHandle(h)
		return errors.New("文件拖拽代理握手无效")
	}

	b.pipeName = pipeName
	b.pipe = h
	// After handshake, normal requests (drag / context menu) wait without a short
	// timeout, while CloseDragBroker() still unblocks them immediately via closeEv.
	b.reader = bufio.NewReader(overlappedPipeRW{h: h, closeEv: closeEv, readTimeoutMs: windows.INFINITE})
	b.brokerPID = hello.PID
	return nil
}

func (b *dragBrokerHost) prepareForeground() error {
	if b.closed.Load() {
		return errors.New("拖拽代理已关闭")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed.Load() {
		return errors.New("拖拽代理已关闭")
	}
	if b.pipe == 0 || b.pipe == windows.InvalidHandle || !isProcessAlive(b.brokerPID) {
		if err := b.spawnLocked(); err != nil {
			return err
		}
	}
	// Must be called while EnvDock is still the foreground process, before Hide().
	_, _, _ = procAllowSetForeground.Call(uintptr(b.brokerPID))
	return nil
}

func (b *dragBrokerHost) drag(paths []string, hasStartPt bool, startPt winPoint) (bool, error) {
	req := dragBrokerRequest{
		Op:         "drag",
		Paths:      paths,
		HasStartPt: hasStartPt,
		StartX:     startPt.x,
		StartY:     startPt.y,
	}
	if len(paths) > 0 {
		req.Path = paths[0]
	}
	return b.sendRequest(req)
}

func (b *dragBrokerHost) showContextMenu(path string, x, y int32) error {
	_, err := b.sendRequest(dragBrokerRequest{Op: "contextMenu", Path: path, X: x, Y: y})
	return err
}

func (b *dragBrokerHost) openProperties(path string) error {
	_, err := b.sendRequest(dragBrokerRequest{Op: "properties", Path: path})
	return err
}

func (b *dragBrokerHost) sendRequest(req dragBrokerRequest) (bool, error) {
	if b.closed.Load() {
		return false, errors.New("拖拽代理已关闭")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed.Load() {
		return false, errors.New("拖拽代理已关闭")
	}
	if b.pipe == 0 || b.pipe == windows.InvalidHandle || !isProcessAlive(b.brokerPID) {
		if err := b.spawnLocked(); err != nil {
			return false, err
		}
	}

	_, _, _ = procAllowSetForeground.Call(uintptr(b.brokerPID))

	payload, err := json.Marshal(req)
	if err != nil {
		return false, err
	}
	payload = append(payload, '\n')
	closeEv := b.getCloseEvent()
	if _, err := (overlappedPipeRW{h: b.pipe, closeEv: closeEv, readTimeoutMs: 3000}).Write(payload); err != nil {
		if b.closed.Load() {
			b.resetLocked()
			return false, errors.New("拖拽代理已关闭")
		}
		// Broker may have died unexpectedly; respawn once and retry.
		if spawnErr := b.spawnLocked(); spawnErr != nil {
			return false, fmt.Errorf("发送系统壳层请求失败：%w", err)
		}
		_, _, _ = procAllowSetForeground.Call(uintptr(b.brokerPID))
		if _, err2 := (overlappedPipeRW{h: b.pipe, closeEv: closeEv, readTimeoutMs: 3000}).Write(payload); err2 != nil {
			b.resetLocked()
			return false, fmt.Errorf("发送系统壳层请求失败：%w", err2)
		}
	}

	line, err := b.reader.ReadBytes('\n')
	if err != nil {
		b.resetLocked()
		return false, fmt.Errorf("读取系统壳层结果失败：%w", err)
	}
	var resp dragBrokerResponse
	if err := json.Unmarshal(line, &resp); err != nil {
		return false, fmt.Errorf("解析系统壳层结果失败：%w", err)
	}
	if resp.Error != "" {
		return false, errors.New(resp.Error)
	}
	return resp.Dropped, nil
}

// HandleDragBrokerArgs runs the lightweight Medium-Integrity drag helper when
// EnvDock is launched with --envdock-drag-broker-v1. Call before normal startup
// and exit immediately if handled is true.
func HandleDragBrokerArgs(args []string) (handled bool, code int) {
	if len(args) == 0 || args[0] != dragBrokerFlag {
		return false, 0
	}
	if len(args) != 3 {
		return true, int(windows.ERROR_INVALID_PARAMETER)
	}
	parentPID, err := strconv.ParseUint(args[1], 10, 32)
	if err != nil || parentPID == 0 {
		return true, int(windows.ERROR_INVALID_PARAMETER)
	}
	pipeName := args[2]
	if !strings.HasPrefix(pipeName, `\\.\pipe\EnvDock-Drag-`) {
		return true, int(windows.ERROR_INVALID_PARAMETER)
	}

	// Exit automatically the moment the parent EnvDock process terminates.
	go func() {
		hParent, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(parentPID))
		if err != nil {
			// Parent elevated process denies SYNCHRONIZE from Medium Integrity;
			// idle exit is already detected immediately via pipe EOF, so poll
			// only every 15s as a low-overhead fallback during active requests.
			for {
				time.Sleep(15 * time.Second)
				if !processExistsInSnapshot(uint32(parentPID)) {
					os.Exit(0)
				}
			}
		}
		defer windows.CloseHandle(hParent)
		_, _ = windows.WaitForSingleObject(hParent, windows.INFINITE)
		os.Exit(0)
	}()

	// Keep the long-lived idle helper lean in memory.
	debug.SetGCPercent(25)

	if err := runDragBrokerLoop(pipeName); err != nil {
		return true, 1
	}
	return true, 0
}

func processExistsInSnapshot(pid uint32) bool {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return true
	}
	defer windows.CloseHandle(snap)
	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	if err := windows.Process32First(snap, &pe); err != nil {
		return true
	}
	for {
		if pe.ProcessID == pid {
			return true
		}
		if err := windows.Process32Next(snap, &pe); err != nil {
			return false
		}
	}
}

func runDragBrokerLoop(pipeName string) error {
	namePtr, err := windows.UTF16PtrFromString(pipeName)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(
		namePtr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0,
		nil,
		windows.OPEN_EXISTING,
		0,
		0,
	)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)

	// Verify the pipe belongs to the current user before accepting any drag requests.
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !owner.Equals(user.User.Sid) {
		return errors.New("drag pipe owner mismatch")
	}

	rw := pipeReadWriter{h}
	hello, _ := json.Marshal(dragBrokerHello{PID: uint32(os.Getpid())})
	if _, err := rw.Write(append(hello, '\n')); err != nil {
		return err
	}

	// Keep a single persistent OLE STA worker thread pre-warmed so SHDoDragDrop
	// starts in <5ms instead of paying OleInitialize + DLL page-in latency per drag.
	type dragJob struct {
		paths      []string
		hasStartPt bool
		startPt    winPoint
		done       chan struct {
			dropped bool
			err     error
		}
	}
	dragJobs := make(chan dragJob)
	defer close(dragJobs)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		r1, _, _ := procOleInitialize.Call(0)
		hrOle := int32(r1)
		if hrOle >= 0 {
			defer procOleUninitialize.Call()
		}
		// Warm DragDropHelper COM server once so the first drag has zero cold delay.
		var helperPtr unsafe.Pointer
		if r, _, _ := procCoCreateInstance.Call(
			uintptr(unsafe.Pointer(&clsidDragDropHelper)),
			0,
			clsctxInprocServer,
			uintptr(unsafe.Pointer(&iidIDragSourceHelp2)),
			uintptr(unsafe.Pointer(&helperPtr)),
		); int32(r) >= 0 && helperPtr != nil {
			comRelease(helperPtr)
		}
		for job := range dragJobs {
			if hrOle < 0 && hrOle != rpcEChangedMode {
				job.done <- struct {
					dropped bool
					err     error
				}{err: formatHRESULT("OleInitialize", hrOle)}
				continue
			}
			cleanPaths, err := normalizeExistingLocalPaths(job.paths, 200)
			if err != nil {
				job.done <- struct {
					dropped bool
					err     error
				}{err: err}
				continue
			}
			dropped, err := dragFilesOnOLEThread(cleanPaths, job.hasStartPt, job.startPt)
			job.done <- struct {
				dropped bool
				err     error
			}{dropped: dropped, err: err}
		}
	}()

	rd := bufio.NewReader(rw)
	for {
		line, err := rd.ReadBytes('\n')
		if err != nil {
			return nil // parent closed pipe cleanly
		}
		var req dragBrokerRequest
		if json.Unmarshal(line, &req) != nil {
			resp, _ := json.Marshal(dragBrokerResponse{Error: "无效的拖拽请求"})
			_, _ = rw.Write(append(resp, '\n'))
			continue
		}
		var dropped bool
		var opErr error
		switch req.Op {
		case "contextMenu":
			opErr = showContextMenuInCurrentProcess(req.Path, req.X, req.Y)
		case "properties":
			opErr = openPropertiesInCurrentProcess(req.Path)
		default:
			dragPaths := req.Paths
			if len(dragPaths) == 0 && req.Path != "" {
				dragPaths = []string{req.Path}
			}
			doneCh := make(chan struct {
				dropped bool
				err     error
			}, 1)
			dragJobs <- dragJob{
				paths:      dragPaths,
				hasStartPt: req.HasStartPt,
				startPt:    winPoint{x: req.StartX, y: req.StartY},
				done:       doneCh,
			}
			res := <-doneCh
			dropped, opErr = res.dropped, res.err
		}
		respObj := dragBrokerResponse{Dropped: dropped}
		if opErr != nil {
			respObj.Error = opErr.Error()
		}
		resp, _ := json.Marshal(respObj)
		if _, err := rw.Write(append(resp, '\n')); err != nil {
			return nil
		}
	}
}

type overlappedPipeRW struct {
	h             windows.Handle
	closeEv       windows.Handle
	readTimeoutMs uint32
}

func waitOverlapped(ioEv, closeEv windows.Handle, timeoutMs uint32) (cancelled bool, timedOut bool, err error) {
	if closeEv != 0 {
		res, werr := windows.WaitForMultipleObjects([]windows.Handle{ioEv, closeEv}, false, timeoutMs)
		if werr != nil {
			return false, false, werr
		}
		switch res {
		case windows.WAIT_OBJECT_0:
			return false, false, nil
		case windows.WAIT_OBJECT_0 + 1:
			return true, false, nil
		default:
			return false, true, nil
		}
	}
	res, werr := windows.WaitForSingleObject(ioEv, timeoutMs)
	if werr != nil {
		return false, false, werr
	}
	if res == windows.WAIT_OBJECT_0 {
		return false, false, nil
	}
	return false, true, nil
}

func isCloseEventSignaled(closeEv windows.Handle) bool {
	if closeEv == 0 {
		return false
	}
	r, _ := windows.WaitForSingleObject(closeEv, 0)
	return r == windows.WAIT_OBJECT_0
}

func (p overlappedPipeRW) Read(b []byte) (int, error) {
	if isCloseEventSignaled(p.closeEv) {
		return 0, errors.New("拖拽代理已关闭")
	}
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(ev)
	ov := windows.Overlapped{HEvent: ev}
	var n uint32
	err = windows.ReadFile(p.h, b, &n, &ov)
	if errors.Is(err, windows.ERROR_IO_PENDING) {
		timeout := p.readTimeoutMs
		if timeout == 0 {
			timeout = windows.INFINITE
		}
		cancelled, timedOut, waitErr := waitOverlapped(ev, p.closeEv, timeout)
		if waitErr != nil || cancelled || timedOut {
			_ = windows.CancelIoEx(p.h, &ov)
			_ = windows.GetOverlappedResult(p.h, &ov, &n, true)
			if waitErr != nil {
				return 0, waitErr
			}
			if cancelled {
				return 0, errors.New("拖拽代理已关闭")
			}
			return 0, windows.ERROR_TIMEOUT
		}
		if err = windows.GetOverlappedResult(p.h, &ov, &n, false); err != nil {
			return int(n), err
		}
	} else if err != nil {
		return int(n), err
	}
	return int(n), nil
}

func (p overlappedPipeRW) Write(b []byte) (int, error) {
	if isCloseEventSignaled(p.closeEv) {
		return 0, errors.New("拖拽代理已关闭")
	}
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(ev)
	var total int
	for total < len(b) {
		if isCloseEventSignaled(p.closeEv) {
			return total, errors.New("拖拽代理已关闭")
		}
		_ = windows.ResetEvent(ev)
		ov := windows.Overlapped{HEvent: ev}
		var n uint32
		err := windows.WriteFile(p.h, b[total:], &n, &ov)
		if errors.Is(err, windows.ERROR_IO_PENDING) {
			cancelled, timedOut, waitErr := waitOverlapped(ev, p.closeEv, 3000)
			if waitErr != nil || cancelled || timedOut {
				_ = windows.CancelIoEx(p.h, &ov)
				_ = windows.GetOverlappedResult(p.h, &ov, &n, true)
				if waitErr != nil {
					return total, waitErr
				}
				if cancelled {
					return total, errors.New("拖拽代理已关闭")
				}
				return total, windows.ERROR_TIMEOUT
			}
			if err = windows.GetOverlappedResult(p.h, &ov, &n, false); err != nil {
				return total + int(n), err
			}
		} else if err != nil {
			return total, err
		}
		total += int(n)
	}
	return total, nil
}

type pipeReadWriter struct{ h windows.Handle }

func (p pipeReadWriter) Read(b []byte) (int, error) {
	var n uint32
	err := windows.ReadFile(p.h, b, &n, nil)
	return int(n), err
}

func (p pipeReadWriter) Write(b []byte) (int, error) {
	var total int
	for total < len(b) {
		var n uint32
		if err := windows.WriteFile(p.h, b[total:], &n, nil); err != nil {
			return total, err
		}
		total += int(n)
	}
	return total, nil
}
