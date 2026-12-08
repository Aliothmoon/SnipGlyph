//go:build windows

package host

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/gfx"
)

var (
	procRegisterClassExW      = modUser32.NewProc("RegisterClassExW")
	procCreateWindowExW       = modUser32.NewProc("CreateWindowExW")
	procDestroyWindow         = modUser32.NewProc("DestroyWindow")
	procDefWindowProcW        = modUser32.NewProc("DefWindowProcW")
	procGetMessageW           = modUser32.NewProc("GetMessageW")
	procTranslateMessage      = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW      = modUser32.NewProc("DispatchMessageW")
	procFindWindowW           = modUser32.NewProc("FindWindowW")
	procPostMessageW          = modUser32.NewProc("PostMessageW")
	procPostQuitMessage       = modUser32.NewProc("PostQuitMessage")
	procGetCurrentThreadId    = modKernel32.NewProc("GetCurrentThreadId")
	procGetModuleHandleW      = modKernel32.NewProc("GetModuleHandleW")
	procLoadCursorW           = modUser32.NewProc("LoadCursorW")
	procLoadImageW            = modUser32.NewProc("LoadImageW")
	procSetCursor             = modUser32.NewProc("SetCursor")
	procShowWindow            = modUser32.NewProc("ShowWindow")
	procSetWindowPos          = modUser32.NewProc("SetWindowPos")
	procGetWindowRect         = modUser32.NewProc("GetWindowRect")
	procGetClientRect         = modUser32.NewProc("GetClientRect")
	procIsZoomed              = modUser32.NewProc("IsZoomed")
	procIsIconic              = modUser32.NewProc("IsIconic")
	procIsWindowVisible       = modUser32.NewProc("IsWindowVisible")
	procBeginPaint            = modUser32.NewProc("BeginPaint")
	procEndPaint              = modUser32.NewProc("EndPaint")
	procValidateRect          = modUser32.NewProc("ValidateRect")
	procSetCapture            = modUser32.NewProc("SetCapture")
	procReleaseCapture        = modUser32.NewProc("ReleaseCapture")
	procTrackMouseEvent       = modUser32.NewProc("TrackMouseEvent")
	procScreenToClient        = modUser32.NewProc("ScreenToClient")
	procClientToScreen        = modUser32.NewProc("ClientToScreen")
	procGetFocus               = modUser32.NewProc("GetFocus")
	procSetFocus               = modUser32.NewProc("SetFocus")
	procGetKeyState           = modUser32.NewProc("GetKeyState")
	procSendMessageW          = modUser32.NewProc("SendMessageW")
	procReleaseCaptureAndDrag = modUser32.NewProc("ReleaseCapture")
	modOle32                  = windows.NewLazySystemDLL("ole32.dll")
	procCoInitializeEx        = modOle32.NewProc("CoInitializeEx")
	procCoUninitialize        = modOle32.NewProc("CoUninitialize")
)

const (
	wmApp        = 0x8000
	wmAppPost    = wmApp + 1
	wmAppFrame   = wmApp + 2
	wmAppExit         = wmApp + 3
	wmAppTray         = wmApp + 4
	wmAppShowExisting = wmApp + 5

	wmCreate                      = 0x0001
	wmDestroy                     = 0x0002
	wmMove                        = 0x0003
	wmSize                        = 0x0005
	wmActivate                    = 0x0006
	wmSetFocus                    = 0x0007
	wmKillFocus                   = 0x0008
	wmPaint                       = 0x000F
	wmClose                       = 0x0010
	wmEraseBkgnd                  = 0x0014
	wmSettingChange               = 0x001A
	wmSetCursor                   = 0x0020
	wmGetMinMaxInfo               = 0x0024
	wmNCCalcSize                  = 0x0083
	wmNCHitTest                   = 0x0084
	wmNCActivate                  = 0x0086
	wmNCLButtonDown               = 0x00A1
	wmNCLButtonUp                 = 0x00A2
	wmKeyDown                     = 0x0100
	wmKeyUp                       = 0x0101
	wmChar                        = 0x0102
	wmSysKeyDown                  = 0x0104
	wmSysKeyUp                    = 0x0105
	wmIMEStartComposition         = 0x010D
	wmIMEEndComposition           = 0x010E
	wmIMEComposition              = 0x010F
	wmIMESetContext               = 0x0281
	wmSysCommand                  = 0x0112
	wmMouseMove                   = 0x0200
	wmLButtonDown                 = 0x0201
	wmLButtonUp                   = 0x0202
	wmLButtonDblClk               = 0x0203
	wmRButtonDown                 = 0x0204
	wmRButtonUp                   = 0x0205
	wmMButtonDown                 = 0x0207
	wmMButtonUp                   = 0x0208
	wmMouseWheel                  = 0x020A
	wmMouseHWheel                 = 0x020E
	wmCaptureChanged              = 0x0215
	wmMouseLeave                  = 0x02A3
	wmDPIChanged                  = 0x02E0
	wmDwmColorizationColorChanged = 0x0320
	wmDisplayChange               = 0x007E
)

