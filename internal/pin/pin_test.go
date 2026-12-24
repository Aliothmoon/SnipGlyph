package pin

import (
	"archive/zip"
	"bytes"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"SnipGlyph/internal/annotate"
)

func TestSavedImagesAreReadableAtOnce(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), FileName), 2)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	paths := map[string]bool{}
	for i := range 8 {
		img := image.NewNRGBA(image.Rect(0, 0, 640, 360))
		img.SetNRGBA(3, 4, color.NRGBA{R: uint8(i), G: 9, B: 7, A: 255})
		path := st.SaveImage(img)
		paths[path] = true
		if i%2 == 0 {
			continue
		}
		got, err := st.LoadImage(path)
		if err != nil || !bytes.Equal(got.Pix, img.Pix) {
			t.Fatalf("image %d read back wrong: %v", i, err)
		}
		st.RemoveBlob(path)
	}
	if len(paths) != 8 {
		t.Errorf("8 images share %d files", len(paths))
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(st.BlobDir()); len(left) != 4 {
		t.Errorf("%d files left, want 4", len(left))
	}
}

func TestPinStoreGroupsLifecycleAndPruning(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), FileName), 2)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	defID := st.DefaultGroupID()
	if defID == 0 {
		t.Fatal("missing default group")
	}
	if err := st.DeleteGroup(defID, 0); err == nil {
		t.Fatal("default group must not be deletable")
	}

	g2, err := st.CreateGroup("设计对照", "#E82727")
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}

	// Insert 3 closed pins into g2; retention cap=2 should evict the earliest-closed pin!
	for i := 1; i <= 3; i++ {
		rec := &PinRecord{
			GroupID:   g2.ID,
			Kind:      KindText,
			State:     StateClosed,
			TextBody:  string(rune('A' + i - 1)),
			CreatedAt: time.Now().Add(time.Duration(i) * time.Second),
			ClosedAt:  time.Now().Add(time.Duration(i) * time.Second),
		}
		if err := st.SavePin(rec); err != nil {
			t.Fatalf("SavePin %d: %v", i, err)
		}
	}

	// Pop LIFO should yield C, then B, then nothing (A evicted!).
	p1, ok1, _ := st.PopLastClosed(g2.ID, false)
	p2, ok2, _ := st.PopLastClosed(g2.ID, false)
	_, ok3, _ := st.PopLastClosed(g2.ID, false)
	if !ok1 || p1.TextBody != "C" || !ok2 || p2.TextBody != "B" || ok3 {
		t.Fatalf("unexpected LIFO restore: %q(%v), %q(%v), ok3=%v", p1.TextBody, ok1, p2.TextBody, ok2, ok3)
	}

	// Delete g2 migrating its 2 unclosed pins into default group.
	if err := st.DeleteGroup(g2.ID, defID); err != nil {
		t.Fatalf("DeleteGroup migrate: %v", err)
	}
	unclosed, _ := st.ListUnclosed(defID)
	if len(unclosed) != 2 {
		t.Fatalf("expected 2 migrated pins in default group, got %d", len(unclosed))
	}
}

