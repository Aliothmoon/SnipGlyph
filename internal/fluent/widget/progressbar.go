//go:build windows

package widget

import (
	"math"
	"time"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
)

// ProgressBar is a Windows 11 Fluent 2 determinate/indeterminate GPU progress indicator.
type ProgressBar struct {
	Progress      float32   // 0..1 when determinate
	Indeterminate bool      // true for animated travelling pulse
	Accent        gfx.Color // optional override; zero uses theme Accent
	Bounds        gfx.Rect

	startTime time.Time
}

// NewProgressBar constructs a determinate ProgressBar.
func NewProgressBar() *ProgressBar {
	return &ProgressBar{startTime: time.Now()}
}

// Draw renders the progress bar and returns true when continuous animation frames are required.
func (p *ProgressBar) Draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	if p.Bounds.Empty() {
		return false
	}
	pal := th.Palette
	col := p.Accent
	if col.A == 0 {
		col = pal.Accent
	}

	barH := min(float32(4), max(float32(2), p.Bounds.H))
	barY := p.Bounds.Y + (p.Bounds.H-barH)*0.5
	track := gfx.Rect{X: p.Bounds.X, Y: barY, W: p.Bounds.W, H: barH}
	rad := barH * 0.5
	c.FillRoundedRect(track, rad, pal.StrokeStrong.WithAlpha(0.35))

	if p.Indeterminate {
		if p.startTime.IsZero() {
			p.startTime = now
		}
		if th.ReducedMotion {
			// Gentle static centered segment under reduced motion.
			segW := track.W * 0.35
			c.FillRoundedRect(gfx.Rect{X: track.X + (track.W-segW)*0.5, Y: barY, W: segW, H: barH}, rad, col)
			return false
		}
		elapsed := float64(now.Sub(p.startTime).Milliseconds()) / 1400.0
		t := float32(elapsed - math.Floor(elapsed))
		// Ease-in-out pulse travel across track width
		segW := track.W * (0.22 + 0.16*float32(math.Sin(float64(t)*math.Pi)))
		x0 := track.X - segW + (track.W+segW)*t
		c.PushClip(track)
		c.FillRoundedRect(gfx.Rect{X: x0, Y: barY, W: segW, H: barH}, rad, col)
		c.PopClip()
		return true
	}

	frac := p.Progress
	if frac < 0 {
		frac = 0
	} else if frac > 1 {
		frac = 1
	}
	if frac > 0.001 {
		fillW := max(barH, track.W*frac)
		if fillW > track.W {
			fillW = track.W
		}
		c.FillRoundedRect(gfx.Rect{X: track.X, Y: barY, W: fillW, H: barH}, rad, col)
	}
	return false
}
