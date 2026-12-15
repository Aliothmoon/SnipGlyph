package save

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"SnipGlyph/internal/native"
)

func makeTestScreenshot(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			switch {
			case y < 32:
				img.SetNRGBA(x, y, color.NRGBA{R: 32, G: 36, B: 44, A: 255})
			case x >= 24 && x < w-24 && y >= 48 && y < h-24:
				if (x/16+y/16)%2 == 0 {
					img.SetNRGBA(x, y, color.NRGBA{R: 245, G: 247, B: 250, A: 255})
				} else {
					img.SetNRGBA(x, y, color.NRGBA{R: 236, G: 240, B: 246, A: 255})
				}
			default:
				img.SetNRGBA(x, y, color.NRGBA{R: 18, G: 96, B: 210, A: 255})
			}
		}
	}
	return img
}

func makeRichPhoto(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r := uint8((x*3 + y*5 + (x ^ y)) & 0xFF)
			g := uint8((x*7 + y*2 + ((x * y) >> 3)) & 0xFF)
			b := uint8((x*11 + y*13 + (x ^ (y >> 1))) & 0xFF)
			img.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: 255})
		}
	}
	return img
}

func TestExportLosslessPNGAndWebP(t *testing.T) {
	img := makeTestScreenshot(320, 200)

	// Baseline Go stdlib PNG
	var goBuf bytes.Buffer
	if err := png.Encode(&goBuf, img); err != nil {
		t.Fatal(err)
	}

	pngRes, err := Export(ExportSource{Image: img}, PresetOptions(PresetLosslessArchive))
	if err != nil {
		t.Fatalf("Export PNG lossless failed: %v", err)
	}
	if !bytes.HasPrefix(pngRes.Data, []byte{0x89, 0x50, 0x4E, 0x47}) {
		t.Fatalf("invalid PNG header")
	}
	if pngRes.UsedNative && len(pngRes.Data) >= goBuf.Len() {
		t.Fatalf("expected oxipng (%d B) < Go stdlib PNG (%d B)", len(pngRes.Data), goBuf.Len())
	}

	// WebP lossless via native libwebp-sys2
	webpRes, err := Export(ExportSource{Image: img}, PresetOptions(PresetScreenshotBest))
	if errors.Is(err, native.ErrUnavailable) {
		t.Log("skipping WebP assertion under CGO_ENABLED=0")
		return
	}
	if err != nil {
		t.Fatalf("Export WebP lossless failed: %v", err)
	}
	if !bytes.HasPrefix(webpRes.Data, []byte("RIFF")) || !bytes.Contains(webpRes.Data[:16], []byte("WEBP")) {
		t.Fatalf("invalid WebP header")
	}
	if webpRes.UsedNative && len(webpRes.Data) >= len(pngRes.Data) {
		t.Logf("WebP lossless=%d B vs oxipng=%d B (Go PNG=%d B)", len(webpRes.Data), len(pngRes.Data), goBuf.Len())
	}
}

func TestExportTargetKBSolverAndAutoScale(t *testing.T) {
	img := makeRichPhoto(384, 256)
	opts := DefaultExportOptions(FormatJPG)
	opts.Lossless = false
	opts.Quality = 95
	opts.TargetKB = 12
	opts.AllowAutoScale = true

	res, err := Export(ExportSource{Image: img}, opts)
	if err != nil {
		t.Fatalf("Export TargetKB failed: %v", err)
	}
	if len(res.Data) > 12*1024 {
		t.Fatalf("TargetKB solver did not meet 12 KB target: got %d B (FloorExceeded=%v, dims=%dx%d)", len(res.Data), res.FloorExceeded, res.Width, res.Height)
	}
}

func TestExportResizeAndFormats(t *testing.T) {
	img := makeTestScreenshot(160, 120)

	// PNG-8 quantize + Lanczos3 resize
	opts := PresetOptions(PresetPngQuant)
	opts.ResizeW = 80
	opts.ResizeH = 60
	opts.ResizeFilter = native.ResizeLanczos3
	res, err := Export(ExportSource{Image: img}, opts)
	if err != nil {
		t.Fatalf("Export PNG-8 resized failed: %v", err)
	}
	if res.Width != 80 || res.Height != 60 {
		t.Fatalf("expected 80x60, got %dx%d", res.Width, res.Height)
	}
	dec, err := png.Decode(bytes.NewReader(res.Data))
	if err != nil {
		t.Fatalf("png.Decode resized PNG-8: %v", err)
	}
	if dec.Bounds().Dx() != 80 || dec.Bounds().Dy() != 60 {
		t.Fatalf("decoded bounds mismatch: %v", dec.Bounds())
	}

	// PDF JPEG mode
	pdfOpts := DefaultExportOptions(FormatPDF)
	pdfOpts.PDFUseJPEG = true
	pdfOpts.Quality = 80
	pdfOpts.PDFDPI = 144
	pdfRes, err := Export(ExportSource{Image: img}, pdfOpts)
	if err != nil {
		t.Fatalf("Export PDF JPEG failed: %v", err)
	}
	if !bytes.HasPrefix(pdfRes.Data, []byte("%PDF-1.4")) || !bytes.Contains(pdfRes.Data, []byte("/DCTDecode")) {
		t.Fatalf("expected DCTDecode PDF stream")
	}
}

func TestWriteFileAtomicWithRecycleBackup(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "sample.png")
	if err := os.WriteFile(dst, []byte("old-content-v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(dst, []byte("new-content-v2"), true); err != nil {
		t.Fatalf("WriteFileAtomic: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new-content-v2" {
		t.Fatalf("expected new-content-v2, got %q", string(got))
	}
	// Ensure no temp files were left behind.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 file in dir, got %d", len(entries))
	}
}
