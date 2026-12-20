package webdav

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

type memWebDAV struct {
	mu           sync.Mutex
	user         string
	pass         string
	disallowMove bool
	dirs         map[string]bool
	files        map[string][]byte
	rateLimitCnt int
}

func newMemWebDAV(user, pass string) *memWebDAV {
	return &memWebDAV{
		user:  user,
		pass:  pass,
		dirs:  map[string]bool{"/": true},
		files: map[string][]byte{},
	}
}

func (m *memWebDAV) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u, p, ok := r.BasicAuth()
	if !ok || u != m.user || p != m.pass {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.rateLimitCnt > 0 {
		m.rateLimitCnt--
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}

	reqPath := r.URL.Path
	cleanDir := strings.TrimRight(reqPath, "/")
	if cleanDir == "" {
		cleanDir = "/"
	}

	switch r.Method {
	case "PROPFIND":
		if m.dirs[cleanDir] {
			w.WriteHeader(http.StatusMultiStatus)
			return
		}
		if _, exists := m.files[reqPath]; exists {
			w.WriteHeader(http.StatusMultiStatus)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	case "MKCOL":
		if m.dirs[cleanDir] {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		parent := cleanDir[:strings.LastIndex(cleanDir, "/")]
		if parent == "" {
			parent = "/"
		}
		if !m.dirs[parent] {
			w.WriteHeader(http.StatusConflict)
			return
		}
		m.dirs[cleanDir] = true
		w.WriteHeader(http.StatusCreated)
	case http.MethodGet:
		data, exists := m.files[reqPath]
		if !exists {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("ETag", `"etag-1"`)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	case http.MethodPut:
		parent := reqPath[:strings.LastIndex(reqPath, "/")]
		if parent == "" {
			parent = "/"
		}
		if !m.dirs[parent] {
			w.WriteHeader(http.StatusConflict)
			return
		}
		body, _ := io.ReadAll(r.Body)
		m.files[reqPath] = body
		w.Header().Set("ETag", `"etag-put"`)
		w.WriteHeader(http.StatusCreated)
	case "MOVE":
		if m.disallowMove {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		dest := r.Header.Get("Destination")
		du, err := url.Parse(dest)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		data, exists := m.files[reqPath]
		if !exists {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		m.files[du.Path] = data
		delete(m.files, reqPath)
		w.Header().Set("ETag", `"etag-move"`)
		w.WriteHeader(http.StatusNoContent)
	case http.MethodDelete:
		if _, exists := m.files[reqPath]; !exists {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		delete(m.files, reqPath)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func TestClientLifecycleAndMoveFallback(t *testing.T) {
	dav := newMemWebDAV("alice", "secret")
	srv := httptest.NewServer(dav)
	defer srv.Close()

	client, err := New(Config{
		BaseURL:    srv.URL,
		Username:   "alice",
		Password:   "secret",
		RemotePath: "/apps/EnvDock 数据",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if err := client.TestConnection(ctx); err != nil {
		t.Fatalf("TestConnection: %v", err)
	}

	// Missing file returns found=false, err=nil.
	if _, _, found, err := client.Get(ctx, "scope-config.enc"); err != nil || found {
		t.Fatalf("expected missing file, found=%v err=%v", found, err)
	}

	payload := []byte("encrypted-sync-payload")
	if _, err := client.Put(ctx, "scope-config.enc", payload); err != nil {
		t.Fatalf("Put atomic: %v", err)
	}
	got, _, found, err := client.Get(ctx, "scope-config.enc")
	if err != nil || !found || !bytes.Equal(got, payload) {
		t.Fatalf("Get after atomic Put: found=%v err=%v got=%q", found, err, got)
	}

	// Fallback to direct PUT when MOVE is disallowed.
	dav.disallowMove = true
	payload2 := []byte("direct-put-fallback")
	if _, err := client.Put(ctx, "scope-config.enc", payload2); err != nil {
		t.Fatalf("Put fallback: %v", err)
	}
	got2, _, found, err := client.Get(ctx, "scope-config.enc")
	if err != nil || !found || !bytes.Equal(got2, payload2) {
		t.Fatalf("Get after fallback Put: found=%v err=%v got=%q", found, err, got2)
	}

	// Verify temporary file was cleaned up after failed MOVE.
	dav.mu.Lock()
	for k := range dav.files {
		if strings.Contains(k, ".tmp-") {
			t.Fatalf("leftover temp file in WebDAV: %s", k)
		}
	}
	dav.mu.Unlock()

	// Auth error mapping.
	badClient, _ := New(Config{BaseURL: srv.URL, Username: "alice", Password: "wrong", RemotePath: "/EnvDock"})
	if err := badClient.TestConnection(ctx); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized, got %v", err)
	}

	// Path validation rejects traversal and embedded credentials.
	if _, err := New(Config{BaseURL: "https://user:pass@dav.example.com", RemotePath: "/EnvDock"}); err == nil {
		t.Fatal("expected error for URL with embedded credentials")
	}
	if _, err := New(Config{BaseURL: srv.URL, RemotePath: "/EnvDock/../escape"}); err == nil {
		t.Fatal("expected error for path traversal")
	}

	// Non-ASCII BaseURL path must be escaped cleanly and Put auto-creates missing folders.
	dav.mu.Lock()
	dav.dirs["/我的网盘"] = true
	dav.mu.Unlock()
	cnClient, err := New(Config{
		BaseURL:    srv.URL + "/我的网盘",
		Username:   "alice",
		Password:   "secret",
		RemotePath: "/子目录/同步",
	})
	if err != nil {
		t.Fatalf("New non-ASCII base: %v", err)
	}
	if _, err := cnClient.Put(ctx, "scope-config.enc", []byte("cn-data")); err != nil {
		t.Fatalf("Put under non-ASCII base URL: %v", err)
	}
	gotCN, _, found, err := cnClient.Get(ctx, "scope-config.enc")
	if err != nil || !found || string(gotCN) != "cn-data" {
		t.Fatalf("Get under non-ASCII base URL: found=%v err=%v got=%q", found, err, gotCN)
	}
}

func TestSafeWebDAVRedirectPolicy(t *testing.T) {
	// Same-origin redirect preserves Authorization header.
	prevReq, _ := http.NewRequest("PROPFIND", "https://dav.example.com/dav", nil)
	prevReq.Header.Set("Authorization", "Basic dXNlcjpwYXNz")
	nextSame, _ := http.NewRequest("PROPFIND", "https://dav.example.com/dav/", nil)
	if err := safeWebDAVRedirect(nextSame, []*http.Request{prevReq}); err != nil {
		t.Fatalf("same-origin redirect failed: %v", err)
	}
	if nextSame.Header.Get("Authorization") != "Basic dXNlcjpwYXNz" {
		t.Fatalf("expected Authorization preserved on same-origin redirect")
	}

	// Cross-host redirect strips Authorization header.
	nextOther, _ := http.NewRequest("GET", "https://other.example.com/file", nil)
	nextOther.Header.Set("Authorization", "Basic dXNlcjpwYXNz")
	if err := safeWebDAVRedirect(nextOther, []*http.Request{prevReq}); err != nil {
		t.Fatalf("cross-host redirect failed: %v", err)
	}
	if nextOther.Header.Get("Authorization") != "" {
		t.Fatalf("expected Authorization stripped on cross-host redirect")
	}

	// HTTPS -> HTTP downgrade must be rejected.
	nextDowngrade, _ := http.NewRequest("GET", "http://dav.example.com/dav/", nil)
	if err := safeWebDAVRedirect(nextDowngrade, []*http.Request{prevReq}); err == nil {
		t.Fatal("expected HTTPS->HTTP downgrade redirect to be rejected")
	}
}
