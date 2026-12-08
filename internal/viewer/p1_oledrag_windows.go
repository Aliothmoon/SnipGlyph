//go:build windows

package viewer

import (
	"encoding/binary"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/save"
)

var (
	ole32Mod          = windows.NewLazySystemDLL("ole32.dll")
	procOleInitialize = ole32Mod.NewProc("OleInitialize")
	procOleUninit     = ole32Mod.NewProc("OleUninitialize")
	procDoDragDrop    = ole32Mod.NewProc("DoDragDrop")

	k32Mod          = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalAlloc = k32Mod.NewProc("GlobalAlloc")
	procGlobalLock  = k32Mod.NewProc("GlobalLock")
	procGlobalUnlk  = k32Mod.NewProc("GlobalUnlock")
	procGlobalFree  = k32Mod.NewProc("GlobalFree")
)

const (
	cfHDrop        = 15
	tymedHGlobal   = 1
	dvaspectCont   = 1
	gmemMoveable   = 0x0002
	gmemZeroInit   = 0x0040
	mkLButton      = 0x0001
	dropEffectCopy = 1
	dropEffectMove = 2

	sOK                      = 0x00000000
	sFalse                   = 0x00000001
	eNoInterface             = 0x80004002
	eInvalidArg              = 0x80070057
	eNotImpl                 = 0x80004001
	dvEFormatEtc             = 0x80040064
	dragdropSDrop            = 0x00040100
	dragdropSCancel          = 0x00040101
	dragdropSUseDefaultCurs  = 0x00040102
	oleENoCache              = 0x80040000
)

