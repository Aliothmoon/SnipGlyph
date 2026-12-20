//go:build windows

package host

import (
	"fmt"
	"image"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"

	"SnipGlyph/internal/winapi"
	"golang.org/x/sys/windows"
)

// A private desktop keeps GPU test windows off the user's screen. The UI thread creates them
// on a hidden desktop of its own, so they never show, never take the foreground from the app
// the user is working in, and the user's mouse and keyboard never reach them.
//
// That desktop has no foreground window, no cursor and no input, so host stands in for them:
// the UI thread's active window is the foreground window (for every thread, including ones
// still on the user's desktop), the cursor is a virtual one that tests move with
// SetVirtualCursorPos, no mouse button is ever down, and the pointer leaves a window only
// when a test posts WM_MOUSELEAVE.

var (
	procCreateDesktopW    = winapi.User32.NewProc("CreateDesktopW")
	procSetThreadDesktop  = winapi.User32.NewProc("SetThreadDesktop")
	procGetGUIThreadInfo  = winapi.User32.NewProc("GetGUIThreadInfo")
	procGetActiveWindow   = winapi.User32.NewProc("GetActiveWindow")
	procSetActiveWindow   = winapi.User32.NewProc("SetActiveWindow")
	procGetWindow         = winapi.User32.NewProc("GetWindow")
	procIsWindowEnabled   = winapi.User32.NewProc("IsWindowEnabled")
	procGetAsyncKeyState  = winapi.User32.NewProc("GetAsyncKeyState")
	procIsWindowVisiblePD = winapi.User32.NewProc("IsWindowVisible")
)

var privDesk struct {
	on        atomic.Bool
	mu        sync.Mutex
	cursor    image.Point
	cursorSet bool
}

// UsePrivateDesktop moves the calling goroutine's thread onto a new hidden desktop, for GPU
// tests. Call it before Init, on the goroutine that then calls Init and Run: a thread can only
// change desktops before it owns any window.
func UsePrivateDesktop() error {
	runtime.LockOSThread() // Init locks the same thread again
	name, err := windows.UTF16PtrFromString(fmt.Sprintf("SnipGlyphTest-%d", os.Getpid()))
	if err != nil {
		return err
	}
	const genericAll = 0x10000000
	hd, _, callErr := procCreateDesktopW.Call(uintptr(unsafe.Pointer(name)), 0, 0, 0, genericAll, 0)
	if hd == 0 {
		return fmt.Errorf("CreateDesktopW: %w", callErr)
	}
	// The handle stays open: the desktop lives as long as the process.
	if r, _, callErr := procSetThreadDesktop.Call(hd); r == 0 {
		return fmt.Errorf("SetThreadDesktop: %w", callErr)
	}
	privDesk.on.Store(true)
	return nil
}

// OnPrivateDesktop reports whether UsePrivateDesktop moved the UI onto a hidden desktop.
func OnPrivateDesktop() bool { return privDesk.on.Load() }

// SetVirtualCursorPos moves the cursor CursorPos reports on a private desktop (screen px).
// It has no effect otherwise; tests use it instead of moving the user's real cursor.
func SetVirtualCursorPos(pt image.Point) {
	privDesk.mu.Lock()
	privDesk.cursor, privDesk.cursorSet = pt, true
	privDesk.mu.Unlock()
}

func virtualCursorPos() image.Point {
	privDesk.mu.Lock()
	pt, set := privDesk.cursor, privDesk.cursorSet
	privDesk.mu.Unlock()
	if set {
		return pt
	}
	// Until a test moves it, the cursor rests mid-way across the primary work area.
	const monitorDefaultToPrimary = 1
	hmon, _, _ := winapi.MonitorFromPoint.Call(0, monitorDefaultToPrimary)
	work, _ := monitorInfoAndDPI(hmon)
	return image.Pt((work.Min.X+work.Max.X)/2, (work.Min.Y+work.Max.Y)/2)
}

// MouseButtonDown reports whether the left, right or middle mouse button is held right now.
// On a private desktop no button ever is: the user's clicks belong to their own desktop.
func MouseButtonDown() bool {
	if privDesk.on.Load() {
		return false
	}
	for _, vk := range []uintptr{0x01, 0x02, 0x04} { // VK_LBUTTON, VK_RBUTTON, VK_MBUTTON
		if s, _, _ := procGetAsyncKeyState.Call(vk); s&0x8000 != 0 {
			return true
		}
	}
	return false
}

// privateForeground is the foreground window of a private desktop: the UI thread's active
// window while it is visible. GetForegroundWindow would answer 0 on the UI thread and the
// user's window on any other.
func privateForeground() uintptr {
	rt.mu.Lock()
	tid := rt.uiThreadID
	rt.mu.Unlock()
	if tid == 0 {
		return 0
	}
	var gi struct {
		Size, Flags                                        uint32
		Active, Focus, Capture, MenuOwner, MoveSize, Caret uintptr
		RcCaret                                            [4]int32
	}
	gi.Size = uint32(unsafe.Sizeof(gi))
	if r, _, _ := procGetGUIThreadInfo.Call(uintptr(tid), uintptr(unsafe.Pointer(&gi))); r == 0 {
		return 0
	}
	if v, _, _ := procIsWindowVisiblePD.Call(gi.Active); v == 0 {
		return 0 // as if another app had taken over
	}
	return gi.Active
}

// activateLocally makes hwnd the active, focused window of the UI thread; on a private
// desktop that is what taking the foreground amounts to. Call on the UI thread.
func activateLocally(hwnd uintptr) bool {
	procSetActiveWindow.Call(hwnd)
	procSetFocus.Call(hwnd)
	a, _, _ := procGetActiveWindow.Call()
	return a == hwnd
}

// hideWindow hides hwnd. On a private desktop Windows leaves a hidden window active, since
// there is no foreground to hand over; host moves activation on the way the user's desktop
// does, so the hidden window still gets its WM_ACTIVATE(WA_INACTIVE).
func hideWindow(hwnd uintptr) {
	wasActive := false
	if privDesk.on.Load() {
		a, _, _ := procGetActiveWindow.Call()
		wasActive = a == hwnd
	}
	winapi.ShowWindow.Call(hwnd, swHide)
	if wasActive {
		activateNextAfter(hwnd)
	}
}

// activateNextAfter activates the window Windows would after hwnd hides or closes: its owner,
// else the topmost visible, enabled window. With none left nothing of ours stays active.
func activateNextAfter(hwnd uintptr) {
	const (
		gwHwndFirst = 0
		gwHwndNext  = 2
		gwOwner     = 4
	)
	usable := func(h uintptr) bool {
		if h == 0 || h == hwnd {
			return false
		}
		if v, _, _ := procIsWindowVisiblePD.Call(h); v == 0 {
			return false
		}
		if e, _, _ := procIsWindowEnabled.Call(h); e == 0 {
			return false
		}
		ex, _, _ := winapi.GetWindowLongPtrW.Call(h, gwlExStyle)
		return ex&wsExNoActivate == 0
	}
	if owner, _, _ := procGetWindow.Call(hwnd, gwOwner); usable(owner) {
		activateLocally(owner)
		return
	}
	first, _, _ := procGetWindow.Call(hwnd, gwHwndFirst)
	for h := first; h != 0; h, _, _ = procGetWindow.Call(h, gwHwndNext) {
		if usable(h) {
			activateLocally(h)
			return
		}
	}
	procSetActiveWindow.Call(0)
}
