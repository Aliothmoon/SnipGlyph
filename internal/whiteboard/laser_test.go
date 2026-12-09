package whiteboard

import (
	"testing"
	"time"
)

func TestLaserTrailDecayAndSegments(t *testing.T) {
	tr := NewLaserTrail()
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

	tr.Begin(10, 20, t0)
	// Tiny jitter below MinStep should not create a duplicate vertex.
	tr.Add(10.5, 20.5, t0.Add(10*time.Millisecond))
	if len(tr.points) != 1 {
		t.Fatalf("expected tiny move to coalesce, got %d points", len(tr.points))
	}

	tr.Add(40, 20, t0.Add(50*time.Millisecond))
	tr.Add(80, 60, t0.Add(100*time.Millisecond))
	tr.End()

	// Mid-fade: segments should be visible with strictly increasing alpha toward head.
	mid := t0.Add(350 * time.Millisecond)
	if !tr.Prune(mid) {
		t.Fatal("expected trail alive at 350ms")
	}
	segs := tr.Segments(mid)
	if len(segs) != 2 {
		t.Fatalf("expected 2 segments, got %d", len(segs))
	}
	if segs[1].Alpha <= segs[0].Alpha || segs[1].Width <= segs[0].Width {
		t.Fatalf("expected head segment brighter/wider than tail: %+v vs %+v", segs[0], segs[1])
	}
	if _, _, a, ok := tr.Head(mid); !ok || a <= 0 {
		t.Fatalf("expected live head at mid fade, got ok=%v alpha=%v", ok, a)
	}

	// Past decay: all points pruned cleanly.
	late := t0.Add(800 * time.Millisecond)
	if tr.Prune(late) {
		t.Fatal("expected trail fully expired after 800ms")
	}
	if segs := tr.Segments(late); len(segs) != 0 {
		t.Fatalf("expected 0 segments after expiry, got %d", len(segs))
	}
}

func BenchmarkLaserTrailSegments(b *testing.B) {
	tr := NewLaserTrail()
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	tr.Begin(0, 0, t0)
	for i := 1; i <= 150; i++ {
		tr.Add(float32(i*4), float32(i*2), t0.Add(time.Duration(i)*3*time.Millisecond))
	}
	now := t0.Add(500 * time.Millisecond)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		segs := tr.Segments(now)
		if len(segs) == 0 {
			b.Fatal("empty")
		}
	}
}

func BenchmarkLaserTrailAppendSegments(b *testing.B) {
	tr := NewLaserTrail()
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	tr.Begin(0, 0, t0)
	for i := 1; i <= 150; i++ {
		tr.Add(float32(i*4), float32(i*2), t0.Add(time.Duration(i)*3*time.Millisecond))
	}
	now := t0.Add(500 * time.Millisecond)
	dst := make([]LaserSegment, 0, 256)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		dst = tr.AppendSegments(dst, now)
		if len(dst) == 0 {
			b.Fatal("empty")
		}
	}
}
