//go:build windows

package pin

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"github.com/tailscale/win"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"

	"SnipGlyph/internal/annotate"
	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/colorpick"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/native"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/shellexec"
	"SnipGlyph/internal/viewer"
	"SnipGlyph/internal/winapi"
	"SnipGlyph/internal/winclip"
)

type pinBarHit struct {
	id       string
	tip      string
	hk       string
	rect     gfx.Rect
	tool     annotate.ToolKind
	isColor  bool
	swatch   color.NRGBA
	disabled bool // still names itself on hover, but ignores clicks
}

// PinWindow is one GPU-composited floating pin window with default accent highlight
// border (toggled from the top item of the right-click menu), real DWM shadow, and an independent
// external floating vector-icon annotation bar.
type PinWindow struct {
	mgr *Manager
	rec *PinRecord
	win *host.Window

	// Image / Formula / Dynamic rendering state
	baseImg  *image.NRGBA
	compBuf  *image.NRGBA
	doc      *annotate.Document
	bmp      *com.ID2D1Bitmap1
	bmpEpoch uint64
	bmpDirty bool
	unsubGPU func()
	cachedW  int
	cachedH  int

	// Rich Text (Blitz 0.3) & Plain Text state
	htmlSess    *native.HTMLSession
	htmlDirty   bool
	htmlScale   uint32 // the document's scale, in hundredths, as the engine takes it
	richW       int    // DIP: the formatted text's size, under the drag header
	richH       int
	richTextH   int // DIP at 100%: the formatted text's whole height
	textSelect  bool
	htmlPressed bool    // selecting text in the formatted text, the button held
	textScroll  float32 // DIP at 100%: how far the text is scrolled
	plainTextH  float32 // DIP at 100%: the plain text's whole height, wrapped at plainWrap
	plainWrap   float32
	plain       plainText // the plain text as drawn, and its selection

	// Color & File cached metadata
	parsedColor color.NRGBA
	fileSizes   []string
	hotRow      int

	// Dynamic Pin animation state
	frames      []*image.NRGBA
	frameDelays []time.Duration
	frameIdx    int
	playing     bool
	playSpeed   float64
	lastTick    time.Time
	dynTimer    *time.Timer

	// Windows Live Window Pin state
	liveMirror *liveWindowMirror

	// Visual & Interactive states
	highlighted     bool // Default true on new pin; toggled via the first item of the right-click menu!
	hovered         bool
	prevZoom        float64
	prevOpacity     float64
	clickThrough    bool
	miniBar         *host.Window
	roiMode         bool
	roiRect         image.Rectangle
	ctrlDragPending bool
	ctrlDragX       float32
	ctrlDragY       float32
	roiDragging     bool
	roiStartX       float32
	// In-place zero-switch background OCR text selection & quick text markup mini-bar
	ocrSelectOn  bool
	ocrRunning   bool
	ocrReady     bool
	ocrGen       uint64
	ocrWords     []pinOCRWord
	ocrDragging  bool
	ocrAnchorIdx int
	ocrCurIdx    int
	ocrSelStart  int
	ocrSelEnd    int
	markupBar    *host.Window
	markupHits   []pinMarkupHit
	markupHot    string
	roiStartY    float32
	roiCurX      float32
	roiCurY      float32

	// In-place annotation mode + independent external floating icon toolbar
	annotating       bool
	annotBar         *host.Window
	annotTool        annotate.ToolKind
	annotColor       color.NRGBA
	annotStroke      float32
	annotDraft       *annotate.Item
	annotDraw        bool
	annotTyping      bool
	annotTextEdit    annotate.TextEditBuffer
	annotMoving      bool
	annotMoveLastX   float32
	annotMoveLastY   float32
	annotResizePart  annotate.GizmoPart
	annotResizeOrig  *annotate.Item
	annotResizeBox   annotate.RectF
	annotHotGizmo    annotate.GizmoPart
	annotPressX      float32
	annotPressY      float32
	annotWasSelected bool
	annotTextPress   bool
	annotTextDrag    bool
	barHits          []pinBarHit
	barHot           string

	// Dragging + Shake-to-hide-others + transient HUD toast
	dragging     bool
	inProgResize bool
	dragCurX     int
	dragCurY     int
	dragLastCurX int
	dragWinX     int
	dragWinY     int
	shakeDir     int
	shakeFlips   int
	shakeWindow  time.Time
	lockToast    time.Time
	xformUndo    []xformUndoEntry
	xformRedo    []xformUndoEntry
	cropBlobs    []string // blobs written by crops; the ones no longer shown go when the window does
	hudText      string
	hudUntil     time.Time

	// Focused window state & right-click long-drag 2-stage crop
	focused          bool
	rightDragPending bool
	rightDragStartX  float32
	rightDragStartY  float32
	cropDragActive   bool
	cropConfirm      bool
	cropBoxDIP       gfx.Rect
	cropOkRect       gfx.Rect
	cropCancelRect   gfx.Rect
}

func pinScalePx(dip, dpi int) int {
	if dpi <= 0 {
		dpi = 96
	}
	return int(float32(dip)*float32(dpi)/96.0 + 0.5)
}

func (m *Manager) spawnFromRecord(rec *PinRecord, img *image.NRGBA, doc *annotate.Document, liveSrc win.HWND, liveCrop capture.Rect) (*PinWindow, error) {
	th := theme.Current()
	if rec.Zoom <= 0 {
		rec.Zoom = 1.0
	}
	if rec.Opacity <= 0 {
		rec.Opacity = 1.0
	}
	if (doc == nil || len(doc.Items) == 0) && rec.AnnotJSON != "" {
		if loadedDoc, err := annotate.UnmarshalDocumentJSON(rec.AnnotJSON); err == nil && loadedDoc != nil {
			doc = loadedDoc
		}
	}
	if doc == nil {
		doc = annotate.NewDocument()
	}

	p := &PinWindow{
		mgr:         m,
		rec:         rec,
		baseImg:     img,
		doc:         doc,
		bmpDirty:    true,
		highlighted: true, // Default highlight frame on every newly created/restored pin!
		hotRow:      -1,
		annotColor:  annotate.DefaultCommonPalette()[0],
		annotStroke: 4,
		textSelect:  true,
		playing:     true,
		playSpeed:   1.0,
		lastTick:    time.Now(),
	}

	// Hydrate payload from disk/native engine.
	switch rec.Kind {
	case KindImage:
		if p.baseImg == nil && rec.BlobPath != "" {
			if loaded, err := loadImageFile(rec.BlobPath); err == nil {
				p.baseImg = loaded
			}
		}
		if p.baseImg != nil {
			rec.Width = p.baseImg.Bounds().Dx()
			rec.Height = p.baseImg.Bounds().Dy()
		}
	case KindColor:
		c, _ := colorpick.ParseColor(rec.TextBody)
		p.parsedColor = c
		if rec.Width < 200 {
			rec.Width, rec.Height = 236, 204
		}
	case KindFormula:
		p.rerenderFormula(1.0, true)
	case KindFile:
		p.fileSizes = make([]string, len(rec.Files))
		for i, fp := range rec.Files {
			szStr := i18n.Tr("文件夹")
			if st, err := os.Stat(fp); err == nil && !st.IsDir() {
				szStr = formatByteSize(st.Size())
			}
			p.fileSizes[i] = szStr
		}
	case KindDynamic:
		p.loadDynamicFrames(rec.BlobPath)
		if len(p.frames) > 0 {
			rec.Width = p.frames[0].Bounds().Dx()
			rec.Height = p.frames[0].Bounds().Dy()
		}
	case KindText:
		if p.openRichText(th.Dark) {
			rec.Width, rec.Height = p.richW, p.richH
		}
	}

	// Auto-shrink oversized pins to fit monitor comfortably.
	mon := capture.MonitorUnderCursorRect()
	maxW := max(240, int(float64(mon.Dx())*0.85))
	maxH := max(180, int(float64(mon.Dy())*0.85))
	w, h := p.targetWindowPx()
	if w > maxW || h > maxH {
		sc := min(float64(maxW)/float64(w), float64(maxH)/float64(h))
		rec.Zoom *= sc
		w, h = p.targetWindowPx()
	}

	backdrop := host.BackdropMica
	if rec.Kind == KindWindow {
		backdrop = host.BackdropTransparent
	}
	var err error
	p.win, err = host.NewWindow(host.WindowConfig{
		Title:       p.windowTitleText(),
		WidthDIP:    max(48, w),
		HeightDIP:   max(36, h),
		Frameless:   true,
		OwnedHidden: rec.TopMost || !m.opts.UnpinnedShowsTaskbar,
		TopMost:     rec.TopMost,
		Resizable:   !rec.Locked,
		// Below Windows' own minimum for resizable windows (about 136 DIP wide), which would
		// pad a short text or a small capture out to it.
		MinWidthDIP:  24,
		MinHeightDIP: 24,
		Backdrop:     backdrop,
		Dark:         th.Dark,
		Round:        host.RoundSmall,
		OnDropFiles:  func(paths []string) { _ = m.PinFiles(paths) },
		OnCloseRequest: func() bool {
			p.CloseToHistory()
			return false
		},
		OnEvent:  p.handleEvent,
		OnRender: p.render,
		OnDestroy: func() {
			if p.unsubGPU != nil {
				p.unsubGPU()
				p.unsubGPU = nil
			}
			p.stopDynamicTimer()
			p.closeMarkupBar()
			com.Release(&p.bmp)
			p.bmpEpoch = 0
			p.plain.close()
			if p.htmlSess != nil {
				_ = p.htmlSess.Close()
				p.htmlSess = nil
			}
			if p.liveMirror != nil {
				p.liveMirror.close()
				p.liveMirror = nil
			}
			p.closeMiniBar()
			p.closeAnnotBar()
			p.removeStaleCropBlobs()
		},
	})
	if err != nil {
		return nil, err
	}
	p.unsubGPU = host.OnGPUSuspend(p.releaseGPUBitmaps)

	p.inProgResize = true
	w, h = p.targetWindowPx()
	p.win.SetBoundsPx(rec.X, rec.Y, w, h)
	p.inProgResize = false
	p.syncWindowChrome()

	if rec.Kind == KindWindow && liveSrc != 0 {
		hideSrc := m.opts.HideSourceOnWin && !liveCrop.Empty()
		if lm, err := newLiveWindowMirror(win.HWND(p.win.HWND()), liveSrc, liveCrop, hideSrc); err == nil {
			p.liveMirror = lm
			lm.update(w, h, p.liveBorderInsetPx(), byte(rec.Opacity*255), true)
		}
	}

	m.registerPin(p)
	if rec.State == StateHidden {
		p.win.Hide()
	} else if rec.Opacity < 0.999 {
		p.win.Show(false)
		p.applyOpacity()
	} else {
		p.win.FadeShow(false, th.ReducedMotion)
	}
	if p.rec.Kind == KindImage && m.opts.AutoOCRSelect {
		p.ocrSelectOn = true
		if rec.State != StateHidden {
			p.triggerBackgroundOCR()
		}
	}
	return p, nil
}

func (p *PinWindow) targetWindowPx() (int, int) {
	baseW, baseH := p.rec.Width, p.rec.Height
	if p.roiMode && !p.roiRect.Empty() {
		baseW, baseH = p.roiRect.Dx(), p.roiRect.Dy()
	}
	dpi := 96
	if p.win != nil && !p.win.Closed() {
		dpi = p.win.DPI()
	}
	// Color, Text, and File pins store logical DIP dimensions; Image/Formula/Dynamic/Window are 1:1 physical pixels!
	scale := 1.0
	if p.rec.Kind == KindColor || p.rec.Kind == KindFile || p.rec.Kind == KindText {
		scale = float64(dpi) / 96.0
	}
	w := max(48, int(math.Round(float64(baseW)*p.rec.Zoom*scale)))
	h := max(36, int(math.Round(float64(baseH)*p.rec.Zoom*scale)))
	return w, h
}

// richText reports whether the pin shows its text formatted.
func (p *PinWindow) richText() bool {
	return p.rec.Kind == KindText && !p.rec.IgnoreFmt && p.htmlSess != nil
}

// openRichText starts the native document of a text pin shown formatted, unless it has
// one, and reports whether it has: it measures the document at richW by richH DIP.
func (p *PinWindow) openRichText(dark bool) bool {
	if p.htmlSess != nil {
		return true
	}
	if !richTextPin(p.rec.TextBody, p.rec.HTMLBody, p.rec.IgnoreFmt) {
		return false
	}
	isMD := strings.TrimSpace(p.rec.HTMLBody) == ""
	body := p.rec.TextBody
	if !isMD {
		body = themeHTML(p.rec.HTMLBody, dark)
	}
	sess, err := native.NewHTMLSession(body, isMD, textPinMaxW, 1.0, dark)
	if err != nil {
		return false
	}
	// As wide as its content and as tall, up to richTextPinMaxH. At scale 1 a CSS pixel is
	// a DIP.
	mw, mh, err := sess.Measure(textPinMaxW, 1.0)
	if err != nil {
		_ = sess.Close()
		return false
	}
	// Selected text highlighted as in a plain text pin.
	_ = sess.SetSelectionColor(colorRGBA(theme.Current().Palette.SelectionTextBg))
	p.htmlSess, p.htmlScale, p.htmlDirty = sess, 100, true
	p.richW = max(richTextPinMinW, mw)
	p.richH = min(richTextPinMaxH, max(24, mh+2))
	p.richTextH = mh
	return true
}

// colorRGBA packs c as 0xRRGGBBAA.
func colorRGBA(c gfx.Color) uint32 {
	b := func(v float32) uint32 { return uint32(math.Round(float64(min(1, max(0, v)) * 255))) }
	return b(c.R)<<24 | b(c.G)<<16 | b(c.B)<<8 | b(c.A)
}

// textOverflow returns how far, in DIP at 100%, a text pin's text runs past its window:
// how far it scrolls. Call it on the UI thread.
func (p *PinWindow) textOverflow() float32 {
	if p.rec.Kind != KindText || p.win == nil || p.win.Closed() {
		return 0
	}
	z := float32(p.rec.Zoom)
	if p.richText() {
		return max(0, float32(p.richTextH)-p.win.HeightDIP()/z)
	}
	wrap := max(20, p.win.WidthDIP()/z-2*textPinPad)
	if wrap != p.plainWrap {
		dev := host.Device()
		if dev == nil {
			return 0
		}
		text := strings.TrimRight(p.rec.TextBody, " \t\r\n")
		_, p.plainTextH = dev.MeasureText(text, plainTextStyle(theme.Current()), wrap, 1e6)
		p.plainWrap = wrap
	}
	return max(0, p.plainTextH+2*textPinPad-p.win.HeightDIP()/z)
}

// scrollText scrolls a text pin's text by dy DIP at 100%, within it.
func (p *PinWindow) scrollText(dy float32) {
	s := min(max(0, p.textScroll+dy), p.textOverflow())
	if s != p.textScroll {
		p.textScroll = s
		p.htmlDirty = true
		p.win.Invalidate()
	}
}

// drawTextScrollbar draws where the text of a text pin that scrolls is scrolled to, at the
// window's right edge below top.
func (p *PinWindow) drawTextScrollbar(c *gfx.Canvas, top, over float32, col gfx.Color) {
	w, h := c.Width(), c.Height()
	view := h - top
	content := view + over*float32(p.rec.Zoom)
	track := view - 6
	thumb := max(24, track*view/content)
	y := top + 3 + (track-thumb)*p.textScroll/over
	c.FillRoundedRect(gfx.Rect{X: w - 6, Y: y, W: 3, H: thumb}, 1.5, col)
}

// applyTheme shows the pin in theme th: its window, and what it drew in the old one.
func (p *PinWindow) applyTheme(th *theme.Theme) {
	if p.win == nil || p.win.Closed() {
		return
	}
	backdrop := host.BackdropMica
	if p.rec.Kind == KindWindow {
		backdrop = host.BackdropTransparent
	}
	p.win.SetTheme(th.Dark, backdrop, th.Palette.WindowBg)
	switch p.rec.Kind {
	case KindText:
		// The formatted text, adapted to the theme anew; the pin keeps its size.
		if p.htmlSess != nil {
			_ = p.htmlSess.Close()
			p.htmlSess, p.htmlPressed = nil, false
			p.openRichText(th.Dark)
		}
	case KindFormula:
		p.rerenderFormula(float32(p.rec.Zoom), false)
	}
	p.win.Invalidate()
}

// toggleIgnoreFmt shows the text of a text pin plain or formatted, and fits the pin to it.
func (p *PinWindow) toggleIgnoreFmt() {
	if p.rec.Kind != KindText {
		return
	}
	p.rec.IgnoreFmt = !p.rec.IgnoreFmt
	if p.openRichText(theme.Current().Dark) && !p.rec.IgnoreFmt {
		p.rec.Width, p.rec.Height = p.richW, p.richH
	} else {
		p.rec.Width, p.rec.Height = plainTextPinSize(p.rec.TextBody)
	}
	p.textScroll = 0
	p.htmlDirty = true
	p.setZoom(p.rec.Zoom)
	p.win.Invalidate()
}

// htmlPoint maps a point in the window, in DIP, to the formatted text's raster, as the
// engine takes pointer events.
func (p *PinWindow) htmlPoint(x, y float32) (int32, int32) {
	w, h := max(1, p.win.WidthDIP()), max(1, p.win.HeightDIP())
	return int32(x * float32(p.cachedW) / w), int32(y * float32(p.cachedH) / h)
}

// plainOrigin returns where the plain text is drawn in the window, in DIP.
func (p *PinWindow) plainOrigin() (x, y float32) {
	z := float32(p.rec.Zoom)
	return textPinPad * z, (textPinPad - p.textScroll) * z
}

// plainLaidOut lays the plain text out as it is drawn: at the pin's zoom, wrapped to the
// window. Call it on the UI thread.
func (p *PinWindow) plainLaidOut() *com.IDWriteTextLayout {
	z := float32(p.rec.Zoom)
	st := plainTextStyle(theme.Current())
	st.Size *= z
	return p.plain.laidOut(host.Device(), p.rec.TextBody, st, max(20, p.win.WidthDIP()-2*textPinPad*z))
}

// onText reports whether the point, in window DIP, is on a text pin's text: pressing there
// selects text, and pressing anywhere else moves the pin.
func (p *PinWindow) onText(x, y float32) bool {
	if p.rec.Kind != KindText || !p.textSelect || p.win == nil || p.win.Closed() {
		return false
	}
	if p.richText() {
		hx, hy := p.htmlPoint(x, y)
		hit, _ := p.htmlSess.HitText(hx, hy)
		return hit
	}
	pad := textPinPad * float32(p.rec.Zoom)
	if y < pad || y > p.win.HeightDIP()-pad || p.plainLaidOut() == nil {
		return false
	}
	ox, oy := p.plainOrigin()
	_, _, on := p.plain.hit(x-ox, y-oy)
	return on
}

// pressText starts selecting the text under the point, or with extend extends the
// selection to it, and reports whether there was text there.
func (p *PinWindow) pressText(x, y float32, extend bool) bool {
	if !p.onText(x, y) {
		return false
	}
	if p.richText() {
		hx, hy := p.htmlPoint(x, y)
		mods := uint32(0)
		if extend {
			mods = 1
		}
		_ = p.htmlSess.Pointer(native.PointerDown, hx, hy, 1, mods)
		p.htmlPressed, p.htmlDirty = true, true
	} else {
		ox, oy := p.plainOrigin()
		pos, _, _ := p.plain.hit(x-ox, y-oy)
		p.plain.caret = pos
		if !extend {
			p.plain.anchor = pos
		}
		p.plain.pressed = true
	}
	p.win.SetCapture()
	p.win.Invalidate()
	return true
}

