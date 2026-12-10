package annotate

import (
	"image"
	"image/color"
	"testing"
)

func TestStripCropHorizontalAndVertical(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 40, 60))
	for y := 0; y < 60; y++ {
		c := color.NRGBA{R: 220, A: 255}
		if y >= 20 && y < 40 {
			c = color.NRGBA{G: 220, A: 255}
		} else if y >= 40 {
			c = color.NRGBA{B: 220, A: 255}
		}
		for x := 0; x < 40; x++ {
			src.SetNRGBA(x, y, c)
		}
	}
	out := StripCropNRGBA(src, false, 20, 40)
	if out == nil || out.Bounds().Dx() != 40 || out.Bounds().Dy() != 40 {
		t.Fatalf("horizontal strip crop bounds = %v, want 40x40", out)
	}
	if out.NRGBAAt(10, 19).R != 220 || out.NRGBAAt(10, 20).B != 220 {
		t.Fatalf("seam mismatch: y=19 %+v, y=20 %+v", out.NRGBAAt(10, 19), out.NRGBAAt(10, 20))
	}

	vsrc := image.NewNRGBA(image.Rect(0, 0, 30, 20))
	for y := 0; y < 20; y++ {
		for x := 0; x < 30; x++ {
			if x < 10 {
				vsrc.SetNRGBA(x, y, color.NRGBA{R: 200, A: 255})
			} else if x < 20 {
				vsrc.SetNRGBA(x, y, color.NRGBA{G: 200, A: 255})
			} else {
				vsrc.SetNRGBA(x, y, color.NRGBA{B: 200, A: 255})
			}
		}
	}
	vout := StripCropNRGBA(vsrc, true, 10, 20)
	if vout == nil || vout.Bounds().Dx() != 20 || vout.Bounds().Dy() != 20 {
		t.Fatalf("vertical strip crop bounds = %v, want 20x20", vout)
	}
	if vout.NRGBAAt(9, 5).R != 200 || vout.NRGBAAt(10, 5).B != 200 {
		t.Fatalf("vertical seam mismatch: x=9 %+v, x=10 %+v", vout.NRGBAAt(9, 5), vout.NRGBAAt(10, 5))
	}

	d := NewDocument()
	top := d.Add(&Item{Tool: ToolSerial, Start: Pt{X: 15, Y: 10}, SerialSize: 8})
	_ = d.Add(&Item{Tool: ToolSerial, Start: Pt{X: 15, Y: 30}, SerialSize: 8})
	bot := d.Add(&Item{Tool: ToolSerial, Start: Pt{X: 15, Y: 50}, SerialSize: 8})
	d.ApplyStripCrop(false, 20, 40)
	if len(d.Items) != 2 {
		t.Fatalf("expected 2 items after strip crop, got %d", len(d.Items))
	}
	if d.Items[0].ID != top.ID || d.Items[0].Start.Y != 10 {
		t.Fatalf("top item shifted unexpectedly: %+v", d.Items[0])
	}
	if d.Items[1].ID != bot.ID || d.Items[1].Start.Y != 30 {
		t.Fatalf("bottom item should shift from Y=50 to Y=30, got %+v", d.Items[1])
	}
}

// Cutting a strip moves the PII auto-mosaic targets with the content they cover, drops those
// inside the strip and trims those it cuts through, so masks stay on the sensitive text.
func TestStripCropMovesAutoMosaicTargets(t *testing.T) {
	d := NewDocument()
	d.AutoTargets = []AutoMosaicTarget{
		{Rect: RectF{X: 5, Y: 0, W: 30, H: 10}, Masked: true},   // above the strip: stays
		{Rect: RectF{X: 5, Y: 22, W: 30, H: 10}, Masked: true},  // inside: goes
		{Rect: RectF{X: 5, Y: 35, W: 30, H: 10}, Masked: true},  // straddles the end: trimmed
		{Rect: RectF{X: 5, Y: 250, W: 30, H: 10}, Masked: true}, // below: moves up by 20
	}
	d.ApplyStripCrop(false, 20, 40)
	want := []RectF{{X: 5, Y: 0, W: 30, H: 10}, {X: 5, Y: 20, W: 30, H: 5}, {X: 5, Y: 230, W: 30, H: 10}}
	if len(d.AutoTargets) != len(want) {
		t.Fatalf("targets after the cut = %+v, want %d", d.AutoTargets, len(want))
	}
	for i, w := range want {
		if got := d.AutoTargets[i].Rect; got != w || !d.AutoTargets[i].Masked {
			t.Errorf("target %d = %+v (masked %v), want %+v masked", i, got, d.AutoTargets[i].Masked, w)
		}
	}

	d = NewDocument()
	d.AutoTargets = []AutoMosaicTarget{{Rect: RectF{X: 60, Y: 5, W: 10, H: 10}}}
	d.ApplyStripCrop(true, 10, 50)
	if got := d.AutoTargets[0].Rect; got.X != 20 || got.W != 10 {
		t.Errorf("vertical cut left the target at %+v, want X=20", got)
	}
}

