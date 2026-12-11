//go:build windows

package stitch

import (
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"sort"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/splitter"
)

// workbenchModeNames labels the mode switcher: stitching, slicing, PDF and coordinates.
func workbenchModeNames() []string {
	return []string{i18n.Tr("拼图"), i18n.Tr("切图"), "PDF", i18n.Tr("坐标")}
}

// SetMode switches the workbench to stitching (0), slicing (1), PDF (2) or coordinates (3).
func (v *WorkbenchView) SetMode(idx int) {
	if v.modeSeg != nil && idx >= 0 && idx < len(v.modeSeg.Items) {
		v.modeSeg.SetSelected(idx, theme.Current())
	}
	v.setWorkbenchMode(idx)
}

func (v *WorkbenchView) setWorkbenchMode(idx int) {
	if idx < 0 || idx > wbModeCoords {
		return
	}
	if v.wbMode == wbModeCoords && idx != wbModeCoords {
		v.blurCoordEditors(v.lastWin)
		v.co.dragging, v.co.hasHover = false, false
	}
	v.wbMode = idx
	if idx == 1 && len(v.splitHCuts) == 0 && len(v.splitVCuts) == 0 {
		v.recomputeSplitCuts()
	}
	if v.invalidate != nil {
		v.invalidate()
	}
}

func (v *WorkbenchView) recomputeSplitCuts() {
	img, err := v.RenderFinal()
	if err != nil || img == nil {
		v.splitHCuts, v.splitVCuts = nil, nil
		return
	}
	v.splitHCuts, v.splitVCuts = splitter.ComputeCuts(img, v.splitOpts)
	v.splitSelIdx = -1
	v.splitDragIdx = -1
}

func (v *WorkbenchView) splitSliceCount() int {
	return (len(v.splitHCuts) + 1) * (len(v.splitVCuts) + 1)
}

func (v *WorkbenchView) pdfSourceImages() []*image.NRGBA {
	if len(v.pdfSlices) > 0 {
		return v.pdfSlices
	}
	v.doc.mu.Lock()
	defer v.doc.mu.Unlock()
	out := make([]*image.NRGBA, 0, len(v.doc.Items))
	for _, it := range v.doc.Items {
		if it.Image != nil {
			out = append(out, it.Image)
		}
	}
	return out
}

