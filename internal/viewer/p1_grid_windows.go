//go:build windows

package viewer

import (
	"fmt"
	"path/filepath"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
)

func (v *Window) toggleGridMode() {
	if v.col.Len() == 0 {
		return
	}
	v.gridMode = !v.gridMode
	if v.gridMode {
		v.exitCompareMode()
		v.cropMode = false
		v.rulerMode = false
		if v.gridCellDIP < 96 {
			v.gridCellDIP = 164
		}
		if v.selectedKeys == nil {
			v.selectedKeys = make(map[string]bool)
		}
		v.gridLastClickIdx = v.col.Index()
	}
	v.win.Invalidate()
}

func (v *Window) gridMetrics(st gfx.Rect) (cols int, cellW, cellH, pad, gap float32) {
	pad = 16
	gap = 12
	base := v.gridCellDIP
	if base < 96 {
		base = 164
	}
	availW := max(120, st.W-pad*2)
	cols = max(1, int((availW+gap)/(base+gap)))
	cellW = (availW - float32(cols-1)*gap) / float32(cols)
	cellH = cellW*0.78 + 26
	return cols, cellW, cellH, pad, gap
}

func (v *Window) gridHitIndex(st gfx.Rect, x, y float32, n int) int {
	if !st.Contains(x, y) || n == 0 {
		return -1
	}
	cols, cellW, cellH, pad, gap := v.gridMetrics(st)
	relX := x - (st.X + pad)
	relY := y - (st.Y + pad) + v.gridScroll.Offset()
	if relX < 0 || relY < 0 {
		return -1
	}
	col := int(relX / (cellW + gap))
	row := int(relY / (cellH + gap))
	if col < 0 || col >= cols {
		return -1
	}
	if relX-float32(col)*(cellW+gap) > cellW || relY-float32(row)*(cellH+gap) > cellH {
		return -1
	}
	idx := row*cols + col
	if idx < 0 || idx >= n {
		return -1
	}
	return idx
}

