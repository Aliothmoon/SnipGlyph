//go:build windows

// Package native provides statically linked FFI bindings to SnipGlyph's Rust
// engine (RaTeX math rendering/conversion, Blitz HTML/Markdown rendering,
// resvg SVG rasterization, rxing 20+ industrial barcodes, and WebP/GIF encoding).
package native

import "errors"

const expectedABIVersion = 1

// ErrUnavailable is returned only when built with CGO_ENABLED=0 without static linking.
var ErrUnavailable = errors.New("snipglyph native static engine unavailable")

// MathFormat selects the target output format for ConvertMath.
type MathFormat uint32

const (
	MathML    MathFormat = 1
	MathOMML  MathFormat = 2
	MathTypst MathFormat = 3
	AsciiMath MathFormat = 4
)

// PointerKind mirrors sg_html_pointer event kinds.
type PointerKind uint32

const (
	PointerMove  PointerKind = 0
	PointerDown  PointerKind = 1
	PointerUp    PointerKind = 2
	PointerLeave PointerKind = 3
)

// BarcodeHit is a single decoded QR or industrial barcode.
type BarcodeHit struct {
	Format string       `json:"format"`
	Text   string       `json:"text"`
	Points [][2]float32 `json:"points"`
}

// BGRAImage holds premultiplied BGRA8888 pixels compatible with Direct2D ID2D1Bitmap1.
type BGRAImage struct {
	Width  int
	Height int
	Pix    []byte
}
