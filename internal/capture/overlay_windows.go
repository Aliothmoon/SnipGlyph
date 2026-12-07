//go:build windows

package capture

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/tailscale/win"
	"golang.org/x/sys/windows"

	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
)

var (
	// ErrCanceled means the user dismissed the overlay (Esc, right click,
	// switching away) or the context was cancelled.
	ErrCanceled = errors.New("capture canceled")
	// ErrBusy means another selection is already on screen.
	ErrBusy = errors.New("capture already in progress")
)

// Shot is the selected region.
type Shot struct {
	Bounds Rect   // in screen coordinates (physical pixels)
	Pix    []byte // BGRA, top-down, Bounds.Dx()*Bounds.Dy()*4 bytes
}

var busy sync.Mutex

// Select freezes the screen and blocks until the user picks a region or
// cancels. It runs the overlay on its own OS thread, so it may be called
// from any goroutine except the UI thread of a message loop it would stall.
func Select(ctx context.Context) (Shot, error) {
	if !busy.TryLock() {
		return Shot{}, ErrBusy
	}
	defer busy.Unlock()
	type result struct {
		s   Shot
		err error
	}
	ch := make(chan result, 1)
	go func() {
		// Never unlocked: the thread dies with the goroutine, taking its DPI
		// awareness override with it.
		runtime.LockOSThread()
		s, err := run(ctx)
		ch <- result{s, err}
	}()
	r := <-ch
	return r.s, r.err
}

var (
	user32                           = windows.NewLazySystemDLL("user32.dll")
	procSetThreadDpiAwarenessContext = user32.NewProc("SetThreadDpiAwarenessContext")
	procTranslateMessage             = user32.NewProc("TranslateMessage")
	procSetTimer                     = user32.NewProc("SetTimer")
	procKillTimer                    = user32.NewProc("KillTimer")
)

const (
	dpiAwarenessPerMonitorV2 = ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 (-4)
	clickSlop                = 3           // px the mouse may move and still count as a click
	animTimerID              = 1
	snapGlideDur             = 85 * time.Millisecond
)

var (
	classOnce   sync.Once
	className16 *uint16
	classErr    error
	wndProcCB   = syscall.NewCallback(wndProc)
	current     *overlay // the overlay on screen; set only on its thread
)

type overlay struct {
	hwnd win.HWND
	f    *frame
	lay  layout
	vs   Rect // virtual screen in screen coordinates

	dpi    int
	scale  float32
	border int
	th     *theme.Theme

	// Direct2D / DirectWrite resources for Fluent HUD, border & magnifier.
	d2dFactory *com.ID2D1Factory1
	dwFactory  *com.IDWriteFactory
	rt         *com.ID2D1DCRenderTarget
	brush      *com.ID2D1SolidColorBrush
	tfMono     *com.IDWriteTextFormat
	tfSmall    *com.IDWriteTextFormat
	tabular    *com.IDWriteTypography
	scratch    dib
	scratchW   int
	scratchH   int

	pressed, dragging bool
	pressX, pressY    int
	mouseX, mouseY    int
	hasMouse          bool
	chain             []Rect // hover candidates, smallest first
	level             int    // index into chain, changed by the wheel
	sel               Rect   // logical selection rectangle, client coordinates

	// Smoothly interpolated visual rectangle for window-snap glide.
	dispL, dispT, dispR, dispB motion.FloatTween
	dispInit                   bool
	lastPaintedSel             Rect
	lastPaintedLoupe           Rect
	animTimerOn                bool

	done     bool
	canceled bool
	result   Rect
}

