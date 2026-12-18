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

// TabStrip is an Argus-style horizontal tab strip with a 250ms ease-out-cubic
// sliding accent underline indicator and an optional trailing '+' add button.
type TabStrip struct {
	Labels       []string
	Active       int
	ShowAdd      bool
	Bounds       gfx.Rect
	OnSelect     func(index int)
	OnAdd        func()
	OnRightClick func(index int, xDIP, yDIP float32) // index < 0 if off any tab
	AddTip       string                              // tooltip of the '+' button

	hot     int // len(Labels) means the '+' button
	rects   []gfx.Rect
	addRect gfx.Rect

	indX   motion.FloatTween
	indW   motion.FloatTween
	indSet bool
}

func NewTabStrip() *TabStrip {
	return &TabStrip{hot: -1}
}

func (t *TabStrip) SetTabs(labels []string, active int, th *theme.Theme) {
	t.Labels = labels
	if active < 0 {
		active = 0
	}
	if active >= len(labels) && len(labels) > 0 {
		active = len(labels) - 1
	}
	t.Active = active
	if len(t.rects) > active {
		t.moveIndicator(t.rects[active], th.ReducedMotion)
	} else {
		t.indSet = false
	}
}

func (t *TabStrip) Select(idx int, th *theme.Theme) {
	if idx < 0 || idx >= len(t.Labels) {
		return
	}
	t.Active = idx
	if idx < len(t.rects) {
		t.moveIndicator(t.rects[idx], th.ReducedMotion)
	}
}

func (t *TabStrip) moveIndicator(r gfx.Rect, reducedMotion bool) {
	// A short fixed bar centred under the label, as in Argus and the Windows 11 Settings tabs.
	tw := theme.IndicatorLen
	tx := (r.X - t.Bounds.X) + (r.W-tw)*0.5
	if !t.indSet {
		t.indX.SetImmediate(tx)
		t.indW.SetImmediate(tw)
		t.indSet = true
		return
	}
	t.indX.To(tx, motion.DurIndicator, motion.EaseMove, reducedMotion)
	t.indW.To(tw, motion.DurIndicator, motion.EaseMove, reducedMotion)
}

func (t *TabStrip) layout(dev *gfx.Device, th *theme.Theme) {
	t.rects = t.rects[:0]
	x := t.Bounds.X
	st := gfx.TextStyle{Family: th.FontSans, Size: theme.BaseFontSize, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM}
	for _, lbl := range t.Labels {
		tw, _ := dev.MeasureText(lbl, st, 130, t.Bounds.H)
		w := min(140, max(44, tw+22))
		r := gfx.Rect{X: x, Y: t.Bounds.Y, W: w, H: t.Bounds.H}
		t.rects = append(t.rects, r)
		x += w + 2
	}
	if t.ShowAdd {
		t.addRect = gfx.Rect{X: x + 2, Y: t.Bounds.Y + 3, W: 28, H: t.Bounds.H - 6}
	} else {
		t.addRect = gfx.Rect{}
	}
	if t.Active >= 0 && t.Active < len(t.rects) && !t.indSet {
		t.moveIndicator(t.rects[t.Active], true)
	}
}

func (t *TabStrip) hit(x, y float32) int {
	for i, r := range t.rects {
		if r.Contains(x, y) {
			return i
		}
	}
	if t.ShowAdd && t.addRect.Contains(x, y) {
		return len(t.Labels)
	}
	return -1
}

// AddBounds is where the '+' button sits (empty without one).
func (t *TabStrip) AddBounds() gfx.Rect { return t.addRect }

// HoveredTip is the tooltip of the '+' button while the pointer is on it.
func (t *TabStrip) HoveredTip() (string, gfx.Rect, bool) {
	if t.ShowAdd && t.hot == len(t.Labels) && t.AddTip != "" {
		return t.AddTip, t.addRect, true
	}
	return "", gfx.Rect{}, false
}

