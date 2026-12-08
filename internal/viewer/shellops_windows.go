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
	"SnipGlyph/internal/winapi"
	"SnipGlyph/internal/winclip"
)

// Exact Shell COM GUIDs verified against shobjidl.h.
var (
	clsidFileOperation = com.GUID{Data1: 0x3ad05575, Data2: 0x8857, Data3: 0x4850, Data4: [8]byte{0x92, 0x77, 0x11, 0xb8, 0x5b, 0xdb, 0x8e, 0x09}}
	iidIFileOperation  = com.GUID{Data1: 0x947aab5f, Data2: 0x0a5c, Data3: 0x4c13, Data4: [8]byte{0xb4, 0xd6, 0x4b, 0xf7, 0x83, 0x6f, 0xc9, 0xf8}}
	iidIShellItem      = com.GUID{Data1: 0x43826d1e, Data2: 0xe718, Data3: 0x42ee, Data4: [8]byte{0xbc, 0x55, 0xa1, 0xe2, 0x61, 0xc3, 0x7b, 0xfe}}
)

const (
	fofSilent          = 0x0004
	fofNoConfirmation  = 0x0010
	fofAllowUndo       = 0x0040
	fofNoErrorUI       = 0x0400
	fofxRecycleOnDel   = 0x00080000 // Win8+ explicit Recycle Bin guarantee

	seeMaskInvokeIDList  = 0x0000000C
	spiSetDeskWallpaper  = 0x0014
	spifUpdateIniFile    = 0x01
	spifSendChange       = 0x02
)

// RecycleFile safely moves path to the Windows Recycle Bin using STA COM IFileOperation
// (supports long paths >260 chars and creates a native Explorer Ctrl+Z undo entry).
func RecycleFile(path string) error {
	abs, err := filepath.Abs(strings.TrimSpace(path))
	if err != nil {
		return err
	}
	resCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		// IFileOperation strictly requires STA (COINIT_APARTMENTTHREADED = 2).
		hr, _, _ := winapi.CoInitializeEx.Call(0, 2)
		if int32(hr) >= 0 {
			defer winapi.CoUninitialize.Call()
		}

		wp, err := windows.UTF16PtrFromString(abs)
		if err != nil {
			resCh <- err
			return
		}
		var item uintptr
		r1, _, _ := winapi.SHCreateItemFromParsingName.Call(
			uintptr(unsafe.Pointer(wp)),
			0,
			uintptr(unsafe.Pointer(&iidIShellItem)),
			uintptr(unsafe.Pointer(&item)),
		)
		if com.HRESULT(r1).Failed() || item == 0 {
			resCh <- com.HRESULT(r1).Err("SHCreateItemFromParsingName")
			return
		}
		defer com.Call(unsafe.Add(unsafe.Pointer(nil), item), 2)

		var fop uintptr
		r2, _, _ := winapi.CoCreateInstance.Call(
			uintptr(unsafe.Pointer(&clsidFileOperation)),
			0,
			1, // CLSCTX_INPROC_SERVER
			uintptr(unsafe.Pointer(&iidIFileOperation)),
			uintptr(unsafe.Pointer(&fop)),
		)
		if com.HRESULT(r2).Failed() || fop == 0 {
			resCh <- com.HRESULT(r2).Err("CoCreateInstance(IFileOperation)")
			return
		}
		defer com.Call(unsafe.Add(unsafe.Pointer(nil), fop), 2)

		fopPtr := unsafe.Add(unsafe.Pointer(nil), fop)
		// IFileOperation::SetOperationFlags (slot 5)
		flags := uintptr(fofAllowUndo | fofxRecycleOnDel | fofNoConfirmation | fofSilent | fofNoErrorUI)
		if shr := com.CallHR(fopPtr, 5, flags); shr.Failed() {
			resCh <- shr.Err("IFileOperation.SetOperationFlags")
			return
		}
		// IFileOperation::DeleteItem (slot 18): (psiItem, pfopsItem=NULL)
		if dhr := com.CallHR(fopPtr, 18, item, 0); dhr.Failed() {
			resCh <- dhr.Err("IFileOperation.DeleteItem")
			return
		}
		// IFileOperation::PerformOperations (slot 21)
		if phr := com.CallHR(fopPtr, 21); phr.Failed() {
			resCh <- phr.Err("IFileOperation.PerformOperations")
			return
		}
		var aborted int32
		// IFileOperation::GetAnyOperationsAborted (slot 22)
		com.CallHR(fopPtr, 22, uintptr(unsafe.Pointer(&aborted)))
		if aborted != 0 {
			resCh <- errors.New("recycle operation aborted")
			return
		}
		resCh <- nil
	}()
	return <-resCh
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
