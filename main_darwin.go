//go:build darwin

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
	"syscall"
	"time"

	"envdock/internal/desktop"
	"envdock/internal/mcpbridge"
	"envdock/internal/middleware"
	"envdock/internal/store"
	"envdock/internal/winsys"
	"envdock/internal/workbench"
)

//go:embed ui
var assets embed.FS

func main() {
	args := os.Args[1:]
	if err := run(args); err != nil {
		fmt.Fprintln(os.Stderr, "EnvDock:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	proxy := len(args) == 1 && args[0] == "mcp"
	var dataOverride string
	if len(args) == 2 && args[0] == "--data-dir" {
		dataOverride = args[1]
	} else if len(args) > 0 && !proxy {
		return errors.New("未知参数；MCP 子命令为 mcp")
	}

	root, err := dataRoot(dataOverride)
	if err != nil {
		return err
	}
	if defaultRoot, err := defaultDataRoot(); err == nil {
		if samePath(root, defaultRoot) {
			_ = os.Unsetenv("ENVDOCK_DATA_DIR")
			winsys.SetAutostartArguments(nil)
		} else {
			_ = os.Setenv("ENVDOCK_DATA_DIR", root)
			winsys.SetAutostartArguments([]string{"--data-dir", root})
		}
	}

	endpoint, err := mcpbridge.Endpoint(root)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if proxy {
		return mcpbridge.Proxy(ctx, endpoint, os.Stdin, os.Stdout)
	}

	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	lockFile, err := os.OpenFile(filepath.Join(root, ".envdock.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lockFile.Close()
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("工作台已经在运行，请从菜单栏图标打开")
	}
	defer syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)

	s, err := store.Open(root)
	if err != nil {
		return err
	}
	defer s.Close()

	platform := desktop.NewServices()
	svc := workbench.New(s, middleware.New(), platform)
	settings, err := svc.StartupSettings(ctx)
	if err != nil {
		return err
	}
	ui, err := fs.Sub(assets, "ui")
	if err != nil {
		return err
	}

	lifetime, end := context.WithCancel(ctx)
	served := make(chan error, 1)
	retained := make(chan struct{})
	synced := make(chan struct{})
	webdavSynced := make(chan struct{})
	updated := make(chan struct{})
	go func() {
		err := mcpbridge.Serve(lifetime, endpoint, svc.Tools(), svc.MCPCall)
		if err != nil {
			svc.MarkMCPFailed()
			fmt.Fprintln(os.Stderr, "EnvDock MCP:", err)
		}
		served <- err
	}()
	go func() { defer close(retained); svc.RunRetention(lifetime) }()
	go func() { defer close(synced); svc.RunFavoriteSync(lifetime) }()
	go func() { defer close(webdavSynced); svc.RunWebDAVSync(lifetime) }()
	go func() { defer close(updated); svc.RunUpdateCheck(lifetime) }()
	go svc.WarmQuickApps()

	err = desktop.Run(ui, desktop.Options{
		InitialHotkey:               settings.Hotkey,
		InitialQuickSearchHotkey:    settings.QuickSearchHotkey,
		InitialQuickSearchHotkey2:   settings.QuickSearchHotkey2,
		InitialTheme:                settings.Theme,
		Services:                    platform,
		StartMinimized:              settings.StartMinimized,
		MinimizeToTray:              settings.MinimizeToTray,
		CloseToTray:                 settings.CloseToTray,
		QuickSwitchEnabled:          settings.QuickSwitchEnabled,
		ExplorerTypeToSearchEnabled: settings.ExplorerTypeToSearchEnabled,
	}, svc.Call)
	end()

	select {
	case serveErr := <-served:
		err = errors.Join(err, serveErr)
	case <-time.After(5 * time.Second):
		err = errors.Join(err, errors.New("MCP 后台服务未能及时停止"))
	}
	select {
	case <-retained:
	case <-time.After(10 * time.Second):
		err = errors.Join(err, errors.New("审计保留任务未能及时停止"))
	}
	select {
	case <-synced:
	case <-time.After(5 * time.Second):
		err = errors.Join(err, errors.New("收藏同步任务未能及时停止"))
	}
	select {
	case <-webdavSynced:
	case <-time.After(5 * time.Second):
		err = errors.Join(err, errors.New("WebDAV 同步任务未能及时停止"))
	}
	select {
	case <-updated:
	case <-time.After(5 * time.Second):
		err = errors.Join(err, errors.New("自动更新检查任务未能及时停止"))
	}
	return err
}

func dataRoot(override string) (string, error) {
	root := override
	if root == "" {
		root = os.Getenv("ENVDOCK_DATA_DIR")
	}
	if root == "" {
		return defaultDataRoot()
	}
	return filepath.Abs(root)
}

func defaultDataRoot() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", errors.New("无法定位用户主目录")
	}
	return filepath.Abs(filepath.Join(home, "Library", "Application Support", "EnvDock", "Data"))
}

func samePath(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}
