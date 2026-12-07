//go:build windows

package recog

import (
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

// Pure-Go Windows SAPI 5 COM TTS (`ISpVoice::Speak`) for instant zero-dependency read-aloud
// in Translation and OCR windows.

var (
	ole32TTS       = syscall.NewLazyDLL("ole32.dll")
	procCoInitTTS  = ole32TTS.NewProc("CoInitializeEx")
	procCoUninitT  = ole32TTS.NewProc("CoUninitialize")
	procCoCreateT  = ole32TTS.NewProc("CoCreateInstance")
)

type ttsGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var (
	clsidSpVoice = ttsGUID{0x96749377, 0x3391, 0x11D2, [8]byte{0x9E, 0xE3, 0x00, 0xC0, 0x4F, 0x79, 0x73, 0x96}}
	iidISpVoice  = ttsGUID{0x6C44DF74, 0x72B9, 0x4992, [8]byte{0xA1, 0xEC, 0xEF, 0x99, 0x6E, 0x04, 0x22, 0xD4}}
)

const (
	spfDefault        = 0
	spfAsync          = 1 << 0
	spfPurgeBeforeSpk = 1 << 1
)

var (
	ttsMu       sync.Mutex
	ttsCancelCh chan struct{}
)

func ttsVtbl(obj unsafe.Pointer, idx uintptr) uintptr {
	vtbl := *(**uintptr)(obj)
	return *(*uintptr)(unsafe.Add(unsafe.Pointer(vtbl), idx*unsafe.Sizeof(uintptr(0))))
}

// SpeakAsync speaks `text` aloud asynchronously via Windows SAPI 5 ISpVoice, interrupting any prior utterance.
func SpeakAsync(text string) {
	if text == "" {
		return
	}
	StopSpeaking()
	ttsMu.Lock()
	cancel := make(chan struct{})
	ttsCancelCh = cancel
	ttsMu.Unlock()

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		hr, _, _ := procCoInitTTS.Call(0, 0)
		if hr == 0 || hr == 1 {
			defer procCoUninitT.Call()
		}
		var voice unsafe.Pointer
		hr, _, _ = procCoCreateT.Call(
			uintptr(unsafe.Pointer(&clsidSpVoice)),
			0,
			0x17, // CLSCTX_ALL
			uintptr(unsafe.Pointer(&iidISpVoice)),
			uintptr(unsafe.Pointer(&voice)),
		)
		if int32(hr) < 0 || voice == nil {
			return
		}
		defer syscall.SyscallN(ttsVtbl(voice, 2), uintptr(voice)) // Release

		u16, err := syscall.UTF16PtrFromString(text)
		if err != nil {
			return
		}
		// ISpVoice::Speak is vtbl slot 20 (after IUnknown 0..2, ISpEventSource 3..12, ISpVoice methods 13..19).
		// Using SPF_PURGEBEFORESPEAK synchronously inside this background goroutine avoids COM lifetime hazards!
		select {
		case <-cancel:
			return
		default:
		}
		syscall.SyscallN(ttsVtbl(voice, 20), uintptr(voice), uintptr(unsafe.Pointer(u16)), spfPurgeBeforeSpk, 0)
	}()
}

// StopSpeaking cancels pending queued TTS playback.
func StopSpeaking() {
	ttsMu.Lock()
	if ttsCancelCh != nil {
		close(ttsCancelCh)
		ttsCancelCh = nil
	}
	ttsMu.Unlock()
}
