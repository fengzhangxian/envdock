package middleware

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestDetectWindowsServiceClassification(t *testing.T) {
	t.Setenv("ENVDOCK_TEST_PROGRAMS", `C:\Program Files`)
	cases := []struct {
		name, display, command, kind, path string
	}{
		{"company-db", "Company DB", `"%ENVDOCK_TEST_PROGRAMS%\MySQL\bin\MYSQLD.EXE" --defaults-file="C:\Config Files\my.ini"`, "mysql", `C:\Program Files\MySQL\bin\MYSQLD.EXE`},
		{"MariaDB11", "MariaDB 11", `C:\apps\mysqld.exe --password=secret`, "mariadb", `C:\apps\mysqld.exe`},
		{"postgresql-x64-16", "PostgreSQL 16", `"C:\Program Files\PostgreSQL\16\bin\pg_ctl.exe" runservice`, "postgresql", `C:\Program Files\PostgreSQL\16\bin\pg_ctl.exe`},
		{"SearchProd", "Search Production", `C:\Elastic\bin\elasticsearch-service-x64.exe //RS//SearchProd`, "elasticsearch", `C:\Elastic\bin\elasticsearch-service-x64.exe`},
		{"RedisTest", "", `C:\Redis\redis-server.exe --service-run redis.windows.conf`, "redis", `C:\Redis\redis-server.exe`},
		{"RabbitMQ", "RabbitMQ", `"C:\Program Files\erl\bin\erlsrv.exe"`, "rabbitmq", `C:\Program Files\erl\bin\erlsrv.exe`},
		{"OtherErlang", "Other Erlang", `C:\erl\bin\erlsrv.exe`, "", ""},
		// Wrapper services are identified by the service or display name; the
		// command line is only evidence and never becomes a launch target.
		{"MySQL80", "MySQL Server", `C:\Windows\System32\cmd.exe /c C:\Tools\mysqld.exe`, "mysql", `C:\Windows\System32\cmd.exe`},
		{"mysql_relative", "MySQL", `bin\mysqld.exe`, "mysql", ""},
		{"mysql_ambiguous", "MySQL", `C:\Program Files\MySQL\bin\mysqld.exe`, "mysql", `C:\Program`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := detectWindowsService(tc.name, tc.display, tc.command)
			if ok != (tc.kind != "") || got.instance.Kind != tc.kind || got.binary != tc.path {
				t.Fatalf("classify = (%+v, %v), want kind %q and binary %q", got, ok, tc.kind, tc.path)
			}
			if !ok {
				return
			}
			name := tc.display
			if name == "" {
				name = tc.name
			}
			want := Instance{Name: name, Kind: tc.kind, Mode: ModeService, Service: tc.name}
			if !reflect.DeepEqual(got.instance, want) {
				t.Fatalf("service must not expose command-line arguments or launch configuration: got %+v, want %+v", got.instance, want)
			}
		})
	}
}

