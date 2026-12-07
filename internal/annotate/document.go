package annotate

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
)

var nextItemID atomic.Uint64

func allocID() uint64 { return nextItemID.Add(1) }

// Document owns all vector/layer annotations on a single image canvas (Capture, Pin, or Editor).
type Document struct {
	Items            []*Item
	Watermark        *WatermarkSpec
	SpotlightOpacity float32     // Shared across all spotlights (0.0..1.0, default 0.70)
	SpotlightStroke  bool        // Shared outline toggle (default false)
	SpotlightStrokeW float32     // Shared outline width
	SpotlightColor   Color       // Shared outline color
	AutoTargets      []AutoMosaicTarget
	AutoMode         MosaicMode
	AutoStrength     int
	AutoFillColor    Color
	AutoSyncSame     bool

	SelectedID uint64
	Hidden     bool // H key temporarily hides annotations on a Pin

	EditMode          ReEditMode
	RectEraserReEdit  bool
	RenumberOnDelete  bool
	SerialStartZero   bool
	SerialGlobalCount bool

	undoStack []docSnapshot
	redoStack []docSnapshot
}

type docSnapshot struct {
	items     []*Item
	watermark *WatermarkSpec
	targets   []AutoMosaicTarget
	spotOp    float32
	spotStr   bool
	spotStrW  float32
	spotCol   Color
}

// NewDocument initializes a Document with exact defaults.
func NewDocument() *Document {
	return &Document{
		SpotlightOpacity: 0.70,
		SpotlightStroke:  false,
		SpotlightStrokeW: 2,
		SpotlightColor:   Color{R: 255, G: 255, B: 255, A: 255},
		AutoMode:         MosaicPixelate,
		AutoStrength:     12,
		AutoFillColor:    Color{R: 0, G: 0, B: 0, A: 255},
		AutoSyncSame:     true,
		EditMode:         ReEditEnabled,
		RenumberOnDelete: true,
	}
}

func (d *Document) cloneSnapshot() docSnapshot {
	items := make([]*Item, len(d.Items))
	for i, it := range d.Items {
		items[i] = it.Clone()
	}
	var wm *WatermarkSpec
	if d.Watermark != nil {
		cp := *d.Watermark
		wm = &cp
	}
	tgts := make([]AutoMosaicTarget, len(d.AutoTargets))
	copy(tgts, d.AutoTargets)
	return docSnapshot{
		items:     items,
		watermark: wm,
		targets:   tgts,
		spotOp:    d.SpotlightOpacity,
		spotStr:   d.SpotlightStroke,
		spotStrW:  d.SpotlightStrokeW,
		spotCol:   d.SpotlightColor,
	}
}

func (d *Document) applySnapshot(s docSnapshot) {
	d.Items = make([]*Item, len(s.items))
	for i, it := range s.items {
		d.Items[i] = it.Clone()
	}
	if s.watermark != nil {
		cp := *s.watermark
		d.Watermark = &cp
	} else {
		d.Watermark = nil
	}
	d.AutoTargets = make([]AutoMosaicTarget, len(s.targets))
	copy(d.AutoTargets, s.targets)
	d.SpotlightOpacity = s.spotOp
	d.SpotlightStroke = s.spotStr
	d.SpotlightStrokeW = s.spotStrW
	d.SpotlightColor = s.spotCol
	if d.Find(d.SelectedID) == nil {
		d.SelectedID = 0
	}
}

// SaveUndo records the current state onto the undo stack and clears redo history.
func (d *Document) SaveUndo() {
	d.undoStack = append(d.undoStack, d.cloneSnapshot())
	if len(d.undoStack) > 128 {
		d.undoStack = d.undoStack[len(d.undoStack)-128:]
	}
	d.redoStack = nil
}

// CanUndo reports whether Undo has a prior state.
func (d *Document) CanUndo() bool { return len(d.undoStack) > 0 }

// CanRedo reports whether Redo has a future state.
func (d *Document) CanRedo() bool { return len(d.redoStack) > 0 }

// Undo reverts to the previous saved snapshot (Ctrl+Z).
func (d *Document) Undo() bool {
	if len(d.undoStack) == 0 {
		return false
	}
	d.redoStack = append(d.redoStack, d.cloneSnapshot())
	last := d.undoStack[len(d.undoStack)-1]
	d.undoStack = d.undoStack[:len(d.undoStack)-1]
	d.applySnapshot(last)
	return true
}

// Redo re-applies the last undone snapshot (Ctrl+Y).
func (d *Document) Redo() bool {
	if len(d.redoStack) == 0 {
		return false
	}
	d.undoStack = append(d.undoStack, d.cloneSnapshot())
	last := d.redoStack[len(d.redoStack)-1]
	d.redoStack = d.redoStack[:len(d.redoStack)-1]
	d.applySnapshot(last)
	return true
}

