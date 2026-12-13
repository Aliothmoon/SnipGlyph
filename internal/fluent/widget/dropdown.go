//go:build windows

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

// Dropdown implements an Argus-style Fluent ComboBox whose menu opens via a
// 167ms decelerating clip-reveal from the control edge and closes over 83ms
// linearly with NO opacity fade.
type Dropdown struct {
	Items    []string
	Selected int
	Disabled bool
	Bounds   gfx.Rect
	OnChange func(index int)

	open             bool
	hovered          bool
	hotItem          int
	scrollY          float32
	scrollToSelected bool
	draggingBar      bool
	dragOffset       float32
	hoverAnim        motion.FloatTween
	clipAnim         motion.FloatTween // 0 = closed, 1 = fully revealed
	popupRect        gfx.Rect
}

func NewDropdown(items []string, selected int) *Dropdown {
	return &Dropdown{
		Items:    items,
		Selected: selected,
		hotItem:  -1,
	}
}

func (d *Dropdown) IsOpen() bool { return d.open || d.clipAnim.Value() > 0.01 }

func (d *Dropdown) Close(th *theme.Theme) {
	if !d.open {
		return
	}
	d.open = false
	d.hotItem = -1
	d.draggingBar = false
	d.clipAnim.To(0, motion.DurDropdownClose, motion.Linear, th.ReducedMotion)
}

func (d *Dropdown) Open(th *theme.Theme) {
	if d.Disabled || len(d.Items) == 0 {
		return
	}
	d.open = true
	d.hotItem = d.Selected
	d.scrollToSelected = true
	d.draggingBar = false
	d.clipAnim.To(1, motion.DurDropdownOpen, motion.FluentDecel, th.ReducedMotion)
}

func (d *Dropdown) itemHeight() float32 { return 30 }

func (d *Dropdown) contentHeight() float32 {
	return float32(len(d.Items)) * d.itemHeight()
}

func (d *Dropdown) scrollbarMetrics(pr gfx.Rect) (track, thumb gfx.Rect, maxScroll float32, ok bool) {
	fullH := d.contentHeight() + 8
	maxScroll = fullH - pr.H
	if maxScroll <= 0.5 {
		return gfx.Rect{}, gfx.Rect{}, 0, false
	}
	track = gfx.Rect{X: pr.Right() - 6.5, Y: pr.Y + 6, W: 3.5, H: max(1, pr.H-12)}
	thumbH := max(20, track.H*(pr.H/fullH))
	if thumbH > track.H {
		thumbH = track.H
	}
	ratio := min(1, max(0, d.scrollY/maxScroll))
	thumbY := track.Y + (track.H-thumbH)*ratio
	thumb = gfx.Rect{X: track.X, Y: thumbY, W: track.W, H: thumbH}
	return track, thumb, maxScroll, true
}

func (d *Dropdown) ensureItemVisible(idx int, pr gfx.Rect) {
	if idx < 0 || idx >= len(d.Items) {
		return
	}
	ih := d.itemHeight()
	itemTop := float32(idx) * ih
	itemBot := itemTop + ih
	viewH := max(ih, pr.H-8)
	if itemTop < d.scrollY {
		d.scrollY = itemTop
	} else if itemBot > d.scrollY+viewH {
		d.scrollY = itemBot - viewH
	}
	maxScroll := max(0, d.contentHeight()+8-pr.H)
	d.scrollY = min(maxScroll, max(0, d.scrollY))
}

func (d *Dropdown) computePopupRect(winH float32) gfx.Rect {
	fullH := d.contentHeight() + 8
	h := fullH
	w := max(d.Bounds.W, 120)
	y := d.Bounds.Bottom() + 4
	if winH > 0 {
		belowAvail := winH - y - 8
		aboveAvail := d.Bounds.Y - 12
		if h > belowAvail && aboveAvail > belowAvail && aboveAvail >= 96 {
			if h > aboveAvail {
				h = max(96, aboveAvail)
			}
			y = d.Bounds.Y - h - 4
		} else if h > belowAvail && belowAvail >= 96 {
			h = belowAvail
		}
	}
	pr := gfx.Rect{X: d.Bounds.X, Y: y, W: w, H: h}
	if d.scrollToSelected {
		d.scrollToSelected = false
		d.ensureItemVisible(d.Selected, pr)
	}
	maxScroll := max(0, fullH-h)
	if d.scrollY > maxScroll {
		d.scrollY = maxScroll
	}
	if d.scrollY < 0 {
		d.scrollY = 0
	}
	return pr
}

