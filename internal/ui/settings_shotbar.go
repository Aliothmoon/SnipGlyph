//go:build windows

package ui

import (
	"image"
	"slices"
	"time"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/capture/shotbar"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
)

// shotbarEditor edits the screenshot toolbar on a preview drawn as the real one is: drag a
// button along the bar, into the More menu open beneath it, or into the tray of hidden
// buttons; or right-click one to pick its place.
type shotbarEditor struct {
	items    []shotbar.Item
	onChange func() // after the user changed items

	bounds gfx.Rect
	sc     float32 // the preview's scale: 1, or less to fit

	// Where the last frame put things.
	pv    capture.ToolbarPreview
	trayR gfx.Rect
	chips []capture.PreviewButton

	hot      string
	press    string // the button the left button went down on
	pressAt  gfx.Point
	dragging bool
	at       gfx.Point // the pointer, while dragging
	drop     shotbarDrop
}

// shotbarDrop is where a dragged button would land.
type shotbarDrop struct {
	ok    bool
	place shotbar.Place
	index int      // before this button of place (not counting the dragged one)
	caret gfx.Rect // the insertion mark
}

const (
	sbPad      = float32(16)
	sbTrayGap  = float32(18)
	sbTrayHead = float32(20)
	sbChip     = float32(30)
)

func (e *shotbarEditor) scaleFor(w float32) float32 {
	barW, _, _, _ := capture.ToolbarPreviewSize(e.items, 1)
	return min(1, max(0.5, (w-2*sbPad)/barW))
}

// trayCols returns how many hidden buttons a row of the tray holds in width w at scale sc.
func trayCols(w, sc float32) int { return max(1, int((w-2*sbPad-12)/((sbChip+4)*sc))) }

func (e *shotbarEditor) trayHeight(w, sc float32) float32 {
	n := len(shotbar.IDs(e.items, shotbar.Hidden))
	rows := max(1, (n+trayCols(w, sc)-1)/trayCols(w, sc))
	return 12 + float32(rows)*(sbChip+4)*sc
}

func (e *shotbarEditor) BlockHeight(w float32) float32 {
	sc := e.scaleFor(w)
	_, barH, _, menuH := capture.ToolbarPreviewSize(e.items, sc)
	return sbPad + barH + 6*sc + menuH + sbTrayGap + sbTrayHead + e.trayHeight(w, sc) + sbPad
}

func (e *shotbarEditor) SetBounds(r gfx.Rect) {
	e.bounds = r
	e.sc = e.scaleFor(r.W)
}

