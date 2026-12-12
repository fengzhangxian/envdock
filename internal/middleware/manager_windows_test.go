package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/windows"
)

func fixtureInstance(t *testing.T) Instance {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return Instance{ID: "fixture", Mode: ModeExecutable, Executable: exe, Args: []string{"-test.run=^TestMiddlewareFixture$", "--", "parent"}}
}

func TestRegistrationAndBatchGuards(t *testing.T) {
	ctx := context.Background()
	m := New()
	i := fixtureInstance(t)
	if s, err := m.Status(ctx, i); err != nil || s.State != "unmanaged" {
		t.Fatalf("unregistered executable status: %+v, %v", s, err)
	}
	if _, err := m.Control(ctx, Instance{ID: "not-registered", Mode: ModeService, Service: "AnyName"}, "stop"); !errors.Is(err, ErrNotRegistered) {
		t.Fatalf("unregistered service stop error: %v", err)
	}
	if _, err := m.Register(ctx, Instance{Mode: ModeExecutable, Executable: "relative.exe"}); err == nil {
		t.Fatal("registered a relative path")
	}
	registered, err := m.Register(ctx, i)
	if err != nil {
		t.Fatal(err)
	}
	registered.Args[0] = "wrong"
	if _, err := m.Control(ctx, registered, "stop"); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed target error: %v", err)
	}
	duplicate := i
	duplicate.ID = "duplicate"
	if _, err := m.Register(ctx, duplicate); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate target error: %v", err)
	}
	results := m.ControlBatch(ctx, []Instance{registered, i}, "stop")
	if len(results) != 2 || results[0].Error == "" || results[1].Error != "" || results[1].Status.State != "stopped" {
		t.Fatalf("batch results: %+v", results)
	}
	if err := m.Unregister(ctx, i.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Control(ctx, i, "start"); !errors.Is(err, ErrNotRegistered) {
		t.Fatalf("unregistered start error: %v", err)
	}
}

// A status probe that arrives while a control or edit holds the registration
// lock must report "unknown" at once instead of waiting for the whole launch.
func TestStatusDoesNotWaitForRegistrationLock(t *testing.T) {
	m := New()
	i, err := m.Register(context.Background(), fixtureInstance(t))
	if err != nil {
		t.Fatal(err)
	}
	e := m.lookup(i.ID)
	if e == nil {
		t.Fatal("registration missing")
	}
	e.mu.Lock()
	started := time.Now()
	s, err := m.Status(context.Background(), i)
	elapsed := time.Since(started)
	e.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if s.State != "unknown" || s.Health != "unknown" {
		t.Fatalf("status during control = %+v, want unknown", s)
	}
	if elapsed > time.Second {
		t.Fatalf("status waited %v for the registration lock", elapsed)
	}
}