var (
	iidIUnknown       = com.GUID{Data1: 0x00000000, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIDropSource    = com.GUID{Data1: 0x00000121, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIDataObject    = com.GUID{Data1: 0x0000010E, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIEnumFORMATETC = com.GUID{Data1: 0x00000103, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
)

type formatEtc struct {
	cfFormat uint16
	_pad0    [6]byte
	ptd      uintptr
	dwAspect uint32
	lindex   int32
	tymed    uint32
	_pad1    uint32
}

type stgMedium struct {
	tymed          uint32
	_pad0          uint32
	hGlobal        uintptr
	pUnkForRelease uintptr
}

type oleDropSourceVtbl struct {
	qi, addRef, release, queryContinueDrag, giveFeedback uintptr
}

type oleDataObjectVtbl struct {
	qi, addRef, release, getData, getDataHere, queryGetData, getCanonical, setData, enumFormatEtc, dAdvise, dUnadvise, enumDAdvise uintptr
}

type oleEnumFmtVtbl struct {
	qi, addRef, release, next, skip, reset, clone uintptr
}

type oleDropSourceObj struct {
	vtbl *oleDropSourceVtbl
}

type oleDataObjectObj struct {
	vtbl *oleDataObjectVtbl
}

type oleEnumFmtObj struct {
	vtbl *oleEnumFmtVtbl
	idx  uint32
}

var (
	oleVtblOnce sync.Once
	dsVtbl      oleDropSourceVtbl
	doVtbl      oleDataObjectVtbl
	efVtbl      oleEnumFmtVtbl

	oleActiveMu    sync.Mutex
	oleActivePaths []string
	oleActiveEnum  *oleEnumFmtObj
)

func initOLEVtables() {
	oleVtblOnce.Do(func() {
		addRefRel := syscall.NewCallback(func(this uintptr) uintptr { return 1 })
		guidEq := func(p uintptr, target com.GUID) bool {
			if p == 0 {
				return false
			}
			g := *(*com.GUID)(unsafe.Add(unsafe.Pointer(nil), p))
			return g == target
		}

		// IDropSource
		dsVtbl = oleDropSourceVtbl{
			qi: syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
				if ppv == 0 {
					return eInvalidArg
				}
				if guidEq(riid, iidIUnknown) || guidEq(riid, iidIDropSource) {
					*(*uintptr)(unsafe.Add(unsafe.Pointer(nil), ppv)) = this
					return sOK
				}
				*(*uintptr)(unsafe.Add(unsafe.Pointer(nil), ppv)) = 0
				return eNoInterface
			}),
			addRef:  addRefRel,
			release: addRefRel,
			queryContinueDrag: syscall.NewCallback(func(this, fEsc, grfKeyState uintptr) uintptr {
				if fEsc != 0 {
					return dragdropSCancel
				}
				if grfKeyState&mkLButton == 0 {
					return dragdropSDrop
				}
				return sOK
			}),
			giveFeedback: syscall.NewCallback(func(this, dwEffect uintptr) uintptr {
				return dragdropSUseDefaultCurs
			}),
		}

		// IEnumFORMATETC
		efVtbl = oleEnumFmtVtbl{
			qi: syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
				if ppv == 0 {
					return eInvalidArg
				}
				if guidEq(riid, iidIUnknown) || guidEq(riid, iidIEnumFORMATETC) {
					*(*uintptr)(unsafe.Add(unsafe.Pointer(nil), ppv)) = this
					return sOK
				}
				*(*uintptr)(unsafe.Add(unsafe.Pointer(nil), ppv)) = 0
				return eNoInterface
			}),
			addRef:  addRefRel,
			release: addRefRel,
			next: syscall.NewCallback(func(this, celt, rgelt, pceltFetched uintptr) uintptr {
				obj := (*oleEnumFmtObj)(unsafe.Add(unsafe.Pointer(nil), this))
				if celt == 0 || rgelt == 0 {
					return eInvalidArg
				}
				if obj.idx == 0 {
					obj.idx = 1
					dst := (*formatEtc)(unsafe.Add(unsafe.Pointer(nil), rgelt))
					*dst = formatEtc{
						cfFormat: cfHDrop,
						dwAspect: dvaspectCont,
						lindex:   -1,
						tymed:    tymedHGlobal,
					}
					if pceltFetched != 0 {
						*(*uint32)(unsafe.Add(unsafe.Pointer(nil), pceltFetched)) = 1
					}
					if celt == 1 {
						return sOK
					}
					return sFalse
				}
				if pceltFetched != 0 {
					*(*uint32)(unsafe.Add(unsafe.Pointer(nil), pceltFetched)) = 0
				}
				return sFalse
			}),
			skip: syscall.NewCallback(func(this, celt uintptr) uintptr {
				obj := (*oleEnumFmtObj)(unsafe.Add(unsafe.Pointer(nil), this))
				if obj.idx+uint32(celt) <= 1 {
					obj.idx += uint32(celt)
					return sOK
				}
				obj.idx = 1
				return sFalse
			}),
			reset: syscall.NewCallback(func(this uintptr) uintptr {
				obj := (*oleEnumFmtObj)(unsafe.Add(unsafe.Pointer(nil), this))
				obj.idx = 0
				return sOK
			}),
			clone: syscall.NewCallback(func(this, ppenum uintptr) uintptr {
				if ppenum != 0 {
					*(*uintptr)(unsafe.Add(unsafe.Pointer(nil), ppenum)) = 0
				}
				return eNotImpl
			}),
		}

		// IDataObject
		doVtbl = oleDataObjectVtbl{
			qi: syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
				if ppv == 0 {
					return eInvalidArg
				}
				if guidEq(riid, iidIUnknown) || guidEq(riid, iidIDataObject) {
					*(*uintptr)(unsafe.Add(unsafe.Pointer(nil), ppv)) = this
					return sOK
				}
				*(*uintptr)(unsafe.Add(unsafe.Pointer(nil), ppv)) = 0
				return eNoInterface
			}),
			addRef:  addRefRel,
			release: addRefRel,
			queryGetData: syscall.NewCallback(func(this, pfe uintptr) uintptr {
				if pfe == 0 {
					return eInvalidArg
				}
				fe := (*formatEtc)(unsafe.Add(unsafe.Pointer(nil), pfe))
				if fe.cfFormat == cfHDrop && fe.tymed&tymedHGlobal != 0 {
					return sOK
				}
				return dvEFormatEtc
			}),
			getData: syscall.NewCallback(func(this, pfe, pmed uintptr) uintptr {
				if pfe == 0 || pmed == 0 {
					return eInvalidArg
				}
				fe := (*formatEtc)(unsafe.Add(unsafe.Pointer(nil), pfe))
				if fe.cfFormat != cfHDrop || fe.tymed&tymedHGlobal == 0 {
					return dvEFormatEtc
				}
				oleActiveMu.Lock()
				paths := append([]string(nil), oleActivePaths...)
				oleActiveMu.Unlock()
				hMem := allocHDropHGlobal(paths)
				if hMem == 0 {
					return dvEFormatEtc
				}
				med := (*stgMedium)(unsafe.Add(unsafe.Pointer(nil), pmed))
				med.tymed = tymedHGlobal
				med.hGlobal = hMem
				med.pUnkForRelease = 0
				return sOK
			}),
			getDataHere: syscall.NewCallback(func(this, pfe, pmed uintptr) uintptr { return eNotImpl }),
			getCanonical: syscall.NewCallback(func(this, pfeIn, pfeOut uintptr) uintptr {
				if pfeOut != 0 {
					*(*formatEtc)(unsafe.Add(unsafe.Pointer(nil), pfeOut)) = formatEtc{}
				}
				return eNotImpl
			}),
			setData: syscall.NewCallback(func(this, pfe, pmed, fRel uintptr) uintptr { return eNotImpl }),
			enumFormatEtc: syscall.NewCallback(func(this, dwDir, ppenum uintptr) uintptr {
				if ppenum == 0 {
					return eInvalidArg
				}
				if dwDir != 1 { // DATADIR_GET
					*(*uintptr)(unsafe.Add(unsafe.Pointer(nil), ppenum)) = 0
					return eNotImpl
				}
				oleActiveMu.Lock()
				en := oleActiveEnum
				if en != nil {
					en.idx = 0
				}
				oleActiveMu.Unlock()
				if en == nil {
					*(*uintptr)(unsafe.Add(unsafe.Pointer(nil), ppenum)) = 0
					return eNotImpl
				}
				*(*uintptr)(unsafe.Add(unsafe.Pointer(nil), ppenum)) = uintptr(unsafe.Pointer(en))
				return sOK
			}),
			dAdvise:     syscall.NewCallback(func(this, pfe, advf, sink, conn uintptr) uintptr { return oleENoCache }),
			dUnadvise:   syscall.NewCallback(func(this, conn uintptr) uintptr { return oleENoCache }),
			enumDAdvise: syscall.NewCallback(func(this, ppenum uintptr) uintptr { return oleENoCache }),
		}
	})
}

