//go:build windows

// Package icons draws crisp 16x16 Fluent-style vector icons via Direct2D
// geometry so every toolbar, HUD, and button stays razor-sharp across
// 100%-300% DPI on Win10 and Win11 with zero font-glyph dependency.
package icons

import (
	"math"
	"sync"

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

	// Extended Fluent 2 Vector Icons for Capture, Annotation, Pin & Media HUDs
	Cursor
	Rect
	RectFilled
	Ellipse
	EllipseFilled
	Polyline
	LineStraight
	Arrow
	ArrowDouble
	Pencil
	Highlighter
	Serial
	Mosaic
	Blur
	AutoMosaic
	Eraser
	Spotlight
	Magnifier
	Watermark
	Undo
	Redo
	Broom
	OCR
	Table
	Formula
	Document
	QRCode
	LongShot
	RecordVideo
	RecordDot
	WindowPin
	Stitch
	ImageEditor
	Save
	QuickSave
	More
	GripDots
	Lock
	Unlock
	Topmost
	Play
	Pause
	Stop
	Mic
	MicOff
	Speaker
	SpeakerMute
	Folder
	ChevronLeft
	ChevronUp
	ScrollV
	ScrollH
	TrimTop
	TrimBottom
	Crop
	Bold
	RoundCorner
	ShadowEffect

	// Dedicated Image Viewer Fluent 2 Vector Icons
	ZoomIn
	ZoomOut
	RotateCCW
	RotateCW
	FlipH
	FlipV
	Checker
	Fullscreen
	Frameless
	Filmstrip
	BBox
	Compress

	// Settings row icons
	Power
	Database
	Mouse
	Key
	Monitor
	Note       // sticky note: a clipboard item's memo
	PinRestore // a pin with a turning arrow for its needle: bring back a closed pin
	Apps       // four tiles: every tool at a glance
	Cut        // scissors for Cut action
	Link       // diagonal chain link for Open URL action
	Mail       // envelope for Send Mail action
	BookOpen   // open book for AI Explain action
)

// Draw paints icon id centered inside dst with color col at standard 1.38 DIP stroke.
func Draw(c *gfx.Canvas, id ID, dst gfx.Rect, col gfx.Color) {
	DrawWeighted(c, id, dst, col, 1.0)
}