func run(ctx context.Context) (Shot, error) {
	// Physical pixels everywhere, whatever the process manifest says.
	procSetThreadDpiAwarenessContext.Call(dpiAwarenessPerMonitorV2)

	vs := Rect{
		Left: int(win.GetSystemMetrics(win.SM_XVIRTUALSCREEN)),
		Top:  int(win.GetSystemMetrics(win.SM_YVIRTUALSCREEN)),
	}
	vs.Right = vs.Left + int(win.GetSystemMetrics(win.SM_CXVIRTUALSCREEN))
	vs.Bottom = vs.Top + int(win.GetSystemMetrics(win.SM_CYVIRTUALSCREEN))

	f, err := grab(vs)
	if err != nil {
		return Shot{}, err
	}
	defer f.close()
	o := &overlay{
		f:   f,
		lay: collectLayout(vs),
		vs:  vs,
		th:  theme.Current(),
	}

	if err := registerClass(); err != nil {
		return Shot{}, err
	}
	current = o
	defer func() { current = nil }()
	o.hwnd = win.CreateWindowEx(win.WS_EX_TOPMOST|win.WS_EX_TOOLWINDOW, className16, nil, win.WS_POPUP,
		int32(vs.Left), int32(vs.Top), int32(vs.Dx()), int32(vs.Dy()), 0, 0, win.GetModuleHandle(nil), nil)
	if o.hwnd == 0 {
		return Shot{}, fmt.Errorf("CreateWindowEx: %w", windows.GetLastError())
	}
	o.dpi = int(win.GetDpiForWindow(o.hwnd))
	if o.dpi < 72 {
		o.dpi = 96
	}
	o.scale = float32(o.dpi) / 96.0
	o.border = max(2, int(2*o.scale+0.5))
	o.initD2D()
	defer o.closeD2D()

	var pt win.POINT
	win.GetCursorPos(&pt)
	mx, my := min(max(int(pt.X)-vs.Left, 0), f.w-1), min(max(int(pt.Y)-vs.Top, 0), f.h-1)
	o.mouseX, o.mouseY, o.hasMouse = mx, my, true
	o.hover(mx, my)

	win.ShowWindow(o.hwnd, win.SW_SHOW)
	win.SetForegroundWindow(o.hwnd)
	stop := context.AfterFunc(ctx, func() { win.PostMessage(o.hwnd, win.WM_CLOSE, 0, 0) })
	defer stop()

	var msg win.MSG
	for win.GetMessage(&msg, 0, 0, 0) > 0 {
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		win.DispatchMessage(&msg)
	}

	if err := ctx.Err(); err != nil {
		return Shot{}, err
	}
	if o.canceled || o.result.Empty() {
		return Shot{}, ErrCanceled
	}
	return Shot{Bounds: o.result.Add(vs.Left, vs.Top), Pix: f.crop(o.result)}, nil
}

func (o *overlay) initD2D() {
	var err error
	if o.d2dFactory, err = com.D2D1CreateFactory1(com.D2D1_FACTORY_TYPE_SINGLE_THREADED); err != nil {
		return
	}
	if o.dwFactory, err = com.DWriteCreateFactory(com.DWRITE_FACTORY_TYPE_SHARED); err != nil {
		return
	}
	props := com.D2D1_RENDER_TARGET_PROPERTIES{
		Type: 0,
		PixelFormat: com.D2D1_PIXEL_FORMAT{
			Format:    com.DXGI_FORMAT_B8G8R8A8_UNORM,
			AlphaMode: com.D2D1_ALPHA_MODE_IGNORE,
		},
		DpiX: 96, // work directly in physical pixel coords for pixel-exact capture
		DpiY: 96,
	}
	if o.rt, err = o.d2dFactory.CreateDCRenderTarget(&props); err != nil {
		return
	}
	o.rt.SetAntialiasMode(com.D2D1_ANTIALIAS_MODE_PER_PRIMITIVE)
	o.rt.SetTextAntialiasMode(com.D2D1_TEXT_ANTIALIAS_MODE_GRAYSCALE)
	o.brush, _ = o.rt.CreateSolidColorBrush(com.D2D1_COLOR_F{A: 1})
	o.tfMono, _ = o.dwFactory.CreateTextFormat(o.th.FontMono, com.DWRITE_FONT_WEIGHT_MEDIUM, com.DWRITE_FONT_STYLE_NORMAL, com.DWRITE_FONT_STRETCH_NORMAL, 12.0*o.scale, "en-US")
	if o.tfMono != nil {
		o.tfMono.SetTextAlignment(com.DWRITE_TEXT_ALIGNMENT_CENTER)
		o.tfMono.SetParagraphAlignment(com.DWRITE_PARAGRAPH_ALIGNMENT_CENTER)
	}
	o.tfSmall, _ = o.dwFactory.CreateTextFormat(o.th.FontMono, com.DWRITE_FONT_WEIGHT_REGULAR, com.DWRITE_FONT_STYLE_NORMAL, com.DWRITE_FONT_STRETCH_NORMAL, 10.5*o.scale, "en-US")
	if o.tfSmall != nil {
		o.tfSmall.SetTextAlignment(com.DWRITE_TEXT_ALIGNMENT_LEADING)
		o.tfSmall.SetParagraphAlignment(com.DWRITE_PARAGRAPH_ALIGNMENT_CENTER)
	}
	if typo, err := o.dwFactory.CreateTypography(); err == nil {
		typo.AddFontFeature(com.DWRITE_FONT_FEATURE_TAG_TABULAR_FIGURES, 1)
		o.tabular = typo
	}
}

