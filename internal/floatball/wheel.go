package floatball

import (
	"image"
	"math"
)

// Wheel geometry, in DIP.
const (
	BallDIP           = 40 // the ball's diameter
	ballWindowDIP     = 44 // its window, with room for the shadow
	wheelRingGapDIP   = 4  // space between the ball and the first ring, and between rings
	WheelRingDIP      = 38 // a ring's thickness
	wheelMinArcDIP    = 28 // the narrowest a slice may be, along its middle
	wheelSliceGapDIP  = 2  // space between two slices
	wheelEdgePadDIP   = 4  // space kept between the rings and the work area edge
	wheelShadowDIP    = 4  // room around a ring for its shadow
	wheelBallDIP      = 30 // the ball's own hover radius, from its center
	wheelSlackDIP     = 12 // how far past the rings the pointer may stray before the wheel closes
	wheelSlackDeg     = 12
	wheelGrowDIP      = 12  // how far one ring may move out to hold every slice before a second ring starts
	wheelMaxRadiusDIP = 220 // the farthest out a ring may reach

	wheelInnerDIP = BallDIP/2 + wheelRingGapDIP // the first ring's inner radius when it hugs the ball
)

// Ring is one ring of slices round the ball.
type Ring struct {
	Inner, Outer float64 // radii
	Full         bool    // it goes all the way round
	Start        float64 // the angle its first slice starts at
	Dir          float64 // +1 when its slices follow each other counterclockwise, -1 clockwise
	Slice        float64 // each slice's angle
	First, Count int     // the slots it holds
}

// Span is the angle the ring's slices cover together.
func (r Ring) Span() float64 { return r.Slice * float64(r.Count) }

// WheelLayout places the wheel's slices on rings round the ball, like a pie chart with the
// ball in its middle: a whole ring where the screen has room around the ball, else as much of
// one as fits, and more rings outside the first when one cannot hold every slice. Positions
// are screen pixels; angles are degrees counterclockwise from the positive x axis (y up).
type WheelLayout struct {
	Center image.Point
	Rings  []Ring
	// Slots are the slices' middles, where their icons sit, in order: the first ring's, top to
	// bottom against a screen edge, then the next ring's.
	Slots   []image.Point
	ButtonR float64 // the icon area's radius around a slot
	scale   float64
}

// LayoutWheel lays out n slices around a ball centered at center inside workArea; scale is
// DPI/96. One ring hugs the ball, moving out a little if its slices need it; when they still
// do not fit, further rings take the rest.
func LayoutWheel(center image.Point, n int, workArea image.Rectangle, scale float64) WheelLayout {
	return layoutWheel(center, n, workArea, scale, true)
}

