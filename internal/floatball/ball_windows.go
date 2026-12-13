//go:build windows

package floatball

import (
	"image"
	"sync"

	"time"
	"unsafe"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/winapi"
)

const (
	gwlExStyleFB = -20
	wsExLayered  = 0x00080000
	lwaAlpha     = 0x00000002
	qunsBusy     = 2
	qunsD3DFull  = 3
)

// IsElevatedAdmin reports whether SnipGlyph is running elevated (Windows UIPI blocks drag-drop from non-admin Explorer).
func IsElevatedAdmin() bool {
	r, _, _ := winapi.IsUserAnAdmin.Call()
	return r != 0
}

// IsFullscreenAppActive reports whether a fullscreen D3D game or presentation app is active.
func IsFullscreenAppActive() bool {
	var state uint32
	hr, _, _ := winapi.SHQueryUserNotificationState.Call(uintptr(unsafe.Pointer(&state)))
	return int32(hr) >= 0 && (state == qunsBusy || state == qunsD3DFull)
}

// Callbacks binds Floating Ball button clicks, drag-and-drop pinning, and config updates.
type Callbacks struct {
	OnAction       func(actionID string)
	OnDropFiles    func(paths []string)
	OnConfigChange func(cfg Config)
	OnToast        func(msg string)
}

type fbHit struct {
	id    string
	label string
	rect  gfx.Rect
}

func actionIconAndTip(id, fallbackLbl string) (icons.ID, string) {
	switch id {
	case "capture":
		return icons.Camera, i18n.Tr("区域截图")
	case "pin":
		return icons.Pin, i18n.Tr("贴图剪贴板")
	case "longshot":
		return icons.LongShot, i18n.Tr("滚动长截图")
	case "record":
		return icons.RecordVideo, i18n.Tr("区域录屏 / GIF")
	case "ocr":
		return icons.OCR, i18n.Tr("屏幕文字识别")
	case "translate":
		return icons.Translate, i18n.Tr("截图翻译")
	case "stitch":
		return icons.Stitch, i18n.Tr("拼图工作台")
	case "workspace":
		return icons.PanelLeft, i18n.Tr("打开主工作台")
	default:
		return icons.Sparkles, fallbackLbl
	}
}

// Controller manages the live desktop Floating Ball / Toolbar GPU window.
type Controller struct {
	mu             sync.Mutex
	cfg            Config
	cb             Callbacks
	win            *host.Window
	shown          bool
	monitorRunning bool
	expanded       bool
	hovered        bool
	idleFaded      bool
	tucked         bool
	autoHidden     bool
	tuckEdge       int // -1 left, 0 none, +1 right
	capturing      bool
	dragging       bool
	dragMoved      bool
	pressedID      string
	dragStartX     int
	dragStartY     int
	winStartX      int
	winStartY      int
	lastLeaveAt    time.Time
	hits           []fbHit
	hot            string
	stopCh         chan struct{}
}

// NewController constructs a Floating Ball controller (call Show/ApplyConfig to start).
func NewController(cfg Config, cb Callbacks) *Controller {
	return &Controller{
		cfg:    cfg,
		cb:     cb,
		stopCh: make(chan struct{}),
	}
}

// ApplyConfig updates settings live and shows/hides/resizes the floating ball accordingly.
func (c *Controller) ApplyConfig(cfg Config) {
	c.mu.Lock()
	c.cfg = cfg
	shouldShow := cfg.ShouldShowToday(time.Now()) && (!cfg.HideDuringCapture || !c.capturing)
	c.mu.Unlock()
	if shouldShow {
		_ = c.Show()
	} else {
		c.Hide()
	}
}

// SetCaptureActive temporarily hides the floating ball while a capture overlay is open.
func (c *Controller) SetCaptureActive(active bool) {
	c.mu.Lock()
	c.capturing = active
	hide := c.cfg.HideDuringCapture && active
	shouldShow := c.cfg.ShouldShowToday(time.Now()) && !hide
	c.mu.Unlock()
	if hide {
		c.Hide()
	} else if shouldShow {
		_ = c.Show()
	}
}

