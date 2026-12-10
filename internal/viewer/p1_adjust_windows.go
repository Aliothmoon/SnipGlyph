//go:build windows

package viewer

import (
	"fmt"
	"math"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/imgcodec"
	"SnipGlyph/internal/imgview"
)

const adjustDrawerW = float32(316)

type adjustPanelState struct {
	init        bool
	scroll      motion.SmoothScroller
	bodyRect    gfx.Rect
	slExposure  *widget.Slider
	slContrast  *widget.Slider
	slHigh      *widget.Slider
	slShadow    *widget.Slider
	slSat       *widget.Slider
	slTemp      *widget.Slider
	slTint      *widget.Slider
	slSharpen   *widget.Slider
	togBlinkies *widget.Toggle
	btnAuto     widget.Button
	btnReset    widget.Button
	btnCopy     widget.Button
	btnExport   widget.Button
	btnClose    widget.Button
	allSliders  []*widget.Slider
	allButtons  []*widget.Button
}

func (v *Window) ensureAdjustPanel() {
	ap := &v.adjPanel
	if ap.init {
		return
	}
	ap.init = true

	mkSl := func(lo, hi, step float32, fmtFn func(float32) string, apply func(float32)) *widget.Slider {
		sl := widget.NewSlider(lo, hi, step, 0)
		sl.FormatValue = fmtFn
		sl.OnChange = func(val float32) {
			apply(val)
			v.win.Invalidate()
		}
		return sl
	}
	fmtInt := func(val float32) string {
		n := int(math.Round(float64(val)))
		if n > 0 {
			return fmt.Sprintf("+%d", n)
		}
		return fmt.Sprintf("%d", n)
	}
	ap.slExposure = mkSl(-2.0, 2.0, 0.05, func(val float32) string {
		if val > 0.005 {
			return fmt.Sprintf("+%.2f", val)
		}
		return fmt.Sprintf("%.2f", val)
	}, func(val float32) { v.xform.Adjust.Exposure = val })
	ap.slContrast = mkSl(-100, 100, 1, fmtInt, func(val float32) { v.xform.Adjust.Contrast = val })
	ap.slHigh = mkSl(-100, 100, 1, fmtInt, func(val float32) { v.xform.Adjust.Highlights = val })
	ap.slShadow = mkSl(-100, 100, 1, fmtInt, func(val float32) { v.xform.Adjust.Shadows = val })
	ap.slSat = mkSl(-100, 100, 1, fmtInt, func(val float32) { v.xform.Adjust.Saturation = val })
	ap.slTemp = mkSl(-100, 100, 1, fmtInt, func(val float32) { v.xform.Adjust.Temp = val })
	ap.slTint = mkSl(-100, 100, 1, fmtInt, func(val float32) { v.xform.Adjust.Tint = val })
	ap.slSharpen = mkSl(0, 100, 1, func(val float32) string { return fmt.Sprintf("%d", int(math.Round(float64(val)))) }, func(val float32) { v.xform.Adjust.Sharpen = val })

	ap.togBlinkies = widget.NewToggle(false)
	ap.togBlinkies.OnChange = func(on bool) {
		v.showClipBlinkies = on
		v.win.Invalidate()
	}

	ap.btnClose = widget.Button{Kind: widget.ButtonIcon, Icon: icons.Close, IconSize: 14, Tooltip: i18n.Tr("关闭调色面板"), Shortcut: "A", OnClick: func() { v.toggleAdjustPanel() }}
	ap.btnAuto = widget.Button{Kind: widget.ButtonStandard, Icon: icons.Sparkles, Text: i18n.Tr("自动增强"), OnClick: func() {
		p := imgview.AutoEnhanceFromHistogram(v.curHist)
		v.xform.Adjust = p
		v.syncAdjustSliders()
		v.toast(i18n.Tr("已应用自动调色增强"))
		v.win.Invalidate()
	}}
	ap.btnReset = widget.Button{Kind: widget.ButtonSubtle, Text: i18n.Tr("重置"), OnClick: func() {
		v.xform.Adjust = imgview.AdjustParams{}
		v.syncAdjustSliders()
		v.win.Invalidate()
	}}
	ap.btnCopy = widget.Button{Kind: widget.ButtonStandard, Icon: icons.Copy, Text: i18n.Tr("复制"), OnClick: func() { v.actionCopyImage() }}
	ap.btnExport = widget.Button{Kind: widget.ButtonPrimary, Icon: icons.Save, Text: i18n.Tr("导出…"), OnClick: func() { v.actionSave() }}
	ap.allSliders = []*widget.Slider{ap.slExposure, ap.slContrast, ap.slHigh, ap.slShadow, ap.slSat, ap.slTemp, ap.slTint, ap.slSharpen}
	ap.allButtons = []*widget.Button{&ap.btnClose, &ap.btnAuto, &ap.btnReset, &ap.btnCopy, &ap.btnExport}
}

