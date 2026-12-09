package capture

import (
	"image"
	"image/color"
	"testing"
)

func TestPackRegionsCompactAndComposite(t *testing.T) {
	// Two widely separated regions on a 1000x600 screen
	r1 := Rect{Left: 20, Top: 30, Right: 120, Bottom: 110}   // 100x80
	r2 := Rect{Left: 700, Top: 400, Right: 820, Bottom: 460} // 120x60

	packed, tw, th := PackRegionsCompact([]Rect{r1, r2}, 10)
	if len(packed) != 2 {
		t.Fatalf("expected 2 packed rects, got %d", len(packed))
	}
	if tw > 250 || th > 160 {
		t.Fatalf("expected compact bounding size, got %dx%d", tw, th)
	}
	if packed[0].Dx() != 100 || packed[0].Dy() != 80 || packed[1].Dx() != 120 || packed[1].Dy() != 60 {
		t.Fatalf("packed dimensions altered: %+v", packed)
	}
	// Verify no overlap
	if !packed[0].Intersect(packed[1]).Empty() {
		t.Fatalf("packed rects overlap: %+v vs %+v", packed[0], packed[1])
	}

	// Composite onto compact canvas
	src := image.NewNRGBA(image.Rect(0, 0, 900, 500))
	for y := r1.Top; y < r1.Bottom; y++ {
		for x := r1.Left; x < r1.Right; x++ {
			off := y*src.Stride + x*4
			src.Pix[off], src.Pix[off+1], src.Pix[off+2], src.Pix[off+3] = 200, 50, 50, 255
		}
	}
	for y := r2.Top; y < r2.Bottom; y++ {
		for x := r2.Left; x < r2.Right; x++ {
			off := y*src.Stride + x*4
			src.Pix[off], src.Pix[off+1], src.Pix[off+2], src.Pix[off+3] = 50, 200, 50, 255
		}
	}
	comp := CompositeCompactRegions(src, image.Point{}, []Rect{r1, r2}, 10, color.NRGBA{R: 255, G: 255, B: 255, A: 220})
	if comp == nil || comp.Bounds().Dx() != tw || comp.Bounds().Dy() != th {
		t.Fatalf("unexpected composite bounds: %v", comp)
	}
	// First pixel of packed[0] must be red (200,50,50)
	o0 := packed[0].Top*comp.Stride + packed[0].Left*4
	if comp.Pix[o0] != 200 || comp.Pix[o0+1] != 50 {
		t.Fatalf("packed[0] pixel mismatch: got (%d,%d,%d)", comp.Pix[o0], comp.Pix[o0+1], comp.Pix[o0+2])
	}
	// First pixel of packed[1] must be green (50,200,50)
	o1 := packed[1].Top*comp.Stride + packed[1].Left*4
	if comp.Pix[o1] != 50 || comp.Pix[o1+1] != 200 {
		t.Fatalf("packed[1] pixel mismatch: got (%d,%d,%d)", comp.Pix[o1], comp.Pix[o1+1], comp.Pix[o1+2])
	}
}

func TestIsSafeHTTPURLStrictValidation(t *testing.T) {
	good := []string{
		"https://example.com/docs?q=1",
		"http://localhost:8080/test",
		"  HTTPS://GitHub.com/Aliothmoon/SnipGlyph  ",
	}
	for _, u := range good {
		if !IsSafeHTTPURL(u) {
			t.Fatalf("expected safe URL %q to be accepted", u)
		}
	}
	bad := []string{
		"",
		"javascript:alert(1)",
		"file:///C:/Windows/System32/cmd.exe",
		"ms-msdt:/id PCWDiagnostic",
		"ftp://example.com/file",
		"https://",
		"not a url",
	}
	for _, u := range bad {
		if IsSafeHTTPURL(u) {
			t.Fatalf("expected unsafe URL %q to be rejected", u)
		}
	}
}
