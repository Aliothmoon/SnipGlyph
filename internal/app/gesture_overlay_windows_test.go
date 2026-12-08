//go:build windows

package app

import (
	"image"
	"testing"

	"SnipGlyph/internal/capture"
)

func TestGestureHollowFrameZeroInteriorOverlap(t *testing.T) {
	vs := capture.Rect{Left: 0, Top: 0, Right: 2560, Bottom: 1600}
	r := capture.Rect{Left: 240, Top: 320, Right: 1040, Bottom: 860}
	lay := computeGestureFrameLayout(r, vs, 144, "800 × 540")

	// Convert ringHole and pillLocal back into physical screen coordinates.
	holeScreen := image.Rect(
		lay.winL+int(lay.ringHole.Left),
		lay.winT+int(lay.ringHole.Top),
		lay.winL+int(lay.ringHole.Right),
		lay.winT+int(lay.ringHole.Bottom),
	)
	selScreen := image.Rect(r.Left, r.Top, r.Right, r.Bottom)

	// 1. On normal selections, the hollow cutout must cover 100% of the captured rect r
	//    so ZERO border pixels exist inside r.
	if holeScreen != selScreen {
		t.Fatalf("expected hollow cutout %v to match selection %v identically", holeScreen, selScreen)
	}

	// 2. Pill badge must sit completely outside the captured rect r when space permits.
	pillScreen := image.Rect(
		lay.winL+int(lay.pillLocal.Left),
		lay.winT+int(lay.pillLocal.Top),
		lay.winL+int(lay.pillLocal.Right),
		lay.winT+int(lay.pillLocal.Bottom),
	)
	if !pillScreen.Intersect(selScreen).Empty() {
		t.Fatalf("expected pill badge %v to sit outside selection %v", pillScreen, selScreen)
	}

	// 3. Full-screen corner-to-corner drag must still cut out the entire interior.
	full := computeGestureFrameLayout(vs, vs, 144, "2560 × 1600")
	fullHoleW := int(full.ringHole.Right - full.ringHole.Left)
	fullHoleH := int(full.ringHole.Bottom - full.ringHole.Top)
	if fullHoleW != 2560-6 || fullHoleH != 1600-6 {
		t.Fatalf("unexpected full-screen hollow interior %dx%d (want 2554x1594 at 150%% DPI)", fullHoleW, fullHoleH)
	}

	// 4. Verify Win32 COLORREF BGR byte order for #0485F7.
	if got := gdiRGB(4, 133, 247); got != 0x00F78504 {
		t.Fatalf("gdiRGB(4,133,247) = %#x, want 0x00F78504", got)
	}
}
