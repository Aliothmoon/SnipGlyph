package pin

import (
	"image"
	"testing"
)

func TestAlignPinRectsAllModes(t *testing.T) {
	rects := []image.Rectangle{
		image.Rect(100, 50, 200, 150),  // 100x100
		image.Rect(260, 120, 320, 200), // 60x80
		image.Rect(500, 20, 600, 140),  // 100x120
	}

	left := AlignPinRects(rects, AlignLeft)
	for i, p := range left {
		if p.X != 100 || p.Y != rects[i].Min.Y {
			t.Fatalf("AlignLeft[%d] = %v, want X=100 Y=%d", i, p, rects[i].Min.Y)
		}
	}

	right := AlignPinRects(rects, AlignRight)
	for i, p := range right {
		if p.X+rects[i].Dx() != 600 {
			t.Fatalf("AlignRight[%d] right edge = %d, want 600", i, p.X+rects[i].Dx())
		}
	}

	cx := AlignPinRects(rects, AlignCenterX)
	for i, p := range cx {
		if mid := p.X + rects[i].Dx()/2; mid != 350 {
			t.Fatalf("AlignCenterX[%d] mid=%d, want 350", i, mid)
		}
	}

	top := AlignPinRects(rects, AlignTop)
	bot := AlignPinRects(rects, AlignBottom)
	for i := range rects {
		if top[i].Y != 20 {
			t.Fatalf("AlignTop[%d] Y=%d, want 20", i, top[i].Y)
		}
		if bot[i].Y+rects[i].Dy() != 200 {
			t.Fatalf("AlignBottom[%d] bottom=%d, want 200", i, bot[i].Y+rects[i].Dy())
		}
	}

	dh := AlignPinRects(rects, DistributeH)
	if dh[0].X != 100 || dh[1].X != 320 || dh[2].X != 500 {
		t.Fatalf("DistributeH got X=[%d,%d,%d], want [100,320,500]", dh[0].X, dh[1].X, dh[2].X)
	}

	dv := AlignPinRects(rects, DistributeV)
	if dv[2].Y != 20 || dv[1].Y != 120 || dv[0].Y != 80 {
		t.Fatalf("DistributeV got Y=[%d,%d,%d], want [80,120,20]", dv[0].Y, dv[1].Y, dv[2].Y)
	}
}
