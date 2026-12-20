package workbench

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestUpdateSemverAssetAndSHA256Helpers(t *testing.T) {
	if !isNewerVersion("v0.4.0", "0.4.0-dev") {
		t.Fatal("stable 0.4.0 should be newer than 0.4.0-dev")
	}
	if isNewerVersion("v0.4.0", "0.4.0") {
		t.Fatal("same version must not be reported as newer")
	}
	if !isNewerVersion("0.10.0", "0.9.9") {
		t.Fatal("0.10.0 should be newer than 0.9.9")
	}
	if isNewerVersion("0.3.6", "0.4.0") {
		t.Fatal("older version must not be reported as newer")
	}

	assets := []githubReleaseAsset{
		{Name: "EnvDock-v0.4.1-windows-amd64.zip", Size: 100},
		{Name: "EnvDock-v0.4.1-windows-amd64-setup.exe", Size: 200, BrowserDownloadURL: "https://github.com/fengzhangxian/envdock/releases/download/v0.4.1/EnvDock-v0.4.1-windows-amd64-setup.exe"},
		{Name: "EnvDock-v0.4.1-windows-arm64-setup.exe", Size: 180, BrowserDownloadURL: "https://github.com/fengzhangxian/envdock/releases/download/v0.4.1/EnvDock-v0.4.1-windows-arm64-setup.exe"},
	}
	if got := pickWindowsInstallerAsset(assets, "amd64"); got.Name != "EnvDock-v0.4.1-windows-amd64-setup.exe" {
		t.Fatalf("pick amd64 = %q", got.Name)
	}
	if got := pickWindowsInstallerAsset(assets, "arm64"); got.Name != "EnvDock-v0.4.1-windows-arm64-setup.exe" {
		t.Fatalf("pick arm64 = %q", got.Name)
	}

	sampleHash := strings.Repeat("a1b2c3d4", 8)
	body := "## EnvDock v0.4.1\n\n### SHA-256 校验值\n- `EnvDock-v0.4.1-windows-amd64-setup.exe`: `" + sampleHash + "`\n"
	if got := extractAssetSHA256(body, "EnvDock-v0.4.1-windows-amd64-setup.exe"); got != sampleHash {
		t.Fatalf("extractAssetSHA256(markdown) = %q, want %q", got, sampleHash)
	}
	sumBody := sampleHash + "  EnvDock-v0.4.1-windows-arm64-setup.exe\n"
	if got := extractAssetSHA256(sumBody, "EnvDock-v0.4.1-windows-arm64-setup.exe"); got != sampleHash {
		t.Fatalf("extractAssetSHA256(sha256sum) = %q, want %q", got, sampleHash)
	}
}

