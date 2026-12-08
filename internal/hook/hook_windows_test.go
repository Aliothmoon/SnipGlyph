//go:build windows

package hook

import (
	"testing"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/input"
)

func TestWinKeyboardFilterSuppressesAutoRepeatAndStartMenu(t *testing.T) {
	winDownFast.Store(false)
	winMenuSuppressed.Store(false)
	t.Cleanup(func() {
		winDownFast.Store(false)
		winMenuSuppressed.Store(false)
	})

	maskCalls := 0
	maskFn := func() { maskCalls++ }

	// 1. Solo Win tap without any mouse gesture must NOT be masked or swallowed.
	if handleWinKeyboardEvent(wmKeyDownHK, vkLWinHK, 0, maskFn) {
		t.Fatalf("initial VK_LWIN down should not be swallowed")
	}
	if !winDownFast.Load() {
		t.Fatalf("expected winDownFast=true while VK_LWIN is held")
	}
	if handleWinKeyboardEvent(wmKeyUpHK, vkLWinHK, 0, maskFn) {
		t.Fatalf("solo VK_LWIN up should never be swallowed")
	}
	if maskCalls != 0 {
		t.Fatalf("solo Win tap must not inject mask key, got %d calls", maskCalls)
	}
	if winDownFast.Load() {
		t.Fatalf("expected winDownFast=false after VK_LWIN release")
	}

	// 2. Win + long full-screen mouse drag (>500ms causing keyboard auto-repeats).
	if handleWinKeyboardEvent(wmKeyDownHK, vkLWinHK, 0, maskFn) {
		t.Fatalf("initial VK_LWIN down before drag should not be swallowed")
	}
	// Simulate gesture start arming Start Menu suppression.
	winMenuSuppressed.Store(true)

	// Synthetic mask keystrokes tagged with input.MaskExtraInfo must always pass straight through.
	if handleWinKeyboardEvent(wmKeyDownHK, vkLWinHK, input.MaskExtraInfo, maskFn) {
		t.Fatalf("synthetic mask event must not be swallowed")
	}

	// Hardware auto-repeated VK_LWIN keydowns during drag MUST be swallowed so win32k never re-arms Start.
	for i := 0; i < 5; i++ {
		if !handleWinKeyboardEvent(wmKeyDownHK, vkLWinHK, 0, maskFn) {
			t.Fatalf("auto-repeat #%d of VK_LWIN during gesture must be swallowed", i)
		}
	}

	// Releasing VK_LWIN after drag must fire maskFn synchronously and let VK_LWIN key-up pass through.
	if handleWinKeyboardEvent(wmKeyUpHK, vkLWinHK, 0, maskFn) {
		t.Fatalf("VK_LWIN key-up must NEVER be swallowed (would stick Win modifier)")
	}
	if maskCalls != 1 {
		t.Fatalf("expected maskFn called once right before VK_LWIN key-up, got %d", maskCalls)
	}
	if winMenuSuppressed.Load() || winDownFast.Load() {
		t.Fatalf("expected Win tracking flags cleared after VK_LWIN release")
	}
}

func TestGlobalManagerCaptureBusyBlocksReentrancy(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Enabled = true
	gm := &GlobalManager{cfg: cfg}

	winDownFast.Store(true)
	defer func() {
		winDownFast.Store(false)
		winMenuSuppressed.Store(false)
	}()

	gm.SetCaptureBusy(true)
	if gm.processEvent(wmLBtnDnHK, &msllHK{Pt: pt32{X: 100, Y: 100}}) {
		t.Fatalf("processEvent must not start gesture drag while interactive capture is busy")
	}

	// Verify active drag cancels cleanly if interactive capture activates mid-drag.
	var lastActive = true
	gm.SetDragPreview(func(_ capture.Rect, active bool) {
		lastActive = active
	})
	gm.SetCaptureBusy(false)
	gm.dragging = true
	gm.dragShown = true
	activeDraggingFast.Store(true)
	gm.SetCaptureBusy(true)
	if gm.dragging || activeDraggingFast.Load() {
		t.Fatalf("SetCaptureBusy(true) must cancel any in-flight gesture drag")
	}
	_ = lastActive
}
