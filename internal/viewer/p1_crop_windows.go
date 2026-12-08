//go:build windows

package viewer

import (
	"fmt"
	"image"
	"math"
	"time"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/winclip"
)

type cropDragKind uint8

const (
	cropDragNone cropDragKind = iota
	cropDragMove
	cropDragNW
	cropDragN
	cropDragNE
	cropDragE
	cropDragSE
	cropDragS
	cropDragSW
	cropDragW
)

var cropAspectSpecs = []struct {
	label string
	ratio float32 // 0 = free
}{
	{"自由", 0},
	{"1:1", 1.0},
	{"16:9", 16.0 / 9.0},
	{"4:3", 4.0 / 3.0},
	{"3:2", 3.0 / 2.0},
	{"9:16", 9.0 / 16.0},
}

func (v *Window) toggleCropMode() {
	rw, rh := v.imgSurf.RawSize()
	if rw <= 0 || rh <= 0 {
		return
	}
	v.cropMode = !v.cropMode
	if v.cropMode {
		v.gridMode = false
		v.exitCompareMode()
		v.rulerMode = false
		dw, dh := v.xform.DisplaySize(rw, rh)
		// Initialize centered 80% crop box
		mX := float32(dw) * 0.10
		mY := float32(dh) * 0.10
		v.cropRect = gfx.Rect{X: mX, Y: mY, W: float32(dw) - mX*2, H: float32(dh) - mY*2}
		v.cropAspectIdx = 0
		v.cropDrag = cropDragNone
	} else {
		v.cropDrag = cropDragNone
	}
	v.win.Invalidate()
}

func (v *Window) applyCropAspect(idx int) {
	rw, rh := v.imgSurf.RawSize()
	if rw <= 0 || rh <= 0 || idx < 0 || idx >= len(cropAspectSpecs) {
		return
	}
	dw, dh := v.xform.DisplaySize(rw, rh)
	v.cropAspectIdx = idx
	ratio := cropAspectSpecs[idx].ratio
	if ratio <= 0 {
		v.win.Invalidate()
		return
	}
	cx := v.cropRect.X + v.cropRect.W*0.5
	cy := v.cropRect.Y + v.cropRect.H*0.5
	nw := v.cropRect.W
	nh := nw / ratio
	if nh > float32(dh) {
		nh = float32(dh) * 0.9
		nw = nh * ratio
	}
	if nw > float32(dw) {
		nw = float32(dw) * 0.9
		nh = nw / ratio
	}
	x0 := min(float32(dw)-nw, max(0, cx-nw*0.5))
	y0 := min(float32(dh)-nh, max(0, cy-nh*0.5))
	v.cropRect = gfx.Rect{X: x0, Y: y0, W: max(8, nw), H: max(8, nh)}
	v.win.Invalidate()
}

func (v *Window) extractCroppedNRGBA() *image.NRGBA {
	baked := v.currentBakedNRGBA()
	if baked == nil {
		return nil
	}
	b := baked.Bounds()
	x0 := max(0, min(b.Dx()-1, int(math.Round(float64(v.cropRect.X)))))
	y0 := max(0, min(b.Dy()-1, int(math.Round(float64(v.cropRect.Y)))))
	x1 := max(x0+1, min(b.Dx(), int(math.Round(float64(v.cropRect.Right())))))
	y1 := max(y0+1, min(b.Dy(), int(math.Round(float64(v.cropRect.Bottom())))))
	cw, ch := x1-x0, y1-y0
	dst := image.NewNRGBA(image.Rect(0, 0, cw, ch))
	for y := 0; y < ch; y++ {
		srcRow := baked.Pix[(y0+y)*baked.Stride+x0*4 : (y0+y)*baked.Stride+x1*4]
		copy(dst.Pix[y*dst.Stride:y*dst.Stride+cw*4], srcRow)
	}
	return dst
}

