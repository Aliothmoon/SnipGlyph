// Package input sends key presses to the foreground program.
package input

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32               = windows.NewLazySystemDLL("user32.dll")
	procSendInput        = user32.NewProc("SendInput")
	procGetAsyncKeyState = user32.NewProc("GetAsyncKeyState")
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
	n, _, err := procSendInput.Call(uintptr(len(keys)), uintptr(unsafe.Pointer(&keys[0])), unsafe.Sizeof(keys[0]))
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
	st, _, _ := procGetAsyncKeyState.Call(vkControl)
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

// WaitReleased waits until the user lets go of Win, Alt, Ctrl and Shift,
// so a shortcut sent next is not combined with them. It gives up with
// ErrKeysHeld after timeout.
func WaitReleased(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		held := false
		for _, vk := range []uintptr{0x5B, 0x5C, 0x12, 0x11, 0x10} { // LWin RWin Alt Ctrl Shift
			if s, _, _ := procGetAsyncKeyState.Call(vk); s&0x8000 != 0 {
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
