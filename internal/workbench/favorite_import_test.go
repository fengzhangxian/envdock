package workbench

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func testChromeProfileDir(base, profile string) string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(base, "Google", "Chrome", profile)
	}
	return filepath.Join(base, "Google", "Chrome", "User Data", profile)
}

func testEdgeProfileDir(base, profile string) string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(base, "Microsoft Edge", profile)
	}
	return filepath.Join(base, "Microsoft", "Edge", "User Data", profile)
}

func TestParseInfinityBackupVariants(t *testing.T) {
	t.Run("Infinity Pro paged sites with folders and built-in widgets", func(t *testing.T) {
		raw := []byte(`{
			"version": "10.0",
			"data": {
				"site": {
					"sites": [
						[
							{"type": "web", "name": "GitHub", "target": "https://github.com", "src": "https://cdn.example/icon.png"},
							{"type": "app", "name": "天气", "target": "infinity://weather"},
							{"type": "folder", "name": "框架工具", "children": [
								{"type": "web", "name": "Hutool", "target": "https://hutool.cn"},
								{"type": "web", "name": "Arthas", "url": "arthas.aliyun.com/doc"}
							]}
						],
						[
							{"type": "web", "name": "Gitee 企业版", "target": "https://gitee.com/enterprises"}
						]
					]
				}
			}
		}`)
		items, skipped, err := parseInfinityBackup(raw)
		if err != nil {
			t.Fatalf("parseInfinityBackup failed: %v", err)
		}
		if len(items) != 4 || skipped != 1 {
			t.Fatalf("got %d items (skipped %d), want 4 items (skipped 1): %+v", len(items), skipped, items)
		}
		if items[0].Group != "Infinity" || items[0].URL != "https://github.com" {
			t.Fatalf("unexpected root item: %+v", items[0])
		}
		if items[1].Group != "框架工具" || items[2].Group != "框架工具" || items[2].URL != "https://arthas.aliyun.com/doc" {
			t.Fatalf("unexpected folder items: %+v %+v", items[1], items[2])
		}
	})

	t.Run("Web node with empty children array is not misclassified as folder", func(t *testing.T) {
		raw := []byte(`{"sites":[{"type":"web","name":"带空子数组站点","target":"https://example.org/app","children":[]}]}`)
		items, _, err := parseInfinityBackup(raw)
		if err != nil || len(items) != 1 || items[0].Name != "带空子数组站点" {
			t.Fatalf("empty children web node got (%+v, %v)", items, err)
		}
	})

	t.Run("Legacy flat sites array", func(t *testing.T) {
		raw := []byte(`{"sites":[{"type":"site","name":"Doc","target":"https://example.org/docs"}]}`)
		items, _, err := parseInfinityBackup(raw)
		if err != nil || len(items) != 1 || items[0].Name != "Doc" {
			t.Fatalf("legacy parse got (%+v, %v)", items, err)
		}
	})

	t.Run("Infinity bgText custom icon label and zero-width cleanup", func(t *testing.T) {
		raw := []byte(`{"sites":[[
			{"type":"web","bgType":"color","bgText":"星舵\n管理后台","name":"StarHelm Relay · 运维控制台","target":"https://www.fengzx.net/starhelm-relay/admin/"},
			{"type":"web","bgType":"color","bgText":"赢他生\n产网关","name":"apigw route table","target":"https://apigw-web.pro.yingta.ai/"},
			{"type":"web","bgType":"color","bgText":"Cl","name":"Claude Code 平台","target":"https://claude.example.com/"},
			{"type":"web","bgType":"color","bgText":"Minimax","name":"账户钱包 - MiniMax 开放平台","target":"https://platform.minimax.cn/"},
			{"type":"web","bgType":"color","bgText":"阿里云服务器","name":"","target":"https://ecs.aliyun.com/"},
			{"type":"web","bgType":"image","bgText":"隐藏文案","name":"图片图标站点","target":"https://img.example.com/"},
			{"type":"web","bgType":"color","bgText":"","name":"\u200b\u202c\ufeff\u2061\u2062Darwin 需求池","target":"https://alidocs.dingtalk.com/i/nodes/test"}
		]]}`)
		items, _, err := parseInfinityBackup(raw)
		if err != nil {
			t.Fatalf("parseInfinityBackup failed: %v", err)
		}
		if len(items) != 7 {
			t.Fatalf("got %d items, want 7: %+v", len(items), items)
		}
		if items[0].Name != "星舵管理后台" || items[0].Description != "StarHelm Relay · 运维控制台" {
			t.Fatalf("item[0] = %+v", items[0])
		}
		if items[1].Name != "赢他生产网关" || items[1].Description != "apigw route table" {
			t.Fatalf("item[1] = %+v", items[1])
		}
		if items[2].Name != "Claude Code 平台" || items[2].Description != "" {
			t.Fatalf("short ASCII bgText should not replace name: %+v", items[2])
		}
		if items[3].Name != "账户钱包 - MiniMax 开放平台" || items[3].Description != "" {
			t.Fatalf("contained bgText should not replace name: %+v", items[3])
		}
		if items[4].Name != "阿里云服务器" || items[4].Description != "" {
			t.Fatalf("empty name should fall back to bgText: %+v", items[4])
		}
		if items[5].Name != "图片图标站点" || items[5].Description != "" {
			t.Fatalf("image icon bgText should not replace name: %+v", items[5])
		}
		if items[6].Name != "Darwin 需求池" {
			t.Fatalf("zero-width runes were not stripped: %q", items[6].Name)
		}
	})
}

