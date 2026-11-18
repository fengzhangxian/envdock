package integration

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	"envdock/internal/middleware"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const fixtureOptIn = "ENVDOCK_RUN_SERVICE_ACCEPTANCE"

func TestServiceFixtureConsole(t *testing.T) {
	exe := buildFixture(t, t.TempDir())
	m := middleware.New()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	instance, err := m.Register(ctx, middleware.Instance{
		Mode: middleware.ModeExecutable, Executable: exe, Args: []string{"console", "console-fixture", "0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		if _, err := m.Control(cleanup, instance, "stop"); err != nil {
			t.Errorf("stop console fixture: %v", err)
		}
	}()
	status, err := m.Control(ctx, instance, "start")
	if err != nil || !status.Owned || status.PID == 0 || status.Health != "reachable" {
		t.Fatalf("start console fixture: %+v, %v", status, err)
	}
	for _, listener := range status.Listeners {
		if listener.Protocol == "tcp" && listener.Address == "127.0.0.1" && listener.PID != status.PID {
			pid := verifyListener(t, exe, "console-fixture", listener.Port, status.PID)
			if pid != listener.PID {
				t.Fatalf("EnvDock listener PID %d, TCP response PID %d", listener.PID, pid)
			}
			return
		}
	}
	t.Fatalf("no child TCP listener in %+v", status)
}

func TestWindowsServiceAcceptance(t *testing.T) {
	if os.Getenv(fixtureOptIn) != "1" {
		t.Skip("explicit administrator opt-in required via accept-windows-service.ps1 -Run")
	}
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Fatal("run from an already elevated Windows terminal")
	}

	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("EnvDockAccept-%x", token[:])
	programFiles, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(programFiles, name+"-")
	if err != nil {
		t.Fatal(err)
	}
	keepFiles := false
	t.Cleanup(func() {
		if keepFiles {
			t.Errorf("retained fixture for manual cleanup: service %s, directory %s", name, dir)
			return
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove fixture directory: %v", err)
		}
	})
	exe := buildFixture(t, dir)
	reservation, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := reservation.Addr().(*net.TCPAddr).Port
	defer reservation.Close()
	args := []string{"service", name, strconv.Itoa(port)}
	scm, err := mgr.Connect()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = scm.Disconnect() })
	service, err := scm.CreateService(name, exe, mgr.Config{
		StartType: mgr.StartManual, ServiceType: windows.SERVICE_WIN32_OWN_PROCESS,
		ServiceStartName: `NT AUTHORITY\LocalService`, DisplayName: name,
	}, args...)
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	keepFiles = true
	t.Logf("created demand-start service %s with fixture %s", name, exe)
	command := append([]string{exe}, args...)
	t.Cleanup(func() {
		err := deleteFixtureService(service, command)
		closeErr := service.Close()
		if err != nil || closeErr != nil {
			t.Errorf("clean up %s: %v", name, errors.Join(err, closeErr))
			return
		}
		remaining, err := scm.OpenService(name)
		if err == nil {
			_ = remaining.Close()
		}
		if !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			t.Errorf("confirm %s removed from SCM: %v", name, err)
			return
		}
		keepFiles = false
		t.Logf("removed service %s", name)
	})
	if err := checkServiceCommand(service, command); err != nil {
		t.Fatal(err)
	}
	cfg, err := service.Config()
	if err != nil || cfg.StartType != mgr.StartManual || cfg.ServiceType != windows.SERVICE_WIN32_OWN_PROCESS {
		t.Fatalf("expected demand-start own-process service: %+v, %v", cfg, err)
	}
	m := middleware.New()
	instance, err := m.Register(t.Context(), middleware.Instance{Mode: middleware.ModeService, Service: name})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := m.Unregister(context.Background(), instance.ID); err != nil {
			t.Errorf("remove temporary middleware registration: %v", err)
		}
	}()
	if err := reservation.Close(); err != nil {
		t.Fatal(err)
	}

	var child windows.Handle
	for _, action := range []string{"start", "restart"} {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		status, controlErr := m.Control(ctx, instance, action)
		cancel()
		scmStatus, err := service.Query()
		if err != nil || scmStatus.State != svc.Running || scmStatus.ProcessId == 0 {
			t.Fatalf("%s SCM service: %+v, query error %v, middleware error %v", action, scmStatus, err, controlErr)
		}
		if child != 0 {
			waitForChildExit(t, child)
		}
		pid := verifyListener(t, exe, name, port, scmStatus.ProcessId)
		child, err = windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
		if err != nil {
			t.Fatalf("track fixture child PID %d: %v", pid, err)
		}
		defer windows.CloseHandle(child)
		t.Logf("%s: SCM PID %d, listener PID %d at 127.0.0.1:%d", action, scmStatus.ProcessId, pid, port)
		if controlErr != nil || !status.Running || status.PID != scmStatus.ProcessId || status.Health != "reachable" ||
			!slices.ContainsFunc(status.Listeners, func(l middleware.Listener) bool {
				return l.Protocol == "tcp" && l.Address == "127.0.0.1" && l.Port == port && l.PID == pid
			}) {
			t.Errorf("middleware %s did not attribute the verified child listener: %+v, %v", action, status, controlErr)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	status, err := m.Control(ctx, instance, "stop")
	if err != nil || status.State != "stopped" || status.Running || status.PID != 0 {
		t.Fatalf("middleware stop: %+v, %v", status, err)
	}
	scmStatus, err := service.Query()
	if err != nil || scmStatus.State != svc.Stopped {
		t.Errorf("SCM after middleware stop: %+v, %v", scmStatus, err)
	}
	waitForChildExit(t, child)
	conn, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", port), 3*time.Second)
	if err == nil {
		_ = conn.Close()
		t.Errorf("port %d still accepts TCP connections after stop", port)
	} else if !errors.Is(err, windows.WSAECONNREFUSED) {
		t.Errorf("verify port %d closed after stop: %v", port, err)
	}
}

func waitForChildExit(t *testing.T, child windows.Handle) {
	t.Helper()
	result, err := windows.WaitForSingleObject(child, 3000)
	if err != nil || result != windows.WAIT_OBJECT_0 {
		t.Errorf("fixture child did not exit after service transition: wait result %d, error %v", result, err)
	}
}

func buildFixture(t *testing.T, dir string) string {
	t.Helper()
	exe := filepath.Join(dir, "envdock-service-fixture.exe")
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	goExe := filepath.Join(runtime.GOROOT(), "bin", "go.exe")
	if output, err := exec.CommandContext(ctx, goExe, "build", "-mod=readonly", "-o", exe, "./cmd/envdock-service-fixture").CombinedOutput(); err != nil {
		t.Fatalf("build fixture: %v\n%s", err, output)
	}
	return exe
}

func checkServiceCommand(service *mgr.Service, expected []string) error {
	cfg, err := service.Config()
	if err != nil {
		return err
	}
	args, err := windows.DecomposeCommandLine(cfg.BinaryPathName)
	if err != nil || !slices.Equal(args, expected) {
		return fmt.Errorf("unexpected SCM executable or arguments for %s: %q (%v)", service.Name, cfg.BinaryPathName, err)
	}
	return nil
}

func deleteFixtureService(service *mgr.Service, expected []string) error {
	if err := checkServiceCommand(service, expected); err != nil {
		return err
	}
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		status, err := service.Query()
		if err != nil {
			return err
		}
		switch status.State {
		case svc.Stopped:
			return service.Delete()
		case svc.Running, svc.Paused:
			if _, err := service.Control(svc.Stop); err != nil &&
				!errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) && !errors.Is(err, windows.ERROR_SERVICE_CANNOT_ACCEPT_CTRL) {
				return err
			}
		}
	}
	return fmt.Errorf("timed out stopping service %s", service.Name)
}