func (o *overlay) closeD2D() {
	o.stopAnimTimer()
	o.scratch.close()
	com.Release(&o.tabular)
	com.Release(&o.tfSmall)
	com.Release(&o.tfMono)
	com.Release(&o.brush)
	com.Release(&o.rt)
	com.Release(&o.dwFactory)
	com.Release(&o.d2dFactory)
}

func (o *overlay) ensureScratch(ref win.HDC, w, h int) bool {
	if w <= o.scratchW && h <= o.scratchH && o.scratch.dc != 0 {
		return true
	}
	o.scratch.close()
	nw := max(w, o.scratchW)
	nh := max(h, o.scratchH)
	if err := o.scratch.init(ref, nw, nh); err != nil {
		o.scratchW, o.scratchH = 0, 0
		return false
	}
	o.scratchW, o.scratchH = nw, nh
	return true
}

func registerClass() error {
	classOnce.Do(func() {
		initCaptureCursors()
		hCur := curHiCrosshair
		if hCur == 0 {
			hCur = win.LoadCursor(0, win.MAKEINTRESOURCE(win.IDC_CROSS))
		}
		className16, _ = windows.UTF16PtrFromString("SnipGlyphCapture")
		wc := win.WNDCLASSEX{
			LpfnWndProc:   wndProcCB,
			HInstance:     win.GetModuleHandle(nil),
			HCursor:       hCur,
			LpszClassName: className16,
		}
		wc.CbSize = uint32(unsafe.Sizeof(wc))
		if win.RegisterClassEx(&wc) == 0 {
			classErr = fmt.Errorf("RegisterClassEx: %w", windows.GetLastError())
		}
	})
	return classErr
}

func wndProc(hwnd win.HWND, msg uint32, wParam, lParam uintptr) uintptr {
	o := current
	if o == nil || o.hwnd != hwnd {
		return win.DefWindowProc(hwnd, msg, wParam, lParam)
	}
	x, y := int(int16(lParam&0xFFFF)), int(int16(lParam>>16&0xFFFF))
	switch msg {
	case win.WM_PAINT:
		o.paint()
		return 0
	case win.WM_ERASEBKGND:
		return 1
	case win.WM_TIMER:
		if wParam == animTimerID {
			o.tickAnim()
		}
		return 0
	case win.WM_MOUSEMOVE:
		o.mouseMove(x, y)
		return 0
	case win.WM_LBUTTONDOWN:
		o.pressed, o.dragging = true, false
		o.pressX, o.pressY = x, y
		win.SetCapture(hwnd)
		return 0
	case win.WM_LBUTTONUP:
		if !o.pressed {
			return 0
		}
		o.pressed = false
		win.ReleaseCapture()
		if !o.sel.Empty() {
			o.finish(o.sel)
		}
		return 0
	case win.WM_RBUTTONUP:
		o.cancel()
		return 0
	case win.WM_KEYDOWN:
		if wParam == win.VK_ESCAPE {
			o.cancel()
		}
		return 0
	case win.WM_MOUSEWHEEL:
		if !o.dragging {
			delta := int16(wParam >> 16 & 0xFFFF)
			step := 1
			if delta < 0 {
				step = -1
			}
			o.setSel(o.pick(o.level+step), true)
		}
		return 0
	case win.WM_ACTIVATE:
		if wParam&0xFFFF == win.WA_INACTIVE {
			o.cancel()
		}
		return 0
	case win.WM_DPICHANGED:
		return 0
	case win.WM_CLOSE:
		o.cancel()
		return 0
	case win.WM_DESTROY:
		o.stopAnimTimer()
		win.PostQuitMessage(0)
		return 0
	}
	return win.DefWindowProc(hwnd, msg, wParam, lParam)
}

