//go:build windows

package winsys

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDirWatcherDetectsAtomicReplaceAndClosesCleanly(t *testing.T) {
	dir := t.TempDir()
	var hits atomic.Int32
	gotCh := make(chan string, 4)

	watcher, err := StartDirWatcher([]DirWatchTarget{
		{
			Dir: dir,
			Match: func(name string) bool {
				return strings.EqualFold(name, "Bookmarks")
			},
		},
		{
			Dir: filepath.Join(dir, "does-not-exist"),
		},
	}, 80*time.Millisecond, func(changedPath string) {
		hits.Add(1)
		select {
		case gotCh <- changedPath:
		default:
		}
	})
	if err != nil {
		t.Fatalf("StartDirWatcher: %v", err)
	}
	if watcher.WatchedCount() != 1 {
		watcher.Close()
		t.Fatalf("WatchedCount = %d, want 1", watcher.WatchedCount())
	}

	// Unrelated file should NOT trigger notification.
	if err := os.WriteFile(filepath.Join(dir, "Preferences"), []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(160 * time.Millisecond)
	if hits.Load() != 0 {
		watcher.Close()
		t.Fatalf("unrelated file triggered %d notifications", hits.Load())
	}

	// Simulate Chromium atomic bookmark replace (write temp -> rename over Bookmarks).
	tmp := filepath.Join(dir, "Bookmarks.tmp")
	dst := filepath.Join(dir, "Bookmarks")
	if err := os.WriteFile(tmp, []byte(`{"roots":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		t.Fatal(err)
	}

	select {
	case changed := <-gotCh:
		if !strings.EqualFold(filepath.Base(changed), "Bookmarks") {
			t.Fatalf("changed path = %q, want Bookmarks", changed)
		}
	case <-time.After(3 * time.Second):
		watcher.Close()
		t.Fatal("timed out waiting for Bookmarks change notification")
	}

	// Closing must finish quickly without hanging.
	done := make(chan struct{})
	go func() {
		watcher.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("DirWatcher.Close hung")
	}
}
