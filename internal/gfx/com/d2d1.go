//go:build windows

package com

import (
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modD2D1               = windows.NewLazySystemDLL("d2d1.dll")
	procD2D1CreateFactory = modD2D1.NewProc("D2D1CreateFactory")
)

var (
	IID_ID2D1Factory1 = GUID{Data1: 0xbb12d362, Data2: 0xdaee, Data3: 0x4b9a, Data4: [8]byte{0xaa, 0x1d, 0x14, 0xba, 0x40, 0x1c, 0xfa, 0x1f}}

	// Built-in Direct2D 1.1 Effect CLSIDs (verified against d2d1effects.h).
	CLSID_D2D1ColorMatrix       = GUID{Data1: 0x921f03d6, Data2: 0x641c, Data3: 0x47df, Data4: [8]byte{0x85, 0x2d, 0xb4, 0xbb, 0x61, 0x53, 0xae, 0x11}}
	CLSID_D2D1ColorManagement   = GUID{Data1: 0x1a28524c, Data2: 0xfdd6, Data3: 0x4aa4, Data4: [8]byte{0xae, 0x8f, 0x83, 0x7e, 0xb8, 0x26, 0x7b, 0x37}}
	CLSID_D2D1Scale             = GUID{Data1: 0x9daf9369, Data2: 0x3846, Data3: 0x4d0e, Data4: [8]byte{0xa4, 0x4e, 0x0c, 0x60, 0x79, 0x34, 0xa5, 0xd7}}
	CLSID_D2D12DAffineTransform = GUID{Data1: 0x6aa97485, Data2: 0x6354, Data3: 0x4cfc, Data4: [8]byte{0x90, 0x8c, 0xe4, 0xa7, 0x4f, 0x62, 0xc9, 0x6c}}
)

