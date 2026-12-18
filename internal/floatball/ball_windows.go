//go:build windows

package floatball

import (
	"image"
	"math"
	"sync"
	"time"
	"unsafe"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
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

	tabDIP = 12 // the ball tucked into the screen edge

	wheelDwell      = 150 * time.Millisecond // the pointer rests on the ball this long before the wheel opens
	wheelLinger     = 300 * time.Millisecond // the pointer may stray off the wheel this long before it closes
	wheelTrackTick  = 30 * time.Millisecond
	wheelPopDur     = 160 * time.Millisecond
	wheelPopStagger = 25 * time.Millisecond
	wheelPopSpread  = 150 * time.Millisecond // the longest the staggering may take in all

	moreID = "more" // the wheel slice that opens the More level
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
		return icons.PinRestore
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
	case setCustomize:
		return icons.Settings
	case setDropPick:
		return icons.File
	case setHideToday:
		return icons.EyeOff
	case setClose:
		return icons.Close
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
	wheelLevel int // the level showing, or last shown while it fades out
	wheelIDs   []string
	layout     WheelLayout
	wheelHot   int
	wheelAt    time.Time // when it opened, for the pop-in
	dwellSince time.Time // when the pointer came to rest on the ball
	outSince   time.Time // when the pointer strayed off the wheel
	noDwell    bool      // the ball was just clicked: wait for the pointer to leave before reopening
	rightDown  bool      // a right-click started on the ball or the wheel: its release acts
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
		sz := scalePx(ballWindowDIP, dpi)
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
		shapeBall(existing)
		existing.FadeShow(false, theme.Current().ReducedMotion)
		existing.Invalidate()
		return nil
	}

	th := theme.Current()
	mon := capture.MonitorUnderCursorRect()
	wa := image.Rect(mon.Left, mon.Top, mon.Right, mon.Bottom)

	win, err := host.NewWindow(host.WindowConfig{
		Title:       "SnipGlyph Floating Ball",
		WidthDIP:    ballWindowDIP,
		HeightDIP:   ballWindowDIP,
		Frameless:   true,
		PopupStyle:  true,
		ToolWindow:  true,
		OwnedHidden: true,
		TopMost:     true,
		NoActivate:  true,
		Backdrop:    host.BackdropTransparent, // the ball draws its own circle
		Dark:        th.Dark,
		Round:       host.RoundNone,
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
	sz := scalePx(ballWindowDIP, dpi)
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
	shapeBall(win)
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
						curW.SetBoundsPx(nx, b.Min.Y, tabW, scalePx(ballWindowDIP, dpi))
						shapeBall(curW)
					}
					curW.Invalidate()
				})
			}
		}
	}
}

