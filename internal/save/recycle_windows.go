//go:build windows

package save

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/winapi"
)

// Exact Shell COM GUIDs verified against shobjidl.h / shobjidl_core.h.
var (
	clsidFileOperation  = com.GUID{Data1: 0x3ad05575, Data2: 0x8857, Data3: 0x4850, Data4: [8]byte{0x92, 0x77, 0x11, 0xb8, 0x5b, 0xdb, 0x8e, 0x09}}
	iidIFileOperation   = com.GUID{Data1: 0x947aab5f, Data2: 0x0a5c, Data3: 0x4c13, Data4: [8]byte{0xb4, 0xd6, 0x4b, 0xf7, 0x83, 0x6f, 0xc9, 0xf8}}
	iidIShellItem       = com.GUID{Data1: 0x43826d1e, Data2: 0xe718, Data3: 0x42ee, Data4: [8]byte{0xbc, 0x55, 0xa1, 0xe2, 0x61, 0xc3, 0x7b, 0xfe}}
	clsidFileOpenDialog = com.GUID{Data1: 0xDC1C5A9C, Data2: 0xE88A, Data3: 0x4dde, Data4: [8]byte{0xA5, 0xA1, 0x60, 0xF8, 0x2A, 0x20, 0xAE, 0xF7}}
	iidIFileOpenDialog  = com.GUID{Data1: 0xd57c7288, Data2: 0xd4ad, Data3: 0x4768, Data4: [8]byte{0xbe, 0x02, 0x9d, 0x96, 0x95, 0x32, 0xd9, 0x60}}
)

