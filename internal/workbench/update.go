package workbench

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"envdock/internal/winsys"
)

// Build-time metadata injected via -ldflags "-X envdock/internal/workbench.AppVersion=...".
var (
	AppVersion = "0.4.0-dev"
	GitCommit  = ""
	BuildTime  = ""
)

const (
	GitHubOwner        = "fengzhangxian"
	GitHubRepo         = "envdock"
	GitHubRepoURL      = "https://github.com/fengzhangxian/envdock"
	GitHubReleasesURL  = "https://github.com/fengzhangxian/envdock/releases"
	GitHubIssuesURL    = "https://github.com/fengzhangxian/envdock/issues"
	GitHubLatestAPIURL = "https://api.github.com/repos/fengzhangxian/envdock/releases/latest"
	LicenseName        = "MIT"

	maxUpdateAPIBytes     = 2 << 20   // 2 MB max JSON response
	maxUpdateAssetBytes   = 128 << 20 // 128 MB max installer binary
	updateStartupDelay    = 12 * time.Second
	updateCheckInterval   = 6 * time.Hour
	updateDownloadTimeout = 10 * time.Minute
)

// UpdateState captures current version metadata and GitHub update lifecycle state.
type UpdateState struct {
	CurrentVersion   string `json:"currentVersion"`
	GitCommit        string `json:"gitCommit,omitempty"`
	BuildTime        string `json:"buildTime,omitempty"`
	Platform         string `json:"platform"`
	Arch             string `json:"arch"`
	RepoURL          string `json:"repoURL"`
	ReleasesURL      string `json:"releasesURL"`
	IssuesURL        string `json:"issuesURL"`
	License          string `json:"license"`
	AutoCheckUpdates bool   `json:"autoCheckUpdates"`

	Status          string `json:"status"` // idle | checking | up-to-date | available | downloading | downloaded | installing | error
	HasUpdate       bool   `json:"hasUpdate"`
	CheckedAt       string `json:"checkedAt,omitempty"`
	LatestVersion   string `json:"latestVersion,omitempty"`
	ReleaseName     string `json:"releaseName,omitempty"`
	ReleaseNotes    string `json:"releaseNotes,omitempty"`
	PublishedAt     string `json:"publishedAt,omitempty"`
	ReleaseURL      string `json:"releaseURL,omitempty"`
	AssetName       string `json:"assetName,omitempty"`
	AssetSize       int64  `json:"assetSize,omitempty"`
	AssetURL        string `json:"assetURL,omitempty"`
	ExpectedSHA256  string `json:"expectedSHA256,omitempty"`
	DownloadedBytes int64  `json:"downloadedBytes,omitempty"`
	TotalBytes      int64  `json:"totalBytes,omitempty"`
	Progress        int    `json:"progress"`
	InstallerPath   string `json:"installerPath,omitempty"`
	VerifiedSHA256  bool   `json:"verifiedSHA256"`
	Error           string `json:"error,omitempty"`
}

type githubReleaseAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
	ContentType        string `json:"content_type"`
}

type githubReleasePayload struct {
	TagName     string               `json:"tag_name"`
	Name        string               `json:"name"`
	Body        string               `json:"body"`
	HTMLURL     string               `json:"html_url"`
	Draft       bool                 `json:"draft"`
	Prerelease  bool                 `json:"prerelease"`
	PublishedAt string               `json:"published_at"`
	Assets      []githubReleaseAsset `json:"assets"`
}

var reHex64 = regexp.MustCompile(`(?i)\b([0-9a-f]{64})\b`)

func currentAppVersion() string {
	v := strings.TrimSpace(AppVersion)
	if v == "" {
		return "0.4.0-dev"
	}
	return strings.TrimPrefix(strings.TrimPrefix(v, "v"), "V")
}

