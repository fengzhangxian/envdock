package mcpbridge

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"
)

func TestToolTimeoutRetainsDispatcherSlot(t *testing.T) {
	for _, tc := range []struct {
		name     string
		override time.Duration
		want     time.Duration
	}{
		{name: "default", want: 30 * time.Second},
		{name: "negative", override: -time.Second, want: 30 * time.Second},
		{name: "override", override: 2 * time.Minute, want: 2 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testToolTimeoutRetainsDispatcherSlot(t, tc.override, tc.want)
		})
	}
}

func testToolTimeoutRetainsDispatcherSlot(t *testing.T, override, want time.Duration) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		finished := make(chan struct{})
		defer close(finished)
		deadline := make(chan time.Time, 1)
		server, err := newServer([]Tool{{Name: "wait", Timeout: override}}, func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
			d, _ := ctx.Deadline()
			deadline <- d
			<-finished // intentionally ignores ctx to test the admission bound
			return "too late", nil
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		replies := make(chan []byte, 1)
		s := &session{
			server: server,
			write:  func(b []byte) error { replies <- b; return nil },
			stop:   stop,
			calls:  make(map[string]context.CancelFunc),
		}
		start := time.Now()
		s.invoke(ctx, "n:1", request{ID: json.RawMessage("1"), Params: json.RawMessage(`{"name":"wait"}`)})
		if got := (<-deadline).Sub(start); got != want {
			t.Fatalf("callback deadline = %s, want %s", got, want)
		}
		line := <-replies
		if got := time.Since(start); got != want {
			t.Fatalf("timeout response after %s, want %s", got, want)
		}
		var res struct {
			Result toolResult `json:"result"`
		}
		if err := json.Unmarshal(line, &res); err != nil || !res.Result.IsError || len(res.Result.Content) != 1 || res.Result.Content[0].Text != "tool timed out" {
			t.Fatalf("response = %s, want MCP tool timeout", line)
		}
		if got := len(server.slots); got != 1 {
			t.Fatalf("still-running callback occupies %d slots, want 1", got)
		}
	})
}
