//go:build windows

package toast

import (
	"errors"
	"fmt"
	"image"
	"log/slog"
	"runtime"
	"sync"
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
	user32                           = windows.NewLazySystemDLL("user32.dll")
	dwmapi                           = windows.NewLazySystemDLL("dwmapi.dll")
	procUpdateLayeredWindow          = user32.NewProc("UpdateLayeredWindow")
	procMonitorFromRect              = user32.NewProc("MonitorFromRect")
	procSetThreadDpiAwarenessContext = user32.NewProc("SetThreadDpiAwarenessContext")
	procDwmFlush                     = dwmapi.NewProc("DwmFlush")
)

const (
	fontDIP      float32 = 13.0
	padXDIP      float32 = 18.0
	padYDIP      float32 = 10.0
	maxTextWDIP  float32 = 380.0
	bottomGapDIP float32 = 44.0
	shadowPadDIP float32 = 12.0
	slideDistDIP float32 = 10.0
)

var (
	mu     sync.Mutex
	active chan struct{}

	classOnce sync.Once
	classErr  error
	className = windows.StringToUTF16Ptr("SnipGlyphToast")
)

// Show displays text near the bottom of the monitor containing anchor. It
// returns immediately; a new toast replaces the one already on screen.
func Show(text string, anchor image.Rectangle) {
	text = clip(text)
	if text == "" {
		return
	}
	dismissed := make(chan struct{})
	mu.Lock()
	if active != nil {
		close(active)
	}
	active = dismissed
	mu.Unlock()

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := run(text, anchor, dismissed); err != nil {
			slog.Warn("toast", "err", err)
		}
	}()
}

func registerClass() error {
	classOnce.Do(func() {
		wc := win.WNDCLASSEX{
			Style:         0,
			LpfnWndProc:   windows.NewCallback(win.DefWindowProc),
			HInstance:     win.GetModuleHandle(nil),
			LpszClassName: className,
		}
		wc.CbSize = uint32(unsafe.Sizeof(wc))
		if win.RegisterClassEx(&wc) == 0 {
			classErr = fmt.Errorf("RegisterClassEx: %w", windows.GetLastError())
		}
	})
	return classErr
}

func run(text string, anchor image.Rectangle, dismissed <-chan struct{}) error {
	procSetThreadDpiAwarenessContext.Call(^uintptr(3)) // per-monitor v2
	if err := registerClass(); err != nil {
		return err
	}

	if anchor.Empty() {
		var pt win.POINT
		win.GetCursorPos(&pt)
		anchor = image.Rect(int(pt.X), int(pt.Y), int(pt.X)+1, int(pt.Y)+1)
	}
	ar := win.RECT{Left: int32(anchor.Min.X), Top: int32(anchor.Min.Y), Right: int32(anchor.Max.X), Bottom: int32(anchor.Max.Y)}
	hmon, _, _ := procMonitorFromRect.Call(uintptr(unsafe.Pointer(&ar)), win.MONITOR_DEFAULTTONEAREST)
	mi := win.MONITORINFO{}
	mi.CbSize = uint32(unsafe.Sizeof(mi))
	win.GetMonitorInfo(win.HMONITOR(hmon), &mi)
	var dpiX, dpiY uint32 = 96, 96
	win.GetDpiForMonitor(win.HMONITOR(hmon), win.MDT_EFFECTIVE_DPI, &dpiX, &dpiY)
	if dpiY < 72 {
		dpiY = 96
	}
	scale := float32(dpiY) / 96.0
	th := theme.Current()

	bmp, err := renderFluent(text, th, float32(dpiY))
	if err != nil {
		return err
	}
	defer bmp.close()

	work := mi.RcWork
	x := int(work.Left) + (int(work.Right-work.Left)-bmp.w)/2
	baseY := int(work.Bottom) - int(bottomGapDIP*scale) - bmp.h + int(shadowPadDIP*scale)
	slidePx := float64(slideDistDIP * scale)
	if th.ReducedMotion {
		slidePx = 0
	}

	hwnd := win.CreateWindowEx(
		win.WS_EX_LAYERED|win.WS_EX_TRANSPARENT|win.WS_EX_TOPMOST|win.WS_EX_TOOLWINDOW|win.WS_EX_NOACTIVATE,
		className, nil, win.WS_POPUP, int32(x), int32(baseY), int32(bmp.w), int32(bmp.h), 0, 0, win.GetModuleHandle(nil), nil)
	if hwnd == 0 {
		return fmt.Errorf("CreateWindowEx: %w", windows.GetLastError())
	}
	defer win.DestroyWindow(hwnd)

	hold := holdFor(text)
	hasClock := com.HasCompositorClock()
	var start time.Time
	shown := false

	for {
		select {
		case <-dismissed:
			return nil
		default:
		}
		now := time.Now()
		if start.IsZero() {
			start = now // First-presented-frame anchoring
		}
		elapsed := now.Sub(start)
		a, ok := opacity(elapsed, hold)
		if !ok {
			return nil
		}

		// Smooth Argus/Fluent slide-up on enter & gentle settle on exit.
		var offsetY float64
		if slidePx > 0 {
			switch {
			case elapsed < fadeIn:
				p := float32(elapsed) / float32(fadeIn)
				offsetY = slidePx * float64(1-motion.FluentDecel(p))
			case elapsed > fadeIn+hold:
				p := float32(elapsed-fadeIn-hold) / float32(fadeOut)
				offsetY = (slidePx * 0.45) * float64(motion.FluentDecel(p))
			}
		}

		if err := bmp.present(hwnd, x, baseY+int(offsetY+0.5), byte(a*255)); err != nil {
			return err
		}
		if !shown {
			win.ShowWindow(hwnd, win.SW_SHOWNOACTIVATE)
			shown = true
		}
		pump()

		// During static hold phase, wake gently instead of burning VSync ticks.
		if elapsed >= fadeIn && elapsed < fadeIn+hold-30*time.Millisecond {
			wait := min(50*time.Millisecond, fadeIn+hold-elapsed)
			select {
			case <-dismissed:
				return nil
			case <-time.After(wait):
			}
			continue
		}
		if hasClock {
			com.WaitForCompositorClock(nil, 20)
		} else {
			r1, _, _ := procDwmFlush.Call()
			if int32(r1) < 0 {
				time.Sleep(16 * time.Millisecond)
			}
		}
	}
}

