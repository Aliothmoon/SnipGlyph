//go:build windows

package recorder

import (
	"errors"
	"fmt"
	"image"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/simd"
	"SnipGlyph/internal/winapi"
)

// Pure-Go Windows Media Foundation webcam enumeration & live frame reader (CGO_ENABLED=0).
// All COM vtable slot indices are verified against Windows SDK 10.0.26100.0 headers
// (mfreadwrite.h, mfidl.h, mfobjects.h, mfapi.h):
//   - IMFActivate:     slot 13 GetAllocatedString, slot 33 ActivateObject, slot 34 ShutdownObject
//   - IMFMediaSource:  slot 12 Shutdown
//   - IMFSourceReader: slot 6 GetCurrentMediaType, slot 7 SetCurrentMediaType, slot 9 ReadSample
//   - IMFSample:       slot 41 ConvertToContiguousBuffer
//   - IMFMediaBuffer:  slot 3 Lock, slot 4 Unlock

var (
	mfDLL                          = windows.NewLazySystemDLL("mf.dll")
	procMFEnumDeviceSources        = mfDLL.NewProc("MFEnumDeviceSources")
	procMFCreateSourceReaderSource = mfreadwriteDLL.NewProc("MFCreateSourceReaderFromMediaSource")
)

const (
	mfSourceReaderFirstVideoStream = uint32(0xFFFFFFFC)
	mfSourceReaderFlagError        = uint32(0x1)
	mfSourceReaderFlagEndOfStream  = uint32(0x2)
)