func (s *Service) updateStatusSnapshot(ctx context.Context) UpdateState {
	cfg := s.storedSettingsFallback(ctx)
	s.updateMu.Lock()
	st := s.updateState
	s.updateMu.Unlock()
	if st.Status == "" {
		st.Status = "idle"
	}
	st.CurrentVersion = currentAppVersion()
	st.GitCommit = strings.TrimSpace(GitCommit)
	st.BuildTime = strings.TrimSpace(BuildTime)
	st.Platform = runtime.GOOS
	st.Arch = runtime.GOARCH
	st.RepoURL = GitHubRepoURL
	st.ReleasesURL = GitHubReleasesURL
	st.IssuesURL = GitHubIssuesURL
	st.License = LicenseName
	st.AutoCheckUpdates = cfg.AutoCheckUpdates
	return st
}

func (s *Service) updateAction(ctx context.Context, action string, raw json.RawMessage) (any, error) {
	switch action {
	case "update.status":
		return s.updateStatusSnapshot(ctx), nil
	case "update.check":
		return s.CheckUpdate(ctx, true)
	case "update.download":
		var p struct {
			AutoInstall bool `json:"autoInstall"`
		}
		if len(raw) > 2 {
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, errors.New("请求字段无效")
			}
		}
		return s.StartUpdateDownloadWithOptions(ctx, p.AutoInstall)
	case "update.cancelDownload":
		return s.CancelUpdateDownload(ctx), nil
	case "update.install":
		return s.InstallDownloadedUpdate(ctx)
	case "update.setAutoCheck":
		p, err := decode[struct {
			Enabled bool `json:"enabled"`
		}](raw)
		if err != nil {
			return nil, err
		}
		patchRaw, _ := json.Marshal(map[string]any{
			"patch": map[string]any{"autoCheckUpdates": p.Enabled},
		})
		if _, err := s.saveSettings(ctx, patchRaw); err != nil {
			return nil, err
		}
		return s.updateStatusSnapshot(ctx), nil
	case "update.openURL":
		p, err := decode[struct {
			Target string `json:"target"`
		}](raw)
		if err != nil {
			return nil, err
		}
		return done, s.openUpdateURL(ctx, p.Target)
	default:
		return nil, errors.New("未知更新操作")
	}
}

func (s *Service) wakeUpdateCheck() {
	select {
	case s.updateWake <- struct{}{}:
	default:
	}
}

// RunUpdateCheck performs a delayed silent check after startup and periodic checks
// while AutoCheckUpdates is enabled.
func (s *Service) RunUpdateCheck(ctx context.Context) {
	timer := time.NewTimer(updateStartupDelay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
	}

	runIfEnabled := func() {
		cfg := s.storedSettingsFallback(ctx)
		if !cfg.AutoCheckUpdates {
			return
		}
		checkCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		_, _ = s.CheckUpdate(checkCtx, false)
		cancel()
	}

	runIfEnabled()

	ticker := time.NewTicker(updateCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			runIfEnabled()
		case <-s.updateWake:
			s.updateMu.Lock()
			neverChecked := s.updateState.CheckedAt == ""
			s.updateMu.Unlock()
			if neverChecked {
				runIfEnabled()
			}
		}
	}
}

func (s *Service) updateAPIEndpoint() (string, string) {
	if base := strings.TrimSpace(s.updateAPIBase); base != "" {
		u, err := url.Parse(base)
		if err == nil && u.Host != "" {
			return strings.TrimRight(base, "/") + "/releases/latest", u.Hostname()
		}
	}
	return GitHubLatestAPIURL, ""
}

func (s *Service) updateDownloadDir() string {
	if d := strings.TrimSpace(s.updateTempDir); d != "" {
		return d
	}
	return filepath.Join(os.TempDir(), "EnvDock-Updates")
}