func TestParseChromiumBookmarks(t *testing.T) {
	raw := []byte(`{
		"roots": {
			"bookmark_bar": {
				"type": "folder",
				"name": "书签栏",
				"children": [
					{"type": "url", "name": "根目录站点", "url": "https://root.example.com"},
					{"type": "url", "name": "内部页", "url": "chrome://settings"},
					{
						"type": "folder",
						"name": "工作台",
						"children": [
							{"type": "url", "name": "云效", "url": "https://codeup.aliyun.com/"},
							{
								"type": "folder",
								"name": "监控",
								"children": [
									{"type": "url", "name": "Grafana", "url": "https://grafana.example.com"}
								]
							}
						]
					}
				]
			}
		}
	}`)
	items, skipped, err := parseChromiumBookmarks(raw)
	if err != nil {
		t.Fatalf("parseChromiumBookmarks failed: %v", err)
	}
	if len(items) != 3 || skipped != 1 {
		t.Fatalf("got %d items (skipped %d), want 3 (skipped 1): %+v", len(items), skipped, items)
	}
	if items[0].Group != "" || items[1].Group != "工作台" || items[2].Group != "工作台 / 监控" {
		t.Fatalf("unexpected groups: %+v", items)
	}
}

func TestParseNetscapeBookmarkHTML(t *testing.T) {
	raw := []byte(`<!DOCTYPE NETSCAPE-Bookmark-file-1>
<META HTTP-EQUIV="Content-Type" CONTENT="text/html; charset=UTF-8">
<TITLE>Bookmarks</TITLE>
<H1>Bookmarks</H1>
<DL><p>
  <DT><H3>书签栏</H3>
  <DL><p>
    <DT><H3>开发常用</H3>
    <DL><p>
      <DT><A HREF="https://pkg.go.dev/">Go Docs</A>
      <DT><A HREF="javascript:void(0)">Bookmarklet</A>
    </DL><p>
    <DT><A HREF="https://example.com/tool">工具箱</A>
  </DL><p>
</DL><p>`)
	items, skipped, err := parseNetscapeBookmarkHTML(raw)
	if err != nil {
		t.Fatalf("parseNetscapeBookmarkHTML failed: %v", err)
	}
	if len(items) != 2 || skipped != 1 {
		t.Fatalf("got %d items (skipped %d): %+v", len(items), skipped, items)
	}
	if items[0].Name != "Go Docs" || items[0].Group != "开发常用" || items[1].Group != "" {
		t.Fatalf("unexpected HTML bookmark items: %+v", items)
	}
}

