//go:build windows

package ui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/history"
	"SnipGlyph/internal/launcher"
)

// TestFileSearchPreviewFindGPU covers Ctrl+F in a text preview: it searches the whole file,
// case-insensitively, steps through matches with Enter, moves the preview to a match past
// the part it first shows, and Esc closes it.
func TestFileSearchPreviewFindGPU(t *testing.T) {
	requireUITests(t)

	// A 200 KB text file with one match near the top and one far past the first 64 KB.
	var b strings.Builder
	for i := 0; b.Len() < 200*1024; i++ {
		switch i {
		case 10:
			b.WriteString("line 10 holds the first NEEDLE of the file\n")
		case 3000:
			b.WriteString("line 3000 holds the second Needle, far below\n")
		default:
			fmt.Fprintf(&b, "line %d: lorem ipsum dolor sit amet 文本内容\n", i)
		}
	}
	path := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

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
			ws.OpenPage(PageFileSearch)
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	time.Sleep(450 * time.Millisecond)

	// Show the file as the only result and wait for its preview.
	Do(func() {
		v := ws.fsP.view
		items := []launcher.Item{{
			Key: "file:" + path, ProviderID: launcher.ProviderFiles, Title: "notes.txt", Subtitle: filepath.Dir(path),
			IconKind: launcher.IconFile, CopyFilePath: path, FileSize: uint64(b.Len()),
		}}
		v.pages = map[int]*fsPage{0: {items: items, disp: buildRowDisplay(items, "", false)}}
		v.rowsTotal = 1
		v.selected = 0
		v.refreshPreviewNow(true)
	})
	waitFor := func(what string, cond func(v *FileSearchWindow) bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			var ok bool
			Do(func() { ok = cond(ws.fsP.view) })
			if ok {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	waitFor("the text preview", func(v *FileSearchWindow) bool { return v.preview != nil })

	var kind launcher.PreviewKind
	var shownLen int
	Do(func() {
		v := ws.fsP.view
		kind, shownLen = v.preview.Kind, len(v.previewEd.Text())
		ws.win.RenderNow()
		snapWindowIfRequested(t, ws.win, "file_search_text_preview.png")
	})
	if kind != launcher.PreviewText {
		t.Fatalf("preview kind %d, want text", kind)
	}
	if shownLen > launcher.PreviewTextBytes+64 {
		t.Fatalf("preview shows %d bytes, want at most about %d", shownLen, launcher.PreviewTextBytes)
	}

	// Ctrl+F in the focused preview opens its find bar with the keyboard.
	var open, focused bool
	Do(func() {
		v := ws.fsP.view
		v.focusPreview(theme.Current())
		ws.handleEvent(host.Event{Kind: host.EventKeyDown, VK: 'F', Mods: host.Modifiers{Ctrl: true}})
		open, focused = v.find.open, v.find.ed.Focused()
	})
	if !open || !focused {
		t.Fatalf("Ctrl+F in the preview: find open=%v focused=%v; want both", open, focused)
	}
	waitFor("the whole file", func(v *FileSearchWindow) bool { return !v.find.loading && v.find.full != "" })

	// Typing searches the whole file, ignoring case.
	var matches, cur, winLo int
	var status string
	Do(func() {
		for _, r := range "needle" {
			ws.handleEvent(host.Event{Kind: host.EventChar, Rune: r})
		}
		v := ws.fsP.view
		matches, cur, winLo, status = len(v.find.matches), v.find.cur, v.find.winLo, v.findStatus()
		ws.win.RenderNow()
		snapWindowIfRequested(t, ws.win, "file_search_find.png")
	})
	if matches != 2 || cur != 0 || winLo != 0 || status != "1/2" {
		t.Fatalf("after typing: %d matches, current %d, window from %d, status %q; want 2, 0, 0, \"1/2\"", matches, cur, winLo, status)
	}

	// Enter moves to the match past the first 64 KB: the preview moves there and scrolls to it.
	var head string
	var offset float32
	Do(func() {
		v := ws.fsP.view
		ws.handleEvent(host.Event{Kind: host.EventKeyDown, VK: 0x0D})
		ws.win.RenderNow()
		ws.win.RenderNow()
		cur, winLo, status = v.find.cur, v.find.winLo, v.findStatus()
		head = v.previewEd.Text()
		head = head[:min(len(head), 40)]
		offset = v.previewEd.ScrollOffset()
		snapWindowIfRequested(t, ws.win, "file_search_find_next.png")
	})
	if cur != 1 || winLo == 0 || status != "2/2" {
		t.Fatalf("after Enter: current %d, window from %d, status %q; want 1, past the start, \"2/2\"", cur, winLo, status)
	}
	if !strings.HasPrefix(head, "… ") || offset <= 0 {
		t.Fatalf("after Enter: preview starts %q scrolled to %.0f; want the omitted-lines note and a scroll to the match", head, offset)
	}

	// Shift+Enter wraps back to the first match at the top of the file.
	Do(func() {
		v := ws.fsP.view
		ws.handleEvent(host.Event{Kind: host.EventKeyDown, VK: 0x0D, Mods: host.Modifiers{Shift: true}})
		cur, winLo = v.find.cur, v.find.winLo
	})
	if cur != 0 || winLo != 0 {
		t.Fatalf("after Shift+Enter: current %d, window from %d; want 0, 0", cur, winLo)
	}

	// Esc closes the find bar and hands the keyboard back to the preview.
	var previewFocused bool
	Do(func() {
		v := ws.fsP.view
		ws.handleEvent(host.Event{Kind: host.EventKeyDown, VK: 0x1B})
		open, focused, previewFocused = v.find.open, v.find.ed.Focused(), v.previewEd.Focused()
	})
	if open || focused || !previewFocused {
		t.Fatalf("Esc: find open=%v focused=%v, preview focused=%v; want find closed and the preview focused", open, focused, previewFocused)
	}
}

// TestFindWindowEdgesStayOnRunes checks that the part of a one-line (minified) file shown
// around a match starts and ends on rune boundaries and still holds the match.
func TestFindWindowEdgesStayOnRunes(t *testing.T) {
	s := strings.Repeat("中文abc", 40000) // 360 KB, no line breaks
	for _, at := range []int{1, 4095, 4096, 100001, len(s) - 2} {
		lo, hi := lineStartNear(s, at), lineEndNear(s, at)
		if lo > at || hi < at || at-lo > 4096 || hi-at > 4096 {
			t.Fatalf("at %d: window [%d, %d) strays more than 4 KB or misses it", at, lo, hi)
		}
		if !utf8.ValidString(s[lo:hi]) {
			t.Fatalf("at %d: window [%d, %d) cuts a rune", at, lo, hi)
		}
	}
	if got := asciiLower("NeedLE 中文 ABC"); got != "needle 中文 abc" || len(got) != len("NeedLE 中文 ABC") {
		t.Fatalf("asciiLower = %q", got)
	}
}
