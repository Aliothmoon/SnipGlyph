//go:build windows

package widget

import (
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

// Virtual-key codes used by keyboard focus.
const (
	vkTab   = 0x09
	vkEnter = 0x0D
	vkSpace = 0x20
	vkLeft  = 0x25
	vkUp    = 0x26
	vkRight = 0x27
	vkDown  = 0x28
	vkF4    = 0x73
)

// IsTabKey reports a plain Tab or Shift+Tab press, the keys that move keyboard focus.
func IsTabKey(ev host.Event) bool {
	return ev.Kind == host.EventKeyDown && ev.VK == vkTab && !ev.Mods.Ctrl && !ev.Mods.Alt
}

// Focusable is a control that Tab can move keyboard focus to.
type Focusable interface {
	CanFocus() bool
	// FocusRect is where the focus ring goes; an empty rect means the control shows
	// focus itself (a text field's caret).
	FocusRect() (r gfx.Rect, radius float32)
	// FocusKey acts on a key pressed while the control has focus and reports whether
	// the key was used.
	FocusKey(win *host.Window, ev host.Event, th *theme.Theme) bool
}

// FocusChain tracks which control has keyboard focus. Tab and Shift+Tab walk the controls
// in the order a page lists them. The ring shows only after keyboard use, so a mouse
// click moves focus silently (like CSS :focus-visible).
type FocusChain struct {
	cur     Focusable
	visible bool
}

func (f *FocusChain) Current() Focusable { return f.cur }

// Visible reports whether the ring is showing.
func (f *FocusChain) Visible() bool { return f.cur != nil && f.visible }

// Clear drops focus.
func (f *FocusChain) Clear() { f.cur, f.visible = nil, false }

// SetQuiet focuses x without showing the ring, as after a click.
func (f *FocusChain) SetQuiet(x Focusable) { f.cur, f.visible = x, false }

// Focus focuses x and shows the ring, as when a dialog opens on its default button.
func (f *FocusChain) Focus(x Focusable) { f.cur, f.visible = x, x != nil }

// Move focuses the control after (or before) the current one in items, wrapping and
// skipping controls that cannot take focus, and shows the ring.
func (f *FocusChain) Move(items []Focusable, back bool) Focusable {
	n := len(items)
	idx := -1
	for i, it := range items {
		if it == f.cur {
			idx = i
			break
		}
	}
	for step := 1; step <= n; step++ {
		var j int
		switch {
		case idx < 0 && back:
			j = n - step
		case idx < 0:
			j = step - 1
		case back:
			j = ((idx-step)%n + n) % n
		default:
			j = (idx + step) % n
		}
		if items[j].CanFocus() {
			f.cur, f.visible = items[j], true
			return f.cur
		}
	}
	f.Clear()
	return nil
}

// Key passes a key press to the focused control.
func (f *FocusChain) Key(win *host.Window, ev host.Event, th *theme.Theme) bool {
	if f.cur == nil || ev.Kind != host.EventKeyDown || !f.cur.CanFocus() {
		return false
	}
	if f.cur.FocusKey(win, ev, th) {
		f.visible = true
		return true
	}
	return false
}

// Draw paints the Windows 11 focus visual: a 2 DIP ring in the text colour just outside
// the focused control.
func (f *FocusChain) Draw(c *gfx.Canvas, th *theme.Theme) {
	if !f.Visible() {
		return
	}
	r, radius := f.cur.FocusRect()
	if r.Empty() {
		return
	}
	c.StrokeRoundedRect(r.Inset(-3, -3), radius+3, th.Palette.Ink, 2)
}

func activateKey(ev host.Event) bool {
	return !ev.Mods.Ctrl && !ev.Mods.Alt && (ev.VK == vkEnter || ev.VK == vkSpace)
}

func (b *Button) CanFocus() bool { return !b.Disabled && !b.Bounds.Empty() }

func (b *Button) FocusRect() (gfx.Rect, float32) { return b.Bounds, theme.RadiusControl }

func (b *Button) FocusKey(_ *host.Window, ev host.Event, _ *theme.Theme) bool {
	if !activateKey(ev) {
		return false
	}
	if b.OnClick != nil {
		b.OnClick()
	}
	return true
}

func (t *Toggle) CanFocus() bool { return !t.Disabled && !t.Bounds.Empty() }

func (t *Toggle) FocusRect() (gfx.Rect, float32) { return t.Bounds, t.Bounds.H * 0.5 }

func (t *Toggle) FocusKey(_ *host.Window, ev host.Event, th *theme.Theme) bool {
	if !activateKey(ev) {
		return false
	}
	t.SetChecked(!t.Checked, th)
	if t.OnChange != nil {
		t.OnChange(t.Checked)
	}
	return true
}

func (d *Dropdown) CanFocus() bool { return !d.Disabled && !d.Bounds.Empty() && len(d.Items) > 0 }

func (d *Dropdown) FocusRect() (gfx.Rect, float32) { return d.Bounds, theme.RadiusControl }

// FocusKey opens the list on Enter, Space, F4 or Alt+Down (the overlay then takes the
// arrows), and steps through the items with Up and Down while closed, like a combo box.
func (d *Dropdown) FocusKey(_ *host.Window, ev host.Event, th *theme.Theme) bool {
	switch {
	case activateKey(ev) || ev.VK == vkF4 || (ev.VK == vkDown && ev.Mods.Alt):
		d.Open(th) // highlights the selected item for the arrow keys
		return true
	case (ev.VK == vkUp || ev.VK == vkDown) && !ev.Mods.Ctrl && !ev.Mods.Alt:
		next := d.Selected - 1
		if ev.VK == vkDown {
			next = d.Selected + 1
		}
		if next >= 0 && next < len(d.Items) {
			d.Selected = next
			if d.OnChange != nil {
				d.OnChange(next)
			}
		}
		return true
	}
	return false
}

func (s *SegmentedControl) CanFocus() bool {
	return !s.Disabled && !s.Bounds.Empty() && len(s.Items) > 0
}

func (s *SegmentedControl) FocusRect() (gfx.Rect, float32) { return s.Bounds, 6 }

// FocusKey moves the selection with Left and Right, like a radio group.
func (s *SegmentedControl) FocusKey(_ *host.Window, ev host.Event, th *theme.Theme) bool {
	if ev.Mods.Ctrl || ev.Mods.Alt || (ev.VK != vkLeft && ev.VK != vkRight) {
		return false
	}
	next := s.Selected - 1
	if ev.VK == vkRight {
		next = s.Selected + 1
	}
	if next >= 0 && next < len(s.Items) {
		s.SetSelected(next, th)
		if s.OnChange != nil {
			s.OnChange(next)
		}
	}
	return true
}

func (h *HotkeyBox) CanFocus() bool { return !h.Bounds.Empty() }

func (h *HotkeyBox) FocusRect() (gfx.Rect, float32) { return h.Bounds, theme.RadiusControl }

// FocusKey starts recording on Enter or Space; the box then takes the next key combination.
func (h *HotkeyBox) FocusKey(_ *host.Window, ev host.Event, th *theme.Theme) bool {
	if !activateKey(ev) || h.recording {
		return false
	}
	h.SetRecording(true, th)
	return true
}
