package middleware

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestServiceEntryTargetsParsesWrapperConfig(t *testing.T) {
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "CodexRedis810.exe")
	target := filepath.Join(dir, "redis", "redis-server.exe")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	config := `<?xml version="1.0" encoding="utf-8"?>
<service>
  <executable>` + target + `</executable>
  <arguments>redis.conf</arguments>
  <workingdirectory>` + filepath.Dir(target) + `</workingdirectory>
</service>`
	if err := os.WriteFile(strings.TrimSuffix(wrapper, filepath.Ext(wrapper))+".xml", []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	targets := serviceEntryTargets(wrapper)
	if len(targets) < 2 {
		t.Fatalf("targets = %v, want wrapper and program entry", targets)
	}
	if !containsFold(targets, target) {
		t.Fatalf("targets = %v, want %s", targets, target)
	}
}

func TestServiceEntryTargetsParsesWrappedCommand(t *testing.T) {
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "CodexKafka431.exe")
	script := filepath.Join(dir, "kafka", "kafka-server-start.bat")
	config := `<service><executable>cmd.exe</executable>` +
		`<arguments>/c "` + script + `" "server.properties"</arguments></service>`
	if err := os.WriteFile(strings.TrimSuffix(wrapper, filepath.Ext(wrapper))+".xml", []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	if targets := serviceEntryTargets(wrapper); !containsFold(targets, script) {
		t.Fatalf("targets = %v, want wrapped script %s", targets, script)
	}
}

func TestServiceEntryTargetsWithoutConfigStaysWrapper(t *testing.T) {
	wrapper := filepath.Join(t.TempDir(), "NativeService.exe")
	targets := serviceEntryTargets(wrapper)
	if len(targets) != 1 || !strings.EqualFold(targets[0], wrapper) {
		t.Fatalf("targets = %v, want only the wrapper", targets)
	}
}

func TestMergeWindowsDetectionsMergesWrapperEntry(t *testing.T) {
	entry := filepath.Join(t.TempDir(), "redis", "redis-server.exe")
	service := windowsDetection{
		instance: Instance{Name: "Codex Redis", Kind: "redis", Mode: ModeService, Service: "CodexRedis810"},
		binary:   filepath.Join(t.TempDir(), "CodexRedis810.exe"),
		targets:  []string{entry},
	}
	executable := windowsDetection{
		instance: Instance{Name: "Redis", Kind: "redis", Mode: ModeExecutable, Executable: entry},
		binary:   entry,
	}
	merged := mergeWindowsDetections([]windowsDetection{service}, []windowsDetection{executable})
	if len(merged) != 1 {
		t.Fatalf("merged = %d items, want the service only: %+v", len(merged), merged)
	}
	if merged[0].instance.Mode != ModeService || !strings.EqualFold(merged[0].instance.Entry, entry) {
		t.Fatalf("merged entry = %+v, want service carrying %s", merged[0].instance, entry)
	}
}

func TestMergeWindowsDetectionsKeepsDifferentInstall(t *testing.T) {
	service := windowsDetection{
		instance: Instance{Name: "Codex MySQL", Kind: "mysql", Mode: ModeService, Service: "CodexMySQL84"},
		binary:   "C:\\wrappers\\CodexMySQL84.exe",
		targets:  []string{"D:\\local-service\\mysql\\bin\\mysqld.exe"},
	}
	executable := windowsDetection{
		instance: Instance{Name: "MySQL", Kind: "mysql", Mode: ModeExecutable, Executable: "C:\\Program Files\\MySQL\\MySQL Server 8.4\\bin\\mysqld.exe"},
		binary:   "C:\\Program Files\\MySQL\\MySQL Server 8.4\\bin\\mysqld.exe",
	}
	if merged := mergeWindowsDetections([]windowsDetection{service}, []windowsDetection{executable}); len(merged) != 2 {
		t.Fatalf("merged = %d items, want both installations: %+v", len(merged), merged)
	}
}

