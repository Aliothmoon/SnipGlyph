//go:build windows

package recorder

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Pure-Go Windows COM WASAPI capture (CGO_ENABLED=0) supporting both:
//   - System audio loopback (`eRender` + `AUDCLNT_STREAMFLAGS_LOOPBACK`)
//   - Microphone input (`eCapture`)
// Output is normalized to canonical 48000 Hz stereo signed 16-bit PCM so both tracks can be
// independently mixed, muted, and speed-adjusted in playback and Media Foundation AAC export.

var (
	ole32Audio          = windows.NewLazySystemDLL("ole32.dll")
	procCoInitExAudio   = ole32Audio.NewProc("CoInitializeEx")
	procCoUninitAudio   = ole32Audio.NewProc("CoUninitialize")
	procCoCreateInstAud = ole32Audio.NewProc("CoCreateInstance")
	procCoTaskMemFreeA  = ole32Audio.NewProc("CoTaskMemFree")
)

const (
	coinitMultithreaded       = 0x0
	clsctxAll                 = 0x17
	eRender                   = 0
	eCapture                  = 1
	eConsole                  = 0
	audclntShareModeShared    = 0
	audclntStreamFlagsLoopbck = 0x00020000
	audclntBufferSilent       = 0x00000002
	waveFormatPCM             = 1
	waveFormatIEEEFloat       = 3
	waveFormatExtensible      = 0xFFFE
)

type guid struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var (
	clsidMMDeviceEnumerator = guid{0xBCDE0395, 0xE52F, 0x467C, [8]byte{0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E}}
	iidIMMDeviceEnumerator  = guid{0xA95664D2, 0x9614, 0x4F35, [8]byte{0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6}}
	iidIAudioClient         = guid{0x1CB9AD4C, 0xDBFA, 0x4C32, [8]byte{0xB1, 0x78, 0xC2, 0xF5, 0x68, 0xA7, 0x03, 0xB2}}
	iidIAudioCaptureClient  = guid{0xC8ADBD64, 0xE71E, 0x48A0, [8]byte{0xA4, 0xDE, 0x18, 0x5C, 0x39, 0x5C, 0xD3, 0x17}}
	ksdataformatSubPCM      = guid{0x00000001, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	ksdataformatSubFloat    = guid{0x00000003, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
)

type waveFormatEx struct {
	WFormatTag      uint16
	NChannels       uint16
	NSamplesPerSec  uint32
	NAvgBytesPerSec uint32
	NBlockAlign     uint16
	WBitsPerSample  uint16
	CbSize          uint16
}

type waveFormatExtensibleStruct struct {
	Format      waveFormatEx
	Samples     uint16
	ChannelMask uint32
	SubFormat   guid
}

type comObj struct {
	vtbl *uintptr
}

func vtblMethod(obj unsafe.Pointer, idx uintptr) uintptr {
	vtbl := *(**uintptr)(obj)
	return *(*uintptr)(unsafe.Add(unsafe.Pointer(vtbl), idx*unsafe.Sizeof(uintptr(0))))
}

func comRelease(obj unsafe.Pointer) {
	if obj != nil {
		syscall.SyscallN(vtblMethod(obj, 2), uintptr(obj))
	}
}

// WASAPITrack records one audio endpoint (loopback or microphone) into a raw 48kHz stereo S16LE PCM file.
type WASAPITrack struct {
	loopback bool
	outPath  string
	onError  func(error)

	mu     sync.Mutex
	paused bool
	stopCh chan struct{}
	doneCh chan struct{}
	err    error
}

// StartWASAPITrack spawns a dedicated COM thread recording either system loopback or default mic.
func StartWASAPITrack(outPath string, loopback bool) *WASAPITrack {
	return StartWASAPITrackWithError(outPath, loopback, nil)
}

// StartWASAPITrackWithError spawns a WASAPI capture track and invokes onError if device initialization
// or audio capture fails (for example, missing audio endpoint, unplugged headset, or disk write failure).
func StartWASAPITrackWithError(outPath string, loopback bool, onError func(error)) *WASAPITrack {
	t := &WASAPITrack{
		loopback: loopback,
		outPath:  outPath,
		onError:  onError,
		stopCh:   make(chan struct{}),
		doneCh:   make(chan struct{}),
	}
	go t.run()
	return t
}

func (t *WASAPITrack) setErr(err error) {
	if err == nil {
		return
	}
	t.mu.Lock()
	if t.err == nil {
		t.err = err
	}
	t.mu.Unlock()
}

// Err returns any audio initialization or capture error encountered by this track.
func (t *WASAPITrack) Err() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.err
}

// OutputPath returns the destination PCM file path for this track.
func (t *WASAPITrack) OutputPath() string {
	if t == nil {
		return ""
	}
	return t.outPath
}

// SetPaused pauses or resumes appending captured audio samples.
func (t *WASAPITrack) SetPaused(p bool) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.paused = p
	t.mu.Unlock()
}