func (v *Window) syncAdjustSliders() {
	ap := &v.adjPanel
	if !ap.init {
		return
	}
	a := v.xform.Adjust
	ap.slExposure.SetValue(a.Exposure)
	ap.slContrast.SetValue(a.Contrast)
	ap.slHigh.SetValue(a.Highlights)
	ap.slShadow.SetValue(a.Shadows)
	ap.slSat.SetValue(a.Saturation)
	ap.slTemp.SetValue(a.Temp)
	ap.slTint.SetValue(a.Tint)
	ap.slSharpen.SetValue(a.Sharpen)
}

func (v *Window) toggleAdjustPanel() {
	v.ensureAdjustPanel()
	v.showAdjust = !v.showAdjust
	if v.showAdjust {
		v.showInfo = false
		v.gridMode = false
		v.exitCompareMode()
		v.syncAdjustSliders()
		if v.curHist.Samples == 0 {
			if dec := v.imgSurf.Decoded(); dec != nil {
				v.refreshHistogramAsync(v.loadGen.Load(), dec)
			}
		}
	}
	v.clampCamera()
	v.win.Invalidate()
}

func (v *Window) refreshHistogramAsync(gen uint64, dec *imgcodec.DecodedImage) {
	v.curHist = imgview.Histogram{}
	v.histGen++
	if dec == nil || dec.Width <= 0 || dec.Height <= 0 {
		return
	}
	go func() {
		h := imgview.ComputeHistogram(dec)
		host.Post(func() {
			if v.closed || v.loadGen.Load() != gen {
				return
			}
			v.curHist = h
			v.histGen++
			v.win.Invalidate()
		})
	}()
}

func (v *Window) adjustDrawerRect() gfx.Rect {
	if !v.showAdjust || v.win == nil {
		return gfx.Rect{}
	}
	w, h := v.win.WidthDIP(), v.win.HeightDIP()
	top := float32(0)
	if v.chromeVisible() {
		top = theme.TitlebarHeight
		if v.showToolbar {
			top += toolbarH
		}
	}
	bottom := h
	if v.showStatus && !v.win.IsFullscreen() {
		bottom -= statusBarH
	}
	return gfx.Rect{X: w - adjustDrawerW, Y: top, W: adjustDrawerW, H: max(120, bottom-top)}
}

// drawHistogramCard renders a 256-bin RGB + Luma GPU histogram card cleanly inside Info or Adjust drawers.
// liveHistogram returns the cached adjustment-transformed histogram (updates in <2µs on slider drag).
func (v *Window) liveHistogram() imgview.Histogram {
	if v.curHist.Samples == 0 {
		return imgview.Histogram{}
	}
	if v.histCacheGen != v.histGen || v.histCacheAdj != v.xform.Adjust {
		v.histDisp = imgview.TransformHistogram(v.curHist, v.xform.Adjust)
		v.histStatTxt = fmt.Sprintf("L %.0f  ·  %s %.1f%%  ·  %s %.1f%%",
			v.histDisp.MeanLuma, i18n.Tr("暗溢"), v.histDisp.ShadowClipPct, i18n.Tr("亮溢"), v.histDisp.HighClipPct)
		v.histCacheGen = v.histGen
		v.histCacheAdj = v.xform.Adjust
		com.Release(&v.histBmp)
	}
	return v.histDisp
}

