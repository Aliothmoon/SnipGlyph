//go:build windows

package widget

import (
	"time"

	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
)

// ConfirmDialog implements Argus's stacked modal dialog:
//   - Scrim fades linearly over 167ms in / 167ms out
//   - Card enters from 96% -> 100% scale over 250ms FastOut + 83ms linear fade
//   - Card exits cur -> 96% over 167ms FastOut + 100ms linear fade
type ConfirmDialog struct {
	title     string
	message   string
	confirmBt Button
	cancelBt  Button

	presence motion.Presence
	scrim    motion.FloatTween
	cardRect gfx.Rect

	onConfirm func()
	onCancel  func()
}

func NewConfirmDialog() *ConfirmDialog {
	d := &ConfirmDialog{
		presence: motion.NewPresence(),
		scrim:    motion.NewFloatTween(0),
	}
	d.confirmBt = Button{Kind: ButtonDanger}
	d.cancelBt = Button{Kind: ButtonStandard}
	return d
}

func (d *ConfirmDialog) Open(title, message, confirmText, cancelText string, danger bool, onConfirm func(), th *theme.Theme) {
	d.title = title
	d.message = message
	d.onConfirm = onConfirm
	if danger {
		d.confirmBt.Kind = ButtonDanger
	} else {
		d.confirmBt.Kind = ButtonPrimary
	}
	d.confirmBt.Text = confirmText
	d.cancelBt.Text = cancelText
	d.confirmBt.OnClick = func() {
		cb := d.onConfirm
		d.Close(th)
		if cb != nil {
			cb()
		}
	}
	d.cancelBt.OnClick = func() { d.Close(th) }
	d.presence.Show(th.ReducedMotion)
	d.scrim.To(1, motion.DurScrim, motion.Linear, th.ReducedMotion)
}

func (d *ConfirmDialog) Close(th *theme.Theme) {
	if !d.presence.Visible() {
		return
	}
	d.presence.Hide(th.ReducedMotion)
	d.scrim.To(0, motion.DurScrim, motion.Linear, th.ReducedMotion)
}

func (d *ConfirmDialog) Active() bool {
	return d.presence.Visible() || d.scrim.Value() > 0.01
}

func (d *ConfirmDialog) layout(winBounds gfx.Rect) {
	w := min(float32(380), winBounds.W-48)
	h := float32(168)
	d.cardRect = gfx.Rect{
		X: winBounds.X + (winBounds.W-w)*0.5,
		Y: winBounds.Y + (winBounds.H-h)*0.5,
		W: w,
		H: h,
	}
	btnW := float32(88)
	btnH := float32(32)
	btnY := d.cardRect.Bottom() - btnH - 16
	d.cancelBt.Bounds = gfx.Rect{X: d.cardRect.Right() - btnW - 16, Y: btnY, W: btnW, H: btnH}
	d.confirmBt.Bounds = gfx.Rect{X: d.cancelBt.Bounds.X - btnW - 8, Y: btnY, W: btnW, H: btnH}
}

func (d *ConfirmDialog) HandleEvent(win *host.Window, ev host.Event, th *theme.Theme) (consumed, dirty bool) {
	if !d.Active() {
		return false, false
	}
	if ev.Kind == host.EventKeyDown {
		switch ev.VK {
		case 0x1B: // Escape
			d.Close(th)
			return true, true
		case 0x0D: // Enter
			if d.confirmBt.OnClick != nil {
				d.confirmBt.OnClick()
			}
			return true, true
		}
		return true, false // swallow keys while modal is open
	}
	c1, d1 := d.confirmBt.HandleEvent(win, ev, th)
	c2, d2 := d.cancelBt.HandleEvent(win, ev, th)
	if c1 || c2 {
		return true, d1 || d2
	}
	if ev.Kind == host.EventMouseDown && !d.cardRect.Contains(ev.X, ev.Y) {
		d.Close(th)
		return true, true
	}
	return true, d1 || d2
}

func (d *ConfirmDialog) Draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	if !d.Active() {
		return false
	}
	bounds := c.Bounds()
	d.layout(bounds)
	pal := th.Palette

	scrimA, sa := d.scrim.Sample(now)
	scale, op, pa, _ := d.presence.Sample(now)
	keep := sa || pa

	// Full-window scrim
	if scrimA > 0.005 {
		c.FillRect(bounds, pal.Scrim.MulAlpha(scrimA))
	}

	if op <= 0.005 {
		return keep
	}

	cx := d.cardRect.X + d.cardRect.W*0.5
	cy := d.cardRect.Y + d.cardRect.H*0.5
	c.PushTransform(com.MatrixScaleAround(scale, scale, cx, cy))
	c.PushOpacity(d.cardRect.Inset(-16, -16), op)

	// Soft elevation shadow
	for i := 1; i <= 3; i++ {
		off := float32(i * 3)
		c.FillRoundedRect(
			gfx.Rect{X: d.cardRect.X - off*0.4, Y: d.cardRect.Y + off*0.6, W: d.cardRect.W + off*0.8, H: d.cardRect.H + off*0.6},
			theme.RadiusWindow+float32(i),
			gfx.RGBA(0, 0, 0, 0.08),
		)
	}

	c.DrawFluentSurface(d.cardRect, theme.RadiusWindow, pal.Flyout.WithAlpha(0.98), pal.StrokeStrong, pal.Bevel, th.Dark)

	// Title
	c.DrawText(d.title, gfx.Rect{X: d.cardRect.X + 20, Y: d.cardRect.Y + 18, W: d.cardRect.W - 40, H: 26}, gfx.TextStyle{
		Family: th.FontDisplay,
		Size:   16,
		Weight: com.DWRITE_FONT_WEIGHT_SEMI_BOLD,
		VAlign: gfx.VAlignCenter,
	}, pal.Ink)

	// Message
	c.DrawText(d.message, gfx.Rect{X: d.cardRect.X + 20, Y: d.cardRect.Y + 50, W: d.cardRect.W - 40, H: 58}, gfx.TextStyle{
		Family:      th.FontSans,
		Size:        theme.BaseFontSize,
		Wrap:        true,
		LineSpacing: 19,
	}, pal.Ink2)

	// Divider above footer
	c.Line(d.cardRect.X+1, d.cardRect.Bottom()-62, d.cardRect.Right()-1, d.cardRect.Bottom()-62, pal.Stroke, 1, false)

	if d.confirmBt.Draw(c, th, now) {
		keep = true
	}
	if d.cancelBt.Draw(c, th, now) {
		keep = true
	}

	c.PopOpacity()
	c.PopTransform()
	return keep
}
