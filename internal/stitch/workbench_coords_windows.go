//go:build windows

package stitch

import (
	"fmt"
	"image"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/winclip"
)

// wbModeCoords is the workbench mode that measures canvas pixels: the hovered point,
// a right-click cross, a dragged box, and a point or box typed in.
const wbModeCoords = 3

// coordState holds the coordinate mode's marks, all in canvas pixels.
type coordState struct {
	xyEd   *text.Editor
	xywhEd *text.Editor

	hasHover bool
	hover    BBoxPt
	hoverX   float32 // pointer position in DIP, for the readout beside it
	hoverY   float32
	hasCross bool
	cross    BBoxPt
	hasInput bool
	input    BBox
	hasSel   bool
	sel      BBox
	dragging bool
	dragA    BBoxPt
	dragB    BBoxPt

	info string
	err  string
}

// coordMap maps between the canvas preview (DIP) and canvas pixels.
type coordMap struct {
	rect  gfx.Rect
	scale float32
	w, h  int
}

func (m coordMap) valid() bool {
	return m.w > 0 && m.h > 0 && m.scale > 0 && !m.rect.Empty()
}

// toPx is the pixel under (x, y), if it lies on the canvas.
func (m coordMap) toPx(x, y float32) (BBoxPt, bool) {
	if !m.valid() || x < m.rect.X || y < m.rect.Y || x >= m.rect.Right() || y >= m.rect.Bottom() {
		return BBoxPt{}, false
	}
	px := max(0, min(m.w-1, int((x-m.rect.X)/m.scale)))
	py := max(0, min(m.h-1, int((y-m.rect.Y)/m.scale)))
	return BBoxPt{X: px, Y: py}, true
}

// clampPx is the canvas pixel nearest to (x, y), for drags that leave the canvas.
func (m coordMap) clampPx(x, y float32) (BBoxPt, bool) {
	if !m.valid() {
		return BBoxPt{}, false
	}
	const eps = 0.01
	return m.toPx(max(m.rect.X, min(m.rect.Right()-eps, x)), max(m.rect.Y, min(m.rect.Bottom()-eps, y)))
}

// ptToView is the DIP centre of pixel p.
func (m coordMap) ptToView(p BBoxPt) (float32, float32) {
	return m.rect.X + (float32(p.X)+0.5)*m.scale, m.rect.Y + (float32(p.Y)+0.5)*m.scale
}

// boxToView is box b in DIP, at least one DIP wide and tall.
func (m coordMap) boxToView(b BBox) gfx.Rect {
	x0 := m.rect.X + float32(b.X)*m.scale
	y0 := m.rect.Y + float32(b.Y)*m.scale
	return gfx.Rect{X: x0, Y: y0, W: max(1, float32(b.W)*m.scale), H: max(1, float32(b.H)*m.scale)}
}

func (v *WorkbenchView) coordMap() coordMap {
	caps := v.doc.Capabilities()
	return coordMap{rect: v.previewRect, scale: v.previewScale, w: caps.Width, h: caps.Height}
}

func (v *WorkbenchView) initCoords() {
	v.co.xyEd = text.New(text.Config{
		Placeholder: "x, y",
		Monospace:   true,
		ClearButton: true,
		OnSubmit:    func(string) { v.coordMarkCross() },
	})
	v.co.xywhEd = text.New(text.Config{
		Placeholder: "x, y, w, h",
		Monospace:   true,
		ClearButton: true,
		OnSubmit:    func(string) { v.coordMarkBox() },
	})
}

func (v *WorkbenchView) coordEditors() []*text.Editor {
	return []*text.Editor{v.co.xyEd, v.co.xywhEd}
}

// BlurInputs takes the keyboard away from the workbench's text inputs, e.g. when it hides.
func (v *WorkbenchView) BlurInputs(win *host.Window) {
	v.blurCoordEditors(win)
	if v.wmEd.Focused() {
		v.wmEd.Focus(win, false, true)
	}
}

// blurCoordEditors takes the keyboard away from the coordinate inputs.
func (v *WorkbenchView) blurCoordEditors(win *host.Window) {
	for _, ed := range v.coordEditors() {
		if ed.Focused() {
			ed.Focus(win, false, true)
		}
	}
}

