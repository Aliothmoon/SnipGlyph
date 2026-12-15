//go:build windows

package gfx

import (
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"unicode/utf16"
	"unicode/utf8"

	"SnipGlyph/internal/gfx/com"
)

type layoutCacheKey struct {
	style TextStyle
	text  string
	wHalf int32
	hHalf int32
}

type cachedTextLayout struct {
	tl *com.IDWriteTextLayout
	w  float32
	h  float32
}

type roundedGeoKey struct {
	wHalf   int32
	hHalf   int32
	radHalf int32
}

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
	RTL         bool    // right-to-left reading direction (BiDi base level + leading edge on right)
}

// Device owns the process-wide Direct3D 11, DXGI, DirectComposition, Direct2D,
// and DirectWrite factories/devices shared by all SnipGlyph windows.
// Must be created and used on the single UI thread.
type Device struct {
	D3D          *com.ID3D11Device
	D3DCtx       *com.ID3D11DeviceContext
	DXGI         *com.IDXGIDevice
	Factory2     *com.IDXGIFactory2
	DComp        *com.IDCompositionDevice
	D2DFactory   *com.ID2D1Factory1
	D2DDev       *com.ID2D1Device
	DWrite       *com.IDWriteFactory
	TextParams   *com.IDWriteRenderingParams
	Tabular      *com.IDWriteTypography
	RoundStroke  *com.ID2D1StrokeStyle
	DashedStroke *com.ID2D1StrokeStyle
	IsWARP       bool

	epoch       atomic.Uint64
	formats     map[TextStyle]*com.IDWriteTextFormat
	ellipsis    map[TextStyle]*com.IDWriteInlineObject
	curLayouts  map[layoutCacheKey]cachedTextLayout
	oldLayouts  map[layoutCacheKey]cachedTextLayout
	roundedGeos map[roundedGeoKey]*com.ID2D1RoundedRectangleGeometry
	preferWARP  bool

	suspendMu   sync.Mutex
	suspendSubs map[int]func()
	nextSubID   int
}

