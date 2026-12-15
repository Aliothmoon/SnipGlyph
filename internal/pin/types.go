// Package pin implements complete 7-type screen pinning system
// (Image with auto-OCR & 1..8/0 transforms, Text with DirectWrite plain & Blitz
// rich HTML/Markdown, Color, File, Animated Dynamic GIF/APNG/WebP, RaTeX Formula
// with Word OMML.docx export, and Windows-only Live Window Pin) plus Pin Groups,
// 3-state lifecycle (Hide/Close/Destroy), Thumbnail ROI, and Mouse Click-Through.
package pin

import (
	"archive/zip"
	"bytes"
	"image"
	"math"
	"path/filepath"
	"strings"
	"time"

	"SnipGlyph/internal/colorpick"
	"SnipGlyph/internal/native"
)

// PinKind identifies each of 7 pin content types.
type PinKind string

const (
	KindImage   PinKind = "image"
	KindText    PinKind = "text"
	KindColor   PinKind = "color"
	KindFile    PinKind = "file"
	KindDynamic PinKind = "dynamic"
	KindFormula PinKind = "formula"
	KindWindow  PinKind = "window" // Windows-only live mirrored window region
)

// PinState models exact 3-state lifecycle (+ permanent Destroyed).
type PinState string

const (
	StateOpen      PinState = "open"
	StateHidden    PinState = "hidden" // Invisible, still unclosed (restored by Hide/Show All)
	StateClosed    PinState = "closed" // Saved in group history (restored by Ctrl+3)
	StateDestroyed PinState = "destroyed"
)

// AlphaMode controls transparent PNG behavior on Image Pins (`透明图层`).
type AlphaMode int

const (
	AlphaCheckerboard AlphaMode = iota // Checkerboard background (default)
	AlphaAcceptMouse                   // Visually transparent, clickable
	AlphaIgnoreMouse                   // Visually transparent & transparent pixels click-through
)

// TransformState stores Image/Window Pin processing shortcuts (`1..8/0`).
type TransformState struct {
	Rot90      int  `json:"rot90"`      // 0..3 clockwise 90-degree turns (`1`/`2`)
	FlipH      bool `json:"flip_h"`     // (`3`)
	FlipV      bool `json:"flip_v"`     // (`4`)
	Grayscale  bool `json:"grayscale"`  // (`5`)
	Invert     bool `json:"invert"`     // (`6`)
	Brightness int  `json:"brightness"` // -100..+100 in 10% steps (`7`/`8`)
}

// PinGroup is a named, colored workspace of pins (`贴图分组`).
type PinGroup struct {
	ID            int64     `json:"id"`
	Name          string    `json:"name"`
	ColorHex      string    `json:"color_hex"`
	SortOrder     int       `json:"sort_order"`
	IsDefault     bool      `json:"is_default"`
	CreatedAt     time.Time `json:"created_at"`
	UnclosedCount int       `json:"unclosed_count"` // X in X/Y badge
	TotalCount    int       `json:"total_count"`    // Y in X/Y badge
}

// PinRecord is the persistent representation stored in SQLite `pins.db`.
type PinRecord struct {
	ID        int64          `json:"id"`
	GroupID   int64          `json:"group_id"`
	Kind      PinKind        `json:"kind"`
	State     PinState       `json:"state"`
	Title     string         `json:"title"`
	X         int            `json:"x"`
	Y         int            `json:"y"`
	Width     int            `json:"width"`
	Height    int            `json:"height"`
	Zoom      float64        `json:"zoom"`
	Opacity   float64        `json:"opacity"` // 0.10..1.00
	TopMost   bool           `json:"topmost"`
	Locked    bool           `json:"locked"`
	Shadow    bool           `json:"shadow"`
	IgnoreFmt bool           `json:"ignore_fmt"` // Text pin F toggle
	AlphaMode AlphaMode      `json:"alpha_mode"`
	Transform TransformState `json:"transform"`
	TextBody  string         `json:"text_body"`            // Plain text, color string, or LaTeX formula
	HTMLBody  string         `json:"html_body"`            // Rich CF_HTML / Markdown
	BlobPath  string         `json:"blob_path"`            // Internal copy of PNG / GIF / WebP / APNG
	AnnotJSON string         `json:"annot_json,omitempty"` // Persisted vector/mosaic annotations for KindImage
	Files     []string       `json:"files"`                // Path references for KindFile
	CreatedAt time.Time      `json:"created_at"`
	ClosedAt  time.Time      `json:"closed_at"`
}

// AutoClassifyClipboard implements exact Ctrl+2 auto-dispatch priority:
// Files (single static image -> Image; single animated -> Dynamic; else File) ->
// Image bitmap -> Color string -> LaTeX formula -> Text (HTML/Markdown/Plain).
func AutoClassifyClipboard(plainText, htmlText string, img *image.NRGBA, files []string) PinKind {
	if len(files) == 1 {
		ext := strings.ToLower(filepath.Ext(files[0]))
		switch ext {
		case ".gif", ".webp", ".apng":
			return KindDynamic
		case ".png", ".jpg", ".jpeg", ".bmp", ".tif", ".tiff", ".ico":
			return KindImage
		default:
			return KindFile
		}
	}
	if len(files) > 1 {
		return KindFile
	}
	if img != nil && !img.Bounds().Empty() {
		return KindImage
	}
	trimmed := strings.TrimSpace(plainText)
	if trimmed != "" {
		if _, ok := colorpick.ParseColor(trimmed); ok {
			return KindColor
		}
		if native.IsFormula(trimmed) {
			return KindFormula
		}
		return KindText
	}
	if strings.TrimSpace(htmlText) != "" {
		return KindText
	}
	return ""
}