func (v *Window) drawGridView(c *gfx.Canvas, st gfx.Rect, th *theme.Theme, now time.Time) bool {
	_, keep := v.gridScroll.Update(now)
	totalLen := v.col.Len()
	if totalLen == 0 {
		drawTxt(c, th, i18n.Tr("当前目录没有可显示的图片"), st, 14, 400, th.Palette.Ink3, gfx.AlignCenter, gfx.VAlignCenter, false)
		return keep
	}

	cols, cellW, cellH, pad, gap := v.gridMetrics(st)
	rows := (totalLen + cols - 1) / cols
	extraBottom := float32(20)
	if len(v.selectedKeys) > 0 {
		extraBottom = 72
	}
	contentH := pad*2 + float32(rows)*(cellH+gap) + extraBottom
	v.gridScroll.SetBounds(contentH, st.H)

	c.PushClip(st)
	off := v.gridScroll.Offset()
	firstRow := max(0, int((off-pad)/(cellH+gap)))
	lastRow := min(rows-1, int((off+st.H)/(cellH+gap))+1)
	firstIdx := firstRow * cols
	lastIdx := min(totalLen, (lastRow+1)*cols)
	vis, activeIdx, _ := v.col.SliceRange(firstIdx, lastIdx, v.gridVisBuf)
	v.gridVisBuf = vis
	focus := thumbFocus(firstIdx, lastIdx-1, activeIdx)

	for row := firstRow; row <= lastRow; row++ {
		for col := 0; col < cols; col++ {
			idx := row*cols + col
			rel := idx - firstIdx
			if idx >= totalLen || rel < 0 || rel >= len(vis) {
				break
			}
			ent := vis[rel]
			cx := st.X + pad + float32(col)*(cellW+gap)
			cy := st.Y + pad + float32(row)*(cellH+gap) - off
			card := gfx.Rect{X: cx, Y: cy, W: cellW, H: cellH}

			selected := v.selectedKeys[ent.Key]
			isActive := idx == activeIdx
			hovered := idx == v.gridHoverIdx

			bg := th.Palette.Layer
			if selected {
				bg = th.Palette.SelectedBg
			} else if hovered {
				bg = th.Palette.ControlHover
			}
			c.FillRoundedRect(card, 8, bg)

			thumbBox := gfx.Rect{X: card.X + 6, Y: card.Y + 6, W: card.W - 12, H: card.H - 32}
			bmp := v.thumbs.GetOrRequest(v.win.Surface(), ent, abs(idx-focus), v.thumbReadyCb)
			if bmp != nil {
				sz := bmp.GetPixelSize()
				bw, bh := float32(max(1, int(sz.Width))), float32(max(1, int(sz.Height)))
				sc := min(thumbBox.W/bw, thumbBox.H/bh)
				dw, dh := bw*sc, bh*sc
				dst := gfx.Rect{X: thumbBox.X + (thumbBox.W-dw)*0.5, Y: thumbBox.Y + (thumbBox.H-dh)*0.5, W: dw, H: dh}
				c.DrawBitmap(bmp, dst, 1.0, false)
			} else {
				icons.Draw(c, icons.Image, thumbBox.Inset(thumbBox.W*0.32, thumbBox.H*0.28), th.Palette.Ink3)
			}

			if selected {
				chk := gfx.Rect{X: card.Right() - 24, Y: card.Y + 8, W: 18, H: 18}
				c.FillRoundedRect(chk, 9, th.Palette.Accent)
				icons.Draw(c, icons.Check, chk.Inset(3, 3), th.Palette.OnAccent)
			}

			name := ent.Title
			if ent.Path != "" {
				name = filepath.Base(ent.Path)
			}
			capR := gfx.Rect{X: card.X + 6, Y: card.Bottom() - 24, W: card.W - 12, H: 20}
			drawTxt(c, th, name, capR, 11, 500, th.Palette.Ink, gfx.AlignCenter, gfx.VAlignCenter, false)

			borderCol := th.Palette.Stroke
			borderW := float32(1)
			if selected || isActive {
				borderCol = th.Palette.Accent
				borderW = 2
			}
			c.StrokeRoundedRect(card, 8, borderCol, borderW)
		}
	}

	v.prefetchThumbs(firstIdx, lastIdx-1)

	if thumb, ok := v.gridScroll.ThumbRect(st); ok {
		op, _ := v.gridScroll.BarState()
		if op > 0.01 {
			c.FillRoundedRect(thumb, thumb.W*0.5, th.Palette.ScrollThumb.MulAlpha(op))
		}
	}
	c.PopClip()

	v.gridBarRects = v.gridBarRects[:0]
	if selCount := len(v.selectedKeys); selCount > 0 {
		barW := min(st.W-24, float32(520))
		barR := gfx.Rect{X: st.X + (st.W-barW)*0.5, Y: st.Bottom() - 48, W: barW, H: 38}
		c.DrawShadow(barR, 19, 0.30)
		c.DrawFluentSurface(barR, 19, th.Palette.Flyout, th.Palette.StrokeStrong, th.Palette.Bevel, th.Dark)

		lbls := []string{
			fmt.Sprintf(i18n.Tr("对比 (%d)"), min(4, selCount)),
			i18n.Tr("图片压缩"),
			i18n.Tr("移动至…"),
			i18n.Tr("删除"),
			i18n.Tr("取消选择"),
		}
		bw := (barR.W - 16) / float32(len(lbls))
		for i, lbl := range lbls {
			br := gfx.Rect{X: barR.X + 8 + float32(i)*bw, Y: barR.Y + 5, W: bw - 4, H: 28}
			v.gridBarRects = append(v.gridBarRects, br)
			disabled := (i == 0 && selCount < 2) || (i == 1 && v.cb.OnOpenBatch == nil)
			if !disabled && br.Contains(v.hoverX, v.hoverY) {
				c.FillRoundedRect(br, 6, th.Palette.HoverStrong)
			}
			col := th.Palette.Ink
			if disabled {
				col = th.Palette.Ink3
			} else if i == 0 {
				col = th.Palette.Accent
			} else if i == 3 {
				col = th.Palette.Danger
			}
			drawTxt(c, th, lbl, br, 11.5, 600, col, gfx.AlignCenter, gfx.VAlignCenter, false)
		}
	}
	return keep
}

func (v *Window) selectedDiskPaths() []string {
	entries, _ := v.col.Snapshot()
	var out []string
	for _, e := range entries {
		if v.selectedKeys[e.Key] && e.Path != "" {
			out = append(out, e.Path)
		}
	}
	return out
}

