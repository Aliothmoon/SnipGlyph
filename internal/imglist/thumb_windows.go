//go:build windows

package imglist

import (
	"container/heap"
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

// SIIGBF_THUMBNAILONLY, verified against ShObjIdl_core.h: a thumbnail or nothing,
// never the file type's icon.
const siigbfThumbnailOnly = 0x00000008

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
				req.reply <- fetchShellThumb(req.path, req.dim)
			}
		}()
	})
}

// shellThumb asks Windows for path's thumbnail, on the one STA thread that talks
// to the shell. Windows makes thumbnails one at a time (tens of milliseconds each
// when not cached), so this is only for files our own decoders can't read.
func shellThumb(path string, dim int) *imgcodec.DecodedImage {
	ensureShellThumbWorker()
	rep := make(chan *imgcodec.DecodedImage, 1)
	shellThumbCh <- shellThumbReq{path: path, dim: dim, reply: rep}
	return <-rep
}

// fetchShellThumb gets path's thumbnail from IShellItemImageFactory, from
// Explorer's thumbnail cache or made by the file type's thumbnail provider.
func fetchShellThumb(path string, dim int) *imgcodec.DecodedImage {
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
	// IShellItemImageFactory::GetImage (slot 3)
	r := com.CallHR(unsafe.Add(unsafe.Pointer(nil), factory), 3, szPacked, siigbfThumbnailOnly, uintptr(unsafe.Pointer(&hbmp)))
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

// thumbJob is a queued (or in-progress) thumbnail decode. Jobs asked for in the
// latest round go first, and within a round the lowest rank does.
type thumbJob struct {
	ent     Entry
	round   uint64
	rank    int
	onReady func()
	heapIdx int // -1 once a worker has taken it
}

type thumbQueue []*thumbJob

func (q thumbQueue) Len() int { return len(q) }
func (q thumbQueue) Less(i, j int) bool {
	if q[i].round != q[j].round {
		return q[i].round > q[j].round
	}
	return q[i].rank < q[j].rank
}
func (q thumbQueue) Swap(i, j int) {
	q[i], q[j] = q[j], q[i]
	q[i].heapIdx = i
	q[j].heapIdx = j
}
func (q *thumbQueue) Push(x any) {
	j := x.(*thumbJob)
	j.heapIdx = len(*q)
	*q = append(*q, j)
}
func (q *thumbQueue) Pop() any {
	old := *q
	j := old[len(old)-1]
	old[len(old)-1] = nil
	*q = old[:len(old)-1]
	j.heapIdx = -1
	return j
}

// prefetchRank puts every prefetch behind every thumbnail on screen.
const prefetchRank = 1 << 30

// thumbWorkerCount is how many thumbnails decode at once: half the cores, at
// least two and at most eight (each holds a full-size file in memory meanwhile).
func thumbWorkerCount() int {
	return min(8, max(2, runtime.NumCPU()/2))
}

// ThumbCache provides a virtualized thumbnail pipeline for the filmstrip and grid:
// an in-memory LRU of decoded thumbnails and their GPU bitmaps, fed by a pool of
// workers that decode capped thumbnails (imgcodec), falling back to the Windows
// thumbnail for files the decoders can't read.
//
// Requests are prioritized per round: the caller starts a round each frame
// (BeginRound) and asks again for everything it still wants, so jobs that were not
// asked for again (scrolled out of view) are dropped instead of decoded.
type ThumbCache struct {
	mu         sync.Mutex
	work       *sync.Cond // signalled when a job is queued or the cache closes
	maxEntries int
	thumbDim   int
	clock      uint64
	items      map[string]*thumbItem
	pending    map[string]*thumbJob // queued or being decoded
	queue      thumbQueue
	round      uint64
	roundKeys  int // thumbnails asked for in this round
	workers    int
	staleBmps  []*com.ID2D1Bitmap1 // Evicted GPU bitmaps queued for UI-thread-only D2D1 release
	closed     bool
}

func NewThumbCache(thumbDim, maxEntries int) *ThumbCache {
	if thumbDim < 48 {
		thumbDim = 128
	}
	if maxEntries < 32 {
		maxEntries = 192
	}
	tc := &ThumbCache{
		maxEntries: maxEntries,
		thumbDim:   thumbDim,
		items:      make(map[string]*thumbItem, maxEntries),
		pending:    make(map[string]*thumbJob, 32),
	}
	tc.work = sync.NewCond(&tc.mu)
	return tc
}

// BeginRound starts a new round of requests (call once per frame, before the
// frame's GetOrRequest and Prefetch calls). Queued jobs that the frame doesn't
// ask for again are dropped.
func (tc *ThumbCache) BeginRound() {
	if tc == nil {
		return
	}
	tc.mu.Lock()
	tc.round++
	tc.roundKeys = 0
	tc.mu.Unlock()
}

// GetOrRequest returns the GPU bitmap for entry if already cached, or queues an
// async decode, the lower rank the sooner (rank by distance from what the user is
// looking at). Must be called on the UI thread when surf is non-nil.
func (tc *ThumbCache) GetOrRequest(surf *gfx.Surface, ent Entry, rank int, onReady func()) *com.ID2D1Bitmap1 {
	if tc == nil || ent.Key == "" {
		return nil
	}
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if tc.closed {
		return nil
	}
	if surf != nil && len(tc.staleBmps) > 0 {
		tc.drainStaleBmpsLocked()
	}
	tc.roundKeys++
	it, ok := tc.items[ent.Key]
	if !ok {
		tc.requestLocked(ent, max(0, min(rank, prefetchRank-1)), onReady)
		return nil
	}
	tc.clock++
	it.lastUse = tc.clock
	if surf == nil {
		return it.bmp
	}
	ep := surf.Device().Epoch()
	if it.bmp != nil && it.epoch != ep {
		com.Release(&it.bmp)
	}
	if it.bmp == nil && it.img != nil && len(it.img.PremulBGRA) > 0 {
		if bmp, err := surf.NewBitmapFromPremulBGRA(it.img.Width, it.img.Height, it.img.PremulBGRA); err == nil {
			it.bmp = bmp
			it.epoch = ep
		}
	}
	return it.bmp
}

// Ready reports whether key's thumbnail has been decoded.
func (tc *ThumbCache) Ready(key string) bool {
	if tc == nil {
		return false
	}
	tc.mu.Lock()
	defer tc.mu.Unlock()
	_, ok := tc.items[key]
	return ok
}

// Prefetch queues entry's thumbnail behind everything on screen, d being its
// distance past the visible ones. Being off screen, it brings no onReady call
// (unless it shows up on screen while queued). It returns false once the round
// has asked for as many thumbnails as the cache can keep without evicting ones
// still wanted, and the caller should stop.
func (tc *ThumbCache) Prefetch(ent Entry, d int) bool {
	if tc == nil || ent.Key == "" {
		return false
	}
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if tc.closed || tc.roundKeys >= tc.maxEntries*3/4 {
		return false
	}
	tc.roundKeys++
	if it, ok := tc.items[ent.Key]; ok {
		tc.clock++
		it.lastUse = tc.clock
		return true
	}
	tc.requestLocked(ent, prefetchRank+max(0, d), nil)
	return true
}

func (tc *ThumbCache) requestLocked(ent Entry, rank int, onReady func()) {
	if j, ok := tc.pending[ent.Key]; ok {
		if j.heapIdx >= 0 && (j.round != tc.round || rank < j.rank) {
			j.round, j.rank = tc.round, rank
			heap.Fix(&tc.queue, j.heapIdx)
		}
		if onReady != nil {
			j.onReady = onReady
		}
		return
	}
	j := &thumbJob{ent: ent, round: tc.round, rank: rank, onReady: onReady}
	tc.pending[ent.Key] = j
	heap.Push(&tc.queue, j)
	if tc.workers < thumbWorkerCount() {
		tc.workers++
		go tc.worker()
	}
	tc.work.Signal()
}

func (tc *ThumbCache) worker() {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	for {
		for !tc.closed && len(tc.queue) == 0 {
			tc.work.Wait()
		}
		if tc.closed {
			return
		}
		j := heap.Pop(&tc.queue).(*thumbJob)
		if j.round < tc.round {
			// Not asked for again since: scrolled away, or no longer shown.
			delete(tc.pending, j.ent.Key)
			continue
		}
		dim := tc.thumbDim
		tc.mu.Unlock()
		decoded := loadThumb(j.ent, dim)
		tc.mu.Lock()
		if tc.pending[j.ent.Key] != j {
			continue // invalidated while decoding
		}
		delete(tc.pending, j.ent.Key)
		if tc.closed {
			return
		}
		if decoded == nil {
			continue
		}
		tc.clock++
		tc.items[j.ent.Key] = &thumbItem{key: j.ent.Key, img: decoded, lastUse: tc.clock}
		tc.evictLocked()
		if onReady := j.onReady; onReady != nil {
			tc.mu.Unlock()
			onReady()
			tc.mu.Lock()
		}
	}
}

// loadThumb decodes ent's thumbnail, upright and no larger than dim.
func loadThumb(ent Entry, dim int) *imgcodec.DecodedImage {
	var decoded *imgcodec.DecodedImage
	if ent.Path != "" {
		if d, err := imgcodec.DecodeThumbFile(context.Background(), ent.Path, dim); err == nil {
			decoded = d
		} else {
			// Our decoders can't read it: let Windows (a codec pack, say) try.
			decoded = shellThumb(ent.Path, dim)
		}
	} else if ent.Load != nil {
		if d, err := ent.Load(); err == nil && d != nil {
			decoded = capThumbBGRA(d, dim)
		}
	}
	return uprightThumb(decoded)
}

// uprightThumb applies the image's EXIF orientation to its pixels, which the
// filmstrip and grid draw as they are.
func uprightThumb(d *imgcodec.DecodedImage) *imgcodec.DecodedImage {
	if d == nil {
		return nil
	}
	o := d.Meta.Orientation
	if o < 2 || o > 8 {
		return d
	}
	up := imgcodec.FromNRGBA(imgcodec.BakeTransformNRGBA(d.ToNRGBA(), o, 0, false, false))
	if up == nil {
		return d
	}
	up.Meta = d.Meta
	up.Meta.Orientation = 1
	return up
}

func (tc *ThumbCache) drainStaleBmpsLocked() {
	for i := range tc.staleBmps {
		com.Release(&tc.staleBmps[i])
	}
	tc.staleBmps = tc.staleBmps[:0]
}

// Invalidate drops a cached thumbnail, and any decode of it under way. Any
// associated D2D1 bitmap is queued for UI-thread release.
func (tc *ThumbCache) Invalidate(key string) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if j, ok := tc.pending[key]; ok {
		if j.heapIdx >= 0 {
			heap.Remove(&tc.queue, j.heapIdx)
		}
		delete(tc.pending, key)
	}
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
	tc.work.Broadcast()
	for _, j := range tc.queue {
		j.heapIdx = -1
	}
	tc.queue = nil
	clear(tc.pending)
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
