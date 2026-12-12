//go:build windows

package winsys

import (
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// DirWatchTarget describes a directory to monitor via Win32 ReadDirectoryChangesW.
// If Match is nil, any file change inside Dir triggers notifications.
type DirWatchTarget struct {
	Dir   string
	Match func(relName string) bool
}

// DirWatcher monitors one or more Windows directories using overlapped
// ReadDirectoryChangesW with debounced callbacks and leak-free shutdown.
type DirWatcher struct {
	stopEvent windows.Handle
	debounce  time.Duration
	onChange  func(changedPath string)

	mu        sync.Mutex
	closed    bool
	watched   int
	triggerCh chan string
	wg        sync.WaitGroup
}

const (
	dirWatchNotifyFilter = windows.FILE_NOTIFY_CHANGE_FILE_NAME |
		windows.FILE_NOTIFY_CHANGE_DIR_NAME |
		windows.FILE_NOTIFY_CHANGE_LAST_WRITE |
		windows.FILE_NOTIFY_CHANGE_SIZE
	dirWatchBufSize = 32 << 10
)

// StartDirWatcher starts overlapped Win32 directory watches on all existing target
// directories. Missing directories are skipped without error; WatchedCount() reports
// how many directories are actively watched.
func StartDirWatcher(targets []DirWatchTarget, debounce time.Duration, onChange func(changedPath string)) (*DirWatcher, error) {
	if debounce <= 0 {
		debounce = 1500 * time.Millisecond
	}
	stopEvent, err := windows.CreateEvent(nil, 1, 0, nil) // manual-reset event
	if err != nil {
		return nil, err
	}
	w := &DirWatcher{
		stopEvent: stopEvent,
		debounce:  debounce,
		onChange:  onChange,
		triggerCh: make(chan string, 32),
	}

	seen := make(map[string]bool, len(targets))
	type openTarget struct {
		dir    string
		handle windows.Handle
		match  func(string) bool
	}
	var opened []openTarget
	for _, t := range targets {
		clean := filepath.Clean(strings.TrimSpace(t.Dir))
		if clean == "" || !filepath.IsAbs(clean) {
			continue
		}
		key := strings.ToLower(clean)
		if seen[key] {
			continue
		}
		ptr, err := windows.UTF16PtrFromString(clean)
		if err != nil {
			continue
		}
		h, err := windows.CreateFile(
			ptr,
			windows.FILE_LIST_DIRECTORY,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
			nil,
			windows.OPEN_EXISTING,
			windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OVERLAPPED,
			0,
		)
		if err != nil || h == windows.InvalidHandle {
			continue
		}
		seen[key] = true
		opened = append(opened, openTarget{dir: clean, handle: h, match: t.Match})
	}

	w.watched = len(opened)
	if len(opened) == 0 {
		_ = windows.CloseHandle(stopEvent)
		w.stopEvent = 0
		w.closed = true
		return w, nil
	}

	// Debounce dispatcher goroutine.
	w.wg.Add(1)
	go w.dispatchLoop()

	for _, ot := range opened {
		w.wg.Add(1)
		go w.watchOne(ot.dir, ot.handle, ot.match)
	}
	return w, nil
}

// WatchedCount returns the number of active directory handles.
func (w *DirWatcher) WatchedCount() int {
	if w == nil {
		return 0
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.watched
}

// Close signals all directory watches to stop, cancels pending overlapped I/O,
// waits for goroutines to exit, and releases all Win32 handles.
func (w *DirWatcher) Close() {
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.closed = true
	stopEv := w.stopEvent
	w.mu.Unlock()

	if stopEv != 0 {
		_ = windows.SetEvent(stopEv)
	}
	w.mu.Lock()
	close(w.triggerCh)
	w.mu.Unlock()
	w.wg.Wait()
	if stopEv != 0 {
		_ = windows.CloseHandle(stopEv)
	}
}

func (w *DirWatcher) emit(changedPath string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	select {
	case w.triggerCh <- changedPath:
	default:
	}
}

func (w *DirWatcher) dispatchLoop() {
	defer w.wg.Done()
	var (
		timer   *time.Timer
		timerCh <-chan time.Time
		pending string
	)
	for {
		select {
		case p, ok := <-w.triggerCh:
			if !ok {
				if timer != nil {
					timer.Stop()
				}
				return
			}
			pending = p
			if timer == nil {
				timer = time.NewTimer(w.debounce)
				timerCh = timer.C
			} else {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(w.debounce)
			}
		case <-timerCh:
			timerCh = nil
			timer = nil
			changed := pending
			pending = ""
			w.mu.Lock()
			closed := w.closed
			w.mu.Unlock()
			if !closed && w.onChange != nil {
				w.onChange(changed)
			}
		}
	}
}

func (w *DirWatcher) watchOne(dir string, dirHandle windows.Handle, match func(string) bool) {
	defer w.wg.Done()
	defer windows.CloseHandle(dirHandle)

	ioEvent, err := windows.CreateEvent(nil, 1, 0, nil) // manual-reset event
	if err != nil {
		return
	}
	defer windows.CloseHandle(ioEvent)

	buf := make([]byte, dirWatchBufSize)
	waitHandles := []windows.Handle{ioEvent, w.stopEvent}

	for {
		_ = windows.ResetEvent(ioEvent)
		var ov windows.Overlapped
		ov.HEvent = ioEvent

		var bytesReturned uint32
		err := windows.ReadDirectoryChanges(
			dirHandle,
			&buf[0],
			uint32(len(buf)),
			false, // non-recursive: only monitor the exact target directory
			dirWatchNotifyFilter,
			&bytesReturned,
			&ov,
			0,
		)
		if err != nil && err != windows.ERROR_IO_PENDING {
			return
		}

		waitRes, waitErr := windows.WaitForMultipleObjects(waitHandles, false, windows.INFINITE)
		if waitErr != nil || waitRes != windows.WAIT_OBJECT_0 {
			// Stop signaled or wait failure: cancel overlapped I/O before freeing buf/ov!
			_ = windows.CancelIoEx(dirHandle, &ov)
			var ignored uint32
			_ = windows.GetOverlappedResult(dirHandle, &ov, &ignored, true)
			return
		}

		var n uint32
		if err := windows.GetOverlappedResult(dirHandle, &ov, &n, false); err != nil {
			if err == windows.ERROR_OPERATION_ABORTED {
				return
			}
			// Buffer overflow or transient notify gap: trigger a refresh conservatively.
			w.emit(dir)
			continue
		}

		if n == 0 {
			// Kernel notify buffer overflowed (many rapid changes); emit dir so caller syncs.
			w.emit(dir)
			continue
		}

		matched := parseFileNotifyBuffer(buf[:n], match)
		if matched != "" {
			w.emit(filepath.Join(dir, matched))
		}
	}
}

func parseFileNotifyBuffer(buf []byte, match func(string) bool) string {
	const headerSize = int(unsafe.Sizeof(windows.FileNotifyInformation{}))
	offset := 0
	for offset+headerSize <= len(buf) {
		info := (*windows.FileNotifyInformation)(unsafe.Pointer(&buf[offset]))
		nameLenBytes := int(info.FileNameLength)
		nameStart := offset + int(unsafe.Offsetof(info.FileName))
		if nameLenBytes > 0 && nameStart+nameLenBytes <= len(buf) {
			u16 := unsafe.Slice((*uint16)(unsafe.Pointer(&buf[nameStart])), nameLenBytes/2)
			name := syscall.UTF16ToString(u16)
			if match == nil || match(name) {
				return name
			}
		}
		if info.NextEntryOffset == 0 {
			break
		}
		offset += int(info.NextEntryOffset)
	}
	return ""
}