// ClearAll wipes ALL annotations, auto-mosaic masks, watermarks, AND undo/redo history
// (matching standard Ctrl+Shift+Z / Eraser "全部清除" irrecoverable semantics).
func (d *Document) ClearAll() {
	d.Items = nil
	d.Watermark = nil
	for i := range d.AutoTargets {
		d.AutoTargets[i].Masked = false
	}
	d.SelectedID = 0
	d.undoStack = nil
	d.redoStack = nil
}

// ClearAllUndoable clears all annotations, watermarks, and auto-mosaic masks while
// pushing an undo snapshot first so Ctrl+Z can recover accidental clears.
func (d *Document) ClearAllUndoable() {
	if len(d.Items) == 0 && d.Watermark == nil && len(d.AutoTargets) == 0 {
		return
	}
	d.SaveUndo()
	d.Items = nil
	d.Watermark = nil
	for i := range d.AutoTargets {
		d.AutoTargets[i].Masked = false
	}
	d.SelectedID = 0
}

// TranslateAll shifts all drawn items and auto-mosaic targets by (dx, dy),
// keeping annotations anchored to underlying screen pixels when selection moves.
func (d *Document) TranslateAll(dx, dy float32) {
	if dx == 0 && dy == 0 {
		return
	}
	for _, it := range d.Items {
		it.Translate(dx, dy)
	}
	for i := range d.AutoTargets {
		d.AutoTargets[i].Rect.X += dx
		d.AutoTargets[i].Rect.Y += dy
	}
}

// Add appends a new item (assigning an ID if unset) and saves an undo point.
func (d *Document) Add(it *Item) *Item {
	d.SaveUndo()
	if it.ID == 0 {
		it.ID = allocID()
	}
	if it.Opacity <= 0 {
		it.Opacity = 1
	}
	d.Items = append(d.Items, it)
	if d.EditMode != ReEditStrictDisabled && it.IsReEditable(ReEditEnabled, d.RectEraserReEdit) {
		d.SelectedID = it.ID
	} else {
		d.SelectedID = 0
	}
	return it
}

// Find returns the item with id or nil.
func (d *Document) Find(id uint64) *Item {
	if id == 0 {
		return nil
	}
	for _, it := range d.Items {
		if it.ID == id {
			return it
		}
	}
	return nil
}

// Selected returns the currently selected item or nil.
func (d *Document) Selected() *Item { return d.Find(d.SelectedID) }

// DeleteSelected removes the currently selected item (with contiguous serial renumbering).
func (d *Document) DeleteSelected() bool {
	return d.Delete(d.SelectedID)
}

// Delete removes the item with id. If it is a Serial badge and RenumberOnDelete is enabled,
// contiguous subsequent badges of the same numbering format shift down by 1.
func (d *Document) Delete(id uint64) bool {
	idx := -1
	for i, it := range d.Items {
		if it.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false
	}
	d.SaveUndo()
	removed := d.Items[idx]
	d.Items = slices.Delete(d.Items, idx, idx+1)
	if d.SelectedID == id {
		d.SelectedID = 0
	}
	if removed.Tool == ToolSerial && d.RenumberOnDelete {
		d.renumberContiguousSerials(removed.SerialFormat, removed.SerialNumber)
	}
	return true
}

func (d *Document) renumberContiguousSerials(fmtKind SerialFormat, deletedNum int) {
	// Collect remaining serial badges of the same numbering format with number > deletedNum.
	var candidates []*Item
	for _, it := range d.Items {
		if it.Tool == ToolSerial && it.SerialFormat == fmtKind && it.SerialNumber > deletedNum {
			candidates = append(candidates, it)
		}
	}
	slices.SortFunc(candidates, func(a, b *Item) int {
		return a.SerialNumber - b.SerialNumber
	})
	expected := deletedNum + 1
	for _, it := range candidates {
		if it.SerialNumber == expected {
			it.SerialNumber--
			expected++
		} else if it.SerialNumber > expected {
			// rule: stop renumbering at the first gap.
			break
		}
	}
}

// NextSerialNumber returns the next available serial number for fmtKind on this canvas.
func (d *Document) NextSerialNumber(fmtKind SerialFormat) int {
	maxN := 0
	found := false
	for _, it := range d.Items {
		if it.Tool == ToolSerial && it.SerialFormat == fmtKind {
			if !found || it.SerialNumber > maxN {
				maxN = it.SerialNumber
				found = true
			}
		}
	}
	if !found {
		if fmtKind == SerialArabic && d.SerialStartZero {
			return 0
		}
		return 1
	}
	return maxN + 1
}

