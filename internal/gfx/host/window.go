//go:build windows

package host

import (
	"fmt"
	"image"
	"log/slog"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/winapi"
)

// HitResult mirrors Win32 WM_NCHITTEST return codes for custom frameless chrome.
type HitResult uintptr

const (
	HitClient      HitResult = 1
	HitCaption     HitResult = 2
	HitMinButton   HitResult = 8
	HitMaxButton   HitResult = 9
	HitLeft        HitResult = 10
	HitRight       HitResult = 11
	HitTop         HitResult = 12
	HitTopLeft     HitResult = 13
	HitTopRight    HitResult = 14
	HitBottom      HitResult = 15
	HitBottomLeft  HitResult = 16
	HitBottomRight HitResult = 17
	HitClose       HitResult = 20
)

// CursorKind identifies standard Win32 cursors.
type CursorKind uint8

const (
	CursorArrow CursorKind = iota
	CursorHand
	CursorIBeam
	CursorSizeNS
	CursorSizeWE
	CursorSizeNWSE
	CursorSizeNESW
	CursorSizeAll
	CursorCross
)

// Modifiers holds keyboard modifier states at the moment of an input event.
type Modifiers struct {
	Shift bool
	Ctrl  bool
	Alt   bool
	Win   bool
}

func currentModifiers() Modifiers {
	down := func(vk uintptr) bool {
		r1, _, _ := winapi.GetKeyState.Call(vk)
		return (int16(r1) & -32768) != 0
	}
	return Modifiers{
		Shift: down(0x10),
		Ctrl:  down(0x11),
		Alt:   down(0x12),
		Win:   down(0x5B) || down(0x5C),
	}
}

// MouseButton identifies mouse buttons.
type MouseButton uint8

const (
	ButtonNone MouseButton = iota
	ButtonLeft
	ButtonRight
	ButtonMiddle
	ButtonX1
	ButtonX2
)

// EventKind categorizes window input & lifecycle events.
type EventKind uint8

const (
	EventMouseMove EventKind = iota
	EventMouseLeave
	EventMouseDown
	EventMouseUp
	EventMouseDoubleClick
	EventMouseWheel
	EventKeyDown
	EventKeyUp
	EventChar
	EventIMEStart
	EventIMEUpdate
	EventIMECommit
	EventIMEEnd
	EventActivate
	EventDeactivate
	EventFocus
	EventBlur
	EventResize
	EventDPIChange
	EventCaptureLost
	EventMoveSizeEnd // the user finished dragging or resizing the window
)

// Event is delivered synchronously on the UI thread to Window.OnEvent.
type Event struct {
	Kind       EventKind
	X, Y       float32 // DIP coordinates in client area
	Button     MouseButton
	WheelDelta int // raw Win32 WHEEL_DELTA units (120 per standard notch)
	Horizontal bool
	VK         uint32
	ScanCode   uint32
	Rune       rune
	Text       string // IME composition or commit text
	CursorPos  int    // IME cursor offset in runes
	Mods       Modifiers
	WidthDIP   float32
	HeightDIP  float32
	DPI        int
}

// WindowConfig configures a DirectComposition GPU window.
type WindowConfig struct {
	Title              string
	BoundsPx           image.Rectangle // optional initial physical screen bounds; if empty and !PopupStyle, centered on cursor monitor
	WidthDIP           int
	HeightDIP          int
	MinWidthDIP        int
	MinHeightDIP       int
	Resizable          bool
	Maximizable        bool
	Frameless          bool
	ToolWindow         bool
	OwnedHidden        bool    // owned by hidden host window: off taskbar while keeping Win11 DWM transitions
	Owner              *Window // owner window instead (takes precedence over OwnedHidden): always stays in front of it
	DisableTransitions bool    // set DWMWA_TRANSITIONS_FORCEDISABLED (for snappy popup menus)
	TopMost            bool
	NoActivate         bool
	NoMouseActivate    bool // clicks neither activate nor raise the window (WM_MOUSEACTIVATE → MA_NOACTIVATE)
	ClickThrough       bool // WS_EX_LAYERED | WS_EX_TRANSPARENT mouse/wheel passthrough overlay
	PopupStyle         bool // WS_POPUP without WS_CAPTION (for floating flyouts/menus/toasts)
	Backdrop           BackdropMode
	Dark               bool
	Round              RoundMode
	OpaqueBg           gfx.Color

	OnHitTest      func(xDIP, yDIP float32) HitResult
	OnRender       func(c *gfx.Canvas, now time.Time) (keepAnimating bool)
	OnEvent        func(ev Event)
	ResizeEdgeDIP  float32 // optional override for Resizable border thickness (default 6 DIP)
	OnDropFiles    func(paths []string)
	OnCloseRequest func() bool // return true to allow closing, false to veto (e.g. hide instead)
	OnDestroy      func()
}

// Window is a GPU-composited Win32 top-level window backed by DirectComposition
// and Direct2D. All methods must be called on the UI thread.
type Window struct {
	cfg WindowConfig

	hwnd      uintptr
	surf      *gfx.Surface
	widthPx   int
	heightPx  int
	dpi       int
	visible   bool
	minimized bool
	maximized bool
	closed    bool

	dirty       bool
	animating   bool
	inDraw      bool
	tracking    bool
	transparent bool
	cursor      CursorKind
	opaqueBg    gfx.Color
	fade        windowFade
	destroyRan  bool

	fullscreen    bool
	customOpacity uint8 // 0 or 255 = opaque; 1..254 = active WS_EX_LAYERED alpha
	fsSavedBounds image.Rectangle
	fsSavedMax    bool
	fsSavedRound  RoundMode
}