func (v *WorkbenchView) handleSplitCanvasEvent(win *host.Window, ev host.Event) (consumed, dirty bool) {
	if v.previewRect.Empty() || v.previewScale <= 0 {
		return false, false
	}
	caps := v.doc.Capabilities()
	if caps.Width <= 0 || caps.Height <= 0 {
		return false, false
	}
	ox, oy, sc := v.previewRect.X, v.previewRect.Y, v.previewScale

	hitCut := func(mx, my float32) (idx int, isHoriz bool, ok bool) {
		const tol = float32(7)
		if my >= v.previewRect.Y-tol && my <= v.previewRect.Bottom()+tol && mx >= v.previewRect.X-tol && mx <= v.previewRect.Right()+tol {
			for i, y := range v.splitHCuts {
				cy := oy + float32(y)*sc
				if absF32(my-cy) <= tol {
					return i, true, true
				}
			}
			for i, x := range v.splitVCuts {
				cx := ox + float32(x)*sc
				if absF32(mx-cx) <= tol {
					return i, false, true
				}
			}
		}
		return -1, true, false
	}

	switch ev.Kind {
	case host.EventKeyDown:
		if (ev.VK == 0x2E || ev.VK == 0x08) && v.splitSelIdx >= 0 { // Delete / Backspace removes selected cut line
			if v.splitSelVert && v.splitSelIdx < len(v.splitHCuts) {
				v.splitHCuts = append(v.splitHCuts[:v.splitSelIdx], v.splitHCuts[v.splitSelIdx+1:]...)
			} else if !v.splitSelVert && v.splitSelIdx < len(v.splitVCuts) {
				v.splitVCuts = append(v.splitVCuts[:v.splitSelIdx], v.splitVCuts[v.splitSelIdx+1:]...)
			}
			v.splitSelIdx = -1
			return true, true
		}
	case host.EventMouseMove:
		if v.splitDragIdx >= 0 {
			if v.splitDragVert && v.splitDragIdx < len(v.splitHCuts) {
				ny := int(math.Round(float64((ev.Y - oy) / sc)))
				ny = max(4, min(caps.Height-4, ny))
				v.splitHCuts[v.splitDragIdx] = ny
				sort.Ints(v.splitHCuts)
				if idx := sort.SearchInts(v.splitHCuts, ny); idx < len(v.splitHCuts) {
					v.splitDragIdx = idx
					v.splitSelIdx = idx
				}
			} else if !v.splitDragVert && v.splitDragIdx < len(v.splitVCuts) {
				nx := int(math.Round(float64((ev.X - ox) / sc)))
				nx = max(4, min(caps.Width-4, nx))
				v.splitVCuts[v.splitDragIdx] = nx
				sort.Ints(v.splitVCuts)
				if idx := sort.SearchInts(v.splitVCuts, nx); idx < len(v.splitVCuts) {
					v.splitDragIdx = idx
					v.splitSelIdx = idx
				}
			}
			return true, true
		}
		if _, isH, ok := hitCut(ev.X, ev.Y); ok && win != nil {
			if isH {
				win.SetCursor(host.CursorSizeNS)
			} else {
				win.SetCursor(host.CursorSizeWE)
			}
			return false, false
		}
	case host.EventMouseDown:
		if !v.previewRect.Contains(ev.X, ev.Y) {
			return false, false
		}
		if idx, isH, ok := hitCut(ev.X, ev.Y); ok {
			if ev.Button == host.ButtonRight {
				if isH && idx < len(v.splitHCuts) {
					v.splitHCuts = append(v.splitHCuts[:idx], v.splitHCuts[idx+1:]...)
				} else if !isH && idx < len(v.splitVCuts) {
					v.splitVCuts = append(v.splitVCuts[:idx], v.splitVCuts[idx+1:]...)
				}
				v.splitSelIdx = -1
				return true, true
			}
			if ev.Button == host.ButtonLeft {
				v.splitDragIdx = idx
				v.splitDragVert = isH
				v.splitSelIdx = idx
				v.splitSelVert = isH
				if win != nil {
					win.SetCapture()
				}
				return true, true
			}
		}
		if ev.Button == host.ButtonLeft {
			// Click on canvas inserts a new manual cut line on the active axis.
			if v.splitOpts.Axis == splitter.AxisHorizontal {
				nx := max(4, min(caps.Width-4, int(math.Round(float64((ev.X-ox)/sc)))))
				v.splitVCuts = append(v.splitVCuts, nx)
				sort.Ints(v.splitVCuts)
			} else {
				ny := max(4, min(caps.Height-4, int(math.Round(float64((ev.Y-oy)/sc)))))
				v.splitHCuts = append(v.splitHCuts, ny)
				sort.Ints(v.splitHCuts)
			}
			return true, true
		}
	case host.EventMouseUp:
		if v.splitDragIdx >= 0 && ev.Button == host.ButtonLeft {
			v.splitDragIdx = -1
			if win != nil {
				win.ReleaseCapture()
			}
			return true, true
		}
	}
	return false, false
}

