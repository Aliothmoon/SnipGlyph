package winclip

import (
	"image"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
)

// TestPropertyWinclipGIFAndDIB covers commits:
//   - 81dd682 / 5e867ec: GIF87a/GIF89a magic header detection regardless of misleading file extension
//   - EncodeDIB / DecodeDIB lossless round-trip for both opaque (24bpp SSSE3) and translucent (32bpp) images
func TestPropertyWinclipGIFAndDIB(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261208, 14))
	dir := t.TempDir()

	// Property 1 (81dd682): Any file starting with GIF87a or GIF89a is detected regardless of extension.
	exts := []string{".gif", ".png", ".jpg", ".jpeg", ".dat", ".tmp", ""}
	for i, ext := range exts {
		hdr := "GIF89a"
		if i%2 == 1 {
			hdr = "GIF87a"
		}
		payload := append([]byte(hdr), 1, 0, 1, 0, 0x80, 0, 0)
		p := filepath.Join(dir, "emoji_"+string(rune('a'+i))+ext)
		if err := os.WriteFile(p, payload, 0o644); err != nil {
			t.Fatal(err)
		}
		if !IsGIFFile(p) {
			t.Fatalf("IsGIFFile(%q) = false for valid %s header", p, hdr)
		}
		got := ReadGIFFileLimited(p, 1024)
		if len(got) != len(payload) {
			t.Fatalf("ReadGIFFileLimited(%q) len=%d, want %d", p, len(got), len(payload))
		}
	}
	// Non-GIF payloads must never be misclassified as GIF.
	for _, raw := range [][]byte{
		[]byte("\x89PNG\r\n\x1a\n"),
		[]byte("\xff\xd8\xff\xe0\x00\x10JFIF"),
		[]byte("GIF88a123456"),
		[]byte("short"),
		nil,
	} {
		if IsGIFBytes(raw) {
			t.Fatalf("IsGIFBytes(%q) = true, want false", raw)
		}
	}

	// Property 2: EncodeDIB -> DecodeDIB is pixel-exact across random widths (including odd/non-4-aligned!)
	// for both opaque (24bpp SSSE3 path) and translucent (32bpp AVX2 path) images.
	for i := 0; i < 40; i++ {
		w := 1 + rng.IntN(137)
		h := 1 + rng.IntN(65)
		opaque := i%2 == 0
		src := image.NewNRGBA(image.Rect(0, 0, w, h))
		for p := 0; p < len(src.Pix); p += 4 {
			src.Pix[p] = byte(rng.IntN(256))
			src.Pix[p+1] = byte(rng.IntN(256))
			src.Pix[p+2] = byte(rng.IntN(256))
			if opaque {
				src.Pix[p+3] = 255
			} else {
				src.Pix[p+3] = byte(1 + rng.IntN(254))
			}
		}
		dib := EncodeDIB(src)
		dec, err := DecodeDIB(dib)
		if err != nil {
			t.Fatalf("case %d (%dx%d opaque=%v): DecodeDIB: %v", i, w, h, opaque, err)
		}
		if dec.Bounds().Dx() != w || dec.Bounds().Dy() != h {
			t.Fatalf("case %d: decoded size %v != %dx%d", i, dec.Bounds(), w, h)
		}
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				so := y*src.Stride + x*4
				do := y*dec.Stride + x*4
				if dec.Pix[do] != src.Pix[so] || dec.Pix[do+1] != src.Pix[so+1] || dec.Pix[do+2] != src.Pix[so+2] || dec.Pix[do+3] != src.Pix[so+3] {
					t.Fatalf("case %d (%dx%d opaque=%v) pixel (%d,%d): got %v want %v",
						i, w, h, opaque, x, y, dec.Pix[do:do+4], src.Pix[so:so+4])
				}
			}
		}
	}
}
