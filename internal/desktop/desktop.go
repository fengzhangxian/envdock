package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io/fs"
	"log"
	"net/url"
	"runtime"

	"envdock/internal/winsys"
	"github.com/egoist/mygo"
	"golang.org/x/image/vector"
)

// Options configures the initial native settings. Supply Services to share the
// desktop capabilities with the business layer.
type Options struct {
	Services                    *Services
	InitialHotkey               string
	InitialQuickSearchHotkey    string
	InitialQuickSearchHotkey2   string
	InitialTheme                string
	StartMinimized              bool
	MinimizeToTray              bool
	CloseToTray                 bool
	QuickSwitchEnabled          bool
	ExplorerTypeToSearchEnabled bool
}

const frontendURL = "mygo://localhost/"

// MyGo exposes the app scheme through a virtual HTTP origin in WebView2.
// Only the embedded top-level UI gets the business wrapper.
const bridgeScript = `
(() => {
  if (window !== window.top || !window.mygo) return;
  if (!((location.protocol === 'mygo:' && location.host === 'localhost') ||
        (location.protocol === 'http:' && location.host === 'mygo.localhost'))) return;
  Object.defineProperty(window, 'envdockCall', {
    value: (action, payload) => window.mygo.call('EnvDock.Call', action, payload ?? null)
  });
})();`

type businessBridge struct {
	services *Services
	call     func(context.Context, string, json.RawMessage) (any, error)
}

func (b businessBridge) Call(ctx context.Context, action string, payload json.RawMessage) (any, error) {
	win := b.services.window.Load()
	quick := b.services.quickWindow.Load()
	page := mygo.CallerPage(ctx)
	authorized := page != nil && isFrontendURL(page.URL()) &&
		((win != nil && page == win.Page()) || (quick != nil && page == quick.Page()))
	if !authorized {
		return nil, errors.New("desktop: business bridge is available only to the embedded UI")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return b.call(ctx, action, payload)
}

func isFrontendURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.User == nil && u.Scheme == "mygo" && u.Host == "localhost"
}

// Run owns the native event loop. Call it from the main goroutine with a
// filesystem rooted at index.html.
func Run(assets fs.FS, options Options, call func(context.Context, string, json.RawMessage) (any, error)) error {
	if assets == nil || call == nil {
		return errors.New("desktop: embedded assets and business callback are required")
	}
	if _, err := fs.Stat(assets, "index.html"); err != nil {
		return fmt.Errorf("desktop: embedded index.html: %w", err)
	}
	services := options.Services
	if services == nil {
		services = NewServices()
	}
	services.SetTrayBehavior(options.MinimizeToTray, options.CloseToTray)

	mygo.App.SetName("EnvDock")
	mygo.SetFrontend(assets)
	mygo.BindAs("EnvDock", businessBridge{services: services, call: call})

	var tray *mygo.Tray
	var startupErr error
	quitting := false // accessed only on the UI thread
	mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) {
		quitting = true
		services.window.Store(nil)
		services.quickWindow.Store(nil)
	})
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) {
		if w := services.shellWatcher.Swap(nil); w != nil {
			w.Stop()
		}
		services.stopQuickEvalWorker()
		services.clearAllHotkeysOnMain()
		if tray != nil {
			tray.Destroy()
		}
	})
	mygo.App.WhenReady(func() {
		vibrancy := mygo.VibrancyAcrylic
		if runtime.GOOS == "darwin" {
			vibrancy = mygo.VibrancyUnderWindow
		}
		win, err := createWindow(mygo.WindowOptions{
			Title: "EnvDock", Width: 1280, Height: 840, MinWidth: 860, MinHeight: 580,
			TitleBarStyle:   mygo.TitleBarHidden,
			TitleBarHeight:  46,
			BackgroundColor: "#14111e",
			// Windows 11 使用 Acrylic，macOS 使用原生 UnderWindow 毛玻璃。
			Vibrancy: vibrancy,
			Hidden:   true, Page: mygo.PageOptions{PreloadScript: bridgeScript, DevTools: mygo.DevToolsDisabled},
		})
		if err != nil {
			startupErr = err
			mygo.App.Quit()
			return
		}
		// 失去焦点时 Windows 会把 Acrylic 画成实色；保持激活外观，
		// 并通过原生 WM_NCACTIVATE 子类化让窗口在后台也始终保持磨砂透明。
		win.SetActiveAppearance(true)
		winsys.KeepBackdropActive(win.NativeHandle())
		win.Page().OnWillNavigate(func(e *mygo.NavigateEvent) {
			if !isFrontendURL(e.URL) {
				e.PreventDefault()
			}
		})
		win.Page().SetWindowOpenHandler(func(mygo.WindowOpenRequest) *mygo.WindowOptions { return nil })
		win.OnClose(func(e *mygo.CloseEvent) {
			if !quitting && services.trayBehavior.Load()&closeToTray != 0 {
				e.PreventDefault()
				win.Hide()
			}
		})
		win.OnClosed(func() {
			services.window.Store(nil)
			if !quitting {
				// A temporary capture window must not keep the app running.
				mygo.App.Quit()
			}
		})
		win.OnMinimize(func() {
			if services.trayBehavior.Load()&minimizeToTray != 0 {
				win.Hide()
			}
		})

		icon := appIcon()
		if err := win.SetIcon(icon); err != nil {
			log.Printf("EnvDock window icon: %v", err)
		}
		tray, err = mygo.NewTray(mygo.TrayOptions{
			ID: "envdock", ToolTip: "EnvDock", Icon: icon,
			Menu: mygo.NewMenu([]*mygo.MenuItem{
				{Label: "打开 EnvDock", Click: func(*mygo.MenuItem, *mygo.Window) { showWindow(win) }},
				{Label: "快速搜索", Click: func(*mygo.MenuItem, *mygo.Window) { services.showQuickSearchOnMain() }},
				{Label: "检查更新", Click: func(*mygo.MenuItem, *mygo.Window) { services.OpenMainWindow("about", "", "") }},
				mygo.Separator(),
				{Label: "退出 EnvDock", Click: func(*mygo.MenuItem, *mygo.Window) { mygo.App.Quit() }},
			}),
		})
		if err != nil {
			startupErr = fmt.Errorf("desktop: create tray: %w", err)
			mygo.App.Quit()
			return
		}
		tray.OnClick(func() { showWindow(win) })
		services.window.Store(win)
		services.setWindowThemeOnMain(options.InitialTheme)
		if err := createQuickSearchWindow(services, &quitting, icon); err != nil {
			log.Printf("EnvDock quick search window: %v", err)
		}
		watcher := winsys.StartShellWatcher(
			options.QuickSwitchEnabled,
			options.ExplorerTypeToSearchEnabled,
			func(ev winsys.ShellEvent) { services.handleShellEvent(ev) },
		)
		services.shellWatcher.Store(watcher)
		if err := services.SetHotkey(context.Background(), options.InitialHotkey); err != nil {
			log.Printf("EnvDock initial hotkey: %v", err)
		}
		if err := services.SetQuickSearchHotkeys(context.Background(), options.InitialQuickSearchHotkey, options.InitialQuickSearchHotkey2); err != nil {
			log.Printf("EnvDock initial quick search hotkey: %v", err)
		}
		if err := win.Page().LoadURL(frontendURL); err != nil {
			startupErr = fmt.Errorf("desktop: load frontend: %w", err)
			mygo.App.Quit()
			return
		}
		if !options.StartMinimized {
			win.Show()
		}
	})
	err := mygo.App.Run()
	services.window.Store(nil)
	services.quickWindow.Store(nil)
	return errors.Join(startupErr, err)
}

