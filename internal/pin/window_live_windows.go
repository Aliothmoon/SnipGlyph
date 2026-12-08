//go:build windows

package pin

import (
	"fmt"
	"image"
	"syscall"
	"unsafe"

	"github.com/tailscale/win"
	"golang.org/x/sys/windows"

	"SnipGlyph/internal/capture"
)

var (
	dwmapi                         = windows.NewLazySystemDLL("dwmapi.dll")
	procDwmRegisterThumbnail       = dwmapi.NewProc("DwmRegisterThumbnail")
	procDwmUnregisterThumbnail     = dwmapi.NewProc("DwmUnregisterThumbnail")
	procDwmUpdateThumbnailProps    = dwmapi.NewProc("DwmUpdateThumbnailProperties")
	procDwmQueryThumbnailSrcSize   = dwmapi.NewProc("DwmQueryThumbnailSourceSize")

	pinUser32            = windows.NewLazySystemDLL("user32.dll")
	procPrintWindow      = pinUser32.NewProc("PrintWindow")
	procIsWindow         = pinUser32.NewProc("IsWindow")
	procGetWindowTextW   = pinUser32.NewProc("GetWindowTextW")
	procGetWindowLongPtr = pinUser32.NewProc("GetWindowLongPtrW")
	procSetWindowLongPtr = pinUser32.NewProc("SetWindowLongPtrW")
	procSetLayeredAttr   = pinUser32.NewProc("SetLayeredWindowAttributes")
)

const (
	dwmTnpRectDestination       = 0x00000001
	dwmTnpRectSource            = 0x00000002
	dwmTnpOpacity               = 0x00000004
	dwmTnpVisible               = 0x00000008
	dwmTnpSourceClientAreaOnly  = 0x00000010
	pwRenderFullContent         = 0x00000002
)

type dwmThumbnailProperties struct {
	dwFlags               uint32
	rcDestination         win.RECT
	rcSource              win.RECT
	opacity               byte
	fVisible              int32
	fSourceClientAreaOnly int32
}

// liveWindowMirror maintains a zero-copy GPU DWM thumbnail mirroring a cropped sub-region
// of a source HWND onto a PinWindow even when the source window is occluded or moved.
type liveWindowMirror struct {
	srcHWND    win.HWND
	srcTitle   string
	srcRect    win.RECT // source-local crop region in physical pixels
	fullWindow bool     // when true, omit dwmTnpRectSource so full window auto-tracks resize
	thumb      uintptr
	hiddenSrc  bool
}

func newLiveWindowMirror(dstHWND, srcHWND win.HWND, screenCrop capture.Rect, hideSrc bool) (*liveWindowMirror, error) {
	if srcHWND == 0 || !isWindowAlive(srcHWND) {
		return nil, fmt.Errorf("invalid source window")
	}
	var wr win.RECT
	if win.DwmGetWindowAttribute(srcHWND, win.DWMWA_EXTENDED_FRAME_BOUNDS, unsafe.Pointer(&wr), uint32(unsafe.Sizeof(wr))) != 0 {
		win.GetWindowRect(srcHWND, &wr)
	}
	// Clamp crop into source window bounds and convert to window-local coordinates.
	srcW := max(1, int(wr.Right-wr.Left))
	srcH := max(1, int(wr.Bottom-wr.Top))
	fullWin := screenCrop.Empty()
	relL, relT, relR, relB := 0, 0, srcW, srcH
	if !fullWin {
		relL = max(0, screenCrop.Left-int(wr.Left))
		relT = max(0, screenCrop.Top-int(wr.Top))
		relR = min(srcW, screenCrop.Right-int(wr.Left))
		relB = min(srcH, screenCrop.Bottom-int(wr.Top))
		if relR <= relL || relB <= relT {
			relL, relT, relR, relB = 0, 0, srcW, srcH
			fullWin = true
		}
	}

	m := &liveWindowMirror{
		srcHWND:    srcHWND,
		srcTitle:   windowTitle(srcHWND),
		srcRect:    win.RECT{Left: int32(relL), Top: int32(relT), Right: int32(relR), Bottom: int32(relB)},
		fullWindow: fullWin,
	}
	if hideSrc {
		win.ShowWindow(srcHWND, win.SW_HIDE)
		m.hiddenSrc = true
	}

	var th uintptr
	hr, _, _ := procDwmRegisterThumbnail.Call(uintptr(dstHWND), uintptr(srcHWND), uintptr(unsafe.Pointer(&th)))
	if int32(hr) >= 0 && th != 0 {
		m.thumb = th
	}
	return m, nil
}

