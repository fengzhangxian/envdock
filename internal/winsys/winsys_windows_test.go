package winsys

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestUserEnvironmentLifecycle(t *testing.T) {
	var suffix [16]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	name := "EnvDock_Test_" + hex.EncodeToString(suffix[:])
	if vars, err := ListEnv(ScopeUser, name); err != nil || len(vars) != 0 {
		t.Fatalf("temporary variable must start absent: %d matches, error %v", len(vars), err)
	}
	t.Cleanup(func() {
		// Ensure cleanup and rebroadcast even if a write succeeded but its broadcast failed.
		if !t.Failed() {
			return // The successful lifecycle already deleted the value.
		}
		if err := DeleteEnv(ScopeUser, name, false); err != nil {
			t.Errorf("clean up temporary variable: %v", err)
		}
	})

	const plain = "TempValueWithDistinctCase"
	if err := SetEnv(ScopeUser, name, plain, false); err != nil {
		t.Fatal(err)
	}
	want := Variable{Scope: ScopeUser, Name: name, Value: plain}
	assertVariable(t, strings.ToUpper(name), want)
	assertVariable(t, strings.ToLower(plain), want)

	want.Value, want.Expandable = "%"+name+"%\\子目录", true
	if err := SetEnv(ScopeUser, name, want.Value, false); err != nil {
		t.Fatal(err)
	}
	assertVariable(t, name, want)

	want.Value = ""
	if err := SetEnv(ScopeUser, name, want.Value, false); err != nil {
		t.Fatal(err)
	}
	assertVariable(t, name, want)

	if err := DeleteEnv(ScopeUser, strings.ToUpper(name), false); err != nil {
		t.Fatal(err)
	}
	if vars, err := ListEnv(ScopeUser, name); err != nil || len(vars) != 0 {
		t.Fatalf("temporary variable must be removed: %d matches, error %v", len(vars), err)
	}
}

func assertVariable(t *testing.T, query string, want Variable) {
	t.Helper()
	vars, err := ListEnv(ScopeUser, query)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vars {
		if v == want {
			return
		}
	}
	t.Errorf("query %q did not return expected temporary variable %+v", query, want)
}

func TestSystemEnvironmentReadAndExplicitWriteRequirement(t *testing.T) {
	if _, err := ListEnv(ScopeSystem, ""); err != nil {
		t.Fatal(err)
	}
	const name = "EnvDock_Writes_Are_Not_Approved_In_This_Test"
	if err := SetEnv(ScopeSystem, name, "value", false); !errors.Is(err, ErrElevationRequired) {
		t.Errorf("SetEnv error = %v; want ErrElevationRequired", err)
	}
	if err := DeleteEnv(ScopeSystem, name, false); !errors.Is(err, ErrElevationRequired) {
		t.Errorf("DeleteEnv error = %v; want ErrElevationRequired", err)
	}
}

func TestEnvironmentValidation(t *testing.T) {
	for _, change := range []envChange{
		{op: "exec", name: "NAME"},
		{op: "delete", name: "NAME", value: "unexpected"},
		{op: "set", name: ""},
		{op: "set", name: "   "},
		{op: "set", name: "N=AME"},
		{op: "set", name: "NA\x00ME"},
		{op: "set", name: "NA\rME"},
		{op: "set", name: "NAME", value: "v\x00alue"},
		{op: "set", name: "NAME", value: "\xff"},
	} {
		if err := change.validate(); err == nil {
			t.Errorf("accepted invalid change %#v", change)
		}
	}
	if _, err := ListEnv("invalid", ""); err == nil {
		t.Error("ListEnv accepted invalid scope")
	}
	if err := SetEnv("invalid", "NAME", "value", false); err == nil {
		t.Error("SetEnv accepted invalid scope")
	}
}

func TestEnvironmentReferences(t *testing.T) {
	for value, want := range map[string]bool{
		"plain": false, "100%": false, "%%": false, "%NAME%": true,
		"%%NAME%": true, "C:\\dir;%PATH%": true,
	} {
		if got := hasEnvironmentReference(value); got != want {
			t.Errorf("hasEnvironmentReference(%q) = %v; want %v", value, got, want)
		}
	}
}

func TestElevatedRequestProtocol(t *testing.T) {
	for _, change := range []envChange{
		{op: "set", name: "带 空格", value: "\"quoted\" & shell-like | data\n中文\\"},
		{op: "set", name: "NAME", value: ""},
		{op: "delete", name: "NAME"},
	} {
		args := change.elevationArgs()
		for _, arg := range args {
			if strings.ContainsAny(arg, " \t\n\r\"&|\\") || arg == "" {
				t.Fatalf("invalid argument token %q", arg)
			}
		}
		if got, valid := decodeElevatedChange(args); !valid || got != change {
			t.Errorf("roundtrip %v = %#v, %v; want %#v", args, got, valid, change)
		}
	}
	for _, args := range [][]string{
		{elevationFlag},
		{elevationFlag, "exec", "TkFNRQ"},
		{elevationFlag, "delete", "TkFNRQ", "v"},
		{elevationFlag, "set", "TkFNRQ"},
		{elevationFlag, "set", "TkFNRQ", "v", "extra"},
		{elevationFlag, "set", "TkFNRQ", "v!!!"},
		{elevationFlag, "set", "TkE9TUU", "v"},
	} {
		if handled, code := HandleElevatedArgs(args); !handled || code != int(windows.ERROR_INVALID_PARAMETER) {
			t.Errorf("malformed request %v: handled=%v code=%d", args, handled, code)
		}
	}
	if handled, code := HandleElevatedArgs([]string{"--some-other-mode"}); handled || code != 0 {
		t.Errorf("unrelated mode: handled=%v code=%d", handled, code)
	}
	if !windows.GetCurrentProcessToken().IsElevated() {
		args := (envChange{op: "set", name: "EnvDock_Test_ElevationGate", value: "test"}).elevationArgs()
		if handled, code := HandleElevatedArgs(args); !handled || code != int(windows.ERROR_ELEVATION_REQUIRED) {
			t.Errorf("valid request without elevated token: handled=%v code=%d", handled, code)
		}
	} else {
		t.Log("skipping direct helper token check in elevated test process")
	}
}

