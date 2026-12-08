//go:build windows

package recorder

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"SnipGlyph/internal/capture"
)

var (
	user32HookRec          = syscall.NewLazyDLL("user32.dll")
	kernel32HookRec        = syscall.NewLazyDLL("kernel32.dll")
	procSetWinHookExRec    = user32HookRec.NewProc("SetWindowsHookExW")
	procUnhookWinHookExRec = user32HookRec.NewProc("UnhookWindowsHookEx")
	procCallNextHookExRec  = user32HookRec.NewProc("CallNextHookEx")
	procGetMessageRec      = user32HookRec.NewProc("GetMessageW")
	procPeekMessageRec     = user32HookRec.NewProc("PeekMessageW")
	procPostThreadMsgRec   = user32HookRec.NewProc("PostThreadMessageW")
	procGetAsyncKeyStateR  = user32HookRec.NewProc("GetAsyncKeyState")
	procGetCurThreadIDRec  = kernel32HookRec.NewProc("GetCurrentThreadId")
)

const (
	whKeyboardLL = 13
	whMouseLL    = 14
	wmQuit       = 0x0012
	wmKeyDown    = 0x0100
	wmSysKeyDown = 0x0104
	wmMouseMove  = 0x0200
	wmLBtnDown   = 0x0201
	wmLBtnUp     = 0x0202
	wmRBtnDown   = 0x0204
	wmRBtnUp     = 0x0205
	wmMBtnDown   = 0x0207
	wmMBtnUp     = 0x0208
	wmMouseWheel = 0x020A
)

type msllHookStruct struct {
	Pt          struct{ X, Y int32 }
	MouseData   uint32
	Flags       uint32
	Time        uint32
	DwExtraInfo uintptr
}

type kbdllHookStruct struct {
	VkCode      uint32
	ScanCode    uint32
	Flags       uint32
	Time        uint32
	DwExtraInfo uintptr
}

type winMsgRec struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      struct{ X, Y int32 }
}

// InputRecorder records non-destructive timestamped mouse & keyboard events relative to captureRect.
type InputRecorder struct {
	mu          sync.Mutex
	rect        capture.Rect
	startTime   time.Time
	paused      bool
	pausedAccum time.Duration
	pauseStart  time.Time
	events      []InputEvent
	lastMoveMs  int64

	threadID uint32
	readyCh  chan struct{}
	doneCh   chan struct{}
}

var (
	activeRecMu  sync.Mutex
	activeRec    *InputRecorder
	recHookOnce  sync.Once
	recMouseCB   uintptr
	recKbdCB     uintptr
)

// StartInputRecorder installs low-level mouse & keyboard hooks on a dedicated Win32 message-pump thread.
func StartInputRecorder(rect capture.Rect) *InputRecorder {
	return StartInputRecorderAt(rect, time.Now())
}

// StartInputRecorderAt installs low-level mouse & keyboard hooks synchronized to `startedAt`.
func StartInputRecorderAt(rect capture.Rect, startedAt time.Time) *InputRecorder {
	if startedAt.IsZero() {
		startedAt = time.Now()
	}
	r := &InputRecorder{
		rect:      rect,
		startTime: startedAt,
		readyCh:   make(chan struct{}),
		doneCh:    make(chan struct{}),
	}
	activeRecMu.Lock()
	activeRec = r
	activeRecMu.Unlock()

	go r.runLoop()
	<-r.readyCh
	return r
}

// ElapsedMs returns the current elapsed input recording clock in milliseconds.
func (r *InputRecorder) ElapsedMs() int64 {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.elapsedMsLocked()
}

// SetPaused pauses or resumes recording input timestamps cleanly.
func (r *InputRecorder) SetPaused(p bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if p == r.paused {
		return
	}
	if p {
		r.paused = true
		r.pauseStart = time.Now()
	} else {
		r.paused = false
		r.pausedAccum += time.Since(r.pauseStart)
	}
}