// dragText extends the selection being made to the point, scrolling the text when the
// point is above or below the pin.
func (p *PinWindow) dragText(x, y float32) {
	h, z := p.win.HeightDIP(), float32(p.rec.Zoom)
	if y < 0 {
		p.scrollText(y / z)
	} else if y > h {
		p.scrollText((y - h) / z)
	}
	y = min(max(y, 0), h)
	if p.richText() && p.htmlPressed {
		// The engine selects text only on a move with the button held.
		hx, hy := p.htmlPoint(x, y)
		_ = p.htmlSess.Pointer(native.PointerMove, hx, hy, 1, 0)
		p.htmlDirty = true
	} else if p.plain.pressed && p.plainLaidOut() != nil {
		ox, oy := p.plainOrigin()
		p.plain.caret, _, _ = p.plain.hit(x-ox, y-oy)
	}
	p.win.Invalidate()
}

// releaseText ends selecting text, reporting whether it was.
func (p *PinWindow) releaseText(x, y float32) bool {
	switch {
	case p.htmlPressed:
		if p.richText() {
			hx, hy := p.htmlPoint(x, y)
			_ = p.htmlSess.Pointer(native.PointerUp, hx, hy, 0, 0)
			p.htmlDirty = true
		}
		p.htmlPressed = false
	case p.plain.pressed:
		p.plain.pressed = false
	default:
		return false
	}
	p.win.ReleaseCapture()
	p.win.Invalidate()
	return true
}

// selectTextWordAt selects the word under the point, reporting whether there was one.
func (p *PinWindow) selectTextWordAt(x, y float32) bool {
	if !p.onText(x, y) {
		return false
	}
	if p.richText() {
		hx, hy := p.htmlPoint(x, y)
		ok, _ := p.htmlSess.SelectWordAt(hx, hy)
		p.htmlDirty = true
		p.win.Invalidate()
		return ok
	}
	ox, oy := p.plainOrigin()
	_, at, _ := p.plain.hit(x-ox, y-oy)
	p.plain.selectWordAt(at)
	p.win.Invalidate()
	return true
}

// selectAllText selects all a text pin's text.
func (p *PinWindow) selectAllText() {
	if p.rec.Kind != KindText {
		return
	}
	if p.richText() {
		_ = p.htmlSess.SelectAll()
		p.htmlDirty = true
	} else {
		p.plainLaidOut()
		p.plain.selectAll()
	}
	p.win.Invalidate()
}

// selectedText returns the text selected in a text pin, or "".
func (p *PinWindow) selectedText() string {
	if p.rec.Kind != KindText {
		return ""
	}
	if p.richText() {
		sel, _ := p.htmlSess.SelectedText()
		return sel
	}
	if p.plain.hasSelection() {
		return p.plain.selected()
	}
	return ""
}

func (p *PinWindow) syncWindowChrome() {
	if p.win == nil || p.win.Closed() {
		return
	}
	host.SetShadowEnabled(p.win.HWND(), p.rec.Shadow)
	edge := float32(5)
	if p.win.WidthDIP() < 84 || p.win.HeightDIP() < 64 {
		edge = 3
	}
	p.win.SetResizable(!p.rec.Locked && !p.clickThrough && !p.annotating, edge)
}

func (p *PinWindow) showHUD(msg string) {
	p.hudText = msg
	p.hudUntil = time.Now().Add(950 * time.Millisecond)
	if p.win != nil && !p.win.Closed() {
		p.win.Invalidate()
	}
}

func (p *PinWindow) windowTitleText() string {
	if p.rec.Title != "" {
		return p.rec.Title
	}
	return "SnipGlyph Pin"
}

func (p *PinWindow) applyOpacity() {
	if p.win == nil || p.win.Closed() {
		return
	}
	op := p.rec.Opacity
	if p.clickThrough && op > p.mgr.opts.PassthroughOp {
		op = p.mgr.opts.PassthroughOp
	}
	op = max(0.1, min(1.0, op))
	hwnd := p.win.HWND()
	const gwlExStyle = ^uintptr(19) // -20
	const wsExLayered = 0x00080000
	const wsExTransparent = 0x00000020
	ex, _, _ := winapi.GetWindowLongPtrW.Call(hwnd, gwlExStyle)
	if op < 0.999 || p.clickThrough {
		ex |= wsExLayered
	} else {
		ex &^= wsExLayered
	}
	if p.clickThrough {
		ex |= wsExTransparent
	} else {
		ex &^= wsExTransparent
	}
	winapi.SetWindowLongPtrW.
		Call(hwnd, gwlExStyle, ex)
	if ex&wsExLayered != 0 {
		winapi.SetLayeredWindowAttributes.
			Call(hwnd, 0, uintptr(byte(math.Round(op*255))), 2)
	}
	if p.liveMirror != nil {
		p.liveMirror.update(p.win.WidthPx(), p.win.HeightPx(), p.liveBorderInsetPx(), byte(math.Round(op*255)), true)
	}
}

func (p *PinWindow) SetHidden(hide bool) {
	if p.win == nil || p.win.Closed() {
		return
	}
	th := theme.Current()
	if hide {
		p.setAnnotating(false)
		p.rec.State = StateHidden
		p.win.FadeHide(th.ReducedMotion)
	} else {
		p.rec.State = StateOpen
		p.win.FadeShow(false, th.ReducedMotion)
		if p.ocrSelectOn && !p.ocrReady && !p.ocrRunning {
			p.triggerBackgroundOCR()
		}
	}
	p.syncAnnotRecord()
	p.persistPin("restore_state")
}

func (p *PinWindow) persistPin(op string) {
	if p.mgr == nil || p.mgr.store == nil || p.rec == nil || p.rec.Kind == KindWindow {
		return
	}
	if err := p.mgr.store.SavePin(p.rec); err != nil {
		slog.Error("persist pin failed", "op", op, "pin_id", p.rec.ID, "err", err)
		msg := i18n.Tr("保存贴图状态失败：") + err.Error()
		if p.win != nil && !p.win.Closed() {
			p.showHUD(msg)
		} else if p.mgr.opts.OnToast != nil {
			p.mgr.opts.OnToast(msg)
		}
	}
}

func (p *PinWindow) reportCopyResult(okMsg string, err error) {
	if okMsg == "" {
		okMsg = i18n.Tr("已复制")
	}
	host.Post(func() {
		if err != nil {
			slog.Warn("pin clipboard write failed", "pin_id", p.rec.ID, "err", err)
			msg := i18n.Tr("复制失败：") + err.Error()
			if p.win != nil && !p.win.Closed() {
				p.showHUD(msg)
			} else if p.mgr != nil && p.mgr.opts.OnToast != nil {
				p.mgr.opts.OnToast(msg)
			}
			return
		}
		if p.win != nil && !p.win.Closed() {
			p.showHUD(okMsg)
		} else if p.mgr != nil && p.mgr.opts.OnToast != nil {
			p.mgr.opts.OnToast(okMsg)
		}
	})
}

func (p *PinWindow) syncAnnotRecord() bool {
	if p == nil || p.rec == nil || p.doc == nil {
		return false
	}
	next := p.doc.MarshalPersistedJSON()
	if next == p.rec.AnnotJSON {
		return false
	}
	p.rec.AnnotJSON = next
	return true
}

func (p *PinWindow) CloseToHistory() {
	if p.rec.Locked {
		p.lockToast = time.Now().Add(1500 * time.Millisecond)
		if p.win != nil {
			p.win.Invalidate()
		}
		return
	}
	p.setAnnotating(false)
	p.rec.State = StateClosed
	p.rec.ClosedAt = time.Now()
	p.syncAnnotRecord()
	p.persistPin("close_to_history")
	p.mgr.unregisterPin(p.rec.ID)
	if p.win != nil && !p.win.Closed() {
		p.win.FadeClose(theme.Current().ReducedMotion, nil)
	}
}

func (p *PinWindow) Destroy() {
	if p.rec.Locked {
		p.lockToast = time.Now().Add(1500 * time.Millisecond)
		if p.win != nil {
			p.win.Invalidate()
		}
		return
	}
	p.setAnnotating(false)
	p.rec.State = StateDestroyed
	if p.rec.ID > 0 {
		_ = p.mgr.store.DestroyPin(p.rec.ID)
	}
	p.mgr.unregisterPin(p.rec.ID)
	if p.win != nil && !p.win.Closed() {
		p.win.FadeClose(theme.Current().ReducedMotion, nil)
	}
}

func (p *PinWindow) disposeNoStateChange() {
	p.closeAnnotBar()
	p.closeMiniBar()
	if p.win != nil && !p.win.Closed() {
		p.win.Close()
	}
}

func (p *PinWindow) SetClickThrough(on bool) {
	if p.clickThrough == on {
		return
	}
	if on {
		p.setAnnotating(false)
	}
	p.clickThrough = on
	p.applyOpacity()
	p.syncWindowChrome()
	if on {
		p.openMiniBar()
	} else {
		p.closeMiniBar()
	}
	if p.win != nil {
		p.win.Invalidate()
	}
}

func (p *PinWindow) openMiniBar() {
	p.closeMiniBar()
	if p.win == nil || p.win.Closed() {
		return
	}
	th := theme.Current()
	var mb *host.Window
	exitBtn := widget.Button{Kind: widget.ButtonPrimary, Icon: icons.Eye, Text: i18n.Tr("退出穿透")}
	exitBtn.OnClick = func() { p.SetClickThrough(false) }

	mb, _ = host.NewWindow(host.WindowConfig{
		Title:       i18n.Tr("穿透控制"),
		WidthDIP:    112,
		HeightDIP:   30,
		Frameless:   true,
		PopupStyle:  true,
		ToolWindow:  true,
		OwnedHidden: true,
		TopMost:     true,
		NoActivate:  true,
		Backdrop:    host.BackdropAcrylic,
		Dark:        th.Dark,
		Round:       host.RoundSmall,
		OnEvent: func(ev host.Event) {
			if c, d := exitBtn.HandleEvent(mb, ev, theme.Current()); c || d {
				mb.Invalidate()
			}
		},
		OnRender: func(c *gfx.Canvas, now time.Time) bool {
			exitBtn.Bounds = gfx.Rect{X: 3, Y: 3, W: c.Width() - 6, H: c.Height() - 6}
			return exitBtn.Draw(c, theme.Current(), now)
		},
	})
	if mb != nil {
		host.SetExcludedFromCapture(mb.HWND(), true)
		p.miniBar = mb
		p.repositionCompanionBars()
		mb.FadeShow(false, th.ReducedMotion)
	}
}

func (p *PinWindow) closeMiniBar() {
	if p.miniBar != nil && !p.miniBar.Closed() {
		p.miniBar.Close()
	}
	p.miniBar = nil
}

// ---------- Independent External Floating Vector-Icon Annotation Bar (`Space` / `Alt+Right`) ----------

func (p *PinWindow) setAnnotating(on bool) {
	if p.rec.Kind != KindImage || p.baseImg == nil {
		return
	}
	if p.annotating == on {
		return
	}
	if !on {
		p.commitPinText()
	}
	p.annotating = on
	if on {
		p.highlighted = true
		if p.annotTool == annotate.ToolNone {
			p.annotTool = annotate.ToolGeometry
		}
		p.openAnnotBar()
	} else {
		p.annotDraw = false
		p.annotMoving = false
		p.annotResizePart = annotate.GizmoNone
		p.annotResizeOrig = nil
		p.annotDraft = nil
		p.doc.SelectedID = 0
		if p.win != nil {
			p.win.SetIMEEnabled(false)
		}
		p.closeAnnotBar()
		if p.syncAnnotRecord() {
			p.persistPin("end_annotating")
		}
	}
	p.syncWindowChrome()
	if p.win != nil && !p.win.Closed() {
		p.win.Invalidate()
	}
}

func (p *PinWindow) openAnnotBar() {
	p.closeAnnotBar()
	if p.win == nil || p.win.Closed() {
		return
	}
	th := theme.Current()
	const wDIP, hDIP = 492, 68
	var ab *host.Window
	ab, _ = host.NewWindow(host.WindowConfig{
		Title:              "SnipGlyph Pin Annotate",
		WidthDIP:           wDIP,
		HeightDIP:          hDIP,
		Frameless:          true,
		PopupStyle:         true,
		ToolWindow:         true,
		OwnedHidden:        true,
		TopMost:            true,
		NoActivate:         true,
		DisableTransitions: true,
		Backdrop:           host.BackdropAcrylic,
		Dark:               th.Dark,
		Round:              host.RoundDefault,
		OnRender: func(c *gfx.Canvas, _ time.Time) bool {
			return p.renderAnnotBar(c, ab)
		},
		OnEvent: func(ev host.Event) {
			p.handleAnnotBarEvent(ab, ev)
		},
	})
	if ab != nil {
		host.SetExcludedFromCapture(ab.HWND(), true)
		p.annotBar = ab
		p.repositionCompanionBars()
		ab.Show(false)
	}
}

func (p *PinWindow) closeAnnotBar() {
	widget.HidePopupTooltip()
	if p.annotBar != nil && !p.annotBar.Closed() {
		p.annotBar.Close()
	}
	p.annotBar = nil
}

func (p *PinWindow) repositionCompanionBars() {
	if p.win == nil || p.win.Closed() {
		return
	}
	b := p.win.BoundsPx()
	wa, dpi := host.WorkAreaForWindow(p.win.HWND())
	if dpi <= 0 {
		dpi = p.win.DPI()
	}
	if p.miniBar != nil && !p.miniBar.Closed() {
		mw, mh := pinScalePx(112, dpi), pinScalePx(30, dpi)
		gap := pinScalePx(6, dpi)
		mx := max(wa.Min.X+4, min(b.Min.X, wa.Max.X-mw-4))
		my := b.Min.Y - mh - gap
		if my < wa.Min.Y+4 {
			my = min(wa.Max.Y-mh-4, b.Max.Y+gap)
		}
		p.miniBar.SetBoundsPx(mx, my, mw, mh)
	}
	p.repositionMarkupBar()
	if p.annotBar != nil && !p.annotBar.Closed() {
		aw, ah := pinScalePx(492, dpi), pinScalePx(68, dpi)
		gap := pinScalePx(6, dpi)
		ax := max(wa.Min.X+6, min(b.Max.X-aw, wa.Max.X-aw-6))
		ay := b.Max.Y + gap
		if ay+ah > wa.Max.Y-6 {
			ay = b.Min.Y - ah - gap
			if ay < wa.Min.Y+6 {
				ay = wa.Max.Y - ah - 8
			}
		}
		p.annotBar.SetBoundsPx(ax, ay, aw, ah)
	}
}

func (p *PinWindow) renderAnnotBar(c *gfx.Canvas, ab *host.Window) bool {
	th := theme.Current()
	pal := th.Palette
	b := c.Bounds()
	c.DrawFluentSurface(b, 8, pal.Flyout, pal.StrokeStrong, pal.Bevel, th.Dark)
	p.barHits = p.barHits[:0]

	type tSpec struct {
		id   string
		tip  string
		hk   string
		ic   icons.ID
		tool annotate.ToolKind
	}
	tools := []tSpec{
		{id: "rect", tip: i18n.Tr("矩形"), hk: "1", ic: icons.Rect, tool: annotate.ToolGeometry},
		{id: "arrow", tip: i18n.Tr("箭头"), hk: "2", ic: icons.Arrow, tool: annotate.ToolArrow},
		{id: "line", tip: i18n.Tr("直线"), hk: "3", ic: icons.LineStraight, tool: annotate.ToolBrokenLine},
		{id: "pen", tip: i18n.Tr("铅笔"), hk: "4", ic: icons.Pencil, tool: annotate.ToolPencil},
		{id: "hl", tip: i18n.Tr("荧光笔"), hk: "5", ic: icons.Highlighter, tool: annotate.ToolHighlighter},
		{id: "text", tip: i18n.Tr("文字"), hk: "6", ic: icons.Text, tool: annotate.ToolText},
		{id: "serial", tip: i18n.Tr("序号"), hk: "7", ic: icons.Serial, tool: annotate.ToolSerial},
		{id: "mosaic", tip: i18n.Tr("马赛克"), hk: "8", ic: icons.Mosaic, tool: annotate.ToolMosaic},
		{id: "eraser", tip: i18n.Tr("橡皮擦"), hk: "9", ic: icons.Eraser, tool: annotate.ToolEraser},
	}

	x := float32(6)
	for _, ts := range tools {
		r := gfx.Rect{X: x, Y: 4, W: 30, H: 28}
		p.barHits = append(p.barHits, pinBarHit{id: ts.id, tip: ts.tip, hk: ts.hk, rect: r, tool: ts.tool})
		act := p.annotTool == ts.tool
		if act {
			c.FillRoundedRect(r, 5, pal.SelectedBg)
		} else if p.barHot == ts.id {
			c.FillRoundedRect(r, 5, pal.HoverStrong)
		}
		fg := pal.Ink
		if act {
			fg = pal.Accent
		}
		icons.Draw(c, ts.ic, gfx.Rect{X: r.X + 7, Y: r.Y + 6, W: 16, H: 16}, fg)
		x += 32
	}
	c.Line(x+2, 8, x+2, 28, pal.Stroke, 1, false)
	x += 7

	acts := []struct {
		id  string
		tip string
		hk  string
		ic  icons.ID
		dis bool
	}{
		{id: "undo", tip: i18n.Tr("撤销"), hk: "Ctrl+Z", ic: icons.Undo, dis: !p.doc.CanUndo()},
		{id: "redo", tip: i18n.Tr("重做"), hk: "Ctrl+Y", ic: icons.Redo, dis: !p.doc.CanRedo()},
		{id: "clear", tip: i18n.Tr("清空标注"), ic: icons.Broom},
		{id: "copy", tip: i18n.Tr("复制贴图"), hk: "Ctrl+C", ic: icons.Copy},
		{id: "save", tip: i18n.Tr("保存图像"), hk: "Ctrl+S", ic: icons.Save},
		{id: "done", tip: i18n.Tr("完成标注"), hk: "Space", ic: icons.Check},
	}
	for _, ac := range acts {
		r := gfx.Rect{X: x, Y: 4, W: 30, H: 28}
		p.barHits = append(p.barHits, pinBarHit{id: ac.id, tip: ac.tip, hk: ac.hk, rect: r, disabled: ac.dis})
		if !ac.dis && p.barHot == ac.id {
			c.FillRoundedRect(r, 5, pal.HoverStrong)
		}
		fg := pal.Ink
		if ac.dis {
			fg = pal.Ink3.MulAlpha(0.45)
		} else if ac.id == "done" {
			fg = pal.Accent
		}
		icons.Draw(c, ac.ic, gfx.Rect{X: r.X + 7, Y: r.Y + 6, W: 16, H: 16}, fg)
		x += 31
	}

	// Row 2: Stroke size dots + Color Swatches
	c.Line(8, 35.5, b.W-8, 35.5, pal.Stroke, 1, false)
	sx := float32(10)
	for _, sp := range []struct {
		id string
		w  float32
		r  float32
	}{
		{"w:2", 2, 2.5},
		{"w:4", 4, 4.0},
		{"w:8", 8, 5.8},
	} {
		dr := gfx.Rect{X: sx, Y: 39, W: 24, H: 24}
		p.barHits = append(p.barHits, pinBarHit{id: sp.id, tip: i18n.Trf("粗细 %.0fpx", sp.w), rect: dr})
		act := math.Abs(float64(p.annotStroke-sp.w)) < 1.0
		if act {
			c.FillRoundedRect(dr, 5, pal.SelectedBg)
		} else if p.barHot == sp.id {
			c.FillRoundedRect(dr, 5, pal.HoverStrong)
		}
		col := pal.Ink2
		if act {
			col = pal.Accent
		}
		c.FillCircle(dr.X+12, dr.Y+12, sp.r, col)
		sx += 27
	}
	c.Line(sx+3, 42, sx+3, 60, pal.Stroke, 1, false)
	sx += 10

	swatches := annotate.DefaultCommonPalette()
	if p.annotTool == annotate.ToolHighlighter {
		swatches = annotate.DefaultHighlighterPalette()
	}
	for i, col := range swatches {
		sr := gfx.Rect{X: sx, Y: 42, W: 18, H: 18}
		id := fmt.Sprintf("sw:%d", i)
		p.barHits = append(p.barHits, pinBarHit{id: id, tip: fmt.Sprintf("#%02X%02X%02X", col.R, col.G, col.B), rect: sr, isColor: true, swatch: col})
		c.FillRoundedRect(sr, 4, gfx.RGBA(col.R, col.G, col.B, 1))
		c.StrokeRoundedRect(sr, 4, pal.StrokeStrong, 1)
		if p.annotColor.R == col.R && p.annotColor.G == col.G && p.annotColor.B == col.B {
			c.StrokeRoundedRect(sr.Inset(-2, -2), 5.5, pal.Accent, 1.8)
		}
		sx += 23
	}
	_ = ab
	return false
}