func TestDetectWindowsExecutableSources(t *testing.T) {
	root := t.TempDir()
	programFiles, portable := filepath.Join(root, "Program Files"), filepath.Join(root, "Portable")
	mysql := filepath.Join(programFiles, "MySQL", "MySQL Server 8.4", "bin", "mysqld.exe")
	mariadb := filepath.Join(programFiles, "MariaDB 11.4", "bin", "mariadbd.exe")
	redis := filepath.Join(portable, "redis-server.exe")
	elasticsearch := filepath.Join(portable, "elasticsearch.bat")
	installFile := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		// A basename inventory, not an execution or signature probe.
		if err := os.WriteFile(path, []byte("not executed"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{mysql, mariadb, redis, filepath.Join(portable, "redis-cli.exe"), elasticsearch} {
		installFile(path)
	}
	if err := os.Mkdir(filepath.Join(portable, "postgres.exe"), 0700); err != nil {
		t.Fatal(err)
	}
	got, err := detectWindowsExecutables(context.Background(), []string{programFiles}, []string{
		"", ".", "relative", `C:relative`, `\\example.invalid\share`, portable, portable, filepath.Dir(mysql),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("got %d candidates, want 4: %+v", len(got), got)
	}
	want := map[string]string{mysql: "mysql", mariadb: "mariadb", redis: "redis", elasticsearch: "elasticsearch"}
	for _, candidate := range got {
		i := candidate.instance
		if i.Kind != want[i.Executable] || i.Mode != ModeExecutable || i.WorkDir != filepath.Dir(i.Executable) || len(i.Args) != 0 || i.Service != "" {
			t.Errorf("bad executable candidate: %+v", i)
		}
		delete(want, i.Executable)
	}
}

func TestDetectWindowsDedupAndStableIDs(t *testing.T) {
	service := func(name, kind, binary string) windowsDetection {
		return windowsDetection{instance: Instance{Name: name, Kind: kind, Mode: ModeService, Service: name}, binary: binary}
	}
	exe := func(kind, path string) windowsDetection {
		return windowsDetection{instance: Instance{Kind: kind, Mode: ModeExecutable, Executable: path}, binary: path}
	}
	services := []windowsDetection{
		service("CustomRedisA", "redis", `C:\Redis\redis-server.exe`),
		service("customredisa", "redis", `c:\redis\redis-server.exe`),
		service("CustomRedisB", "redis", `C:\Redis\redis-server.exe`),
		service("PG16", "postgresql", `C:\PostgreSQL\16\bin\pg_ctl.exe`),
	}
	executables := []windowsDetection{
		exe("redis", `C:\REDIS\redis-server.exe`),
		exe("postgresql", `C:\PostgreSQL\16\bin\postgres.exe`),
		exe("redis", `C:\OtherRedis\redis-server.exe`),
		exe("redis", `c:\otherredis\redis-server.exe`),
		exe("mariadb", `C:\MariaDB\bin\mariadbd.exe`),
		exe("mariadb", `C:\MariaDB\bin\mysqld.exe`),
	}
	got := mergeWindowsDetections(services, executables)
	if len(got) != 5 {
		t.Fatalf("got %d candidates, want 5: %+v", len(got), got)
	}
	seenIDs := make(map[string]bool)
	for _, candidate := range got {
		i := candidate.instance
		if !strings.HasPrefix(i.ID, "detected-"+i.Kind+"-") || seenIDs[i.ID] {
			t.Errorf("invalid or repeated candidate ID: %q", i.ID)
		}
		seenIDs[i.ID] = true
		if i.Mode == ModeExecutable && i.Executable != `C:\OtherRedis\redis-server.exe` && i.Executable != `C:\MariaDB\bin\mariadbd.exe` {
			t.Errorf("unexpected executable candidate: %+v", i)
		}
	}
	slices.Reverse(services)
	slices.Reverse(executables)
	if reversed := mergeWindowsDetections(services, executables); !reflect.DeepEqual(got, reversed) {
		t.Fatalf("detection changed with inventory order: %+v vs %+v", got, reversed)
	}
}

func TestSkippableServiceConfig(t *testing.T) {
	// Per-user and protected services deny SERVICE_QUERY_CONFIG to standard
	// users. Detection must not report those as a partial failure, while a
	// genuine inventory error must still surface.
	for _, err := range []error{
		windows.ERROR_ACCESS_DENIED,
		fmt.Errorf("open service: %w", windows.ERROR_ACCESS_DENIED),
		windows.ERROR_SERVICE_DOES_NOT_EXIST,
		windows.ERROR_SERVICE_MARKED_FOR_DELETE,
	} {
		if !skippableServiceConfig(err) {
			t.Errorf("skippableServiceConfig(%v) = false, want true", err)
		}
	}
	for _, err := range []error{nil, errors.New("unexpected failure"), windows.ERROR_INVALID_HANDLE} {
		if skippableServiceConfig(err) {
			t.Errorf("skippableServiceConfig(%v) = true, want false", err)
		}
	}
}

func TestSkippableExecutableProbe(t *testing.T) {
	for _, err := range []error{
		os.ErrNotExist,
		os.ErrPermission,
		windows.ERROR_ACCESS_DENIED,
		&os.PathError{Op: "CreateFile", Path: `C:\Users\Admin\.local\share\ego\active_version_dir\minio.exe`, Err: errorUntrustedMountPoint},
		windows.ERROR_MOUNT_POINT_NOT_RESOLVED,
		windows.ERROR_CANT_ACCESS_FILE,
		windows.ERROR_CANT_RESOLVE_FILENAME,
		windows.ERROR_INVALID_REPARSE_DATA,
		windows.ERROR_REPARSE_TAG_INVALID,
		windows.ERROR_REPARSE_TAG_MISMATCH,
		windows.ERROR_REPARSE_POINT_ENCOUNTERED,
		windows.ERROR_BAD_PATHNAME,
		windows.ERROR_INVALID_NAME,
		windows.ERROR_DIRECTORY,
		windows.ERROR_NOT_READY,
	} {
		if !skippableExecutableProbe(err) {
			t.Errorf("skippableExecutableProbe(%v) = false, want true", err)
		}
	}
	for _, err := range []error{nil, errors.New("unexpected failure"), windows.ERROR_INVALID_HANDLE} {
		if skippableExecutableProbe(err) {
			t.Errorf("skippableExecutableProbe(%v) = true, want false", err)
		}
	}
}

func TestDetectWindowsExecutablesSkipsNonDirAndMissingPathDirs(t *testing.T) {
	root := t.TempDir()
	fileInPath := filepath.Join(root, "not-a-dir.txt")
	if err := os.WriteFile(fileInPath, []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	missingDir := filepath.Join(root, "missing")
	validDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(validDir, 0700); err != nil {
		t.Fatal(err)
	}
	redis := filepath.Join(validDir, "redis-server.exe")
	if err := os.WriteFile(redis, []byte("not executed"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := detectWindowsExecutables(context.Background(), nil, []string{
		fileInPath,
		missingDir,
		strings.ReplaceAll(validDir, `\`, `/`),
		strings.ToUpper(validDir),
	}, nil)
	if err != nil {
		t.Fatalf("detectWindowsExecutables() err = %v, want nil", err)
	}
	if len(got) != 1 || got[0].instance.Executable != redis {
		t.Fatalf("detectWindowsExecutables() = %+v, want single redis candidate %q", got, redis)
	}
}

func TestDetectWindowsWrapperServiceKeyword(t *testing.T) {
	cases := []struct{ name, display, kind, version string }{
		{"CodexEMQX532", "Codex EMQX 5.3.2 (1883)", "emqx", "5.3.2"},
		{"CodexKafka431", "Codex Kafka 4.3.1 (9092)", "kafka", "4.3.1"},
		{"CodexRedis810", "Codex Redis 8.10 (6379)", "redis", "8.10"},
		{"CodexMySQL84", "Codex MySQL 8.4 (3307)", "mysql", "8.4"},
	}
	for _, tc := range cases {
		got, ok := detectWindowsService(tc.name, tc.display, `"C:\local-service\service-wrappers\`+tc.name+`.exe"`)
		if !ok || got.instance.Kind != tc.kind || got.instance.Version != tc.version || got.instance.Mode != ModeService || got.instance.Service != tc.name {
			t.Errorf("%s: %+v, %v", tc.name, got.instance, ok)
		}
	}
	if _, ok := detectWindowsService("McmSvc", "Microsoft Connected Cache", `C:\Windows\System32\svchost.exe -k netsvcs`); ok {
		t.Error("unrelated wrapper must not be classified")
	}
}

func TestDetectWindowsPortableScripts(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(`local-service\kafka\bin\windows\kafka-server-start.bat`, "echo kafka")
	write(`local-service\kafka\config\server.properties`, "process.roles=broker")
	write(`local-service\emqx\5.3.2\bin\emqx.cmd`, "echo emqx")
	write(`local-service\elasticsearch\elasticsearch-7.17.24\bin\elasticsearch.bat`, "echo es")
	write(`local-service\redis\redis-server.exe`, "not executed")
	write(`local-service\redis\redis.conf`, "port 6379")
	got, err := detectWindowsExecutables(context.Background(), nil, nil, []string{root})
	if err != nil {
		t.Fatal(err)
	}
	byKind := make(map[string]Instance)
	for _, candidate := range got {
		byKind[candidate.instance.Kind] = candidate.instance
	}
	kafka, ok := byKind["kafka"]
	if !ok || len(kafka.Args) != 1 || !strings.EqualFold(filepath.Base(kafka.Args[0]), "server.properties") || kafka.Mode != ModeExecutable {
		t.Fatalf("kafka script: %+v (all: %+v)", kafka, got)
	}
	if emqx := byKind["emqx"]; emqx.Version != "5.3.2" || len(emqx.Args) != 1 || emqx.Args[0] != "console" {
		t.Errorf("emqx script: %+v", emqx)
	}
	if es := byKind["elasticsearch"]; es.Version != "7.17.24" {
		t.Errorf("elasticsearch script: %+v", es)
	}
	if redis := byKind["redis"]; len(redis.Args) != 1 || redis.Args[0] != "redis.conf" {
		t.Errorf("redis executable: %+v", redis)
	}
}

func TestWindowsVersionToken(t *testing.T) {
	for text, want := range map[string]string{
		"Codex Kafka 4.3.1 (9092)": "4.3.1",
		"127.0.0.1:3306":           "",
		"elasticsearch-7.17.24":    "7.17.24",
		"5.3.2":                    "5.3.2",
		"MySQL80":                  "",
	} {
		if got := windowsVersionToken(text); got != want {
			t.Errorf("windowsVersionToken(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestDetectWindowsCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := new(Manager).Detect(ctx); len(got) != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("Detect(canceled) = (%+v, %v)", got, err)
	}
}

func TestDetectWindowsReadOnlySCMSmoke(t *testing.T) {
	// Exercise the real read-only APIs without assuming any middleware is
	// installed or requiring an elevated or write-capable SCM session.
	// Offer one known PATH candidate so this also verifies executable results
	// survive an SCM access error on machines with a restricted inventory.
	executable := filepath.Join(t.TempDir(), "redis-server.exe")
	if err := os.WriteFile(executable, []byte("not executed"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(executable))
	manager := new(Manager)
	got, err := manager.Detect(context.Background())
	if err != nil {
		t.Logf("inventory was incomplete: %v", err)
	}
	if !slices.ContainsFunc(got, func(i Instance) bool {
		return i.Mode == ModeExecutable && i.Kind == "redis" && i.Executable == executable
	}) {
		t.Errorf("missing local PATH candidate %q", executable)
	}
	for _, i := range got {
		if i.Mode == ModeService && (i.Service == "" || i.Executable != "" || len(i.Args) != 0) {
			t.Errorf("invalid service candidate: %+v", i)
		}
		if manager.lookup(i.ID) != nil {
			t.Errorf("detection registered candidate %q", i.ID)
		}
	}
}