func (c *Controller) Show() error {
	var showErr error
	host.Do(func() { showErr = c.showOnUI() })
	return showErr
}

func scalePx(dip, dpi int) int {
	if dpi <= 0 {
		dpi = 96
	}
	return int(float32(dip)*float32(dpi)/96.0 + 0.5)
}

func (c *Controller) desiredSize(cfg Config, expanded bool) (int, int) {
	if !expanded && cfg.Mode == ModeBall {
		return 44, 44
	}
	primary, more := cfg.VisibleButtons()
	n := max(1, len(primary))
	w := 24 + n*36 + 8 // Grip (20) + primary icons (34+2) + padding
	if len(more) > 0 {
		w += 32 // More (...) button
	}
	return w, 44
}

func (c *Controller) showOnUI() error {
	c.mu.Lock()
	existing := c.win
	cfg := c.cfg
	tuckEdge := c.tuckEdge
	c.mu.Unlock()

	if existing != nil && !existing.Closed() {
		exp := cfg.Mode == ModeToolbar
		wDIP, hDIP := c.desiredSize(cfg, exp)
		dpi := existing.DPI()
		wPx, hPx := scalePx(wDIP, dpi), scalePx(hDIP, dpi)
		b := existing.BoundsPx()
		nx := b.Min.X
		if tuckEdge == 1 {
			nx = b.Max.X - wPx
		}
		c.mu.Lock()
		c.shown = true
		c.expanded = exp
		c.tucked = false
		c.idleFaded = false
		c.autoHidden = false
		c.lastLeaveAt = time.Now()
		c.ensureMonitorLocked()
		c.mu.Unlock()
		winapi.SetLayeredWindowAttributes.
			Call(existing.HWND(), 0, 255, lwaAlpha)
		existing.SetBoundsPx(nx, b.Min.Y, wPx, hPx)
		existing.FadeShow(false, theme.Current().ReducedMotion)
		existing.Invalidate()
		return nil
	}

	th := theme.Current()
	mon := capture.MonitorUnderCursorRect()
	wa := image.Rect(mon.Left, mon.Top, mon.Right, mon.Bottom)
	wDIP, hDIP := c.desiredSize(cfg, cfg.Mode == ModeToolbar)

	win, err := host.NewWindow(host.WindowConfig{
		Title:       "SnipGlyph Floating Ball",
		WidthDIP:    wDIP,
		HeightDIP:   hDIP,
		Frameless:   true,
		PopupStyle:  true,
		ToolWindow:  true,
		OwnedHidden: true,
		TopMost:     true,
		NoActivate:  true,
		Backdrop:    host.BackdropAcrylic,
		Dark:        th.Dark,
		Round:       host.RoundDefault,
		OnDropFiles: func(paths []string) { c.HandleDroppedFiles(paths) },
		OnRender:    c.render,
		OnEvent:     c.handleEvent,
	})
	if err != nil {
		return err
	}
	x, y := cfg.X, cfg.Y
	dpi := win.DPI()
	if x >= 0 {
		if targetWA, targetDPI := host.WorkAreaForPoint(image.Pt(x, y)); !targetWA.Empty() {
			wa = targetWA
			if targetDPI >= 72 {
				dpi = targetDPI
			}
		}
	}
	wPx, hPx := scalePx(wDIP, dpi), scalePx(hDIP, dpi)
	if x < 0 {
		x = wa.Max.X - wPx - 12
	}
	x, y, edge := ClampPositionToScreen(x, y, wPx, hPx, wa)

	hwnd := win.HWND()
	host.SetExcludedFromCapture(hwnd, true)
	idx := gwlExStyleFB
	ex, _, _ := winapi.GetWindowLongPtrW.Call(hwnd, uintptr(idx))
	winapi.SetWindowLongPtrW.
		Call(hwnd, uintptr(idx), ex|wsExLayered)
	winapi.SetLayeredWindowAttributes.
		Call(hwnd, 0, 255, lwaAlpha)

	c.mu.Lock()
	c.win = win
	c.shown = true
	c.tuckEdge = edge
	c.expanded = cfg.Mode == ModeToolbar
	c.tucked = false
	c.idleFaded = false
	c.autoHidden = false
	c.lastLeaveAt = time.Now()
	c.ensureMonitorLocked()
	c.mu.Unlock()

	win.SetBoundsPx(x, y, wPx, hPx)
	win.FadeShow(false, th.ReducedMotion)
	return nil
}

