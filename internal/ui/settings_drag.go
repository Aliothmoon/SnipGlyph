//go:build windows

package ui

import (
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

// dragTrack is the pointer state of an editor whose items are dragged about (the screenshot
// toolbar's and the floating ball's): the item hovered, with its tooltip; the item the left
// button went down on; and whether that press has become a drag. An editor embeds it and
// supplies the geometry: which item is where, and where a dragged one would land.
type dragTrack struct {
	bounds   gfx.Rect
	hot      string
	press    string // the item the left button went down on
	pressAt  gfx.Point
	dragging bool
	at       gfx.Point // the pointer, while dragging
}

func (t *dragTrack) pressed() bool              { return t.press != "" }
func (t *dragTrack) hovering() bool             { return t.hot != "" }
func (t *dragTrack) contains(x, y float32) bool { return t.bounds.Contains(x, y) }

// ghost is the item being dragged, which the preview draws faint where it was; "" if none.
func (t *dragTrack) ghost() string {
	if t.dragging {
		return t.press
	}
	return ""
}

// setHot marks item id, over r, as hovered and shows its tooltip (tip names it); "" clears
// the hover. It reports whether anything changed.
func (t *dragTrack) setHot(win *host.Window, id string, r gfx.Rect, tip func(id string) (label, hint string)) bool {
	if id == t.hot {
		return false
	}
	t.hot = id
	if id == "" || t.dragging {
		widget.HidePopupTooltip()
		return true
	}
	label, hint := tip(id)
	widget.ShowPopupTooltip(win.ClientRectToScreen(r), label, hint)
	return true
}

// hover follows the pointer at p while no button is down: item id (over r) is under it when
// ok. It consumes the move when over an item.
func (t *dragTrack) hover(win *host.Window, p gfx.Point, id string, r gfx.Rect, ok bool, tip func(string) (string, string)) (consumed, dirty bool) {
	if !ok || !t.bounds.Contains(p.X, p.Y) {
		return false, t.setHot(win, "", gfx.Rect{}, tip)
	}
	win.SetCursor(host.CursorHand)
	return true, t.setHot(win, id, r, tip)
}

// begin starts a press of item id at p, taking the pointer until it ends.
func (t *dragTrack) begin(win *host.Window, id string, p gfx.Point) {
	widget.HidePopupTooltip()
	t.press, t.pressAt, t.dragging = id, p, false
	win.SetCapture()
}

// follow moves a press to p: once the pointer has gone 4 DIP it is a drag, and the hover and
// tooltip go. It reports whether the press is a drag.
func (t *dragTrack) follow(p gfx.Point) bool {
	if !t.dragging && (abs32(p.X-t.pressAt.X) > 4 || abs32(p.Y-t.pressAt.Y) > 4) {
		t.dragging = true
		t.hot = ""
		widget.HidePopupTooltip()
	}
	if t.dragging {
		t.at = p
	}
	return t.dragging
}

// end finishes the press and returns its item and whether it was dragged, for the editor to
// drop it. The pointer is let go last: releasing the capture reports its loss at once, which
// resets whatever press is still recorded.
func (t *dragTrack) end(win *host.Window) (id string, dragged bool) {
	id, dragged = t.press, t.dragging
	t.press, t.dragging = "", false
	win.ReleaseCapture()
	return id, dragged
}

// clear drops a press or drag and the hover, as when the pointer was taken away.
func (t *dragTrack) clear(win *host.Window) {
	pressed, hovering := t.pressed(), t.hovering()
	t.hot, t.press, t.dragging = "", "", false
	if hovering {
		widget.HidePopupTooltip()
	}
	if pressed && win != nil {
		win.ReleaseCapture()
	}
}

// hiddenTray is the tray under a drag editor's preview holding the hidden items: a grid of
// chips, pitch apart, that items are dragged into to hide them.
type hiddenTray struct {
	rect        gfx.Rect
	chip, pitch float32
}

const (
	trayGap  = float32(18) // between the preview and the tray's title
	trayHead = float32(20) // the title's height
)

func (t hiddenTray) cols(w float32) int { return max(1, int((w-12)/t.pitch)) }

// height returns the height of a tray w wide holding n chips.
func (t hiddenTray) height(w float32, n int) float32 {
	cols := t.cols(w)
	return 12 + float32(max(1, (n+cols-1)/cols))*t.pitch
}

// cell returns the rect of chip i of a tray laid out at t.rect.
func (t hiddenTray) cell(i int) gfx.Rect {
	cols := t.cols(t.rect.W)
	return gfx.Rect{X: t.rect.X + 6 + float32(i%cols)*t.pitch, Y: t.rect.Y + 6 + float32(i/cols)*t.pitch, W: t.chip, H: t.chip}
}

// layoutAt places a tray holding n chips with its title at (x, y), w wide, and returns it.
func (t hiddenTray) layoutAt(x, y, w float32, n int) hiddenTray {
	t.rect = gfx.Rect{X: x, Y: y + trayHead, W: w, H: t.height(w, n)}
	return t
}

// drawFrame draws the tray's title, its frame (tinted when a drag would drop into it) and,
// when it holds nothing, a hint to drag items there.
func (t hiddenTray) drawFrame(c *gfx.Canvas, th *theme.Theme, title, empty string, n int, target bool) {
	pal := th.Palette
	c.DrawText(title, gfx.Rect{X: t.rect.X, Y: t.rect.Y - trayHead, W: t.rect.W, H: trayHead},
		gfx.TextStyle{Family: th.FontSans, Size: 12, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink2)
	fill := pal.Layer
	if target {
		fill = pal.Accent.WithAlpha(0.08)
	}
	c.FillRoundedRect(t.rect, 8, fill)
	c.StrokeRoundedRect(t.rect, 8, pal.StrokeStrong, 1)
	if n == 0 {
		c.DrawText(empty, t.rect, gfx.TextStyle{Family: th.FontSans, Size: 12, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.Ink3)
	}
}

// insertAt returns where among cells (in reading order) an item let go at p goes, and the
// insertion mark there.
func (t hiddenTray) insertAt(cells []gfx.Rect, p gfx.Point) (int, gfx.Rect) {
	i := 0
	for i < len(cells) {
		c := cells[i]
		if c.Y > p.Y || (c.Bottom() > p.Y && c.X+c.W/2 > p.X) {
			break
		}
		i++
	}
	switch {
	case i < len(cells):
		return i, gfx.Rect{X: cells[i].X - 3, Y: cells[i].Y, W: 2, H: cells[i].H}
	case len(cells) > 0:
		l := cells[len(cells)-1]
		return i, gfx.Rect{X: l.Right() + 1, Y: l.Y, W: 2, H: l.H}
	}
	return 0, gfx.Rect{X: t.rect.X + 6, Y: t.rect.Y + 6, W: 2, H: t.chip}
}

func abs32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}