const (
	D2D1_FACTORY_TYPE_SINGLE_THREADED uint32 = 0
	D2D1_FACTORY_TYPE_MULTI_THREADED  uint32 = 1

	D2D1_DEVICE_CONTEXT_OPTIONS_NONE uint32 = 0

	D2D1_ALPHA_MODE_UNKNOWN       uint32 = 0
	D2D1_ALPHA_MODE_PREMULTIPLIED uint32 = 1
	D2D1_ALPHA_MODE_STRAIGHT      uint32 = 2
	D2D1_ALPHA_MODE_IGNORE        uint32 = 3

	D2D1_BITMAP_OPTIONS_NONE           uint32 = 0x00000000
	D2D1_BITMAP_OPTIONS_TARGET         uint32 = 0x00000001
	D2D1_BITMAP_OPTIONS_CANNOT_DRAW    uint32 = 0x00000002
	D2D1_BITMAP_OPTIONS_CPU_READ       uint32 = 0x00000004
	D2D1_BITMAP_OPTIONS_GDI_COMPATIBLE uint32 = 0x00000008

	D2D1_ANTIALIAS_MODE_PER_PRIMITIVE uint32 = 0
	D2D1_ANTIALIAS_MODE_ALIASED       uint32 = 1

	D2D1_TEXT_ANTIALIAS_MODE_DEFAULT   uint32 = 0
	D2D1_TEXT_ANTIALIAS_MODE_CLEARTYPE uint32 = 1
	D2D1_TEXT_ANTIALIAS_MODE_GRAYSCALE uint32 = 2
	D2D1_TEXT_ANTIALIAS_MODE_ALIASED   uint32 = 3

	D2D1_DRAW_TEXT_OPTIONS_NONE              uint32 = 0x00000000
	D2D1_DRAW_TEXT_OPTIONS_NO_SNAP           uint32 = 0x00000001
	D2D1_DRAW_TEXT_OPTIONS_CLIP              uint32 = 0x00000002
	D2D1_DRAW_TEXT_OPTIONS_ENABLE_COLOR_FONT uint32 = 0x00000004

	D2D1_BITMAP_INTERPOLATION_MODE_NEAREST_NEIGHBOR uint32 = 0
	D2D1_BITMAP_INTERPOLATION_MODE_LINEAR           uint32 = 1

	D2D1_INTERPOLATION_MODE_NEAREST_NEIGHBOR    uint32 = 0
	D2D1_INTERPOLATION_MODE_LINEAR              uint32 = 1
	D2D1_INTERPOLATION_MODE_CUBIC               uint32 = 2
	D2D1_INTERPOLATION_MODE_MULTI_SAMPLE_LINEAR uint32 = 3
	D2D1_INTERPOLATION_MODE_ANISOTROPIC         uint32 = 4
	D2D1_INTERPOLATION_MODE_HIGH_QUALITY_CUBIC  uint32 = 5

	D2D1_COMPOSITE_MODE_SOURCE_OVER uint32 = 0

	D2D1_EXTEND_MODE_CLAMP  uint32 = 0
	D2D1_EXTEND_MODE_WRAP   uint32 = 1
	D2D1_EXTEND_MODE_MIRROR uint32 = 2

	D2D1_COLOR_SPACE_CUSTOM uint32 = 0
	D2D1_COLOR_SPACE_SRGB   uint32 = 1
	D2D1_COLOR_SPACE_SCRGB  uint32 = 2

	D2D1_PROPERTY_TYPE_UNKNOWN uint32 = 0

	D2D1_COLORMATRIX_PROP_COLOR_MATRIX uint32 = 0
	D2D1_COLORMATRIX_PROP_ALPHA_MODE   uint32 = 1
	D2D1_COLORMATRIX_PROP_CLAMP_OUTPUT uint32 = 2

	D2D1_COLORMATRIX_ALPHA_MODE_PREMULTIPLIED uint32 = 1
	D2D1_COLORMATRIX_ALPHA_MODE_STRAIGHT      uint32 = 2

	D2D1_COLORMANAGEMENT_PROP_SOURCE_COLOR_CONTEXT         uint32 = 0
	D2D1_COLORMANAGEMENT_PROP_SOURCE_RENDERING_INTENT      uint32 = 1
	D2D1_COLORMANAGEMENT_PROP_DESTINATION_COLOR_CONTEXT    uint32 = 2
	D2D1_COLORMANAGEMENT_PROP_DESTINATION_RENDERING_INTENT uint32 = 3
	D2D1_COLORMANAGEMENT_PROP_ALPHA_MODE                   uint32 = 4
	D2D1_COLORMANAGEMENT_PROP_QUALITY                      uint32 = 5

	D2D1_COLORMANAGEMENT_ALPHA_MODE_PREMULTIPLIED uint32 = 1
	D2D1_COLORMANAGEMENT_ALPHA_MODE_STRAIGHT      uint32 = 2

	D2D1_COLORMANAGEMENT_QUALITY_PROOF  uint32 = 0
	D2D1_COLORMANAGEMENT_QUALITY_NORMAL uint32 = 1
	D2D1_COLORMANAGEMENT_QUALITY_BEST   uint32 = 2

	D2D1_CAP_STYLE_FLAT     uint32 = 0
	D2D1_CAP_STYLE_SQUARE   uint32 = 1
	D2D1_CAP_STYLE_ROUND    uint32 = 2
	D2D1_CAP_STYLE_TRIANGLE uint32 = 3

	D2D1_LINE_JOIN_MITER uint32 = 0
	D2D1_LINE_JOIN_BEVEL uint32 = 1
	D2D1_LINE_JOIN_ROUND uint32 = 2

	D2D1_DASH_STYLE_CUSTOM        = 5
	D2D1_DASH_STYLE_SOLID  uint32 = 0
	D2D1_DASH_STYLE_DASH   uint32 = 1
	D2D1_DASH_STYLE_DOT    uint32 = 2

	D2D1_FIGURE_BEGIN_FILLED uint32 = 0
	D2D1_FIGURE_BEGIN_HOLLOW uint32 = 1
	D2D1_FIGURE_END_OPEN     uint32 = 0
	D2D1_FIGURE_END_CLOSED   uint32 = 1

	D2D1_SWEEP_DIRECTION_COUNTER_CLOCKWISE uint32 = 0
	D2D1_SWEEP_DIRECTION_CLOCKWISE         uint32 = 1
	D2D1_ARC_SIZE_SMALL                    uint32 = 0
	D2D1_ARC_SIZE_LARGE                    uint32 = 1

	D2D1_FILL_MODE_ALTERNATE uint32 = 0
	D2D1_FILL_MODE_WINDING   uint32 = 1

	D2D1_LAYER_OPTIONS1_NONE                       uint32 = 0
	D2D1_LAYER_OPTIONS1_INITIALIZE_FROM_BACKGROUND uint32 = 1
	D2D1_LAYER_OPTIONS1_IGNORE_ALPHA               uint32 = 2

	D2D1_UNIT_MODE_DIPS   uint32 = 0
	D2D1_UNIT_MODE_PIXELS uint32 = 1

	D2D1_MAP_OPTIONS_NONE    uint32 = 0
	D2D1_MAP_OPTIONS_READ    uint32 = 1
	D2D1_MAP_OPTIONS_WRITE   uint32 = 2
	D2D1_MAP_OPTIONS_DISCARD uint32 = 4
)

type D2D1_COLOR_F struct {
	R, G, B, A float32
}

type D2D1_POINT_2F struct {
	X, Y float32
}

type D2D1_SIZE_F struct {
	Width, Height float32
}

type D2D1_SIZE_U struct {
	Width, Height uint32
}

type D2D1_POINT_2U struct {
	X, Y uint32
}

type D2D1_MAPPED_RECT struct {
	Pitch uint32
	Bits  *byte
}

type D2D1_RECT_F struct {
	Left, Top, Right, Bottom float32
}

type D2D1_RECT_U struct {
	Left, Top, Right, Bottom uint32
}

type D2D1_ROUNDED_RECT struct {
	Rect    D2D1_RECT_F
	RadiusX float32
	RadiusY float32
}

type D2D1_ELLIPSE struct {
	Point   D2D1_POINT_2F
	RadiusX float32
	RadiusY float32
}

type D2D1_MATRIX_3X2_F struct {
	M11, M12 float32
	M21, M22 float32
	M31, M32 float32
}

func MatrixIdentity() D2D1_MATRIX_3X2_F {
	return D2D1_MATRIX_3X2_F{M11: 1, M22: 1}
}

func MatrixTranslation(tx, ty float32) D2D1_MATRIX_3X2_F {
	return D2D1_MATRIX_3X2_F{M11: 1, M22: 1, M31: tx, M32: ty}
}

func MatrixScaleAround(sx, sy, cx, cy float32) D2D1_MATRIX_3X2_F {
	return D2D1_MATRIX_3X2_F{
		M11: sx,
		M22: sy,
		M31: cx - sx*cx,
		M32: cy - sy*cy,
	}
}