// buildHistogramBitmap rasterizes the 128-bin RGB+Luma histogram once into a 256x96 premul BGRA bitmap
// (replaces 512 per-frame D2D1 FillRect calls with a single DrawBitmap call!).
func (v *Window) ensureHistogramBitmap(surf *gfx.Surface, h imgview.Histogram, dark bool) *com.ID2D1Bitmap1 {
	if surf == nil || h.Samples == 0 || h.MaxCount == 0 {
		return nil
	}
	ep := surf.Device().Epoch()
	if v.histBmp != nil && v.histBmpEpoch == ep && v.histCacheDark == dark {
		return v.histBmp
	}
	com.Release(&v.histBmp)

	const bw, bh = 256, 96
	pix := make([]byte, bw*bh*4)
	maxC := float64(h.MaxCount) * 2.0
	if maxC < 1 {
		maxC = 1
	}
	var lR, lG, lB, lA float32
	if dark {
		lR, lG, lB, lA = 240, 244, 250, 0.42
	} else {
		lR, lG, lB, lA = 40, 48, 60, 0.35
	}
	blend := func(off int, cr, cg, cb, ca float32) {
		inv := 1.0 - ca
		b := float32(pix[off])*inv + cb*ca
		g := float32(pix[off+1])*inv + cg*ca
		r := float32(pix[off+2])*inv + cr*ca
		a := float32(pix[off+3])*inv + 255.0*ca
		pix[off] = uint8(min(float32(255), b))
		pix[off+1] = uint8(min(float32(255), g))
		pix[off+2] = uint8(min(float32(255), r))
		pix[off+3] = uint8(min(float32(255), a))
	}
	for i := 0; i < 128; i++ {
		rH := int(min(1.0, float64(h.R[i*2]+h.R[i*2+1])/maxC) * float64(bh))
		gH := int(min(1.0, float64(h.G[i*2]+h.G[i*2+1])/maxC) * float64(bh))
		bH := int(min(1.0, float64(h.B[i*2]+h.B[i*2+1])/maxC) * float64(bh))
		lH := int(min(1.0, float64(h.Luma[i*2]+h.Luma[i*2+1])/maxC) * float64(bh))
		top := bh - max(max(rH, gH), max(bH, lH))
		if top < 0 {
			top = 0
		}
		x0 := i * 2
		for y := top; y < bh; y++ {
			rowFromBot := bh - y
			o0 := (y*bw + x0) * 4
			if rowFromBot <= rH {
				blend(o0, 239, 68, 68, 0.34)
			}
			if rowFromBot <= gH {
				blend(o0, 34, 197, 94, 0.34)
			}
			if rowFromBot <= bH {
				blend(o0, 59, 130, 246, 0.38)
			}
			if rowFromBot <= lH {
				blend(o0, lR, lG, lB, lA)
			}
			// Duplicate into second pixel of the 2px-wide bin column
			pix[o0+4] = pix[o0]
			pix[o0+5] = pix[o0+1]
			pix[o0+6] = pix[o0+2]
			pix[o0+7] = pix[o0+3]
		}
	}
	bmp, err := surf.NewBitmapFromPremulBGRA(bw, bh, pix)
	if err != nil {
		return nil
	}
	v.histBmp = bmp
	v.histBmpEpoch = ep
	v.histCacheDark = dark
	return v.histBmp
}

func (v *Window) drawHistogramCardCached(c *gfx.Canvas, th *theme.Theme, card gfx.Rect, showClipHighlight bool) {
	c.DrawFluentSurface(card, theme.RadiusCard, th.Palette.Control, th.Palette.Stroke, th.Palette.Bevel, th.Dark)
	h := v.liveHistogram()
	if h.Samples == 0 || h.MaxCount == 0 {
		drawTxt(c, th, i18n.Tr("直方图计算中…"), card, 11, 400, th.Palette.Ink3, gfx.AlignCenter, gfx.VAlignCenter, false)
		return
	}
	plot := gfx.Rect{X: card.X + 8, Y: card.Y + 8, W: card.W - 16, H: max(24, card.H-30)}
	bg := gfx.RGBA(12, 14, 18, 0.72)
	if !th.Dark {
		bg = gfx.RGBA(230, 234, 240, 0.85)
	}
	c.FillRoundedRect(plot, 5, bg)

	if bmp := v.ensureHistogramBitmap(v.win.Surface(), h, th.Dark); bmp != nil {
		c.DrawBitmap(bmp, plot, 1.0, true)
	}

	if showClipHighlight {
		if h.ShadowClipPct > 0.2 {
			c.FillRect(gfx.Rect{X: plot.X, Y: plot.Y, W: 3, H: plot.H}, gfx.RGB(59, 130, 246))
		}
		if h.HighClipPct > 0.2 {
			c.FillRect(gfx.Rect{X: plot.Right() - 3, Y: plot.Y, W: 3, H: plot.H}, gfx.RGB(239, 68, 68))
		}
	}

	statR := gfx.Rect{X: card.X + 8, Y: card.Bottom() - 20, W: card.W - 16, H: 18}
	c.DrawText(v.histStatTxt, statR, gfx.TextStyle{
		Family: th.FontSans, Size: 10, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Tabular: true,
	}, th.Palette.Ink2)
}