// Undo marks stay unique past the 128-step history cap, where UndoLen stops changing.
func TestUndoMarkChangesPastTheCap(t *testing.T) {
	d := NewDocument()
	if d.UndoMark() != 0 || d.RedoMark() != 0 {
		t.Fatal("a fresh document has undo marks")
	}
	seen := map[uint64]bool{}
	for i := 0; i < 140; i++ {
		d.SaveUndo()
		m := d.UndoMark()
		if m == 0 || seen[m] {
			t.Fatalf("step %d: mark %d is not new", i, m)
		}
		seen[m] = true
	}
	top := d.UndoMark()
	d.Undo()
	if d.UndoMark() == top || d.RedoMark() == 0 {
		t.Error("undo did not move the marks")
	}
}

// A strip crop undoes as one step with its image, keeps the history before it, and redoes;
// a new edit after undoing the crop drops the crop's redo.
func TestImageHistoryUndoesCropsWithTheirAnnotations(t *testing.T) {
	d := NewDocument()
	orig := image.NewNRGBA(image.Rect(0, 0, 40, 60))
	for i := 0; i < 5; i++ {
		d.Add(&Item{Tool: ToolSerial, Start: Pt{X: 10, Y: 50}, SerialSize: 8})
	}
	var h ImageHistory
	cropped := StripCropNRGBA(orig, false, 10, 30)
	d.SaveUndo()
	d.ApplyStripCrop(false, 10, 30)
	h.Replaced(d, orig)
	cur := cropped

	cur, changed, ok := h.Undo(d, cur)
	if !ok || !changed || cur != orig || d.Items[0].Start.Y != 50 {
		t.Fatalf("undoing the crop: image %v changed=%v, item Y %v", cur.Bounds(), changed, d.Items[0].Start.Y)
	}
	// The five annotations before the crop can still be undone one by one.
	for i := 0; i < 5; i++ {
		if _, changed, ok := h.Undo(d, cur); !ok || changed {
			t.Fatalf("undo %d of the earlier annotations: ok=%v imageChanged=%v", i, ok, changed)
		}
	}
	if len(d.Items) != 0 {
		t.Fatalf("%d annotations left after undoing them all", len(d.Items))
	}
	for i := 0; i < 5; i++ {
		h.Redo(d, cur)
	}
	cur, changed, ok = h.Redo(d, cur)
	if !ok || !changed || cur != cropped || d.Items[0].Start.Y != 30 {
		t.Fatalf("redoing the crop: image %v changed=%v, item Y %v", cur.Bounds(), changed, d.Items[0].Start.Y)
	}

	// Undo the crop, then draw: the crop can no longer be redone.
	cur, _, _ = h.Undo(d, cur)
	d.Add(&Item{Tool: ToolSerial, Start: Pt{X: 1, Y: 1}, SerialSize: 8})
	if _, changed, _ := h.Redo(d, cur); changed {
		t.Error("a new annotation after undoing the crop still let the crop be redone")
	}
}

// A dashed pencil stroke is drawn with gaps, with or without speed pressure.
func TestDashedPencilKeepsItsGaps(t *testing.T) {
	for _, pressure := range []bool{false, true} {
		base := image.NewNRGBA(image.Rect(0, 0, 200, 20))
		for i := range base.Pix {
			base.Pix[i] = 255
		}
		d := NewDocument()
		pts := []Pt{{10, 10}, {60, 10}, {110, 10}, {190, 10}}
		d.Add(&Item{Tool: ToolPencil, Points: pts, Dash: DashDashed, StrokeWidth: 2,
			SpeedPressure: pressure, PointWidths: []float32{2, 2, 2, 2},
			Color: Color{A: 255}})
		out := Composite(base, d, RenderOptions{})
		ink, gaps := 0, 0
		for x := 12; x < 188; x++ {
			if out.NRGBAAt(x, 10).R < 128 {
				ink++
			} else {
				gaps++
			}
		}
		if ink == 0 || gaps < 20 {
			t.Fatalf("pressure=%v: %d inked and %d blank pixels along the stroke, want dashes", pressure, ink, gaps)
		}
	}
}