// MatrixMultiply computes row-vector matrix composition a * b (apply a then b).
func MatrixMultiply(a, b D2D1_MATRIX_3X2_F) D2D1_MATRIX_3X2_F {
	return D2D1_MATRIX_3X2_F{
		M11: a.M11*b.M11 + a.M12*b.M21,
		M12: a.M11*b.M12 + a.M12*b.M22,
		M21: a.M21*b.M11 + a.M22*b.M21,
		M22: a.M21*b.M12 + a.M22*b.M22,
		M31: a.M31*b.M11 + a.M32*b.M21 + b.M31,
		M32: a.M31*b.M12 + a.M32*b.M22 + b.M32,
	}
}

// MatrixFlipH mirrors a [0,w] x [0,h] image horizontally.
func MatrixFlipH(w float32) D2D1_MATRIX_3X2_F {
	return D2D1_MATRIX_3X2_F{M11: -1, M22: 1, M31: w}
}

// MatrixFlipV mirrors a [0,w] x [0,h] image vertically.
func MatrixFlipV(h float32) D2D1_MATRIX_3X2_F {
	return D2D1_MATRIX_3X2_F{M11: 1, M22: -1, M32: h}
}

// MatrixRotation90CW rotates a [0,w] x [0,h] rectangle clockwise by turns*90 degrees
// and translates the result back into positive coordinates [0,outW] x [0,outH].
func MatrixRotation90CW(turns int, w, h float32) D2D1_MATRIX_3X2_F {
	switch ((turns % 4) + 4) % 4 {
	case 1:
		return D2D1_MATRIX_3X2_F{M12: 1, M21: -1, M31: h}
	case 2:
		return D2D1_MATRIX_3X2_F{M11: -1, M22: -1, M31: w, M32: h}
	case 3:
		return D2D1_MATRIX_3X2_F{M12: -1, M21: 1, M32: w}
	default:
		return MatrixIdentity()
	}
}

// MatrixEXIFOrientation maps raw pixel coordinates [0,w] x [0,h] into upright display
// coordinates for EXIF Orientation tags 1..8, returning the matrix and upright dimensions.
func MatrixEXIFOrientation(orient uint8, w, h float32) (D2D1_MATRIX_3X2_F, float32, float32) {
	switch orient {
	case 2:
		return MatrixFlipH(w), w, h
	case 3:
		return MatrixRotation90CW(2, w, h), w, h
	case 4:
		return MatrixFlipV(h), w, h
	case 5:
		return D2D1_MATRIX_3X2_F{M12: 1, M21: 1}, h, w
	case 6:
		return MatrixRotation90CW(1, w, h), h, w
	case 7:
		return D2D1_MATRIX_3X2_F{M12: -1, M21: -1, M31: h, M32: w}, h, w
	case 8:
		return MatrixRotation90CW(3, w, h), h, w
	default:
		return MatrixIdentity(), w, h
	}
}

type D2D1_MATRIX_4X4_F struct {
	M [4][4]float32
}

type D2D1_MATRIX_5X4_F struct {
	M [5][4]float32
}

type D2D1_BRUSH_PROPERTIES struct {
	Opacity   float32
	Transform D2D1_MATRIX_3X2_F
}

type D2D1_BITMAP_BRUSH_PROPERTIES1 struct {
	ExtendModeX       uint32
	ExtendModeY       uint32
	InterpolationMode uint32
}

type D2D1_PIXEL_FORMAT struct {
	Format    uint32
	AlphaMode uint32
}

type D2D1_BITMAP_PROPERTIES1 struct {
	PixelFormat   D2D1_PIXEL_FORMAT
	DpiX          float32
	DpiY          float32
	BitmapOptions uint32
	ColorContext  uintptr
}

type D2D1_STROKE_STYLE_PROPERTIES struct {
	StartCap   uint32
	EndCap     uint32
	DashCap    uint32
	LineJoin   uint32
	MiterLimit float32
	DashStyle  uint32
	DashOffset float32
}

type D2D1_LAYER_PARAMETERS1 struct {
	ContentBounds     D2D1_RECT_F
	GeometricMask     *ID2D1Geometry
	MaskAntialiasMode uint32
	MaskTransform     D2D1_MATRIX_3X2_F
	Opacity           float32
	OpacityBrush      *ID2D1Brush
	LayerOptions      uint32
}

type D2D1_BEZIER_SEGMENT struct {
	Point1 D2D1_POINT_2F
	Point2 D2D1_POINT_2F
	Point3 D2D1_POINT_2F
}

type D2D1_ARC_SEGMENT struct {
	Point          D2D1_POINT_2F
	Size           D2D1_SIZE_F
	RotationAngle  float32
	SweepDirection uint32
	ArcSize        uint32
}

type ID2D1Resource struct{ IUnknown }
type ID2D1Image struct{ ID2D1Resource }
type ID2D1Brush struct{ ID2D1Resource }
type ID2D1SolidColorBrush struct{ ID2D1Brush }
type ID2D1BitmapBrush1 struct{ ID2D1Brush }
type ID2D1ColorContext struct{ ID2D1Resource }
type ID2D1Properties struct{ IUnknown }
type ID2D1Effect struct{ ID2D1Properties }
type ID2D1Bitmap struct{ ID2D1Image }
type ID2D1Bitmap1 struct{ ID2D1Bitmap }
type ID2D1StrokeStyle struct{ ID2D1Resource }
type ID2D1Geometry struct{ ID2D1Resource }
type ID2D1PathGeometry struct{ ID2D1Geometry }
type ID2D1RoundedRectangleGeometry struct{ ID2D1Geometry }
type ID2D1GeometrySink struct{ IUnknown }
type ID2D1Layer struct{ ID2D1Resource }
type ID2D1Device struct{ ID2D1Resource }
type ID2D1DeviceContext struct{ ID2D1Resource }
type ID2D1Factory1 struct{ IUnknown }