func (v *Window) cropScreenRect(st gfx.Rect) (scr gfx.Rect, dr gfx.Rect, dw, dh int) {
	rw, rh := v.imgSurf.RawSize()
	if rw <= 0 || rh <= 0 {
		return gfx.Rect{}, gfx.Rect{}, 0, 0
	}
	dw, dh = v.xform.DisplaySize(rw, rh)
	dr = v.camera.DisplayRect(st, float32(dw), float32(dh), float32(v.win.DPI()))
	sx := dr.W / float32(dw)
	sy := dr.H / float32(dh)
	scr = gfx.Rect{
		X: dr.X + v.cropRect.X*sx,
		Y: dr.Y + v.cropRect.Y*sy,
		W: v.cropRect.W * sx,
		H: v.cropRect.H * sy,
	}
	return scr, dr, dw, dh
}

func (v *Window) hitCropHandle(scr gfx.Rect, x, y float32) cropDragKind {
	const r = float32(10)
	near := func(px, py float32) bool {
		return math.Abs(float64(x-px)) <= float64(r) && math.Abs(float64(y-py)) <= float64(r)
	}
	mx, my := scr.X+scr.W*0.5, scr.Y+scr.H*0.5
	switch {
	case near(scr.X, scr.Y):
		return cropDragNW
	case near(scr.Right(), scr.Y):
		return cropDragNE
	case near(scr.Right(), scr.Bottom()):
		return cropDragSE
	case near(scr.X, scr.Bottom()):
		return cropDragSW
	case near(mx, scr.Y):
		return cropDragN
	case near(scr.Right(), my):
		return cropDragE
	case near(mx, scr.Bottom()):
		return cropDragS
	case near(scr.X, my):
		return cropDragW
	case scr.Contains(x, y):
		return cropDragMove
	default:
		return cropDragNone
	}
}

