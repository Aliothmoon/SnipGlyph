//go:build windows

package selbar

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"SnipGlyph/internal/winapi"
	"golang.org/x/sys/windows"
)

const (
	gaRootSel            = 2
	gwlStyleSel          = -16
	gwlExStyleSel        = -20
	esReadOnly           = 0x0800
	wsExNoActivateSel    = 0x08000000
	wmNCHitTest          = 0x0084
	htClient             = 1
	smtoAbortIfHungWin   = 0x0002
	monitorDefaultToNear = 2
	mdtEffectiveDPI      = 0

	idcArrow       = 32512
	idcIBeam       = 32513
	idcWait        = 32514
	idcSizeNWSE    = 32642
	idcSizeNESW    = 32643
	idcSizeWE      = 32644
	idcSizeNS      = 32645
	idcSizeAll     = 32646
	idcNo          = 32648
	idcHand        = 32649
	idcAppStarting = 32650

	qunsRunningD3DFullscreen = 3
	qunsPresentationMode     = 4
	notifyCacheMs            = 10_000
)

var (
	oleaccDLL                     = windows.NewLazySystemDLL("oleacc.dll")
	procAccessibleObjectFromWin   = oleaccDLL.NewProc("AccessibleObjectFromWindow")
	iidIAccessible                = mustGUID("{618736E0-3C3D-11CF-810C-00AA00389B71}")

	cursorInitOnce        sync.Once
	hCursorIBeam          uintptr
	hCursorArrow          uintptr
	hCursorHand           uintptr
	standardNonTextCursor [10]uintptr

	lastNotifyCheckMs atomic.Uint64
	lastNotifyAllowed atomic.Bool
	lastWokenHWND     atomic.Uintptr
)

type winPoint struct{ X, Y int32 }

type winRect struct{ Left, Top, Right, Bottom int32 }

type winCursorInfo struct {
	CbSize      uint32
	Flags       uint32
	HCursor     uintptr
	PtScreenPos winPoint
}

type winGUIThreadInfo struct {
	CbSize        uint32
	Flags         uint32
	HwndActive    uintptr
	HwndFocus     uintptr
	HwndCapture   uintptr
	HwndMenuOwner uintptr
	HwndMoveSize  uintptr
	HwndCaret     uintptr
	RcCaret       winRect
}

type winMonitorInfo struct {
	CbSize    uint32
	RcMonitor winRect
	RcWork    winRect
	DwFlags   uint32
}

func initCursors() {
	cursorInitOnce.Do(func() {
		load := func(id uintptr) uintptr {
			h, _, _ := winapi.LoadCursorW.Call(0, id)
			return h
		}
		hCursorIBeam = load(idcIBeam)
		hCursorArrow = load(idcArrow)
		hCursorHand = load(idcHand)
		standardNonTextCursor = [10]uintptr{
			hCursorArrow,
			hCursorHand,
			load(idcWait),
			load(idcAppStarting),
			load(idcNo),
			load(idcSizeAll),
			load(idcSizeNS),
			load(idcSizeWE),
			load(idcSizeNWSE),
			load(idcSizeNESW),
		}
	})
}

func mustGUID(s string) windows.GUID {
	g, err := windows.GUIDFromString(s)
	if err != nil {
		panic(err)
	}
	return g
}

func packPoint(pt Point) uintptr {
	return uintptr(uint64(uint32(pt.X)) | (uint64(uint32(pt.Y)) << 32))
}

// TickCount32 returns milliseconds since boot truncated to uint32 (matching MSLLHOOKSTRUCT.time).
func TickCount32() uint32 {
	ms, _, _ := winapi.GetTickCount64.Call()
	return uint32(ms)
}

// DoubleClickTimeMs returns the system double-click interval in milliseconds.
func DoubleClickTimeMs() uint32 {
	ms, _, _ := winapi.GetDoubleClickTime.Call()
	if ms == 0 {
		return 500
	}
	return uint32(ms)
}

// CursorPos returns the live screen cursor position in physical pixels.
func CursorPos() Point {
	var p winPoint
	winapi.GetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	return Point{X: p.X, Y: p.Y}
}

// CurrentCursorHandle returns the current global cursor HCURSOR.
func CurrentCursorHandle() uintptr {
	ci := winCursorInfo{CbSize: uint32(unsafe.Sizeof(winCursorInfo{}))}
	ok, _, _ := winapi.GetCursorInfo.Call(uintptr(unsafe.Pointer(&ci)))
	if ok == 0 {
		return 0
	}
	return ci.HCursor
}

// ForegroundWindow returns the current Win32 foreground HWND.
func ForegroundWindow() uintptr {
	h, _, _ := winapi.GetForegroundWindow.Call()
	return h
}

