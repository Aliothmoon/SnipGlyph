package native

import (
	"bytes"
	"image"
	"image/draw"
	"image/gif"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func requireNative(t *testing.T) {
	t.Helper()
	if !Available() {
		t.Skipf("snipglyph native engine unavailable (built with CGO_ENABLED=0?): %v", LoadError())
	}
}

func TestMathEngineFFI(t *testing.T) {
	requireNative(t)

	latex := `\frac{-b \pm \sqrt{b^2 - 4ac}}{2a}`
	if !IsFormula(latex) {
		t.Fatalf("expected %q to be detected as formula", latex)
	}
	if IsFormula(`C:\Users\Alioth\Desktop\test.png`) {
		t.Fatalf("Windows path must not be detected as formula")
	}
	if IsFormula("ordinary sentence without math") {
		t.Fatalf("plain English must not be detected as formula")
	}

	svg, err := MathToSVG(latex, true, 32, 0x111111FF)
	if err != nil {
		t.Fatalf("MathToSVG: %v", err)
	}
	if !strings.Contains(svg, "<svg") || !strings.Contains(svg, "<path") {
		t.Fatalf("unexpected svg output len=%d", len(svg))
	}

	img, err := MathToBGRA(latex, true, 32, 1.5, 0x111111FF)
	if err != nil {
		t.Fatalf("MathToBGRA: %v", err)
	}
	if img.Width < 20 || img.Height < 20 || len(img.Pix) != img.Width*img.Height*4 {
		t.Fatalf("unexpected math bitmap %dx%d len=%d", img.Width, img.Height, len(img.Pix))
	}

	mml, err := ConvertMath(latex, MathML, true)
	if err != nil || !strings.Contains(mml, "<math") {
		t.Fatalf("MathML failed: err=%v out=%q", err, mml)
	}
	omml, err := ConvertMath(latex, MathOMML, true)
	if err != nil || !strings.Contains(omml, "oMath") {
		t.Fatalf("OMML failed: err=%v out=%q", err, omml)
	}
	typst, err := ConvertMath(latex, MathTypst, true)
	if err != nil || strings.TrimSpace(typst) == "" {
		t.Fatalf("Typst failed: err=%v out=%q", err, typst)
	}
	am, err := ConvertMath(latex, AsciiMath, true)
	if err != nil || !strings.Contains(am, "sqrt") {
		t.Fatalf("AsciiMath failed: err=%v out=%q", err, am)
	}
}

func TestHTMLBlitzFFI(t *testing.T) {
	requireNative(t)

	md := "# SnipGlyph Blitz Test\n\nFormula $E = mc^2$ and **中文富文本**.\n\n| Key | Value |\n|---|---|\n| Engine | Blitz 0.3 |"
	sess, err := NewHTMLSession(md, true, 520, 1.0, false)
	if err != nil {
		t.Fatalf("NewHTMLSession: %v", err)
	}
	defer sess.Close()

	// The content is narrower than 520 px, so it measures narrower.
	w, h, err := sess.Measure(520, 1.0)
	if err != nil {
		t.Fatalf("Measure: %v", err)
	}
	if w < 120 || w >= 520 || h < 60 {
		t.Fatalf("unexpected measured size %dx%d, want the content's width under 520 and some height", w, h)
	}
	// A paragraph longer than a line takes about the whole width (lines end before a word
	// that does not fit).
	long, err := NewHTMLSession("<p>"+strings.Repeat("SnipGlyph 富文本测量 ", 60)+"</p>", false, 520, 1.0, false)
	if err != nil {
		t.Fatalf("NewHTMLSession: %v", err)
	}
	defer long.Close()
	if lw, lh, err := long.Measure(520, 1.0); err != nil || lw < 400 || lw > 520 || lh < 100 {
		t.Fatalf("long paragraph measured %dx%d (err %v), want 400–520 wide and several lines tall", lw, lh, err)
	}

	img, err := sess.RenderBGRA(uint32(w), uint32(h), 0)
	if err != nil {
		t.Fatalf("RenderBGRA: %v", err)
	}
	if len(img.Pix) != img.Width*img.Height*4 {
		t.Fatalf("bad BGRA size %d for %dx%d", len(img.Pix), img.Width, img.Height)
	}
	nonZero := false
	for _, b := range img.Pix {
		if b != 0 {
			nonZero = true
			break
		}
	}
	if !nonZero {
		t.Fatalf("rendered HTML bitmap is completely blank")
	}

	// Smoke-test pointer forwarding & plain text extraction.
	if err := sess.Pointer(PointerDown, 20, 20, 1, 0); err != nil {
		t.Fatalf("PointerDown: %v", err)
	}
	if err := sess.Pointer(PointerMove, 220, 20, 1, 0); err != nil {
		t.Fatalf("PointerMove: %v", err)
	}
	if err := sess.Pointer(PointerUp, 220, 20, 0, 0); err != nil {
		t.Fatalf("PointerUp: %v", err)
	}
	_, err = sess.SelectedText()
	if err != nil {
		t.Fatalf("SelectedText: %v", err)
	}
	pt, err := sess.PlainText()
	if err != nil || !strings.Contains(pt, "SnipGlyph") {
		t.Fatalf("PlainText failed: err=%v text=%q", err, pt)
	}
}

// Selecting text the way a text pin does: knowing where the text is, a word at a point,
// all of it, and highlighting it in a colour of the pin's choosing.
func TestHTMLSelectionFFI(t *testing.T) {
	requireNative(t)
	sess, err := NewHTMLSession(`<p style="margin:0">hello world_2 中文配音。</p><p style="margin:0">second</p>`, false, 400, 1.0, false)
	if err != nil {
		t.Fatalf("NewHTMLSession: %v", err)
	}
	defer sess.Close()
	w, h, err := sess.Measure(400, 1.0)
	if err != nil {
		t.Fatalf("Measure: %v", err)
	}
	render := func() BGRAImage {
		img, err := sess.RenderBGRA(uint32(w), uint32(h), 0)
		if err != nil {
			t.Fatalf("RenderBGRA: %v", err)
		}
		return img
	}
	render()
	// The body's padding is 10 px above and 12 px left; a line is about 22 px tall.
	if on, err := sess.HitText(16, 18); err != nil || !on {
		t.Errorf("HitText on the first word = %v, %v; want on the text", on, err)
	}
	if on, err := sess.HitText(4, 4); err != nil || on {
		t.Errorf("HitText in the padding = %v, %v; want off the text", on, err)
	}
	for _, c := range []struct {
		x    int32
		want string
	}{{16, "hello"}} {
		if ok, err := sess.SelectWordAt(c.x, 18); err != nil || !ok {
			t.Fatalf("SelectWordAt(%d) = %v, %v", c.x, ok, err)
		}
		if sel, _ := sess.SelectedText(); sel != c.want {
			t.Errorf("SelectWordAt(%d) selected %q, want %q", c.x, sel, c.want)
		}
	}
	if ok, _ := sess.SelectWordAt(4, 4); ok {
		t.Errorf("SelectWordAt in the padding selected a word")
	}
	if err := sess.SelectAll(); err != nil {
		t.Fatalf("SelectAll: %v", err)
	}
	if sel, _ := sess.SelectedText(); !strings.HasPrefix(sel, "hello world_2 中文配音。") || !strings.HasSuffix(strings.TrimSpace(sel), "second") {
		t.Errorf("SelectAll selected %q, want both paragraphs", sel)
	}
	// Blitz highlights a selection in a fixed light blue; the session's colour replaces it.
	blitzBlue := func(img BGRAImage) int {
		n := 0
		for i := 0; i+3 < len(img.Pix); i += 4 {
			if img.Pix[i] == 255 && img.Pix[i+1] == 213 && img.Pix[i+2] == 180 {
				n++
			}
		}
		return n
	}
	if n := blitzBlue(render()); n == 0 {
		t.Fatalf("the selection is not highlighted in Blitz's blue to begin with")
	}
	if err := sess.SetSelectionColor(0x204060FF); err != nil {
		t.Fatalf("SetSelectionColor: %v", err)
	}
	img := render()
	if n := blitzBlue(img); n != 0 {
		t.Errorf("%d pixels still in Blitz's selection blue", n)
	}
	n := 0
	for i := 0; i+3 < len(img.Pix); i += 4 {
		if img.Pix[i] == 0x60 && img.Pix[i+1] == 0x40 && img.Pix[i+2] == 0x20 {
			n++
		}
	}
	if n == 0 {
		t.Errorf("the selection is not highlighted in the colour set")
	}
}

func TestSVGAndCodecsFFI(t *testing.T) {
	requireNative(t)

	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64"><circle cx="32" cy="32" r="24" fill="#0485F7"/></svg>`)
	img, err := SVGToBGRA(svg, 64, 64, 1.0)
	if err != nil {
		t.Fatalf("SVGToBGRA: %v", err)
	}
	if img.Width != 64 || img.Height != 64 || len(img.Pix) != 64*64*4 {
		t.Fatalf("unexpected svg raster %dx%d", img.Width, img.Height)
	}

	webp, err := EncodeWebPBGRA(img.Pix, img.Width, img.Height, 85, nil)
	if err != nil || !bytes.HasPrefix(webp, []byte("RIFF")) {
		t.Fatalf("EncodeWebPBGRA failed: err=%v len=%d", err, len(webp))
	}

	gifEnc, err := NewGIFEncoder(img.Width, img.Height, 0)
	if err != nil {
		t.Fatalf("NewGIFEncoder: %v", err)
	}
	if err := gifEnc.AddFrameBGRA(img.Pix, 8, 10); err != nil {
		t.Fatalf("AddFrameBGRA: %v", err)
	}
	gifBytes, err := gifEnc.Finish()
	if err != nil || !bytes.HasPrefix(gifBytes, []byte("GIF8")) {
		t.Fatalf("GIF Finish failed: err=%v len=%d", err, len(gifBytes))
	}

	// Smoke test barcode decoder on non-barcode image (should return empty slice cleanly).
	hits, err := DecodeBarcodesBGRA(img.Pix, img.Width, img.Height, false)
	if err != nil {
		t.Fatalf("DecodeBarcodesBGRA: %v", err)
	}
	if len(hits) != 0 {
		t.Fatalf("expected 0 hits on plain circle, got %d", len(hits))
	}
}

func TestConcurrentFFIThreadLocalErrors(t *testing.T) {
	requireNative(t)

	const workers = 16
	const iters = 40
	errCh := make(chan string, workers)
	var wg sync.WaitGroup

	for g := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range iters {
				runtime.Gosched()
				switch (id + i) % 3 {
				case 0:
					_, err := NewGIFEncoder(0, 0, 0)
					if err == nil || !strings.Contains(err.Error(), "invalid gif dimensions") {
						errCh <- "gif_begin error mismatch: " + fmtErr(err)
						return
					}
				case 1:
					_, err := SVGToBGRA([]byte("<<<not valid svg>>>"), 32, 32, 1.0)
					if err == nil || !strings.Contains(err.Error(), "svg") {
						errCh <- "svg_to_bgra error mismatch: " + fmtErr(err)
						return
					}
				case 2:
					_, err := ConvertMath(`x^2`, MathFormat(999), false)
					if err == nil || strings.Contains(err.Error(), "code=") {
						errCh <- "math_convert lost thread-local error: " + fmtErr(err)
						return
					}
				}
			}
		}(g)
	}

	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Fatal(msg)
	}
}

