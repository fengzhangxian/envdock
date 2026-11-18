package middleware

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var batchFixtureArgs = []string{"script-listener", "ordinary value with spaces", "-Ehttp.port=0", `C:\normal\path\`, "", "汉字"}

func TestBatchScriptLaunchOwnsListener(t *testing.T) {
	for _, extension := range []string{".bat", ".cmd"} {
		t.Run(extension, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			dir := filepath.Join(t.TempDir(), "install (test) with spaces")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			script := filepath.Join(dir, "Start with spaces"+extension)
			content := "@echo off\r\n\"" + exe + "\" \"-test.run=^TestBatchScriptFixture$\" -- %*\r\n"
			if err := os.WriteFile(script, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			m := New()
			i := Instance{ID: "script", Mode: ModeExecutable, Executable: script, WorkDir: dir, Args: batchFixtureArgs}
			if _, err := m.Control(ctx, i, "start"); !errors.Is(err, ErrNotRegistered) {
				t.Fatalf("unregistered script: %v", err)
			}
			i, err = m.Register(ctx, i)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := m.Control(context.Background(), i, "stop"); err != nil {
					t.Errorf("cleanup: %v", err)
				}
			})
			s, err := m.Control(ctx, i, "start")
			if err != nil || !s.Owned || s.Health != "reachable" {
				t.Fatalf("script start: %+v, %v", s, err)
			}
			verifyOwnedListener(t, s, 0)
			if s, err = m.Control(ctx, i, "stop"); err != nil || s.State != "stopped" || len(s.Listeners) != 0 {
				t.Fatalf("script stop: %+v, %v", s, err)
			}
		})
	}
}

func TestBatchScriptFixture(t *testing.T) {
	var args []string
	for n, arg := range os.Args {
		if arg == "--" {
			args = os.Args[n+1:]
			break
		}
	}
	if len(args) == 0 || args[0] != batchFixtureArgs[0] {
		return
	}
	if !slices.Equal(args, batchFixtureArgs) {
		t.Fatalf("script argv changed: got %q, want %q", args, batchFixtureArgs)
	}
	workDir, err := os.Getwd()
	if err != nil || filepath.Base(workDir) != "install (test) with spaces" {
		t.Fatalf("script working directory changed: %q, %v", workDir, err)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for {
		c, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
	}
}

func TestBatchScriptRejectsUnsafeRegistration(t *testing.T) {
	m := New()
	dir := t.TempDir()
	script := filepath.Join(dir, "plain.bat")
	if err := os.WriteFile(script, []byte("@echo off\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	valid := Instance{Mode: ModeExecutable, Executable: script}
	for _, invalid := range []string{`"`, `%PATH%`, `!VAR!`, `a^b`, `x&echo`, `a|b`, `<in`, `>out`, "a\rb", "a\nb", "a\tb", "a\x00b", `(a)`, `C:\with space\`} {
		i := valid
		i.Args = []string{invalid}
		if _, err := m.Register(context.Background(), i); err == nil {
			t.Errorf("accepted unsafe script argument %q", invalid)
		}
	}
	for _, path := range []string{`plain.bat`, `\\server\share\plain.cmd`, `\\?\C:\plain.bat`, filepath.Join(dir, "plain:stream.cmd"), filepath.Join(dir, "one%two", "plain.bat")} {
		i := valid
		i.Executable = path
		if _, err := m.Register(context.Background(), i); err == nil {
			t.Errorf("accepted unsafe script path %q", path)
		}
	}
	for _, workDir := range []string{`relative`, `\\server\share`, filepath.Join(dir, "bad&dir")} {
		i := valid
		i.WorkDir = workDir
		if _, err := m.Register(context.Background(), i); err == nil {
			t.Errorf("accepted unsafe script working directory %q", workDir)
		}
	}
	if _, err := batchCommandLine(`C:\Windows\System32\cmd.exe`, script, []string{strings.Repeat("a", 8192)}); err == nil {
		t.Fatal("accepted a command line past cmd.exe's limit")
	}
}

func TestNativeExecutableRejectsNonLocalPaths(t *testing.T) {
	m := New()
	valid := fixtureInstance(t)
	tests := []struct {
		path    string
		workDir bool
	}{
		{`\\server\share\native.exe`, false},
		{`\\?\C:\native.exe`, false},
		{`\\.\C:\native.exe`, false},
		{`C:\ordinary\native:stream.exe`, false},
		{`C:\ordinary\NUL.exe`, false},
		{`\\server\share\work`, true},
		{`\\?\C:\work`, true},
	}
	for _, tc := range tests {
		i := valid
		if tc.workDir {
			i.WorkDir = tc.path
		} else {
			i.Executable = tc.path
		}
		if _, err := m.Register(context.Background(), i); err == nil || !strings.Contains(err.Error(), "local drive") {
			t.Errorf("path %q was not rejected during syntactic validation: %v", tc.path, err)
		}
	}
}

func TestDetectPortableElasticsearchScript(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "elasticsearch-9.0.0", "bin")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "elasticsearch.bat")
	if err := os.WriteFile(path, []byte("@echo off\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, input := range []struct{ programFiles, pathDirs []string }{{[]string{root}, nil}, {nil, []string{dir}}} {
		items, err := detectWindowsExecutables(context.Background(), input.programFiles, input.pathDirs)
		if err != nil || len(items) != 1 || items[0].instance.Kind != "elasticsearch" ||
			items[0].instance.Mode != ModeExecutable || items[0].instance.Executable != path || items[0].versionPath != "" {
			t.Fatalf("portable Elasticsearch probe: %+v, %v", items, err)
		}
	}
}
