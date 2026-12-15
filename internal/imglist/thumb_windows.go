//go:build windows

package imglist

import (
	"context"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/imgcodec"
	"SnipGlyph/internal/simd"
	"SnipGlyph/internal/winapi"
)

// Exact IID_IShellItemImageFactory verified against shobjidl.h.
var iidIShellItemImageFactory = com.GUID{
	Data1: 0xbcc18b79, Data2: 0xba16, Data3: 0x442f,
	Data4: [8]byte{0x80, 0xc4, 0x8a, 0x59, 0xc3, 0x0c, 0x46, 0x3b},
}

const (
	siigbfBiggerSizeOK  = 0x00000001
	siigbfThumbnailOnly = 0x00000008
	siigbfInCacheOnly   = 0x00000040
)

var (
	procGetObjectW   = winapi.Gdi32.NewProc("GetObjectW")
	procGetDIBits    = winapi.Gdi32.NewProc("GetDIBits")
	procCreateCompDC = winapi.Gdi32.NewProc("CreateCompatibleDC")
	procDeleteDC     = winapi.Gdi32.NewProc("DeleteDC")
)

type gdiBitmap struct {
	Type       int32
	Width      int32
	Height     int32
	WidthBytes int32
	Planes     uint16
	BitsPixel  uint16
	Bits       uintptr
}

type bitmapInfoHeader struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

type shellThumbReq struct {
	path  string
	dim   int
	reply chan *imgcodec.DecodedImage
}

var (
	shellThumbOnce sync.Once
	shellThumbCh   chan shellThumbReq
)

func ensureShellThumbWorker() {
	shellThumbOnce.Do(func() {
		shellThumbCh = make(chan shellThumbReq, 32)
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			// IShellItemImageFactory works cleanly in STA (COINIT_APARTMENTTHREADED = 2)
			hr, _, _ := winapi.CoInitializeEx.Call(0, 2)
			if int32(hr) >= 0 {
				defer winapi.CoUninitialize.Call()
			}
			for req := range shellThumbCh {
				req.reply <- fetchShellCachedThumb(req.path, req.dim)
			}
		}()
	})
}

// fetchShellCachedThumb reads Windows Explorer's pre-built thumbcache_*.db without triggering slow disk decodes.
func fetchShellCachedThumb(path string, dim int) *imgcodec.DecodedImage {
	wp, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil
	}
	var factory uintptr
	hr, _, _ := winapi.SHCreateItemFromParsingName.Call(
		uintptr(unsafe.Pointer(wp)),
		0,
		uintptr(unsafe.Pointer(&iidIShellItemImageFactory)),
		uintptr(unsafe.Pointer(&factory)),
	)
	runtime.KeepAlive(wp)
	if com.HRESULT(hr).Failed() || factory == 0 {
		return nil
	}
	defer func() {
		// IUnknown::Release (slot 2)
		com.Call(unsafe.Add(unsafe.Pointer(nil), factory), 2)
	}()

	// Pack SIZE{cx, cy} into one 64-bit register on Win64
	szPacked := uintptr(uint32(dim)) | (uintptr(uint32(dim)) << 32)
	var hbmp uintptr
	// IShellItemImageFactory::GetImage (slot 3): try cache-only first (instant, zero disk decode!)
	r := com.CallHR(unsafe.Add(unsafe.Pointer(nil), factory), 3, szPacked, siigbfThumbnailOnly|siigbfInCacheOnly, uintptr(unsafe.Pointer(&hbmp)))
	if r.Failed() || hbmp == 0 {
		return nil
	}
	defer winapi.DeleteObject.Call(hbmp)

	var bm gdiBitmap
	if n, _, _ := procGetObjectW.Call(hbmp, unsafe.Sizeof(bm), uintptr(unsafe.Pointer(&bm))); n == 0 || bm.Width <= 0 || bm.Height <= 0 {
		return nil
	}
	w, h := int(bm.Width), int(bm.Height)
	if w > 512 || h > 512 {
		return nil
	}
	hdc, _, _ := procCreateCompDC.Call(0)
	if hdc == 0 {
		return nil
	}
	defer procDeleteDC.Call(hdc)

	bih := bitmapInfoHeader{
		Size:     uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		Width:    int32(w),
		Height:   -int32(h), // top-down DIB
		Planes:   1,
		BitCount: 32,
	}
	pix := make([]byte, w*h*4)
	lines, _, _ := procGetDIBits.Call(hdc, hbmp, 0, uintptr(h), uintptr(unsafe.Pointer(&pix[0])), uintptr(unsafe.Pointer(&bih)), 0)
	runtime.KeepAlive(&bih)
	runtime.KeepAlive(pix)
	if lines == 0 {
		return nil
	}
	// GDI 32bpp HBITMAP from Shell can have alpha=0 on opaque thumbnails; normalize if all alpha==0.
	hasAlpha := false
	for i := 3; i < len(pix); i += 4 {
		if pix[i] != 0 {
			hasAlpha = true
			break
		}
	}
	if !hasAlpha {
		for i := 3; i < len(pix); i += 4 {
			pix[i] = 255
		}
	} else {
		// Premultiply straight BGRA in-place for Direct2D safety
		for i := 0; i < len(pix); i += 4 {
			a := uint16(pix[i+3])
			if a < 255 {
				pix[i] = uint8((uint16(pix[i])*a + 127) / 255)
				pix[i+1] = uint8((uint16(pix[i+1])*a + 127) / 255)
				pix[i+2] = uint8((uint16(pix[i+2])*a + 127) / 255)
			}
		}
	}
	return &imgcodec.DecodedImage{
		Width:      w,
		Height:     h,
		Stride:     w * 4,
		PremulBGRA: pix,
		Meta: imgcodec.Meta{
			Width: w, Height: h, Orientation: 1, Format: "ShellThumb",
		},
	}
}

