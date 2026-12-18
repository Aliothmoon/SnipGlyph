package floatball

import (
	"image"
	"math"
)

// Wheel geometry, in DIP.
const (
	wheelRadiusDIP  = 80 // ball center to button center
	WheelButtonDIP  = 36 // button diameter
	wheelMinGapDIP  = 42 // closest two button centers may sit
	wheelMaxHitDIP  = 26 // largest hit radius around a button
	wheelEdgePadDIP = 4  // space kept between a button and the work area edge
	wheelShadowDIP  = 6  // room around a button for its shadow
	wheelMaxStepDeg = 40 // widest angle between two neighbors
	wheelBallDIP    = 30 // the ball's own hover radius, from its center
	wheelSlackDIP   = 12 // how far past the buttons the pointer may stray before the wheel closes
	wheelSlackDeg   = 12
)

// WheelLayout places the wheel's buttons on an arc around the ball, opening toward the
// inside of the screen. Positions are screen pixels; angles are degrees counterclockwise
// from the positive x axis (y up), listed top to bottom.
type WheelLayout struct {
	Center  image.Point
	Radius  float64
	ButtonR float64
	HitR    float64
	Step    float64
	Angles  []float64
	Slots   []image.Point
	scale   float64
	mid     float64 // the arc's middle angle
}

// LayoutWheel lays out n buttons around a ball centered at center inside workArea; scale is
// DPI/96. It keeps the arc on the side of the ball with more room and, near a corner, narrows
// it to the free quarter, moving the buttons further out so they still do not crowd.
func LayoutWheel(center image.Point, n int, workArea image.Rectangle, scale float64) WheelLayout {
	if scale <= 0 {
		scale = 1
	}
	l := WheelLayout{Center: center, ButtonR: WheelButtonDIP / 2 * scale, scale: scale}
	if n <= 0 {
		l.Radius = wheelRadiusDIP * scale
		return l
	}
	facing, lo0, hi0 := 180.0, 90.0, 270.0
	if center.X < (workArea.Min.X+workArea.Max.X)/2 {
		facing, lo0, hi0 = 0, -90, 90
	}
	pad := (WheelButtonDIP/2 + wheelEdgePadDIP) * scale
	inside := func(r, deg float64) bool {
		x, y := polar(center, r, deg)
		return x >= float64(workArea.Min.X)+pad && x <= float64(workArea.Max.X)-pad &&
			y >= float64(workArea.Min.Y)+pad && y <= float64(workArea.Max.Y)-pad
	}
	base := wheelRadiusDIP * scale
	minGap := wheelMinGapDIP * scale
	for r := base; r <= base*2.5; r += 8 * scale {
		minStep := 2 * math.Asin(math.Min(1, minGap/(2*r))) * 180 / math.Pi
		runLo, runHi, ok := widestRun(lo0, hi0, func(deg float64) bool { return inside(r, deg) })
		if !ok || runHi-runLo < float64(n-1)*minStep {
			continue
		}
		step := 0.0
		if n > 1 {
			step = math.Max(minStep, math.Min(wheelMaxStepDeg, (runHi-runLo)/float64(n-1)))
		}
		span := step * float64(n-1)
		l.place(r, step, clampF(facing, runLo+span/2, runHi-span/2), facing, n)
		return l
	}
	// No room anywhere (a tiny work area): crowd the default arc rather than show nothing.
	l.place(base, 2*math.Asin(math.Min(1, minGap/(2*base)))*180/math.Pi, facing, facing, n)
	return l
}

func (l *WheelLayout) place(r, step, mid, facing float64, n int) {
	l.Radius, l.Step, l.mid = r, step, mid
	span := step * float64(n-1)
	l.HitR = wheelMaxHitDIP * l.scale
	if n > 1 {
		l.HitR = math.Max(l.ButtonR, math.Min(l.HitR, r*math.Sin(step/2*math.Pi/180)))
	}
	l.Angles = make([]float64, n)
	l.Slots = make([]image.Point, n)
	for i := range n {
		a := mid - span/2 + float64(i)*step // top to bottom when the arc opens left
		if facing == 0 {
			a = mid + span/2 - float64(i)*step
		}
		x, y := polar(l.Center, r, a)
		l.Angles[i] = a
		l.Slots[i] = image.Pt(int(math.Round(x)), int(math.Round(y)))
	}
}

