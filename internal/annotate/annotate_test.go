package annotate

import (
	"image"
	"testing"
	"time"
)

func TestDocumentLifecycleSerialRenumberAndAltCopy(t *testing.T) {
	d := NewDocument()

	// Add serials 1, 2, 3, and 5 (gap before 5).
	s1 := d.Add(&Item{Tool: ToolSerial, SerialFormat: SerialArabic, SerialNumber: 1, Start: Pt{20, 20}})
	s2 := d.Add(&Item{Tool: ToolSerial, SerialFormat: SerialArabic, SerialNumber: 2, Start: Pt{50, 20}})
	s3 := d.Add(&Item{Tool: ToolSerial, SerialFormat: SerialArabic, SerialNumber: 3, Start: Pt{80, 20}})
	s5 := d.Add(&Item{Tool: ToolSerial, SerialFormat: SerialArabic, SerialNumber: 5, Start: Pt{110, 20}})
	_ = s1

	// Delete #2 -> #3 shifts down to #2, #5 stays #5 (stops at gap!).
	if !d.Delete(s2.ID) {
		t.Fatal("delete failed")
	}
	if d.Find(s3.ID).SerialNumber != 2 {
		t.Fatalf("expected s3 renumbered to 2, got %d", d.Find(s3.ID).SerialNumber)
	}
	if d.Find(s5.ID).SerialNumber != 5 {
		t.Fatalf("expected s5 untouched at 5, got %d", d.Find(s5.ID).SerialNumber)
	}

	// Undo restores #2 and #3 back.
	if !d.Undo() || d.Find(s2.ID) == nil || d.Find(s3.ID).SerialNumber != 3 {
		t.Fatalf("undo did not restore serials")
	}

	// Alt+Drag duplicate serial -> receives max(same fmt) + 1 = 6.
	dup := d.DuplicateAltDrag(s2.ID, 30, 30)
	if dup == nil || dup.SerialNumber != 6 {
		t.Fatalf("expected Alt+Drag duplicate serial=6, got %+v", dup)
	}

	// Format checks for all 5 numbering systems.
	if FormatSerialLabel(SerialRoman, 4) != "IV" ||
		FormatSerialLabel(SerialLowerAlpha, 2) != "b" ||
		FormatSerialLabel(SerialUpperAlpha, 27) != "AA" ||
		FormatSerialLabel(SerialChinese, 12) != "十二" {
		t.Fatalf("serial formatting mismatch")
	}

	// ClearAll wipes items AND undo stack.
	d.ClearAll()
	if len(d.Items) != 0 || d.CanUndo() || d.CanRedo() {
		t.Fatalf("ClearAll must wipe items and undo/redo history")
	}
}

func TestAutoMosaicPIIAndSyncToggle(t *testing.T) {
	boxes := []TextBox{
		{Text: "138-1234-5678", Rect: RectF{10, 10, 100, 20}},
		{Text: "alice@example.com", Rect: RectF{10, 40, 140, 20}},
		{Text: "192.168.1.42", Rect: RectF{10, 70, 90, 20}},
		{Text: "https://example.com/docs", Rect: RectF{10, 100, 160, 20}},
		{Text: "@alioth_dev", Rect: RectF{10, 130, 90, 20}},
		{Text: "@alioth_dev", Rect: RectF{10, 160, 90, 20}},
		{Text: "ordinary text", Rect: RectF{10, 190, 90, 20}},
	}
	d := NewDocument()
	d.AutoTargets = DetectPIITargets(boxes, []CodeBox{{Text: "https://qr", Rect: RectF{200, 10, 50, 50}}}, true)
	if len(d.AutoTargets) != 8 {
		t.Fatalf("got %d targets, want 8", len(d.AutoTargets))
	}
	// Ordinary text should NOT be auto-masked; all PII + QR should be masked.
	if d.AutoTargets[7].Masked {
		t.Fatal("ordinary text must not be auto-masked")
	}
	for i := 0; i < 7; i++ {
		if !d.AutoTargets[i].Masked {
			t.Fatalf("expected PII target %d (%s) auto-masked", i, d.AutoTargets[i].Category)
		}
	}

	// Sync toggle unmasks both @alioth_dev occurrences together (indices 5 & 6).
	d.ToggleAutoTarget(5)
	if d.AutoTargets[5].Masked || d.AutoTargets[6].Masked {
		t.Fatalf("expected sync toggle to unmask duplicate nickname")
	}
}

