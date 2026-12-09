package recorder

import (
	"image"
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

func TestAppendFrameAtRecordsOrigin(t *testing.T) {
	dir := t.TempDir()
	arch, err := CreateArchive(dir, 16, 16, 24)
	if err != nil {
		t.Fatalf("CreateArchive: %v", err)
	}
	defer arch.Cleanup()
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	if err := arch.AppendFrameAt(0, img, 120, 240); err != nil {
		t.Fatalf("AppendFrameAt 1: %v", err)
	}
	// Identical frame at a new origin should deduplicate payload while keeping the new origin.
	if err := arch.AppendFrameAt(42, img, 160, 280); err != nil {
		t.Fatalf("AppendFrameAt 2: %v", err)
	}
	if len(arch.Manifest.Frames) != 2 {
		t.Fatalf("expected 2 frames, got %d", len(arch.Manifest.Frames))
	}
	f0, f1 := arch.Manifest.Frames[0], arch.Manifest.Frames[1]
	if f0.OriginX != 120 || f0.OriginY != 240 || f1.OriginX != 160 || f1.OriginY != 280 {
		t.Fatalf("origins not recorded: f0=(%d,%d) f1=(%d,%d)", f0.OriginX, f0.OriginY, f1.OriginX, f1.OriginY)
	}
}
