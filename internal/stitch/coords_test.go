package stitch

import "testing"

func TestParseCommaIntsAndBBoxFromPoints(t *testing.T) {
	// English and full-width commas both separate.
	xy, err := ParseCommaInts("120， 345", "XY", 2)
	if err != nil || len(xy) != 2 || xy[0] != 120 || xy[1] != 345 {
		t.Fatalf("ParseCommaInts XY: got %v err=%v", xy, err)
	}
	xywh, err := ParseCommaInts("10, 20, 300, 400", "XYWH", 4)
	if err != nil || len(xywh) != 4 || xywh[2] != 300 || xywh[3] != 400 {
		t.Fatalf("ParseCommaInts XYWH: got %v err=%v", xywh, err)
	}
	for _, bad := range []struct {
		raw string
		n   int
	}{{"", 2}, {"10, abc", 2}, {"10, 20, 30", 4}, {"10,,20", 2}} {
		if _, err := ParseCommaInts(bad.raw, "X", bad.n); err == nil {
			t.Fatalf("ParseCommaInts(%q, %d) accepted bad input", bad.raw, bad.n)
		}
	}
	box := BBoxFromPoints(BBoxPt{X: 300, Y: 250}, BBoxPt{X: 100, Y: 50})
	if box != (BBox{X: 100, Y: 50, W: 200, H: 200}) {
		t.Fatalf("BBoxFromPoints: %+v", box)
	}
}
