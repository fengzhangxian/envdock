package desktop

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/egoist/mygo"
)

const (
	quickSearchURL       = "mygo://localhost/quicksearch.html"
	quickDefaultWidth    = 700
	quickDefaultHeight   = 68
	quickCornerRadius    = 14
	quickBlurGraceMillis = 240
	quickEvalTimeout     = 2 * time.Second
)

func evalAsync(page *mygo.Page, script, label string) {
	if page == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), quickEvalTimeout)
		defer cancel()
		if _, err := page.EvalContext(ctx, script); err != nil {
			log.Printf("EnvDock %s: %v", label, err)
		}
	}()
}

func createQuickSearchWindow(services *Services, quitting *bool, icon []byte) error {
	win, err := createWindow(mygo.WindowOptions{
		Title:           "EnvDock 快速搜索",
		Width:           quickDefaultWidth,
		Height:          quickDefaultHeight,
		MinWidth:        420,
		MinHeight:       60,
		Frameless:       true,
		CornerRadius:    quickCornerRadius,
		AlwaysOnTop:     true,
		SkipTaskbar:     true,
		DisableResize:   true,
		DisableMinimize: true,
		DisableMaximize: true,
		Transparent:     true,
		Vibrancy:        mygo.VibrancyAcrylic,
		Hidden:          true,
		Page:            mygo.PageOptions{PreloadScript: bridgeScript, DevTools: mygo.DevToolsDisabled},
	})
	if err != nil {
		return err
	}
	// 保持 Acrylic 磨砂激活外观，避免失去系统焦点或渲染切换时退化为实色块。
	win.SetActiveAppearance(true)
	if len(icon) > 0 {
		_ = win.SetIcon(icon)
	}
	win.Page().OnWillNavigate(func(e *mygo.NavigateEvent) {
		if !isFrontendURL(e.URL) {
			e.PreventDefault()
		}
	})
	win.Page().SetWindowOpenHandler(func(mygo.WindowOpenRequest) *mygo.WindowOptions { return nil })
	win.OnClose(func(e *mygo.CloseEvent) {
		if !*quitting {
			e.PreventDefault()
			win.Hide()
			evalAsync(win.Page(), `window.dispatchEvent(new CustomEvent('envdock:quick-hide'))`, "quick hide event")
		}
	})
	win.OnBlur(func() {
		if *quitting || !win.IsVisible() {
			return
		}
		if time.Now().UnixMilli()-services.quickShownAt.Load() < quickBlurGraceMillis {
			return
		}
		win.Hide()
		evalAsync(win.Page(), `window.dispatchEvent(new CustomEvent('envdock:quick-hide'))`, "quick hide event")
	})
	if err := win.Page().LoadURL(quickSearchURL); err != nil {
		win.Close()
		return fmt.Errorf("desktop: load quick search UI: %w", err)
	}
	services.quickWindow.Store(win)
	return nil
}

func (s *Services) toggleQuickSearchOnMain() {
	win := s.quickWindow.Load()
	if win == nil || win.IsDestroyed() {
		return
	}
	if win.IsVisible() {
		win.Hide()
		evalAsync(win.Page(), `window.dispatchEvent(new CustomEvent('envdock:quick-hide'))`, "quick hide event")
		return
	}
	s.showQuickSearchOnMain()
}

func (s *Services) showQuickSearchOnMain() {
	win := s.quickWindow.Load()
	if win == nil || win.IsDestroyed() {
		return
	}
	wa := activeDisplayWorkArea()
	w := min(quickDefaultWidth, max(420, wa.Width-32))
	h := quickDefaultHeight
	x := wa.X + (wa.Width-w)/2
	y := wa.Y + max(44, wa.Height*15/100)
	if y+h > wa.Y+wa.Height-16 {
		y = wa.Y + max(16, (wa.Height-h)/3)
	}
	win.SetBounds(mygo.Rectangle{X: x, Y: y, Width: w, Height: h})
	s.quickShownAt.Store(time.Now().UnixMilli())
	win.Show()
	win.Focus()
	evalAsync(win.Page(), `window.dispatchEvent(new CustomEvent('envdock:quick-open'))`, "quick open event")
}

