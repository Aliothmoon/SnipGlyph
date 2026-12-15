// Package annotate implements complete 13-tool vector and layer annotation
// system (Geometry with sector/ring, 10-shape curved Arrows with comments, Broken-line
// with wavy/fill, Pencil, Multiply Highlighter, Text with pointer arrow, 5x5 Serial
// badges, Mosaic, Auto-Mosaic, non-destructive Rect Eraser, multi-Spotlight, Magnifier,
// and dynamic Watermark).
package annotate

import "image/color"

// ToolKind identifies each of 13 annotation tools.
type ToolKind int

const (
	ToolNone ToolKind = iota
	ToolGeometry
	ToolSpotlight
	ToolArrow
	ToolBrokenLine
	ToolMagnifier
	ToolSerial
	ToolPencil
	ToolHighlighter
	ToolMosaic
	ToolAutoMosaic
	ToolText
	ToolWatermark
	ToolEraser
	ToolAngle
)

// ReEditMode mirrors `标注二次编辑` setting.
type ReEditMode string

const (
	ReEditEnabled        ReEditMode = "enabled"
	ReEditDisabled       ReEditMode = "disabled"
	ReEditStrictDisabled ReEditMode = "strict_disabled"
	ReEditTextOnly       ReEditMode = "text_only"
)

// DashStyle covers 5 standard stroke styles plus Broken-line wavy & fill.
type DashStyle int

const (
	DashSolid DashStyle = iota
	DashDashed
	DashDotted
	DashDashDot
	DashDashDotDot
	DashWavy
	DashFilled
)

// GeometryShape selects Rectangle vs Ellipse.
type GeometryShape int

const (
	ShapeRect GeometryShape = iota
	ShapeEllipse
	ShapeBracket
)

// ArrowShape covers all 10 arrow variants across 6 groups.
type ArrowShape int

const (
	ArrowStraight ArrowShape = iota
	ArrowStraightBoth
	ArrowLine
	ArrowLineBoth
	ArrowSolid
	ArrowSolidBoth
	ArrowContour
	ArrowFilled
	ArrowDimLine
	ArrowDimArrow
)

// EndpointMarker configures Broken-line start/end decorations.
type EndpointMarker int

const (
	MarkerNone EndpointMarker = iota
	MarkerArrow
	MarkerDot
	MarkerDiamond
	MarkerSlash
	MarkerCross
)

// HighlighterMode selects rounded-cap line vs solid rectangle.
type HighlighterMode int

const (
	HighlighterLine HighlighterMode = iota
	HighlighterRect
)

// BlendMode selects Multiply (default) vs Semi-transparent alpha wash.
type BlendMode int

const (
	BlendMultiply BlendMode = iota
	BlendAlpha
)

// SerialFormat covers 5 numbering formats.
type SerialFormat int

const (
	SerialArabic     SerialFormat = iota // 1, 2, 3
	SerialRoman                          // I, II, III
	SerialLowerAlpha                     // a, b, c
	SerialUpperAlpha                     // A, B, C
	SerialChinese                        // 一, 二, 三
)

// SerialStyle covers 5 visual badge appearances.
type SerialStyle int

const (
	SerialSolidCircle SerialStyle = iota
	SerialOutlinedCircle
	SerialHollowCircle
	SerialTextOnly
	SerialRoundedSquare
)

// MosaicMode selects Pixelate, Gaussian Blur, or Solid Fill.
type MosaicMode int

const (
	MosaicPixelate MosaicMode = iota
	MosaicBlur
	MosaicSolidFill
	MosaicInpaint
)

// MagnifierConnector covers 4 magnifier connector line styles.
type MagnifierConnector int

const (
	ConnectorLine MagnifierConnector = iota
	ConnectorDotLine
	ConnectorShape
	ConnectorHidden
)

// WatermarkPosition covers all 8 watermark placements.
type WatermarkPosition int

const (
	WatermarkTile WatermarkPosition = iota
	WatermarkTopLeft
	WatermarkTopCenter
	WatermarkTopRight
	WatermarkCenter
	WatermarkBottomLeft
	WatermarkBottomCenter
	WatermarkBottomRight
)

// WrapMode mirrors Text annotation auto-wrap setting.
type WrapMode string

