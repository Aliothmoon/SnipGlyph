//go:build windows

// Package widget provides Argus/Fluent 2 GPU-rendered UI controls with smooth
// hover/press transitions, sliding indicators, clip-reveal dropdowns, modal
// dialogs, tooltips, keycap hotkey recorders, and floating Acrylic/Mica menus.
package widget

import (
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
)

type ButtonKind uint8

const (
	ButtonStandard ButtonKind = iota
	ButtonPrimary
	ButtonSubtle
	ButtonDanger
	ButtonLink
	ButtonIcon
)

type Button struct {
	Kind     ButtonKind
	Text     string
	Icon     icons.ID
	Tooltip  string
	Active   bool
	Disabled bool
	Danger   bool // for icon buttons like Close that turn red on hover
	Bounds   gfx.Rect
	OnClick  func()

	hovered   bool
	pressed   bool
	hoverAnim motion.FloatTween
	pressAnim motion.FloatTween
}

func (b *Button) Hovered() bool { return b.hovered }

func (b *Button) HandleEvent(win *host.Window, ev host.Event, th *theme.Theme) (consumed, dirty bool) {
	if b.Disabled || b.Bounds.Empty() {
		if b.hovered || b.pressed {
			b.hovered, b.pressed = false, false
			b.hoverAnim.SetImmediate(0)
			b.pressAnim.SetImmediate(0)
			return false, true
		}
		return false, false
	}
	switch ev.Kind {
	case host.EventMouseMove:
		in := b.Bounds.Contains(ev.X, ev.Y)
		if in != b.hovered {
			b.hovered = in
			if in {
				b.hoverAnim.To(1, motion.DurHover, motion.FluentDecel, th.ReducedMotion)
			} else {
				b.hoverAnim.To(0, motion.DurHoverOut, motion.FluentDecel, th.ReducedMotion)
			}
			dirty = true
		}
		if in {
			if win != nil {
				win.SetCursor(host.CursorHand)
			}
			return true, dirty
		}
	case host.EventMouseLeave:
		if b.hovered || b.pressed {
			b.hovered, b.pressed = false, false
			b.hoverAnim.To(0, motion.DurHoverOut, motion.FluentDecel, th.ReducedMotion)
			b.pressAnim.To(0, motion.DurPress, motion.FluentDecel, th.ReducedMotion)
			return false, true
		}
	case host.EventMouseDown:
		if ev.Button == host.ButtonLeft && b.Bounds.Contains(ev.X, ev.Y) {
			b.pressed = true
			b.pressAnim.To(1, motion.DurPress, motion.FluentDecel, th.ReducedMotion)
			return true, true
		}
	case host.EventMouseUp:
		if b.pressed && ev.Button == host.ButtonLeft {
			b.pressed = false
			b.pressAnim.To(0, motion.DurPress, motion.FluentDecel, th.ReducedMotion)
			if b.Bounds.Contains(ev.X, ev.Y) && b.OnClick != nil {
				b.OnClick()
			}
			return true, true
		}
	}
	return false, dirty
}

