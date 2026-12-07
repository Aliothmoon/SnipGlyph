//go:build windows

package widget

import (
	"time"

	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
)

// Tooltip implements Argus's 500ms stationary-pointer tooltip overlay that
// dismisses immediately on any keypress, click, scroll, or leave.
type Tooltip struct {
	text    string
	anchor  gfx.Rect
	armedAt time.Time
	shown   bool
	fade    motion.FloatTween
}

func (t *Tooltip) SetTarget(text string, anchor gfx.Rect, now time.Time) {
	if text == "" {
		t.Dismiss()
		return
	}
	if text == t.text && anchor == t.anchor {
		return
	}
	t.text = text
	t.anchor = anchor
	t.armedAt = now
	t.shown = false
	t.fade.SetImmediate(0)
}

func (t *Tooltip) Dismiss() {
	t.text = ""
	t.shown = false
	t.fade.SetImmediate(0)
}

func (t *Tooltip) Draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	if t.text == "" {
		return false
	}
	if !t.shown {
		if now.Sub(t.armedAt) < motion.DurTooltipDelay {
			// Still counting down to 500ms; caller wakes on hover/frame if needed.
			return false
		}
		t.shown = true
		t.fade.To(1, 100*time.Millisecond, motion.FluentDecel, th.ReducedMotion)
	}
	op, anim := t.fade.Sample(now)
	if op <= 0.01 {
		return anim
	}

	pal := th.Palette
	st := gfx.TextStyle{Family: th.FontSans, Size: 12, VAlign: gfx.VAlignCenter}
	tw, tht := c.Device().MeasureText(t.text, st, 240, 40)
	bw := tw + 16
	bh := max(24, tht+10)

	bx := t.anchor.X + (t.anchor.W-bw)*0.5
	by := t.anchor.Bottom() + 6
	if bx < 8 {
		bx = 8
	}
	if bx+bw > c.Width()-8 {
		bx = c.Width() - bw - 8
	}
	if by+bh > c.Height()-8 {
		by = t.anchor.Y - bh - 6
	}
	br := gfx.Rect{X: bx, Y: by, W: bw, H: bh}
	c.FillRoundedRect(br, 6, pal.TooltipBg.MulAlpha(op))
	c.StrokeRoundedRect(br, 6, pal.StrokeStrong.MulAlpha(op), 1)
	c.DrawText(t.text, br.Inset(8, 0), st, pal.Ink.MulAlpha(op))
	return anim
}
