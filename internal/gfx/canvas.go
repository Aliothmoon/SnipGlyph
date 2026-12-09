//go:build windows

package gfx

import (
	"math"
	"unsafe"

	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/simd"
)

// Canvas is the per-frame GPU drawing context in DIP coordinates.
type Canvas struct {
	surf        *Surface
	dc          *com.ID2D1DeviceContext
	brush       *com.ID2D1SolidColorBrush
	dev         *Device
	d2dFactory  *com.ID2D1Factory1
	roundStroke *com.ID2D1StrokeStyle
	wDIP        float32
	hDIP        float32
	dpi         float32
	clipGeos    []*com.ID2D1RoundedRectangleGeometry
	clipOwned   []bool
	xform       []com.D2D1_MATRIX_3X2_F
}

// NewCanvasFromDC wraps an arbitrary Direct2D render target (such as an
// ID2D1DCRenderTarget's embedded ID2D1DeviceContext) so icons.Draw and vector
// primitives work identically inside GDI/DC overlays.
func NewCanvasFromDC(factory *com.ID2D1Factory1, roundStroke *com.ID2D1StrokeStyle, dc *com.ID2D1DeviceContext, brush *com.ID2D1SolidColorBrush, wDIP, hDIP, dpi float32) *Canvas {
	if dpi <= 0 {
		dpi = 96
	}
	return &Canvas{
		dc:          dc,
		brush:       brush,
		d2dFactory:  factory,
		roundStroke: roundStroke,
		wDIP:        wDIP,
		hDIP:        hDIP,
		dpi:         dpi,
	}
}

func (c *Canvas) Device() *Device             { return c.dev }
func (c *Canvas) DC() *com.ID2D1DeviceContext { return c.dc }
func (c *Canvas) DPI() float32                { return c.dpi }
func (c *Canvas) Width() float32 {
	if c.surf != nil {
		return c.surf.WidthDIP()
	}
	return c.wDIP
}
func (c *Canvas) Height() float32 {
	if c.surf != nil {
		return c.surf.HeightDIP()
	}
	return c.hDIP
}
func (c *Canvas) Bounds() Rect { return Rect{W: c.Width(), H: c.Height()} }

// D2DFactory returns the Direct2D factory for creating path geometries.
func (c *Canvas) D2DFactory() *com.ID2D1Factory1 {
	if c.dev != nil && c.dev.D2DFactory != nil {
		return c.dev.D2DFactory
	}
	return c.d2dFactory
}

func (c *Canvas) strokeStyleRound() *com.ID2D1StrokeStyle {
	if c.dev != nil && c.dev.RoundStroke != nil {
		return c.dev.RoundStroke
	}
	return c.roundStroke
}

func (c *Canvas) setBrush(col Color) *com.ID2D1SolidColorBrush {
	d := col.D2D()
	c.brush.SetColor(&d)
	return c.brush
}

func (c *Canvas) FillRect(r Rect, col Color) {
	if col.A <= 0 || r.Empty() {
		return
	}
	dr := r.D2D()
	c.dc.FillRectangle(&dr, c.setBrush(col))
}

func (c *Canvas) StrokeRect(r Rect, col Color, width float32) {
	if col.A <= 0 || r.Empty() || width <= 0 {
		return
	}
	half := width * 0.5
	dr := Rect{X: r.X + half, Y: r.Y + half, W: r.W - width, H: r.H - width}.D2D()
	c.dc.DrawRectangle(&dr, c.setBrush(col), width, nil)
}

func (c *Canvas) StrokeDashedRect(r Rect, col Color, width float32) {
	if col.A <= 0 || r.Empty() || width <= 0 {
		return
	}
	half := width * 0.5
	dr := Rect{X: r.X + half, Y: r.Y + half, W: r.W - width, H: r.H - width}.D2D()
	var style *com.ID2D1StrokeStyle
	if c.dev != nil {
		style = c.dev.DashedStroke
	}
	c.dc.DrawRectangle(&dr, c.setBrush(col), width, style)
}

func (c *Canvas) FillRoundedRect(r Rect, radius float32, col Color) {
	if col.A <= 0 || r.Empty() {
		return
	}
	rr := r.Rounded(radius)
	c.dc.FillRoundedRectangle(&rr, c.setBrush(col))
}