func pump() {
	var msg win.MSG
	for win.PeekMessage(&msg, 0, 0, 0, win.PM_REMOVE) {
		win.DispatchMessage(&msg)
	}
}

type bitmap struct {
	w, h int
	dc   win.HDC
	bmp  win.HBITMAP
	old  win.HGDIOBJ
}

func renderFluent(text string, th *theme.Theme, dpi float32) (*bitmap, error) {
	d2dFactory, err := com.D2D1CreateFactory1(com.D2D1_FACTORY_TYPE_SINGLE_THREADED)
	if err != nil {
		return nil, err
	}
	defer com.Release(&d2dFactory)

	dwFactory, err := com.DWriteCreateFactory(com.DWRITE_FACTORY_TYPE_SHARED)
	if err != nil {
		return nil, err
	}
	defer com.Release(&dwFactory)

	tf, err := dwFactory.CreateTextFormat(th.FontSans, com.DWRITE_FONT_WEIGHT_MEDIUM, com.DWRITE_FONT_STYLE_NORMAL, com.DWRITE_FONT_STRETCH_NORMAL, fontDIP, "zh-CN")
	if err != nil {
		return nil, err
	}
	defer com.Release(&tf)
	tf.SetWordWrapping(com.DWRITE_WORD_WRAPPING_WRAP)
	tf.SetLineSpacing(com.DWRITE_LINE_SPACING_METHOD_UNIFORM, fontDIP*1.4, fontDIP*1.12)

	u16 := utf16.Encode([]rune(text))
	tl, err := dwFactory.CreateTextLayoutUTF16(u16, tf, maxTextWDIP, 200)
	if err != nil {
		return nil, err
	}
	defer com.Release(&tl)

	m, err := tl.GetMetrics()
	if err != nil {
		return nil, err
	}

	const accentDotW float32 = 16.0
	pillW := m.WidthIncludingTrailingWhitespace + padXDIP*2 + accentDotW
	pillH := max(36.0, m.Height+padYDIP*2)
	totalWDIP := pillW + shadowPadDIP*2
	totalHDIP := pillH + shadowPadDIP*2

	scale := dpi / 96.0
	wPx := max(1, int(totalWDIP*scale+0.5))
	hPx := max(1, int(totalHDIP*scale+0.5))

	dc := win.CreateCompatibleDC(0)
	if dc == 0 {
		return nil, errors.New("CreateCompatibleDC failed")
	}
	bih := win.BITMAPINFOHEADER{BiWidth: int32(wPx), BiHeight: -int32(hPx), BiPlanes: 1, BiBitCount: 32, BiCompression: win.BI_RGB}
	bih.BiSize = uint32(unsafe.Sizeof(bih))
	var bits unsafe.Pointer
	hbmp := win.CreateDIBSection(dc, &bih, win.DIB_RGB_COLORS, &bits, 0, 0)
	if hbmp == 0 || bits == nil {
		win.DeleteDC(dc)
		return nil, errors.New("CreateDIBSection failed")
	}
	old := win.SelectObject(dc, win.HGDIOBJ(hbmp))
	b := &bitmap{w: wPx, h: hPx, dc: dc, bmp: hbmp, old: old}

	props := com.D2D1_RENDER_TARGET_PROPERTIES{
		Type: 0, // D2D1_RENDER_TARGET_TYPE_DEFAULT
		PixelFormat: com.D2D1_PIXEL_FORMAT{
			Format:    com.DXGI_FORMAT_B8G8R8A8_UNORM,
			AlphaMode: com.D2D1_ALPHA_MODE_PREMULTIPLIED,
		},
		DpiX: dpi,
		DpiY: dpi,
	}
	rt, err := d2dFactory.CreateDCRenderTarget(&props)
	if err != nil {
		b.close()
		return nil, err
	}
	defer com.Release(&rt)

	sub := struct{ Left, Top, Right, Bottom int32 }{0, 0, int32(wPx), int32(hPx)}
	if hr := rt.BindDC(uintptr(dc), &sub); hr.Failed() {
		b.close()
		return nil, hr.Err("BindDC")
	}

	rt.SetAntialiasMode(com.D2D1_ANTIALIAS_MODE_PER_PRIMITIVE)
	rt.SetTextAntialiasMode(com.D2D1_TEXT_ANTIALIAS_MODE_GRAYSCALE)

	brush, err := rt.CreateSolidColorBrush(com.D2D1_COLOR_F{A: 1})
	if err != nil {
		b.close()
		return nil, err
	}
	defer com.Release(&brush)

	pal := th.Palette
	pillR := gfx.Rect{X: shadowPadDIP, Y: shadowPadDIP, W: pillW, H: pillH}
	rad := min(pillH*0.5, 10.0)

	rt.BeginDraw()
	clear := com.D2D1_COLOR_F{}
	rt.Clear(&clear)

	setCol := func(col gfx.Color) {
		d := col.D2D()
		brush.SetColor(&d)
	}

	// Soft multi-layer ambient shadow
	for i := 3; i >= 1; i-- {
		sp := float32(i) * 2.2
		shR := gfx.Rect{X: pillR.X - sp*0.4, Y: pillR.Y + sp*0.75, W: pillR.W + sp*0.8, H: pillR.H + sp*0.4}
		rr := shR.Rounded(rad + float32(i))
		setCol(gfx.RGBA(0, 0, 0, 0.065))
		rt.FillRoundedRectangle(&rr, brush)
	}

	// Translucent Fluent pill fill + hairline stroke
	rr := pillR.Rounded(rad)
	setCol(pal.Flyout)
	rt.FillRoundedRectangle(&rr, brush)

	strokeInset := pillR.Inset(0.5, 0.5).Rounded(rad - 0.5)
	setCol(pal.StrokeStrong)
	rt.DrawRoundedRectangle(&strokeInset, brush, 1.0, nil)

	// Accent indicator pill on the left
	indR := gfx.Rect{X: pillR.X + 12, Y: pillR.Y + (pillR.H-14)*0.5, W: 3.5, H: 14}.Rounded(1.75)
	setCol(pal.Accent)
	rt.FillRoundedRectangle(&indR, brush)

	// Crisp DirectWrite text
	textX := pillR.X + padXDIP + accentDotW - 4
	textY := pillR.Y + (pillR.H-m.Height)*0.5
	setCol(pal.Ink)
	rt.DrawTextLayout(com.D2D1_POINT_2F{X: textX, Y: textY}, tl, brush, com.D2D1_DRAW_TEXT_OPTIONS_ENABLE_COLOR_FONT)

	if hr := rt.EndDraw(); hr.Failed() {
		b.close()
		return nil, hr.Err("toast EndDraw")
	}
	return b, nil
}

func (b *bitmap) present(hwnd win.HWND, x, y int, alpha byte) error {
	pos := win.POINT{X: int32(x), Y: int32(y)}
	size := win.SIZE{CX: int32(b.w), CY: int32(b.h)}
	var src win.POINT
	blend := win.BLENDFUNCTION{BlendOp: 0, SourceConstantAlpha: alpha, AlphaFormat: win.AC_SRC_ALPHA}
	const ulwAlpha = 2
	ok, _, err := procUpdateLayeredWindow.Call(uintptr(hwnd), 0,
		uintptr(unsafe.Pointer(&pos)), uintptr(unsafe.Pointer(&size)), uintptr(b.dc),
		uintptr(unsafe.Pointer(&src)), 0, uintptr(unsafe.Pointer(&blend)), ulwAlpha)
	if ok == 0 {
		return fmt.Errorf("UpdateLayeredWindow: %w", err)
	}
	return nil
}

func (b *bitmap) close() {
	win.SelectObject(b.dc, b.old)
	win.DeleteObject(win.HGDIOBJ(b.bmp))
	win.DeleteDC(b.dc)
}
