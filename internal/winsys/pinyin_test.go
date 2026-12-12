package winsys

import (
	"context"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestExpandEverythingPinyinQuery(t *testing.T) {
	cases := []struct {
		name         string
		in           string
		wantUnchange bool
		mustContain  []string
		mustNotHave  []string
	}{
		{
			name:        "full_pinyin_zhoubao",
			in:          "zhoubao",
			mustContain: []string{"<zhoubao|regex:", "周", "报"},
		},
		{
			name:        "ambiguous_fangan_both_splits",
			in:          "fangan",
			mustContain: []string{"<fangan|regex:", "方", "案", "反", "感"},
		},
		{
			name:        "fuzzy_sound_yinta_matches_yingta",
			in:          "yinta",
			mustContain: []string{"<yinta|regex:", "赢", "他"},
		},
		{
			name:        "fuzzy_v_u_luse",
			in:          "luse",
			mustContain: []string{"<luse|regex:", "绿", "色"},
		},
		{
			name:        "polyphone_chongqi",
			in:          "chongqi",
			mustContain: []string{"<chongqi|regex:", "重", "启"},
		},
		{
			name:        "mixed_full_and_initial_zhoub",
			in:          "zhoub",
			mustContain: []string{"<zhoub|regex:", "周", "报"},
		},
		{
			name:        "mixed_consonant_zhb",
			in:          "zhb",
			mustContain: []string{"<zhb|regex:", "周", "报"},
		},
		{
			name:        "initials_zb",
			in:          "zb",
			mustContain: []string{"<zb|regex:", "周", "报"},
		},
		{
			name:        "initials_wxkfgj",
			in:          "wxkfgj",
			mustContain: []string{"<wxkfgj|regex:", "微", "信", "开", "发", "工", "具"},
		},
		{
			name:        "multi_token_keeps_extension_literal",
			in:          "zb docx",
			mustContain: []string{"<zb|regex:", " docx"},
			mustNotHave: []string{"<docx|regex:"},
		},
		{
			name:        "dotted_filename_zhoubao_docx",
			in:          "zhoubao.docx",
			mustContain: []string{"<zhoubao|regex:", " .docx"},
		},
		{
			name:        "mixed_alnum_zb2026",
			in:          "zb2026",
			mustContain: []string{"<zb|regex:", " 2026"},
		},
		{
			name:        "modifier_ext_preserved",
			in:          "ext:pdf zhoubao",
			mustContain: []string{"ext:pdf <zhoubao|regex:"},
		},
		{
			name:         "single_letter_unchanged",
			in:           "a",
			wantUnchange: true,
		},
		{
			name:         "pure_chinese_unchanged",
			in:           "周报",
			wantUnchange: true,
		},
		{
			name:         "advanced_regex_unchanged",
			in:           "regex:^foo.*bar$",
			wantUnchange: true,
		},
		{
			name:         "quoted_phrase_unchanged",
			in:           `"my file"`,
			wantUnchange: true,
		},
		{
			name:         "hyphenated_identifier_unchanged",
			in:           "app-config",
			wantUnchange: true,
		},
		{
			name:         "english_words_do_not_blow_up_to_6_initials",
			in:           "docker",
			wantUnchange: true,
		},
		{
			name:         "english_chrome_unchanged",
			in:           "chrome",
			wantUnchange: true,
		},
		{
			name:         "english_geek_unchanged",
			in:           "geek",
			wantUnchange: true,
		},
		{
			name:         "english_geek_exe_unchanged",
			in:           "geek.exe",
			wantUnchange: true,
		},
		{
			name:         "english_code_exe_unchanged",
			in:           "code.exe",
			wantUnchange: true,
		},
		{
			name:         "english_bin_exe_unchanged",
			in:           "bin.exe",
			wantUnchange: true,
		},
		{
			name:         "english_4letter_words_unchanged",
			in:           "node",
			wantUnchange: true,
		},
		{
			name:         "english_tool_unchanged",
			in:           "tool",
			wantUnchange: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ExpandEverythingPinyinQuery(tc.in)
			if tc.wantUnchange {
				if got != tc.in {
					t.Fatalf("got %q; want unchanged %q", got, tc.in)
				}
				return
			}
			if got == tc.in {
				t.Fatalf("expected %q to expand, got unchanged", tc.in)
			}
			for _, sub := range tc.mustContain {
				if !strings.Contains(got, sub) {
					t.Errorf("expanded(%q) missing %q (len=%d)", tc.in, sub, len(got))
				}
			}
			for _, bad := range tc.mustNotHave {
				if strings.Contains(got, bad) {
					t.Errorf("expanded(%q) unexpectedly contained %q", tc.in, bad)
				}
			}
			// Every regex: segment must never contain an ungrouped '|' inside its pattern.
			if strings.Contains(got, "regex:(") && strings.Contains(got, "|") {
				t.Errorf("unexpected '|' inside parenthesized regex: %q", got)
			}
		})
	}
}

