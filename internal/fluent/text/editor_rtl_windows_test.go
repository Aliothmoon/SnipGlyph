//go:build windows

package text

import (
	"strings"
	"testing"
	"time"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

func TestEditorRTLMultilineLayoutAndCopyClean(t *testing.T) {
	dev, err := gfx.NewDeviceLazy(true)
	if err != nil {
		t.Fatalf("NewDeviceLazy: %v", err)
	}
	defer dev.Close()

	th := theme.Resolve(theme.DefaultSettings())
	ed := New(Config{
		Multiline:  true,
		ReadOnly:   true,
		Borderless: true,
		FontSize:   14,
	})
	defer ed.Close()

	const sample = "GGGGGG یک آزمایش است"
	ed.SetBounds(gfx.Rect{X: 0, Y: 0, W: 440, H: 120})
	ed.SetRTL(true)
	if !ed.RTL() {
		t.Fatal("expected RTL() == true")
	}
	ed.SetText(sample)

	tl := ed.ensureLayout(dev, th)
	if tl == nil {
		t.Fatal("ensureLayout returned nil")
	}
	m, err := tl.GetMetrics()
	if err != nil {
		t.Fatalf("GetMetrics: %v", err)
	}
	vp := ed.textViewport()
	if m.Left <= vp.W*0.25 {
		t.Fatalf("expected right-aligned RTL layout inside vp.W=%.1f, got Left=%.1f Width=%.1f", vp.W, m.Left, m.Width)
	}

	_, _, gHit, err := tl.HitTestTextPosition(0, false)
	if err != nil {
		t.Fatalf("HitTestTextPosition(0): %v", err)
	}
	_, _, faHit, err := tl.HitTestTextPosition(7, false)
	if err != nil {
		t.Fatalf("HitTestTextPosition(7): %v", err)
	}
	if gHit.Left <= faHit.Left {
		t.Fatalf("expected 'G' (Left=%.1f) to the right of Persian 'ی' (Left=%.1f)", gHit.Left, faHit.Left)
	}

	// Copy/Text must remain pristine without injected U+200F RLM characters.
	if got := ed.Text(); got != sample || strings.ContainsRune(got, '\u200F') {
		t.Fatalf("Text() = %q, want clean %q", got, sample)
	}
	ed.SelectAll()
	if got := ed.SelectedText(); got != sample {
		t.Fatalf("SelectedText() = %q, want %q", got, sample)
	}
}

func TestEditorRTLSingleLineVisibilityAndArrowKeys(t *testing.T) {
	dev, err := gfx.NewDeviceLazy(true)
	if err != nil {
		t.Fatalf("NewDeviceLazy: %v", err)
	}
	defer dev.Close()

	th := theme.Resolve(theme.DefaultSettings())
	ed := New(Config{
		Multiline: false,
		FontSize:  14,
		RTL:       true,
	})
	defer ed.Close()

	ed.SetBounds(gfx.Rect{X: 10, Y: 10, W: 220, H: 28})
	ed.SetText("GGGGGG یک آزمایش است")

	vp := ed.textViewport()
	tl := ed.ensureLayout(dev, th)
	if tl == nil {
		t.Fatal("ensureLayout returned nil")
	}
	m, err := tl.GetMetrics()
	if err != nil {
		t.Fatalf("GetMetrics: %v", err)
	}
	// Single-line RTL must NOT align to 100000 DIP off-screen.
	if m.Left+m.Width > vp.W+4 || m.Left+m.Width < vp.W-10 {
		t.Fatalf("single-line RTL text should anchor to vp.W=%.1f, got Left=%.1f Width=%.1f", vp.W, m.Left, m.Width)
	}

	// Overflowing single-line RTL text should scroll negatively when caret moves to the visual left end.
	longRTL := strings.Repeat("یک آزمایش طولانی برای بررسی اسکرول افقی ", 4)
	ed.SetText(longRTL)
	ed.keepCaretVisibleMode(dev, th, time.Now(), false)
	cx, _, _ := ed.caretOriginDIP(dev, th)
	if cx < vp.X-2 || cx > vp.Right()+2 {
		t.Fatalf("single-line RTL overflow caret X=%.1f outside viewport [%.1f, %.1f] (scrollX=%.1f)", cx, vp.X, vp.Right(), ed.scrollX)
	}

	// Arrow keys in RTL follow visual direction: Left moves logically forward, Right moves backward.
	ed.SetText("سلام دنیا")
	ed.Focus(nil, true, true)
	ed.caret, ed.anchor = 0, 0
	ed.HandleEvent(nil, host.Event{Kind: host.EventKeyDown, VK: vkLeft}, th)
	if ed.caret != 1 {
		t.Fatalf("RTL vkLeft from 0 moved caret to %d, want 1", ed.caret)
	}
	ed.HandleEvent(nil, host.Event{Kind: host.EventKeyDown, VK: vkRight}, th)
	if ed.caret != 0 {
		t.Fatalf("RTL vkRight from 1 moved caret to %d, want 0", ed.caret)
	}
}
