package save

import (
	"image"
	"testing"
)

func makePDFBenchPages(n, w, h int) []*image.NRGBA {
	pages := make([]*image.NRGBA, n)
	for p := 0; p < n; p++ {
		img := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			row := img.Pix[y*img.Stride:]
			for x := 0; x < w; x++ {
				o := x * 4
				row[o] = uint8((x + p*17) & 0xff)
				row[o+1] = uint8((y + p*31) & 0xff)
				row[o+2] = uint8(((x ^ y) + p*13) & 0xff)
				row[o+3] = 255
			}
		}
		pages[p] = img
	}
	return pages
}

func BenchmarkEncodeMultiPagePDF_Flate_10Pages(b *testing.B) {
	pages := makePDFBenchPages(10, 800, 600)
	opts := DefaultPDFLayoutOptions()
	opts.UseJPEG = false
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, err := EncodeMultiPagePDF(pages, opts)
		if err != nil || len(out) == 0 {
			b.Fatalf("EncodeMultiPagePDF: %v", err)
		}
	}
}

func BenchmarkEncodeMultiPagePDF_JPEG_10Pages(b *testing.B) {
	pages := makePDFBenchPages(10, 800, 600)
	opts := DefaultPDFLayoutOptions()
	opts.UseJPEG = true
	opts.JPEGQuality = 85
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, err := EncodeMultiPagePDF(pages, opts)
		if err != nil || len(out) == 0 {
			b.Fatalf("EncodeMultiPagePDF: %v", err)
		}
	}
}
