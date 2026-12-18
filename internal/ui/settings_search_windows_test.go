//go:build windows

package ui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/gfx/host"
)

// TestSettingsSearchGPU: typing in the settings search box lists the matching settings of every
// category, with live controls, under headers naming their category; a whole section comes
// when its title matches; nothing found says so; picking a category leaves the search.
func TestSettingsSearchGPU(t *testing.T) {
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
			ws.OpenPage(PageSettings)
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	time.Sleep(300 * time.Millisecond)

	type found struct {
		headers           []string
		ballTog, ballTool bool
		noMatch           bool
		toggled           bool
	}
	search := func(q string) found {
		var f found
		Do(func() {
			p := ws.setP
			// Click into the box, empty it and type q, as a user does.
			ws.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: p.searchEd.Bounds().X + 30, Y: p.searchEd.Bounds().Y + 10})
			ws.handleEvent(host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: p.searchEd.Bounds().X + 30, Y: p.searchEd.Bounds().Y + 10})
			p.searchEd.SetText("")
			for _, r := range q {
				ws.handleEvent(host.Event{Kind: host.EventChar, Rune: r})
			}
			p.layoutControls()
			for _, r := range p.rows {
				switch {
				case r.header != "":
					f.headers = append(f.headers, r.header)
				case r.tog == p.fbTog:
					f.ballTog = true
				case r.block == p.fbWheelEd:
					f.ballTool = true
				case r.plain != "" && strings.Contains(r.plain, q):
					f.noMatch = true
				}
			}
		})
		return f
	}

	f := search("悬浮球")
	if !f.ballTog || !f.ballTool {
		t.Errorf("searching 悬浮球: its toggle %v, its tool editor %v; want both", f.ballTog, f.ballTool)
	}
	if !slices.ContainsFunc(f.headers, func(h string) bool { return strings.Contains(h, "  ›  ") }) {
		t.Errorf("result headers %v, want them to name category and section", f.headers)
	}
	Do(func() { snapWindowIfRequested(t, ws.win, "settings_search.png") })

	// A found setting's control works in place.
	var on, nowOn bool
	Do(func() {
		p := ws.setP
		on = p.fbTog.Checked
		b := p.fbTog.Bounds
		ws.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: b.X + b.W/2, Y: b.Y + b.H/2})
		ws.handleEvent(host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: b.X + b.W/2, Y: b.Y + b.H/2})
		nowOn = p.fbTog.Checked
	})
	if nowOn == on {
		t.Error("clicking a found toggle did not switch it")
	}

	// English words and other categories are found too; nothing matching says so.
	if f := search("PrintScreen"); len(f.headers) == 0 {
		t.Error("searching PrintScreen found nothing")
	}
	if f := search("没有这一项xyz"); !f.noMatch {
		t.Error("a search matching nothing did not say so")
	}

	// Esc clears the search and shows the category again, then leaves the empty box; neither
	// hides the window.
	esc := func() {
		ws.handleEvent(host.Event{Kind: host.EventKeyDown, VK: 0x1B})
		ws.handleEvent(host.Event{Kind: host.EventKeyUp, VK: 0x1B})
	}
	search("截图")
	var q, txt string
	var navActive int
	var focused bool
	Do(func() {
		esc()
		q, txt, navActive, focused = ws.setP.query, ws.setP.searchEd.Text(), ws.setP.nav.Active, ws.setP.searchEd.Focused()
	})
	if q != "" || txt != "" || navActive != ws.setP.cat {
		t.Errorf("after Esc: query %q, text %q, navigation on %d; want the search cleared and category %d shown", q, txt, navActive, ws.setP.cat)
	}
	if !focused {
		t.Error("the first Esc left the search box; it should only clear it")
	}
	Do(func() {
		esc()
		focused = ws.setP.searchEd.Focused()
	})
	if focused {
		t.Error("Esc in the empty search box kept it focused")
	}
	time.Sleep(400 * time.Millisecond)
	var shown bool
	Do(func() { shown = ws.win.ActuallyVisible() })
	if !shown {
		t.Error("Esc in the settings search hid the window")
	}

	// Picking a category leaves the search.
	var query string
	var cat int
	Do(func() {
		ws.setP.selectCat(catPin)
		query, cat = ws.setP.query, ws.setP.cat
	})
	if query != "" || cat != catPin {
		t.Errorf("after picking a category: query %q, category %d; want no query and %d", query, cat, catPin)
	}
}