func (c *Controller) Hide() {
	widget.HidePopupTooltip()
	c.mu.Lock()
	c.shown = false
	c.autoHidden = false
	c.mu.Unlock()
	host.Post(func() {
		c.mu.Lock()
		w := c.win
		stillHidden := !c.shown
		c.mu.Unlock()
		if stillHidden && w != nil && !w.Closed() {
			w.FadeHide(theme.Current().ReducedMotion)
		}
	})
}

func (c *Controller) Close() {
	widget.HidePopupTooltip()
	c.mu.Lock()
	c.shown = false
	c.autoHidden = false
	c.mu.Unlock()
	select {
	case <-c.stopCh:
	default:
		close(c.stopCh)
	}
	host.Do(func() {
		c.mu.Lock()
		w := c.win
		c.win = nil
		c.mu.Unlock()
		if w != nil && !w.Closed() {
			w.Close()
		}
	})
}

func (c *Controller) ensureMonitorLocked() {
	if c.monitorRunning {
		return
	}
	select {
	case <-c.stopCh:
		return
	default:
	}
	c.monitorRunning = true
	go c.idleMonitorLoop()
}

func (c *Controller) idleMonitorLoop() {
	ticker := time.NewTicker(600 * time.Millisecond)
	defer func() {
		ticker.Stop()
		c.mu.Lock()
		c.monitorRunning = false
		c.mu.Unlock()
	}()
	for {
		select {
		case <-c.stopCh:
			return
		case <-ticker.C:
			c.mu.Lock()
			w := c.win
			shown := c.shown
			autoHid := c.autoHidden
			if w == nil || (!shown && !autoHid) {
				c.monitorRunning = false
				c.mu.Unlock()
				return
			}
			cfg := c.cfg
			hov := c.hovered
			dragging := c.dragging
			capturing := c.capturing
			lastLeave := c.lastLeaveAt
			faded := c.idleFaded
			edge := c.tuckEdge
			c.mu.Unlock()

			if !cfg.Enabled || dragging || capturing {
				continue
			}

			// Fullscreen auto-hide WITH automatic recovery when fullscreen ends!
			fsActive := cfg.HideInFullscreen && IsFullscreenAppActive()
			if fsActive && !autoHid {
				c.mu.Lock()
				c.autoHidden = true
				c.mu.Unlock()
				host.Post(func() {
					c.mu.Lock()
					curW := c.win
					stillAuto := c.autoHidden
					c.mu.Unlock()
					if stillAuto && curW != nil && !curW.Closed() {
						curW.Hide()
					}
				})
				continue
			}
			if !fsActive && autoHid {
				c.mu.Lock()
				c.autoHidden = false
				shouldShow := c.shown && cfg.ShouldShowToday(time.Now()) && !c.capturing
				c.mu.Unlock()
				if shouldShow {
					host.Post(func() {
						c.mu.Lock()
						curW := c.win
						okShow := c.shown && !c.autoHidden && !c.capturing
						c.mu.Unlock()
						if okShow && curW != nil && !curW.Closed() {
							curW.Show(false)
						}
					})
				}
				continue
			}

			delay := time.Duration(max(1, cfg.IdleDelaySec)) * time.Second
			if !hov && !faded && time.Since(lastLeave) >= delay {
				op := max(0.25, min(1.0, cfg.IdleOpacity))
				host.Post(func() {
					c.mu.Lock()
					curW := c.win
					if curW == nil || curW.Closed() || !c.shown || c.hovered || c.dragging || c.idleFaded {
						c.mu.Unlock()
						return
					}
					c.idleFaded = true
					collapse := cfg.Mode == ModeBall && c.expanded
					if collapse {
						c.expanded = false
					}
					doTuck := cfg.EdgeTuck && edge != 0
					c.tucked = doTuck
					c.mu.Unlock()
					winapi.SetLayeredWindowAttributes.
						Call(curW.HWND(), 0, uintptr(byte(op*255)), lwaAlpha)
					b := curW.BoundsPx()
					dpi := curW.DPI()
					wa, _ := host.WorkAreaForWindow(curW.HWND())
					if doTuck {
						tabW := scalePx(12, dpi)
						szH := scalePx(44, dpi)
						nx := b.Min.X
						if edge == 1 {
							nx = wa.Max.X - tabW
						} else if edge == -1 {
							nx = wa.Min.X
						}
						curW.SetBoundsPx(nx, b.Min.Y, tabW, szH)
					} else if collapse {
						sz := scalePx(44, dpi)
						nx := b.Min.X
						if edge == 1 {
							nx = b.Max.X - sz
						}
						curW.SetBoundsPx(nx, b.Min.Y, sz, sz)
					}
					curW.Invalidate()
				})
			}
		}
	}
}