func TestControlOwnsProcessTreeAndProbe(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	unrelated, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer unrelated.Close()

	m := New()
	i, err := m.Register(ctx, fixtureInstance(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := m.Control(context.Background(), i, "stop"); err != nil {
			t.Errorf("stop fixture during cleanup: %v", err)
		}
	})
	startedAt := time.Now()
	s, err := m.Control(ctx, i, "start")
	if err != nil || !s.Running || !s.Owned || s.PID == 0 || s.Health != "reachable" {
		t.Fatalf("start status: %+v, %v", s, err)
	}
	if elapsed := time.Since(startedAt); elapsed < fixtureListenerDelay {
		t.Fatalf("start returned before listener delay: %s", elapsed)
	}
	firstPID := s.PID
	verifyOwnedListener(t, s, unrelated.Addr().(*net.TCPAddr).Port)
	changed := i
	changed.Args = append(append([]string{}, i.Args...), "different")
	if _, err := m.Update(ctx, changed); err == nil {
		t.Fatal("changed launch arguments for an active owned job")
	}
	metadata := i
	metadata.Name = "renamed fixture"
	if updated, err := m.Update(ctx, metadata); err != nil || updated.Name != metadata.Name {
		t.Fatalf("update metadata for active job: %+v, %v", updated, err)
	}
	if again, err := m.Control(ctx, i, "start"); err != nil || again.PID != firstPID || again.Health != "reachable" {
		t.Fatalf("idempotent start: %+v, %v", again, err)
	}
	results := m.ProbeBatch(ctx, []Instance{i, i})
	if results[0].Error != "" || results[1].Error != "" || results[1].Status.Health != "reachable" {
		t.Fatalf("batch probe: %+v", results)
	}
	verifyOwnedListener(t, results[0].Status, unrelated.Addr().(*net.TCPAddr).Port)
	if err := m.Unregister(ctx, i.ID); err == nil {
		t.Fatal("unregistered a running owned job")
	}
	startedAt = time.Now()
	rs := m.ControlBatch(ctx, []Instance{i}, "restart")
	s = rs[0].Status
	if rs[0].Error != "" || !s.Running || s.PID == 0 || s.PID == firstPID || s.Health != "reachable" {
		t.Fatalf("restart result: %+v", rs[0])
	}
	if elapsed := time.Since(startedAt); elapsed < fixtureListenerDelay {
		t.Fatalf("restart returned before listener delay: %s", elapsed)
	}
	verifyOwnedListener(t, s, unrelated.Addr().(*net.TCPAddr).Port)
	s, err = m.Control(ctx, i, "stop")
	if err != nil || s.Running || s.Owned || s.State != "stopped" || len(s.Listeners) != 0 {
		t.Fatalf("stop status: %+v, %v", s, err)
	}
	c, err := (&net.Dialer{}).DialContext(ctx, "tcp4", unrelated.Addr().String())
	if err != nil {
		t.Fatalf("unrelated listener was affected: %v", err)
	}
	c.Close()
	if _, err := m.Update(ctx, changed); err != nil {
		t.Fatalf("update stopped executable: %v", err)
	}
	if _, err := m.Control(ctx, i, "stop"); !errors.Is(err, ErrConflict) {
		t.Fatalf("old launch parameters remained authorized: %v", err)
	}
	if _, err := m.Control(ctx, changed, "stop"); err != nil {
		t.Fatalf("changed launch parameters not authorized: %v", err)
	}
	i = changed
}

const fixtureListenerDelay = 400 * time.Millisecond

