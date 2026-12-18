package ui

import (
	"reflect"
	"slices"
	"testing"
	"time"
	"unsafe"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/floatball"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
)

// TestSettingsFloatBallToolsGPU: the floating ball's "customize tools" entry opens settings at
// the tool list; moving a tool and placing it saves the new list, and the wheel takes no more
// than its six tools.
func TestSettingsFloatBallToolsGPU(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	cfg := config.Default()
	cfg.Suite.FloatBall.Enabled = true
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
			FloatToolShortcut: func(id string) string {
				if id == floatball.ToolCapture {
					return "Ctrl+F1"
				}
				return ""
			},
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenFloatBallToolSettings()
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	time.Sleep(400 * time.Millisecond)

	var tab int
	var headerTop, contentTop float32
	Do(func() {
		p := ws.setP
		tab = p.subTabs.Active
		p.layoutControls()
		contentTop = p.contentRect.Y
		for _, r := range p.rows {
			if r.header == fbToolsHeader() {
				headerTop = r.rect.Y
			}
		}
		snapWindowIfRequested(t, ws.win, "settings_floatball_tools.png")
	})
	if tab != settingsTabCapture {
		t.Fatalf("opened settings tab %d, want %d", tab, settingsTabCapture)
	}
	if headerTop < contentTop || headerTop > contentTop+40 {
		t.Errorf("tool section header at y=%.0f, want it scrolled to the top of the page (y≈%.0f)", headerTop, contentTop)
	}

	// Move the whiteboard to the top and put it on the wheel.
	Do(func() {
		p := ws.setP
		for p.fbToolIndex(floatball.ToolWhiteboard) > 0 {
			p.fbTools[p.fbToolIndex(floatball.ToolWhiteboard)].up.OnClick()
		}
		r := &p.fbTools[0]
		r.seg.SetSelected(int(floatball.VisWheel), theme.Current())
		r.seg.OnChange(int(floatball.VisWheel))
		p.flush()
	})
	var got config.Config
	select {
	case got = <-saved:
	case <-time.After(2 * time.Second):
		t.Fatal("moving a tool saved nothing")
	}
	wheel, _ := got.Suite.FloatBall.VisibleButtons()
	if len(wheel) != 5 || wheel[0] != floatball.ToolWhiteboard {
		t.Errorf("saved wheel %v, want the whiteboard first and the four defaults after it", wheel)
	}

	// Fill the wheel, then try a seventh tool.
	var refused bool
	var status string
	Do(func() {
		p := ws.setP
		place := func(id string) bool {
			r := &p.fbTools[p.fbToolIndex(id)]
			r.seg.SetSelected(int(floatball.VisWheel), theme.Current())
			return p.placeFBTool(id)
		}
		place(floatball.ToolOCR)
		refused = !place(floatball.ToolTranslate)
		status = p.statusText
		if r := p.fbTools[p.fbToolIndex(floatball.ToolTranslate)]; r.seg.Selected == int(floatball.VisWheel) {
			refused = false
		}
	})
	if !refused {
		t.Errorf("a seventh tool went onto the wheel")
	}
	if status == "" {
		t.Errorf("refusing a seventh wheel tool said nothing")
	}

	// The ball's click runs nothing at first; picking a tool for it saves.
	for len(saved) > 0 {
		<-saved
	}
	var startsNone bool
	Do(func() {
		p := ws.setP
		startsNone = p.fbCenterModes[p.fbCenterDD.Selected] == floatball.CenterNone
		p.fbCenterDD.Selected = slices.Index(p.fbCenterModes, floatball.ToolOCR)
		p.fbCenterDD.OnChange(p.fbCenterDD.Selected)
		p.flush()
	})
	if !startsNone {
		t.Error("the ball's click action does not start as 无")
	}
	select {
	case got = <-saved:
		if a := got.Suite.FloatBall.QuickAction(); a != floatball.ToolOCR {
			t.Errorf("choosing OCR saved the click running %q", a)
		}
	case <-time.After(2 * time.Second):
		t.Error("choosing the ball's click action saved nothing")
	}
}

// TestSettingsDropdownsAllOpen: the page draws and routes the open list of only the dropdowns
// allDropdowns names, so any it leaves out opens invisibly and cannot be picked from.
func TestSettingsDropdownsAllOpen(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	cfg := config.Default()
	var missing []string
	var wsErr error
	Do(func() {
		var ws *Workspace
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore:     clipStore,
			CurrentConfig: func() config.Config { return cfg },
		})
		if wsErr != nil {
			return
		}
		defer ws.Dispose()
		listed := map[uintptr]bool{}
		for _, dd := range ws.setP.allDropdowns() {
			listed[uintptr(unsafe.Pointer(dd))] = true
		}
		v := reflect.ValueOf(ws.setP).Elem()
		ddType := reflect.TypeFor[*widget.Dropdown]()
		for i := range v.NumField() {
			if f := v.Field(i); f.Type() == ddType && !f.IsNil() && !listed[f.Pointer()] {
				missing = append(missing, v.Type().Field(i).Name)
			}
		}
	})
	if wsErr != nil {
		t.Fatalf("NewWorkspace: %v", wsErr)
	}
	if len(missing) > 0 {
		t.Errorf("allDropdowns leaves out %v", missing)
	}
}
