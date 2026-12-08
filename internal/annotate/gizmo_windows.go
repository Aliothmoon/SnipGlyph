//go:build windows

package annotate

import (
	"strings"

	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/i18n"
)

// TextEditBuffer manages rune-accurate inline text editing + Windows IME pre-edit composition
// shared across Capture, ImageEditor, and PinWindow.
type TextEditBuffer struct {
	Runes     []rune
	Cursor    int
	IMEComp   string
	IMECursor int
}

// SetText replaces the buffer contents and places the caret at the end.
func (b *TextEditBuffer) SetText(s string) {
	b.Runes = []rune(strings.ReplaceAll(s, "\r\n", "\n"))
	b.Cursor = len(b.Runes)
	b.IMEComp = ""
	b.IMECursor = 0
}

// String returns the committed text without transient IME pre-edit characters.
func (b *TextEditBuffer) String() string {
	return string(b.Runes)
}

// DisplayString returns committed text with active IME composition spliced at Cursor.
func (b *TextEditBuffer) DisplayString() string {
	cur := max(0, min(b.Cursor, len(b.Runes)))
	if b.IMEComp == "" {
		return string(b.Runes)
	}
	return string(b.Runes[:cur]) + b.IMEComp + string(b.Runes[cur:])
}

func (b *TextEditBuffer) InsertChar(r rune) {
	if r < 0x20 {
		return
	}
	cur := max(0, min(b.Cursor, len(b.Runes)))
	out := make([]rune, 0, len(b.Runes)+1)
	out = append(out, b.Runes[:cur]...)
	out = append(out, r)
	out = append(out, b.Runes[cur:]...)
	b.Runes = out
	b.Cursor = cur + 1
}

func (b *TextEditBuffer) InsertNewline() {
	cur := max(0, min(b.Cursor, len(b.Runes)))
	out := make([]rune, 0, len(b.Runes)+1)
	out = append(out, b.Runes[:cur]...)
	out = append(out, '\n')
	out = append(out, b.Runes[cur:]...)
	b.Runes = out
	b.Cursor = cur + 1
}

func (b *TextEditBuffer) Paste(s string) {
	clean := []rune(strings.ReplaceAll(s, "\r\n", "\n"))
	if len(clean) == 0 {
		return
	}
	cur := max(0, min(b.Cursor, len(b.Runes)))
	out := make([]rune, 0, len(b.Runes)+len(clean))
	out = append(out, b.Runes[:cur]...)
	out = append(out, clean...)
	out = append(out, b.Runes[cur:]...)
	b.Runes = out
	b.Cursor = cur + len(clean)
}

func (b *TextEditBuffer) CommitIME(s string) {
	b.IMEComp = ""
	b.IMECursor = 0
	if s != "" {
		b.Paste(s)
	}
}

func (b *TextEditBuffer) UpdateIME(comp string, cur int) {
	b.IMEComp = comp
	b.IMECursor = max(0, min(cur, len([]rune(comp))))
}

func (b *TextEditBuffer) ClearIME() {
	b.IMEComp = ""
	b.IMECursor = 0
}

func (b *TextEditBuffer) Backspace() bool {
	if b.IMEComp != "" {
		return false
	}
	cur := max(0, min(b.Cursor, len(b.Runes)))
	if cur == 0 {
		return false
	}
	b.Runes = append(b.Runes[:cur-1], b.Runes[cur:]...)
	b.Cursor = cur - 1
	return true
}

func (b *TextEditBuffer) Delete() bool {
	if b.IMEComp != "" {
		return false
	}
	cur := max(0, min(b.Cursor, len(b.Runes)))
	if cur >= len(b.Runes) {
		return false
	}
	b.Runes = append(b.Runes[:cur], b.Runes[cur+1:]...)
	return true
}

func (b *TextEditBuffer) MoveLeft() bool {
	if b.Cursor > 0 {
		b.Cursor--
		return true
	}
	return false
}

func (b *TextEditBuffer) MoveRight() bool {
	if b.Cursor < len(b.Runes) {
		b.Cursor++
		return true
	}
	return false
}

func (b *TextEditBuffer) MoveHome() bool {
	cur := max(0, min(b.Cursor, len(b.Runes)))
	i := cur
	for i > 0 && b.Runes[i-1] != '\n' {
		i--
	}
	if i != b.Cursor {
		b.Cursor = i
		return true
	}
	return false
}

func (b *TextEditBuffer) MoveEnd() bool {
	cur := max(0, min(b.Cursor, len(b.Runes)))
	i := cur
	for i < len(b.Runes) && b.Runes[i] != '\n' {
		i++
	}
	if i != b.Cursor {
		b.Cursor = i
		return true
	}
	return false
}

