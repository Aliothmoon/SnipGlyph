//go:build windows

package stitch

import (
	"testing"

	"SnipGlyph/internal/gfx"
)

func TestCoordMapRoundTrips(t *testing.T) {
	// A 1600 × 800 canvas previewed at half size from (10, 120).
	m := coordMap{rect: gfx.Rect{X: 10, Y: 120, W: 800, H: 400}, scale: 0.5, w: 1600, h: 800}
	if _, ok := m.toPx(15, 60); ok {
		t.Fatal("a point above the canvas mapped to a pixel")
	}
	if p, ok := m.toPx(410, 320); !ok || p != (BBoxPt{X: 800, Y: 400}) {
		t.Fatalf("toPx(410, 320) = %+v %v, want (800, 400)", p, ok)
	}
	if p, ok := m.clampPx(5000, -20); !ok || p != (BBoxPt{X: 1599, Y: 0}) {
		t.Fatalf("clampPx(5000, -20) = %+v %v, want (1599, 0)", p, ok)
	}
	if x, y := m.ptToView(BBoxPt{}); x != 10.25 || y != 120.25 {
		t.Fatalf("ptToView(0, 0) = (%v, %v), want (10.25, 120.25)", x, y)
	}
	if r := m.boxToView(BBox{X: 100, Y: 200, W: 400, H: 200}); r != (gfx.Rect{X: 60, Y: 220, W: 200, H: 100}) {
		t.Fatalf("boxToView = %+v, want {60 220 200 100}", r)
	}
}
