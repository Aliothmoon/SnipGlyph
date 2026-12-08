//go:build windows

package ui

import (
	"fmt"
	"log/slog"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/winapi"
)

var (
	procRegisterWindowMessage = winapi.User32.NewProc("RegisterWindowMessageW")
)

const (
	wmTrayCallback = 0x8000 + 42

	nimAdd        = 0x00000000
	nimModify     = 0x00000001
	nimDelete     = 0x00000002
	nimSetVersion = 0x00000004

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004
	nifInfo    = 0x00000010

	niifInfo    = 0x00000001
	niifWarning = 0x00000002

	notifyIconVersion4 = 4

	wmLButtonDown = 0x0201
	wmLButtonUp   = 0x0202
	wmRButtonDown = 0x0204
	wmRButtonUp   = 0x0205
	wmContextMenu = 0x007B
	ninSelect     = 0x0400
	ninKeySelect  = 0x0401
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
	GuidItem         windows.GUID
	HBalloonIcon     uintptr
}

// MenuItem is one tray context-menu entry. A zero Text makes a separator.
type MenuItem struct {
	Text     string
	Shortcut string
	Primary  bool
	Disabled bool
	Submenu  []MenuItem
	OnClick  func()
}

type pendingBalloon struct {
	title string
	msg   string
	flags uint32
}

// Tray is the pure-Go notification-area icon backed by Shell_NotifyIconW and
// a Fluent GPU Acrylic/Mica popup menu. Automatically recovers on Explorer restart
// and retries during early Windows sign-in when the taskbar isn't ready yet.
type Tray struct {
	mu                 sync.Mutex
	hwnd               uintptr
	icon               uintptr
	tooltip            string
	items              []MenuItem
	onPrimary          func()
	onTaskbarCreated   func()
	lastPrimaryEv      uint32
	lastPrimaryAt      time.Time
	lastMenuEv         uint32
	lastMenuAt         time.Time
	suppressNextMenuUp bool
	taskbarMsg         uint32
	iconAdded          bool
	retryStop          chan struct{}
	pendingBalloon     *pendingBalloon
	disposed           bool
}

// SetPrimaryAction sets the callback for left-clicking the tray icon (opening
// the unified main window). Right-click always opens the Fluent GPU tray menu.
func (t *Tray) SetPrimaryAction(fn func()) {
	t.mu.Lock()
	t.onPrimary = fn
	t.mu.Unlock()
}

// SetOnTaskbarCreated registers a callback fired right after Explorer restarts
// and SnipGlyph re-adds its own tray icon (used by traymin to re-add window icons).
func (t *Tray) SetOnTaskbarCreated(fn func()) {
	t.mu.Lock()
	t.onTaskbarCreated = fn
	t.mu.Unlock()
}

// NewTray creates and displays the system tray icon. Must be called on the UI thread after ui.Init().
// During early Windows sign-in or Explorer restarts, the notification area may not yet be ready;
// in that case NewTray keeps SnipGlyph running and retries in the background and on TaskbarCreated.
func NewTray(tooltip string, items []MenuItem) (*Tray, error) {
	hwnd := host.MsgHWND()
	if hwnd == 0 {
		return nil, fmt.Errorf("ui.Init must be called before NewTray")
	}
	t := &Tray{
		hwnd:    hwnd,
		icon:    host.AppIcon(),
		tooltip: tooltip,
		items:   items,
	}

	// Register tray callback and TaskbarCreated hooks BEFORE the first NIM_ADD so
	// an early-boot taskbar creation broadcast can never be missed.
	host.RegisterMsgHook(wmTrayCallback, t.onTrayMsg)

	// Recover tray icon automatically if explorer.exe restarts (like Argus's shell/tray.rs).
	tbName, _ := windows.UTF16PtrFromString("TaskbarCreated")
	if r1, _, _ := procRegisterWindowMessage.Call(uintptr(unsafe.Pointer(tbName))); r1 != 0 {
		t.taskbarMsg = uint32(r1)
		host.RegisterMsgHook(t.taskbarMsg, func(_, _, _ uintptr) uintptr {
			t.mu.Lock()
			if t.disposed {
				t.mu.Unlock()
				return 0
			}
			t.iconAdded = false
			t.mu.Unlock()

			if err := t.addIcon(1, 0); err != nil {
				slog.Warn("restore tray icon after explorer restart; retrying in background", "err", err)
				t.ensureRetryLoop()
				return 0
			}
			t.onIconAdded(true)
			return 0
		})
	}

	if err := t.addIcon(2, 100*time.Millisecond); err != nil {
		slog.Warn("initial tray icon add failed; will retry until taskbar is ready", "err", err)
		t.ensureRetryLoop()
		return t, nil
	}
	t.onIconAdded(false)
	return t, nil
}