func (v *Window) drawCropOverlay(c *gfx.Canvas, st gfx.Rect, th *theme.Theme) {
	if !v.cropMode {
		return
	}
	scr, _, _, _ := v.cropScreenRect(st)
	if scr.Empty() {
		return
	}
	c.PushClip(st)
	scrim := gfx.RGBA(0, 0, 0, 0.58)
	// 4 outer dim bands around crop hole
	if scr.Y > st.Y {
		c.FillRect(gfx.Rect{X: st.X, Y: st.Y, W: st.W, H: scr.Y - st.Y}, scrim)
	}
	if scr.Bottom() < st.Bottom() {
		c.FillRect(gfx.Rect{X: st.X, Y: scr.Bottom(), W: st.W, H: st.Bottom() - scr.Bottom()}, scrim)
	}
	if scr.X > st.X {
		c.FillRect(gfx.Rect{X: st.X, Y: scr.Y, W: scr.X - st.X, H: scr.H}, scrim)
	}
	if scr.Right() < st.Right() {
		c.FillRect(gfx.Rect{X: scr.Right(), Y: scr.Y, W: st.Right() - scr.Right(), H: scr.H}, scrim)
	}

	// Rule-of-Thirds guides
	guideCol := gfx.RGBA(255, 255, 255, 0.35)
	c.Line(scr.X+scr.W/3, scr.Y, scr.X+scr.W/3, scr.Bottom(), guideCol, 1, false)
	c.Line(scr.X+scr.W*2/3, scr.Y, scr.X+scr.W*2/3, scr.Bottom(), guideCol, 1, false)
	c.Line(scr.X, scr.Y+scr.H/3, scr.Right(), scr.Y+scr.H/3, guideCol, 1, false)
	c.Line(scr.X, scr.Y+scr.H*2/3, scr.Right(), scr.Y+scr.H*2/3, guideCol, 1, false)

	// Crisp white border + 8 resize handles
	c.StrokeRect(scr, gfx.RGB(255, 255, 255), 1.6)
	pts := [][2]float32{
		{scr.X, scr.Y}, {scr.X + scr.W*0.5, scr.Y}, {scr.Right(), scr.Y},
		{scr.Right(), scr.Y + scr.H*0.5}, {scr.Right(), scr.Bottom()},
		{scr.X + scr.W*0.5, scr.Bottom()}, {scr.X, scr.Bottom()}, {scr.X, scr.Y + scr.H*0.5},
	}
	for _, pt := range pts {
		hr := gfx.Rect{X: pt[0] - 4.5, Y: pt[1] - 4.5, W: 9, H: 9}
		c.FillRoundedRect(hr, 2, gfx.RGB(255, 255, 255))
		c.StrokeRoundedRect(hr, 2, th.Palette.Accent, 1.4)
	}

	// Live crop W×H readout badge above crop rect
	dimTxt := fmt.Sprintf("%.0f × %.0f px", math.Round(float64(v.cropRect.W)), math.Round(float64(v.cropRect.H)))
	dimR := gfx.Rect{X: scr.X, Y: max(st.Y+8, scr.Y-26), W: 108, H: 22}
	c.FillRoundedRect(dimR, 5, gfx.RGBA(18, 20, 24, 0.86))
	c.DrawText(dimTxt, dimR, gfx.TextStyle{
		Family: th.FontMono, Size: 11, Weight: com.DWRITE_FONT_WEIGHT_SEMI_BOLD, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Tabular: true,
	}, gfx.RGB(255, 255, 255))
	c.PopClip()

	// Floating bottom Crop Toolbar (Aspect ratios + Copy + Export + Cancel)
	v.cropBarRects = v.cropBarRects[:0]
	barW := min(st.W-20, float32(560))
	barR := gfx.Rect{X: st.X + (st.W-barW)*0.5, Y: st.Bottom() - 48, W: barW, H: 38}
	c.DrawShadow(barR, 19, 0.30)
	c.DrawFluentSurface(barR, 19, th.Palette.Flyout, th.Palette.StrokeStrong, th.Palette.Bevel, th.Dark)

	x := barR.X + 8
	for i, sp := range cropAspectSpecs {
		bw := float32(42)
		if i == 0 {
			bw = 44
		}
		br := gfx.Rect{X: x, Y: barR.Y + 6, W: bw, H: 26}
		v.cropBarRects = append(v.cropBarRects, br)
		lbl := sp.label
		if i == 0 {
			lbl = i18n.Tr(lbl)
		}
		if i == v.cropAspectIdx {
			c.FillRoundedRect(br, 6, th.Palette.Accent)
			drawTxt(c, th, lbl, br, 11, 600, th.Palette.OnAccent, gfx.AlignCenter, gfx.VAlignCenter, false)
		} else {
			if br.Contains(v.hoverX, v.hoverY) {
				c.FillRoundedRect(br, 6, th.Palette.Hover)
			}
			drawTxt(c, th, lbl, br, 11, 500, th.Palette.Ink, gfx.AlignCenter, gfx.VAlignCenter, false)
		}
		x += bw + 3
	}

	// Trailing action buttons: Copy, Export, Cancel
	actLabels := []string{i18n.Tr("复制"), i18n.Tr("导出…"), i18n.Tr("取消")}
	actW := float32(62)
	ax := barR.Right() - 8 - actW*3 - 8
	for i, lbl := range actLabels {
		br := gfx.Rect{X: ax + float32(i)*(actW+4), Y: barR.Y + 6, W: actW, H: 26}
		v.cropBarRects = append(v.cropBarRects, br)
		if i == 0 {
			c.FillRoundedRect(br, 6, th.Palette.Accent)
			drawTxt(c, th, lbl, br, 11.5, 600, th.Palette.OnAccent, gfx.AlignCenter, gfx.VAlignCenter, false)
		} else {
			bg := th.Palette.Control
			if br.Contains(v.hoverX, v.hoverY) {
				bg = th.Palette.ControlHover
			}
			c.FillRoundedRect(br, 6, bg)
			drawTxt(c, th, lbl, br, 11.5, 500, th.Palette.Ink, gfx.AlignCenter, gfx.VAlignCenter, false)
		}
	}
}