// Stop uninstalls both low-level hooks and returns all captured events.
func (r *InputRecorder) Stop() []InputEvent {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	tid := r.threadID
	r.mu.Unlock()
	if tid != 0 {
		procPostThreadMsgRec.Call(uintptr(tid), wmQuit, 0, 0)
	}
	<-r.doneCh
	activeRecMu.Lock()
	if activeRec == r {
		activeRec = nil
	}
	activeRecMu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]InputEvent(nil), r.events...)
}

func (r *InputRecorder) elapsedMsLocked() int64 {
	d := time.Since(r.startTime) - r.pausedAccum
	if d < 0 {
		return 0
	}
	return d.Milliseconds()
}

func (r *InputRecorder) runLoop() {
	defer close(r.doneCh)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// Ensure Win32 message queue exists before closing readyCh so Stop() -> PostThreadMessageW(WM_QUIT)
	// can never race ahead of queue creation.
	var msg winMsgRec
	procPeekMessageRec.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, 0)

	tid, _, _ := procGetCurThreadIDRec.Call()
	r.mu.Lock()
	r.threadID = uint32(tid)
	r.mu.Unlock()

	recHookOnce.Do(func() {
		recMouseCB = syscall.NewCallback(recMouseProc)
		recKbdCB = syscall.NewCallback(recKbdProc)
	})

	hm, _, _ := procSetWinHookExRec.Call(whMouseLL, recMouseCB, 0, 0)
	hk, _, _ := procSetWinHookExRec.Call(whKeyboardLL, recKbdCB, 0, 0)
	close(r.readyCh)

	defer func() {
		if hm != 0 {
			procUnhookWinHookExRec.Call(hm)
		}
		if hk != 0 {
			procUnhookWinHookExRec.Call(hk)
		}
	}()

	for {
		ret, _, _ := procGetMessageRec.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
	}
}

func recMouseProc(code int32, wParam uintptr, ms *msllHookStruct) uintptr {
	if code >= 0 && ms != nil {
		activeRecMu.Lock()
		r := activeRec
		activeRecMu.Unlock()
		if r != nil {
			r.handleMouse(uint32(wParam), ms)
		}
	}
	ret, _, _ := procCallNextHookExRec.Call(0, uintptr(code), wParam, uintptr(unsafe.Pointer(ms)))
	return ret
}

func recKbdProc(code int32, wParam uintptr, kb *kbdllHookStruct) uintptr {
	if code >= 0 && kb != nil && (wParam == wmKeyDown || wParam == wmSysKeyDown) {
		activeRecMu.Lock()
		r := activeRec
		activeRecMu.Unlock()
		if r != nil {
			r.handleKey(kb.VkCode)
		}
	}
	ret, _, _ := procCallNextHookExRec.Call(0, uintptr(code), wParam, uintptr(unsafe.Pointer(kb)))
	return ret
}

func (r *InputRecorder) handleMouse(msg uint32, ms *msllHookStruct) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paused {
		return
	}
	ts := r.elapsedMsLocked()
	rx := int(ms.Pt.X) - r.rect.Left
	ry := int(ms.Pt.Y) - r.rect.Top

	switch msg {
	case wmMouseMove:
		// Throttle move samples to ~60Hz to keep events.json compact & smooth.
		if ts-r.lastMoveMs < 16 {
			return
		}
		r.lastMoveMs = ts
		r.events = append(r.events, InputEvent{TimestampMs: ts, Kind: EventMouseMove, X: rx, Y: ry})
	case wmLBtnDown:
		r.events = append(r.events, InputEvent{TimestampMs: ts, Kind: EventMouseDown, X: rx, Y: ry, Button: 1})
	case wmLBtnUp:
		r.events = append(r.events, InputEvent{TimestampMs: ts, Kind: EventMouseUp, X: rx, Y: ry, Button: 1})
	case wmRBtnDown:
		r.events = append(r.events, InputEvent{TimestampMs: ts, Kind: EventMouseDown, X: rx, Y: ry, Button: 2})
	case wmRBtnUp:
		r.events = append(r.events, InputEvent{TimestampMs: ts, Kind: EventMouseUp, X: rx, Y: ry, Button: 2})
	case wmMBtnDown:
		r.events = append(r.events, InputEvent{TimestampMs: ts, Kind: EventMouseDown, X: rx, Y: ry, Button: 3})
	case wmMBtnUp:
		r.events = append(r.events, InputEvent{TimestampMs: ts, Kind: EventMouseUp, X: rx, Y: ry, Button: 3})
	case wmMouseWheel:
		delta := int(int16(ms.MouseData >> 16))
		r.events = append(r.events, InputEvent{TimestampMs: ts, Kind: EventMouseWheel, X: rx, Y: ry, WheelDelta: delta})
	}
}