// NewDevice initializes both the CPU-side DirectWrite/D2D factory layer and
// the shared Direct3D/DXGI/DirectComposition/Direct2D GPU pipeline eagerly.
func NewDevice(preferWARP bool) (*Device, error) {
	d, err := NewDeviceLazy(preferWARP)
	if err != nil {
		return nil, err
	}
	if err := d.EnsureGPU(); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

// NewDeviceLazy initializes only the lightweight CPU-side DirectWrite/D2D1Factory
// layer (~1 MB, zero GPU driver threads) and defers D3D11/DXGI/DComp/D2DDevice
// creation until the first window renders via EnsureGPU.
func NewDeviceLazy(preferWARP bool) (*Device, error) {
	d := &Device{
		formats:     make(map[TextStyle]*com.IDWriteTextFormat),
		ellipsis:    make(map[TextStyle]*com.IDWriteInlineObject),
		curLayouts:  make(map[layoutCacheKey]cachedTextLayout, 256),
		oldLayouts:  make(map[layoutCacheKey]cachedTextLayout),
		roundedGeos: make(map[roundedGeoKey]*com.ID2D1RoundedRectangleGeometry, 64),
		suspendSubs: make(map[int]func()),
		preferWARP:  preferWARP,
	}
	if err := d.initCPU(); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

func (d *Device) initCPU() error {
	var err error
	if d.D2DFactory, err = com.D2D1CreateFactory1(com.D2D1_FACTORY_TYPE_SINGLE_THREADED); err != nil {
		return fmt.Errorf("d2d factory: %w", err)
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
	dashProps := props
	dashProps.DashStyle = com.D2D1_DASH_STYLE_CUSTOM
	d.DashedStroke, _ = d.D2DFactory.CreateStrokeStyle(&dashProps, []float32{4, 3})
	return nil
}

// GPUActive reports whether the Direct3D/DXGI/DirectComposition/Direct2D GPU
// device layer is currently live.
func (d *Device) GPUActive() bool {
	return d != nil && d.D3D != nil && d.D2DDev != nil && d.DComp != nil && d.Factory2 != nil && d.DXGI != nil
}

// EnsureGPU initializes the Direct3D 11, DXGI, DirectComposition, and Direct2D
// GPU device layer if currently suspended or lazily deferred.
func (d *Device) EnsureGPU() error {
	if d == nil {
		return fmt.Errorf("device is nil")
	}
	if d.GPUActive() {
		return nil
	}
	if d.D2DFactory == nil {
		if err := d.initCPU(); err != nil {
			return err
		}
	}
	var err error
	if d.D3D, d.D3DCtx, d.IsWARP, err = com.CreateD3D11Device(d.preferWARP); err != nil {
		d.releaseGPU()
		return fmt.Errorf("d3d11: %w", err)
	}
	if d.DXGI, err = d.D3D.QueryDXGIDevice(); err != nil {
		d.releaseGPU()
		return fmt.Errorf("dxgi device: %w", err)
	}
	if d.Factory2, err = com.CreateDXGIFactory2(); err != nil {
		d.releaseGPU()
		return fmt.Errorf("dxgi factory: %w", err)
	}
	if d.DComp, err = com.DCompositionCreateDevice(d.DXGI); err != nil {
		d.releaseGPU()
		return fmt.Errorf("dcomp: %w", err)
	}
	if d.D2DDev, err = d.D2DFactory.CreateDevice(d.DXGI); err != nil {
		d.releaseGPU()
		return fmt.Errorf("d2d device: %w", err)
	}
	d.epoch.Add(1)
	return nil
}

// OnGPUSuspend registers a callback invoked on the UI thread immediately BEFORE
// the GPU device is suspended, reset, or closed so external caches can eagerly
// release every ID2D1Bitmap1 / ID2D1Brush / ID2D1Effect holding a COM reference
// to the underlying ID3D11Device. Returns an idempotent unsubscribe function.
func (d *Device) OnGPUSuspend(fn func()) func() {
	if d == nil || fn == nil {
		return func() {}
	}
	d.suspendMu.Lock()
	if d.suspendSubs == nil {
		d.suspendSubs = make(map[int]func())
	}
	d.nextSubID++
	id := d.nextSubID
	d.suspendSubs[id] = fn
	d.suspendMu.Unlock()
	return func() {
		d.suspendMu.Lock()
		delete(d.suspendSubs, id)
		d.suspendMu.Unlock()
	}
}

func (d *Device) fireSuspendHooks() {
	if d == nil {
		return
	}
	d.suspendMu.Lock()
	if len(d.suspendSubs) == 0 {
		d.suspendMu.Unlock()
		return
	}
	cbs := make([]func(), 0, len(d.suspendSubs))
	for _, fn := range d.suspendSubs {
		cbs = append(cbs, fn)
	}
	d.suspendMu.Unlock()
	for _, fn := range cbs {
		fn()
	}
}

// SuspendGPU releases all external GPU caches and tears down the D2D/DComp/DXGI/D3D11
// device layer while keeping CPU-side DirectWrite and D2DFactory caches intact.
// Next render automatically restores the GPU layer via EnsureGPU.
func (d *Device) SuspendGPU() {
	if d == nil || (!d.GPUActive() && d.D3D == nil && d.D2DDev == nil && d.DComp == nil && d.Factory2 == nil && d.DXGI == nil && d.D3DCtx == nil) {
		return
	}
	d.fireSuspendHooks()
	d.releaseGPU()
	d.epoch.Add(1)
}

// Epoch returns a monotonically increasing generation counter incremented after
// every GPU device creation, suspension, or reset so callers can drop stale
// device-dependent bitmaps.
func (d *Device) Epoch() uint64 { return d.epoch.Load() }

// Trim asks DXGI to release idle GPU memory allocations (safe no-op if suspended).
func (d *Device) Trim() {
	if d != nil && d.DXGI != nil {
		d.DXGI.Trim()
	}
}

// Reset tears down and recreates all GPU objects after a DXGI device-lost event
// while preserving device-independent DirectWrite/D2DFactory caches.
func (d *Device) Reset() error {
	d.fireSuspendHooks()
	d.releaseGPU()
	return d.EnsureGPU()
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
	if style.RTL {
		tf.SetReadingDirection(com.DWRITE_READING_DIRECTION_RIGHT_TO_LEFT)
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

func quantHalfDIP(v float32) int32 {
	if v <= 0 {
		return 0
	}
	if v > 1e6 {
		return 2_000_000
	}
	return int32(math.Round(float64(v) * 2.0))
}

func encodeUTF16Into(dst []uint16, s string) []uint16 {
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			dst = append(dst, uint16(c))
			i++
			continue
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		dst = utf16.AppendRune(dst, r)
		i += sz
	}
	return dst
}

// cachedTextLayout returns a cached IDWriteTextLayout (owned by Device — caller MUST NOT Release it),
// populating width/height metrics lazily when needMetrics is true.
func (d *Device) cachedTextLayout(text string, style TextStyle, maxW, maxH float32, needMetrics bool) (*com.IDWriteTextLayout, float32, float32) {
	if d == nil || d.DWrite == nil || text == "" {
		return nil, 0, 0
	}

	key := layoutCacheKey{
		style: style,
		text:  text,
		wHalf: quantHalfDIP(maxW),
		hHalf: quantHalfDIP(maxH),
	}
	if ent, ok := d.curLayouts[key]; ok {
		if needMetrics && ent.w < 0 {
			if m, err := ent.tl.GetMetrics(); err == nil {
				ent.w, ent.h = m.WidthIncludingTrailingWhitespace, m.Height
				d.curLayouts[key] = ent
			}
		}
		return ent.tl, max(0, ent.w), max(0, ent.h)
	}
	if ent, ok := d.oldLayouts[key]; ok {
		delete(d.oldLayouts, key)
		if needMetrics && ent.w < 0 {
			if m, err := ent.tl.GetMetrics(); err == nil {
				ent.w, ent.h = m.WidthIncludingTrailingWhitespace, m.Height
			}
		}
		d.storeCachedLayout(key, ent)
		return ent.tl, max(0, ent.w), max(0, ent.h)
	}

	qw := float32(key.wHalf) * 0.5
	qh := float32(key.hHalf) * 0.5
	if qw <= 0 {
		qw = maxW
	}
	if qh <= 0 {
		qh = maxH
	}
	tl, err := d.CreateTextLayout(text, style, qw, qh)
	if err != nil || tl == nil {
		return nil, 0, 0
	}
	ent := cachedTextLayout{tl: tl, w: -1, h: -1}
	if needMetrics {
		if m, err := tl.GetMetrics(); err == nil {
			ent.w, ent.h = m.WidthIncludingTrailingWhitespace, m.Height
		} else {
			ent.w, ent.h = 0, style.Size*1.4
		}
	}
	d.storeCachedLayout(key, ent)
	return ent.tl, max(0, ent.w), max(0, ent.h)
}

func (d *Device) storeCachedLayout(key layoutCacheKey, ent cachedTextLayout) {
	if prev, ok := d.curLayouts[key]; ok {
		if prev.tl != ent.tl {
			com.Release(&prev.tl)
		}
		d.curLayouts[key] = ent
		return
	}
	if prev, ok := d.oldLayouts[key]; ok {
		if prev.tl != ent.tl {
			com.Release(&prev.tl)
		}
		delete(d.oldLayouts, key)
	}
	const maxGenSize = 512
	if len(d.curLayouts) >= maxGenSize {
		for k, old := range d.oldLayouts {
			com.Release(&old.tl)
			delete(d.oldLayouts, k)
		}
		d.oldLayouts = d.curLayouts
		d.curLayouts = make(map[layoutCacheKey]cachedTextLayout, maxGenSize)
	}
	d.curLayouts[key] = ent
}

func (d *Device) releaseGPU() {
	// Release D2D/DComp/DXGI objects first, then flush the D3D11 immediate
	// context so deferred driver destructions finish before ID3D11Device drops to 0.
	com.Release(&d.D2DDev)
	com.Release(&d.DComp)
	com.Release(&d.Factory2)
	com.Release(&d.DXGI)
	if d.D3DCtx != nil {
		d.D3DCtx.ClearState()
		d.D3DCtx.Flush()
	}
	com.Release(&d.D3DCtx)
	com.Release(&d.D3D)
	d.IsWARP = false
}

func (d *Device) releaseAll() {
	d.fireSuspendHooks()
	d.releaseGPU()
	for k, v := range d.roundedGeos {
		com.Release(&v)
		delete(d.roundedGeos, k)
	}
	for k, v := range d.curLayouts {
		com.Release(&v.tl)
		delete(d.curLayouts, k)
	}
	for k, v := range d.oldLayouts {
		com.Release(&v.tl)
		delete(d.oldLayouts, k)
	}
	for k, v := range d.ellipsis {
		com.Release(&v)
		delete(d.ellipsis, k)
	}
	for k, v := range d.formats {
		com.Release(&v)
		delete(d.formats, k)
	}
	com.Release(&d.DashedStroke)
	com.Release(&d.RoundStroke)
	com.Release(&d.Tabular)
	com.Release(&d.TextParams)
	com.Release(&d.DWrite)
	com.Release(&d.D2DFactory)
	d.suspendMu.Lock()
	clear(d.suspendSubs)
	d.suspendMu.Unlock()
}

func (d *Device) Close() { d.releaseAll() }

// CachedRoundedGeometry returns a Device-cached origin-normalized (0,0,w,h)
// rounded-rectangle geometry (caller MUST NOT Release it; translate via MaskTransform).
func (d *Device) CachedRoundedGeometry(w, h, radius float32) (*com.ID2D1RoundedRectangleGeometry, error) {
	if d == nil || d.D2DFactory == nil {
		return nil, fmt.Errorf("d2d factory unavailable")
	}
	key := roundedGeoKey{
		wHalf:   quantHalfDIP(w),
		hHalf:   quantHalfDIP(h),
		radHalf: quantHalfDIP(radius),
	}
	if d.roundedGeos == nil {
		d.roundedGeos = make(map[roundedGeoKey]*com.ID2D1RoundedRectangleGeometry, 64)
	}
	if geo, ok := d.roundedGeos[key]; ok && geo != nil {
		return geo, nil
	}
	const maxGeoCache = 256
	if len(d.roundedGeos) >= maxGeoCache {
		for k, old := range d.roundedGeos {
			com.Release(&old)
			delete(d.roundedGeos, k)
		}
	}
	qw := max(0.5, float32(key.wHalf)*0.5)
	qh := max(0.5, float32(key.hHalf)*0.5)
	qr := float32(key.radHalf) * 0.5
	rr := (Rect{W: qw, H: qh}).Rounded(qr)
	geo, err := d.D2DFactory.CreateRoundedRectangleGeometry(&rr)
	if err != nil {
		return nil, err
	}
	d.roundedGeos[key] = geo
	return geo, nil
}
