package recorder

import (
	"math"

	"SnipGlyph/internal/capture"
)

type FollowMouseTracker struct {
	w, h   int
	bounds capture.Rect
	x, y   float64
	vx, vy float64
}

func NewFollowMouseTracker(initial, bounds capture.Rect) *FollowMouseTracker {
	return &FollowMouseTracker{
		w:      max(16, initial.Dx()),
		h:      max(16, initial.Dy()),
		bounds: bounds,
		x:      float64(initial.Left),
		y:      float64(initial.Top),
	}
}

func (t *FollowMouseTracker) Step(cursorX, cursorY int, dtSec float64) capture.Rect {
	if dtSec <= 0 || dtSec > 0.25 {
		dtSec = 1.0 / 30.0
	}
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

	const omega = 10.0
	f := 1.0 + 2.0*dtSec*omega
	oo := omega * omega
	hoo := dtSec * oo
	hhoo := dtSec * hoo
	detInv := 1.0 / (f + hhoo)

	nx := (f*t.x + dtSec*t.vx + hhoo*targetX) * detInv
	nvx := (t.vx + hoo*(targetX-t.x)) * detInv
	ny := (f*t.y + dtSec*t.vy + hhoo*targetY) * detInv
	nvy := (t.vy + hoo*(targetY-t.y)) * detInv

	t.x = math.Max(minX, math.Min(maxX, nx))
	t.y = math.Max(minY, math.Min(maxY, ny))
	t.vx, t.vy = nvx, nvy

	l := int(math.Round(t.x))
	top := int(math.Round(t.y))
	return capture.Rect{Left: l, Top: top, Right: l + t.w, Bottom: top + t.h}
}
