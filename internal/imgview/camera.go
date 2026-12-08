package imgview

import (
	"math"

	"SnipGlyph/internal/gfx"
)

// ZoomMode matches all 6 ImageGlass zoom modes plus explicit 1:1 Actual Pixel viewing.
type ZoomMode uint8

const (
	ZoomAuto          ZoomMode = iota // Fit within viewport, capped at 1:1 physical pixels (never blurs small captures)
	ZoomLock                          // Preserve exact zoom percentage across image switches (A/B inspection)
	ZoomFit                           // Always scale image (up or down) to fit completely inside viewport
	ZoomFill                          // Cover entire viewport preserving aspect ratio
	ZoomScaleToWidth                  // Fit image width to viewport width
	ZoomScaleToHeight                 // Fit image height to viewport height
	ZoomActual                        // Exact 1:1 physical pixel size (1 image pixel = 1 screen pixel)
)

func (m ZoomMode) String() string {
	switch m {
	case ZoomLock:
		return "lock"
	case ZoomFit:
		return "fit"
	case ZoomFill:
		return "fill"
	case ZoomScaleToWidth:
		return "width"
	case ZoomScaleToHeight:
		return "height"
	case ZoomActual:
		return "actual"
	default:
		return "auto"
	}
}

func ParseZoomMode(s string) ZoomMode {
	switch s {
	case "lock":
		return ZoomLock
	case "fit":
		return ZoomFit
	case "fill":
		return ZoomFill
	case "width":
		return ZoomScaleToWidth
	case "height":
		return ZoomScaleToHeight
	case "actual":
		return ZoomActual
	default:
		return ZoomAuto
	}
}

// DefaultZoomSteps mirrors smooth photographic/CAD zoom stops (in physical scale factors).
var DefaultZoomSteps = []float32{
	0.05, 0.08, 0.10, 0.125, 0.16, 0.20, 0.25, 0.33, 0.50, 0.67, 0.75,
	1.00, 1.25, 1.50, 2.00, 2.50, 3.00, 4.00, 5.00, 6.00, 8.00, 12.0, 16.0, 24.0, 32.0, 48.0, 64.0,
}

// Camera manages DPI-aware image-to-viewport zoom, pan, free-pan margins, and coordinate mapping.
// Zoom is expressed as physical pixel ratio (1.0 == 1 image pixel == 1 physical display pixel).
type Camera struct {
	Mode      ZoomMode
	Zoom      float32 // physical pixel scale (1.0 = 100% actual pixels)
	PanX      float32 // offset in DIP from viewport center
	PanY      float32
	LockPan   bool    // when Mode == ZoomLock, also preserve PanX/PanY across image switches
	FreePan   bool    // allow panning past image edges (free & built-in, no paywall)
	MarginDIP float32 // viewport padding DIP when computing Fit/Auto
	MinZoom   float32
	MaxZoom   float32
	ZoomSteps []float32
}

// NewCamera constructs a Camera with balanced defaults.
func NewCamera() Camera {
	return Camera{
		Mode:      ZoomAuto,
		Zoom:      1.0,
		FreePan:   true,
		MarginDIP: 16,
		MinZoom:   0.02,
		MaxZoom:   64.0,
		ZoomSteps: DefaultZoomSteps,
	}
}

// DIPPerImagePx converts physical Zoom ratio into DIPs per image pixel at the given monitor DPI.
func (c *Camera) DIPPerImagePx(dpi float32) float32 {
	if dpi <= 0 {
		dpi = 96
	}
	return c.Zoom * (96.0 / dpi)
}

// ComputeModeZoom computes the physical pixel Zoom factor for the requested mode.
func (c *Camera) ComputeModeZoom(imgW, imgH, viewW, viewH, dpi float32, mode ZoomMode) float32 {
	if imgW <= 0 || imgH <= 0 || viewW <= 0 || viewH <= 0 {
		return 1.0
	}
	if dpi <= 0 {
		dpi = 96
	}
	pad := c.MarginDIP * 2
	availW := viewW - pad
	availH := viewH - pad
	if availW < 32 {
		availW = viewW
	}
	if availH < 32 {
		availH = viewH
	}
	// Available physical pixels inside viewport
	availPxW := availW * dpi / 96.0
	availPxH := availH * dpi / 96.0

	var z float32
	switch mode {
	case ZoomActual:
		z = 1.0
	case ZoomLock:
		z = c.Zoom
	case ZoomFit:
		z = min(availPxW/imgW, availPxH/imgH)
	case ZoomFill:
		z = max(availPxW/imgW, availPxH/imgH)
	case ZoomScaleToWidth:
		z = availPxW / imgW
	case ZoomScaleToHeight:
		z = availPxH / imgH
	default: // ZoomAuto
		z = min(min(availPxW/imgW, availPxH/imgH), 1.0)
	}
	return c.clampZoom(z)
}

func (c *Camera) clampZoom(z float32) float32 {
	lo := c.MinZoom
	hi := c.MaxZoom
	if lo <= 0 {
		lo = 0.02
	}
	if hi <= lo {
		hi = 64.0
	}
	if z < lo {
		return lo
	}
	if z > hi {
		return hi
	}
	return z
}