// HandleOverlayEvent intercepts events while the dropdown popup is open.
// Call this BEFORE regular page controls so clicks outside close the popup cleanly.
func (d *Dropdown) HandleOverlayEvent(win *host.Window, ev host.Event, th *theme.Theme, winH float32) (consumed, dirty bool) {
	if !d.open {
		return false, false
	}
	d.popupRect = d.computePopupRect(winH)

	switch ev.Kind {
	case host.EventMouseUp:
		if d.draggingBar {
			d.draggingBar = false
			return true, true
		}

	case host.EventMouseLeave:
		changed := false
		if d.draggingBar {
			d.draggingBar = false
			changed = true
		}
		if d.hotItem != -1 {
			d.hotItem = -1
			changed = true
		}
		return false, changed

	case host.EventMouseWheel:
		if d.popupRect.Contains(ev.X, ev.Y) {
			maxScroll := max(0, d.contentHeight()+8-d.popupRect.H)
			if maxScroll > 0 {
				step := d.itemHeight() * 2 * (float32(-ev.WheelDelta) / 120.0)
				if step == 0 {
					if ev.WheelDelta > 0 {
						step = -d.itemHeight()
					} else if ev.WheelDelta < 0 {
						step = d.itemHeight()
					}
				}
				d.scrollY = min(maxScroll, max(0, d.scrollY+step))
				return true, true
			}
			return true, false
		}

	case host.EventMouseMove:
		if d.draggingBar {
			if track, thumb, maxScroll, ok := d.scrollbarMetrics(d.popupRect); ok && track.H > thumb.H {
				top := ev.Y - d.dragOffset
				frac := min(1, max(0, (top-track.Y)/(track.H-thumb.H)))
				d.scrollY = frac * maxScroll
			}
			return true, true
		}
		if d.popupRect.Contains(ev.X, ev.Y) {
			if _, _, _, hasBar := d.scrollbarMetrics(d.popupRect); hasBar && ev.X >= d.popupRect.Right()-12 {
				if d.hotItem != -1 {
					d.hotItem = -1
					dirty = true
				}
				if win != nil {
					win.SetCursor(host.CursorArrow)
				}
				return true, dirty
			}
			idx := int((ev.Y - d.popupRect.Y - 4 + d.scrollY) / d.itemHeight())
			if idx < 0 || idx >= len(d.Items) {
				idx = -1
			}
			if idx != d.hotItem {
				d.hotItem = idx
				dirty = true
			}
			if win != nil {
				win.SetCursor(host.CursorHand)
			}
			return true, dirty
		}
		if d.hotItem != -1 {
			d.hotItem = -1
			dirty = true
		}
		return false, dirty

	case host.EventMouseDown:
		if ev.Button != host.ButtonLeft {
			d.Close(th)
			return true, true
		}
		if d.popupRect.Contains(ev.X, ev.Y) {
			if track, thumb, maxScroll, ok := d.scrollbarMetrics(d.popupRect); ok && ev.X >= d.popupRect.Right()-12 {
				if ev.Y >= thumb.Y && ev.Y <= thumb.Bottom() {
					d.draggingBar = true
					d.dragOffset = ev.Y - thumb.Y
				} else {
					frac := min(1, max(0, (ev.Y-track.Y-thumb.H*0.5)/max(1, track.H-thumb.H)))
					d.scrollY = frac * maxScroll
					d.draggingBar = true
					d.dragOffset = thumb.H * 0.5
				}
				return true, true
			}
			idx := int((ev.Y - d.popupRect.Y - 4 + d.scrollY) / d.itemHeight())
			if idx >= 0 && idx < len(d.Items) {
				changed := idx != d.Selected
				d.Selected = idx
				d.Close(th)
				if changed && d.OnChange != nil {
					d.OnChange(idx)
				}
				return true, true
			}
		}
		if d.Bounds.Contains(ev.X, ev.Y) {
			d.Close(th)
			return true, true
		}
		d.Close(th)
		return false, true

	case host.EventKeyDown:
		switch ev.VK {
		case 0x1B: // Escape
			d.Close(th)
			return true, true
		case 0x26: // Up
			if d.hotItem > 0 {
				d.hotItem--
			} else {
				d.hotItem = len(d.Items) - 1
			}
			d.ensureItemVisible(d.hotItem, d.popupRect)
			return true, true
		case 0x28: // Down
			d.hotItem = (d.hotItem + 1) % len(d.Items)
			d.ensureItemVisible(d.hotItem, d.popupRect)
			return true, true
		case 0x0D: // Enter
			if d.hotItem >= 0 && d.hotItem < len(d.Items) {
				changed := d.hotItem != d.Selected
				d.Selected = d.hotItem
				d.Close(th)
				if changed && d.OnChange != nil {
					d.OnChange(d.Selected)
				}
			} else {
				d.Close(th)
			}
			return true, true
		}
	}
	return false, false
}

