package desktop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"net/url"
	"strings"
	"time"

	"github.com/egoist/mygo"
)

const (
	captureTimeout = 12 * time.Second
	captureWidth   = 800 // DIPs
	captureHeight  = 600
	// 截图窗口为 800x600 DIP；300% 缩放时是 2400x1800 物理像素，
	// 上限留到 400% 以免高 DPI 屏幕上截图必然失败。
	maxPNGWidth  = 3200 // physical pixels, accounting for display scaling
	maxPNGHeight = 2400
	maxPNGBytes  = 8 << 20
)

// CapturePNG returns a viewport screenshot from an isolated, temporary WebView.
// Only one capture may run at once; no polling, business preload, or shared
// browsing data is used.
func (s *Services) CapturePNG(ctx context.Context, rawURL string) ([]byte, error) {
	rawURL = strings.TrimSpace(rawURL)
	if !isCaptureURL(rawURL) {
		return nil, errors.New("desktop: screenshot requires an HTTP(S) URL without credentials")
	}
	if _, err := s.liveWindow(ctx); err != nil {
		return nil, err
	}
	if !s.captureBusy.CompareAndSwap(false, true) {
		return nil, errors.New("desktop: another screenshot is already in progress")
	}
	ctx, cancel := context.WithTimeout(ctx, captureTimeout)
	defer cancel()

	done := make(chan captureResult, 1)
	go func() {
		data, err := s.capture(ctx, rawURL)
		s.captureBusy.Store(false)
		done <- captureResult{data, err}
	}()
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("desktop: capture screenshot: %w", ctx.Err())
	case r := <-done:
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("desktop: capture screenshot: %w", err)
		}
		return r.data, r.err
	}
}

type captureResult struct {
	data []byte
	err  error
}

func (s *Services) capture(ctx context.Context, rawURL string) ([]byte, error) {
	var win *mygo.Window
	var startErr error
	loaded := make(chan error, 1)
	reportLoad := func(err error) {
		select {
		case loaded <- err:
		default:
		}
	}
	mygo.RunOnMain(func() {
		if _, startErr = s.liveWindow(ctx); startErr != nil {
			return
		}
		win, startErr = createWindow(mygo.WindowOptions{
			Title: "EnvDock Preview", Width: captureWidth, Height: captureHeight, UseContentSize: true,
			Hidden: true, SkipTaskbar: true, DisableResize: true,
			Page: mygo.PageOptions{
				Untrusted: true, Session: mygo.NewEphemeralSession(),
				DevTools: mygo.DevToolsDisabled, BackgroundThrottling: mygo.ThrottlingOff,
			},
		})
		if startErr != nil {
			return
		}
		page := win.Page()
		page.SetAudioMuted(true)
		page.OnWillNavigate(func(e *mygo.NavigateEvent) {
			if !isCaptureURL(e.URL) {
				e.PreventDefault()
				reportLoad(errors.New("desktop: preview navigation was blocked"))
			}
		})
		page.OnDidFinishLoad(func() {
			if isCaptureURL(page.URL()) {
				reportLoad(nil)
			}
		})
		page.OnDidFailLoad(func(err *mygo.LoadError) { reportLoad(err) })
		win.OnClosed(func() { reportLoad(errNotRunning) })
		startErr = page.LoadURL(rawURL)
	})
	if win != nil {
		defer win.Destroy()
	}
	if startErr != nil {
		return nil, startErr
	}
	if win == nil {
		return nil, errNotRunning
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case err := <-loaded:
		if err != nil {
			return nil, err
		}
	}

	// CapturePage has no context. On timeout, destroying the window releases
	// the pending WebView2 call; the buffered channel also lets it finish late.
	result := make(chan captureResult, 1)
	go func() {
		data, err := win.CapturePage()
		result <- captureResult{data, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-result:
		if r.err != nil {
			return nil, fmt.Errorf("desktop: capture WebView: %w", r.err)
		}
		if err := validatePNG(r.data); err != nil {
			return nil, err
		}
		return r.data, nil
	}
}

func isCaptureURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	// Exclude WebView2's virtual host for embedded frontend resources.
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	return host != "mygo.localhost" && !strings.HasSuffix(host, ".mygo.localhost")
}

func validatePNG(data []byte) error {
	if len(data) > maxPNGBytes {
		return fmt.Errorf("desktop: screenshot exceeds %d bytes", maxPNGBytes)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("desktop: invalid PNG screenshot: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxPNGWidth || cfg.Height > maxPNGHeight {
		return fmt.Errorf("desktop: screenshot dimensions %dx%d exceed the %dx%d limit", cfg.Width, cfg.Height, maxPNGWidth, maxPNGHeight)
	}
	return nil
}
