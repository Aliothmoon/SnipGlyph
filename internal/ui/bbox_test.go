//go:build windows

package ui

import (
	"testing"

	"SnipGlyph/internal/gfx"
)

func TestParseCommaIntsAndBBoxMath(t *testing.T) {
	// English & full-width Chinese commas
	xy, err := ParseCommaInts("120， 345", "XY", 2)
	if err != nil || len(xy) != 2 || xy[0] != 120 || xy[1] != 345 {
		t.Fatalf("ParseCommaInts XY failed: got %v err=%v", xy, err)
	}
	xywh, err := ParseCommaInts("10, 20, 300, 400", "XYWH", 4)
	if err != nil || len(xywh) != 4 || xywh[2] != 300 || xywh[3] != 400 {
		t.Fatalf("ParseCommaInts XYWH failed: got %v err=%v", xywh, err)
	}
	if _, err := ParseCommaInts("", "XY", 2); err == nil {
		t.Fatal("expected error on empty input")
	}
	if _, err := ParseCommaInts("10, abc", "XY", 2); err == nil {
		t.Fatal("expected error on non-integer input")
	}
	if _, err := ParseCommaInts("10, 20, 30", "XYWH", 4); err == nil {
		t.Fatal("expected error on wrong arity")
	}

	// BBoxFromPoints matches image_bbox_tool.py Box.from_points
	box := BBoxFromPoints(BBoxPt{X: 300, Y: 250}, BBoxPt{X: 100, Y: 50})
	if box.X != 100 || box.Y != 50 || box.W != 200 || box.H != 200 {
		t.Fatalf("BBoxFromPoints mismatch: %+v", box)
	}

	// Viewport aspect-fit & pixel mapping parity with image_bbox_tool.py
	vp := computeBBoxViewport(gfx.Rect{X: 10, Y: 20, W: 800, H: 600}, 1600, 800)
	// scale = min(800/1600, 600/800) = 0.5 -> viewW=800, viewH=400, offsetX=10, offsetY=20+100=120
	if vp.scale != 0.5 || vp.viewW != 800 || vp.viewH != 400 || vp.offsetX != 10 || vp.offsetY != 120 {
		t.Fatalf("viewport mismatch: %+v", vp)
	}
	if _, ok := vp.viewToImage(15, 60); ok {
		t.Fatal("expected outside top letterbox to return ok=false")
	}
	pt, ok := vp.viewToImage(410, 320)
	if !ok || pt.X != 800 || pt.Y != 400 {
		t.Fatalf("viewToImage(410,320) = %+v ok=%v, want (800,400)", pt, ok)
	}
	clamped, ok := vp.clampViewToImage(5000, -20)
	if !ok || clamped.X != 1599 || clamped.Y != 0 {
		t.Fatalf("clampViewToImage = %+v ok=%v, want (1599,0)", clamped, ok)
	}
	vx, vy := vp.imagePointToView(BBoxPt{X: 0, Y: 0})
	if vx < 10.2 || vx > 10.3 || vy < 120.2 || vy > 120.3 {
		t.Fatalf("imagePointToView(0,0) = (%.2f, %.2f), want (10.25, 120.25)", vx, vy)
	}
	vr := vp.imageBoxToViewRect(BBox{X: 100, Y: 200, W: 400, H: 200})
	if vr.X != 60 || vr.Y != 220 || vr.W != 200 || vr.H != 100 {
		t.Fatalf("imageBoxToViewRect = %+v, want {60 220 200 100}", vr)
	}
}
