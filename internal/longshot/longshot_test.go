package longshot

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"SnipGlyph/internal/imgio"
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

func TestSavedFileHasEveryLine(t *testing.T) {
	const crossLen, headTrim, spilled, active = 301, 7, 30011, 10007 // two bands when horizontal
	lines := make([]byte, (spilled+active)*crossLen*4)
	for i := range len(lines) / 4 {
		line, x := i/crossLen, i%crossLen
		copy(lines[i*4:], []byte{byte(line), byte(line >> 8), byte(x), 255})
	}
	spill, err := os.CreateTemp(t.TempDir(), "spill")
	if err != nil {
		t.Fatal(err)
	}
	defer spill.Close()
	if _, err := spill.Write(lines[:spilled*crossLen*4]); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []Direction{DirVertical, DirHorizontal} {
		st := &Stitcher{
			cfg: Config{Direction: dir}, crossLen: crossLen, headTrim: headTrim,
			spillFile: spill, spilledLen: spilled,
			activePix: lines[spilled*crossLen*4:], activeLen: active,
		}
		path := filepath.Join(t.TempDir(), "shot.png")
		if err := st.SaveToFile(path, 0); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		got, err := imgio.Decode(data)
		if err != nil {
			t.Fatal(err)
		}
		want := decanonicalize(lines[headTrim*crossLen*4:], spilled+active-headTrim, crossLen, dir)
		if got.Rect != want.Rect || !bytes.Equal(got.Pix, want.Pix) {
			t.Fatalf("%v: the saved picture differs", dir)
		}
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

func TestReversibleHeadTailTrimAndSeamPreviewSlice(t *testing.T) {
	st := NewStitcher(DefaultConfig())
	defer st.Close()

	// Build a 120x300 deterministic vertical gradient document and feed two overlapping 120x200 frames.
	doc := image.NewNRGBA(image.Rect(0, 0, 120, 300))
	for y := 0; y < 300; y++ {
		for x := 0; x < 120; x++ {
			off := y*doc.Stride + x*4
			doc.Pix[off+0] = byte((y*3 + x) % 251)
			doc.Pix[off+1] = byte((y*5 + x*2) % 241)
			doc.Pix[off+2] = byte((y*7 + x*3) % 233)
			doc.Pix[off+3] = 255
		}
	}
	sub := func(y0, y1 int) *image.NRGBA {
		out := image.NewNRGBA(image.Rect(0, 0, 120, y1-y0))
		for y := y0; y < y1; y++ {
			copy(out.Pix[(y-y0)*out.Stride:(y-y0+1)*out.Stride], doc.Pix[y*doc.Stride:y*doc.Stride+120*4])
		}
		return out
	}

	if r1 := st.Feed(sub(0, 200)); !r1.Matched {
		t.Fatalf("frame 1 failed: %+v", r1)
	}
	if r2 := st.Feed(sub(100, 300)); !r2.Matched {
		t.Fatalf("frame 2 failed: %+v", r2)
	}
	origW, origH := st.Dimensions()
	if origW != 120 || origH != 300 {
		t.Fatalf("expected 120x300, got %dx%d", origW, origH)
	}

	// Non-destructive TrimHead + TrimTail
	if !st.TrimHead(40) || !st.TrimTail(50) {
		t.Fatal("expected TrimHead/TrimTail positive deltas to succeed")
	}
	_, trimmedH := st.Dimensions()
	if trimmedH != 210 {
		t.Fatalf("expected trimmed height 210, got %d", trimmedH)
	}
	imgTrim, err := st.ExportImage()
	if err != nil || imgTrim.Bounds().Dy() != 210 {
		t.Fatalf("ExportImage trimmed mismatch: err=%v bounds=%v", err, imgTrim.Bounds())
	}
	// First row of trimmed export must equal row 40 of doc.
	if imgTrim.Pix[0] != doc.Pix[40*doc.Stride] || imgTrim.Pix[1] != doc.Pix[40*doc.Stride+1] {
		t.Fatal("trimmed export top pixel does not match source row 40")
	}

	// Reversibly restore 20px head and 30px tail!
	if !st.TrimHead(-20) || !st.TrimTail(-30) {
		t.Fatal("expected negative TrimHead/TrimTail restore to succeed")
	}
	if h, tl := st.TrimOffsets(); h != 20 || tl != 20 {
		t.Fatalf("expected offsets (20,20), got (%d,%d)", h, tl)
	}
	// Full ResetTrim restores 300px height with zero pixel loss.
	if !st.ResetTrim() {
		t.Fatal("expected ResetTrim true")
	}
	imgFull, err := st.ExportImage()
	if err != nil || imgFull.Bounds().Dy() != 300 {
		t.Fatalf("restored ExportImage mismatch: err=%v bounds=%v", err, imgFull.Bounds())
	}
	if imgFull.Pix[299*imgFull.Stride] != doc.Pix[299*doc.Stride] {
		t.Fatal("restored tail pixel lost after reversible trim")
	}

	// 1:1 Seam preview slice at middle (frac=0.5, viewLen=100 -> start=100, height=100).
	slice, start := st.PreviewSliceAt(0.5, 100)
	if slice == nil || slice.Bounds().Dx() != 120 || slice.Bounds().Dy() != 100 || start != 100 {
		t.Fatalf("unexpected seam slice: bounds=%v start=%d", slice.Bounds(), start)
	}
	if slice.Pix[0] != doc.Pix[100*doc.Stride] || slice.Pix[1] != doc.Pix[100*doc.Stride+1] {
		t.Fatal("seam preview slice top pixel mismatch with source row 100")
	}
}