// layoutWheel is LayoutWheel. With shortcut, a circle whose bounding square lies inside the
// work area is taken as on screen all the way round without sampling it degree by degree:
// the layout comes out the same, only faster.
func layoutWheel(center image.Point, n int, workArea image.Rectangle, scale float64, shortcut bool) WheelLayout {
	if scale <= 0 {
		scale = 1
	}
	n = max(n, 1)
	l := WheelLayout{Center: center, ButtonR: wheelMinArcDIP / 2 * scale, scale: scale}
	pad := wheelEdgePadDIP * scale
	thick, step := WheelRingDIP*scale, (WheelRingDIP+wheelRingGapDIP)*scale
	hug := wheelInnerDIP * scale
	leftHalf := center.X < (workArea.Min.X+workArea.Max.X)/2
	minX, maxX := float64(workArea.Min.X)+pad, float64(workArea.Max.X)-pad
	minY, maxY := float64(workArea.Min.Y)+pad, float64(workArea.Max.Y)-pad
	cx, cy := float64(center.X), float64(center.Y)

	// arc returns the part of the circle of radius r that is on screen.
	arc := func(r float64) (lo, hi float64, full, ok bool) {
		// Clear of the edges by a pixel more, against rounding, every sample would be inside.
		if shortcut && cx-r-1 >= minX && cx+r+1 <= maxX && cy-r-1 >= minY && cy+r+1 <= maxY {
			return 0, 360, true, true
		}
		return circularRun(func(deg float64) bool {
			x, y := polar(center, r, deg)
			return x >= minX && x <= maxX && y >= minY && y <= maxY
		})
	}
	// capacity is how many slices fit on the ring from inner out.
	capacity := func(inner float64) (lo, hi float64, full bool, c int) {
		lo, hi, full, ok := arc(inner + thick)
		if !ok {
			return 0, 0, false, 0
		}
		span := hi - lo
		if full {
			span = 360
		}
		return lo, hi, full, int(span * math.Pi / 180 * (inner + thick/2) / (wheelMinArcDIP * scale))
	}

	// One ring, moving out a little if it must.
	for inner := hug; inner <= hug+wheelGrowDIP*scale; inner += 2 * scale {
		if lo, hi, full, c := capacity(inner); c >= n {
			l.Rings = []Ring{newRing(inner, inner+thick, lo, hi, full, 0, n, leftHalf)}
			l.place()
			return l
		}
	}
	// Rings outward from the ball until they hold every slice, each as full as the others.
	type fit struct {
		inner, lo, hi float64
		full          bool
		cap           int
	}
	var fits []fit
	total := 0
	for inner := hug; inner+thick <= wheelMaxRadiusDIP*scale && total < n; inner += step {
		lo, hi, full, c := capacity(inner)
		if c > 0 {
			fits = append(fits, fit{inner, lo, hi, full, c})
			total += c
		}
	}
	if total < n || len(fits) == 0 {
		// No room anywhere (a tiny work area): a whole ring rather than nothing.
		l.Rings = []Ring{newRing(hug, hug+thick, 0, 360, true, 0, n, leftHalf)}
		l.place()
		return l
	}
	first := 0
	for i, f := range fits {
		count := n - first // the last ring takes the rest
		if i < len(fits)-1 {
			count = min(f.cap, max(1, int(math.Round(float64(n)*float64(f.cap)/float64(total)))))
		}
		l.Rings = append(l.Rings, newRing(f.inner, f.inner+thick, f.lo, f.hi, f.full, first, count, leftHalf))
		first += count
	}
	l.place()
	return l
}

// freeWheelOuterEdge returns how far out the wheel of n tools at scale reaches with room all
// round, as LayoutWheel lays it out, without laying it out: every ring is a whole circle, so
// only how many slices each holds matters.
func freeWheelOuterEdge(n int, scale float64) float64 {
	if scale <= 0 {
		scale = 1
	}
	n = max(n, 1)
	thick, step := WheelRingDIP*scale, (WheelRingDIP+wheelRingGapDIP)*scale
	hug := wheelInnerDIP * scale
	// As layoutWheel's capacity, for a whole circle.
	capacity := func(inner float64) int {
		span := 360.0
		return int(span * math.Pi / 180 * (inner + thick/2) / (wheelMinArcDIP * scale))
	}
	for inner := hug; inner <= hug+wheelGrowDIP*scale; inner += 2 * scale {
		if capacity(inner) >= n {
			return inner + thick
		}
	}
	total, outer := 0, 0.0
	for inner := hug; inner+thick <= wheelMaxRadiusDIP*scale && total < n; inner += step {
		if c := capacity(inner); c > 0 {
			total += c
			outer = inner + thick
		}
	}
	if total < n || outer == 0 {
		return hug + thick
	}
	return outer
}

func newRing(inner, outer, lo, hi float64, full bool, first, count int, leftHalf bool) Ring {
	r := Ring{Inner: inner, Outer: outer, Full: full, First: first, Count: count}
	if full {
		// The first slice sits at the top; the rest follow round the side with more room.
		r.Slice = 360 / float64(count)
		r.Dir = 1
		if leftHalf {
			r.Dir = -1
		}
		r.Start = 90 - r.Dir*r.Slice/2
		return r
	}
	// From the arc's top end on round: counterclockwise when it lies left of the ball.
	r.Slice = (hi - lo) / float64(count)
	if math.Cos((lo+hi)/2*math.Pi/180) > 0 {
		r.Dir, r.Start = -1, hi
	} else {
		r.Dir, r.Start = 1, lo
	}
	return r
}

func (l *WheelLayout) place() {
	n := 0
	for _, r := range l.Rings {
		n += r.Count
	}
	l.Slots = make([]image.Point, n)
	for i := range n {
		r := l.RingOf(i)
		x, y := polar(l.Center, (r.Inner+r.Outer)/2, l.SliceMid(i))
		l.Slots[i] = image.Pt(int(math.Round(x)), int(math.Round(y)))
	}
}

