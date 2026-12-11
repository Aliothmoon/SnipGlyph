//go:build windows

package widget

import (
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
)

// SegmentedControl is a Fluent 2 horizontal pill switcher with an animated sliding indicator.
// With Choices set it draws its items as a row of option buttons instead (the image
// workbench inspector's style): the sliding switcher is for switching views or modes, the
// option buttons for picking a setting.
type SegmentedControl struct {
	Items    []string
	Selected int
	Disabled bool
	Choices  bool
	FontSize float32
	Bounds   gfx.Rect
	OnChange func(index int)

	hotIdx int
	indX   motion.FloatTween
	indW   motion.FloatTween
	indSet bool
}

// NewSegmentedControl constructs a SegmentedControl with the given labels and initial selection.
func NewSegmentedControl(items []string, selected int) *SegmentedControl {
	if selected < 0 {
		selected = 0
	}
	if selected >= len(items) && len(items) > 0 {
		selected = len(items) - 1
	}
	return &SegmentedControl{
		Items:    items,
		Selected: selected,
		hotIdx:   -1,
	}
}

// SetSelected updates the active segment and animates the pill indicator.
func (s *SegmentedControl) SetSelected(idx int, th *theme.Theme) {
	if len(s.Items) == 0 {
		s.Selected = 0
		return
	}
	if idx < 0 {
		idx = 0
	}
	if idx >= len(s.Items) {
		idx = len(s.Items) - 1
	}
	s.Selected = idx
	if !s.Bounds.Empty() {
		r := s.itemRect(idx)
		reduced := th != nil && th.ReducedMotion
		if !s.indSet {
			s.indX.SetImmediate(r.X - s.Bounds.X)
			s.indW.SetImmediate(r.W)
			s.indSet = true
		} else {
			s.indX.To(r.X-s.Bounds.X, motion.DurIndicator, motion.EaseMove, reduced)
			s.indW.To(r.W, motion.DurIndicator, motion.EaseMove, reduced)
		}
	}
}

// choiceGap separates the option buttons of a Choices control, as in the workbench inspector.
const choiceGap = float32(4)

func (s *SegmentedControl) itemRect(idx int) gfx.Rect {
	n := len(s.Items)
	if n == 0 || s.Bounds.Empty() {
		return gfx.Rect{}
	}
	if s.Choices {
		w := max(1, (s.Bounds.W-choiceGap*float32(n-1))/float32(n))
		return gfx.Rect{X: s.Bounds.X + float32(idx)*(w+choiceGap), Y: s.Bounds.Y, W: w, H: s.Bounds.H}
	}
	const pad = float32(3)
	innerW := max(1, s.Bounds.W-pad*2)
	segW := innerW / float32(n)
	return gfx.Rect{
		X: s.Bounds.X + pad + float32(idx)*segW,
		Y: s.Bounds.Y + pad,
		W: segW,
		H: max(1, s.Bounds.H-pad*2),
	}
}

func (s *SegmentedControl) hitIndex(x, y float32) int {
	if !s.Bounds.Contains(x, y) || len(s.Items) == 0 {
		return -1
	}
	if s.Choices {
		for i := range s.Items {
			if s.itemRect(i).Contains(x, y) {
				return i
			}
		}
		return -1
	}
	const pad = float32(3)
	innerW := max(1, s.Bounds.W-pad*2)
	idx := int((x - (s.Bounds.X + pad)) / (innerW / float32(len(s.Items))))
	if idx < 0 {
		idx = 0
	}
	if idx >= len(s.Items) {
		idx = len(s.Items) - 1
	}
	return idx
}

func (s *SegmentedControl) HandleEvent(win *host.Window, ev host.Event, th *theme.Theme) (consumed, dirty bool) {
	if s.Disabled || s.Bounds.Empty() || len(s.Items) == 0 {
		if s.hotIdx != -1 {
			s.hotIdx = -1
			return false, true
		}
		return false, false
	}
	switch ev.Kind {
	case host.EventMouseMove:
		idx := s.hitIndex(ev.X, ev.Y)
		if idx != s.hotIdx {
			s.hotIdx = idx
			dirty = true
		}
		if idx >= 0 {
			if win != nil {
				win.SetCursor(host.CursorHand)
			}
			return true, dirty
		}
	case host.EventMouseLeave:
		if s.hotIdx != -1 {
			s.hotIdx = -1
			return false, true
		}
	case host.EventMouseDown:
		if ev.Button == host.ButtonLeft {
			idx := s.hitIndex(ev.X, ev.Y)
			if idx >= 0 {
				if idx != s.Selected {
					s.SetSelected(idx, th)
					if s.OnChange != nil {
						s.OnChange(idx)
					}
				}
				return true, true
			}
		}
	}
	return false, dirty
}

