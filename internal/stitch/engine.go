package stitch

import (
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/imgio"
	"SnipGlyph/internal/simd"
)

// LayoutMode selects vertical strip, horizontal strip, or freeform canvas collage.
type LayoutMode int

const (
	LayoutVertical LayoutMode = iota
	LayoutHorizontal
	LayoutFree
)

func (m LayoutMode) String() string {
	switch m {
	case LayoutHorizontal:
		return "horizontal"
	case LayoutFree:
		return "free"
	default:
		return "vertical"
	}
}

// AlignMode aligns items across the cross-axis in vertical/horizontal modes.
type AlignMode int

const (
	AlignStart AlignMode = iota // Left (vertical) or Top (horizontal)
	AlignCenter
	AlignEnd // Right (vertical) or Bottom (horizontal)
)

// FreeAlignKind aligns multiple selected items in LayoutFree.
type FreeAlignKind int

const (
	FreeAlignLeft FreeAlignKind = iota
	FreeAlignCenterH
	FreeAlignRight
	FreeAlignTop
	FreeAlignCenterV
	FreeAlignBottom
)

// BackgroundMode defines canvas background filling behavior.
type BackgroundMode int

const (
	BgTransparent BackgroundMode = iota
	BgAutoEdge                   // Sample dominant perimeter color across items
	BgWhite
	BgBlack
	BgCustom
)

// Export size limits matching standard.
const (
	SaveOnlyThresholdPx = 29000
	MaxJPGDimensionPx   = 65000
)

var (
	ErrEmptyDocument = errors.New("stitch: no images to stitch")
	ErrTooLargeCopy  = errors.New("stitch: canvas exceeds 29,000 px (save-only mode)")
)

// Margin represents uniform or 4-side independent outer canvas padding in pixels.
type Margin struct {
	Uniform bool `json:"uniform"`
	Top     int  `json:"top"`
	Right   int  `json:"right"`
	Bottom  int  `json:"bottom"`
	Left    int  `json:"left"`
}

// Effective returns the resolved (top, right, bottom, left) padding values.
func (m Margin) Effective() (top, right, bottom, left int) {
	if m.Uniform {
		v := max(0, m.Top)
		return v, v, v, v
	}
	return max(0, m.Top), max(0, m.Right), max(0, m.Bottom), max(0, m.Left)
}

// Item represents a single image placed in the stitching document.
type Item struct {
	ID         int64        `json:"id"`
	Rev        uint64       `json:"rev,omitempty"`
	Label      string       `json:"label"`
	SourcePath string       `json:"source_path,omitempty"`
	Image      *image.NRGBA `json:"-"`
	// Freeform geometry (also populated as computed layout rects in Vertical/Horizontal modes).
	X        float64 `json:"x"`
	Y        float64 `json:"y"`
	Width    float64 `json:"width"`
	Height   float64 `json:"height"`
	Selected bool    `json:"-"`
}

// GapHandle locates a draggable/editable gap between consecutive items in Vertical/Horizontal modes.
type GapHandle struct {
	Index int // Gap between Items[Index] and Items[Index+1]
	Rect  image.Rectangle
	Size  int
}

// SnapGuide is a temporary visual alignment line rendered while dragging in LayoutFree.
type SnapGuide struct {
	Vertical bool
	Pos      float64 // X (if Vertical) or Y (if horizontal) in canvas pixel coordinates
	Start    float64
	End      float64
}

// ExportCapabilities reports which export actions are legally allowed for the current canvas.
type ExportCapabilities struct {
	Width       int
	Height      int
	HasAlpha    bool
	CanCopyEdit bool // False when max(W,H) > 29,000 px
	CanJPG      bool // True only when !HasAlpha && max(W,H) <= 65,000 px
}

type docSnapshot struct {
	Layout      LayoutMode
	Align       AlignMode
	FixedWidth  int
	FixedHeight int
	LockAspect  bool
	UniformGap  int
	PerGaps     []int
	Margin      Margin
	BgMode      BackgroundMode
	BgColor     color.NRGBA
	Items       []itemSnap
}

type itemSnap struct {
	ID         int64
	Rev        uint64
	Label      string
	SourcePath string
	Image      *image.NRGBA
	X, Y       float64
	W, H       float64
}

// Document holds all state, layout math, smart snapping, rendering, undo/redo, and crash recovery
// for the SnipGlyph Stitching Workbench.
type Document struct {
	mu     sync.Mutex
	saveMu sync.Mutex // one recovery save at a time; taken before mu

	nextID  int64
	nextRev uint64
	Items   []*Item

	Layout      LayoutMode
	Align       AlignMode
	FixedWidth  int  // 0 = auto
	FixedHeight int  // 0 = auto
	LockAspect  bool // Default true
	UniformGap  int
	PerGaps     []int // Optional per-gap overrides; <0 means use UniformGap
	Margin      Margin
	BgMode      BackgroundMode
	BgColor     color.NRGBA

	CloseAfterExport bool
	Dirty            bool

	// Computed layout metadata from last Relayout()
	CanvasW    int
	CanvasH    int
	GapHandles []GapHandle

	cachedAutoBg color.NRGBA
	autoBgValid  bool

	undoStack []docSnapshot
	redoStack []docSnapshot
}

// NewDocument initializes an empty stitching document with defaults.
func NewDocument() *Document {
	return &Document{
		Layout:     LayoutVertical,
		Align:      AlignCenter,
		LockAspect: true,
		UniformGap: 0,
		Margin:     Margin{Uniform: true},
		BgMode:     BgAutoEdge,
		BgColor:    color.NRGBA{255, 255, 255, 255},
	}
}

func (d *Document) captureSnapshotLocked() docSnapshot {
	sn := docSnapshot{
		Layout:      d.Layout,
		Align:       d.Align,
		FixedWidth:  d.FixedWidth,
		FixedHeight: d.FixedHeight,
		LockAspect:  d.LockAspect,
		UniformGap:  d.UniformGap,
		PerGaps:     append([]int(nil), d.PerGaps...),
		Margin:      d.Margin,
		BgMode:      d.BgMode,
		BgColor:     d.BgColor,
		Items:       make([]itemSnap, len(d.Items)),
	}
	for i, it := range d.Items {
		sn.Items[i] = itemSnap{
			ID:         it.ID,
			Rev:        it.Rev,
			Label:      it.Label,
			SourcePath: it.SourcePath,
			Image:      it.Image,
			X:          it.X,
			Y:          it.Y,
			W:          it.Width,
			H:          it.Height,
		}
	}
	return sn
}

