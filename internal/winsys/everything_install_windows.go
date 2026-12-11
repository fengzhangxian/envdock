package winsys

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/windows/registry"
)

const (
	voidtoolsDownloadsURL = "https://www.voidtools.com/downloads/"
	voidtoolsBaseURL      = "https://www.voidtools.com/"
	fallbackEverythingVer = "1.4.1.1032"
	fallbackX64SHA256     = "c42efad041d4c0bb4d4ac97ae7cbe89f153ec1fe078772392e749c7f5d5282d3"
	fallbackX86SHA256     = "781a31b440045219752a1bb40fbd204b1d96964d4bf56af01b18e3d549b037aa"
	maxInstallerBytes     = 24 << 20 // 24 MB safety cap
)

var (
	everythingInstallMu    sync.Mutex
	reVoidtoolsSetupX64    = regexp.MustCompile(`Everything-1\.4\.[0-9.]+\.x64-Setup\.exe`)
	reVoidtoolsSetupX86    = regexp.MustCompile(`Everything-1\.4\.[0-9.]+\.x86-Setup\.exe`)
	reVoidtoolsSetupVer    = regexp.MustCompile(`^(Everything-1\.4\.[0-9.]+)\.(x64|x86)-Setup\.exe$`)
)

// FindInstalledEverything locates an installed Everything.exe / Everything64.exe
// binary on the local Windows machine without launching it.
func FindInstalledEverything() string {
	var candidates []string
	addDir := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		candidates = append(candidates,
			filepath.Join(dir, "Everything.exe"),
			filepath.Join(dir, "Everything64.exe"),
		)
	}

	if pf := os.Getenv("ProgramFiles"); pf != "" {
		addDir(filepath.Join(pf, "Everything"))
		addDir(filepath.Join(pf, "Everything 1.5a"))
	}
	if pf86 := os.Getenv("ProgramFiles(x86)"); pf86 != "" {
		addDir(filepath.Join(pf86, "Everything"))
		addDir(filepath.Join(pf86, "Everything 1.5a"))
	}
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		addDir(filepath.Join(local, "Programs", "Everything"))
		addDir(filepath.Join(local, "Everything"))
	}

	// Check Uninstall registry keys.
	uninstallPaths := []struct {
		root registry.Key
		path string
	}{
		{registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\Everything`},
		{registry.LOCAL_MACHINE, `SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall\Everything`},
		{registry.CURRENT_USER, `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\Everything`},
		{registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\Everything 1.5a`},
	}
	for _, entry := range uninstallPaths {
		k, err := registry.OpenKey(entry.root, entry.path, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		if loc, _, err := k.GetStringValue("InstallLocation"); err == nil && strings.TrimSpace(loc) != "" {
			addDir(strings.Trim(strings.TrimSpace(loc), `"`))
		}
		if icon, _, err := k.GetStringValue("DisplayIcon"); err == nil && strings.TrimSpace(icon) != "" {
			cleaned := strings.Trim(strings.Split(icon, ",")[0], `" `)
			if strings.HasSuffix(strings.ToLower(cleaned), ".exe") {
				candidates = append(candidates, cleaned)
			}
		}
		k.Close()
	}

	// Check App Paths registry keys.
	for _, root := range []registry.Key{registry.LOCAL_MACHINE, registry.CURRENT_USER} {
		for _, exe := range []string{"Everything.exe", "Everything64.exe"} {
			k, err := registry.OpenKey(root, `SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\`+exe, registry.QUERY_VALUE)
			if err != nil {
				continue
			}
			if val, _, err := k.GetStringValue(""); err == nil && strings.TrimSpace(val) != "" {
				candidates = append(candidates, strings.Trim(strings.TrimSpace(val), `"`))
			}
			k.Close()
		}
	}

	seen := make(map[string]bool)
	for _, p := range candidates {
		p = filepath.Clean(strings.TrimSpace(p))
		if p == "" || !filepath.IsAbs(p) {
			continue
		}
		key := strings.ToLower(p)
		if seen[key] {
			continue
		}
		seen[key] = true
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}

// StartEverything launches an installed Everything binary silently in the
// background (-startup, no main window) as the interactive user and waits
// briefly for its IPC window to become ready.
func StartEverything(ctx context.Context, customInstance string) (EverythingStatus, error) {
	st := DetectEverything(customInstance)
	if st.Available {
		return st, nil
	}
	exe := st.ExecutablePath
	if exe == "" {
		exe = FindInstalledEverything()
	}
	if exe == "" {
		return st, errors.New("未找到已安装的 Everything，请先点击一键安装")
	}
	if err := LaunchDesktopTarget(exe, "-startup", filepath.Dir(exe), false); err != nil {
		return st, fmt.Errorf("后台启动 Everything 失败：%w", err)
	}
	return waitForEverythingReady(ctx, customInstance, 6*time.Second)
}

func waitForEverythingReady(ctx context.Context, customInstance string, maxWait time.Duration) (EverythingStatus, error) {
	deadline := time.Now().Add(maxWait)
	for {
		st := DetectEverything(customInstance)
		if st.Available {
			return st, nil
		}
		if ctx.Err() != nil {
			return st, ctx.Err()
		}
		if time.Now().After(deadline) {
			return st, nil
		}
		select {
		case <-ctx.Done():
			return DetectEverything(customInstance), ctx.Err()
		case <-time.After(180 * time.Millisecond):
		}
	}
}

// InstallEverything downloads and silently installs voidtools Everything
// (including its background NTFS indexing service and startup entry), then
// starts Everything silently in the background with -startup (no GUI window).
func InstallEverything(ctx context.Context, customInstance string) (EverythingStatus, error) {
	everythingInstallMu.Lock()
	defer everythingInstallMu.Unlock()

	if st := DetectEverything(customInstance); st.Available {
		return st, nil
	} else if st.Installed {
		return StartEverything(ctx, customInstance)
	}

	installCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	// Primary path: direct HTTPS download from official voidtools.com with SHA-256 verification.
	directErr := installEverythingFromOfficialSite(installCtx)
	if directErr != nil {
		// Fallback path: winget silent install if available on this Windows machine.
		wingetErr := installEverythingViaWinget(installCtx)
		if wingetErr != nil {
			return DetectEverything(customInstance), fmt.Errorf("自动安装 Everything 失败（官网下载：%v；winget：%v）", directErr, wingetErr)
		}
	}

	// Ensure Everything background process is running silently without showing its window.
	st, err := waitForEverythingReady(installCtx, customInstance, 2*time.Second)
	if err == nil && st.Available {
		return st, nil
	}
	if exe := FindInstalledEverything(); exe != "" {
		_ = LaunchDesktopTarget(exe, "-startup", filepath.Dir(exe), false)
		st, err = waitForEverythingReady(installCtx, customInstance, 8*time.Second)
		if err != nil {
			return st, err
		}
		if st.Available {
			return st, nil
		}
	}
	finalStatus := DetectEverything(customInstance)
	if !finalStatus.Installed {
		return finalStatus, errors.New("安装程序已执行，但未检测到 Everything 可执行文件")
	}
	return finalStatus, nil
}

func resolveOfficialEverythingInstaller(ctx context.Context, client *http.Client) (fileName, downloadURL, expectedSHA256 string) {
	wantX64 := runtime.GOARCH != "386"
	fileName = "Everything-" + fallbackEverythingVer + ".x64-Setup.exe"
	expectedSHA256 = fallbackX64SHA256
	if !wantX64 {
		fileName = "Everything-" + fallbackEverythingVer + ".x86-Setup.exe"
		expectedSHA256 = fallbackX86SHA256
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, voidtoolsDownloadsURL, nil)
	if err == nil {
		req.Header.Set("User-Agent", "EnvDock/0.3")
		if resp, err := client.Do(req); err == nil {
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
			resp.Body.Close()
			if readErr == nil && resp.StatusCode == http.StatusOK {
				re := reVoidtoolsSetupX64
				if !wantX64 {
					re = reVoidtoolsSetupX86
				}
				if match := re.FindString(string(body)); match != "" {
					if sha, shaErr := fetchOfficialSHA256(ctx, client, match); shaErr == nil && sha != "" {
						fileName = match
						expectedSHA256 = sha
					}
				}
			}
		}
	}
	return fileName, voidtoolsBaseURL + fileName, expectedSHA256
}

func fetchOfficialSHA256(ctx context.Context, client *http.Client, setupFileName string) (string, error) {
	m := reVoidtoolsSetupVer.FindStringSubmatch(setupFileName)
	if len(m) < 2 {
		return "", errors.New("unexpected Everything setup filename")
	}
	shaURL := voidtoolsBaseURL + m[1] + ".sha256"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, shaURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "EnvDock/0.3")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("sha256 HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", err
	}
	return parseVoidtoolsSHA256(string(data), setupFileName)
}

