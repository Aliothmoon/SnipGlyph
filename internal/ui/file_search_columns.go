//go:build windows

package ui

import (
	"math"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
)

// Result columns: name, path, size, date. The path column takes the width the others
// leave. Dragging a header divider moves only that divider, the columns on either side
// trading width; double-clicking it fits the columns beside it to what the rows show.
const (
	fsColLead   = 8  // before the name column
	fsColGapNP  = 8  // between name and path
	fsColGap    = 4  // between path and size, size and date
	fsColTrail  = 10 // after the date: mirrors the lead so right-aligned dates clear the selected row's border
	fsColDefSz  = 74
	fsColDefMt  = 106
	fsColMinNm  = 80
	fsColMinPt  = 60
	fsColMinSz  = 40
	fsColMinMt  = 60
	fsColMaxSz  = 240 // the size and date columns
	fsColDivHit = 4   // half-width of a divider's grab zone
)

type fsColWidths struct{ name, path, size, mtime float32 }

// fsColumnWidths lays the columns out across total DIPs with the widths c.
func fsColumnWidths(total float32, c config.FileSearchColumns) fsColWidths {
	size, mtime := float32(fsColDefSz), float32(fsColDefMt)
	if c.Size > 0 {
		size = clampF(c.Size, fsColMinSz, fsColMaxSz)
	}
	if c.Mtime > 0 {
		mtime = clampF(c.Mtime, fsColMinMt, fsColMaxSz)
	}
	avail := total - fsColLead - fsColGapNP - 2*fsColGap - fsColTrail
	name := max(fsColMinNm, c.Name)
	if c.Name <= 0 {
		// 44% of what the default size and date widths leave, so dragging those does not move it.
		name = max(140, min(280, max(160, avail-fsColDefSz-fsColDefMt)*0.44))
	}
	// Narrow: the name gives way so the path keeps its minimum.
	if room := avail - size - mtime - fsColMinPt; name > room {
		name = max(fsColMinNm, room)
	}
	// Narrower still: the size and date give way too, so the date stays inside the row.
	if over := name + size + mtime + fsColMinPt - avail; over > 0 {
		size, mtime = fsShrinkSizeDate(size, mtime, over)
	}
	return fsColWidths{name: name, path: max(fsColMinPt, avail-name-size-mtime), size: size, mtime: mtime}
}

// fsShrinkSizeDate takes up to over DIPs off the size and date columns, in proportion to
// how far each is above its minimum, and never below it.
func fsShrinkSizeDate(size, mtime, over float32) (float32, float32) {
	slackSz, slackMt := size-fsColMinSz, mtime-fsColMinMt
	slack := slackSz + slackMt
	if over <= 0 || slack <= 0 {
		return size, mtime
	}
	cut := min(over, slack)
	cutSz := min(slackSz, float32(math.Ceil(float64(cut*slackSz/slack))))
	cutMt := min(slackMt, cut-cutSz)
	return size - cutSz, mtime - cutMt
}

// fsDragDivider returns c after divider div of the layout from moved dx DIPs.
func fsDragDivider(from fsColWidths, div int, dx float32, c config.FileSearchColumns) config.FileSearchColumns {
	dx = float32(math.Round(float64(dx)))
	switch div {
	case 1: // name | path
		c.Name = clampF(from.name+dx, fsColMinNm, max(fsColMinNm, from.name+from.path-fsColMinPt))
	case 2: // path | size
		c.Size = clampF(from.size-dx, fsColMinSz, max(fsColMinSz, min(fsColMaxSz, from.size+from.path-fsColMinPt)))
	case 3: // size | date
		sum := from.size + from.mtime
		c.Size = clampF(from.size+dx, max(fsColMinSz, sum-fsColMaxSz), min(fsColMaxSz, sum-fsColMinMt))
		c.Mtime = sum - c.Size
	}
	return c
}

func (w *FileSearchWindow) columnLayout(r gfx.Rect) (nameR, pathR, sizeR, mtimeR gfx.Rect) {
	cw := fsColumnWidths(r.W, w.cols)
	nameR = gfx.Rect{X: r.X + fsColLead, Y: r.Y, W: cw.name, H: r.H}
	pathR = gfx.Rect{X: nameR.Right() + fsColGapNP, Y: r.Y, W: cw.path, H: r.H}
	sizeR = gfx.Rect{X: pathR.Right() + fsColGap, Y: r.Y, W: cw.size, H: r.H}
	mtimeR = gfx.Rect{X: sizeR.Right() + fsColGap, Y: r.Y, W: cw.mtime, H: r.H}
	return
}

// columnDividers are the x of the header dividers name|path, path|size and size|date.
func (w *FileSearchWindow) columnDividers() [3]float32 {
	return [3]float32{
		w.colNameR.Right() + fsColGapNP*0.5,
		w.colPathR.Right() + fsColGap*0.5,
		w.colSizeR.Right() + fsColGap*0.5,
	}
}

// hitColumnDivider returns the header divider at (x, y), 1..3, or 0.
func (w *FileSearchWindow) hitColumnDivider(x, y float32) int {
	if w.colHdrRect.Empty() || !w.colHdrRect.Contains(w.colHdrRect.X, y) {
		return 0
	}
	hit, best := 0, float32(fsColDivHit)
	for i, dx := range w.columnDividers() {
		if d := float32(math.Abs(float64(x - dx))); d <= best {
			hit, best = i+1, d
		}
	}
	return hit
}

// loadColumns takes the stored column widths, unless a divider is being dragged.
func (w *FileSearchWindow) loadColumns() {
	if w.opts.Columns != nil && w.dragDiv == 0 {
		w.cols = w.opts.Columns()
	}
}