func (d *Document) restoreSnapshotLocked(sn docSnapshot) {
	d.Layout = sn.Layout
	d.Align = sn.Align
	d.FixedWidth = sn.FixedWidth
	d.FixedHeight = sn.FixedHeight
	d.LockAspect = sn.LockAspect
	d.UniformGap = sn.UniformGap
	d.PerGaps = append([]int(nil), sn.PerGaps...)
	d.Margin = sn.Margin
	d.BgMode = sn.BgMode
	d.BgColor = sn.BgColor
	d.Items = make([]*Item, len(sn.Items))
	for i, s := range sn.Items {
		rev := s.Rev
		if rev == 0 {
			d.nextRev++
			rev = d.nextRev
		}
		d.Items[i] = &Item{
			ID:         s.ID,
			Rev:        rev,
			Label:      s.Label,
			SourcePath: s.SourcePath,
			Image:      s.Image,
			X:          s.X,
			Y:          s.Y,
			Width:      s.W,
			Height:     s.H,
		}
	}
	d.relayoutLocked()
}

func (d *Document) pushUndoLocked() {
	const maxUndo = 40
	d.undoStack = append(d.undoStack, d.captureSnapshotLocked())
	if len(d.undoStack) > maxUndo {
		drop := len(d.undoStack) - maxUndo
		copy(d.undoStack, d.undoStack[drop:])
		clear(d.undoStack[maxUndo:])
		d.undoStack = d.undoStack[:maxUndo]
	}
	d.redoStack = nil
	d.Dirty = true
}

// Undo reverts the previous editing operation.
func (d *Document) Undo() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.undoStack) == 0 {
		return false
	}
	d.redoStack = append(d.redoStack, d.captureSnapshotLocked())
	last := d.undoStack[len(d.undoStack)-1]
	d.undoStack = d.undoStack[:len(d.undoStack)-1]
	d.restoreSnapshotLocked(last)
	return true
}

// Redo re-applies an undone editing operation.
func (d *Document) Redo() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.redoStack) == 0 {
		return false
	}
	d.undoStack = append(d.undoStack, d.captureSnapshotLocked())
	last := d.redoStack[len(d.redoStack)-1]
	d.redoStack = d.redoStack[:len(d.redoStack)-1]
	d.restoreSnapshotLocked(last)
	return true
}

// CanUndo reports whether undo history is non-empty.
func (d *Document) CanUndo() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.undoStack) > 0
}

// CanRedo reports whether redo history is non-empty.
func (d *Document) CanRedo() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.redoStack) > 0
}

// CropCanvas renders the current canvas and crops it to rect (in canvas pixel coordinates),
// replacing the items with the cropped composite while pushing an undo snapshot so Ctrl+Z restores
// the full multi-image layout.
func (d *Document) CropCanvas(rect image.Rectangle) (image.Rectangle, bool) {
	full, err := d.Render()
	if err != nil || full == nil {
		return image.Rectangle{}, false
	}
	r := rect.Canon().Intersect(full.Bounds())
	if r.Dx() < 2 || r.Dy() < 2 {
		return image.Rectangle{}, false
	}
	cropped := image.NewNRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	for y := 0; y < r.Dy(); y++ {
		sOff := (r.Min.Y+y)*full.Stride + r.Min.X*4
		dOff := y * cropped.Stride
		copy(cropped.Pix[dOff:dOff+r.Dx()*4], full.Pix[sOff:sOff+r.Dx()*4])
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	d.pushUndoLocked()
	d.nextID++
	d.nextRev++
	d.Items = []*Item{{
		ID:     d.nextID,
		Rev:    d.nextRev,
		Label:  i18n.Tr("裁剪画布"),
		Image:  cropped,
		Width:  float64(r.Dx()),
		Height: float64(r.Dy()),
	}}
	d.PerGaps = nil
	d.Margin = Margin{Uniform: true}
	d.FixedWidth = 0
	d.FixedHeight = 0
	d.autoBgValid = false
	d.relayoutLocked()
	return r, true
}

// TransformOp selects a 90-degree rotation or mirror flip in the Image Workbench.
type TransformOp int

const (
	TransformRotateCCW TransformOp = iota
	TransformRotateCW
	TransformFlipH
	TransformFlipV
)

// TransformCanvasOrSelected applies op to the selected item(s) (or single item when len(Items)==1),
// or to the rendered composite canvas when multiple items exist with none selected. Fully undoable.
func (d *Document) TransformCanvasOrSelected(op TransformOp) bool {
	d.mu.Lock()
	if len(d.Items) == 0 {
		d.mu.Unlock()
		return false
	}
	var targets []*Item
	for _, it := range d.Items {
		if it.Selected {
			targets = append(targets, it)
		}
	}
	if len(targets) == 0 && len(d.Items) == 1 {
		targets = []*Item{d.Items[0]}
	}
	if len(targets) > 0 {
		d.pushUndoLocked()
		for _, it := range targets {
			if it.Image == nil {
				continue
			}
			it.Image = applyTransformNRGBA(it.Image, op)
			d.nextRev++
			it.Rev = d.nextRev
			it.Width = float64(it.Image.Bounds().Dx())
			it.Height = float64(it.Image.Bounds().Dy())
		}
		d.autoBgValid = false
		d.relayoutLocked()
		d.mu.Unlock()
		return true
	}
	d.mu.Unlock()

	full, err := d.Render()
	if err != nil || full == nil {
		return false
	}
	xf := applyTransformNRGBA(full, op)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pushUndoLocked()
	d.nextID++
	d.nextRev++
	d.Items = []*Item{{
		ID:     d.nextID,
		Rev:    d.nextRev,
		Label:  i18n.Tr("变换画布"),
		Image:  xf,
		Width:  float64(xf.Bounds().Dx()),
		Height: float64(xf.Bounds().Dy()),
	}}
	d.PerGaps = nil
	d.Margin = Margin{Uniform: true}
	d.FixedWidth = 0
	d.FixedHeight = 0
	d.autoBgValid = false
	d.relayoutLocked()
	return true
}

func applyTransformNRGBA(src *image.NRGBA, op TransformOp) *image.NRGBA {
	if src == nil {
		return nil
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	switch op {
	case TransformRotateCW:
		dst := image.NewNRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			sRow := y * src.Stride
			for x := 0; x < w; x++ {
				si := sRow + x*4
				dx, dy := h-1-y, x
				di := dy*dst.Stride + dx*4
				copy(dst.Pix[di:di+4], src.Pix[si:si+4])
			}
		}
		return dst
	case TransformRotateCCW:
		dst := image.NewNRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			sRow := y * src.Stride
			for x := 0; x < w; x++ {
				si := sRow + x*4
				dx, dy := y, w-1-x
				di := dy*dst.Stride + dx*4
				copy(dst.Pix[di:di+4], src.Pix[si:si+4])
			}
		}
		return dst
	case TransformFlipH:
		dst := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			sRow := y * src.Stride
			dRow := y * dst.Stride
			for x := 0; x < w; x++ {
				si := sRow + x*4
				di := dRow + (w-1-x)*4
				copy(dst.Pix[di:di+4], src.Pix[si:si+4])
			}
		}
		return dst
	case TransformFlipV:
		dst := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			sRow := y * src.Stride
			dRow := (h - 1 - y) * dst.Stride
			copy(dst.Pix[dRow:dRow+w*4], src.Pix[sRow:sRow+w*4])
		}
		return dst
	default:
		return src
	}
}