func (c *Controller) handleEvent(ev host.Event) {
	switch ev.Kind {
	case host.EventMouseMove:
		c.mu.Lock()
		w := c.win
		if c.dragging && w != nil {
			cur := host.CursorPos()
			dx, dy := cur.X-c.dragStartX, cur.Y-c.dragStartY
			if dx > 4 || dx < -4 || dy > 4 || dy < -4 {
				c.dragMoved = true
				widget.HidePopupTooltip()
			}
			nx, ny := c.winStartX+dx, c.winStartY+dy
			c.mu.Unlock()
			if dx > 4 || dx < -4 || dy > 4 || dy < -4 {
				b := w.BoundsPx()
				w.SetBoundsPx(nx, ny, b.Dx(), b.Dy())
				w.SetCursor(host.CursorSizeAll)
			}
			return
		}
		wasHov := c.hovered
		wasTucked := c.tucked
		c.hovered = true
		c.idleFaded = false
		c.tucked = false
		cfg := c.cfg
		expandNow := (!wasHov || wasTucked) && w != nil && (cfg.Mode == ModeBall && !c.expanded || wasTucked)
		if cfg.Mode == ModeBall {
			c.expanded = true
		}
		tuckEdge := c.tuckEdge
		old := c.hot
		c.hot = ""
		var hotHit fbHit
		for _, h := range c.hits {
			if h.rect.Contains(ev.X, ev.Y) {
				c.hot = h.id
				hotHit = h
				break
			}
		}
		hotChanged := c.hot != old
		c.mu.Unlock()

		if (!wasHov || wasTucked) && w != nil {
			winapi.SetLayeredWindowAttributes.
				Call(w.HWND(), 0, 255, lwaAlpha)
			if expandNow {
				nwDIP, nhDIP := c.desiredSize(cfg, true)
				dpi := w.DPI()
				nw, nh := scalePx(nwDIP, dpi), scalePx(nhDIP, dpi)
				b := w.BoundsPx()
				wa, _ := host.WorkAreaForWindow(w.HWND())
				nx := b.Min.X
				if tuckEdge == 1 {
					nx = wa.Max.X - nw
				} else if tuckEdge == -1 {
					nx = wa.Min.X
				}
				w.SetBoundsPx(nx, b.Min.Y, nw, nh)
			}
		}
		if w != nil {
			if c.hot == "grip" {
				w.SetCursor(host.CursorSizeAll)
			} else if c.hot != "" {
				w.SetCursor(host.CursorHand)
			} else {
				w.SetCursor(host.CursorArrow)
			}
			if hotChanged {
				if hotHit.label != "" {
					wb := w.BoundsPx()
					sc := float32(w.DPI()) / 96.0
					anchor := image.Rect(
						wb.Min.X+int(hotHit.rect.X*sc),
						wb.Min.Y+int(hotHit.rect.Y*sc),
						wb.Min.X+int(hotHit.rect.Right()*sc),
						wb.Min.Y+int(hotHit.rect.Bottom()*sc),
					)
					widget.ShowPopupTooltip(anchor, hotHit.label, "")
				} else {
					widget.HidePopupTooltip()
				}
			}
		}
		if (hotChanged || !wasHov || wasTucked) && w != nil {
			w.Invalidate()
		}

	case host.EventMouseLeave:
		widget.HidePopupTooltip()
		c.mu.Lock()
		if c.dragging {
			c.mu.Unlock()
			return
		}
		c.hovered = false
		c.hot = ""
		c.lastLeaveAt = time.Now()
		w := c.win
		c.mu.Unlock()
		if w != nil {
			w.Invalidate()
		}

	case host.EventMouseDown:
		widget.HidePopupTooltip()
		if ev.Button == host.ButtonRight {
			c.showContextMenu(ev.X, ev.Y)
			return
		}
		if ev.Button != host.ButtonLeft {
			return
		}
		c.mu.Lock()
		c.pressedID = ""
		for _, h := range c.hits {
			if h.rect.Contains(ev.X, ev.Y) {
				c.pressedID = h.id
				break
			}
		}
		w := c.win
		if w != nil {
			cur := host.CursorPos()
			b := w.BoundsPx()
			c.dragging = true
			c.dragMoved = false
			c.dragStartX, c.dragStartY = cur.X, cur.Y
			c.winStartX, c.winStartY = b.Min.X, b.Min.Y
			w.SetCapture()
		}
		c.mu.Unlock()

	case host.EventMouseUp:
		if ev.Button != host.ButtonLeft {
			return
		}
		c.mu.Lock()
		wasDrag := c.dragging
		moved := c.dragMoved
		pid := c.pressedID
		c.dragging = false
		c.dragMoved = false
		c.pressedID = ""
		w := c.win
		c.mu.Unlock()
		if w != nil {
			w.ReleaseCapture()
		}
		if !wasDrag {
			return
		}
		if moved && w != nil {
			b := w.BoundsPx()
			wa, _ := host.WorkAreaForWindow(w.HWND())
			x, y, edge := ClampPositionToScreen(b.Min.X, b.Min.Y, b.Dx(), b.Dy(), wa)
			w.SetBoundsPx(x, y, b.Dx(), b.Dy())
			c.mu.Lock()
			c.tuckEdge = edge
			c.cfg.X = x
			c.cfg.Y = y
			nc := c.cfg
			c.mu.Unlock()
			if c.cb.OnConfigChange != nil {
				c.cb.OnConfigChange(nc)
			}
			return
		}
		// Clean click (not dragged): dispatch hovered button or default capture!
		if pid == "grip" {
			return
		}
		if pid == "more" {
			c.showMoreToolsMenu(ev.X, ev.Y)
			return
		}
		if pid != "" {
			if c.cb.OnAction != nil {
				c.cb.OnAction(pid)
			}
			return
		}
		if c.cb.OnAction != nil {
			c.cb.OnAction("capture")
		}
	}
}

