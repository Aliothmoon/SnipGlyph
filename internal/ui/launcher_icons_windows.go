//go:build windows

package ui

import (
	"context"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/tailscale/win"
	"golang.org/x/sys/windows"

	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/imgcodec"
	"SnipGlyph/internal/winapi"
)

var (
	modLauncherOle32           = windows.NewLazySystemDLL("ole32.dll")
	procLauncherCoInitEx       = modLauncherOle32.NewProc("CoInitializeEx")
	procLauncherCoUninit       = modLauncherOle32.NewProc("CoUninitialize")
	procLauncherSHGetFileInfoW = winapi.Shell32.NewProc("SHGetFileInfoW")
	procLauncherSHGetImageList = winapi.Shell32.NewProc("SHGetImageList")
	procLauncherDestroyIcon    = winapi.User32.NewProc("DestroyIcon")
	procLauncherGetObjectW     = winapi.Gdi32.NewProc("GetObjectW")
	procLauncherGetDIBits      = winapi.Gdi32.NewProc("GetDIBits")
)

const (
	shgfiIcon              = 0x000000100
	shgfiLargeIcon         = 0x000000000
	shgfiUseFileAttributes = 0x000000010
	shgfiSysIconIndex      = 0x000004000
	fileAttrDirectory      = 0x00000010
	fileAttrNormal         = 0x00000080

	shilLarge      = 0x0 // 32x32
	shilExtraLarge = 0x2 // 48x48
	shilJumbo      = 0x4 // 256x256 (for crisp HiDPI downsampling)
	ildTransparent = 0x00000001

	coinitApartmentThreaded = 0x2

	launcherMaxCachedIcons = 256
	launcherMaxThumbDim    = 480
	launcherMaxLifoQueue   = 192
)

// IID_IImageList = {46EB5926-582E-4017-9FDF-E8998DAA0950}
var iidIImageList = com.GUID{
	Data1: 0x46eb5926,
	Data2: 0x582e,
	Data3: 0x4017,
	Data4: [8]byte{0x9f, 0xdf, 0xe8, 0x99, 0x8d, 0xaa, 0x09, 0x50},
}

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
	loading bool
	failed  bool
	seq     uint64
}

type iconJob struct {
	key        string
	path       string
	isDir      bool
	byExtAttrs bool
	hiDPI      bool
}

// launcherIconCache loads Win32 shell icons asynchronously on a dedicated STA thread
// using a LIFO priority stack (visible rows pop first!), tracks DXGI Device.Epoch() for
// safe device-lost recovery, and coalesces UI repaint notifications.
type launcherIconCache struct {
	mu      sync.Mutex
	cond    *sync.Cond
	entries map[string]*iconCacheEntry
	stack   []iconJob
	seq     uint64
	epoch   uint64
	closed  bool

	listenersMu   sync.Mutex
	listeners     map[uint64]func()
	nextListenID  uint64
	notifyPending atomic.Bool
}

var (
	sharedIconsOnce        sync.Once
	sharedIconsGPUHookOnce sync.Once
	sharedIcons            *launcherIconCache
)

// acquireSharedIconCache returns the process-wide shared icon cache and registers
// a coalesced onReady repaint callback (call the returned unregister func on Dispose).
func acquireSharedIconCache(onReady func()) (*launcherIconCache, func()) {
	sharedIconsOnce.Do(func() {
		sharedIcons = newLauncherIconCacheInternal()
	})
	if host.Device() != nil {
		sharedIconsGPUHookOnce.Do(func() {
			host.OnGPUSuspend(sharedIcons.ReleaseGPUBitmaps)
		})
	}
	id := sharedIcons.addListener(onReady)
	return sharedIcons, func() {
		sharedIcons.removeListener(id)
	}
}

func newLauncherIconCache(onReady func()) *launcherIconCache {
	c := newLauncherIconCacheInternal()
	if onReady != nil {
		c.addListener(onReady)
	}
	return c
}

func newLauncherIconCacheInternal() *launcherIconCache {
	c := &launcherIconCache{
		entries:   make(map[string]*iconCacheEntry, 64),
		listeners: make(map[uint64]func(), 4),
	}
	c.cond = sync.NewCond(&c.mu)
	go c.worker()
	return c
}

