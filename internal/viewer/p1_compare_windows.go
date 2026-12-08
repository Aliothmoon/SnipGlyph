//go:build windows

package viewer

import (
	"context"
	"fmt"
	"math"
	"path/filepath"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/imgcodec"
	"SnipGlyph/internal/imglist"
	"SnipGlyph/internal/imgview"
)

type compareSubMode uint8

const (
	compareSideBySide compareSubMode = iota // 2~4-Up synced grid
	compareSplitWipe                        // 2-image vertical curtain wipe
	compareDiffHeat                         // 2-image pixel diff heatmap + PSNR
)

type compareSlot struct {
	entry   imglist.Entry
	surf    imgview.ImageSurface
	offX    float32
	offY    float32
	loaded  bool
	loadErr string
}

// toggleCompareMode enters or exits 2~4-Up Synced Comparison + Split Wipe + Diff Heatmap mode (`C`).
func (v *Window) toggleCompareMode() {
	if v.compareMode {
		v.exitCompareMode()
		return
	}
	entries, curIdx := v.col.Snapshot()
	var targets []imglist.Entry
	if len(v.selectedKeys) >= 2 {
		for _, e := range entries {
			if v.selectedKeys[e.Key] {
				targets = append(targets, e)
				if len(targets) >= 4 {
					break
				}
			}
		}
	}
	if len(targets) < 2 && len(entries) >= 2 {
		i0 := max(0, min(len(entries)-1, curIdx))
		i1 := (i0 + 1) % len(entries)
		targets = []imglist.Entry{entries[i0], entries[i1]}
	}
	if len(targets) < 2 {
		v.toast(i18n.Tr("需要至少 2 张图片才能开启同步对比"))
		return
	}

	v.gridMode = false
	v.cropMode = false
	v.rulerMode = false
	v.compareMode = true
	v.compareSub = compareSideBySide
	v.compareWipePos = 0.5
	v.compareAltSlot = -1
	v.compareSlots = make([]compareSlot, len(targets))
	v.compareDiffSurf.Close()
	v.compareDiffStats = ""

	gen := v.compareGen.Add(1)
	for i, ent := range targets {
		v.compareSlots[i].entry = ent
		idx := i
		eSnap := ent
		go func() {
			var dec *imgcodec.DecodedImage
			var err error
			if eSnap.Path != "" {
				dec, err = imgcodec.DecodeFile(context.Background(), eSnap.Path, imgcodec.DecodeOptions{})
			} else if eSnap.Load != nil {
				dec, err = eSnap.Load()
			}
			host.Post(func() {
				if v.closed || !v.compareMode || v.compareGen.Load() != gen || idx >= len(v.compareSlots) {
					return
				}
				if err != nil || dec == nil {
					if err != nil {
						v.compareSlots[idx].loadErr = err.Error()
					}
					v.win.Invalidate()
					return
				}
				v.compareSlots[idx].surf.SetStatic(dec, nil)
				v.compareSlots[idx].loaded = true
				if idx == 0 {
					st := v.stageRect()
					fitW := st.W * 0.5
					fitH := st.H
					if len(v.compareSlots) >= 3 {
						fitH = st.H * 0.5
					}
					v.camera.Mode = imgview.ZoomFit
					v.camera.ResetForImage(float32(dec.Width), float32(dec.Height), fitW, fitH, float32(v.win.DPI()))
				}
				if v.compareSub == compareDiffHeat && len(v.compareSlots) >= 2 && v.compareSlots[0].loaded && v.compareSlots[1].loaded {
					v.rebuildCompareDiffHeatmapAsync(gen)
				}
				v.win.Invalidate()
			})
		}()
	}
	v.win.Invalidate()
}

// closeCompareResources releases compare GPU bitmaps without touching v.win (safe in WM_DESTROY cleanup).
func (v *Window) closeCompareResources() {
	v.compareGen.Add(1)
	for i := range v.compareSlots {
		v.compareSlots[i].surf.Close()
	}
	v.compareSlots = nil
	v.compareDiffSurf.Close()
	v.compareDiffStats = ""
	v.compareMode = false
	v.compareWipeDrag = false
	v.compareAltSlot = -1
}

func (v *Window) exitCompareMode() {
	if !v.compareMode {
		return
	}
	v.closeCompareResources()
	v.resetCamera()
	v.win.Invalidate()
}

