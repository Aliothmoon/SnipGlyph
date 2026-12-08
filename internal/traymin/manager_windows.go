//go:build windows

package traymin

import (
	"encoding/json"
	"fmt"
	"image"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/tailscale/win"
	"golang.org/x/image/draw"
	"golang.org/x/sys/windows"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx/host"
)

const (
	wmTrayMinCallback = 0x8000 + 102 // WM_APP + 102 (distinct from main tray WM_APP+101)
	wmEndSession      = 0x0016
	wmDisplayChange   = 0x007E
	wmClose           = 0x0010
	wmGetIcon         = 0x007F
	wmLButtonUp       = 0x0202
	wmRButtonUp       = 0x0205
	wmContextMenu     = 0x007B
	ninKeySelect      = 0x0401

	nimAdd        = 0x00000000
	nimModify     = 0x00000001
	nimDelete     = 0x00000002
	nimSetVersion = 0x00000004

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004
	nifShowTip = 0x00000080

	notifyIconVersion4 = 4

	smtoAbortIfHung = 0x0002
	iconSmall       = 0
	iconBig         = 1
	iconSmall2      = 2

	gaRoot            = 2
	gwlExStyle  uintptr = ^uintptr(19) // -20
	gwlStyle    uintptr = ^uintptr(15) // -16
	gclpHIcon   uintptr = ^uintptr(13) // -14
	gclpHIconSm uintptr = ^uintptr(33) // -34
	wsChild           = 0x40000000
	wsExToolWindow    = 0x00000080
	wsExAppWindow     = 0x00040000
	swpNoSize         = 0x0001
	swpNoMove         = 0x0002
	swpNoZOrder       = 0x0004
	swpNoActivate     = 0x0010
	swpFrameChanged   = 0x0020
	hwndBottom        = 1
	swHide            = 0
	swShow            = 5
	swShowMaximized   = 3
	swRestore         = 9
	swShowNoActivate  = 4

	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79

	shgfiIcon      = 0x000000100
	shgfiSmallIcon = 0x000000001
	idiApplication = 32512

	pwRenderFullContent = 0x00000002

	dwmTnpRectDestination = 0x00000001
	dwmTnpOpacity         = 0x00000004
	dwmTnpVisible         = 0x00000008

	coinitApartmentThreaded = 0x2
	clsctxInprocServer      = 0x1
)

var (
	user32                     = windows.NewLazySystemDLL("user32.dll")
	shell32                    = windows.NewLazySystemDLL("shell32.dll")
	kernel32                   = windows.NewLazySystemDLL("kernel32.dll")
	gdi32                      = windows.NewLazySystemDLL("gdi32.dll")
	ole32                      = windows.NewLazySystemDLL("ole32.dll")
	dwmapi                     = windows.NewLazySystemDLL("dwmapi.dll")
	procGetForegroundWindow    = user32.NewProc("GetForegroundWindow")
	procGetAncestor            = user32.NewProc("GetAncestor")
	procIsWindow               = user32.NewProc("IsWindow")
	procIsWindowVisible        = user32.NewProc("IsWindowVisible")
	procIsIconic               = user32.NewProc("IsIconic")
	procIsZoomed               = user32.NewProc("IsZoomed")
	procShowWindow             = user32.NewProc("ShowWindow")
	procSetForegroundWindow    = user32.NewProc("SetForegroundWindow")
	procAllowSetForegroundWin  = user32.NewProc("AllowSetForegroundWindow")
	procGetWindowTextW         = user32.NewProc("GetWindowTextW")
	procGetClassNameW          = user32.NewProc("GetClassNameW")
	procGetWindowThreadPID     = user32.NewProc("GetWindowThreadProcessId")
	procGetWindowLongPtrW      = user32.NewProc("GetWindowLongPtrW")
	procSetWindowLongPtrW      = user32.NewProc("SetWindowLongPtrW")
	procGetClassLongPtrW       = user32.NewProc("GetClassLongPtrW")
	procGetWindowRect          = user32.NewProc("GetWindowRect")
	procGetWindowPlacement     = user32.NewProc("GetWindowPlacement")
	procSetWindowPlacement     = user32.NewProc("SetWindowPlacement")
	procSetWindowPos           = user32.NewProc("SetWindowPos")
	procGetSystemMetrics       = user32.NewProc("GetSystemMetrics")
	procSendMessageTimeoutW    = user32.NewProc("SendMessageTimeoutW")
	procPostMessageW           = user32.NewProc("PostMessageW")
	procFindWindowExW          = user32.NewProc("FindWindowExW")
	procLoadIconW              = user32.NewProc("LoadIconW")
	procDestroyIcon            = user32.NewProc("DestroyIcon")
	procGetIconInfo            = user32.NewProc("GetIconInfo")
	procPrintWindow            = user32.NewProc("PrintWindow")
	procShellNotifyIconW       = shell32.NewProc("Shell_NotifyIconW")
	procSHGetFileInfoW         = shell32.NewProc("SHGetFileInfoW")
	procGetTickCount64         = kernel32.NewProc("GetTickCount64")
	procGetObjectW             = gdi32.NewProc("GetObjectW")
	procGetDIBits              = gdi32.NewProc("GetDIBits")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procCoInitializeEx         = ole32.NewProc("CoInitializeEx")
	procCoCreateInstance       = ole32.NewProc("CoCreateInstance")
	procDwmRegisterThumbnail   = dwmapi.NewProc("DwmRegisterThumbnail")
	procDwmUnregisterThumbnail = dwmapi.NewProc("DwmUnregisterThumbnail")
	procDwmUpdateThumbProps    = dwmapi.NewProc("DwmUpdateThumbnailProperties")
	procDwmQueryThumbSrcSize   = dwmapi.NewProc("DwmQueryThumbnailSourceSize")
)

var (
	clsidTaskbarList = windows.GUID{Data1: 0x56FDF344, Data2: 0xFD6D, Data3: 0x11D0, Data4: [8]byte{0x95, 0x8A, 0x00, 0x60, 0x97, 0xC9, 0xA0, 0x90}}
	iidTaskbarList   = windows.GUID{Data1: 0x56FDF342, Data2: 0xFD6D, Data3: 0x11D0, Data4: [8]byte{0x95, 0x8A, 0x00, 0x60, 0x97, 0xC9, 0xA0, 0x90}}
)

type notifyIconDataW struct {
	CbSize           uint32
	HWnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         [16]byte
	HBalloonIcon     uintptr
}

type windowPlacement struct {
	Length           uint32
	Flags            uint32
	ShowCmd          uint32
	PtMinPosition    win.POINT
	PtMaxPosition    win.POINT
	RcNormalPosition win.RECT
}

type shFileInfoW struct {
	HIcon         uintptr
	IIcon         int32
	DwAttributes  uint32
	SzDisplayName [260]uint16
	SzTypeName    [80]uint16
}