// A real local wrapper process starts a worker that owns the TCP socket.
// Service identity is injected because the SCM is intentionally untouched.
func TestExclusiveServiceWrapperAttribution(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	unrelated, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer unrelated.Close()

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var job processJob
	if err := job.start(ctx, Instance{
		Mode: ModeExecutable, Executable: exe, WorkDir: filepath.Dir(exe),
		Args: []string{"-test.run=^TestMiddlewareFixture$", "--", "service-parent"},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = job.stop(context.Background()) })
	root := job.rootPID
	own := uint32(os.Getpid())
	queries := map[string]uint32{"fixture-svc": root, "fixture-self": own}
	query := func(_ context.Context, name string) (windows.SERVICE_STATUS_PROCESS, error) {
		pid, ok := queries[name]
		if !ok {
			return windows.SERVICE_STATUS_PROCESS{}, fmt.Errorf("unknown fixture service %q", name)
		}
		return windows.SERVICE_STATUS_PROCESS{
			ServiceType:  windows.SERVICE_WIN32_OWN_PROCESS,
			CurrentState: windows.SERVICE_RUNNING,
			ProcessId:    pid,
		}, nil
	}

	var status Status
	deadline := time.Now().Add(10 * time.Second)
	for {
		out := []BatchResult{{Status: Status{ID: "svc", State: "running", Running: true, PID: root, Health: "notProbed"}}}
		_ = sampleListeners(ctx, out, []listenerIdentity{{pids: []uint32{root}, service: "fixture-svc"}}, query, true)
		status = out[0].Status
		if status.Health == "reachable" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("wrapper child listener was not attributed: %+v", status)
		}
		time.Sleep(100 * time.Millisecond)
	}
	descendant := false
	for _, l := range status.Listeners {
		if l.Port == unrelated.Addr().(*net.TCPAddr).Port || l.PID == own {
			t.Fatalf("attributed an unrelated listener: %+v", l)
		}
		if l.Protocol == "tcp" && l.PID != root {
			descendant = true
		}
	}
	if !descendant || !status.Running || status.PID != root {
		t.Fatalf("expected the wrapper child listener: %+v", status)
	}

	e := registration{instance: Instance{ID: "svc", Mode: ModeService, Service: "fixture-svc"}}
	ready, err := e.waitReady(ctx, query)
	if err != nil || !ready.Running || ready.PID != root || ready.Health != "reachable" {
		t.Fatalf("startup readiness through the wrapper: %+v, %v", ready, err)
	}

	calls := 0
	sample := newServiceListenerSample(query)
	out := []BatchResult{{Status: Status{ID: "a"}}, {Status: Status{ID: "b"}}}
	sample.collect(ctx, out, []listenerIdentity{
		{pids: []uint32{root}, service: "fixture-svc"},
		{pids: []uint32{own}, service: "fixture-self"},
	}, func(ctx context.Context) (processSnapshot, error) {
		calls++
		return snapshotProcesses(ctx)
	}, openProcessIdentity)
	sample.close()
	if calls != 1 {
		t.Fatalf("read %d process snapshots for one batch", calls)
	}

	if err := job.stop(ctx); err != nil {
		t.Fatal(err)
	}
	var stale []BatchResult
	staleDeadline := time.Now().Add(3 * time.Second)
	for {
		stale = []BatchResult{{Status: Status{ID: "svc", State: "running", Running: true, PID: root, Health: "notProbed"}}}
		_ = sampleListeners(ctx, stale, []listenerIdentity{{pids: []uint32{root}, service: "fixture-svc"}}, query, false)
		if len(stale[0].Status.Listeners) == 0 && stale[0].Status.ListenerError != "" && stale[0].Status.Health != "reachable" {
			break
		}
		if time.Now().After(staleDeadline) {
			t.Fatalf("stale wrapper PID was attributed: %+v", stale[0].Status)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func verifyOwnedListener(t *testing.T, s Status, unrelatedPort int) {
	t.Helper()
	found := false
	for _, l := range s.Listeners {
		if l.Port == unrelatedPort || l.PID == uint32(os.Getpid()) {
			t.Fatalf("attributed unrelated listener: %+v", l)
		}
		if l.Protocol == "tcp" && l.PID != s.PID {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing owned child TCP listener: %+v", s)
	}
}

func TestControlBatchReadinessTimeoutPreservesRunningState(t *testing.T) {
	m := New()
	i := fixtureInstance(t)
	i.Args[len(i.Args)-1] = "no-listener"
	var err error
	i, err = m.Register(context.Background(), i)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.Control(context.Background(), i, "stop") })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	results := m.ControlBatch(ctx, []Instance{i}, "start")
	r := results[0]
	if !strings.Contains(r.Error, ErrNotReady.Error()) || !strings.Contains(r.Error, "未确认 TCP 就绪") ||
		!strings.Contains(r.Error, "未发现可归属的 TCP 监听") || !r.Status.Running || !r.Status.Owned ||
		r.Status.State != "running" || r.Status.PID == 0 || r.Status.Health == "reachable" {
		t.Fatalf("readiness timeout should retain actual running state: %+v", r)
	}
	s, err := m.Status(context.Background(), i)
	if err != nil || s.PID != r.Status.PID || !s.Running {
		t.Fatalf("timed-out launch did not remain running: %+v, %v", s, err)
	}
	stopped, err := m.Control(context.Background(), i, "stop")
	if err != nil || stopped.State != "stopped" || stopped.Running || stopped.PID != 0 {
		t.Fatalf("stop should confirm the real stopped state: %+v, %v", stopped, err)
	}
}

func TestControlSerializesStopWithReadiness(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	m := New()
	i, err := m.Register(ctx, fixtureInstance(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.Control(context.Background(), i, "stop") })
	result := make(chan error, 1)
	go func() {
		s, err := m.Control(ctx, i, "start")
		if err == nil && s.Health != "reachable" {
			err = errors.New("start did not report reachable")
		}
		result <- err
	}()
	e := m.lookup(i.ID)
	for e.mu.TryLock() {
		e.mu.Unlock()
		select {
		case err := <-result:
			t.Fatalf("start returned before contention was observed: %v", err)
		default:
		}
		if err := waitTransition(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if s, err := m.Control(ctx, i, "stop"); err != nil || s.State != "stopped" {
		t.Fatalf("queued stop: %+v, %v", s, err)
	}
	if err := <-result; err != nil {
		t.Fatalf("queued stop interrupted startup readiness: %v", err)
	}
}

func TestMergeBatchListenersUsesOneSystemSnapshot(t *testing.T) {
	out := []BatchResult{{Status: initialStatus("a")}, {Status: initialStatus("b")}, {Status: initialStatus("c")}}
	owners := map[uint32][]int{100: {0, 2}, 200: {1}, 300: {0}}
	a := Listener{Protocol: "tcp", Port: 3306, PID: 100}
	b := Listener{Protocol: "tcp", Port: 6379, PID: 200}
	c := Listener{Protocol: "udp", Port: 3000, PID: 300}
	calls := 0
	mergeBatchListeners(context.Background(), out, owners, func(_ context.Context, pids []uint32) ([]Listener, error) {
		calls++
		if len(pids) != 3 {
			t.Fatalf("expected all PIDs in one snapshot, got %v", pids)
		}
		return []Listener{a, b, c}, nil
	})
	if calls != 1 || len(out[0].Status.Listeners) != 2 || out[0].Status.Listeners[0] != a || out[0].Status.Listeners[1] != c ||
		len(out[1].Status.Listeners) != 1 || out[1].Status.Listeners[0] != b ||
		len(out[2].Status.Listeners) != 1 || out[2].Status.Listeners[0] != a {
		t.Fatalf("snapshot calls=%d results=%+v", calls, out)
	}
}

func TestProbeBatchStatusesBoundsConcurrencyAndPreservesOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out := make([]BatchResult, probeBatchWorkers+3)
		for n := range out {
			id := string(rune('a' + n))
			out[n] = BatchResult{ID: id, Status: Status{ID: id, Running: true, Health: "notProbed"}}
		}
		out[1].Error = "status failed"
		out[2].Status.Running = false
		first, rest := make(chan struct{}), make(chan struct{})
		started := make(chan string, len(out))
		go probeBatchStatuses(context.Background(), out, func(_ context.Context, s Status) (Status, error) {
			started <- s.ID
			if s.ID == "a" {
				<-first
				s.Health = "unknown"
				return s, context.DeadlineExceeded
			}
			<-rest
			s.Health = "unreachable"
			return s, nil
		})
		synctest.Wait()
		if got := len(started); got != probeBatchWorkers {
			t.Errorf("started %d probes while blocked, want %d", got, probeBatchWorkers)
		}
		close(rest)
		synctest.Wait()
		if got := len(started); got != len(out)-2 {
			t.Errorf("started %d eligible probes, want %d", got, len(out)-2)
		}
		close(first)
		synctest.Wait()
		for n, result := range out {
			id := string(rune('a' + n))
			wantHealth, wantError := "unreachable", ""
			switch n {
			case 0:
				wantHealth, wantError = "unknown", context.DeadlineExceeded.Error()
			case 1:
				wantHealth, wantError = "notProbed", "status failed"
			case 2:
				wantHealth = "notProbed"
			}
			if result.ID != id || result.Status.ID != id || result.Status.Health != wantHealth || result.Error != wantError {
				t.Errorf("result %d = %+v, want id=%q health=%q error=%q", n, result, id, wantHealth, wantError)
			}
		}
	})
}