func (c *Controller) showMoreToolsMenu(xDIP, yDIP float32) {
	c.mu.Lock()
	cfg := c.cfg
	w := c.win
	c.mu.Unlock()
	if w == nil {
		return
	}
	_, more := cfg.VisibleButtons()
	if len(more) == 0 {
		return
	}
	var items []widget.MenuItem
	for _, btn := range more {
		id := btn.ID
		ic, tip := actionIconAndTip(id, btn.Label)
		items = append(items, widget.MenuItem{
			Text: tip,
			Icon: ic,
			OnClick: func() {
				if c.cb.OnAction != nil {
					c.cb.OnAction(id)
				}
			},
		})
	}
	b := w.BoundsPx()
	sc := float32(w.DPI()) / 96.0
	_ = widget.ShowCaptureExcludedPopupMenu(image.Pt(b.Min.X+int(xDIP*sc), b.Min.Y+int(yDIP*sc)), items, nil)
}

func (c *Controller) showContextMenu(xDIP, yDIP float32) {
	c.mu.Lock()
	cfg := c.cfg
	w := c.win
	c.mu.Unlock()
	if w == nil {
		return
	}
	modeLbl := i18n.Tr("切换为常驻工具栏模式")
	if cfg.Mode == ModeToolbar {
		modeLbl = i18n.Tr("切换为自动收缩悬浮球模式")
	}
	curDrop := cfg.EffectiveDropAction()
	setDrop := func(act string) func() {
		return func() {
			c.mu.Lock()
			c.cfg.DropAction = act
			nc := c.cfg
			c.mu.Unlock()
			if c.cb.OnConfigChange != nil {
				c.cb.OnConfigChange(nc)
			}
			if c.cb.OnToast != nil {
				c.cb.OnToast(i18n.Tr("拖放默认动作: ") + DropActionLabel(act))
			}
		}
	}
	dropSub := []widget.MenuItem{
		{Text: DropActionLabel(DropActionPin), Icon: icons.Pin, Checked: curDrop == DropActionPin, OnClick: setDrop(DropActionPin)},
		{Text: DropActionLabel(DropActionEditor), Icon: icons.ImageEditor, Checked: curDrop == DropActionEditor, OnClick: setDrop(DropActionEditor)},
		{Text: DropActionLabel(DropActionStitch), Icon: icons.Stitch, Checked: curDrop == DropActionStitch, OnClick: setDrop(DropActionStitch)},
		{Text: DropActionLabel(DropActionCompress), Icon: icons.Compress, Checked: curDrop == DropActionCompress, OnClick: setDrop(DropActionCompress)},
	}
	items := []widget.MenuItem{
		{Text: i18n.Tr("演示白板"), Icon: icons.Pencil, OnClick: func() {
			if c.cb.OnAction != nil {
				c.cb.OnAction("whiteboard")
			}
		}},
		{Text: i18n.Tr("拖放文件动作") + " (" + DropActionLabel(curDrop) + ")", Icon: icons.File, Submenu: dropSub},
		{Separator: true},
		{Text: modeLbl, Icon: icons.PanelLeft, OnClick: func() {
			c.mu.Lock()
			if c.cfg.Mode == ModeBall {
				c.cfg.Mode = ModeToolbar
			} else {
				c.cfg.Mode = ModeBall
			}
			nc := c.cfg
			c.mu.Unlock()
			c.ApplyConfig(nc)
			if c.cb.OnConfigChange != nil {
				c.cb.OnConfigChange(nc)
			}
		}},
		{Separator: true},
		{Text: i18n.Tr("今日不再显示 (次日自动恢复)"), Icon: icons.EyeOff, OnClick: func() {
			c.mu.Lock()
			c.cfg.HideUntilDate = time.Now().Format("2006-01-02")
			nc := c.cfg
			c.mu.Unlock()
			c.Hide()
			if c.cb.OnConfigChange != nil {
				c.cb.OnConfigChange(nc)
			}
		}},
		{Text: i18n.Tr("关闭悬浮球"), Icon: icons.Close, Danger: true, OnClick: func() {
			c.mu.Lock()
			c.cfg.PermanentlyClosed = true
			c.cfg.Enabled = false
			nc := c.cfg
			c.mu.Unlock()
			c.Hide()
			if c.cb.OnConfigChange != nil {
				c.cb.OnConfigChange(nc)
			}
		}},
	}
	if IsElevatedAdmin() {
		items = append([]widget.MenuItem{{Text: i18n.Tr("提示: 管理员模式下无法接收文件拖放 (UIPI)"), Disabled: true}, {Separator: true}}, items...)
	}
	b := w.BoundsPx()
	sc := float32(w.DPI()) / 96.0
	_ = widget.ShowCaptureExcludedPopupMenu(image.Pt(b.Min.X+int(xDIP*sc), b.Min.Y+int(yDIP*sc)), items, nil)
}

