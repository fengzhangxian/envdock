package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"envdock/internal/winsys"
)

func TestSettingsQuickSearchHotkeyDefaultsAndValidation(t *testing.T) {
	t.Run("default is Alt+Space and legacy inherits it", func(t *testing.T) {
		s, _ := setup(t)
		got := must(t, s, false, "settings.get", map[string]any{}).(Settings)
		if got.QuickSearchHotkey != DefaultQuickSearchHotkey {
			t.Fatalf("default QuickSearchHotkey = %q, want %q", got.QuickSearchHotkey, DefaultQuickSearchHotkey)
		}

		// 旧版本设置记录不包含 quickSearchHotkey 字段时，读取应自动补全默认 Alt+Space。
		r, err := record("settings", "desktop", legacySettingsRecord(40))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.store.Put(context.Background(), r); err != nil {
			t.Fatal(err)
		}
		got = must(t, s, false, "settings.get", map[string]any{}).(Settings)
		if got.QuickSearchHotkey != DefaultQuickSearchHotkey {
			t.Fatalf("legacy QuickSearchHotkey = %q, want %q", got.QuickSearchHotkey, DefaultQuickSearchHotkey)
		}
	})

	t.Run("explicit empty disables and survives other saves", func(t *testing.T) {
		s, p := setup(t)
		saved := must(t, s, false, "settings.save", map[string]any{"patch": map[string]any{"quickSearchHotkey": ""}}).(Settings)
		if saved.QuickSearchHotkey != "" {
			t.Fatalf("saved QuickSearchHotkey = %q, want empty", saved.QuickSearchHotkey)
		}
		if p.settingsNotified == 0 {
			t.Fatalf("expected quick search settings change notification")
		}
		saved = must(t, s, false, "settings.save", map[string]any{"patch": map[string]any{"fontSize": 15}}).(Settings)
		if saved.QuickSearchHotkey != "" {
			t.Fatalf("disabled QuickSearchHotkey reverted to %q", saved.QuickSearchHotkey)
		}
	})

	t.Run("rejects single key, bare plus, and equivalent modifier aliases", func(t *testing.T) {
		s, _ := setup(t)
		for _, bad := range []string{"K", "+", "Alt+", "+Space", "Ctrl+Alt+"} {
			if _, err := invoke(t, s, false, "settings.save", map[string]any{"patch": map[string]any{"quickSearchHotkey": bad}}); err == nil {
				t.Fatalf("expected rejection for invalid quickSearchHotkey %q", bad)
			}
		}
		must(t, s, false, "settings.save", map[string]any{"patch": map[string]any{"hotkey": "Ctrl+Alt+E"}})
		for _, dup := range []string{"ctrl+alt+e", "Alt+Control+E"} {
			if _, err := invoke(t, s, false, "settings.save", map[string]any{"patch": map[string]any{"quickSearchHotkey": dup}}); err == nil || !strings.Contains(err.Error(), "重复") {
				t.Fatalf("expected duplicate hotkey error for %q, got %v", dup, err)
			}
		}
	})

	t.Run("retries quick hotkey registration when previous startup had conflict error", func(t *testing.T) {
		s, p := setup(t)
		p.quickHotkeyErrText = "快速搜索快捷键 Alt+Space 已被占用"
		before := p.setHotkeysCalls
		must(t, s, false, "settings.save", map[string]any{"patch": map[string]any{"quickSearchHotkey": DefaultQuickSearchHotkey}})
		if p.setHotkeysCalls <= before {
			t.Fatal("expected SetHotkeys retry when QuickSearchHotkeyError was non-empty")
		}
		if p.quickHotkeyErrText != "" {
			t.Fatalf("expected error banner cleared after retry, got %q", p.quickHotkeyErrText)
		}
	})

	t.Run("rolls back main hotkey when quick hotkey registration fails", func(t *testing.T) {
		s, p := setup(t)
		p.quickHotkeyErr = errors.New("已被占用")
		_, err := invoke(t, s, false, "settings.save", map[string]any{"patch": map[string]any{"hotkey": "Ctrl+Alt+M", "quickSearchHotkey": "Ctrl+Space"}})
		if err == nil {
			t.Fatal("expected registration error")
		}
		if p.hotkey != "" {
			t.Fatalf("main hotkey was not rolled back: %q", p.hotkey)
		}
	})

	t.Run("backup round trip preserves custom dual quickSearchHotkeys including Double+Ctrl", func(t *testing.T) {
		s, p := setup(t)
		must(t, s, false, "settings.save", map[string]any{"patch": map[string]any{
			"quickSearchHotkey":  "Alt+Q",
			"quickSearchHotkey2": "ctrl+ctrl",
		}})
		if p.quickHotkey != "Alt+Q" || p.quickHotkey2 != "Double+Ctrl" {
			t.Fatalf("platform quick hotkeys = (%q, %q), want (Alt+Q, Double+Ctrl)", p.quickHotkey, p.quickHotkey2)
		}
		p.path = filepath.Join(t.TempDir(), "qs-backup.envdock")
		pwd := map[string]string{"password": "testing-only-backup"}
		must(t, s, false, "backup.export", pwd)

		restored, p2 := setup(t)
		p2.path = p.path
		must(t, restored, false, "backup.import", pwd)
		got := must(t, restored, false, "settings.get", map[string]any{}).(Settings)
		if got.QuickSearchHotkey != "Alt+Q" || got.QuickSearchHotkey2 != "Double+Ctrl" || p2.quickHotkey != "Alt+Q" || p2.quickHotkey2 != "Double+Ctrl" {
			t.Fatalf("restored hotkeys = (%q, %q) platform (%q, %q), want (Alt+Q, Double+Ctrl)",
				got.QuickSearchHotkey, got.QuickSearchHotkey2, p2.quickHotkey, p2.quickHotkey2)
		}
	})

	t.Run("rejects duplicate across dual quick search hotkeys and main hotkey including Double+Ctrl", func(t *testing.T) {
		s, p := setup(t)
		must(t, s, false, "settings.hotkeyRecording", map[string]any{"active": true})
		if !p.hotkeyRecording {
			t.Fatal("expected hotkeyRecording=true")
		}
		must(t, s, false, "settings.save", map[string]any{"patch": map[string]any{
			"quickSearchHotkey":  "Alt+Space",
			"quickSearchHotkey2": "Double+Ctrl",
		}})
		if p.hotkeyRecording {
			t.Fatal("expected hotkeyRecording reset to false after saving hotkeys")
		}
		// Slot 1 == Slot 2 (same combo or Double+Ctrl alias)
		if _, err := invoke(t, s, false, "settings.save", map[string]any{"patch": map[string]any{
			"quickSearchHotkey":  "Ctrl+Ctrl",
			"quickSearchHotkey2": "Double+Ctrl",
		}}); err == nil || !strings.Contains(err.Error(), "重复") {
			t.Fatalf("expected duplicate error for Double+Ctrl in both slots, got %v", err)
		}
		if _, err := invoke(t, s, false, "settings.save", map[string]any{"patch": map[string]any{
			"quickSearchHotkey":  "Alt+Control+K",
			"quickSearchHotkey2": "Ctrl+Alt+K",
		}}); err == nil || !strings.Contains(err.Error(), "重复") {
			t.Fatalf("expected duplicate error for equivalent combos in both slots, got %v", err)
		}
		// Main hotkey == Slot 2
		if _, err := invoke(t, s, false, "settings.save", map[string]any{"patch": map[string]any{
			"hotkey":             "Double+Ctrl",
			"quickSearchHotkey2": "Double+Ctrl",
		}}); err == nil || !strings.Contains(err.Error(), "重复") {
			t.Fatalf("expected duplicate error between main hotkey and quick slot 2, got %v", err)
		}
	})
}