func (o *overlay) startAnimTimer() {
	if !o.animTimerOn && o.hwnd != 0 {
		procSetTimer.Call(uintptr(o.hwnd), animTimerID, 8, 0) // ~120Hz cadence during glide
		o.animTimerOn = true
	}
}

func (o *overlay) stopAnimTimer() {
	if o.animTimerOn && o.hwnd != 0 {
		procKillTimer.Call(uintptr(o.hwnd), animTimerID)
		o.animTimerOn = false
	}
}

func (o *overlay) mouseMove(x, y int) {
	x = min(max(x, 0), o.f.w-1)
	y = min(max(y, 0), o.f.h-1)
	prevLoupe := o.loupeRect()
	o.mouseX, o.mouseY, o.hasMouse = x, y, true
	o.invalidateRect(prevLoupe)
	o.invalidateRect(o.loupeRect())

	slop := max(clickSlop, int(6*o.scale+0.5))
	if o.pressed && !o.dragging && (abs(x-o.pressX) > slop || abs(y-o.pressY) > slop) {
		o.dragging = true
	}
	if o.dragging {
		o.setSel(rectFromPoints(o.pressX, o.pressY, x, y), false)
		return
	}
	o.hover(x, y)
}

func (o *overlay) hover(x, y int) {
	chain := o.lay.chainAt(x, y)
	if len(chain) == 0 || len(o.chain) == 0 || chain[0] != o.chain[0] {
		o.level = 0
	}
	o.chain = chain
	o.setSel(o.pick(o.level), true)
}

func (o *overlay) pick(level int) Rect {
	if len(o.chain) == 0 {
		return Rect{}
	}
	o.level = min(max(level, 0), len(o.chain)-1)
	return o.chain[o.level]
}

func (o *overlay) setSel(r Rect, animate bool) {
	if r == o.sel {
		return
	}
	prevDisp := o.currentDispSel(time.Now())
	o.sel = r
	if r.Empty() {
		o.dispInit = false
		o.invalidateSel(prevDisp)
		return
	}
	if !animate || !o.dispInit || o.th.ReducedMotion {
		o.dispL.SetImmediate(float32(r.Left))
		o.dispT.SetImmediate(float32(r.Top))
		o.dispR.SetImmediate(float32(r.Right))
		o.dispB.SetImmediate(float32(r.Bottom))
		o.dispInit = true
		o.invalidateSel(prevDisp)
		o.invalidateSel(r)
		return
	}
	o.dispL.To(float32(r.Left), snapGlideDur, motion.FluentDecel, false)
	o.dispT.To(float32(r.Top), snapGlideDur, motion.FluentDecel, false)
	o.dispR.To(float32(r.Right), snapGlideDur, motion.FluentDecel, false)
	o.dispB.To(float32(r.Bottom), snapGlideDur, motion.FluentDecel, false)
	o.startAnimTimer()
	o.invalidateSel(prevDisp)
	o.invalidateSel(o.currentDispSel(time.Now()))
}