type thumbItem struct {
	key     string
	img     *imgcodec.DecodedImage
	bmp     *com.ID2D1Bitmap1
	epoch   uint64
	lastUse uint64
}

// ThumbCache provides a 3-tier virtualized thumbnail pipeline for the filmstrip bar:
// 1) In-memory LRU GPU bitmap cache -> 2) Windows IShellItemImageFactory cache -> 3) capped imgcodec decode.
type ThumbCache struct {
	mu         sync.Mutex
	maxEntries int
	thumbDim   int
	clock      uint64
	items      map[string]*thumbItem
	pending    map[string]bool
	staleBmps  []*com.ID2D1Bitmap1 // Evicted GPU bitmaps queued for UI-thread-only D2D1 release
	sem        chan struct{}
	closed     bool
}

func NewThumbCache(thumbDim, maxEntries int) *ThumbCache {
	if thumbDim < 48 {
		thumbDim = 128
	}
	if maxEntries < 32 {
		maxEntries = 192
	}
	return &ThumbCache{
		maxEntries: maxEntries,
		thumbDim:   thumbDim,
		items:      make(map[string]*thumbItem, maxEntries),
		pending:    make(map[string]bool, 16),
		sem:        make(chan struct{}, 3),
	}
}

// GetOrRequest returns the GPU bitmap for entry if already cached, or schedules an async 3-tier fetch.
// Must be called on the UI thread when surf is non-nil.
func (tc *ThumbCache) GetOrRequest(surf *gfx.Surface, ent Entry, onReady func()) *com.ID2D1Bitmap1 {
	if tc == nil || ent.Key == "" {
		return nil
	}
	tc.mu.Lock()
	if tc.closed {
		tc.mu.Unlock()
		return nil
	}
	if surf != nil && len(tc.staleBmps) > 0 {
		tc.drainStaleBmpsLocked()
	}
	if it, ok := tc.items[ent.Key]; ok {
		tc.clock++
		it.lastUse = tc.clock
		ep := uint64(0)
		if surf != nil {
			ep = surf.Device().Epoch()
		}
		if it.bmp != nil && it.epoch != ep {
			com.Release(&it.bmp)
		}
		if it.bmp == nil && surf != nil && it.img != nil && len(it.img.PremulBGRA) > 0 {
			if bmp, err := surf.NewBitmapFromPremulBGRA(it.img.Width, it.img.Height, it.img.PremulBGRA); err == nil {
				it.bmp = bmp
				it.epoch = ep
			}
		}
		bmp := it.bmp
		tc.mu.Unlock()
		return bmp
	}
	if tc.pending[ent.Key] {
		tc.mu.Unlock()
		return nil
	}
	tc.pending[ent.Key] = true
	dim := tc.thumbDim
	tc.mu.Unlock()

	go func() {
		tc.sem <- struct{}{}
		defer func() { <-tc.sem }()

		var decoded *imgcodec.DecodedImage
		if ent.Path != "" {
			// Tier 2: instant Windows Explorer thumbcache hit (skip for SVG/JXL/QOI/PSD where Explorer often lacks preview)
			ensureShellThumbWorker()
			rep := make(chan *imgcodec.DecodedImage, 1)
			select {
			case shellThumbCh <- shellThumbReq{path: ent.Path, dim: dim, reply: rep}:
				decoded = <-rep
			default:
			}
			// Tier 3: capped fast decode (WIC GetThumbnail -> Rust downscaled decode <= dim)
			if decoded == nil {
				if d, err := imgcodec.DecodeThumbFile(context.Background(), ent.Path, dim); err == nil {
					decoded = d
				}
			}
		} else if ent.Load != nil {
			if d, err := ent.Load(); err == nil && d != nil {
				decoded = capThumbBGRA(d, dim)
			}
		}

		tc.mu.Lock()
		delete(tc.pending, ent.Key)
		if tc.closed || decoded == nil {
			tc.mu.Unlock()
			return
		}
		tc.clock++
		tc.items[ent.Key] = &thumbItem{
			key:     ent.Key,
			img:     decoded,
			lastUse: tc.clock,
		}
		tc.evictLocked()
		tc.mu.Unlock()

		if onReady != nil {
			onReady()
		}
	}()
	return nil
}

