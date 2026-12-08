//go:build windows

package viewer

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/winapi"
	"SnipGlyph/internal/winclip"
)

const (
	seeMaskInvokeIDList  = 0x0000000C
	spiSetDeskWallpaper  = 0x0014
	spifUpdateIniFile    = 0x01
	spifSendChange       = 0x02
)

// RecycleFile safely moves path to the Windows Recycle Bin using STA COM IFileOperation
// (delegated to save.RecycleFile so Viewer and Batch Export share one canonical implementation).
func RecycleFile(path string) error {
	return save.RecycleFile(path)
}

type shellExecuteInfoW struct {
	Size       uint32
	Mask       uint32
	Hwnd       uintptr
	Verb       *uint16
	File       *uint16
	Parameters *uint16
	Directory  *uint16
	Show       int32
	InstApp    uintptr
	IDList     uintptr
	Class      *uint16
	HkeyClass  uintptr
	HotKey     uint32
	IconOrMon  uintptr
	Process    uintptr
}

// ShowFileProperties opens the native Windows Explorer Properties dialog for path.
func ShowFileProperties(hwnd uintptr, path string) error {
	abs, err := filepath.Abs(strings.TrimSpace(path))
	if err != nil {
		return err
	}
	verb, _ := windows.UTF16PtrFromString("properties")
	filePtr, err := windows.UTF16PtrFromString(abs)
	if err != nil {
		return err
	}
	sei := shellExecuteInfoW{
		Size: uint32(unsafe.Sizeof(shellExecuteInfoW{})),
		Mask: seeMaskInvokeIDList,
		Hwnd: hwnd,
		Verb: verb,
		File: filePtr,
		Show: 5, // SW_SHOW
	}
	r1, _, lastErr := winapi.ShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei)))
	runtime.KeepAlive(&sei)
	runtime.KeepAlive(verb)
	runtime.KeepAlive(filePtr)
	if r1 == 0 {
		return fmt.Errorf("ShellExecuteExW(properties): %w", lastErr)
	}
	return nil
}

// WallpaperPosition matches Windows DESKTOP_WALLPAPER_POSITION enum values.
type WallpaperPosition uint32

const (
	WallpaperCenter  WallpaperPosition = 0 // DWPOS_CENTER
	WallpaperTile    WallpaperPosition = 1 // DWPOS_TILE
	WallpaperStretch WallpaperPosition = 2 // DWPOS_STRETCH
	WallpaperFit     WallpaperPosition = 3 // DWPOS_FIT
	WallpaperFill    WallpaperPosition = 4 // DWPOS_FILL
	WallpaperSpan    WallpaperPosition = 5 // DWPOS_SPAN (multi-monitor span)
)

var (
	clsidDesktopWallpaper = com.GUID{Data1: 0xC2CF3110, Data2: 0x460E, Data3: 0x4fc1, Data4: [8]byte{0xB9, 0xD0, 0x8A, 0x1C, 0x0C, 0x9C, 0xC4, 0xBD}}
	iidIDesktopWallpaper  = com.GUID{Data1: 0xB92B56A9, Data2: 0x8B55, Data3: 0x4E14, Data4: [8]byte{0x9A, 0x89, 0x01, 0x99, 0xBB, 0xB6, 0xF9, 0x3B}}
)

// SetDesktopWallpaper sets path as the current Windows desktop wallpaper using Fill mode.
func SetDesktopWallpaper(path string) error {
	return SetDesktopWallpaperPos(path, WallpaperFill)
}

// SetDesktopWallpaperPos sets path as Windows desktop wallpaper with explicit multi-monitor fit mode
// via STA COM IDesktopWallpaper (falling back cleanly to SystemParametersInfoW if unavailable).
func SetDesktopWallpaperPos(path string, pos WallpaperPosition) error {
	abs, err := filepath.Abs(strings.TrimSpace(path))
	if err != nil {
		return err
	}
	resCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hr, _, _ := winapi.CoInitializeEx.Call(0, 2)
		if int32(hr) >= 0 {
			defer winapi.CoUninitialize.Call()
		}

		wp, err := windows.UTF16PtrFromString(abs)
		if err != nil {
			resCh <- err
			return
		}

		var dw uintptr
		r1, _, _ := winapi.CoCreateInstance.Call(
			uintptr(unsafe.Pointer(&clsidDesktopWallpaper)),
			0,
			4, // CLSCTX_LOCAL_SERVER (DesktopWallpaper is an out-of-proc Explorer COM server)
			uintptr(unsafe.Pointer(&iidIDesktopWallpaper)),
			uintptr(unsafe.Pointer(&dw)),
		)
		if !com.HRESULT(r1).Failed() && dw != 0 {
			dwPtr := unsafe.Add(unsafe.Pointer(nil), dw)
			defer com.Call(dwPtr, 2)
			// IDesktopWallpaper::SetPosition (slot 10)
			_ = com.CallHR(dwPtr, 10, uintptr(pos))
			// IDesktopWallpaper::SetWallpaper (slot 3): (monitorID=NULL -> all monitors, wallpaper)
			shr := com.CallHR(dwPtr, 3, 0, uintptr(unsafe.Pointer(wp)))
			runtime.KeepAlive(wp)
			if !shr.Failed() {
				resCh <- nil
				return
			}
		}

		r2, _, lastErr := winapi.SystemParametersInfoW.Call(
			spiSetDeskWallpaper,
			0,
			uintptr(unsafe.Pointer(wp)),
			spifUpdateIniFile|spifSendChange,
		)
		runtime.KeepAlive(wp)
		if r2 == 0 {
			resCh <- fmt.Errorf("SystemParametersInfoW(wallpaper): %w", lastErr)
			return
		}
		resCh <- nil
	}()
	return <-resCh
}

// CopyOrCutFilesToClipboard writes CF_HDROP + Preferred DropEffect (COPY=1 or MOVE=2) to the Windows clipboard.
// IMPORTANT: Must be called from a background goroutine (never synchronously on the UI thread),
// because winclip calls LockOSThread/UnlockOSThread.
func CopyOrCutFilesToClipboard(paths []string, cut bool) error {
	if len(paths) == 0 {
		return errors.New("no files")
	}
	if !cut {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return winclip.SetFiles(ctx, paths)
	}
	dropData := winclip.EncodeDrop(paths)
	if len(dropData) == 0 {
		return errors.New("encode hdrop failed")
	}
	var eff [4]byte
	binary.LittleEndian.PutUint32(eff[:], 2) // DROPEFFECT_MOVE
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	fmtDropEff := winclip.RegisterFormat("Preferred DropEffect")
	items := []winclip.Item{
		{Format: winclip.CFHDrop, Data: dropData},
	}
	if fmtDropEff != 0 {
		items = append(items, winclip.Item{Format: fmtDropEff, Data: eff[:]})
	}
	return winclip.Write(ctx, items, winclip.WriteOptions{})
}