func showWindow(win *mygo.Window) {
	if win.IsMinimized() {
		win.Restore()
	}
	win.Show()
	winsys.ForceForegroundWindow(win.NativeHandle())
	win.Focus()
}

// MyGo signals a native window creation failure by panicking.
func createWindow(opts mygo.WindowOptions) (win *mygo.Window, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("desktop: create WebView window: %v", r)
		}
	}()
	return mygo.NewWindow(opts), nil
}

// MyGo also loads icon resource 1 from the executable for its HWND classes.
//go:generate go run github.com/tc-hib/go-winres@v0.3.3 make --in envdock.winres.json --arch amd64,arm64 --out ../../envdock

// appIcon 是 ui/envdock.svg 的 64 像素版，用于系统窗口和托盘。
func appIcon() []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	fill := func(c color.NRGBA, points ...[2]float32) {
		r := vector.NewRasterizer(64, 64)
		r.MoveTo(points[0][0], points[0][1])
		for _, p := range points[1:] {
			r.LineTo(p[0], p[1])
		}
		r.ClosePath()
		r.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{})
	}
	bg := color.NRGBA{R: 20, G: 54, B: 47, A: 255}
	pale := color.NRGBA{R: 233, G: 246, B: 238, A: 255}
	mint := color.NRGBA{R: 158, G: 228, B: 189, A: 255}
	outline := [][2]float32{{18, 2}, {46, 2}, {54, 4}, {60, 10}, {62, 18}, {62, 46}, {60, 54}, {54, 60}, {46, 62}, {18, 62}, {10, 60}, {4, 54}, {2, 46}, {2, 18}, {4, 10}, {10, 4}}
	fill(bg, outline...)
	fill(pale, [2]float32{13.5, 28}, [2]float32{16.5, 28}, [2]float32{16.5, 42}, [2]float32{32, 50.4}, [2]float32{47.5, 42}, [2]float32{47.5, 28}, [2]float32{50.5, 28}, [2]float32{50.5, 44}, [2]float32{32, 54}, [2]float32{13.5, 44})
	fill(mint, [2]float32{23, 24}, [2]float32{32, 19}, [2]float32{41, 24}, [2]float32{41, 36}, [2]float32{32, 41}, [2]float32{23, 36})
	fill(bg, [2]float32{23, 23}, [2]float32{32, 28}, [2]float32{41, 23}, [2]float32{41, 25}, [2]float32{33, 29.5}, [2]float32{33, 41}, [2]float32{31, 41}, [2]float32{31, 29.5}, [2]float32{23, 25})
	fill(mint, [2]float32{31, 10}, [2]float32{33, 10}, [2]float32{33, 16}, [2]float32{31, 16})
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}