// OpenCoords switches to coordinate mode. A non-nil img replaces what is on the canvas, as
// one undoable step, so the coordinates measure exactly that image.
func (v *WorkbenchView) OpenCoords(img *image.NRGBA, name string) {
	if img != nil && !img.Bounds().Empty() {
		v.commitTextEdit()
		v.finishPolyline()
		v.cropMode, v.cropDragging, v.cropHasBox = false, false, false
		v.doc.mu.Lock()
		had := len(v.doc.Items) > 0
		v.doc.mu.Unlock()
		if had {
			v.doc.ReplaceAll(img, name, "")
			if v.hasAnnotations() {
				v.annotDoc.ClearAllUndoable()
				v.serialNext = 1
				v.pushHistory(wbUndoCropBoth)
				v.markAnnotDirty()
			} else {
				v.pushHistory(wbUndoStitch)
			}
			if v.opts.OnToast != nil {
				v.opts.OnToast(i18n.Tr("已替换工作台中的图片，Ctrl+Z 可恢复"))
			}
		} else {
			v.doc.AddImage(img, name, "")
			v.pushHistory(wbUndoStitch)
		}
		v.layerScroll = 0
		v.markDirty()
		v.clearCoordMarks()
		v.co.xyEd.SetText("")
		v.co.xywhEd.SetText("")
	}
	v.SetMode(wbModeCoords)
}

func (v *WorkbenchView) clearCoordMarks() {
	co := &v.co
	co.hasCross, co.hasInput, co.hasSel, co.dragging = false, false, false, false
	co.info, co.err = "", ""
	if v.invalidate != nil {
		v.invalidate()
	}
}

func (v *WorkbenchView) coordFail(err string) {
	v.co.err = err
	if v.invalidate != nil {
		v.invalidate()
	}
}

func (v *WorkbenchView) coordReady() (coordMap, bool) {
	caps := v.doc.Capabilities()
	if caps.Width <= 0 || caps.Height <= 0 {
		v.coordFail(i18n.Tr("请先导入、粘贴或拖入一张图片"))
		return coordMap{}, false
	}
	return coordMap{rect: v.previewRect, scale: v.previewScale, w: caps.Width, h: caps.Height}, true
}

func (v *WorkbenchView) coordMarkCross() {
	m, ok := v.coordReady()
	if !ok {
		return
	}
	vals, err := ParseCommaInts(v.co.xyEd.Text(), "XY", 2)
	if err != nil {
		v.coordFail(err.Error())
		return
	}
	x, y := vals[0], vals[1]
	if x < 0 || x >= m.w || y < 0 || y >= m.h {
		v.coordFail(i18n.Trf("十字坐标超出图片范围 (允许 x=0~%d, y=0~%d)", m.w-1, m.h-1))
		return
	}
	v.co.err = ""
	v.co.hasCross, v.co.cross = true, BBoxPt{X: x, Y: y}
	v.co.info = i18n.Trf("十字: x=%d, y=%d", x, y)
	if v.invalidate != nil {
		v.invalidate()
	}
}

func (v *WorkbenchView) coordMarkBox() {
	m, ok := v.coordReady()
	if !ok {
		return
	}
	vals, err := ParseCommaInts(v.co.xywhEd.Text(), "XYWH", 4)
	if err != nil {
		v.coordFail(err.Error())
		return
	}
	b := BBox{X: vals[0], Y: vals[1], W: vals[2], H: vals[3]}
	if b.W <= 0 || b.H <= 0 {
		v.coordFail(i18n.Tr("红框的 W 和 H 必须大于 0"))
		return
	}
	if b.X < 0 || b.Y < 0 || b.X+b.W > m.w || b.Y+b.H > m.h {
		v.coordFail(i18n.Trf("红框超出图片范围 (尺寸 %d×%d，输入 x=%d, y=%d, w=%d, h=%d)", m.w, m.h, b.X, b.Y, b.W, b.H))
		return
	}
	v.co.hasInput, v.co.input = true, b
	v.setCoordInfo(&b, i18n.Tr("输入红框"))
	if v.invalidate != nil {
		v.invalidate()
	}
}

func (v *WorkbenchView) setCoordInfo(b *BBox, prefix string) {
	v.co.err = ""
	v.co.info = fmt.Sprintf("%s: x=%d, y=%d, w=%d, h=%d", prefix, b.X, b.Y, b.W, b.H)
}

// coordBox is the box the copy buttons copy: the dragged one, else the typed one.
func (v *WorkbenchView) coordBox() (BBox, bool) {
	if v.co.hasSel {
		return v.co.sel, true
	}
	if v.co.hasInput {
		return v.co.input, true
	}
	if vals, err := ParseCommaInts(v.co.xywhEd.Text(), "XYWH", 4); err == nil {
		return BBox{X: vals[0], Y: vals[1], W: vals[2], H: vals[3]}, true
	}
	return BBox{}, false
}