// RingOf returns the ring holding slot i.
func (l WheelLayout) RingOf(i int) Ring {
	for _, r := range l.Rings {
		if i < r.First+r.Count {
			return r
		}
	}
	return l.Rings[len(l.Rings)-1]
}

// OuterEdge is the outermost ring's outer radius.
func (l WheelLayout) OuterEdge() float64 {
	if len(l.Rings) == 0 {
		return 0
	}
	return l.Rings[len(l.Rings)-1].Outer
}

// SliceMid returns the angle through the middle of slice i.
func (l WheelLayout) SliceMid(i int) float64 {
	r := l.RingOf(i)
	return r.Start + r.Dir*(float64(i-r.First)+0.5)*r.Slice
}

// SliceSpan returns the angles slice i runs between, the smaller first.
func (l WheelLayout) SliceSpan(i int) (float64, float64) {
	r := l.RingOf(i)
	k := float64(i - r.First)
	a, b := r.Start+r.Dir*k*r.Slice, r.Start+r.Dir*(k+1)*r.Slice
	return min(a, b), max(a, b)
}

// along returns how far round ring r, in degrees from its start in its slices' direction, the
// direction of pt lies.
func (l WheelLayout) along(r Ring, pt image.Point) float64 {
	dx, dy := float64(pt.X-l.Center.X), float64(pt.Y-l.Center.Y)
	a := math.Atan2(-dy, dx) * 180 / math.Pi
	deg := math.Mod(r.Dir*(a-r.Start), 360)
	if deg < 0 {
		deg += 360
	}
	return deg
}

func (l WheelLayout) dist(pt image.Point) float64 {
	return math.Hypot(float64(pt.X-l.Center.X), float64(pt.Y-l.Center.Y))
}

// SlotAt returns the slice in the direction of pt on the ring at pt's distance (the first ring
// from the ball's edge out), or -1 when pt is on the ball, past the rings, or in no slice.
func (l WheelLayout) SlotAt(pt image.Point) int {
	d := l.dist(pt)
	if len(l.Rings) == 0 || d < ballWindowDIP/2*l.scale || d > l.OuterEdge()+wheelSlackDIP*l.scale/2 {
		return -1
	}
	r := l.Rings[0]
	for _, next := range l.Rings[1:] {
		if d >= (r.Outer+next.Inner)/2 {
			r = next
		}
	}
	if i := int(l.along(r, pt) / r.Slice); i < r.Count {
		return r.First + i
	}
	return -1
}

// InKeepZone reports whether pt is on the ball or within the rings' fan, where the pointer may
// travel without the wheel closing.
func (l WheelLayout) InKeepZone(pt image.Point) bool {
	d := l.dist(pt)
	if d <= wheelBallDIP*l.scale {
		return true
	}
	if len(l.Rings) == 0 || d > l.OuterEdge()+wheelSlackDIP*l.scale {
		return false
	}
	for _, r := range l.Rings {
		if deg := l.along(r, pt); r.Full || deg <= r.Span()+wheelSlackDeg || deg >= 360-wheelSlackDeg {
			return true
		}
	}
	return false
}

// RingRegions returns the wheel window's shape, one piece per ring, each from where the
// previous one ends (the first from just inside the ball's edge) out past the ring: the inner
// and outer radius, and for a ring that does not go all the way round, its outline as screen
// points.
func (l WheelLayout) RingRegions() []RingRegion {
	var out []RingRegion
	from := ballWindowDIP/2*l.scale - 1
	for _, r := range l.Rings {
		reg := RingRegion{Inner: from, Outer: r.Outer + 2*l.scale}
		if !r.Full {
			reg.Polygon = l.arcPolygon(r, reg.Inner, reg.Outer)
		}
		out = append(out, reg)
		from = r.Outer
	}
	return out
}

// RingRegion is one piece of the wheel window's shape: an annulus when Polygon is nil.
type RingRegion struct {
	Inner, Outer float64
	Polygon      []image.Point
}

func (l WheelLayout) arcPolygon(r Ring, inner, outer float64) []image.Point {
	span := r.Span()
	steps := max(8, int(span/3))
	pts := make([]image.Point, 0, 2*(steps+1))
	add := func(rad, deg float64) {
		x, y := polar(l.Center, rad, deg)
		pts = append(pts, image.Pt(int(math.Round(x)), int(math.Round(y))))
	}
	// Chords cut inside an arc; push the outer samples out to cover it.
	outer /= math.Cos(span / float64(steps) / 2 * math.Pi / 180)
	for i := range steps + 1 {
		add(outer, r.Start+r.Dir*span*float64(i)/float64(steps))
	}
	for i := steps; i >= 0; i-- {
		add(inner, r.Start+r.Dir*span*float64(i)/float64(steps))
	}
	return pts
}

