//go:build windows

package ui

import (
	"math"
	"strings"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/updater"
)

type releaseNotesSpec struct {
	Title       string
	Subtitle    string
	Body        string
	ReleaseURL  string
	PrimaryText string
	OnPrimary   func()
	CloseText   string
}

// releaseNotesDialog renders a Fluent 2 modal dialog with a smooth-scrollable
// body for inspecting release notes before or after applying an update.
type releaseNotesDialog struct {
	title      string
	subtitle   string
	body       string
	releaseURL string

	primaryBt  widget.Button
	closeBt    widget.Button
	linkBt     widget.Button
	hasPrimary bool
	hasLink    bool
	focus      widget.FocusChain

	presence  motion.Presence
	scrim     motion.FloatTween
	scroller  motion.SmoothScroller
	cardRect  gfx.Rect
	bodyRect  gfx.Rect
	bodyTextH float32
	onPrimary func()
}

func newReleaseNotesDialog() *releaseNotesDialog {
	return &releaseNotesDialog{
		presence: motion.NewPresence(),
		scrim:    motion.NewFloatTween(0),
	}
}

func (d *releaseNotesDialog) Open(spec releaseNotesSpec, th *theme.Theme) {
	d.title = strings.TrimSpace(spec.Title)
	d.subtitle = strings.TrimSpace(spec.Subtitle)
	formatted := updater.FormatReleaseNotes(spec.Body)
	if formatted == "" {
		formatted = i18n.Tr("该版本未提供更新说明，可点击下方按钮前往 GitHub 查看完整记录。")
	}
	d.body = formatted
	d.releaseURL = strings.TrimSpace(spec.ReleaseURL)
	d.onPrimary = spec.OnPrimary
	d.hasPrimary = spec.OnPrimary != nil && strings.TrimSpace(spec.PrimaryText) != ""
	d.hasLink = d.releaseURL != ""
	d.scroller.SetImmediate(0)

	if d.hasLink {
		u := d.releaseURL
		d.linkBt = widget.Button{
			Kind: widget.ButtonLink,
			Icon: icons.Globe,
			Text: i18n.Tr("在 GitHub 查看"),
			OnClick: func() {
				openURL(u)
			},
		}
	} else {
		d.linkBt = widget.Button{}
	}

	if d.hasPrimary {
		d.primaryBt = widget.Button{
			Kind: widget.ButtonPrimary,
			Text: spec.PrimaryText,
			OnClick: func() {
				cb := d.onPrimary
				d.Close(th)
				if cb != nil {
					cb()
				}
			},
		}
		closeTxt := strings.TrimSpace(spec.CloseText)
		if closeTxt == "" {
			closeTxt = i18n.Tr("关闭")
		}
		d.closeBt = widget.Button{
			Kind:    widget.ButtonStandard,
			Text:    closeTxt,
			OnClick: func() { d.Close(th) },
		}
		d.focus.Focus(&d.primaryBt)
	} else {
		d.primaryBt = widget.Button{}
		closeTxt := strings.TrimSpace(spec.CloseText)
		if closeTxt == "" {
			closeTxt = i18n.Tr("知道了")
		}
		d.closeBt = widget.Button{
			Kind:    widget.ButtonPrimary,
			Text:    closeTxt,
			OnClick: func() { d.Close(th) },
		}
		d.focus.Focus(&d.closeBt)
	}

	d.presence.Show(th.ReducedMotion)
	d.scrim.To(1, motion.DurScrim, motion.Linear, th.ReducedMotion)
}

func (d *releaseNotesDialog) Close(th *theme.Theme) {
	if !d.presence.Visible() {
		return
	}
	d.presence.Hide(th.ReducedMotion)
	d.scrim.To(0, motion.DurScrim, motion.Linear, th.ReducedMotion)
}

func (d *releaseNotesDialog) Active() bool {
	return d.presence.Visible() || d.scrim.Value() > 0.01
}

func (d *releaseNotesDialog) bodyStyle(th *theme.Theme) gfx.TextStyle {
	return gfx.TextStyle{
		Family:      th.FontSans,
		Size:        13,
		Wrap:        true,
		LineSpacing: 21,
	}
}

func (d *releaseNotesDialog) focusables() []widget.Focusable {
	items := make([]widget.Focusable, 0, 3)
	if d.hasLink {
		items = append(items, &d.linkBt)
	}
	if d.hasPrimary {
		items = append(items, &d.primaryBt)
	}
	items = append(items, &d.closeBt)
	return items
}