func TestFavoriteImportDiscoverParseAndCommit(t *testing.T) {
	s, p := setup(t)
	// 先存入一条已有收藏，验证去重与覆盖
	must(t, s, false, "favorite.save", map[string]any{
		"name": "旧 GitHub", "url": "https://github.com/", "group": "常用", "tags": []string{"原有"},
	})

	// 模拟本机 Chrome 书签目录
	fakeLocalAppData := t.TempDir()
	t.Setenv("LOCALAPPDATA", fakeLocalAppData)
	profileDir := testChromeProfileDir(fakeLocalAppData, "Default")
	if err := os.MkdirAll(profileDir, 0700); err != nil {
		t.Fatal(err)
	}
	bmData := `{"roots":{"bookmark_bar":{"type":"folder","name":"书签栏","children":[
		{"type":"url","name":"GitHub","url":"https://github.com"},
		{"type":"url","name":"Go 官网","url":"https://go.dev"}
	]}}}`
	bmPath := filepath.Join(profileDir, "Bookmarks")
	if err := os.WriteFile(bmPath, []byte(bmData), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profileDir, "Preferences"), []byte(`{"profile":{"name":"工作配置"}}`), 0600); err != nil {
		t.Fatal(err)
	}

	sourcesResp := must(t, s, false, "favorite.importSources", map[string]any{}).(map[string]any)
	sources := sourcesResp["items"].([]BrowserBookmarkSource)
	if len(sources) != 1 || sources[0].Browser != "Chrome" || sources[0].Profile != "工作配置" || sources[0].Count != 2 {
		t.Fatalf("unexpected browser sources: %+v", sources)
	}

	preview := must(t, s, false, "favorite.importParse", map[string]any{"source": "browser", "path": bmPath}).(ImportPreview)
	if len(preview.Items) != 2 || preview.DuplicateCount != 1 || preview.DefaultTag != "Chrome 书签" {
		t.Fatalf("unexpected preview: %+v", preview)
	}

	// skip 模式：跳过重复 GitHub，仅新增 Go 官网
	resSkip := must(t, s, false, "favorite.importCommit", map[string]any{
		"items": preview.Items, "mode": "skip", "defaultTag": preview.DefaultTag,
	}).(map[string]any)
	if resSkip["added"] != 1 || resSkip["updated"] != 0 || resSkip["skipped"] != 1 {
		t.Fatalf("skip commit result = %+v", resSkip)
	}

	// overwrite 模式：通过 Infinity 文件导入并覆盖 GitHub
	infPath := filepath.Join(t.TempDir(), "my.infinity")
	if err := os.WriteFile(infPath, []byte(`{"sites":[{"type":"web","name":"新 GitHub","target":"https://github.com"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	p.path = infPath
	infPreview := must(t, s, false, "favorite.importParse", map[string]any{"source": "infinity"}).(ImportPreview)
	resOverwrite := must(t, s, false, "favorite.importCommit", map[string]any{
		"items": infPreview.Items, "mode": "overwrite", "defaultTag": "Infinity，研发常用",
	}).(map[string]any)
	if resOverwrite["added"] != 0 || resOverwrite["updated"] != 1 {
		t.Fatalf("overwrite commit result = %+v", resOverwrite)
	}

	// 验证含 NUL 字节的名称被安全清洗且不影响备份导出校验
	must(t, s, false, "favorite.importCommit", map[string]any{
		"items": []ImportCandidate{{Name: "带\x00空字节", URL: "https://clean.example.com", Group: "测试\x00组"}},
		"mode":  "skip",
	})
	p.path = filepath.Join(t.TempDir(), "import-backup.envdock")
	must(t, s, false, "backup.export", map[string]string{"password": "testing-only-backup"})

	// 核对最终收藏列表：共 3 条，GitHub 已更新名称且合并原标签 + 中英文逗号拆分的两个新标签
	all, err := list[Favorite](t.Context(), s.store, "favorite")
	if err != nil || len(all) != 3 {
		t.Fatalf("final favorites = %+v (err %v)", all, err)
	}
	foundGH := false
	for _, fav := range all {
		if canonicalURL(fav.URL) == "https://github.com" {
			foundGH = true
			if fav.Name != "新 GitHub" || len(fav.Tags) != 3 {
				t.Fatalf("overwritten GitHub = %+v", fav)
			}
		}
	}
	if !foundGH {
		t.Fatal("GitHub favorite missing after overwrite")
	}
}