// compareHeatLUT precomputes the 256-entry BGRA heatmap palette (1 KB in L1 cache, zero float math per pixel).
var compareHeatLUT = func() [256][4]uint8 {
	var lut [256][4]uint8
	for mag := 0; mag < 256; mag++ {
		t := min(1.0, float64(mag)*6.0/255.0)
		var rr, gg, bb uint8
		switch {
		case t <= 0.001:
			rr, gg, bb = 16, 20, 34
		case t < 0.35:
			u := t / 0.35
			rr, gg, bb = 16, uint8(40+u*180), uint8(120+u*135)
		case t < 0.70:
			u := (t - 0.35) / 0.35
			rr, gg, bb = uint8(16+u*239), uint8(220+u*25), uint8(255*(1-u))
		default:
			u := (t - 0.70) / 0.30
			rr, gg, bb = 255, uint8(245*(1-u)), uint8(20*(1-u))
		}
		lut[mag] = [4]uint8{bb, gg, rr, 255}
	}
	return lut
}()

func (v *Window) rebuildCompareDiffHeatmapAsync(gen uint64) {
	if len(v.compareSlots) < 2 {
		return
	}
	d0 := v.compareSlots[0].surf.Decoded()
	d1 := v.compareSlots[1].surf.Decoded()
	if d0 == nil || d1 == nil {
		return
	}
	// Run all pixel conversions & diff computation off the UI thread (0 ms UI stall!).
	go func() {
		var pixA, pixB []byte
		var strideA, strideB, w, h int
		if !d0.Meta.HasAlpha && !d1.Meta.HasAlpha && len(d0.PremulBGRA) >= d0.Height*d0.Stride && len(d1.PremulBGRA) >= d1.Height*d1.Stride {
			// Opaque fast path: PremulBGRA holds exact B,G,R bytes — skip both ToNRGBA() copies (saves 16-66 MB)!
			w = min(d0.Width, d1.Width)
			h = min(d0.Height, d1.Height)
			pixA, strideA = d0.PremulBGRA, d0.Stride
			pixB, strideB = d1.PremulBGRA, d1.Stride
		} else {
			a := d0.ToNRGBA()
			b := d1.ToNRGBA()
			if a == nil || b == nil {
				return
			}
			w = min(a.Bounds().Dx(), b.Bounds().Dx())
			h = min(a.Bounds().Dy(), b.Bounds().Dy())
			pixA, strideA = a.Pix, a.Stride
			pixB, strideB = b.Pix, b.Stride
		}
		if w <= 0 || h <= 0 {
			return
		}
		heat := make([]byte, w*h*4)
		var sqSum uint64
		var diffPx int64
		totalPx := int64(w) * int64(h)
		rowBytes := w * 4
		for y := 0; y < h; y++ {
			rowA := pixA[y*strideA : y*strideA+rowBytes]
			rowB := pixB[y*strideB : y*strideB+rowBytes]
			hRow := heat[y*rowBytes : y*rowBytes+rowBytes]
			for o := 0; o < rowBytes; o += 4 {
				d0c := int(rowA[o]) - int(rowB[o])
				d1c := int(rowA[o+1]) - int(rowB[o+1])
				d2c := int(rowA[o+2]) - int(rowB[o+2])
				sqSum += uint64(d0c*d0c + d1c*d1c + d2c*d2c)
				if d0c < 0 {
					d0c = -d0c
				}
				if d1c < 0 {
					d1c = -d1c
				}
				if d2c < 0 {
					d2c = -d2c
				}
				mag := d0c
				if d1c > mag {
					mag = d1c
				}
				if d2c > mag {
					mag = d2c
				}
				if mag > 0 {
					diffPx++
				}
				c := compareHeatLUT[mag]
				hRow[o] = c[0]
				hRow[o+1] = c[1]
				hRow[o+2] = c[2]
				hRow[o+3] = 255
			}
		}
		mse := float64(sqSum) / float64(3*max(int64(1), totalPx))
		psnrStr := "∞ dB"
		if mse > 0.0001 {
			psnr := 10.0 * math.Log10(255.0*255.0/mse)
			psnrStr = fmt.Sprintf("%.2f dB", psnr)
		}
		diffPct := float64(diffPx) * 100.0 / float64(max(int64(1), totalPx))
		statTxt := fmt.Sprintf("PSNR %s  ·  %s %.2f%%", psnrStr, i18n.Tr("差异像素"), diffPct)
		dec := &imgcodec.DecodedImage{
			Width:      w,
			Height:     h,
			Stride:     rowBytes,
			PremulBGRA: heat,
		}
		host.Post(func() {
			if v.closed || !v.compareMode || v.compareGen.Load() != gen {
				return
			}
			v.compareDiffSurf.SetStatic(dec, nil)
			v.compareDiffStats = statTxt
			v.win.Invalidate()
		})
	}()
}