// FillRoundedRectGradient fills a rounded rectangle using a native GPU Direct2D
// two-stop linear gradient brush between startPt and endPt.
func (c *Canvas) FillRoundedRectGradient(r Rect, radius float32, startPt, endPt Point, c0, c1 Color) {
	if r.Empty() || (c0.A <= 0 && c1.A <= 0) {
		return
	}
	stops, err := c.dc.CreateGradientStopCollection([]com.D2D1_GRADIENT_STOP{
		{Position: 0, Color: c0.D2D()},
		{Position: 1, Color: c1.D2D()},
	})
	if err != nil {
		c.FillRoundedRect(r, radius, c0.Lerp(c1, 0.5))
		return
	}
	defer com.Release(&stops)

	lgb, err := c.dc.CreateLinearGradientBrush(&com.D2D1_LINEAR_GRADIENT_BRUSH_PROPERTIES{
		StartPoint: com.D2D1_POINT_2F{X: startPt.X, Y: startPt.Y},
		EndPoint:   com.D2D1_POINT_2F{X: endPt.X, Y: endPt.Y},
	}, stops)
	if err != nil {
		c.FillRoundedRect(r, radius, c0.Lerp(c1, 0.5))
		return
	}
	defer com.Release(&lgb)

	rr := r.Rounded(radius)
	c.dc.FillRoundedRectangleBrush(&rr, &lgb.ID2D1Brush)
}

func (c *Canvas) StrokeRoundedRect(r Rect, radius float32, col Color, width float32) {
	if col.A <= 0 || r.Empty() || width <= 0 {
		return
	}
	half := width * 0.5
	inset := Rect{X: r.X + half, Y: r.Y + half, W: r.W - width, H: r.H - width}
	rr := inset.Rounded(max(0, radius-half))
	c.dc.DrawRoundedRectangle(&rr, c.setBrush(col), width, nil)
}

// DrawShadow renders a soft multi-pass elevation drop shadow behind r.
func (c *Canvas) DrawShadow(r Rect, radius float32, alpha float32) {
	if r.Empty() || alpha <= 0 {
		return
	}
	c.FillRoundedRect(Rect{X: r.X - 2, Y: r.Y + 1, W: r.W + 4, H: r.H + 3}, radius+2, RGBA(0, 0, 0, alpha*0.32))
	c.FillRoundedRect(Rect{X: r.X - 1, Y: r.Y + 2, W: r.W + 2, H: r.H + 2}, radius+1, RGBA(0, 0, 0, alpha*0.48))
	c.FillRoundedRect(Rect{X: r.X, Y: r.Y + 1, W: r.W, H: r.H + 1}, radius, RGBA(0, 0, 0, alpha*0.24))
}

// DrawFluentSurface renders an Argus/Fluent 2 layered surface: rounded fill,
// 1px hairline border, and a subtle bevel edge (bottom edge in light mode,
// top micro-highlight in dark mode).
func (c *Canvas) DrawFluentSurface(r Rect, radius float32, fill, stroke, bevel Color, dark bool) {
	if r.Empty() {
		return
	}
	c.FillRoundedRect(r, radius, fill)
	if stroke.A > 0 {
		c.StrokeRoundedRect(r, radius, stroke, 1)
	}
	if bevel.A > 0 && r.W > radius*2+2 {
		y := r.Bottom() - 0.5
		if dark {
			y = r.Y + 0.5
		}
		x0 := r.X + max(radius*0.65, 2)
		x1 := r.Right() - max(radius*0.65, 2)
		c.Line(x0, y, x1, y, bevel, 1, false)
	}
}

func (c *Canvas) FillCircle(cx, cy, radius float32, col Color) {
	c.FillEllipse(cx, cy, radius, radius, col)
}

func (c *Canvas) StrokeCircle(cx, cy, radius float32, col Color, width float32) {
	c.StrokeEllipse(cx, cy, radius, radius, width, col)
}

func (c *Canvas) FillEllipse(cx, cy, rx, ry float32, col Color) {
	if col.A <= 0 || rx <= 0 || ry <= 0 {
		return
	}
	e := com.D2D1_ELLIPSE{Point: com.D2D1_POINT_2F{X: cx, Y: cy}, RadiusX: rx, RadiusY: ry}
	c.dc.FillEllipse(&e, c.setBrush(col))
}

func (c *Canvas) StrokeEllipse(cx, cy, rx, ry, width float32, col Color) {
	if col.A <= 0 || rx <= 0 || ry <= 0 || width <= 0 {
		return
	}
	e := com.D2D1_ELLIPSE{Point: com.D2D1_POINT_2F{X: cx, Y: cy}, RadiusX: rx, RadiusY: ry}
	c.dc.DrawEllipse(&e, c.setBrush(col), width, nil)
}

