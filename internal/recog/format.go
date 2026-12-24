package recog

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"SnipGlyph/internal/ai"
	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/imgio"
	"SnipGlyph/internal/native"
	"SnipGlyph/internal/ocr"
	"SnipGlyph/internal/pin"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/translate"
)

// ---------- 1. Enhanced Offline OCR Formatting & Dual-Pane Cross-Highlighting ----------

// ParagraphMode controls how OCR lines are joined (`Ctrl+L` cycle in OCR dialog).
type ParagraphMode int

const (
	ParaSmart      ParagraphMode = iota // 智能分段
	ParaMergeLines                      // 合并换行
	ParaKeepLines                       // 保留换行
)

// PunctMode converts punctuation between English and CJK forms.
type PunctMode int

const (
	PunctKeep PunctMode = iota
	PunctToEN
	PunctToCJK
)

// VerticalOrder controls reading order for vertical CJK text.
type VerticalOrder int

const (
	VertNone        VerticalOrder = iota // Standard horizontal top-to-bottom
	VertRightToLeft                      // Traditional vertical right-to-left columns
	VertLeftToRight                      // Vertical left-to-right columns
)

// FormatOptions configures offline OCR post-processing.
type FormatOptions struct {
	ParaMode         ParagraphMode
	StripSpaces      bool
	Punct            PunctMode
	VertOrder        VerticalOrder
	FilterWatermarks bool
}

// LineSpan maps one source ocr.Line (and its bounding box) to its rune/byte range in formatted text
// so left-pane image boxes and right-pane editor selections cross-highlight 1:1.
type LineSpan struct {
	LineIdx int
	Box     image.Rectangle
	Start   int // Byte offset in formatted text
	End     int
	Text    string
}

// QuadBounds computes the axis-aligned bounding box of an ocr.Quad.
func QuadBounds(q ocr.Quad) image.Rectangle {
	minX, minY := q[0].X, q[0].Y
	maxX, maxY := q[0].X, q[0].Y
	for i := 1; i < 4; i++ {
		if q[i].X < minX {
			minX = q[i].X
		}
		if q[i].Y < minY {
			minY = q[i].Y
		}
		if q[i].X > maxX {
			maxX = q[i].X
		}
		if q[i].Y > maxY {
			maxY = q[i].Y
		}
	}
	return image.Rect(int(math.Floor(float64(minX))), int(math.Floor(float64(minY))),
		int(math.Ceil(float64(maxX))), int(math.Ceil(float64(maxY))))
}

func quadAngleDeg(q ocr.Quad) float64 {
	dx := float64(q[1].X - q[0].X)
	dy := float64(q[1].Y - q[0].Y)
	return math.Atan2(dy, dx) * 180.0 / math.Pi
}

// FormatOCR applies watermark stripping, vertical column sorting, paragraph mode,
// space stripping, and punctuation conversion, returning both the formatted text and
// exact LineSpans for dual-pane cross-highlighting.
func FormatOCR(res ocr.Result, opts FormatOptions) (string, []LineSpan) {
	type indexedLine struct {
		origIdx int
		line    ocr.Line
		box     image.Rectangle
		angle   float64
	}
	var kept []indexedLine
	freq := make(map[string]int, len(res.Lines))
	for _, l := range res.Lines {
		t := strings.TrimSpace(l.Text)
		if t != "" {
			freq[t]++
		}
	}
	for i, l := range res.Lines {
		t := strings.TrimSpace(l.Text)
		if t == "" {
			continue
		}
		ang := quadAngleDeg(l.Box)
		if opts.FilterWatermarks {
			// Watermark heuristics: strongly diagonal (>15° and <75°) OR exact identical short string repeated >= 3 times.
			absAng := math.Abs(ang)
			if (absAng > 15 && absAng < 75) || (freq[t] >= 3 && len([]rune(t)) <= 24) {
				continue
			}
		}
		kept = append(kept, indexedLine{
			origIdx: i,
			line:    l,
			box:     QuadBounds(l.Box),
			angle:   ang,
		})
	}
	if len(kept) == 0 {
		return "", nil
	}

	// Optional vertical reading order sorting.
	if opts.VertOrder == VertRightToLeft {
		sort.SliceStable(kept, func(i, j int) bool {
			cxI := (kept[i].box.Min.X + kept[i].box.Max.X) / 2
			cxJ := (kept[j].box.Min.X + kept[j].box.Max.X) / 2
			if absInt(cxI-cxJ) > max(12, kept[i].box.Dx()/2) {
				return cxI > cxJ
			}
			return kept[i].box.Min.Y < kept[j].box.Min.Y
		})
	} else if opts.VertOrder == VertLeftToRight {
		sort.SliceStable(kept, func(i, j int) bool {
			cxI := (kept[i].box.Min.X + kept[i].box.Max.X) / 2
			cxJ := (kept[j].box.Min.X + kept[j].box.Max.X) / 2
			if absInt(cxI-cxJ) > max(12, kept[i].box.Dx()/2) {
				return cxI < cxJ
			}
			return kept[i].box.Min.Y < kept[j].box.Min.Y
		})
	}

	var sb strings.Builder
	spans := make([]LineSpan, 0, len(kept))
	for i, kl := range kept {
		txt := transformLineText(kl.line.Text, opts)
		if i > 0 {
			sep := decideSeparator(kept[i-1].line.Text, kl.line.Text, kept[i-1].box, kl.box, opts.ParaMode)
			sb.WriteString(sep)
		}
		start := sb.Len()
		sb.WriteString(txt)
		end := sb.Len()
		spans = append(spans, LineSpan{
			LineIdx: kl.origIdx,
			Box:     kl.box,
			Start:   start,
			End:     end,
			Text:    txt,
		})
	}
	return sb.String(), spans
}

