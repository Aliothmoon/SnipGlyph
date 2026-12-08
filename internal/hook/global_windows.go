//go:build windows

package hook

import (
	"fmt"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/input"
)

var (
	user32HK          = syscall.NewLazyDLL("user32.dll")
	kernel32HK        = syscall.NewLazyDLL("kernel32.dll")
	shell32HK         = syscall.NewLazyDLL("shell32.dll")
	procSetWinHookHK  = user32HK.NewProc("SetWindowsHookExW")
	procUnhookWinHK   = user32HK.NewProc("UnhookWindowsHookEx")
	procCallNextHK    = user32HK.NewProc("CallNextHookEx")
	procGetMsgHK      = user32HK.NewProc("GetMessageW")
	procPeekMsgHK     = user32HK.NewProc("PeekMessageW")
	procPostThreadHK  = user32HK.NewProc("PostThreadMessageW")
	procGetAsyncKeyHK = user32HK.NewProc("GetAsyncKeyState")
	procWinFromPtHK   = user32HK.NewProc("WindowFromPoint")
	procGetAncestorHK = user32HK.NewProc("GetAncestor")
	procGetWinPIDHK   = user32HK.NewProc("GetWindowThreadProcessId")
	procGetWinLongHK  = user32HK.NewProc("GetWindowLongPtrW")
	procSetWinPosHK   = user32HK.NewProc("SetWindowPos")
	procGetCursorPtHK = user32HK.NewProc("GetCursorPos")
	procSetCursorPtHK = user32HK.NewProc("SetCursorPos")
	procCurThreadIDHK = kernel32HK.NewProc("GetCurrentThreadId")
	procQueryNotifHK  = shell32HK.NewProc("SHQueryUserNotificationState")
)

const (
	whMouseLLHK = 14
	wmQuitHK      = 0x0012
	wmMouseMoveHK = 0x0200
	wmLBtnDnHK    = 0x0201
	wmLBtnUpHK  = 0x0202
	wmRBtnDnHK  = 0x0204
	wmRBtnUpHK  = 0x0205
	wmMBtnDnHK  = 0x0207
	wmMBtnUpHK  = 0x0208

	gaRootHK         = 2
	gwlExStyleHK     = -20
	wsExTopmostHK    = 0x00000008
	hwndTopmostHK    = ^uintptr(0)     // (HWND)-1
	hwndNoTopmostHK  = ^uintptr(0) - 1 // (HWND)-2
	swpNoSizeNoMove  = 0x0001 | 0x0002 | 0x0010
)

type pt32 struct{ X, Y int32 }

type msllHK struct {
	Pt          pt32
	MouseData   uint32
	Flags       uint32
	Time        uint32
	DwExtraInfo uintptr
}

type msgHK struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      pt32
}

// GlobalManager runs the Windows WH_MOUSE_LL Global Mouse gesture detector (all 10 actions),
// checking cursor-under-window process ignore lists and fullscreen game suppression.
type GlobalManager struct {
	mu        sync.Mutex
	cfg       Config
	disabled  bool
	onGesture func(action GlobalMouseActionID, rect capture.Rect)
	onDrag    func(rect capture.Rect, active bool)

	dragging     bool
	dragShown    bool
	dragAction   GlobalMouseActionID
	dragButton   MouseButtonKind
	startX, startY int

	threadID uint32
	readyCh  chan struct{}
	doneCh   chan struct{}
}

var (
	activeGMu          sync.Mutex
	activeGM           *GlobalManager
	activeDraggingFast atomic.Bool
	globHookOnce sync.Once
	globMouseCB  uintptr
)

// StartGlobalManager installs the Global Mouse WH_MOUSE_LL hook and invokes `onGesture` when a
// bound modifier+drag gesture completes over a non-ignored window.
func StartGlobalManager(cfg Config, onGesture func(action GlobalMouseActionID, rect capture.Rect)) *GlobalManager {
	gm := &GlobalManager{
		cfg:       cfg,
		onGesture: onGesture,
	}
	activeGMu.Lock()
	activeGM = gm
	activeGMu.Unlock()
	if cfg.Enabled {
		gm.startHookLocked()
	}
	return gm
}