// DrawSelectionGizmo renders a crisp dual-contrast bounding rectangle + 4 corner anchor dots
// (white-filled #0485F7-stroked corner circles that expand and fill with accent on hover).
func DrawSelectionGizmo(cv *gfx.Canvas, boxDIP gfx.Rect, scale float32, hotPart GizmoPart, dashed bool) {
	if cv == nil || boxDIP.W <= 0 || boxDIP.H <= 0 {
		return
	}
	if scale <= 0 {
		scale = 1
	}
	accent := gfx.Hex(0x0485F7, 0.96)
	white := gfx.Hex(0xFFFFFF, 1)
	shadow := gfx.RGBA(0, 0, 0, 0.34)

	// 1. Subtle dark outer contrast halo + inner white rim so the box reads cleanly on any background.
	cv.StrokeRect(boxDIP.Inset(-0.8*scale, -0.8*scale), shadow, 1.0*scale)
	cv.StrokeRect(boxDIP.Inset(0.9*scale, 0.9*scale), gfx.RGBA(255, 255, 255, 0.32), 0.9*scale)

	// 2. Crisp #0485F7 bounding rectangle (segmented dash for text box, crisp solid for shape).
	sw := 1.45 * scale
	if dashed {
		drawDashedRect(cv, boxDIP, accent, sw, 5.0*scale, 3.2*scale)
	} else {
		cv.StrokeRect(boxDIP, accent, sw)
	}

	// 3. 4 Corner Anchor Dots (NW, NE, SE, SW) — signature crisp white circle + #0485F7 ring!
	corners := [4]struct {
		part GizmoPart
		x, y float32
	}{
		{GizmoNW, boxDIP.X, boxDIP.Y},
		{GizmoNE, boxDIP.Right(), boxDIP.Y},
		{GizmoSE, boxDIP.Right(), boxDIP.Bottom()},
		{GizmoSW, boxDIP.X, boxDIP.Bottom()},
	}
	for _, pt := range corners {
		isHot := hotPart == pt.part
		r := 3.4 * scale
		if isHot {
			r = 4.3 * scale
			cv.FillCircle(pt.x, pt.y, r+1.4*scale, accent.WithAlpha(0.24))
			cv.FillCircle(pt.x, pt.y, r+0.7*scale, white)
			cv.FillCircle(pt.x, pt.y, r-0.5*scale, accent)
		} else {
			cv.FillCircle(pt.x, pt.y, r+0.9*scale, gfx.RGBA(0, 0, 0, 0.28))
			cv.FillCircle(pt.x, pt.y, r, white)
			cv.StrokeCircle(pt.x, pt.y, r, accent, 1.55*scale)
		}
	}

	// 4. Exterior top-right '×' close/delete badge (offset clear of GizmoNE resize dot!).
	dcx, dcy, dr := GizmoDeleteButtonDIP(boxDIP, scale, 0)
	isDelHot := hotPart == GizmoDelete
	bgCol := gfx.RGBA(30, 32, 38, 0.92)
	if isDelHot {
		dr *= 1.10
		bgCol = gfx.RGBA(229, 57, 53, 0.98)
		cv.FillCircle(dcx, dcy, dr+1.8*scale, gfx.RGBA(229, 57, 53, 0.26))
	} else {
		cv.FillCircle(dcx, dcy+0.8*scale, dr+0.8*scale, gfx.RGBA(0, 0, 0, 0.30))
	}
	cv.FillCircle(dcx, dcy, dr, bgCol)
	cv.StrokeCircle(dcx, dcy, dr, white, 1.25*scale)
	arm := 3.1 * scale
	xsw := 1.55 * scale
	cv.Line(dcx-arm, dcy-arm, dcx+arm, dcy+arm, white, xsw, true)
	cv.Line(dcx+arm, dcy-arm, dcx-arm, dcy+arm, white, xsw, true)
}

// GizmoDeleteButtonDIP returns the center and radius (in DIP/canvas coordinates)
// of the '×' delete button attached outside the selection gizmo's top-right corner,
// flipping to bottom-right when too close to minTopDIP.
func GizmoDeleteButtonDIP(boxDIP gfx.Rect, scale, minTopDIP float32) (cx, cy, radius float32) {
	if scale <= 0 {
		scale = 1
	}
	r := 8.0 * scale
	cx = boxDIP.Right() + 9.5*scale
	cy = boxDIP.Y - 9.5*scale
	if cy-r < minTopDIP+2*scale {
		cy = boxDIP.Bottom() + 9.5*scale
	}
	return cx, cy, r
}

// HitTestGizmoDeleteDIP reports whether (xDIP, yDIP) hits the selection gizmo's '×' button.
func HitTestGizmoDeleteDIP(boxDIP gfx.Rect, scale, minTopDIP, xDIP, yDIP float32) bool {
	if boxDIP.W <= 0 || boxDIP.H <= 0 {
		return false
	}
	cx, cy, r := GizmoDeleteButtonDIP(boxDIP, scale, minTopDIP)
	dx, dy := xDIP-cx, yDIP-cy
	hitR := r + 2.5*max(1, scale)
	return dx*dx+dy*dy <= hitR*hitR
}

