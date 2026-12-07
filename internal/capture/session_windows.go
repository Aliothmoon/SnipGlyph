//go:build windows

package capture

import (
	"context"
	"fmt"
	"image/color"
	"math"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/tailscale/win"
	"golang.org/x/sys/windows"

	"SnipGlyph/internal/annotate"
	"SnipGlyph/internal/colorpick"
	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/native"
)

type sessStage int

const (
	stagePreSelect sessStage = iota
	stageAdjusting
	stageAnnotating
)

type dragHandle int

const (
	handleNone dragHandle = iota
	handleMove
	handleNW
	handleN
	handleNE
	handleE
	handleSE
	handleS
	handleSW
	handleW
)

type hitButton struct {
	rect    Rect
	id      string
	label   string
	hint    string
	active  bool
	tool    annotate.ToolKind
	action  PostAction
	isColor bool
	swatch  color.NRGBA
}

var (
	sessClassOnce sync.Once
	sessClass16   *uint16
	sessClassErr  error
	sessWndProcCB = syscall.NewCallback(sessWndProc)
	activeSess    *interactiveSession

	procSetCursorPos      = user32.NewProc("SetCursorPos")
	procGetKeyState       = user32.NewProc("GetKeyState")
	procGetMonitorInfoW   = user32.NewProc("GetMonitorInfoW")
	procMonitorFromPoint  = user32.NewProc("MonitorFromPoint")
	procGetDpiForMonitor  = windows.NewLazySystemDLL("shcore.dll").NewProc("GetDpiForMonitor")
	procScreenToClient    = user32.NewProc("ScreenToClient")
	procWindowFromPoint   = user32.NewProc("WindowFromPoint")
	procGetAncestor       = user32.NewProc("GetAncestor")
)

const (
	sessAnimTimerID = 11
	sessHoldTimerID = 12
	wmUIAReady      = 0x8000 + 42 // WM_APP + 42: async UIA probe result ready
	csDblClks       = 0x0008
)

type interactiveSession struct {
	opts SessionOptions
	hwnd win.HWND
	f    *frame
	lay  layout
	uia  *uiaProbe
	vs   Rect

	dpi    int
	scale  float32
	border int
	th     *theme.Theme

	d2dFactory *com.ID2D1Factory1
	dwFactory  *com.IDWriteFactory
	rt         *com.ID2D1DCRenderTarget
	brush      *com.ID2D1SolidColorBrush
	tfMono     *com.IDWriteTextFormat
	tfSmall    *com.IDWriteTextFormat
	tfIcon     *com.IDWriteTextFormat
	scratch    dib
	scratchW   int
	scratchH   int

	// Cached annotated selection bitmap for fast painting
	annDib      dib
	annDibW     int
	annDibH     int
	annDirty    bool
	annBaseRect Rect

	// State machine
	stage      sessStage
	mode       CaptureMode
	detectMode DetectMode
	showHUD    bool
	showHints  bool
	showCursor bool
	useDP      bool
	lockAspect bool
	aspectVal  float64
	relCoords  bool
	showGrid   bool
	qrEnabled  bool

	// Effects
	cornerRadius int
	effect       VisualEffect
	effectInt    int
	effectColor  color.NRGBA

	// Color formats
	colorFmts []colorpick.FormatSpec
	colorIdx  int

	// Selection & dragging
	pressed, dragging bool
	pressX, pressY    int
	mouseX, mouseY    int
	hasMouse          bool
	activeHandle      dragHandle
	origSel           Rect
	chain             []Rect
	level             int
	sel               Rect
	allScreensToggle  int

	// Non-rectangular modes (Freehand, Polygon, Multi-Window)
	polys          [][]PointF
	polySubtract   []bool
	activePoly     []PointF
	boolSubtract   bool
	modeSwitcherOn bool

	// History cursors
	rectHistIdx int
	shotHistIdx int

	// Live QR badge result
	qrMu   sync.Mutex
	qrText string
	qrRect Rect

	// Annotation state
	doc            *annotate.Document
	activeTool     annotate.ToolKind
	toolColor      annotate.Color
	hlColor        annotate.Color
	strokeWidth    float32
	textFontSize   float32
	mosaicMode     annotate.MosaicMode
	mosaicBrush    bool
	mosaicStrength int
	geoShape       annotate.GeometryShape
	geoFilled      bool
	arrowShape     annotate.ArrowShape
	hlMode         annotate.HighlighterMode
	hlBlend        annotate.BlendMode
	serialFmt      annotate.SerialFormat
	serialStyle    annotate.SerialStyle
	serialNext     int
	eraserBrush    bool
	magZoom        float32
	drawingAnn     bool
	draftItem      *annotate.Item
	typingText     bool
	textBuf        string
	toastMsg       string
	toastUntil     time.Time

	// UI layout hit targets (rebuilt each paint)
	infoButtons    []hitButton
	toolbarButtons []hitButton
	styleButtons   []hitButton
	hoverBtnID     string
	refreshHolding bool

	// Smooth snap glide
	dispL, dispT, dispR, dispB motion.FloatTween
	dispInit                   bool
	animTimerOn                bool

	// Completion
	done       bool
	canceled   bool
	outAction  PostAction
	outColor   string
	outCoords  string
	outQR      string
}

// RunInteractive runs the full two-phase capture, annotation,
// color picker, and multi-mode overlay session.
func RunInteractive(ctx context.Context, opts SessionOptions) (SessionResult, error) {
	if !busy.TryLock() {
		return SessionResult{}, ErrBusy
	}
	defer busy.Unlock()

	if opts.DelaySec > 0 {
		if err := ShowCountdown(ctx, opts.DelaySec); err != nil {
			return SessionResult{}, err
		}
	}

	type resPair struct {
		res SessionResult
		err error
	}
	ch := make(chan resPair, 1)
	go func() {
		runtime.LockOSThread()
		r, err := runInteractiveThread(ctx, opts)
		ch <- resPair{r, err}
	}()
	out := <-ch
	return out.res, out.err
}

func runInteractiveThread(ctx context.Context, opts SessionOptions) (SessionResult, error) {
	procSetThreadDpiAwarenessContext.Call(dpiAwarenessPerMonitorV2)

	vs := VirtualScreen()
	f, err := grab(vs)
	if err != nil {
		return SessionResult{}, err
	}
	defer f.close()

	lay := collectLayout(vs)
	uia := newUIAProbe(vs)
	defer uia.close()

	fmts := opts.ColorFormats
	if len(fmts) == 0 {
		fmts = colorpick.DefaultFormats()
	}
	// Pick first enabled format index.
	firstColorIdx := 0
	for i, cf := range fmts {
		if cf.Enabled {
			firstColorIdx = i
			break
		}
	}

	det := opts.DetectMode
	if det == "" {
		det = DetectElements
	}
	borderW := opts.BorderWidth
	if borderW <= 0 {
		borderW = 2
	}
	if opts.MagZoom <= 0 {
		opts.MagZoom = 11
	}

	doc := annotate.NewDocument()
	if opts.AutoWatermark != nil && strings.TrimSpace(opts.AutoWatermark.Text) != "" {
		cp := *opts.AutoWatermark
		doc.Watermark = &cp
	}

	s := &interactiveSession{
		opts:           opts,
		f:              f,
		lay:            lay,
		uia:            uia,
		vs:             vs,
		th:             theme.Current(),
		mode:           opts.Mode,
		detectMode:     det,
		showHUD:        true,
		showHints:      opts.ShowShortcutHints,
		showCursor:     opts.ShowCursor,
		showGrid:       opts.ShowRuleOfThirds,
		qrEnabled:      opts.QRAutoDetect,
		cornerRadius:   opts.Effects.CornerRadius,
		effect:         opts.Effects.Effect,
		effectInt:      opts.Effects.EffectIntensity,
		effectColor:    opts.Effects.EffectColor,
		colorFmts:      fmts,
		colorIdx:       firstColorIdx,
		rectHistIdx:    -1,
		shotHistIdx:    -1,
		doc:            doc,
		toolColor:      annotate.DefaultCommonPalette()[0],
		hlColor:        annotate.DefaultHighlighterPalette()[0],
		strokeWidth:    3,
		textFontSize:   20,
		mosaicMode:     annotate.MosaicPixelate,
		mosaicBrush:    true,
		mosaicStrength: 12,
		geoShape:       annotate.ShapeRect,
		arrowShape:     annotate.ArrowStraight,
		hlMode:         annotate.HighlighterLine,
		hlBlend:        annotate.BlendMultiply,
		serialFmt:      annotate.SerialArabic,
		serialStyle:    annotate.SerialSolidCircle,
		serialNext:     1,
		eraserBrush:    true,
		magZoom:        1.5,
		annDirty:       true,
	}

	if err := registerSessionClass(); err != nil {
		return SessionResult{}, err
	}
	activeSess = s
	defer func() { activeSess = nil }()

	s.hwnd = win.CreateWindowEx(
		win.WS_EX_TOPMOST|win.WS_EX_TOOLWINDOW,
		sessClass16, nil,
		win.WS_POPUP,
		int32(vs.Left), int32(vs.Top), int32(vs.Dx()), int32(vs.Dy()),
		0, 0, win.GetModuleHandle(nil), nil,
	)
	if s.hwnd == 0 {
		return SessionResult{}, fmt.Errorf("CreateWindowEx: %w", windows.GetLastError())
	}
	defer func() {
		s.stopAnimTimer()
		s.annDib.close()
		s.scratch.close()
		s.closeD2D()
		if s.hwnd != 0 {
			win.DestroyWindow(s.hwnd)
		}
	}()

	s.dpi = int(win.GetDpiForWindow(s.hwnd))
	if s.dpi <= 0 {
		s.dpi = 96
	}
	s.scale = float32(s.dpi) / 96.0
	s.border = max(2, int(math.Round(float64(borderW)*float64(s.scale))))
	s.initD2D()

	// Seed initial fixed rect if supplied (e.g. from Custom Screenshot / Alt+1).
	if !opts.InitialRect.Empty() {
		r := opts.InitialRect.Add(-vs.Left, -vs.Top).Intersect(Rect{0, 0, f.w, f.h})
		if !r.Empty() {
			s.setSel(r, false)
			s.stage = stageAdjusting
			s.triggerAsyncQR()
		}
	}

	// Seed initial cursor hover BEFORE showing the window so the very first WM_PAINT
	// already highlights the window under the cursor with zero blank flash or blocking.
	var pt win.POINT
	if win.GetCursorPos(&pt) {
		cx, cy := min(max(int(pt.X)-vs.Left, 0), f.w-1), min(max(int(pt.Y)-vs.Top, 0), f.h-1)
		s.mouseX, s.mouseY, s.hasMouse = cx, cy, true
		if s.stage == stagePreSelect {
			s.hover(cx, cy)
		}
	}

	win.ShowWindow(s.hwnd, win.SW_SHOW)
	forceForeground(s.hwnd)
	win.SetFocus(s.hwnd)

	stop := context.AfterFunc(ctx, func() {
		win.PostMessage(s.hwnd, win.WM_CLOSE, 0, 0)
	})
	defer stop()

	var msg win.MSG
	for !s.done {
		r := win.GetMessage(&msg, 0, 0, 0)
		if r == 0 || r == -1 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		win.DispatchMessage(&msg)
	}

	if s.canceled {
		return SessionResult{}, ErrCanceled
	}
	if s.outAction == ActionColorCopy || s.outAction == ActionCoordsCopy || s.outAction == ActionQRCopy {
		return SessionResult{
			Action:     s.outAction,
			ColorText:  s.outColor,
			CoordsText: s.outCoords,
			QRText:     s.outQR,
			Mode:       s.mode,
		}, nil
	}

	sel := s.sel.Intersect(Rect{0, 0, f.w, f.h})
	if sel.Empty() {
		return SessionResult{}, ErrCanceled
	}
	screenBounds := sel.Add(vs.Left, vs.Top)

	// Record into capture history.
	GlobalHistory.PushRect(screenBounds)

	// Build final composited NRGBA image (base + optional cursor + annotations + non-rect mask + effects).
	baseBGRA := s.f.crop(sel)
	baseImg := BGRAToNRGBA(baseBGRA, sel.Dx(), sel.Dy(), true)
	if s.showCursor {
		blendCurrentCursor(baseImg, screenBounds)
	}
	includeWM := s.outAction != ActionOCR && s.outAction != ActionTranslate &&
		s.outAction != ActionTableOCR && s.outAction != ActionFormulaOCR && s.outAction != ActionDocOCR
	finalImg := annotate.Composite(baseImg, s.doc, annotate.RenderOptions{
		IncludeWatermark: includeWM,
		Now:              time.Now(),
	})

	// Apply non-rectangular alpha mask (Freehand / Polygon / Multi-Window).
	if len(s.polys) > 0 {
		relPolys := make([][]PointF, len(s.polys))
		for i, poly := range s.polys {
			rp := make([]PointF, len(poly))
			for j, p := range poly {
				rp[j] = PointF{X: p.X - float64(sel.Left), Y: p.Y - float64(sel.Top)}
			}
			if s.mode == ModePolygon && s.opts.PolyCornerRadius > 0 {
				rp = RoundPolygonCorners(rp, float64(s.opts.PolyCornerRadius)*2.5)
			}
			relPolys[i] = rp
		}
		ApplyPolygonMask(finalImg, relPolys, s.polySubtract)
	}

	// Apply rounded corners / shadow / border / HDPI downscale.
	fx := EffectOptions{
		CornerRadius:    s.cornerRadius,
		Effect:          s.effect,
		EffectIntensity: s.effectInt,
		EffectColor:     s.effectColor,
		TargetScalePct:  s.opts.Effects.TargetScalePct,
		SourceScalePct:  int(math.Round(float64(s.scale) * 100)),
	}
	finalImg = ApplyEffects(finalImg, fx)
	finalBGRA := NRGBAToBGRA(finalImg)
	GlobalHistory.PushShot(screenBounds, finalBGRA)

	// Identify underlying top-level HWND for Window Pin (`Alt+W`).
	var targetHWND win.HWND
	if s.outAction == ActionWindowPin {
		cx := screenBounds.Left + screenBounds.Dx()/2
		cy := screenBounds.Top + screenBounds.Dy()/2
		win.ShowWindow(s.hwnd, win.SW_HIDE)
		targetHWND = windowUnderScreenPoint(cx, cy, s.hwnd)
	}

	return SessionResult{
		Action:     s.outAction,
		Bounds:     screenBounds,
		Pix:        finalBGRA,
		Image:      finalImg,
		Doc:        s.doc,
		Mode:       s.mode,
		WindowHWND: targetHWND,
		QRText:     s.getQRText(),
	}, nil
}