func isVKDown(vk uint32) bool {
	st, _, _ := procGetAsyncKeyStateR.Call(uintptr(vk))
	return st&0x8000 != 0
}

func (r *InputRecorder) handleKey(vk uint32) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paused {
		return
	}
	label, cat := ClassifyKey(vk, isVKDown(0x11), isVKDown(0x10), isVKDown(0x12), isVKDown(0x5B) || isVKDown(0x5C))
	if label == "" {
		return
	}
	r.events = append(r.events, InputEvent{
		TimestampMs: r.elapsedMsLocked(),
		Kind:        EventKeyDown,
		VK:          vk,
		KeyLabel:    label,
		KeyCat:      cat,
	})
}

// ClassifyKey maps a Win32 virtual key + active modifiers to a human-readable pill label and KeyCategory.
func ClassifyKey(vk uint32, ctrl, shift, alt, win bool) (string, KeyCategory) {
	switch vk {
	case 0x10, 0xA0, 0xA1:
		return "Shift", KeyCatModifier
	case 0x11, 0xA2, 0xA3:
		return "Ctrl", KeyCatModifier
	case 0x12, 0xA4, 0xA5:
		return "Alt", KeyCatModifier
	case 0x5B, 0x5C:
		return "Win", KeyCatModifier
	}
	var base string
	var baseCat KeyCategory
	switch {
	case vk >= 'A' && vk <= 'Z':
		base = string(rune(vk))
		baseCat = KeyCatChar
	case vk >= '0' && vk <= '9':
		base = string(rune(vk))
		baseCat = KeyCatChar
	case vk >= 0x70 && vk <= 0x7B:
		base = fmt.Sprintf("F%d", vk-0x70+1)
		baseCat = KeyCatOther
	case vk == 0x20:
		base = "Space"
		baseCat = KeyCatOther
	case vk == 0x0D:
		base = "Enter"
		baseCat = KeyCatOther
	case vk == 0x1B:
		base = "Esc"
		baseCat = KeyCatOther
	case vk == 0x09:
		base = "Tab"
		baseCat = KeyCatOther
	case vk == 0x08:
		base = "Bksp"
		baseCat = KeyCatOther
	case vk == 0x2E:
		base = "Del"
		baseCat = KeyCatOther
	case vk == 0x25:
		base = "Left"
		baseCat = KeyCatOther
	case vk == 0x26:
		base = "Up"
		baseCat = KeyCatOther
	case vk == 0x27:
		base = "Right"
		baseCat = KeyCatOther
	case vk == 0x28:
		base = "Down"
		baseCat = KeyCatOther
	default:
		return "", KeyCatOther
	}
	if ctrl || alt || win {
		var parts []string
		if ctrl {
			parts = append(parts, "Ctrl")
		}
		if alt {
			parts = append(parts, "Alt")
		}
		if shift {
			parts = append(parts, "Shift")
		}
		if win {
			parts = append(parts, "Win")
		}
		parts = append(parts, base)
		return strings.Join(parts, "+"), KeyCatCombo
	}
	return base, baseCat
}
