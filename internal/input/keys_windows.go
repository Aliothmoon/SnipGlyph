// Package input sends key presses to the foreground program.
package input

import (
	"SnipGlyph/internal/winapi"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
	"unsafe"
)

// ErrKeysHeld means modifier keys stayed down, so a shortcut could not be
// sent cleanly: Ctrl+C sent while Win is held is Win+Ctrl+C, which toggles
// the colour filter.
var ErrKeysHeld = errors.New("modifier keys still held")

// keyInput is a KEYBDINPUT wrapped in INPUT (40 bytes on amd64).
type keyInput struct {
	Type  uint32
	_     uint32
	Vk    uint16
	Scan  uint16
	Flags uint32
	Time  uint32
	Extra uintptr
	_     [8]byte
}

const (
	inputKeyboard = 1
	keyExtended   = 0x0001
	keyUp         = 0x0002
	vkControl     = 0x11
	vkRControl    = 0xA3
	scanControl   = 0x1D
	// vkMask is unassigned; used for Alt menu-bar masking and when Ctrl is already held.
	vkMask = 0xE8

	// MaskExtraInfo tags synthetic mask keystrokes injected by SnipGlyph so our own
	// WH_KEYBOARD_LL hook passes them straight through without re-triggering logic.
	MaskExtraInfo uintptr = 0x53474D41534B
)

func sendKeys(keys ...keyInput) error {
	for i := range keys {
		keys[i].Type = inputKeyboard
	}
	n, _, err := winapi.SendInput.Call(uintptr(len(keys)), uintptr(unsafe.Pointer(&keys[0])), unsafe.Sizeof(keys[0]))
	if int(n) != len(keys) {
		return fmt.Errorf("SendInput: %w", err)
	}
	return nil
}

// MaskHotkey sends a key nobody uses while a hotkey's modifiers are still
// down. Otherwise releasing Alt alone makes the focused program highlight
// its menu bar, and releasing Win alone opens Start. Call it as soon as the
// hotkey fires.
func MaskHotkey() {
	if err := sendKeys(
		keyInput{Vk: vkMask, Extra: MaskExtraInfo},
		keyInput{Vk: vkMask, Flags: keyUp, Extra: MaskExtraInfo},
	); err != nil {
		slog.Warn("mask hotkey", "err", err)
	}
}

// MaskWinKey suppresses the Windows 11 Start Menu when a Win+Mouse gesture finishes.
// On Windows 11 23H2+, unassigned VK 0xE8 (scan 0) is ignored by StartMenuExperienceHost
// for standalone Win-key suppression during swallowed mouse drags, whereas an extended
// VK_RCONTROL (0xA3, scan 0x1D) tap reliably marks the Win press as consumed in win32k
// without triggering OS shortcuts or PowerToys Find-My-Mouse (which watches Left Ctrl).
// If physical Ctrl is already held (e.g. Win+Ctrl+Drag), it falls back to vkMask so the
// user's physical Ctrl state is never prematurely released.
func MaskWinKey() {
	st, _, _ := winapi.GetAsyncKeyState.Call(vkControl)
	if st&0x8000 != 0 {
		MaskHotkey()
		return
	}
	if err := sendKeys(
		keyInput{Vk: vkRControl, Scan: scanControl, Flags: keyExtended, Extra: MaskExtraInfo},
		keyInput{Vk: vkRControl, Scan: scanControl, Flags: keyExtended | keyUp, Extra: MaskExtraInfo},
	); err != nil {
		slog.Warn("mask win key", "err", err)
	}
}

// Ctrl presses and releases Ctrl+key, key being a virtual-key code such as
// 'C' or 'V'.
func Ctrl(key uint16) error {
	return sendKeys(
		keyInput{Vk: vkControl},
		keyInput{Vk: key},
		keyInput{Vk: key, Flags: keyUp},
		keyInput{Vk: vkControl, Flags: keyUp},
	)
}

const (
	vkInsert   = 0x2D
	vkLShift   = 0xA0
	vkRShift   = 0xA1
	vkLControl = 0xA2
	vkLMenu    = 0xA4
	vkRMenu    = 0xA5
	vkLWin     = 0x5B
	vkRWin     = 0x5C
)

type heldMods struct {
	lctrl, rctrl   bool
	lalt, ralt     bool
	lshift, rshift bool
	lwin, rwin     bool
}

func sampleHeldMods() heldMods {
	down := func(vk uintptr) bool {
		st, _, _ := winapi.GetAsyncKeyState.Call(vk)
		return st&0x8000 != 0
	}
	return heldMods{
		lctrl:  down(vkLControl),
		rctrl:  down(vkRControl),
		lalt:   down(vkLMenu),
		ralt:   down(vkRMenu),
		lshift: down(vkLShift),
		rshift: down(vkRShift),
		lwin:   down(vkLWin),
		rwin:   down(vkRWin),
	}
}