func registerSessionClass() error {
	sessClassOnce.Do(func() {
		sessClass16, _ = windows.UTF16PtrFromString("SnipGlyphInteractiveCapture")
		wc := win.WNDCLASSEX{
			Style:         csDblClks,
			LpfnWndProc:   sessWndProcCB,
			HInstance:     win.GetModuleHandle(nil),
			HCursor:       win.LoadCursor(0, win.MAKEINTRESOURCE(win.IDC_CROSS)),
			LpszClassName: sessClass16,
		}
		wc.CbSize = uint32(unsafe.Sizeof(wc))
		if win.RegisterClassEx(&wc) == 0 {
			sessClassErr = fmt.Errorf("RegisterClassEx: %w", windows.GetLastError())
		}
	})
	return sessClassErr
}

func (s *interactiveSession) initD2D() {
	fac, err := com.D2D1CreateFactory1(com.D2D1_FACTORY_TYPE_SINGLE_THREADED)
	if err != nil {
		return
	}
	dw, err := com.DWriteCreateFactory(com.DWRITE_FACTORY_TYPE_SHARED)
	if err != nil {
		fac.Release()
		return
	}
	props := com.D2D1_RENDER_TARGET_PROPERTIES{
		Type: 0,
		PixelFormat: com.D2D1_PIXEL_FORMAT{
			Format:    com.DXGI_FORMAT_B8G8R8A8_UNORM,
			AlphaMode: com.D2D1_ALPHA_MODE_IGNORE,
		},
		DpiX: 96,
		DpiY: 96,
	}
	rt, err := fac.CreateDCRenderTarget(&props)
	if err != nil {
		dw.Release()
		fac.Release()
		return
	}
	rt.SetAntialiasMode(com.D2D1_ANTIALIAS_MODE_PER_PRIMITIVE)
	rt.SetTextAntialiasMode(com.D2D1_TEXT_ANTIALIAS_MODE_GRAYSCALE)
	br, err := rt.CreateSolidColorBrush(com.D2D1_COLOR_F{A: 1})
	if err != nil {
		rt.Release()
		dw.Release()
		fac.Release()
		return
	}
	tfMono, _ := dw.CreateTextFormat(s.th.FontMono, com.DWRITE_FONT_WEIGHT_MEDIUM, com.DWRITE_FONT_STYLE_NORMAL, com.DWRITE_FONT_STRETCH_NORMAL, 12.0*s.scale, "en-US")
	if tfMono != nil {
		tfMono.SetTextAlignment(com.DWRITE_TEXT_ALIGNMENT_CENTER)
		tfMono.SetParagraphAlignment(com.DWRITE_PARAGRAPH_ALIGNMENT_CENTER)
	}
	tfSmall, _ := dw.CreateTextFormat("Microsoft YaHei UI", com.DWRITE_FONT_WEIGHT_REGULAR, com.DWRITE_FONT_STYLE_NORMAL, com.DWRITE_FONT_STRETCH_NORMAL, 11.0*s.scale, "zh-CN")
	if tfSmall != nil {
		tfSmall.SetTextAlignment(com.DWRITE_TEXT_ALIGNMENT_CENTER)
		tfSmall.SetParagraphAlignment(com.DWRITE_PARAGRAPH_ALIGNMENT_CENTER)
	}
	tfIcon, _ := dw.CreateTextFormat("Microsoft YaHei UI", com.DWRITE_FONT_WEIGHT_SEMI_BOLD, com.DWRITE_FONT_STYLE_NORMAL, com.DWRITE_FONT_STRETCH_NORMAL, 12.0*s.scale, "zh-CN")
	if tfIcon != nil {
		tfIcon.SetTextAlignment(com.DWRITE_TEXT_ALIGNMENT_CENTER)
		tfIcon.SetParagraphAlignment(com.DWRITE_PARAGRAPH_ALIGNMENT_CENTER)
	}
	s.d2dFactory = fac
	s.dwFactory = dw
	s.rt = rt
	s.brush = br
	s.tfMono = tfMono
	s.tfSmall = tfSmall
	s.tfIcon = tfIcon
}

func (s *interactiveSession) closeD2D() {
	if s.tfIcon != nil {
		s.tfIcon.Release()
		s.tfIcon = nil
	}
	if s.tfSmall != nil {
		s.tfSmall.Release()
		s.tfSmall = nil
	}
	if s.tfMono != nil {
		s.tfMono.Release()
		s.tfMono = nil
	}
	if s.brush != nil {
		s.brush.Release()
		s.brush = nil
	}
	if s.rt != nil {
		s.rt.Release()
		s.rt = nil
	}
	if s.dwFactory != nil {
		s.dwFactory.Release()
		s.dwFactory = nil
	}
	if s.d2dFactory != nil {
		s.d2dFactory.Release()
		s.d2dFactory = nil
	}
}

func (s *interactiveSession) ensureScratch(ref win.HDC, w, h int) bool {
	if w <= s.scratchW && h <= s.scratchH && s.scratch.dc != 0 {
		return true
	}
	nw := max(w, s.scratchW)
	nh := max(h, s.scratchH)
	s.scratch.close()
	if err := s.scratch.init(ref, nw, nh); err != nil {
		s.scratchW, s.scratchH = 0, 0
		return false
	}
	s.scratchW, s.scratchH = nw, nh
	return true
}

func keyDown(vk int) bool {
	r, _, _ := procGetKeyState.Call(uintptr(vk))
	return int16(r) < 0
}

func sessWndProc(hwnd win.HWND, msg uint32, wParam, lParam uintptr) uintptr {
	s := activeSess
	if s == nil || s.hwnd != hwnd {
		return win.DefWindowProc(hwnd, msg, wParam, lParam)
	}
	x, y := int(int16(lParam&0xFFFF)), int(int16(lParam>>16&0xFFFF))
	switch msg {
	case win.WM_PAINT:
		s.paint()
		return 0
	case win.WM_ERASEBKGND:
		return 1
	case win.WM_TIMER:
		if wParam == sessAnimTimerID {
			s.tickAnim()
		} else if wParam == sessHoldTimerID && s.refreshHolding {
			s.refreshScreenFrame()
		}
		return 0
	case win.WM_MOUSEMOVE:
		s.mouseMove(x, y)
		return 0
	case win.WM_LBUTTONDOWN:
		s.onLButtonDown(x, y)
		return 0
	case win.WM_LBUTTONUP:
		s.onLButtonUp(x, y)
		return 0
	case win.WM_LBUTTONDBLCLK:
		s.onLButtonDblClk(x, y)
		return 0
	case win.WM_MBUTTONDOWN:
		if s.stage != stagePreSelect && !s.sel.Empty() {
			act := s.opts.MiddleClickAction
			if act == ActionNone {
				act = ActionPin
			}
			s.finishWith(act)
		}
		return 0
	case win.WM_RBUTTONUP:
		s.onRButtonUp(x, y)
		return 0
	case win.WM_MOUSEWHEEL:
		s.onWheel(int16(wParam >> 16 & 0xFFFF))
		return 0
	case win.WM_KEYDOWN, win.WM_SYSKEYDOWN:
		if s.onKeyDown(uint32(wParam)) {
			return 0
		}
	case win.WM_KEYUP, win.WM_SYSKEYUP:
		if s.modeSwitcherOn && (wParam == win.VK_CONTROL) {
			s.modeSwitcherOn = false
			s.invalidateAll()
		}
		if wParam == win.VK_MENU {
			s.invalidateAll()
		}
		return 0
	case win.WM_CHAR:
		if s.typingText {
			s.onChar(rune(wParam))
			return 0
		}
	case wmUIAReady:
		s.onUIAResultReady()
		return 0
	case win.WM_CLOSE:
		s.cancel()
		return 0
	case win.WM_DESTROY:
		s.stopAnimTimer()
		win.PostQuitMessage(0)
		return 0
	}
	return win.DefWindowProc(hwnd, msg, wParam, lParam)
}

func (s *interactiveSession) onLButtonDown(x, y int) {
	// 1. Check info bar, toolbar, and style bar buttons first!
	if btn, ok := s.hitTestButtons(x, y); ok {
		s.onButtonClick(btn)
		return
	}

	// 2. If in Annotating stage inside selection, begin annotation draw or re-select!
	if s.stage == stageAnnotating && s.activeTool != annotate.ToolNone && s.sel.Contains(x, y) {
		s.onAnnotateDown(x, y)
		return
	}

	// 3. Non-rectangular modes in pre-select or boolean add/sub.
	if s.mode == ModePolygon && (s.stage == stagePreSelect || s.boolSubtract || len(s.activePoly) > 0) {
		s.activePoly = append(s.activePoly, PointF{X: float64(x), Y: float64(y)})
		s.invalidateAll()
		return
	}
	if s.mode == ModeFreehand && s.stage == stagePreSelect {
		s.pressed, s.dragging = true, true
		s.activePoly = []PointF{{X: float64(x), Y: float64(y)}}
		win.SetCapture(s.hwnd)
		s.invalidateAll()
		return
	}
	if s.mode == ModeMultiWindow && s.stage == stagePreSelect {
		if !s.sel.Empty() {
			r := s.sel
			s.polys = append(s.polys, []PointF{
				{float64(r.Left), float64(r.Top)},
				{float64(r.Right), float64(r.Top)},
				{float64(r.Right), float64(r.Bottom)},
				{float64(r.Left), float64(r.Bottom)},
			})
			s.polySubtract = append(s.polySubtract, s.boolSubtract)
			s.recomputePolyBounds()
			s.stage = stageAdjusting
			s.invalidateAll()
		}
		return
	}

	// 4. Adjusting stage: check 8 handles, interior move, or click-outside auto-expand.
	if s.stage == stageAdjusting {
		h := s.hitTestHandle(x, y)
		if h != handleNone {
			s.pressed = true
			s.dragging = true
			s.activeHandle = h
			s.pressX, s.pressY = x, y
			s.origSel = s.sel
			win.SetCapture(s.hwnd)
			return
		}
		if s.opts.AutoExpandOutside && !s.sel.Empty() {
			s.setSel(s.sel.Union(Rect{x, y, x + 1, y + 1}), false)
			s.triggerAsyncQR()
			return
		}
	}

	// 5. Pre-select drag or click-to-select detected target.
	s.pressed, s.dragging = true, false
	s.pressX, s.pressY = x, y
	win.SetCapture(s.hwnd)
}

func (s *interactiveSession) onLButtonUp(x, y int) {
	if s.refreshHolding {
		s.refreshHolding = false
		procKillTimer.Call(uintptr(s.hwnd), sessHoldTimerID)
		s.refreshScreenFrame()
		return
	}
	if s.drawingAnn {
		s.onAnnotateUp(x, y)
		return
	}
	if !s.pressed {
		return
	}
	s.pressed = false
	win.ReleaseCapture()

	if s.mode == ModeFreehand && len(s.activePoly) >= 3 {
		s.polys = append(s.polys, s.activePoly)
		s.polySubtract = append(s.polySubtract, s.boolSubtract)
		s.activePoly = nil
		s.recomputePolyBounds()
		s.dragging = false
		s.stage = stageAdjusting
		s.triggerAsyncQR()
		s.invalidateAll()
		return
	}

	if s.stage == stageAdjusting {
		s.dragging = false
		s.activeHandle = handleNone
		s.annDirty = true
		s.triggerAsyncQR()
		s.invalidateAll()
		return
	}

	// Transition from PreSelect -> Adjusting (two-phase flow!).
	s.dragging = false
	if !s.sel.Empty() {
		s.stage = stageAdjusting
		if s.sel.Dy() > 0 {
			s.aspectVal = float64(s.sel.Dx()) / float64(s.sel.Dy())
		}
		s.annDirty = true
		s.triggerAsyncQR()
		s.invalidateAll()
	}
}

