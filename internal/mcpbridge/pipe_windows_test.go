package mcpbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func testServe(t *testing.T, tools []Tool, call func(context.Context, string, json.RawMessage) (any, error)) (string, context.CancelFunc, chan error) {
	t.Helper()
	endpoint, err := Endpoint(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, endpoint, tools, call) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err, ok := <-done:
			if ok && err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("server did not stop")
		}
	})
	// Connect and immediately close to ensure the Win32 listener is ready.
	// Disconnect-before-accept must also be handled without taking down Serve.
	deadline := time.After(5 * time.Second)
	for {
		h, err := testOpen(endpoint)
		if err == nil {
			windows.CloseHandle(h)
			return endpoint, cancel, done
		}
		if !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			done <- err
			t.Fatalf("server exited early: %v", err)
		case <-deadline:
			t.Fatal("server did not start")
		case <-time.After(time.Millisecond):
		}
	}
}

func testOpen(endpoint string) (windows.Handle, error) {
	name, err := localPipeName(endpoint)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(name, windows.FILE_READ_DATA|windows.FILE_WRITE_DATA|windows.READ_CONTROL, 0, nil, windows.OPEN_EXISTING, 0, 0)
}

const setup = `{"jsonrpc":"2.0","id":"init","method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
`

func TestMCPStdioThroughNamedPipe(t *testing.T) {
	t.Parallel()
	calls := make(chan string, 2)
	endpoint, _, _ := testServe(t, []Tool{{Name: "allowed", Timeout: 2 * time.Minute}}, func(ctx context.Context, name string, args json.RawMessage) (any, error) {
		if _, ok := ctx.Deadline(); !ok {
			return nil, errors.New("missing deadline")
		}
		calls <- name + ":" + string(args)
		if string(args) == "{}" {
			return nil, errors.New("sensitive backend detail")
		}
		return map[string]any{"ok": "value"}, nil
	})
	input := `{"jsonrpc":"2.0","id":0,"method":"tools/list"}
` + setup + `{"jsonrpc":"2.0","id":1,"method":"ping"}
{"jsonrpc":"2.0","id":2,"method":"tools/list"}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"allowed","arguments":{"x":1}}}
{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"unknown"}}
{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"allowed","arguments":[]}}
{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"allowed"}}
{"jsonrpc":"2.0","id":9223372036854775809,"method":"other"}
{bad json}
{"jsonrpc":"2.0","method":"tools/call","params":{"name":"allowed"}}
{"jsonrpc":"2.0","id":9,"method":"ping","params":[]}
{"jsonrpc":"2.0","id":8,"method":"ping","params":null}`
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var out bytes.Buffer
	if err := Proxy(ctx, endpoint, strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	var seen = make(map[string]response)
	for line := range strings.SplitSeq(strings.TrimSuffix(out.String(), "\n"), "\n") {
		var res response
		if err := json.Unmarshal([]byte(line), &res); err != nil || res.Version != "2.0" {
			t.Fatalf("invalid response %q: %v", line, err)
		}
		if _, ok := seen[string(res.ID)]; ok {
			t.Fatalf("duplicate response ID %s", res.ID)
		}
		seen[string(res.ID)] = res
	}
	for id, code := range map[string]int{"0": -32002, "4": -32602, "5": -32602, "9": -32602, "9223372036854775809": -32601, "null": -32700} {
		if res := seen[id]; res.Error == nil || res.Error.Code != code {
			t.Fatalf("id %s want %d, got %+v", id, code, res)
		}
	}
	for id, want := range map[string]string{
		`"init"`: `{"capabilities":{"tools":{}},"protocolVersion":"2025-11-25","serverInfo":{"name":"EnvDock","version":"1.0.0"}}`,
		"1":      `{}`,
		"2":      `{"tools":[{"inputSchema":{"type":"object"},"name":"allowed"}]}`,
		"3":      `{"content":[{"text":"{\"ok\":\"value\"}","type":"text"}]}`,
		"6":      `{"content":[{"text":"tool failed","type":"text"}],"isError":true}`,
		"8":      `{}`,
	} {
		got, _ := json.Marshal(seen[id].Result)
		if string(got) != want {
			t.Fatalf("id %s want %s, got %s", id, want, got)
		}
	}
	if len(seen) != 12 || len(calls) != 2 {
		t.Fatalf("got %d responses and %d calls", len(seen), len(calls))
	}
}

func TestMCPCallerIdentity(t *testing.T) {
	t.Parallel()
	t.Run("named pipe peer and clientInfo", func(t *testing.T) {
		gotCaller := make(chan Caller, 1)
		endpoint, _, _ := testServe(t, []Tool{{Name: "whoami"}}, func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
			gotCaller <- CallerFromContext(ctx)
			return map[string]any{"ok": true}, nil
		})
		input := `{"jsonrpc":"2.0","id":"init","method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"claude-code","version":"2.1.0"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"whoami","arguments":{}}}`
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var out bytes.Buffer
		if err := Proxy(ctx, endpoint, strings.NewReader(input), &out); err != nil {
			t.Fatal(err)
		}
		caller := <-gotCaller
		if caller.ClientName != "claude-code" || caller.ClientVersion != "2.1.0" {
			t.Fatalf("clientInfo = %q %q, want claude-code 2.1.0", caller.ClientName, caller.ClientVersion)
		}
		if caller.ProcessPID != uint32(os.Getpid()) {
			t.Fatalf("ProcessPID = %d, want %d", caller.ProcessPID, os.Getpid())
		}
		if caller.ProcessName == "" {
			t.Fatalf("ProcessName is empty")
		}
	})

	t.Run("resolveCallerFromTable skips wrappers and system anchors", func(t *testing.T) {
		procs := map[uint32]procEntry{
			100: {name: "explorer.exe", ppid: 4},
			200: {name: "antigravity.exe", ppid: 100},
			300: {name: "magpie.exe", ppid: 200},
			400: {name: "cmd.exe", ppid: 300},
			500: {name: "EnvDock.exe", ppid: 400},
		}
		got := resolveCallerFromTable(500, procs)
		if got.ProcessName != "magpie.exe" || got.ProcessPID != 300 {
			t.Fatalf("primary = %q (%d), want magpie.exe (300)", got.ProcessName, got.ProcessPID)
		}
		if got.ParentChain != "antigravity.exe → magpie.exe" {
			t.Fatalf("ParentChain = %q, want antigravity.exe → magpie.exe", got.ParentChain)
		}
	})
}