func (v *Window) drawAdjustDrawer(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	dr := v.adjustDrawerRect()
	if dr.Empty() {
		return false
	}
	v.ensureAdjustPanel()
	ap := &v.adjPanel
	_, keep := ap.scroll.Update(now)

	c.DrawShadow(dr, 0, 0.22)
	c.FillRect(dr, th.Palette.LayerStrong)
	c.Line(dr.X, dr.Y, dr.X, dr.Bottom(), th.Palette.Stroke, 1, false)

	// Header
	hdrR := gfx.Rect{X: dr.X, Y: dr.Y, W: dr.W, H: 40}
	drawTxt(c, th, i18n.Tr("直方图与实时调色"), gfx.Rect{X: hdrR.X + 14, Y: hdrR.Y, W: hdrR.W - 52, H: hdrR.H}, 13, 600, th.Palette.Ink, gfx.AlignLeading, gfx.VAlignCenter, false)
	ap.btnClose.Bounds = gfx.Rect{X: hdrR.Right() - 34, Y: hdrR.Y + 6, W: 28, H: 28}
	if ap.btnClose.Draw(c, th, now) {
		keep = true
	}
	c.Line(dr.X, hdrR.Bottom(), dr.Right(), hdrR.Bottom(), th.Palette.Stroke, 1, false)

	bodyR := gfx.Rect{X: dr.X, Y: hdrR.Bottom(), W: dr.W, H: max(1, dr.H-40)}
	ap.bodyRect = bodyR
	c.PushClip(bodyR)
	defer c.PopClip()

	x := bodyR.X + 14
	w := bodyR.W - 28
	y := bodyR.Y + 12 - ap.scroll.Offset()
	startY := y

	// Live RGB + Luminance Histogram Card (cached GPU bitmap + real-time slider transform)
	histR := gfx.Rect{X: x, Y: y, W: w, H: 112}
	v.drawHistogramCardCached(c, th, histR, v.showClipBlinkies)
	y += 120

	// Clipping Blinkies toggle
	drawTxt(c, th, i18n.Tr("高光/暗部溢出警示"), gfx.Rect{X: x, Y: y, W: w - 48, H: 22}, 11.5, 500, th.Palette.Ink, gfx.AlignLeading, gfx.VAlignCenter, false)
	ap.togBlinkies.Bounds = gfx.Rect{X: x + w - 40, Y: y + 1, W: 40, H: 20}
	if ap.togBlinkies.Draw(c, th, now) {
		keep = true
	}
	y += 30

	// Auto / Reset button pair
	halfW := (w - 8) * 0.5
	ap.btnAuto.Bounds = gfx.Rect{X: x, Y: y, W: halfW, H: 28}
	ap.btnReset.Bounds = gfx.Rect{X: x + halfW + 8, Y: y, W: halfW, H: 28}
	if ap.btnAuto.Draw(c, th, now) {
		keep = true
	}
	if ap.btnReset.Draw(c, th, now) {
		keep = true
	}
	y += 38

	// 8 Sliders
	rows := []struct {
		lbl string
		sl  *widget.Slider
	}{
		{i18n.Tr("曝光"), ap.slExposure},
		{i18n.Tr("对比度"), ap.slContrast},
		{i18n.Tr("高光"), ap.slHigh},
		{i18n.Tr("阴影"), ap.slShadow},
		{i18n.Tr("饱和度"), ap.slSat},
		{i18n.Tr("色温"), ap.slTemp},
		{i18n.Tr("色调"), ap.slTint},
		{i18n.Tr("锐化"), ap.slSharpen},
	}
	for _, rw := range rows {
		drawTxt(c, th, rw.lbl, gfx.Rect{X: x, Y: y, W: 54, H: 24}, 11.5, 500, th.Palette.Ink2, gfx.AlignLeading, gfx.VAlignCenter, false)
		rw.sl.Bounds = gfx.Rect{X: x + 56, Y: y, W: w - 56, H: 24}
		if rw.sl.Draw(c, th, now) {
			keep = true
		}
		y += 30
	}
	y += 8

	// Bake actions: Copy / Export
	ap.btnCopy.Bounds = gfx.Rect{X: x, Y: y, W: halfW, H: 30}
	ap.btnExport.Bounds = gfx.Rect{X: x + halfW + 8, Y: y, W: halfW, H: 30}
	if ap.btnCopy.Draw(c, th, now) {
		keep = true
	}
	if ap.btnExport.Draw(c, th, now) {
		keep = true
	}
	y += 42

	ap.scroll.SetBounds((y-startY)+12, bodyR.H)
	if thumb, ok := ap.scroll.ThumbRect(bodyR); ok {
		op, _ := ap.scroll.BarState()
		if op > 0.01 {
			c.FillRoundedRect(thumb, thumb.W*0.5, th.Palette.ScrollThumb.MulAlpha(op))
		}
	}
	return keep
}

