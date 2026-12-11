package winsys

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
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
	script := filepath.Join(dir, "shell,exec=ok.cmd")
	if err := os.WriteFile(script, []byte("@echo ok>\""+marker+"\"\r\n"), 0600); err != nil {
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
			return invokeDesktopShellExecute(shellDisp, execDispID, script, windows.SW_HIDE)
		})
	}()
	if err := <-errCh; err != nil {
		t.Fatalf("invoke desktop IShellDispatch2::ShellExecute: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(marker); err == nil && strings.Contains(string(data), "ok") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("desktop IShellDispatch2::ShellExecute did not execute %s", script)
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