func (o *overlay) tickAnim() {
	now := time.Now()
	prev := o.lastPaintedSel
	_, a1 := o.dispL.Sample(now)
	_, a2 := o.dispT.Sample(now)
	_, a3 := o.dispR.Sample(now)
	_, a4 := o.dispB.Sample(now)
	cur := o.currentDispSel(now)
	o.invalidateSel(prev)
	o.invalidateSel(cur)
	if !(a1 || a2 || a3 || a4) {
		o.stopAnimTimer()
	}
}

func (o *overlay) currentDispSel(now time.Time) Rect {
	if o.sel.Empty() {
		return Rect{}
	}
	if !o.dispInit {
		return o.sel
	}
	l, _ := o.dispL.Sample(now)
	t, _ := o.dispT.Sample(now)
	r, _ := o.dispR.Sample(now)
	b, _ := o.dispB.Sample(now)
	return Rect{
		Left:   int(l + 0.5),
		Top:    int(t + 0.5),
		Right:  int(r + 0.5),
		Bottom: int(b + 0.5),
	}.Intersect(Rect{0, 0, o.f.w, o.f.h})
}

func (o *overlay) invalidateRect(d Rect) {
	if d.Empty() || o.hwnd == 0 {
		return
	}
	d = d.Outset(int(12 * o.scale)).Intersect(Rect{0, 0, o.f.w, o.f.h})
	if d.Empty() {
		return
	}
	wr := win.RECT{Left: int32(d.Left), Top: int32(d.Top), Right: int32(d.Right), Bottom: int32(d.Bottom)}
	win.InvalidateRect(o.hwnd, &wr, false)
}

func (o *overlay) invalidateSel(sel Rect) {
	if sel.Empty() {
		return
	}
	pad := o.border + int(10*o.scale)
	d := sel.Outset(pad).Union(o.labelRect(sel).Outset(int(10 * o.scale)))
	o.invalidateRect(d)
}

func (o *overlay) finish(r Rect) {
	if o.done {
		return
	}
	o.done, o.result = true, r
	o.stopAnimTimer()
	win.DestroyWindow(o.hwnd)
}

func (o *overlay) cancel() {
	if o.done {
		return
	}
	o.done, o.canceled = true, true
	o.stopAnimTimer()
	win.DestroyWindow(o.hwnd)
}

func (o *overlay) label(sel Rect) string {
	return fmt.Sprintf("%d × %d", sel.Dx(), sel.Dy())
}

// labelRect places the Fluent size HUD pill above the selection's top-left
// corner, or neatly inside it when near the top of the screen.
func (o *overlay) labelRect(sel Rect) Rect {
	if sel.Empty() {
		return Rect{}
	}
	text := o.label(sel)
	w := int(float32(len(text))*8.0*o.scale + 24*o.scale)
	w = max(w, int(84*o.scale))
	h := int(26 * o.scale)
	gap := int(8 * o.scale)
	top := sel.Top - o.border - gap - h
	if top < int(6*o.scale) {
		top = sel.Top + gap
	}
	left := max(int(6*o.scale), min(sel.Left, o.f.w-w-int(6*o.scale)))
	return Rect{left, top, left + w, top + h}
}

// loupeRect positions the pixel magnifier card near the cursor while avoiding
// monitor edges and the active size HUD pill.
func (o *overlay) loupeRect() Rect {
	if !o.hasMouse {
		return Rect{}
	}
	w := int(132 * o.scale)
	h := int(154 * o.scale)
	gap := int(18 * o.scale)
	x := o.mouseX + gap
	y := o.mouseY + gap
	if x+w > o.f.w-int(8*o.scale) {
		x = o.mouseX - gap - w
	}
	if y+h > o.f.h-int(8*o.scale) {
		y = o.mouseY - gap - h
	}
	x = max(int(8*o.scale), min(x, o.f.w-w-int(8*o.scale)))
	y = max(int(8*o.scale), min(y, o.f.h-h-int(8*o.scale)))
	return Rect{x, y, x + w, y + h}
}

