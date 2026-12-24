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

// ExifInfo holds structured camera/photo metadata parsed from EXIF blocks.
type ExifInfo struct {
	CameraMake   string   `json:"camera_make,omitempty"`
	CameraModel  string   `json:"camera_model,omitempty"`
	LensModel    string   `json:"lens_model,omitempty"`
	ExposureTime string   `json:"exposure_time,omitempty"`
	FNumber      string   `json:"f_number,omitempty"`
	ISO          string   `json:"iso,omitempty"`
	FocalLength  string   `json:"focal_length,omitempty"`
	DateTaken    string   `json:"date_taken,omitempty"`
	GPSLat       *float64 `json:"gps_lat,omitempty"`
	GPSLon       *float64 `json:"gps_lon,omitempty"`
}

// ImageMeta mirrors imgcodec::ImageMetaJson from snipglyph_native.
type ImageMeta struct {
	Width        int      `json:"width"`
	Height       int      `json:"height"`
	Kind         string   `json:"kind"` // "static" | "animated" | "multipage" | "vector"
	FrameCount   int      `json:"frame_count"`
	Orientation  uint8    `json:"orientation"`
	BitsPerPixel uint8    `json:"bits_per_pixel"`
	HasAlpha     bool     `json:"has_alpha"`
	IsHDR        bool     `json:"is_hdr"`
	Format       string   `json:"format"`
	EXIF         ExifInfo `json:"exif"`
	GenPrompt    string   `json:"gen_prompt,omitempty"`
	HasICC       bool     `json:"has_icc"`
}

// AnimInfo describes a streaming animation opened in Rust.
type AnimInfo struct {
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	FrameCount int    `json:"frame_count"`
	LoopCount  int    `json:"loop_count"`
	Format     string `json:"format"`
}

// AnimFrame is one composited premultiplied BGRA8888 frame from AnimDecoder.
type AnimFrame struct {
	Image   BGRAImage
	DelayMs int
	Index   int
}

// ResizeFilter selects the SIMD resampling kernel used by ResizeRGBA.
type ResizeFilter uint32

const (
	ResizeLanczos3   ResizeFilter = 0
	ResizeCatmullRom ResizeFilter = 1
	ResizeBilinear   ResizeFilter = 2
	ResizeNearest    ResizeFilter = 3
)

// ZlibBound returns a size that n compressed bytes never exceed.
func ZlibBound(n int) int { return n + n/512 + 64 }

// ExportParams mirrors export::ExportParams in snipglyph_native.
type ExportParams struct {
	Format        string   `json:"format"`
	Lossless      bool     `json:"lossless"`
	Quality       uint8    `json:"quality"`
	Effort        uint8    `json:"effort"`
	OptimizeAlpha bool     `json:"optimize_alpha"`
	PNGQuantize   bool     `json:"png_quantize"`
	PNGColors     uint16   `json:"png_colors"`
	PNGDither     bool     `json:"png_dither"`
	NearLossless  bool     `json:"near_lossless"`
	Chroma444     bool     `json:"chroma_444"`
	Progressive   bool     `json:"progressive"`
	MatteRGB      [3]uint8 `json:"matte_rgb"`
	MetadataMode  string   `json:"metadata_mode"` // "privacy" | "keep" | "strip"
	ConvertSRGB   bool     `json:"convert_srgb"`
	MaxThreads    uint32   `json:"max_threads"` // 0=auto rayon, 1=single-threaded for batch workers
}
