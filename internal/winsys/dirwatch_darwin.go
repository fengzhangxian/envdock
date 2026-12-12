//go:build darwin

package winsys

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// DirWatchTarget describes a directory to monitor via macOS kqueue (EVFILT_VNODE).
type DirWatchTarget struct {
	Dir   string
	Match func(relName string) bool
}

// DirWatcher monitors one or more macOS directories using native kqueue EVFILT_VNODE
// with debounced callbacks and clean zero-leak shutdown.
type DirWatcher struct {
	kq        int
	wakeR     int
	wakeW     int
	debounce  time.Duration
	onChange  func(changedPath string)
	mu        sync.Mutex
	closed    bool
	watched   int
	fds       []int
	fdToDir   map[int]string
	triggerCh chan string
	wg        sync.WaitGroup
}

const darwinVnodeFlags = syscall.NOTE_WRITE | syscall.NOTE_EXTEND | syscall.NOTE_ATTRIB | syscall.NOTE_RENAME | syscall.NOTE_DELETE

// StartDirWatcher opens native macOS kqueue vnode watches on all existing target directories.
func StartDirWatcher(targets []DirWatchTarget, debounce time.Duration, onChange func(changedPath string)) (*DirWatcher, error) {
	if debounce <= 0 {
		debounce = 1500 * time.Millisecond
	}
	kq, err := syscall.Kqueue()
	if err != nil {
		return nil, err
	}
	var pipeFDs [2]int
	if err := syscall.Pipe(pipeFDs[:]); err != nil {
		_ = syscall.Close(kq)
		return nil, err
	}

	w := &DirWatcher{
		kq:        kq,
		wakeR:     pipeFDs[0],
		wakeW:     pipeFDs[1],
		debounce:  debounce,
		onChange:  onChange,
		fdToDir:   make(map[int]string),
		triggerCh: make(chan string, 32),
	}

	changes := make([]syscall.Kevent_t, 0, len(targets)+1)
	changes = append(changes, syscall.Kevent_t{
		Ident:  uint64(w.wakeR),
		Filter: syscall.EVFILT_READ,
		Flags:  syscall.EV_ADD | syscall.EV_ENABLE,
	})

	seen := make(map[string]bool, len(targets))
	for _, t := range targets {
		clean := filepath.Clean(strings.TrimSpace(t.Dir))
		if clean == "" || !filepath.IsAbs(clean) {
			continue
		}
		key := strings.ToLower(clean)
		if seen[key] {
			continue
		}
		info, err := os.Stat(clean)
		if err != nil || !info.IsDir() {
			continue
		}
		fd, err := syscall.Open(clean, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
		if err != nil {
			continue
		}
		seen[key] = true
		w.fds = append(w.fds, fd)
		w.fdToDir[fd] = clean
		changes = append(changes, syscall.Kevent_t{
			Ident:  uint64(fd),
			Filter: syscall.EVFILT_VNODE,
			Flags:  syscall.EV_ADD | syscall.EV_ENABLE | syscall.EV_CLEAR,
			Fflags: darwinVnodeFlags,
		})
	}

	w.watched = len(w.fds)
	if w.watched == 0 {
		_ = syscall.Close(w.wakeR)
		_ = syscall.Close(w.wakeW)
		_ = syscall.Close(w.kq)
		w.closed = true
		return w, nil
	}

	if _, err := syscall.Kevent(w.kq, changes, nil, nil); err != nil {
		for _, fd := range w.fds {
			_ = syscall.Close(fd)
		}
		_ = syscall.Close(w.wakeR)
		_ = syscall.Close(w.wakeW)
		_ = syscall.Close(w.kq)
		return nil, err
	}

	w.wg.Add(2)
	go w.dispatchLoop()
	go w.pollLoop()
	return w, nil
}

// WatchedCount returns the number of active directory descriptors.
func (w *DirWatcher) WatchedCount() int {
	if w == nil {
		return 0
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.watched
}

// Close signals the kqueue loop to exit and releases all file descriptors.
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
	_, _ = syscall.Write(w.wakeW, []byte{1})
	close(w.triggerCh)
	w.mu.Unlock()

	w.wg.Wait()
	for _, fd := range w.fds {
		_ = syscall.Close(fd)
	}
	_ = syscall.Close(w.wakeR)
	_ = syscall.Close(w.wakeW)
	_ = syscall.Close(w.kq)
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

func (w *DirWatcher) pollLoop() {
	defer w.wg.Done()
	events := make([]syscall.Kevent_t, 32)
	for {
		n, err := syscall.Kevent(w.kq, nil, events, nil)
		if err != nil {
			if err == syscall.EINTR {
				continue
			}
			return
		}
		for i := 0; i < n; i++ {
			ev := events[i]
			if int(ev.Ident) == w.wakeR {
				return
			}
			if dir, ok := w.fdToDir[int(ev.Ident)]; ok {
				w.emit(dir)
			}
		}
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