func decideSeparator(prevTxt, curTxt string, prevBox, curBox image.Rectangle, mode ParagraphMode) string {
	switch mode {
	case ParaKeepLines:
		return "\n"
	case ParaMergeLines:
		if endsWithCJK(prevTxt) && startsWithCJK(curTxt) {
			return ""
		}
		return " "
	default: // ParaSmart
		lineH := max(10, prevBox.Dy())
		gapY := curBox.Min.Y - prevBox.Max.Y
		// Large vertical gap or terminal sentence punctuation triggers paragraph newline.
		trimmedPrev := strings.TrimSpace(prevTxt)
		endsSentence := strings.HasSuffix(trimmedPrev, ".") || strings.HasSuffix(trimmedPrev, "。") ||
			strings.HasSuffix(trimmedPrev, "!") || strings.HasSuffix(trimmedPrev, "！") ||
			strings.HasSuffix(trimmedPrev, "?") || strings.HasSuffix(trimmedPrev, "？") ||
			strings.HasSuffix(trimmedPrev, ":") || strings.HasSuffix(trimmedPrev, "：")
		if gapY > lineH/2 || endsSentence {
			return "\n"
		}
		if endsWithCJK(trimmedPrev) && startsWithCJK(strings.TrimSpace(curTxt)) {
			return ""
		}
		return " "
	}
}

func transformLineText(s string, opts FormatOptions) string {
	s = strings.TrimSpace(s)
	if opts.StripSpaces {
		s = strings.ReplaceAll(s, " ", "")
		s = strings.ReplaceAll(s, "\t", "")
	}
	switch opts.Punct {
	case PunctToEN:
		s = convertPunctToEN(s)
	case PunctToCJK:
		s = convertPunctToCJK(s)
	}
	return s
}

var cjkToENReplacer = strings.NewReplacer(
	"，", ",", "。", ".", "！", "!", "？", "?", "：", ":", "；", ";",
	"（", "(", "）", ")", "【", "[", "】", "]", "“", "\"", "”", "\"",
	"‘", "'", "’", "'", "、", ",",
)

var enToCJKReplacer = strings.NewReplacer(
	",", "，", ".", "。", "!", "！", "?", "？", ":", "：", ";", "；",
	"(", "（", ")", "）", "[", "【", "]", "】",
)

func convertPunctToEN(s string) string  { return cjkToENReplacer.Replace(s) }
func convertPunctToCJK(s string) string { return enToCJKReplacer.Replace(s) }

func endsWithCJK(s string) bool {
	rs := []rune(strings.TrimSpace(s))
	return len(rs) > 0 && unicode.In(rs[len(rs)-1], unicode.Han, unicode.Hiragana, unicode.Katakana)
}

