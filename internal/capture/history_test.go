package capture

import (
	"bytes"
	"testing"
)

func TestHistoryStoresShotsCompressedAndRestoresExactPixels(t *testing.T) {
	h := NewHistory(10, 10)
	const w, hgt = 640, 400
	frame := make([]byte, w*hgt*4)
	for y := 0; y < hgt; y++ {
		for x := 0; x < w; x++ {
			i := (y*w + x) * 4
			// Flat UI-like bands with some per-pixel detail.
			frame[i], frame[i+1], frame[i+2], frame[i+3] = byte(y/40*20), byte(x/64*25), byte((x*y)%7), 0xFF
		}
	}
	bounds := Rect{Left: 10, Top: 20, Right: 10 + w, Bottom: 20 + hgt}
	h.PushShot(bounds, frame)
	want := bytes.Clone(frame)
	frame[0] ^= 0xFF // the caller may reuse its buffer right away

	if got := h.Shots()[0].Pixels(); !bytes.Equal(got, want) {
		t.Fatalf("pixels before compression finished differ from the pushed frame")
	}
	h.packing.Wait()

	h.mu.RLock()
	rec := h.shots[0]
	h.mu.RUnlock()
	if rec.raw != nil || rec.packed == nil {
		t.Fatalf("expected the stored frame to be compressed (raw=%d packed=%d bytes)", len(rec.raw), len(rec.packed))
	}
	if len(rec.packed)*4 > len(want) {
		t.Fatalf("compressed frame is %d bytes for %d raw bytes", len(rec.packed), len(want))
	}
	shots := h.Shots()
	if len(shots) != 1 || shots[0].Bounds != bounds {
		t.Fatalf("unexpected shots: %+v", shots)
	}
	if got := shots[0].Pixels(); !bytes.Equal(got, want) {
		t.Fatalf("decompressed pixels differ from the pushed frame")
	}
	if h.ByteSize() != int64(len(want)) {
		t.Fatalf("ByteSize = %d, want uncompressed size %d", h.ByteSize(), len(want))
	}
}

func TestHistoryPackingIgnoresEvictedShots(t *testing.T) {
	h := NewHistory(1, 1)
	for i := range 20 {
		buf := make([]byte, 4096)
		buf[0] = byte(i + 1)
		h.PushShot(Rect{Right: 32, Bottom: 32}, buf)
	}
	h.packing.Wait()
	shots := h.Shots()
	if len(shots) != 1 || shots[0].Pixels()[0] != 20 {
		t.Fatalf("expected only the newest shot to survive, got %d shots", len(shots))
	}
	if h.ByteSize() != 4096 {
		t.Fatalf("ByteSize = %d, want 4096", h.ByteSize())
	}
}
