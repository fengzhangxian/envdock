package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type testWebDAVServer struct {
	mu           sync.Mutex
	user         string
	pass         string
	dirs         map[string]bool
	files        map[string][]byte
	failPutMatch string
	reqCount     atomic.Int64
}

func newTestWebDAVServer(user, pass string) *testWebDAVServer {
	return &testWebDAVServer{
		user:  user,
		pass:  pass,
		dirs:  map[string]bool{"/": true},
		files: map[string][]byte{},
	}
}

func (m *testWebDAVServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.reqCount.Add(1)
	u, p, ok := r.BasicAuth()
	if !ok || u != m.user || p != m.pass {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cleanDir := strings.TrimRight(r.URL.Path, "/")
	if cleanDir == "" {
		cleanDir = "/"
	}
	switch r.Method {
	case "PROPFIND":
		if m.dirs[cleanDir] {
			w.WriteHeader(http.StatusMultiStatus)
			return
		}
		if _, ok := m.files[r.URL.Path]; ok {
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
		data, ok := m.files[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	case http.MethodPut:
		if m.failPutMatch != "" && strings.Contains(r.URL.Path, m.failPutMatch) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		parent := r.URL.Path[:strings.LastIndex(r.URL.Path, "/")]
		if parent == "" {
			parent = "/"
		}
		if !m.dirs[parent] {
			w.WriteHeader(http.StatusConflict)
			return
		}
		body, _ := io.ReadAll(r.Body)
		m.files[r.URL.Path] = body
		w.WriteHeader(http.StatusCreated)
	case "MOVE":
		du, err := url.Parse(r.Header.Get("Destination"))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		data, ok := m.files[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		m.files[du.Path] = data
		delete(m.files, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	case http.MethodDelete:
		delete(m.files, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func TestWebDAVTwoDevicesSelectiveSyncDeleteAndSettingsIsolation(t *testing.T) {
	dav := newTestWebDAVServer("dev", "dav-secret")
	srv := httptest.NewServer(dav)
	defer srv.Close()

	devA, _ := setup(t)
	devB, _ := setup(t)
	devA.webdavHTTPClient = srv.Client()
	devB.webdavHTTPClient = srv.Client()

	// Configure both devices pointing to the same WebDAV folder, excluding "本机" configs.
	savePayload := map[string]any{
		"enabled":            true,
		"url":                srv.URL,
		"username":           "dev",
		"password":           "dav-secret",
		"remotePath":         "/EnvDock",
		"encryptionPassword": "sync-e2e-password-123",
		"scopes": map[string]bool{
			"config":     true,
			"favorite":   true,
			"settings":   true,
			"middleware": false,
			"scene":      false,
		},
		"configFilter": map[string]any{
			"mode":         "exclude",
			"environments": []string{"本机"},
		},
		"autoSyncOnStartup":    false,
		"autoSyncOnChange":     false,
		"autoSyncIntervalMins": 0,
	}
	must(t, devA, false, "webdav.test", map[string]any{
		"url": srv.URL, "username": "dev", "password": "dav-secret", "remotePath": "/EnvDock",
	})
	must(t, devA, false, "webdav.save", savePayload)
	must(t, devB, false, "webdav.save", savePayload)

	// Device A creates: 1 cross-machine config (with secret), 1 "本机" config (should NOT sync), 1 favorite, and custom settings.
	prodCfg := must(t, devA, false, "config.save", map[string]any{
		"name": "生产数据库", "type": "mysql", "environment": "生产",
		"address": "10.0.0.10:3306", "username": "root", "password": "prod-db-password",
	}).(Config)
	must(t, devA, false, "config.save", map[string]any{
		"name": "本机路径", "type": "path", "environment": "本机",
		"address": `D:\LocalOnly`,
	})
	favA := must(t, devA, false, "favorite.save", map[string]any{
		"name": "内网文档", "url": "https://docs.example.com", "group": "工作", "tags": []string{"doc"},
	}).(Favorite)
	dirA := filepath.Join(t.TempDir(), "DeviceAOnly")
	dirB := filepath.Join(t.TempDir(), "DeviceBDir")
	must(t, devA, false, "settings.save", map[string]any{
		"patch": map[string]any{
			"theme":                  "nord",
			"fontSize":               17,
			"everythingInstance":     "DeviceA-EV",
			"fileSearchPriorityDirs": []string{dirA},
		},
	})

	// Device B has its own machine-local settings and its own "本机" config.
	must(t, devB, false, "config.save", map[string]any{
		"name": "B本机路径", "type": "path", "environment": "本机",
		"address": `E:\DeviceBOnly`,
	})
	must(t, devB, false, "settings.save", map[string]any{
		"patch": map[string]any{
			"everythingInstance":     "DeviceB-EV",
			"fileSearchPriorityDirs": []string{dirB},
		},
	})

	// Make Device A settings clearly newer than Device B's initial machine-local save.
	time.Sleep(15 * time.Millisecond)
	must(t, devA, false, "settings.save", map[string]any{
		"patch": map[string]any{"theme": "tokyo", "fontSize": 18},
	})

	// Sync Device A -> Cloud.
	repA := must(t, devA, false, "webdav.sync", map[string]any{"mode": "sync"}).(WebDAVSyncReport)
	if repA.Uploaded < 3 {
		t.Fatalf("expected Device A to upload config+favorite+settings, got %+v", repA)
	}

	// Verify cloud data is encrypted (no plaintext secrets or names on WebDAV).
	dav.mu.Lock()
	for name, blob := range dav.files {
		if strings.Contains(string(blob), "prod-db-password") || strings.Contains(string(blob), "生产数据库") {
			dav.mu.Unlock()
			t.Fatalf("remote WebDAV file %s leaked plaintext!", name)
		}
	}
	dav.mu.Unlock()

	// Sync Device B <-> Cloud.
	repB := must(t, devB, false, "webdav.sync", map[string]any{"mode": "sync"}).(WebDAVSyncReport)
	if repB.Downloaded < 3 {
		t.Fatalf("expected Device B to download config+favorite+settings, got %+v", repB)
	}

	// Verify Device B received prodCfg (including secret), kept its own "本机" config, and did NOT get Device A's "本机" config.
	bConfigs := must(t, devB, false, "config.list", map[string]any{}).(map[string]any)["items"].([]Config)
	if len(bConfigs) != 2 {
		t.Fatalf("expected 2 configs on Device B (B本机 + 生产), got %d: %+v", len(bConfigs), bConfigs)
	}
	for _, c := range bConfigs {
		if c.Name == "本机路径" {
			t.Fatalf("Device A local-only config leaked to Device B")
		}
	}
	prodDetail := must(t, devB, false, "config.get", map[string]any{"id": prodCfg.ID}).(Config)
	if prodDetail.Password == nil || *prodDetail.Password != "prod-db-password" {
		t.Fatalf("synced config password mismatch: %+v", prodDetail)
	}

	// Verify Device B settings merged portable fields (tokyo, 18) while preserving machine-local fields!
	bSettings := must(t, devB, false, "settings.get", map[string]any{}).(Settings)
	if bSettings.Theme != "tokyo" || bSettings.FontSize != 18 {
		t.Fatalf("expected portable settings synced to Device B, got theme=%s fontSize=%d", bSettings.Theme, bSettings.FontSize)
	}
	if bSettings.EverythingInstance != "DeviceB-EV" || len(bSettings.FileSearchPriorityDirs) != 1 || bSettings.FileSearchPriorityDirs[0] != dirB {
		t.Fatalf("machine-local settings on Device B were overwritten: %+v", bSettings)
	}

	// Test deletion propagation: Device B deletes favA, syncs, then Device A syncs.
	time.Sleep(15 * time.Millisecond)
	must(t, devB, false, "favorite.delete", map[string]any{"ids": []string{favA.ID}})
	repBDel := must(t, devB, false, "webdav.sync", map[string]any{"mode": "sync"}).(WebDAVSyncReport)
	if repBDel.Deleted != 1 {
		t.Fatalf("expected 1 remote deletion from Device B, got %+v", repBDel)
	}
	repADel := must(t, devA, false, "webdav.sync", map[string]any{"mode": "sync"}).(WebDAVSyncReport)
	if repADel.Deleted != 1 {
		t.Fatalf("expected 1 local deletion on Device A, got %+v", repADel)
	}
	aFavs := must(t, devA, false, "favorite.list", map[string]any{}).(map[string]any)["items"].([]Favorite)
	if len(aFavs) != 0 {
		t.Fatalf("expected favorite deleted on Device A, still has %+v", aFavs)
	}

	// Test conflict LWW: both edit prodCfg; Device B edits later -> Device B wins.
	must(t, devA, false, "config.save", map[string]any{
		"id": prodCfg.ID, "name": "生产数据库-A", "type": "mysql", "environment": "生产",
		"address": "10.0.0.10:3306", "username": "root",
	})
	time.Sleep(25 * time.Millisecond)
	must(t, devB, false, "config.save", map[string]any{
		"id": prodCfg.ID, "name": "生产数据库-B最新", "type": "mysql", "environment": "生产",
		"address": "10.0.0.11:3306", "username": "root",
	})
	must(t, devA, false, "webdav.sync", map[string]any{"mode": "sync"})
	repBConflict := must(t, devB, false, "webdav.sync", map[string]any{"mode": "sync"}).(WebDAVSyncReport)
	if repBConflict.Conflicts != 1 || repBConflict.Uploaded != 1 {
		t.Fatalf("expected 1 conflict resolved in favor of newer Device B, got %+v", repBConflict)
	}
	must(t, devA, false, "webdav.sync", map[string]any{"mode": "sync"})
	finalA := must(t, devA, false, "config.get", map[string]any{"id": prodCfg.ID}).(Config)
	if finalA.Name != "生产数据库-B最新" {
		t.Fatalf("expected Device A to receive winning conflict update, got %q", finalA.Name)
	}

	// Wrong encryption password must fail cleanly without corrupting local records.
	must(t, devB, false, "webdav.save", map[string]any{"encryptionPassword": "wrong-password-999"})
	raw, _ := json.Marshal(map[string]any{"mode": "sync"})
	if _, err := devB.Call(context.Background(), "webdav.sync", raw); err == nil {
		t.Fatalf("expected error with wrong encryption password")
	}
}

func TestWebDAVAutoSyncOnChangeAndForceModes(t *testing.T) {
	dav := newTestWebDAVServer("dev", "dav-secret")
	srv := httptest.NewServer(dav)
	defer srv.Close()

	devA, _ := setup(t)
	devB, _ := setup(t)
	devA.webdavHTTPClient = srv.Client()
	devB.webdavHTTPClient = srv.Client()
	devA.webdavStartupDelay = 20 * time.Millisecond
	devA.webdavChangeDebounce = 60 * time.Millisecond

	cfgPayload := map[string]any{
		"enabled":            true,
		"url":                srv.URL,
		"username":           "dev",
		"password":           "dav-secret",
		"remotePath":         "/EnvDock",
		"encryptionPassword": "auto-sync-password-123",
		"scopes": map[string]bool{
			"config":     true,
			"favorite":   true,
			"settings":   false,
			"middleware": false,
			"scene":      false,
		},
		"configFilter": map[string]any{
			"mode":         "include",
			"environments": []string{"测试"},
		},
		"autoSyncOnStartup":    true,
		"autoSyncOnChange":     true,
		"autoSyncIntervalMins": 0,
	}
	must(t, devA, false, "webdav.save", cfgPayload)
	must(t, devB, false, "webdav.save", cfgPayload)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		devA.RunWebDAVSync(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	// Wait past startup delay then write a matching config and a non-matching config.
	time.Sleep(50 * time.Millisecond)
	must(t, devA, false, "config.save", map[string]any{
		"name": "测试 Redis", "type": "redis", "environment": "测试", "address": "10.0.0.20:6379",
	})
	must(t, devA, false, "config.save", map[string]any{
		"name": "开发 Redis", "type": "redis", "environment": "开发", "address": "10.0.0.21:6379",
	})

	// Wait for debounced auto-sync to push to WebDAV.
	deadline := time.Now().Add(4 * time.Second)
	synced := false
	for time.Now().Before(deadline) {
		st := must(t, devA, false, "webdav.status", map[string]any{}).(WebDAVSyncStatus)
		if st.LastReport != nil && st.LastTrigger == "change" && st.LastReport.Uploaded == 1 {
			synced = true
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if !synced {
		st := must(t, devA, false, "webdav.status", map[string]any{}).(WebDAVSyncStatus)
		t.Fatalf("expected debounced change sync to upload 1 matching config, status=%+v", st)
	}

	// Device B force-pulls -> gets only the "测试" config.
	repPull := must(t, devB, false, "webdav.sync", map[string]any{"mode": "pull"}).(WebDAVSyncReport)
	if repPull.Downloaded != 1 {
		t.Fatalf("expected force pull to download 1 config, got %+v", repPull)
	}
	bItems := must(t, devB, false, "config.list", map[string]any{}).(map[string]any)["items"].([]Config)
	if len(bItems) != 1 || bItems[0].Name != "测试 Redis" {
		t.Fatalf("unexpected items on Device B after include-filter pull: %+v", bItems)
	}

	// Device B clears its matching config and force-pushes -> Device A force-pulls and clears too.
	must(t, devB, false, "config.delete", map[string]any{"ids": []string{bItems[0].ID}})
	repPush := must(t, devB, false, "webdav.sync", map[string]any{"mode": "push"}).(WebDAVSyncReport)
	if repPush.Deleted != 1 {
		t.Fatalf("expected force push to delete 1 remote record, got %+v", repPush)
	}
	cancel()
	<-done

	repPullA := must(t, devA, false, "webdav.sync", map[string]any{"mode": "pull"}).(WebDAVSyncReport)
	if repPullA.Deleted != 1 {
		t.Fatalf("expected force pull on Device A to delete 1 in-filter record, got %+v", repPullA)
	}
	aItems := must(t, devA, false, "config.list", map[string]any{}).(map[string]any)["items"].([]Config)
	// Out-of-filter "开发 Redis" must remain untouched on Device A!
	if len(aItems) != 1 || aItems[0].Name != "开发 Redis" {
		t.Fatalf("out-of-filter config should remain intact on Device A, got %+v", aItems)
	}
}

func TestWebDAVHotkeyRollbackAndUnselectedScopeNoiseGuard(t *testing.T) {
	dav := newTestWebDAVServer("dev", "dav-secret")
	srv := httptest.NewServer(dav)
	defer srv.Close()

	devA, _ := setup(t)
	devB, platB := setup(t)
	devA.webdavHTTPClient = srv.Client()
	devB.webdavHTTPClient = srv.Client()
	devA.webdavStartupDelay = 20 * time.Millisecond
	devA.webdavChangeDebounce = 50 * time.Millisecond

	savePayload := map[string]any{
		"enabled":            true,
		"url":                srv.URL,
		"username":           "dev",
		"password":           "dav-secret",
		"remotePath":         "/EnvDock",
		"encryptionPassword": "rollback-guard-password-123",
		"scopes": map[string]bool{
			"config":     true,
			"favorite":   false,
			"settings":   true,
			"middleware": false,
			"scene":      false,
		},
		"configFilter": map[string]any{
			"mode":         "exclude",
			"environments": []string{"本机"},
		},
		"autoSyncOnStartup":    false,
		"autoSyncOnChange":     true,
		"autoSyncIntervalMins": 0,
	}
	must(t, devA, false, "webdav.save", savePayload)
	must(t, devB, false, "webdav.save", savePayload)

	// Device A sets a custom hotkey + theme and uploads.
	must(t, devA, false, "settings.save", map[string]any{
		"patch": map[string]any{"theme": "nord", "hotkey": "Alt+Shift+E"},
	})
	must(t, devA, false, "webdav.sync", map[string]any{"mode": "sync"})

	// Device B fails hotkey registration on pull -> rolls back hotkey, keeps theme.
	platB.hotkeyErr = errors.New("hotkey occupied")
	rep1 := must(t, devB, false, "webdav.sync", map[string]any{"mode": "sync"}).(WebDAVSyncReport)
	if rep1.Downloaded != 1 || rep1.Notice == "" {
		t.Fatalf("expected settings downloaded with hotkey rollback notice, got %+v", rep1)
	}
	bCfg := must(t, devB, false, "settings.get", map[string]any{}).(Settings)
	if bCfg.Theme != "nord" || bCfg.Hotkey == "Alt+Shift+E" {
		t.Fatalf("expected theme synced and hotkey rolled back, got %+v", bCfg)
	}

	// Second sync on Device B must stay steady (no pushback clobbering cloud, no repeat error).
	rep2 := must(t, devB, false, "webdav.sync", map[string]any{"mode": "sync"}).(WebDAVSyncReport)
	if rep2.Uploaded != 0 || rep2.Downloaded != 0 || rep2.Notice != "" {
		t.Fatalf("expected steady no-op after hotkey rollback, got %+v", rep2)
	}
	// Verify cloud still holds Device A's hotkey by syncing a fresh check or Device A.
	repA := must(t, devA, false, "webdav.sync", map[string]any{"mode": "sync"}).(WebDAVSyncReport)
	if repA.Downloaded != 0 {
		t.Fatalf("Device B rollback should not have overwritten cloud settings, got %+v", repA)
	}

	// Unselected scope write (favorite is disabled) must NOT trigger background WebDAV HTTP calls.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		devA.RunWebDAVSync(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	time.Sleep(40 * time.Millisecond)
	beforeReqs := dav.reqCount.Load()
	must(t, devA, false, "favorite.save", map[string]any{
		"name": "LocalOnlyBookmark", "url": "https://local.example.com",
	})
	time.Sleep(150 * time.Millisecond)
	if afterReqs := dav.reqCount.Load(); afterReqs != beforeReqs {
		t.Fatalf("unselected scope write triggered %d unexpected WebDAV requests", afterReqs-beforeReqs)
	}
}

func TestWebDAVPartialScopeFailurePersistsCompletedBaseline(t *testing.T) {
	dav := newTestWebDAVServer("dev", "dav-secret")
	srv := httptest.NewServer(dav)
	defer srv.Close()

	devA, _ := setup(t)
	devA.webdavHTTPClient = srv.Client()
	must(t, devA, false, "webdav.save", map[string]any{
		"enabled":            true,
		"url":                srv.URL,
		"username":           "dev",
		"password":           "dav-secret",
		"remotePath":         "/EnvDock",
		"encryptionPassword": "partial-fail-password-123",
		"scopes": map[string]bool{
			"config":   true,
			"favorite": true,
			"settings": false,
		},
		"autoSyncOnStartup": false,
		"autoSyncOnChange":  false,
	})
	must(t, devA, false, "config.save", map[string]any{
		"name": "测试库", "type": "mysql", "environment": "测试", "address": "127.0.0.1:3306",
	})
	must(t, devA, false, "favorite.save", map[string]any{
		"name": "测试站点", "url": "https://site.example.com",
	})

	// Inject failure on the second scope (favorite) upload.
	dav.mu.Lock()
	dav.failPutMatch = "scope-favorite.enc"
	dav.mu.Unlock()
	raw, _ := json.Marshal(map[string]any{"mode": "sync"})
	if _, err := devA.Call(context.Background(), "webdav.sync", raw); err == nil {
		t.Fatal("expected sync to fail when favorite upload returns 500")
	}

	// Completed scope ("config") baseline must already be persisted.
	devA.webdavStateMu.Lock()
	configBaseLen := len(devA.webdavState.Baselines["config"])
	devA.webdavStateMu.Unlock()
	if configBaseLen != 1 {
		t.Fatalf("expected config baseline persisted despite favorite failure, got %d", configBaseLen)
	}

	// Clear injected error and retry: config is already synced (0 uploaded), favorite uploads cleanly.
	dav.mu.Lock()
	dav.failPutMatch = ""
	dav.mu.Unlock()
	rep := must(t, devA, false, "webdav.sync", map[string]any{"mode": "sync"}).(WebDAVSyncReport)
	if rep.Uploaded != 1 || rep.Conflicts != 0 {
		t.Fatalf("expected only pending favorite to upload on retry without conflicts, got %+v", rep)
	}
}

func TestWebDAVForcePullEmptyRemoteProtectsLocalData(t *testing.T) {
	dav := newTestWebDAVServer("dev", "dav-secret")
	srv := httptest.NewServer(dav)
	defer srv.Close()

	devA, _ := setup(t)
	devA.webdavHTTPClient = srv.Client()
	must(t, devA, false, "webdav.save", map[string]any{
		"enabled":            true,
		"url":                srv.URL,
		"username":           "dev",
		"password":           "dav-secret",
		"remotePath":         "/EmptyDir",
		"encryptionPassword": "protect-local-password-123",
		"scopes": map[string]bool{
			"config":   true,
			"favorite": true,
			"settings": false,
		},
		"autoSyncOnStartup": false,
		"autoSyncOnChange":  false,
	})
	must(t, devA, false, "config.save", map[string]any{
		"name": "重要生产库", "type": "mysql", "environment": "生产", "address": "10.0.0.1:3306",
	})

	// Force pull against an empty WebDAV directory must be rejected and preserve local data.
	raw, _ := json.Marshal(map[string]any{"mode": "pull"})
	if _, err := devA.Call(context.Background(), "webdav.sync", raw); err == nil {
		t.Fatal("expected force pull against empty remote to fail safely")
	}
	items := must(t, devA, false, "config.list", map[string]any{}).(map[string]any)["items"].([]Config)
	if len(items) != 1 || items[0].Name != "重要生产库" {
		t.Fatalf("local config should not be wiped on empty remote pull, got %+v", items)
	}
}

func TestWebDAVFreshDeviceLocalOnlySettingsDoesNotOverwriteCloud(t *testing.T) {
	dav := newTestWebDAVServer("dev", "dav-secret")
	srv := httptest.NewServer(dav)
	defer srv.Close()

	oldDev, _ := setup(t)
	newDev, _ := setup(t)
	oldDev.webdavHTTPClient = srv.Client()
	newDev.webdavHTTPClient = srv.Client()

	savePayload := map[string]any{
		"enabled":            true,
		"url":                srv.URL,
		"username":           "dev",
		"password":           "dav-secret",
		"remotePath":         "/EnvDock",
		"encryptionPassword": "fresh-device-password-123",
		"scopes": map[string]bool{
			"config":   false,
			"favorite": false,
			"settings": true,
		},
		"autoSyncOnStartup": false,
		"autoSyncOnChange":  false,
	}
	must(t, oldDev, false, "webdav.save", savePayload)
	must(t, newDev, false, "webdav.save", savePayload)

	// Old device customized theme + fontSize and synced to cloud.
	must(t, oldDev, false, "settings.save", map[string]any{
		"patch": map[string]any{"theme": "tokyo", "fontSize": 19},
	})
	must(t, oldDev, false, "webdav.sync", map[string]any{"mode": "sync"})

	// Later, a brand-new device modifies ONLY machine-local settings (newer timestamp, default portable prefs).
	time.Sleep(20 * time.Millisecond)
	newPCDir := filepath.Join(t.TempDir(), "NewPCWork")
	must(t, newDev, false, "settings.save", map[string]any{
		"patch": map[string]any{
			"everythingInstance":     "NewPC-EV",
			"fileSearchPriorityDirs": []string{newPCDir},
		},
	})

	// First sync on new device must pull cloud's customized theme/fontSize rather than overwriting cloud with defaults.
	rep := must(t, newDev, false, "webdav.sync", map[string]any{"mode": "sync"}).(WebDAVSyncReport)
	if rep.Downloaded != 1 || rep.Uploaded != 0 {
		t.Fatalf("expected fresh device to pull cloud settings, got %+v", rep)
	}
	got := must(t, newDev, false, "settings.get", map[string]any{}).(Settings)
	if got.Theme != "tokyo" || got.FontSize != 19 {
		t.Fatalf("expected cloud theme/fontSize applied, got theme=%s fontSize=%d", got.Theme, got.FontSize)
	}
	if got.EverythingInstance != "NewPC-EV" || len(got.FileSearchPriorityDirs) != 1 || got.FileSearchPriorityDirs[0] != newPCDir {
		t.Fatalf("expected machine-local settings preserved, got %+v", got)
	}
}

func TestWebDAVForcePushRotatesPasswordAndRebuildsCorruptRemote(t *testing.T) {
	dav := newTestWebDAVServer("dev", "dav-secret")
	srv := httptest.NewServer(dav)
	defer srv.Close()

	devA, _ := setup(t)
	devB, _ := setup(t)
	devA.webdavHTTPClient = srv.Client()
	devB.webdavHTTPClient = srv.Client()

	baseCfg := map[string]any{
		"enabled":            true,
		"url":                srv.URL,
		"username":           "dev",
		"password":           "dav-secret",
		"remotePath":         "/EnvDock",
		"encryptionPassword": "old-password-12345",
		"scopes": map[string]bool{
			"config":   true,
			"favorite": false,
			"settings": false,
		},
		"autoSyncOnStartup": false,
		"autoSyncOnChange":  false,
	}
	must(t, devA, false, "webdav.save", baseCfg)
	must(t, devA, false, "config.save", map[string]any{
		"name": "测试库", "type": "mysql", "environment": "测试", "address": "10.0.0.5:3306", "password": "db-pw",
	})
	must(t, devA, false, "webdav.sync", map[string]any{"mode": "sync"})

	// Rotate encryption password on Device A; normal sync rejects old ciphertext,
	// while force push cleanly re-encrypts and rebuilds the remote bundle.
	must(t, devA, false, "webdav.save", map[string]any{"encryptionPassword": "new-rotated-password-999"})
	rawSync, _ := json.Marshal(map[string]any{"mode": "sync"})
	if _, err := devA.Call(context.Background(), "webdav.sync", rawSync); err == nil {
		t.Fatal("expected normal sync to reject ciphertext encrypted with old password")
	}
	repPush := must(t, devA, false, "webdav.sync", map[string]any{"mode": "push"}).(WebDAVSyncReport)
	if repPush.Uploaded != 1 || repPush.Notice == "" {
		t.Fatalf("expected force push to rebuild remote with new password, got %+v", repPush)
	}

	// Device B configured with the new password can now sync and decrypt normally.
	baseCfg["encryptionPassword"] = "new-rotated-password-999"
	must(t, devB, false, "webdav.save", baseCfg)
	repB := must(t, devB, false, "webdav.sync", map[string]any{"mode": "sync"}).(WebDAVSyncReport)
	if repB.Downloaded != 1 {
		t.Fatalf("expected Device B to decrypt rotated remote bundle, got %+v", repB)
	}

	// Even when local scope is empty, force push with a rotated password must still overwrite
	// the old remote ciphertext so subsequent syncs succeed with the new password.
	bItems := must(t, devB, false, "config.list", map[string]any{}).(map[string]any)["items"].([]Config)
	must(t, devB, false, "config.delete", map[string]any{"ids": []string{bItems[0].ID}})
	must(t, devB, false, "webdav.save", map[string]any{"encryptionPassword": "third-empty-push-password"})
	repEmptyPush := must(t, devB, false, "webdav.sync", map[string]any{"mode": "push"}).(WebDAVSyncReport)
	if repEmptyPush.Notice == "" {
		t.Fatalf("expected rebuild notice on empty force push after password rotation, got %+v", repEmptyPush)
	}
	// Normal sync on Device B with the third password must now succeed cleanly.
	if _, err := devB.Call(context.Background(), "webdav.sync", rawSync); err != nil {
		t.Fatalf("expected sync after empty rebuild push to succeed, got %v", err)
	}
}

func TestWebDAVSyncAutoDeduplicatesCrossDeviceFavoritesAndConverges(t *testing.T) {
	dav := newTestWebDAVServer("dev", "dav-secret")
	srv := httptest.NewServer(dav)
	defer srv.Close()

	devA, _ := setup(t)
	devB, _ := setup(t)
	devA.webdavHTTPClient = srv.Client()
	devB.webdavHTTPClient = srv.Client()

	baseCfg := map[string]any{
		"enabled":            true,
		"url":                srv.URL,
		"username":           "dev",
		"password":           "dav-secret",
		"remotePath":         "/EnvDock",
		"encryptionPassword": "fav-dedup-password-123",
		"scopes": map[string]bool{
			"config":   false,
			"favorite": true,
			"settings": false,
		},
		"autoSyncOnStartup": false,
		"autoSyncOnChange":  false,
	}
	must(t, devA, false, "webdav.save", baseCfg)
	must(t, devB, false, "webdav.save", baseCfg)

	// Device A and Device B independently create different random IDs for the exact same URL
	// (simulating legacy pre-v0.6.2 auto-sync or cross-device tombstone resurrection).
	must(t, devA, false, "favorite.save", map[string]any{
		"name": "星舵管理后台", "url": "https://www.fengzx.net/starhelm-relay/admin/",
		"description": "StarHelm Relay · 运维控制台", "group": "Infinity", "tags": []string{"Infinity", "A端"},
	})
	must(t, devB, false, "favorite.save", map[string]any{
		"name": "星舵管理后台", "url": "https://www.fengzx.net/starhelm-relay/admin/",
		"description": "StarHelm Relay · 运维控制台", "group": "Infinity", "tags": []string{"Infinity", "B端"},
	})

	// Round 1: Device A uploads its copy; Device B pulls Device A's copy and auto-deduplicates immediately.
	must(t, devA, false, "webdav.sync", map[string]any{"mode": "sync"})
	must(t, devB, false, "webdav.sync", map[string]any{"mode": "sync"})

	bFavs1, err := list[Favorite](context.Background(), devB.store, "favorite")
	if err != nil || len(bFavs1) != 1 {
		t.Fatalf("expected Device B to auto-deduplicate to 1 favorite immediately after sync, got %d: %+v (err %v)", len(bFavs1), bFavs1, err)
	}
	if !hasFavoriteTag(bFavs1[0].Tags, "A端") || !hasFavoriteTag(bFavs1[0].Tags, "B端") {
		t.Fatalf("expected merged tags on Device B winner, got %+v", bFavs1[0].Tags)
	}

	// Round 2: Device B pushes its dedup tombstone; Device A syncs and converges to the exact same single ID.
	must(t, devB, false, "webdav.sync", map[string]any{"mode": "sync"})
	must(t, devA, false, "webdav.sync", map[string]any{"mode": "sync"})

	aFavs, err := list[Favorite](context.Background(), devA.store, "favorite")
	if err != nil || len(aFavs) != 1 {
		t.Fatalf("expected Device A to converge to 1 favorite, got %d: %+v (err %v)", len(aFavs), aFavs, err)
	}
	bFavs2, err := list[Favorite](context.Background(), devB.store, "favorite")
	if err != nil || len(bFavs2) != 1 {
		t.Fatalf("expected Device B to stay at 1 favorite, got %d: %+v (err %v)", len(bFavs2), bFavs2, err)
	}
	if aFavs[0].ID != bFavs2[0].ID {
		t.Fatalf("expected Device A and Device B to converge on identical ID, got A=%s B=%s", aFavs[0].ID, bFavs2[0].ID)
	}

	// Round 3: Follow-up sync on both devices must be a clean no-op (no ping-pong loop).
	repA3 := must(t, devA, false, "webdav.sync", map[string]any{"mode": "sync"}).(WebDAVSyncReport)
	repB3 := must(t, devB, false, "webdav.sync", map[string]any{"mode": "sync"}).(WebDAVSyncReport)
	if repA3.Uploaded != 0 || repA3.Downloaded != 0 || repA3.Deleted != 0 ||
		repB3.Uploaded != 0 || repB3.Downloaded != 0 || repB3.Deleted != 0 {
		t.Fatalf("expected steady no-op after convergence, got A=%+v B=%+v", repA3, repB3)
	}
}