const (
	WrapNone           WrapMode = "none"
	WrapAnywhere       WrapMode = "anywhere"
	WrapWordOrAnywhere WrapMode = "word_or_anywhere"
)

// PIICategory classifies Auto-Mosaic detected targets.
type PIICategory string

const (
	PIIPhone     PIICategory = "phone"
	PIIEmail     PIICategory = "email"
	PIIIP        PIICategory = "ip"
	PIIURL       PIICategory = "url"
	PIINickname  PIICategory = "nickname"
	PIIAvatar    PIICategory = "avatar"
	PIIQRCode    PIICategory = "qrcode"
	PIIPlainText PIICategory = "text"
)

// Color is straight RGBA8.
type Color = color.NRGBA

// Pt is a 2D canvas coordinate in base image pixels.
type Pt struct {
	X, Y float32
}

// RectF is a floating-point rectangle in base image pixels.
type RectF struct {
	X, Y, W, H float32
}

func (r RectF) Normalized() RectF {
	if r.W < 0 {
		r.X += r.W
		r.W = -r.W
	}
	if r.H < 0 {
		r.Y += r.H
		r.H = -r.H
	}
	return r
}

// AutoMosaicTarget is a single detected privacy/text region on the canvas.
type AutoMosaicTarget struct {
	Rect       RectF
	Category   PIICategory
	ContentKey string // Identical content shares this key for `同步操作`
	Masked     bool
}

// WatermarkSpec configures the canvas-wide dynamic text watermark overlay.
type WatermarkSpec struct {
	Text      string            `json:"text"`
	Position  WatermarkPosition `json:"position"`
	Opacity   int               `json:"opacity"`   // 10..100, default 30
	FontSize  int               `json:"font_size"` // 8..80, default 18
	Spacing   int               `json:"spacing"`   // 0..100, default 20 (Tile only)
	Color     Color             `json:"color"`
	Stroke    bool              `json:"stroke"` // Auto-contrasting outline
	FontName  string            `json:"font_name"`
	TileAngle float32           `json:"tile_angle"` // Default -30 deg
}

// DefaultWatermarkSpec returns default watermark configuration.
func DefaultWatermarkSpec() WatermarkSpec {
	return WatermarkSpec{
		Position:  WatermarkTile,
		Opacity:   30,
		FontSize:  18,
		Spacing:   20,
		Color:     Color{R: 128, G: 128, B: 128, A: 255},
		Stroke:    false,
		FontName:  "Microsoft YaHei UI",
		TileAngle: -30,
	}
}

// Item is a single annotation entity stored in Document.Items.
type Item struct {
	ID      uint64
	Tool    ToolKind
	Color   Color
	Opacity float32 // 0.0..1.0

	// Common geometry
	Rect        RectF
	Start, End  Pt
	Points      []Pt
	StrokeWidth float32
	Dash        DashStyle
	Filled      bool
	CornerRad   float32
	RotationDeg float32

	// Geometry ellipse sector / annular sector / ring
	GeoShape   GeometryShape
	StartAngle float32 // degrees
	SweepAngle float32 // 0 or 360 = full ellipse; <360 = sector
	InnerRatio float32 // 0 = solid/outline ellipse; >0..0.95 = annular sector / ring

	// Arrow
	ArrowShape    ArrowShape
	ArrowOutline  bool
	HasBend       bool
	BendPt        Pt
	Comment       string
	CommentFollow bool
	CommentColor  Color
	CommentBg     Color
	CommentHasBg  bool
	CommentSize   float32

	// Broken-line
	SmoothCurve bool
	StartMarker EndpointMarker
	EndMarker   EndpointMarker
	RoundJoin   bool
	RoundCap    bool

	// Arrow endpoint binding & engineering measurement
	StartBindID     uint64
	EndBindID       uint64
	StartBindAnchor Pt
	EndBindAnchor   Pt
	ScalePxPerUnit  float32 // calibrated pixels per physical unit (e.g. px/mm)
	ScaleUnit       string  // "px", "mm", "cm", "m"
	ShowMeasure     bool    // auto-display distance readout on dim arrows
	Angle360        bool    // 360-degree reflex toggle for ToolAngle
	AnglePrecision  int     // decimal places (0 = 1 deg, 1 = 0.1 deg)

	// Pencil
	SmoothStroke  bool
	SpeedPressure bool
	PointWidths   []float32

	// Highlighter
	HighlighterMode HighlighterMode
	Blend           BlendMode

	// Text
	Text          string
	FontName      string
	FontSize      float32
	Bold          bool
	Italic        bool
	TextStroke    bool
	TextStrokeW   float32
	TextStrokeCol Color
	TextBg        bool
	TextBgCol     Color
	TextBgOpacity float32
	TextBgRadius  float32
	TextBgPad     float32
	HasArrow      bool
	ArrowTip      Pt
	Wrap          WrapMode

	// Serial
	SerialFormat  SerialFormat
	SerialStyle   SerialStyle
	SerialNumber  int
	SerialSize    float32
	SerialFgColor Color
	NoteText      string
	NotePos       Pt
	NoteLeader    bool

	// Mosaic / Eraser
	MosaicMode     MosaicMode
	MosaicBrush    bool // true = freehand brush (non-re-editable); false = rect
	MosaicStrength int  // pixel block size or blur radius
	EraserBrush    bool // true = brush; false = non-destructive rect mask

	// Magnifier
	MagShape      GeometryShape
	MagZoom       float32 // 1.0..8.0 (default 1.5)
	LensCenter    Pt
	MagConnector  MagnifierConnector
	MagEraseMarks bool // default true: sample base image only
	MagAntiAlias  bool // default true
	MagShadow     bool // default false
}