func (c *launcherIconCache) addListener(fn func()) uint64 {
	if c == nil || fn == nil {
		return 0
	}
	c.listenersMu.Lock()
	c.nextListenID++
	id := c.nextListenID
	c.listeners[id] = fn
	c.listenersMu.Unlock()
	return id
}

func (c *launcherIconCache) removeListener(id uint64) {
	if c == nil || id == 0 {
		return
	}
	c.listenersMu.Lock()
	delete(c.listeners, id)
	c.listenersMu.Unlock()
}

func (c *launcherIconCache) notifyReady() {
	if !c.notifyPending.CompareAndSwap(false, true) {
		return
	}
	c.listenersMu.Lock()
	cbs := make([]func(), 0, len(c.listeners))
	for _, fn := range c.listeners {
		cbs = append(cbs, fn)
	}
	c.listenersMu.Unlock()
	Post(func() {
		c.notifyPending.Store(false)
		for _, fn := range cbs {
			fn()
		}
	})
}

type staImageLists struct {
	extraLarge unsafe.Pointer // 48x48
	large      unsafe.Pointer // 32x32
	jumbo      unsafe.Pointer // 256x256
}

var shellImageListInitMu sync.Mutex

// primeShellSystemImageLists ensures shell32 has initialized its process-wide
// system image lists before SHGetImageList is queried (otherwise the first call
// in a fresh process or concurrent startup race can fail with E_OUTOFMEMORY).
func primeShellSystemImageLists() {
	p16, err := windows.UTF16PtrFromString("file")
	if err != nil {
		return
	}
	var sfi launcherSHFileInfoW
	procLauncherSHGetFileInfoW.Call(
		uintptr(unsafe.Pointer(p16)),
		fileAttrNormal,
		uintptr(unsafe.Pointer(&sfi)),
		unsafe.Sizeof(sfi),
		uintptr(shgfiSysIconIndex|shgfiUseFileAttributes),
	)
	runtime.KeepAlive(p16)
}

func acquireSTAImageLists() staImageLists {
	shellImageListInitMu.Lock()
	defer shellImageListInitMu.Unlock()

	primeShellSystemImageLists()

	var lists staImageLists
	get := func(shil uintptr) unsafe.Pointer {
		var iml unsafe.Pointer
		hr, _, _ := procLauncherSHGetImageList.Call(
			shil,
			uintptr(unsafe.Pointer(&iidIImageList)),
			uintptr(unsafe.Pointer(&iml)),
		)
		if int32(hr) < 0 {
			return nil
		}
		return iml
	}
	lists.extraLarge = get(shilExtraLarge)
	lists.large = get(shilLarge)
	lists.jumbo = get(shilJumbo)
	return lists
}

func (s *staImageLists) release() {
	if s.extraLarge != nil {
		com.Call(s.extraLarge, 2)
		s.extraLarge = nil
	}
	if s.large != nil {
		com.Call(s.large, 2)
		s.large = nil
	}
	if s.jumbo != nil {
		com.Call(s.jumbo, 2)
		s.jumbo = nil
	}
}

func (c *launcherIconCache) worker() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := procLauncherCoInitEx.Call(0, coinitApartmentThreaded)
	if int32(hr) >= 0 {
		defer procLauncherCoUninit.Call()
	}

	// Cache SHIL_EXTRALARGE / SHIL_LARGE / SHIL_JUMBO IImageList pointers once for this STA thread.
	lists := acquireSTAImageLists()
	defer lists.release()

	for {
		c.mu.Lock()
		for !c.closed && len(c.stack) == 0 {
			c.cond.Wait()
		}
		if c.closed {
			c.mu.Unlock()
			return
		}
		// LIFO pop: most recently drawn visible tiles/rows load first!
		n := len(c.stack) - 1
		job := c.stack[n]
		c.stack = c.stack[:n]
		c.mu.Unlock()

		img := extractShellIconWithLists(&lists, job.path, job.isDir, job.byExtAttrs, job.hiDPI)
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
		if img != nil {
			c.notifyReady()
		}
	}
}

