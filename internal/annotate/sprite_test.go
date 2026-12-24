package annotate

import (
	"bytes"
	"image"
	"math/rand/v2"
	"testing"
	"time"
)

func TestSpriteDrawsWhatTheFullRasterDraws(t *testing.T) {
	const w, h = 37, 23
	rnd := rand.New(rand.NewPCG(1, 2))
	ras := make([]byte, w*h*4)
	for i := 0; i < len(ras); i += 4 {
		if a := []int{0, 0, 0, 255, rnd.IntN(256)}[rnd.IntN(5)]; a > 0 {
			ras[i], ras[i+1], ras[i+2], ras[i+3] = byte(rnd.IntN(a+1)), byte(rnd.IntN(a+1)), byte(rnd.IntN(a+1)), byte(a)
		}
	}
	base := image.NewNRGBA(image.Rect(0, 0, 50, 40))
	for i := range base.Pix {
		base.Pix[i] = byte(rnd.IntN(256))
		if i%4 == 3 && i%8 == 3 {
			base.Pix[i] = 255
		}
	}
	s := newSprite(ras, w, h)
	for _, at := range []image.Point{{}, {5, 7}, {-10, -9}, {30, 30}, {-w, 0}, {0, 40}, {60, -60}} {
		got, want := image.NewNRGBA(base.Rect), image.NewNRGBA(base.Rect)
		copy(got.Pix, base.Pix)
		copy(want.Pix, base.Pix)
		s.draw(got, at.X, at.Y)
		for i := 0; i < len(ras); i += 4 {
			p := at.Add(image.Pt(i/4%w, i/4/w))
			if ras[i+3] != 0 && p.In(base.Rect) {
				blendRun(want, p.X, p.Y, ras[i:i+4])
			}
		}
		if !bytes.Equal(got.Pix, want.Pix) {
			t.Errorf("sprite at %v differs from its raster", at)
		}
	}
}

func BenchmarkCompositeTextAndWatermark_1080p(b *testing.B) {
	base := makeTestCanvas(1920, 1080)
	doc := NewDocument()
	doc.Watermark = &WatermarkSpec{Text: "SnipGlyph 水印", Position: WatermarkTile, FontSize: 22, Opacity: 30, Spacing: 20}
	doc.Items = []*Item{{
		ID:       1,
		Tool:     ToolText,
		Text:     "The quick brown fox jumps over the lazy dog\n敏捷的棕色狐狸跳过了懒狗，然后又跳了回来",
		Rect:     RectF{X: 200, Y: 300, W: 800, H: 90},
		FontSize: 32,
		Color:    Color{R: 232, G: 39, B: 39, A: 255},
		Opacity:  1,
	}}
	opts := RenderOptions{IncludeWatermark: true, Now: time.Unix(0, 0)}
	var out *image.NRGBA
	for b.Loop() {
		out = CompositeInto(out, base, doc, opts)
	}
}
