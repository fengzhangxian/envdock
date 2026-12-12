//go:build darwin

package mcpbridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	darwinSolLocal     = 0
	darwinLocalPeerPID = 0x002
)

// Endpoint returns a per-data-root Unix domain socket path inside os.TempDir()
// that stays safely within macOS's 104-byte sun_path limit.
func Endpoint(root string) (string, error) {
	abs, err := filepath.Abs(strings.TrimSpace(root))
	if err != nil || abs == "" {
		return "", errors.New("invalid EnvDock data root")
	}
	sum := sha256.Sum256([]byte(abs))
	name := "envdock-" + hex.EncodeToString(sum[:8]) + ".sock"
	return filepath.Join(os.TempDir(), name), nil
}

// Serve accepts local MCP stdio proxy sessions over a current-user-only (0600)
// Unix domain socket until ctx is canceled.
func Serve(ctx context.Context, endpoint string, tools []Tool, call func(context.Context, string, json.RawMessage) (any, error)) error {
	if strings.TrimSpace(endpoint) == "" {
		return errors.New("empty MCP socket endpoint")
	}
	// Probe if an active server is already listening; otherwise clean stale socket.
	if conn, err := net.DialTimeout("unix", endpoint, 250*time.Millisecond); err == nil {
		_ = conn.Close()
		return errors.New("EnvDock MCP socket is already in use")
	}
	_ = os.Remove(endpoint)

	ln, err := net.Listen("unix", endpoint)
	if err != nil {
		return fmt.Errorf("listen MCP socket: %w", err)
	}
	if err := os.Chmod(endpoint, 0600); err != nil {
		_ = ln.Close()
		_ = os.Remove(endpoint)
		return fmt.Errorf("chmod MCP socket: %w", err)
	}
	defer func() {
		_ = ln.Close()
		_ = os.Remove(endpoint)
	}()

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	srv, err := newServer(tools, call)
	if err != nil {
		return err
	}
	sem := make(chan struct{}, maxConnections)
	var wg sync.WaitGroup

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			_ = conn.Close()
			wg.Wait()
			return nil
		}
		wg.Add(1)
		go func(c net.Conn) {
			defer wg.Done()
			defer func() { <-sem }()
			defer c.Close()

			peer := inspectUnixCaller(c)
			readFn := func(rctx context.Context, p []byte) (int, error) {
				if dl, ok := rctx.Deadline(); ok {
					_ = c.SetReadDeadline(dl)
				} else {
					_ = c.SetReadDeadline(time.Time{})
				}
				return c.Read(p)
			}
			writeFn := func(wctx context.Context, p []byte) error {
				if dl, ok := wctx.Deadline(); ok {
					_ = c.SetWriteDeadline(dl)
				} else {
					_ = c.SetWriteDeadline(time.Now().Add(writeTimeout))
				}
				for len(p) > 0 {
					n, err := c.Write(p)
					if err != nil {
						return err
					}
					p = p[n:]
				}
				return nil
			}
			srv.runWithPeer(ctx, peer, readFn, writeFn)
		}(conn)
	}

	wg.Wait()
	return nil
}

// Proxy connects one stdio session to the running macOS workbench Unix socket.
func Proxy(ctx context.Context, endpoint string, in io.Reader, out io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Stat(endpoint)
	if err != nil {
		return fmt.Errorf("EnvDock 工作台未运行或 MCP 通道未就绪：%w", err)
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && int(stat.Uid) != os.Getuid() {
		return errors.New("MCP socket is owned by a different macOS user")
	}

	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", endpoint)
	if err != nil {
		return fmt.Errorf("connect MCP socket: %w", err)
	}
	defer conn.Close()

	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()

	errCh := make(chan error, 2)
	go func() {
		_, e := io.Copy(conn, in)
		if uc, ok := conn.(*net.UnixConn); ok {
			_ = uc.CloseWrite()
		}
		errCh <- e
	}()
	go func() {
		_, e := io.Copy(out, conn)
		errCh <- e
	}()

	e1 := <-errCh
	_ = conn.Close()
	e2 := <-errCh
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if e1 != nil && !errors.Is(e1, net.ErrClosed) {
		return e1
	}
	if e2 != nil && !errors.Is(e2, net.ErrClosed) {
		return e2
	}
	return nil
}

type darwinProcEntry struct {
	name string
	ppid uint32
}

func inspectUnixCaller(conn net.Conn) Caller {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return Caller{}
	}
	rawConn, err := uc.SyscallConn()
	if err != nil {
		return Caller{}
	}
	var peerPID int
	var sockErr error
	_ = rawConn.Control(func(fd uintptr) {
		peerPID, sockErr = syscall.GetsockoptInt(int(fd), darwinSolLocal, darwinLocalPeerPID)
	})
	if sockErr != nil || peerPID <= 0 {
		return Caller{}
	}
	procs := snapshotDarwinProcesses()
	return resolveDarwinCaller(uint32(peerPID), procs)
}

func snapshotDarwinProcesses() map[uint32]darwinProcEntry {
	out, err := exec.Command("/bin/ps", "-axo", "pid=,ppid=,comm=").Output()
	if err != nil {
		return nil
	}
	procs := make(map[uint32]darwinProcEntry, 256)
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		pid, err1 := strconv.ParseUint(fields[0], 10, 32)
		ppid, err2 := strconv.ParseUint(fields[1], 10, 32)
		if err1 != nil || err2 != nil {
			continue
		}
		comm := filepath.Base(strings.Join(fields[2:], " "))
		procs[uint32(pid)] = darwinProcEntry{name: comm, ppid: uint32(ppid)}
	}
	return procs
}

func resolveDarwinCaller(clientPID uint32, procs map[uint32]darwinProcEntry) Caller {
	if clientPID == 0 {
		return Caller{}
	}
	isAnchor := func(lower string) bool {
		switch lower {
		case "", "launchd", "loginwindow", "windowserver", "kernel_task":
			return true
		default:
			return false
		}
	}
	isWrapper := func(lower string) bool {
		switch lower {
		case "envdock", "sh", "zsh", "bash":
			return true
		default:
			return false
		}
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
		if len(chain) > 0 && isAnchor(lower) {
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
		if !isWrapper(h.lower) {
			primaryIdx = i
			break
		}
	}
	primary := chain[primaryIdx]
	var meaningful []string
	for i := len(chain) - 1; i >= primaryIdx; i-- {
		if isWrapper(chain[i].lower) || isAnchor(chain[i].lower) {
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
