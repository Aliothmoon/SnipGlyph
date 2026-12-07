//go:build windows

package capture

import (
	"image"
	"syscall"
	"unsafe"

	"github.com/tailscale/win"

	"SnipGlyph/internal/annotate"
	"SnipGlyph/internal/colorpick"
)

// CaptureMode selects 4 screenshot modes (`Ctrl+Tab` switcher).
type CaptureMode int

const (
	ModeRect CaptureMode = iota
	ModeFreehand
	ModePolygon
	ModeMultiWindow
)

// Label returns the Chinese UI name for CaptureMode.
func (m CaptureMode) Label() string {
	switch m {
	case ModeFreehand:
		return "自由截图"
	case ModePolygon:
		return "折线截图"
	case ModeMultiWindow:
		return "多窗口截图"
	default:
		return "矩形截图"
	}
}

// PostAction identifies the action triggered upon completing an interactive capture.
type PostAction int

const (
	ActionNone PostAction = iota
	ActionCopy
	ActionPin
	ActionSave
	ActionQuickSave
	ActionPrint
	ActionOCR
	ActionTranslate
	ActionDocOCR
	ActionTableOCR
	ActionFormulaOCR
	ActionLongShot
	ActionRecord
	ActionWindowPin
	ActionStitch
	ActionColorCopy
	ActionCoordsCopy
	ActionQRCopy
	ActionEdit
)

// SessionOptions configures a two-phase interactive capture session.
type SessionOptions struct {
	Mode              CaptureMode
	DetectMode        DetectMode
	ElementMargin     int // -50..999 px
	PolyCornerRadius  int // 0..10 (default 5)
	BorderWidth       int // 0..20 (default 4)
	ShowCursor        bool
	ShowShortcutHints bool
	ShowRuleOfThirds  bool
	AutoExpandOutside bool
	QRAutoDetect      bool
	LoupeMode         string // "alt" (default), "always", "never"
	MagZoom           int    // 1..100 (default 11)
	ColorFormats      []colorpick.FormatSpec
	Effects           EffectOptions
	DoubleClickAction PostAction
	MiddleClickAction PostAction
	InitialRect       Rect    // Optional pre-populated screen rectangle (Custom Screenshot / Last Region)
	DelaySec          float64 // Optional countdown before grabbing screen
	AutoWatermark     *annotate.WatermarkSpec
	// Optional OCR provider callback for Auto-Mosaic PII scanning inside the capture overlay.
	AutoMosaicOCR func(bounds Rect, bgra []byte) []annotate.TextBox
}

// SessionResult is returned when RunInteractive finishes without cancellation.
type SessionResult struct {
	Action     PostAction
	Bounds     Rect // Screen physical pixel bounds
	Pix        []byte
	Image      *image.NRGBA
	Doc        *annotate.Document
	Mode       CaptureMode
	WindowHWND win.HWND // Underlying top-level window (for Window Pin Alt+W)
	ColorText  string
	CoordsText string
	QRText     string
}

// VirtualScreen returns the combined bounding Rect of all monitors in physical pixels.
func VirtualScreen() Rect {
	vs := Rect{
		Left: int(win.GetSystemMetrics(win.SM_XVIRTUALSCREEN)),
		Top:  int(win.GetSystemMetrics(win.SM_YVIRTUALSCREEN)),
	}
	vs.Right = vs.Left + int(win.GetSystemMetrics(win.SM_CXVIRTUALSCREEN))
	vs.Bottom = vs.Top + int(win.GetSystemMetrics(win.SM_CYVIRTUALSCREEN))
	return vs
}

// DirectGrab immediately captures screenRect (physical pixels) with no interactive overlay
// (used by Global Mouse gestures, JS scripts directScreenShot, and LongShot/Recorder).
func DirectGrab(screenRect Rect, includeCursor bool) (*image.NRGBA, []byte, error) {
	vs := VirtualScreen()
	r := screenRect.Intersect(vs)
	if r.Empty() {
		r = vs
	}
	f, err := grab(vs)
	if err != nil {
		return nil, nil, err
	}
	defer f.close()
	rel := r.Add(-vs.Left, -vs.Top)
	bgra := f.crop(rel)
	img := BGRAToNRGBA(bgra, rel.Dx(), rel.Dy(), true)
	if includeCursor {
		blendCurrentCursor(img, r)
		bgra = NRGBAToBGRA(img)
	}
	return img, bgra, nil
}

