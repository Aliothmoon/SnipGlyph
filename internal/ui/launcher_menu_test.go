//go:build windows

package ui

import (
	"image"
	"testing"
	"time"

	"SnipGlyph/internal/fluent/widget"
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
