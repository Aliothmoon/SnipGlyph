package app

import (
	"context"
	"image"
	"image/color"
	"testing"

	"github.com/tailscale/win"

	"SnipGlyph/internal/annotate"
)

func TestVerifiedPasteAbortsOnFocusTimeoutOrFocusSwitch(t *testing.T) {
	const target win.HWND = 0x1234
	const other win.HWND = 0x5678

	// 1. Target window already closed -> must abort without sending Ctrl+V.
	pasted := false
	ok := executeVerifiedPaste(
		target,
		func(win.HWND) bool { return false },
		func(win.HWND) bool { return true },
		func() win.HWND { return target },
		func(context.Context) error { return nil },
		func() error { pasted = true; return nil },
	)
	if ok || pasted {
		t.Fatalf("expected abort when target window is closed")
	}

	// 2. Focus never returns to target (timeout) -> must abort without sending Ctrl+V.
	// Use a fake window check that fails after 2 polls so test finishes in ~10ms.
	polls := 0
	pasted = false
	ok = executeVerifiedPaste(
		target,
		func(win.HWND) bool {
			polls++
			return polls <= 2
		},
		func(win.HWND) bool { return false },
		func() win.HWND { return other },
		func(context.Context) error { return nil },
		func() error { pasted = true; return nil },
	)
	if ok || pasted {
		t.Fatalf("expected abort when SetForegroundWindow fails to restore target")
	}

	// 3. Focus initially restored, then switches to another window while waiting for key release -> must abort!
	fg := target
	pasted = false
	ok = executeVerifiedPaste(
		target,
		func(h win.HWND) bool { return h == target },
		func(win.HWND) bool { return true },
		func() win.HWND { return fg },
		func(context.Context) error {
			fg = other // User Alt+Tabbed or clicked another window while releasing modifiers!
			return nil
		},
		func() error { pasted = true; return nil },
	)
	if ok || pasted {
		t.Fatalf("expected abort when foreground window changed during key-release wait")
	}

	// 4. Target remains valid and focused before & after key release -> sends Ctrl+V once.
	fg = target
	pasted = false
	ok = executeVerifiedPaste(
		target,
		func(h win.HWND) bool { return h == target },
		func(win.HWND) bool { return true },
		func() win.HWND { return fg },
		func(context.Context) error { return nil },
		func() error { pasted = true; return nil },
	)
	if !ok || !pasted {
		t.Fatalf("expected paste to succeed when target keeps focus")
	}
}

func TestCaptureToEditorSingleCompositesTranslucentAnnotations(t *testing.T) {
	base := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	for y := range 32 {
		for x := range 32 {
			base.SetNRGBA(x, y, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
		}
	}
	doc := annotate.NewDocument()
	doc.Add(&annotate.Item{
		Tool:        annotate.ToolGeometry,
		GeoShape:    annotate.ShapeRect,
		Filled:      true,
		Color:       annotate.Color{R: 255, G: 0, B: 0, A: 255},
		Opacity:     0.5,
		StrokeWidth: 2,
		Rect:        annotate.RectF{X: 4, Y: 4, W: 20, H: 20},
	})
	alreadyComposited := annotate.Composite(base, doc, annotate.RenderOptions{})
	singlePx := alreadyComposited.NRGBAAt(12, 12)

	// Normal rectangular capture: BaseImage != nil -> editor receives (BaseImage, Doc), compositing once.
	edBase, edDoc := resolveBaseAndDoc(alreadyComposited, base, doc)
	edOut := annotate.Composite(edBase, edDoc, annotate.RenderOptions{})
	if got := edOut.NRGBAAt(12, 12); got != singlePx {
		t.Fatalf("double-composite detected! got %+v, want single-composite %+v", got, singlePx)
	}

	// Effected/polygon capture where BaseImage == nil -> editor receives (Image, nil), also compositing once!
	edBase2, edDoc2 := resolveBaseAndDoc(alreadyComposited, nil, doc)
	edOut2 := annotate.Composite(edBase2, edDoc2, annotate.RenderOptions{})
	if got := edOut2.NRGBAAt(12, 12); got != singlePx {
		t.Fatalf("fallback double-composite detected! got %+v, want %+v", got, singlePx)
	}
}