// WindowFromPoint returns the child Win32 HWND directly under physical screen point pt.
func WindowFromPoint(pt Point) uintptr {
	h, _, _ := winapi.WindowFromPoint.Call(packPoint(pt))
	return h
}

// RootWindow returns the top-level GA_ROOT ancestor of hwnd (or hwnd itself).
func RootWindow(hwnd uintptr) uintptr {
	if hwnd == 0 {
		return 0
	}
	r, _, _ := winapi.GetAncestor.Call(hwnd, gaRootSel)
	if r == 0 {
		return hwnd
	}
	return r
}

// SameRootWindow reports whether a and b share the same top-level root window.
func SameRootWindow(a, b uintptr) bool {
	if a == 0 || b == 0 {
		return false
	}
	if a == b {
		return true
	}
	return RootWindow(a) == RootWindow(b)
}

// WindowScreenRect queries GetWindowRect for hwnd.
func WindowScreenRect(hwnd uintptr) (Rect, bool) {
	if hwnd == 0 {
		return Rect{}, false
	}
	var r winRect
	ok, _, _ := winapi.GetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	if ok == 0 {
		return Rect{}, false
	}
	return Rect{Left: r.Left, Top: r.Top, Right: r.Right, Bottom: r.Bottom}, true
}

// WindowPID returns the owning process ID of hwnd.
func WindowPID(hwnd uintptr) uint32 {
	if hwnd == 0 {
		return 0
	}
	var pid uint32
	winapi.GetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	return pid
}

