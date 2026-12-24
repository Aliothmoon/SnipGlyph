//go:build windows

package native

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// benchScreen draws flat panels, one-pixel text-like strokes and a photo-like area, as RGBA.
func benchScreen(w, h int) []byte {
	pix := make([]byte, w*h*4)
	for y := range h {
		for x := range w {
			i := (y*w + x) * 4
			r, g, b := byte(245), byte(246), byte(248)
			switch {
			case x < w/5:
				r, g, b = 32, 36, 44
			case x > w*3/5 && y > h/2:
				fx, fy := float64(x), float64(y)
				r = byte(128 + 90*math.Sin(fx/37)*math.Cos(fy/53) + float64((x*7+y*13)%9))
				g = byte(128 + 80*math.Sin(fx/61+fy/47) + float64((x*3+y*11)%7))
				b = byte(128 + 70*math.Cos(fx/29-fy/71) + float64((x*5+y*17)%5))
			case y%22 < 13 && (x*x/7+y*31+x/9)%5 < 2:
				r, g, b = 28, 28, 32
			}
			pix[i], pix[i+1], pix[i+2], pix[i+3] = r, g, b, 255
		}
	}
	return pix
}

func benchBGRA(w, h, shift int) []byte {
	pix := benchScreen(w, h)
	for i := 0; i < len(pix); i += 4 {
		pix[i], pix[i+2] = pix[i+2], pix[i]
	}
	for y := h / 4; y < h/2; y++ {
		for x := w/4 + shift; x < w/2+shift && x < w; x++ {
			i := (y*w + x) * 4
			pix[i], pix[i+1], pix[i+2] = byte(x), byte(y), byte(x+y)
		}
	}
	return pix
}

func BenchmarkDecode1080p(b *testing.B) {
	const w, h = 1920, 1080
	rgba := benchScreen(w, h)
	for _, c := range []struct {
		name   string
		params ExportParams
	}{
		{"png", ExportParams{Format: "png", Lossless: true, Effort: 1}},
		{"jpg", ExportParams{Format: "jpg", Quality: 90}},
		{"webp-lossy", ExportParams{Format: "webp", Quality: 85, Effort: 2}},
		{"webp-lossless", ExportParams{Format: "webp", Lossless: true, Effort: 1}},
		{"tiff", ExportParams{Format: "tiff"}},
		{"qoi", ExportParams{Format: "qoi"}},
	} {
		data, err := EncodeImageRGBA(rgba, w, h, c.params, nil, nil)
		if err != nil {
			b.Fatal(c.name, err)
		}
		b.Run(c.name, func(b *testing.B) { benchDecode(b, data, 0) })
		if c.name == "png" {
			b.Run("png-thumb256", func(b *testing.B) { benchDecode(b, data, 256) })
		}
	}
}

