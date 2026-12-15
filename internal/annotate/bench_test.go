package annotate

import (
	"image"
	"math"
	"testing"
)

func makeTestCanvas(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		row := img.Pix[y*img.Stride:]
		for x := 0; x < w; x++ {
			o := x * 4
			row[o] = byte((x*5 + y) & 0xFF)
			row[o+1] = byte((y*7 + x*2) & 0xFF)
			row[o+2] = byte((x ^ y) & 0xFF)
			row[o+3] = 255
		}
	}
	return img
}

func makeBrushPoints(n int, w, h float32) []Pt {
	pts := make([]Pt, n)
	for i := 0; i < n; i++ {
		t := float32(i) / float32(max(1, n-1))
		pts[i] = Pt{
			X: 80 + t*(w-160),
			Y: 80 + t*(h-160) + float32(math.Sin(float64(t)*12))*35,
		}
	}
	return pts
}

func BenchmarkEraserBrush_720p(b *testing.B) {
	base := makeTestCanvas(1280, 720)
	doc := NewDocument()
	doc.Items = append(doc.Items,
		&Item{
			ID:          1,
			Tool:        ToolGeometry,
			GeoShape:    ShapeRect,
			Rect:        RectF{X: 60, Y: 60, W: 1100, H: 600},
			Color:       Color{R: 232, G: 39, B: 39, A: 255},
			Opacity:     1,
			Filled:      true,
			StrokeWidth: 4,
		},
		&Item{
			ID:          2,
			Tool:        ToolEraser,
			EraserBrush: true,
			StrokeWidth: 28,
			Points:      makeBrushPoints(80, 1280, 720),
		},
	)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Composite(base, doc, RenderOptions{})
	}
}

func BenchmarkMosaicBrush_720p(b *testing.B) {
	base := makeTestCanvas(1280, 720)
	doc := NewDocument()
	doc.Items = append(doc.Items, &Item{
		ID:             1,
		Tool:           ToolMosaic,
		MosaicBrush:    true,
		MosaicMode:     MosaicPixelate,
		MosaicStrength: 14,
		StrokeWidth:    30,
		Points:         makeBrushPoints(80, 1280, 720),
	})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Composite(base, doc, RenderOptions{})
	}
}

func BenchmarkBlurMosaicRect_720p(b *testing.B) {
	base := makeTestCanvas(1280, 720)
	doc := NewDocument()
	doc.Items = append(doc.Items, &Item{
		ID:             1,
		Tool:           ToolMosaic,
		MosaicBrush:    false,
		MosaicMode:     MosaicBlur,
		MosaicStrength: 16,
		Rect:           RectF{X: 160, Y: 120, W: 640, H: 420},
	})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Composite(base, doc, RenderOptions{})
	}
}

func BenchmarkCompositeMultiLayer_1080p(b *testing.B) {
	base := makeTestCanvas(1920, 1080)
	doc := NewDocument()
	doc.SpotlightOpacity = 0.45
	doc.Items = []*Item{
		{
			ID:          1,
			Tool:        ToolGeometry,
			GeoShape:    ShapeRect,
			Rect:        RectF{X: 120, Y: 100, W: 540, H: 320},
			CornerRad:   12,
			StrokeWidth: 4,
			Color:       Color{R: 232, G: 39, B: 39, A: 255},
			Opacity:     1,
		},
		{
			ID:          2,
			Tool:        ToolArrow,
			ArrowShape:  ArrowStraight,
			Start:       Pt{X: 200, Y: 820},
			End:         Pt{X: 1450, Y: 260},
			StrokeWidth: 5,
			Color:       Color{R: 4, G: 133, B: 247, A: 255},
			Opacity:     1,
		},
		{
			ID:          3,
			Tool:        ToolPencil,
			StrokeWidth: 4,
			Color:       Color{R: 34, G: 180, B: 75, A: 255},
			Opacity:     1,
			Points:      makeBrushPoints(90, 1920, 1080),
		},
		{
			ID:          4,
			Tool:        ToolMagnifier,
			MagShape:    ShapeEllipse,
			MagZoom:     2.0,
			Rect:        RectF{X: 1200, Y: 540, W: 240, H: 240},
			LensCenter:  Pt{X: 1320, Y: 660},
			Start:       Pt{X: 800, Y: 400},
			Color:       Color{R: 4, G: 133, B: 247, A: 255},
			StrokeWidth: 3,
		},
		{
			ID:        5,
			Tool:      ToolSpotlight,
			Rect:      RectF{X: 300, Y: 200, W: 700, H: 460},
			CornerRad: 10,
		},
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Composite(base, doc, RenderOptions{})
	}
}

func BenchmarkCompositeMultiLayer_1080p_PreviewDrag(b *testing.B) {
	smallBase := makeTestCanvas(960, 540)
	doc := NewDocument()
	doc.SpotlightOpacity = 0.45
	doc.Items = []*Item{
		{
			ID:          1,
			Tool:        ToolGeometry,
			GeoShape:    ShapeRect,
			Rect:        RectF{X: 120, Y: 100, W: 540, H: 320},
			CornerRad:   12,
			StrokeWidth: 4,
			Color:       Color{R: 232, G: 39, B: 39, A: 255},
			Opacity:     1,
		},
		{
			ID:          2,
			Tool:        ToolArrow,
			ArrowShape:  ArrowStraight,
			Start:       Pt{X: 200, Y: 820},
			End:         Pt{X: 1450, Y: 260},
			StrokeWidth: 5,
			Color:       Color{R: 4, G: 133, B: 247, A: 245},
			Opacity:     1,
		},
		{
			ID:          3,
			Tool:        ToolPencil,
			StrokeWidth: 4,
			Color:       Color{R: 34, G: 180, B: 75, A: 255},
			Opacity:     1,
			Points:      makeBrushPoints(90, 1920, 1080),
		},
		{
			ID:          4,
			Tool:        ToolMagnifier,
			MagShape:    ShapeEllipse,
			MagZoom:     2.0,
			Rect:        RectF{X: 1200, Y: 540, W: 240, H: 240},
			LensCenter:  Pt{X: 1320, Y: 660},
			Start:       Pt{X: 800, Y: 400},
			Color:       Color{R: 4, G: 133, B: 247, A: 255},
			StrokeWidth: 3,
		},
		{
			ID:        5,
			Tool:      ToolSpotlight,
			Rect:      RectF{X: 300, Y: 200, W: 700, H: 460},
			CornerRad: 10,
		},
	}
	var dst *image.NRGBA
	dst = CompositeScaledInto(dst, smallBase, doc, 0.5, 0.5, RenderOptions{})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		dst = CompositeScaledInto(dst, smallBase, doc, 0.5, 0.5, RenderOptions{})
	}
}
