package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"envdock/internal/middleware"
	"envdock/internal/store"
)

// fakeControlManager records control concurrency and lets a test hold one
// instance inside Control to observe what other operations do meanwhile.
type fakeControlManager struct {
	mu       sync.Mutex
	entries  map[string]middleware.Instance
	gate     map[string]chan struct{}
	entered  chan string
	active   map[string]int
	peakID   map[string]int
	total    int
	peak     int
	calls    int
	updates  int
	removals int
}

func newFakeControlManager() *fakeControlManager {
	return &fakeControlManager{
		entries: make(map[string]middleware.Instance), gate: make(map[string]chan struct{}),
		entered: make(chan string, 256), active: make(map[string]int), peakID: make(map[string]int),
	}
}

func (f *fakeControlManager) Detect(context.Context) ([]middleware.Instance, error) { return nil, nil }

func (f *fakeControlManager) Register(_ context.Context, i middleware.Instance) (middleware.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entries[i.ID] = i
	return i, nil
}

func (f *fakeControlManager) Update(_ context.Context, i middleware.Instance) (middleware.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.entries[i.ID]; !ok {
		return middleware.Instance{}, middleware.ErrNotRegistered
	}
	f.entries[i.ID] = i
	f.updates++
	return i, nil
}

func (f *fakeControlManager) Unregister(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.entries[id]; !ok {
		return middleware.ErrNotRegistered
	}
	delete(f.entries, id)
	f.removals++
	return nil
}

func (f *fakeControlManager) ProbeBatch(_ context.Context, items []middleware.Instance) []middleware.BatchResult {
	out := make([]middleware.BatchResult, len(items))
	for n, i := range items {
		out[n] = middleware.BatchResult{ID: i.ID, Status: middleware.Status{ID: i.ID, State: "stopped", Listeners: []middleware.Listener{}}}
	}
	return out
}

func (f *fakeControlManager) Control(ctx context.Context, i middleware.Instance, action string) (middleware.Status, error) {
	f.mu.Lock()
	f.calls++
	f.active[i.ID]++
	if f.active[i.ID] > f.peakID[i.ID] {
		f.peakID[i.ID] = f.active[i.ID]
	}
	f.total++
	if f.total > f.peak {
		f.peak = f.total
	}
	gate := f.gate[i.ID]
	f.mu.Unlock()
	f.entered <- i.ID
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
		}
	}
	f.mu.Lock()
	f.active[i.ID]--
	f.total--
	f.mu.Unlock()
	if action == "stop" {
		return middleware.Status{ID: i.ID, State: "stopped", Listeners: []middleware.Listener{}}, nil
	}
	return middleware.Status{ID: i.ID, State: "running", Running: true, PID: 42, Health: "reachable",
		Listeners: []middleware.Listener{{Protocol: "tcp", Port: 7000}}}, nil
}

func (f *fakeControlManager) snapshot() (calls, peak, updates, removals int, peakID map[string]int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	peakID = make(map[string]int, len(f.peakID))
	for k, v := range f.peakID {
		peakID[k] = v
	}
	return f.calls, f.peak, f.updates, f.removals, peakID
}

func setupFakeControl(t *testing.T) (*Service, *fakeControlManager) {
	t.Helper()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	f := newFakeControlManager()
	return New(db, f, new(fakePlatform)), f
}

func fakeInstance(name string) middleware.Instance {
	return middleware.Instance{ID: name, Name: name, Kind: "redis", Mode: middleware.ModeService, Service: "svc-" + name}
}

func rawJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustPutInstance(t *testing.T, s *Service, v middleware.Instance) {
	t.Helper()
	if err := put(context.Background(), s.store, "middleware", v.ID, v); err != nil {
		t.Fatal(err)
	}
}

func awaitEntered(t *testing.T, f *fakeControlManager, n int, within time.Duration) {
	t.Helper()
	for range n {
		select {
		case <-f.entered:
		case <-time.After(within):
			t.Fatal("控制没有按预期开始")
		}
	}
}

func outcomes(t *testing.T, v any) []outcome {
	t.Helper()
	rows, ok := v.(map[string]any)["results"].([]outcome)
	if !ok {
		t.Fatalf("results 类型错误: %T", v)
	}
	return rows
}

