package stitch

import (
	"image"
	"image/color"
	"path/filepath"
	"testing"

	"SnipGlyph/internal/annotate"
)

func solidImg(w, h int, c color.NRGBA) *image.NRGBA {
	im := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			im.SetNRGBA(x, y, c)
		}
	}
	return im
}

func TestVerticalHorizontalPerGapAndMargins(t *testing.T) {
	doc := NewDocument()
	doc.SetUniformGap(10, true)
	doc.SetMargin(Margin{Uniform: false, Top: 5, Right: 15, Bottom: 20, Left: 10})
	doc.SetBackground(BgWhite, color.NRGBA{255, 255, 255, 255})

	doc.AddImage(solidImg(100, 50, color.NRGBA{220, 40, 40, 255}), "A", "")
	doc.AddImage(solidImg(140, 60, color.NRGBA{40, 180, 40, 255}), "B", "")
	doc.AddImage(solidImg(80, 40, color.NRGBA{40, 80, 220, 255}), "C", "")

	// Override gap 0 (between A and B) to 25 px while gap 1 stays 10 px.
	doc.SetPerGap(0, 25)
	caps := doc.Capabilities()
	// Width = max(100,140,80) + left(10) + right(15) = 165
	// Height = top(5) + 50 + 25 + 60 + 10 + 40 + bottom(20) = 210
	if caps.Width != 165 || caps.Height != 210 {
		t.Fatalf("vertical bounds: got %dx%d want 165x210", caps.Width, caps.Height)
	}
	if !caps.CanCopyEdit || !caps.CanJPG {
		t.Fatalf("expected CanCopyEdit and CanJPG true, got %+v", caps)
	}

	out, err := doc.Render()
	if err != nil {
		t.Fatalf("Render vertical failed: %v", err)
	}
	if out.Bounds().Dx() != 165 || out.Bounds().Dy() != 210 {
		t.Fatalf("rendered bounds mismatch: %v", out.Bounds())
	}

	// Verify layout switch clears undo stack.
	if !doc.CanUndo() {
		t.Fatalf("expected undo stack non-empty before layout switch")
	}
	doc.SetLayout(LayoutHorizontal)
	if doc.CanUndo() {
		t.Fatalf("switching layout must clear undo stack")
	}
	// Horizontal width = left(10) + 100 + 25 + 140 + 10 + 80 + right(15) = 380
	// Horizontal height = top(5) + max(50,60,40) + bottom(20) = 85
	capsH := doc.Capabilities()
	if capsH.Width != 380 || capsH.Height != 85 {
		t.Fatalf("horizontal bounds: got %dx%d want 380x85", capsH.Width, capsH.Height)
	}
}

func TestFreeformSnapAlignDistributeAndGrid(t *testing.T) {
	doc := NewDocument()
	doc.SetLayout(LayoutFree)
	a := doc.AddImage(solidImg(100, 100, color.NRGBA{200, 50, 50, 255}), "A", "")
	b := doc.AddImage(solidImg(100, 100, color.NRGBA{50, 200, 50, 255}), "B", "")
	c := doc.AddImage(solidImg(100, 100, color.NRGBA{50, 50, 200, 255}), "C", "")

	a.X, a.Y = 20, 20
	b.X, b.Y = 200, 20
	c.X, c.Y = 400, 20

	// Drag B close to A's left edge (x=23, within 6px tolerance) -> snaps to x=20 with a Vertical guide!
	guides := doc.DragFreeItem(b.ID, 23, 150, false)
	if len(guides) == 0 || b.X != 20 {
		t.Fatalf("expected snap to x=20 with guide, got x=%.1f guides=%+v", b.X, guides)
	}

	// Drag B with Ctrl (disableSnap=true) -> stays at exact 23 with no guides!
	guidesOff := doc.DragFreeItem(b.ID, 23, 150, true)
	if len(guidesOff) != 0 || b.X != 23 {
		t.Fatalf("expected snap disabled at x=23, got x=%.1f guides=%+v", b.X, guidesOff)
	}

	// Select all 3 and test AlignTop + DistributeHorizontal.
	a.X, a.Y = 10, 10
	b.X, b.Y = 120, 40
	c.X, c.Y = 410, 90
	a.Selected, b.Selected, c.Selected = true, true, true
	if !doc.AlignSelected(FreeAlignTop) {
		t.Fatalf("AlignSelected failed")
	}
	if b.Y != 10 || c.Y != 10 {
		t.Fatalf("expected all Y=10 after AlignTop, got %.1f %.1f %.1f", a.Y, b.Y, c.Y)
	}
	if !doc.DistributeSelected(true) {
		t.Fatalf("DistributeSelected failed")
	}
	// Span 10..510 = 500, total widths = 300, equal gaps = 100 -> X = 10, 210, 410!
	if b.X != 210 {
		t.Fatalf("expected middle item X=210 after distribute, got %.1f", b.X)
	}

	// AutoArrangeGrid
	doc.AutoArrangeGrid(2, 16)
	if c.Y <= a.Y+a.Height {
		t.Fatalf("expected 3rd item placed on row 2 in 2-col grid, got c.Y=%.1f", c.Y)
	}
}