func (s *interactiveSession) onLButtonDblClk(x, y int) {
	if s.mode == ModePolygon && len(s.activePoly) >= 3 {
		s.finishPolygon()
		return
	}
	if !s.sel.Empty() && s.sel.Contains(x, y) && s.activeTool == annotate.ToolNone {
		act := s.opts.DoubleClickAction
		if act == ActionNone {
			act = ActionCopy
		}
		s.finishWith(act)
	}
}

func (s *interactiveSession) onRButtonUp(x, y int) {
	if s.mode == ModePolygon && len(s.activePoly) > 0 {
		if len(s.activePoly) >= 3 {
			s.finishPolygon()
		} else {
			s.activePoly = nil
			s.invalidateAll()
		}
		return
	}
	if s.typingText {
		s.commitTextAnnotation()
		return
	}
	if s.stage == stageAnnotating && s.activeTool != annotate.ToolNone {
		s.activeTool = annotate.ToolNone
		s.doc.SelectedID = 0
		s.stage = stageAdjusting
		s.invalidateAll()
		return
	}
	if s.stage == stageAdjusting {
		// Right-click resets selection back to PreSelect.
		s.stage = stagePreSelect
		s.polys = nil
		s.polySubtract = nil
		s.doc.ClearAll()
		s.annDirty = true
		s.hover(x, y)
		s.invalidateAll()
		return
	}
	s.cancel()
}

func (s *interactiveSession) finishPolygon() {
	s.polys = append(s.polys, s.activePoly)
	s.polySubtract = append(s.polySubtract, s.boolSubtract)
	s.activePoly = nil
	s.recomputePolyBounds()
	s.stage = stageAdjusting
	s.triggerAsyncQR()
	s.invalidateAll()
}

func (s *interactiveSession) recomputePolyBounds() {
	if len(s.polys) == 0 {
		return
	}
	minX, minY := math.MaxFloat64, math.MaxFloat64
	maxX, maxY := -math.MaxFloat64, -math.MaxFloat64
	for i, poly := range s.polys {
		if i < len(s.polySubtract) && s.polySubtract[i] {
			continue
		}
		for _, p := range poly {
			minX = math.Min(minX, p.X)
			minY = math.Min(minY, p.Y)
			maxX = math.Max(maxX, p.X)
			maxY = math.Max(maxY, p.Y)
		}
	}
	if maxX > minX && maxY > minY {
		r := Rect{int(math.Floor(minX)), int(math.Floor(minY)), int(math.Ceil(maxX)), int(math.Ceil(maxY))}.
			Intersect(Rect{0, 0, s.f.w, s.f.h})
		s.setSel(r, false)
	}
}

func (s *interactiveSession) mouseMove(x, y int) {
	x = min(max(x, 0), s.f.w-1)
	y = min(max(y, 0), s.f.h-1)
	s.mouseX, s.mouseY, s.hasMouse = x, y, true

	if s.drawingAnn {
		s.onAnnotateMove(x, y)
		return
	}

	if s.mode == ModeFreehand && s.pressed && s.dragging {
		s.activePoly = append(s.activePoly, PointF{X: float64(x), Y: float64(y)})
		s.invalidateAll()
		return
	}

	if s.stage == stageAdjusting && s.pressed && s.dragging {
		s.dragSelectionHandle(x, y)
		return
	}

	if s.stage == stagePreSelect {
		if s.pressed && !s.dragging && (abs(x-s.pressX) > clickSlop || abs(y-s.pressY) > clickSlop) {
			s.dragging = true
		}
		if s.dragging {
			r := rectFromPoints(s.pressX, s.pressY, x, y)
			if keyDown(win.VK_SHIFT) {
				side := max(r.Dx(), r.Dy())
				r.Right = r.Left + side
				r.Bottom = r.Top + side
			}
			s.setSel(r.Intersect(Rect{0, 0, s.f.w, s.f.h}), false)
			return
		}
		s.hover(x, y)
		return
	}

	// Update hovered button highlight.
	newHover := ""
	if btn, ok := s.hitTestButtons(x, y); ok {
		newHover = btn.id
	}
	if newHover != s.hoverBtnID {
		s.hoverBtnID = newHover
		s.invalidateAll()
	} else if s.shouldShowLoupe() {
		s.invalidateAll()
	}
}

func (s *interactiveSession) dragSelectionHandle(x, y int) {
	dx, dy := x-s.pressX, y-s.pressY
	r := s.origSel
	shift := keyDown(win.VK_SHIFT)
	alt := keyDown(win.VK_MENU)
	space := keyDown(win.VK_SPACE)

	h := s.activeHandle
	if space {
		h = handleMove
	}
	if h == handleMove {
		if shift {
			if abs(dx) >= abs(dy) {
				dy = 0
			} else {
				dx = 0
			}
		}
		nr := r.Add(dx, dy)
		// Clamp within virtual screen.
		if nr.Left < 0 {
			nr = nr.Add(-nr.Left, 0)
		}
		if nr.Top < 0 {
			nr = nr.Add(0, -nr.Top)
		}
		if nr.Right > s.f.w {
			nr = nr.Add(s.f.w-nr.Right, 0)
		}
		if nr.Bottom > s.f.h {
			nr = nr.Add(0, s.f.h-nr.Bottom)
		}
		s.setSel(nr, false)
		return
	}

	switch h {
	case handleNW:
		r.Left += dx
		r.Top += dy
		if alt {
			r.Right -= dx
			r.Bottom -= dy
		}
	case handleN:
		r.Top += dy
		if alt {
			r.Bottom -= dy
		}
	case handleNE:
		r.Right += dx
		r.Top += dy
		if alt {
			r.Left -= dx
			r.Bottom -= dy
		}
	case handleE:
		r.Right += dx
		if alt {
			r.Left -= dx
		}
	case handleSE:
		r.Right += dx
		r.Bottom += dy
		if alt {
			r.Left -= dx
			r.Top -= dy
		}
	case handleS:
		r.Bottom += dy
		if alt {
			r.Top -= dy
		}
	case handleSW:
		r.Left += dx
		r.Bottom += dy
		if alt {
			r.Right -= dx
			r.Top -= dy
		}
	case handleW:
		r.Left += dx
		if alt {
			r.Right -= dx
		}
	}
	if r.Left > r.Right {
		r.Left, r.Right = r.Right, r.Left
	}
	if r.Top > r.Bottom {
		r.Top, r.Bottom = r.Bottom, r.Top
	}
	if shift {
		side := max(r.Dx(), r.Dy())
		r.Right = r.Left + side
		r.Bottom = r.Top + side
	} else if s.lockAspect && s.aspectVal > 0 {
		nh := int(math.Round(float64(r.Dx()) / s.aspectVal))
		r.Bottom = r.Top + max(4, nh)
	}
	r = r.Intersect(Rect{0, 0, s.f.w, s.f.h})
	if r.Dx() >= 4 && r.Dy() >= 4 {
		s.setSel(r, false)
	}
}

func (s *interactiveSession) hover(x, y int) {
	if s.detectMode == DetectNone {
		s.setSel(Rect{}, false)
		return
	}
	chain := s.lay.chainAt(x, y)
	if s.detectMode == DetectWindowsOnly {
		// Filter out small child controls, keeping top-level windows & monitors.
		var wins []Rect
		for _, w := range s.lay.windows {
			if w.rect.Contains(x, y) && !w.desktop {
				wins = append(wins, w.rect)
				break
			}
		}
		for _, m := range s.lay.monitors {
			if m.Contains(x, y) {
				wins = append(wins, m)
				break
			}
		}
		chain = wins
	} else if s.uia != nil {
		// Non-blocking async UIA probe against the REAL underlying window HWND!
		// Instant 0ms fallback uses s.lay.chainAt; when UIA finishes, wmUIAReady refines smoothly.
		sx, sy := x+s.vs.Left, y+s.vs.Top
		if cached, ok := s.uia.cachedAt(sx, sy); ok && len(cached) > 0 {
			chain = dedupSortRects(append(cached, chain...))
		} else if targetHWND := s.lay.windowHWNDAt(x, y); targetHWND != 0 && s.hwnd != 0 {
			s.uia.requestAsync(sx, sy, targetHWND, s.hwnd, wmUIAReady)
		}
	}
	// Apply ElementMargin (-50..999 px) if configured.
	if m := s.opts.ElementMargin; m != 0 {
		bounds := Rect{0, 0, s.f.w, s.f.h}
		for i, r := range chain {
			expanded := r.Outset(m).Intersect(bounds)
			if expanded.Dx() >= 4 && expanded.Dy() >= 4 {
				chain[i] = expanded
			}
		}
	}
	if len(chain) == 0 || len(s.chain) == 0 || chain[0] != s.chain[0] {
		s.level = 0
	}
	s.chain = chain
	if len(chain) > 0 {
		s.level = min(max(s.level, 0), len(chain)-1)
		s.setSel(chain[s.level], true)
	}
}

func (s *interactiveSession) onUIAResultReady() {
	if s.stage != stagePreSelect || s.dragging || s.detectMode != DetectElements || !s.hasMouse || s.uia == nil {
		return
	}
	sx, sy := s.mouseX+s.vs.Left, s.mouseY+s.vs.Top
	uiaRects, ok := s.uia.cachedAt(sx, sy)
	if !ok || len(uiaRects) == 0 {
		return
	}
	chain := dedupSortRects(append(uiaRects, s.lay.chainAt(s.mouseX, s.mouseY)...))
	if m := s.opts.ElementMargin; m != 0 {
		bounds := Rect{0, 0, s.f.w, s.f.h}
		for i, r := range chain {
			expanded := r.Outset(m).Intersect(bounds)
			if expanded.Dx() >= 4 && expanded.Dy() >= 4 {
				chain[i] = expanded
			}
		}
	}
	if len(chain) == 0 {
		return
	}
	s.chain = chain
	s.level = min(max(s.level, 0), len(chain)-1)
	s.setSel(chain[s.level], true)
}

var (
	procGetForegroundWindowCap = user32.NewProc("GetForegroundWindow")
	procGetWindowThreadPIDCap  = user32.NewProc("GetWindowThreadProcessId")
	procAttachThreadInputCap   = user32.NewProc("AttachThreadInput")
	procGetCurrentThreadIDCap  = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetCurrentThreadId")
)

func forceForeground(hwnd win.HWND) {
	if hwnd == 0 {
		return
	}
	fg, _, _ := procGetForegroundWindowCap.Call()
	curTID, _, _ := procGetCurrentThreadIDCap.Call()
	var fgTID uintptr
	if fg != 0 {
		fgTID, _, _ = procGetWindowThreadPIDCap.Call(fg, 0)
	}
	attached := false
	if fgTID != 0 && fgTID != curTID {
		r, _, _ := procAttachThreadInputCap.Call(fgTID, curTID, 1)
		attached = r != 0
	}
	win.SetForegroundWindow(hwnd)
	win.SetFocus(hwnd)
	if attached {
		procAttachThreadInputCap.Call(fgTID, curTID, 0)
	}
}

func dedupSortRects(in []Rect) []Rect {
	// Simple insertion/selection sort by area (small slices <= 25).
	for i := 1; i < len(in); i++ {
		cur := in[i]
		j := i - 1
		for j >= 0 && in[j].area() > cur.area() {
			in[j+1] = in[j]
			j--
		}
		in[j+1] = cur
	}
	out := in[:0]
	for _, r := range in {
		if len(out) == 0 || out[len(out)-1] != r {
			out = append(out, r)
		}
	}
	return out
}

func (s *interactiveSession) onWheel(delta int16) {
	step := 1
	if delta < 0 {
		step = -1
	}
	ctrl := keyDown(win.VK_CONTROL)

	// Annotation wheel tuning.
	if s.stage == stageAnnotating && s.activeTool != annotate.ToolNone {
		if ctrl {
			if sel := s.doc.Selected(); sel != nil {
				sel.Opacity = clampF32Local(sel.Opacity+float32(step)*0.1, 0.1, 1.0)
				s.annDirty = true
				s.invalidateAll()
			}
			return
		}
		switch s.activeTool {
		case annotate.ToolSpotlight:
			s.doc.SpotlightOpacity = clampF32Local(s.doc.SpotlightOpacity+float32(step)*0.05, 0.1, 1.0)
		case annotate.ToolMagnifier:
			s.magZoom = clampF32Local(s.magZoom+float32(step)*0.1, 1.0, 8.0)
			if sel := s.doc.Selected(); sel != nil && sel.Tool == annotate.ToolMagnifier {
				sel.MagZoom = s.magZoom
			}
		case annotate.ToolText:
			s.textFontSize = clampF32Local(s.textFontSize+float32(step)*2, 8, 96)
			if sel := s.doc.Selected(); sel != nil && sel.Tool == annotate.ToolText {
				sel.FontSize = s.textFontSize
			}
		case annotate.ToolMosaic:
			if !s.mosaicBrush {
				s.mosaicStrength = max(2, min(48, s.mosaicStrength+step*2))
				if sel := s.doc.Selected(); sel != nil && sel.Tool == annotate.ToolMosaic {
					sel.MosaicStrength = s.mosaicStrength
				}
			} else {
				s.strokeWidth = clampF32Local(s.strokeWidth+float32(step)*2, 4, 64)
			}
		default:
			s.strokeWidth = clampF32Local(s.strokeWidth+float32(step), 1, 50)
			if sel := s.doc.Selected(); sel != nil {
				sel.StrokeWidth = s.strokeWidth
			}
		}
		s.annDirty = true
		s.invalidateAll()
		return
	}

	// Pre-select wheel: parent/child depth cycling.
	if s.stage == stagePreSelect && !s.dragging && len(s.chain) > 0 {
		s.level = min(max(s.level+step, 0), len(s.chain)-1)
		s.setSel(s.chain[s.level], true)
		return
	}

	// Adjusting wheel: uniform selection scale.
	if s.stage == stageAdjusting && !s.sel.Empty() {
		grow := step * 4
		nr := s.sel.Outset(grow).Intersect(Rect{0, 0, s.f.w, s.f.h})
		if nr.Dx() >= 8 && nr.Dy() >= 8 {
			s.setSel(nr, false)
			s.annDirty = true
		}
	}
}

