//go:build windows

package annotate

import (
	"context"
	"fmt"
	"image"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/winclip"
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
	activeEditors atomic.Int32
	edWinMu       sync.Mutex
	edLastW = 960
	edLastH = 640
)

// ActiveEditorCount returns the number of currently open standalone annotation editor windows.
func ActiveEditorCount() int {
	return int(activeEditors.Load())
}

// OpenImageEditor launches the standalone Fluent 2 Image Annotation Editor window
// with all 13 vector icon tools, hover tooltips, contextual stroke/shape/color controls,
// movable & 4-corner-scalable text boxes with Chinese IME, secondary selection, and canvas zoom.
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
		title = i18n.Tr("图像标注编辑 · SnipGlyph")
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
		win            *host.Window
		bmp            *com.ID2D1Bitmap1
		bmpDirty       = true
		imgRect        gfx.Rect
		drawing        bool
		typing         bool
		textEdit       TextEditBuffer
		draft          *Item
		movingItem     bool
		rMovingItem    bool
		stripMode      bool
		stripDragging  bool
		stripVertical  bool
		stripStartPx   float32
		stripEndPx     float32
		moveLastPt     Pt
		hoverCanvasPt  Pt
		hoverInCanvas  bool
		pressPt        Pt
		wasSelected    bool
		textPressInBox bool
		textDragBox    bool
		resizingPart   GizmoPart
		resizeOrigItem *Item
		resizeOrigBox  RectF
		hotGizmo       GizmoPart
		tip            widget.Tooltip
	)

	tb := widget.NewTitleBar(title, icons.Edit)
	tb.ShowMin = true
	tb.ShowMax = true

	toolSpecs := []struct {
		ic   icons.ID
		tip  string
		tool ToolKind
	}{
		{icons.Rect, i18n.Tr("矩形 / 几何 (1)"), ToolGeometry},
		{icons.Arrow, i18n.Tr("箭头 (2)"), ToolArrow},
		{icons.LineStraight, i18n.Tr("直线 (3)"), ToolBrokenLine},
		{icons.Serial, i18n.Tr("步骤序号 (4)"), ToolSerial},
		{icons.Pencil, i18n.Tr("自由铅笔 (5)"), ToolPencil},
		{icons.Highlighter, i18n.Tr("荧光马克笔 (6)"), ToolHighlighter},
		{icons.Mosaic, i18n.Tr("马赛克打码 (7)"), ToolMosaic},
		{icons.AutoMosaic, i18n.Tr("智能隐私框选"), ToolAutoMosaic},
		{icons.Text, i18n.Tr("文字标注 (8)"), ToolText},
		{icons.Eraser, i18n.Tr("橡皮擦 (9)"), ToolEraser},
		{icons.Spotlight, i18n.Tr("聚光灯高亮 (0)"), ToolSpotlight},
		{icons.Magnifier, i18n.Tr("局部放大镜"), ToolMagnifier},
		{icons.Watermark, i18n.Tr("水印图章"), ToolWatermark},
	}

	syncTextDraft := func() {
		if draft == nil {
			return
		}
		draft.Text = textEdit.DisplayString()
		SyncTextItemBounds(draft)
		bmpDirty = true
		if win != nil && !win.Closed() {
			win.Invalidate()
		}
	}

	commitText := func() {
		if typing {
			if win != nil {
				win.CancelIME()
				win.SetIMEEnabled(false)
			}
			textEdit.ClearIME()
			if draft != nil {
				finalTxt := textEdit.String()
				draft.Text = finalTxt
				if strings.TrimSpace(finalTxt) == "" {
					doc.Delete(draft.ID)
				} else {
					SyncTextItemBounds(draft)
					doc.SelectedID = draft.ID
				}
			}
			typing = false
			textPressInBox = false
			textDragBox = false
			draft = nil
			textEdit.SetText("")
			bmpDirty = true
		}
	}

	startTextEdit := func(it *Item) {
		if it == nil {
			return
		}
		if typing && draft != nil && draft != it {
			commitText()
		}
		doc.SelectedID = it.ID
		draft = it
		typing = true
		textEdit.SetText(it.Text)
		SyncTextItemBounds(it)
		if win != nil {
			win.SetIMEEnabled(true)
		}
		bmpDirty = true
		if win != nil && !win.Closed() {
			win.Invalidate()
		}
	}

	toolBtns := make([]*widget.Button, len(toolSpecs))
	selectToolByKind := func(tKind ToolKind) {
		commitText()
		if activeTool == tKind {
			activeTool = ToolNone
		} else {
			activeTool = tKind
		}
		for j, ob := range toolBtns {
			ob.Active = toolSpecs[j].tool == activeTool
		}
		if activeTool == ToolWatermark {
			if doc.Watermark == nil {
				wm := DefaultWatermarkSpec()
				wm.Text = "SnipGlyph $yyyy-MM-dd$"
				wm.Color = toolColor
				doc.Watermark = &wm
				bmpDirty = true
			}
		}
		if win != nil && !win.Closed() {
			win.Invalidate()
		}
	}

	wmInitText := "SnipGlyph $yyyy-MM-dd$"
	if doc.Watermark != nil && doc.Watermark.Text != "" {
		wmInitText = doc.Watermark.Text
	}
	wmEd := text.New(text.Config{
		Placeholder: i18n.Tr("输入水印或图章文字…"),
		LeadingIcon: icons.Edit,
		ClearButton: true,
		OnChange: func(val string) {
			if doc.Watermark == nil {
				wm := DefaultWatermarkSpec()
				wm.Color = toolColor
				doc.Watermark = &wm
			}
			doc.Watermark.Text = val
			bmpDirty = true
			if win != nil && !win.Closed() {
				win.Invalidate()
			}
		},
	})
	wmEd.SetText(wmInitText)

	btnStrip := widget.Button{Kind: widget.ButtonIcon, Icon: icons.Crop, Tooltip: i18n.Tr("条带删减裁剪 (拖选删除中间行，按住 Shift 删除列)")}
	origSelectTool := selectToolByKind
	selectToolByKind = func(tKind ToolKind) {
		stripMode = false
		btnStrip.Active = false
		origSelectTool(tKind)
		if activeTool == ToolWatermark && doc.Watermark != nil {
			if wmEd.Text() != doc.Watermark.Text {
				wmEd.SetText(doc.Watermark.Text)
			}
			if win != nil {
				wmEd.Focus(win, true, theme.Current().ReducedMotion)
			}
		} else if win != nil {
			wmEd.Focus(win, false, true)
		}
	}

	for i, sp := range toolSpecs {
		b := &widget.Button{Kind: widget.ButtonIcon, Icon: sp.ic, Tooltip: sp.tip, Active: sp.tool == activeTool}
		tKind := sp.tool
		b.OnClick = func() { selectToolByKind(tKind) }
		toolBtns[i] = b
	}

	btnShape := widget.Button{Kind: widget.ButtonIcon, Icon: icons.Ellipse, Tooltip: i18n.Tr("切换矩形 / 椭圆")}
	btnFill := widget.Button{Kind: widget.ButtonIcon, Icon: icons.RectFilled, Tooltip: i18n.Tr("切换实心填充")}
	btnWSmall := widget.Button{Kind: widget.ButtonSubtle, Text: i18n.Tr("细"), Tooltip: i18n.Tr("细笔画 (2px)")}
	btnWMed := widget.Button{Kind: widget.ButtonSubtle, Text: i18n.Tr("中"), Active: true, Tooltip: i18n.Tr("标准笔画 (4px)")}
	btnWLarge := widget.Button{Kind: widget.ButtonSubtle, Text: i18n.Tr("粗"), Tooltip: i18n.Tr("粗笔画 (8px)")}

	setStroke := func(sw float32) {
		strokeW = sw
		btnWSmall.Active = sw <= 2.5
		btnWMed.Active = sw > 2.5 && sw <= 6
		btnWLarge.Active = sw > 6
		if sel := doc.Selected(); sel != nil && sel.Tool != ToolText {
			sel.StrokeWidth = sw
			bmpDirty = true
		}
		if win != nil && !win.Closed() {
			win.Invalidate()
		}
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
		if sel := doc.Selected(); sel != nil && sel.Tool == ToolGeometry {
			sel.GeoShape = geoShape
			bmpDirty = true
		}
		win.Invalidate()
	}
	btnFill.OnClick = func() {
		geoFilled = !geoFilled
		btnFill.Active = geoFilled
		if sel := doc.Selected(); sel != nil && sel.Tool == ToolGeometry {
			sel.Filled = geoFilled
			bmpDirty = true
		}
		win.Invalidate()
	}
	btnWSmall.OnClick = func() { setStroke(2) }
	btnWMed.OnClick = func() { setStroke(4) }
	btnWLarge.OnClick = func() { setStroke(8) }

	btnUndo := widget.Button{Kind: widget.ButtonIcon, Icon: icons.Undo, Tooltip: i18n.Tr("撤销 (Ctrl+Z)")}
	btnRedo := widget.Button{Kind: widget.ButtonIcon, Icon: icons.Redo, Tooltip: i18n.Tr("重做 (Ctrl+Y)")}
	btnClear := widget.Button{Kind: widget.ButtonIcon, Icon: icons.Broom, Tooltip: i18n.Tr("清空全部标注 (可撤销)")}
	btnDocOCR := widget.Button{Kind: widget.ButtonSubtle, Icon: icons.Document, Text: i18n.Tr("文档识别")}
	btnPin := widget.Button{Kind: widget.ButtonStandard, Icon: icons.Pin, Text: i18n.Tr("贴图")}
	btnSave := widget.Button{Kind: widget.ButtonStandard, Icon: icons.Save, Text: i18n.Tr("保存")}
	btnCopy := widget.Button{Kind: widget.ButtonPrimary, Icon: icons.Copy, Text: i18n.Tr("复制")}

	var compBuf *image.NRGBA
	type baseDocSnap struct {
		base     *image.NRGBA
		doc      *Document
		docDepth int
	}
	var baseUndo []baseDocSnap
	var baseRedo []baseDocSnap
	var stripStartPt Pt
	btnStrip.OnClick = func() {
		commitText()
		stripMode = !stripMode
		btnStrip.Active = stripMode
		if stripMode {
			activeTool = ToolNone
			for _, ob := range toolBtns {
				ob.Active = false
			}
		}
		if win != nil && !win.Closed() {
			win.Invalidate()
		}
	}

	saveNormalSize := func() {
		if win != nil && !win.Closed() && !win.Maximized() && !win.Minimized() {
			edWinMu.Lock()
			edLastW = int(win.WidthDIP())
			edLastH = int(win.HeightDIP())
			edWinMu.Unlock()
		}
	}

	closeWin := func() {
		commitText()
		saveNormalSize()
		if win != nil && !win.Closed() {
			win.FadeClose(th.ReducedMotion, nil)
		}
	}
	tb.OnClose = closeWin
	tb.OnMinimize = func() { win.Minimize() }
	tb.OnMaximize = func() { win.ToggleMaximize() }

	btnUndo.OnClick = func() {
		commitText()
		if len(baseUndo) > 0 && baseUndo[len(baseUndo)-1].docDepth == doc.UndoLen() {
			snap := baseUndo[len(baseUndo)-1]
			baseUndo = baseUndo[:len(baseUndo)-1]
			baseRedo = append(baseRedo, baseDocSnap{base: opts.Base, doc: doc.Clone(), docDepth: doc.UndoLen()})
			opts.Base = snap.base
			doc = snap.doc
			com.Release(&bmp)
			bmpDirty = true
			win.Invalidate()
			return
		}
		if doc.Undo() {
			baseRedo = nil
			bmpDirty = true
			win.Invalidate()
		}
	}
	btnRedo.OnClick = func() {
		commitText()
		if len(baseRedo) > 0 && baseRedo[len(baseRedo)-1].docDepth == doc.UndoLen() {
			snap := baseRedo[len(baseRedo)-1]
			baseRedo = baseRedo[:len(baseRedo)-1]
			baseUndo = append(baseUndo, baseDocSnap{base: opts.Base, doc: doc.Clone(), docDepth: doc.UndoLen()})
			opts.Base = snap.base
			doc = snap.doc
			com.Release(&bmp)
			bmpDirty = true
			win.Invalidate()
			return
		}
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
	snapshotDoc := func() (*image.NRGBA, *Document) {
		commitText()
		return opts.Base, doc.Clone()
	}
	btnCopy.OnClick = func() {
		baseImg, snap := snapshotDoc()
		if opts.OnCopy != nil {
			go func() {
				opts.OnCopy(Composite(baseImg, snap, RenderOptions{IncludeWatermark: true, Now: time.Now()}))
			}()
		}
	}
	btnSave.OnClick = func() {
		baseImg, snap := snapshotDoc()
		if opts.OnSave != nil {
			go func() {
				opts.OnSave(Composite(baseImg, snap, RenderOptions{IncludeWatermark: true, Now: time.Now()}))
			}()
		}
	}
	btnPin.OnClick = func() {
		baseImg, snap := snapshotDoc()
		if opts.OnPin != nil {
			go opts.OnPin(baseImg, snap)
		}
	}
	btnDocOCR.OnClick = func() {
		baseImg, snap := snapshotDoc()
		if opts.OnDocOCR != nil {
			go func() {
				opts.OnDocOCR(Composite(baseImg, snap, RenderOptions{IncludeWatermark: false, Now: time.Now()}))
			}()
		}
	}

	styleBtns := []*widget.Button{&btnStrip, &btnShape, &btnFill, &btnWSmall, &btnWMed, &btnWLarge}
	actionBtns := []*widget.Button{&btnUndo, &btnRedo, &btnClear, &btnDocOCR, &btnPin, &btnSave, &btnCopy}

	toCanvasPt := func(x, y float32) (Pt, bool) {
		if imgRect.Empty() || !imgRect.Contains(x, y) {
			return Pt{}, false
		}
		bw, bh := float32(opts.Base.Bounds().Dx()), float32(opts.Base.Bounds().Dy())
		return Pt{
			X: (x - imgRect.X) * bw / max(1, imgRect.W),
			Y: (y - imgRect.Y) * bh / max(1, imgRect.H),
		}, true
	}

	toCanvasUnclamped := func(x, y float32) Pt {
		if imgRect.Empty() {
			return Pt{X: x, Y: y}
		}
		bw, bh := float32(opts.Base.Bounds().Dx()), float32(opts.Base.Bounds().Dy())
		return Pt{
			X: (x - imgRect.X) * bw / max(1, imgRect.W),
			Y: (y - imgRect.Y) * bh / max(1, imgRect.H),
		}
	}

	toDIPBox := func(b RectF, padDIP float32) gfx.Rect {
		bw, bh := float32(max(1, opts.Base.Bounds().Dx())), float32(max(1, opts.Base.Bounds().Dy()))
		rx := imgRect.X + (b.X/bw)*imgRect.W
		ry := imgRect.Y + (b.Y/bh)*imgRect.H
		rw := (b.W / bw) * imgRect.W
		rh := (b.H / bh) * imgRect.H
		return gfx.Rect{X: rx - padDIP, Y: ry - padDIP, W: rw + padDIP*2, H: rh + padDIP*2}
	}

	gizmoTolsInBase := func() (float32, float32) {
		bw := float32(max(1, opts.Base.Bounds().Dx()))
		invZoom := bw / max(1, imgRect.W)
		return 8.5 * invZoom, 6.5 * invZoom
	}

	computeHotGizmo := func(x, y float32) GizmoPart {
		if imgRect.Empty() {
			return GizmoNone
		}
		pt := toCanvasUnclamped(x, y)
		cTol, bTol := gizmoTolsInBase()
		if typing && draft != nil {
			box := ItemGizmoBounds(draft)
			padD := float32(1.5)
			if draft.TextBg {
				padD = 3.0
			}
			if HitTestGizmoDeleteDIP(toDIPBox(box, padD), 1.0, imgRect.Y, x, y) {
				return GizmoDelete
			}
			return HitTestGizmo(box, pt.X, pt.Y, cTol, bTol)
		}
		if !drawing {
			if sel := doc.Selected(); sel != nil {
				box := ItemGizmoBounds(sel)
				if HitTestGizmoDeleteDIP(toDIPBox(box, 4.0), 1.0, imgRect.Y, x, y) {
					return GizmoDelete
				}
				return HitTestGizmo(box, pt.X, pt.Y, cTol, bTol)
			}
		}
		return GizmoNone
	}

	layout := func(w, h float32) {
		tb.Layout(w, win != nil && win.Maximized())
		btnUndo.Disabled = !doc.CanUndo()
		btnRedo.Disabled = !doc.CanRedo()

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

		rx := w - 12 - 3*30 - 2*32 - 10
		if rx > x+102 {
			btnShape.Bounds = gfx.Rect{X: rx, Y: y, W: 30, H: 30}
			btnFill.Bounds = gfx.Rect{X: rx + 32, Y: y, W: 30, H: 30}
			btnWSmall.Bounds = gfx.Rect{X: rx + 68, Y: y + 2, W: 28, H: 26}
			btnWMed.Bounds = gfx.Rect{X: rx + 98, Y: y + 2, W: 28, H: 26}
			btnWLarge.Bounds = gfx.Rect{X: rx + 128, Y: y + 2, W: 28, H: 26}
		} else {
			for _, sb := range styleBtns {
				sb.Bounds = gfx.Rect{}
			}
		}

		if activeTool == ToolWatermark {
			wmX := x + 104
			wmW := min(240, max(120, rx-wmX-10))
			wmEd.SetBounds(gfx.Rect{X: wmX, Y: y + 1, W: wmW, H: 28})
		} else {
			wmEd.SetBounds(gfx.Rect{})
		}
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
		Backdrop:     th.HostBackdrop,
		Dark:         th.Dark,
		Round:        host.RoundDefault,
		OnHitTest:    func(x, y float32) host.HitResult { return tb.HitTest(x, y) },
		OnDestroy: func() {
			activeEditors.Add(-1)
			saveNormalSize()
			com.Release(&bmp)
		},
		OnEvent: func(ev host.Event) {
			curTh := theme.Current()
			now := time.Now()

			switch ev.Kind {
			case host.EventResize:
				saveNormalSize()
			case host.EventChar:
				if typing && draft != nil && ev.Rune >= 0x20 {
					textEdit.InsertChar(ev.Rune)
					syncTextDraft()
					return
				}
			case host.EventIMECommit:
				if typing && draft != nil {
					textEdit.CommitIME(ev.Text)
					syncTextDraft()
					return
				}
			case host.EventIMEUpdate:
				if typing && draft != nil {
					textEdit.UpdateIME(ev.Text, ev.CursorPos)
					syncTextDraft()
					return
				}
			case host.EventIMEEnd:
				if typing && draft != nil {
					textEdit.ClearIME()
					syncTextDraft()
					return
				}
			case host.EventKeyDown:
				if typing && draft != nil {
					switch ev.VK {
					case 0x1B:
						commitText()
						win.Invalidate()
					case 0x0D:
						if ev.Mods.Shift {
							textEdit.InsertNewline()
							syncTextDraft()
						} else {
							commitText()
							win.Invalidate()
						}
					case 0x08:
						if textEdit.Backspace() {
							syncTextDraft()
						}
					case 0x2E:
						if textEdit.Delete() {
							syncTextDraft()
						}
					case 0x25:
						textEdit.MoveLeft()
						win.Invalidate()
					case 0x27:
						textEdit.MoveRight()
						win.Invalidate()
					case 0x24:
						textEdit.MoveHome()
						win.Invalidate()
					case 0x23:
						textEdit.MoveEnd()
						win.Invalidate()
					case 'V':
						if ev.Mods.Ctrl {
							if txt, err := winclip.Text(context.Background()); err == nil && txt != "" {
								textEdit.Paste(txt)
								syncTextDraft()
							}
						}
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
				if ev.VK == 0x2E || ev.VK == 0x08 { // Delete / Backspace
					if doc.DeleteSelected() {
						bmpDirty = true
						win.Invalidate()
						return
					}
				}
				if ev.VK == 0x1B {
					if doc.SelectedID != 0 {
						doc.SelectedID = 0
						win.Invalidate()
						return
					}
					closeWin()
					return
				}
				if !ev.Mods.Ctrl && !ev.Mods.Alt {
					switch ev.VK {
					case '1':
						selectToolByKind(ToolGeometry)
						return
					case '2':
						selectToolByKind(ToolArrow)
						return
					case '3':
						selectToolByKind(ToolBrokenLine)
						return
					case '4':
						selectToolByKind(ToolSerial)
						return
					case '5':
						selectToolByKind(ToolPencil)
						return
					case '6':
						selectToolByKind(ToolHighlighter)
						return
					case '7':
						selectToolByKind(ToolMosaic)
						return
					case '8':
						selectToolByKind(ToolText)
						return
					case '9':
						selectToolByKind(ToolEraser)
						return
					case '0':
						selectToolByKind(ToolSpotlight)
						return
					}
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
				if activeTool == ToolText || (doc.Selected() != nil && doc.Selected().Tool == ToolText) {
					fontSize = max(10, min(96, fontSize+step*2))
					if draft != nil && draft.Tool == ToolText {
						draft.FontSize = fontSize
						SyncTextItemBounds(draft)
						bmpDirty = true
					}
					if sel := doc.Selected(); sel != nil && sel.Tool == ToolText {
						sel.FontSize = fontSize
						SyncTextItemBounds(sel)
						bmpDirty = true
					}
					win.Invalidate()
				} else {
					setStroke(max(1, min(32, strokeW+step)))
				}
				return
			}

			if ev.Kind == host.EventMouseDoubleClick && ev.Button == host.ButtonLeft {
				if pt, ok := toCanvasPt(ev.X, ev.Y); ok {
					if hit := doc.HitTestText(pt.X, pt.Y); hit != nil {
						activeTool = ToolText
						for j, ob := range toolBtns {
							ob.Active = toolSpecs[j].tool == activeTool
						}
						startTextEdit(hit)
						return
					}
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
			if activeTool == ToolWatermark {
				if c, d := wmEd.HandleEvent(win, ev, curTh); c || d {
					if d {
						win.Invalidate()
					}
					if c {
						return
					}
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
			if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonRight {
				if typing {
					commitText()
					win.Invalidate()
					return
				}
				if !drawing {
					if pt, ok := toCanvasPt(ev.X, ev.Y); ok {
						if hit := doc.HitTest(pt.X, pt.Y, ToolNone, HighlighterLine, true, true); hit != nil {
							doc.SelectedID = hit.ID
							doc.SaveUndo()
							rMovingItem = true
							moveLastPt = pt
							win.SetCapture()
							win.Invalidate()
							return
						}
					}
				}
				if doc.SelectedID != 0 {
					doc.SelectedID = 0
					win.Invalidate()
					return
				}
				if activeTool == ToolSerial && serialNext > 1 {
					serialNext = 1
					win.Invalidate()
					return
				}
				if activeTool != ToolNone {
					selectToolByKind(activeTool)
					return
				}
			}
			if ev.Kind == host.EventMouseUp && ev.Button == host.ButtonRight && rMovingItem {
				rMovingItem = false
				win.ReleaseCapture()
				bmpDirty = true
				win.Invalidate()
				return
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
						if typing && draft != nil {
							draft.Color = sw
							bmpDirty = true
						} else if sel := doc.Selected(); sel != nil {
							sel.Color = sw
							bmpDirty = true
						}
						win.Invalidate()
						return
					}
					sx += 25
				}

				// 1. Check 4-corner gizmo / active text box drag!
				if !imgRect.Empty() {
					pt := toCanvasUnclamped(ev.X, ev.Y)
					cTol, bTol := gizmoTolsInBase()
					if typing && draft != nil {
						box := ItemGizmoBounds(draft)
						padD := float32(1.5)
						if draft.TextBg {
							padD = 3.0
						}
						if HitTestGizmoDeleteDIP(toDIPBox(box, padD), 1.0, imgRect.Y, ev.X, ev.Y) {
							id := draft.ID
							typing = false
							draft = nil
							textEdit.SetText("")
							win.SetIMEEnabled(false)
							doc.Delete(id)
							hotGizmo = GizmoNone
							bmpDirty = true
							win.Invalidate()
							return
						}
						part := HitTestGizmo(box, pt.X, pt.Y, cTol, bTol)
						if part.IsCorner() {
							doc.SaveUndo()
							resizingPart = part
							resizeOrigItem = draft.Clone()
							resizeOrigBox = box
							win.SetCapture()
							win.Invalidate()
							return
						}
						if part == GizmoBorder || part == GizmoInside {
							textPressInBox = true
							textDragBox = part == GizmoBorder || (len(textEdit.Runes) == 0 && textEdit.IMEComp == "") || ev.Mods.Alt
							if textDragBox {
								doc.SaveUndo()
							}
							pressPt = pt
							moveLastPt = pt
							win.SetCapture()
							win.Invalidate()
							return
						}
						commitText()
					} else if !drawing {
						if sel := doc.Selected(); sel != nil {
							box := ItemGizmoBounds(sel)
							if HitTestGizmoDeleteDIP(toDIPBox(box, 4.0), 1.0, imgRect.Y, ev.X, ev.Y) {
								doc.DeleteSelected()
								hotGizmo = GizmoNone
								bmpDirty = true
								win.Invalidate()
								return
							}
							part := HitTestGizmo(box, pt.X, pt.Y, cTol, bTol)
							if part.IsCorner() {
								doc.SaveUndo()
								resizingPart = part
								resizeOrigItem = sel.Clone()
								resizeOrigBox = box
								win.SetCapture()
								win.Invalidate()
								return
							}
						}
					}
				}

				if activeTool == ToolWatermark {
					wmEd.Focus(win, true, curTh.ReducedMotion)
					win.Invalidate()
					return
				}
				if stripMode {
					if pt, ok := toCanvasPt(ev.X, ev.Y); ok {
						stripDragging = true
						stripStartPt = pt
						stripVertical = ev.Mods.Shift
						if stripVertical {
							stripStartPx, stripEndPx = pt.X, pt.X
						} else {
							stripStartPx, stripEndPx = pt.Y, pt.Y
						}
						win.SetCapture()
						win.Invalidate()
						return
					}
				}
				if pt, ok := toCanvasPt(ev.X, ev.Y); ok {
					// 2. HitTest existing annotation for select & drag-move!
					if hit := doc.HitTest(pt.X, pt.Y, activeTool, HighlighterLine, activeTool == ToolAutoMosaic, false); hit != nil {
						if ev.Mods.Shift && hit.Tool == ToolSerial {
							arr := &Item{
								Tool: ToolArrow, Color: hit.Color, Opacity: 1,
								Start: hit.Start, End: pt, StrokeWidth: strokeW,
								ArrowShape: ArrowSolid, ArrowOutline: true, RoundJoin: true, RoundCap: true,
							}
							doc.Add(arr)
							draft = arr
							drawing = true
							win.SetCapture()
							bmpDirty = true
							win.Invalidate()
							return
						}
						if ev.Mods.Alt {
							if dup := doc.DuplicateAltDrag(hit.ID, 12, 12); dup != nil {
								doc.SelectedID = dup.ID
								movingItem = true
								moveLastPt = pt
								win.SetCapture()
								bmpDirty = true
								win.Invalidate()
								return
							}
						}
						wasSelected = (doc.SelectedID == hit.ID)
						pressPt = pt
						doc.SelectedID = hit.ID
						doc.SaveUndo()
						movingItem = true
						moveLastPt = pt
						win.SetCapture()
						win.Invalidate()
						return
					}
					hadSel := doc.SelectedID != 0
					doc.SelectedID = 0
					if activeTool == ToolNone {
						win.Invalidate()
						return
					}
					if activeTool == ToolText {
						if hadSel {
							win.Invalidate()
							return
						}
						tw, tht := MeasureTextBounds("", fontSize, false, false, 4)
						it := &Item{
							Tool: ToolText, Color: toolColor, Opacity: 1,
							Rect:     RectF{X: pt.X, Y: pt.Y, W: tw, H: tht},
							FontName: "Microsoft YaHei UI", FontSize: fontSize, Wrap: WrapWordOrAnywhere,
						}
						doc.Add(it)
						startTextEdit(it)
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
						ArrowShape: ArrowSolid, ArrowOutline: activeTool == ToolArrow, RoundJoin: true, RoundCap: true, SmoothStroke: true,
						HighlighterMode: HighlighterLine, Blend: BlendMultiply,
						SerialFormat: SerialArabic, SerialStyle: SerialSolidCircle, SerialNumber: serialNext, SerialSize: 28,
						MosaicMode: MosaicPixelate, MosaicBrush: activeTool != ToolAutoMosaic, MosaicStrength: 16,
						EraserBrush: true, MagShape: ShapeEllipse, MagZoom: 2.0, LensCenter: pt, MagEraseMarks: true, MagAntiAlias: true,
					}
					switch activeTool {
					case ToolPencil, ToolMosaic, ToolEraser, ToolHighlighter:
						if activeTool == ToolPencil {
							if prev := TryContinueStroke(doc, pt, 16, col); prev != nil {
								prev.Points = append(prev.Points, pt)
								draft = prev
								drawing = true
								win.SetCapture()
								bmpDirty = true
								win.Invalidate()
								return
							}
						}
						it.Points = []Pt{pt}
						if activeTool == ToolEraser {
							it.StrokeWidth = max(14, strokeW*3)
						} else if activeTool == ToolHighlighter {
							it.StrokeWidth = max(16, strokeW*4)
						} else if activeTool == ToolMosaic {
							it.StrokeWidth = max(12, strokeW*3)
							if ev.Mods.Shift {
								it.MosaicMode = MosaicInpaint
							}
						}
					case ToolArrow:
						if snapped, tid, anc, ok := SnapArrowEndpoint(doc, pt, 0, 14); ok {
							it.Start = snapped
							it.End = snapped
							it.StartBindID = tid
							it.StartBindAnchor = anc
						}
					case ToolBrokenLine:
						it.Points = []Pt{pt, pt}
						it.SmoothStroke = false
					case ToolAutoMosaic:
						it.Tool = ToolMosaic
						it.MosaicBrush = false
						if ev.Mods.Shift {
							it.MosaicMode = MosaicInpaint
						}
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

			if ev.Kind == host.EventMouseMove {
				pt := toCanvasUnclamped(ev.X, ev.Y)
				hoverCanvasPt, hoverInCanvas = toCanvasPt(ev.X, ev.Y)
				if stripDragging {
					stripVertical = ev.Mods.Shift
					if stripVertical {
						stripStartPx, stripEndPx = stripStartPt.X, pt.X
					} else {
						stripStartPx, stripEndPx = stripStartPt.Y, pt.Y
					}
					win.Invalidate()
					return
				}
				if rMovingItem {
					if sel := doc.Selected(); sel != nil {
						sel.Translate(pt.X-moveLastPt.X, pt.Y-moveLastPt.Y)
						SyncBoundArrows(doc, sel.ID)
						moveLastPt = pt
						bmpDirty = true
						win.Invalidate()
					}
					return
				}
				if resizingPart.IsCorner() && resizeOrigItem != nil {
					var target *Item
					if typing && draft != nil {
						target = draft
					} else {
						target = doc.Selected()
					}
					if target != nil {
						ScaleItemFromCorner(resizeOrigItem, target, resizingPart, resizeOrigBox, pt)
						if target.Tool == ToolText {
							fontSize = target.FontSize
						}
						bmpDirty = true
						win.Invalidate()
					}
					return
				}
				if textPressInBox && typing && draft != nil {
					if !textDragBox && math.Hypot(float64(pt.X-pressPt.X), float64(pt.Y-pressPt.Y)) >= 3.0 {
						doc.SaveUndo()
						textDragBox = true
					}
					if textDragBox {
						draft.Translate(pt.X-moveLastPt.X, pt.Y-moveLastPt.Y)
						moveLastPt = pt
						bmpDirty = true
						win.Invalidate()
					}
					return
				}
				if movingItem {
					if sel := doc.Selected(); sel != nil {
						sel.Translate(pt.X-moveLastPt.X, pt.Y-moveLastPt.Y)
						SyncBoundArrows(doc, sel.ID)
						moveLastPt = pt
						bmpDirty = true
						win.Invalidate()
					}
					return
				}
				if drawing && draft != nil {
					switch draft.Tool {
					case ToolPencil, ToolEraser, ToolHighlighter:
						if draft.Tool == ToolPencil && ev.Mods.Shift && len(draft.Points) >= 1 {
							if len(draft.Points) == 1 {
								draft.Points = append(draft.Points, pt)
							} else {
								draft.Points[len(draft.Points)-1] = pt
							}
						} else {
							draft.Points = append(draft.Points, pt)
						}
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
						if snapped, tid, anc, ok := SnapArrowEndpoint(doc, pt, draft.ID, 14); ok {
							draft.End = snapped
							draft.EndBindID = tid
							draft.EndBindAnchor = anc
						} else {
							draft.End = pt
							draft.EndBindID = 0
						}
					case ToolMagnifier:
						draft.Rect = RectF{X: draft.Start.X, Y: draft.Start.Y, W: pt.X - draft.Start.X, H: pt.Y - draft.Start.Y}
						r := draft.Rect.Normalized()
						draft.LensCenter = Pt{X: r.X + r.W*0.5, Y: r.Y + r.H*0.5}
					case ToolSerial:
						if math.Hypot(float64(pt.X-draft.Start.X), float64(pt.Y-draft.Start.Y)) > 16 {
							draft.HasArrow = true
							draft.ArrowTip = pt
						}
					default:
						draft.Rect = RectF{X: draft.Start.X, Y: draft.Start.Y, W: pt.X - draft.Start.X, H: pt.Y - draft.Start.Y}
					}
					bmpDirty = true
					win.Invalidate()
					return
				}

				newHot := computeHotGizmo(ev.X, ev.Y)
				if newHot != hotGizmo {
					hotGizmo = newHot
					win.Invalidate()
				}
				if hovTip == "" {
					switch newHot {
					case GizmoDelete:
						win.SetCursor(host.CursorHand)
					case GizmoNW, GizmoSE:
						win.SetCursor(host.CursorSizeNWSE)
					case GizmoNE, GizmoSW:
						win.SetCursor(host.CursorSizeNESW)
					case GizmoBorder:
						win.SetCursor(host.CursorSizeAll)
					case GizmoInside:
						if typing && draft != nil && (len(textEdit.Runes) > 0 || textEdit.IMEComp != "") && !ev.Mods.Alt {
							win.SetCursor(host.CursorIBeam)
						} else {
							win.SetCursor(host.CursorSizeAll)
						}
					default:
						if imgRect.Contains(ev.X, ev.Y) {
							if hit := doc.HitTest(pt.X, pt.Y, activeTool, HighlighterLine, activeTool == ToolAutoMosaic, false); hit != nil {
								win.SetCursor(host.CursorSizeAll)
							} else if activeTool == ToolText {
								win.SetCursor(host.CursorIBeam)
							} else if activeTool != ToolNone {
								win.SetCursor(host.CursorCross)
							} else {
								win.SetCursor(host.CursorArrow)
							}
						} else {
							win.SetCursor(host.CursorArrow)
						}
					}
				}
			}

			if ev.Kind == host.EventMouseUp && ev.Button == host.ButtonLeft {
				pt := toCanvasUnclamped(ev.X, ev.Y)
				if stripDragging {
					stripDragging = false
					win.ReleaseCapture()
					s0 := int(math.Round(float64(min(stripStartPx, stripEndPx))))
					s1 := int(math.Round(float64(max(stripStartPx, stripEndPx))))
					if s1-s0 >= 2 {
						cropped := StripCropNRGBA(opts.Base, stripVertical, s0, s1)
						if cropped != nil {
							baseUndo = append(baseUndo, baseDocSnap{base: opts.Base, doc: doc.Clone(), docDepth: doc.UndoLen()})
							baseRedo = nil
							opts.Base = cropped
							doc.ApplyStripCrop(stripVertical, s0, s1)
							com.Release(&bmp)
							bmpDirty = true
						}
					}
					win.Invalidate()
					return
				}
				if resizingPart != GizmoNone {
					resizingPart = GizmoNone
					resizeOrigItem = nil
					win.ReleaseCapture()
					bmpDirty = true
					win.Invalidate()
					return
				}
				if textPressInBox {
					textPressInBox = false
					textDragBox = false
					win.ReleaseCapture()
					bmpDirty = true
					win.Invalidate()
					return
				}
				if movingItem {
					moved := math.Hypot(float64(pt.X-pressPt.X), float64(pt.Y-pressPt.Y))
					wasSel := wasSelected
					movingItem = false
					wasSelected = false
					win.ReleaseCapture()
					if wasSel && moved < 3.0 {
						if sel := doc.Selected(); sel != nil && sel.Tool == ToolText {
							startTextEdit(sel)
							return
						}
					}
					bmpDirty = true
					win.Invalidate()
					return
				}
				if drawing {
					finished := draft
					drawing = false
					draft = nil
					doc.SelectedID = 0
					win.ReleaseCapture()
					if finished != nil && finished.Tool == ToolSerial && finished.HasArrow {
						tw, tht := MeasureTextBounds("", fontSize, false, false, 4)
						capIt := &Item{
							Tool: ToolText, Color: finished.Color, Opacity: 1,
							Rect: RectF{X: finished.ArrowTip.X + 4, Y: finished.ArrowTip.Y - tht*0.5, W: tw, H: tht},
							FontName: "Microsoft YaHei UI", FontSize: fontSize, Wrap: WrapWordOrAnywhere,
						}
						doc.Add(capIt)
						bmpDirty = true
						startTextEdit(capIt)
						return
					}
					bmpDirty = true
					win.Invalidate()
				}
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
			c.StrokeRoundedRect(stage, 8, pal.Stroke, 1)

			if bmpDirty && win.Surface() != nil {
				compBuf = CompositeInto(compBuf, opts.Base, doc, RenderOptions{IncludeWatermark: true, Now: now})
				if compBuf != nil {
					_ = win.Surface().UpdateBitmapFromNRGBA(&bmp, compBuf.Bounds().Dx(), compBuf.Bounds().Dy(), compBuf.Stride, compBuf.Pix)
				}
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
					padD := float32(1.5)
					if draft.TextBg {
						padD = 3.0
					}
					boxR := toDIPBox(ItemGizmoBounds(draft), padD)
					caretOn := (now.UnixMilli()/520)%2 == 0
					cx, cy, lh := DrawInlineTextEditorOverlay(c, draft, boxR, 1.0, &textEdit, caretOn, hotGizmo)
					win.SetIMECaretDIP(cx, cy, max(16, lh))
					anim = true
				} else if sel := doc.Selected(); sel != nil && !drawing {
					boxR := toDIPBox(ItemGizmoBounds(sel), 4.0)
					DrawSelectionGizmo(c, boxR, 1.0, hotGizmo, sel.Tool == ToolText)
				}
				if activeTool == ToolSerial && hoverInCanvas && !drawing && !typing {
					cx := imgRect.X + hoverCanvasPt.X*zoom
					cy := imgRect.Y + hoverCanvasPt.Y*zoom
					r := max(float32(10), 14*zoom)
					c.FillCircle(cx, cy, r, gfx.RGBA(toolColor.R, toolColor.G, toolColor.B, 0.52))
					c.StrokeCircle(cx, cy, r, gfx.RGBA(255, 255, 255, 0.72), 1.5)
					c.DrawText(fmt.Sprintf("%d", max(1, serialNext)), gfx.Rect{X: cx - r, Y: cy - r, W: r * 2, H: r * 2},
						gfx.TextStyle{Family: curTh.FontSans, Size: max(10, r*0.95), Weight: theme.LabelWeight, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Tabular: true},
						gfx.RGBA(255, 255, 255, 0.88))
				}
				if stripDragging {
					a0 := min(stripStartPx, stripEndPx)
					a1 := max(stripStartPx, stripEndPx)
					delPx := int(math.Round(float64(a1 - a0)))
					var bandR gfx.Rect
					if stripVertical {
						bandR = gfx.Rect{X: imgRect.X + a0*zoom, Y: imgRect.Y, W: max(2, (a1-a0)*zoom), H: imgRect.H}
					} else {
						bandR = gfx.Rect{X: imgRect.X, Y: imgRect.Y + a0*zoom, W: imgRect.W, H: max(2, (a1-a0)*zoom)}
					}
					c.FillRect(bandR, pal.Danger.WithAlpha(0.32))
					c.StrokeRect(bandR, pal.Danger, 1.5)
					badge := gfx.Rect{X: bandR.X + (bandR.W-92)*0.5, Y: bandR.Y + (bandR.H-22)*0.5, W: 92, H: 22}
					c.FillRoundedRect(badge, 5, pal.Danger)
					c.DrawText(i18n.Trf("删除 %d px", delPx), badge,
						gfx.TextStyle{Family: curTh.FontSans, Size: 11.5, Weight: theme.LabelWeight, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Tabular: true},
						pal.OnDanger)
				}
				c.PopClip()
			}

			for _, b := range append(append([]*widget.Button(nil), toolBtns...), append(styleBtns, actionBtns...)...) {
				if b.Draw(c, curTh, now) {
					anim = true
				}
			}
			if activeTool == ToolWatermark {
				if wmEd.Draw(c, curTh, now) {
					anim = true
				}
			}

			swatches := DefaultCommonPalette()
			curCol := toolColor
			if activeTool == ToolHighlighter {
				swatches = DefaultHighlighterPalette()
				curCol = hlColor
			} else if sel := doc.Selected(); sel != nil {
				curCol = sel.Color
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
			c.DrawText(i18n.Trf("%.0f%%  (Ctrl+滚轮缩放 · 滚轮调字号/粗细 · 双击文字重编辑)", zoom*100), gfx.Rect{X: sx + 8, Y: sy - 3, W: max(40, btnDocOCR.Bounds.X-sx-16), H: 26},
				gfx.TextStyle{Family: curTh.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter, Ellipsis: true, Tabular: true}, pal.Ink3)

			if tip.Draw(c, curTh, now) {
				anim = true
			}
			return anim
		},
	})
	if err != nil {
		return nil, err
	}
	win.SetIMEEnabled(false)
	tip.OnWake = func() {
		if win != nil && !win.Closed() {
			win.Invalidate()
		}
	}
	activeEditors.Add(1)
	win.FadeShow(true, th.ReducedMotion)
	return win, nil
}
