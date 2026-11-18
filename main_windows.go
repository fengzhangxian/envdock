//go:build windows

package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"envdock/internal/desktop"
	"envdock/internal/mcpbridge"
	"envdock/internal/middleware"
	"envdock/internal/store"
	"envdock/internal/winsys"
	"envdock/internal/workbench"
	"golang.org/x/sys/windows"
)

//go:embed ui
var assets embed.FS

func main() {
	if handled, code := winsys.HandleElevatedArgs(os.Args[1:]); handled {
		os.Exit(code)
	}
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "EnvDock:", err)
		if len(os.Args) == 1 {
			text, encErr := windows.UTF16PtrFromString(err.Error())
			if encErr == nil {
				_, _ = windows.MessageBox(0, text, windows.StringToUTF16Ptr("环境坞 · EnvDock"), windows.MB_OK|windows.MB_ICONERROR)
			}
		}
		os.Exit(1)
	}
}

func run(args []string) error {
	proxy := len(args) == 1 && args[0] == "mcp"
	if len(args) > 0 && !proxy {
		return errors.New("未知参数；MCP 子命令为 mcp")
	}
	root := os.Getenv("ENVDOCK_DATA_DIR")
	if root == "" {
		local := os.Getenv("LOCALAPPDATA")
		if local == "" {
			return errors.New("无法定位本地应用数据目录")
		}
		root = filepath.Join(local, "EnvDock", "Data")
	}
	root, e := filepath.Abs(root)
	if e != nil {
		return e
	}
	endpoint, e := mcpbridge.Endpoint(root)
	if e != nil {
		return e
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if proxy {
		return mcpbridge.Proxy(ctx, endpoint, os.Stdin, os.Stdout)
	}
	name, e := windows.UTF16PtrFromString(`Global\EnvDock-` + filepath.Base(strings.ReplaceAll(endpoint, `\`, string(filepath.Separator))))
	if e != nil {
		return e
	}
	mutex, e := windows.CreateMutex(nil, false, name)
	if mutex != 0 {
		defer windows.CloseHandle(mutex)
	}
	if errors.Is(e, windows.ERROR_ALREADY_EXISTS) {
		return errors.New("工作台已经在运行，请从托盘打开")
	}
	if e != nil {
		return e
	}
	s, e := store.Open(root)
	if e != nil {
		return e
	}
	defer s.Close()
	platform := desktop.NewServices()
	svc := workbench.New(s, middleware.New(), platform)
	settings, e := svc.Settings(ctx)
	if e != nil {
		return e
	}
	ui, e := fs.Sub(assets, "ui")
	if e != nil {
		return e
	}
	lifetime, end := context.WithCancel(ctx)
	served := make(chan error, 1)
	retained := make(chan struct{})
	go func() {
		err := mcpbridge.Serve(lifetime, endpoint, svc.Tools(), svc.MCPCall)
		if err != nil {
			svc.MarkMCPFailed()
			fmt.Fprintln(os.Stderr, "EnvDock MCP:", err)
		}
		served <- err
	}()
	go func() { defer close(retained); svc.RunRetention(lifetime) }()
	e = desktop.Run(ui, desktop.Options{InitialHotkey: settings.Hotkey, Services: platform, MinimizeToTray: settings.MinimizeToTray, CloseToTray: settings.CloseToTray}, svc.Call)
	end()
	select {
	case err := <-served:
		e = errors.Join(e, err)
	case <-time.After(5 * time.Second):
		e = errors.Join(e, errors.New("MCP 后台服务未能及时停止"))
	}
	<-retained
	return e
}
