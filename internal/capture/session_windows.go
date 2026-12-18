//go:build windows

package capture

import (
	"context"
	"fmt"
	"image"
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
	"SnipGlyph/internal/bind"
	"SnipGlyph/internal/capture/shotbar"
	"SnipGlyph/internal/colorpick"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/native"
	"SnipGlyph/internal/winapi"
	"SnipGlyph/internal/winclip"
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
	rect     Rect
	id       string
	label    string
	shortcut string
	icon     icons.ID
	active   bool
	disabled bool
	danger   bool
	tool     annotate.ToolKind
	action   PostAction
	isColor  bool
	swatch   color.NRGBA
}

var (
	sessClassOnce sync.Once
	sessClass16   *uint16
	sessClassErr  error
	sessWndProcCB = syscall.NewCallback(sessWndProc)
	activeSess    *interactiveSession

	procGetDpiForMonitor = windows.NewLazySystemDLL("shcore.dll").NewProc("GetDpiForMonitor")
)

const (
	sessAnimTimerID   = 11
	sessHoldTimerID   = 12
	sessCaretTimerID  = 13
	wmUIAReady        = 0x8000 + 42 // WM_APP + 42: async UIA probe result ready
	wmAutoMosaicReady = 0x8000 + 43 // WM_APP + 43: async Auto-Mosaic OCR targets ready
	wmTestCall        = 0x8000 + 44 // WM_APP + 44: runs testCall on the session's thread
	wmSetCursorMsg    = 0x0020
	csDblClks         = 0x0008
)

type interactiveSession struct {
	opts      SessionOptions
	hwnd      win.HWND
	f         *frame
	frozenCur *FrozenCursor
	lay       layout
	uia       *uiaProbe
	vs        Rect

	dpi    int
	scale  float32
	border int
	th     *theme.Theme

	d2dFactory  *com.ID2D1Factory1
	dwFactory   *com.IDWriteFactory
	rt          *com.ID2D1DCRenderTarget
	brush       *com.ID2D1SolidColorBrush
	roundStroke *com.ID2D1StrokeStyle
	tfMono      *com.IDWriteTextFormat
	tfSmall     *com.IDWriteTextFormat
	tfSmallLeft *com.IDWriteTextFormat
	tfIcon      *com.IDWriteTextFormat
	scratch     dib
	scratchW    int
	scratchH    int

	// Cached annotated selection bitmap for zero-alloc live painting
	annDib        dib
	annDibW       int
	annDibH       int
	annDirty      bool
	annBaseRect   Rect
	annShowCursor bool
	annBaseImg    *image.NRGBA
	annWorkImg    *image.NRGBA

	// State machine
	stage           sessStage
	mode            CaptureMode
	detectMode      DetectMode
	showHUD         bool
	showHints       bool
	showCursor      bool
	useDP           bool
	lockAspect      bool
	aspectVal       float64
	aspectLabel     string
	rMovingAnn      bool
	rMoveLastX      float32
	rMoveLastY      float32
	relCoords       bool
	showGrid        bool
	quickPadApplied bool
	qrEnabled       bool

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
	rPressed          bool
	pressX, pressY    int
	mouseX, mouseY    int
	hasMouse          bool
	activeHandle      dragHandle
	origSel           Rect
	chain             []Rect
	level             int
	sel               Rect
	allScreensToggle  int

	// Draggable toolbar position override
	tbPinnedPos  bool
	tbPosX       int
	tbPosY       int
	tbDragging   bool
	tbDragStartX int
	tbDragStartY int
	tbOrigX      int
	tbOrigY      int

	// Toolbar grouped slot selections & open popovers
	slotTools    [7]annotate.ToolKind
	toolbar      []shotbar.Item // the toolbar's buttons and their places
	openSlotMenu int            // -1 when closed, 0..6 when a split-button submenu is open
	moreMenuOpen bool
	tbCtxMenu    bool // the toolbar's right-click menu is open at tbCtxX, tbCtxY
	tbCtxX       int
	tbCtxY       int
	infoPanelR   Rect
	tbPanelR     Rect
	propPanelR   Rect
	popPanelR    Rect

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
	qrMu         sync.Mutex
	qrText       string
	qrRect       Rect
	qrPoint      image.Point
	qrBubbleOpen bool

	// Async Auto-Mosaic state
	autoMosScanning bool
	autoMosMu       sync.Mutex
	autoMosPending  []annotate.AutoMosaicTarget

	// Annotation state
	doc                *annotate.Document
	activeTool         annotate.ToolKind
	toolColor          annotate.Color
	hlColor            annotate.Color
	strokeWidth        float32
	wheelUndoAt        time.Time
	textFontSize       float32
	textBold           bool
	textOutline        bool
	textBgCard         bool
	linePolyMode       bool // false = straight 2-pt line, true = multi-vertex polyline
	mosaicMode         annotate.MosaicMode
	mosaicBrush        bool
	mosaicStrength     int
	geoShape           annotate.GeometryShape
	spotShape          annotate.GeometryShape
	geoFilled          bool
	arrowShape         annotate.ArrowShape
	hlMode             annotate.HighlighterMode
	hlBlend            annotate.BlendMode
	serialFmt          annotate.SerialFormat
	serialStyle        annotate.SerialStyle
	serialNext         int
	eraserBrush        bool
	magShape           annotate.GeometryShape
	magZoom            float32
	drawingAnn         bool
	draftItem          *annotate.Item
	movingAnnItem      bool
	moveAnnLastX       float32
	moveAnnLastY       float32
	resizingAnnCorner  annotate.GizmoPart
	resizeAnnOrigItem  *annotate.Item
	resizeAnnOrigBox   annotate.RectF
	hotGizmoPart       annotate.GizmoPart
	annPressX          float32
	annPressY          float32
	annWasSelected     bool
	textPressInBox     bool
	textDraggingBox    bool
	textDragLastX      float32
	textDragLastY      float32
	autoBoxDrag        bool
	autoBoxStart       annotate.Pt
	autoBoxCur         annotate.Pt
	typingText         bool
	typingWatermark    bool
	wmPresetIdx        int
	colorPickMode      bool
	historyOverrideImg *image.NRGBA
	caretOn            bool
	textEdit           annotate.TextEditBuffer
	toastMsg           string
	toastUntil         time.Time

	// UI layout hit targets (rebuilt each paint)
	infoButtons    []hitButton
	toolbarButtons []hitButton
	styleButtons   []hitButton
	popButtons     []hitButton
	hoverBtnID     string
	pendingExitBtn string
	refreshHolding bool

	// Smooth snap glide
	dispL, dispT, dispR, dispB motion.FloatTween
	dispInit                   bool
	animTimerOn                bool

	// HUD opacity easing between opaque and DragHUDOpacity
	hudAlpha     motion.FloatTween
	hudAlphaInit bool

	// Completion
	done      bool
	canceled  bool
	outAction PostAction
	outColor  string
	outCoords string
	outQR     string
}

