//go:build windows

// Package motion implements Argus/Fluent 2 motion curves, first-frame-anchored
// interruptible tweens, dialog presence choreography, and Chromium-style
// velocity-inheriting smooth wheel scrolling.
package motion

import (
	"math"
	"time"

	"SnipGlyph/internal/gfx"
)

// Easing maps normalized progress t in [0, 1] to eased progress.
type Easing func(t float32) float32

func Linear(t float32) float32 { return clamp01(t) }

func EaseOutCubic(t float32) float32 {
	t = clamp01(t)
	u := 1 - t
	return 1 - u*u*u
}

// CubicBezier returns an easing function matching CSS cubic-bezier(x1, y1, x2, y2).
func CubicBezier(x1, y1, x2, y2 float64) Easing {
	return func(t float32) float32 {
		if t <= 0 {
			return 0
		}
		if t >= 1 {
			return 1
		}
		x := float64(t)
		// Solve B_x(u) = x via Newton-Raphson with bisection safeguard.
		u := x
		lo, hi := 0.0, 1.0
		for range 8 {
			bx := sampleBezier(u, x1, x2) - x
			if math.Abs(bx) < 1e-6 {
				break
			}
			if bx > 0 {
				hi = u
			} else {
				lo = u
			}
			dx := sampleBezierDeriv(u, x1, x2)
			if math.Abs(dx) > 1e-6 {
				next := u - bx/dx
				if next > lo && next < hi {
					u = next
					continue
				}
			}
			u = 0.5 * (lo + hi)
		}
		return float32(sampleBezier(u, y1, y2))
	}
}

func sampleBezier(u, p1, p2 float64) float64 {
	// ((1 - 3p2 + 3p1)*u + (3p2 - 6p1))*u + 3p1) * u
	a := 1 - 3*p2 + 3*p1
	b := 3*p2 - 6*p1
	c := 3 * p1
	return ((a*u+b)*u + c) * u
}

func sampleBezierDeriv(u, p1, p2 float64) float64 {
	a := 1 - 3*p2 + 3*p1
	b := 3*p2 - 6*p1
	c := 3 * p1
	return (3*a*u+2*b)*u + c
}

// Standard Argus / Fluent 2 curves and durations.
var (
	// FluentDecel is Argus's signature ease-out: cubic-bezier(0.1, 0.9, 0.2, 1).
	FluentDecel = CubicBezier(0.1, 0.9, 0.2, 1.0)
	// FastOut is Argus's dialog scale curve: cubic-bezier(0, 0, 0, 1).
	FastOut = CubicBezier(0.0, 0.0, 0.0, 1.0)
	// EaseEnter brings a page in by sliding alone, without a fade: cubic-bezier(0.33, 1, 0.68, 1).
	// FluentDecel front-loads the move so much that a page drawn in place jumps most of the
	// way in its first frames and then creeps the last pixels.
	EaseEnter = CubicBezier(0.33, 1.0, 0.68, 1.0)
	// EaseMove carries something between two places (tab, nav and selection indicators):
	// cubic-bezier(0.33, 0, 0.1, 1).
	EaseMove = CubicBezier(0.33, 0.0, 0.1, 1.0)
	// EaseExit is Fluent's accelerating exit: cubic-bezier(0.7, 0, 1, 0.5).
	EaseExit = CubicBezier(0.7, 0.0, 1.0, 0.5)
)

const (
	DurHover          = 100 * time.Millisecond
	DurHoverOut       = 140 * time.Millisecond
	DurPress          = 60 * time.Millisecond
	DurDropdownOpen   = 167 * time.Millisecond
	DurDropdownClose  = 83 * time.Millisecond
	DurIndicator      = 250 * time.Millisecond
	DurFastIndicator  = 167 * time.Millisecond
	DurPageSlide      = 250 * time.Millisecond
	DurScrim          = 167 * time.Millisecond
	DurDialogInScale  = 250 * time.Millisecond
	DurDialogInFade   = 83 * time.Millisecond
	DurDialogOutScale = 167 * time.Millisecond
	DurDialogOutFade  = 100 * time.Millisecond
	DurTooltipDelay   = 500 * time.Millisecond
)

func clamp01(v float32) float32 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// FloatTween animates a scalar value with first-presented-frame start anchoring
// and seamless mid-flight retargeting/reversal.
type FloatTween struct {
	from    float32
	to      float32
	cur     float32
	dur     time.Duration
	ease    Easing
	started bool
	active  bool
	t0      time.Time
}

func NewFloatTween(initial float32) FloatTween {
	return FloatTween{from: initial, to: initial, cur: initial}
}

func (ft *FloatTween) SetImmediate(v float32) {
	ft.from, ft.to, ft.cur = v, v, v
	ft.active, ft.started = false, false
}