func (t *TabStrip) HandleEvent(win *host.Window, ev host.Event, th *theme.Theme) (consumed, dirty bool) {
	switch ev.Kind {
	case host.EventMouseMove:
		idx := t.hit(ev.X, ev.Y)
		if idx != t.hot {
			t.hot = idx
			dirty = true
		}
		if idx >= 0 {
			if win != nil {
				win.SetCursor(host.CursorHand)
			}
			return true, dirty
		}
	case host.EventMouseLeave:
		if t.hot != -1 {
			t.hot = -1
			dirty = true
		}
	case host.EventMouseDown:
		if !t.Bounds.Contains(ev.X, ev.Y) {
			return false, false
		}
		idx := t.hit(ev.X, ev.Y)
		if ev.Button == host.ButtonRight {
			if t.OnRightClick != nil {
				if idx >= len(t.Labels) {
					idx = -1
				}
				t.OnRightClick(idx, ev.X, ev.Y)
			}
			return true, false
		}
		if ev.Button == host.ButtonLeft {
			if idx == len(t.Labels) && t.ShowAdd {
				if t.OnAdd != nil {
					t.OnAdd()
				}
				return true, true
			}
			if idx >= 0 && idx < len(t.Labels) {
				if idx != t.Active {
					t.Select(idx, th)
					if t.OnSelect != nil {
						t.OnSelect(idx)
					}
				}
				return true, true
			}
		}
	}
	return false, dirty
}

func (t *TabStrip) Draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	if t.Bounds.Empty() {
		return false
	}
	t.layout(c.Device(), th)
	pal := th.Palette

	ix, xa := t.indX.Sample(now)
	iw, wa := t.indW.Sample(now)
	keep := xa || wa

	for i, r := range t.rects {
		pill := gfx.Rect{X: r.X, Y: r.Y + 3, W: r.W, H: r.H - 6}
		if i == t.hot && i != t.Active {
			c.FillRoundedRect(pill, 5, pal.Hover)
		}
		fg := pal.Ink2
		weight := com.DWRITE_FONT_WEIGHT_REGULAR
		if i == t.Active {
			fg = pal.Ink
			weight = com.DWRITE_FONT_WEIGHT_MEDIUM
		} else if i == t.hot {
			fg = pal.Ink
		}
		c.DrawText(t.Labels[i], r.Inset(8, 0), gfx.TextStyle{
			Family:   th.FontSans,
			Size:     theme.BaseFontSize,
			Weight:   weight,
			Align:    gfx.AlignCenter,
			VAlign:   gfx.VAlignCenter,
			Ellipsis: true,
		}, fg)
	}

	// Sliding 3px rounded Accent indicator (relative to Bounds.X so NavRail collapse stays in lockstep)
	if t.indSet && len(t.rects) > 0 {
		c.FillRoundedRect(gfx.Rect{
			X: t.Bounds.X + ix,
			Y: t.Bounds.Bottom() - theme.IndicatorThick,
			W: iw,
			H: theme.IndicatorThick,
		}, 1.5, pal.Accent)
	}

	if t.ShowAdd && !t.addRect.Empty() {
		if t.hot == len(t.Labels) {
			c.FillRoundedRect(t.addRect, 5, pal.HoverStrong)
		}
		icons.Draw(c, icons.Plus, t.addRect.Inset(7, 6), pal.Ink2)
	}
	return keep
}

// NavItem represents one entry in the Argus-style left sidebar rail.
type NavItem struct {
	Icon    icons.ID
	Label   string
	Bottom  bool   // pin to the bottom of the rail (e.g. Settings)
	Section string // starts a group: a small label above this item, or a divider when compact
}

// NavRail is a vertical Fluent navigation sidebar with a 250ms sliding left
// accent pill indicator, bottom-pinned items, and compact icon-only collapse.
type NavRail struct {
	Items    []NavItem
	Active   int
	Compact  bool
	Bounds   gfx.Rect
	OnSelect func(index int)

	hot    int
	indY   motion.FloatTween
	indSet bool
}