func TestCompositeAll13Tools(t *testing.T) {
	base := image.NewNRGBA(image.Rect(0, 0, 240, 180))
	for y := 0; y < 180; y++ {
		for x := 0; x < 240; x++ {
			base.SetNRGBA(x, y, Color{R: 240, G: 240, B: 240, A: 255})
		}
	}

	d := NewDocument()
	// 1. Geometry: rounded rect + annular sector ellipse
	d.Add(&Item{Tool: ToolGeometry, GeoShape: ShapeRect, Rect: RectF{10, 10, 50, 30}, CornerRad: 6, StrokeWidth: 3, Color: Color{R: 230, G: 40, B: 40, A: 255}})
	d.Add(&Item{Tool: ToolGeometry, GeoShape: ShapeEllipse, Rect: RectF{70, 10, 40, 40}, Filled: true, StartAngle: 0, SweepAngle: 270, InnerRatio: 0.4, Color: Color{R: 4, G: 133, B: 247, A: 255}})
	// 2. Curved Arrow
	d.Add(&Item{Tool: ToolArrow, Start: Pt{120, 20}, End: Pt{200, 40}, HasBend: true, BendPt: Pt{160, 5}, ArrowShape: ArrowStraight, StrokeWidth: 3, Color: Color{R: 230, G: 40, B: 40, A: 255}})
	// 3. Wavy Broken-line
	d.Add(&Item{Tool: ToolBrokenLine, Points: []Pt{{10, 60}, {60, 60}, {90, 80}}, Dash: DashWavy, EndMarker: MarkerArrow, StrokeWidth: 2, Color: Color{R: 34, G: 180, B: 75, A: 255}})
	// 4. Pencil
	d.Add(&Item{Tool: ToolPencil, Points: []Pt{{10, 90}, {25, 95}, {40, 90}}, SmoothStroke: true, StrokeWidth: 2, Color: Color{R: 20, G: 20, B: 20, A: 255}})
	// 5. Multiply Highlighter
	d.Add(&Item{Tool: ToolHighlighter, HighlighterMode: HighlighterRect, Blend: BlendMultiply, Rect: RectF{10, 100, 80, 16}, Color: Color{R: 255, G: 238, B: 51, A: 255}})
	// 6. Mosaic Solid Fill
	d.Add(&Item{Tool: ToolMosaic, Rect: RectF{100, 60, 40, 20}, MosaicMode: MosaicSolidFill, Color: Color{R: 0, G: 0, B: 0, A: 255}})
	// 7. Non-destructive Rect Eraser over top-left half of mosaic
	er := d.Add(&Item{Tool: ToolEraser, Rect: RectF{100, 60, 20, 20}})
	// 8. Magnifier
	d.Add(&Item{Tool: ToolMagnifier, MagShape: ShapeEllipse, Rect: RectF{15, 15, 20, 20}, MagZoom: 2.0, LensCenter: Pt{180, 120}, MagConnector: ConnectorDotLine, MagEraseMarks: true, MagAntiAlias: true, Color: Color{R: 4, G: 133, B: 247, A: 255}})
	// 9. Spotlight
	d.Add(&Item{Tool: ToolSpotlight, GeoShape: ShapeRect, Rect: RectF{10, 10, 120, 90}, CornerRad: 4})
	// 10. Watermark
	wm := DefaultWatermarkSpec()
	wm.Text = "CONFIDENTIAL $yyyy-MM-dd$"
	d.Watermark = &wm

	out := Composite(base, d, RenderOptions{IncludeWatermark: true, Now: time.Date(2026, 12, 7, 12, 0, 0, 0, time.Local)})
	// Eraser restored base gray (240,240,240) at (105,65) inside spotlight.
	pxErased := out.NRGBAAt(105, 65)
	if pxErased.R != 240 || pxErased.G != 240 || pxErased.B != 240 {
		t.Fatalf("expected non-destructive rect eraser to restore base pixel (240,240,240), got %v", pxErased)
	}
	// Right half of mosaic (130,65) outside spotlight? Wait spotlight covers x=10..130, y=10..100 -> (125,65) is black solid mosaic!
	pxMos := out.NRGBAAt(125, 65)
	if pxMos.R > 20 || pxMos.G > 20 || pxMos.B > 20 {
		t.Fatalf("expected solid-fill mosaic dark at (125,65), got %v", pxMos)
	}
	// Deleting non-destructive eraser restores solid-fill mosaic underneath!
	d.RectEraserReEdit = true
	d.Delete(er.ID)
	out2 := Composite(base, d, RenderOptions{IncludeWatermark: false})
	pxRestored := out2.NRGBAAt(105, 65)
	if pxRestored.R > 20 {
		t.Fatalf("expected deleting rect eraser to reveal mosaic underneath, got %v", pxRestored)
	}
	// Exterior outside spotlight (e.g., 220, 160) should be dimmed by 70% black (< 90).
	pxDim := out2.NRGBAAt(220, 160)
	if pxDim.R > 95 {
		t.Fatalf("expected spotlight dimming at (220,160), got %v", pxDim)
	}
}

