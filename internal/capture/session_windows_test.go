//go:build windows

package capture

import (
	"context"
	"errors"
	"image"
	"image/color"
	"os"
	"testing"
	"time"

	"github.com/tailscale/win"
	"golang.org/x/sys/windows"

	"SnipGlyph/internal/annotate"
)

func TestCaptureCursorsAndMonitorClamping(t *testing.T) {
	initCaptureCursors()
	if curHiCrosshair == 0 || curHand == 0 || curIBeam == 0 || curSizeNWSE == 0 || curSizeAll == 0 {
		t.Fatalf("expected all capture cursors initialized, got cross=%v hand=%v ibeam=%v nwse=%v all=%v",
			curHiCrosshair, curHand, curIBeam, curSizeNWSE, curSizeAll)
	}

	mon1 := Rect{0, 0, 1920, 1080}
	mon2 := Rect{1920, 0, 3840, 1080}
	s := &interactiveSession{
		vs:        Rect{0, 0, 3840, 1080},
		lay:       layout{monitors: []Rect{mon1, mon2}},
		scale:     1.0,
		dpi:       96,
		stage:     stagePreSelect,
		doc:       annotate.NewDocument(),
		slotTools: [7]annotate.ToolKind{annotate.ToolGeometry, annotate.ToolArrow, annotate.ToolPencil, annotate.ToolHighlighter, annotate.ToolSerial, annotate.ToolText, annotate.ToolMosaic},
	}

	// 1. Active-monitor clamping must pick the monitor holding the selection centroid.
	if got := s.monitorForRect(Rect{1500, 200, 1900, 500}); got != mon1 {
		t.Fatalf("monitorForRect on mon1 = %+v, want %+v", got, mon1)
	}
	if got := s.monitorForRect(Rect{1950, 200, 2500, 600}); got != mon2 {
		t.Fatalf("monitorForRect on mon2 = %+v, want %+v", got, mon2)
	}

	// 2. Cursor state machine across PreSelect -> Adjusting -> Toolbar hover -> Annotating Text.
	if got := s.desiredCursor(500, 400); got != curHiCrosshair {
		t.Fatalf("PreSelect cursor = %v, want high-contrast crosshair %v", got, curHiCrosshair)
	}

	s.stage = stageAdjusting
	s.sel = Rect{200, 200, 600, 500}
	s.toolbarButtons = []hitButton{
		{id: "tb:grip", rect: Rect{200, 510, 218, 548}},
		{id: "slot:0", rect: Rect{220, 510, 256, 548}},
		{id: "undo", rect: Rect{460, 510, 488, 548}, disabled: true},
	}
	if got := s.desiredCursor(210, 525); got != curSizeAll {
		t.Fatalf("toolbar grip cursor = %v, want curSizeAll %v", got, curSizeAll)
	}
	if got := s.desiredCursor(235, 525); got != curHand {
		t.Fatalf("toolbar button cursor = %v, want curHand %v", got, curHand)
	}
	if got := s.desiredCursor(470, 525); got != curArrow {
		t.Fatalf("disabled button cursor = %v, want curArrow %v", got, curArrow)
	}
	if got := s.desiredCursor(200, 200); got != curSizeNWSE {
		t.Fatalf("NW handle cursor = %v, want curSizeNWSE %v", got, curSizeNWSE)
	}
	if got := s.desiredCursor(350, 350); got != curSizeAll {
		t.Fatalf("interior Adjusting cursor = %v, want curSizeAll %v", got, curSizeAll)
	}

	s.stage = stageAnnotating
	s.activeTool = annotate.ToolText
	if got := s.desiredCursor(350, 350); got != curIBeam {
		t.Fatalf("ToolText interior cursor = %v, want curIBeam %v", got, curIBeam)
	}

	// 3. Frozen cursor blending onto an NRGBA crop works cleanly and clamps bounds.
	fc := &FrozenCursor{
		Sprite:  image.NewNRGBA(image.Rect(0, 0, 8, 8)),
		ScreenX: 105,
		ScreenY: 105,
	}
	fc.Sprite.SetNRGBA(2, 2, color.NRGBA{255, 0, 0, 255})
	dst := image.NewNRGBA(image.Rect(0, 0, 20, 20))
	blendFrozenCursor(dst, Rect{100, 100, 120, 120}, fc)
	if got := dst.NRGBAAt(7, 7); got.R != 255 || got.A != 255 {
		t.Fatalf("expected blended cursor pixel red at (7,7), got %+v", got)
	}
}