// CheckUpdate queries GitHub Releases for the latest stable version.
func (s *Service) CheckUpdate(ctx context.Context, manual bool) (UpdateState, error) {
	s.updateMu.Lock()
	if s.updateState.Status == "downloading" || s.updateState.Status == "installing" {
		s.updateMu.Unlock()
		return s.updateStatusSnapshot(ctx), nil
	}
	if s.updateState.Status == "checking" {
		s.updateMu.Unlock()
		return s.updateStatusSnapshot(ctx), nil
	}
	prev := s.updateState
	s.updateState.Status = "checking"
	s.updateState.Error = ""
	s.updateMu.Unlock()

	endpoint, customHost := s.updateAPIEndpoint()
	client := newUpdateHTTPClient(15*time.Second, customHost)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return s.failUpdateCheck(ctx, prev, fmt.Errorf("构造更新请求失败：%w", err)), err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "EnvDock/"+currentAppVersion())
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := client.Do(req)
	if err != nil {
		friendly := fmt.Errorf("连接 GitHub 检查更新失败：%w", err)
		return s.failUpdateCheck(ctx, prev, friendly), friendly
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		// Repository has no published release yet; treat gracefully as up-to-date.
		s.updateMu.Lock()
		s.updateState = UpdateState{
			Status:    "up-to-date",
			HasUpdate: false,
			CheckedAt: time.Now().Format(time.RFC3339),
		}
		s.updateMu.Unlock()
		return s.updateStatusSnapshot(ctx), nil
	}
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		friendly := errors.New("GitHub API 请求频率受限，请稍后重试或直接前往 GitHub Releases 查看")
		return s.failUpdateCheck(ctx, prev, friendly), friendly
	}
	if resp.StatusCode != http.StatusOK {
		friendly := fmt.Errorf("GitHub 返回异常状态（HTTP %d）", resp.StatusCode)
		return s.failUpdateCheck(ctx, prev, friendly), friendly
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxUpdateAPIBytes))
	if err != nil {
		friendly := fmt.Errorf("读取更新响应失败：%w", err)
		return s.failUpdateCheck(ctx, prev, friendly), friendly
	}
	var release githubReleasePayload
	if err := json.Unmarshal(bodyBytes, &release); err != nil {
		friendly := fmt.Errorf("解析 GitHub Release 信息失败：%w", err)
		return s.failUpdateCheck(ctx, prev, friendly), friendly
	}

	latestVer := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(release.TagName), "v"), "V")
	if latestVer == "" {
		friendly := errors.New("GitHub Release 缺少版本号标签")
		return s.failUpdateCheck(ctx, prev, friendly), friendly
	}

	curVer := currentAppVersion()
	hasUpdate := isNewerVersion(latestVer, curVer)
	asset := pickPlatformUpdateAsset(release.Assets, runtime.GOARCH)
	expectedSHA := ""
	if asset.Name != "" {
		expectedSHA = extractAssetSHA256(release.Body, asset.Name)
	}
	releaseURL := strings.TrimSpace(release.HTMLURL)
	if releaseURL == "" {
		releaseURL = GitHubReleasesURL
	}

	next := UpdateState{
		Status:         "up-to-date",
		HasUpdate:      hasUpdate,
		CheckedAt:      time.Now().Format(time.RFC3339),
		LatestVersion:  latestVer,
		ReleaseName:    strings.TrimSpace(release.Name),
		ReleaseNotes:   sanitizeReleaseNotesForDisplay(release.Body),
		PublishedAt:    strings.TrimSpace(release.PublishedAt),
		ReleaseURL:     releaseURL,
		AssetName:      asset.Name,
		AssetSize:      asset.Size,
		AssetURL:       asset.BrowserDownloadURL,
		ExpectedSHA256: expectedSHA,
	}
	if hasUpdate {
		next.Status = "available"
		// Reuse already downloaded verified installer for the same target version if present.
		if asset.Name != "" {
			candidate := filepath.Join(s.updateDownloadDir(), filepath.Base(asset.Name))
			if ok, verified := verifyExistingInstaller(candidate, asset.Size, expectedSHA); ok {
				next.Status = "downloaded"
				next.InstallerPath = candidate
				next.VerifiedSHA256 = verified
				next.DownloadedBytes = asset.Size
				next.TotalBytes = asset.Size
				next.Progress = 100
			}
		}
	}

	s.updateMu.Lock()
	s.updateState = next
	s.updateMu.Unlock()

	if hasUpdate && s.platform != nil {
		s.platform.NotifyUpdateAvailable(latestVer)
	}
	_ = manual
	return s.updateStatusSnapshot(ctx), nil
}

