//go:build windows

package gfx

import (
	"testing"
	"unsafe"

	"SnipGlyph/internal/gfx/com"
)

func TestDeviceLazyAndSuspendLifecycle(t *testing.T) {
	dev, err := NewDeviceLazy(false)
	if err != nil {
		t.Fatalf("NewDeviceLazy: %v", err)
	}
	defer dev.Close()

	if dev.GPUActive() {
		t.Fatalf("expected GPUActive() == false right after NewDeviceLazy")
	}
	if ep := dev.Epoch(); ep != 0 {
		t.Fatalf("expected initial Epoch() == 0, got %d", ep)
	}

	// CPU-side DirectWrite measurement must work with zero GPU device initialized.
	w, h := dev.MeasureText("SnipGlyph 中文测试 123", TextStyle{Size: 14}, 400, 60)
	if w <= 0 || h <= 0 {
		t.Fatalf("MeasureText before GPU init returned (%v, %v)", w, h)
	}
	if dev.GPUActive() {
		t.Fatalf("MeasureText must not wake GPU device")
	}

	// Lazily initialize GPU layer.
	if err := dev.EnsureGPU(); err != nil {
		t.Fatalf("EnsureGPU #1: %v", err)
	}
	if !dev.GPUActive() {
		t.Fatalf("expected GPUActive() == true after EnsureGPU")
	}
	ep1 := dev.Epoch()
	if ep1 == 0 {
		t.Fatalf("expected non-zero Epoch after EnsureGPU")
	}

	// Allocate a real D2D1 DeviceContext + Bitmap1 owned by an external cache.
	dc, err := dev.D2DDev.CreateDeviceContext(com.D2D1_DEVICE_CONTEXT_OPTIONS_NONE)
	if err != nil {
		t.Fatalf("CreateDeviceContext #1: %v", err)
	}
	pix := make([]byte, 64*64*4)
	props := com.D2D1_BITMAP_PROPERTIES1{
		PixelFormat: com.D2D1_PIXEL_FORMAT{
			Format:    com.DXGI_FORMAT_B8G8R8A8_UNORM,
			AlphaMode: com.D2D1_ALPHA_MODE_PREMULTIPLIED,
		},
		DpiX: 96,
		DpiY: 96,
	}
	bmp, err := dc.CreateBitmap1(com.D2D1_SIZE_U{Width: 64, Height: 64}, unsafe.Pointer(&pix[0]), 64*4, &props)
	if err != nil {
		com.Release(&dc)
		t.Fatalf("CreateBitmap1 #1: %v", err)
	}

	cb1Calls := 0
	unsub1 := dev.OnGPUSuspend(func() {
		cb1Calls++
		com.Release(&bmp)
		com.Release(&dc)
	})
	defer unsub1()

	cb2Calls := 0
	unsub2 := dev.OnGPUSuspend(func() {
		cb2Calls++
	})
	unsub2() // unsubscribed before suspend -> must never fire

	// Suspend GPU: hook must run, GPUActive -> false, Epoch increments, DWrite still works.
	dev.SuspendGPU()
	if cb1Calls != 1 {
		t.Fatalf("expected cb1Calls == 1 after SuspendGPU, got %d", cb1Calls)
	}
	if cb2Calls != 0 {
		t.Fatalf("unsubscribed callback fired %d times", cb2Calls)
	}
	if bmp != nil || dc != nil {
		t.Fatalf("expected suspend hook to release external D2D resources")
	}
	if dev.GPUActive() {
		t.Fatalf("expected GPUActive() == false after SuspendGPU")
	}
	ep2 := dev.Epoch()
	if ep2 <= ep1 {
		t.Fatalf("expected Epoch to advance on SuspendGPU: ep1=%d ep2=%d", ep1, ep2)
	}

	// Idempotent second SuspendGPU must be a no-op.
	dev.SuspendGPU()
	if cb1Calls != 1 || dev.Epoch() != ep2 {
		t.Fatalf("redundant SuspendGPU should be no-op: cb1Calls=%d ep=%d", cb1Calls, dev.Epoch())
	}

	// CPU-side DWrite layout must remain functional while GPU is suspended.
	w2, h2 := dev.MeasureText("Suspended GPU layout test", TextStyle{Size: 13}, 300, 40)
	if w2 <= 0 || h2 <= 0 {
		t.Fatalf("MeasureText while suspended returned (%v, %v)", w2, h2)
	}

	// Recreate GPU layer and verify D2D1 bitmap creation works again.
	if err := dev.EnsureGPU(); err != nil {
		t.Fatalf("EnsureGPU #2: %v", err)
	}
	if !dev.GPUActive() {
		t.Fatalf("expected GPUActive() == true after EnsureGPU #2")
	}
	ep3 := dev.Epoch()
	if ep3 <= ep2 {
		t.Fatalf("expected Epoch to advance on EnsureGPU #2: ep2=%d ep3=%d", ep2, ep3)
	}
	dc, err = dev.D2DDev.CreateDeviceContext(com.D2D1_DEVICE_CONTEXT_OPTIONS_NONE)
	if err != nil {
		t.Fatalf("CreateDeviceContext #2: %v", err)
	}
	bmp, err = dc.CreateBitmap1(com.D2D1_SIZE_U{Width: 64, Height: 64}, unsafe.Pointer(&pix[0]), 64*4, &props)
	if err != nil {
		com.Release(&dc)
		t.Fatalf("CreateBitmap1 #2: %v", err)
	}

	// Simulated DXGI TDR Reset must also invoke OnGPUSuspend before tearing down GPU.
	if err := dev.Reset(); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if cb1Calls != 2 {
		t.Fatalf("expected cb1Calls == 2 after Reset, got %d", cb1Calls)
	}
	if !dev.GPUActive() || dev.Epoch() <= ep3 {
		t.Fatalf("expected active GPU with higher epoch after Reset: active=%v ep=%d prev=%d", dev.GPUActive(), dev.Epoch(), ep3)
	}
}

func TestSurfaceDetachedGuards(t *testing.T) {
	dev, err := NewDeviceLazy(true)
	if err != nil {
		t.Fatalf("NewDeviceLazy: %v", err)
	}
	defer dev.Close()

	surf := NewSurfaceLazy(dev, 0, 128, 128, 96)
	if surf.Attached() {
		t.Fatalf("expected lazy surface not attached")
	}
	pix := make([]byte, 16*16*4)
	if bmp, err := surf.NewBitmapFromNRGBA(16, 16, pix); err == nil || bmp != nil {
		t.Fatalf("expected error uploading to detached surface, got bmp=%v err=%v", bmp, err)
	}
	var dst *com.ID2D1Bitmap1
	if err := surf.UpdateBitmapFromNRGBA(&dst, 16, 16, 16*4, pix); err == nil {
		t.Fatalf("expected error updating NRGBA on detached surface")
	}
	if err := surf.UpdateBitmapFromPremulBGRA(&dst, 16, 16, 16*4, pix); err == nil {
		t.Fatalf("expected error updating PremulBGRA on detached surface")
	}
	surf.Detach()
}