func (s *interactiveSession) onKeyDown(vk uint32) bool {
	ctrl := keyDown(win.VK_CONTROL)
	shift := keyDown(win.VK_SHIFT)
	alt := keyDown(win.VK_MENU)

	// Text annotation inline typing mode.
	if s.typingText {
		switch vk {
		case win.VK_ESCAPE:
			s.commitTextAnnotation()
			return true
		case win.VK_BACK:
			r := []rune(s.textBuf)
			if len(r) > 0 {
				s.textBuf = string(r[:len(r)-1])
				if s.draftItem != nil {
					s.draftItem.Text = s.textBuf
					s.annDirty = true
					s.invalidateAll()
				}
			}
			return true
		case win.VK_RETURN:
			s.textBuf += "\n"
			if s.draftItem != nil {
				s.draftItem.Text = s.textBuf
				s.annDirty = true
				s.invalidateAll()
			}
			return true
		}
		return false
	}

	// Global capture/annotation shortcuts (matching standard Built-in Shortcuts!).
	switch vk {
	case win.VK_ESCAPE:
		if s.doc.SelectedID != 0 {
			s.doc.SelectedID = 0
			s.invalidateAll()
			return true
		}
		s.cancel()
		return true
	case win.VK_RETURN:
		if !s.sel.Empty() {
			s.finishWith(ActionCopy)
		}
		return true
	case win.VK_SPACE:
		if !s.dragging {
			s.showHUD = !s.showHUD
			s.invalidateAll()
		}
		return true
	case win.VK_F1:
		if !ctrl {
			s.showHints = !s.showHints
			s.invalidateAll()
		}
		return true
	case win.VK_F3:
		if !s.sel.Empty() {
			s.finishWith(ActionPin)
		}
		return true
	case win.VK_F5:
		s.refreshScreenFrame()
		return true
	case win.VK_TAB:
		if ctrl {
			s.modeSwitcherOn = true
			if shift {
				s.mode = CaptureMode((int(s.mode) + 3) % 4)
			} else {
				s.mode = CaptureMode((int(s.mode) + 1) % 4)
			}
			s.showToast("模式: " + s.mode.Label())
			s.invalidateAll()
			return true
		}
		if s.stage == stageAnnotating && s.activeTool == annotate.ToolGeometry {
			if s.geoShape == annotate.ShapeRect {
				s.geoShape = annotate.ShapeEllipse
			} else {
				s.geoShape = annotate.ShapeRect
			}
			s.invalidateAll()
			return true
		}
		// Toggle window vs element detection!
		if s.detectMode == DetectElements {
			s.detectMode = DetectWindowsOnly
			s.showToast("检测模式: 仅窗口")
		} else {
			s.detectMode = DetectElements
			s.showToast("检测模式: 检测元素")
		}
		if s.stage == stagePreSelect && s.hasMouse {
			s.hover(s.mouseX, s.mouseY)
		}
		return true
	case win.VK_DELETE, win.VK_BACK:
		if s.doc.DeleteSelected() {
			s.annDirty = true
			s.invalidateAll()
			return true
		}
	case win.VK_SHIFT:
		if s.shouldShowLoupe() {
			s.cycleColorFormat()
			s.invalidateAll()
			return true
		}
	case win.VK_MENU:
		s.invalidateAll()
		return true
	case win.VK_OEM_3: // Backtick ` -> toggle cursor capture
		s.showCursor = !s.showCursor
		if s.showCursor {
			s.showToast("显示鼠标光标: 开")
		} else {
			s.showToast("显示鼠标光标: 关")
		}
		s.invalidateAll()
		return true
	case win.VK_LEFT, win.VK_RIGHT, win.VK_UP, win.VK_DOWN:
		s.nudgeSelection(vk, ctrl, shift)
		return true
	}

	// Letter/symbol shortcuts.
	switch vk {
	case 'A':
		if ctrl {
			s.selectMonitorOrAll()
			return true
		}
		if !alt && !shift {
			s.nudgeCursor(-1, 0)
			return true
		}
	case 'W':
		if alt {
			if !s.sel.Empty() {
				s.finishWith(ActionWindowPin)
			}
			return true
		}
		if ctrl {
			s.cancel()
			return true
		}
		if !shift {
			s.nudgeCursor(0, -1)
			return true
		}
	case 'S':
		if ctrl && shift {
			if !s.sel.Empty() {
				s.finishWith(ActionQuickSave)
			}
			return true
		}
		if ctrl {
			if !s.sel.Empty() {
				s.finishWith(ActionSave)
			}
			return true
		}
		if !alt && !shift {
			s.nudgeCursor(0, 1)
			return true
		}
	case 'D':
		if alt {
			if !s.sel.Empty() {
				s.finishWith(ActionStitch)
			}
			return true
		}
		if !ctrl && !shift {
			s.nudgeCursor(1, 0)
			return true
		}
	case 'C':
		if ctrl && !shift && !alt {
			if !s.sel.Empty() {
				s.finishWith(ActionCopy)
			}
			return true
		}
		if shift && !ctrl {
			if !s.sel.Empty() {
				s.finishWith(ActionOCR)
			}
			return true
		}
		if alt {
			s.outCoords = s.currentCoordsString()
			s.finishWith(ActionCoordsCopy)
			return true
		}
		// Plain C: eyedropper while annotating OR copy color & exit!
		col := s.colorUnderCursor()
		if s.stage == stageAnnotating && s.activeTool != annotate.ToolNone {
			if s.activeTool == annotate.ToolHighlighter {
				s.hlColor = col
			} else {
				s.toolColor = col
			}
			if sel := s.doc.Selected(); sel != nil {
				sel.Color = col
				s.annDirty = true
			}
			s.showToast("颜色已应用: " + s.formatColor(col))
			s.invalidateAll()
			return true
		}
		s.outColor = s.formatColor(col)
		s.finishWith(ActionColorCopy)
		return true
	case 'P':
		if ctrl {
			if !s.sel.Empty() {
				s.finishWith(ActionPrint)
			}
			return true
		}
		s.relCoords = !s.relCoords
		s.invalidateAll()
		return true
	case 'T':
		if ctrl && !s.sel.Empty() {
			s.finishWith(ActionPin)
			return true
		}
	case 'Q':
		if ctrl && !s.sel.Empty() {
			s.finishWith(ActionTranslate)
			return true
		}
		if shift && !s.sel.Empty() {
			s.finishWith(ActionTableOCR)
			return true
		}
		s.qrEnabled = !s.qrEnabled
		if s.qrEnabled {
			s.triggerAsyncQR()
		}
		s.invalidateAll()
		return true
	case 'E':
		if shift && !s.sel.Empty() {
			s.finishWith(ActionDocOCR)
			return true
		}
		if ctrl {
			if s.doc.EditMode == annotate.ReEditEnabled {
				s.doc.EditMode = annotate.ReEditDisabled
				s.showToast("标注二次编辑: 关")
			} else {
				s.doc.EditMode = annotate.ReEditEnabled
				s.showToast("标注二次编辑: 开")
			}
			s.invalidateAll()
			return true
		}
	case 'F':
		if shift && !s.sel.Empty() {
			s.finishWith(ActionFormulaOCR)
			return true
		}
	case 'L':
		if !ctrl && !alt && !s.sel.Empty() {
			s.finishWith(ActionLongShot)
			return true
		}
	case 'G':
		if !ctrl && !alt && !s.sel.Empty() {
			s.finishWith(ActionRecord)
			return true
		}
	case 'Z':
		if ctrl && shift {
			s.doc.ClearAll()
			s.annDirty = true
			s.invalidateAll()
			return true
		}
		if ctrl {
			if s.doc.Undo() {
				s.annDirty = true
				s.invalidateAll()
			}
			return true
		}
		if s.activeTool == annotate.ToolSerial {
			s.serialNext++
			s.invalidateAll()
			return true
		}
	case 'X':
		if s.activeTool == annotate.ToolSerial && s.serialNext > 0 {
			s.serialNext--
			s.invalidateAll()
			return true
		}
	case 'Y':
		if ctrl {
			if s.doc.Redo() {
				s.annDirty = true
				s.invalidateAll()
			}
			return true
		}
	case 'R':
		if !ctrl && !alt {
			s.stepRectHistory(!shift)
			return true
		}
	case win.VK_OEM_COMMA: // , previous screenshot history
		s.stepShotHistory(-1)
		return true
	case win.VK_OEM_PERIOD: //. next screenshot history
		s.stepShotHistory(1)
		return true
	}

	// Shift+1..0, -, =, [ -> All 13 Annotation Tool Shortcuts!
	if shift && !ctrl && !alt && !s.sel.Empty() {
		var tool annotate.ToolKind
		switch vk {
		case '1':
			tool = annotate.ToolGeometry
		case '2':
			tool = annotate.ToolBrokenLine
		case '3':
			tool = annotate.ToolArrow
		case '4':
			tool = annotate.ToolSerial
		case '5':
			tool = annotate.ToolPencil
		case '6':
			tool = annotate.ToolHighlighter
		case '7':
			tool = annotate.ToolMosaic
		case '8':
			tool = annotate.ToolText
		case '9':
			tool = annotate.ToolEraser
		case '0':
			tool = annotate.ToolSpotlight
		case win.VK_OEM_MINUS:
			tool = annotate.ToolWatermark
		case win.VK_OEM_PLUS:
			tool = annotate.ToolMagnifier
		case win.VK_OEM_4: // '['
			tool = annotate.ToolAutoMosaic
		}
		if tool != annotate.ToolNone {
			s.selectTool(tool)
			return true
		}
	}
	return false
}

func (s *interactiveSession) selectTool(tool annotate.ToolKind) {
	if s.typingText {
		s.commitTextAnnotation()
	}
	if s.activeTool == tool {
		s.activeTool = annotate.ToolNone
		s.stage = stageAdjusting
		s.invalidateAll()
		return
	}
	s.activeTool = tool
	s.stage = stageAnnotating
	s.doc.SelectedID = 0
	if tool == annotate.ToolWatermark {
		if s.doc.Watermark == nil {
			wm := annotate.DefaultWatermarkSpec()
			wm.Text = "SnipGlyph $yyyy-MM-dd$"
			s.doc.Watermark = &wm
		}
		s.annDirty = true
	}
	if tool == annotate.ToolAutoMosaic && len(s.doc.AutoTargets) == 0 && !s.sel.Empty() {
		// Scan QR/barcodes immediately; OCR targets populated if callback provided.
		bgra := s.f.crop(s.sel)
		var codes []annotate.CodeBox
		if hits, err := native.DecodeBarcodesBGRA(bgra, s.sel.Dx(), s.sel.Dy(), false); err == nil {
			for _, h := range hits {
				if len(h.Points) >= 2 {
					minX, minY := h.Points[0][0], h.Points[0][1]
					maxX, maxY := minX, minY
					for _, pt := range h.Points[1:] {
						minX = min(minX, pt[0])
						minY = min(minY, pt[1])
						maxX = max(maxX, pt[0])
						maxY = max(maxY, pt[1])
					}
					codes = append(codes, annotate.CodeBox{
						Text: h.Text,
						Rect: annotate.RectF{X: minX, Y: minY, W: max(20, maxX-minX), H: max(20, maxY-minY)},
					})
				}
			}
		}
		var ocrBoxes []annotate.TextBox
		if s.opts.AutoMosaicOCR != nil {
			ocrBoxes = s.opts.AutoMosaicOCR(s.sel, bgra)
		}
		s.doc.AutoTargets = annotate.DetectPIITargets(ocrBoxes, codes, true)
		s.annDirty = true
		s.showToast(fmt.Sprintf("自动马赛克: 检测到 %d 处目标", len(s.doc.AutoTargets)))
	}
	s.invalidateAll()
}

