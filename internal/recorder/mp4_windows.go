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

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/native"
	"SnipGlyph/internal/simd"
	"SnipGlyph/internal/winapi"
)

// Pure-Go Windows Media Foundation H.264 + AAC MP4 Encoder (CGO_ENABLED=0, zero FFmpeg binary!).
// Uses system32-pinned `mfplat.dll` + `mfreadwrite.dll` `IMFSinkWriter` with safe preflight
// probing so Windows N/KN editions without Media Feature Pack return a friendly error instead of panicking.

// ErrMediaFoundationUnavailable is returned on Windows N/KN systems lacking Media Foundation DLLs.
var ErrMediaFoundationUnavailable = errors.New("recorder: 当前系统缺少 Windows Media Foundation 组件（Windows N/KN 请在可选功能中安装“媒体功能包”），可改用 GIF 或动态 WebP 导出")

var (
	mfplatDLL                = windows.NewLazySystemDLL("mfplat.dll")
	mfreadwriteDLL           = windows.NewLazySystemDLL("mfreadwrite.dll")
	procMFStartup            = mfplatDLL.NewProc("MFStartup")
	procMFShutdown           = mfplatDLL.NewProc("MFShutdown")
	procMFCreateMediaType    = mfplatDLL.NewProc("MFCreateMediaType")
	procMFCreateSample       = mfplatDLL.NewProc("MFCreateSample")
	procMFCreateMemoryBuffer = mfplatDLL.NewProc("MFCreateMemoryBuffer")
	procMFCreateAttributes   = mfplatDLL.NewProc("MFCreateAttributes")
	procMFTEnumEx            = mfplatDLL.NewProc("MFTEnumEx")
	procMFCreateSinkWriter   = mfreadwriteDLL.NewProc("MFCreateSinkWriterFromURL")
)

var requiredMFProcs = []struct {
	dllName  string
	procName string
	dll      *windows.LazyDLL
	proc     *windows.LazyProc
}{
	{"mfplat.dll", "MFStartup", mfplatDLL, procMFStartup},
	{"mfplat.dll", "MFShutdown", mfplatDLL, procMFShutdown},
	{"mfplat.dll", "MFCreateMediaType", mfplatDLL, procMFCreateMediaType},
	{"mfplat.dll", "MFCreateSample", mfplatDLL, procMFCreateSample},
	{"mfplat.dll", "MFCreateMemoryBuffer", mfplatDLL, procMFCreateMemoryBuffer},
	{"mfplat.dll", "MFCreateAttributes", mfplatDLL, procMFCreateAttributes},
	{"mfreadwrite.dll", "MFCreateSinkWriterFromURL", mfreadwriteDLL, procMFCreateSinkWriter},
}

func probeMediaFoundationDLLs(check func(dllName, procName string) error) error {
	for _, item := range requiredMFProcs {
		if err := check(item.dllName, item.procName); err != nil {
			return fmt.Errorf("%w (%s!%s: %v)", ErrMediaFoundationUnavailable, item.dllName, item.procName, err)
		}
	}
	return nil
}

func checkMediaFoundationAvailable() error {
	if err := winapi.Ole32.Load(); err != nil {
		return fmt.Errorf("%w (ole32.dll: %v)", ErrMediaFoundationUnavailable, err)
	}
	return probeMediaFoundationDLLs(func(dllName, procName string) error {
		for _, item := range requiredMFProcs {
			if item.dllName == dllName && item.procName == procName {
				if err := item.dll.Load(); err != nil {
					return err
				}
				return item.proc.Find()
			}
		}
		return nil
	})
}

const (
	mfVersion            = 0x00020070 // Windows 7+ / Win10 / Win11 MF_VERSION
	mfStartupNoSocket    = 1
	mfVideoInterlaceProg = 2
	h264ProfileMain      = 77
)

