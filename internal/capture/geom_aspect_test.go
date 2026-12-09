package capture

import (
	"math"
	"testing"
)

func TestSnapStandardAspect(t *testing.T) {
	cases := []struct {
		w, h      int
		wantLabel string
	}{
		{400, 390, "1:1"},
		{600, 405, "3:2"},
		{800, 610, "4:3"},
		{1280, 730, "16:9"},
		{450, 790, "9:16"},
	}
	for _, tc := range cases {
		ratio, lbl := SnapStandardAspect(tc.w, tc.h)
		if lbl != tc.wantLabel || ratio <= 0 {
			t.Errorf("SnapStandardAspect(%d,%d) = (%v,%q), want %q", tc.w, tc.h, ratio, lbl, tc.wantLabel)
		}
	}

	bounds := Rect{Left: 0, Top: 0, Right: 1920, Bottom: 1080}
	r := SnapRectToAspect(Rect{Left: 100, Top: 100, Right: 900, Bottom: 500}, 16.0/9.0, bounds)
	gotRatio := float64(r.Dx()) / float64(r.Dy())
	if math.Abs(gotRatio-16.0/9.0) > 0.02 {
		t.Fatalf("SnapRectToAspect ratio = %.4f, want ~1.7778 (rect=%+v)", gotRatio, r)
	}
}
