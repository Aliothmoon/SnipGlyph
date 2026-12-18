//go:build windows

package imgcodec

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

// JPEG and PNG thumbnails come from WIC's scaled decode: capped, with the
// colours right and the file's own format and size in the metadata.
func TestDecodeThumbFileJPEGAndPNG(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 1000, 500))
	for i := 0; i < len(src.Pix); i += 4 {
		src.Pix[i], src.Pix[i+1], src.Pix[i+2], src.Pix[i+3] = 200, 40, 60, 255
	}
	dir := t.TempDir()
	for _, tc := range []struct {
		name, format string
		encode       func(*bytes.Buffer) error
		tol          int
	}{
		{"a.png", "PNG", func(b *bytes.Buffer) error { return png.Encode(b, src) }, 0},
		{"a.jpg", "JPEG", func(b *bytes.Buffer) error { return jpeg.Encode(b, src, &jpeg.Options{Quality: 95}) }, 6},
	} {
		var buf bytes.Buffer
		if err := tc.encode(&buf); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, tc.name)
		if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		d, err := DecodeThumbFile(context.Background(), p, 128)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if d.Width != 128 || d.Height != 64 {
			t.Errorf("%s: %dx%d, want 128x64", tc.name, d.Width, d.Height)
		}
		if d.Meta.Format != tc.format || d.Meta.Width != 1000 || d.Meta.Height != 500 || d.Meta.FileSize != int64(buf.Len()) {
			t.Errorf("%s: meta %q %dx%d size %d, want %q 1000x500 size %d", tc.name, d.Meta.Format, d.Meta.Width, d.Meta.Height, d.Meta.FileSize, tc.format, buf.Len())
		}
		px := d.PremulBGRA[(32*d.Stride + 64*4):]
		got := color.NRGBA{px[2], px[1], px[0], px[3]}
		near := func(a, b uint8) bool { return int(a)-int(b) <= tc.tol && int(b)-int(a) <= tc.tol }
		if !near(got.R, 200) || !near(got.G, 40) || !near(got.B, 60) || got.A != 255 {
			t.Errorf("%s: centre pixel %v, want about {200 40 60 255}", tc.name, got)
		}
	}
}
