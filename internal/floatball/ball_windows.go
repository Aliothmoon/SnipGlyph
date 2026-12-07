//go:build windows

package floatball

import (
	"image"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/longshot"
)

var (
	shell32FB        = syscall.NewLazyDLL("shell32.dll")
	user32FB         = syscall.NewLazyDLL("user32.dll")
	advapi32FB       = syscall.NewLazyDLL("advapi32.dll")
	procDragAcceptFB = shell32FB.NewProc("DragAcceptFiles")
	procIsUserAdmin  = shell32FB.NewProc("IsUserAnAdmin")
	procSetLayerAttr = user32FB.NewProc("SetLayeredWindowAttributes")
	procGetWinLongFB = user32FB.NewProc("GetWindowLongPtrW")
	procSetWinLongFB = user32FB.NewProc("SetWindowLongPtrW")
	procQueryNotifFB = shell32FB.NewProc("SHQueryUserNotificationState")
)

const (
	gwlExStyleFB = -20
	wsExLayered  = 0x00080000
	lwaAlpha     = 0x00000002
	qunsBusy     = 2 // QUNS_BUSY
	qunsD3DFull  = 3 // QUNS_RUNNING_D3D_FULL_SCREEN
)

// IsElevatedAdmin reports whether SnipGlyph is running elevated (Windows UIPI blocks drag-drop from non-admin Explorer).
func IsElevatedAdmin() bool {
	r, _, _ := procIsUserAdmin.Call()
	return r != 0
}

// IsFullscreenAppActive reports whether a fullscreen D3D game or presentation app is active.
func IsFullscreenAppActive() bool {
	var state uint32
	hr, _, _ := procQueryNotifFB.Call(uintptr(unsafe.Pointer(&state)))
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
	id   string
	rect gfx.Rect
}

// Controller manages the live desktop Floating Ball / Toolbar GPU window.
type Controller struct {
	mu          sync.Mutex
	cfg         Config
	cb          Callbacks
	win         *host.Window
	expanded    bool
	hovered     bool
	idleFaded   bool
	tuckEdge    int // -1 left, 0 none, +1 right
	capturing   bool
	dragging    bool
	dragMoved   bool
	dragStartX  int
	dragStartY  int
	winStartX   int
	winStartY   int
	lastLeaveAt time.Time
	hits        []fbHit
	hot         string
	stopCh      chan struct{}
}

// NewController constructs a Floating Ball controller (call Show/ApplyConfig to start).
func NewController(cfg Config, cb Callbacks) *Controller {
	return &Controller{
		cfg:    cfg,
		cb:     cb,
		stopCh: make(chan struct{}),
	}
}

// ApplyConfig updates settings live and shows/hides the floating ball accordingly.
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

// Show creates or reveals the Floating Ball / Toolbar window.
func (c *Controller) Show() error {
	var showErr error
	host.Do(func() { showErr = c.showOnUI() })
	return showErr
}

func scalePx(dip, dpi int) int {
	if dpi == 0 {
		dpi = 96
	}
	return int(float32(dip)*float32(dpi)/96.0 + 0.5)
}

func (c *Controller) showOnUI() error {
	c.mu.Lock()
	existing := c.win
	cfg := c.cfg
	c.mu.Unlock()
	if existing != nil && !existing.Closed() {
		existing.FadeShow(false, theme.Current().ReducedMotion)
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
		OwnedHidden: true,
		TopMost:     true,
		Backdrop:    host.BackdropAcrylic,
		Dark:        th.Dark,
		Round:       host.RoundSmall,
		OnRender:    c.render,
		OnEvent:     c.handleEvent,
	})
	if err != nil {
		return err
	}
	dpi := win.DPI()
	wPx, hPx := scalePx(wDIP, dpi), scalePx(hDIP, dpi)
	x, y := cfg.X, cfg.Y
	if x < 0 {
		x = wa.Max.X - wPx - 12
	}
	x, y, edge := ClampPositionToScreen(x, y, wPx, hPx, wa)

	hwnd := uintptr(win.HWND())
	longshot.SetWindowExcludedFromCapture(hwnd, true)
	if !IsElevatedAdmin() {
		procDragAcceptFB.Call(hwnd, 1)
	}
	// Enable WS_EX_LAYERED for smooth idle opacity fade.
	idx := gwlExStyleFB
	ex, _, _ := procGetWinLongFB.Call(hwnd, uintptr(idx))
	procSetWinLongFB.Call(hwnd, uintptr(idx), ex|wsExLayered)
	procSetLayerAttr.Call(hwnd, 0, 255, lwaAlpha)

	c.mu.Lock()
	c.win = win
	c.tuckEdge = edge
	c.expanded = cfg.Mode == ModeToolbar
	c.lastLeaveAt = time.Now()
	c.mu.Unlock()

	win.SetBoundsPx(x, y, wPx, hPx)
	win.FadeShow(false, th.ReducedMotion)
	go c.idleMonitorLoop()
	return nil
}

