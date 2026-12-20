//go:build windows

package widget

import (
	"image"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
)

// TitleBar is an Argus-style 44 DIP integrated frameless title bar with
// continuous drag region, optional brand icon/subtitle, custom action buttons
// (e.g. pin), and native-style minimize/maximize/close controls.
type TitleBar struct {
	Title      string
	Subtitle   string
	Icon       icons.ID
	ShowMin    bool
	ShowMax    bool
	Height     float32
	Extra      []*Button
	OnMinimize func()
	OnMaximize func()
	OnClose    func()
	// Tip, when set, is the window's own tooltip; the title bar aims it at the button under
	// the pointer. Without one the title bar shows the shared floating tooltip instead.
	Tip *Tooltip

	minBtn   Button
	maxBtn   Button
	closeBtn Button
	bounds   gfx.Rect
	tipOn    bool    // a tooltip of ours is up
	tipMuted *Button // clicked, so left unnamed until the pointer leaves it
}

func NewTitleBar(title string, icon icons.ID) *TitleBar {
	tb := &TitleBar{
		Title:  title,
		Icon:   icon,
		Height: theme.TitlebarHeight,
	}
	tb.minBtn = Button{Kind: ButtonIcon, Icon: icons.Minimize}
	tb.maxBtn = Button{Kind: ButtonIcon, Icon: icons.Maximize}
	tb.closeBtn = Button{Kind: ButtonIcon, Icon: icons.Close, Danger: true}
	return tb
}

func (tb *TitleBar) Layout(winW float32, maximized bool) {
	h := tb.Height
	if h <= 0 {
		h = theme.TitlebarHeight
	}
	tb.bounds = gfx.Rect{X: 0, Y: 0, W: winW, H: h}

	const btnW float32 = 36
	const btnH float32 = 28
	btnY := (h - btnH) * 0.5
	var x float32
	if maximized {
		// Fitts's Law: extend close button flush to top-right screen corner when maximized.
		tb.closeBtn.Bounds = gfx.Rect{X: winW - 44, Y: 0, W: 44, H: h}
		x = winW - 44
	} else {
		x = winW - 8 - btnW
		tb.closeBtn.Bounds = gfx.Rect{X: x, Y: btnY, W: btnW, H: btnH}
	}
	tb.closeBtn.OnClick = tb.OnClose
	tb.closeBtn.Tooltip = i18n.Tr("关闭")
	tb.minBtn.Tooltip = i18n.Tr("最小化")

	if tb.ShowMax {
		x -= btnW + 2
		if maximized {
			tb.maxBtn.Icon, tb.maxBtn.Tooltip = icons.Restore, i18n.Tr("还原")
		} else {
			tb.maxBtn.Icon, tb.maxBtn.Tooltip = icons.Maximize, i18n.Tr("最大化")
		}
		tb.maxBtn.Bounds = gfx.Rect{X: x, Y: btnY, W: btnW, H: btnH}
		tb.maxBtn.OnClick = tb.OnMaximize
	} else {
		tb.maxBtn.Bounds = gfx.Rect{}
	}

	if tb.ShowMin {
		x -= btnW + 2
		tb.minBtn.Bounds = gfx.Rect{X: x, Y: btnY, W: btnW, H: btnH}
		tb.minBtn.OnClick = tb.OnMinimize
	} else {
		tb.minBtn.Bounds = gfx.Rect{}
	}

	for i := len(tb.Extra) - 1; i >= 0; i-- {
		eb := tb.Extra[i]
		w := float32(30)
		if eb.Text != "" {
			w = 72
		}
		x -= w + 4
		eb.Bounds = gfx.Rect{X: x, Y: btnY, W: w, H: btnH}
	}
}

// HitTest classifies a point for WM_NCHITTEST: returns HitCaption on empty
// titlebar areas (enabling native Aero Snap drag) and HitClient on buttons.
func (tb *TitleBar) HitTest(x, y float32) host.HitResult {
	if !tb.bounds.Contains(x, y) {
		return host.HitClient
	}
	if tb.closeBtn.Bounds.Contains(x, y) || tb.maxBtn.Bounds.Contains(x, y) || tb.minBtn.Bounds.Contains(x, y) {
		return host.HitClient
	}
	for _, eb := range tb.Extra {
		if eb.Bounds.Contains(x, y) {
			return host.HitClient
		}
	}
	return host.HitCaption
}

func (tb *TitleBar) buttons() []*Button {
	buttons := []*Button{&tb.closeBtn}
	if tb.ShowMax {
		buttons = append(buttons, &tb.maxBtn)
	}
	if tb.ShowMin {
		buttons = append(buttons, &tb.minBtn)
	}
	return append(buttons, tb.Extra...)
}

func (tb *TitleBar) HandleEvent(win *host.Window, ev host.Event, th *theme.Theme) (consumed, dirty bool) {
	for _, b := range tb.buttons() {
		c, d := b.HandleEvent(win, ev, th)
		if d {
			dirty = true
		}
		if c {
			consumed = true
		}
	}
	tb.updateTip(win, ev)
	return consumed, dirty
}

