//go:build windows

package motion

import (
	"testing"
	"time"

	"SnipGlyph/internal/gfx"
)

func TestScrollbarStaysInsideReservedGutter(t *testing.T) {
	vp := gfx.Rect{X: 100, Y: 50, W: 300, H: 400}
	content := ContentRect(vp)
	if content.X != vp.X || content.W != vp.W-BarGutter || content.Right() != vp.Right()-BarGutter {
		t.Fatalf("ContentRect(%+v) = %+v, want right edge at %v", vp, content, vp.Right()-BarGutter)
	}

	var s SmoothScroller
	s.SetBounds(1600, vp.H)
	now := time.Now()

	for _, hovered := range []bool{false, true} {
		s.SetBarHovered(hovered, now, true)
		thumb, ok := s.ThumbRect(vp)
		if !ok {
			t.Fatalf("hovered=%v: expected a thumb for overflowing content", hovered)
		}
		if thumb.X < content.Right()+2 || thumb.Right() > vp.Right()-2 {
			t.Fatalf("hovered=%v: thumb %+v must sit inside gutter (%v, %v) with breathing room", hovered, thumb, content.Right(), vp.Right())
		}
	}

	// Pointer over the right edge of a row (inside ContentRect) must not be stolen by the bar.
	s.SetBarHovered(false, now, true)
	if consumed, _ := s.HandlePointer(3, true, content.Right()-1, vp.Y+200, vp, now, true, nil); consumed {
		t.Fatalf("mouse-down inside ContentRect was consumed by the scrollbar")
	}
	if consumed, _ := s.HandlePointer(3, true, vp.Right()-BarGutter*0.5, vp.Y+200, vp, now, true, nil); !consumed {
		t.Fatalf("mouse-down inside the gutter should grab the scrollbar track")
	}
}
