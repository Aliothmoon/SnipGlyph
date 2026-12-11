//go:build windows

package save

import (
	"fmt"
	"image"
	"math"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/imgcodec"
	"SnipGlyph/internal/imgview"
)

// CompareViewMode selects what SplitCompareView renders.
type CompareViewMode uint8

const (
	CompareModeSplit  CompareViewMode = iota // Draggable Before | After curtain
	CompareModeAfter                         // Compressed result only
	CompareModeBefore                        // Original image only
)

// SplitCompareView is a reusable Squoosh-style GPU Before/After split-curtain
// preview widget backed by imgview.ImageSurface + Camera + Checker.
type SplitCompareView struct {
	Bounds      gfx.Rect
	Mode        CompareViewMode
	SplitPos    float32 // 0.05..0.95 fraction of Bounds.W
	PeekBefore  bool    // Spacebar hold-to-peek original
	Encoding    bool    // Shows subtle "压缩预览中..." badge when async encode is running
	BeforeLabel string  // Defaults to "原图"
	AfterLabel  string  // Defaults to "结果"
	NoUpscale   bool    // Fitting never enlarges past 1:1 physical pixels, so small captures stay crisp

	beforeSurf imgview.ImageSurface
	afterSurf  imgview.ImageSurface
	cam        imgview.Camera
	checker    imgview.CheckerBrush
	hasBefore  bool
	hasAfter   bool
	fittedOnce bool
	userZoomed bool    // zoomed by hand: a resize keeps the zoom instead of refitting
	fitW, fitH float32 // the Bounds size the last fit was made for

	draggingSplit bool
	draggingPan   bool
	panStartX     float32
	panStartY     float32
	panOrigX      float32
	panOrigY      float32
}

// NewSplitCompareView creates a SplitCompareView initialized to centered 50/50 split.
func NewSplitCompareView() *SplitCompareView {
	cam := imgview.NewCamera()
	cam.Mode = imgview.ZoomFit
	cam.MarginDIP = 14
	cam.MinZoom = 0.05
	cam.MaxZoom = 32.0
	return &SplitCompareView{
		Mode:     CompareModeSplit,
		SplitPos: 0.5,
		cam:      cam,
	}
}

// ReleaseGPU eagerly frees all device-dependent D2D1 bitmaps and brushes while
// retaining the CPU-decoded before/after images so reopening restores seamlessly.
func (v *SplitCompareView) ReleaseGPU() {
	if v == nil {
		return
	}
	v.beforeSurf.ReleaseGPU()
	v.afterSurf.ReleaseGPU()
	v.checker.Close()
}

// Close releases all D2D1 bitmaps owned by before/after surfaces.
func (v *SplitCompareView) Close() {
	v.beforeSurf.Close()
	v.afterSurf.Close()
	v.checker.Close()
	v.hasBefore = false
	v.hasAfter = false
}

// SetBefore replaces the original ("Before") image and resets camera fit on first load.
func (v *SplitCompareView) SetBefore(img *imgcodec.DecodedImage) {
	v.beforeSurf.SetStatic(img, nil)
	v.hasBefore = img != nil && img.Width > 0 && img.Height > 0
	v.fittedOnce = false
	v.userZoomed = false
}

// SetAfter replaces the compressed ("After") decoded image without disturbing camera zoom/pan.
func (v *SplitCompareView) SetAfter(img *imgcodec.DecodedImage) {
	v.afterSurf.SetStatic(img, nil)
	v.hasAfter = img != nil && img.Width > 0 && img.Height > 0
}

// ZoomPercent returns the current physical zoom percentage (e.g. 100).
func (v *SplitCompareView) ZoomPercent() int {
	return max(1, int(math.Round(float64(v.cam.Zoom)*100)))
}

// Fit resets the camera to fit the image neatly inside Bounds.
func (v *SplitCompareView) Fit(dpi float32) {
	if !v.hasBefore || v.Bounds.Empty() {
		return
	}
	rw, rh := v.beforeSurf.RawSize()
	v.cam.Mode = imgview.ZoomFit
	if v.NoUpscale {
		v.cam.Mode = imgview.ZoomAuto
	}
	v.cam.ResetForImage(float32(rw), float32(rh), v.Bounds.W, v.Bounds.H, dpi)
	v.fittedOnce = true
	v.userZoomed = false
	v.fitW, v.fitH = v.Bounds.W, v.Bounds.H
}