func (s *interactiveSession) onAnnotateDown(x, y int) {
	lx, ly := float32(x-s.sel.Left), float32(y-s.sel.Top)

	// Auto-Mosaic click toggles target under cursor (syncing duplicates).
	if s.activeTool == annotate.ToolAutoMosaic {
		for i, tgt := range s.doc.AutoTargets {
			r := tgt.Rect.Normalized()
			if lx >= r.X && lx <= r.X+r.W && ly >= r.Y && ly <= r.Y+r.H {
				s.doc.ToggleAutoTarget(i)
				s.annDirty = true
				s.invalidateAll()
				return
			}
		}
		return
	}

	// Text tool: click places text box and enters inline typing.
	if s.activeTool == annotate.ToolText {
		if s.typingText {
			s.commitTextAnnotation()
		}
		it := &annotate.Item{
			Tool:     annotate.ToolText,
			Rect:     annotate.RectF{X: lx, Y: ly, W: 140, H: s.textFontSize * 1.4},
			Color:    s.toolColor,
			Opacity:  1,
			FontName: "Microsoft YaHei UI",
			FontSize: s.textFontSize,
			Wrap:     annotate.WrapWordOrAnywhere,
		}
		s.doc.Add(it)
		s.draftItem = it
		s.typingText = true
		s.textBuf = ""
		s.annDirty = true
		s.invalidateAll()
		return
	}

	// Alt+Drag duplicate selected vector object!
	if keyDown(win.VK_MENU) {
		if hit := s.doc.HitTest(lx, ly, s.activeTool, s.hlMode, !s.mosaicBrush, !s.eraserBrush); hit != nil {
			if dup := s.doc.DuplicateAltDrag(hit.ID, 12, 12); dup != nil {
				s.annDirty = true
				s.invalidateAll()
				return
			}
		}
	}

	col := s.toolColor
	if s.activeTool == annotate.ToolHighlighter {
		col = s.hlColor
	}
	it := &annotate.Item{
		Tool:            s.activeTool,
		Color:           col,
		Opacity:         1,
		Start:           annotate.Pt{X: lx, Y: ly},
		End:             annotate.Pt{X: lx, Y: ly},
		Rect:            annotate.RectF{X: lx, Y: ly, W: 0, H: 0},
		StrokeWidth:     s.strokeWidth,
		GeoShape:        s.geoShape,
		Filled:          s.geoFilled,
		ArrowShape:      s.arrowShape,
		RoundJoin:       true,
		RoundCap:        true,
		SmoothStroke:    true,
		HighlighterMode: s.hlMode,
		Blend:           s.hlBlend,
		SerialFormat:    s.serialFmt,
		SerialStyle:     s.serialStyle,
		SerialNumber:    s.serialNext,
		SerialSize:      28,
		MosaicMode:      s.mosaicMode,
		MosaicBrush:     s.mosaicBrush,
		MosaicStrength:  s.mosaicStrength,
		EraserBrush:     s.eraserBrush,
		MagShape:        annotate.ShapeEllipse,
		MagZoom:         s.magZoom,
		LensCenter:      annotate.Pt{X: lx, Y: ly},
		MagConnector:    annotate.ConnectorLine,
		MagEraseMarks:   true,
		MagAntiAlias:    true,
	}
	if s.activeTool == annotate.ToolPencil || s.activeTool == annotate.ToolBrokenLine ||
		(s.activeTool == annotate.ToolMosaic && s.mosaicBrush) ||
		(s.activeTool == annotate.ToolEraser && s.eraserBrush) {
		it.Points = []annotate.Pt{{X: lx, Y: ly}}
		if s.activeTool == annotate.ToolEraser {
			it.StrokeWidth = max(12, s.strokeWidth*3)
		}
	}
	if s.activeTool == annotate.ToolHighlighter {
		it.StrokeWidth = max(16, s.strokeWidth*4)
	}
	if s.activeTool == annotate.ToolSerial {
		s.serialNext++
	}
	s.doc.Add(it)
	s.draftItem = it
	s.drawingAnn = true
	win.SetCapture(s.hwnd)
	s.annDirty = true
	s.invalidateAll()
}

func (s *interactiveSession) onAnnotateMove(x, y int) {
	if s.draftItem == nil {
		return
	}
	lx, ly := float32(x-s.sel.Left), float32(y-s.sel.Top)
	it := s.draftItem
	shift := keyDown(win.VK_SHIFT)

	switch it.Tool {
	case annotate.ToolPencil, annotate.ToolBrokenLine:
		it.Points = append(it.Points, annotate.Pt{X: lx, Y: ly})
	case annotate.ToolMosaic:
		if it.MosaicBrush {
			it.Points = append(it.Points, annotate.Pt{X: lx, Y: ly})
		} else {
			it.Rect = annotate.RectF{X: it.Start.X, Y: it.Start.Y, W: lx - it.Start.X, H: ly - it.Start.Y}
		}
	case annotate.ToolEraser:
		if it.EraserBrush {
			it.Points = append(it.Points, annotate.Pt{X: lx, Y: ly})
		} else {
			it.Rect = annotate.RectF{X: it.Start.X, Y: it.Start.Y, W: lx - it.Start.X, H: ly - it.Start.Y}
		}
	case annotate.ToolArrow, annotate.ToolHighlighter:
		if it.Tool == annotate.ToolHighlighter && it.HighlighterMode == annotate.HighlighterRect {
			w, h := lx-it.Start.X, ly-it.Start.Y
			if shift {
				m := max(absF(w), absF(h))
				w = copySign(m, w)
				h = copySign(m, h)
			}
			it.Rect = annotate.RectF{X: it.Start.X, Y: it.Start.Y, W: w, H: h}
		} else {
			ex, ey := lx, ly
			if shift {
				ex, ey = snapAngle45(it.Start.X, it.Start.Y, lx, ly)
			}
			it.End = annotate.Pt{X: ex, Y: ey}
		}
	case annotate.ToolSerial:
		if math.Hypot(float64(lx-it.Start.X), float64(ly-it.Start.Y)) > 16 {
			it.HasArrow = true
			ex, ey := lx, ly
			if shift {
				ex, ey = snapAngle45(it.Start.X, it.Start.Y, lx, ly)
			}
			it.ArrowTip = annotate.Pt{X: ex, Y: ey}
		}
	case annotate.ToolMagnifier:
		w, h := lx-it.Start.X, ly-it.Start.Y
		it.Rect = annotate.RectF{X: it.Start.X, Y: it.Start.Y, W: w, H: h}
		r := it.Rect.Normalized()
		it.LensCenter = annotate.Pt{X: r.X + r.W/2 + r.W*1.2, Y: r.Y + r.H/2}
	default: // Geometry, Spotlight
		w, h := lx-it.Start.X, ly-it.Start.Y
		if shift {
			m := max(absF(w), absF(h))
			w = copySign(m, w)
			h = copySign(m, h)
		}
		it.Rect = annotate.RectF{X: it.Start.X, Y: it.Start.Y, W: w, H: h}
	}
	s.annDirty = true
	s.invalidateAll()
}

func (s *interactiveSession) onAnnotateUp(x, y int) {
	s.drawingAnn = false
	s.draftItem = nil
	win.ReleaseCapture()
	s.annDirty = true
	s.invalidateAll()
}

func (s *interactiveSession) onChar(r rune) {
	if r < 0x20 || s.draftItem == nil {
		return
	}
	s.textBuf += string(r)
	s.draftItem.Text = s.textBuf
	s.annDirty = true
	s.invalidateAll()
}

func (s *interactiveSession) commitTextAnnotation() {
	if s.draftItem != nil && strings.TrimSpace(s.draftItem.Text) == "" {
		s.doc.Delete(s.draftItem.ID)
	}
	s.typingText = false
	s.draftItem = nil
	s.textBuf = ""
	s.annDirty = true
	s.invalidateAll()
}

func (s *interactiveSession) nudgeSelection(vk uint32, ctrl, shift bool) {
	if s.sel.Empty() {
		return
	}
	r := s.sel
	switch {
	case shift: // Shrink corresponding edge inward by 1px
		switch vk {
		case win.VK_LEFT:
			r.Right = max(r.Left+1, r.Right-1)
		case win.VK_RIGHT:
			r.Left = min(r.Right-1, r.Left+1)
		case win.VK_UP:
			r.Bottom = max(r.Top+1, r.Bottom-1)
		case win.VK_DOWN:
			r.Top = min(r.Bottom-1, r.Top+1)
		}
	case ctrl: // Expand corresponding edge outward by 1px
		switch vk {
		case win.VK_LEFT:
			r.Left = max(0, r.Left-1)
		case win.VK_RIGHT:
			r.Right = min(s.f.w, r.Right+1)
		case win.VK_UP:
			r.Top = max(0, r.Top-1)
		case win.VK_DOWN:
			r.Bottom = min(s.f.h, r.Bottom+1)
		}
	default: // Move selection 1px
		switch vk {
		case win.VK_LEFT:
			if r.Left > 0 {
				r = r.Add(-1, 0)
			}
		case win.VK_RIGHT:
			if r.Right < s.f.w {
				r = r.Add(1, 0)
			}
		case win.VK_UP:
			if r.Top > 0 {
				r = r.Add(0, -1)
			}
		case win.VK_DOWN:
			if r.Bottom < s.f.h {
				r = r.Add(0, 1)
			}
		}
	}
	s.setSel(r, false)
	s.annDirty = true
}

func (s *interactiveSession) nudgeCursor(dx, dy int) {
	var pt win.POINT
	if win.GetCursorPos(&pt) {
		procSetCursorPos.Call(uintptr(int(pt.X)+dx), uintptr(int(pt.Y)+dy))
	}
}

func (s *interactiveSession) selectMonitorOrAll() {
	s.allScreensToggle = (s.allScreensToggle + 1) % 2
	if s.allScreensToggle == 1 {
		for _, m := range s.lay.monitors {
			if m.Contains(s.mouseX, s.mouseY) {
				s.setSel(m, false)
				s.stage = stageAdjusting
				s.triggerAsyncQR()
				s.invalidateAll()
				return
			}
		}
	}
	s.setSel(Rect{0, 0, s.f.w, s.f.h}, false)
	s.stage = stageAdjusting
	s.triggerAsyncQR()
	s.invalidateAll()
}

func (s *interactiveSession) stepRectHistory(older bool) {
	rects := GlobalHistory.Rects()
	if len(rects) == 0 {
		s.showToast("无历史选区记录")
		return
	}
	if s.rectHistIdx < 0 {
		s.rectHistIdx = len(rects) - 1
	} else if older {
		s.rectHistIdx = max(0, s.rectHistIdx-1)
	} else {
		s.rectHistIdx = min(len(rects)-1, s.rectHistIdx+1)
	}
	r := rects[s.rectHistIdx].Add(-s.vs.Left, -s.vs.Top).Intersect(Rect{0, 0, s.f.w, s.f.h})
	if !r.Empty() {
		s.setSel(r, false)
		s.stage = stageAdjusting
		s.showToast(fmt.Sprintf("选区历史 %d/%d", s.rectHistIdx+1, len(rects)))
		s.invalidateAll()
	}
}

func (s *interactiveSession) stepShotHistory(delta int) {
	shots := GlobalHistory.Shots()
	if len(shots) == 0 {
		s.showToast("无历史截图记录")
		return
	}
	if s.shotHistIdx < 0 {
		s.shotHistIdx = len(shots) - 1
	} else {
		s.shotHistIdx = max(0, min(len(shots)-1, s.shotHistIdx+delta))
	}
	rec := shots[s.shotHistIdx]
	r := rec.Bounds.Add(-s.vs.Left, -s.vs.Top).Intersect(Rect{0, 0, s.f.w, s.f.h})
	if !r.Empty() {
		s.setSel(r, false)
		s.stage = stageAdjusting
		s.showToast(fmt.Sprintf("截图历史 %d/%d", s.shotHistIdx+1, len(shots)))
		s.invalidateAll()
	}
}

func (s *interactiveSession) refreshScreenFrame() {
	// Briefly hide overlay, re-grab frozen frame preserving selection & annotations!
	win.ShowWindow(s.hwnd, win.SW_HIDE)
	nf, err := grab(s.vs)
	win.ShowWindow(s.hwnd, win.SW_SHOW)
	win.SetForegroundWindow(s.hwnd)
	if err == nil && nf != nil {
		s.f.close()
		s.f = nf
		s.annDirty = true
		s.triggerAsyncQR()
		s.invalidateAll()
	}
}

func (s *interactiveSession) triggerAsyncQR() {
	if !s.qrEnabled || s.sel.Empty() || !native.Available() {
		return
	}
	r := s.sel.Intersect(Rect{0, 0, s.f.w, s.f.h})
	if r.Dx() < 16 || r.Dy() < 16 || r.Dx()*r.Dy() > 4096*4096 {
		return
	}
	pix := s.f.crop(r)
	go func() {
		hits, err := native.DecodeBarcodesBGRA(pix, r.Dx(), r.Dy(), true)
		txt := ""
		if err == nil && len(hits) > 0 {
			txt = hits[0].Text
		}
		s.qrMu.Lock()
		s.qrText = txt
		s.qrRect = r
		s.qrMu.Unlock()
		if txt != "" && s.hwnd != 0 {
			win.InvalidateRect(s.hwnd, nil, false)
		}
	}()
}

func (s *interactiveSession) getQRText() string {
	s.qrMu.Lock()
	defer s.qrMu.Unlock()
	return s.qrText
}