// Bounds returns the screen rectangle that holds the rings with their shadow.
func (l WheelLayout) Bounds() image.Rectangle {
	m := wheelShadowDIP * l.scale
	b := image.Rectangle{Min: l.Center, Max: l.Center}
	grow := func(p image.Point) {
		b.Min.X, b.Min.Y = min(b.Min.X, p.X), min(b.Min.Y, p.Y)
		b.Max.X, b.Max.Y = max(b.Max.X, p.X+1), max(b.Max.Y, p.Y+1)
	}
	at := func(rad, deg float64) {
		x, y := polar(l.Center, rad, deg)
		grow(image.Pt(int(math.Round(x)), int(math.Round(y))))
	}
	for _, r := range l.Rings {
		outer := r.Outer + m
		if r.Full {
			o := int(math.Ceil(outer))
			grow(l.Center.Sub(image.Pt(o, o)))
			grow(l.Center.Add(image.Pt(o, o)))
			continue
		}
		// The ring's piece of the window, from just inside the ball's edge out: its corners,
		// and its outer edge where that crosses an axis, reaching farthest out there.
		lo, hi := r.Start, r.Start+r.Dir*r.Span()
		lo, hi = min(lo, hi), max(lo, hi)
		inner := ballWindowDIP/2*l.scale - 1
		at(inner, lo)
		at(inner, hi)
		at(outer, lo)
		at(outer, hi)
		for deg := math.Ceil(lo/90) * 90; deg <= hi; deg += 90 {
			at(outer, deg)
		}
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

// TipSide is where a slice's tooltip goes: outside the rings, the way the slice faces.
type TipSide int

const (
	TipRight TipSide = iota
	TipAbove
	TipLeft
	TipBelow
)

// TipAnchor returns the point, as a small screen rectangle, just past the rings in the
// direction of slice i, and the side of it a tooltip goes so it covers none of the wheel.
func (l WheelLayout) TipAnchor(i int) (image.Rectangle, TipSide) {
	a := math.Mod(l.SliceMid(i), 360)
	if a < 0 {
		a += 360
	}
	x, y := polar(l.Center, l.OuterEdge()+2*l.scale, a)
	pt := image.Pt(int(math.Round(x)), int(math.Round(y)))
	side := TipRight
	switch {
	case a >= 45 && a < 135:
		side = TipAbove
	case a >= 135 && a < 225:
		side = TipLeft
	case a >= 225 && a < 315:
		side = TipBelow
	}
	// Beside the rings, clear them: a left or right tip starts past the rings' widest point at
	// its height, an upper or lower one past their highest or lowest.
	b := l.Bounds()
	switch side {
	case TipLeft:
		pt.X = min(pt.X, b.Min.X)
	case TipRight:
		pt.X = max(pt.X, b.Max.X)
	case TipAbove:
		pt.Y = min(pt.Y, b.Min.Y)
	case TipBelow:
		pt.Y = max(pt.Y, b.Max.Y)
	}
	return image.Rect(pt.X-1, pt.Y-1, pt.X+1, pt.Y+1), side
}

// InsertAt returns where a slice dropped at pt would go: before slot i, counting along the
// rings (len(Slots) for after the last), and whether pt is over the rings at all.
func (l WheelLayout) InsertAt(pt image.Point) (int, bool) {
	i := l.SlotAt(pt)
	if i < 0 {
		return 0, false
	}
	r := l.RingOf(i)
	if math.Mod(l.along(r, pt), r.Slice) > r.Slice/2 {
		i++
	}
	return i, true
}

// SliceEdge returns the angle of the edge slot i starts at, on its ring: where a slice put
// before it would go. Slot len(Slots) is the end of the last ring.
func (l WheelLayout) SliceEdge(i int) (Ring, float64) {
	if i >= len(l.Slots) {
		r := l.Rings[len(l.Rings)-1]
		return r, r.Start + r.Dir*r.Span()
	}
	r := l.RingOf(i)
	return r, r.Start + r.Dir*float64(i-r.First)*r.Slice
}
