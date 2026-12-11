//go:build windows

package ui

import (
	"context"
	"image"
	"image/color"
	"testing"
	"time"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/history"
)

func gradientImage(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{uint8(x * 255 / w), uint8(y * 255 / h), 160, 255})
		}
	}
	return img
}

// TestWorkbenchCoordsGPU covers the BBox tool as the image workbench's coordinate mode:
// sending an image there opens the workbench in that mode, a drag reads out the box and a
// right click the point, in image pixels; a second image replaces the first, undoably.
func TestWorkbenchCoordsGPU(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	cfg := config.Default()
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore:     clipStore,
			SearchHistory: func(context.Context, string, int) ([]history.Entry, int, error) { return nil, 0, nil },
			Engines:       func() ([]string, int) { return []string{"百度翻译"}, 0 },
			CurrentConfig: func() config.Config { return cfg },
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenPage(PageClipboard)
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	time.Sleep(300 * time.Millisecond)

	first := gradientImage(300, 200)
	var page Page
	var mode, navItems int
	Do(func() {
		ws.OpenInBBox(first, "first.png")
		page, mode, navItems = ws.page, ws.stitchP.view.Mode(), len(ws.nav.Items)
	})
	if page != PageStitch || mode != 3 {
		t.Fatalf("OpenInBBox: page %d mode %d, want the workbench (%d) in coordinate mode (3)", page, mode, PageStitch)
	}
	if navItems != int(PageSettings)+1 {
		t.Fatalf("sidebar has %d items, want %d with BBox folded into the workbench", navItems, int(PageSettings)+1)
	}
	time.Sleep(400 * time.Millisecond)

	// Screen point of the centre of image pixel (px, py).
	var at func(px, py int) (float32, float32)
	Do(func() {
		ws.win.RenderNow()
		r := ws.stitchP.view.CanvasRect()
		sc := r.W / 300
		at = func(px, py int) (float32, float32) {
			return r.X + (float32(px)+0.5)*sc, r.Y + (float32(py)+0.5)*sc
		}
	})
	if x, _ := at(0, 0); x == 0 {
		t.Fatal("the canvas was not drawn")
	}
	mouse := func(kind host.EventKind, btn host.MouseButton, px, py int) {
		x, y := at(px, py)
		ws.handleEvent(host.Event{Kind: kind, Button: btn, X: x, Y: y})
	}

	var xy, xywh string
	Do(func() {
		mouse(host.EventMouseMove, host.ButtonNone, 30, 40)
		mouse(host.EventMouseDown, host.ButtonLeft, 30, 40)
		mouse(host.EventMouseMove, host.ButtonNone, 130, 90)
		mouse(host.EventMouseUp, host.ButtonLeft, 130, 90)
		mouse(host.EventMouseDown, host.ButtonRight, 150, 100)
		mouse(host.EventMouseUp, host.ButtonRight, 150, 100)
		mouse(host.EventMouseMove, host.ButtonNone, 200, 120)
		xy, xywh = ws.stitchP.view.CoordInputs()
		ws.win.RenderNow()
		snapWindowIfRequested(t, ws.win, "workbench_coords.png")
	})
	if xywh != "30, 40, 100, 50" {
		t.Fatalf("dragged box %q, want \"30, 40, 100, 50\"", xywh)
	}
	if xy != "150, 100" {
		t.Fatalf("right-clicked point %q, want \"150, 100\"", xy)
	}

	// Sending another image measures it alone; undo brings the first one back.
	second := gradientImage(120, 80)
	var n int
	var got, undone *image.NRGBA
	Do(func() {
		ws.OpenInBBox(second, "second.png")
		doc := ws.stitchP.view.Document()
		n, got = len(doc.Items), doc.Items[0].Image
		ws.stitchP.view.Undo()
		undone = doc.Items[0].Image
	})
	if n != 1 || got != second {
		t.Fatalf("after the second image: %d items, first is the new image: %v", n, got == second)
	}
	if undone != first {
		t.Fatal("undo did not bring the first image back")
	}
}