// DrawWeighted paints icon id centered inside dst with a custom stroke multiplier
// (e.g. 1.35 for bold crisp white app-icon glyphs on luminous gradient badges).
func DrawWeighted(c *gfx.Canvas, id ID, dst gfx.Rect, col gfx.Color, strokeScale float32) {
	if id == None || col.A <= 0 || dst.Empty() {
		return
	}
	if strokeScale <= 0 {
		strokeScale = 1.0
	}
	side := min(dst.W, dst.H)
	scale := side / 16.0
	ox := dst.X + (dst.W-side)*0.5
	oy := dst.Y + (dst.H-side)*0.5
	sw := max(1.0, 1.38*scale*strokeScale)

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
	ellipse := func(cx, cy, rx, ry float32, fill bool) {
		ax, ay := p(cx, cy)
		if fill {
			c.FillEllipse(ax, ay, rx*scale, ry*scale, col)
		} else {
			c.StrokeEllipse(ax, ay, rx*scale, ry*scale, sw, col)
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
	case Magnifier:
		circle(7.0, 7.0, 4.5, false)
		line(10.3, 10.3, 13.8, 13.8)
		line(5.0, 7.0, 9.0, 7.0)
		line(7.0, 5.0, 7.0, 9.0)
	case Close:
		line(3.6, 3.6, 12.4, 12.4)
		line(12.4, 3.6, 3.6, 12.4)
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
		line(2.8, 8.4, 6.4, 12.0)
		line(6.4, 12.0, 13.2, 4.2)
	case Edit, Pencil:
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{2.6, 13.4}, {3.5, 9.8}, {10.8, 2.5}, {13.5, 5.2}, {6.2, 12.5},
		}, true)
		line(9.3, 4.0, 12.0, 6.7)
	case Highlighter:
		// Angled chisel marker + underline bar
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{4.2, 11.2}, {4.8, 8.2}, {10.4, 2.6}, {13.2, 5.4}, {7.6, 11.0},
		}, true)
		rrect(2.4, 12.8, 11.2, 1.6, 0.8, true)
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
	case Broom:
		line(11.8, 2.4, 7.8, 6.8)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{5.8, 5.6}, {10.2, 8.8}, {7.6, 13.4}, {2.6, 10.2},
		}, true)
		line(4.4, 11.3, 6.0, 9.2)
		line(6.0, 12.3, 7.5, 10.2)
	case Plus:
		line(8.0, 3.2, 8.0, 12.8)
		line(3.2, 8.0, 12.8, 8.0)
	case ChevronDown:
		line(4.0, 6.2, 8.0, 10.2)
		line(8.0, 10.2, 12.0, 6.2)
	case ChevronUp:
		line(4.0, 10.0, 8.0, 6.0)
		line(8.0, 6.0, 12.0, 10.0)
	case ChevronRight:
		line(6.2, 4.0, 10.2, 8.0)
		line(10.2, 8.0, 6.2, 12.0)
	case ChevronLeft:
		line(10.0, 4.0, 6.0, 8.0)
		line(6.0, 8.0, 10.0, 12.0)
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
		line(2.6, 4.2, 9.2, 4.2)
		line(5.9, 2.5, 5.9, 4.2)
		line(4.0, 4.5, 8.2, 9.8)
		line(8.0, 4.5, 3.4, 10.2)
		line(9.4, 13.4, 11.5, 7.4)
		line(11.5, 7.4, 13.6, 13.4)
		line(10.1, 11.5, 12.9, 11.5)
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
		line(3.2, 3.4, 12.8, 3.4)
		line(3.2, 3.4, 3.2, 5.0)
		line(12.8, 3.4, 12.8, 5.0)
		line(8.0, 3.4, 8.0, 13.0)
		line(5.6, 13.0, 10.4, 13.0)
	case Bold:
		line(4.5, 3.0, 4.5, 13.0)
		rrect(4.5, 3.0, 5.5, 5.0, 2.2, false)
		rrect(4.5, 8.0, 6.2, 5.0, 2.3, false)
	case File, Document:
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{3.6, 2.2}, {9.6, 2.2}, {12.6, 5.2}, {12.6, 13.8}, {3.6, 13.8},
		}, true)
		line(9.6, 2.2, 9.6, 5.2)
		line(9.6, 5.2, 12.6, 5.2)
		if id == Document {
			line(5.6, 7.8, 10.6, 7.8)
			line(5.6, 10.4, 9.6, 10.4)
		}
	case Folder:
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{2.0, 4.0}, {6.4, 4.0}, {7.8, 5.6}, {14.0, 5.6}, {14.0, 12.8}, {2.0, 12.8},
		}, true)
	case Image, ImageEditor:
		rrect(2.2, 3.0, 11.6, 10.0, 1.6, false)
		circle(5.5, 6.0, 1.1, true)
		line(3.0, 11.6, 6.8, 8.2)
		line(6.8, 8.2, 9.2, 10.4)
		line(9.2, 10.4, 11.2, 8.4)
		line(11.2, 8.4, 13.0, 10.2)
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

	// --- Extended Annotation, Capture, Recognition & Media Icons ---
	case Cursor:
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{4.0, 2.2}, {4.0, 12.6}, {6.8, 10.0}, {8.8, 13.8}, {10.4, 13.0}, {8.4, 9.3}, {12.0, 9.3},
		}, true)
	case Rect:
		rrect(2.2, 3.0, 11.6, 10.0, 1.6, false)
	case RectFilled:
		rrect(2.4, 3.2, 11.2, 9.6, 1.6, true)
	case Ellipse:
		ellipse(8.0, 8.0, 5.8, 4.5, false)
	case EllipseFilled:
		ellipse(8.0, 8.0, 5.6, 4.3, true)
	case LineStraight:
		line(2.8, 13.2, 13.2, 2.8)
	case Polyline:
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{2.2, 12.2}, {6.0, 5.2}, {9.8, 10.2}, {13.8, 3.6},
		}, false)
		circle(6.0, 5.2, 1.1, true)
		circle(9.8, 10.2, 1.1, true)
	case Arrow:
		line(3.0, 13.0, 12.8, 3.2)
		line(7.4, 3.2, 12.8, 3.2)
		line(12.8, 3.2, 12.8, 8.6)
	case ArrowDouble:
		line(3.2, 12.8, 12.8, 3.2)
		line(8.2, 3.2, 12.8, 3.2)
		line(12.8, 3.2, 12.8, 7.8)
		line(3.2, 8.2, 3.2, 12.8)
		line(3.2, 12.8, 7.8, 12.8)
	case Serial:
		circle(8.0, 8.0, 5.6, false)
		line(6.6, 6.0, 8.1, 4.9)
		line(8.1, 4.9, 8.1, 11.1)
		line(6.5, 11.1, 9.8, 11.1)
	case Mosaic:
		rrect(2.4, 2.4, 11.2, 11.2, 1.5, false)
		rrect(3.0, 3.0, 3.3, 3.3, 0.3, true)
		rrect(9.7, 3.0, 3.3, 3.3, 0.3, true)
		rrect(6.35, 6.35, 3.3, 3.3, 0.3, true)
		rrect(3.0, 9.7, 3.3, 3.3, 0.3, true)
		rrect(9.7, 9.7, 3.3, 3.3, 0.3, true)
	case Blur:
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{8.0, 2.4}, {11.8, 7.8}, {12.2, 10.2}, {10.6, 12.8}, {8.0, 13.6},
			{5.4, 12.8}, {3.8, 10.2}, {4.2, 7.8},
		}, true)
		line(6.2, 10.6, 7.6, 11.6)
	case AutoMosaic:
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{8.0, 2.0}, {13.2, 4.0}, {12.8, 9.2}, {8.0, 13.8}, {3.2, 9.2}, {2.8, 4.0},
		}, true)
		line(5.8, 8.0, 7.4, 9.6)
		line(7.4, 9.6, 10.4, 6.4)
	case Eraser:
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{2.6, 10.0}, {8.8, 3.8}, {13.2, 8.2}, {8.2, 13.2}, {5.4, 13.2},
		}, true)
		line(6.0, 6.8, 10.4, 11.2)
		line(8.2, 13.2, 13.6, 13.2)
	case Spotlight:
		circle(8.0, 7.4, 3.4, false)
		line(8.0, 1.8, 8.0, 2.8)
		line(8.0, 12.0, 8.0, 13.4)
		line(2.4, 7.4, 3.4, 7.4)
		line(12.6, 7.4, 13.6, 7.4)
		line(4.0, 3.4, 4.8, 4.2)
		line(11.2, 10.6, 12.0, 11.4)
		line(12.0, 3.4, 11.2, 4.2)
		line(4.8, 10.6, 4.0, 11.4)
	case Watermark:
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{2.6, 8.6}, {8.6, 2.6}, {13.4, 2.6}, {13.4, 7.4}, {7.4, 13.4},
		}, true)
		circle(10.8, 5.2, 1.0, true)
	case Undo:
		line(3.0, 6.2, 6.2, 3.2)
		line(3.0, 6.2, 6.2, 9.2)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{3.4, 6.2}, {10.2, 6.2}, {12.4, 7.4}, {13.0, 9.6}, {12.2, 11.8}, {10.0, 12.8}, {6.2, 12.8},
		}, false)
	case Redo:
		line(13.0, 6.2, 9.8, 3.2)
		line(13.0, 6.2, 9.8, 9.2)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{12.6, 6.2}, {5.8, 6.2}, {3.6, 7.4}, {3.0, 9.6}, {3.8, 11.8}, {6.0, 12.8}, {9.8, 12.8},
		}, false)
	case OCR:
		// Viewfinder corner brackets + text scan lines
		line(2.4, 5.2, 2.4, 2.6)
		line(2.4, 2.6, 5.0, 2.6)
		line(11.0, 2.6, 13.6, 2.6)
		line(13.6, 2.6, 13.6, 5.2)
		line(2.4, 10.8, 2.4, 13.4)
		line(2.4, 13.4, 5.0, 13.4)
		line(11.0, 13.4, 13.6, 13.4)
		line(13.6, 13.4, 13.6, 10.8)
		line(5.0, 6.6, 11.0, 6.6)
		line(5.0, 9.4, 9.6, 9.4)
	case Table:
		rrect(2.2, 2.8, 11.6, 10.4, 1.4, false)
		line(2.2, 6.2, 13.8, 6.2)
		line(2.2, 9.6, 13.8, 9.6)
		line(6.2, 6.2, 6.2, 13.2)
		line(10.0, 6.2, 10.0, 13.2)
	case Formula:
		// Crisp Sigma ∑ symbol
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{12.2, 4.6}, {12.2, 3.2}, {4.0, 3.2}, {8.6, 8.0}, {4.0, 12.8}, {12.2, 12.8}, {12.2, 11.4},
		}, false)
	case QRCode:
		rrect(2.4, 2.4, 4.4, 4.4, 0.8, false)
		rrect(9.2, 2.4, 4.4, 4.4, 0.8, false)
		rrect(2.4, 9.2, 4.4, 4.4, 0.8, false)
		circle(10.2, 10.2, 0.9, true)
		circle(12.6, 10.2, 0.9, true)
		circle(10.2, 12.6, 0.9, true)
		circle(12.6, 12.6, 0.9, true)
	case LongShot, ScrollV:
		rrect(3.2, 2.0, 9.6, 12.0, 1.5, false)
		line(8.0, 4.6, 8.0, 11.4)
		line(5.8, 9.2, 8.0, 11.4)
		line(10.2, 9.2, 8.0, 11.4)
	case ScrollH:
		rrect(2.0, 3.2, 12.0, 9.6, 1.5, false)
		line(4.6, 8.0, 11.4, 8.0)
		line(9.2, 5.8, 11.4, 8.0)
		line(9.2, 10.2, 11.4, 8.0)
	case RecordVideo:
		rrect(2.0, 4.0, 8.4, 8.0, 1.6, false)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{10.4, 6.6}, {14.0, 4.6}, {14.0, 11.4}, {10.4, 9.4},
		}, true)
	case RecordDot:
		circle(8.0, 8.0, 5.4, false)
		circle(8.0, 8.0, 2.6, true)
	case WindowPin:
		rrect(2.2, 2.8, 11.6, 10.4, 1.6, false)
		line(2.2, 5.8, 13.8, 5.8)
		circle(8.0, 9.4, 1.6, true)
	case Stitch:
		rrect(2.2, 2.4, 11.6, 11.2, 1.6, false)
		line(8.0, 2.4, 8.0, 13.6)
		line(8.0, 8.0, 13.8, 8.0)
	case Save:
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{2.8, 2.6}, {11.0, 2.6}, {13.4, 5.0}, {13.4, 13.4}, {2.8, 13.4},
		}, true)
		rrect(5.2, 2.6, 5.0, 3.4, 0.6, false)
		rrect(4.8, 8.8, 6.4, 4.6, 0.8, false)
	case QuickSave:
		line(8.0, 2.4, 8.0, 10.4)
		line(5.2, 7.8, 8.0, 10.6)
		line(10.8, 7.8, 8.0, 10.6)
		line(3.0, 11.0, 3.0, 13.2)
		line(3.0, 13.2, 13.0, 13.2)
		line(13.0, 13.2, 13.0, 11.0)
	case More:
		circle(3.8, 8.0, 1.15, true)
		circle(8.0, 8.0, 1.15, true)
		circle(12.2, 8.0, 1.15, true)
	case GripDots:
		for _, gy := range []float32{4.2, 8.0, 11.8} {
			circle(5.8, gy, 0.95, true)
			circle(10.2, gy, 0.95, true)
		}
	case Lock:
		rrect(3.4, 7.2, 9.2, 6.4, 1.4, false)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{5.4, 7.2}, {5.4, 4.8}, {6.4, 3.0}, {8.0, 2.6}, {9.6, 3.0}, {10.6, 4.8}, {10.6, 7.2},
		}, false)
	case Unlock:
		rrect(3.4, 7.2, 9.2, 6.4, 1.4, false)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{5.4, 7.2}, {5.4, 4.6}, {6.6, 2.8}, {8.8, 2.6}, {10.6, 3.6},
		}, false)
	case Topmost:
		line(3.2, 3.0, 12.8, 3.0)
		line(8.0, 5.4, 8.0, 13.2)
		line(5.0, 8.4, 8.0, 5.4)
		line(11.0, 8.4, 8.0, 5.4)
	case Play:
		drawPolyline(c, ox, oy, scale, sw, col, true, [][2]float32{
			{4.4, 3.0}, {12.8, 8.0}, {4.4, 13.0},
		}, true)
	case Pause:
		rrect(4.2, 3.2, 2.4, 9.6, 0.8, true)
		rrect(9.4, 3.2, 2.4, 9.6, 0.8, true)
	case Stop:
		rrect(3.6, 3.6, 8.8, 8.8, 1.4, true)
	case Mic, MicOff:
		rrect(6.0, 2.2, 4.0, 6.8, 2.0, false)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{4.0, 7.6}, {4.4, 10.2}, {8.0, 11.4}, {11.6, 10.2}, {12.0, 7.6},
		}, false)
		line(8.0, 11.4, 8.0, 13.8)
		line(5.8, 13.8, 10.2, 13.8)
		if id == MicOff {
			line(2.8, 2.8, 13.2, 13.2)
		}
	case Speaker, SpeakerMute:
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{2.6, 6.2}, {5.4, 6.2}, {8.8, 3.4}, {8.8, 12.6}, {5.4, 9.8}, {2.6, 9.8},
		}, true)
		if id == SpeakerMute {
			line(10.8, 6.2, 13.8, 9.8)
			line(13.8, 6.2, 10.8, 9.8)
		} else {
			line(11.0, 5.8, 12.0, 8.0)
			line(12.0, 8.0, 11.0, 10.2)
			line(12.6, 4.2, 14.0, 8.0)
			line(14.0, 8.0, 12.6, 11.8)
		}
	case TrimTop:
		line(2.6, 3.4, 13.4, 3.4)
		line(8.0, 12.8, 8.0, 5.8)
		line(5.4, 8.4, 8.0, 5.8)
		line(10.6, 8.4, 8.0, 5.8)
	case TrimBottom:
		line(2.6, 12.6, 13.4, 12.6)
		line(8.0, 3.2, 8.0, 10.2)
		line(5.4, 7.6, 8.0, 10.2)
		line(10.6, 7.6, 8.0, 10.2)
	case Crop:
		line(4.8, 2.2, 4.8, 11.2)
		line(4.8, 11.2, 13.8, 11.2)
		line(2.2, 4.8, 11.2, 4.8)
		line(11.2, 4.8, 11.2, 13.8)
	case RoundCorner:
		line(3.2, 12.8, 3.2, 7.4)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{3.2, 7.4}, {3.8, 5.0}, {5.0, 3.8}, {7.4, 3.2},
		}, false)
		line(7.4, 3.2, 12.8, 3.2)
	case ShadowEffect:
		rrect(2.4, 2.4, 8.8, 8.8, 1.5, false)
		line(5.2, 13.4, 12.4, 13.4)
		line(12.4, 13.4, 13.4, 12.4)
		line(13.4, 12.4, 13.4, 5.2)
	case ZoomIn:
		circle(6.8, 6.8, 4.6, false)
		line(10.2, 10.2, 13.8, 13.8)
		line(4.7, 6.8, 8.9, 6.8)
		line(6.8, 4.7, 6.8, 8.9)
	case ZoomOut:
		circle(6.8, 6.8, 4.6, false)
		line(10.2, 10.2, 13.8, 13.8)
		line(4.7, 6.8, 8.9, 6.8)
	case RotateCCW:
		// Open circular arc sweeping CCW to top-left + crisp arrowhead
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{3.8, 6.0}, {4.9, 3.8}, {7.4, 2.8}, {10.2, 3.3},
			{12.4, 5.2}, {13.2, 8.0}, {12.4, 10.8}, {10.2, 12.7},
			{7.4, 13.2}, {4.9, 12.2},
		}, false)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{2.6, 3.2}, {3.6, 6.2}, {6.6, 5.6},
		}, false)
	case RotateCW:
		// Open circular arc sweeping CW to top-right + crisp arrowhead
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{12.2, 6.0}, {11.1, 3.8}, {8.6, 2.8}, {5.8, 3.3},
			{3.6, 5.2}, {2.8, 8.0}, {3.6, 10.8}, {5.8, 12.7},
			{8.6, 13.2}, {11.1, 12.2},
		}, false)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{13.4, 3.2}, {12.4, 6.2}, {9.4, 5.6},
		}, false)
	case FlipH:
		// Vertical center mirror line + filled left triangle + stroked right triangle
		line(8.0, 2.4, 8.0, 13.6)
		drawPolyline(c, ox, oy, scale, sw, col, true, [][2]float32{
			{6.0, 4.0}, {2.2, 12.2}, {6.0, 12.2},
		}, true)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{10.0, 4.2}, {13.6, 12.0}, {10.0, 12.0},
		}, true)
	case FlipV:
		// Horizontal center mirror line + filled top triangle + stroked bottom triangle
		line(2.4, 8.0, 13.6, 8.0)
		drawPolyline(c, ox, oy, scale, sw, col, true, [][2]float32{
			{4.0, 6.0}, {12.2, 2.2}, {12.2, 6.0},
		}, true)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{4.2, 10.0}, {12.0, 13.6}, {12.0, 10.0},
		}, true)
	case Checker:
		// Crisp 2x2 transparency checkerboard inside rounded frame
		rrect(2.4, 2.4, 11.2, 11.2, 1.8, false)
		rrect(3.2, 3.2, 4.8, 4.8, 0.4, true)
		rrect(8.0, 8.0, 4.8, 4.8, 0.4, true)
	case Fullscreen:
		// Four outward corner expansion brackets
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{{2.6, 6.2}, {2.6, 2.6}, {6.2, 2.6}}, false)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{{9.8, 2.6}, {13.4, 2.6}, {13.4, 6.2}}, false)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{{2.6, 9.8}, {2.6, 13.4}, {6.2, 13.4}}, false)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{{9.8, 13.4}, {13.4, 13.4}, {13.4, 9.8}}, false)
	case Frameless:
		// Borderless floating canvas with subtle corner ticks + inner card
		rrect(4.2, 4.2, 7.6, 7.6, 1.4, false)
		line(2.2, 3.2, 2.2, 5.2)
		line(2.2, 10.8, 2.2, 12.8)
		line(13.8, 3.2, 13.8, 5.2)
		line(13.8, 10.8, 13.8, 12.8)
	case Filmstrip:
		// Main preview frame on top + 3 thumbnail tiles on bottom
		rrect(2.2, 2.2, 11.6, 7.2, 1.4, false)
		rrect(2.2, 11.0, 3.2, 2.8, 0.7, true)
		rrect(6.4, 11.0, 3.2, 2.8, 0.7, true)
		rrect(10.6, 11.0, 3.2, 2.8, 0.7, true)
	case BBox:
		// Coordinate bounding-box frame with 4 solid corner handles + center crosshair
		rrect(3.4, 3.4, 9.2, 9.2, 1.0, false)
		rrect(1.8, 1.8, 2.8, 2.8, 0.6, true)
		rrect(11.4, 1.8, 2.8, 2.8, 0.6, true)
		rrect(1.8, 11.4, 2.8, 2.8, 0.6, true)
		rrect(11.4, 11.4, 2.8, 2.8, 0.6, true)
		line(8.0, 6.0, 8.0, 10.0)
		line(6.0, 8.0, 10.0, 8.0)
	case Compress:
		// Two arrows squeezing onto a centre line.
		line(2.6, 8.0, 13.4, 8.0)
		line(8.0, 1.8, 8.0, 5.8)
		line(5.8, 3.8, 8.0, 5.8)
		line(10.2, 3.8, 8.0, 5.8)
		line(8.0, 14.2, 8.0, 10.2)
		line(5.8, 12.2, 8.0, 10.2)
		line(10.2, 12.2, 8.0, 10.2)
	case Power:
		// An open ring with a stroke through the gap at the top.
		arc := make([][2]float32, 0, 16)
		for i := 0; i <= 15; i++ {
			a := (-55.0 + 290.0*float64(i)/15.0) * math.Pi / 180
			arc = append(arc, [2]float32{8.0 + 5.2*float32(math.Cos(a)), 8.6 + 5.2*float32(math.Sin(a))})
		}
		drawPolyline(c, ox, oy, scale, sw, col, false, arc, false)
		line(8.0, 2.0, 8.0, 7.6)
	case Apps:
		rrect(2.6, 2.6, 4.6, 4.6, 1.2, false)
		rrect(8.8, 2.6, 4.6, 4.6, 1.2, false)
		rrect(2.6, 8.8, 4.6, 4.6, 1.2, false)
		rrect(8.8, 8.8, 4.6, 4.6, 1.2, false)
	case PinRestore:
		// A slightly smaller pin, with a counter-clockwise arrow tucked into the corner its
		// head leaves free: the pin comes back.
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{7.7, 1.8}, {11.4, 5.5}, {9.5, 6.9}, {8.7, 8.8}, {4.4, 4.5}, {6.3, 3.7},
		}, true)
		line(6.5, 6.7, 2.4, 10.8)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{12.0, 9.5}, {10.2, 10.2}, {9.5, 12.0}, {10.2, 13.8}, {12.0, 14.5}, {13.8, 13.8}, {14.5, 12.0},
		}, false)
		line(14.5, 12.0, 13.3, 10.9)
		line(14.5, 12.0, 15.4, 10.6)
	case Note:
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{{2.5, 2.5}, {13.5, 2.5}, {13.5, 9.5}, {9.5, 13.5}, {2.5, 13.5}}, true)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{{13.5, 9.5}, {9.5, 9.5}, {9.5, 13.5}}, false)
		line(5.2, 5.8, 10.8, 5.8)
		line(5.2, 8.6, 7.6, 8.6)
	case Database:
		ellipse(8.0, 4.2, 4.8, 1.8, false)
		line(3.2, 4.2, 3.2, 11.8)
		line(12.8, 4.2, 12.8, 11.8)
		for _, cy := range []float32{8.0, 11.8} {
			half := make([][2]float32, 0, 10)
			for i := 0; i <= 9; i++ {
				a := math.Pi * float64(i) / 9
				half = append(half, [2]float32{8.0 + 4.8*float32(math.Cos(a)), cy + 1.8*float32(math.Sin(a))})
			}
			drawPolyline(c, ox, oy, scale, sw, col, false, half, false)
		}
	case Mouse:
		rrect(4.4, 2.2, 7.2, 11.6, 3.6, false)
		line(8.0, 2.4, 8.0, 6.2)
	case Key:
		circle(5.4, 10.6, 2.8, false)
		line(7.4, 8.6, 13.0, 3.0)
		line(11.2, 4.8, 12.8, 6.4)
		line(9.4, 6.6, 10.8, 8.0)
	case Monitor:
		rrect(2.0, 2.8, 12.0, 8.4, 1.4, false)
		line(8.0, 11.2, 8.0, 13.4)
		line(5.2, 13.4, 10.8, 13.4)
	case Cut:
		circle(4.6, 11.4, 2.1, false)
		circle(11.4, 11.4, 2.1, false)
		line(5.8, 9.6, 12.2, 2.8)
		line(10.2, 9.6, 3.8, 2.8)
	case Link:
		line(6.0, 10.0, 10.0, 6.0)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{7.2, 4.4}, {9.4, 2.4}, {11.8, 2.4}, {13.6, 4.2}, {13.6, 6.6}, {11.6, 8.8},
		}, false)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{8.8, 11.6}, {6.6, 13.6}, {4.2, 13.6}, {2.4, 11.8}, {2.4, 9.4}, {4.4, 7.2},
		}, false)
	case Mail:
		rrect(2.0, 3.4, 12.0, 9.2, 1.5, false)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{2.6, 4.4}, {8.0, 8.8}, {13.4, 4.4},
		}, false)
	case BookOpen:
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{8.0, 4.2}, {5.4, 3.0}, {2.2, 3.4}, {2.2, 12.2}, {5.4, 11.8}, {8.0, 13.0},
		}, true)
		drawPolyline(c, ox, oy, scale, sw, col, false, [][2]float32{
			{8.0, 4.2}, {10.6, 3.0}, {13.8, 3.4}, {13.8, 12.2}, {10.6, 11.8}, {8.0, 13.0},
		}, true)
	}
}

