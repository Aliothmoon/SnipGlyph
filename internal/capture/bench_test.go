package capture

import (
	"image"
	"image/color"
	"math"
	"testing"
)

func makeSyntheticBGRA(w, h int) []byte {
	buf := make([]byte, w*h*4)
	for i := 0; i < len(buf); i += 4 {
		px := i >> 2
		buf[i] = byte(px & 0xFF)
		buf[i+1] = byte((px >> 3) & 0xFF)
		buf[i+2] = byte((px >> 6) & 0xFF)
		buf[i+3] = 255
	}
	return buf
}

func makeSyntheticNRGBA(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		px := i >> 2
		img.Pix[i] = byte((px * 3) & 0xFF)
		img.Pix[i+1] = byte((px * 7) & 0xFF)
		img.Pix[i+2] = byte((px * 11) & 0xFF)
		img.Pix[i+3] = 255
	}
	return img
}

func BenchmarkBGRAToNRGBA_1080p(b *testing.B) {
	const w, h = 1920, 1080
	src := makeSyntheticBGRA(w, h)
	b.SetBytes(int64(len(src)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = BGRAToNRGBA(src, w, h, true)
	}
}

func BenchmarkNRGBAToBGRA_1080p(b *testing.B) {
	const w, h = 1920, 1080
	img := makeSyntheticNRGBA(w, h)
	b.SetBytes(int64(len(img.Pix)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = NRGBAToBGRA(img)
	}
}

func BenchmarkDarken_1080p(b *testing.B) {
	const w, h = 1920, 1080
	src := makeSyntheticBGRA(w, h)
	dst := make([]byte, len(src))
	b.SetBytes(int64(len(src)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		darken(dst, src)
	}
}

func BenchmarkApplyDropShadow_720p(b *testing.B) {
	src := makeSyntheticNRGBA(1280, 720)
	opts := EffectOptions{
		CornerRadius:    12,
		Effect:          EffectShadow,
		EffectIntensity: 48,
		EffectColor:     color.NRGBA{A: 140},
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = ApplyEffects(src, opts)
	}
}

func BenchmarkApplyPolygonMask_Lasso720p(b *testing.B) {
	const w, h = 1280, 720
	base := makeSyntheticNRGBA(w, h)
	work := image.NewNRGBA(base.Bounds())
	rawPts := make([]PointF, 120)
	for i := range rawPts {
		ang := float64(i) * 2 * math.Pi / float64(len(rawPts))
		r := 260 + 40*math.Sin(ang*5)
		rawPts[i] = PointF{
			X: float64(w)/2 + r*math.Cos(ang),
			Y: float64(h)/2 + r*0.75*math.Sin(ang),
		}
	}
	poly := RoundPolygonCorners(rawPts, 4)
	polys := [][]PointF{poly}
	sub := []bool{false}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		copy(work.Pix, base.Pix)
		ApplyPolygonMask(work, polys, sub)
	}
}
