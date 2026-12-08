//go:build windows

package native

import (
	"bytes"
	"errors"
	"testing"
)

func makeSyntheticRGBA(w, h int) []byte {
	pix := make([]byte, w*h*4)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := (y*w + x) * 4
			if y < h/3 {
				pix[i], pix[i+1], pix[i+2], pix[i+3] = 220, 40, 50, 255
			} else if y < 2*h/3 {
				pix[i], pix[i+1], pix[i+2], pix[i+3] = 30, 140, 230, 255
			} else {
				pix[i], pix[i+1], pix[i+2], pix[i+3] = uint8(x), uint8(y), 120, 200
			}
		}
	}
	return pix
}

func TestNativeExportAndResizeAndPalette(t *testing.T) {
	rgba := makeSyntheticRGBA(128, 96)

	// 1) PNG lossless + oxipng re-optimize
	pngBytes, err := EncodeImageRGBA(rgba, 128, 96, ExportParams{
		Format:        "png",
		Lossless:      true,
		Effort:        3,
		OptimizeAlpha: true,
		MetadataMode:  "privacy",
	}, nil, nil)
	if errors.Is(err, ErrUnavailable) {
		t.Skip("CGO_ENABLED=0 build")
	}
	if err != nil {
		t.Fatalf("EncodeImageRGBA(png): %v", err)
	}
	if !bytes.HasPrefix(pngBytes, []byte{0x89, 'P', 'N', 'G'}) {
		t.Fatalf("invalid PNG signature")
	}

	optBytes, err := OptimizePNG(pngBytes, 4, true, "privacy", 1)
	if err != nil {
		t.Fatalf("OptimizePNG: %v", err)
	}
	if !bytes.HasPrefix(optBytes, []byte{0x89, 'P', 'N', 'G'}) {
		t.Fatalf("invalid optimized PNG signature")
	}

	// 2) WebP VP8L lossless & VP8 lossy
	webpLL, err := EncodeImageRGBA(rgba, 128, 96, ExportParams{
		Format:   "webp",
		Lossless: true,
		Effort:   4,
	}, nil, nil)
	if err != nil {
		t.Fatalf("EncodeImageRGBA(webp lossless): %v", err)
	}
	if !bytes.HasPrefix(webpLL, []byte("RIFF")) {
		t.Fatalf("invalid WebP lossless header")
	}

	webpLossy, err := EncodeImageRGBA(rgba, 128, 96, ExportParams{
		Format:   "webp",
		Lossless: false,
		Quality:  80,
		Effort:   3,
	}, nil, nil)
	if err != nil {
		t.Fatalf("EncodeImageRGBA(webp lossy): %v", err)
	}
	if !bytes.HasPrefix(webpLossy, []byte("RIFF")) {
		t.Fatalf("invalid WebP lossy header")
	}

	// 3) PNG-8 quantize
	png8, err := EncodeImageRGBA(rgba, 128, 96, ExportParams{
		Format:      "png",
		PNGQuantize: true,
		PNGColors:   64,
		PNGDither:   true,
		Effort:      2,
	}, nil, nil)
	if err != nil {
		t.Fatalf("EncodeImageRGBA(png8): %v", err)
	}
	if !bytes.HasPrefix(png8, []byte{0x89, 'P', 'N', 'G'}) {
		t.Fatalf("invalid PNG-8 signature")
	}

	// 4) JPEG 4:4:4 progressive + QOI
	jpg, err := EncodeImageRGBA(rgba, 128, 96, ExportParams{
		Format:      "jpg",
		Quality:     88,
		Chroma444:   true,
		Progressive: true,
		MatteRGB:    [3]uint8{255, 255, 255},
	}, nil, nil)
	if err != nil {
		t.Fatalf("EncodeImageRGBA(jpg): %v", err)
	}
	if len(jpg) < 4 || jpg[0] != 0xFF || jpg[1] != 0xD8 {
		t.Fatalf("invalid JPEG header")
	}

	qoi, err := EncodeImageRGBA(rgba, 128, 96, ExportParams{Format: "qoi"}, nil, nil)
	if err != nil {
		t.Fatalf("EncodeImageRGBA(qoi): %v", err)
	}
	if !bytes.HasPrefix(qoi, []byte("qoif")) {
		t.Fatalf("invalid QOI header")
	}

	// 5) SIMD ResizeRGBA
	resized, err := ResizeRGBA(rgba, 128, 96, 64, 48, ResizeLanczos3)
	if err != nil {
		t.Fatalf("ResizeRGBA: %v", err)
	}
	if len(resized) != 64*48*4 {
		t.Fatalf("unexpected resized byte len: %d", len(resized))
	}

	// 6) DominantPaletteRGBA
	pal, err := DominantPaletteRGBA(rgba, 128, 96, 5)
	if err != nil {
		t.Fatalf("DominantPaletteRGBA: %v", err)
	}
	if len(pal) == 0 || len(pal) > 5 {
		t.Fatalf("unexpected palette len: %d", len(pal))
	}
}
