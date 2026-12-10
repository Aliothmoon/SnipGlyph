//go:build windows

package pin

import (
	"testing"

	"SnipGlyph/internal/annotate"
	"SnipGlyph/internal/ocr"
)

func TestPinOCRWordsSelectionAndTextJoining(t *testing.T) {
	res := ocr.Result{
		Lines: []ocr.Line{
			{
				Text: "Hello world",
				Words: []ocr.Word{
					{Text: "Hello", Box: ocr.Quad{{X: 10, Y: 10}, {X: 50, Y: 10}, {X: 50, Y: 26}, {X: 10, Y: 26}}},
					{Text: "world", Box: ocr.Quad{{X: 56, Y: 10}, {X: 98, Y: 10}, {X: 98, Y: 26}, {X: 56, Y: 26}}},
				},
			},
			{
				Text: "你好世界",
				Words: []ocr.Word{
					{Text: "你好", Box: ocr.Quad{{X: 10, Y: 36}, {X: 42, Y: 36}, {X: 42, Y: 52}, {X: 10, Y: 52}}},
					{Text: "世界", Box: ocr.Quad{{X: 42, Y: 36}, {X: 74, Y: 36}, {X: 74, Y: 52}, {X: 42, Y: 52}}},
				},
			},
		},
	}

	words := buildPinOCRWords(res)
	if len(words) != 4 {
		t.Fatalf("expected 4 words, got %d", len(words))
	}
	if hit := hitTestPinOCRWords(words, 25, 18); hit != 0 {
		t.Fatalf("hitTest (25,18) = %d, want 0", hit)
	}
	if hit := hitTestPinOCRWords(words, 60, 44); hit != 3 {
		t.Fatalf("hitTest (60,44) = %d, want 3", hit)
	}
	if hit := hitTestPinOCRWords(words, 200, 200); hit != -1 {
		t.Fatalf("hitTest outside = %d, want -1", hit)
	}

	if got := joinPinOCRRange(words, 0, 1); got != "Hello world" {
		t.Fatalf("join 0..1 = %q, want %q", got, "Hello world")
	}
	if got := joinPinOCRRange(words, 2, 3); got != "你好世界" {
		t.Fatalf("join 2..3 = %q, want %q", got, "你好世界")
	}
	if got := joinPinOCRRange(words, 0, 3); got != "Hello world\n你好世界" {
		t.Fatalf("join 0..3 = %q", got)
	}

	doc := annotate.NewDocument()
	added := toggleOCRQuickMarkup(doc, words, 0, 1, markupHighlight)
	if !added || len(doc.Items) != 1 || doc.Items[0].Tool != annotate.ToolHighlighter {
		t.Fatalf("expected 1 highlighter item, got added=%v len=%d", added, len(doc.Items))
	}
	added2 := toggleOCRQuickMarkup(doc, words, 0, 1, markupHighlight)
	if added2 || len(doc.Items) != 0 {
		t.Fatalf("re-clicking same markup should toggle off, got added=%v len=%d", added2, len(doc.Items))
	}

	if !toggleOCRQuickMarkup(doc, words, 2, 3, markupWavy) || len(doc.Items) != 1 || doc.Items[0].Dash != annotate.DashWavy {
		t.Fatalf("expected DashWavy broken line markup, got %+v", doc.Items)
	}
}

// Marking several lines of OCR text at once is one undo step.
func TestOCRQuickMarkupIsOneUndoStep(t *testing.T) {
	words := []pinOCRWord{
		{Text: "first", LineIdx: 0, Box: annotate.RectF{X: 0, Y: 0, W: 40, H: 12}},
		{Text: "second", LineIdx: 1, Box: annotate.RectF{X: 0, Y: 20, W: 50, H: 12}},
		{Text: "third", LineIdx: 2, Box: annotate.RectF{X: 0, Y: 40, W: 40, H: 12}},
	}
	doc := annotate.NewDocument()
	if !toggleOCRQuickMarkup(doc, words, 0, 2, markupUnderline) || len(doc.Items) != 3 {
		t.Fatalf("underlining three lines gave %d items", len(doc.Items))
	}
	if !doc.Undo() || len(doc.Items) != 0 {
		t.Fatalf("one undo left %d items, want none", len(doc.Items))
	}
	if doc.CanUndo() {
		t.Error("the markup left more than one undo step")
	}
}