func TestTextGizmoCornerScalingHitTestAndIMEBuffer(t *testing.T) {
	doc := NewDocument()
	tw, th := MeasureTextBounds("你好世界", 20, false, false, 4)
	asciiW, _ := MeasureTextBounds("abcd", 20, false, false, 4)
	if tw <= asciiW {
		t.Fatalf("expected CJK width (%.1f) > ASCII width (%.1f)", tw, asciiW)
	}

	txtItem := doc.Add(&Item{
		Tool:     ToolText,
		Text:     "你好世界",
		FontSize: 20,
		Rect:     RectF{X: 100, Y: 80, W: tw, H: th},
	})
	rectItem := doc.Add(&Item{
		Tool:        ToolGeometry,
		GeoShape:    ShapeRect,
		Rect:        RectF{X: 300, Y: 150, W: 90, H: 60},
		StrokeWidth: 3,
	})

	// 1. ToolNone HitTest (used in Adjusting stage / deselected tool mode) must hit any re-editable item!
	if got := doc.HitTest(110, 90, ToolNone, HighlighterLine, false, false); got != txtItem {
		t.Fatalf("expected ToolNone HitTest to hit txtItem, got %v", got)
	}
	if got := doc.HitTest(320, 170, ToolNone, HighlighterLine, false, false); got != rectItem {
		t.Fatalf("expected ToolNone HitTest to hit rectItem, got %v", got)
	}
	// HitTestText must find ToolText even when activeTool is ToolArrow!
	if got := doc.HitTestText(110, 90); got != txtItem {
		t.Fatalf("expected HitTestText to hit txtItem, got %v", got)
	}

	// 2. 4-Corner Anchor Dots & Border HitTest
	box := ItemGizmoBounds(txtItem)
	if p := HitTestGizmo(box, box.X, box.Y, 8, 6); p != GizmoNW {
		t.Fatalf("expected GizmoNW, got %v", p)
	}
	if p := HitTestGizmo(box, box.X+box.W, box.Y, 8, 6); p != GizmoNE {
		t.Fatalf("expected GizmoNE, got %v", p)
	}
	if p := HitTestGizmo(box, box.X+box.W, box.Y+box.H, 8, 6); p != GizmoSE {
		t.Fatalf("expected GizmoSE, got %v", p)
	}
	if p := HitTestGizmo(box, box.X, box.Y+box.H, 8, 6); p != GizmoSW {
		t.Fatalf("expected GizmoSW, got %v", p)
	}
	if p := HitTestGizmo(box, box.X+box.W*0.5, box.Y, 8, 6); p != GizmoBorder {
		t.Fatalf("expected top edge GizmoBorder, got %v", p)
	}
	if p := HitTestGizmo(box, box.X+box.W*0.5, box.Y+box.H*0.5, 8, 6); p != GizmoInside {
		t.Fatalf("expected center GizmoInside, got %v", p)
	}

	// 3. Dragging SE corner dot proportionally scales FontSize while keeping NW corner anchored!
	orig := txtItem.Clone()
	ScaleItemFromCorner(orig, txtItem, GizmoSE, box, Pt{X: box.X + box.W*1.5, Y: box.Y + box.H*1.5})
	if txtItem.FontSize <= 25 {
		t.Fatalf("expected scaled FontSize > 25, got %.1f", txtItem.FontSize)
	}
	if txtItem.Rect.X != box.X || txtItem.Rect.Y != box.Y {
		t.Fatalf("expected NW corner anchored at (%.1f, %.1f), got (%.1f, %.1f)", box.X, box.Y, txtItem.Rect.X, txtItem.Rect.Y)
	}

	// 4. TextEditBuffer Chinese IME composition + caret navigation
	var buf TextEditBuffer
	buf.SetText("Hello ")
	buf.UpdateIME("zhongwen", 8)
	if disp := buf.DisplayString(); disp != "Hello zhongwen" {
		t.Fatalf("unexpected IME pre-edit display string: %q", disp)
	}
	buf.CommitIME("中文")
	if got := buf.String(); got != "Hello 中文" {
		t.Fatalf("unexpected committed IME string: %q", got)
	}
	buf.MoveLeft()
	buf.InsertChar('好')
	if got := buf.String(); got != "Hello 中好文" {
		t.Fatalf("unexpected mid-string insertion: %q", got)
	}
}

func TestArrowContrastOutlineRendering(t *testing.T) {
	if got := ContrastOutlineColor(Color{R: 250, G: 235, B: 60, A: 255}); got.R > 40 {
		t.Fatalf("expected dark outline for bright yellow, got %+v", got)
	}
	if got := ContrastOutlineColor(Color{R: 220, G: 38, B: 38, A: 255}); got.R < 240 {
		t.Fatalf("expected white outline for red, got %+v", got)
	}

	base := image.NewNRGBA(image.Rect(0, 0, 160, 80))
	for i := 0; i < len(base.Pix); i += 4 {
		base.Pix[i], base.Pix[i+1], base.Pix[i+2], base.Pix[i+3] = 20, 20, 24, 255
	}
	d := NewDocument()
	d.Add(&Item{
		Tool:         ToolArrow,
		Start:        Pt{X: 20, Y: 40},
		End:          Pt{X: 130, Y: 40},
		StrokeWidth:  3,
		ArrowShape:   ArrowSolid,
		ArrowOutline: true,
		Color:        Color{R: 220, G: 38, B: 38, A: 255},
		Opacity:      1,
	})
	out := Composite(base, d, RenderOptions{})
	haloFound := false
	for dy := -5; dy <= -2; dy++ {
		px := out.NRGBAAt(70, 40+dy)
		if px.R > 120 && px.G > 120 && px.B > 120 {
			haloFound = true
			break
		}
	}
	if !haloFound {
		t.Fatalf("expected bright contrast outline pixels beside red arrow shaft")
	}
}