func (v *WorkbenchView) coordCopy(tag, txt string) {
	if txt == "" {
		return
	}
	v.co.err = ""
	v.co.info = i18n.Trf("已复制 %s: %s", tag, txt)
	toast := v.opts.OnToast
	winclip.SetTextAsync(txt, winclip.WriteOptions{}, func(err error) {
		if err != nil && toast != nil {
			toast(i18n.Tr("复制失败: ") + err.Error())
		}
	})
	if v.invalidate != nil {
		v.invalidate()
	}
}

// invokeCoordsHit runs a coordinate-mode button; it reports false for other buttons.
func (v *WorkbenchView) invokeCoordsHit(h uiHit) bool {
	switch h.id {
	case "co_mark_pt":
		v.coordMarkCross()
	case "co_mark_box":
		v.coordMarkBox()
	case "co_clear":
		v.clearCoordMarks()
	case "co_copy_xy":
		var txt string
		if v.co.hasCross {
			txt = fmt.Sprintf("%d, %d", v.co.cross.X, v.co.cross.Y)
		} else if vals, err := ParseCommaInts(v.co.xyEd.Text(), "XY", 2); err == nil {
			txt = fmt.Sprintf("%d, %d", vals[0], vals[1])
		} else if v.co.hasHover {
			txt = fmt.Sprintf("%d, %d", v.co.hover.X, v.co.hover.Y)
		}
		v.coordCopy("XY", txt)
	case "co_copy_xywh", "co_copy_xyxy":
		b, ok := v.coordBox()
		if !ok {
			return true
		}
		if h.id == "co_copy_xyxy" {
			v.coordCopy("XYXY", fmt.Sprintf("%d, %d, %d, %d", b.X, b.Y, b.X+b.W, b.Y+b.H))
		} else {
			v.coordCopy("XYWH", fmt.Sprintf("%d, %d, %d, %d", b.X, b.Y, b.W, b.H))
		}
	default:
		return false
	}
	return true
}

// handleCoordsEvent routes input in coordinate mode: the two inputs first, then the canvas,
// where the pointer reads out pixels, a left drag spans a box and a right click drops a cross.
func (v *WorkbenchView) handleCoordsEvent(win *host.Window, ev host.Event, th *theme.Theme, now time.Time) (consumed, dirty bool) {
	co := &v.co
	if ev.Kind == host.EventMouseDown {
		for _, ed := range v.coordEditors() {
			if ed.Focused() && !ed.Bounds().Contains(ev.X, ev.Y) {
				ed.Focus(win, false, th.ReducedMotion)
				dirty = true
			}
		}
	}
	for _, ed := range v.coordEditors() {
		if ed.Bounds().Empty() && !ed.Focused() {
			continue
		}
		c, d := ed.HandleEvent(win, ev, th)
		if ev.Kind == host.EventMouseMove {
			if tip, r, ok := ed.TrailingTip(); ok && r.Contains(ev.X, ev.Y) {
				v.tip.SetTarget(tip, r, now)
			}
		}
		if c {
			return true, true
		}
		dirty = dirty || d
	}

	m := v.coordMap()
	if !m.valid() {
		return false, dirty
	}
	switch ev.Kind {
	case host.EventMouseMove:
		co.hoverX, co.hoverY = ev.X, ev.Y
		if co.dragging {
			co.hasHover = false
			if p, ok := m.toPx(ev.X, ev.Y); ok {
				co.hasHover, co.hover = true, p
			}
			if p, ok := m.clampPx(ev.X, ev.Y); ok {
				co.dragB = p
				live := BBoxFromPoints(co.dragA, co.dragB)
				v.setCoordInfo(&live, i18n.Tr("当前拖拽"))
			}
			if win != nil {
				win.SetCursor(host.CursorCross)
			}
			return true, true
		}
		p, ok := m.toPx(ev.X, ev.Y)
		dirty = dirty || ok || co.hasHover // the readout follows the pointer
		co.hasHover, co.hover = ok, p
		if ok {
			if v.hot != "" {
				v.hot = ""
				v.tip.Dismiss()
			}
			if win != nil {
				win.SetCursor(host.CursorCross)
			}
			return true, true
		}
	case host.EventMouseLeave:
		if co.hasHover && !co.dragging {
			co.hasHover = false
			dirty = true
		}
	case host.EventMouseDown:
		p, ok := m.toPx(ev.X, ev.Y)
		if !ok {
			return false, dirty
		}
		switch ev.Button {
		case host.ButtonLeft:
			co.dragging, co.dragA, co.dragB, co.hasSel = true, p, p, false
			v.setCoordInfo(&BBox{X: p.X, Y: p.Y}, i18n.Tr("当前拖拽"))
			if win != nil {
				win.SetCapture()
				win.SetCursor(host.CursorCross)
			}
			return true, true
		case host.ButtonRight:
			co.hasCross, co.cross = true, p
			co.xyEd.SetText(fmt.Sprintf("%d, %d", p.X, p.Y))
			co.err = ""
			co.info = i18n.Trf("十字: x=%d, y=%d", p.X, p.Y)
			return true, true
		}
	case host.EventMouseUp:
		if ev.Button == host.ButtonLeft && co.dragging {
			end, ok := m.clampPx(ev.X, ev.Y)
			if !ok {
				end = co.dragB
			}
			co.sel, co.hasSel, co.dragging = BBoxFromPoints(co.dragA, end), true, false
			if win != nil {
				win.ReleaseCapture()
			}
			co.xywhEd.SetText(fmt.Sprintf("%d, %d, %d, %d", co.sel.X, co.sel.Y, co.sel.W, co.sel.H))
			v.setCoordInfo(&co.sel, i18n.Tr("拖拽结果"))
			return true, true
		}
	}
	return false, dirty
}