// SetLayout switches between Vertical, Horizontal, and Freeform modes.
// switching layout clears the undo/redo stack.
func (d *Document) SetLayout(mode LayoutMode) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.Layout == mode {
		return
	}
	d.Layout = mode
	d.undoStack = nil
	d.redoStack = nil
	d.Dirty = true
	if mode == LayoutFree {
		// Seed clean non-overlapping positions from current layout if needed.
		d.relayoutLocked()
	} else {
		d.relayoutLocked()
	}
}

// AddImage appends an image to the document and updates layout.
func (d *Document) AddImage(img *image.NRGBA, label, sourcePath string) *Item {
	if img == nil || img.Bounds().Empty() {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pushUndoLocked()
	return d.appendItemLocked(img, label, sourcePath)
}

// ReplaceAll swaps every image for img as one undoable step.
func (d *Document) ReplaceAll(img *image.NRGBA, label, sourcePath string) *Item {
	if img == nil || img.Bounds().Empty() {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pushUndoLocked()
	d.Items = nil
	return d.appendItemLocked(img, label, sourcePath)
}

func (d *Document) appendItemLocked(img *image.NRGBA, label, sourcePath string) *Item {
	d.nextID++
	d.nextRev++
	if label == "" {
		label = i18n.Trf("图片 %d", d.nextID)
	}
	it := &Item{
		ID:         d.nextID,
		Rev:        d.nextRev,
		Label:      label,
		SourcePath: sourcePath,
		Image:      img,
		Width:      float64(img.Bounds().Dx()),
		Height:     float64(img.Bounds().Dy()),
	}
	if d.Layout == LayoutFree && len(d.Items) > 0 {
		prev := d.Items[len(d.Items)-1]
		it.X = prev.X + 32
		it.Y = prev.Y + 32
	}
	d.Items = append(d.Items, it)
	d.autoBgValid = false
	d.syncPerGapsLocked()
	d.relayoutLocked()
	return it
}

// RemoveByID removes an item by ID.
func (d *Document) RemoveByID(id int64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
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
	d.pushUndoLocked()
	d.Items = append(d.Items[:idx], d.Items[idx+1:]...)
	d.autoBgValid = false
	d.syncPerGapsLocked()
	d.relayoutLocked()
	return true
}

// Reorder moves item from `from` index to `to` index (also controls Z-order in Freeform mode).
func (d *Document) Reorder(from, to int) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if from < 0 || from >= len(d.Items) || to < 0 || to >= len(d.Items) || from == to {
		return false
	}
	d.pushUndoLocked()
	it := d.Items[from]
	d.Items = append(d.Items[:from], d.Items[from+1:]...)
	rear := append([]*Item{it}, d.Items[to:]...)
	d.Items = append(d.Items[:to], rear...)
	d.relayoutLocked()
	return true
}

// SetUniformGap updates the global gap between images and resets per-gap overrides if resetOverrides is true.
func (d *Document) SetUniformGap(gap int, resetOverrides bool) {
	if gap < 0 {
		gap = 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pushUndoLocked()
	d.UniformGap = gap
	if resetOverrides {
		for i := range d.PerGaps {
			d.PerGaps[i] = -1
		}
	}
	d.relayoutLocked()
}

// BeginUndoSnapshot records a single undo checkpoint at the start of an interactive drag.
func (d *Document) BeginUndoSnapshot() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pushUndoLocked()
}

// SetPerGap sets an explicit gap in pixels between Items[gapIdx] and Items[gapIdx+1].
func (d *Document) SetPerGap(gapIdx, px int) {
	if px < 0 {
		px = 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.syncPerGapsLocked()
	if gapIdx < 0 || gapIdx >= len(d.PerGaps) {
		return
	}
	d.pushUndoLocked()
	d.PerGaps[gapIdx] = px
	d.relayoutLocked()
}

// SetPerGapLive updates PerGaps[gapIdx] during continuous mouse drag without flooding the undo stack.
func (d *Document) SetPerGapLive(gapIdx, px int) {
	if px < 0 {
		px = 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.syncPerGapsLocked()
	if gapIdx < 0 || gapIdx >= len(d.PerGaps) {
		return
	}
	d.PerGaps[gapIdx] = px
	d.Dirty = true
	d.relayoutLocked()
}

// GapAt returns the effective gap in pixels after Items[gapIdx].

func (d *Document) gapAtLocked(gapIdx int) int {
	if gapIdx >= 0 && gapIdx < len(d.PerGaps) && d.PerGaps[gapIdx] >= 0 {
		return d.PerGaps[gapIdx]
	}
	return max(0, d.UniformGap)
}

func (d *Document) syncPerGapsLocked() {
	want := max(0, len(d.Items)-1)
	if len(d.PerGaps) < want {
		for len(d.PerGaps) < want {
			d.PerGaps = append(d.PerGaps, -1)
		}
	} else if len(d.PerGaps) > want {
		d.PerGaps = d.PerGaps[:want]
	}
}

// SetMargin updates outer canvas margins (uniform or 4-side independent).
func (d *Document) SetMargin(m Margin) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pushUndoLocked()
	d.Margin = m
	d.relayoutLocked()
}

// SetAlign updates cross-axis alignment for Vertical/Horizontal layout.
func (d *Document) SetAlign(a AlignMode) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pushUndoLocked()
	d.Align = a
	d.relayoutLocked()
}

// SetFixedSize fixes the canvas width or height (0 = auto) with optional aspect ratio lock.
func (d *Document) SetFixedSize(w, h int, lockAspect bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pushUndoLocked()
	d.FixedWidth = max(0, w)
	d.FixedHeight = max(0, h)
	d.LockAspect = lockAspect
	d.relayoutLocked()
}

// SetBackground updates canvas background mode and custom color.
func (d *Document) SetBackground(mode BackgroundMode, custom color.NRGBA) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pushUndoLocked()
	d.BgMode = mode
	if mode == BgCustom {
		d.BgColor = custom
	}
}