// ReleaseGPUBitmaps eagerly releases every device-dependent ID2D1Bitmap1 held by
// the icon cache so the shared GPU device can be suspended cleanly while hidden.
func (c *launcherIconCache) ReleaseGPUBitmaps() {
	if c == nil {
		return
	}
	c.mu.Lock()
	var stale []*com.ID2D1Bitmap1
	for k, ent := range c.entries {
		if ent.bmp != nil {
			stale = append(stale, ent.bmp)
			ent.bmp = nil
			if ent.img == nil && !ent.loading {
				delete(c.entries, k)
			}
		}
	}
	c.epoch = 0
	c.mu.Unlock()
	for _, b := range stale {
		b.Release()
	}
}

// syncEpochLocked releases all device-dependent ID2D1Bitmap1s when DXGI device resets.
func (c *launcherIconCache) syncEpochLocked(ep uint64) []*com.ID2D1Bitmap1 {
	if c.epoch == ep {
		return nil
	}
	c.epoch = ep
	var stale []*com.ID2D1Bitmap1
	for k, ent := range c.entries {
		if ent.bmp != nil {
			stale = append(stale, ent.bmp)
			ent.bmp = nil
			// If CPU image was already freed after upload, drop entry so next draw re-extracts cleanly.
			if ent.img == nil && !ent.loading {
				delete(c.entries, k)
			}
		}
	}
	return stale
}