func TestQuickSearchSnapshotCopyUsageAndActions(t *testing.T) {
	s, p := setup(t)
	pw := "SuperSecret#2026"
	savedCfg := must(t, s, false, "config.save", map[string]any{
		"name": "测试 MySQL", "type": "mysql", "environment": "测试",
		"address": "10.0.0.2:3306", "username": "dev", "password": pw,
		"fields": []ConfigField{
			{Name: "库名", Value: "orders", Secret: false},
			{Name: "APIKey", Value: "top-secret-token", Secret: true},
		},
	}).(Config)
	must(t, s, false, "favorite.save", map[string]any{
		"name": "Apollo", "url": "https://apollo.example.com", "group": "平台", "tags": []string{"配置"},
	})

	snap := must(t, s, false, "quick.snapshot", map[string]any{}).(map[string]any)
	rawJSON, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawJSON), pw) || strings.Contains(string(rawJSON), "top-secret-token") {
		t.Fatalf("quick.snapshot leaked secret values: %s", rawJSON)
	}

	// 按需复制密码与敏感字段
	must(t, s, false, "quick.copy", map[string]any{"kind": "configSecret", "id": savedCfg.ID})
	if p.clipboard != pw {
		t.Fatalf("clipboard password = %q, want %q", p.clipboard, pw)
	}
	must(t, s, false, "quick.copy", map[string]any{"kind": "configSecret", "id": savedCfg.ID, "field": "APIKey"})
	if p.clipboard != "top-secret-token" {
		t.Fatalf("clipboard secret field = %q, want top-secret-token", p.clipboard)
	}
	must(t, s, false, "quick.copy", map[string]any{"text": "10.0.0.2:3306"})
	if p.clipboard != "10.0.0.2:3306" {
		t.Fatalf("clipboard plain text = %q", p.clipboard)
	}

	// 使用频次、关键词学习、Windows 路径大小写归一与持久化（且不污染备份导出）
	stat1 := must(t, s, false, "quick.recordUse", map[string]any{"key": "config:" + savedCfg.ID, "query": "MySQL"}). (UsageStat)
	stat2 := must(t, s, false, "quick.recordUse", map[string]any{"key": "config:" + savedCfg.ID, "query": "mysql"}). (UsageStat)
	if stat1.Count != 1 || stat2.Count != 2 || stat2.LastUsed == 0 || stat2.Queries["mysql"] != 2 {
		t.Fatalf("unexpected usage stats: %+v -> %+v", stat1, stat2)
	}
	fStat1 := must(t, s, false, "quick.recordUse", map[string]any{"key": `file:C:\Users\Admin\Docs\发货.sql`, "query": "发"}). (UsageStat)
	fStat2 := must(t, s, false, "quick.recordUse", map[string]any{"key": `file:c:\users\admin\docs\发货.sql`, "query": "发"}). (UsageStat)
	if fStat1.Count != 1 || fStat2.Count != 2 || fStat2.Queries["发"] != 2 {
		t.Fatalf("expected case-insensitive file usage merge: %+v -> %+v", fStat1, fStat2)
	}
	p.path = filepath.Join(t.TempDir(), "usage-clean.envdock")
	must(t, s, false, "backup.export", map[string]string{"password": "testing-only-backup"})

	// 窗口控制动作
	must(t, s, false, "quick.resize", map[string]any{"width": 860, "height": 520})
	if p.quickW != 860 || p.quickH != 520 {
		t.Fatalf("resize got (%d,%d), want (860,520)", p.quickW, p.quickH)
	}
	must(t, s, false, "quick.openMain", map[string]any{"page": "env", "query": "JAVA_HOME", "scope": "system"})
	if p.openedPage != "env" || p.openedQ != "JAVA_HOME" || p.openedScope != "system" {
		t.Fatalf("openMain got (%q,%q,%q)", p.openedPage, p.openedQ, p.openedScope)
	}
	must(t, s, false, "quick.hide", map[string]any{})
	if !p.quickHidden {
		t.Fatal("expected quick.hide to call HideQuickSearch")
	}
}

