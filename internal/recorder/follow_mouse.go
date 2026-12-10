package recorder

import (
	"math"

	"SnipGlyph/internal/capture"
)

// FollowMouseTracker is the follow-mouse camera: a recording region that glides after the
// cursor once it nears an edge, on a critically damped spring.
type FollowMouseTracker struct {
	w, h   int
	bounds capture.Rect
	x, y   float64
	vx, vy float64
	tx, ty float64 // where the spring is pulling
}

func NewFollowMouseTracker(initial, bounds capture.Rect) *FollowMouseTracker {
	return &FollowMouseTracker{
		w:      max(16, initial.Dx()),
		h:      max(16, initial.Dy()),
		bounds: bounds,
		x:      float64(initial.Left),
		y:      float64(initial.Top),
		tx:     float64(initial.Left),
		ty:     float64(initial.Top),
	}
}

// maxFollowStep caps one step, so a stall (a busy UI thread, a resumed pause) does not fling
// the region; the spring is stable at any step length.
const maxFollowStep = 0.1

// Stop zeroes the spring's velocity and anchors its target at the current position
// so pausing and resuming starts smoothly from rest without a jump.
func (t *FollowMouseTracker) Stop() {
	t.vx, t.vy = 0, 0
	t.tx, t.ty = t.x, t.y
}

// Moving reports whether the camera has not yet settled, so its display needs another frame.
func (t *FollowMouseTracker) Moving() bool {
	const eps = 0.25 // px, px/s
	return math.Abs(t.tx-t.x) > eps || math.Abs(t.ty-t.y) > eps || math.Abs(t.vx) > eps || math.Abs(t.vy) > eps
}

func (t *FollowMouseTracker) rect() capture.Rect {
	l := int(math.Round(t.x))
	top := int(math.Round(t.y))
	return capture.Rect{Left: l, Top: top, Right: l + t.w, Bottom: top + t.h}
}

// Step advances the camera by dtSec of real time towards the cursor and returns the region.
// Callers pass the time actually elapsed, however irregular: the region then moves at the same
// speed whether it is sampled by the capture clock or by every display frame.
func (t *FollowMouseTracker) Step(cursorX, cursorY int, dtSec float64) capture.Rect {
	if dtSec <= 0 {
		return t.rect()
	}
	dtSec = min(dtSec, maxFollowStep)
	marginX := math.Max(24.0, float64(t.w)*0.22)
	marginY := math.Max(24.0, float64(t.h)*0.22)

	targetX := t.x
	targetY := t.y
	cx, cy := float64(cursorX), float64(cursorY)

	if cx < t.x+marginX {
		targetX = cx - marginX
	} else if cx > t.x+float64(t.w)-marginX {
		targetX = cx - (float64(t.w) - marginX)
	}
	if cy < t.y+marginY {
		targetY = cy - marginY
	} else if cy > t.y+float64(t.h)-marginY {
		targetY = cy - (float64(t.h) - marginY)
	}

	minX := float64(t.bounds.Left)
	maxX := math.Max(minX, float64(t.bounds.Right-t.w))
	minY := float64(t.bounds.Top)
	maxY := math.Max(minY, float64(t.bounds.Bottom-t.h))
	targetX = math.Max(minX, math.Min(maxX, targetX))
	targetY = math.Max(minY, math.Min(maxY, targetY))
	t.tx, t.ty = targetX, targetY

	nx, nvx := springStep(t.x, t.vx, targetX, dtSec)
	ny, nvy := springStep(t.y, t.vy, targetY, dtSec)
	t.x = math.Max(minX, math.Min(maxX, nx))
	t.y = math.Max(minY, math.Min(maxY, ny))
	t.vx, t.vy = nvx, nvy
	return t.rect()
}

// followOmega is the spring's natural frequency (1/s): it settles in about 0.4 s.
const followOmega = 10.0

// springStep moves a critically damped spring at position x with velocity v towards target
// for dt seconds. It is the exact solution, not a numerical step, so the path does not depend
// on how time is sliced: frames sampled at 24 fps, at the display's 144 Hz, or on an uneven
// clock all see the region in the same place at the same moment.
func springStep(x, v, target, dt float64) (nx, nv float64) {
	d := x - target
	c := v + followOmega*d
	e := math.Exp(-followOmega * dt)
	return target + (d+c*dt)*e, (v - followOmega*c*dt) * e
}
