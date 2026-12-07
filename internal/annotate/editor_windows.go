//go:build windows

package annotate

import (
	"image"
	"sync"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
)

// EditorOptions configures the standalone Fluent 2 Image Annotation Editor window.
type EditorOptions struct {
	Title    string
	Base     *image.NRGBA
	Doc      *Document
	OnCopy   func(img *image.NRGBA)
	OnSave   func(img *image.NRGBA)
	OnPin    func(img *image.NRGBA, doc *Document)
	OnDocOCR func(img *image.NRGBA)
}

var (
	edWinMu sync.Mutex
	edLastW = 920
	edLastH = 620
)

// OpenImageEditor launches standalone Image Annotation Editor window
// (Beta feature: remembers last closed window dimensions, full 13-tool bar + Copy/Pin/Save/DocOCR).
// Must be called on the UI thread (host.Do).
func OpenImageEditor(opts EditorOptions) (*host.Window, error) {
	if opts.Base == nil {
		return nil, nil
	}
	th := theme.Current()
	doc := opts.Doc
	if doc == nil {
		doc = NewDocument()
	}
	title := opts.Title
	if title == "" {
		title = "图像编辑器 · SnipGlyph"
	}

	edWinMu.Lock()
	winW, winH := edLastW, edLastH
	edWinMu.Unlock()

	activeTool := ToolArrow
	toolColor := DefaultCommonPalette()[0]
	hlColor := DefaultHighlighterPalette()[0]
	strokeW := float32(3)
	serialNext := doc.NextSerialNumber(SerialArabic)

	var (
		win        *host.Window
		bmp        *com.ID2D1Bitmap1
		bmpDirty   = true
		imgRect    gfx.Rect
		drawing    bool
		draft      *Item
	)

	tb := widget.NewTitleBar(title, icons.Edit)
	tb.ShowMin = true
	tb.ShowMax = true

	toolSpecs := []struct {
		lbl  string
		tool ToolKind
	}{
		{"图形", ToolGeometry}, {"箭头", ToolArrow}, {"折线", ToolBrokenLine}, {"序号", ToolSerial},
		{"铅笔", ToolPencil}, {"荧光", ToolHighlighter}, {"马赛克", ToolMosaic}, {"文本", ToolText},
		{"橡皮", ToolEraser}, {"聚光", ToolSpotlight}, {"放大", ToolMagnifier}, {"水印", ToolWatermark},
	}
	toolBtns := make([]*widget.Button, len(toolSpecs))
	for i, sp := range toolSpecs {
		b := &widget.Button{Kind: widget.ButtonSubtle, Text: sp.lbl, Active: sp.tool == activeTool}
		tKind := sp.tool
		idx := i
		b.OnClick = func() {
			activeTool = tKind
			for j, ob := range toolBtns {
				ob.Active = j == idx
			}
			if tKind == ToolWatermark && doc.Watermark == nil {
				wm := DefaultWatermarkSpec()
				wm.Text = "SnipGlyph $yyyy-MM-dd$"
				doc.Watermark = &wm
				bmpDirty = true
			}
			win.Invalidate()
		}
		toolBtns[i] = b
	}

	btnUndo := widget.Button{Kind: widget.ButtonSubtle, Text: "撤销"}
	btnRedo := widget.Button{Kind: widget.ButtonSubtle, Text: "重做"}
	btnClear := widget.Button{Kind: widget.ButtonSubtle, Text: "清空"}
	btnDocOCR := widget.Button{Kind: widget.ButtonSubtle, Text: "文档识别"}
	btnPin := widget.Button{Kind: widget.ButtonStandard, Text: "贴图"}
	btnSave := widget.Button{Kind: widget.ButtonStandard, Text: "保存"}
	btnCopy := widget.Button{Kind: widget.ButtonPrimary, Text: "复制"}

	renderFinal := func(includeWM bool) *image.NRGBA {
		return Composite(opts.Base, doc, RenderOptions{IncludeWatermark: includeWM, Now: time.Now()})
	}

	closeWin := func() {
		if win != nil && !win.Closed() {
			edWinMu.Lock()
			edLastW = int(win.WidthDIP())
			edLastH = int(win.HeightDIP())
			edWinMu.Unlock()
			win.FadeClose(th.ReducedMotion, nil)
		}
	}
	tb.OnClose = closeWin
	tb.OnMinimize = func() { win.Minimize() }
	tb.OnMaximize = func() { win.ToggleMaximize() }

	btnUndo.OnClick = func() {
		if doc.Undo() {
			bmpDirty = true
			win.Invalidate()
		}
	}
	btnRedo.OnClick = func() {
		if doc.Redo() {
			bmpDirty = true
			win.Invalidate()
		}
	}
	btnClear.OnClick = func() {
		doc.ClearAll()
		bmpDirty = true
		win.Invalidate()
	}
	btnCopy.OnClick = func() {
		if opts.OnCopy != nil {
			go opts.OnCopy(renderFinal(true))
		}
	}
	btnSave.OnClick = func() {
		if opts.OnSave != nil {
			go opts.OnSave(renderFinal(true))
		}
	}
	btnPin.OnClick = func() {
		if opts.OnPin != nil {
			go opts.OnPin(opts.Base, doc)
		}
	}
	btnDocOCR.OnClick = func() {
		if opts.OnDocOCR != nil {
			go opts.OnDocOCR(renderFinal(false))
		}
	}

	actionBtns := []*widget.Button{&btnUndo, &btnRedo, &btnClear, &btnDocOCR, &btnPin, &btnSave, &btnCopy}
	palSwatches := DefaultCommonPalette()

	toCanvasPt := func(x, y float32) (Pt, bool) {
		if imgRect.Empty() || !imgRect.Contains(x, y) {
			return Pt{}, false
		}
		bw, bh := float32(opts.Base.Bounds().Dx()), float32(opts.Base.Bounds().Dy())
		return Pt{
			X: (x - imgRect.X) * bw / imgRect.W,
			Y: (y - imgRect.Y) * bh / imgRect.H,
		}, true
	}

	layout := func(w, h float32) {
		tb.Layout(w, win != nil && win.Maximized())
		// Top tool strip
		x := float32(12)
		y := tb.Height + 6
		for _, b := range toolBtns {
			b.Bounds = gfx.Rect{X: x, Y: y, W: 48, H: 28}
			x += 51
		}
		// Bottom action bar
		by := h - 42
		btnUndo.Bounds = gfx.Rect{X: 12, Y: by, W: 48, H: 30}
		btnRedo.Bounds = gfx.Rect{X: 64, Y: by, W: 48, H: 30}
		btnClear.Bounds = gfx.Rect{X: 116, Y: by, W: 48, H: 30}
		btnCopy.Bounds = gfx.Rect{X: w - 76, Y: by, W: 64, H: 30}
		btnSave.Bounds = gfx.Rect{X: w - 146, Y: by, W: 64, H: 30}
		btnPin.Bounds = gfx.Rect{X: w - 216, Y: by, W: 64, H: 30}
		btnDocOCR.Bounds = gfx.Rect{X: w - 298, Y: by, W: 76, H: 30}
	}

	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:        title,
		WidthDIP:     winW,
		HeightDIP:    winH,
		MinWidthDIP:  680,
		MinHeightDIP: 420,
		Resizable:    true,
		Maximizable:  true,
		Frameless:    true,
		Backdrop:     host.BackdropMica,
		Dark:         th.Dark,
		Round:        host.RoundDefault,
		OnHitTest:    func(x, y float32) host.HitResult { return tb.HitTest(x, y) },
		OnDestroy:    func() { com.Release(&bmp) },
		OnEvent: func(ev host.Event) {
			curTh := theme.Current()
			if ev.Kind == host.EventKeyDown {
				if ev.Mods.Ctrl && ev.VK == 'Z' {
					btnUndo.OnClick()
					return
				}
				if ev.Mods.Ctrl && ev.VK == 'Y' {
					btnRedo.OnClick()
					return
				}
				if ev.Mods.Ctrl && ev.VK == 'C' {
					btnCopy.OnClick()
					return
				}
				if ev.Mods.Ctrl && ev.VK == 'S' {
					btnSave.OnClick()
					return
				}
				if ev.VK == 0x1B {
					closeWin()
					return
				}
			}
			if c, d := tb.HandleEvent(win, ev, curTh); c || d {
				if d {
					win.Invalidate()
				}
				if c {
					return
				}
			}
			for _, b := range append(toolBtns, actionBtns...) {
				if c, d := b.HandleEvent(win, ev, curTh); c || d {
					if d {
						win.Invalidate()
					}
					if c {
						return
					}
				}
			}
			// Swatch click in bottom bar
			if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft {
				sy := win.HeightDIP() - 36
				sx := float32(180)
				for _, sw := range palSwatches {
					r := gfx.Rect{X: sx, Y: sy, W: 18, H: 18}
					if r.Contains(ev.X, ev.Y) {
						toolColor = sw
						win.Invalidate()
						return
					}
					sx += 22
				}
				// Canvas drawing start
				if pt, ok := toCanvasPt(ev.X, ev.Y); ok {
					col := toolColor
					if activeTool == ToolHighlighter {
						col = hlColor
					}
					it := &Item{
						Tool: activeTool, Color: col, Opacity: 1, Start: pt, End: pt,
						Rect: RectF{X: pt.X, Y: pt.Y}, StrokeWidth: strokeW,
						ArrowShape: ArrowStraight, RoundJoin: true, RoundCap: true, SmoothStroke: true,
						HighlighterMode: HighlighterLine, Blend: BlendMultiply,
						SerialFormat: SerialArabic, SerialStyle: SerialSolidCircle, SerialNumber: serialNext, SerialSize: 28,
						MosaicMode: MosaicPixelate, MosaicBrush: true, MosaicStrength: 12,
						EraserBrush: true, MagShape: ShapeEllipse, MagZoom: 1.5, LensCenter: pt, MagEraseMarks: true, MagAntiAlias: true,
					}
					if activeTool == ToolPencil || activeTool == ToolBrokenLine || activeTool == ToolMosaic || activeTool == ToolEraser {
						it.Points = []Pt{pt}
						if activeTool == ToolEraser {
							it.StrokeWidth = 14
						}
					}
					if activeTool == ToolHighlighter {
						it.StrokeWidth = 18
					}
					if activeTool == ToolSerial {
						serialNext++
					}
					doc.Add(it)
					draft = it
					drawing = true
					bmpDirty = true
					win.Invalidate()
				}
			}
			if ev.Kind == host.EventMouseMove && drawing && draft != nil {
				if pt, ok := toCanvasPt(ev.X, ev.Y); ok {
					switch draft.Tool {
					case ToolPencil, ToolBrokenLine, ToolMosaic, ToolEraser:
						draft.Points = append(draft.Points, pt)
					case ToolArrow, ToolHighlighter:
						draft.End = pt
					default:
						draft.Rect = RectF{X: draft.Start.X, Y: draft.Start.Y, W: pt.X - draft.Start.X, H: pt.Y - draft.Start.Y}
					}
					bmpDirty = true
					win.Invalidate()
				}
			}
			if ev.Kind == host.EventMouseUp && drawing {
				drawing = false
				draft = nil
				bmpDirty = true
				win.Invalidate()
			}
		},
		OnRender: func(c *gfx.Canvas, now time.Time) bool {
			curTh := theme.Current()
			pal := curTh.Palette
			w, h := c.Width(), c.Height()
			layout(w, h)
			if !win.Transparent() {
				c.FillRect(c.Bounds(), pal.WindowBg)
			}
			anim := tb.Draw(c, curTh, now)

			// Canvas stage
			stage := gfx.Rect{X: 12, Y: tb.Height + 42, W: w - 24, H: h - tb.Height - 94}
			c.FillRoundedRect(stage, 8, pal.Layer)
			c.StrokeRoundedRect(stage.Inset(0.5, 0.5), 8, pal.Stroke, 1)

			if bmpDirty && win.Surface() != nil {
				com.Release(&bmp)
				comp := renderFinal(true)
				bmp, _ = win.Surface().NewBitmapFromNRGBA(comp.Bounds().Dx(), comp.Bounds().Dy(), comp.Pix)
				bmpDirty = false
			}
			if bmp != nil {
				bw, bh := float32(opts.Base.Bounds().Dx()), float32(opts.Base.Bounds().Dy())
				sc := min((stage.W-16)/bw, (stage.H-16)/bh)
				if sc > 1 {
					sc = 1
				}
				dw, dh := bw*sc, bh*sc
				imgRect = gfx.Rect{X: stage.X + (stage.W-dw)/2, Y: stage.Y + (stage.H-dh)/2, W: dw, H: dh}
				c.DrawBitmap(bmp, imgRect, 1.0, true)
			}

			for _, b := range append(toolBtns, actionBtns...) {
				if b.Draw(c, curTh, now) {
					anim = true
				}
			}
			// Color swatches
			sy := h - 36
			sx := float32(180)
			for _, sw := range palSwatches {
				r := gfx.Rect{X: sx, Y: sy, W: 18, H: 18}
				c.FillRoundedRect(r, 4, gfx.RGBA(sw.R, sw.G, sw.B, 1))
				if sw == toolColor {
					c.StrokeRoundedRect(r, 4, pal.Accent, 2)
				}
				sx += 22
			}
			return anim
		},
	})
	if err != nil {
		return nil, err
	}
	win.FadeShow(true, th.ReducedMotion)
	return win, nil
}
