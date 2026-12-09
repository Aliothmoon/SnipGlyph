package recorder

import (
	"testing"

	"SnipGlyph/internal/capture"
)

func TestFollowMouseTrackerDeadZoneAndClamp(t *testing.T) {
	bounds := capture.Rect{Left: 0, Top: 0, Right: 1920, Bottom: 1080}
	initR := capture.Rect{Left: 200, Top: 200, Right: 600, Bottom: 500}
	tr := NewFollowMouseTracker(initR, bounds)

	r0 := tr.Step(400, 350, 1.0/30.0)
	if r0 != initR {
		t.Fatalf("cursor inside dead-zone moved viewport: got %+v, want %+v", r0, initR)
	}

	var r capture.Rect
	for range 90 {
		r = tr.Step(1900, 1070, 1.0/30.0)
	}
	if r.Dx() != 400 || r.Dy() != 300 {
		t.Fatalf("viewport size drifted: %dx%d", r.Dx(), r.Dy())
	}
	if r.Right > bounds.Right || r.Bottom > bounds.Bottom || r.Left < bounds.Left || r.Top < bounds.Top {
		t.Fatalf("viewport escaped screen bounds: %+v", r)
	}
	if r.Left < 1480 || r.Top < 750 {
		t.Fatalf("viewport did not converge near cursor: %+v", r)
	}
}
