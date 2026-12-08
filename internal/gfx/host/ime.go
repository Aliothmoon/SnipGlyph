//go:build windows

package host

import (
	"unicode/utf16"
	"unsafe"

	"SnipGlyph/internal/winapi"
	"golang.org/x/sys/windows"
)

var (
	modImm32                    = windows.NewLazySystemDLL("imm32.dll")
	procImmGetContext           = modImm32.NewProc("ImmGetContext")
	procImmReleaseContext       = modImm32.NewProc("ImmReleaseContext")
	procImmAssociateContextEx   = modImm32.NewProc("ImmAssociateContextEx")
	procImmSetCompositionWindow = modImm32.NewProc("ImmSetCompositionWindow")
	procImmSetCandidateWindow   = modImm32.NewProc("ImmSetCandidateWindow")
	procImmGetCompositionStrW   = modImm32.NewProc("ImmGetCompositionStringW")
	procImmNotifyIME            = modImm32.NewProc("ImmNotifyIME")
)

const (
	iaceDefault = 0x0010

	iscShowUICompositionWindow = 0x80000000
	iscShowUICandidateWindow   = 0x00000001

	cfsPoint    = 0x0002
	cfsForcePos = 0x0020
	cfsExclude  = 0x0080

	gcsCompStr   = 0x0008
	gcsCursorPos = 0x0080
	gcsResultStr = 0x0800

	niCompositionStr = 0x0015
	cpsComplete      = 0x0001
	cpsCancel        = 0x0004
)

type compositionForm struct {
	Style      uint32
	CurrentPos pointW
	Area       rectW
}

type candidateForm struct {
	Index      uint32
	Style      uint32
	CurrentPos pointW
	Area       rectW
}

// SetIMEEnabled associates or disassociates the default IMM32 context for hwnd.
// Disabling IME when no text input is focused prevents Chinese IMEs from
// swallowing navigation keys and single-key shortcuts.
func SetIMEEnabled(hwnd uintptr, enabled bool) {
	if hwnd == 0 {
		return
	}
	if enabled {
		if himc, _, _ := procImmGetContext.Call(hwnd); himc != 0 {
			procImmReleaseContext.Call(hwnd, himc)
			return
		}
		procImmAssociateContextEx.Call(hwnd, 0, iaceDefault)
		// If hwnd already holds keyboard focus, notify Windows TSF/IMM32 that
		// the restored IME context is active immediately without requiring a focus toggle.
		if focused, _, _ := procGetFocus.Call(); focused == hwnd {
			winapi.DefWindowProcW.
				Call(hwnd, wmIMESetContext, 1, iscShowUICandidateWindow)
		}
		return
	}
	if himc, _, _ := procImmGetContext.Call(hwnd); himc != 0 {
		procImmNotifyIME.Call(himc, niCompositionStr, cpsComplete, 0)
		procImmReleaseContext.Call(hwnd, himc)
	}
	procImmAssociateContextEx.Call(hwnd, 0, 0)
}

// SetIMECaret positions both the IME composition window and candidate popup at
// the client-area pixel coordinates of the active text caret.
func SetIMECaret(hwnd uintptr, xPx, yPx, lineHPx int32) {
	himc, _, _ := procImmGetContext.Call(hwnd)
	if himc == 0 {
		return
	}
	defer procImmReleaseContext.Call(hwnd, himc)

	cf := compositionForm{
		Style:      cfsPoint,
		CurrentPos: pointW{X: xPx, Y: yPx},
	}
	procImmSetCompositionWindow.Call(himc, uintptr(unsafe.Pointer(&cf)))

	// CFS_EXCLUDE asks Microsoft Pinyin / Sogou / Weasel not to cover the caret line.
	cand := candidateForm{
		Index:      0,
		Style:      cfsExclude,
		CurrentPos: pointW{X: xPx, Y: yPx + lineHPx},
		Area:       rectW{Left: xPx, Top: yPx, Right: xPx + 2, Bottom: yPx + lineHPx + 4},
	}
	procImmSetCandidateWindow.Call(himc, uintptr(unsafe.Pointer(&cand)))
}

// CancelIMEComposition aborts any in-progress IME composition cleanly.
func CancelIMEComposition(hwnd uintptr) {
	if himc, _, _ := procImmGetContext.Call(hwnd); himc != 0 {
		procImmNotifyIME.Call(himc, niCompositionStr, cpsCancel, 0)
		procImmReleaseContext.Call(hwnd, himc)
	}
}

// ReadIMEComposition extracts active composition pre-edit text and/or committed result text
// from a WM_IME_COMPOSITION message on hwnd.
func ReadIMEComposition(hwnd uintptr, lparam uintptr) (comp string, compCursor int, hasComp bool, result string, hasResult bool) {
	return readIMEComposition(hwnd, lparam)
}

func readIMEComposition(hwnd uintptr, lparam uintptr) (comp string, compCursor int, hasComp bool, result string, hasResult bool) {
	himc, _, _ := procImmGetContext.Call(hwnd)
	if himc == 0 {
		return
	}
	defer procImmReleaseContext.Call(hwnd, himc)

	if lparam&gcsResultStr != 0 {
		result = getImmString(himc, gcsResultStr)
		hasResult = true
	}
	if lparam&gcsCompStr != 0 {
		comp = getImmString(himc, gcsCompStr)
		hasComp = true
		if lparam&gcsCursorPos != 0 {
			r1, _, _ := procImmGetCompositionStrW.Call(himc, gcsCursorPos, 0, 0)
			if int32(r1) >= 0 {
				compCursor = int(r1)
			}
		} else {
			compCursor = len([]rune(comp))
		}
	}
	return
}

func getImmString(himc uintptr, flag uintptr) string {
	bytes, _, _ := procImmGetCompositionStrW.Call(himc, flag, 0, 0)
	if int32(bytes) <= 0 {
		return ""
	}
	buf := make([]uint16, int(bytes)/2)
	if len(buf) == 0 {
		return ""
	}
	procImmGetCompositionStrW.Call(himc, flag, uintptr(unsafe.Pointer(&buf[0])), bytes)
	return string(utf16.Decode(buf))
}
