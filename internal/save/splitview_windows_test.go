//go:build windows

package save

import (
	"image"
	"math"
	"testing"

	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/imgcodec"
)

// A small capture fits at 1:1 physical pixels when NoUpscale is set, maps view points back
// to its pixels, follows the view's size until zoomed by hand, then keeps the zoom.
func TestSplitCompareViewFitAndMapping(t *testing.T) {
	const dpi = 144 // 150%: one image pixel is 2/3 DIP at 1:1
	v := NewSplitCompareView()
	v.NoUpscale = true
	v.SetBefore(imgcodec.FromNRGBA(image.NewNRGBA(image.Rect(0, 0, 300, 150))))
	v.Bounds = gfx.Rect{X: 10, Y: 20, W: 800, H: 600}
	v.Fit(dpi)
	if z := v.ZoomPercent(); z != 100 {
		t.Fatalf("fit zoom %d%%, want 100%% (no upscaling of a small capture)", z)
	}
	r := v.ImageRect(image.Rect(0, 0, 300, 150), dpi)
	if math.Abs(float64(r.W-200)) > 0.01 || math.Abs(float64(r.H-100)) > 0.01 {
		t.Fatalf("image shown %v × %v DIP, want 200 × 100", r.W, r.H)
	}
	if x, y, ok := v.ImagePoint(r.X+r.W/2, r.Y+r.H/2, dpi); !ok || math.Abs(float64(x-150)) > 0.01 || math.Abs(float64(y-75)) > 0.01 {
		t.Fatalf("centre maps to (%v, %v) ok=%v, want (150, 75)", x, y, ok)
	}
	if _, _, ok := v.ImagePoint(r.X-5, r.Y, dpi); ok {
		t.Fatal("a point left of the image mapped onto it")
	}

	// Without NoUpscale the same capture fills the view.
	big := NewSplitCompareView()
	big.SetBefore(imgcodec.FromNRGBA(image.NewNRGBA(image.Rect(0, 0, 300, 150))))
	big.Bounds = v.Bounds
	big.Fit(dpi)
	if big.ZoomPercent() <= 100 {
		t.Fatalf("plain fit zoom %d%%, want it enlarged", big.ZoomPercent())
	}

	// The wheel zooms around the pointer and marks the zoom as the user's.
	c, d := v.HandleEvent(nil, host.Event{Kind: host.EventMouseWheel, WheelDelta: 120, X: r.X + r.W/2, Y: r.Y + r.H/2}, dpi)
	if !c || !d || v.ZoomPercent() <= 100 || !v.userZoomed {
		t.Fatalf("wheel: consumed=%v dirty=%v zoom=%d%% userZoomed=%v", c, d, v.ZoomPercent(), v.userZoomed)
	}
}
