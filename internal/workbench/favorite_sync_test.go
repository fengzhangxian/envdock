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
	chromeDefault := testChromeProfileDir(fakeLocal, "Default")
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
	edgeDir := testEdgeProfileDir(fakeLocal, "Default")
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

func TestFavoriteSyncInfinityBgTextEnrichmentAndDeduplication(t *testing.T) {
	s, _ := setup(t)
	fakeLocal := t.TempDir()
	t.Setenv("LOCALAPPDATA", fakeLocal)

	chromeDefault := testChromeProfileDir(fakeLocal, "Default")
	leveldbDir := filepath.Join(chromeDefault, "Local Storage", "leveldb")
	if err := os.MkdirAll(leveldbDir, 0700); err != nil {
		t.Fatal(err)
	}

	// 1. Pre-populate legacy synced Infinity records (including a duplicate URL and a DingTalk zero-width corrupted name)
	// plus a manually-authored favorite that must never be overwritten.
	must(t, s, false, "favorite.save", map[string]any{
		"name": "StarHelm Relay · 运维控制台", "url": "https://www.fengzx.net/starhelm-relay/admin/", "group": "Infinity", "tags": []string{"Infinity"},
	})
	must(t, s, false, "favorite.save", map[string]any{
		"name": "StarHelm Relay · 运维控制台", "url": "https://www.fengzx.net/starhelm-relay/admin/", "group": "Infinity", "tags": []string{"Infinity", "运维"},
	})
	must(t, s, false, "favorite.save", map[string]any{
		"name": "\u200b\u202c\ufeff\u2061\u2062", "url": "https://alidocs.dingtalk.com/i/nodes/abc", "group": "Infinity", "tags": []string{"Infinity"},
	})
	must(t, s, false, "favorite.save", map[string]any{
		"name": "手工自定义名称", "url": "https://custom.example.com/", "group": "自建", "tags": []string{"手动"},
	})

	extKey := []byte("_chrome-extension://dbfmnekepjoapopniengjbcpnbljalfg\x00\x01store-site")
	writeInf := func(seq uint64, jsonPayload string) {
		val := append([]byte{1}, []byte(jsonPayload)...)
		if err := os.WriteFile(filepath.Join(leveldbDir, "000001.log"), buildTestLevelDBLog(seq, []struct {
			deleted bool
			key     []byte
			val     []byte
		}{{key: extKey, val: val}}), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeInf(1, `{"sites":[[
		{"type":"web","bgType":"color","bgText":"星舵\n管理后台","name":"StarHelm Relay · 运维控制台","target":"https://www.fengzx.net/starhelm-relay/admin/"},
		{"type":"web","bgType":"color","bgText":"","name":"\u200b\ufeff需求池文档","target":"https://alidocs.dingtalk.com/i/nodes/abc"},
		{"type":"web","bgType":"color","bgText":"不会覆盖手工项","name":"Custom Site","target":"https://custom.example.com/"},
		{"type":"web","bgType":"color","bgText":"赢他生\n产网关","name":"apigw route table","target":"https://apigw-web.pro.yingta.ai/"}
	]]}`)

	// Verify syncStatus reports InfinityCount and DuplicateCount.
	st0 := must(t, s, false, "favorite.syncStatus", map[string]any{}).(FavoriteSyncStatus)
	if st0.DuplicateCount != 1 {
		t.Fatalf("duplicate count = %d, want 1", st0.DuplicateCount)
	}
	if len(st0.AvailableBrowsers) != 1 || st0.AvailableBrowsers[0].InfinityCount != 4 {
		t.Fatalf("available browsers = %+v, want InfinityCount=4", st0.AvailableBrowsers)
	}

	// Sync: should auto-deduplicate the two StarHelm rows (preserving merged tags),
	// add apigw (deterministic ID), upgrade StarHelm + DingTalk names, and leave manual favorite untouched.
	st1 := must(t, s, false, "favorite.syncNow", map[string]any{}).(FavoriteSyncStatus)
	if st1.LastAdded != 1 || st1.LastUpdated != 2 || st1.LastSkipped != 1 || st1.LastDeduplicated != 1 || st1.DuplicateCount != 0 || st1.IgnoredCount != 0 {
		t.Fatalf("sync1 status = %+v, want added=1 updated=2 skipped=1 dedup=1 dupCount=0 ignored=0", st1)
	}

	// Also verify explicit manual deduplication works directly on newly created duplicates.
	must(t, s, false, "favorite.save", map[string]any{
		"name": "重复手工项", "url": "https://www.fengzx.net/starhelm-relay/admin/", "group": "Infinity", "tags": []string{"额外标签"},
	})
	stDedup := must(t, s, false, "favorite.syncDeduplicate", map[string]any{}).(FavoriteSyncStatus)
	if stDedup.LastDeduplicated != 1 || stDedup.DuplicateCount != 0 || stDedup.IgnoredCount != 0 {
		t.Fatalf("dedup status = %+v, want lastDeduplicated=1 duplicateCount=0 ignored=0", stDedup)
	}

	// Edit Infinity bgText and sync again: should reflect the new bgText without overwriting manual favorite.
	writeInf(2, `{"sites":[[
		{"type":"web","bgType":"color","bgText":"星舵控制台","name":"StarHelm Relay · 运维控制台","target":"https://www.fengzx.net/starhelm-relay/admin/"},
		{"type":"web","bgType":"color","bgText":"","name":"需求池文档","target":"https://alidocs.dingtalk.com/i/nodes/abc"},
		{"type":"web","bgType":"color","bgText":"不会覆盖手工项","name":"Custom Site","target":"https://custom.example.com/"},
		{"type":"web","bgType":"color","bgText":"赢他生\n产网关","name":"apigw route table","target":"https://apigw-web.pro.yingta.ai/"}
	]]}`)
	st2 := must(t, s, false, "favorite.syncNow", map[string]any{}).(FavoriteSyncStatus)
	if st2.LastAdded != 0 || st2.LastUpdated != 1 {
		t.Fatalf("sync2 after bgText edit = %+v, want added=0 updated=1", st2)
	}

	all, err := list[Favorite](t.Context(), s.store, "favorite")
	if err != nil || len(all) != 4 {
		t.Fatalf("favorites after dedup & edit = %+v (err %v)", all, err)
	}
	byURL := map[string]Favorite{}
	for _, f := range all {
		byURL[canonicalURL(f.URL)] = f
	}
	sh := byURL["https://www.fengzx.net/starhelm-relay/admin/"]
	if sh.Name != "星舵控制台" || sh.Description != "StarHelm Relay · 运维控制台" || !hasFavoriteTag(sh.Tags, "运维") {
		t.Fatalf("StarHelm favorite = %+v", sh)
	}
	dd := byURL["https://alidocs.dingtalk.com/i/nodes/abc"]
	if dd.Name != "需求池文档" {
		t.Fatalf("DingTalk favorite = %+v", dd)
	}
	custom := byURL["https://custom.example.com"]
	if custom.Name != "手工自定义名称" || custom.Group != "自建" {
		t.Fatalf("manual favorite was modified: %+v", custom)
	}
	apigw := byURL["https://apigw-web.pro.yingta.ai"]
	if apigw.ID != syncedFavoriteID("https://apigw-web.pro.yingta.ai") || apigw.Name != "赢他生产网关" || apigw.Description != "apigw route table" {
		t.Fatalf("apigw favorite = %+v", apigw)
	}
}
