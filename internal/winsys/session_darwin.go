//go:build darwin

package winsys

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
)

const darwinLaunchAgentLabel = "com.envdock.app"

var (
	darwinAutostartMu   sync.Mutex
	darwinAutostartArgs []string
)

// SetAutostartArguments configures optional startup flags (e.g. --data-dir) for the LaunchAgent plist.
func SetAutostartArguments(args []string) {
	darwinAutostartMu.Lock()
	darwinAutostartArgs = append([]string(nil), args...)
	darwinAutostartMu.Unlock()
}

func launchAgentPlistPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", errors.New("无法定位用户主目录")
	}
	return filepath.Join(home, "Library", "LaunchAgents", darwinLaunchAgentLabel+".plist"), nil
}

// Autostart reports whether the macOS LaunchAgent plist is currently installed.
func Autostart() (bool, error) {
	path, err := launchAgentPlistPath()
	if err != nil {
		return false, err
	}
	_, statErr := os.Stat(path)
	if os.IsNotExist(statErr) {
		return false, nil
	}
	return statErr == nil, statErr
}

// SetAutostart installs or removes ~/Library/LaunchAgents/com.envdock.app.plist.
func SetAutostart(enabled bool) error {
	path, err := launchAgentPlistPath()
	if err != nil {
		return err
	}
	if !enabled {
		_ = exec.Command("/bin/launchctl", "unload", path).Run()
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("删除 macOS 登录启动项失败：%w", err)
		}
		return nil
	}

	exe, err := os.Executable()
	if err != nil || exe == "" {
		return errors.New("无法定位当前 EnvDock 可执行文件路径")
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		exe = resolved
	}

	darwinAutostartMu.Lock()
	extra := append([]string(nil), darwinAutostartArgs...)
	darwinAutostartMu.Unlock()

	programArgs := append([]string{exe}, extra...)
	var buf bytes.Buffer
	buf.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	buf.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	buf.WriteString(`<plist version="1.0"><dict>` + "\n")
	buf.WriteString("  <key>Label</key><string>" + darwinLaunchAgentLabel + "</string>\n")
	buf.WriteString("  <key>RunAtLoad</key><true/>\n")
	buf.WriteString("  <key>ProgramArguments</key><array>\n")
	for _, arg := range programArgs {
		buf.WriteString("    <string>")
		_ = xml.EscapeText(&buf, []byte(arg))
		buf.WriteString("</string>\n")
	}
	buf.WriteString("  </array>\n</dict></plist>\n")

	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	if err := os.WriteFile(path, buf.Bytes(), 0644); err != nil {
		return fmt.Errorf("写入 macOS 登录启动项失败：%w", err)
	}
	return nil
}

// MigrateAutostart is a no-op on macOS.
func MigrateAutostart() error { return nil }