func (p *PinWindow) handleAnnotBarEvent(ab *host.Window, ev host.Event) {
	switch ev.Kind {
	case host.EventMouseMove:
		old := p.barHot
		p.barHot = ""
		var hit pinBarHit
		for _, h := range p.barHits {
			if h.rect.Contains(ev.X, ev.Y) {
				p.barHot = h.id
				hit = h
				break
			}
		}
		if p.barHot != "" && !hit.disabled {
			ab.SetCursor(host.CursorHand)
		} else {
			ab.SetCursor(host.CursorArrow)
		}
		if p.barHot != old {
			ab.Invalidate()
			if hit.tip != "" {
				wb := ab.BoundsPx()
				sc := float32(ab.DPI()) / 96.0
				anchor := image.Rect(
					wb.Min.X+int(hit.rect.X*sc),
					wb.Min.Y+int(hit.rect.Y*sc),
					wb.Min.X+int(hit.rect.Right()*sc),
					wb.Min.Y+int(hit.rect.Bottom()*sc),
				)
				widget.ShowPopupTooltip(anchor, hit.tip, hit.hk)
			} else {
				widget.HidePopupTooltip()
			}
		}
	case host.EventMouseLeave:
		p.barHot = ""
		widget.HidePopupTooltip()
		ab.Invalidate()
	case host.EventMouseUp:
		if ev.Button == host.ButtonRight {
			p.setAnnotating(false)
			return
		}
		if ev.Button != host.ButtonLeft {
			return
		}
		for _, h := range p.barHits {
			if !h.rect.Contains(ev.X, ev.Y) {
				continue
			}
			if h.disabled {
				return
			}
			if h.isColor {
				p.annotColor = h.swatch
				if p.annotTyping && p.annotDraft != nil {
					p.annotDraft.Color = h.swatch
					p.bmpDirty = true
					p.win.Invalidate()
				} else if sel := p.doc.Selected(); sel != nil {
					sel.Color = h.swatch
					p.bmpDirty = true
					p.win.Invalidate()
				}
				ab.Invalidate()
				return
			}
			if h.tool != annotate.ToolNone {
				p.commitPinText()
				if p.annotTool == h.tool {
					p.annotTool = annotate.ToolNone
				} else {
					p.annotTool = h.tool
				}
				ab.Invalidate()
				return
			}
			switch h.id {
			case "w:2":
				p.applyPinAnnotStroke(2)
			case "w:4":
				p.applyPinAnnotStroke(4)
			case "w:8":
				p.applyPinAnnotStroke(8)
			case "undo":
				p.undoAction()
			case "redo":
				p.redoAction()
			case "clear":
				p.doc.ClearAllUndoable()
				p.bmpDirty = true
				p.win.Invalidate()
			case "copy":
				p.copyPinContent(false, false, i18n.Tr("已复制贴图"))
			case "save":
				if p.mgr.opts.OnOpenSave != nil {
					if im := p.ExportImage(true); im != nil {
						go p.mgr.opts.OnOpenSave(im)
					}
				}
			case "done":
				p.setAnnotating(false)
				return
			}
			ab.Invalidate()
			return
		}
	}
}

// SetThumbnailMode toggles Thumbnail / ROI Viewport mode (`R`) while resizing proportionally (no aspect stretch!).
func (p *PinWindow) SetThumbnailMode(on bool) {
	p.roiMode = on
	if on && p.roiRect.Empty() && p.baseImg != nil {
		b := p.baseImg.Bounds()
		p.roiRect = image.Rect(b.Dx()/4, b.Dy()/4, b.Dx()*3/4, b.Dy()*3/4)
	}
	p.bmpDirty = true
	if p.win != nil && !p.win.Closed() {
		w, h := p.targetWindowPx()
		b := p.win.BoundsPx()
		p.inProgResize = true
		p.win.SetBoundsPx(b.Min.X, b.Min.Y, w, h)
		p.inProgResize = false
		p.repositionCompanionBars()
		p.win.Invalidate()
	}
}

func (p *PinWindow) ExportImage(current bool) *image.NRGBA {
	switch p.rec.Kind {
	case KindWindow:
		if p.liveMirror != nil {
			var wb image.Rectangle
			if p.win != nil {
				wb = p.win.BoundsPx()
			}
			img := p.liveMirror.snapshot(wb, p.liveBorderInsetPx())
			if img != nil && current {
				return ApplyImageTransform(img, p.rec.Transform)
			}
			return img
		}
	case KindDynamic:
		if len(p.frames) > 0 {
			return p.frames[p.frameIdx%len(p.frames)]
		}
	case KindImage, KindFormula:
		if p.baseImg == nil {
			return nil
		}
		if !current {
			return p.baseImg
		}
		img := annotate.Composite(p.baseImg, p.doc, annotate.RenderOptions{IncludeWatermark: true, Now: time.Now()})
		img = ApplyImageTransform(img, p.rec.Transform)
		if p.roiMode && !p.roiRect.Empty() {
			r := p.roiRect.Intersect(img.Bounds())
			if !r.Empty() {
				sub := image.NewNRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
				draw.Draw(sub, sub.Bounds(), img, r.Min, draw.Src)
				return sub
			}
		}
		return img
	}
	return nil
}

// rerenderFormula rasterizes math cleanly at the requested zoom without mutating unscaled rec.Width/Height (`PIN-1` fix!).
func (p *PinWindow) rerenderFormula(scale float32, setBaseDims bool) {
	if !native.Available() {
		return
	}
	th := theme.Current()
	fg := uint32(0x111111FF)
	if th.Dark {
		fg = 0xF3F3F3FF
	}
	s := max(0.5, scale)
	if ras, err := native.MathToBGRA(p.rec.TextBody, true, 32, s, fg); err == nil && ras.Width > 0 && ras.Height > 0 {
		pad := max(8, int(math.Round(16.0*float64(s))))
		w, h := ras.Width+pad*2, ras.Height+pad*2
		img := image.NewNRGBA(image.Rect(0, 0, w, h))
		bg := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
		if th.Dark {
			bg = color.NRGBA{R: 32, G: 32, B: 36, A: 255}
		}
		for i := 0; i < len(img.Pix); i += 4 {
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = bg.R, bg.G, bg.B, bg.A
		}
		for y := 0; y < ras.Height; y++ {
			for x := 0; x < ras.Width; x++ {
				so := (y*ras.Width + x) * 4
				sa := ras.Pix[so+3]
				if sa == 0 {
					continue
				}
				do := (y+pad)*img.Stride + (x+pad)*4
				a := float64(sa) / 255.0
				img.Pix[do] = byte(min(255, int(float64(ras.Pix[so+2])+float64(bg.R)*(1-a))))
				img.Pix[do+1] = byte(min(255, int(float64(ras.Pix[so+1])+float64(bg.G)*(1-a))))
				img.Pix[do+2] = byte(min(255, int(float64(ras.Pix[so])+float64(bg.B)*(1-a))))
				img.Pix[do+3] = 255
			}
		}
		p.baseImg = img
		if setBaseDims {
			p.rec.Width = w
			p.rec.Height = h
		}
		p.bmpDirty = true
	}
}

func (p *PinWindow) loadDynamicFrames(path string) {
	if path == "" {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	if frames, delays, _, _, err := winclip.DecodeGIFAnimation(raw, 0); err == nil && len(frames) > 0 {
		p.frames = frames
		p.frameDelays = delays
		return
	}
	if img, _, err := image.Decode(bytes.NewReader(raw)); err == nil {
		b := img.Bounds()
		nrgba := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
		draw.Draw(nrgba, nrgba.Bounds(), img, b.Min, draw.Src)
		p.frames = []*image.NRGBA{nrgba}
		p.frameDelays = []time.Duration{100 * time.Millisecond}
	}
}

// ---------- Event Handling (All Built-in Pin Shortcuts, Right-Click Highlight Cancel & In-Place Annotate) ----------

func (p *PinWindow) mapPinToBaseCoords(xDIP, yDIP float32) (float32, float32) {
	if p.baseImg == nil || p.win == nil {
		return xDIP, yDIP
	}
	wD, hD := max(1, p.win.WidthDIP()), max(1, p.win.HeightDIP())
	src := p.baseImg.Bounds()
	if p.roiMode && !p.roiRect.Empty() {
		src = p.roiRect.Intersect(src)
	}
	bx := float32(src.Min.X) + (xDIP/wD)*float32(src.Dx())
	by := float32(src.Min.Y) + (yDIP/hD)*float32(src.Dy())
	return bx, by
}

func (p *PinWindow) handleEvent(ev host.Event) {
	switch ev.Kind {
	case host.EventResize:
		if p.inProgResize || p.win == nil || p.win.Closed() {
			return
		}
		if p.rec.Kind == KindColor || p.rec.Kind == KindFile {
			p.rec.Width = max(120, int(p.win.WidthDIP()))
			p.rec.Height = max(48, int(p.win.HeightDIP()))
		} else if p.rec.Kind == KindText {
			// Resizing a text pin reflows its text at its zoom: the record keeps the size
			// at 100%.
			z := float32(p.rec.Zoom)
			p.rec.Width = max(24, int(math.Round(float64(p.win.WidthDIP()/z))))
			p.rec.Height = max(24, int(math.Round(float64(p.win.HeightDIP()/z))))
			p.htmlDirty = true
		} else if p.rec.Width > 0 {
			baseW := p.rec.Width
			if p.roiMode && !p.roiRect.Empty() {
				baseW = p.roiRect.Dx()
			}
			p.rec.Zoom = max(0.15, min(8.0, float64(p.win.WidthPx())/float64(max(1, baseW))))
			if p.rec.Kind == KindFormula {
				p.rerenderFormula(float32(p.rec.Zoom), false)
			}
		}
		p.repositionCompanionBars()
		p.syncAnnotRecord()
		p.persistPin("resize")
		return

	case host.EventMouseLeave:
		p.hovered = false
		p.hotRow = -1
		p.win.Invalidate()
		return

	case host.EventMouseWheel:
		step := 1
		if ev.WheelDelta < 0 {
			step = -1
		}
		if p.annotating && p.annotTool != annotate.ToolNone && !ev.Mods.Ctrl {
			if p.mgr != nil && p.mgr.opts.DisableWheelToolResize {
				return
			}
			p.annotStroke = max(1, min(36, p.annotStroke+float32(step)))
			p.showHUD(i18n.Trf("画笔粗细: %.0fpx", p.annotStroke))
			if p.annotBar != nil {
				p.annotBar.Invalidate()
			}
			return
		}
		// A text longer than its pin scrolls under the wheel; a shorter one zooms.
		if p.rec.Kind == KindText && !ev.Mods.Ctrl && !ev.Mods.Shift && !ev.Mods.Alt && p.textOverflow() > 0 {
			p.scrollText(-float32(ev.WheelDelta) / 120 * textPinWheelStep / float32(p.rec.Zoom))
			return
		}
		if p.gestureMatch("opacity", "wheel", ev.Mods, true, false, false) {
			p.adjustOpacity(float64(step*p.mgr.opts.OpacityStepPct) / 100.0)
			return
		}
		if p.gestureMatch("fine_zoom", "wheel", ev.Mods, false, true, false) || (ev.Mods.Alt && !ev.Mods.Ctrl && !ev.Mods.Shift) {
			p.adjustZoomAround(float64(step*p.mgr.opts.FineZoomStepPct)/100.0, ev.X, ev.Y)
			return
		}
		if p.gestureMatch("zoom", "wheel", ev.Mods, false, false, false) {
			p.adjustZoomAround(float64(step*p.mgr.opts.ZoomStepPct)/100.0, ev.X, ev.Y)
			return
		}
		return

	case host.EventFocus, host.EventActivate:
		p.focused = true
		p.win.Invalidate()
		return
	case host.EventBlur, host.EventDeactivate:
		p.focused = false
		p.win.Invalidate()
		return

	case host.EventMouseDown:
		if ev.Button == host.ButtonMiddle {
			if p.gestureMatch("destroy", "middle", ev.Mods, false, true, false) {
				p.Destroy()
				return
			}
			if p.gestureMatch("reset", "middle", ev.Mods, true, false, false) {
				if math.Abs(p.rec.Zoom-1.0) > 0.01 || math.Abs(p.rec.Opacity-1.0) > 0.01 {
					p.prevZoom, p.prevOpacity = p.rec.Zoom, p.rec.Opacity
					p.setZoom(1.0)
					p.rec.Opacity = 1.0
					p.applyOpacity()
					p.showHUD(i18n.Tr("已重置 100%"))
				} else if p.prevZoom > 0 {
					p.setZoom(p.prevZoom)
					p.rec.Opacity = p.prevOpacity
					p.applyOpacity()
				}
				return
			}
			if p.gestureMatch("roi_toggle", "middle", ev.Mods, false, false, false) {
				if p.rec.Kind == KindImage {
					p.SetThumbnailMode(!p.roiMode)
				} else if math.Abs(p.rec.Zoom-1.0) > 0.01 {
					p.setZoom(1.0)
					p.showHUD(i18n.Tr("缩放: 100%"))
				}
			}
			return
		}
		if ev.Button == host.ButtonRight {
			if p.cropConfirm {
				p.cropConfirm = false
				p.win.Invalidate()
				return
			}
			if p.gestureMatch("copy", "right", ev.Mods, true, false, false) {
				p.copyPinContent(false, false, i18n.Tr("已复制"))
				return
			}
			if p.gestureMatch("annot_bar", "right", ev.Mods, false, false, true) && p.rec.Kind == KindImage {
				p.setAnnotating(!p.annotating)
				return
			}
			if ev.Mods.Shift && !ev.Mods.Ctrl && !ev.Mods.Alt && p.rec.Kind == KindImage && p.mgr.opts.OnOCR != nil {
				go p.mgr.opts.OnOCR(p.ExportImage(true))
				return
			}
			// Short right-click (<6 DIP) opens context menu on MouseUp; dragging >=6 DIP starts 2-stage crop.
			if !ev.Mods.Ctrl && !ev.Mods.Alt && !ev.Mods.Shift && p.rec.Kind == KindImage && !p.annotating && !p.rec.Locked && p.baseImg != nil {
				p.rightDragPending = true
				p.rightDragStartX, p.rightDragStartY = ev.X, ev.Y
				p.cropDragActive = false
				p.win.SetCapture()
			}
			return
		}
		if ev.Button == host.ButtonLeft {
			if p.cropConfirm {
				if p.cropOkRect.Contains(ev.X, ev.Y) {
					p.applyTwoStageCrop()
					return
				}
				if p.cropCancelRect.Contains(ev.X, ev.Y) || !p.cropBoxDIP.Contains(ev.X, ev.Y) {
					p.cropConfirm = false
					p.win.Invalidate()
					return
				}
				return
			}
			if p.gestureMatch("multi_select", "left", ev.Mods, true, false, false) {
				// Short Ctrl+Click toggles multi-select; dragging >= 6 DIP launches native OLE drag-out.
				p.ctrlDragPending = true
				p.ctrlDragX, p.ctrlDragY = ev.X, ev.Y
				p.win.SetCapture()
				return
			}
			// Alt+LeftDrag moves the window when in-place OCR text selection is active; otherwise selects Thumbnail ROI.
			if !(p.ocrSelectOn && p.ocrReady) && p.gestureMatch("roi_select", "leftdrag", ev.Mods, false, false, true) && p.rec.Kind == KindImage && !p.annotating && p.baseImg != nil {
				p.roiDragging = true
				p.roiStartX, p.roiStartY = ev.X, ev.Y
				p.roiCurX, p.roiCurY = ev.X, ev.Y
				p.win.SetCapture()
				return
			}
			// In-place annotation drawing, selection, 4-corner resize & movable text box!
			if p.annotating && !ev.Mods.Alt {
				if p.handlePinAnnotMouseDown(ev.X, ev.Y) {
					return
				}
			}
			// Color Pin: click any format row to copy directly!
			if p.rec.Kind == KindColor && ev.Y >= 104 {
				entries := colorpick.ColorPinCopyEntries(p.parsedColor)
				rows := []struct{ lbl, val string }{
					{"RGB", entries[0].Value},
					{"HSV", entries[2].Value},
					{"HSL", entries[3].Value},
					{"HEX", entries[6].Value},
				}
				idx := int((ev.Y - 104) / 22)
				if idx >= 0 && idx < len(rows) {
					val := rows[idx].val
					winclip.SetTextAsync(val, winclip.WriteOptions{}, func(err error) {
						p.reportCopyResult(i18n.Tr("已复制 ")+val, err)
					})
					return
				}
			}
			// In-place OCR text selection on KindImage pins (Alt+LeftDrag always moves the window cleanly!).
			if p.rec.Kind == KindImage && !p.annotating && !p.rec.Locked && !ev.Mods.Alt && p.ocrSelectOn && p.ocrReady {
				if idx := p.hitTestOCRWordDIP(ev.X, ev.Y); idx >= 0 {
					p.closeMarkupBar()
					p.ocrDragging = true
					p.ocrAnchorIdx = idx
					p.ocrCurIdx = idx
					p.ocrSelStart = idx
					p.ocrSelEnd = idx
					p.win.SetCapture()
					p.win.Invalidate()
					return
				} else if p.hasOCRSelection() {
					p.clearOCRSelection()
				}
			}
			// Text Pin: pressing on the text selects it (Shift extends the selection); pressing
			// anywhere else, or with Alt, moves the pin.
			if p.rec.Kind == KindText && !ev.Mods.Alt && p.pressText(ev.X, ev.Y, ev.Mods.Shift) {
				return
			}
			if p.rec.Locked {
				p.lockToast = time.Now().Add(1500 * time.Millisecond)
				p.win.Invalidate()
				return
			}
			p.dragging = true
			cur := host.CursorPos()
			p.dragCurX, p.dragCurY = cur.X, cur.Y
			p.dragLastCurX = cur.X
			b := p.win.BoundsPx()
			p.dragWinX, p.dragWinY = b.Min.X, b.Min.Y
			p.win.SetCapture()
		}

	case host.EventMouseMove:
		wasHov := p.hovered
		p.hovered = true
		if p.annotating && p.handlePinAnnotMouseMove(ev.X, ev.Y, ev.Mods.Shift) {
			return
		}
		if p.rightDragPending {
			dx, dy := ev.X-p.rightDragStartX, ev.Y-p.rightDragStartY
			if !p.cropDragActive && math.Hypot(float64(dx), float64(dy)) >= 6 {
				p.cropDragActive = true
			}
			if p.cropDragActive {
				b := p.win.BoundsPx()
				sc := float32(p.win.DPI()) / 96.0
				if sc <= 0 {
					sc = 1
				}
				wDIP, hDIP := float32(b.Dx())/sc, float32(b.Dy())/sc
				x0 := max(float32(0), min(wDIP, min(p.rightDragStartX, ev.X)))
				y0 := max(float32(0), min(hDIP, min(p.rightDragStartY, ev.Y)))
				x1 := max(float32(0), min(wDIP, max(p.rightDragStartX, ev.X)))
				y1 := max(float32(0), min(hDIP, max(p.rightDragStartY, ev.Y)))
				p.cropBoxDIP = gfx.Rect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}
				p.win.Invalidate()
			}
			return
		}
		if p.ctrlDragPending {
			if math.Hypot(float64(ev.X-p.ctrlDragX), float64(ev.Y-p.ctrlDragY)) >= 6 {
				p.ctrlDragPending = false
				p.win.ReleaseCapture()
				p.startPinOLEDragOut()
			}
			return
		}
		if p.htmlPressed || p.plain.pressed {
			p.dragText(ev.X, ev.Y)
			return
		}
		if p.ocrDragging {
			if idx := p.nearestOCRWordDIP(ev.X, ev.Y); idx >= 0 && idx != p.ocrCurIdx {
				p.ocrCurIdx = idx
				p.ocrSelStart = min(p.ocrAnchorIdx, p.ocrCurIdx)
				p.ocrSelEnd = max(p.ocrAnchorIdx, p.ocrCurIdx)
				p.win.Invalidate()
			}
			return
		}
		if p.roiDragging {
			p.roiCurX, p.roiCurY = ev.X, ev.Y
			p.win.Invalidate()
			return
		}
		if p.dragging {
			cur := host.CursorPos()
			nx := p.dragWinX + (cur.X - p.dragCurX)
			ny := p.dragWinY + (cur.Y - p.dragCurY)
			stepX := cur.X - p.dragLastCurX
			p.dragLastCurX = cur.X
			p.win.SetPosition(nx, ny)
			p.rec.X, p.rec.Y = nx, ny
			p.repositionCompanionBars()
			if absI(stepX) >= 10 {
				dir := 1
				if stepX < 0 {
					dir = -1
				}
				now := time.Now()
				if now.After(p.shakeWindow) {
					p.shakeFlips = 0
					p.shakeWindow = now.Add(650 * time.Millisecond)
				}
				if p.shakeDir != 0 && dir != p.shakeDir {
					p.shakeFlips++
					if p.shakeFlips >= 4 {
						p.shakeFlips = 0
						p.mgr.HideOrShowExcept(p.rec.ID)
					}
				}
				p.shakeDir = dir
			}
			return
		}
		if p.annotating {
			p.updatePinAnnotHoverCursor(ev.X, ev.Y)
		} else if p.rec.Kind == KindColor && ev.Y >= 104 {
			idx := int((ev.Y - 104) / 22)
			if idx != p.hotRow {
				p.hotRow = idx
				p.win.Invalidate()
			}
			p.win.SetCursor(host.CursorHand)
		} else {
			if p.hotRow != -1 {
				p.hotRow = -1
				p.win.Invalidate()
			}
			if (p.rec.Kind == KindImage && !p.rec.Locked && p.ocrSelectOn && p.ocrReady && !ev.Mods.Alt && p.hitTestOCRWordDIP(ev.X, ev.Y) >= 0) ||
				(p.rec.Kind == KindText && !ev.Mods.Alt && p.onText(ev.X, ev.Y)) {
				p.win.SetCursor(host.CursorIBeam)
			} else {
				p.win.SetCursor(host.CursorArrow)
			}
		}
		if !wasHov {
			p.win.Invalidate()
		}

	case host.EventMouseUp:
		if ev.Button == host.ButtonLeft {
			if p.ctrlDragPending {
				p.ctrlDragPending = false
				p.win.ReleaseCapture()
				p.mgr.toggleSelectPin(p.rec.ID)
				p.win.Invalidate()
				return
			}
			if p.annotating && p.handlePinAnnotMouseUp(ev.X, ev.Y) {
				return
			}
			if p.ocrDragging {
				p.ocrDragging = false
				p.win.ReleaseCapture()
				if p.hasOCRSelection() {
					p.showMarkupBar()
				}
				p.win.Invalidate()
				return
			}
			if p.roiDragging {
				p.roiDragging = false
				p.win.ReleaseCapture()
				if p.baseImg != nil && math.Hypot(float64(ev.X-p.roiStartX), float64(ev.Y-p.roiStartY)) > 10 {
					bx0, by0 := p.mapPinToBaseCoords(min(p.roiStartX, ev.X), min(p.roiStartY, ev.Y))
					bx1, by1 := p.mapPinToBaseCoords(max(p.roiStartX, ev.X), max(p.roiStartY, ev.Y))
					p.roiRect = image.Rect(int(bx0), int(by0), int(bx1), int(by1))
					p.SetThumbnailMode(true)
				}
				p.win.Invalidate()
				return
			}
			if p.dragging {
				p.dragging = false
				p.win.ReleaseCapture()
				p.syncAnnotRecord()
				p.persistPin("drag_move")
			} else {
				p.releaseText(ev.X, ev.Y)
			}
		}
		if ev.Button == host.ButtonRight {
			if p.rightDragPending {
				p.rightDragPending = false
				p.win.ReleaseCapture()
				if p.cropDragActive {
					p.cropDragActive = false
					if p.cropBoxDIP.W >= 12 && p.cropBoxDIP.H >= 12 {
						p.cropConfirm = true
					}
					p.win.Invalidate()
					return
				}
			}
			if !p.gestureMatch("context_menu", "right", ev.Mods, false, false, false) {
				return
			}
			// In annotation mode, right-click cancels active stroke -> deselects drawing tool -> closes external toolbar.
			// Outside annotation mode, right-click ALWAYS opens the context menu immediately (where item 0 toggles highlight border!).
			if p.annotating {
				if p.annotTyping {
					p.commitPinText()
					return
				}
				if p.annotDraw {
					p.annotDraw = false
					p.annotDraft = nil
					p.win.ReleaseCapture()
					_ = p.doc.DiscardLastUndo()
					p.bmpDirty = true
					p.win.Invalidate()
					return
				}
				if p.doc.SelectedID != 0 {
					p.doc.SelectedID = 0
					p.win.Invalidate()
					return
				}
				if p.annotTool != annotate.ToolNone {
					p.annotTool = annotate.ToolNone
					p.win.SetCursor(host.CursorArrow)
					if p.annotBar != nil {
						p.annotBar.Invalidate()
					}
				} else {
					p.setAnnotating(false)
				}
				return
			}
			p.showContextMenu(ev.X, ev.Y)
		}

	case host.EventMouseDoubleClick:
		if ev.Button == host.ButtonLeft {
			if p.annotating {
				p.handlePinAnnotDoubleClick(ev.X, ev.Y)
				return
			}
			if p.rec.Kind == KindText && !ev.Mods.Ctrl && !ev.Mods.Alt && !ev.Mods.Shift && p.selectTextWordAt(ev.X, ev.Y) {
				return
			}
			if p.rec.Kind == KindFile && len(p.rec.Files) > 0 {
				idx := min(len(p.rec.Files)-1, max(0, int((ev.Y-10)/26)))
				shellexec.Start(p.rec.Files[idx], "", "")
				return
			}
			if p.gestureMatch("copy_close", "doubleleft", ev.Mods, true, false, false) {
				p.copyPinContent(false, false, i18n.Tr("已复制并关闭"))
				p.CloseToHistory()
				return
			}
			if p.gestureMatch("copy_text", "doubleleft", ev.Mods, false, false, true) {
				if p.rec.Kind == KindText {
					p.copyPinContent(true, false, i18n.Tr("已复制文本"))
				} else if p.mgr.opts.OnOCR != nil {
					if im := p.ExportImage(true); im != nil {
						go p.mgr.opts.OnOCR(im)
					}
				}
				return
			}
			if ev.Mods.Shift {
				p.SetThumbnailMode(!p.roiMode)
				return
			}
			if p.gestureMatch("close", "doubleleft", ev.Mods, false, false, false) {
				p.CloseToHistory()
			}
		}

	case host.EventChar:
		if p.annotating && p.annotTyping {
			p.handlePinTextChar(ev.Rune)
		}
	case host.EventIMECommit:
		if p.annotating && p.annotTyping {
			p.annotTextEdit.CommitIME(ev.Text)
			p.syncPinTextDraft()
		}
	case host.EventIMEUpdate:
		if p.annotating && p.annotTyping {
			p.annotTextEdit.UpdateIME(ev.Text, ev.CursorPos)
			p.syncPinTextDraft()
		}
	case host.EventIMEEnd:
		if p.annotating && p.annotTyping {
			p.annotTextEdit.ClearIME()
			p.syncPinTextDraft()
		}
	case host.EventKeyDown:
		p.handleKeyDown(ev)
	}
}