func TestEverythingLivePinyinQueryIfRunning(t *testing.T) {
	st := DetectEverything("")
	if !st.Available {
		t.Skip("Everything not running on test machine")
	}
	for _, q := range []string{"zhoubao", "zb", "zhoub", "zb docx"} {
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		t0 := time.Now()
		res, err := QueryEverything(ctx, q, 0, 10, "")
		elapsed := time.Since(t0)
		cancel()
		if err != nil {
			t.Fatalf("QueryEverything(%q) failed after %v: %v", q, elapsed, err)
		}
		if !res.Available {
			t.Fatalf("QueryEverything(%q) reported unavailable", q)
		}
		t.Logf("live Everything %q -> total=%d items=%d in %v", q, res.Total, len(res.Items), elapsed.Round(time.Millisecond))
	}
}

func TestScoreEnglishFuzzyAndQueryBuilder(t *testing.T) {
	// 1. Positive English fuzzy queries with >= 3 consecutive matched characters.
	positives := []struct {
		name  string
		query string
	}{
		{"quicksearch.js", "quickjs"},
		{"quicksearch.js", "quick"},
		{"EnvDock-v0.3.4-windows-amd64-setup.exe", "envsetup"},
		{"EnvDock-v0.3.4-windows-amd64-setup.exe", "edsetup"},
		{"EnvDock.exe", "dockexe"},
		{"env-dock.exe", "envdock"},
		{"README.md", "readmd"},
		{"README.md", "readme"},
		{"config.json", "confjson"},
		{"package.json", "packjson"},
		{"package.json", "pjson"},
		{"docker-compose.yml", "dockcomp"},
		{"shellhook_windows.go", "shhook"},
		{"shellhook_windows.go", "shellwin"},
		{"OrderController.java", "ordcont"},
		{"build-windows.ps1", "buildwin"},
		{"EnvDock-v0.3.4-windows-amd64-setup.exe", "env setup"},
	}
	for _, tc := range positives {
		sc, ok := ScoreEnglishFuzzy(tc.name, tc.query)
		if !ok || sc < 22 {
			t.Errorf("ScoreEnglishFuzzy(%q, %q) = (%d, %v), want matched", tc.name, tc.query, sc, ok)
		}
	}

	// 2. Ranking sanity: exact > dual >=3 run > word-start broken run.
	scExact, _ := ScoreEnglishFuzzy("build-windows.ps1", "build-windows")
	scDualRun, _ := ScoreEnglishFuzzy("build-windows.ps1", "buildwin")
	scWordBroken, _ := ScoreEnglishFuzzy("BUILD_WITH_INSTALL_RPATH.rst", "buildwin")
	if !(scExact > scDualRun && scDualRun > scWordBroken) {
		t.Errorf("ranking order wrong: exact=%d dualRun=%d wordBroken=%d", scExact, scDualRun, scWordBroken)
	}

	// 3. Strict >= 3 consecutive letter gate & non-boundary singleton rejection.
	negatives := []struct {
		name  string
		query string
	}{
		{"xxexxxdxxxoxxxk.log", "edok"},
		{"everforest-dark-sB-x3p7T.js", "evdk"},
		{"queued-message-list-WjZ6b09s.js", "qsjs"},
		{"build_mingw.cmake.in", "buildwin"},
		{"DownloadClickExceptionHandler.java", "dockexe"},
		{"scrollbar_handle_holo_dark.9.png", "shhook"},
		{"config.json", "cfg"},
		{"package.json", "pkg"},
	}
	for _, tc := range negatives {
		if sc, ok := ScoreEnglishFuzzy(tc.name, tc.query); ok {
			t.Errorf("expected ScoreEnglishFuzzy(%q, %q) to be rejected (<3 consecutive or noisy), got score=%d", tc.name, tc.query, sc)
		}
	}

	// 4. Everything English fuzzy query builder.
	fq3, ok := BuildEverythingEnglishFuzzyQuery("buildwin", FileSearchRules{ExcludeNoise: true}, EnglishFuzzyAnchor3)
	if !ok || !strings.Contains(fq3, "bui*l*d*w*i*n*") {
		t.Fatalf("BuildEverythingEnglishFuzzyQuery(buildwin, Anchor3) = (%q, %v)", fq3, ok)
	}
	fq1, ok := BuildEverythingEnglishFuzzyQuery("pjson", FileSearchRules{ExcludeNoise: true}, EnglishFuzzyAnchor1)
	if !ok || !strings.Contains(fq1, "p*j*s*o*n*") || strings.Contains(fq1, "*p*j*s*o*n*") {
		t.Fatalf("BuildEverythingEnglishFuzzyQuery(pjson, Anchor1) = (%q, %v)", fq1, ok)
	}
	fq0, ok := BuildEverythingEnglishFuzzyQuery("dockexe", FileSearchRules{ExcludeNoise: true}, EnglishFuzzyUnanchored)
	if !ok || !strings.Contains(fq0, "*doc*k*e*x*e*") {
		t.Fatalf("BuildEverythingEnglishFuzzyQuery(dockexe, Unanchored) = (%q, %v)", fq0, ok)
	}
	// <= 3 char tokens stay exact-only (no wildcard fuzzy query).
	for _, shortQ := range []string{"a", "ab", "cfg", "pkg"} {
		if _, ok := BuildEverythingEnglishFuzzyQuery(shortQ, FileSearchRules{}, EnglishFuzzyAnchor3); ok {
			t.Fatalf("expected short token %q to stay exact-only", shortQ)
		}
	}
	if _, ok := BuildEverythingEnglishFuzzyQuery("周报", FileSearchRules{}, EnglishFuzzyAnchor3); ok {
		t.Fatal("expected Chinese query to skip English fuzzy builder")
	}
}

