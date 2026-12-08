package capture

import (
	"image"
	"image/color"
	"math/rand/v2"
	"testing"
)

// referenceDropShadow runs the original unoptimized full-grid 3-pass box blur + composite
// so we can prove bit-exactness of our 4-way symmetric fast path.
func referenceDropShadow(src *image.NRGBA, blurRadius, cornerRadius int, col color.NRGBA) *image.NRGBA {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	pad := blurRadius * 2
	offY := max(2, blurRadius/3)
	dw, dh := sw+pad*2, sh+pad*2+offY
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))

	alpha := make([]uint8, dw*dh)
	for y := 0; y < sh; y++ {
		sRow := src.Pix[y*src.Stride:]
		aRow := alpha[(y+pad+offY)*dw+pad:]
		for x := 0; x < sw; x++ {
			aRow[x] = sRow[x*4+3]
		}
	}
	r := max(1, blurRadius/2)
	tmp := make([]uint8, dw*dh)
	colSums := make([]uint32, dw)
	boxBlurAlphaPass(alpha, tmp, colSums, dw, dh, r)
	boxBlurAlphaPass(alpha, tmp, colSums, dw, dh, r)
	boxBlurAlphaPass(alpha, tmp, colSums, dw, dh, r)

	ca := uint32(col.A)
	for y := 0; y < dh; y++ {
		aRow := alpha[y*dw : (y+1)*dw]
		dRow := dst.Pix[y*dst.Stride:]
		for x := 0; x < dw; x++ {
			av := uint32(aRow[x])
			if av == 0 {
				continue
			}
			t := av*ca + 128
			sa := byte((t + (t >> 8)) >> 8)
			if sa == 0 {
				continue
			}
			do := x * 4
			dRow[do], dRow[do+1], dRow[do+2], dRow[do+3] = col.R, col.G, col.B, sa
		}
	}
	for y := 0; y < sh; y++ {
		sRow := src.Pix[y*src.Stride : y*src.Stride+sw*4]
		dRow := dst.Pix[(y+pad)*dst.Stride+pad*4 : (y+pad)*dst.Stride+(pad+sw)*4]
		for x := 0; x < sw; x++ {
			o := x * 4
			sa := sRow[o+3]
			if sa == 255 {
				dRow[o], dRow[o+1], dRow[o+2], dRow[o+3] = sRow[o], sRow[o+1], sRow[o+2], 255
			} else if sa > 0 {
				blendOver(dRow[o:o+4], sRow[o:o+4])
			}
		}
	}
	return dst
}

// TestPropertyDropShadowBitExactAndHistoryCap covers:
//   - Bit-exactness (0 LSB difference!) of fast 4-way symmetric applyDropShadow vs full-grid reference
//   - Commit a21b0a3: History shot count & byte budget enforcement
func TestPropertyDropShadowBitExactAndHistoryCap(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261208, 12))

	cases := []struct {
		w, h, blur, cr int
		col            color.NRGBA
	}{
		{240, 180, 12, 0, color.NRGBA{0, 0, 0, 140}},
		{320, 240, 16, 12, color.NRGBA{10, 20, 30, 180}},
		{420, 300, 24, 16, color.NRGBA{0, 0, 0, 255}},
		{200, 200, 8, 20, color.NRGBA{40, 50, 60, 100}},
	}
	for idx, tc := range cases {
		src := makeSyntheticNRGBA(tc.w, tc.h)
		if tc.cr > 0 {
			applyRoundedMask(src, tc.cr)
		}
		got := applyDropShadow(src, tc.blur, tc.cr, tc.col)
		want := referenceDropShadow(src, tc.blur, tc.cr, tc.col)
		if got.Bounds() != want.Bounds() {
			t.Fatalf("case %d: bounds %v != %v", idx, got.Bounds(), want.Bounds())
		}
		for i := range got.Pix {
			if got.Pix[i] != want.Pix[i] {
				px := i / 4
				w := got.Bounds().Dx()
				t.Fatalf("case %d: pixel (%d,%d) ch %d mismatch: got=%d want=%d",
					idx, px%w, px/w, i%4, got.Pix[i], want.Pix[i])
			}
		}
	}

	// Commit a21b0a3: History cap never exceeds maxShots or maxBytes (when single shot fits).
	h := NewHistory(5, 5)
	h.SetByteLimit(100 * 100 * 4 * 3) // budget for 3 shots of 100x100
	for i := 0; i < 30; i++ {
		img := makeSyntheticNRGBA(100, 100)
		x := rng.IntN(100)
		y := rng.IntN(100)
		r := Rect{Left: x, Top: y, Right: x + 100, Bottom: y + 100}
		h.PushShot(r, img.Pix)
		if len(h.Shots()) > 5 {
			t.Fatalf("iter %d: shot count %d > 5", i, len(h.Shots()))
		}
		if h.ByteSize() > 100*100*4*3 {
			t.Fatalf("iter %d: ByteSize %d exceeded cap", i, h.ByteSize())
		}
	}
}
