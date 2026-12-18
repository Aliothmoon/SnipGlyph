//go:build windows

package imgcodec

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/winapi"
)

// Exact WIC CLSIDs, IIDs, and PixelFormat GUIDs verified against wincodec.h.
var (
	clsidWICImagingFactory2 = com.GUID{Data1: 0x317d06e8, Data2: 0x5f24, Data3: 0x433d, Data4: [8]byte{0xbd, 0xf7, 0x79, 0xce, 0x68, 0xd8, 0xab, 0xc2}}
	clsidWICImagingFactory  = com.GUID{Data1: 0xcacaf262, Data2: 0x9370, Data3: 0x4615, Data4: [8]byte{0xa1, 0x3b, 0x9f, 0x55, 0x39, 0xda, 0x4c, 0x0a}}
	iidIWICImagingFactory   = com.GUID{Data1: 0xec5ec8a9, Data2: 0xc395, Data3: 0x4314, Data4: [8]byte{0x9c, 0x77, 0x54, 0xd7, 0xa9, 0x35, 0xff, 0x70}}

	guidWICPixelFormat32bppPBGRA = com.GUID{Data1: 0x6fddc324, Data2: 0x4e03, Data3: 0x4bfe, Data4: [8]byte{0xb1, 0x85, 0x3d, 0x77, 0x76, 0x8d, 0xc9, 0x10}}
)

const (
	clsctxInprocServer                 = 0x1
	coinitMultithreaded                = 0x0
	wicDecodeMetadataCacheOnDemand     = 0x0
	wicBitmapDitherTypeNone            = 0x0
	wicBitmapPaletteTypeCustom         = 0x0
	wicBitmapInterpolationModeFant     = 0x3
	wicColorContextProfile             = 0x1
	maxWICPixels                   int = 200_000_000
)

type iwicImagingFactory struct{ com.IUnknown }
type iwicStream struct{ com.IUnknown }
type iwicBitmapDecoder struct{ com.IUnknown }
type iwicBitmapSource struct{ com.IUnknown }
type iwicBitmapFrameDecode struct{ iwicBitmapSource }
type iwicFormatConverter struct{ iwicBitmapSource }
type iwicBitmapScaler struct{ iwicBitmapSource }
type iwicColorContext struct{ com.IUnknown }
type iwicMetadataQueryReader struct{ com.IUnknown }

type wicJob struct {
	ctx      context.Context
	data     []byte
	maxDim   int
	frameIdx int
	thumb    bool
	reply    chan wicReply
}

type wicReply struct {
	img *DecodedImage
	err error
}

var (
	wicOnce  sync.Once
	wicQueue chan wicJob
)

func ensureWICPool() {
	wicOnce.Do(func() {
		wicQueue = make(chan wicJob, 16)
		// Enough for the viewer's thumbnail workers to decode side by side.
		workers := min(8, max(2, runtime.NumCPU()/2))
		for i := 0; i < workers; i++ {
			go runWICWorker(wicQueue)
		}
	})
}

func runWICWorker(ch <-chan wicJob) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// Initialize COM MTA once on this pinned worker OS thread.
	hr, _, _ := winapi.CoInitializeEx.Call(0, coinitMultithreaded)
	if int32(hr) >= 0 {
		defer winapi.CoUninitialize.Call()
	}

	var factory *iwicImagingFactory
	createFactory := func() (*iwicImagingFactory, error) {
		var f *iwicImagingFactory
		r1, _, _ := winapi.CoCreateInstance.Call(
			uintptr(unsafe.Pointer(&clsidWICImagingFactory2)),
			0,
			clsctxInprocServer,
			uintptr(unsafe.Pointer(&iidIWICImagingFactory)),
			uintptr(unsafe.Pointer(&f)),
		)
		if com.HRESULT(r1).Failed() || f == nil {
			r1, _, _ = winapi.CoCreateInstance.Call(
				uintptr(unsafe.Pointer(&clsidWICImagingFactory)),
				0,
				clsctxInprocServer,
				uintptr(unsafe.Pointer(&iidIWICImagingFactory)),
				uintptr(unsafe.Pointer(&f)),
			)
			if com.HRESULT(r1).Failed() || f == nil {
				return nil, com.HRESULT(r1).Err("CoCreateInstance(WICImagingFactory)")
			}
		}
		return f, nil
	}

	for job := range ch {
		if job.ctx != nil && job.ctx.Err() != nil {
			job.reply <- wicReply{err: job.ctx.Err()}
			continue
		}
		if factory == nil {
			var err error
			factory, err = createFactory()
			if err != nil {
				job.reply <- wicReply{err: err}
				continue
			}
		}
		img, err := decodeWICOnThread(factory, job.data, job.maxDim, job.frameIdx, job.thumb)
		job.reply <- wicReply{img: img, err: err}
	}
	com.Release(&factory)
}

