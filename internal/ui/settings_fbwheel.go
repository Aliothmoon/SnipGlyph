//go:build windows

package ui

import (
	"image"
	"slices"
	"time"

	"SnipGlyph/internal/floatball"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
)

// fbWheelEditor places the floating ball's tools on previews drawn as the real wheels are:
// the ball's own wheel and its More wheel side by side, and a tray of hidden tools under them.
// Tools are dragged between them, or onto the ball to make one its quick action; a right-click
// offers the same moves.
type fbWheelEditor struct {
	buttons  []floatball.ToolButton
	quick    func() string // the ball's quick action
	setQuick func(string)  // sets it
	onChange func()        // after the user changed buttons
	refuse   func(string)  // says why a move was refused
	shortcut func(string) string

	bounds gfx.Rect
	sc     float32

	// Where the last frame put things.
	main, more floatball.WheelPreview
	trayR      gfx.Rect
	chips      []fbChip

	hot      string
	press    string
	pressAt  gfx.Point
	dragging bool
	at       gfx.Point
	drop     fbDrop
}

type fbChip struct {
	id   string
	c    gfx.Point
	rect gfx.Rect
}

// fbDrop is where a dragged tool would land.
type fbDrop struct {
	ok    bool
	full  bool // over the wheel, which holds no more
	ball  bool // onto the ball: its quick action
	vis   floatball.ButtonVisibility
	index int
	mark  [4]float32 // the insertion line
}

const (
	fbePad     = float32(16)
	fbeGap     = float32(64) // between the two wheels, at scale 1
	fbeCaption = float32(24)
	fbeChip    = float32(34)
)

func (e *fbWheelEditor) radii(sc float32) (main, more float32) {
	return floatball.WheelPreviewRadius(floatball.MaxWheelTools, sc),
		floatball.WheelPreviewRadius(len(floatball.ButtonIDs(e.buttons, floatball.VisMoreTools)), sc)
}

// scaleFor returns the scale that fits both wheels and the gap between them in width w.
func (e *fbWheelEditor) scaleFor(w float32) float32 {
	r1, r2 := e.radii(1)
	return min(1, max(0.6, (w-2*fbePad-24)/(2*r1+fbeGap+2*r2)))
}

// wheelXs returns the centres of the two wheels drawn at scale sc in a block starting at x.
func (e *fbWheelEditor) wheelXs(x, sc float32) (c1, c2 float32) {
	r1, r2 := e.radii(sc)
	c1 = x + fbePad + 12 + r1
	return c1, c1 + r1 + fbeGap*sc + r2
}

func (e *fbWheelEditor) trayCols(w float32) int {
	return max(1, int((w-2*fbePad-12)/(fbeChip+6)))
}

func (e *fbWheelEditor) trayHeight(w float32) float32 {
	n := len(floatball.ButtonIDs(e.buttons, floatball.VisHidden))
	rows := max(1, (n+e.trayCols(w)-1)/e.trayCols(w))
	return 12 + float32(rows)*(fbeChip+6)
}

func (e *fbWheelEditor) BlockHeight(w float32) float32 {
	sc := e.scaleFor(w)
	r1, r2 := e.radii(sc)
	return fbePad + 2*max(r1, r2) + fbeCaption + sbTrayGap + sbTrayHead + e.trayHeight(w) + fbePad
}

func (e *fbWheelEditor) SetBounds(r gfx.Rect) {
	e.bounds = r
	e.sc = e.scaleFor(r.W)
}

