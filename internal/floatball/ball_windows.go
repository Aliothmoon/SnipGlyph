//go:build windows

package floatball

import (
	"image"
	"sync"
	"time"
	"unsafe"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/motion"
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

	ballDIP = 44 // the ball window
	tabDIP  = 12 // the ball tucked into the screen edge

	wheelDwell      = 150 * time.Millisecond // the pointer rests on the ball this long before the wheel opens
	wheelLinger     = 300 * time.Millisecond // the pointer may stray off the wheel this long before it closes
	wheelTrackTick  = 30 * time.Millisecond
	wheelPopDur     = 160 * time.Millisecond
	wheelPopStagger = 25 * time.Millisecond

	moreID = "more" // the wheel button that opens the More menu
)

var (
	procCreateEllipticRgn = winapi.Gdi32.NewProc("CreateEllipticRgn")
	procCreatePolygonRgn  = winapi.Gdi32.NewProc("CreatePolygonRgn")
	procCombineRgn        = winapi.Gdi32.NewProc("CombineRgn")
	procSetWindowRgn      = winapi.User32.NewProc("SetWindowRgn")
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

// Callbacks binds the Floating Ball's tools, file drops, and config updates.
type Callbacks struct {
	OnAction       func(toolID string)
	OnDropFiles    func(paths []string, dropAction string)
	OnConfigChange func(cfg Config)
	OnToast        func(msg string)
	Shortcut       func(toolID string) string // the hotkey shown beside a tool's name, "" for none
	OnCustomize    func()                     // opens the floating ball's tool settings
}

// ToolIcon returns the icon of a floating ball tool, the More button or a drop action.
func ToolIcon(id string) icons.ID {
	switch id {
	case ToolCapture:
		return icons.Camera
	case ToolPin:
		return icons.Pin
	case ToolLongShot:
		return icons.LongShot
	case ToolRecord:
		return icons.RecordVideo
	case ToolOCR:
		return icons.OCR
	case ToolTranslate:
		return icons.Translate
	case ToolStitch:
		return icons.Stitch
	case ToolWorkspace:
		return icons.PanelLeft
	case ToolWhiteboard:
		return icons.Pencil
	case ToolCustomCapture:
		return icons.Crop
	case ToolCaptureCopy:
		return icons.Copy
	case ToolSilentOCR:
		return icons.Text
	case ToolRestorePin:
		return icons.Undo
	case ToolInputTranslate:
		return icons.Keyboard
	case ToolClipboard:
		return icons.Clipboard
	case ToolLauncher:
		return icons.Search
	case ToolFileSearch:
		return icons.Folder
	case ToolViewer:
		return icons.Image
	case ToolCompress:
		return icons.Compress
	case moreID:
		return icons.More
	case DropActionEditor: // the other drop actions share their tool's ID
		return icons.ImageEditor
	}
	return icons.Sparkles
}

// dropActions are the drop wheel's buttons, top to bottom.
var dropActions = []string{DropActionPin, DropActionEditor, DropActionStitch, DropActionCompress}

// Controller manages the desktop Floating Ball and the tool wheel that opens around it.
type Controller struct {
	mu             sync.Mutex
	cfg            Config
	cb             Callbacks
	win            *host.Window
	shown          bool
	monitorRunning bool
	hovered        bool
	idleFaded      bool
	tucked         bool
	autoHidden     bool
	tuckEdge       int // -1 left, 0 none, +1 right
	capturing      bool
	dragging       bool
	dragMoved      bool
	dragStartX     int
	dragStartY     int
	winStartX      int
	winStartY      int
	lastLeaveAt    time.Time
	stopCh         chan struct{}

	// The wheel. UI thread only.
	wheel      *host.Window
	wheelOpen  bool
	wheelDrop  bool // showing drop actions for files dragged over the ball
	wheelIDs   []string
	layout     WheelLayout
	wheelHot   int
	wheelAt    time.Time // when it opened, for the pop-in
	dwellSince time.Time // when the pointer came to rest on the ball
	outSince   time.Time // when the pointer strayed off the wheel
	noDwell    bool      // the ball was just clicked: wait for the pointer to leave before reopening
	tracking   bool

	// File drags. UI thread only.
	dropObj   uintptr   // our IDropTarget
	dropHwnds []uintptr // windows registered with it
	dragFiles bool      // the drag over us carries files
	dragGen   int       // bumped on each drag notification, so a late close can tell it is stale
}

// NewController constructs a Floating Ball controller (call Show/ApplyConfig to start).
func NewController(cfg Config, cb Callbacks) *Controller {
	return &Controller{
		cfg:      cfg,
		cb:       cb,
		stopCh:   make(chan struct{}),
		wheelHot: -1,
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

func (c *Controller) showOnUI() error {
	c.mu.Lock()
	existing := c.win
	cfg := c.cfg
	tuckEdge := c.tuckEdge
	c.mu.Unlock()

	if existing != nil && !existing.Closed() {
		dpi := existing.DPI()
		sz := scalePx(ballDIP, dpi)
		b := existing.BoundsPx()
		nx := b.Min.X
		if tuckEdge == 1 {
			nx = b.Max.X - sz
		}
		c.mu.Lock()
		c.shown = true
		c.tucked = false
		c.idleFaded = false
		c.autoHidden = false
		c.lastLeaveAt = time.Now()
		c.ensureMonitorLocked()
		c.mu.Unlock()
		winapi.SetLayeredWindowAttributes.
			Call(existing.HWND(), 0, 255, lwaAlpha)
		existing.SetBoundsPx(nx, b.Min.Y, sz, sz)
		existing.FadeShow(false, theme.Current().ReducedMotion)
		existing.Invalidate()
		return nil
	}

	th := theme.Current()
	mon := capture.MonitorUnderCursorRect()
	wa := image.Rect(mon.Left, mon.Top, mon.Right, mon.Bottom)

	win, err := host.NewWindow(host.WindowConfig{
		Title:       "SnipGlyph Floating Ball",
		WidthDIP:    ballDIP,
		HeightDIP:   ballDIP,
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
	sz := scalePx(ballDIP, dpi)
	if x < 0 {
		x = wa.Max.X - sz - 12
	}
	x, y, edge := ClampPositionToScreen(x, y, sz, sz, wa)

	hwnd := win.HWND()
	host.SetExcludedFromCapture(hwnd, true)
	c.registerDrop(hwnd)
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
	c.tucked = false
	c.idleFaded = false
	c.autoHidden = false
	c.lastLeaveAt = time.Now()
	c.ensureMonitorLocked()
	c.mu.Unlock()

	win.SetBoundsPx(x, y, sz, sz)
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
		c.closeWheel()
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
		c.closeWheel()
		c.revokeDrops()
		if c.wheel != nil && !c.wheel.Closed() {
			c.wheel.Close()
		}
		c.wheel = nil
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
					c.closeWheel()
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
					doTuck := cfg.EdgeTuck && edge != 0
					c.tucked = doTuck
					c.mu.Unlock()
					winapi.SetLayeredWindowAttributes.
						Call(curW.HWND(), 0, uintptr(byte(op*255)), lwaAlpha)
					if doTuck {
						b := curW.BoundsPx()
						dpi := curW.DPI()
						wa, _ := host.WorkAreaForWindow(curW.HWND())
						tabW := scalePx(tabDIP, dpi)
						nx := wa.Min.X
						if edge == 1 {
							nx = wa.Max.X - tabW
						}
						curW.SetBoundsPx(nx, b.Min.Y, tabW, scalePx(ballDIP, dpi))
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
			moved := dx > 4 || dx < -4 || dy > 4 || dy < -4
			startMove := moved && !c.dragMoved
			if moved {
				c.dragMoved = true
			}
			nx, ny := c.winStartX+dx, c.winStartY+dy
			c.mu.Unlock()
			if startMove {
				c.closeWheel()
			}
			if moved {
				b := w.BoundsPx()
				w.SetBoundsPx(nx, ny, b.Dx(), b.Dy())
				w.SetCursor(host.CursorSizeAll)
			}
			return
		}
		c.mu.Unlock()
		if w == nil {
			return
		}
		w.SetCursor(host.CursorHand)
		c.wake()
		c.startTracking()

	case host.EventMouseLeave:
		if !c.tracking {
			c.markLeft()
		}

	case host.EventMouseDown:
		widget.HidePopupTooltip()
		if ev.Button == host.ButtonRight {
			c.closeWheel()
			c.showContextMenu(ev.X, ev.Y)
			return
		}
		if ev.Button != host.ButtonLeft {
			return
		}
		c.mu.Lock()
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
		c.dragging = false
		c.dragMoved = false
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
		// A clean click on the ball captures.
		c.closeWheel()
		c.noDwell = true
		if c.cb.OnAction != nil {
			c.cb.OnAction(ToolCapture)
		}
	}
}

// wake brings the ball back from its idle look, at full opacity and out of the screen edge,
// as the pointer or a file drag reaches it. UI thread.
func (c *Controller) wake() {
	c.mu.Lock()
	w := c.win
	wasHov, wasTucked := c.hovered, c.tucked
	c.hovered = true
	c.idleFaded = false
	c.tucked = false
	tuckEdge := c.tuckEdge
	c.mu.Unlock()
	if w == nil || w.Closed() || (wasHov && !wasTucked) {
		return
	}
	winapi.SetLayeredWindowAttributes.
		Call(w.HWND(), 0, 255, lwaAlpha)
	if wasTucked {
		sz := scalePx(ballDIP, w.DPI())
		b := w.BoundsPx()
		wa, _ := host.WorkAreaForWindow(w.HWND())
		nx := b.Min.X
		if tuckEdge == 1 {
			nx = wa.Max.X - sz
		} else if tuckEdge == -1 {
			nx = wa.Min.X
		}
		w.SetBoundsPx(nx, b.Min.Y, sz, sz)
	}
	w.Invalidate()
}

// markLeft records that the pointer has left the ball and its wheel.
func (c *Controller) markLeft() {
	widget.HidePopupTooltip()
	c.mu.Lock()
	if c.dragging {
		c.mu.Unlock()
		return
	}
	c.hovered = false
	c.lastLeaveAt = time.Now()
	w := c.win
	c.mu.Unlock()
	if w != nil {
		w.Invalidate()
	}
}

// startTracking follows the pointer while it is on the ball or its wheel: it opens the wheel
// once the pointer rests on the ball and closes it once the pointer strays away. UI thread.
func (c *Controller) startTracking() {
	if c.tracking {
		return
	}
	c.tracking = true
	go func() {
		t := time.NewTicker(wheelTrackTick)
		defer t.Stop()
		for {
			select {
			case <-c.stopCh:
				return
			case <-t.C:
			}
			keep := make(chan bool, 1)
			host.Post(func() { keep <- c.track() })
			select {
			case k := <-keep:
				if !k {
					return
				}
			case <-c.stopCh:
				return
			}
		}
	}()
}

// track is one step of startTracking; it reports whether to keep going. UI thread.
func (c *Controller) track() bool {
	c.mu.Lock()
	w := c.win
	dragging := c.dragging
	live := c.shown && !c.autoHidden
	c.mu.Unlock()
	if w == nil || w.Closed() || !live {
		c.closeWheel()
		c.tracking = false
		return false
	}
	cur := host.CursorPos()
	onBall := cur.In(w.BoundsPx())
	now := time.Now()
	if c.wheelOpen {
		if c.wheelDrop {
			return true // the drag's own enter, leave and drop notifications drive the drop wheel
		}
		c.setHot(c.layout.SlotAt(cur))
		switch {
		case onBall || c.layout.InKeepZone(cur):
			c.outSince = time.Time{}
		case c.outSince.IsZero():
			c.outSince = now
		case now.Sub(c.outSince) >= wheelLinger:
			c.closeWheel()
		}
		if c.wheelOpen {
			return true
		}
	}
	if !onBall {
		c.dwellSince = time.Time{}
		c.noDwell = false
		c.tracking = false
		c.markLeft()
		return false
	}
	if dragging || c.noDwell || widget.IsMenuOpen() {
		c.dwellSince = time.Time{}
		return true
	}
	if c.dwellSince.IsZero() {
		c.dwellSince = now
	} else if now.Sub(c.dwellSince) >= wheelDwell {
		c.dwellSince = time.Time{}
		c.openWheel(false)
	}
	return true
}

// openWheel shows the wheel around the ball: its tools, or for a file drag the drop actions. UI thread.
func (c *Controller) openWheel(drop bool) {
	w := c.win
	if w == nil || w.Closed() {
		return
	}
	var ids []string
	if drop {
		ids = dropActions
	} else {
		c.mu.Lock()
		cfg := c.cfg
		c.mu.Unlock()
		wheel, more := cfg.VisibleButtons()
		ids = append(ids, wheel...)
		if len(more) > 0 {
			ids = append(ids, moreID)
		}
	}
	if len(ids) == 0 {
		return
	}
	ww := c.ensureWheelWindow()
	if ww == nil {
		return
	}
	ball := w.BoundsPx()
	center := image.Pt((ball.Min.X+ball.Max.X)/2, (ball.Min.Y+ball.Max.Y)/2)
	wa, _ := host.WorkAreaForWindow(w.HWND())
	c.layout = LayoutWheel(center, len(ids), wa, float64(w.DPI())/96)
	c.wheelIDs = ids
	c.wheelDrop = drop
	c.wheelHot = -1
	c.wheelOpen = true
	c.wheelAt = time.Now()
	c.outSince = time.Time{}

	b := c.layout.Bounds()
	ww.SetBoundsPx(b.Min.X, b.Min.Y, b.Dx(), b.Dy())
	if ww.BoundsPx() != b { // moving onto a monitor with another DPI resized it
		ww.SetBoundsPx(b.Min.X, b.Min.Y, b.Dx(), b.Dy())
	}
	setWheelRegion(ww.HWND(), c.layout, b.Min, drop, ball)
	ww.Show(false)
	ww.Invalidate()
	c.startTracking()
}

// closeWheel hides the wheel. UI thread.
func (c *Controller) closeWheel() {
	if !c.wheelOpen {
		return
	}
	c.wheelOpen = false
	c.wheelDrop = false
	c.wheelHot = -1
	c.outSince = time.Time{}
	widget.HidePopupTooltip()
	if c.wheel != nil && !c.wheel.Closed() {
		c.wheel.Hide()
	}
}

func (c *Controller) ensureWheelWindow() *host.Window {
	if c.wheel != nil && !c.wheel.Closed() {
		return c.wheel
	}
	th := theme.Current()
	ww, err := host.NewWindow(host.WindowConfig{
		Title:              "SnipGlyph Floating Ball Wheel",
		WidthDIP:           200,
		HeightDIP:          200,
		Frameless:          true,
		PopupStyle:         true,
		ToolWindow:         true,
		Owner:              c.win, // in front of the ball
		TopMost:            true,
		NoActivate:         true,
		NoMouseActivate:    true,
		DisableTransitions: true,
		Backdrop:           host.BackdropTransparent,
		Dark:               th.Dark,
		Round:              host.RoundNone,
		OnRender:           c.renderWheel,
		OnEvent:            c.handleWheelEvent,
	})
	if err != nil {
		return nil
	}
	host.SetExcludedFromCapture(ww.HWND(), true)
	c.registerDrop(ww.HWND())
	c.wheel = ww
	return ww
}

// setWheelRegion clips the wheel window to its buttons so clicks between and around them
// reach the windows below; for a file drag it covers the whole fan instead, so the files are
// never dropped on whatever lies between the buttons.
func setWheelRegion(hwnd uintptr, l WheelLayout, origin image.Point, drop bool, ball image.Rectangle) {
	const rgnOr, rgnDiff, winding = 2, 4, 2
	var rgn uintptr
	if drop {
		poly := l.FanPolygon()
		pts := make([]struct{ X, Y int32 }, len(poly))
		for i, p := range poly {
			pts[i].X, pts[i].Y = int32(p.X-origin.X), int32(p.Y-origin.Y)
		}
		rgn, _, _ = procCreatePolygonRgn.Call(uintptr(unsafe.Pointer(&pts[0])), uintptr(len(pts)), winding)
		if rgn != 0 {
			b := ball.Sub(origin)
			hole, _, _ := procCreateEllipticRgn.Call(uintptr(b.Min.X), uintptr(b.Min.Y), uintptr(b.Max.X), uintptr(b.Max.Y))
			if hole != 0 {
				procCombineRgn.Call(rgn, rgn, hole, rgnDiff)
				winapi.DeleteObject.Call(hole)
			}
		}
	} else {
		r := int(max(l.HitR, l.ButtonR+4*l.scale) + 0.5)
		for _, s := range l.Slots {
			x, y := s.X-origin.X, s.Y-origin.Y
			e, _, _ := procCreateEllipticRgn.Call(uintptr(x-r), uintptr(y-r), uintptr(x+r+1), uintptr(y+r+1))
			if e == 0 {
				continue
			}
			if rgn == 0 {
				rgn = e
				continue
			}
			procCombineRgn.Call(rgn, rgn, e, rgnOr)
			winapi.DeleteObject.Call(e)
		}
	}
	if rgn == 0 {
		return
	}
	// On success the window owns the region.
	if ok, _, _ := procSetWindowRgn.Call(hwnd, rgn, 1); ok == 0 {
		winapi.DeleteObject.Call(rgn)
	}
}

func (c *Controller) wheelLabel(id string) (label, shortcut string) {
	switch {
	case c.wheelDrop:
		return DropActionLabel(id), ""
	case id == moreID:
		return i18n.Tr("更多工具"), ""
	}
	if c.cb.Shortcut != nil {
		shortcut = c.cb.Shortcut(id)
	}
	return ToolLabel(id), shortcut
}

// setHot highlights wheel button i (-1 for none) and shows its name beside it. UI thread.
func (c *Controller) setHot(i int) {
	if !c.wheelOpen || i == c.wheelHot || i >= len(c.wheelIDs) {
		return
	}
	c.wheelHot = i
	if c.wheel != nil {
		c.wheel.Invalidate()
		if i >= 0 {
			c.wheel.SetCursor(host.CursorHand)
		}
	}
	if i < 0 {
		widget.HidePopupTooltip()
		return
	}
	s := c.layout.Slots[i]
	r := int(c.layout.ButtonR)
	side := widget.TooltipRight
	if s.X < c.layout.Center.X {
		side = widget.TooltipLeft
	}
	label, shortcut := c.wheelLabel(c.wheelIDs[i])
	widget.ShowPopupTooltipSide(image.Rect(s.X-r, s.Y-r, s.X+r, s.Y+r), label, shortcut, side)
}

func (c *Controller) handleWheelEvent(ev host.Event) {
	ww := c.wheel
	if ww == nil || !c.wheelOpen {
		return
	}
	sc := float32(ww.DPI()) / 96
	o := ww.BoundsPx().Min
	pt := image.Pt(o.X+int(ev.X*sc), o.Y+int(ev.Y*sc))
	switch ev.Kind {
	case host.EventMouseMove:
		c.outSince = time.Time{}
		c.setHot(c.layout.SlotAt(pt))
	case host.EventMouseUp:
		if ev.Button != host.ButtonLeft || c.wheelDrop {
			return
		}
		if i := c.layout.SlotAt(pt); i >= 0 {
			c.activate(i)
		}
	}
}

// activate runs wheel button i. UI thread.
func (c *Controller) activate(i int) {
	id := c.wheelIDs[i]
	s := c.layout.Slots[i]
	c.closeWheel()
	if id == moreID {
		c.showMoreToolsMenu(s)
		return
	}
	if c.cb.OnAction != nil {
		c.cb.OnAction(id)
	}
}

func (c *Controller) renderWheel(cv *gfx.Canvas, now time.Time) bool {
	ww := c.wheel
	if ww == nil || !c.wheelOpen {
		return false
	}
	th := theme.Current()
	pal := th.Palette
	sc := float32(ww.DPI()) / 96
	o := ww.BoundsPx().Min
	animating := false
	for i, id := range c.wheelIDs {
		p := float32(1)
		if !th.ReducedMotion {
			t := now.Sub(c.wheelAt) - time.Duration(i)*wheelPopStagger
			p = motion.EaseOutCubic(float32(t) / float32(wheelPopDur))
			if p < 1 {
				animating = true
			}
			if t <= 0 {
				continue
			}
		}
		s := c.layout.Slots[i]
		cx, cy := float32(s.X-o.X)/sc, float32(s.Y-o.Y)/sc
		r := float32(WheelButtonDIP) / 2 * (0.6 + 0.4*p)
		hot := i == c.wheelHot
		fill, fg := pal.Flyout, pal.Ink
		if hot {
			fill, fg = pal.Accent, pal.OnAccent
			r += 1.5
		} else if id == ToolCapture {
			fg = pal.Accent
		}
		cv.FillCircle(cx, cy+1.5, r+1, gfx.RGBA(0, 0, 0, 0.20*p))
		cv.FillCircle(cx, cy, r, fill.WithAlpha(fill.A*p))
		if !hot {
			cv.StrokeCircle(cx, cy, r-0.5, pal.StrokeStrong.WithAlpha(pal.StrokeStrong.A*p), 1)
		}
		ic := float32(18) * (0.6 + 0.4*p)
		icons.Draw(cv, ToolIcon(id), gfx.Rect{X: cx - ic/2, Y: cy - ic/2, W: ic, H: ic}, fg.WithAlpha(fg.A*p))
	}
	return animating
}

func (c *Controller) showMoreToolsMenu(anchor image.Point) {
	c.mu.Lock()
	cfg := c.cfg
	c.mu.Unlock()
	_, more := cfg.VisibleButtons()
	if len(more) == 0 {
		return
	}
	var items []widget.MenuItem
	for _, id := range more {
		it := widget.MenuItem{
			Text: ToolLabel(id),
			Icon: ToolIcon(id),
			OnClick: func() {
				if c.cb.OnAction != nil {
					c.cb.OnAction(id)
				}
			},
		}
		if c.cb.Shortcut != nil {
			it.Shortcut = c.cb.Shortcut(id)
		}
		items = append(items, it)
	}
	_ = widget.ShowCaptureExcludedPopupMenu(anchor, items, nil)
}

func (c *Controller) showContextMenu(xDIP, yDIP float32) {
	c.mu.Lock()
	cfg := c.cfg
	w := c.win
	c.mu.Unlock()
	if w == nil {
		return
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
	var dropSub []widget.MenuItem
	for _, act := range dropActions {
		dropSub = append(dropSub, widget.MenuItem{Text: DropActionLabel(act), Icon: ToolIcon(act), Checked: curDrop == act, OnClick: setDrop(act)})
	}
	var items []widget.MenuItem
	if c.cb.OnCustomize != nil {
		items = append(items, widget.MenuItem{Text: i18n.Tr("自定义工具…"), Icon: icons.Settings, OnClick: c.cb.OnCustomize})
	}
	items = append(items,
		widget.MenuItem{Text: i18n.Tr("拖放文件动作") + " (" + DropActionLabel(curDrop) + ")", Icon: icons.File, Submenu: dropSub},
		widget.MenuItem{Separator: true},
		widget.MenuItem{Text: i18n.Tr("今日不再显示 (次日自动恢复)"), Icon: icons.EyeOff, OnClick: func() {
			c.mu.Lock()
			c.cfg.HideUntilDate = time.Now().Format("2006-01-02")
			nc := c.cfg
			c.mu.Unlock()
			c.Hide()
			if c.cb.OnConfigChange != nil {
				c.cb.OnConfigChange(nc)
			}
		}},
		widget.MenuItem{Text: i18n.Tr("关闭悬浮球"), Icon: icons.Close, Danger: true, OnClick: func() {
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
	)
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
	tucked := c.tucked
	edge := c.tuckEdge
	hovered := c.hovered
	c.mu.Unlock()

	if tucked {
		cv.FillRoundedRect(gfx.Rect{W: w, H: h}, 6, pal.Accent)
		chev := icons.ChevronLeft
		if edge == -1 {
			chev = icons.ChevronRight
		}
		icons.Draw(cv, chev, gfx.Rect{X: (w - 10) * 0.5, Y: (h - 10) * 0.5, W: 10, H: 10}, pal.OnAccent)
		return false
	}

	cv.DrawFluentSurface(gfx.Rect{W: w, H: h}, 10, pal.Flyout, pal.StrokeStrong, pal.Bevel, th.Dark)
	r := float32(15)
	if hovered || c.wheelOpen {
		r = 16
	}
	cv.FillCircle(w*0.5, h*0.5, r, pal.Accent)
	icons.Draw(cv, icons.Camera, gfx.Rect{X: (w - 17) * 0.5, Y: (h - 17) * 0.5, W: 17, H: 17}, pal.OnAccent)
	return false
}

// HandleDroppedFiles routes files dropped on the ball to the default drop action.
func (c *Controller) HandleDroppedFiles(paths []string) {
	c.mu.Lock()
	act := c.cfg.EffectiveDropAction()
	c.mu.Unlock()
	if len(paths) > 0 && c.cb.OnDropFiles != nil {
		c.cb.OnDropFiles(paths, act)
	}
}
