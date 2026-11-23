package middleware

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestRunControlBatchRunsDistinctIDsConcurrently(t *testing.T) {
	instances := []Instance{{ID: "a"}, {ID: "b"}, {ID: "a"}}
	release := map[string]chan struct{}{"a": make(chan struct{}), "b": make(chan struct{})}
	started := make(chan string, len(instances))
	var mu sync.Mutex
	active, peak, activeByID, peakByID := 0, 0, map[string]int{}, 0
	out := make(chan []BatchResult, 1)
	go func() {
		out <- RunControlBatch(context.Background(), instances, func(ctx context.Context, i Instance) (Status, error) {
			mu.Lock()
			active++
			if active > peak {
				peak = active
			}
			activeByID[i.ID]++
			if activeByID[i.ID] > peakByID {
				peakByID = activeByID[i.ID]
			}
			mu.Unlock()
			started <- i.ID
			<-release[i.ID]
			mu.Lock()
			active--
			activeByID[i.ID]--
			mu.Unlock()
			if i.ID == "b" {
				return Status{ID: i.ID, State: "running", Running: true}, fmt.Errorf("%w：b 未就绪", ErrNotReady)
			}
			return Status{ID: i.ID, State: "running", Running: true}, nil
		})
	}()
	seen := map[string]bool{}
	for len(seen) < 2 {
		select {
		case id := <-started:
			seen[id] = true
		case <-time.After(5 * time.Second):
			t.Fatal("不同实例没有并发执行")
		}
	}
	if peak != 2 {
		t.Fatalf("peak concurrency = %d, want 2", peak)
	}
	close(release["a"])
	close(release["b"])
	var results []BatchResult
	select {
	case results = <-out:
	case <-time.After(5 * time.Second):
		t.Fatal("批量控制没有返回")
	}
	if len(results) != 3 || results[0].ID != "a" || results[1].ID != "b" || results[2].ID != "a" {
		t.Fatalf("results = %+v, want input order a, b, a", results)
	}
	if results[0].Error != "" || results[2].Error != "" {
		t.Fatalf("unexpected errors: %+v", results)
	}
	if results[1].Error == "" || !results[1].NotReady || !results[1].Status.Running {
		t.Fatalf("repeat ID error was not preserved: %+v", results[1])
	}
	if peakByID != 1 {
		t.Fatalf("repeated ID ran %d times concurrently, want serial", peakByID)
	}
}

func TestRunControlBatchReportsCanceledSlots(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	results := RunControlBatch(ctx, []Instance{{ID: "a"}}, func(ctx context.Context, i Instance) (Status, error) {
		return Status{}, ctx.Err()
	})
	if len(results) != 1 || results[0].ID != "a" || results[0].Status.ID != "a" || results[0].Error == "" || results[0].Status.Running {
		t.Fatalf("canceled batch = %+v", results)
	}
}
