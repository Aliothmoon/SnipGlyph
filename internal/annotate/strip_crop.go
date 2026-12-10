package annotate

import "image"

// StripCropNRGBA removes a horizontal band [start, end) across the full width (vertical=false)
// or a vertical band [start, end) across the full height (vertical=true) and seamlessly stitches
// the remaining top+bottom or left+right regions.
func StripCropNRGBA(src *image.NRGBA, vertical bool, start, end int) *image.NRGBA {
	if src == nil || src.Bounds().Empty() {
		return nil
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if start > end {
		start, end = end, start
	}
	if !vertical {
		if start < 0 {
			start = 0
		}
		if end > h {
			end = h
		}
		cut := end - start
		if cut <= 0 || cut >= h-1 {
			return nil
		}
		newH := h - cut
		dst := image.NewNRGBA(image.Rect(0, 0, w, newH))
		rowBytes := w * 4
		for y := 0; y < start; y++ {
			so := (b.Min.Y + y - src.Rect.Min.Y) * src.Stride
			do := y * dst.Stride
			copy(dst.Pix[do:do+rowBytes], src.Pix[so:so+rowBytes])
		}
		for y := end; y < h; y++ {
			so := (b.Min.Y + y - src.Rect.Min.Y) * src.Stride
			do := (y - cut) * dst.Stride
			copy(dst.Pix[do:do+rowBytes], src.Pix[so:so+rowBytes])
		}
		return dst
	}

	if start < 0 {
		start = 0
	}
	if end > w {
		end = w
	}
	cut := end - start
	if cut <= 0 || cut >= w-1 {
		return nil
	}
	newW := w - cut
	dst := image.NewNRGBA(image.Rect(0, 0, newW, h))
	leftBytes := start * 4
	rightBytes := (w - end) * 4
	for y := 0; y < h; y++ {
		so := (b.Min.Y + y - src.Rect.Min.Y) * src.Stride
		do := y * dst.Stride
		if leftBytes > 0 {
			copy(dst.Pix[do:do+leftBytes], src.Pix[so:so+leftBytes])
		}
		if rightBytes > 0 {
			copy(dst.Pix[do+leftBytes:do+leftBytes+rightBytes], src.Pix[so+end*4:so+end*4+rightBytes])
		}
	}
	return dst
}

// ApplyStripCrop shifts annotation coordinates cleanly after a horizontal or vertical strip
// [start, end) is excised from the underlying image, removing items wholly inside the excised band.
func (d *Document) ApplyStripCrop(vertical bool, start, end int) {
	if d == nil {
		return
	}
	if start > end {
		start, end = end, start
	}
	cut := float32(end - start)
	if cut <= 0 {
		return
	}
	sF, eF := float32(start), float32(end)
	remapCoord := func(v float32) float32 {
		if v >= eF {
			return v - cut
		}
		if v > sF {
			return sF
		}
		return v
	}
	remapPt := func(p Pt) Pt {
		if vertical {
			return Pt{X: remapCoord(p.X), Y: p.Y}
		}
		return Pt{X: p.X, Y: remapCoord(p.Y)}
	}
	kept := d.Items[:0]
	for _, it := range d.Items {
		box := ItemGizmoBounds(it)
		if it.Tool == ToolSerial {
			if (!vertical && it.Start.Y >= sF && it.Start.Y <= eF) || (vertical && it.Start.X >= sF && it.Start.X <= eF) {
				continue
			}
		} else if (!vertical && box.Y >= sF && box.Y+box.H <= eF) || (vertical && box.X >= sF && box.X+box.W <= eF) {
			continue
		}
		it.Start = remapPt(it.Start)
		it.End = remapPt(it.End)
		it.BendPt = remapPt(it.BendPt)
		it.ArrowTip = remapPt(it.ArrowTip)
		it.LensCenter = remapPt(it.LensCenter)
		it.NotePos = remapPt(it.NotePos)
		for i := range it.Points {
			it.Points[i] = remapPt(it.Points[i])
		}
		r := it.Rect.Normalized()
		if !vertical {
			y0 := remapCoord(r.Y)
			y1 := remapCoord(r.Y + r.H)
			it.Rect = RectF{X: r.X, Y: y0, W: r.W, H: max(0, y1-y0)}
		} else {
			x0 := remapCoord(r.X)
			x1 := remapCoord(r.X + r.W)
			it.Rect = RectF{X: x0, Y: r.Y, W: max(0, x1-x0), H: r.H}
		}
		kept = append(kept, it)
	}
	d.Items = kept

	// The auto-mosaic (PII) targets cover image content too: they move with it, and those
	// inside the removed strip go.
	keptTargets := d.AutoTargets[:0]
	for _, tgt := range d.AutoTargets {
		r := tgt.Rect.Normalized()
		if vertical {
			x0, x1 := remapCoord(r.X), remapCoord(r.X+r.W)
			if x1-x0 <= 0 {
				continue
			}
			tgt.Rect = RectF{X: x0, Y: r.Y, W: x1 - x0, H: r.H}
		} else {
			y0, y1 := remapCoord(r.Y), remapCoord(r.Y+r.H)
			if y1-y0 <= 0 {
				continue
			}
			tgt.Rect = RectF{X: r.X, Y: y0, W: r.W, H: y1 - y0}
		}
		keptTargets = append(keptTargets, tgt)
	}
	d.AutoTargets = keptTargets
	d.SelectedID = 0
}

// ImageHistory keeps image edits (strip crops) in step with a Document's undo history. Each
// crop is one document undo step, the annotations' positions, plus the image it replaced.
type ImageHistory struct {
	undo, redo []imageStep
}

type imageStep struct {
	base               *image.NRGBA
	undoMark uint64 // undo step: the document's undo top it belongs to
	redoMark uint64 // redo step: the document's redo top it belongs to; any new edit clears it
}

// Replaced records that the image was replaced by an edit whose annotation changes went
// into the document as its newest undo step (SaveUndo just before the edit).
func (h *ImageHistory) Replaced(d *Document, old *image.NRGBA) {
	h.undo = append(h.undo, imageStep{base: old, undoMark: d.UndoMark()})
	h.redo = nil
}

// Undo undoes the newest step. If it was an image edit it returns the image to show again and
// true; otherwise it undoes a document step and returns cur, false. ok reports whether there
// was anything to undo.
func (h *ImageHistory) Undo(d *Document, cur *image.NRGBA) (base *image.NRGBA, imageChanged, ok bool) {
	if n := len(h.undo); n > 0 && h.undo[n-1].undoMark == d.UndoMark() {
		st := h.undo[n-1]
		h.undo = h.undo[:n-1]
		d.Undo() // the annotations from before the edit; earlier history stays
		h.redo = append(h.redo, imageStep{base: cur, redoMark: d.RedoMark()})
		return st.base, true, true
	}
	return cur, false, d.Undo()
}

// Redo is Undo's counterpart.
func (h *ImageHistory) Redo(d *Document, cur *image.NRGBA) (base *image.NRGBA, imageChanged, ok bool) {
	if n := len(h.redo); n > 0 && h.redo[n-1].redoMark == d.RedoMark() {
		st := h.redo[n-1]
		h.redo = h.redo[:n-1]
		d.Redo()
		h.undo = append(h.undo, imageStep{base: cur, undoMark: d.UndoMark()})
		return st.base, true, true
	}
	return cur, false, d.Redo()
}
