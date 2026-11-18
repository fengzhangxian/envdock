package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"time"

	"golang.org/x/sys/windows/svc"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 3 || args[1] == "" {
		return fmt.Errorf("usage: fixture (service|console|listen) NAME PORT")
	}
	mode, name, port := args[0], args[1], args[2]
	n, err := strconv.Atoi(port)
	if err != nil || n < 0 || n > 65535 {
		return fmt.Errorf("invalid TCP port %q", port)
	}
	switch mode {
	case "service":
		if n == 0 {
			return fmt.Errorf("service mode requires an assigned port")
		}
		return svc.Run(name, service{name, port})
	case "console":
		cmd, stdin, err := startListener(name, port)
		if err != nil {
			return err
		}
		defer stdin.Close()
		return cmd.Wait()
	case "listen":
		return listen(name, port)
	default:
		return fmt.Errorf("unknown mode %q", mode)
	}
}

func startListener(name, port string) (*exec.Cmd, io.WriteCloser, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.Command(exe, "listen", name, port)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		stdin.Close()
		return nil, nil, err
	}
	return cmd, stdin, nil
}

func listen(name, port string) error {
	ln, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		return err
	}
	defer ln.Close()
	// The pipe reaches EOF even if the wrapper process terminates unexpectedly.
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		_ = ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if errors.Is(err, net.ErrClosed) {
			return nil
		}
		if err != nil {
			return err
		}
		_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
		_, _ = fmt.Fprintf(conn, "%s %d\n", name, os.Getpid())
		_ = conn.Close()
	}
}

type service struct{ name, port string }

func (s service) Execute(_ []string, requests <-chan svc.ChangeRequest, statuses chan<- svc.Status) (bool, uint32) {
	statuses <- svc.Status{State: svc.StartPending}
	cmd, stdin, err := startListener(s.name, s.port)
	if err != nil {
		return true, 1
	}
	defer stdin.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	running := svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	statuses <- running
	for {
		select {
		case <-done:
			return true, 2
		case request := <-requests:
			switch request.Cmd {
			case svc.Interrogate:
				statuses <- running
			case svc.Stop, svc.Shutdown:
				statuses <- svc.Status{State: svc.StopPending, WaitHint: 5000}
				_ = stdin.Close()
				select {
				case <-done:
				case <-time.After(3 * time.Second):
					_ = cmd.Process.Kill()
					<-done
				}
				return false, 0
			}
		}
	}
}