func (s *Service) failUpdateCheck(ctx context.Context, prev UpdateState, err error) UpdateState {
	s.updateMu.Lock()
	next := prev
	next.Status = "error"
	next.CheckedAt = time.Now().Format(time.RFC3339)
	next.Error = err.Error()
	s.updateState = next
	s.updateMu.Unlock()
	return s.updateStatusSnapshot(ctx)
}

// StartUpdateDownload downloads the matched Windows installer from GitHub in the background
// while streaming SHA-256 verification and live progress.
func (s *Service) StartUpdateDownload(ctx context.Context) (UpdateState, error) {
	return s.StartUpdateDownloadWithOptions(ctx, false)
}

func (s *Service) StartUpdateDownloadWithOptions(ctx context.Context, autoInstall bool) (UpdateState, error) {
	s.updateMu.Lock()
	st := s.updateState
	if st.Status == "downloading" || st.Status == "installing" {
		s.updateMu.Unlock()
		return s.updateStatusSnapshot(ctx), nil
	}
	if !st.HasUpdate {
		s.updateMu.Unlock()
		return s.updateStatusSnapshot(ctx), errors.New("当前已是最新版本，无需下载")
	}
	if strings.TrimSpace(st.AssetURL) == "" || !isInstallableUpdateAsset(st.AssetName) {
		s.updateMu.Unlock()
		return s.updateStatusSnapshot(ctx), errors.New("当前系统架构暂无自动安装包，请前往 GitHub Release 页面手动下载")
	}
	if st.Status == "downloaded" && st.InstallerPath != "" {
		if ok, _ := verifyExistingInstaller(st.InstallerPath, st.AssetSize, st.ExpectedSHA256); ok {
			s.updateMu.Unlock()
			if autoInstall {
				return s.InstallDownloadedUpdate(ctx)
			}
			return s.updateStatusSnapshot(ctx), nil
		}
	}

	_, customHost := s.updateAPIEndpoint()
	parsed, err := url.Parse(st.AssetURL)
	if err != nil || validateGitHubUpdateURL(parsed, customHost) != nil {
		s.updateMu.Unlock()
		return s.updateStatusSnapshot(ctx), errors.New("安装包下载地址不受信任")
	}

	dlCtx, cancel := context.WithTimeout(context.Background(), updateDownloadTimeout)
	s.updateCancel = cancel
	s.updateState.Status = "downloading"
	s.updateState.Error = ""
	s.updateState.DownloadedBytes = 0
	s.updateState.TotalBytes = st.AssetSize
	s.updateState.Progress = 0
	s.updateState.InstallerPath = ""
	s.updateState.VerifiedSHA256 = false
	target := s.updateState
	s.updateMu.Unlock()

	go s.runUpdateDownload(dlCtx, cancel, target, customHost, autoInstall)
	return s.updateStatusSnapshot(ctx), nil
}