func (p *PinWindow) applyPinAnnotStroke(w float32) {
	p.annotStroke = w
	if p.annotTyping && p.annotDraft != nil && p.annotDraft.Tool == annotate.ToolText {
		p.annotDraft.FontSize = max(14, w*5)
		annotate.SyncTextItemBounds(p.annotDraft)
		p.bmpDirty = true
		p.win.Invalidate()
	} else if sel := p.doc.Selected(); sel != nil {
		if sel.Tool == annotate.ToolText {
			sel.FontSize = max(14, w*5)
			annotate.SyncTextItemBounds(sel)
		} else {
			sel.StrokeWidth = w
		}
		p.bmpDirty = true
		p.win.Invalidate()
	}
}

func (p *PinWindow) commitPinText() {
	if !p.annotTyping {
		return
	}
	if p.win != nil {
		p.win.CancelIME()
		p.win.SetIMEEnabled(false)
	}
	p.annotTextEdit.ClearIME()
	if p.annotDraft != nil {
		finalTxt := p.annotTextEdit.String()
		p.annotDraft.Text = finalTxt
		if strings.TrimSpace(finalTxt) == "" {
			p.doc.Delete(p.annotDraft.ID)
		} else {
			annotate.SyncTextItemBounds(p.annotDraft)
			p.doc.SelectedID = p.annotDraft.ID
		}
	}
	p.annotTyping = false
	p.annotTextPress = false
	p.annotTextDrag = false
	p.annotDraft = nil
	p.annotTextEdit.SetText("")
	p.bmpDirty = true
	if p.win != nil && !p.win.Closed() {
		p.win.Invalidate()
	}
	if p.annotBar != nil && !p.annotBar.Closed() {
		p.annotBar.Invalidate()
	}
}

func (p *PinWindow) startPinTextEdit(it *annotate.Item) {
	if it == nil {
		return
	}
	if p.annotTyping && p.annotDraft != nil && p.annotDraft != it {
		p.commitPinText()
	}
	p.doc.SelectedID = it.ID
	p.annotDraft = it
	p.annotTyping = true
	p.annotTextEdit.SetText(it.Text)
	annotate.SyncTextItemBounds(it)
	if p.win != nil {
		p.win.SetIMEEnabled(true)
		p.win.Activate()
	}
	p.bmpDirty = true
	if p.win != nil && !p.win.Closed() {
		p.win.Invalidate()
	}
}

func (p *PinWindow) syncPinTextDraft() {
	if p.annotDraft == nil {
		return
	}
	p.annotDraft.Text = p.annotTextEdit.DisplayString()
	annotate.SyncTextItemBounds(p.annotDraft)
	p.bmpDirty = true
	if p.win != nil && !p.win.Closed() {
		p.win.Invalidate()
	}
}

func (p *PinWindow) handlePinTextChar(r rune) {
	if r < 0x20 || p.annotDraft == nil {
		return
	}
	p.annotTextEdit.InsertChar(r)
	p.syncPinTextDraft()
}

func (p *PinWindow) pinGizmoTols() (float32, float32) {
	if p.baseImg == nil || p.win == nil {
		return 8.5, 6.5
	}
	src := p.baseImg.Bounds()
	if p.roiMode && !p.roiRect.Empty() {
		src = p.roiRect.Intersect(src)
	}
	inv := float32(max(1, src.Dx())) / max(1, p.win.WidthDIP())
	return 8.5 * inv, 6.5 * inv
}

func (p *PinWindow) mapBaseBoxToPinDIP(b annotate.RectF, padDIP float32) gfx.Rect {
	if p.baseImg == nil || p.win == nil {
		return gfx.Rect{X: b.X - padDIP, Y: b.Y - padDIP, W: b.W + padDIP*2, H: b.H + padDIP*2}
	}
	wD, hD := max(1, p.win.WidthDIP()), max(1, p.win.HeightDIP())
	src := p.baseImg.Bounds()
	if p.roiMode && !p.roiRect.Empty() {
		src = p.roiRect.Intersect(src)
	}
	sx := wD / float32(max(1, src.Dx()))
	sy := hD / float32(max(1, src.Dy()))
	rx := (b.X - float32(src.Min.X)) * sx
	ry := (b.Y - float32(src.Min.Y)) * sy
	return gfx.Rect{X: rx - padDIP, Y: ry - padDIP, W: b.W*sx + padDIP*2, H: b.H*sy + padDIP*2}
}

func (p *PinWindow) computePinHotGizmo(xDIP, yDIP float32) annotate.GizmoPart {
	bx, by := p.mapPinToBaseCoords(xDIP, yDIP)
	cTol, bTol := p.pinGizmoTols()
	if p.annotTyping && p.annotDraft != nil {
		box := annotate.ItemGizmoBounds(p.annotDraft)
		padD := float32(1.5)
		if p.annotDraft.TextBg {
			padD = 3.0
		}
		if annotate.HitTestGizmoDeleteDIP(p.mapBaseBoxToPinDIP(box, padD), 1.0, 0, xDIP, yDIP) {
			return annotate.GizmoDelete
		}
		return annotate.HitTestGizmo(box, bx, by, cTol, bTol)
	}
	if !p.annotDraw {
		if sel := p.doc.Selected(); sel != nil {
			box := annotate.ItemGizmoBounds(sel)
			if annotate.HitTestGizmoDeleteDIP(p.mapBaseBoxToPinDIP(box, 4.0), 1.0, 0, xDIP, yDIP) {
				return annotate.GizmoDelete
			}
			return annotate.HitTestGizmo(box, bx, by, cTol, bTol)
		}
	}
	return annotate.GizmoNone
}

func (p *PinWindow) updatePinAnnotHoverCursor(xDIP, yDIP float32) {
	part := p.computePinHotGizmo(xDIP, yDIP)
	if part != p.annotHotGizmo {
		p.annotHotGizmo = part
		p.win.Invalidate()
	}
	switch part {
	case annotate.GizmoDelete:
		p.win.SetCursor(host.CursorHand)
		return
	case annotate.GizmoNW, annotate.GizmoSE:
		p.win.SetCursor(host.CursorSizeNWSE)
		return
	case annotate.GizmoNE, annotate.GizmoSW:
		p.win.SetCursor(host.CursorSizeNESW)
		return
	case annotate.GizmoBorder:
		p.win.SetCursor(host.CursorSizeAll)
		return
	case annotate.GizmoInside:
		if p.annotTyping && p.annotDraft != nil && (len(p.annotTextEdit.Runes) > 0 || p.annotTextEdit.IMEComp != "") {
			p.win.SetCursor(host.CursorIBeam)
		} else {
			p.win.SetCursor(host.CursorSizeAll)
		}
		return
	}
	bx, by := p.mapPinToBaseCoords(xDIP, yDIP)
	if hit := p.doc.HitTest(bx, by, p.annotTool, annotate.HighlighterLine, false, false); hit != nil {
		p.win.SetCursor(host.CursorSizeAll)
		return
	}
	if p.annotTool == annotate.ToolText {
		p.win.SetCursor(host.CursorIBeam)
	} else if p.annotTool != annotate.ToolNone {
		p.win.SetCursor(host.CursorCross)
	} else {
		p.win.SetCursor(host.CursorArrow)
	}
}

func (p *PinWindow) handlePinAnnotMouseDown(xDIP, yDIP float32) bool {
	bx, by := p.mapPinToBaseCoords(xDIP, yDIP)
	cTol, bTol := p.pinGizmoTols()
	if p.annotTyping && p.annotDraft != nil {
		box := annotate.ItemGizmoBounds(p.annotDraft)
		padD := float32(1.5)
		if p.annotDraft.TextBg {
			padD = 3.0
		}
		if annotate.HitTestGizmoDeleteDIP(p.mapBaseBoxToPinDIP(box, padD), 1.0, 0, xDIP, yDIP) {
			id := p.annotDraft.ID
			p.annotTyping = false
			p.annotDraft = nil
			p.annotTextEdit.SetText("")
			p.win.SetIMEEnabled(false)
			p.doc.Delete(id)
			p.annotHotGizmo = annotate.GizmoNone
			p.bmpDirty = true
			p.win.Invalidate()
			return true
		}
		part := annotate.HitTestGizmo(box, bx, by, cTol, bTol)
		if part.IsCorner() {
			p.doc.SaveUndo()
			p.annotResizePart = part
			p.annotResizeOrig = p.annotDraft.Clone()
			p.annotResizeBox = box
			p.win.SetCapture()
			p.win.Invalidate()
			return true
		}
		if part == annotate.GizmoBorder || part == annotate.GizmoInside {
			p.annotTextPress = true
			p.annotTextDrag = part == annotate.GizmoBorder || (len(p.annotTextEdit.Runes) == 0 && p.annotTextEdit.IMEComp == "")
			if p.annotTextDrag {
				p.doc.SaveUndo()
			}
			p.annotPressX, p.annotPressY = bx, by
			p.annotMoveLastX, p.annotMoveLastY = bx, by
			p.win.SetCapture()
			p.win.Invalidate()
			return true
		}
		p.commitPinText()
	} else if !p.annotDraw && p.doc.Selected() != nil {
		sel := p.doc.Selected()
		box := annotate.ItemGizmoBounds(sel)
		if annotate.HitTestGizmoDeleteDIP(p.mapBaseBoxToPinDIP(box, 4.0), 1.0, 0, xDIP, yDIP) {
			p.doc.DeleteSelected()
			p.annotHotGizmo = annotate.GizmoNone
			p.bmpDirty = true
			p.win.Invalidate()
			return true
		}
		part := annotate.HitTestGizmo(box, bx, by, cTol, bTol)
		if part.IsCorner() {
			p.doc.SaveUndo()
			p.annotResizePart = part
			p.annotResizeOrig = sel.Clone()
			p.annotResizeBox = box
			p.win.SetCapture()
			p.win.Invalidate()
			return true
		}
	}

	if hit := p.doc.HitTest(bx, by, p.annotTool, annotate.HighlighterLine, false, false); hit != nil {
		p.annotWasSelected = (p.doc.SelectedID == hit.ID)
		p.annotPressX, p.annotPressY = bx, by
		p.doc.SelectedID = hit.ID
		p.doc.SaveUndo()
		p.annotMoving = true
		p.annotMoveLastX, p.annotMoveLastY = bx, by
		p.win.SetCapture()
		p.win.Invalidate()
		return true
	}
	hadSel := p.doc.SelectedID != 0
	p.doc.SelectedID = 0
	if p.annotTool == annotate.ToolNone {
		if hadSel {
			p.win.Invalidate()
			return true
		}
		return false // allow dragging pin window when annotTool == ToolNone and blank area clicked!
	}
	if p.annotTool == annotate.ToolText && hadSel {
		p.win.Invalidate()
		return true
	}
	p.startPinAnnotation(xDIP, yDIP)
	return true
}

func (p *PinWindow) handlePinAnnotMouseMove(xDIP, yDIP float32, shift bool) bool {
	bx, by := p.mapPinToBaseCoords(xDIP, yDIP)
	if p.annotResizePart.IsCorner() && p.annotResizeOrig != nil {
		var target *annotate.Item
		if p.annotTyping && p.annotDraft != nil {
			target = p.annotDraft
		} else {
			target = p.doc.Selected()
		}
		if target != nil {
			annotate.ScaleItemFromCorner(p.annotResizeOrig, target, p.annotResizePart, p.annotResizeBox, annotate.Pt{X: bx, Y: by})
			p.bmpDirty = true
			p.win.Invalidate()
		}
		return true
	}
	if p.annotTextPress && p.annotTyping && p.annotDraft != nil {
		if !p.annotTextDrag && math.Hypot(float64(bx-p.annotPressX), float64(by-p.annotPressY)) >= 3.0 {
			p.doc.SaveUndo()
			p.annotTextDrag = true
		}
		if p.annotTextDrag {
			p.annotDraft.Translate(bx-p.annotMoveLastX, by-p.annotMoveLastY)
			p.annotMoveLastX, p.annotMoveLastY = bx, by
			p.bmpDirty = true
			p.win.Invalidate()
		}
		return true
	}
	if p.annotMoving {
		if sel := p.doc.Selected(); sel != nil {
			sel.Translate(bx-p.annotMoveLastX, by-p.annotMoveLastY)
			p.annotMoveLastX, p.annotMoveLastY = bx, by
			p.bmpDirty = true
			p.win.Invalidate()
		}
		return true
	}
	if p.annotDraw && p.annotDraft != nil {
		p.movePinAnnotation(xDIP, yDIP, shift)
		return true
	}
	return false
}

