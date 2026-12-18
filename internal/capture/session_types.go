//go:build windows

package capture

import (
	"errors"
	"image"
	"syscall"
	"unsafe"

	"github.com/tailscale/win"

	"SnipGlyph/internal/annotate"
	"SnipGlyph/internal/bind"
	"SnipGlyph/internal/capture/shotbar"
	"SnipGlyph/internal/colorpick"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/winapi"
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
		return i18n.Tr("自由截图")
	case ModePolygon:
		return i18n.Tr("折线截图")
	case ModeMultiWindow:
		return i18n.Tr("多窗口截图")
	default:
		return i18n.Tr("矩形截图")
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
	ActionColorPin
	ActionCoordsCopy
	ActionQRCopy
	ActionEdit
	ActionCloudUpload
)

// SessionOptions configures a two-phase interactive capture session.
type SessionOptions struct {
	SelectOnly             bool // Immediate region-pick mode used by capture.Select (OCR / Translate / LongShot / Record)
	Mode                   CaptureMode
	DetectMode             DetectMode
	ElementMargin          int // -50..999 px
	PolyCornerRadius       int // 0..10 (default 5)
	BorderWidth            int // 0..20 (default 2)
	ShowCursor             bool
	ShowShortcutHints      bool
	ShowRuleOfThirds       bool
	AutoExpandOutside      bool
	DisableWheelToolResize bool
	ColorFormatIndex       int
	InitialTool            annotate.ToolKind
	Toolbar                []shotbar.Item // which buttons the toolbar shows and keeps in More; nil: the default
	OnCustomizeToolbar     func()         // the toolbar's right-click menu was asked to customize it; the session has ended
	OnToolChange           func(annotate.ToolKind)
	QuickAnnotPaddingPx    int
	Shortcuts              *bind.KeyTable
	QRAutoDetect           bool
	LoupeMode              string // "alt" (default), "always", "never"
	MagZoom                int    // 1..100 (default 11)
	ColorFormats           []colorpick.FormatSpec
	Effects                EffectOptions
	DoubleClickAction      PostAction
	MiddleClickAction      PostAction
	InitialRect            Rect    // Optional pre-populated screen rectangle (Custom Screenshot / Last Region)
	DelaySec               float64 // Optional countdown before grabbing screen
	AutoWatermark          *annotate.WatermarkSpec
	WatermarkText          string
	OnWatermarkTextChange  func(text string)
	// Optional OCR provider callback for Auto-Mosaic PII scanning inside the capture overlay.
	AutoMosaicOCR func(bounds Rect, bgra []byte) []annotate.TextBox
}