// Relayout recomputes item positions, canvas dimensions, and interactive gap handles.

func (d *Document) relayoutLocked() {
	d.syncPerGapsLocked()
	d.GapHandles = d.GapHandles[:0]
	if len(d.Items) == 0 {
		d.CanvasW, d.CanvasH = 0, 0
		return
	}
	mt, mr, mb, ml := d.Margin.Effective()

	switch d.Layout {
	case LayoutVertical:
		// Compute target content width.
		contentW := 0.0
		if d.FixedWidth > 0 {
			contentW = float64(max(16, d.FixedWidth-ml-mr))
		} else {
			for _, it := range d.Items {
				if w := float64(it.Image.Bounds().Dx()); w > contentW {
					contentW = w
				}
			}
		}
		y := float64(mt)
		for i, it := range d.Items {
			nw := float64(it.Image.Bounds().Dx())
			nh := float64(it.Image.Bounds().Dy())
			w, h := nw, nh
			if d.FixedWidth > 0 && d.LockAspect && nw > 0 {
				sc := contentW / nw
				w = contentW
				h = math.Max(1, math.Round(nh*sc))
			} else if d.FixedWidth > 0 && !d.LockAspect {
				w = contentW
			}
			var x float64
			switch d.Align {
			case AlignStart:
				x = float64(ml)
			case AlignEnd:
				x = float64(ml) + (contentW - w)
			default:
				x = float64(ml) + (contentW-w)*0.5
			}
			it.X, it.Y, it.Width, it.Height = x, y, w, h
			y += h
			if i < len(d.Items)-1 {
				g := d.gapAtLocked(i)
				d.GapHandles = append(d.GapHandles, GapHandle{
					Index: i,
					Rect:  image.Rect(ml, int(y), ml+int(contentW), int(y)+max(8, g)),
					Size:  g,
				})
				y += float64(g)
			}
		}
		d.CanvasW = int(math.Round(contentW)) + ml + mr
		d.CanvasH = int(math.Round(y)) + mb

	case LayoutHorizontal:
		contentH := 0.0
		if d.FixedHeight > 0 {
			contentH = float64(max(16, d.FixedHeight-mt-mb))
		} else {
			for _, it := range d.Items {
				if h := float64(it.Image.Bounds().Dy()); h > contentH {
					contentH = h
				}
			}
		}
		x := float64(ml)
		for i, it := range d.Items {
			nw := float64(it.Image.Bounds().Dx())
			nh := float64(it.Image.Bounds().Dy())
			w, h := nw, nh
			if d.FixedHeight > 0 && d.LockAspect && nh > 0 {
				sc := contentH / nh
				h = contentH
				w = math.Max(1, math.Round(nw*sc))
			} else if d.FixedHeight > 0 && !d.LockAspect {
				h = contentH
			}
			var y float64
			switch d.Align {
			case AlignStart:
				y = float64(mt)
			case AlignEnd:
				y = float64(mt) + (contentH - h)
			default:
				y = float64(mt) + (contentH-h)*0.5
			}
			it.X, it.Y, it.Width, it.Height = x, y, w, h
			x += w
			if i < len(d.Items)-1 {
				g := d.gapAtLocked(i)
				d.GapHandles = append(d.GapHandles, GapHandle{
					Index: i,
					Rect:  image.Rect(int(x), mt, int(x)+max(8, g), mt+int(contentH)),
					Size:  g,
				})
				x += float64(g)
			}
		}
		d.CanvasW = int(math.Round(x)) + mr
		d.CanvasH = int(math.Round(contentH)) + mt + mb

	case LayoutFree:
		minX, minY := math.Inf(1), math.Inf(1)
		maxX, maxY := math.Inf(-1), math.Inf(-1)
		for _, it := range d.Items {
			if it.Width <= 0 {
				it.Width = float64(it.Image.Bounds().Dx())
			}
			if it.Height <= 0 {
				it.Height = float64(it.Image.Bounds().Dy())
			}
			if it.X < minX {
				minX = it.X
			}
			if it.Y < minY {
				minY = it.Y
			}
			if it.X+it.Width > maxX {
				maxX = it.X + it.Width
			}
			if it.Y+it.Height > maxY {
				maxY = it.Y + it.Height
			}
		}
		// Keep freeform origin normalized near margins while preserving relative placement.
		if minX < float64(ml) || minY < float64(mt) {
			shiftX := math.Max(0, float64(ml)-minX)
			shiftY := math.Max(0, float64(mt)-minY)
			for _, it := range d.Items {
				it.X += shiftX
				it.Y += shiftY
			}
			maxX += shiftX
			maxY += shiftY
		}
		cw := int(math.Ceil(maxX)) + mr
		ch := int(math.Ceil(maxY)) + mb
		if d.FixedWidth > 0 {
			cw = d.FixedWidth
		}
		if d.FixedHeight > 0 {
			ch = d.FixedHeight
		}
		d.CanvasW = max(16, cw)
		d.CanvasH = max(16, ch)
	}
}