func (s *interactiveSession) colorUnderCursor() color.NRGBA {
	if !s.hasMouse || s.f == nil {
		return color.NRGBA{0, 0, 0, 255}
	}
	mx := min(max(s.mouseX, 0), s.f.w-1)
	my := min(max(s.mouseY, 0), s.f.h-1)
	idx := (my*s.f.w + mx) * 4
	return color.NRGBA{R: s.f.pix[idx+2], G: s.f.pix[idx+1], B: s.f.pix[idx], A: 255}
}

func (s *interactiveSession) cycleColorFormat() {
	n := len(s.colorFmts)
	if n == 0 {
		return
	}
	for i := 1; i <= n; i++ {
		idx := (s.colorIdx + i) % n
		if s.colorFmts[idx].Enabled {
			s.colorIdx = idx
			return
		}
	}
	s.colorIdx = (s.colorIdx + 1) % n
}

func (s *interactiveSession) formatColor(c color.NRGBA) string {
	if s.colorIdx >= 0 && s.colorIdx < len(s.colorFmts) {
		return colorpick.Format(s.colorFmts[s.colorIdx].Template, c)
	}
	return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
}

func (s *interactiveSession) currentCoordsString() string {
	x, y := s.mouseX+s.vs.Left, s.mouseY+s.vs.Top
	if s.relCoords && !s.sel.Empty() {
		x, y = s.mouseX-s.sel.Left, s.mouseY-s.sel.Top
	}
	return fmt.Sprintf("%d, %d", x, y)
}

func (s *interactiveSession) shouldShowLoupe() bool {
	if !s.hasMouse || s.opts.LoupeMode == "never" {
		return false
	}
	if s.opts.LoupeMode == "always" {
		return true
	}
	if s.stage == stagePreSelect {
		return true
	}
	return keyDown(win.VK_MENU)
}

func (s *interactiveSession) showToast(msg string) {
	s.toastMsg = msg
	s.toastUntil = time.Now().Add(1500 * time.Millisecond)
}

func (s *interactiveSession) setSel(r Rect, animate bool) {
	if r == s.sel {
		return
	}
	s.sel = r
	s.annDirty = true
	if r.Empty() {
		s.dispInit = false
		s.invalidateAll()
		return
	}
	if !animate || !s.dispInit || s.th.ReducedMotion {
		s.dispL.SetImmediate(float32(r.Left))
		s.dispT.SetImmediate(float32(r.Top))
		s.dispR.SetImmediate(float32(r.Right))
		s.dispB.SetImmediate(float32(r.Bottom))
		s.dispInit = true
		s.invalidateAll()
		return
	}
	s.dispL.To(float32(r.Left), snapGlideDur, motion.FluentDecel, false)
	s.dispT.To(float32(r.Top), snapGlideDur, motion.FluentDecel, false)
	s.dispR.To(float32(r.Right), snapGlideDur, motion.FluentDecel, false)
	s.dispB.To(float32(r.Bottom), snapGlideDur, motion.FluentDecel, false)
	s.startAnimTimer()
	s.invalidateAll()
}

func (s *interactiveSession) currentDispSel(now time.Time) Rect {
	if !s.dispInit {
		return s.sel
	}
	l, _ := s.dispL.Sample(now)
	t, _ := s.dispT.Sample(now)
	r, _ := s.dispR.Sample(now)
	b, _ := s.dispB.Sample(now)
	return Rect{int(math.Round(float64(l))), int(math.Round(float64(t))), int(math.Round(float64(r))), int(math.Round(float64(b)))}
}

func (s *interactiveSession) startAnimTimer() {
	if !s.animTimerOn && s.hwnd != 0 {
		procSetTimer.Call(uintptr(s.hwnd), sessAnimTimerID, 8, 0)
		s.animTimerOn = true
	}
}

func (s *interactiveSession) stopAnimTimer() {
	if s.animTimerOn && s.hwnd != 0 {
		procKillTimer.Call(uintptr(s.hwnd), sessAnimTimerID)
		s.animTimerOn = false
	}
}

func (s *interactiveSession) tickAnim() {
	now := time.Now()
	_, a1 := s.dispL.Sample(now)
	_, a2 := s.dispT.Sample(now)
	_, a3 := s.dispR.Sample(now)
	_, a4 := s.dispB.Sample(now)
	s.invalidateAll()
	if !a1 && !a2 && !a3 && !a4 {
		s.stopAnimTimer()
	}
}

func (s *interactiveSession) invalidateAll() {
	if s.hwnd != 0 {
		win.InvalidateRect(s.hwnd, nil, false)
	}
}

func (s *interactiveSession) finishWith(act PostAction) {
	if s.typingText {
		s.commitTextAnnotation()
	}
	s.outAction = act
	s.done = true
	win.PostQuitMessage(0)
}

func (s *interactiveSession) cancel() {
	s.canceled = true
	s.done = true
	win.PostQuitMessage(0)
}

// ---------- Painting (Frozen Frame + Annotated Selection + Info Bar + Toolbar + Loupe) ----------

func (s *interactiveSession) ensureAnnBitmap(ref win.HDC, r Rect) {
	if r.Empty() || (!s.annDirty && s.annBaseRect == r && s.annDib.dc != 0) {
		return
	}
	w, h := r.Dx(), r.Dy()
	if w != s.annDibW || h != s.annDibH || s.annDib.dc == 0 {
		s.annDib.close()
		if err := s.annDib.init(ref, w, h); err != nil {
			return
		}
		s.annDibW, s.annDibH = w, h
	}
	baseBGRA := s.f.crop(r)
	baseImg := BGRAToNRGBA(baseBGRA, w, h, true)
	comp := annotate.Composite(baseImg, s.doc, annotate.RenderOptions{
		IncludeWatermark: true,
		Now:              time.Now(),
	})
	bgra := NRGBAToBGRA(comp)
	copy(s.annDib.pix, bgra)
	s.annBaseRect = r
	s.annDirty = false
}

func (s *interactiveSession) paint() {
	var ps win.PAINTSTRUCT
	hdc := win.BeginPaint(s.hwnd, &ps)
	defer win.EndPaint(s.hwnd, &ps)

	r := Rect{int(ps.RcPaint.Left), int(ps.RcPaint.Top), int(ps.RcPaint.Right), int(ps.RcPaint.Bottom)}.
		Intersect(Rect{0, 0, s.f.w, s.f.h})
	if r.Empty() || !s.ensureScratch(hdc, r.Dx(), r.Dy()) {
		return
	}
	mem := s.scratch.dc
	win.BitBlt(mem, 0, 0, int32(r.Dx()), int32(r.Dy()), s.f.dim.dc, int32(r.Left), int32(r.Top), win.SRCCOPY)

	dispSel := s.currentDispSel(time.Now())
	if !dispSel.Empty() {
		if inter := dispSel.Intersect(r); !inter.Empty() {
			if len(s.doc.Items) > 0 || s.doc.Watermark != nil || len(s.doc.AutoTargets) > 0 {
				s.ensureAnnBitmap(hdc, dispSel)
				if s.annDib.dc != 0 {
					win.BitBlt(mem, int32(inter.Left-r.Left), int32(inter.Top-r.Top), int32(inter.Dx()), int32(inter.Dy()),
						s.annDib.dc, int32(inter.Left-dispSel.Left), int32(inter.Top-dispSel.Top), win.SRCCOPY)
				}
			} else {
				win.BitBlt(mem, int32(inter.Left-r.Left), int32(inter.Top-r.Top), int32(inter.Dx()), int32(inter.Dy()),
					s.f.orig.dc, int32(inter.Left), int32(inter.Top), win.SRCCOPY)
			}
		}
	}

	if s.rt != nil && s.brush != nil {
		sub := struct{ Left, Top, Right, Bottom int32 }{0, 0, int32(r.Dx()), int32(r.Dy())}
		if hr := s.rt.BindDC(uintptr(mem), &sub); !hr.Failed() {
			s.rt.BeginDraw()
			ox, oy := -r.Left, -r.Top

			// Optional guides (Alt-hold or Always).
			if keyDown(win.VK_MENU) && s.hasMouse {
				s.drawGuides(dispSel, ox, oy)
			}
			if !dispSel.Empty() {
				s.drawSelectionFrame(dispSel.Add(ox, oy))
				if s.showGrid {
					s.drawRuleOfThirds(dispSel.Add(ox, oy))
				}
			}
			// Non-rectangular polygon/freehand stroke preview.
			s.drawPolyPreviews(ox, oy)

			// Auto-Mosaic hover highlight boxes (Blue/Red/Green).
			if s.activeTool == annotate.ToolAutoMosaic && !dispSel.Empty() {
				s.drawAutoMosaicBoxes(dispSel, ox, oy)
			}

			// Info Bar & Floating Toolbar when HUD enabled.
			s.infoButtons = s.infoButtons[:0]
			s.toolbarButtons = s.toolbarButtons[:0]
			s.styleButtons = s.styleButtons[:0]
			if !dispSel.Empty() && s.showHUD {
				s.drawInfoBar(dispSel, ox, oy)
				if s.stage != stagePreSelect {
					s.drawToolbar(dispSel, ox, oy)
					if s.stage == stageAnnotating && s.activeTool != annotate.ToolNone {
						s.drawStyleBar(dispSel, ox, oy)
					}
				}
			}

			// Mode switcher HUD (Ctrl+Tab).
			if s.modeSwitcherOn {
				s.drawModeSwitcherHUD(ox, oy)
			}

			// Color Picker & Magnifier Loupe.
			if s.shouldShowLoupe() {
				s.drawColorLoupe(ox, oy)
			}

			// Transient toast banner.
			if s.toastMsg != "" && time.Now().Before(s.toastUntil) {
				s.drawToastBanner(ox, oy)
			}

			s.rt.EndDraw()
		}
	}

	win.BitBlt(hdc, int32(r.Left), int32(r.Top), int32(r.Dx()), int32(r.Dy()), mem, 0, 0, win.SRCCOPY)
}

func (s *interactiveSession) setColor(c gfx.Color) {
	d := c.D2D()
	s.brush.SetColor(&d)
}

func (s *interactiveSession) drawText(txt string, tf *com.IDWriteTextFormat, r gfx.Rect, c gfx.Color) {
	if tf == nil || txt == "" || s.dwFactory == nil {
		return
	}
	u16 := utf16.Encode([]rune(txt))
	tl, err := s.dwFactory.CreateTextLayoutUTF16(u16, tf, max(1, r.W), max(1, r.H))
	if err != nil || tl == nil {
		return
	}
	defer com.Release(&tl)
	s.setColor(c)
	s.rt.DrawTextLayout(com.D2D1_POINT_2F{X: r.X, Y: r.Y}, tl, s.brush, com.D2D1_DRAW_TEXT_OPTIONS_CLIP)
}

func (s *interactiveSession) drawSelectionFrame(r Rect) {
	pal := s.th.Palette
	t := float32(s.border)
	outer := com.D2D1_RECT_F{Left: float32(r.Left) - t - 0.5, Top: float32(r.Top) - t - 0.5, Right: float32(r.Right) + t + 0.5, Bottom: float32(r.Bottom) + t + 0.5}
	s.setColor(gfx.RGBA(0, 0, 0, 0.4))
	s.rt.DrawRectangle(&outer, s.brush, 1.0, nil)

	accentR := com.D2D1_RECT_F{Left: float32(r.Left) - t*0.5, Top: float32(r.Top) - t*0.5, Right: float32(r.Right) + t*0.5, Bottom: float32(r.Bottom) + t*0.5}
	s.setColor(pal.Accent)
	s.rt.DrawRectangle(&accentR, s.brush, t, nil)

	// 8 resize handles in Adjusting stage (4 corners + 4 midpoints).
	if s.stage == stageAdjusting {
		hr := 4.0 * s.scale
		mx, my := float32(r.Left+r.Right)/2, float32(r.Top+r.Bottom)/2
		pts := [][2]float32{
			{float32(r.Left), float32(r.Top)}, {mx, float32(r.Top)}, {float32(r.Right), float32(r.Top)},
			{float32(r.Right), my}, {float32(r.Right), float32(r.Bottom)}, {mx, float32(r.Bottom)},
			{float32(r.Left), float32(r.Bottom)}, {float32(r.Left), my},
		}
		for _, p := range pts {
			el := com.D2D1_ELLIPSE{Point: com.D2D1_POINT_2F{X: p[0], Y: p[1]}, RadiusX: hr, RadiusY: hr}
			s.setColor(gfx.Hex(0xFFFFFF, 1))
			s.rt.FillEllipse(&el, s.brush)
			s.setColor(pal.Accent)
			s.rt.DrawEllipse(&el, s.brush, 1.5*s.scale, nil)
		}
	}
}