func D2D1CreateFactory1(factoryType uint32) (*ID2D1Factory1, error) {
	var factory *ID2D1Factory1
	r1, _, _ := procD2D1CreateFactory.Call(
		uintptr(factoryType),
		uintptr(unsafe.Pointer(&IID_ID2D1Factory1)),
		0, // options
		uintptr(unsafe.Pointer(&factory)),
	)
	hr := HRESULT(r1)
	if hr.Failed() {
		return nil, hr.Err("D2D1CreateFactory")
	}
	return factory, nil
}

// ID2D1Factory methods
func (f *ID2D1Factory1) CreateRoundedRectangleGeometry(rr *D2D1_ROUNDED_RECT) (*ID2D1RoundedRectangleGeometry, error) {
	var g *ID2D1RoundedRectangleGeometry
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(f), 6), uintptr(unsafe.Pointer(f)), uintptr(unsafe.Pointer(rr)), uintptr(unsafe.Pointer(&g)))
	hr := HRESULT(r1)
	runtime.KeepAlive(rr)
	runtime.KeepAlive(&g)
	if hr.Failed() {
		return nil, hr.Err("CreateRoundedRectangleGeometry")
	}
	return g, nil
}

func (f *ID2D1Factory1) CreatePathGeometry() (*ID2D1PathGeometry, error) {
	var g *ID2D1PathGeometry
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(f), 10), uintptr(unsafe.Pointer(f)), uintptr(unsafe.Pointer(&g)))
	hr := HRESULT(r1)
	runtime.KeepAlive(&g)
	if hr.Failed() {
		return nil, hr.Err("CreatePathGeometry")
	}
	return g, nil
}

func (f *ID2D1Factory1) CreateStrokeStyle(props *D2D1_STROKE_STYLE_PROPERTIES, dashes []float32) (*ID2D1StrokeStyle, error) {
	var ss *ID2D1StrokeStyle
	var dashPtr unsafe.Pointer
	if len(dashes) > 0 {
		dashPtr = unsafe.Pointer(&dashes[0])
	}
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(f), 11), uintptr(unsafe.Pointer(f)), uintptr(unsafe.Pointer(props)),
		uintptr(dashPtr),
		uintptr(len(dashes)),
		uintptr(unsafe.Pointer(&ss)))
	hr := HRESULT(r1)
	runtime.KeepAlive(props)
	runtime.KeepAlive(dashes)
	runtime.KeepAlive(&ss)
	if hr.Failed() {
		return nil, hr.Err("CreateStrokeStyle")
	}
	return ss, nil
}

// ID2D1Factory1 slot 17: CreateDevice
func (f *ID2D1Factory1) CreateDevice(dxgiDevice *IDXGIDevice) (*ID2D1Device, error) {
	var dev *ID2D1Device
	hr := CallHR(unsafe.Pointer(f), 17, uintptr(unsafe.Pointer(dxgiDevice)), uintptr(unsafe.Pointer(&dev)))
	if hr.Failed() {
		return nil, hr.Err("ID2D1Factory1.CreateDevice")
	}
	return dev, nil
}

// ID2D1Device slot 4: CreateDeviceContext
func (d *ID2D1Device) CreateDeviceContext(opts uint32) (*ID2D1DeviceContext, error) {
	var dc *ID2D1DeviceContext
	hr := CallHR(unsafe.Pointer(d), 4, uintptr(opts), uintptr(unsafe.Pointer(&dc)))
	if hr.Failed() {
		return nil, hr.Err("ID2D1Device.CreateDeviceContext")
	}
	return dc, nil
}

// ID2D1Brush / ID2D1SolidColorBrush
func (b *ID2D1SolidColorBrush) SetOpacity(opacity float32) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(b), 4), uintptr(unsafe.Pointer(b)), F32(opacity))
}

func (b *ID2D1SolidColorBrush) SetColor(c *D2D1_COLOR_F) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(b), 8), uintptr(unsafe.Pointer(b)), uintptr(unsafe.Pointer(c)))
	runtime.KeepAlive(c)
}

// GetColor demonstrates MSVC Win64 COM UDT return via hidden pointer in RDX.
func (b *ID2D1SolidColorBrush) GetColor() D2D1_COLOR_F {
	var out D2D1_COLOR_F
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(b), 9), uintptr(unsafe.Pointer(b)), uintptr(unsafe.Pointer(&out)))
	runtime.KeepAlive(&out)
	return out
}

// ID2D1PathGeometry & ID2D1GeometrySink
func (p *ID2D1PathGeometry) Open() (*ID2D1GeometrySink, error) {
	var sink *ID2D1GeometrySink
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(p), 17), uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&sink)))
	hr := HRESULT(r1)
	runtime.KeepAlive(&sink)
	if hr.Failed() {
		return nil, hr.Err("ID2D1PathGeometry.Open")
	}
	return sink, nil
}

func (s *ID2D1GeometrySink) SetFillMode(mode uint32) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(s), 3), uintptr(unsafe.Pointer(s)), uintptr(mode))
}

