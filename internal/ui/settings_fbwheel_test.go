//go:build windows

package ui

import (
	"testing"

	"SnipGlyph/internal/floatball"
)

// The floating ball's two wheel previews fit the width they are given, the gap between them
// shrinking with them.
func TestFbWheelEditorFits(t *testing.T) {
	e := &fbWheelEditor{buttons: floatball.DefaultButtons()}
	for _, w := range []float32{380, 460, 540, 640, 900} {
		sc := e.scaleFor(w)
		r1, r2 := e.radii(sc)
		c1, c2 := e.wheelXs(0, sc)
		if gap := (c2 - r2) - (c1 + r1); abs32(gap-fbeGap*sc) > 0.01 {
			t.Errorf("width %v: gap %v between the wheels, want %v at scale %v", w, gap, fbeGap*sc, sc)
		}
		if right := c2 + r2; sc > 0.6 && right > w-fbePad+0.5 {
			t.Errorf("width %v: the More wheel reaches %v, past %v (scale %v)", w, right, w-fbePad, sc)
		}
	}
}