func (d *releaseNotesDialog) layout(winBounds gfx.Rect, th *theme.Theme) {
	const (
		padX          = float32(22)
		footerH       = float32(60)
		btnH          = float32(32)
		btnMinW       = float32(84)
		scrollGutterW = float32(12)
	)
	headerH := float32(58)
	if d.subtitle != "" {
		headerH = 74
	}

	w := min(float32(540), max(float32(340), winBounds.W-48))
	textW := max(float32(180), w-2*padX-scrollGutterW)
	bodyH := float32(48)
	primaryW := btnMinW
	closeW := btnMinW
	linkW := float32(0)

	if dev := host.Device(); dev != nil {
		if d.body != "" {
			_, mh := dev.MeasureText(d.body, d.bodyStyle(th), textW, 65536)
			bodyH = max(float32(44), float32(math.Ceil(float64(mh))))
		}
		st := gfx.TextStyle{Family: th.FontSans, Size: theme.BaseFontSize}
		if d.hasPrimary {
			tw, _ := dev.MeasureText(d.primaryBt.Text, st, 320, 40)
			primaryW = max(btnMinW, float32(math.Ceil(float64(tw)))+32)
		}
		tw, _ := dev.MeasureText(d.closeBt.Text, st, 320, 40)
		closeW = max(btnMinW, float32(math.Ceil(float64(tw)))+32)
		if d.hasLink {
			lw, _ := dev.MeasureText(d.linkBt.Text, st, 240, 40)
			linkW = float32(math.Ceil(float64(lw))) + 34
		}
	}
	d.bodyTextH = bodyH

	maxCardH := max(float32(220), min(float32(520), winBounds.H-48))
	minCardH := min(maxCardH, float32(240))
	desiredH := headerH + bodyH + 28 + footerH
	h := min(maxCardH, max(minCardH, desiredH))

	d.cardRect = gfx.Rect{
		X: winBounds.X + (winBounds.W-w)*0.5,
		Y: winBounds.Y + (winBounds.H-h)*0.5,
		W: w,
		H: h,
	}
	d.bodyRect = gfx.Rect{
		X: d.cardRect.X + padX,
		Y: d.cardRect.Y + headerH + 12,
		W: d.cardRect.W - 2*padX,
		H: max(float32(40), d.cardRect.H-headerH-footerH-24),
	}
	d.scroller.SetBounds(d.bodyTextH+8, d.bodyRect.H)

	btnY := d.cardRect.Bottom() - btnH - 14
	rightEdge := d.cardRect.Right() - 16
	d.closeBt.Bounds = gfx.Rect{X: rightEdge - closeW, Y: btnY, W: closeW, H: btnH}
	leftLimit := d.closeBt.Bounds.X - 8
	if d.hasPrimary {
		d.primaryBt.Bounds = gfx.Rect{X: d.closeBt.Bounds.X - primaryW - 8, Y: btnY, W: primaryW, H: btnH}
		leftLimit = d.primaryBt.Bounds.X - 8
	} else {
		d.primaryBt.Bounds = gfx.Rect{}
	}
	if d.hasLink {
		maxLinkW := max(float32(0), leftLimit-(d.cardRect.X+14))
		if linkW > maxLinkW {
			linkW = maxLinkW
		}
		d.linkBt.Bounds = gfx.Rect{X: d.cardRect.X + 14, Y: btnY, W: linkW, H: btnH}
	} else {
		d.linkBt.Bounds = gfx.Rect{}
	}
}

func (d *releaseNotesDialog) HandleEvent(win *host.Window, ev host.Event, th *theme.Theme, now time.Time) (consumed, dirty bool) {
	if !d.Active() {
		return false, false
	}
	if win != nil {
		d.layout(gfx.Rect{W: win.WidthDIP(), H: win.HeightDIP()}, th)
	}
	if ev.Kind == host.EventKeyDown {
		if d.presence.Exiting() {
			return true, false
		}
		switch {
		case ev.VK == 0x1B: // Escape
			d.Close(th)
			return true, true
		case widget.IsTabKey(ev):
			d.focus.Move(d.focusables(), ev.Mods.Shift)
			return true, true
		case (ev.VK == 0x25 || ev.VK == 0x27) && !ev.Mods.Ctrl && !ev.Mods.Alt: // Left / Right
			d.focus.Move(d.focusables(), ev.VK == 0x25)
			return true, true
		case ev.VK == 0x26: // Up
			d.scroller.ScrollTo(d.scroller.Target()-42, true, now, th.ReducedMotion)
			return true, true
		case ev.VK == 0x28: // Down
			d.scroller.ScrollTo(d.scroller.Target()+42, true, now, th.ReducedMotion)
			return true, true
		case ev.VK == 0x21: // PageUp
			d.scroller.ScrollTo(d.scroller.Target()-max(float32(80), d.bodyRect.H-32), true, now, th.ReducedMotion)
			return true, true
		case ev.VK == 0x22: // PageDown
			d.scroller.ScrollTo(d.scroller.Target()+max(float32(80), d.bodyRect.H-32), true, now, th.ReducedMotion)
			return true, true
		}
		return true, d.focus.Key(win, ev, th)
	}

	var ptrKind uint8
	switch ev.Kind {
	case host.EventMouseMove:
		ptrKind = 1
	case host.EventMouseLeave:
		ptrKind = 2
	case host.EventMouseDown:
		ptrKind = 3
	case host.EventMouseUp:
		ptrKind = 4
	}
	if ptrKind != 0 {
		cBar, dBar := d.scroller.HandlePointer(ptrKind, ev.Button == host.ButtonLeft, ev.X, ev.Y, d.bodyRect, now, th.ReducedMotion, func(capOn bool) {
			if win != nil {
				if capOn {
					win.SetCapture()
				} else {
					win.ReleaseCapture()
				}
			}
		})
		if dBar {
			dirty = true
		}
		if cBar {
			return true, true
		}
	}
	if ev.Kind == host.EventMouseWheel && !ev.Horizontal && d.cardRect.Contains(ev.X, ev.Y) {
		d.scroller.OnWheel(ev.WheelDelta, host.WheelScrollLines(), now, th.ReducedMotion)
		return true, true
	}

	var c1, d1, c2, d2, c3, d3 bool
	if d.hasPrimary {
		c1, d1 = d.primaryBt.HandleEvent(win, ev, th)
	}
	c2, d2 = d.closeBt.HandleEvent(win, ev, th)
	if d.hasLink {
		c3, d3 = d.linkBt.HandleEvent(win, ev, th)
	}
	if c1 || c2 || c3 {
		return true, dirty || d1 || d2 || d3
	}
	if ev.Kind == host.EventMouseDown && !d.cardRect.Contains(ev.X, ev.Y) {
		d.Close(th)
		return true, true
	}
	return true, dirty || d1 || d2 || d3
}