// SetZoom100 sets 1:1 physical pixel zoom centered in Bounds.
func (v *SplitCompareView) SetZoom100(dpi float32) {
	if !v.hasBefore || v.Bounds.Empty() {
		return
	}
	rw, rh := v.beforeSurf.RawSize()
	v.cam.Mode = imgview.ZoomActual
	v.cam.ResetForImage(float32(rw), float32(rh), v.Bounds.W, v.Bounds.H, dpi)
	v.fittedOnce = true
	v.userZoomed = true
}

// StepZoom zooms in (+1) or out (-1) around the center of Bounds.
func (v *SplitCompareView) StepZoom(dir int, dpi float32) {
	if !v.hasBefore || v.Bounds.Empty() {
		return
	}
	cx := v.Bounds.X + v.Bounds.W*0.5
	cy := v.Bounds.Y + v.Bounds.H*0.5
	v.cam.ZoomStep(dir, cx, cy, cx, cy, dpi)
	rw, rh := v.beforeSurf.RawSize()
	v.cam.ClampPan(float32(rw), float32(rh), v.Bounds.W, v.Bounds.H, dpi)
	v.userZoomed = true
}

// OnDivider reports whether (x, y) would grab the split divider.
func (v *SplitCompareView) OnDivider(x, y float32) bool { return v.nearSplitDivider(x, y) }

// ImagePoint maps a point in the view to pixels of the original image; ok is false off it.
func (v *SplitCompareView) ImagePoint(x, y, dpi float32) (ix, iy float32, ok bool) {
	if !v.hasBefore || v.Bounds.Empty() {
		return 0, 0, false
	}
	rw, rh := v.beforeSurf.RawSize()
	return v.cam.ScreenToImage(x, y, v.Bounds, float32(rw), float32(rh), dpi)
}

// ImageRect maps a rectangle in original-image pixels into the view, in DIP.
func (v *SplitCompareView) ImageRect(r image.Rectangle, dpi float32) gfx.Rect {
	rw, rh := v.beforeSurf.RawSize()
	if !v.hasBefore || rw <= 0 || rh <= 0 {
		return gfx.Rect{}
	}
	dr := v.cam.DisplayRect(v.Bounds, float32(rw), float32(rh), dpi)
	sx, sy := dr.W/float32(rw), dr.H/float32(rh)
	return gfx.Rect{X: dr.X + float32(r.Min.X)*sx, Y: dr.Y + float32(r.Min.Y)*sy, W: float32(r.Dx()) * sx, H: float32(r.Dy()) * sy}
}

func (v *SplitCompareView) splitX() float32 {
	p := v.SplitPos
	if p < 0.04 {
		p = 0.04
	}
	if p > 0.96 {
		p = 0.96
	}
	return v.Bounds.X + v.Bounds.W*p
}

func (v *SplitCompareView) nearSplitDivider(x, y float32) bool {
	if v.Mode != CompareModeSplit || v.PeekBefore || !v.hasAfter {
		return false
	}
	if !v.Bounds.Contains(x, y) {
		return false
	}
	return math.Abs(float64(x-v.splitX())) <= 12
}

