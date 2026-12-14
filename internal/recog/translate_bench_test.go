package recog

import (
	"bytes"
	"image"
	"testing"

	"SnipGlyph/internal/ai"
)

func BenchmarkRenderTranslatedImage_Full20Blocks(b *testing.B) {
	src := image.NewNRGBA(image.Rect(0, 0, 1920, 1080))
	for i := 0; i < len(src.Pix); i += 4 {
		src.Pix[i], src.Pix[i+1], src.Pix[i+2], src.Pix[i+3] = 245, 246, 248, 255
	}
	blocks := make([]ai.TranslateBlock, 20)
	for i := range blocks {
		y := 20 + i*50
		blocks[i] = ai.TranslateBlock{
			Box:        image.Rect(40, y, 520, y+34),
			Source:     "Original source line",
			Translated: "这是一个用于压测原位翻译重绘耗时的中文句子示例",
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out := RenderTranslatedImage(src, blocks, "")
		if out == nil {
			b.Fatal("nil")
		}
	}
}

func BenchmarkRenderTranslatedBlock_SingleEdit(b *testing.B) {
	src := image.NewNRGBA(image.Rect(0, 0, 1920, 1080))
	for i := 0; i < len(src.Pix); i += 4 {
		src.Pix[i], src.Pix[i+1], src.Pix[i+2], src.Pix[i+3] = 245, 246, 248, 255
	}
	blocks := make([]ai.TranslateBlock, 20)
	for i := range blocks {
		y := 20 + i*50
		blocks[i] = ai.TranslateBlock{
			Box:        image.Rect(40, y, 520, y+34),
			Source:     "Original source line",
			Translated: "这是一个用于压测原位翻译重绘耗时的中文句子示例",
		}
	}
	dst := RenderTranslatedImage(src, blocks, "")
	edited := blocks[5]
	edited.Translated = "修改后的单行译文内容测试"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		dst = RenderTranslatedBlock(dst, src, edited, "")
	}
}

func TestRenderTranslatedBlockMatchesFullAndRestoresOnClear(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 240, 120))
	for y := 0; y < 120; y++ {
		for x := 0; x < 240; x++ {
			o := y*src.Stride + x*4
			src.Pix[o], src.Pix[o+1], src.Pix[o+2], src.Pix[o+3] = uint8(x), uint8(y), 200, 255
		}
	}
	blocks := []ai.TranslateBlock{
		{Box: image.Rect(10, 10, 110, 44), Source: "A", Translated: "第一块"},
		{Box: image.Rect(10, 60, 110, 94), Source: "B", Translated: "第二块"},
	}
	dst := RenderTranslatedImage(src, blocks, "")
	blocks[1].Translated = "更新后的第二块"
	dst = RenderTranslatedBlock(dst, src, blocks[1], "")
	want := RenderTranslatedImage(src, blocks, "")
	if !bytes.Equal(dst.Pix, want.Pix) {
		t.Fatal("RenderTranslatedBlock pixel output diverged from RenderTranslatedImage")
	}

	// Clearing the block must restore exact source pixels inside its padded box.
	blocks[1].Translated = ""
	dst = RenderTranslatedBlock(dst, src, blocks[1], "")
	wantCleared := RenderTranslatedImage(src, blocks, "")
	if !bytes.Equal(dst.Pix, wantCleared.Pix) {
		t.Fatal("cleared RenderTranslatedBlock did not restore source pixels")
	}
}