func (o *overlay) paint() {
	var ps win.PAINTSTRUCT
	hdc := win.BeginPaint(o.hwnd, &ps)
	defer win.EndPaint(o.hwnd, &ps)
	r := Rect{int(ps.RcPaint.Left), int(ps.RcPaint.Top), int(ps.RcPaint.Right), int(ps.RcPaint.Bottom)}.
		Intersect(Rect{0, 0, o.f.w, o.f.h})
	if r.Empty() {
		return
	}
	if !o.ensureScratch(hdc, r.Dx(), r.Dy()) {
		return
	}
	mem := o.scratch.dc

	// 1. Blit dimmed frozen screen background
	win.BitBlt(mem, 0, 0, int32(r.Dx()), int32(r.Dy()), o.f.dim.dc, int32(r.Left), int32(r.Top), win.SRCCOPY)

	dispSel := o.currentDispSel(time.Now())
	o.lastPaintedSel = dispSel

	// 2. Blit crisp undimmed pixels inside the selection rectangle
	if !dispSel.Empty() {
		if s := dispSel.Intersect(r); !s.Empty() {
			win.BitBlt(mem, int32(s.Left-r.Left), int32(s.Top-r.Top), int32(s.Dx()), int32(s.Dy()),
				o.f.orig.dc, int32(s.Left), int32(s.Top), win.SRCCOPY)
		}
	}

	// 3. Overlay Fluent vector graphics (accent border, handles, HUD pill, pixel magnifier) via Direct2D!
	if o.rt != nil && o.brush != nil {
		sub := struct{ Left, Top, Right, Bottom int32 }{0, 0, int32(r.Dx()), int32(r.Dy())}
		if hr := o.rt.BindDC(uintptr(mem), &sub); !hr.Failed() {
			o.rt.BeginDraw()
			if !dispSel.Empty() {
				o.drawFluentBorder(dispSel.Add(-r.Left, -r.Top))
				o.drawFluentHUD(o.labelRect(dispSel).Add(-r.Left, -r.Top), o.label(o.sel))
			}
			loupe := o.loupeRect()
			o.lastPaintedLoupe = loupe
			if !loupe.Empty() && !loupe.Outset(int(10*o.scale)).Intersect(r).Empty() {
				o.drawLoupe(loupe.Add(-r.Left, -r.Top))
			}
			o.rt.EndDraw()
		}
	}

	win.BitBlt(hdc, int32(r.Left), int32(r.Top), int32(r.Dx()), int32(r.Dy()), mem, 0, 0, win.SRCCOPY)
}

func (o *overlay) setColor(c gfx.Color) {
	d := c.D2D()
	o.brush.SetColor(&d)
}

func (o *overlay) drawFluentBorder(s Rect) {
	pal := o.th.Palette
	t := float32(o.border)
	// Outer dark hairline for visibility against pure-white windows
	outer := com.D2D1_RECT_F{
		Left:   float32(s.Left) - t - 0.5,
		Top:    float32(s.Top) - t - 0.5,
		Right:  float32(s.Right) + t + 0.5,
		Bottom: float32(s.Bottom) + t + 0.5,
	}
	o.setColor(gfx.RGBA(0, 0, 0, 0.35))
	o.rt.DrawRectangle(&outer, o.brush, 1.0, nil)

	// Crisp Argus Accent border sitting just outside selected pixels
	accentR := com.D2D1_RECT_F{
		Left:   float32(s.Left) - t*0.5,
		Top:    float32(s.Top) - t*0.5,
		Right:  float32(s.Right) + t*0.5,
		Bottom: float32(s.Bottom) + t*0.5,
	}
	o.setColor(pal.Accent)
	o.rt.DrawRectangle(&accentR, o.brush, t, nil)

	// Corner handles during drag
	if o.dragging {
		hr := 3.5 * o.scale
		corners := [][2]float32{
			{float32(s.Left), float32(s.Top)},
			{float32(s.Right), float32(s.Top)},
			{float32(s.Left), float32(s.Bottom)},
			{float32(s.Right), float32(s.Bottom)},
		}
		for _, c := range corners {
			el := com.D2D1_ELLIPSE{Point: com.D2D1_POINT_2F{X: c[0], Y: c[1]}, RadiusX: hr, RadiusY: hr}
			o.setColor(gfx.Hex(0xFFFFFF, 1))
			o.rt.FillEllipse(&el, o.brush)
			o.setColor(pal.Accent)
			o.rt.DrawEllipse(&el, o.brush, 1.5*o.scale, nil)
		}
	}
}