// DecodeWICBytes decodes encoded bytes via Windows Imaging Component on an MTA worker thread
// using IWICStream::InitializeFromMemory (never locks disk files).
func DecodeWICBytes(ctx context.Context, data []byte, maxDim, frameIdx int) (*DecodedImage, error) {
	if len(data) == 0 {
		return nil, errors.New("empty wic bytes")
	}
	ensureWICPool()
	rep := make(chan wicReply, 1)
	job := wicJob{ctx: ctx, data: data, maxDim: maxDim, frameIdx: frameIdx, reply: rep}
	if ctx != nil {
		select {
		case wicQueue <- job:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		select {
		case r := <-rep:
			return r.img, r.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	wicQueue <- job
	r := <-rep
	return r.img, r.err
}

// DecodeWICThumbBytes attempts WIC's fast embedded GetThumbnail path before falling back to scaled frame decode.
func DecodeWICThumbBytes(ctx context.Context, data []byte, maxDim int) (*DecodedImage, error) {
	if len(data) == 0 {
		return nil, errors.New("empty wic bytes")
	}
	ensureWICPool()
	rep := make(chan wicReply, 1)
	job := wicJob{ctx: ctx, data: data, maxDim: maxDim, thumb: true, reply: rep}
	if ctx != nil {
		select {
		case wicQueue <- job:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		select {
		case r := <-rep:
			return r.img, r.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	wicQueue <- job
	r := <-rep
	return r.img, r.err
}

func decodeWICOnThread(factory *iwicImagingFactory, data []byte, maxDim, frameIdx int, thumbOnly bool) (*DecodedImage, error) {
	// 1. IWICImagingFactory::CreateStream (slot 14)
	var stream *iwicStream
	hr := com.CallHR(unsafe.Pointer(factory), 14, uintptr(unsafe.Pointer(&stream)))
	if hr.Failed() || stream == nil {
		return nil, hr.Err("WIC.CreateStream")
	}
	defer com.Release(&stream)

	// 2. IWICStream::InitializeFromMemory (slot 16)
	hr = com.CallHR(unsafe.Pointer(stream), 16, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)))
	runtime.KeepAlive(data)
	if hr.Failed() {
		return nil, hr.Err("WIC.InitializeFromMemory")
	}

	// 3. IWICImagingFactory::CreateDecoderFromStream (slot 4)
	var decoder *iwicBitmapDecoder
	hr = com.CallHR(
		unsafe.Pointer(factory), 4,
		uintptr(unsafe.Pointer(stream)),
		0, // pguidVendor = NULL
		wicDecodeMetadataCacheOnDemand,
		uintptr(unsafe.Pointer(&decoder)),
	)
	if hr.Failed() || decoder == nil {
		return nil, hr.Err("WIC.CreateDecoderFromStream")
	}
	defer com.Release(&decoder)

	// 4. GetFrameCount (slot 12)
	var frameCount uint32 = 1
	com.CallHR(unsafe.Pointer(decoder), 12, uintptr(unsafe.Pointer(&frameCount)))
	if frameCount == 0 {
		frameCount = 1
	}
	idx := frameIdx
	if idx < 0 {
		idx = 0
	}
	if uint32(idx) >= frameCount {
		idx = int(frameCount - 1)
	}

	// 5. GetFrame (slot 13)
	var frame *iwicBitmapFrameDecode
	hr = com.CallHR(unsafe.Pointer(decoder), 13, uintptr(idx), uintptr(unsafe.Pointer(&frame)))
	if hr.Failed() || frame == nil {
		return nil, hr.Err("WIC.GetFrame")
	}
	defer com.Release(&frame)

	orient := readWICOrientation(frame)
	icc := readWICColorProfile(factory, frame)

	var src *iwicBitmapSource
	if thumbOnly {
		// Try IWICBitmapFrameDecode::GetThumbnail (slot 10) then IWICBitmapDecoder::GetThumbnail (slot 11)
		var thumb *iwicBitmapSource
		if thr := com.CallHR(unsafe.Pointer(frame), 10, uintptr(unsafe.Pointer(&thumb))); !thr.Failed() && thumb != nil {
			src = thumb
			defer com.Release(&thumb)
		} else if thr2 := com.CallHR(unsafe.Pointer(decoder), 11, uintptr(unsafe.Pointer(&thumb))); !thr2.Failed() && thumb != nil {
			src = thumb
			defer com.Release(&thumb)
		} else {
			return nil, errors.New("no wic embedded thumbnail")
		}
	} else {
		src = &frame.iwicBitmapSource
	}

	// 6. GetSize (IWICBitmapSource slot 3)
	var w, h uint32
	hr = com.CallHR(unsafe.Pointer(src), 3, uintptr(unsafe.Pointer(&w)), uintptr(unsafe.Pointer(&h)))
	if hr.Failed() || w == 0 || h == 0 {
		return nil, fmt.Errorf("WIC.GetSize failed: %v (%dx%d)", hr, w, h)
	}
	if int64(w)*int64(h) > int64(maxWICPixels) {
		return nil, fmt.Errorf("WIC image exceeds pixel cap (%dx%d)", w, h)
	}

	activeSrc := src
	outW, outH := int(w), int(h)

	// 7. Optional Fant downscale via IWICBitmapScaler (Factory slot 11, Scaler::Initialize slot 8)
	if maxDim > 0 && (outW > maxDim || outH > maxDim) {
		scale := math.Min(float64(maxDim)/float64(outW), float64(maxDim)/float64(outH))
		tw := max(1, int(math.Round(float64(outW)*scale)))
		th := max(1, int(math.Round(float64(outH)*scale)))
		var scaler *iwicBitmapScaler
		if shr := com.CallHR(unsafe.Pointer(factory), 11, uintptr(unsafe.Pointer(&scaler))); !shr.Failed() && scaler != nil {
			defer com.Release(&scaler)
			if ihr := com.CallHR(
				unsafe.Pointer(scaler), 8,
				uintptr(unsafe.Pointer(activeSrc)),
				uintptr(tw),
				uintptr(th),
				wicBitmapInterpolationModeFant,
			); !ihr.Failed() {
				activeSrc = &scaler.iwicBitmapSource
				outW, outH = tw, th
			}
		}
	}

	// 8. Convert directly to Direct2D native GUID_WICPixelFormat32bppPBGRA (Factory slot 10, Converter::Initialize slot 8)
	var conv *iwicFormatConverter
	hr = com.CallHR(unsafe.Pointer(factory), 10, uintptr(unsafe.Pointer(&conv)))
	if hr.Failed() || conv == nil {
		return nil, hr.Err("WIC.CreateFormatConverter")
	}
	defer com.Release(&conv)

	hr = com.CallHR(
		unsafe.Pointer(conv), 8,
		uintptr(unsafe.Pointer(activeSrc)),
		uintptr(unsafe.Pointer(&guidWICPixelFormat32bppPBGRA)),
		wicBitmapDitherTypeNone,
		0, // pIPalette
		0, // alphaThresholdPercent (0.0 float64 bits == 0)
		wicBitmapPaletteTypeCustom,
	)
	if hr.Failed() {
		return nil, hr.Err("WIC.FormatConverter.Initialize")
	}

	// 9. CopyPixels (IWICBitmapSource slot 7)
	stride := outW * 4
	buf := make([]byte, stride*outH)
	hr = com.CallHR(
		unsafe.Pointer(conv), 7,
		0, // prc = NULL (full rect)
		uintptr(stride),
		uintptr(len(buf)),
		uintptr(unsafe.Pointer(&buf[0])),
	)
	runtime.KeepAlive(data)
	if hr.Failed() {
		return nil, hr.Err("WIC.CopyPixels")
	}

	kind := MediaStatic
	if frameCount > 1 {
		kind = MediaMultiPage
	}
	return &DecodedImage{
		Width:      outW,
		Height:     outH,
		Stride:     stride,
		PremulBGRA: buf,
		Meta: Meta{
			Width:        int(w),
			Height:       int(h),
			Kind:         kind,
			FrameCount:   int(frameCount),
			Orientation:  orient,
			BitsPerPixel: 32,
			HasAlpha:     true,
			Format:       "WIC",
			ICCProfile:   icc,
		},
	}, nil
}

// propVariant matches Win64 PROPVARIANT (24 bytes) for VT_UI2 EXIF Orientation queries.
type propVariant struct {
	vt   uint16
	res1 uint16
	res2 uint16
	res3 uint16
	val  uint64
	pad  uint64
}

func readWICOrientation(frame *iwicBitmapFrameDecode) uint8 {
	var qr *iwicMetadataQueryReader
	// IWICBitmapFrameDecode::GetMetadataQueryReader (slot 8)
	if hr := com.CallHR(unsafe.Pointer(frame), 8, uintptr(unsafe.Pointer(&qr))); hr.Failed() || qr == nil {
		return 1
	}
	defer com.Release(&qr)

	paths := []string{"/app1/ifd/{ushort=274}", "/ifd/{ushort=274}", "System.Photo.Orientation"}
	for _, p := range paths {
		wp, err := windows.UTF16PtrFromString(p)
		if err != nil {
			continue
		}
		var pv propVariant
		// IWICMetadataQueryReader::GetMetadataByName (slot 5)
		if hr := com.CallHR(unsafe.Pointer(qr), 5, uintptr(unsafe.Pointer(wp)), uintptr(unsafe.Pointer(&pv))); !hr.Failed() {
			// VT_UI2 = 18, VT_UI4 = 19, VT_I2 = 2, VT_I4 = 3
			if pv.vt == 18 || pv.vt == 19 || pv.vt == 2 || pv.vt == 3 {
				v := uint8(pv.val & 0xFFFF)
				if v >= 1 && v <= 8 {
					return v
				}
			}
		}
	}
	return 1
}

func readWICColorProfile(factory *iwicImagingFactory, frame *iwicBitmapFrameDecode) []byte {
	var cc *iwicColorContext
	// IWICImagingFactory::CreateColorContext (slot 15)
	if hr := com.CallHR(unsafe.Pointer(factory), 15, uintptr(unsafe.Pointer(&cc))); hr.Failed() || cc == nil {
		return nil
	}
	defer com.Release(&cc)

	var actual uint32
	// IWICBitmapFrameDecode::GetColorContexts (slot 9)
	if hr := com.CallHR(unsafe.Pointer(frame), 9, 1, uintptr(unsafe.Pointer(&cc)), uintptr(unsafe.Pointer(&actual))); hr.Failed() || actual == 0 {
		return nil
	}
	var ctype uint32
	// IWICColorContext::GetType (slot 6)
	if hr := com.CallHR(unsafe.Pointer(cc), 6, uintptr(unsafe.Pointer(&ctype))); hr.Failed() || ctype != wicColorContextProfile {
		return nil
	}
	var need uint32
	// IWICColorContext::GetProfileBytes (slot 7)
	if hr := com.CallHR(unsafe.Pointer(cc), 7, 0, 0, uintptr(unsafe.Pointer(&need))); hr.Failed() || need == 0 || need > 8<<20 {
		return nil
	}
	profile := make([]byte, need)
	var got uint32
	if hr := com.CallHR(unsafe.Pointer(cc), 7, uintptr(need), uintptr(unsafe.Pointer(&profile[0])), uintptr(unsafe.Pointer(&got))); hr.Failed() || got == 0 {
		return nil
	}
	return profile[:got]
}