func (p *PinWindow) handlePinAnnotMouseUp(xDIP, yDIP float32) bool {
	bx, by := p.mapPinToBaseCoords(xDIP, yDIP)
	if p.annotResizePart != annotate.GizmoNone {
		p.annotResizePart = annotate.GizmoNone
		p.annotResizeOrig = nil
		p.win.ReleaseCapture()
		p.bmpDirty = true
		p.win.Invalidate()
		return true
	}
	if p.annotTextPress {
		p.annotTextPress = false
		p.annotTextDrag = false
		p.win.ReleaseCapture()
		p.bmpDirty = true
		p.win.Invalidate()
		return true
	}
	if p.annotMoving {
		moved := math.Hypot(float64(bx-p.annotPressX), float64(by-p.annotPressY))
		wasSel := p.annotWasSelected
		p.annotMoving = false
		p.annotWasSelected = false
		p.win.ReleaseCapture()
		if wasSel && moved < 3.0 {
			if sel := p.doc.Selected(); sel != nil && sel.Tool == annotate.ToolText {
				p.startPinTextEdit(sel)
				return true
			}
		}
		p.bmpDirty = true
		p.win.Invalidate()
		return true
	}
	if p.annotDraw {
		p.annotDraw = false
		p.annotDraft = nil
		p.doc.SelectedID = 0
		p.win.ReleaseCapture()
		p.bmpDirty = true
		p.win.Invalidate()
		if p.annotBar != nil {
			p.annotBar.Invalidate()
		}
		return true
	}
	return false
}

func (p *PinWindow) handlePinAnnotDoubleClick(xDIP, yDIP float32) {
	bx, by := p.mapPinToBaseCoords(xDIP, yDIP)
	if hit := p.doc.HitTestText(bx, by); hit != nil {
		p.annotTool = annotate.ToolText
		if p.annotBar != nil {
			p.annotBar.Invalidate()
		}
		p.startPinTextEdit(hit)
	}
}

func (p *PinWindow) handlePinAnnotKeyDown(ev host.Event) bool {
	if p.annotTyping && p.annotDraft != nil {
		switch ev.VK {
		case 0x1B:
			p.commitPinText()
		case 0x0D:
			if ev.Mods.Shift {
				p.annotTextEdit.InsertNewline()
				p.syncPinTextDraft()
			} else {
				p.commitPinText()
			}
		case 0x08:
			if p.annotTextEdit.Backspace() {
				p.syncPinTextDraft()
			}
		case 0x2E:
			if p.annotTextEdit.Delete() {
				p.syncPinTextDraft()
			}
		case 0x25:
			p.annotTextEdit.MoveLeft()
			p.win.Invalidate()
		case 0x27:
			p.annotTextEdit.MoveRight()
			p.win.Invalidate()
		case 0x24:
			p.annotTextEdit.MoveHome()
			p.win.Invalidate()
		case 0x23:
			p.annotTextEdit.MoveEnd()
			p.win.Invalidate()
		case 'V':
			if ev.Mods.Ctrl {
				if txt, err := winclip.Text(context.Background()); err == nil && txt != "" {
					p.annotTextEdit.Paste(txt)
					p.syncPinTextDraft()
				}
			}
		}
		return true
	}
	if ev.VK == 0x2E || ev.VK == 0x08 {
		if p.doc.DeleteSelected() {
			p.bmpDirty = true
			p.win.Invalidate()
			if p.annotBar != nil {
				p.annotBar.Invalidate()
			}
			return true
		}
	}
	if !ev.Mods.Ctrl && !ev.Mods.Alt && !ev.Mods.Shift {
		var nextTool annotate.ToolKind
		switch ev.VK {
		case '1':
			nextTool = annotate.ToolGeometry
		case '2':
			nextTool = annotate.ToolArrow
		case '3':
			nextTool = annotate.ToolBrokenLine
		case '4':
			nextTool = annotate.ToolPencil
		case '5':
			nextTool = annotate.ToolHighlighter
		case '6':
			nextTool = annotate.ToolText
		case '7':
			nextTool = annotate.ToolSerial
		case '8':
			nextTool = annotate.ToolMosaic
		case '9':
			nextTool = annotate.ToolEraser
		}
		if nextTool != annotate.ToolNone {
			if p.annotTool == nextTool {
				p.annotTool = annotate.ToolNone
			} else {
				p.annotTool = nextTool
			}
			if p.annotBar != nil {
				p.annotBar.Invalidate()
			}
			p.win.Invalidate()
			return true
		}
	}
	return false
}

func (p *PinWindow) drawPinAnnotGizmo(c *gfx.Canvas, now time.Time) bool {
	if p.annotTyping && p.annotDraft != nil {
		padD := float32(1.5)
		if p.annotDraft.TextBg {
			padD = 3.0
		}
		boxR := p.mapBaseBoxToPinDIP(annotate.ItemGizmoBounds(p.annotDraft), padD)
		caretOn := (now.UnixMilli()/520)%2 == 0
		cx, cy, lh := annotate.DrawInlineTextEditorOverlay(c, p.annotDraft, boxR, 1.0, &p.annotTextEdit, caretOn, p.annotHotGizmo)
		p.win.SetIMECaretDIP(cx, cy, max(16, lh))
		return true
	}
	if sel := p.doc.Selected(); sel != nil && !p.annotDraw {
		boxR := p.mapBaseBoxToPinDIP(annotate.ItemGizmoBounds(sel), 4.0)
		annotate.DrawSelectionGizmo(c, boxR, 1.0, p.annotHotGizmo, sel.Tool == annotate.ToolText)
	}
	return false
}

func (p *PinWindow) startPinAnnotation(xDIP, yDIP float32) {
	bx, by := p.mapPinToBaseCoords(xDIP, yDIP)
	col := p.annotColor
	if p.annotTool == annotate.ToolHighlighter {
		pal := annotate.DefaultHighlighterPalette()
		found := false
		for _, hc := range pal {
			if hc == col {
				found = true
				break
			}
		}
		if !found {
			col = pal[0]
			p.annotColor = col
		}
	}
	if p.annotTool == annotate.ToolText {
		fs := max(16, p.annotStroke*5)
		tw, th := annotate.MeasureTextBounds("", fs, false, false, 4)
		it := &annotate.Item{
			Tool:     annotate.ToolText,
			Color:    col,
			Opacity:  1,
			FontName: "Microsoft YaHei UI",
			FontSize: fs,
			Rect:     annotate.RectF{X: bx, Y: by, W: tw, H: th},
			Wrap:     annotate.WrapWordOrAnywhere,
		}
		p.doc.Add(it)
		p.startPinTextEdit(it)
		if p.annotBar != nil {
			p.annotBar.Invalidate()
		}
		return
	}
	it := &annotate.Item{
		Tool:            p.annotTool,
		Color:           col,
		Opacity:         1,
		Start:           annotate.Pt{X: bx, Y: by},
		End:             annotate.Pt{X: bx, Y: by},
		Rect:            annotate.RectF{X: bx, Y: by, W: 0, H: 0},
		StrokeWidth:     p.annotStroke,
		GeoShape:        annotate.ShapeRect,
		ArrowShape:      annotate.ArrowSolid,
		RoundJoin:       true,
		RoundCap:        true,
		SmoothStroke:    true,
		HighlighterMode: annotate.HighlighterLine,
		Blend:           annotate.BlendMultiply,
		SerialFormat:    annotate.SerialArabic,
		SerialStyle:     annotate.SerialSolidCircle,
		SerialNumber:    p.doc.NextSerialNumber(annotate.SerialArabic),
		SerialSize:      28,
		MosaicMode:      annotate.MosaicPixelate,
		MosaicBrush:     true,
		MosaicStrength:  16,
		EraserBrush:     true,
	}
	switch p.annotTool {
	case annotate.ToolPencil, annotate.ToolHighlighter, annotate.ToolMosaic, annotate.ToolEraser:
		it.Points = []annotate.Pt{{X: bx, Y: by}}
		if p.annotTool == annotate.ToolHighlighter {
			it.StrokeWidth = max(16, p.annotStroke*4)
		} else if p.annotTool == annotate.ToolMosaic || p.annotTool == annotate.ToolEraser {
			it.StrokeWidth = max(14, p.annotStroke*3.5)
		}
	case annotate.ToolBrokenLine:
		it.Points = []annotate.Pt{{X: bx, Y: by}, {X: bx, Y: by}}
		it.SmoothStroke = false
	}
	if p.annotTool == annotate.ToolSpotlight {
		it.GeoShape = annotate.ShapeEllipse
	}
	p.doc.Add(it)
	p.annotDraft = it
	p.annotDraw = true
	p.win.SetCapture()
	p.bmpDirty = true
	p.win.Invalidate()
	if p.annotBar != nil {
		p.annotBar.Invalidate()
	}
}

func (p *PinWindow) movePinAnnotation(xDIP, yDIP float32, shift bool) {
	if p.annotDraft == nil {
		return
	}
	bx, by := p.mapPinToBaseCoords(xDIP, yDIP)
	it := p.annotDraft
	switch it.Tool {
	case annotate.ToolPencil, annotate.ToolHighlighter, annotate.ToolMosaic, annotate.ToolEraser:
		it.Points = append(it.Points, annotate.Pt{X: bx, Y: by})
		it.End = annotate.Pt{X: bx, Y: by}
	case annotate.ToolBrokenLine:
		if len(it.Points) >= 2 {
			it.Points[len(it.Points)-1] = annotate.Pt{X: bx, Y: by}
		}
	case annotate.ToolArrow:
		it.End = annotate.Pt{X: bx, Y: by}
	case annotate.ToolSerial:
		if math.Hypot(float64(bx-it.Start.X), float64(by-it.Start.Y)) > 16 {
			it.HasArrow = true
			it.ArrowTip = annotate.Pt{X: bx, Y: by}
		}
	default:
		w, h := bx-it.Start.X, by-it.Start.Y
		if shift {
			m := float32(math.Max(math.Abs(float64(w)), math.Abs(float64(h))))
			if w < 0 {
				w = -m
			} else {
				w = m
			}
			if h < 0 {
				h = -m
			} else {
				h = m
			}
		}
		it.Rect = annotate.RectF{X: it.Start.X, Y: it.Start.Y, W: w, H: h}
	}
	p.bmpDirty = true
	p.win.Invalidate()
}

func (p *PinWindow) keyMatch(id string, ev host.Event, fallbackVK uint32, fCtrl, fShift, fAlt bool) bool {
	if p.mgr != nil && p.mgr.opts.Shortcuts != nil {
		return p.mgr.opts.Shortcuts.Match(id, ev.VK, ev.Mods.Ctrl, ev.Mods.Shift, ev.Mods.Alt)
	}
	return ev.VK == fallbackVK && ev.Mods.Ctrl == fCtrl && ev.Mods.Shift == fShift && ev.Mods.Alt == fAlt
}

func (p *PinWindow) gestureMatch(id, trigger string, mods host.Modifiers, fCtrl, fShift, fAlt bool) bool {
	if p.mgr != nil && p.mgr.opts.Gestures != nil {
		return p.mgr.opts.Gestures.Match(id, trigger, mods.Ctrl, mods.Shift, mods.Alt)
	}
	return mods.Ctrl == fCtrl && mods.Shift == fShift && mods.Alt == fAlt
}

func (p *PinWindow) handleKeyDown(ev host.Event) {
	vk := ev.VK
	if p.cropConfirm {
		switch vk {
		case 0x0D: // Enter confirms crop
			p.applyTwoStageCrop()
			return
		case 0x1B: // Esc cancels crop
			p.cropConfirm = false
			p.win.Invalidate()
			return
		}
	}
	if p.annotating && p.handlePinAnnotKeyDown(ev) {
		return
	}

	// Dynamic Pin (GIF/WebP/APNG) dedicated playback shortcuts
	if p.rec.Kind == KindDynamic {
		switch {
		case p.keyMatch("dynpin.play_pause", ev, 0x20, false, false, false):
			p.playing = !p.playing
			p.lastTick = time.Now()
			p.win.Invalidate()
			return
		case p.keyMatch("dynpin.prev_frame", ev, 0x25, false, false, false):
			p.playing = false
			if len(p.frames) > 0 {
				p.frameIdx = (p.frameIdx + len(p.frames) - 1) % len(p.frames)
				p.bmpDirty = true
				p.win.Invalidate()
			}
			return
		case p.keyMatch("dynpin.next_frame", ev, 0x27, false, false, false):
			p.playing = false
			if len(p.frames) > 0 {
				p.frameIdx = (p.frameIdx + 1) % len(p.frames)
				p.bmpDirty = true
				p.win.Invalidate()
			}
			return
		case p.keyMatch("dynpin.speed_cycle", ev, 'S', false, false, false):
			speeds := []float64{0.5, 1.0, 1.5, 2.0}
			next := speeds[0]
			for i, s := range speeds {
				if math.Abs(p.playSpeed-s) < 0.05 {
					next = speeds[(i+1)%len(speeds)]
					break
				}
			}
			p.playSpeed = next
			p.showHUD(i18n.Trf("倍速 %.1fx", p.playSpeed))
			return
		case vk == 0x26 && !ev.Mods.Ctrl:
			p.playSpeed = min(8.0, p.playSpeed*1.5)
			p.showHUD(i18n.Trf("倍速 %.1fx", p.playSpeed))
			return
		case vk == 0x28 && !ev.Mods.Ctrl:
			p.playSpeed = max(0.1, p.playSpeed*2.0/3.0)
			p.showHUD(i18n.Trf("倍速 %.1fx", p.playSpeed))
			return
		case vk == 'R' && !ev.Mods.Ctrl && !ev.Mods.Shift && !ev.Mods.Alt:
			p.playSpeed = 1.0
			p.showHUD(i18n.Tr("倍速 1.0x"))
			return
		}
	}

	// Rebindable Shared & Pin Window shortcuts
	switch {
	case p.keyMatch("pin.destroy_esc", ev, 0x1B, false, true, false):
		p.Destroy()
		return
	case p.keyMatch("pin.close", ev, 0x1B, false, false, false) || p.keyMatch("shared.cancel", ev, 0x1B, false, false, false):
		if p.annotating {
			p.setAnnotating(false)
			return
		}
		p.CloseToHistory()
		return
	case p.keyMatch("pin.close_w", ev, 'W', true, false, false):
		p.CloseToHistory()
		return
	case p.keyMatch("pin.destroy", ev, 'D', true, false, false):
		p.Destroy()
		return
	case p.keyMatch("pin.click_through", ev, 'T', true, true, false):
		p.SetClickThrough(!p.clickThrough)
		return
	case p.keyMatch("shared.undo", ev, 'Z', true, false, false):
		p.undoAction()
		return
	case p.keyMatch("shared.redo", ev, 'Y', true, false, false):
		p.redoAction()
		return
	case p.keyMatch("shared.stitch", ev, 'D', false, false, true):
		p.mgr.openStitchForSelection(p)
		return
	case p.keyMatch("shared.ocr", ev, 'C', false, true, false):
		if p.mgr.opts.OnOCR != nil {
			if im := p.ExportImage(true); im != nil {
				go p.mgr.opts.OnOCR(im)
			}
		}
		return
	case p.keyMatch("shared.translate", ev, 'Q', true, false, false):
		if p.mgr.opts.OnTranslate != nil {
			go p.mgr.opts.OnTranslate(p.ExportImage(true), p.rec.TextBody)
		}
		return
	case p.keyMatch("shared.table", ev, 'Q', false, true, false):
		if p.mgr.opts.OnTableOCR != nil {
			if im := p.ExportImage(true); im != nil {
				go p.mgr.opts.OnTableOCR(im)
			}
		}
		return
	case p.keyMatch("shared.formula", ev, 'F', false, true, false):
		if p.mgr.opts.OnFormulaOCR != nil {
			if im := p.ExportImage(true); im != nil {
				go p.mgr.opts.OnFormulaOCR(im)
			}
		}
		return
	case p.keyMatch("shared.document", ev, 'E', false, true, false):
		if p.mgr.opts.OnDocOCR != nil {
			if im := p.ExportImage(true); im != nil {
				go p.mgr.opts.OnDocOCR(im)
			}
		}
		return
	case p.keyMatch("shared.save", ev, 'S', true, false, false):
		if p.mgr.opts.OnOpenSave != nil {
			if im := p.ExportImage(true); im != nil {
				go p.mgr.opts.OnOpenSave(im)
			}
		}
		return
	case p.keyMatch("imgpin.copy_orig", ev, 'C', true, true, false):
		p.copyPinContent(true, false, i18n.Tr("已复制原图"))
		return
	case p.keyMatch("shared.copy", ev, 'C', true, false, false) || (vk == 'C' && ev.Mods.Ctrl && ev.Mods.Alt):
		if p.hasOCRSelection() {
			p.copySelectedOCRText()
			return
		}
		p.copyPinContent(ev.Mods.Shift, ev.Mods.Alt, i18n.Tr("已复制"))
		return
	case p.keyMatch("pin.zoom_reset", ev, '0', true, false, false):
		p.setZoom(1.0)
		p.showHUD(i18n.Tr("缩放: 100%"))
		return
	case p.keyMatch("pin.opacity_up", ev, 0x26, true, false, false):
		p.adjustOpacity(+0.05)
		return
	case p.keyMatch("pin.opacity_down", ev, 0x28, true, false, false):
		p.adjustOpacity(-0.05)
		return
	case p.keyMatch("pin.zoom_in", ev, 0xBB, false, false, false):
		p.adjustZoom(0.10)
		return
	case p.keyMatch("pin.zoom_out", ev, 0xBD, false, false, false):
		p.adjustZoom(-0.10)
		return
	case p.keyMatch("pin.shadow", ev, 'W', false, false, false):
		p.rec.Shadow = !p.rec.Shadow
		p.syncWindowChrome()
		p.syncAnnotRecord()
		p.persistPin("toggle_shadow")
		p.win.Invalidate()
		return
	case p.keyMatch("pin.topmost", ev, 'T', false, false, false):
		p.rec.TopMost = !p.rec.TopMost
		p.win.SetTopMost(p.rec.TopMost)
		p.syncAnnotRecord()
		p.persistPin("toggle_topmost")
		if p.rec.TopMost {
			p.showHUD(i18n.Tr("已置顶"))
		} else {
			p.showHUD(i18n.Tr("已取消置顶"))
		}
		return
	case p.keyMatch("pin.lock", ev, 'L', false, false, false):
		p.rec.Locked = !p.rec.Locked
		p.syncWindowChrome()
		p.syncAnnotRecord()
		p.persistPin("toggle_locked")
		if p.rec.Locked {
			p.showHUD(i18n.Tr("已锁定 (右键解锁)"))
		} else {
			p.showHUD(i18n.Tr("已解锁"))
		}
		return
	case p.keyMatch("pin.hide", ev, 'B', false, false, false):
		p.SetHidden(true)
		return
	case p.keyMatch("pin.group_move", ev, 'G', false, false, false):
		if p.mgr != nil {
			p.mgr.ShowGroupSwitcherHUD()
		}
		return
	case p.keyMatch("pin.roi_mode", ev, 'R', false, false, false):
		if p.rec.Kind != KindWindow {
			p.SetThumbnailMode(!p.roiMode)
		}
		return
	case p.keyMatch("imgpin.annotate", ev, 0x20, false, false, false):
		if p.rec.Kind == KindImage && p.baseImg != nil {
			p.setAnnotating(!p.annotating)
		}
		return
	case p.keyMatch("imgpin.hide_annot", ev, 'H', false, false, false):
		p.doc.Hidden = !p.doc.Hidden
		p.bmpDirty = true
		p.win.Invalidate()
		return
	case p.keyMatch("imgpin.alpha_cycle", ev, 'A', false, false, false):
		if p.rec.Kind == KindImage {
			p.rec.AlphaMode = AlphaMode((int(p.rec.AlphaMode) + 1) % 3)
			p.syncAnnotRecord()
			p.persistPin("toggle_alpha_mode")
			p.win.Invalidate()
		}
		return
	case p.keyMatch("imgpin.qr_decode", ev, 'Q', false, false, false):
		if p.rec.Kind == KindImage {
			p.decodeQRAndCopy()
		}
		return
	case p.keyMatch("txtpin.ignore_fmt", ev, 'F', false, false, false):
		p.toggleIgnoreFmt()
		return
	case p.rec.Kind == KindText && p.keyMatch("txtpin.select_all", ev, 'A', true, false, false):
		p.selectAllText()
		return
	case p.keyMatch("winpin.freeze", ev, 'P', false, false, false):
		if p.rec.Kind == KindWindow && p.liveMirror != nil {
			p.freezeLiveWindowToImage()
		}
		return
	case p.keyMatch("imgpin.rot_cw", ev, '1', false, false, false):
		if p.rec.Kind == KindWindow {
			p.showHUD(i18n.Tr("窗口贴图不支持旋转，按 P 冻结为图片后可变换"))
			return
		}
		p.pushTransformUndo()
		p.rec.Transform.Rot90 = (p.rec.Transform.Rot90 + 1) % 4
		p.bmpDirty = true
		p.showHUD(i18n.Tr("顺时针旋转 90°"))
		return
	case p.keyMatch("imgpin.rot_ccw", ev, '2', false, false, false):
		if p.rec.Kind == KindWindow {
			p.showHUD(i18n.Tr("窗口贴图不支持旋转，按 P 冻结为图片后可变换"))
			return
		}
		p.pushTransformUndo()
		p.rec.Transform.Rot90 = (p.rec.Transform.Rot90 + 3) % 4
		p.bmpDirty = true
		p.showHUD(i18n.Tr("逆时针旋转 90°"))
		return
	case p.keyMatch("imgpin.flip_h", ev, '3', false, false, false):
		if p.rec.Kind == KindWindow {
			p.showHUD(i18n.Tr("窗口贴图不支持翻转，按 P 冻结为图片后可变换"))
			return
		}
		p.pushTransformUndo()
		p.rec.Transform.FlipH = !p.rec.Transform.FlipH
		p.bmpDirty = true
		p.showHUD(i18n.Tr("水平翻转"))
		return
	case p.keyMatch("imgpin.flip_v", ev, '4', false, false, false):
		if p.rec.Kind == KindWindow {
			p.showHUD(i18n.Tr("窗口贴图不支持翻转，按 P 冻结为图片后可变换"))
			return
		}
		p.pushTransformUndo()
		p.rec.Transform.FlipV = !p.rec.Transform.FlipV
		p.bmpDirty = true
		p.showHUD(i18n.Tr("垂直翻转"))
		return
	case p.keyMatch("imgpin.reset_xform", ev, '0', false, false, false):
		p.pushTransformUndo()
		p.rec.Transform = TransformState{}
		p.rec.Opacity = p.mgr.opts.DefaultOpacity
		p.applyOpacity()
		p.bmpDirty = true
		p.win.Invalidate()
		return
	}

	// Additional helper keys (grayscale/invert/brightness, opacity [/], solo view V, text select E, arrow nudge)
	switch vk {
	case 'V':
		if !ev.Mods.Ctrl && !ev.Mods.Alt {
			p.mgr.HideOrShowExcept(p.rec.ID)
		}
	case 'E':
		if !ev.Mods.Ctrl && !ev.Mods.Alt && !ev.Mods.Shift {
			p.textSelect = !p.textSelect
			if p.rec.Kind == KindText {
				if p.textSelect {
					p.showHUD(i18n.Tr("拖文字选中，拖空白处移动"))
				} else {
					p.showHUD(i18n.Tr("拖动任意处移动贴图 (按 E 恢复选字)"))
				}
			}
			p.win.Invalidate()
		}
	case 0xDB: // '['
		p.adjustOpacity(-0.10)
	case 0xDD: // ']'
		p.adjustOpacity(+0.10)
	case '5':
		if p.rec.Kind != KindWindow {
			p.rec.Transform.Grayscale = !p.rec.Transform.Grayscale
			p.bmpDirty = true
			p.win.Invalidate()
		}
	case '6':
		if p.rec.Kind != KindWindow {
			p.rec.Transform.Invert = !p.rec.Transform.Invert
			p.bmpDirty = true
			p.win.Invalidate()
		}
	case '7':
		if p.rec.Kind != KindWindow {
			p.rec.Transform.Brightness = min(100, p.rec.Transform.Brightness+10)
			p.bmpDirty = true
			p.win.Invalidate()
		}
	case '8':
		if p.rec.Kind != KindWindow {
			p.rec.Transform.Brightness = max(-90, p.rec.Transform.Brightness-10)
			p.bmpDirty = true
			p.win.Invalidate()
		}
	case 0x25, 0x26, 0x27, 0x28:
		if !p.rec.Locked {
			dx, dy := 0, 0
			switch vk {
			case 0x25:
				dx = -1
			case 0x27:
				dx = 1
			case 0x26:
				dy = -1
			case 0x28:
				dy = 1
			}
			b := p.win.BoundsPx()
			p.win.SetPosition(b.Min.X+dx, b.Min.Y+dy)
			p.rec.X, p.rec.Y = b.Min.X+dx, b.Min.Y+dy
			p.repositionCompanionBars()
		}
	}
}

