//go:build windows

package motion

import (
	"math"
	"testing"
	"time"
)

func TestCubicBezierProperties(t *testing.T) {
	for name, fn := range map[string]Easing{
		"FluentDecel":  FluentDecel,
		"FastOut":      FastOut,
		"EaseOutCubic": EaseOutCubic,
	} {
		if v := fn(0); v != 0 {
			t.Errorf("%s(0) = %v, want 0", name, v)
		}
		if v := fn(1); v != 1 {
			t.Errorf("%s(1) = %v, want 1", name, v)
		}
		prev := float32(0)
		for i := 1; i <= 20; i++ {
			cur := fn(float32(i) / 20.0)
			if cur < prev-1e-4 || cur > 1.0001 {
				t.Errorf("%s(%v) non-monotonic: prev=%v cur=%v", name, float32(i)/20.0, prev, cur)
			}
			prev = cur
		}
		// Deceleration curves should cover >70% by halfway.
		if mid := fn(0.5); mid < 0.70 {
			t.Errorf("%s(0.5) = %v, expected strong deceleration >= 0.70", name, mid)
		}
	}
}

func TestFloatTweenFirstFrameAnchoring(t *testing.T) {
	tw := NewFloatTween(0)
	tw.To(100, 200*time.Millisecond, EaseOutCubic, false)
	t0 := time.Now()
	// First sample locks t0 regardless of how long elapsed before presentation.
	v0, active := tw.Sample(t0)
	if !active || v0 != 0 {
		t.Fatalf("first sample = (%v, %v), want (0, true)", v0, active)
	}
	vMid, active := tw.Sample(t0.Add(100 * time.Millisecond))
	if !active || vMid <= 50 || vMid >= 100 {
		t.Fatalf("mid sample = (%v, %v), want (50..100, true)", vMid, active)
	}
	vEnd, active := tw.Sample(t0.Add(250 * time.Millisecond))
	if active || vEnd != 100 {
		t.Fatalf("end sample = (%v, %v), want (100, false)", vEnd, active)
	}
}

func TestSmoothScrollVelocityInheritance(t *testing.T) {
	var sc SmoothScroller
	sc.SetBounds(2000, 400)
	t0 := time.Now()

	// Notch 1 down (negative Win32 wheel delta scrolls down).
	sc.OnWheel(-120, 3, t0, false)
	pos1, active := sc.Update(t0.Add(50 * time.Millisecond))
	if !active || pos1 <= 0 {
		t.Fatalf("after 50ms: pos=%v active=%v", pos1, active)
	}

	// Notch 2 mid-glide must preserve position and velocity smoothly without jumping back.
	sc.OnWheel(-120, 3, t0.Add(50*time.Millisecond), false)
	pos2, active := sc.Update(t0.Add(60 * time.Millisecond))
	if !active || pos2 <= pos1 {
		t.Fatalf("velocity inheritance broken: pos1=%v pos2=%v", pos1, pos2)
	}

	// Settle at 2 notches = 2 * 3 * 40 = 240 DIP.
	posEnd, active := sc.Update(t0.Add(500 * time.Millisecond))
	if active || math.Abs(float64(posEnd-240)) > 0.5 {
		t.Fatalf("settled = (%v, %v), want (240, false)", posEnd, active)
	}

	// Precision touchpad delta (not multiple of 120) applies directly with no glide.
	sc.OnWheel(-37, 3, t0.Add(600*time.Millisecond), false)
	posPad, active := sc.Update(t0.Add(600 * time.Millisecond))
	if active || posPad <= 240 {
		t.Fatalf("touchpad scroll = (%v, %v), want immediate > 240", posPad, active)
	}
}
