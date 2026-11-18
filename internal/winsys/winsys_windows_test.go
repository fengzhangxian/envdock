package winsys

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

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

func TestAutostartCommand(t *testing.T) {
	path := `C:\Program Files\EnvDock\EnvDock.exe`
	want := `"C:\Program Files\EnvDock\EnvDock.exe"`
	if got, err := autostartCommand(path); err != nil || got != want {
		t.Errorf("autostartCommand = %q, %v; want %q", got, err, want)
	}
	if !autostartMatches(want, strings.ToLower(path)) || autostartMatches(want, `C:\Other\EnvDock.exe`) || autostartMatches(want+" mcp", path) || autostartMatches("", path) {
		t.Fatal("autostart must match this exact executable without extra arguments")
	}
	if _, err := autostartCommand(`C:\` + strings.Repeat("界", 265)); err == nil {
		t.Error("autostartCommand accepted an oversized command")
	}
}

func TestBrowserURL(t *testing.T) {
	for input, want := range map[string]string{
		"https://example.com/path?q=x%20y#frag": "https://example.com/path?q=x%20y#frag",
		"HTTP://example.com:8080/":              "http://example.com:8080/",
		"https://[::1]/":                        "https://[::1]/",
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
