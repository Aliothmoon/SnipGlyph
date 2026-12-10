//go:build windows

package com

import (
	"math"
	"syscall"
	"testing"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestDirectXDirect2DDirectWriteCOM(t *testing.T) {
	d3dDev, d3dCtx, isWarp, err := CreateD3D11Device(false)
	if err != nil {
		t.Fatalf("CreateD3D11Device: %v", err)
	}
	defer Release(&d3dDev)
	defer Release(&d3dCtx)
	t.Logf("D3D11 created (warp=%v)", isWarp)

	dxgiDev, err := d3dDev.QueryDXGIDevice()
	if err != nil {
		t.Fatalf("QueryDXGIDevice: %v", err)
	}
	defer Release(&dxgiDev)

	dxgiFactory, err := CreateDXGIFactory2()
	if err != nil {
		t.Fatalf("CreateDXGIFactory2: %v", err)
	}
	defer Release(&dxgiFactory)

	dcompDev, err := DCompositionCreateDevice(dxgiDev)
	if err != nil {
		t.Fatalf("DCompositionCreateDevice: %v", err)
	}
	defer Release(&dcompDev)

	vis, err := dcompDev.CreateVisual()
	if err != nil {
		t.Fatalf("CreateVisual: %v", err)
	}
	defer Release(&vis)

	d2dFactory, err := D2D1CreateFactory1(D2D1_FACTORY_TYPE_SINGLE_THREADED)
	if err != nil {
		t.Fatalf("D2D1CreateFactory1: %v", err)
	}
	defer Release(&d2dFactory)

	d2dDev, err := d2dFactory.CreateDevice(dxgiDev)
	if err != nil {
		t.Fatalf("CreateDevice: %v", err)
	}
	defer Release(&d2dDev)

	dc, err := d2dDev.CreateDeviceContext(D2D1_DEVICE_CONTEXT_OPTIONS_NONE)
	if err != nil {
		t.Fatalf("CreateDeviceContext: %v", err)
	}
	defer Release(&dc)

	// Verify offscreen bitmap target + float ABI (SetDpi, SetOpacity, GetColor struct return, DrawRoundedRectangle).
	props := D2D1_BITMAP_PROPERTIES1{
		PixelFormat: D2D1_PIXEL_FORMAT{
			Format:    DXGI_FORMAT_B8G8R8A8_UNORM,
			AlphaMode: D2D1_ALPHA_MODE_PREMULTIPLIED,
		},
		DpiX:          96,
		DpiY:          96,
		BitmapOptions: D2D1_BITMAP_OPTIONS_TARGET,
	}
	target, err := dc.CreateBitmap1(D2D1_SIZE_U{Width: 256, Height: 128}, nil, 0, &props)
	if err != nil {
		t.Fatalf("CreateBitmap1: %v", err)
	}
	defer Release(&target)

	if sz := target.GetPixelSize(); sz.Width != 256 || sz.Height != 128 {
		t.Fatalf("GetPixelSize() = %+v, want 256x128", sz)
	}

	dc.SetTarget(target)
	dc.SetDpi(144, 144)
	dc.SetTextAntialiasMode(D2D1_TEXT_ANTIALIAS_MODE_GRAYSCALE)

	wantColor := D2D1_COLOR_F{R: 0.25, G: 0.5, B: 0.75, A: 0.9}
	brush, err := dc.CreateSolidColorBrush(wantColor)
	if err != nil {
		t.Fatalf("CreateSolidColorBrush: %v", err)
	}
	defer Release(&brush)
	brush.SetOpacity(0.85)
	gotColor := brush.GetColor()
	if math.Abs(float64(gotColor.R-wantColor.R)) > 1e-4 || math.Abs(float64(gotColor.A-wantColor.A)) > 1e-4 {
		t.Fatalf("GetColor() = %+v, want %+v", gotColor, wantColor)
	}

	// Verify DirectWrite float arguments + float return + HitTest + Typography.
	dwFactory, err := DWriteCreateFactory(DWRITE_FACTORY_TYPE_SHARED)
	if err != nil {
		t.Fatalf("DWriteCreateFactory: %v", err)
	}
	defer Release(&dwFactory)

	rp, err := dwFactory.CreateRenderingParams()
	if err != nil {
		t.Fatalf("CreateRenderingParams: %v", err)
	}
	defer Release(&rp)
	gamma := rp.GetGamma()
	if gamma < 1.0 || gamma > 3.0 {
		t.Fatalf("unexpected default gamma %v", gamma)
	}
	customRP, err := dwFactory.CreateCustomRenderingParams(gamma, 0.5, 0.0, DWRITE_PIXEL_GEOMETRY_FLAT, DWRITE_RENDERING_MODE_NATURAL_SYMMETRIC)
	if err != nil {
		t.Fatalf("CreateCustomRenderingParams: %v", err)
	}
	defer Release(&customRP)
	dc.SetTextRenderingParams(customRP)

	tf, err := dwFactory.CreateTextFormat("Segoe UI", DWRITE_FONT_WEIGHT_REGULAR, DWRITE_FONT_STYLE_NORMAL, DWRITE_FONT_STRETCH_NORMAL, 13.0, "zh-CN")
	if err != nil {
		t.Fatalf("CreateTextFormat: %v", err)
	}
	defer Release(&tf)

	u16 := utf16.Encode([]rune("Hello SnipGlyph 剪贴板 12345"))
	tl, err := dwFactory.CreateTextLayoutUTF16(u16, tf, 220, 100)
	if err != nil {
		t.Fatalf("CreateTextLayoutUTF16: %v", err)
	}
	defer Release(&tl)

	typo, err := dwFactory.CreateTypography()
	if err != nil {
		t.Fatalf("CreateTypography: %v", err)
	}
	defer Release(&typo)
	if hr := typo.AddFontFeature(DWRITE_FONT_FEATURE_TAG_TABULAR_FIGURES, 1); hr.Failed() {
		t.Fatalf("AddFontFeature: %v", hr)
	}
	if hr := tl.SetTypography(typo, 0, uint32(len(u16))); hr.Failed() {
		t.Fatalf("SetTypography: %v", hr)
	}

	m, err := tl.GetMetrics()
	if err != nil {
		t.Fatalf("GetMetrics: %v", err)
	}
	if m.Width <= 20 || m.Height <= 10 || m.LineCount == 0 {
		t.Fatalf("unexpected text metrics: %+v", m)
	}

	x, y, hm, err := tl.HitTestTextPosition(6, false)
	if err != nil || x <= 10 || hm.Height <= 8 {
		t.Fatalf("HitTestTextPosition(6) = (%v, %v, %+v, %v)", x, y, hm, err)
	}
	ranges, err := tl.HitTestTextRange(0, 5, 0, 0)
	if err != nil || len(ranges) == 0 || ranges[0].Width <= 10 {
		t.Fatalf("HitTestTextRange = (%+v, %v)", ranges, err)
	}

	// Render a rounded card + vector path + DirectWrite text into the target!
	pathGeo, err := d2dFactory.CreatePathGeometry()
	if err != nil {
		t.Fatalf("CreatePathGeometry: %v", err)
	}
	defer Release(&pathGeo)
	sink, err := pathGeo.Open()
	if err != nil {
		t.Fatalf("PathGeometry.Open: %v", err)
	}
	sink.BeginFigure(D2D1_POINT_2F{X: 10, Y: 10}, D2D1_FIGURE_BEGIN_HOLLOW)
	sink.AddLine(D2D1_POINT_2F{X: 30, Y: 25})
	sink.EndFigure(D2D1_FIGURE_END_OPEN)
	if hr := sink.Close(); hr.Failed() {
		t.Fatalf("Sink.Close: %v", hr)
	}
	Release(&sink)

	dc.BeginDraw()
	clear := D2D1_COLOR_F{}
	dc.Clear(&clear)
	rr := D2D1_ROUNDED_RECT{Rect: D2D1_RECT_F{Left: 8, Top: 8, Right: 200, Bottom: 90}, RadiusX: 8, RadiusY: 8}
	dc.FillRoundedRectangle(&rr, brush)
	dc.DrawRoundedRectangle(&rr, brush, 1.0, nil)
	dc.DrawGeometry(&pathGeo.ID2D1Geometry, brush, 1.5, nil)
	dc.DrawTextLayout(D2D1_POINT_2F{X: 16, Y: 16}, tl, brush, D2D1_DRAW_TEXT_OPTIONS_ENABLE_COLOR_FONT)
	if hr := dc.EndDraw(); hr.Failed() {
		t.Fatalf("EndDraw: %v", hr)
	}
	dc.SetTarget(nil)
	t.Logf("Rendered OK! text=%.1fx%.1f lines=%d gamma=%.2f compClock=%v", m.Width, m.Height, m.LineCount, gamma, HasCompositorClock())
}

func TestD2D1ViewerCapabilities(t *testing.T) {
	for _, preferWARP := range []bool{false, true} {
		name := "auto"
		if preferWARP {
			name = "warp"
		}
		t.Run(name, func(t *testing.T) {
			testD2D1ViewerCapabilities(t, preferWARP)
		})
	}
}

func testD2D1ViewerCapabilities(t *testing.T, preferWARP bool) {
	d3d, d3dCtx, isWarp, err := CreateD3D11Device(preferWARP)
	if err != nil {
		t.Skipf("no D3D11 device (preferWARP=%v): %v", preferWARP, err)
	}
	defer Release(&d3dCtx)
	defer Release(&d3d)

	dxgi, err := d3d.QueryDXGIDevice()
	if err != nil {
		t.Fatalf("QueryDXGIDevice: %v", err)
	}
	defer Release(&dxgi)

	factory, err := D2D1CreateFactory1(D2D1_FACTORY_TYPE_SINGLE_THREADED)
	if err != nil {
		t.Fatalf("CreateD2D1Factory1: %v", err)
	}
	defer Release(&factory)

	dev, err := factory.CreateDevice(dxgi)
	if err != nil {
		t.Fatalf("CreateDevice: %v", err)
	}
	defer Release(&dev)

	dc, err := dev.CreateDeviceContext(D2D1_DEVICE_CONTEXT_OPTIONS_NONE)
	if err != nil {
		t.Fatalf("CreateDeviceContext: %v", err)
	}
	defer Release(&dc)

	maxSz := dc.GetMaximumBitmapSize()
	// Hardware D3D11 GPUs report 8192/16384; WARP software renderers legitimately report up to 8388608 (2^23).
	if maxSz < 2048 || maxSz > (1<<24) {
		t.Fatalf("unexpected GetMaximumBitmapSize = %d (isWarp=%v)", maxSz, isWarp)
	}

	px := []byte{
		255, 255, 255, 255, 200, 200, 200, 255,
		200, 200, 200, 255, 255, 255, 255, 255,
	}
	props := D2D1_BITMAP_PROPERTIES1{
		PixelFormat: D2D1_PIXEL_FORMAT{Format: DXGI_FORMAT_B8G8R8A8_UNORM, AlphaMode: D2D1_ALPHA_MODE_PREMULTIPLIED},
		DpiX:        96,
		DpiY:        96,
	}
	bmp, err := dc.CreateBitmap1(D2D1_SIZE_U{Width: 2, Height: 2}, unsafe.Pointer(&px[0]), 8, &props)
	if err != nil {
		t.Fatalf("CreateBitmap1: %v", err)
	}
	defer Release(&bmp)

	bbProps := D2D1_BITMAP_BRUSH_PROPERTIES1{
		ExtendModeX:       D2D1_EXTEND_MODE_WRAP,
		ExtendModeY:       D2D1_EXTEND_MODE_WRAP,
		InterpolationMode: D2D1_INTERPOLATION_MODE_NEAREST_NEIGHBOR,
	}
	bProps := D2D1_BRUSH_PROPERTIES{Opacity: 1, Transform: MatrixIdentity()}
	brush, err := dc.CreateBitmapBrush(bmp, &bbProps, &bProps)
	if err != nil {
		t.Fatalf("CreateBitmapBrush: %v", err)
	}
	defer Release(&brush)

	cc, err := dc.CreateColorContext(D2D1_COLOR_SPACE_SRGB, nil)
	if err != nil {
		t.Fatalf("CreateColorContext(SRGB): %v", err)
	}
	defer Release(&cc)

	cmm, err := dc.CreateEffect(&CLSID_D2D1ColorManagement)
	if err != nil {
		t.Fatalf("CreateEffect(ColorManagement): %v", err)
	}
	defer Release(&cmm)
	cmm.SetInput(0, &bmp.ID2D1Image, true)
	if hr := cmm.SetValuePtr(D2D1_COLORMANAGEMENT_PROP_SOURCE_COLOR_CONTEXT, uintptr(unsafe.Pointer(cc))); hr.Failed() {
		t.Fatalf("ColorManagement SetSourceContext: %v", hr)
	}
	if hr := cmm.SetValuePtr(D2D1_COLORMANAGEMENT_PROP_DESTINATION_COLOR_CONTEXT, uintptr(unsafe.Pointer(cc))); hr.Failed() {
		t.Fatalf("ColorManagement SetDestContext: %v", hr)
	}
	if hr := cmm.SetValueU32(D2D1_COLORMANAGEMENT_PROP_QUALITY, D2D1_COLORMANAGEMENT_QUALITY_BEST); hr.Failed() {
		t.Fatalf("ColorManagement SetQuality: %v", hr)
	}
	cmmOut := cmm.GetOutput()
	if cmmOut == nil {
		t.Fatalf("ColorManagement GetOutput nil")
	}
	defer Release(&cmmOut)

	cmEff, err := dc.CreateEffect(&CLSID_D2D1ColorMatrix)
	if err != nil {
		t.Fatalf("CreateEffect(ColorMatrix): %v", err)
	}
	defer Release(&cmEff)
	cmEff.SetInput(0, &bmp.ID2D1Image, true)
	mat := D2D1_MATRIX_5X4_F{M: [5][4]float32{
		{1, 0, 0, 0},
		{0, 1, 0, 0},
		{0, 0, 1, 0},
		{0, 0, 0, 1},
		{0, 0, 0, 0},
	}}
	if hr := cmEff.SetValue(D2D1_COLORMATRIX_PROP_COLOR_MATRIX, unsafe.Pointer(&mat), uint32(unsafe.Sizeof(mat))); hr.Failed() {
		t.Fatalf("ColorMatrix SetValue: %v", hr)
	}
	outImg := cmEff.GetOutput()
	if outImg == nil {
		t.Fatalf("ColorMatrix GetOutput returned nil")
	}
	defer Release(&outImg)

	tProps := props
	tProps.BitmapOptions = D2D1_BITMAP_OPTIONS_TARGET
	target, err := dc.CreateBitmap1(D2D1_SIZE_U{Width: 16, Height: 16}, nil, 0, &tProps)
	if err != nil {
		t.Fatalf("CreateBitmap1(target): %v", err)
	}
	defer Release(&target)
	dc.SetTarget(target)
	dc.BeginDraw()
	dst := D2D1_RECT_F{Left: 0, Top: 0, Right: 16, Bottom: 16}
	dc.FillRectangleBrush(&dst, &brush.ID2D1Brush)
	dc.DrawBitmap1(bmp, &dst, 1.0, D2D1_INTERPOLATION_MODE_HIGH_QUALITY_CUBIC, nil, nil)
	dc.DrawImage(outImg, nil, nil, D2D1_INTERPOLATION_MODE_MULTI_SAMPLE_LINEAR, D2D1_COMPOSITE_MODE_SOURCE_OVER)
	if hr := dc.EndDraw(); hr.Failed() {
		t.Fatalf("EndDraw: %v", hr)
	}
	t.Logf("D2D1 Viewer Capabilities verified: isWarp=%v MaxBitmapSize=%d", isWarp, maxSz)
}

//go:noinline
func growGoroutineStack(depth int) byte {
	var buf [1024]byte
	buf[0] = byte(depth)
	if depth <= 0 {
		return buf[0]
	}
	return buf[0] ^ growGoroutineStack(depth-1)
}

var stackGrowthSink byte

//go:noinline
//go:nocheckptr
func testRawPtr(p uintptr) unsafe.Pointer {
	return unsafe.Add(unsafe.Pointer(nil), p)
}

func TestCallSurvivesCallbackStackGrowth(t *testing.T) {
	// Slot 0 (QueryInterface-like): grows goroutine stack by 64 KiB, verifies input GUID, writes out ptr.
	// Slot 1 (CallHR / Call / CallFloat): grows goroutine stack by 64 KiB, verifies inVal, writes out1 & out2.
	wantGUID := GUID{Data1: 0xAABBCCDD, Data2: 0x1122, Data3: 0x3344, Data4: [8]byte{1, 2, 3, 4, 5, 6, 7, 8}}
	qiCB := syscall.NewCallback(func(this, iidPtr, outPtr uintptr) uintptr {
		stackGrowthSink ^= growGoroutineStack(64)
		got := *(*GUID)(testRawPtr(iidPtr))
		if got != wantGUID {
			return uintptr(0x80004002) // E_NOINTERFACE
		}
		*(*uintptr)(testRawPtr(outPtr)) = this
		return 0 // S_OK
	})
	opCB := syscall.NewCallback(func(this, inPtr, out1Ptr, out2Ptr uintptr) uintptr {
		stackGrowthSink ^= growGoroutineStack(64)
		inVal := *(*uint64)(testRawPtr(inPtr))
		if inVal != 0x1122334455667788 {
			return uintptr(0x8000FFFF) // E_UNEXPECTED
		}
		*(*uintptr)(testRawPtr(out1Ptr)) = 0xCAFEBABE12345678
		*(*uint64)(testRawPtr(out2Ptr)) = 0xDEADBEEF87654321
		return 0 // S_OK
	})
	vtbl := [2]uintptr{qiCB, opCB}
	obj := IUnknown{vtbl: &vtbl[0]}
	objPtr := unsafe.Pointer(&obj)

	// Each sub-case runs on a brand-new goroutine (2 KiB initial stack) so growGoroutineStack(64)
	// guarantees runtime.morestack relocates the goroutine stack mid-call.
	runFresh := func(name string, fn func() error) {
		t.Helper()
		errCh := make(chan error, 1)
		go func() { errCh <- fn() }()
		if err := <-errCh; err != nil {
			t.Fatalf("%s failed under callback stack growth: %v", name, err)
		}
	}

	runFresh("CallHR", func() error {
		inVal := uint64(0x1122334455667788)
		var out1 uintptr
		var out2 uint64
		hr := CallHR(objPtr, 1,
			uintptr(unsafe.Pointer(&inVal)),
			uintptr(unsafe.Pointer(&out1)),
			uintptr(unsafe.Pointer(&out2)),
		)
		if hr != S_OK {
			return hr.Err("CallHR")
		}
		if out1 != 0xCAFEBABE12345678 || out2 != 0xDEADBEEF87654321 {
			return HRESULT(-1).Err("CallHR stack-relocated out-params lost")
		}
		return nil
	})

	runFresh("Call", func() error {
		inVal := uint64(0x1122334455667788)
		var out1 uintptr
		var out2 uint64
		r1 := Call(objPtr, 1,
			uintptr(unsafe.Pointer(&inVal)),
			uintptr(unsafe.Pointer(&out1)),
			uintptr(unsafe.Pointer(&out2)),
		)
		if r1 != 0 || out1 != 0xCAFEBABE12345678 || out2 != 0xDEADBEEF87654321 {
			return HRESULT(-1).Err("Call stack-relocated out-params lost")
		}
		return nil
	})

	runFresh("CallFloat", func() error {
		inVal := uint64(0x1122334455667788)
		var out1 uintptr
		var out2 uint64
		r1, _ := CallFloat(objPtr, 1,
			uintptr(unsafe.Pointer(&inVal)),
			uintptr(unsafe.Pointer(&out1)),
			uintptr(unsafe.Pointer(&out2)),
		)
		if r1 != 0 || out1 != 0xCAFEBABE12345678 || out2 != 0xDEADBEEF87654321 {
			return HRESULT(-1).Err("CallFloat stack-relocated out-params lost")
		}
		return nil
	})

	runFresh("IUnknown.QueryInterface", func() error {
		iid := wantGUID
		var out uintptr
		hr := obj.QueryInterface(&iid, unsafe.Pointer(&out))
		if hr != S_OK || out != uintptr(objPtr) {
			return hr.Err("QueryInterface stack-relocated out-param lost")
		}
		return nil
	})
}

// The no-callback fast paths hand the callee pointers into the caller's stack. A stack
// growth in their own prologue, after the caller converted those pointers, would leave the
// callee writing to the freed old stack; they are //go:nosplit so it cannot happen. The
// callee here is native code that never calls back: FileTimeToSystemTime(this, out).
func TestNoCallbackPathKeepsStackOutParamsAcrossStackGrowth(t *testing.T) {
	fn := windows.NewLazySystemDLL("kernel32.dll").NewProc("FileTimeToSystemTime").Addr()
	vtbl := [1]uintptr{fn}
	obj := unsafe.Pointer(&struct {
		vtbl *uintptr
		ft   uint64 // unused: the vtbl pointer itself is read as the FILETIME
	}{vtbl: &vtbl[0]})
	calls := map[string]func(unsafe.Pointer) ([8]uint16, uintptr){
		"callNoCallback":      noCallbackProbe,
		"callNoCallbackHR":    noCallbackHRProbe,
		"callNoCallbackFloat": noCallbackFloatProbe,
	}
	for name, call := range calls {
		lost := 0
		// Each depth starts a fresh goroutine, so the stack's growth points fall at a
		// different place in the call each time, including inside the fast path's prologue.
		for depth := range 1500 {
			ch := make(chan bool)
			go func() {
				st, ok := probeAtDepth(depth, obj, call)
				ch <- ok != 0 && st[0] == 0 // the call succeeded but the year never arrived
			}()
			if <-ch {
				lost++
			}
		}
		if lost > 0 {
			t.Errorf("%s lost its out-param at %d of 1500 stack depths", name, lost)
		}
	}
}

//go:noinline
func probeAtDepth(d int, obj unsafe.Pointer, call func(unsafe.Pointer) ([8]uint16, uintptr)) ([8]uint16, uintptr) {
	if d == 0 {
		return call(obj)
	}
	return probeAtDepth(d-1, obj, call)
}

//go:noinline
func noCallbackProbe(obj unsafe.Pointer) ([8]uint16, uintptr) {
	var st [8]uint16
	r := callNoCallback(obj, 0, uintptr(unsafe.Pointer(&st)))
	return st, r
}

//go:noinline
func noCallbackHRProbe(obj unsafe.Pointer) ([8]uint16, uintptr) {
	var st [8]uint16
	hr := callNoCallbackHR(obj, 0, uintptr(unsafe.Pointer(&st)))
	return st, uintptr(hr)
}

//go:noinline
func noCallbackFloatProbe(obj unsafe.Pointer) ([8]uint16, uintptr) {
	var st [8]uint16
	r, _ := callNoCallbackFloat(obj, 0, uintptr(unsafe.Pointer(&st)))
	return st, r
}