const (
	wsOverlapped  = 0x00000000
	wsPopup       = 0x80000000
	wsCaption     = 0x00C00000
	wsSysMenu     = 0x00080000
	wsThickFrame  = 0x00040000
	wsMinimizeBox = 0x00020000
	wsMaximizeBox = 0x00010000
	wsClipSibs    = 0x04000000

	wsExTopMost             = 0x00000008
	wsExToolWindow          = 0x00000080
	wsExNoActivate          = 0x08000000
	wsExNoRedirectionBitmap = 0x00200000

	swHide           = 0
	swShowNormal     = 1
	swShowMinimized  = 2
	swShowMaximized  = 3
	swShowNoActivate = 4
	swShow           = 5
	swRestore        = 9

	swpNoSize       = 0x0001
	swpNoMove       = 0x0002
	swpNoZOrder     = 0x0004
	swpNoActivate   = 0x0010
	swpFrameChanged = 0x0020
	swpShowWindow   = 0x0040
	swpHideWindow   = 0x0080

	hwndTopMost   = ^uintptr(0) // (HWND)-1
	hwndNoTopMost = ^uintptr(1) // (HWND)-2

	smCxFrame        = 32
	smCyFrame        = 33
	smCxPaddedBorder = 92
)

type nccalcsizeParams struct {
	Rgrc  [3]rectW
	Lppos uintptr
}

type minMaxInfo struct {
	Reserved     pointW
	MaxSize      pointW
	MaxPosition  pointW
	MinTrackSize pointW
	MaxTrackSize pointW
}

type trackMouseEventStruct struct {
	Size      uint32
	Flags     uint32
	HwndTrack uintptr
	HoverTime uint32
}

// NewWindow creates a hidden GPU window ready for rendering.
func NewWindow(cfg WindowConfig) (*Window, error) {
	if rt.dev == nil {
		return nil, fmt.Errorf("host.Init must be called before NewWindow")
	}
	if cfg.WidthDIP <= 0 {
		cfg.WidthDIP = 400
	}
	if cfg.HeightDIP <= 0 {
		cfg.HeightDIP = 300
	}

	var style uintptr = wsClipSibs
	if cfg.PopupStyle {
		style |= wsPopup
	} else if cfg.Frameless {
		// On Windows 11 with WS_EX_NOREDIRECTIONBITMAP + DwmExtendFrameIntoClientArea(-1),
		// using WS_OVERLAPPED (without WS_POPUP/WS_CAPTION/WS_SYSMENU) retains Windows 11's
		// native 120Hz DWM open/close transitions, genuine Mica, rounded corners, drop shadow,
		// Aero Snap, and thick-frame resizing with zero ghost native caption buttons.
		// Omit wsMinimizeBox on off-taskbar OwnedHidden/ToolWindow windows so Win+Down never
		// strands them as unreachable Win3.1 iconic tiles.
		style |= wsOverlapped
		if !cfg.OwnedHidden && !cfg.ToolWindow {
			style |= wsMinimizeBox
		}
		if cfg.Resizable {
			style |= wsThickFrame
		}
		if cfg.Maximizable {
			style |= wsMaximizeBox
		}
	} else {
		style |= wsOverlapped | wsCaption | wsSysMenu
		if !cfg.OwnedHidden && !cfg.ToolWindow {
			style |= wsMinimizeBox
		}
		if cfg.Resizable {
			style |= wsThickFrame
		}
		if cfg.Maximizable {
			style |= wsMaximizeBox
		}
	}

	var exStyle uintptr = wsExNoRedirectionBitmap
	if cfg.ToolWindow {
		exStyle |= wsExToolWindow
	}
	if cfg.TopMost {
		exStyle |= wsExTopMost
	}
	if cfg.NoActivate {
		exStyle |= wsExNoActivate
	}

	clsPtr, _ := windows.UTF16PtrFromString(hostWindowClass)
	titlePtr, _ := windows.UTF16PtrFromString(cfg.Title)

	var wa image.Rectangle
	var dpi int
	var initX, initY, wPx, hPx int
	if !cfg.BoundsPx.Empty() {
		wa, dpi = WorkAreaForRect(cfg.BoundsPx)
		if dpi <= 0 {
			dpi = 96
		}
		initX = cfg.BoundsPx.Min.X
		initY = cfg.BoundsPx.Min.Y
		wPx = max(1, cfg.BoundsPx.Dx())
		hPx = max(1, cfg.BoundsPx.Dy())
	} else {
		wa, dpi = WorkAreaForPoint(CursorPos())
		if dpi <= 0 {
			dpi = 96
		}
		wPx = max(1, cfg.WidthDIP*dpi/96)
		hPx = max(1, cfg.HeightDIP*dpi/96)
		if !cfg.PopupStyle && !wa.Empty() {
			initX = wa.Min.X + max(0, (wa.Dx()-wPx)/2)
			initY = wa.Min.Y + max(0, (wa.Dy()-hPx)/2)
		}
	}

	w := &Window{
		cfg:      cfg,
		widthPx:  wPx,
		heightPx: hPx,
		dpi:      dpi,
		dirty:    true,
		opaqueBg: cfg.OpaqueBg,
	}

	var owner uintptr
	if cfg.Owner != nil && !cfg.Owner.closed {
		owner = cfg.Owner.hwnd
	} else if cfg.OwnedHidden && rt.msgHwnd != 0 {
		owner = rt.msgHwnd
	}
	hwnd, _, err := winapi.CreateWindowExW.Call(
		exStyle,
		uintptr(unsafe.Pointer(clsPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		style,
		uintptr(initX), uintptr(initY), uintptr(w.widthPx), uintptr(w.heightPx),
		owner, 0, moduleHandle(), 0,
	)
	if hwnd == 0 {
		return nil, fmt.Errorf("CreateWindowExW: %w", err)
	}
	w.hwnd = hwnd
	rt.windows[hwnd] = w

	if cfg.OnDropFiles != nil {
		if r, _, _ := winapi.IsUserAnAdmin.Call(); r == 0 {
			procDragAcceptFiles.Call(hwnd, 1)
		}
	}
	actualDPI := WindowDPI(hwnd)
	if actualDPI >= 72 {
		w.dpi = actualDPI
	}
	if cfg.BoundsPx.Empty() {
		w.widthPx = max(1, cfg.WidthDIP*w.dpi/96)
		w.heightPx = max(1, cfg.HeightDIP*w.dpi/96)
		if !cfg.PopupStyle && !wa.Empty() {
			initX = wa.Min.X + max(0, (wa.Dx()-w.widthPx)/2)
			initY = wa.Min.Y + max(0, (wa.Dy()-w.heightPx)/2)
			winapi.SetWindowPos.
				Call(hwnd, 0, uintptr(initX), uintptr(initY), uintptr(w.widthPx), uintptr(w.heightPx), swpNoZOrder|swpNoActivate)
		} else {
			winapi.SetWindowPos.
				Call(hwnd, 0, 0, 0, uintptr(w.widthPx), uintptr(w.heightPx), swpNoMove|swpNoZOrder|swpNoActivate)
		}
	} else {
		winapi.SetWindowPos.
			Call(hwnd, 0, uintptr(initX), uintptr(initY), uintptr(w.widthPx), uintptr(w.heightPx), swpNoZOrder|swpNoActivate)
	}

	if cfg.DisableTransitions {
		SetTransitionsDisabled(hwnd, true)
	}
	w.transparent = ApplyChrome(hwnd, cfg.Dark, cfg.Backdrop, cfg.Round, false)
	winapi.
		// Force WM_NCCALCSIZE to apply frameless client dimensions before Surface creation.
		SetWindowPos.
		Call(hwnd, 0, 0, 0, 0, 0, swpFrameChanged|swpNoMove|swpNoSize|swpNoZOrder|swpNoActivate)

	var cr rectW
	procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&cr)))
	cw, ch := int(cr.Right-cr.Left), int(cr.Bottom-cr.Top)
	if cw > 0 && ch > 0 {
		w.widthPx, w.heightPx = cw, ch
	}

	w.surf = gfx.NewSurfaceLazy(rt.dev, hwnd, w.widthPx, w.heightPx, w.dpi)
	if cfg.ClickThrough {
		w.SetClickThrough(true)
	}
	// Keep the window's default Windows IMM32/TSF context attached so Microsoft
	// Pinyin and third-party IMEs activate naturally on WM_SETFOCUS.
	return w, nil
}

