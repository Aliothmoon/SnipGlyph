//go:build windows

package recorder

import (
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/native"
)

// Pure-Go Windows Media Foundation H.264 + AAC MP4 Encoder (CGO_ENABLED=0, zero FFmpeg binary!).
// Uses native `mfplat.dll` + `mfreadwrite.dll` `IMFSinkWriter`.

var (
	mfplatDLL                = syscall.NewLazyDLL("mfplat.dll")
	mfreadwriteDLL           = syscall.NewLazyDLL("mfreadwrite.dll")
	procMFStartup            = mfplatDLL.NewProc("MFStartup")
	procMFShutdown           = mfplatDLL.NewProc("MFShutdown")
	procMFCreateMediaType    = mfplatDLL.NewProc("MFCreateMediaType")
	procMFCreateSample       = mfplatDLL.NewProc("MFCreateSample")
	procMFCreateMemoryBuffer = mfplatDLL.NewProc("MFCreateMemoryBuffer")
	procMFCreateAttributes   = mfplatDLL.NewProc("MFCreateAttributes")
	procMFCreateSinkWriter   = mfreadwriteDLL.NewProc("MFCreateSinkWriterFromURL")
)

const (
	mfVersion            = 0x00020070 // Windows 7+ / Win10 / Win11 MF_VERSION
	mfStartupNoSocket    = 1
	mfVideoInterlaceProg = 2
	h264ProfileMain      = 77
)

