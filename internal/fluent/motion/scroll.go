//go:build windows

package motion

import (
	"math"
	"time"

	"SnipGlyph/internal/gfx"
)

const (
	// PixelsPerLine matches Chromium / Windows standard smooth scroll line step.
	PixelsPerLine float32 = 40.0
	wheelDelta    float32 = 120.0
)

// SmoothScroller implements Chromium's ScrollOffsetAnimationCurve used in Argus:
//   - Discrete wheel notches animate with ease-in-out Hermite spline
//   - Duration scales inversely with distance: 200ms (<=120 DIP) -> 100ms (>=480 DIP)
//   - Subsequent wheel notches mid-glide extend the target while inheriting current velocity
//   - Precision touchpad deltas apply 1:1 immediately and cancel any active glide
//   - Also drives an auto-hiding Fluent overlay scrollbar (3px -> 7px on hover)
type SmoothScroller struct {
	contentH float32
	viewH    float32
	offset   float32
	target   float32

	// Active C1-continuous cubic Hermite curve state.
	active   bool
	t0       time.Time
	dur      time.Duration
	y0       float32
	m0       float32 // start tangent = v0 * durSec
	y1       float32

	// Overlay scrollbar state.
	lastActivity time.Time
	barHovered   bool
	barOpacity   FloatTween
	barWidth     FloatTween
}

func (s *SmoothScroller) SetBounds(contentH, viewH float32) {
	s.contentH = max(0, contentH)
	s.viewH = max(0, viewH)
	maxOff := s.MaxOffset()
	if s.offset > maxOff {
		s.offset = maxOff
		s.target = maxOff
		s.active = false
	} else if s.target > maxOff {
		s.target = maxOff
	}
}

func (s *SmoothScroller) MaxOffset() float32 {
	if s.contentH <= s.viewH {
		return 0
	}
	return s.contentH - s.viewH
}

func (s *SmoothScroller) Offset() float32 { return s.offset }
func (s *SmoothScroller) Target() float32 { return s.target }

func (s *SmoothScroller) SetImmediate(offset float32) {
	offset = clamp(offset, 0, s.MaxOffset())
	s.offset = offset
	s.target = offset
	s.active = false
}

func (s *SmoothScroller) scrollDuration(dist float32) time.Duration {
	d := float32(math.Abs(float64(dist)))
	// 200ms for <= 120 DIP, linearly decreasing to 100ms at >= 480 DIP.
	if d <= 120 {
		return 200 * time.Millisecond
	}
	if d >= 480 {
		return 100 * time.Millisecond
	}
	ms := 200.0 - (d-120.0)/(480.0-120.0)*100.0
	return time.Duration(ms) * time.Millisecond
}

// OnWheel handles a Win32 WM_MOUSEWHEEL delta (positive = scroll up, negative = scroll down).
func (s *SmoothScroller) OnWheel(rawDelta int, linesPerNotch int, now time.Time, reducedMotion bool) {
	if rawDelta == 0 || s.MaxOffset() <= 0 {
		return
	}
	if linesPerNotch <= 0 {
		linesPerNotch = 3
	}
	s.touchActivity(now, reducedMotion)

	// Precision touchpad sends fractional non-120 deltas: apply directly 1:1.
	isTouchpad := rawDelta%120 != 0
	step := -float32(rawDelta) / wheelDelta * float32(linesPerNotch) * PixelsPerLine
	if isTouchpad || reducedMotion {
		s.SetImmediate(s.offset + step)
		return
	}

	// Sample current position & velocity to preserve C1 continuity on re-notch.
	curPos, curVel := s.samplePosVel(now)
	newTarget := clamp(s.target+step, 0, s.MaxOffset())
	// If direction reversed, zero out prior opposite velocity so reversal feels crisp.
	if (newTarget-curPos)*curVel < 0 {
		curVel = 0
	}
	s.startHermite(curPos, curVel, newTarget, now)
}

// ScrollTo glides or jumps to targetOffset.
func (s *SmoothScroller) ScrollTo(targetOffset float32, animate bool, now time.Time, reducedMotion bool) {
	targetOffset = clamp(targetOffset, 0, s.MaxOffset())
	s.touchActivity(now, reducedMotion)
	if !animate || reducedMotion || math.Abs(float64(targetOffset-s.offset)) < 0.5 {
		s.SetImmediate(targetOffset)
		return
	}
	curPos, curVel := s.samplePosVel(now)
	s.startHermite(curPos, curVel, targetOffset, now)
}

// EnsureVisible scrolls minimally so [top, bottom] fits inside the viewport.
func (s *SmoothScroller) EnsureVisible(top, bottom float32, animate bool, now time.Time, reducedMotion bool) {
	if s.viewH <= 0 || s.MaxOffset() <= 0 {
		return
	}
	curTarget := s.target
	if top < curTarget {
		s.ScrollTo(top, animate, now, reducedMotion)
	} else if bottom > curTarget+s.viewH {
		s.ScrollTo(bottom-s.viewH, animate, now, reducedMotion)
	}
}