// ActiveWindowRect returns the extended frame bounds of the current foreground window.
func ActiveWindowRect() Rect {
	hwnd := win.GetForegroundWindow()
	if hwnd == 0 {
		return VirtualScreen()
	}
	var wr win.RECT
	if win.DwmGetWindowAttribute(hwnd, win.DWMWA_EXTENDED_FRAME_BOUNDS, unsafe.Pointer(&wr), uint32(unsafe.Sizeof(wr))) != 0 {
		win.GetWindowRect(hwnd, &wr)
	}
	return Rect{int(wr.Left), int(wr.Top), int(wr.Right), int(wr.Bottom)}
}

// MonitorUnderCursorRect returns the physical pixel bounds of the monitor containing the cursor.
func MonitorUnderCursorRect() Rect {
	vs := VirtualScreen()
	var pt win.POINT
	if !win.GetCursorPos(&pt) {
		return vs
	}
	lay := collectLayout(vs)
	cx, cy := int(pt.X)-vs.Left, int(pt.Y)-vs.Top
	for _, m := range lay.monitors {
		if m.Contains(cx, cy) {
			return m.Add(vs.Left, vs.Top)
		}
	}
	return vs
}

// WindowUnderCursorRect returns the top-level window rect currently under the mouse cursor.
func WindowUnderCursorRect() Rect {
	vs := VirtualScreen()
	var pt win.POINT
	if !win.GetCursorPos(&pt) {
		return vs
	}
	lay := collectLayout(vs)
	cx, cy := int(pt.X)-vs.Left, int(pt.Y)-vs.Top
	for _, w := range lay.windows {
		if w.rect.Contains(cx, cy) && !w.desktop {
			return w.rect.Add(vs.Left, vs.Top)
		}
	}
	return MonitorUnderCursorRect()
}

var (
	procGetCursorInfo = user32.NewProc("GetCursorInfo")
	procGetIconInfo   = user32.NewProc("GetIconInfo")
	procDrawIconEx    = user32.NewProc("DrawIconEx")
)

type cursorInfo struct {
	cbSize      uint32
	flags       uint32
	hCursor     win.HCURSOR
	ptScreenPos win.POINT
}

type iconInfo struct {
	fIcon    int32
	xHotspot uint32
	yHotspot uint32
	hbmMask  win.HBITMAP
	hbmColor win.HBITMAP
}

// blendCurrentCursor draws the live OS mouse cursor onto img if it falls inside screenBounds.
func blendCurrentCursor(img *image.NRGBA, screenBounds Rect) {
	var ci cursorInfo
	ci.cbSize = uint32(unsafe.Sizeof(ci))
	r, _, _ := procGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci)))
	if r == 0 || ci.flags&1 == 0 || ci.hCursor == 0 {
		return
	}
	var ii iconInfo
	r2, _, _ := procGetIconInfo.Call(uintptr(ci.hCursor), uintptr(unsafe.Pointer(&ii)))
	if r2 != 0 {
		if ii.hbmMask != 0 {
			win.DeleteObject(win.HGDIOBJ(ii.hbmMask))
		}
		if ii.hbmColor != 0 {
			win.DeleteObject(win.HGDIOBJ(ii.hbmColor))
		}
	}
	dx := int(ci.ptScreenPos.X) - int(ii.xHotspot) - screenBounds.Left
	dy := int(ci.ptScreenPos.Y) - int(ii.yHotspot) - screenBounds.Top
	if dx < -64 || dy < -64 || dx >= screenBounds.Dx()+64 || dy >= screenBounds.Dy()+64 {
		return
	}
	// Render cursor onto a small 64x64 scratch DIB and alpha-composite onto img.
	screenDC := win.GetDC(0)
	if screenDC == 0 {
		return
	}
	defer win.ReleaseDC(0, screenDC)
	var d dib
	if err := d.init(screenDC, 64, 64); err != nil {
		return
	}
	defer d.close()
	for i := range d.pix {
		d.pix[i] = 0
	}
	const diNormal = 0x0003
	procDrawIconEx.Call(uintptr(d.dc), 0, 0, uintptr(ci.hCursor), 0, 0, 0, 0, diNormal)
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	for y := 0; y < 64; y++ {
		ty := dy + y
		if ty < 0 || ty >= h {
			continue
		}
		for x := 0; x < 64; x++ {
			tx := dx + x
			if tx < 0 || tx >= w {
				continue
			}
			so := (y*64 + x) * 4
			sa := d.pix[so+3]
			if sa == 0 && d.pix[so] == 0 && d.pix[so+1] == 0 && d.pix[so+2] == 0 {
				continue
			}
			if sa == 0 {
				sa = 255
			}
			do := ty*img.Stride + tx*4
			blendOver(img.Pix[do:do+4], []byte{d.pix[so+2], d.pix[so+1], d.pix[so], sa})
		}
	}
	_ = syscall.Errno(0)
}
