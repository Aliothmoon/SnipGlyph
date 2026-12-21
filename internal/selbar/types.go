package selbar

import (
	"math"
	"strings"
	"unicode"
)

// CaptureMethod identifies which tier captured a selection.
type CaptureMethod int

const (
	CaptureNone         CaptureMethod = 0
	CaptureUIAutomation CaptureMethod = 1
	CaptureAutoCopy     CaptureMethod = 2
	CaptureClipboard    CaptureMethod = 3
	CaptureDeferred     CaptureMethod = 4
)

func (m CaptureMethod) String() string {
	switch m {
	case CaptureUIAutomation:
		return "ui-automation"
	case CaptureAutoCopy:
		return "auto-copy"
	case CaptureClipboard:
		return "clipboard"
	case CaptureDeferred:
		return "deferred"
	default:
		return "none"
	}
}

// PosLevel describes the fidelity of selection screen geometry.
type PosLevel int

const (
	PosNone        PosLevel = 0
	PosMouseSingle PosLevel = 1 // Double-click or Hold point
	PosMouseDual   PosLevel = 2 // Drag or Shift-click endpoints
	PosSelFull     PosLevel = 3 // Exact UIA GetBoundingRectangles geometry
)

// Point is a physical screen pixel coordinate (supports negative coords on secondary monitors).
type Point struct {
	X int32
	Y int32
}

// DistanceSq returns the squared Euclidean distance between p and other.
func (p Point) DistanceSq(other Point) int64 {
	dx := int64(p.X) - int64(other.X)
	dy := int64(p.Y) - int64(other.Y)
	return dx*dx + dy*dy
}

// Rect is a physical screen pixel rectangle.
type Rect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

// MovedBeyond reports whether any of the four edges moved further than tol pixels.
// Comparing all four edges catches window resizes where top-left stays fixed.
func (r Rect) MovedBeyond(other Rect, tol int32) bool {
	abs := func(v int32) int32 {
		if v < 0 {
			return -v
		}
		return v
	}
	return abs(r.Left-other.Left) > tol ||
		abs(r.Top-other.Top) > tol ||
		abs(r.Right-other.Right) > tol ||
		abs(r.Bottom-other.Bottom) > tol
}

// Place chooses whether the floating toolbar sits above or below the avoided selection band.
type Place int

const (
	PlaceBelow Place = iota
	PlaceAbove
)

// Anchor describes a horizontal center and vertical keep-clear band in physical pixels.
// Keeping a band instead of a single Y point ensures flipping at a screen edge never covers
// the selected text itself.
type Anchor struct {
	X           int32
	AvoidTop    int32
	AvoidBottom int32
	Place       Place
}

// AnchorAt creates a point anchor with zero band height.
func AnchorAt(pt Point, place Place) Anchor {
	return Anchor{
		X:           pt.X,
		AvoidTop:    pt.Y,
		AvoidBottom: pt.Y,
		Place:       place,
	}
}

const (
	barGapTextDIP       = 8.0
	barGapMouseDIP      = 14.0
	typicalLineHeightIP = 20.0
	aboveBiasRatio      = 0.45
)

// Selection represents a captured text selection (or Hold / Deferred trigger) with screen geometry.
type Selection struct {
	Text        string
	HTML        string
	Deferred    bool
	Method      CaptureMethod
	PosLevel    PosLevel
	StartTop    Point
	StartBottom Point
	EndTop      Point
	EndBottom   Point
	MouseStart  Point
	MouseEnd    Point
	Process     string
	HWND        uintptr
	WindowTitle string
	BrowserURL  string
	TriggerKind TriggerKind
	IsEditable  bool
	PreferPlace BarPlacePolicy
	Profile     EffectiveProfile
}

// IsHold reports whether this selection was triggered by a stationary mouse hold.
func (s Selection) IsHold() bool {
	return s.TriggerKind == TriggerHold
}

// CanPaste reports whether Paste should be eligible for this selection.
func (s Selection) CanPaste() bool {
	return s.IsHold() || s.IsEditable
}

// CanCut reports whether Cut should be eligible for this selection.
func (s Selection) CanCut() bool {
	return s.IsEditable && !s.IsHold()
}

// IsEmpty reports whether there is nothing actionable to display a toolbar for.
func (s Selection) IsEmpty() bool {
	if s.IsHold() || s.CanPaste() || s.Deferred {
		return false
	}
	return strings.TrimSpace(s.Text) == ""
}

func (s Selection) lineHeightScaled(scale float64) int32 {
	if measured := s.StartBottom.Y - s.StartTop.Y; measured > 0 {
		return measured
	}
	return int32(math.Round(typicalLineHeightIP * max(1.0, scale)))
}

func (s Selection) draggedForward(lineH int32) bool {
	dy := s.MouseEnd.Y - s.MouseStart.Y
	absDY := dy
	if absDY < 0 {
		absDY = -absDY
	}
	if absDY <= lineH {
		return s.MouseEnd.X >= s.MouseStart.X
	}
	return dy > 0
}

