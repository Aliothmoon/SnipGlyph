//go:build windows

package gfx

import (
	"fmt"
	"sync/atomic"

	"SnipGlyph/internal/gfx/com"
)

// TextAlign controls horizontal text alignment.
type TextAlign uint8

const (
	AlignLeading TextAlign = iota
	AlignTrailing
	AlignCenter
)

// TextVAlign controls vertical paragraph alignment.
type TextVAlign uint8

const (
	VAlignNear TextVAlign = iota
	VAlignFar
	VAlignCenter
)

// TextStyle fully describes a cached IDWriteTextFormat configuration.
type TextStyle struct {
	Family      string
	Size        float32 // DIPs
	Weight      uint32  // e.g. 400 regular, 500 medium, 600 semibold
	Italic      bool
	Locale      string
	Align       TextAlign
	VAlign      TextVAlign
	Wrap        bool
	Ellipsis    bool
	LineSpacing float32 // 0 = default; >0 = uniform line height in DIPs
	Tabular     bool    // enable OpenType 'tnum' tabular numerals
}

// Device owns the process-wide Direct3D 11, DXGI, DirectComposition, Direct2D,
// and DirectWrite factories/devices shared by all SnipGlyph windows.
// Must be created and used on the single UI thread.
type Device struct {
	D3D         *com.ID3D11Device
	D3DCtx      *com.ID3D11DeviceContext
	DXGI        *com.IDXGIDevice
	Factory2    *com.IDXGIFactory2
	DComp       *com.IDCompositionDevice
	D2DFactory  *com.ID2D1Factory1
	D2DDev      *com.ID2D1Device
	DWrite      *com.IDWriteFactory
	TextParams  *com.IDWriteRenderingParams
	Tabular     *com.IDWriteTypography
	RoundStroke *com.ID2D1StrokeStyle
	IsWARP      bool

	epoch      atomic.Uint64
	formats    map[TextStyle]*com.IDWriteTextFormat
	ellipsis   map[TextStyle]*com.IDWriteInlineObject
	preferWARP bool
}

