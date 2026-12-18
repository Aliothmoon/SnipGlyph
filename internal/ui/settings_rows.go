//go:build windows

package ui

import (
	"math"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

// settingRow is one line of a settings tab: a section header, a plain note, or a card
// with an icon, a title, an optional description and its controls on the right. A tab is
// a list of rows, so layout, drawing and hit-testing all read the same geometry.
type settingRow struct {
	header string       // section header; may carry trailing link buttons in btns
	plain  string       // a muted note line without a card
	block  settingBlock // a widget of its own filling the card

	icon  icons.ID
	title string
	desc  string
	warn  bool      // the row reports a problem: red outline, icon and description
	dot   gfx.Color // optional status dot before the description

	// Controls, laid out left to right: one of ed/dd/seg/hk, then btns, then tog.
	ed    *text.Editor
	dd    *widget.Dropdown
	seg   *widget.SegmentedControl
	hk    *widget.HotkeyBox
	btns  []*widget.Button
	tog   *widget.Toggle
	ctrlW float32 // width of ed/dd/hk; 0 picks a default

	// Filled by placeSettingRows.
	rect    gfx.Rect
	textH   float32 // height of the title and description block
	descH   float32
	textW   float32
	stacked bool // the controls sit on their own line under the text
}

// settingBlock is a widget that fills a row's card, as tall as it needs for the width it gets.
type settingBlock interface {
	BlockHeight(w float32) float32
	SetBounds(r gfx.Rect)
	Draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool
	HandleEvent(win *host.Window, ev host.Event, th *theme.Theme) (consumed, dirty bool)
}

const (
	setPadX      = theme.Gap4
	setIconSize  = float32(18)
	setTextX     = setPadX + setIconSize + theme.Gap4
	setTitleH    = float32(20)
	setDescLineH = float32(16)
	setCtrlH     = float32(32)
	setMinTextW  = float32(150)
)

func setTitleStyle(th *theme.Theme) gfx.TextStyle {
	return gfx.TextStyle{Family: th.FontSans, Size: 13, VAlign: gfx.VAlignCenter, Ellipsis: true}
}

func setDescStyle(th *theme.Theme) gfx.TextStyle {
	return gfx.TextStyle{Family: th.FontSans, Size: 11.5, Wrap: true, Ellipsis: true, LineSpacing: setDescLineH}
}

func ceilf(v float32) float32 { return float32(math.Ceil(float64(v))) }

// controlWidths returns the width of every control of r in left-to-right order.
func (r *settingRow) controlWidths(dev *gfx.Device, th *theme.Theme) []float32 {
	var ws []float32
	switch {
	case r.ed != nil:
		w := r.ctrlW
		if w <= 0 {
			w = 240
		}
		ws = append(ws, w)
	case r.dd != nil:
		w := r.ctrlW
		if w <= 0 {
			st := gfx.TextStyle{Family: th.FontSans, Size: theme.BaseFontSize}
			for _, it := range r.dd.Items {
				iw, _ := dev.MeasureText(it, st, 400, 24)
				w = max(w, iw)
			}
			w = min(260, max(140, ceilf(w)+48))
		}
		ws = append(ws, w)
	case r.seg != nil:
		st := gfx.TextStyle{Family: th.FontSans, Size: 12, Weight: theme.LabelWeight}
		var lw float32
		for _, it := range r.seg.Items {
			iw, _ := dev.MeasureText(it, st, 300, 24)
			lw = max(lw, iw)
		}
		ws = append(ws, max(150, float32(len(r.seg.Items))*(ceilf(lw)+28)+6))
	case r.hk != nil:
		w := r.ctrlW
		if w <= 0 {
			w = 224
		}
		ws = append(ws, w)
	}
	for _, b := range r.btns {
		ws = append(ws, uiBtnWidth(b))
	}
	if r.tog != nil {
		ws = append(ws, 44)
	}
	return ws
}

// placeSettingRows lays rows out top to bottom from y in a column of width w and sets the
// bounds of every control. It returns the height the rows take.
func placeSettingRows(rows []settingRow, x, y, w float32, dev *gfx.Device, th *theme.Theme) float32 {
	top := y
	for i := range rows {
		r := &rows[i]
		switch {
		case r.header != "":
			if i > 0 {
				y += 18
			}
			r.rect = gfx.Rect{X: x, Y: y, W: w, H: 26}
			bx := x + w - 4
			for j := len(r.btns) - 1; j >= 0; j-- {
				bw := uiBtnWidth(r.btns[j])
				r.btns[j].Bounds = gfx.Rect{X: bx - bw, Y: y, W: bw, H: 26}
				bx -= bw + theme.Gap2
			}
			y += 26 + 6
			continue
		case r.plain != "":
			_, h := dev.MeasureText(r.plain, gfx.TextStyle{Family: th.FontSans, Size: 12, Wrap: true}, w-4, 200)
			r.rect = gfx.Rect{X: x, Y: y, W: w, H: ceilf(h) + 4}
			y += r.rect.H + 6
			continue
		case r.block != nil:
			r.rect = gfx.Rect{X: x, Y: y, W: w, H: r.block.BlockHeight(w)}
			r.block.SetBounds(r.rect)
			y += r.rect.H + theme.Gap1
			continue
		}

		widths := r.controlWidths(dev, th)
		var ctrlW float32
		for k, cw := range widths {
			if k > 0 {
				ctrlW += theme.Gap2
			}
			ctrlW += cw
		}
		full := w - setTextX - setPadX
		r.textW = full
		if ctrlW > 0 {
			r.textW = full - ctrlW - theme.Gap6
		}
		r.stacked = r.textW < setMinTextW
		if r.stacked {
			r.textW = full
		}

		r.descH = 0
		if r.desc != "" {
			dw := r.textW
			if r.dot.A > 0 {
				dw -= 12
			}
			_, h := dev.MeasureText(r.desc, setDescStyle(th), max(40, dw), 400)
			r.descH = min(ceilf(h), setDescLineH*2) // at most two lines
		}
		r.textH = setTitleH + r.descH
		h := max(56, r.textH+28)
		if r.stacked && ctrlW > 0 {
			h = r.textH + 24 + theme.Gap3 + setCtrlH
		}
		r.rect = gfx.Rect{X: x, Y: y, W: w, H: h}

		// Controls: right-aligned on the card's centre line, or left-aligned under the text.
		cx := x + w - setPadX - ctrlW
		cy := y + (h-setCtrlH)*0.5
		if r.stacked {
			cx = x + setTextX
			cy = y + 12 + r.textH + theme.Gap3
		}
		k := 0
		next := func() (float32, float32) {
			cw := widths[k]
			px := cx
			cx += cw + theme.Gap2
			k++
			return px, cw
		}
		switch {
		case r.ed != nil:
			px, cw := next()
			r.ed.SetBounds(gfx.Rect{X: px, Y: cy, W: cw, H: setCtrlH})
		case r.dd != nil:
			px, cw := next()
			r.dd.Bounds = gfx.Rect{X: px, Y: cy, W: cw, H: setCtrlH}
		case r.seg != nil:
			px, cw := next()
			r.seg.Bounds = gfx.Rect{X: px, Y: cy, W: cw, H: setCtrlH}
		case r.hk != nil:
			px, cw := next()
			r.hk.Bounds = gfx.Rect{X: px, Y: cy, W: cw, H: setCtrlH}
		}
		for _, b := range r.btns {
			px, cw := next()
			b.Bounds = gfx.Rect{X: px, Y: cy, W: cw, H: setCtrlH}
		}
		if r.tog != nil {
			px, _ := next()
			r.tog.Bounds = gfx.Rect{X: px, Y: cy + (setCtrlH-22)*0.5, W: 44, H: 22}
		}
		y += h + theme.Gap1
	}
	return y - top
}

// drawSettingRows paints rows placed by placeSettingRows; rows outside clip are skipped.
func drawSettingRows(c *gfx.Canvas, th *theme.Theme, rows []settingRow, clip gfx.Rect, tips *clipTips, now time.Time) bool {
	pal := th.Palette
	keep := false
	draw := func(d interface {
		Draw(*gfx.Canvas, *theme.Theme, time.Time) bool
	}) {
		if d.Draw(c, th, now) {
			keep = true
		}
	}
	for i := range rows {
		r := &rows[i]
		if r.rect.Bottom() < clip.Y || r.rect.Y > clip.Bottom() {
			continue
		}
		switch {
		case r.header != "":
			c.DrawText(r.header, gfx.Rect{X: r.rect.X + 2, Y: r.rect.Y, W: r.rect.W - 4, H: r.rect.H}, gfx.TextStyle{
				Family: th.FontSans, Size: 13.5, Weight: theme.LabelWeight, VAlign: gfx.VAlignCenter, Ellipsis: true,
			}, pal.Ink)
			for _, b := range r.btns {
				draw(b)
			}
			continue
		case r.plain != "":
			c.DrawText(r.plain, r.rect.Inset(2, 2), gfx.TextStyle{Family: th.FontSans, Size: 12, Wrap: true}, pal.Ink2)
			continue
		case r.block != nil:
			c.DrawFluentSurface(r.rect, theme.RadiusCard, pal.Layer, pal.Stroke, pal.Bevel, th.Dark)
			draw(r.block)
			continue
		}

		stroke := pal.Stroke
		if r.warn {
			stroke = pal.Danger.WithAlpha(0.5)
		}
		c.DrawFluentSurface(r.rect, theme.RadiusCard, pal.Layer, stroke, pal.Bevel, th.Dark)

		// Icon and text centre on the text block: the whole card, or its top part when the
		// controls are stacked underneath.
		blockH := r.rect.H
		if r.stacked && r.hasControls() {
			blockH = r.textH + 24
		}
		if r.icon != icons.None {
			col := pal.Ink
			if r.warn {
				col = pal.Danger
			}
			icons.Draw(c, r.icon, gfx.Rect{X: r.rect.X + setPadX, Y: r.rect.Y + (blockH-setIconSize)*0.5, W: setIconSize, H: setIconSize}, col)
		}
		tx := r.rect.X + setTextX
		ty := r.rect.Y + (blockH-r.textH)*0.5
		titleR := gfx.Rect{X: tx, Y: ty, W: max(1, r.textW), H: setTitleH}
		c.DrawText(r.title, titleR, setTitleStyle(th), pal.Ink)
		tips.note(r.title, titleR, clip, setTitleStyle(th))
		if r.desc != "" {
			dx := tx
			if r.dot.A > 0 {
				c.FillCircle(tx+3.5, ty+setTitleH+setDescLineH*0.5, 3.5, r.dot)
				dx += 12
			}
			col := pal.Ink2
			if r.warn {
				col = pal.Danger
			}
			descR := gfx.Rect{X: dx, Y: ty + setTitleH, W: max(1, tx+r.textW-dx), H: r.descH}
			c.DrawText(r.desc, descR, setDescStyle(th), col)
			tips.note(r.desc, descR, clip, setDescStyle(th))
		}

		switch {
		case r.ed != nil:
			draw(r.ed)
		case r.dd != nil:
			draw(r.dd)
		case r.seg != nil:
			draw(r.seg)
		case r.hk != nil:
			draw(r.hk)
		}
		for _, b := range r.btns {
			draw(b)
		}
		if r.tog != nil {
			draw(r.tog)
		}
	}
	return keep
}

func (r *settingRow) hasControls() bool {
	return r.ed != nil || r.dd != nil || r.seg != nil || r.hk != nil || len(r.btns) > 0 || r.tog != nil
}

// handleSettingRows routes ev to the controls of rows, stopping at the first consumer.
func handleSettingRows(rows []settingRow, win *host.Window, ev host.Event, th *theme.Theme) (consumed, dirty bool) {
	type handler interface {
		HandleEvent(*host.Window, host.Event, *theme.Theme) (bool, bool)
	}
	try := func(h handler) bool {
		c, d := h.HandleEvent(win, ev, th)
		if d {
			dirty = true
		}
		return c
	}
	clearRestHover := func(skipRow int, skipCtl any) {
		if ev.Kind != host.EventMouseMove {
			return
		}
		leave := host.Event{Kind: host.EventMouseLeave}
		for j := skipRow; j < len(rows); j++ {
			r := &rows[j]
			for _, b := range r.btns {
				if any(b) != skipCtl {
					if _, d := b.HandleEvent(win, leave, th); d {
						dirty = true
					}
				}
			}
			if r.ed != nil && any(r.ed) != skipCtl {
				if _, d := r.ed.HandleEvent(win, leave, th); d {
					dirty = true
				}
			}
			if r.block != nil && any(r.block) != skipCtl {
				if _, d := r.block.HandleEvent(win, leave, th); d {
					dirty = true
				}
			}
		}
	}
	for i := range rows {
		r := &rows[i]
		if r.block != nil && try(r.block) {
			clearRestHover(i+1, nil)
			return true, true
		}
		for _, b := range r.btns {
			if try(b) {
				clearRestHover(i, any(b))
				return true, true
			}
		}
		var ctl handler
		switch {
		case r.ed != nil:
			ctl = r.ed
		case r.dd != nil:
			ctl = r.dd
		case r.seg != nil:
			ctl = r.seg
		case r.hk != nil:
			ctl = r.hk
		}
		if ctl != nil && try(ctl) {
			clearRestHover(i, any(ctl))
			return true, true
		}
		if r.tog != nil && try(r.tog) {
			clearRestHover(i, any(r.tog))
			return true, true
		}
	}
	return false, dirty
}

// clipPointer readies a pointer event for controls shown only inside clip, the visible part
// of a scrolled list: a press, double-click or wheel outside it reaches none of them, and a
// move there is a leave. A release always arrives, so a control pressed inside lets go; and
// while win has the mouse captured, a move outside is the drag's (selecting text in a box
// past its end), so it goes through as it is. It reports whether to deliver the event.
func clipPointer(ev host.Event, clip gfx.Rect, win *host.Window) (host.Event, bool) {
	if clip.Contains(ev.X, ev.Y) || (ev.Kind == host.EventMouseMove && win.HasCapture()) {
		return ev, true
	}
	switch ev.Kind {
	case host.EventMouseMove:
		ev.Kind = host.EventMouseLeave
	case host.EventMouseDown, host.EventMouseDoubleClick, host.EventMouseWheel:
		return ev, false
	}
	return ev, true
}

// dragEditor is a block whose items are dragged about. A drag keeps the pointer from press
// to release wherever it goes, and a hover shows a tooltip.
type dragEditor interface {
	settingBlock
	pressed() bool
	hovering() bool
	contains(x, y float32) bool
	reset(win *host.Window)
}

// trackDragEditor gives ed the pointer before anything else in the window can take it: all
// of it while ed is pressed (consumed), so a drag ends wherever it is let go and a lost
// capture ends it too; and a move away from it, a wheel or a leave while ed hovers, so its
// tooltip goes even when the pointer went to something that keeps the move to itself.
func trackDragEditor(ed dragEditor, win *host.Window, ev host.Event, th *theme.Theme) (consumed, dirty bool) {
	if ed.pressed() {
		switch ev.Kind {
		case host.EventCaptureLost:
			ed.reset(win)
			return false, true
		case host.EventMouseMove, host.EventMouseUp:
			_, d := ed.HandleEvent(win, ev, th)
			return true, d
		}
		return false, false
	}
	if !ed.hovering() {
		return false, false
	}
	switch ev.Kind {
	case host.EventMouseMove:
		if !ed.contains(ev.X, ev.Y) {
			_, d := ed.HandleEvent(win, host.Event{Kind: host.EventMouseLeave}, th)
			return false, d
		}
	case host.EventMouseWheel, host.EventMouseLeave:
		_, d := ed.HandleEvent(win, host.Event{Kind: host.EventMouseLeave}, th)
		return false, d
	}
	return false, false
}

// editorFocus lets Tab land in a text field. The caret shows the focus, so it has no ring.
type editorFocus struct{ ed *text.Editor }

func (e editorFocus) CanFocus() bool                                       { return !e.ed.Bounds().Empty() }
func (e editorFocus) FocusRect() (gfx.Rect, float32)                       { return gfx.Rect{}, 0 }
func (e editorFocus) FocusKey(*host.Window, host.Event, *theme.Theme) bool { return false }

// settingFocusables lists the controls of rows in Tab order, each with its row's rect.
func settingFocusables(rows []settingRow) (items []widget.Focusable, rects []gfx.Rect) {
	for i := range rows {
		r := &rows[i]
		add := func(f widget.Focusable) {
			items = append(items, f)
			rects = append(rects, r.rect)
		}
		switch {
		case r.ed != nil:
			add(editorFocus{r.ed})
		case r.dd != nil:
			add(r.dd)
		case r.seg != nil:
			add(r.seg)
		case r.hk != nil:
			add(r.hk)
		}
		for _, b := range r.btns {
			add(b)
		}
		if r.tog != nil {
			add(r.tog)
		}
	}
	return items, rects
}
