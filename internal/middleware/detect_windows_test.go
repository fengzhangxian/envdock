package middleware

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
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
		{"MySQL80", "MySQL Server", `C:\Windows\System32\cmd.exe /c C:\Tools\mysqld.exe`, "", ""},
		{"mysql_relative", "MySQL", `bin\mysqld.exe`, "", ""},
		{"mysql_ambiguous", "MySQL", `C:\Program Files\MySQL\bin\mysqld.exe`, "", ""},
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
	})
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