func (t *Tray) addIcon(attempts int, delay time.Duration) error {
	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.HWnd = t.hwnd
	nid.UID = 1
	nid.UFlags = nifMessage | nifIcon | nifTip
	nid.UCallbackMessage = wmTrayCallback
	nid.HIcon = t.icon
	copyUTF16(nid.SzTip[:], t.tooltip)

	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	added := false
	for attempt := range attempts {
		r1, _, err := winapi.Shell_NotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
		if r1 != 0 {
			added = true
			break
		}
		lastErr = err
		if attempt < attempts-1 && delay > 0 {
			time.Sleep(delay)
		}
	}
	if !added {
		return fmt.Errorf("Shell_NotifyIconW(NIM_ADD): %w", lastErr)
	}
	nid.UVersion = notifyIconVersion4
	winapi.Shell_NotifyIconW.
		Call(nimSetVersion, uintptr(unsafe.Pointer(&nid)))
	return nil
}

// onIconAdded updates state after NIM_ADD succeeds (must run on the UI thread).
func (t *Tray) onIconAdded(notifyTaskbarCreated bool) {
	t.mu.Lock()
	if t.disposed {
		t.mu.Unlock()
		return
	}
	t.iconAdded = true
	t.stopRetryLocked()
	pending := t.pendingBalloon
	t.pendingBalloon = nil
	cb := t.onTaskbarCreated
	t.mu.Unlock()

	if pending != nil {
		t.showBalloonNow(pending.title, pending.msg, pending.flags)
	}
	if notifyTaskbarCreated && cb != nil {
		cb()
	}
}

func (t *Tray) stopRetryLocked() {
	if t.retryStop != nil {
		close(t.retryStop)
		t.retryStop = nil
	}
}

// ensureRetryLoop starts a bounded background retry ticker when the taskbar
// notification area isn't ready yet (for example during early Windows sign-in).
func (t *Tray) ensureRetryLoop() {
	t.mu.Lock()
	if t.disposed || t.iconAdded || t.retryStop != nil {
		t.mu.Unlock()
		return
	}
	stop := make(chan struct{})
	t.retryStop = stop
	t.mu.Unlock()

	go func() {
		ticker := time.NewTicker(1500 * time.Millisecond)
		defer ticker.Stop()
		for attempt := range 80 {
			select {
			case <-stop:
				return
			case <-ticker.C:
				Post(func() {
					t.mu.Lock()
					if t.disposed || t.iconAdded {
						t.mu.Unlock()
						return
					}
					t.mu.Unlock()

					if err := t.addIcon(1, 0); err == nil {
						slog.Info("tray icon added on background retry", "attempt", attempt+1)
						t.onIconAdded(true)
					}
				})
			}
		}
		t.mu.Lock()
		if t.retryStop == stop {
			t.retryStop = nil
		}
		t.mu.Unlock()
	}()
}

func (t *Tray) onTrayMsg(_, _, lp uintptr) uintptr {
	ev := uint32(lp & 0xFFFF)
	now := time.Now()
	switch ev {
	case wmLButtonUp, ninKeySelect:
		// Trigger ONLY on WM_LBUTTONUP (mouse click) or NIN_KEYSELECT (keyboard Space/Enter),
		// ignoring twin NIN_SELECT so slow synchronous SW_RESTORE from minimized (>80ms)
		// can never double-fire toggleWorkspace and hide the newly restored window!
		if now.Sub(t.lastPrimaryAt) < 80*time.Millisecond {
			return 0
		}
		t.lastPrimaryEv = ev
		t.mu.Lock()
		cb := t.onPrimary
		t.mu.Unlock()
		if cb != nil {
			widget.DismissActiveMenuAnimated()
			cb()
		} else {
			t.showMenu()
		}
		t.lastPrimaryAt = time.Now()

	case wmRButtonDown:
		// Record at mouse-down (Argus open_at_press pattern) whether the menu was
		// already open (or just deactivated by this mouse-down on the taskbar).
		if widget.IsMenuOpen() {
			t.suppressNextMenuUp = true
			widget.DismissActiveMenuAnimated()
		} else if widget.ConsumeMenuBlurDismiss(120 * time.Millisecond) {
			t.suppressNextMenuUp = true
		} else {
			t.suppressNextMenuUp = false
		}

	case wmRButtonUp, wmContextMenu:
		// Deduplicate ONLY twin NOTIFYICON_VERSION_4 notifications (WM_RBUTTONUP + WM_CONTEXTMENU)
		// from a single right-click so rapid human toggles always reverse smoothly!
		if ev != t.lastMenuEv && now.Sub(t.lastMenuAt) < 80*time.Millisecond {
			return 0
		}
		t.lastMenuEv = ev
		t.lastMenuAt = now
		if t.suppressNextMenuUp {
			t.suppressNextMenuUp = false
			return 0
		}
		if widget.IsMenuOpen() {
			widget.DismissActiveMenuAnimated()
			return 0
		}
		if widget.ConsumeMenuBlurDismiss(140 * time.Millisecond) {
			return 0
		}
		t.showMenu()
	}
	return 0
}