// Bitmap returns a ready D2D1 bitmap for path (or nil while loading / failed).
// Must be called on the UI thread.
func (c *launcherIconCache) Bitmap(surf *gfx.Surface, path string, isDir bool) *com.ID2D1Bitmap1 {
	if c == nil || surf == nil || path == "" {
		return nil
	}
	hiDPI := surf.DPI() >= 144 // >= 150% display scaling -> prefer downsampled SHIL_JUMBO
	key, byExt := iconCacheKeyDPI(path, isDir, hiDPI)
	ep := uint64(0)
	if dev := surf.Device(); dev != nil {
		ep = dev.Epoch()
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	staleBmps := c.syncEpochLocked(ep)
	c.seq++
	ent, ok := c.entries[key]
	if ok {
		ent.seq = c.seq
		if ent.bmp != nil {
			bmp := ent.bmp
			c.mu.Unlock()
			for _, b := range staleBmps {
				b.Release()
			}
			return bmp
		}
		if ent.failed || ent.loading {
			c.mu.Unlock()
			for _, b := range staleBmps {
				b.Release()
			}
			return nil
		}
		img := ent.img
		c.mu.Unlock()
		for _, b := range staleBmps {
			b.Release()
		}
		if img != nil {
			bmp, err := surf.NewBitmapFromNRGBA(img.Bounds().Dx(), img.Bounds().Dy(), img.Pix)
			c.mu.Lock()
			if !c.closed && c.epoch == ep && err == nil && bmp != nil {
				if cur, exists := c.entries[key]; exists {
					if cur.bmp != nil {
						cur.bmp.Release()
					}
					cur.bmp = bmp
					cur.img = nil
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
	// Cap LIFO queue by dropping oldest off-screen requests from the bottom of the stack.
	if len(c.stack) >= launcherMaxLifoQueue {
		dropped := c.stack[0]
		copy(c.stack, c.stack[1:])
		c.stack = c.stack[:len(c.stack)-1]
		delete(c.entries, dropped.key)
	}
	c.stack = append(c.stack, iconJob{
		key:        key,
		path:       path,
		isDir:      isDir,
		byExtAttrs: byExt,
		hiDPI:      hiDPI,
	})
	c.cond.Signal()
	c.mu.Unlock()

	for _, b := range staleBmps {
		b.Release()
	}
	if evictBmp != nil {
		evictBmp.Release()
	}
	return nil
}

// Close releases all GPU bitmaps and stops the STA worker thread.
func (c *launcherIconCache) Close() {
	if c == nil || c == sharedIcons {
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.stack = nil
	c.cond.Broadcast()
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
	return iconCacheKeyDPI(path, isDir, false)
}

func iconCacheKeyDPI(path string, isDir bool, hiDPI bool) (key string, byExtAttrs bool) {
	prefix := ""
	if hiDPI {
		prefix = "hi:"
	}
	if isDir {
		return prefix + "dir:", true
	}
	if isShellItemPath(path) {
		return prefix + "path:" + strings.ToLower(path), false
	}
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".exe", ".lnk", ".ico", ".url", ".msc", ".appref-ms", ".cur":
		return prefix + "path:" + strings.ToLower(path), false
	case "":
		return prefix + "ext:none", true
	default:
		return prefix + "ext:" + ext, true
	}
}

func extractShellIconNRGBA(path string, isDir bool, byExtAttrs bool) *image.NRGBA {
	lists := acquireSTAImageLists()
	defer lists.release()
	return extractShellIconWithLists(&lists, path, isDir, byExtAttrs, false)
}

func extractShellIconWithLists(lists *staImageLists, path string, isDir bool, byExtAttrs bool, hiDPI bool) *image.NRGBA {
	if !isDir && isShellItemPath(path) {
		// Store apps: the sizes file icons come in (48, or the jumbo icon cropped to 76).
		size := 48
		if hiDPI {
			size = 76
		}
		return extractShellItemIcon(path, size)
	}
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

	// Primary path: SHGFI_SYSICONINDEX + cached IImageList::GetIcon(ILD_TRANSPARENT).
	// Yields crisp icons with ZERO .lnk shortcut arrow overlay!
	if hicon, usedJumbo := extractCleanSystemImageListIcon(lists, p16, attrs, extraFlags, hiDPI); hicon != 0 {
		defer procLauncherDestroyIcon.Call(hicon)
		if img := launcherHIconToNRGBA(hicon); img != nil {
			if usedJumbo && img.Bounds().Dx() > 96 {
				if trimmed := cropAndDownsampleJumbo(img, 76); trimmed != nil {
					return trimmed
				}
			}
			return img
		}
	}

	var sfi launcherSHFileInfoW
	r, _, _ := procLauncherSHGetFileInfoW.Call(
		uintptr(unsafe.Pointer(p16)),
		attrs,
		uintptr(unsafe.Pointer(&sfi)),
		unsafe.Sizeof(sfi),
		uintptr(shgfiIcon|shgfiLargeIcon)|extraFlags,
	)
	runtime.KeepAlive(p16)
	if r == 0 || sfi.HIcon == 0 {
		return nil
	}
	defer procLauncherDestroyIcon.Call(sfi.HIcon)
	return launcherHIconToNRGBA(sfi.HIcon)
}

func extractCleanSystemImageListIcon(lists *staImageLists, p16 *uint16, attrs, extraFlags uintptr, hiDPI bool) (uintptr, bool) {
	var sfi launcherSHFileInfoW
	r, _, _ := procLauncherSHGetFileInfoW.Call(
		uintptr(unsafe.Pointer(p16)),
		attrs,
		uintptr(unsafe.Pointer(&sfi)),
		unsafe.Sizeof(sfi),
		uintptr(shgfiSysIconIndex)|extraFlags,
	)
	runtime.KeepAlive(p16)
	if r == 0 {
		return 0, false
	}
	iconIdx := int32(uint32(sfi.IIcon) & 0x00FFFFFF)

	tryList := func(iml unsafe.Pointer) uintptr {
		if iml == nil {
			return 0
		}
		var hicon uintptr
		// IImageList::GetIcon is vtable slot 10: HRESULT GetIcon(int i, UINT flags, HICON *picon)
		getHR := com.CallHR(iml, 10, uintptr(iconIdx), uintptr(ildTransparent), uintptr(unsafe.Pointer(&hicon)))
		if !getHR.Failed() && hicon != 0 {
			return hicon
		}
		return 0
	}

	if lists.extraLarge == nil && lists.large == nil && lists.jumbo == nil {
		*lists = acquireSTAImageLists()
	}

	if hiDPI && lists.jumbo != nil {
		if h := tryList(lists.jumbo); h != 0 {
			return h, true
		}
	}
	if h := tryList(lists.extraLarge); h != 0 {
		return h, false
	}
	if h := tryList(lists.large); h != 0 {
		return h, false
	}
	return 0, false
}

// cropAndDownsampleJumbo handles Windows SHIL_JUMBO icons: small legacy 32/48px icons sit in the
// top-left corner of a 256x256 canvas with empty transparent padding, while modern icons fill 256x256.
// We detect non-empty content bounds and box-downsample cleanly to targetPx.
func cropAndDownsampleJumbo(src *image.NRGBA, targetPx int) *image.NRGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= targetPx && h <= targetPx {
		return src
	}
	// Check if content only occupies the top-left 64x64 corner (legacy small icon placed on 256x256 sheet).
	maxX, maxY := 0, 0
	for y := 0; y < h; y++ {
		row := y * src.Stride
		for x := 0; x < w; x++ {
			if src.Pix[row+x*4+3] > 8 {
				if x > maxX {
					maxX = x
				}
				if y > maxY {
					maxY = y
				}
			}
		}
	}
	if maxX == 0 && maxY == 0 {
		return nil
	}
	// If it's a tiny legacy icon parked in top-left of 256x256, crop to its square bounding area first.
	srcW, srcH := w, h
	if maxX < 72 && maxY < 72 {
		side := max(maxX+1, maxY+1)
		if side < 48 {
			side = 48
		}
		srcW, srcH = min(side, w), min(side, h)
	}
	if srcW <= targetPx && srcH <= targetPx {
		out := image.NewNRGBA(image.Rect(0, 0, srcW, srcH))
		for y := 0; y < srcH; y++ {
			copy(out.Pix[y*out.Stride:y*out.Stride+srcW*4], src.Pix[y*src.Stride:y*src.Stride+srcW*4])
		}
		return out
	}

	// Area-average box downsample into targetPx x targetPx (sharp, zero jagged aliasing).
	dst := image.NewNRGBA(image.Rect(0, 0, targetPx, targetPx))
	scaleX := float64(srcW) / float64(targetPx)
	scaleY := float64(srcH) / float64(targetPx)
	for dy := 0; dy < targetPx; dy++ {
		sy0 := int(float64(dy) * scaleY)
		sy1 := int(float64(dy+1)*scaleY + 0.999)
		if sy1 > srcH {
			sy1 = srcH
		}
		if sy1 <= sy0 {
			sy1 = min(sy0+1, srcH)
		}
		for dx := 0; dx < targetPx; dx++ {
			sx0 := int(float64(dx) * scaleX)
			sx1 := int(float64(dx+1)*scaleX + 0.999)
			if sx1 > srcW {
				sx1 = srcW
			}
			if sx1 <= sx0 {
				sx1 = min(sx0+1, srcW)
			}
			var rSum, gSum, bSum, aSum, cnt uint64
			for sy := sy0; sy < sy1; sy++ {
				row := sy * src.Stride
				for sx := sx0; sx < sx1; sx++ {
					off := row + sx*4
					a := uint64(src.Pix[off+3])
					rSum += uint64(src.Pix[off]) * a
					gSum += uint64(src.Pix[off+1]) * a
					bSum += uint64(src.Pix[off+2]) * a
					aSum += a
					cnt++
				}
			}
			doff := dy*dst.Stride + dx*4
			if cnt > 0 && aSum > 0 {
				avgA := uint8(min(255, aSum/cnt))
				dst.Pix[doff] = uint8(min(255, rSum/aSum))
				dst.Pix[doff+1] = uint8(min(255, gSum/aSum))
				dst.Pix[doff+2] = uint8(min(255, bSum/aSum))
				dst.Pix[doff+3] = avgA
			}
		}
	}
	return dst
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
	dc := win.GetDC(0)
	if dc == 0 {
		return nil
	}
	defer win.ReleaseDC(0, dc)

	// Monochrome legacy icon fallback (HbmColor == 0: top half of HbmMask is AND, bottom half is XOR).
	if ii.HbmColor == 0 {
		if ii.HbmMask == 0 {
			return nil
		}
		var bm launcherGDIBitmap
		if n, _, _ := procLauncherGetObjectW.Call(ii.HbmMask, unsafe.Sizeof(bm), uintptr(unsafe.Pointer(&bm))); n == 0 {
			return nil
		}
		w, mh := int(bm.BmWidth), int(bm.BmHeight)
		h := mh / 2
		if w <= 0 || h <= 0 || w > 256 || h > 256 {
			return nil
		}
		var bmi win.BITMAPINFOHEADER
		bmi.BiSize = uint32(unsafe.Sizeof(bmi))
		bmi.BiWidth = int32(w)
		bmi.BiHeight = -int32(mh)
		bmi.BiPlanes = 1
		bmi.BiBitCount = 32
		bmi.BiCompression = win.BI_RGB
		buf := make([]byte, w*mh*4)
		got, _, _ := procLauncherGetDIBits.Call(
			uintptr(dc), ii.HbmMask, 0, uintptr(mh),
			uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&bmi)), 0,
		)
		if got == 0 {
			return nil
		}
		img := image.NewNRGBA(image.Rect(0, 0, w, h))
		xorBase := w * h * 4
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				off := (y*w + x) * 4
				andBit := buf[off] > 128
				xorBit := buf[xorBase+off] > 128
				if !andBit {
					v := uint8(0)
					if xorBit {
						v = 255
					}
					img.Pix[off] = v
					img.Pix[off+1] = v
					img.Pix[off+2] = v
					img.Pix[off+3] = 255
				}
			}
		}
		return img
	}

	var bm launcherGDIBitmap
	if n, _, _ := procLauncherGetObjectW.Call(ii.HbmColor, unsafe.Sizeof(bm), uintptr(unsafe.Pointer(&bm))); n == 0 {
		return nil
	}
	w, h := int(bm.BmWidth), int(bm.BmHeight)
	if w <= 0 || h <= 0 || w > 256 || h > 256 {
		return nil
	}

	var bmi win.BITMAPINFOHEADER
	bmi.BiSize = uint32(unsafe.Sizeof(bmi))
	bmi.BiWidth = int32(w)
	bmi.BiHeight = -int32(h) // top-down DIB
	bmi.BiPlanes = 1
	bmi.BiBitCount = 32
	bmi.BiCompression = win.BI_RGB

	buf := make([]byte, w*h*4)
	got, _, _ := procLauncherGetDIBits.Call(
		uintptr(dc), ii.HbmColor, 0, uintptr(h),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&bmi)), 0,
	)
	if got == 0 {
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
		mgot, _, _ := procLauncherGetDIBits.Call(
			uintptr(dc), ii.HbmMask, 0, uintptr(h),
			uintptr(unsafe.Pointer(&maskBuf[0])), uintptr(unsafe.Pointer(&bmi)), 0,
		)
		if mgot == 0 {
			maskBuf = nil
		}
	}

	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(buf); i += 4 {
		b, g, r, a := buf[i], buf[i+1], buf[i+2], buf[i+3]
		if !hasAlpha {
			if maskBuf != nil && maskBuf[i] > 128 {
				a = 0
			} else {
				a = 255
			}
		}
		img.Pix[i] = r
		img.Pix[i+1] = g
		img.Pix[i+2] = b
		img.Pix[i+3] = a
	}
	return img
}