func TestShutdownAndCancellation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"notification", "proxy exit", "workbench exit"} {
		t.Run(mode, func(t *testing.T) {
			started, cancelled := make(chan struct{}), make(chan error, 1)
			endpoint, stopServer, serverDone := testServe(t, []Tool{{Name: "wait", Timeout: 2 * time.Minute}}, func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
				close(started)
				<-ctx.Done()
				cancelled <- ctx.Err()
				return nil, ctx.Err()
			})
			ctx, stopProxy := context.WithTimeout(t.Context(), 5*time.Second)
			defer stopProxy()
			in, tx := io.Pipe()
			defer in.Close()
			defer tx.Close()
			defer context.AfterFunc(ctx, func() { _ = in.CloseWithError(ctx.Err()) })()
			// Use OS file output so pipe I/O in Proxy cannot be held by the test.
			out, err := os.CreateTemp(t.TempDir(), "output")
			if err != nil {
				t.Fatal(err)
			}
			defer out.Close()
			proxyDone := make(chan error, 1)
			go func() { proxyDone <- Proxy(ctx, endpoint, in, out) }()
			if _, err := io.WriteString(tx, setup+`{"jsonrpc":"2.0","id":"wait","method":"tools/call","params":{"name":"wait"}}`+"\n"); err != nil {
				t.Fatal(err)
			}
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal("handler not started")
			}
			switch mode {
			case "notification":
				_, _ = io.WriteString(tx, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"wait"}}`+"\n")
			case "proxy exit":
				stopProxy()
			case "workbench exit":
				stopServer()
			}
			select {
			case err := <-cancelled:
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("handler was not cancelled")
			}
			if mode == "notification" {
				_ = tx.Close()
			}
			select {
			case err := <-proxyDone:
				if mode == "proxy exit" && !errors.Is(err, context.Canceled) || mode != "proxy exit" && err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("proxy did not exit")
			}
			if mode != "workbench exit" {
				select {
				case err := <-serverDone:
					serverDone <- err
					t.Fatalf("workbench stopped: %v", err)
				default:
				}
				return
			}
			select {
			case err := <-serverDone:
				serverDone <- err
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("workbench did not exit")
			}
		})
	}
}

func TestLocalPipeSecurityAndCapacity(t *testing.T) {
	t.Parallel()
	endpoint, _, _ := testServe(t, nil, nil)
	if _, err := localPipeName(`\\localhost\pipe\not-local`); err == nil {
		t.Fatal("accepted UNC endpoint")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := Serve(ctx, endpoint, nil, nil); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("duplicate pipe server: %v", err)
	}
	var handles []windows.Handle
	defer func() {
		for _, h := range handles {
			windows.CloseHandle(h)
		}
	}()
	const concurrentClients = 24
	for len(handles) < concurrentClients {
		h, err := testOpen(endpoint)
		if errors.Is(err, windows.ERROR_PIPE_BUSY) {
			// A listener worker may still be creating its replacement pipe instance.
			select {
			case <-ctx.Done():
				t.Fatalf("connect #%d: %v", len(handles)+1, err)
			case <-time.After(time.Millisecond):
				continue
			}
		}
		if err != nil {
			t.Fatalf("connect #%d: %v", len(handles)+1, err)
		}
		handles = append(handles, h)
	}
	if err := Serve(ctx, endpoint, nil, nil); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("duplicate pipe server under load: %v", err)
	}
	sd, err := windows.GetSecurityInfo(handles[0], windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	sid, err := userSID()
	if err != nil {
		t.Fatal(err)
	}
	owner, _, err := sd.Owner()
	if err != nil || !owner.Equals(sid) {
		t.Fatalf("wrong pipe owner: %v, %v", owner, err)
	}
	acl := sd.String()
	// Windows SDDL abbreviates the built-in Administrator SID (...-500) as "LA"
	// (e.g. GitHub Actions windows-latest runner), which already matched owner.Equals(sid) above.
	hasOwnerACE := strings.Contains(acl, ";;;"+sid.String()+")") ||
		(strings.HasSuffix(sid.String(), "-500") && strings.Contains(acl, ";;;LA)"))
	if !strings.Contains(acl, "D:P(") || strings.Count(acl, "(") != 1 || !hasOwnerACE {
		t.Fatalf("pipe DACL is not user-only: %s", acl)
	}
}

func TestProxyWaitsForBusyStartupOnly(t *testing.T) {
	t.Parallel()
	endpoint, err := Endpoint(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	name, err := localPipeName(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openProxyPipe(t.Context(), name); !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		t.Fatalf("missing pipe: %v", err)
	}
	create := func() windows.Handle {
		t.Helper()
		h, err := windows.CreateNamedPipe(name, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED,
			windows.PIPE_REJECT_REMOTE_CLIENTS, 2, 4096, 4096, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = windows.CloseHandle(h) })
		return h
	}
	create() // Serve has published only its first pipe instance.
	busy, err := testOpen(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(busy)
	if _, err := testOpen(endpoint); !errors.Is(err, windows.ERROR_PIPE_BUSY) {
		t.Fatalf("startup state is not busy: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	if _, err := openProxyPipe(ctx, name); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("busy connection did not honor caller deadline: %v", err)
	}
	if _, err := openProxyPipe(t.Context(), name); !errors.Is(err, windows.ERROR_PIPE_BUSY) {
		t.Fatalf("busy connection did not retain its bounded error: %v", err)
	}

	opened := make(chan error, 1)
	go func() {
		h, err := openProxyPipe(t.Context(), name)
		if err == nil {
			_ = windows.CloseHandle(h)
		}
		opened <- err
	}()
	// With only the first instance, there is no way to connect. Publishing
	// a second instance mirrors startup finishing under the proxy's wait.
	select {
	case err := <-opened:
		t.Fatalf("busy wait returned before the second instance: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	create()
	select {
	case err := <-opened:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("proxy did not connect after another instance became available")
	}
}

func TestFramesDoNotTruncate(t *testing.T) {
	t.Parallel()
	for _, size := range []int{4097, maxFrame - 1, maxFrame} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			line := strings.Repeat("x", size)
			out, err := readFrame(bufio.NewReader(strings.NewReader(line)))
			if size == maxFrame {
				if err == nil {
					t.Fatal("expected frame limit error")
				}
				return
			}
			if err != nil || string(out) != line+"\n" {
				t.Fatalf("frame missing bytes: length=%d error=%v", len(out), err)
			}
		})
	}
}

func TestUnlimitedConcurrentProxySessions(t *testing.T) {
	t.Parallel()
	endpoint, _, _ := testServe(t, []Tool{{Name: "echo"}}, func(_ context.Context, _ string, args json.RawMessage) (any, error) {
		return map[string]any{"echo": string(args)}, nil
	})

	const clients = 16
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	var ready sync.WaitGroup
	ready.Add(clients)
	release := make(chan struct{})
	errCh := make(chan error, clients)

	for i := range clients {
		go func(id int) {
			inR, inW := io.Pipe()
			outR, outW := io.Pipe()
			defer inR.Close()
			defer inW.Close()
			defer outR.Close()
			defer outW.Close()
			defer context.AfterFunc(ctx, func() {
				_ = inR.CloseWithError(ctx.Err())
				_ = outR.CloseWithError(ctx.Err())
			})()

			proxyDone := make(chan error, 1)
			go func() {
				err := Proxy(ctx, endpoint, inR, outW)
				_ = outW.Close()
				proxyDone <- err
			}()

			payload := setup + fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"client":%d}}}`+"\n", id)
			if _, err := io.WriteString(inW, payload); err != nil {
				ready.Done()
				errCh <- fmt.Errorf("client %d write: %w", id, err)
				return
			}

			rd := bufio.NewReader(outR)
			// Expect initialize response + tools/call response.
			for range 2 {
				line, err := rd.ReadString('\n')
				if err != nil {
					ready.Done()
					errCh <- fmt.Errorf("client %d read: %w", id, err)
					return
				}
				if !strings.Contains(line, `"jsonrpc":"2.0"`) {
					ready.Done()
					errCh <- fmt.Errorf("client %d unexpected response: %q", id, line)
					return
				}
			}

			// Hold every session open until all clients have succeeded simultaneously.
			ready.Done()
			select {
			case <-release:
			case <-ctx.Done():
			}
			_ = inW.Close()
			if err := <-proxyDone; err != nil {
				errCh <- fmt.Errorf("client %d proxy exit: %w", id, err)
				return
			}
			errCh <- nil
		}(i)
	}

	readyDone := make(chan struct{})
	go func() {
		ready.Wait()
		close(readyDone)
	}()
	select {
	case <-readyDone:
		close(release)
	case <-ctx.Done():
		close(release)
		t.Fatal("timed out waiting for all concurrent MCP sessions")
	}

	for range clients {
		if err := <-errCh; err != nil {
			t.Fatal(err)
		}
	}
}
