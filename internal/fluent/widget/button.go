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
	// ButtonLink is a compact inline action in a panel header (复制, 编辑, 翻译…): neutral
	// text that brightens on hover, accent only while Active. The accent is kept for
	// selection, focus and the one primary action of a view.
	ButtonLink
	ButtonIcon
	// ButtonHyperlink opens a web page and keeps the accent-coloured link text.
	ButtonHyperlink
)

type Button struct {
	Kind     ButtonKind
	Text     string
	Icon     icons.ID
	IconSize float32 // optional explicit icon DIP size (0 uses default 16)
	Tooltip  string
	Shortcut string // optional keycap shortcut shown in hover tooltip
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
	case host.EventMouseDown, host.EventMouseDoubleClick:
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

// HandleButtons feeds ev to btns in order until one consumes it, and keeps tip on the button
// under the pointer: aimed at it on a move, dismissed on a consumed click or when the pointer
// leaves. A hovered button consumes the move itself, so a loop that reads tooltips only after
// HandleEvent comes back unconsumed never shows one. Disabled buttons ignore input but still
// name themselves. It reports whether a button consumed ev, and the tooltip under the pointer.
func HandleButtons(win *host.Window, ev host.Event, th *theme.Theme, btns []*Button, tip *Tooltip, now time.Time) (consumed bool, hover string) {
	var hoverRect gfx.Rect
	var hoverKey string
	for _, b := range btns {
		c, d := b.HandleEvent(win, ev, th)
		if d && win != nil {
			win.Invalidate()
		}
		if b.Tooltip != "" && b.Bounds.Contains(ev.X, ev.Y) {
			hover, hoverKey, hoverRect = b.Tooltip, b.Shortcut, b.Bounds
		}
		if c {
			consumed = true
			break
		}
	}
	if tip != nil {
		if ev.Kind == host.EventMouseMove {
			tip.SetTargetWithShortcut(hover, hoverKey, hoverRect, now)
		} else if consumed || ev.Kind == host.EventMouseLeave {
			tip.Dismiss()
		}
	}
	return consumed, hover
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
		b.drawContent(c, th, r, pal.OnAccent.MulAlpha(alpha), com.DWRITE_FONT_WEIGHT_MEDIUM)

	case ButtonDanger:
		bg := pal.Danger.Lerp(pal.DangerHover, hp).MulAlpha(alpha)
		c.FillRoundedRect(r, rad, bg)
		b.drawContent(c, th, r, pal.OnDanger.MulAlpha(alpha), com.DWRITE_FONT_WEIGHT_MEDIUM)

	case ButtonLink:
		fg := pal.Ink2.Lerp(pal.Ink, hp)
		bg := pal.HoverStrong.MulAlpha(hp).Lerp(pal.Press, pp)
		if b.Active {
			fg = pal.Accent
			bg = pal.SelectedBg.Lerp(pal.HoverStrong, hp*0.5)
		}
		if b.Disabled {
			fg, bg = pal.Ink3, gfx.Color{}
		}
		if bg.A > 0.005 {
			c.FillRoundedRect(r, rad, bg)
		}
		b.drawContent(c, th, r, fg.MulAlpha(alpha), com.DWRITE_FONT_WEIGHT_REGULAR)

	case ButtonHyperlink:
		fg := pal.Accent.Lerp(pal.AccentHover, hp).MulAlpha(alpha)
		if b.Disabled {
			fg = pal.Ink3
		}
		if hp > 0.01 && !b.Disabled {
			c.FillRoundedRect(r, 4, pal.Hover.MulAlpha(hp))
		}
		b.drawContent(c, th, r, fg, com.DWRITE_FONT_WEIGHT_REGULAR)

	case ButtonSubtle, ButtonIcon:
		var bg gfx.Color
		fg := pal.Ink2.Lerp(pal.Ink, hp)
		if b.Active {
			fg = pal.Accent
		}
		switch {
		case b.Danger && b.Kind == ButtonIcon:
			// Window close: the system caption red with a white glyph in both themes.
			cc := theme.CaptionClose
			bg = cc.WithAlpha(0).Lerp(cc, hp).Lerp(cc.MulAlpha(0.86), pp)
			fg = fg.Lerp(gfx.RGB(255, 255, 255), hp)
		case b.Danger:
			// Destructive text actions only tint on hover; a solid red fill is kept for
			// the confirm button of the dialog that follows.
			bg = pal.Danger.WithAlpha(0.12*hp).Lerp(pal.Danger.WithAlpha(0.2), pp)
			fg = fg.Lerp(pal.Danger, hp)
		default:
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
		maxSz := float32(16)
		pad := float32(8)
		if b.IconSize > 0 {
			maxSz = b.IconSize
			pad = 6
		}
		sz := min(maxSz, min(r.W, r.H)-pad)
		if sz < 10 {
			sz = 12
		}
		ir := gfx.Rect{X: r.X + (r.W-sz)*0.5, Y: r.Y + (r.H-sz)*0.5, W: sz, H: sz}
		icons.Draw(c, b.Icon, ir, fg)
		return
	}
	if b.Icon != icons.None && b.Text != "" {
		st := gfx.TextStyle{
			Family:   th.FontSans,
			Size:     theme.BaseFontSize,
			Weight:   weight,
			Align:    gfx.AlignLeading,
			VAlign:   gfx.VAlignCenter,
			Ellipsis: true,
		}
		const icSz float32 = 14
		const gap float32 = 6
		const padX float32 = 7
		natW, _ := c.Device().MeasureText(b.Text, st, 4096, r.H)
		availW := max(1, r.W-icSz-gap-padX*2)
		dispW := min(natW, availW)
		totalW := icSz + gap + dispW
		sx := r.X + max(padX, (r.W-totalW)*0.5)
		tx := sx + icSz + gap
		icons.Draw(c, b.Icon, gfx.Rect{X: sx, Y: r.Y + (r.H-icSz)*0.5, W: icSz, H: icSz}, fg)
		c.DrawText(b.Text, gfx.Rect{X: tx, Y: r.Y, W: max(1, r.Right()-tx-2), H: r.H}, st, fg)
		return
	}
	c.DrawText(b.Text, r.Inset(5, 0), gfx.TextStyle{
		Family:   th.FontSans,
		Size:     theme.BaseFontSize,
		Weight:   weight,
		Align:    gfx.AlignCenter,
		VAlign:   gfx.VAlignCenter,
		Ellipsis: true,
	}, fg)
}

// DrawPillButton renders a compact Fluent 2 inspector/toolbar pill button with
// theme-aware OnAccent contrast, subtle surface bevel, optional leading icon, and ellipsis truncation.
func DrawPillButton(c *gfx.Canvas, th *theme.Theme, r gfx.Rect, label string, ic icons.ID, hot, active, primary, danger, disabled bool) {
	if r.Empty() {
		return
	}
	pal := th.Palette
	alpha := float32(1)
	if disabled {
		alpha = 0.42
	}
	rad := theme.RadiusControl
	weight := uint32(com.DWRITE_FONT_WEIGHT_REGULAR)
	fg := pal.Ink.MulAlpha(alpha)

	switch {
	case primary:
		bg := pal.Accent
		if hot && !disabled {
			bg = pal.AccentHover
		}
		c.FillRoundedRect(r, rad, bg.MulAlpha(alpha))
		c.StrokeRoundedRect(r, rad, gfx.RGBA(255, 255, 255, 0.14).MulAlpha(alpha), 1)
		fg = pal.OnAccent.MulAlpha(alpha)
		weight = com.DWRITE_FONT_WEIGHT_MEDIUM

	case danger:
		if hot && !disabled {
			c.FillRoundedRect(r, rad, pal.Danger.WithAlpha(0.18*alpha))
			c.StrokeRoundedRect(r, rad, pal.Danger.WithAlpha(0.45*alpha), 1)
		} else {
			c.DrawFluentSurface(r, rad, pal.Control.MulAlpha(alpha), pal.Stroke.MulAlpha(alpha), pal.Bevel.MulAlpha(alpha), th.Dark)
		}
		fg = pal.Danger.MulAlpha(alpha)
		weight = com.DWRITE_FONT_WEIGHT_MEDIUM

	case active:
		bg := pal.SelectedBg
		if hot && !disabled {
			bg = pal.SelectedBg.Lerp(pal.HoverStrong, 0.45)
		}
		c.FillRoundedRect(r, rad, bg.MulAlpha(alpha))
		c.StrokeRoundedRect(r, rad, pal.Accent.WithAlpha(0.42*alpha), 1)
		fg = pal.Accent.MulAlpha(alpha)
		weight = com.DWRITE_FONT_WEIGHT_MEDIUM

	default:
		bg := pal.Control
		if hot && !disabled {
			bg = pal.ControlHover
		}
		c.DrawFluentSurface(r, rad, bg.MulAlpha(alpha), pal.Stroke.MulAlpha(alpha), pal.Bevel.MulAlpha(alpha), th.Dark)
	}

	fontSize := float32(12.0)
	if r.H <= 26 {
		fontSize = 11.5
	}
	if ic != icons.None && label == "" {
		sz := min(float32(15), min(r.W, r.H)-8)
		if sz < 10 {
			sz = 12
		}
		icons.Draw(c, ic, gfx.Rect{X: r.X + (r.W-sz)*0.5, Y: r.Y + (r.H-sz)*0.5, W: sz, H: sz}, fg)
		return
	}
	if ic != icons.None && label != "" {
		st := gfx.TextStyle{
			Family:   th.FontSans,
			Size:     fontSize,
			Weight:   weight,
			Align:    gfx.AlignLeading,
			VAlign:   gfx.VAlignCenter,
			Ellipsis: true,
		}
		const icSz float32 = 13.5
		const gap float32 = 5
		const padX float32 = 5
		natW, _ := c.Device().MeasureText(label, st, 4096, r.H)
		availW := max(1, r.W-icSz-gap-padX*2)
		dispW := min(natW+2, availW)
		totalW := icSz + gap + dispW
		sx := r.X + max(padX, (r.W-totalW)*0.5)
		tx := sx + icSz + gap
		icons.Draw(c, ic, gfx.Rect{X: sx, Y: r.Y + (r.H-icSz)*0.5, W: icSz, H: icSz}, fg)
		c.DrawText(label, gfx.Rect{X: tx, Y: r.Y, W: max(1, r.Right()-tx-2), H: r.H}, st, fg)
		return
	}
	c.DrawText(label, r.Inset(5, 0), gfx.TextStyle{
		Family:   th.FontSans,
		Size:     fontSize,
		Weight:   weight,
		Align:    gfx.AlignCenter,
		VAlign:   gfx.VAlignCenter,
		Ellipsis: true,
	}, fg)
}
