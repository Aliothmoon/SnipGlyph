package imgio

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"slices"
	"testing"
	"time"

	"golang.org/x/image/bmp"
	"golang.org/x/image/tiff"
)

func testImage(w, h int, alpha func(x, y int) uint8) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, color.NRGBA{uint8(x), uint8(y), uint8(x * y), alpha(x, y)})
		}
	}
	return img
}

func opaque(int, int) uint8 { return 255 }

func TestPNGKeepsEveryPixel(t *testing.T) {
	for name, alpha := range map[string]func(x, y int) uint8{
		"opaque":      opaque,
		"translucent": func(x, _ int) uint8 { return uint8(x) },
	} {
		whole := testImage(300, 200, alpha)
		for _, img := range []*image.NRGBA{whole, whole.SubImage(image.Rect(10, 20, 210, 120)).(*image.NRGBA)} {
			data, err := EncodePNG(img, Fast)
			if err != nil {
				t.Fatal(err)
			}
			w, h := img.Rect.Dx(), img.Rect.Dy()
			if gw, gh := Size(data); gw != w || gh != h {
				t.Fatalf("%s: Size = %dx%d, want %dx%d", name, gw, gh, w, h)
			}
			got, err := Decode(data)
			if err != nil {
				t.Fatal(err)
			}
			if got.Rect != image.Rect(0, 0, w, h) || !bytes.Equal(got.Pix, Pixels(img)) {
				t.Fatalf("%s: decoded pixels of %v differ", name, img.Rect)
			}
			std, err := png.Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			at := color.NRGBAModel.Convert(std.At(7, 5))
			if want := img.NRGBAAt(img.Rect.Min.X+7, img.Rect.Min.Y+5); at != want {
				t.Fatalf("%s: image/png reads %v, want %v", name, at, want)
			}
		}
	}
}

func TestOtherFormatsDecodeElsewhere(t *testing.T) {
	img := testImage(64, 48, func(x, _ int) uint8 {
		if x < 8 {
			return 0
		}
		return 255
	})
	jpg, err := EncodeJPEG(img, 95)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := jpeg.Decode(bytes.NewReader(jpg))
	if err != nil {
		t.Fatal(err)
	}
	if r, g, b, _ := dec.At(2, 2).RGBA(); min(r, g, b)>>8 < 245 {
		t.Fatalf("transparent pixels became %d,%d,%d, want white", r>>8, g>>8, b>>8)
	}

	img = testImage(64, 48, opaque)
	for name, encode := range map[string]func(*image.NRGBA) ([]byte, error){"bmp": EncodeBMP, "tiff": EncodeTIFF} {
		data, err := encode(img)
		if err != nil {
			t.Fatal(err)
		}
		var dec image.Image
		if name == "bmp" {
			dec, err = bmp.Decode(bytes.NewReader(data))
		} else {
			dec, err = tiff.Decode(bytes.NewReader(data))
		}
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got, want := color.NRGBAModel.Convert(dec.At(40, 30)), img.NRGBAAt(40, 30); got != want {
			t.Fatalf("%s: pixel is %v, want %v", name, got, want)
		}
	}
}

func TestScaleKeepsFlatAreas(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 90, 60))
	for i := range img.Pix {
		img.Pix[i] = []uint8{200, 100, 50, 255}[i%4]
	}
	for _, f := range []Filter{CatmullRom, Bilinear} {
		got, err := Scale(img.SubImage(image.Rect(10, 10, 70, 50)).(*image.NRGBA), 33, 22, f)
		if err != nil {
			t.Fatal(err)
		}
		if got.Rect != image.Rect(0, 0, 33, 22) || got.NRGBAAt(16, 11) != (color.NRGBA{200, 100, 50, 255}) {
			t.Fatalf("filter %d: %v %v", f, got.Rect, got.NRGBAAt(16, 11))
		}
	}
	if _, err := Scale(img, 0, 10, Bilinear); err == nil {
		t.Fatal("scaled to an empty image")
	}
}

func TestRowWriter(t *testing.T) {
	img := testImage(120, 100, opaque)
	for _, isJPEG := range []bool{false, true} {
		var file bytes.Buffer
		setting := Fast
		if isJPEG {
			setting = 95
		}
		w, err := NewRowWriter(&file, isJPEG, 120, 100, setting)
		if err != nil {
			t.Fatal(err)
		}
		for band := range slices.Chunk(img.Pix, 120*4*32) {
			if _, err := w.Write(band); err != nil {
				t.Fatal(err)
			}
		}
		w.Close()
		got, err := Decode(file.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		if got.Rect != img.Rect || !isJPEG && !bytes.Equal(got.Pix, img.Pix) {
			t.Fatalf("jpeg=%v: %v differs", isJPEG, got.Rect)
		}
	}
}

func TestGIFDisposal(t *testing.T) {
	pal := color.Palette{color.Transparent, color.NRGBA{255, 0, 0, 255}, color.NRGBA{0, 0, 255, 255}}
	frame := func(r image.Rectangle, index uint8) *image.Paletted {
		p := image.NewPaletted(r, pal)
		for i := range p.Pix {
			p.Pix[i] = index
		}
		return p
	}
	var file bytes.Buffer
	if err := gif.EncodeAll(&file, &gif.GIF{
		Image:    []*image.Paletted{frame(image.Rect(0, 0, 4, 4), 1), frame(image.Rect(0, 0, 2, 2), 2), frame(image.Rect(2, 2, 4, 4), 2)},
		Delay:    []int{5, 0, 7},
		Disposal: []byte{gif.DisposalNone, gif.DisposalPrevious, gif.DisposalBackground},
	}); err != nil {
		t.Fatal(err)
	}
	if w, h := Size(file.Bytes()); w != 4 || h != 4 {
		t.Fatalf("Size = %dx%d", w, h)
	}
	g, err := OpenGIF(file.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if g.Width != 4 || g.Height != 4 || g.Frames != 3 {
		t.Fatalf("%dx%d, %d frames", g.Width, g.Height, g.Frames)
	}
	red, blue := color.NRGBA{255, 0, 0, 255}, color.NRGBA{0, 0, 255, 255}
	for i, want := range []struct {
		topLeft, bottomRight color.NRGBA
		delay                time.Duration
	}{
		{red, red, 50 * time.Millisecond},
		{blue, red, 100 * time.Millisecond},
		{red, blue, 70 * time.Millisecond},
	} {
		img, delay, err := g.Next()
		if err != nil {
			t.Fatal(err)
		}
		if img.NRGBAAt(0, 0) != want.topLeft || img.NRGBAAt(3, 3) != want.bottomRight || delay != want.delay {
			t.Fatalf("frame %d: %v %v %v, want %v", i, img.NRGBAAt(0, 0), img.NRGBAAt(3, 3), delay, want)
		}
	}
}
