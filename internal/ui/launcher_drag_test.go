//go:build windows

package ui

import (
	"image"
	"testing"
	"time"

	"github.com/tailscale/win"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/launcher"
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

// The settings button sits left of "+ 快捷项", names itself on hover, and opens the main
// window with the launcher out of the way.
func TestLauncherSettingsButtonOpensMainPanel(t *testing.T) {
	requireUITests(t)
	var l *Launcher
	opened := 0
	var mainR, addR struct{ X, Y, W, H, Right float32 }
	var tip string
	var hover, visibleAtOpen, visibleAfter bool
	var hit host.HitResult
	Do(func() {
		l = NewLauncher(LauncherOptions{OnOpenMainPanel: func() {
			opened++
			visibleAtOpen = l.Visible()
		}})
		l.Show("")
		l.win.RenderNow()
		m, a := l.mainRect, l.addScRect
		mainR.X, mainR.Y, mainR.W, mainR.H, mainR.Right = m.X, m.Y, m.W, m.H, m.Right()
		addR.X, addR.Y, addR.W, addR.H, addR.Right = a.X, a.Y, a.W, a.H, a.Right()
		cx, cy := m.X+m.W*0.5, m.Y+m.H*0.5
		hit = l.hitTest(cx, cy)

		l.handleEvent(host.Event{Kind: host.EventMouseMove, X: cx, Y: cy})
		hover, tip = l.hoverMain, l.tooltip.Text()
		l.win.RenderNow()
		snapWindowIfRequested(t, l.win, "launcher_settings_button.png")

		l.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: cx, Y: cy})
		visibleAfter = l.Visible()
	})
	defer Do(func() { l.Hide() })
	if mainR.W != mainR.H || mainR.H != addR.H || mainR.Y != addR.Y || mainR.Right != addR.X-8 {
		t.Fatalf("settings button %+v; want a square as tall as + 快捷项 %+v, 8 DIP to its left", mainR, addR)
	}
	if hit != host.HitClient {
		t.Errorf("WM_NCHITTEST on the settings button = %v, want client", hit)
	}
	if !hover || tip != "打开主面板" {
		t.Errorf("hovering the settings button: hoverMain=%v tooltip %q; want true, 打开主面板", hover, tip)
	}
	if opened != 1 || visibleAtOpen || visibleAfter {
		t.Errorf("click: main panel opened %d times, launcher visible at open=%v after=%v; want once, hidden", opened, visibleAtOpen, visibleAfter)
	}
}

// Single-clicking the "文件搜索：…" row in Quick Launcher opens File Search immediately
// instead of requiring a double-click.
func TestLauncherSingleClickOpensFileSearch(t *testing.T) {
	requireUITests(t)
	var l *Launcher
	var gotQuery string
	opens := 0
	Do(func() {
		eng := launcher.NewEngine(launcher.EngineOptions{})
		l = NewLauncher(LauncherOptions{
			Engine: eng,
			OnActionResult: func(res launcher.ActionResult) {
				if res.OpenFileSearch != "" || res.OpenFileSearchEmpty {
					opens++
					gotQuery = res.OpenFileSearch
				}
			},
		})
		l.Show(`F:\Project\Golang\SnipGlyph`)
		l.win.RenderNow()
		cx := l.listRect.X + l.listRect.W*0.5
		cy := l.listRect.Y + launcherRowH*0.5
		l.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: cx, Y: cy})
	})
	defer Do(func() { l.Hide() })
	if opens != 1 || gotQuery != `F:\Project\Golang\SnipGlyph` {
		t.Fatalf("single click on file-search row: opens=%d query=%q, want 1 and F:\\Project\\Golang\\SnipGlyph", opens, gotQuery)
	}
}
