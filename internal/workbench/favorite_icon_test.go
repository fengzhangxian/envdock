package workbench

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

// Minimal valid 1x1 PNG bytes for unit testing.
var testTinyPNG = []byte{
	0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
	0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4,
	0x89, 0x00, 0x00, 0x00, 0x0A, 0x49, 0x44, 0x41,
	0x54, 0x78, 0x9C, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0D, 0x0A, 0x2D, 0xB4, 0x00,
	0x00, 0x00, 0x00, 0x49, 0x45, 0x4E, 0x44, 0xAE,
	0x42, 0x60, 0x82,
}

func TestFavoriteFaviconsBrowserDBAndRemoteFallback(t *testing.T) {
	s, _ := setup(t)
	fakeLocal := t.TempDir()
	t.Setenv("LOCALAPPDATA", fakeLocal)

	// 1. 构造本机 Chrome Favicons SQLite 数据库，模拟内网站点图标缓存
	chromeDefault := filepath.Join(fakeLocal, "Google", "Chrome", "User Data", "Default")
	if err := os.MkdirAll(chromeDefault, 0700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(chromeDefault, "Favicons")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE icon_mapping (id INTEGER PRIMARY KEY, page_url TEXT NOT NULL, icon_id INTEGER);
		CREATE TABLE favicon_bitmaps (id INTEGER PRIMARY KEY, icon_id INTEGER NOT NULL, image_data BLOB, width INTEGER DEFAULT 0, height INTEGER DEFAULT 0);
		INSERT INTO icon_mapping (id, page_url, icon_id) VALUES (1, 'http://intranet.local:8080/dashboard', 10);
		INSERT INTO favicon_bitmaps (id, icon_id, image_data, width, height) VALUES (1, 10, ?, 64, 64);
	`, testTinyPNG)
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}

	// 2. 构造本地 HTTP 测试服务（/favicon.ico 404，通过 HTML <link rel="icon"> 返回 PNG）
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/favicon.ico":
			http.NotFound(w, r)
		case "/assets/icon.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(testTinyPNG)
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><head><link rel="icon" href="/assets/icon.png"></head><body>ok</body></html>`))
		}
	}))
	defer srv.Close()

	favLocal := must(t, s, false, "favorite.save", map[string]any{
		"name": "内网面板", "url": "http://intranet.local:8080/dashboard",
	}).(Favorite)
	favRemote := must(t, s, false, "favorite.save", map[string]any{
		"name": "远程站点", "url": srv.URL + "/home",
	}).(Favorite)

	// 阶段 1：仅查本机缓存与浏览器 Favicons DB（不发起远程请求）
	resLocal := must(t, s, false, "favorite.favicons", map[string]any{
		"ids":         []string{favLocal.ID, favRemote.ID},
		"fetchRemote": false,
	}).(map[string]any)
	iconsLocal := resLocal["icons"].(map[string]string)
	if !strings.HasPrefix(iconsLocal[favLocal.ID], "data:image/png;base64,") {
		t.Fatalf("expected Chrome Favicons DB hit for intranet site, got %q", iconsLocal[favLocal.ID])
	}
	if iconsLocal[favRemote.ID] != "" {
		t.Fatalf("expected remote site to wait for fetchRemote=true, got %q", iconsLocal[favRemote.ID])
	}

	// 阶段 2：允许直连抓取远程站点 <link rel="icon"> 并落盘缓存
	resRemote := must(t, s, false, "favorite.favicons", map[string]any{
		"ids":         []string{favRemote.ID},
		"fetchRemote": true,
	}).(map[string]any)
	iconsRemote := resRemote["icons"].(map[string]string)
	if !strings.HasPrefix(iconsRemote[favRemote.ID], "data:image/png;base64,") {
		t.Fatalf("expected remote HTML icon hit, got %q", iconsRemote[favRemote.ID])
	}

	// 验证磁盘缓存生效：停掉测试服务后 fetchRemote=false 仍可直接命中
	srv.Close()
	resCached := must(t, s, false, "favorite.favicons", map[string]any{
		"ids":         []string{favRemote.ID},
		"fetchRemote": false,
	}).(map[string]any)
	iconsCached := resCached["icons"].(map[string]string)
	if !strings.HasPrefix(iconsCached[favRemote.ID], "data:image/png;base64,") {
		t.Fatalf("expected disk cache hit after server closed, got %q", iconsCached[favRemote.ID])
	}

	// 验证 config.favicons 与 quick.favicons 共享同一套三层缓存与浏览器库
	cfgWeb := must(t, s, false, "config.save", map[string]any{
		"name": "内网管理台", "type": "web", "environment": "测试", "address": "http://intranet.local:8080/dashboard",
	}).(Config)
	cfgDB := must(t, s, false, "config.save", map[string]any{
		"name": "本机 Redis", "type": "Redis", "environment": "本机", "address": "127.0.0.1:6379",
	}).(Config)
	resCfg := must(t, s, false, "config.favicons", map[string]any{
		"ids":         []string{cfgWeb.ID, cfgDB.ID},
		"fetchRemote": false,
	}).(map[string]any)
	cfgIcons := resCfg["icons"].(map[string]string)
	if !strings.HasPrefix(cfgIcons[cfgWeb.ID], "data:image/png;base64,") || cfgIcons[cfgDB.ID] != "" {
		t.Fatalf("config.favicons unexpected result: %+v", cfgIcons)
	}
	resQuick := must(t, s, false, "quick.favicons", map[string]any{
		"keys":        []string{"favorite:" + favLocal.ID, "config:" + cfgWeb.ID, "config:" + cfgDB.ID},
		"fetchRemote": false,
	}).(map[string]any)
	quickIcons := resQuick["icons"].(map[string]string)
	if !strings.HasPrefix(quickIcons["favorite:"+favLocal.ID], "data:image/png;base64,") ||
		!strings.HasPrefix(quickIcons["config:"+cfgWeb.ID], "data:image/png;base64,") ||
		quickIcons["config:"+cfgDB.ID] != "" {
		t.Fatalf("quick.favicons unexpected result: %+v", quickIcons)
	}
}

func TestExtractIconLinksFromHTML(t *testing.T) {
	base, _ := url.Parse("https://example.com/app/page")
	doc := []byte(`<!doctype html><html><head>
		<link rel="icon" href="/skip.svg" type="image/svg+xml">
		<link rel="icon" href="http://127.0.0.1:8080/secret.png">
		<link rel="icon" href="http://169.254.169.254/latest/icon.png">
		<link rel="shortcut icon" href="favicon.png">
		<link rel="apple-touch-icon" href="/touch-180.png">
	</head><body></body></html>`)
	links := extractIconLinksFromHTML(doc, base)
	if len(links) != 2 || links[0] != "https://example.com/touch-180.png" || links[1] != "https://example.com/app/favicon.png" {
		t.Fatalf("extractIconLinksFromHTML = %v", links)
	}

	localBase, _ := url.Parse("http://127.0.0.1:3000/dashboard")
	localDoc := []byte(`<html><head><link rel="icon" href="http://127.0.0.1:3000/logo.png"></head></html>`)
	localLinks := extractIconLinksFromHTML(localDoc, localBase)
	if len(localLinks) != 1 || localLinks[0] != "http://127.0.0.1:3000/logo.png" {
		t.Fatalf("same-zone loopback icon should be allowed, got %v", localLinks)
	}
}