// DuplicateAltDrag copies src at offset (dx, dy), matching standard Alt+Drag rules:
// unsupported on Pencil, Watermark, Brush Mosaic, Brush Eraser; Serial copy receives max(same fmt)+1.
func (d *Document) DuplicateAltDrag(srcID uint64, dx, dy float32) *Item {
	src := d.Find(srcID)
	if src == nil || !src.IsReEditable(ReEditEnabled, d.RectEraserReEdit) {
		return nil
	}
	cp := src.Clone()
	cp.ID = allocID()
	cp.Translate(dx, dy)
	if cp.Tool == ToolSerial {
		cp.SerialNumber = d.NextSerialNumber(cp.SerialFormat)
	}
	return d.Add(cp)
}

// HitTest finds the topmost selectable item under (x, y) for activeTool and its sub-mode.
// Enforces exact rule: re-selecting requires matching tool family AND matching sub-mode
// for Highlighter (Line vs Rect), Mosaic (Rect only), and Eraser (Rect only + RectEraserReEdit).
func (d *Document) HitTest(x, y float32, activeTool ToolKind, hlMode HighlighterMode, mosRect, eraserRect bool) *Item {
	if d.EditMode == ReEditDisabled || d.EditMode == ReEditStrictDisabled {
		return nil
	}
	if d.EditMode == ReEditTextOnly && activeTool != ToolText {
		return nil
	}
	for i := len(d.Items) - 1; i >= 0; i-- {
		it := d.Items[i]
		if it.Tool != activeTool {
			continue
		}
		if !it.IsReEditable(d.EditMode, d.RectEraserReEdit) {
			continue
		}
		switch activeTool {
		case ToolHighlighter:
			if it.HighlighterMode != hlMode {
				continue
			}
		case ToolMosaic:
			if !mosRect || it.MosaicBrush {
				continue
			}
		case ToolEraser:
			if !eraserRect || it.EraserBrush {
				continue
			}
		}
		if it.Hit(x, y) {
			return it
		}
	}
	return nil
}

// ToggleAutoTarget toggles masking on target idx; when AutoSyncSame is true,
// also toggles all targets sharing the same ContentKey.
func (d *Document) ToggleAutoTarget(idx int) bool {
	if idx < 0 || idx >= len(d.AutoTargets) {
		return false
	}
	d.SaveUndo()
	newState := !d.AutoTargets[idx].Masked
	d.AutoTargets[idx].Masked = newState
	key := d.AutoTargets[idx].ContentKey
	if d.AutoSyncSame && key != "" {
		for i := range d.AutoTargets {
			if d.AutoTargets[i].ContentKey == key {
				d.AutoTargets[i].Masked = newState
			}
		}
	}
	return true
}

// BatchBoxAutoMosaic applies box-select rule on Auto-Mosaic:
// if all intersecting targets are already masked -> unmask them; otherwise mask them.
// Does NOT propagate via AutoSyncSame outside the box.
func (d *Document) BatchBoxAutoMosaic(box RectF) int {
	var hit []int
	allMasked := true
	for i, t := range d.AutoTargets {
		if rectsIntersect(box, t.Rect) {
			hit = append(hit, i)
			if !t.Masked {
				allMasked = false
			}
		}
	}
	if len(hit) == 0 {
		return 0
	}
	d.SaveUndo()
	targetState := !allMasked
	for _, i := range hit {
		d.AutoTargets[i].Masked = targetState
	}
	return len(hit)
}

// FormatSerialLabel formats n in 5 numbering formats.
func FormatSerialLabel(fmtKind SerialFormat, n int) string {
	switch fmtKind {
	case SerialRoman:
		return toRoman(n)
	case SerialLowerAlpha:
		return toAlpha(n, false)
	case SerialUpperAlpha:
		return toAlpha(n, true)
	case SerialChinese:
		return toChineseNumeral(n)
	default:
		return strconv.Itoa(n)
	}
}

func toRoman(n int) string {
	if n <= 0 {
		return "0"
	}
	vals := []int{1000, 900, 500, 400, 100, 90, 50, 40, 10, 9, 5, 4, 1}
	syms := []string{"M", "CM", "D", "CD", "C", "XC", "L", "XL", "X", "IX", "V", "IV", "I"}
	var b strings.Builder
	for i, v := range vals {
		for n >= v {
			b.WriteString(syms[i])
			n -= v
		}
	}
	return b.String()
}

func toAlpha(n int, upper bool) string {
	if n <= 0 {
		n = 1
	}
	base := byte('a')
	if upper {
		base = 'A'
	}
	var buf []byte
	for n > 0 {
		n--
		buf = append(buf, base+byte(n%26))
		n /= 26
	}
	slices.Reverse(buf)
	return string(buf)
}

