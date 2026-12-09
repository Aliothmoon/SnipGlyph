//go:build windows

package launcher

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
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
)

type openWin struct {
	hwnd     uintptr
	title    string
	procName string
	exePath  string
}

func enumerateVisibleWindows() []openWin {
	selfPID := windows.GetCurrentProcessId()
	var list []openWin
	cb := syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		if vis, _, _ := procIsWindowVisible.Call(hwnd); vis == 0 {
			return 1
		}
		// Skip tool windows (WS_EX_TOOLWINDOW = 0x80)
		const gwlExStyle = ^uintptr(19) // -20
		ex, _, _ := procGetWindowLongPtrW.Call(hwnd, gwlExStyle)
		if ex&0x80 != 0 {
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
		if pid == 0 || pid == selfPID {
			return 1
		}
		exePath := queryProcImagePath(pid)
		procName := strings.TrimSuffix(filepath.Base(exePath), filepath.Ext(exePath))
		list = append(list, openWin{
			hwnd:     hwnd,
			title:    title,
			procName: procName,
			exePath:  exePath,
		})
		return 1
	})
	_, _, _ = procEnumWindows.Call(cb, 0)
	return list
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
type WindowsProvider struct{}

func NewWindowsProvider() *WindowsProvider { return &WindowsProvider{} }

func (p *WindowsProvider) ID() string { return "windows" }

func (p *WindowsProvider) Query(_ context.Context, raw string, mode Mode) []Item {
	if mode != ModeAll && mode != ModeWindows {
		return nil
	}
	q := strings.TrimSpace(raw)
	if mode == ModeAll && len([]rune(q)) < 2 {
		return nil
	}
	wins := enumerateVisibleWindows()
	var items []Item
	for i, w := range wins {
		sc := 900 - i*5
		var idx []int
		if q != "" {
			ok, msc, mi := MatchAny(q, w.title, w.procName)
			if !ok {
				continue
			}
			sc = msc
			if mode == ModeWindows {
				sc += 200
			}
			idx = mi
		}
		winEntry := w
		sub := "已打开窗口 · 回车切至前台"
		if winEntry.procName != "" {
			sub = winEntry.procName + " · 切换至前台"
		}
		items = append(items, Item{
			Key:          fmt.Sprintf("win:%s:%s", strings.ToLower(winEntry.procName), strings.ToLower(winEntry.title)),
			ProviderID:   "windows",
			Title:        winEntry.title,
			Subtitle:     sub,
			Badge:        "窗口",
			IconKind:     IconWindow,
			IconPath:     winEntry.exePath,
			MatchIndices: idx,
			Score:        sc,
			CopyText:     winEntry.title,
			Primary: func() ActionResult {
				activateWindow(winEntry.hwnd)
				return ActionResult{Hide: true}
			},
		})
	}
	return items
}