type wndClassExW struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

type msgW struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      pointW
}

type paintStruct struct {
	HDC         uintptr
	Erase       int32
	RcPaint     rectW
	Restore     int32
	IncUpdate   int32
	RGBReserved [32]byte
}

type appRuntime struct {
	mu           sync.Mutex
	inited       bool
	uiThreadID   uint32
	msgHwnd      uintptr
	ctx          context.Context
	cancel       context.CancelFunc
	dev          *gfx.Device
	clock        *FrameClock
	windows      map[uintptr]*Window
	queue        []func()
	framePending atomic.Bool

	themeMu   sync.Mutex
	themeSubs map[int]func()
	nextSubID int

	msgHooks map[uint32]func(hwnd, wp, lp uintptr) uintptr
}

var rt = &appRuntime{
	windows:   make(map[uintptr]*Window),
	themeSubs: make(map[int]func()),
	msgHooks:  make(map[uint32]func(hwnd, wp, lp uintptr) uintptr),
}

var (
	hostClassOnce sync.Once
	hostClassErr  error
	msgClassOnce  sync.Once
	msgClassErr   error
	hostWndProcCB = windows.NewCallback(hostWndProc)
	msgWndProcCB  = windows.NewCallback(msgWndProc)
)

const (
	hostWindowClass = "SnipGlyphFluentWindow"
	msgWindowClass  = "SnipGlyphMsgHost"
)

func moduleHandle() uintptr {
	h, _, _ := procGetModuleHandleW.Call(0)
	return h
}

func registerClasses() error {
	hostClassOnce.Do(func() {
		name, _ := windows.UTF16PtrFromString(hostWindowClass)
		cursor, _, _ := procLoadCursorW.Call(0, 32512) // IDC_ARROW
		icon := loadAppIcon()
		wc := wndClassExW{
			Size:       uint32(unsafe.Sizeof(wndClassExW{})),
			Style:      0x0008, // CS_DBLCLKS
			WndProc:    hostWndProcCB,
			Instance:   moduleHandle(),
			Icon:       icon,
			IconSm:     icon,
			Cursor:     cursor,
			Background: 0, // NULL brush: never let GDI flash white
			ClassName:  name,
		}
		if r1, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r1 == 0 {
			hostClassErr = fmt.Errorf("RegisterClassExW(%s): %w", hostWindowClass, err)
		}
	})
	if hostClassErr != nil {
		return hostClassErr
	}
	msgClassOnce.Do(func() {
		name, _ := windows.UTF16PtrFromString(msgWindowClass)
		wc := wndClassExW{
			Size:      uint32(unsafe.Sizeof(wndClassExW{})),
			WndProc:   msgWndProcCB,
			Instance:  moduleHandle(),
			ClassName: name,
		}
		if r1, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r1 == 0 {
			msgClassErr = fmt.Errorf("RegisterClassExW(%s): %w", msgWindowClass, err)
		}
	})
	return msgClassErr
}

func loadAppIcon() uintptr {
	// Load icon resource "APP" embedded by go-winres, falling back to IDI_APPLICATION.
	name, _ := windows.UTF16PtrFromString("APP")
	const imageIcon = 1
	const lrDefaultSize = 0x0040
	h, _, _ := procLoadImageW.Call(moduleHandle(), uintptr(unsafe.Pointer(name)), imageIcon, 0, 0, lrDefaultSize)
	if h != 0 {
		return h
	}
	const idiApplication = 32512
	h, _, _ = procLoadImageW.Call(0, idiApplication, imageIcon, 0, 0, 0x8000) // LR_SHARED
	return h
}

// AppIcon returns the embedded application HICON (or the default Windows icon).
func AppIcon() uintptr { return loadAppIcon() }

