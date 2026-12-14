package recog

import (
	"archive/zip"
	"bytes"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"SnipGlyph/internal/ai"
	"SnipGlyph/internal/ocr"
)

func TestFormatOCRParagraphsWatermarkAndSpans(t *testing.T) {
	res := ocr.Result{
		Lines: []ocr.Line{
			{Text: "Hello world", Box: ocr.Quad{{X: 10, Y: 10}, {X: 120, Y: 10}, {X: 120, Y: 28}, {X: 10, Y: 28}}},
			{Text: "continued line.", Box: ocr.Quad{{X: 10, Y: 32}, {X: 130, Y: 32}, {X: 130, Y: 50}, {X: 10, Y: 50}}},
			{Text: "Second paragraph, ok!", Box: ocr.Quad{{X: 10, Y: 72}, {X: 160, Y: 72}, {X: 160, Y: 90}, {X: 10, Y: 90}}},
			// Diagonal watermark (~35 degrees)
			{Text: "CONFIDENTIAL", Box: ocr.Quad{{X: 20, Y: 100}, {X: 120, Y: 170}, {X: 110, Y: 185}, {X: 10, Y: 115}}},
		},
	}

	txt, spans := FormatOCR(res, FormatOptions{
		ParaMode:         ParaSmart,
		Punct:            PunctToCJK,
		FilterWatermarks: true,
	})
	if strings.Contains(txt, "CONFIDENTIAL") {
		t.Fatalf("diagonal watermark should have been filtered: %q", txt)
	}
	if len(spans) != 3 {
		t.Fatalf("expected 3 non-watermark spans, got %d", len(spans))
	}
	if !strings.Contains(txt, "Hello world continued line。\nSecond paragraph， ok！") {
		t.Fatalf("unexpected smart formatted OCR text: %q", txt)
	}
	// Verify every LineSpan maps cleanly back to its substring in txt!
	for _, sp := range spans {
		if txt[sp.Start:sp.End] != sp.Text {
			t.Fatalf("span mismatch: txt[%d:%d]=%q want %q", sp.Start, sp.End, txt[sp.Start:sp.End], sp.Text)
		}
	}

	// Merge mode joins all into single line.
	merged, _ := FormatOCR(res, FormatOptions{ParaMode: ParaMergeLines, FilterWatermarks: true})
	if strings.Contains(merged, "\n") {
		t.Fatalf("ParaMergeLines should not contain newlines: %q", merged)
	}
}

func TestFormulaDelimitersAndPlainText(t *testing.T) {
	if got := WrapFormula("E=mc^2", DelimDollar); got != "$E=mc^2$" {
		t.Fatalf("DelimDollar: got %q", got)
	}
	if got := WrapFormula("E=mc^2", DelimEquationStar); !strings.Contains(got, `\begin{equation*}`) {
		t.Fatalf("DelimEquationStar: got %q", got)
	}
	if got := LaTeXToPlainText(`\frac{\alpha+\beta}{2}`); got != "(α+β)/(2)" {
		t.Fatalf("LaTeXToPlainText: got %q", got)
	}
	if got := StripFormulaSpaces("Energy $ E = mc^2 $ here"); got != "Energy $E = mc^2$ here" {
		t.Fatalf("StripFormulaSpaces: got %q", got)
	}
}

