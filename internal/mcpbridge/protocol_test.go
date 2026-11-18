package mcpbridge

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"
)

func TestToolTimeoutRetainsDispatcherSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		finished := make(chan struct{})
		defer close(finished)
		deadline := make(chan time.Time, 1)
		server, err := newServer([]Tool{{Name: "wait"}}, func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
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
		if got := (<-deadline).Sub(start); got != callTimeout {
			t.Fatalf("callback deadline = %s, want %s", got, callTimeout)
		}
		line := <-replies
		if got := time.Since(start); got != callTimeout {
			t.Fatalf("timeout response after %s, want %s", got, callTimeout)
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
