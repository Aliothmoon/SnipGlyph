//go:build windows

package ui

import (
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"github.com/tailscale/win"
	"golang.org/x/sys/windows"

	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/winapi"
)

const (
	shgfiIcon              = 0x000000100
	shgfiLargeIcon         = 0x000000000
	shgfiUseFileAttributes = 0x000000010
	shgfiSysIconIndex      = 0x000004000
	fileAttrDirectory      = 0x00000010
	fileAttrNormal         = 0x00000080

	shilLarge      = 0 // 32x32
	shilExtraLarge = 2 // 48x48 crisp high-DPI icon without shortcut arrow overlay
	ildTransparent = 0x00000001

	coinitApartmentThreaded = 0x2

	launcherMaxCachedIcons = 256
	launcherMaxThumbBytes  = 16 << 20
	launcherMaxThumbDim    = 320
)

var (
	procLauncherSHGetFileInfoW = winapi.Shell32.NewProc("SHGetFileInfoW")
	procLauncherSHGetImageList = winapi.Shell32.NewProc("SHGetImageList")
	procLauncherDestroyIcon    = winapi.User32.NewProc("DestroyIcon")
	procLauncherGetObjectW     = winapi.Gdi32.NewProc("GetObjectW")
	procLauncherGetDIBits      = winapi.Gdi32.NewProc("GetDIBits")
	procLauncherCoInitEx       = winapi.Ole32.NewProc("CoInitializeEx")
	procLauncherCoUninit       = winapi.Ole32.NewProc("CoUninitialize")

	// IID_IImageList = {46EB5926-582E-4017-9FDF-E8998DAA0950}
	iidIImageList = windows.GUID{
		Data1: 0x46EB5926,
		Data2: 0x582E,
		Data3: 0x4017,
		Data4: [8]byte{0x9F, 0xDF, 0xE8, 0x99, 0x8D, 0xAA, 0x09, 0x50},
	}
)

type launcherSHFileInfoW struct {
	HIcon         uintptr
	IIcon         int32
	DwAttributes  uint32
	SzDisplayName [260]uint16
	SzTypeName    [80]uint16
}

type launcherIconInfo struct {
	FIcon    int32
	XHotspot uint32
	YHotspot uint32
	HbmMask  uintptr
	HbmColor uintptr
}

type launcherGDIBitmap struct {
	BmType       int32
	BmWidth      int32
	BmHeight     int32
	BmWidthBytes int32
	BmPlanes     uint16
	BmBitsPixel  uint16
	BmBits       uintptr
}

type iconCacheEntry struct {
	img     *image.NRGBA
	bmp     *com.ID2D1Bitmap1
	failed  bool
	loading bool
	seq     uint64
}

// launcherIconCache loads Win32 shell icons asynchronously off the UI thread
// and lazily uploads them to D2D1 bitmaps on the UI thread with bounded LRU eviction.
type launcherIconCache struct {
	mu      sync.Mutex
	entries map[string]*iconCacheEntry
	seq     uint64
	jobs    chan iconJob
	stopCh  chan struct{}
	closed  bool
	onReady func()
}

type iconJob struct {
	key        string
	path       string
	isDir      bool
	byExtAttrs bool
}

func newLauncherIconCache(onReady func()) *launcherIconCache {
	c := &launcherIconCache{
		entries: make(map[string]*iconCacheEntry, 64),
		jobs:    make(chan iconJob, 128),
		stopCh:  make(chan struct{}),
		onReady: onReady,
	}
	go c.worker()
	return c
}

func (c *launcherIconCache) worker() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := procLauncherCoInitEx.Call(0, coinitApartmentThreaded)
	if int32(hr) >= 0 {
		defer procLauncherCoUninit.Call()
	}

	for {
		select {
		case <-c.stopCh:
			return
		case job := <-c.jobs:
			img := extractShellIconNRGBA(job.path, job.isDir, job.byExtAttrs)
			c.mu.Lock()
			if c.closed {
				c.mu.Unlock()
				return
			}
			if ent, ok := c.entries[job.key]; ok {
				ent.loading = false
				ent.img = img
				ent.failed = (img == nil)
			}
			c.mu.Unlock()
			if img != nil && c.onReady != nil {
				c.onReady()
			}
		}
	}
}

