//go:build windows

package viewer

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/winapi"
	"SnipGlyph/internal/winclip"
)

// Native Win32 OLE Drag-Out (`DoDragDrop` with unmanaged-heap refcounted COM IDropSource +
// IDataObject + IEnumFORMATETC serving CF_HDROP) so dragging from SnipGlyph Viewer drops
// real files into Discord, Telegram, Chrome, Photoshop, Figma, Slack, Explorer, etc.
//
// Safety guarantees:
// 1. Every COM object lives in unmanaged Win32 process heap (HeapAlloc), storing ONLY
//    { vtbl uintptr, handle uintptr } (zero Go pointers in unmanaged memory -> 100% checkptr-safe).
// 2. Real atomic COM reference counting (AddRef/Release) keeps Go state alive in sync.Map
//    even if an async drop target (Explorer shell extension / Chromium / Electron) retains
//    IDataObject past DoDragDrop return, freeing unmanaged memory strictly at refcount == 0.
// 3. Every EnumFormatEtc call returns a fresh, independent refcounted IEnumFORMATETC instance.
// 4. All 32-bit Win64 ABI callback parameters are truncated via uint32(...) to discard upper garbage.

var (
	ole32Mod          = syscall.NewLazyDLL("ole32.dll")
	procOleInitialize = ole32Mod.NewProc("OleInitialize")
	procOleUninit     = ole32Mod.NewProc("OleUninitialize")
	procDoDragDrop    = ole32Mod.NewProc("DoDragDrop")

	procGetProcessHeap = winapi.Kernel32.NewProc("GetProcessHeap")
	procHeapAlloc      = winapi.Kernel32.NewProc("HeapAlloc")
	procHeapFree       = winapi.Kernel32.NewProc("HeapFree")
	procGlobalAlloc    = winapi.Kernel32.NewProc("GlobalAlloc")
	procGlobalLock     = winapi.Kernel32.NewProc("GlobalLock")
	procGlobalUnlock   = winapi.Kernel32.NewProc("GlobalUnlock")
	procGlobalFree     = winapi.Kernel32.NewProc("GlobalFree")
)

const (
	cfHDrop        = 15
	dvaspectCont   = 1
	tymedHGlobal   = 1
	gmemMoveable   = 0x0002
	gmemZeroInit   = 0x0040
	heapZeroMemory = 0x00000008

	mkLButton = 0x0001

	dropEffectNone = 0
	dropEffectCopy = 1

	sOK                    = 0x00000000
	sFalse                 = 0x00000001
	eNoInterface           = 0x80004002
	ePointer               = 0x80004003
	eNotImpl               = 0x80004001
	eOutOfMemory           = 0x8007000E
	dvEFormatEtc           = 0x80040064
	dvETymed               = 0x80040069
	oleEAdviseNotSupported = 0x80040003
	dragDropSDrop          = 0x00040100
	dragDropSCancel        = 0x00040101
	dragDropSUseDefaultCur = 0x00040102
)