func (w *Window) HWND() uintptr         { return w.hwnd }
func (w *Window) Surface() *gfx.Surface { return w.surf }
func (w *Window) DPI() int              { return w.dpi }
func (w *Window) WidthPx() int          { return w.widthPx }
func (w *Window) HeightPx() int         { return w.heightPx }
func (w *Window) WidthDIP() float32     { return float32(w.widthPx) * 96.0 / float32(w.dpi) }
func (w *Window) HeightDIP() float32    { return float32(w.heightPx) * 96.0 / float32(w.dpi) }
func (w *Window) Visible() bool {
	return w != nil && w.visible && !w.Minimized() && !w.closed && w.fade.goal != fadeHide && w.fade.goal != fadeClose
}

// Minimized reports whether the HWND is currently iconic / minimized to the taskbar.
func (w *Window) Minimized() bool {
	if w == nil || w.closed || w.hwnd == 0 {
		return false
	}
	if w.minimized {
		return true
	}
	iconic, _, _ := winapi.IsIconic.Call(w.hwnd)
	return iconic != 0
}

// ActuallyVisible reports whether the underlying HWND is currently shown on screen
// (including while actively fading out).
func (w *Window) ActuallyVisible() bool { return w != nil && w.visible && !w.closed }
func (w *Window) Maximized() bool       { return w.maximized }
func (w *Window) Transparent() bool     { return w.transparent }
func (w *Window) Closed() bool          { return w.closed }

// SetTheme updates DWM dark mode, backdrop material, and opaque fallback color live.
func (w *Window) SetTheme(dark bool, backdrop BackdropMode, opaqueBg gfx.Color) {
	if w == nil || w.closed {
		return
	}
	w.cfg.Dark = dark
	w.cfg.Backdrop = backdrop
	w.opaqueBg = opaqueBg
	w.transparent = ApplyChrome(w.hwnd, dark, backdrop, w.cfg.Round, w.maximized)
	w.Invalidate()
}

// Invalidate marks the window dirty and wakes the VSync clock for the next frame.
func (w *Window) Invalidate() {
	if w == nil || w.closed {
		return
	}
	w.dirty = true
	if w.visible && !w.minimized {
		requestAnyFrame()
	}
}

// CaptureGPU renders the window's exact Direct2D/DirectWrite frame directly
// offscreen into an RGBA image (immune to desktop lock / sandbox BitBlt blackouts).
func (w *Window) CaptureGPU() (*image.RGBA, error) {
	if w.closed || w.surf == nil {
		return nil, fmt.Errorf("window closed")
	}
	cancelIdleGPUSuspend()
	if err := w.surf.Resize(w.widthPx, w.heightPx, w.dpi); err != nil {
		return nil, err
	}
	now := time.Now()
	return w.surf.Capture(w.opaqueBg, func(c *gfx.Canvas) {
		if w.cfg.OnRender != nil {
			w.cfg.OnRender(c, now)
		}
	})
}

// RenderNow synchronously renders one frame immediately (useful before Show so
// the very first visible pixel is already painted with zero flash) and validates
// the HWND client rect so Windows does not post a redundant follow-up WM_PAINT.
func (w *Window) RenderNow() {
	if w.closed || w.surf == nil {
		return
	}
	cancelIdleGPUSuspend()
	keep, lost := w.renderFrame(time.Now())
	if lost {
		recoverDeviceLost()
		w.renderFrame(time.Now())
	}
	if w.hwnd != 0 {
		procValidateRect.Call(w.hwnd, 0)
	}
	if keep {
		requestAnyFrame()
	}
}

// Dirty reports whether the window was invalidated since its last frame was drawn: what it
// shows may then not be what its state now is. UI thread.
func (w *Window) Dirty() bool { return w.dirty }

// Animating reports whether the last frame asked the frame clock for another one. UI thread.
func (w *Window) Animating() bool { return w.animating }

