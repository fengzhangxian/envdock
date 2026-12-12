//go:build darwin

package workbench

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func pickPlatformUpdateAsset(assets []githubReleaseAsset, arch string) githubReleaseAsset {
	arch = strings.ToLower(strings.TrimSpace(arch))
	if arch == "" {
		arch = "arm64"
	}
	wantSuffixes := []string{
		fmt.Sprintf("darwin-%s.zip", arch),
		fmt.Sprintf("macos-%s.zip", arch),
		"darwin-universal.zip",
		fmt.Sprintf("darwin-%s.dmg", arch),
		fmt.Sprintf("macos-%s.dmg", arch),
	}
	for _, suf := range wantSuffixes {
		for _, a := range assets {
			if strings.HasSuffix(strings.ToLower(strings.TrimSpace(a.Name)), suf) {
				return a
			}
		}
	}
	return githubReleaseAsset{}
}

func isInstallableUpdateAsset(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	return strings.HasSuffix(low, ".zip") || strings.HasSuffix(low, ".dmg")
}

func updateInstallerArgs() []string {
	return nil
}

func currentMacAppBundlePath() string {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		exe = resolved
	}
	// Expect <Target>/EnvDock.app/Contents/MacOS/EnvDock
	dir := filepath.Dir(exe)
	if filepath.Base(dir) == "MacOS" && filepath.Base(filepath.Dir(dir)) == "Contents" {
		bundle := filepath.Dir(filepath.Dir(dir))
		if strings.HasSuffix(strings.ToLower(bundle), ".app") {
			return bundle
		}
	}
	return ""
}

func launchDetachedInstaller(assetPath string, _ []string) error {
	low := strings.ToLower(assetPath)
	if strings.HasSuffix(low, ".dmg") {
		return exec.Command("/usr/bin/open", assetPath).Start()
	}
	if !strings.HasSuffix(low, ".zip") {
		return errors.New("不支持的 macOS 更新包格式")
	}

	targetApp := currentMacAppBundlePath()
	if targetApp == "" {
		targetApp = "/Applications/EnvDock.app"
	}

	// Extract verified zip into a staging dir, wait briefly for EnvDock to quit,
	// swap the .app bundle atomically, and relaunch.
	stageDir, err := os.MkdirTemp("", "envdock-mac-stage-*")
	if err != nil {
		return err
	}
	if out, err := exec.Command("/usr/bin/ditto", "-xk", assetPath, stageDir).CombinedOutput(); err != nil {
		_ = os.RemoveAll(stageDir)
		return fmt.Errorf("解压更新包失败：%s", strings.TrimSpace(string(out)))
	}
	newApp := filepath.Join(stageDir, "EnvDock.app")
	if info, err := os.Stat(newApp); err != nil || !info.IsDir() {
		_ = os.RemoveAll(stageDir)
		return errors.New("更新包中未找到 EnvDock.app")
	}

	script := `sleep 1
SRC="$1"
DST="$2"
STAGE="$3"
rm -rf "${DST}.old"
if [ -d "$DST" ]; then mv "$DST" "${DST}.old"; fi
if mv "$SRC" "$DST"; then
  rm -rf "${DST}.old"
  /usr/bin/open -n "$DST"
else
  if [ -d "${DST}.old" ]; then mv "${DST}.old" "$DST"; fi
fi
rm -rf "$STAGE"
`
	cmd := exec.Command("/bin/sh", "-c", script, "envdock-updater", newApp, targetApp, stageDir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd.Start()
}

func systemProxyURL(scheme, host string) *url.URL {
	out, err := exec.Command("/usr/sbin/scutil", "--proxy").Output()
	if err != nil {
		return nil
	}
	kv := make(map[string]string, 16)
	for _, line := range strings.Split(string(out), "\n") {
		parts := strings.SplitN(line, ":", 2)
		if len(parts) == 2 {
			kv[strings.TrimSpace(parts[0])] = strings.TrimSpace(parts[1])
		}
	}
	prefix := "HTTP"
	if strings.EqualFold(scheme, "https") && kv["HTTPSEnable"] == "1" {
		prefix = "HTTPS"
	} else if kv["HTTPEnable"] != "1" {
		if kv["HTTPSEnable"] == "1" {
			prefix = "HTTPS"
		} else {
			return nil
		}
	}
	proxyHost := kv[prefix+"Proxy"]
	proxyPort := kv[prefix+"Port"]
	if proxyHost == "" || proxyPort == "" {
		return nil
	}
	_ = host
	u, err := url.Parse(fmt.Sprintf("http://%s:%s", proxyHost, proxyPort))
	if err != nil {
		return nil
	}
	return u
}