func (w *FileSearchWindow) beginColumnDrag(div int, x float32) {
	w.dragDiv = div
	w.hoverDiv = div
	w.dragDivX = x
	w.dragDivFrom = fsColumnWidths(w.colHdrRect.W, w.cols)
	w.dragDivCols = w.cols
	w.win.SetCapture()
	w.win.SetCursor(host.CursorSizeWE)
	w.win.Invalidate()
}

func (w *FileSearchWindow) dragColumn(x float32) {
	if c := fsDragDivider(w.dragDivFrom, w.dragDiv, x-w.dragDivX, w.cols); c != w.cols {
		w.cols = c
		w.win.Invalidate()
	}
	w.win.SetCursor(host.CursorSizeWE)
}

// endColumnDrag lets go of the divider and stores the widths if the drag changed them.
func (w *FileSearchWindow) endColumnDrag() {
	if w.dragDiv == 0 {
		return
	}
	w.dragDiv = 0
	w.win.ReleaseCapture()
	if w.cols != w.dragDivCols {
		w.storeColumns()
	}
	w.win.Invalidate()
}

func (w *FileSearchWindow) storeColumns() {
	if w.opts.OnColumnsChange != nil {
		w.opts.OnColumnsChange(w.cols)
	}
}

// fitColumns fits the columns beside divider div to their header and the rows in view:
// the name for name|path, the size for path|size, size and date for size|date. With no
// rows loaded in view it leaves them alone.
func (w *FileSearchWindow) fitColumns(div int) {
	if w.win == nil || w.win.Surface() == nil || w.rowCount() == 0 {
		return
	}
	dev := w.win.Surface().Device()
	th := theme.Current()
	off := w.scroller.Offset()
	first := max(0, int(off/fsRowH))
	last := min(w.rowCount()-1, int((off+w.listRect.H)/fsRowH))
	measure := func(s string, st gfx.TextStyle) float32 {
		if s == "" {
			return 0
		}
		tw, _ := dev.MeasureText(s, st, 4096, 64)
		return float32(math.Ceil(float64(tw)))
	}
	// widest is the widest of the label, with a sort arrow, and cell(i) over the rows in view;
	// lead is where cell text starts in the column.
	widest := func(label string, lead float32, cell func(i, j int, pg *fsPage) (string, gfx.TextStyle)) (float32, bool) {
		wd := measure(label+" ↓", gfx.TextStyle{Family: th.FontSans, Size: 11.5, Weight: 500})
		seen := false
		for i := first; i <= last; i++ {
			if pg, j := w.pageOf(i); pg != nil {
				seen = true
				s, st := cell(i, j, pg)
				wd = max(wd, lead+measure(s, st))
			}
		}
		return wd + 4, seen
	}
	sizeFit, ok := widest(i18n.Tr("大小"), 0, func(_, j int, pg *fsPage) (string, gfx.TextStyle) {
		return pg.disp[j].sizeStr, gfx.TextStyle{Family: th.FontSans, Size: 11.5, Tabular: true}
	})
	if !ok {
		return
	}
	from := fsColumnWidths(w.colHdrRect.W, w.cols)
	c := w.cols
	switch div {
	case 1:
		// Names start after the 20 DIP icon, at 30; the selected one is bold.
		nameFit, _ := widest(i18n.Tr("名称"), 30, func(i, j int, pg *fsPage) (string, gfx.TextStyle) {
			wt := uint32(400)
			if i == w.selected {
				wt = 600
			}
			return pg.items[j].Title, gfx.TextStyle{Family: th.FontSans, Size: 12.5, Weight: wt}
		})
		c.Name = clampF(nameFit, fsColMinNm, max(fsColMinNm, from.name+from.path-fsColMinPt))
	case 2:
		c.Size = clampF(sizeFit, fsColMinSz, max(fsColMinSz, min(fsColMaxSz, from.size+from.path-fsColMinPt)))
	case 3:
		mtimeFit, _ := widest(i18n.Tr("修改时间"), 0, func(_, j int, pg *fsPage) (string, gfx.TextStyle) {
			return pg.disp[j].mtimeStr, gfx.TextStyle{Family: th.FontSans, Size: 11, Tabular: true}
		})
		// Both come out of the path, which keeps its minimum, as when dragging.
		size := clampF(sizeFit, fsColMinSz, fsColMaxSz)
		mtime := clampF(mtimeFit, fsColMinMt, fsColMaxSz)
		size, mtime = fsShrinkSizeDate(size, mtime, size+mtime-(from.size+from.mtime+from.path-fsColMinPt))
		c.Size, c.Mtime = size, mtime
	}
	if c != w.cols {
		w.cols = c
		w.storeColumns()
	}
	w.win.Invalidate()
}

// drawColumnDividers shows the header dividers while the pointer is on the header, the one
// under it or being dragged in the accent color.
func (w *FileSearchWindow) drawColumnDividers(c *gfx.Canvas, pal *theme.Palette, r gfx.Rect) {
	if w.hoverCol == 0 && w.hoverDiv == 0 && w.dragDiv == 0 {
		return
	}
	active := w.dragDiv
	if active == 0 {
		active = w.hoverDiv
	}
	for i, x := range w.columnDividers() {
		if i+1 == active {
			c.FillRoundedRect(gfx.Rect{X: x - 1, Y: r.Y + 5, W: 2, H: r.H - 10}, 1, pal.Accent)
		} else {
			c.FillRect(gfx.Rect{X: x - 0.5, Y: r.Y + 8, W: 1, H: r.H - 16}, pal.Stroke)
		}
	}
}
