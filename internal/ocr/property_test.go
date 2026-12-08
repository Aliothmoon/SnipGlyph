package ocr

import (
	"math/rand/v2"
	"testing"
)

// TestPropertyOCRFitBoundsAndMapping covers commit 2bf0161 ("pad images with a side of 49 pixels")
// and Counterexample #12 (extreme aspect ratio 10001x1 shrinking to height 0 caused edgeMean panic).
func TestPropertyOCRFitBoundsAndMapping(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261208, 3))

	// Property 1 (2bf0161): Every undersized dimension [1..60] x [1..60] (including exact 49!)
	// fits within [minSide, maxSide] and preserves every original pixel identically at the mapped offset.
	dims := [][2]int{
		{1, 1}, {1, 49}, {49, 1}, {49, 49}, {49, 50}, {50, 49}, {50, 50},
		{48, 49}, {49, 200}, {200, 49}, {10001, 1}, {1, 10001}, {10005, 3}, {3, 10005},
	}
	for i := 0; i < 80; i++ {
		dims = append(dims, [2]int{1 + rng.IntN(120), 1 + rng.IntN(120)})
	}

	for _, d := range dims {
		w, h := d[0], d[1]
		img := Image{Width: w, Height: h, Pix: make([]byte, w*h*4)}
		for j := range img.Pix {
			img.Pix[j] = byte((j*17 + 31) & 0xFF)
		}
		fitted, mapBack := fit(img)
		if fitted.Width < minSide || fitted.Height < minSide {
			t.Fatalf("fit(%dx%d) produced undersized %dx%d (< %d)", w, h, fitted.Width, fitted.Height, minSide)
		}
		if fitted.Width > maxSide || fitted.Height > maxSide {
			t.Fatalf("fit(%dx%d) produced oversized %dx%d (> %d)", w, h, fitted.Width, fitted.Height, maxSide)
		}
		if len(fitted.Pix) != fitted.Width*fitted.Height*4 {
			t.Fatalf("fit(%dx%d) pixel buffer length %d != %d", w, h, len(fitted.Pix), fitted.Width*fitted.Height*4)
		}
		// When not shrunk, original pixels must appear verbatim at (padX, padY) and mapBack must invert pad.
		if w <= maxSide && h <= maxSide {
			padX := max(0, minSide-w) / 2
			padY := max(0, minSide-h) / 2
			gotOrig := mapBack(Point{X: float32(padX), Y: float32(padY)})
			if gotOrig.X != 0 || gotOrig.Y != 0 {
				t.Fatalf("fit(%dx%d): mapBack(pad)=(%v,%v), want (0,0)", w, h, gotOrig.X, gotOrig.Y)
			}
			for y := 0; y < h; y++ {
				for x := 0; x < w; x++ {
					so := (y*w + x) * 4
					fo := ((y+padY)*fitted.Width + (x + padX)) * 4
					for c := 0; c < 4; c++ {
						if fitted.Pix[fo+c] != img.Pix[so+c] {
							t.Fatalf("fit(%dx%d) corrupted pixel (%d,%d) ch %d", w, h, x, y, c)
						}
					}
				}
			}
		}
	}
}
