//go:build windows

// Package gfx provides a pure-Go (CGO_ENABLED=0) Direct3D 11, DirectComposition,
// Direct2D, and DirectWrite rendering engine for Fluent/Mica Windows UIs.
package gfx

import "SnipGlyph/internal/gfx/com"

// Color is a straight-alpha sRGB color with components in [0, 1].
type Color struct {
	R, G, B, A float32
}

func RGBA(r, g, b uint8, a float32) Color {
	return Color{
		R: float32(r) / 255.0,
		G: float32(g) / 255.0,
		B: float32(b) / 255.0,
		A: clamp01(a),
	}
}

func RGB(r, g, b uint8) Color { return RGBA(r, g, b, 1) }

func Hex(rgb uint32, a float32) Color {
	return RGBA(uint8((rgb>>16)&0xFF), uint8((rgb>>8)&0xFF), uint8(rgb&0xFF), a)
}

func (c Color) WithAlpha(a float32) Color {
	c.A = clamp01(a)
	return c
}

func (c Color) MulAlpha(factor float32) Color {
	c.A = clamp01(c.A * factor)
	return c
}

func (c Color) Lerp(o Color, t float32) Color {
	t = clamp01(t)
	a := c.A + (o.A-c.A)*t
	if a <= 1e-6 {
		return Color{}
	}
	inv := 1.0 / a
	r := (c.R*c.A + (o.R*o.A-c.R*c.A)*t) * inv
	g := (c.G*c.A + (o.G*o.A-c.G*c.A)*t) * inv
	b := (c.B*c.A + (o.B*o.A-c.B*c.A)*t) * inv
	return Color{
		R: clamp01(r),
		G: clamp01(g),
		B: clamp01(b),
		A: clamp01(a),
	}
}

func (c Color) D2D() com.D2D1_COLOR_F {
	return com.D2D1_COLOR_F{R: c.R, G: c.G, B: c.B, A: c.A}
}

func clamp01(v float32) float32 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// Point is a 2D point in DIPs.
type Point struct {
	X, Y float32
}

// Rect is an axis-aligned rectangle in DIPs.
type Rect struct {
	X, Y, W, H float32
}

func (r Rect) Right() float32  { return r.X + r.W }
func (r Rect) Bottom() float32 { return r.Y + r.H }
func (r Rect) Empty() bool     { return r.W <= 0 || r.H <= 0 }

func (r Rect) Contains(x, y float32) bool {
	return x >= r.X && x < r.X+r.W && y >= r.Y && y < r.Y+r.H
}

func (r Rect) Inset(dx, dy float32) Rect {
	return Rect{X: r.X + dx, Y: r.Y + dy, W: max(0, r.W-2*dx), H: max(0, r.H-2*dy)}
}

func (r Rect) Offset(dx, dy float32) Rect {
	return Rect{X: r.X + dx, Y: r.Y + dy, W: r.W, H: r.H}
}

func (r Rect) D2D() com.D2D1_RECT_F {
	return com.D2D1_RECT_F{Left: r.X, Top: r.Y, Right: r.X + r.W, Bottom: r.Y + r.H}
}

func (r Rect) Rounded(radius float32) com.D2D1_ROUNDED_RECT {
	return com.D2D1_ROUNDED_RECT{Rect: r.D2D(), RadiusX: radius, RadiusY: radius}
}