type iconInfo struct {
	FIcon    int32
	XHotspot uint32
	YHotspot uint32
	HbmMask  uintptr
	HbmColor uintptr
}

type gdiBitmap struct {
	BmType       int32
	BmWidth      int32
	BmHeight     int32
	BmWidthBytes int32
	BmPlanes     uint16
	BmBitsPixel  uint16
	BmBits       uintptr
}

type dwmThumbnailProperties struct {
	dwFlags               uint32
	rcDestination         win.RECT
	rcSource              win.RECT
	opacity               byte
	fVisible              int32
	fSourceClientAreaOnly int32
}

type winSize struct {
	CX int32
	CY int32
}

// Options wires TrayMin callbacks into the host application.
type Options struct {
	StatePath   string // Path to tray_windows.json for crash recovery
	LivePreview bool   // Default hide mode: true = off-screen keep-alive + live DWM preview; false = classic SW_HIDE
	OnChange    func() // Fired on UI thread whenever the managed hidden-window list changes
	OnOpenPage  func(id uint32)
	OnPinLive   func(hwnd uintptr, title string)
	OnToast     func(msg string)
}

type managedEntry struct {
	info         WindowInfo
	nid          notifyIconDataW
	ownedIcon    bool
	origExStyle  uintptr
	origRect     win.RECT
	normalRect   win.RECT
	wasMaximized bool
	wasIconic    bool
	// tabDeleted records that ITaskbarList::DeleteTab was applied. On Windows 11 that
	// removal is sticky: a later SW_SHOW will NOT bring the taskbar button back, so every
	// restore path must call AddTab explicitly (even after a live→classic conversion).
	tabDeleted   bool
	parkX, parkY int32
}

// Manager coordinates minimizing arbitrary third-party windows to the Windows
// system tray (Traymond-style) with optional live off-screen DWM preview,
// single-click restore, Explorer TaskbarCreated recovery, and crash persistence.
type Manager struct {
	mu           sync.Mutex
	opts         Options
	hostHWND     uintptr
	nextID       uint32
	entries      []*managedEntry
	livePreview  bool
	disposed     bool
	watchdogStop chan struct{}
	lastClickAt  map[uint32]time.Time
	taskbarObj   *taskbarListCOM // cached ITaskbarList* on UI thread
}

type taskbarListCOM struct {
	vtbl *[8]uintptr
}

// NewManager creates a TrayMin manager attached to host.MsgHWND(). Must be called on the UI thread after host.Init().
func NewManager(opts Options) *Manager {
	m := &Manager{
		opts:        opts,
		hostHWND:    host.MsgHWND(),
		nextID:      1000,
		livePreview: opts.LivePreview,
		lastClickAt: make(map[uint32]time.Time),
	}
	if m.hostHWND != 0 {
		host.RegisterMsgHook(wmTrayMinCallback, m.onTrayMsg)
		host.RegisterMsgHook(wmEndSession, func(_, wp, _ uintptr) uintptr {
			if wp != 0 {
				m.RestoreAll()
			}
			return 0
		})
		host.RegisterMsgHook(wmDisplayChange, func(_, _, _ uintptr) uintptr {
			m.recheckParkedAfterDisplayChange()
			return 0
		})
	}
	return m
}

// LivePreview reports whether newly minimized windows use off-screen live-preview mode.
func (m *Manager) LivePreview() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.livePreview
}

// SetLivePreview toggles between live-preview keep-alive mode and classic SW_HIDE mode.
// Existing minimized windows keep working seamlessly and can also be switched on demand.
func (m *Manager) SetLivePreview(on bool) {
	m.mu.Lock()
	m.livePreview = on
	m.mu.Unlock()
}

// SetLivePreviewAndConvert toggles the mode and converts currently hidden windows to the new mode.
func (m *Manager) SetLivePreviewAndConvert(on bool) {
	m.SetLivePreview(on)
	host.Do(func() {
		m.mu.Lock()
		list := append([]*managedEntry(nil), m.entries...)
		m.mu.Unlock()
		changed := false
		for _, e := range list {
			m.mu.Lock()
			hwnd := e.info.HWND
			mode := e.info.Mode
			className := e.info.ClassName
			wasIconic := e.wasIconic
			m.mu.Unlock()
			if !isWindowAlive(hwnd) {
				continue
			}
			if on && mode == ModeClassicSWHide && !isUWPFrameClass(className) && !wasIconic {
				if m.convertEntryToLive(e) {
					changed = true
				}
			} else if !on && mode == ModeLiveKeep {
				m.convertEntryToClassic(e)
				changed = true
			}
		}
		if changed {
			m.mu.Lock()
			m.saveStateLocked()
			m.mu.Unlock()
			m.notifyChange()
		}
	})
}

func (m *Manager) convertEntryToLive(e *managedEntry) bool {
	hwnd := e.info.HWND
	vLeft, vTop, vWidth, vHeight := virtualScreenBounds()
	w := max(100, int(e.origRect.Right-e.origRect.Left))
	h := max(80, int(e.origRect.Bottom-e.origRect.Top))
	parkX, parkY := ComputeParkPosition(vLeft, vTop, vWidth, vHeight, w, h)

	// Apply tool-window style and park off-screen BEFORE showing so the window never flashes on screen.
	newEx := (e.origExStyle | wsExToolWindow) &^ wsExAppWindow
	procSetWindowLongPtrW.Call(hwnd, gwlExStyle, newEx)
	if e.wasMaximized {
		// Clear WS_MAXIMIZE while hidden so SetWindowPos places it cleanly off-screen.
		procShowWindow.Call(hwnd, swShowNoActivate)
		procShowWindow.Call(hwnd, swRestore)
		procSetWindowPos.Call(hwnd, hwndBottom, uintptr(int32(parkX)), uintptr(int32(parkY)), uintptr(w), uintptr(h), swpNoActivate|swpFrameChanged)
	} else {
		procSetWindowPos.Call(hwnd, hwndBottom, uintptr(int32(parkX)), uintptr(int32(parkY)), uintptr(w), uintptr(h), swpNoActivate|swpFrameChanged)
		procShowWindow.Call(hwnd, swShowNoActivate)
	}
	m.taskbarDeleteTab(hwnd)
	m.mu.Lock()
	e.tabDeleted = true
	m.mu.Unlock()

	var after win.RECT
	procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&after)))
	if RectOverlapsVirtualScreen(int(after.Left), int(after.Top), int(after.Right), int(after.Bottom), vLeft, vTop, vWidth, vHeight) {
		procShowWindow.Call(hwnd, swHide)
		procSetWindowLongPtrW.Call(hwnd, gwlExStyle, e.origExStyle)
		return false
	}
	m.mu.Lock()
	e.info.Mode = ModeLiveKeep
	e.parkX, e.parkY = int32(parkX), int32(parkY)
	m.mu.Unlock()
	return true
}

