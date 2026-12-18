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
	dragTrack
	buttons  []floatball.ToolButton
	quick    func() string // the ball's quick action
	setQuick func(string)  // sets it
	onChange func()        // after the user changed buttons
	refuse   func(string)  // says why a move was refused
	shortcut func(string) string

	// The tools of each place, kept with buttons.
	wheel, moreTools, hidden []string

	sc float32

	// Where the last frame put things.
	main, more floatball.WheelPreview
	tray       hiddenTray
	chips      []fbChip
	drop       fbDrop
}

type fbChip struct {
	id   string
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

// fbTray is the hidden tools' tray; its chips keep their size whatever the wheels' scale.
var fbTray = hiddenTray{chip: fbeChip, pitch: fbeChip + 6}

// setButtons sets the tools' places.
func (e *fbWheelEditor) setButtons(b []floatball.ToolButton) {
	e.buttons = b
	e.wheel = floatball.ButtonIDs(b, floatball.VisWheel)
	e.moreTools = floatball.ButtonIDs(b, floatball.VisMoreTools)
	e.hidden = floatball.ButtonIDs(b, floatball.VisHidden)
}

// ids returns the tools placed at vis.
func (e *fbWheelEditor) ids(vis floatball.ButtonVisibility) []string {
	switch vis {
	case floatball.VisWheel:
		return e.wheel
	case floatball.VisMoreTools:
		return e.moreTools
	}
	return e.hidden
}

func (e *fbWheelEditor) radii(sc float32) (main, more float32) {
	return floatball.WheelPreviewRadius(floatball.MaxWheelTools, sc), floatball.WheelPreviewRadius(len(e.moreTools), sc)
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

func (e *fbWheelEditor) BlockHeight(w float32) float32 {
	sc := e.scaleFor(w)
	r1, r2 := e.radii(sc)
	return fbePad + 2*max(r1, r2) + fbeCaption + trayGap + trayHead + fbTray.height(w-2*fbePad, len(e.hidden)) + fbePad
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
	ghost := e.ghost()
	quick := e.quick()

	cy := e.bounds.Y + fbePad + rmax
	c1, c2 := e.wheelXs(e.bounds.X, sc)
	st := floatball.WheelPreviewStyle{Hot: e.hot, Ghost: ghost, BallHot: e.dragging && e.drop.ok && e.drop.ball}
	e.main = floatball.DrawWheelPreview(c, th, c1, cy, sc, e.wheel, quick, st)
	e.more = floatball.DrawWheelPreview(c, th, c2, cy, sc, e.moreTools, quick, st)
	capSt := gfx.TextStyle{Family: th.FontSans, Size: 12, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}
	capY := cy + rmax + 2
	c.DrawText(i18n.Trf("轮盘 %d/%d", len(e.wheel), floatball.MaxWheelTools), gfx.Rect{X: c1 - 90, Y: capY, W: 180, H: fbeCaption - 4}, capSt, pal.Ink2)
	c.DrawText(i18n.Tr("“更多”轮盘"), gfx.Rect{X: c2 - 90, Y: capY, W: 180, H: fbeCaption - 4}, capSt, pal.Ink2)

	// The hidden tools' tray.
	e.tray = fbTray.layoutAt(e.bounds.X+fbePad, capY+fbeCaption+trayGap-4, e.bounds.W-2*fbePad, len(e.hidden))
	e.tray.drawFrame(c, th, i18n.Tr("隐藏的工具（快捷键仍然可用）"), i18n.Tr("把工具拖到这里即可隐藏"), len(e.hidden),
		e.dragging && e.drop.ok && !e.drop.ball && e.drop.vis == floatball.VisHidden)
	e.chips = e.chips[:0]
	for i, id := range e.hidden {
		r := e.tray.cell(i)
		floatball.DrawToolChip(c, th, r.X+r.W/2, r.Y+r.H/2, fbeChip, id, e.hot == id, ghost == id)
		e.chips = append(e.chips, fbChip{id, r})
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

// dropAt works out where tool id, dragged, would land if let go at (x, y).
func (e *fbWheelEditor) dropAt(id string, x, y float32) fbDrop {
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
	if e.tray.rect.Contains(x, y) {
		var cells []gfx.Rect
		for _, ch := range e.chips {
			if ch.id != id {
				cells = append(cells, ch.rect)
			}
		}
		i, caret := e.tray.insertAt(cells, gfx.Point{X: x, Y: y})
		cx := caret.X + caret.W/2
		return fbDrop{ok: true, vis: floatball.VisHidden, index: i, mark: [4]float32{cx, caret.Y, cx, caret.Bottom()}}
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
	e.apply(out)
}

// apply sets the tools' places as the user changed them.
func (e *fbWheelEditor) apply(b []floatball.ToolButton) {
	if slices.Equal(b, e.buttons) {
		return
	}
	e.setButtons(b)
	if e.onChange != nil {
		e.onChange()
	}
}

// placeOf returns tool id's place and its index among the tools there.
func (e *fbWheelEditor) placeOf(id string) (floatball.ButtonVisibility, int) {
	for _, vis := range []floatball.ButtonVisibility{floatball.VisWheel, floatball.VisMoreTools, floatball.VisHidden} {
		if i := slices.Index(e.ids(vis), id); i >= 0 {
			return vis, i
		}
	}
	return floatball.VisHidden, 0
}

func (e *fbWheelEditor) showToolMenu(win *host.Window, id string, at image.Point) {
	vis, idx := e.placeOf(id)
	count := len(e.ids(vis))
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

// tip names tool id for its tooltip, with its hotkey.
func (e *fbWheelEditor) tip(id string) (string, string) {
	sc := ""
	if e.shortcut != nil {
		sc = e.shortcut(id)
	}
	return floatball.ToolLabel(id), sc
}

func (e *fbWheelEditor) onBall(x, y float32) bool { return e.main.OnBall(x, y) || e.more.OnBall(x, y) }

func (e *fbWheelEditor) HandleEvent(win *host.Window, ev host.Event, th *theme.Theme) (bool, bool) {
	x, y := ev.X, ev.Y
	p := gfx.Point{X: x, Y: y}
	switch ev.Kind {
	case host.EventMouseMove:
		if e.pressed() {
			if !e.follow(p) {
				return true, false
			}
			e.drop = e.dropAt(e.press, x, y)
			win.SetCursor(host.CursorSizeAll)
			return true, true
		}
		id, r, ok := e.toolAt(x, y)
		c, d := e.hover(win, p, id, r, ok, e.tip)
		if !c && e.bounds.Contains(x, y) && e.onBall(x, y) {
			win.SetCursor(host.CursorHand)
		}
		return c, d

	case host.EventMouseLeave:
		if !e.dragging {
			return false, e.setHot(win, "", gfx.Rect{}, e.tip)
		}

	case host.EventMouseDown:
		if !e.bounds.Contains(x, y) {
			return false, false
		}
		widget.HidePopupTooltip()
		id, _, ok := e.toolAt(x, y)
		if !ok {
			if ev.Button == host.ButtonRight && e.onBall(x, y) {
				e.showBallMenu(win, host.CursorPos())
			}
			return true, false
		}
		switch ev.Button {
		case host.ButtonRight:
			e.showToolMenu(win, id, host.CursorPos())
			return true, true
		case host.ButtonLeft:
			e.begin(win, id, p)
			return true, true
		}

	case host.EventMouseUp:
		if ev.Button != host.ButtonLeft || !e.pressed() {
			return false, false
		}
		id, dragged := e.end(win)
		e.drop = fbDrop{}
		if dragged {
			switch d := e.dropAt(id, x, y); {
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

// reset drops a press or drag and the hover, as when the pointer was taken away.
func (e *fbWheelEditor) reset(win *host.Window) {
	e.clear(win)
	e.drop = fbDrop{}
}