func (c *Canvas) Line(x0, y0, x1, y1 float32, col Color, width float32, roundCap bool) {
	if col.A <= 0 || width <= 0 {
		return
	}
	if width >= 0.9 && width <= 1.1 && len(c.xform) == 0 {
		scale := c.dpi / 96.0
		if scale <= 0 {
			scale = 1
		}
		if math.Abs(float64(y0-y1)) < 0.001 {
			y := (float32(math.Floor(float64(y0*scale))) + 0.5) / scale
			y0, y1 = y, y
		} else if math.Abs(float64(x0-x1)) < 0.001 {
			x := (float32(math.Floor(float64(x0*scale))) + 0.5) / scale
			x0, x1 = x, x
		}
	}
	var style *com.ID2D1StrokeStyle
	if roundCap {
		style = c.strokeStyleRound()
	}
	c.dc.DrawLine(com.D2D1_POINT_2F{X: x0, Y: y0}, com.D2D1_POINT_2F{X: x1, Y: y1}, c.setBrush(col), width, style)
}

func (c *Canvas) DrawText(text string, r Rect, style TextStyle, col Color) {
	if c.dev == nil || text == "" || col.A <= 0 || r.W <= 0 || r.H <= 0 {
		return
	}
	tl, _, _ := c.dev.cachedTextLayout(text, style, r.W, r.H, false)
	if tl == nil {
		return
	}
	opts := com.D2D1_DRAW_TEXT_OPTIONS_ENABLE_COLOR_FONT | com.D2D1_DRAW_TEXT_OPTIONS_CLIP
	c.dc.DrawTextLayout(com.D2D1_POINT_2F{X: r.X, Y: r.Y}, tl, c.setBrush(col), opts)
}

func (c *Canvas) DrawTextLayout(origin Point, tl *com.IDWriteTextLayout, col Color) {
	if tl == nil || col.A <= 0 {
		return
	}
	opts := com.D2D1_DRAW_TEXT_OPTIONS_ENABLE_COLOR_FONT
	c.dc.DrawTextLayout(com.D2D1_POINT_2F{X: origin.X, Y: origin.Y}, tl, c.setBrush(col), opts)
}

func (c *Canvas) DrawBitmap(bmp *com.ID2D1Bitmap1, dst Rect, opacity float32, nearest bool) {
	if bmp == nil || opacity <= 0 || dst.Empty() {
		return
	}
	mode := com.D2D1_BITMAP_INTERPOLATION_MODE_LINEAR
	if nearest {
		mode = com.D2D1_BITMAP_INTERPOLATION_MODE_NEAREST_NEIGHBOR
	}
	dr := dst.D2D()
	c.dc.DrawBitmap(bmp, &dr, opacity, mode, nil)
}

// DrawBitmapSrc draws a bitmap (or optional source sub-rectangle) using Direct2D 1.1's
// full interpolation modes (NearestNeighbor, Linear, Cubic, MultiSampleLinear, Anisotropic, HighQualityCubic).
func (c *Canvas) DrawBitmapSrc(bmp *com.ID2D1Bitmap1, dst Rect, src *Rect, opacity float32, interp uint32) {
	if bmp == nil || opacity <= 0 || dst.Empty() {
		return
	}
	dr := dst.D2D()
	var sr *com.D2D1_RECT_F
	if src != nil {
		tmp := src.D2D()
		sr = &tmp
	}
	c.dc.DrawBitmap1(bmp, &dr, opacity, interp, sr, nil)
}

// DrawImage draws any ID2D1Image (bitmap or D2D1 Effect output) at targetOffset with full interpolation.
func (c *Canvas) DrawImage(img *com.ID2D1Image, targetOffset *com.D2D1_POINT_2F, src *Rect, interp uint32) {
	if img == nil {
		return
	}
	var sr *com.D2D1_RECT_F
	if src != nil {
		tmp := src.D2D()
		sr = &tmp
	}
	c.dc.DrawImage(img, targetOffset, sr, interp, com.D2D1_COMPOSITE_MODE_SOURCE_OVER)
}

// FillBitmapBrush fills r in a single GPU draw call using a tiled ID2D1BitmapBrush1.
func (c *Canvas) FillBitmapBrush(r Rect, brush *com.ID2D1BitmapBrush1) {
	if brush == nil || r.Empty() {
		return
	}
	dr := r.D2D()
	c.dc.FillRectangleBrush(&dr, &brush.ID2D1Brush)
}

