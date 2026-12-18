package ui

import (
	"context"
	"image"
	"testing"
	"time"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
)

// fakeClipboardText stands in for the clipboard, leaving the user's alone.
func fakeClipboardText(t *testing.T, content *string) {
	t.Helper()
	prev := clipboardText
	t.Cleanup(func() { clipboardText = prev })
	clipboardText = func(context.Context) (string, error) { return *content, nil }
}

// rightClickOpensMenu right-clicks the middle of an editor through the window's event handler
// and reports whether the edit menu opened, closing it again.
func rightClickOpensMenu(handle func(host.Event), ed *text.Editor) bool {
	r := ed.Bounds()
	x, y := r.X+r.W/2, r.Y+r.H/2
	handle(host.Event{Kind: host.EventMouseDown, Button: host.ButtonRight, X: x, Y: y})
	handle(host.Event{Kind: host.EventMouseUp, Button: host.ButtonRight, X: x, Y: y})
	open := widget.IsMenuOpen()
	widget.DismissActiveMenu()
	return open
}

// The translate workbench's 粘贴 button puts the clipboard's text in the source and translates
// it, says so when the clipboard holds no text, and both text boxes open the edit menu on a
// right-click.
func TestTranslatePagePasteAndRightClickGPU(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	clip := "clipboard words"
	fakeClipboardText(t, &clip)
	translated := make(chan string, 4)
	cfg := config.Default()
	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore: clipStore,
			Engines:   func() ([]string, int) { return []string{"百度翻译"}, 0 },
			TranslateText: func(_ context.Context, s string, _ int) (string, string, error) {
				translated <- s
				return "", "译文：" + s, nil
			},
			CurrentConfig: func() config.Config { return cfg },
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenInTranslate("old text", "")
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	time.Sleep(350 * time.Millisecond)

	Do(func() { ws.transP.pasteSrc.OnClick() })
	select {
	case s := <-translated:
		if s != clip {
			t.Errorf("translated %q, want the pasted %q", s, clip)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("粘贴 translated nothing")
	}
	var src string
	Do(func() { src = ws.transP.source.Text() })
	if src != clip {
		t.Errorf("source after 粘贴 = %q, want %q", src, clip)
	}

	clip = ""
	Do(func() { ws.transP.pasteSrc.OnClick() })
	time.Sleep(200 * time.Millisecond)
	var label string
	Do(func() {
		label, src = ws.transP.pasteSrc.Text, ws.transP.source.Text()
		snapWindowIfRequested(t, ws.win, "translate_paste_empty.png")
	})
	if label != i18n.Tr("无文字") || src == "" {
		t.Errorf("粘贴 with an empty clipboard: button %q, source %q; want a note and the source kept", label, src)
	}

	var srcMenu, resMenu bool
	Do(func() {
		srcMenu = rightClickOpensMenu(ws.handleEvent, ws.transP.source)
		resMenu = rightClickOpensMenu(ws.handleEvent, ws.transP.result)
	})
	if !srcMenu || !resMenu {
		t.Errorf("right-click menus: source %v, result %v; want both", srcMenu, resMenu)
	}
}

func TestPopupPasteAndRightClickGPU(t *testing.T) {
	requireUITests(t)
	clip := "from the clipboard"
	fakeClipboardText(t, &clip)
	translated := make(chan string, 4)
	var p *Popup
	var openErr error
	Do(func() {
		p, openErr = NewPopup(PopupOptions{
			Title:       "SnipGlyph · 输入翻译",
			Anchor:      image.Rect(200, 200, 600, 300),
			Engines:     []string{"百度翻译"},
			OnTranslate: func(s string, _ int) { translated <- s },
		})
		if openErr == nil {
			p.SetSource("") // unpinned: it closes when it loses the activation, but not to its own menu
		}
	})
	if openErr != nil {
		t.Fatal(openErr)
	}
	defer Do(func() { p.finishClose() })
	time.Sleep(200 * time.Millisecond)

	Do(func() { p.pasteSrc.OnClick() })
	select {
	case s := <-translated:
		if s != clip {
			t.Errorf("translated %q, want the pasted %q", s, clip)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("粘贴 translated nothing")
	}
	var menu bool
	Do(func() {
		snapWindowIfRequested(t, p.win, "popup_paste.png")
		r := p.source.Bounds()
		x, y := r.X+r.W/2, r.Y+r.H/2
		p.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonRight, X: x, Y: y})
		p.handleEvent(host.Event{Kind: host.EventMouseUp, Button: host.ButtonRight, X: x, Y: y})
		menu = widget.IsMenuOpen()
	})
	if !menu {
		t.Fatal("right-clicking the popup's source opened no menu")
	}
	time.Sleep(300 * time.Millisecond) // the menu takes the activation
	var gone bool
	Do(func() {
		gone = p.gone()
		widget.DismissActiveMenu()
	})
	if gone {
		t.Error("the popup closed when its text box's menu opened")
	}

	// Closing the menu the way a pick does hands the activation back: the popup stays.
	time.Sleep(300 * time.Millisecond)
	var overlap bool
	Do(func() {
		gone = p.gone()
		overlap = p.pasteSrc.Bounds.Right() > p.copySrc.Bounds.X
	})
	if gone {
		t.Error("the popup closed after its text box's menu was used")
	}
	if overlap {
		t.Error("the copy button covers part of 粘贴, taking its clicks")
	}

	// A click on another window while the menu is open closes the menu, and the popup with it.
	var other *host.Window
	var otherErr error
	Do(func() {
		r := p.source.Bounds()
		p.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonRight, X: r.X + 10, Y: r.Y + 10})
		p.handleEvent(host.Event{Kind: host.EventMouseUp, Button: host.ButtonRight, X: r.X + 10, Y: r.Y + 10})
	})
	time.Sleep(300 * time.Millisecond)
	Do(func() {
		other, otherErr = host.NewWindow(host.WindowConfig{Title: "other", WidthDIP: 120, HeightDIP: 80})
		if otherErr == nil {
			other.Show(false)
			host.SetForegroundWindow(other.HWND())
		}
	})
	if otherErr != nil {
		t.Fatal(otherErr)
	}
	defer Do(func() { other.Close() })
	time.Sleep(600 * time.Millisecond)
	Do(func() { gone = p.gone() })
	if !gone {
		t.Error("the popup stayed open after a click elsewhere dismissed its text box's menu")
	}
}
