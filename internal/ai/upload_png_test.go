package ai

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

// screenshotLike paints flat panels, hairlines and text-like runs, the mix a UI screenshot has.
func screenshotLike(w, h int, translucent bool) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	seed := uint32(7)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.NRGBA{243, 243, 243, 255}
			switch {
			case x < w/5:
				c = color.NRGBA{232, 236, 244, 255} // side rail
			case y%40 == 0:
				c = color.NRGBA{210, 210, 210, 255} // row divider
			case y%40 > 12 && y%40 < 26 && x%9 < 6:
				seed = seed*1664525 + 1013904223
				if seed>>29 != 0 {
					c = color.NRGBA{30, 30, 30, 255} // glyph strokes
				}
			}
			if translucent && x > w-40 {
				c.A = uint8(x % 256)
			}
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

func TestUploadPNGIsLosslessAndNoLarger(t *testing.T) {
	for _, translucent := range []bool{false, true} {
		img := screenshotLike(800, 480, translucent)
		got, err := encodeUploadPNG(img)
		if err != nil {
			t.Fatal(err)
		}
		dec, err := png.Decode(bytes.NewReader(got))
		if err != nil {
			t.Fatalf("decode upload PNG: %v", err)
		}
		if dec.Bounds() != img.Bounds() {
			t.Fatalf("bounds %v, want %v", dec.Bounds(), img.Bounds())
		}
		for y := 0; y < img.Bounds().Dy(); y++ {
			for x := 0; x < img.Bounds().Dx(); x++ {
				want := img.NRGBAAt(x, y)
				have := color.NRGBAModel.Convert(dec.At(x, y)).(color.NRGBA)
				if want.A == 0 {
					have.R, have.G, have.B, want.R, want.G, want.B = 0, 0, 0, 0, 0, 0 // invisible colour may be dropped
				}
				if have != want {
					t.Fatalf("translucent=%v: pixel (%d,%d) = %v, want %v", translucent, x, y, have, want)
				}
			}
		}
		var fast bytes.Buffer
		if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&fast, img); err != nil {
			t.Fatal(err)
		}
		if len(got) > fast.Len() {
			t.Fatalf("translucent=%v: upload PNG is %d bytes, more than the fast encoding's %d", translucent, len(got), fast.Len())
		}
		t.Logf("translucent=%v: %d bytes, fast encoding %d bytes", translucent, len(got), fast.Len())
	}
}
