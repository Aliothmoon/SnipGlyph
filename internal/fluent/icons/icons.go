//go:build windows

// Package icons draws crisp 16x16 Fluent-style vector icons via Direct2D
// PathGeometry so icons stay sharp across 100%-250% DPI on Win10 and Win11.
package icons

import (
	"math"

	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
)

type ID uint8

const (
	None ID = iota
	Search
	Close
	Minimize
	Maximize
	Restore
	Pin
	PinFilled
	Copy
	Check
	Edit
	Trash
	Plus
	ChevronDown
	ChevronRight
	Settings
	Palette
	Keyboard
	Translate
	History
	Clipboard
	Camera
	Text
	File
	Image
	Eye
	EyeOff
	Clear
	Refresh
	Globe
	Exit
	Info
	Warning
	Sparkles
	Menu
	PanelLeft
)

// Draw paints icon id centered inside dst with color col at 1.35 DIP stroke.
func Draw(c *gfx.Canvas, id ID, dst gfx.Rect, col gfx.Color) {
	if id == None || col.A <= 0 || dst.Empty() {
		return
	}
	side := min(dst.W, dst.H)
	scale := side / 16.0
	ox := dst.X + (dst.W-side)*0.5
	oy := dst.Y + (dst.H-side)*0.5
	sw := max(1.0, 1.35*scale)

	p := func(x, y float32) (float32, float32) {
		return ox + x*scale, oy + y*scale
	}
	line := func(x0, y0, x1, y1 float32) {
		ax, ay := p(x0, y0)
		bx, by := p(x1, y1)
		c.Line(ax, ay, bx, by, col, sw, true)
	}
	circle := func(cx, cy, r float32, fill bool) {
		ax, ay := p(cx, cy)
		if fill {
			c.FillCircle(ax, ay, r*scale, col)
		} else {
			c.StrokeCircle(ax, ay, r*scale, col, sw)
		}
	}
	rrect := func(x, y, w, h, r float32, fill bool) {
		ax, ay := p(x, y)
		rc := gfx.Rect{X: ax, Y: ay, W: w * scale, H: h * scale}
		if fill {
			c.FillRoundedRect(rc, r*scale, col)
		} else {
			c.StrokeRoundedRect(rc, r*scale, col, sw)
		}
	}

	switch id {
	case Search:
		circle(7.2, 7.2, 4.4, false)
		line(10.5, 10.5, 13.8, 13.8)
	case Close:
		line(3.8, 3.8, 12.2, 12.2)
		line(12.2, 3.8, 3.8, 12.2)
	case Clear:
		circle(8, 8, 5.8, false)
		line(5.8, 5.8, 10.2, 10.2)
		line(10.2, 5.8, 5.8, 10.2)
	case Minimize:
		line(3.5, 8.2, 12.5, 8.2)
	case Maximize:
		rrect(3.2, 3.2, 9.6, 9.6, 1.4, false)
	case Restore:
		rrect(3.0, 5.0, 8.0, 8.0, 1.2, false)
		line(5.5, 5.0, 5.5, 3.2)
		line(5.5, 3.2, 12.8, 3.2)
		line(12.8, 3.2, 12.8, 10.5)
		line(12.8, 10.5, 11.0, 10.5)
	case Pin, PinFilled:
		// Diagonal thumbtack (45 deg)
		drawPolyline(c, ox, oy, scale, sw, col, id == PinFilled, [][2]float32{
			{9.2, 2.4}, {13.6, 6.8}, {11.4, 8.4}, {10.4, 10.6}, {5.4, 5.6}, {7.6, 4.6},
		}, true)
		line(7.8, 8.2, 3.0, 13.0)
	case Copy:
		rrect(5.4, 5.4, 7.6, 8.4, 1.5, false)
		line(3.2, 10.4, 3.2, 3.8)
		line(3.2, 3.8, 4.0, 3.0)
		line(4.0, 3.0, 10.2, 3.0)
	case Check:
		line(3.2, 8.3, 6.6, 11.6)
		line(6.6, 11.6, 13.0, 4.6)
	case Edit:
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{3.0, 13.0}, {3.8, 9.8}, {10.8, 2.8}, {13.2, 5.2}, {6.2, 12.2},
		}, true)
	case Trash:
		line(3.2, 4.5, 12.8, 4.5)
		line(6.2, 4.5, 6.8, 2.8)
		line(6.8, 2.8, 9.2, 2.8)
		line(9.2, 2.8, 9.8, 4.5)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{4.4, 4.5}, {5.0, 13.2}, {11.0, 13.2}, {11.6, 4.5},
		}, false)
		line(6.8, 7.0, 7.0, 11.0)
		line(9.2, 7.0, 9.0, 11.0)
	case Plus:
		line(8.0, 3.2, 8.0, 12.8)
		line(3.2, 8.0, 12.8, 8.0)
	case ChevronDown:
		line(4.0, 6.2, 8.0, 10.2)
		line(8.0, 10.2, 12.0, 6.2)
	case ChevronRight:
		line(6.2, 4.0, 10.2, 8.0)
		line(10.2, 8.0, 6.2, 12.0)
	case Settings:
		circle(8.0, 8.0, 2.4, false)
		circle(8.0, 8.0, 5.0, false)
		for i := 0; i < 8; i++ {
			ang := float64(i) * math.Pi / 4.0
			cosA, sinA := float32(math.Cos(ang)), float32(math.Sin(ang))
			line(8.0+cosA*5.0, 8.0+sinA*5.0, 8.0+cosA*6.4, 8.0+sinA*6.4)
		}
	case Palette:
		circle(8.0, 8.0, 5.5, false)
		circle(6.2, 6.5, 0.9, true)
		circle(9.5, 6.0, 0.9, true)
		circle(10.6, 8.8, 0.9, true)
		circle(6.4, 9.8, 0.9, true)
	case Keyboard:
		rrect(2.0, 4.0, 12.0, 8.0, 1.6, false)
		line(4.4, 6.8, 5.2, 6.8)
		line(7.4, 6.8, 8.6, 6.8)
		line(10.8, 6.8, 11.6, 6.8)
		line(5.2, 9.6, 10.8, 9.6)
	case Translate:
		// Stylized A / 文 glyph
		line(2.8, 4.2, 9.2, 4.2)
		line(6.0, 2.6, 6.0, 4.2)
		line(4.2, 4.5, 8.2, 9.8)
		line(8.0, 4.5, 3.6, 10.2)
		line(9.4, 13.2, 11.4, 7.6)
		line(11.4, 7.6, 13.4, 13.2)
		line(10.1, 11.4, 12.7, 11.4)
	case History:
		circle(8.4, 8.0, 5.2, false)
		line(8.4, 5.0, 8.4, 8.2)
		line(8.4, 8.2, 10.8, 9.6)
		line(2.4, 5.4, 3.4, 7.6)
		line(2.4, 5.4, 4.8, 5.0)
	case Clipboard:
		rrect(3.4, 3.4, 9.2, 10.6, 1.6, false)
		rrect(5.8, 2.0, 4.4, 2.6, 1.0, false)
		line(5.6, 7.4, 10.4, 7.4)
		line(5.6, 10.2, 9.0, 10.2)
	case Camera:
		rrect(2.2, 4.4, 11.6, 8.6, 1.8, false)
		line(5.2, 4.4, 6.4, 2.8)
		line(6.4, 2.8, 9.6, 2.8)
		line(9.6, 2.8, 10.8, 4.4)
		circle(8.0, 8.7, 2.2, false)
	case Text:
		line(3.2, 4.0, 12.8, 4.0)
		line(8.0, 4.0, 8.0, 13.0)
		line(5.8, 13.0, 10.2, 13.0)
	case File:
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{4.0, 2.4}, {9.4, 2.4}, {12.4, 5.4}, {12.4, 13.6}, {4.0, 13.6},
		}, true)
		line(9.4, 2.4, 9.4, 5.4)
		line(9.4, 5.4, 12.4, 5.4)
	case Image:
		rrect(2.4, 3.0, 11.2, 10.0, 1.6, false)
		circle(5.6, 6.0, 1.1, true)
		line(3.2, 11.6, 6.8, 8.2)
		line(6.8, 8.2, 9.2, 10.4)
		line(9.2, 10.4, 11.2, 8.4)
		line(11.2, 8.4, 12.8, 10.2)
	case Eye:
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{2.2, 8.0}, {5.0, 4.8}, {8.0, 4.2}, {11.0, 4.8}, {13.8, 8.0},
			{11.0, 11.2}, {8.0, 11.8}, {5.0, 11.2},
		}, true)
		circle(8.0, 8.0, 1.8, false)
	case EyeOff:
		line(2.8, 2.8, 13.2, 13.2)
		circle(8.0, 8.0, 2.0, false)
		line(3.0, 9.0, 5.4, 11.0)
		line(10.6, 5.0, 13.0, 7.0)
	case Refresh:
		circle(8.0, 8.0, 4.8, false)
		line(11.2, 3.2, 12.4, 5.8)
		line(12.4, 5.8, 9.6, 5.8)
	case Globe:
		circle(8.0, 8.0, 5.4, false)
		line(2.8, 8.0, 13.2, 8.0)
		line(8.0, 2.6, 8.0, 13.4)
	case Exit:
		line(6.8, 3.2, 3.2, 3.2)
		line(3.2, 3.2, 3.2, 12.8)
		line(3.2, 12.8, 6.8, 12.8)
		line(6.6, 8.0, 13.0, 8.0)
		line(10.4, 5.4, 13.0, 8.0)
		line(10.4, 10.6, 13.0, 8.0)
	case Info:
		circle(8.0, 8.0, 5.5, false)
		circle(8.0, 5.4, 0.7, true)
		line(8.0, 7.4, 8.0, 11.2)
	case Warning:
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{8.0, 2.6}, {13.6, 12.8}, {2.4, 12.8},
		}, true)
		line(8.0, 6.4, 8.0, 9.4)
		circle(8.0, 11.2, 0.7, true)
	case Sparkles:
		line(8.0, 2.2, 8.0, 13.8)
		line(2.2, 8.0, 13.8, 8.0)
		line(4.8, 4.8, 11.2, 11.2)
		line(11.2, 4.8, 4.8, 11.2)
	case Menu:
		line(2.6, 4.5, 13.4, 4.5)
		line(2.6, 8.0, 13.4, 8.0)
		line(2.6, 11.5, 13.4, 11.5)
	case PanelLeft:
		rrect(2.2, 2.8, 11.6, 10.4, 1.8, false)
		line(6.2, 2.8, 6.2, 13.2)
	}
}

func drawPolyline(c *gfx.Canvas, ox, oy, scale, sw float32, col gfx.Color, filled bool, pts [][2]float32, closed bool) {
	if len(pts) < 2 {
		return
	}
	geo, err := c.Device().D2DFactory.CreatePathGeometry()
	if err != nil {
		return
	}
	defer com.Release(&geo)
	sink, err := geo.Open()
	if err != nil {
		return
	}
	beginMode := com.D2D1_FIGURE_BEGIN_HOLLOW
	if filled {
		beginMode = com.D2D1_FIGURE_BEGIN_FILLED
	}
	sink.BeginFigure(com.D2D1_POINT_2F{X: ox + pts[0][0]*scale, Y: oy + pts[0][1]*scale}, beginMode)
	for _, pt := range pts[1:] {
		sink.AddLine(com.D2D1_POINT_2F{X: ox + pt[0]*scale, Y: oy + pt[1]*scale})
	}
	endMode := com.D2D1_FIGURE_END_OPEN
	if closed {
		endMode = com.D2D1_FIGURE_END_CLOSED
	}
	sink.EndFigure(endMode)
	sink.Close()
	com.Release(&sink)
	c.DrawPath(geo, col, sw, filled)
}
