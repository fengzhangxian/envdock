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
	args := os.Args[1:]
	if handled, code := winsys.HandleElevatedArgs(args); handled {
		os.Exit(code)
	}
	if handled, code := winsys.HandleDragBrokerArgs(args); handled {
		os.Exit(code)
	}
	if err := run(args); err != nil {
		fmt.Fprintln(os.Stderr, "EnvDock:", err)
		// 提权重启与普通启动都带参数，界面启动失败时必须弹窗，不能只写
		// 到了用户看不到的 stderr。MCP 代理模式由客户端读取 stderr。
		if !(len(args) == 1 && args[0] == "mcp") {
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
	var dataOverride string
	if len(args) == 2 && args[0] == "--data-dir" {
		dataOverride = args[1]
	} else if len(args) > 0 && !proxy {
		return errors.New("未知参数；MCP 子命令为 mcp")
	}
	root, e := dataRoot(dataOverride)
	if e != nil {
		return e
	}
	// MCP 配置复制按 ENVDOCK_DATA_DIR 生成；提权重启只传 --data-dir，
	// 这里把实际根同步到该变量。默认根不写入（并清掉显式指向默认根的
	// 环境变量），避免把本机绝对路径带进可同步的 MCP 配置。
	if defaultRoot, err := defaultDataRoot(); err == nil {
		if samePath(root, defaultRoot) {
			if os.Getenv("ENVDOCK_DATA_DIR") != "" {
				if err := os.Unsetenv("ENVDOCK_DATA_DIR"); err != nil {
					return fmt.Errorf("clear data directory: %w", err)
				}
			}
			winsys.SetAutostartArguments(nil)
		} else {
			if err := os.Setenv("ENVDOCK_DATA_DIR", root); err != nil {
				return fmt.Errorf("set data directory: %w", err)
			}
			winsys.SetAutostartArguments([]string{"--data-dir", root})
		}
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
	name, e := instanceMutexName(endpoint)
	if e != nil {
		return e
	}
	if !winsys.IsElevated() {
		// Probe the running host before the UAC prompt so a second launch does
		// not ask for elevation only to find the workbench already open.
		if instanceRunning(name) {
			return errors.New("工作台已经在运行，请从托盘打开")
		}
		if e := winsys.RelaunchElevated(root); e != nil {
			if errors.Is(e, windows.ERROR_CANCELLED) {
				return nil // the user declined the UAC prompt
			}
			return e
		}
		return nil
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
	if e := winsys.MigrateAutostart(); e != nil {
		// The workbench still starts; the next settings save retries the task.
		fmt.Fprintln(os.Stderr, "EnvDock autostart:", e)
	}
	s, e := store.Open(root)
	if e != nil {
		return e
	}
	defer s.Close()
	platform := desktop.NewServices()
	svc := workbench.New(s, middleware.New(), platform)
	settings, e := svc.StartupSettings(ctx)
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
	go winsys.WarmDragBroker()
	defer winsys.CloseDragBroker()
	e = desktop.Run(ui, desktop.Options{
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
	case err := <-served:
		e = errors.Join(e, err)
	case <-time.After(5 * time.Second):
		e = errors.Join(e, errors.New("MCP 后台服务未能及时停止"))
	}
	select {
	case <-retained:
	case <-time.After(10 * time.Second):
		e = errors.Join(e, errors.New("审计保留任务未能及时停止"))
	}
	select {
	case <-synced:
	case <-time.After(5 * time.Second):
		e = errors.Join(e, errors.New("收藏定时同步任务未能及时停止"))
	}
	select {
	case <-webdavSynced:
	case <-time.After(5 * time.Second):
		e = errors.Join(e, errors.New("WebDAV 同步任务未能及时停止"))
	}
	select {
	case <-updated:
	case <-time.After(5 * time.Second):
		e = errors.Join(e, errors.New("自动更新检查任务未能及时停止"))
	}
	return e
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
	local := os.Getenv("LOCALAPPDATA")
	if local == "" {
		return "", errors.New("无法定位本地应用数据目录")
	}
	root, err := filepath.Abs(filepath.Join(local, "EnvDock", "Data"))
	if err != nil {
		return "", err
	}
	return root, nil
}

func samePath(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func instanceMutexName(endpoint string) (*uint16, error) {
	return windows.UTF16PtrFromString(`Global\EnvDock-` + filepath.Base(strings.ReplaceAll(endpoint, `\`, string(filepath.Separator))))
}

// instanceRunning reports whether another workbench already owns the
// single-instance mutex. A medium-integrity launch cannot open a mutex created
// by the elevated workbench, so access denied also means an instance is
// running. The probe closes the name immediately when it created it so the
// elevated process can still create the real mutex.
func instanceRunning(name *uint16) bool {
	handle, err := windows.CreateMutex(nil, false, name)
	if handle != 0 {
		windows.CloseHandle(handle)
	}
	return errors.Is(err, windows.ERROR_ALREADY_EXISTS) || errors.Is(err, windows.ERROR_ACCESS_DENIED)
}
