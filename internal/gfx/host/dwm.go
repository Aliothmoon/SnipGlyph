//go:build windows

// Package host implements the pure-Go Win32 message loop, DWM Mica/Acrylic
// chrome, demand-driven VSync frame clock, IMM32 IME bridge, and zero-flicker
// DirectComposition window lifecycle.
package host

import (
	"image"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	modUser32   = windows.NewLazySystemDLL("user32.dll")
	modDwmAPI   = windows.NewLazySystemDLL("dwmapi.dll")
	modShcore   = windows.NewLazySystemDLL("shcore.dll")
	modNtdll    = windows.NewLazySystemDLL("ntdll.dll")
	modKernel32 = windows.NewLazySystemDLL("kernel32.dll")
	modGdi32    = windows.NewLazySystemDLL("gdi32.dll")

	procDwmSetWindowAttribute      = modDwmAPI.NewProc("DwmSetWindowAttribute")
	procDwmExtendFrameIntoClient   = modDwmAPI.NewProc("DwmExtendFrameIntoClientArea")
	procDwmFlush                   = modDwmAPI.NewProc("DwmFlush")
	procRtlGetVersion              = modNtdll.NewProc("RtlGetVersion")
	procGetDpiForWindow            = modUser32.NewProc("GetDpiForWindow")
	procGetDpiForMonitor           = modShcore.NewProc("GetDpiForMonitor")
	procGetSystemMetricsForDpi     = modUser32.NewProc("GetSystemMetricsForDpi")
	procSystemParametersInfoW      = modUser32.NewProc("SystemParametersInfoW")
	procMonitorFromPoint           = modUser32.NewProc("MonitorFromPoint")
	procMonitorFromRect            = modUser32.NewProc("MonitorFromRect")
	procMonitorFromWindow          = modUser32.NewProc("MonitorFromWindow")
	procGetMonitorInfoW            = modUser32.NewProc("GetMonitorInfoW")
	procGetCursorPos               = modUser32.NewProc("GetCursorPos")
	procGetForegroundWindow        = modUser32.NewProc("GetForegroundWindow")
	procSetForegroundWindow        = modUser32.NewProc("SetForegroundWindow")
	procGetWindowThreadProcessId   = modUser32.NewProc("GetWindowThreadProcessId")
	procAttachThreadInput          = modUser32.NewProc("AttachThreadInput")
	procBringWindowToTop           = modUser32.NewProc("BringWindowToTop")
	procGetClassNameW              = modUser32.NewProc("GetClassNameW")
	procSetThreadDpiAwarenessCtx   = modUser32.NewProc("SetThreadDpiAwarenessContext")
	procSetProcessDpiAwarenessCtx  = modUser32.NewProc("SetProcessDpiAwarenessContext")
	procAllowSetForegroundWindow   = modUser32.NewProc("AllowSetForegroundWindow")
	procSetWindowDisplayAffinity   = modUser32.NewProc("SetWindowDisplayAffinity")
	modShell32                     = windows.NewLazySystemDLL("shell32.dll")
	procDragAcceptFiles            = modShell32.NewProc("DragAcceptFiles")
	procDragQueryFileW             = modShell32.NewProc("DragQueryFileW")
	procDragFinish                 = modShell32.NewProc("DragFinish")
	procIsUserAnAdmin              = modShell32.NewProc("IsUserAnAdmin")
)

const (
	dwmwaTransitionsForceDisabled = 3
	dwmwaUseImmersiveDarkMode     = 20
	dwmwaWindowCornerPreference = 33
	dwmwaBorderColor            = 34
	dwmwaSystemBackdropType     = 38

	dwmwcpDefault    uint32 = 0
	dwmwcpDoNotRound uint32 = 1
	dwmwcpRound      uint32 = 2
	dwmwcpRoundSmall uint32 = 3

	dwmsbtAuto            uint32 = 0
	dwmsbtNone            uint32 = 1
	dwmsbtMainWindow      uint32 = 2 // Mica
	dwmsbtTransientWindow uint32 = 3 // Acrylic
	dwmsbtTabbedWindow    uint32 = 4 // Mica Alt

	spiGetHighContrast        = 0x0042
	spiGetWheelScrollLines    = 0x0068
	spiGetClientAreaAnimation = 0x1042
	hcfHighContrastOn         = 0x00000001

	monitorDefaultToNearest = 2
	mdtEffectiveDPI         = 0
)