func TestEverythingLiveEnglishFuzzyQueryIfRunning(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("CI") != "" {
		t.Skip("live Everything query relies on local developer Windows index")
	}
	st := DetectEverything("")
	if !st.Available {
		t.Skip("Everything not running on test machine")
	}
	rules := FileSearchRules{
		PriorityDirs: DefaultPriorityDirs(),
		ExcludeNoise: true,
	}
	cases := []struct {
		query      string
		wantSubstr string
	}{
		{"quickjs", "quicksearch.js"},
		{"envsetup", "EnvDock"},
		{"edsetup", "EnvDock"},
		{"shhook", "shellhook"},
		{"buildwin", "build-windows"},
		{"readmd", "README.md"},
		{"pjson", "package.json"},
		{"dockexe", "EnvDock"},
	}
	for _, tc := range cases {
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		t0 := time.Now()
		res, err := QueryEverythingWithRules(ctx, tc.query, 0, 25, "", rules)
		elapsed := time.Since(t0)
		cancel()
		if err != nil {
			t.Fatalf("QueryEverythingWithRules(%q) failed after %v: %v", tc.query, elapsed, err)
		}
		found := false
		top3 := make([]string, 0, 3)
		for i, it := range res.Items {
			if i < 3 {
				top3 = append(top3, it.Name)
			}
			if strings.Contains(strings.ToLower(it.Name), strings.ToLower(tc.wantSubstr)) {
				found = true
			}
		}
		t.Logf("live English fuzzy %-10q -> total=%-4d items=%-2d time=%-6v top3=%v", tc.query, res.Total, len(res.Items), elapsed.Round(time.Millisecond), top3)
		if !found {
			t.Errorf("live English fuzzy %q did not find expected %q in top %d items: %v", tc.query, tc.wantSubstr, len(res.Items), top3)
		}
	}
}