func (w *Window) renderFrame(now time.Time) (keepAnimating, deviceLost bool) {
	if w.closed || w.surf == nil || w.inDraw {
		return false, false
	}
	w.inDraw = true
	defer func() { w.inDraw = false }()

	if err := w.surf.Resize(w.widthPx, w.heightPx, w.dpi); err != nil {
		return false, true
	}
	w.dirty = false
	clearTransparent, bg := w.transparent, w.opaqueBg
	if clearTransparent && w.cfg.Backdrop == BackdropAcrylicBase {
		clearTransparent, bg = false, acrylicBaseTint(bg, w.cfg.Dark)
	}
	c := w.surf.BeginFrame(clearTransparent, bg)
	if w.cfg.OnRender != nil {
		keepAnimating = w.cfg.OnRender(c, now)
	}
	w.animating = keepAnimating
	lost, err := w.surf.EndFrame()
	if err != nil && !lost {
		slog.Warn("end frame", "err", err)
	}
	return keepAnimating, lost
}

// SetTitle updates the native Win32 window title (taskbar / Alt+Tab label).
func (w *Window) SetTitle(title string) {
	if w == nil || w.closed || w.hwnd == 0 {
		return
	}
	w.cfg.Title = title
	if p, err := windows.UTF16PtrFromString(title); err == nil {
		winapi.SetWindowTextW.Call(w.hwnd, uintptr(unsafe.Pointer(p)))
	}
}

func (w *Window) IsFullscreen() bool {
	return w != nil && w.fullscreen
}

// SetFullscreen toggles true borderless monitor fullscreen while preserving and restoring
// the previous windowed bounds, maximized state, and Win11 rounded corners cleanly.
func (w *Window) SetFullscreen(on bool) {
	if w == nil || w.closed || w.hwnd == 0 || w.fullscreen == on {
		return
	}
	if on {
		w.fsSavedMax = w.maximized
		w.fsSavedRound = w.cfg.Round
		if !w.maximized {
			w.fsSavedBounds = w.BoundsPx()
		}
		w.fullscreen = true
		if w.maximized {
			winapi.ShowWindow.Call(w.hwnd, swRestore)
			w.maximized = false
		}
		mon, _ := MonitorBoundsForWindow(w.hwnd)
		w.transparent = ApplyChrome(w.hwnd, w.cfg.Dark, w.cfg.Backdrop, RoundNone, true)
		if !mon.Empty() {
			z := uintptr(0)
			flags := uintptr(swpNoZOrder | swpFrameChanged)
			if w.cfg.TopMost {
				z = hwndTopMost
				flags = swpFrameChanged
			}
			winapi.SetWindowPos.Call(
				w.hwnd, z,
				uintptr(mon.Min.X), uintptr(mon.Min.Y),
				uintptr(mon.Dx()), uintptr(mon.Dy()),
				flags,
			)
		}
		w.Invalidate()
		return
	}
	w.fullscreen = false
	w.cfg.Round = w.fsSavedRound
	w.transparent = ApplyChrome(w.hwnd, w.cfg.Dark, w.cfg.Backdrop, w.cfg.Round, w.fsSavedMax)
	if !w.fsSavedBounds.Empty() {
		winapi.SetWindowPos.Call(
			w.hwnd, 0,
			uintptr(w.fsSavedBounds.Min.X), uintptr(w.fsSavedBounds.Min.Y),
			uintptr(w.fsSavedBounds.Dx()), uintptr(w.fsSavedBounds.Dy()),
			swpNoZOrder|swpFrameChanged,
		)
	}
	if w.fsSavedMax {
		winapi.ShowWindow.Call(w.hwnd, swShowMaximized)
	}
	w.Invalidate()
}

func (w *Window) SetPosition(xPx, yPx int) {
	if w == nil || w.closed {
		return
	}
	winapi.SetWindowPos.
		Call(w.hwnd, 0, uintptr(xPx), uintptr(yPx), 0, 0, swpNoSize|swpNoZOrder|swpNoActivate)
}

func (w *Window) SetBoundsPx(x, y, width, height int) {
	if w.closed {
		return
	}
	if width < 1 {
		width = 1
	}
	if height < 1 {
		height = 1
	}
	winapi.SetWindowPos.
		Call(w.hwnd, 0, uintptr(x), uintptr(y), uintptr(width), uintptr(height), swpNoZOrder|swpNoActivate)
}

func (w *Window) ResizeDIP(widthDIP, heightDIP int) {
	if w.closed {
		return
	}
	wPx := max(1, widthDIP*w.dpi/96)
	hPx := max(1, heightDIP*w.dpi/96)
	winapi.SetWindowPos.
		Call(w.hwnd, 0, 0, 0, uintptr(wPx), uintptr(hPx), swpNoMove|swpNoZOrder|swpNoActivate)
}

// ClientDIPToScreen converts a point of the client area, in DIP, to screen pixels.
func (w *Window) ClientDIPToScreen(xDIP, yDIP float32) image.Point {
	sc := float32(w.dpi) / 96
	pt := struct{ X, Y int32 }{int32(xDIP * sc), int32(yDIP * sc)}
	procClientToScreen.Call(w.hwnd, uintptr(unsafe.Pointer(&pt)))
	return image.Pt(int(pt.X), int(pt.Y))
}

// ClientRectToScreen converts a rectangle of the client area, in DIP, to screen pixels.
func (w *Window) ClientRectToScreen(r gfx.Rect) image.Rectangle {
	return image.Rectangle{Min: w.ClientDIPToScreen(r.X, r.Y), Max: w.ClientDIPToScreen(r.Right(), r.Bottom())}
}

// QueryDropFiles returns the paths a shell drop (an HDROP) carries.
func QueryDropFiles(hDrop uintptr) []string {
	n, _, _ := procDragQueryFileW.Call(hDrop, 0xFFFFFFFF, 0, 0)
	paths := make([]string, 0, n)
	for i := uintptr(0); i < n; i++ {
		cch, _, _ := procDragQueryFileW.Call(hDrop, i, 0, 0)
		if cch == 0 {
			continue
		}
		buf := make([]uint16, cch+1)
		procDragQueryFileW.Call(hDrop, i, uintptr(unsafe.Pointer(&buf[0])), cch+1)
		paths = append(paths, windows.UTF16ToString(buf))
	}
	return paths
}

