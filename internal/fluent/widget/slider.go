//go:build windows

package widget

import (
	"math"
	"time"

	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
)

// Slider is a Windows 11 Fluent 2 GPU slider with a 4 DIP rounded track,
// animated inner thumb dot (hover expansion + press contraction), drag, and wheel support.
type Slider struct {
	Min         float32
	Max         float32
	Step        float32 // 0 = continuous
	Value       float32
	Disabled    bool
	Bounds      gfx.Rect // Full hit & draw box (recommended height 24..28 DIP)
	ValueWidth  float32  // Optional trailing value readout column width (0 = auto 40 DIP when FormatValue != nil)
	FormatValue func(float32) string
	OnChange    func(val float32)

	cachedVal   float32
	cachedText  string
	cachedReady bool
	OnCommit    func(val float32) // Fired when drag finishes or wheel adjusts

	hovered   bool
	dragging  bool
	hoverAnim motion.FloatTween
	pressAnim motion.FloatTween
}

// NewSlider constructs a Slider initialized to value clamped to [minVal, maxVal].
func NewSlider(minVal, maxVal, step, value float32) *Slider {
	s := &Slider{
		Min:   minVal,
		Max:   maxVal,
		Step:  step,
		Value: value,
	}
	s.Value = s.clampSnap(value)
	return s
}

func (s *Slider) Dragging() bool { return s.dragging }

func (s *Slider) clampSnap(v float32) float32 {
	if s.Max <= s.Min {
		return s.Min
	}
	if v < s.Min {
		v = s.Min
	}
	if v > s.Max {
		v = s.Max
	}
	if s.Step > 0 {
		steps := math.Round(float64((v - s.Min) / s.Step))
		v = s.Min + float32(steps)*s.Step
		if v < s.Min {
			v = s.Min
		}
		if v > s.Max {
			v = s.Max
		}
	}
	return v
}

func (s *Slider) SetValue(v float32) {
	s.Value = s.clampSnap(v)
}

func (s *Slider) trackRange() (x0, x1, cy float32) {
	valW := float32(0)
	if s.FormatValue != nil {
		valW = s.ValueWidth
		if valW <= 0 {
			valW = 42
		}
	}
	const thumbRad = float32(9)
	x0 = s.Bounds.X + thumbRad
	x1 = s.Bounds.Right() - valW - thumbRad
	if x1 <= x0+4 {
		x1 = x0 + 4
	}
	cy = s.Bounds.Y + s.Bounds.H*0.5
	return x0, x1, cy
}

func (s *Slider) valueFromX(x float32) float32 {
	x0, x1, _ := s.trackRange()
	frac := (x - x0) / (x1 - x0)
	if frac < 0 {
		frac = 0
	}
	if frac > 1 {
		frac = 1
	}
	return s.clampSnap(s.Min + frac*(s.Max-s.Min))
}

func (s *Slider) HandleEvent(win *host.Window, ev host.Event, th *theme.Theme) (consumed, dirty bool) {
	if s.Disabled || s.Bounds.Empty() {
		if s.hovered || s.dragging {
			s.hovered, s.dragging = false, false
			s.hoverAnim.SetImmediate(0)
			s.pressAnim.SetImmediate(0)
			return false, true
		}
		return false, false
	}
	switch ev.Kind {
	case host.EventMouseMove:
		in := s.Bounds.Contains(ev.X, ev.Y)
		if in != s.hovered {
			s.hovered = in
			target := float32(0)
			if in {
				target = 1
			}
			s.hoverAnim.To(target, motion.DurHover, motion.FluentDecel, th.ReducedMotion)
			dirty = true
		}
		if s.dragging {
			if win != nil {
				win.SetCursor(host.CursorHand)
			}
			nv := s.valueFromX(ev.X)
			if nv != s.Value {
				s.Value = nv
				if s.OnChange != nil {
					s.OnChange(nv)
				}
				dirty = true
			}
			return true, dirty
		}
		if in {
			if win != nil {
				win.SetCursor(host.CursorHand)
			}
			return true, dirty
		}
	case host.EventMouseLeave:
		if s.hovered && !s.dragging {
			s.hovered = false
			s.hoverAnim.To(0, motion.DurHoverOut, motion.FluentDecel, th.ReducedMotion)
			dirty = true
		}
	case host.EventMouseDown:
		if ev.Button == host.ButtonLeft && s.Bounds.Contains(ev.X, ev.Y) {
			s.dragging = true
			s.pressAnim.To(1, motion.DurPress, motion.FluentDecel, th.ReducedMotion)
			nv := s.valueFromX(ev.X)
			if nv != s.Value {
				s.Value = nv
				if s.OnChange != nil {
					s.OnChange(nv)
				}
			}
			return true, true
		}
	case host.EventMouseUp:
		if s.dragging && ev.Button == host.ButtonLeft {
			s.dragging = false
			s.pressAnim.To(0, motion.DurPress, motion.FluentDecel, th.ReducedMotion)
			nv := s.valueFromX(ev.X)
			if nv != s.Value {
				s.Value = nv
				if s.OnChange != nil {
					s.OnChange(nv)
				}
			}
			if s.OnCommit != nil {
				s.OnCommit(s.Value)
			}
			return true, true
		}
	case host.EventMouseWheel:
		if s.Bounds.Contains(ev.X, ev.Y) {
			delta := s.Step
			if delta <= 0 {
				delta = (s.Max - s.Min) / 20.0
			}
			if ev.WheelDelta < 0 {
				delta = -delta
			}
			nv := s.clampSnap(s.Value + delta)
			if nv != s.Value {
				s.Value = nv
				if s.OnChange != nil {
					s.OnChange(nv)
				}
				if s.OnCommit != nil {
					s.OnCommit(nv)
				}
				return true, true
			}
			return true, false
		}
	}
	return false, dirty
}