// DragFreeItem translates item `id` by (dx, dy) in LayoutFree with magnetic alignment guides
// against all other items (snap threshold = 6 px). Passing disableSnap=true (Ctrl key) turns
// off magnetic snapping cleanly.
func (d *Document) DragFreeItem(id int64, newX, newY float64, disableSnap bool) []SnapGuide {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.Layout != LayoutFree {
		return nil
	}
	var target *Item
	for _, it := range d.Items {
		if it.ID == id {
			target = it
			break
		}
	}
	if target == nil {
		return nil
	}

	const snapTol = 6.0
	var guides []SnapGuide
	x, y := newX, newY
	tw, th := target.Width, target.Height

	if !disableSnap {
		bestDX := snapTol + 1
		var snapXGuide *SnapGuide
		bestDY := snapTol + 1
		var snapYGuide *SnapGuide

		for _, other := range d.Items {
			if other.ID == target.ID {
				continue
			}
			// Horizontal edge/center candidates (Vertical guide lines).
			xsOther := [3]float64{other.X, other.X + other.Width*0.5, other.X + other.Width}
			xsSelf := [3]float64{x, x + tw*0.5, x + tw}
			for _, xo := range xsOther {
				for _, xs := range xsSelf {
					delta := xo - xs
					if math.Abs(delta) < math.Abs(bestDX) && math.Abs(delta) <= snapTol {
						bestDX = delta
						snapXGuide = &SnapGuide{
							Vertical: true,
							Pos:      xo,
							Start:    math.Min(other.Y, y),
							End:      math.Max(other.Y+other.Height, y+th),
						}
					}
				}
			}
			// Vertical edge/center candidates (Horizontal guide lines).
			ysOther := [3]float64{other.Y, other.Y + other.Height*0.5, other.Y + other.Height}
			ysSelf := [3]float64{y, y + th*0.5, y + th}
			for _, yo := range ysOther {
				for _, ys := range ysSelf {
					delta := yo - ys
					if math.Abs(delta) < math.Abs(bestDY) && math.Abs(delta) <= snapTol {
						bestDY = delta
						snapYGuide = &SnapGuide{
							Vertical: false,
							Pos:      yo,
							Start:    math.Min(other.X, x),
							End:      math.Max(other.X+other.Width, x+tw),
						}
					}
				}
			}
		}
		if snapXGuide != nil {
			x += bestDX
			guides = append(guides, *snapXGuide)
		}
		if snapYGuide != nil {
			y += bestDY
			guides = append(guides, *snapYGuide)
		}
	}

	target.X = x
	target.Y = y
	d.Dirty = true
	d.relayoutLocked()
	return guides
}

// AlignSelected aligns all selected items (requires >= 2 selected) in LayoutFree.
func (d *Document) AlignSelected(kind FreeAlignKind) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.Layout != LayoutFree {
		return false
	}
	var sel []*Item
	for _, it := range d.Items {
		if it.Selected {
			sel = append(sel, it)
		}
	}
	if len(sel) < 2 {
		return false
	}
	d.pushUndoLocked()
	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)
	for _, it := range sel {
		minX = math.Min(minX, it.X)
		minY = math.Min(minY, it.Y)
		maxX = math.Max(maxX, it.X+it.Width)
		maxY = math.Max(maxY, it.Y+it.Height)
	}
	midX := (minX + maxX) * 0.5
	midY := (minY + maxY) * 0.5
	for _, it := range sel {
		switch kind {
		case FreeAlignLeft:
			it.X = minX
		case FreeAlignCenterH:
			it.X = midX - it.Width*0.5
		case FreeAlignRight:
			it.X = maxX - it.Width
		case FreeAlignTop:
			it.Y = minY
		case FreeAlignCenterV:
			it.Y = midY - it.Height*0.5
		case FreeAlignBottom:
			it.Y = maxY - it.Height
		}
	}
	d.relayoutLocked()
	return true
}

// DistributeSelected spaces >= 3 selected items evenly horizontally or vertically in LayoutFree.
func (d *Document) DistributeSelected(horizontal bool) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.Layout != LayoutFree {
		return false
	}
	var sel []*Item
	for _, it := range d.Items {
		if it.Selected {
			sel = append(sel, it)
		}
	}
	if len(sel) < 3 {
		return false
	}
	d.pushUndoLocked()
	if horizontal {
		sort.Slice(sel, func(i, j int) bool { return sel[i].X < sel[j].X })
		first := sel[0].X
		last := sel[len(sel)-1].X + sel[len(sel)-1].Width
		totalW := 0.0
		for _, it := range sel {
			totalW += it.Width
		}
		gap := (last - first - totalW) / float64(len(sel)-1)
		cur := first
		for _, it := range sel {
			it.X = cur
			cur += it.Width + gap
		}
	} else {
		sort.Slice(sel, func(i, j int) bool { return sel[i].Y < sel[j].Y })
		first := sel[0].Y
		last := sel[len(sel)-1].Y + sel[len(sel)-1].Height
		totalH := 0.0
		for _, it := range sel {
			totalH += it.Height
		}
		gap := (last - first - totalH) / float64(len(sel)-1)
		cur := first
		for _, it := range sel {
			it.Y = cur
			cur += it.Height + gap
		}
	}
	d.relayoutLocked()
	return true
}

// AutoArrangeGrid packs all items cleanly into a balanced grid in LayoutFree.
func (d *Document) AutoArrangeGrid(cols int, gap int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.Items) == 0 {
		return
	}
	if cols <= 0 {
		cols = int(math.Ceil(math.Sqrt(float64(len(d.Items)))))
	}
	if gap < 0 {
		gap = max(0, d.UniformGap)
	}
	d.pushUndoLocked()
	mt, _, _, ml := d.Margin.Effective()
	rowY := float64(mt)
	for rowStart := 0; rowStart < len(d.Items); rowStart += cols {
		rowEnd := min(len(d.Items), rowStart+cols)
		x := float64(ml)
		rowMaxH := 0.0
		for i := rowStart; i < rowEnd; i++ {
			it := d.Items[i]
			it.X = x
			it.Y = rowY
			x += it.Width + float64(gap)
			if it.Height > rowMaxH {
				rowMaxH = it.Height
			}
		}
		rowY += rowMaxH + float64(gap)
	}
	d.relayoutLocked()
}