func (e *shotbarEditor) Draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	pal := th.Palette
	sc := e.sc
	ghost := ""
	if e.dragging {
		ghost = e.press
	}
	x, y := e.bounds.X+sbPad, e.bounds.Y+sbPad
	e.pv = capture.DrawToolbarPreview(c, th, e.items, x, y, sc, capture.PreviewStyle{Hot: e.hot, Ghost: ghost})

	// The hidden buttons' tray.
	ty := max(e.pv.Bar.Bottom(), e.pv.Menu.Bottom()) + sbTrayGap
	c.DrawText(i18n.Tr("隐藏的按钮（快捷键仍然可用）"), gfx.Rect{X: x, Y: ty, W: e.bounds.W - 2*sbPad, H: sbTrayHead},
		gfx.TextStyle{Family: th.FontSans, Size: 12, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink2)
	e.trayR = gfx.Rect{X: x, Y: ty + sbTrayHead, W: e.bounds.W - 2*sbPad, H: e.trayHeight(e.bounds.W, sc)}
	trayFill := pal.Layer
	if e.dragging && e.drop.ok && e.drop.place == shotbar.Hidden {
		trayFill = pal.Accent.WithAlpha(0.08)
	}
	c.FillRoundedRect(e.trayR, 8, trayFill)
	c.StrokeRoundedRect(e.trayR, 8, pal.StrokeStrong, 1)
	e.chips = e.chips[:0]
	cols := trayCols(e.bounds.W, sc)
	hidden := shotbar.IDs(e.items, shotbar.Hidden)
	for i, id := range hidden {
		r := gfx.Rect{
			X: e.trayR.X + 6 + float32(i%cols)*(sbChip+4)*sc,
			Y: e.trayR.Y + 6 + float32(i/cols)*(sbChip+4)*sc,
			W: sbChip * sc, H: sbChip * sc,
		}
		capture.DrawToolbarButton(c, th, r, id, sc, e.hot == id, true, ghost == id)
		e.chips = append(e.chips, capture.PreviewButton{ID: id, Rect: r})
	}
	if len(hidden) == 0 {
		c.DrawText(i18n.Tr("把按钮拖到这里即可隐藏"), e.trayR, gfx.TextStyle{Family: th.FontSans, Size: 12, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.Ink3)
	}

	if e.dragging {
		if e.drop.ok {
			c.FillRoundedRect(e.drop.caret, 1, pal.Accent)
		}
		s := sbChip * sc
		capture.DrawToolbarButton(c, th, gfx.Rect{X: e.at.X - s/2, Y: e.at.Y - s/2, W: s, H: s}, e.press, sc, true, true, false)
	}
	return false
}

// buttonAt returns the button at p and its place, if any.
func (e *shotbarEditor) buttonAt(p gfx.Point) (string, gfx.Rect, bool) {
	for _, list := range [][]capture.PreviewButton{e.pv.Buttons, e.pv.MenuRows, e.chips} {
		for _, b := range list {
			if b.Rect.Contains(p.X, p.Y) {
				return b.ID, b.Rect, true
			}
		}
	}
	return "", gfx.Rect{}, false
}

// dropAt works out where the dragged button would land if let go at p.
func (e *shotbarEditor) dropAt(p gfx.Point) shotbarDrop {
	id := e.press
	sc := e.sc
	others := func(list []capture.PreviewButton) []capture.PreviewButton {
		var out []capture.PreviewButton
		for _, b := range list {
			if b.ID == id {
				continue
			}
			if n := len(out); n > 0 && out[n-1].ID == b.ID { // a tool group's further rows
				out[n-1].Rect.H = b.Rect.Bottom() - out[n-1].Rect.Y
				continue
			}
			out = append(out, b)
		}
		return out
	}
	bar := e.pv.Bar
	if (gfx.Rect{X: bar.X, Y: bar.Y - 8*sc, W: bar.W, H: bar.H + 16*sc}).Contains(p.X, p.Y) {
		bs := others(e.pv.Buttons)
		i := 0
		for i < len(bs) && bs[i].Rect.X+bs[i].Rect.W/2 < p.X {
			i++
		}
		cx := bar.X + 6*sc
		switch {
		case i < len(bs):
			cx = bs[i].Rect.X - 1*sc
		case len(bs) > 0:
			cx = bs[len(bs)-1].Rect.Right() + 1*sc
		}
		return shotbarDrop{ok: true, place: shotbar.OnBar, index: i, caret: gfx.Rect{X: cx - 1, Y: bar.Y + 6*sc, W: 2, H: bar.H - 12*sc}}
	}
	if id == shotbar.More {
		return shotbarDrop{}
	}
	if m := e.pv.Menu; m.Contains(p.X, p.Y) {
		rs := others(e.pv.MenuRows)
		i := 0
		for i < len(rs) && rs[i].Rect.Y+rs[i].Rect.H/2 < p.Y {
			i++
		}
		cy := m.Y + 5*sc
		switch {
		case i < len(rs):
			cy = rs[i].Rect.Y
		case len(rs) > 0:
			cy = rs[len(rs)-1].Rect.Bottom()
		}
		return shotbarDrop{ok: true, place: shotbar.InMore, index: i, caret: gfx.Rect{X: m.X + 8*sc, Y: cy - 1, W: m.W - 16*sc, H: 2}}
	}
	if t := e.trayR; t.Contains(p.X, p.Y) {
		cs := others(e.chips)
		i := 0
		for i < len(cs) {
			c := cs[i].Rect
			if c.Y > p.Y || (c.Bottom() > p.Y && c.X+c.W/2 > p.X) {
				break
			}
			i++
		}
		var caret gfx.Rect
		switch {
		case i < len(cs):
			caret = gfx.Rect{X: cs[i].Rect.X - 3, Y: cs[i].Rect.Y, W: 2, H: cs[i].Rect.H}
		case len(cs) > 0:
			l := cs[len(cs)-1].Rect
			caret = gfx.Rect{X: l.Right() + 1, Y: l.Y, W: 2, H: l.H}
		default:
			caret = gfx.Rect{X: t.X + 6, Y: t.Y + 6, W: 2, H: sbChip * sc}
		}
		return shotbarDrop{ok: true, place: shotbar.Hidden, index: i, caret: caret}
	}
	return shotbarDrop{}
}

func (e *shotbarEditor) apply(items []shotbar.Item) {
	if slices.Equal(items, e.items) {
		return
	}
	e.items = items
	if e.onChange != nil {
		e.onChange()
	}
}

func (e *shotbarEditor) placeOf(id string) (shotbar.Place, int) {
	n := 0
	for _, it := range e.items {
		if it.ID == id {
			for _, o := range e.items {
				if o.ID == id {
					break
				}
				if o.Place == it.Place {
					n++
				}
			}
			return it.Place, n
		}
	}
	return shotbar.OnBar, 0
}

// showMenu opens the right-click menu of button id at screen point at.
func (e *shotbarEditor) showMenu(win *host.Window, id string, at image.Point) {
	place, idx := e.placeOf(id)
	count := len(shotbar.IDs(e.items, place))
	moveTo := func(p shotbar.Place, before int) func() {
		return func() {
			e.apply(shotbar.Move(e.items, id, p, before))
			win.Invalidate()
		}
	}
	earlier, later := i18n.Tr("左移"), i18n.Tr("右移")
	if place == shotbar.InMore {
		earlier, later = i18n.Tr("上移"), i18n.Tr("下移")
	}
	items := []widget.MenuItem{
		{Text: i18n.Tr("放到工具栏"), Checked: place == shotbar.OnBar, Disabled: place == shotbar.OnBar, OnClick: moveTo(shotbar.OnBar, 1<<30)},
		{Text: i18n.Tr("放进“更多”"), Checked: place == shotbar.InMore, Disabled: place == shotbar.InMore || !shotbar.CanPlace(id, shotbar.InMore), OnClick: moveTo(shotbar.InMore, 1<<30)},
		{Text: i18n.Tr("隐藏"), Checked: place == shotbar.Hidden, Disabled: place == shotbar.Hidden || !shotbar.CanPlace(id, shotbar.Hidden), OnClick: moveTo(shotbar.Hidden, 1<<30)},
		{Separator: true},
		{Text: earlier, Disabled: idx == 0, OnClick: moveTo(place, idx-1)},
		{Text: later, Disabled: idx >= count-1, OnClick: moveTo(place, idx+1)},
	}
	_ = widget.ShowPopupMenu(at, items, nil)
}

func (e *shotbarEditor) setHot(win *host.Window, id string, r gfx.Rect) {
	if id == e.hot {
		return
	}
	e.hot = id
	if id == "" || e.dragging {
		widget.HidePopupTooltip()
		return
	}
	_, label := capture.ToolbarItemLook(id)
	a, b := win.ClientDIPToScreen(r.X, r.Y), win.ClientDIPToScreen(r.Right(), r.Bottom())
	widget.ShowPopupTooltip(image.Rectangle{Min: a, Max: b}, label, i18n.Tr("拖动或右键调整"))
}

func (e *shotbarEditor) HandleEvent(win *host.Window, ev host.Event, th *theme.Theme) (bool, bool) {
	p := gfx.Point{X: ev.X, Y: ev.Y}
	switch ev.Kind {
	case host.EventMouseMove:
		if e.press != "" {
			if !e.dragging && (abs32(p.X-e.pressAt.X) > 4 || abs32(p.Y-e.pressAt.Y) > 4) {
				e.dragging = true
				e.hot = ""
				widget.HidePopupTooltip()
			}
			if e.dragging {
				e.at = p
				e.drop = e.dropAt(p)
				win.SetCursor(host.CursorSizeAll)
				return true, true
			}
			return true, false
		}
		id, r, ok := e.buttonAt(p)
		if !e.bounds.Contains(p.X, p.Y) || !ok {
			if e.hot != "" {
				e.setHot(win, "", gfx.Rect{})
				return false, true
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
		if !e.bounds.Contains(p.X, p.Y) {
			return false, false
		}
		id, _, ok := e.buttonAt(p)
		if !ok {
			return true, false
		}
		widget.HidePopupTooltip()
		if ev.Button == host.ButtonRight {
			e.showMenu(win, id, host.CursorPos())
			return true, true
		}
		if ev.Button == host.ButtonLeft {
			e.press, e.pressAt, e.dragging = id, p, false
			win.SetCapture()
			return true, true
		}

	case host.EventMouseUp:
		if ev.Button != host.ButtonLeft || e.press == "" {
			return false, false
		}
		// Done with the press before releasing the capture, which reports its loss at once.
		id, dragging := e.press, e.dragging
		e.press, e.dragging, e.drop = "", false, shotbarDrop{}
		win.ReleaseCapture()
		if dragging {
			if d := e.dropAt(p); d.ok {
				e.apply(shotbar.Move(e.items, id, d.place, d.index))
			}
		}
		return true, true
	}
	return false, false
}

func (e *shotbarEditor) pressed() bool              { return e.press != "" }
func (e *shotbarEditor) hovering() bool             { return e.hot != "" }
func (e *shotbarEditor) contains(x, y float32) bool { return e.bounds.Contains(x, y) }

// reset drops a press or drag and the hover, as when the pointer was taken away.
func (e *shotbarEditor) reset(win *host.Window) {
	pressed, hovering := e.pressed(), e.hovering()
	e.hot, e.press, e.dragging, e.drop = "", "", false, shotbarDrop{}
	if hovering {
		widget.HidePopupTooltip()
	}
	if pressed && win != nil {
		win.ReleaseCapture()
	}
}

func abs32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

func shotbarHeader() string { return i18n.Tr("截图工具栏") }

// OpenCaptureToolbarSettings opens settings at the screenshot toolbar's editor.
func (ws *Workspace) OpenCaptureToolbarSettings() {
	if ws.disposed {
		return
	}
	ws.OpenPage(PageSettings)
	ws.setP.showSection(catCapture, shotbarHeader())
}