// To starts or retargets the animation smoothly from the current value.
// When reducedMotion is true or dur <= 0, snaps immediately.
func (ft *FloatTween) To(target float32, dur time.Duration, ease Easing, reducedMotion bool) bool {
	if math.Abs(float64(ft.to-target)) < 1e-4 && (ft.active || math.Abs(float64(ft.cur-target)) < 1e-4) {
		return false
	}
	if reducedMotion || dur <= 0 || math.Abs(float64(ft.cur-target)) < 1e-4 {
		ft.SetImmediate(target)
		return true
	}
	ft.from = ft.cur
	ft.to = target
	ft.dur = dur
	if ease == nil {
		ease = FluentDecel
	}
	ft.ease = ease
	ft.active = true
	ft.started = false // latched on first presented frame
	return true
}

// Sample advances the tween to now and returns (value, stillActive).
func (ft *FloatTween) Sample(now time.Time) (float32, bool) {
	if !ft.active {
		return ft.cur, false
	}
	if !ft.started {
		ft.t0 = now
		ft.started = true
		return ft.cur, true
	}
	elapsed := now.Sub(ft.t0)
	if elapsed >= ft.dur {
		ft.cur = ft.to
		ft.active = false
		return ft.cur, false
	}
	p := float32(elapsed) / float32(ft.dur)
	e := ft.ease(p)
	ft.cur = ft.from + (ft.to-ft.from)*e
	return ft.cur, true
}

func (ft *FloatTween) Value() float32  { return ft.cur }
func (ft *FloatTween) Target() float32 { return ft.to }
func (ft *FloatTween) Active() bool    { return ft.active }

// ColorTween smoothly interpolates between two colors.
type ColorTween struct {
	from, to, cur gfx.Color
	tween         FloatTween
}

func NewColorTween(initial gfx.Color) ColorTween {
	return ColorTween{from: initial, to: initial, cur: initial, tween: NewFloatTween(1)}
}

func (ct *ColorTween) SetImmediate(c gfx.Color) {
	ct.from, ct.to, ct.cur = c, c, c
	ct.tween.SetImmediate(1)
}

func (ct *ColorTween) To(target gfx.Color, dur time.Duration, reducedMotion bool) bool {
	if ct.to == target {
		return false
	}
	if reducedMotion || dur <= 0 {
		ct.SetImmediate(target)
		return true
	}
	ct.from = ct.cur
	ct.to = target
	ct.tween.SetImmediate(0)
	ct.tween.To(1, dur, FluentDecel, false)
	return true
}

func (ct *ColorTween) Sample(now time.Time) (gfx.Color, bool) {
	t, active := ct.tween.Sample(now)
	ct.cur = ct.from.Lerp(ct.to, t)
	return ct.cur, active
}

func (ct *ColorTween) Value() gfx.Color { return ct.cur }

// Presence implements Argus's exact dialog/popup enter & exit choreography:
//
//	Enter: scale 0.96 -> 1.00 (250ms FastOut), opacity 0 -> 1 (83ms Linear)
//	Exit:  scale cur -> 0.96 (167ms FastOut), opacity cur -> 0 (100ms Linear)
type Presence struct {
	scale   FloatTween
	opacity FloatTween
	exiting bool
	visible bool
}

func NewPresence() Presence {
	return Presence{
		scale:   NewFloatTween(0.96),
		opacity: NewFloatTween(0),
	}
}

func (p *Presence) Show(reducedMotion bool) {
	p.exiting = false
	p.visible = true
	if reducedMotion {
		p.scale.SetImmediate(1)
		p.opacity.SetImmediate(1)
		return
	}
	if p.opacity.Value() <= 0.01 {
		p.scale.SetImmediate(0.96)
		p.opacity.SetImmediate(0)
	}
	p.scale.To(1.0, DurDialogInScale, FastOut, false)
	p.opacity.To(1.0, DurDialogInFade, Linear, false)
}

func (p *Presence) Hide(reducedMotion bool) {
	if !p.visible {
		return
	}
	p.exiting = true
	if reducedMotion {
		p.scale.SetImmediate(0.96)
		p.opacity.SetImmediate(0)
		p.visible = false
		p.exiting = false
		return
	}
	p.scale.To(0.96, DurDialogOutScale, FastOut, false)
	p.opacity.To(0.0, DurDialogOutFade, Linear, false)
}

// Sample updates scale and opacity and reports (scale, opacity, active, finishedExit).
func (p *Presence) Sample(now time.Time) (scale, opacity float32, active, finishedExit bool) {
	s, sa := p.scale.Sample(now)
	o, oa := p.opacity.Sample(now)
	active = sa || oa
	if p.exiting && !active {
		p.exiting = false
		p.visible = false
		finishedExit = true
	}
	return s, o, active, finishedExit
}

func (p *Presence) Visible() bool { return p.visible }
func (p *Presence) Exiting() bool { return p.exiting }