// SampleAutoEdgeColor inspects the outer border pixels of all items and picks the dominant
// quantized color, giving automatic harmonious backgrounds for light or dark app screenshots.
func SampleAutoEdgeColor(items []*Item) color.NRGBA {
	type bucket struct {
		count   int32
		r, g, b int64
	}
	var keys [128]uint16
	var bks [128]bucket
	nBk := 0

	addPix := func(r, g, b, a byte) {
		if a < 200 {
			return
		}
		key := (uint16(r>>3) << 10) | (uint16(g>>3) << 5) | uint16(b>>3)
		idx := -1
		for i := 0; i < nBk; i++ {
			if keys[i] == key {
				idx = i
				break
			}
		}
		if idx < 0 {
			if nBk < len(bks) {
				idx = nBk
				keys[idx] = key
				bks[idx] = bucket{}
				nBk++
			} else {
				return
			}
		}
		bks[idx].count++
		bks[idx].r += int64(r)
		bks[idx].g += int64(g)
		bks[idx].b += int64(b)
	}

	for _, it := range items {
		if it == nil || it.Image == nil {
			continue
		}
		img := it.Image
		b := img.Bounds()
		w, h := b.Dx(), b.Dy()
		if w == 0 || h == 0 {
			continue
		}
		stepX := max(1, w/64)
		stepY := max(1, h/64)
		topOff := (b.Min.Y-img.Rect.Min.Y)*img.Stride + (b.Min.X-img.Rect.Min.X)*4
		botOff := (b.Max.Y-1-img.Rect.Min.Y)*img.Stride + (b.Min.X-img.Rect.Min.X)*4
		for x := 0; x < w; x += stepX {
			o := x * 4
			addPix(img.Pix[topOff+o], img.Pix[topOff+o+1], img.Pix[topOff+o+2], img.Pix[topOff+o+3])
			addPix(img.Pix[botOff+o], img.Pix[botOff+o+1], img.Pix[botOff+o+2], img.Pix[botOff+o+3])
		}
		for y := 0; y < h; y += stepY {
			ro := (b.Min.Y-img.Rect.Min.Y+y)*img.Stride + (b.Min.X-img.Rect.Min.X)*4
			roR := ro + (w-1)*4
			addPix(img.Pix[ro], img.Pix[ro+1], img.Pix[ro+2], img.Pix[ro+3])
			addPix(img.Pix[roR], img.Pix[roR+1], img.Pix[roR+2], img.Pix[roR+3])
		}
	}

	bestIdx := -1
	var bestCnt int32
	for i := 0; i < nBk; i++ {
		if bks[i].count > bestCnt {
			bestCnt = bks[i].count
			bestIdx = i
		}
	}
	if bestIdx < 0 || bestCnt == 0 {
		return color.NRGBA{255, 255, 255, 255}
	}
	best := &bks[bestIdx]
	return color.NRGBA{
		R: uint8(best.r / int64(best.count)),
		G: uint8(best.g / int64(best.count)),
		B: uint8(best.b / int64(best.count)),
		A: 255,
	}
}

// ResolvedBackground returns the concrete RGBA background fill color.
func (d *Document) ResolvedBackground() color.NRGBA {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.resolvedBgLocked()
}

func (d *Document) resolvedBgLocked() color.NRGBA {
	switch d.BgMode {
	case BgTransparent:
		return color.NRGBA{0, 0, 0, 0}
	case BgAutoEdge:
		if !d.autoBgValid {
			d.cachedAutoBg = SampleAutoEdgeColor(d.Items)
			d.autoBgValid = true
		}
		return d.cachedAutoBg
	case BgBlack:
		return color.NRGBA{0, 0, 0, 255}
	case BgCustom:
		return d.BgColor
	default:
		return color.NRGBA{255, 255, 255, 255}
	}
}

// Capabilities returns current canvas size and export limit flags.
func (d *Document) Capabilities() ExportCapabilities {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.relayoutLocked()
	bg := d.resolvedBgLocked()
	hasAlpha := bg.A < 255
	maxDim := max(d.CanvasW, d.CanvasH)
	return ExportCapabilities{
		Width:       d.CanvasW,
		Height:      d.CanvasH,
		HasAlpha:    hasAlpha,
		CanCopyEdit: maxDim <= SaveOnlyThresholdPx && maxDim > 0,
		CanJPG:      !hasAlpha && maxDim <= MaxJPGDimensionPx && maxDim > 0,
	}
}

// Render composites all items onto the stitched canvas with bilinear scaling and background fill.
func (d *Document) Render() (*image.NRGBA, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.Items) == 0 {
		return nil, ErrEmptyDocument
	}
	d.relayoutLocked()
	if d.CanvasW <= 0 || d.CanvasH <= 0 {
		return nil, ErrEmptyDocument
	}
	out := image.NewNRGBA(image.Rect(0, 0, d.CanvasW, d.CanvasH))
	bg := d.resolvedBgLocked()
	if bg.A > 0 {
		simd.FillRGBA32(out.Pix, bg.R, bg.G, bg.B, bg.A)
	}
	for _, it := range d.Items {
		if it.Image == nil {
			continue
		}
		blitScaledOver(out, it.Image, int(math.Round(it.X)), int(math.Round(it.Y)), max(1, int(math.Round(it.Width))), max(1, int(math.Round(it.Height))))
	}
	return out, nil
}