// HandleEvent processes pointer drag (divider or pan), mouse wheel zoom, and double-click fit/100%.
func (v *SplitCompareView) HandleEvent(win *host.Window, ev host.Event, dpi float32) (consumed, dirty bool) {
	if v.Bounds.Empty() {
		return false, false
	}
	if dpi <= 0 {
		dpi = 96
	}
	switch ev.Kind {
	case host.EventMouseMove:
		if v.draggingSplit {
			if win != nil {
				win.SetCursor(host.CursorSizeWE)
			}
			p := (ev.X - v.Bounds.X) / max(1, v.Bounds.W)
			if p < 0.04 {
				p = 0.04
			}
			if p > 0.96 {
				p = 0.96
			}
			if p != v.SplitPos {
				v.SplitPos = p
				return true, true
			}
			return true, false
		}
		if v.draggingPan {
			if win != nil {
				win.SetCursor(host.CursorSizeAll)
			}
			v.cam.PanX = v.panOrigX + (ev.X - v.panStartX)
			v.cam.PanY = v.panOrigY + (ev.Y - v.panStartY)
			rw, rh := v.beforeSurf.RawSize()
			v.cam.ClampPan(float32(rw), float32(rh), v.Bounds.W, v.Bounds.H, dpi)
			return true, true
		}
		if v.nearSplitDivider(ev.X, ev.Y) {
			if win != nil {
				win.SetCursor(host.CursorSizeWE)
			}
			return true, false
		}
		if v.Bounds.Contains(ev.X, ev.Y) {
			return false, false
		}

	case host.EventMouseDown:
		if ev.Button == host.ButtonLeft && v.Bounds.Contains(ev.X, ev.Y) {
			if v.nearSplitDivider(ev.X, ev.Y) {
				v.draggingSplit = true
				if win != nil {
					win.SetCursor(host.CursorSizeWE)
				}
				return true, true
			}
			v.draggingPan = true
			v.panStartX, v.panStartY = ev.X, ev.Y
			v.panOrigX, v.panOrigY = v.cam.PanX, v.cam.PanY
			if win != nil {
				win.SetCursor(host.CursorSizeAll)
			}
			return true, true
		}

	case host.EventMouseUp:
		if ev.Button == host.ButtonLeft && (v.draggingSplit || v.draggingPan) {
			v.draggingSplit = false
			v.draggingPan = false
			return true, true
		}

	case host.EventMouseDoubleClick:
		if ev.Button == host.ButtonLeft && v.Bounds.Contains(ev.X, ev.Y) && v.hasBefore {
			if math.Abs(float64(v.cam.Zoom-1.0)) < 0.04 && v.userZoomed {
				v.Fit(dpi)
			} else {
				v.SetZoom100(dpi)
			}
			return true, true
		}

	case host.EventMouseWheel:
		if v.Bounds.Contains(ev.X, ev.Y) && v.hasBefore {
			cx := v.Bounds.X + v.Bounds.W*0.5
			cy := v.Bounds.Y + v.Bounds.H*0.5
			v.cam.ZoomWheel(ev.WheelDelta, ev.X, ev.Y, cx, cy, dpi)
			rw, rh := v.beforeSurf.RawSize()
			v.cam.ClampPan(float32(rw), float32(rh), v.Bounds.W, v.Bounds.H, dpi)
			v.userZoomed = true
			return true, true
		}

	case host.EventMouseLeave:
		if v.draggingSplit || v.draggingPan {
			v.draggingSplit = false
			v.draggingPan = false
			return false, true
		}
	}
	return false, false
}

