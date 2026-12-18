//go:build windows

package ui

import (
	"slices"
	"testing"
	"time"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/capture/shotbar"
	"SnipGlyph/internal/config"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

func previewRect(list []capture.PreviewButton, id string) (gfx.Rect, bool) {
	for _, b := range list {
		if b.ID == id {
			return b.Rect, true
		}
	}
	return gfx.Rect{}, false
}

// dragTo drags from the middle of r to p through the window's event handler.
func dragTo(handle func(host.Event), r gfx.Rect, p gfx.Point) {
	x, y := r.X+r.W/2, r.Y+r.H/2
	handle(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: x, Y: y})
	handle(host.Event{Kind: host.EventMouseMove, X: x + 10, Y: y + 10})
	handle(host.Event{Kind: host.EventMouseMove, X: p.X, Y: p.Y})
	handle(host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: p.X, Y: p.Y})
}

// TestSettingsShotbarEditorGPU: the screenshot toolbar's right-click entry opens settings at a
// preview of the toolbar; dragging a button into its More menu or the hidden tray saves the
// new places, and right-clicking a button opens its menu.
func TestSettingsShotbarEditorGPU(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	cfg := config.Default()
	saved := make(chan config.Config, 16)
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore:     clipStore,
			CurrentConfig: func() config.Config { return cfg },
			SaveSettings: func(c config.Config, _ bool) ([]string, error) {
				cfg = c
				saved <- c
				return nil, nil
			},
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenCaptureToolbarSettings()
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	time.Sleep(400 * time.Millisecond)

	var inView bool
	var ocr gfx.Rect
	var menu gfx.Rect
	var found bool
	Do(func() {
		snapWindowIfRequested(t, ws.win, "settings_shotbar.png")
		p := ws.setP
		b := p.shotbarEd.bounds
		inView = b.Y >= p.contentRect.Y-1 && b.Y < p.contentRect.Bottom()
		ocr, found = previewRect(p.shotbarEd.pv.Buttons, shotbar.OCR)
		menu = p.shotbarEd.pv.Menu
	})
	if !inView {
		t.Error("the toolbar editor is not in view after opening its section")
	}
	if !found {
		t.Fatal("the preview shows no OCR button on the bar")
	}

	drain := func() {
		for len(saved) > 0 {
			<-saved
		}
	}
	waitSave := func(what string) config.Config {
		Do(func() { ws.setP.flush() })
		select {
		case c := <-saved:
			return c
		case <-time.After(2 * time.Second):
			t.Fatalf("%s saved nothing", what)
		}
		return config.Config{}
	}

	// OCR from the bar to the top of the More menu.
	drain()
	Do(func() { dragTo(ws.handleEvent, ocr, gfx.Point{X: menu.X + menu.W/2, Y: menu.Y + 8}) })
	got := shotbar.Normalize(waitSave("dragging OCR into More").Suite.Capture.Toolbar)
	if more := shotbar.IDs(got, shotbar.InMore); len(more) == 0 || more[0] != shotbar.OCR {
		t.Errorf("More after the drag = %v, want OCR first", more)
	}

	// Pin from the bar into the hidden tray.
	var pin, tray gfx.Rect
	Do(func() {
		ws.setP.layoutControls()
		ws.win.Invalidate()
	})
	time.Sleep(150 * time.Millisecond)
	Do(func() {
		pin, found = previewRect(ws.setP.shotbarEd.pv.Buttons, shotbar.Pin)
		tray = ws.setP.shotbarEd.tray.rect
	})
	if !found {
		t.Fatal("the preview shows no pin button on the bar")
	}
	drain()
	Do(func() { dragTo(ws.handleEvent, pin, gfx.Point{X: tray.X + tray.W/2, Y: tray.Y + tray.H/2}) })
	got = shotbar.Normalize(waitSave("dragging pin into the tray").Suite.Capture.Toolbar)
	if !slices.Contains(shotbar.IDs(got, shotbar.Hidden), shotbar.Pin) {
		t.Errorf("hidden after the drag = %v, want pin", shotbar.IDs(got, shotbar.Hidden))
	}

	// A right-click on a button of the More menu opens its menu.
	time.Sleep(150 * time.Millisecond)
	var menuOpen bool
	Do(func() {
		snapWindowIfRequested(t, ws.win, "settings_shotbar_edited.png")
		r, ok := previewRect(ws.setP.shotbarEd.pv.MenuRows, shotbar.OCR)
		if !ok {
			return
		}
		ws.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonRight, X: r.X + 5, Y: r.Y + r.H/2})
		menuOpen = widget.IsMenuOpen()
		widget.DismissActiveMenu()
	})
	if !menuOpen {
		t.Error("right-clicking a button in the preview opened no menu")
	}

	checkDragEditorLetsGo(t, ws, ws.setP.shotbarEd, func() gfx.Rect { return ws.setP.shotbarEd.pv.Buttons[0].Rect })
}