func TestAutoClassifyAndTransformsAndDOCX(t *testing.T) {
	if k := AutoClassifyClipboard("#0485F7", "", nil, nil); k != KindColor {
		t.Fatalf("expected KindColor, got %s", k)
	}
	if k := AutoClassifyClipboard("", "", nil, []string{"demo.gif"}); k != KindDynamic {
		t.Fatalf("expected KindDynamic for .gif, got %s", k)
	}
	if k := AutoClassifyClipboard("", "", nil, []string{"a.png", "b.png"}); k != KindFile {
		t.Fatalf("expected KindFile for multiple files, got %s", k)
	}

	// Image transform 1..8/0 test
	src := image.NewNRGBA(image.Rect(0, 0, 4, 2))
	src.SetNRGBA(0, 0, color.NRGBA{R: 100, G: 150, B: 200, A: 255})
	rot := ApplyImageTransform(src, TransformState{Rot90: 1, Invert: true})
	if rot.Bounds().Dx() != 2 || rot.Bounds().Dy() != 4 {
		t.Fatalf("expected 2x4 after 90° CW rotate, got %v", rot.Bounds())
	}
	px := rot.NRGBAAt(1, 0)
	if px.R != 155 || px.G != 105 || px.B != 55 {
		t.Fatalf("expected inverted pixel (155,105,55), got %v", px)
	}

	// Word OMML .docx generator produces a valid OpenXML ZIP archive.
	docxBytes, err := BuildDOCXWithOMML(`<m:oMathPara><m:oMath><m:r><m:t>x^2</m:t></m:r></m:oMath></m:oMathPara>`)
	if err != nil {
		t.Fatalf("BuildDOCXWithOMML: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(docxBytes), int64(len(docxBytes)))
	if err != nil {
		t.Fatalf("invalid docx zip: %v", err)
	}
	foundDoc := false
	for _, f := range zr.File {
		if f.Name == "word/document.xml" {
			foundDoc = true
		}
	}
	if !foundDoc {
		t.Fatal("word/document.xml missing in generated docx")
	}

	if !strings.Contains(ExtractPureOMML(`<a14:m><m:oMathPara><m:oMath/></m:oMathPara></a14:m>`), "<m:oMathPara>") {
		t.Fatal("ExtractPureOMML failed to unwrap <a14:m>")
	}
}

func TestPinMosaicAndAnnotationPersistenceOnRestore(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), FileName)
	st, err := OpenStore(dbPath, 10)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	// Base image has bright red sensitive pixels inside (10..30, 10..30).
	base := image.NewNRGBA(image.Rect(0, 0, 48, 48))
	for y := range 48 {
		for x := range 48 {
			col := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
			if x >= 10 && x < 30 && y >= 10 && y < 30 {
				col = color.NRGBA{R: 240, G: 20, B: 20, A: 255}
			}
			base.SetNRGBA(x, y, col)
		}
	}

	// Cover sensitive region with an opaque black redaction rectangle + mosaic item.
	doc := annotate.NewDocument()
	doc.Add(&annotate.Item{
		Tool:           annotate.ToolMosaic,
		MosaicMode:     annotate.MosaicPixelate,
		MosaicStrength: 16,
		Rect:           annotate.RectF{X: 0, Y: 0, W: 48, H: 48},
	})
	doc.Add(&annotate.Item{
		Tool:        annotate.ToolGeometry,
		GeoShape:    annotate.ShapeRect,
		Filled:      true,
		Color:       annotate.Color{R: 12, G: 12, B: 12, A: 255},
		Opacity:     1.0,
		StrokeWidth: 2,
		Rect:        annotate.RectF{X: 8, Y: 8, W: 24, H: 24},
	})

	rec := &PinRecord{
		GroupID:   st.DefaultGroupID(),
		Kind:      KindImage,
		State:     StateOpen,
		Width:     48,
		Height:    48,
		AnnotJSON: doc.MarshalPersistedJSON(),
	}
	if rec.AnnotJSON == "" {
		t.Fatalf("expected non-empty persisted AnnotJSON")
	}
	if err := st.SavePin(rec); err != nil {
		t.Fatalf("SavePin open: %v", err)
	}

	// Verify startup ListUnclosed preserves AnnotJSON.
	unclosed, err := st.ListUnclosed(st.DefaultGroupID())
	if err != nil || len(unclosed) != 1 || unclosed[0].AnnotJSON == "" {
		t.Fatalf("ListUnclosed lost AnnotJSON: err=%v list=%+v", err, unclosed)
	}

	// Simulate closing pin and restoring with Ctrl+3 (PopLastClosed).
	rec.State = StateClosed
	rec.ClosedAt = time.Now()
	if err := st.SavePin(rec); err != nil {
		t.Fatalf("SavePin closed: %v", err)
	}
	restoredRec, ok, err := st.PopLastClosed(st.DefaultGroupID(), false)
	if err != nil || !ok {
		t.Fatalf("PopLastClosed failed: ok=%v err=%v", ok, err)
	}
	restoredDoc, err := annotate.UnmarshalDocumentJSON(restoredRec.AnnotJSON)
	if err != nil || len(restoredDoc.Items) != 2 {
		t.Fatalf("UnmarshalDocumentJSON failed: err=%v items=%d", err, len(restoredDoc.Items))
	}

	comp := annotate.Composite(base, restoredDoc, annotate.RenderOptions{})
	px := comp.NRGBAAt(18, 18)
	if px.R > 30 || px.G != 12 || px.B != 12 {
		t.Fatalf("redacted region leaked after pin restore! got pixel %+v", px)
	}
}