func toChineseNumeral(n int) string {
	digits := []string{"零", "一", "二", "三", "四", "五", "六", "七", "八", "九"}
	if n < 0 {
		return strconv.Itoa(n)
	}
	if n < 10 {
		return digits[n]
	}
	if n < 20 {
		if n == 10 {
			return "十"
		}
		return "十" + digits[n%10]
	}
	if n < 100 {
		t, u := n/10, n%10
		if u == 0 {
			return digits[t] + "十"
		}
		return digits[t] + "十" + digits[u]
	}
	return strconv.Itoa(n)
}

// Translate shifts all geometry of an Item by (dx, dy).
func (it *Item) Translate(dx, dy float32) {
	it.Rect.X += dx
	it.Rect.Y += dy
	it.Start.X += dx
	it.Start.Y += dy
	it.End.X += dx
	it.End.Y += dy
	it.BendPt.X += dx
	it.BendPt.Y += dy
	it.ArrowTip.X += dx
	it.ArrowTip.Y += dy
	it.NotePos.X += dx
	it.NotePos.Y += dy
	it.LensCenter.X += dx
	it.LensCenter.Y += dy
	for i := range it.Points {
		it.Points[i].X += dx
		it.Points[i].Y += dy
	}
}

// Hit reports whether point (x, y) intersects this annotation item.
func (it *Item) Hit(x, y float32) bool {
	const pad = 6
	switch it.Tool {
	case ToolGeometry, ToolSpotlight, ToolMosaic, ToolEraser, ToolText:
		r := it.Rect.Normalized()
		return x >= r.X-pad && x <= r.X+r.W+pad && y >= r.Y-pad && y <= r.Y+r.H+pad
	case ToolHighlighter:
		if it.HighlighterMode == HighlighterRect {
			r := it.Rect.Normalized()
			return x >= r.X-pad && x <= r.X+r.W+pad && y >= r.Y-pad && y <= r.Y+r.H+pad
		}
		return distPointToSeg(x, y, it.Start.X, it.Start.Y, it.End.X, it.End.Y) <= max(pad, it.StrokeWidth/2+4)
	case ToolArrow:
		if it.HasBend {
			return distPointToQuadBezier(x, y, it.Start, it.BendPt, it.End) <= max(pad, it.StrokeWidth/2+5)
		}
		return distPointToSeg(x, y, it.Start.X, it.Start.Y, it.End.X, it.End.Y) <= max(pad, it.StrokeWidth/2+5)
	case ToolBrokenLine:
		if len(it.Points) < 2 {
			return false
		}
		tol := max(pad, it.StrokeWidth/2+5)
		for i := 0; i+1 < len(it.Points); i++ {
			if distPointToSeg(x, y, it.Points[i].X, it.Points[i].Y, it.Points[i+1].X, it.Points[i+1].Y) <= tol {
				return true
			}
		}
		return false
	case ToolSerial:
		r := max(12, it.SerialSize/2)
		return float32(math.Hypot(float64(x-it.Start.X), float64(y-it.Start.Y))) <= r+pad
	case ToolMagnifier:
		sr := it.Rect.Normalized()
		if x >= sr.X-pad && x <= sr.X+sr.W+pad && y >= sr.Y-pad && y <= sr.Y+sr.H+pad {
			return true
		}
		lw := sr.W * it.MagZoom
		lh := sr.H * it.MagZoom
		return x >= it.LensCenter.X-lw/2-pad && x <= it.LensCenter.X+lw/2+pad &&
			y >= it.LensCenter.Y-lh/2-pad && y <= it.LensCenter.Y+lh/2+pad
	}
	return false
}

func distPointToSeg(px, py, ax, ay, bx, by float32) float32 {
	dx, dy := bx-ax, by-ay
	l2 := dx*dx + dy*dy
	if l2 < 1e-6 {
		return float32(math.Hypot(float64(px-ax), float64(py-ay)))
	}
	t := ((px-ax)*dx + (py-ay)*dy) / l2
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	projX := ax + t*dx
	projY := ay + t*dy
	return float32(math.Hypot(float64(px-projX), float64(py-projY)))
}

func distPointToQuadBezier(px, py float32, p0, p1, p2 Pt) float32 {
	best := float32(math.MaxFloat32)
	prev := p0
	const steps = 16
	for i := 1; i <= steps; i++ {
		t := float32(i) / steps
		u := 1 - t
		cur := Pt{
			X: u*u*p0.X + 2*u*t*p1.X + t*t*p2.X,
			Y: u*u*p0.Y + 2*u*t*p1.Y + t*t*p2.Y,
		}
		d := distPointToSeg(px, py, prev.X, prev.Y, cur.X, cur.Y)
		if d < best {
			best = d
		}
		prev = cur
	}
	return best
}

func rectsIntersect(a, b RectF) bool {
	na, nb := a.Normalized(), b.Normalized()
	return na.X < nb.X+nb.W && na.X+na.W > nb.X && na.Y < nb.Y+nb.H && na.Y+na.H > nb.Y
}
