package annotate

import (
	"SnipGlyph/internal/i18n"
	"encoding/json"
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
	SpotlightOpacity float32 // Shared across all spotlights (0.0..1.0, default 0.70)
	SpotlightStroke  bool    // Shared outline toggle (default false)
	SpotlightStrokeW float32 // Shared outline width
	SpotlightColor   Color   // Shared outline color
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
	seq       uint64 // unique per snapshot: identifies an undo step (see UndoMark)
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

// Clone returns a deep copy of the Document's annotations, watermark, and auto-mosaic targets
// suitable for passing across goroutines without sharing mutable slice state.
func (d *Document) Clone() *Document {
	if d == nil {
		return nil
	}
	cp := *d
	cp.SelectedID = 0
	cp.undoStack = nil
	cp.redoStack = nil
	snap := d.cloneSnapshot()
	cp.Items = snap.items
	cp.Watermark = snap.watermark
	cp.AutoTargets = snap.targets
	return &cp
}

// MarshalPersistedJSON serializes a Document's visual layers (items, watermark, auto-mosaic targets)
// for SQLite persistence. Returns "" when the document has no visual annotations.
func (d *Document) MarshalPersistedJSON() string {
	if d == nil {
		return ""
	}
	hasMaskedAuto := false
	for _, tgt := range d.AutoTargets {
		if tgt.Masked {
			hasMaskedAuto = true
			break
		}
	}
	if len(d.Items) == 0 && d.Watermark == nil && !hasMaskedAuto {
		return ""
	}
	cp := d.Clone()
	cp.SelectedID = 0
	cp.Hidden = false
	raw, err := json.Marshal(cp)
	if err != nil {
		return ""
	}
	return string(raw)
}

// UnmarshalDocumentJSON reconstructs a persisted Document from JSON and advances the global
// item ID allocator past all restored item IDs so future annotations never collide.
func UnmarshalDocumentJSON(raw string) (*Document, error) {
	if strings.TrimSpace(raw) == "" {
		return NewDocument(), nil
	}
	doc := NewDocument()
	if err := json.Unmarshal([]byte(raw), doc); err != nil {
		return nil, err
	}
	doc.SelectedID = 0
	doc.Hidden = false
	var maxID uint64
	for _, it := range doc.Items {
		if it != nil && it.ID > maxID {
			maxID = it.ID
		}
	}
	for maxID > 0 {
		cur := nextItemID.Load()
		if cur >= maxID || nextItemID.CompareAndSwap(cur, maxID) {
			break
		}
	}
	return doc, nil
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
		seq:       nextSnapSeq.Add(1),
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
		drop := len(d.undoStack) - 128
		copy(d.undoStack, d.undoStack[drop:])
		clear(d.undoStack[128:])
		d.undoStack = d.undoStack[:128]
	}
	d.redoStack = nil
}

// CanUndo reports whether Undo has a prior state.
func (d *Document) CanUndo() bool { return len(d.undoStack) > 0 }
func (d *Document) UndoLen() int  { return len(d.undoStack) }

// nextSnapSeq numbers undo snapshots across all documents.
var nextSnapSeq atomic.Uint64

// UndoMark identifies the newest undo step, 0 when there is none. Unlike UndoLen, which
// stops growing at the history cap, it changes with every step, so a caller keeping its own
// steps alongside the document's (an image crop) can tell whether they still line up.
func (d *Document) UndoMark() uint64 {
	if len(d.undoStack) == 0 {
		return 0
	}
	return d.undoStack[len(d.undoStack)-1].seq
}

// RedoMark identifies the newest redo step, 0 when there is none.
func (d *Document) RedoMark() uint64 {
	if len(d.redoStack) == 0 {
		return 0
	}
	return d.redoStack[len(d.redoStack)-1].seq
}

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

// DiscardLastUndo restores the most recent undo snapshot WITHOUT pushing the aborted draft onto redoStack.
func (d *Document) DiscardLastUndo() bool {
	if len(d.undoStack) == 0 {
		return false
	}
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
	return d.add(it)
}

// AddAll appends items as one undo step.
func (d *Document) AddAll(items []*Item) {
	if len(items) == 0 {
		return
	}
	d.SaveUndo()
	for _, it := range items {
		d.add(it)
	}
}