// checkDragEditorLetsGo: a drag in ed (from the item at from) let go anywhere in the window,
// even over something that keeps the pointer to itself, ends there and changes nothing, as
// does a drag whose capture is taken away; and a hover's tooltip goes when the pointer moves
// to something else.
func checkDragEditorLetsGo(t *testing.T, ws *Workspace, ed dragEditor, from func() gfx.Rect) {
	t.Helper()
	targets := []struct {
		name string
		at   func() gfx.Point
	}{
		{"the sidebar", func() gfx.Point { r := ws.nav.ItemRect(1); return gfx.Point{X: r.X + r.W/2, Y: r.Y + r.H/2} }},
		{"the close button", func() gfx.Point { r := ws.closeBt.Bounds; return gfx.Point{X: r.X + r.W/2, Y: r.Y + r.H/2} }},
		{"the settings navigation", func() gfx.Point {
			r := ws.setP.nav.ItemRect(0)
			return gfx.Point{X: r.X + r.W/2, Y: r.Y + r.H/2}
		}},
	}
	for _, tg := range targets {
		var pressed, shown bool
		var page Page
		Do(func() {
			ws.setP.flush()
			ws.setP.layoutControls()
			dragTo(ws.handleEvent, from(), tg.at())
			pressed, page, shown = ed.pressed(), ws.page, ws.win.ActuallyVisible()
		})
		if pressed {
			t.Errorf("a drag let go over %s left the editor holding the pointer", tg.name)
		}
		if page != PageSettings || !shown {
			t.Errorf("a drag let go over %s acted on it: page %d, shown %v", tg.name, page, shown)
		}
	}

	// Another window taking the capture ends a drag.
	var pressed bool
	Do(func() {
		r := from()
		x, y := r.X+r.W/2, r.Y+r.H/2
		ws.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: x, Y: y})
		ws.handleEvent(host.Event{Kind: host.EventMouseMove, X: x + 20, Y: y + 20})
		ws.handleEvent(host.Event{Kind: host.EventCaptureLost})
		pressed = ed.pressed()
		ed.reset(ws.win)
	})
	if pressed {
		t.Error("losing the capture left a drag going")
	}

	// A hover's tooltip goes when the pointer moves on to the settings navigation, which keeps
	// moves over it to itself, and to the main sidebar.
	for _, tg := range targets {
		if tg.name == "the close button" {
			continue
		}
		var hot, still bool
		Do(func() {
			ws.setP.layoutControls()
			r := from()
			ws.handleEvent(host.Event{Kind: host.EventMouseMove, X: r.X + r.W/2, Y: r.Y + r.H/2})
			hot = ed.hovering()
			p := tg.at()
			ws.handleEvent(host.Event{Kind: host.EventMouseMove, X: p.X, Y: p.Y})
			still = ed.hovering()
		})
		if !hot {
			t.Fatalf("hovering an item of the editor did not mark it")
		}
		if still {
			t.Errorf("moving on to %s left the editor's hover and tooltip", tg.name)
		}
	}

	// Leaving the category drops a hover.
	var still bool
	Do(func() {
		r := from()
		ws.handleEvent(host.Event{Kind: host.EventMouseMove, X: r.X + r.W/2, Y: r.Y + r.H/2})
		cat := ws.setP.cat
		ws.setP.selectCat((cat + 1) % catCount)
		still = ed.hovering()
		ws.setP.selectCat(cat)
	})
	if still {
		t.Error("leaving the category left the editor's hover")
	}
}

// TestDragEditorsReorderInPlaceGPU: dragging a button one place along the screenshot toolbar,
// or a tool one slot round the ball's wheel, moves it by exactly that one place.
func TestDragEditorsReorderInPlaceGPU(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	cfg := config.Default()
	cfg.Suite.FloatBall.Enabled = true
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore:     clipStore,
			CurrentConfig: func() config.Config { return cfg },
			SaveSettings: func(c config.Config, _ bool) ([]string, error) {
				cfg = c
				return nil, nil
			},
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenCaptureToolbarSettings()
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	time.Sleep(400 * time.Millisecond)

	// The first button of the bar, let go just before the third.
	var first, second, third string
	var bar []string
	Do(func() {
		e := ws.setP.shotbarEd
		b := e.pv.Buttons
		first, second, third = b[0].ID, b[1].ID, b[2].ID
		to := gfx.Point{X: b[2].Rect.X + 2, Y: b[2].Rect.Y + b[2].Rect.H/2}
		dragTo(ws.handleEvent, b[0].Rect, to)
		bar = shotbar.IDs(e.items, shotbar.OnBar)
	})
	i1, i2, i3 := slices.Index(bar, first), slices.Index(bar, second), slices.Index(bar, third)
	if !(i2 < i1 && i1 < i3) {
		t.Errorf("dragging %s just before %s gave the bar %v; want it between %s and %s", first, third, bar, second, third)
	}

	// The first tool of the wheel, let go at the start of the third slot.
	Do(func() { ws.OpenFloatBallToolSettings() })
	time.Sleep(300 * time.Millisecond)
	var wheel, before []string
	Do(func() {
		e := ws.setP.fbWheelEd
		ws.setP.layoutControls()
		ws.win.RenderNow()
		before = slices.Clone(e.main.IDs)
		dragTo(ws.handleEvent, e.main.SliceRect(0), wheelPoint(e.main, 2, 0.1))
		wheel = slices.Clone(e.wheel)
	})
	if len(before) < 3 {
		t.Fatalf("the wheel shows %v; want at least three tools", before)
	}
	want := append([]string{before[1], before[0]}, before[2:]...)
	if !slices.Equal(wheel, want) {
		t.Errorf("dragging %s to the start of the third slot gave the wheel %v; want %v", before[0], wheel, want)
	}
}