func (d *releaseNotesDialog) Draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	if !d.Active() {
		return false
	}
	bounds := c.Bounds()
	d.layout(bounds, th)
	pal := th.Palette

	keep := false
	if _, a := d.scroller.Update(now); a {
		keep = true
	}
	scrimA, sa := d.scrim.Sample(now)
	scale, op, pa, _ := d.presence.Sample(now)
	if sa || pa {
		keep = true
	}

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

	// Elevation shadow matching ConfirmDialog.
	for i := 1; i <= 3; i++ {
		off := float32(i * 3)
		c.FillRoundedRect(
			gfx.Rect{X: d.cardRect.X - off*0.4, Y: d.cardRect.Y + off*0.6, W: d.cardRect.W + off*0.8, H: d.cardRect.H + off*0.6},
			theme.RadiusWindow+float32(i),
			gfx.RGBA(0, 0, 0, 0.08),
		)
	}
	c.DrawFluentSurface(d.cardRect, theme.RadiusWindow, pal.Flyout.WithAlpha(0.98), pal.StrokeStrong, pal.Bevel, th.Dark)

	// Header icon + title + optional version subtitle.
	iconR := gfx.Rect{X: d.cardRect.X + 20, Y: d.cardRect.Y + 20, W: 20, H: 20}
	icons.Draw(c, icons.Sparkles, iconR, pal.Accent)

	titleX := iconR.Right() + 10
	titleW := d.cardRect.Right() - 20 - titleX
	c.DrawText(d.title, gfx.Rect{X: titleX, Y: d.cardRect.Y + 17, W: titleW, H: 26}, gfx.TextStyle{
		Family:   th.FontDisplay,
		Size:     16,
		Weight:   com.DWRITE_FONT_WEIGHT_MEDIUM,
		VAlign:   gfx.VAlignCenter,
		Ellipsis: true,
	}, pal.Ink)

	headerBottom := d.cardRect.Y + 58
	if d.subtitle != "" {
		c.DrawText(d.subtitle, gfx.Rect{X: titleX, Y: d.cardRect.Y + 44, W: titleW, H: 18}, gfx.TextStyle{
			Family:   th.FontSans,
			Size:     12,
			VAlign:   gfx.VAlignCenter,
			Ellipsis: true,
		}, pal.Ink3)
		headerBottom = d.cardRect.Y + 74
	}
	c.Line(d.cardRect.X+1, headerBottom, d.cardRect.Right()-1, headerBottom, pal.Stroke, 1, false)

	// Scrollable formatted release notes body.
	c.PushClip(d.bodyRect)
	textR := gfx.Rect{
		X: d.bodyRect.X,
		Y: d.bodyRect.Y - d.scroller.Offset(),
		W: max(float32(120), d.bodyRect.W-12),
		H: d.bodyTextH + 8,
	}
	c.DrawText(d.body, textR, d.bodyStyle(th), pal.Ink2)
	if thumb, ok := d.scroller.ThumbRect(d.bodyRect); ok {
		thumbOp, _ := d.scroller.BarState()
		c.FillRoundedRect(thumb, thumb.W*0.5, pal.ScrollThumb.MulAlpha(thumbOp))
	}
	c.PopClip()

	// Footer divider and action buttons.
	divY := d.cardRect.Bottom() - 60
	c.Line(d.cardRect.X+1, divY, d.cardRect.Right()-1, divY, pal.Stroke, 1, false)

	if d.hasLink && d.linkBt.Draw(c, th, now) {
		keep = true
	}
	if d.hasPrimary && d.primaryBt.Draw(c, th, now) {
		keep = true
	}
	if d.closeBt.Draw(c, th, now) {
		keep = true
	}
	d.focus.Draw(c, th)

	c.PopOpacity()
	c.PopTransform()
	return keep
}