func (c *Controller) handleEvent(ev host.Event) {
	switch ev.Kind {
	case host.EventDPIChange:
		// Moving onto a monitor with another DPI resized the window: clip it to its new circle.
		c.mu.Lock()
		w := c.win
		c.mu.Unlock()
		shapeBall(w)

	case host.EventMouseMove:
		c.handleBallMove()

	case host.EventMouseLeave:
		if !c.tracking {
			c.markLeft()
		}

	case host.EventMouseDown:
		widget.HidePopupTooltip()
		if ev.Button == host.ButtonRight {
			c.rightDown = true // it acts on release, as context menus do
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
		if ev.Button == host.ButtonRight && c.rightDown {
			c.rightDown = false
			c.rightClick()
			return
		}
		if ev.Button == host.ButtonLeft {
			c.handleBallLeftUp()
		}
	}
}

// handleBallMove moves the ball with the pointer while a press on it drags it, and otherwise
// wakes it and follows the pointer, to open the wheel once the pointer rests on it. UI thread.
func (c *Controller) handleBallMove() {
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
}

// handleBallLeftUp ends a left press on the ball: a drag leaves the ball on screen where it
// was let go, a click runs its quick action or opens the wheel. UI thread.
func (c *Controller) handleBallLeftUp() {
	c.mu.Lock()
	wasDrag := c.dragging
	quick := c.cfg.QuickAction()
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
		c.configChanged(nc)
		return
	}
	// A clean click runs the ball's quick action; a ball without one opens the wheel, as
	// resting on it does (and leaves an open one be, which the rest may just have opened).
	if quick == "" {
		if !c.wheelOpen || c.wheelLevel != levelTools {
			c.openLevel(levelTools)
		}
		return
	}
	c.closeWheel()
	c.noDwell = true
	if c.cb.OnAction != nil {
		c.cb.OnAction(quick)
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
		sz := scalePx(ballWindowDIP, w.DPI())
		b := w.BoundsPx()
		wa, _ := host.WorkAreaForWindow(w.HWND())
		nx := b.Min.X
		if tuckEdge == 1 {
			nx = wa.Max.X - sz
		} else if tuckEdge == -1 {
			nx = wa.Min.X
		}
		w.SetBoundsPx(nx, b.Min.Y, sz, sz)
		shapeBall(w)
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
		// One step is posted at a time, so its answer always finds the buffer empty; one left
		// unread when stopCh closes never blocks the UI thread.
		keep := make(chan bool, 1)
		for {
			select {
			case <-c.stopCh:
				return
			case <-t.C:
			}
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
		if c.wheelLevel == levelDrop {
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
		c.openLevel(levelTools)
	}
	return true
}

// The wheel's levels: the tools; on a right-click the floating ball's own settings and the
// drop actions to pick the default from; and for files dragged over the ball, the drop actions
// to send them to.
const (
	levelTools = iota
	levelSettings
	levelDropPick
	levelMore // the tools placed in More
	levelDrop // the drop actions, for files dragged over the ball
)

// The settings level's slices.
const (
	setCustomize = "set_customize"
	setDropPick  = "set_drop"
	setHideToday = "set_hide_today"
	setClose     = "set_close"
)

var settingsSlices = []string{setCustomize, setDropPick, setHideToday, setClose}

// openLevel shows one of the wheel's levels around the ball. UI thread.
func (c *Controller) openLevel(level int) {
	var ids []string
	switch level {
	case levelSettings:
		ids = settingsSlices
		if c.cb.OnCustomize == nil {
			ids = ids[1:]
		}
	case levelDropPick, levelDrop:
		ids = dropActions
	case levelMore:
		_, ids = c.config().VisibleButtons()
	default:
		wheel, more := c.config().VisibleButtons()
		ids = append(ids, wheel...)
		if len(more) > 0 {
			ids = append(ids, moreID)
		}
	}
	c.showWheel(ids, level)
}

// showWheel lays the slices ids of level out round the ball and shows them, popping in. UI thread.
func (c *Controller) showWheel(ids []string, level int) {
	w := c.win
	if w == nil || w.Closed() || len(ids) == 0 {
		return
	}
	ww := c.ensureWheelWindow()
	if ww == nil {
		return
	}
	widget.HidePopupTooltip()
	ball := w.BoundsPx()
	center := image.Pt((ball.Min.X+ball.Max.X)/2, (ball.Min.Y+ball.Max.Y)/2)
	wa, _ := host.WorkAreaForWindow(w.HWND())
	c.layout = LayoutWheel(center, len(ids), wa, float64(w.DPI())/96)
	c.wheelIDs = ids
	c.wheelLevel = level
	c.wheelHot = -1
	c.wheelOpen = true
	c.wheelAt = time.Now()
	c.outSince = time.Time{}

	b := c.layout.Bounds()
	ww.SetBoundsPx(b.Min.X, b.Min.Y, b.Dx(), b.Dy())
	if ww.BoundsPx() != b { // moving onto a monitor with another DPI resized it
		ww.SetBoundsPx(b.Min.X, b.Min.Y, b.Dx(), b.Dy())
	}
	setWheelRegion(ww.HWND(), c.layout, b.Min)
	ww.Show(false) // also brings it back from a fade-out under way
	ww.Invalidate()
	c.startTracking()
}

// rightClick steps through the wheel's levels: tools, settings, then back; from the drop
// actions it goes back to the settings. UI thread.
func (c *Controller) rightClick() {
	switch {
	case c.wheelOpen && c.wheelLevel == levelDrop:
		return
	case c.wheelOpen && c.wheelLevel == levelDropPick:
		c.openLevel(levelSettings)
	case c.wheelOpen && c.wheelLevel == levelMore:
		c.openLevel(levelTools)
	case c.wheelOpen && c.wheelLevel == levelSettings:
		c.openLevel(levelTools)
	default:
		c.wake()
		c.openLevel(levelSettings)
	}
}

// closeWheel fades the wheel out. UI thread.
func (c *Controller) closeWheel() {
	if !c.wheelOpen {
		return
	}
	// The rest of the wheel's state stays as it was, for the fade-out to keep drawing it.
	c.wheelOpen = false
	c.outSince = time.Time{}
	widget.HidePopupTooltip()
	if c.wheel != nil && !c.wheel.Closed() {
		c.wheel.FadeHide(theme.Current().ReducedMotion)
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

// setWheelRegion clips the wheel window to its ring, from the ball's edge out, so clicks
// around the ring reach the windows below while the space between the ball and the ring is
// still the wheel's: a file dragged across it is never dropped on whatever lies beneath.
func setWheelRegion(hwnd uintptr, l WheelLayout, origin image.Point) {
	const rgnOr, rgnDiff, winding = 2, 4, 2
	ellipse := func(r float64) uintptr {
		c := l.Center.Sub(origin)
		ri := int(math.Ceil(r))
		h, _, _ := procCreateEllipticRgn.Call(uintptr(c.X-ri), uintptr(c.Y-ri), uintptr(c.X+ri+1), uintptr(c.Y+ri+1))
		return h
	}
	var rgn uintptr
	for _, part := range l.RingRegions() {
		var piece uintptr
		if part.Polygon == nil {
			piece = ellipse(part.Outer)
			if hole := ellipse(part.Inner); piece != 0 && hole != 0 {
				procCombineRgn.Call(piece, piece, hole, rgnDiff)
				winapi.DeleteObject.Call(hole)
			}
		} else if len(part.Polygon) > 2 {
			pts := make([]struct{ X, Y int32 }, len(part.Polygon))
			for i, p := range part.Polygon {
				pts[i].X, pts[i].Y = int32(p.X-origin.X), int32(p.Y-origin.Y)
			}
			piece, _, _ = procCreatePolygonRgn.Call(uintptr(unsafe.Pointer(&pts[0])), uintptr(len(pts)), winding)
		}
		switch {
		case piece == 0:
		case rgn == 0:
			rgn = piece
		default:
			procCombineRgn.Call(rgn, rgn, piece, rgnOr)
			winapi.DeleteObject.Call(piece)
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
	case c.wheelLevel == levelDrop:
		return DropActionLabel(id), ""
	case c.wheelLevel == levelDropPick:
		if id == c.dropAction() {
			return DropActionLabel(id), i18n.Tr("当前")
		}
		return DropActionLabel(id), ""
	case id == moreID:
		return i18n.Tr("更多工具"), ""
	case id == setCustomize:
		return i18n.Tr("自定义工具…"), ""
	case id == setDropPick:
		if IsElevatedAdmin() {
			return i18n.Tr("拖放文件动作（管理员模式下无法接收拖放）"), DropActionLabel(c.dropAction())
		}
		return i18n.Tr("拖放文件动作"), DropActionLabel(c.dropAction())
	case id == setHideToday:
		return i18n.Tr("今日不再显示 (次日自动恢复)"), ""
	case id == setClose:
		return i18n.Tr("关闭悬浮球"), ""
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
	anchor, side := c.layout.TipAnchor(i)
	label, shortcut := c.wheelLabel(c.wheelIDs[i])
	widget.ShowPopupTooltipSide(anchor, label, shortcut, tipSides[side])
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
	case host.EventMouseDown:
		c.rightDown = ev.Button == host.ButtonRight
	case host.EventMouseUp:
		if ev.Button == host.ButtonRight && c.rightDown {
			c.rightDown = false
			c.rightClick()
			return
		}
		if ev.Button != host.ButtonLeft || c.wheelLevel == levelDrop {
			return
		}
		if i := c.layout.SlotAt(pt); i >= 0 {
			c.activate(i)
		}
	}
}

// activate runs wheel slice i. UI thread.
func (c *Controller) activate(i int) {
	id := c.wheelIDs[i]
	switch c.wheelLevel {
	case levelSettings:
		c.runSetting(id)
		return
	case levelDropPick:
		c.closeWheel()
		c.setDropAction(id)
		return
	}
	if id == moreID {
		c.openLevel(levelMore)
		return
	}
	c.closeWheel()
	if c.cb.OnAction != nil {
		c.cb.OnAction(id)
	}
}

// config returns a copy of the ball's settings.
func (c *Controller) config() Config {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg
}

// dropAction is where files dropped on the ball itself go.
func (c *Controller) dropAction() string { return c.config().EffectiveDropAction() }

// runSetting runs a slice of the settings level. UI thread.
func (c *Controller) runSetting(id string) {
	if id == setDropPick {
		c.openLevel(levelDropPick)
		return
	}
	c.closeWheel()
	switch id {
	case setCustomize:
		if c.cb.OnCustomize != nil {
			c.cb.OnCustomize()
		}
	case setHideToday:
		c.mu.Lock()
		c.cfg.HideUntilDate = time.Now().Format("2006-01-02")
		nc := c.cfg
		c.mu.Unlock()
		c.Hide()
		c.configChanged(nc)
	case setClose:
		c.mu.Lock()
		c.cfg.PermanentlyClosed = true
		c.cfg.Enabled = false
		nc := c.cfg
		c.mu.Unlock()
		c.Hide()
		c.configChanged(nc)
	}
}

// setDropAction makes act what files dropped on the ball itself go to. UI thread.
func (c *Controller) setDropAction(act string) {
	c.mu.Lock()
	c.cfg.DropAction = act
	nc := c.cfg
	c.mu.Unlock()
	c.configChanged(nc)
	if c.cb.OnToast != nil {
		c.cb.OnToast(i18n.Tr("拖放默认动作: ") + DropActionLabel(act))
	}
}

func (c *Controller) configChanged(cfg Config) {
	if c.cb.OnConfigChange != nil {
		c.cb.OnConfigChange(cfg)
	}
}

func (c *Controller) renderWheel(cv *gfx.Canvas, now time.Time) bool {
	ww := c.wheel
	// Also once closed: a frame redrawn during the fade-out must not blank it.
	if ww == nil || len(c.layout.Rings) == 0 {
		return false
	}
	th := theme.Current()
	pal := th.Palette
	sc := float32(ww.DPI()) / 96
	o := ww.BoundsPx().Min
	l := c.layout
	cx, cy := float32(l.Center.X-o.X)/sc, float32(l.Center.Y-o.Y)/sc

	// The rings open out from the ball, their slices fading in one after another.
	grow := float32(1)
	animating := false
	if !th.ReducedMotion {
		grow = motion.EaseOutCubic(float32(now.Sub(c.wheelAt)) / float32(wheelPopDur))
		animating = grow < 1
	}
	radii := func(r Ring) (float32, float32) {
		k := (0.8 + 0.2*grow) / sc
		return float32(r.Inner) * k, float32(r.Outer) * k
	}
	paintRingShadows(cv, l, cx, cy, radii, grow)
	cfg := c.config()
	dropAct, quick := cfg.EffectiveDropAction(), cfg.QuickAction()
	// Slices pop in one after another, all within a moment however many there are.
	stagger := min(wheelPopStagger, wheelPopSpread/time.Duration(max(1, len(c.wheelIDs))))

	for i, id := range c.wheelIDs {
		p := float32(1)
		if !th.ReducedMotion {
			t := now.Sub(c.wheelAt) - time.Duration(i)*stagger
			p = motion.EaseOutCubic(float32(t) / float32(wheelPopDur))
			if p < 1 {
				animating = true
			}
			if t <= 0 {
				continue
			}
		}
		hot := i == c.wheelHot
		current := c.wheelLevel == levelDropPick && id == dropAct
		fill, fg := pal.Flyout.WithAlpha(1), pal.Ink
		switch {
		case hot && id == setClose:
			fill, fg = pal.Danger, pal.OnDanger
		case hot:
			fill, fg = pal.Accent, pal.OnAccent
		case current:
			fill, fg = mix(fill, pal.Accent, 0.22), pal.Accent
		case id == quick && c.wheelLevel == levelTools:
			fg = pal.Accent
		}
		in, out := radii(l.RingOf(i))
		paintSlice(cv, l, i, cx, cy, in, out, 1, ToolIcon(id), fill.WithAlpha(fill.A*p), fg.WithAlpha(fg.A*p), 0.7+0.3*p)
	}
	return animating
}

// paintRingShadows draws the soft shadows under wheel l's rings round (cx, cy); radii gives a
// ring's radii on the canvas.
func paintRingShadows(cv *gfx.Canvas, l WheelLayout, cx, cy float32, radii func(Ring) (float32, float32), alpha float32) {
	for _, r := range l.Rings {
		in, out := radii(r)
		lo, hi := r.Start, r.Start+r.Dir*r.Span()
		if r.Full {
			lo, hi = 0, 360
		}
		fillRing(cv, cx, cy+1.5, in, out+1, min(lo, hi), max(lo, hi), gfx.RGBA(0, 0, 0, 0.18*alpha))
	}
}

// paintSlice draws slice i of wheel l round (cx, cy), between radii in and out, with icon ic
// at iconScale of its size; sc scales the gap between slices.
func paintSlice(cv *gfx.Canvas, l WheelLayout, i int, cx, cy, in, out, sc float32, ic icons.ID, fill, fg gfx.Color, iconScale float32) {
	gapDeg := float64(wheelSliceGapDIP*sc) / float64(in+out) * 180 / math.Pi // half the gap, at mid radius
	a, b := l.SliceSpan(i)
	fillRing(cv, cx, cy, in, out, a+gapDeg, b-gapDeg, fill)
	mx, my := polar32(cx, cy, (in+out)/2, l.SliceMid(i))
	s := 18 * sc * iconScale
	icons.Draw(cv, ic, gfx.Rect{X: mx - s/2, Y: my - s/2, W: s, H: s}, fg)
}

// fillRing fills the part of the ring between radii inner and outer around (cx, cy) that runs
// from angle a0 to a1 (degrees counterclockwise from 3 o'clock); a whole ring when they span 360.
func fillRing(cv *gfx.Canvas, cx, cy, inner, outer float32, a0, a1 float64, col gfx.Color) {
	if a1 <= a0 || col.A <= 0 {
		return
	}
	if a1-a0 >= 360 {
		// Two half rings: an arc cannot close on itself.
		fillRing(cv, cx, cy, inner, outer, a0, a0+180, col)
		fillRing(cv, cx, cy, inner, outer, a0+180, a0+360, col)
		return
	}
	fac := cv.D2DFactory()
	if fac == nil {
		return
	}
	geo, err := fac.CreatePathGeometry()
	if err != nil {
		return
	}
	defer com.Release(&geo)
	sink, err := geo.Open()
	if err != nil {
		return
	}
	at := func(r float32, deg float64) com.D2D1_POINT_2F {
		x, y := polar32(cx, cy, r, deg)
		return com.D2D1_POINT_2F{X: x, Y: y}
	}
	size := uint32(com.D2D1_ARC_SIZE_SMALL)
	if a1-a0 > 180 {
		size = com.D2D1_ARC_SIZE_LARGE
	}
	// Counterclockwise in degrees is counterclockwise on screen too (y points down there,
	// and polar32 flips it).
	sink.BeginFigure(at(outer, a0), com.D2D1_FIGURE_BEGIN_FILLED)
	sink.AddArc(&com.D2D1_ARC_SEGMENT{Point: at(outer, a1), Size: com.D2D1_SIZE_F{Width: outer, Height: outer},
		SweepDirection: com.D2D1_SWEEP_DIRECTION_COUNTER_CLOCKWISE, ArcSize: size})
	sink.AddLine(at(inner, a1))
	sink.AddArc(&com.D2D1_ARC_SEGMENT{Point: at(inner, a0), Size: com.D2D1_SIZE_F{Width: inner, Height: inner},
		SweepDirection: com.D2D1_SWEEP_DIRECTION_CLOCKWISE, ArcSize: size})
	sink.EndFigure(com.D2D1_FIGURE_END_CLOSED)
	sink.Close()
	com.Release(&sink)
	cv.DrawPath(geo, col, 0, true)
}

func polar32(cx, cy, r float32, deg float64) (float32, float32) {
	s, c := math.Sincos(deg * math.Pi / 180)
	return cx + r*float32(c), cy - r*float32(s)
}

func (c *Controller) render(cv *gfx.Canvas, _ time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	w, h := cv.Width(), cv.Height()

	c.mu.Lock()
	tucked := c.tucked
	edge := c.tuckEdge
	hovered := c.hovered
	quick := c.cfg.QuickAction()
	c.mu.Unlock()

	// A ball with a quick action is an accent disc showing it; one without is a plain touch
	// button: white rings on a dark glassy disc, the same in either theme.
	if tucked {
		bg, fg := pal.Accent, pal.OnAccent
		if quick == "" {
			bg, fg = ballGlass, gfx.RGBA(255, 255, 255, 1)
		}
		cv.FillRoundedRect(gfx.Rect{W: w, H: h}, w/2, bg) // a pill
		chev := icons.ChevronLeft
		if edge == -1 {
			chev = icons.ChevronRight
		}
		icons.Draw(cv, chev, gfx.Rect{X: (w - 10) * 0.5, Y: (h - 10) * 0.5, W: 10, H: 10}, fg)
		return false
	}

	grow := float32(0)
	if hovered || c.wheelOpen {
		grow = 1
	}
	paintBall(cv, w*0.5, h*0.5, 1, quick, grow, pal)
	return false
}

// paintBall draws the ball round (cx, cy) at scale sc: an accent disc showing quick, its quick
// action, or without one a plain touch button. grow (0..1) swells its middle, on hover.
func paintBall(cv *gfx.Canvas, cx, cy, sc float32, quick string, grow float32, pal theme.Palette) {
	r := float32(BallDIP) / 2 * sc
	cv.FillCircle(cx, cy+1.5*sc, r, gfx.RGBA(0, 0, 0, 0.22))
	if quick == "" {
		white := gfx.RGBA(255, 255, 255, 1)
		cv.FillCircle(cx, cy, r, ballGlass)
		cv.StrokeCircle(cx, cy, r-0.5, white.WithAlpha(0.14), 1)
		cv.FillCircle(cx, cy, (14.5+grow*0.5)*sc, white.WithAlpha(0.16))
		cv.FillCircle(cx, cy, (11.5+grow*0.5)*sc, white.WithAlpha(0.30))
		cv.FillCircle(cx, cy, (8.5+grow)*sc, white.WithAlpha(0.94))
		return
	}
	// A surface ring around an accent disc.
	cv.FillCircle(cx, cy, r, pal.Flyout.WithAlpha(1))
	cv.StrokeCircle(cx, cy, r-0.5, pal.StrokeStrong, 1)
	cv.FillCircle(cx, cy, r-(5-grow)*sc, pal.Accent)
	s := 17 * sc
	icons.Draw(cv, ToolIcon(quick), gfx.Rect{X: cx - s/2, Y: cy - s/2, W: s, H: s}, pal.OnAccent)
}

// ballGlass is the disc of a ball without a quick action, the same in either theme.
var ballGlass = gfx.RGBA(28, 28, 30, 0.74)

// shapeBall clips the ball window to its circle, so the corners around it reach the windows
// below; the tab the ball tucks into at a screen edge keeps its whole rectangle. UI thread.
func shapeBall(w *host.Window) {
	if w == nil || w.Closed() {
		return
	}
	b := w.BoundsPx()
	var rgn uintptr
	if b.Dx() >= b.Dy() {
		rgn, _, _ = procCreateEllipticRgn.Call(0, 0, uintptr(b.Dx()+1), uintptr(b.Dy()+1))
	}
	// On success the window owns the region; none (0) removes the clip.
	if ok, _, _ := procSetWindowRgn.Call(w.HWND(), rgn, 1); ok == 0 && rgn != 0 {
		winapi.DeleteObject.Call(rgn)
	}
}

// HandleDroppedFiles routes files dropped on the ball to the default drop action.
func (c *Controller) HandleDroppedFiles(paths []string) {
	act := c.dropAction()
	if len(paths) > 0 && c.cb.OnDropFiles != nil {
		c.cb.OnDropFiles(paths, act)
	}
}

// tipSides maps a TipSide to where the tooltip goes.
var tipSides = map[TipSide]widget.TooltipSide{
	TipLeft: widget.TooltipLeft, TipRight: widget.TooltipRight, TipAbove: widget.TooltipAbove, TipBelow: widget.TooltipBelow,
}

// mix blends t of b into a, keeping a's alpha.
func mix(a, b gfx.Color, t float32) gfx.Color {
	return gfx.Color{R: a.R + (b.R-a.R)*t, G: a.G + (b.G-a.G)*t, B: a.B + (b.B-a.B)*t, A: a.A}
}