func (gm *GlobalManager) startHookLocked() {
	if gm.threadID != 0 {
		return
	}
	gm.readyCh = make(chan struct{})
	gm.doneCh = make(chan struct{})
	go gm.loop()
	<-gm.readyCh
}

func (gm *GlobalManager) stopHook() {
	gm.mu.Lock()
	tid := gm.threadID
	done := gm.doneCh
	gm.threadID = 0
	gm.mu.Unlock()
	if tid != 0 {
		procPostThreadHK.Call(uintptr(tid), wmQuitHK, 0, 0)
		if done != nil {
			<-done
		}
	}
}

// UpdateConfig hot-reloads global mouse bindings and starts/stops the low-level hook on demand.
func (gm *GlobalManager) UpdateConfig(cfg Config) {
	if gm == nil {
		return
	}
	gm.mu.Lock()
	gm.cfg = cfg
	wantOn := cfg.Enabled
	isOn := gm.threadID != 0
	gm.mu.Unlock()
	if wantOn && !isOn {
		gm.startHookLocked()
	} else if !wantOn && isOn {
		gm.stopHook()
	}
}

// SetDisabled toggles temporary shortcut/gesture disablement (`snipglyph.disableShortcuts`).
func (gm *GlobalManager) SetDisabled(off bool) {
	if gm == nil {
		return
	}
	gm.mu.Lock()
	gm.disabled = off
	gm.mu.Unlock()
}

// Stop uninstalls the global mouse hook cleanly.
func (gm *GlobalManager) Stop() {
	if gm == nil {
		return
	}
	gm.stopHook()
	activeGMu.Lock()
	if activeGM == gm {
		activeGM = nil
	}
	activeGMu.Unlock()
}

func (gm *GlobalManager) loop() {
	defer close(gm.doneCh)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// Ensure this OS thread's Win32 message queue exists BEFORE readyCh closes
	// so Stop() -> PostThreadMessageW(WM_QUIT) can never be lost on fast teardown.
	var m msgHK
	procPeekMsgHK.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 0)

	tid, _, _ := procCurThreadIDHK.Call()
	gm.mu.Lock()
	gm.threadID = uint32(tid)
	gm.mu.Unlock()

	globHookOnce.Do(func() {
		globMouseCB = syscall.NewCallback(globalMouseProc)
	})
	h, _, _ := procSetWinHookHK.Call(whMouseLLHK, globMouseCB, 0, 0)
	close(gm.readyCh)
	defer func() {
		if h != 0 {
			procUnhookWinHK.Call(h)
		}
	}()

	for {
		ret, _, _ := procGetMsgHK.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
	}
}

func currentModMask() ModMask {
	var m ModMask
	down := func(vk uintptr) bool {
		st, _, _ := procGetAsyncKeyHK.Call(vk)
		return st&0x8000 != 0
	}
	if down(0x11) {
		m |= ModCtrl
	}
	if down(0x10) {
		m |= ModShift
	}
	if down(0x12) {
		m |= ModAlt
	}
	if down(0x5B) || down(0x5C) {
		m |= ModWin
	}
	return m
}

// SetDragPreview registers a callback notified during live global mouse gesture drags
// so the UI can display a dashed selection frame in real time.
func (gm *GlobalManager) SetDragPreview(fn func(rect capture.Rect, active bool)) {
	gm.mu.Lock()
	gm.onDrag = fn
	gm.mu.Unlock()
}

func globalMouseProc(code int32, wParam uintptr, ms *msllHK) uintptr {
	if code >= 0 && ms != nil &&
		(wParam == wmLBtnDnHK || wParam == wmLBtnUpHK ||
			wParam == wmRBtnDnHK || wParam == wmRBtnUpHK ||
			wParam == wmMBtnDnHK || wParam == wmMBtnUpHK ||
			(wParam == wmMouseMoveHK && activeDraggingFast.Load())) {
		activeGMu.Lock()
		gm := activeGM
		activeGMu.Unlock()
		if gm != nil && gm.processEvent(uint32(wParam), ms) {
			return 1 // Suppress underlying app click when gesture captured!
		}
	}
	ret, _, _ := procCallNextHK.Call(0, uintptr(code), wParam, uintptr(unsafe.Pointer(ms)))
	return ret
}