// SessionResult is returned when RunInteractive finishes without cancellation.
type SessionResult struct {
	Action     PostAction
	Bounds     Rect // Screen physical pixel bounds
	Pix        []byte
	Image      *image.NRGBA
	BaseImage  *image.NRGBA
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

// RegionGrabber reuses a single region-sized DIBSection and *image.NRGBA across
// high-frequency captures (LongShot 12.5 Hz, Screen Recorder 30-60 Hz), avoiding
// full-desktop kernel file mappings and unused dim-buffer goroutine storms.
type RegionGrabber struct {
	rect Rect
	dib  dib
	img  *image.NRGBA
}

// NewRegionGrabber creates a persistent screen-region grabber for screenRect.
func NewRegionGrabber(screenRect Rect) (*RegionGrabber, error) {
	vs := VirtualScreen()
	r := screenRect.Intersect(vs)
	if r.Empty() {
		r = vs
	}
	screen := win.GetDC(0)
	if screen == 0 {
		return nil, errors.New("GetDC(screen) failed")
	}
	defer win.ReleaseDC(0, screen)

	g := &RegionGrabber{
		rect: r,
		img:  image.NewNRGBA(image.Rect(0, 0, r.Dx(), r.Dy())),
	}
	if err := g.dib.init(screen, r.Dx(), r.Dy()); err != nil {
		return nil, err
	}
	return g, nil
}

// Rect returns the clamped physical screen rectangle captured by g.
func (g *RegionGrabber) Rect() Rect { return g.rect }

// SetOrigin moves the capture viewport to (left, top) without reallocating the backing DIB,
// preserving exact width and height for smooth follow-mouse screen recording.
func (g *RegionGrabber) SetOrigin(left, top int) {
	if g == nil {
		return
	}
	w, h := g.rect.Dx(), g.rect.Dy()
	g.rect = Rect{Left: left, Top: top, Right: left + w, Bottom: top + h}
}

// Grab captures the region directly into g's reusable *image.NRGBA buffer.
// If captureLayered is true, win.CAPTUREBLT is included.
func (g *RegionGrabber) Grab(includeCursor, captureLayered bool) (*image.NRGBA, error) {
	if g == nil {
		return nil, errors.New("region grabber closed")
	}
	return g.GrabInto(g.img, includeCursor, captureLayered)
}

// GrabInto captures the region directly into dst (allocating dst only if nil or mismatched),
// enabling multi-buffered async recorder pipelines with zero extra frame copies.
func (g *RegionGrabber) GrabInto(dst *image.NRGBA, includeCursor, captureLayered bool) (*image.NRGBA, error) {
	if g == nil || g.dib.dc == 0 {
		return nil, errors.New("region grabber closed")
	}
	w, h := g.rect.Dx(), g.rect.Dy()
	if dst == nil || dst.Bounds().Dx() != w || dst.Bounds().Dy() != h || dst.Stride != w*4 {
		dst = image.NewNRGBA(image.Rect(0, 0, w, h))
	}
	var cur *FrozenCursor
	if includeCursor {
		cur = captureFrozenCursor()
	}
	screen := win.GetDC(0)
	if screen == 0 {
		return nil, errors.New("GetDC(screen) failed")
	}
	rop := uint32(win.SRCCOPY)
	if captureLayered {
		rop |= win.CAPTUREBLT
	}
	ok := win.BitBlt(g.dib.dc, 0, 0, int32(w), int32(h), screen, int32(g.rect.Left), int32(g.rect.Top), rop)
	win.ReleaseDC(0, screen)
	if !ok {
		return nil, errors.New("BitBlt(region) failed")
	}
	BGRAToNRGBAInto(dst, g.dib.pix, true)
	if includeCursor && cur != nil {
		blendFrozenCursor(dst, g.rect, cur)
	}
	return dst, nil
}

// Close releases the underlying GDI DIBSection and kernel file mapping.
func (g *RegionGrabber) Close() {
	if g != nil {
		g.dib.close()
		g.img = nil
	}
}

// DirectGrab immediately captures screenRect (physical pixels) with no interactive overlay
// (used by Global Mouse gestures, JS scripts directScreenShot, and one-shot captures),
// allocating only a single region-sized DIBSection instead of two full-desktop DIBs.
func DirectGrab(screenRect Rect, includeCursor bool) (*image.NRGBA, []byte, error) {
	g, err := NewRegionGrabber(screenRect)
	if err != nil {
		return nil, nil, err
	}
	defer g.Close()
	if _, err := g.Grab(includeCursor, false); err != nil {
		return nil, nil, err
	}
	img := g.img
	g.img = nil
	var bgra []byte
	if includeCursor {
		bgra = NRGBAToBGRA(img)
	} else {
		bgra = make([]byte, len(g.dib.pix))
		copy(bgra, g.dib.pix)
		for i := 3; i < len(bgra); i += 4 {
			bgra[i] = 0xFF
		}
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
	procGetCursorInfo = winapi.User32.NewProc("GetCursorInfo")

	procDrawIconEx = winapi.User32.NewProc("DrawIconEx")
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

// FrozenCursor holds a pre-captured OS mouse cursor sprite and its exact screen position
// at the instant a screenshot began, allowing live show/hide toggling during capture.
type FrozenCursor struct {
	Sprite   *image.NRGBA
	ScreenX  int
	ScreenY  int
	HotspotX int
	HotspotY int
}

// captureFrozenCursor snapshots the live OS mouse cursor using two-pass black/white
// DrawIconEx extraction so both monochrome mask cursors (preserving their black border!)
// and 32-bit ARGB cursors decode with exact alpha.
func captureFrozenCursor() *FrozenCursor {
	var ci cursorInfo
	ci.cbSize = uint32(unsafe.Sizeof(ci))
	r, _, _ := procGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci)))
	if r == 0 || ci.flags&1 == 0 || ci.hCursor == 0 {
		return nil
	}
	var ii iconInfo
	r2, _, _ := winapi.GetIconInfo.Call(uintptr(ci.hCursor), uintptr(unsafe.Pointer(&ii)))
	if r2 != 0 {
		if ii.hbmMask != 0 {
			win.DeleteObject(win.HGDIOBJ(ii.hbmMask))
		}
		if ii.hbmColor != 0 {
			win.DeleteObject(win.HGDIOBJ(ii.hbmColor))
		}
	}
	screenDC := win.GetDC(0)
	if screenDC == 0 {
		return nil
	}
	defer win.ReleaseDC(0, screenDC)

	const sz = 64
	var dBlack, dWhite dib
	if err := dBlack.init(screenDC, sz, sz); err != nil {
		return nil
	}
	defer dBlack.close()
	if err := dWhite.init(screenDC, sz, sz); err != nil {
		return nil
	}
	defer dWhite.close()

	for i := 0; i < len(dBlack.pix); i += 4 {
		dBlack.pix[i], dBlack.pix[i+1], dBlack.pix[i+2], dBlack.pix[i+3] = 0, 0, 0, 0
		dWhite.pix[i], dWhite.pix[i+1], dWhite.pix[i+2], dWhite.pix[i+3] = 255, 255, 255, 0
	}
	const diNormal = 0x0003
	procDrawIconEx.Call(uintptr(dBlack.dc), 0, 0, uintptr(ci.hCursor), 0, 0, 0, 0, diNormal)
	procDrawIconEx.Call(uintptr(dWhite.dc), 0, 0, uintptr(ci.hCursor), 0, 0, 0, 0, diNormal)

	sprite := image.NewNRGBA(image.Rect(0, 0, sz, sz))
	hasAny := false
	for i := 0; i < sz*sz*4; i += 4 {
		bb, bg, br, ba := dBlack.pix[i], dBlack.pix[i+1], dBlack.pix[i+2], dBlack.pix[i+3]
		wb, wg, wr := dWhite.pix[i], dWhite.pix[i+1], dWhite.pix[i+2]
		if ba > 0 {
			// Premultiplied or straight 32-bit ARGB cursor
			sprite.Pix[i] = br
			sprite.Pix[i+1] = bg
			sprite.Pix[i+2] = bb
			sprite.Pix[i+3] = ba
			hasAny = true
			continue
		}
		if br == 0 && bg == 0 && bb == 0 && wr == 255 && wg == 255 && wb == 255 {
			// Unchanged on both black and white -> 100% transparent background!
			continue
		}
		if br == wr && bg == wg && bb == wb {
			// Opaque monochrome/color pixel (preserves black outline on IDC_ARROW!)
			sprite.Pix[i] = br
			sprite.Pix[i+1] = bg
			sprite.Pix[i+2] = bb
			sprite.Pix[i+3] = 255
			hasAny = true
		} else {
			// XOR inverted pixel (e.g. IDC_IBEAM / IDC_CROSS) -> crisp white with high visibility
			sprite.Pix[i] = 245
			sprite.Pix[i+1] = 245
			sprite.Pix[i+2] = 245
			sprite.Pix[i+3] = 230
			hasAny = true
		}
	}
	_ = syscall.Errno(0)
	if !hasAny {
		return nil
	}
	return &FrozenCursor{
		Sprite:   sprite,
		ScreenX:  int(ci.ptScreenPos.X),
		ScreenY:  int(ci.ptScreenPos.Y),
		HotspotX: int(ii.xHotspot),
		HotspotY: int(ii.yHotspot),
	}
}

func blendFrozenCursor(img *image.NRGBA, screenBounds Rect, cur *FrozenCursor) {
	if img == nil || cur == nil || cur.Sprite == nil {
		return
	}
	dx := cur.ScreenX - cur.HotspotX - screenBounds.Left
	dy := cur.ScreenY - cur.HotspotY - screenBounds.Top
	sw, sh := cur.Sprite.Bounds().Dx(), cur.Sprite.Bounds().Dy()
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	if dx+sw <= 0 || dy+sh <= 0 || dx >= w || dy >= h {
		return
	}
	for y := 0; y < sh; y++ {
		ty := dy + y
		if ty < 0 || ty >= h {
			continue
		}
		for x := 0; x < sw; x++ {
			tx := dx + x
			if tx < 0 || tx >= w {
				continue
			}
			so := y*cur.Sprite.Stride + x*4
			sa := cur.Sprite.Pix[so+3]
			if sa == 0 {
				continue
			}
			do := ty*img.Stride + tx*4
			blendOver(img.Pix[do:do+4], cur.Sprite.Pix[so:so+4])
		}
	}
}