// BuildTrayWidgetItems converts tray MenuItems to GPU Fluent widget.MenuItems.
func BuildTrayWidgetItems(src []MenuItem) []widget.MenuItem {
	tr := i18n.Current()
	items := make([]widget.MenuItem, 0, len(src))
	for _, it := range src {
		if it.Text == "" {
			items = append(items, widget.MenuItem{Separator: true})
			continue
		}
		wi := widget.MenuItem{
			Text:     it.Text,
			Shortcut: it.Shortcut,
			Icon:     trayIconFor(it.Text, tr),
			Primary:  it.Primary,
			Disabled: it.Disabled,
			Danger:   it.Text == tr.TrayExit,
			OnClick:  it.OnClick,
		}
		if len(it.Submenu) > 0 {
			wi.Submenu = BuildTrayWidgetItems(it.Submenu)
		}
		items = append(items, wi)
	}
	return items
}

func (t *Tray) showMenu() {
	t.mu.Lock()
	src := append([]MenuItem(nil), t.items...)
	t.mu.Unlock()

	if err := widget.ShowPopupMenu(host.CursorPos(), BuildTrayWidgetItems(src), nil); err != nil {
		slog.Warn("show tray popup menu", "err", err)
	}
}

func trayIconFor(label string, tr *i18n.Catalog) icons.ID {
	switch label {
	case tr.TrayOpenMain:
		return icons.PanelLeft
	case "交互截图", "区域截图":
		return icons.Camera
	case "贴图 (剪贴板)":
		return icons.Pin
	case tr.ActionScreenshotOCR, tr.ActionSilentOCR:
		return icons.OCR
	case tr.ActionScreenshotTranslate, tr.ActionSelectionTranslate, tr.ActionInputTranslate:
		return icons.Translate
	case tr.ActionClipboardHistory:
		return icons.Clipboard
	case tr.ActionMinimizeToTray:
		return icons.Minimize
	case tr.ActionRestoreAllTray, "还原全部窗口":
		return icons.Restore
	case "在工作区预览":
		return icons.Eye
	case tr.TrayHistory:
		return icons.History
	case tr.TraySettings:
		return icons.Settings
	case tr.TrayReload:
		return icons.Refresh
	case tr.TrayOpenConfigDir, tr.TrayOpenLogDir:
		return icons.File
	case tr.TrayExit:
		return icons.Exit
	default:
		if len(label) >= 15 && label[:15] == "已收纳窗口" {
			return icons.WindowPin
		}
		return icons.None
	}
}

// SetMenu replaces the tray menu entries.
func (t *Tray) SetMenu(items []MenuItem) error {
	t.mu.Lock()
	t.items = append([]MenuItem(nil), items...)
	t.mu.Unlock()
	return nil
}

// Info displays an informational Windows notification balloon. Safe from any goroutine.
func (t *Tray) Info(title, msg string) { t.balloon(title, msg, niifInfo) }

// Warn displays a warning Windows notification balloon. Safe from any goroutine.
func (t *Tray) Warn(title, msg string) { t.balloon(title, msg, niifWarning) }

func (t *Tray) balloon(title, msg string, flags uint32) {
	Post(func() {
		t.mu.Lock()
		if t.disposed {
			t.mu.Unlock()
			return
		}
		if !t.iconAdded {
			t.pendingBalloon = &pendingBalloon{title: title, msg: msg, flags: flags}
			t.mu.Unlock()
			return
		}
		t.mu.Unlock()
		t.showBalloonNow(title, msg, flags)
	})
}

func (t *Tray) showBalloonNow(title, msg string, flags uint32) {
	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.HWnd = t.hwnd
	nid.UID = 1
	nid.UFlags = nifInfo
	nid.DwInfoFlags = flags
	copyUTF16(nid.SzInfoTitle[:], title)
	copyUTF16(nid.SzInfo[:], msg)
	winapi.Shell_NotifyIconW.
		Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

// Dispose removes the icon from the notification area. Tolerates failure on shutdown.
func (t *Tray) Dispose() {
	t.mu.Lock()
	if t.disposed {
		t.mu.Unlock()
		return
	}
	t.disposed = true
	t.iconAdded = false
	t.pendingBalloon = nil
	t.stopRetryLocked()
	taskbarMsg := t.taskbarMsg
	t.mu.Unlock()

	widget.DisposeMenuCache()
	host.RegisterMsgHook(wmTrayCallback, nil)
	if taskbarMsg != 0 {
		host.RegisterMsgHook(taskbarMsg, nil)
	}
	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.HWnd = t.hwnd
	nid.UID = 1
	winapi.Shell_NotifyIconW.
		Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
}

func copyUTF16(dst []uint16, s string) {
	u, err := windows.UTF16FromString(s)
	if err != nil {
		return
	}
	n := min(len(dst)-1, len(u)-1)
	if n > 0 {
		copy(dst[:n], u[:n])
	}
	dst[n] = 0
}
