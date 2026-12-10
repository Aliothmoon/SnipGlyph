//go:build windows

package recorder

import (
	"image"
	"testing"
	"time"

	"SnipGlyph/internal/capture"
)

// The follow-mouse camera moves by real time: stepped by every display frame, by the capture
// clock alone, or by a capture clock that skipped ticks, it is in the same place at the same
// moment. Stepped a fixed 1/fps per capture, skipped ticks slowed the pan in the video, and the
// on-screen region only moved at the recording's frame rate.
func TestFollowCameraMovesByRealTime(t *testing.T) {
	bounds := capture.Rect{Right: 3840, Bottom: 2160}
	start := capture.Rect{Left: 200, Top: 200, Right: 840, Bottom: 560}
	cursor := image.Pt(1800, 1200) // far outside the region: the camera has to travel
	t0 := time.Unix(1000, 0)
	newSession := func() *LiveSession {
		return &LiveSession{rect: start, follow: NewFollowMouseTracker(start, bounds), followAt: t0}
	}
	run := func(steps []time.Duration) capture.Rect {
		s := newSession()
		var r capture.Rect
		for _, at := range steps {
			r, _ = s.stepFollow(t0.Add(at), cursor)
		}
		return r
	}
	every := func(period time.Duration, skip func(i int) bool) []time.Duration {
		var out []time.Duration
		for i := 1; time.Duration(i)*period <= 400*time.Millisecond; i++ {
			if skip == nil || !skip(i) {
				out = append(out, time.Duration(i)*period)
			}
		}
		if last := out[len(out)-1]; last != 400*time.Millisecond {
			out = append(out, 400*time.Millisecond)
		}
		return out
	}

	capture24 := run(every(time.Second/24, nil))
	if capture24 == start {
		t.Fatal("the camera did not move towards the cursor")
	}
	for name, steps := range map[string][]time.Duration{
		"display frames (144 Hz)":         every(time.Second/144, nil),
		"capture clock, every other tick": every(time.Second/24, func(i int) bool { return i%2 == 0 }),
		"capture clock, uneven ticks":     every(time.Second/24, func(i int) bool { return i%3 == 1 }),
	} {
		r := run(steps)
		if dx, dy := abs(r.Left-capture24.Left), abs(r.Top-capture24.Top); dx > 3 || dy > 3 {
			t.Errorf("%s: region at %v after 400 ms, the 24 fps clock has it at %v", name, r, capture24)
		}
	}

	// Display frames and capture ticks stepping the same camera, interleaved, don't add up.
	s := newSession()
	var r capture.Rect
	for i := 1; i <= 57; i++ { // 144 Hz for ~400 ms
		at := time.Duration(i) * time.Second / 144
		r, _ = s.stepFollow(t0.Add(at), cursor)
		if i%6 == 0 {
			r, _ = s.stepFollow(t0.Add(at), cursor) // a capture tick in the same instant
		}
	}
	r, _ = s.stepFollow(t0.Add(400*time.Millisecond), cursor)
	if dx, dy := abs(r.Left-capture24.Left), abs(r.Top-capture24.Top); dx > 3 || dy > 3 {
		t.Errorf("interleaved: region at %v, want about %v", r, capture24)
	}
}

func TestFollowCameraHoldsStillWhilePaused(t *testing.T) {
	bounds := capture.Rect{Right: 3840, Bottom: 2160}
	start := capture.Rect{Left: 200, Top: 200, Right: 840, Bottom: 560}
	t0 := time.Unix(1000, 0)
	s := &LiveSession{rect: start, follow: NewFollowMouseTracker(start, bounds), followAt: t0, paused: true}
	cursor := image.Pt(1800, 1200)
	for i := 1; i <= 48; i++ { // two seconds paused
		if r, moving := s.stepFollow(t0.Add(time.Duration(i)*time.Second/24), cursor); r != start || moving {
			t.Fatalf("paused camera moved to %v (moving=%v)", r, moving)
		}
	}
	// Resuming picks up from the pause, not from the long gap: one display frame moves the
	// region as far as one frame does from a standstill (a few px), not a jump.
	s.paused = false
	r, _ := s.stepFollow(t0.Add(2*time.Second+time.Second/144), cursor)
	fresh := NewFollowMouseTracker(start, bounds).Step(cursor.X, cursor.Y, 1.0/144)
	if r != fresh {
		t.Fatalf("one display frame after resuming the region is at %v, a frame from a standstill reaches %v", r, fresh)
	}
}

func TestFollowTrackerZeroStepStaysPut(t *testing.T) {
	start := capture.Rect{Left: 200, Top: 200, Right: 840, Bottom: 560}
	tr := NewFollowMouseTracker(start, capture.Rect{Right: 3840, Bottom: 2160})
	if r := tr.Step(1800, 1200, 0); r != start {
		t.Fatalf("a zero-length step moved the region to %v", r)
	}
}

func TestTogglePauseResumesFollowWithoutJump(t *testing.T) {
	bounds := capture.Rect{Left: 0, Top: 0, Right: 1920, Bottom: 1080}
	initR := capture.Rect{Left: 200, Top: 200, Right: 600, Bottom: 500}
	s := &LiveSession{
		rect:     initR,
		follow:   NewFollowMouseTracker(initR, bounds),
		followAt: time.Now().Add(-5 * time.Second),
	}
	// Build up velocity before pausing.
	t0 := time.Now().Add(-3 * time.Second)
	s.followAt = t0
	beforePause, _ := s.stepFollow(t0.Add(40*time.Millisecond), image.Pt(1800, 950))

	// Pause via TogglePause; no stepFollow calls occur while paused (real session behavior).
	s.TogglePause()
	if !s.paused {
		t.Fatal("expected session paused")
	}
	// Simulate an elapsed pause gap before resuming.
	s.mu.Lock()
	s.followAt = time.Now().Add(-2 * time.Second)
	s.mu.Unlock()

	// Resume via TogglePause; followAt must reset to now and velocity must zero.
	s.TogglePause()
	if s.paused {
		t.Fatal("expected session resumed")
	}

	// First frame 16ms after resume toward far cursor must glide gently, not jump by maxFollowStep (0.1s).
	s.mu.Lock()
	resumeAt := s.followAt
	s.mu.Unlock()
	afterResume, _ := s.stepFollow(resumeAt.Add(16*time.Millisecond), image.Pt(1800, 950))
	dx := afterResume.Left - beforePause.Left
	if dx < 0 || dx > 25 {
		t.Fatalf("first 16ms frame after TogglePause resume jumped unexpectedly: dx=%d (before=%v after=%v)", dx, beforePause, afterResume)
	}
}