// ResetForImage applies the camera's active ZoomMode to a newly loaded upright image.
func (c *Camera) ResetForImage(imgW, imgH, viewW, viewH, dpi float32) {
	if c.Mode == ZoomLock && c.Zoom > 0 {
		c.Zoom = c.clampZoom(c.Zoom)
		if c.LockPan {
			c.ClampPan(imgW, imgH, viewW, viewH, dpi)
			return
		}
	} else {
		c.Zoom = c.ComputeModeZoom(imgW, imgH, viewW, viewH, dpi, c.Mode)
	}
	c.PanX = 0
	c.PanY = 0
	// For tall documents in ScaleToWidth (e.g. long screenshots), start aligned at the top!
	if c.Mode == ZoomScaleToWidth {
		dispH := imgH * c.DIPPerImagePx(dpi)
		if dispH > viewH {
			c.PanY = (dispH - viewH) * 0.5
		}
	}
}

// ZoomAround sets physical Zoom to newZoom while keeping the image pixel under (cursorX, cursorY) stationary.
func (c *Camera) ZoomAround(newZoom, cursorX, cursorY, viewCX, viewCY, dpi float32) {
	oldZoom := c.Zoom
	if oldZoom <= 0 {
		oldZoom = 1
	}
	nz := c.clampZoom(newZoom)
	if nz == oldZoom {
		return
	}
	ratio := nz / oldZoom
	dx := cursorX - (viewCX + c.PanX)
	dy := cursorY - (viewCY + c.PanY)
	c.PanX += dx * (1 - ratio)
	c.PanY += dy * (1 - ratio)
	c.Zoom = nz
}

// ZoomWheel applies smooth mouse-wheel zoom centered at cursor (delta in Win32 WHEEL_DELTA=120 units).
func (c *Camera) ZoomWheel(wheelDelta int, cursorX, cursorY, viewCX, viewCY, dpi float32) {
	if wheelDelta == 0 {
		return
	}
	factor := float32(math.Pow(1.18, float64(wheelDelta)/120.0))
	c.ZoomAround(c.Zoom*factor, cursorX, cursorY, viewCX, viewCY, dpi)
}

// ZoomStep moves to the next/previous discrete zoom stop along ZoomSteps centered at cursor.
func (c *Camera) ZoomStep(dir int, cursorX, cursorY, viewCX, viewCY, dpi float32) {
	steps := c.ZoomSteps
	if len(steps) == 0 {
		steps = DefaultZoomSteps
	}
	cur := c.Zoom
	target := cur
	if dir > 0 {
		target = c.MaxZoom
		for _, s := range steps {
			if s > cur*1.02 {
				target = s
				break
			}
		}
	} else if dir < 0 {
		target = c.MinZoom
		for i := len(steps) - 1; i >= 0; i-- {
			if steps[i] < cur*0.98 {
				target = steps[i]
				break
			}
		}
	}
	c.ZoomAround(target, cursorX, cursorY, viewCX, viewCY, dpi)
}

// ClampPan keeps the image reachable inside the viewport while respecting FreePan margin rules.
func (c *Camera) ClampPan(imgW, imgH, viewW, viewH, dpi float32) {
	if imgW <= 0 || imgH <= 0 || viewW <= 0 || viewH <= 0 {
		return
	}
	scale := c.DIPPerImagePx(dpi)
	dispW := imgW * scale
	dispH := imgH * scale

	var maxX, maxY float32
	if c.FreePan {
		// Allow generous free/margin panning past edges while always keeping at least 48 DIP reachable.
		keep := float32(48)
		maxX = max(0, (viewW+dispW)*0.5-keep)
		maxY = max(0, (viewH+dispH)*0.5-keep)
	} else {
		maxX = max(0, (dispW-viewW)*0.5+c.MarginDIP)
		maxY = max(0, (dispH-viewH)*0.5+c.MarginDIP)
	}
	if c.PanX < -maxX {
		c.PanX = -maxX
	} else if c.PanX > maxX {
		c.PanX = maxX
	}
	if c.PanY < -maxY {
		c.PanY = -maxY
	} else if c.PanY > maxY {
		c.PanY = maxY
	}
}

// DisplayRect returns the screen-space DIP rectangle occupied by the upright image.
func (c *Camera) DisplayRect(view gfx.Rect, imgW, imgH, dpi float32) gfx.Rect {
	scale := c.DIPPerImagePx(dpi)
	w := imgW * scale
	h := imgH * scale
	cx := view.X + view.W*0.5 + c.PanX
	cy := view.Y + view.H*0.5 + c.PanY
	return gfx.Rect{
		X: cx - w*0.5,
		Y: cy - h*0.5,
		W: w,
		H: h,
	}
}

// ScreenToImage maps a DIP viewport point into upright image pixel coordinates.
func (c *Camera) ScreenToImage(sx, sy float32, view gfx.Rect, imgW, imgH, dpi float32) (ix, iy float32, inside bool) {
	dr := c.DisplayRect(view, imgW, imgH, dpi)
	if dr.W <= 0 || dr.H <= 0 {
		return 0, 0, false
	}
	ix = (sx - dr.X) * imgW / dr.W
	iy = (sy - dr.Y) * imgH / dr.H
	inside = ix >= 0 && iy >= 0 && ix < imgW && iy < imgH
	return ix, iy, inside
}
