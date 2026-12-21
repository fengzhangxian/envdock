package desktop

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"path/filepath"
	"strings"
	"time"

	"envdock/internal/winsys"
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

type quickEvalJob struct {
	page   *mygo.Page
	script string
	label  string
}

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

// enqueueQuickEval serializes quick-search window JS events in strict FIFO order
// so rapid Explorer Find-as-you-type chars never outrun quick-open.
func (s *Services) enqueueQuickEval(page *mygo.Page, script, label string) {
	if page == nil {
		return
	}
	s.quickEvalMu.Lock()
	if s.quickEvalClosed {
		s.quickEvalMu.Unlock()
		return
	}
	if s.quickEvalCh == nil {
		ch := make(chan quickEvalJob, 64)
		s.quickEvalCh = ch
		go func() {
			for job := range ch {
				ctx, cancel := context.WithTimeout(context.Background(), quickEvalTimeout)
				if _, err := job.page.EvalContext(ctx, job.script); err != nil {
					log.Printf("EnvDock %s: %v", job.label, err)
				}
				cancel()
			}
		}()
	}
	ch := s.quickEvalCh
	select {
	case ch <- quickEvalJob{page: page, script: script, label: label}:
	default:
		evalAsync(page, script, label)
	}
	s.quickEvalMu.Unlock()
}

func (s *Services) stopQuickEvalWorker() {
	s.quickEvalMu.Lock()
	if !s.quickEvalClosed {
		s.quickEvalClosed = true
		if s.quickEvalCh != nil {
			close(s.quickEvalCh)
			s.quickEvalCh = nil
		}
	}
	s.quickEvalMu.Unlock()
}