func (v *Window) handleGridEvent(ev host.Event) bool {
	if !v.gridMode {
		return false
	}
	st := v.stageRect()
	totalLen := v.col.Len()
	activeIdx := v.col.Index()

	switch ev.Kind {
	case host.EventKeyDown:
		switch ev.VK {
		case 0x1B:
			if len(v.selectedKeys) > 0 {
				clear(v.selectedKeys)
				v.win.Invalidate()
				return true
			}
			v.toggleGridMode()
			return true
		case 0x0D:
			v.gridMode = false
			clear(v.selectedKeys)
			v.loadCurrentEntry(true)
			return true
		case 0x20:
			if ent, ok := v.col.At(activeIdx); ok {
				k := ent.Key
				if v.selectedKeys[k] {
					delete(v.selectedKeys, k)
				} else {
					v.selectedKeys[k] = true
				}
				v.win.Invalidate()
			}
			return true
		case 'A':
			if ev.Mods.Ctrl {
				entries, _ := v.col.Snapshot()
				for _, e := range entries {
					v.selectedKeys[e.Key] = true
				}
				v.win.Invalidate()
				return true
			}
		case 'G':
			if !ev.Mods.Ctrl && !ev.Mods.Alt {
				v.toggleGridMode()
				return true
			}
		case 'C':
			if !ev.Mods.Ctrl && !ev.Mods.Alt && len(v.selectedKeys) >= 2 {
				v.toggleCompareMode()
				return true
			}
		}

	case host.EventMouseWheel:
		if !st.Contains(ev.X, ev.Y) {
			return false
		}
		if ev.Mods.Ctrl {
			delta := float32(20)
			if ev.WheelDelta < 0 {
				delta = -20
			}
			v.gridCellDIP = min(320, max(96, v.gridCellDIP+delta))
			v.win.Invalidate()
			return true
		}
		v.gridScroll.OnWheel(ev.WheelDelta, host.WheelScrollLines(), time.Now(), theme.Current().ReducedMotion)
		v.win.Invalidate()
		return true

	case host.EventMouseMove:
		v.hoverX, v.hoverY = ev.X, ev.Y
		if !st.Contains(ev.X, ev.Y) {
			if v.gridHoverIdx != -1 {
				v.gridHoverIdx = -1
				v.win.Invalidate()
			}
			return false
		}
		idx := v.gridHitIndex(st, ev.X, ev.Y, totalLen)
		if idx != v.gridHoverIdx {
			v.gridHoverIdx = idx
			v.win.Invalidate()
		}
		if idx >= 0 {
			v.win.SetCursor(host.CursorHand)
		} else {
			v.win.SetCursor(host.CursorArrow)
		}
		return true

	case host.EventMouseDown:
		if ev.Button != host.ButtonLeft {
			return false
		}
		for i, br := range v.gridBarRects {
			if br.Contains(ev.X, ev.Y) {
				switch i {
				case 0:
					if len(v.selectedKeys) >= 2 {
						v.toggleCompareMode()
					}
				case 1:
					if paths := v.selectedDiskPaths(); len(paths) > 0 && v.cb.OnOpenBatch != nil {
						v.cb.OnOpenBatch(paths)
					}
				case 2:
					v.openTriageModal()
				case 3:
					v.actionDeleteSelected()
				case 4:
					v.selectedKeys = make(map[string]bool)
					v.win.Invalidate()
				}
				return true
			}
		}
		idx := v.gridHitIndex(st, ev.X, ev.Y, totalLen)
		if idx >= 0 {
			ent, ok := v.col.At(idx)
			if !ok {
				return true
			}
			if ev.Mods.Ctrl {
				if v.selectedKeys[ent.Key] {
					delete(v.selectedKeys, ent.Key)
				} else {
					v.selectedKeys[ent.Key] = true
				}
			} else if ev.Mods.Shift && v.gridLastClickIdx >= 0 && v.gridLastClickIdx < totalLen {
				lo, hi := min(v.gridLastClickIdx, idx), max(v.gridLastClickIdx, idx)
				for j := lo; j <= hi; j++ {
					if e2, ok2 := v.col.At(j); ok2 {
						v.selectedKeys[e2.Key] = true
					}
				}
			} else {
				v.selectedKeys = map[string]bool{ent.Key: true}
			}
			v.gridLastClickIdx = idx
			v.col.SetIndex(idx)
			v.win.Invalidate()
			return true
		}

	case host.EventMouseDoubleClick:
		if ev.Button == host.ButtonLeft {
			idx := v.gridHitIndex(st, ev.X, ev.Y, totalLen)
			if idx >= 0 {
				v.col.SetIndex(idx)
				v.gridMode = false
				clear(v.selectedKeys)
				v.loadCurrentEntry(true)
				return true
			}
		}
	}
	return false
}