func TestValidateSpec(t *testing.T) {
	valid := Instance{Mode: " EXECUTABLE ", Executable: t.TempDir() + `\missing.cmd`}
	if err := ValidateSpec(valid); err != nil {
		t.Fatalf("validate configuration with a missing executable: %v", err)
	}
	if err := ValidateSpec(Instance{Mode: ModeService, Service: "envdock-test-missing-cc7c404a-1acc-44a1-8dcf-88a4556c4eb4"}); err != nil {
		t.Fatalf("validate configuration with a missing service: %v", err)
	}
	for _, invalid := range []Instance{
		{Mode: ModeExecutable, Executable: "relative.exe"},
		{Mode: ModeExecutable, Executable: valid.Executable, WorkDir: "relative"},
		{Mode: ModeExecutable, Executable: valid.Executable, Args: []string{"a&b"}},
		{Mode: ModeService, Service: `remote\name`},
	} {
		if err := ValidateSpec(invalid); err == nil {
			t.Errorf("accepted invalid configuration: %+v", invalid)
		}
	}
}

func TestMiddlewareFixture(t *testing.T) {
	args := os.Args
	if len(args) < 3 || args[len(args)-2] != "--" {
		return
	}
	switch args[len(args)-1] {
	case "parent":
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		if err := exec.Command(exe, "-test.run=^TestMiddlewareFixture$", "--", "worker").Run(); err != nil {
			t.Fatal(err)
		}
	case "service-parent":
		// A wrapper service process starts a worker that owns the socket.
		// Leave a measurable gap so creation times corroborate the PPID edge.
		time.Sleep(100 * time.Millisecond)
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		if err := exec.Command(exe, "-test.run=^TestMiddlewareFixture$", "--", "worker").Run(); err != nil {
			t.Fatal(err)
		}
	case "no-listener":
		time.Sleep(30 * time.Second)
	case "worker":
		time.Sleep(fixtureListenerDelay)
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		for {
			c, err := l.Accept()
			if err != nil {
				t.Fatal(err)
			}
			c.Close()
		}
	}
}