// DisplayToSource maps a point of the transformed image (continuous pixel coordinates)
// back to the sw x sh source image, undoing ApplyImageTransform's rotation and flips.
func DisplayToSource(x, y float32, sw, sh int, tr TransformState) (float32, float32) {
	w, h := float32(sw), float32(sh)
	var tx, ty float32
	switch ((tr.Rot90 % 4) + 4) % 4 {
	case 0:
		tx, ty = x, y
	case 1: // 90 CW
		tx, ty = y, h-x
	case 2:
		tx, ty = w-x, h-y
	case 3: // 90 CCW
		tx, ty = w-y, x
	}
	if tr.FlipH {
		tx = w - tx
	}
	if tr.FlipV {
		ty = h - ty
	}
	return tx, ty
}

// ApplyImageTransform applies `1..8/0` image processing transforms cleanly.
// IsIdentity reports whether tr leaves pixels and orientation unchanged.
func (tr TransformState) IsIdentity() bool {
	return ((tr.Rot90%4)+4)%4 == 0 && !tr.FlipH && !tr.FlipV && !tr.Grayscale && !tr.Invert && tr.Brightness == 0
}

func ApplyImageTransform(src *image.NRGBA, tr TransformState) *image.NRGBA {
	if src == nil || src.Bounds().Empty() || tr.IsIdentity() {
		return src
	}
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	rot := ((tr.Rot90 % 4) + 4) % 4
	dw, dh := sw, sh
	if rot == 1 || rot == 3 {
		dw, dh = sh, sw
	}
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	bFactor := 1.0 + float64(tr.Brightness)/100.0
	if bFactor < 0.05 {
		bFactor = 0.05
	}

	for sy := 0; sy < sh; sy++ {
		for sx := 0; sx < sw; sx++ {
			so := sy*src.Stride + sx*4
			r, g, b, a := src.Pix[so], src.Pix[so+1], src.Pix[so+2], src.Pix[so+3]

			if tr.Grayscale {
				lum := byte(math.Round(0.299*float64(r) + 0.587*float64(g) + 0.114*float64(b)))
				r, g, b = lum, lum, lum
			}
			if tr.Invert {
				r, g, b = 255-r, 255-g, 255-b
			}
			if tr.Brightness != 0 {
				r = clampByte(float64(r) * bFactor)
				g = clampByte(float64(g) * bFactor)
				b = clampByte(float64(b) * bFactor)
			}

			tx, ty := sx, sy
			if tr.FlipH {
				tx = sw - 1 - tx
			}
			if tr.FlipV {
				ty = sh - 1 - ty
			}
			var dx, dy int
			switch rot {
			case 0:
				dx, dy = tx, ty
			case 1: // 90 CW
				dx, dy = sh-1-ty, tx
			case 2: // 180
				dx, dy = sw-1-tx, sh-1-ty
			case 3: // 90 CCW
				dx, dy = ty, sw-1-tx
			}
			do := dy*dst.Stride + dx*4
			dst.Pix[do] = r
			dst.Pix[do+1] = g
			dst.Pix[do+2] = b
			dst.Pix[do+3] = a
		}
	}
	return dst
}

func clampByte(v float64) byte {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return byte(math.Round(v))
}

// ExtractPureOMML unwraps PowerPoint `<a14:m>...</a14:m>` wrappers from deckmint-math into Word `<m:oMathPara>`.
func ExtractPureOMML(omml string) string {
	s := strings.TrimSpace(omml)
	if start := strings.Index(s, "<m:oMathPara"); start >= 0 {
		if end := strings.LastIndex(s, "</m:oMathPara>"); end > start {
			return s[start : end+len("</m:oMathPara>")]
		}
	}
	if start := strings.Index(s, "<m:oMath"); start >= 0 {
		if end := strings.LastIndex(s, "</m:oMath>"); end > start {
			return "<m:oMathPara>" + s[start:end+len("</m:oMath>")] + "</m:oMathPara>"
		}
	}
	return s
}

// BuildDOCXWithOMML constructs a valid minimal Word `.docx` containing an editable native OMML equation.
func BuildDOCXWithOMML(ommlFragments ...string) ([]byte, error) {
	var body strings.Builder
	for _, frag := range ommlFragments {
		pure := ExtractPureOMML(frag)
		if pure == "" {
			continue
		}
		body.WriteString("<w:p>")
		body.WriteString(pure)
		body.WriteString("</w:p>")
	}

	contentTypes := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>
</Types>`

	rootRels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>
</Relationships>`

	docXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:m="http://schemas.openxmlformats.org/officeDocument/2006/math">
  <w:body>` + body.String() + `<w:sectPr/></w:body>
</w:document>`

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	files := map[string]string{
		"[Content_Types].xml": contentTypes,
		"_rels/.rels":         rootRels,
		"word/document.xml":   docXML,
	}
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write([]byte(content)); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