func (c *Canvas) DrawBitmapRounded(bmp *com.ID2D1Bitmap1, dst Rect, radius, opacity float32) {
	if bmp == nil || opacity <= 0 || dst.Empty() {
		return
	}
	if radius <= 0.5 {
		c.DrawBitmap(bmp, dst, opacity, false)
		return
	}
	c.PushRoundedClip(dst, radius)
	c.DrawBitmap(bmp, dst, opacity, false)
	c.PopRoundedClip()
}

func (c *Canvas) DrawPath(geo *com.ID2D1PathGeometry, col Color, strokeWidth float32, filled bool) {
	if geo == nil || col.A <= 0 {
		return
	}
	if filled {
		c.dc.FillGeometry(&geo.ID2D1Geometry, c.setBrush(col))
	} else {
		c.dc.DrawGeometry(&geo.ID2D1Geometry, c.setBrush(col), strokeWidth, c.strokeStyleRound())
	}
}

func (c *Canvas) PushClip(r Rect) {
	dr := r.D2D()
	c.dc.PushAxisAlignedClip(&dr, com.D2D1_ANTIALIAS_MODE_PER_PRIMITIVE)
}

func (c *Canvas) PopClip() {
	c.dc.PopAxisAlignedClip()
}

func (c *Canvas) PushRoundedClip(r Rect, radius float32) {
	if c.surf == nil {
		c.PushClip(r)
		c.clipGeos = append(c.clipGeos, nil)
		c.clipOwned = append(c.clipOwned, false)
		return
	}
	if c.dev != nil {
		if geo, err := c.dev.CachedRoundedGeometry(r.W, r.H, radius); err == nil && geo != nil {
			c.clipGeos = append(c.clipGeos, geo)
			c.clipOwned = append(c.clipOwned, false)
			params := com.D2D1_LAYER_PARAMETERS1{
				ContentBounds:     r.D2D(),
				GeometricMask:     &geo.ID2D1Geometry,
				MaskAntialiasMode: com.D2D1_ANTIALIAS_MODE_PER_PRIMITIVE,
				MaskTransform:     com.MatrixTranslation(r.X, r.Y),
				Opacity:           1.0,
				LayerOptions:      com.D2D1_LAYER_OPTIONS1_NONE,
			}
			c.dc.PushLayer1(&params)
			return
		}
	}
	fac := c.D2DFactory()
	if fac == nil {
		c.PushClip(r)
		c.clipGeos = append(c.clipGeos, nil)
		c.clipOwned = append(c.clipOwned, false)
		return
	}
	rr := r.Rounded(radius)
	geo, err := fac.CreateRoundedRectangleGeometry(&rr)
	if err != nil {
		c.PushClip(r)
		c.clipGeos = append(c.clipGeos, nil)
		c.clipOwned = append(c.clipOwned, false)
		return
	}
	c.clipGeos = append(c.clipGeos, geo)
	c.clipOwned = append(c.clipOwned, true)
	params := com.D2D1_LAYER_PARAMETERS1{
		ContentBounds:     r.D2D(),
		GeometricMask:     &geo.ID2D1Geometry,
		MaskAntialiasMode: com.D2D1_ANTIALIAS_MODE_PER_PRIMITIVE,
		MaskTransform:     com.MatrixIdentity(),
		Opacity:           1.0,
		LayerOptions:      com.D2D1_LAYER_OPTIONS1_NONE,
	}
	c.dc.PushLayer1(&params)
}

func (c *Canvas) PopRoundedClip() {
	n := len(c.clipGeos)
	if n == 0 {
		return
	}
	geo := c.clipGeos[n-1]
	c.clipGeos = c.clipGeos[:n-1]
	owned := false
	if len(c.clipOwned) >= n {
		owned = c.clipOwned[n-1]
		c.clipOwned = c.clipOwned[:n-1]
	}
	if geo == nil {
		c.PopClip()
		return
	}
	c.dc.PopLayer()
	if owned {
		com.Release(&geo)
	}
}

func (c *Canvas) PushOpacity(bounds Rect, opacity float32) {
	if c.surf == nil {
		return
	}
	params := com.D2D1_LAYER_PARAMETERS1{
		ContentBounds:     bounds.D2D(),
		MaskAntialiasMode: com.D2D1_ANTIALIAS_MODE_PER_PRIMITIVE,
		MaskTransform:     com.MatrixIdentity(),
		Opacity:           clamp01(opacity),
		LayerOptions:      com.D2D1_LAYER_OPTIONS1_NONE,
	}
	c.dc.PushLayer1(&params)
}