func (s *ID2D1GeometrySink) BeginFigure(pt D2D1_POINT_2F, figBegin uint32) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(s), 5), uintptr(unsafe.Pointer(s)), Pack2F32(pt.X, pt.Y), uintptr(figBegin))
}

func (s *ID2D1GeometrySink) EndFigure(figEnd uint32) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(s), 8), uintptr(unsafe.Pointer(s)), uintptr(figEnd))
}

func (s *ID2D1GeometrySink) Close() HRESULT {
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(s), 9), uintptr(unsafe.Pointer(s)))
	return HRESULT(r1)
}

func (s *ID2D1GeometrySink) AddLine(pt D2D1_POINT_2F) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(s), 10), uintptr(unsafe.Pointer(s)), Pack2F32(pt.X, pt.Y))
}

func (s *ID2D1GeometrySink) AddBezier(seg *D2D1_BEZIER_SEGMENT) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(s), 11), uintptr(unsafe.Pointer(s)), uintptr(unsafe.Pointer(seg)))
	runtime.KeepAlive(seg)
}

func (s *ID2D1GeometrySink) AddArc(seg *D2D1_ARC_SEGMENT) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(s), 14), uintptr(unsafe.Pointer(s)), uintptr(unsafe.Pointer(seg)))
	runtime.KeepAlive(seg)
}

// ID2D1Bitmap1
func (b *ID2D1Bitmap1) GetPixelSize() D2D1_SIZE_U {
	var out D2D1_SIZE_U
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(b), 5), uintptr(unsafe.Pointer(b)), uintptr(unsafe.Pointer(&out)))
	runtime.KeepAlive(&out)
	return out
}

// ID2D1Bitmap slot 8: CopyFromBitmap
func (b *ID2D1Bitmap1) CopyFromBitmap(dstPoint *D2D1_POINT_2U, src *ID2D1Bitmap1, srcRect *D2D1_RECT_U) HRESULT {
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(b), 8), uintptr(unsafe.Pointer(b)), uintptr(unsafe.Pointer(dstPoint)), uintptr(unsafe.Pointer(src)), uintptr(unsafe.Pointer(srcRect)))
	hr := HRESULT(r1)
	runtime.KeepAlive(dstPoint)
	runtime.KeepAlive(srcRect)
	return hr
}

func (b *ID2D1Bitmap1) CopyFromMemory(dstRect *D2D1_RECT_U, src unsafe.Pointer, pitch uint32) HRESULT {
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(b), 10), uintptr(unsafe.Pointer(b)), uintptr(unsafe.Pointer(dstRect)), uintptr(src), uintptr(pitch))
	hr := HRESULT(r1)
	runtime.KeepAlive(dstRect)
	runtime.KeepAlive(src)
	return hr
}

// ID2D1Bitmap1 slot 14: Map
func (b *ID2D1Bitmap1) Map(options uint32, mapped *D2D1_MAPPED_RECT) HRESULT {
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(b), 14), uintptr(unsafe.Pointer(b)), uintptr(options), uintptr(unsafe.Pointer(mapped)))
	hr := HRESULT(r1)
	runtime.KeepAlive(mapped)
	return hr
}

// ID2D1Bitmap1 slot 15: Unmap
func (b *ID2D1Bitmap1) Unmap() HRESULT {
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(b), 15), uintptr(unsafe.Pointer(b)))
	return HRESULT(r1)
}

// ID2D1DeviceContext (inherits ID2D1RenderTarget slots 4..56, adds slots 57..91)
func (dc *ID2D1DeviceContext) CreateSolidColorBrush(c D2D1_COLOR_F) (*ID2D1SolidColorBrush, error) {
	var b *ID2D1SolidColorBrush
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 8), uintptr(unsafe.Pointer(dc)), uintptr(unsafe.Pointer(&c)), 0, uintptr(unsafe.Pointer(&b)))
	hr := HRESULT(r1)
	runtime.KeepAlive(&c)
	runtime.KeepAlive(&b)
	if hr.Failed() {
		return nil, hr.Err("CreateSolidColorBrush")
	}
	return b, nil
}

func (dc *ID2D1DeviceContext) DrawLine(p0, p1 D2D1_POINT_2F, brush *ID2D1SolidColorBrush, strokeWidth float32, style *ID2D1StrokeStyle) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 15), uintptr(unsafe.Pointer(dc)), Pack2F32(p0.X, p0.Y),
		Pack2F32(p1.X, p1.Y),
		uintptr(unsafe.Pointer(brush)),
		F32(strokeWidth),
		uintptr(unsafe.Pointer(style)))
}

func (dc *ID2D1DeviceContext) DrawRectangle(r *D2D1_RECT_F, brush *ID2D1SolidColorBrush, strokeWidth float32, style *ID2D1StrokeStyle) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 16), uintptr(unsafe.Pointer(dc)), uintptr(unsafe.Pointer(r)),
		uintptr(unsafe.Pointer(brush)),
		F32(strokeWidth),
		uintptr(unsafe.Pointer(style)))
	runtime.KeepAlive(r)
}

func (dc *ID2D1DeviceContext) FillRectangle(r *D2D1_RECT_F, brush *ID2D1SolidColorBrush) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 17), uintptr(unsafe.Pointer(dc)), uintptr(unsafe.Pointer(r)), uintptr(unsafe.Pointer(brush)))
	runtime.KeepAlive(r)
}