func (v *Window) comparePaneRects(st gfx.Rect) []gfx.Rect {
	n := len(v.compareSlots)
	if n <= 1 || v.compareSub != compareSideBySide {
		return []gfx.Rect{st}
	}
	const gap = float32(4)
	if n == 2 {
		w := (st.W - gap) * 0.5
		return []gfx.Rect{
			{X: st.X, Y: st.Y, W: w, H: st.H},
			{X: st.X + w + gap, Y: st.Y, W: w, H: st.H},
		}
	}
	w := (st.W - gap) * 0.5
	h := (st.H - gap) * 0.5
	rects := []gfx.Rect{
		{X: st.X, Y: st.Y, W: w, H: h},
		{X: st.X + w + gap, Y: st.Y, W: w, H: h},
		{X: st.X, Y: st.Y + h + gap, W: w, H: h},
	}
	if n >= 4 {
		rects = append(rects, gfx.Rect{X: st.X + w + gap, Y: st.Y + h + gap, W: w, H: h})
	}
	return rects
}

func (v *Window) drawCompareView(c *gfx.Canvas, st gfx.Rect, th *theme.Theme) {
	v.comparePillRects = v.comparePillRects[:0]
	n := len(v.compareSlots)
	if n < 2 {
		return
	}

	ro := imgview.RenderOptions{
		NearestThreshold: v.settings.NearestThreshold,
		Interacting:      v.interacting,
		ColorManagement:  v.settings.ColorManagement,
	}
	slotTransform := func(s *compareSlot) imgview.Transform {
		orient := uint8(1)
		if dec := s.surf.Decoded(); dec != nil && dec.Meta.Orientation >= 1 && dec.Meta.Orientation <= 8 {
			orient = dec.Meta.Orientation
		}
		return imgview.Transform{EXIFOrient: orient}
	}

	switch v.compareSub {
	case compareSideBySide:
		panes := v.comparePaneRects(st)
		for i, pr := range panes {
			if i >= n {
				break
			}
			c.FillRect(pr, gfx.RGB(20, 22, 26))
			slot := &v.compareSlots[i]
			if slot.loaded {
				cam := v.camera
				cam.PanX += slot.offX
				cam.PanY += slot.offY
				slot.surf.Draw(c, v.win.Surface(), pr, &cam, slotTransform(slot), ro)
			} else if slot.loadErr != "" {
				drawTxt(c, th, slot.loadErr, pr, 12, 400, th.Palette.Danger, gfx.AlignCenter, gfx.VAlignCenter, true)
			} else {
				drawTxt(c, th, i18n.Tr("正在加载图像…"), pr, 12, 400, th.Palette.Ink3, gfx.AlignCenter, gfx.VAlignCenter, false)
			}
			c.StrokeRect(pr, th.Palette.Stroke, 1)

			name := filepath.Base(slot.entry.Title)
			if slot.entry.Path != "" {
				name = filepath.Base(slot.entry.Path)
			}
			tagR := gfx.Rect{X: pr.X + 8, Y: pr.Bottom() - 28, W: min(pr.W-16, 220), H: 22}
			c.FillRoundedRect(tagR, 5, gfx.RGBA(18, 20, 24, 0.78))
			drawTxt(c, th, fmt.Sprintf("%d. %s", i+1, name), tagR.Inset(6, 0), 11, 500, gfx.RGB(255, 255, 255), gfx.AlignLeading, gfx.VAlignCenter, false)
		}

	case compareSplitWipe:
		sx := st.X + st.W*v.compareWipePos
		leftR := gfx.Rect{X: st.X, Y: st.Y, W: max(0, sx-st.X), H: st.H}
		rightR := gfx.Rect{X: sx, Y: st.Y, W: max(0, st.Right()-sx), H: st.H}

		if v.compareSlots[0].loaded {
			c.PushClip(leftR)
			cam0 := v.camera
			cam0.PanX += v.compareSlots[0].offX
			cam0.PanY += v.compareSlots[0].offY
			v.compareSlots[0].surf.Draw(c, v.win.Surface(), st, &cam0, slotTransform(&v.compareSlots[0]), ro)
			c.PopClip()
		}
		if v.compareSlots[1].loaded {
			c.PushClip(rightR)
			cam1 := v.camera
			cam1.PanX += v.compareSlots[1].offX
			cam1.PanY += v.compareSlots[1].offY
			v.compareSlots[1].surf.Draw(c, v.win.Surface(), st, &cam1, slotTransform(&v.compareSlots[1]), ro)
			c.PopClip()
		}
		c.Line(sx, st.Y, sx, st.Bottom(), gfx.RGBA(0, 0, 0, 0.6), 3.0, false)
		c.Line(sx, st.Y, sx, st.Bottom(), gfx.RGB(255, 255, 255), 1.5, false)
		hr := gfx.Rect{X: sx - 13, Y: st.Y + st.H*0.5 - 13, W: 26, H: 26}
		c.FillRoundedRect(hr, 13, gfx.RGBA(18, 20, 24, 0.88))
		c.StrokeRoundedRect(hr, 13, gfx.RGB(255, 255, 255), 1.2)
		drawTxt(c, th, "◀▶", hr, 10.5, 700, gfx.RGB(255, 255, 255), gfx.AlignCenter, gfx.VAlignCenter, false)

	case compareDiffHeat:
		rw, _ := v.compareDiffSurf.RawSize()
		if rw > 0 {
			v.compareDiffSurf.Draw(c, v.win.Surface(), st, &v.camera, imgview.Transform{EXIFOrient: 1}, ro)
		} else {
			drawTxt(c, th, i18n.Tr("正在计算像素差异热力图…"), st, 13, 400, th.Palette.Ink2, gfx.AlignCenter, gfx.VAlignCenter, false)
		}
		if v.compareDiffStats != "" {
			sr := gfx.Rect{X: st.X + (st.W-260)*0.5, Y: st.Bottom() - 36, W: 260, H: 26}
			c.FillRoundedRect(sr, 6, gfx.RGBA(18, 20, 24, 0.88))
			c.StrokeRoundedRect(sr, 6, th.Palette.Accent, 1)
			c.DrawText(v.compareDiffStats, sr, gfx.TextStyle{
				Family: th.FontMono, Size: 11.5, Weight: com.DWRITE_FONT_WEIGHT_SEMI_BOLD, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Tabular: true,
			}, gfx.RGB(255, 255, 255))
		}
	}

	labels := []string{i18n.Tr("并排同步"), i18n.Tr("分屏卷帘"), i18n.Tr("差异热力图"), i18n.Tr("退出 (Esc)")}
	pillW := float32(348)
	pillR := gfx.Rect{X: st.X + (st.W-pillW)*0.5, Y: st.Y + 10, W: pillW, H: 32}
	c.DrawShadow(pillR, 16, 0.28)
	c.DrawFluentSurface(pillR, 16, th.Palette.Flyout, th.Palette.StrokeStrong, th.Palette.Bevel, th.Dark)
	btnW := (pillW - 12) / float32(len(labels))
	for i, lbl := range labels {
		br := gfx.Rect{X: pillR.X + 6 + float32(i)*btnW, Y: pillR.Y + 4, W: btnW - 2, H: 24}
		v.comparePillRects = append(v.comparePillRects, br)
		active := i < 3 && compareSubMode(i) == v.compareSub
		if active {
			c.FillRoundedRect(br, 12, th.Palette.Accent)
			drawTxt(c, th, lbl, br, 11, 600, th.Palette.OnAccent, gfx.AlignCenter, gfx.VAlignCenter, false)
		} else {
			if br.Contains(v.hoverX, v.hoverY) {
				c.FillRoundedRect(br, 12, th.Palette.Hover)
			}
			drawTxt(c, th, lbl, br, 11, 500, th.Palette.Ink, gfx.AlignCenter, gfx.VAlignCenter, false)
		}
	}
}