func (gm *GlobalManager) processEvent(msg uint32, ms *msllHK) bool {
	gm.mu.Lock()
	defer gm.mu.Unlock()
	if gm.disabled || !gm.cfg.Enabled {
		if gm.dragging {
			gm.dragging = false
			activeDraggingFast.Store(false)
			if gm.dragShown && gm.onDrag != nil {
				gm.dragShown = false
				go gm.onDrag(capture.Rect{}, false)
			}
		}
		return false
	}

	if msg == wmMouseMoveHK {
		if !gm.dragging {
			activeDraggingFast.Store(false)
			return false
		}
		x0, y0 := gm.startX, gm.startY
		x1, y1 := int(ms.Pt.X), int(ms.Pt.Y)
		minD := max(8, gm.cfg.MinDragPx)
		dx := x1 - x0
		if dx < 0 {
			dx = -dx
		}
		dy := y1 - y0
		if dy < 0 {
			dy = -dy
		}
		if gm.dragShown || dx >= minD || dy >= minD {
			gm.dragShown = true
			if gm.onDrag != nil {
				r := capture.Rect{
					Left:   min(x0, x1),
					Top:    min(y0, y1),
					Right:  max(x0, x1),
					Bottom: max(y0, y1),
				}
				fn := gm.onDrag
				fn(r, true)
			}
		}
		return false // Do not swallow mouse move so OS cursor continues moving!
	}

	var btn MouseButtonKind
	isDown, isUp := false, false
	switch msg {
	case wmLBtnDnHK:
		btn, isDown = MouseLeft, true
	case wmLBtnUpHK:
		btn, isUp = MouseLeft, true
	case wmMBtnDnHK:
		btn, isDown = MouseMiddle, true
	case wmMBtnUpHK:
		btn, isUp = MouseMiddle, true
	case wmRBtnDnHK:
		btn, isDown = MouseRight, true
	case wmRBtnUpHK:
		btn, isUp = MouseRight, true
	default:
		return false
	}

	if isDown {
		mods := currentModMask()
		binding, ok := gm.cfg.MatchBinding(mods, btn)
		if !ok {
			return false
		}
		// Fullscreen D3D game check.
		if gm.cfg.PauseInFullscreenGame && IsFullscreenGameRunning() {
			return false
		}
		// Windows Global Mouse ignore list checks process of the window directly UNDER the cursor!
		if len(gm.cfg.IgnoreProcesses) > 0 {
			procPath := ProcessPathUnderPoint(int(ms.Pt.X), int(ms.Pt.Y))
			if MatchProcessWildcard(procPath, gm.cfg.IgnoreProcesses) {
				return false
			}
		}
		// Inject mask key (VK 0xE8) while Win/Alt is held so releasing Win will
		// NOT pop open the Windows Start Menu after the swallowed mouse drag!
		if mods&(ModWin|ModAlt) != 0 {
			go input.MaskHotkey()
		}
		gm.dragging = true
		gm.dragShown = false
		activeDraggingFast.Store(true)
		gm.dragAction = binding.Action
		gm.dragButton = btn
		gm.startX = int(ms.Pt.X)
		gm.startY = int(ms.Pt.Y)
		return true
	}

	if isUp && gm.dragging && btn == gm.dragButton {
		gm.dragging = false
		wasShown := gm.dragShown
		gm.dragShown = false
		activeDraggingFast.Store(false)
		if wasShown && gm.onDrag != nil {
			gm.onDrag(capture.Rect{}, false)
		}
		x0, y0 := gm.startX, gm.startY
		x1, y1 := int(ms.Pt.X), int(ms.Pt.Y)
		minD := max(8, gm.cfg.MinDragPx)
		dx := x1 - x0
		if dx < 0 {
			dx = -dx
		}
		dy := y1 - y0
		if dy < 0 {
			dy = -dy
		}
		if dx >= minD && dy >= minD && gm.onGesture != nil {
			r := capture.Rect{
				Left:   min(x0, x1),
				Top:    min(y0, y1),
				Right:  max(x0, x1),
				Bottom: max(y0, y1),
			}
			act := gm.dragAction
			fn := gm.onGesture
			go fn(act, r)
		}
		return true
	}
	return false
}

// ---------- Windows System Helpers (Process Ignore, Fullscreen Game, PrtSc, Explorer Menu, Topmost) ----------

