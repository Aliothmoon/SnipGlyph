package floatball

import (
	"image"
	"math"
)

// Wheel geometry, in DIP.
const (
	BallDIP           = 40 // the ball's diameter
	ballWindowDIP     = 44 // its window, with room for the shadow
	wheelRingGapDIP   = 4  // space between the ball and the ring
	WheelRingDIP      = 38 // the ring's thickness
	wheelMinArcDIP    = 28 // the narrowest a slice may be, along its middle
	wheelSliceGapDIP  = 2  // space between two slices
	wheelEdgePadDIP   = 4  // space kept between the ring and the work area edge
	wheelShadowDIP    = 4  // room around the ring for its shadow
	wheelBallDIP      = 30 // the ball's own hover radius, from its center
	wheelSlackDIP     = 12 // how far past the ring the pointer may stray before the wheel closes
	wheelSlackDeg     = 12
	wheelMaxRadiusDIP = 220 // the farthest the ring may move out to fit its slices

	wheelInnerDIP = BallDIP/2 + wheelRingGapDIP // the ring's inner radius when it hugs the ball
)

// WheelLayout places the wheel's slices on a ring around the ball, like a pie chart with the
// ball in its middle: a whole ring where the screen has room around the ball, else as much of
// it as fits. Positions are screen pixels; angles are degrees counterclockwise from the
// positive x axis (y up).
type WheelLayout struct {
	Center image.Point
	Inner  float64 // the ring's inner and outer radius
	Outer  float64
	Full   bool    // the ring goes all the way round
	Start  float64 // the angle the first slice starts at
	Dir    float64 // +1 when the slices follow each other counterclockwise, -1 clockwise
	Slice  float64 // each slice's angle
	// Slots are the slices' middles, where their icons sit, in order: top to bottom on a
	// ring against a screen edge.
	Slots   []image.Point
	ButtonR float64 // the icon area's radius around a slot
	scale   float64
}

// LayoutWheel lays out n slices around a ball centered at center inside workArea; scale is
// DPI/96. The ring hugs the ball unless its slices need more room, as they do when a screen
// edge or corner leaves only part of the ring on screen.
func LayoutWheel(center image.Point, n int, workArea image.Rectangle, scale float64) WheelLayout {
	if scale <= 0 {
		scale = 1
	}
	l := WheelLayout{Center: center, ButtonR: wheelMinArcDIP / 2 * scale, scale: scale, Dir: 1}
	pad := wheelEdgePadDIP * scale
	inside := func(r, deg float64) bool {
		x, y := polar(center, r, deg)
		return x >= float64(workArea.Min.X)+pad && x <= float64(workArea.Max.X)-pad &&
			y >= float64(workArea.Min.Y)+pad && y <= float64(workArea.Max.Y)-pad
	}
	n = max(n, 1)
	thick, minArc := WheelRingDIP*scale, wheelMinArcDIP*scale
	for inner := wheelInnerDIP * scale; inner+thick <= wheelMaxRadiusDIP*scale; inner += 2 * scale {
		outer := inner + thick
		lo, hi, full, ok := circularRun(func(deg float64) bool { return inside(outer, deg) })
		if !ok {
			continue
		}
		span := hi - lo
		if full {
			span = 360
		}
		slice := span / float64(n)
		if slice*math.Pi/180*(inner+thick/2) < minArc {
			continue
		}
		l.place(inner, outer, lo, hi, full, slice, n, center.X < (workArea.Min.X+workArea.Max.X)/2)
		return l
	}
	// No room anywhere (a tiny work area): a whole ring rather than nothing.
	inner := wheelInnerDIP * scale
	l.place(inner, inner+thick, 0, 360, true, 360/float64(n), n, false)
	return l
}

func (l *WheelLayout) place(inner, outer, lo, hi float64, full bool, slice float64, n int, leftHalf bool) {
	l.Inner, l.Outer, l.Full, l.Slice = inner, outer, full, slice
	if full {
		// The first slice sits at the top; the rest follow round the side with more room.
		l.Dir = 1
		if leftHalf {
			l.Dir = -1
		}
		l.Start = 90 - l.Dir*slice/2
	} else {
		// From the run's top end on round: counterclockwise when it lies left of the ball.
		mid := (lo + hi) / 2
		if math.Cos(mid*math.Pi/180) > 0 {
			l.Dir, l.Start = -1, hi
		} else {
			l.Dir, l.Start = 1, lo
		}
	}
	l.Slots = make([]image.Point, n)
	for i := range n {
		x, y := polar(l.Center, (inner+outer)/2, l.SliceMid(i))
		l.Slots[i] = image.Pt(int(math.Round(x)), int(math.Round(y)))
	}
}

// Span is the angle the slices cover together.
func (l WheelLayout) Span() float64 { return l.Slice * float64(len(l.Slots)) }

// SliceMid returns the angle through the middle of slice i.
func (l WheelLayout) SliceMid(i int) float64 { return l.Start + l.Dir*(float64(i)+0.5)*l.Slice }