func (v *Window) handleCompareEvent(ev host.Event) bool {
	if !v.compareMode {
		return false
	}
	st := v.stageRect()
	switch ev.Kind {
	case host.EventKeyDown:
		if ev.VK == 0x1B {
			v.exitCompareMode()
			return true
		}
	case host.EventMouseDown:
		if ev.Button == host.ButtonLeft {
			for i, br := range v.comparePillRects {
				if br.Contains(ev.X, ev.Y) {
					if i == 3 {
						v.exitCompareMode()
						return true
					}
					v.compareSub = compareSubMode(i)
					if v.compareSub == compareDiffHeat {
						v.rebuildCompareDiffHeatmapAsync(v.compareGen.Load())
					}
					v.win.Invalidate()
					return true
				}
			}
			if !st.Contains(ev.X, ev.Y) {
				return false
			}
			if v.compareSub == compareSplitWipe {
				sx := st.X + st.W*v.compareWipePos
				if math.Abs(float64(ev.X-sx)) <= 14 {
					v.compareWipeDrag = true
					v.win.SetCapture()
					v.win.SetCursor(host.CursorSizeWE)
					return true
				}
			}
			if ev.Mods.Alt && v.compareSub == compareSideBySide {
				for i, pr := range v.comparePaneRects(st) {
					if pr.Contains(ev.X, ev.Y) && i < len(v.compareSlots) {
						v.compareAltSlot = i
						v.panStartX, v.panStartY = ev.X, ev.Y
						v.panBaseX, v.panBaseY = v.compareSlots[i].offX, v.compareSlots[i].offY
						v.win.SetCapture()
						v.win.SetCursor(host.CursorSizeAll)
						return true
					}
				}
			}
			v.panning = true
			v.panStartX, v.panStartY = ev.X, ev.Y
			v.panBaseX, v.panBaseY = v.camera.PanX, v.camera.PanY
			v.win.SetCapture()
			v.win.SetCursor(host.CursorSizeAll)
			return true
		}
	case host.EventMouseMove:
		v.hoverX, v.hoverY = ev.X, ev.Y
		if v.compareWipeDrag {
			p := (ev.X - st.X) / max(1, st.W)
			v.compareWipePos = min(0.96, max(0.04, p))
			v.win.Invalidate()
			return true
		}
		if v.compareAltSlot >= 0 && v.compareAltSlot < len(v.compareSlots) {
			v.compareSlots[v.compareAltSlot].offX = v.panBaseX + (ev.X - v.panStartX)
			v.compareSlots[v.compareAltSlot].offY = v.panBaseY + (ev.Y - v.panStartY)
			v.win.Invalidate()
			return true
		}
		if v.panning {
			v.camera.PanX = v.panBaseX + (ev.X - v.panStartX)
			v.camera.PanY = v.panBaseY + (ev.Y - v.panStartY)
			v.win.Invalidate()
			return true
		}
		if v.compareSub == compareSplitWipe && st.Contains(ev.X, ev.Y) {
			if math.Abs(float64(ev.X-(st.X+st.W*v.compareWipePos))) <= 14 {
				v.win.SetCursor(host.CursorSizeWE)
			} else {
				v.win.SetCursor(host.CursorArrow)
			}
		}
	case host.EventMouseUp:
		if ev.Button == host.ButtonLeft && (v.compareWipeDrag || v.compareAltSlot >= 0 || v.panning) {
			v.compareWipeDrag = false
			v.compareAltSlot = -1
			v.panning = false
			v.win.ReleaseCapture()
			v.win.SetCursor(host.CursorArrow)
			return true
		}
	case host.EventMouseWheel:
		if st.Contains(ev.X, ev.Y) {
			panes := v.comparePaneRects(st)
			targetPane := st
			for _, pr := range panes {
				if pr.Contains(ev.X, ev.Y) {
					targetPane = pr
					break
				}
			}
			v.camera.ZoomWheel(ev.WheelDelta, ev.X, ev.Y, targetPane.X+targetPane.W*0.5, targetPane.Y+targetPane.H*0.5, float32(v.win.DPI()))
			v.win.Invalidate()
			return true
		}
	}
	return false
}