func (e *fbWheelEditor) Draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	pal := th.Palette
	sc := e.sc
	r1, r2 := e.radii(sc)
	rmax := max(r1, r2)
	ghost := ""
	if e.dragging {
		ghost = e.press
	}
	quick := e.quick()
	wheel := floatball.ButtonIDs(e.buttons, floatball.VisWheel)
	more := floatball.ButtonIDs(e.buttons, floatball.VisMoreTools)

	cy := e.bounds.Y + fbePad + rmax
	c1, c2 := e.wheelXs(e.bounds.X, sc)
	ballHot := e.dragging && e.drop.ok && e.drop.ball
	e.main = floatball.DrawWheelPreview(c, th, c1, cy, sc, wheel, quick, floatball.WheelPreviewStyle{Hot: e.hot, Ghost: ghost, BallHot: ballHot})
	e.more = floatball.DrawWheelPreview(c, th, c2, cy, sc, more, quick, floatball.WheelPreviewStyle{Hot: e.hot, Ghost: ghost, BallHot: ballHot})
	capSt := gfx.TextStyle{Family: th.FontSans, Size: 12, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}
	capY := cy + rmax + 2
	c.DrawText(i18n.Trf("轮盘 %d/%d", len(wheel), floatball.MaxWheelTools), gfx.Rect{X: c1 - 90, Y: capY, W: 180, H: fbeCaption - 4}, capSt, pal.Ink2)
	c.DrawText(i18n.Tr("“更多”轮盘"), gfx.Rect{X: c2 - 90, Y: capY, W: 180, H: fbeCaption - 4}, capSt, pal.Ink2)

	// The hidden tools' tray.
	x := e.bounds.X + fbePad
	ty := capY + fbeCaption + sbTrayGap - 4
	c.DrawText(i18n.Tr("隐藏的工具（快捷键仍然可用）"), gfx.Rect{X: x, Y: ty, W: e.bounds.W - 2*fbePad, H: sbTrayHead},
		gfx.TextStyle{Family: th.FontSans, Size: 12, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink2)
	e.trayR = gfx.Rect{X: x, Y: ty + sbTrayHead, W: e.bounds.W - 2*fbePad, H: e.trayHeight(e.bounds.W)}
	trayFill := pal.Layer
	if e.dragging && e.drop.ok && !e.drop.ball && e.drop.vis == floatball.VisHidden {
		trayFill = pal.Accent.WithAlpha(0.08)
	}
	c.FillRoundedRect(e.trayR, 8, trayFill)
	c.StrokeRoundedRect(e.trayR, 8, pal.StrokeStrong, 1)
	e.chips = e.chips[:0]
	cols := e.trayCols(e.bounds.W)
	hidden := floatball.ButtonIDs(e.buttons, floatball.VisHidden)
	for i, id := range hidden {
		cx := e.trayR.X + 6 + fbeChip/2 + float32(i%cols)*(fbeChip+6)
		ccy := e.trayR.Y + 6 + fbeChip/2 + float32(i/cols)*(fbeChip+6)
		floatball.DrawToolChip(c, th, cx, ccy, fbeChip, id, e.hot == id, ghost == id)
		e.chips = append(e.chips, fbChip{id, gfx.Point{X: cx, Y: ccy}, gfx.Rect{X: cx - fbeChip/2, Y: ccy - fbeChip/2, W: fbeChip, H: fbeChip}})
	}
	if len(hidden) == 0 {
		c.DrawText(i18n.Tr("把工具拖到这里即可隐藏"), e.trayR, gfx.TextStyle{Family: th.FontSans, Size: 12, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.Ink3)
	}

	if e.dragging {
		if d := e.drop; (d.ok || d.full) && !d.ball {
			col := pal.Accent
			if d.full {
				col = pal.Danger
			}
			c.Line(d.mark[0], d.mark[1], d.mark[2], d.mark[3], col, 3, true)
		}
		floatball.DrawToolChip(c, th, e.at.X, e.at.Y, fbeChip, e.press, true, false)
	}
	return false
}

// toolAt returns the tool at (x, y) and a rect round it.
func (e *fbWheelEditor) toolAt(x, y float32) (string, gfx.Rect, bool) {
	for _, w := range []floatball.WheelPreview{e.main, e.more} {
		if i := w.SlotAt(x, y); i >= 0 {
			return w.IDs[i], w.SliceRect(i), true
		}
	}
	for _, ch := range e.chips {
		if ch.rect.Contains(x, y) {
			return ch.id, ch.rect, true
		}
	}
	return "", gfx.Rect{}, false
}

// dropAt works out where the dragged tool would land if let go at (x, y).
func (e *fbWheelEditor) dropAt(x, y float32) fbDrop {
	id := e.press
	// among returns i, an index into list, as one into list without the dragged tool.
	among := func(list []string, i int) int {
		if k := slices.Index(list, id); k >= 0 && i > k {
			return i - 1
		}
		return i
	}
	if e.main.OnBall(x, y) || e.more.OnBall(x, y) {
		return fbDrop{ok: true, ball: true}
	}
	for _, w := range []struct {
		pv  floatball.WheelPreview
		vis floatball.ButtonVisibility
	}{{e.main, floatball.VisWheel}, {e.more, floatball.VisMoreTools}} {
		i, ok := w.pv.InsertAt(x, y)
		if !ok {
			continue
		}
		d := fbDrop{ok: true, vis: w.vis, index: among(w.pv.IDs, i)}
		d.mark[0], d.mark[1], d.mark[2], d.mark[3] = w.pv.InsertMark(i)
		if w.vis == floatball.VisWheel && !slices.Contains(w.pv.IDs, id) && len(w.pv.IDs) >= floatball.MaxWheelTools {
			d.ok, d.full = false, true
		}
		return d
	}
	if t := e.trayR; t.Contains(x, y) {
		hidden := floatball.ButtonIDs(e.buttons, floatball.VisHidden)
		i := 0
		for i < len(e.chips) {
			ch := e.chips[i]
			if ch.rect.Y > y || (ch.rect.Bottom() > y && ch.c.X > x) {
				break
			}
			i++
		}
		d := fbDrop{ok: true, vis: floatball.VisHidden, index: among(hidden, i)}
		if i < len(e.chips) {
			r := e.chips[i].rect
			d.mark = [4]float32{r.X - 3, r.Y, r.X - 3, r.Bottom()}
		} else if n := len(e.chips); n > 0 {
			r := e.chips[n-1].rect
			d.mark = [4]float32{r.Right() + 3, r.Y, r.Right() + 3, r.Bottom()}
		} else {
			d.mark = [4]float32{t.X + 8, t.Y + 6, t.X + 8, t.Y + 6 + fbeChip}
		}
		return d
	}
	return fbDrop{}
}

func (e *fbWheelEditor) move(id string, vis floatball.ButtonVisibility, before int) {
	out, ok := floatball.MoveButton(e.buttons, id, vis, before)
	if !ok {
		if e.refuse != nil {
			e.refuse(i18n.Trf("轮盘最多放 %d 个工具，请先把其他工具移到“更多”", floatball.MaxWheelTools))
		}
		return
	}
	if slices.Equal(out, e.buttons) {
		return
	}
	e.buttons = out
	if e.onChange != nil {
		e.onChange()
	}
}

func (e *fbWheelEditor) placeOf(id string) (floatball.ButtonVisibility, int) {
	for _, b := range e.buttons {
		if b.ID == id {
			return b.Visibility, slices.Index(floatball.ButtonIDs(e.buttons, b.Visibility), id)
		}
	}
	return floatball.VisHidden, 0
}

func (e *fbWheelEditor) showToolMenu(win *host.Window, id string, at image.Point) {
	vis, idx := e.placeOf(id)
	count := len(floatball.ButtonIDs(e.buttons, vis))
	moveTo := func(v floatball.ButtonVisibility, before int) func() {
		return func() {
			e.move(id, v, before)
			win.Invalidate()
		}
	}
	quick := e.quick()
	items := []widget.MenuItem{
		{Text: i18n.Tr("放到轮盘"), Checked: vis == floatball.VisWheel, Disabled: vis == floatball.VisWheel, OnClick: moveTo(floatball.VisWheel, 1<<30)},
		{Text: i18n.Tr("放进“更多”"), Checked: vis == floatball.VisMoreTools, Disabled: vis == floatball.VisMoreTools, OnClick: moveTo(floatball.VisMoreTools, 1<<30)},
		{Text: i18n.Tr("隐藏"), Checked: vis == floatball.VisHidden, Disabled: vis == floatball.VisHidden, OnClick: moveTo(floatball.VisHidden, 1<<30)},
		{Separator: true},
		{Text: i18n.Tr("设为中心快捷操作"), Checked: quick == id, Disabled: quick == id, OnClick: func() {
			e.setQuick(id)
			win.Invalidate()
		}},
		{Separator: true},
		{Text: i18n.Tr("前移"), Disabled: idx == 0, OnClick: moveTo(vis, idx-1)},
		{Text: i18n.Tr("后移"), Disabled: idx >= count-1, OnClick: moveTo(vis, idx+1)},
	}
	_ = widget.ShowPopupMenu(at, items, nil)
}

func (e *fbWheelEditor) showBallMenu(win *host.Window, at image.Point) {
	quick := e.quick()
	items := []widget.MenuItem{
		{Text: i18n.Tr("中心不设快捷操作（单击也展开轮盘）"), Checked: quick == "", Disabled: quick == "", OnClick: func() {
			e.setQuick(floatball.CenterNone)
			win.Invalidate()
		}},
	}
	_ = widget.ShowPopupMenu(at, items, nil)
}

func (e *fbWheelEditor) setHot(win *host.Window, id string, r gfx.Rect) {
	if id == e.hot {
		return
	}
	e.hot = id
	if id == "" || e.dragging {
		widget.HidePopupTooltip()
		return
	}
	sc := ""
	if e.shortcut != nil {
		sc = e.shortcut(id)
	}
	a, b := win.ClientDIPToScreen(r.X, r.Y), win.ClientDIPToScreen(r.Right(), r.Bottom())
	widget.ShowPopupTooltip(image.Rectangle{Min: a, Max: b}, floatball.ToolLabel(id), sc)
}

func (e *fbWheelEditor) HandleEvent(win *host.Window, ev host.Event, th *theme.Theme) (bool, bool) {
	x, y := ev.X, ev.Y
	switch ev.Kind {
	case host.EventMouseMove:
		if e.press != "" {
			if !e.dragging && (abs32(x-e.pressAt.X) > 4 || abs32(y-e.pressAt.Y) > 4) {
				e.dragging = true
				e.hot = ""
				widget.HidePopupTooltip()
			}
			if e.dragging {
				e.at = gfx.Point{X: x, Y: y}
				e.drop = e.dropAt(x, y)
				win.SetCursor(host.CursorSizeAll)
				return true, true
			}
			return true, false
		}
		id, r, ok := e.toolAt(x, y)
		if !e.bounds.Contains(x, y) || !ok {
			if e.hot != "" {
				e.setHot(win, "", gfx.Rect{})
				return false, true
			}
			if e.bounds.Contains(x, y) && (e.main.OnBall(x, y) || e.more.OnBall(x, y)) {
				win.SetCursor(host.CursorHand)
			}
			return false, false
		}
		win.SetCursor(host.CursorHand)
		if id != e.hot {
			e.setHot(win, id, r)
			return true, true
		}
		return true, false

	case host.EventMouseLeave:
		if e.hot != "" && !e.dragging {
			e.setHot(win, "", gfx.Rect{})
			return false, true
		}

	case host.EventMouseDown:
		if !e.bounds.Contains(x, y) {
			return false, false
		}
		widget.HidePopupTooltip()
		id, _, ok := e.toolAt(x, y)
		if !ok {
			if ev.Button == host.ButtonRight && (e.main.OnBall(x, y) || e.more.OnBall(x, y)) {
				e.showBallMenu(win, host.CursorPos())
			}
			return true, false
		}
		if ev.Button == host.ButtonRight {
			e.showToolMenu(win, id, host.CursorPos())
			return true, true
		}
		if ev.Button == host.ButtonLeft {
			e.press, e.pressAt, e.dragging = id, gfx.Point{X: x, Y: y}, false
			win.SetCapture()
			return true, true
		}

	case host.EventMouseUp:
		if ev.Button != host.ButtonLeft || e.press == "" {
			return false, false
		}
		// Done with the press before releasing the capture, which reports its loss at once.
		id, dragging := e.press, e.dragging
		e.press, e.dragging, e.drop = "", false, fbDrop{}
		win.ReleaseCapture()
		if dragging {
			switch d := e.dropAt(x, y); {
			case d.ok && d.ball:
				e.setQuick(id)
			case d.ok:
				e.move(id, d.vis, d.index)
			case d.full:
				e.move(id, floatball.VisWheel, d.index) // refused, and says why
			}
		}
		return true, true
	}
	return false, false
}

func (e *fbWheelEditor) pressed() bool              { return e.press != "" }
func (e *fbWheelEditor) hovering() bool             { return e.hot != "" }
func (e *fbWheelEditor) contains(x, y float32) bool { return e.bounds.Contains(x, y) }

// reset drops a press or drag and the hover, as when the pointer was taken away.
func (e *fbWheelEditor) reset(win *host.Window) {
	pressed, hovering := e.pressed(), e.hovering()
	e.hot, e.press, e.dragging, e.drop = "", "", false, fbDrop{}
	if hovering {
		widget.HidePopupTooltip()
	}
	if pressed && win != nil {
		win.ReleaseCapture()
	}
}
