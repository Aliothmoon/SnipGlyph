//go:build windows

package annotate

import (
	"fmt"
	"image"
	"math"
	"strings"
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
	edLastW = 960
	edLastH = 640
)

// OpenImageEditor launches the standalone Fluent 2 Image Annotation Editor window
// with all 13 vector icon tools, hover tooltips, contextual stroke/shape/color controls,
// inline text typing, straight/polyline drawing, and mouse-wheel canvas zoom.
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
		title = "图像标注编辑 · SnipGlyph"
	}

	edWinMu.Lock()
	winW, winH := edLastW, edLastH
	edWinMu.Unlock()

	activeTool := ToolArrow
	geoShape := ShapeRect
	geoFilled := false
	toolColor := DefaultCommonPalette()[0]
	hlColor := DefaultHighlighterPalette()[0]
	strokeW := float32(4)
	fontSize := float32(20)
	serialNext := doc.NextSerialNumber(SerialArabic)
	zoom := float32(1.0)
	var zoomInit bool

	var (
		win      *host.Window
		bmp      *com.ID2D1Bitmap1
		bmpDirty = true
		imgRect  gfx.Rect
		drawing  bool
		typing   bool
		textBuf  string
		draft    *Item
		tip      widget.Tooltip
	)

	tb := widget.NewTitleBar(title, icons.Edit)
	tb.ShowMin = true
	tb.ShowMax = true

	toolSpecs := []struct {
		ic   icons.ID
		tip  string
		tool ToolKind
	}{
		{icons.Rect, "矩形 / 几何 (1)", ToolGeometry},
		{icons.Arrow, "箭头 (2)", ToolArrow},
		{icons.LineStraight, "直线 (3)", ToolBrokenLine},
		{icons.Serial, "步骤序号 (4)", ToolSerial},
		{icons.Pencil, "自由铅笔 (5)", ToolPencil},
		{icons.Highlighter, "荧光马克笔 (6)", ToolHighlighter},
		{icons.Mosaic, "马赛克打码 (7)", ToolMosaic},
		{icons.AutoMosaic, "智能隐私框选", ToolAutoMosaic},
		{icons.Text, "文字标注 (8)", ToolText},
		{icons.Eraser, "橡皮擦 (9)", ToolEraser},
		{icons.Spotlight, "聚光灯高亮 (0)", ToolSpotlight},
		{icons.Magnifier, "局部放大镜", ToolMagnifier},
		{icons.Watermark, "水印图章", ToolWatermark},
	}

	commitText := func() {
		if typing && draft != nil {
			if strings.TrimSpace(draft.Text) == "" {
				doc.Delete(draft.ID)
			}
			typing = false
			draft = nil
			textBuf = ""
			bmpDirty = true
		}
	}

	toolBtns := make([]*widget.Button, len(toolSpecs))
	for i, sp := range toolSpecs {
		b := &widget.Button{Kind: widget.ButtonIcon, Icon: sp.ic, Tooltip: sp.tip, Active: sp.tool == activeTool}
		tKind := sp.tool
		idx := i
		b.OnClick = func() {
			commitText()
			activeTool = tKind
			for j, ob := range toolBtns {
				ob.Active = j == idx
			}
			if tKind == ToolWatermark && doc.Watermark == nil {
				wm := DefaultWatermarkSpec()
				wm.Text = "SnipGlyph $yyyy-MM-dd$"
				wm.Color = toolColor
				doc.Watermark = &wm
				bmpDirty = true
			}
			win.Invalidate()
		}
		toolBtns[i] = b
	}

	btnShape := widget.Button{Kind: widget.ButtonIcon, Icon: icons.Ellipse, Tooltip: "切换矩形 / 椭圆"}
	btnFill := widget.Button{Kind: widget.ButtonIcon, Icon: icons.RectFilled, Tooltip: "切换实心填充"}
	btnWSmall := widget.Button{Kind: widget.ButtonSubtle, Text: "细", Tooltip: "细笔画 (2px)"}
	btnWMed := widget.Button{Kind: widget.ButtonSubtle, Text: "中", Active: true, Tooltip: "标准笔画 (4px)"}
	btnWLarge := widget.Button{Kind: widget.ButtonSubtle, Text: "粗", Tooltip: "粗笔画 (8px)"}

	setStroke := func(sw float32) {
		strokeW = sw
		btnWSmall.Active = sw <= 2.5
		btnWMed.Active = sw > 2.5 && sw <= 6
		btnWLarge.Active = sw > 6
		win.Invalidate()
	}
	btnShape.OnClick = func() {
		if geoShape == ShapeRect {
			geoShape = ShapeEllipse
		} else {
			geoShape = ShapeRect
		}
		toolBtns[0].Icon = icons.Rect
		if geoShape == ShapeEllipse {
			toolBtns[0].Icon = icons.Ellipse
		}
		win.Invalidate()
	}
	btnFill.OnClick = func() {
		geoFilled = !geoFilled
		btnFill.Active = geoFilled
		win.Invalidate()
	}
	btnWSmall.OnClick = func() { setStroke(2) }
	btnWMed.OnClick = func() { setStroke(4) }
	btnWLarge.OnClick = func() { setStroke(8) }

	btnUndo := widget.Button{Kind: widget.ButtonIcon, Icon: icons.Undo, Tooltip: "撤销 (Ctrl+Z)"}
	btnRedo := widget.Button{Kind: widget.ButtonIcon, Icon: icons.Redo, Tooltip: "重做 (Ctrl+Y)"}
	btnClear := widget.Button{Kind: widget.ButtonIcon, Icon: icons.Broom, Tooltip: "清空全部标注 (可撤销)"}
	btnDocOCR := widget.Button{Kind: widget.ButtonSubtle, Icon: icons.Document, Text: "文档识别"}
	btnPin := widget.Button{Kind: widget.ButtonStandard, Icon: icons.Pin, Text: "贴图"}
	btnSave := widget.Button{Kind: widget.ButtonStandard, Icon: icons.Save, Text: "保存"}
	btnCopy := widget.Button{Kind: widget.ButtonPrimary, Icon: icons.Copy, Text: "复制"}

	renderFinal := func(includeWM bool) *image.NRGBA {
		return Composite(opts.Base, doc, RenderOptions{IncludeWatermark: includeWM, Now: time.Now()})
	}

	closeWin := func() {
		commitText()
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
		commitText()
		if doc.Undo() {
			bmpDirty = true
			win.Invalidate()
		}
	}
	btnRedo.OnClick = func() {
		commitText()
		if doc.Redo() {
			bmpDirty = true
			win.Invalidate()
		}
	}
	btnClear.OnClick = func() {
		commitText()
		doc.ClearAllUndoable()
		bmpDirty = true
		win.Invalidate()
	}
	btnCopy.OnClick = func() {
		commitText()
		if opts.OnCopy != nil {
			go opts.OnCopy(renderFinal(true))
		}
	}
	btnSave.OnClick = func() {
		commitText()
		if opts.OnSave != nil {
			go opts.OnSave(renderFinal(true))
		}
	}
	btnPin.OnClick = func() {
		commitText()
		if opts.OnPin != nil {
			go opts.OnPin(opts.Base, doc)
		}
	}
	btnDocOCR.OnClick = func() {
		commitText()
		if opts.OnDocOCR != nil {
			go opts.OnDocOCR(renderFinal(false))
		}
	}

	styleBtns := []*widget.Button{&btnShape, &btnFill, &btnWSmall, &btnWMed, &btnWLarge}
	actionBtns := []*widget.Button{&btnUndo, &btnRedo, &btnClear, &btnDocOCR, &btnPin, &btnSave, &btnCopy}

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
		btnUndo.Disabled = !doc.CanUndo()
		btnRedo.Disabled = !doc.CanRedo()

		// Top single-row vector icon toolbar + contextual style strip
		x := float32(12)
		y := tb.Height + 5
		for _, b := range toolBtns {
			b.Bounds = gfx.Rect{X: x, Y: y, W: 32, H: 30}
			x += 34
		}
		x += 8
		btnUndo.Bounds = gfx.Rect{X: x, Y: y, W: 30, H: 30}
		btnRedo.Bounds = gfx.Rect{X: x + 32, Y: y, W: 30, H: 30}
		btnClear.Bounds = gfx.Rect{X: x + 64, Y: y, W: 30, H: 30}

		// Right-aligned style controls on top bar
		rx := w - 12 - 3*30 - 2*32 - 10
		if rx > x+102 {
			btnShape.Bounds = gfx.Rect{X: rx, Y: y, W: 30, H: 30}
			btnFill.Bounds = gfx.Rect{X: rx + 32, Y: y, W: 30, H: 30}
			btnWSmall.Bounds = gfx.Rect{X: rx + 68, Y: y + 2, W: 28, H: 26}
			btnWMed.Bounds = gfx.Rect{X: rx + 98, Y: y + 2, W: 28, H: 26}
			btnWLarge.Bounds = gfx.Rect{X: rx + 128, Y: y + 2, W: 28, H: 26}
		}

		// Bottom bar: Color Swatches on left, Output CTAs on right
		by := h - 42
		btnCopy.Bounds = gfx.Rect{X: w - 88, Y: by, W: 76, H: 32}
		btnSave.Bounds = gfx.Rect{X: w - 170, Y: by, W: 76, H: 32}
		btnPin.Bounds = gfx.Rect{X: w - 252, Y: by, W: 76, H: 32}
		btnDocOCR.Bounds = gfx.Rect{X: w - 354, Y: by, W: 96, H: 32}
	}

	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:        title,
		WidthDIP:     winW,
		HeightDIP:    winH,
		MinWidthDIP:  760,
		MinHeightDIP: 460,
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
			now := time.Now()
			if ev.Kind == host.EventChar && typing && draft != nil {
				if ev.Rune >= 0x20 {
					textBuf += string(ev.Rune)
					draft.Text = textBuf
					draft.Rect.W = max(140, float32(len([]rune(textBuf)))*draft.FontSize*0.95+20)
					bmpDirty = true
					win.Invalidate()
				}
				return
			}
			if ev.Kind == host.EventKeyDown {
				if typing && draft != nil {
					switch ev.VK {
					case 0x1B, 0x0D:
						commitText()
						win.Invalidate()
						return
					case 0x08:
						rs := []rune(textBuf)
						if len(rs) > 0 {
							textBuf = string(rs[:len(rs)-1])
							draft.Text = textBuf
							bmpDirty = true
							win.Invalidate()
						}
						return
					}
					return
				}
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
			if ev.Kind == host.EventMouseWheel {
				step := float32(1)
				if ev.WheelDelta < 0 {
					step = -1
				}
				if ev.Mods.Ctrl {
					zoom = max(0.2, min(4.0, zoom+step*0.12))
					zoomInit = true
					win.Invalidate()
					return
				}
				if activeTool == ToolText {
					fontSize = max(10, min(80, fontSize+step*2))
				} else {
					setStroke(max(1, min(32, strokeW+step)))
				}
				return
			}

			if c, d := tb.HandleEvent(win, ev, curTh); c || d {
				if d {
					win.Invalidate()
				}
				if c {
					return
				}
			}
			allBtns := append(append([]*widget.Button(nil), toolBtns...), append(styleBtns, actionBtns...)...)
			var hovTip string
			var hovRect gfx.Rect
			for _, b := range allBtns {
				if c, d := b.HandleEvent(win, ev, curTh); c || d {
					if d {
						win.Invalidate()
					}
					if c {
						tip.Dismiss()
						return
					}
				}
				if !b.Disabled && b.Tooltip != "" && b.Bounds.Contains(ev.X, ev.Y) {
					hovTip = b.Tooltip
					hovRect = b.Bounds
				}
			}
			if ev.Kind == host.EventMouseMove {
				tip.SetTarget(hovTip, hovRect, now)
			} else if ev.Kind == host.EventMouseLeave {
				tip.Dismiss()
			}

			swatches := DefaultCommonPalette()
			if activeTool == ToolHighlighter {
				swatches = DefaultHighlighterPalette()
			}
			if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft {
				sy := win.HeightDIP() - 35
				sx := float32(14)
				for _, sw := range swatches {
					r := gfx.Rect{X: sx, Y: sy, W: 20, H: 20}
					if r.Contains(ev.X, ev.Y) {
						if activeTool == ToolHighlighter {
							hlColor = sw
						} else {
							toolColor = sw
							if doc.Watermark != nil && activeTool == ToolWatermark {
								doc.Watermark.Color = sw
								bmpDirty = true
							}
						}
						win.Invalidate()
						return
					}
					sx += 25
				}
				if activeTool == ToolWatermark {
					return
				}
				if pt, ok := toCanvasPt(ev.X, ev.Y); ok {
					commitText()
					if activeTool == ToolText {
						it := &Item{
							Tool: ToolText, Color: toolColor, Opacity: 1,
							Rect:     RectF{X: pt.X, Y: pt.Y, W: 160, H: fontSize * 1.5},
							FontName: "Microsoft YaHei UI", FontSize: fontSize, Wrap: WrapWordOrAnywhere,
						}
						doc.Add(it)
						draft = it
						typing = true
						textBuf = ""
						bmpDirty = true
						win.Invalidate()
						return
					}
					col := toolColor
					if activeTool == ToolHighlighter {
						col = hlColor
					}
					it := &Item{
						Tool: activeTool, Color: col, Opacity: 1, Start: pt, End: pt,
						Rect: RectF{X: pt.X, Y: pt.Y}, StrokeWidth: strokeW,
						GeoShape: geoShape, Filled: geoFilled,
						ArrowShape: ArrowSolid, RoundJoin: true, RoundCap: true, SmoothStroke: true,
						HighlighterMode: HighlighterLine, Blend: BlendMultiply,
						SerialFormat: SerialArabic, SerialStyle: SerialSolidCircle, SerialNumber: serialNext, SerialSize: 28,
						MosaicMode: MosaicPixelate, MosaicBrush: activeTool != ToolAutoMosaic, MosaicStrength: 16,
						EraserBrush: true, MagShape: ShapeEllipse, MagZoom: 2.0, LensCenter: pt, MagEraseMarks: true, MagAntiAlias: true,
					}
					switch activeTool {
					case ToolPencil, ToolMosaic, ToolEraser, ToolHighlighter:
						it.Points = []Pt{pt}
						if activeTool == ToolEraser {
							it.StrokeWidth = max(14, strokeW*3)
						} else if activeTool == ToolHighlighter {
							it.StrokeWidth = max(16, strokeW*4)
						} else if activeTool == ToolMosaic {
							it.StrokeWidth = max(12, strokeW*3)
						}
					case ToolBrokenLine:
						it.Points = []Pt{pt, pt}
						it.SmoothStroke = false
					case ToolAutoMosaic:
						it.Tool = ToolMosaic
						it.MosaicBrush = false
					case ToolSerial:
						serialNext++
					}
					doc.Add(it)
					draft = it
					drawing = true
					win.SetCapture()
					bmpDirty = true
					win.Invalidate()
				}
			}
			if ev.Kind == host.EventMouseMove && drawing && draft != nil {
				if pt, ok := toCanvasPt(ev.X, ev.Y); ok {
					switch draft.Tool {
					case ToolPencil, ToolEraser, ToolHighlighter:
						draft.Points = append(draft.Points, pt)
						draft.End = pt
					case ToolMosaic:
						if draft.MosaicBrush {
							draft.Points = append(draft.Points, pt)
						} else {
							draft.Rect = RectF{X: draft.Start.X, Y: draft.Start.Y, W: pt.X - draft.Start.X, H: pt.Y - draft.Start.Y}
						}
					case ToolBrokenLine:
						if len(draft.Points) >= 2 {
							draft.Points[len(draft.Points)-1] = pt
						}
					case ToolArrow:
						draft.End = pt
					case ToolMagnifier:
						draft.Rect = RectF{X: draft.Start.X, Y: draft.Start.Y, W: pt.X - draft.Start.X, H: pt.Y - draft.Start.Y}
						r := draft.Rect.Normalized()
						draft.LensCenter = Pt{X: r.X + r.W*0.5, Y: r.Y + r.H*0.5}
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
				win.ReleaseCapture()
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

			stage := gfx.Rect{X: 12, Y: tb.Height + 40, W: w - 24, H: h - tb.Height - 92}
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
				fit := min((stage.W-16)/bw, (stage.H-16)/bh)
				if fit > 1 {
					fit = 1
				}
				if !zoomInit {
					zoom = fit
					zoomInit = true
				}
				dw, dh := bw*zoom, bh*zoom
				c.PushClip(stage.Inset(2, 2))
				imgRect = gfx.Rect{X: stage.X + (stage.W-dw)/2, Y: stage.Y + (stage.H-dh)/2, W: dw, H: dh}
				c.DrawBitmap(bmp, imgRect, 1.0, false)
				if typing && draft != nil {
					tx := imgRect.X + (draft.Rect.X/bw)*imgRect.W
					ty := imgRect.Y + (draft.Rect.Y/bh)*imgRect.H
					tw := max(120, (draft.Rect.W/bw)*imgRect.W)
					tht := max(24, (draft.Rect.H/bh)*imgRect.H)
					boxR := gfx.Rect{X: tx - 3, Y: ty - 2, W: tw + 6, H: tht + 4}
					c.StrokeRect(boxR, pal.Accent, 1.5)
					if draft.Text == "" {
						c.DrawText("输入文字 (Enter 完成)", boxR.Inset(4, 0), gfx.TextStyle{Family: curTh.FontSans, Size: 12, VAlign: gfx.VAlignCenter}, pal.Ink3)
					}
				}
				c.PopClip()
			}

			for _, b := range append(append([]*widget.Button(nil), toolBtns...), append(styleBtns, actionBtns...)...) {
				if b.Draw(c, curTh, now) {
					anim = true
				}
			}

			swatches := DefaultCommonPalette()
			curCol := toolColor
			if activeTool == ToolHighlighter {
				swatches = DefaultHighlighterPalette()
				curCol = hlColor
			}
			sy := h - 35
			sx := float32(14)
			for _, sw := range swatches {
				r := gfx.Rect{X: sx, Y: sy, W: 20, H: 20}
				c.FillRoundedRect(r, 4.5, gfx.RGBA(sw.R, sw.G, sw.B, 1))
				c.StrokeRoundedRect(r, 4.5, pal.StrokeStrong, 1)
				if sw == curCol {
					c.StrokeRoundedRect(r.Inset(-2, -2), 6, pal.Accent, 2)
				}
				sx += 25
			}
			c.DrawText(fmt.Sprintf("%.0f%%  (Ctrl+滚轮缩放 · 滚轮调粗细 %.0fpx)", zoom*100, math.Round(float64(strokeW))),
				gfx.Rect{X: sx + 8, Y: sy - 3, W: max(40, btnDocOCR.Bounds.X-sx-16), H: 26},
				gfx.TextStyle{Family: curTh.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink3)

			if tip.Draw(c, curTh, now) {
				anim = true
			}
			return anim
		},
	})
	if err != nil {
		return nil, err
	}
	tip.OnWake = func() {
		if win != nil && !win.Closed() {
			win.Invalidate()
		}
	}
	win.FadeShow(true, th.ReducedMotion)
	return win, nil
}