func (s *SegmentedControl) Draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	if s.Bounds.Empty() || len(s.Items) == 0 {
		return false
	}
	if s.Selected < 0 || s.Selected >= len(s.Items) {
		s.Selected = 0
	}
	if s.Choices {
		for i, lbl := range s.Items {
			DrawPillButton(c, th, s.itemRect(i), lbl, icons.None, i == s.hotIdx, i == s.Selected, false, false, s.Disabled)
		}
		return false
	}
	pal := th.Palette
	alpha := float32(1)
	if s.Disabled {
		alpha = 0.45
	}

	c.FillRoundedRect(s.Bounds, 6, pal.Layer.MulAlpha(alpha))
	c.StrokeRoundedRect(s.Bounds, 6, pal.Stroke.MulAlpha(alpha), 1)

	target := s.itemRect(s.Selected)
	if !s.indSet {
		s.indX.SetImmediate(target.X - s.Bounds.X)
		s.indW.SetImmediate(target.W)
		s.indSet = true
	} else if !s.indX.Active() && (s.indX.Target() != target.X-s.Bounds.X || s.indW.Target() != target.W) {
		// Bounds resized: snap cleanly to new geometry.
		s.indX.SetImmediate(target.X - s.Bounds.X)
		s.indW.SetImmediate(target.W)
	}

	ix, ax := s.indX.Sample(now)
	iw, aw := s.indW.Sample(now)
	keep := ax || aw

	// Hover highlight on inactive item
	if s.hotIdx >= 0 && s.hotIdx < len(s.Items) && s.hotIdx != s.Selected {
		hr := s.itemRect(s.hotIdx)
		c.FillRoundedRect(hr, 4.5, pal.Hover.MulAlpha(alpha))
	}

	// Sliding active pill
	pill := gfx.Rect{X: s.Bounds.X + ix, Y: target.Y, W: iw, H: target.H}
	pillBg := pal.Control
	if th.Dark {
		pillBg = pal.ControlHover
	}
	c.FillRoundedRect(pill, 4.5, pillBg.MulAlpha(alpha))
	c.StrokeRoundedRect(pill, 4.5, pal.StrokeStrong.WithAlpha(0.55*alpha), 1)

	fs := s.FontSize
	if fs <= 0 {
		fs = 12
	}
	for i, lbl := range s.Items {
		r := s.itemRect(i)
		col := pal.Ink2.MulAlpha(alpha)
		wt := com.DWRITE_FONT_WEIGHT_REGULAR
		if i == s.Selected {
			col = pal.Ink.MulAlpha(alpha)
			wt = com.DWRITE_FONT_WEIGHT_MEDIUM
		}
		st := gfx.TextStyle{
			Family:   th.FontSans,
			Size:     fs,
			Weight:   wt,
			Align:    gfx.AlignCenter,
			VAlign:   gfx.VAlignCenter,
			Ellipsis: true,
		}
		c.DrawText(lbl, r, st, col)
	}
	return keep
}

// DrawChip draws one filter chip of a chip row. The selected chip is a raised neutral pill
// (like the selected segment of a SegmentedControl), not an accent fill: the accent stays
// reserved for selection indicators, focus and the primary action.
func DrawChip(c *gfx.Canvas, th *theme.Theme, r gfx.Rect, label string, selected, hot bool, fontSize float32) {
	if r.Empty() {
		return
	}
	pal := th.Palette
	fg := pal.Ink2
	switch {
	case selected:
		bg := pal.ControlChecked
		if hot {
			bg = bg.Lerp(pal.ControlHover, 0.3)
		}
		c.FillRoundedRect(r, theme.RadiusControl, bg)
		c.StrokeRoundedRect(r, theme.RadiusControl, pal.StrokeStrong.MulAlpha(0.7), 1)
		fg = pal.Ink
	case hot:
		c.FillRoundedRect(r, theme.RadiusControl, pal.Hover)
		fg = pal.Ink
	}
	if fontSize <= 0 {
		fontSize = 12
	}
	weight := uint32(com.DWRITE_FONT_WEIGHT_REGULAR)
	if selected {
		weight = theme.LabelWeight
	}
	c.DrawText(label, r, gfx.TextStyle{
		Family: th.FontSans, Size: fontSize, Weight: weight, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Ellipsis: true,
	}, fg)
}