func (c *Controller) render(cv *gfx.Canvas, _ time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	w, h := cv.Width(), cv.Height()

	c.mu.Lock()
	cfg := c.cfg
	expanded := c.expanded || cfg.Mode == ModeToolbar
	tucked := c.tucked
	edge := c.tuckEdge
	hot := c.hot
	c.hits = c.hits[:0]

	if tucked {
		c.mu.Unlock()
		cv.FillRoundedRect(gfx.Rect{W: w, H: h}, 6, pal.Accent)
		chev := icons.ChevronLeft
		if edge == -1 {
			chev = icons.ChevronRight
		}
		icons.Draw(cv, chev, gfx.Rect{X: (w - 10) * 0.5, Y: (h - 10) * 0.5, W: 10, H: 10}, pal.OnAccent)
		return false
	}

	cv.DrawFluentSurface(gfx.Rect{W: w, H: h}, 10, pal.Flyout, pal.StrokeStrong, pal.Bevel, th.Dark)

	if !expanded {
		// Sleek collapsed 44x44 capsule with crisp camera/capture brand icon
		c.hits = append(c.hits, fbHit{id: "capture", label: i18n.Tr("区域截图 (拖拽移动 · 右键菜单)"), rect: gfx.Rect{W: w, H: h}})
		c.mu.Unlock()
		cv.FillCircle(w*0.5, h*0.5, 15, pal.Accent)
		icons.Draw(cv, icons.Camera, gfx.Rect{X: (w - 17) * 0.5, Y: (h - 17) * 0.5, W: 17, H: 17}, pal.OnAccent)
		return false
	}

	// Leading Drag Grip (⋮⋮)
	gripR := gfx.Rect{X: 4, Y: 6, W: 16, H: h - 12}
	c.hits = append(c.hits, fbHit{id: "grip", label: i18n.Tr("拖拽移动悬浮栏 (右键菜单)"), rect: gripR})
	icons.Draw(cv, icons.GripDots, gfx.Rect{X: 5, Y: (h - 14) * 0.5, W: 14, H: 14}, pal.Ink3)
	cv.Line(22.5, 11, 22.5, h-11, pal.Stroke, 1, false)

	primary, more := cfg.VisibleButtons()
	x := float32(26)
	for _, btn := range primary {
		ic, tip := actionIconAndTip(btn.ID, btn.Label)
		r := gfx.Rect{X: x, Y: 5, W: 34, H: h - 10}
		c.hits = append(c.hits, fbHit{id: btn.ID, label: tip, rect: r})
		if hot == btn.ID {
			cv.FillRoundedRect(r, 6, pal.HoverStrong)
		}
		fg := pal.Ink
		if btn.ID == "capture" {
			fg = pal.Accent
		}
		icons.Draw(cv, ic, gfx.Rect{X: r.X + (r.W-17)*0.5, Y: r.Y + (r.H-17)*0.5, W: 17, H: 17}, fg)
		x += 36
	}
	if len(more) > 0 {
		cv.Line(x+1.5, 11, x+1.5, h-11, pal.Stroke, 1, false)
		x += 5
		mr := gfx.Rect{X: x, Y: 5, W: 28, H: h - 10}
		c.hits = append(c.hits, fbHit{id: "more", label: i18n.Tr("更多工具"), rect: mr})
		if hot == "more" {
			cv.FillRoundedRect(mr, 6, pal.HoverStrong)
		}
		icons.Draw(cv, icons.More, gfx.Rect{X: mr.X + (mr.W-16)*0.5, Y: mr.Y + (mr.H-16)*0.5, W: 16, H: 16}, pal.Ink2)
	}
	c.mu.Unlock()
	return false
}

// HandleDroppedFiles forwards dropped file paths to Pin Manager.
func (c *Controller) HandleDroppedFiles(paths []string) {
	if len(paths) > 0 && c.cb.OnDropFiles != nil {
		c.cb.OnDropFiles(paths)
	}
}