func (m *Manager) convertEntryToClassic(e *managedEntry) {
	hwnd := e.info.HWND
	snap := capturePreHideSnapshot(hwnd)
	// Restore coordinates back to original rect before hiding so restoring later is exact.
	procShowWindow.Call(hwnd, swHide)
	procSetWindowLongPtrW.Call(hwnd, gwlExStyle, e.origExStyle)
	w := max(100, int(e.normalRect.Right-e.normalRect.Left))
	h := max(80, int(e.normalRect.Bottom-e.normalRect.Top))
	procSetWindowPos.Call(hwnd, 0, uintptr(e.normalRect.Left), uintptr(e.normalRect.Top), uintptr(w), uintptr(h), swpNoZOrder|swpNoActivate|swpFrameChanged)
	m.mu.Lock()
	if snap != nil {
		e.info.Snapshot = snap
	}
	e.info.Mode = ModeClassicSWHide
	m.mu.Unlock()
}

// List returns a snapshot of all currently minimized-to-tray windows.
func (m *Manager) List() []WindowInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]WindowInfo, len(m.entries))
	for i, e := range m.entries {
		out[i] = e.info
	}
	return out
}

// Count returns how many windows are currently minimized to tray.
func (m *Manager) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.entries)
}

// MinimizeForeground hides the current foreground window to the system tray (Win+Shift+Z).
// Safe to call from any goroutine.
func (m *Manager) MinimizeForeground() error {
	var retErr error
	host.Do(func() {
		fg, _, _ := procGetForegroundWindow.Call()
		if fg == 0 {
			retErr = ErrNoForegroundWindow
			return
		}
		retErr = m.minimizeHWNDOnUI(fg)
	})
	return retErr
}

func (m *Manager) minimizeHWNDOnUI(rawHWND uintptr) error {
	hwnd := rawHWND
	if root, _, _ := procGetAncestor.Call(rawHWND, gaRoot); root != 0 {
		hwnd = root
	}
	if hwnd == 0 || !isWindowAlive(hwnd) || !isWindowVisible(hwnd) {
		return ErrUnsupportedWindow
	}
	pid := windowPID(hwnd)
	if pid == 0 || pid == uint32(os.Getpid()) {
		return ErrOwnProcessWindow
	}

	m.mu.Lock()
	for _, existing := range m.entries {
		if existing.info.HWND == hwnd {
			m.mu.Unlock()
			return nil
		}
	}
	if len(m.entries) >= MaxHiddenWindows {
		m.mu.Unlock()
		return ErrTooManyWindows
	}
	wantLive := m.livePreview
	m.mu.Unlock()

	style, _, _ := procGetWindowLongPtrW.Call(hwnd, gwlStyle)
	if style&wsChild != 0 {
		return ErrUnsupportedWindow
	}

	className := windowClassName(hwnd)
	procName := processBaseName(pid)
	if IsProtectedShellWindow(className, procName) {
		return ErrUnsupportedWindow
	}

	var origRect win.RECT
	procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&origRect)))
	origW := int(origRect.Right - origRect.Left)
	origH := int(origRect.Bottom - origRect.Top)
	if origW <= 0 || origH <= 0 {
		return ErrUnsupportedWindow
	}

	var wp windowPlacement
	wp.Length = uint32(unsafe.Sizeof(wp))
	procGetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&wp)))
	normalRect := wp.RcNormalPosition
	if normalRect.Right-normalRect.Left <= 0 || normalRect.Bottom-normalRect.Top <= 0 {
		normalRect = origRect
	}
	wasZoomed, _, _ := procIsZoomed.Call(hwnd)
	wasIconic, _, _ := procIsIconic.Call(hwnd)
	origExStyle, _, _ := procGetWindowLongPtrW.Call(hwnd, gwlExStyle)

	title := windowTitle(hwnd)
	if strings.TrimSpace(title) == "" {
		title = procName
	}
	if title == "" {
		title = fmt.Sprintf("窗口 0x%X", hwnd)
	}

	hicon, ownedIcon := extractWindowIcon(hwnd, pid, className)
	iconImg := hiconToNRGBA(hicon)
	snap := capturePreHideSnapshot(hwnd)

	useLive := wantLive && !isUWPFrameClass(className) && wasIconic == 0
	actualMode := ModeClassicSWHide
	tabDeleted := false
	var parkX, parkY int32

	if useLive {
		vLeft, vTop, vWidth, vHeight := virtualScreenBounds()
		px, py := ComputeParkPosition(vLeft, vTop, vWidth, vHeight, origW, origH)
		parkX, parkY = int32(px), int32(py)

		if wasZoomed != 0 {
			// Restore from WS_MAXIMIZE so SetWindowPos can park off-screen cleanly without clipping to monitor workarea.
			procShowWindow.Call(hwnd, swRestore)
		}
		newEx := (origExStyle | wsExToolWindow) &^ wsExAppWindow
		procSetWindowLongPtrW.Call(hwnd, gwlExStyle, newEx)
		m.taskbarDeleteTab(hwnd)
		procSetWindowPos.Call(hwnd, hwndBottom, uintptr(parkX), uintptr(parkY), uintptr(origW), uintptr(origH), swpNoActivate|swpFrameChanged)

		// Verify UIPI / permission: did the window actually move off the visible virtual screen?
		var after win.RECT
		procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&after)))
		if !RectOverlapsVirtualScreen(int(after.Left), int(after.Top), int(after.Right), int(after.Bottom), vLeft, vTop, vWidth, vHeight) {
			actualMode = ModeLiveKeep
			tabDeleted = true
		} else {
			// Target refused off-screen move (e.g. elevated UIPI window or custom clamp). Roll back style and try classic SW_HIDE.
			procSetWindowLongPtrW.Call(hwnd, gwlExStyle, origExStyle)
			m.taskbarAddTab(hwnd)
			if wasZoomed != 0 {
				procShowWindow.Call(hwnd, swShowMaximized)
			}
			useLive = false
		}
	}

	if !useLive {
		procShowWindow.Call(hwnd, swHide)
		if isWindowVisible(hwnd) {
			if ownedIcon && hicon != 0 {
				procDestroyIcon.Call(hicon)
			}
			return ErrElevatedOrProtected
		}
		actualMode = ModeClassicSWHide
	}

	m.mu.Lock()
	uid := m.nextID
	m.nextID++
	m.mu.Unlock()

	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.HWnd = m.hostHWND
	nid.UID = uid
	nid.UFlags = nifMessage | nifIcon | nifTip | nifShowTip
	nid.UCallbackMessage = wmTrayMinCallback
	nid.HIcon = hicon
	copyUTF16(nid.SzTip[:], formatTrayTooltip(title, procName))

	if !addNotifyIconWithRetry(&nid) {
		// Roll back hiding so the user NEVER loses a window if Explorer rejected NIM_ADD!
		m.restoreRawWindow(hwnd, pid, actualMode, origExStyle, origRect, normalRect, wasZoomed != 0, wasIconic != 0, tabDeleted)
		if ownedIcon && hicon != 0 {
			procDestroyIcon.Call(hicon)
		}
		return fmt.Errorf("Shell_NotifyIconW(NIM_ADD) failed")
	}

	entry := &managedEntry{
		info: WindowInfo{
			ID:          uid,
			HWND:        hwnd,
			PID:         pid,
			Title:       title,
			ProcessName: procName,
			ClassName:   className,
			Mode:        actualMode,
			HiddenAt:    time.Now(),
			OrigWidth:   origW,
			OrigHeight:  origH,
			Snapshot:    snap,
			IconRGBA:    iconImg,
		},
		nid:          nid,
		ownedIcon:    ownedIcon,
		origExStyle:  origExStyle,
		origRect:     origRect,
		normalRect:   normalRect,
		wasMaximized: wasZoomed != 0,
		wasIconic:    wasIconic != 0,
		tabDeleted:   tabDeleted,
		parkX:        parkX,
		parkY:        parkY,
	}

	m.mu.Lock()
	m.entries = append(m.entries, entry)
	m.ensureWatchdogLocked()
	m.saveStateLocked()
	m.mu.Unlock()

	slog.Info("window minimized to tray", "title", title, "process", procName, "mode", actualMode, "hwnd", fmt.Sprintf("0x%X", hwnd))
	m.notifyChange()
	return nil
}