// BackdropMode selects the Windows system backdrop material.
type BackdropMode uint8

const (
	BackdropMica BackdropMode = iota
	BackdropAcrylic
	BackdropMicaAlt
	BackdropOpaque
	BackdropTransparent // True per-pixel DirectComposition alpha without Mica/Acrylic blur or DWM border
)

// RoundMode selects the Windows 11 DWM corner radius preference.
type RoundMode uint8

const (
	RoundDefault RoundMode = iota
	RoundSmall
	RoundNone
)

type rtlOSVersionInfoExW struct {
	OSVersionInfoSize uint32
	MajorVersion      uint32
	MinorVersion      uint32
	BuildNumber       uint32
	PlatformId        uint32
	CSDVersion        [128]uint16
	ServicePackMajor  uint16
	ServicePackMinor  uint16
	SuiteMask         uint16
	ProductType       byte
	Reserved          byte
}

var winBuildOnce = sync.OnceValue(func() uint32 {
	var v rtlOSVersionInfoExW
	v.OSVersionInfoSize = uint32(unsafe.Sizeof(v))
	if r1, _, _ := procRtlGetVersion.Call(uintptr(unsafe.Pointer(&v))); r1 == 0 {
		return v.BuildNumber
	}
	return 0
})

// WindowsBuild returns the real Windows OS build number (e.g. 22621 for Win11 22H2).
func WindowsBuild() uint32 { return winBuildOnce() }

// SupportsMica reports whether the OS supports DWMWA_SYSTEMBACKDROP_TYPE (Win11 22H2+).
func SupportsMica() bool { return WindowsBuild() >= 22621 }

// SupportsWin11Corners reports whether DWMWA_WINDOW_CORNER_PREFERENCE is supported.
func SupportsWin11Corners() bool { return WindowsBuild() >= 22000 }

type margins struct {
	Left, Right, Top, Bottom int32
}

type highContrastW struct {
	Size          uint32
	Flags         uint32
	DefaultScheme *uint16
}

// IsHighContrast reports whether Windows High Contrast mode is active.
func IsHighContrast() bool {
	var hc highContrastW
	hc.Size = uint32(unsafe.Sizeof(hc))
	r1, _, _ := procSystemParametersInfoW.Call(spiGetHighContrast, uintptr(hc.Size), uintptr(unsafe.Pointer(&hc)), 0)
	return r1 != 0 && (hc.Flags&hcfHighContrastOn) != 0
}

// IsTransparencyEnabled reports whether Windows transparency effects are on.
func IsTransparencyEnabled() bool {
	if IsHighContrast() {
		return false
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return true
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue("EnableTransparency")
	if err != nil {
		return true
	}
	return v != 0
}

// IsSystemDarkMode reports whether Windows apps are configured to use dark mode.
func IsSystemDarkMode() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue("AppsUseLightTheme")
	if err != nil {
		return false
	}
	return v == 0
}

// IsReducedMotionEnabled reports whether Windows client-area animations are off.
func IsReducedMotionEnabled() bool {
	var on int32 = 1
	r1, _, _ := procSystemParametersInfoW.Call(spiGetClientAreaAnimation, 0, uintptr(unsafe.Pointer(&on)), 0)
	return r1 != 0 && on == 0
}