func (c *Canvas) PopOpacity() {
	if c.surf == nil {
		return
	}
	c.dc.PopLayer()
}

func (c *Canvas) PushTransform(m com.D2D1_MATRIX_3X2_F) {
	cur := com.MatrixIdentity()
	if len(c.xform) > 0 {
		cur = c.xform[len(c.xform)-1]
	}
	next := mulMatrix(m, cur)
	c.xform = append(c.xform, next)
	c.dc.SetTransform(&next)
}

func (c *Canvas) PopTransform() {
	if len(c.xform) == 0 {
		return
	}
	c.xform = c.xform[:len(c.xform)-1]
	cur := com.MatrixIdentity()
	if len(c.xform) > 0 {
		cur = c.xform[len(c.xform)-1]
	}
	c.dc.SetTransform(&cur)
}

// mulMatrix computes a * b for 2D affine 3x2 row-vector matrices (Direct2D order).
func mulMatrix(a, b com.D2D1_MATRIX_3X2_F) com.D2D1_MATRIX_3X2_F {
	return com.D2D1_MATRIX_3X2_F{
		M11: a.M11*b.M11 + a.M12*b.M21,
		M12: a.M11*b.M12 + a.M12*b.M22,
		M21: a.M21*b.M11 + a.M22*b.M21,
		M22: a.M21*b.M12 + a.M22*b.M22,
		M31: a.M31*b.M11 + a.M32*b.M21 + b.M31,
		M32: a.M31*b.M12 + a.M32*b.M22 + b.M32,
	}
}

// MeasureText returns the measured width and height of text under style using a two-generation DirectWrite layout cache.
func (d *Device) MeasureText(text string, style TextStyle, maxW, maxH float32) (w, h float32) {
	if text == "" {
		return 0, style.Size * 1.4
	}
	tl, mw, mh := d.cachedTextLayout(text, style, maxW, maxH, true)
	if tl == nil {
		return 0, style.Size * 1.4
	}
	return mw, mh
}

// CreateTextLayout builds a DirectWrite text layout with optional tabular
// figures and ellipsis trimming. Caller must com.Release(&tl).
func (d *Device) CreateTextLayout(text string, style TextStyle, maxW, maxH float32) (*com.IDWriteTextLayout, error) {
	tf, err := d.TextFormat(style)
	if err != nil {
		return nil, err
	}
	var stackU16 [128]uint16
	u16 := encodeUTF16Into(stackU16[:0], text)
	tl, err := d.DWrite.CreateTextLayoutUTF16(u16, tf, maxW, maxH)
	if err != nil {
		return nil, err
	}
	if style.Tabular && d.Tabular != nil && len(u16) > 0 {
		tl.SetTypography(d.Tabular, 0, uint32(len(u16)))
	}
	return tl, nil
}

func (s *Surface) prepPremulUpload(w, h, stride int, nrgba []byte) []byte {
	need := w * h * 4
	if cap(s.uploadScratch) < need {
		s.uploadScratch = make([]byte, need)
	} else {
		s.uploadScratch = s.uploadScratch[:need]
	}
	if stride == w*4 {
		simd.PremultiplyNRGBAToBGRA(s.uploadScratch, nrgba[:need])
	} else {
		for y := 0; y < h; y++ {
			simd.PremultiplyNRGBAToBGRA(s.uploadScratch[y*w*4:(y+1)*w*4], nrgba[y*stride:y*stride+w*4])
		}
	}
	return s.uploadScratch
}

// NewBitmapFromNRGBA uploads straight-alpha image pixels as a premultiplied
// BGRA GPU bitmap on this surface's Direct2D device context using AVX2 SIMD
// and a reusable per-surface upload buffer (zero heap allocations after warmup).
func (s *Surface) NewBitmapFromNRGBA(w, h int, nrgba []byte) (*com.ID2D1Bitmap1, error) {
	if w <= 0 || h <= 0 || len(nrgba) < w*h*4 {
		return nil, nil
	}
	bgra := s.prepPremulUpload(w, h, w*4, nrgba)
	return s.NewBitmapFromPremulBGRA(w, h, bgra)
}

// NewBitmapFromPremulBGRA uploads already-premultiplied BGRA8888 pixels directly
// to Direct2D with zero swizzling and zero intermediate allocations.
func (s *Surface) NewBitmapFromPremulBGRA(w, h int, bgra []byte) (*com.ID2D1Bitmap1, error) {
	return s.NewBitmapFromPremulBGRAWithStride(w, h, w*4, bgra)
}