func (v *Window) handleAdjustPanelEvent(ev host.Event, th *theme.Theme) (consumed, dirty bool) {
	if !v.showAdjust {
		return false, false
	}
	dr := v.adjustDrawerRect()
	if dr.Empty() {
		return false, false
	}
	v.ensureAdjustPanel()
	ap := &v.adjPanel

	sliders := ap.allSliders
	// If any slider is actively dragging, always route pointer events to it first even outside drawer!
	for _, sl := range sliders {
		if sl.Dragging() {
			return sl.HandleEvent(v.win, ev, th)
		}
	}

	if ev.Kind == host.EventMouseWheel && ap.bodyRect.Contains(ev.X, ev.Y) {
		for _, sl := range sliders {
			if !sl.Bounds.Empty() && sl.Bounds.Contains(ev.X, ev.Y) {
				return sl.HandleEvent(v.win, ev, th)
			}
		}
		if ap.scroll.MaxOffset() > 0 {
			ap.scroll.OnWheel(ev.WheelDelta, host.WheelScrollLines(), time.Now(), th.ReducedMotion)
			return true, true
		}
		return true, false
	}

	if !dr.Contains(ev.X, ev.Y) && ev.Kind != host.EventMouseLeave {
		return false, false
	}
	for _, b := range ap.allButtons {
		if c, d := b.HandleEvent(v.win, ev, th); c || d {
			return c, d
		}
	}
	if c, d := ap.togBlinkies.HandleEvent(v.win, ev, th); c || d {
		return c, d
	}
	for _, sl := range sliders {
		if c, d := sl.HandleEvent(v.win, ev, th); c || d {
			return c, d
		}
	}
	if ev.Kind == host.EventMouseDown || ev.Kind == host.EventMouseUp {
		return true, false
	}
	return false, false
}

// drawClipBlinkiesOverlay renders subtle clipping warning banner on stage when blinkies enabled & image clips.
func (v *Window) drawClipBlinkiesOverlay(c *gfx.Canvas, st gfx.Rect, th *theme.Theme) {
	if !v.showClipBlinkies || v.curHist.Samples == 0 {
		return
	}
	h := v.liveHistogram()
	if h.HighClipPct < 0.2 && h.ShadowClipPct < 0.2 {
		return
	}
	r := gfx.Rect{X: st.X + 12, Y: st.Y + 12, W: 224, H: 24}
	c.FillRoundedRect(r, 6, gfx.RGBA(18, 20, 24, 0.85))
	c.StrokeRoundedRect(r, 6, gfx.RGB(239, 68, 68), 1)
	txt := fmt.Sprintf("%s %.1f%%  ·  %s %.1f%%", i18n.Tr("高光溢出"), h.HighClipPct, i18n.Tr("暗部溢出"), h.ShadowClipPct)
	c.DrawText(txt, r, gfx.TextStyle{
		Family: th.FontSans, Size: 10.5, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Tabular: true,
	}, gfx.RGB(255, 220, 220))
}