var (
	mfDevSourceAttrSourceType           = guid{0xC60AC5FE, 0x252A, 0x478F, [8]byte{0xA0, 0xEF, 0xBC, 0x8F, 0xA5, 0xF7, 0xCA, 0xD3}}
	mfDevSourceAttrSourceTypeVidCapGUID = guid{0x8AC3587A, 0x4AE7, 0x42D8, [8]byte{0x99, 0xE0, 0x0A, 0x60, 0x13, 0xEE, 0xF9, 0x0F}}
	mfDevSourceAttrFriendlyName         = guid{0x60D0E559, 0x52F8, 0x4FA2, [8]byte{0xBB, 0xCE, 0xAC, 0xDB, 0x34, 0xA8, 0xEC, 0x01}}
	mfSourceReaderEnableVideoProcessing = guid{0xFB394F3D, 0xCCF1, 0x42EE, [8]byte{0xBB, 0xB3, 0xF9, 0xB8, 0x45, 0xD5, 0x68, 0x1D}}
	iidIMFMediaSource                   = guid{0x279A808D, 0xAEC7, 0x40C8, [8]byte{0x9C, 0x6B, 0xA6, 0xB4, 0x92, 0xC7, 0x8A, 0x66}}
	// MFVideoFormat_RGB32 = DEFINE_MEDIATYPE_GUID(D3DFMT_X8R8G8B8 = 22 = 0x00000016)
	mfVideoFormatRGB32 = guid{0x00000016, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	// MFVideoFormat_YUY2 = DEFINE_MEDIATYPE_GUID(FCC('YUY2') = 0x32595559)
	mfVideoFormatYUY2 = guid{0x32595559, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
)

// WebcamDevice describes an enumerated Windows video capture device.
type WebcamDevice struct {
	Index int
	Name  string
}

func checkWebcamMFAvailable() error {
	if err := checkMediaFoundationAvailable(); err != nil {
		return err
	}
	if err := procMFEnumDeviceSources.Find(); err != nil {
		return fmt.Errorf("%w (mf.dll!MFEnumDeviceSources: %v)", ErrMediaFoundationUnavailable, err)
	}
	if err := procMFCreateSourceReaderSource.Find(); err != nil {
		return fmt.Errorf("%w (mfreadwrite.dll!MFCreateSourceReaderFromMediaSource: %v)", ErrMediaFoundationUnavailable, err)
	}
	return nil
}

func mfGetUINT32(attr unsafe.Pointer, k *guid) (uint32, error) {
	var v uint32
	hr, _, _ := syscall.SyscallN(vtblMethod(attr, 7), uintptr(attr), uintptr(unsafe.Pointer(k)), uintptr(unsafe.Pointer(&v)))
	if int32(hr) < 0 {
		return 0, fmt.Errorf("GetUINT32 failed: 0x%08x", uint32(hr))
	}
	return v, nil
}

func mfGetUINT64(attr unsafe.Pointer, k *guid) (uint64, error) {
	var v uint64
	hr, _, _ := syscall.SyscallN(vtblMethod(attr, 8), uintptr(attr), uintptr(unsafe.Pointer(k)), uintptr(unsafe.Pointer(&v)))
	if int32(hr) < 0 {
		return 0, fmt.Errorf("GetUINT64 failed: 0x%08x", uint32(hr))
	}
	return v, nil
}

func mfGetGUID(attr unsafe.Pointer, k *guid) (guid, error) {
	var v guid
	hr, _, _ := syscall.SyscallN(vtblMethod(attr, 10), uintptr(attr), uintptr(unsafe.Pointer(k)), uintptr(unsafe.Pointer(&v)))
	if int32(hr) < 0 {
		return guid{}, fmt.Errorf("GetGUID failed: 0x%08x", uint32(hr))
	}
	return v, nil
}

func mfGetAllocatedString(attr unsafe.Pointer, k *guid) string {
	var strPtr *uint16
	var length uint32
	hr, _, _ := syscall.SyscallN(vtblMethod(attr, 13), uintptr(attr), uintptr(unsafe.Pointer(k)), uintptr(unsafe.Pointer(&strPtr)), uintptr(unsafe.Pointer(&length)))
	if int32(hr) < 0 || strPtr == nil {
		return ""
	}
	defer procCoTaskMemFreeA.Call(uintptr(unsafe.Pointer(strPtr)))
	return windows.UTF16PtrToString(strPtr)
}

// EnumerateWebcams returns all attached Windows video capture cameras.
func EnumerateWebcams() ([]WebcamDevice, error) {
	if err := checkWebcamMFAvailable(); err != nil {
		return nil, err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hr, _, _ := winapi.CoInitializeEx.Call(0, coinitMultithreaded)
	if hr == 0 || hr == 1 {
		defer winapi.CoUninitialize.Call()
	}
	hr, _, _ = procMFStartup.Call(mfVersion, mfStartupNoSocket)
	if int32(hr) < 0 {
		return nil, fmt.Errorf("MFStartup failed: 0x%08x", uint32(hr))
	}
	defer procMFShutdown.Call()

	var attrs unsafe.Pointer
	hr, _, _ = procMFCreateAttributes.Call(uintptr(unsafe.Pointer(&attrs)), 1)
	if int32(hr) < 0 || attrs == nil {
		return nil, fmt.Errorf("MFCreateAttributes failed: 0x%08x", uint32(hr))
	}
	defer comRelease(attrs)
	if err := mfSetGUID(attrs, &mfDevSourceAttrSourceType, &mfDevSourceAttrSourceTypeVidCapGUID); err != nil {
		return nil, err
	}

	var activates *unsafe.Pointer
	var count uint32
	hr, _, _ = procMFEnumDeviceSources.Call(uintptr(attrs), uintptr(unsafe.Pointer(&activates)), uintptr(unsafe.Pointer(&count)))
	if int32(hr) < 0 {
		return nil, fmt.Errorf("MFEnumDeviceSources failed: 0x%08x", uint32(hr))
	}
	if count == 0 || activates == nil {
		return nil, nil
	}
	defer procCoTaskMemFreeA.Call(uintptr(unsafe.Pointer(activates)))
	ptrs := unsafe.Slice(activates, count)
	out := make([]WebcamDevice, 0, count)
	for i, act := range ptrs {
		name := mfGetAllocatedString(act, &mfDevSourceAttrFriendlyName)
		if name == "" {
			name = fmt.Sprintf("Camera %d", i+1)
		}
		out = append(out, WebcamDevice{Index: i, Name: name})
		comRelease(act)
	}
	return out, nil
}

// WebcamStream continuously captures live NRGBA frames from a Media Foundation video device.
type WebcamStream struct {
	deviceIndex int
	onFrame     func()
	stopCh      chan struct{}
	doneCh      chan struct{}
	readyCh     chan error

	mu      sync.RWMutex
	latest  *camSlot // the newest frame; switched only under mu's write lock
	seq     atomic.Uint64
	frames  frameRing
}

var (
	webcamCloseMu   sync.Mutex
	webcamCloseWait []<-chan struct{}
)

func waitPendingWebcamCloses() {
	webcamCloseMu.Lock()
	waits := webcamCloseWait
	webcamCloseWait = nil
	webcamCloseMu.Unlock()
	for _, ch := range waits {
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
		}
	}
}

// CloseAsync signals the webcam stream to stop immediately without blocking the caller
// (safe on the UI thread), and registers its shutdown channel so the next OpenWebcamStream
// waits for Media Foundation to release the hardware device first.
func (ws *WebcamStream) CloseAsync() {
	if ws == nil {
		return
	}
	select {
	case <-ws.stopCh:
	default:
		close(ws.stopCh)
	}
	webcamCloseMu.Lock()
	webcamCloseWait = append(webcamCloseWait, ws.doneCh)
	webcamCloseMu.Unlock()
}

// OpenWebcamStream opens the camera at deviceIndex and begins streaming frames asynchronously.
func OpenWebcamStream(deviceIndex int, onFrame func()) (*WebcamStream, error) {
	if err := checkWebcamMFAvailable(); err != nil {
		return nil, err
	}
	waitPendingWebcamCloses()
	ws := &WebcamStream{
		deviceIndex: max(0, deviceIndex),
		onFrame:     onFrame,
		stopCh:      make(chan struct{}),
		doneCh:      make(chan struct{}),
		readyCh:     make(chan error, 1),
	}
	go ws.run()
	select {
	case err := <-ws.readyCh:
		if err != nil {
			<-ws.doneCh
			return nil, err
		}
		return ws, nil
	case <-time.After(4 * time.Second):
		ws.Close()
		return nil, errors.New(i18n.Tr("打开摄像头超时"))
	}
}

// AcquireFrame returns the newest webcam frame (nil before the first one) and a release
// func to call when done reading it; until then the decoder does not reuse its buffer.
func (ws *WebcamStream) AcquireFrame() (*image.NRGBA, func()) {
	if ws == nil {
		return nil, func() {}
	}
	ws.mu.RLock()
	s := ws.latest
	if s != nil {
		s.readers.Add(1)
	}
	ws.mu.RUnlock()
	if s == nil {
		return nil, func() {}
	}
	var once sync.Once
	return s.img, func() { once.Do(func() { s.readers.Add(-1) }) }
}

// camSlot is one reusable frame buffer and how many readers hold it.
type camSlot struct {
	img     *image.NRGBA
	readers atomic.Int32
}

// frameRing hands the decoder a buffer that is neither the newest frame nor held by a
// reader. Readers only ever acquire the newest frame, under the stream's read lock, and the
// newest frame changes only under its write lock, so a slot the decoder picks cannot gain a
// reader while it is written.
type frameRing struct {
	slots [3]camSlot
	next  int
}

// free returns a writable slot, or nil when all are in use (the frame is then dropped).
func (r *frameRing) free(latest *camSlot) *camSlot {
	for i := range r.slots {
		s := &r.slots[(r.next+i)%len(r.slots)]
		if s != latest && s.readers.Load() == 0 {
			r.next = (r.next + i + 1) % len(r.slots)
			return s
		}
	}
	return nil
}

// Close stops webcam capture and waits for Media Foundation resources to shut down cleanly.
func (ws *WebcamStream) Close() {
	if ws == nil {
		return
	}
	select {
	case <-ws.stopCh:
	default:
		close(ws.stopCh)
	}
	<-ws.doneCh
}

func (ws *WebcamStream) signalReady(err error) {
	select {
	case ws.readyCh <- err:
	default:
	}
}

func (ws *WebcamStream) run() {
	defer close(ws.doneCh)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hr, _, _ := winapi.CoInitializeEx.Call(0, coinitMultithreaded)
	if hr == 0 || hr == 1 {
		defer winapi.CoUninitialize.Call()
	}
	hr, _, _ = procMFStartup.Call(mfVersion, mfStartupNoSocket)
	if int32(hr) < 0 {
		ws.signalReady(fmt.Errorf("MFStartup failed: 0x%08x", uint32(hr)))
		return
	}
	defer procMFShutdown.Call()

	var attrs unsafe.Pointer
	hr, _, _ = procMFCreateAttributes.Call(uintptr(unsafe.Pointer(&attrs)), 1)
	if int32(hr) < 0 || attrs == nil {
		ws.signalReady(fmt.Errorf("MFCreateAttributes failed: 0x%08x", uint32(hr)))
		return
	}
	defer comRelease(attrs)
	if err := mfSetGUID(attrs, &mfDevSourceAttrSourceType, &mfDevSourceAttrSourceTypeVidCapGUID); err != nil {
		ws.signalReady(err)
		return
	}

	var activates *unsafe.Pointer
	var count uint32
	hr, _, _ = procMFEnumDeviceSources.Call(uintptr(attrs), uintptr(unsafe.Pointer(&activates)), uintptr(unsafe.Pointer(&count)))
	if int32(hr) < 0 || count == 0 || activates == nil {
		ws.signalReady(errors.New(i18n.Tr("未检测到可用摄像头")))
		return
	}
	ptrs := unsafe.Slice(activates, count)
	idx := ws.deviceIndex
	if idx >= int(count) {
		idx = 0
	}
	var srcPtr unsafe.Pointer
	hr, _, _ = syscall.SyscallN(vtblMethod(ptrs[idx], 33), uintptr(ptrs[idx]), uintptr(unsafe.Pointer(&iidIMFMediaSource)), uintptr(unsafe.Pointer(&srcPtr)))
	for _, p := range ptrs {
		comRelease(p)
	}
	procCoTaskMemFreeA.Call(uintptr(unsafe.Pointer(activates)))
	if int32(hr) < 0 || srcPtr == nil {
		ws.signalReady(fmt.Errorf(i18n.Tr("无法启用摄像头 (0x%08x)"), uint32(hr)))
		return
	}
	defer func() {
		syscall.SyscallN(vtblMethod(srcPtr, 12), uintptr(srcPtr)) // IMFMediaSource::Shutdown
		comRelease(srcPtr)
	}()

	var readerAttrs unsafe.Pointer
	hr, _, _ = procMFCreateAttributes.Call(uintptr(unsafe.Pointer(&readerAttrs)), 1)
	if int32(hr) == 0 && readerAttrs != nil {
		defer comRelease(readerAttrs)
		_ = mfSetUINT32(readerAttrs, &mfSourceReaderEnableVideoProcessing, 1)
	}

	var readerPtr unsafe.Pointer
	hr, _, _ = procMFCreateSourceReaderSource.Call(uintptr(srcPtr), uintptr(readerAttrs), uintptr(unsafe.Pointer(&readerPtr)))
	if int32(hr) < 0 || readerPtr == nil {
		ws.signalReady(fmt.Errorf(i18n.Tr("创建摄像头读取器失败 (0x%08x)"), uint32(hr)))
		return
	}
	defer comRelease(readerPtr)

	// Request MFVideoFormat_RGB32 so Media Foundation's video processor handles MJPG/YUY2/NV12.
	var reqType unsafe.Pointer
	if hr, _, _ = procMFCreateMediaType.Call(uintptr(unsafe.Pointer(&reqType))); int32(hr) == 0 && reqType != nil {
		_ = mfSetGUID(reqType, &mfMTMajorType, &mfMediaTypeVideo)
		_ = mfSetGUID(reqType, &mfMTSubtype, &mfVideoFormatRGB32)
		syscall.SyscallN(vtblMethod(readerPtr, 7), uintptr(readerPtr), uintptr(mfSourceReaderFirstVideoStream), 0, uintptr(reqType))
		comRelease(reqType)
	}

	readMediaFormat := func() (w, h, stride int, sub guid) {
		var curType unsafe.Pointer
		hr, _, _ := syscall.SyscallN(vtblMethod(readerPtr, 6), uintptr(readerPtr), uintptr(mfSourceReaderFirstVideoStream), uintptr(unsafe.Pointer(&curType)))
		if int32(hr) < 0 || curType == nil {
			return 0, 0, 0, guid{}
		}
		defer comRelease(curType)
		if fs, err := mfGetUINT64(curType, &mfMTFrameSize); err == nil {
			w = int(fs >> 32)
			h = int(uint32(fs))
		}
		sub, _ = mfGetGUID(curType, &mfMTSubtype)
		if st, err := mfGetUINT32(curType, &mfMTDefaultStride); err == nil {
			stride = int(int32(st))
		}
		if stride == 0 {
			switch sub {
			case mfVideoFormatRGB32:
				stride = w * 4
			case mfVideoFormatYUY2:
				stride = w * 2
			case mfVideoFormatNV12:
				stride = w
			default:
				stride = w * 4
			}
		}
		return w, h, stride, sub
	}

	width, height, stride, sub := readMediaFormat()
	if width <= 0 || height <= 0 {
		ws.signalReady(errors.New(i18n.Tr("读取摄像头分辨率失败")))
		return
	}
	ws.signalReady(nil)

	for {
		select {
		case <-ws.stopCh:
			return
		default:
		}
		var streamIdx, streamFlags uint32
		var ts int64
		var samplePtr unsafe.Pointer
		hr, _, _ = syscall.SyscallN(
			vtblMethod(readerPtr, 9), // IMFSourceReader::ReadSample
			uintptr(readerPtr),
			uintptr(mfSourceReaderFirstVideoStream),
			0,
			uintptr(unsafe.Pointer(&streamIdx)),
			uintptr(unsafe.Pointer(&streamFlags)),
			uintptr(unsafe.Pointer(&ts)),
			uintptr(unsafe.Pointer(&samplePtr)),
		)
		if int32(hr) < 0 || streamFlags&(mfSourceReaderFlagError|mfSourceReaderFlagEndOfStream) != 0 {
			if samplePtr != nil {
				comRelease(samplePtr)
			}
			time.Sleep(30 * time.Millisecond)
			continue
		}
		if streamFlags&0x20 != 0 { // MF_SOURCE_READERF_CURRENTMEDIATYPECHANGED
			if nw, nh, ns, nsub := readMediaFormat(); nw > 0 && nh > 0 {
				width, height, stride, sub = nw, nh, ns, nsub
			}
		}
		if samplePtr == nil {
			time.Sleep(10 * time.Millisecond)
			continue
		}

		var bufPtr unsafe.Pointer
		hr, _, _ = syscall.SyscallN(vtblMethod(samplePtr, 41), uintptr(samplePtr), uintptr(unsafe.Pointer(&bufPtr)))
		comRelease(samplePtr)
		if int32(hr) < 0 || bufPtr == nil {
			continue
		}
		var dataPtr *byte
		var maxLen, curLen uint32
		hr, _, _ = syscall.SyscallN(vtblMethod(bufPtr, 3), uintptr(bufPtr), uintptr(unsafe.Pointer(&dataPtr)), uintptr(unsafe.Pointer(&maxLen)), uintptr(unsafe.Pointer(&curLen)))
		if int32(hr) >= 0 && dataPtr != nil && curLen > 0 {
			raw := unsafe.Slice(dataPtr, curLen)
			var img *image.NRGBA
			slot := ws.frames.free(ws.latest) // ws.latest is only written on this goroutine
			if slot != nil {
				switch sub {
				case mfVideoFormatYUY2:
					img = yuy2ToNRGBAInto(slot.img, raw, width, height, stride)
				case mfVideoFormatNV12:
					img = nv12ToNRGBAInto(slot.img, raw, width, height, stride)
				default:
					img = bgrxToNRGBAInto(slot.img, raw, width, height, stride)
				}
			}
			if img != nil {
				slot.img = img
				ws.mu.Lock()
				ws.latest = slot
				ws.mu.Unlock()
				ws.seq.Add(1)
				if ws.onFrame != nil {
					ws.onFrame()
				}
			}
			syscall.SyscallN(vtblMethod(bufPtr, 4), uintptr(bufPtr)) // Unlock
		}
		comRelease(bufPtr)
	}
}

// bgrxToNRGBA decodes Media Foundation RGB32 (BGRX, positive top-down or negative bottom-up stride) to NRGBA.
func bgrxToNRGBA(src []byte, w, h, stride int) *image.NRGBA {
	return bgrxToNRGBAInto(nil, src, w, h, stride)
}

func bgrxToNRGBAInto(dst *image.NRGBA, src []byte, w, h, stride int) *image.NRGBA {
	if w <= 0 || h <= 0 {
		return nil
	}
	absStride := stride
	bottomUp := false
	if absStride < 0 {
		bottomUp = true
		absStride = -absStride
	}
	if absStride < w*4 {
		absStride = w * 4
	}
	if len(src) < absStride*h {
		return nil
	}
	if dst == nil || dst.Rect.Dx() != w || dst.Rect.Dy() != h || dst.Rect.Min.X != 0 || dst.Rect.Min.Y != 0 {
		dst = image.NewNRGBA(image.Rect(0, 0, w, h))
	}
	if !bottomUp {
		simd.SwizzleBGRADims(dst.Pix, dst.Stride, src, absStride, w, h, true)
		return dst
	}
	rowBytes := w * 4
	for y := 0; y < h; y++ {
		sOff := (h - 1 - y) * absStride
		dOff := y * dst.Stride
		simd.SwizzleBGRA(dst.Pix[dOff:dOff+rowBytes], src[sOff:sOff+rowBytes], true)
	}
	return dst
}

func yuvToRGB(y, u, v int) (r, g, b uint8) {
	c := y - 16
	if c < 0 {
		c = 0
	}
	d := u - 128
	e := v - 128
	rr := (298*c + 409*e + 128) >> 8
	gg := (298*c - 100*d - 208*e + 128) >> 8
	bb := (298*c + 516*d + 128) >> 8
	return clampByte(rr), clampByte(gg), clampByte(bb)
}

func clampByte(v int) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

// yuy2ToNRGBA converts packed YUY2 (Y0 U Y1 V) webcam frames into NRGBA.
func yuy2ToNRGBA(src []byte, w, h, stride int) *image.NRGBA {
	return yuy2ToNRGBAInto(nil, src, w, h, stride)
}

func yuy2ToNRGBAInto(dst *image.NRGBA, src []byte, w, h, stride int) *image.NRGBA {
	if w <= 0 || h <= 0 {
		return nil
	}
	if stride < 0 {
		stride = -stride
	}
	if stride < w*2 {
		stride = w * 2
	}
	if len(src) < stride*h {
		return nil
	}
	if dst == nil || dst.Rect.Dx() != w || dst.Rect.Dy() != h || dst.Rect.Min.X != 0 || dst.Rect.Min.Y != 0 {
		dst = image.NewNRGBA(image.Rect(0, 0, w, h))
	}
	for y := 0; y < h; y++ {
		sRow := y * stride
		dRow := y * dst.Stride
		for x := 0; x+1 < w; x += 2 {
			so := sRow + x*2
			y0, u, y1, v := int(src[so]), int(src[so+1]), int(src[so+2]), int(src[so+3])
			r0, g0, b0 := yuvToRGB(y0, u, v)
			r1, g1, b1 := yuvToRGB(y1, u, v)
			do := dRow + x*4
			dst.Pix[do], dst.Pix[do+1], dst.Pix[do+2], dst.Pix[do+3] = r0, g0, b0, 255
			dst.Pix[do+4], dst.Pix[do+5], dst.Pix[do+6], dst.Pix[do+7] = r1, g1, b1, 255
		}
	}
	return dst
}

// nv12ToNRGBA converts semi-planar NV12 webcam frames into NRGBA.
func nv12ToNRGBA(src []byte, w, h, stride int) *image.NRGBA {
	return nv12ToNRGBAInto(nil, src, w, h, stride)
}

func nv12ToNRGBAInto(dst *image.NRGBA, src []byte, w, h, stride int) *image.NRGBA {
	if w <= 0 || h <= 0 {
		return nil
	}
	if stride < 0 {
		stride = -stride
	}
	if stride < w {
		stride = w
	}
	uvBase := stride * h
	if len(src) < uvBase+stride*((h+1)/2) {
		return nil
	}
	if dst == nil || dst.Rect.Dx() != w || dst.Rect.Dy() != h || dst.Rect.Min.X != 0 || dst.Rect.Min.Y != 0 {
		dst = image.NewNRGBA(image.Rect(0, 0, w, h))
	}
	for y := 0; y < h; y++ {
		yRow := y * stride
		uvRow := uvBase + (y/2)*stride
		dRow := y * dst.Stride
		for x := 0; x < w; x++ {
			yv := int(src[yRow+x])
			uvo := uvRow + min(stride-2, x&^1)
			if uvo < 0 || uvo+1 >= len(src) {
				continue
			}
			u, v := int(src[uvo]), int(src[uvo+1])
			r, g, b := yuvToRGB(yv, u, v)
			do := dRow + x*4
			dst.Pix[do], dst.Pix[do+1], dst.Pix[do+2], dst.Pix[do+3] = r, g, b, 255
		}
	}
	return dst
}
