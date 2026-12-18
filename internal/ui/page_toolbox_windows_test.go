//go:build windows

package ui

import (
	"testing"
	"time"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/floatball"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/tools"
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

	// While recording, keys are the box's: Ctrl+Tab and Ctrl+2 don't switch pages, Esc stops
	// the recording rather than hiding the window.
	record := func() {
		for _, c := range ws.toolboxP.cards {
			if c.id == floatball.ToolCapture && !c.hk.Recording() {
				b := c.hk.Bounds
				ws.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: b.X + 10, Y: b.Y + b.H/2})
				ws.handleEvent(host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: b.X + 10, Y: b.Y + b.H/2})
			}
		}
	}
	for _, key := range []struct {
		name string
		vk   uint32
		ctrl bool
	}{{"Ctrl+Tab", 0x09, true}, {"Ctrl+2", '2', true}, {"Esc", 0x1B, false}} {
		var page Page
		var was, still bool
		Do(func() {
			record()
			was = ws.toolboxP.recording() != nil
			ws.handleEvent(host.Event{Kind: host.EventKeyDown, VK: key.vk, Mods: host.Modifiers{Ctrl: key.ctrl}})
			ws.handleEvent(host.Event{Kind: host.EventKeyUp, VK: key.vk, Mods: host.Modifiers{Ctrl: key.ctrl}})
			page = ws.page
			still = ws.toolboxP.recording() != nil
		})
		if !was {
			t.Fatalf("%s: the hotkey box was not recording", key.name)
		}
		if page != PageToolbox {
			t.Errorf("%s while recording switched to page %d", key.name, page)
		}
		if key.vk == 0x1B && still {
			t.Error("Esc did not stop the recording")
		}
	}
	time.Sleep(400 * time.Millisecond)
	var shown bool
	Do(func() { shown = ws.win.ActuallyVisible() })
	if !shown {
		t.Error("Esc while recording hid the window")
	}

	// A hotkey box scrolled below the page is not there to press.
	var below, pressed bool
	Do(func() {
		p := ws.toolboxP
		for _, c := range p.cards {
			if c.hk != nil && c.hk.Bounds.Y > p.bounds.Bottom() {
				below = true
				b := c.hk.Bounds
				ws.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: b.X + 10, Y: b.Y + b.H/2})
				ws.handleEvent(host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: b.X + 10, Y: b.Y + b.H/2})
				pressed = c.hk.Recording()
				c.hk.SetRecording(false, theme.Current())
				break
			}
		}
	})
	if !below {
		t.Fatal("every hotkey box fits in the page; the check needs one below it")
	}
	if pressed {
		t.Error("a click below the page started recording on a box scrolled out of it")
	}

	// A conflict found by settings shows on the card too.
	var warn string
	Do(func() {
		var capture, ocr *widget.HotkeyBox
		for _, c := range ws.toolboxP.cards {
			switch c.id {
			case floatball.ToolCapture:
				capture = c.hk
			case floatball.ToolOCR:
				ocr = c.hk
			}
		}
		// Recorded as a user would: the boxes report the new keys.
		capture.Value, ocr.Value = "Ctrl+Alt+F9", "Ctrl+Alt+F9"
		capture.OnChange(capture.Value)
		ocr.OnChange(ocr.Value)
		ws.invalidate()
		ws.win.RenderNow()
		warn = capture.Warning
	})
	if warn == "" {
		t.Error("two tools sharing a hotkey left their cards unmarked")
	}

	// Leaving the page stops the recording.
	Do(record)
	Do(func() { ws.OpenPage(PageClipboard) })
	Do(func() { recording = ws.toolboxP.recording() != nil })
	if recording {
		t.Error("the hotkey box kept recording after leaving the toolbox")
	}
}

// The toolbox lays its tools out a section per group, in the catalog's order, cards in rows
// under each heading, exactly as when it gathered them into groups first; and laying it out
// again allocates nothing.
func TestToolboxLayoutGPU(t *testing.T) {
	requireUITests(t)
	ws := openWorkspaceTest(t, PageToolbox)
	var errs []string
	var allocs float64
	Do(func() {
		p := ws.toolboxP
		r := p.bounds
		p.layout(r)
		// The layout as it was: groups gathered first, then laid out.
		var groups []struct {
			title string
			ids   []string
		}
		for _, tl := range tools.All() {
			if tl.Group == tools.GroupNone {
				continue
			}
			if n := len(groups); n == 0 || groups[n-1].title != tl.Group.Title() {
				groups = append(groups, struct {
					title string
					ids   []string
				}{title: tl.Group.Title()})
			}
			groups[len(groups)-1].ids = append(groups[len(groups)-1].ids, tl.ID)
		}
		w := p.heads[0].rect.W
		cols := max(1, int((w+tbGap)/(tbCardMinW+tbGap)))
		cw := (w - float32(cols-1)*tbGap) / float32(cols)
		y := r.Y + 6 - p.scroller.Offset()
		var heads []toolHead
		var cards []toolCard
		for gi, g := range groups {
			if gi > 0 {
				y += 14
			}
			heads = append(heads, toolHead{g.title, gfx.Rect{X: r.X, Y: y, W: w, H: 26}})
			y += 26 + 6
			for i, id := range g.ids {
				col := i % cols
				if col == 0 && i > 0 {
					y += tbCardH + tbGap
				}
				cards = append(cards, toolCard{id: id, rect: gfx.Rect{X: r.X + float32(col)*(cw+tbGap), Y: y, W: cw, H: tbCardH}})
			}
			y += tbCardH
		}
		if len(heads) != len(p.heads) || len(cards) != len(p.cards) {
			errs = append(errs, "the toolbox lays out a different number of sections or cards")
			return
		}
		for i := range heads {
			if heads[i] != p.heads[i] {
				errs = append(errs, "section "+heads[i].title+" moved")
			}
		}
		for i := range cards {
			if cards[i].id != p.cards[i].id || cards[i].rect != p.cards[i].rect {
				errs = append(errs, "card "+cards[i].id+" moved")
			}
		}
		allocs = testing.AllocsPerRun(20, func() { p.layout(r) })
	})
	for _, e := range errs {
		t.Error(e)
	}
	if allocs != 0 {
		t.Errorf("laying the toolbox out again allocates %v times", allocs)
	}
}