func (d *Document) add(it *Item) *Item {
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
		stillPresent := false
		for _, it := range d.Items {
			if it.Tool == ToolSerial && it.SerialFormat == removed.SerialFormat && it.SerialNumber == removed.SerialNumber {
				stillPresent = true
				break
			}
		}
		if !stillPresent {
			d.renumberContiguousSerials(removed.SerialFormat, removed.SerialNumber)
		}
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
	if d.EditMode == ReEditTextOnly && activeTool != ToolText && activeTool != ToolNone {
		return nil
	}
	for i := len(d.Items) - 1; i >= 0; i-- {
		it := d.Items[i]
		if activeTool != ToolNone && it.Tool != activeTool {
			continue
		}
		if !it.IsReEditable(d.EditMode, d.RectEraserReEdit) {
			continue
		}
		if activeTool != ToolNone {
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
		tol := max(pad, it.StrokeWidth/2+4)
		if len(it.Points) >= 2 {
			for i := 0; i+1 < len(it.Points); i++ {
				if distPointToSeg(x, y, it.Points[i].X, it.Points[i].Y, it.Points[i+1].X, it.Points[i+1].Y) <= tol {
					return true
				}
			}
			return false
		}
		return distPointToSeg(x, y, it.Start.X, it.Start.Y, it.End.X, it.End.Y) <= tol
	case ToolArrow:
		if it.HasBend {
			return distPointToQuadBezier(x, y, it.Start, it.BendPt, it.End) <= max(pad, it.StrokeWidth/2+5)
		}
		return distPointToSeg(x, y, it.Start.X, it.Start.Y, it.End.X, it.End.Y) <= max(pad, it.StrokeWidth/2+5)
	case ToolBrokenLine, ToolAngle:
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

// HitTestText finds the topmost re-editable ToolText item under (x, y) regardless of activeTool,
// allowing double-click to re-open inline text editing from any stage or tool.
func (d *Document) HitTestText(x, y float32) *Item {
	if d.EditMode == ReEditDisabled || d.EditMode == ReEditStrictDisabled {
		return nil
	}
	for i := len(d.Items) - 1; i >= 0; i-- {
		it := d.Items[i]
		if it.Tool != ToolText || !it.IsReEditable(d.EditMode, d.RectEraserReEdit) {
			continue
		}
		if it.Hit(x, y) {
			return it
		}
	}
	return nil
}

var asciiAdvanceLUT = func() [128]float32 {
	var t [128]float32
	for i := 0; i < 128; i++ {
		r := rune(i)
		switch {
		case r == '	':
			t[i] = 1.60
		case r == ' ':
			t[i] = 0.31
		case strings.ContainsRune("ilIjtfr1.,:;'!|()[]{}", r):
			t[i] = 0.34
		case strings.ContainsRune("WM@%&QGOD", r):
			t[i] = 0.76
		case (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'):
			t[i] = 0.62
		default:
			t[i] = 0.56
		}
	}
	return t
}()

// RuneAdvanceWidth estimates the horizontal glyph advance in Microsoft YaHei UI / Segoe UI
// so CJK full-em characters, narrow punctuation, and proportional ASCII align with rendered SVG/DirectWrite glyphs.
func RuneAdvanceWidth(r rune, fontSize float32, bold bool) float32 {
	var factor float32
	if r >= 0 && r < 128 {
		factor = asciiAdvanceLUT[r]
	} else if r >= 0x1100 {
		factor = 1.02
	} else {
		factor = 0.56
	}
	if bold {
		factor *= 1.045
	}
	return fontSize * factor
}

var customMeasureLineWidth func(line, fontName string, fontSize float32, bold, italic bool) (float32, bool)

// TextPaddingAndLineHeight returns the unified horizontal/vertical padding and line height
// shared by MeasureTextBounds, renderSVGTextBox, and DrawInlineTextEditorOverlay.
func TextPaddingAndLineHeight(fontSize float32, hasBg bool, bgPad float32) (padX, padY, lineH float32) {
	if fontSize < 8 {
		fontSize = 8
	}
	lineH = fontSize * 1.28
	if hasBg {
		p := bgPad
		if p <= 0 {
			p = 6
		}
		return max(6, p), max(4, p*0.75), lineH
	}
	return 2, 1, lineH
}

// MeasureLineWidth computes the visual advance width of a single line of text
// using Windows DirectWrite glyph metrics when available (falling back to the tuned LUT).
func MeasureLineWidth(line string, fontSize float32, bold bool) float32 {
	if line == "" {
		return 0
	}
	if customMeasureLineWidth != nil {
		if w, ok := customMeasureLineWidth(line, "Microsoft YaHei UI", fontSize, bold, false); ok {
			return w
		}
	}
	var w float32
	for _, r := range line {
		w += RuneAdvanceWidth(r, fontSize, bold)
	}
	return w
}

// MeasureTextBounds computes snug bounding (width, height) in base image pixels for a ToolText item,
// matching renderSVGTextBox padding & DirectWrite metrics so the box hugs typed characters tightly.
func MeasureTextBounds(text string, fontSize float32, bold, hasBg bool, bgPad float32) (w, h float32) {
	if fontSize < 8 {
		fontSize = 8
	}
	padX, padY, lineH := TextPaddingAndLineHeight(fontSize, hasBg, bgPad)
	if text == "" {
		// Compact placeholder ("输入文字") before first character is entered.
		phW := MeasureLineWidth(i18n.Tr("输入文字"), fontSize*0.88, false)
		if phW <= 0 {
			phW = fontSize * 3.6
		}
		return phW + padX*2 + 2, lineH + padY*2 + 1
	}
	lines := strings.Split(text, "\n")
	var maxW float32
	for _, ln := range lines {
		if lw := MeasureLineWidth(ln, fontSize, bold); lw > maxW {
			maxW = lw
		}
	}
	if maxW < fontSize*0.45 {
		maxW = fontSize * 0.45
	}
	w = maxW + padX*2 + 2
	h = float32(len(lines))*lineH + padY*2 + 1
	return w, h
}

// SyncTextItemBounds updates it.Rect.W and it.Rect.H snugly from its current Text & typography.
func SyncTextItemBounds(it *Item) {
	if it == nil || it.Tool != ToolText {
		return
	}
	w, h := MeasureTextBounds(it.Text, it.FontSize, it.Bold, it.TextBg, it.TextBgPad)
	it.Rect.W = w
	it.Rect.H = h
}

// GizmoPart identifies which part of an annotation's selection rectangle was hit.
type GizmoPart uint8

const (
	GizmoNone GizmoPart = iota
	GizmoNW
	GizmoNE
	GizmoSE
	GizmoSW
	GizmoBorder
	GizmoInside
	GizmoDelete
)

// IsCorner reports whether g is one of the 4 corner anchor dots.
func (g GizmoPart) IsCorner() bool {
	return g == GizmoNW || g == GizmoNE || g == GizmoSE || g == GizmoSW
}

// ItemGizmoBounds computes the snug base-image bounding rectangle for an Item's selection gizmo.
func ItemGizmoBounds(it *Item) RectF {
	if it == nil {
		return RectF{}
	}
	switch it.Tool {
	case ToolText:
		r := it.Rect.Normalized()
		w, h := MeasureTextBounds(it.Text, it.FontSize, it.Bold, it.TextBg, it.TextBgPad)
		return RectF{X: r.X, Y: r.Y, W: w, H: h}
	case ToolArrow:
		x0, x1 := min(it.Start.X, it.End.X), max(it.Start.X, it.End.X)
		y0, y1 := min(it.Start.Y, it.End.Y), max(it.Start.Y, it.End.Y)
		if it.HasBend {
			x0, x1 = min(x0, it.BendPt.X), max(x1, it.BendPt.X)
			y0, y1 = min(y0, it.BendPt.Y), max(y1, it.BendPt.Y)
		}
		return RectF{X: x0, Y: y0, W: max(6, x1-x0), H: max(6, y1-y0)}
	case ToolPencil, ToolBrokenLine, ToolHighlighter, ToolAngle:
		if it.Tool == ToolHighlighter && it.HighlighterMode == HighlighterRect {
			return it.Rect.Normalized()
		}
		if len(it.Points) == 0 {
			return it.Rect.Normalized()
		}
		minX, maxX := it.Points[0].X, it.Points[0].X
		minY, maxY := it.Points[0].Y, it.Points[0].Y
		for _, p := range it.Points[1:] {
			minX, maxX = min(minX, p.X), max(maxX, p.X)
			minY, maxY = min(minY, p.Y), max(maxY, p.Y)
		}
		return RectF{X: minX, Y: minY, W: max(6, maxX-minX), H: max(6, maxY-minY)}

	case ToolSerial:
		sz := max(24, it.SerialSize)
		return RectF{X: it.Start.X - sz*0.5, Y: it.Start.Y - sz*0.5, W: sz, H: sz}
	default:
		return it.Rect.Normalized()
	}
}

// HitTestGizmo tests (x, y) against the 4 corner anchor dots first, then the 4 border edges, then interior.
func HitTestGizmo(box RectF, x, y, cornerTol, borderTol float32) GizmoPart {
	b := box.Normalized()
	if b.W <= 0 || b.H <= 0 {
		return GizmoNone
	}
	corners := [4]struct {
		part   GizmoPart
		cx, cy float32
	}{
		{GizmoNW, b.X, b.Y},
		{GizmoNE, b.X + b.W, b.Y},
		{GizmoSE, b.X + b.W, b.Y + b.H},
		{GizmoSW, b.X, b.Y + b.H},
	}
	bestPart := GizmoNone
	bestDist := cornerTol
	for _, c := range corners {
		d := float32(math.Hypot(float64(x-c.cx), float64(y-c.cy)))
		if d <= bestDist {
			bestDist = d
			bestPart = c.part
		}
	}
	if bestPart != GizmoNone {
		return bestPart
	}
	inOuter := x >= b.X-borderTol && x <= b.X+b.W+borderTol && y >= b.Y-borderTol && y <= b.Y+b.H+borderTol
	if !inOuter {
		return GizmoNone
	}
	inInner := b.W > borderTol*2.2 && b.H > borderTol*2.2 &&
		x > b.X+borderTol && x < b.X+b.W-borderTol && y > b.Y+borderTol && y < b.Y+b.H-borderTol
	if !inInner {
		return GizmoBorder
	}
	return GizmoInside
}

// ScaleItemFromCorner resizes or proportionally scales dst from orig by dragging one of the 4 corner dots,
// keeping the opposite corner anchored cleanly.
func ScaleItemFromCorner(orig, dst *Item, corner GizmoPart, origBox RectF, curPt Pt) {
	if orig == nil || dst == nil || !corner.IsCorner() {
		return
	}
	ob := origBox.Normalized()
	var ax, ay float32 // opposite anchored corner
	switch corner {
	case GizmoNW:
		ax, ay = ob.X+ob.W, ob.Y+ob.H
	case GizmoNE:
		ax, ay = ob.X, ob.Y+ob.H
	case GizmoSE:
		ax, ay = ob.X, ob.Y
	case GizmoSW:
		ax, ay = ob.X+ob.W, ob.Y
	}

	switch orig.Tool {
	case ToolText:
		origDiag := float32(math.Hypot(float64(max(8, ob.W)), float64(max(8, ob.H))))
		curDiag := float32(math.Hypot(float64(max(8, float32(math.Abs(float64(curPt.X-ax))))), float64(max(8, float32(math.Abs(float64(curPt.Y-ay)))))))
		ratio := curDiag / max(1, origDiag)
		newFS := max(10, min(120, orig.FontSize*ratio))
		dst.FontSize = newFS
		nw, nh := MeasureTextBounds(dst.Text, newFS, dst.Bold, dst.TextBg, dst.TextBgPad)
		switch corner {
		case GizmoNW:
			dst.Rect = RectF{X: ax - nw, Y: ay - nh, W: nw, H: nh}
		case GizmoNE:
			dst.Rect = RectF{X: ax, Y: ay - nh, W: nw, H: nh}
		case GizmoSE:
			dst.Rect = RectF{X: ax, Y: ay, W: nw, H: nh}
		case GizmoSW:
			dst.Rect = RectF{X: ax - nw, Y: ay, W: nw, H: nh}
		}

	case ToolSerial:
		origDiag := float32(math.Hypot(float64(max(12, ob.W)), float64(max(12, ob.H))))
		curDiag := float32(math.Hypot(float64(curPt.X-ax), float64(curPt.Y-ay)))
		dst.SerialSize = max(16, min(120, orig.SerialSize*(curDiag/max(1, origDiag))))

	case ToolArrow:
		nx0, nx1 := min(ax, curPt.X), max(ax, curPt.X)
		ny0, ny1 := min(ay, curPt.Y), max(ay, curPt.Y)
		nw, nh := max(4, nx1-nx0), max(4, ny1-ny0)
		mapPt := func(p Pt) Pt {
			fx, fy := float32(0.5), float32(0.5)
			if ob.W > 1 {
				fx = (p.X - ob.X) / ob.W
			}
			if ob.H > 1 {
				fy = (p.Y - ob.Y) / ob.H
			}
			return Pt{X: nx0 + fx*nw, Y: ny0 + fy*nh}
		}
		dst.Start = mapPt(orig.Start)
		dst.End = mapPt(orig.End)
		if orig.HasBend {
			dst.BendPt = mapPt(orig.BendPt)
		}

	case ToolBrokenLine:
		nx0, nx1 := min(ax, curPt.X), max(ax, curPt.X)
		ny0, ny1 := min(ay, curPt.Y), max(ay, curPt.Y)
		nw, nh := max(4, nx1-nx0), max(4, ny1-ny0)
		if len(dst.Points) == len(orig.Points) {
			for i, p := range orig.Points {
				fx, fy := float32(0.5), float32(0.5)
				if ob.W > 1 {
					fx = (p.X - ob.X) / ob.W
				}
				if ob.H > 1 {
					fy = (p.Y - ob.Y) / ob.H
				}
				dst.Points[i] = Pt{X: nx0 + fx*nw, Y: ny0 + fy*nh}
			}
		}

	case ToolHighlighter:
		nx0, nx1 := min(ax, curPt.X), max(ax, curPt.X)
		ny0, ny1 := min(ay, curPt.Y), max(ay, curPt.Y)
		nw, nh := max(4, nx1-nx0), max(4, ny1-ny0)
		if orig.HighlighterMode == HighlighterRect {
			dst.Rect = RectF{X: nx0, Y: ny0, W: nw, H: nh}
			return
		}
		if len(orig.Points) > 0 {
			dst.Points = make([]Pt, len(orig.Points))
			for i, p := range orig.Points {
				var fx, fy float32
				if ob.W > 1 {
					fx = (p.X - ob.X) / ob.W
				}
				if ob.H > 1 {
					fy = (p.Y - ob.Y) / ob.H
				}
				dst.Points[i] = Pt{X: nx0 + fx*nw, Y: ny0 + fy*nh}
			}
			dst.Start = dst.Points[0]
			dst.End = dst.Points[len(dst.Points)-1]
		} else {
			scalePt := func(p Pt) Pt {
				var fx, fy float32
				if ob.W > 1 {
					fx = (p.X - ob.X) / ob.W
				}
				if ob.H > 1 {
					fy = (p.Y - ob.Y) / ob.H
				}
				return Pt{X: nx0 + fx*nw, Y: ny0 + fy*nh}
			}
			dst.Start = scalePt(orig.Start)
			dst.End = scalePt(orig.End)
		}

	default:
		nx0, nx1 := min(ax, curPt.X), max(ax, curPt.X)
		ny0, ny1 := min(ay, curPt.Y), max(ay, curPt.Y)
		dst.Rect = RectF{X: nx0, Y: ny0, W: max(4, nx1-nx0), H: max(4, ny1-ny0)}
		if dst.Tool == ToolMagnifier {
			origR := orig.Rect.Normalized()
			dx := orig.LensCenter.X - (origR.X + origR.W*0.5)
			dy := orig.LensCenter.Y - (origR.Y + origR.H*0.5)
			sx, sy := float32(1.0), float32(1.0)
			if origR.W > 1 {
				sx = dst.Rect.W / origR.W
			}
			if origR.H > 1 {
				sy = dst.Rect.H / origR.H
			}
			dst.LensCenter = Pt{
				X: dst.Rect.X + dst.Rect.W*0.5 + dx*sx,
				Y: dst.Rect.Y + dst.Rect.H*0.5 + dy*sy,
			}
		}
	}
}