func (v *WorkbenchView) drawSplitOverlay(c *gfx.Canvas, th *theme.Theme, ox, oy, sc float32, imgW, imgH int) {
	pal := th.Palette
	ovHalf := float32(v.splitOpts.OverlapPx) * 0.5 * sc
	badgeStyle := gfx.TextStyle{Family: th.FontSans, Size: 10.5, Weight: theme.LabelWeight, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Tabular: true}
	for i, y := range v.splitHCuts {
		cy := oy + float32(y)*sc
		if ovHalf > 0.5 {
			c.FillRect(gfx.Rect{X: ox, Y: cy - ovHalf, W: float32(imgW) * sc, H: ovHalf * 2}, pal.Accent.WithAlpha(0.14))
		}
		col := pal.Accent
		if v.splitSelVert && v.splitSelIdx == i {
			col = pal.Danger
		}
		c.Line(ox, cy, ox+float32(imgW)*sc, cy, col, 1.8, false)
		pill := gfx.Rect{X: ox + 6, Y: cy - 9, W: 54, H: 18}
		c.FillRoundedRect(pill, 4, col)
		c.DrawText(fmt.Sprintf("%d px", y), pill, badgeStyle, pal.OnAccent)
	}
	for i, x := range v.splitVCuts {
		cx := ox + float32(x)*sc
		if ovHalf > 0.5 {
			c.FillRect(gfx.Rect{X: cx - ovHalf, Y: oy, W: ovHalf * 2, H: float32(imgH) * sc}, pal.Accent.WithAlpha(0.14))
		}
		col := pal.Accent
		if !v.splitSelVert && v.splitSelIdx == i {
			col = pal.Danger
		}
		c.Line(cx, oy, cx, oy+float32(imgH)*sc, col, 1.8, false)
		pill := gfx.Rect{X: cx - 27, Y: oy + 6, W: 54, H: 18}
		c.FillRoundedRect(pill, 4, col)
		c.DrawText(fmt.Sprintf("%d px", x), pill, badgeStyle, pal.OnAccent)
	}
}

func (v *WorkbenchView) renderSplitInspector(
	c *gfx.Canvas, th *theme.Theme, pal theme.Palette,
	rx, ry, rw, bw2, bw3, footerTop float32, hasCanvas bool,
	addBtn func(string, int, gfx.Rect, string, icons.ID, bool, bool, bool, bool),
	addInspBtn func(string, gfx.Rect, string, bool),
	secTitle func(txt string, y float32) float32,
) float32 {
	_ = footerTop
	_ = addBtn
	_ = hasCanvas
	ry = secTitle(i18n.Tr("切分方式"), ry)
	addInspBtn("sp_smart", gfx.Rect{X: rx, Y: ry, W: bw2, H: 25}, i18n.Tr("智能防断行"), v.splitOpts.Mode == splitter.ModeSmart)
	addInspBtn("sp_equal", gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 25}, i18n.Tr("均等"), v.splitOpts.Mode == splitter.ModeEqual)
	ry += 29
	addInspBtn("sp_fixed", gfx.Rect{X: rx, Y: ry, W: bw2, H: 25}, i18n.Tr("定高"), v.splitOpts.Mode == splitter.ModeFixedPx)
	addInspBtn("sp_grid", gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 25}, i18n.Tr("网格"), v.splitOpts.Mode == splitter.ModeGrid)
	ry += 32

	if v.splitOpts.Mode != splitter.ModeGrid {
		ry = secTitle(i18n.Tr("切分方向"), ry)
		addInspBtn("sp_axis_v", gfx.Rect{X: rx, Y: ry, W: bw2, H: 25}, i18n.Tr("纵向切"), v.splitOpts.Axis == splitter.AxisVertical)
		addInspBtn("sp_axis_h", gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 25}, i18n.Tr("横向切"), v.splitOpts.Axis == splitter.AxisHorizontal)
		ry += 32
	}

	switch v.splitOpts.Mode {
	case splitter.ModeEqual:
		ry = secTitle(fmt.Sprintf("%s: %d", i18n.Tr("均等"), max(2, v.splitOpts.Count)), ry)
		addInspBtn("sp_cnt_dec", gfx.Rect{X: rx, Y: ry, W: bw2, H: 25}, "- 1", false)
		addInspBtn("sp_cnt_inc", gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 25}, "+ 1", false)
		ry += 32
	case splitter.ModeGrid:
		ry = secTitle(fmt.Sprintf("%s: %d × %d", i18n.Tr("网格"), max(1, v.splitOpts.GridRows), max(1, v.splitOpts.GridCols)), ry)
		addInspBtn("sp_grid_r", gfx.Rect{X: rx, Y: ry, W: bw2, H: 25}, fmt.Sprintf("行 %d +", v.splitOpts.GridRows), false)
		addInspBtn("sp_grid_c", gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 25}, fmt.Sprintf("列 %d +", v.splitOpts.GridCols), false)
		ry += 32
	default:
		ry = secTitle(fmt.Sprintf("%d px", max(200, v.splitOpts.FixedPx)), ry)
		addInspBtn("sp_px_dec", gfx.Rect{X: rx, Y: ry, W: bw2, H: 25}, "- 200px", false)
		addInspBtn("sp_px_inc", gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 25}, "+ 200px", false)
		ry += 32
	}

	ry = secTitle(i18n.Trf("重叠宽度: %d px", v.splitOpts.OverlapPx), ry)
	addInspBtn("sp_ov_0", gfx.Rect{X: rx, Y: ry, W: bw3, H: 25}, "0", v.splitOpts.OverlapPx == 0)
	addInspBtn("sp_ov_48", gfx.Rect{X: rx + bw3 + 4, Y: ry, W: bw3, H: 25}, "48", v.splitOpts.OverlapPx == 48)
	addInspBtn("sp_ov_96", gfx.Rect{X: rx + (bw3+4)*2, Y: ry, W: bw3, H: 25}, "96", v.splitOpts.OverlapPx == 96)
	ry += 32

	c.DrawText(i18n.Trf("将切为 %d 张 · 单击画布加线，拖线微调，右键删线", v.splitSliceCount()),
		gfx.Rect{X: rx, Y: ry, W: rw, H: 36},
		gfx.TextStyle{Family: th.FontSans, Size: 11, Wrap: true, LineSpacing: 15, Tabular: true}, pal.Ink3)
	return ry + 36
}

