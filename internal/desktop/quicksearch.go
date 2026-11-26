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
			services.hideQuickSearchOnMain(win)
		}
	})
	win.OnBlur(func() {
		if *quitting || !win.IsVisible() || services.quickHiding.Load() {
			return
		}
		if time.Now().UnixMilli()-services.quickShownAt.Load() < quickBlurGraceMillis {
			return
		}
		services.hideQuickSearchOnMain(win)
	})
	if err := win.Page().LoadURL(quickSearchURL); err != nil {
		win.Close()
		return fmt.Errorf("desktop: load quick search UI: %w", err)
	}
	services.quickWindow.Store(win)
	return nil
}

func (s *Services) hideQuickSearchOnMain(win *mygo.Window) {
	if win == nil || win.IsDestroyed() {
		return
	}
	sessionGen := s.quickSessionGen.Load()
	hideGen := s.quickHideGen.Add(1)
	s.quickHiding.Store(true)
	// 先把透明度归零，避免清空下拉区后等待 1 帧期间闪现一整块空白毛玻璃。
	win.SetOpacity(0)
	page := win.Page()
	go func() {
		if page != nil {
			if s.quickHideGen.Load() != hideGen || s.quickSessionGen.Load() != sessionGen {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			script := fmt.Sprintf(`window.dispatchEvent(new CustomEvent('envdock:quick-hide',{detail:{gen:%d}}))`, sessionGen)
			_, _ = page.EvalContext(ctx, script)
			cancel()
			// 等待约 1 帧让 WebView2 把清空后的空白搜索框提交到合成层，避免下次呼出时闪现旧输入内容。
			time.Sleep(32 * time.Millisecond)
		}
		mygo.RunOnMain(func() {
			if s.quickHideGen.Load() != hideGen || s.quickSessionGen.Load() != sessionGen {
				return
			}
			s.quickHiding.Store(false)
			if cur := s.quickWindow.Load(); cur != nil && !cur.IsDestroyed() {
				cur.Hide()
				cur.SetOpacity(1)
			}
		})
	}()
}

func (s *Services) toggleQuickSearchOnMain() {
	win := s.quickWindow.Load()
	if win == nil || win.IsDestroyed() {
		return
	}
	if win.IsVisible() && !s.quickHiding.Load() {
		s.hideQuickSearchOnMain(win)
		return
	}
	s.showQuickSearchOnMain()
}

func (s *Services) showQuickSearchOnMain() {
	win := s.quickWindow.Load()
	if win == nil || win.IsDestroyed() {
		return
	}
	sessionGen := s.quickSessionGen.Add(1)
	s.quickHideGen.Add(1)
	s.quickHiding.Store(false)
	s.quickResizeSeq = 0
	wa := activeDisplayWorkArea()
	w := min(quickDefaultWidth, max(420, wa.Width-32))
	h := quickDefaultHeight
	x := wa.X + (wa.Width-w)/2
	y := wa.Y + max(44, wa.Height*15/100)
	if y+h > wa.Y+wa.Height-16 {
		y = wa.Y + max(16, (wa.Height-h)/3)
	}
	win.SetBounds(mygo.Rectangle{X: x, Y: y, Width: w, Height: h})
	win.SetOpacity(1)
	s.quickShownAt.Store(time.Now().UnixMilli())
	win.Show()
	win.Focus()
	cornerRadius := int(win.CornerRadius())
	script := fmt.Sprintf(`window.dispatchEvent(new CustomEvent('envdock:quick-open',{detail:{gen:%d,cornerRadius:%d}}))`, sessionGen, cornerRadius)
	evalAsync(win.Page(), script, "quick open event")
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

func (s *Services) HideQuickSearch(gen uint64) {
	mygo.RunOnMain(func() {
		if gen != 0 && gen != s.quickSessionGen.Load() {
			return
		}
		win := s.quickWindow.Load()
		if win == nil || win.IsDestroyed() || !win.IsVisible() || s.quickHiding.Load() {
			return
		}
		s.hideQuickSearchOnMain(win)
	})
}

func (s *Services) ResizeQuickSearch(width, height int, seq, gen uint64) bool {
	applied := false
	mygo.RunOnMain(func() {
		win := s.quickWindow.Load()
		if win == nil || win.IsDestroyed() || !win.IsVisible() || s.quickHiding.Load() {
			return
		}
		if gen != 0 && gen != s.quickSessionGen.Load() {
			return
		}
		if seq != 0 && seq < s.quickResizeSeq {
			return
		}
		if seq != 0 {
			s.quickResizeSeq = seq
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
		applied = true
	})
	return applied
}

func (s *Services) OpenMainWindow(page, query, scope string) {
	var mainPage *mygo.Page
	mygo.RunOnMain(func() {
		s.quickSessionGen.Add(1)
		s.quickHideGen.Add(1)
		s.quickHiding.Store(false)
		if quick := s.quickWindow.Load(); quick != nil && !quick.IsDestroyed() {
			quick.Hide()
			quick.SetOpacity(1)
		}
		win := s.window.Load()
		if win == nil || win.IsDestroyed() {
			return
		}
		showWindow(win)
		mainPage = win.Page()
	})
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