// HandleEvent handles pointer interactions with the closed dropdown button itself.
func (d *Dropdown) HandleEvent(win *host.Window, ev host.Event, th *theme.Theme) (consumed, dirty bool) {
	if d.Disabled || d.Bounds.Empty() {
		return false, false
	}
	switch ev.Kind {
	case host.EventMouseMove:
		in := d.Bounds.Contains(ev.X, ev.Y)
		if in != d.hovered {
			d.hovered = in
			target := float32(0)
			if in {
				target = 1
			}
			d.hoverAnim.To(target, motion.DurHover, motion.FluentDecel, th.ReducedMotion)
			dirty = true
		}
		if in {
			if win != nil {
				win.SetCursor(host.CursorHand)
			}
			return true, dirty
		}
	case host.EventMouseLeave:
		if d.hovered {
			d.hovered = false
			d.hoverAnim.To(0, motion.DurHoverOut, motion.FluentDecel, th.ReducedMotion)
			dirty = true
		}
	case host.EventMouseDown:
		if ev.Button == host.ButtonLeft && d.Bounds.Contains(ev.X, ev.Y) {
			if d.open {
				d.Close(th)
			} else {
				d.Open(th)
			}
			return true, true
		}
	}
	return false, dirty
}

func (d *Dropdown) Draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	if d.Bounds.Empty() {
		return false
	}
	pal := th.Palette
	hp, ha := d.hoverAnim.Sample(now)
	bg := pal.Control.Lerp(pal.ControlHover, hp)
	if d.open {
		bg = pal.LayerStrong
	}
	c.DrawFluentSurface(d.Bounds, theme.RadiusControl, bg, pal.Stroke, pal.Bevel, th.Dark)

	label := ""
	if d.Selected >= 0 && d.Selected < len(d.Items) {
		label = d.Items[d.Selected]
	}
	fg := pal.Ink
	if d.Disabled {
		fg = pal.Ink3
	}
	c.DrawText(label, gfx.Rect{X: d.Bounds.X + 10, Y: d.Bounds.Y, W: max(1, d.Bounds.W-34), H: d.Bounds.H}, gfx.TextStyle{
		Family:   th.FontSans,
		Size:     theme.BaseFontSize,
		VAlign:   gfx.VAlignCenter,
		Ellipsis: true,
	}, fg)
	icons.Draw(c, icons.ChevronDown, gfx.Rect{X: d.Bounds.Right() - 22, Y: d.Bounds.Y + (d.Bounds.H-12)*0.5, W: 12, H: 12}, pal.Ink2)
	return ha
}

// DrawOverlay paints the clip-revealed dropdown list on top of everything else.
func (d *Dropdown) DrawOverlay(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	prog, anim := d.clipAnim.Sample(now)
	if prog <= 0.005 {
		return anim
	}
	pal := th.Palette
	pr := d.computePopupRect(c.Height())
	d.popupRect = pr
	_, thumb, _, hasBar := d.scrollbarMetrics(pr)

	// Clip-reveal from control edge (downward if below, upward if flipped above).
	clipH := pr.H * prog
	clipR := gfx.Rect{X: pr.X - 2, Y: pr.Y - 2, W: pr.W + 4, H: clipH + 4}
	if pr.Y < d.Bounds.Y {
		clipR.Y = pr.Bottom() - clipH - 2
	}

	c.PushClip(clipR)
	c.DrawFluentSurface(pr, theme.RadiusCard, pal.Flyout, pal.StrokeStrong, gfx.Color{}, th.Dark)
	c.PushClip(gfx.Rect{X: pr.X + 2, Y: pr.Y + 4, W: pr.W - 4, H: max(1, pr.H-8)})
	ih := d.itemHeight()
	itemW := pr.W - 8
	if hasBar {
		itemW = max(1, pr.W-14)
	}
	for i, item := range d.Items {
		ir := gfx.Rect{X: pr.X + 4, Y: pr.Y + 4 + float32(i)*ih - d.scrollY, W: itemW, H: ih}
		if ir.Bottom() < pr.Y || ir.Y > pr.Bottom() {
			continue
		}
		if i == d.Selected {
			c.FillRoundedRect(ir, 4, pal.SelectedBg)
			c.FillRoundedRect(gfx.Rect{X: ir.X, Y: ir.Y + 7, W: 3, H: ir.H - 14}, 1.5, pal.Accent)
		} else if i == d.hotItem {
			c.FillRoundedRect(ir, 4, pal.HoverStrong)
		}
		weight := com.DWRITE_FONT_WEIGHT_REGULAR
		if i == d.Selected {
			weight = com.DWRITE_FONT_WEIGHT_MEDIUM
		}
		c.DrawText(item, gfx.Rect{X: ir.X + 12, Y: ir.Y, W: max(1, ir.W-18), H: ir.H}, gfx.TextStyle{
			Family:   th.FontSans,
			Size:     theme.BaseFontSize,
			Weight:   weight,
			VAlign:   gfx.VAlignCenter,
			Ellipsis: true,
		}, pal.Ink)
	}
	c.PopClip()
	if hasBar {
		barCol := pal.ScrollThumbHover
		if d.draggingBar {
			barCol = pal.Ink2.WithAlpha(0.65)
		}
		c.FillRoundedRect(thumb, thumb.W*0.5, barCol)
	}
	c.PopClip()
	return anim
}
