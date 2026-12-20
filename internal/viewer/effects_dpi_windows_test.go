//go:build windows

package viewer

import (
	"fmt"
	"image"
	"os"
	"path/filepath"
	"testing"

	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/imgcodec"
	"SnipGlyph/internal/imgview"
)

// A picture drawn through Direct2D effects (an ICC profile, a channel view, an
// adjustment) covers the same screen area as one drawn straight, at any DPI:
// effects work in pixels, so at 150% they used to shrink it to two thirds.
func TestEffectsDrawThePictureAtItsSizeAtAnyDPI(t *testing.T) {
	requireUITests(t)
	const imgW, imgH = 100, 200
	const canvasPx = 400
	px := make([]byte, imgW*imgH*4)
	for i := 0; i < len(px); i += 4 {
		px[i], px[i+1], px[i+2], px[i+3] = 0, 0, 255, 255 // opaque red, BGRA
	}
	icc, _ := os.ReadFile(filepath.Join(os.Getenv("SystemRoot"), `System32\spool\drivers\color\sRGB Color Space Profile.icm`))

	cases := []struct {
		name string
		icc  []byte
		xf   imgview.Transform
	}{
		{name: "plain"},
		{name: "channel", xf: imgview.Transform{Channel: imgview.ChannelGrayscale}},
		{name: "adjust", xf: imgview.Transform{Adjust: imgview.AdjustParams{Exposure: 0.1}}},
	}
	if len(icc) > 0 {
		cases = append(cases, struct {
			name string
			icc  []byte
			xf   imgview.Transform
		}{name: "icc", icc: icc})
	} else {
		t.Log("no system sRGB profile; ICC case skipped")
	}

	for _, dpi := range []int{96, 144} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("%s@%d", tc.name, dpi), func(t *testing.T) {
				dec := &imgcodec.DecodedImage{Width: imgW, Height: imgH, Stride: imgW * 4, PremulBGRA: px}
				dec.Meta.ICCProfile = tc.icc
				var shot *image.RGBA
				var err error
				host.Do(func() {
					var win *host.Window
					win, err = host.NewWindow(host.WindowConfig{Title: "effects dpi", WidthDIP: 120, HeightDIP: 120})
					if err != nil {
						return
					}
					defer win.Close()
					surf := win.Surface()
					if err = surf.Resize(canvasPx, canvasPx, dpi); err != nil {
						return
					}
					var s imgview.ImageSurface
					defer s.Close()
					s.SetStatic(dec, nil)
					cam := imgview.NewCamera()
					cam.Zoom = 1
					shot, err = surf.Capture(gfx.Color{A: 1}, func(c *gfx.Canvas) {
						view := gfx.Rect{W: c.Width(), H: c.Height()}
						s.Draw(c, surf, view, &cam, tc.xf, imgview.RenderOptions{ColorManagement: true})
					})
				})
				if err != nil {
					t.Fatalf("render: %v", err)
				}
				// At 100% zoom the picture is centred, one screen pixel per image pixel.
				want := image.Rect(0, 0, imgW, imgH).Add(image.Pt((canvasPx-imgW)/2, (canvasPx-imgH)/2))
				got := litBounds(shot)
				for _, d := range [4]int{got.Min.X - want.Min.X, got.Min.Y - want.Min.Y, got.Max.X - want.Max.X, got.Max.Y - want.Max.Y} {
					if d < -1 || d > 1 {
						t.Fatalf("picture covers %v, want %v", got, want)
					}
				}
			})
		}
	}
}

// litBounds is the bounding box of the pixels brighter than the black backdrop.
func litBounds(img *image.RGBA) image.Rectangle {
	var r image.Rectangle
	for y := img.Rect.Min.Y; y < img.Rect.Max.Y; y++ {
		for x := img.Rect.Min.X; x < img.Rect.Max.X; x++ {
			o := img.PixOffset(x, y)
			if int(img.Pix[o])+int(img.Pix[o+1])+int(img.Pix[o+2]) > 96 {
				r = r.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	return r
}