// Draw renders the checkerboard backdrop, GPU Before/After image(s), draggable split curtain, and corner pills.
func (v *SplitCompareView) Draw(c *gfx.Canvas, surf *gfx.Surface, th *theme.Theme) {
	if v.Bounds.Empty() || c == nil || surf == nil {
		return
	}
	pal := th.Palette
	dpi := c.DPI()
	if dpi <= 0 {
		dpi = 96
	}

	// Canvas frame backdrop
	canvasBg := gfx.RGB(0x16, 0x18, 0x1D)
	if !th.Dark {
		canvasBg = gfx.RGB(0xEA, 0xED, 0xF2)
	}
	c.FillRoundedRect(v.Bounds, 8, canvasBg)

	if !v.hasBefore {
		c.StrokeRoundedRect(v.Bounds, 8, pal.Stroke, 1)
		return
	}

	rw, rh := v.beforeSurf.RawSize()
	if !v.fittedOnce || (!v.userZoomed && (v.Bounds.W != v.fitW || v.Bounds.H != v.fitH)) {
		v.Fit(dpi) // follow the view's size until the user zooms by hand
	}

	dr := v.cam.DisplayRect(v.Bounds, float32(rw), float32(rh), dpi)
	c.PushClip(v.Bounds)

	// Draw transparency checkerboard clipped strictly to the displayed image rect.
	v.checker.Draw(c, surf, dr, th.Dark, 10)

	ro := imgview.RenderOptions{
		NearestThreshold: 2.0,
		Interacting:      v.draggingPan,
	}
	xf := imgview.Transform{EXIFOrient: 1}

	drawBefore := func() {
		v.beforeSurf.Draw(c, surf, v.Bounds, &v.cam, xf, ro)
	}
	drawAfter := func() {
		if !v.hasAfter {
			drawBefore()
			return
		}
		aw, ah := v.afterSurf.RawSize()
		if aw <= 0 || ah <= 0 {
			drawBefore()
			return
		}
		// Align resized output pixel-for-pixel onto the original display rect for direct visual comparison!
		afterCam := v.cam
		if aw != rw && aw > 0 {
			afterCam.Zoom = v.cam.Zoom * (float32(rw) / float32(aw))
		}
		v.afterSurf.Draw(c, surf, v.Bounds, &afterCam, xf, ro)
	}

	effectiveMode := v.Mode
	if v.PeekBefore {
		effectiveMode = CompareModeBefore
	}

	switch effectiveMode {
	case CompareModeBefore:
		drawBefore()
	case CompareModeAfter:
		drawAfter()
	default: // CompareModeSplit
		sx := v.splitX()
		leftClip := gfx.Rect{X: v.Bounds.X, Y: v.Bounds.Y, W: max(0, sx-v.Bounds.X), H: v.Bounds.H}
		rightClip := gfx.Rect{X: sx, Y: v.Bounds.Y, W: max(0, v.Bounds.Right()-sx), H: v.Bounds.H}

		c.PushClip(leftClip)
		drawBefore()
		c.PopClip()

		c.PushClip(rightClip)
		drawAfter()
		c.PopClip()

		// Crisp high-contrast split curtain line + centered drag handle
		c.Line(sx, v.Bounds.Y, sx, v.Bounds.Bottom(), gfx.RGBA(0, 0, 0, 0.55), 3.0, false)
		c.Line(sx, v.Bounds.Y, sx, v.Bounds.Bottom(), gfx.RGBA(255, 255, 255, 0.92), 1.5, false)

		handleR := gfx.Rect{X: sx - 13, Y: v.Bounds.Y + v.Bounds.H*0.5 - 13, W: 26, H: 26}
		c.FillRoundedRect(handleR, 13, gfx.RGBA(20, 22, 26, 0.86))
		c.StrokeRoundedRect(handleR, 13, gfx.RGBA(255, 255, 255, 0.85), 1.2)
		hSt := gfx.TextStyle{
			Family: th.FontSans,
			Size:   11,
			Weight: com.DWRITE_FONT_WEIGHT_BOLD,
			Align:  gfx.AlignCenter,
			VAlign: gfx.VAlignCenter,
		}
		c.DrawText("◀▶", handleR, hSt, gfx.RGB(255, 255, 255))
	}

	// Subtle corner labels so Before / After sides are unmistakable
	drawBadge := func(r gfx.Rect, txt string, accent bool) {
		bg := gfx.RGBA(18, 20, 24, 0.72)
		if accent {
			bg = pal.Accent.WithAlpha(0.86)
		}
		c.FillRoundedRect(r, 4, bg)
		st := gfx.TextStyle{
			Family: th.FontSans,
			Size:   11,
			Weight: com.DWRITE_FONT_WEIGHT_MEDIUM,
			Align:  gfx.AlignCenter,
			VAlign: gfx.VAlignCenter,
		}
		c.DrawText(txt, r, st, gfx.RGB(255, 255, 255))
	}
	bLbl := v.BeforeLabel
	if bLbl == "" {
		bLbl = i18n.Tr("原图")
	}
	aLbl := v.AfterLabel
	if aLbl == "" {
		aLbl = i18n.Tr("压缩后")
	}
	if effectiveMode == CompareModeSplit {
		if v.splitX()-v.Bounds.X > 66 {
			drawBadge(gfx.Rect{X: v.Bounds.X + 10, Y: v.Bounds.Y + 10, W: 48, H: 22}, bLbl, false)
		}
		if v.Bounds.Right()-v.splitX() > 74 {
			drawBadge(gfx.Rect{X: v.Bounds.Right() - 68, Y: v.Bounds.Y + 10, W: 58, H: 22}, aLbl, true)
		}
	} else if effectiveMode == CompareModeBefore {
		drawBadge(gfx.Rect{X: v.Bounds.X + 10, Y: v.Bounds.Y + 10, W: 48, H: 22}, bLbl, false)
	} else {
		drawBadge(gfx.Rect{X: v.Bounds.X + 10, Y: v.Bounds.Y + 10, W: 58, H: 22}, aLbl, true)
	}

	if v.Encoding {
		drawBadge(gfx.Rect{X: v.Bounds.X + (v.Bounds.W-92)*0.5, Y: v.Bounds.Y + 10, W: 92, H: 22}, i18n.Tr("压缩预览中..."), false)
	}

	// Bottom-right subtle zoom readout pill
	zoomTxt := fmt.Sprintf("%d%%", v.ZoomPercent())
	drawBadge(gfx.Rect{X: v.Bounds.Right() - 56, Y: v.Bounds.Bottom() - 30, W: 46, H: 20}, zoomTxt, false)

	c.PopClip()
	c.StrokeRoundedRect(v.Bounds, 8, pal.Stroke, 1)
}
