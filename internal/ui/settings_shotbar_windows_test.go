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
		tray = ws.setP.shotbarEd.trayR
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
}