func (dc *ID2D1DeviceContext) DrawRoundedRectangle(rr *D2D1_ROUNDED_RECT, brush *ID2D1SolidColorBrush, strokeWidth float32, style *ID2D1StrokeStyle) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 18), uintptr(unsafe.Pointer(dc)), uintptr(unsafe.Pointer(rr)),
		uintptr(unsafe.Pointer(brush)),
		F32(strokeWidth),
		uintptr(unsafe.Pointer(style)))
	runtime.KeepAlive(rr)
}

func (dc *ID2D1DeviceContext) FillRoundedRectangle(rr *D2D1_ROUNDED_RECT, brush *ID2D1SolidColorBrush) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 19), uintptr(unsafe.Pointer(dc)), uintptr(unsafe.Pointer(rr)), uintptr(unsafe.Pointer(brush)))
	runtime.KeepAlive(rr)
}

func (dc *ID2D1DeviceContext) DrawEllipse(e *D2D1_ELLIPSE, brush *ID2D1SolidColorBrush, strokeWidth float32, style *ID2D1StrokeStyle) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 20), uintptr(unsafe.Pointer(dc)), uintptr(unsafe.Pointer(e)),
		uintptr(unsafe.Pointer(brush)),
		F32(strokeWidth),
		uintptr(unsafe.Pointer(style)))
	runtime.KeepAlive(e)
}

func (dc *ID2D1DeviceContext) FillEllipse(e *D2D1_ELLIPSE, brush *ID2D1SolidColorBrush) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 21), uintptr(unsafe.Pointer(dc)), uintptr(unsafe.Pointer(e)), uintptr(unsafe.Pointer(brush)))
	runtime.KeepAlive(e)
}

func (dc *ID2D1DeviceContext) DrawGeometry(g *ID2D1Geometry, brush *ID2D1SolidColorBrush, strokeWidth float32, style *ID2D1StrokeStyle) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 22), uintptr(unsafe.Pointer(dc)), uintptr(unsafe.Pointer(g)),
		uintptr(unsafe.Pointer(brush)),
		F32(strokeWidth),
		uintptr(unsafe.Pointer(style)))
}

func (dc *ID2D1DeviceContext) FillGeometry(g *ID2D1Geometry, brush *ID2D1SolidColorBrush) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 23), uintptr(unsafe.Pointer(dc)), uintptr(unsafe.Pointer(g)),
		uintptr(unsafe.Pointer(brush)),
		0)
}

func (dc *ID2D1DeviceContext) DrawBitmap(bmp *ID2D1Bitmap1, dst *D2D1_RECT_F, opacity float32, interp uint32, src *D2D1_RECT_F) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 26), uintptr(unsafe.Pointer(dc)), uintptr(unsafe.Pointer(bmp)),
		uintptr(unsafe.Pointer(dst)),
		F32(opacity),
		uintptr(interp),
		uintptr(unsafe.Pointer(src)))
	runtime.KeepAlive(dst)
	runtime.KeepAlive(src)
}

func (dc *ID2D1DeviceContext) DrawTextLayout(origin D2D1_POINT_2F, layout *IDWriteTextLayout, brush *ID2D1SolidColorBrush, opts uint32) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 28), uintptr(unsafe.Pointer(dc)), Pack2F32(origin.X, origin.Y),
		uintptr(unsafe.Pointer(layout)),
		uintptr(unsafe.Pointer(brush)),
		uintptr(opts))
}

func (dc *ID2D1DeviceContext) SetTransform(m *D2D1_MATRIX_3X2_F) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 30), uintptr(unsafe.Pointer(dc)), uintptr(unsafe.Pointer(m)))
	runtime.KeepAlive(m)
}

func (dc *ID2D1DeviceContext) SetAntialiasMode(mode uint32) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 32), uintptr(unsafe.Pointer(dc)), uintptr(mode))
}

func (dc *ID2D1DeviceContext) SetTextAntialiasMode(mode uint32) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 34), uintptr(unsafe.Pointer(dc)), uintptr(mode))
}

func (dc *ID2D1DeviceContext) SetTextRenderingParams(params *IDWriteRenderingParams) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 36), uintptr(unsafe.Pointer(dc)), uintptr(unsafe.Pointer(params)))
}

func (dc *ID2D1DeviceContext) PopLayer() {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 41), uintptr(unsafe.Pointer(dc)))
}

func (dc *ID2D1DeviceContext) PushAxisAlignedClip(r *D2D1_RECT_F, aaMode uint32) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 45), uintptr(unsafe.Pointer(dc)), uintptr(unsafe.Pointer(r)), uintptr(aaMode))
	runtime.KeepAlive(r)
}

func (dc *ID2D1DeviceContext) PopAxisAlignedClip() {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 46), uintptr(unsafe.Pointer(dc)))
}

func (dc *ID2D1DeviceContext) Clear(c *D2D1_COLOR_F) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 47), uintptr(unsafe.Pointer(dc)), uintptr(unsafe.Pointer(c)))
	runtime.KeepAlive(c)
}

func (dc *ID2D1DeviceContext) BeginDraw() {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 48), uintptr(unsafe.Pointer(dc)))
}

func (dc *ID2D1DeviceContext) EndDraw() HRESULT {
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 49), uintptr(unsafe.Pointer(dc)), 0, 0)
	return HRESULT(r1)
}

func (dc *ID2D1DeviceContext) SetDpi(dpiX, dpiY float32) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 51), uintptr(unsafe.Pointer(dc)), F32(dpiX), F32(dpiY))
}