func (b *Button) Draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	if b.Bounds.Empty() {
		return false
	}
	pal := th.Palette
	hp, ha := b.hoverAnim.Sample(now)
	pp, pa := b.pressAnim.Sample(now)
	keep := ha || pa

	alpha := float32(1)
	if b.Disabled {
		alpha = 0.42
	}

	r := b.Bounds
	rad := theme.RadiusControl

	switch b.Kind {
	case ButtonPrimary:
		bg := pal.Accent.Lerp(pal.AccentHover, hp).Lerp(pal.AccentPress, pp).MulAlpha(alpha)
		c.FillRoundedRect(r, rad, bg)
		c.StrokeRoundedRect(r, rad, gfx.RGBA(255, 255, 255, 0.12).MulAlpha(alpha), 1)
		b.drawContent(c, th, r, pal.OnAccent.MulAlpha(alpha), com.DWRITE_FONT_WEIGHT_SEMI_BOLD)

	case ButtonDanger:
		bg := pal.Danger.Lerp(pal.DangerHover, hp).MulAlpha(alpha)
		c.FillRoundedRect(r, rad, bg)
		b.drawContent(c, th, r, pal.OnDanger.MulAlpha(alpha), com.DWRITE_FONT_WEIGHT_SEMI_BOLD)

	case ButtonLink:
		fg := pal.Accent.Lerp(pal.AccentHover, hp).MulAlpha(alpha)
		if b.Disabled {
			fg = pal.Ink3
		}
		if hp > 0.01 && !b.Disabled {
			c.FillRoundedRect(r, 4, pal.Hover.MulAlpha(hp))
		}
		b.drawContent(c, th, r, fg, com.DWRITE_FONT_WEIGHT_MEDIUM)

	case ButtonSubtle, ButtonIcon:
		var bg gfx.Color
		fg := pal.Ink2.Lerp(pal.Ink, hp)
		if b.Active {
			fg = pal.Accent
		}
		if b.Danger {
			bg = gfx.Color{R: pal.Danger.R, G: pal.Danger.G, B: pal.Danger.B, A: 0}.
				Lerp(pal.Danger, hp).
				Lerp(pal.DangerHover, pp)
			fg = fg.Lerp(pal.OnDanger, hp)
		} else {
			base := gfx.Color{}
			if b.Active {
				base = pal.SelectedBg
			}
			bg = base.Lerp(pal.HoverStrong, hp).Lerp(pal.Press, pp)
		}
		if bg.A > 0.005 {
			c.FillRoundedRect(r, rad, bg.MulAlpha(alpha))
		}
		b.drawContent(c, th, r, fg.MulAlpha(alpha), com.DWRITE_FONT_WEIGHT_REGULAR)

	default: // ButtonStandard
		bg := pal.Control.Lerp(pal.ControlHover, hp).Lerp(pal.ControlPress, pp).MulAlpha(alpha)
		if b.Active {
			bg = pal.SelectedBg.Lerp(pal.HoverStrong, hp)
		}
		c.DrawFluentSurface(r, rad, bg, pal.Stroke.MulAlpha(alpha), pal.Bevel.MulAlpha(alpha*(1-pp)), th.Dark)
		fg := pal.Ink.MulAlpha(alpha)
		if b.Active {
			fg = pal.Accent.MulAlpha(alpha)
		}
		b.drawContent(c, th, r, fg, com.DWRITE_FONT_WEIGHT_REGULAR)
	}

	return keep
}

func (b *Button) drawContent(c *gfx.Canvas, th *theme.Theme, r gfx.Rect, fg gfx.Color, weight uint32) {
	if b.Icon != icons.None && b.Text == "" {
		sz := min(16, min(r.W, r.H)-8)
		if sz < 10 {
			sz = 12
		}
		ir := gfx.Rect{X: r.X + (r.W-sz)*0.5, Y: r.Y + (r.H-sz)*0.5, W: sz, H: sz}
		icons.Draw(c, b.Icon, ir, fg)
		return
	}
	if b.Icon != icons.None && b.Text != "" {
		st := gfx.TextStyle{
			Family: th.FontSans,
			Size:   theme.BaseFontSize,
			Weight: weight,
			Align:  gfx.AlignLeading,
			VAlign: gfx.VAlignCenter,
		}
		tw, _ := c.Device().MeasureText(b.Text, st, r.W-28, r.H)
		const icSz float32 = 14
		const gap float32 = 6
		totalW := icSz + gap + tw
		sx := r.X + max(8, (r.W-totalW)*0.5)
		icons.Draw(c, b.Icon, gfx.Rect{X: sx, Y: r.Y + (r.H-icSz)*0.5, W: icSz, H: icSz}, fg)
		c.DrawText(b.Text, gfx.Rect{X: sx + icSz + gap, Y: r.Y, W: max(1, r.Right()-(sx+icSz+gap)-6), H: r.H}, st, fg)
		return
	}
	c.DrawText(b.Text, r.Inset(6, 0), gfx.TextStyle{
		Family:   th.FontSans,
		Size:     theme.BaseFontSize,
		Weight:   weight,
		Align:    gfx.AlignCenter,
		VAlign:   gfx.VAlignCenter,
		Ellipsis: true,
	}, fg)
}