func (s *Service) runUpdateDownload(ctx context.Context, cancel context.CancelFunc, target UpdateState, customHost string, autoInstall bool) {
	defer cancel()

	dir := s.updateDownloadDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		s.failUpdateDownload(fmt.Errorf("创建更新缓存目录失败：%w", err))
		return
	}
	cleanOldInstallers(dir, filepath.Base(target.AssetName))

	finalPath := filepath.Join(dir, filepath.Base(target.AssetName))
	partPath := finalPath + ".part"
	_ = os.Remove(partPath)

	client := newUpdateHTTPClient(0, customHost)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.AssetURL, nil)
	if err != nil {
		s.failUpdateDownload(fmt.Errorf("构造下载请求失败：%w", err))
		return
	}
	req.Header.Set("User-Agent", "EnvDock/"+currentAppVersion())

	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			s.resetDownloadCanceled()
			return
		}
		s.failUpdateDownload(fmt.Errorf("下载更新包失败：%w", err))
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		s.failUpdateDownload(fmt.Errorf("下载更新包失败（HTTP %d）", resp.StatusCode))
		return
	}

	total := resp.ContentLength
	if total <= 0 {
		total = target.AssetSize
	}
	if total > maxUpdateAssetBytes {
		s.failUpdateDownload(errors.New("更新包体积超出安全上限"))
		return
	}

	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		s.failUpdateDownload(fmt.Errorf("创建本地更新文件失败：%w", err))
		return
	}

	hasher := sha256.New()
	var downloaded int64
	lastReport := time.Now()
	buf := make([]byte, 32<<10)
	var copyErr error

	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			downloaded += int64(n)
			if downloaded > maxUpdateAssetBytes {
				copyErr = errors.New("更新包体积超出安全上限")
				break
			}
			if _, wErr := f.Write(buf[:n]); wErr != nil {
				copyErr = fmt.Errorf("写入更新文件失败：%w", wErr)
				break
			}
			_, _ = hasher.Write(buf[:n])
			now := time.Now()
			if now.Sub(lastReport) >= 120*time.Millisecond || (total > 0 && downloaded >= total) {
				lastReport = now
				pct := 0
				if total > 0 {
					pct = int((downloaded * 100) / total)
					if pct > 100 {
						pct = 100
					}
				}
				s.updateMu.Lock()
				if s.updateState.Status == "downloading" {
					s.updateState.DownloadedBytes = downloaded
					if total > 0 {
						s.updateState.TotalBytes = total
					}
					s.updateState.Progress = pct
				}
				s.updateMu.Unlock()
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			copyErr = readErr
			break
		}
	}

	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(partPath)
		if errors.Is(copyErr, context.Canceled) || ctx.Err() == context.Canceled {
			s.resetDownloadCanceled()
			return
		}
		s.failUpdateDownload(fmt.Errorf("下载更新包中断：%w", copyErr))
		return
	}
	if closeErr != nil {
		_ = os.Remove(partPath)
		s.failUpdateDownload(fmt.Errorf("关闭更新文件失败：%w", closeErr))
		return
	}
	if downloaded == 0 {
		_ = os.Remove(partPath)
		s.failUpdateDownload(errors.New("下载的更新包为空"))
		return
	}

	gotSHA := hex.EncodeToString(hasher.Sum(nil))
	verified := false
	if target.ExpectedSHA256 != "" {
		if !strings.EqualFold(gotSHA, target.ExpectedSHA256) {
			_ = os.Remove(partPath)
			s.failUpdateDownload(fmt.Errorf("更新包 SHA-256 校验失败（期望 %s…，实际 %s…）", target.ExpectedSHA256[:12], gotSHA[:12]))
			return
		}
		verified = true
	}

	_ = os.Remove(finalPath)
	if err := os.Rename(partPath, finalPath); err != nil {
		_ = os.Remove(partPath)
		s.failUpdateDownload(fmt.Errorf("保存更新包失败：%w", err))
		return
	}

	s.updateMu.Lock()
	s.updateCancel = nil
	s.updateState.Status = "downloaded"
	s.updateState.DownloadedBytes = downloaded
	s.updateState.TotalBytes = downloaded
	s.updateState.Progress = 100
	s.updateState.InstallerPath = finalPath
	s.updateState.VerifiedSHA256 = verified
	s.updateState.Error = ""
	s.updateMu.Unlock()

	if autoInstall && ctx.Err() == nil {
		if _, err := s.InstallDownloadedUpdate(context.Background()); err != nil {
			s.updateMu.Lock()
			s.updateState.Error = err.Error()
			s.updateMu.Unlock()
		}
	}
}