func TestServiceStateAndMissingService(t *testing.T) {
	if got := serviceState(windows.SERVICE_START_PENDING); got != "startPending" {
		t.Fatalf("service state: %s", got)
	}
	if got := serviceState(windows.SERVICE_PAUSED); got != "paused" {
		t.Fatalf("service state: %s", got)
	}
	ctx := context.Background()
	m := New()
	i := Instance{ID: "missing", Mode: ModeService, Service: "envdock-test-missing-cc7c404a-1acc-44a1-8dcf-88a4556c4eb4"}
	if _, err := m.Status(ctx, i); !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		t.Fatalf("status for missing service: %v", err)
	}
	if _, err := m.Register(ctx, i); !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		t.Fatalf("registration of missing service: %v", err)
	}
}

func TestProbeAndCamelCaseJSON(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if health, err := probeTCP(ctx, nil); health != "unknown" || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled probe: %s, %v", health, err)
	}
	if health, err := probeTCP(context.Background(), []Listener{{Protocol: "udp"}}); health != "unavailable" || err != nil {
		t.Fatalf("UDP probe: %s, %v", health, err)
	}
	for _, specimen := range []struct {
		value any
		want  string
	}{
		{Instance{}, `"workDir":`},
		{Status{ListenerError: "example"}, `"listenerError":`},
		{BatchResult{Error: "example"}, `"error":`},
	} {
		b, err := json.Marshal(specimen.value)
		if err != nil || !strings.Contains(string(b), specimen.want) {
			t.Fatalf("marshal %T: %s, %v", specimen.value, b, err)
		}
	}
}
