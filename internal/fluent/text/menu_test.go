//go:build windows

package text

import (
	"image"
	"testing"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
)

// fakeClipboard swaps the clipboard and the menu for test doubles and returns the menus shown.
func fakeClipboard(t *testing.T, content *string) *[][]widget.MenuItem {
	t.Helper()
	w, r, h, m := clipWrite, clipRead, clipHasText, showMenu
	t.Cleanup(func() { clipWrite, clipRead, clipHasText, showMenu = w, r, h, m })
	var menus [][]widget.MenuItem
	clipWrite = func(s string) { *content = s }
	clipRead = func() string { return *content }
	clipHasText = func() bool { return *content != "" }
	showMenu = func(_ image.Point, items []widget.MenuItem, _ func()) error {
		menus = append(menus, items)
		return nil
	}
	return &menus
}

func rightClick(ed *Editor, th *theme.Theme) {
	ed.HandleEvent(nil, host.Event{Kind: host.EventMouseDown, Button: host.ButtonRight, X: 10, Y: 10}, th)
	ed.HandleEvent(nil, host.Event{Kind: host.EventMouseUp, Button: host.ButtonRight, X: 10, Y: 10}, th)
}

func item(t *testing.T, items []widget.MenuItem, label string) widget.MenuItem {
	t.Helper()
	for _, it := range items {
		if it.Text == i18n.Tr(label) {
			return it
		}
	}
	t.Fatalf("menu has no %q", label)
	return widget.MenuItem{}
}

// A right-click focuses the field (taking focus from the window's other one) and opens a
// cut / copy / paste / select-all menu that edits the text.
func TestRightClickMenuEditsTheText(t *testing.T) {
	th := theme.Resolve(theme.DefaultSettings())
	clip := "pasted"
	menus := fakeClipboard(t, &clip)
	var changes []string
	ed := New(Config{OnChange: func(s string) { changes = append(changes, s) }})
	defer ed.Close()
	ed.SetBounds(gfx.Rect{W: 300, H: 30})
	ed.SetText("hello world")
	other := New(Config{})
	defer other.Close()
	other.Focus(nil, true, true)

	rightClick(ed, th)
	if !ed.Focused() || other.Focused() {
		t.Errorf("after a right-click: field focused=%v, other field focused=%v; want only the clicked one", ed.Focused(), other.Focused())
	}
	if len(*menus) != 1 {
		t.Fatalf("%d menus shown, want 1", len(*menus))
	}
	m := (*menus)[0]
	if item(t, m, "撤销").Disabled == false || item(t, m, "剪切").Disabled == false || item(t, m, "复制").Disabled == false {
		t.Error("undo, cut or copy enabled with nothing to undo and no selection")
	}
	if item(t, m, "粘贴").Disabled || item(t, m, "全选").Disabled {
		t.Error("paste or select all disabled with text on the clipboard and in the field")
	}

	item(t, m, "全选").OnClick()
	rightClick(ed, th) // inside the selection: it stays
	m = (*menus)[1]
	if it := item(t, m, "剪切"); it.Disabled {
		t.Fatal("cut disabled with the whole text selected")
	} else {
		it.OnClick()
	}
	if clip != "hello world" || ed.Text() != "" {
		t.Errorf("cut: clipboard %q, field %q; want the text moved to the clipboard", clip, ed.Text())
	}
	clip = "pasted"
	rightClick(ed, th)
	item(t, (*menus)[2], "粘贴").OnClick()
	if ed.Text() != "pasted" {
		t.Errorf("paste: field %q, want %q", ed.Text(), "pasted")
	}
	rightClick(ed, th)
	item(t, (*menus)[3], "撤销").OnClick()
	if ed.Text() != "" {
		t.Errorf("undo: field %q, want the paste undone", ed.Text())
	}
	if len(changes) < 3 {
		t.Errorf("OnChange ran %d times for cut, paste and undo, want each reported", len(changes))
	}

	// The menu key opens it too.
	ed.HandleEvent(nil, host.Event{Kind: host.EventKeyDown, VK: vkApps}, th)
	if len(*menus) != 5 {
		t.Errorf("the menu key showed %d menus in all, want 5", len(*menus))
	}
}