// Bitmap returns a ready D2D1 bitmap for path (or nil while loading / failed).
// Must be called on the UI thread.
func (c *launcherIconCache) Bitmap(surf *gfx.Surface, path string, isDir bool) *com.ID2D1Bitmap1 {
	if c == nil || surf == nil || path == "" {
		return nil
	}
	key, byExt := iconCacheKey(path, isDir)

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.seq++
	ent, ok := c.entries[key]
	if ok {
		ent.seq = c.seq
		if ent.bmp != nil {
			bmp := ent.bmp
			c.mu.Unlock()
			return bmp
		}
		if ent.failed || ent.loading {
			c.mu.Unlock()
			return nil
		}
		img := ent.img
		c.mu.Unlock()
		if img != nil {
			bmp, err := surf.NewBitmapFromNRGBA(img.Bounds().Dx(), img.Bounds().Dy(), img.Pix)
			c.mu.Lock()
			if !c.closed && err == nil && bmp != nil {
				if cur, exists := c.entries[key]; exists {
					if cur.bmp != nil {
						cur.bmp.Release()
					}
					cur.bmp = bmp
					cur.img = nil // free CPU RGBA copy once uploaded to VRAM
				} else {
					bmp.Release()
					bmp = nil
				}
			} else if bmp != nil {
				bmp.Release()
				bmp = nil
			}
			c.mu.Unlock()
			return bmp
		}
		return nil
	}

	// Evict oldest entry when cache reaches cap.
	var evictBmp *com.ID2D1Bitmap1
	if len(c.entries) >= launcherMaxCachedIcons {
		var oldestKey string
		var oldestSeq uint64 = ^uint64(0)
		for k, v := range c.entries {
			if !v.loading && v.seq < oldestSeq {
				oldestSeq = v.seq
				oldestKey = k
			}
		}
		if oldestKey != "" {
			if old := c.entries[oldestKey]; old != nil {
				evictBmp = old.bmp
			}
			delete(c.entries, oldestKey)
		}
	}

	c.entries[key] = &iconCacheEntry{loading: true, seq: c.seq}
	c.mu.Unlock()

	if evictBmp != nil {
		evictBmp.Release()
	}

	select {
	case c.jobs <- iconJob{key: key, path: path, isDir: isDir, byExtAttrs: byExt}:
	default:
		// Queue full; mark not loading so next scroll retries cleanly.
		c.mu.Lock()
		delete(c.entries, key)
		c.mu.Unlock()
	}
	return nil
}

// ReleaseBitmaps drops GPU bitmaps (e.g. when hiding or recreating surface) while keeping CPU cache or clearing all.
func (c *launcherIconCache) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	close(c.stopCh)
	var bmps []*com.ID2D1Bitmap1
	for _, ent := range c.entries {
		if ent.bmp != nil {
			bmps = append(bmps, ent.bmp)
			ent.bmp = nil
		}
	}
	c.entries = nil
	c.mu.Unlock()
	for _, b := range bmps {
		b.Release()
	}
}

func iconCacheKey(path string, isDir bool) (key string, byExtAttrs bool) {
	if isDir {
		return "dir:", true
	}
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".exe", ".lnk", ".ico", ".url", ".msc", ".appref-ms", ".cur":
		return "path:" + strings.ToLower(path), false
	case "":
		return "ext:none", true
	default:
		return "ext:" + ext, true
	}
}