const (
	fofSilent         = 0x0004
	fofNoConfirmation = 0x0010
	fofAllowUndo      = 0x0040
	fofNoErrorUI      = 0x0400
	fofxRecycleOnDel  = 0x00080000 // Win8+ explicit Recycle Bin guarantee

	fosNoChangeDir      = 0x00000008
	fosPickFolders      = 0x00000020
	fosForceFileSystem  = 0x00000040
	fosAllowMultiSelect = 0x00000200
	fosPathMustExist    = 0x00000800
	fosFileMustExist    = 0x00001000

	sigdnFileSysPath  = 0x80058000
	hresultCancelled  = com.HRESULT(0x800704C7 - 0x100000000) // HRESULT_FROM_WIN32(ERROR_CANCELLED)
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

// WriteFileAtomic writes data to dst via a sibling temp file + Sync + atomic Rename.
// When backupToRecycleBin is true and dst already exists, the previous file is moved to the
// Windows Recycle Bin immediately after the new file is safely flushed to disk.
func WriteFileAtomic(dst string, data []byte, backupToRecycleBin bool) error {
	clean := filepath.Clean(dst)
	dir := filepath.Dir(clean)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	tmpPath := filepath.Join(dir, fmt.Sprintf(".%s.%s.sgtmp", filepath.Base(clean), hex.EncodeToString(rnd[:])))

	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	if backupToRecycleBin {
		if _, statErr := os.Stat(clean); statErr == nil {
			// Best-effort move of prior file to Recycle Bin before atomic rename.
			_ = RecycleFile(clean)
		}
	}
	if err := os.Rename(tmpPath, clean); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

type comdlgFilterSpec struct {
	Name *uint16
	Spec *uint16
}

func shellItemPath(item uintptr) (string, error) {
	if item == 0 {
		return "", errors.New("nil shell item")
	}
	var namePtr *uint16
	// IShellItem::GetDisplayName (slot 5)
	hr := com.CallHR(unsafe.Add(unsafe.Pointer(nil), item), 5, uintptr(sigdnFileSysPath), uintptr(unsafe.Pointer(&namePtr)))
	if hr.Failed() || namePtr == nil {
		return "", hr.Err("IShellItem.GetDisplayName")
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(namePtr))
	return windows.UTF16PtrToString(namePtr), nil
}

func setDialogFolder(dlgPtr unsafe.Pointer, initialDir string) {
	if strings.TrimSpace(initialDir) == "" {
		return
	}
	abs, err := filepath.Abs(initialDir)
	if err != nil {
		return
	}
	if st, err := os.Stat(abs); err != nil || !st.IsDir() {
		return
	}
	wp, err := windows.UTF16PtrFromString(abs)
	if err != nil {
		return
	}
	var folderItem uintptr
	r1, _, _ := winapi.SHCreateItemFromParsingName.Call(
		uintptr(unsafe.Pointer(wp)),
		0,
		uintptr(unsafe.Pointer(&iidIShellItem)),
		uintptr(unsafe.Pointer(&folderItem)),
	)
	if !com.HRESULT(r1).Failed() && folderItem != 0 {
		defer com.Call(unsafe.Add(unsafe.Pointer(nil), folderItem), 2)
		// IFileDialog::SetFolder (slot 12)
		com.CallHR(dlgPtr, 12, folderItem)
	}
}

// ShowFolderPickerDialog opens the native Vista+ COM IFileOpenDialog configured with FOS_PICKFOLDERS.
func ShowFolderPickerDialog(hwndOwner uintptr, initialDir, title string) (string, bool, error) {
	type res struct {
		path string
		ok   bool
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hr, _, _ := winapi.CoInitializeEx.Call(0, 2)
		if int32(hr) >= 0 {
			defer winapi.CoUninitialize.Call()
		}

		var dlg uintptr
		r1, _, _ := winapi.CoCreateInstance.Call(
			uintptr(unsafe.Pointer(&clsidFileOpenDialog)),
			0,
			1, // CLSCTX_INPROC_SERVER
			uintptr(unsafe.Pointer(&iidIFileOpenDialog)),
			uintptr(unsafe.Pointer(&dlg)),
		)
		if com.HRESULT(r1).Failed() || dlg == 0 {
			ch <- res{err: com.HRESULT(r1).Err("CoCreateInstance(IFileOpenDialog)")}
			return
		}
		dlgPtr := unsafe.Add(unsafe.Pointer(nil), dlg)
		defer com.Call(dlgPtr, 2)

		var curOpts uint32
		com.CallHR(dlgPtr, 10, uintptr(unsafe.Pointer(&curOpts))) // GetOptions (slot 10)
		newOpts := curOpts | fosPickFolders | fosForceFileSystem | fosPathMustExist | fosNoChangeDir
		com.CallHR(dlgPtr, 9, uintptr(newOpts)) // SetOptions (slot 9)

		if title != "" {
			if tp, err := windows.UTF16PtrFromString(title); err == nil {
				com.CallHR(dlgPtr, 17, uintptr(unsafe.Pointer(tp))) // SetTitle (slot 17)
			}
		}
		setDialogFolder(dlgPtr, initialDir)

		// IModalWindow::Show (slot 3)
		showHR := com.CallHR(dlgPtr, 3, hwndOwner)
		if showHR == hresultCancelled {
			ch <- res{ok: false}
			return
		}
		if showHR.Failed() {
			ch <- res{err: showHR.Err("IFileOpenDialog.Show")}
			return
		}

		var item uintptr
		// IFileDialog::GetResult (slot 20)
		if ghr := com.CallHR(dlgPtr, 20, uintptr(unsafe.Pointer(&item))); ghr.Failed() || item == 0 {
			ch <- res{err: ghr.Err("IFileOpenDialog.GetResult")}
			return
		}
		defer com.Call(unsafe.Add(unsafe.Pointer(nil), item), 2)

		p, err := shellItemPath(item)
		if err != nil {
			ch <- res{err: err}
			return
		}
		ch <- res{path: p, ok: true}
	}()
	out := <-ch
	return out.path, out.ok, out.err
}

// ShowOpenMultiFilesDialog opens the native Vista+ COM IFileOpenDialog with multi-file selection.
func ShowOpenMultiFilesDialog(hwndOwner uintptr, initialDir, title string, filters [][2]string) ([]string, bool, error) {
	type res struct {
		paths []string
		ok    bool
		err   error
	}
	ch := make(chan res, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hr, _, _ := winapi.CoInitializeEx.Call(0, 2)
		if int32(hr) >= 0 {
			defer winapi.CoUninitialize.Call()
		}

		var dlg uintptr
		r1, _, _ := winapi.CoCreateInstance.Call(
			uintptr(unsafe.Pointer(&clsidFileOpenDialog)),
			0,
			1,
			uintptr(unsafe.Pointer(&iidIFileOpenDialog)),
			uintptr(unsafe.Pointer(&dlg)),
		)
		if com.HRESULT(r1).Failed() || dlg == 0 {
			ch <- res{err: com.HRESULT(r1).Err("CoCreateInstance(IFileOpenDialog)")}
			return
		}
		dlgPtr := unsafe.Add(unsafe.Pointer(nil), dlg)
		defer com.Call(dlgPtr, 2)

		var curOpts uint32
		com.CallHR(dlgPtr, 10, uintptr(unsafe.Pointer(&curOpts)))
		newOpts := curOpts | fosAllowMultiSelect | fosForceFileSystem | fosFileMustExist | fosNoChangeDir
		com.CallHR(dlgPtr, 9, uintptr(newOpts))

		if title != "" {
			if tp, err := windows.UTF16PtrFromString(title); err == nil {
				com.CallHR(dlgPtr, 17, uintptr(unsafe.Pointer(tp)))
			}
		}
		if len(filters) > 0 {
			specs := make([]comdlgFilterSpec, 0, len(filters))
			keepAlive := make([]*uint16, 0, len(filters)*2)
			for _, f := range filters {
				np, err1 := windows.UTF16PtrFromString(f[0])
				sp, err2 := windows.UTF16PtrFromString(f[1])
				if err1 == nil && err2 == nil {
					specs = append(specs, comdlgFilterSpec{Name: np, Spec: sp})
					keepAlive = append(keepAlive, np, sp)
				}
			}
			if len(specs) > 0 {
				// IFileDialog::SetFileTypes (slot 4)
				com.CallHR(dlgPtr, 4, uintptr(len(specs)), uintptr(unsafe.Pointer(&specs[0])))
				runtime.KeepAlive(keepAlive)
				runtime.KeepAlive(specs)
			}
		}
		setDialogFolder(dlgPtr, initialDir)

		showHR := com.CallHR(dlgPtr, 3, hwndOwner)
		if showHR == hresultCancelled {
			ch <- res{ok: false}
			return
		}
		if showHR.Failed() {
			ch <- res{err: showHR.Err("IFileOpenDialog.Show")}
			return
		}

		var arr uintptr
		// IFileOpenDialog::GetResults (slot 27)
		if ghr := com.CallHR(dlgPtr, 27, uintptr(unsafe.Pointer(&arr))); ghr.Failed() || arr == 0 {
			ch <- res{err: ghr.Err("IFileOpenDialog.GetResults")}
			return
		}
		arrPtr := unsafe.Add(unsafe.Pointer(nil), arr)
		defer com.Call(arrPtr, 2)

		var count uint32
		// IShellItemArray::GetCount (slot 7)
		if chr := com.CallHR(arrPtr, 7, uintptr(unsafe.Pointer(&count))); chr.Failed() {
			ch <- res{err: chr.Err("IShellItemArray.GetCount")}
			return
		}
		paths := make([]string, 0, count)
		for i := uint32(0); i < count; i++ {
			var item uintptr
			// IShellItemArray::GetItemAt (slot 8)
			if ihr := com.CallHR(arrPtr, 8, uintptr(i), uintptr(unsafe.Pointer(&item))); !ihr.Failed() && item != 0 {
				p, perr := shellItemPath(item)
				com.Call(unsafe.Add(unsafe.Pointer(nil), item), 2)
				if perr == nil && p != "" {
					paths = append(paths, p)
				}
			}
		}
		ch <- res{paths: paths, ok: len(paths) > 0}
	}()
	out := <-ch
	return out.paths, out.ok, out.err
}