func verifyListener(t *testing.T, exe, token string, port int, wrapperPID uint32) uint32 {
	t.Helper()
	address := fmt.Sprintf("127.0.0.1:%d", port)
	deadline := time.Now().Add(3 * time.Second)
	conn, err := net.DialTimeout("tcp4", address, 250*time.Millisecond)
	for err != nil && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		conn, err = net.DialTimeout("tcp4", address, 250*time.Millisecond)
	}
	if err != nil {
		t.Fatalf("connect to fixture on %s: %v", address, err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var reply string
	var pid uint32
	if _, err := fmt.Fscanln(conn, &reply, &pid); err != nil || reply != token || pid == 0 || pid == wrapperPID {
		t.Fatalf("unexpected fixture response on %s: %q, PID %d, wrapper PID %d, error %v", address, reply, pid, wrapperPID, err)
	}
	for _, id := range []uint32{wrapperPID, pid} {
		if err := checkProcessImage(id, exe); err != nil {
			t.Fatalf("verify fixture PID %d: %v", id, err)
		}
	}
	return pid
}

func checkProcessImage(pid uint32, exe string) error {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(process)
	var path [32768]uint16
	size := uint32(len(path))
	if err := windows.QueryFullProcessImageName(process, 0, &path[0], &size); err != nil {
		return err
	}
	image := windows.UTF16ToString(path[:size])
	actual, err := os.Stat(image)
	if err != nil {
		return err
	}
	expected, err := os.Stat(exe)
	if err != nil {
		return err
	}
	if !os.SameFile(actual, expected) {
		return fmt.Errorf("image %q is not fixture %q", image, exe)
	}
	return nil
}
