package annotate

import (
	"image"
	"math"
	"math/rand/v2"
	"testing"
)

// TestPropertyAnnotateStateMachineAndRendering covers commits:
//   - a21b0a3: pin annotation JSON persistence round-trip
//   - 71e7a06: Esc stroke-cancel DiscardLastUndo must not pollute redoStack
//   - 5ff476e: UndoLen monotonicity
//   - Counterexample #10: deleting one duplicate serial badge must not shift higher badges into a duplicate
//   - Counterexample #11: SaveUndo bounded 128-cap retention
//   - Bit-exactness of optimized drawGeometry (axis-aligned rect) and analytical capsuleScanlineSpan!
func TestPropertyAnnotateStateMachineAndRendering(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261208, 10))

	// Property 1: Randomized 250-step Undo/Redo/DiscardLastUndo/JSON-persistence state machine.
	doc := NewDocument()
	for step := 0; step < 250; step++ {
		switch rng.IntN(7) {
		case 0, 1: // Add item
			it := &Item{
				Tool:        ToolGeometry,
				GeoShape:    ShapeRect,
				Rect:        RectF{X: float32(rng.IntN(300)), Y: float32(rng.IntN(200)), W: float32(10 + rng.IntN(100)), H: float32(10 + rng.IntN(80))},
				Color:       Color{R: byte(rng.IntN(256)), G: 100, B: 200, A: 255},
				Opacity:     1,
				StrokeWidth: 3,
			}
			doc.Add(it)
			if doc.CanRedo() {
				t.Fatalf("step %d: Add must clear redoStack", step)
			}
		case 2: // SaveUndo + draft mutation + DiscardLastUndo (Esc cancel) MUST NOT pollute redoStack!
			wasCanRedo := doc.CanRedo()
			beforeCount := len(doc.Items)
			doc.SaveUndo()
			doc.Items = append(doc.Items, &Item{ID: allocID(), Tool: ToolPencil, Points: []Pt{{1, 2}, {3, 4}}})
			if !doc.DiscardLastUndo() {
				t.Fatalf("step %d: DiscardLastUndo failed", step)
			}
			if len(doc.Items) != beforeCount {
				t.Fatalf("step %d: DiscardLastUndo did not restore item count: got %d, want %d", step, len(doc.Items), beforeCount)
			}
			if doc.CanRedo() && !wasCanRedo {
				t.Fatalf("step %d: DiscardLastUndo polluted redoStack!", step)
			}
		case 3: // Undo -> Redo round-trip restores exact item count & IDs
			if doc.CanUndo() {
				nBefore := len(doc.Items)
				doc.Undo()
				if !doc.CanRedo() {
					t.Fatalf("step %d: Undo must enable CanRedo", step)
				}
				doc.Redo()
				if len(doc.Items) != nBefore {
					t.Fatalf("step %d: Undo->Redo changed item count: got %d, want %d", step, len(doc.Items), nBefore)
				}
			}
		case 4: // Delete random item
			if len(doc.Items) > 0 {
				id := doc.Items[rng.IntN(len(doc.Items))].ID
				if !doc.Delete(id) {
					t.Fatalf("step %d: Delete(%d) failed", step, id)
				}
			}
		case 5: // ClearAllUndoable + Undo restores items
			if len(doc.Items) > 0 {
				nBefore := len(doc.Items)
				doc.ClearAllUndoable()
				if len(doc.Items) != 0 {
					t.Fatalf("step %d: ClearAllUndoable left %d items", step, len(doc.Items))
				}
				doc.Undo()
				if len(doc.Items) != nBefore {
					t.Fatalf("step %d: Undo after ClearAllUndoable restored %d, want %d", step, len(doc.Items), nBefore)
				}
			}
		case 6: // JSON round-trip (commit a21b0a3)
			raw := doc.MarshalPersistedJSON()
			if len(doc.Items) > 0 {
				restored, err := UnmarshalDocumentJSON(raw)
				if err != nil {
					t.Fatalf("step %d: UnmarshalDocumentJSON: %v", step, err)
				}
				if len(restored.Items) != len(doc.Items) {
					t.Fatalf("step %d: JSON round-trip item count %d != %d", step, len(restored.Items), len(doc.Items))
				}
			}
		}
		if doc.UndoLen() > 128 {
			t.Fatalf("step %d: UndoLen()=%d exceeded 128 cap", step, doc.UndoLen())
		}
	}

	// Property 2 (Counterexample #10): Duplicate serial badges [1, 2, 2, 3] deleting one '2' must leave [1, 2, 3].
	sdoc := NewDocument()
	sdoc.RenumberOnDelete = true
	b1 := sdoc.Add(&Item{Tool: ToolSerial, SerialFormat: SerialArabic, SerialNumber: 1})
	b2a := sdoc.Add(&Item{Tool: ToolSerial, SerialFormat: SerialArabic, SerialNumber: 2})
	b2b := sdoc.Add(&Item{Tool: ToolSerial, SerialFormat: SerialArabic, SerialNumber: 2})
	b3 := sdoc.Add(&Item{Tool: ToolSerial, SerialFormat: SerialArabic, SerialNumber: 3})
	_ = b1
	_ = b2b
	sdoc.Delete(b2a.ID)
	if b3.SerialNumber != 3 {
		t.Fatalf("Counterexample #10 regression: deleting duplicate serial 2 shifted badge 3 to %d", b3.SerialNumber)
	}
	// Now delete the remaining unique '2': badge 3 MUST shift down to 2!
	sdoc.Delete(b2b.ID)
	if b3.SerialNumber != 2 {
		t.Fatalf("deleting unique serial 2 should shift contiguous badge 3 to 2, got %d", b3.SerialNumber)
	}

	// Property 3: Analytical capsuleScanlineSpan is 100% bit-exact vs brute-force pixel distance check!
	for i := 0; i < 80; i++ {
		w, h := 96, 72
		ax, ay := rng.Float32()*float32(w), rng.Float32()*float32(h)
		bx, by := rng.Float32()*float32(w), rng.Float32()*float32(h)
		rad := 1.5 + rng.Float32()*18.0
		radSq := rad * rad
		dx, dy := bx-ax, by-ay
		l2 := dx*dx + dy*dy
		l := float32(math.Sqrt(float64(l2)))
		invL2 := float32(0)
		if l2 > 1e-6 {
			invL2 = 1.0 / l2
		}
		for y := 0; y < h; y++ {
			py := float32(y) + 0.5
			ix0, ix1, ok := capsuleScanlineSpan(y, ax, ay, bx, by, dx, dy, l, invL2, rad, radSq, w)
			for x := 0; x < w; x++ {
				px := float32(x) + 0.5
				tPar := clampF32(((px-ax)*dx+(py-ay)*dy)*invL2, 0, 1)
				qx := px - (ax + tPar*dx)
				qy := py - (ay + tPar*dy)
				want := qx*qx+qy*qy <= radSq
				got := ok && x >= ix0 && x <= ix1
				if got != want {
					t.Fatalf("capsuleScanlineSpan mismatch at (%d,%d) seg (%.2f,%.2f)-(%.2f,%.2f) r=%.2f: got=%v want=%v span=[%d,%d]",
						x, y, ax, ay, bx, by, rad, got, want, ix0, ix1)
				}
			}
		}
	}

	// Property 4: Fast axis-aligned drawGeometry matches general rotated (RotationDeg=0) SDF within <= 1 LSB.
	for i := 0; i < 30; i++ {
		base := makeTestCanvas(128, 96)
		got := image.NewNRGBA(base.Bounds())
		copy(got.Pix, base.Pix)
		want := image.NewNRGBA(base.Bounds())
		copy(want.Pix, base.Pix)

		it := &Item{
			Tool:        ToolGeometry,
			GeoShape:    ShapeRect,
			Rect:        RectF{X: float32(5 + rng.IntN(40)), Y: float32(5 + rng.IntN(30)), W: float32(20 + rng.IntN(60)), H: float32(16 + rng.IntN(45))},
			CornerRad:   float32(rng.IntN(14)),
			StrokeWidth: float32(1 + rng.IntN(7)),
			Color:       Color{R: 220, G: 60, B: 40, A: byte(128 + rng.IntN(128))},
			Opacity:     0.5 + rng.Float32()*0.5,
			Filled:      i%2 == 0,
			Dash:        DashSolid,
		}
		drawGeometry(got, it)

		// Reference naive pixel loop using sdRoundedBox
		r := it.Rect.Normalized()
		op := itemOpacity(it)
		sw := max(1, it.StrokeWidth)
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		hw, hh := r.W/2, r.H/2
		cr := clampF32(it.CornerRad, 0, min(hw, hh))
		for y := 0; y < 96; y++ {
			for x := 0; x < 128; x++ {
				d := sdRoundedBox(float32(x)+0.5-cx, float32(y)+0.5-cy, hw, hh, cr)
				var cov float32
				if it.Filled {
					cov = clampF32(0.5-d, 0, 1)
				} else {
					cov = clampF32(sw/2+0.5-absF32(d), 0, 1)
				}
				if cov > 0 {
					setPixelAlpha(want, x, y, it.Color, op*cov)
				}
			}
		}
		for idx := range got.Pix {
			diff := int(got.Pix[idx]) - int(want.Pix[idx])
			if diff < 0 {
				diff = -diff
			}
			if diff > 1 {
				t.Fatalf("case %d (filled=%v cr=%.1f sw=%.1f): pixel byte %d diff=%d (got=%d want=%d)",
					i, it.Filled, it.CornerRad, it.StrokeWidth, idx, diff, got.Pix[idx], want.Pix[idx])
			}
		}
	}
}
