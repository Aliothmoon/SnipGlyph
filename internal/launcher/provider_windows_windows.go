//go:build windows

package launcher

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/winapi"
)

var (
	procEnumWindows              = winapi.User32.NewProc("EnumWindows")
	procIsWindowVisible          = winapi.User32.NewProc("IsWindowVisible")
	procIsIconic                 = winapi.User32.NewProc("IsIconic")
	procGetWindowTextW           = winapi.User32.NewProc("GetWindowTextW")
	procGetWindowTextLengthW     = winapi.User32.NewProc("GetWindowTextLengthW")
	procGetWindowLongPtrW        = winapi.User32.NewProc("GetWindowLongPtrW")
	procGetWindowThreadProcessId = winapi.User32.NewProc("GetWindowThreadProcessId")
	procShowWindow               = winapi.User32.NewProc("ShowWindow")
	procSetForegroundWindow      = winapi.User32.NewProc("SetForegroundWindow")
	procDwmGetWindowAttribute    = winapi.Dwmapi.NewProc("DwmGetWindowAttribute")
)

type openWin struct {
	hwnd     uintptr
	title    string
	procName string
	exePath  string
}

var (
	enumWinMu      sync.Mutex
	enumWinSelfPID uint32
	enumWinResult  []openWin
	enumWindowsCB  = syscall.NewCallback(enumWindowsProc)
)

func enumWindowsProc(hwnd uintptr, _ uintptr) uintptr {
	if vis, _, _ := procIsWindowVisible.Call(hwnd); vis == 0 {
		return 1
	}
	// Skip tool windows (WS_EX_TOOLWINDOW = 0x80)
	const gwlExStyle = ^uintptr(19) // -20
	ex, _, _ := procGetWindowLongPtrW.Call(hwnd, gwlExStyle)
	if ex&0x80 != 0 {
		return 1
	}
	// Skip DWM-cloaked windows (suspended UWP apps & windows on other virtual desktops).
	const dwmwaCloaked = 14
	var cloaked uint32
	if hr, _, _ := procDwmGetWindowAttribute.Call(hwnd, dwmwaCloaked, uintptr(unsafe.Pointer(&cloaked)), unsafe.Sizeof(cloaked)); hr == 0 && cloaked != 0 {
		return 1
	}
	tlen, _, _ := procGetWindowTextLengthW.Call(hwnd)
	if tlen == 0 || tlen > 512 {
		return 1
	}
	buf := make([]uint16, tlen+1)
	procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	title := strings.TrimSpace(windows.UTF16ToString(buf))
	if title == "" || title == "Program Manager" || title == "Windows Input Experience" {
		return 1
	}
	var pid uint32
	procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == 0 || pid == enumWinSelfPID {
		return 1
	}
	exePath := queryProcImagePath(pid)
	procName := strings.TrimSuffix(filepath.Base(exePath), filepath.Ext(exePath))
	enumWinResult = append(enumWinResult, openWin{
		hwnd:     hwnd,
		title:    title,
		procName: procName,
		exePath:  exePath,
	})
	return 1
}

func enumerateVisibleWindows() []openWin {
	enumWinMu.Lock()
	defer enumWinMu.Unlock()
	enumWinSelfPID = windows.GetCurrentProcessId()
	enumWinResult = enumWinResult[:0]
	_, _, _ = procEnumWindows.Call(enumWindowsCB, 0)
	out := make([]openWin, len(enumWinResult))
	copy(out, enumWinResult)
	enumWinResult = nil
	return out
}

func queryProcImagePath(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, 512)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

func activateWindow(hwnd uintptr) {
	if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
		procShowWindow.Call(hwnd, 9) // SW_RESTORE
	}
	procSetForegroundWindow.Call(hwnd)
}

// WindowsProvider lets users switch to any open top-level desktop window by title/process/pinyin.
type WindowsProvider struct {
	mu       sync.Mutex
	cached   []openWin
	cachedAt time.Time
}

func NewWindowsProvider() *WindowsProvider { return &WindowsProvider{} }

func (p *WindowsProvider) ID() string { return ProviderWindows }

func (p *WindowsProvider) snapshotWindows() []openWin {
	p.mu.Lock()
	defer p.mu.Unlock()
	// Cache open window enumeration for 400ms so rapid typing does not invoke
	// EnumWindows + per-process OpenProcess on every keystroke.
	if time.Since(p.cachedAt) < 400*time.Millisecond && p.cached != nil {
		return p.cached
	}
	p.cached = enumerateVisibleWindows()
	p.cachedAt = time.Now()
	return p.cached
}

func (p *WindowsProvider) Query(_ context.Context, raw string, mode Mode) []Item {
	if mode != ModeAll && mode != ModeWindows {
		return nil
	}
	q := strings.TrimSpace(raw)
	if mode == ModeAll && len([]rune(q)) < 2 {
		return nil
	}
	wins := p.snapshotWindows()
	var items []Item
	for i, w := range wins {
		sc := 900 - i*5
		var idx []int
		var quality MatchQuality
		if q != "" {
			m, ok := MatchAny(q, w.title, w.procName)
			if !ok {
				continue
			}
			sc = m.Score
			if mode == ModeWindows {
				sc += 200
			}
			idx, quality = m.Indices, m.Quality
		}
		winEntry := w
		sub := winEntry.procName
		items = append(items, Item{
			Key:          fmt.Sprintf("win:%s:%s", strings.ToLower(winEntry.procName), strings.ToLower(winEntry.title)),
			ProviderID:   ProviderWindows,
			Title:        winEntry.title,
			Subtitle:     sub,
			Badge:        "窗口",
			IconKind:     IconWindow,
			IconPath:     winEntry.exePath,
			MatchIndices: idx,
			Score:        sc,
			Quality:      quality,
			CopyText:     winEntry.title,
			Primary: func() ActionResult {
				activateWindow(winEntry.hwnd)
				return ActionResult{Hide: true}
			},
		})
	}
	return items
}
