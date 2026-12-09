package whiteboard

import (
	"math"
	"time"
)

// DefaultLaserDecay is the fade-out lifetime of each laser pointer trail vertex.
const DefaultLaserDecay = 650 * time.Millisecond

// LaserPoint is one timestamped sample along the presentation laser trail.
type LaserPoint struct {
	X, Y float32
	At   time.Time
}

// LaserSegment is a tapered, alpha-decayed line segment ready for GPU rendering.
type LaserSegment struct {
	X0, Y0 float32
	X1, Y1 float32
	Alpha  float32 // 0..1
	Width  float32 // DIP
}

// LaserTrail tracks a live, auto-fading presentation laser pointer path.
type LaserTrail struct {
	Decay    time.Duration
	MaxWidth float32
	MinStep  float32
	points   []LaserPoint
	active   bool
}

// NewLaserTrail creates a laser trail with calm, crisp defaults (650ms fade, 5 DIP core).
func NewLaserTrail() *LaserTrail {
	return &LaserTrail{
		Decay:    DefaultLaserDecay,
		MaxWidth: 5.0,
		MinStep:  1.5,
	}
}

func (l *LaserTrail) decayDuration() time.Duration {
	if l.Decay <= 0 {
		return DefaultLaserDecay
	}
	return l.Decay
}

// Begin starts a new continuous laser stroke at (x, y).
func (l *LaserTrail) Begin(x, y float32, now time.Time) {
	l.active = true
	l.points = append(l.points[:0], LaserPoint{X: x, Y: y, At: now})
}

// Add appends a sample point if moved at least MinStep DIPs from the previous vertex.
func (l *LaserTrail) Add(x, y float32, now time.Time) {
	if !l.active {
		l.Begin(x, y, now)
		return
	}
	minStep := l.MinStep
	if minStep <= 0 {
		minStep = 1.5
	}
	if n := len(l.points); n > 0 {
		dx := x - l.points[n-1].X
		dy := y - l.points[n-1].Y
		if dx*dx+dy*dy < minStep*minStep {
			l.points[n-1].At = now
			return
		}
	}
	l.points = append(l.points, LaserPoint{X: x, Y: y, At: now})
	if len(l.points) > 256 {
		excess := len(l.points) - 256
		copy(l.points, l.points[excess:])
		l.points = l.points[:256]
	}
}

// End stops adding to the current stroke while letting existing samples fade out naturally.
func (l *LaserTrail) End() {
	l.active = false
}

// Reset immediately clears all samples.
func (l *LaserTrail) Reset() {
	l.active = false
	l.points = l.points[:0]
}

// Prune removes fully expired samples and returns true if any visible samples remain.
func (l *LaserTrail) Prune(now time.Time) bool {
	if len(l.points) == 0 {
		return false
	}
	decay := l.decayDuration()
	keep := 0
	for _, p := range l.points {
		if now.Sub(p.At) < decay {
			l.points[keep] = p
			keep++
		}
	}
	l.points = l.points[:keep]
	return len(l.points) > 0
}

// Head returns the most recent live laser point and its alpha (0..1), if any.
func (l *LaserTrail) Head(now time.Time) (x, y, alpha float32, ok bool) {
	if len(l.points) == 0 {
		return 0, 0, 0, false
	}
	last := l.points[len(l.points)-1]
	age := now.Sub(last.At)
	decay := l.decayDuration()
	if age >= decay {
		return 0, 0, 0, false
	}
	frac := 1.0 - float32(age)/float32(decay)
	if frac < 0 {
		frac = 0
	}
	return last.X, last.Y, frac, true
}

// Segments computes fading, tapered segments at timestamp `now`.
func (l *LaserTrail) Segments(now time.Time) []LaserSegment {
	if len(l.points) < 2 {
		return nil
	}
	return l.AppendSegments(make([]LaserSegment, 0, len(l.points)-1), now)
}

// AppendSegments appends fading, tapered segments at timestamp `now` into dst[:0],
// allowing 60fps render loops to avoid per-frame slice allocations.
func (l *LaserTrail) AppendSegments(dst []LaserSegment, now time.Time) []LaserSegment {
	dst = dst[:0]
	if len(l.points) < 2 {
		return dst
	}
	decay := float64(l.decayDuration())
	invDecay := 1.0 / decay
	maxW := l.MaxWidth
	if maxW <= 0 {
		maxW = 5.0
	}
	for i := 1; i < len(l.points); i++ {
		p0, p1 := l.points[i-1], l.points[i]
		age := float64(now.Sub(p1.At))
		if age >= decay {
			continue
		}
		if age < 0 {
			age = 0
		}
		life := 1.0 - age*invDecay
		// Smooth ease-out taper using hardware Sqrt instead of math.Pow.
		alpha := float32(life * math.Sqrt(life))
		width := maxW * float32(0.25+0.75*life)
		dst = append(dst, LaserSegment{
			X0:    p0.X,
			Y0:    p0.Y,
			X1:    p1.X,
			Y1:    p1.Y,
			Alpha: alpha,
			Width: width,
		})
	}
	return dst
}