func parseVoidtoolsSHA256(content, targetFile string) (string, error) {
	targetLower := strings.ToLower(strings.TrimSpace(targetFile))
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		hashHex := strings.ToLower(fields[0])
		name := strings.ToLower(strings.TrimPrefix(fields[1], "*"))
		if name == targetLower && len(hashHex) == 64 {
			if _, err := hex.DecodeString(hashHex); err == nil {
				return hashHex, nil
			}
		}
	}
	return "", fmt.Errorf("未在校验文件中找到 %s 的 SHA-256", targetFile)
}

func installEverythingFromOfficialSite(ctx context.Context) error {
	client := &http.Client{
		Timeout: 90 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("重定向次数过多")
			}
			return validateVoidtoolsURL(req.URL)
		},
	}

	fileName, downloadURL, expectedSHA := resolveOfficialEverythingInstaller(ctx, client)
	parsed, err := url.Parse(downloadURL)
	if err != nil || validateVoidtoolsURL(parsed) != nil {
		return errors.New("安装包下载地址不受信任")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "EnvDock/0.3")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("下载失败（HTTP %d）", resp.StatusCode)
	}

	tmpDir, err := os.MkdirTemp("", "envdock-everything-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	setupPath := filepath.Join(tmpDir, filepath.Base(fileName))
	f, err := os.OpenFile(setupPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	h := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, maxInstallerBytes+1))
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if written == 0 || written > maxInstallerBytes {
		return errors.New("下载的安装包体积异常")
	}

	gotSHA := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(gotSHA, expectedSHA) {
		return fmt.Errorf("安装包 SHA-256 校验失败（期望 %s，实际 %s）", expectedSHA[:12], gotSHA[:12])
	}

	// Official silent install flags for voidtools Everything 1.4 installer:
	// install background NTFS service, store config in AppData, run on system startup,
	// and keep the UI unelevated (medium integrity).
	cmd := exec.CommandContext(ctx, setupPath,
		"/S",
		"-install-options",
		"-app-data -install-service -install-run-on-system-startup -disable-run-as-admin",
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if out, err := cmd.CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("静默安装失败：%w（%s）", err, msg)
		}
		return fmt.Errorf("静默安装失败：%w", err)
	}
	return nil
}

func validateVoidtoolsURL(u *url.URL) error {
	if u == nil || u.Scheme != "https" {
		return errors.New("仅允许 HTTPS 下载")
	}
	host := strings.ToLower(u.Hostname())
	if host != "www.voidtools.com" && host != "voidtools.com" {
		return fmt.Errorf("拒绝非官方主机 %q", host)
	}
	return nil
}

func installEverythingViaWinget(ctx context.Context) error {
	wingetPath, err := exec.LookPath("winget.exe")
	if err != nil {
		return errors.New("系统未安装 winget")
	}
	cmd := exec.CommandContext(ctx, wingetPath,
		"install",
		"--id", "voidtools.Everything",
		"--exact",
		"--silent",
		"--accept-package-agreements",
		"--accept-source-agreements",
		"--override", `/S -install-options "-app-data -install-service -install-run-on-system-startup -disable-run-as-admin"`,
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if out, err := cmd.CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		if msg != "" {
			return fmt.Errorf("%w（%s）", err, msg)
		}
		return err
	}
	return nil
}
