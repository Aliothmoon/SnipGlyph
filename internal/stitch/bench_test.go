package stitch

import (
	"image"
	"testing"
)

func makeStitchTile(w, h, seed int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		row := img.Pix[y*img.Stride:]
		for x := 0; x < w; x++ {
			o := x * 4
			if x < 16 || x >= w-16 || y < 16 || y >= h-16 {
				row[o], row[o+1], row[o+2], row[o+3] = 248, 250, 252, 255
			} else {
				row[o] = byte((x + seed*17) & 0xFF)
				row[o+1] = byte((y + seed*31) & 0xFF)
				row[o+2] = byte(((x ^ y) + seed*13) & 0xFF)
				row[o+3] = 255
			}
		}
	}
	return img
}

func BenchmarkStitchRenderVertical(b *testing.B) {
	doc := NewDocument()
	doc.SetUniformGap(12, true)
	doc.Margin = Margin{Uniform: true, Top: 16}
	for i := 0; i < 4; i++ {
		doc.AddImage(makeStitchTile(1280, 720, i), "", "")
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img, err := doc.Render()
		if err != nil || img == nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkStitchRenderScaled(b *testing.B) {
	doc := NewDocument()
	doc.FixedWidth = 960
	doc.SetUniformGap(8, true)
	for i := 0; i < 4; i++ {
		doc.AddImage(makeStitchTile(1280, 720, i), "", "")
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img, err := doc.Render()
		if err != nil || img == nil {
			b.Fatal(err)
		}
	}
}