// drawCoordsOverlay draws the coordinate marks over the canvas preview, clipped to clip.
func (v *WorkbenchView) drawCoordsOverlay(c *gfx.Canvas, th *theme.Theme, clip gfx.Rect) {
	co := &v.co
	m := v.coordMap()
	if !m.valid() {
		return
	}
	dst := m.rect
	c.PushClip(clip)
	defer c.PopClip()
	if co.hasHover {
		cx, cy := m.ptToView(co.hover)
		col := gfx.RGBA(255, 64, 64, 0.85)
		c.Line(dst.X, cy, dst.Right(), cy, col, 1, false)
		c.Line(cx, dst.Y, cx, dst.Bottom(), col, 1, false)
	}
	if co.hasCross {
		cx, cy := m.ptToView(co.cross)
		col := gfx.RGBA(255, 211, 105, 1)
		const arm = float32(16)
		c.Line(cx-arm, cy, cx+arm, cy, col, 2, false)
		c.Line(cx, cy-arm, cx, cy+arm, col, 2, false)
	}
	if co.hasSel {
		c.StrokeRect(m.boxToView(co.sel), gfx.RGBA(80, 250, 123, 1), 2)
	}
	if co.hasInput {
		c.StrokeRect(m.boxToView(co.input), gfx.RGBA(255, 77, 79, 1), 2.5)
	}
	if co.dragging {
		c.StrokeRect(m.boxToView(BBoxFromPoints(co.dragA, co.dragB)), gfx.RGBA(0, 191, 255, 1), 2)
	}
	if co.hasHover {
		// The pixel under the pointer, in a small badge beside it.
		label := fmt.Sprintf("%d, %d", co.hover.X, co.hover.Y)
		if co.dragging {
			b := BBoxFromPoints(co.dragA, co.dragB)
			label = fmt.Sprintf("%d × %d", b.W, b.H)
		}
		st := gfx.TextStyle{Family: th.FontMono, Size: 11, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Tabular: true}
		w := float32(len(label))*6.8 + 14
		r := gfx.Rect{X: co.hoverX + 14, Y: co.hoverY + 16, W: w, H: 20}
		if r.Right() > clip.Right()-4 {
			r.X = co.hoverX - 14 - w
		}
		if r.Bottom() > clip.Bottom()-4 {
			r.Y = co.hoverY - 16 - r.H
		}
		c.FillRoundedRect(r, 4, gfx.RGBA(20, 22, 28, 0.86))
		c.DrawText(label, r, st, gfx.RGBA(255, 255, 255, 0.95))
	}
}