func (w *Window) BoundsPx() image.Rectangle {
	var r rectW
	winapi.GetWindowRect.
		Call(w.hwnd, uintptr(unsafe.Pointer(&r)))
	return image.Rect(int(r.Left), int(r.Top), int(r.Right), int(r.Bottom))
}

func (w *Window) SetTopMost(on bool) {
	if w == nil || w.closed {
		return
	}
	w.cfg.TopMost = on
	if !on {
		// Guard: calling SetWindowPos(HWND_NOTOPMOST) on a window that is NOT
		// currently WS_EX_TOPMOST promotes it to the top of the normal Z-order!
		ex, _, _ := winapi.GetWindowLongPtrW.Call(w.hwnd, gwlExStyle)
		if (ex & wsExTopMost) == 0 {
			return
		}
		winapi.SetWindowPos.
			Call(w.hwnd, hwndNoTopMost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
		return
	}
	winapi.SetWindowPos.
		Call(w.hwnd, hwndTopMost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
}

//go:noinline
func (w *Window) SetCursor(kind CursorKind) {
	if w == nil || w.closed {
		return
	}
	w.cursor = kind
	w.applyCursor()
}

func (w *Window) applyCursor() {
	var id uintptr = 32512 // IDC_ARROW
	switch w.cursor {
	case CursorHand:
		id = 32649 // IDC_HAND
	case CursorIBeam:
		id = 32513 // IDC_IBEAM
	case CursorSizeNS:
		id = 32645 // IDC_SIZENS
	case CursorSizeWE:
		id = 32644 // IDC_SIZEWE
	case CursorSizeNWSE:
		id = 32642 // IDC_SIZENWSE
	case CursorSizeNESW:
		id = 32643 // IDC_SIZENESW
	case CursorSizeAll:
		id = 32646 // IDC_SIZEALL
	case CursorCross:
		id = 32515 // IDC_CROSS
	}
	h, _, _ := winapi.LoadCursorW.Call(0, id)
	winapi.SetCursor.
		Call(h)
}

// SetResizable dynamically enables or disables interactive edge resizing and adjust edge hit thickness.
func (w *Window) SetResizable(resizable bool, edgeDIP float32) {
	if w == nil || w.closed {
		return
	}
	w.cfg.Resizable = resizable
	if edgeDIP > 0 {
		w.cfg.ResizeEdgeDIP = edgeDIP
	}
}

// SetOpacity adjusts whole-window hardware alpha (255 = fully opaque, <255 enables WS_EX_LAYERED).
func (w *Window) SetOpacity(alpha uint8) {
	if w == nil || w.closed || w.hwnd == 0 {
		return
	}
	w.customOpacity = alpha
	ex, _, _ := winapi.GetWindowLongPtrW.Call(w.hwnd, gwlExStyle)
	if alpha < 255 && alpha > 0 {
		if ex&wsExLayered == 0 {
			winapi.SetWindowLongPtrW.Call(w.hwnd, gwlExStyle, ex|wsExLayered)
		}
		winapi.SetLayeredWindowAttributes.Call(w.hwnd, 0, uintptr(alpha), lwaAlpha)
		return
	}
	w.customOpacity = 255
	if ex&wsExLayered != 0 {
		winapi.SetLayeredWindowAttributes.Call(w.hwnd, 0, 255, lwaAlpha)
		if !w.cfg.ClickThrough && !w.fade.ownsLayered {
			winapi.SetWindowLongPtrW.Call(w.hwnd, gwlExStyle, ex&^wsExLayered)
		}
	}
}

// SetClickThrough enables or disables cross-process mouse & scroll-wheel passthrough
// (WS_EX_LAYERED | WS_EX_TRANSPARENT) while preserving full DirectComposition rendering.
func (w *Window) SetClickThrough(on bool) {
	if w == nil || w.closed || w.hwnd == 0 {
		return
	}
	w.cfg.ClickThrough = on
	const wsExTransparent = 0x00000020
	ex, _, _ := winapi.GetWindowLongPtrW.Call(w.hwnd, gwlExStyle)
	alpha := w.customOpacity
	if alpha == 0 {
		alpha = 255
	}
	if on {
		ex |= wsExLayered | wsExTransparent | wsExNoActivate
		winapi.SetWindowLongPtrW.
			Call(w.hwnd, gwlExStyle, ex)
		winapi.SetLayeredWindowAttributes.
			Call(w.hwnd, 0, uintptr(alpha), lwaAlpha)
	} else {
		ex &^= wsExTransparent | wsExNoActivate
		if !w.fade.ownsLayered && alpha == 255 {
			ex &^= wsExLayered
		}
		winapi.SetWindowLongPtrW.
			Call(w.hwnd, gwlExStyle, ex)
	}
}

//go:noinline
func (w *Window) SetCapture() { procSetCapture.Call(w.hwnd) }

// HasCapture reports whether the window has captured the mouse: something in it is being
// dragged, and gets the pointer wherever it goes until it is let go.
func (w *Window) HasCapture() bool {
	if w == nil || w.closed {
		return false
	}
	r, _, _ := procGetCapture.Call()
	return r != 0 && r == uintptr(w.hwnd)
}

//go:noinline
func (w *Window) ReleaseCapture() {
	winapi.ReleaseCapture.Call()
}

func (w *Window) SetIMEEnabled(enabled bool) {
	if w != nil && !w.closed {
		SetIMEEnabled(w.hwnd, enabled)
	}
}

func (w *Window) SetIMECaretDIP(xDIP, yDIP, lineHDIP float32) {
	if w == nil || w.closed {
		return
	}
	scale := float32(w.dpi) / 96.0
	SetIMECaret(w.hwnd, int32(xDIP*scale), int32(yDIP*scale), int32(lineHDIP*scale))
}

func (w *Window) CancelIME() {
	if w != nil && !w.closed {
		CancelIMEComposition(w.hwnd)
	}
}

// Show renders an initial frame BEFORE revealing the window so there is zero
// uninitialized flash, then shows (and optionally activates) the window.
func (w *Window) Show(activate bool) {
	if w == nil || w.closed {
		return
	}
	cancelIdleGPUSuspend()
	w.cancelFadeToSolid()
	wasVisible := w.visible
	wasMin := w.Minimized()
	w.visible = true
	w.minimized = false
	if wasMin {
		winapi.ShowWindow.
			Call(w.hwnd, swRestore)
	}
	w.RenderNow()
	if !wasVisible && !wasMin {
		winapi.
			// Wait for DWM to latch the freshly committed DirectComposition frame
			// before ShowWindow starts the Windows 11 transition (zero blank-frame flash).
			DwmFlush.
			Call()
	}
	if activate && !w.cfg.NoActivate {
		if !wasMin {
			winapi.ShowWindow.
				Call(w.hwnd, swShow)
		}
		ForceForeground(w.hwnd)
	} else if !wasMin {
		winapi.ShowWindow.
			Call(w.hwnd, swShowNoActivate)
	}
	if w.animating || w.dirty {
		requestAnyFrame()
	}
}

func (w *Window) Hide() {
	if w == nil || w.closed {
		return
	}
	w.cancelFadeForHide()
	w.visible = false
	w.animating = false
	hideWindow(w.hwnd)
	scheduleIdleGPUSuspend()
}

func (w *Window) Activate() {
	if w == nil || w.closed {
		return
	}
	if w.minimized {
		winapi.ShowWindow.
			Call(w.hwnd, swRestore)
		w.minimized = false
	}
	w.Show(true)
}

func (w *Window) Minimize() {
	if w == nil || w.closed || w.cfg.OwnedHidden || w.cfg.ToolWindow || w.cfg.PopupStyle {
		return
	}
	w.minimized = true
	winapi.ShowWindow.
		Call(w.hwnd, swShowMinimized)
}

func (w *Window) ToggleMaximize() {
	if w.closed || !w.cfg.Maximizable {
		return
	}
	if w.maximized {
		winapi.ShowWindow.
			Call(w.hwnd, swRestore)
	} else {
		winapi.ShowWindow.
			Call(w.hwnd, swShowMaximized)
	}
}

// BeginDrag initiates a native Windows title-bar drag (supporting Aero Snap).

func (w *Window) runDestroyOnce() {
	if w == nil || w.destroyRan {
		return
	}
	w.destroyRan = true
	if w.cfg.OnDestroy != nil {
		w.cfg.OnDestroy()
	}
}

func (w *Window) Close() {
	if w == nil || w.closed {
		return
	}
	w.fade.active = false
	w.fade.goal = fadeNone
	w.fade.onDone = nil
	w.closed = true
	w.visible = false
	w.animating = false
	hwnd := w.hwnd
	// Keep rt.windows[hwnd] mapped during DestroyWindow so WM_DESTROY runs OnDestroy
	// while w.surf is still valid, then clean up deterministically.
	if hwnd != 0 {
		winapi.DestroyWindow.
			Call(hwnd)
	}
	w.runDestroyOnce()
	delete(rt.windows, hwnd)
	w.hwnd = 0
	if w.surf != nil {
		w.surf.Close()
		w.surf = nil
	}
	scheduleIdleGPUSuspend()
}

func (w *Window) toDIP(px int32) float32 {
	return float32(px) * 96.0 / float32(w.dpi)
}

func ptrFromLP[T any](lp uintptr) *T { return (*T)(unsafe.Add(unsafe.Pointer(nil), lp)) }

func signedLoWord(lp uintptr) int32 { return int32(int16(lp & 0xFFFF)) }
func signedHiWord(lp uintptr) int32 { return int32(int16((lp >> 16) & 0xFFFF)) }

func (w *Window) emit(ev Event) {
	if w.cfg.OnEvent != nil && !w.closed {
		w.cfg.OnEvent(ev)
	}
}

func hostWndProc(hwnd, msg, wp, lp uintptr) uintptr {
	w := rt.windows[hwnd]
	if w == nil {
		r1, _, _ := winapi.DefWindowProcW.Call(hwnd, msg, wp, lp)
		return r1
	}

	switch uint32(msg) {
	case wmEraseBkgnd:
		return 1

	case wmNCActivate:
		if w.cfg.Frameless && !w.cfg.PopupStyle {
			// Pass -1 in lParam to prevent Win32 from flashing a classic titlebar frame.
			r1, _, _ := winapi.DefWindowProcW.Call(hwnd, msg, wp, ^uintptr(0))
			return r1
		}

	case wmNCCalcSize:
		if wp != 0 && w.cfg.Frameless && !w.cfg.PopupStyle {
			p := ptrFromLP[nccalcsizeParams](lp)
			zoomed, _, _ := winapi.IsZoomed.Call(hwnd)
			if zoomed != 0 {
				// Inset maximized window by the hidden thick frame so edges align with work area.
				fx, _, _ := procGetSystemMetricsForDpi.Call(smCxFrame, uintptr(w.dpi))
				fy, _, _ := procGetSystemMetricsForDpi.Call(smCyFrame, uintptr(w.dpi))
				pad, _, _ := procGetSystemMetricsForDpi.Call(smCxPaddedBorder, uintptr(w.dpi))
				bx, by := int32(fx+pad), int32(fy+pad)
				p.Rgrc[0].Left += bx
				p.Rgrc[0].Right -= bx
				p.Rgrc[0].Top += by
				p.Rgrc[0].Bottom -= by
			}
			// Argus-style draw_before_resize: resize swapchain & paint BEFORE
			// Windows commits the new window rectangle, eliminating resize flash!
			newW := int(p.Rgrc[0].Right - p.Rgrc[0].Left)
			newH := int(p.Rgrc[0].Bottom - p.Rgrc[0].Top)
			iconic, _, _ := winapi.IsIconic.Call(hwnd)
			if w.visible && iconic == 0 && w.surf != nil && newW > 0 && newH > 0 && (newW != w.widthPx || newH != w.heightPx) {
				w.widthPx = newW
				w.heightPx = newH
				w.emit(Event{Kind: EventResize, WidthDIP: w.WidthDIP(), HeightDIP: w.HeightDIP(), DPI: w.dpi})
				w.RenderNow()
			}
			return 0
		}

	case wmNCHitTest:
		if w.cfg.Frameless {
			pt := pointW{X: signedLoWord(lp), Y: signedHiWord(lp)}
			winapi.ScreenToClient.
				Call(hwnd, uintptr(unsafe.Pointer(&pt)))
			xDIP, yDIP := w.toDIP(pt.X), w.toDIP(pt.Y)
			// Resize border hit-test when resizable and neither maximized nor fullscreen.
			if w.cfg.Resizable && !w.maximized && !w.fullscreen {
				edge := w.cfg.ResizeEdgeDIP
				if edge <= 0 {
					edge = 6
				}
				wd, hd := w.WidthDIP(), w.HeightDIP()
				left, right := xDIP < edge, xDIP >= wd-edge
				top, bottom := yDIP < edge, yDIP >= hd-edge
				switch {
				case top && left:
					return uintptr(HitTopLeft)
				case top && right:
					return uintptr(HitTopRight)
				case bottom && left:
					return uintptr(HitBottomLeft)
				case bottom && right:
					return uintptr(HitBottomRight)
				case top:
					return uintptr(HitTop)
				case bottom:
					return uintptr(HitBottom)
				case left:
					return uintptr(HitLeft)
				case right:
					return uintptr(HitRight)
				}
			}
			if w.cfg.OnHitTest != nil {
				return uintptr(w.cfg.OnHitTest(xDIP, yDIP))
			}
			return uintptr(HitClient)
		}

	case wmGetMinMaxInfo:
		if w.cfg.MinWidthDIP > 0 || w.cfg.MinHeightDIP > 0 {
			mmi := ptrFromLP[minMaxInfo](lp)
			if w.cfg.MinWidthDIP > 0 {
				mmi.MinTrackSize.X = int32(w.cfg.MinWidthDIP * w.dpi / 96)
			}
			if w.cfg.MinHeightDIP > 0 {
				mmi.MinTrackSize.Y = int32(w.cfg.MinHeightDIP * w.dpi / 96)
			}
			return 0
		}

	case wmSize:
		const sizeMinimized = 1
		const sizeMaximized = 2
		w.minimized = wp == sizeMinimized
		wasMax := w.maximized
		w.maximized = wp == sizeMaximized
		if wasMax != w.maximized {
			w.transparent = ApplyChrome(hwnd, w.cfg.Dark, w.cfg.Backdrop, w.cfg.Round, w.maximized)
		}
		nw, nh := int(lp&0xFFFF), int((lp>>16)&0xFFFF)
		if !w.minimized && nw > 0 && nh > 0 && (nw != w.widthPx || nh != w.heightPx) {
			w.widthPx, w.heightPx = nw, nh
			w.emit(Event{Kind: EventResize, WidthDIP: w.WidthDIP(), HeightDIP: w.HeightDIP(), DPI: w.dpi})
			if w.visible {
				w.RenderNow()
			}
		}
		return 0

	case wmExitSizeMove:
		w.emit(Event{Kind: EventMoveSizeEnd})
		return 0

	case wmDPIChanged:
		newDPI := int((wp >> 16) & 0xFFFF)
		if newDPI >= 72 {
			w.dpi = newDPI
			suggested := ptrFromLP[rectW](lp)
			winapi.SetWindowPos.
				Call(hwnd, 0,
					uintptr(suggested.Left), uintptr(suggested.Top),
					uintptr(suggested.Right-suggested.Left), uintptr(suggested.Bottom-suggested.Top),
					swpNoZOrder|swpNoActivate,
				)
			w.emit(Event{Kind: EventDPIChange, DPI: w.dpi, WidthDIP: w.WidthDIP(), HeightDIP: w.HeightDIP()})
			w.Invalidate()
		}
		return 0

	case wmPaint:
		var ps paintStruct
		winapi.BeginPaint.
			Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		winapi.EndPaint.
			Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		// Hidden windows acknowledge WM_PAINT without waking GPU.
		if w.visible && !w.minimized {
			w.Invalidate()
		}
		return 0

	case wmSetCursor:
		if (lp & 0xFFFF) == uintptr(HitClient) {
			w.applyCursor()
			return 1
		}

	case wmMouseMove:
		// A private desktop has no cursor, so Windows would answer every move with a mouse
		// leave at once; there tests post WM_MOUSELEAVE themselves.
		if !w.tracking && !privDesk.on.Load() {
			tme := trackMouseEventStruct{
				Size:      uint32(unsafe.Sizeof(trackMouseEventStruct{})),
				Flags:     0x00000002, // TME_LEAVE
				HwndTrack: hwnd,
			}
			procTrackMouseEvent.Call(uintptr(unsafe.Pointer(&tme)))
			w.tracking = true
		}
		w.emit(Event{
			Kind: EventMouseMove,
			X:    w.toDIP(signedLoWord(lp)),
			Y:    w.toDIP(signedHiWord(lp)),
			Mods: currentModifiers(),
		})
		return 0

	case wmMouseLeave:
		w.tracking = false
		w.emit(Event{Kind: EventMouseLeave})
		return 0

	case wmMouseActivate:
		if w.cfg.NoMouseActivate {
			const maNoActivate = 3
			return maNoActivate
		}

	case wmLButtonDown:
		w.emit(Event{Kind: EventMouseDown, Button: ButtonLeft, X: w.toDIP(signedLoWord(lp)), Y: w.toDIP(signedHiWord(lp)), Mods: currentModifiers()})
		return 0
	case wmLButtonUp:
		w.emit(Event{Kind: EventMouseUp, Button: ButtonLeft, X: w.toDIP(signedLoWord(lp)), Y: w.toDIP(signedHiWord(lp)), Mods: currentModifiers()})
		return 0
	case wmLButtonDblClk:
		w.emit(Event{Kind: EventMouseDoubleClick, Button: ButtonLeft, X: w.toDIP(signedLoWord(lp)), Y: w.toDIP(signedHiWord(lp)), Mods: currentModifiers()})
		return 0
	case wmRButtonDown:
		w.emit(Event{Kind: EventMouseDown, Button: ButtonRight, X: w.toDIP(signedLoWord(lp)), Y: w.toDIP(signedHiWord(lp)), Mods: currentModifiers()})
		return 0
	case wmRButtonUp:
		w.emit(Event{Kind: EventMouseUp, Button: ButtonRight, X: w.toDIP(signedLoWord(lp)), Y: w.toDIP(signedHiWord(lp)), Mods: currentModifiers()})
		return 0
	case wmMButtonDown:
		w.emit(Event{Kind: EventMouseDown, Button: ButtonMiddle, X: w.toDIP(signedLoWord(lp)), Y: w.toDIP(signedHiWord(lp)), Mods: currentModifiers()})
		return 0
	case wmMButtonUp:
		w.emit(Event{Kind: EventMouseUp, Button: ButtonMiddle, X: w.toDIP(signedLoWord(lp)), Y: w.toDIP(signedHiWord(lp)), Mods: currentModifiers()})
		return 0
	case 0x020B: // WM_XBUTTONDOWN
		btn := ButtonX1
		if ((wp >> 16) & 0xFFFF) == 2 {
			btn = ButtonX2
		}
		w.emit(Event{Kind: EventMouseDown, Button: btn, X: w.toDIP(signedLoWord(lp)), Y: w.toDIP(signedHiWord(lp)), Mods: currentModifiers()})
		return 1
	case 0x020C: // WM_XBUTTONUP
		btn := ButtonX1
		if ((wp >> 16) & 0xFFFF) == 2 {
			btn = ButtonX2
		}
		w.emit(Event{Kind: EventMouseUp, Button: btn, X: w.toDIP(signedLoWord(lp)), Y: w.toDIP(signedHiWord(lp)), Mods: currentModifiers()})
		return 1

	case 0x0215: // WM_CAPTURECHANGED
		w.emit(Event{Kind: EventCaptureLost})
		return 0

	case wmMouseWheel, wmMouseHWheel:
		pt := pointW{X: signedLoWord(lp), Y: signedHiWord(lp)}
		winapi.ScreenToClient.
			Call(hwnd, uintptr(unsafe.Pointer(&pt)))
		delta := int(int16((wp >> 16) & 0xFFFF))
		w.emit(Event{
			Kind:       EventMouseWheel,
			X:          w.toDIP(pt.X),
			Y:          w.toDIP(pt.Y),
			WheelDelta: delta,
			Horizontal: uint32(msg) == wmMouseHWheel,
			Mods:       currentModifiers(),
		})
		return 0

	case wmKeyDown, wmSysKeyDown:
		// VK_PROCESSKEY (0xE5) means the IME consumed this keystroke; let DefWindowProc handle it.
		if uint32(wp) == 0xE5 {
			break
		}
		w.emit(Event{
			Kind:     EventKeyDown,
			VK:       uint32(wp),
			ScanCode: uint32((lp >> 16) & 0xFF),
			Mods:     currentModifiers(),
		})
		if uint32(msg) == wmKeyDown {
			return 0
		}

	case wmKeyUp, wmSysKeyUp:
		if uint32(wp) == 0xE5 {
			break
		}
		w.emit(Event{
			Kind:     EventKeyUp,
			VK:       uint32(wp),
			ScanCode: uint32((lp >> 16) & 0xFF),
			Mods:     currentModifiers(),
		})
		if uint32(msg) == wmKeyUp {
			return 0
		}

	case wmChar:
		w.emit(Event{Kind: EventChar, Rune: rune(wp), Mods: currentModifiers()})
		return 0

	case wmIMESetContext:
		// Hide the legacy floating GDI composition box (we paint inline pre-edit text
		// with DirectWrite), while keeping the modern Win11 candidate list active.
		lp &^= iscShowUICompositionWindow
		r1, _, _ := winapi.DefWindowProcW.Call(hwnd, msg, wp, lp)
		return r1

	case wmIMEStartComposition:
		w.emit(Event{Kind: EventIMEStart})
		return 0

	case wmIMEComposition:
		if lp == 0 {
			w.emit(Event{Kind: EventIMEUpdate, Text: "", CursorPos: 0})
			break
		}
		if lp&(gcsResultStr|gcsCompStr) != 0 {
			comp, cursor, hasComp, result, hasResult := readIMEComposition(hwnd, lp)
			if hasResult {
				w.emit(Event{Kind: EventIMECommit, Text: result})
			}
			if hasComp {
				w.emit(Event{Kind: EventIMEUpdate, Text: comp, CursorPos: cursor})
			}
			return 0
		}

	case wmIMEEndComposition:
		w.emit(Event{Kind: EventIMEEnd})
		// Fall through to DefWindowProcW so TSF/IMM finalizes candidate UI cleanly.

	case wmActivate:
		if (wp & 0xFFFF) == 0 {
			w.emit(Event{Kind: EventDeactivate})
		} else {
			w.emit(Event{Kind: EventActivate})
		}
		// Fall through to DefWindowProcW so Windows activates keyboard focus & TSF IME.

	case wmSetFocus:
		w.emit(Event{Kind: EventFocus})
		// Fall through to DefWindowProcW so Windows TSF (Microsoft Pinyin) attaches to hwnd.

	case wmKillFocus:
		w.emit(Event{Kind: EventBlur})
		// Fall through to DefWindowProcW so Windows TSF detaches cleanly.

	case wmClose:
		if w.cfg.OnCloseRequest != nil && !w.cfg.OnCloseRequest() {
			return 0
		}
		w.Close()
		return 0

	case 0x0233: // WM_DROPFILES
		if wp != 0 {
			defer procDragFinish.Call(wp)
			if w.cfg.OnDropFiles != nil {
				if paths := QueryDropFiles(wp); len(paths) > 0 {
					w.cfg.OnDropFiles(paths)
				}
			}
		}
		return 0

	case wmDestroy:
		w.runDestroyOnce()
		delete(rt.windows, hwnd)
		return 0
	}

	r1, _, _ := winapi.DefWindowProcW.Call(hwnd, msg, wp, lp)
	return r1
}
