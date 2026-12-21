//go:build windows

package selbar

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"SnipGlyph/internal/winapi"
	"SnipGlyph/internal/winclip"
)

const (
	whKeyboardLLSel = 13
	whMouseLLSel    = 14
	hcActionSel     = 0

	wmQuitSel        = 0x0012
	wmUserSel        = 0x0400
	wmKeyDownSel     = 0x0100
	wmSysKeyDownSel  = 0x0104
	wmMouseMoveSel   = 0x0200
	wmLButtonDownSel = 0x0201
	wmLButtonUpSel   = 0x0202
	wmRButtonDownSel = 0x0204
	wmMButtonDownSel = 0x0207
	wmMouseWheelSel  = 0x020A
	wmXButtonDownSel = 0x020B
	wmMouseHWheelSel = 0x020E

	llmhfInjectedSel = 0x00000001
	llkhfInjectedSel = 0x00000010
	llkhfLowerILSel  = 0x00000002

	hookQueueSize = 512
)

type msllSel struct {
	Pt          winPoint
	MouseData   uint32
	Flags       uint32
	Time        uint32
	DwExtraInfo uintptr
}

type kbdllSel struct {
	VkCode      uint32
	ScanCode    uint32
	Flags       uint32
	Time        uint32
	DwExtraInfo uintptr
}

type msgSel struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      winPoint
}

var (
	selHookCBOnce sync.Once
	selMouseCB    uintptr
	selKbdCB      uintptr

	activeHookMu sync.Mutex
	activeHookCh chan RawMouseEvent

	hookSuspended     atomic.Bool
	hookBarActive     atomic.Bool
	hookLeftDown      atomic.Bool
	hookDownX         atomic.Int32
	hookDownY         atomic.Int32
	hookDragExceeded  atomic.Bool
	hookDragSawIBeam  atomic.Bool
	hookLastCursorMs  atomic.Uint32
)

// isDismissKey reports whether pressing vk while the floating toolbar is visible should dismiss it.
// Pure modifiers, lock keys, PrintScreen, and media keys are ignored so modifier chords still work.
func isDismissKey(vk uint32) bool {
	switch {
	case vk >= 0x10 && vk <= 0x12: // Shift, Ctrl, Alt
		return false
	case vk >= 0xA0 && vk <= 0xA5: // L/R Shift, Ctrl, Alt
		return false
	case vk == 0x5B || vk == 0x5C: // L/R Win
		return false
	case vk == 0x14 || vk == 0x90 || vk == 0x91: // Caps/Num/Scroll Lock
		return false
	case vk == 0x2C: // Print Screen
		return false
	case vk >= 0xAD && vk <= 0xB3: // Volume & Media keys
		return false
	default:
		return true
	}
}

// MouseHook runs dedicated low-level observational mouse and keyboard hooks on an isolated
// Win32 message thread, pushing non-blocking snapshots to Events().
type MouseHook struct {
	threadID uint32
	events   chan RawMouseEvent
	done     chan struct{}
}