// renderCoordsInspector lays out coordinate mode's inspector from ry and returns where it ends.
func (v *WorkbenchView) renderCoordsInspector(
	c *gfx.Canvas, th *theme.Theme, now time.Time,
	rx, ry, rw float32, clip gfx.Rect,
	addInspBtn func(string, gfx.Rect, string, bool),
	secTitle func(txt string, y float32) float32,
) (float32, bool) {
	pal := th.Palette
	co := &v.co
	anim := false
	caps := v.doc.Capabilities()

	ry = secTitle(i18n.Tr("鼠标位置"), ry)
	readout := "—"
	if co.hasHover {
		readout = fmt.Sprintf("%d, %d", co.hover.X, co.hover.Y)
	}
	c.DrawText(readout, gfx.Rect{X: rx, Y: ry, W: rw, H: 24}, gfx.TextStyle{
		Family: th.FontMono, Size: 16, Weight: theme.LabelWeight, VAlign: gfx.VAlignCenter, Tabular: true, Ellipsis: true,
	}, pal.Accent)
	ry += 24
	size := i18n.Tr("尚未载入图片")
	if caps.Width > 0 && caps.Height > 0 {
		size = i18n.Trf("画布 %d × %d px", caps.Width, caps.Height)
	}
	c.DrawText(size, gfx.Rect{X: rx, Y: ry, W: rw, H: 18}, gfx.TextStyle{
		Family: th.FontSans, Size: 11, VAlign: gfx.VAlignCenter, Tabular: true, Ellipsis: true,
	}, pal.Ink3)
	ry += 28

	placeEd := func(ed *text.Editor) {
		r := gfx.Rect{X: rx, Y: ry, W: rw, H: 28}
		if r.Y >= clip.Y && r.Bottom() <= clip.Bottom() {
			ed.SetBounds(r)
			if ed.Draw(c, th, now) {
				anim = true
			}
		} else {
			ed.SetBounds(gfx.Rect{})
		}
		ry += 34
	}
	ry = secTitle(i18n.Tr("点 XY"), ry)
	placeEd(co.xyEd)
	addInspBtn("co_mark_pt", gfx.Rect{X: rx, Y: ry, W: rw, H: 26}, i18n.Tr("标记十字"), co.hasCross)
	ry += 36

	ry = secTitle(i18n.Tr("框 XYWH"), ry)
	placeEd(co.xywhEd)
	addInspBtn("co_mark_box", gfx.Rect{X: rx, Y: ry, W: rw, H: 26}, i18n.Tr("标记红框"), co.hasInput)
	ry += 36

	msg, col := co.info, pal.Ink2
	if co.err != "" {
		msg, col = co.err, pal.Danger
	}
	if msg != "" {
		c.DrawText(msg, gfx.Rect{X: rx, Y: ry, W: rw, H: 34}, gfx.TextStyle{
			Family: th.FontSans, Size: 11, Wrap: true, LineSpacing: 15, Tabular: true,
		}, col)
		ry += 40
	}
	c.DrawText(i18n.Tr("左键拖拽框选 · 右键取点 · 回车按输入标记"), gfx.Rect{X: rx, Y: ry, W: rw, H: 34}, gfx.TextStyle{
		Family: th.FontSans, Size: 11, Wrap: true, LineSpacing: 15,
	}, pal.Ink3)
	return ry + 36, anim
}

func (v *WorkbenchView) renderCoordsFooter(c *gfx.Canvas, pal theme.Palette, rx, rw, bw2, footerTop float32, hasCanvas bool, addBtnTip func(string, int, gfx.Rect, string, icons.ID, string, bool, bool, bool, bool)) {
	c.Line(rx, footerTop, rx+rw, footerTop, pal.Stroke, 1, false)
	_, hasBox := v.coordBox()
	hasPt := v.co.hasCross || v.co.xyEd.Text() != ""
	marks := v.co.hasCross || v.co.hasInput || v.co.hasSel
	by := footerTop + 6
	addBtnTip("co_copy_xy", 0, gfx.Rect{X: rx, Y: by, W: bw2, H: 28}, "XY", icons.Copy, i18n.Tr("复制 x, y"), false, false, false, !hasCanvas || !hasPt)
	addBtnTip("co_copy_xywh", 0, gfx.Rect{X: rx + bw2 + 6, Y: by, W: bw2, H: 28}, "XYWH", icons.Copy, i18n.Tr("复制 x, y, w, h"), false, false, false, !hasCanvas || !hasBox)
	by += 32
	addBtnTip("co_copy_xyxy", 0, gfx.Rect{X: rx, Y: by, W: bw2, H: 28}, "XYXY", icons.Copy, i18n.Tr("复制 x1, y1, x2, y2"), false, false, false, !hasCanvas || !hasBox)
	addBtnTip("co_clear", 0, gfx.Rect{X: rx + bw2 + 6, Y: by, W: bw2, H: 28}, i18n.Tr("清除标记"), icons.Broom, i18n.Tr("清除十字、红框与拖拽框"), false, false, false, !marks)
}

// Mode is the active workbench mode (see SetMode).
func (v *WorkbenchView) Mode() int { return v.wbMode }

// CanvasRect is where the canvas preview was drawn last frame, in DIP.
func (v *WorkbenchView) CanvasRect() gfx.Rect { return v.previewRect }

// CoordInputs returns what the coordinate mode's XY and XYWH inputs hold.
func (v *WorkbenchView) CoordInputs() (xy, xywh string) {
	return v.co.xyEd.Text(), v.co.xywhEd.Text()
}