// ID2D1DeviceContext slot 57: CreateBitmap (returns ID2D1Bitmap1)
func (dc *ID2D1DeviceContext) CreateBitmap1(size D2D1_SIZE_U, src unsafe.Pointer, pitch uint32, props *D2D1_BITMAP_PROPERTIES1) (*ID2D1Bitmap1, error) {
	var bmp *ID2D1Bitmap1
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 57), uintptr(unsafe.Pointer(dc)), Pack2U32(size.Width, size.Height),
		uintptr(src),
		uintptr(pitch),
		uintptr(unsafe.Pointer(props)),
		uintptr(unsafe.Pointer(&bmp)))
	hr := HRESULT(r1)
	runtime.KeepAlive(src)
	runtime.KeepAlive(props)
	runtime.KeepAlive(&bmp)
	if hr.Failed() {
		return nil, hr.Err("ID2D1DeviceContext.CreateBitmap")
	}
	return bmp, nil
}

// ID2D1DeviceContext slot 62: CreateBitmapFromDxgiSurface
func (dc *ID2D1DeviceContext) CreateBitmapFromDxgiSurface(surf *IDXGISurface, props *D2D1_BITMAP_PROPERTIES1) (*ID2D1Bitmap1, error) {
	var bmp *ID2D1Bitmap1
	hr := CallHR(unsafe.Pointer(dc), 62,
		uintptr(unsafe.Pointer(surf)),
		uintptr(unsafe.Pointer(props)),
		uintptr(unsafe.Pointer(&bmp)),
	)
	if hr.Failed() {
		return nil, hr.Err("CreateBitmapFromDxgiSurface")
	}
	return bmp, nil
}

// ID2D1DeviceContext slot 74: SetTarget
func (dc *ID2D1DeviceContext) SetTarget(img *ID2D1Bitmap1) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 74), uintptr(unsafe.Pointer(dc)), uintptr(unsafe.Pointer(img)))
}

// ID2D1DeviceContext slot 80: SetUnitMode
func (dc *ID2D1DeviceContext) SetUnitMode(mode uint32) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 80), uintptr(unsafe.Pointer(dc)), uintptr(mode))
}

// ID2D1RenderTarget slot 55: GetMaximumBitmapSize
func (dc *ID2D1DeviceContext) GetMaximumBitmapSize() uint32 {
	r, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 55), uintptr(unsafe.Pointer(dc)))
	return uint32(r)
}

// ID2D1RenderTarget slot 17: FillRectangle accepting any ID2D1Brush (e.g. ID2D1BitmapBrush1).
func (dc *ID2D1DeviceContext) FillRectangleBrush(r *D2D1_RECT_F, brush *ID2D1Brush) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 17), uintptr(unsafe.Pointer(dc)), uintptr(unsafe.Pointer(r)), uintptr(unsafe.Pointer(brush)))
	runtime.KeepAlive(r)
}

// ID2D1DeviceContext slot 59: CreateColorContext
func (dc *ID2D1DeviceContext) CreateColorContext(space uint32, profile []byte) (*ID2D1ColorContext, error) {
	var cc *ID2D1ColorContext
	var ptr unsafe.Pointer
	if len(profile) > 0 {
		ptr = unsafe.Pointer(&profile[0])
	}
	hr := CallHR(unsafe.Pointer(dc), 59,
		uintptr(space),
		uintptr(ptr),
		uintptr(len(profile)),
		uintptr(unsafe.Pointer(&cc)),
	)
	runtime.KeepAlive(profile)
	if hr.Failed() {
		return nil, hr.Err("CreateColorContext")
	}
	return cc, nil
}

// ID2D1DeviceContext slot 63: CreateEffect
func (dc *ID2D1DeviceContext) CreateEffect(clsid *GUID) (*ID2D1Effect, error) {
	var eff *ID2D1Effect
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 63), uintptr(unsafe.Pointer(dc)), uintptr(unsafe.Pointer(clsid)),
		uintptr(unsafe.Pointer(&eff)))
	hr := HRESULT(r1)
	runtime.KeepAlive(clsid)
	runtime.KeepAlive(&eff)
	if hr.Failed() {
		return nil, hr.Err("CreateEffect")
	}
	return eff, nil
}

// ID2D1DeviceContext slot 66: CreateBitmapBrush (returns ID2D1BitmapBrush1)
func (dc *ID2D1DeviceContext) CreateBitmapBrush(bmp *ID2D1Bitmap1, bmpProps *D2D1_BITMAP_BRUSH_PROPERTIES1, brushProps *D2D1_BRUSH_PROPERTIES) (*ID2D1BitmapBrush1, error) {
	var b *ID2D1BitmapBrush1
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 66), uintptr(unsafe.Pointer(dc)), uintptr(unsafe.Pointer(bmp)),
		uintptr(unsafe.Pointer(bmpProps)),
		uintptr(unsafe.Pointer(brushProps)),
		uintptr(unsafe.Pointer(&b)))
	hr := HRESULT(r1)
	runtime.KeepAlive(bmpProps)
	runtime.KeepAlive(brushProps)
	runtime.KeepAlive(&b)
	if hr.Failed() {
		return nil, hr.Err("CreateBitmapBrush")
	}
	return b, nil
}