func fmtErr(err error) string {
	if err == nil {
		return "<nil>"
	}
	return err.Error()
}

func TestGIFDeltaAndDuplicateFrameCompression(t *testing.T) {
	requireNative(t)

	const w, h = 96, 96
	makeBase := func() []byte {
		buf := make([]byte, w*h*4)
		for y := range h {
			for x := range w {
				i := (y*w + x) * 4
				buf[i] = byte((x * 255) / w)   // B
				buf[i+1] = byte((y * 255) / h) // G
				buf[i+2] = byte((x + y) & 0xFF)
				buf[i+3] = 255
			}
		}
		return buf
	}
	paintBox := func(buf []byte, bx, by, bw, bh int, b, g, r byte) {
		for y := by; y < by+bh && y < h; y++ {
			for x := bx; x < bx+bw && x < w; x++ {
				i := (y*w + x) * 4
				buf[i] = b
				buf[i+1] = g
				buf[i+2] = r
				buf[i+3] = 255
			}
		}
	}

	enc, err := NewGIFEncoder(w, h, 0)
	if err != nil {
		t.Fatalf("NewGIFEncoder: %v", err)
	}

	// 4 identical keyframes -> merged into 1 frame with delay 20.
	base := makeBase()
	for range 4 {
		if err := enc.AddFrameBGRA(base, 5, 10); err != nil {
			t.Fatalf("AddFrameBGRA base: %v", err)
		}
	}

	// 4 frames with a moving badge containing both bright accent and pure black (tests >256-color transparency guard).
	f1 := append([]byte(nil), base...)
	paintBox(f1, 16, 16, 20, 20, 247, 133, 4)
	paintBox(f1, 20, 20, 8, 8, 0, 0, 0)
	for range 4 {
		if err := enc.AddFrameBGRA(f1, 5, 10); err != nil {
			t.Fatalf("AddFrameBGRA f1: %v", err)
		}
	}

	// 4 frames with badge moved to bottom-right.
	f2 := append([]byte(nil), base...)
	paintBox(f2, 56, 56, 20, 20, 40, 220, 60)
	for range 4 {
		if err := enc.AddFrameBGRA(f2, 5, 10); err != nil {
			t.Fatalf("AddFrameBGRA f2: %v", err)
		}
	}

	gifBytes, err := enc.Finish()
	if err != nil {
		t.Fatalf("Finish: %v", err)
	}

	decoded, err := gif.DecodeAll(bytes.NewReader(gifBytes))
	if err != nil {
		t.Fatalf("gif.DecodeAll: %v", err)
	}
	if len(decoded.Image) != 3 {
		t.Fatalf("expected 3 merged delta frames, got %d", len(decoded.Image))
	}
	totalDelay := 0
	for _, d := range decoded.Delay {
		totalDelay += d
	}
	if totalDelay != 60 {
		t.Fatalf("expected total delay 60cs, got %d", totalDelay)
	}
	// Sub-frames 1 and 2 must use cropped dirty bounding boxes smaller than full 96x96.
	if b := decoded.Image[1].Bounds(); b.Dx() != 20 || b.Dy() != 20 {
		t.Fatalf("expected frame 1 dirty rect 20x20, got %v", b)
	}

	// Composite frames 0..1 and verify opaque black inner square (22,22) was NOT turned transparent!
	canvas := image.NewNRGBA(image.Rect(0, 0, w, h))
	for idx := 0; idx <= 1; idx++ {
		draw.Draw(canvas, decoded.Image[idx].Bounds(), decoded.Image[idx], decoded.Image[idx].Bounds().Min, draw.Over)
	}
	px := canvas.NRGBAAt(22, 22)
	if px.R > 20 || px.G > 20 || px.B > 20 {
		t.Fatalf("opaque black square corrupted by transparency collision: got %+v", px)
	}
}
