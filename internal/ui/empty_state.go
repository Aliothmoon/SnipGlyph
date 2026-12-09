//go:build windows

package ui

import (
	"strings"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

// drawEmptyState centres a muted icon, a title and an optional hint in r. The title says
// what is missing; the hint says how to get something here.
func drawEmptyState(c *gfx.Canvas, th *theme.Theme, r gfx.Rect, icon icons.ID, title, hint string) {
	w := min(r.W-48, 380)
	if w < 60 || r.H < 60 {
		return
	}
	pal := th.Palette
	x := r.X + (r.W-w)*0.5
	hintSt := gfx.TextStyle{Family: th.FontSans, Size: 12, Align: gfx.AlignCenter, Wrap: true, LineSpacing: 18}
	var hintH float32
	if dev := host.Device(); hint != "" && dev != nil {
		_, h := dev.MeasureText(hint, hintSt, w, 200)
		hintH = ceilf(h)
	}
	const iconS, titleH = float32(28), float32(22)
	total := iconS + 14 + titleH
	if hintH > 0 {
		total += 6 + hintH
	}
	y := r.Y + (r.H-total)*0.5 - 8 // a touch above centre reads as centred
	icons.DrawWeighted(c, icon, gfx.Rect{X: r.X + (r.W-iconS)*0.5, Y: y, W: iconS, H: iconS}, pal.Ink3, 0.8)
	y += iconS + 14
	c.DrawText(title, gfx.Rect{X: x, Y: y, W: w, H: titleH}, gfx.TextStyle{
		Family: th.FontSans, Size: 14, Weight: theme.LabelWeight, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Ellipsis: true,
	}, pal.Ink2)
	if hintH > 0 {
		c.DrawText(hint, gfx.Rect{X: x, Y: y + titleH + 6, W: w, H: hintH + 2}, hintSt, pal.Ink3)
	}
}

// keyNoBreak keeps a key combination such as Win+Alt+X on one line when the text around it
// wraps: DirectWrite may otherwise break after a "+".
func keyNoBreak(k string) string {
	return strings.ReplaceAll(k, "+", "\u2060+\u2060") // U+2060 WORD JOINER
}