func activeDisplayWorkArea() mygo.Rectangle {
	pt := mygo.Screen.CursorScreenPoint()
	disp := mygo.Screen.DisplayNearestPoint(pt)
	wa := disp.WorkArea
	if wa.Width <= 0 || wa.Height <= 0 {
		wa = mygo.Screen.PrimaryDisplay().WorkArea
	}
	if wa.Width <= 0 || wa.Height <= 0 {
		return mygo.Rectangle{X: 0, Y: 0, Width: 1280, Height: 800}
	}
	return wa
}

func (s *Services) HideQuickSearch() {
	var page *mygo.Page
	mygo.RunOnMain(func() {
		if win := s.quickWindow.Load(); win != nil && !win.IsDestroyed() {
			win.Hide()
			page = win.Page()
		}
	})
	if page != nil {
		evalAsync(page, `window.dispatchEvent(new CustomEvent('envdock:quick-hide'))`, "quick hide event")
	}
}

func (s *Services) ResizeQuickSearch(width, height int) {
	mygo.RunOnMain(func() {
		win := s.quickWindow.Load()
		if win == nil || win.IsDestroyed() {
			return
		}
		cur := win.Bounds()
		disp := mygo.Screen.DisplayMatching(cur)
		wa := disp.WorkArea
		if wa.Width <= 0 || wa.Height <= 0 {
			wa = activeDisplayWorkArea()
		}
		maxW := max(420, wa.Width-32)
		maxH := max(68, wa.Height-48)
		w := min(max(420, width), maxW)
		h := min(max(60, height), maxH)

		// 保持水平中轴对齐，向下展开并在接近屏幕底边时温和上移。
		centerX := cur.X + cur.Width/2
		x := centerX - w/2
		if x < wa.X+16 {
			x = wa.X + 16
		}
		if x+w > wa.X+wa.Width-16 {
			x = wa.X + wa.Width - 16 - w
		}
		y := cur.Y
		if y+h > wa.Y+wa.Height-16 {
			y = max(wa.Y+16, wa.Y+wa.Height-16-h)
		}
		if y < wa.Y+16 {
			y = wa.Y + 16
		}
		win.SetBounds(mygo.Rectangle{X: x, Y: y, Width: w, Height: h})
	})
}

func (s *Services) OpenMainWindow(page, query, scope string) {
	var mainPage *mygo.Page
	var quickPage *mygo.Page
	mygo.RunOnMain(func() {
		if quick := s.quickWindow.Load(); quick != nil && !quick.IsDestroyed() {
			quick.Hide()
			quickPage = quick.Page()
		}
		win := s.window.Load()
		if win == nil || win.IsDestroyed() {
			return
		}
		showWindow(win)
		mainPage = win.Page()
	})
	if quickPage != nil {
		evalAsync(quickPage, `window.dispatchEvent(new CustomEvent('envdock:quick-hide'))`, "quick hide event")
	}
	if mainPage != nil && page != "" {
		payload, err := json.Marshal(struct {
			Page  string `json:"page"`
			Query string `json:"query"`
			Scope string `json:"scope,omitempty"`
		}{Page: page, Query: query, Scope: scope})
		if err == nil {
			evalAsync(mainPage, "window.dispatchEvent(new CustomEvent('envdock:navigate',{detail:"+string(payload)+"}))", "navigate main window")
		}
	}
}

func (s *Services) NotifyQuickSearchSettingsChanged() {
	quick := s.quickWindow.Load()
	if quick == nil || quick.IsDestroyed() {
		return
	}
	evalAsync(quick.Page(), `window.dispatchEvent(new CustomEvent('envdock:settings-changed'))`, "quick settings sync")
}