func TestInMemoryHanziPinyinMatcherAndAnchorHelpers(t *testing.T) {
	rawFiles := []FileSearchItem{
		{Name: "周报_2026.docx", Dir: `D:\work`, Path: `D:\work\周报_2026.docx`},
		{Name: "项目方案.pdf", Dir: `D:\work`, Path: `D:\work\项目方案.pdf`},
		{Name: "反感记录.txt", Dir: `D:\work`, Path: `D:\work\反感记录.txt`},
		{Name: "赢他IoT架构.md", Dir: `D:\work`, Path: `D:\work\赢他IoT架构.md`},
		{Name: "绿色主题配置.json", Dir: `D:\work`, Path: `D:\work\绿色主题配置.json`},
		{Name: "重启服务脚本.ps1", Dir: `D:\work`, Path: `D:\work\重启服务脚本.ps1`},
		{Name: "微信开发者工具.lnk", Dir: `D:\work`, Path: `D:\work\微信开发者工具.lnk`},
	}
	indexed := make([]IndexedHanziFile, 0, len(rawFiles))
	for _, it := range rawFiles {
		idx, ok := PrepareIndexedHanziFile(it)
		if !ok {
			t.Fatalf("PrepareIndexedHanziFile(%q) returned false", it.Name)
		}
		indexed = append(indexed, idx)
	}

	cases := []struct {
		query string
		want  string
	}{
		{"zhoubao", "周报_2026.docx"},
		{"zb", "周报_2026.docx"},
		{"zhoub", "周报_2026.docx"},
		{"zhb", "周报_2026.docx"},
		{"zb docx", "周报_2026.docx"},
		{"zhoubao.docx", "周报_2026.docx"},
		{"zb2026", "周报_2026.docx"},
		{"fangan", "项目方案.pdf"},
		{"fangan", "反感记录.txt"},
		{"ext:pdf fangan", "项目方案.pdf"},
		{"yinta", "赢他IoT架构.md"},
		{"luse", "绿色主题配置.json"},
		{"chongqi", "重启服务脚本.ps1"},
		{"wxkfgj", "微信开发者工具.lnk"},
		{"项目fa", "项目方案.pdf"},
	}
	for _, tc := range cases {
		compiled, ok := CompileHanziPinyinQuery(tc.query)
		if !ok {
			t.Fatalf("CompileHanziPinyinQuery(%q) = false, want true", tc.query)
		}
		found := false
		for i := range indexed {
			if compiled.Match(&indexed[i]) && indexed[i].Item.Name == tc.want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("in-memory Hanzi matcher for %q did not match %q", tc.query, tc.want)
		}
	}

	// English filenames must NOT trigger Pinyin compilation.
	for _, nonPinyin := range []string{"geek", "geek.exe", "code.exe", "node", "docker", "chrome"} {
		if _, ok := CompileHanziPinyinQuery(nonPinyin); ok {
			t.Errorf("CompileHanziPinyinQuery(%q) = true, want false", nonPinyin)
		}
	}

	// Anchor query helper checks.
	if q, ok := BuildEverythingAnchorQuery("geek.exe", FileSearchRules{ExcludeNoise: true}); !ok || !strings.HasPrefix(q, "wfn:geek.exe ") {
		t.Fatalf("BuildEverythingAnchorQuery(geek.exe) = (%q, %v)", q, ok)
	}
	if q, ok := BuildEverythingAnchorQuery("geek", FileSearchRules{ExcludeNoise: true}); !ok || !strings.HasPrefix(q, "startwith:geek ") {
		t.Fatalf("BuildEverythingAnchorQuery(geek) = (%q, %v)", q, ok)
	}

	// Prefix narrowing must refuse narrowing when child newly exempts a noise keyword.
	rules := FileSearchRules{ExcludeNoise: true}
	if canNarrowFromParent("te", "temp", rules) {
		t.Fatal("canNarrowFromParent(te -> temp) must be false when ExcludeNoise is active")
	}
	if !canNarrowFromParent("gee", "geek.exe", rules) {
		t.Fatal("canNarrowFromParent(gee -> geek.exe) must be true")
	}
}