func (tc *ThumbCache) drainStaleBmpsLocked() {
	for i := range tc.staleBmps {
		com.Release(&tc.staleBmps[i])
	}
	tc.staleBmps = tc.staleBmps[:0]
}

// Invalidate drops a cached thumbnail. Any associated D2D1 bitmap is queued for UI-thread release.
func (tc *ThumbCache) Invalidate(key string) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if it, ok := tc.items[key]; ok {
		if it.bmp != nil {
			tc.staleBmps = append(tc.staleBmps, it.bmp)
			it.bmp = nil
		}
		delete(tc.items, key)
	}
}

func (tc *ThumbCache) evictLocked() {
	for len(tc.items) > tc.maxEntries {
		var victim string
		var oldest uint64 = ^uint64(0)
		for k, it := range tc.items {
			if it.lastUse < oldest {
				oldest = it.lastUse
				victim = k
			}
		}
		if victim == "" {
			break
		}
		// Never call com.Release off the UI thread (D2D1_FACTORY_TYPE_SINGLE_THREADED).
		if bmp := tc.items[victim].bmp; bmp != nil {
			tc.staleBmps = append(tc.staleBmps, bmp)
			tc.items[victim].bmp = nil
		}
		delete(tc.items, victim)
	}
}

// ReleaseGPUBitmaps eagerly releases all D2D1 thumbnail bitmaps (and queued stale
// bitmaps) while keeping CPU-decoded BGRA thumbnails warm for instant re-upload.
func (tc *ThumbCache) ReleaseGPUBitmaps() {
	if tc == nil {
		return
	}
	tc.mu.Lock()
	defer tc.mu.Unlock()
	tc.drainStaleBmpsLocked()
	for _, it := range tc.items {
		if it != nil {
			com.Release(&it.bmp)
			it.epoch = 0
		}
	}
}

// Close releases all cached GPU thumbnail bitmaps (call on UI thread on window destroy).
func (tc *ThumbCache) Close() {
	if tc == nil {
		return
	}
	tc.mu.Lock()
	defer tc.mu.Unlock()
	tc.closed = true
	tc.drainStaleBmpsLocked()
	for k, it := range tc.items {
		com.Release(&it.bmp)
		delete(tc.items, k)
	}
}

func capThumbBGRA(src *imgcodec.DecodedImage, maxDim int) *imgcodec.DecodedImage {
	if src == nil || (src.Width <= maxDim && src.Height <= maxDim) {
		return src
	}
	// Apply EXIF orientation if needed before capping thumbnail
	if src.Meta.Orientation >= 2 && src.Meta.Orientation <= 8 {
		n := imgcodec.BakeTransformNRGBA(src.ToNRGBA(), src.Meta.Orientation, 0, false, false)
		src = imgcodec.FromNRGBA(n)
	}
	scale := float64(maxDim) / float64(max(src.Width, src.Height))
	dw := max(1, int(float64(src.Width)*scale+0.5))
	dh := max(1, int(float64(src.Height)*scale+0.5))
	dst := make([]byte, dw*dh*4)
	rx := float64(src.Width) / float64(dw)
	ry := float64(src.Height) / float64(dh)
	for y := 0; y < dh; y++ {
		sy := min(src.Height-1, int(float64(y)*ry))
		sRow := sy * src.Stride
		dRow := y * dw * 4
		for x := 0; x < dw; x++ {
			sx := min(src.Width-1, int(float64(x)*rx))
			copy(dst[dRow+x*4:dRow+x*4+4], src.PremulBGRA[sRow+sx*4:sRow+sx*4+4])
		}
	}
	_ = simd.AllOpaque // keep simd linkage available
	return &imgcodec.DecodedImage{
		Width:      dw,
		Height:     dh,
		Stride:     dw * 4,
		PremulBGRA: dst,
		Meta:       src.Meta,
	}
}
