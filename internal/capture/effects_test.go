package capture

import (
	"image"
	"image/color"
	"testing"
)

func TestEffectsAndMasks(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 40, 40))
	for y := 0; y < 40; y++ {
		for x := 0; x < 40; x++ {
			img.SetNRGBA(x, y, color.NRGBA{20, 120, 240, 255})
		}
	}

	// Rounded corners make (0,0) transparent while keeping center opaque.
	rounded := ApplyEffects(img, EffectOptions{CornerRadius: 12})
	if rounded.NRGBAAt(0, 0).A != 0 {
		t.Fatalf("expected corner (0,0) transparent, got A=%d", rounded.NRGBAAt(0, 0).A)
	}
	if rounded.NRGBAAt(20, 20).A != 255 {
		t.Fatalf("expected center opaque, got A=%d", rounded.NRGBAAt(20, 20).A)
	}

	// Drop shadow expands canvas and leaves center opaque.
	shadowed := ApplyEffects(img, EffectOptions{
		CornerRadius:    8,
		Effect:          EffectShadow,
		EffectIntensity: 24,
		EffectColor:     color.NRGBA{0, 0, 0, 160},
	})
	if shadowed.Bounds().Dx() <= 40 || shadowed.Bounds().Dy() <= 40 {
		t.Fatalf("expected shadowed image larger than 40x40, got %v", shadowed.Bounds())
	}

	// HDPI downscale 200% -> 100% halves dimensions.
	scaled := ApplyEffects(img, EffectOptions{SourceScalePct: 200, TargetScalePct: 100})
	if scaled.Bounds().Dx() != 20 || scaled.Bounds().Dy() != 20 {
		t.Fatalf("expected 20x20 after 200->100 downscale, got %v", scaled.Bounds())
	}

	// Polygon boolean union + subtract mask.
	outer := []PointF{{0, 0}, {40, 0}, {40, 40}, {0, 40}}
	hole := []PointF{{10, 10}, {30, 10}, {30, 30}, {10, 30}}
	masked := cloneNRGBA(img)
	ApplyPolygonMask(masked, [][]PointF{outer, hole}, []bool{false, true})
	if masked.NRGBAAt(20, 20).A != 0 {
		t.Fatalf("expected subtracted hole transparent")
	}
	if masked.NRGBAAt(5, 5).A != 255 {
		t.Fatalf("expected outer ring opaque")
	}
}

func TestHistoryRings(t *testing.T) {
	h := NewHistory(2, 2)
	h.PushRect(Rect{0, 0, 10, 10})
	h.PushRect(Rect{10, 10, 20, 20})
	h.PushRect(Rect{20, 20, 30, 30})
	rects := h.Rects()
	if len(rects) != 2 || rects[0].Left != 10 || rects[1].Left != 20 {
		t.Fatalf("unexpected rect ring: %+v", rects)
	}
	h.ClearRects()
	if len(h.Rects()) != 0 {
		t.Fatalf("expected empty rects after clear")
	}
}
