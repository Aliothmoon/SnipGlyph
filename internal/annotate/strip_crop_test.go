package annotate

import (
	"image"
	"image/color"
	"testing"
)

func TestStripCropHorizontalAndVertical(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 40, 60))
	for y := 0; y < 60; y++ {
		c := color.NRGBA{R: 220, A: 255}
		if y >= 20 && y < 40 {
			c = color.NRGBA{G: 220, A: 255}
		} else if y >= 40 {
			c = color.NRGBA{B: 220, A: 255}
		}
		for x := 0; x < 40; x++ {
			src.SetNRGBA(x, y, c)
		}
	}
	out := StripCropNRGBA(src, false, 20, 40)
	if out == nil || out.Bounds().Dx() != 40 || out.Bounds().Dy() != 40 {
		t.Fatalf("horizontal strip crop bounds = %v, want 40x40", out)
	}
	if out.NRGBAAt(10, 19).R != 220 || out.NRGBAAt(10, 20).B != 220 {
		t.Fatalf("seam mismatch: y=19 %+v, y=20 %+v", out.NRGBAAt(10, 19), out.NRGBAAt(10, 20))
	}

	vsrc := image.NewNRGBA(image.Rect(0, 0, 30, 20))
	for y := 0; y < 20; y++ {
		for x := 0; x < 30; x++ {
			if x < 10 {
				vsrc.SetNRGBA(x, y, color.NRGBA{R: 200, A: 255})
			} else if x < 20 {
				vsrc.SetNRGBA(x, y, color.NRGBA{G: 200, A: 255})
			} else {
				vsrc.SetNRGBA(x, y, color.NRGBA{B: 200, A: 255})
			}
		}
	}
	vout := StripCropNRGBA(vsrc, true, 10, 20)
	if vout == nil || vout.Bounds().Dx() != 20 || vout.Bounds().Dy() != 20 {
		t.Fatalf("vertical strip crop bounds = %v, want 20x20", vout)
	}
	if vout.NRGBAAt(9, 5).R != 200 || vout.NRGBAAt(10, 5).B != 200 {
		t.Fatalf("vertical seam mismatch: x=9 %+v, x=10 %+v", vout.NRGBAAt(9, 5), vout.NRGBAAt(10, 5))
	}

	d := NewDocument()
	top := d.Add(&Item{Tool: ToolSerial, Start: Pt{X: 15, Y: 10}, SerialSize: 8})
	_ = d.Add(&Item{Tool: ToolSerial, Start: Pt{X: 15, Y: 30}, SerialSize: 8})
	bot := d.Add(&Item{Tool: ToolSerial, Start: Pt{X: 15, Y: 50}, SerialSize: 8})
	d.ApplyStripCrop(false, 20, 40)
	if len(d.Items) != 2 {
		t.Fatalf("expected 2 items after strip crop, got %d", len(d.Items))
	}
	if d.Items[0].ID != top.ID || d.Items[0].Start.Y != 10 {
		t.Fatalf("top item shifted unexpectedly: %+v", d.Items[0])
	}
	if d.Items[1].ID != bot.ID || d.Items[1].Start.Y != 30 {
		t.Fatalf("bottom item should shift from Y=50 to Y=30, got %+v", d.Items[1])
	}
}
