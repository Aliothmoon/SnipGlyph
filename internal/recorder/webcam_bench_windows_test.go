//go:build windows

package recorder

import (
	"image/color"
	"testing"
)

func BenchmarkBGRXToNRGBA_1080p(b *testing.B) {
	const w, h = 1920, 1080
	raw := make([]byte, w*h*4)
	for i := range raw {
		raw[i] = byte(i * 19)
	}
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img := bgrxToNRGBA(raw, w, h, w*4)
		if img == nil {
			b.Fatal("nil")
		}
	}
}

func BenchmarkDrawWebcamOverlay_Circle320(b *testing.B) {
	dst := makeBenchFrame(1920, 1080, 1)
	cam := makeBenchFrame(1280, 720, 2)
	wc := WebcamConfig{
		Enabled:     true,
		X:           1560,
		Y:           720,
		Width:       320,
		Height:      320,
		Circle:      true,
		MirrorH:     true,
		BorderWidth: 3,
		BorderColor: color.NRGBA{255, 255, 255, 220},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		drawWebcamOverlay(dst, cam, wc)
	}
}

func BenchmarkBGRXToNRGBAInto_1080p(b *testing.B) {
	const w, h = 1920, 1080
	raw := make([]byte, w*h*4)
	for i := range raw {
		raw[i] = byte(i * 19)
	}
	dst := bgrxToNRGBAInto(nil, raw, w, h, w*4)
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		dst = bgrxToNRGBAInto(dst, raw, w, h, w*4)
	}
}
