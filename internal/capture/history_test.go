package capture

import (
	"bytes"
	"image"
	"testing"
)

// taggedShot returns an image whose first byte is tag.
func taggedShot(w, h int, tag byte) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	img.Pix[0] = tag
	return img
}

func TestHistoryStoresShotsCompressedAndRestoresExactPixels(t *testing.T) {
	h := NewHistory(10, 10)
	const w, hgt = 640, 400
	frame := image.NewNRGBA(image.Rect(0, 0, w, hgt))
	for y := 0; y < hgt; y++ {
		for x := 0; x < w; x++ {
			p := frame.Pix[frame.PixOffset(x, y):]
			// Flat UI-like bands with some per-pixel detail.
			p[0], p[1], p[2], p[3] = byte(y/40*20), byte(x/64*25), byte((x*y)%7), 0xFF
		}
	}
	bounds := Rect{Left: 10, Top: 20, Right: 10 + w, Bottom: 20 + hgt}
	h.PushShot(bounds, frame)

	if got := h.Shots()[0].Image(); !bytes.Equal(got.Pix, frame.Pix) {
		t.Fatalf("pixels before compression finished differ from the pushed frame")
	}
	h.packing.Wait()

	h.mu.RLock()
	rec := h.shots[0]
	h.mu.RUnlock()
	if rec.frame.Pix != nil || rec.packed == nil {
		t.Fatalf("expected the stored frame to be compressed (raw=%d packed=%d bytes)", len(rec.frame.Pix), len(rec.packed))
	}
	if len(rec.packed)*4 > len(frame.Pix) {
		t.Fatalf("compressed frame is %d bytes for %d raw bytes", len(rec.packed), len(frame.Pix))
	}
	shots := h.Shots()
	if len(shots) != 1 || shots[0].Bounds != bounds {
		t.Fatalf("unexpected shots: %+v", shots)
	}
	got := shots[0].Image()
	if got == nil || got.Rect != frame.Rect || got.Stride != frame.Stride || !bytes.Equal(got.Pix, frame.Pix) {
		t.Fatalf("decompressed image differs from the pushed frame")
	}
	if h.ByteSize() != int64(len(frame.Pix)) {
		t.Fatalf("ByteSize = %d, want uncompressed size %d", h.ByteSize(), len(frame.Pix))
	}
}

func TestHistoryPackingIgnoresEvictedShots(t *testing.T) {
	h := NewHistory(1, 1)
	for i := range 20 {
		h.PushShot(Rect{Right: 32, Bottom: 32}, taggedShot(32, 32, byte(i+1)))
	}
	h.packing.Wait()
	shots := h.Shots()
	if len(shots) != 1 || shots[0].Image().Pix[0] != 20 {
		t.Fatalf("expected only the newest shot to survive, got %d shots", len(shots))
	}
	if h.ByteSize() != 4096 {
		t.Fatalf("ByteSize = %d, want 4096", h.ByteSize())
	}
}

func TestOpaqueCopiesOnlyTransparentImages(t *testing.T) {
	img := taggedShot(4, 4, 9)
	got := opaque(img)
	if got == img || !got.Opaque() || got.Pix[0] != 9 || img.Pix[3] != 0 {
		t.Fatal("a transparent image must be copied and filled")
	}
	if opaque(got) != got {
		t.Fatal("an opaque image must be returned as it is")
	}
}
