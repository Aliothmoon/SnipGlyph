//go:build windows

package ui

import (
	"image"
	"runtime"
	"strings"
	"unsafe"

	"github.com/tailscale/win"
	"golang.org/x/sys/windows"

	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/winapi"
)

// IID_IShellItemImageFactory, from ShObjIdl_core.h.
var iidLauncherShellItemImageFactory = com.GUID{
	Data1: 0xbcc18b79, Data2: 0xba16, Data3: 0x442f,
	Data4: [8]byte{0x80, 0xc4, 0x8a, 0x59, 0xc3, 0x0c, 0x46, 0x3b},
}

const (
	siigbfIconOnly          = 0x4 // SIIGBF_ICONONLY
	slotImageFactoryGetImag = 3   // IShellItemImageFactory::GetImage
)

// isShellItemPath reports whether p names a shell item rather than a file, such as
// shell:AppsFolder\<AUMID> for a Store app: it has no file to take an icon from.
func isShellItemPath(p string) bool {
	return len(p) > len("shell:") && strings.EqualFold(p[:len("shell:")], "shell:")
}

// extractShellItemIcon is the icon the shell shows for the item at path, such as a Store
// app's logo, size DIPs square at most. Call it on a COM STA thread.
func extractShellItemIcon(path string, size int) *image.NRGBA {
	pix, w, h := shellItemIconBGRA(path, size)
	if pix == nil {
		return nil
	}
	return bgraToNRGBA(pix, w, h)
}

// shellItemIconBGRA returns the shell's icon bitmap for path as 32bpp top-down BGRA with
// straight alpha (measured: semi-transparent pixels carry color above their alpha).
func shellItemIconBGRA(path string, size int) ([]byte, int, int) {
	wp, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, 0, 0
	}
	var factory unsafe.Pointer
	hr, _, _ := winapi.SHCreateItemFromParsingName.Call(uintptr(unsafe.Pointer(wp)), 0,
		uintptr(unsafe.Pointer(&iidLauncherShellItemImageFactory)), uintptr(unsafe.Pointer(&factory)))
	runtime.KeepAlive(wp)
	if com.HRESULT(hr).Failed() || factory == nil {
		return nil, 0, 0
	}
	defer com.Call(factory, 2)

	var hbmp uintptr
	if r := com.CallHR(factory, slotImageFactoryGetImag, com.Pack2U32(uint32(size), uint32(size)),
		siigbfIconOnly, uintptr(unsafe.Pointer(&hbmp))); r.Failed() || hbmp == 0 {
		return nil, 0, 0
	}
	defer winapi.DeleteObject.Call(hbmp)

	var bm launcherGDIBitmap
	if n, _, _ := procLauncherGetObjectW.Call(hbmp, unsafe.Sizeof(bm), uintptr(unsafe.Pointer(&bm))); n == 0 {
		return nil, 0, 0
	}
	w, h := int(bm.BmWidth), int(bm.BmHeight)
	if w <= 0 || h <= 0 || w > 256 || h > 256 {
		return nil, 0, 0
	}
	dc := win.GetDC(0)
	if dc == 0 {
		return nil, 0, 0
	}
	defer win.ReleaseDC(0, dc)
	var bmi win.BITMAPINFOHEADER
	bmi.BiSize = uint32(unsafe.Sizeof(bmi))
	bmi.BiWidth = int32(w)
	bmi.BiHeight = -int32(h) // top-down
	bmi.BiPlanes = 1
	bmi.BiBitCount = 32
	bmi.BiCompression = win.BI_RGB
	pix := make([]byte, w*h*4)
	got, _, _ := procLauncherGetDIBits.Call(uintptr(dc), hbmp, 0, uintptr(h), uintptr(unsafe.Pointer(&pix[0])), uintptr(unsafe.Pointer(&bmi)), 0)
	runtime.KeepAlive(&bmi)
	if got == 0 {
		return nil, 0, 0
	}
	return pix, w, h
}

// bgraToNRGBA converts the shell's BGRA, straight alpha, to RGBA; a bitmap without any alpha
// is taken as opaque.
func bgraToNRGBA(pix []byte, w, h int) *image.NRGBA {
	hasAlpha := false
	for i := 3; i < len(pix); i += 4 {
		if pix[i] != 0 {
			hasAlpha = true
			break
		}
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(pix); i += 4 {
		a := pix[i+3]
		if !hasAlpha {
			a = 255
		}
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = pix[i+2], pix[i+1], pix[i], a
	}
	return img
}