func TestNormalizeQuickURL(t *testing.T) {
	valid := map[string]string{
		"localhost:8080":              "http://localhost:8080",
		"localhost/admin":             "http://localhost/admin",
		"127.0.0.1:3000/api":          "http://127.0.0.1:3000/api",
		"192.168.1.20:8080/health":    "http://192.168.1.20:8080/health",
		"github.com/org/repo":         "https://github.com/org/repo",
		"https://apollo.example.com/": "https://apollo.example.com/",
	}
	for in, want := range valid {
		got, err := normalizeQuickURL(in)
		if err != nil || got != want {
			t.Fatalf("normalizeQuickURL(%q) = (%q, %v), want %q", in, got, err, want)
		}
	}
	invalid := []string{"", "javascript:alert(1)", "file:///C:/Windows/win.ini", "https://user:pass@example.com", "not a url"}
	for _, in := range invalid {
		if got, err := normalizeQuickURL(in); err == nil {
			t.Fatalf("normalizeQuickURL(%q) unexpectedly succeeded with %q", in, got)
		}
	}
}

func TestQuickAppsFilesAndSettingsCompatibility(t *testing.T) {
	s, _ := setup(t)

	// Legacy settings JSON without the new quick search fields must default to enabled.
	legacy, err := decodeSettings([]byte(`{"theme":"dark","font":"system","fontSize":14,"lineHeight":1.5,"auditRetentionDays":30,"auditMaxEntries":1000}`))
	if err != nil {
		t.Fatalf("decodeSettings legacy: %v", err)
	}
	if !legacy.QuickSearchAppsEnabled || !legacy.QuickSearchFilesEnabled || legacy.EverythingInstance != "" {
		t.Fatalf("unexpected legacy defaults: %+v", legacy)
	}

	// Snapshot includes apps, built-in OS system components, and everythingStatus.
	snap := must(t, s, false, "quick.snapshot", map[string]any{}).(map[string]any)
	rawSnapApps, ok := snap["apps"]
	if !ok {
		t.Fatal("quick.snapshot missing apps")
	}
	snapApps, _ := rawSnapApps.([]winsys.InstalledApp)
	var systemAppIDs []string
	for _, a := range snapApps {
		if a.Kind == "system" {
			systemAppIDs = append(systemAppIDs, a.ID)
		}
	}
	if len(systemAppIDs) == 0 {
		t.Fatalf("expected built-in system components in quick.snapshot apps, got %d apps with 0 system items", len(snapApps))
	}
	// Shared-icon deduplication & IconTarget extraction works through quick.appIcons.
	sampleSysIDs := systemAppIDs
	if len(sampleSysIDs) > 8 {
		sampleSysIDs = sampleSysIDs[:8]
	}
	sysIconRes := must(t, s, false, "quick.appIcons", map[string]any{"ids": sampleSysIDs}).(map[string]any)
	sysIcons := sysIconRes["icons"].(map[string]string)
	if len(sysIcons) == 0 {
		t.Fatalf("expected at least one extracted PNG icon for system components %v", sampleSysIDs)
	}
	for id, dataURL := range sysIcons {
		if !strings.HasPrefix(dataURL, "data:image/png;base64,") {
			t.Fatalf("system component icon %s is not PNG data URL: %q", id, dataURL)
		}
	}
	if _, ok := snap["everythingStatus"]; !ok {
		t.Fatal("quick.snapshot missing everythingStatus")
	}

	// Disabling file search short-circuits quick.searchFiles cleanly.
	must(t, s, false, "settings.save", map[string]any{
		"patch": map[string]any{
			"quickSearchAppsEnabled":  false,
			"quickSearchFilesEnabled": false,
			"everythingInstance":      "1.5a",
		},
	})
	snapOff := must(t, s, false, "quick.snapshot", map[string]any{}).(map[string]any)
	rawApps, _ := json.Marshal(snapOff["apps"])
	if string(rawApps) != "[]" {
		t.Fatalf("expected empty apps when disabled, got %s", rawApps)
	}
	fileOff := must(t, s, false, "quick.searchFiles", map[string]any{"query": "test"}).(map[string]any)
	if fileOff["enabled"] != false {
		t.Fatalf("expected enabled=false when disabled, got %+v", fileOff)
	}

	// Security validation on app launch and local path actions.
	if _, err := invoke(t, s, false, "quick.launchApp", map[string]any{"id": "nonexistent-app-id"}); err == nil {
		t.Fatal("quick.launchApp accepted unknown app id")
	}
	for _, badPath := range []string{"", "relative\\file.txt", `C:\definitely-missing-envdock-test-file-12345.txt`, "C:\\bad\"quote"} {
		if _, err := invoke(t, s, false, "quick.openPath", map[string]any{"path": badPath}); err == nil {
			t.Errorf("quick.openPath accepted invalid/missing path %q", badPath)
		}
		if _, err := invoke(t, s, false, "quick.revealPath", map[string]any{"path": badPath}); err == nil {
			t.Errorf("quick.revealPath accepted invalid/missing path %q", badPath)
		}
		if _, err := invoke(t, s, false, "quick.startFileDrag", map[string]any{"path": badPath}); err == nil {
			t.Errorf("quick.startFileDrag accepted invalid/missing path %q", badPath)
		}
		if _, err := invoke(t, s, false, "quick.copyFile", map[string]any{"path": badPath}); err == nil {
			t.Errorf("quick.copyFile accepted invalid/missing path %q", badPath)
		}
		if _, err := invoke(t, s, false, "quick.fileAction", map[string]any{"action": "open", "path": badPath}); err == nil {
			t.Errorf("quick.fileAction accepted invalid/missing path %q", badPath)
		}
	}

	// Verify Listary-replacement settings defaults, validation, and directory rules.
	if !legacy.QuickSwitchEnabled || !legacy.ExplorerTypeToSearchEnabled || !legacy.FileSearchExcludeNoise {
		t.Fatalf("unexpected new legacy defaults: %+v", legacy)
	}
	tmpDir := t.TempDir()
	saved := must(t, s, false, "settings.save", map[string]any{
		"patch": map[string]any{
			"quickSwitchEnabled":          false,
			"explorerTypeToSearchEnabled": true,
			"fileSearchExcludeNoise":      true,
			"fileSearchPriorityDirs":      []string{tmpDir, tmpDir}, // deduped
			"fileSearchExcludeDirs":       []string{filepath.Join(tmpDir, "skip")},
		},
	}).(Settings)
	if len(saved.FileSearchPriorityDirs) != 1 || saved.FileSearchPriorityDirs[0] != tmpDir {
		t.Fatalf("expected deduplicated priority dirs [%s], got %+v", tmpDir, saved.FileSearchPriorityDirs)
	}
	if _, err := invoke(t, s, false, "settings.save", map[string]any{
		"patch": map[string]any{"fileSearchPriorityDirs": []string{"relative/path"}},
	}); err == nil {
		t.Fatal("settings.save accepted relative directory rule")
	}

	// Explorer context & Quick Switch context IPC endpoints work cleanly.
	tmpFile := filepath.Join(tmpDir, "测试文档.md")
	if err := os.WriteFile(tmpFile, []byte("hi"), 0600); err != nil {
		t.Fatal(err)
	}
	expCtx := must(t, s, false, "quick.explorerContext", map[string]any{"dir": tmpDir}).(map[string]any)
	if expCtx["dir"] != tmpDir {
		t.Fatalf("quick.explorerContext dir=%v; want %s", expCtx["dir"], tmpDir)
	}
	qsCtx := must(t, s, false, "quick.quickSwitchContext", map[string]any{}).(map[string]any)
	if _, ok := qsCtx["priorityDirs"]; !ok {
		t.Fatal("quick.quickSwitchContext missing priorityDirs")
	}
	must(t, s, false, "quick.fileAction", map[string]any{"action": "copyPath", "path": tmpFile})
	must(t, s, false, "quick.fileAction", map[string]any{"action": "copyName", "path": tmpFile})
	must(t, s, false, "quick.fileAction", map[string]any{"action": "copyDir", "path": tmpFile})

	// Native file icon extraction only targets per-file embedded icon types (.exe/.lnk/.ico on Windows, .app/.icns on macOS),
	// skipping generic documents (.md) and nonexistent paths cleanly.
	nativeIconTarget := ""
	if runtime.GOOS == "darwin" {
		for _, cand := range []string{"/System/Applications/Calculator.app", "/System/Applications/TextEdit.app", "/Applications/Safari.app"} {
			if _, statErr := os.Stat(cand); statErr == nil {
				nativeIconTarget = cand
				break
			}
		}
	} else {
		var err error
		nativeIconTarget, err = os.Executable()
		if err != nil {
			t.Fatal(err)
		}
	}
	iconQueryPaths := []string{tmpFile, filepath.Join(tmpDir, "missing.exe")}
	if nativeIconTarget != "" {
		iconQueryPaths = append([]string{nativeIconTarget}, iconQueryPaths...)
	}
	resIcons := must(t, s, false, "quick.fileIcons", map[string]any{
		"paths": iconQueryPaths,
	}).(map[string]any)
	iconsMap := resIcons["icons"].(map[string]string)
	if _, skippedDoc := iconsMap[tmpFile]; skippedDoc {
		t.Fatalf("expected .md file to use theme vector icon, not native shell icon")
	}
	if _, hasMissing := iconsMap[filepath.Join(tmpDir, "missing.exe")]; hasMissing {
		t.Fatalf("expected nonexistent .exe to be omitted")
	}
	if nativeIconTarget != "" {
		if dataURL := iconsMap[nativeIconTarget]; !strings.HasPrefix(dataURL, "data:image/png;base64,") {
			t.Fatalf("expected native PNG data URL for %s, got %q", nativeIconTarget, dataURL)
		}
	}

	// File preview: Markdown with Mermaid block, standalone .mmd, image, and binary rejection.
	mdWithMermaid := filepath.Join(tmpDir, "arch.md")
	mdContent := "# 架构图\n\n```mermaid\nflowchart LR\n  A[入口] --> B[服务]\n```\n\n正文说明"
	if err := os.WriteFile(mdWithMermaid, []byte(mdContent), 0600); err != nil {
		t.Fatal(err)
	}
	mdPrev := must(t, s, false, "quick.filePreview", map[string]any{"path": mdWithMermaid}).(map[string]any)
	mmdBlocks, _ := mdPrev["mermaidBlocks"].([]string)
	if mdPrev["kind"] != "markdown" || len(mmdBlocks) != 1 || !strings.Contains(mmdBlocks[0], "flowchart LR") {
		t.Fatalf("unexpected Markdown+Mermaid preview: %+v", mdPrev)
	}

	mmdFile := filepath.Join(tmpDir, "flow.mmd")
	if err := os.WriteFile(mmdFile, []byte("sequenceDiagram\n  User->>EnvDock: Double Ctrl"), 0600); err != nil {
		t.Fatal(err)
	}
	mmdPrev := must(t, s, false, "quick.filePreview", map[string]any{"path": mmdFile}).(map[string]any)
	if mmdPrev["kind"] != "mermaid" {
		t.Fatalf("expected kind=mermaid for .mmd file, got %+v", mmdPrev)
	}

	pngFile := filepath.Join(tmpDir, "pixel.png")
	// Minimal valid 1x1 PNG header bytes
	if err := os.WriteFile(pngFile, []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}, 0600); err != nil {
		t.Fatal(err)
	}
	imgPrev := must(t, s, false, "quick.filePreview", map[string]any{"path": pngFile}).(map[string]any)
	if imgPrev["kind"] != "image" || !strings.HasPrefix(imgPrev["dataURL"].(string), "data:image/png;base64,") {
		t.Fatalf("unexpected image preview: %+v", imgPrev)
	}

	binFile := filepath.Join(tmpDir, "binary.log")
	if err := os.WriteFile(binFile, []byte{'A', 0x00, 'B', 'C'}, 0600); err != nil {
		t.Fatal(err)
	}
	binPrev := must(t, s, false, "quick.filePreview", map[string]any{"path": binFile}).(map[string]any)
	if binPrev["kind"] != "none" {
		t.Fatalf("expected binary file preview kind=none, got %+v", binPrev)
	}

	// Usage reset + recentFiles recall in snapshot + quick.excludeDir validation.
	must(t, s, false, "quick.recordUse", map[string]any{"key": "file:" + mdWithMermaid, "query": "arch"})
	snap2 := must(t, s, false, "quick.snapshot", map[string]any{}).(map[string]any)
	usageMap := snap2["usage"].(map[string]UsageStat)
	normMdKey, _ := normalizeQuickUsageKey("file:" + mdWithMermaid)
	if usageMap[normMdKey].Count != 1 {
		t.Fatalf("expected recorded file usage count=1, got %+v", usageMap[normMdKey])
	}
	must(t, s, false, "quick.resetUse", map[string]any{"key": "file:" + mdWithMermaid})
	snap3 := must(t, s, false, "quick.snapshot", map[string]any{}).(map[string]any)
	if _, still := snap3["usage"].(map[string]UsageStat)[normMdKey]; still {
		t.Fatalf("expected quick.resetUse to remove %s", normMdKey)
	}

	if _, err := invoke(t, s, false, "quick.excludeDir", map[string]any{"dir": `C:\`}); err == nil {
		t.Fatal("expected quick.excludeDir to reject drive root")
	}
	exDir := filepath.Join(tmpDir, "noisy-folder")
	exRes := must(t, s, false, "quick.excludeDir", map[string]any{"dir": exDir}).(map[string]any)
	if exRes["dir"] != exDir {
		t.Fatalf("quick.excludeDir returned %+v", exRes)
	}
	gotCfg := must(t, s, false, "settings.get", map[string]any{}).(Settings)
	foundExcluded := false
	for _, d := range gotCfg.FileSearchExcludeDirs {
		if strings.EqualFold(d, exDir) {
			foundExcluded = true
		}
	}
	if !foundExcluded {
		t.Fatalf("expected %s in FileSearchExcludeDirs, got %+v", exDir, gotCfg.FileSearchExcludeDirs)
	}

	// Incremental snapshotEpoch fast-path: unchanged when no mutations occur, refreshes after mutation.
	snapBase := must(t, s, false, "quick.snapshot", map[string]any{}).(map[string]any)
	epochBase, ok := snapBase["snapshotEpoch"].(uint64)
	if !ok || epochBase == 0 {
		t.Fatalf("expected non-zero snapshotEpoch, got %T %v", snapBase["snapshotEpoch"], snapBase["snapshotEpoch"])
	}
	snapSame := must(t, s, false, "quick.snapshot", map[string]any{"sinceEpoch": epochBase}).(map[string]any)
	if snapSame["unchanged"] != true {
		t.Fatalf("expected unchanged=true when sinceEpoch matches %d, got %+v", epochBase, snapSame)
	}
	must(t, s, false, "quick.recordUse", map[string]any{"key": "file:" + mdWithMermaid, "query": "arch"})
	snapAfter := must(t, s, false, "quick.snapshot", map[string]any{"sinceEpoch": epochBase}).(map[string]any)
	if snapAfter["unchanged"] == true {
		t.Fatalf("expected full snapshot after recordUse mutation, got unchanged")
	}
	epochAfter, _ := snapAfter["snapshotEpoch"].(uint64)
	if epochAfter == epochBase {
		t.Fatalf("expected snapshotEpoch to advance after mutation, stayed %d", epochBase)
	}

	// StartMinimized defaults to false, persists through settings.save, and is returned by StartupSettings.
	if stDef, err := s.StartupSettings(context.Background()); err != nil || stDef.StartMinimized {
		t.Fatalf("expected default StartMinimized=false, got %+v err=%v", stDef, err)
	}
	savedMin := must(t, s, false, "settings.save", map[string]any{"patch": map[string]any{"startMinimized": true}}).(Settings)
	if !savedMin.StartMinimized {
		t.Fatal("expected StartMinimized=true after save")
	}
	if stBoot, err := s.StartupSettings(context.Background()); err != nil || !stBoot.StartMinimized {
		t.Fatalf("expected StartupSettings StartMinimized=true, got %+v err=%v", stBoot, err)
	}

	// Dialog-dock expand/collapse IPC endpoints and compact 46px resize acceptance.
	must(t, s, false, "quick.resize", map[string]any{"width": 520, "height": 46, "seq": 1, "gen": 1})
	expRes := must(t, s, false, "quick.expandDialogDock", map[string]any{"width": 620, "height": 360, "gen": 1}).(map[string]any)
	if expRes["applied"] != true || expRes["maxHeight"] != 620 {
		t.Fatalf("unexpected quick.expandDialogDock result: %+v", expRes)
	}
	colRes := must(t, s, false, "quick.collapseDialogDock", map[string]any{"gen": 1}).(map[string]any)
	if colRes["collapsed"] != true {
		t.Fatalf("unexpected quick.collapseDialogDock result: %+v", colRes)
	}

	// Everything folder-index overview & sync validation endpoints.
	rt := must(t, s, false, "settings.runtime", map[string]any{}).(map[string]any)
	if _, ok := rt["everythingIndexOverview"]; !ok {
		t.Fatal("settings.runtime missing everythingIndexOverview")
	}
	ov := must(t, s, false, "quick.everythingIndexOverview", map[string]any{})
	if ov == nil {
		t.Fatal("quick.everythingIndexOverview returned nil")
	}
	if _, err := invoke(t, s, false, "quick.syncEverythingFolders", map[string]any{}); err == nil {
		t.Fatal("expected quick.syncEverythingFolders to reject empty add/remove lists")
	}
}