// Stop stops the WASAPI capture thread cleanly and flushes the PCM output file.
func (t *WASAPITrack) Stop() error {
	if t == nil {
		return nil
	}
	select {
	case <-t.stopCh:
	default:
		close(t.stopCh)
	}
	<-t.doneCh
	return t.Err()
}

func (t *WASAPITrack) run() {
	defer func() {
		err := t.Err()
		close(t.doneCh)
		if err != nil && t.onError != nil {
			t.onError(err)
		}
	}()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := ole32Audio.Load(); err != nil {
		t.setErr(fmt.Errorf("load ole32.dll: %w", err))
		return
	}
	hr, _, _ := procCoInitExAudio.Call(0, coinitMultithreaded)
	if hr == 0 || hr == 1 {
		defer procCoUninitAudio.Call()
	}

	var enumPtr unsafe.Pointer
	hr, _, _ = procCoCreateInstAud.Call(
		uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)),
		0,
		clsctxAll,
		uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)),
		uintptr(unsafe.Pointer(&enumPtr)),
	)
	if int32(hr) < 0 || enumPtr == nil {
		t.setErr(fmt.Errorf("WASAPI CoCreateInstance(MMDeviceEnumerator) failed: 0x%08x", uint32(hr)))
		return
	}
	defer comRelease(enumPtr)

	dataFlow := uintptr(eCapture)
	streamFlags := uintptr(0)
	if t.loopback {
		dataFlow = eRender
		streamFlags = audclntStreamFlagsLoopbck
	}

	// IMMDeviceEnumerator::GetDefaultAudioEndpoint (vtbl slot 4)
	var devPtr unsafe.Pointer
	hr, _, _ = syscall.SyscallN(vtblMethod(enumPtr, 4), uintptr(enumPtr), dataFlow, eConsole, uintptr(unsafe.Pointer(&devPtr)))
	if int32(hr) < 0 || devPtr == nil {
		t.setErr(fmt.Errorf("未找到可用默认音频设备 (0x%08x)", uint32(hr)))
		return
	}
	defer comRelease(devPtr)

	// IMMDevice::Activate (vtbl slot 3) -> IAudioClient
	var clientPtr unsafe.Pointer
	hr, _, _ = syscall.SyscallN(
		vtblMethod(devPtr, 3),
		uintptr(devPtr),
		uintptr(unsafe.Pointer(&iidIAudioClient)),
		clsctxAll,
		0,
		uintptr(unsafe.Pointer(&clientPtr)),
	)
	if int32(hr) < 0 || clientPtr == nil {
		t.setErr(fmt.Errorf("激活音频设备失败 (0x%08x)", uint32(hr)))
		return
	}
	defer comRelease(clientPtr)

	// IAudioClient::GetMixFormat (vtbl slot 8)
	var fmtPtr *waveFormatEx
	hr, _, _ = syscall.SyscallN(vtblMethod(clientPtr, 8), uintptr(clientPtr), uintptr(unsafe.Pointer(&fmtPtr)))
	if int32(hr) < 0 || fmtPtr == nil {
		t.setErr(fmt.Errorf("获取音频混音格式失败 (0x%08x)", uint32(hr)))
		return
	}
	defer procCoTaskMemFreeA.Call(uintptr(unsafe.Pointer(fmtPtr)))

	srcRate := int(fmtPtr.NSamplesPerSec)
	srcCh := int(fmtPtr.NChannels)
	srcBits := int(fmtPtr.WBitsPerSample)
	isFloat := fmtPtr.WFormatTag == waveFormatIEEEFloat
	if fmtPtr.WFormatTag == waveFormatExtensible && fmtPtr.CbSize >= 22 {
		ext := (*waveFormatExtensibleStruct)(unsafe.Pointer(fmtPtr))
		if ext.SubFormat == ksdataformatSubFloat {
			isFloat = true
		} else if ext.SubFormat == ksdataformatSubPCM {
			isFloat = false
		}
	}
	if srcRate <= 0 || srcCh <= 0 {
		t.setErr(fmt.Errorf("音频设备返回无效采样格式 (rate=%d, ch=%d)", srcRate, srcCh))
		return
	}

	// IAudioClient::Initialize (vtbl slot 3): 100ms buffer (1,000,000 * 100ns)
	hnsBuf := int64(1000000)
	hr, _, _ = syscall.SyscallN(
		vtblMethod(clientPtr, 3),
		uintptr(clientPtr),
		audclntShareModeShared,
		streamFlags,
		uintptr(hnsBuf),
		0,
		uintptr(unsafe.Pointer(fmtPtr)),
		0,
	)
	if int32(hr) < 0 {
		t.setErr(fmt.Errorf("初始化音频采集流失败 (0x%08x)", uint32(hr)))
		return
	}

	// IAudioClient::GetService (vtbl slot 14) -> IAudioCaptureClient
	var capPtr unsafe.Pointer
	hr, _, _ = syscall.SyscallN(
		vtblMethod(clientPtr, 14),
		uintptr(clientPtr),
		uintptr(unsafe.Pointer(&iidIAudioCaptureClient)),
		uintptr(unsafe.Pointer(&capPtr)),
	)
	if int32(hr) < 0 || capPtr == nil {
		t.setErr(fmt.Errorf("获取音频采集客户端失败 (0x%08x)", uint32(hr)))
		return
	}
	defer comRelease(capPtr)

	f, err := os.Create(t.outPath)
	if err != nil {
		t.setErr(fmt.Errorf("创建音频缓存文件失败: %w", err))
		return
	}
	defer f.Close()

	// IAudioClient::Start (vtbl slot 10)
	hr, _, _ = syscall.SyscallN(vtblMethod(clientPtr, 10), uintptr(clientPtr))
	if int32(hr) < 0 {
		t.setErr(fmt.Errorf("启动音频采集失败 (0x%08x)", uint32(hr)))
		return
	}
	defer syscall.SyscallN(vtblMethod(clientPtr, 11), uintptr(clientPtr)) // Stop

	ticker := time.NewTicker(12 * time.Millisecond)
	defer ticker.Stop()

	var writeBuf []byte
	for {
		select {
		case <-t.stopCh:
			return
		case <-ticker.C:
			for {
				// IAudioCaptureClient::GetNextPacketSize (vtbl slot 5)
				var pktFrames uint32
				hr, _, _ = syscall.SyscallN(vtblMethod(capPtr, 5), uintptr(capPtr), uintptr(unsafe.Pointer(&pktFrames)))
				if int32(hr) < 0 {
					t.setErr(fmt.Errorf("音频设备已断开或采集异常 (0x%08x)", uint32(hr)))
					return
				}
				if pktFrames == 0 {
					break
				}
				// IAudioCaptureClient::GetBuffer (vtbl slot 3)
				var dataPtr *byte
				var numFrames uint32
				var flags uint32
				var devPos, qpcPos uint64
				hr, _, _ = syscall.SyscallN(
					vtblMethod(capPtr, 3),
					uintptr(capPtr),
					uintptr(unsafe.Pointer(&dataPtr)),
					uintptr(unsafe.Pointer(&numFrames)),
					uintptr(unsafe.Pointer(&flags)),
					uintptr(unsafe.Pointer(&devPos)),
					uintptr(unsafe.Pointer(&qpcPos)),
				)
				if int32(hr) < 0 {
					t.setErr(fmt.Errorf("读取音频缓冲区失败 (0x%08x)", uint32(hr)))
					return
				}
				t.mu.Lock()
				paused := t.paused
				t.mu.Unlock()

				var writeErr error
				if !paused && numFrames > 0 {
					nBytes := int(numFrames) * srcCh * (srcBits / 8)
					var srcBytes []byte
					if dataPtr != nil && flags&audclntBufferSilent == 0 {
						srcBytes = unsafe.Slice(dataPtr, nBytes)
					}
					pcm := convertToCanonical48kStereoS16(srcBytes, int(numFrames), srcRate, srcCh, srcBits, isFloat)
					if len(pcm) > 0 {
						writeBuf = writeBuf[:0]
						for _, s := range pcm {
							writeBuf = binary.LittleEndian.AppendUint16(writeBuf, uint16(s))
						}
						if _, err := f.Write(writeBuf); err != nil {
							writeErr = fmt.Errorf("写入音频缓存失败: %w", err)
						}
					}
				}
				// IAudioCaptureClient::ReleaseBuffer (vtbl slot 4)
				syscall.SyscallN(vtblMethod(capPtr, 4), uintptr(capPtr), uintptr(numFrames))
				if writeErr != nil {
					t.setErr(writeErr)
					return
				}
			}
		}
	}
}