// NewBitmapFromPremulBGRAWithStride uploads premultiplied BGRA8888 pixels with arbitrary row stride.
func (s *Surface) NewBitmapFromPremulBGRAWithStride(w, h, stride int, bgra []byte) (*com.ID2D1Bitmap1, error) {
	if w <= 0 || h <= 0 {
		return nil, nil
	}
	if stride <= 0 {
		stride = w * 4
	}
	if len(bgra) < (h-1)*stride+w*4 {
		return nil, nil
	}
	props := com.D2D1_BITMAP_PROPERTIES1{
		PixelFormat: com.D2D1_PIXEL_FORMAT{
			Format:    com.DXGI_FORMAT_B8G8R8A8_UNORM,
			AlphaMode: com.D2D1_ALPHA_MODE_PREMULTIPLIED,
		},
		DpiX:          96,
		DpiY:          96,
		BitmapOptions: com.D2D1_BITMAP_OPTIONS_NONE,
	}
	return s.dc.CreateBitmap1(
		com.D2D1_SIZE_U{Width: uint32(w), Height: uint32(h)},
		unsafe.Pointer(&bgra[0]),
		uint32(stride),
		&props,
	)
}

// UpdateBitmapFromPremulBGRA updates *bmp in-place via CopyFromMemory when dimensions match.
func (s *Surface) UpdateBitmapFromPremulBGRA(bmp **com.ID2D1Bitmap1, w, h, stride int, bgra []byte) error {
	if bmp == nil || w <= 0 || h <= 0 {
		return nil
	}
	if stride <= 0 {
		stride = w * 4
	}
	if len(bgra) < (h-1)*stride+w*4 {
		return nil
	}
	if *bmp != nil {
		sz := (*bmp).GetPixelSize()
		if int(sz.Width) == w && int(sz.Height) == h {
			hr := (*bmp).CopyFromMemory(nil, unsafe.Pointer(&bgra[0]), uint32(stride))
			if !hr.Failed() {
				return nil
			}
		}
		com.Release(bmp)
	}
	created, err := s.NewBitmapFromPremulBGRAWithStride(w, h, stride, bgra)
	if err != nil {
		return err
	}
	*bmp = created
	return nil
}

// UpdateBitmapSubrectFromPremulBGRA uploads only a dirty sub-rectangle into an existing GPU bitmap.
func (s *Surface) UpdateBitmapSubrectFromPremulBGRA(bmp *com.ID2D1Bitmap1, x, y, w, h, stride int, bgra []byte) error {
	if bmp == nil || w <= 0 || h <= 0 || x < 0 || y < 0 {
		return nil
	}
	if stride <= 0 {
		stride = w * 4
	}
	if len(bgra) < (h-1)*stride+w*4 {
		return nil
	}
	dst := com.D2D1_RECT_U{
		Left:   uint32(x),
		Top:    uint32(y),
		Right:  uint32(x + w),
		Bottom: uint32(y + h),
	}
	hr := bmp.CopyFromMemory(&dst, unsafe.Pointer(&bgra[0]), uint32(stride))
	if hr.Failed() {
		return hr.Err("CopyFromMemory(subrect)")
	}
	return nil
}

// UpdateBitmapFromNRGBA updates *bmp in-place via ID2D1Bitmap1::CopyFromMemory
// when dimensions match, recreating the D3D11 texture only on first upload or resize.
func (s *Surface) UpdateBitmapFromNRGBA(bmp **com.ID2D1Bitmap1, w, h, stride int, nrgba []byte) error {
	if bmp == nil || w <= 0 || h <= 0 {
		return nil
	}
	if stride <= 0 {
		stride = w * 4
	}
	if len(nrgba) < (h-1)*stride+w*4 {
		return nil
	}
	bgra := s.prepPremulUpload(w, h, stride, nrgba)
	if *bmp != nil {
		sz := (*bmp).GetPixelSize()
		if int(sz.Width) == w && int(sz.Height) == h {
			hr := (*bmp).CopyFromMemory(nil, unsafe.Pointer(&bgra[0]), uint32(w*4))
			if !hr.Failed() {
				return nil
			}
		}
		com.Release(bmp)
	}
	created, err := s.NewBitmapFromPremulBGRA(w, h, bgra)
	if err != nil {
		return err
	}
	*bmp = created
	return nil
}