func TestAutostartTaskDefinition(t *testing.T) {
	exe := `C:\Program Files\EnvDock & Co\EnvDock.exe`
	text, err := autostartTaskXML(exe, "S-1-5-21-1-2-3-1001")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "&amp;") {
		t.Error("task XML must escape the executable path")
	}
	var definition autostartDefinition
	if err := parseAutostartTask(text, &definition); err != nil {
		t.Fatalf("parse task: %v", err)
	}
	if !definition.runsExecutable(exe) {
		t.Fatal("task must start this executable")
	}
	if definition.runsExecutable(`C:\Other\EnvDock.exe`) {
		t.Error("task matched another executable")
	}
	if !strings.Contains(text, "<RunLevel>HighestAvailable</RunLevel>") || !strings.Contains(text, "<LogonType>InteractiveToken</LogonType>") {
		t.Error("task must run elevated at sign-in without a stored password")
	}
	if _, err := autostartTaskXML(`EnvDock.exe`, "S-1-5-21-1"); err == nil {
		t.Error("task XML accepted a relative executable path")
	}
}

func TestAutostartTaskCarriesCustomDataRoot(t *testing.T) {
	exe := `C:\Program Files\EnvDock\EnvDock.exe`
	SetAutostartArguments([]string{"--data-dir", `D:\Custom Data`})
	t.Cleanup(func() { SetAutostartArguments(nil) })
	text, err := autostartTaskXML(exe, "S-1-5-21-1-2-3-1001")
	if err != nil {
		t.Fatal(err)
	}
	var definition autostartDefinition
	if err := parseAutostartTask(text, &definition); err != nil {
		t.Fatal(err)
	}
	if !definition.runsExecutable(exe) {
		t.Fatal("custom-root task did not match its arguments")
	}
	if len(definition.Actions) != 1 || strings.TrimSpace(definition.Actions[0].Arguments) != `--data-dir "D:\Custom Data"` {
		t.Fatalf("task XML lost the custom root: %s", text)
	}
	SetAutostartArguments(nil)
	if definition.runsExecutable(exe) {
		t.Fatal("task with arguments matched the default root")
	}
}

func TestAutostartLegacyCommand(t *testing.T) {
	path := `C:\Program Files\EnvDock\EnvDock.exe`
	command := `"C:\Program Files\EnvDock\EnvDock.exe"`
	if !autostartMatches(command, strings.ToLower(path)) || autostartMatches(command, `C:\Other\EnvDock.exe`) || autostartMatches(command+" mcp", path) || autostartMatches("", path) {
		t.Fatal("autostart must match this exact executable without extra arguments")
	}
}

func TestAutostartTaskAcceptance(t *testing.T) {
	if os.Getenv("ENVDOCK_AUTOSTART_ACCEPT") != "1" {
		t.Skip("set ENVDOCK_AUTOSTART_ACCEPT=1 in an elevated session")
	}
	if !IsElevated() {
		t.Skip("requires an elevated session")
	}
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	name := "EnvDockAccept-" + hex.EncodeToString(suffix[:])
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := createScheduledTask(name, exe); err != nil {
		t.Fatal(err)
	}
	defer deleteScheduledTask(name)
	definition, found, err := queryScheduledTask(name)
	if err != nil {
		t.Fatal(err)
	}
	if !found || !definition.runsExecutable(exe) {
		t.Fatalf("created task not found or wrong target: found=%v definition=%+v", found, definition)
	}
	if err := deleteScheduledTask(name); err != nil {
		t.Fatal(err)
	}
	if _, found, err := queryScheduledTask(name); err != nil || found {
		t.Fatalf("task still present after delete: found=%v err=%v", found, err)
	}
}

func TestDecodeTaskOutputUTF16(t *testing.T) {
	text := `<?xml version="1.0" encoding="UTF-16"?><Task><Principals><Principal><RunLevel>HighestAvailable</RunLevel></Principal></Principals><Actions><Exec><Command>C:\Program Files\EnvDock\EnvDock.exe</Command></Exec></Actions></Task>`
	units, err := windows.UTF16FromString(text)
	if err != nil {
		t.Fatal(err)
	}
	buf := []byte{0xFF, 0xFE}
	for _, unit := range units[:len(units)-1] {
		buf = binary.LittleEndian.AppendUint16(buf, unit)
	}
	var definition autostartDefinition
	if err := parseAutostartTask(decodeTaskOutput(buf), &definition); err != nil {
		t.Fatal(err)
	}
	if !definition.runsExecutable(`C:\Program Files\EnvDock\EnvDock.exe`) {
		t.Fatal("decoded task definition lost its command or run level")
	}
}