// Restore restores a single minimized window by its tray icon ID and brings it to foreground.
func (m *Manager) Restore(id uint32) bool {
	var ok bool
	host.Do(func() {
		ok = m.restoreOnUI(id, true)
	})
	return ok
}

func (m *Manager) restoreOnUI(id uint32, focus bool) bool {
	m.mu.Lock()
	idx := -1
	for i, e := range m.entries {
		if e.info.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return false
	}
	e := m.entries[idx]
	m.entries = append(m.entries[:idx], m.entries[idx+1:]...)
	delete(m.lastClickAt, id)
	if len(m.entries) == 0 {
		m.stopWatchdogLocked()
	}
	m.saveStateLocked()
	m.mu.Unlock()

	deleteNotifyIconWithRetry(&e.nid)
	if e.ownedIcon && e.nid.HIcon != 0 {
		procDestroyIcon.Call(e.nid.HIcon)
	}
	if isWindowAlive(e.info.HWND) {
		m.restoreRawWindow(e.info.HWND, e.info.PID, e.info.Mode, e.origExStyle, e.origRect, e.normalRect, e.wasMaximized, e.wasIconic, e.tabDeleted)
		if focus {
			procAllowSetForegroundWin.Call(uintptr(e.info.PID))
			procSetForegroundWindow.Call(e.info.HWND)
		}
	}
	slog.Info("window restored from tray", "title", e.info.Title, "process", e.info.ProcessName)
	m.notifyChange()
	return true
}

// RestoreAll restores every currently hidden window back to the desktop.
func (m *Manager) RestoreAll() int {
	var n int
	host.Do(func() {
		m.mu.Lock()
		list := m.entries
		m.entries = nil
		m.lastClickAt = make(map[uint32]time.Time)
		m.stopWatchdogLocked()
		m.saveStateLocked()
		m.mu.Unlock()

		for _, e := range list {
			deleteNotifyIconWithRetry(&e.nid)
			if e.ownedIcon && e.nid.HIcon != 0 {
				procDestroyIcon.Call(e.nid.HIcon)
			}
			if isWindowAlive(e.info.HWND) {
				m.restoreRawWindow(e.info.HWND, e.info.PID, e.info.Mode, e.origExStyle, e.origRect, e.normalRect, e.wasMaximized, e.wasIconic, e.tabDeleted)
				n++
			}
		}
		if len(list) > 0 {
			m.notifyChange()
		}
	})
	return n
}

// CloseWindow politely asks the hidden window to close (WM_CLOSE) after removing its tray icon.
func (m *Manager) CloseWindow(id uint32) bool {
	var ok bool
	host.Do(func() {
		m.mu.Lock()
		idx := -1
		for i, e := range m.entries {
			if e.info.ID == id {
				idx = i
				break
			}
		}
		if idx < 0 {
			m.mu.Unlock()
			return
		}
		e := m.entries[idx]
		m.entries = append(m.entries[:idx], m.entries[idx+1:]...)
		delete(m.lastClickAt, id)
		if len(m.entries) == 0 {
			m.stopWatchdogLocked()
		}
		m.saveStateLocked()
		m.mu.Unlock()

		deleteNotifyIconWithRetry(&e.nid)
		if e.ownedIcon && e.nid.HIcon != 0 {
			procDestroyIcon.Call(e.nid.HIcon)
		}
		if isWindowAlive(e.info.HWND) {
			// Restore normal coordinates first in case the app displays a "Save changes?" prompt on WM_CLOSE!
			m.restoreRawWindow(e.info.HWND, e.info.PID, e.info.Mode, e.origExStyle, e.origRect, e.normalRect, e.wasMaximized, e.wasIconic, e.tabDeleted)
			procPostMessageW.Call(e.info.HWND, wmClose, 0, 0)
		}
		ok = true
		m.notifyChange()
	})
	return ok
}

// ReaddAllIcons recreates every hidden window's system tray icon after explorer.exe restarts (TaskbarCreated).
func (m *Manager) ReaddAllIcons() {
	host.Do(func() {
		m.mu.Lock()
		list := append([]*managedEntry(nil), m.entries...)
		m.mu.Unlock()
		for _, e := range list {
			if isWindowAlive(e.info.HWND) {
				addNotifyIconWithRetry(&e.nid)
			}
		}
	})
}

// RecoverFromCrash restores any windows left hidden/off-screen by a previous SnipGlyph crash
// during the current Windows uptime session.
func (m *Manager) RecoverFromCrash() int {
	if m.opts.StatePath == "" {
		return 0
	}
	raw, err := os.ReadFile(m.opts.StatePath)
	if err != nil || len(raw) == 0 {
		return 0
	}
	var st persistedState
	if err := json.Unmarshal(raw, &st); err != nil {
		_ = os.Remove(m.opts.StatePath)
		return 0
	}
	curBoot := currentBootEpochSec()
	if !IsSameBootSession(st.BootEpochSec, curBoot) {
		_ = os.Remove(m.opts.StatePath)
		return 0
	}
	restored := 0
	host.Do(func() {
		for _, rec := range st.Windows {
			hwnd := uintptr(rec.HWND)
			if hwnd == 0 || !isWindowAlive(hwnd) || windowPID(hwnd) != rec.PID {
				continue
			}
			origR := win.RECT{Left: rec.OrigLeft, Top: rec.OrigTop, Right: rec.OrigRight, Bottom: rec.OrigBottom}
			normR := win.RECT{Left: rec.NormLeft, Top: rec.NormTop, Right: rec.NormRight, Bottom: rec.NormBottom}
			if normR.Right-normR.Left <= 0 || normR.Bottom-normR.Top <= 0 {
				normR = origR
			}
			m.restoreRawWindow(hwnd, rec.PID, rec.Mode, uintptr(rec.OrigExStyle), origR, normR, rec.WasMaximized, rec.WasIconic, rec.tabWasDeleted())
			restored++
		}
	})
	_ = os.Remove(m.opts.StatePath)
	if restored > 0 {
		slog.Info("recovered hidden tray windows after unexpected exit", "count", restored)
	}
	return restored
}