func (s *interactiveSession) drawGuides(sel Rect, ox, oy int) {
	s.setColor(gfx.RGBA(96, 205, 255, 0.55))
	mx, my := float32(s.mouseX+ox), float32(s.mouseY+oy)
	s.rt.DrawLine(com.D2D1_POINT_2F{X: 0, Y: my}, com.D2D1_POINT_2F{X: float32(s.f.w), Y: my}, s.brush, 1, nil)
	s.rt.DrawLine(com.D2D1_POINT_2F{X: mx, Y: 0}, com.D2D1_POINT_2F{X: mx, Y: float32(s.f.h)}, s.brush, 1, nil)
	if !sel.Empty() {
		cx := float32(sel.Left+sel.Right)/2 + float32(ox)
		cy := float32(sel.Top+sel.Bottom)/2 + float32(oy)
		s.setColor(gfx.RGBA(255, 200, 80, 0.45))
		s.rt.DrawLine(com.D2D1_POINT_2F{X: cx, Y: float32(sel.Top + oy)}, com.D2D1_POINT_2F{X: cx, Y: float32(sel.Bottom + oy)}, s.brush, 1, nil)
		s.rt.DrawLine(com.D2D1_POINT_2F{X: float32(sel.Left + ox), Y: cy}, com.D2D1_POINT_2F{X: float32(sel.Right + ox), Y: cy}, s.brush, 1, nil)
	}
}

func (s *interactiveSession) drawRuleOfThirds(r Rect) {
	s.setColor(gfx.RGBA(255, 255, 255, 0.45))
	w, h := float32(r.Dx()), float32(r.Dy())
	for i := 1; i <= 2; i++ {
		f := float32(i) / 3.0
		x := float32(r.Left) + w*f
		y := float32(r.Top) + h*f
		s.rt.DrawLine(com.D2D1_POINT_2F{X: x, Y: float32(r.Top)}, com.D2D1_POINT_2F{X: x, Y: float32(r.Bottom)}, s.brush, 1, nil)
		s.rt.DrawLine(com.D2D1_POINT_2F{X: float32(r.Left), Y: y}, com.D2D1_POINT_2F{X: float32(r.Right), Y: y}, s.brush, 1, nil)
	}
}

func (s *interactiveSession) drawPolyPreviews(ox, oy int) {
	drawList := func(pts []PointF, col gfx.Color) {
		if len(pts) < 2 {
			return
		}
		s.setColor(col)
		for i := 0; i+1 < len(pts); i++ {
			s.rt.DrawLine(
				com.D2D1_POINT_2F{X: float32(pts[i].X) + float32(ox), Y: float32(pts[i].Y) + float32(oy)},
				com.D2D1_POINT_2F{X: float32(pts[i+1].X) + float32(ox), Y: float32(pts[i+1].Y) + float32(oy)},
				s.brush, 2*s.scale, nil,
			)
		}
	}
	for i, p := range s.polys {
		col := s.th.Palette.Accent
		if i < len(s.polySubtract) && s.polySubtract[i] {
			col = gfx.RGBA(232, 60, 60, 0.9)
		}
		drawList(p, col)
	}
	if len(s.activePoly) > 0 {
		drawList(s.activePoly, gfx.RGBA(96, 205, 255, 0.95))
	}
}

func (s *interactiveSession) drawAutoMosaicBoxes(sel Rect, ox, oy int) {
	lx, ly := float32(s.mouseX-sel.Left), float32(s.mouseY-sel.Top)
	for _, tgt := range s.doc.AutoTargets {
		r := tgt.Rect.Normalized()
		hovered := lx >= r.X && lx <= r.X+r.W && ly >= r.Y && ly <= r.Y+r.H
		var col gfx.Color
		switch {
		case hovered && tgt.Masked:
			col = gfx.RGBA(34, 197, 94, 0.95) // Green = click removes mosaic
		case hovered && !tgt.Masked:
			col = gfx.RGBA(239, 68, 68, 0.95) // Red = click adds mosaic
		default:
			col = gfx.RGBA(59, 130, 246, 0.75) // Blue = detected target hint
		}
		dr := com.D2D1_RECT_F{
			Left:   float32(sel.Left+ox) + r.X,
			Top:    float32(sel.Top+oy) + r.Y,
			Right:  float32(sel.Left+ox) + r.X + r.W,
			Bottom: float32(sel.Top+oy) + r.Y + r.H,
		}
		s.setColor(col)
		s.rt.DrawRectangle(&dr, s.brush, 1.5*s.scale, nil)
	}
}

func (s *interactiveSession) drawCapsule(r Rect, ox, oy int, rad float32) {
	fr := gfx.Rect{X: float32(r.Left + ox), Y: float32(r.Top + oy), W: float32(r.Dx()), H: float32(r.Dy())}
	sh := fr.Offset(0, 2*s.scale).Inset(-1*s.scale, -1*s.scale).Rounded(rad + s.scale)
	s.setColor(gfx.RGBA(0, 0, 0, 0.28))
	s.rt.FillRoundedRectangle(&sh, s.brush)

	rr := fr.Rounded(rad)
	s.setColor(gfx.RGBA(26, 28, 34, 0.93))
	s.rt.FillRoundedRectangle(&rr, s.brush)

	st := fr.Inset(0.5, 0.5).Rounded(rad - 0.5)
	s.setColor(gfx.RGBA(255, 255, 255, 0.14))
	s.rt.DrawRoundedRectangle(&st, s.brush, 1.0, nil)
}

func (s *interactiveSession) drawInfoBar(sel Rect, ox, oy int) {
	sc := s.scale
	h := int(28 * sc)
	gap := int(6 * sc)
	wVal, hVal := sel.Dx(), sel.Dy()
	unit := "px"
	if s.useDP {
		wVal = int(math.Round(float64(wVal) / float64(sc)))
		hVal = int(math.Round(float64(hVal) / float64(sc)))
		unit = "dp"
	}
	dimLabel := fmt.Sprintf("%d × %d %s", wVal, hVal, unit)

	type itemSpec struct {
		id     string
		label  string
		w      int
		active bool
	}
	items := []itemSpec{
		{id: "info:unit", label: dimLabel, w: int(102 * sc)},
	}
	if s.stage != stagePreSelect {
		items = append(items,
			itemSpec{id: "info:aspect", label: "锁比", w: int(38 * sc), active: s.lockAspect},
			itemSpec{id: "info:round", label: fmt.Sprintf("圆角%d", s.cornerRadius), w: int(50 * sc), active: s.cornerRadius > 0},
			itemSpec{id: "info:fx", label: effectLabel(s.effect), w: int(42 * sc), active: s.effect != EffectNone},
			itemSpec{id: "info:grid", label: "网格", w: int(38 * sc), active: s.showGrid},
			itemSpec{id: "info:refresh", label: "刷新", w: int(38 * sc)},
		)
		if s.mode != ModeRect {
			items = append(items,
				itemSpec{id: "info:add", label: "+区", w: int(34 * sc), active: !s.boolSubtract},
				itemSpec{id: "info:sub", label: "-区", w: int(34 * sc), active: s.boolSubtract},
			)
		}
		if s.getQRText() != "" {
			items = append(items, itemSpec{id: "info:qr", label: "识别二维码", w: int(76 * sc), active: true})
		}
	}

	totalW := int(8 * sc)
	for _, it := range items {
		totalW += it.w + int(3*sc)
	}
	x := min(max(sel.Left, int(6*sc)), max(int(6*sc), s.f.w-totalW-int(6*sc)))
	y := sel.Top - h - gap
	if y < int(6*sc) {
		y = sel.Top + gap
	}
	barR := Rect{x, y, x + totalW, y + h}
	s.drawCapsule(barR, ox, oy, 7*sc)

	cx := x + int(4*sc)
	for _, it := range items {
		br := Rect{cx, y + int(3*sc), cx + it.w, y + h - int(3*sc)}
		s.infoButtons = append(s.infoButtons, hitButton{rect: br, id: it.id, label: it.label, active: it.active})
		s.drawPillButton(br, it.label, "", it.active, s.hoverBtnID == it.id, ox, oy)
		cx += it.w + int(3*sc)
	}
}

func (s *interactiveSession) drawToolbar(sel Rect, ox, oy int) {
	sc := s.scale
	h := int(34 * sc)
	gap := int(8 * sc)

	// Compact 2-row floating toolbar so all 13 annotation tools + 12 actions fit crisply on any monitor/DPI!
	type tbSpec struct {
		id     string
		label  string
		w      int
		tool   annotate.ToolKind
		action PostAction
	}
	row1 := []tbSpec{
		{id: "t:geo", label: "图形", w: int(40 * sc), tool: annotate.ToolGeometry},
		{id: "t:arr", label: "箭头", w: int(40 * sc), tool: annotate.ToolArrow},
		{id: "t:brk", label: "折线", w: int(40 * sc), tool: annotate.ToolBrokenLine},
		{id: "t:ser", label: "序号", w: int(40 * sc), tool: annotate.ToolSerial},
		{id: "t:pen", label: "铅笔", w: int(40 * sc), tool: annotate.ToolPencil},
		{id: "t:hl", label: "荧光", w: int(40 * sc), tool: annotate.ToolHighlighter},
		{id: "t:mos", label: "马赛克", w: int(48 * sc), tool: annotate.ToolMosaic},
		{id: "t:auto", label: "智码", w: int(40 * sc), tool: annotate.ToolAutoMosaic},
		{id: "t:txt", label: "文本", w: int(40 * sc), tool: annotate.ToolText},
		{id: "t:era", label: "橡皮", w: int(40 * sc), tool: annotate.ToolEraser},
		{id: "t:spot", label: "聚光", w: int(40 * sc), tool: annotate.ToolSpotlight},
		{id: "t:mag", label: "放大", w: int(40 * sc), tool: annotate.ToolMagnifier},
		{id: "t:wm", label: "水印", w: int(40 * sc), tool: annotate.ToolWatermark},
		{id: "op:undo", label: "撤销", w: int(40 * sc)},
	}
	row2 := []tbSpec{
		{id: "a:long", label: "长图", w: int(42 * sc), action: ActionLongShot},
		{id: "a:rec", label: "录屏", w: int(42 * sc), action: ActionRecord},
		{id: "a:win", label: "窗贴", w: int(42 * sc), action: ActionWindowPin},
		{id: "a:sti", label: "拼图", w: int(42 * sc), action: ActionStitch},
		{id: "a:ocr", label: "OCR", w: int(44 * sc), action: ActionOCR},
		{id: "a:tr", label: "翻译", w: int(42 * sc), action: ActionTranslate},
		{id: "a:tbl", label: "表格", w: int(42 * sc), action: ActionTableOCR},
		{id: "a:fml", label: "公式", w: int(42 * sc), action: ActionFormulaOCR},
		{id: "a:doc", label: "文档", w: int(42 * sc), action: ActionDocOCR},
		{id: "a:pin", label: "贴图", w: int(48 * sc), action: ActionPin},
		{id: "a:save", label: "保存", w: int(48 * sc), action: ActionSave},
		{id: "a:copy", label: "复制", w: int(54 * sc), action: ActionCopy},
	}
	rowW := func(rs []tbSpec) int {
		tw := int(10 * sc)
		for _, sp := range rs {
			tw += sp.w + int(3*sc)
		}
		return tw
	}
	totalW := max(rowW(row1), rowW(row2))
	rowH := int(28 * sc)
	barH := rowH*2 + int(10*sc)
	_ = h
	x := min(max(sel.Right-totalW, int(6*sc)), max(int(6*sc), s.f.w-totalW-int(6*sc)))
	y := sel.Bottom + gap
	if y+barH > s.f.h-int(6*sc) {
		y = max(int(6*sc), sel.Bottom-barH-gap)
	}
	barR := Rect{x, y, x + totalW, y + barH}
	s.drawCapsule(barR, ox, oy, 8*sc)

	drawRow := func(rs []tbSpec, ry int) {
		cx := x + int(5*sc)
		for _, sp := range rs {
			br := Rect{cx, ry, cx + sp.w, ry + rowH - int(2*sc)}
			act := sp.tool != annotate.ToolNone && s.activeTool == sp.tool
			s.toolbarButtons = append(s.toolbarButtons, hitButton{
				rect: br, id: sp.id, label: sp.label, active: act, tool: sp.tool, action: sp.action,
			})
			s.drawPillButton(br, sp.label, "", act || sp.id == "a:copy" || sp.id == "a:pin", s.hoverBtnID == sp.id, ox, oy)
			cx += sp.w + int(3*sc)
		}
	}
	drawRow(row1, y+int(4*sc))
	drawRow(row2, y+rowH+int(6*sc))
}