// updateTip names the button under the pointer, and takes the name down again once the
// pointer moves off, leaves, clicks, scrolls or types. As with Windows' own tooltips, a
// clicked button stays unnamed until the pointer leaves it, and a window fading out names
// nothing: a click on close must not bring the floating tooltip back for a window about to
// be gone, as nothing would take it down again.
func (tb *TitleBar) updateTip(win *host.Window, ev host.Event) {
	switch ev.Kind {
	case host.EventMouseMove:
		b := tb.buttonAt(ev.X, ev.Y)
		if b != tb.tipMuted {
			tb.tipMuted = nil
		}
		if b != nil && b != tb.tipMuted && !win.Leaving() {
			tb.tipOn = true
			if tb.Tip != nil {
				tb.Tip.SetTargetWithShortcut(b.Tooltip, b.Shortcut, b.Bounds, time.Now())
			} else if win != nil {
				ShowPopupTooltip(screenRect(win, b.Bounds), b.Tooltip, b.Shortcut)
			}
			return
		}
	case host.EventMouseDown, host.EventMouseDoubleClick:
		tb.tipMuted = tb.buttonAt(ev.X, ev.Y)
	case host.EventMouseLeave:
		tb.tipMuted = nil
	case host.EventMouseWheel, host.EventKeyDown, host.EventDeactivate, host.EventBlur, host.EventResize:
	default:
		return
	}
	if !tb.tipOn {
		return
	}
	tb.tipOn = false
	if tb.Tip != nil {
		tb.Tip.Dismiss()
	} else {
		HidePopupTooltip()
	}
}

// buttonAt is the title-bar button with a tooltip under (x, y), disabled or not.
func (tb *TitleBar) buttonAt(x, y float32) *Button {
	for _, b := range tb.buttons() {
		if b.Tooltip != "" && b.Bounds.Contains(x, y) {
			return b
		}
	}
	return nil
}

// screenRect converts r from win's client DIPs to screen pixels.
func screenRect(win *host.Window, r gfx.Rect) image.Rectangle { return win.ClientRectToScreen(r) }

func (tb *TitleBar) HoveredTooltip() (string, gfx.Rect, bool) {
	for _, b := range tb.buttons() {
		if b.Hovered() && b.Tooltip != "" {
			return b.Tooltip, b.Bounds, true
		}
	}
	return "", gfx.Rect{}, false
}

func (tb *TitleBar) Draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	pal := th.Palette
	keep := false

	x := float32(14)
	if tb.Icon != icons.None {
		icons.Draw(c, tb.Icon, gfx.Rect{X: x, Y: (tb.bounds.H - 15) * 0.5, W: 15, H: 15}, pal.Accent)
		x += 22
	}

	titleRight := tb.closeBtn.Bounds.X - 8
	if tb.ShowMax && !tb.maxBtn.Bounds.Empty() {
		titleRight = tb.maxBtn.Bounds.X - 8
	}
	if tb.ShowMin && !tb.minBtn.Bounds.Empty() {
		titleRight = tb.minBtn.Bounds.X - 8
	}
	if len(tb.Extra) > 0 && !tb.Extra[0].Bounds.Empty() {
		titleRight = tb.Extra[0].Bounds.X - 8
	}

	st := gfx.TextStyle{
		Family:   th.FontSans,
		Size:     13,
		Weight:   com.DWRITE_FONT_WEIGHT_MEDIUM,
		VAlign:   gfx.VAlignCenter,
		Ellipsis: true,
	}
	tw, _ := c.Device().MeasureText(tb.Title, st, max(1, titleRight-x), tb.bounds.H)
	c.DrawText(tb.Title, gfx.Rect{X: x, Y: 0, W: max(1, min(tw+4, titleRight-x)), H: tb.bounds.H}, st, pal.Ink)

	if tb.Subtitle != "" && x+tw+16 < titleRight {
		sx := x + tw + 10
		subSt := gfx.TextStyle{Family: th.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter, Ellipsis: true}
		sw, _ := c.Device().MeasureText(tb.Subtitle, subSt, max(1, titleRight-sx-12), 20)
		pillW := min(sw+14, titleRight-sx)
		if pillW > 20 {
			pillR := gfx.Rect{X: sx, Y: (tb.bounds.H - 20) * 0.5, W: pillW, H: 20}
			c.FillRoundedRect(pillR, 10, pal.HoverStrong)
			c.DrawText(tb.Subtitle, pillR.Inset(7, 0), subSt, pal.Ink2)
		}
	}

	for _, eb := range tb.Extra {
		if eb.Draw(c, th, now) {
			keep = true
		}
	}
	if tb.ShowMin && tb.minBtn.Draw(c, th, now) {
		keep = true
	}
	if tb.ShowMax && tb.maxBtn.Draw(c, th, now) {
		keep = true
	}
	if tb.closeBtn.Draw(c, th, now) {
		keep = true
	}
	return keep
}
