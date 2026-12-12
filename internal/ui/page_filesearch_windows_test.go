//go:build windows

package ui

import (
	"context"
	"testing"
	"time"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/history"
	"SnipGlyph/internal/launcher"
)

// TestFileSearchColumnDividersGPU drags and double-clicks the result header's dividers on the
// workspace page: a drag moves its divider with the pointer instead of sorting, the widths are
// stored once at the drop, a double-click fits the name column to the names in view, and a
// search opened later starts with the stored widths.
func TestFileSearchColumnDividersGPU(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	cfg := config.Default()
	stored := config.FileSearchColumns{Size: 90}
	var saves int
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore:     clipStore,
			SearchHistory: func(context.Context, string, int) ([]history.Entry, int, error) { return nil, 0, nil },
			Engines:       func() ([]string, int) { return []string{"百度翻译"}, 0 },
			CurrentConfig: func() config.Config { return cfg },
			FileSearch: FileSearchWindowOptions{
				Columns:         func() config.FileSearchColumns { return stored },
				OnColumnsChange: func(c config.FileSearchColumns) { stored = c; saves++ },
			},
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenPage(PageFileSearch)
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	time.Sleep(400 * time.Millisecond) // let the page slide settle

	// Three rows, one with a long name, stand in for search results.
	Do(func() {
		v := ws.fsP.view
		names := []string{"a.txt", "quarterly-report-final-revised-with-appendix-and-notes.xlsx", "b.go"}
		pg := &fsPage{}
		for _, n := range names {
			pg.items = append(pg.items, launcher.Item{Title: n})
			pg.disp = append(pg.disp, fsRowDisplay{dir: `C:\Users\demo\Documents`, sizeStr: "12.4 KB", mtimeStr: "2026-12-01 09:30"})
		}
		v.pages = map[int]*fsPage{0: pg}
		v.rowsTotal = len(names)
		v.selected = 0
		ws.win.RenderNow()
	})

	var loaded config.FileSearchColumns
	var divs [3]float32
	var hdrY, ox, oy float32
	var sortBefore int
	Do(func() {
		v := ws.fsP.view
		loaded = v.cols
		divs = v.columnDividers()
		hdrY = v.colHdrRect.Y + v.colHdrRect.H*0.5
		ox, oy = v.embed.rect.X, v.embed.rect.Y
		sortBefore = int(v.sortField)
	})
	if loaded != (config.FileSearchColumns{Size: 90}) {
		t.Fatalf("page opened with widths %+v; want the stored ones", loaded)
	}
	ev := func(kind host.EventKind, x float32) host.Event {
		return host.Event{Kind: kind, Button: host.ButtonLeft, X: ox + x, Y: oy + hdrY}
	}

	// Hovering a divider marks it; dragging the name|path divider 30 DIPs left moves only it.
	var hoverDiv, hoverCol, sortAfter int
	var after [3]float32
	var savesMid int
	Do(func() {
		v := ws.fsP.view
		ws.handleEvent(ev(host.EventMouseMove, divs[0]+1))
		hoverDiv, hoverCol = v.hoverDiv, v.hoverCol
		ws.win.RenderNow()
		snapWindowIfRequested(t, ws.win, "file_search_divider_hover.png")
		ws.handleEvent(ev(host.EventMouseDown, divs[0]+1))
		ws.handleEvent(ev(host.EventMouseMove, divs[0]-14))
		ws.handleEvent(ev(host.EventMouseMove, divs[0]-29))
		savesMid = saves
		ws.win.RenderNow()
		snapWindowIfRequested(t, ws.win, "file_search_divider_drag.png")
		ws.handleEvent(ev(host.EventMouseUp, divs[0]-29))
		ws.win.RenderNow()
		after = v.columnDividers()
		sortAfter = int(v.sortField)
	})
	if hoverDiv != 1 || hoverCol != 0 {
		t.Fatalf("pointer on the name|path divider: hoverDiv=%d hoverCol=%d; want divider 1, no column", hoverDiv, hoverCol)
	}
	if after[0] != divs[0]-30 || after[1] != divs[1] || after[2] != divs[2] {
		t.Fatalf("dividers %v after dragging the first 30 DIPs left from %v; want only the first moved", after, divs)
	}
	if sortAfter != sortBefore {
		t.Fatalf("dragging a divider changed the sort from %d to %d", sortBefore, sortAfter)
	}
	if savesMid != 0 || saves != 1 || stored.Name == 0 || stored.Size != 90 {
		t.Fatalf("saves mid-drag %d, after %d, stored %+v; want one save at the drop with the new name width", savesMid, saves, stored)
	}

	// Double-clicking the divider fits the name column to the long name, which needs more.
	dragged := stored
	var fitted config.FileSearchColumns
	Do(func() {
		v := ws.fsP.view
		d := v.columnDividers()[0]
		ws.handleEvent(ev(host.EventMouseDown, d))
		ws.handleEvent(ev(host.EventMouseUp, d))
		ws.handleEvent(ev(host.EventMouseDoubleClick, d))
		ws.handleEvent(ev(host.EventMouseUp, d))
		fitted = v.cols
		ws.win.RenderNow()
		snapWindowIfRequested(t, ws.win, "file_search_divider_fit.png")
	})
	if fitted.Name <= dragged.Name || saves != 2 || fitted != stored {
		t.Fatalf("double-click fit: widths %+v from %+v, %d saves, stored %+v; want a wider name column stored once more", fitted, dragged, saves, stored)
	}
}

