package longshot

import (
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

// makeSyntheticTallPage creates a distinct, richly textured page of size (w x h)
// so every row has unique horizontal patterns (simulating real web content).
func makeSyntheticTallPage(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		band := y / 24
		for x := 0; x < w; x++ {
			r := uint8((y*3 + x*5 + band*37) % 256)
			g := uint8((y*7 + x*2 + (y/11)*53) % 256)
			b := uint8((y*11 + x*13 + (x/17)*29) % 256)
			// Add deterministic horizontal "text lines"
			if y%18 >= 4 && y%18 <= 9 && (x+(y/18)*19)%23 < 14 {
				r, g, b = uint8((band*41)%200+30), uint8((band*73)%200+30), uint8((band*97)%200+30)
			}
			img.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: 255})
		}
	}
	return img
}

func cropPage(src *image.NRGBA, r image.Rectangle) *image.NRGBA {
	dst := image.NewNRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	for y := 0; y < r.Dy(); y++ {
		so := (r.Min.Y+y)*src.Stride + r.Min.X*4
		copy(dst.Pix[y*dst.Stride:y*dst.Stride+r.Dx()*4], src.Pix[so:so+r.Dx()*4])
	}
	return dst
}

func paintStickyHeader(frame *image.NRGBA, h int) {
	w := frame.Bounds().Dx()
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.NRGBA{R: 32, G: 64, B: 120, A: 255}
			if x%12 < 4 && y > 4 && y < h-4 {
				c = color.NRGBA{R: 230, G: 235, B: 245, A: 255}
			}
			frame.SetNRGBA(x, y, c)
		}
	}
}

func TestVerticalStitchWithStickyHeaderAndScrollbar(t *testing.T) {
	page := makeSyntheticTallPage(320, 720)
	vpH := 200
	headerH := 24

	cfg := DefaultConfig()
	cfg.Direction = DirVertical
	st := NewStitcher(cfg)
	defer st.Close()

	// Scroll down in steps of 80px (40% of viewport) with a sticky 24px header and changing scrollbar!
	offsets := []int{0, 80, 160, 240, 320, 400, 480}
	for idx, off := range offsets {
		f := cropPage(page, image.Rect(0, off, 320, off+vpH))
		paintStickyHeader(f, headerH)
		// Paint moving scrollbar thumb in rightmost 12 px
		thumbY := (idx * 24) % (vpH - 30)
		for y := 0; y < vpH; y++ {
			for x := 308; x < 320; x++ {
				if y >= thumbY && y < thumbY+30 {
					f.SetNRGBA(x, y, color.NRGBA{100, 100, 100, 255})
				} else {
					f.SetNRGBA(x, y, color.NRGBA{240, 240, 240, 255})
				}
			}
		}
		res := st.Feed(f)
		if !res.Matched {
			t.Fatalf("step %d (off=%d) failed to match: conf=%.3f", idx, off, res.Confidence)
		}
		if idx > 0 && res.Delta != 80 {
			t.Fatalf("step %d: expected delta 80, got %d (conf=%.3f)", idx, res.Delta, res.Confidence)
		}
	}

	w, h := st.Dimensions()
	expectedH := 480 + vpH
	if w != 320 || h != expectedH {
		t.Fatalf("expected 320x%d, got %dx%d", expectedH, w, h)
	}
	img, err := st.ExportImage()
	if err != nil {
		t.Fatalf("ExportImage failed: %v", err)
	}
	// Verify interior pixel at y=350 (well past sticky header) matches original page exactly!
	got := img.NRGBAAt(120, 350)
	want := page.NRGBAAt(120, 350)
	if got != want {
		t.Fatalf("pixel mismatch at (120,350): got %+v want %+v", got, want)
	}
}

func TestHorizontalStitch(t *testing.T) {
	page := makeSyntheticTallPage(640, 180)
	cfg := DefaultConfig()
	cfg.Direction = DirHorizontal
	cfg.ScrollbarMarginPx = 0
	st := NewStitcher(cfg)
	defer st.Close()

	for _, off := range []int{0, 70, 140, 210, 280} {
		f := cropPage(page, image.Rect(off, 0, off+200, 180))
		res := st.Feed(f)
		if !res.Matched {
			t.Fatalf("horizontal off=%d failed to match", off)
		}
	}
	w, h := st.Dimensions()
	if w != 480 || h != 180 {
		t.Fatalf("expected 480x180, got %dx%d", w, h)
	}
	img, err := st.ExportImage()
	if err != nil {
		t.Fatalf("ExportImage horizontal failed: %v", err)
	}
	if img.NRGBAAt(350, 90) != page.NRGBAAt(350, 90) {
		t.Fatalf("horizontal stitched pixel mismatch")
	}
}