func (s *Slider) Draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	if s.Bounds.Empty() {
		return false
	}
	pal := th.Palette
	hp, ha := s.hoverAnim.Sample(now)
	pp, pa := s.pressAnim.Sample(now)
	keep := ha || pa

	alpha := float32(1)
	if s.Disabled {
		alpha = 0.42
	}

	x0, x1, cy := s.trackRange()
	frac := float32(0)
	if s.Max > s.Min {
		frac = (s.Value - s.Min) / (s.Max - s.Min)
		if frac < 0 {
			frac = 0
		} else if frac > 1 {
			frac = 1
		}
	}
	tx := x0 + (x1-x0)*frac

	// Inactive track (4 DIP pill)
	const trackH = float32(4)
	c.FillRoundedRect(gfx.Rect{X: x0, Y: cy - trackH*0.5, W: x1 - x0, H: trackH}, trackH*0.5, pal.StrokeStrong.WithAlpha(0.45*alpha))
	// Active filled portion
	if tx > x0+1 {
		c.FillRoundedRect(gfx.Rect{X: x0, Y: cy - trackH*0.5, W: tx - x0, H: trackH}, trackH*0.5, pal.Accent.MulAlpha(alpha))
	}

	// Fluent 2 thumb: 18 DIP outer disk + animated inner accent dot (10 -> 12 hover -> 8 pressed)
	const outerD = float32(18)
	outerR := gfx.Rect{X: tx - outerD*0.5, Y: cy - outerD*0.5, W: outerD, H: outerD}
	thumbShell := pal.Control
	if th.Dark {
		thumbShell = pal.ControlHover
	}
	c.FillRoundedRect(outerR, outerD*0.5, thumbShell.MulAlpha(alpha))
	c.StrokeRoundedRect(outerR, outerD*0.5, pal.StrokeStrong.WithAlpha(0.8*alpha), 1)

	innerD := 10.0 + 2.0*hp - 3.5*pp
	innerR := gfx.Rect{X: tx - innerD*0.5, Y: cy - innerD*0.5, W: innerD, H: innerD}
	innerCol := pal.Accent.Lerp(pal.AccentHover, hp).MulAlpha(alpha)
	c.FillRoundedRect(innerR, innerD*0.5, innerCol)

	// Optional trailing value readout
	if s.FormatValue != nil {
		valW := s.ValueWidth
		if valW <= 0 {
			valW = 42
		}
		vr := gfx.Rect{X: s.Bounds.Right() - valW + 4, Y: s.Bounds.Y, W: valW - 4, H: s.Bounds.H}
		st := gfx.TextStyle{
			Family:  th.FontMono,
			Size:    12,
			Weight:  com.DWRITE_FONT_WEIGHT_SEMI_BOLD,
			Align:   gfx.AlignTrailing,
			VAlign:  gfx.VAlignCenter,
			Tabular: true,
		}
		if !s.cachedReady || s.cachedVal != s.Value {
			s.cachedVal = s.Value
			s.cachedText = s.FormatValue(s.Value)
			s.cachedReady = true
		}
		c.DrawText(s.cachedText, vr, st, pal.Ink.MulAlpha(alpha))
	}

	return keep
}