// TestFileSearchPageGPU covers file search as a workspace page: its Ctrl+digit opens it with the
// keyboard in its search box, events reach it in its own coordinates, Esc clears the query
// before it hides the window, and leaving the page lets go of it.
func TestFileSearchPageGPU(t *testing.T) {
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
	time.Sleep(350 * time.Millisecond)
	ctrl := func(vk uint32) host.Event {
		return host.Event{Kind: host.EventKeyDown, VK: vk, Mods: host.Modifiers{Ctrl: true}}
	}
	key := func(vk uint32) host.Event { return host.Event{Kind: host.EventKeyDown, VK: vk} }
	char := func(r rune) host.Event { return host.Event{Kind: host.EventChar, Rune: r} }

	digit := func(p Page) uint32 { return uint32(pageShortcutDigit(int(p))[0]) }

	// Its Ctrl+digit opens the page with the keyboard in its own search box, not the workspace's.
	var page Page
	var made, active, edFocused, wsSearchFocused bool
	Do(func() {
		ws.handleEvent(ctrl(digit(PageFileSearch)))
		page = ws.page
		if v := ws.fsP.view; v != nil {
			made, active, edFocused = true, v.embed.active, v.ed.Focused()
		}
		wsSearchFocused = ws.search.Focused()
	})
	if page != PageFileSearch || !made || !active {
		t.Fatalf("Ctrl+digit: page %d, view made=%v active=%v; want the file search page, active", page, made, active)
	}
	if !edFocused || wsSearchFocused {
		t.Fatalf("Ctrl+digit: search box focused=%v, workspace search focused=%v; want only the page's", edFocused, wsSearchFocused)
	}
	time.Sleep(350 * time.Millisecond) // let the page slide settle so pageR is final

	// Typing goes into the page's search box, drawn inside the page area, and the IME caret
	// is placed in window coordinates.
	var text string
	var edR, pageR, viewR struct{ X, Y float32 }
	var imeX, imeY float32
	Do(func() {
		for _, r := range "abc" {
			ws.handleEvent(char(r))
		}
		ws.win.RenderNow()
		v := ws.fsP.view
		text = v.ed.Text()
		b := v.ed.Bounds()
		edR.X, edR.Y = b.X, b.Y
		pageR.X, pageR.Y = ws.pageR.X, ws.pageR.Y
		viewR.X, viewR.Y = v.embed.rect.X, v.embed.rect.Y
		imeX, imeY = v.ed.IMEOffset()
		snapWindowIfRequested(t, ws.win, "workspace_file_search.png")
	})
	if text != "abc" {
		t.Fatalf("typed %q into the page, want %q", text, "abc")
	}
	if viewR != pageR || imeX != pageR.X || imeY != pageR.Y {
		t.Fatalf("view at %v, IME offset (%v, %v); want both at the page origin %v", viewR, imeX, imeY, pageR)
	}
	if edR.X > 40 || edR.Y > 20 {
		t.Fatalf("search box at %v in page coordinates; want it at the page's top left", edR)
	}

	// Hovering the preview toggle, in window coordinates, shows its tooltip in the workspace's shared tooltip,
	// and moving onto workspace chrome replaces/clears it cleanly without overlap.
	var tip, chromeTip, stalePageTip string
	Do(func() {
		v := ws.fsP.view
		r := v.prevTogBt.Bounds
		ws.handleEvent(host.Event{Kind: host.EventMouseMove, X: v.embed.rect.X + r.X + r.W*0.5, Y: v.embed.rect.Y + r.Y + r.H*0.5})
		tip = ws.tooltip.Text()
		cb := ws.closeBt.Bounds
		ws.handleEvent(host.Event{Kind: host.EventMouseMove, X: cb.X + cb.W*0.5, Y: cb.Y + cb.H*0.5})
		chromeTip = ws.tooltip.Text()
		stalePageTip = v.tooltip.Text()
	})
	if tip == "" {
		t.Fatal("hovering the page's preview toggle showed no tooltip")
	}
	if chromeTip == "" || chromeTip == tip || stalePageTip != "" {
		t.Fatalf("moving to close button: wsTip=%q (prev=%q) pageTip=%q; want clean handoff with no overlap", chromeTip, tip, stalePageTip)
	}

	// The first Esc clears the query and keeps the window; the second hides it.
	var visible bool
	Do(func() {
		ws.handleEvent(key(0x1B))
		text, visible = ws.fsP.view.ed.Text(), ws.win.Visible()
	})
	if text != "" || !visible {
		t.Fatalf("first Esc: query %q, window visible=%v; want the query cleared, window kept", text, visible)
	}

	// Switching to Settings by its Ctrl+digit lets go of the search.
	Do(func() {
		ws.handleEvent(ctrl(digit(PageSettings)))
		page, active, edFocused = ws.page, ws.fsP.view.embed.active, ws.fsP.view.ed.Focused()
	})
	if page != PageSettings || active || edFocused {
		t.Fatalf("Settings Ctrl+digit: page %d, file search active=%v focused=%v; want Settings and the search let go", page, active, edFocused)
	}

	// Back on the page with an empty query, Esc hides the window and the page lets go.
	Do(func() {
		ws.SelectPage(PageFileSearch)
		ws.handleEvent(key(0x1B))
		visible, active = ws.win.Visible(), ws.fsP.view.embed.active
	})
	if visible || active {
		t.Fatalf("Esc on an empty query: window visible=%v, page active=%v; want the window hidden", visible, active)
	}
}