type polyGeoKey struct {
	fac    *com.ID2D1Factory1
	scaleQ uint16
	flags  uint8
	hash   uint64
}

var (
	polyGeoMu    sync.Mutex
	polyGeoCache = make(map[polyGeoKey]*com.ID2D1PathGeometry, 128)
)

func hashPolyPoints(pts [][2]float32) uint64 {
	var h uint64 = 14695981039346656037
	for _, pt := range pts {
		ux := uint64(math.Float32bits(pt[0]))
		uy := uint64(math.Float32bits(pt[1]))
		h ^= ux
		h *= 1099511628211
		h ^= uy
		h *= 1099511628211
	}
	return h
}

func drawPolyline(c *gfx.Canvas, ox, oy, scale, sw float32, col gfx.Color, filled bool, pts [][2]float32, closed bool) {
	if len(pts) < 2 || col.A <= 0 {
		return
	}
	fac := c.D2DFactory()
	if fac == nil {
		return
	}
	scaleQ := uint16(math.Round(float64(scale) * 64.0))
	sc := float32(scaleQ) / 64.0
	var flags uint8
	if filled {
		flags |= 1
	}
	if closed {
		flags |= 2
	}
	key := polyGeoKey{
		fac:    fac,
		scaleQ: scaleQ,
		flags:  flags,
		hash:   hashPolyPoints(pts),
	}

	polyGeoMu.Lock()
	geo := polyGeoCache[key]
	if geo == nil && len(polyGeoCache) >= 512 {
		for k, g := range polyGeoCache {
			com.Release(&g)
			delete(polyGeoCache, k)
		}
	}
	polyGeoMu.Unlock()

	if geo == nil {
		built, err := fac.CreatePathGeometry()
		if err != nil {
			return
		}
		sink, err := built.Open()
		if err != nil {
			com.Release(&built)
			return
		}
		beginMode := com.D2D1_FIGURE_BEGIN_HOLLOW
		if filled {
			beginMode = com.D2D1_FIGURE_BEGIN_FILLED
		}
		sink.BeginFigure(com.D2D1_POINT_2F{X: pts[0][0] * sc, Y: pts[0][1] * sc}, beginMode)
		for _, pt := range pts[1:] {
			sink.AddLine(com.D2D1_POINT_2F{X: pt[0] * sc, Y: pt[1] * sc})
		}
		endMode := com.D2D1_FIGURE_END_OPEN
		if closed {
			endMode = com.D2D1_FIGURE_END_CLOSED
		}
		sink.EndFigure(endMode)
		sink.Close()
		com.Release(&sink)

		polyGeoMu.Lock()
		if existing := polyGeoCache[key]; existing != nil {
			com.Release(&built)
			geo = existing
		} else {
			polyGeoCache[key] = built
			geo = built
		}
		polyGeoMu.Unlock()
	}

	c.PushTransform(com.MatrixTranslation(ox, oy))
	c.DrawPath(geo, col, sw, filled)
	c.PopTransform()
}
