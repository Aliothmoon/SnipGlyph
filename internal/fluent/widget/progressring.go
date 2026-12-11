//go:build windows

package widget

import (
	"math"
	"time"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
)

// ProgressRing is the Fluent 2 indeterminate progress ring: an arc that spins while it
// stretches and shrinks, shown while work of unknown length runs.
type ProgressRing struct {
	Bounds    gfx.Rect  // the ring is centred in Bounds, as large as fits
	Accent    gfx.Color // zero uses the theme accent
	Thickness float32   // zero derives the stroke width from the ring size

	startTime time.Time
}

const (
	ringCycle    = 1500 * time.Millisecond // one stretch and shrink of the arc
	ringTurn     = 2000 * time.Millisecond // one full turn of the whole ring
	ringMaxSweep = 270.0                   // degrees the head of the arc runs ahead of its tail
	ringMinSweep = 12.0                    // degrees the arc never shrinks below
)

// Draw renders the ring and reports whether it needs another frame.
func (p *ProgressRing) Draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	size := min(p.Bounds.W, p.Bounds.H)
	if size <= 0 {
		return false
	}
	pal := th.Palette
	col := p.Accent
	if col.A == 0 {
		col = pal.Accent
	}
	thick := p.Thickness
	if thick <= 0 {
		thick = min(6, max(2, size/10))
	}
	cx, cy := p.Bounds.X+p.Bounds.W*0.5, p.Bounds.Y+p.Bounds.H*0.5
	r := (size - thick) * 0.5
	c.StrokeCircle(cx, cy, r, pal.StrokeStrong.WithAlpha(0.35), thick)

	if th.ReducedMotion {
		// A still quarter arc, as the progress bar shows a still segment.
		drawRingArc(c, cx, cy, r, 0, 90, col, thick)
		return false
	}
	if p.startTime.IsZero() {
		p.startTime = now
	}
	elapsed := now.Sub(p.startTime)
	n, f := math.Modf(float64(elapsed) / float64(ringCycle))
	// The head runs ahead in the first half of a cycle and the tail catches up in the
	// second; each cycle starts where the last one's tail stopped, so the arc never jumps.
	head := ringMaxSweep * easeInOutCubic(min(1, f*2))
	tail := ringMaxSweep * easeInOutCubic(max(0, f*2-1))
	spin := 360 * float64(elapsed) / float64(ringTurn)
	drawRingArc(c, cx, cy, r, spin+n*ringMaxSweep+tail, ringMinSweep+head-tail, col, thick)
	return true
}

func easeInOutCubic(t float64) float64 {
	if t < 0.5 {
		return 4 * t * t * t
	}
	u := 2*t - 2
	return 1 + u*u*u/2
}

// drawRingArc strokes the arc of the circle (cx, cy, r) that starts start degrees clockwise
// from 12 o'clock and runs clockwise for sweep degrees, with round caps.
func drawRingArc(c *gfx.Canvas, cx, cy, r float32, start, sweep float64, col gfx.Color, thick float32) {
	fac := c.D2DFactory()
	if fac == nil {
		return
	}
	geo, err := fac.CreatePathGeometry()
	if err != nil {
		return
	}
	defer com.Release(&geo)
	sink, err := geo.Open()
	if err != nil {
		return
	}
	at := func(deg float64) com.D2D1_POINT_2F {
		s, co := math.Sincos(deg * math.Pi / 180)
		return com.D2D1_POINT_2F{X: cx + r*float32(s), Y: cy - r*float32(co)}
	}
	arcSize := com.D2D1_ARC_SIZE_SMALL
	if sweep > 180 {
		arcSize = com.D2D1_ARC_SIZE_LARGE
	}
	sink.BeginFigure(at(start), com.D2D1_FIGURE_BEGIN_HOLLOW)
	sink.AddArc(&com.D2D1_ARC_SEGMENT{
		Point:          at(start + sweep),
		Size:           com.D2D1_SIZE_F{Width: r, Height: r},
		SweepDirection: com.D2D1_SWEEP_DIRECTION_CLOCKWISE,
		ArcSize:        arcSize,
	})
	sink.EndFigure(com.D2D1_FIGURE_END_OPEN)
	sink.Close()
	com.Release(&sink)
	c.DrawPath(geo, col, thick, false)
}
