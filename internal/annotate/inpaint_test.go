package annotate

import (
	"image"
	"image/color"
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

// Smart fill touches only the box: not the column and row just past it, and for a rounded or
// rotated box not the corners of its bounding rectangle.
func TestInpaintMosaicKeepsPixelsOutsideTheShape(t *testing.T) {
	newImg := func() *image.NRGBA {
		img := image.NewNRGBA(image.Rect(0, 0, 60, 60))
		for y := 0; y < 60; y++ {
			for x := 0; x < 60; x++ {
				img.SetNRGBA(x, y, color.NRGBA{uint8(x * 4), uint8(y * 4), 90, 255})
			}
		}
		for y := 20; y < 40; y++ {
			for x := 20; x < 40; x++ {
				img.SetNRGBA(x, y, color.NRGBA{255, 0, 0, 255}) // the content to remove
			}
		}
		return img
	}
	box := RectF{X: 20, Y: 20, W: 20, H: 20}

	img, orig := newImg(), newImg()
	applyMosaicRect(img, img, box, 0, 0, MosaicInpaint, 0, Color{})
	for i := 0; i < 60; i++ {
		for _, p := range [][2]int{{40, i}, {i, 40}, {19, i}, {i, 19}} {
			if img.NRGBAAt(p[0], p[1]) != orig.NRGBAAt(p[0], p[1]) {
				t.Fatalf("pixel (%d,%d) outside the box changed", p[0], p[1])
			}
		}
	}
	if c := img.NRGBAAt(30, 30); c.R == 255 && c.G == 0 {
		t.Fatal("the box was not filled")
	}

	img = newImg()
	applyMosaicRect(img, img, box, 8, 0, MosaicInpaint, 0, Color{})
	if img.NRGBAAt(20, 20) != orig.NRGBAAt(20, 20) {
		t.Error("rounded box: the cut-off corner pixel changed")
	}
	if c := img.NRGBAAt(30, 30); c.R == 255 && c.G == 0 {
		t.Error("rounded box: the inside was not filled")
	}

	img = newImg()
	applyMosaicRect(img, img, box, 0, 45, MosaicInpaint, 0, Color{})
	if img.NRGBAAt(20, 20) != orig.NRGBAAt(20, 20) {
		t.Error("rotated box: a corner of the bounding rectangle outside the shape changed")
	}
}
