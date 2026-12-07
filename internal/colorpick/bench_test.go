package colorpick

import (
	"image/color"
	"testing"
)

func BenchmarkFormatHex(b *testing.B) {
	c := color.NRGBA{R: 0x04, G: 0x85, B: 0xF7, A: 0xFF}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Format("#%Rex%Grx%Blx", c)
	}
}

func BenchmarkNearestCSSName(b *testing.B) {
	c := color.NRGBA{R: 0x1E, G: 0x90, B: 0xFF, A: 0xFF}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = NearestCSSName(c.R, c.G, c.B)
	}
}
