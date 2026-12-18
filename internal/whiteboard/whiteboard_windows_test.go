//go:build windows

package whiteboard

import (
	"os"
	"testing"
	"time"

	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/winapi"
)

func TestMain(m *testing.M) {
	if os.Getenv("SNIPGLYPH_UI_TESTS") == "" {
		os.Exit(m.Run())
	}
	// The board covers every monitor and activates itself: keep it on a hidden desktop so
	// it never takes the user's screen or foreground. SNIPGLYPH_UI_TESTS_VISIBLE=1 shows it.
	if os.Getenv("SNIPGLYPH_UI_TESTS_VISIBLE") == "" {
		if err := host.UsePrivateDesktop(); err != nil {
			panic(err)
		}
	}
	if err := host.Init(); err != nil {
		panic(err)
	}
	code := 0
	go func() {
		code = m.Run()
		host.Exit(code)
	}()
	host.Run()
	host.Shutdown()
	os.Exit(code)
}

func requireUITests(t *testing.T) {
	if os.Getenv("SNIPGLYPH_UI_TESTS") == "" {
		t.Skip("set SNIPGLYPH_UI_TESTS=1 to run GPU UI window tests")
	}
}

func startBoard(t *testing.T) *Overlay {
	t.Helper()
	var o *Overlay
	var err error
	host.Do(func() { o, err = Start(Callbacks{}) })
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { host.Do(o.Close) })
	time.Sleep(200 * time.Millisecond)
	return o
}

var procGetWindow = winapi.User32.NewProc("GetWindow")

// above reports whether hwnd a is in front of hwnd b in the z-order.
func above(a, b uintptr) bool {
	const gwHwndPrev = 3
	for w, _, _ := procGetWindow.Call(b, gwHwndPrev); w != 0; w, _, _ = procGetWindow.Call(w, gwHwndPrev) {
		if w == a {
			return true
		}
	}
	return false
}

// The toolbar must stay in front of the full-screen board, or clicks on its buttons land
// on the board and draw with the current tool instead of switching tools.
func TestToolbarStaysInFrontOfTheBoard(t *testing.T) {
	requireUITests(t)
	o := startBoard(t)
	var opened, reactivated bool
	host.Do(func() {
		bar, board := o.barWin.HWND(), o.canvasWin.HWND()
		opened = above(bar, board)
		// Clicking the board after click-through was turned off activates it again.
		o.setPassthrough(true)
		o.setPassthrough(false)
		host.ForceForeground(board)
		reactivated = above(bar, board)
	})
	if !opened {
		t.Error("toolbar opens behind the board")
	}
	if !reactivated {
		t.Error("toolbar drops behind the board once the board is activated again")
	}
}

// Each stroke is one undo step (it used to be two, so Ctrl+Z needed two presses per
// stroke), and Ctrl+C does not clear the board the way C does.
func TestStrokesUndoOneAtATimeAndCtrlCKeepsTheBoard(t *testing.T) {
	requireUITests(t)
	o := startBoard(t)
	errs := make(chan string, 8)
	host.Do(func() {
		o.tool = ToolRect
		for i := range 3 {
			x := float32(100 + i*80)
			o.handleCanvasEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: x, Y: 100})
			o.handleCanvasEvent(host.Event{Kind: host.EventMouseMove, X: x + 50, Y: 150})
			o.handleCanvasEvent(host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: x + 50, Y: 150})
		}
		if n := len(o.doc.Items); n != 3 {
			errs <- "strokes on the board: want 3"
			return
		}
		o.handleCanvasEvent(host.Event{Kind: host.EventKeyDown, VK: 'C', Mods: host.Modifiers{Ctrl: true}})
		if n := len(o.doc.Items); n != 3 {
			errs <- "Ctrl+C changed the board, want it untouched"
		}
		undo := host.Event{Kind: host.EventKeyDown, VK: 'Z', Mods: host.Modifiers{Ctrl: true}}
		o.handleCanvasEvent(undo)
		if n := len(o.doc.Items); n != 2 {
			errs <- "one Ctrl+Z should leave 2 strokes"
		}
		o.handleCanvasEvent(undo)
		o.handleCanvasEvent(undo)
		if n := len(o.doc.Items); n != 0 {
			errs <- "three Ctrl+Z should leave no strokes"
		}
		o.handleCanvasEvent(host.Event{Kind: host.EventKeyDown, VK: 'Z', Mods: host.Modifiers{Ctrl: true, Shift: true}})
		o.handleCanvasEvent(host.Event{Kind: host.EventKeyDown, VK: 'C'})
		if n := len(o.doc.Items); n != 0 {
			errs <- "C should clear the board"
		}
	})
	close(errs)
	for e := range errs {
		t.Error(e)
	}
}
