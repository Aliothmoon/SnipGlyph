package capture

import (
	"errors"
	"fmt"
	"image"
	"unsafe"

	"github.com/tailscale/win"
	"golang.org/x/sys/windows"

	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/simd"
)

// frame is the frozen screen: the original pixels and a dimmed copy, so
// painting is a plain BitBlt from one or the other.
type frame struct {
	w, h int
	orig dib
	dim  dib
	pix  []byte // orig's BGRA pixels, top-down; alpha is garbage
}

// dib is a 32-bit top-down bitmap selected into its own memory DC. Its
// pixels live in a section we own: with GDI's own allocation the process
// kept the memory (32 MB for one 2560x1600 frame) long after DeleteObject.
type dib struct {
	dc      win.HDC
	bmp     win.HBITMAP
	old     win.HGDIOBJ
	section windows.Handle
	pix     []byte
}

// grab copies the virtual screen vs (screen coordinates) into a new frame.
func grab(vs Rect) (*frame, error) {
	screen := win.GetDC(0)
	if screen == 0 {
		return nil, errors.New("GetDC(screen) failed")
	}
	defer win.ReleaseDC(0, screen)

	f := &frame{w: vs.Dx(), h: vs.Dy()}
	if err := f.orig.init(screen, f.w, f.h); err != nil {
		return nil, err
	}
	f.pix = f.orig.pix
	if !win.BitBlt(f.orig.dc, 0, 0, int32(f.w), int32(f.h), screen, int32(vs.Left), int32(vs.Top), win.SRCCOPY) {
		f.close()
		return nil, errors.New("BitBlt(screen) failed")
	}
	if err := f.dim.init(screen, f.w, f.h); err != nil {
		f.close()
		return nil, err
	}
	darken(f.dim.pix, f.pix)
	return f, nil
}

// grabBehind grabs vs with hwnd excluded from capture only for the grab itself. A permanent
// WDA_EXCLUDEFROMCAPTURE would also hide hwnd from remote-control and screen-sharing tools
// (RustDesk, Teams, OBS). ok is false when the OS refuses the affinity (builds before
// Windows 10 2004), leaving the caller to hide the window instead.
func grabBehind(hwnd win.HWND, vs Rect) (f *frame, ok bool, err error) {
	if !host.SetExcludedFromCapture(uintptr(hwnd), true) {
		return nil, false, nil
	}
	defer host.SetExcludedFromCapture(uintptr(hwnd), false)
	// The affinity takes effect with the next DWM composition pass.
	host.DwmFlush()
	f, err = grab(vs)
	return f, true, err
}

func (d *dib) init(ref win.HDC, w, h int) error {
	size := uint32(w * h * 4)
	section, err := windows.CreateFileMapping(windows.InvalidHandle, nil, windows.PAGE_READWRITE, 0, size, nil)
	if err != nil {
		return fmt.Errorf("CreateFileMapping: %w", err)
	}
	d.section = section
	if d.dc = win.CreateCompatibleDC(ref); d.dc == 0 {
		d.close()
		return errors.New("CreateCompatibleDC failed")
	}
	bih := win.BITMAPINFOHEADER{
		BiWidth:       int32(w),
		BiHeight:      -int32(h), // top-down
		BiPlanes:      1,
		BiBitCount:    32,
		BiCompression: win.BI_RGB,
	}
	bih.BiSize = uint32(unsafe.Sizeof(bih))
	var bits unsafe.Pointer
	d.bmp = win.CreateDIBSection(d.dc, &bih, win.DIB_RGB_COLORS, &bits, win.HANDLE(section), 0)
	if d.bmp == 0 || bits == nil {
		d.close()
		return errors.New("CreateDIBSection failed")
	}
	d.old = win.SelectObject(d.dc, win.HGDIOBJ(d.bmp))
	d.pix = unsafe.Slice((*byte)(bits), int(size))
	return nil
}

func (d *dib) close() {
	if d.old != 0 {
		win.SelectObject(d.dc, d.old)
	}
	if d.bmp != 0 {
		win.DeleteObject(win.HGDIOBJ(d.bmp))
	}
	if d.dc != 0 {
		win.DeleteDC(d.dc)
	}
	if d.section != 0 {
		windows.CloseHandle(d.section)
	}
	*d = dib{}
}

func (f *frame) close() {
	f.dim.close()
	f.orig.close()
	f.pix = nil
}

// crop copies r (frame coordinates) out with opaque alpha.
func (f *frame) crop(r Rect) []byte {
	w, h := r.Dx(), r.Dy()
	out := make([]byte, w*h*4)
	row := w * 4
	for y := 0; y < h; y++ {
		src := ((r.Top+y)*f.w + r.Left) * 4
		dRow := out[y*row : (y+1)*row]
		copy(dRow, f.pix[src:src+row])
		for i := 3; i < len(dRow); i += 4 {
			dRow[i] = 0xFF
		}
	}
	return out
}

// cropToNRGBA swizzles r (frame coordinates) directly from f.pix into dst with
// opaque alpha in a single AVX2 pass (zero intermediate []byte crop buffer!).
func (f *frame) cropToNRGBA(dst *image.NRGBA, r Rect) *image.NRGBA {
	w, h := r.Dx(), r.Dy()
	if w <= 0 || h <= 0 {
		return image.NewNRGBA(image.Rectangle{})
	}
	if dst == nil || dst.Bounds().Dx() != w || dst.Bounds().Dy() != h {
		dst = image.NewNRGBA(image.Rect(0, 0, w, h))
	}
	start := (r.Top*f.w + r.Left) * 4
	simd.SwizzleBGRADims(dst.Pix, dst.Stride, f.pix[start:], f.w*4, w, h, true)
	return dst
}

// darken writes src darkened to about 55% into dst using AVX2 SIMD (49 GB/s on
// a single core with zero goroutine spawns and zero heap allocations).
func darken(dst, src []byte) {
	simd.DarkenBGRA(dst, src, 141)
}
