package annotate

import (
	"image"
	"image/color"
	"testing"
)

func makeInpaintBenchImg(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8((x * 255) / max(1, w)),
				G: uint8((y * 255) / max(1, h)),
				B: uint8(((x + y) * 127) / max(1, w+h)),
				A: 255,
			})
		}
	}
	return img
}

func BenchmarkInpaintRect_400x200(b *testing.B) {
	base := makeInpaintBenchImg(500, 300)
	work := image.NewNRGBA(base.Bounds())
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		copy(work.Pix, base.Pix)
		InpaintRect(work, 50, 50, 449, 249)
	}
}

func BenchmarkInpaintBrush_Sparse600x400(b *testing.B) {
	base := makeInpaintBenchImg(700, 500)
	work := image.NewNRGBA(base.Bounds())
	const mw, mh = 600, 400
	mask := make([]uint8, mw*mh)
	// Diagonal 18px-thick brush stroke across 600x400 bounding box (~5% mask density).
	for y := 0; y < mh; y++ {
		cx := (y * mw) / mh
		for dx := -9; dx <= 9; dx++ {
			x := cx + dx
			if x >= 0 && x < mw {
				mask[y*mw+x] = 1
			}
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		copy(work.Pix, base.Pix)
		InpaintMask(work, 50, 50, 50+mw-1, 50+mh-1, mask, mw)
	}
}