func TestAutoEdgeColorAndExportLimitsAndRecovery(t *testing.T) {
	doc := NewDocument()
	// Dark IDE screenshot border (#1E1E2E)
	darkBorder := color.NRGBA{30, 30, 46, 255}
	doc.AddImage(solidImg(120, 80, darkBorder), "IDE", "")
	doc.SetBackground(BgAutoEdge, color.NRGBA{})
	bg := doc.ResolvedBackground()
	if bg.R < 26 || bg.R > 34 || bg.B < 42 || bg.B > 50 {
		t.Fatalf("expected auto edge color near (30,30,46), got %+v", bg)
	}

	// Transparent background disables JPG export.
	doc.SetBackground(BgTransparent, color.NRGBA{})
	if caps := doc.Capabilities(); caps.CanJPG || !caps.HasAlpha {
		t.Fatalf("transparent background must disable JPG, got %+v", caps)
	}

	// Huge fixed width (>29,000) switches to save-only mode; (>65,000) also disables JPG.
	doc.SetBackground(BgWhite, color.NRGBA{255, 255, 255, 255})
	doc.SetFixedSize(30000, 0, false)
	if caps := doc.Capabilities(); caps.CanCopyEdit || !caps.CanJPG {
		t.Fatalf("30,000 px opaque should be save-only with JPG allowed, got %+v", caps)
	}
	doc.SetFixedSize(70000, 0, false)
	if caps := doc.Capabilities(); caps.CanCopyEdit || caps.CanJPG {
		t.Fatalf("70,000 px must disable both Copy/Edit and JPG, got %+v", caps)
	}

	// Crash recovery persistence round-trip.
	doc.SetFixedSize(0, 0, true)
	doc.SetUniformGap(12, true)
	recDir := t.TempDir()
	if err := doc.SaveRecoveryState(recDir); err != nil {
		t.Fatalf("SaveRecoveryState failed: %v", err)
	}
	if !HasRecoveryState(recDir) {
		t.Fatalf("HasRecoveryState returned false")
	}
	restored, err := LoadRecoveryState(recDir)
	if err != nil {
		t.Fatalf("LoadRecoveryState failed: %v", err)
	}
	if len(restored.Items) != 1 || restored.UniformGap != 12 {
		t.Fatalf("restored mismatch: items=%d gap=%d", len(restored.Items), restored.UniformGap)
	}
	ClearRecoveryState(recDir)
	if HasRecoveryState(recDir) {
		t.Fatalf("ClearRecoveryState did not remove state")
	}
}

