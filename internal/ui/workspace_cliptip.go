//go:build windows

package ui

import (
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

// Text cut short with an ellipsis can still be read in full: pages note such text while
// drawing, and hovering it shows the whole text in a tooltip.

type clippedText struct {
	r    gfx.Rect
	text string
}

// clipTips holds the clipped text of the last frame.
type clipTips struct{ items []clippedText }

func (t *clipTips) reset() { t.items = t.items[:0] }

// note records text drawn into r with style st when it does not fit; visible is the part
// of the page on screen (empty for no limit).
func (t *clipTips) note(text string, r, visible gfx.Rect, st gfx.TextStyle) {
	dev := host.Device()
	if text == "" || r.Empty() || dev == nil {
		return
	}
	st.Ellipsis = false
	if st.Wrap {
		if _, h := dev.MeasureText(text, st, r.W, 100000); h <= r.H+0.5 {
			return
		}
	} else if w, _ := dev.MeasureText(text, st, 100000, r.H); w <= r.W+0.5 {
		return
	}
	if !visible.Empty() {
		r = intersect(r, visible)
		if r.Empty() {
			return
		}
	}
	t.items = append(t.items, clippedText{r: r, text: text})
}

// at returns the clipped text under the pointer.
func (t *clipTips) at(x, y float32) (clippedText, bool) {
	for _, ct := range t.items {
		if ct.r.Contains(x, y) {
			return ct, true
		}
	}
	return clippedText{}, false
}

func intersect(a, b gfx.Rect) gfx.Rect {
	x0, y0 := max(a.X, b.X), max(a.Y, b.Y)
	x1, y1 := min(a.Right(), b.Right()), min(a.Bottom(), b.Bottom())
	if x1 <= x0 || y1 <= y0 {
		return gfx.Rect{}
	}
	return gfx.Rect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}
}