// Dispose restores all hidden windows, cleans up COM/message hooks, and removes tray_windows.json.
func (m *Manager) Dispose() {
	m.mu.Lock()
	if m.disposed {
		m.mu.Unlock()
		return
	}
	m.disposed = true
	m.mu.Unlock()

	m.RestoreAll()
	host.Do(func() {
		if m.hostHWND != 0 {
			host.RegisterMsgHook(wmTrayMinCallback, nil)
			host.RegisterMsgHook(wmEndSession, nil)
			host.RegisterMsgHook(wmDisplayChange, nil)
		}
		m.releaseTaskbarList()
	})
	if m.opts.StatePath != "" {
		_ = os.Remove(m.opts.StatePath)
	}
}

func (m *Manager) restoreRawWindow(hwnd uintptr, pid uint32, mode HideMode, origExStyle uintptr, origRect, normalRect win.RECT, wasMaximized, wasIconic, tabDeleted bool) {
	if mode == ModeLiveKeep {
		procSetWindowLongPtrW.Call(hwnd, gwlExStyle, origExStyle)
		if wasMaximized {
			nw := max(200, int(normalRect.Right-normalRect.Left))
			nh := max(150, int(normalRect.Bottom-normalRect.Top))
			procSetWindowPos.Call(hwnd, 0, uintptr(normalRect.Left), uintptr(normalRect.Top), uintptr(nw), uintptr(nh), swpNoZOrder|swpFrameChanged)
			procShowWindow.Call(hwnd, swShowMaximized)
		} else {
			ow := max(100, int(origRect.Right-origRect.Left))
			oh := max(80, int(origRect.Bottom-origRect.Top))
			procSetWindowPos.Call(hwnd, 0, uintptr(origRect.Left), uintptr(origRect.Top), uintptr(ow), uintptr(oh), swpNoZOrder|swpFrameChanged)
			procShowWindow.Call(hwnd, swShow)
		}
		m.taskbarAddTab(hwnd)
		return
	}
	switch {
	case wasIconic:
		procShowWindow.Call(hwnd, swRestore)
	case wasMaximized:
		// A live→classic conversion un-maximized the window while parking it.
		procShowWindow.Call(hwnd, swShowMaximized)
	default:
		procShowWindow.Call(hwnd, swShow)
	}
	if tabDeleted {
		// Entry was converted from live mode (or a live attempt failed after DeleteTab):
		// SW_SHOW alone leaves the taskbar button missing on Windows 11.
		m.taskbarAddTab(hwnd)
	}
}

func (m *Manager) onTrayMsg(_, _, lp uintptr) uintptr {
	ev := uint32(lp & 0xFFFF)
	uid := uint32((lp >> 16) & 0xFFFF)
	if uid == 0 {
		return 0
	}
	now := time.Now()
	switch ev {
	case wmLButtonUp, ninKeySelect:
		m.mu.Lock()
		if prev, ok := m.lastClickAt[uid]; ok && now.Sub(prev) < 120*time.Millisecond {
			m.mu.Unlock()
			return 0
		}
		m.lastClickAt[uid] = now
		m.mu.Unlock()
		widget.DismissActiveMenuAnimated()
		m.restoreOnUI(uid, true)
	case wmRButtonUp, wmContextMenu:
		m.mu.Lock()
		if prev, ok := m.lastClickAt[uid]; ok && now.Sub(prev) < 120*time.Millisecond {
			m.mu.Unlock()
			return 0
		}
		m.lastClickAt[uid] = now
		var found *managedEntry
		total := len(m.entries)
		for _, e := range m.entries {
			if e.info.ID == uid {
				found = e
				break
			}
		}
		m.mu.Unlock()
		if found == nil {
			return 0
		}
		info := found.info
		items := []widget.MenuItem{
			{Text: "还原此窗口", Icon: icons.Restore, Primary: true, OnClick: func() { m.Restore(info.ID) }},
		}
		if m.opts.OnOpenPage != nil {
			items = append(items, widget.MenuItem{
				Text: "在工作区预览", Icon: icons.Eye, OnClick: func() { m.opts.OnOpenPage(info.ID) },
			})
		}
		if info.Mode == ModeLiveKeep && m.opts.OnPinLive != nil {
			items = append(items, widget.MenuItem{
				Text: "实时画中画监控", Icon: icons.WindowPin, OnClick: func() { m.opts.OnPinLive(info.HWND, info.Title) },
			})
		}
		items = append(items,
			widget.MenuItem{Separator: true},
			widget.MenuItem{Text: fmt.Sprintf("还原全部窗口 (%d)", total), Icon: icons.Refresh, OnClick: func() { m.RestoreAll() }},
			widget.MenuItem{Text: "关闭此窗口", Icon: icons.Close, Danger: true, OnClick: func() { m.CloseWindow(info.ID) }},
		)
		_ = widget.ShowPopupMenu(host.CursorPos(), items, nil)
	}
	return 0
}

func (m *Manager) ensureWatchdogLocked() {
	if m.watchdogStop != nil {
		return
	}
	stopCh := make(chan struct{})
	m.watchdogStop = stopCh
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				host.Post(m.pollManagedWindows)
			}
		}
	}()
}

func (m *Manager) stopWatchdogLocked() {
	if m.watchdogStop != nil {
		close(m.watchdogStop)
		m.watchdogStop = nil
	}
}