func (v *WorkbenchView) renderSplitFooter(c *gfx.Canvas, pal theme.Palette, rx, rw, bw2, footerTop float32, hasCanvas bool, addBtn func(string, int, gfx.Rect, string, icons.ID, bool, bool, bool, bool)) {
	c.Line(rx, footerTop, rx+rw, footerTop, pal.Stroke, 1, false)
	by := footerTop + 6
	addBtn("sp_recalc", 0, gfx.Rect{X: rx, Y: by, W: bw2, H: 28}, i18n.Tr("重新切分"), icons.Refresh, false, false, false, !hasCanvas)
	addBtn("sp_clear", 0, gfx.Rect{X: rx + bw2 + 6, Y: by, W: bw2, H: 28}, i18n.Tr("清切线"), icons.Clear, false, false, false, !hasCanvas)
	by += 32
	addBtn("sp_to_pdf", 0, gfx.Rect{X: rx, Y: by, W: bw2, H: 28}, i18n.Tr("转入 PDF"), icons.Document, false, false, false, !hasCanvas)
	addBtn("sp_save", 0, gfx.Rect{X: rx + bw2 + 6, Y: by, W: bw2, H: 28}, i18n.Tr("保存切片"), icons.Save, false, true, false, !hasCanvas)
}

func (v *WorkbenchView) renderPDFInspector(
	c *gfx.Canvas, th *theme.Theme, pal theme.Palette,
	rx, ry, rw, bw2, bw3, footerTop float32, hasCanvas bool,
	addBtn func(string, int, gfx.Rect, string, icons.ID, bool, bool, bool, bool),
	addInspBtn func(string, gfx.Rect, string, bool),
	secTitle func(txt string, y float32) float32,
) float32 {
	_ = footerTop
	_ = addBtn
	_ = hasCanvas
	ry = secTitle(i18n.Tr("纸张尺寸"), ry)
	addInspBtn("pdf_a4", gfx.Rect{X: rx, Y: ry, W: bw3, H: 25}, "A4", v.pdfOpts.Preset == save.PDFA4)
	addInspBtn("pdf_a3", gfx.Rect{X: rx + bw3 + 4, Y: ry, W: bw3, H: 25}, "A3", v.pdfOpts.Preset == save.PDFA3)
	addInspBtn("pdf_a5", gfx.Rect{X: rx + (bw3+4)*2, Y: ry, W: bw3, H: 25}, "A5", v.pdfOpts.Preset == save.PDFA5)
	ry += 29
	addInspBtn("pdf_b5", gfx.Rect{X: rx, Y: ry, W: bw3, H: 25}, "B5", v.pdfOpts.Preset == save.PDFB5)
	addInspBtn("pdf_letter", gfx.Rect{X: rx + bw3 + 4, Y: ry, W: bw3, H: 25}, "Letter", v.pdfOpts.Preset == save.PDFLetter)
	addInspBtn("pdf_orig", gfx.Rect{X: rx + (bw3+4)*2, Y: ry, W: bw3, H: 25}, i18n.Tr("原图"), v.pdfOpts.Preset == save.PDFOriginal)
	ry += 32

	ry = secTitle(i18n.Tr("页面方向"), ry)
	addInspBtn("pdf_port", gfx.Rect{X: rx, Y: ry, W: bw2, H: 25}, i18n.Tr("竖向"), !v.pdfOpts.Landscape)
	addInspBtn("pdf_land", gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 25}, i18n.Tr("横向"), v.pdfOpts.Landscape)
	ry += 32

	ry = secTitle(i18n.Tr("排版模板"), ry)
	addInspBtn("pdf_t1", gfx.Rect{X: rx, Y: ry, W: bw3, H: 25}, i18n.Tr("单页"), v.pdfOpts.Template == save.PDFSingle)
	addInspBtn("pdf_t2", gfx.Rect{X: rx + bw3 + 4, Y: ry, W: bw3, H: 25}, i18n.Tr("2 格"), v.pdfOpts.Template == save.PDFGrid2)
	addInspBtn("pdf_t4", gfx.Rect{X: rx + (bw3+4)*2, Y: ry, W: bw3, H: 25}, i18n.Tr("4 格"), v.pdfOpts.Template == save.PDFGrid4)
	ry += 29
	addInspBtn("pdf_t6", gfx.Rect{X: rx, Y: ry, W: bw3, H: 25}, i18n.Tr("6 格"), v.pdfOpts.Template == save.PDFGrid6)
	addInspBtn("pdf_t9", gfx.Rect{X: rx + bw3 + 4, Y: ry, W: bw3, H: 25}, i18n.Tr("9 格"), v.pdfOpts.Template == save.PDFGrid9)
	addInspBtn("pdf_tid", gfx.Rect{X: rx + (bw3+4)*2, Y: ry, W: bw3, H: 25}, i18n.Tr("证件正反"), v.pdfOpts.Template == save.PDFIDCard)
	ry += 32

	ry = secTitle(i18n.Trf("页边距: %.0f mm", v.pdfOpts.MarginMM), ry)
	addInspBtn("pdf_m0", gfx.Rect{X: rx, Y: ry, W: bw3, H: 25}, "0", v.pdfOpts.MarginMM == 0)
	addInspBtn("pdf_m10", gfx.Rect{X: rx + bw3 + 4, Y: ry, W: bw3, H: 25}, "10", v.pdfOpts.MarginMM == 10)
	addInspBtn("pdf_m20", gfx.Rect{X: rx + (bw3+4)*2, Y: ry, W: bw3, H: 25}, "20", v.pdfOpts.MarginMM == 20)
	ry += 32

	ry = secTitle(i18n.Tr("输出方式"), ry)
	addInspBtn("pdf_merge", gfx.Rect{X: rx, Y: ry, W: bw2, H: 25}, i18n.Tr("合并单个"), !v.pdfSeparate)
	addInspBtn("pdf_sep", gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 25}, i18n.Tr("逐页独立"), v.pdfSeparate)
	ry += 32

	c.DrawText(i18n.Trf("待排版图片: %d 张", len(v.pdfSourceImages())),
		gfx.Rect{X: rx, Y: ry, W: rw, H: 18},
		gfx.TextStyle{Family: th.FontSans, Size: 11, Tabular: true}, pal.Ink3)
	return ry + 18
}