func startsWithCJK(s string) bool {
	rs := []rune(strings.TrimSpace(s))
	return len(rs) > 0 && unicode.In(rs[0], unicode.Han, unicode.Hiragana, unicode.Katakana)
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// ---------- 2. Formula 7 Delimiters & Unicode Plaintext ----------

// DelimiterKind lists all 7 formula delimiter styles.
type DelimiterKind int

const (
	DelimNone         DelimiterKind = iota // raw LaTeX
	DelimDollar                            // $...$
	DelimParen                             // \(...\)
	DelimDoubleDollar                      // $$...$$
	DelimBracket                           // \[...\]
	DelimEquation                          // \begin{equation}...\end{equation}
	DelimEquationStar                      // \begin{equation*}...\end{equation*}
)

// DelimiterLabels returns user-facing labels for the 7 delimiter modes.
var DelimiterLabels = [7]string{
	"无定界符", "$...$", `\(...\)`, "$$...$$", `\[...\]`, `\begin{equation}`, `\begin{equation*}`,
}

// WrapFormula wraps raw LaTeX in one of the 7 delimiters.
func WrapFormula(latex string, d DelimiterKind) string {
	s := strings.TrimSpace(latex)
	switch d {
	case DelimDollar:
		return "$" + s + "$"
	case DelimParen:
		return `\(` + s + `\)`
	case DelimDoubleDollar:
		return "$$\n" + s + "\n$$"
	case DelimBracket:
		return "\\[\n" + s + "\n\\]"
	case DelimEquation:
		return "\\begin{equation}\n" + s + "\n\\end{equation}"
	case DelimEquationStar:
		return "\\begin{equation*}\n" + s + "\n\\end{equation*}"
	default:
		return s
	}
}

// LaTeXToPlainText turns common LaTeX math into clean Unicode plain text (one of 7 formula copy formats).
func LaTeXToPlainText(latex string) string {
	rep := strings.NewReplacer(
		`\alpha`, "α", `\beta`, "β", `\gamma`, "γ", `\delta`, "δ", `\theta`, "θ",
		`\lambda`, "λ", `\mu`, "μ", `\pi`, "π", `\sigma`, "σ", `\phi`, "φ", `\omega`, "ω",
		`\Delta`, "Δ", `\Sigma`, "Σ", `\Omega`, "Ω", `\infty`, "∞", `\pm`, "±",
		`\times`, "×", `\div`, "÷", `\cdot`, "·", `\leq`, "≤", `\geq`, "≥", `\neq`, "≠",
		`\approx`, "≈", `\rightarrow`, "→", `\leftarrow`, "←", `\Rightarrow`, "⇒",
		`\sum`, "∑", `\int`, "∫", `\sqrt`, "√", `\partial`, "∂", `\nabla`, "∇",
	)
	s := rep.Replace(latex)
	fracRe := regexp.MustCompile(`\\frac\{([^{}]+)\}\{([^{}]+)\}`)
	for fracRe.MatchString(s) {
		s = fracRe.ReplaceAllString(s, "($1)/($2)")
	}
	s = strings.ReplaceAll(s, "{", "")
	s = strings.ReplaceAll(s, "}", "")
	return strings.TrimSpace(s)
}

var inlineMathSpaceRe = regexp.MustCompile(`\$\s+([^$]+?)\s+\$`)

// StripFormulaSpaces implements Document Recognition's "去除公式空格" option.
func StripFormulaSpaces(md string) string {
	return inlineMathSpaceRe.ReplaceAllString(md, "$$$1$$")
}

// ---------- 3. Editable Spreadsheet TableModel + Pure-Go OOXML.xlsx &.csv ----------

// CellAlign controls horizontal text alignment per table column.
type CellAlign string

const (
	CellAlignLeft   CellAlign = "left"
	CellAlignCenter CellAlign = "center"
	CellAlignRight  CellAlign = "right"
)

// TableModel backs the editable Spreadsheet Table Recognition window (`Shift+Q`).
type TableModel struct {
	Cells        [][]string
	Merges       []ai.CellMerge
	ColAligns    []CellAlign
	FreezeHeader bool
	ShowBorders  bool
}

// NewTableModel wraps an ai.TableResult into an editable TableModel.
func NewTableModel(res ai.TableResult) *TableModel {
	rows := make([][]string, len(res.Rows))
	cols := 0
	for i, r := range res.Rows {
		rows[i] = append([]string(nil), r...)
		if len(r) > cols {
			cols = len(r)
		}
	}
	if len(rows) == 0 {
		rows = [][]string{{""}}
		cols = 1
	}
	for i := range rows {
		for len(rows[i]) < cols {
			rows[i] = append(rows[i], "")
		}
	}
	aligns := make([]CellAlign, cols)
	for i := range aligns {
		aligns[i] = CellAlignLeft
	}
	return &TableModel{
		Cells:        rows,
		Merges:       append([]ai.CellMerge(nil), res.Merges...),
		ColAligns:    aligns,
		FreezeHeader: true,
		ShowBorders:  true,
	}
}

func (t *TableModel) NumRows() int { return len(t.Cells) }
func (t *TableModel) NumCols() int {
	if len(t.Cells) == 0 {
		return 0
	}
	return len(t.Cells[0])
}

func (t *TableModel) SetCell(r, c int, val string) {
	if r >= 0 && r < t.NumRows() && c >= 0 && c < t.NumCols() {
		t.Cells[r][c] = val
	}
}

func (t *TableModel) InsertRow(at int) {
	cols := max(1, t.NumCols())
	if at < 0 {
		at = 0
	}
	if at > len(t.Cells) {
		at = len(t.Cells)
	}
	row := make([]string, cols)
	t.Cells = append(t.Cells[:at], append([][]string{row}, t.Cells[at:]...)...)
	for i := range t.Merges {
		if t.Merges[i].R0 >= at {
			t.Merges[i].R0++
		}
		if t.Merges[i].R1 >= at {
			t.Merges[i].R1++
		}
	}
}

func (t *TableModel) DeleteRow(at int) {
	if len(t.Cells) <= 1 || at < 0 || at >= len(t.Cells) {
		return
	}
	t.Cells = append(t.Cells[:at], t.Cells[at+1:]...)
	var kept []ai.CellMerge
	for _, m := range t.Merges {
		if m.R0 == at && m.R1 == at {
			continue
		}
		if m.R0 > at {
			m.R0--
		}
		if m.R1 >= at {
			m.R1--
		}
		if m.R1 >= m.R0 && (m.R1 > m.R0 || m.C1 > m.C0) {
			kept = append(kept, m)
		}
	}
	t.Merges = kept
}

func (t *TableModel) InsertCol(at int) {
	cols := t.NumCols()
	if at < 0 {
		at = 0
	}
	if at > cols {
		at = cols
	}
	for r := range t.Cells {
		t.Cells[r] = append(t.Cells[r][:at], append([]string{""}, t.Cells[r][at:]...)...)
	}
	t.ColAligns = append(t.ColAligns[:at], append([]CellAlign{CellAlignLeft}, t.ColAligns[at:]...)...)
	for i := range t.Merges {
		if t.Merges[i].C0 >= at {
			t.Merges[i].C0++
		}
		if t.Merges[i].C1 >= at {
			t.Merges[i].C1++
		}
	}
}

func (t *TableModel) DeleteCol(at int) {
	if t.NumCols() <= 1 || at < 0 || at >= t.NumCols() {
		return
	}
	for r := range t.Cells {
		t.Cells[r] = append(t.Cells[r][:at], t.Cells[r][at+1:]...)
	}
	t.ColAligns = append(t.ColAligns[:at], t.ColAligns[at+1:]...)
	var kept []ai.CellMerge
	for _, m := range t.Merges {
		if m.C0 == at && m.C1 == at {
			continue
		}
		if m.C0 > at {
			m.C0--
		}
		if m.C1 >= at {
			m.C1--
		}
		if m.C1 >= m.C0 && (m.R1 > m.R0 || m.C1 > m.C0) {
			kept = append(kept, m)
		}
	}
	t.Merges = kept
}

// Merge merges rectangular range [r0..r1, c0..c1], removing overlapping prior merges.
func (t *TableModel) Merge(r0, c0, r1, c1 int) {
	if r0 > r1 {
		r0, r1 = r1, r0
	}
	if c0 > c1 {
		c0, c1 = c1, c0
	}
	if r0 == r1 && c0 == c1 {
		return
	}
	var kept []ai.CellMerge
	for _, m := range t.Merges {
		if m.R1 < r0 || m.R0 > r1 || m.C1 < c0 || m.C0 > c1 {
			kept = append(kept, m)
		}
	}
	t.Merges = append(kept, ai.CellMerge{R0: r0, C0: c0, R1: r1, C1: c1})
}

// Split unmerges any merged range containing (r, c).
func (t *TableModel) Split(r, c int) {
	var kept []ai.CellMerge
	for _, m := range t.Merges {
		if r >= m.R0 && r <= m.R1 && c >= m.C0 && c <= m.C1 {
			continue
		}
		kept = append(kept, m)
	}
	t.Merges = kept
}

// SortColumn sorts rows by column `col` (numeric-aware), preserving row 0 when FreezeHeader is true.
func (t *TableModel) SortColumn(col int, ascending bool) {
	if col < 0 || col >= t.NumCols() || len(t.Cells) <= 1 {
		return
	}
	startRow := 0
	if t.FreezeHeader {
		startRow = 1
	}
	if startRow >= len(t.Cells)-1 {
		return
	}
	slice := t.Cells[startRow:]
	sort.SliceStable(slice, func(i, j int) bool {
		a, b := strings.TrimSpace(slice[i][col]), strings.TrimSpace(slice[j][col])
		fa, errA := strconv.ParseFloat(a, 64)
		fb, errB := strconv.ParseFloat(b, 64)
		var less bool
		if errA == nil && errB == nil {
			less = fa < fb
		} else {
			less = a < b
		}
		if ascending {
			return less
		}
		return !less
	})
}

// ExportCSV serializes the table to UTF-8 CSV (with BOM for Excel) and reports whether merged cells exist.
func (t *TableModel) ExportCSV() (data []byte, hasMergeConflict bool) {
	var buf bytes.Buffer
	buf.Write([]byte{0xEF, 0xBB, 0xBF}) // UTF-8 BOM for Windows Excel
	w := csv.NewWriter(&buf)
	for _, row := range t.Cells {
		_ = w.Write(row)
	}
	w.Flush()
	return buf.Bytes(), len(t.Merges) > 0
}

// ColName converts 0-based column index to Excel column letters (0->A, 25->Z, 26->AA).
func ColName(c int) string {
	var out []byte
	for {
		out = append([]byte{byte('A' + c%26)}, out...)
		c = c/26 - 1
		if c < 0 {
			break
		}
	}
	return string(out)
}

// ExportXLSX generates a standard OOXML `.xlsx` workbook (valid in Excel, WPS, LibreOffice)
// with zero external packages, supporting borders, column alignment, merged cells, and frozen header row.
func (t *TableModel) ExportXLSX() ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	writeEntry := func(name, content string) error {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write([]byte(content))
		return err
	}

	_ = writeEntry("[Content_Types].xml", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
  <Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
  <Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>
</Types>`)

	_ = writeEntry("_rels/.rels", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`)

	_ = writeEntry("xl/workbook.xml", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets><sheet name="Sheet1" sheetId="1" r:id="rId1"/></sheets>
</workbook>`)

	_ = writeEntry("xl/_rels/workbook.xml.rels", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
  <Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>
</Relationships>`)

	borderID := "0"
	if t.ShowBorders {
		borderID = "1"
	}
	_ = writeEntry("xl/styles.xml", fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <fonts count="2">
    <font><sz val="11"/><name val="Segoe UI"/></font>
    <font><b/><sz val="11"/><name val="Segoe UI"/></font>
  </fonts>
  <fills count="2">
    <fill><patternFill patternType="none"/></fill>
    <fill><patternFill patternType="solid"><fgColor rgb="FFF1F5F9"/></patternFill></fill>
  </fills>
  <borders count="2">
    <border><left/><right/><top/><bottom/></border>
    <border><left style="thin"/><right style="thin"/><top style="thin"/><bottom style="thin"/></border>
  </borders>
  <cellXfs count="4">
    <xf fontId="0" fillId="0" borderId="%s" applyBorder="1"><alignment horizontal="left" vertical="center"/></xf>
    <xf fontId="0" fillId="0" borderId="%s" applyBorder="1"><alignment horizontal="center" vertical="center"/></xf>
    <xf fontId="0" fillId="0" borderId="%s" applyBorder="1"><alignment horizontal="right" vertical="center"/></xf>
    <xf fontId="1" fillId="1" borderId="%s" applyFont="1" applyFill="1" applyBorder="1"><alignment horizontal="center" vertical="center"/></xf>
  </cellXfs>
</styleSheet>`, borderID, borderID, borderID, borderID))

	var sheet strings.Builder
	sheet.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	sheet.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
	if t.FreezeHeader {
		sheet.WriteString(`<sheetViews><sheetView tabSelected="1" workbookViewId="0"><pane ySplit="1" topLeftCell="A2" activePane="bottomLeft" state="frozen"/></sheetView></sheetViews>`)
	}
	sheet.WriteString(`<sheetData>`)
	for r, row := range t.Cells {
		fmt.Fprintf(&sheet, `<row r="%d">`, r+1)
		for c, val := range row {
			ref := fmt.Sprintf("%s%d", ColName(c), r+1)
			styleIdx := 0
			if r == 0 && t.FreezeHeader {
				styleIdx = 3
			} else if c < len(t.ColAligns) {
				if t.ColAligns[c] == CellAlignCenter {
					styleIdx = 1
				} else if t.ColAligns[c] == CellAlignRight {
					styleIdx = 2
				}
			}
			if fv, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err == nil && strings.TrimSpace(val) != "" {
				fmt.Fprintf(&sheet, `<c r="%s" s="%d"><v>%g</v></c>`, ref, styleIdx, fv)
			} else {
				var esc bytes.Buffer
				_ = xml.EscapeText(&esc, []byte(val))
				fmt.Fprintf(&sheet, `<c r="%s" s="%d" t="inlineStr"><is><t>%s</t></is></c>`, ref, styleIdx, esc.String())
			}
		}
		sheet.WriteString(`</row>`)
	}
	sheet.WriteString(`</sheetData>`)
	if len(t.Merges) > 0 {
		fmt.Fprintf(&sheet, `<mergeCells count="%d">`, len(t.Merges))
		for _, m := range t.Merges {
			fmt.Fprintf(&sheet, `<mergeCell ref="%s%d:%s%d"/>`, ColName(m.C0), m.R0+1, ColName(m.C1), m.R1+1)
		}
		sheet.WriteString(`</mergeCells>`)
	}
	sheet.WriteString(`</worksheet>`)
	if err := writeEntry("xl/worksheets/sheet1.xml", sheet.String()); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ---------- 4. Document Recognition Exporters (.md,.tex,.docx,.pdf) ----------

// ExportDocumentMD writes Markdown and sibling `.png` figure assets into `dir`.
func ExportDocumentMD(dir, baseName, md string, figs map[string]*image.NRGBA) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	for name, im := range figs {
		if im == nil {
			continue
		}
		if err := writePNG(filepath.Join(dir, name), im); err != nil {
			return "", err
		}
	}
	outPath := filepath.Join(dir, baseName+".md")
	return outPath, os.WriteFile(outPath, []byte(md), 0o644)
}

func writePNG(path string, im *image.NRGBA) error {
	data, err := imgio.EncodePNG(im, imgio.Small)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// ExportDocumentLaTeX writes a compilable `.tex` file with images placed inside `snipglyph-assets/`.
func ExportDocumentLaTeX(dir, baseName, md string, figs map[string]*image.NRGBA) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if len(figs) > 0 {
		assetDir := filepath.Join(dir, "snipglyph-assets")
		if err := os.MkdirAll(assetDir, 0o755); err != nil {
			return "", err
		}
		for name, im := range figs {
			if im == nil {
				continue
			}
			if err := writePNG(filepath.Join(assetDir, name), im); err != nil {
				return "", err
			}
		}
	}
	var tex strings.Builder
	tex.WriteString("\\documentclass[11pt]{article}\n\\usepackage{amsmath,amssymb,graphicx}\n\\usepackage[utf8]{inputenc}\n\\begin{document}\n\n")
	for _, line := range strings.Split(md, "\n") {
		trim := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trim, "### "):
			tex.WriteString("\\subsubsection*{" + strings.TrimPrefix(trim, "### ") + "}\n")
		case strings.HasPrefix(trim, "## "):
			tex.WriteString("\\subsection*{" + strings.TrimPrefix(trim, "## ") + "}\n")
		case strings.HasPrefix(trim, "# "):
			tex.WriteString("\\section*{" + strings.TrimPrefix(trim, "# ") + "}\n")
		default:
			tex.WriteString(line + "\n")
		}
	}
	for name := range figs {
		fmt.Fprintf(&tex, "\n\\begin{center}\\includegraphics[width=0.85\\linewidth]{snipglyph-assets/%s}\\end{center}\n", name)
	}
	tex.WriteString("\n\\end{document}\n")
	outPath := filepath.Join(dir, baseName+".tex")
	return outPath, os.WriteFile(outPath, []byte(tex.String()), 0o644)
}

// ExportDocumentDOCX builds a self-contained OOXML Word `.docx` containing paragraphs, headings,
// native editable OMML formulas (for $$...$$ display blocks), and embedded PNG figures.
func ExportDocumentDOCX(md string, figs map[string]*image.NRGBA) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	writeFile := func(name string, data []byte) error {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}

	var docRels strings.Builder
	docRels.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	docRels.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)

	var body strings.Builder
	lines := strings.Split(md, "\n")
	inMath := false
	var mathBuf []string

	flushDisplayMath := func(latex string) {
		if native.Available() {
			if omml, err := native.ConvertMath(latex, native.MathOMML, true); err == nil {
				pure := pin.ExtractPureOMML(omml)
				if pure != "" {
					body.WriteString(`<w:p><m:oMathPara>` + pure + `</m:oMathPara></w:p>`)
					return
				}
			}
		}
		var esc bytes.Buffer
		_ = xml.EscapeText(&esc, []byte("$$ "+latex+" $$"))
		body.WriteString(`<w:p><w:r><w:t>` + esc.String() + `</w:t></w:r></w:p>`)
	}

	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "$$") {
			if inMath {
				inMath = false
				flushDisplayMath(strings.Join(mathBuf, "\n"))
				mathBuf = nil
				continue
			}
			if len(trim) > 4 && strings.HasSuffix(trim, "$$") {
				flushDisplayMath(strings.TrimSpace(trim[2 : len(trim)-2]))
				continue
			}
			inMath = true
			rest := strings.TrimSpace(strings.TrimPrefix(trim, "$$"))
			if rest != "" {
				mathBuf = append(mathBuf, rest)
			}
			continue
		}
		if inMath {
			mathBuf = append(mathBuf, line)
			continue
		}
		if trim == "" {
			continue
		}
		bold := false
		sizeHalfPt := 22
		if strings.HasPrefix(trim, "# ") {
			trim = strings.TrimPrefix(trim, "# ")
			bold, sizeHalfPt = true, 36
		} else if strings.HasPrefix(trim, "## ") {
			trim = strings.TrimPrefix(trim, "## ")
			bold, sizeHalfPt = true, 30
		} else if strings.HasPrefix(trim, "### ") {
			trim = strings.TrimPrefix(trim, "### ")
			bold, sizeHalfPt = true, 26
		}
		var esc bytes.Buffer
		_ = xml.EscapeText(&esc, []byte(trim))
		boldTag := ""
		if bold {
			boldTag = "<w:b/>"
		}
		fmt.Fprintf(&body, `<w:p><w:r><w:rPr>%s<w:sz w:val="%d"/></w:rPr><w:t xml:space="preserve">%s</w:t></w:r></w:p>`, boldTag, sizeHalfPt, esc.String())
	}

	// Embed PNG figures via OpenXML DrawingML.
	imgIdx := 1
	for _, im := range figs {
		if im == nil {
			continue
		}
		data, err := imgio.EncodePNG(im, imgio.Small)
		if err != nil {
			continue
		}
		mediaName := fmt.Sprintf("media/image%d.png", imgIdx)
		rID := fmt.Sprintf("rIdImg%d", imgIdx)
		_ = writeFile("word/"+mediaName, data)
		fmt.Fprintf(&docRels, `<Relationship Id="%s" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/image" Target="%s"/>`, rID, mediaName)
		cx := int64(min(600, im.Bounds().Dx())) * 9525
		cy := int64(min(800, im.Bounds().Dy())) * 9525
		fmt.Fprintf(&body, `<w:p><w:r><w:drawing><wp:inline xmlns:wp="http://schemas.openxmlformats.org/drawingml/2006/wordprocessingDrawing"><wp:extent cx="%d" cy="%d"/><wp:docPr id="%d" name="Image %d"/><a:graphic xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/picture"><pic:pic xmlns:pic="http://schemas.openxmlformats.org/drawingml/2006/picture"><pic:nvPicPr><pic:cNvPr id="%d" name="%s"/><pic:cNvPicPr/></pic:nvPicPr><pic:blipFill><a:blip r:embed="%s"/><a:stretch><a:fillRect/></a:stretch></pic:blipFill><pic:spPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="%d" cy="%d"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></pic:spPr></pic:pic></a:graphicData></a:graphic></wp:inline></w:drawing></w:r></w:p>`,
			cx, cy, imgIdx, imgIdx, imgIdx, mediaName, rID, cx, cy)
		imgIdx++
	}
	docRels.WriteString(`</Relationships>`)

	_ = writeFile("[Content_Types].xml", []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Default Extension="png" ContentType="image/png"/>
  <Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>
</Types>`))

	_ = writeFile("_rels/.rels", []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>
</Relationships>`))

	_ = writeFile("word/_rels/document.xml.rels", []byte(docRels.String()))
	_ = writeFile("word/document.xml", []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:m="http://schemas.openxmlformats.org/officeDocument/2006/math">
  <w:body>`+body.String()+`<w:sectPr/></w:body>
</w:document>`))

	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ExportDocumentPDF renders Markdown + inline RaTeX math via Blitz and packages it into a PDF 1.4 file.
func ExportDocumentPDF(md string, widthPx int) ([]byte, error) {
	if !native.Available() {
		return nil, errors.New("recog: native DLL unavailable for PDF rendering")
	}
	if widthPx <= 0 {
		widthPx = 820
	}
	sess, err := native.NewHTMLSession(md, true, uint32(widthPx), 1.5, false)
	if err != nil {
		return nil, err
	}
	defer sess.Close()
	mw, mh, err := sess.Measure(uint32(widthPx), 1.5)
	if err != nil {
		return nil, err
	}
	if mh < 200 {
		mh = 200
	}
	bgra, err := sess.RenderBGRA(uint32(max(widthPx, mw)), uint32(min(12000, mh+32)), 0)
	if err != nil {
		return nil, err
	}
	img := capture.BGRAToNRGBA(bgra.Pix, bgra.Width, bgra.Height, true)
	return save.Encode(img, save.FormatPDF, save.EncodeOptions{})
}

// ---------- 5. In-Place Image-to-Image Translation Compositor ----------

// BuildLineBlocks converts OCR lines directly into 1:1 translation blocks (raw line mode).
func BuildLineBlocks(lines []ocr.Line) []ai.TranslateBlock {
	out := make([]ai.TranslateBlock, 0, len(lines))
	for _, l := range lines {
		if strings.TrimSpace(l.Text) != "" {
			out = append(out, ai.TranslateBlock{Box: QuadBounds(l.Box), Source: l.Text})
		}
	}
	return out
}

// MergeLayoutBlocks groups visually adjacent OCR lines within the same column into
// coherent paragraph blocks while keeping distinct side-by-side columns separate.
func MergeLayoutBlocks(lines []ocr.Line) []ai.TranslateBlock {
	raw := BuildLineBlocks(lines)
	if len(raw) <= 1 {
		return raw
	}
	type item struct {
		box  image.Rectangle
		text string
	}
	items := make([]item, len(raw))
	for i, b := range raw {
		items[i] = item{box: b.Box, text: strings.TrimSpace(b.Source)}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if absInt(items[i].box.Min.Y-items[j].box.Min.Y) <= max(6, min(items[i].box.Dy(), items[j].box.Dy())/2) {
			return items[i].box.Min.X < items[j].box.Min.X
		}
		return items[i].box.Min.Y < items[j].box.Min.Y
	})

	type group struct {
		box      image.Rectangle
		lastLine image.Rectangle
		lines    []string
	}
	var groups []group
	for _, it := range items {
		best := -1
		for gi := len(groups) - 1; gi >= 0; gi-- {
			g := &groups[gi]
			lh := max(8, min(g.lastLine.Dy(), it.box.Dy()))
			vGap := it.box.Min.Y - g.lastLine.Max.Y
			if vGap < -lh/2 || vGap > int(float64(lh)*0.85) {
				continue
			}
			ovX0 := max(g.box.Min.X, it.box.Min.X)
			ovX1 := min(g.box.Max.X, it.box.Max.X)
			ovW := ovX1 - ovX0
			minW := max(1, min(g.box.Dx(), it.box.Dx()))
			leftAligned := absInt(g.box.Min.X-it.box.Min.X) <= lh*2
			if ovW <= 0 || (float64(ovW)/float64(minW) < 0.30 && !leftAligned) {
				continue
			}
			if it.box.Min.Y < g.lastLine.Max.Y-lh/3 && it.box.Min.X >= g.lastLine.Max.X-4 {
				continue
			}
			best = gi
			break
		}
		if best >= 0 {
			g := &groups[best]
			g.box = g.box.Union(it.box)
			g.lastLine = it.box
			g.lines = append(g.lines, it.text)
		} else {
			groups = append(groups, group{
				box:      it.box,
				lastLine: it.box,
				lines:    []string{it.text},
			})
		}
	}

	out := make([]ai.TranslateBlock, len(groups))
	for i, g := range groups {
		var sb strings.Builder
		for li, txt := range g.lines {
			if li > 0 {
				if endsWithCJK(g.lines[li-1]) && startsWithCJK(txt) {
					// No extra space between CJK lines.
				} else {
					sb.WriteByte(' ')
				}
			}
			sb.WriteString(txt)
		}
		out[i] = ai.TranslateBlock{Box: g.box, Source: sb.String()}
	}
	return out
}

func wrapTranslatedLines(text string, maxCharsPerLine int) []string {
	if maxCharsPerLine < 4 {
		maxCharsPerLine = 4
	}
	var out []string
	for _, para := range strings.Split(text, "\n") {
		rs := []rune(strings.TrimSpace(para))
		if len(rs) == 0 {
			continue
		}
		for len(rs) > 0 {
			if len(rs) <= maxCharsPerLine {
				out = append(out, string(rs))
				break
			}
			cut := maxCharsPerLine
			for k := cut; k > cut*2/3; k-- {
				if rs[k-1] == ' ' {
					cut = k
					break
				}
			}
			out = append(out, strings.TrimSpace(string(rs[:cut])))
			rs = rs[cut:]
		}
	}
	if len(out) == 0 {
		return []string{text}
	}
	return out
}

// RenderTranslatedImage clones `src`, samples local background color around each OCR text block,
// paints a seamless rounded cover patch, and renders translated text in place using crisp resvg
// system-font typography (supporting all 17 languages including CJK, Arabic, Thai, Cyrillic, Latin).
// target is the translation's target language; RTL targets lay blocks out right to left (empty
// or auto guesses from each block's text).
func RenderTranslatedImage(src *image.NRGBA, blocks []ai.TranslateBlock, target translate.Lang) *image.NRGBA {
	if src == nil {
		return nil
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	copy(out.Pix, src.Pix)

	for _, blk := range blocks {
		renderSingleBlockInto(out, src, blk, target)
	}
	return out
}

// RenderTranslatedBlock patches ONLY the edited block's padded region on dst (restoring
// src pixels first, then re-rendering that single block), avoiding an O(W*H) full-image
// clone and N-1 redundant resvg renders during inline translation editing.
func RenderTranslatedBlock(dst, src *image.NRGBA, blk ai.TranslateBlock, target translate.Lang) *image.NRGBA {
	if src == nil {
		return dst
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if dst == nil || dst.Bounds().Dx() != w || dst.Bounds().Dy() != h {
		dst = image.NewNRGBA(image.Rect(0, 0, w, h))
		copy(dst.Pix, src.Pix)
	}
	if blk.Box.Empty() {
		return dst
	}
	r := blk.Box.Intersect(image.Rect(0, 0, w, h))
	if r.Dx() < 8 || r.Dy() < 8 {
		return dst
	}
	padR := image.Rect(max(0, r.Min.X-2), max(0, r.Min.Y-2), min(w, r.Max.X+2), min(h, r.Max.Y+2))
	// Restore original pixels in padR if the user cleared the translated text.
	if strings.TrimSpace(blk.Translated) == "" {
		rowBytes := padR.Dx() * 4
		for y := padR.Min.Y; y < padR.Max.Y; y++ {
			so := (y-b.Min.Y)*src.Stride + (padR.Min.X-b.Min.X)*4
			do := y*dst.Stride + padR.Min.X*4
			copy(dst.Pix[do:do+rowBytes], src.Pix[so:so+rowBytes])
		}
		return dst
	}
	renderSingleBlockInto(dst, src, blk, target)
	return dst
}

// renderBlockPatch renders ONLY blk's padded box into a tiny standalone patch image so
// background goroutines can rasterize text off the UI thread without mutating translatedImg.
func renderBlockPatch(src *image.NRGBA, blk ai.TranslateBlock, target translate.Lang) (*image.NRGBA, image.Rectangle) {
	if src == nil || blk.Box.Empty() {
		return nil, image.Rectangle{}
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	r := blk.Box.Intersect(image.Rect(0, 0, w, h))
	if r.Dx() < 8 || r.Dy() < 8 {
		return nil, image.Rectangle{}
	}
	padR := image.Rect(max(0, r.Min.X-2), max(0, r.Min.Y-2), min(w, r.Max.X+2), min(h, r.Max.Y+2))
	bw, bh := padR.Dx(), padR.Dy()
	patch := image.NewNRGBA(image.Rect(0, 0, bw, bh))
	tr := strings.TrimSpace(blk.Translated)
	if tr == "" {
		rowBytes := bw * 4
		for y := 0; y < bh; y++ {
			so := (padR.Min.Y+y-b.Min.Y)*src.Stride + (padR.Min.X-b.Min.X)*4
			do := y * patch.Stride
			copy(patch.Pix[do:do+rowBytes], src.Pix[so:so+rowBytes])
		}
		return patch, padR
	}
	bg := sampleBoxBorderColor(src, r)
	for y := 0; y < bh; y++ {
		row := patch.Pix[y*patch.Stride:]
		for x := 0; x < bw; x++ {
			o := x * 4
			row[o] = bg.R
			row[o+1] = bg.G
			row[o+2] = bg.B
			row[o+3] = 255
		}
	}
	drawTranslatedBlockText(patch, bg, tr, image.Rect(0, 0, bw, bh), target)
	return patch, padR
}

func blitNRGBARect(dst, patch *image.NRGBA, dstX, dstY int) {
	if dst == nil || patch == nil {
		return
	}
	pb := patch.Bounds()
	db := dst.Bounds()
	bw, bh := pb.Dx(), pb.Dy()
	for y := 0; y < bh; y++ {
		ty := dstY + y
		if ty < db.Min.Y || ty >= db.Max.Y {
			continue
		}
		x0 := max(0, db.Min.X-dstX)
		x1 := min(bw, db.Max.X-dstX)
		if x0 >= x1 {
			continue
		}
		so := y*patch.Stride + x0*4
		do := (ty-dst.Rect.Min.Y)*dst.Stride + (dstX+x0-dst.Rect.Min.X)*4
		copy(dst.Pix[do:do+(x1-x0)*4], patch.Pix[so:so+(x1-x0)*4])
	}
}

func renderSingleBlockInto(out, src *image.NRGBA, blk ai.TranslateBlock, target translate.Lang) {
	tr := strings.TrimSpace(blk.Translated)
	if tr == "" || blk.Box.Empty() {
		return
	}
	w, h := out.Bounds().Dx(), out.Bounds().Dy()
	r := blk.Box.Intersect(image.Rect(0, 0, w, h))
	if r.Dx() < 8 || r.Dy() < 8 {
		return
	}
	bg := sampleBoxBorderColor(src, r)
	padR := image.Rect(max(0, r.Min.X-2), max(0, r.Min.Y-2), min(w, r.Max.X+2), min(h, r.Max.Y+2))
	for y := padR.Min.Y; y < padR.Max.Y; y++ {
		row := out.Pix[y*out.Stride:]
		for x := padR.Min.X; x < padR.Max.X; x++ {
			o := x * 4
			row[o] = bg.R
			row[o+1] = bg.G
			row[o+2] = bg.B
			row[o+3] = 255
		}
	}
	drawTranslatedBlockText(out, bg, tr, padR, target)
}

func drawTranslatedBlockText(out *image.NRGBA, bg color.NRGBA, tr string, padR image.Rectangle, target translate.Lang) {
	if !native.Available() {
		return
	}
	luma := 0.299*float64(bg.R) + 0.587*float64(bg.G) + 0.114*float64(bg.B)
	fgHex := "#111827"
	if luma < 128 {
		fgHex = "#F8FAFC"
	}
	bw, bh := padR.Dx(), padR.Dy()
	runeCount := float64(max(1, len([]rune(tr))))
	fontSize := math.Max(10, math.Min(22, math.Sqrt(float64(bw*bh)/(runeCount*1.05))))
	if bh < 34 {
		fontSize = math.Max(10, math.Min(float64(bh)*0.72, float64(bw)/math.Max(1, runeCount*0.75)))
	}
	maxCols := max(4, int(float64(bw-6)/(fontSize*0.78)))
	wrapped := wrapTranslatedLines(tr, maxCols)
	lineH := fontSize * 1.25
	if float64(len(wrapped))*lineH > float64(bh)-2 {
		scale := (float64(bh) - 2) / (float64(len(wrapped)) * lineH)
		fontSize = math.Max(9, fontSize*scale)
		lineH = fontSize * 1.22
	}
	svg := translatedBlockSVG(bw, bh, fgHex, fontSize, lineH, wrapped, translate.UseRTL(target, tr))
	if rendered, err := native.SVGToBGRA([]byte(svg), uint32(bw), uint32(bh), 1.0); err == nil {
		blitBGRAOver(out, rendered.Pix, rendered.Width, rendered.Height, padR.Min.X, padR.Min.Y)
	}
}

func translatedBlockSVG(bw, bh int, fgHex string, fontSize, lineH float64, wrapped []string, rtl bool) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d">`, bw, bh)
	startY := fontSize + max(0, (float64(bh)-float64(len(wrapped))*lineH)*0.45)
	for li, ln := range wrapped {
		if rtl {
			// resvg/usvg does not apply the SVG direction="rtl" attribute to BiDi
			// base levels, so wrap each rasterized line in Unicode RLI/PDI
			// (U+2067..U+2069) purely inside the throwaway SVG without mutating
			// the underlying translated text.
			fmt.Fprintf(&sb, `<text x="%d" y="%.1f" text-anchor="end" font-family="Microsoft YaHei UI, Segoe UI, Arial, sans-serif" font-size="%.1f" fill="%s">&#x2067;%s&#x2069;</text>`,
				max(3, bw-3), startY+float64(li)*lineH, fontSize, fgHex, html.EscapeString(ln))
		} else {
			fmt.Fprintf(&sb, `<text x="3" y="%.1f" font-family="Microsoft YaHei UI, Segoe UI, Arial, sans-serif" font-size="%.1f" fill="%s">%s</text>`,
				startY+float64(li)*lineH, fontSize, fgHex, html.EscapeString(ln))
		}
	}
	sb.WriteString("</svg>")
	return sb.String()
}