func (m heldMods) anyDown() bool {
	return m.lctrl || m.rctrl || m.lalt || m.ralt || m.lshift || m.rshift || m.lwin || m.rwin
}

func makeKey(vk uint16, up bool) keyInput {
	var flags uint32
	if up {
		flags |= keyUp
	}
	switch vk {
	case vkInsert, vkRControl, vkRMenu, vkRShift, vkLWin, vkRWin:
		flags |= keyExtended
	}
	return keyInput{Vk: vk, Flags: flags}
}

// buildChordInputs builds a safe sequence for a Ctrl/Shift chord, releasing any conflicting
// physical modifiers first. Ctrl is pressed before Alt is released so Windows does not treat
// Alt-up as SC_KEYMENU focus activation.
func buildChordInputs(targetVK uint16, needCtrl, needShift bool, held heldMods) []keyInput {
	ctrlHeld := held.lctrl || held.rctrl
	shiftHeld := held.lshift || held.rshift
	keys := make([]keyInput, 0, 14)

	if needCtrl && !ctrlHeld {
		keys = append(keys, makeKey(vkRControl, false))
	}
	if !needCtrl {
		if held.lctrl {
			keys = append(keys, makeKey(vkLControl, true))
		}
		if held.rctrl {
			keys = append(keys, makeKey(vkRControl, true))
		}
	}
	if held.lalt {
		keys = append(keys, makeKey(vkLMenu, true))
	}
	if held.ralt {
		keys = append(keys, makeKey(vkRMenu, true))
	}
	if held.lwin {
		keys = append(keys, makeKey(vkLWin, true))
	}
	if held.rwin {
		keys = append(keys, makeKey(vkRWin, true))
	}
	if !needShift {
		if held.lshift {
			keys = append(keys, makeKey(vkLShift, true))
		}
		if held.rshift {
			keys = append(keys, makeKey(vkRShift, true))
		}
	}
	if needShift && !shiftHeld {
		keys = append(keys, makeKey(vkLShift, false))
	}
	keys = append(keys, makeKey(targetVK, false))
	keys = append(keys, makeKey(targetVK, true))
	if needShift && !shiftHeld {
		keys = append(keys, makeKey(vkLShift, true))
	}
	if needCtrl && !ctrlHeld {
		keys = append(keys, makeKey(vkRControl, true))
	}
	return keys
}

// SendCopyShortcut synthesizes "ctrl+c", "ctrl+insert", or "ctrl+shift+c" cleanly.
func SendCopyShortcut(shortcut string) error {
	held := sampleHeldMods()
	var keys []keyInput
	switch shortcut {
	case "none":
		return nil
	case "ctrl+insert", "ctrl_insert":
		keys = buildChordInputs(vkInsert, true, false, held)
	case "ctrl+shift+c", "ctrl_shift_c":
		keys = buildChordInputs('C', true, true, held)
	default:
		keys = buildChordInputs('C', true, false, held)
	}
	if len(keys) == 0 {
		return nil
	}
	return sendKeys(keys...)
}

// SendPasteShortcut synthesizes "ctrl+v", "shift+insert", or "ctrl+shift+v" cleanly.
func SendPasteShortcut(shortcut string) error {
	held := sampleHeldMods()
	var keys []keyInput
	switch shortcut {
	case "shift+insert", "shift_insert":
		keys = buildChordInputs(vkInsert, false, true, held)
	case "ctrl+shift+v", "ctrl_shift_v":
		keys = buildChordInputs('V', true, true, held)
	default:
		keys = buildChordInputs('V', true, false, held)
	}
	if len(keys) == 0 {
		return nil
	}
	return sendKeys(keys...)
}

// SendCut synthesizes Ctrl+X safely while clearing stray held modifiers.
func SendCut() error {
	keys := buildChordInputs('X', true, false, sampleHeldMods())
	if len(keys) == 0 {
		return nil
	}
	return sendKeys(keys...)
}

// WaitModifiersBrief waits briefly (typically 150ms) for physical modifier keys to release
// after a global hotkey fires, returning true if all modifiers were released in time.
func WaitModifiersBrief(timeout time.Duration) bool {
	if !sampleHeldMods().anyDown() {
		return true
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		if !sampleHeldMods().anyDown() {
			time.Sleep(5 * time.Millisecond)
			return true
		}
	}
	return !sampleHeldMods().anyDown()
}

// WaitReleased waits until the user lets go of Win, Alt, Ctrl and Shift,
// so a shortcut sent next is not combined with them. It gives up with
// ErrKeysHeld after timeout.
func WaitReleased(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		held := false
		for _, vk := range []uintptr{0x5B, 0x5C, 0x12, 0x11, 0x10} { // LWin RWin Alt Ctrl Shift
			if s, _, _ := winapi.GetAsyncKeyState.Call(vk); s&0x8000 != 0 {
				held = true
				break
			}
		}
		if !held {
			return nil
		}
		if time.Now().After(deadline) {
			return ErrKeysHeld
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(15 * time.Millisecond):
		}
	}
}