func TestRightClickMenuOnReadOnlyAndPasswordFields(t *testing.T) {
	th := theme.Resolve(theme.DefaultSettings())
	clip := "x"
	menus := fakeClipboard(t, &clip)

	ro := New(Config{Multiline: true, ReadOnly: true})
	defer ro.Close()
	ro.SetBounds(gfx.Rect{W: 300, H: 80})
	ro.SetText("result")
	rightClick(ro, th)
	m := (*menus)[0]
	for _, it := range m {
		if it.Text == i18n.Tr("粘贴") || it.Text == i18n.Tr("剪切") || it.Text == i18n.Tr("撤销") {
			t.Errorf("read-only field offers %q", it.Text)
		}
	}
	item(t, m, "全选").OnClick()
	rightClick(ro, th)
	item(t, (*menus)[1], "复制").OnClick()
	if clip != "result" {
		t.Errorf("copy from a read-only field put %q on the clipboard", clip)
	}

	pw := New(Config{Password: true})
	defer pw.Close()
	pw.SetBounds(gfx.Rect{W: 300, H: 30})
	pw.SetText("secret")
	pw.SelectAll()
	rightClick(pw, th)
	m = (*menus)[2]
	if !item(t, m, "复制").Disabled || !item(t, m, "剪切").Disabled {
		t.Error("a hidden password can be copied or cut")
	}
}

// Undo and redo take their step off the stack before telling OnChange, which may set the
// text anew (and so clear the stacks) without upsetting them.
func TestUndoSurvivesAnOnChangeThatSetsTheText(t *testing.T) {
	th := theme.Resolve(theme.DefaultSettings())
	var ed *Editor
	reset := false
	ed = New(Config{OnChange: func(s string) {
		if reset {
			ed.SetText(s)
		}
	}})
	defer ed.Close()
	ed.SetBounds(gfx.Rect{W: 300, H: 30})
	ed.SetText("a")
	ed.replaceSelection("b", true)
	reset = true
	if !ed.undo(nil, th) || ed.Text() != "a" {
		t.Fatalf("undo left %q, want %q", ed.Text(), "a")
	}
	ed.replaceSelection("c", true)
	ed.undo(nil, th)
	if ed.redo(nil, th) && ed.Text() == "" {
		t.Errorf("redo emptied the text")
	}
}

// Ctrl+C copies nothing out of a hidden password, as its menu offers no copy; a right-click
// whose release comes after the field lost its focus opens no menu.
func TestPasswordCopyAndAStaleRightClick(t *testing.T) {
	th := theme.Resolve(theme.DefaultSettings())
	clip := "before"
	menus := fakeClipboard(t, &clip)
	pw := New(Config{Password: true})
	defer pw.Close()
	pw.SetBounds(gfx.Rect{W: 300, H: 30})
	pw.SetText("secret")
	pw.SelectAll()
	pw.HandleEvent(nil, host.Event{Kind: host.EventKeyDown, VK: vkC, Mods: host.Modifiers{Ctrl: true}}, th)
	if clip != "before" {
		t.Errorf("Ctrl+C copied the hidden password: clipboard %q", clip)
	}

	ed := New(Config{})
	defer ed.Close()
	ed.SetBounds(gfx.Rect{W: 300, H: 30})
	ed.HandleEvent(nil, host.Event{Kind: host.EventMouseDown, Button: host.ButtonRight, X: 10, Y: 10}, th)
	ed.Focus(nil, false, true)
	ed.HandleEvent(nil, host.Event{Kind: host.EventMouseUp, Button: host.ButtonRight, X: 10, Y: 10}, th)
	if len(*menus) != 0 {
		t.Error("a right-click released after the field lost its focus opened the menu")
	}
}