// SliceSpan returns the angles slice i runs between, the smaller first.
func (l WheelLayout) SliceSpan(i int) (float64, float64) {
	a, b := l.Start+l.Dir*float64(i)*l.Slice, l.Start+l.Dir*float64(i+1)*l.Slice
	return min(a, b), max(a, b)
}

// along returns how far round the ring, in degrees from Start in the slices' direction, the
// direction of pt lies, and pt's distance from the center.
func (l WheelLayout) along(pt image.Point) (deg, dist float64) {
	dx, dy := float64(pt.X-l.Center.X), float64(pt.Y-l.Center.Y)
	a := math.Atan2(-dy, dx) * 180 / math.Pi
	deg = math.Mod(l.Dir*(a-l.Start), 360)
	if deg < 0 {
		deg += 360
	}
	return deg, math.Hypot(dx, dy)
}

// SlotAt returns the slice in the direction of pt, or -1 when pt is on the ball, past the
// ring, or in no slice's direction.
func (l WheelLayout) SlotAt(pt image.Point) int {
	if len(l.Slots) == 0 {
		return -1
	}
	deg, d := l.along(pt)
	if d < ballWindowDIP/2*l.scale || d > l.Outer+wheelSlackDIP*l.scale/2 {
		return -1
	}
	if i := int(deg / l.Slice); i < len(l.Slots) {
		return i
	}
	return -1
}

// InKeepZone reports whether pt is on the ball or within the ring's fan, where the pointer
// may travel without the wheel closing.
func (l WheelLayout) InKeepZone(pt image.Point) bool {
	deg, d := l.along(pt)
	if d <= wheelBallDIP*l.scale {
		return true
	}
	if len(l.Slots) == 0 || d > l.Outer+wheelSlackDIP*l.scale {
		return false
	}
	if l.Full {
		return true
	}
	return deg <= l.Span()+wheelSlackDeg || deg >= 360-wheelSlackDeg
}

// Region returns the wheel window's shape: the fan from just inside the ball's edge out past
// the ring, as screen points of a polygon (nil for a whole ring, an annulus: see Full).
func (l WheelLayout) Region() []image.Point {
	if l.Full || len(l.Slots) == 0 {
		return nil
	}
	outer := l.Outer + 2*l.scale
	inner := ballWindowDIP/2*l.scale - 1
	return l.arcPolygon(inner, outer)
}

func (l WheelLayout) arcPolygon(inner, outer float64) []image.Point {
	span := l.Span()
	steps := max(8, int(span/3))
	var pts []image.Point
	add := func(r, deg float64) {
		x, y := polar(l.Center, r, deg)
		pts = append(pts, image.Pt(int(math.Round(x)), int(math.Round(y))))
	}
	// Chords cut inside an arc; push the outer samples out to cover it.
	outer /= math.Cos(span / float64(steps) / 2 * math.Pi / 180)
	for i := range steps + 1 {
		add(outer, l.Start+l.Dir*span*float64(i)/float64(steps))
	}
	for i := steps; i >= 0; i-- {
		add(inner, l.Start+l.Dir*span*float64(i)/float64(steps))
	}
	return pts
}

// Bounds returns the screen rectangle that holds the ring with its shadow.
func (l WheelLayout) Bounds() image.Rectangle {
	m := wheelShadowDIP * l.scale
	if l.Full || len(l.Slots) == 0 {
		r := int(math.Ceil(l.Outer + m))
		return image.Rect(l.Center.X-r, l.Center.Y-r, l.Center.X+r+1, l.Center.Y+r+1)
	}
	b := image.Rectangle{Min: l.Center, Max: l.Center}
	for _, p := range l.arcPolygon(ballWindowDIP/2*l.scale-1, l.Outer+m) {
		b.Min.X, b.Min.Y = min(b.Min.X, p.X), min(b.Min.Y, p.Y)
		b.Max.X, b.Max.Y = max(b.Max.X, p.X+1), max(b.Max.Y, p.Y+1)
	}
	return b
}

func polar(c image.Point, r, deg float64) (float64, float64) {
	rad := deg * math.Pi / 180
	return float64(c.X) + r*math.Cos(rad), float64(c.Y) - r*math.Sin(rad)
}

// circularRun returns the widest range of whole degrees, going counterclockwise round the
// circle, where ok holds throughout; full when it holds all the way round.
func circularRun(ok func(float64) bool) (lo, hi float64, full, found bool) {
	gap := -1
	for a := range 360 {
		if !ok(float64(a)) {
			gap = a
			break
		}
	}
	if gap < 0 {
		return 0, 360, true, true
	}
	start, in := 0, false
	for k := gap + 1; k <= gap+360; k++ {
		if ok(float64(k % 360)) {
			if !in {
				start, in = k, true
			}
			if !found || float64(k-start) > hi-lo {
				lo, hi, found = float64(start), float64(k), true
			}
		} else {
			in = false
		}
	}
	return lo, hi, false, found
}