// SystemAccentColor reads the Windows DWM accent color (RGB).
func SystemAccentColor() (r, g, b uint8, ok bool) {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\DWM`, registry.QUERY_VALUE)
	if err != nil {
		return 0, 0, 0, false
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue("AccentColor")
	if err != nil {
		v, _, err = k.GetIntegerValue("ColorizationColor")
		if err != nil {
			return 0, 0, 0, false
		}
		// ColorizationColor is 0xAARRGGBB.
		return uint8((v >> 16) & 0xFF), uint8((v >> 8) & 0xFF), uint8(v & 0xFF), true
	}
	// AccentColor is 0xAABBGGRR.
	return uint8(v & 0xFF), uint8((v >> 8) & 0xFF), uint8((v >> 16) & 0xFF), true
}

// WheelScrollLines returns the Windows configured lines per wheel notch.
func WheelScrollLines() int {
	var lines uint32 = 3
	procSystemParametersInfoW.Call(spiGetWheelScrollLines, 0, uintptr(unsafe.Pointer(&lines)), 0)
	if lines == 0 || lines > 12 {
		return 3
	}
	return int(lines)
}

// SetTransitionsDisabled toggles Windows DWM native open/close transitions on hwnd.
func SetTransitionsDisabled(hwnd uintptr, disabled bool) {
	var v uint32
	if disabled {
		v = 1
	}
	procDwmSetWindowAttribute.Call(hwnd, dwmwaTransitionsForceDisabled, uintptr(unsafe.Pointer(&v)), 4)
}

// ApplyChrome configures DWM dark mode, rounded corners, and Mica/Acrylic
// backdrop on hwnd. Returns true when a transparent system backdrop is active
// (so the Direct2D surface should clear to transparent black).
func ApplyChrome(hwnd uintptr, dark bool, backdrop BackdropMode, round RoundMode, maximized bool) bool {
	var darkVal uint32
	if dark {
		darkVal = 1
	}
	procDwmSetWindowAttribute.Call(hwnd, dwmwaUseImmersiveDarkMode, uintptr(unsafe.Pointer(&darkVal)), 4)

	if backdrop == BackdropTransparent {
		if SupportsMica() {
			var bt uint32 = dwmsbtNone
			procDwmSetWindowAttribute.Call(hwnd, dwmwaSystemBackdropType, uintptr(unsafe.Pointer(&bt)), 4)
		}
		if SupportsWin11Corners() {
			corner := dwmwcpDoNotRound
			procDwmSetWindowAttribute.Call(hwnd, dwmwaWindowCornerPreference, uintptr(unsafe.Pointer(&corner)), 4)
			var borderNone uint32 = 0xFFFFFFFE // DWMWA_COLOR_NONE
			procDwmSetWindowAttribute.Call(hwnd, dwmwaBorderColor, uintptr(unsafe.Pointer(&borderNone)), 4)
		}
		SetShadowEnabled(hwnd, false)
		m := margins{Left: -1, Right: -1, Top: -1, Bottom: -1}
		procDwmExtendFrameIntoClient.Call(hwnd, uintptr(unsafe.Pointer(&m)))
		return true
	}

	if SupportsWin11Corners() {
		var corner uint32 = dwmwcpRound
		switch {
		case maximized || round == RoundNone:
			corner = dwmwcpDoNotRound
		case round == RoundSmall:
			corner = dwmwcpRoundSmall
		}
		procDwmSetWindowAttribute.Call(hwnd, dwmwaWindowCornerPreference, uintptr(unsafe.Pointer(&corner)), 4)
	}

	effectiveTransparent := false
	if SupportsMica() {
		var bt uint32 = dwmsbtNone
		if backdrop != BackdropOpaque && IsTransparencyEnabled() {
			switch backdrop {
			case BackdropAcrylic:
				bt = dwmsbtTransientWindow
			case BackdropMicaAlt:
				bt = dwmsbtTabbedWindow
			default:
				bt = dwmsbtMainWindow
			}
			effectiveTransparent = true
		}
		procDwmSetWindowAttribute.Call(hwnd, dwmwaSystemBackdropType, uintptr(unsafe.Pointer(&bt)), 4)
	}

	var m margins
	if effectiveTransparent {
		// Full-sheet glass lets DWM paint Mica/Acrylic behind DirectComposition.
		m = margins{Left: -1, Right: -1, Top: -1, Bottom: -1}
	} else {
		// 1px extended frame preserves the native DWM shadow on frameless windows.
		m = margins{Top: 1}
	}
	procDwmExtendFrameIntoClient.Call(hwnd, uintptr(unsafe.Pointer(&m)))
	return effectiveTransparent
}

// EnablePerMonitorDPIv2 enables Per-Monitor DPI Awareness v2 for the process/thread.
func EnablePerMonitorDPIv2() {
	const dpiAwarenessContextPerMonitorAwareV2 = ^uintptr(3) // (HANDLE)-4
	if procSetProcessDpiAwarenessCtx.Find() == nil {
		procSetProcessDpiAwarenessCtx.Call(dpiAwarenessContextPerMonitorAwareV2)
	}
	if procSetThreadDpiAwarenessCtx.Find() == nil {
		procSetThreadDpiAwarenessCtx.Call(dpiAwarenessContextPerMonitorAwareV2)
	}
}

type rectW struct {
	Left, Top, Right, Bottom int32
}

type pointW struct {
	X, Y int32
}

type monitorInfoW struct {
	Size    uint32
	Monitor rectW
	Work    rectW
	Flags   uint32
}

func WindowDPI(hwnd uintptr) int {
	if procGetDpiForWindow.Find() == nil {
		if d, _, _ := procGetDpiForWindow.Call(hwnd); d >= 72 {
			return int(d)
		}
	}
	return 96
}

func monitorInfoAndDPI(hmon uintptr) (work image.Rectangle, dpi int) {
	dpi = 96
	var mi monitorInfoW
	mi.Size = uint32(unsafe.Sizeof(mi))
	if r1, _, _ := procGetMonitorInfoW.Call(hmon, uintptr(unsafe.Pointer(&mi))); r1 != 0 {
		work = image.Rect(int(mi.Work.Left), int(mi.Work.Top), int(mi.Work.Right), int(mi.Work.Bottom))
	}
	if procGetDpiForMonitor.Find() == nil {
		var dx, dy uint32
		if r1, _, _ := procGetDpiForMonitor.Call(hmon, mdtEffectiveDPI, uintptr(unsafe.Pointer(&dx)), uintptr(unsafe.Pointer(&dy))); r1 == 0 && dy >= 72 {
			dpi = int(dy)
		}
	}
	return work, dpi
}

func CursorPos() image.Point {
	var pt pointW
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	return image.Pt(int(pt.X), int(pt.Y))
}

func WorkAreaForPoint(pt image.Point) (image.Rectangle, int) {
	packed := uintptr(uint32(int32(pt.X))) | (uintptr(uint32(int32(pt.Y))) << 32)
	hmon, _, _ := procMonitorFromPoint.Call(packed, monitorDefaultToNearest)
	return monitorInfoAndDPI(hmon)
}

func WorkAreaForRect(r image.Rectangle) (image.Rectangle, int) {
	wr := rectW{Left: int32(r.Min.X), Top: int32(r.Min.Y), Right: int32(r.Max.X), Bottom: int32(r.Max.Y)}
	hmon, _, _ := procMonitorFromRect.Call(uintptr(unsafe.Pointer(&wr)), monitorDefaultToNearest)
	return monitorInfoAndDPI(hmon)
}

func WorkAreaForWindow(hwnd uintptr) (image.Rectangle, int) {
	hmon, _, _ := procMonitorFromWindow.Call(hwnd, monitorDefaultToNearest)
	return monitorInfoAndDPI(hmon)
}

func ForegroundWindow() uintptr {
	h, _, _ := procGetForegroundWindow.Call()
	return h
}

func SetForegroundWindow(hwnd uintptr) bool {
	r1, _, _ := procSetForegroundWindow.Call(hwnd)
	return r1 != 0
}

// DwmFlush waits for the Desktop Window Manager to present the current frame.
func DwmFlush() {
	procDwmFlush.Call()
}

// ForceForeground reliably activates and focuses hwnd even when invoked from a
// background system tray notification or Windows 11 tray overflow flyout.
func ForceForeground(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	fg := ForegroundWindow()
	if fg == hwnd {
		procSetFocus.Call(hwnd)
		return
	}
	var fgPID uint32
	fgTID, _, _ := procGetWindowThreadProcessId.Call(fg, uintptr(unsafe.Pointer(&fgPID)))
	curTID, _, _ := procGetCurrentThreadId.Call()
	attached := false
	if fg != 0 && fgTID != 0 && fgTID != curTID {
		r1, _, _ := procAttachThreadInput.Call(curTID, fgTID, 1)
		attached = r1 != 0
	}
	procBringWindowToTop.Call(hwnd)
	procSetForegroundWindow.Call(hwnd)
	procSetFocus.Call(hwnd)
	if attached {
		procAttachThreadInput.Call(curTID, fgTID, 0)
	}
	if ForegroundWindow() != hwnd {
		ex, _, _ := procGetWindowLongPtrW.Call(hwnd, gwlExStyle)
		wasTop := (ex & wsExTopMost) != 0
		if !wasTop {
			procSetWindowPos.Call(hwnd, hwndTopMost, 0, 0, 0, 0, swpNoMove|swpNoSize)
			procSetWindowPos.Call(hwnd, hwndNoTopMost, 0, 0, 0, 0, swpNoMove|swpNoSize)
		}
		procSetForegroundWindow.Call(hwnd)
		procSetFocus.Call(hwnd)
	}
}

// IsDesktopShellWindow reports whether hwnd is the Windows Desktop wallpaper
// shell window (Progman / WorkerW) activated when clicking empty desktop space.
func IsDesktopShellWindow(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	var buf [64]uint16
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return false
	}
	cls := windows.UTF16ToString(buf[:n])
	return cls == "Progman" || cls == "WorkerW"
}

// IsCurrentProcessWindow reports whether hwnd belongs to the running SnipGlyph process.
func IsCurrentProcessWindow(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	var pid uint32
	procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	return pid != 0 && pid == windows.GetCurrentProcessId()
}

// SendToBottom lowers hwnd to the bottom of the normal Z-order without hiding or activating.
func SendToBottom(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	const hwndBottom uintptr = 1
	procSetWindowPos.Call(hwnd, hwndBottom, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
}

// SetExcludedFromCapture hides or reveals hwnd from screen capture APIs (WDA_EXCLUDEFROMCAPTURE = 0x11).
func SetExcludedFromCapture(hwnd uintptr, excluded bool) bool {
	if hwnd == 0 {
		return false
	}
	var aff uintptr
	if excluded {
		aff = 0x00000011
	}
	r1, _, _ := procSetWindowDisplayAffinity.Call(hwnd, aff)
	return r1 != 0
}

// SetShadowEnabled enables or disables the DWM non-client drop shadow on a frameless/popup window.
func SetShadowEnabled(hwnd uintptr, enabled bool) {
	if hwnd == 0 {
		return
	}
	const dwmwaNCRenderingPolicy = 2
	var policy uint32 = 1 // DWMNCRP_DISABLED
	m := margins{}
	if enabled {
		policy = 2 // DWMNCRP_ENABLED
		m = margins{1, 1, 1, 1}
	} else if w := rt.windows[hwnd]; w != nil && w.cfg.Backdrop == BackdropTransparent {
		// Preserve full-client glass sheet margins (-1) on BackdropTransparent windows
		// so disabling drop shadow never reverts DWM to an opaque/tinted frame sheet.
		m = margins{-1, -1, -1, -1}
	}
	procDwmSetWindowAttribute.Call(hwnd, dwmwaNCRenderingPolicy, uintptr(unsafe.Pointer(&policy)), 4)
	procDwmExtendFrameIntoClient.Call(hwnd, uintptr(unsafe.Pointer(&m)))
}
