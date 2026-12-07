package native

import (
	"bytes"
	"strings"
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

	w, h, err := sess.Measure(520, 1.0)
	if err != nil {
		t.Fatalf("Measure: %v", err)
	}
	if w != 520 || h < 60 {
		t.Fatalf("unexpected measured size %dx%d", w, h)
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