var (
	reSHA256CommentBlock   = regexp.MustCompile(`(?is)<!--\s*sha256:[^->]*:start\s*-->.*?<!--\s*sha256:[^->]*:end\s*-->`)
	reHTMLComment          = regexp.MustCompile(`(?s)<!--.*?-->`)
	reMarkdownHeading      = regexp.MustCompile(`^\s*(#{1,6})\s+(.+?)\s*$`)
	reIgnoredNotesHeading  = regexp.MustCompile(`(?i)\bsha[- ]?256\b|校验值|校验和|\bchecksums?\b|^安装与更新$|^安装说明$|^installation\b`)
	reStandaloneSHA256     = regexp.MustCompile(`(?i)^\s*(?:[-*]\s+)?(?:\x60?[0-9a-f]{64}\x60?\s+\S+|\S[^\n]*[:：]\s*\x60?[0-9a-f]{64}\x60?)\s*$`)
	reFullChangelogLine    = regexp.MustCompile(`(?i)^\s*(?:\*\*)?full\s+changelog(?:\*\*)?\s*[:：]\s*https?://\S+\s*$`)
	reLeadingVersionHeader = regexp.MustCompile(`(?i)^\x{feff}?\s*(?:#{1,3}\s+|\*\*)?(?:EnvDock\s+)?v?\d+\.\d+[^\n]*\n+`)
	reMultiBlankLines      = regexp.MustCompile(`\n{3,}`)
)

// sanitizeReleaseNotesForDisplay removes SHA-256 checksum sections, raw 64-hex
// digest lines, web download boilerplate ("安装与更新"), bare Full Changelog
// compare links, and HTML comment markers from GitHub Release bodies for display
// in the About page. Security verification still reads the raw release body
// before this cleanup runs.
func sanitizeReleaseNotesForDisplay(raw string) string {
	text := strings.ReplaceAll(raw, "\r\n", "\n")
	text = reSHA256CommentBlock.ReplaceAllString(text, "")
	text = reHTMLComment.ReplaceAllString(text, "")
	text = reLeadingVersionHeader.ReplaceAllString(text, "")

	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	skipLevel := 0
	for _, line := range lines {
		if m := reMarkdownHeading.FindStringSubmatch(line); m != nil {
			level := len(m[1])
			title := strings.TrimSpace(m[2])
			if skipLevel > 0 && level <= skipLevel {
				skipLevel = 0
			}
			if skipLevel == 0 && reIgnoredNotesHeading.MatchString(title) {
				skipLevel = level
				continue
			}
		}
		if skipLevel > 0 {
			continue
		}
		if reStandaloneSHA256.MatchString(line) || reFullChangelogLine.MatchString(line) {
			continue
		}
		out = append(out, line)
	}

	cleaned := strings.TrimSpace(strings.Join(out, "\n"))
	cleaned = reMultiBlankLines.ReplaceAllString(cleaned, "\n\n")
	return cleaned
}

func (s *Service) failUpdateDownload(err error) {
	s.updateMu.Lock()
	s.updateCancel = nil
	s.updateState.Status = "error"
	s.updateState.Error = err.Error()
	s.updateState.Progress = 0
	s.updateMu.Unlock()
}

func (s *Service) resetDownloadCanceled() {
	s.updateMu.Lock()
	s.updateCancel = nil
	if s.updateState.HasUpdate {
		s.updateState.Status = "available"
	} else {
		s.updateState.Status = "idle"
	}
	s.updateState.DownloadedBytes = 0
	s.updateState.Progress = 0
	s.updateState.Error = ""
	s.updateMu.Unlock()
}

// CancelUpdateDownload aborts an active download and returns to "available".
func (s *Service) CancelUpdateDownload(ctx context.Context) UpdateState {
	s.updateMu.Lock()
	cancel := s.updateCancel
	s.updateCancel = nil
	if s.updateState.Status == "downloading" {
		if s.updateState.HasUpdate {
			s.updateState.Status = "available"
		} else {
			s.updateState.Status = "idle"
		}
		s.updateState.DownloadedBytes = 0
		s.updateState.Progress = 0
		s.updateState.Error = ""
	}
	s.updateMu.Unlock()
	if cancel != nil {
		cancel()
	}
	return s.updateStatusSnapshot(ctx)
}