func (m *liveWindowMirror) update(dstW, dstH, insetPx int, opacity byte, visible bool) {
	if m == nil || m.thumb == 0 {
		return
	}
	vis := int32(0)
	if visible {
		vis = 1
	}
	in := int32(max(0, insetPx))
	r := max(in+1, int32(dstW)-in)
	b := max(in+1, int32(dstH)-in)
	flags := uint32(dwmTnpRectDestination | dwmTnpOpacity | dwmTnpVisible)
	if !m.fullWindow {
		flags |= dwmTnpRectSource
	}
	props := dwmThumbnailProperties{
		dwFlags:       flags,
		rcDestination: win.RECT{Left: in, Top: in, Right: r, Bottom: b},
		rcSource:      m.srcRect,
		opacity:       opacity,
		fVisible:      vis,
	}
	procDwmUpdateThumbnailProps.Call(m.thumb, uintptr(unsafe.Pointer(&props)))
}

func (m *liveWindowMirror) state() (alive, minimized bool) {
	if m == nil || m.srcHWND == 0 {
		return false, false
	}
	if !isWindowAlive(m.srcHWND) {
		return false, false
	}
	return true, win.IsIconic(m.srcHWND)
}

// snapshot captures the current live region of srcHWND (for P freeze-to-Image-Pin or rotated fallback).
// Modern Win10/11 DirectComposition/WinUI/UWP windows often return blank black pixels from PrintWindow;
// when that happens, snapshot seamlessly falls back to capturing the live DWM thumbnail directly from screen.
func (m *liveWindowMirror) snapshot(dstScreen image.Rectangle, insetPx int) *image.NRGBA {
	if m == nil {
		return nil
	}
	alive := isWindowAlive(m.srcHWND)
	minimized := alive && win.IsIconic(m.srcHWND)

	if alive && !minimized && !m.hiddenSrc {
		var wr, ext win.RECT
		win.GetWindowRect(m.srcHWND, &wr)
		if win.DwmGetWindowAttribute(m.srcHWND, win.DWMWA_EXTENDED_FRAME_BOUNDS, unsafe.Pointer(&ext), uint32(unsafe.Sizeof(ext))) != 0 {
			ext = wr
		}
		offX := max(0, int(ext.Left-wr.Left))
		offY := max(0, int(ext.Top-wr.Top))
		ww, wh := int(wr.Right-wr.Left), int(wr.Bottom-wr.Top)
		if ww > 0 && wh > 0 {
			if img := m.tryPrintWindow(ww, wh, offX, offY); img != nil {
				return img
			}
		}
	}

	// Fallback 1: grab the live DWM thumbnail directly from the PinWindow's interior screen rectangle!
	if !dstScreen.Empty() {
		in := max(0, insetPx)
		cr := capture.Rect{
			Left:   dstScreen.Min.X + in,
			Top:    dstScreen.Min.Y + in,
			Right:  dstScreen.Max.X - in,
			Bottom: dstScreen.Max.Y - in,
		}
		if cr.Dx() > 2 && cr.Dy() > 2 {
			if img, _, err := capture.DirectGrab(cr, false); err == nil && img != nil {
				return img
			}
		}
	}

	// Fallback 2: grab source window's extended frame screen region directly.
	if alive && !minimized {
		var ext win.RECT
		if win.DwmGetWindowAttribute(m.srcHWND, win.DWMWA_EXTENDED_FRAME_BOUNDS, unsafe.Pointer(&ext), uint32(unsafe.Sizeof(ext))) != 0 {
			win.GetWindowRect(m.srcHWND, &ext)
		}
		cr := capture.Rect{
			Left:   int(ext.Left + m.srcRect.Left),
			Top:    int(ext.Top + m.srcRect.Top),
			Right:  int(ext.Left + m.srcRect.Right),
			Bottom: int(ext.Top + m.srcRect.Bottom),
		}
		if cr.Dx() > 2 && cr.Dy() > 2 {
			if img, _, err := capture.DirectGrab(cr, false); err == nil && img != nil {
				return img
			}
		}
	}
	return nil
}