// ID2D1DeviceContext slot 83: DrawImage
func (dc *ID2D1DeviceContext) DrawImage(img *ID2D1Image, targetOffset *D2D1_POINT_2F, imgRect *D2D1_RECT_F, interp uint32, composite uint32) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 83), uintptr(unsafe.Pointer(dc)), uintptr(unsafe.Pointer(img)),
		uintptr(unsafe.Pointer(targetOffset)),
		uintptr(unsafe.Pointer(imgRect)),
		uintptr(interp),
		uintptr(composite))
	runtime.KeepAlive(targetOffset)
	runtime.KeepAlive(imgRect)
}

// ID2D1DeviceContext slot 85: DrawBitmap (v1.1 with D2D1_INTERPOLATION_MODE & optional perspective)
func (dc *ID2D1DeviceContext) DrawBitmap1(bmp *ID2D1Bitmap1, dst *D2D1_RECT_F, opacity float32, interp uint32, src *D2D1_RECT_F, perspective *D2D1_MATRIX_4X4_F) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 85), uintptr(unsafe.Pointer(dc)), uintptr(unsafe.Pointer(bmp)),
		uintptr(unsafe.Pointer(dst)),
		F32(opacity),
		uintptr(interp),
		uintptr(unsafe.Pointer(src)),
		uintptr(unsafe.Pointer(perspective)))
	runtime.KeepAlive(dst)
	runtime.KeepAlive(src)
	runtime.KeepAlive(perspective)
}

// ID2D1DeviceContext slot 86: PushLayer (D2D1_LAYER_PARAMETERS1, nil layer uses internal pool)
func (dc *ID2D1DeviceContext) PushLayer1(params *D2D1_LAYER_PARAMETERS1) {
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(dc), 86), uintptr(unsafe.Pointer(dc)), uintptr(unsafe.Pointer(params)), 0)
	runtime.KeepAlive(params)
}

// ID2D1Properties slot 9: SetValue (passing D2D1_PROPERTY_TYPE_UNKNOWN delegates type validation to D2D).
func (p *ID2D1Properties) SetValue(index uint32, data unsafe.Pointer, size uint32) HRESULT {
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(p), 9), uintptr(unsafe.Pointer(p)), uintptr(index),
		uintptr(D2D1_PROPERTY_TYPE_UNKNOWN),
		uintptr(data),
		uintptr(size))
	hr := HRESULT(r1)
	runtime.KeepAlive(data)
	return hr
}

func (p *ID2D1Properties) SetValueU32(index, v uint32) HRESULT {
	return p.SetValue(index, unsafe.Pointer(&v), 4)
}

func (p *ID2D1Properties) SetValueBool(index uint32, v bool) HRESULT {
	var b uint32
	if v {
		b = 1
	}
	return p.SetValue(index, unsafe.Pointer(&b), 4)
}

func (p *ID2D1Properties) SetValuePtr(index uint32, unk uintptr) HRESULT {
	return p.SetValue(index, unsafe.Pointer(&unk), uint32(unsafe.Sizeof(unk)))
}

// ID2D1Effect slot 14: SetInput
func (e *ID2D1Effect) SetInput(index uint32, input *ID2D1Image, invalidate bool) {
	var inv uintptr
	if invalidate {
		inv = 1
	}
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(e), 14), uintptr(unsafe.Pointer(e)), uintptr(index), uintptr(unsafe.Pointer(input)), inv)
}

// ID2D1Effect slot 18: GetOutput (caller must Release returned ID2D1Image)
func (e *ID2D1Effect) GetOutput() *ID2D1Image {
	var out *ID2D1Image
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(e), 18), uintptr(unsafe.Pointer(e)), uintptr(unsafe.Pointer(&out)))
	runtime.KeepAlive(&out)
	return out
}

// D2D1_RENDER_TARGET_TYPE (d2d1.h). A DC render target of the DEFAULT/HARDWARE type
// spins up its own D3D device on creation (~150-220 ms) and reads every frame back from
// the GPU into the DC; SOFTWARE creates in ~3 ms and draws light UI chrome faster.
const (
	D2D1_RENDER_TARGET_TYPE_DEFAULT  = 0
	D2D1_RENDER_TARGET_TYPE_SOFTWARE = 1
	D2D1_RENDER_TARGET_TYPE_HARDWARE = 2
)

type D2D1_RENDER_TARGET_PROPERTIES struct {
	Type        uint32
	PixelFormat D2D1_PIXEL_FORMAT
	DpiX        float32
	DpiY        float32
	Usage       uint32
	MinLevel    uint32
}

type ID2D1DCRenderTarget struct{ ID2D1DeviceContext }

// CreateDCRenderTarget creates a Direct2D render target bound to a GDI memory DC (slot 16).
func (f *ID2D1Factory1) CreateDCRenderTarget(props *D2D1_RENDER_TARGET_PROPERTIES) (*ID2D1DCRenderTarget, error) {
	var rt *ID2D1DCRenderTarget
	hr := CallHR(unsafe.Pointer(f), 16, uintptr(unsafe.Pointer(props)), uintptr(unsafe.Pointer(&rt)))
	if hr.Failed() {
		return nil, hr.Err("CreateDCRenderTarget")
	}
	return rt, nil
}

// BindDC binds the DC render target to hdc covering subRect (slot 57).
func (rt *ID2D1DCRenderTarget) BindDC(hdc uintptr, subRect *struct{ Left, Top, Right, Bottom int32 }) HRESULT {
	return CallHR(unsafe.Pointer(rt), 57, hdc, uintptr(unsafe.Pointer(subRect)))
}