func (m *Manager) pollManagedWindows() {
	m.mu.Lock()
	if m.disposed || len(m.entries) == 0 {
		m.mu.Unlock()
		return
	}
	vLeft, vTop, vWidth, vHeight := virtualScreenBounds()
	var kept []*managedEntry
	var removed []*managedEntry
	changed := false

	for _, e := range m.entries {
		hwnd := e.info.HWND
		if !isWindowAlive(hwnd) {
			removed = append(removed, e)
			changed = true
			continue
		}
		if e.info.Mode == ModeClassicSWHide && isWindowVisible(hwnd) {
			// Window made itself visible again (lock screen / app relaunch).
			if e.tabDeleted {
				m.taskbarAddTab(hwnd)
			}
			removed = append(removed, e)
			changed = true
			continue
		}
		if e.info.Mode == ModeLiveKeep {
			var curR win.RECT
			procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&curR)))
			if RectOverlapsVirtualScreen(int(curR.Left), int(curR.Top), int(curR.Right), int(curR.Bottom), vLeft, vTop, vWidth, vHeight) {
				// Target window moved itself back onto a visible monitor! Restore its taskbar presence cleanly.
				procSetWindowLongPtrW.Call(hwnd, gwlExStyle, e.origExStyle)
				m.taskbarAddTab(hwnd)
				removed = append(removed, e)
				changed = true
				continue
			}
		}
		// Refresh live title if changed (e.g. build progress or media track title).
		if newTitle := windowTitle(hwnd); newTitle != "" && newTitle != e.info.Title {
			e.info.Title = newTitle
			copyUTF16(e.nid.SzTip[:], formatTrayTooltip(newTitle, e.info.ProcessName))
			procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&e.nid)))
			changed = true
		}
		kept = append(kept, e)
	}

	m.entries = kept
	if len(m.entries) == 0 {
		m.stopWatchdogLocked()
	}
	if len(removed) > 0 {
		m.saveStateLocked()
	}
	m.mu.Unlock()

	for _, e := range removed {
		deleteNotifyIconWithRetry(&e.nid)
		if e.ownedIcon && e.nid.HIcon != 0 {
			procDestroyIcon.Call(e.nid.HIcon)
		}
	}
	if changed {
		m.notifyChange()
	}
}

func (m *Manager) recheckParkedAfterDisplayChange() {
	m.mu.Lock()
	list := append([]*managedEntry(nil), m.entries...)
	m.mu.Unlock()
	if len(list) == 0 {
		return
	}
	vLeft, vTop, vWidth, vHeight := virtualScreenBounds()
	for _, e := range list {
		if e.info.Mode != ModeLiveKeep || !isWindowAlive(e.info.HWND) {
			continue
		}
		var curR win.RECT
		procGetWindowRect.Call(e.info.HWND, uintptr(unsafe.Pointer(&curR)))
		if RectOverlapsVirtualScreen(int(curR.Left), int(curR.Top), int(curR.Right), int(curR.Bottom), vLeft, vTop, vWidth, vHeight) {
			w := max(100, int(curR.Right-curR.Left))
			h := max(80, int(curR.Bottom-curR.Top))
			px, py := ComputeParkPosition(vLeft, vTop, vWidth, vHeight, w, h)
			procSetWindowPos.Call(e.info.HWND, hwndBottom, uintptr(int32(px)), uintptr(int32(py)), 0, 0, swpNoSize|swpNoActivate)
			e.parkX, e.parkY = int32(px), int32(py)
		}
	}
}

func (m *Manager) saveStateLocked() {
	if m.opts.StatePath == "" {
		return
	}
	if len(m.entries) == 0 {
		_ = os.Remove(m.opts.StatePath)
		return
	}
	st := persistedState{
		BootEpochSec: currentBootEpochSec(),
		Windows:      make([]persistedWindow, 0, len(m.entries)),
	}
	for _, e := range m.entries {
		st.Windows = append(st.Windows, persistedWindow{
			HWND:         uint64(e.info.HWND),
			PID:          e.info.PID,
			Title:        e.info.Title,
			ProcessName:  e.info.ProcessName,
			Mode:         e.info.Mode,
			OrigExStyle:  uint64(e.origExStyle),
			OrigLeft:     e.origRect.Left,
			OrigTop:      e.origRect.Top,
			OrigRight:    e.origRect.Right,
			OrigBottom:   e.origRect.Bottom,
			NormLeft:     e.normalRect.Left,
			NormTop:      e.normalRect.Top,
			NormRight:    e.normalRect.Right,
			NormBottom:   e.normalRect.Bottom,
			WasMaximized: e.wasMaximized,
			WasIconic:    e.wasIconic,
			TabDeleted:   e.tabDeleted,
		})
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(m.opts.StatePath), 0o755)
	tmp := m.opts.StatePath + ".tmp"
	if os.WriteFile(tmp, data, 0o644) == nil {
		_ = os.Rename(tmp, m.opts.StatePath)
	}
}

func (m *Manager) notifyChange() {
	m.mu.Lock()
	disposed := m.disposed
	cb := m.opts.OnChange
	m.mu.Unlock()
	if !disposed && cb != nil {
		host.Post(cb)
	}
}

// ---------- ITaskbarList COM Helpers (UI Thread) ----------

func (m *Manager) ensureTaskbarList() *taskbarListCOM {
	if m.taskbarObj != nil {
		return m.taskbarObj
	}
	procCoInitializeEx.Call(0, coinitApartmentThreaded)
	var obj *taskbarListCOM
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidTaskbarList)),
		0,
		clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidTaskbarList)),
		uintptr(unsafe.Pointer(&obj)),
	)
	if int32(hr) < 0 || obj == nil || obj.vtbl == nil {
		return nil
	}
	hrInit, _, _ := syscall.SyscallN(obj.vtbl[3], uintptr(unsafe.Pointer(obj))) // ITaskbarList::HrInit
	if int32(hrInit) < 0 {
		syscall.SyscallN(obj.vtbl[2], uintptr(unsafe.Pointer(obj))) // Release
		return nil
	}
	m.taskbarObj = obj
	return obj
}

func (m *Manager) taskbarDeleteTab(hwnd uintptr) {
	obj := m.ensureTaskbarList()
	if obj == nil || obj.vtbl == nil {
		return
	}
	syscall.SyscallN(obj.vtbl[5], uintptr(unsafe.Pointer(obj)), hwnd) // ITaskbarList::DeleteTab
}

func (m *Manager) taskbarAddTab(hwnd uintptr) {
	obj := m.ensureTaskbarList()
	if obj == nil || obj.vtbl == nil {
		return
	}
	syscall.SyscallN(obj.vtbl[4], uintptr(unsafe.Pointer(obj)), hwnd) // ITaskbarList::AddTab
}

func (m *Manager) releaseTaskbarList() {
	if m.taskbarObj != nil && m.taskbarObj.vtbl != nil {
		syscall.SyscallN(m.taskbarObj.vtbl[2], uintptr(unsafe.Pointer(m.taskbarObj))) // Release
		m.taskbarObj = nil
	}
}

// ---------- Live DWM Thumbnail Preview (Zero-Copy GPU) ----------

// LivePreview embeds a zero-copy GPU DWM thumbnail of a managed hidden window inside a host destination HWND.
type LivePreview struct {
	dstHWND uintptr
	srcHWND uintptr
	thumb   uintptr
	visible bool
}