// TestSettingsNavClicksGPU: clicking each category in the settings navigation shows it, and
// none is empty.
func TestSettingsNavClicksGPU(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	cfg := config.Default()
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore:     clipStore,
			CurrentConfig: func() config.Config { return cfg },
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenPage(PageSettings)
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	time.Sleep(300 * time.Millisecond)
	for cat := catCount - 1; cat >= 0; cat-- {
		var shown, rows int
		Do(func() {
			r := ws.setP.nav.ItemRect(cat)
			ws.handleEvent(host.Event{Kind: host.EventMouseMove, X: r.X + r.W/2, Y: r.Y + r.H/2})
			ws.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: r.X + r.W/2, Y: r.Y + r.H/2})
			ws.handleEvent(host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: r.X + r.W/2, Y: r.Y + r.H/2})
			ws.setP.layoutControls()
			shown, rows = ws.setP.cat, len(ws.setP.rows)
		})
		if shown != cat {
			t.Errorf("clicking category %d showed %d", cat, shown)
		}
		if rows < 2 {
			t.Errorf("category %d shows %d rows", cat, rows)
		}
	}
}

// TestPointerMovesDoNotRelayoutGPU: once a frame has laid the window out, pointer moves that
// change nothing lay it out no more; one that changes something does, before the next event.
func TestPointerMovesDoNotRelayoutGPU(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	cfg := config.Default()
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{ClipStore: clipStore, CurrentConfig: func() config.Config { return cfg }})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenPage(PageSettings)
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	time.Sleep(300 * time.Millisecond)

	var quiet, after int
	Do(func() {
		ws.win.RenderNow()
		// Over the status bar, where nothing hovers.
		x, y := ws.statusR.X+ws.statusR.W/2, ws.statusR.Y+ws.statusR.H/2
		ws.handleEvent(host.Event{Kind: host.EventMouseMove, X: x, Y: y})
		ws.win.RenderNow()
		n := ws.layouts
		for i := range 100 {
			ws.handleEvent(host.Event{Kind: host.EventMouseMove, X: x + float32(i%3), Y: y})
		}
		quiet = ws.layouts - n
		ws.setP.statusText = "changed"
		ws.invalidate()
		ws.handleEvent(host.Event{Kind: host.EventMouseMove, X: x, Y: y})
		after = ws.layouts - n - quiet
	})
	if quiet > 2 {
		t.Errorf("100 pointer moves over an unchanged window laid it out %d times", quiet)
	}
	if after != 1 {
		t.Errorf("a move after a change laid the window out %d times, want 1", after)
	}
}

// TestSettingsRowsOutOfViewIgnoreClicksGPU: a toggle scrolled below the visible part of the
// page, under the status bar, does not switch when that spot is clicked.
func TestSettingsRowsOutOfViewIgnoreClicksGPU(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	cfg := config.Default()
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{ClipStore: clipStore, CurrentConfig: func() config.Config { return cfg }})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenPage(PageSettings)
			ws.setP.selectCat(catCapture)
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	time.Sleep(300 * time.Millisecond)

	var found, before, after bool
	Do(func() {
		p := ws.setP
		p.layoutControls()
		for _, r := range p.rows {
			b := r.tog
			if b == nil || b.Bounds.Y < p.contentRect.Bottom()+2 {
				continue
			}
			found, before = true, b.Checked
			x, y := b.Bounds.X+b.Bounds.W/2, b.Bounds.Y+b.Bounds.H/2
			ws.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: x, Y: y})
			ws.handleEvent(host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: x, Y: y})
			after = b.Checked
			break
		}
	})
	if !found {
		t.Fatal("no toggle lies below the visible part of the page; the check needs one")
	}
	if after != before {
		t.Error("clicking under the page switched a toggle scrolled out of view")
	}
}
