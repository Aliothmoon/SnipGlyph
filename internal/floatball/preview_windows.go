//go:build windows

package floatball

import (
	"image"
	"math"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
)

// WheelPreview is a wheel DrawWheelPreview drew: where its slices are, in canvas DIPs.
type WheelPreview struct {
	Layout WheelLayout
	IDs    []string // empty for a wheel shown with nothing in it
	scale  float32
}

func (p WheelPreview) pt(x, y float32) image.Point {
	return image.Pt(int(math.Round(float64(x))), int(math.Round(float64(y))))
}

// Center is the ball's middle.
func (p WheelPreview) Center() gfx.Point {
	return gfx.Point{X: float32(p.Layout.Center.X), Y: float32(p.Layout.Center.Y)}
}

// SlotAt returns the slice under (x, y), or -1.
func (p WheelPreview) SlotAt(x, y float32) int {
	if i := p.Layout.SlotAt(p.pt(x, y)); i < len(p.IDs) {
		return i
	}
	return -1
}

// InsertAt returns where a tool dropped at (x, y) would go among the slices, and whether
// (x, y) is over the rings; over a wheel shown empty it is the first place.
func (p WheelPreview) InsertAt(x, y float32) (int, bool) {
	i, ok := p.Layout.InsertAt(p.pt(x, y))
	return min(i, len(p.IDs)), ok
}

// OnBall reports whether (x, y) is on the ball.
func (p WheelPreview) OnBall(x, y float32) bool {
	return p.Layout.dist(p.pt(x, y)) <= float64(BallDIP)/2*float64(p.scale)
}

// SliceRect is a square round slice i's icon.
func (p WheelPreview) SliceRect(i int) gfx.Rect {
	s := p.Layout.Slots[i]
	r := float32(p.Layout.ButtonR)
	return gfx.Rect{X: float32(s.X) - r, Y: float32(s.Y) - r, W: 2 * r, H: 2 * r}
}

// InsertMark returns the ends of the line marking a slice put before slot i.
func (p WheelPreview) InsertMark(i int) (x0, y0, x1, y1 float32) {
	if len(p.IDs) == 0 {
		i = 0
	}
	r, deg := p.Layout.SliceEdge(min(i, len(p.Layout.Slots)))
	c := p.Center()
	x0, y0 = polar32(c.X, c.Y, float32(r.Inner), deg)
	x1, y1 = polar32(c.X, c.Y, float32(r.Outer), deg)
	return
}

// WheelPreviewRadius returns how far from the ball's middle the wheel of n slices reaches at
// scale sc, with room all round it.
func WheelPreviewRadius(n int, sc float32) float32 {
	room := image.Rect(-1000, -1000, 1000, 1000)
	return float32(LayoutWheel(image.Point{}, max(1, n), room, float64(sc)).OuterEdge())
}

// WheelPreviewStyle tunes a wheel preview for an editor.
type WheelPreviewStyle struct {
	Hot     string // the tool under the pointer
	Ghost   string // the tool being dragged: drawn faint where it is
	BallHot bool   // a tool dragged over the ball would become its quick action
}

// DrawWheelPreview draws the ball with quick as its quick action and, round it, a wheel of
// the tools ids, as the floating ball shows them, centred at (cx, cy) at scale sc. A wheel
// without tools shows an empty ring.
func DrawWheelPreview(cv *gfx.Canvas, th *theme.Theme, cx, cy, sc float32, ids []string, quick string, st WheelPreviewStyle) WheelPreview {
	pal := th.Palette
	room := image.Rect(-100000, -100000, 100000, 100000)
	c := image.Pt(int(math.Round(float64(cx))), int(math.Round(float64(cy))))
	l := LayoutWheel(c, max(1, len(ids)), room, float64(sc))
	pv := WheelPreview{Layout: l, IDs: ids, scale: sc}
	fx, fy := float32(c.X), float32(c.Y)
	radii := func(r Ring) (float32, float32) { return float32(r.Inner), float32(r.Outer) }
	paintRingShadows(cv, l, fx, fy, radii, 1)
	if len(ids) == 0 {
		in, out := radii(l.Rings[0])
		fillRing(cv, fx, fy, in, out, 0, 360, pal.Flyout.WithAlpha(0.45))
	}
	for i, id := range ids {
		fill, fg := pal.Flyout.WithAlpha(1), pal.Ink
		switch {
		case id == st.Ghost:
			fill, fg = fill.WithAlpha(0.35), fg.WithAlpha(0.3)
		case id == st.Hot:
			fill, fg = pal.Accent, pal.OnAccent
		case id == quick:
			fg = pal.Accent
		}
		in, out := radii(l.RingOf(i))
		paintSlice(cv, l, i, fx, fy, in, out, sc, ToolIcon(id), fill, fg, 1)
	}
	paintBall(cv, fx, fy, sc, quick, 0, pal)
	if st.BallHot {
		cv.StrokeCircle(fx, fy, float32(BallDIP)/2*sc+3, pal.Accent, 2)
	}
	return pv
}

// DrawToolChip draws tool id as a round chip of diameter d centred at (cx, cy), the way a
// wheel shows tools; faint when faded, accent when hot.
func DrawToolChip(cv *gfx.Canvas, th *theme.Theme, cx, cy, d float32, id string, hot, faded bool) {
	pal := th.Palette
	fill, fg := pal.Flyout.WithAlpha(1), pal.Ink
	if hot {
		fill, fg = pal.Accent, pal.OnAccent
	}
	if faded {
		fill, fg = fill.WithAlpha(0.35), fg.WithAlpha(0.3)
	}
	cv.FillCircle(cx, cy+1, d/2, gfx.RGBA(0, 0, 0, 0.18))
	cv.FillCircle(cx, cy, d/2, fill)
	s := d * 0.5
	icons.Draw(cv, ToolIcon(id), gfx.Rect{X: cx - s/2, Y: cy - s/2, W: s, H: s}, fg)
}
