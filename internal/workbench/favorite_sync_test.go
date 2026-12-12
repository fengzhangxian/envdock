package workbench

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFavoriteOneWayIncrementalSyncAndDedup(t *testing.T) {
	s, _ := setup(t)
	// 先手工创建一条已有收藏（用于验证绝不重复且绝不覆盖用户手动编辑的内容）
	must(t, s, false, "favorite.save", map[string]any{
		"name": "我改过的 GitHub", "url": "https://github.com/", "group": "自建分组", "tags": []string{"手动"},
	})

	fakeLocal := t.TempDir()
	t.Setenv("LOCALAPPDATA", fakeLocal)

	// 1. 构造 Chrome 书签 + Chrome Infinity 扩展数据（含重叠 URL：github.com 和 codeup.aliyun.com）
	chromeDefault := filepath.Join(fakeLocal, "Google", "Chrome", "User Data", "Default")
	leveldbDir := filepath.Join(chromeDefault, "Local Storage", "leveldb")
	if err := os.MkdirAll(leveldbDir, 0700); err != nil {
		t.Fatal(err)
	}

	bmPath := filepath.Join(chromeDefault, "Bookmarks")
	bm1 := `{"roots":{"bookmark_bar":{"type":"folder","name":"书签栏","children":[
		{"type":"url","name":"GitHub","url":"https://github.com"},
		{"type":"url","name":"云效书签","url":"https://codeup.aliyun.com"},
		{"type":"folder","name":"工作","children":[
			{"type":"url","name":"Go 官网","url":"https://go.dev"}
		]}
	]}}}`
	if err := os.WriteFile(bmPath, []byte(bm1), 0600); err != nil {
		t.Fatal(err)
	}

	extKey := []byte("_chrome-extension://dbfmnekepjoapopniengjbcpnbljalfg\x00\x01store-site")
	inf1 := append([]byte{1}, []byte(`{"sites":[[{"name":"框架工具","children":[
		{"type":"web","name":"云效 Infinity","target":"https://codeup.aliyun.com/"},
		{"type":"web","name":"Hutool","target":"https://hutool.cn"}
	]}]]}`)...)
	if err := os.WriteFile(filepath.Join(leveldbDir, "000001.log"), buildTestLevelDBLog(1, []struct {
		deleted bool
		key     []byte
		val     []byte
	}{{key: extKey, val: inf1}}), 0600); err != nil {
		t.Fatal(err)
	}

	// 第一次同步：github.com 已存在被跳过；codeup 跨源去重合并为 1 条（优先 Infinity 名称/分组并合并两来源标签）；新增 codeup + go.dev + hutool = 3 条
	st1 := must(t, s, false, "favorite.syncNow", map[string]any{}).(FavoriteSyncStatus)
	if st1.Running || st1.LastAdded != 3 || st1.LastSkipped != 1 || st1.LastTotal != 4 {
		t.Fatalf("first sync status = %+v, want running=false added=3 skipped=1 total=4", st1)
	}

	// 核对用户手工收藏未被覆盖，且跨源重叠项只存 1 条并保留双标签
	all, err := list[Favorite](t.Context(), s.store, "favorite")
	if err != nil || len(all) != 4 {
		t.Fatalf("favorites after sync 1 = %+v (err %v)", all, err)
	}
	var hutoolID, githubID string
	for _, fav := range all {
		switch canonicalURL(fav.URL) {
		case "https://github.com":
			githubID = fav.ID
			if fav.Name != "我改过的 GitHub" || fav.Group != "自建分组" {
				t.Fatalf("existing manual favorite was modified: %+v", fav)
			}
		case "https://codeup.aliyun.com":
			if fav.Name != "云效 Infinity" || fav.Group != "框架工具" || len(fav.Tags) != 2 {
				t.Fatalf("cross-source merged favorite = %+v", fav)
			}
		case "https://hutool.cn":
			hutoolID = fav.ID
		}
	}
	if hutoolID == "" || githubID == "" {
		t.Fatal("expected Hutool and GitHub to exist")
	}

	// 2. 用户在 EnvDock 手动删除 Hutool（刚同步的）与 GitHub（同步前已存在的），验证再次同步都不会“复活”
	must(t, s, false, "favorite.delete", map[string]any{"ids": []string{hutoolID, githubID}})

	// 同时在 Chrome 书签新增一个全新站点，验证纯增量同步只新增这一条
	bm2 := `{"roots":{"bookmark_bar":{"type":"folder","name":"书签栏","children":[
		{"type":"url","name":"GitHub","url":"https://github.com"},
		{"type":"url","name":"云效书签","url":"https://codeup.aliyun.com"},
		{"type":"url","name":"全新站点","url":"https://new-site.example.com"},
		{"type":"folder","name":"工作","children":[
			{"type":"url","name":"Go 官网","url":"https://go.dev"}
		]}
	]}}}`
	if err := os.WriteFile(bmPath, []byte(bm2), 0600); err != nil {
		t.Fatal(err)
	}

	st2 := must(t, s, false, "favorite.syncNow", map[string]any{}).(FavoriteSyncStatus)
	if st2.Running || st2.LastAdded != 1 || st2.LastSkipped != 4 || st2.IgnoredCount != 2 {
		t.Fatalf("second incremental sync status = %+v, want running=false added=1 skipped=4 ignored=2", st2)
	}

	// 2b. 用户手动重新保存 GitHub 后，应自动从忽略列表中移除（ignored 降为 1）
	must(t, s, false, "favorite.save", map[string]any{
		"name": "重新加回 GitHub", "url": "https://github.com", "group": "自建分组",
	})
	stAfterSave := must(t, s, false, "favorite.syncStatus", map[string]any{}).(FavoriteSyncStatus)
	if stAfterSave.IgnoredCount != 1 {
		t.Fatalf("ignored count after manual re-save = %d, want 1", stAfterSave.IgnoredCount)
	}

	// 3. 重置忽略记录后再次同步，Hutool 可重新被增量导回
	stReset := must(t, s, false, "favorite.syncResetIgnored", map[string]any{}).(FavoriteSyncStatus)
	if stReset.IgnoredCount != 0 {
		t.Fatalf("ignored count after reset = %d, want 0", stReset.IgnoredCount)
	}
	st3 := must(t, s, false, "favorite.syncNow", map[string]any{}).(FavoriteSyncStatus)
	if st3.LastAdded != 1 {
		t.Fatalf("third sync after reset = %+v, want added=1 (Hutool restored)", st3)
	}

	// 4. 验证同步设置保存与校验
	saved := must(t, s, false, "settings.save", map[string]any{"patch": map[string]any{
		"favoriteSyncEnabled":         true,
		"favoriteSyncIntervalMinutes": 15,
		"favoriteSyncChromeBookmarks": true,
		"favoriteSyncChromeInfinity":  true,
	}}).(Settings)
	if !saved.FavoriteSyncEnabled || saved.FavoriteSyncIntervalMinutes != 15 {
		t.Fatalf("saved sync settings = %+v", saved)
	}
	if _, err := invoke(t, s, false, "settings.save", map[string]any{"patch": map[string]any{"favoriteSyncIntervalMinutes": 2}}); err == nil {
		t.Fatal("expected validation failure for interval < 5 minutes")
	}
}