func TestBrowserURL(t *testing.T) {
	longURL := "https://example.com/path/to/editor.action?inline=false&pageId=663567212&name=" + strings.Repeat("a", 240) + "&k=1,2#section/sub=1"
	for input, want := range map[string]string{
		"https://example.com/path?q=x%20y#frag":                        "https://example.com/path?q=x%20y#frag",
		"HTTP://example.com:8080/":                                     "http://example.com:8080/",
		"https://[::1]/":                                               "https://[::1]/",
		"http://apollo.example.com:8070/config.html?#/appid=iot-core":  "http://apollo.example.com:8070/config.html?#/appid=iot-core",
		"https://example.com/a,b?node-id=2328-5&m=dev&x=%E6%B5%8B%E8%AF%95": "https://example.com/a,b?node-id=2328-5&m=dev&x=%E6%B5%8B%E8%AF%95",
		longURL:                                                        longURL,
	} {
		if got, err := browserURL(input); err != nil || got != want {
			t.Errorf("browserURL(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	for _, input := range []string{
		"", "https:", "//example.com", "https:///example.com", "https://:1234",
		"https://user:pass@example.com/", "https://user@example.com/", "https://@example.com/",
		"https://user%40name@example.com/", "https://example.com\\@other.example/",
		"file:///C:/Windows", "javascript:alert(1)", "mailto:a@example.com",
		"https://example.com/?q=\" --flag", "https://example.com/\n", " https://example.com/",
	} {
		if err := OpenURL(input); err == nil {
			t.Errorf("OpenURL accepted invalid URL %q", input)
		}
	}
}

func TestDesktopShellCOMLayoutAndDispatch(t *testing.T) {
	if got := unsafe.Sizeof(comVariant{}); got != 24 {
		t.Fatalf("sizeof(comVariant) = %d; want 24", got)
	}
	if got := unsafe.Sizeof(comDispParams{}); got != 24 {
		t.Fatalf("sizeof(comDispParams) = %d; want 24", got)
	}
	errCh := make(chan error, 1)
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran.txt")
	markerDefaultVerb := filepath.Join(dir, "ran-default.txt")
	script := filepath.Join(dir, "shell,exec=ok.cmd")
	scriptDefaultVerb := filepath.Join(dir, "shell-default-verb.cmd")
	if err := os.WriteFile(script, []byte("@echo ok>\""+marker+"\"\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scriptDefaultVerb, []byte("@echo ok>\""+markerDefaultVerb+"\"\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		errCh <- withDesktopShellDispatch(func(shellDisp *iDispatch, execDispID int32) error {
			if shellDisp == nil {
				return errors.New("nil IShellDispatch2")
			}
			if execDispID == 0 {
				return errors.New("unexpected zero DISPID for ShellExecute")
			}
			if err := invokeDesktopShellExecute(shellDisp, execDispID, script, windows.SW_HIDE); err != nil {
				return err
			}
			return invokeDesktopShellExecuteFull(shellDisp, execDispID, scriptDefaultVerb, "", "", "", windows.SW_HIDE)
		})
	}()
	if err := <-errCh; err != nil {
		t.Fatalf("invoke desktop IShellDispatch2::ShellExecute: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		d1, e1 := os.ReadFile(marker)
		d2, e2 := os.ReadFile(markerDefaultVerb)
		if e1 == nil && strings.Contains(string(d1), "ok") && e2 == nil && strings.Contains(string(d2), "ok") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("desktop IShellDispatch2::ShellExecute did not execute %s and %s", script, scriptDefaultVerb)
}

func TestQuoteWindowsArgumentDoublesTrailingBackslash(t *testing.T) {
	if got := quoteWindowsArgument(`D:\EnvDock`); got != `D:\EnvDock` {
		t.Fatalf("plain path = %q", got)
	}
	if got := quoteWindowsArgument(`D:\`); got != `"D:\\"` {
		t.Fatalf("drive root = %q, want quoted with doubled backslash", got)
	}
	if got := quoteWindowsArgument(`C:\Program Files\EnvDock`); got != `"C:\Program Files\EnvDock"` {
		t.Fatalf("space path = %q", got)
	}
}

func TestDiscoverInstalledAppsAndIconExtraction(t *testing.T) {
	if isNoiseTargetPath(`C:\Program Files (x86)\Microsoft Visual Studio\Installer\setup.exe`, "") {
		t.Error("setup.exe for Visual Studio Installer must not be filtered out")
	}
	if isNoiseTargetPath(`C:\Users\me\AppData\Local\Discord\Update.exe`, `--processStart Discord.exe`) {
		t.Error("Squirrel Update.exe --processStart app shortcut must not be filtered out")
	}
	if !isNoiseTargetPath(`C:\Program Files\App\unins000.exe`, "") {
		t.Error("unins000.exe should be filtered out")
	}
	if !isNoiseTargetPath(`C:\Windows\System32\msiexec.exe`, `/x {1234}`) {
		t.Error("msiexec /x uninstaller should be filtered out")
	}
	if !isNoiseAppName("Check for FxSound updates") || !isNoiseAppName("卸载微信") || isNoiseAppName("Visual Studio Installer") {
		t.Error("unexpected isNoiseAppName classification")
	}

	start := time.Now()
	apps, err := DiscoverInstalledApps()
	scanDur := time.Since(start)
	if err != nil {
		t.Fatalf("DiscoverInstalledApps: %v", err)
	}
	if len(apps) == 0 {
		t.Fatal("expected at least one installed Windows app")
	}
	t.Logf("discovered %d installed apps in %v", len(apps), scanDur)

	// Extract PNG icons for a 24-app batch (matches INITIAL_RENDER_ROWS) to verify both quality and latency.
	targets := make(map[string]string)
	for _, app := range apps {
		if len(targets) >= 24 {
			break
		}
		iconSrc := app.IconTarget
		if iconSrc == "" {
			iconSrc = app.Launch
		}
		targets[app.ID] = iconSrc
	}
	iconStart := time.Now()
	icons := ExtractShellIconsPNG(targets, 48)
	t.Logf("extracted %d/%d PNG icons in %v", len(icons), len(targets), time.Since(iconStart))
	if len(icons) == 0 {
		t.Fatalf("expected at least one extracted app icon from sample %v", targets)
	}
	for id, pngBytes := range icons {
		if len(pngBytes) < 8 || string(pngBytes[:8]) != "\x89PNG\r\n\x1a\n" {
			t.Errorf("icon %s is not a valid PNG header", id)
		}
	}
}

func TestDiscoverWindowsSystemComponentsAndIcons(t *testing.T) {
	// Helper unit tests for KnownFolder GUID resolution and Control Panel CLSID extraction.
	if got := resolveKnownFolderPrefix(`{1AC14E77-02E7-4E5D-B744-2EB1AE5198B7}\services.msc`); !strings.HasSuffix(strings.ToLower(got), `\system32\services.msc`) {
		t.Fatalf("resolveKnownFolderPrefix(System32) = %q", got)
	}
	if got := resolveKnownFolderPrefix(`{F38BF404-1D43-42F2-9305-67DE0B28FC23}\regedit.exe`); !strings.HasSuffix(strings.ToLower(got), `\regedit.exe`) {
		t.Fatalf("resolveKnownFolderPrefix(Windows) = %q", got)
	}
	if got := extractControlPanelCLSID(`::{26EE0668-A00A-44D7-9371-BEB064C98683}\0\::{7b81be6a-ce2b-4676-a29e-eb907a5126c5}`); got != `{7B81BE6A-CE2B-4676-A29E-EB907A5126C5}` {
		t.Fatalf("extractControlPanelCLSID = %q", got)
	}
	if got := extractControlPanelCLSID(`::{26EE0668-A00A-44D7-9371-BEB064C98683}\0\字体`); got != "" {
		t.Fatalf("extractControlPanelCLSID(Fonts) = %q; want empty", got)
	}

	// Non-elevatable system URI / CPL targets must be rejected cleanly when asAdmin=true.
	for _, blocked := range []string{
		"ms-settings:display",
		`shell:::{26EE0668-A00A-44D7-9371-BEB064C98683}\0\::{7B81BE6A-CE2B-4676-A29E-EB907A5126C5}`,
		`C:\Windows\System32\ncpa.cpl`,
	} {
		if err := LaunchDesktopTarget(blocked, "", "", true); err == nil {
			t.Errorf("LaunchDesktopTarget(%q, asAdmin=true) unexpectedly succeeded", blocked)
		}
	}

	apps, err := DiscoverInstalledApps()
	if err != nil {
		t.Fatalf("DiscoverInstalledApps: %v", err)
	}

	seenIDs := make(map[string]InstalledApp, len(apps))
	var controlPanels []InstalledApp
	var cpApplets []InstalledApp
	var settingsPages []InstalledApp
	foundByLaunch := make(map[string]InstalledApp)
	foundByTargetBase := make(map[string][]InstalledApp)
	for _, app := range apps {
		if prev, dup := seenIDs[app.ID]; dup {
			t.Fatalf("duplicate app ID %s: %+v vs %+v", app.ID, prev, app)
		}
		seenIDs[app.ID] = app
		if strings.HasPrefix(app.Name, "::") || strings.HasPrefix(app.Name, "{") {
			t.Errorf("discovered app with raw CLSID display name: %+v", app)
		}
		lowLaunch := strings.ToLower(app.Launch)
		foundByLaunch[lowLaunch] = app
		if app.TargetPath != "" {
			base := strings.ToLower(filepath.Base(app.TargetPath))
			foundByTargetBase[base] = append(foundByTargetBase[base], app)
		}
		if strings.EqualFold(app.Name, "Control Panel") || strings.EqualFold(app.Name, "控制面板") ||
			strings.HasSuffix(lowLaunch, `\control.exe`) || strings.Contains(lowLaunch, "microsoft.windows.controlpanel") {
			controlPanels = append(controlPanels, app)
		}
		if strings.HasPrefix(lowLaunch, "shell:::{26ee0668-") {
			cpApplets = append(cpApplets, app)
		}
		if strings.HasPrefix(lowLaunch, "ms-settings:") {
			settingsPages = append(settingsPages, app)
		}
	}

	if len(controlPanels) != 1 {
		t.Fatalf("expected exactly 1 deduplicated Control Panel entry, got %d: %+v", len(controlPanels), controlPanels)
	}
	cp := controlPanels[0]
	if cp.Kind != "system" {
		t.Fatalf("Control Panel kind = %q; want system", cp.Kind)
	}
	if !strings.Contains(strings.ToLower(cp.Keywords+" "+cp.Name), "control") {
		t.Fatalf("Control Panel missing English keyword: %+v", cp)
	}
	t.Logf("Control Panel: name=%q launch=%q target=%q keywords=%q", cp.Name, cp.Launch, cp.TargetPath, cp.Keywords)

	if len(cpApplets) < 10 {
		t.Fatalf("expected dynamically enumerated Control Panel applets (>=10), got %d", len(cpApplets))
	}
	t.Logf("enumerated %d Control Panel applets and %d Windows Settings pages", len(cpApplets), len(settingsPages))

	findSystemTool := func(base string) (InstalledApp, bool) {
		for _, app := range foundByTargetBase[base] {
			if app.Kind == "system" {
				return app, true
			}
		}
		return InstalledApp{}, false
	}

	for _, wantBase := range []string{"ncpa.cpl", "diskmgmt.msc", "services.msc", "taskmgr.exe", "regedit.exe", "sysdm.cpl", "cmd.exe"} {
		matches := foundByTargetBase[wantBase]
		if len(matches) == 0 {
			t.Errorf("missing built-in Windows system tool %s", wantBase)
			continue
		}
		if _, ok := findSystemTool(wantBase); !ok {
			t.Errorf("system tool %s found only with non-system kinds: %+v", wantBase, matches)
		}
	}
	for _, wantURI := range []string{"ms-settings:display", "ms-settings:network-proxy", "ms-settings:windowsupdate", "ms-settings:bluetooth"} {
		app, ok := foundByLaunch[wantURI]
		if !ok {
			t.Errorf("missing Windows Settings page %s", wantURI)
			continue
		}
		if app.Kind != "system" || app.IconTarget == "" {
			t.Errorf("settings page %s has unexpected metadata: %+v", wantURI, app)
		}
	}

	// Verify real shell PNG icon extraction works for Control Panel, a dynamic Control Panel applet,
	// a System32 .cpl/.msc tool, and Windows Settings.
	iconTargets := map[string]string{
		"control":  firstNonEmpty(cp.IconTarget, cp.Launch),
		"cpApplet": firstNonEmpty(cpApplets[0].IconTarget, cpApplets[0].Launch),
		"settings": windowsSettingsAppIconTarget,
	}
	if ncpa, ok := findSystemTool("ncpa.cpl"); ok {
		iconTargets["ncpa"] = firstNonEmpty(ncpa.IconTarget, ncpa.Launch)
	}
	if disk, ok := findSystemTool("diskmgmt.msc"); ok {
		iconTargets["diskmgmt"] = firstNonEmpty(disk.IconTarget, disk.Launch)
	}
	icons := ExtractShellIconsPNG(iconTargets, 48)
	for label, target := range iconTargets {
		raw, ok := icons[label]
		if !ok || len(raw) < 8 || string(raw[:8]) != "\x89PNG\r\n\x1a\n" {
			t.Errorf("failed to extract valid PNG icon for %s (%q), len=%d", label, target, len(raw))
		}
	}
}

func buildMockEverythingList2(reqFlags uint32, items []struct {
	flags uint32
	name  string
	dir   string
	size  int64
	ft    uint64
}) []byte {
	headerSize := 20 + len(items)*8
	var dataBuf []byte
	offsets := make([]uint32, len(items))

	appendLenStr := func(s string) {
		units := utf16.Encode([]rune(s))
		dataBuf = binary.LittleEndian.AppendUint32(dataBuf, uint32(len(units)))
		for _, u := range units {
			dataBuf = binary.LittleEndian.AppendUint16(dataBuf, u)
		}
		dataBuf = binary.LittleEndian.AppendUint16(dataBuf, 0)
	}

	for i, it := range items {
		offsets[i] = uint32(headerSize + len(dataBuf))
		if reqFlags&everythingIPCRequestName != 0 {
			appendLenStr(it.name)
		}
		if reqFlags&everythingIPCRequestPath != 0 {
			appendLenStr(it.dir)
		}
		if reqFlags&everythingIPCRequestSize != 0 {
			dataBuf = binary.LittleEndian.AppendUint64(dataBuf, uint64(it.size))
		}
		if reqFlags&everythingIPCRequestDateMod != 0 {
			dataBuf = binary.LittleEndian.AppendUint64(dataBuf, it.ft)
		}
	}

	out := make([]byte, 0, headerSize+len(dataBuf))
	out = binary.LittleEndian.AppendUint32(out, uint32(len(items)+5)) // totitems
	out = binary.LittleEndian.AppendUint32(out, uint32(len(items)))   // numitems
	out = binary.LittleEndian.AppendUint32(out, 0)                    // offset
	out = binary.LittleEndian.AppendUint32(out, reqFlags)             // request_flags
	out = binary.LittleEndian.AppendUint32(out, everythingIPCSortNameAsc)
	for i, it := range items {
		out = binary.LittleEndian.AppendUint32(out, it.flags)
		out = binary.LittleEndian.AppendUint32(out, offsets[i])
	}
	return append(out, dataBuf...)
}

func TestEverythingIPCEncodeDecodeAndWindowRoundTrip(t *testing.T) {
	const reqFlags = everythingIPCRequestName | everythingIPCRequestPath | everythingIPCRequestSize | everythingIPCRequestDateMod
	// 2026-01-01T00:00:00Z in Windows FILETIME
	const sampleFT = uint64(1767225600+11644473600) * 10_000_000

	encoded := encodeEverythingQuery2(1234, 56, 0, 0, 25, reqFlags, everythingIPCSortNameAsc, "周报.docx")
	if got := binary.LittleEndian.Uint32(encoded[0:4]); got != 1234 {
		t.Fatalf("reply_hwnd = %d; want 1234", got)
	}
	if got := binary.LittleEndian.Uint32(encoded[4:8]); got != 56 {
		t.Fatalf("reply_msg = %d; want 56", got)
	}
	if got := binary.LittleEndian.Uint32(encoded[16:20]); got != 25 {
		t.Fatalf("max_results = %d; want 25", got)
	}

	replyBytes := buildMockEverythingList2(reqFlags, []struct {
		flags uint32
		name  string
		dir   string
		size  int64
		ft    uint64
	}{
		{flags: 0, name: "周报.docx", dir: `D:\Docs`, size: 4096, ft: sampleFT},
		{flags: everythingIPCFlagFolder, name: "envdock", dir: `D:\mywork`, size: -1, ft: sampleFT},
	})

	items, total, err := decodeEverythingList2(replyBytes)
	if err != nil {
		t.Fatalf("decodeEverythingList2: %v", err)
	}
	if total != 7 || len(items) != 2 {
		t.Fatalf("got total=%d len=%d; want 7, 2", total, len(items))
	}
	if items[0].Path != `D:\Docs\周报.docx` || items[0].IsDir || items[0].Size != 4096 || items[0].ModifiedAt != 1767225600 {
		t.Fatalf("unexpected file item: %+v", items[0])
	}
	if items[1].Path != `D:\mywork\envdock` || !items[1].IsDir || items[1].Size != -1 {
		t.Fatalf("unexpected folder item: %+v", items[1])
	}

	// End-to-end Win32 WM_COPYDATA loopback with a mock Everything window.
	mockReady := make(chan uintptr, 1)
	mockDone := make(chan struct{})
	defer close(mockDone)

	var seenQuery string
	mockProc := syscall.NewCallback(func(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
		if msg == wmCopyData && lParam != 0 {
			var cds copyDataStruct
			_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&cds)), lParam, unsafe.Sizeof(cds))
			if cds.dwData == everythingIPCCopyDataQuery2W && cds.cbData >= 30 && cds.lpData != 0 {
				raw := make([]byte, int(cds.cbData))
				_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&raw[0])), cds.lpData, uintptr(cds.cbData))
				replyHwnd := uintptr(binary.LittleEndian.Uint32(raw[0:4]))
				replyMsg := uintptr(binary.LittleEndian.Uint32(raw[4:8]))
				qUnits := make([]uint16, 0, (len(raw)-28)/2)
				for pos := 28; pos+1 < len(raw); pos += 2 {
					u := binary.LittleEndian.Uint16(raw[pos : pos+2])
					if u == 0 {
						break
					}
					qUnits = append(qUnits, u)
				}
				seenQuery = string(utf16.Decode(qUnits))
				go func(target, msgID, src uintptr, data []byte) {
					respCDS := copyDataStruct{
						dwData: msgID,
						cbData: uint32(len(data)),
						lpData: uintptr(unsafe.Pointer(&data[0])),
					}
					var sendRes uintptr
					_, _, _ = procSendMessageTimeoutW.Call(target, wmCopyData, src, uintptr(unsafe.Pointer(&respCDS)), smtoAbortIfHung, 500, uintptr(unsafe.Pointer(&sendRes)))
					runtime.KeepAlive(data)
					runtime.KeepAlive(respCDS)
				}(replyHwnd, replyMsg, hwnd, replyBytes)
				return 1
			}
		}
		r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
		return r
	})

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		clsName, _ := windows.UTF16PtrFromString("EnvDockMockEverything_" + hex.EncodeToString([]byte{1, 2, 3, 4}))
		hInst, _, _ := procGetModuleHandleW.Call(0)
		wc := wndClassExW{
			cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			lpfnWndProc:   mockProc,
			hInstance:     hInst,
			lpszClassName: clsName,
		}
		_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		hwnd, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(clsName)), 0, 0, 0, 0, 0, 0, 0, 0, hInst, 0)
		mockReady <- hwnd
		if hwnd == 0 {
			return
		}
		defer procDestroyWindow.Call(hwnd)
		var m winMsg
		for {
			select {
			case <-mockDone:
				return
			default:
			}
			for {
				has, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), hwnd, 0, 0, pmRemove)
				if has == 0 {
					break
				}
				_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
				_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
			}
			_, _, _ = procMsgWaitForMultipleObjects.Call(0, 0, 0, 20, qsAllInput)
		}
	}()

	mockHwnd := <-mockReady
	if mockHwnd == 0 {
		t.Fatal("failed to create mock Everything IPC window")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	res, _, err := queryEverythingWindow(ctx, mockHwnd, "mock", "周报.docx", 0, 20, everythingIPCSortDateModDesc)
	if err != nil {
		t.Fatalf("queryEverythingWindow: %v", err)
	}
	if seenQuery != "周报.docx" {
		t.Fatalf("mock received query %q; want 周报.docx", seenQuery)
	}
	if !res.Available || res.Total != 7 || len(res.Items) != 2 || res.Items[0].Name != "周报.docx" {
		t.Fatalf("unexpected round-trip result: %+v", res)
	}
}

func TestEverythingLiveGeekAndSpeedIfRunning(t *testing.T) {
	if os.Getenv("CI") != "" {
		t.Skip("live Everything benchmark runs on local Windows host")
	}
	st := DetectEverything("")
	if !st.Available {
		t.Skip("Everything not running on test machine")
	}

	WarmEverythingIndex("")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		everythingHanziIdx.mu.RLock()
		ready := everythingHanziIdx.ready
		everythingHanziIdx.mu.RUnlock()
		if ready {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	rules := FileSearchRules{
		PriorityDirs: DefaultPriorityDirs(),
		ExcludeNoise: true,
	}

	InvalidateEverythingCache()
	for _, q := range []string{"geek.exe", "geek", "geek64.exe", "zhoubao", "zb", "zhoub", "zb docx", "code"} {
		ctx, cancel := context.WithTimeout(context.Background(), 2000*time.Millisecond)
		t0 := time.Now()
		res, err := QueryEverythingWithRules(ctx, q, 0, 25, "", rules)
		dur := time.Since(t0)
		cancel()
		if err != nil {
			t.Fatalf("QueryEverythingWithRules(%q) failed in %v: %v", q, dur, err)
		}
		top := ""
		if len(res.Items) > 0 {
			top = res.Items[0].Path
		}
		t.Logf("COLD %-12q -> total=%-6d items=%-2d time=%-8v top=%q", q, res.Total, len(res.Items), dur.Round(time.Microsecond), top)
	}

	InvalidateEverythingCache()
	for _, q := range []string{"gee", "geek", "geek.exe", "zhoubao", "zb"} {
		ctx, cancel := context.WithTimeout(context.Background(), 2000*time.Millisecond)
		t0 := time.Now()
		res, err := QueryEverythingWithRules(ctx, q, 0, 25, "", rules)
		dur := time.Since(t0)
		cancel()
		if err != nil {
			t.Fatalf("incremental QueryEverythingWithRules(%q) failed: %v", q, err)
		}
		t.Logf("INCR %-12q -> total=%-6d items=%-2d time=%-8v", q, res.Total, len(res.Items), dur.Round(time.Microsecond))
	}

	for _, q := range []string{"geek.exe", "zhoubao"} {
		ctx, cancel := context.WithTimeout(context.Background(), 2000*time.Millisecond)
		t0 := time.Now()
		res, err := QueryEverythingWithRules(ctx, q, 0, 25, "", rules)
		dur := time.Since(t0)
		cancel()
		if err != nil {
			t.Fatalf("cached QueryEverythingWithRules(%q) failed: %v", q, err)
		}
		t.Logf("HOT  %-12q -> total=%-6d items=%-2d time=%-8v", q, res.Total, len(res.Items), dur.Round(time.Microsecond))
	}
}

func TestShellFileDataObjectAndDropFilesPayload(t *testing.T) {
	// 1. Verify DROPFILES binary encoding (20-byte header + UTF-16LE + double NUL).
	samplePath := `D:\Docs\周报 2026.docx`
	payload := buildDropFilesPayload(samplePath)
	if len(payload) < 24 {
		t.Fatalf("payload too short: %d", len(payload))
	}
	if pFiles := binary.LittleEndian.Uint32(payload[0:4]); pFiles != 20 {
		t.Fatalf("pFiles = %d; want 20", pFiles)
	}
	if fWide := binary.LittleEndian.Uint32(payload[16:20]); fWide != 1 {
		t.Fatalf("fWide = %d; want 1", fWide)
	}
	// Check double NUL terminator (last 4 bytes must be zero).
	if payload[len(payload)-4] != 0 || payload[len(payload)-3] != 0 || payload[len(payload)-2] != 0 || payload[len(payload)-1] != 0 {
		t.Fatalf("missing double NUL terminator in DROPFILES payload")
	}

	// 2. Verify real Windows Shell IDataObject creation supports CF_HDROP.
	tmpFile := filepath.Join(t.TempDir(), "拖拽测试.txt")
	if err := os.WriteFile(tmpFile, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	errCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		r1, _, _ := procOleInitialize.Call(0)
		if int32(r1) >= 0 {
			defer procOleUninitialize.Call()
		}
		dataObj, err := createShellFileDataObject(tmpFile)
		if err != nil {
			errCh <- err
			return
		}
		defer comRelease(unsafe.Pointer(dataObj))

		fmtEtc := formatEtc{
			cfFormat: cfHDrop,
			dwAspect: dvAspectContent,
			lindex:   -1,
			tymed:    tymedHGlobal,
		}
		r1, _, _ = syscall.SyscallN(
			dataObj.vtbl.queryGetData,
			uintptr(unsafe.Pointer(dataObj)),
			uintptr(unsafe.Pointer(&fmtEtc)),
		)
		if hr := int32(r1); hr != 0 {
			errCh <- formatHRESULT("IDataObject.QueryGetData(CF_HDROP)", hr)
			return
		}
		if err := attachShellDragImage(dataObj, tmpFile); err != nil {
			errCh <- err
			return
		}
		errCh <- nil
	}()
	if err := <-errCh; err != nil {
		t.Fatalf("createShellFileDataObject / CF_HDROP check failed: %v", err)
	}

	// 3. Verify HandleDragBrokerArgs rejects malformed arguments cleanly.
	if handled, code := HandleDragBrokerArgs([]string{"--other"}); handled || code != 0 {
		t.Fatalf("unrelated args handled=%v code=%d", handled, code)
	}
	for _, bad := range [][]string{
		{dragBrokerFlag},
		{dragBrokerFlag, "notapid", `\\.\pipe\EnvDock-Drag-abc`},
		{dragBrokerFlag, "123", `\\.\pipe\WrongPrefix`},
	} {
		if handled, code := HandleDragBrokerArgs(bad); !handled || code != int(windows.ERROR_INVALID_PARAMETER) {
			t.Errorf("malformed drag broker args %v: handled=%v code=%d", bad, handled, code)
		}
	}

	// 4. Verify custom COM IDropSource vtable (QueryInterface, AddRef, Release, QueryContinueDrag, GiveFeedback).
	src := &goDropSource{vtbl: ensureDropSourceVtbl(), refCount: 1, primaryVK: vkLButton}
	qiOutPtr := new(uintptr)
	iidCopy := iidIDropSource
	var pinner runtime.Pinner
	pinner.Pin(src.vtbl)
	pinner.Pin(src)
	pinner.Pin(qiOutPtr)
	pinner.Pin(&iidCopy)
	defer pinner.Unpin()

	r1, _, _ := syscall.SyscallN(src.vtbl.queryInterface, uintptr(unsafe.Pointer(src)), uintptr(unsafe.Pointer(&iidCopy)), uintptr(unsafe.Pointer(qiOutPtr)))
	if int32(r1) != 0 || *qiOutPtr != uintptr(unsafe.Pointer(src)) || src.refCount != 2 {
		t.Fatalf("IDropSource.QueryInterface failed: hr=0x%X out=0x%X want=0x%X ref=%d", uint32(r1), *qiOutPtr, uintptr(unsafe.Pointer(src)), src.refCount)
	}
	r1, _, _ = syscall.SyscallN(src.vtbl.release, uintptr(unsafe.Pointer(src)))
	if r1 != 1 || src.refCount != 1 {
		t.Fatalf("IDropSource.Release failed: r1=%d ref=%d", r1, src.refCount)
	}
	r1, _, _ = syscall.SyscallN(src.vtbl.queryContinueDrag, uintptr(unsafe.Pointer(src)), 1, 0)
	if int32(r1) != dragDropSCancel {
		t.Fatalf("IDropSource.QueryContinueDrag(esc=1) = 0x%X; want DRAGDROP_S_CANCEL", uint32(r1))
	}
	r1, _, _ = syscall.SyscallN(src.vtbl.giveFeedback, uintptr(unsafe.Pointer(src)), uintptr(dropEffectCopy))
	if int32(r1) != dragDropSUseDefaultCursors {
		t.Fatalf("IDropSource.GiveFeedback = 0x%X; want DRAGDROP_S_USEDEFAULTCURSORS", uint32(r1))
	}

	// 5. Verify SHDoDragDrop + startDragInputPump actually drives OLE's capture
	// loop (receiving WM_MOUSEMOVE, rendering SysDragImage, and exiting cleanly
	// without hanging when mouse button is not held).
	pumpErrCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		dragTID := windows.GetCurrentThreadId()
		r1, _, _ := procOleInitialize.Call(0)
		if int32(r1) >= 0 {
			defer procOleUninitialize.Call()
		}
		dataObj, err := createShellFileDataObject(tmpFile)
		if err != nil {
			pumpErrCh <- err
			return
		}
		defer comRelease(unsafe.Pointer(dataObj))
		if err := attachShellDragImage(dataObj, tmpFile); err != nil {
			pumpErrCh <- err
			return
		}
		// Use a canceling drop source so the test never drops a file onto whatever
		// window happens to sit under the cursor while still exercising OLE capture.
		var qCalls int32
		testVtbl := &iDropSourceVtbl{
			iUnknownVtbl: ensureDropSourceVtbl().iUnknownVtbl,
			queryContinueDrag: syscall.NewCallback(func(this, esc, keys uintptr) uintptr {
				qCalls++
				if qCalls >= 2 {
					return uintptr(uint32(dragDropSCancel))
				}
				return 0
			}),
			giveFeedback: ensureDropSourceVtbl().giveFeedback,
		}
		testSrc := &goDropSource{vtbl: testVtbl, refCount: 1, primaryVK: vkLButton}
		var tp runtime.Pinner
		tp.Pin(testVtbl)
		tp.Pin(testSrc)
		defer tp.Unpin()

		stopPump := startDragInputPump(dragTID, vkLButton)
		var eff uint32
		r1, _, _ = procSHDoDragDrop.Call(0, uintptr(unsafe.Pointer(dataObj)), uintptr(unsafe.Pointer(testSrc)), uintptr(dropEffectCopy|dropEffectLink), uintptr(unsafe.Pointer(&eff)))
		stopPump()
		if int32(r1) != dragDropSCancel || qCalls < 2 {
			pumpErrCh <- formatHRESULT("SHDoDragDrop(pumped)", int32(r1))
			return
		}
		pumpErrCh <- nil
	}()
	select {
	case err := <-pumpErrCh:
		if err != nil {
			t.Fatalf("pumped SHDoDragDrop failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("pumped SHDoDragDrop hung (input pump did not drive OLE loop)")
	}
}

func TestEverythingInstallerHelpers(t *testing.T) {
	sample := "c42efad041d4c0bb4d4ac97ae7cbe89f153ec1fe078772392e749c7f5d5282d3 *Everything-1.4.1.1032.x64-Setup.exe\r\n" +
		"781a31b440045219752a1bb40fbd204b1d96964d4bf56af01b18e3d549b037aa *Everything-1.4.1.1032.x86-Setup.exe\r\n"
	got, err := parseVoidtoolsSHA256(sample, "Everything-1.4.1.1032.x64-Setup.exe")
	if err != nil || got != fallbackX64SHA256 {
		t.Fatalf("parseVoidtoolsSHA256 = (%q, %v), want %q", got, err, fallbackX64SHA256)
	}
	if _, err := parseVoidtoolsSHA256(sample, "Missing.exe"); err == nil {
		t.Fatal("expected error for missing filename in sha256 list")
	}

	for _, good := range []string{"https://www.voidtools.com/Everything-1.4.1.1032.x64-Setup.exe", "https://voidtools.com/downloads/"} {
		u, _ := url.Parse(good)
		if err := validateVoidtoolsURL(u); err != nil {
			t.Errorf("validateVoidtoolsURL(%q) rejected valid URL: %v", good, err)
		}
	}
	for _, bad := range []string{"http://www.voidtools.com/a.exe", "https://evil.example.com/a.exe", "https://voidtools.com.evil.com/a.exe"} {
		u, _ := url.Parse(bad)
		if err := validateVoidtoolsURL(u); err == nil {
			t.Errorf("validateVoidtoolsURL(%q) accepted untrusted URL", bad)
		}
	}
}
