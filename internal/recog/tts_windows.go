//go:build windows

package recog

import (
	"errors"
	"strings"
	"syscall"
	"unsafe"

	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/winapi"
)

// Read-aloud through the Windows SAPI 5 voice (ISpVoice), which is in-process COM: no helper
// process, nothing to install.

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

// SPEAKFLAGS from sapi53.h.
const (
	spfAsync          = 1 << 0
	spfPurgeBeforeSpk = 1 << 1
	spfIsNotXML       = 1 << 4
)

// ISpVoice vtable slots, checked against ISpVoiceVtbl in the Windows SDK's sapi53.h:
// IUnknown 0-2, ISpNotifySource 3-9, ISpEventSource 10-12, then ISpVoice.
const (
	slotVoiceRelease       = 2
	slotVoicePause         = 16
	slotVoiceResume        = 17
	slotVoiceSpeak         = 20
	slotVoiceSetVolume     = 30
	slotVoiceWaitUntilDone = 32
)

// sapiVoice is one ISpVoice. All of its methods must run on the OS thread that created it.
type sapiVoice struct {
	p      unsafe.Pointer
	coInit bool
	text   []uint16 // the utterance being spoken, kept alive while SAPI may still read it
}

// newSAPIVoice creates a voice on the calling thread, which must be locked to its goroutine.
func newSAPIVoice() (voice, error) {
	hr, _, _ := winapi.CoInitializeEx.Call(0, 0) // COINIT_MULTITHREADED
	v := &sapiVoice{coInit: hr == 0 || hr == 1}
	hr, _, _ = winapi.CoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidSpVoice)),
		0,
		0x17, // CLSCTX_ALL
		uintptr(unsafe.Pointer(&iidISpVoice)),
		uintptr(unsafe.Pointer(&v.p)),
	)
	if err := com.HRESULT(hr).Err("CoCreateInstance(SpVoice)"); err != nil || v.p == nil {
		v.close()
		if err == nil {
			err = errors.New("CoCreateInstance(SpVoice): no voice")
		}
		return nil, err
	}
	return v, nil
}

// speak drops whatever the voice is reading and starts text, returning at once. The text is
// read literally, never as SAPI XML, so recognised text that starts with "<" is still spoken.
func (v *sapiVoice) speak(text string) error {
	u16, err := syscall.UTF16FromString(strings.ReplaceAll(text, "\x00", ""))
	if err != nil {
		return err
	}
	hr := com.CallHR(v.p, slotVoiceSpeak, uintptr(unsafe.Pointer(&u16[0])), spfAsync|spfPurgeBeforeSpk|spfIsNotXML, 0)
	v.text = u16
	return hr.Err("ISpVoice::Speak")
}

func (v *sapiVoice) pause()  { com.Call(v.p, slotVoicePause) }
func (v *sapiVoice) resume() { com.Call(v.p, slotVoiceResume) }

// purge stops the voice and empties its queue: Speak with no text and SPF_PURGEBEFORESPEAK.
// Async, so it cannot wait on a paused voice.
func (v *sapiVoice) purge() {
	com.Call(v.p, slotVoiceSpeak, 0, spfAsync|spfPurgeBeforeSpk, 0)
}

// done reports whether the voice has finished everything it was given.
func (v *sapiVoice) done() bool {
	return com.CallHR(v.p, slotVoiceWaitUntilDone, 0) == com.S_OK
}

func (v *sapiVoice) close() {
	if v.p != nil {
		com.Call(v.p, slotVoiceRelease)
		v.p = nil
	}
	v.text = nil
	if v.coInit {
		winapi.CoUninitialize.Call()
		v.coInit = false
	}
}