func blitScaledOver(dst, src *image.NRGBA, dx, dy, dw, dh int) {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	db := dst.Bounds()
	if sw <= 0 || sh <= 0 || dw <= 0 || dh <= 0 {
		return
	}
	if dw == sw && dh == sh {
		x0 := max(0, db.Min.X-dx)
		y0 := max(0, db.Min.Y-dy)
		x1 := min(sw, db.Max.X-dx)
		y1 := min(sh, db.Max.Y-dy)
		if x0 >= x1 || y0 >= y1 {
			return
		}
		spanW := x1 - x0
		spanBytes := spanW * 4
		sBaseX := (sb.Min.X - src.Rect.Min.X + x0) * 4
		dBaseX := (dx + x0 - db.Min.X) * 4
		for y := y0; y < y1; y++ {
			sRow := src.Pix[(sb.Min.Y-src.Rect.Min.Y+y)*src.Stride+sBaseX : (sb.Min.Y-src.Rect.Min.Y+y)*src.Stride+sBaseX+spanBytes]
			dRow := dst.Pix[(dy+y-db.Min.Y)*dst.Stride+dBaseX : (dy+y-db.Min.Y)*dst.Stride+dBaseX+spanBytes]
			if simd.AllOpaque(sRow) {
				copy(dRow, sRow)
				continue
			}
			for i := 0; i < spanBytes; i += 4 {
				sa := uint32(sRow[i+3])
				if sa == 255 {
					dRow[i], dRow[i+1], dRow[i+2], dRow[i+3] = sRow[i], sRow[i+1], sRow[i+2], 255
				} else if sa > 0 {
					blendStraightNRGBA(dRow[i:i+4], sRow[i], sRow[i+1], sRow[i+2], byte(sa))
				}
			}
		}
		return
	}

	xStart := max(0, db.Min.X-dx)
	xEnd := min(dw, db.Max.X-dx)
	yStart := max(0, db.Min.Y-dy)
	yEnd := min(dh, db.Max.Y-dy)
	if xStart >= xEnd || yStart >= yEnd {
		return
	}
	type xLutEntry struct {
		off0 int32
		off1 int32
		fx   uint32
		ifx  uint32
	}
	sOriginX := sb.Min.X - src.Rect.Min.X
	sOriginY := sb.Min.Y - src.Rect.Min.Y
	xLut := make([]xLutEntry, xEnd-xStart)
	xScale := float64(sw) / float64(dw)
	for x := xStart; x < xEnd; x++ {
		sxf := (float64(x)+0.5)*xScale - 0.5
		sx0 := int(math.Floor(sxf))
		fx := uint32(math.Round((sxf - float64(sx0)) * 256.0))
		if fx > 256 {
			fx = 256
		}
		sx1 := min(sw-1, max(0, sx0+1))
		sx0 = min(sw-1, max(0, sx0))
		xLut[x-xStart] = xLutEntry{
			off0: int32((sOriginX + sx0) * 4),
			off1: int32((sOriginX + sx1) * 4),
			fx:   fx,
			ifx:  256 - fx,
		}
	}

	srcOpaque := false
	if sOriginX == 0 && sw*4 == src.Stride {
		srcOpaque = simd.AllOpaque(src.Pix[sOriginY*src.Stride : (sOriginY+sh)*src.Stride])
	}

	yScale := float64(sh) / float64(dh)
	dBaseX := (dx + xStart - db.Min.X) * 4
	renderBand := func(bandY0, bandY1 int) {
		for y := bandY0; y < bandY1; y++ {
			syf := (float64(y)+0.5)*yScale - 0.5
			sy0 := int(math.Floor(syf))
			fy := uint32(math.Round((syf - float64(sy0)) * 256.0))
			if fy > 256 {
				fy = 256
			}
			ify := 256 - fy
			sy1 := min(sh-1, max(0, sy0+1))
			sy0 = min(sh-1, max(0, sy0))

			r0 := src.Pix[(sOriginY+sy0)*src.Stride:]
			r1 := src.Pix[(sOriginY+sy1)*src.Stride:]
			dRow := dst.Pix[(dy+y-db.Min.Y)*dst.Stride+dBaseX:]
			if len(xLut) > 0 {
				_ = dRow[len(xLut)*4-1]
			}

			if srcOpaque {
				for i := range xLut {
					e := xLut[i]
					o0, o1 := e.off0, e.off1
					w00 := e.ifx * ify
					w10 := e.fx * ify
					w01 := e.ifx * fy
					w11 := e.fx * fy
					do := i * 4
					dRow[do] = byte((uint32(r0[o0])*w00 + uint32(r0[o1])*w10 + uint32(r1[o0])*w01 + uint32(r1[o1])*w11 + 32768) >> 16)
					dRow[do+1] = byte((uint32(r0[o0+1])*w00 + uint32(r0[o1+1])*w10 + uint32(r1[o0+1])*w01 + uint32(r1[o1+1])*w11 + 32768) >> 16)
					dRow[do+2] = byte((uint32(r0[o0+2])*w00 + uint32(r0[o1+2])*w10 + uint32(r1[o0+2])*w01 + uint32(r1[o1+2])*w11 + 32768) >> 16)
					dRow[do+3] = 255
				}
				continue
			}

			for i := range xLut {
				e := xLut[i]
				o0, o1 := e.off0, e.off1
				w00 := e.ifx * ify
				w10 := e.fx * ify
				w01 := e.ifx * fy
				w11 := e.fx * fy

				sr := byte((uint32(r0[o0])*w00 + uint32(r0[o1])*w10 + uint32(r1[o0])*w01 + uint32(r1[o1])*w11 + 32768) >> 16)
				sg := byte((uint32(r0[o0+1])*w00 + uint32(r0[o1+1])*w10 + uint32(r1[o0+1])*w01 + uint32(r1[o1+1])*w11 + 32768) >> 16)
				sbv := byte((uint32(r0[o0+2])*w00 + uint32(r0[o1+2])*w10 + uint32(r1[o0+2])*w01 + uint32(r1[o1+2])*w11 + 32768) >> 16)
				sa := byte((uint32(r0[o0+3])*w00 + uint32(r0[o1+3])*w10 + uint32(r1[o0+3])*w01 + uint32(r1[o1+3])*w11 + 32768) >> 16)

				do := i * 4
				if sa == 255 {
					dRow[do], dRow[do+1], dRow[do+2], dRow[do+3] = sr, sg, sbv, 255
				} else if sa > 0 {
					blendStraightNRGBA(dRow[do:do+4], sr, sg, sbv, sa)
				}
			}
		}
	}

	rows := yEnd - yStart
	workers := min(runtime.GOMAXPROCS(0), 8)
	if rows*(xEnd-xStart) >= 32768 && workers > 1 {
		var wg sync.WaitGroup
		wg.Add(workers)
		for p := 0; p < workers; p++ {
			b0 := yStart + (p*rows)/workers
			b1 := yStart + ((p+1)*rows)/workers
			go func(b0, b1 int) {
				defer wg.Done()
				renderBand(b0, b1)
			}(b0, b1)
		}
		wg.Wait()
		return
	}
	renderBand(yStart, yEnd)
}

func blendStraightNRGBA(dst []byte, sr, sg, sb, sa byte) {
	da := dst[3]
	if da == 255 {
		inv := uint32(255 - sa)
		sa32 := uint32(sa)
		tr := uint32(sr)*sa32 + uint32(dst[0])*inv + 128
		tg := uint32(sg)*sa32 + uint32(dst[1])*inv + 128
		tb := uint32(sb)*sa32 + uint32(dst[2])*inv + 128
		dst[0] = byte((tr + (tr >> 8)) >> 8)
		dst[1] = byte((tg + (tg >> 8)) >> 8)
		dst[2] = byte((tb + (tb >> 8)) >> 8)
		return
	}
	saf := float64(sa) / 255.0
	daf := float64(da) / 255.0
	outA := saf + daf*(1-saf)
	if outA > 0 {
		dst[0] = uint8(math.Round((float64(sr)*saf + float64(dst[0])*daf*(1-saf)) / outA))
		dst[1] = uint8(math.Round((float64(sg)*saf + float64(dst[1])*daf*(1-saf)) / outA))
		dst[2] = uint8(math.Round((float64(sb)*saf + float64(dst[2])*daf*(1-saf)) / outA))
		dst[3] = uint8(math.Round(outA * 255))
	}
}

// ---------- Crash Recovery Persistence ----------