// Update binds (or rebinds) the live DWM thumbnail for srcHWND inside dstHWND at the given physical pixel rectangle.
func (lp *LivePreview) Update(dstHWND, srcHWND uintptr, left, top, right, bottom int32, visible bool) bool {
	if dstHWND == 0 || srcHWND == 0 || !isWindowAlive(srcHWND) || right <= left || bottom <= top {
		lp.Hide()
		return false
	}
	if lp.thumb == 0 || lp.dstHWND != dstHWND || lp.srcHWND != srcHWND {
		lp.Close()
		var th uintptr
		hr, _, _ := procDwmRegisterThumbnail.Call(dstHWND, srcHWND, uintptr(unsafe.Pointer(&th)))
		if int32(hr) < 0 || th == 0 {
			return false
		}
		lp.dstHWND = dstHWND
		lp.srcHWND = srcHWND
		lp.thumb = th
	}
	vis := int32(0)
	if visible {
		vis = 1
	}
	props := dwmThumbnailProperties{
		dwFlags:       dwmTnpRectDestination | dwmTnpOpacity | dwmTnpVisible,
		rcDestination: win.RECT{Left: left, Top: top, Right: right, Bottom: bottom},
		opacity:       255,
		fVisible:      vis,
	}
	hr, _, _ := procDwmUpdateThumbProps.Call(lp.thumb, uintptr(unsafe.Pointer(&props)))
	lp.visible = visible && int32(hr) >= 0
	return lp.visible
}

// SourceSize queries the live thumbnail's source pixel dimensions from DWM.
func (lp *LivePreview) SourceSize() (int, int, bool) {
	if lp.thumb == 0 {
		return 0, 0, false
	}
	var sz winSize
	hr, _, _ := procDwmQueryThumbSrcSize.Call(lp.thumb, uintptr(unsafe.Pointer(&sz)))
	if int32(hr) < 0 || sz.CX <= 0 || sz.CY <= 0 {
		return 0, 0, false
	}
	return int(sz.CX), int(sz.CY), true
}

// Hide temporarily hides the DWM thumbnail without unregistering unless needed.
func (lp *LivePreview) Hide() {
	if lp.thumb == 0 || !lp.visible {
		return
	}
	props := dwmThumbnailProperties{
		dwFlags:  dwmTnpVisible,
		fVisible: 0,
	}
	procDwmUpdateThumbProps.Call(lp.thumb, uintptr(unsafe.Pointer(&props)))
	lp.visible = false
}

// Close unregisters the DWM thumbnail handle cleanly.
func (lp *LivePreview) Close() {
	if lp.thumb != 0 {
		procDwmUnregisterThumbnail.Call(lp.thumb)
		lp.thumb = 0
	}
	lp.dstHWND = 0
	lp.srcHWND = 0
	lp.visible = false
}

// ---------- Win32 Utility Functions ----------

func isWindowAlive(hwnd uintptr) bool {
	r, _, _ := procIsWindow.Call(hwnd)
	return r != 0
}

func isWindowVisible(hwnd uintptr) bool {
	r, _, _ := procIsWindowVisible.Call(hwnd)
	return r != 0
}

func windowPID(hwnd uintptr) uint32 {
	var pid uint32
	procGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	return pid
}