// StartMouseHook installs WH_MOUSE_LL and WH_KEYBOARD_LL on a dedicated OS thread.
func StartMouseHook() (*MouseHook, error) {
	ch := make(chan RawMouseEvent, hookQueueSize)
	activeHookMu.Lock()
	if activeHookCh != nil {
		activeHookMu.Unlock()
		return nil, fmt.Errorf("selection mouse hook already active")
	}
	activeHookCh = ch
	activeHookMu.Unlock()

	resetHookAtomics()

	ready := make(chan struct {
		tid uint32
		err error
	}, 1)
	done := make(chan struct{})

	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		// Create thread message queue before signalling ready so Stop() cannot miss WM_USER.
		var msg msgSel
		winapi.PeekMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, 0)

		selHookCBOnce.Do(func() {
			selMouseCB = syscall.NewCallback(selMouseProc)
			selKbdCB = syscall.NewCallback(selKeyboardProc)
		})

		hMouse, _, err := winapi.SetWindowsHookExW.Call(whMouseLLSel, selMouseCB, 0, 0)
		if hMouse == 0 {
			activeHookMu.Lock()
			if activeHookCh == ch {
				activeHookCh = nil
			}
			activeHookMu.Unlock()
			ready <- struct {
				tid uint32
				err error
			}{err: fmt.Errorf("SetWindowsHookEx(WH_MOUSE_LL): %w", err)}
			return
		}
		hKbd, _, _ := winapi.SetWindowsHookExW.Call(whKeyboardLLSel, selKbdCB, 0, 0)

		tid, _, _ := winapi.GetCurrentThreadId.Call()
		ready <- struct {
			tid uint32
			err error
		}{tid: uint32(tid)}

		defer func() {
			if hKbd != 0 {
				winapi.UnhookWindowsHookEx.Call(hKbd)
			}
			winapi.UnhookWindowsHookEx.Call(hMouse)
			resetHookAtomics()
			activeHookMu.Lock()
			if activeHookCh == ch {
				activeHookCh = nil
			}
			activeHookMu.Unlock()
		}()

		for {
			ret, _, _ := winapi.GetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(ret) <= 0 || msg.Message == wmUserSel || msg.Message == wmQuitSel {
				break
			}
		}
	}()

	r := <-ready
	if r.err != nil {
		return nil, r.err
	}
	return &MouseHook{
		threadID: r.tid,
		events:   ch,
		done:     done,
	}, nil
}

func resetHookAtomics() {
	hookLeftDown.Store(false)
	hookDragExceeded.Store(false)
	hookDragSawIBeam.Store(false)
	hookBarActive.Store(false)
}

// Events returns the bounded non-blocking channel of raw hook snapshots.
func (h *MouseHook) Events() <-chan RawMouseEvent {
	return h.events
}

// Wake pushes a synthetic wake event so the consumer reacts immediately to config/hotkey updates.
func (h *MouseHook) Wake() {
	if h == nil {
		return
	}
	select {
	case h.events <- RawMouseEvent{Kind: EventWake}:
	default:
	}
}

// SetBarActive toggles keyboard-dismiss monitoring (zero idle typing cost when false).
func SetBarActive(active bool) {
	hookBarActive.Store(active)
}

// SetHookSuspended temporarily ignores mouse/keyboard events (e.g. during interactive screenshot).
func SetHookSuspended(suspended bool) {
	hookSuspended.Store(suspended)
	if suspended {
		hookLeftDown.Store(false)
		hookDragExceeded.Store(false)
		hookDragSawIBeam.Store(false)
	}
}

// Stop tears down the hook thread cleanly and closes the event channel.
func (h *MouseHook) Stop() {
	if h == nil {
		return
	}
	if h.threadID != 0 {
		winapi.PostThreadMessageW.Call(uintptr(h.threadID), wmUserSel, 0, 0)
		<-h.done
		h.threadID = 0
	}
}

func selKeyboardProc(code int32, wParam uintptr, kb *kbdllSel) uintptr {
	if code == hcActionSel && !hookSuspended.Load() && hookBarActive.Load() && kb != nil &&
		(wParam == wmKeyDownSel || wParam == wmSysKeyDownSel) {
		isInjected := kb.Flags&(llkhfInjectedSel|llkhfLowerILSel) != 0
		if !isInjected && isDismissKey(kb.VkCode) {
			activeHookMu.Lock()
			ch := activeHookCh
			activeHookMu.Unlock()
			if ch != nil {
				select {
				case ch <- RawMouseEvent{Kind: EventKeyDown, TimeMs: kb.Time}:
				default:
				}
			}
		}
	}
	ret, _, _ := winapi.CallNextHookEx.Call(0, uintptr(code), wParam, uintptr(unsafe.Pointer(kb)))
	return ret
}

