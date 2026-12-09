//go:build windows

package widget

import (
	"math"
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
//
// Keyboard focus starts on the default button with its ring showing: Cancel when the action
// is destructive, so a stray Enter never confirms it. Tab, Shift+Tab and the arrow keys move
// between the two buttons, Enter or Space presses the focused one and Esc cancels.
type ConfirmDialog struct {
	title     string
	message   string
	confirmBt Button
	cancelBt  Button
	focus     FocusChain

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
	if danger {
		d.focus.Focus(&d.cancelBt)
	} else {
		d.focus.Focus(&d.confirmBt)
	}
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

// Card metrics (DIP).
const (
	dialogPad     = 20
	dialogMsgY    = 50 // message top, below the title
	dialogFooterH = 62 // divider to card bottom
	dialogBtnH    = 32
	dialogBtnMinW = 88
)

func (d *ConfirmDialog) messageStyle(th *theme.Theme) gfx.TextStyle {
	return gfx.TextStyle{Family: th.FontSans, Size: theme.BaseFontSize, Wrap: true, LineSpacing: 19}
}

// layout sizes the card to its message and the buttons to their labels.
func (d *ConfirmDialog) layout(winBounds gfx.Rect, th *theme.Theme) {
	w := min(float32(380), winBounds.W-48)
	msgH := float32(38) // two lines
	btnW := float32(dialogBtnMinW)
	if dev := host.Device(); dev != nil {
		if d.message != "" {
			_, mh := dev.MeasureText(d.message, d.messageStyle(th), w-2*dialogPad, 4096)
			msgH = mh
		}
		st := gfx.TextStyle{Family: th.FontSans, Size: theme.BaseFontSize}
		for _, s := range []string{d.confirmBt.Text, d.cancelBt.Text} {
			tw, _ := dev.MeasureText(s, st, 400, 40)
			btnW = max(btnW, float32(math.Ceil(float64(tw)))+32)
		}
	}
	btnW = min(btnW, (w-2*16-8)*0.5)
	h := dialogMsgY + msgH + 18 + dialogFooterH
	h = min(h, winBounds.H-48)
	d.cardRect = gfx.Rect{
		X: winBounds.X + (winBounds.W-w)*0.5,
		Y: winBounds.Y + (winBounds.H-h)*0.5,
		W: w,
		H: h,
	}
	btnY := d.cardRect.Bottom() - dialogBtnH - 16
	d.cancelBt.Bounds = gfx.Rect{X: d.cardRect.Right() - btnW - 16, Y: btnY, W: btnW, H: dialogBtnH}
	d.confirmBt.Bounds = gfx.Rect{X: d.cancelBt.Bounds.X - btnW - 8, Y: btnY, W: btnW, H: dialogBtnH}
}

func (d *ConfirmDialog) HandleEvent(win *host.Window, ev host.Event, th *theme.Theme) (consumed, dirty bool) {
	if !d.Active() {
		return false, false
	}
	if ev.Kind == host.EventKeyDown {
		if d.presence.Exiting() {
			return true, false // closing: swallow keys until the card is gone
		}
		if win != nil {
			d.layout(gfx.Rect{W: win.WidthDIP(), H: win.HeightDIP()}, th) // a key may beat the first frame
		}
		items := []Focusable{&d.confirmBt, &d.cancelBt}
		switch {
		case ev.VK == 0x1B: // Escape
			d.Close(th)
			return true, true
		case IsTabKey(ev):
			d.focus.Move(items, ev.Mods.Shift)
			return true, true
		case (ev.VK == vkLeft || ev.VK == vkRight) && !ev.Mods.Ctrl && !ev.Mods.Alt:
			d.focus.Move(items, ev.VK == vkLeft)
			return true, true
		}
		return true, d.focus.Key(win, ev, th) // Enter or Space presses the focused button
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
	d.layout(bounds, th)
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
		Weight: com.DWRITE_FONT_WEIGHT_MEDIUM,
		VAlign: gfx.VAlignCenter,
	}, pal.Ink)

	// Message
	msgR := gfx.Rect{X: d.cardRect.X + dialogPad, Y: d.cardRect.Y + dialogMsgY, W: d.cardRect.W - 2*dialogPad}
	msgR.H = d.cardRect.Bottom() - dialogFooterH - 12 - msgR.Y
	c.DrawText(d.message, msgR, d.messageStyle(th), pal.Ink2)

	// Divider above footer
	divY := d.cardRect.Bottom() - dialogFooterH
	c.Line(d.cardRect.X+1, divY, d.cardRect.Right()-1, divY, pal.Stroke, 1, false)

	if d.confirmBt.Draw(c, th, now) {
		keep = true
	}
	if d.cancelBt.Draw(c, th, now) {
		keep = true
	}
	d.focus.Draw(c, th)

	c.PopOpacity()
	c.PopTransform()
	return keep
}