func TestUpdateCheckDownloadVerifyAndInstallFlow(t *testing.T) {
	origVer := AppVersion
	AppVersion = "0.4.0"
	t.Cleanup(func() { AppVersion = origVer })

	payloadBytes := []byte("MZ-fake-envdock-installer-binary-content-for-unit-test")
	sum := sha256.Sum256(payloadBytes)
	expectedSHA := hex.EncodeToString(sum[:])
	assetName := fmt.Sprintf("EnvDock-v0.5.0-windows-%s-setup.exe", runtime.GOARCH)
	if runtime.GOOS == "darwin" {
		assetName = fmt.Sprintf("EnvDock-v0.5.0-darwin-%s.zip", runtime.GOARCH)
	}

	var srv *httptest.Server
	var serveCorrupt bool
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			body := fmt.Sprintf("## EnvDock v0.5.0\n\n- 新增自动更新测试\n\n### SHA-256\n- `%s`: `%s`\n", assetName, expectedSHA)
			_ = json.NewEncoder(w).Encode(githubReleasePayload{
				TagName:     "v0.5.0",
				Name:        "EnvDock v0.5.0",
				Body:        body,
				HTMLURL:     "https://github.com/fengzhangxian/envdock/releases/tag/v0.5.0",
				PublishedAt: "2026-12-12T12:00:00Z",
				Assets: []githubReleaseAsset{
					{
						Name:               assetName,
						Size:               int64(len(payloadBytes)),
						BrowserDownloadURL: srv.URL + "/download/" + assetName,
					},
				},
			})
		case "/download/" + assetName:
			w.Header().Set("Content-Type", "application/octet-stream")
			if serveCorrupt {
				_, _ = w.Write([]byte("corrupted-bytes-that-fail-sha256-check"))
				return
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payloadBytes)))
			_, _ = w.Write(payloadBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	s, p := setup(t)
	s.updateAPIBase = srv.URL
	s.updateTempDir = t.TempDir()

	// Default autoCheckUpdates is true and survives legacy decoding.
	legacy, err := decodeSettings([]byte(`{"theme":"dark","font":"system","fontSize":14,"lineHeight":1.5,"auditRetentionDays":30,"auditMaxEntries":1000}`))
	if err != nil || !legacy.AutoCheckUpdates {
		t.Fatalf("expected legacy AutoCheckUpdates=true, got %+v err=%v", legacy, err)
	}

	// Toggle auto-check off then back on via update.setAutoCheck.
	stOff := must(t, s, false, "update.setAutoCheck", map[string]any{"enabled": false}).(UpdateState)
	if stOff.AutoCheckUpdates {
		t.Fatal("expected AutoCheckUpdates=false after update.setAutoCheck")
	}
	stOn := must(t, s, false, "update.setAutoCheck", map[string]any{"enabled": true}).(UpdateState)
	if !stOn.AutoCheckUpdates {
		t.Fatal("expected AutoCheckUpdates=true after update.setAutoCheck")
	}

	// 1. Check detects v0.5.0 > 0.4.0, keeps ExpectedSHA256, strips SHA-256 noise from ReleaseNotes, and notifies platform.
	checked := must(t, s, false, "update.check", map[string]any{}).(UpdateState)
	if checked.Status != "available" || !checked.HasUpdate || checked.LatestVersion != "0.5.0" {
		t.Fatalf("unexpected check state: %+v", checked)
	}
	if checked.ExpectedSHA256 != expectedSHA {
		t.Fatalf("expectedSHA256 = %q, want %q", checked.ExpectedSHA256, expectedSHA)
	}
	if strings.Contains(checked.ReleaseNotes, "SHA-256") || strings.Contains(checked.ReleaseNotes, expectedSHA) {
		t.Fatalf("ReleaseNotes should strip SHA-256 checksum section, got %q", checked.ReleaseNotes)
	}
	if !strings.Contains(checked.ReleaseNotes, "新增自动更新测试") {
		t.Fatalf("ReleaseNotes should preserve changelog content, got %q", checked.ReleaseNotes)
	}
	if p.updateNotifiedVersion != "0.5.0" {
		t.Fatalf("expected NotifyUpdateAvailable(0.5.0), got %q", p.updateNotifiedVersion)
	}

	// 2. Corrupt download must fail SHA-256 verification and clean up temp file.
	serveCorrupt = true
	must(t, s, false, "update.download", map[string]any{})
	var failed UpdateState
	for i := 0; i < 60; i++ {
		failed = must(t, s, false, "update.status", map[string]any{}).(UpdateState)
		if failed.Status != "downloading" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if failed.Status != "error" || !strings.Contains(failed.Error, "SHA-256") {
		t.Fatalf("expected SHA-256 error on corrupt download, got %+v", failed)
	}
	if _, err := os.Stat(filepath.Join(s.updateTempDir, assetName)); !os.IsNotExist(err) {
		t.Fatal("corrupt installer file must not be persisted")
	}

	// 3. Valid download completes with VerifiedSHA256=true.
	serveCorrupt = false
	must(t, s, false, "update.download", map[string]any{})
	var ready UpdateState
	for i := 0; i < 60; i++ {
		ready = must(t, s, false, "update.status", map[string]any{}).(UpdateState)
		if ready.Status != "downloading" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if ready.Status != "downloaded" || !ready.VerifiedSHA256 || ready.Progress != 100 {
		t.Fatalf("expected downloaded+verified state, got %+v", ready)
	}

	// 4. Install invokes detached launcher with silent + relaunch flags and requests app quit.
	var mu sync.Mutex
	var launchedExe string
	var launchedArgs []string
	s.updateLauncher = func(exePath string, args []string) error {
		mu.Lock()
		launchedExe = exePath
		launchedArgs = append([]string(nil), args...)
		mu.Unlock()
		return nil
	}
	installing := must(t, s, false, "update.install", map[string]any{}).(UpdateState)
	if installing.Status != "installing" {
		t.Fatalf("expected installing status, got %+v", installing)
	}
	mu.Lock()
	gotExe, gotArgs := launchedExe, strings.Join(launchedArgs, " ")
	mu.Unlock()
	if gotExe != ready.InstallerPath {
		t.Fatalf("launched exe = %q, want %q", gotExe, ready.InstallerPath)
	}
	if runtime.GOOS == "windows" {
		if !strings.Contains(gotArgs, "/VERYSILENT") || !strings.Contains(gotArgs, "/ENVDOCK_RELAUNCH") {
			t.Fatalf("unexpected installer args: %q", gotArgs)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if p.quitCalled > 0 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if p.quitCalled == 0 {
		t.Fatal("expected QuitApp() to be invoked after launching silent updater")
	}
	_ = context.Background()
}

func TestUpdateSanitizeReleaseNotesAndAutoInstall(t *testing.T) {
	sample := "## EnvDock v0.6.5\n\n### 更新内容\n- 全站支持毛玻璃与透明度调节\n- 去掉界面噪点颗粒与点阵背景\n\n" +
		"**Full Changelog**: https://github.com/fengzhangxian/envdock/compare/v0.6.4...v0.6.5\n\n" +
		"### 安装与更新\n- Windows 一键升级\n\n" +
		"### SHA-256 校验值\n<!-- sha256:windows:start -->\n" +
		"- EnvDock-v0.6.5-windows-amd64-setup.exe : " + strings.Repeat("a", 64) + "\n" +
		"<!-- sha256:windows:end -->\n<!-- sha256:macos:start -->\n" +
		"- EnvDock-v0.6.5-darwin-arm64.zip : " + strings.Repeat("b", 64) + "\n" +
		"<!-- sha256:macos:end -->\n"
	cleaned := sanitizeReleaseNotesForDisplay(sample)
	for _, banned := range []string{"SHA-256", "sha256:", strings.Repeat("a", 16), "Full Changelog", "安装与更新", "Windows 一键升级"} {
		if strings.Contains(cleaned, banned) {
			t.Fatalf("sanitizeReleaseNotesForDisplay left boilerplate %q in: %q", banned, cleaned)
		}
	}
	if !strings.Contains(cleaned, "全站支持毛玻璃与透明度调节") || !strings.Contains(cleaned, "去掉界面噪点颗粒与点阵背景") {
		t.Fatalf("sanitizeReleaseNotesForDisplay stripped real changelog: %q", cleaned)
	}

	origVer := AppVersion
	AppVersion = "0.6.2"
	t.Cleanup(func() { AppVersion = origVer })

	payloadBytes := []byte("MZ-auto-install-test-payload")
	sum := sha256.Sum256(payloadBytes)
	expectedSHA := hex.EncodeToString(sum[:])
	assetName := fmt.Sprintf("EnvDock-v0.6.4-windows-%s-setup.exe", runtime.GOARCH)
	if runtime.GOOS == "darwin" {
		assetName = fmt.Sprintf("EnvDock-v0.6.4-darwin-%s.zip", runtime.GOARCH)
	}

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			_ = json.NewEncoder(w).Encode(githubReleasePayload{
				TagName:     "v0.6.4",
				Name:        "EnvDock v0.6.4",
				Body:        fmt.Sprintf("## EnvDock v0.6.4\n\n- 自动安装测试\n\n### SHA-256 校验值\n- %s : %s\n", assetName, expectedSHA),
				HTMLURL:     "https://github.com/fengzhangxian/envdock/releases/tag/v0.6.4",
				PublishedAt: "2026-12-20T12:00:00Z",
				Assets: []githubReleaseAsset{{
					Name:               assetName,
					Size:               int64(len(payloadBytes)),
					BrowserDownloadURL: srv.URL + "/download/" + assetName,
				}},
			})
		case "/download/" + assetName:
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payloadBytes)))
			_, _ = w.Write(payloadBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	s, p := setup(t)
	s.updateAPIBase = srv.URL
	s.updateTempDir = t.TempDir()

	var mu sync.Mutex
	launched := 0
	s.updateLauncher = func(exePath string, args []string) error {
		mu.Lock()
		launched++
		mu.Unlock()
		return nil
	}

	must(t, s, false, "update.check", map[string]any{})
	must(t, s, false, "update.download", map[string]any{"autoInstall": true})

	deadline := time.Now().Add(3 * time.Second)
	var final UpdateState
	for time.Now().Before(deadline) {
		final = must(t, s, false, "update.status", map[string]any{}).(UpdateState)
		if final.Status == "installing" && p.quitCalled > 0 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	mu.Lock()
	gotLaunched := launched
	mu.Unlock()
	if final.Status != "installing" || gotLaunched != 1 || p.quitCalled == 0 {
		t.Fatalf("autoInstall did not launch installer and quit automatically: status=%+v launched=%d quit=%d", final, gotLaunched, p.quitCalled)
	}
}