// InstallDownloadedUpdate verifies the downloaded setup.exe, launches it detached
// in silent mode with auto-relaunch, and gracefully quits the current workbench.
func (s *Service) InstallDownloadedUpdate(ctx context.Context) (UpdateState, error) {
	s.updateMu.Lock()
	st := s.updateState
	if st.Status != "downloaded" || strings.TrimSpace(st.InstallerPath) == "" {
		s.updateMu.Unlock()
		return s.updateStatusSnapshot(ctx), errors.New("请先完成更新包下载")
	}
	installerPath := filepath.Clean(st.InstallerPath)
	expectedSHA := st.ExpectedSHA256
	assetSize := st.AssetSize
	s.updateMu.Unlock()

	updateDir := filepath.Clean(s.updateDownloadDir())
	rel, err := filepath.Rel(updateDir, installerPath)
	if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) || !isInstallableUpdateAsset(installerPath) {
		return s.updateStatusSnapshot(ctx), errors.New("更新包路径无效，请重新下载")
	}
	if ok, _ := verifyExistingInstaller(installerPath, assetSize, expectedSHA); !ok {
		return s.updateStatusSnapshot(ctx), errors.New("更新包校验失败或已失效，请重新下载")
	}

	args := updateInstallerArgs()
	launcher := s.updateLauncher
	if launcher == nil {
		launcher = launchDetachedInstaller
	}
	if err := launcher(installerPath, args); err != nil {
		return s.updateStatusSnapshot(ctx), fmt.Errorf("启动更新安装程序失败：%w", err)
	}

	s.updateMu.Lock()
	s.updateState.Status = "installing"
	s.updateState.Error = ""
	s.updateMu.Unlock()

	if s.platform != nil {
		go func() {
			time.Sleep(450 * time.Millisecond)
			s.platform.QuitApp()
		}()
	}
	return s.updateStatusSnapshot(ctx), nil
}

func (s *Service) openUpdateURL(ctx context.Context, target string) error {
	var raw string
	switch strings.TrimSpace(target) {
	case "", "repo":
		raw = GitHubRepoURL
	case "releases":
		raw = GitHubReleasesURL
	case "issues":
		raw = GitHubIssuesURL
	case "latest":
		st := s.updateStatusSnapshot(ctx)
		if u, err := url.Parse(st.ReleaseURL); err == nil && u.Scheme == "https" && strings.EqualFold(u.Hostname(), "github.com") && strings.HasPrefix(strings.ToLower(u.Path), "/"+strings.ToLower(GitHubOwner)+"/"+strings.ToLower(GitHubRepo)) {
			raw = st.ReleaseURL
		} else {
			raw = GitHubReleasesURL
		}
	default:
		return errors.New("未知跳转目标")
	}
	return winsys.OpenURL(raw)
}

func verifyExistingInstaller(path string, expectedSize int64, expectedSHA string) (ok bool, verified bool) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() == 0 || info.Size() > maxUpdateAssetBytes {
		return false, false
	}
	if expectedSize > 0 && info.Size() != expectedSize {
		return false, false
	}
	if expectedSHA == "" {
		return true, false
	}
	f, err := os.Open(path)
	if err != nil {
		return false, false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, false
	}
	if !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), expectedSHA) {
		return false, false
	}
	return true, true
}

