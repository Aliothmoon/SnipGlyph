//go:build windows

package gfx

import (
	"testing"

	"SnipGlyph/internal/gfx/com"
)

func BenchmarkNewBitmapFromNRGBA_1080p(b *testing.B) {
	dev, err := NewDevice(true)
	if err != nil {
		b.Skip("D3D11 WARP unavailable:", err)
	}
	defer dev.Close()

	dc, err := dev.D2DDev.CreateDeviceContext(com.D2D1_DEVICE_CONTEXT_OPTIONS_NONE)
	if err != nil {
		b.Fatal(err)
	}
	defer com.Release(&dc)

	surf := &Surface{dev: dev, dc: dc, widthPx: 1920, heightPx: 1080, dpi: 96}
	nrgba := make([]byte, 1920*1080*4)
	for i := 0; i < len(nrgba); i += 4 {
		nrgba[i] = 40
		nrgba[i+1] = 130
		nrgba[i+2] = 240
		nrgba[i+3] = 255
	}
	b.SetBytes(int64(len(nrgba)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		bmp, err := surf.NewBitmapFromNRGBA(1920, 1080, nrgba)
		if err != nil {
			b.Fatal(err)
		}
		com.Release(&bmp)
	}
}

func BenchmarkMeasureText_UIFrame(b *testing.B) {
	dev, err := NewDevice(true)
	if err != nil {
		b.Skip("D3D11 WARP unavailable:", err)
	}
	defer dev.Close()

	labels := []string{
		"剪贴板历史", "历史记录", "截图翻译", "应用设置", "保存图片 (Ctrl+S)",
		"置顶贴图 (F3)", "复制纯文本", "1920 × 1080 px", "压缩质量: 无损", "导出 MP4",
		"高亮边框", "自动打码", "长截图拼接", "开始录制", "清理记录",
	}
	style := TextStyle{Family: "Segoe UI", Size: 13, Weight: 400, Ellipsis: true}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, lbl := range labels {
			_, _ = dev.MeasureText(lbl, style, 220, 28)
		}
	}
}

func BenchmarkUpdateBitmapFromNRGBA_1080p(b *testing.B) {
	dev, err := NewDevice(true)
	if err != nil {
		b.Skip("D3D11 WARP unavailable:", err)
	}
	defer dev.Close()

	dc, err := dev.D2DDev.CreateDeviceContext(com.D2D1_DEVICE_CONTEXT_OPTIONS_NONE)
	if err != nil {
		b.Fatal(err)
	}
	defer com.Release(&dc)

	surf := &Surface{dev: dev, dc: dc, widthPx: 1920, heightPx: 1080, dpi: 96}
	nrgba := make([]byte, 1920*1080*4)
	for i := 0; i < len(nrgba); i += 4 {
		nrgba[i] = 40
		nrgba[i+1] = 130
		nrgba[i+2] = 240
		nrgba[i+3] = 255
	}
	var bmp *com.ID2D1Bitmap1
	defer com.Release(&bmp)
	if err := surf.UpdateBitmapFromNRGBA(&bmp, 1920, 1080, 1920*4, nrgba); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(nrgba)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := surf.UpdateBitmapFromNRGBA(&bmp, 1920, 1080, 1920*4, nrgba); err != nil {
			b.Fatal(err)
		}
	}
}