func (v *WorkbenchView) renderPDFFooter(c *gfx.Canvas, pal theme.Palette, rx, rw, bw2, footerTop float32, hasCanvas bool, addBtn func(string, int, gfx.Rect, string, icons.ID, bool, bool, bool, bool)) {
	c.Line(rx, footerTop, rx+rw, footerTop, pal.Stroke, 1, false)
	by := footerTop + 6
	hasImgs := len(v.pdfSourceImages()) > 0 || hasCanvas
	addBtn("pdf_reset_src", 0, gfx.Rect{X: rx, Y: by, W: rw, H: 28}, i18n.Tr("重置源图"), icons.Refresh, false, false, false, len(v.pdfSlices) == 0)
	by += 32
	addBtn("pdf_export", 0, gfx.Rect{X: rx, Y: by, W: rw, H: 28}, i18n.Tr("导出 PDF"), icons.Save, false, true, false, !hasImgs)
	_ = bw2
}

func (v *WorkbenchView) invokeSplitPDFHit(h uiHit) {
	switch h.id {
	case "sp_smart":
		v.splitOpts.Mode = splitter.ModeSmart
		v.recomputeSplitCuts()
	case "sp_equal":
		v.splitOpts.Mode = splitter.ModeEqual
		v.recomputeSplitCuts()
	case "sp_fixed":
		v.splitOpts.Mode = splitter.ModeFixedPx
		v.recomputeSplitCuts()
	case "sp_grid":
		v.splitOpts.Mode = splitter.ModeGrid
		v.recomputeSplitCuts()
	case "sp_axis_v":
		v.splitOpts.Axis = splitter.AxisVertical
		v.recomputeSplitCuts()
	case "sp_axis_h":
		v.splitOpts.Axis = splitter.AxisHorizontal
		v.recomputeSplitCuts()
	case "sp_cnt_dec":
		v.splitOpts.Count = max(2, v.splitOpts.Count-1)
		v.recomputeSplitCuts()
	case "sp_cnt_inc":
		v.splitOpts.Count = min(20, v.splitOpts.Count+1)
		v.recomputeSplitCuts()
	case "sp_grid_r":
		v.splitOpts.GridRows = (v.splitOpts.GridRows % 6) + 1
		v.recomputeSplitCuts()
	case "sp_grid_c":
		v.splitOpts.GridCols = (v.splitOpts.GridCols % 6) + 1
		v.recomputeSplitCuts()
	case "sp_px_dec":
		v.splitOpts.FixedPx = max(200, v.splitOpts.FixedPx-200)
		v.recomputeSplitCuts()
	case "sp_px_inc":
		v.splitOpts.FixedPx = min(8000, v.splitOpts.FixedPx+200)
		v.recomputeSplitCuts()
	case "sp_ov_0":
		v.splitOpts.OverlapPx = 0
	case "sp_ov_48":
		v.splitOpts.OverlapPx = 48
	case "sp_ov_96":
		v.splitOpts.OverlapPx = 96
	case "sp_recalc":
		v.recomputeSplitCuts()
	case "sp_clear":
		v.splitHCuts, v.splitVCuts = nil, nil
		v.splitSelIdx = -1
	case "sp_to_pdf":
		if img, err := v.RenderFinal(); err == nil && img != nil {
			slices := splitter.SplitGrid(img, v.splitHCuts, v.splitVCuts, v.splitOpts.OverlapPx)
			if len(slices) > 0 {
				v.pdfSlices = slices
				v.wbMode = 2
				if v.modeSeg != nil {
					v.modeSeg.SetSelected(2, theme.Current())
				}
				if v.opts.OnToast != nil {
					v.opts.OnToast(i18n.Trf("已将 %d 张切片送入 PDF 排版", len(slices)))
				}
			}
		}
	case "sp_save":
		v.exportSplitSlices()
	case "pdf_a4":
		v.pdfOpts.Preset = save.PDFA4
	case "pdf_a3":
		v.pdfOpts.Preset = save.PDFA3
	case "pdf_a5":
		v.pdfOpts.Preset = save.PDFA5
	case "pdf_b5":
		v.pdfOpts.Preset = save.PDFB5
	case "pdf_letter":
		v.pdfOpts.Preset = save.PDFLetter
	case "pdf_orig":
		v.pdfOpts.Preset = save.PDFOriginal
	case "pdf_port":
		v.pdfOpts.Landscape = false
	case "pdf_land":
		v.pdfOpts.Landscape = true
	case "pdf_t1":
		v.pdfOpts.Template = save.PDFSingle
	case "pdf_t2":
		v.pdfOpts.Template = save.PDFGrid2
	case "pdf_t4":
		v.pdfOpts.Template = save.PDFGrid4
	case "pdf_t6":
		v.pdfOpts.Template = save.PDFGrid6
	case "pdf_t9":
		v.pdfOpts.Template = save.PDFGrid9
	case "pdf_tid":
		v.pdfOpts.Template = save.PDFIDCard
	case "pdf_m0":
		v.pdfOpts.MarginMM = 0
	case "pdf_m10":
		v.pdfOpts.MarginMM = 10
	case "pdf_m20":
		v.pdfOpts.MarginMM = 20
	case "pdf_merge":
		v.pdfSeparate = false
	case "pdf_sep":
		v.pdfSeparate = true
	case "pdf_reset_src":
		v.pdfSlices = nil
	case "pdf_export":
		v.exportMultiPagePDF()
	}
}