func (s Selection) autoPlace(lineH int32) Place {
	switch s.PosLevel {
	case PosSelFull:
		selTop := min(s.StartTop.Y, s.EndTop.Y)
		selBottom := max(s.StartBottom.Y, s.EndBottom.Y)
		selH := max(lineH, selBottom-selTop)
		var cutY int32
		if selH > (lineH*3)/2 {
			cutY = selTop + int32(math.Round(float64(selH)*aboveBiasRatio))
		} else {
			cutY = selTop + int32(math.Round((aboveBiasRatio-0.5)*2.0*float64(lineH)))
		}
		if s.MouseEnd.Y < cutY {
			return PlaceAbove
		}
		return PlaceBelow
	case PosMouseDual:
		threshold := int32(math.Round((0.75 - aboveBiasRatio) * 2.0 * float64(lineH)))
		if s.MouseEnd.Y < s.MouseStart.Y-threshold {
			return PlaceAbove
		}
		return PlaceBelow
	default:
		return PlaceBelow
	}
}

// AnchorWith computes the toolbar keep-clear band and preferred side in physical pixels.
func (s Selection) AnchorWith(extraGapDIP int, scale float64) (Anchor, bool) {
	if s.PosLevel == PosNone {
		return Anchor{}, false
	}
	sc := max(1.0, scale)
	lineH := s.lineHeightScaled(sc)
	textGap := int32(math.Round((barGapTextDIP + float64(extraGapDIP)) * sc))
	mouseGap := int32(math.Round((barGapMouseDIP + float64(extraGapDIP)) * sc))

	var place Place
	switch s.PreferPlace {
	case BarPlaceAbove:
		place = PlaceAbove
	case BarPlaceBelow:
		place = PlaceBelow
	default:
		place = s.autoPlace(lineH)
	}

	switch s.PosLevel {
	case PosSelFull:
		selTop := min(s.StartTop.Y, s.EndTop.Y)
		selBottom := max(s.StartBottom.Y, s.EndBottom.Y)
		x := s.StartTop.X
		if s.draggedForward(lineH) {
			x = s.EndBottom.X
		}
		return Anchor{
			X:           x,
			AvoidTop:    selTop - textGap,
			AvoidBottom: selBottom + textGap,
			Place:       place,
		}, true
	case PosMouseDual:
		return Anchor{
			X:           s.MouseEnd.X,
			AvoidTop:    min(s.MouseStart.Y, s.MouseEnd.Y) - mouseGap,
			AvoidBottom: max(s.MouseStart.Y, s.MouseEnd.Y) + mouseGap,
			Place:       place,
		}, true
	case PosMouseSingle:
		return Anchor{
			X:           s.MouseEnd.X,
			AvoidTop:    s.MouseEnd.Y - mouseGap,
			AvoidBottom: s.MouseEnd.Y + mouseGap,
			Place:       place,
		}, true
	default:
		return Anchor{}, false
	}
}

// FitBarRect computes the final top-left physical pixel position for a bar of size (barWPx, barHPx)
// relative to anchor inside monitor workArea, flipping above/below and clamping inside edges.
func FitBarRect(anchor Anchor, barWPx, barHPx int32, workArea Rect, marginPx int32) (x, y int32, finalPlace Place) {
	aboveY := anchor.AvoidTop - barHPx
	belowY := anchor.AvoidBottom

	fitsAbove := aboveY >= workArea.Top+marginPx
	fitsBelow := belowY+barHPx <= workArea.Bottom-marginPx

	var placedAbove bool
	if anchor.Place == PlaceAbove {
		placedAbove = fitsAbove || !fitsBelow
	} else {
		placedAbove = !fitsBelow && fitsAbove
	}

	if placedAbove {
		y = aboveY
		finalPlace = PlaceAbove
	} else {
		y = belowY
		finalPlace = PlaceBelow
	}

	minY := workArea.Top + marginPx
	maxY := max(minY, workArea.Bottom-barHPx-marginPx)
	y = min(maxY, max(minY, y))

	x = anchor.X - barWPx/2
	minX := workArea.Left + marginPx
	maxX := max(minX, workArea.Right-barWPx-marginPx)
	x = min(maxX, max(minX, x))
	return x, y, finalPlace
}

// CleanUIAText removes U+FFFC inline object placeholders and collapses surrounding Chromium newlines.
func CleanUIAText(raw string) string {
	const objReplacement = '\uFFFC'
	if !strings.ContainsRune(raw, objReplacement) {
		return raw
	}
	runes := []rune(raw)
	out := make([]rune, 0, len(runes))
	for i := 0; i < len(runes); i++ {
		if runes[i] != objReplacement {
			out = append(out, runes[i])
			continue
		}
		if i+1 < len(runes) && runes[i+1] == '\n' {
			i++
		}
		if len(out) > 0 && out[len(out)-1] == '\n' {
			out = out[:len(out)-1]
		}
	}
	return string(out)
}

// IsMeaningfulText returns true when s contains at least one non-whitespace, non-control rune.
func IsMeaningfulText(s string) bool {
	for _, r := range s {
		if !unicode.IsSpace(r) && !unicode.IsControl(r) {
			return true
		}
	}
	return false
}