// Init initializes the UI thread, Direct3D/Direct2D/DirectComposition device,
// message-only dispatch window, and demand-driven VSync clock.
// Must be called on the main/UI goroutine before creating windows or calling Run.
func Init() error {
	runtime.LockOSThread()
	// Initialize STA COM on the UI thread (required by Windows 11 ComCtl v6
	// Shell_NotifyIconW, ShellExecuteW, and shell integration APIs).
	const coinitApartmentThreaded = 0x2
	procCoInitializeEx.Call(0, coinitApartmentThreaded)
	EnablePerMonitorDPIv2()

	if err := registerClasses(); err != nil {
		return err
	}
	dev, err := gfx.NewDevice(false)
	if err != nil {
		return fmt.Errorf("init gpu device: %w", err)
	}

	name, _ := windows.UTF16PtrFromString(msgWindowClass)
	// Top-level hidden helper window (not HWND_MESSAGE) so it receives
	// broadcast WM_SETTINGCHANGE / WM_DWMCOLORIZATIONCOLORCHANGED / TaskbarCreated.
	hwnd, _, lastErr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(name)),
		0,
		0, // invisible WS_OVERLAPPED
		0, 0, 0, 0,
		0, 0, moduleHandle(), 0,
	)
	if hwnd == 0 {
		dev.Close()
		return fmt.Errorf("create msg host window: %w", lastErr)
	}

	tid, _, _ := procGetCurrentThreadId.Call()
	ctx, cancel := context.WithCancel(context.Background())

	rt.mu.Lock()
	rt.inited = true
	rt.uiThreadID = uint32(tid)
	rt.msgHwnd = hwnd
	rt.ctx = ctx
	rt.cancel = cancel
	rt.dev = dev
	rt.windows = make(map[uintptr]*Window)
	rt.queue = nil
	rt.mu.Unlock()

	clk, err := NewFrameClock(func() {
		if rt.framePending.CompareAndSwap(false, true) {
			procPostMessageW.Call(hwnd, wmAppFrame, 0, 0)
		}
	})
	if err != nil {
		Shutdown()
		return fmt.Errorf("create frame clock: %w", err)
	}
	rt.mu.Lock()
	rt.clock = clk
	rt.mu.Unlock()
	return nil
}

// Shutdown releases the frame clock, GPU device, and message host window.
func Shutdown() {
	rt.mu.Lock()
	clk := rt.clock
	dev := rt.dev
	hwnd := rt.msgHwnd
	cancel := rt.cancel
	rt.clock = nil
	rt.dev = nil
	rt.msgHwnd = 0
	rt.inited = false
	rt.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if clk != nil {
		clk.Close()
	}
	if hwnd != 0 {
		procDestroyWindow.Call(hwnd)
	}
	if dev != nil {
		dev.Close()
	}
	procCoUninitialize.Call()
	runtime.UnlockOSThread()
}

// Run pumps the Win32 message loop until Exit is called.
func Run() {
	var m msgW
	for {
		r1, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r1) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

// Exit terminates the UI message loop cleanly. Safe from any goroutine.
func Exit(code int) {
	rt.mu.Lock()
	hwnd := rt.msgHwnd
	cancel := rt.cancel
	rt.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if hwnd != 0 {
		procPostMessageW.Call(hwnd, wmAppExit, uintptr(code), 0)
	}
}

// Context returns a context canceled when Exit is called.
func Context() context.Context {
	rt.mu.Lock()
	ctx := rt.ctx
	rt.mu.Unlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// Device returns the shared GPU device (UI thread only).
func Device() *gfx.Device { return rt.dev }

// MsgHWND returns the hidden message host window handle (used by tray icons).
func MsgHWND() uintptr { return rt.msgHwnd }

// SignalExistingInstance asks an already-running SnipGlyph instance to bring
// its unified Workspace window to the foreground. Returns true if delivered.
func SignalExistingInstance() bool {
	cls, err := windows.UTF16PtrFromString(msgWindowClass)
	if err != nil {
		return false
	}
	hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(cls)), 0)
	if hwnd == 0 {
		return false
	}
	const asfwAny = ^uintptr(0)
	procAllowSetForegroundWindow.Call(asfwAny)
	r1, _, _ := procPostMessageW.Call(hwnd, wmAppShowExisting, 0, 0)
	return r1 != 0
}

// OnShowExisting registers a callback on the UI thread when a second launch
// asks the running instance to show its main window.
func OnShowExisting(fn func()) {
	if fn == nil {
		RegisterMsgHook(wmAppShowExisting, nil)
		return
	}
	RegisterMsgHook(wmAppShowExisting, func(_, _, _ uintptr) uintptr {
		fn()
		return 0
	})
}

// RegisterMsgHook registers a handler for a specific message on the hidden host window.
func RegisterMsgHook(msg uint32, fn func(hwnd, wp, lp uintptr) uintptr) {
	rt.mu.Lock()
	if fn == nil {
		delete(rt.msgHooks, msg)
	} else {
		rt.msgHooks[msg] = fn
	}
	rt.mu.Unlock()
}