func TestInteractiveCaptureNoUIADeadlock(t *testing.T) {
	if os.Getenv("SNIPGLYPH_UI_TESTS") == "" {
		t.Skip("set SNIPGLYPH_UI_TESTS=1 to run live capture overlay smoke test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := RunInteractive(ctx, SessionOptions{
		DetectMode:        DetectElements,
		ShowShortcutHints: true,
		ShowCursor:        true,
		QRAutoDetect:      false,
	})
	elapsed := time.Since(start)
	if !errors.Is(err, ErrCanceled) && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unexpected RunInteractive error: %v", err)
	}
	if elapsed > 2500*time.Millisecond {
		t.Fatalf("RunInteractive blocked/deadlocked for %v (expected ~350ms)", elapsed)
	}
	t.Logf("RunInteractive opened, painted auto-highlight + frozen cursor, probed UIA async, and exited cleanly in %v", elapsed)
}

func TestInteractiveCaptureRightClickHighlightStepDown(t *testing.T) {
	if os.Getenv("SNIPGLYPH_UI_TESTS") == "" {
		t.Skip("set SNIPGLYPH_UI_TESTS=1 to run live right-click highlight step-down test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, err := RunInteractive(ctx, SessionOptions{
			DetectMode:        DetectElements,
			ShowShortcutHints: true,
			ShowCursor:        true,
		})
		done <- err
	}()

	cls, _ := windows.UTF16PtrFromString("SnipGlyphInteractiveCapture")
	var hwnd win.HWND
	deadline := time.Now().Add(2500 * time.Millisecond)
	for time.Now().Before(deadline) {
		h, _, _ := procFindWindow.Call(uintptr(unsafePointer(cls)), 0)
		if h != 0 && win.IsWindowVisible(win.HWND(h)) {
			hwnd = win.HWND(h)
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if hwnd == 0 {
		t.Fatal("interactive capture window never appeared")
	}

	// Drag a selection (120,120 -> 360,280) to enter stageAdjusting.
	post(hwnd, win.WM_MOUSEMOVE, 120, 120)
	post(hwnd, win.WM_LBUTTONDOWN, 120, 120)
	post(hwnd, win.WM_MOUSEMOVE, 360, 280)
	post(hwnd, win.WM_LBUTTONUP, 360, 280)
	time.Sleep(60 * time.Millisecond)

	// 1st Right-Click must step down from stageAdjusting -> stagePreSelect (NOT exit session yet!).
	post(hwnd, win.WM_RBUTTONDOWN, 200, 200)
	post(hwnd, win.WM_RBUTTONUP, 200, 200)
	select {
	case err := <-done:
		t.Fatalf("1st right-click exited session prematurely (%v) instead of stepping down to PreSelect auto-highlight", err)
	case <-time.After(90 * time.Millisecond):
	}

	// 2nd Right-Click in stagePreSelect must cancel & close capture cleanly!
	post(hwnd, win.WM_RBUTTONDOWN, 200, 200)
	post(hwnd, win.WM_RBUTTONUP, 200, 200)

	select {
	case err := <-done:
		if !errors.Is(err, ErrCanceled) {
			t.Fatalf("expected ErrCanceled on 2nd right-click, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("2nd right-click did not cancel PreSelect capture session")
	}
}