func extractShellIconNRGBA(path string, isDir bool, byExtAttrs bool) *image.NRGBA {
	target := path
	extraFlags := uintptr(0)
	attrs := uintptr(0)
	if isDir {
		target = "folder"
		extraFlags = shgfiUseFileAttributes
		attrs = fileAttrDirectory
	} else if byExtAttrs {
		ext := filepath.Ext(path)
		if ext == "" {
			target = "file"
		} else {
			target = "file" + ext
		}
		extraFlags = shgfiUseFileAttributes
		attrs = fileAttrNormal
	}

	p16, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return nil
	}

	// Primary path: SHGFI_SYSICONINDEX + SHGetImageList(SHIL_EXTRALARGE 48x48) + IImageList::GetIcon(ILD_TRANSPARENT).
	// This yields crisp high-DPI 48x48 icons with ZERO .lnk shortcut arrow overlay!
	if hicon := extractCleanSystemImageListIcon(p16, attrs, extraFlags); hicon != 0 {
		defer procLauncherDestroyIcon.Call(hicon)
		if img := launcherHIconToNRGBA(hicon); img != nil {
			return img
		}
	}

	// Graceful fallback if shell image list is unavailable on an exotic environment.
	var sfi launcherSHFileInfoW
	r, _, _ := procLauncherSHGetFileInfoW.Call(
		uintptr(unsafe.Pointer(p16)),
		attrs,
		uintptr(unsafe.Pointer(&sfi)),
		unsafe.Sizeof(sfi),
		uintptr(shgfiIcon|shgfiLargeIcon)|extraFlags,
	)
	if r == 0 || sfi.HIcon == 0 {
		return nil
	}
	defer procLauncherDestroyIcon.Call(sfi.HIcon)
	return launcherHIconToNRGBA(sfi.HIcon)
}

func extractCleanSystemImageListIcon(p16 *uint16, attrs, extraFlags uintptr) uintptr {
	var sfi launcherSHFileInfoW
	r, _, _ := procLauncherSHGetFileInfoW.Call(
		uintptr(unsafe.Pointer(p16)),
		attrs,
		uintptr(unsafe.Pointer(&sfi)),
		unsafe.Sizeof(sfi),
		uintptr(shgfiSysIconIndex)|extraFlags,
	)
	if r == 0 {
		return 0
	}
	// Strip any accidental overlay bits in upper 8 bits (index lives in lower 24 bits).
	iconIdx := int32(uint32(sfi.IIcon) & 0x00FFFFFF)

	for _, shil := range []uintptr{shilExtraLarge, shilLarge} {
		var iml unsafe.Pointer
		hr, _, _ := procLauncherSHGetImageList.Call(
			shil,
			uintptr(unsafe.Pointer(&iidIImageList)),
			uintptr(unsafe.Pointer(&iml)),
		)
		if int32(hr) < 0 || iml == nil {
			continue
		}
		// IImageList::GetIcon is vtable slot 10: HRESULT GetIcon(int i, UINT flags, HICON *picon)
		var hicon uintptr
		getHR := com.CallHR(iml, 10, uintptr(iconIdx), uintptr(ildTransparent), uintptr(unsafe.Pointer(&hicon)))
		// IUnknown::Release is vtable slot 2
		com.Call(iml, 2)
		if !getHR.Failed() && hicon != 0 {
			return hicon
		}
	}
	return 0
}