func TestReverseAutoTrimAndFailureRecovery(t *testing.T) {
	page := makeSyntheticTallPage(240, 700)
	cfg := DefaultConfig()
	cfg.AutoTrim = true
	cfg.ScrollbarMarginPx = 0
	st := NewStitcher(cfg)
	defer st.Close()

	st.Feed(cropPage(page, image.Rect(0, 0, 240, 180)))
	st.Feed(cropPage(page, image.Rect(0, 70, 240, 250)))
	st.Feed(cropPage(page, image.Rect(0, 140, 240, 320)))
	_, h1 := st.Dimensions()
	if h1 != 320 {
		t.Fatalf("expected height 320, got %d", h1)
	}

	// Reverse scroll back to offset 70 -> AutoTrim shrinks tail back to 250!
	rev := st.Feed(cropPage(page, image.Rect(0, 70, 240, 250)))
	if !rev.Matched || rev.Delta >= 0 {
		t.Fatalf("expected negative delta reverse match, got %+v", rev)
	}
	_, h2 := st.Dimensions()
	if h2 != 250 {
		t.Fatalf("expected AutoTrim height 250, got %d", h2)
	}

	// Jump way too far (non-overlapping) -> must fail gracefully without corrupting canvas.
	fail := st.Feed(cropPage(page, image.Rect(0, 480, 240, 660)))
	if fail.Matched {
		t.Fatalf("expected non-overlapping jump to fail matching, got %+v", fail)
	}
	// Scroll back into overlapping zone (offset 130) -> resumes cleanly!
	rec := st.Feed(cropPage(page, image.Rect(0, 130, 240, 310)))
	if !rec.Matched {
		t.Fatalf("expected recovery match after returning to overlap, got %+v", rec)
	}
	_, h3 := st.Dimensions()
	if h3 != 310 {
		t.Fatalf("expected recovered height 310, got %d", h3)
	}

	// Test J/K manual head & tail trim and L reset.
	if !st.TrimHead(30) || !st.TrimTail(20) {
		t.Fatalf("TrimHead/TrimTail should succeed")
	}
	_, hTrim := st.Dimensions()
	if hTrim != 260 {
		t.Fatalf("expected trimmed height 260, got %d", hTrim)
	}
	st.Reset()
	_, hReset := st.Dimensions()
	if hReset != 0 {
		t.Fatalf("expected 0 after Reset, got %d", hReset)
	}
}

func TestUltraLongStreamingExport(t *testing.T) {
	page := makeSyntheticTallPage(160, 1200)
	tmp := t.TempDir()

	cfg := DefaultConfig()
	cfg.UltraLongThreshold = 450 // Lower threshold for fast unit test
	cfg.ScrollbarMarginPx = 0
	cfg.TempDir = tmp
	st := NewStitcher(cfg)
	defer st.Close()

	for off := 0; off <= 800; off += 60 {
		res := st.Feed(cropPage(page, image.Rect(0, off, 160, off+160)))
		if !res.Matched {
			t.Fatalf("ultra-long off=%d failed to match", off)
		}
	}
	if !st.IsUltraLong() {
		t.Fatalf("expected IsUltraLong() == true")
	}
	if _, err := st.ExportImage(); !errors.Is(err, ErrUltraLongSaveOnly) {
		t.Fatalf("expected ErrUltraLongSaveOnly, got %v", err)
	}

	outPNG := filepath.Join(tmp, "ultra.png")
	if err := st.SaveToFile(outPNG, 92); err != nil {
		t.Fatalf("SaveToFile PNG failed: %v", err)
	}
	f, err := os.Open(outPNG)
	if err != nil {
		t.Fatalf("open saved PNG: %v", err)
	}
	defer f.Close()
	decoded, err := png.Decode(f)
	if err != nil {
		t.Fatalf("decode saved PNG: %v", err)
	}
	w, h := st.Dimensions()
	if decoded.Bounds().Dx() != w || decoded.Bounds().Dy() != h {
		t.Fatalf("PNG bounds %v != stitcher %dx%d", decoded.Bounds(), w, h)
	}

	// Verify PreviewThumbnail works even in spilled ultra-long mode.
	thumb, green := st.PreviewThumbnail(120, 300)
	if thumb == nil || green.Empty() {
		t.Fatalf("expected valid thumbnail and green tracker in ultra-long mode")
	}
}

func TestSaveToFileUniqueNeverOverwritesExistingShot(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, "FixedLongShot.png")

	makeOneFrameStitcher := func(col color.NRGBA) *Stitcher {
		cfg := DefaultConfig()
		st := NewStitcher(cfg)
		im := image.NewNRGBA(image.Rect(0, 0, 48, 48))
		for y := range 48 {
			for x := range 48 {
				im.SetNRGBA(x, y, col)
			}
		}
		if res := st.Feed(im); !res.Matched {
			t.Fatalf("expected initial frame Matched, got %+v", res)
		}
		return st
	}

	st1 := makeOneFrameStitcher(color.NRGBA{R: 220, G: 30, B: 40, A: 255})
	defer st1.Close()
	p1, err := st1.SaveToFileUnique(target, 92)
	if err != nil {
		t.Fatalf("first SaveToFileUnique: %v", err)
	}
	if p1 != target {
		t.Fatalf("expected first path %q, got %q", target, p1)
	}

	st2 := makeOneFrameStitcher(color.NRGBA{R: 20, G: 180, B: 240, A: 255})
	defer st2.Close()
	p2, err := st2.SaveToFileUnique(target, 92)
	if err != nil {
		t.Fatalf("second SaveToFileUnique: %v", err)
	}
	if p2 == p1 {
		t.Fatalf("expected unique second path, got same %q", p2)
	}

	decodePx := func(p string) color.NRGBA {
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		im, err := png.Decode(f)
		if err != nil {
			t.Fatal(err)
		}
		r, g, b, a := im.At(10, 10).RGBA()
		return color.NRGBA{R: uint8(r >> 8), G: uint8(g >> 8), B: uint8(b >> 8), A: uint8(a >> 8)}
	}
	if got := decodePx(p1); got.R != 220 || got.G != 30 {
		t.Fatalf("first image was overwritten! got %+v", got)
	}
	if got := decodePx(p2); got.R != 20 || got.G != 180 {
		t.Fatalf("second image pixel mismatch: got %+v", got)
	}
}
