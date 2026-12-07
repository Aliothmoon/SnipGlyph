package winclip

import (
	"image"
	"testing"
)

func BenchmarkEncodeDIB_1080p(b *testing.B) {
	const w, h = 1920, 1080
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i] = byte(i & 0xFF)
		img.Pix[i+1] = byte((i >> 2) & 0xFF)
		img.Pix[i+2] = byte((i >> 4) & 0xFF)
		img.Pix[i+3] = 255
	}
	b.SetBytes(int64(len(img.Pix)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = EncodeDIB(img)
	}
}