func (p *PinWindow) adjustZoom(delta float64) {
	p.setZoom(p.rec.Zoom + delta)
	p.showHUD(i18n.Trf("缩放: %d%%", int(math.Round(p.rec.Zoom*100))))
}

func (p *PinWindow) adjustZoomAround(delta float64, xDIP, yDIP float32) {
	if p.win == nil || p.win.Closed() {
		return
	}
	oldB := p.win.BoundsPx()
	sc := float32(p.win.DPI()) / 96.0
	anchor := ""
	if p.mgr != nil {
		p.mgr.mu.Lock()
		anchor = p.mgr.opts.ZoomAnchor
		p.mgr.mu.Unlock()
	}
	var relX, relY float64
	switch anchor {
	case "center":
		relX, relY = 0.5, 0.5
	case "topleft":
		relX, relY = 0.0, 0.0
	default: // "cursor"
		relX = float64(xDIP*sc) / float64(max(1, oldB.Dx()))
		relY = float64(yDIP*sc) / float64(max(1, oldB.Dy()))
	}

	z := max(0.15, min(8.0, p.rec.Zoom+delta))
	p.rec.Zoom = z
	if p.rec.Kind == KindFormula {
		p.rerenderFormula(float32(z), false)
	}
	nw, nh := p.targetWindowPx()
	curX := oldB.Min.X + int(math.Round(relX*float64(oldB.Dx())))
	curY := oldB.Min.Y + int(math.Round(relY*float64(oldB.Dy())))
	nx := curX - int(math.Round(relX*float64(nw)))
	ny := curY - int(math.Round(relY*float64(nh)))

	p.inProgResize = true
	p.win.SetBoundsPx(nx, ny, nw, nh)
	p.inProgResize = false
	p.rec.X, p.rec.Y = nx, ny
	if p.liveMirror != nil {
		p.liveMirror.update(nw, nh, p.liveBorderInsetPx(), byte(p.rec.Opacity*255), true)
	}
	p.repositionCompanionBars()
	p.showHUD(i18n.Trf("缩放: %d%%", int(math.Round(z*100))))
	p.syncAnnotRecord()
	p.persistPin("zoom")
}

// cropRectToBase maps a crop box in window DIPs to a pixel rectangle of baseImg: through
// the region-of-interest offset, then back through the pin's rotation and flips. The result
// lies inside the image and is at least 4 px on each side unless the image is smaller.
func (p *PinWindow) cropRectToBase(box gfx.Rect) image.Rectangle {
	b := p.baseImg.Bounds()
	sw, sh := b.Dx(), b.Dy()
	tr := p.rec.Transform
	dw, dh := sw, sh
	if rot := ((tr.Rot90 % 4) + 4) % 4; rot == 1 || rot == 3 {
		dw, dh = sh, sw
	}
	view := image.Rect(0, 0, dw, dh)
	if p.roiMode && !p.roiRect.Empty() {
		if r := p.roiRect.Intersect(view); !r.Empty() {
			view = r
		}
	}
	wD, hD := max(1, p.win.WidthDIP()), max(1, p.win.HeightDIP())
	toSource := func(x, y float32) (float32, float32) {
		vx := float32(view.Min.X) + x/wD*float32(view.Dx())
		vy := float32(view.Min.Y) + y/hD*float32(view.Dy())
		return DisplayToSource(vx, vy, sw, sh, tr)
	}
	ax, ay := toSource(box.X, box.Y)
	bx, by := toSource(box.X+box.W, box.Y+box.H)
	clampSpan := func(a, c float32, n int) (int, int) {
		lo := max(0, min(n, int(math.Round(float64(min(a, c))))))
		hi := max(0, min(n, int(math.Round(float64(max(a, c))))))
		if hi-lo < 4 { // too thin: widen inside the image
			hi = min(n, lo+4)
			lo = max(0, hi-4)
		}
		return lo, hi
	}
	x0, x1 := clampSpan(ax, bx, sw)
	y0, y1 := clampSpan(ay, by, sh)
	return image.Rect(b.Min.X+x0, b.Min.Y+y0, b.Min.X+x1, b.Min.Y+y1)
}

// pinCropState is what a two-stage crop changes besides the annotations.
type pinCropState struct {
	base    *image.NRGBA
	w, h    int
	blob    string
	roiMode bool
	roiRect image.Rectangle
	bounds  image.Rectangle // window, screen px
	x, y    int
}

func (p *PinWindow) cropSnapshot() *pinCropState {
	st := &pinCropState{base: p.baseImg, w: p.rec.Width, h: p.rec.Height, blob: p.rec.BlobPath,
		roiMode: p.roiMode, roiRect: p.roiRect, x: p.rec.X, y: p.rec.Y}
	if p.win != nil && !p.win.Closed() {
		st.bounds = p.win.BoundsPx()
	}
	return st
}

// restoreCrop puts back a state from cropSnapshot (undoing or redoing a crop).
func (p *PinWindow) restoreCrop(st *pinCropState) {
	p.baseImg = st.base
	p.rec.Width, p.rec.Height = st.w, st.h
	p.rec.BlobPath = st.blob
	p.roiMode, p.roiRect = st.roiMode, st.roiRect
	p.rec.X, p.rec.Y = st.x, st.y
	p.resetAfterBaseChange()
	if p.win != nil && !p.win.Closed() && !st.bounds.Empty() {
		p.inProgResize = true
		p.win.SetBoundsPx(st.bounds.Min.X, st.bounds.Min.Y, st.bounds.Dx(), st.bounds.Dy())
		p.inProgResize = false
		p.repositionCompanionBars()
	}
	if p.ocrSelectOn {
		p.triggerBackgroundOCR()
	}
	p.syncAnnotRecord()
	p.persistPin("crop")
}

// resetAfterBaseChange drops what was derived from the previous base image.
func (p *PinWindow) resetAfterBaseChange() {
	p.ocrGen++
	p.ocrRunning = false
	p.ocrReady = false
	p.ocrWords = nil
	p.clearOCRSelection()
	p.bmpDirty = true
}

// removeStaleCropBlobs deletes the crop blobs the pin no longer shows. Only files in the
// pin store's own blob folder are touched.
func (p *PinWindow) removeStaleCropBlobs() {
	if p.mgr == nil || p.mgr.store == nil || p.mgr.store.blobDir == "" {
		p.cropBlobs = nil
		return
	}
	dir := filepath.Clean(p.mgr.store.blobDir) + string(filepath.Separator)
	for _, blob := range p.cropBlobs {
		if blob != p.rec.BlobPath && strings.HasPrefix(filepath.Clean(blob), dir) {
			_ = os.Remove(blob)
		}
	}
	p.cropBlobs = nil
}

func (p *PinWindow) applyTwoStageCrop() {
	p.cropConfirm = false
	if p.baseImg == nil || p.cropBoxDIP.W < 8 || p.cropBoxDIP.H < 8 {
		p.win.Invalidate()
		return
	}
	b := p.baseImg.Bounds()
	r := p.cropRectToBase(p.cropBoxDIP)
	x0, y0, x1, y1 := r.Min.X, r.Min.Y, r.Max.X, r.Max.Y
	cw, ch := x1-x0, y1-y0
	if cw < 4 || ch < 4 {
		p.win.Invalidate()
		return
	}
	before := p.cropSnapshot()
	cropped := image.NewNRGBA(image.Rect(0, 0, cw, ch))
	for y := 0; y < ch; y++ {
		srcOff := (y0+y-b.Min.Y)*p.baseImg.Stride + (x0-b.Min.X)*4
		dstOff := y * cropped.Stride
		copy(cropped.Pix[dstOff:dstOff+cw*4], p.baseImg.Pix[srcOff:srcOff+cw*4])
	}
	p.baseImg = cropped
	if p.doc != nil {
		p.doc.SaveUndo()
		p.doc.TranslateAll(float32(b.Min.X-x0), float32(b.Min.Y-y0))
	}
	p.roiMode = false
	p.roiRect = image.Rectangle{}
	p.rec.Width, p.rec.Height = cw, ch
	p.resetAfterBaseChange()
	if p.mgr != nil && p.mgr.store != nil {
		if pngBytes, err := save.Encode(cropped, save.FormatPNG, save.EncodeOptions{Quality: 100}); err == nil {
			if blob, err := p.mgr.store.SaveBlob(".png", pngBytes); err == nil {
				p.rec.BlobPath = blob
				p.cropBlobs = append(p.cropBlobs, blob)
			}
		}
	}
	if p.doc != nil {
		// Ctrl+Z puts the whole crop back: the image, its size and the annotations' positions.
		p.xformUndo = append(p.xformUndo, xformUndoEntry{state: p.rec.Transform, undoMark: p.doc.UndoMark(), crop: before})
		p.xformRedo = nil
	}
	if p.win != nil && !p.win.Closed() {
		sc := float32(p.win.DPI()) / 96.0
		wb := p.win.BoundsPx()
		nx := wb.Min.X + int(math.Round(float64(p.cropBoxDIP.X*sc)))
		ny := wb.Min.Y + int(math.Round(float64(p.cropBoxDIP.Y*sc)))
		nw, nh := p.targetWindowPx()
		p.inProgResize = true
		p.win.SetBoundsPx(nx, ny, nw, nh)
		p.inProgResize = false
		p.rec.X, p.rec.Y = nx, ny
	}
	if p.ocrSelectOn {
		p.triggerBackgroundOCR()
	}
	p.showHUD(i18n.Trf("已裁剪 %dx%d", cw, ch))
	p.syncAnnotRecord()
	p.persistPin("crop")
	p.win.Invalidate()
}

func (p *PinWindow) setZoom(z float64) {
	z = max(0.15, min(8.0, z))
	p.rec.Zoom = z
	if p.rec.Kind == KindFormula {
		p.rerenderFormula(float32(z), false)
	}
	w, h := p.targetWindowPx()
	b := p.win.BoundsPx()
	p.inProgResize = true
	p.win.SetBoundsPx(b.Min.X, b.Min.Y, w, h)
	p.inProgResize = false
	if p.liveMirror != nil {
		p.liveMirror.update(w, h, p.liveBorderInsetPx(), byte(p.rec.Opacity*255), true)
	}
	p.repositionCompanionBars()
	p.syncAnnotRecord()
	p.persistPin("set_zoom")
}

func (p *PinWindow) adjustOpacity(delta float64) {
	p.rec.Opacity = max(0.10, min(1.0, p.rec.Opacity+delta))
	p.applyOpacity()
	p.showHUD(i18n.Trf("不透明度: %d%%", int(math.Round(p.rec.Opacity*100))))
	p.syncAnnotRecord()
	p.persistPin("adjust_opacity")
}

func (p *PinWindow) copyPinContent(plainOnly, htmlOnly bool, okMsg string) {
	onDone := func(err error) { p.reportCopyResult(okMsg, err) }
	switch p.rec.Kind {
	case KindImage, KindWindow:
		includeAnnot := !plainOnly
		if im := p.ExportImage(includeAnnot); im != nil {
			winclip.SetImageAsync(im, true, onDone)
		} else {
			p.reportCopyResult(okMsg, i18n.Errorf("无法导出贴图图像"))
		}
	case KindDynamic:
		if im := p.ExportImage(true); im != nil {
			winclip.SetImageAndFileAsync(im, p.rec.BlobPath, onDone)
		} else {
			p.reportCopyResult(okMsg, i18n.Errorf("无法导出动图帧"))
		}
	case KindColor, KindFormula:
		winclip.SetTextAsync(p.rec.TextBody, winclip.WriteOptions{}, onDone)
	case KindFile:
		filesCopy := append([]string(nil), p.rec.Files...)
		winclip.SetFilesAsync(filesCopy, onDone)
	case KindText:
		if !plainOnly && !htmlOnly {
			if sel := p.selectedText(); sel != "" {
				winclip.SetTextAsync(sel, winclip.WriteOptions{}, func(err error) { p.reportCopyResult(i18n.Tr("已复制选中文本"), err) })
				return
			}
		}
		if htmlOnly && p.rec.HTMLBody != "" {
			winclip.SetTextAsync(p.rec.HTMLBody, winclip.WriteOptions{}, onDone)
			return
		}
		winclip.SetTextAsync(p.rec.TextBody, winclip.WriteOptions{}, onDone)
	}
}

func (p *PinWindow) decodeQRAndCopy() {
	im := p.ExportImage(true)
	if im == nil || !native.Available() {
		return
	}
	onToast := p.mgr.opts.OnToast
	go func() {
		bgra := capture.NRGBAToBGRA(im)
		if hits, err := native.DecodeBarcodesBGRA(bgra, im.Bounds().Dx(), im.Bounds().Dy(), false); err == nil && len(hits) > 0 {
			txt := hits[0].Text
			winclip.SetTextAsync(txt, winclip.WriteOptions{}, func(err error) {
				if err == nil && onToast != nil {
					onToast(i18n.Tr("已复制条码/二维码: ") + txt)
				}
			})
		}
	}()
}