func (v *Window) handleCropEvent(ev host.Event) bool {
	if !v.cropMode {
		return false
	}
	st := v.stageRect()
	scr, _, dw, dh := v.cropScreenRect(st)

	doCopyCrop := func() {
		img := v.extractCroppedNRGBA()
		if img == nil {
			return
		}
		winclip.SetImageAsync(img, true, func(err error) {
			if err == nil {
				v.toast(i18n.Trf("已复制裁切图像 (%d×%d)", img.Bounds().Dx(), img.Bounds().Dy()))
			}
		})
		v.cropMode = false
		v.win.Invalidate()
	}
	doExportCrop := func() {
		img := v.extractCroppedNRGBA()
		if img == nil {
			return
		}
		v.cropMode = false
		v.win.Invalidate()
		if v.cb.OnSaveSource != nil {
			v.cb.OnSaveSource(save.ExportSource{
				Image:      img,
				InitialDir: v.col.Dir(),
				Meta:       save.Meta{Now: time.Now(), Width: img.Bounds().Dx(), Height: img.Bounds().Dy()},
			})
		} else if v.cb.OnSave != nil {
			v.cb.OnSave(img)
		}
	}

	switch ev.Kind {
	case host.EventKeyDown:
		switch ev.VK {
		case 0x1B: // Esc
			v.cropMode = false
			v.cropDrag = cropDragNone
			v.win.Invalidate()
			return true
		case 0x0D: // Enter -> Copy cropped image
			doCopyCrop()
			return true
		case 'S':
			if ev.Mods.Ctrl {
				doExportCrop()
				return true
			}
		case 'C':
			if ev.Mods.Ctrl {
				doCopyCrop()
				return true
			}
		}

	case host.EventMouseDown:
		if ev.Button != host.ButtonLeft {
			return false
		}
		// Check floating crop bar buttons
		for i, br := range v.cropBarRects {
			if br.Contains(ev.X, ev.Y) {
				if i < len(cropAspectSpecs) {
					v.applyCropAspect(i)
					return true
				}
				switch i - len(cropAspectSpecs) {
				case 0:
					doCopyCrop()
				case 1:
					doExportCrop()
				case 2:
					v.cropMode = false
					v.win.Invalidate()
				}
				return true
			}
		}
		if !st.Contains(ev.X, ev.Y) {
			return false
		}
		hit := v.hitCropHandle(scr, ev.X, ev.Y)
		if hit != cropDragNone {
			v.cropDrag = hit
			ix, iy, _ := v.camera.ScreenToImage(ev.X, ev.Y, st, float32(dw), float32(dh), float32(v.win.DPI()))
			v.cropStartIX, v.cropStartIY = ix, iy
			v.cropStartRect = v.cropRect
			v.win.SetCapture()
			return true
		}

	case host.EventMouseMove:
		v.hoverX, v.hoverY = ev.X, ev.Y
		if v.cropDrag == cropDragNone {
			if !st.Contains(ev.X, ev.Y) {
				return false
			}
			switch v.hitCropHandle(scr, ev.X, ev.Y) {
			case cropDragMove:
				v.win.SetCursor(host.CursorSizeAll)
			case cropDragW, cropDragE:
				v.win.SetCursor(host.CursorSizeWE)
			case cropDragN, cropDragS:
				v.win.SetCursor(host.CursorSizeNS)
			case cropDragNW, cropDragSE, cropDragNE, cropDragSW:
				v.win.SetCursor(host.CursorHand)
			default:
				v.win.SetCursor(host.CursorArrow)
			}
			v.win.Invalidate()
			return true
		}
		ix, iy, _ := v.camera.ScreenToImage(ev.X, ev.Y, st, float32(dw), float32(dh), float32(v.win.DPI()))
		dx := ix - v.cropStartIX
		dy := iy - v.cropStartIY
		r := v.cropStartRect
		maxW, maxH := float32(dw), float32(dh)
		const minSz = float32(12)

		switch v.cropDrag {
		case cropDragMove:
			r.X = min(maxW-r.W, max(0, r.X+dx))
			r.Y = min(maxH-r.H, max(0, r.Y+dy))
		case cropDragNW:
			nx := min(r.Right()-minSz, max(0, r.X+dx))
			ny := min(r.Bottom()-minSz, max(0, r.Y+dy))
			r = gfx.Rect{X: nx, Y: ny, W: r.Right() - nx, H: r.Bottom() - ny}
		case cropDragNE:
			nw := min(maxW-r.X, max(minSz, r.W+dx))
			ny := min(r.Bottom()-minSz, max(0, r.Y+dy))
			r = gfx.Rect{X: r.X, Y: ny, W: nw, H: r.Bottom() - ny}
		case cropDragSE:
			r.W = min(maxW-r.X, max(minSz, r.W+dx))
			r.H = min(maxH-r.Y, max(minSz, r.H+dy))
		case cropDragSW:
			nx := min(r.Right()-minSz, max(0, r.X+dx))
			nh := min(maxH-r.Y, max(minSz, r.H+dy))
			r = gfx.Rect{X: nx, Y: r.Y, W: r.Right() - nx, H: nh}
		case cropDragN:
			ny := min(r.Bottom()-minSz, max(0, r.Y+dy))
			r = gfx.Rect{X: r.X, Y: ny, W: r.W, H: r.Bottom() - ny}
		case cropDragS:
			r.H = min(maxH-r.Y, max(minSz, r.H+dy))
		case cropDragW:
			nx := min(r.Right()-minSz, max(0, r.X+dx))
			r = gfx.Rect{X: nx, Y: r.Y, W: r.Right() - nx, H: r.H}
		case cropDragE:
			r.W = min(maxW-r.X, max(minSz, r.W+dx))
		}

		// Enforce locked aspect ratio cleanly per dragged edge/corner so N/S/NW/NE anchor properly.
		if v.cropDrag != cropDragMove && v.cropAspectIdx > 0 && v.cropAspectIdx < len(cropAspectSpecs) {
			ratio := cropAspectSpecs[v.cropAspectIdx].ratio
			if ratio > 0 {
				switch v.cropDrag {
				case cropDragN, cropDragS:
					// Vertical edge drag drives height; adjust width symmetrically around horizontal center.
					cx := r.X + r.W*0.5
					nw := max(minSz, r.H*ratio)
					if nw > maxW {
						nw = maxW
						nh := max(minSz, nw/ratio)
						if v.cropDrag == cropDragN {
							r.Y = r.Bottom() - nh
						}
						r.H = nh
					}
					nx := cx - nw*0.5
					if nx < 0 {
						nx = 0
					} else if nx+nw > maxW {
						nx = maxW - nw
					}
					r.X = nx
					r.W = nw
				case cropDragNW, cropDragNE:
					// Top corner drag anchors bottom edge (r.Bottom()).
					bottom := r.Bottom()
					right := r.Right()
					nh := max(minSz, r.W/ratio)
					if nh > bottom {
						nh = bottom
						r.W = max(minSz, nh*ratio)
						if v.cropDrag == cropDragNW {
							r.X = right - r.W
						}
					}
					r.Y = bottom - nh
					r.H = nh
				default:
					// SW, SE, W, E anchor top edge (r.Y).
					right := r.Right()
					nh := max(minSz, r.W/ratio)
					if r.Y+nh > maxH {
						nh = maxH - r.Y
						r.W = max(minSz, nh*ratio)
						if v.cropDrag == cropDragSW || v.cropDrag == cropDragW {
							r.X = right - r.W
						}
					}
					r.H = max(minSz, nh)
				}
			}
		}
		v.cropRect = r
		v.win.Invalidate()
		return true

	case host.EventMouseUp:
		if ev.Button == host.ButtonLeft && v.cropDrag != cropDragNone {
			v.cropDrag = cropDragNone
			v.win.ReleaseCapture()
			v.win.Invalidate()
			return true
		}
	}
	return false
}
