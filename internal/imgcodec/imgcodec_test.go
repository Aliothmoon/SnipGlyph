//go:build windows

package imgcodec

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	im := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			im.SetNRGBA(x, y, color.NRGBA{
				R: uint8((x * 255) / max(1, w-1)),
				G: uint8((y * 255) / max(1, h-1)),
				B: 180,
				A: uint8(128 + (x+y)%128),
			})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, im); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func makeTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	im := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			im.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 3), G: uint8(y * 5), B: 90, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, im, &jpeg.Options{Quality: 92}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	return buf.Bytes()
}

func TestWICMemoryDecodeAndNoFileLock(t *testing.T) {
	ctx := context.Background()
	pngData := makeTestPNG(t, 64, 48)
	img, err := DecodeWICBytes(ctx, pngData, 0, 0)
	if err != nil {
		t.Fatalf("DecodeWICBytes(PNG): %v", err)
	}
	if img.Width != 64 || img.Height != 48 || len(img.PremulBGRA) != 64*48*4 {
		t.Fatalf("unexpected dims: %dx%d len=%d", img.Width, img.Height, len(img.PremulBGRA))
	}

	// Verify scaled decode via IWICBitmapScaler
	scaled, err := DecodeWICBytes(ctx, pngData, 32, 0)
	if err != nil {
		t.Fatalf("DecodeWICBytes(scaled): %v", err)
	}
	if scaled.Width != 32 || scaled.Height != 24 {
		t.Fatalf("expected 32x24 scaled, got %dx%d", scaled.Width, scaled.Height)
	}

	// Verify DecodeFile never locks the file on disk (immediate delete succeeds)
	p := filepath.Join(t.TempDir(), "delete_me.png")
	if err := os.WriteFile(p, pngData, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	dec, err := DecodeFile(ctx, p, DecodeOptions{})
	if err != nil || dec.Width != 64 {
		t.Fatalf("DecodeFile: %v", err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatalf("file remained locked after DecodeFile: %v", err)
	}
}

func TestRAWEmbeddedJPEGPreviewExtraction(t *testing.T) {
	smallJPG := makeTestJPEG(t, 64, 48)
	bigJPG := makeTestJPEG(t, 640, 480)

	// Build a minimal synthetic TIFF-based RAW with two embedded JPEGs across IFDs
	var raw bytes.Buffer
	raw.Write([]byte{'I', 'I', 42, 0})
	binary.Write(&raw, binary.LittleEndian, uint32(8)) // IFD0 offset = 8

	// IFD0 at offset 8: 2 entries (JPEGInterchangeFormat + Length) + nextIFD
	// Header(8) + count(2) + 2*12(24) + nextIFD(4) = 38
	ifd1Off := uint32(38)
	// IFD1 at offset 38: 2 entries + nextIFD(0) => ends at 38 + 2 + 24 + 4 = 68
	smallOff := uint32(68)
	bigOff := smallOff + uint32(len(smallJPG))

	writeIFD := func(off, length, next uint32) {
		binary.Write(&raw, binary.LittleEndian, uint16(2))
		binary.Write(&raw, binary.LittleEndian, uint16(0x0201))
		binary.Write(&raw, binary.LittleEndian, uint16(4))
		binary.Write(&raw, binary.LittleEndian, uint32(1))
		binary.Write(&raw, binary.LittleEndian, off)
		binary.Write(&raw, binary.LittleEndian, uint16(0x0202))
		binary.Write(&raw, binary.LittleEndian, uint16(4))
		binary.Write(&raw, binary.LittleEndian, uint32(1))
		binary.Write(&raw, binary.LittleEndian, length)
		binary.Write(&raw, binary.LittleEndian, next)
	}
	writeIFD(smallOff, uint32(len(smallJPG)), ifd1Off)
	writeIFD(bigOff, uint32(len(bigJPG)), 0)
	raw.Write(smallJPG)
	raw.Write(bigJPG)

	got, ok := ExtractEmbeddedJPEGPreview(raw.Bytes())
	if !ok {
		t.Fatalf("expected embedded JPEG preview to be extracted")
	}
	if len(got) != len(bigJPG) {
		t.Fatalf("expected largest preview (%d bytes), got %d bytes", len(bigJPG), len(got))
	}
}

func TestBakeTransformAndRoundtrip(t *testing.T) {
	// 3x2 distinct pixels so every rotation/flip is uniquely distinguishable
	src := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	for y := 0; y < 2; y++ {
		for x := 0; x < 3; x++ {
			src.SetNRGBA(x, y, color.NRGBA{R: uint8(x + 1), G: uint8(y + 1), B: 42, A: 255})
		}
	}
	// 4x 90 CW returns exact original
	cur := src
	for i := 0; i < 4; i++ {
		cur = BakeTransformNRGBA(cur, 1, 1, false, false)
	}
	if !bytes.Equal(cur.Pix, src.Pix) || cur.Bounds() != src.Bounds() {
		t.Fatalf("4x 90CW did not restore identity")
	}
	// Rotate 90 CW checks (0,0) -> (1,0), dims 2x3
	r90 := BakeTransformNRGBA(src, 1, 1, false, false)
	if r90.Bounds().Dx() != 2 || r90.Bounds().Dy() != 3 {
		t.Fatalf("r90 bounds = %v", r90.Bounds())
	}
	if got := r90.NRGBAAt(1, 0); got != (color.NRGBA{R: 1, G: 1, B: 42, A: 255}) {
		t.Fatalf("r90 (1,0) = %v", got)
	}
	// FlipH twice = identity; FlipV twice = identity
	fh := BakeTransformNRGBA(BakeTransformNRGBA(src, 1, 0, true, false), 1, 0, true, false)
	if !bytes.Equal(fh.Pix, src.Pix) {
		t.Fatalf("double FlipH failed")
	}
	fv := BakeTransformNRGBA(BakeTransformNRGBA(src, 1, 0, false, true), 1, 0, false, true)
	if !bytes.Equal(fv.Pix, src.Pix) {
		t.Fatalf("double FlipV failed")
	}
	// PremulBGRA roundtrip
	d := FromNRGBA(src)
	back := d.ToNRGBA()
	if !bytes.Equal(back.Pix, src.Pix) {
		t.Fatalf("PremulBGRA <-> NRGBA opaque roundtrip mismatch")
	}
}

// An animation's placeholder has a size but no pixels; HasPixels must say so, or the
// viewer's palette and histogram workers slice an empty buffer and crash.
func TestHasPixels(t *testing.T) {
	full := &DecodedImage{Width: 3, Height: 2, Stride: 12, PremulBGRA: make([]byte, 24)}
	padded := &DecodedImage{Width: 3, Height: 2, Stride: 16, PremulBGRA: make([]byte, 16+12)}
	for _, tc := range []struct {
		name string
		d    *DecodedImage
		want bool
	}{
		{"nil", nil, false},
		{"full", full, true},
		{"padded rows, short last row", padded, true},
		{"animation placeholder", &DecodedImage{Width: 320, Height: 200}, false},
		{"stride without pixels", &DecodedImage{Width: 3, Height: 2, Stride: 12}, false},
		{"short buffer", &DecodedImage{Width: 3, Height: 2, Stride: 12, PremulBGRA: make([]byte, 23)}, false},
		{"stride below a row", &DecodedImage{Width: 3, Height: 2, Stride: 8, PremulBGRA: make([]byte, 24)}, false},
	} {
		if got := tc.d.HasPixels(); got != tc.want {
			t.Errorf("%s: HasPixels = %v, want %v", tc.name, got, tc.want)
		}
	}
}
