//go:build windows

package capture

import (
	"testing"
	"time"

	"SnipGlyph/internal/fluent/theme"
)

// The HUD eases out of a drag's way and back instead of jumping between opaque and
// DragHUDOpacity; hit tests still follow the drag at once.
func TestHUDOpacityEasesAroundADrag(t *testing.T) {
	s := &interactiveSession{th: &theme.Theme{Dark: true}}
	if a := s.hudDrawOpacity(); a != 1 {
		t.Fatalf("idle HUD opacity %v, want 1", a)
	}
	s.pressed, s.dragging = true, true
	if a := s.hudOpacityTarget(); a != DragHUDOpacity {
		t.Fatalf("drag target %v, want %v", a, DragHUDOpacity)
	}
	if a := s.hudDrawOpacity(); a != 1 {
		t.Fatalf("first frame of the drag drew %v, want the fade to start from 1", a)
	}
	time.Sleep(hudFadeDur / 3)
	if a := s.hudDrawOpacity(); !(a < 1 && a > DragHUDOpacity) {
		t.Fatalf("mid-fade opacity %v, want between %v and 1", a, DragHUDOpacity)
	}
	time.Sleep(hudFadeDur)
	if a := s.hudDrawOpacity(); a != DragHUDOpacity {
		t.Fatalf("settled drag opacity %v, want %v", a, DragHUDOpacity)
	}

	s.pressed, s.dragging = false, false
	s.th.ReducedMotion = true
	if a := s.hudDrawOpacity(); a != 1 {
		t.Fatalf("with reduced motion the HUD came back at %v, want 1 at once", a)
	}
}
