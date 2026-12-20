// Package webdav implements a lightweight standard-library WebDAV HTTP client
// tuned for cross-device encrypted sync across Jianguoyun, Nextcloud, OpenList/
// Alist, Synology, and Nginx WebDAV servers.
package webdav

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

const (
	defaultTimeout      = 30 * time.Second
	maxResponseBodySize = 64<<20 + (1 << 20)
	maxRetryAttempts    = 2
	maxRedirects        = 5
)

var defaultTransport = func() *http.Transport {
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		t := base.Clone()
		t.MaxIdleConnsPerHost = 10
		t.IdleConnTimeout = 60 * time.Second
		return t
	}
	return &http.Transport{
		MaxIdleConnsPerHost: 10,
		IdleConnTimeout:     60 * time.Second,
	}
}()

var (
	ErrUnauthorized = errors.New("WebDAV 认证失败：请检查账号与密码（坚果云等服务请使用应用专用密码）")
	ErrForbidden    = errors.New("WebDAV 权限不足：当前账号无权读写目标目录")
	ErrNotFound     = errors.New("WebDAV 远端路径不存在")
	ErrRateLimited  = errors.New("WebDAV 服务限流，请稍后重试")
)

type Config struct {
	BaseURL    string
	Username   string
	Password   string
	RemotePath string
	Timeout    time.Duration
	HTTPClient *http.Client
}

type Client struct {
	baseURL    *url.URL
	remoteSegs []string
	username   string
	password   string
	httpClient *http.Client
}

// ValidateURL checks that raw is a valid http/https WebDAV endpoint without embedded credentials.
func ValidateURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("请填写 WebDAV 服务器地址")
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, errors.New("WebDAV 服务器地址必须为有效的 http:// 或 https:// 地址")
	}
	if u.User != nil {
		return nil, errors.New("请勿在 WebDAV 地址中包含账号密码，请在下方表单单独填写")
	}
	u.RawQuery = ""
	u.Fragment = ""
	return u, nil
}