func benchDecode(b *testing.B, data []byte, maxDim uint32) {
	for b.Loop() {
		if _, _, _, err := DecodeImageBGRA(data, maxDim, 0); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkDecodeFiles decodes every file in SNIPGLYPH_BENCH_IMAGES.
func BenchmarkDecodeFiles(b *testing.B) {
	files, _ := filepath.Glob(filepath.Join(os.Getenv("SNIPGLYPH_BENCH_IMAGES"), "*.*"))
	if os.Getenv("SNIPGLYPH_BENCH_IMAGES") == "" || len(files) == 0 {
		b.Skip("SNIPGLYPH_BENCH_IMAGES is not set")
	}
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(filepath.Base(path), func(b *testing.B) { benchDecode(b, data, 0) })
	}
}

func BenchmarkEncode1080p(b *testing.B) {
	const w, h = 1920, 1080
	rgba := benchScreen(w, h)
	for _, c := range []struct {
		name   string
		params ExportParams
	}{
		{"png-1", ExportParams{Format: "png", Lossless: true, Effort: 1}},
		{"png8", ExportParams{Format: "png", PNGQuantize: true, PNGDither: true, Effort: 1}},
		{"jpg", ExportParams{Format: "jpg", Quality: 90}},
		{"webp-lossy", ExportParams{Format: "webp", Quality: 85, Effort: 2}},
		{"webp-lossless", ExportParams{Format: "webp", Lossless: true, Effort: 1}},
	} {
		b.Run(c.name, func(b *testing.B) {
			for b.Loop() {
				out, err := EncodeImageRGBA(rgba, w, h, c.params, nil, nil)
				if err != nil {
					b.Fatal(err)
				}
				b.ReportMetric(float64(len(out)), "bytes")
			}
		})
	}
}

func BenchmarkEncodePNGFast1080p(b *testing.B) {
	const w, h = 1920, 1080
	img := &image.RGBA{Pix: benchScreen(w, h), Stride: w * 4, Rect: image.Rect(0, 0, w, h)}
	for _, level := range []int{1, 4, 6} {
		b.Run(fmt.Sprintf("level%d", level), func(b *testing.B) {
			for b.Loop() {
				out, err := EncodePNG(img.Pix, w, h, img.Stride, false, level)
				if err != nil {
					b.Fatal(err)
				}
				b.ReportMetric(float64(len(out)), "bytes")
			}
		})
	}
	b.Run("go", func(b *testing.B) {
		for b.Loop() {
			var out bytes.Buffer
			if err := png.Encode(&out, img); err != nil {
				b.Fatal(err)
			}
			b.ReportMetric(float64(out.Len()), "bytes")
		}
	})
}

func BenchmarkEncodeWebPFast1080p(b *testing.B) {
	const w, h = 1920, 1080
	bgra := benchBGRA(w, h, 0)
	for _, quality := range []int{85, 100} {
		b.Run(map[int]string{85: "lossy", 100: "lossless"}[quality], func(b *testing.B) {
			for b.Loop() {
				out, err := EncodeWebPBGRA(bgra, w, h, quality, nil)
				if err != nil {
					b.Fatal(err)
				}
				b.ReportMetric(float64(len(out)), "bytes")
			}
		})
	}
}

func BenchmarkGIF720pTenFrames(b *testing.B) {
	const w, h = 1280, 720
	var frames [10][]byte
	for i := range frames {
		frames[i] = benchBGRA(w, h, i*12)
	}
	for b.Loop() {
		enc, err := NewGIFEncoder(w, h, 0)
		if err != nil {
			b.Fatal(err)
		}
		for _, f := range frames {
			if err := enc.AddFrameBGRA(f, 5); err != nil {
				b.Fatal(err)
			}
		}
		out, err := enc.Finish()
		if err != nil {
			b.Fatal(err)
		}
		b.ReportMetric(float64(len(out)), "bytes")
	}
}

func BenchmarkResize4KTo1080p(b *testing.B) {
	rgba := benchScreen(3840, 2160)
	for _, c := range []struct {
		name   string
		filter ResizeFilter
	}{{"lanczos3", ResizeLanczos3}, {"bilinear", ResizeBilinear}} {
		b.Run(c.name, func(b *testing.B) {
			for b.Loop() {
				if _, err := ResizeRGBA(rgba, 3840, 2160, 1920, 1080, c.filter); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkBarcodeMiss1080p(b *testing.B) {
	bgra := benchBGRA(1920, 1080, 0)
	for b.Loop() {
		_, _ = DecodeBarcodesBGRA(bgra, 1920, 1080, false)
	}
}

func BenchmarkMarkdownRender(b *testing.B) {
	md := "# 标题\n\n正文 text with **bold**, `code` and a [link](https://example.com).\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n- one\n- two\n"
	for b.Loop() {
		s, err := NewHTMLSession(md, true, 640, 1, false)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := s.RenderBGRA(640, 480, 0); err != nil {
			b.Fatal(err)
		}
		s.Close()
	}
}

func BenchmarkSVG(b *testing.B) {
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="800" height="600"><defs><linearGradient id="g"><stop offset="0" stop-color="#f00"/><stop offset="1" stop-color="#00f"/></linearGradient></defs><rect width="800" height="600" fill="url(#g)"/><g stroke="#fff" stroke-width="3" fill="none"><path d="M10 80 C 40 10, 65 10, 95 80 S 150 150, 780 580"/><circle cx="400" cy="300" r="200"/></g></svg>`)
	for b.Loop() {
		if _, err := SVGToBGRA(svg, 800, 600, 1); err != nil {
			b.Fatal(err)
		}
	}
}