func (o *overlay) drawFluentHUD(r Rect, text string) {
	if r.Empty() || o.tfMono == nil {
		return
	}
	rad := 6.0 * o.scale
	fr := gfx.Rect{X: float32(r.Left), Y: float32(r.Top), W: float32(r.Dx()), H: float32(r.Dy())}

	// Soft drop shadow
	sh := fr.Offset(0, 2*o.scale).Inset(-1*o.scale, -1*o.scale).Rounded(rad + o.scale)
	o.setColor(gfx.RGBA(0, 0, 0, 0.22))
	o.rt.FillRoundedRectangle(&sh, o.brush)

	// Dark translucent Fluent capsule (always high contrast over dimmed screenshot)
	rr := fr.Rounded(rad)
	o.setColor(gfx.RGBA(28, 30, 36, 0.90))
	o.rt.FillRoundedRectangle(&rr, o.brush)

	strokeR := fr.Inset(0.5, 0.5).Rounded(rad - 0.5)
	o.setColor(gfx.RGBA(255, 255, 255, 0.16))
	o.rt.DrawRoundedRectangle(&strokeR, o.brush, 1.0, nil)

	o.drawText(text, o.tfMono, fr, gfx.Hex(0xF1F2F6, 1))
}

func (o *overlay) drawLoupe(r Rect) {
	if r.Empty() || o.tfSmall == nil {
		return
	}
	sc := o.scale
	rad := 8.0 * sc
	fr := gfx.Rect{X: float32(r.Left), Y: float32(r.Top), W: float32(r.Dx()), H: float32(r.Dy())}

	// Soft shadow
	sh := fr.Offset(0, 3*sc).Inset(-2*sc, -1*sc).Rounded(rad + sc)
	o.setColor(gfx.RGBA(0, 0, 0, 0.28))
	o.rt.FillRoundedRectangle(&sh, o.brush)

	// Fluent card background
	rr := fr.Rounded(rad)
	o.setColor(gfx.RGBA(26, 28, 34, 0.94))
	o.rt.FillRoundedRectangle(&rr, o.brush)

	// 11 x 9 pixel-exact magnified grid from frozen orig pixels
	const gridCols = 11
	const gridRows = 9
	pad := 6 * sc
	gridX := fr.X + pad
	gridY := fr.Y + pad
	gridW := fr.W - 2*pad
	cell := gridW / gridCols
	gridH := cell * gridRows

	halfC, halfR := gridCols/2, gridRows/2
	var centerR, centerG, centerB uint8

	for row := range gridRows {
		sy := o.mouseY + row - halfR
		for col := range gridCols {
			sx := o.mouseX + col - halfC
			var pr, pg, pb uint8
			if sx >= 0 && sx < o.f.w && sy >= 0 && sy < o.f.h {
				idx := (sy*o.f.w + sx) * 4
				pb = o.f.pix[idx]
				pg = o.f.pix[idx+1]
				pr = o.f.pix[idx+2]
			}
			if row == halfR && col == halfC {
				centerR, centerG, centerB = pr, pg, pb
			}
			cellR := com.D2D1_RECT_F{
				Left:   gridX + float32(col)*cell,
				Top:    gridY + float32(row)*cell,
				Right:  gridX + float32(col+1)*cell,
				Bottom: gridY + float32(row+1)*cell,
			}
			o.setColor(gfx.RGB(pr, pg, pb))
			o.rt.FillRectangle(&cellR, o.brush)
		}
	}

	// Subtle pixel gridlines
	o.setColor(gfx.RGBA(255, 255, 255, 0.10))
	for col := 1; col < gridCols; col++ {
		gx := gridX + float32(col)*cell
		o.rt.DrawLine(com.D2D1_POINT_2F{X: gx, Y: gridY}, com.D2D1_POINT_2F{X: gx, Y: gridY + gridH}, o.brush, 0.6, nil)
	}
	for row := 1; row < gridRows; row++ {
		gy := gridY + float32(row)*cell
		o.rt.DrawLine(com.D2D1_POINT_2F{X: gridX, Y: gy}, com.D2D1_POINT_2F{X: gridX + gridW, Y: gy}, o.brush, 0.6, nil)
	}

	// Grid outer hairline + Accent highlight on center pixel
	gridRect := com.D2D1_RECT_F{Left: gridX, Top: gridY, Right: gridX + gridW, Bottom: gridY + gridH}
	o.setColor(gfx.RGBA(255, 255, 255, 0.22))
	o.rt.DrawRectangle(&gridRect, o.brush, 1.0, nil)

	centerCell := com.D2D1_RECT_F{
		Left:   gridX + float32(halfC)*cell,
		Top:    gridY + float32(halfR)*cell,
		Right:  gridX + float32(halfC+1)*cell,
		Bottom: gridY + float32(halfR+1)*cell,
	}
	o.setColor(o.th.Palette.Accent)
	o.rt.DrawRectangle(&centerCell, o.brush, max(1.5, 1.8*sc), nil)

	// Bottom telemetry readout: color swatch + (X, Y) + #RRGGBB
	infoY := gridY + gridH + 6*sc
	swR := gfx.Rect{X: gridX, Y: infoY + 4*sc, W: 14 * sc, H: 14 * sc}.Rounded(4 * sc)
	o.setColor(gfx.RGB(centerR, centerG, centerB))
	o.rt.FillRoundedRectangle(&swR, o.brush)
	o.setColor(gfx.RGBA(255, 255, 255, 0.35))
	o.rt.DrawRoundedRectangle(&swR, o.brush, 1.0, nil)

	tx := gridX + 20*sc
	tw := gridW - 20*sc
	o.drawText(fmt.Sprintf("#%02X%02X%02X", centerR, centerG, centerB), o.tfSmall,
		gfx.Rect{X: tx, Y: infoY, W: tw, H: 15 * sc}, gfx.Hex(0xF1F2F6, 1))
	o.drawText(fmt.Sprintf("%d, %d", o.mouseX+o.vs.Left, o.mouseY+o.vs.Top), o.tfSmall,
		gfx.Rect{X: tx, Y: infoY + 15*sc, W: tw, H: 14 * sc}, gfx.Hex(0xA9ADBB, 1))

	// Card outer crisp hairline
	strokeR := fr.Inset(0.5, 0.5).Rounded(rad - 0.5)
	o.setColor(gfx.RGBA(255, 255, 255, 0.16))
	o.rt.DrawRoundedRectangle(&strokeR, o.brush, 1.0, nil)
}

func (o *overlay) drawText(s string, tf *com.IDWriteTextFormat, r gfx.Rect, col gfx.Color) {
	u16 := utf16.Encode([]rune(s))
	tl, err := o.dwFactory.CreateTextLayoutUTF16(u16, tf, r.W, r.H)
	if err != nil || tl == nil {
		return
	}
	defer com.Release(&tl)
	if o.tabular != nil && len(u16) > 0 {
		tl.SetTypography(o.tabular, 0, uint32(len(u16)))
	}
	o.setColor(col)
	o.rt.DrawTextLayout(com.D2D1_POINT_2F{X: r.X, Y: r.Y}, tl, o.brush, com.D2D1_DRAW_TEXT_OPTIONS_CLIP)
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
