//go:build windows

package capture

import (
	"path/filepath"
	"sort"
	"sync"
	"syscall"
	"unsafe"

	"github.com/tailscale/win"
	"golang.org/x/sys/windows"

	"SnipGlyph/internal/winapi"
)

// MonitorInfo describes one display in physical virtual-screen pixels.
type MonitorInfo struct {
	Bounds   Rect
	WorkArea Rect
	Primary  bool
	DPI      int // effective DPI; 96 = 100% scaling
}

// WindowDetails describes a top-level window.
type WindowDetails struct {
	Title   string
	Process string // executable name
	Bounds  Rect   // extended frame bounds, without the drop shadow
}

// Monitor enumeration may run on any goroutine, so it has its own state, unlike the
// capture thread's collectLayout.
var (
	monMu       sync.Mutex
	monHandles  []uintptr
	monCallback = syscall.NewCallback(func(h, _ uintptr, _ *win.RECT, _ uintptr) uintptr {
		monHandles = append(monHandles, h)
		return 1
	})
)

type monitorInfoW struct {
	cbSize    uint32
	rcMonitor win.RECT
	rcWork    win.RECT
	dwFlags   uint32
}

// ListMonitors returns the displays, the primary first and the rest left to right.
func ListMonitors() []MonitorInfo {
	monMu.Lock()
	monHandles = nil
	procEnumDisplayMonitors.Call(0, 0, monCallback, 0)
	handles := monHandles
	monHandles = nil
	monMu.Unlock()

	out := make([]MonitorInfo, 0, len(handles))
	for _, h := range handles {
		mi := monitorInfoW{cbSize: uint32(unsafe.Sizeof(monitorInfoW{}))}
		if r, _, _ := winapi.GetMonitorInfoW.Call(h, uintptr(unsafe.Pointer(&mi))); r == 0 {
			continue
		}
		m := MonitorInfo{
			Bounds:   rectFromWin(mi.rcMonitor),
			WorkArea: rectFromWin(mi.rcWork),
			Primary:  mi.dwFlags&1 != 0, // MONITORINFOF_PRIMARY
			DPI:      96,
		}
		var dx, dy uint32
		if r, _, _ := procGetDpiForMonitor.Call(h, 0, uintptr(unsafe.Pointer(&dx)), uintptr(unsafe.Pointer(&dy))); r == 0 && dx >= 72 {
			m.DPI = int(dx)
		}
		out = append(out, m)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Primary != out[j].Primary {
			return out[i].Primary
		}
		if out[i].Bounds.Left != out[j].Bounds.Left {
			return out[i].Bounds.Left < out[j].Bounds.Left
		}
		return out[i].Bounds.Top < out[j].Bounds.Top
	})
	return out
}

// MonitorIndexAt returns the index in mons of the monitor containing (x, y), or -1.
func MonitorIndexAt(mons []MonitorInfo, x, y int) int {
	for i, m := range mons {
		b := m.Bounds
		if x >= b.Left && x < b.Right && y >= b.Top && y < b.Bottom {
			return i
		}
	}
	return -1
}

// ForegroundWindow describes the foreground window.
func ForegroundWindow() (WindowDetails, bool) {
	hwnd := win.GetForegroundWindow()
	if hwnd == 0 {
		return WindowDetails{}, false
	}
	return describeWindow(hwnd), true
}

// WindowAt describes the top-level window at virtual-screen point (x, y).
func WindowAt(x, y int) (WindowDetails, bool) {
	hwnd := windowUnderScreenPoint(x, y, 0)
	if hwnd == 0 {
		return WindowDetails{}, false
	}
	return describeWindow(hwnd), true
}

func describeWindow(hwnd win.HWND) WindowDetails {
	var wr win.RECT
	if win.DwmGetWindowAttribute(hwnd, win.DWMWA_EXTENDED_FRAME_BOUNDS, unsafe.Pointer(&wr), uint32(unsafe.Sizeof(wr))) != 0 {
		win.GetWindowRect(hwnd, &wr)
	}
	d := WindowDetails{Bounds: rectFromWin(wr)}
	var buf [512]uint16
	if n, _, _ := winapi.GetWindowTextW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf))); n > 0 {
		d.Title = windows.UTF16ToString(buf[:n])
	}
	var pid uint32
	if _, err := windows.GetWindowThreadProcessId(windows.HWND(hwnd), &pid); err == nil && pid != 0 {
		if h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid); err == nil {
			var path [windows.MAX_PATH]uint16
			n := uint32(len(path))
			if windows.QueryFullProcessImageName(h, 0, &path[0], &n) == nil {
				d.Process = filepath.Base(windows.UTF16ToString(path[:n]))
			}
			_ = windows.CloseHandle(h)
		}
	}
	return d
}

func rectFromWin(r win.RECT) Rect {
	return Rect{int(r.Left), int(r.Top), int(r.Right), int(r.Bottom)}
}