func convertToCanonical48kStereoS16(src []byte, frames, srcRate, srcCh, srcBits int, isFloat bool) []int16 {
	outFrames := int(math.Round(float64(frames) * float64(AudioSampleRate) / float64(srcRate)))
	if outFrames <= 0 {
		return nil
	}
	out := make([]int16, outFrames*AudioChannels)
	if len(src) == 0 {
		return out // Silence packet preserves timeline alignment!
	}
	bytesPerSample := srcBits / 8
	frameStride := srcCh * bytesPerSample
	readSample := func(frameIdx, ch int) float64 {
		if ch >= srcCh {
			ch = srcCh - 1
		}
		off := frameIdx*frameStride + ch*bytesPerSample
		if off+bytesPerSample > len(src) {
			return 0
		}
		if isFloat && srcBits == 32 {
			u := binary.LittleEndian.Uint32(src[off : off+4])
			return float64(math.Float32frombits(u))
		}
		if srcBits == 16 {
			return float64(int16(binary.LittleEndian.Uint16(src[off:off+2]))) / 32768.0
		}
		if srcBits == 32 {
			return float64(int32(binary.LittleEndian.Uint32(src[off:off+4]))) / 2147483648.0
		}
		return 0
	}

	ratio := float64(frames) / float64(outFrames)
	for i := 0; i < outFrames; i++ {
		sf := int(float64(i) * ratio)
		if sf >= frames {
			sf = frames - 1
		}
		l := readSample(sf, 0)
		r := l
		if srcCh >= 2 {
			r = readSample(sf, 1)
		}
		out[i*2] = clampInt16(l * 32767.0)
		out[i*2+1] = clampInt16(r * 32767.0)
	}
	return out
}

func clampInt16(v float64) int16 {
	if v > 32767 {
		return 32767
	}
	if v < -32768 {
		return -32768
	}
	return int16(math.Round(v))
}