func (p *PinWindow) buildContextMenuItems() []widget.MenuItem {
	var items []widget.MenuItem
	add := func(lbl, sc string, ic icons.ID, fn func()) {
		items = append(items, widget.MenuItem{Text: lbl, Shortcut: sc, Icon: ic, OnClick: fn})
	}
	addCheck := func(on bool, lbl, sc string, ic icons.ID, fn func()) {
		items = append(items, widget.MenuItem{Text: lbl, Shortcut: sc, Icon: ic, Checked: on, OnClick: fn})
	}
	sep := func() { items = append(items, widget.MenuItem{Separator: true}) }

	// Topmost item: permanent highlight border toggle (default checked on new pins)
	isHi := p.highlighted || p.mgr.selectedIDs[p.rec.ID]
	addCheck(isHi, i18n.Tr("高亮边框"), "", icons.Rect, func() {
		if p.highlighted || p.mgr.selectedIDs[p.rec.ID] {
			p.highlighted = false
			delete(p.mgr.selectedIDs, p.rec.ID)
		} else {
			p.highlighted = true
		}
		p.win.Invalidate()
	})
	sep()

	switch p.rec.Kind {
	case KindColor:
		for _, e := range colorpick.ColorPinCopyEntries(p.parsedColor) {
			val := e.Value
			add(i18n.Tr("复制 ")+e.Label+"  ("+val+")", "", icons.Copy, func() {
				winclip.SetTextAsync(val, winclip.WriteOptions{}, func(err error) {
					p.reportCopyResult(i18n.Tr("已复制 ")+val, err)
				})
			})
		}
		sep()
	case KindFormula:
		texBody := p.rec.TextBody
		add(i18n.Tr("复制为 LaTeX 代码"), "Ctrl+C", icons.Copy, func() {
			winclip.SetTextAsync(texBody, winclip.WriteOptions{}, func(err error) {
				p.reportCopyResult(i18n.Tr("已复制 LaTeX"), err)
			})
		})
		add(i18n.Tr("复制为 MathML 公式"), "", icons.Formula, func() {
			go func() {
				mml, err := native.ConvertMath(texBody, native.MathML, true)
				if err != nil {
					p.reportCopyResult("", err)
					return
				}
				winclip.SetTextAsync(mml, winclip.WriteOptions{}, func(err error) {
					p.reportCopyResult(i18n.Tr("已复制 MathML"), err)
				})
			}()
		})
		add(i18n.Tr("复制为 Typst"), "", icons.Text, func() {
			go func() {
				ty, err := native.ConvertMath(texBody, native.MathTypst, true)
				if err != nil {
					p.reportCopyResult("", err)
					return
				}
				winclip.SetTextAsync(ty, winclip.WriteOptions{}, func(err error) {
					p.reportCopyResult(i18n.Tr("已复制 Typst"), err)
				})
			}()
		})
		add(i18n.Tr("复制为 AsciiMath"), "", icons.Text, func() {
			go func() {
				am, err := native.ConvertMath(texBody, native.AsciiMath, true)
				if err != nil {
					p.reportCopyResult("", err)
					return
				}
				winclip.SetTextAsync(am, winclip.WriteOptions{}, func(err error) {
					p.reportCopyResult(i18n.Tr("已复制 AsciiMath"), err)
				})
			}()
		})
		add(i18n.Tr("在 Word 中打开 (OMML)"), "", icons.Document, func() {
			if omml, err := native.ConvertMath(p.rec.TextBody, native.MathOMML, true); err == nil {
				if docx, err := BuildDOCXWithOMML(omml); err == nil {
					if tmp, err := os.CreateTemp("", "snipglyph-formula-*.docx"); err == nil {
						_, _ = tmp.Write(docx)
						name := tmp.Name()
						_ = tmp.Close()
						shellexec.Start(name, "", "")
					}
				}
			}
		})
		add(i18n.Tr("另存为 SVG"), "", icons.Save, func() {
			svg, err := native.MathToSVG(p.rec.TextBody, true, 36, 0x111111FF)
			if err != nil {
				p.showHUD(i18n.Tr("生成 SVG 失败：") + err.Error())
				return
			}
			if path, ok, _ := save.ShowClassicSaveDialog("", "formula.svg"); ok {
				if err := os.WriteFile(path, []byte(svg), 0o644); err != nil {
					slog.Error("save formula svg failed", "path", path, "err", err)
					p.showHUD(i18n.Tr("保存 SVG 失败：") + err.Error())
				} else {
					p.showHUD(i18n.Tr("已保存 SVG"))
				}
			}
		})
		sep()
	case KindFile:
		if len(p.rec.Files) > 0 {
			first := p.rec.Files[0]
			add(i18n.Tr("打开文件"), i18n.Tr("双击"), icons.File, func() { shellexec.Start(first, "", "") })
			filesCopy := append([]string(nil), p.rec.Files...)
			add(i18n.Tr("复制所有文件"), "Ctrl+C", icons.Copy, func() {
				winclip.SetFilesAsync(filesCopy, func(err error) {
					p.reportCopyResult(i18n.Tr("已复制文件"), err)
				})
			})
			add(i18n.Tr("复制所有文件路径"), "", icons.Clipboard, func() {
				winclip.SetTextAsync(strings.Join(filesCopy, "\n"), winclip.WriteOptions{}, func(err error) {
					p.reportCopyResult(i18n.Tr("已复制文件路径"), err)
				})
			})
			add(i18n.Tr("在资源管理器中显示"), "", icons.Folder, func() { save.RevealInExplorer(first) })
			sep()
		}
	case KindDynamic:
		status := i18n.Trf("倍速: %.1fx · 帧: %d/%d", p.playSpeed, p.frameIdx+1, max(1, len(p.frames)))
		items = append(items, widget.MenuItem{Text: status, Disabled: true})
		ic := icons.Pause
		if !p.playing {
			ic = icons.Play
		}
		add(i18n.Tr("播放 / 暂停"), "Space", ic, func() { p.playing = !p.playing; p.win.Invalidate() })
		add(i18n.Tr("复制动图与当前帧"), "Ctrl+C", icons.Copy, func() { p.copyPinContent(false, false, i18n.Tr("已复制动图与当前帧")) })
		sep()
	case KindWindow:
		add(i18n.Tr("冻结转为静态图像贴图"), "P", icons.Image, func() { p.freezeLiveWindowToImage() })
		sep()
	default:
		add(i18n.Tr("复制内容"), "Ctrl+C", icons.Copy, func() { p.copyPinContent(false, false, i18n.Tr("已复制")) })
		if p.rec.Kind == KindImage {
			add(i18n.Tr("保存图像..."), "Ctrl+S", icons.Save, func() {
				if p.mgr.opts.OnOpenSave != nil {
					go p.mgr.opts.OnOpenSave(p.ExportImage(true))
				}
			})
			if p.mgr.opts.OnCloudUpload != nil {
				add(i18n.Tr("上传云图床并复制链接"), "", icons.Globe, func() {
					go p.mgr.opts.OnCloudUpload(p.ExportImage(true))
				})
			}
			addCheck(p.ocrSelectOn, i18n.Tr("原图直接划选文字 (Alt+拖动移窗)"), "", icons.OCR, func() {
				p.ocrSelectOn = !p.ocrSelectOn
				if p.ocrSelectOn {
					p.triggerBackgroundOCR()
				} else {
					p.clearOCRSelection()
				}
				p.win.Invalidate()
			})
			addCheck(p.annotating, i18n.Tr("贴图标注工具栏"), "Space", icons.Pencil, func() { p.setAnnotating(!p.annotating) })
			add(i18n.Tr("打开独立标注编辑器..."), "", icons.ImageEditor, func() {
				_, _ = annotate.OpenImageEditor(annotate.EditorOptions{
					Title: i18n.Tr("标注贴图 · SnipGlyph"),
					Base:  p.baseImg,
					Doc:   p.doc,
					OnCopy: func(img *image.NRGBA) {
						winclip.SetImageAsync(img, true, func(err error) {
							p.reportCopyResult(i18n.Tr("已复制标注图像"), err)
						})
					},
					OnSave: func(img *image.NRGBA) {
						if p.mgr.opts.OnOpenSave != nil {
							p.mgr.opts.OnOpenSave(img)
						}
					},
					OnPin: func(_ *image.NRGBA, doc *annotate.Document) {
						p.doc = doc
						p.bmpDirty = true
						host.Post(func() { p.win.Invalidate() })
					},
					OnDocOCR: p.mgr.opts.OnDocOCR,
				})
			})
			add(i18n.Tr("识别文字 (OCR)"), "Shift+C", icons.OCR, func() {
				if p.mgr.opts.OnOCR != nil {
					go p.mgr.opts.OnOCR(p.ExportImage(true))
				}
			})
			add(i18n.Tr("截图翻译"), "Ctrl+Q", icons.Translate, func() {
				if p.mgr.opts.OnTranslate != nil {
					go p.mgr.opts.OnTranslate(p.ExportImage(true), "")
				}
			})
			add(i18n.Tr("送入拼图工作台"), "Alt+D", icons.Stitch, func() { p.mgr.openStitchForSelection(p) })
			if p.roiMode {
				add(i18n.Tr("应用裁剪并压平标注"), "", icons.Crop, func() {
					if cropped := p.ExportImage(true); cropped != nil {
						p.baseImg = cropped
						p.doc = annotate.NewDocument()
						p.roiMode = false
						p.roiRect = image.Rectangle{}
						p.rec.Width, p.rec.Height = cropped.Bounds().Dx(), cropped.Bounds().Dy()
						p.bmpDirty = true
						p.setZoom(1.0)
					}
				})
			}
		} else if p.rec.Kind == KindText {
			sel := p.selectedText()
			if sel != "" {
				add(i18n.Tr("复制选中文本"), "Ctrl+C", icons.Copy, func() { p.copyPinContent(false, false, i18n.Tr("已复制")) })
			}
			add(i18n.Tr("全选文本"), "Ctrl+A", icons.Cursor, p.selectAllText)
			addCheck(p.rec.IgnoreFmt, i18n.Tr("纯文本模式 (忽略格式)"), "F", icons.Text, p.toggleIgnoreFmt)
			translateLabel, translateText := i18n.Tr("翻译文本"), p.rec.TextBody
			if sel != "" {
				translateLabel, translateText = i18n.Tr("翻译选中文本"), sel
			}
			add(translateLabel, "", icons.Translate, func() {
				if p.mgr.opts.OnTranslate != nil {
					go p.mgr.opts.OnTranslate(nil, translateText)
				}
			})
		}
		sep()
	}

	addCheck(p.rec.Shadow, i18n.Tr("窗口阴影"), "W", icons.ShadowEffect, func() { p.handleKeyDown(host.Event{VK: 'W'}) })
	addCheck(p.rec.TopMost, i18n.Tr("窗口置顶"), "T", icons.Topmost, func() { p.handleKeyDown(host.Event{VK: 'T'}) })
	addCheck(p.rec.Locked, i18n.Tr("锁定贴图"), "L", icons.Lock, func() { p.handleKeyDown(host.Event{VK: 'L'}) })
	addCheck(p.clickThrough, i18n.Tr("鼠标穿透"), "Ctrl+Shift+T", icons.Eye, func() { p.SetClickThrough(!p.clickThrough) })
	if p.rec.Kind != KindWindow {
		addCheck(p.roiMode, i18n.Tr("缩略图视口模式"), "R", icons.Crop, func() { p.SetThumbnailMode(!p.roiMode) })
	}
	add(i18n.Tr("隐藏此贴图"), "B", icons.EyeOff, func() { p.SetHidden(true) })
	if p.mgr != nil && p.mgr.SelectedCount() >= 2 && p.mgr.selectedIDs[p.rec.ID] {
		n := p.mgr.SelectedCount()
		alignSub := []widget.MenuItem{
			{Text: i18n.Tr("左对齐"), OnClick: func() { p.mgr.AlignSelected(AlignLeft) }},
			{Text: i18n.Tr("水平居中对齐"), OnClick: func() { p.mgr.AlignSelected(AlignCenterX) }},
			{Text: i18n.Tr("右对齐"), OnClick: func() { p.mgr.AlignSelected(AlignRight) }},
			{Separator: true},
			{Text: i18n.Tr("顶对齐"), OnClick: func() { p.mgr.AlignSelected(AlignTop) }},
			{Text: i18n.Tr("垂直居中对齐"), OnClick: func() { p.mgr.AlignSelected(AlignCenterY) }},
			{Text: i18n.Tr("底对齐"), OnClick: func() { p.mgr.AlignSelected(AlignBottom) }},
			{Separator: true},
			{Text: i18n.Tr("水平均匀分布"), Disabled: n < 3, OnClick: func() { p.mgr.AlignSelected(DistributeH) }},
			{Text: i18n.Tr("垂直均匀分布"), Disabled: n < 3, OnClick: func() { p.mgr.AlignSelected(DistributeV) }},
			{Separator: true},
			{Text: i18n.Tr("等比放大 (+10%)"), OnClick: func() { p.mgr.ScaleSelected(0.10, false) }},
			{Text: i18n.Tr("等比缩小 (-10%)"), OnClick: func() { p.mgr.ScaleSelected(-0.10, false) }},
			{Text: i18n.Tr("统一重置 100%"), OnClick: func() { p.mgr.ScaleSelected(0, true) }},
		}
		items = append(items, widget.MenuItem{Text: i18n.Trf("对齐与分布 (%d 张)", n), Icon: icons.PanelLeft, Submenu: alignSub})
	}
	add(i18n.Tr("切换贴图分组..."), "Ctrl+`", icons.PanelLeft, func() { p.mgr.ShowGroupSwitcherHUD() })
	sep()
	add(i18n.Tr("关闭贴图 (可恢复)"), "Esc", icons.Close, func() { p.CloseToHistory() })
	items = append(items, widget.MenuItem{Text: i18n.Tr("永久销毁"), Shortcut: "Ctrl+D", Icon: icons.Trash, Danger: true, OnClick: func() { p.Destroy() }})
	return items
}

func (p *PinWindow) showContextMenu(xDIP, yDIP float32) {
	items := p.buildContextMenuItems()
	b := p.win.BoundsPx()
	scale := float32(p.win.DPI()) / 96.0
	sx := b.Min.X + int(xDIP*scale)
	sy := b.Min.Y + int(yDIP*scale)
	widget.ShowPopupMenu(image.Pt(sx, sy), items, nil)
}

// ---------- GPU Rendering ----------

func (p *PinWindow) releaseGPUBitmaps() {
	if p == nil {
		return
	}
	com.Release(&p.bmp)
	p.bmpEpoch = 0
	p.bmpDirty = true
	p.htmlDirty = true
}

