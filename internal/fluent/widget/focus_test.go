//go:build windows

package widget

import (
	"testing"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

func TestFocusChainMovesAndSkipsDisabled(t *testing.T) {
	r := gfx.Rect{W: 40, H: 20}
	a := &Button{Bounds: r}
	b := &Button{Bounds: r, Disabled: true}
	c := NewToggle(false)
	c.Bounds = r
	items := []Focusable{a, b, c}

	var f FocusChain
	if got := f.Move(items, false); got != Focusable(a) || !f.Visible() {
		t.Fatalf("first Tab = %v, want the first button with the ring shown", got)
	}
	if got := f.Move(items, false); got != Focusable(c) {
		t.Fatalf("second Tab = %v, want the toggle (the disabled button is skipped)", got)
	}
	if got := f.Move(items, false); got != Focusable(a) {
		t.Fatalf("Tab past the end = %v, want to wrap to the first button", got)
	}
	if got := f.Move(items, true); got != Focusable(c) {
		t.Fatalf("Shift+Tab from the first = %v, want to wrap to the toggle", got)
	}

	f.SetQuiet(a)
	if f.Visible() {
		t.Fatal("a click must move focus without showing the ring")
	}
}

func TestFocusKeysActivateControls(t *testing.T) {
	th := theme.Resolve(theme.DefaultSettings())
	r := gfx.Rect{W: 120, H: 32}
	key := func(vk uint32) host.Event { return host.Event{Kind: host.EventKeyDown, VK: vk} }

	clicked := false
	bt := &Button{Bounds: r, OnClick: func() { clicked = true }}
	var f FocusChain
	f.SetQuiet(bt)
	if !f.Key(nil, key(vkSpace), th) || !clicked || !f.Visible() {
		t.Fatal("Space on a focused button must click it and show the ring")
	}

	tog := NewToggle(false)
	tog.Bounds = r
	f.SetQuiet(tog)
	f.Key(nil, key(vkEnter), th)
	if !tog.Checked {
		t.Fatal("Enter on a focused toggle must switch it on")
	}

	seg := NewSegmentedControl([]string{"a", "b", "c"}, 0)
	seg.Bounds = r
	changed := -1
	seg.OnChange = func(i int) { changed = i }
	f.SetQuiet(seg)
	f.Key(nil, key(vkRight), th)
	if seg.Selected != 1 || changed != 1 {
		t.Fatalf("Right on a segmented control: selected=%d changed=%d, want 1", seg.Selected, changed)
	}
	f.Key(nil, key(vkLeft), th)
	f.Key(nil, key(vkLeft), th)
	if seg.Selected != 0 {
		t.Fatalf("Left past the first segment: selected=%d, want 0", seg.Selected)
	}

	dd := NewDropdown([]string{"x", "y"}, 0)
	dd.Bounds = r
	f.SetQuiet(dd)
	f.Key(nil, key(vkDown), th)
	if dd.Selected != 1 || dd.IsOpen() {
		t.Fatalf("Down on a closed dropdown: selected=%d open=%v, want 1 and closed", dd.Selected, dd.IsOpen())
	}
	f.Key(nil, key(vkEnter), th)
	if !dd.IsOpen() {
		t.Fatal("Enter on a focused dropdown must open it")
	}
}

func TestConfirmDialogKeyboard(t *testing.T) {
	th := theme.Resolve(theme.DefaultSettings())
	key := func(vk uint32, shift bool) host.Event {
		return host.Event{Kind: host.EventKeyDown, VK: vk, Mods: host.Modifiers{Shift: shift}}
	}
	d := NewConfirmDialog()
	confirmed := 0
	open := func(danger bool) {
		d.Open("t", "m", "OK", "Cancel", danger, func() { confirmed++ }, th)
		d.layout(gfx.Rect{W: 800, H: 600}, th)
	}
	// Closed: still fading out, or already gone when the system turns animations off.
	closing := func() bool { return d.presence.Exiting() || !d.presence.Visible() }

	open(true)
	if d.focus.Current() != Focusable(&d.cancelBt) || !d.focus.Visible() {
		t.Fatal("a destructive dialog must open with the ring on Cancel")
	}
	d.HandleEvent(nil, key(vkEnter, false), th)
	if confirmed != 0 || !closing() {
		t.Fatalf("Enter on Cancel: confirmed=%d closing=%v, want the dialog closed unconfirmed", confirmed, closing())
	}

	open(true)
	d.HandleEvent(nil, key(vkTab, true), th)
	if d.focus.Current() != Focusable(&d.confirmBt) {
		t.Fatal("Shift+Tab from Cancel must focus the confirm button")
	}
	d.HandleEvent(nil, key(vkRight, false), th)
	if d.focus.Current() != Focusable(&d.cancelBt) {
		t.Fatal("Right from the confirm button must focus Cancel")
	}
	d.HandleEvent(nil, key(vkLeft, false), th)
	d.HandleEvent(nil, key(vkSpace, false), th)
	if confirmed != 1 {
		t.Fatalf("Space on the focused confirm button: confirmed=%d, want 1", confirmed)
	}

	open(false)
	if d.focus.Current() != Focusable(&d.confirmBt) {
		t.Fatal("a non-destructive dialog must open on its confirm button")
	}
	d.HandleEvent(nil, key(vkEnter, false), th)
	if confirmed != 2 {
		t.Fatalf("Enter on a non-destructive dialog: confirmed=%d, want 2", confirmed)
	}

	open(false)
	d.HandleEvent(nil, key(0x1B, false), th)
	if confirmed != 2 || !closing() {
		t.Fatal("Esc must close the dialog without confirming")
	}
}
