package annotate

import (
	"image"
	"math"
	"testing"
)

func TestInpaintRectRemovesRedBlemishOnSmoothGradient(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 120, 80))
	for y := 0; y < 80; y++ {
		for x := 0; x < 120; x++ {
			off := y*img.Stride + x*4
			img.Pix[off+0] = uint8(40 + x)
			img.Pix[off+1] = uint8(80 + y)
			img.Pix[off+2] = 180
			img.Pix[off+3] = 255
		}
	}
	for y := 32; y <= 48; y++ {
		for x := 50; x <= 66; x++ {
			off := y*img.Stride + x*4
			img.Pix[off+0], img.Pix[off+1], img.Pix[off+2], img.Pix[off+3] = 255, 0, 0, 255
		}
	}

	doc := NewDocument()
	doc.Add(&Item{
		Tool:       ToolMosaic,
		MosaicMode: MosaicInpaint,
		Rect:       RectF{X: 50, Y: 32, W: 17, H: 17},
	})
	out := Composite(img, doc, RenderOptions{})

	off := 40*out.Stride + 58*4
	r, g, b := int(out.Pix[off]), int(out.Pix[off+1]), int(out.Pix[off+2])
	if math.Abs(float64(r-98)) > 12 || math.Abs(float64(g-120)) > 12 || math.Abs(float64(b-180)) > 8 {
		t.Fatalf("inpainted center pixel (%d,%d,%d) diverged from expected ~(98,120,180)", r, g, b)
	}
}