func (p *PinWindow) render(c *gfx.Canvas, now time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	w, h := c.Width(), c.Height()
	keepAnim := false
	curEp := uint64(0)
	if c.Device() != nil {
		curEp = c.Device().Epoch()
	}
	if p.bmp != nil && p.bmpEpoch != curEp {
		com.Release(&p.bmp)
		p.bmpEpoch = 0
		p.bmpDirty = true
		p.htmlDirty = true
	}

	switch p.rec.Kind {
	case KindWindow:
		alive, minimized := false, false
		if p.liveMirror != nil {
			alive, minimized = p.liveMirror.state()
		}
		if !alive || minimized {
			c.FillRect(c.Bounds(), pal.WindowBg)
			msg := i18n.Tr("源窗口已关闭\n此窗口贴图已失效")
			if alive && minimized {
				msg = i18n.Tr("源窗口已最小化\n还原源窗口后自动恢复")
			}
			c.DrawText(msg, c.Bounds().Inset(12, 12), gfx.TextStyle{
				Family: th.FontSans, Size: 13, Weight: 500, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Wrap: true,
			}, pal.Ink)
		} else if p.liveMirror != nil {
			p.liveMirror.update(p.win.WidthPx(), p.win.HeightPx(), p.liveBorderInsetPx(), byte(p.rec.Opacity*255), true)
		}

	case KindColor:
		c.FillRect(c.Bounds(), pal.WindowBg)
		swR := gfx.Rect{X: 10, Y: 10, W: w - 20, H: 62}
		c.FillRoundedRect(swR, 6, gfx.RGBA(p.parsedColor.R, p.parsedColor.G, p.parsedColor.B, float32(p.parsedColor.A)/255.0))
		c.StrokeRoundedRect(swR, 6, pal.Stroke, 1)
		c.DrawText(p.rec.TextBody, gfx.Rect{X: 12, Y: 76, W: w - 24, H: 22}, gfx.TextStyle{
			Family: th.FontMono, Size: 13, Weight: 500, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter,
		}, pal.Ink)
		entries := colorpick.ColorPinCopyEntries(p.parsedColor)
		rows := []struct{ lbl, val string }{
			{"RGB", entries[0].Value},
			{"HSV", entries[2].Value},
			{"HSL", entries[3].Value},
			{"HEX", entries[6].Value},
		}
		ry := float32(104)
		for i, rw := range rows {
			rr := gfx.Rect{X: 8, Y: ry, W: w - 16, H: 21}
			if p.hotRow == i {
				c.FillRoundedRect(rr, 4, pal.HoverStrong)
			}
			c.DrawText(rw.lbl+"  "+rw.val, rr.Inset(6, 0), gfx.TextStyle{
				Family: th.FontMono, Size: 11.5, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter,
			}, pal.Ink2)
			if p.hotRow == i {
				icons.Draw(c, icons.Copy, gfx.Rect{X: rr.Right() - 18, Y: rr.Y + 4, W: 13, H: 13}, pal.Accent)
			}
			ry += 22
		}

	case KindFile:
		c.FillRect(c.Bounds(), pal.WindowBg)
		y := float32(10)
		for i, fp := range p.rec.Files {
			if y+26 > h-22 {
				c.DrawText(i18n.Trf("...共 %d 个文件 (双击打开)", len(p.rec.Files)), gfx.Rect{X: 12, Y: h - 22, W: w - 24, H: 18}, gfx.TextStyle{
					Family: th.FontSans, Size: 11, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter,
				}, pal.Ink2)
				break
			}
			szStr := ""
			if i < len(p.fileSizes) {
				szStr = p.fileSizes[i]
			}
			row := gfx.Rect{X: 8, Y: y, W: w - 16, H: 24}
			if i%2 == 1 {
				c.FillRoundedRect(row, 4, pal.Layer)
			}
			icons.Draw(c, icons.File, gfx.Rect{X: 14, Y: y + 5, W: 14, H: 14}, pal.Accent)
			c.DrawText(filepath.Base(fp), gfx.Rect{X: 33, Y: y, W: w - 108, H: 24}, gfx.TextStyle{
				Family: th.FontSans, Size: 12.5, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Ellipsis: true,
			}, pal.Ink)
			c.DrawText(szStr, gfx.Rect{X: w - 76, Y: y, W: 64, H: 24}, gfx.TextStyle{
				Family: th.FontSans, Size: 11, Align: gfx.AlignTrailing, VAlign: gfx.VAlignCenter,
			}, pal.Ink2)
			y += 26
		}

	case KindText:
		c.FillRect(c.Bounds(), pal.WindowBg)
		z := float32(p.rec.Zoom)
		// Zooming or resizing out may leave less to scroll.
		over := p.textOverflow()
		if p.textScroll > over {
			p.textScroll = over
			p.htmlDirty = true
		}
		if p.richText() {
			// The text at the pin's zoom, rasterized pixel for pixel; past what the engine
			// draws (4096 px a side, a scale of 16), smaller and stretched.
			pxPerDIP := float64(p.win.DPI()) / 96
			rw, rh := float64(max(1, p.win.WidthPx())), float64(max(1, p.win.HeightPx()))
			scale := pxPerDIP * p.rec.Zoom
			f := min(1, 4096/rw, 4096/rh, 16/scale)
			rw, rh, scale = math.Round(rw*f), math.Round(rh*f), scale*f
			if sx := uint32(float32(scale) * 100); sx != p.htmlScale {
				if _, _, err := p.htmlSess.Measure(uint32(math.Ceil(textPinMaxW*scale)), float32(scale)); err == nil {
					p.htmlScale, p.htmlDirty = sx, true
				}
			}
			if p.htmlDirty || p.bmp == nil || p.cachedW != int(rw) || p.cachedH != int(rh) {
				scroll := int32(math.Round(float64(p.textScroll) * float64(p.htmlScale) / 100))
				if ras, err := p.htmlSess.RenderBGRA(uint32(max(1, rw)), uint32(max(1, rh)), scroll); err == nil && len(ras.Pix) > 0 {
					com.Release(&p.bmp)
					nrgba := unpremultiplyBGRA(ras.Pix, ras.Width, ras.Height)
					if bmp, bErr := p.win.Surface().NewBitmapFromNRGBA(ras.Width, ras.Height, nrgba.Pix); bErr == nil {
						p.bmp = bmp
						p.bmpEpoch = curEp
						p.cachedW, p.cachedH = ras.Width, ras.Height
						p.htmlDirty = false
					}
				}
			}
			if p.bmp != nil {
				c.DrawBitmap(p.bmp, gfx.Rect{X: 0, Y: 0, W: w, H: h}, 1.0, false)
			}
			if over > 0 {
				p.drawTextScrollbar(c, 0, over, pal.Ink3)
			}
		} else {
			// The text at the pin's zoom: it wraps where it does at 100%.
			pad := textPinPad * z
			if tl := p.plainLaidOut(); tl != nil {
				ox, oy := p.plainOrigin()
				c.PushClip(c.Bounds().Inset(pad, pad))
				p.plain.drawSelection(c, ox, oy, pal.SelectionTextBg)
				c.DrawTextLayout(gfx.Point{X: ox, Y: oy}, tl, pal.Ink)
				c.PopClip()
			}
			if over > 0 {
				p.drawTextScrollbar(c, 0, over, pal.Ink3)
			}
		}

	case KindDynamic:
		if p.rec.AlphaMode == AlphaCheckerboard {
			drawCheckerboard(c, c.Bounds())
		}
		if len(p.frames) > 0 {
			if p.playing && len(p.frames) > 1 {
				if p.lastTick.IsZero() {
					p.lastTick = now
				}
				delay := p.currentDynamicFrameDelay()
				if now.Sub(p.lastTick) >= delay {
					p.frameIdx = (p.frameIdx + 1) % len(p.frames)
					p.lastTick = now
					p.bmpDirty = true
					delay = p.currentDynamicFrameDelay()
				}
				rem := delay - now.Sub(p.lastTick)
				if rem < time.Millisecond {
					rem = time.Millisecond
				}
				p.scheduleDynamicWake(rem)
			} else {
				p.stopDynamicTimer()
			}
			if p.bmpDirty || p.bmp == nil {
				frm := p.frames[p.frameIdx]
				if err := p.win.Surface().UpdateBitmapFromNRGBA(&p.bmp, frm.Bounds().Dx(), frm.Bounds().Dy(), frm.Stride, frm.Pix); err == nil {
					p.bmpEpoch = curEp
					p.bmpDirty = false
				}
			}
			if p.bmp != nil {
				c.DrawBitmap(p.bmp, c.Bounds(), 1.0, false)
			}
		}

	default: // KindImage, KindFormula
		if p.bmpDirty || p.bmp == nil {
			if im := p.renderImageForGPU(now); im != nil {
				if err := p.win.Surface().UpdateBitmapFromNRGBA(&p.bmp, im.Bounds().Dx(), im.Bounds().Dy(), im.Stride, im.Pix); err == nil {
					p.bmpEpoch = curEp
					p.bmpDirty = false
				}
			} else {
				p.bmpDirty = false
			}
		}
		if p.rec.AlphaMode == AlphaCheckerboard {
			drawCheckerboard(c, c.Bounds())
		}
		if p.bmp != nil {
			c.DrawBitmap(p.bmp, c.Bounds(), 1.0, false)
		}
		if p.annotating {
			if p.drawPinAnnotGizmo(c, now) {
				keepAnim = true
			}
		}
	}

	// Live ROI selection marquee (`Alt+LeftDrag`)
	p.drawOCRSelectionOverlay(c, th)
	if p.roiDragging {
		rx0, ry0 := min(p.roiStartX, p.roiCurX), min(p.roiStartY, p.roiCurY)
		rw, rh := float32(math.Abs(float64(p.roiCurX-p.roiStartX))), float32(math.Abs(float64(p.roiCurY-p.roiStartY)))
		mr := gfx.Rect{X: rx0, Y: ry0, W: rw, H: rh}
		c.FillRect(mr, pal.Accent.WithAlpha(0.18))
		c.StrokeRect(mr, pal.Accent.WithAlpha(0.95), 1.5)
	}
	if p.cropDragActive || p.cropConfirm {
		cr := p.cropBoxDIP
		dim := gfx.RGBA(0, 0, 0, 0.48)
		if cr.Y > 0 {
			c.FillRect(gfx.Rect{X: 0, Y: 0, W: w, H: cr.Y}, dim)
		}
		if bot := cr.Y + cr.H; bot < h {
			c.FillRect(gfx.Rect{X: 0, Y: bot, W: w, H: h - bot}, dim)
		}
		if cr.X > 0 {
			c.FillRect(gfx.Rect{X: 0, Y: cr.Y, W: cr.X, H: cr.H}, dim)
		}
		if rt := cr.X + cr.W; rt < w {
			c.FillRect(gfx.Rect{X: rt, Y: cr.Y, W: w - rt, H: cr.H}, dim)
		}
		c.StrokeRect(cr, pal.Accent, 1.5)
		if p.cropConfirm {
			pillW, pillH := float32(126), float32(26)
			px := max(float32(4), min(w-pillW-4, cr.X+cr.W-pillW))
			py := cr.Y + cr.H + 6
			if py+pillH > h-4 {
				py = max(float32(4), cr.Y+cr.H-pillH-6)
			}
			okR := gfx.Rect{X: px, Y: py, W: 70, H: pillH}
			canR := gfx.Rect{X: px + 74, Y: py, W: 52, H: pillH}
			p.cropOkRect, p.cropCancelRect = okR, canR
			c.FillRoundedRect(okR, 6, pal.Accent)
			c.DrawText(i18n.Tr("确认裁剪"), okR, gfx.TextStyle{Family: th.FontSans, Size: 11, Weight: 500, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.OnAccent)
			c.FillRoundedRect(canR, 6, pal.Flyout)
			c.StrokeRoundedRect(canR, 6, pal.StrokeStrong, 1)
			c.DrawText(i18n.Tr("取消"), canR, gfx.TextStyle{Family: th.FontSans, Size: 11, Weight: 500, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.Ink)
		}
	}

	// 3-State Semantic Border Discipline:
	// - ClickThrough: Semantic Emerald 2 DIP
	// - Locked: Independent Semantic Amber-Coral 2 DIP
	// - Focused / Active Highlight / Annotating / Multi-selected: Theme Accent 2 DIP + subtle inner contrast rim
	// - Normal resting: Calm neutral hairline (brightens neutrally on hover without accent flood)
	switch {
	case p.clickThrough:
		c.StrokeRect(c.Bounds(), gfx.RGBA(23, 201, 100, 0.90), 2)
	case p.rec.Locked:
		c.StrokeRect(c.Bounds(), gfx.RGBA(249, 115, 22, 0.92), 2)
	case p.focused || p.highlighted || p.annotating || p.mgr.selectedIDs[p.rec.ID]:
		c.StrokeRect(c.Bounds().Inset(1.5, 1.5), gfx.RGBA(255, 255, 255, 0.36), 1)
		c.StrokeRect(c.Bounds(), pal.Accent.WithAlpha(0.96), 2)
	case p.hovered:
		c.StrokeRect(c.Bounds(), pal.StrokeStrong.WithAlpha(0.82), 1.2)
	default:
		c.StrokeRect(c.Bounds(), pal.StrokeStrong.WithAlpha(0.45), 1)
	}

	// Optional title pill (clamped to small pin widths!)
	if p.rec.Title != "" && w >= 48 {
		pw := min(160, w-8)
		tr := gfx.Rect{X: (w - pw) * 0.5, Y: h - 24, W: pw, H: 20}
		c.FillRoundedRect(tr, 4, gfx.RGBA(20, 22, 28, 0.82))
		c.DrawText(p.rec.Title, tr.Inset(4, 0), gfx.TextStyle{
			Family: th.FontSans, Size: 11, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Ellipsis: true,
		}, gfx.Hex(0xFFFFFF, 1))
	}

	// Transient Zoom / Opacity / Action HUD pill
	if p.hudText != "" && now.Before(p.hudUntil) {
		pw := min(136, max(44, w-8))
		tr := gfx.Rect{X: (w - pw) * 0.5, Y: (h - 28) * 0.5, W: pw, H: 28}
		c.FillRoundedRect(tr, 6, gfx.RGBA(18, 20, 26, 0.84))
		c.StrokeRoundedRect(tr, 6, gfx.RGBA(255, 255, 255, 0.16), 1)
		c.DrawText(p.hudText, tr.Inset(4, 0), gfx.TextStyle{
			Family: th.FontSans, Size: 12, Weight: 500, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Tabular: true, Ellipsis: true,
		}, gfx.Hex(0xFFFFFF, 1))
		keepAnim = true
	}

	// Locked feedback toast (clamped to small pin widths!)
	if now.Before(p.lockToast) {
		pw := min(148, max(44, w-8))
		tr := gfx.Rect{X: (w - pw) * 0.5, Y: (h - 28) * 0.5, W: pw, H: 28}
		c.FillRoundedRect(tr, 6, gfx.RGBA(249, 115, 22, 0.93))
		c.DrawText(i18n.Tr("已锁定，右键解锁"), tr.Inset(4, 0), gfx.TextStyle{
			Family: th.FontSans, Size: 12, Weight: 500, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Ellipsis: true,
		}, gfx.Hex(0xFFFFFF, 1))
		keepAnim = true
	}

	return keepAnim
}

func unpremultiplyBGRA(bgra []byte, w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	n := w * h
	for i := 0; i < n && i*4+3 < len(bgra); i++ {
		o := i * 4
		a := bgra[o+3]
		if a == 0 {
			continue
		}
		if a == 255 {
			img.Pix[o] = bgra[o+2]
			img.Pix[o+1] = bgra[o+1]
			img.Pix[o+2] = bgra[o]
			img.Pix[o+3] = 255
			continue
		}
		af := float64(a)
		img.Pix[o] = byte(min(255, int(math.Round(float64(bgra[o+2])*255.0/af))))
		img.Pix[o+1] = byte(min(255, int(math.Round(float64(bgra[o+1])*255.0/af))))
		img.Pix[o+2] = byte(min(255, int(math.Round(float64(bgra[o])*255.0/af))))
		img.Pix[o+3] = a
	}
	return img
}

func drawCheckerboard(c *gfx.Canvas, r gfx.Rect) {
	const cell = float32(10)
	c1 := gfx.RGBA(236, 236, 236, 1)
	c2 := gfx.RGBA(208, 208, 208, 1)
	c.FillRect(r, c1)
	for y := r.Y; y < r.Bottom(); y += cell {
		rowIdx := int((y - r.Y) / cell)
		for x := r.X; x < r.Right(); x += cell {
			colIdx := int((x - r.X) / cell)
			if (rowIdx+colIdx)%2 == 1 {
				c.FillRect(gfx.Rect{X: x, Y: y, W: min(cell, r.Right()-x), H: min(cell, r.Bottom()-y)}, c2)
			}
		}
	}
}

func loadImageFile(path string) (*image.NRGBA, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return nil, err
	}
	if nrgba, ok := img.(*image.NRGBA); ok {
		return nrgba, nil
	}
	b := img.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Bounds(), img, b.Min, draw.Src)
	return out, nil
}

const (
	textPinPad       = 10  // DIP round a plain text pin's text
	textPinMaxW      = 560 // DIP: a text pin's wider text wraps
	textPinMaxH      = 560 // DIP: a plain text pin's taller text scrolls
	textPinWheelStep = 60  // DIP a wheel notch scrolls a text pin's text
	richTextPinMinW  = 24  // DIP: a formatted text pin's width, at least
	richTextPinMaxH  = 680 // DIP: a formatted text pin's height, at most
)

// richTextPin reports whether a text pin of text and html shows it formatted: HTML or
// Markdown, rendered by the native engine, unless formatting is ignored.
func richTextPin(text, html string, ignoreFmt bool) bool {
	return !ignoreFmt && (strings.TrimSpace(html) != "" || looksLikeMarkdown(text)) && native.Available()
}

// plainTextStyle is how a plain text pin draws its text.
func plainTextStyle(th *theme.Theme) gfx.TextStyle {
	return gfx.TextStyle{Family: th.FontSans, Size: 14, Weight: 400, Align: gfx.AlignLeading, VAlign: gfx.VAlignNear, Wrap: true}
}

// plainTextPinSize returns the size, in DIP, of a plain text pin fitting text: as wide as
// its widest line and as tall as its lines, up to textPinMaxW by textPinMaxH. Call it on
// the UI thread.
func plainTextPinSize(text string) (w, h int) {
	dev := host.Device()
	if dev == nil {
		return 420, 180
	}
	text = strings.TrimRight(text, " \t\r\n")
	tw, th := dev.MeasureText(text, plainTextStyle(theme.Current()), textPinMaxW-2*textPinPad, 1e6)
	// Two DIP to spare, so rounding the window to pixels never wraps the widest line.
	w = int(math.Ceil(float64(tw))) + 2*textPinPad + 2
	h = int(math.Ceil(float64(th))) + 2*textPinPad + 2
	return min(textPinMaxW, max(48, w)), min(textPinMaxH, max(36, h))
}

func looksLikeMarkdown(s string) bool {
	return strings.Contains(s, "# ") || strings.Contains(s, "```") || strings.Contains(s, "**") || strings.Contains(s, "- [")
}

func formatByteSize(b int64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.2f GB", float64(b)/float64(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.2f MB", float64(b)/float64(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(b)/float64(1<<10))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func absI(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

var _ = unsafe.Sizeof(uintptr(0))

func (p *PinWindow) liveBorderInsetPx() int {
	if p == nil || p.win == nil {
		return 2
	}
	dpi := max(96, p.win.DPI())
	if p.clickThrough || p.rec.Locked || p.highlighted || p.annotating || (p.mgr != nil && p.mgr.selectedIDs[p.rec.ID]) {
		return max(2, int(math.Ceil(2.0*float64(dpi)/96.0)))
	}
	return max(1, int(math.Ceil(1.0*float64(dpi)/96.0)))
}

// freezeLiveWindowToImage converts a live KindWindow pin in-place into a static KindImage pin,
// preserving its exact position, zoom, opacity, topmost/lock state, and highlight frame.
func (p *PinWindow) freezeLiveWindowToImage() {
	if p == nil || p.rec.Kind != KindWindow || p.liveMirror == nil || p.win == nil {
		return
	}
	wb := p.win.BoundsPx()
	snap := p.liveMirror.snapshot(wb, p.liveBorderInsetPx())
	if snap == nil || snap.Bounds().Empty() {
		p.showHUD(i18n.Tr("源窗口不可用，无法冻结"))
		return
	}
	if p.mgr != nil && p.mgr.store != nil {
		if pngBytes, err := save.Encode(snap, save.FormatPNG, save.EncodeOptions{Quality: 100}); err == nil {
			if blob, err := p.mgr.store.SaveBlob(".png", pngBytes); err == nil {
				p.rec.BlobPath = blob
			}
		}
	}
	p.liveMirror.close()
	p.liveMirror = nil

	p.baseImg = snap
	p.rec.Kind = KindImage
	p.rec.Width = snap.Bounds().Dx()
	p.rec.Height = snap.Bounds().Dy()
	if wb.Dx() > 0 && p.rec.Width > 0 {
		p.rec.Zoom = float64(wb.Dx()) / float64(p.rec.Width)
	}
	p.rec.Title = ""
	if p.rec.ID < 0 {
		p.rec.ID = 0 // Promote transient live-window pin to persistent SQLite record
	}
	p.syncAnnotRecord()
	p.persistPin("freeze_live_window")
	th := theme.Current()
	p.win.SetTheme(th.Dark, host.BackdropMica, th.Palette.WindowBg)
	p.bmpDirty = true
	p.win.Invalidate()
	p.showHUD(i18n.Tr("已冻结为静态贴图"))
}

func (p *PinWindow) currentDynamicFrameDelay() time.Duration {
	if len(p.frameDelays) == 0 {
		return 33 * time.Millisecond
	}
	spd := p.playSpeed
	if spd <= 0 {
		spd = 1.0
	}
	delay := time.Duration(float64(p.frameDelays[p.frameIdx%len(p.frameDelays)]) / spd)
	if delay < 16*time.Millisecond {
		delay = 16 * time.Millisecond
	}
	return delay
}

func (p *PinWindow) scheduleDynamicWake(after time.Duration) {
	if p.dynTimer == nil {
		p.dynTimer = time.AfterFunc(after, func() {
			host.Post(func() {
				if p.win != nil && !p.win.Closed() && p.playing {
					p.win.Invalidate()
				}
			})
		})
		return
	}
	p.dynTimer.Reset(after)
}

func (p *PinWindow) stopDynamicTimer() {
	if p.dynTimer != nil {
		p.dynTimer.Stop()
	}
}

// renderImageForGPU reuses p.compBuf via annotate.CompositeInto during live stroke drawing
// when no spatial crop/transform is active, avoiding full-image allocations on every mouse move.
func (p *PinWindow) renderImageForGPU(now time.Time) *image.NRGBA {
	if p.baseImg == nil {
		return nil
	}
	if p.rec.Transform.IsIdentity() && !(p.roiMode && !p.roiRect.Empty()) {
		p.compBuf = annotate.CompositeInto(p.compBuf, p.baseImg, p.doc, annotate.RenderOptions{
			IncludeWatermark: true,
			Now:              now,
		})
		return p.compBuf
	}
	return p.ExportImage(true)
}

type xformUndoEntry struct {
	state              TransformState
	undoMark, redoMark uint64        // the document's undo/redo tops when recorded (annotate.Document.UndoMark)
	crop               *pinCropState // set for a two-stage crop: the image state to switch to
}

// redoable reports whether a redo entry still lines up with the document's history: a crop
// needs the document's redo top to be the crop's own step (any new edit clears it); a
// transform, which has no document step, needs both tops unchanged.
func (e xformUndoEntry) redoable(d *annotate.Document) bool {
	if e.crop != nil {
		return e.redoMark == d.RedoMark()
	}
	return e.undoMark == d.UndoMark() && e.redoMark == d.RedoMark()
}

func (p *PinWindow) pushTransformUndo() {
	if p == nil || p.doc == nil {
		return
	}
	p.xformUndo = append(p.xformUndo, xformUndoEntry{
		state:    p.rec.Transform,
		undoMark: p.doc.UndoMark(),
	})
	if len(p.xformUndo) > 64 {
		p.xformUndo = p.xformUndo[len(p.xformUndo)-64:]
	}
	p.xformRedo = nil
}

func (p *PinWindow) undoAction() {
	if p == nil || p.doc == nil {
		return
	}
	if n := len(p.xformUndo); n > 0 && p.xformUndo[n-1].undoMark == p.doc.UndoMark() {
		top := p.xformUndo[n-1]
		p.xformUndo = p.xformUndo[:n-1]
		if top.crop != nil {
			cur := p.cropSnapshot()
			p.restoreCrop(top.crop)
			p.doc.Undo() // the annotations' positions from before the crop
			p.xformRedo = append(p.xformRedo, xformUndoEntry{state: p.rec.Transform, undoMark: p.doc.UndoMark(), redoMark: p.doc.RedoMark(), crop: cur})
			p.win.Invalidate()
			if p.annotBar != nil {
				p.annotBar.Invalidate()
			}
			return
		}
		p.xformRedo = append(p.xformRedo, xformUndoEntry{
			state:    p.rec.Transform,
			undoMark: p.doc.UndoMark(),
			redoMark: p.doc.RedoMark(),
		})
		p.rec.Transform = top.state
		p.bmpDirty = true
		p.win.Invalidate()
		if p.annotBar != nil {
			p.annotBar.Invalidate()
		}
		return
	}
	if p.doc.Undo() {
		p.bmpDirty = true
		p.win.Invalidate()
		if p.annotBar != nil {
			p.annotBar.Invalidate()
		}
	}
}

func (p *PinWindow) redoAction() {
	if p == nil || p.doc == nil {
		return
	}
	if n := len(p.xformRedo); n > 0 && p.xformRedo[n-1].redoable(p.doc) {
		top := p.xformRedo[n-1]
		p.xformRedo = p.xformRedo[:n-1]
		if top.crop != nil {
			cur := p.cropSnapshot()
			p.restoreCrop(top.crop)
			p.doc.Redo()
			p.xformUndo = append(p.xformUndo, xformUndoEntry{state: p.rec.Transform, undoMark: p.doc.UndoMark(), crop: cur})
			p.win.Invalidate()
			if p.annotBar != nil {
				p.annotBar.Invalidate()
			}
			return
		}
		p.xformUndo = append(p.xformUndo, xformUndoEntry{
			state:    p.rec.Transform,
			undoMark: p.doc.UndoMark(),
		})
		p.rec.Transform = top.state
		p.bmpDirty = true
		p.win.Invalidate()
		if p.annotBar != nil {
			p.annotBar.Invalidate()
		}
		return
	}
	if p.doc.Redo() {
		p.bmpDirty = true
		p.win.Invalidate()
		if p.annotBar != nil {
			p.annotBar.Invalidate()
		}
	}
}

// startPinOLEDragOut exports the pin's current visible content (or file list for KindFile)
// and begins a native Windows OLE CF_HDROP drag-out into external applications.
func (p *PinWindow) startPinOLEDragOut() {
	var paths []string
	if p.rec.Kind == KindFile && len(p.rec.Files) > 0 {
		for _, f := range p.rec.Files {
			if _, err := os.Stat(f); err == nil {
				paths = append(paths, f)
			}
		}
	}
	if len(paths) == 0 {
		img := p.ExportImage(true)
		if img == nil {
			return
		}
		dir := filepath.Join(os.TempDir(), "SnipGlyphDrag")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return
		}
		dst := filepath.Join(dir, fmt.Sprintf("pin_%d.png", p.rec.ID))
		data, err := save.Encode(img, save.FormatPNG, save.EncodeOptions{})
		if err != nil {
			return
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			return
		}
		paths = []string{dst}
	}
	if len(paths) > 0 {
		viewer.StartOLEFileDragOut(paths)
	}
}