func cleanOldInstallers(dir, keepBase string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.EqualFold(name, keepBase) {
			continue
		}
		lower := strings.ToLower(name)
		if strings.HasSuffix(lower, ".exe") || strings.HasSuffix(lower, ".part") {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

func pickWindowsInstallerAsset(assets []githubReleaseAsset, arch string) githubReleaseAsset {
	arch = strings.ToLower(strings.TrimSpace(arch))
	if arch == "" {
		arch = "amd64"
	}
	wantSuffix := fmt.Sprintf("windows-%s-setup.exe", arch)
	for _, a := range assets {
		if strings.HasSuffix(strings.ToLower(strings.TrimSpace(a.Name)), wantSuffix) {
			return a
		}
	}
	for _, a := range assets {
		lower := strings.ToLower(strings.TrimSpace(a.Name))
		if strings.Contains(lower, "windows") && strings.Contains(lower, arch) && strings.HasSuffix(lower, ".exe") {
			return a
		}
	}
	return githubReleaseAsset{}
}

// extractAssetSHA256 locates the SHA-256 hash associated with assetName in a GitHub
// Release body (supporting both Markdown bullet format and sha256sum lines).
func extractAssetSHA256(body, assetName string) string {
	target := strings.ToLower(strings.TrimSpace(assetName))
	if target == "" || strings.TrimSpace(body) == "" {
		return ""
	}
	for _, line := range strings.Split(body, "\n") {
		if !strings.Contains(strings.ToLower(line), target) {
			continue
		}
		if m := reHex64.FindStringSubmatch(line); len(m) >= 2 {
			return strings.ToLower(m[1])
		}
	}
	return ""
}

func validateGitHubUpdateURL(u *url.URL, allowCustomHost string) error {
	if u == nil {
		return errors.New("invalid URL")
	}
	host := strings.ToLower(u.Hostname())
	if allowCustomHost != "" && strings.EqualFold(host, allowCustomHost) {
		if u.Scheme == "http" || u.Scheme == "https" {
			return nil
		}
		return errors.New("unsupported scheme")
	}
	if u.Scheme != "https" || u.User != nil {
		return errors.New("update download must use HTTPS")
	}
	if host == "github.com" || host == "api.github.com" ||
		strings.HasSuffix(host, ".github.com") ||
		strings.HasSuffix(host, ".githubusercontent.com") {
		return nil
	}
	return fmt.Errorf("untrusted update host: %s", host)
}

func newUpdateHTTPClient(timeout time.Duration, customHost string) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = updateProxyFunc
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 6 {
				return errors.New("重定向次数过多")
			}
			return validateGitHubUpdateURL(req.URL, customHost)
		},
	}
}

func updateProxyFunc(req *http.Request) (*url.URL, error) {
	if p, err := http.ProxyFromEnvironment(req); p != nil || err != nil {
		return p, err
	}
	if req == nil || req.URL == nil {
		return nil, nil
	}
	host := strings.ToLower(req.URL.Hostname())
	if host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return nil, nil
	}
	return systemProxyURL(req.URL.Scheme, host), nil
}

func proxyBypassed(host, override string) bool {
	if strings.TrimSpace(override) == "" {
		return false
	}
	for _, entry := range strings.Split(override, ";") {
		pat := strings.ToLower(strings.TrimSpace(entry))
		if pat == "" {
			continue
		}
		if pat == "<local>" && !strings.Contains(host, ".") {
			return true
		}
		if pat == host {
			return true
		}
		if strings.HasPrefix(pat, "*.") && strings.HasSuffix(host, pat[1:]) {
			return true
		}
	}
	return false
}

// isNewerVersion returns true when latest is strictly newer than current.
func isNewerVersion(latest, current string) bool {
	return compareSemver(latest, current) > 0
}

type parsedSemver struct {
	nums [4]int
	pre  string
}

func parseSemver(raw string) parsedSemver {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	var out parsedSemver
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		out.pre = strings.ToLower(strings.TrimSpace(s[idx+1:]))
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	for i := 0; i < len(parts) && i < len(out.nums); i++ {
		n, err := strconv.Atoi(strings.TrimSpace(parts[i]))
		if err == nil && n > 0 {
			out.nums[i] = n
		}
	}
	return out
}

func compareSemver(a, b string) int {
	pa, pb := parseSemver(a), parseSemver(b)
	for i := 0; i < len(pa.nums); i++ {
		if pa.nums[i] != pb.nums[i] {
			if pa.nums[i] > pb.nums[i] {
				return 1
			}
			return -1
		}
	}
	switch {
	case pa.pre == "" && pb.pre != "":
		return 1 // stable > prerelease (e.g. 0.4.0 > 0.4.0-dev)
	case pa.pre != "" && pb.pre == "":
		return -1
	case pa.pre == pb.pre:
		return 0
	case pa.pre > pb.pre:
		return 1
	default:
		return -1
	}
}