// NewDevice initializes the shared GPU/DirectWrite pipeline.
func NewDevice(preferWARP bool) (*Device, error) {
	d := &Device{
		formats:    make(map[TextStyle]*com.IDWriteTextFormat),
		ellipsis:   make(map[TextStyle]*com.IDWriteInlineObject),
		preferWARP: preferWARP,
	}
	if err := d.init(); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

func (d *Device) init() error {
	var err error
	if d.D3D, d.D3DCtx, d.IsWARP, err = com.CreateD3D11Device(d.preferWARP); err != nil {
		return fmt.Errorf("d3d11: %w", err)
	}
	if d.DXGI, err = d.D3D.QueryDXGIDevice(); err != nil {
		return fmt.Errorf("dxgi device: %w", err)
	}
	if d.Factory2, err = com.CreateDXGIFactory2(); err != nil {
		return fmt.Errorf("dxgi factory: %w", err)
	}
	if d.DComp, err = com.DCompositionCreateDevice(d.DXGI); err != nil {
		return fmt.Errorf("dcomp: %w", err)
	}
	if d.D2DFactory, err = com.D2D1CreateFactory1(com.D2D1_FACTORY_TYPE_SINGLE_THREADED); err != nil {
		return fmt.Errorf("d2d factory: %w", err)
	}
	if d.D2DDev, err = d.D2DFactory.CreateDevice(d.DXGI); err != nil {
		return fmt.Errorf("d2d device: %w", err)
	}
	if d.DWrite, err = com.DWriteCreateFactory(com.DWRITE_FACTORY_TYPE_SHARED); err != nil {
		return fmt.Errorf("dwrite: %w", err)
	}

	// Build grayscale + enhanced contrast rendering params so glyphs over
	// transparent Mica have zero ClearType color fringes and Argus-like clarity.
	if defRP, err := d.DWrite.CreateRenderingParams(); err == nil {
		gamma := defRP.GetGamma()
		if gamma < 1.0 || gamma > 2.6 {
			gamma = 1.8
		}
		com.Release(&defRP)
		if custom, err := d.DWrite.CreateCustomRenderingParams(
			gamma,
			0.5, // slightly crisp contrast on translucent surfaces
			0.0, // grayscale over premultiplied alpha
			com.DWRITE_PIXEL_GEOMETRY_FLAT,
			com.DWRITE_RENDERING_MODE_NATURAL_SYMMETRIC,
		); err == nil {
			d.TextParams = custom
		}
	}

	if typo, err := d.DWrite.CreateTypography(); err == nil {
		typo.AddFontFeature(com.DWRITE_FONT_FEATURE_TAG_TABULAR_FIGURES, 1)
		d.Tabular = typo
	}

	props := com.D2D1_STROKE_STYLE_PROPERTIES{
		StartCap:   com.D2D1_CAP_STYLE_ROUND,
		EndCap:     com.D2D1_CAP_STYLE_ROUND,
		DashCap:    com.D2D1_CAP_STYLE_ROUND,
		LineJoin:   com.D2D1_LINE_JOIN_ROUND,
		MiterLimit: 4.0,
		DashStyle:  com.D2D1_DASH_STYLE_SOLID,
	}
	d.RoundStroke, _ = d.D2DFactory.CreateStrokeStyle(&props, nil)
	d.epoch.Add(1)
	return nil
}

// Epoch returns a monotonically increasing generation counter incremented after
// every GPU device reset so callers can drop stale device-dependent bitmaps.
func (d *Device) Epoch() uint64 { return d.epoch.Load() }

// Reset tears down and recreates all GPU objects after a DXGI device-lost event.
func (d *Device) Reset() error {
	d.releaseAll()
	return d.init()
}

// TextFormat returns a cached IDWriteTextFormat matching style.
func (d *Device) TextFormat(style TextStyle) (*com.IDWriteTextFormat, error) {
	if style.Family == "" {
		style.Family = "Segoe UI"
	}
	if style.Weight == 0 {
		style.Weight = com.DWRITE_FONT_WEIGHT_REGULAR
	}
	if style.Size <= 0 {
		style.Size = 13
	}
	if style.Locale == "" {
		style.Locale = "zh-CN"
	}
	if tf, ok := d.formats[style]; ok {
		return tf, nil
	}
	fontStyle := com.DWRITE_FONT_STYLE_NORMAL
	if style.Italic {
		fontStyle = com.DWRITE_FONT_STYLE_ITALIC
	}
	tf, err := d.DWrite.CreateTextFormat(style.Family, style.Weight, fontStyle, com.DWRITE_FONT_STRETCH_NORMAL, style.Size, style.Locale)
	if err != nil {
		return nil, err
	}
	switch style.Align {
	case AlignTrailing:
		tf.SetTextAlignment(com.DWRITE_TEXT_ALIGNMENT_TRAILING)
	case AlignCenter:
		tf.SetTextAlignment(com.DWRITE_TEXT_ALIGNMENT_CENTER)
	default:
		tf.SetTextAlignment(com.DWRITE_TEXT_ALIGNMENT_LEADING)
	}
	switch style.VAlign {
	case VAlignFar:
		tf.SetParagraphAlignment(com.DWRITE_PARAGRAPH_ALIGNMENT_FAR)
	case VAlignCenter:
		tf.SetParagraphAlignment(com.DWRITE_PARAGRAPH_ALIGNMENT_CENTER)
	default:
		tf.SetParagraphAlignment(com.DWRITE_PARAGRAPH_ALIGNMENT_NEAR)
	}
	if style.Wrap {
		tf.SetWordWrapping(com.DWRITE_WORD_WRAPPING_WRAP)
	} else {
		tf.SetWordWrapping(com.DWRITE_WORD_WRAPPING_NO_WRAP)
	}
	if style.Ellipsis {
		sign, _ := d.DWrite.CreateEllipsisTrimmingSign(tf)
		trim := com.DWRITE_TRIMMING{Granularity: com.DWRITE_TRIMMING_GRANULARITY_CHARACTER}
		tf.SetTrimming(&trim, sign)
		if sign != nil {
			d.ellipsis[style] = sign
		}
	}
	if style.LineSpacing > 0 {
		tf.SetLineSpacing(com.DWRITE_LINE_SPACING_METHOD_UNIFORM, style.LineSpacing, style.LineSpacing*0.8)
	}
	d.formats[style] = tf
	return tf, nil
}

func (d *Device) releaseAll() {
	for k, v := range d.ellipsis {
		com.Release(&v)
		delete(d.ellipsis, k)
	}
	for k, v := range d.formats {
		com.Release(&v)
		delete(d.formats, k)
	}
	com.Release(&d.RoundStroke)
	com.Release(&d.Tabular)
	com.Release(&d.TextParams)
	com.Release(&d.DWrite)
	com.Release(&d.D2DDev)
	com.Release(&d.D2DFactory)
	com.Release(&d.DComp)
	com.Release(&d.Factory2)
	com.Release(&d.DXGI)
	com.Release(&d.D3DCtx)
	com.Release(&d.D3D)
}

func (d *Device) Close() { d.releaseAll() }