var (
	mfMTMajorType                 = guid{0x48EBA18E, 0xF8C9, 0x4687, [8]byte{0xBF, 0x11, 0x0A, 0x74, 0xC9, 0xF9, 0x6A, 0x8F}}
	mfMTSubtype                   = guid{0xF7E34C9A, 0x42E8, 0x4714, [8]byte{0xB7, 0x4B, 0xCB, 0x29, 0xD7, 0x2C, 0x35, 0xE5}}
	mfMTAvgBitrate                = guid{0x20332624, 0xFB0D, 0x4D9E, [8]byte{0xBD, 0x0D, 0xCB, 0xF6, 0x78, 0x6C, 0x10, 0x2E}}
	mfMTInterlaceMode             = guid{0xE2724BB8, 0xE676, 0x4806, [8]byte{0xB4, 0xB2, 0xA8, 0xD6, 0xEF, 0xB4, 0x4C, 0xCD}}
	mfMTFrameSize                 = guid{0x1652C33D, 0xD6B2, 0x4012, [8]byte{0xB8, 0x34, 0x72, 0x03, 0x08, 0x49, 0xA3, 0x7D}}
	mfMTFrameRate                 = guid{0xC459A2E8, 0x3D2C, 0x4E44, [8]byte{0xB1, 0x32, 0xFE, 0xE5, 0x15, 0x6C, 0x7B, 0xB0}}
	mfMTPixelAspectRatio          = guid{0xC6376A1E, 0x8D0A, 0x4027, [8]byte{0xBE, 0x45, 0x6D, 0x9A, 0x0A, 0xD3, 0x9B, 0xB6}}
	mfMTMPEG2Profile              = guid{0xAD76A80B, 0x2D5C, 0x4E0B, [8]byte{0xB3, 0x75, 0x64, 0xE5, 0x20, 0x13, 0x70, 0x36}}
	mfMTDefaultStride             = guid{0x644B4E48, 0x1E02, 0x4516, [8]byte{0xB0, 0xEB, 0xC0, 0x1C, 0xA9, 0xD4, 0x9A, 0xC6}}
	mfMTAudioNumChannels          = guid{0x37E48BF5, 0x645E, 0x4C5B, [8]byte{0x89, 0xDE, 0xAD, 0xA9, 0xE2, 0x9B, 0x69, 0x6A}}
	mfMTAudioSamplesPerSecond     = guid{0x5FAEEAE7, 0x0290, 0x4C31, [8]byte{0x9E, 0x8A, 0xC5, 0x34, 0xF6, 0x8D, 0x9D, 0xBA}}
	mfMTAudioBitsPerSample        = guid{0xF2DEB57F, 0x40FA, 0x4764, [8]byte{0xAA, 0x33, 0xED, 0x4F, 0x2D, 0x1F, 0xF6, 0x69}}
	mfMTAudioAvgBytesPerSecond    = guid{0x1AAB75C8, 0xCFEF, 0x451C, [8]byte{0xAB, 0x95, 0xAC, 0x03, 0x4B, 0x8E, 0x17, 0x31}}
	mfMTAudioBlockAlignment       = guid{0x322DE230, 0x9EEB, 0x43BD, [8]byte{0xAB, 0x7A, 0xFF, 0x41, 0x22, 0x51, 0x54, 0x1D}}
	mfMTAACPayloadType            = guid{0xBFBABE79, 0x7434, 0x4D1C, [8]byte{0x94, 0xF0, 0x72, 0xA3, 0xB9, 0xE1, 0x71, 0x88}}
	mfReadWriteEnableHWTransforms = guid{0xA634A91C, 0x822B, 0x41B9, [8]byte{0xA4, 0x94, 0x4D, 0xE4, 0x64, 0x36, 0x12, 0xB0}}
	mfSinkWriterDisableThrottling = guid{0x08B845D8, 0x2B74, 0x4AFE, [8]byte{0x9D, 0x53, 0xBE, 0x16, 0xD2, 0xD5, 0xAE, 0x4F}}
	mfMediaTypeVideo              = guid{0x73646976, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	mfMediaTypeAudio              = guid{0x73647561, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	mfVideoFormatH264             = guid{0x34363248, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	mfVideoFormatNV12             = guid{0x3231564E, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	mfAudioFormatAAC              = guid{0x00001610, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	mfAudioFormatPCM              = guid{0x00000001, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	mfCategoryVideoEncoder        = guid{0xF79EAC7D, 0xE545, 0x4387, [8]byte{0xBD, 0xEE, 0xD6, 0x47, 0xD7, 0xBD, 0xE4, 0x2A}}
)

// nrgbaToNV12 converts an NRGBA image to BT.601 studio-swing NV12 using AVX2 SIMD (14+ GB/s on x64).
func nrgbaToNV12(dst []byte, evenW, evenH int, img *image.NRGBA) {
	if img == nil {
		return
	}
	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 || evenW <= 0 || evenH <= 0 {
		return
	}
	startOff := (b.Min.Y-img.Rect.Min.Y)*img.Stride + (b.Min.X-img.Rect.Min.X)*4
	simd.NRGBAToNV12(dst, evenW, evenH, img.Pix[startOff:], img.Stride, sw, sh)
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

// MP4Writer streams NV12/NRGBA video frames and optional stereo 48kHz S16LE PCM audio to an H.264/AAC MP4 file.
type MP4Writer struct {
	writerPtr        unsafe.Pointer
	videoStream      uint32
	audioStream      uint32
	audioStreams     []uint32
	audioCursors     []int64
	hasAudio         bool
	width            int
	height           int
	fps              int
	audioFrameCursor int64
	started          bool
	comInit          bool
	mfInit           bool
}

// NewMP4Writer creates a Windows Media Foundation H.264/AAC sink writer (0 or 1 AAC track).
func NewMP4Writer(outPath string, width, height, fps int, bitrate uint32, withAudio bool, hwAccel bool) (*MP4Writer, error) {
	n := 0
	if withAudio {
		n = 1
	}
	return NewMP4WriterTracks(outPath, width, height, fps, bitrate, n, hwAccel)
}

// NewMP4WriterTracks creates a Media Foundation H.264/AAC sink writer with audioTrackCount
// independent stereo 48kHz AAC audio streams (e.g., 2 tracks for System Audio + Microphone).
func NewMP4WriterTracks(outPath string, width, height, fps int, bitrate uint32, audioTrackCount int, hwAccel bool) (*MP4Writer, error) {
	withAudio := audioTrackCount > 0
	if width <= 0 || height <= 0 {
		return nil, errors.New("mp4: invalid dimensions")
	}
	if err := checkMediaFoundationAvailable(); err != nil {
		return nil, err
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

	hr, _, _ := winapi.CoInitializeEx.Call(0, coinitMultithreaded)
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

			w.audioStreams = make([]uint32, 0, audioTrackCount)
			w.audioCursors = make([]int64, audioTrackCount)
			for ti := 0; ti < audioTrackCount; ti++ {
				var stIdx uint32
				hrAdd, _, _ := syscall.SyscallN(vtblMethod(w.writerPtr, 3), uintptr(w.writerPtr), uintptr(outAud), uintptr(unsafe.Pointer(&stIdx)))
				if int32(hrAdd) < 0 {
					comRelease(outAud)
					comRelease(inAud)
					w.Abort()
					return nil, fmt.Errorf("IMFSinkWriter::AddStream(AAC #%d) failed: 0x%08x", ti, uint32(hrAdd))
				}
				hrSet, _, _ := syscall.SyscallN(vtblMethod(w.writerPtr, 4), uintptr(w.writerPtr), uintptr(stIdx), uintptr(inAud), 0)
				if int32(hrSet) < 0 {
					comRelease(outAud)
					comRelease(inAud)
					w.Abort()
					return nil, fmt.Errorf("IMFSinkWriter::SetInputMediaType(PCM #%d) failed: 0x%08x", ti, uint32(hrSet))
				}
				w.audioStreams = append(w.audioStreams, stIdx)
			}
			w.audioStream = w.audioStreams[0]
		} else {
			comRelease(outAud)
			comRelease(inAud)
			w.Abort()
			return nil, fmt.Errorf("MFCreateMediaType(audio) failed: out=0x%08x in=0x%08x", uint32(hr1), uint32(hr2))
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
	return w.writeVideoSample(tsHns, durHns, func(dst []byte) {
		nrgbaToNV12(dst, w.width, w.height, img)
	})
}

// WriteVideoFrameNV12 writes a pre-converted NV12 buffer (`w.width * w.height * 3 / 2` bytes) to the H.264 stream.
func (w *MP4Writer) WriteVideoFrameNV12(nv12 []byte, tsHns, durHns int64) error {
	if !w.started || len(nv12) < w.width*w.height*3/2 {
		return nil
	}
	return w.writeVideoSample(tsHns, durHns, func(dst []byte) {
		copy(dst, nv12[:len(dst)])
	})
}

func (w *MP4Writer) writeVideoSample(tsHns, durHns int64, fill func(dst []byte)) error {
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
	fill(dst)
	syscall.SyscallN(vtblMethod(bufPtr, 4), uintptr(bufPtr))                  // Unlock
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

// WriteAudioChunk appends a streaming chunk of 48kHz stereo S16LE PCM samples at the current audio cursor.
func (w *MP4Writer) WriteAudioChunk(samples []int16) error {
	return w.WriteAudioChunkOnTrack(0, samples)
}

// WriteAudioChunkOnTrack writes stereo S16LE PCM samples to the specified AAC stream index (0..N-1).
func (w *MP4Writer) WriteAudioChunkOnTrack(trackIdx int, samples []int16) error {
	if !w.started || !w.hasAudio || len(samples) < AudioChannels || trackIdx < 0 || trackIdx >= len(w.audioStreams) {
		return nil
	}
	return w.writeAudioChunkStream(w.audioStreams[trackIdx], &w.audioCursors[trackIdx], samples)
}

func (w *MP4Writer) writeAudioChunkStream(streamID uint32, cursor *int64, samples []int16) error {
	nSamples := len(samples) &^ 1
	nFrames := int64(nSamples / AudioChannels)
	nBytes := uint32(nSamples * 2)

	var bufPtr unsafe.Pointer
	hr, _, _ := procMFCreateMemoryBuffer.Call(uintptr(nBytes), uintptr(unsafe.Pointer(&bufPtr)))
	if int32(hr) < 0 || bufPtr == nil {
		return fmt.Errorf("MFCreateMemoryBuffer(audio) failed: 0x%08x", uint32(hr))
	}
	defer comRelease(bufPtr)

	var dstRaw *byte
	hr, _, _ = syscall.SyscallN(vtblMethod(bufPtr, 3), uintptr(bufPtr), uintptr(unsafe.Pointer(&dstRaw)), 0, 0)
	if int32(hr) < 0 || dstRaw == nil {
		return fmt.Errorf("Lock(audio) failed: 0x%08x", uint32(hr))
	}
	dst := unsafe.Slice(dstRaw, int(nBytes))
	for i := 0; i < nSamples; i++ {
		binary.LittleEndian.PutUint16(dst[i*2:i*2+2], uint16(samples[i]))
	}
	syscall.SyscallN(vtblMethod(bufPtr, 4), uintptr(bufPtr))
	syscall.SyscallN(vtblMethod(bufPtr, 6), uintptr(bufPtr), uintptr(nBytes))

	var samplePtr unsafe.Pointer
	hr, _, _ = procMFCreateSample.Call(uintptr(unsafe.Pointer(&samplePtr)))
	if int32(hr) < 0 || samplePtr == nil {
		return fmt.Errorf("MFCreateSample(audio) failed: 0x%08x", uint32(hr))
	}
	defer comRelease(samplePtr)

	tsHns := ((*cursor) * 10_000_000) / AudioSampleRate
	durHns := (nFrames * 10_000_000) / AudioSampleRate
	syscall.SyscallN(vtblMethod(samplePtr, 42), uintptr(samplePtr), uintptr(bufPtr))
	syscall.SyscallN(vtblMethod(samplePtr, 36), uintptr(samplePtr), uintptr(tsHns))
	syscall.SyscallN(vtblMethod(samplePtr, 38), uintptr(samplePtr), uintptr(durHns))

	hr, _, _ = syscall.SyscallN(vtblMethod(w.writerPtr, 6), uintptr(w.writerPtr), uintptr(streamID), uintptr(samplePtr))
	if int32(hr) < 0 {
		return fmt.Errorf("WriteSample(audio) failed: 0x%08x", uint32(hr))
	}
	*cursor += nFrames
	w.audioFrameCursor = *cursor
	return nil
}

// WriteAudioPCM writes 48kHz stereo S16LE PCM samples in 100ms chunks to the AAC stream.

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
		winapi.CoUninitialize.
			Call()
		w.comInit = false
	}
}

// TestHardwareAccel implements "硬件加速测试": attempts a tiny 64x64 3-frame hardware-accelerated
// H.264 encode to a temp file and returns nil if the GPU MFT succeeds, or the error so callers auto-fallback to software!
type mftRegisterTypeInfo struct {
	majorType guid
	subtype   guid
}

const (
	mftEnumFlagHardware      = 0x00000004
	mftEnumFlagSortAndFilter = 0x00000040
)

// probeHardwareH264Encoders enumerates real GPU hardware H.264 encoder MFTs
// via Media Foundation MFTEnumEx (excluding software MFTs so we never get a
// silent software-fallback false positive).
func probeHardwareH264Encoders() (int, error) {
	if err := checkMediaFoundationAvailable(); err != nil {
		return 0, err
	}
	if err := procMFTEnumEx.Find(); err != nil {
		return 0, fmt.Errorf("recorder: MFTEnumEx unavailable: %w", err)
	}
	hr, _, _ := winapi.CoInitializeEx.Call(0, coinitMultithreaded)
	comInit := int32(hr) >= 0
	if comInit {
		defer winapi.CoUninitialize.Call()
	}
	hr, _, _ = procMFStartup.Call(mfVersion, mfStartupNoSocket)
	if int32(hr) < 0 {
		return 0, fmt.Errorf("recorder: MFStartup failed: 0x%08x", uint32(hr))
	}
	defer procMFShutdown.Call()

	outType := mftRegisterTypeInfo{
		majorType: mfMediaTypeVideo,
		subtype:   mfVideoFormatH264,
	}
	var activates *unsafe.Pointer
	var count uint32
	cat := mfCategoryVideoEncoder
	hr, _, _ = procMFTEnumEx.Call(
		uintptr(unsafe.Pointer(&cat)),
		mftEnumFlagHardware|mftEnumFlagSortAndFilter,
		0,
		uintptr(unsafe.Pointer(&outType)),
		uintptr(unsafe.Pointer(&activates)),
		uintptr(unsafe.Pointer(&count)),
	)
	if int32(hr) < 0 {
		return 0, fmt.Errorf("recorder: MFTEnumEx hardware probe failed: 0x%08x", uint32(hr))
	}
	if activates != nil {
		ptrs := unsafe.Slice(activates, count)
		for _, p := range ptrs {
			comRelease(p)
		}
		procCoTaskMemFreeA.Call(uintptr(unsafe.Pointer(activates)))
	}
	return int(count), nil
}

// TestHardwareAccel implements "硬件加速测试": first verifies that at least one
// genuine hardware H.264 encoder MFT exists via MFTEnumEx (preventing silent
// software fallback false positives), then attempts a tiny 64x64 3-frame encode.
func TestHardwareAccel() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hwCount, err := probeHardwareH264Encoders()
	if err != nil {
		return err
	}
	if hwCount == 0 {
		return errors.New(i18n.Tr("recorder: 未检测到可用的硬件 H.264 编码器 (GPU MFT)，将使用软件编码"))
	}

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
// non-destructive mouse/key/progress overlays, WSOLA pitch-preserved streaming dual-track audio mix)
// to MP4, Animated GIF, or Animated WebP.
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
			return errors.New("recorder: native engine unavailable for GIF encoding")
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
			return errors.New("recorder: native engine unavailable for WebP encoding")
		}
		enc, err := NewAnimatedWebPEncoder(outW, outH, 85, 0)
		if err != nil {
			return err
		}
		bgraBuf = make([]byte, outW*outH*4)
		for pos, fi := range indices {
			var ts int64
			rawBuf, ts, err = archive.ReadFrameInto(fi, rawBuf)
			if err != nil {
				return err
			}
			frame := RenderFrameInPlace(rawBuf, ts, archive.Manifest.DurationMs, archive.Events, edit, nil)
			var nextTs int64
			if pos+1 < len(indices) {
				nextTs = archive.Manifest.Frames[indices[pos+1]].TimestampMs
			} else {
				nextTs = ts + int64(1000/fps)
			}
			delayMs := math.Max(16, float64(max(int64(16), nextTs-ts))/speed)
			capture.NRGBAToBGRAInto(bgraBuf, frame)
			if err := enc.AddFrameBGRA(bgraBuf, uint32(math.Round(delayMs))); err != nil {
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

	default: // FormatMP4
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		var audioMixers []*AudioStreamMixer
		if edit.SeparateAudioTracks && archive.Manifest.HasSysAudio && archive.Manifest.HasMicAudio && !edit.SystemMuted && !edit.MicMuted {
			sysEdit := edit
			sysEdit.MicMuted = true
			micEdit := edit
			micEdit.SystemMuted = true
			sm, err1 := OpenAudioStreamMixer(archive.SystemAudioPath(), "", trimStart, trimEnd, sysEdit)
			if err1 != nil {
				return i18n.Errorf("打开系统音轨失败: %w", err1)
			}
			mm, err2 := OpenAudioStreamMixer("", archive.MicAudioPath(), trimStart, trimEnd, micEdit)
			if err2 != nil {
				if sm != nil {
					sm.Close()
				}
				return i18n.Errorf("打开麦克风音轨失败: %w", err2)
			}
			if sm != nil && sm.HasAudio() {
				audioMixers = append(audioMixers, sm)
			} else if sm != nil {
				sm.Close()
			}
			if mm != nil && mm.HasAudio() {
				audioMixers = append(audioMixers, mm)
			} else if mm != nil {
				mm.Close()
			}
		} else {
			am, err := OpenAudioStreamMixer(archive.SystemAudioPath(), archive.MicAudioPath(), trimStart, trimEnd, edit)
			if err != nil {
				return i18n.Errorf("打开音轨混音器失败: %w", err)
			}
			if am != nil && am.HasAudio() {
				audioMixers = append(audioMixers, am)
			} else if am != nil {
				am.Close()
			}
		}
		defer func() {
			for _, am := range audioMixers {
				am.Close()
			}
		}()
		hasAudio := len(audioMixers) > 0

		bitrate := edit.Quality.BitrateBps(outW, outH, fps)
		hw := edit.UseHardwareAccel
		w, err := NewMP4WriterTracks(outPath, outW, outH, fps, bitrate, len(audioMixers), hw)
		if err != nil && hw && !errors.Is(err, ErrMediaFoundationUnavailable) {
			w, err = NewMP4WriterTracks(outPath, outW, outH, fps, bitrate, len(audioMixers), false)
		}
		if err != nil {
			return err
		}

		// Two-stage pipelined video prep (zlib inflate + overlay + AVX2 NV12) -> MF H.264 + interleaved streaming WSOLA audio.
		type nv12Job struct {
			nv12   []byte
			outHns int64
			durHns int64
			pos    int
			err    error
		}
		const pipeSlots = 3
		nv12Len := w.width * w.height * 3 / 2
		freeCh := make(chan []byte, pipeSlots)
		for range pipeSlots {
			freeCh <- make([]byte, nv12Len)
		}
		readyCh := make(chan nv12Job, pipeSlots)
		cancelCh := make(chan struct{})
		defer close(cancelCh)

		baseTs := archive.Manifest.Frames[indices[0]].TimestampMs
		defaultDurHns := int64(10_000_000 / fps)

		go func() {
			defer close(readyCh)
			var decBuf *image.NRGBA
			var lastOutHns int64 = -1
			for pos, fi := range indices {
				var nv12 []byte
				select {
				case <-cancelCh:
					return
				case nv12 = <-freeCh:
				}
				var ts int64
				var rErr error
				decBuf, ts, rErr = archive.ReadFrameInto(fi, decBuf)
				if rErr != nil {
					readyCh <- nv12Job{err: rErr, pos: pos}
					return
				}
				frame := RenderFrameInPlace(decBuf, ts, archive.Manifest.DurationMs, archive.Events, edit, nil)
				outHns := int64(math.Round((float64(ts-baseTs) / speed) * 10_000.0))
				if outHns <= lastOutHns {
					outHns = lastOutHns + defaultDurHns/2
				}
				lastOutHns = outHns
				durHns := defaultDurHns
				if pos+1 < len(indices) {
					nextTs := archive.Manifest.Frames[indices[pos+1]].TimestampMs
					d := int64(math.Round((float64(max(int64(1), nextTs-ts)) / speed) * 10_000.0))
					if d > 0 {
						durHns = d
					}
				}
				nrgbaToNV12(nv12, w.width, w.height, frame)
				select {
				case <-cancelCh:
					return
				case readyCh <- nv12Job{nv12: nv12, outHns: outHns, durHns: durHns, pos: pos}:
				}
			}
		}()

		const audioChunkStereoFrames = AudioSampleRate / 10 // 100ms interleaved audio chunks
		for job := range readyCh {
			if job.err != nil {
				w.Abort()
				return job.err
			}
			writeErr := w.WriteVideoFrameNV12(job.nv12, job.outHns, job.durHns)
			freeCh <- job.nv12
			if writeErr != nil {
				w.Abort()
				return writeErr
			}
			// Interleave streaming WSOLA-mixed audio up to the end of this video frame.
			if hasAudio && w.hasAudio {
				targetHns := job.outHns + job.durHns
				for ti, am := range audioMixers {
					for !am.Done() && am.EmittedHns() < targetHns {
						chunk, ok := am.NextChunk(audioChunkStereoFrames)
						if !ok {
							break
						}
						if err := w.WriteAudioChunkOnTrack(ti, chunk); err != nil {
							w.Abort()
							return err
						}
					}
				}
			}
			if onProgress != nil {
				onProgress(float64(job.pos+1) / float64(len(indices)+1))
			}
		}

		// Drain any remaining tail audio chunks before finalizing the MP4 container.
		if hasAudio && w.hasAudio {
			for ti, am := range audioMixers {
				for !am.Done() {
					chunk, ok := am.NextChunk(audioChunkStereoFrames)
					if !ok {
						break
					}
					if err := w.WriteAudioChunkOnTrack(ti, chunk); err != nil {
						w.Abort()
						return err
					}
				}
			}
		}
		for _, am := range audioMixers {
			if err := am.Err(); err != nil {
				w.Abort()
				return err
			}
		}
		if onProgress != nil {
			onProgress(1.0)
		}
		return w.Finalize()
	}
}