func selMouseProc(code int32, wParam uintptr, ms *msllSel) uintptr {
	if code == hcActionSel && !hookSuspended.Load() && ms != nil {
		// Ignore synthetic mouse events to avoid feedback loops.
		if ms.Flags&llmhfInjectedSel == 0 {
			if ev, ok := snapshotMouseEvent(uint32(wParam), ms); ok {
				activeHookMu.Lock()
				ch := activeHookCh
				activeHookMu.Unlock()
				if ch != nil {
					select {
					case ch <- ev:
					default:
					}
				}
			}
		}
	}
	ret, _, _ := winapi.CallNextHookEx.Call(0, uintptr(code), wParam, uintptr(unsafe.Pointer(ms)))
	return ret
}

func snapshotMouseEvent(msg uint32, ms *msllSel) (RawMouseEvent, bool) {
	var (
		kind     MouseEventKind
		sawIBeam bool
	)
	switch msg {
	case wmLButtonDownSel:
		hookDownX.Store(ms.Pt.X)
		hookDownY.Store(ms.Pt.Y)
		hookDragExceeded.Store(false)
		hookDragSawIBeam.Store(false)
		hookLastCursorMs.Store(ms.Time)
		hookLeftDown.Store(true)
		kind = EventLeftDown
	case wmLButtonUpSel:
		hookLeftDown.Store(false)
		hookDragExceeded.Store(false)
		sawIBeam = hookDragSawIBeam.Swap(false)
		kind = EventLeftUp
	case wmMouseMoveSel:
		if !hookLeftDown.Load() {
			return RawMouseEvent{}, false
		}
		// Sample I-Beam cursor at most once every 20ms during a left-button drag.
		if !hookDragSawIBeam.Load() {
			last := hookLastCursorMs.Load()
			if ms.Time-last >= 20 {
				hookLastCursorMs.Store(ms.Time)
				if IsCursorIBeam(CurrentCursorHandle()) {
					hookDragSawIBeam.Store(true)
				}
			}
		}
		if hookDragExceeded.Load() {
			return RawMouseEvent{}, false
		}
		dx := int64(ms.Pt.X - hookDownX.Load())
		dy := int64(ms.Pt.Y - hookDownY.Load())
		if dx*dx+dy*dy < minDragDistanceSq {
			return RawMouseEvent{}, false
		}
		hookDragExceeded.Store(true)
		kind = EventMove
	case wmMouseWheelSel, wmMouseHWheelSel:
		hookLeftDown.Store(false)
		hookDragExceeded.Store(false)
		hookDragSawIBeam.Store(false)
		kind = EventWheel
	case wmRButtonDownSel, wmMButtonDownSel, wmXButtonDownSel:
		hookLeftDown.Store(false)
		hookDragExceeded.Store(false)
		hookDragSawIBeam.Store(false)
		kind = EventOtherDown
	default:
		return RawMouseEvent{}, false
	}

	ev := RawMouseEvent{
		Kind:     kind,
		Point:    Point{X: ms.Pt.X, Y: ms.Pt.Y},
		TimeMs:   ms.Time,
		SawIBeam: sawIBeam,
	}

	if kind == EventLeftDown || kind == EventLeftUp {
		cursor := CurrentCursorHandle()
		if kind == EventLeftDown && IsCursorIBeam(cursor) {
			hookDragSawIBeam.Store(true)
		}
		ev.Cursor = cursor
		ev.Shift = keyDownAsync(0x10)
		ev.Ctrl = keyDownAsync(0x11)
		ev.Alt = keyDownAsync(0x12)

		fg := ForegroundWindow()
		if fg != 0 {
			if r, ok := WindowScreenRect(fg); ok {
				ev.ForegroundHWND = fg
				ev.ForegroundRect = r
			}
		}
		hwnd := WindowFromPoint(ev.Point)
		if hwnd == 0 {
			hwnd = fg
		}
		if hwnd != 0 {
			if r, ok := WindowScreenRect(hwnd); ok {
				ev.HWND = hwnd
				ev.WindowRect = r
				ev.RootHWND = RootWindow(hwnd)
			}
		}
		if kind == EventLeftUp {
			ev.ClipboardSequence = winclip.Sequence()
		}
	}
	return ev, true
}

func keyDownAsync(vk uintptr) bool {
	st, _, _ := winapi.GetAsyncKeyState.Call(vk)
	return st&0x8000 != 0
}
