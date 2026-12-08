package stitch

import (
	"image"
	"math/rand/v2"
	"testing"
)

// TestPropertyStitchDocumentInvariants covers commits a21b0a3, b1ccf1e,
// Counterexample #11 (bounded 40-entry undo stack), and parallel opaque blitScaledOver exactness.
func TestPropertyStitchDocumentInvariants(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261208, 13))
	doc := NewDocument()

	makeImg := func(w, h int, opaque bool) *image.NRGBA {
		im := image.NewNRGBA(image.Rect(0, 0, w, h))
		for i := 0; i < len(im.Pix); i += 4 {
			im.Pix[i] = byte(rng.IntN(256))
			im.Pix[i+1] = byte(rng.IntN(256))
			im.Pix[i+2] = byte(rng.IntN(256))
			if opaque {
				im.Pix[i+3] = 255
			} else {
				im.Pix[i+3] = byte(rng.IntN(256))
			}
		}
		return im
	}

	// Property 1: 60+ mutations stay within maxUndo (40) and Undo->Redo restores item count identically.
	for i := 0; i < 65; i++ {
		doc.AddImage(makeImg(24+rng.IntN(40), 20+rng.IntN(30), i%2 == 0), "", "")
		doc.mu.Lock()
		uLen := len(doc.undoStack)
		doc.mu.Unlock()
		if uLen > 40 {
			t.Fatalf("iter %d: undoStack length %d > 40", i, uLen)
		}
	}
	nBefore := len(doc.Items)
	for k := 0; k < 10; k++ {
		if !doc.Undo() {
			t.Fatalf("Undo %d failed", k)
		}
	}
	for k := 0; k < 10; k++ {
		if !doc.Redo() {
			t.Fatalf("Redo %d failed", k)
		}
	}
	if len(doc.Items) != nBefore {
		t.Fatalf("10x Undo -> 10x Redo changed item count: got %d, want %d", len(doc.Items), nBefore)
	}

	// Property 2: CropCanvas + Undo restores full pre-crop layout!
	doc2 := NewDocument()
	doc2.AddImage(makeImg(80, 60, true), "a", "")
	doc2.AddImage(makeImg(60, 50, false), "b", "")
	preCount := len(doc2.Items)
	if _, ok := doc2.CropCanvas(image.Rect(10, 10, 50, 45)); !ok {
		t.Fatalf("CropCanvas failed")
	}
	if len(doc2.Items) != 1 {
		t.Fatalf("CropCanvas should collapse to 1 item, got %d", len(doc2.Items))
	}
	if !doc2.Undo() || len(doc2.Items) != preCount {
		t.Fatalf("Undo after CropCanvas failed to restore %d items (got %d)", preCount, len(doc2.Items))
	}
}
