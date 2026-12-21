package mcpbridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	pipePrefix      = `\\.\pipe\`
	busyConnectWait = 250 * time.Millisecond
	acceptWorkers   = 4
)

var (
	kernel32                    = windows.NewLazySystemDLL("kernel32.dll")
	waitNamedPipe               = kernel32.NewProc("WaitNamedPipeW")
	getNamedPipeClientProcessID = kernel32.NewProc("GetNamedPipeClientProcessId")
)

type procEntry struct {
	name string
	ppid uint32
}

func isSystemAnchorProcess(lower string) bool {
	switch lower {
	case "", "explorer.exe", "services.exe", "svchost.exe", "wininit.exe",
		"winlogon.exe", "smss.exe", "csrss.exe", "lsass.exe", "system",
		"system idle process", "userinit.exe", "sihost.exe", "taskhostw.exe",
		"runtimebroker.exe", "wmiprvse.exe", "dllhost.exe":
		return true
	default:
		return false
	}
}

func isTransparentWrapperProcess(lower string) bool {
	switch lower {
	case "envdock.exe", "cmd.exe", "conhost.exe":
		return true
	default:
		return false
	}
}

func resolveCallerFromTable(clientPID uint32, procs map[uint32]procEntry) Caller {
	if clientPID == 0 {
		return Caller{}
	}
	type hop struct {
		pid   uint32
		name  string
		lower string
	}
	var chain []hop
	visited := make(map[uint32]bool, 8)
	cur := clientPID
	for len(chain) < 8 && cur != 0 && !visited[cur] {
		visited[cur] = true
		info, ok := procs[cur]
		if !ok {
			break
		}
		name := sanitizeMeta(info.name, 64)
		lower := strings.ToLower(name)
		if len(chain) > 0 && isSystemAnchorProcess(lower) {
			break
		}
		chain = append(chain, hop{pid: cur, name: name, lower: lower})
		cur = info.ppid
	}
	if len(chain) == 0 {
		return Caller{ProcessPID: clientPID}
	}
	primaryIdx := 0
	for i, h := range chain {
		if !isTransparentWrapperProcess(h.lower) {
			primaryIdx = i
			break
		}
	}
	primary := chain[primaryIdx]
	var meaningful []string
	for i := len(chain) - 1; i >= primaryIdx; i-- {
		if isTransparentWrapperProcess(chain[i].lower) || isSystemAnchorProcess(chain[i].lower) {
			continue
		}
		if len(meaningful) > 0 && strings.EqualFold(meaningful[len(meaningful)-1], chain[i].name) {
			continue
		}
		meaningful = append(meaningful, chain[i].name)
	}
	if len(meaningful) > 3 {
		meaningful = meaningful[len(meaningful)-3:]
	}
	parentChain := ""
	if len(meaningful) >= 2 {
		parentChain = sanitizeMeta(strings.Join(meaningful, " → "), 120)
	}
	return Caller{
		ProcessName: primary.name,
		ProcessPID:  primary.pid,
		ParentChain: parentChain,
	}
}

func snapshotProcesses() map[uint32]procEntry {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snap)
	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	if err := windows.Process32First(snap, &pe); err != nil {
		return nil
	}
	procs := make(map[uint32]procEntry, 256)
	for {
		procs[pe.ProcessID] = procEntry{
			name: windows.UTF16ToString(pe.ExeFile[:]),
			ppid: pe.ParentProcessID,
		}
		if err := windows.Process32Next(snap, &pe); err != nil {
			break
		}
	}
	return procs
}

func inspectPipeCaller(h windows.Handle) Caller {
	var pid uint32
	ok, _, _ := getNamedPipeClientProcessID.Call(uintptr(h), uintptr(unsafe.Pointer(&pid)))
	if ok == 0 || pid == 0 {
		return Caller{}
	}
	return resolveCallerFromTable(pid, snapshotProcesses())
}

func userSID() (*windows.SID, error) {
	token, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("read MCP process user SID: %w", err)
	}
	return token.User.Sid, nil
}

// Endpoint derives the pipe name shared by the workbench and the mcp command
// for the same root directory and Windows account. It does not open the root.
func Endpoint(root string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", errors.New("MCP root is required")
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve MCP root: %w", err)
	}
	sid, err := userSID()
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(sid.String() + "\x00" + strings.ToLower(absolute)))
	return fmt.Sprintf(`%sEnvDock-MCP-%x`, pipePrefix, digest), nil
}

func localPipeName(endpoint string) (*uint16, error) {
	name, ok := strings.CutPrefix(endpoint, pipePrefix)
	if !ok || name == "" || strings.ContainsAny(name, `\/:`) {
		return nil, errors.New("MCP endpoint must be a local Windows named pipe")
	}
	return windows.UTF16PtrFromString(endpoint)
}

// Serve owns the pipe until ctx is cancelled, then disconnects all proxies and
// returns nil. Tool handlers may run concurrently and must honor their ctx.
// String results become MCP text; other return values become JSON in MCP text.
func Serve(ctx context.Context, endpoint string, tools []Tool, call func(context.Context, string, json.RawMessage) (any, error)) error {
	if ctx.Err() != nil {
		return nil
	}
	name, err := localPipeName(endpoint)
	if err != nil {
		return err
	}
	s, err := newServer(tools, call)
	if err != nil {
		return err
	}
	sid, err := userSID()
	if err != nil {
		return err
	}
	// A protected DACL with only the process user (no administrator group,
	// service account, or Everyone grants). The owner is checked by Proxy. The
	// medium mandatory label lets a same-user MCP client that runs without
	// elevation write to the pipe served by the elevated workbench.
	pipeAccess := windows.FILE_GENERIC_READ | windows.FILE_GENERIC_WRITE
	sddl := fmt.Sprintf("O:%sD:P(A;;0x%x;;;%s)S:(ML;;NW;;;ME)", sid, pipeAccess, sid)
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return fmt.Errorf("build MCP pipe security: %w", err)
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: descriptor}
	sa.Length = uint32(unsafe.Sizeof(sa))
	// Create a small pool of concurrent listener instances and spawn a fresh
	// pipe instance on demand for every accepted client (PIPE_UNLIMITED_INSTANCES).
	// The first instance flag fails closed if the name is already served or squatted.
	createPipe := func(first bool) (windows.Handle, error) {
		mode := uint32(windows.PIPE_ACCESS_DUPLEX | windows.FILE_FLAG_OVERLAPPED)
		if first {
			mode |= windows.FILE_FLAG_FIRST_PIPE_INSTANCE
		}
		return windows.CreateNamedPipe(name, mode, windows.PIPE_REJECT_REMOTE_CLIENTS, windows.PIPE_UNLIMITED_INSTANCES, 4096, 4096, 0, &sa)
	}
	handles := make([]windows.Handle, 0, acceptWorkers)
	for i := 0; i < acceptWorkers; i++ {
		h, err := createPipe(i == 0)
		if err != nil {
			for _, handle := range handles {
				_ = windows.CloseHandle(handle)
			}
			return fmt.Errorf("create MCP pipe: %w", err)
		}
		handles = append(handles, h)
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var wg sync.WaitGroup
	failures := make(chan error, acceptWorkers)
	for _, h := range handles {
		wg.Add(1)
		go func(listener windows.Handle) {
			defer wg.Done()
			if err := s.acceptLoop(ctx, listener, createPipe, &wg); err != nil && ctx.Err() == nil {
				failures <- err
				stop()
			}
		}(h)
	}
	wg.Wait()
	select {
	case err := <-failures:
		return err
	default:
		return nil
	}
}

func (s *server) acceptLoop(ctx context.Context, h windows.Handle, createPipe func(first bool) (windows.Handle, error), wg *sync.WaitGroup) error {
	defer func() {
		if h != windows.InvalidHandle {
			_ = windows.CloseHandle(h)
		}
	}()
	for ctx.Err() == nil {
		_, err := pipeIO(ctx, h, func(o *windows.Overlapped, _ *uint32) error { return windows.ConnectNamedPipe(h, o) })
		switch {
		case ctx.Err() != nil:
			return nil
		case errors.Is(err, windows.ERROR_NO_DATA):
			// A client opened and closed before ConnectNamedPipe ran.
			if err := windows.DisconnectNamedPipe(h); err != nil && !errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) {
				return fmt.Errorf("disconnect MCP pipe: %w", err)
			}
		case err == nil || errors.Is(err, windows.ERROR_PIPE_CONNECTED):
			if ctx.Err() != nil {
				_ = windows.DisconnectNamedPipe(h)
				return nil
			}
			// Create the replacement listener while h is still open so the pipe
			// name always keeps at least one open handle against squatting.
			next, createErr := createPipe(false)
			if createErr != nil {
				_ = windows.DisconnectNamedPipe(h)
				return fmt.Errorf("create MCP pipe: %w", createErr)
			}
			conn := h
			h = next
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.serveConn(ctx, conn)
			}()
		default:
			return fmt.Errorf("accept MCP pipe: %w", err)
		}
	}
	return nil
}

func (s *server) serveConn(ctx context.Context, h windows.Handle) {
	defer windows.CloseHandle(h)
	p := pipe{h}
	peer := inspectPipeCaller(h)
	if s.runWithPeer(ctx, peer, p.read, p.write) {
		// DisconnectNamedPipe discards unread output. On orderly EOF,
		// wait until the proxy consumes the EOF marker and closes.
		wait, cancel := context.WithTimeout(ctx, writeTimeout)
		var b [1]byte
		_, _ = p.read(wait, b[:])
		cancel()
	}
	_ = windows.DisconnectNamedPipe(h)
}

// Proxy connects one stdio session to an already running workbench. Streams
// are borrowed, not closed; the command should exit on return to unblock any
// pending stdin or stdout operation not cancellable through the io interfaces.
func Proxy(ctx context.Context, endpoint string, in io.Reader, out io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	name, err := localPipeName(endpoint)
	if err != nil {
		return err
	}
	sid, err := userSID()
	if err != nil {
		return err
	}
	h, err := openProxyPipe(ctx, name)
	if err != nil {
		return fmt.Errorf("connect MCP pipe: %w", err)
	}
	defer windows.CloseHandle(h)
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("check MCP pipe owner: %w", err)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return fmt.Errorf("read MCP pipe owner: %w", err)
	}
	if owner == nil || !owner.Equals(sid) {
		return errors.New("MCP pipe is owned by a different Windows user")
	}

	ctx, stop := context.WithCancel(ctx)
	defer stop()
	p := pipe{h}
	fromStdin := make(chan error, 1)
	toStdout := make(chan error, 1)
	// A gate protects pipe operations from a late stdin/stdout goroutine using
	// a closed (potentially recycled) handle. It never covers external I/O.
	var pipeGate sync.RWMutex
	defer func() {
		stop()
		pipeGate.Lock()
		pipeGate.Unlock()
	}()
	read := func(b []byte) (int, error) {
		pipeGate.RLock()
		defer pipeGate.RUnlock()
		return p.read(ctx, b)
	}
	write := func(b []byte) error {
		pipeGate.RLock()
		defer pipeGate.RUnlock()
		return p.write(ctx, b)
	}
	go func() { fromStdin <- relay(in, write, func() error { return write(eofFrame) }) }()
	go func() { toStdout <- relay(readerFunc(read), func(b []byte) error { return writeFrame(out, b) }, nil) }()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-fromStdin:
			if err != nil && !isPipeClosed(err) {
				return err
			}
			fromStdin = nil // stdin EOF: continue draining the server's responses
		case err := <-toStdout:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
	}
}

func openProxyPipe(ctx context.Context, name *uint16) (windows.Handle, error) {
	// Specific rights only: GENERIC_WRITE would include FILE_APPEND_DATA,
	// which is FILE_CREATE_PIPE_INSTANCE on a named pipe. The server cannot
	// impersonate this client, even if a same-user process owns the pipe.
	access := uint32(windows.FILE_READ_DATA | windows.FILE_WRITE_DATA | windows.READ_CONTROL | windows.SYNCHRONIZE)
	flags := uint32(windows.FILE_FLAG_OVERLAPPED | windows.SECURITY_SQOS_PRESENT | windows.SECURITY_ANONYMOUS)
	open := func() (windows.Handle, error) {
		return windows.CreateFile(name, access, 0, nil, windows.OPEN_EXISTING, flags, 0)
	}
	if err := ctx.Err(); err != nil {
		return windows.InvalidHandle, err
	}
	h, err := open()
	if !errors.Is(err, windows.ERROR_PIPE_BUSY) {
		return h, err
	}

	// Startup between the first and remaining pipe instances, and reuse
	// between DisconnectNamedPipe and ConnectNamedPipe, can both be briefly
	// busy. Wait only after observing that state; a missing pipe or rejected
	// user is not retried. Short native waits keep cancellation responsive.
	deadline := time.Now().Add(busyConnectWait)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	for {
		if err := ctx.Err(); err != nil {
			return windows.InvalidHandle, err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			if d, ok := ctx.Deadline(); ok && !time.Now().Before(d) {
				return windows.InvalidHandle, context.DeadlineExceeded
			}
			return windows.InvalidHandle, windows.ERROR_PIPE_BUSY
		}
		wait := uintptr(max(1, min(20, remaining.Milliseconds())))
		ok, _, err := waitNamedPipe.Call(uintptr(unsafe.Pointer(name)), wait)
		runtime.KeepAlive(name)
		if err := ctx.Err(); err != nil {
			return windows.InvalidHandle, err
		}
		if ok == 0 {
			if !errors.Is(err, windows.ERROR_SEM_TIMEOUT) {
				return windows.InvalidHandle, err
			}
			continue
		}
		if time.Until(deadline) <= 0 {
			continue
		}
		h, err = open()
		if !errors.Is(err, windows.ERROR_PIPE_BUSY) {
			return h, err
		}
	}
}

// relay copies complete, bounded lines and never emits the private EOF frame
// to stdout. Empty input lines are skipped rather than forwarded as EOF.
func relay(r io.Reader, write func([]byte) error, eof func() error) error {
	rd := newFrameReader(r)
	for {
		b, err := readFrame(rd)
		if err == io.EOF {
			if eof != nil {
				return eof()
			}
			return nil
		}
		if err != nil {
			return err
		}
		if len(bytes.TrimSpace(b)) == 0 {
			if eof == nil {
				return nil
			}
			continue
		}
		if err := write(b); err != nil {
			return err
		}
	}
}

type pipe struct{ h windows.Handle }

func (p pipe) read(ctx context.Context, b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	// Windows keeps the buffer pointer until the overlapped operation ends.
	var pin runtime.Pinner
	pin.Pin(&b[0])
	defer pin.Unpin()
	n, err := pipeIO(ctx, p.h, func(o *windows.Overlapped, n *uint32) error { return windows.ReadFile(p.h, b, n, o) })
	if isPipeClosed(err) {
		return n, io.EOF
	}
	return n, err
}

func (p pipe) write(ctx context.Context, b []byte) error {
	if len(b) == 0 {
		return nil
	}
	var pin runtime.Pinner
	pin.Pin(&b[0])
	defer pin.Unpin()
	n, err := pipeIO(ctx, p.h, func(o *windows.Overlapped, n *uint32) error { return windows.WriteFile(p.h, b, n, o) })
	if err == nil && n != len(b) {
		return io.ErrShortWrite
	}
	return err
}

func isPipeClosed(err error) bool {
	return errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_NO_DATA) || errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED)
}

// pipeIO drains the overlapped operation before returning, including after
// cancellation, so the OS can no longer access its event or data buffer.
func pipeIO(ctx context.Context, h windows.Handle, start func(*windows.Overlapped, *uint32) error) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(event)
	o := windows.Overlapped{HEvent: event}
	var pin runtime.Pinner
	pin.Pin(&o)
	defer pin.Unpin()
	var n uint32
	if err := start(&o, &n); !errors.Is(err, windows.ERROR_IO_PENDING) {
		return int(n), err
	}
	cancelled := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = windows.CancelIoEx(h, &o)
		close(cancelled)
	})
	err = windows.GetOverlappedResult(h, &o, &n, true)
	if !stop() {
		<-cancelled
	}
	if err != nil && ctx.Err() != nil {
		return int(n), ctx.Err()
	}
	return int(n), err
}