var (
	iidIUnknown       = com.GUID{Data1: 0x00000000, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIDropSource    = com.GUID{Data1: 0x00000121, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIDataObject    = com.GUID{Data1: 0x0000010E, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIEnumFORMATETC = com.GUID{Data1: 0x00000103, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
)

type oleFormatEtc struct {
	Format  uint16
	_pad0   [6]byte
	Ptd     uintptr
	Aspect  uint32
	Lindex  int32
	Tymed   uint32
	_pad1   uint32
}

type oleStgMedium struct {
	Tymed          uint32
	_pad0          uint32
	HGlobal        uintptr
	PUnkForRelease uintptr
}

// oleComHeader is allocated strictly in unmanaged Win32 process heap memory.
// It contains zero Go pointers so COM targets can hold/release it asynchronously without UAF or checkptr issues.
type oleComHeader struct {
	vtbl   uintptr
	handle uintptr
}

type oleDropSourceState struct {
	refs atomic.Int32
}

type oleDataObjectState struct {
	refs  atomic.Int32
	paths []string
}

type oleEnumFmtState struct {
	refs atomic.Int32
	idx  atomic.Uint32
}

var (
	oleVtblOnce   sync.Once
	dropSrcVtbl   [5]uintptr
	dataObjVtbl   [12]uintptr
	enumFmtVtbl   [7]uintptr
	oleProcHeap   uintptr
	oleNextHandle atomic.Uintptr
	oleObjects    sync.Map // handle uintptr -> *oleDropSourceState | *oleDataObjectState | *oleEnumFmtState
)

// oleRawPtr converts a raw Win32 COM uintptr argument received inside syscall.NewCallback
// back into an unsafe.Pointer. syscall.NewCallback mandates uintptr parameters on Windows,
// so //go:noinline + //go:nocheckptr prevents false checkptrArithmetic panics for Go-heap out-params.
//
//go:noinline
//go:nocheckptr
func oleRawPtr(p uintptr) unsafe.Pointer {
	return unsafe.Add(unsafe.Pointer(nil), p)
}

func oleAllocComObj(vtbl uintptr, state any) uintptr {
	if oleProcHeap == 0 {
		oleProcHeap, _, _ = procGetProcessHeap.Call()
	}
	mem, _, _ := procHeapAlloc.Call(oleProcHeap, heapZeroMemory, unsafe.Sizeof(oleComHeader{}))
	if mem == 0 {
		return 0
	}
	h := oleNextHandle.Add(1)
	oleObjects.Store(h, state)
	hdr := (*oleComHeader)(oleRawPtr(mem))
	hdr.vtbl = vtbl
	hdr.handle = h
	return mem
}

func oleLoadState(this uintptr) (uintptr, any, bool) {
	if this == 0 {
		return 0, nil, false
	}
	hdr := (*oleComHeader)(oleRawPtr(this))
	v, ok := oleObjects.Load(hdr.handle)
	return hdr.handle, v, ok
}

func oleFreeComObj(this, handle uintptr) {
	oleObjects.Delete(handle)
	if this != 0 && oleProcHeap != 0 {
		_, _, _ = procHeapFree.Call(oleProcHeap, 0, this)
	}
}

func oleAddRef(this uintptr) uintptr {
	_, st, ok := oleLoadState(this)
	if !ok {
		return 0
	}
	switch s := st.(type) {
	case *oleDropSourceState:
		return uintptr(s.refs.Add(1))
	case *oleDataObjectState:
		return uintptr(s.refs.Add(1))
	case *oleEnumFmtState:
		return uintptr(s.refs.Add(1))
	default:
		return 0
	}
}

func oleRelease(this uintptr) uintptr {
	h, st, ok := oleLoadState(this)
	if !ok {
		return 0
	}
	var n int32
	switch s := st.(type) {
	case *oleDropSourceState:
		n = s.refs.Add(-1)
	case *oleDataObjectState:
		n = s.refs.Add(-1)
	case *oleEnumFmtState:
		n = s.refs.Add(-1)
	default:
		return 0
	}
	if n <= 0 {
		oleFreeComObj(this, h)
		return 0
	}
	return uintptr(n)
}

func guidEqual(aPtr uintptr, b *com.GUID) bool {
	if aPtr == 0 {
		return false
	}
	a := (*com.GUID)(oleRawPtr(aPtr))
	return *a == *b
}

func initOLEVtables() {
	oleVtblOnce.Do(func() {
		oleProcHeap, _, _ = procGetProcessHeap.Call()
		addRefCb := syscall.NewCallback(oleAddRef)
		releaseCb := syscall.NewCallback(oleRelease)

		// IDropSource vtable (5 slots): QueryInterface, AddRef, Release, QueryContinueDrag, GiveFeedback
		dropSrcVtbl[0] = syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
			if ppv == 0 {
				return ePointer
			}
			out := (*uintptr)(oleRawPtr(ppv))
			if guidEqual(riid, &iidIUnknown) || guidEqual(riid, &iidIDropSource) {
				*out = this
				oleAddRef(this)
				return sOK
			}
			*out = 0
			return eNoInterface
		})
		dropSrcVtbl[1] = addRefCb
		dropSrcVtbl[2] = releaseCb
		dropSrcVtbl[3] = syscall.NewCallback(func(this, fEsc, grfKeyState uintptr) uintptr {
			if uint32(fEsc) != 0 {
				return dragDropSCancel
			}
			if uint32(grfKeyState)&mkLButton == 0 {
				return dragDropSDrop
			}
			return sOK
		})
		dropSrcVtbl[4] = syscall.NewCallback(func(this, dwEffect uintptr) uintptr {
			return dragDropSUseDefaultCur
		})

		// IEnumFORMATETC vtable (7 slots): QI, AddRef, Release, Next, Skip, Reset, Clone
		enumFmtVtbl[0] = syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
			if ppv == 0 {
				return ePointer
			}
			out := (*uintptr)(oleRawPtr(ppv))
			if guidEqual(riid, &iidIUnknown) || guidEqual(riid, &iidIEnumFORMATETC) {
				*out = this
				oleAddRef(this)
				return sOK
			}
			*out = 0
			return eNoInterface
		})
		enumFmtVtbl[1] = addRefCb
		enumFmtVtbl[2] = releaseCb
		enumFmtVtbl[3] = syscall.NewCallback(func(this, celt, rgelt, pceltFetched uintptr) uintptr {
			_, st, ok := oleLoadState(this)
			if !ok {
				return sFalse
			}
			en := st.(*oleEnumFmtState)
			want := uint32(celt)
			if want == 0 || rgelt == 0 {
				if pceltFetched != 0 {
					*(*uint32)(oleRawPtr(pceltFetched)) = 0
				}
				return sFalse
			}
			if en.idx.CompareAndSwap(0, 1) {
				dst := (*oleFormatEtc)(oleRawPtr(rgelt))
				*dst = oleFormatEtc{
					Format: cfHDrop,
					Aspect: dvaspectCont,
					Lindex: -1,
					Tymed:  tymedHGlobal,
				}
				if pceltFetched != 0 {
					*(*uint32)(oleRawPtr(pceltFetched)) = 1
				}
				if want == 1 {
					return sOK
				}
				return sFalse
			}
			if pceltFetched != 0 {
				*(*uint32)(oleRawPtr(pceltFetched)) = 0
			}
			return sFalse
		})
		enumFmtVtbl[4] = syscall.NewCallback(func(this, celt uintptr) uintptr {
			_, st, ok := oleLoadState(this)
			if !ok {
				return sFalse
			}
			en := st.(*oleEnumFmtState)
			skip := uint32(celt)
			cur := en.idx.Load()
			if cur >= 1 {
				if skip == 0 {
					return sOK
				}
				return sFalse
			}
			rem := uint32(1) - cur
			if skip <= rem {
				en.idx.Store(cur + skip)
				return sOK
			}
			en.idx.Store(1)
			return sFalse
		})
		enumFmtVtbl[5] = syscall.NewCallback(func(this uintptr) uintptr {
			_, st, ok := oleLoadState(this)
			if !ok {
				return sOK
			}
			st.(*oleEnumFmtState).idx.Store(0)
			return sOK
		})
		enumFmtVtbl[6] = syscall.NewCallback(func(this, ppenum uintptr) uintptr {
			if ppenum == 0 {
				return ePointer
			}
			_, st, ok := oleLoadState(this)
			if !ok {
				*(*uintptr)(oleRawPtr(ppenum)) = 0
				return eOutOfMemory
			}
			cur := st.(*oleEnumFmtState).idx.Load()
			cloneSt := &oleEnumFmtState{}
			cloneSt.refs.Store(1)
			cloneSt.idx.Store(cur)
			obj := oleAllocComObj(uintptr(unsafe.Pointer(&enumFmtVtbl[0])), cloneSt)
			*(*uintptr)(oleRawPtr(ppenum)) = obj
			if obj == 0 {
				return eOutOfMemory
			}
			return sOK
		})

		// IDataObject vtable (12 slots):
		// 0:QI, 1:AddRef, 2:Release, 3:GetData, 4:GetDataHere, 5:QueryGetData,
		// 6:GetCanonicalFormatEtc, 7:SetData, 8:EnumFormatEtc, 9:DAdvise, 10:DUnadvise, 11:EnumDAdvise
		dataObjVtbl[0] = syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
			if ppv == 0 {
				return ePointer
			}
			out := (*uintptr)(oleRawPtr(ppv))
			if guidEqual(riid, &iidIUnknown) || guidEqual(riid, &iidIDataObject) {
				*out = this
				oleAddRef(this)
				return sOK
			}
			*out = 0
			return eNoInterface
		})
		dataObjVtbl[1] = addRefCb
		dataObjVtbl[2] = releaseCb
		dataObjVtbl[3] = syscall.NewCallback(func(this, pFormatEtc, pMedium uintptr) uintptr {
			if pFormatEtc == 0 || pMedium == 0 {
				return ePointer
			}
			fe := (*oleFormatEtc)(oleRawPtr(pFormatEtc))
			if fe.Format != cfHDrop || fe.Aspect != dvaspectCont {
				return dvEFormatEtc
			}
			if fe.Tymed&tymedHGlobal == 0 {
				return dvETymed
			}
			_, st, ok := oleLoadState(this)
			if !ok {
				return dvEFormatEtc
			}
			paths := st.(*oleDataObjectState).paths
			hMem := allocHDropHGlobal(paths)
			if hMem == 0 {
				return eOutOfMemory
			}
			med := (*oleStgMedium)(oleRawPtr(pMedium))
			med.Tymed = tymedHGlobal
			med.HGlobal = hMem
			med.PUnkForRelease = 0
			return sOK
		})
		dataObjVtbl[4] = syscall.NewCallback(func(this, pFormatEtc, pMedium uintptr) uintptr {
			return eNotImpl
		})
		dataObjVtbl[5] = syscall.NewCallback(func(this, pFormatEtc uintptr) uintptr {
			if pFormatEtc == 0 {
				return ePointer
			}
			fe := (*oleFormatEtc)(oleRawPtr(pFormatEtc))
			if fe.Format != cfHDrop || fe.Aspect != dvaspectCont {
				return dvEFormatEtc
			}
			if fe.Tymed&tymedHGlobal == 0 {
				return dvETymed
			}
			return sOK
		})
		dataObjVtbl[6] = syscall.NewCallback(func(this, pIn, pOut uintptr) uintptr {
			if pOut != 0 {
				(*oleFormatEtc)(oleRawPtr(pOut)).Ptd = 0
			}
			return 0x00040130 // DATA_S_SAMEFORMATETC
		})
		dataObjVtbl[7] = syscall.NewCallback(func(this, pFormatEtc, pMedium, fRelease uintptr) uintptr {
			return eNotImpl
		})
		dataObjVtbl[8] = syscall.NewCallback(func(this, dwDir, ppEnum uintptr) uintptr {
			if ppEnum == 0 {
				return ePointer
			}
			out := (*uintptr)(oleRawPtr(ppEnum))
			if uint32(dwDir) != 1 { // DATADIR_GET
				*out = 0
				return eNotImpl
			}
			enSt := &oleEnumFmtState{}
			enSt.refs.Store(1)
			obj := oleAllocComObj(uintptr(unsafe.Pointer(&enumFmtVtbl[0])), enSt)
			*out = obj
			if obj == 0 {
				return eOutOfMemory
			}
			return sOK
		})
		dataObjVtbl[9] = syscall.NewCallback(func(this, pfe, advf, pSink, pdwConn uintptr) uintptr {
			if pdwConn != 0 {
				*(*uint32)(oleRawPtr(pdwConn)) = 0
			}
			return oleEAdviseNotSupported
		})
		dataObjVtbl[10] = syscall.NewCallback(func(this, dwConn uintptr) uintptr {
			return oleEAdviseNotSupported
		})
		dataObjVtbl[11] = syscall.NewCallback(func(this, ppEnum uintptr) uintptr {
			if ppEnum != 0 {
				*(*uintptr)(oleRawPtr(ppEnum)) = 0
			}
			return oleEAdviseNotSupported
		})
	})
}

