// Package traymin minimizes arbitrary Windows desktop windows to the system tray
// (Traymond-style) with optional off-screen live-keep DWM thumbnail preview,
// single-click restoration, Explorer TaskbarCreated recovery, and crash persistence.
package traymin

import (
	"SnipGlyph/internal/i18n"
	"errors"
	"image"
	"strings"
	"time"
)

// MaxHiddenWindows bounds how many windows can be minimized to tray simultaneously.
const MaxHiddenWindows = 64

var (
	ErrNoForegroundWindow  = errors.New("当前没有可收纳的活动窗口")
	ErrOwnProcessWindow    = errors.New("无法收纳 SnipGlyph 自身窗口")
	ErrUnsupportedWindow   = errors.New("无法收纳桌面或系统任务栏窗口")
	ErrElevatedOrProtected = errors.New("无法收纳管理员权限或受保护窗口")
	ErrTooManyWindows      = errors.New("已收纳窗口数量已达上限")
)

// HideMode describes how a window is currently hidden in the background.
type HideMode uint8

const (
	// ModeClassicSWHide hides via ShowWindow(SW_HIDE) (power-saving / UWP fallback; shows pre-hide snapshot).
	ModeClassicSWHide HideMode = iota
	// ModeLiveKeep parks the window off-screen with WS_EX_TOOLWINDOW + ITaskbarList::DeleteTab
	// while keeping WS_VISIBLE=1 so DwmRegisterThumbnail streams live GPU frames into preview windows.
	ModeLiveKeep
)

func (m HideMode) Label() string {
	if m == ModeLiveKeep {
		return i18n.Tr("实时预览保活")
	}
	return i18n.Tr("经典隐藏")
}

// WindowInfo is an immutable snapshot of one currently minimized-to-tray window for UI display.
type WindowInfo struct {
	ID          uint32
	HWND        uintptr
	PID         uint32
	Title       string
	ProcessName string
	ClassName   string
	Mode        HideMode
	HiddenAt    time.Time
	OrigWidth   int
	OrigHeight  int
	Snapshot    *image.NRGBA
	IconRGBA    *image.NRGBA
}

type persistedState struct {
	BootEpochSec int64             `json:"boot_epoch_sec"`
	Windows      []persistedWindow `json:"windows"`
}

type persistedWindow struct {
	HWND         uint64   `json:"hwnd"`
	PID          uint32   `json:"pid"`
	Title        string   `json:"title"`
	ProcessName  string   `json:"process_name"`
	Mode         HideMode `json:"mode"`
	OrigExStyle  uint64   `json:"orig_ex_style"`
	OrigLeft     int32    `json:"orig_left"`
	OrigTop      int32    `json:"orig_top"`
	OrigRight    int32    `json:"orig_right"`
	OrigBottom   int32    `json:"orig_bottom"`
	NormLeft     int32    `json:"norm_left"`
	NormTop      int32    `json:"norm_top"`
	NormRight    int32    `json:"norm_right"`
	NormBottom   int32    `json:"norm_bottom"`
	WasMaximized bool     `json:"was_maximized"`
	WasIconic    bool     `json:"was_iconic"`
	TabDeleted   bool     `json:"tab_deleted,omitempty"`
}

// tabWasDeleted reports whether crash recovery must call ITaskbarList::AddTab.
// State files written before TabDeleted existed only deleted tabs for live-mode entries.
func (p persistedWindow) tabWasDeleted() bool {
	return p.TabDeleted || p.Mode == ModeLiveKeep
}

var protectedShellClasses = map[string]bool{
	"progman":                                true,
	"workerw":                                true,
	"shell_traywnd":                          true,
	"shell_secondarytraywnd":                 true,
	"notifyiconoverflowwindow":               true,
	"dv2controlhost":                         true,
	"tasklistthumbnailwnd":                   true,
	"multitaskingviewframe":                  true,
	"xamlexplorerhostislandwindow":           true,
	"windows.ui.input.inputsite.windowclass": true,
}

var protectedShellProcesses = map[string]bool{
	"startmenuexperiencehost.exe": true,
	"shellexperiencehost.exe":     true,
	"searchhost.exe":              true,
	"searchapp.exe":               true,
	"lockapp.exe":                 true,
}

// IsProtectedShellWindow reports whether a window belongs to the Windows desktop/taskbar/shell
// and must never be hidden. Regular Explorer folder windows (CabinetWClass) return false.
func IsProtectedShellWindow(className, procName string) bool {
	lc := strings.ToLower(strings.TrimSpace(className))
	if protectedShellClasses[lc] {
		return true
	}
	lp := strings.ToLower(strings.TrimSpace(procName))
	if lc == "windows.ui.core.corewindow" && protectedShellProcesses[lp] {
		return true
	}
	return false
}

func isUWPFrameClass(className string) bool {
	return strings.EqualFold(strings.TrimSpace(className), "ApplicationFrameWindow")
}

// ComputeParkPosition returns safe off-screen coordinates well outside the entire virtual desktop
// while staying strictly outside Win32's magic iconic range (<= -30000).
func ComputeParkPosition(vLeft, vTop, vWidth, vHeight, winW, winH int) (parkX, parkY int) {
	_ = vHeight
	_ = winW
	_ = winH
	return vLeft + max(1, vWidth) + 2400, vTop
}

// RectOverlapsVirtualScreen reports whether a window rectangle intersects any visible virtual desktop area.
func RectOverlapsVirtualScreen(left, top, right, bottom, vLeft, vTop, vWidth, vHeight int) bool {
	vRight := vLeft + max(1, vWidth)
	vBottom := vTop + max(1, vHeight)
	return left < vRight && right > vLeft && top < vBottom && bottom > vTop
}

// IsSameBootSession checks whether a persisted boot timestamp matches the current Windows uptime session.
func IsSameBootSession(savedBootSec, curBootSec int64) bool {
	if savedBootSec <= 0 || curBootSec <= 0 {
		return false
	}
	diff := curBootSec - savedBootSec
	if diff < 0 {
		diff = -diff
	}
	return diff <= 30
}

func formatTrayTooltip(title, procName string) string {
	s := strings.TrimSpace(title)
	if s == "" {
		s = procName
	}
	if procName != "" && !strings.Contains(strings.ToLower(s), strings.ToLower(strings.TrimSuffix(procName, ".exe"))) {
		s = s + " (" + procName + ")"
	}
	s += i18n.Tr(" · 单击还原")
	runes := []rune(s)
	if len(runes) > 120 {
		s = string(runes[:119]) + "…"
	}
	return s
}