func TestMarkUnregisteredExecutables(t *testing.T) {
	instances := []Instance{
		{Name: "MySQL", Mode: ModeExecutable, Executable: "C:\\Program Files\\MySQL\\MySQL Server 8.4\\bin\\mysqld.exe"},
		{Name: "Elasticsearch", Mode: ModeExecutable, Executable: "D:\\local-service\\elasticsearch\\bin\\elasticsearch.bat"},
		{Name: "Redis", Mode: ModeService, Service: "CodexRedis810"},
	}
	markUnregisteredExecutables(instances, []string{"C:\\Program Files", ""})
	if !instances[0].UnregisteredService {
		t.Fatal("Program Files install was not flagged")
	}
	if instances[1].UnregisteredService || instances[2].UnregisteredService {
		t.Fatalf("unexpected flags: %+v", instances)
	}
}

func TestProcessImagePathMatchesExecutable(t *testing.T) {
	want, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	process, err := windows.GetCurrentProcess()
	if err != nil {
		t.Fatal(err)
	}
	got, ok := processImagePath(process)
	if !ok || !strings.EqualFold(filepath.Clean(got), filepath.Clean(want)) {
		t.Fatalf("process image = %q, %v; want %q", got, ok, want)
	}
}

func containsFold(values []string, want string) bool {
	for _, value := range values {
		if strings.EqualFold(filepath.Clean(value), filepath.Clean(want)) {
			return true
		}
	}
	return false
}

func TestServiceEntryTargetsQuotedScriptAndArguments(t *testing.T) {
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "CodexKafka431.exe")
	script := filepath.Join(dir, "kafka", "kafka-server-start.bat")
	properties := filepath.Join(dir, "kafka", "config", "server.properties")
	config := `<service><executable>C:\Windows\System32\cmd.exe</executable>` +
		`<arguments>/d /c "` + script + ` ` + properties + `"</arguments></service>`
	if err := os.WriteFile(strings.TrimSuffix(wrapper, filepath.Ext(wrapper))+".xml", []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	if targets := serviceEntryTargets(wrapper); !containsFold(targets, script) {
		t.Fatalf("targets = %v, want quoted script %s", targets, script)
	}
}

func TestServiceAndExecutableStateNames(t *testing.T) {
	if got := serviceStateName(windows.SERVICE_RUNNING); got != "running" {
		t.Fatalf("running service state = %q", got)
	}
	if got := serviceStateName(windows.SERVICE_STOPPED); got != "stopped" {
		t.Fatalf("stopped service state = %q", got)
	}
	if got := serviceStateName(windows.SERVICE_START_PENDING); got != "unknown" {
		t.Fatalf("pending service state = %q", got)
	}
	redis := filepath.Join("C:", "Tools", "redis-server.exe")
	running := map[string]bool{strings.ToLower(redis): true}
	if got := executableStateName(redis, running); got != "running" {
		t.Fatalf("running executable state = %q", got)
	}
	if got := executableStateName(filepath.Join("C:", "Tools", "other.exe"), running); got != "stopped" {
		t.Fatalf("stopped executable state = %q", got)
	}
	if got := executableStateName(filepath.Join("C:", "Tools", "start.bat"), running); got != "unknown" {
		t.Fatalf("script state = %q", got)
	}
}

func TestServiceCommandTargetsHandlesQuotedWrapper(t *testing.T) {
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "CodexRedis810.exe")
	entry := filepath.Join(dir, "redis", "redis-server.exe")
	config := `<service><executable>` + entry + `</executable></service>`
	if err := os.WriteFile(strings.TrimSuffix(wrapper, filepath.Ext(wrapper))+".xml", []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	targets := serviceCommandTargets(`"` + wrapper + `"`)
	if !containsFold(targets, entry) {
		t.Fatalf("targets = %v, want the wrapped entry %s", targets, entry)
	}
	if targets := serviceCommandTargets(`"bin\wrapper.exe"`); len(targets) != 0 {
		t.Fatalf("absolute check failed: %v", targets)
	}
}

func TestWindowsEntryArgumentsKeepsUnquotedPathsSeparate(t *testing.T) {
	args := `C:\kafka\config\server.properties C:\kafka\bin\windows\kafka-server-start.bat`
	entries := windowsEntryArguments(args)
	if len(entries) != 1 || !strings.HasSuffix(strings.ToLower(entries[0]), "kafka-server-start.bat") {
		t.Fatalf("entries = %v, want only the script", entries)
	}
}