func allocHDropHGlobal(paths []string) uintptr {
	dropBytes := winclip.EncodeDrop(paths)
	if len(dropBytes) == 0 {
		return 0
	}
	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable|gmemZeroInit, uintptr(len(dropBytes)))
	if hMem == 0 {
		return 0
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return 0
	}
	dst := unsafe.Slice((*byte)(oleRawPtr(ptr)), len(dropBytes))
	copy(dst, dropBytes)
	_, _, _ = procGlobalUnlock.Call(hMem)
	return hMem
}

func newOLEDataObject(paths []string) uintptr {
	initOLEVtables()
	st := &oleDataObjectState{paths: append([]string(nil), paths...)}
	st.refs.Store(1)
	return oleAllocComObj(uintptr(unsafe.Pointer(&dataObjVtbl[0])), st)
}

func newOLEDropSource() uintptr {
	initOLEVtables()
	st := &oleDropSourceState{}
	st.refs.Store(1)
	return oleAllocComObj(uintptr(unsafe.Pointer(&dropSrcVtbl[0])), st)
}

// StartOLEFileDragOut initiates a blocking native Windows OLE DoDragDrop session carrying CF_HDROP
// for paths (copy-only so Explorer on the same drive never moves original files away from the viewer).
// Must be called from the UI STA thread (inside a WM_LBUTTONDOWN / WM_MOUSEMOVE handler).
func StartOLEFileDragOut(paths []string) uint32 {
	if len(paths) == 0 {
		return dropEffectNone
	}
	initOLEVtables()

	// OleInitialize upgrades STA COM for OLE drag-and-drop; bail cleanly on failure (e.g. RPC_E_CHANGED_MODE).
	hrInit, _, _ := procOleInitialize.Call(0)
	if int32(hrInit) < 0 {
		return dropEffectNone
	}
	defer procOleUninit.Call()

	doObj := newOLEDataObject(paths)
	if doObj == 0 {
		return dropEffectNone
	}
	defer oleRelease(doObj)

	dsObj := newOLEDropSource()
	if dsObj == 0 {
		return dropEffectNone
	}
	defer oleRelease(dsObj)

	var eff uint32
	_, _, _ = procDoDragDrop.Call(
		doObj,
		dsObj,
		uintptr(dropEffectCopy),
		uintptr(unsafe.Pointer(&eff)),
	)
	runtime.KeepAlive(&eff)
	return eff
}

