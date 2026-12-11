//go:build windows

package ui

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/history"
)

// TestViewerAssocWindowGPU covers the image viewer's association manager, opened from the
// viewer settings: it lists each format with the program that opens it now, a toggle
// registers SnipGlyph for one format, "associate all" for the rest, and Esc closes it.
func TestViewerAssocWindowGPU(t *testing.T) {
	requireUITests(t)

	var mu sync.Mutex
	state := []ViewerAssocFormat{
		{Ext: ".png", Associated: true, IsDefault: true, DefaultApp: "SnipGlyph"},
		{Ext: ".jpg", Associated: true, DefaultApp: "照片"},
		{Ext: ".webp", DefaultApp: "Microsoft Edge"},
		{Ext: ".gif", DefaultApp: "照片"},
		{Ext: ".heic"},
	}
	var calls []string
	formats := func() []ViewerAssocFormat {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(state)
	}
	setAssoc := func(exts []string, on bool) error {
		mu.Lock()
		defer mu.Unlock()
		for _, e := range exts {
			mark := "-"
			if on {
				mark = "+"
			}
			calls = append(calls, mark+e)
			for i := range state {
				if state[i].Ext == e {
					state[i].Associated = on
				}
			}
		}
		return nil
	}

	clipStore, _ := clipFixture(t)
	cfg := config.Default()
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore:               clipStore,
			SearchHistory:           func(context.Context, string, int) ([]history.Entry, int, error) { return nil, 0, nil },
			Engines:                 func() ([]string, int) { return []string{"百度翻译"}, 0 },
			CurrentConfig:           func() config.Config { return cfg },
			ViewerAssocFormats:      formats,
			OnSetViewerAssociations: setAssoc,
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
	time.Sleep(350 * time.Millisecond)

	// The settings button opens the manager.
	var open bool
	Do(func() {
		ws.setP.viewerAssocBt.OnClick()
		open = ws.assocWin != nil && ws.assocWin.win != nil && !ws.assocWin.win.Closed()
	})
	if !open {
		t.Fatal("the manage button opened no association window")
	}
	waitRows := func(what string, cond func(a *viewerAssocWindow) bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			var ok bool
			Do(func() { ok = ws.assocWin != nil && !ws.assocWin.loading && cond(ws.assocWin) })
			if ok {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	waitRows("the format list", func(a *viewerAssocWindow) bool { return len(a.rows) == 5 })

	var assoc, defs int
	var webpTog struct{ X, Y float32 }
	Do(func() {
		a := ws.assocWin
		a.win.RenderNow()
		assoc, defs = a.counts()
		b := a.rows[2].tog.Bounds
		webpTog.X, webpTog.Y = b.X+b.W/2, b.Y+b.H/2
		snapWindowIfRequested(t, a.win, "viewer_assoc.png")
	})
	if assoc != 2 || defs != 1 {
		t.Fatalf("counts: %d associated, %d default; want 2, 1", assoc, defs)
	}

	// Clicking the .webp toggle registers SnipGlyph for .webp alone.
	Do(func() {
		a := ws.assocWin
		a.handleEvent(host.Event{Kind: host.EventMouseMove, X: webpTog.X, Y: webpTog.Y})
		a.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: webpTog.X, Y: webpTog.Y})
		a.handleEvent(host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: webpTog.X, Y: webpTog.Y})
	})
	waitRows(".webp associated", func(a *viewerAssocWindow) bool { return a.rows[2].f.Associated })
	mu.Lock()
	got := slices.Clone(calls)
	mu.Unlock()
	if !slices.Equal(got, []string{"+.webp"}) {
		t.Fatalf("toggle calls %v, want [+.webp]", got)
	}

	// "Associate all" registers the formats still left out.
	Do(func() { ws.assocWin.allOnBt.OnClick() })
	waitRows("every format associated", func(a *viewerAssocWindow) bool {
		n, _ := a.counts()
		return n == 5
	})
	mu.Lock()
	got = slices.Clone(calls[1:])
	mu.Unlock()
	if !slices.Equal(got, []string{"+.gif", "+.heic"}) {
		t.Fatalf("associate-all calls %v, want [+.gif +.heic]", got)
	}

	// Esc closes the window.
	Do(func() { ws.assocWin.handleEvent(host.Event{Kind: host.EventKeyDown, VK: 0x1B}) })
	deadline := time.Now().Add(3 * time.Second)
	for {
		Do(func() { open = ws.assocWin != nil })
		if !open {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Esc did not close the association window")
		}
		time.Sleep(30 * time.Millisecond)
	}
}