// Hide temporarily hides the Floating Ball window.
func (c *Controller) Hide() {
	host.Post(func() {
		c.mu.Lock()
		w := c.win
		c.mu.Unlock()
		if w != nil && !w.Closed() {
			w.FadeHide(theme.Current().ReducedMotion)
		}
	})
}

// Close shuts down the Floating Ball window and monitor loop permanently.
func (c *Controller) Close() {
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

func (c *Controller) desiredSize(cfg Config, expanded bool) (int, int) {
	if !expanded && cfg.Mode == ModeBall {
		return 48, 48
	}
	primary, _ := cfg.VisibleButtons()
	n := max(1, len(primary))
	return 48 + n*44 + 12, 48
}

func (c *Controller) idleMonitorLoop() {
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-c.stopCh:
			return
		case <-ticker.C:
			c.mu.Lock()
			w := c.win
			if w == nil || w.Closed() {
				c.mu.Unlock()
				return
			}
			cfg := c.cfg
			hov := c.hovered
			dragging := c.dragging
			lastLeave := c.lastLeaveAt
			faded := c.idleFaded
			c.mu.Unlock()

			if dragging {
				continue
			}

			// Fullscreen auto-hide check (marshaled onto UI thread).
			if cfg.HideInFullscreen && IsFullscreenAppActive() {
				host.Post(func() {
					if !w.Closed() {
						w.Hide()
					}
				})
				continue
			}

			delay := time.Duration(max(1, cfg.IdleDelaySec)) * time.Second
			if !hov && !faded && time.Since(lastLeave) >= delay {
				op := cfg.IdleOpacity
				if op < 0.2 {
					op = 0.2
				}
				if op > 1.0 {
					op = 1.0
				}
				host.Post(func() {
					if w.Closed() {
						return
					}
					procSetLayerAttr.Call(uintptr(w.HWND()), 0, uintptr(byte(op*255)), lwaAlpha)
					c.mu.Lock()
					c.idleFaded = true
					collapse := cfg.Mode == ModeBall && c.expanded
					if collapse {
						c.expanded = false
					}
					c.mu.Unlock()
					if collapse {
						b := w.BoundsPx()
						sz := scalePx(48, w.DPI())
						w.SetBoundsPx(b.Min.X, b.Min.Y, sz, sz)
					}
					w.Invalidate()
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
			if dx > 3 || dx < -3 || dy > 3 || dy < -3 {
				c.dragMoved = true
			}
			nx, ny := c.winStartX+dx, c.winStartY+dy
			c.mu.Unlock()
			b := w.BoundsPx()
			w.SetBoundsPx(nx, ny, b.Dx(), b.Dy())
			return
		}
		wasHov := c.hovered
		c.hovered = true
		c.idleFaded = false
		cfg := c.cfg
		expandNow := !wasHov && w != nil && cfg.Mode == ModeBall && !c.expanded
		if expandNow {
			c.expanded = true
		}
		tuckEdge := c.tuckEdge
		old := c.hot
		c.hot = ""
		for _, h := range c.hits {
			if h.rect.Contains(ev.X, ev.Y) {
				c.hot = h.id
				break
			}
		}
		hotChanged := c.hot != old
		c.mu.Unlock()

		if !wasHov && w != nil {
			procSetLayerAttr.Call(uintptr(w.HWND()), 0, 255, lwaAlpha)
			if expandNow {
				nwDIP, nhDIP := c.desiredSize(cfg, true)
				dpi := w.DPI()
				nw, nh := scalePx(nwDIP, dpi), scalePx(nhDIP, dpi)
				b := w.BoundsPx()
				nx := b.Min.X
				if tuckEdge == 1 {
					nx = b.Max.X - nw
				}
				w.SetBoundsPx(nx, b.Min.Y, nw, nh)
			}
		}
		if (hotChanged || !wasHov) && w != nil {
			w.Invalidate()
		}

	case host.EventMouseLeave:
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
		if ev.Button == host.ButtonRight {
			c.showContextMenu(ev.X, ev.Y)
			return
		}
		if ev.Button != host.ButtonLeft {
			return
		}
		c.mu.Lock()
		for _, h := range c.hits {
			if h.rect.Contains(ev.X, ev.Y) {
				id := h.id
				c.mu.Unlock()
				if c.cb.OnAction != nil {
					c.cb.OnAction(id)
				}
				return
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
		}
		c.mu.Unlock()

	case host.EventMouseUp:
		if ev.Button != host.ButtonLeft {
			return
		}
		c.mu.Lock()
		wasDrag := c.dragging
		moved := c.dragMoved
		c.dragging = false
		c.dragMoved = false
		w := c.win
		c.mu.Unlock()
		if !wasDrag {
			return
		}
		if moved && w != nil {
			b := w.BoundsPx()
			mon := capture.MonitorUnderCursorRect()
			wa := image.Rect(mon.Left, mon.Top, mon.Right, mon.Bottom)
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
		// Short click on main sphere launches interactive capture.
		if c.cb.OnAction != nil {
			c.cb.OnAction("capture")
		}
	}
}

func (c *Controller) showContextMenu(xDIP, yDIP float32) {
	c.mu.Lock()
	cfg := c.cfg
	w := c.win
	c.mu.Unlock()
	if w == nil {
		return
	}
	modeLbl := "切换为工具栏模式"
	if cfg.Mode == ModeToolbar {
		modeLbl = "切换为悬浮球模式"
	}
	items := []widget.MenuItem{
		{Text: modeLbl, OnClick: func() {
			c.mu.Lock()
			if c.cfg.Mode == ModeBall {
				c.cfg.Mode = ModeToolbar
			} else {
				c.cfg.Mode = ModeBall
			}
			nc := c.cfg
			c.mu.Unlock()
			if c.cb.OnConfigChange != nil {
				c.cb.OnConfigChange(nc)
			}
		}},
		{Separator: true},
		{Text: "今日不再显示 (次日恢复)", OnClick: func() {
			c.mu.Lock()
			c.cfg.HideUntilDate = time.Now().Format("2006-01-02")
			nc := c.cfg
			c.mu.Unlock()
			c.Hide()
			if c.cb.OnConfigChange != nil {
				c.cb.OnConfigChange(nc)
			}
		}},
		{Text: "永久关闭悬浮球", Danger: true, OnClick: func() {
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
		items = append([]widget.MenuItem{{Text: "提示: 管理员模式下无法拖放贴图 (UIPI)", Disabled: true}, {Separator: true}}, items...)
	}
	b := w.BoundsPx()
	sc := float32(w.DPI()) / 96.0
	_ = widget.ShowPopupMenu(image.Pt(b.Min.X+int(xDIP*sc), b.Min.Y+int(yDIP*sc)), items, nil)
}

func (c *Controller) render(cv *gfx.Canvas, _ time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	w, h := cv.Width(), cv.Height()
	cv.FillRect(cv.Bounds(), pal.WindowBg)
	cv.FillRoundedRect(gfx.Rect{W: w, H: h}, h*0.5, pal.LayerStrong)
	cv.StrokeRoundedRect(gfx.Rect{X: 0.5, Y: 0.5, W: w - 1, H: h - 1}, h*0.5, pal.StrokeStrong, 1)

	c.mu.Lock()
	cfg := c.cfg
	expanded := c.expanded || cfg.Mode == ModeToolbar
	hot := c.hot
	c.hits = c.hits[:0]

	// Main logo sphere on left.
	cv.FillCircle(24, h*0.5, 16, pal.Accent)
	cv.DrawText("SG", gfx.Rect{X: 8, Y: 0, W: 32, H: h},
		gfx.TextStyle{Family: th.FontDisplay, Size: 12, Weight: 700, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, gfx.RGBA(255, 255, 255, 1))

	if expanded {
		primary, _ := cfg.VisibleButtons()
		x := float32(48)
		for _, btn := range primary {
			r := gfx.Rect{X: x, Y: 8, W: 40, H: h - 16}
			c.hits = append(c.hits, fbHit{id: btn.ID, rect: r})
			bg := pal.Control
			if hot == btn.ID {
				bg = pal.ControlHover
			}
			cv.FillRoundedRect(r, 6, bg)
			cv.DrawText(btn.Label, r, gfx.TextStyle{Family: th.FontSans, Size: 11, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.Ink)
			x += 44
		}
	}
	c.mu.Unlock()
	return false
}

// HandleDroppedFiles should be wired if WM_DROPFILES is forwarded from HWND;
// also exposed as a direct method so Pin Manager / Explorer integration can invoke it.
func (c *Controller) HandleDroppedFiles(paths []string) {
	if len(paths) > 0 && c.cb.OnDropFiles != nil {
		c.cb.OnDropFiles(paths)
	}
}