type recoveryManifest struct {
	Layout           LayoutMode        `json:"layout"`
	Align            AlignMode         `json:"align"`
	FixedWidth       int               `json:"fixed_width"`
	FixedHeight      int               `json:"fixed_height"`
	LockAspect       bool              `json:"lock_aspect"`
	UniformGap       int               `json:"uniform_gap"`
	PerGaps          []int             `json:"per_gaps"`
	Margin           Margin            `json:"margin"`
	BgMode           BackgroundMode    `json:"bg_mode"`
	BgColor          color.NRGBA       `json:"bg_color"`
	CloseAfterExport bool              `json:"close_after_export"`
	Items            []recoveryItemRec `json:"items"`
}

type recoveryItemRec struct {
	ID         int64   `json:"id"`
	Rev        uint64  `json:"rev,omitempty"`
	Label      string  `json:"label"`
	SourcePath string  `json:"source_path"`
	BlobFile   string  `json:"blob_file"`
	X          float64 `json:"x"`
	Y          float64 `json:"y"`
	Width      float64 `json:"width"`
	Height     float64 `json:"height"`
}

// SaveRecoveryState persists the active stitching session so abnormal termination can recover it.
func (d *Document) SaveRecoveryState(dir string) error {
	d.saveMu.Lock()
	defer d.saveMu.Unlock()
	man, images := d.recoverySnapshot()
	if len(man.Items) == 0 {
		return os.RemoveAll(dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	keepBlobs := make(map[string]struct{}, len(man.Items))
	for i, it := range man.Items {
		keepBlobs[it.BlobFile] = struct{}{}
		blobPath := filepath.Join(dir, it.BlobFile)
		if _, err := os.Stat(blobPath); err == nil {
			continue
		}
		data, err := imgio.EncodePNG(images[i], imgio.Fast)
		if err != nil {
			return err
		}
		if err := replaceFile(blobPath, data); err != nil {
			return err
		}
	}
	raw, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		return err
	}
	if err := replaceFile(filepath.Join(dir, "manifest.json"), raw); err != nil {
		return err
	}
	// Prune superseded item_*.png revisions after manifest.json is atomically updated.
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			name := e.Name()
			if !e.IsDir() && strings.HasPrefix(name, "item_") && strings.HasSuffix(name, ".png") {
				if _, keep := keepBlobs[name]; !keep {
					_ = os.Remove(filepath.Join(dir, name))
				}
			}
		}
	}
	return nil
}

func replaceFile(path string, data []byte) error {
	tmp := path + ".tmp"
	err := os.WriteFile(tmp, data, 0o644)
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

// recoverySnapshot returns what a recovery needs of the session, and the items' images.
func (d *Document) recoverySnapshot() (recoveryManifest, []*image.NRGBA) {
	d.mu.Lock()
	defer d.mu.Unlock()
	man := recoveryManifest{
		Layout:           d.Layout,
		Align:            d.Align,
		FixedWidth:       d.FixedWidth,
		FixedHeight:      d.FixedHeight,
		LockAspect:       d.LockAspect,
		UniformGap:       d.UniformGap,
		PerGaps:          append([]int(nil), d.PerGaps...),
		Margin:           d.Margin,
		BgMode:           d.BgMode,
		BgColor:          d.BgColor,
		CloseAfterExport: d.CloseAfterExport,
	}
	images := make([]*image.NRGBA, 0, len(d.Items))
	for _, it := range d.Items {
		if it.Rev == 0 {
			d.nextRev++
			it.Rev = d.nextRev
		}
		images = append(images, it.Image)
		man.Items = append(man.Items, recoveryItemRec{
			ID:         it.ID,
			Rev:        it.Rev,
			Label:      it.Label,
			SourcePath: it.SourcePath,
			BlobFile:   fmt.Sprintf("item_%d_r%d.png", it.ID, it.Rev),
			X:          it.X,
			Y:          it.Y,
			Width:      it.Width,
			Height:     it.Height,
		})
	}
	return man, images
}

// HasRecoveryState reports whether an uncleaned stitching session exists in `dir`.
func HasRecoveryState(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "manifest.json"))
	return err == nil
}

// LoadRecoveryState restores a stitching Document from `dir`.
func LoadRecoveryState(dir string) (*Document, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, err
	}
	var man recoveryManifest
	if err := json.Unmarshal(raw, &man); err != nil {
		return nil, err
	}
	doc := NewDocument()
	doc.Layout = man.Layout
	doc.Align = man.Align
	doc.FixedWidth = man.FixedWidth
	doc.FixedHeight = man.FixedHeight
	doc.LockAspect = man.LockAspect
	doc.UniformGap = man.UniformGap
	doc.PerGaps = man.PerGaps
	doc.Margin = man.Margin
	doc.BgMode = man.BgMode
	doc.BgColor = man.BgColor
	doc.CloseAfterExport = man.CloseAfterExport
	blobs := make([]string, len(man.Items))
	for i, rec := range man.Items {
		blobs[i] = filepath.Join(dir, rec.BlobFile)
	}
	images := decodeImageFiles(blobs)
	for i, rec := range man.Items {
		if images[i] == nil {
			continue
		}
		if rec.ID > doc.nextID {
			doc.nextID = rec.ID
		}
		rev := rec.Rev
		if rev == 0 {
			doc.nextRev++
			rev = doc.nextRev
		} else if rev > doc.nextRev {
			doc.nextRev = rev
		}
		doc.Items = append(doc.Items, &Item{
			ID:         rec.ID,
			Rev:        rev,
			Label:      rec.Label,
			SourcePath: rec.SourcePath,
			Image:      images[i],
			X:          rec.X,
			Y:          rec.Y,
			Width:      rec.Width,
			Height:     rec.Height,
		})
	}
	doc.relayoutLocked()
	return doc, nil
}

// ClearRecoveryState removes persisted crash-recovery artifacts after clean close.
func ClearRecoveryState(dir string) {
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
}

func decodeImageFile(path string) (*image.NRGBA, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return imgio.Decode(data)
}

// decodeImageFiles decodes files side by side. The image of one that fails is nil.
func decodeImageFiles(paths []string) []*image.NRGBA {
	images := make([]*image.NRGBA, len(paths))
	slots := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, p := range paths {
		slots <- struct{}{}
		wg.Go(func() {
			images[i], _ = decodeImageFile(p)
			<-slots
		})
	}
	wg.Wait()
	return images
}
