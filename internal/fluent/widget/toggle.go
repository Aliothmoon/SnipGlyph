//go:build windows

package widget

import (
	"time"

	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

// Toggle is a tactile Windows 11 Fluent 2 switch with smooth thumb travel,
// hover expansion, and press stretch.
type Toggle struct {
	Checked  bool
	Disabled bool
	Bounds   gfx.Rect // recommended 40x20 DIP
	OnChange func(checked bool)

	hovered   bool
	pressed   bool
	posAnim   motion.FloatTween // 0 = off, 1 = on
	hoverAnim motion.FloatTween
	pressAnim motion.FloatTween
}

func NewToggle(checked bool) *Toggle {
	t := &Toggle{Checked: checked}
	if checked {
		t.posAnim.SetImmediate(1)
	}
	return t
}

//go:noinline
func (t *Toggle) SetChecked(v bool, th *theme.Theme) {
	t.Checked = v
	target := float32(0)
	if v {
		target = 1
	}
	t.posAnim.To(target, motion.DurFastIndicator, motion.FluentDecel, th.ReducedMotion)
}

func (t *Toggle) HandleEvent(win *host.Window, ev host.Event, th *theme.Theme) (consumed, dirty bool) {
	if t.Disabled || t.Bounds.Empty() {
		return false, false
	}
	switch ev.Kind {
	case host.EventMouseMove:
		in := t.Bounds.Contains(ev.X, ev.Y)
		if in != t.hovered {
			t.hovered = in
			target := float32(0)
			if in {
				target = 1
			}
			t.hoverAnim.To(target, motion.DurHover, motion.FluentDecel, th.ReducedMotion)
			dirty = true
		}
		if in {
			if win != nil {
				win.SetCursor(host.CursorHand)
			}
			return true, dirty
		}
	case host.EventMouseLeave:
		if t.hovered || t.pressed {
			t.hovered, t.pressed = false, false
			t.hoverAnim.To(0, motion.DurHoverOut, motion.FluentDecel, th.ReducedMotion)
			t.pressAnim.To(0, motion.DurPress, motion.FluentDecel, th.ReducedMotion)
			dirty = true
		}
	case host.EventMouseDown:
		if ev.Button == host.ButtonLeft && t.Bounds.Contains(ev.X, ev.Y) {
			t.pressed = true
			t.pressAnim.To(1, motion.DurPress, motion.FluentDecel, th.ReducedMotion)
			return true, true
		}
	case host.EventMouseUp:
		if t.pressed && ev.Button == host.ButtonLeft {
			t.pressed = false
			t.pressAnim.To(0, motion.DurPress, motion.FluentDecel, th.ReducedMotion)
			if t.Bounds.Contains(ev.X, ev.Y) {
				t.SetChecked(!t.Checked, th)
				if t.OnChange != nil {
					t.OnChange(t.Checked)
				}
			}
			return true, true
		}
	}
	return false, dirty
}

func (t *Toggle) Draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	if t.Bounds.Empty() {
		return false
	}
	pal := th.Palette
	p, pa := t.posAnim.Sample(now)
	hp, ha := t.hoverAnim.Sample(now)
	pp, pra := t.pressAnim.Sample(now)
	keep := pa || ha || pra

	alpha := float32(1)
	if t.Disabled {
		alpha = 0.42
	}

	trackW, trackH := float32(40), float32(20)
	tr := gfx.Rect{
		X: t.Bounds.X + (t.Bounds.W-trackW)*0.5,
		Y: t.Bounds.Y + (t.Bounds.H-trackH)*0.5,
		W: trackW,
		H: trackH,
	}

	offBg := gfx.Color{}.Lerp(pal.Hover, hp)
	onBg := pal.Accent.Lerp(pal.AccentHover, hp)
	trackBg := offBg.Lerp(onBg, p).MulAlpha(alpha)
	if trackBg.A > 0.005 {
		c.FillRoundedRect(tr, trackH*0.5, trackBg)
	}
	if p < 0.99 {
		strokeCol := pal.Ink2.WithAlpha(0.65 * (1 - p) * alpha)
		c.StrokeRoundedRect(tr, trackH*0.5, strokeCol, 1.2)
	}

	// Thumb expands slightly on hover and stretches horizontally when pressed.
	thumbH := 12.0 + 1.5*hp
	thumbW := thumbH + 3.0*pp
	minX := tr.X + 4
	maxX := tr.Right() - 4 - thumbW
	tx := minX + (maxX-minX)*p
	ty := tr.Y + (trackH-thumbH)*0.5
	thumbCol := pal.Ink2.Lerp(pal.OnAccent, p).MulAlpha(alpha)
	c.FillRoundedRect(gfx.Rect{X: tx, Y: ty, W: thumbW, H: thumbH}, thumbH*0.5, thumbCol)

	return keep
}