func NewNavRail(items []NavItem) *NavRail {
	return &NavRail{Items: items, hot: -1}
}

// ItemRect returns where item i sits.
func (n *NavRail) ItemRect(i int) gfx.Rect { return n.itemRect(i) }

func (n *NavRail) itemRect(i int) gfx.Rect {
	const itemH float32 = 36
	const gap float32 = 4
	if i < 0 || i >= len(n.Items) {
		return gfx.Rect{}
	}
	if n.Items[i].Bottom {
		// Count bottom items from the end.
		bottomIdx := 0
		for j := len(n.Items) - 1; j > i; j-- {
			if n.Items[j].Bottom {
				bottomIdx++
			}
		}
		return gfx.Rect{
			X: n.Bounds.X + 8,
			Y: n.Bounds.Bottom() - 8 - itemH - float32(bottomIdx)*(itemH+gap),
			W: max(1, n.Bounds.W-16),
			H: itemH,
		}
	}
	y := n.Bounds.Y + 4
	secGap := n.sectionGap()
	for j := 0; j <= i; j++ {
		if n.Items[j].Bottom {
			continue
		}
		if j > 0 && n.Items[j].Section != "" {
			y += secGap
		}
		if j < i {
			y += itemH + gap
		}
	}
	return gfx.Rect{
		X: n.Bounds.X + 8,
		Y: y,
		W: max(1, n.Bounds.W-16),
		H: itemH,
	}
}

// navSectionLabelH is the room a section label takes above its first item.
const navSectionLabelH float32 = 26

// sectionGap is the extra space before an item that starts a section: room for its label,
// or just for a divider when the rail is compact or too short to fit the labels.
func (n *NavRail) sectionGap() float32 {
	const divider float32 = 12
	if n.Bounds.W < 86 {
		return divider
	}
	var need float32 = 4 + 8 + 12
	for j, it := range n.Items {
		need += 40
		if !it.Bottom && j > 0 && it.Section != "" {
			need += navSectionLabelH
		}
	}
	if need > n.Bounds.H {
		return divider
	}
	return navSectionLabelH
}

func (n *NavRail) SyncIndicatorBounds() {
	if n.Active >= 0 && n.Active < len(n.Items) && !n.indY.Active() {
		n.indY.SetImmediate(n.itemRect(n.Active).Y + 9)
		n.indSet = true
	}
}

func (n *NavRail) Select(i int, th *theme.Theme) {
	if i < 0 || i >= len(n.Items) {
		return
	}
	n.Active = i
	ir := n.itemRect(i)
	targetY := ir.Y + 9
	if !n.indSet {
		n.indY.SetImmediate(targetY)
		n.indSet = true
		return
	}
	n.indY.To(targetY, motion.DurIndicator, motion.EaseMove, th.ReducedMotion)
}

func (n *NavRail) HandleEvent(win *host.Window, ev host.Event, th *theme.Theme) (consumed, dirty bool) {
	switch ev.Kind {
	case host.EventMouseMove:
		hit := -1
		for i := range n.Items {
			if n.itemRect(i).Contains(ev.X, ev.Y) {
				hit = i
				break
			}
		}
		if hit != n.hot {
			n.hot = hit
			dirty = true
		}
		if hit >= 0 {
			if win != nil {
				win.SetCursor(host.CursorHand)
			}
			return true, dirty
		}
	case host.EventMouseLeave:
		if n.hot != -1 {
			n.hot = -1
			dirty = true
		}
	case host.EventMouseDown:
		if ev.Button == host.ButtonLeft {
			for i := range n.Items {
				if n.itemRect(i).Contains(ev.X, ev.Y) {
					if i != n.Active {
						n.Select(i, th)
						if n.OnSelect != nil {
							n.OnSelect(i)
						}
					}
					return true, true
				}
			}
		}
	}
	return false, dirty
}