// RunInteractive runs the full two-phase capture, single-row vector-icon annotation
// toolbar, live cursor layer, color picker loupe, and multi-mode overlay session.
// testCall, set by tests, is what a wmTestCall message runs on the session's thread: there a
// test may look at the session while it runs. Nil otherwise.
var testCall func(s *interactiveSession)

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
	winapi.SetThreadDpiAwarenessContext.
		Call(dpiAwarenessPerMonitorV2)
	initCaptureCursors()

	// Snapshot the live OS cursor BEFORE grabbing or opening our overlay window!
	frozenCur := captureFrozenCursor()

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
	firstColorIdx := 0
	if opts.ColorFormatIndex >= 0 && opts.ColorFormatIndex < len(fmts) && fmts[opts.ColorFormatIndex].Enabled {
		firstColorIdx = opts.ColorFormatIndex
	} else {
		for i, cf := range fmts {
			if cf.Enabled {
				firstColorIdx = i
				break
			}
		}
	}

	det := opts.DetectMode
	if det == "" {
		det = DetectElements
	}
	if det == DetectElements {
		// Fetch the element tree of the window under the cursor while the overlay is
		// still being built, so the first hover can already box the deepest element.
		var cur win.POINT
		if win.GetCursorPos(&cur) {
			uia.prefetch(lay.windowHWNDAt(int(cur.X)-vs.Left, int(cur.Y)-vs.Top))
		}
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

	initMode := opts.Mode
	initQR := opts.QRAutoDetect
	if opts.SelectOnly {
		initMode = ModeRect
		initQR = false
	}
	s := &interactiveSession{
		opts:         opts,
		f:            f,
		frozenCur:    frozenCur,
		lay:          lay,
		uia:          uia,
		vs:           vs,
		th:           theme.Current(),
		mode:         initMode,
		detectMode:   det,
		showHUD:      true,
		showHints:    false,
		showCursor:   opts.ShowCursor,
		showGrid:     opts.ShowRuleOfThirds,
		qrEnabled:    initQR,
		cornerRadius: opts.Effects.CornerRadius,
		effect:       opts.Effects.Effect,
		effectInt:    opts.Effects.EffectIntensity,
		effectColor:  opts.Effects.EffectColor,
		colorFmts:    fmts,
		colorIdx:     firstColorIdx,
		rectHistIdx:  -1,
		shotHistIdx:  -1,
		openSlotMenu: -1,
		slotTools: [7]annotate.ToolKind{
			annotate.ToolGeometry,
			annotate.ToolPencil,
			annotate.ToolArrow,
			annotate.ToolText,
			annotate.ToolSerial,
			annotate.ToolMosaic,
			annotate.ToolEraser,
		},
		doc:            doc,
		toolColor:      annotate.Color{R: 216, G: 74, B: 47, A: 255}, // Coral Red default
		hlColor:        annotate.DefaultHighlighterPalette()[0],
		strokeWidth:    4,
		textFontSize:   20,
		linePolyMode:   true,
		mosaicMode:     annotate.MosaicPixelate,
		mosaicBrush:    true,
		mosaicStrength: 16,
		geoShape:       annotate.ShapeRect,
		spotShape:      annotate.ShapeEllipse,
		arrowShape:     annotate.ArrowSolid,
		hlMode:         annotate.HighlighterLine,
		hlBlend:        annotate.BlendMultiply,
		serialFmt:      annotate.SerialArabic,
		serialStyle:    annotate.SerialSolidCircle,
		serialNext:     1,
		eraserBrush:    true,
		magShape:       annotate.ShapeEllipse,
		magZoom:        2.0,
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
	var prevFG win.HWND
	defer func() {
		s.stopAnimTimer()
		procKillTimer.Call(uintptr(s.hwnd), sessCaretTimerID)
		s.annDib.close()
		s.scratch.close()
		s.closeD2D()
		if s.hwnd != 0 {
			if s.canceled && prevFG != 0 && prevFG != s.hwnd && win.IsWindowVisible(prevFG) {
				win.ShowWindow(s.hwnd, win.SW_HIDE)
				forceForeground(prevFG)
			}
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

	s.toolbar = shotbar.Normalize(opts.Toolbar)
	// Seed initial fixed rect if supplied (e.g. from Custom Screenshot / Alt+1).
	if opts.InitialTool != annotate.ToolNone && !opts.SelectOnly {
		s.activeTool = opts.InitialTool
	}
	if !opts.InitialRect.Empty() {
		r := opts.InitialRect.Add(-vs.Left, -vs.Top).Intersect(Rect{0, 0, f.w, f.h})
		if !r.Empty() {
			s.setSel(r, false)
			s.stage = stageAdjusting
			s.triggerAsyncQR()
		}
	}

	// Seed initial cursor hover BEFORE showing the window so Frame 1 already renders
	// the default auto-highlighted window/UI element under the cursor!
	var pt win.POINT
	if win.GetCursorPos(&pt) {
		cx, cy := min(max(int(pt.X)-vs.Left, 0), f.w-1), min(max(int(pt.Y)-vs.Top, 0), f.h-1)
		s.mouseX, s.mouseY, s.hasMouse = cx, cy, true
		if s.stage == stagePreSelect {
			s.hover(cx, cy)
		}
	}

	prevFG = win.GetForegroundWindow()
	host.SetIMEEnabled(uintptr(s.hwnd), false)
	win.ShowWindow(s.hwnd, win.SW_SHOW)
	forceForeground(s.hwnd)
	win.SetFocus(s.hwnd)
	s.applyLiveCursor()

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
		winapi.TranslateMessage.
			Call(uintptr(unsafe.Pointer(&msg)))
		win.DispatchMessage(&msg)
	}

	if s.canceled {
		if err := ctx.Err(); err != nil {
			return SessionResult{}, err
		}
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
	if opts.SelectOnly {
		rawBGRA := s.f.crop(sel)
		for i := 3; i < len(rawBGRA); i += 4 {
			rawBGRA[i] = 0xFF
		}
		return SessionResult{
			Action: s.outAction,
			Bounds: screenBounds,
			Pix:    rawBGRA,
			Mode:   ModeRect,
		}, nil
	}

	GlobalHistory.PushRect(screenBounds)

	// Build final composited NRGBA image (base + pre-captured frozen cursor + annotations + mask + effects).
	var baseImg *image.NRGBA
	if s.historyOverrideImg != nil && s.historyOverrideImg.Bounds().Dx() == sel.Dx() && s.historyOverrideImg.Bounds().Dy() == sel.Dy() {
		baseImg = cloneNRGBA(s.historyOverrideImg)
	} else {
		baseBGRA := s.f.crop(sel)
		baseImg = BGRAToNRGBA(baseBGRA, sel.Dx(), sel.Dy(), true)
		if s.showCursor && s.frozenCur != nil {
			blendFrozenCursor(baseImg, screenBounds, s.frozenCur)
		}
	}
	includeWM := s.outAction != ActionOCR && s.outAction != ActionTranslate &&
		s.outAction != ActionTableOCR && s.outAction != ActionFormulaOCR && s.outAction != ActionDocOCR
	finalImg := annotate.Composite(baseImg, s.doc, annotate.RenderOptions{
		IncludeWatermark: includeWM,
		Now:              time.Now(),
	})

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

	var targetHWND win.HWND
	if s.outAction == ActionWindowPin {
		cxClient := sel.Left + sel.Dx()/2
		cyClient := sel.Top + sel.Dy()/2
		myPID := windows.GetCurrentProcessId()
		for _, w := range s.lay.windows {
			if w.desktop || w.hwnd == 0 || win.HWND(w.hwnd) == s.hwnd || !w.rect.Contains(cxClient, cyClient) {
				continue
			}
			var pid uint32
			win.GetWindowThreadProcessId(win.HWND(w.hwnd), &pid)
			if pid == myPID {
				continue
			}
			targetHWND = win.HWND(w.hwnd)
			break
		}
		if targetHWND == 0 {
			cx := screenBounds.Left + screenBounds.Dx()/2
			cy := screenBounds.Top + screenBounds.Dy()/2
			win.ShowWindow(s.hwnd, win.SW_HIDE)
			targetHWND = windowUnderScreenPoint(cx, cy, s.hwnd)
		}
	}

	hasPolyOrFx := len(s.polys) > 0 || fx.CornerRadius > 0 || fx.Effect != EffectNone || fx.TargetScalePct > 0
	var cleanBase *image.NRGBA
	if !hasPolyOrFx {
		cleanBase = baseImg
	}

	return SessionResult{
		Action:     s.outAction,
		Bounds:     screenBounds,
		Pix:        finalBGRA,
		Image:      finalImg,
		BaseImage:  cleanBase,
		Doc:        s.doc,
		Mode:       s.mode,
		WindowHWND: targetHWND,
		QRText:     s.getQRText(),
	}, nil
}

func registerSessionClass() error {
	sessClassOnce.Do(func() {
		initCaptureCursors()
		sessClass16, _ = windows.UTF16PtrFromString("SnipGlyphInteractiveCapture")
		wc := win.WNDCLASSEX{
			Style:         csDblClks,
			LpfnWndProc:   sessWndProcCB,
			HInstance:     win.GetModuleHandle(nil),
			HCursor:       curHiCrosshair,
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
		// Software: a hardware DC target costs ~200 ms of D3D device setup on every
		// capture before the overlay can show, and its per-frame GPU readback makes the
		// overlay's light chrome (annotations are composited on the CPU) slower, not faster.
		Type: com.D2D1_RENDER_TARGET_TYPE_SOFTWARE,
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
	roundStroke, _ := fac.CreateStrokeStyle(&com.D2D1_STROKE_STYLE_PROPERTIES{
		StartCap: com.D2D1_CAP_STYLE_ROUND,
		EndCap:   com.D2D1_CAP_STYLE_ROUND,
		DashCap:  com.D2D1_CAP_STYLE_ROUND,
		LineJoin: com.D2D1_LINE_JOIN_ROUND,
	}, nil)

	tfMono, _ := dw.CreateTextFormat(s.th.FontMono, com.DWRITE_FONT_WEIGHT_MEDIUM, com.DWRITE_FONT_STYLE_NORMAL, com.DWRITE_FONT_STRETCH_NORMAL, 11.5*s.scale, "en-US")
	if tfMono != nil {
		tfMono.SetTextAlignment(com.DWRITE_TEXT_ALIGNMENT_CENTER)
		tfMono.SetParagraphAlignment(com.DWRITE_PARAGRAPH_ALIGNMENT_CENTER)
	}
	tfSmall, _ := dw.CreateTextFormat("Microsoft YaHei UI", com.DWRITE_FONT_WEIGHT_REGULAR, com.DWRITE_FONT_STYLE_NORMAL, com.DWRITE_FONT_STRETCH_NORMAL, 11.5*s.scale, "zh-CN")
	if tfSmall != nil {
		tfSmall.SetTextAlignment(com.DWRITE_TEXT_ALIGNMENT_CENTER)
		tfSmall.SetParagraphAlignment(com.DWRITE_PARAGRAPH_ALIGNMENT_CENTER)
	}
	tfSmallLeft, _ := dw.CreateTextFormat("Microsoft YaHei UI", com.DWRITE_FONT_WEIGHT_REGULAR, com.DWRITE_FONT_STYLE_NORMAL, com.DWRITE_FONT_STRETCH_NORMAL, 12.0*s.scale, "zh-CN")
	if tfSmallLeft != nil {
		tfSmallLeft.SetTextAlignment(com.DWRITE_TEXT_ALIGNMENT_LEADING)
		tfSmallLeft.SetParagraphAlignment(com.DWRITE_PARAGRAPH_ALIGNMENT_CENTER)
	}
	tfIcon, _ := dw.CreateTextFormat("Microsoft YaHei UI", com.DWRITE_FONT_WEIGHT_MEDIUM, com.DWRITE_FONT_STYLE_NORMAL, com.DWRITE_FONT_STRETCH_NORMAL, 12.0*s.scale, "zh-CN")
	if tfIcon != nil {
		tfIcon.SetTextAlignment(com.DWRITE_TEXT_ALIGNMENT_CENTER)
		tfIcon.SetParagraphAlignment(com.DWRITE_PARAGRAPH_ALIGNMENT_CENTER)
	}
	s.d2dFactory = fac
	s.dwFactory = dw
	s.rt = rt
	s.brush = br
	s.roundStroke = roundStroke
	s.tfMono = tfMono
	s.tfSmall = tfSmall
	s.tfSmallLeft = tfSmallLeft
	s.tfIcon = tfIcon
}

func (s *interactiveSession) closeD2D() {
	com.Release(&s.tfIcon)
	com.Release(&s.tfSmallLeft)
	com.Release(&s.tfSmall)
	com.Release(&s.tfMono)
	com.Release(&s.roundStroke)
	com.Release(&s.brush)
	com.Release(&s.rt)
	com.Release(&s.dwFactory)
	com.Release(&s.d2dFactory)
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
	r, _, _ := winapi.GetKeyState.Call(uintptr(vk))
	return int16(r) < 0
}

func sessWndProc(hwnd win.HWND, msg uint32, wParam, lParam uintptr) uintptr {
	s := activeSess
	if s == nil || s.hwnd != hwnd {
		return win.DefWindowProc(hwnd, msg, wParam, lParam)
	}
	x, y := int(int16(lParam&0xFFFF)), int(int16(lParam>>16&0xFFFF))
	switch msg {
	case wmSetCursorMsg:
		if (lParam & 0xFFFF) == 1 { // HTCLIENT
			s.applyLiveCursor()
			return 1
		}
	case win.WM_PAINT:
		s.paint()
		return 0
	case win.WM_ERASEBKGND:
		return 1
	case win.WM_TIMER:
		switch wParam {
		case sessAnimTimerID:
			s.tickAnim()
		case sessHoldTimerID:
			if s.refreshHolding {
				s.refreshScreenFrame()
			}
		case sessCaretTimerID:
			if s.typingText || s.typingWatermark {
				s.caretOn = !s.caretOn
				s.invalidateAll()
			}
		}
		return 0
	case win.WM_MOUSEMOVE:
		s.mouseMove(x, y)
		s.applyLiveCursor()
		return 0
	case win.WM_LBUTTONDOWN:
		s.onLButtonDown(x, y)
		s.applyLiveCursor()
		return 0
	case win.WM_LBUTTONUP:
		s.onLButtonUp(x, y)
		s.applyLiveCursor()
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
	case win.WM_RBUTTONDOWN:
		s.rPressed = true
		// Right-clicking a split-button slot opens its sub-tool menu!
		if btn, ok := s.hitTestButtons(x, y); ok && strings.HasPrefix(btn.id, "slot:") {
			var idx int
			if _, err := fmt.Sscanf(btn.id, "slot:%d", &idx); err == nil {
				s.toggleSlotSubMenu(idx)
				s.rPressed = false
				return 0
			}
		}
		// Right-clicking the rest of the toolbar offers to customize it.
		if s.hudOpacityTarget() >= 0.5 && !s.tbPanelR.Empty() && s.tbPanelR.Contains(x, y) {
			s.closePopovers()
			s.tbCtxMenu = true
			s.tbCtxX, s.tbCtxY = x, y
			s.rPressed = false
			s.invalidateAll()
			return 0
		}
		// Idle right-click on an annotation while in a drawing tool selects & drags it without leaving the tool!
		if s.stage == stageAnnotating && s.activeTool != annotate.ToolNone && !s.drawingAnn && !s.typingText && !s.typingWatermark && s.sel.Contains(x, y) {
			lx, ly := float32(x-s.sel.Left), float32(y-s.sel.Top)
			if hit := s.doc.HitTest(lx, ly, annotate.ToolNone, s.hlMode, true, true); hit != nil {
				s.doc.SelectedID = hit.ID
				s.doc.SaveUndo()
				s.rMovingAnn = true
				s.rMoveLastX, s.rMoveLastY = lx, ly
				win.SetCapture(s.hwnd)
				s.invalidateAll()
				return 0
			}
		}
		return 0
	case win.WM_RBUTTONUP:
		if s.rMovingAnn {
			s.rMovingAnn = false
			s.rPressed = false
			win.ReleaseCapture()
			s.annDirty = true
			s.invalidateAll()
			s.applyLiveCursor()
			return 0
		}
		if s.rPressed || s.stage == stagePreSelect {
			s.rPressed = false
			s.onRButtonUp(x, y)
			s.applyLiveCursor()
		}
		return 0
	case win.WM_MOUSEWHEEL:
		s.onWheel(int16(wParam >> 16 & 0xFFFF))
		return 0
	case win.WM_KEYDOWN, win.WM_SYSKEYDOWN:
		// VK_PROCESSKEY (0xE5): active Chinese/CJK IME owns this keystroke; let DefWindowProc handle it.
		if uint32(wParam) == 0xE5 {
			break
		}
		isRepeat := (lParam & (1 << 30)) != 0
		if s.onKeyDown(uint32(wParam), isRepeat) {
			s.applyLiveCursor()
			return 0
		}
	case win.WM_KEYUP, win.WM_SYSKEYUP:
		if uint32(wParam) == 0xE5 {
			break
		}
		if s.modeSwitcherOn && (wParam == win.VK_CONTROL) {
			s.modeSwitcherOn = false
			s.invalidateAll()
		}
		if wParam == win.VK_MENU {
			s.invalidateAll()
		}
		return 0
	case win.WM_CHAR:
		if s.typingText || s.typingWatermark {
			s.onChar(rune(wParam))
			return 0
		}
	case 0x0281: // WM_IME_SETCONTEXT
		// Hide legacy GDI composition float window (we render inline underlined composition text),
		// while keeping modern Windows 11 candidate popup active.
		lParam &^= 0x80000000
		return win.DefWindowProc(hwnd, msg, wParam, lParam)
	case 0x010D: // WM_IME_STARTCOMPOSITION
		if s.typingText || s.typingWatermark {
			return 0
		}
	case 0x010F: // WM_IME_COMPOSITION
		if s.typingText || s.typingWatermark {
			if lParam == 0 {
				s.textEdit.ClearIME()
				s.syncTextDraft()
				break
			}
			if lParam&(0x0800|0x0008) != 0 {
				comp, cur, hasComp, resTxt, hasRes := host.ReadIMEComposition(uintptr(hwnd), lParam)
				if hasRes {
					s.textEdit.CommitIME(resTxt)
				}
				if hasComp {
					s.textEdit.UpdateIME(comp, cur)
				}
				s.syncTextDraft()
				return 0
			}
		}
	case 0x010E: // WM_IME_ENDCOMPOSITION
		if s.typingText || s.typingWatermark {
			s.textEdit.ClearIME()
			s.syncTextDraft()
		}
	case wmUIAReady:
		s.onUIAResultReady()
		return 0
	case wmTestCall:
		if testCall != nil {
			testCall(s)
		}
		return 0
	case wmAutoMosaicReady:
		s.autoMosMu.Lock()
		targets := s.autoMosPending
		s.autoMosPending = nil
		s.autoMosMu.Unlock()
		s.autoMosScanning = false
		if targets != nil {
			s.doc.AutoTargets = targets
			s.annDirty = true
			s.showToast(i18n.Trf("智能打码: 检测到 %d 处目标 (点击或框选切换)", len(targets)))
			s.invalidateAll()
		}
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

func (s *interactiveSession) dragSlop() int {
	return max(6, int(math.Round(6.0*float64(s.scale))))
}

func (s *interactiveSession) onLButtonDown(x, y int) {
	// 1. Check popovers, toolbar, style bar, and info bar buttons first!
	if btn, ok := s.hitTestButtons(x, y); ok {
		if btn.disabled {
			return
		}
		if btn.id == "tb:grip" {
			s.tbDragging = true
			s.tbDragStartX, s.tbDragStartY = x, y
			s.tbOrigX, s.tbOrigY = s.tbPanelR.Left, s.tbPanelR.Top
			win.SetCapture(s.hwnd)
			return
		}
		// Session-ending buttons (Close '×', Copy '✓', Pin, Save, OCR, etc.) arm on LButtonDown
		// and execute on LButtonUp so s.hwnd consumes WM_LBUTTONUP instead of leaking it to windows below!
		if btn.action != ActionNone || btn.id == "op:cancel" || btn.id == "tb:customize" || btn.id == "info:qr" || btn.id == "qr:copy" || btn.id == "qr:open" {
			s.pendingExitBtn = btn.id
			win.SetCapture(s.hwnd)
			return
		}
		s.onButtonClick(btn)
		return
	}
	// Clicking outside an open popover closes the popover without starting a canvas action.
	if s.popoverOpen() {
		s.closePopovers()
		s.invalidateAll()
		return
	}
	// Absorb clicks landing on toolbar panel padding.
	if s.anyPanelContains(x, y) {
		return
	}

	// Color-pick mode: left-click anywhere on the screen copies the pixel color under cursor!
	if s.colorPickMode {
		s.outColor = s.formatColor(s.colorUnderCursor())
		s.finishWith(ActionColorCopy)
		return
	}

	if s.typingWatermark {
		s.commitWatermarkEdit()
	}

	// 2. Outer border/corner resize handles work in BOTH stageAdjusting AND stageAnnotating!
	if s.stage != stagePreSelect && !s.drawingAnn {
		// Check Gizmo '×' delete button BEFORE outer border handles so top-right '×' near selection edge always works!
		if !s.sel.Empty() && s.computeHotGizmoPart(x, y) == annotate.GizmoDelete {
			if s.typingText && s.draftItem != nil {
				s.deleteActiveTextDraft()
				return
			}
			if s.doc.DeleteSelected() {
				s.serialNext = max(1, s.doc.NextSerialNumber(s.serialFmt))
				s.hotGizmoPart = annotate.GizmoNone
				s.annDirty = true
				s.invalidateAll()
				return
			}
		}
		if bh := s.hitTestBorderHandleOnly(x, y); bh != handleNone {
			if s.typingText {
				s.commitTextAnnotation()
			}
			s.pressed = true
			s.dragging = true
			s.activeHandle = bh
			s.pressX, s.pressY = x, y
			s.origSel = s.sel
			win.SetCapture(s.hwnd)
			return
		}
	}

	// 2b. If actively typing text or an annotation is selected (and NOT currently drawing!), check gizmo resize / drag / delete!
	if s.stage != stagePreSelect && !s.sel.Empty() {
		lx, ly := float32(x-s.sel.Left), float32(y-s.sel.Top)
		cornerTol := 8.5 * s.scale
		borderTol := 6.5 * s.scale
		if s.typingText && s.draftItem != nil {
			if annotate.HitTestGizmoDeleteDIP(s.itemGizmoBoxScreen(s.draftItem), s.scale, 0, float32(x), float32(y)) {
				s.deleteActiveTextDraft()
				return
			}
			box := annotate.ItemGizmoBounds(s.draftItem)
			part := annotate.HitTestGizmo(box, lx, ly, cornerTol, borderTol)
			if part.IsCorner() {
				s.doc.SaveUndo()
				s.resizingAnnCorner = part
				s.resizeAnnOrigItem = s.draftItem.Clone()
				s.resizeAnnOrigBox = box
				win.SetCapture(s.hwnd)
				s.invalidateAll()
				return
			}
			if part == annotate.GizmoBorder || part == annotate.GizmoInside {
				s.textPressInBox = true
				s.textDraggingBox = part == annotate.GizmoBorder || (len(s.textEdit.Runes) == 0 && s.textEdit.IMEComp == "") || keyDown(win.VK_MENU)
				if s.textDraggingBox {
					s.doc.SaveUndo()
				}
				s.annPressX, s.annPressY = lx, ly
				s.textDragLastX, s.textDragLastY = lx, ly
				win.SetCapture(s.hwnd)
				s.invalidateAll()
				return
			}
			// Clicked outside active text box -> commit cleanly!
			s.commitTextAnnotation()
		} else if !s.drawingAnn {
			if sel := s.doc.Selected(); sel != nil {
				if annotate.HitTestGizmoDeleteDIP(s.itemGizmoBoxScreen(sel), s.scale, 0, float32(x), float32(y)) {
					s.doc.DeleteSelected()
					s.serialNext = max(1, s.doc.NextSerialNumber(s.serialFmt))
					s.hotGizmoPart = annotate.GizmoNone
					s.annDirty = true
					s.invalidateAll()
					return
				}
				box := annotate.ItemGizmoBounds(sel)
				part := annotate.HitTestGizmo(box, lx, ly, cornerTol, borderTol)
				if part.IsCorner() {
					s.doc.SaveUndo()
					s.resizingAnnCorner = part
					s.resizeAnnOrigItem = sel.Clone()
					s.resizeAnnOrigBox = box
					win.SetCapture(s.hwnd)
					s.invalidateAll()
					return
				}
			}
		}
	}

	// 3. If in Annotating stage inside selection, begin annotation draw or append polyline vertex!
	if s.stage == stageAnnotating && s.activeTool != annotate.ToolNone {
		if s.sel.Contains(x, y) {
			if s.activeTool == annotate.ToolBrokenLine && s.linePolyMode && s.drawingAnn && s.draftItem != nil {
				lx, ly := float32(x-s.sel.Left), float32(y-s.sel.Top)
				pts := s.draftItem.Points
				if len(pts) >= 2 {
					prev := pts[len(pts)-2]
					ex, ey := lx, ly
					if keyDown(win.VK_SHIFT) {
						ex, ey = snapAngle45(prev.X, prev.Y, lx, ly)
					}
					pts[len(pts)-1] = annotate.Pt{X: ex, Y: ey}
					if math.Hypot(float64(ex-prev.X), float64(ey-prev.Y)) >= 2.5 {
						pts = append(pts, annotate.Pt{X: ex, Y: ey})
					}
					s.draftItem.Points = pts
				}
				s.annDirty = true
				s.invalidateAll()
				return
			}
			s.onAnnotateDown(x, y)
		}
		// Clicking outside s.sel during stageAnnotating is a safe no-op (never corrupts stage/activeTool!).
		return
	}

	// 4. Non-rectangular modes in pre-select or boolean add/sub.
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

	// 5. Adjusting stage: interior move (or click-select/drag-move existing annotation with 4-corner dots!), or click-outside.
	if s.stage == stageAdjusting {
		if s.sel.Contains(x, y) {
			lx, ly := float32(x-s.sel.Left), float32(y-s.sel.Top)
			if hit := s.doc.HitTest(lx, ly, annotate.ToolNone, s.hlMode, !s.mosaicBrush, !s.eraserBrush); hit != nil {
				if keyDown(win.VK_MENU) {
					if dup := s.doc.DuplicateAltDrag(hit.ID, 12, 12); dup != nil {
						s.doc.SelectedID = dup.ID
						s.movingAnnItem = true
						s.moveAnnLastX, s.moveAnnLastY = lx, ly
						win.SetCapture(s.hwnd)
						s.annDirty = true
						s.invalidateAll()
						return
					}
				}
				s.annWasSelected = (s.doc.SelectedID == hit.ID)
				s.annPressX, s.annPressY = lx, ly
				s.doc.SelectedID = hit.ID
				s.doc.SaveUndo()
				s.movingAnnItem = true
				s.moveAnnLastX, s.moveAnnLastY = lx, ly
				win.SetCapture(s.hwnd)
				s.invalidateAll()
				return
			}
			s.doc.SelectedID = 0
		}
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
		}
		return
	}

	// 6. Pre-select drag or click-to-lock default highlighted window/UI element.
	s.pressed, s.dragging = true, false
	s.pressX, s.pressY = x, y
	win.SetCapture(s.hwnd)
}

func (s *interactiveSession) onLButtonUp(x, y int) {
	if s.pendingExitBtn != "" {
		wantID := s.pendingExitBtn
		s.pendingExitBtn = ""
		win.ReleaseCapture()
		if btn, ok := s.hitTestButtons(x, y); ok && !btn.disabled && btn.id == wantID {
			s.onButtonClick(btn)
		}
		return
	}
	if s.tbDragging {
		s.tbDragging = false
		win.ReleaseCapture()
		s.invalidateAll()
		return
	}
	if s.resizingAnnCorner != annotate.GizmoNone {
		s.resizingAnnCorner = annotate.GizmoNone
		s.resizeAnnOrigItem = nil
		win.ReleaseCapture()
		s.annDirty = true
		s.invalidateAll()
		return
	}
	if s.textPressInBox {
		lx, ly := float32(x-s.sel.Left), float32(y-s.sel.Top)
		wasDrag := s.textDraggingBox && math.Hypot(float64(lx-s.annPressX), float64(ly-s.annPressY)) >= 2.5
		s.textPressInBox = false
		s.textDraggingBox = false
		win.ReleaseCapture()
		if !wasDrag && s.typingText && s.draftItem != nil {
			// Click without drag inside active text box -> position caret near click X!
			s.placeTextCaretAt(lx, ly)
		}
		s.annDirty = true
		s.invalidateAll()
		return
	}
	if s.movingAnnItem {
		lx, ly := float32(x-s.sel.Left), float32(y-s.sel.Top)
		movedDist := math.Hypot(float64(lx-s.annPressX), float64(ly-s.annPressY))
		wasSel := s.annWasSelected
		s.movingAnnItem = false
		s.annWasSelected = false
		win.ReleaseCapture()
		// Clicking an already-selected text annotation without dragging enters inline text edit!
		if wasSel && movedDist < 3.0 {
			if sel := s.doc.Selected(); sel != nil && sel.Tool == annotate.ToolText {
				s.stage = stageAnnotating
				if s.activeTool == annotate.ToolNone {
					s.activeTool = annotate.ToolText
				}
				s.startTextEditing(sel)
				return
			}
		}
		s.annDirty = true
		s.invalidateAll()
		return
	}
	if s.autoBoxDrag {
		s.autoBoxDrag = false
		win.ReleaseCapture()
		box := annotate.RectF{
			X: s.autoBoxStart.X,
			Y: s.autoBoxStart.Y,
			W: s.autoBoxCur.X - s.autoBoxStart.X,
			H: s.autoBoxCur.Y - s.autoBoxStart.Y,
		}.Normalized()
		if box.W > 6 || box.H > 6 {
			s.doc.BatchBoxAutoMosaic(box)
			s.annDirty = true
		}
		s.invalidateAll()
		return
	}
	if s.refreshHolding {
		s.refreshHolding = false
		procKillTimer.Call(uintptr(s.hwnd), sessHoldTimerID)
		return
	}
	if s.drawingAnn {
		// In multi-vertex Polyline mode, mouse-up releases capture and keeps drawing until double-click / right-click / Enter.
		if s.activeTool == annotate.ToolBrokenLine && s.linePolyMode {
			win.ReleaseCapture()
			return
		}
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

	if s.stage != stagePreSelect {
		s.dragging = false
		s.activeHandle = handleNone
		s.annDirty = true
		s.triggerAsyncQR()
		s.invalidateAll()
		return
	}

	// Transition from PreSelect -> Adjusting!
	// If drag produced only a tiny HiDPI micro-jitter speck (< 8*scale px), restore auto-snapped target!
	minBox := max(8, int(8*s.scale))
	if s.opts.SelectOnly {
		minBox = 1
	}
	if s.dragging && (s.sel.Dx() < minBox && s.sel.Dy() < minBox) {
		if len(s.chain) > 0 && s.level >= 0 && s.level < len(s.chain) {
			s.setSel(s.chain[s.level], false)
		}
	}
	s.dragging = false
	if !s.sel.Empty() {
		if s.opts.SelectOnly {
			s.finishWith(ActionNone)
			return
		}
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
	if btn, ok := s.hitTestButtons(x, y); ok {
		if btn.id == "tb:grip" {
			s.tbPinnedPos = false
			s.invalidateAll()
		}
		return
	}
	if s.anyPanelContains(x, y) {
		return
	}
	if s.activeTool == annotate.ToolBrokenLine && s.linePolyMode && s.drawingAnn {
		s.finishActivePolyline()
		return
	}
	if s.mode == ModePolygon && len(s.activePoly) >= 3 {
		s.finishPolygon()
		return
	}
	// Double-clicking any existing text annotation (or watermark stamp!) re-opens inline text editing in place!
	if !s.sel.Empty() && s.sel.Contains(x, y) {
		lx, ly := float32(x-s.sel.Left), float32(y-s.sel.Top)
		if txtHit := s.doc.HitTestText(lx, ly); txtHit != nil {
			s.stage = stageAnnotating
			s.activeTool = annotate.ToolText
			s.startTextEditing(txtHit)
			return
		}
		if s.doc.Watermark != nil && strings.TrimSpace(s.doc.Watermark.Text) != "" {
			s.stage = stageAnnotating
			s.activeTool = annotate.ToolWatermark
			s.startWatermarkEditing()
			return
		}
	}
	if !s.sel.Empty() && s.sel.Contains(x, y) && s.activeTool == annotate.ToolNone {
		act := s.opts.DoubleClickAction
		if act == ActionNone {
			act = ActionCopy
		}
		s.finishWith(act)
	}
}

// onRButtonUp implements the deterministic multi-level Right-Click cancellation hierarchy:
// 0. Open popover -> close popover
// 1. Active stroke / handle drag / text input / polygon -> abort stroke/drag or commit text
// 2. stageAnnotating -> deselect item first; else exit active tool back to stageAdjusting (preserving annotations)
// 3. stageAdjusting (selection locked) -> cancel selection back to stagePreSelect live auto-highlight
// 4. stagePreSelect (default auto-highlight) -> exit screenshot immediately
func (s *interactiveSession) onRButtonUp(x, y int) {
	if s.popoverOpen() {
		s.closePopovers()
		s.invalidateAll()
		return
	}
	if s.colorPickMode {
		s.colorPickMode = false
		s.showToast(i18n.Tr("已退出选色模式"))
		s.invalidateAll()
		return
	}
	if s.typingWatermark {
		s.commitWatermarkEdit()
		return
	}
	if s.drawingAnn {
		if s.activeTool == annotate.ToolBrokenLine && s.linePolyMode && s.draftItem != nil {
			s.finishActivePolyline()
			return
		}
		s.drawingAnn = false
		s.draftItem = nil
		s.doc.DiscardLastUndo()
		win.ReleaseCapture()
		s.annDirty = true
		s.invalidateAll()
		return
	}
	if s.pressed && s.dragging {
		s.pressed = false
		s.dragging = false
		s.activeHandle = handleNone
		win.ReleaseCapture()
		if s.stage != stagePreSelect && !s.origSel.Empty() {
			s.setSel(s.origSel, false)
		} else {
			s.hover(x, y)
		}
		s.invalidateAll()
		return
	}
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
	if s.stage == stageAnnotating {
		if s.doc.SelectedID != 0 {
			s.doc.SelectedID = 0
			s.invalidateAll()
			return
		}
		if s.activeTool == annotate.ToolSerial && s.serialNext > 1 {
			s.serialNext = 1
			s.showToast(i18n.Tr("序号已重置为 1"))
			s.invalidateAll()
			return
		}
		s.activeTool = annotate.ToolNone
		s.stage = stageAdjusting
		s.invalidateAll()
		return
	}
	if s.stage == stageAdjusting {
		if s.doc.SelectedID != 0 {
			s.doc.SelectedID = 0
			s.invalidateAll()
			return
		}
		// Right-click cancels locked selection back to live PreSelect default window/element highlight!
		s.stage = stagePreSelect
		s.tbPinnedPos = false
		s.polys = nil
		s.polySubtract = nil
		s.doc.ClearAllUndoable()
		s.annDirty = true
		s.setSel(Rect{}, false)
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

	if s.tbDragging {
		s.tbPinnedPos = true
		s.tbPosX = s.tbOrigX + (x - s.tbDragStartX)
		s.tbPosY = s.tbOrigY + (y - s.tbDragStartY)
		s.invalidateAll()
		return
	}

	if s.resizingAnnCorner.IsCorner() && s.resizeAnnOrigItem != nil {
		var target *annotate.Item
		if s.typingText && s.draftItem != nil {
			target = s.draftItem
		} else {
			target = s.doc.Selected()
		}
		if target != nil {
			lx, ly := float32(x-s.sel.Left), float32(y-s.sel.Top)
			annotate.ScaleItemFromCorner(s.resizeAnnOrigItem, target, s.resizingAnnCorner, s.resizeAnnOrigBox, annotate.Pt{X: lx, Y: ly})
			if target.Tool == annotate.ToolText {
				s.textFontSize = target.FontSize
			}
			s.annDirty = true
			s.invalidateAll()
		}
		return
	}

	if s.textPressInBox && s.typingText && s.draftItem != nil {
		lx, ly := float32(x-s.sel.Left), float32(y-s.sel.Top)
		if !s.textDraggingBox && math.Hypot(float64(lx-s.annPressX), float64(ly-s.annPressY)) >= 3.0 {
			s.doc.SaveUndo()
			s.textDraggingBox = true
		}
		if s.textDraggingBox {
			s.draftItem.Translate(lx-s.textDragLastX, ly-s.textDragLastY)
			s.textDragLastX, s.textDragLastY = lx, ly
			s.annDirty = true
			s.invalidateAll()
		}
		return
	}

	if s.rMovingAnn {
		if sel := s.doc.Selected(); sel != nil {
			lx, ly := float32(x-s.sel.Left), float32(y-s.sel.Top)
			sel.Translate(lx-s.rMoveLastX, ly-s.rMoveLastY)
			s.rMoveLastX, s.rMoveLastY = lx, ly
			s.annDirty = true
			s.invalidateAll()
		}
		return
	}
	if s.movingAnnItem {
		if sel := s.doc.Selected(); sel != nil {
			lx, ly := float32(x-s.sel.Left), float32(y-s.sel.Top)
			sel.Translate(lx-s.moveAnnLastX, ly-s.moveAnnLastY)
			s.moveAnnLastX, s.moveAnnLastY = lx, ly
			s.annDirty = true
			s.invalidateAll()
		}
		return
	}

	if s.autoBoxDrag {
		s.autoBoxCur = annotate.Pt{X: float32(x - s.sel.Left), Y: float32(y - s.sel.Top)}
		s.invalidateAll()
		return
	}

	if s.drawingAnn {
		s.onAnnotateMove(x, y)
		return
	}

	if s.mode == ModeFreehand && s.pressed && s.dragging {
		s.activePoly = append(s.activePoly, PointF{X: float64(x), Y: float64(y)})
		s.invalidateAll()
		return
	}

	if s.stage != stagePreSelect && s.pressed && s.dragging {
		s.dragSelectionHandle(x, y)
		return
	}

	if s.stage == stagePreSelect {
		slop := s.dragSlop()
		if s.pressed && !s.dragging && (abs(x-s.pressX) > slop || abs(y-s.pressY) > slop) {
			s.dragging = true
		}
		if s.dragging {
			r := rectFromPoints(s.pressX, s.pressY, x, y)
			if keyDown(win.VK_SHIFT) {
				side := max(r.Dx(), r.Dy())
				r.Right = r.Left + side
				r.Bottom = r.Top + side
			} else if s.lockAspect && s.aspectVal > 0 {
				r = SnapRectToAspect(r, s.aspectVal, Rect{0, 0, s.f.w, s.f.h})
			}
			s.setSel(r.Intersect(Rect{0, 0, s.f.w, s.f.h}), false)
			return
		}
		s.hover(x, y)
		return
	}

	// Update hovered button highlight & brush preview ring.
	newHover := ""
	if btn, ok := s.hitTestButtons(x, y); ok {
		newHover = btn.id
	}
	newHotGizmo := s.computeHotGizmoPart(x, y)
	isBrush, _ := s.isBrushToolActive()
	if newHover != s.hoverBtnID || newHotGizmo != s.hotGizmoPart || s.shouldShowLoupe() || (isBrush && s.sel.Contains(x, y)) || s.activeTool == annotate.ToolAutoMosaic {
		s.hoverBtnID = newHover
		s.hotGizmoPart = newHotGizmo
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
		sx, sy := x+s.vs.Left, y+s.vs.Top
		if targetHWND := s.lay.windowHWNDAt(x, y); targetHWND != 0 {
			rects, fresh := s.uia.lookup(targetHWND, sx, sy)
			if len(rects) > 0 {
				chain = dedupSortRects(append(rects, chain...))
			}
			if !fresh && s.hwnd != 0 {
				s.uia.requestAsync(sx, sy, targetHWND, s.hwnd, wmUIAReady)
			}
		}
	}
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
	uiaRects, _ := s.uia.lookup(s.lay.windowHWNDAt(s.mouseX, s.mouseY), sx, sy)
	if len(uiaRects) == 0 {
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
	// A subtree snapshot can replace the walk's chain with a deeper one; a wheel level
	// picked on the old chain would then point at an unrelated element.
	if len(s.chain) == 0 || chain[0] != s.chain[0] {
		s.level = 0
	}
	s.chain = chain
	s.level = min(max(s.level, 0), len(chain)-1)
	s.setSel(chain[s.level], true)
}

var (
	procGetCurrentThreadIDCap = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetCurrentThreadId")
)

func forceForeground(hwnd win.HWND) {
	if hwnd == 0 {
		return
	}
	fg, _, _ := winapi.GetForegroundWindow.Call()
	curTID, _, _ := procGetCurrentThreadIDCap.Call()
	var fgTID uintptr
	if fg != 0 {
		fgTID, _, _ = winapi.GetWindowThreadProcessId.Call(fg, 0)
	}
	attached := false
	if fgTID != 0 && fgTID != curTID {
		r, _, _ := winapi.AttachThreadInput.Call(fgTID, curTID, 1)
		attached = r != 0
	}
	win.SetForegroundWindow(hwnd)
	win.SetFocus(hwnd)
	if attached {
		winapi.AttachThreadInput.
			Call(fgTID, curTID, 0)
	}
}

func dedupSortRects(in []Rect) []Rect {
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

	if s.stage == stageAnnotating && s.activeTool != annotate.ToolNone {
		if s.opts.DisableWheelToolResize && !ctrl {
			return
		}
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
			s.doc.SpotlightOpacity = clampF32Local(s.doc.SpotlightOpacity+float32(step)*0.05, 0.1, 0.95)
		case annotate.ToolMagnifier:
			s.magZoom = clampF32Local(s.magZoom+float32(step)*0.25, 1.25, 8.0)
			if sel := s.doc.Selected(); sel != nil && sel.Tool == annotate.ToolMagnifier {
				sel.MagZoom = s.magZoom
			}
		case annotate.ToolText:
			s.textFontSize = clampF32Local(s.textFontSize+float32(step)*2, 10, 96)
			if sel := s.doc.Selected(); sel != nil && sel.Tool == annotate.ToolText {
				sel.FontSize = s.textFontSize
				annotate.SyncTextItemBounds(sel)
			}
			if s.draftItem != nil && s.draftItem.Tool == annotate.ToolText {
				s.draftItem.FontSize = s.textFontSize
				annotate.SyncTextItemBounds(s.draftItem)
			}
		case annotate.ToolWatermark:
			if s.doc.Watermark != nil {
				if time.Since(s.wheelUndoAt) > 600*time.Millisecond {
					s.doc.SaveUndo()
				}
				s.wheelUndoAt = time.Now()
				s.doc.Watermark.FontSize = max(12, min(80, s.doc.Watermark.FontSize+step*2))
			}
		case annotate.ToolMosaic:
			if !s.mosaicBrush {
				s.mosaicStrength = max(4, min(48, s.mosaicStrength+step*2))
				if sel := s.doc.Selected(); sel != nil && sel.Tool == annotate.ToolMosaic {
					if time.Since(s.wheelUndoAt) > 600*time.Millisecond {
						s.doc.SaveUndo()
					}
					s.wheelUndoAt = time.Now()
					sel.MosaicStrength = s.mosaicStrength
				}
			} else {
				s.strokeWidth = clampF32Local(s.strokeWidth+float32(step)*2, 4, 64)
			}
		default:
			s.strokeWidth = clampF32Local(s.strokeWidth+float32(step), 1, 50)
			if sel := s.doc.Selected(); sel != nil {
				if time.Since(s.wheelUndoAt) > 600*time.Millisecond {
					s.doc.SaveUndo()
				}
				s.wheelUndoAt = time.Now()
				sel.StrokeWidth = s.strokeWidth
			}
		}
		s.annDirty = true
		s.invalidateAll()
		return
	}

	if s.stage == stagePreSelect && !s.dragging && len(s.chain) > 0 {
		s.level = min(max(s.level+step, 0), len(s.chain)-1)
		s.setSel(s.chain[s.level], true)
		return
	}

	if s.stage == stageAdjusting && !s.sel.Empty() {
		grow := step * 4
		nr := s.sel.Outset(grow).Intersect(Rect{0, 0, s.f.w, s.f.h})
		if nr.Dx() >= 8 && nr.Dy() >= 8 {
			s.setSel(nr, false)
			s.annDirty = true
		}
	}
}

func (s *interactiveSession) onKeyDown(vk uint32, isRepeat bool) bool {
	ctrl := keyDown(win.VK_CONTROL)
	shift := keyDown(win.VK_SHIFT)
	alt := keyDown(win.VK_MENU)

	// Text annotation or watermark inline typing mode (Enter commits, Shift+Enter inserts newline, arrows move caret, Ctrl+V pastes!).
	if s.typingText || s.typingWatermark {
		commitFn := s.commitTextAnnotation
		if s.typingWatermark {
			commitFn = s.commitWatermarkEdit
		}
		switch vk {
		case win.VK_ESCAPE:
			commitFn()
			return true
		case win.VK_RETURN:
			if shift && !s.typingWatermark {
				s.textEdit.InsertNewline()
				s.syncTextDraft()
			} else {
				commitFn()
			}
			return true
		case win.VK_BACK:
			if s.textEdit.Backspace() {
				s.syncTextDraft()
			}
			return true
		case win.VK_DELETE:
			if s.textEdit.Delete() {
				s.syncTextDraft()
			}
			return true
		case win.VK_LEFT:
			if s.textEdit.MoveLeft() {
				s.caretOn = true
				s.invalidateAll()
			}
			return true
		case win.VK_RIGHT:
			if s.textEdit.MoveRight() {
				s.caretOn = true
				s.invalidateAll()
			}
			return true
		case win.VK_HOME:
			if s.textEdit.MoveHome() {
				s.caretOn = true
				s.invalidateAll()
			}
			return true
		case win.VK_END:
			if s.textEdit.MoveEnd() {
				s.caretOn = true
				s.invalidateAll()
			}
			return true
		case 'V':
			if ctrl {
				if clipTxt, err := winclip.Text(context.Background()); err == nil && clipTxt != "" {
					if s.typingWatermark {
						clipTxt = strings.ReplaceAll(strings.TrimSpace(clipTxt), "\n", " ")
					}
					s.textEdit.Paste(clipTxt)
					s.syncTextDraft()
				}
				return true
			}
		case 'C':
			if ctrl && s.textEdit.String() != "" {
				winclip.SetTextAsync(s.textEdit.String(), winclip.WriteOptions{}, nil)
				return true
			}
		}
		return false
	}

	match := func(id string, fallbackVK uint32, fCtrl, fShift, fAlt bool) bool {
		if s.opts.Shortcuts != nil {
			return s.opts.Shortcuts.Match(id, vk, ctrl, shift, alt)
		}
		nvk := bind.NormalizeVK(vk, true)
		if nvk != fallbackVK {
			return false
		}
		if fallbackVK == win.VK_SHIFT {
			return ctrl == fCtrl && alt == fAlt
		}
		return ctrl == fCtrl && shift == fShift && alt == fAlt
	}

	// Cancel / Escape (highest priority: closes popup menus -> color pick -> active stroke -> selection -> cancel)
	if match("shared.cancel", win.VK_ESCAPE, false, false, false) {
		if s.popoverOpen() {
			s.closePopovers()
			s.invalidateAll()
			return true
		}
		if s.colorPickMode {
			s.colorPickMode = false
			s.showToast(i18n.Tr("已退出选色模式"))
			s.invalidateAll()
			return true
		}
		if s.drawingAnn {
			if s.activeTool == annotate.ToolBrokenLine && s.linePolyMode && s.draftItem != nil && len(s.draftItem.Points) >= 3 {
				s.finishActivePolyline()
				return true
			}
			s.drawingAnn = false
			s.draftItem = nil
			s.doc.DiscardLastUndo()
			win.ReleaseCapture()
			s.annDirty = true
			s.invalidateAll()
			return true
		}
		if s.doc.SelectedID != 0 {
			s.doc.SelectedID = 0
			s.invalidateAll()
			return true
		}
		s.cancel()
		return true
	}

	if match("shared.confirm", win.VK_RETURN, false, false, false) {
		if s.activeTool == annotate.ToolBrokenLine && s.linePolyMode && s.drawingAnn {
			s.finishActivePolyline()
			return true
		}
		if !s.sel.Empty() {
			s.finishWith(ActionCopy)
		}
		return true
	}

	// Fixed non-rebindable UI helpers
	switch vk {
	case win.VK_SPACE:
		if !isRepeat && !s.dragging && !s.pressed {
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
	case win.VK_MENU:
		s.invalidateAll()
		return true
	case win.VK_OEM_3: // Backtick ` -> toggle cursor inclusion
		s.showCursor = !s.showCursor
		if s.showCursor {
			s.showToast(i18n.Tr("包含鼠标光标: 开"))
		} else {
			s.showToast(i18n.Tr("包含鼠标光标: 关"))
		}
		s.annDirty = true
		s.invalidateAll()
		return true
	}

	// Selection nudge (supports Shift/Ctrl modifiers with arrow keys, plus rebindable single keys)
	if vk == win.VK_LEFT || vk == win.VK_RIGHT || vk == win.VK_UP || vk == win.VK_DOWN {
		s.nudgeSelection(vk, ctrl, shift)
		return true
	}
	if match("cap.nudge_up", win.VK_UP, false, false, false) {
		s.nudgeSelection(win.VK_UP, false, false)
		return true
	}
	if match("cap.nudge_down", win.VK_DOWN, false, false, false) {
		s.nudgeSelection(win.VK_DOWN, false, false)
		return true
	}
	if match("cap.nudge_left", win.VK_LEFT, false, false, false) {
		s.nudgeSelection(win.VK_LEFT, false, false)
		return true
	}
	if match("cap.nudge_right", win.VK_RIGHT, false, false, false) {
		s.nudgeSelection(win.VK_RIGHT, false, false)
		return true
	}

	// Rebindable Tab / Mode / Refresh / Delete / Color Format shortcuts
	if match("cap.refresh", win.VK_F5, false, false, false) {
		s.refreshScreenFrame()
		return true
	}
	if match("cap.mode_cycle", win.VK_TAB, true, false, false) || (vk == win.VK_TAB && ctrl && shift) {
		s.modeSwitcherOn = true
		if shift {
			s.mode = CaptureMode((int(s.mode) + 3) % 4)
		} else {
			s.mode = CaptureMode((int(s.mode) + 1) % 4)
		}
		s.showToast(i18n.Tr("模式: ") + s.mode.Label())
		s.invalidateAll()
		return true
	}
	if match("cap.depth_cycle", win.VK_TAB, false, false, false) {
		if s.stage == stageAnnotating && s.activeTool == annotate.ToolGeometry {
			if s.geoShape == annotate.ShapeRect {
				s.geoShape = annotate.ShapeEllipse
			} else {
				s.geoShape = annotate.ShapeRect
			}
			s.invalidateAll()
			return true
		}
		if s.detectMode == DetectElements {
			s.detectMode = DetectWindowsOnly
			s.showToast(i18n.Tr("检测模式: 仅窗口"))
		} else {
			s.detectMode = DetectElements
			s.showToast(i18n.Tr("检测模式: 检测窗口与子元素"))
		}
		if s.stage == stagePreSelect && s.hasMouse {
			s.hover(s.mouseX, s.mouseY)
		}
		return true
	}
	if match("shared.delete_annot", win.VK_DELETE, false, false, false) || vk == win.VK_BACK {
		if s.doc.DeleteSelected() {
			s.serialNext = max(1, s.doc.NextSerialNumber(s.serialFmt))
			s.hotGizmoPart = annotate.GizmoNone
			s.annDirty = true
			s.invalidateAll()
			return true
		}
	}
	if match("shared.color_fmt", win.VK_SHIFT, false, true, false) {
		if s.shouldShowLoupe() && !isRepeat {
			s.cycleColorFormat()
			s.invalidateAll()
			return true
		}
	}

	// Rebindable Core Actions (most specific modifier combinations first)
	switch {
	case match("shared.quicksave", 'S', true, true, false):
		if !s.sel.Empty() {
			s.finishWith(ActionQuickSave)
		}
		return true
	case match("shared.save", 'S', true, false, false):
		if !s.sel.Empty() {
			s.finishWith(ActionSave)
		}
		return true
	case match("shared.copy", 'C', true, false, false):
		if !s.sel.Empty() {
			s.finishWith(ActionCopy)
		}
		return true
	case match("shared.ocr", 'C', false, true, false):
		if !s.sel.Empty() {
			s.finishWith(ActionOCR)
		}
		return true
	case match("shared.translate", 'Q', true, false, false):
		if !s.sel.Empty() {
			s.finishWith(ActionTranslate)
		}
		return true
	case match("shared.table", 'Q', false, true, false):
		if !s.sel.Empty() {
			s.finishWith(ActionTableOCR)
		}
		return true
	case match("shared.formula", 'F', false, true, false):
		if !s.sel.Empty() {
			s.finishWith(ActionFormulaOCR)
		}
		return true
	case match("shared.document", 'E', false, true, false):
		if !s.sel.Empty() {
			s.finishWith(ActionDocOCR)
		}
		return true
	case match("shared.reedit", 'E', true, false, false):
		if s.doc.EditMode == annotate.ReEditEnabled {
			s.doc.EditMode = annotate.ReEditDisabled
			s.showToast(i18n.Tr("标注二次编辑: 关"))
		} else {
			s.doc.EditMode = annotate.ReEditEnabled
			s.showToast(i18n.Tr("标注二次编辑: 开"))
		}
		s.invalidateAll()
		return true
	case match("shared.stitch", 'D', false, false, true):
		if !s.sel.Empty() {
			s.finishWith(ActionStitch)
		}
		return true
	case match("shared.print", 'P', true, false, false):
		if !s.sel.Empty() {
			s.finishWith(ActionPrint)
		}
		return true
	case match("shared.clear_annot", 'Z', true, true, false):
		s.doc.ClearAllUndoable()
		s.annDirty = true
		s.invalidateAll()
		return true
	case match("shared.undo", 'Z', true, false, false):
		if s.doc.Undo() {
			s.annDirty = true
			s.invalidateAll()
		}
		return true
	case match("shared.redo", 'Y', true, false, false):
		if s.doc.Redo() {
			s.annDirty = true
			s.invalidateAll()
		}
		return true
	case match("cap.pin", 'T', true, false, false):
		if !s.sel.Empty() {
			s.finishWith(ActionPin)
		}
		return true
	case match("cap.winpin", 'W', false, false, true):
		if !s.sel.Empty() {
			s.finishWith(ActionWindowPin)
		}
		return true
	case match("cap.select_screen", 'A', true, false, false):
		s.selectMonitorOrAll()
		return true
	case match("shared.color_pin", 'P', false, false, true):
		col := s.colorUnderCursor()
		s.outColor = s.formatColor(col)
		s.finishWith(ActionColorPin)
		return true
	case match("shared.color_panel", 'K', false, false, false):
		s.toggleColorPickMode()
		return true
	case match("cap.info_unit", 'I', false, false, false):
		s.useDP = !s.useDP
		if s.useDP {
			s.showToast(i18n.Tr("尺寸单位: dp"))
		} else {
			s.showToast(i18n.Tr("尺寸单位: px"))
		}
		s.invalidateAll()
		return true
	case match("cap.rel_coords", 'P', false, false, false):
		s.relCoords = !s.relCoords
		s.invalidateAll()
		return true
	case match("cap.hist_prev", win.VK_OEM_COMMA, false, false, false):
		s.stepShotHistory(-1)
		return true
	case match("cap.hist_next", win.VK_OEM_PERIOD, false, false, false):
		s.stepShotHistory(1)
		return true
	case vk == 'R' && !ctrl && alt && !shift:
		if s.stage != stageAnnotating {
			s.cloneLastRegionAtCursor()
			return true
		}
	case match("cap.hist_rect", 'R', false, false, false) || (vk == 'R' && !ctrl && !alt && shift):
		if s.stage != stageAnnotating {
			s.stepRectHistory(!shift)
			return true
		}
	case match("cap.longshot", 'L', false, false, false):
		if !s.sel.Empty() && s.stage != stageAnnotating {
			s.finishWith(ActionLongShot)
			return true
		}
	case match("cap.record", 'G', false, false, false):
		if !s.sel.Empty() && s.stage != stageAnnotating {
			s.finishWith(ActionRecord)
			return true
		}
	case match("cap.image_edit", 'E', false, false, false):
		if !s.sel.Empty() && s.stage == stageAdjusting {
			s.finishWith(ActionEdit)
			return true
		}
	case match("shared.color_copy", 'C', false, false, false):
		if s.shouldShowLoupe() {
			col := s.colorUnderCursor()
			s.outColor = s.formatColor(col)
			s.finishWith(ActionColorCopy)
			return true
		}
		if s.stage == stageAnnotating && s.activeTool != annotate.ToolNone {
			col := s.colorUnderCursor()
			s.applyPickedColor(col)
			s.showToast(i18n.Tr("已吸取颜色: ") + s.formatColor(col))
			s.invalidateAll()
			return true
		}
	}

	// 13 Rebindable Annotation Tool Shortcuts
	if !s.sel.Empty() {
		toolBindings := []struct {
			id   string
			tool annotate.ToolKind
			vk   uint32
		}{
			{"shared.tool_rect", annotate.ToolGeometry, '1'},
			{"shared.tool_line", annotate.ToolBrokenLine, '2'},
			{"shared.tool_arrow", annotate.ToolArrow, '3'},
			{"shared.tool_serial", annotate.ToolSerial, '4'},
			{"shared.tool_pencil", annotate.ToolPencil, '5'},
			{"shared.tool_highlighter", annotate.ToolHighlighter, '6'},
			{"shared.tool_mosaic", annotate.ToolMosaic, '7'},
			{"shared.tool_text", annotate.ToolText, '8'},
			{"shared.tool_eraser", annotate.ToolEraser, '9'},
			{"shared.tool_spotlight", annotate.ToolSpotlight, '0'},
			{"shared.tool_watermark", annotate.ToolWatermark, win.VK_OEM_MINUS},
			{"shared.tool_magnifier", annotate.ToolMagnifier, win.VK_OEM_PLUS},
			{"shared.tool_automosaic", annotate.ToolAutoMosaic, win.VK_OEM_4},
		}
		for _, tb := range toolBindings {
			if match(tb.id, tb.vk, false, true, false) {
				s.selectTool(tb.tool)
				return true
			}
		}
	}

	// Cursor 1px WASD nudging + misc helpers (Ctrl+W cancel, Alt+C coords, Q QR toggle, Z/X serial)
	if s.stage == stagePreSelect || s.colorPickMode || s.shouldShowLoupe() {
		switch {
		case match("cap.cursor_up", 'W', false, false, false):
			s.nudgeCursor(0, -1)
			return true
		case match("cap.cursor_down", 'S', false, false, false):
			s.nudgeCursor(0, 1)
			return true
		case match("cap.cursor_left", 'A', false, false, false):
			s.nudgeCursor(-1, 0)
			return true
		case match("cap.cursor_right", 'D', false, false, false):
			s.nudgeCursor(1, 0)
			return true
		}
	}

	switch vk {
	case 'W':
		if ctrl {
			s.cancel()
			return true
		}
	case 'C':
		if alt && !ctrl && !shift {
			s.outCoords = s.currentCoordsString()
			s.finishWith(ActionCoordsCopy)
			return true
		}
	case 'Q':
		if !ctrl && !alt {
			if !shift && !s.sel.Empty() && (s.dragging || s.stage == stageAdjusting) {
				if s.lockAspect {
					s.lockAspect = false
					s.aspectLabel = ""
					s.showToast(i18n.Tr("已解除比例锁定"))
				} else {
					ratio, lbl := SnapStandardAspect(s.sel.Dx(), s.sel.Dy())
					s.lockAspect = true
					s.aspectVal = ratio
					s.aspectLabel = lbl
					snapped := SnapRectToAspect(s.sel, ratio, Rect{0, 0, s.f.w, s.f.h})
					s.setSel(snapped, false)
					s.showToast(i18n.Tr("锁定比例 ") + lbl)
				}
				s.invalidateAll()
				return true
			}
			s.qrEnabled = !s.qrEnabled
			if s.qrEnabled {
				s.triggerAsyncQR()
			}
			s.invalidateAll()
			return true
		}
	case 'Z':
		if !ctrl && !shift && !alt && s.activeTool == annotate.ToolSerial {
			s.serialNext++
			s.invalidateAll()
			return true
		}
	case 'X':
		if !ctrl && !shift && !alt && s.activeTool == annotate.ToolSerial && s.serialNext > 0 {
			s.serialNext--
			s.invalidateAll()
			return true
		}
	}
	return false
}

func (s *interactiveSession) selectTool(tool annotate.ToolKind) {
	s.closePopovers()
	if s.typingText {
		s.commitTextAnnotation()
	}
	if s.typingWatermark {
		s.commitWatermarkEdit()
	}
	if s.drawingAnn {
		s.drawingAnn = false
		s.draftItem = nil
	}
	if s.activeTool == tool {
		s.activeTool = annotate.ToolNone
		s.stage = stageAdjusting
		s.invalidateAll()
		return
	}
	// Remember selected tool on its corresponding toolbar slot!
	for idx, cols := range toolbarSlotGroups {
		for _, candidate := range cols {
			if candidate == tool {
				s.slotTools[idx] = tool
				break
			}
		}
	}
	if s.drawingAnn && s.activeTool == annotate.ToolBrokenLine && s.linePolyMode {
		s.finishActivePolyline()
	}
	s.colorPickMode = false
	s.activeTool = tool
	s.stage = stageAnnotating
	if s.opts.OnToolChange != nil {
		s.opts.OnToolChange(tool)
	}
	if s.opts.QuickAnnotPaddingPx > 0 && !s.quickPadApplied && !s.sel.Empty() {
		s.quickPadApplied = true
		s.setSel(s.sel.Outset(s.opts.QuickAnnotPaddingPx).Intersect(Rect{0, 0, s.f.w, s.f.h}), false)
	}
	s.doc.SelectedID = 0
	if tool == annotate.ToolSerial {
		s.serialNext = max(1, s.doc.NextSerialNumber(s.serialFmt))
	}
	if tool == annotate.ToolWatermark {
		if s.doc.Watermark == nil {
			wm := annotate.DefaultWatermarkSpec()
			if strings.TrimSpace(s.opts.WatermarkText) != "" {
				wm.Text = s.opts.WatermarkText
			} else {
				wm.Text = "SnipGlyph $yyyy-MM-dd$"
			}
			wm.Color = s.toolColor
			s.doc.Watermark = &wm
		}
		s.annDirty = true
	}
	if tool == annotate.ToolAutoMosaic && len(s.doc.AutoTargets) == 0 && !s.autoMosScanning && !s.sel.Empty() {
		s.startAsyncAutoMosaicScan()
	}
	s.invalidateAll()
}

func (s *interactiveSession) startAsyncAutoMosaicScan() {
	sel := s.sel
	if sel.Empty() {
		return
	}
	s.autoMosScanning = true
	s.showToast(i18n.Tr("智能打码: 正在后台识别文字与条码..."))
	bgra := s.f.crop(sel)
	hwnd := s.hwnd
	ocrFn := s.opts.AutoMosaicOCR
	go func() {
		var codes []annotate.CodeBox
		if hits, err := native.DecodeBarcodesBGRA(bgra, sel.Dx(), sel.Dy(), false); err == nil {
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
		if ocrFn != nil {
			ocrBoxes = ocrFn(sel, bgra)
		}
		baseImg := BGRAToNRGBA(bgra, sel.Dx(), sel.Dy(), true)
		targets := annotate.DetectAllPIITargets(baseImg, ocrBoxes, codes, true)
		s.autoMosMu.Lock()
		s.autoMosPending = targets
		s.autoMosMu.Unlock()
		if hwnd != 0 {
			win.PostMessage(hwnd, wmAutoMosaicReady, 0, 0)
		}
	}()
}

func (s *interactiveSession) onAnnotateDown(x, y int) {
	lx, ly := float32(x-s.sel.Left), float32(y-s.sel.Top)

	// Clicking inside the canvas while Watermark tool is active focuses inline watermark text editing!
	if s.activeTool == annotate.ToolWatermark {
		s.startWatermarkEditing()
		return
	}

	// Auto-Mosaic: click toggles target under cursor; drag box batch-toggles multiple targets!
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
		s.autoBoxDrag = true
		s.autoBoxStart = annotate.Pt{X: lx, Y: ly}
		s.autoBoxCur = s.autoBoxStart
		win.SetCapture(s.hwnd)
		return
	}

	// Secondary Re-Edit: clicking an existing annotation of matching family selects it (showing 4-corner dots!)
	// and dragging immediately moves it (or Alt+Drag duplicates it!). Double-click or 2nd click on selected
	// ToolText re-opens inline text editing!
	if hit := s.doc.HitTest(lx, ly, s.activeTool, s.hlMode, !s.mosaicBrush, !s.eraserBrush); hit != nil {
		// Holding Shift while dragging out from an existing Serial badge spawns a linked Arrow!
		if keyDown(win.VK_SHIFT) && hit.Tool == annotate.ToolSerial {
			arr := &annotate.Item{
				Tool:         annotate.ToolArrow,
				Color:        hit.Color,
				Opacity:      1,
				Start:        hit.Start,
				End:          annotate.Pt{X: lx, Y: ly},
				StrokeWidth:  s.strokeWidth,
				ArrowShape:   s.arrowShape,
				ArrowOutline: true,
				RoundJoin:    true,
				RoundCap:     true,
			}
			s.doc.Add(arr)
			s.draftItem = arr
			s.drawingAnn = true
			win.SetCapture(s.hwnd)
			s.annDirty = true
			s.invalidateAll()
			return
		}
		if keyDown(win.VK_MENU) {
			if dup := s.doc.DuplicateAltDrag(hit.ID, 12, 12); dup != nil {
				s.doc.SelectedID = dup.ID
				s.movingAnnItem = true
				s.moveAnnLastX, s.moveAnnLastY = lx, ly
				win.SetCapture(s.hwnd)
				s.annDirty = true
				s.invalidateAll()
				return
			}
		}
		s.annWasSelected = (s.doc.SelectedID == hit.ID)
		s.annPressX, s.annPressY = lx, ly
		s.doc.SelectedID = hit.ID
		if hit.Tool == annotate.ToolText {
			s.textFontSize = hit.FontSize
			s.textBold = hit.Bold
			s.textOutline = hit.TextStroke
			s.textBgCard = hit.TextBg
		}
		s.doc.SaveUndo()
		s.movingAnnItem = true
		s.moveAnnLastX, s.moveAnnLastY = lx, ly
		win.SetCapture(s.hwnd)
		s.invalidateAll()
		return
	}

	// If an item was selected and user clicked blank canvas, deselect first when in ToolText if we just committed.
	wasSelected := s.doc.SelectedID != 0
	s.doc.SelectedID = 0

	// Text tool: click places snug dashed 4-corner text box + blinking caret + Chinese IME!
	if s.activeTool == annotate.ToolText {
		if wasSelected {
			s.invalidateAll()
			return
		}
		bgCol := annotate.Color{R: 255, G: 255, B: 255, A: 255}
		if s.toolColor.R > 220 && s.toolColor.G > 220 && s.toolColor.B > 220 {
			bgCol = annotate.Color{R: 24, G: 26, B: 32, A: 255}
		}
		tw, th := annotate.MeasureTextBounds("", s.textFontSize, s.textBold, s.textBgCard, 4)
		it := &annotate.Item{
			Tool:          annotate.ToolText,
			Rect:          annotate.RectF{X: lx, Y: ly, W: tw, H: th},
			Color:         s.toolColor,
			Opacity:       1,
			FontName:      "Microsoft YaHei UI",
			FontSize:      s.textFontSize,
			Bold:          s.textBold,
			TextStroke:    s.textOutline,
			TextStrokeCol: annotate.Color{R: 0, G: 0, B: 0, A: 255},
			TextStrokeW:   2,
			TextBg:        s.textBgCard,
			TextBgCol:     bgCol,
			TextBgOpacity: 0.88,
			TextBgRadius:  4,
			TextBgPad:     4,
			Wrap:          annotate.WrapWordOrAnywhere,
		}
		s.doc.Add(it)
		s.startTextEditing(it)
		return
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
		ArrowOutline:    s.activeTool == annotate.ToolArrow,
		RoundJoin:       true,
		RoundCap:        true,
		SmoothStroke:    true,
		HighlighterMode: s.hlMode,
		Blend:           s.hlBlend,
		SerialFormat:    s.serialFmt,
		SerialStyle:     s.serialStyle,
		SerialNumber:    s.serialNext,
		SerialSize:      max(28*s.scale, s.strokeWidth*5.8*s.scale),
		MosaicMode:      s.mosaicMode,
		MosaicBrush:     s.mosaicBrush,
		MosaicStrength:  s.mosaicStrength,
		EraserBrush:     s.eraserBrush,
		MagShape:        s.magShape,
		MagZoom:         s.magZoom,
		LensCenter:      annotate.Pt{X: lx, Y: ly},
		MagConnector:    annotate.ConnectorLine,
		MagEraseMarks:   true,
		MagAntiAlias:    true,
	}
	switch s.activeTool {
	case annotate.ToolPencil:
		it.Points = []annotate.Pt{{X: lx, Y: ly}}
	case annotate.ToolBrokenLine:
		// Straight 2-point line OR multi-vertex polyline (NEVER freehand scribble!)
		it.Points = []annotate.Pt{{X: lx, Y: ly}, {X: lx, Y: ly}}
		it.SmoothStroke = false
	case annotate.ToolMosaic:
		if s.mosaicBrush {
			it.Points = []annotate.Pt{{X: lx, Y: ly}}
			it.StrokeWidth = max(12, s.strokeWidth*3)
		}
	case annotate.ToolEraser:
		if s.eraserBrush {
			it.Points = []annotate.Pt{{X: lx, Y: ly}}
			it.StrokeWidth = max(14, s.strokeWidth*3.5)
		}
	case annotate.ToolHighlighter:
		it.StrokeWidth = max(16, s.strokeWidth*4.5)
		if s.hlMode == annotate.HighlighterLine {
			it.Points = []annotate.Pt{{X: lx, Y: ly}}
		}
	case annotate.ToolSpotlight:
		it.GeoShape = s.spotShape
		if it.GeoShape == annotate.ShapeRect {
			it.CornerRad = 14 * s.scale
		}
	case annotate.ToolSerial:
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
	case annotate.ToolPencil:
		if shift && len(it.Points) >= 1 {
			sx, sy := snapAngle45(it.Points[0].X, it.Points[0].Y, lx, ly)
			it.Points = []annotate.Pt{it.Points[0], {X: sx, Y: sy}}
		} else {
			it.Points = append(it.Points, annotate.Pt{X: lx, Y: ly})
		}
	case annotate.ToolBrokenLine:
		if len(it.Points) >= 2 {
			prev := it.Points[len(it.Points)-2]
			ex, ey := lx, ly
			if shift {
				ex, ey = snapAngle45(prev.X, prev.Y, lx, ly)
			}
			it.Points[len(it.Points)-1] = annotate.Pt{X: ex, Y: ey}
		}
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
	case annotate.ToolHighlighter:
		if it.HighlighterMode == annotate.HighlighterRect {
			w, h := lx-it.Start.X, ly-it.Start.Y
			if shift {
				m := max(absF(w), absF(h))
				w = copySign(m, w)
				h = copySign(m, h)
			}
			it.Rect = annotate.RectF{X: it.Start.X, Y: it.Start.Y, W: w, H: h}
		} else if shift {
			ex, ey := snapAngle45(it.Start.X, it.Start.Y, lx, ly)
			it.Points = nil
			it.End = annotate.Pt{X: ex, Y: ey}
		} else {
			it.Points = append(it.Points, annotate.Pt{X: lx, Y: ly})
			it.End = annotate.Pt{X: lx, Y: ly}
		}
	case annotate.ToolArrow:
		ex, ey := lx, ly
		if shift {
			ex, ey = snapAngle45(it.Start.X, it.Start.Y, lx, ly)
		}
		it.End = annotate.Pt{X: ex, Y: ey}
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
		// Keep magnified lens comfortably inside selection bounds!
		cx := r.X + r.W*0.5 + r.W*1.15
		if cx+r.W*0.5 > float32(s.sel.Dx())-6 {
			cx = r.X - r.W*0.65
		}
		if cx-r.W*0.5 < 6 {
			cx = r.X + r.W*0.5
		}
		it.LensCenter = annotate.Pt{X: cx, Y: r.Y + r.H*0.5}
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

func (s *interactiveSession) onAnnotateUp(_, _ int) {
	finished := s.draftItem
	s.drawingAnn = false
	s.draftItem = nil
	s.doc.SelectedID = 0
	win.ReleaseCapture()
	// Dragging a Serial badge >16px pulls out a caption text box right at the dragged endpoint!
	if finished != nil && finished.Tool == annotate.ToolSerial && finished.HasArrow {
		bgCol := annotate.Color{R: 255, G: 255, B: 255, A: 255}
		if s.toolColor.R > 220 && s.toolColor.G > 220 && s.toolColor.B > 220 {
			bgCol = annotate.Color{R: 24, G: 26, B: 32, A: 255}
		}
		tw, th := annotate.MeasureTextBounds("", s.textFontSize, s.textBold, s.textBgCard, 4)
		capIt := &annotate.Item{
			Tool:          annotate.ToolText,
			Rect:          annotate.RectF{X: finished.ArrowTip.X + 4, Y: finished.ArrowTip.Y - th*0.5, W: tw, H: th},
			Color:         finished.Color,
			Opacity:       1,
			FontName:      "Microsoft YaHei UI",
			FontSize:      s.textFontSize,
			Bold:          s.textBold,
			TextStroke:    s.textOutline,
			TextStrokeCol: annotate.Color{R: 0, G: 0, B: 0, A: 255},
			TextStrokeW:   2,
			TextBg:        s.textBgCard,
			TextBgCol:     bgCol,
			TextBgOpacity: 0.88,
			TextBgRadius:  4,
			TextBgPad:     4,
			Wrap:          annotate.WrapWordOrAnywhere,
		}
		s.doc.Add(capIt)
		s.annDirty = true
		s.startTextEditing(capIt)
		return
	}
	s.annDirty = true
	s.invalidateAll()
}

func (s *interactiveSession) finishActivePolyline() {
	if s.draftItem != nil && s.draftItem.Tool == annotate.ToolBrokenLine {
		pts := s.draftItem.Points
		for len(pts) >= 2 {
			a, b := pts[len(pts)-2], pts[len(pts)-1]
			if math.Hypot(float64(b.X-a.X), float64(b.Y-a.Y)) < 2.5 {
				pts = pts[:len(pts)-1]
			} else {
				break
			}
		}
		s.draftItem.Points = pts
		if len(pts) < 2 {
			s.doc.Delete(s.draftItem.ID)
		}
	}
	s.drawingAnn = false
	s.draftItem = nil
	s.doc.SelectedID = 0
	win.ReleaseCapture()
	s.annDirty = true
	s.invalidateAll()
}

func (s *interactiveSession) startTextEditing(it *annotate.Item) {
	if it == nil {
		return
	}
	if s.typingText && s.draftItem != nil && s.draftItem != it {
		s.commitTextAnnotation()
	}
	s.doc.SelectedID = it.ID
	s.draftItem = it
	s.typingText = true
	s.caretOn = true
	s.textEdit.SetText(it.Text)
	annotate.SyncTextItemBounds(it)
	host.SetIMEEnabled(uintptr(s.hwnd), true)
	procSetTimer.Call(uintptr(s.hwnd), sessCaretTimerID, 520, 0)
	s.annDirty = true
	s.invalidateAll()
}

func (s *interactiveSession) placeTextCaretAt(lx, ly float32) {
	if s.draftItem == nil {
		return
	}
	r := s.draftItem.Rect.Normalized()
	pad := s.draftItem.TextBgPad
	if !s.draftItem.TextBg || pad <= 0 {
		pad = 4
	}
	lineH := s.draftItem.FontSize * 1.32
	relY := ly - (r.Y + pad)
	relX := lx - (r.X + pad + 2)
	lines := strings.Split(s.textEdit.String(), "\n")
	lineIdx := 0
	if lineH > 0 && len(lines) > 1 {
		lineIdx = max(0, min(len(lines)-1, int(relY/lineH)))
	}
	lineRunes := []rune(lines[lineIdx])
	bestCol := len(lineRunes)
	var acc float32
	for i, ch := range lineRunes {
		adv := annotate.RuneAdvanceWidth(ch, s.draftItem.FontSize, s.draftItem.Bold)
		if relX < acc+adv*0.5 {
			bestCol = i
			break
		}
		acc += adv
	}
	idx := 0
	for i := 0; i < lineIdx; i++ {
		idx += len([]rune(lines[i])) + 1 // +1 for '\n'
	}
	s.textEdit.Cursor = min(len(s.textEdit.Runes), idx+bestCol)
	s.caretOn = true
}

func (s *interactiveSession) syncTextDraft() {
	if s.typingWatermark {
		if s.doc.Watermark == nil {
			wm := annotate.DefaultWatermarkSpec()
			wm.Color = s.toolColor
			s.doc.Watermark = &wm
		}
		s.doc.Watermark.Text = s.textEdit.DisplayString()
		s.caretOn = true
		s.annDirty = true
		s.invalidateAll()
		return
	}
	if s.draftItem == nil {
		return
	}
	s.draftItem.Text = s.textEdit.DisplayString()
	annotate.SyncTextItemBounds(s.draftItem)
	s.caretOn = true
	s.annDirty = true
	s.invalidateAll()
}

func (s *interactiveSession) onChar(r rune) {
	if r < 0x20 || (!s.typingWatermark && s.draftItem == nil) {
		return
	}
	s.textEdit.InsertChar(r)
	s.syncTextDraft()
}

func (s *interactiveSession) deleteActiveTextDraft() {
	procKillTimer.Call(uintptr(s.hwnd), sessCaretTimerID)
	host.CancelIMEComposition(uintptr(s.hwnd))
	host.SetIMEEnabled(uintptr(s.hwnd), false)
	s.textEdit.ClearIME()
	if s.draftItem != nil {
		s.doc.Delete(s.draftItem.ID)
	}
	s.typingText = false
	s.textPressInBox = false
	s.textDraggingBox = false
	s.caretOn = false
	s.draftItem = nil
	s.hotGizmoPart = annotate.GizmoNone
	s.textEdit.SetText("")
	s.annDirty = true
	s.invalidateAll()
}

var watermarkPresets = []string{
	"SnipGlyph $yyyy-MM-dd$",
	"机密 · 严禁外传",
	"内部资料 仅供参考",
	"已审核 $yyyy-MM-dd$",
}

func (s *interactiveSession) startWatermarkEditing() {
	if s.typingText {
		s.commitTextAnnotation()
	}
	if s.doc.Watermark == nil {
		wm := annotate.DefaultWatermarkSpec()
		if strings.TrimSpace(s.opts.WatermarkText) != "" {
			wm.Text = s.opts.WatermarkText
		} else {
			wm.Text = watermarkPresets[0]
		}
		wm.Color = s.toolColor
		s.doc.Watermark = &wm
	}
	s.typingWatermark = true
	s.caretOn = true
	s.textEdit.SetText(s.doc.Watermark.Text)
	host.SetIMEEnabled(uintptr(s.hwnd), true)
	if !s.propPanelR.Empty() {
		host.SetIMECaret(uintptr(s.hwnd), int32(s.propPanelR.Left+int(16*s.scale)), int32(s.propPanelR.Top), max(18, int32(s.propPanelR.Dy())))
	}
	procSetTimer.Call(uintptr(s.hwnd), sessCaretTimerID, 520, 0)
	s.annDirty = true
	s.invalidateAll()
}

func (s *interactiveSession) commitWatermarkEdit() {
	if !s.typingWatermark {
		return
	}
	procKillTimer.Call(uintptr(s.hwnd), sessCaretTimerID)
	host.CancelIMEComposition(uintptr(s.hwnd))
	host.SetIMEEnabled(uintptr(s.hwnd), false)
	s.textEdit.ClearIME()
	finalTxt := s.textEdit.String()
	if s.doc.Watermark != nil {
		s.doc.Watermark.Text = finalTxt
		if strings.TrimSpace(finalTxt) != "" {
			s.opts.WatermarkText = finalTxt
			if s.opts.OnWatermarkTextChange != nil {
				s.opts.OnWatermarkTextChange(finalTxt)
			}
		}
	}
	s.typingWatermark = false
	s.caretOn = false
	s.textEdit.SetText("")
	s.annDirty = true
	s.invalidateAll()
}

func (s *interactiveSession) cycleWatermarkPreset() {
	if s.typingWatermark {
		s.commitWatermarkEdit()
	}
	if s.doc.Watermark == nil {
		wm := annotate.DefaultWatermarkSpec()
		wm.Color = s.toolColor
		s.doc.Watermark = &wm
	}
	s.wmPresetIdx = (s.wmPresetIdx + 1) % len(watermarkPresets)
	txt := watermarkPresets[s.wmPresetIdx]
	s.doc.Watermark.Text = txt
	s.opts.WatermarkText = txt
	if s.opts.OnWatermarkTextChange != nil {
		s.opts.OnWatermarkTextChange(txt)
	}
	s.annDirty = true
	s.showToast(i18n.Tr("图章内容: ") + txt)
	s.invalidateAll()
}

func (s *interactiveSession) commitTextAnnotation() {
	procKillTimer.Call(uintptr(s.hwnd), sessCaretTimerID)
	host.CancelIMEComposition(uintptr(s.hwnd))
	host.SetIMEEnabled(uintptr(s.hwnd), false)
	s.textEdit.ClearIME()
	if s.draftItem != nil {
		finalTxt := s.textEdit.String()
		s.draftItem.Text = finalTxt
		if strings.TrimSpace(finalTxt) == "" {
			s.doc.Delete(s.draftItem.ID)
		} else {
			annotate.SyncTextItemBounds(s.draftItem)
			s.doc.SelectedID = s.draftItem.ID
		}
	}
	s.typingText = false
	s.textPressInBox = false
	s.textDraggingBox = false
	s.caretOn = false
	s.draftItem = nil
	s.textEdit.SetText("")
	s.annDirty = true
	s.invalidateAll()
}

func (s *interactiveSession) applyPickedColor(col color.NRGBA) {
	if s.activeTool == annotate.ToolHighlighter {
		s.hlColor = col
	} else {
		s.toolColor = col
	}
	if s.activeTool == annotate.ToolWatermark && s.doc.Watermark != nil {
		s.doc.Watermark.Color = col
		s.annDirty = true
	}
	if sel := s.doc.Selected(); sel != nil {
		sel.Color = col
		s.annDirty = true
	}
	if s.typingText && s.draftItem != nil {
		s.draftItem.Color = col
		s.annDirty = true
	}
}

func (s *interactiveSession) nudgeSelection(vk uint32, ctrl, shift bool) {
	if s.sel.Empty() {
		return
	}
	r := s.sel
	switch {
	case shift:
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
	case ctrl:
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
	default:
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
		winapi.SetCursorPos.
			Call(uintptr(int(pt.X)+dx), uintptr(int(pt.Y)+dy))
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
		s.showToast(i18n.Tr("无历史选区记录"))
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
		s.showToast(i18n.Trf("选区历史 %d/%d", s.rectHistIdx+1, len(rects)))
		s.invalidateAll()
	}
}

// cloneLastRegionAtCursor clones the most recent captured selection's dimensions centered
// at the current cursor position (clamped to the virtual screen bounds).
func (s *interactiveSession) cloneLastRegionAtCursor() {
	rects := GlobalHistory.Rects()
	if len(rects) == 0 {
		s.showToast(i18n.Tr("无历史选区记录"))
		return
	}
	last := rects[len(rects)-1]
	w, h := last.Dx(), last.Dy()
	if w < 4 || h < 4 {
		return
	}
	cx := s.mouseX
	cy := s.mouseY
	left := max(0, min(s.f.w-w, cx-w/2))
	top := max(0, min(s.f.h-h, cy-h/2))
	r := Rect{Left: left, Top: top, Right: left + w, Bottom: top + h}.Intersect(Rect{0, 0, s.f.w, s.f.h})
	if !r.Empty() {
		s.setSel(r, false)
		s.stage = stageAdjusting
		s.showToast(i18n.Tr("已在指针位置克隆上次选区"))
		s.invalidateAll()
	}
}

func (s *interactiveSession) stepShotHistory(delta int) {
	shots := GlobalHistory.Shots()
	if len(shots) == 0 {
		s.showToast(i18n.Tr("无历史截图记录"))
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
		var pix []byte
		if r.Dx() == rec.Bounds.Dx() && r.Dy() == rec.Bounds.Dy() {
			pix = rec.Pixels()
		}
		if len(pix) >= rec.Bounds.Dx()*rec.Bounds.Dy()*4 {
			s.historyOverrideImg = BGRAToNRGBA(pix, rec.Bounds.Dx(), rec.Bounds.Dy(), true)
		} else {
			s.historyOverrideImg = nil
		}
		s.setSel(r, false)
		s.annBaseImg = nil
		s.annDirty = true
		s.stage = stageAdjusting
		s.showToast(i18n.Trf("已恢复冻结截图历史 %d/%d", s.shotHistIdx+1, len(shots)))
		s.invalidateAll()
	}
}

func (s *interactiveSession) refreshScreenFrame() {
	// Element boxes were snapshotted against the old frame.
	s.uia.invalidate()
	// Zero-flicker in-place recapture: the overlay is excluded from capture just for the
	// grab, so it never blinks locally yet stays visible to RustDesk / screen sharing.
	if nf, ok, err := grabBehind(s.hwnd, s.vs); ok {
		if err == nil && nf != nil {
			s.historyOverrideImg = nil
			old := s.f
			s.f = nf
			old.close()
			s.annDirty = true
			s.triggerAsyncQR()
			s.invalidateAll()
			win.UpdateWindow(s.hwnd)
		}
		return
	}
	win.ShowWindow(s.hwnd, win.SW_HIDE)
	host.DwmFlush()
	nf, err := grab(s.vs)
	if err == nil && nf != nil {
		old := s.f
		s.f = nf
		old.close()
		s.annDirty = true
		s.triggerAsyncQR()
	}
	win.ShowWindow(s.hwnd, win.SW_SHOW)
	win.SetForegroundWindow(s.hwnd)
	s.invalidateAll()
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
		pt := image.Pt((r.Left+r.Right)/2, (r.Top+r.Bottom)/2)
		if err == nil && len(hits) > 0 {
			txt = hits[0].Text
			if len(hits[0].Points) > 0 {
				var sx, sy float32
				for _, p := range hits[0].Points {
					sx += p[0]
					sy += p[1]
				}
				n := float32(len(hits[0].Points))
				pt = image.Pt(r.Left+int(sx/n), r.Top+int(sy/n))
			}
		}
		s.qrMu.Lock()
		s.qrText = txt
		s.qrRect = r
		s.qrPoint = pt
		if txt == "" {
			s.qrBubbleOpen = false
		}
		s.qrMu.Unlock()
		if txt != "" && s.hwnd != 0 {
			win.InvalidateRect(s.hwnd, nil, false)
		}
	}()
}

func (s *interactiveSession) getQRHit() (string, image.Point, bool) {
	s.qrMu.Lock()
	defer s.qrMu.Unlock()
	return s.qrText, s.qrPoint, s.qrBubbleOpen
}

func (s *interactiveSession) getQRText() string {
	s.qrMu.Lock()
	defer s.qrMu.Unlock()
	return s.qrText
}

func (s *interactiveSession) pixelAt(mx, my int) color.NRGBA {
	if s.f == nil || s.f.w <= 0 || s.f.h <= 0 {
		return color.NRGBA{0, 0, 0, 255}
	}
	mx = min(max(mx, 0), s.f.w-1)
	my = min(max(my, 0), s.f.h-1)
	if !s.sel.Empty() && s.sel.Contains(mx, my) {
		rx, ry := mx-s.sel.Left, my-s.sel.Top
		if s.annWorkImg != nil && !s.annDirty && s.annBaseRect == s.sel &&
			rx >= 0 && rx < s.annWorkImg.Bounds().Dx() && ry >= 0 && ry < s.annWorkImg.Bounds().Dy() {
			return s.annWorkImg.NRGBAAt(rx, ry)
		}
		if s.historyOverrideImg != nil &&
			rx >= 0 && rx < s.historyOverrideImg.Bounds().Dx() && ry >= 0 && ry < s.historyOverrideImg.Bounds().Dy() {
			return s.historyOverrideImg.NRGBAAt(rx, ry)
		}
	}
	idx := (my*s.f.w + mx) * 4
	return color.NRGBA{R: s.f.pix[idx+2], G: s.f.pix[idx+1], B: s.f.pix[idx], A: 255}
}

func (s *interactiveSession) colorUnderCursor() color.NRGBA {
	if !s.hasMouse || s.f == nil {
		return color.NRGBA{0, 0, 0, 255}
	}
	return s.pixelAt(s.mouseX, s.mouseY)
}

func (s *interactiveSession) toggleColorPickMode() {
	if s.typingText {
		s.commitTextAnnotation()
	}
	if s.typingWatermark {
		s.commitWatermarkEdit()
	}
	s.colorPickMode = !s.colorPickMode
	if s.colorPickMode {
		s.showToast(i18n.Tr("选色模式: 左键或 C 复制色值 · Shift 切格式 · WASD 微调 · Esc 退出"))
	} else {
		s.showToast(i18n.Tr("已退出选色模式"))
	}
	s.invalidateAll()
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
	return fmt.Sprintf("#%02X%02X%02X", c.R, c.G, c.B)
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
	if s.anyPanelContains(s.mouseX, s.mouseY) {
		return false
	}
	if s.colorPickMode || s.opts.LoupeMode == "always" {
		return true
	}
	// Always show loupe during PreSelect AND whenever actively dragging selection/handles!
	if s.stage == stagePreSelect || (s.pressed && s.dragging && s.activeHandle != handleMove) {
		return true
	}
	return keyDown(win.VK_MENU)
}

func (s *interactiveSession) showToast(msg string) {
	s.toastMsg = msg
	s.toastUntil = time.Now().Add(1600 * time.Millisecond)
}

func (s *interactiveSession) setSel(r Rect, animate bool) {
	if r == s.sel {
		return
	}
	// Keep existing drawn annotations locked onto the same underlying screen pixels when selection moves!
	if s.stage != stagePreSelect && !s.sel.Empty() && !r.Empty() && (s.sel.Left != r.Left || s.sel.Top != r.Top) {
		s.doc.TranslateAll(float32(s.sel.Left-r.Left), float32(s.sel.Top-r.Top))
	}
	s.sel = r
	if !r.Empty() && s.needsCompositedPreview(r.Add(-s.vs.Left, -s.vs.Top)) {
		s.annDirty = true
	}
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

// hudFadeDur is how long the HUD takes to fade out of a drag's way and back.
const hudFadeDur = 120 * time.Millisecond

// hudDrawOpacity eases the HUD toward hudOpacityTarget over hudFadeDur, so the toolbars
// fade out of the way of a drag and back instead of blinking.
func (s *interactiveSession) hudDrawOpacity() float32 {
	target := s.hudOpacityTarget()
	if !s.hudAlphaInit {
		s.hudAlpha.SetImmediate(target)
		s.hudAlphaInit = true
	}
	s.hudAlpha.To(target, hudFadeDur, motion.FluentDecel, s.th == nil || s.th.ReducedMotion)
	v, active := s.hudAlpha.Sample(time.Now())
	if active {
		s.startAnimTimer()
	}
	return v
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
	_, a5 := s.hudAlpha.Sample(now)
	s.invalidateAll()
	if !a1 && !a2 && !a3 && !a4 && !a5 {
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
	if s.typingWatermark {
		s.commitWatermarkEdit()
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

// ---------- Painting (Frozen Frame + Pre-Captured Cursor + Annotations + Vector Icon Toolbar + Loupe) ----------

func (s *interactiveSession) needsCompositedPreview(r Rect) bool {
	if s.historyOverrideImg != nil || len(s.doc.Items) > 0 || s.doc.Watermark != nil || len(s.doc.AutoTargets) > 0 {
		return true
	}
	if s.showCursor && s.frozenCur != nil {
		sr := r.Add(s.vs.Left, s.vs.Top)
		cx := s.frozenCur.ScreenX - s.frozenCur.HotspotX
		cy := s.frozenCur.ScreenY - s.frozenCur.HotspotY
		curR := Rect{cx, cy, cx + 64, cy + 64}
		if !sr.Intersect(curR).Empty() {
			return true
		}
	}
	return false
}

func (s *interactiveSession) ensureAnnBitmap(ref win.HDC, r Rect) {
	if r.Empty() || (!s.annDirty && s.annBaseRect == r && s.annShowCursor == s.showCursor && s.annDib.dc != 0) {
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
	if s.annBaseImg == nil || s.annBaseRect != r || s.annShowCursor != s.showCursor {
		if s.historyOverrideImg != nil && s.historyOverrideImg.Bounds().Dx() == r.Dx() && s.historyOverrideImg.Bounds().Dy() == r.Dy() {
			s.annBaseImg = cloneNRGBA(s.historyOverrideImg)
		} else {
			s.annBaseImg = s.f.cropToNRGBA(s.annBaseImg, r)
			if s.showCursor && s.frozenCur != nil {
				blendFrozenCursor(s.annBaseImg, r.Add(s.vs.Left, s.vs.Top), s.frozenCur)
			}
		}
		s.annBaseRect = r
		s.annShowCursor = s.showCursor
	}
	s.annWorkImg = annotate.CompositeInto(s.annWorkImg, s.annBaseImg, s.doc, annotate.RenderOptions{
		IncludeWatermark: true,
		Now:              time.Now(),
	})
	NRGBAToBGRAInto(s.annDib.pix, s.annWorkImg)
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
			if s.needsCompositedPreview(dispSel) {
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
			cv := gfx.NewCanvasFromDC(s.d2dFactory, s.roundStroke, &s.rt.ID2D1DeviceContext, s.brush, float32(r.Dx()), float32(r.Dy()), 96.0)

			if keyDown(win.VK_MENU) && s.hasMouse {
				s.drawGuides(dispSel, ox, oy)
			}
			if !dispSel.Empty() {
				s.drawSelectionFrame(dispSel.Add(ox, oy))
				if s.showGrid {
					s.drawRuleOfThirds(dispSel.Add(ox, oy))
				}
				s.drawSelectedAnnotationGizmo(cv, dispSel, ox, oy)
				s.drawSerialCursorPreview(cv, dispSel, ox, oy)
				s.drawActiveTextCaretBox(cv, dispSel, ox, oy)
			}
			s.drawPolyPreviews(ox, oy)

			if s.activeTool == annotate.ToolAutoMosaic && !dispSel.Empty() {
				s.drawAutoMosaicBoxes(dispSel, ox, oy)
			}

			// Live brush radius ring preview for Pencil / Highlighter / Mosaic-Brush / Eraser-Brush!
			if ok, rad := s.isBrushToolActive(); ok && s.hasMouse && dispSel.Contains(s.mouseX, s.mouseY) && !s.anyPanelContains(s.mouseX, s.mouseY) {
				bx, by := float32(s.mouseX+ox), float32(s.mouseY+oy)
				cv.StrokeCircle(bx, by, rad+1, gfx.RGBA(0, 0, 0, 0.72), 1)
				cv.StrokeCircle(bx, by, rad, gfx.RGBA(255, 255, 255, 0.92), 1)
			}

			// Reset UI layout hit targets
			s.infoButtons = s.infoButtons[:0]
			s.toolbarButtons = s.toolbarButtons[:0]
			s.styleButtons = s.styleButtons[:0]
			s.popButtons = s.popButtons[:0]
			s.infoPanelR = Rect{}
			s.tbPanelR = Rect{}
			s.propPanelR = Rect{}
			s.popPanelR = Rect{}

			if !dispSel.Empty() && s.showHUD {
				s.drawHUDStack(cv, dispSel, ox, oy)
			}

			if s.modeSwitcherOn {
				s.drawModeSwitcherHUD(ox, oy)
			}
			if s.showHints {
				s.drawShortcutCheatSheet(ox, oy)
			}
			if s.shouldShowLoupe() {
				s.drawColorLoupe(ox, oy)
			}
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
	if tf == nil || txt == "" || s.dwFactory == nil || c.A <= 0 {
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

func (s *interactiveSession) measureTextWidth(txt string, tf *com.IDWriteTextFormat) float32 {
	if tf == nil || txt == "" || s.dwFactory == nil {
		return float32(len([]rune(txt))) * 12 * s.scale
	}
	u16 := utf16.Encode([]rune(txt))
	tl, err := s.dwFactory.CreateTextLayoutUTF16(u16, tf, 1000, 64)
	if err != nil || tl == nil {
		return float32(len([]rune(txt))) * 12 * s.scale
	}
	defer com.Release(&tl)
	m, err := tl.GetMetrics()
	if err != nil {
		return float32(len([]rune(txt))) * 12 * s.scale
	}
	return m.WidthIncludingTrailingWhitespace
}

func (s *interactiveSession) drawSelectionFrame(r Rect) {
	accent := s.accent()
	t := float32(s.border)
	outer := com.D2D1_RECT_F{Left: float32(r.Left) - t - 0.5, Top: float32(r.Top) - t - 0.5, Right: float32(r.Right) + t + 0.5, Bottom: float32(r.Bottom) + t + 0.5}
	s.setColor(gfx.RGBA(0, 0, 0, 0.45))
	s.rt.DrawRectangle(&outer, s.brush, 1.0, nil)

	accentR := com.D2D1_RECT_F{Left: float32(r.Left) - t*0.5, Top: float32(r.Top) - t*0.5, Right: float32(r.Right) + t*0.5, Bottom: float32(r.Bottom) + t*0.5}
	s.setColor(accent)
	s.rt.DrawRectangle(&accentR, s.brush, t, nil)

	// In PreSelect default highlight: crisp 2 DIP #0485F7 border ONLY (clean auto-snap highlight!).
	// Once locked (Adjusting / Annotating): show 8 white-filled #0485F7 resize handles (hiding midpoints on tiny selections).
	if s.stage != stagePreSelect {
		hr := 4.0 * s.scale
		mx, my := float32(r.Left+r.Right)/2, float32(r.Top+r.Bottom)/2
		tiny := r.Dx() < int(36*s.scale) || r.Dy() < int(36*s.scale)
		var pts [][2]float32
		if tiny {
			pts = [][2]float32{
				{float32(r.Left), float32(r.Top)},
				{float32(r.Right), float32(r.Top)},
				{float32(r.Right), float32(r.Bottom)},
				{float32(r.Left), float32(r.Bottom)},
			}
		} else {
			pts = [][2]float32{
				{float32(r.Left), float32(r.Top)}, {mx, float32(r.Top)}, {float32(r.Right), float32(r.Top)},
				{float32(r.Right), my}, {float32(r.Right), float32(r.Bottom)}, {mx, float32(r.Bottom)},
				{float32(r.Left), float32(r.Bottom)}, {float32(r.Left), my},
			}
		}
		for _, p := range pts {
			el := com.D2D1_ELLIPSE{Point: com.D2D1_POINT_2F{X: p[0], Y: p[1]}, RadiusX: hr, RadiusY: hr}
			s.setColor(gfx.Hex(0xFFFFFF, 1))
			s.rt.FillEllipse(&el, s.brush)
			s.setColor(accent)
			s.rt.DrawEllipse(&el, s.brush, 1.6*s.scale, nil)
		}
	}
}

func (s *interactiveSession) itemGizmoBoxScreen(it *annotate.Item) gfx.Rect {
	if it == nil || s.sel.Empty() {
		return gfx.Rect{}
	}
	b := annotate.ItemGizmoBounds(it)
	pad := 4.0 * s.scale
	if it.Tool == annotate.ToolText {
		if it.TextBg {
			pad = 3.0 * s.scale
		} else {
			pad = 1.5 * s.scale
		}
	}
	return gfx.Rect{
		X: float32(s.sel.Left) + b.X - pad,
		Y: float32(s.sel.Top) + b.Y - pad,
		W: b.W + pad*2,
		H: b.H + pad*2,
	}
}

func (s *interactiveSession) computeHotGizmoPart(x, y int) annotate.GizmoPart {
	if s.sel.Empty() || s.colorPickMode {
		return annotate.GizmoNone
	}
	lx, ly := float32(x-s.sel.Left), float32(y-s.sel.Top)
	cornerTol := 8.5 * s.scale
	borderTol := 6.5 * s.scale
	if s.typingText && s.draftItem != nil {
		boxScreen := s.itemGizmoBoxScreen(s.draftItem)
		if annotate.HitTestGizmoDeleteDIP(boxScreen, s.scale, 0, float32(x), float32(y)) {
			return annotate.GizmoDelete
		}
		box := annotate.ItemGizmoBounds(s.draftItem)
		return annotate.HitTestGizmo(box, lx, ly, cornerTol, borderTol)
	}
	if !s.drawingAnn {
		if sel := s.doc.Selected(); sel != nil {
			boxScreen := s.itemGizmoBoxScreen(sel)
			if annotate.HitTestGizmoDeleteDIP(boxScreen, s.scale, 0, float32(x), float32(y)) {
				return annotate.GizmoDelete
			}
			box := annotate.ItemGizmoBounds(sel)
			return annotate.HitTestGizmo(box, lx, ly, cornerTol, borderTol)
		}
	}
	return annotate.GizmoNone
}

func (s *interactiveSession) drawSelectedAnnotationGizmo(cv *gfx.Canvas, sel Rect, ox, oy int) {
	it := s.doc.Selected()
	if it == nil || s.drawingAnn || (s.typingText && s.draftItem == it) {
		return
	}
	b := annotate.ItemGizmoBounds(it)
	if b.W <= 0 && b.H <= 0 {
		return
	}
	pad := 4.0 * s.scale
	if it.Tool == annotate.ToolText {
		if it.TextBg {
			pad = 3.0 * s.scale
		} else {
			pad = 1.5 * s.scale
		}
	}
	boxR := gfx.Rect{
		X: float32(sel.Left+ox) + b.X - pad,
		Y: float32(sel.Top+oy) + b.Y - pad,
		W: b.W + pad*2,
		H: b.H + pad*2,
	}
	annotate.DrawSelectionGizmo(cv, boxR, s.scale, s.hotGizmoPart, it.Tool == annotate.ToolText)
}

func (s *interactiveSession) drawSerialCursorPreview(cv *gfx.Canvas, sel Rect, ox, oy int) {
	if s.stage != stageAnnotating || s.activeTool != annotate.ToolSerial || s.drawingAnn || s.typingText || !s.hasMouse || !sel.Contains(s.mouseX, s.mouseY) {
		return
	}
	diam := max(26*s.scale, s.strokeWidth*5.2*s.scale)
	r := diam * 0.5
	cx := float32(s.mouseX + ox)
	cy := float32(s.mouseY + oy)
	col := gfx.RGBA(s.toolColor.R, s.toolColor.G, s.toolColor.B, 0.52)
	cv.FillCircle(cx, cy, r, col)
	cv.StrokeCircle(cx, cy, r, gfx.RGBA(255, 255, 255, 0.72), max(1, 1.5*s.scale))
	lbl := fmt.Sprintf("%d", max(1, s.serialNext))
	cv.DrawText(lbl, gfx.Rect{X: cx - r, Y: cy - r, W: diam, H: diam},
		gfx.TextStyle{Family: theme.Current().FontSans, Size: max(11, r*0.95), Weight: theme.LabelWeight, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Tabular: true},
		gfx.RGBA(255, 255, 255, 0.88))
}

func (s *interactiveSession) drawActiveTextCaretBox(cv *gfx.Canvas, sel Rect, ox, oy int) {
	if !s.typingText || s.draftItem == nil {
		return
	}
	b := annotate.ItemGizmoBounds(s.draftItem)
	pad := 1.5 * s.scale
	if s.draftItem.TextBg {
		pad = 3.0 * s.scale
	}
	boxR := gfx.Rect{
		X: float32(sel.Left+ox) + b.X - pad,
		Y: float32(sel.Top+oy) + b.Y - pad,
		W: b.W + pad*2,
		H: b.H + pad*2,
	}
	cx, cy, lh := annotate.DrawInlineTextEditorOverlay(cv, s.draftItem, boxR, s.scale, &s.textEdit, s.caretOn, s.hotGizmoPart)
	clientX := int32(cx - float32(ox))
	clientY := int32(cy - float32(oy))
	host.SetIMECaret(uintptr(s.hwnd), clientX, clientY, max(16, int32(lh)))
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
		col := s.accent().WithAlpha(0.95)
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
			col = gfx.RGBA(34, 197, 94, 0.95)
		case hovered && !tgt.Masked:
			col = gfx.RGBA(239, 68, 68, 0.95)
		default:
			col = gfx.RGBA(59, 130, 246, 0.78)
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
	if s.autoBoxDrag {
		b := annotate.RectF{
			X: s.autoBoxStart.X,
			Y: s.autoBoxStart.Y,
			W: s.autoBoxCur.X - s.autoBoxStart.X,
			H: s.autoBoxCur.Y - s.autoBoxStart.Y,
		}.Normalized()
		dr := com.D2D1_RECT_F{
			Left:   float32(sel.Left+ox) + b.X,
			Top:    float32(sel.Top+oy) + b.Y,
			Right:  float32(sel.Left+ox) + b.X + b.W,
			Bottom: float32(sel.Top+oy) + b.Y + b.H,
		}
		s.setColor(s.accent().WithAlpha(0.22))
		s.rt.FillRectangle(&dr, s.brush)
		s.setColor(s.accent().WithAlpha(0.95))
		s.rt.DrawRectangle(&dr, s.brush, 1.5*s.scale, nil)
	}
}

func (s *interactiveSession) monitorForPoint(x, y int) Rect {
	for _, m := range s.lay.monitors {
		if m.Contains(x, y) {
			return m
		}
	}
	if len(s.lay.monitors) > 0 {
		return s.lay.monitors[0]
	}
	return Rect{0, 0, s.f.w, s.f.h}
}

func (s *interactiveSession) monitorForRect(sel Rect) Rect {
	if sel.Empty() {
		return s.monitorForPoint(s.mouseX, s.mouseY)
	}
	bestArea := -1
	var best Rect
	for _, m := range s.lay.monitors {
		inter := sel.Intersect(m)
		if a := inter.area(); a > bestArea {
			bestArea = a
			best = m
		}
	}
	if bestArea > 0 {
		return best
	}
	return s.monitorForPoint(s.mouseX, s.mouseY)
}

func (s *interactiveSession) hitTestBorderHandleOnly(x, y int) dragHandle {
	r := s.sel
	if r.Empty() {
		return handleNone
	}
	tol := max(6, int(7*s.scale))
	near := func(ax, ay int) bool { return abs(x-ax) <= tol && abs(y-ay) <= tol }
	tiny := r.Dx() < int(36*s.scale) || r.Dy() < int(36*s.scale)
	mx, my := (r.Left+r.Right)/2, (r.Top+r.Bottom)/2
	switch {
	case near(r.Left, r.Top):
		return handleNW
	case near(r.Right, r.Top):
		return handleNE
	case near(r.Right, r.Bottom):
		return handleSE
	case near(r.Left, r.Bottom):
		return handleSW
	case !tiny && near(mx, r.Top):
		return handleN
	case !tiny && near(r.Right, my):
		return handleE
	case !tiny && near(mx, r.Bottom):
		return handleS
	case !tiny && near(r.Left, my):
		return handleW
	}
	return handleNone
}

func (s *interactiveSession) hitTestHandle(x, y int) dragHandle {
	r := s.sel
	if r.Empty() {
		return handleNone
	}
	// On compact selections, prioritize interior move inside inset border so handles don't hijack 100% of area.
	inset := max(3, int(4*s.scale))
	if r.Dx() >= int(16*s.scale) && r.Dy() >= int(16*s.scale) && r.Dx() < int(36*s.scale) && r.Outset(-inset).Contains(x, y) {
		return handleMove
	}
	if h := s.hitTestBorderHandleOnly(x, y); h != handleNone {
		return h
	}
	// Also allow dragging anywhere along the 4 border edges (±5 DIP).
	edgeTol := max(4, int(5*s.scale))
	if y >= r.Top-edgeTol && y <= r.Bottom+edgeTol {
		if abs(x-r.Left) <= edgeTol {
			return handleW
		}
		if abs(x-r.Right) <= edgeTol {
			return handleE
		}
	}
	if x >= r.Left-edgeTol && x <= r.Right+edgeTol {
		if abs(y-r.Top) <= edgeTol {
			return handleN
		}
		if abs(y-r.Bottom) <= edgeTol {
			return handleS
		}
	}
	if r.Contains(x, y) {
		return handleMove
	}
	return handleNone
}

func effectLabel(e VisualEffect) string {
	switch e {
	case EffectShadow:
		return i18n.Tr("阴影")
	case EffectBorder:
		return i18n.Tr("边框")
	default:
		return i18n.Tr("无特效")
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
	hw, _, _ := winapi.WindowFromPoint.Call(ptPacked)
	if hw == 0 || win.HWND(hw) == ignore {
		return 0
	}
	root, _, _ := winapi.GetAncestor.Call(hw, 2)
	if root != 0 {
		return win.HWND(root)
	}
	return win.HWND(hw)
}
