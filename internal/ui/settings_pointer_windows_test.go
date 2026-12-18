//go:build windows

package ui

import (
	"testing"
	"time"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

// openWorkspaceTest opens the main window on page, holding it open, for a GPU test.
func openWorkspaceTest(t *testing.T, page Page) *Workspace {
	t.Helper()
	clipStore, _ := clipFixture(t)
	cfg := config.Default()
	var ws *Workspace
	var err error
	Do(func() {
		ws, err = NewWorkspace(WorkspaceOptions{ClipStore: clipStore, CurrentConfig: func() config.Config { return cfg }})
		if err == nil {
			ws.holdOpen = true
			ws.OpenPage(page)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Do(func() { ws.Dispose() }) })
	time.Sleep(300 * time.Millisecond)
	return ws
}

// Selecting text in a settings box by dragging carries on past the edge of the settings
// list: the box keeps getting the pointer until it is let go.
func TestSettingsBoxSelectsPastTheListGPU(t *testing.T) {
	requireUITests(t)
	ws := openWorkspaceTest(t, PageSettings)
	const value = "keepass.exe, 1password.exe, bitwarden.exe"
	var ed *text.Editor
	var sel, inside string
	var start, end gfx.Rect
	Do(func() {
		p := ws.setP
		// The first text box in view, on any page of settings.
		for cat := range catCount {
			p.selectCat(cat)
			p.layoutControls()
			for _, r := range p.rows {
				if b := r.ed; b != nil && !b.ReadOnly() && p.contentRect.Contains(b.Bounds().X+2, b.Bounds().Y+2) &&
					p.contentRect.Contains(b.Bounds().Right()-2, b.Bounds().Bottom()-2) {
					ed = b
					break
				}
			}
			if ed != nil {
				break
			}
		}
		if ed == nil {
			return
		}
		ed.SetText(value)
		b := ed.Bounds()
		start, end = b, p.contentRect
		y := b.Y + b.H/2
		drag := func(x float32) string {
			ws.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: b.X + 14, Y: y})
			ws.handleEvent(host.Event{Kind: host.EventMouseMove, X: x, Y: y})
			s := ed.SelectedText()
			ws.handleEvent(host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: x, Y: y})
			ed.ClearSelection()
			return s
		}
		inside = drag(b.Right() - 2)
		// Out past the list's right edge, the button still held.
		sel = drag(p.contentRect.Right() + 40)
	})
	if ed == nil {
		t.Fatal("no settings page shows a text box in view")
	}
	if inside == "" || len(sel) <= len(inside) {
		t.Errorf("dragging from the box (%v) to its edge selected %q, and out past the list (%v) %q; want more past the list", start, inside, end, sel)
	}
}
