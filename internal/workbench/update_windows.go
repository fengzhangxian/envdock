//go:build windows

package workbench

import (
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func pickPlatformUpdateAsset(assets []githubReleaseAsset, arch string) githubReleaseAsset {
	return pickWindowsInstallerAsset(assets, arch)
}

func isInstallableUpdateAsset(name string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(name)), ".exe")
}

func updateInstallerArgs() []string {
	return []string{"/VERYSILENT", "/SUPPRESSMSGBOXES", "/NORESTART", "/SP-", "/ENVDOCK_RELAUNCH"}
}

func launchDetachedInstaller(exePath string, args []string) error {
	cmd := exec.Command(exePath, args...)
	cmd.Dir = filepath.Dir(exePath)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS,
	}
	return cmd.Start()
}

func systemProxyURL(scheme, host string) *url.URL {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.QUERY_VALUE)
	if err != nil {
		return nil
	}
	defer k.Close()

	enabled, _, err := k.GetIntegerValue("ProxyEnable")
	if err != nil || enabled == 0 {
		return nil
	}
	server, _, err := k.GetStringValue("ProxyServer")
	if err != nil || strings.TrimSpace(server) == "" {
		return nil
	}
	if override, _, err := k.GetStringValue("ProxyOverride"); err == nil && proxyBypassed(host, override) {
		return nil
	}

	raw := strings.TrimSpace(server)
	if strings.Contains(raw, "=") {
		byProto := make(map[string]string, 4)
		for _, part := range strings.Split(raw, ";") {
			kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
			if len(kv) == 2 {
				byProto[strings.ToLower(strings.TrimSpace(kv[0]))] = strings.TrimSpace(kv[1])
			}
		}
		raw = byProto[strings.ToLower(scheme)]
		if raw == "" {
			raw = byProto["http"]
		}
		if raw == "" {
			raw = byProto["https"]
		}
	}
	if raw == "" {
		return nil
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil
	}
	return u
}