func createQuickSearchWindow(services *Services, quitting *bool, icon []byte) error {
	win, err := createWindow(mygo.WindowOptions{
		Title:           "EnvDock 快速搜索",
		Width:           quickDefaultWidth,
		Height:          quickDefaultHeight,
		MinWidth:        360,
		MinHeight:       44,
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
	winsys.KeepBackdropActive(win.NativeHandle())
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
		if *quitting || !win.IsVisible() || services.quickHiding.Load() || services.quickDragging.Load() {
			return
		}
		if time.Now().UnixMilli()-services.quickShownAt.Load() < quickBlurGraceMillis {
			return
		}
		// When docked beneath an active Open/Save file dialog, collapse back to
		// the compact bottom-docked bar ONLY if focus actually returned to that dialog.
		// If the user clicked another app (e.g. Chrome/Arke), hide cleanly so the bar
		// never floats on top of unrelated windows.
		if services.dialogDockedActive.Load() {
			dlgHwnd := services.dialogDockedHWND.Load()
			if dlgHwnd != 0 && winsys.ForegroundWindow() == dlgHwnd {
				if !services.dialogExpanded.Load() {
					return
				}
				if dlgInfo, ok := winsys.InspectFileDialog(dlgHwnd); ok {
					services.showDialogDockOnMain(dlgInfo, "")
					return
				}
			}
			services.dialogDockedActive.Store(false)
			services.dialogExpanded.Store(false)
			services.dialogDockedHWND.Store(0)
			services.quickAnchorActive = false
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
	s.dialogDockedActive.Store(false)
	s.dialogExpanded.Store(false)
	s.dialogDockedHWND.Store(0)
	s.quickAnchorActive = false
	s.explorerOpenMu.Lock()
	s.explorerOpenHWND = 0
	s.explorerOpenPending = false
	s.explorerPendingChars = ""
	s.explorerOpenMu.Unlock()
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
	// If only the passive bottom dialog-dock bar is showing (unexpanded), pressing
	// the global Quick Search hotkey should open Quick Search rather than hiding the dock.
	if win.IsVisible() && !s.quickHiding.Load() && !(s.dialogDockedActive.Load() && !s.dialogExpanded.Load()) {
		s.hideQuickSearchOnMain(win)
		return
	}
	s.showQuickSearchOnMain()
}

func (s *Services) activateQuickWindowOnMain(win *mygo.Window, sessionGen uint64, dialogMode bool) {
	if win == nil || win.IsDestroyed() {
		return
	}
	win.Show()
	winsys.ForceForegroundWindow(win.NativeHandle())
	win.Focus()
	// Confirm foreground + WebView2 MoveFocus once after SW_SHOW/DWM settle so
	// waking from WH_KEYBOARD_LL (Double-Ctrl / Explorer / Ctrl+G) always leaves
	// the search input ready for immediate typing without clicking.
	go func() {
		time.Sleep(45 * time.Millisecond)
		mygo.RunOnMain(func() {
			if s.quickSessionGen.Load() != sessionGen || s.quickHiding.Load() {
				return
			}
			if !dialogMode && s.dialogDockedActive.Load() {
				return
			}
			cur := s.quickWindow.Load()
			if cur == nil || cur.IsDestroyed() || !cur.IsVisible() {
				return
			}
			hwnd := cur.NativeHandle()
			if winsys.ForegroundWindow() != hwnd {
				winsys.ForceForegroundWindow(hwnd)
			}
			cur.Focus()
		})
	}()
}

func (s *Services) showQuickSearchOnMain() {
	win := s.quickWindow.Load()
	if win == nil || win.IsDestroyed() {
		return
	}
	s.dialogDockedActive.Store(false)
	s.dialogExpanded.Store(false)
	s.dialogDockedHWND.Store(0)
	s.quickAnchorActive = false
	s.explorerOpenMu.Lock()
	s.explorerOpenHWND = 0
	s.explorerOpenPending = false
	s.explorerPendingChars = ""
	s.explorerOpenMu.Unlock()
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
	// Inspect active Open/Save file dialog BEFORE win.Show/win.Focus so
	// GetForegroundWindow() still sees the live dialog even during its startup retry window.
	var activeDialog *winsys.FileDialogInfo
	if info, ok := s.ActiveDialogInfo(); ok {
		activeDialog = &info
	}
	win.SetBounds(mygo.Rectangle{X: x, Y: y, Width: w, Height: h})
	win.SetOpacity(1)
	s.quickShownAt.Store(time.Now().UnixMilli())
	s.activateQuickWindowOnMain(win, sessionGen, false)
	cornerRadius := int(win.CornerRadius())
	detailBytes, _ := json.Marshal(struct {
		Gen          uint64                 `json:"gen"`
		CornerRadius int                    `json:"cornerRadius"`
		Mode         string                 `json:"mode"`
		ActiveDialog *winsys.FileDialogInfo `json:"activeDialog,omitempty"`
	}{
		Gen:          sessionGen,
		CornerRadius: cornerRadius,
		Mode:         "launcher",
		ActiveDialog: activeDialog,
	})
	script := fmt.Sprintf(`window.dispatchEvent(new CustomEvent('envdock:quick-open',{detail:%s}))`, string(detailBytes))
	s.enqueueQuickEval(win.Page(), script, "quick open event")
}

func (s *Services) handleShellEvent(ev winsys.ShellEvent) {
	switch ev.Kind {
	case winsys.ShellEventDoubleCtrlQuick:
		mygo.RunOnMain(func() {
			s.toggleQuickSearchOnMain()
		})
	case winsys.ShellEventDoubleCtrlMain:
		mygo.RunOnMain(func() {
			if win := s.window.Load(); win != nil && !win.IsDestroyed() {
				showWindow(win)
			}
		})
	case winsys.ShellEventExplorerType:
		// If the user types 2-3 letters quickly before quickWindow finishes
		// taking focus, buffer chars while ExplorerFolderForHWND is still in
		// flight, or enqueue append-char strictly after quick-open in FIFO order.
		s.explorerOpenMu.Lock()
		alreadyOpening := s.explorerOpenHWND == ev.TargetHWND && time.Since(s.explorerOpenAt) < 800*time.Millisecond
		if alreadyOpening {
			if s.explorerOpenPending {
				s.explorerPendingChars += string(ev.Char)
				s.explorerOpenMu.Unlock()
				return
			}
			win := s.quickWindow.Load()
			if win != nil && !win.IsDestroyed() {
				payload, _ := json.Marshal(struct {
					Char string `json:"char"`
				}{Char: string(ev.Char)})
				s.enqueueQuickEval(win.Page(), fmt.Sprintf(`window.dispatchEvent(new CustomEvent('envdock:quick-append-char',{detail:%s}))`, string(payload)), "explorer filter append char")
			}
			s.explorerOpenMu.Unlock()
			return
		}
		s.explorerOpenHWND = ev.TargetHWND
		s.explorerOpenAt = time.Now()
		s.explorerOpenPending = true
		s.explorerPendingChars = string(ev.Char)
		s.explorerOpenMu.Unlock()

		dir := winsys.ExplorerFolderForHWND(ev.TargetHWND)
		if dir == "" {
			s.explorerOpenMu.Lock()
			if s.explorerOpenHWND == ev.TargetHWND {
				s.explorerOpenHWND = 0
				s.explorerOpenPending = false
				s.explorerPendingChars = ""
			}
			s.explorerOpenMu.Unlock()
			if w := s.shellWatcher.Load(); w != nil {
				w.MarkExplorerVirtual(ev.TargetHWND)
			}
			return
		}
		rc, hasRect := winsys.GetWindowBounds(ev.TargetHWND)
		mygo.RunOnMain(func() {
			s.showExplorerFilterOnMain(ev.TargetHWND, dir, rc, hasRect)
		})
	case winsys.ShellEventQuickSwitch:
		if _, ok := winsys.InspectFileDialog(ev.TargetHWND); !ok {
			return
		}
		if ev.Instant {
			// Ctrl+Shift+G: jump straight to the most recently active Explorer window.
			folders := winsys.ListExplorerFolders(s.LastExplorerHWND())
			if len(folders) > 0 {
				if err := winsys.NavigateFileDialog(ev.TargetHWND, folders[0].Path); err == nil {
					return
				}
			}
		}
		dlgInfo, ok := winsys.InspectFileDialog(ev.TargetHWND)
		if !ok {
			return
		}
		mygo.RunOnMain(func() {
			s.showQuickSwitchOnMain(dlgInfo)
		})
	case winsys.ShellEventDialogActive:
		syncedDir := ""
		if ev.AutoSyncDir != "" {
			curDir := winsys.FileDialogCurrentDir(ev.TargetHWND)
			if curDir == "" || !strings.EqualFold(filepath.Clean(curDir), filepath.Clean(ev.AutoSyncDir)) {
				if err := winsys.NavigateFileDialog(ev.TargetHWND, ev.AutoSyncDir); err == nil {
					syncedDir = ev.AutoSyncDir
				}
			}
		}
		dlgInfo, ok := winsys.InspectFileDialog(ev.TargetHWND)
		if !ok {
			return
		}
		mygo.RunOnMain(func() {
			s.showDialogDockOnMain(dlgInfo, syncedDir)
		})
	case winsys.ShellEventDialogMoved:
		if !s.dialogDockedActive.Load() || s.dialogDockedHWND.Load() != ev.TargetHWND {
			return
		}
		dlgInfo, ok := winsys.InspectFileDialog(ev.TargetHWND)
		if !ok {
			return
		}
		mygo.RunOnMain(func() {
			s.repositionDialogDockOnMain(dlgInfo)
		})
	case winsys.ShellEventDialogInactive:
		if !s.dialogDockedActive.Load() {
			return
		}
		mygo.RunOnMain(func() {
			if !s.dialogDockedActive.Load() {
				return
			}
			if ev.TargetHWND != 0 && s.dialogDockedHWND.Load() != ev.TargetHWND {
				return
			}
			if win := s.quickWindow.Load(); win != nil && !win.IsDestroyed() {
				s.hideQuickSearchOnMain(win)
			}
		})
	}
}

func (s *Services) showExplorerFilterOnMain(explorerHWND uintptr, dir string, rc winsys.WindowRect, hasRect bool) {
	win := s.quickWindow.Load()
	if win == nil || win.IsDestroyed() {
		s.explorerOpenMu.Lock()
		if s.explorerOpenHWND == explorerHWND {
			s.explorerOpenHWND = 0
			s.explorerOpenPending = false
			s.explorerPendingChars = ""
		}
		s.explorerOpenMu.Unlock()
		return
	}

	// Atomically verify this explorer-filter open was not canceled or superseded
	// by Alt+Space / Ctrl+G / Hide while ExplorerFolderForHWND was running.
	s.explorerOpenMu.Lock()
	if !s.explorerOpenPending || s.explorerOpenHWND != explorerHWND {
		s.explorerOpenMu.Unlock()
		return
	}
	initialChars := s.explorerPendingChars
	s.explorerPendingChars = ""
	s.explorerOpenPending = false
	s.dialogDockedActive.Store(false)
	s.dialogExpanded.Store(false)
	s.dialogDockedHWND.Store(0)
	s.quickAnchorActive = false

	sessionGen := s.quickSessionGen.Add(1)
	s.quickHideGen.Add(1)
	s.quickHiding.Store(false)
	s.quickResizeSeq = 0

	bounds, maxH := explorerFilterBounds(rc, hasRect, 540, quickDefaultHeight)
	s.quickAnchorActive = true
	s.quickAnchorX = bounds.X
	s.quickAnchorY = bounds.Y
	s.quickAnchorMaxH = maxH
	win.SetBounds(bounds)
	win.SetOpacity(1)
	s.quickShownAt.Store(time.Now().UnixMilli())
	s.activateQuickWindowOnMain(win, sessionGen, false)

	detailBytes, _ := json.Marshal(struct {
		Gen          uint64 `json:"gen"`
		CornerRadius int    `json:"cornerRadius"`
		Mode         string `json:"mode"`
		MaxHeight    int    `json:"maxHeight"`
		ExplorerHWND uint64 `json:"explorerHwnd"`
		Dir          string `json:"dir"`
		InitialChar  string `json:"initialChar"`
	}{
		Gen:          sessionGen,
		CornerRadius: int(win.CornerRadius()),
		Mode:         "explorer-filter",
		MaxHeight:    maxH,
		ExplorerHWND: uint64(explorerHWND),
		Dir:          dir,
		InitialChar:  initialChars,
	})
	script := fmt.Sprintf(`window.dispatchEvent(new CustomEvent('envdock:quick-open',{detail:%s}))`, string(detailBytes))
	s.enqueueQuickEval(win.Page(), script, "explorer filter open event")
	s.explorerOpenMu.Unlock()
}

func (s *Services) showQuickSwitchOnMain(dlg winsys.FileDialogInfo) {
	win := s.quickWindow.Load()
	if win == nil || win.IsDestroyed() {
		return
	}
	s.dialogDockedActive.Store(true)
	s.dialogExpanded.Store(true)
	s.dialogDockedHWND.Store(dlg.HWND)
	s.explorerOpenMu.Lock()
	s.explorerOpenHWND = 0
	s.explorerOpenPending = false
	s.explorerPendingChars = ""
	s.explorerOpenMu.Unlock()
	sessionGen := s.quickSessionGen.Add(1)
	s.quickHideGen.Add(1)
	s.quickHiding.Store(false)
	s.quickResizeSeq = 0

	rc := winsys.WindowRect{Left: dlg.RectLeft, Top: dlg.RectTop, Right: dlg.RectRight, Bottom: dlg.RectBottom}
	bounds, maxH := dialogExpandedBounds(rc, 620, 360)
	s.quickAnchorActive = true
	s.quickAnchorX = bounds.X
	s.quickAnchorY = bounds.Y
	s.quickAnchorMaxH = maxH
	win.SetBounds(bounds)
	win.SetOpacity(1)
	s.quickShownAt.Store(time.Now().UnixMilli())
	s.activateQuickWindowOnMain(win, sessionGen, true)

	detailBytes, _ := json.Marshal(struct {
		Gen          uint64                `json:"gen"`
		CornerRadius int                   `json:"cornerRadius"`
		Mode         string                `json:"mode"`
		MaxHeight    int                   `json:"maxHeight"`
		ActiveDialog winsys.FileDialogInfo `json:"activeDialog"`
	}{
		Gen:          sessionGen,
		CornerRadius: int(win.CornerRadius()),
		Mode:         "quick-switch",
		MaxHeight:    maxH,
		ActiveDialog: dlg,
	})
	script := fmt.Sprintf(`window.dispatchEvent(new CustomEvent('envdock:quick-open',{detail:%s}))`, string(detailBytes))
	s.enqueueQuickEval(win.Page(), script, "quick switch open event")
}

const dialogDockHeight = 46

func (s *Services) showDialogDockOnMain(dlg winsys.FileDialogInfo, autoSyncedDir string) {
	win := s.quickWindow.Load()
	if win == nil || win.IsDestroyed() {
		return
	}
	// Do not hijack if the user currently has quick-search actively focused for another mode.
	if win.IsVisible() && win.IsFocused() && !s.dialogDockedActive.Load() {
		return
	}
	s.explorerOpenMu.Lock()
	s.explorerOpenHWND = 0
	s.explorerOpenPending = false
	s.explorerPendingChars = ""
	s.explorerOpenMu.Unlock()

	s.dialogDockedActive.Store(true)
	s.dialogExpanded.Store(false)
	s.dialogDockedHWND.Store(dlg.HWND)
	s.quickAnchorActive = false
	sessionGen := s.quickSessionGen.Add(1)
	s.quickHideGen.Add(1)
	s.quickHiding.Store(false)
	s.quickResizeSeq = 0

	rc := winsys.WindowRect{Left: dlg.RectLeft, Top: dlg.RectTop, Right: dlg.RectRight, Bottom: dlg.RectBottom}
	bounds := dialogBottomDockBounds(rc, dialogDockHeight)
	win.SetBounds(bounds)
	win.SetOpacity(1)
	s.quickShownAt.Store(time.Now().UnixMilli())
	// Show without activating so keyboard focus stays in the Open/Save dialog filename box.
	win.ShowInactive()

	// Re-check dialog frame once after open animation/layout finishes so centering stays exact.
	go func(target uintptr, expectedGen uint64) {
		time.Sleep(140 * time.Millisecond)
		if !s.dialogDockedActive.Load() || s.dialogExpanded.Load() || s.dialogDockedHWND.Load() != target || s.quickSessionGen.Load() != expectedGen {
			return
		}
		if fresh, ok := winsys.InspectFileDialog(target); ok {
			mygo.RunOnMain(func() {
				if s.quickSessionGen.Load() == expectedGen && !s.dialogExpanded.Load() {
					s.repositionDialogDockOnMain(fresh)
				}
			})
		}
	}(dlg.HWND, sessionGen)

	detailBytes, _ := json.Marshal(struct {
		Gen           uint64                `json:"gen"`
		CornerRadius  int                   `json:"cornerRadius"`
		Mode          string                `json:"mode"`
		ActiveDialog  winsys.FileDialogInfo `json:"activeDialog"`
		AutoSyncedDir string                `json:"autoSyncedDir,omitempty"`
	}{
		Gen:           sessionGen,
		CornerRadius:  int(win.CornerRadius()),
		Mode:          "dialog-dock",
		ActiveDialog:  dlg,
		AutoSyncedDir: autoSyncedDir,
	})
	script := fmt.Sprintf(`window.dispatchEvent(new CustomEvent('envdock:quick-open',{detail:%s}))`, string(detailBytes))
	s.enqueueQuickEval(win.Page(), script, "dialog dock open event")
}

func (s *Services) repositionDialogDockOnMain(dlg winsys.FileDialogInfo) {
	if !s.dialogDockedActive.Load() || s.dialogExpanded.Load() || s.dialogDockedHWND.Load() != dlg.HWND {
		return
	}
	win := s.quickWindow.Load()
	if win == nil || win.IsDestroyed() || !win.IsVisible() || s.quickHiding.Load() {
		return
	}
	cur := win.Bounds()
	rc := winsys.WindowRect{Left: dlg.RectLeft, Top: dlg.RectTop, Right: dlg.RectRight, Bottom: dlg.RectBottom}
	bounds := dialogBottomDockBounds(rc, dialogDockHeight)
	if bounds == cur {
		return
	}
	win.SetBounds(bounds)
}

// dialogExpandedBounds computes a fixed, non-jumping anchor (X, Y) and maximum
// vertical budget maxH for the expanded quick-switch panel attached to a file
// dialog. When enough space exists below the dialog (>=340 logical px), the bar
// stays at the exact same Y as dialog-dock (bottom+4) and grows strictly downward;
// when the dialog sits near the bottom edge of the screen, the panel opens once
// cleanly over the dialog with full room for maxH so typing never shifts X or Y.
func dialogExpandedBounds(physRect winsys.WindowRect, desiredW, desiredH int) (mygo.Rectangle, int) {
	wa := activeDisplayWorkArea()
	var disp mygo.Display
	var mon winsys.MonitorPhysInfo
	hasMon := false
	if m, ok := winsys.MonitorInfoForRect(physRect); ok {
		mon = m
		if d, matched := matchDisplayForMonitor(m); matched && d.WorkArea.Width > 0 && d.WorkArea.Height > 0 {
			disp = d
			wa = d.WorkArea
			hasMon = true
		}
	}
	w := min(desiredW, max(420, wa.Width-32))
	maxAvailH := max(240, wa.Height-32)
	maxH := min(620, maxAvailH)

	x := wa.X + (wa.Width-w)/2
	y := wa.Y + max(24, min(wa.Height*15/100, wa.Height-16-maxH))
	if hasMon {
		scale := disp.ScaleFactor
		if scale <= 0 {
			scale = 1
		}
		left := disp.Bounds.X + int(math.Round(float64(physRect.Left-mon.MonitorRect.Left)/scale))
		top := disp.Bounds.Y + int(math.Round(float64(physRect.Top-mon.MonitorRect.Top)/scale))
		right := disp.Bounds.X + int(math.Round(float64(physRect.Right-mon.MonitorRect.Left)/scale))
		bottom := disp.Bounds.Y + int(math.Round(float64(physRect.Bottom-mon.MonitorRect.Top)/scale))

		x = (left+right)/2 - w/2
		dockY := bottom + 4
		spaceBelow := (wa.Y + wa.Height - 16) - dockY
		if spaceBelow >= 340 {
			y = dockY
			maxH = min(620, spaceBelow)
		} else {
			maxH = min(540, maxAvailH)
			y = top + 72
			if y+maxH > wa.Y+wa.Height-16 {
				y = wa.Y + wa.Height - 16 - maxH
			}
			if y < wa.Y+16 {
				y = wa.Y + 16
			}
		}
	}
	if x < wa.X+16 {
		x = wa.X + 16
	}
	if x+w > wa.X+wa.Width-16 {
		x = wa.X + wa.Width - 16 - w
	}
	if y < wa.Y+16 {
		y = wa.Y + 16
	}
	if y+maxH > wa.Y+wa.Height-16 {
		maxH = max(200, (wa.Y+wa.Height-16)-y)
	}
	h := min(max(68, desiredH), maxH)
	return mygo.Rectangle{X: x, Y: y, Width: w, Height: h}, maxH
}

func dialogBottomDockBounds(physRect winsys.WindowRect, desiredH int) mygo.Rectangle {
	wa := activeDisplayWorkArea()
	var disp mygo.Display
	var mon winsys.MonitorPhysInfo
	hasMon := false
	if m, ok := winsys.MonitorInfoForRect(physRect); ok {
		mon = m
		if d, matched := matchDisplayForMonitor(m); matched && d.WorkArea.Width > 0 && d.WorkArea.Height > 0 {
			disp = d
			wa = d.WorkArea
			hasMon = true
		}
	}
	h := min(desiredH, max(44, wa.Height-48))
	w := min(520, max(360, wa.Width-32))
	x := wa.X + (wa.Width-w)/2
	y := wa.Y + wa.Height - h - 12
	if hasMon {
		scale := disp.ScaleFactor
		if scale <= 0 {
			scale = 1
		}
		left := disp.Bounds.X + int(math.Round(float64(physRect.Left-mon.MonitorRect.Left)/scale))
		right := disp.Bounds.X + int(math.Round(float64(physRect.Right-mon.MonitorRect.Left)/scale))
		bottom := disp.Bounds.Y + int(math.Round(float64(physRect.Bottom-mon.MonitorRect.Top)/scale))
		dlgW := right - left
		if dlgW > 0 {
			w = min(520, max(360, min(dlgW-24, wa.Width-32)))
			if dlgW < 384 {
				w = max(360, min(dlgW, wa.Width-32))
			}
			x = left + (dlgW-w)/2
		}
		y = bottom + 4
		if y+h > wa.Y+wa.Height-8 {
			// Dialog is near the bottom edge of the screen: dock cleanly along bottom edge.
			y = max(wa.Y+16, wa.Y+wa.Height-h-8)
		}
	}
	if x < wa.X+12 {
		x = wa.X + 12
	}
	if x+w > wa.X+wa.Width-12 {
		x = wa.X + wa.Width - 12 - w
	}
	return mygo.Rectangle{X: x, Y: y, Width: w, Height: h}
}

func matchDisplayForMonitor(mon winsys.MonitorPhysInfo) (mygo.Display, bool) {
	displays := mygo.Screen.Displays()
	if len(displays) == 0 {
		return mygo.Screen.PrimaryDisplay(), false
	}
	if mon.IsPrimary {
		for _, d := range displays {
			if d.Primary {
				return d, true
			}
		}
		return mygo.Screen.PrimaryDisplay(), true
	}
	monW := float64(mon.MonitorRect.Right - mon.MonitorRect.Left)
	monH := float64(mon.MonitorRect.Bottom - mon.MonitorRect.Top)
	bestIdx := -1
	bestScore := math.MaxFloat64
	for i, d := range displays {
		if d.Primary {
			continue
		}
		sc := d.ScaleFactor
		if sc <= 0 {
			sc = 1
		}
		// Compare physical dimensions and side-of-primary sign to handle mixed-DPI
		// multi-monitor layouts without relying on mygo's internal origin scaling.
		dw := math.Abs(float64(d.Bounds.Width)*sc - monW)
		dh := math.Abs(float64(d.Bounds.Height)*sc - monH)
		sidePenalty := 0.0
		if (mon.MonitorRect.Left < 0) != (d.Bounds.X < 0) {
			sidePenalty += 5000
		}
		if (mon.MonitorRect.Top < 0) != (d.Bounds.Y < 0) {
			sidePenalty += 5000
		}
		// Small origin tie-breaker differentiates 3+ identical-resolution monitors
		// arranged on the same side of the primary display.
		ox := math.Abs(float64(d.Bounds.X)*sc - float64(mon.MonitorRect.Left))
		oy := math.Abs(float64(d.Bounds.Y)*sc - float64(mon.MonitorRect.Top))
		score := dw + dh + sidePenalty + (ox+oy)*0.01
		if score < bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	if bestIdx >= 0 {
		return displays[bestIdx], true
	}
	return mygo.Screen.PrimaryDisplay(), false
}

// explorerFilterBounds computes a fixed lower-right anchor inside the target
// Explorer/file-manager window with guaranteed room for maxH so typing never
// pushes the search bar upward or sideways.
func explorerFilterBounds(physRect winsys.WindowRect, hasRect bool, desiredW, desiredH int) (mygo.Rectangle, int) {
	wa := activeDisplayWorkArea()
	var disp mygo.Display
	var mon winsys.MonitorPhysInfo
	hasMon := false
	if hasRect {
		if m, ok := winsys.MonitorInfoForRect(physRect); ok {
			mon = m
			if d, matched := matchDisplayForMonitor(m); matched && d.WorkArea.Width > 0 && d.WorkArea.Height > 0 {
				disp = d
				wa = d.WorkArea
				hasMon = true
			}
		}
	}
	w := min(desiredW, max(420, wa.Width-32))
	maxH := min(480, max(240, wa.Height-48))
	x := wa.X + (wa.Width-w)/2
	y := wa.Y + max(24, min(wa.Height*20/100, wa.Height-16-maxH))
	if hasRect && hasMon {
		scale := disp.ScaleFactor
		if scale <= 0 {
			scale = 1
		}
		top := disp.Bounds.Y + int(math.Round(float64(physRect.Top-mon.MonitorRect.Top)/scale))
		right := disp.Bounds.X + int(math.Round(float64(physRect.Right-mon.MonitorRect.Left)/scale))
		bottom := disp.Bounds.Y + int(math.Round(float64(physRect.Bottom-mon.MonitorRect.Top)/scale))

		x = right - w - 20
		winAvailH := bottom - top - 80
		if winAvailH >= 260 {
			maxH = min(maxH, winAvailH)
		}
		y = bottom - maxH - 20
		if y+maxH > wa.Y+wa.Height-16 {
			y = wa.Y + wa.Height - 16 - maxH
		}
		if y < wa.Y+16 {
			y = wa.Y + 16
		}
	}
	if x < wa.X+16 {
		x = wa.X + 16
	}
	if x+w > wa.X+wa.Width-16 {
		x = wa.X + wa.Width - 16 - w
	}
	if y+maxH > wa.Y+wa.Height-16 {
		maxH = max(200, (wa.Y+wa.Height-16)-y)
	}
	h := min(max(68, desiredH), maxH)
	return mygo.Rectangle{X: x, Y: y, Width: w, Height: h}, maxH
}

func dockedPopupBounds(physRect winsys.WindowRect, hasRect bool, desiredW, desiredH int, bottomRight bool) mygo.Rectangle {
	wa := activeDisplayWorkArea()
	var disp mygo.Display
	var mon winsys.MonitorPhysInfo
	hasMon := false
	if hasRect {
		if m, ok := winsys.MonitorInfoForRect(physRect); ok {
			mon = m
			if d, matched := matchDisplayForMonitor(m); matched && d.WorkArea.Width > 0 && d.WorkArea.Height > 0 {
				disp = d
				wa = d.WorkArea
				hasMon = true
			}
		}
	}

	w := min(desiredW, max(420, wa.Width-32))
	h := min(desiredH, max(68, wa.Height-48))

	x := wa.X + (wa.Width-w)/2
	y := wa.Y + max(44, wa.Height*15/100)
	if hasRect && hasMon {
		scale := disp.ScaleFactor
		if scale <= 0 {
			scale = 1
		}
		// Scale relative to the target monitor's own physical origin and offset
		// from disp.Bounds so mixed-DPI multi-monitor coordinates stay exact.
		left := disp.Bounds.X + int(math.Round(float64(physRect.Left-mon.MonitorRect.Left)/scale))
		top := disp.Bounds.Y + int(math.Round(float64(physRect.Top-mon.MonitorRect.Top)/scale))
		right := disp.Bounds.X + int(math.Round(float64(physRect.Right-mon.MonitorRect.Left)/scale))
		bottom := disp.Bounds.Y + int(math.Round(float64(physRect.Bottom-mon.MonitorRect.Top)/scale))
		if bottomRight {
			// Classic Explorer Find-as-you-type placement: lower-right inside Explorer.
			x = right - w - 20
			y = bottom - max(h, 300) - 24
		} else {
			// Quick Switch placement: centered horizontally over the Open/Save dialog.
			x = (left+right)/2 - w/2
			y = top + 72
		}
	}
	if x < wa.X+16 {
		x = wa.X + 16
	}
	if x+w > wa.X+wa.Width-16 {
		x = wa.X + wa.Width - 16 - w
	}
	if y < wa.Y+16 {
		y = wa.Y + 16
	}
	if y+h > wa.Y+wa.Height-16 {
		y = max(wa.Y+16, wa.Y+wa.Height-16-h)
	}
	return mygo.Rectangle{X: x, Y: y, Width: w, Height: h}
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

func (s *Services) ExpandDialogDock(width, height int, gen uint64) (int, bool) {
	maxH := 620
	applied := false
	mygo.RunOnMain(func() {
		win := s.quickWindow.Load()
		if win == nil || win.IsDestroyed() || !win.IsVisible() || s.quickHiding.Load() {
			return
		}
		if gen != 0 && gen != s.quickSessionGen.Load() {
			return
		}
		if width < 420 {
			width = 620
		}
		if height < 210 {
			height = 360
		}
		s.dialogExpanded.Store(true)
		s.quickResizeSeq = 0
		dlgHwnd := s.dialogDockedHWND.Load()
		if dlgHwnd != 0 {
			if dlg, ok := winsys.InspectFileDialog(dlgHwnd); ok {
				rc := winsys.WindowRect{Left: dlg.RectLeft, Top: dlg.RectTop, Right: dlg.RectRight, Bottom: dlg.RectBottom}
				bounds, budget := dialogExpandedBounds(rc, width, height)
				s.quickAnchorActive = true
				s.quickAnchorX = bounds.X
				s.quickAnchorY = bounds.Y
				s.quickAnchorMaxH = budget
				maxH = budget
				win.SetBounds(bounds)
				s.quickShownAt.Store(time.Now().UnixMilli())
				winsys.ForceForegroundWindow(win.NativeHandle())
				win.Focus()
				applied = true
				return
			}
		}
		cur := win.Bounds()
		disp := mygo.Screen.DisplayMatching(cur)
		wa := disp.WorkArea
		if wa.Width <= 0 || wa.Height <= 0 {
			wa = activeDisplayWorkArea()
		}
		w := min(width, max(420, wa.Width-32))
		maxH = min(540, max(240, wa.Height-48))
		x := cur.X + (cur.Width-w)/2
		if x < wa.X+16 {
			x = wa.X + 16
		}
		if x+w > wa.X+wa.Width-16 {
			x = wa.X + wa.Width - 16 - w
		}
		y := cur.Y
		if y+maxH > wa.Y+wa.Height-16 {
			y = max(wa.Y+16, wa.Y+wa.Height-16-maxH)
		}
		s.quickAnchorActive = true
		s.quickAnchorX = x
		s.quickAnchorY = y
		s.quickAnchorMaxH = maxH
		win.SetBounds(mygo.Rectangle{X: x, Y: y, Width: w, Height: min(height, maxH)})
		s.quickShownAt.Store(time.Now().UnixMilli())
		winsys.ForceForegroundWindow(win.NativeHandle())
		win.Focus()
		applied = true
	})
	return maxH, applied
}

func (s *Services) CollapseDialogDock(gen uint64) bool {
	collapsed := false
	mygo.RunOnMain(func() {
		if gen != 0 && gen != s.quickSessionGen.Load() {
			return
		}
		win := s.quickWindow.Load()
		if win == nil || win.IsDestroyed() {
			return
		}
		dlgHwnd := s.dialogDockedHWND.Load()
		if dlgHwnd != 0 {
			if dlg, ok := winsys.InspectFileDialog(dlgHwnd); ok {
				s.showDialogDockOnMain(dlg, "")
				winsys.ForceForegroundWindow(dlgHwnd)
				collapsed = true
				return
			}
		}
		if win.IsVisible() && !s.quickHiding.Load() {
			s.hideQuickSearchOnMain(win)
		}
	})
	return collapsed
}

func (s *Services) RestoreDialogDockAfterNavigate(dlgHwnd uintptr) {
	if dlgHwnd == 0 {
		return
	}
	dlg, ok := winsys.InspectFileDialog(dlgHwnd)
	if !ok {
		return
	}
	mygo.RunOnMain(func() {
		if winsys.ForegroundWindow() != dlgHwnd {
			return
		}
		if s.dialogDockedActive.Load() && !s.dialogExpanded.Load() && s.dialogDockedHWND.Load() == dlgHwnd {
			s.repositionDialogDockOnMain(dlg)
			return
		}
		s.showDialogDockOnMain(dlg, "")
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
		// Never let async compact-mode resizes inflate the passive bottom dialog-dock bar.
		if s.dialogDockedActive.Load() && !s.dialogExpanded.Load() {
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
		h := min(max(44, height), maxH)

		if s.quickAnchorActive {
			if s.quickAnchorMaxH > 0 {
				h = min(h, s.quickAnchorMaxH)
			}
			x := s.quickAnchorX
			if w != cur.Width {
				centerX := cur.X + cur.Width/2
				x = centerX - w/2
			}
			if x < wa.X+16 {
				x = wa.X + 16
			}
			if x+w > wa.X+wa.Width-16 {
				x = wa.X + wa.Width - 16 - w
			}
			y := s.quickAnchorY
			if y < wa.Y+16 {
				y = wa.Y + 16
			}
			if y+h > wa.Y+wa.Height-16 {
				h = max(68, (wa.Y+wa.Height-16)-y)
			}
			next := mygo.Rectangle{X: x, Y: y, Width: w, Height: h}
			if next != cur {
				win.SetBounds(next)
			}
			applied = true
			return
		}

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
		next := mygo.Rectangle{X: x, Y: y, Width: w, Height: h}
		if next != cur {
			win.SetBounds(next)
		}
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

func (s *Services) NotifyUpdateAvailable(version string) {
	win := s.window.Load()
	if win == nil || win.IsDestroyed() {
		return
	}
	payload, err := json.Marshal(struct {
		Version string `json:"version"`
	}{Version: version})
	if err != nil {
		return
	}
	script := fmt.Sprintf(`window.dispatchEvent(new CustomEvent('envdock:update-available',{detail:%s}))`, string(payload))
	evalAsync(win.Page(), script, "update available event")
}

func (s *Services) NotifyFavoritesSynced(added int) {
	win := s.window.Load()
	if win == nil || win.IsDestroyed() || added <= 0 {
		return
	}
	payload, err := json.Marshal(struct {
		Added int `json:"added"`
	}{Added: added})
	if err != nil {
		return
	}
	script := fmt.Sprintf(`window.dispatchEvent(new CustomEvent('envdock:favorites-synced',{detail:%s}))`, string(payload))
	evalAsync(win.Page(), script, "favorites synced event")
}

func (s *Services) QuitApp() {
	mygo.RunOnMain(func() {
		mygo.App.Quit()
	})
}

// MarkQuickDragPending pauses blur-auto-hide while keeping the quick search
// window visible and foreground long enough to hand activation to the drag broker.
func (s *Services) MarkQuickDragPending() {
	s.quickDragging.Store(true)
}

// BeginQuickDrag truly hides the quick search window once the drag broker owns
// foreground focus, releasing WebView2 capture and exposing the drop target.
func (s *Services) BeginQuickDrag() {
	s.quickDragging.Store(true)
	mygo.RunOnMain(func() {
		winsys.ReleaseMouseCapture()
		win := s.quickWindow.Load()
		if win == nil || win.IsDestroyed() || !win.IsVisible() {
			return
		}
		win.Hide()
	})
}

// EndQuickDrag finishes a native file drag session. When dropped into a target
// window, the quick search bar resets cleanly in hidden state; when cancelled,
// it restores to the foreground so the user can keep picking results.
func (s *Services) EndQuickDrag(dropped bool) {
	s.quickDragging.Store(false)
	mygo.RunOnMain(func() {
		win := s.quickWindow.Load()
		if win == nil || win.IsDestroyed() {
			return
		}
		if dropped {
			sessionGen := s.quickSessionGen.Load()
			if page := win.Page(); page != nil {
				script := fmt.Sprintf(`window.dispatchEvent(new CustomEvent('envdock:quick-hide',{detail:{gen:%d}}))`, sessionGen)
				evalAsync(page, script, "quick hide after drag")
			}
			win.SetOpacity(1)
			return
		}
		if !s.quickHiding.Load() {
			s.quickShownAt.Store(time.Now().UnixMilli())
			win.SetOpacity(1)
			s.activateQuickWindowOnMain(win, s.quickSessionGen.Load(), s.dialogDockedActive.Load())
		}
	})
}