// loadPreviewThumbnailWithDims decodes a bounded thumbnail with exact straight alpha and
// returns the downscaled *image.NRGBA plus original image width/height (upright after EXIF).
func loadPreviewThumbnailWithDims(path string, maxDim int) (*image.NRGBA, int, int) {
	if maxDim <= 0 {
		maxDim = launcherMaxThumbDim
	}
	st, err := os.Stat(path)
	if err != nil || st.IsDir() || st.Size() <= 0 || st.Size() > 64<<20 {
		return nil, 0, 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	dec, err := imgcodec.DecodeThumbFile(ctx, path, maxDim)
	if err != nil || dec == nil || dec.Width <= 0 || dec.Height <= 0 {
		return nil, 0, 0
	}
	nrgba := dec.ToNRGBA()
	if nrgba == nil {
		return nil, 0, 0
	}
	if dec.Meta.Orientation >= 2 && dec.Meta.Orientation <= 8 {
		nrgba = imgcodec.BakeTransformNRGBA(nrgba, dec.Meta.Orientation, 0, false, false)
	}
	ow, oh := dec.Meta.DisplaySize()
	if ow <= 0 || oh <= 0 {
		ow, oh = nrgba.Bounds().Dx(), nrgba.Bounds().Dy()
	}
	return nrgba, ow, oh
}