// ProcessName returns the lowercased executable basename of hwnd's owning process.
func ProcessName(hwnd uintptr) string {
	pid := WindowPID(hwnd)
	if pid == 0 {
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	var buf [windows.MAX_PATH]uint16
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil || size == 0 {
		return ""
	}
	full := syscall.UTF16ToString(buf[:size])
	return strings.ToLower(filepath.Base(full))
}

// WindowTitle returns the title of hwnd, falling back to its GA_ROOT ancestor if empty.
func WindowTitle(hwnd uintptr) string {
	if hwnd == 0 {
		return ""
	}
	var buf [512]uint16
	n, _, _ := winapi.GetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		root := RootWindow(hwnd)
		if root != 0 && root != hwnd {
			n, _, _ = winapi.GetWindowTextW.Call(root, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		}
	}
	if n == 0 {
		return ""
	}
	return strings.TrimSpace(syscall.UTF16ToString(buf[:n]))
}

// WindowClassName returns the lowercased Win32 class name of hwnd.
func WindowClassName(hwnd uintptr) string {
	if hwnd == 0 {
		return ""
	}
	var buf [256]uint16
	n, _, _ := winapi.GetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return strings.ToLower(syscall.UTF16ToString(buf[:n]))
}

// SnapshotWindow builds a WindowSnapshot for declarative rule matching.
func SnapshotWindow(hwnd uintptr, knownProcess string) WindowSnapshot {
	if hwnd == 0 {
		return WindowSnapshot{Process: knownProcess}
	}
	proc := knownProcess
	if proc == "" {
		proc = ProcessName(hwnd)
	}
	root := RootWindow(hwnd)
	rootCls := ""
	if root != 0 {
		rootCls = WindowClassName(root)
	}
	return WindowSnapshot{
		Process:       proc,
		ClassName:     WindowClassName(hwnd),
		RootClassName: rootCls,
		Title:         WindowTitle(hwnd),
	}
}

// IsCurrentProcessWindow reports whether hwnd belongs to this SnipGlyph process.
func IsCurrentProcessWindow(hwnd uintptr) bool {
	return hwnd != 0 && WindowPID(hwnd) == uint32(os.Getpid())
}

// IsCurrentProcessOverlayWindow reports whether hwnd is a non-activating overlay of this process.
func IsCurrentProcessOverlayWindow(hwnd uintptr) bool {
	if !IsCurrentProcessWindow(hwnd) {
		return false
	}
	idx := gwlExStyleSel
	ex, _, _ := winapi.GetWindowLongPtrW.Call(hwnd, uintptr(idx))
	return ex&wsExNoActivateSel != 0
}

func isDesktopOrTaskbarClass(cls string) bool {
	switch cls {
	case "progman", "workerw", "shell_traywnd", "shell_secondarytraywnd":
		return true
	}
	return false
}

// IsDesktopOrTaskbarWindow reports whether hwnd (or its root) is the Windows Desktop or Taskbar.
func IsDesktopOrTaskbarWindow(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	if isDesktopOrTaskbarClass(WindowClassName(hwnd)) {
		return true
	}
	if root := RootWindow(hwnd); root != 0 && root != hwnd {
		return isDesktopOrTaskbarClass(WindowClassName(root))
	}
	return false
}

// IsCursorIBeam reports whether cursor matches standard Windows IDC_IBEAM.
func IsCursorIBeam(cursor uintptr) bool {
	initCursors()
	return cursor != 0 && cursor == hCursorIBeam
}

// IsCursorArrow reports whether cursor matches standard Windows IDC_ARROW.
func IsCursorArrow(cursor uintptr) bool {
	initCursors()
	return cursor != 0 && cursor == hCursorArrow
}

// IsArrowOrHandCursor reports whether cursor is standard IDC_ARROW or IDC_HAND.
func IsArrowOrHandCursor(cursor uintptr) bool {
	initCursors()
	return cursor != 0 && (cursor == hCursorArrow || cursor == hCursorHand)
}

// IsStandardNonTextCursor reports whether cursor is null or one of the standard non-text system cursors.
func IsStandardNonTextCursor(cursor uintptr) bool {
	initCursors()
	if cursor == 0 {
		return true
	}
	return slices.Contains(standardNonTextCursor[:], cursor)
}

// CursorMatches checks whether cursor matches any CursorKind listed in an adapter rule.
func CursorMatches(cursor uintptr, allowed []CursorKind) bool {
	for _, k := range allowed {
		switch k {
		case CursorHidden:
			if cursor == 0 {
				return true
			}
		case CursorIbeam:
			if IsCursorIBeam(cursor) {
				return true
			}
		case CursorArrow:
			if IsCursorArrow(cursor) {
				return true
			}
		case CursorCustom:
			if !IsStandardNonTextCursor(cursor) && !IsCursorIBeam(cursor) {
				return true
			}
		}
	}
	return false
}

// IsClientPoint checks via WM_NCHITTEST whether pt lies in hwnd's HTCLIENT area.
func IsClientPoint(hwnd uintptr, pt Point) bool {
	if hwnd == 0 {
		return false
	}
	lparam := uintptr(uint32(uint16(int16(pt.X))) | (uint32(uint16(int16(pt.Y))) << 16))
	var hit uintptr
	ok, _, _ := winapi.SendMessageTimeoutW.Call(
		hwnd,
		wmNCHitTest,
		0,
		lparam,
		smtoAbortIfHungWin,
		30,
		uintptr(unsafe.Pointer(&hit)),
	)
	return ok != 0 && hit == htClient
}

// IsPointInsideClientInsets checks whether pt lies inside hwnd's root client area inset by 96-DPI insets.
func IsPointInsideClientInsets(hwnd uintptr, pt Point, insets WindowInsets) bool {
	if insets.IsZero() || hwnd == 0 {
		return true
	}
	root := RootWindow(hwnd)
	var client winRect
	ok, _, _ := winapi.GetClientRect.Call(root, uintptr(unsafe.Pointer(&client)))
	if ok == 0 {
		return true
	}
	var origin winPoint
	ok, _, _ = winapi.ClientToScreen.Call(root, uintptr(unsafe.Pointer(&origin)))
	if ok == 0 {
		return true
	}
	dpi, _, _ := winapi.GetDpiForWindow.Call(root)
	if dpi == 0 {
		dpi = 96
	}
	scale := func(logical int) int32 {
		if logical <= 0 {
			return 0
		}
		return int32((logical*int(dpi) + 48) / 96)
	}
	left := origin.X + client.Left + scale(insets.Left)
	top := origin.Y + client.Top + scale(insets.Top)
	right := origin.X + client.Right - scale(insets.Right)
	bottom := origin.Y + client.Bottom - scale(insets.Bottom)
	if left >= right || top >= bottom {
		return true
	}
	return pt.X >= left && pt.X < right && pt.Y >= top && pt.Y < bottom
}

// IsWin32EditClass checks if hwnd is a non-readonly Win32 Edit/RichEdit/Scintilla control.
func IsWin32EditClass(hwnd uintptr) bool {
	cls := WindowClassName(hwnd)
	if cls == "" {
		return false
	}
	if cls != "edit" && !strings.HasPrefix(cls, "richedit") && !strings.Contains(cls, "scintilla") && !strings.Contains(cls, "editor") {
		return false
	}
	idx := gwlStyleSel
	style, _, _ := winapi.GetWindowLongPtrW.Call(hwnd, uintptr(idx))
	return style&esReadOnly == 0
}

// IsWin32EditOnly checks strictly for non-readonly Win32 Edit / RichEdit controls.
func IsWin32EditOnly(hwnd uintptr) bool {
	cls := WindowClassName(hwnd)
	if cls != "edit" && !strings.HasPrefix(cls, "richedit") {
		return false
	}
	idx := gwlStyleSel
	style, _, _ := winapi.GetWindowLongPtrW.Call(hwnd, uintptr(idx))
	return style&esReadOnly == 0
}

// IsWindowEditable checks whether hwnd or its focused GUI thread child is a Win32 edit control.
func IsWindowEditable(hwnd uintptr) bool {
	if hwnd == 0 || IsDesktopOrTaskbarWindow(hwnd) {
		return false
	}
	tid, _, _ := winapi.GetWindowThreadProcessId.Call(hwnd, 0)
	target := hwnd
	if tid != 0 {
		gti := winGUIThreadInfo{CbSize: uint32(unsafe.Sizeof(winGUIThreadInfo{}))}
		ok, _, _ := winapi.GetGUIThreadInfo.Call(tid, uintptr(unsafe.Pointer(&gti)))
		if ok != 0 && gti.HwndFocus != 0 {
			target = gti.HwndFocus
		}
	}
	if IsDesktopOrTaskbarWindow(target) {
		return false
	}
	return IsWin32EditClass(target)
}

// IsPointWindowEditable checks whether the Win32 child window directly under pt is editable.
func IsPointWindowEditable(pt Point) bool {
	child := WindowFromPoint(pt)
	if child == 0 || IsDesktopOrTaskbarWindow(child) {
		return false
	}
	return IsWin32EditClass(child) || IsWindowEditable(child)
}

// SelectionAllowed suppresses popups during D3D fullscreen games or presentation mode (10s cache).
func SelectionAllowed() bool {
	now, _, _ := winapi.GetTickCount64.Call()
	last := lastNotifyCheckMs.Load()
	if last != 0 && uint64(now) >= last && uint64(now)-last < notifyCacheMs {
		return lastNotifyAllowed.Load()
	}
	var state uint32
	hr, _, _ := winapi.SHQueryUserNotificationState.Call(uintptr(unsafe.Pointer(&state)))
	allowed := true
	if int32(hr) >= 0 {
		allowed = state != qunsRunningD3DFullscreen && state != qunsPresentationMode
	}
	lastNotifyAllowed.Store(allowed)
	lastNotifyCheckMs.Store(uint64(now))
	return allowed
}

// WakeChromiumUIA sends AccessibleObjectFromWindow(OBJID_CLIENT) once per Chromium HWND
// to wake its dormant accessibility tree.
func WakeChromiumUIA(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	if lastWokenHWND.Load() == hwnd {
		return
	}
	if !strings.HasPrefix(WindowClassName(hwnd), "chrome_") {
		return
	}
	lastWokenHWND.Store(hwnd)
	const objidClient = uintptr(0xFFFFFFFC) // (DWORD)-4
	var acc unsafe.Pointer
	hr, _, _ := procAccessibleObjectFromWin.Call(
		hwnd,
		objidClient,
		uintptr(unsafe.Pointer(&iidIAccessible)),
		uintptr(unsafe.Pointer(&acc)),
	)
	if int32(hr) >= 0 && acc != nil {
		// Release IAccessible (IUnknown::Release = slot 2).
		releaseCOM(acc)
	}
}

// IsBrowserWindowHeuristic detects browsers by engine window class or process suffix.
func IsBrowserWindowHeuristic(hwnd uintptr, process string) bool {
	stem := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(process)), ".exe")
	if strings.HasSuffix(stem, "browser") {
		return true
	}
	check := func(cls string) bool {
		return strings.HasPrefix(cls, "chrome_widgetwin_") || cls == "mozillawindowclass"
	}
	if check(WindowClassName(hwnd)) {
		return true
	}
	if root := RootWindow(hwnd); root != 0 && root != hwnd {
		return check(WindowClassName(root))
	}
	return false
}

