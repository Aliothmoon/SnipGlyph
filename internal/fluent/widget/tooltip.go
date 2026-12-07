//go:build windows

package widget

import (
	"time"

	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

// Tooltip implements a stationary-pointer tooltip overlay with automatic
// stationary wakeup (no dead VSync timer!) and fast warm-scrub handoff.
type Tooltip struct {
	text       string
	shortcut   string
	anchor     gfx.Rect
	armedAt    time.Time
	lastShown  time.Time
	shown      bool
	gen        uint64
	fade       motion.FloatTween
	OnWake     func() // optional invalidation callback; falls back to global frame request
}

func (t *Tooltip) SetTarget(text string, anchor gfx.Rect, now time.Time) {
	t.SetTargetWithShortcut(text, "", anchor, now)
}

func (t *Tooltip) SetTargetWithShortcut(text, shortcut string, anchor gfx.Rect, now time.Time) {
	if text == "" {
		t.Dismiss()
		return
	}
	if text == t.text && shortcut == t.shortcut && anchor == t.anchor {
		return
	}
	warm := t.shown || (!t.lastShown.IsZero() && now.Sub(t.lastShown) < 320*time.Millisecond)
	t.text = text
	t.shortcut = shortcut
	t.anchor = anchor
	t.armedAt = now
	t.gen++
	gen := t.gen
	if warm {
		t.shown = true
		t.lastShown = now
		t.fade.SetImmediate(1)
		return
	}
	t.shown = false
	t.fade.SetImmediate(0)
	delay := motion.DurTooltipDelay
	wake := t.OnWake
	time.AfterFunc(delay+15*time.Millisecond, func() {
		host.Post(func() {
			if t.gen == gen && t.text != "" && !t.shown {
				if wake != nil {
					wake()
				}
			}
		})
	})
}

func (t *Tooltip) Dismiss() {
	if t.shown {
		t.lastShown = time.Now()
	}
	t.gen++
	t.text = ""
	t.shortcut = ""
	t.shown = false
	t.fade.SetImmediate(0)
}

func (t *Tooltip) Draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	if t.text == "" {
		return false
	}
	if !t.shown {
		if now.Sub(t.armedAt) < motion.DurTooltipDelay {
			return false
		}
		t.shown = true
		t.lastShown = now
		t.fade.To(1, 100*time.Millisecond, motion.FluentDecel, th.ReducedMotion)
	}
	op, anim := t.fade.Sample(now)
	if op <= 0.01 {
		return anim
	}

	pal := th.Palette
	st := gfx.TextStyle{Family: th.FontSans, Size: 12, VAlign: gfx.VAlignCenter}
	tw, tht := c.Device().MeasureText(t.text, st, 260, 40)
	var kw float32
	stKey := gfx.TextStyle{Family: th.FontMono, Size: 10.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}
	if t.shortcut != "" {
		kw, _ = c.Device().MeasureText(t.shortcut, stKey, 140, 24)
	}
	bw := tw + 16
	if kw > 0 {
		bw += kw + 16
	}
	bh := max(26, tht+10)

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
	c.DrawShadow(br, 6, op*0.5)
	c.FillRoundedRect(br, 6, pal.TooltipBg.MulAlpha(op))
	c.StrokeRoundedRect(br, 6, pal.StrokeStrong.MulAlpha(op), 1)
	if kw == 0 {
		c.DrawText(t.text, br.Inset(8, 0), st, pal.Ink.MulAlpha(op))
	} else {
		c.DrawText(t.text, gfx.Rect{X: br.X + 8, Y: br.Y, W: tw + 4, H: br.H}, st, pal.Ink.MulAlpha(op))
		capW := kw + 10
		capR := gfx.Rect{X: br.Right() - capW - 6, Y: br.Y + (br.H-18)*0.5, W: capW, H: 18}
		c.FillRoundedRect(capR, 4, pal.HoverStrong.MulAlpha(op))
		c.StrokeRoundedRect(capR, 4, pal.Stroke.MulAlpha(op), 1)
		c.DrawText(t.shortcut, capR, stKey, pal.Ink2.MulAlpha(op))
	}
	return anim
}
