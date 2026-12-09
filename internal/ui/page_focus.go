//go:build windows

package ui

import (
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

// pageFocus is keyboard focus for a page of buttons, dropdowns and text fields: Tab and
// Shift+Tab walk the controls in the order the page lists them, and Enter, Space or the
// arrows act on the focused control once Tab has made the ring visible. A text field shows
// focus with its caret, so moving onto one focuses the field itself.
type pageFocus struct{ widget.FocusChain }

// move takes focus to the next (or previous) control, starting from the text field that has
// the caret if there is one.
func (f *pageFocus) move(win *host.Window, items []widget.Focusable, back bool, th *theme.Theme) {
	for _, it := range items {
		if ef, ok := it.(editorFocus); ok && ef.ed.Focused() {
			f.SetQuiet(it)
		}
	}
	if ef, ok := f.Current().(editorFocus); ok {
		ef.ed.Focus(win, false, th.ReducedMotion)
	}
	if ef, ok := f.Move(items, back).(editorFocus); ok {
		ef.ed.Focus(win, true, th.ReducedMotion)
	}
}

// key passes a key to the focused control while its ring shows; text fields handle their
// own keys.
func (f *pageFocus) key(win *host.Window, ev host.Event, th *theme.Theme) bool {
	if !f.Visible() {
		return false
	}
	if _, ok := f.Current().(editorFocus); ok {
		return false
	}
	return f.Key(win, ev, th)
}

// at moves focus quietly to the control under a click, or drops it.
func (f *pageFocus) at(items []widget.Focusable, x, y float32) {
	for _, it := range items {
		r, _ := it.FocusRect()
		if ef, ok := it.(editorFocus); ok {
			r = ef.ed.Bounds()
		}
		if r.Contains(x, y) {
			f.SetQuiet(it)
			return
		}
	}
	f.Clear()
}

// areaFocus lets Tab land on a list or other area whose keys the page handles itself; the
// ring goes around the area. Pages keep one and pass its address: a func field makes the
// value itself incomparable.
type areaFocus struct {
	r   *gfx.Rect
	can func() bool
}

func (a *areaFocus) CanFocus() bool                                     { return !a.r.Empty() && (a.can == nil || a.can()) }
func (a *areaFocus) FocusRect() (gfx.Rect, float32)                     { return *a.r, theme.RadiusCard }
func (*areaFocus) FocusKey(*host.Window, host.Event, *theme.Theme) bool { return false }
