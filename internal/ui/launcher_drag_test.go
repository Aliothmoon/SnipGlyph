//go:build windows

package ui

import (
	"image"
	"testing"
	"time"

	"github.com/tailscale/win"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx/host"
)

// Dragging the launcher by its blank chrome keeps it where it was dropped while it
// resizes; reopening it starts from the default spot again.
func TestLauncherDragKeepsPlacementUntilReopened(t *testing.T) {
	requireUITests(t)
	var l *Launcher
	var home, moved, reopened image.Rectangle
	var hit host.HitResult
	Do(func() {
		l = NewLauncher(LauncherOptions{})
		l.Show("")
		home = l.win.BoundsPx()
		hwnd := win.HWND(l.win.HWND())

		// A blank spot of the mode strip is a caption the system drags from.
		scale := float32(l.win.DPI()) / 96
		x := home.Min.X + int(400*scale)
		y := home.Min.Y + int((launcherSearchBarH+launcherModeStripH/2)*scale)
		hit = host.HitResult(win.SendMessage(hwnd, win.WM_NCHITTEST, 0, uintptr(uint16(y))<<16|uintptr(uint16(x))))

		// Stand-in for the system move loop: move, then end the move.
		l.win.SetPosition(home.Min.X+120, home.Min.Y+90)
		win.SendMessage(hwnd, win.WM_EXITSIZEMOVE, 0, 0)
		l.repositionAndSize() // what every query does
		moved = l.win.BoundsPx()

		l.Hide()
		l.Show("")
		reopened = l.win.BoundsPx()
		l.Hide()
	})
	if hit != host.HitCaption {
		t.Errorf("WM_NCHITTEST on the blank mode strip = %v, want caption", hit)
	}
	if want := home.Min.Add(image.Pt(120, 90)); moved.Min != want {
		t.Errorf("after a drag and a resize the launcher is at %v, want %v", moved.Min, want)
	}
	if reopened.Min != home.Min {
		t.Errorf("reopened launcher at %v, want the default spot %v", reopened.Min, home.Min)
	}
}

// Summoning the launcher fades it in instead of popping it in.
func TestLauncherFadesInWhenSummoned(t *testing.T) {
	requireUITests(t)
	var l *Launcher
	var reduced bool
	var first uint8
	Do(func() {
		l = NewLauncher(LauncherOptions{})
		reduced = theme.Current().ReducedMotion
		l.Show("")
		first = l.win.FadeAlpha()
	})
	defer Do(func() { l.Hide() })
	if reduced {
		t.Skip("reduced motion: the launcher shows at once")
	}
	if first == 255 {
		t.Fatalf("launcher opened fully opaque, want it to fade in")
	}
	time.Sleep(launcherFadeInDur + 250*time.Millisecond)
	var settled uint8
	Do(func() { settled = l.win.FadeAlpha() })
	if settled != 255 {
		t.Fatalf("launcher alpha %d after the fade, want 255", settled)
	}
}