// HotHidden returns the item under the pointer when the rail is too narrow to show its
// label, so the caller can show the label as a tooltip.
func (n *NavRail) HotHidden() (idx int, label string, r gfx.Rect, ok bool) {
	if n.hot < 0 || n.hot >= len(n.Items) {
		return -1, "", gfx.Rect{}, false
	}
	r = n.itemRect(n.hot)
	if r.W > 56 { // Draw shows the label
		return -1, "", gfx.Rect{}, false
	}
	return n.hot, n.Items[n.hot].Label, r, true
}

func (n *NavRail) Draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	if n.Bounds.Empty() || len(n.Items) == 0 {
		return false
	}
	if !n.indSet {
		n.indY.SetImmediate(n.itemRect(n.Active).Y + 9)
		n.indSet = true
	}
	pal := th.Palette
	iy, anim := n.indY.Sample(now)

	for i, it := range n.Items {
		ir := n.itemRect(i)
		switch {
		case i == n.Active:
			c.FillRoundedRect(ir, 6, pal.HoverStrong)
		case i == n.hot:
			c.FillRoundedRect(ir, 6, pal.Hover)
		}
		icCol := pal.Ink2
		fg := pal.Ink2
		weight := com.DWRITE_FONT_WEIGHT_REGULAR
		if i == n.Active {
			icCol = pal.Accent
			fg = pal.Ink
			weight = com.DWRITE_FONT_WEIGHT_MEDIUM
		} else if i == n.hot {
			fg = pal.Ink
		}
		if n.Bounds.W < 86 {
			icons.Draw(c, it.Icon, gfx.Rect{X: ir.X + (ir.W-16)*0.5, Y: ir.Y + (ir.H-16)*0.5, W: 16, H: 16}, icCol)
		} else {
			icons.Draw(c, it.Icon, gfx.Rect{X: ir.X + 12, Y: ir.Y + (ir.H-15)*0.5, W: 15, H: 15}, icCol)
			if ir.W > 56 {
				c.DrawText(it.Label, gfx.Rect{X: ir.X + 36, Y: ir.Y, W: max(1, ir.W-44), H: ir.H}, gfx.TextStyle{
					Family:   th.FontSans,
					Size:     theme.BaseFontSize,
					Weight:   weight,
					VAlign:   gfx.VAlignCenter,
					Ellipsis: true,
				}, fg)
			}
		}
	}
	// Section starts: a small label when there is room for it, otherwise a divider.
	labels := n.sectionGap() == navSectionLabelH
	for i, it := range n.Items {
		if it.Bottom || i == 0 || it.Section == "" {
			continue
		}
		ir := n.itemRect(i)
		if labels {
			c.DrawText(it.Section, gfx.Rect{X: ir.X + 12, Y: ir.Y - navSectionLabelH, W: max(1, ir.W-12), H: navSectionLabelH - 4}, gfx.TextStyle{
				Family: th.FontSans, Size: 11.5, VAlign: gfx.VAlignFar, Ellipsis: true,
			}, pal.Ink3)
		} else {
			c.Line(n.Bounds.X+12, ir.Y-8, n.Bounds.Right()-12, ir.Y-8, pal.Stroke, 1, false)
		}
	}

	// Draw subtle divider above bottom-pinned items.
	for i, it := range n.Items {
		if it.Bottom {
			ir := n.itemRect(i)
			c.Line(n.Bounds.X+12, ir.Y-7, n.Bounds.Right()-12, ir.Y-7, pal.Stroke, 1, false)
			break
		}
	}

	// Sliding 3px left Accent indicator pill; none while no item is active.
	if n.Active >= 0 && n.Active < len(n.Items) {
		c.FillRoundedRect(gfx.Rect{X: n.Bounds.X + 8, Y: iy, W: theme.IndicatorThick, H: 18}, 1.5, pal.Accent)
	}
	return anim
}