func TestTableModelSortMergeXLSXAndCSV(t *testing.T) {
	tm := NewTableModel(ai.TableResult{
		Rows: [][]string{
			{"Item", "Price"},
			{"Orange", "12"},
			{"Apple", "5"},
		},
	})
	tm.SortColumn(1, true) // Numeric ascending with header frozen!
	if tm.Cells[0][0] != "Item" || tm.Cells[1][0] != "Apple" || tm.Cells[2][0] != "Orange" {
		t.Fatalf("frozen header sort mismatch: %+v", tm.Cells)
	}
	tm.InsertRow(3)
	tm.SetCell(3, 0, "Total")
	tm.SetCell(3, 1, "17")
	tm.Merge(3, 0, 3, 1)

	csvBytes, conflict := tm.ExportCSV()
	if !conflict || !strings.Contains(string(csvBytes), "Apple,5") {
		t.Fatalf("CSV export mismatch: conflict=%v csv=%q", conflict, string(csvBytes))
	}

	xlsxBytes, err := tm.ExportXLSX()
	if err != nil {
		t.Fatalf("ExportXLSX failed: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(xlsxBytes), int64(len(xlsxBytes)))
	if err != nil {
		t.Fatalf("invalid XLSX zip: %v", err)
	}
	foundSheet := false
	for _, f := range zr.File {
		if f.Name == "xl/worksheets/sheet1.xml" {
			foundSheet = true
			rc, _ := f.Open()
			var sb bytes.Buffer
			_, _ = sb.ReadFrom(rc)
			_ = rc.Close()
			if !strings.Contains(sb.String(), `<mergeCell ref="A4:B4"/>`) || !strings.Contains(sb.String(), `state="frozen"`) {
				t.Fatalf("sheet1.xml missing mergeCell or frozen pane: %s", sb.String())
			}
		}
	}
	if !foundSheet {
		t.Fatalf("XLSX missing xl/worksheets/sheet1.xml")
	}
}

func TestDocumentExportsAndInPlaceImageTranslation(t *testing.T) {
	tmp := t.TempDir()
	fig := image.NewNRGBA(image.Rect(0, 0, 40, 30))
	for y := 0; y < 30; y++ {
		for x := 0; x < 40; x++ {
			fig.SetNRGBA(x, y, color.NRGBA{240, 240, 240, 255})
		}
	}
	figs := map[string]*image.NRGBA{"fig1.png": fig}
	md := "# Demo\n\n$$\nE = mc^2\n$$\n\nHello world."

	mdPath, err := ExportDocumentMD(tmp, "doc", md, figs)
	if err != nil {
		t.Fatalf("ExportDocumentMD failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "fig1.png")); err != nil || !strings.HasSuffix(mdPath, ".md") {
		t.Fatalf("MD sibling figure missing")
	}

	texPath, err := ExportDocumentLaTeX(tmp, "doc", md, figs)
	if err != nil {
		t.Fatalf("ExportDocumentLaTeX failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "snipglyph-assets", "fig1.png")); err != nil || !strings.HasSuffix(texPath, ".tex") {
		t.Fatalf("LaTeX snipglyph-assets figure missing")
	}

	docxBytes, err := ExportDocumentDOCX(md, figs)
	if err != nil {
		t.Fatalf("ExportDocumentDOCX failed: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(docxBytes), int64(len(docxBytes)))
	if err != nil || len(zr.File) < 4 {
		t.Fatalf("invalid DOCX zip: err=%v entries=%d", err, len(zr.File))
	}

	// Test in-place Image-to-Image translation renderer.
	src := image.NewNRGBA(image.Rect(0, 0, 200, 80))
	for y := 0; y < 80; y++ {
		for x := 0; x < 200; x++ {
			src.SetNRGBA(x, y, color.NRGBA{245, 245, 248, 255})
		}
	}
	translated := RenderTranslatedImage(src, []ai.TranslateBlock{
		{Box: image.Rect(10, 20, 180, 50), Source: "Hello World", Translated: "你好世界"},
	}, "zh")
	if translated == nil || translated.Bounds() != src.Bounds() {
		t.Fatalf("RenderTranslatedImage returned invalid image")
	}
}

func TestMergeLayoutBlocksKeepsColumnsSeparate(t *testing.T) {
	mkLine := func(txt string, x, y, w, h int) ocr.Line {
		return ocr.Line{
			Text: txt,
			Box: [4]ocr.Point{
				{X: float32(x), Y: float32(y)},
				{X: float32(x + w), Y: float32(y)},
				{X: float32(x + w), Y: float32(y + h)},
				{X: float32(x), Y: float32(y + h)},
			},
		}
	}
	lines := []ocr.Line{
		mkLine("Hello world", 10, 10, 120, 20),
		mkLine("second line", 10, 36, 115, 20),
		mkLine("Right col A", 260, 10, 120, 20),
		mkLine("Right col B", 260, 36, 120, 20),
	}
	merged := MergeLayoutBlocks(lines)
	if len(merged) != 2 {
		t.Fatalf("expected 2 merged column blocks, got %d: %+v", len(merged), merged)
	}
	if !strings.Contains(merged[0].Source, "Hello world") || !strings.Contains(merged[0].Source, "second line") {
		t.Fatalf("unexpected left column merge: %q", merged[0].Source)
	}
	if !strings.Contains(merged[1].Source, "Right col A") || !strings.Contains(merged[1].Source, "Right col B") {
		t.Fatalf("unexpected right column merge: %q", merged[1].Source)
	}
}

func TestTranslatedBlockSVGRTL(t *testing.T) {
	ltr := translatedBlockSVG(200, 40, "#111827", 14, 17.5, []string{"Hello world"}, false)
	if !strings.Contains(ltr, `x="3"`) || strings.Contains(ltr, "&#x2067;") {
		t.Fatalf("unexpected LTR SVG: %s", ltr)
	}

	rtl := translatedBlockSVG(200, 40, "#111827", 14, 17.5, []string{"GGGGGG یک آزمایش است"}, true)
	if !strings.Contains(rtl, `x="197"`) || !strings.Contains(rtl, `text-anchor="end"`) || !strings.Contains(rtl, "&#x2067;GGGGGG یک آزمایش است&#x2069;") {
		t.Fatalf("unexpected RTL SVG: %s", rtl)
	}
}