// IsFullscreenGameRunning checks SHQueryUserNotificationState for D3D fullscreen / busy presentation.
func IsFullscreenGameRunning() bool {
	var state uint32
	hr, _, _ := procQueryNotifHK.Call(uintptr(unsafe.Pointer(&state)))
	return int32(hr) >= 0 && (state == 2 || state == 3)
}

// ProcessPathUnderPoint resolves the executable path of the top-level window under screen pixel (x, y).
func ProcessPathUnderPoint(x, y int) string {
	// On Win64, POINT is passed packed into a single 64-bit value: low 32 = x, high 32 = y.
	packed := uintptr(uint64(uint32(int32(x))) | (uint64(uint32(int32(y))) << 32))
	hwnd, _, _ := procWinFromPtHK.Call(packed)
	if hwnd == 0 {
		return ""
	}
	if root, _, _ := procGetAncestorHK.Call(hwnd, gaRootHK); root != 0 {
		hwnd = root
	}
	var pid uint32
	procGetWinPIDHK.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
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
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return ""
	}
	return syscall.UTF16ToString(buf[:size])
}

// ToggleWindowTopmostUnderMouse toggles WS_EX_TOPMOST on the top-level window under the mouse cursor
// (used by JS API `snipglyph.toggleWindowTopmostUnderMouse`).
func ToggleWindowTopmostUnderMouse() bool {
	var pt pt32
	procGetCursorPtHK.Call(uintptr(unsafe.Pointer(&pt)))
	packed := uintptr(uint64(uint32(pt.X)) | (uint64(uint32(pt.Y)) << 32))
	hwnd, _, _ := procWinFromPtHK.Call(packed)
	if hwnd == 0 {
		return false
	}
	if root, _, _ := procGetAncestorHK.Call(hwnd, gaRootHK); root != 0 {
		hwnd = root
	}
	idx := gwlExStyleHK
	ex, _, _ := procGetWinLongHK.Call(hwnd, uintptr(idx))
	isTop := ex&wsExTopmostHK != 0
	insertAfter := hwndTopmostHK
	if isTop {
		insertAfter = hwndNoTopmostHK
	}
	procSetWinPosHK.Call(hwnd, insertAfter, 0, 0, 0, 0, swpNoSizeNoMove)
	return !isTop
}

// MoveCursorBy offsets the mouse cursor by (dx, dy) physical pixels (`snipglyph.moveCursorBy`).
func MoveCursorBy(dx, dy int) {
	var pt pt32
	procGetCursorPtHK.Call(uintptr(unsafe.Pointer(&pt)))
	procSetCursorPtHK.Call(uintptr(int32(pt.X)+int32(dx)), uintptr(int32(pt.Y)+int32(dy)))
}

// SetPrtScTakeover enables/disables Windows' built-in Snipping Tool PrintScreen hijack
// (`HKCU\Control Panel\Keyboard\PrintScreenKeyForSnippingEnabled = 0`) so SnipGlyph can bind PrtSc cleanly!
func SetPrtScTakeover(takeOver bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, `Control Panel\Keyboard`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	val := uint32(1)
	if takeOver {
		val = 0
	}
	return k.SetDWordValue("PrintScreenKeyForSnippingEnabled", val)
}

// SetExplorerContextMenu registers or removes "使用 SnipGlyph 贴图" in Windows Explorer file context menu
// under HKCU (no admin rights required!).
func SetExplorerContextMenu(enable bool, exePath string) error {
	const shellKey = `Software\Classes\*\shell\SnipGlyphPin`
	if !enable {
		_ = registry.DeleteKey(registry.CURRENT_USER, shellKey+`\command`)
		_ = registry.DeleteKey(registry.CURRENT_USER, shellKey)
		return nil
	}
	absExe, err := filepath.Abs(exePath)
	if err != nil {
		return err
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, shellKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	_ = k.SetStringValue("", "使用 SnipGlyph 贴图到屏幕")
	_ = k.SetStringValue("Icon", absExe+",0")
	_ = k.Close()

	ck, _, err := registry.CreateKey(registry.CURRENT_USER, shellKey+`\command`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer ck.Close()
	cmd := fmt.Sprintf(`"%s" -r "snipglyph.pinFromFiles(['%%1'])"`, absExe)
	return ck.SetStringValue("", cmd)
}