// SlotAt returns the button whose hit disc holds pt, or -1.
func (l WheelLayout) SlotAt(pt image.Point) int {
	best, bestD := -1, l.HitR*l.HitR
	for i, s := range l.Slots {
		dx, dy := float64(pt.X-s.X), float64(pt.Y-s.Y)
		if d := dx*dx + dy*dy; d <= bestD {
			best, bestD = i, d
		}
	}
	return best
}

// InKeepZone reports whether pt is on the ball or within the fan the buttons span, where the
// pointer may travel between the ball and a button without the wheel closing.
func (l WheelLayout) InKeepZone(pt image.Point) bool {
	dx, dy := float64(pt.X-l.Center.X), float64(pt.Y-l.Center.Y)
	d := math.Hypot(dx, dy)
	if d <= wheelBallDIP*l.scale || l.SlotAt(pt) >= 0 {
		return true
	}
	if len(l.Slots) == 0 || d > l.Radius+l.HitR+wheelSlackDIP*l.scale {
		return false
	}
	a := math.Atan2(-dy, dx) * 180 / math.Pi
	diff := math.Mod(a-l.mid+540, 360) - 180
	half := l.Step*float64(len(l.Slots)-1)/2 + l.Step/2 + wheelSlackDeg
	return math.Abs(diff) <= half
}

// Bounds returns the screen rectangle that holds every button with its shadow and hit disc.
func (l WheelLayout) Bounds() image.Rectangle {
	if len(l.Slots) == 0 {
		return image.Rectangle{}
	}
	m := int(math.Ceil(math.Max(l.HitR, l.ButtonR+wheelShadowDIP*l.scale)))
	b := image.Rectangle{Min: l.Slots[0], Max: l.Slots[0]}
	for _, s := range l.Slots[1:] {
		b.Min.X, b.Min.Y = min(b.Min.X, s.X), min(b.Min.Y, s.Y)
		b.Max.X, b.Max.Y = max(b.Max.X, s.X), max(b.Max.Y, s.Y)
	}
	return image.Rect(b.Min.X-m, b.Min.Y-m, b.Max.X+m+1, b.Max.Y+m+1)
}

// FanPolygon returns the pie slice from the ball's center out past the buttons, covering
// every angle the buttons span, as screen points.
func (l WheelLayout) FanPolygon() []image.Point {
	if len(l.Slots) == 0 {
		return nil
	}
	r := l.Radius + l.HitR
	half := l.Step*float64(len(l.Slots)-1)/2 + l.Step/2
	if len(l.Slots) == 1 || l.Step == 0 {
		half = 25
	}
	pts := []image.Point{l.Center}
	const steps = 24
	for i := range steps + 1 {
		a := l.mid - half + 2*half*float64(i)/steps
		// The chord between samples cuts inside the arc; push the samples out to cover it.
		x, y := polar(l.Center, r/math.Cos(half/steps*math.Pi/180), a)
		pts = append(pts, image.Pt(int(math.Round(x)), int(math.Round(y))))
	}
	return pts
}

func polar(c image.Point, r, deg float64) (float64, float64) {
	rad := deg * math.Pi / 180
	return float64(c.X) + r*math.Cos(rad), float64(c.Y) - r*math.Sin(rad)
}

// widestRun returns the widest range of whole degrees in [lo, hi] where ok holds throughout.
func widestRun(lo, hi float64, ok func(float64) bool) (float64, float64, bool) {
	bestLo, bestHi, found := 0.0, 0.0, false
	start, in := 0.0, false
	for a := lo; a <= hi+1e-9; a++ {
		if ok(a) {
			if !in {
				start, in = a, true
			}
			if !found || a-start > bestHi-bestLo {
				bestLo, bestHi, found = start, a, true
			}
		} else {
			in = false
		}
	}
	return bestLo, bestHi, found
}

func clampF(v, lo, hi float64) float64 {
	if hi < lo {
		return (lo + hi) / 2
	}
	return math.Max(lo, math.Min(hi, v))
}