var (
	mfMTMajorType                     = guid{0x48EBA18E, 0xF8C9, 0x4687, [8]byte{0xBF, 0x11, 0x0A, 0x74, 0xC9, 0xF9, 0x6A, 0x8F}}
	mfMTSubtype                       = guid{0xF7E34C9A, 0x42E8, 0x4714, [8]byte{0xB7, 0x4B, 0xCB, 0x29, 0xD7, 0x2C, 0x35, 0xE5}}
	mfMTAvgBitrate                    = guid{0x20332624, 0xFB0D, 0x4D9E, [8]byte{0xBD, 0x0D, 0xCB, 0xF6, 0x78, 0x6C, 0x10, 0x2E}}
	mfMTInterlaceMode                 = guid{0xE2724BB8, 0xE676, 0x4806, [8]byte{0xB4, 0xB2, 0xA8, 0xD6, 0xEF, 0xB4, 0x4C, 0xCD}}
	mfMTFrameSize                     = guid{0x1652C33D, 0xD6B2, 0x4012, [8]byte{0xB8, 0x34, 0x72, 0x03, 0x08, 0x49, 0xA3, 0x7D}}
	mfMTFrameRate                     = guid{0xC459A2E8, 0x3D2C, 0x4E44, [8]byte{0xB1, 0x32, 0xFE, 0xE5, 0x15, 0x6C, 0x7B, 0xB0}}
	mfMTPixelAspectRatio              = guid{0xC6376A1E, 0x8D0A, 0x4027, [8]byte{0xBE, 0x45, 0x6D, 0x9A, 0x0A, 0xD3, 0x9B, 0xB6}}
	mfMTMPEG2Profile                  = guid{0xAD76A80B, 0x2D5C, 0x4E0B, [8]byte{0xB3, 0x75, 0x64, 0xE5, 0x20, 0x13, 0x70, 0x36}}
	mfMTDefaultStride                 = guid{0x644B4E48, 0x1E02, 0x4516, [8]byte{0xB0, 0xEB, 0xC0, 0x1C, 0xA9, 0xD4, 0x9A, 0xC6}}
	mfMTAudioNumChannels              = guid{0x37E48BF5, 0x645E, 0x4C5B, [8]byte{0x89, 0xDE, 0xAD, 0xA9, 0xE2, 0x9B, 0x69, 0x6A}}
	mfMTAudioSamplesPerSecond         = guid{0x5FAEEAE7, 0x0290, 0x4C31, [8]byte{0x9E, 0x8A, 0xC5, 0x34, 0xF6, 0x8D, 0x9D, 0xBA}}
	mfMTAudioBitsPerSample            = guid{0xF2DEB57F, 0x40FA, 0x4764, [8]byte{0xAA, 0x33, 0xED, 0x4F, 0x2D, 0x1F, 0xF6, 0x69}}
	mfMTAudioAvgBytesPerSecond        = guid{0x1AAB75C8, 0xCFEF, 0x451C, [8]byte{0xAB, 0x95, 0xAC, 0x03, 0x4B, 0x8E, 0x17, 0x31}}
	mfMTAudioBlockAlignment           = guid{0x322DE230, 0x9EEB, 0x43BD, [8]byte{0xAB, 0x7A, 0xFF, 0x41, 0x22, 0x51, 0x54, 0x1D}}
	mfMTAACPayloadType                = guid{0xBFBABE79, 0x7434, 0x4D1C, [8]byte{0x94, 0xF0, 0x72, 0xA3, 0xB9, 0xE1, 0x71, 0x88}}
	mfReadWriteEnableHWTransforms     = guid{0xA634A91C, 0x822B, 0x41B9, [8]byte{0xA4, 0x94, 0x4D, 0xE4, 0x64, 0x36, 0x12, 0xB0}}
	mfSinkWriterDisableThrottling     = guid{0x08B845D8, 0x2B74, 0x4AFE, [8]byte{0x9D, 0x53, 0xBE, 0x16, 0xD2, 0xD5, 0xAE, 0x4F}}
	mfMediaTypeVideo                  = guid{0x73646976, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	mfMediaTypeAudio                  = guid{0x73647561, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	mfVideoFormatH264                 = guid{0x34363248, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	mfVideoFormatNV12                 = guid{0x3231564E, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	mfAudioFormatAAC                  = guid{0x00001610, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	mfAudioFormatPCM                  = guid{0x00000001, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
)

// nrgbaToNV12 converts an NRGBA image to BT.601 studio-swing NV12 (Y plane + interleaved UV plane)
// in a single L1-cache-fused 2x2 block pass (reading each pixel once instead of twice, with zero inner branches).
func nrgbaToNV12(dst []byte, evenW, evenH int, img *image.NRGBA) {
	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 || evenW <= 0 || evenH <= 0 {
		return
	}
	yPlane := dst[:evenW*evenH]
	uvPlane := dst[evenW*evenH : evenW*evenH*3/2]
	ox := (b.Min.X - img.Rect.Min.X) * 4
	oy := b.Min.Y - img.Rect.Min.Y

	fastW := min(evenW, sw) &^ 1
	fastH := min(evenH, sh) &^ 1

	for y := 0; y < fastH; y += 2 {
		r0 := img.Pix[(oy+y)*img.Stride+ox : (oy+y)*img.Stride+ox+fastW*4]
		r1 := img.Pix[(oy+y+1)*img.Stride+ox : (oy+y+1)*img.Stride+ox+fastW*4]
		yRow0 := yPlane[y*evenW : y*evenW+fastW]
		yRow1 := yPlane[(y+1)*evenW : (y+1)*evenW+fastW]
		uvRow := uvPlane[(y>>1)*evenW : (y>>1)*evenW+fastW]

		for x := 0; x < fastW; x += 2 {
			o := x * 4
			r00, g00, b00 := int(r0[o]), int(r0[o+1]), int(r0[o+2])
			r01, g01, b01 := int(r0[o+4]), int(r0[o+5]), int(r0[o+6])
			r10, g10, b10 := int(r1[o]), int(r1[o+1]), int(r1[o+2])
			r11, g11, b11 := int(r1[o+4]), int(r1[o+5]), int(r1[o+6])

			yRow0[x] = byte(((66*r00 + 129*g00 + 25*b00 + 128) >> 8) + 16)
			yRow0[x+1] = byte(((66*r01 + 129*g01 + 25*b01 + 128) >> 8) + 16)
			yRow1[x] = byte(((66*r10 + 129*g10 + 25*b10 + 128) >> 8) + 16)
			yRow1[x+1] = byte(((66*r11 + 129*g11 + 25*b11 + 128) >> 8) + 16)

			ra := (r00 + r01 + r10 + r11 + 2) >> 2
			ga := (g00 + g01 + g10 + g11 + 2) >> 2
			ba := (b00 + b01 + b10 + b11 + 2) >> 2
			uvRow[x] = byte(((-38*ra - 74*ga + 112*ba + 128) >> 8) + 128)
			uvRow[x+1] = byte(((112*ra - 94*ga - 18*ba + 128) >> 8) + 128)
		}
	}

	if fastW < evenW || fastH < evenH {
		for y := 0; y < evenH; y++ {
			xStart := 0
			if y < fastH {
				xStart = fastW
			}
			if xStart >= evenW {
				continue
			}
			sy := min(sh-1, y)
			row := img.Pix[(oy+sy)*img.Stride+ox:]
			yRow := yPlane[y*evenW:]
			for x := xStart; x < evenW; x++ {
				sx := min(sw-1, x)
				o := sx * 4
				r, g, bv := int(row[o]), int(row[o+1]), int(row[o+2])
				yRow[x] = byte(((66*r + 129*g + 25*bv + 128) >> 8) + 16)
			}
		}
		for y := 0; y < evenH; y += 2 {
			xStart := 0
			if y < fastH {
				xStart = fastW
			}
			if xStart >= evenW {
				continue
			}
			sy0, sy1 := min(sh-1, y), min(sh-1, y+1)
			r0 := img.Pix[(oy+sy0)*img.Stride+ox:]
			r1 := img.Pix[(oy+sy1)*img.Stride+ox:]
			uvRow := uvPlane[(y>>1)*evenW:]
			for x := xStart; x < evenW; x += 2 {
				sx0, sx1 := min(sw-1, x), min(sw-1, x+1)
				o0, o1 := sx0*4, sx1*4
				ra := (int(r0[o0]) + int(r0[o1]) + int(r1[o0]) + int(r1[o1]) + 2) >> 2
				ga := (int(r0[o0+1]) + int(r0[o1+1]) + int(r1[o0+1]) + int(r1[o1+1]) + 2) >> 2
				ba := (int(r0[o0+2]) + int(r0[o1+2]) + int(r1[o0+2]) + int(r1[o1+2]) + 2) >> 2
				uvRow[x] = byte(((-38*ra - 74*ga + 112*ba + 128) >> 8) + 128)
				uvRow[x+1] = byte(((112*ra - 94*ga - 18*ba + 128) >> 8) + 128)
			}
		}
	}
}

func packUint64(hi, lo uint32) uint64 {
	return (uint64(hi) << 32) | uint64(lo)
}

func mfSetGUID(attr unsafe.Pointer, k *guid, v *guid) error {
	hr, _, _ := syscall.SyscallN(vtblMethod(attr, 24), uintptr(attr), uintptr(unsafe.Pointer(k)), uintptr(unsafe.Pointer(v)))
	if int32(hr) < 0 {
		return fmt.Errorf("IMFAttributes::SetGUID failed: 0x%08x", uint32(hr))
	}
	return nil
}

func mfSetUINT32(attr unsafe.Pointer, k *guid, v uint32) error {
	hr, _, _ := syscall.SyscallN(vtblMethod(attr, 21), uintptr(attr), uintptr(unsafe.Pointer(k)), uintptr(v))
	if int32(hr) < 0 {
		return fmt.Errorf("IMFAttributes::SetUINT32 failed: 0x%08x", uint32(hr))
	}
	return nil
}

func mfSetUINT64(attr unsafe.Pointer, k *guid, v uint64) error {
	hr, _, _ := syscall.SyscallN(vtblMethod(attr, 22), uintptr(attr), uintptr(unsafe.Pointer(k)), uintptr(v))
	if int32(hr) < 0 {
		return fmt.Errorf("IMFAttributes::SetUINT64 failed: 0x%08x", uint32(hr))
	}
	return nil
}

// MP4Writer streams BGRA video frames and optional stereo 48kHz S16LE PCM audio to an H.264/AAC MP4 file.
type MP4Writer struct {
	writerPtr   unsafe.Pointer
	videoStream uint32
	audioStream uint32
	hasAudio    bool
	width       int
	height      int
	fps         int
	started     bool
	comInit     bool
	mfInit      bool
}

// NewMP4Writer creates a Windows Media Foundation H.264/AAC sink writer.
// Note: H.264 requires even dimensions; odd dimensions are automatically padded by 1 px.
func NewMP4Writer(outPath string, width, height, fps int, bitrate uint32, withAudio bool, hwAccel bool) (*MP4Writer, error) {
	if width <= 0 || height <= 0 {
		return nil, errors.New("mp4: invalid dimensions")
	}
	evenW := (width + 1) &^ 1
	evenH := (height + 1) &^ 1
	if fps <= 0 {
		fps = 24
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return nil, err
	}

	w := &MP4Writer{
		width:    evenW,
		height:   evenH,
		fps:      fps,
		hasAudio: withAudio,
	}

	hr, _, _ := procCoInitExAudio.Call(0, coinitMultithreaded)
	if hr == 0 || hr == 1 {
		w.comInit = true
	}
	hr, _, _ = procMFStartup.Call(mfVersion, mfStartupNoSocket)
	if int32(hr) < 0 {
		w.Abort()
		return nil, fmt.Errorf("MFStartup failed: 0x%08x", uint32(hr))
	}
	w.mfInit = true

	// Sink writer attributes (hardware acceleration toggle + disable throttling for fast offline export).
	var attrs unsafe.Pointer
	hr, _, _ = procMFCreateAttributes.Call(uintptr(unsafe.Pointer(&attrs)), 2)
	if int32(hr) == 0 && attrs != nil {
		defer comRelease(attrs)
		if hwAccel {
			_ = mfSetUINT32(attrs, &mfReadWriteEnableHWTransforms, 1)
		} else {
			_ = mfSetUINT32(attrs, &mfReadWriteEnableHWTransforms, 0)
		}
		_ = mfSetUINT32(attrs, &mfSinkWriterDisableThrottling, 1)
	}

	u16Path, err := syscall.UTF16PtrFromString(outPath)
	if err != nil {
		w.Abort()
		return nil, err
	}
	hr, _, _ = procMFCreateSinkWriter.Call(
		uintptr(unsafe.Pointer(u16Path)),
		0,
		uintptr(attrs),
		uintptr(unsafe.Pointer(&w.writerPtr)),
	)
	if int32(hr) < 0 || w.writerPtr == nil {
		w.Abort()
		return nil, fmt.Errorf("MFCreateSinkWriterFromURL failed: 0x%08x", uint32(hr))
	}

	// Configure H.264 output video media type.
	var outVideo unsafe.Pointer
	hr, _, _ = procMFCreateMediaType.Call(uintptr(unsafe.Pointer(&outVideo)))
	if int32(hr) < 0 {
		w.Abort()
		return nil, fmt.Errorf("MFCreateMediaType(outVideo) failed: 0x%08x", uint32(hr))
	}
	defer comRelease(outVideo)
	_ = mfSetGUID(outVideo, &mfMTMajorType, &mfMediaTypeVideo)
	_ = mfSetGUID(outVideo, &mfMTSubtype, &mfVideoFormatH264)
	_ = mfSetUINT32(outVideo, &mfMTAvgBitrate, bitrate)
	_ = mfSetUINT32(outVideo, &mfMTInterlaceMode, mfVideoInterlaceProg)
	_ = mfSetUINT64(outVideo, &mfMTFrameSize, packUint64(uint32(evenW), uint32(evenH)))
	_ = mfSetUINT64(outVideo, &mfMTFrameRate, packUint64(uint32(fps), 1))
	_ = mfSetUINT64(outVideo, &mfMTPixelAspectRatio, packUint64(1, 1))
	_ = mfSetUINT32(outVideo, &mfMTMPEG2Profile, h264ProfileMain)

	hr, _, _ = syscall.SyscallN(vtblMethod(w.writerPtr, 3), uintptr(w.writerPtr), uintptr(outVideo), uintptr(unsafe.Pointer(&w.videoStream)))
	if int32(hr) < 0 {
		w.Abort()
		return nil, fmt.Errorf("IMFSinkWriter::AddStream(H264) failed: 0x%08x", uint32(hr))
	}

	// Configure NV12 input video media type (natively accepted by both SW CMSH264EncoderMFT and GPU H.264 MFTs).
	var inVideo unsafe.Pointer
	hr, _, _ = procMFCreateMediaType.Call(uintptr(unsafe.Pointer(&inVideo)))
	if int32(hr) < 0 {
		w.Abort()
		return nil, fmt.Errorf("MFCreateMediaType(inVideo) failed: 0x%08x", uint32(hr))
	}
	defer comRelease(inVideo)
	_ = mfSetGUID(inVideo, &mfMTMajorType, &mfMediaTypeVideo)
	_ = mfSetGUID(inVideo, &mfMTSubtype, &mfVideoFormatNV12)
	_ = mfSetUINT32(inVideo, &mfMTInterlaceMode, mfVideoInterlaceProg)
	_ = mfSetUINT64(inVideo, &mfMTFrameSize, packUint64(uint32(evenW), uint32(evenH)))
	_ = mfSetUINT64(inVideo, &mfMTFrameRate, packUint64(uint32(fps), 1))
	_ = mfSetUINT64(inVideo, &mfMTPixelAspectRatio, packUint64(1, 1))
	_ = mfSetUINT32(inVideo, &mfMTDefaultStride, uint32(evenW))

	hr, _, _ = syscall.SyscallN(vtblMethod(w.writerPtr, 4), uintptr(w.writerPtr), uintptr(w.videoStream), uintptr(inVideo), 0)
	if int32(hr) < 0 {
		w.Abort()
		return nil, fmt.Errorf("IMFSinkWriter::SetInputMediaType(NV12) failed: 0x%08x", uint32(hr))
	}

	// Optional AAC audio stream (48 kHz stereo 16-bit PCM input -> 128 kbps AAC output).
	if withAudio {
		var outAud, inAud unsafe.Pointer
		hr1, _, _ := procMFCreateMediaType.Call(uintptr(unsafe.Pointer(&outAud)))
		hr2, _, _ := procMFCreateMediaType.Call(uintptr(unsafe.Pointer(&inAud)))
		if int32(hr1) == 0 && int32(hr2) == 0 && outAud != nil && inAud != nil {
			_ = mfSetGUID(outAud, &mfMTMajorType, &mfMediaTypeAudio)
			_ = mfSetGUID(outAud, &mfMTSubtype, &mfAudioFormatAAC)
			_ = mfSetUINT32(outAud, &mfMTAudioNumChannels, AudioChannels)
			_ = mfSetUINT32(outAud, &mfMTAudioSamplesPerSecond, AudioSampleRate)
			_ = mfSetUINT32(outAud, &mfMTAudioBitsPerSample, AudioBits)
			_ = mfSetUINT32(outAud, &mfMTAudioAvgBytesPerSecond, 16000) // 128 kbps
			_ = mfSetUINT32(outAud, &mfMTAACPayloadType, 0)

			_ = mfSetGUID(inAud, &mfMTMajorType, &mfMediaTypeAudio)
			_ = mfSetGUID(inAud, &mfMTSubtype, &mfAudioFormatPCM)
			_ = mfSetUINT32(inAud, &mfMTAudioNumChannels, AudioChannels)
			_ = mfSetUINT32(inAud, &mfMTAudioSamplesPerSecond, AudioSampleRate)
			_ = mfSetUINT32(inAud, &mfMTAudioBitsPerSample, AudioBits)
			_ = mfSetUINT32(inAud, &mfMTAudioBlockAlignment, AudioChannels*(AudioBits/8))
			_ = mfSetUINT32(inAud, &mfMTAudioAvgBytesPerSecond, AudioSampleRate*AudioChannels*(AudioBits/8))

			hrAdd, _, _ := syscall.SyscallN(vtblMethod(w.writerPtr, 3), uintptr(w.writerPtr), uintptr(outAud), uintptr(unsafe.Pointer(&w.audioStream)))
			if int32(hrAdd) >= 0 {
				hrSet, _, _ := syscall.SyscallN(vtblMethod(w.writerPtr, 4), uintptr(w.writerPtr), uintptr(w.audioStream), uintptr(inAud), 0)
				if int32(hrSet) < 0 {
					w.hasAudio = false
				}
			} else {
				w.hasAudio = false
			}
		} else {
			w.hasAudio = false
		}
		comRelease(outAud)
		comRelease(inAud)
	}

	// IMFSinkWriter::BeginWriting (vtbl slot 5)
	hr, _, _ = syscall.SyscallN(vtblMethod(w.writerPtr, 5), uintptr(w.writerPtr))
	if int32(hr) < 0 {
		w.Abort()
		return nil, fmt.Errorf("IMFSinkWriter::BeginWriting failed: 0x%08x", uint32(hr))
	}
	w.started = true
	return w, nil
}

// WriteVideoFrameNRGBA encodes one NRGBA frame at timestamp `tsHns` with duration `durHns` (100-ns ticks).
func (w *MP4Writer) WriteVideoFrameNRGBA(img *image.NRGBA, tsHns, durHns int64) error {
	if !w.started || img == nil {
		return nil
	}
	bufLen := uint32(w.width * w.height * 3 / 2)
	var bufPtr unsafe.Pointer
	hr, _, _ := procMFCreateMemoryBuffer.Call(uintptr(bufLen), uintptr(unsafe.Pointer(&bufPtr)))
	if int32(hr) < 0 || bufPtr == nil {
		return fmt.Errorf("MFCreateMemoryBuffer failed: 0x%08x", uint32(hr))
	}
	defer comRelease(bufPtr)

	var dstRaw *byte
	hr, _, _ = syscall.SyscallN(vtblMethod(bufPtr, 3), uintptr(bufPtr), uintptr(unsafe.Pointer(&dstRaw)), 0, 0)
	if int32(hr) < 0 || dstRaw == nil {
		return fmt.Errorf("IMFMediaBuffer::Lock failed: 0x%08x", uint32(hr))
	}
	dst := unsafe.Slice(dstRaw, int(bufLen))
	nrgbaToNV12(dst, w.width, w.height, img)
	syscall.SyscallN(vtblMethod(bufPtr, 4), uintptr(bufPtr))                 // Unlock
	syscall.SyscallN(vtblMethod(bufPtr, 6), uintptr(bufPtr), uintptr(bufLen)) // SetCurrentLength

	var samplePtr unsafe.Pointer
	hr, _, _ = procMFCreateSample.Call(uintptr(unsafe.Pointer(&samplePtr)))
	if int32(hr) < 0 || samplePtr == nil {
		return fmt.Errorf("MFCreateSample failed: 0x%08x", uint32(hr))
	}
	defer comRelease(samplePtr)

	syscall.SyscallN(vtblMethod(samplePtr, 42), uintptr(samplePtr), uintptr(bufPtr)) // AddBuffer
	syscall.SyscallN(vtblMethod(samplePtr, 36), uintptr(samplePtr), uintptr(tsHns))  // SetSampleTime
	syscall.SyscallN(vtblMethod(samplePtr, 38), uintptr(samplePtr), uintptr(durHns)) // SetSampleDuration

	hr, _, _ = syscall.SyscallN(vtblMethod(w.writerPtr, 6), uintptr(w.writerPtr), uintptr(w.videoStream), uintptr(samplePtr))
	if int32(hr) < 0 {
		return fmt.Errorf("IMFSinkWriter::WriteSample(video) failed: 0x%08x", uint32(hr))
	}
	return nil
}

// WriteAudioPCM writes 48kHz stereo S16LE PCM samples in 100ms chunks to the AAC stream.
func (w *MP4Writer) WriteAudioPCM(samples []int16) error {
	if !w.started || !w.hasAudio || len(samples) == 0 {
		return nil
	}
	const chunkFrames = AudioSampleRate / 10 // 4800 stereo frames = 100ms
	const chunkSamples = chunkFrames * AudioChannels
	var frameCursor int64

	for off := 0; off < len(samples); off += chunkSamples {
		end := min(len(samples), off+chunkSamples)
		chunk := samples[off:end]
		nFrames := int64(len(chunk) / AudioChannels)
		nBytes := uint32(len(chunk) * 2)

		var bufPtr unsafe.Pointer
		hr, _, _ := procMFCreateMemoryBuffer.Call(uintptr(nBytes), uintptr(unsafe.Pointer(&bufPtr)))
		if int32(hr) < 0 || bufPtr == nil {
			return fmt.Errorf("MFCreateMemoryBuffer(audio) failed: 0x%08x", uint32(hr))
		}
		var dstRaw *byte
		hr, _, _ = syscall.SyscallN(vtblMethod(bufPtr, 3), uintptr(bufPtr), uintptr(unsafe.Pointer(&dstRaw)), 0, 0)
		if int32(hr) < 0 || dstRaw == nil {
			comRelease(bufPtr)
			return fmt.Errorf("Lock(audio) failed: 0x%08x", uint32(hr))
		}
		dst := unsafe.Slice(dstRaw, int(nBytes))
		for i, s := range chunk {
			binary.LittleEndian.PutUint16(dst[i*2:i*2+2], uint16(s))
		}
		syscall.SyscallN(vtblMethod(bufPtr, 4), uintptr(bufPtr))
		syscall.SyscallN(vtblMethod(bufPtr, 6), uintptr(bufPtr), uintptr(nBytes))

		var samplePtr unsafe.Pointer
		hr, _, _ = procMFCreateSample.Call(uintptr(unsafe.Pointer(&samplePtr)))
		if int32(hr) < 0 || samplePtr == nil {
			comRelease(bufPtr)
			return fmt.Errorf("MFCreateSample(audio) failed: 0x%08x", uint32(hr))
		}
		tsHns := (frameCursor * 10_000_000) / AudioSampleRate
		durHns := (nFrames * 10_000_000) / AudioSampleRate
		syscall.SyscallN(vtblMethod(samplePtr, 42), uintptr(samplePtr), uintptr(bufPtr))
		syscall.SyscallN(vtblMethod(samplePtr, 36), uintptr(samplePtr), uintptr(tsHns))
		syscall.SyscallN(vtblMethod(samplePtr, 38), uintptr(samplePtr), uintptr(durHns))

		hr, _, _ = syscall.SyscallN(vtblMethod(w.writerPtr, 6), uintptr(w.writerPtr), uintptr(w.audioStream), uintptr(samplePtr))
		comRelease(samplePtr)
		comRelease(bufPtr)
		if int32(hr) < 0 {
			return fmt.Errorf("WriteSample(audio) failed: 0x%08x", uint32(hr))
		}
		frameCursor += nFrames
	}
	return nil
}

// Finalize flushes and closes the MP4 container cleanly.
func (w *MP4Writer) Finalize() error {
	var err error
	if w.started && w.writerPtr != nil {
		hr, _, _ := syscall.SyscallN(vtblMethod(w.writerPtr, 11), uintptr(w.writerPtr))
		if int32(hr) < 0 {
			err = fmt.Errorf("IMFSinkWriter::Finalize failed: 0x%08x", uint32(hr))
		}
		w.started = false
	}
	w.Abort()
	return err
}

// Abort releases COM/MF resources without finalizing.
func (w *MP4Writer) Abort() {
	if w.writerPtr != nil {
		comRelease(w.writerPtr)
		w.writerPtr = nil
	}
	if w.mfInit {
		procMFShutdown.Call()
		w.mfInit = false
	}
	if w.comInit {
		procCoUninitAudio.Call()
		w.comInit = false
	}
}

// TestHardwareAccel implements "硬件加速测试": attempts a tiny 64x64 2-frame hardware-accelerated
// H.264 encode to a temp file and returns nil if the GPU MFT succeeds, or the error so callers auto-fallback to software!
func TestHardwareAccel() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	tmp, err := os.CreateTemp("", "snipglyph-hwtest-*.mp4")
	if err != nil {
		return err
	}
	path := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(path)

	w, err := NewMP4Writer(path, 64, 64, 24, 800_000, false, true)
	if err != nil {
		return err
	}
	img := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	dur := int64(10_000_000 / 24)
	for i := 0; i < 3; i++ {
		if err := w.WriteVideoFrameNRGBA(img, int64(i)*dur, dur); err != nil {
			w.Abort()
			return err
		}
	}
	return w.Finalize()
}

// Export renders a recorded SessionArchive with EditParams (trim, 4-edge crop, 0.2..2.0X speed,
// non-destructive mouse/key/progress overlays, dual-track audio mix) to MP4, GIF, or WebP.
func Export(archive *SessionArchive, edit EditParams, outPath string, format ExportFormat, onProgress func(frac float64)) error {
	if archive == nil || len(archive.Manifest.Frames) == 0 {
		return errors.New("recorder: no frames to export")
	}
	_ = archive.PinReader()
	defer archive.UnpinReader()
	speed := edit.Speed
	if speed < 0.2 {
		speed = 0.2
	}
	if speed > 2.0 {
		speed = 2.0
	}
	trimStart := max(int64(0), edit.TrimStartMs)
	trimEnd := edit.TrimEndMs
	if trimEnd <= trimStart || trimEnd > archive.Manifest.DurationMs {
		trimEnd = archive.Manifest.DurationMs
	}
	if trimEnd <= trimStart {
		trimEnd = trimStart + 1000
	}

	// Collect frame indices inside [trimStart, trimEnd].
	var indices []int
	for i, f := range archive.Manifest.Frames {
		if f.TimestampMs >= trimStart && f.TimestampMs <= trimEnd {
			indices = append(indices, i)
		}
	}
	if len(indices) == 0 {
		indices = []int{archive.FrameIndexAtMs(trimStart)}
	}

	// Compute exact post-crop output dimensions in O(1) without touching disk!
	crop := sanitizeCrop(edit.Crop, archive.Manifest.Width, archive.Manifest.Height)
	outW := max(2, archive.Manifest.Width-crop.Left-crop.Right)
	outH := max(2, archive.Manifest.Height-crop.Top-crop.Bottom)
	fps := max(5, archive.Manifest.FPS)
	var rawBuf *image.NRGBA
	var bgraBuf []byte

	switch format {
	case FormatGIF:
		if !native.Available() {
			return errors.New("recorder: native DLL unavailable for GIF encoding")
		}
		enc, err := native.NewGIFEncoder(outW, outH, 0)
		if err != nil {
			return err
		}
		bgraBuf = make([]byte, outW*outH*4)
		for pos, fi := range indices {
			var ts int64
			rawBuf, ts, err = archive.ReadFrameInto(fi, rawBuf)
			if err != nil {
				enc.Abort()
				return err
			}
			frame := RenderFrameInPlace(rawBuf, ts, archive.Manifest.DurationMs, archive.Events, edit, nil)
			var nextTs int64
			if pos+1 < len(indices) {
				nextTs = archive.Manifest.Frames[indices[pos+1]].TimestampMs
			} else {
				nextTs = ts + int64(1000/fps)
			}
			delayMs := math.Max(20, float64(max(int64(16), nextTs-ts))/speed)
			delayCS := uint32(math.Max(2, math.Round(delayMs/10.0)))
			capture.NRGBAToBGRAInto(bgraBuf, frame)
			if err := enc.AddFrameBGRA(bgraBuf, delayCS, 10); err != nil {
				enc.Abort()
				return err
			}
			if onProgress != nil {
				onProgress(float64(pos+1) / float64(len(indices)))
			}
		}
		data, err := enc.Finish()
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
			return err
		}
		return os.WriteFile(outPath, data, 0o644)

	case FormatWebP:
		if !native.Available() {
			return errors.New("recorder: native DLL unavailable for WebP encoding")
		}
		var firstTs int64
		var err error
		rawBuf, firstTs, err = archive.ReadFrameInto(indices[0], rawBuf)
		if err != nil {
			return err
		}
		firstRendered := RenderFrameInPlace(rawBuf, firstTs, archive.Manifest.DurationMs, archive.Events, edit, nil)
		bgra := capture.NRGBAToBGRA(firstRendered)
		data, err := native.EncodeWebPBGRA(bgra, outW, outH, 85, nil)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
			return err
		}
		if onProgress != nil {
			onProgress(1.0)
		}
		return os.WriteFile(outPath, data, 0o644)

	default: // FormatMP4
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		sysRaw, _ := os.ReadFile(archive.SystemAudioPath())
		micRaw, _ := os.ReadFile(archive.MicAudioPath())
		mixedPCM := MixDualTrackPCM(sysRaw, micRaw, trimStart, trimEnd, edit)

		bitrate := edit.Quality.BitrateBps(outW, outH, fps)
		hw := edit.UseHardwareAccel
		w, err := NewMP4Writer(outPath, outW, outH, fps, bitrate, len(mixedPCM) > 0, hw)
		if err != nil && hw {
			w, err = NewMP4Writer(outPath, outW, outH, fps, bitrate, len(mixedPCM) > 0, false)
		}
		if err != nil {
			return err
		}

		baseTs := archive.Manifest.Frames[indices[0]].TimestampMs
		defaultDurHns := int64(10_000_000 / fps)
		var lastOutHns int64 = -1
		for pos, fi := range indices {
			var ts int64
			rawBuf, ts, err = archive.ReadFrameInto(fi, rawBuf)
			if err != nil {
				w.Abort()
				return err
			}
			frame := RenderFrameInPlace(rawBuf, ts, archive.Manifest.DurationMs, archive.Events, edit, nil)
			outHns := int64(math.Round((float64(ts-baseTs) / speed) * 10_000.0))
			if outHns <= lastOutHns {
				outHns = lastOutHns + defaultDurHns/2
			}
			lastOutHns = outHns
			var durHns int64 = defaultDurHns
			if pos+1 < len(indices) {
				nextTs := archive.Manifest.Frames[indices[pos+1]].TimestampMs
				d := int64(math.Round((float64(max(int64(1), nextTs-ts)) / speed) * 10_000.0))
				if d > 0 {
					durHns = d
				}
			}
			if err := w.WriteVideoFrameNRGBA(frame, outHns, durHns); err != nil {
				w.Abort()
				return err
			}
			if onProgress != nil {
				onProgress(float64(pos+1) / float64(len(indices)+1))
			}
		}
		if len(mixedPCM) > 0 {
			_ = w.WriteAudioPCM(mixedPCM)
		}
		if onProgress != nil {
			onProgress(1.0)
		}
		return w.Finalize()
	}
}
