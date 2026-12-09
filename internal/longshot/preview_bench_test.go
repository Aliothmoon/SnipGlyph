package longshot

import (
	"os"
	"testing"
)

func BenchmarkPreviewSliceAt_Spilled(b *testing.B) {
	f, err := os.CreateTemp(b.TempDir(), "spill-*.raw")
	if err != nil {
		b.Fatal(err)
	}
	defer f.Close()

	const (
		crossLen   = 1280
		spilledLen = 2000
		activeLen  = 400
	)
	lineStride := crossLen * 4
	spilledData := make([]byte, spilledLen*lineStride)
	for i := range spilledData {
		spilledData[i] = byte(i * 31)
	}
	if _, err := f.Write(spilledData); err != nil {
		b.Fatal(err)
	}

	st := &Stitcher{
		cfg:        Config{Direction: DirVertical},
		crossLen:   crossLen,
		spillFile:  f,
		spilledLen: spilledLen,
		activePix:  make([]byte, activeLen*lineStride),
		activeLen:  activeLen,
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img, _ := st.PreviewSliceAt(0.35, 720)
		if img == nil {
			b.Fatal("nil slice")
		}
	}
}

func TestPreviewSliceAtIfChangedCoalescedSpillAndActive(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "spill-test-*.raw")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	const (
		crossLen   = 16
		spilledLen = 20
		activeLen  = 20
	)
	lineStride := crossLen * 4
	spill := make([]byte, spilledLen*lineStride)
	for y := 0; y < spilledLen; y++ {
		for x := 0; x < crossLen; x++ {
			o := y*lineStride + x*4
			spill[o], spill[o+1], spill[o+2], spill[o+3] = byte(y), byte(x), 11, 255
		}
	}
	if _, err := f.Write(spill); err != nil {
		t.Fatal(err)
	}
	active := make([]byte, activeLen*lineStride)
	for y := 0; y < activeLen; y++ {
		for x := 0; x < crossLen; x++ {
			o := y*lineStride + x*4
			active[o], active[o+1], active[o+2], active[o+3] = byte(spilledLen+y), byte(x), 22, 255
		}
	}
	st := &Stitcher{
		cfg:        Config{Direction: DirVertical},
		crossLen:   crossLen,
		spillFile:  f,
		spilledLen: spilledLen,
		activePix:  active,
		activeLen:  activeLen,
	}

	// Slice spanning rows [15..25) crosses the spilled/active boundary at row 20.
	img, start, changed := st.PreviewSliceAtIfChanged(0.5, 10, -1)
	if !changed || img == nil || start != 15 || img.Bounds().Dy() != 10 {
		t.Fatalf("unexpected slice: changed=%v start=%d img=%v", changed, start, img)
	}
	if img.Pix[0] != 15 || img.Pix[2] != 11 {
		t.Fatalf("spilled row 15 mismatch: got (%d,%d,%d)", img.Pix[0], img.Pix[1], img.Pix[2])
	}
	row20 := 5 * img.Stride
	if img.Pix[row20] != 20 || img.Pix[row20+2] != 22 {
		t.Fatalf("active row 20 mismatch: got (%d,%d,%d)", img.Pix[row20], img.Pix[row20+1], img.Pix[row20+2])
	}
	// Unchanged offset returns changed=false with zero read.
	if img2, start2, changed2 := st.PreviewSliceAtIfChanged(0.5, 10, start); changed2 || img2 != nil || start2 != start {
		t.Fatalf("expected unchanged skip, got changed=%v start=%d", changed2, start2)
	}
}