func sampleBoxBorderColor(img *image.NRGBA, r image.Rectangle) color.NRGBA {
	b := img.Bounds()
	var sr, sg, sb, cnt int64
	sample := func(x, y int) {
		if x < b.Min.X || x >= b.Max.X || y < b.Min.Y || y >= b.Max.Y {
			return
		}
		c := img.NRGBAAt(x, y)
		sr += int64(c.R)
		sg += int64(c.G)
		sb += int64(c.B)
		cnt++
	}
	for x := r.Min.X; x < r.Max.X; x += max(1, r.Dx()/12) {
		sample(x, max(b.Min.Y, r.Min.Y-2))
		sample(x, min(b.Max.Y-1, r.Max.Y+1))
	}
	for y := r.Min.Y; y < r.Max.Y; y += max(1, r.Dy()/6) {
		sample(max(b.Min.X, r.Min.X-2), y)
		sample(min(b.Max.X-1, r.Max.X+1), y)
	}
	if cnt == 0 {
		return color.NRGBA{255, 255, 255, 255}
	}
	return color.NRGBA{R: uint8(sr / cnt), G: uint8(sg / cnt), B: uint8(sb / cnt), A: 255}
}

func blitBGRAOver(dst *image.NRGBA, bgra []byte, sw, sh, ox, oy int) {
	db := dst.Bounds()
	for y := 0; y < sh; y++ {
		ty := oy + y
		if ty < db.Min.Y || ty >= db.Max.Y {
			continue
		}
		for x := 0; x < sw; x++ {
			tx := ox + x
			if tx < db.Min.X || tx >= db.Max.X {
				continue
			}
			so := (y*sw + x) * 4
			if so+3 >= len(bgra) {
				continue
			}
			a := bgra[so+3]
			if a == 0 {
				continue
			}
			// Premultiplied BGRA -> straight NRGBA over dst.
			sa := float64(a) / 255.0
			inv := 1.0 - sa
			do := (ty-db.Min.Y)*dst.Stride + (tx-db.Min.X)*4
			dst.Pix[do] = uint8(min(255.0, float64(bgra[so+2])+float64(dst.Pix[do])*inv))
			dst.Pix[do+1] = uint8(min(255.0, float64(bgra[so+1])+float64(dst.Pix[do+1])*inv))
			dst.Pix[do+2] = uint8(min(255.0, float64(bgra[so])+float64(dst.Pix[do+2])*inv))
			dst.Pix[do+3] = 255
		}
	}
}
