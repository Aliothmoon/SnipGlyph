//go:build windows

package viewer

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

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
	if r1 == 0 {
		return fmt.Errorf("ShellExecuteExW(properties): %w", lastErr)
	}
	return nil
}

// SetDesktopWallpaper sets path as the current Windows desktop wallpaper.
func SetDesktopWallpaper(path string) error {
	abs, err := filepath.Abs(strings.TrimSpace(path))
	if err != nil {
		return err
	}
	wp, err := windows.UTF16PtrFromString(abs)
	if err != nil {
		return err
	}
	r1, _, lastErr := winapi.SystemParametersInfoW.Call(
		spiSetDeskWallpaper,
		0,
		uintptr(unsafe.Pointer(wp)),
		spifUpdateIniFile|spifSendChange,
	)
	if r1 == 0 {
		return fmt.Errorf("SystemParametersInfoW(wallpaper): %w", lastErr)
	}
	return nil
}

// CopyOrCutFilesToClipboard writes CF_HDROP + Preferred DropEffect (COPY=1 or MOVE=2) to the Windows clipboard.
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