// IsUIThread reports whether the caller is running on the Win32 UI thread.
func IsUIThread() bool {
	tid, _, _ := procGetCurrentThreadId.Call()
	rt.mu.Lock()
	uiTid := rt.uiThreadID
	rt.mu.Unlock()
	return uiTid != 0 && uint32(tid) == uiTid
}

// Post schedules f to run asynchronously on the UI thread.
func Post(f func()) {
	if f == nil {
		return
	}
	rt.mu.Lock()
	hwnd := rt.msgHwnd
	if !rt.inited || hwnd == 0 {
		rt.mu.Unlock()
		return
	}
	needSignal := len(rt.queue) == 0
	rt.queue = append(rt.queue, f)
	rt.mu.Unlock()
	if needSignal {
		procPostMessageW.Call(hwnd, wmAppPost, 0, 0)
	}
}

// Do runs f synchronously on the UI thread. If already on the UI thread, f runs directly.
func Do(f func()) {
	if f == nil {
		return
	}
	if IsUIThread() {
		f()
		return
	}
	done := make(chan struct{})
	Post(func() {
		defer close(done)
		f()
	})
	<-done
}

// OnSystemThemeChange registers a callback invoked on the UI thread whenever
// Windows dark/light mode, accent color, or transparency settings change.
func OnSystemThemeChange(fn func()) func() {
	rt.themeMu.Lock()
	id := rt.nextSubID
	rt.nextSubID++
	rt.themeSubs[id] = fn
	rt.themeMu.Unlock()
	return func() {
		rt.themeMu.Lock()
		delete(rt.themeSubs, id)
		rt.themeMu.Unlock()
	}
}

func notifySystemThemeChange() {
	rt.themeMu.Lock()
	subs := make([]func(), 0, len(rt.themeSubs))
	for _, fn := range rt.themeSubs {
		subs = append(subs, fn)
	}
	rt.themeMu.Unlock()
	for _, fn := range subs {
		fn()
	}
}

func drainQueue() {
	for {
		rt.mu.Lock()
		if len(rt.queue) == 0 {
			rt.mu.Unlock()
			return
		}
		batch := rt.queue
		rt.queue = nil
		rt.mu.Unlock()
		for _, fn := range batch {
			fn()
		}
	}
}

func requestAnyFrame() {
	if rt.clock != nil {
		rt.clock.Request()
	}
}

func handleFrameTick() {
	now := time.Now()
	anyActive := false
	deviceLost := false

	// Snapshot window slice because fadeClose may call Close() and delete from rt.windows.
	wins := make([]*Window, 0, len(rt.windows))
	for _, w := range rt.windows {
		wins = append(wins, w)
	}
	for _, w := range wins {
		if w.closed {
			continue
		}
		if w.fade.active {
			if w.stepFade(now) {
				anyActive = true
			}
			if w.closed || !w.visible {
				continue
			}
		}
		if !w.visible || w.minimized {
			continue
		}
		if !w.dirty && !w.animating {
			continue
		}
		keep, lost := w.renderFrame(now)
		if lost {
			deviceLost = true
		}
		if keep || w.dirty {
			anyActive = true
		}
	}
	if deviceLost {
		recoverDeviceLost()
		anyActive = true
	}
	// Clear framePending AFTER rendering so FrameClock never queues a competing
	// posted wmAppFrame mid-render (which would starve Win32 mouse/keyboard messages).
	rt.framePending.Store(false)
	if anyActive {
		requestAnyFrame()
	} else if rt.clock != nil {
		rt.clock.SetIdle()
	}
}

func recoverDeviceLost() {
	slog.Warn("dxgi/d2d device lost, recreating GPU resources")
	if err := rt.dev.Reset(); err != nil {
		slog.Error("gpu device reset failed", "err", err)
		return
	}
	for _, w := range rt.windows {
		if w.closed || w.surf == nil {
			continue
		}
		if err := w.surf.Recreate(w.widthPx, w.heightPx, w.dpi); err != nil {
			slog.Error("recreate window surface", "err", err)
			continue
		}
		w.dirty = true
	}
}

func msgWndProc(hwnd, msg, wp, lp uintptr) uintptr {
	switch uint32(msg) {
	case wmAppPost:
		drainQueue()
		return 0
	case wmAppFrame:
		handleFrameTick()
		return 0
	case wmAppExit:
		procPostQuitMessage.Call(wp)
		return 0
	case wmSettingChange, wmDwmColorizationColorChanged:
		notifySystemThemeChange()
		return 0
	default:
		rt.mu.Lock()
		hook := rt.msgHooks[uint32(msg)]
		rt.mu.Unlock()
		if hook != nil {
			return hook(hwnd, wp, lp)
		}
	}
	r1, _, _ := procDefWindowProcW.Call(hwnd, msg, wp, lp)
	return r1
}
