//go:build windows

package ui

import (
	"testing"
	"time"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/floatball"
	"SnipGlyph/internal/gfx/host"
)

// TestToolboxPageGPU: the sidebar's toolbox lists every tool as a card; clicking a card runs
// its tool, and a tool's hotkey can be recorded on its card.
func TestToolboxPageGPU(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	cfg := config.Default()
	ran := make(chan string, 4)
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
			RunTool: func(id string) { ran <- id },
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenPage(PageToolbox)
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	time.Sleep(350 * time.Millisecond)

	var page Page
	var ids map[string]bool
	var withHotkey int
	Do(func() {
		snapWindowIfRequested(t, ws.win, "toolbox.png")
		page = ws.page
		ids = map[string]bool{}
		for _, c := range ws.toolboxP.cards {
			ids[c.id] = true
			if c.hk != nil {
				withHotkey++
			}
		}
	})
	if page != PageToolbox {
		t.Fatalf("page %d, want the toolbox", page)
	}
	for _, b := range floatball.DefaultButtons() {
		if b.ID != floatball.ToolWorkspace && !ids[b.ID] {
			t.Errorf("the toolbox lacks %s", b.ID)
		}
	}
	if withHotkey != 11 {
		t.Errorf("%d cards offer a hotkey, want the 11 tools with global hotkeys", withHotkey)
	}

	// A click on the OCR card, away from its hotkey box, runs OCR.
	Do(func() {
		for _, c := range ws.toolboxP.cards {
			if c.id == floatball.ToolOCR {
				x, y := c.rect.X+30, c.rect.Y+30
				ws.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: x, Y: y})
				ws.handleEvent(host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: x, Y: y})
			}
		}
	})
	select {
	case id := <-ran:
		if id != floatball.ToolOCR {
			t.Errorf("clicking the OCR card ran %q", id)
		}
	case <-time.After(time.Second):
		t.Error("clicking a card ran nothing")
	}

	// A click on a card's hotkey box records a hotkey instead of running the tool.
	var recording bool
	Do(func() {
		for _, c := range ws.toolboxP.cards {
			if c.id == floatball.ToolCapture {
				b := c.hk.Bounds
				ws.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: b.X + 10, Y: b.Y + b.H/2})
				ws.handleEvent(host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: b.X + 10, Y: b.Y + b.H/2})
				recording = c.hk.Recording()
			}
		}
	})
	if !recording {
		t.Error("clicking a card's hotkey box did not start recording")
	}
	select {
	case id := <-ran:
		t.Errorf("clicking the hotkey box ran %q", id)
	default:
	}
	// Leaving the page stops the recording.
	Do(func() { ws.OpenPage(PageClipboard) })
	Do(func() { recording = ws.toolboxP.recording() != nil })
	if recording {
		t.Error("the hotkey box kept recording after leaving the toolbox")
	}
}