func (s *SmoothScroller) startHermite(y0, v0, y1 float32, now time.Time) {
	if math.Abs(float64(y1-y0)) < 0.5 {
		s.SetImmediate(y1)
		return
	}
	dur := s.scrollDuration(y1 - y0)
	durSec := float32(dur.Seconds())
	// Cap inherited velocity so Hermite spline never overshoots past y1.
	maxM0 := float32(math.Abs(float64(y1-y0))) * 2.5
	m0 := v0 * durSec
	if m0 > maxM0 {
		m0 = maxM0
	} else if m0 < -maxM0 {
		m0 = -maxM0
	}
	s.offset = y0
	s.target = y1
	s.y0 = y0
	s.y1 = y1
	s.m0 = m0
	s.t0 = now
	s.dur = dur
	s.active = true
}

func (s *SmoothScroller) samplePosVel(now time.Time) (pos, vel float32) {
	if !s.active {
		return s.offset, 0
	}
	elapsed := now.Sub(s.t0)
	if elapsed <= 0 {
		return s.y0, s.m0 / float32(s.dur.Seconds())
	}
	if elapsed >= s.dur {
		return s.y1, 0
	}
	u := float32(elapsed) / float32(s.dur)
	u2 := u * u
	u3 := u2 * u
	// Cubic Hermite basis with m1 = 0:
	// H00 = 2u^3 - 3u^2 + 1, H10 = u^3 - 2u^2 + u, H01 = -2u^3 + 3u^2
	pos = (2*u3-3*u2+1)*s.y0 + (u3-2*u2+u)*s.m0 + (-2*u3+3*u2)*s.y1
	// Derivative wrt u divided by durSec:
	dPosDu := (6*u2-6*u)*s.y0 + (3*u2-4*u+1)*s.m0 + (-6*u2+6*u)*s.y1
	vel = dPosDu / float32(s.dur.Seconds())
	return pos, vel
}

// SetBarHovered widens the overlay scrollbar smoothly when hovered.
func (s *SmoothScroller) SetBarHovered(hovered bool, now time.Time, reducedMotion bool) bool {
	if s.barHovered == hovered {
		return false
	}
	s.barHovered = hovered
	if hovered {
		s.touchActivity(now, reducedMotion)
		s.barWidth.To(7, 120*time.Millisecond, FluentDecel, reducedMotion)
	} else {
		s.barWidth.To(3.5, 160*time.Millisecond, FluentDecel, reducedMotion)
	}
	return true
}

func (s *SmoothScroller) touchActivity(now time.Time, reducedMotion bool) {
	s.lastActivity = now
	if s.barWidth.Value() < 3 {
		s.barWidth.SetImmediate(3.5)
	}
	s.barOpacity.To(1, 120*time.Millisecond, FluentDecel, reducedMotion)
}

// Update advances scroll glide and scrollbar fade, returning (offset, keepAnimating).
func (s *SmoothScroller) Update(now time.Time) (offset float32, keepAnimating bool) {
	if s.active {
		if now.Sub(s.t0) >= s.dur {
			s.offset = s.y1
			s.active = false
		} else {
			pos, _ := s.samplePosVel(now)
			s.offset = clamp(pos, 0, s.MaxOffset())
			keepAnimating = true
		}
	}

	// Auto-hide scrollbar after 1.2s of inactivity when not hovered.
	if s.MaxOffset() > 0 && !s.active && !s.barHovered && s.barOpacity.Target() > 0 {
		if !s.lastActivity.IsZero() && now.Sub(s.lastActivity) > 1200*time.Millisecond {
			s.barOpacity.To(0, 250*time.Millisecond, FluentDecel, false)
		} else if !s.lastActivity.IsZero() {
			// Still within idle countdown: stay awake at low cost until fade starts?
			// Actually don't spin VSync during the 1.2s wait; scrollbar remains subtly
			// visible until next interaction or subtle fade if active.
		}
	}
	_, oa := s.barOpacity.Sample(now)
	_, wa := s.barWidth.Sample(now)
	if oa || wa {
		keepAnimating = true
	}
	return s.offset, keepAnimating
}

// BarState returns the current overlay scrollbar opacity (0..1) and thickness (DIP).
func (s *SmoothScroller) BarState() (opacity, width float32) {
	if s.MaxOffset() <= 0 {
		return 0, 0
	}
	w := s.barWidth.Value()
	if w < 3 {
		w = 3.5
	}
	op := s.barOpacity.Value()
	if op < 0.35 {
		op = 0.35 // subtle resting indicator matching Argus's calm scrollbar
	}
	return op, w
}

// ThumbRect computes the thumb rectangle along the right edge of viewport.
func (s *SmoothScroller) ThumbRect(viewport gfx.Rect) (thumb gfx.Rect, ok bool) {
	maxOff := s.MaxOffset()
	if maxOff <= 0 || viewport.H <= 8 {
		return gfx.Rect{}, false
	}
	_, w := s.BarState()
	trackPad := float32(4)
	trackH := max(1, viewport.H-2*trackPad)
	thumbH := max(28, trackH*(s.viewH/s.contentH))
	if thumbH > trackH {
		thumbH = trackH
	}
	frac := s.offset / maxOff
	y := viewport.Y + trackPad + frac*(trackH-thumbH)
	x := viewport.Right() - w - 3
	return gfx.Rect{X: x, Y: y, W: w, H: thumbH}, true
}

func clamp(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