func (m *liveWindowMirror) tryPrintWindow(ww, wh, offX, offY int) *image.NRGBA {
	screenDC := win.GetDC(0)
	if screenDC == 0 {
		return nil
	}
	defer win.ReleaseDC(0, screenDC)

	memDC := win.CreateCompatibleDC(screenDC)
	if memDC == 0 {
		return nil
	}
	defer win.DeleteDC(memDC)

	bih := win.BITMAPINFOHEADER{
		BiSize:        uint32(unsafe.Sizeof(win.BITMAPINFOHEADER{})),
		BiWidth:       int32(ww),
		BiHeight:      -int32(wh),
		BiPlanes:      1,
		BiBitCount:    32,
		BiCompression: win.BI_RGB,
	}
	var bits unsafe.Pointer
	bmp := win.CreateDIBSection(memDC, &bih, win.DIB_RGB_COLORS, &bits, 0, 0)
	if bmp == 0 || bits == nil {
		return nil
	}
	defer win.DeleteObject(win.HGDIOBJ(bmp))
	old := win.SelectObject(memDC, win.HGDIOBJ(bmp))
	defer win.SelectObject(memDC, old)

	pwOK, _, _ := procPrintWindow.Call(uintptr(m.srcHWND), uintptr(memDC), pwRenderFullContent)
	if pwOK == 0 {
		return nil
	}

	full := unsafe.Slice((*byte)(bits), ww*wh*4)
	cl := max(0, offX+int(m.srcRect.Left))
	ct := max(0, offY+int(m.srcRect.Top))
	cr := min(ww, offX+int(m.srcRect.Right))
	cb := min(wh, offY+int(m.srcRect.Bottom))
	if cr <= cl || cb <= ct {
		cl, ct, cr, cb = 0, 0, ww, wh
	}
	cw, ch := cr-cl, cb-ct
	out := image.NewNRGBA(image.Rect(0, 0, cw, ch))
	nonZeroPixels := 0
	for y := 0; y < ch; y++ {
		for x := 0; x < cw; x++ {
			so := ((ct+y)*ww + (cl + x)) * 4
			b, g, r := full[so], full[so+1], full[so+2]
			if (r | g | b) != 0 {
				nonZeroPixels++
			}
			do := y*out.Stride + x*4
			out.Pix[do] = r
			out.Pix[do+1] = g
			out.Pix[do+2] = b
			out.Pix[do+3] = 255
		}
	}
	if nonZeroPixels == 0 {
		return nil
	}
	return out
}

func (m *liveWindowMirror) close() {
	if m == nil {
		return
	}
	if m.thumb != 0 {
		procDwmUnregisterThumbnail.Call(m.thumb)
		m.thumb = 0
	}
	if m.hiddenSrc && isWindowAlive(m.srcHWND) {
		win.ShowWindow(m.srcHWND, win.SW_SHOW)
		m.hiddenSrc = false
	}
}

func isWindowAlive(hwnd win.HWND) bool {
	r, _, _ := procIsWindow.Call(uintptr(hwnd))
	return r != 0
}

func windowTitle(hwnd win.HWND) string {
	buf := make([]uint16, 256)
	n, _, _ := procGetWindowTextW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return "窗口"
	}
	return syscall.UTF16ToString(buf[:n])
}