func TestMiddlewareControlRunsDifferentInstancesConcurrently(t *testing.T) {
	s, f := setupFakeControl(t)
	a, b := fakeInstance("a"), fakeInstance("b")
	mustPutInstance(t, s, a)
	mustPutInstance(t, s, b)
	f.gate["a"], f.gate["b"] = make(chan struct{}), make(chan struct{})
	done := make(chan any, 1)
	go func() {
		v, err := s.Call(context.Background(), "middleware.control", rawJSON(t, map[string]any{"ids": []string{"a", "b"}, "operation": "start"}))
		if err != nil {
			done <- err
			return
		}
		done <- v
	}()
	awaitEntered(t, f, 2, 5*time.Second)
	if _, peak, _, _, _ := f.snapshot(); peak != 2 {
		t.Fatalf("peak concurrency = %d, want 2", peak)
	}
	close(f.gate["a"])
	close(f.gate["b"])
	var value any
	select {
	case value = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("批量控制没有返回")
	}
	if err, ok := value.(error); ok {
		t.Fatal(err)
	}
	rows := outcomes(t, value)
	if len(rows) != 2 || rows[0].ID != "a" || rows[1].ID != "b" || !rows[0].OK || !rows[1].OK {
		t.Fatalf("results = %+v, want a then b", rows)
	}
	if rows[0].Ports == nil || len(*rows[0].Ports) != 1 || (*rows[0].Ports)[0] != 7000 {
		t.Fatalf("control outcome did not carry TCP ports: %+v", rows[0])
	}
}

func TestMiddlewareControlSerializesSameInstance(t *testing.T) {
	s, f := setupFakeControl(t)
	a := fakeInstance("a")
	mustPutInstance(t, s, a)
	f.gate["a"] = make(chan struct{})
	var workers sync.WaitGroup
	for range 2 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			_, _ = s.Call(context.Background(), "middleware.control", rawJSON(t, map[string]any{"ids": []string{"a"}, "operation": "start"}))
		}()
	}
	awaitEntered(t, f, 1, 5*time.Second)
	close(f.gate["a"])
	workers.Wait()
	if calls, _, _, _, peakID := f.snapshot(); calls != 2 || peakID["a"] != 1 {
		t.Fatalf("calls=%d peak=%d, want two serial controls", calls, peakID["a"])
	}
}