func launcherHIconToNRGBA(hicon uintptr) *image.NRGBA {
	if hicon == 0 {
		return nil
	}
	var ii launcherIconInfo
	ok, _, _ := winapi.GetIconInfo.Call(hicon, uintptr(unsafe.Pointer(&ii)))
	if ok == 0 {
		return nil
	}
	if ii.HbmColor != 0 {
		defer winapi.DeleteObject.Call(ii.HbmColor)
	}
	if ii.HbmMask != 0 {
		defer winapi.DeleteObject.Call(ii.HbmMask)
	}
	if ii.HbmColor == 0 {
		return nil
	}
	var bm launcherGDIBitmap
	if n, _, _ := procLauncherGetObjectW.Call(ii.HbmColor, unsafe.Sizeof(bm), uintptr(unsafe.Pointer(&bm))); n == 0 {
		return nil
	}
	w, h := int(bm.BmWidth), int(bm.BmHeight)
	if w <= 0 || h <= 0 || w > 256 || h > 256 {
		return nil
	}
	dc := win.GetDC(0)
	if dc == 0 {
		return nil
	}
	defer win.ReleaseDC(0, dc)

	bih := win.BITMAPINFOHEADER{
		BiSize:        uint32(unsafe.Sizeof(win.BITMAPINFOHEADER{})),
		BiWidth:       int32(w),
		BiHeight:      -int32(h),
		BiPlanes:      1,
		BiBitCount:    32,
		BiCompression: win.BI_RGB,
	}
	buf := make([]byte, w*h*4)
	r, _, _ := procLauncherGetDIBits.Call(uintptr(dc), ii.HbmColor, 0, uintptr(h), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&bih)), win.DIB_RGB_COLORS)
	if r == 0 {
		return nil
	}
	hasAlpha := false
	for i := 3; i < len(buf); i += 4 {
		if buf[i] != 0 {
			hasAlpha = true
			break
		}
	}
	var maskBuf []byte
	if !hasAlpha && ii.HbmMask != 0 {
		maskBuf = make([]byte, w*h*4)
		mBih := bih
		procLauncherGetDIBits.Call(uintptr(dc), ii.HbmMask, 0, uintptr(h), uintptr(unsafe.Pointer(&maskBuf[0])), uintptr(unsafe.Pointer(&mBih)), win.DIB_RGB_COLORS)
	}
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(buf); i += 4 {
		b, g, rr, a := buf[i], buf[i+1], buf[i+2], buf[i+3]
		if !hasAlpha {
			if len(maskBuf) == len(buf) && maskBuf[i] != 0 {
				a = 0
			} else {
				a = 255
			}
		}
		out.Pix[i] = rr
		out.Pix[i+1] = g
		out.Pix[i+2] = b
		out.Pix[i+3] = a
	}
	return out
}

// loadPreviewThumbnailNRGBA decodes a local image file safely off the UI thread
// and downscales it to fit within launcherMaxThumbDim x launcherMaxThumbDim.
func loadPreviewThumbnailNRGBA(path string) *image.NRGBA {
	img, _, _ := loadPreviewThumbnailWithDims(path, launcherMaxThumbDim)
	return img
}

// loadPreviewThumbnailWithDims decodes a local image (PNG/JPEG/GIF/BMP/WebP/TIFF)
// off-thread and returns the downscaled thumbnail along with original pixel dimensions.
func loadPreviewThumbnailWithDims(path string, maxDim int) (*image.NRGBA, int, int) {
	if maxDim <= 0 {
		maxDim = launcherMaxThumbDim
	}
	st, err := os.Stat(path)
	if err != nil || st.IsDir() || st.Size() == 0 || st.Size() > launcherMaxThumbBytes {
		return nil, 0, 0
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, 0
	}
	defer f.Close()

	src, _, err := image.Decode(f)
	if err != nil || src == nil {
		return nil, 0, 0
	}
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw <= 0 || sh <= 0 {
		return nil, 0, 0
	}
	dw, dh := sw, sh
	if dw > maxDim || dh > maxDim {
		if dw >= dh {
			dh = max(1, sh*maxDim/sw)
			dw = maxDim
		} else {
			dw = max(1, sw*maxDim/sh)
			dh = maxDim
		}
	}
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	for y := range dh {
		sy := sb.Min.Y + y*sh/dh
		for x := range dw {
			sx := sb.Min.X + x*sw/dw
			r, g, b, a := src.At(sx, sy).RGBA()
			off := y*dst.Stride + x*4
			dst.Pix[off] = uint8(r >> 8)
			dst.Pix[off+1] = uint8(g >> 8)
			dst.Pix[off+2] = uint8(b >> 8)
			dst.Pix[off+3] = uint8(a >> 8)
		}
	}
	return dst, sw, sh
}