func (s *interactiveSession) drawStyleBar(sel Rect, ox, oy int) {
	sc := s.scale
	h := int(30 * sc)
	y := sel.Bottom + int(78*sc)
	if y+h > s.f.h-int(6*sc) {
		y = max(int(6*sc), sel.Bottom-int(108*sc))
	}
	pal := annotate.DefaultCommonPalette()
	if s.activeTool == annotate.ToolHighlighter {
		pal = annotate.DefaultHighlighterPalette()
	}

	swSize := int(18 * sc)
	totalW := int(140*sc) + len(pal)*(swSize+int(4*sc))
	x := min(max(sel.Left, int(6*sc)), max(int(6*sc), s.f.w-totalW-int(6*sc)))
	s.drawCapsule(Rect{x, y, x + totalW, y + h}, ox, oy, 7*sc)

	cx := x + int(6*sc)
	// Tool-specific sub-toggle pill
	subLabel := fmt.Sprintf("粗细 %.0f", s.strokeWidth)
	subID := "st:sub"
	switch s.activeTool {
	case annotate.ToolGeometry:
		if s.geoShape == annotate.ShapeRect {
			subLabel = "矩形/椭圆"
		} else {
			subLabel = "椭圆/矩形"
		}
	case annotate.ToolMosaic:
		if s.mosaicBrush {
			subLabel = "画笔/矩形"
		} else {
			subLabel = "矩形/画笔"
		}
	case annotate.ToolHighlighter:
		if s.hlBlend == annotate.BlendMultiply {
			subLabel = "正片叠底"
		} else {
			subLabel = "半透明"
		}
	case annotate.ToolEraser:
		if s.eraserBrush {
			subLabel = "画笔擦"
		} else {
			subLabel = "矩形擦"
		}
	}
	subR := Rect{cx, y + int(4*sc), cx + int(64*sc), y + h - int(4*sc)}
	s.styleButtons = append(s.styleButtons, hitButton{rect: subR, id: subID, label: subLabel})
	s.drawPillButton(subR, subLabel, "", false, s.hoverBtnID == subID, ox, oy)
	cx += int(68 * sc)

	fillR := Rect{cx, y + int(4*sc), cx + int(56*sc), y + h - int(4*sc)}
	fillLbl := "清空"
	fillID := "st:clear"
	if s.activeTool == annotate.ToolGeometry {
		fillLbl = "填充"
		fillID = "st:fill"
	} else if s.activeTool == annotate.ToolMosaic {
		fillLbl = "切换效果"
		fillID = "st:mosmode"
	}
	s.styleButtons = append(s.styleButtons, hitButton{rect: fillR, id: fillID, label: fillLbl, active: fillID == "st:fill" && s.geoFilled})
	s.drawPillButton(fillR, fillLbl, "", fillID == "st:fill" && s.geoFilled, s.hoverBtnID == fillID, ox, oy)
	cx += int(62 * sc)

	curCol := s.toolColor
	if s.activeTool == annotate.ToolHighlighter {
		curCol = s.hlColor
	}
	for i, c := range pal {
		sr := Rect{cx, y + (h-swSize)/2, cx + swSize, y + (h+swSize)/2}
		id := fmt.Sprintf("sw:%d", i)
		s.styleButtons = append(s.styleButtons, hitButton{rect: sr, id: id, isColor: true, swatch: c})
		fr := gfx.Rect{X: float32(sr.Left + ox), Y: float32(sr.Top + oy), W: float32(sr.Dx()), H: float32(sr.Dy())}
		rr := fr.Rounded(4 * sc)
		s.setColor(gfx.RGBA(c.R, c.G, c.B, 1))
		s.rt.FillRoundedRectangle(&rr, s.brush)
		if curCol == c {
			s.setColor(gfx.Hex(0xFFFFFF, 1))
			s.rt.DrawRoundedRectangle(&rr, s.brush, 2*sc, nil)
		}
		cx += swSize + int(4*sc)
	}
}

func (s *interactiveSession) drawPillButton(r Rect, label, hint string, active, hovered bool, ox, oy int) {
	fr := gfx.Rect{X: float32(r.Left + ox), Y: float32(r.Top + oy), W: float32(r.Dx()), H: float32(r.Dy())}
	rr := fr.Rounded(5 * s.scale)
	if active {
		s.setColor(s.th.Palette.Accent)
		s.rt.FillRoundedRectangle(&rr, s.brush)
	} else if hovered {
		s.setColor(gfx.RGBA(255, 255, 255, 0.14))
		s.rt.FillRoundedRectangle(&rr, s.brush)
	}
	txt := label
	if hint != "" {
		txt = label + " " + hint
	}
	s.drawText(txt, s.tfSmall, fr, gfx.Hex(0xF3F4F6, 1))
}

func (s *interactiveSession) drawModeSwitcherHUD(ox, oy int) {
	sc := s.scale
	modes := []CaptureMode{ModeRect, ModeFreehand, ModePolygon, ModeMultiWindow}
	itemW, h := int(86*sc), int(38*sc)
	totalW := len(modes)*itemW + int(16*sc)
	cx := s.f.w/2 - totalW/2
	cy := int(48 * sc)
	s.drawCapsule(Rect{cx, cy, cx + totalW, cy + h}, ox, oy, 10*sc)
	x := cx + int(8*sc)
	for _, m := range modes {
		r := Rect{x, cy + int(5*sc), x + itemW - int(4*sc), cy + h - int(5*sc)}
		s.drawPillButton(r, m.Label(), "", s.mode == m, false, ox, oy)
		x += itemW
	}
}

func (s *interactiveSession) drawColorLoupe(ox, oy int) {
	sc := s.scale
	w, h := int(164*sc), int(164*sc)
	pad := int(18 * sc)
	lx := s.mouseX + pad
	if lx+w > s.f.w-int(6*sc) {
		lx = s.mouseX - pad - w
	}
	ly := s.mouseY + pad
	if ly+h > s.f.h-int(6*sc) {
		ly = s.mouseY - pad - h
	}
	box := Rect{lx, ly, lx + w, ly + h}
	s.drawCapsule(box, ox, oy, 8*sc)

	const cols, rows = 11, 9
	gPad := 6 * sc
	gx := float32(lx+ox) + gPad
	gy := float32(ly+oy) + gPad
	cell := (float32(w) - 2*gPad) / cols
	halfC, halfR := cols/2, rows/2
	for r := 0; r < rows; r++ {
		sy := s.mouseY + r - halfR
		for c := 0; c < cols; c++ {
			sx := s.mouseX + c - halfC
			var pr, pg, pb uint8
			if sx >= 0 && sx < s.f.w && sy >= 0 && sy < s.f.h {
				idx := (sy*s.f.w + sx) * 4
				pb, pg, pr = s.f.pix[idx], s.f.pix[idx+1], s.f.pix[idx+2]
			}
			cr := com.D2D1_RECT_F{
				Left: gx + float32(c)*cell, Top: gy + float32(r)*cell,
				Right: gx + float32(c+1)*cell, Bottom: gy + float32(r+1)*cell,
			}
			s.setColor(gfx.RGBA(pr, pg, pb, 1))
			s.rt.FillRectangle(&cr, s.brush)
		}
	}
	// Highlight center pixel
	cr := com.D2D1_RECT_F{
		Left: gx + float32(halfC)*cell, Top: gy + float32(halfR)*cell,
		Right: gx + float32(halfC+1)*cell, Bottom: gy + float32(halfR+1)*cell,
	}
	s.setColor(s.th.Palette.Accent)
	s.rt.DrawRectangle(&cr, s.brush, 1.5*sc, nil)

	col := s.colorUnderCursor()
	infoY := gy + cell*rows + 4*sc
	s.drawText(s.formatColor(col), s.tfMono, gfx.Rect{X: gx, Y: infoY, W: float32(w) - 2*gPad, H: 16 * sc}, gfx.Hex(0xFFFFFF, 1))
	s.drawText("("+s.currentCoordsString()+")  C复制 Shift切格式", s.tfSmall, gfx.Rect{X: gx, Y: infoY + 16*sc, W: float32(w) - 2*gPad, H: 14 * sc}, gfx.RGBA(200, 205, 215, 0.85))
}

func (s *interactiveSession) drawToastBanner(ox, oy int) {
	sc := s.scale
	w, h := int(220*sc), int(30*sc)
	x := s.f.w/2 - w/2
	y := int(16 * sc)
	s.drawCapsule(Rect{x, y, x + w, y + h}, ox, oy, 8*sc)
	s.drawText(s.toastMsg, s.tfIcon, gfx.Rect{X: float32(x + ox), Y: float32(y + oy), W: float32(w), H: float32(h)}, gfx.Hex(0xFFFFFF, 1))
}

// ---------- Hit Testing & Button Dispatch ----------

func (s *interactiveSession) hitTestButtons(x, y int) (hitButton, bool) {
	for _, list := range [][]hitButton{s.infoButtons, s.toolbarButtons, s.styleButtons} {
		for _, b := range list {
			if b.rect.Contains(x, y) {
				return b, true
			}
		}
	}
	return hitButton{}, false
}

func (s *interactiveSession) onButtonClick(b hitButton) {
	if b.isColor {
		if s.activeTool == annotate.ToolHighlighter {
			s.hlColor = b.swatch
		} else {
			s.toolColor = b.swatch
		}
		if sel := s.doc.Selected(); sel != nil {
			sel.Color = b.swatch
			s.annDirty = true
		}
		s.invalidateAll()
		return
	}
	if b.tool != annotate.ToolNone {
		s.selectTool(b.tool)
		return
	}
	if b.action != ActionNone {
		s.finishWith(b.action)
		return
	}
	switch b.id {
	case "info:unit":
		s.useDP = !s.useDP
	case "info:aspect":
		s.lockAspect = !s.lockAspect
		if s.lockAspect && s.sel.Dy() > 0 {
			s.aspectVal = float64(s.sel.Dx()) / float64(s.sel.Dy())
		}
	case "info:round":
		switch {
		case s.cornerRadius == 0:
			s.cornerRadius = 8
		case s.cornerRadius < 16:
			s.cornerRadius = 16
		case s.cornerRadius < 32:
			s.cornerRadius = 32
		default:
			s.cornerRadius = 0
		}
	case "info:fx":
		s.effect = VisualEffect((int(s.effect) + 1) % 3)
		if s.effect != EffectNone && s.effectInt == 0 {
			s.effectInt = 24
		}
	case "info:grid":
		s.showGrid = !s.showGrid
	case "info:refresh":
		s.refreshHolding = true
		procSetTimer.Call(uintptr(s.hwnd), sessHoldTimerID, 120, 0)
		s.refreshScreenFrame()
	case "info:add":
		s.boolSubtract = false
		s.stage = stagePreSelect
	case "info:sub":
		s.boolSubtract = true
		s.stage = stagePreSelect
	case "info:qr":
		s.outQR = s.getQRText()
		s.finishWith(ActionQRCopy)
		return
	case "op:undo":
		if s.doc.Undo() {
			s.annDirty = true
		}
	case "st:sub":
		switch s.activeTool {
		case annotate.ToolGeometry:
			if s.geoShape == annotate.ShapeRect {
				s.geoShape = annotate.ShapeEllipse
			} else {
				s.geoShape = annotate.ShapeRect
			}
		case annotate.ToolMosaic:
			s.mosaicBrush = !s.mosaicBrush
		case annotate.ToolHighlighter:
			if s.hlBlend == annotate.BlendMultiply {
				s.hlBlend = annotate.BlendAlpha
			} else {
				s.hlBlend = annotate.BlendMultiply
			}
		case annotate.ToolEraser:
			s.eraserBrush = !s.eraserBrush
		}
	case "st:fill":
		s.geoFilled = !s.geoFilled
	case "st:mosmode":
		s.mosaicMode = annotate.MosaicMode((int(s.mosaicMode) + 1) % 3)
	case "st:clear":
		s.doc.ClearAll()
		s.annDirty = true
	}
	s.invalidateAll()
}

func (s *interactiveSession) hitTestHandle(x, y int) dragHandle {
	r := s.sel
	if r.Empty() {
		return handleNone
	}
	tol := int(8 * s.scale)
	near := func(ax, ay int) bool { return abs(x-ax) <= tol && abs(y-ay) <= tol }
	mx, my := (r.Left+r.Right)/2, (r.Top+r.Bottom)/2
	switch {
	case near(r.Left, r.Top):
		return handleNW
	case near(mx, r.Top):
		return handleN
	case near(r.Right, r.Top):
		return handleNE
	case near(r.Right, my):
		return handleE
	case near(r.Right, r.Bottom):
		return handleSE
	case near(mx, r.Bottom):
		return handleS
	case near(r.Left, r.Bottom):
		return handleSW
	case near(r.Left, my):
		return handleW
	case r.Contains(x, y):
		return handleMove
	}
	return handleNone
}

func effectLabel(e VisualEffect) string {
	switch e {
	case EffectShadow:
		return "阴影"
	case EffectBorder:
		return "边框"
	default:
		return "特效"
	}
}

func snapAngle45(ax, ay, bx, by float32) (float32, float32) {
	dx, dy := float64(bx-ax), float64(by-ay)
	dist := math.Hypot(dx, dy)
	ang := math.Round(math.Atan2(dy, dx)/(math.Pi/4)) * (math.Pi / 4)
	return ax + float32(math.Cos(ang)*dist), ay + float32(math.Sin(ang)*dist)
}

func clampF32Local(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func absF(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

func copySign(mag, sign float32) float32 {
	if sign < 0 {
		return -mag
	}
	return mag
}

func windowUnderScreenPoint(sx, sy int, ignore win.HWND) win.HWND {
	ptPacked := uintptr(uint32(int32(sx))) | (uintptr(uint32(int32(sy))) << 32)
	hw, _, _ := procWindowFromPoint.Call(ptPacked)
	if hw == 0 || win.HWND(hw) == ignore {
		return 0
	}
	// GA_ROOT = 2
	root, _, _ := procGetAncestor.Call(hw, 2)
	if root != 0 {
		return win.HWND(root)
	}
	return win.HWND(hw)
}

// ShowCountdown displays a brief cancellable delay timer (0.5s..60s) before entering capture.
func ShowCountdown(ctx context.Context, sec float64) error {
	if sec <= 0 {
		return nil
	}
	t := time.NewTimer(time.Duration(sec * float64(time.Second)))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ErrCanceled
	case <-t.C:
		return nil
	}
}
