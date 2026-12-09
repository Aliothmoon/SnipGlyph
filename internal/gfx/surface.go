//go:build windows

package gfx

import (
	"fmt"
	"image"
	"unsafe"

	"SnipGlyph/internal/gfx/com"
)

// Surface owns the per-window DirectComposition visual, DXGI swap chain, and
// Direct2D device context bound to one HWND.
type Surface struct {
	dev       *Device
	hwnd      uintptr
	dc        *com.ID2D1DeviceContext
	brush     *com.ID2D1SolidColorBrush
	swapChain *com.IDXGISwapChain1
	target    *com.IDCompositionTarget
	visual    *com.IDCompositionVisual
	backBuf   *com.ID2D1Bitmap1

	widthPx       int
	heightPx      int
	dpi           int
	epoch         uint64
	canvas        Canvas
	uploadScratch []byte
}

// NewSurface creates and eagerly attaches a DirectComposition + premultiplied-alpha
// DXGI swap chain to hwnd.
func NewSurface(dev *Device, hwnd uintptr, widthPx, heightPx, dpi int) (*Surface, error) {
	s := NewSurfaceLazy(dev, hwnd, widthPx, heightPx, dpi)
	if err := s.EnsureAttached(s.widthPx, s.heightPx, s.dpi); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// NewSurfaceLazy creates a Surface bound to hwnd without allocating any swap
// chain or GPU device context until EnsureAttached / Resize / Capture runs.
func NewSurfaceLazy(dev *Device, hwnd uintptr, widthPx, heightPx, dpi int) *Surface {
	if widthPx < 1 {
		widthPx = 1
	}
	if heightPx < 1 {
		heightPx = 1
	}
	if dpi <= 0 {
		dpi = 96
	}
	return &Surface{
		dev:      dev,
		hwnd:     hwnd,
		widthPx:  widthPx,
		heightPx: heightPx,
		dpi:      dpi,
	}
}

// Attached reports whether this surface has a live GPU swap chain and D2D
// device context matching the current device epoch.
func (s *Surface) Attached() bool {
	return s != nil && s.dev != nil && s.dev.GPUActive() &&
		s.dc != nil && s.swapChain != nil && s.backBuf != nil &&
		s.epoch == s.dev.Epoch()
}

// EnsureAttached lazily creates the GPU device (if suspended) and attaches the
// swap chain and Direct2D context for this surface.
func (s *Surface) EnsureAttached(widthPx, heightPx, dpi int) error {
	if s == nil || s.dev == nil {
		return fmt.Errorf("surface device unavailable")
	}
	if s.Attached() {
		return nil
	}
	if err := s.dev.EnsureGPU(); err != nil {
		return err
	}
	return s.Recreate(widthPx, heightPx, dpi)
}

func (s *Surface) attach() error {
	if s.dev == nil {
		return fmt.Errorf("device is nil")
	}
	if err := s.dev.EnsureGPU(); err != nil {
		return err
	}
	var err error
	if s.dc, err = s.dev.D2DDev.CreateDeviceContext(com.D2D1_DEVICE_CONTEXT_OPTIONS_NONE); err != nil {
		return fmt.Errorf("create d2d context: %w", err)
	}
	s.dc.SetAntialiasMode(com.D2D1_ANTIALIAS_MODE_PER_PRIMITIVE)
	s.dc.SetTextAntialiasMode(com.D2D1_TEXT_ANTIALIAS_MODE_GRAYSCALE)
	if s.dev.TextParams != nil {
		s.dc.SetTextRenderingParams(s.dev.TextParams)
	}
	s.dc.SetDpi(float32(s.dpi), float32(s.dpi))

	if s.brush, err = s.dc.CreateSolidColorBrush(com.D2D1_COLOR_F{A: 1}); err != nil {
		return fmt.Errorf("create brush: %w", err)
	}

	desc := com.DXGI_SWAP_CHAIN_DESC1{
		Width:       uint32(s.widthPx),
		Height:      uint32(s.heightPx),
		Format:      com.DXGI_FORMAT_B8G8R8A8_UNORM,
		SampleDesc:  com.DXGI_SAMPLE_DESC{Count: 1, Quality: 0},
		BufferUsage: com.DXGI_USAGE_RENDER_TARGET_OUTPUT,
		BufferCount: 2,
		Scaling:     com.DXGI_SCALING_STRETCH,
		SwapEffect:  com.DXGI_SWAP_EFFECT_FLIP_SEQUENTIAL,
		AlphaMode:   com.DXGI_ALPHA_MODE_PREMULTIPLIED,
	}
	if s.swapChain, err = s.dev.Factory2.CreateSwapChainForComposition(s.dev.DXGI, &desc); err != nil {
		return fmt.Errorf("create swapchain: %w", err)
	}
	if err = s.bindBackBuffer(); err != nil {
		return err
	}
	if s.target, err = s.dev.DComp.CreateTargetForHwnd(s.hwnd, true); err != nil {
		return fmt.Errorf("create dcomp target: %w", err)
	}
	if s.visual, err = s.dev.DComp.CreateVisual(); err != nil {
		return fmt.Errorf("create dcomp visual: %w", err)
	}
	if hr := s.visual.SetContent(com.ToUnsafePointer(s.swapChain)); hr.Failed() {
		return hr.Err("visual.SetContent")
	}
	if hr := s.target.SetRoot(s.visual); hr.Failed() {
		return hr.Err("target.SetRoot")
	}
	if hr := s.dev.DComp.Commit(); hr.Failed() {
		return hr.Err("dcomp.Commit")
	}
	return nil
}

func (s *Surface) bindBackBuffer() error {
	surf, err := s.swapChain.GetBuffer(0)
	if err != nil {
		return err
	}
	defer com.Release(&surf)

	props := com.D2D1_BITMAP_PROPERTIES1{
		PixelFormat: com.D2D1_PIXEL_FORMAT{
			Format:    com.DXGI_FORMAT_B8G8R8A8_UNORM,
			AlphaMode: com.D2D1_ALPHA_MODE_PREMULTIPLIED,
		},
		DpiX:          float32(s.dpi),
		DpiY:          float32(s.dpi),
		BitmapOptions: com.D2D1_BITMAP_OPTIONS_TARGET | com.D2D1_BITMAP_OPTIONS_CANNOT_DRAW,
	}
	bmp, err := s.dc.CreateBitmapFromDxgiSurface(surf, &props)
	if err != nil {
		return err
	}
	s.backBuf = bmp
	s.dc.SetTarget(s.backBuf)
	return nil
}

// Resize updates the swap chain pixel dimensions and DPI with zero allocations
// of DirectComposition visuals.
func (s *Surface) Resize(widthPx, heightPx, dpi int) error {
	if widthPx < 1 {
		widthPx = 1
	}
	if heightPx < 1 {
		heightPx = 1
	}
	if dpi <= 0 {
		dpi = s.dpi
	}
	if !s.Attached() {
		return s.EnsureAttached(widthPx, heightPx, dpi)
	}
	if widthPx == s.widthPx && heightPx == s.heightPx && dpi == s.dpi && s.backBuf != nil {
		return nil
	}
	s.dpi = dpi
	s.dc.SetDpi(float32(dpi), float32(dpi))
	if widthPx == s.widthPx && heightPx == s.heightPx && s.backBuf != nil {
		// DPI changed without pixel dimension change: rebind backbuffer DPI.
		s.dc.SetTarget(nil)
		com.Release(&s.backBuf)
		return s.bindBackBuffer()
	}

	s.dc.SetTarget(nil)
	com.Release(&s.backBuf)
	if hr := s.swapChain.ResizeBuffers(2, uint32(widthPx), uint32(heightPx), com.DXGI_FORMAT_B8G8R8A8_UNORM, 0); hr.Failed() {
		if com.IsDeviceLost(hr) {
			return hr.Err("ResizeBuffers")
		}
		return hr.Err("ResizeBuffers")
	}
	s.widthPx = widthPx
	s.heightPx = heightPx
	return s.bindBackBuffer()
}

// Recreate tears down and re-attaches all per-window GPU resources after a
// device-lost reset.
func (s *Surface) Recreate(widthPx, heightPx, dpi int) error {
	s.Close()
	if widthPx < 1 {
		widthPx = 1
	}
	if heightPx < 1 {
		heightPx = 1
	}
	if dpi <= 0 {
		dpi = 96
	}
	s.widthPx = widthPx
	s.heightPx = heightPx
	s.dpi = dpi
	if err := s.attach(); err != nil {
		s.Close()
		return err
	}
	s.epoch = s.dev.Epoch()
	return nil
}

func (s *Surface) WidthPx() int      { return s.widthPx }
func (s *Surface) HeightPx() int     { return s.heightPx }
func (s *Surface) DPI() int          { return s.dpi }
func (s *Surface) WidthDIP() float32 { return float32(s.widthPx) * 96.0 / float32(s.dpi) }
func (s *Surface) HeightDIP() float32 {
	return float32(s.heightPx) * 96.0 / float32(s.dpi)
}

func (s *Surface) DC() *com.ID2D1DeviceContext { return s.dc }
func (s *Surface) Device() *Device             { return s.dev }

// MaxBitmapSize queries the underlying Direct3D/Direct2D hardware maximum texture edge.
func (s *Surface) MaxBitmapSize() int {
	if s == nil || s.dc == nil {
		return 16384
	}
	m := int(s.dc.GetMaximumBitmapSize())
	if m < 2048 {
		return 2048
	}
	// Direct2D WARP software devices report 8,388,608 (2^23); cap at the D3D11
	// hardware texture limit (16384) so giant images still use virtual tiling.
	if m > 16384 {
		return 16384
	}
	return m
}

// BeginFrame starts a Direct2D frame and clears the swap chain backbuffer with zero heap allocations.
func (s *Surface) BeginFrame(clearTransparent bool, opaqueBg Color) *Canvas {
	s.dc.BeginDraw()
	id := com.MatrixIdentity()
	s.dc.SetTransform(&id)
	var clr com.D2D1_COLOR_F
	if !clearTransparent {
		clr = opaqueBg.D2D()
	}
	s.dc.Clear(&clr)
	s.canvas.surf = s
	s.canvas.dc = s.dc
	s.canvas.brush = s.brush
	s.canvas.dev = s.dev
	s.canvas.d2dFactory = nil
	s.canvas.roundStroke = nil
	s.canvas.dpi = float32(s.dpi)
	s.canvas.clipGeos = s.canvas.clipGeos[:0]
	s.canvas.xform = s.canvas.xform[:0]
	return &s.canvas
}

// EndFrame finishes Direct2D drawing, presents the swap chain, and commits the
// DirectComposition visual tree.
func (s *Surface) EndFrame() (deviceLost bool, err error) {
	if hr := s.dc.EndDraw(); hr.Failed() {
		return com.IsDeviceLost(hr), hr.Err("EndDraw")
	}
	if hr := s.swapChain.Present(0, 0); hr.Failed() {
		return com.IsDeviceLost(hr), hr.Err("Present")
	}
	if hr := s.dev.DComp.Commit(); hr.Failed() {
		return com.IsDeviceLost(hr), hr.Err("DComp.Commit")
	}
	return false, nil
}

// Capture renders one GPU frame onto an offscreen Direct2D target bitmap and
// reads back the exact RGBA pixels via ID2D1Bitmap1::Map (works even when the
// Windows desktop is locked or headless).
func (s *Surface) Capture(backdrop Color, draw func(c *Canvas)) (*image.RGBA, error) {
	if s == nil || s.widthPx < 1 || s.heightPx < 1 {
		return nil, fmt.Errorf("surface not ready")
	}
	if !s.Attached() {
		if err := s.EnsureAttached(s.widthPx, s.heightPx, s.dpi); err != nil {
			return nil, err
		}
	}
	if s.dc == nil {
		return nil, fmt.Errorf("surface not ready")
	}
	size := com.D2D1_SIZE_U{Width: uint32(s.widthPx), Height: uint32(s.heightPx)}
	pf := com.D2D1_PIXEL_FORMAT{
		Format:    com.DXGI_FORMAT_B8G8R8A8_UNORM,
		AlphaMode: com.D2D1_ALPHA_MODE_PREMULTIPLIED,
	}
	targetProps := com.D2D1_BITMAP_PROPERTIES1{
		PixelFormat:   pf,
		DpiX:          float32(s.dpi),
		DpiY:          float32(s.dpi),
		BitmapOptions: com.D2D1_BITMAP_OPTIONS_TARGET,
	}
	target, err := s.dc.CreateBitmap1(size, nil, 0, &targetProps)
	if err != nil {
		return nil, fmt.Errorf("create capture target: %w", err)
	}
	defer com.Release(&target)

	cpuProps := com.D2D1_BITMAP_PROPERTIES1{
		PixelFormat:   pf,
		DpiX:          float32(s.dpi),
		DpiY:          float32(s.dpi),
		BitmapOptions: com.D2D1_BITMAP_OPTIONS_CPU_READ | com.D2D1_BITMAP_OPTIONS_CANNOT_DRAW,
	}
	staging, err := s.dc.CreateBitmap1(size, nil, 0, &cpuProps)
	if err != nil {
		return nil, fmt.Errorf("create staging bitmap: %w", err)
	}
	defer com.Release(&staging)

	s.dc.SetTarget(target)
	defer s.dc.SetTarget(s.backBuf)

	s.dc.BeginDraw()
	id := com.MatrixIdentity()
	s.dc.SetTransform(&id)
	clr := backdrop.WithAlpha(1).D2D()
	s.dc.Clear(&clr)
	c := &Canvas{
		surf:  s,
		dc:    s.dc,
		brush: s.brush,
		dev:   s.dev,
		dpi:   float32(s.dpi),
	}
	if draw != nil {
		draw(c)
	}
	if hr := s.dc.EndDraw(); hr.Failed() {
		return nil, hr.Err("capture EndDraw")
	}
	if hr := staging.CopyFromBitmap(nil, target, nil); hr.Failed() {
		return nil, hr.Err("capture CopyFromBitmap")
	}
	var mapped com.D2D1_MAPPED_RECT
	if hr := staging.Map(com.D2D1_MAP_OPTIONS_READ, &mapped); hr.Failed() {
		return nil, hr.Err("capture Map")
	}
	defer staging.Unmap()

	img := image.NewRGBA(image.Rect(0, 0, s.widthPx, s.heightPx))
	pitch := int(mapped.Pitch)
	src := unsafe.Slice(mapped.Bits, pitch*s.heightPx)
	for y := range s.heightPx {
		row := src[y*pitch : y*pitch+s.widthPx*4]
		dst := img.Pix[y*img.Stride : y*img.Stride+s.widthPx*4]
		for x := 0; x < s.widthPx*4; x += 4 {
			dst[x] = row[x+2]
			dst[x+1] = row[x+1]
			dst[x+2] = row[x]
			dst[x+3] = 255
		}
	}
	return img, nil
}

// Detach releases all GPU resources and scratch upload buffers owned by this
// surface so the shared GPU device can be suspended while the window is hidden.
func (s *Surface) Detach() {
	if s == nil {
		return
	}
	s.Close()
	s.epoch = 0
	s.uploadScratch = nil
}

func (s *Surface) Close() {
	if s == nil {
		return
	}
	if s.dc != nil {
		s.dc.SetTarget(nil)
	}
	com.Release(&s.backBuf)
	com.Release(&s.brush)
	if s.visual != nil {
		s.visual.SetContent(nil)
	}
	if s.target != nil {
		s.target.SetRoot(nil)
	}
	com.Release(&s.visual)
	com.Release(&s.target)
	if s.dev != nil && s.dev.DComp != nil {
		s.dev.DComp.Commit()
	}
	com.Release(&s.swapChain)
	com.Release(&s.dc)
}