func windowTitle(hwnd uintptr) string {
	var buf [256]uint16
	n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

func windowClassName(hwnd uintptr) string {
	var buf [128]uint16
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

func processExePath(pid uint32) string {
	if pid == 0 {
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

func processBaseName(pid uint32) string {
	p := processExePath(pid)
	if p == "" {
		return ""
	}
	return filepath.Base(p)
}

func virtualScreenBounds() (left, top, width, height int) {
	l, _, _ := procGetSystemMetrics.Call(smXVirtualScreen)
	t, _, _ := procGetSystemMetrics.Call(smYVirtualScreen)
	w, _, _ := procGetSystemMetrics.Call(smCXVirtualScreen)
	h, _, _ := procGetSystemMetrics.Call(smCYVirtualScreen)
	return int(int32(l)), int(int32(t)), max(1, int(int32(w))), max(1, int(int32(h)))
}

func currentBootEpochSec() int64 {
	upMs, _, _ := procGetTickCount64.Call()
	return time.Now().Unix() - int64(upMs/1000)
}

func sendGetIconTimeout(hwnd, kind uintptr) uintptr {
	var res uintptr
	ok, _, _ := procSendMessageTimeoutW.Call(hwnd, wmGetIcon, kind, 0, smtoAbortIfHung, 150, uintptr(unsafe.Pointer(&res)))
	if ok == 0 {
		return 0
	}
	return res
}

func extractWindowIcon(hwnd uintptr, pid uint32, className string) (hicon uintptr, owned bool) {
	// 1. UWP ApplicationFrameWindow inner CoreWindow lookup
	if isUWPFrameClass(className) {
		cls, _ := windows.UTF16PtrFromString("Windows.UI.Core.CoreWindow")
		if coreWin, _, _ := procFindWindowExW.Call(hwnd, 0, uintptr(unsafe.Pointer(cls)), 0); coreWin != 0 {
			for _, k := range []uintptr{iconSmall2, iconSmall, iconBig} {
				if ic := sendGetIconTimeout(coreWin, k); ic != 0 {
					return ic, false
				}
			}
			if corePID := windowPID(coreWin); corePID != 0 {
				pid = corePID
			}
		}
	}
	// 2. Non-blocking WM_GETICON chain
	for _, k := range []uintptr{iconSmall2, iconSmall, iconBig} {
		if ic := sendGetIconTimeout(hwnd, k); ic != 0 {
			return ic, false
		}
	}
	// 3. Window class icon
	if ic, _, _ := procGetClassLongPtrW.Call(hwnd, gclpHIconSm); ic != 0 {
		return ic, false
	}
	if ic, _, _ := procGetClassLongPtrW.Call(hwnd, gclpHIcon); ic != 0 {
		return ic, false
	}
	// 4. Process executable shell icon (Chromium/Electron/Console/BAT fallback)
	if exe := processExePath(pid); exe != "" {
		if p16, err := windows.UTF16PtrFromString(exe); err == nil {
			var sfi shFileInfoW
			r, _, _ := procSHGetFileInfoW.Call(uintptr(unsafe.Pointer(p16)), 0, uintptr(unsafe.Pointer(&sfi)), unsafe.Sizeof(sfi), shgfiIcon|shgfiSmallIcon)
			if r != 0 && sfi.HIcon != 0 {
				return sfi.HIcon, true
			}
		}
	}
	// 5. Fallback generic application icon
	ic, _, _ := procLoadIconW.Call(0, idiApplication)
	return ic, false
}

func hiconToNRGBA(hicon uintptr) *image.NRGBA {
	if hicon == 0 {
		return nil
	}
	var ii iconInfo
	ok, _, _ := procGetIconInfo.Call(hicon, uintptr(unsafe.Pointer(&ii)))
	if ok == 0 {
		return nil
	}
	if ii.HbmColor != 0 {
		defer procDeleteObject.Call(ii.HbmColor)
	}
	if ii.HbmMask != 0 {
		defer procDeleteObject.Call(ii.HbmMask)
	}
	if ii.HbmColor == 0 {
		return nil
	}
	var bm gdiBitmap
	if n, _, _ := procGetObjectW.Call(ii.HbmColor, unsafe.Sizeof(bm), uintptr(unsafe.Pointer(&bm))); n == 0 {
		return nil
	}
	w, h := int(bm.BmWidth), int(bm.BmHeight)
	if w <= 0 || h <= 0 || w > 256 || h > 256 {
		return nil
	}
	dc := win.GetDC(0)
	if dc == 0 {
		return nil
	}
	defer win.ReleaseDC(0, dc)

	bih := win.BITMAPINFOHEADER{
		BiSize:        uint32(unsafe.Sizeof(win.BITMAPINFOHEADER{})),
		BiWidth:       int32(w),
		BiHeight:      -int32(h),
		BiPlanes:      1,
		BiBitCount:    32,
		BiCompression: win.BI_RGB,
	}
	buf := make([]byte, w*h*4)
	r, _, _ := procGetDIBits.Call(uintptr(dc), ii.HbmColor, 0, uintptr(h), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&bih)), win.DIB_RGB_COLORS)
	if r == 0 {
		return nil
	}
	hasAlpha := false
	for i := 3; i < len(buf); i += 4 {
		if buf[i] != 0 {
			hasAlpha = true
			break
		}
	}
	var maskBuf []byte
	if !hasAlpha && ii.HbmMask != 0 {
		maskBuf = make([]byte, w*h*4)
		mBih := bih
		procGetDIBits.Call(uintptr(dc), ii.HbmMask, 0, uintptr(h), uintptr(unsafe.Pointer(&maskBuf[0])), uintptr(unsafe.Pointer(&mBih)), win.DIB_RGB_COLORS)
	}
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(buf); i += 4 {
		b, g, rr, a := buf[i], buf[i+1], buf[i+2], buf[i+3]
		if !hasAlpha {
			if len(maskBuf) == len(buf) && maskBuf[i] != 0 {
				a = 0
			} else {
				a = 255
			}
		}
		out.Pix[i] = rr
		out.Pix[i+1] = g
		out.Pix[i+2] = b
		out.Pix[i+3] = a
	}
	return out
}

func capturePreHideSnapshot(hwnd uintptr) *image.NRGBA {
	var wr win.RECT
	procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr)))
	ww, wh := int(wr.Right-wr.Left), int(wr.Bottom-wr.Top)
	if ww <= 4 || wh <= 4 || ww > 8192 || wh > 8192 {
		return nil
	}

	var src *image.NRGBA
	if screenDC := win.GetDC(0); screenDC != 0 {
		defer win.ReleaseDC(0, screenDC)
		if memDC := win.CreateCompatibleDC(screenDC); memDC != 0 {
			defer win.DeleteDC(memDC)
			bih := win.BITMAPINFOHEADER{
				BiSize:        uint32(unsafe.Sizeof(win.BITMAPINFOHEADER{})),
				BiWidth:       int32(ww),
				BiHeight:      -int32(wh),
				BiPlanes:      1,
				BiBitCount:    32,
				BiCompression: win.BI_RGB,
			}
			var bits unsafe.Pointer
			if bmp := win.CreateDIBSection(memDC, &bih, win.DIB_RGB_COLORS, &bits, 0, 0); bmp != 0 && bits != nil {
				defer win.DeleteObject(win.HGDIOBJ(bmp))
				old := win.SelectObject(memDC, win.HGDIOBJ(bmp))
				pwOK, _, _ := procPrintWindow.Call(hwnd, uintptr(memDC), pwRenderFullContent)
				win.SelectObject(memDC, old)
				if pwOK != 0 {
					raw := unsafe.Slice((*byte)(bits), ww*wh*4)
					nonZero := false
					for i := 0; i < len(raw); i += 16 {
						if (raw[i] | raw[i+1] | raw[i+2]) != 0 {
							nonZero = true
							break
						}
					}
					if nonZero {
						img := image.NewNRGBA(image.Rect(0, 0, ww, wh))
						for i := 0; i < len(raw); i += 4 {
							img.Pix[i] = raw[i+2]
							img.Pix[i+1] = raw[i+1]
							img.Pix[i+2] = raw[i]
							img.Pix[i+3] = 255
						}
						src = img
					}
				}
			}
		}
	}

	if src == nil {
		var ext win.RECT
		if win.DwmGetWindowAttribute(win.HWND(hwnd), win.DWMWA_EXTENDED_FRAME_BOUNDS, unsafe.Pointer(&ext), uint32(unsafe.Sizeof(ext))) != 0 {
			ext = wr
		}
		cr := capture.Rect{Left: int(ext.Left), Top: int(ext.Top), Right: int(ext.Right), Bottom: int(ext.Bottom)}
		if cr.Dx() > 4 && cr.Dy() > 4 {
			if grabbed, _, err := capture.DirectGrab(cr, false); err == nil && grabbed != nil {
				src = grabbed
			}
		}
	}
	if src == nil {
		return nil
	}
	sb := src.Bounds()
	const maxDim = 960.0
	sc := min(maxDim/float64(max(sb.Dx(), 1)), maxDim/float64(max(sb.Dy(), 1)), 1.0)
	if sc >= 0.99 {
		return src
	}
	dw, dh := max(1, int(float64(sb.Dx())*sc)), max(1, int(float64(sb.Dy())*sc))
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	draw.BiLinear.Scale(dst, dst.Rect, src, sb, draw.Src, nil)
	return dst
}

func addNotifyIconWithRetry(nid *notifyIconDataW) bool {
	for attempt := range 4 {
		r, _, _ := procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(nid)))
		if r != 0 {
			nid.UVersion = notifyIconVersion4
			procShellNotifyIconW.Call(nimSetVersion, uintptr(unsafe.Pointer(nid)))
			return true
		}
		if attempt < 3 {
			time.Sleep(100 * time.Millisecond)
		}
	}
	return false
}

func deleteNotifyIconWithRetry(nid *notifyIconDataW) {
	for attempt := range 4 {
		r, _, _ := procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(nid)))
		if r != 0 {
			return
		}
		if attempt < 3 {
			time.Sleep(80 * time.Millisecond)
		}
	}
}

func copyUTF16(dst []uint16, s string) {
	if len(dst) == 0 {
		return
	}
	u, _ := windows.UTF16FromString(s)
	n := min(len(u), len(dst))
	copy(dst[:n], u[:n])
	dst[len(dst)-1] = 0
}