func TestMiddlewareControlDoesNotBlockUnrelatedWork(t *testing.T) {
	s, f := setupFakeControl(t)
	a, b := fakeInstance("a"), fakeInstance("b")
	mustPutInstance(t, s, a)
	mustPutInstance(t, s, b)
	f.gate["a"] = make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := s.Call(context.Background(), "middleware.control", rawJSON(t, map[string]any{"ids": []string{"a"}, "operation": "start"}))
		done <- err
	}()
	awaitEntered(t, f, 1, 5*time.Second)
	others := []struct {
		name string
		data any
	}{
		{"middleware.list", map[string]any{}},
		{"middleware.delete", map[string]any{"ids": []string{"b"}}},
		{"middleware.save", middleware.Instance{Name: "c", Kind: "redis", Mode: middleware.ModeService, Service: "svc-c"}},
	}
	for _, o := range others {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := s.Call(ctx, o.name, rawJSON(t, o.data))
		cancel()
		if err != nil {
			t.Fatalf("%s 被无关实例的控制阻塞: %v", o.name, err)
		}
	}
	close(f.gate["a"])
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRegistrationChangesWaitForControlOnSameInstance(t *testing.T) {
	s, f := setupFakeControl(t)
	a := fakeInstance("a")
	mustPutInstance(t, s, a)
	f.gate["a"] = make(chan struct{})
	control := make(chan error, 1)
	go func() {
		_, err := s.Call(context.Background(), "middleware.control", rawJSON(t, map[string]any{"ids": []string{"a"}, "operation": "stop"}))
		control <- err
	}()
	awaitEntered(t, f, 1, 5*time.Second)
	saved := make(chan error, 1)
	go func() {
		_, err := s.Call(context.Background(), "middleware.save", rawJSON(t, a))
		saved <- err
	}()
	select {
	case err := <-saved:
		t.Fatalf("保存与同实例控制并发执行: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(f.gate["a"])
	if err := <-control; err != nil {
		t.Fatal(err)
	}
	if err := <-saved; err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.gate["a"] = make(chan struct{})
	f.mu.Unlock()
	control = make(chan error, 1)
	go func() {
		_, err := s.Call(context.Background(), "middleware.control", rawJSON(t, map[string]any{"ids": []string{"a"}, "operation": "stop"}))
		control <- err
	}()
	awaitEntered(t, f, 1, 5*time.Second)
	removed := make(chan error, 1)
	go func() {
		_, err := s.Call(context.Background(), "middleware.delete", rawJSON(t, map[string]any{"ids": []string{"a"}}))
		removed <- err
	}()
	select {
	case err := <-removed:
		t.Fatalf("删除与同实例控制并发执行: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(f.gate["a"])
	if err := <-control; err != nil {
		t.Fatal(err)
	}
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
	if _, _, updates, removals, _ := f.snapshot(); updates != 1 || removals != 1 {
		t.Fatalf("updates=%d removals=%d, want one each after control", updates, removals)
	}
}

func TestSceneRunKeepsMemberOrder(t *testing.T) {
	s, f := setupFakeControl(t)
	a, b := fakeInstance("a"), fakeInstance("b")
	mustPutInstance(t, s, a)
	mustPutInstance(t, s, b)
	scene := must(t, s, false, "scene.save", Scene{Name: "顺序", IDs: []string{"b", "a"}}).(Scene)
	value := must(t, s, false, "scene.run", map[string]any{"id": scene.ID, "operation": "start"})
	rows := outcomes(t, value)
	if len(rows) != 2 || rows[0].ID != "b" || rows[1].ID != "a" || !rows[0].OK || !rows[1].OK {
		t.Fatalf("scene results = %+v, want member order b then a", rows)
	}
	if calls, _, _, _, _ := f.snapshot(); calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
}

func TestMiddlewareControlRejectsUnknownTargetBeforeActing(t *testing.T) {
	s, f := setupFakeControl(t)
	if _, err := s.Call(context.Background(), "middleware.control", rawJSON(t, map[string]any{"ids": []string{"missing"}, "operation": "start"})); err == nil {
		t.Fatal("未登记的实例被接受")
	}
	if calls, _, _, _, _ := f.snapshot(); calls != 0 {
		t.Fatalf("calls = %d, want no control of an unauthorized target", calls)
	}
}

func TestMiddlewareControlReportsRegistrationFailurePerItem(t *testing.T) {
	s, f := setupFakeControl(t)
	a := fakeInstance("a")
	mustPutInstance(t, s, a)
	// Simulate the saved target disappearing from the manager exactly as the
	// real registration check would report it.
	fail := errors.New("目标已失效")
	f.gate = nil
	manager := &failingManager{fakeControlManager: f, err: fail}
	s.manager = manager
	value := must(t, s, false, "middleware.control", map[string]any{"ids": []string{"a"}, "operation": "start"})
	rows := outcomes(t, value)
	if len(rows) != 1 || rows[0].OK || rows[0].Message != fail.Error() {
		t.Fatalf("results = %+v, want a per-instance failure", rows)
	}
}

type failingManager struct {
	*fakeControlManager
	err error
}

func (m *failingManager) Control(context.Context, middleware.Instance, string) (middleware.Status, error) {
	return middleware.Status{}, m.err
}

func TestOutcomePortsJSONShape(t *testing.T) {
	empty := []int{}
	for _, tc := range []struct {
		name  string
		ports *[]int
		want  string
	}{
		{"unknown ports are omitted", nil, `"id":"a","ok":true,"running":false`},
		{"stopped instance reports an empty list", &empty, `"ports":[]`},
	} {
		b, err := json.Marshal(outcome{ID: "a", OK: true, Ports: tc.ports})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), tc.want) {
			t.Fatalf("%s: %s", tc.name, b)
		}
	}
}