// Clone deep-copies an Item (for undo snapshots and Alt+Drag duplication).
func (it *Item) Clone() *Item {
	cp := *it
	if len(it.Points) > 0 {
		cp.Points = make([]Pt, len(it.Points))
		copy(cp.Points, it.Points)
	}
	if len(it.PointWidths) > 0 {
		cp.PointWidths = make([]float32, len(it.PointWidths))
		copy(cp.PointWidths, it.PointWidths)
	}
	return &cp
}

// IsReEditable reports whether this item supports secondary selection & editing under rules.
func (it *Item) IsReEditable(mode ReEditMode, rectEraserReEdit bool) bool {
	if mode == ReEditDisabled || mode == ReEditStrictDisabled {
		return false
	}
	if mode == ReEditTextOnly && it.Tool != ToolText {
		return false
	}
	switch it.Tool {
	case ToolPencil, ToolWatermark:
		return false
	case ToolMosaic:
		return !it.MosaicBrush
	case ToolEraser:
		return !it.EraserBrush && rectEraserReEdit
	default:
		return true
	}
}

// DefaultCommonPalette returns default common annotation color swatches.
func DefaultCommonPalette() []Color {
	return []Color{
		{R: 232, G: 39, B: 39, A: 255},   // Red
		{R: 255, G: 136, B: 0, A: 255},   // Orange
		{R: 245, G: 200, B: 0, A: 255},   // Yellow
		{R: 34, G: 180, B: 75, A: 255},   // Green
		{R: 4, G: 133, B: 247, A: 255},   // Accent Blue
		{R: 138, G: 66, B: 245, A: 255},  // Purple
		{R: 255, G: 255, B: 255, A: 255}, // White
		{R: 28, G: 28, B: 28, A: 255},    // Near-black
	}
}

// DefaultHighlighterPalette returns independent highlighter color swatches (Yellow first).
func DefaultHighlighterPalette() []Color {
	return []Color{
		{R: 255, G: 238, B: 51, A: 255},  // Yellow (default)
		{R: 110, G: 235, B: 131, A: 255}, // Lime Green
		{R: 92, G: 214, B: 255, A: 255},  // Cyan
		{R: 255, G: 145, B: 185, A: 255}, // Pink
		{R: 255, G: 186, B: 82, A: 255},  // Peach/Orange
		{R: 196, G: 152, B: 255, A: 255}, // Lavender
	}
}

// ToolbarColumn defines one top-level column in customizable annotation toolbar.
type ToolbarColumn struct {
	Tools []ToolKind `json:"tools"` // Tools[0] = top-level primary icon; Tools[1:] = 2nd-level dropdown
}

// DefaultToolbarColumns returns exact 7-column default grouping of all 13 annotation tools.
