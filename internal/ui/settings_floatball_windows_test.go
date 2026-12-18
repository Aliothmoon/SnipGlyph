package ui

import (
	"math"
	"reflect"
	"slices"
	"testing"
	"time"
	"unsafe"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/floatball"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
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
	var headerTop, contentTop, contentBottom float32
	Do(func() {
		p := ws.setP
		tab = p.cat
		p.layoutControls()
		contentTop, contentBottom = p.contentRect.Y, p.contentRect.Bottom()
		for _, r := range p.rows {
			if r.header == fbToolsHeader() {
				headerTop = r.rect.Y
			}
		}
		snapWindowIfRequested(t, ws.win, "settings_floatball_tools.png")
	})
	if tab != catFloatBall {
		t.Fatalf("opened settings category %d, want %d", tab, catFloatBall)
	}
	if headerTop < contentTop || headerTop > contentBottom-200 {
		t.Errorf("tool section header at y=%.0f, want it in view near the top (page %.0f..%.0f)", headerTop, contentTop, contentBottom)
	}

	var startsNone bool
	Do(func() {
		p := ws.setP
		startsNone = p.fbCenterModes[p.fbCenterDD.Selected] == floatball.CenterNone
	})
	if !startsNone {
		t.Error("the ball's click action does not start as 无")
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
	// drag drags tool id from wherever the editor shows it to the point to gives.
	drag := func(id string, to func(e *fbWheelEditor) gfx.Point) {
		Do(func() {
			ws.setP.layoutControls()
			ws.win.Invalidate()
		})
		time.Sleep(120 * time.Millisecond)
		Do(func() {
			e := ws.setP.fbWheelEd
			var from gfx.Rect
			for _, w := range []floatball.WheelPreview{e.main, e.more} {
				if k := slices.Index(w.IDs, id); k >= 0 {
					from = w.SliceRect(k)
				}
			}
			for _, ch := range e.chips {
				if ch.id == id {
					from = ch.rect
				}
			}
			dragTo(ws.handleEvent, from, to(e))
		})
	}
	firstSlot := func(e *fbWheelEditor) gfx.Point { return wheelPoint(e.main, 0, 0.2) }

	// The whiteboard, from the More wheel to the front of the ball's wheel.
	drain()
	drag(floatball.ToolWhiteboard, firstSlot)
	wheel, _ := waitSave("dragging the whiteboard onto the wheel").Suite.FloatBall.VisibleButtons()
	if len(wheel) != 5 || wheel[0] != floatball.ToolWhiteboard {
		t.Errorf("saved wheel %v, want the whiteboard first and the four defaults after it", wheel)
	}

	// Fill the wheel, then try a seventh tool.
	drain()
	drag(floatball.ToolOCR, firstSlot)
	waitSave("dragging OCR onto the wheel")
	drag(floatball.ToolTranslate, firstSlot)
	var status string
	var onWheel int
	Do(func() {
		status = ws.setP.statusText
		onWheel = len(floatball.ButtonIDs(ws.setP.fbWheelEd.buttons, floatball.VisWheel))
	})
	if onWheel != floatball.MaxWheelTools {
		t.Errorf("the wheel holds %d tools after a seventh was dropped on it, want %d", onWheel, floatball.MaxWheelTools)
	}
	if status == "" {
		t.Errorf("refusing a seventh wheel tool said nothing")
	}

	// A tool into the hidden tray, and one onto the ball, which makes it the quick action.
	drain()
	drag(floatball.ToolViewer, func(e *fbWheelEditor) gfx.Point {
		return gfx.Point{X: e.tray.rect.X + e.tray.rect.W/2, Y: e.tray.rect.Y + e.tray.rect.H/2}
	})
	got := waitSave("dragging a tool into the hidden tray")
	if !slices.Contains(floatball.ButtonIDs(got.Suite.FloatBall.Buttons, floatball.VisHidden), floatball.ToolViewer) {
		t.Error("a tool dropped in the tray is not hidden")
	}
	drain()
	drag(floatball.ToolPin, func(e *fbWheelEditor) gfx.Point { return e.main.Center() })
	if a := waitSave("dropping a tool on the ball").Suite.FloatBall.QuickAction(); a != floatball.ToolPin {
		t.Errorf("dropping pin on the ball made the quick action %q", a)
	}
	Do(func() { snapWindowIfRequested(t, ws.win, "settings_floatball_edited.png") })

	checkDragEditorLetsGo(t, ws, ws.setP.fbWheelEd, func() gfx.Rect { return ws.setP.fbWheelEd.main.SliceRect(0) })

	// The dropdown sets it too.
	drain()
	Do(func() {
		p := ws.setP
		p.fbCenterDD.Selected = slices.Index(p.fbCenterModes, floatball.ToolOCR)
		p.fbCenterDD.OnChange(p.fbCenterDD.Selected)
	})
	if a := waitSave("choosing the ball's click action").Suite.FloatBall.QuickAction(); a != floatball.ToolOCR {
		t.Errorf("choosing OCR saved the click running %q", a)
	}
}

// wheelPoint returns the point a fraction f of the way along slot i of w, at its ring's middle.
func wheelPoint(w floatball.WheelPreview, i int, f float64) gfx.Point {
	r, start := w.Layout.SliceEdge(i)
	deg := (start + r.Dir*r.Slice*f) * math.Pi / 180
	rad := (r.Inner + r.Outer) / 2
	c := w.Center()
	return gfx.Point{X: c.X + float32(rad*math.Cos(deg)), Y: c.Y - float32(rad*math.Sin(deg))}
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