func (v *WorkbenchView) exportSplitSlices() {
	img, err := v.RenderFinal()
	if err != nil || img == nil {
		return
	}
	slices := splitter.SplitGrid(img, v.splitHCuts, v.splitVCuts, v.splitOpts.OverlapPx)
	if len(slices) == 0 {
		return
	}
	dst, ok, _ := save.ShowMediaSaveDialog(0, "", "slice.png", i18n.Tr("保存切片"), "png", i18n.Tr("PNG 图像 (*.png)"), "*.png")
	if !ok || dst == "" {
		return
	}
	dir := filepath.Dir(dst)
	ext := filepath.Ext(dst)
	if ext == "" {
		ext = ".png"
	}
	base := dst[:len(dst)-len(ext)]
	go func() {
		saved := 0
		for i, sl := range slices {
			p := fmt.Sprintf("%s_%02d%s", base, i+1, ext)
			data, err := save.Encode(sl, save.FormatPNG, save.EncodeOptions{})
			if err == nil && os.WriteFile(p, data, 0o644) == nil {
				saved++
			}
		}
		_ = dir
		if v.opts.OnToast != nil {
			v.opts.OnToast(i18n.Trf("已保存 %d 张切片", saved))
		}
	}()
}

func (v *WorkbenchView) exportMultiPagePDF() {
	imgs := v.pdfSourceImages()
	if len(imgs) == 0 {
		if single, err := v.RenderFinal(); err == nil && single != nil {
			imgs = []*image.NRGBA{single}
		}
	}
	if len(imgs) == 0 {
		return
	}
	dst, ok, _ := save.ShowMediaSaveDialog(0, "", "document.pdf", i18n.Tr("导出 PDF"), "pdf", "PDF (*.pdf)", "*.pdf")
	if !ok || dst == "" {
		return
	}
	opts := v.pdfOpts
	separate := v.pdfSeparate
	go func() {
		if separate {
			ext := filepath.Ext(dst)
			if ext == "" {
				ext = ".pdf"
			}
			base := dst[:len(dst)-len(ext)]
			written := 0
			err := save.EncodeSeparatePDFsStream(imgs, opts, func(i int, b []byte) error {
				p := fmt.Sprintf("%s_%02d%s", base, i+1, ext)
				if err := os.WriteFile(p, b, 0o644); err != nil {
					return err
				}
				written++
				return nil
			})
			if err != nil {
				if v.opts.OnToast != nil {
					v.opts.OnToast(err.Error())
				}
				return
			}
			if v.opts.OnToast != nil {
				v.opts.OnToast(i18n.Trf("已导出 %d 个独立 PDF", written))
			}
			return
		}
		data, err := save.EncodeMultiPagePDF(imgs, opts)
		if err != nil {
			if v.opts.OnToast != nil {
				v.opts.OnToast(err.Error())
			}
			return
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			if v.opts.OnToast != nil {
				v.opts.OnToast(err.Error())
			}
			return
		}
		if v.opts.OnToast != nil {
			v.opts.OnToast(i18n.Tr("已导出多页 PDF"))
		}
	}()
}

func absF32(x float32) float32 {
	if x < 0 {
		return -x
	}
	return x
}