func drawDashedRect(cv *gfx.Canvas, r gfx.Rect, col gfx.Color, width, dash, gap float32) {
	if dash <= 0 {
		dash = 5
	}
	if gap <= 0 {
		gap = 3
	}
	step := dash + gap
	// Top & Bottom edges
	for x := r.X; x < r.Right(); x += step {
		x1 := min(r.Right(), x+dash)
		cv.Line(x, r.Y, x1, r.Y, col, width, false)
		cv.Line(x, r.Bottom(), x1, r.Bottom(), col, width, false)
	}
	// Left & Right edges
	for y := r.Y; y < r.Bottom(); y += step {
		y1 := min(r.Bottom(), y+dash)
		cv.Line(r.X, y, r.X, y1, col, width, false)
		cv.Line(r.Right(), y, r.Right(), y1, col, width, false)
	}
}

// DrawInlineTextEditorOverlay draws the active text box's 4-corner gizmo, subtle placeholder when empty,
// inline IME composition underline, and blinking dual-contrast caret, returning the caret's DIP position.
func DrawInlineTextEditorOverlay(
	cv *gfx.Canvas, it *Item, boxDIP gfx.Rect, scale float32,
	buf *TextEditBuffer, caretOn bool, hotPart GizmoPart,
) (caretX, caretY, caretLineH float32) {
	if cv == nil || it == nil {
		return 0, 0, 16
	}
	if scale <= 0 {
		scale = 1
	}
	DrawSelectionGizmo(cv, boxDIP, scale, hotPart, true)

	rawBounds := ItemGizmoBounds(it)
	outerPad := 1.5 * scale
	if it.TextBg {
		outerPad = 3.0 * scale
	}
	visZoom := float32(1.0)
	if rawBounds.W > 1 && boxDIP.W > outerPad*2+2 {
		visZoom = (boxDIP.W - outerPad*2) / rawBounds.W
	} else if rawBounds.H > 1 && boxDIP.H > outerPad*2+2 {
		visZoom = (boxDIP.H - outerPad*2) / rawBounds.H
	}
	padX, padY, baseLineH := TextPaddingAndLineHeight(it.FontSize, it.TextBg, it.TextBgPad)
	innerX := boxDIP.X + max(0, (boxDIP.W-rawBounds.W*visZoom)*0.5) + (padX+1)*visZoom
	innerY := boxDIP.Y + max(0, (boxDIP.H-rawBounds.H*visZoom)*0.5) + padY*visZoom
	fsVis := max(9*scale, it.FontSize*visZoom)
	lineH := baseLineH * visZoom

	if buf == nil || (len(buf.Runes) == 0 && buf.IMEComp == "") {
		phRect := gfx.Rect{X: innerX, Y: innerY, W: max(48*scale, boxDIP.W-4*scale), H: max(lineH, boxDIP.H-2*scale)}
		cv.DrawText(i18n.Tr("输入文字"), phRect, gfx.TextStyle{
			Family: "Microsoft YaHei UI",
			Size:   min(fsVis, max(11*scale, fsVis*0.88)),
			Weight: 400,
			Align:  gfx.AlignLeading,
			VAlign: gfx.VAlignNear,
		}, gfx.RGBA(140, 150, 168, 0.85))
		caretX, caretY, caretLineH = innerX, innerY, lineH
	} else {
		cur := max(0, min(buf.Cursor, len(buf.Runes)))
		beforeComp := string(buf.Runes[:cur])
		compRunes := []rune(buf.IMEComp)
		compCur := max(0, min(buf.IMECursor, len(compRunes)))
		prefixToCaret := beforeComp + string(compRunes[:compCur])

		lines := strings.Split(prefixToCaret, "\n")
		lineIdx := len(lines) - 1
		lastLine := lines[lineIdx]
		caretX = innerX + MeasureLineWidth(lastLine, it.FontSize, it.Bold)*visZoom
		caretY = innerY + float32(lineIdx)*lineH
		caretLineH = lineH

		if len(compRunes) > 0 {
			beforeLines := strings.Split(beforeComp, "\n")
			compLineIdx := len(beforeLines) - 1
			compStartX := innerX + MeasureLineWidth(beforeLines[compLineIdx], it.FontSize, it.Bold)*visZoom
			compW := MeasureLineWidth(buf.IMEComp, it.FontSize, it.Bold) * visZoom
			uy := innerY + float32(compLineIdx)*lineH + fsVis*1.12
			cv.Line(compStartX, uy, compStartX+max(4*scale, compW), uy, gfx.Hex(0x0485F7, 0.95), 1.5*scale, true)
		}
	}

	if caretOn {
		caretCol := gfx.RGBA(it.Color.R, it.Color.G, it.Color.B, 1)
		cv.Line(caretX, caretY, caretX, caretY+caretLineH, gfx.RGBA(0, 0, 0, 0.45), 2.8*scale, true)
		cv.Line(caretX, caretY, caretX, caretY+caretLineH, caretCol, 1.7*scale, true)
	}
	return caretX, caretY, caretLineH
}