// actionStartDragOut drags the selected file(s) or current image out to external apps via OLE CF_HDROP.
func (v *Window) actionStartDragOut() {
	var paths []string
	if len(v.selectedKeys) > 0 {
		paths = v.selectedDiskPaths()
	}
	if len(paths) == 0 && v.curEntry.Path != "" {
		if v.xform.Rot90 == 0 && !v.xform.FlipH && !v.xform.FlipV && v.xform.Channel == 0 && v.xform.Adjust.IsZero() {
			paths = []string{v.curEntry.Path}
		} else if tmp := v.writeTempDragPNG(); tmp != "" {
			paths = []string{tmp}
		}
	} else if len(paths) == 0 {
		if tmp := v.writeTempDragPNG(); tmp != "" {
			paths = []string{tmp}
		}
	}
	if len(paths) == 0 {
		return
	}
	eff := StartOLEFileDragOut(paths)
	if eff != dropEffectNone {
		v.toast(i18n.Trf("已拖出 %d 个文件", len(paths)))
	}
}

func sanitizeDragStem(name string) string {
	stem := strings.TrimSuffix(filepath.Base(strings.TrimSpace(name)), filepath.Ext(name))
	var b strings.Builder
	for _, r := range stem {
		switch r {
		case '\\', '/', ':', '*', '?', '"', '<', '>', '|':
			b.WriteByte('_')
		default:
			if r >= 0x20 {
				b.WriteRune(r)
			}
		}
	}
	clean := strings.Trim(strings.TrimSpace(b.String()), ".")
	if clean == "" {
		return "SnipGlyph"
	}
	if len(clean) > 64 {
		clean = clean[:64]
	}
	return clean
}

func (v *Window) writeTempDragPNG() string {
	img := v.currentBakedNRGBA()
	if img == nil {
		return ""
	}
	res, err := save.Export(save.ExportSource{Image: img}, save.DefaultExportOptions(save.FormatPNG))
	if err != nil || len(res.Data) == 0 {
		return ""
	}
	dir := filepath.Join(os.TempDir(), "snipglyph-drag")
	_ = os.MkdirAll(dir, 0o755)
	pruneStaleTempFiles(dir, "", 1*time.Hour)
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	stem := sanitizeDragStem(v.curEntry.Title)
	p := filepath.Join(dir, fmt.Sprintf("%s_%s.png", stem, hex.EncodeToString(rnd[:])))
	if os.WriteFile(p, res.Data, 0o644) != nil {
		return ""
	}
	return p
}
