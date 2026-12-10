//go:build windows

package ui

import (
	"image"
	"testing"
	"time"

	"github.com/tailscale/win"

	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/launcher"
)

// Opening an item's action menu activates the menu window, which deactivates the launcher
// before the menu counts as open; the launcher must stay up.
func TestLauncherStaysOpenWhenActionMenuOpens(t *testing.T) {
	requireUITests(t)
	var l *Launcher
	Do(func() {
		l = NewLauncher(LauncherOptions{})
		l.Show("")
	})
	time.Sleep(300 * time.Millisecond)
	Do(func() {
		it := launcher.Item{Key: "x", Title: "x", Actions: []launcher.Action{{ID: "open", Label: "打开", Run: func() launcher.ActionResult { return launcher.ActionResult{} }}}}
		b := l.win.BoundsPx()
		l.openActionMenuForItem(it, image.Pt(b.Min.X+40, b.Min.Y+120))
	})
	time.Sleep(300 * time.Millisecond)
	var launcherVisible, menuOpen bool
	Do(func() {
		launcherVisible = l.win != nil && l.win.Visible()
		menuOpen = widget.IsMenuOpen()
		widget.DismissActiveMenu()
		l.Hide()
	})
	if !menuOpen || !launcherVisible {
		t.Fatalf("after opening the action menu: menu open = %v, launcher visible = %v; want both", menuOpen, launcherVisible)
	}
}

// Choosing a menu item hides the menu, which deactivates it; with the item outside the
// launcher that must not count as a click outside, which hides the launcher.
func TestLauncherStaysOpenAfterMenuItemOutsideIt(t *testing.T) {
	requireUITests(t)
	var l *Launcher
	Do(func() {
		l = NewLauncher(LauncherOptions{})
		l.Show("")
	})
	time.Sleep(300 * time.Millisecond)
	ran := false
	Do(func() {
		it := launcher.Item{Key: "x", Title: "x", Actions: []launcher.Action{{ID: "remove_recent", Label: "从最近使用移除", Run: func() launcher.ActionResult {
			ran = true
			return launcher.ActionResult{RefreshQuery: true}
		}}}}
		b := l.win.BoundsPx()
		l.openActionMenuForItem(it, image.Pt(b.Min.X+40, b.Max.Y-4)) // the item lies below the launcher
	})
	time.Sleep(300 * time.Millisecond)
	Do(func() {
		m := widget.ActiveMenuWindow()
		if m == nil {
			return
		}
		mb, scale := m.BoundsPx(), float32(m.DPI())/96
		x, y := int32(60*scale), int32(21*scale) // first item
		moveCursor(t, image.Pt(mb.Min.X+int(x), mb.Min.Y+int(y)))
		lp := uintptr(y)<<16 | uintptr(x)
		win.SendMessage(win.HWND(m.HWND()), win.WM_LBUTTONDOWN, 1, lp)
		win.SendMessage(win.HWND(m.HWND()), win.WM_LBUTTONUP, 0, lp)
	})
	time.Sleep(300 * time.Millisecond)
	var launcherVisible bool
	Do(func() {
		launcherVisible = l.win != nil && l.win.Visible()
		l.Hide()
	})
	if !ran || !launcherVisible {
		t.Fatalf("after choosing a menu item: action ran = %v, launcher visible = %v; want both", ran, launcherVisible)
	}
}

// moveCursor puts the cursor at pt (screen px): the virtual one on the private test desktop,
// else the real one, put back when the test ends.
func moveCursor(t *testing.T, pt image.Point) {
	if host.OnPrivateDesktop() {
		host.SetVirtualCursorPos(pt)
		return
	}
	var saved win.POINT
	win.GetCursorPos(&saved)
	t.Cleanup(func() { win.SetCursorPos(saved.X, saved.Y) })
	win.SetCursorPos(int32(pt.X), int32(pt.Y))
}
