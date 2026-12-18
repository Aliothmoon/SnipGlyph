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
	dragTrack
	items    []shotbar.Item
	hidden   []string // the hidden buttons' ids, kept with items
	onChange func()   // after the user changed items

	sc float32 // the preview's scale: 1, or less to fit

	// Where the last frame put things.
	pv    capture.ToolbarPreview
	tray  hiddenTray
	chips []capture.PreviewButton
	drop  shotbarDrop
}

// shotbarDrop is where a dragged button would land.
type shotbarDrop struct {
	ok    bool
	place shotbar.Place
	index int      // before this button of place (not counting the dragged one)
	caret gfx.Rect // the insertion mark
}

const (
	sbPad  = float32(16)
	sbChip = float32(30)
)

// setItems sets the buttons' places.
func (e *shotbarEditor) setItems(items []shotbar.Item) {
	e.items = items
	e.hidden = shotbar.IDs(items, shotbar.Hidden)
}

func (e *shotbarEditor) scaleFor(w float32) float32 {
	barW, _, _, _ := capture.ToolbarPreviewSize(e.items, 1)
	return min(1, max(0.5, (w-2*sbPad)/barW))
}

func (e *shotbarEditor) trayAt(sc float32) hiddenTray {
	return hiddenTray{chip: sbChip * sc, pitch: (sbChip + 4) * sc}
}

func (e *shotbarEditor) BlockHeight(w float32) float32 {
	sc := e.scaleFor(w)
	_, barH, _, menuH := capture.ToolbarPreviewSize(e.items, sc)
	return sbPad + barH + 6*sc + menuH + trayGap + trayHead + e.trayAt(sc).height(w-2*sbPad, len(e.hidden)) + sbPad
}

func (e *shotbarEditor) SetBounds(r gfx.Rect) {
	e.bounds = r
	e.sc = e.scaleFor(r.W)
}

func (e *shotbarEditor) Draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	sc := e.sc
	ghost := e.ghost()
	x, y := e.bounds.X+sbPad, e.bounds.Y+sbPad
	e.pv = capture.DrawToolbarPreview(c, th, e.items, x, y, sc, capture.PreviewStyle{Hot: e.hot, Ghost: ghost})

	// The hidden buttons' tray.
	e.tray = e.trayAt(sc).layoutAt(x, max(e.pv.Bar.Bottom(), e.pv.Menu.Bottom())+trayGap, e.bounds.W-2*sbPad, len(e.hidden))
	e.tray.drawFrame(c, th, i18n.Tr("隐藏的按钮（快捷键仍然可用）"), i18n.Tr("把按钮拖到这里即可隐藏"), len(e.hidden),
		e.dragging && e.drop.ok && e.drop.place == shotbar.Hidden)
	e.chips = e.chips[:0]
	for i, id := range e.hidden {
		r := e.tray.cell(i)
		capture.DrawToolbarButton(c, th, r, id, sc, e.hot == id, true, ghost == id)
		e.chips = append(e.chips, capture.PreviewButton{ID: id, Rect: r})
	}

	if e.dragging {
		if e.drop.ok {
			c.FillRoundedRect(e.drop.caret, 1, th.Palette.Accent)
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

// dropAt works out where button id, dragged, would land if let go at p.
func (e *shotbarEditor) dropAt(id string, p gfx.Point) shotbarDrop {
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
	if e.tray.rect.Contains(p.X, p.Y) {
		var cells []gfx.Rect
		for _, c := range e.chips {
			if c.ID != id {
				cells = append(cells, c.Rect)
			}
		}
		i, caret := e.tray.insertAt(cells, p)
		return shotbarDrop{ok: true, place: shotbar.Hidden, index: i, caret: caret}
	}
	return shotbarDrop{}
}

func (e *shotbarEditor) apply(items []shotbar.Item) {
	if slices.Equal(items, e.items) {
		return
	}
	e.setItems(items)
	if e.onChange != nil {
		e.onChange()
	}
}

// placeOf returns button id's place and its index among the items there.
func (e *shotbarEditor) placeOf(id string) (shotbar.Place, int) {
	i := slices.IndexFunc(e.items, func(it shotbar.Item) bool { return it.ID == id })
	if i < 0 {
		return shotbar.OnBar, 0
	}
	place, n := e.items[i].Place, 0
	for _, o := range e.items[:i] {
		if o.Place == place {
			n++
		}
	}
	return place, n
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

// tip names button id for its tooltip.
func (e *shotbarEditor) tip(id string) (string, string) {
	_, label := capture.ToolbarItemLook(id)
	return label, i18n.Tr("拖动或右键调整")
}

func (e *shotbarEditor) HandleEvent(win *host.Window, ev host.Event, th *theme.Theme) (bool, bool) {
	p := gfx.Point{X: ev.X, Y: ev.Y}
	switch ev.Kind {
	case host.EventMouseMove:
		if e.pressed() {
			if !e.follow(p) {
				return true, false
			}
			e.drop = e.dropAt(e.press, p)
			win.SetCursor(host.CursorSizeAll)
			return true, true
		}
		id, r, ok := e.buttonAt(p)
		return e.hover(win, p, id, r, ok, e.tip)

	case host.EventMouseLeave:
		if !e.dragging {
			return false, e.setHot(win, "", gfx.Rect{}, e.tip)
		}

	case host.EventMouseDown:
		if !e.bounds.Contains(p.X, p.Y) {
			return false, false
		}
		id, _, ok := e.buttonAt(p)
		if !ok {
			return true, false
		}
		switch ev.Button {
		case host.ButtonRight:
			widget.HidePopupTooltip()
			e.showMenu(win, id, host.CursorPos())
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
		e.drop = shotbarDrop{}
		if dragged {
			if d := e.dropAt(id, p); d.ok {
				e.apply(shotbar.Move(e.items, id, d.place, d.index))
			}
		}
		return true, true
	}
	return false, false
}

// reset drops a press or drag and the hover, as when the pointer was taken away.
func (e *shotbarEditor) reset(win *host.Window) {
	e.clear(win)
	e.drop = shotbarDrop{}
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