func TestCropTransformAndWorkbenchAnnotations(t *testing.T) {
	v := NewWorkbenchView(WorkbenchOptions{}, nil)
	defer v.Release()

	v.AddImages(solidImg(120, 80, color.NRGBA{220, 40, 40, 255}))
	if caps := v.Document().Capabilities(); caps.Width != 120 || caps.Height != 80 {
		t.Fatalf("initial bounds: got %dx%d want 120x80", caps.Width, caps.Height)
	}

	// Add an annotation directly inside the Image Workbench and verify RenderFinal composites it.
	v.AnnotDocument().Add(&annotate.Item{
		Tool:        annotate.ToolGeometry,
		GeoShape:    annotate.ShapeRect,
		Filled:      true,
		Color:       annotate.Color{R: 10, G: 200, B: 60, A: 255},
		Opacity:     1,
		StrokeWidth: 2,
		Rect:        annotate.RectF{X: 30, Y: 20, W: 40, H: 30},
	})
	v.pushHistory(wbUndoAnnot)

	comp, err := v.RenderFinal()
	if err != nil || comp == nil {
		t.Fatalf("RenderFinal failed: %v", err)
	}
	gotPx := comp.NRGBAAt(45, 35)
	if gotPx.G < 180 || gotPx.R > 40 {
		t.Fatalf("expected green filled annotation pixel at (45,35), got %+v", gotPx)
	}

	// Crop canvas to (20, 10)-(80, 60) -> 60x50, shifting annotation (30,20) -> (10,10)!
	if !v.ApplyCrop(image.Rect(20, 10, 80, 60)) {
		t.Fatalf("ApplyCrop failed")
	}
	croppedOut, err := v.RenderFinal()
	if err != nil || croppedOut.Bounds().Dx() != 60 || croppedOut.Bounds().Dy() != 50 {
		t.Fatalf("cropped bounds mismatch: %v err=%v", croppedOut.Bounds(), err)
	}
	shiftedPx := croppedOut.NRGBAAt(25, 25)
	if shiftedPx.G < 180 {
		t.Fatalf("expected translated green annotation pixel at (25,25) after crop, got %+v", shiftedPx)
	}

	// Undo crop restores both 120x80 image and annotation at (45,35)!
	if !v.Undo() {
		t.Fatalf("Undo crop failed")
	}
	if caps := v.Document().Capabilities(); caps.Width != 120 || caps.Height != 80 {
		t.Fatalf("after undo crop: got %dx%d want 120x80", caps.Width, caps.Height)
	}

	// Rotate 90° CW -> 80x120, then Undo -> 120x80!
	if !v.Document().TransformCanvasOrSelected(TransformRotateCW) {
		t.Fatalf("TransformRotateCW failed")
	}
	if caps := v.Document().Capabilities(); caps.Width != 80 || caps.Height != 120 {
		t.Fatalf("after rotate CW: got %dx%d want 80x120", caps.Width, caps.Height)
	}
	if !v.Document().Undo() {
		t.Fatalf("Document.Undo rotate failed")
	}
	if caps := v.Document().Capabilities(); caps.Width != 120 || caps.Height != 80 {
		t.Fatalf("after undo rotate: got %dx%d want 120x80", caps.Width, caps.Height)
	}
}

func TestRotateUndoRedoInvalidatesRecoveryAndItemImageIdentity(t *testing.T) {
	recDir := filepath.Join(t.TempDir(), "stitch_rec_rot")
	doc := NewDocument()
	orig := solidImg(16, 8, color.NRGBA{40, 120, 230, 255})
	orig.SetNRGBA(15, 0, color.NRGBA{255, 20, 20, 255})
	it := doc.AddImage(orig, "wide", "")
	origID, origRev, origPtr := it.ID, it.Rev, it.Image

	if err := doc.SaveRecoveryState(recDir); err != nil {
		t.Fatalf("initial SaveRecoveryState: %v", err)
	}

	// Rotate 90° CW in place: ID stays 1, Rev bumps, Image pointer changes, dimensions become 8x16!
	if !doc.TransformCanvasOrSelected(TransformRotateCW) {
		t.Fatalf("TransformRotateCW failed")
	}
	if doc.Items[0].ID != origID {
		t.Fatalf("expected item ID %d preserved, got %d", origID, doc.Items[0].ID)
	}
	if doc.Items[0].Rev == origRev || doc.Items[0].Image == origPtr {
		t.Fatalf("expected bumped Rev and new *image.NRGBA pointer after rotate")
	}
	if err := doc.SaveRecoveryState(recDir); err != nil {
		t.Fatalf("rotated SaveRecoveryState: %v", err)
	}

	restoredRot, err := LoadRecoveryState(recDir)
	if err != nil {
		t.Fatalf("LoadRecoveryState after rotate: %v", err)
	}
	if len(restoredRot.Items) != 1 {
		t.Fatalf("expected 1 restored item, got %d", len(restoredRot.Items))
	}
	gotB := restoredRot.Items[0].Image.Bounds()
	if gotB.Dx() != 8 || gotB.Dy() != 16 {
		t.Fatalf("expected rotated recovery PNG 8x16, got %dx%d", gotB.Dx(), gotB.Dy())
	}

	// Undo back to 16x8 and persist recovery -> recovery must now reload 16x8!
	if !doc.Undo() {
		t.Fatalf("Undo failed")
	}
	if err := doc.SaveRecoveryState(recDir); err != nil {
		t.Fatalf("undone SaveRecoveryState: %v", err)
	}
	restoredUndo, err := LoadRecoveryState(recDir)
	if err != nil {
		t.Fatalf("LoadRecoveryState after undo: %v", err)
	}
	undoB := restoredUndo.Items[0].Image.Bounds()
	if undoB.Dx() != 16 || undoB.Dy() != 8 {
		t.Fatalf("expected undone recovery PNG 16x8, got %dx%d", undoB.Dx(), undoB.Dy())
	}
}