// MonitorWorkAreaAndScale returns the physical work area and DPI scale factor of the monitor
// containing pt (handling negative secondary monitor coordinates cleanly).
func MonitorWorkAreaAndScale(pt Point, fallbackHWND uintptr) (Rect, float64) {
	hmon, _, _ := winapi.MonitorFromPoint.Call(packPoint(pt), monitorDefaultToNear)
	var work Rect
	if hmon != 0 {
		mi := winMonitorInfo{CbSize: uint32(unsafe.Sizeof(winMonitorInfo{}))}
		if ok, _, _ := winapi.GetMonitorInfoW.Call(hmon, uintptr(unsafe.Pointer(&mi))); ok != 0 {
			work = Rect{
				Left:   mi.RcWork.Left,
				Top:    mi.RcWork.Top,
				Right:  mi.RcWork.Right,
				Bottom: mi.RcWork.Bottom,
			}
		}
		var dpiX, dpiY uint32
		if hr, _, _ := winapi.GetDpiForMonitor.Call(hmon, mdtEffectiveDPI, uintptr(unsafe.Pointer(&dpiX)), uintptr(unsafe.Pointer(&dpiY))); int32(hr) >= 0 && dpiX >= 96 {
			return work, float64(dpiX) / 96.0
		}
	}
	if fallbackHWND != 0 {
		if dpi, _, _ := winapi.GetDpiForWindow.Call(fallbackHWND); dpi >= 96 {
			return work, float64(dpi) / 96.0
		}
	}
	return work, 1.0
}
