package recorder

import (
	"image"
	"testing"
)

func makeBenchFrame(w, h, seed int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		row := img.Pix[y*img.Stride:]
		for x := 0; x < w; x++ {
			o := x * 4
			row[o] = byte(((x >> 2) + seed) & 0xFF)
			row[o+1] = byte(((y >> 2) + seed*3) & 0xFF)
			row[o+2] = byte((((x + y) >> 3) + seed*5) & 0xFF)
			row[o+3] = 255
		}
	}
	return img
}

func BenchmarkArchiveAppendRead_720p(b *testing.B) {
	dir := b.TempDir()
	arch, err := CreateArchive(dir, 1280, 720, 30)
	if err != nil {
		b.Fatal(err)
	}
	defer arch.Cleanup()
	_ = arch.PinReader()
	defer arch.UnpinReader()

	fr := makeBenchFrame(1280, 720, 7)
	var dst *image.NRGBA
	b.SetBytes(int64(len(fr.Pix)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := arch.AppendFrame(int64(i*33), fr); err != nil {
			b.Fatal(err)
		}
		if _, _, err := arch.ReadFrameInto(i, dst); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRenderFrameOverlay_1080p(b *testing.B) {
	src := makeBenchFrame(1920, 1080, 3)
	events := make([]InputEvent, 0, 500)
	for i := 0; i < 450; i++ {
		ts := int64(i * 20)
		events = append(events, InputEvent{
			TimestampMs: ts,
			Kind:        EventMouseMove,
			X:           200 + (i*3)%1400,
			Y:           150 + (i*2)%750,
		})
		if i%45 == 0 {
			events = append(events, InputEvent{
				TimestampMs: ts + 5,
				Kind:        EventMouseDown,
				X:           200 + (i*3)%1400,
				Y:           150 + (i*2)%750,
				Button:      1,
			})
		}
		if i%60 == 0 {
			events = append(events, InputEvent{
				TimestampMs: ts + 10,
				Kind:        EventKeyDown,
				KeyLabel:    "Ctrl+S",
				KeyCat:      KeyCatCombo,
			})
		}
	}
	edit := DefaultEditParams(9000)
	edit.Crop = CropInsets{Left: 24, Top: 24, Right: 24, Bottom: 24}
	edit.Overlay.Progress = ProgressBar

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = RenderFrame(src, 4520, 9000, events, edit, nil)
	}
}

func BenchmarkNRGBAToNV12_1080p(b *testing.B) {
	const w, h = 1920, 1080
	src := makeBenchFrame(w, h, 11)
	dst := make([]byte, w*h*3/2)
	b.SetBytes(int64(len(src.Pix)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		nrgbaToNV12(dst, w, h, src)
	}
}