func TestFavoriteMultiBrowserAndRealTimeFileWatchSync(t *testing.T) {
	s, p := setup(t)
	s.syncWatchDebounce = 80 * time.Millisecond

	fakeLocal := t.TempDir()
	t.Setenv("LOCALAPPDATA", fakeLocal)

	// 1. Create Edge, Ego Lite (Citro Labs\ego lite\User Data\Profile 5), and an auto-discovered Chromium browser.
	edgeDir := filepath.Join(fakeLocal, "Microsoft", "Edge", "User Data", "Default")
	egoDir := filepath.Join(fakeLocal, "Citro Labs", "ego lite", "User Data", "Profile 5")
	customUserData := filepath.Join(fakeLocal, "CustomBrowser", "User Data")
	customDir := filepath.Join(customUserData, "Default")
	for _, d := range []string{edgeDir, egoDir, customDir} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(customUserData, "Local State"), []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}

	writeBM := func(dir, name, url string) {
		bm := `{"roots":{"bookmark_bar":{"type":"folder","name":"书签栏","children":[{"type":"url","name":"` + name + `","url":"` + url + `"}]}}}`
		tmp := filepath.Join(dir, "Bookmarks.tmp")
		dst := filepath.Join(dir, "Bookmarks")
		if err := os.WriteFile(tmp, []byte(bm), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, dst); err != nil {
			t.Fatal(err)
		}
	}
	writeBM(edgeDir, "Edge Docs", "https://edge-docs.example.com")
	writeBM(egoDir, "Ego Portal", "https://ego-portal.example.com")
	writeBM(customDir, "Custom Site", "https://custom-browser.example.com")

	// Verify all 3 browsers are auto-discovered in syncStatus.
	st0 := must(t, s, false, "favorite.syncStatus", map[string]any{}).(FavoriteSyncStatus)
	foundIDs := map[string]bool{}
	for _, b := range st0.AvailableBrowsers {
		foundIDs[b.ID] = true
	}
	for _, wantID := range []string{"edge", "ego-lite", "custombrowser"} {
		if !foundIDs[wantID] {
			t.Fatalf("expected browser %q in AvailableBrowsers, got %+v", wantID, st0.AvailableBrowsers)
		}
	}

	// Enable real-time watch mode for Edge + Ego Lite + CustomBrowser.
	must(t, s, false, "settings.save", map[string]any{"patch": map[string]any{
		"favoriteSyncEnabled":         true,
		"favoriteSyncMode":            "watch",
		"favoriteSyncBrowsers":        []string{"edge", "ego-lite", "custombrowser"},
		"favoriteSyncChromeBookmarks": true,
		"favoriteSyncChromeInfinity":  true,
	}})

	watchCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.RunFavoriteSync(watchCtx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	// Wait for initial startup sync + active Win32 directory watcher.
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		st := must(t, s, false, "favorite.syncStatus", map[string]any{}).(FavoriteSyncStatus)
		if st.Watching && st.WatchedDirs >= 3 && st.LastTotal >= 3 {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	stReady := must(t, s, false, "favorite.syncStatus", map[string]any{}).(FavoriteSyncStatus)
	if !stReady.Watching || stReady.WatchedDirs < 3 {
		t.Fatalf("expected active watcher with >=3 dirs, got %+v", stReady)
	}

	// Now atomically update Ego Lite's Bookmarks with a brand-new URL and verify REAL-TIME sync picks it up automatically!
	egoBM2 := `{"roots":{"bookmark_bar":{"type":"folder","name":"书签栏","children":[
		{"type":"url","name":"Ego Portal","url":"https://ego-portal.example.com"},
		{"type":"url","name":"实时新增书签","url":"https://realtime-ego.example.com"}
	]}}}`
	tmp := filepath.Join(egoDir, "Bookmarks.tmp")
	if err := os.WriteFile(tmp, []byte(egoBM2), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(egoDir, "Bookmarks")); err != nil {
		t.Fatal(err)
	}

	foundRealtime := false
	deadline2 := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline2) {
		favs, err := list[Favorite](t.Context(), s.store, "favorite")
		if err == nil {
			for _, f := range favs {
				if canonicalURL(f.URL) == "https://realtime-ego.example.com" {
					foundRealtime = true
					break
				}
			}
		}
		if foundRealtime {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !foundRealtime {
		stNow := must(t, s, false, "favorite.syncStatus", map[string]any{}).(FavoriteSyncStatus)
		t.Fatalf("real-time file watcher did not sync new Ego Lite bookmark in time; status=%+v", stNow)
	}
	if p.favoritesSyncedAdded == 0 {
		t.Fatal("expected NotifyFavoritesSynced to be invoked after real-time sync")
	}
}