// NormalizeRemotePath cleans and validates the user-specified remote sync subfolder.
func NormalizeRemotePath(raw string) (string, []string, error) {
	trimmed := strings.TrimSpace(strings.ReplaceAll(raw, `\`, "/"))
	if trimmed == "" {
		trimmed = "/EnvDock"
	}
	if strings.ContainsRune(trimmed, 0) || strings.ContainsAny(trimmed, "\r\n") {
		return "", nil, errors.New("远端同步目录包含非法字符")
	}
	parts := strings.Split(trimmed, "/")
	segs := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return "", nil, errors.New("远端同步目录不能包含上级路径 ..")
		}
		segs = append(segs, p)
	}
	if len(segs) == 0 {
		return "/", nil, nil
	}
	return "/" + strings.Join(segs, "/"), segs, nil
}

func New(cfg Config) (*Client, error) {
	u, err := ValidateURL(cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	_, segs, err := NormalizeRemotePath(cfg.RemotePath)
	if err != nil {
		return nil, err
	}
	hc := cfg.HTTPClient
	if hc == nil {
		timeout := cfg.Timeout
		if timeout <= 0 {
			timeout = defaultTimeout
		}
		hc = &http.Client{
			Timeout:       timeout,
			Transport:     defaultTransport,
			CheckRedirect: safeWebDAVRedirect,
		}
	}
	return &Client{
		baseURL:    u,
		remoteSegs: segs,
		username:   strings.TrimSpace(cfg.Username),
		password:   cfg.Password,
		httpClient: hc,
	}, nil
}

func safeWebDAVRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return errors.New("WebDAV 重定向次数过多")
	}
	prev := via[len(via)-1]
	if prev.URL.Scheme == "https" && req.URL.Scheme == "http" {
		return errors.New("拒绝从 HTTPS 降级重定向到 HTTP")
	}
	sameHost := strings.EqualFold(prev.URL.Hostname(), req.URL.Hostname())
	samePort := effectivePort(prev.URL) == effectivePort(req.URL)
	safeUpgrade := sameHost && prev.URL.Scheme == "http" && req.URL.Scheme == "https"
	if auth := prev.Header.Get("Authorization"); auth != "" {
		if (sameHost && samePort && prev.URL.Scheme == req.URL.Scheme) || safeUpgrade {
			req.Header.Set("Authorization", auth)
		} else {
			req.Header.Del("Authorization")
		}
	}
	return nil
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func (c *Client) targetURL(extraSegs []string, trailingSlash bool) string {
	u := *c.baseURL
	baseEscaped := strings.TrimRight(u.EscapedPath(), "/")
	escapedParts := make([]string, 0, len(c.remoteSegs)+len(extraSegs))
	for _, seg := range c.remoteSegs {
		escapedParts = append(escapedParts, url.PathEscape(seg))
	}
	for _, seg := range extraSegs {
		escapedParts = append(escapedParts, url.PathEscape(seg))
	}
	var rawPath string
	if len(escapedParts) == 0 {
		rawPath = baseEscaped
		if rawPath == "" {
			rawPath = "/"
		}
	} else {
		rawPath = baseEscaped + "/" + strings.Join(escapedParts, "/")
	}
	if trailingSlash && !strings.HasSuffix(rawPath, "/") {
		rawPath += "/"
	}
	u.RawPath = rawPath
	if unescaped, err := url.PathUnescape(rawPath); err == nil {
		u.Path = unescaped
	} else {
		u.Path = rawPath
	}
	return u.String()
}

func (c *Client) dirURLAt(depth int) string {
	u := *c.baseURL
	baseEscaped := strings.TrimRight(u.EscapedPath(), "/")
	escaped := make([]string, 0, depth)
	for i := 0; i < depth && i < len(c.remoteSegs); i++ {
		escaped = append(escaped, url.PathEscape(c.remoteSegs[i]))
	}
	rawPath := baseEscaped
	if len(escaped) > 0 {
		rawPath = baseEscaped + "/" + strings.Join(escaped, "/")
	}
	if !strings.HasSuffix(rawPath, "/") {
		rawPath += "/"
	}
	u.RawPath = rawPath
	if unescaped, err := url.PathUnescape(rawPath); err == nil {
		u.Path = unescaped
	} else {
		u.Path = rawPath
	}
	return u.String()
}

func (c *Client) newRequest(ctx context.Context, method, target string, body []byte, headers map[string]string) (*http.Request, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.ContentLength = int64(len(body))
	}
	if c.username != "" || c.password != "" {
		req.SetBasicAuth(c.username, c.password)
	}
	req.Header.Set("User-Agent", "EnvDock-WebDAV/1.0")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req, nil
}

func (c *Client) doWithRetry(ctx context.Context, method, target string, body []byte, headers map[string]string) (*http.Response, error) {
	var lastResp *http.Response
	for attempt := 0; attempt <= maxRetryAttempts; attempt++ {
		req, err := c.newRequest(ctx, method, target, body, headers)
		if err != nil {
			return nil, err
		}
		resp, err := c.httpClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("WebDAV 网络请求失败：%w", err)
		}
		if (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable) && attempt < maxRetryAttempts {
			wait := retryDelay(resp.Header.Get("Retry-After"), attempt)
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(wait):
			}
			continue
		}
		lastResp = resp
		break
	}
	return lastResp, nil
}

func retryDelay(retryAfter string, attempt int) time.Duration {
	if secs, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && secs > 0 {
		d := time.Duration(secs) * time.Second
		if d > 3*time.Second {
			return 3 * time.Second
		}
		return d
	}
	return time.Duration(attempt+1) * 500 * time.Millisecond
}

func mapStatusError(status int, action string) error {
	switch status {
	case http.StatusUnauthorized:
		return ErrUnauthorized
	case http.StatusForbidden:
		return ErrForbidden
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusTooManyRequests:
		return ErrRateLimited
	default:
		return fmt.Errorf("WebDAV %s失败（HTTP %d）", action, status)
	}
}

func drainClose(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16<<10))
	_ = resp.Body.Close()
}

// TestConnection verifies credentials and ensures the remote directory is reachable/creatable.
func (c *Client) TestConnection(ctx context.Context) error {
	// First probe base URL with PROPFIND Depth: 0 to verify endpoint & auth.
	baseTarget := c.dirURLAt(0)
	resp, err := c.doWithRetry(ctx, "PROPFIND", baseTarget, nil, map[string]string{"Depth": "0"})
	if err != nil {
		return err
	}
	code := resp.StatusCode
	drainClose(resp)

	switch {
	case code == http.StatusMultiStatus || (code >= 200 && code < 300):
		// OK; now ensure target sync directory exists (or can be created).
		return c.EnsureDir(ctx)
	case code == http.StatusUnauthorized:
		return ErrUnauthorized
	case code == http.StatusForbidden:
		// Some WebDAV roots disallow PROPFIND on root but allow it on the subfolder.
		if len(c.remoteSegs) > 0 {
			return c.EnsureDir(ctx)
		}
		return ErrForbidden
	case code == http.StatusMethodNotAllowed || code == http.StatusNotImplemented:
		// Fallback for minimal servers: try EnsureDir directly.
		return c.EnsureDir(ctx)
	default:
		return mapStatusError(code, "连接测试")
	}
}

// EnsureDir creates each segment of RemotePath if missing.
func (c *Client) EnsureDir(ctx context.Context) error {
	if len(c.remoteSegs) == 0 {
		return nil
	}
	// Fast path: check if final target directory already exists.
	finalURL := c.dirURLAt(len(c.remoteSegs))
	resp, err := c.doWithRetry(ctx, "PROPFIND", finalURL, nil, map[string]string{"Depth": "0"})
	if err == nil {
		code := resp.StatusCode
		drainClose(resp)
		if code == http.StatusMultiStatus || (code >= 200 && code < 300) {
			return nil
		}
		if code == http.StatusUnauthorized {
			return ErrUnauthorized
		}
	}

	for depth := 1; depth <= len(c.remoteSegs); depth++ {
		dirURL := c.dirURLAt(depth)
		r, err := c.doWithRetry(ctx, "MKCOL", dirURL, nil, nil)
		if err != nil {
			return err
		}
		code := r.StatusCode
		drainClose(r)
		switch {
		case code == http.StatusCreated || code == http.StatusOK || code == http.StatusNoContent:
			continue
		case code == http.StatusMethodNotAllowed || code == http.StatusMovedPermanently || code == http.StatusFound || code == http.StatusConflict:
			// 405/301/302 usually means the directory already exists; verify on final depth if 409.
			if code == http.StatusConflict && depth == len(c.remoteSegs) {
				return fmt.Errorf("WebDAV 创建远端目录 %q 失败（HTTP 409 路径冲突）", path.Join(c.remoteSegs...))
			}
			continue
		default:
			return mapStatusError(code, "创建远端目录")
		}
	}
	return nil
}

func validateFileName(name string) error {
	if name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." || strings.ContainsRune(name, 0) {
		return errors.New("无效的远端文件名")
	}
	return nil
}

// Get downloads a file from the configured remote directory.
// Missing files return (nil, "", false, nil).
func (c *Client) Get(ctx context.Context, name string) ([]byte, string, bool, error) {
	if err := validateFileName(name); err != nil {
		return nil, "", false, err
	}
	target := c.targetURL([]string{name}, false)
	resp, err := c.doWithRetry(ctx, http.MethodGet, target, nil, nil)
	if err != nil {
		return nil, "", false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, "", false, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, "", false, mapStatusError(resp.StatusCode, "下载")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodySize+1))
	if err != nil {
		return nil, "", false, fmt.Errorf("读取 WebDAV 响应失败：%w", err)
	}
	if len(data) > maxResponseBodySize {
		return nil, "", false, errors.New("远端同步文件超出大小限制")
	}
	return data, resp.Header.Get("ETag"), true, nil
}

// Put writes data to name inside the remote directory. It attempts an atomic
// temp-file PUT + MOVE first, gracefully falling back to direct PUT for servers
// that disallow MOVE or Overwrite.
func (c *Client) Put(ctx context.Context, name string, data []byte) (string, error) {
	if err := validateFileName(name); err != nil {
		return "", err
	}
	etag, err := c.putAtomicOrDirect(ctx, name, data)
	if err != nil && (errors.Is(err, ErrNotFound) || strings.Contains(err.Error(), "HTTP 409")) {
		if dirErr := c.EnsureDir(ctx); dirErr == nil {
			return c.putAtomicOrDirect(ctx, name, data)
		}
	}
	return etag, err
}

func (c *Client) putAtomicOrDirect(ctx context.Context, name string, data []byte) (string, error) {
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	tmpName := "." + name + ".tmp-" + hex.EncodeToString(rnd[:])
	tmpURL := c.targetURL([]string{tmpName}, false)
	finalURL := c.targetURL([]string{name}, false)

	// Try temp PUT + MOVE for atomic replacement.
	resp, err := c.doWithRetry(ctx, http.MethodPut, tmpURL, data, map[string]string{
		"Content-Type": "application/octet-stream",
	})
	if err != nil {
		return "", err
	}
	putCode := resp.StatusCode
	drainClose(resp)
	if putCode >= 200 && putCode < 300 {
		moveResp, moveErr := c.doWithRetry(ctx, "MOVE", tmpURL, nil, map[string]string{
			"Destination": finalURL,
			"Overwrite":   "T",
		})
		if moveErr == nil {
			moveCode := moveResp.StatusCode
			etag := moveResp.Header.Get("ETag")
			drainClose(moveResp)
			if moveCode >= 200 && moveCode < 300 {
				return etag, nil
			}
			// MOVE not supported or blocked: clean up temp file and fall back to direct PUT.
			_ = c.Delete(ctx, tmpName)
		} else {
			_ = c.Delete(ctx, tmpName)
		}
	} else if putCode == http.StatusUnauthorized || putCode == http.StatusForbidden || putCode == http.StatusNotFound || putCode == http.StatusConflict || putCode == http.StatusTooManyRequests {
		return "", mapStatusError(putCode, "上传")
	}

	// Direct PUT fallback.
	directResp, err := c.doWithRetry(ctx, http.MethodPut, finalURL, data, map[string]string{
		"Content-Type": "application/octet-stream",
	})
	if err != nil {
		return "", err
	}
	code := directResp.StatusCode
	etag := directResp.Header.Get("ETag")
	drainClose(directResp)
	if code < 200 || code >= 300 {
		return "", mapStatusError(code, "上传")
	}
	return etag, nil
}

// Delete removes name from the remote directory. 404 is treated as success.
func (c *Client) Delete(ctx context.Context, name string) error {
	if err := validateFileName(name); err != nil {
		return err
	}
	target := c.targetURL([]string{name}, false)
	resp, err := c.doWithRetry(ctx, http.MethodDelete, target, nil, nil)
	if err != nil {
		return err
	}
	code := resp.StatusCode
	drainClose(resp)
	if code == http.StatusNotFound || (code >= 200 && code < 300) {
		return nil
	}
	return mapStatusError(code, "删除")
}