func allocHDropHGlobal(paths []string) uintptr {
	if len(paths) == 0 {
		return 0
	}
	var utf16Buf []uint16
	for _, p := range paths {
		abs, err := filepath.Abs(strings.TrimSpace(p))
		if err != nil || abs == "" {
			continue
		}
		u, err := windows.UTF16FromString(abs)
		if err != nil {
			continue
		}
		utf16Buf = append(utf16Buf, u...)
	}
	if len(utf16Buf) == 0 {
		return 0
	}
	utf16Buf = append(utf16Buf, 0) // double-NUL terminator

	const dropHeaderSize = 20
	totalBytes := dropHeaderSize + len(utf16Buf)*2
	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable|gmemZeroInit, uintptr(totalBytes))
	if hMem == 0 {
		return 0
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		procGlobalFree.Call(hMem)
		return 0
	}
	dst := unsafe.Slice((*byte)(unsafe.Add(unsafe.Pointer(nil), ptr)), totalBytes)
	binary.LittleEndian.PutUint32(dst[0:4], dropHeaderSize) // pFiles
	binary.LittleEndian.PutUint32(dst[16:20], 1)            // fWide = TRUE
	for i, w := range utf16Buf {
		binary.LittleEndian.PutUint16(dst[dropHeaderSize+i*2:], w)
	}
	procGlobalUnlk.Call(hMem)
	return hMem
}

// StartOLEFileDragOut initiates a native Windows OLE DoDragDrop operation exporting files via CF_HDROP.
// Must be invoked on an STA UI thread while the left mouse button is depressed.
func StartOLEFileDragOut(paths []string) uint32 {
	if len(paths) == 0 {
		return 0
	}
	initOLEVtables()

	hr, _, _ := procOleInitialize.Call(0)
	if int32(hr) >= 0 {
		defer procOleUninit.Call()
	}

	dsObj := &oleDropSourceObj{vtbl: &dsVtbl}
	doObj := &oleDataObjectObj{vtbl: &doVtbl}
	efObj := &oleEnumFmtObj{vtbl: &efVtbl}

	oleActiveMu.Lock()
	oleActivePaths = append([]string(nil), paths...)
	oleActiveEnum = efObj
	oleActiveMu.Unlock()
	defer func() {
		oleActiveMu.Lock()
		oleActivePaths = nil
		oleActiveEnum = nil
		oleActiveMu.Unlock()
	}()

	var effect uint32
	_, _, _ = procDoDragDrop.Call(
		uintptr(unsafe.Pointer(doObj)),
		uintptr(unsafe.Pointer(dsObj)),
		dropEffectCopy|dropEffectMove,
		uintptr(unsafe.Pointer(&effect)),
	)
	runtime.KeepAlive(dsObj)
	runtime.KeepAlive(doObj)
	runtime.KeepAlive(efObj)
	return effect
}

// actionStartDragOut prepares either the current disk file or an on-demand temp PNG for edited/in-memory images
// and launches native Windows OLE DoDragDrop directly to Explorer/Discord/WeChat/Chrome/Photoshop.
func (v *Window) actionStartDragOut() {
	var paths []string
	edited := v.xform.Rot90 != 0 || v.xform.FlipH || v.xform.FlipV || !v.xform.Adjust.IsZero()
	if v.curEntry.Path != "" && !edited {
		paths = []string{v.curEntry.Path}
	} else {
		img := v.currentBakedNRGBA()
		if img == nil {
			return
		}
		tmpPath, err := writeTempDragPNG(img, v.curEntry.Title)
		if err != nil {
			v.toast(i18n.Tr("准备拖出文件失败：") + err.Error())
			return
		}
		paths = []string{tmpPath}
	}
	StartOLEFileDragOut(paths)
}

func writeTempDragPNG(img *image.NRGBA, title string) (string, error) {
	stem := strings.TrimSuffix(filepath.Base(strings.TrimSpace(title)), filepath.Ext(title))
	if stem == "" {
		stem = "SnipGlyph"
	}
	dir := filepath.Join(os.TempDir(), "snipglyph-drag")
	_ = os.MkdirAll(dir, 0o755)
	dst := filepath.Join(dir, stem+".png")
	res, err := save.Export(save.ExportSource{Image: img}, save.DefaultExportOptions(save.FormatPNG))
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(dst, res.Data, 0o644); err != nil {
		return "", err
	}
	return dst, nil
}
