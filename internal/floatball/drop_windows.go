//go:build windows

package floatball

import (
	"image"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/winapi"
)

// Files dragged onto the ball open the drop wheel: the ball is an OLE drop target, so it
// hears about a drag while it passes over, not only once the files are dropped.

var (
	procOleInitialize    = winapi.Ole32.NewProc("OleInitialize")
	procRegisterDragDrop = winapi.Ole32.NewProc("RegisterDragDrop")
	procRevokeDragDrop   = winapi.Ole32.NewProc("RevokeDragDrop")
	procReleaseStgMedium = winapi.Ole32.NewProc("ReleaseStgMedium")
	procDragQueryFileW   = winapi.Shell32.NewProc("DragQueryFileW")
	procGetProcessHeap   = winapi.Kernel32.NewProc("GetProcessHeap")
	procHeapAlloc        = winapi.Kernel32.NewProc("HeapAlloc")
	procHeapFree         = winapi.Kernel32.NewProc("HeapFree")
)

const (
	dropEffectNone = 0
	dropEffectCopy = 1
	dropEffectLink = 4

	cfHDrop      = 15
	dvaspectCont = 1
	tymedHGlobal = 1

	sOK          = 0
	ePointer     = 0x80004003
	eNoInterface = 0x80004002
)

var (
	iidIUnknown    = windows.GUID{Data1: 0x00000000, Data4: [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidIDropTarget = windows.GUID{Data1: 0x00000122, Data4: [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
)

type formatEtc struct {
	Format uint16
	_      [6]byte
	Ptd    uintptr
	Aspect uint32
	Lindex int32
	Tymed  uint32
	_      uint32
}

type stgMedium struct {
	Tymed          uint32
	_              uint32
	HGlobal        uintptr
	PUnkForRelease uintptr
}

// dropTargetObj is the IDropTarget OLE holds. It lives in the process heap, out of the Go
// heap, and finds its Controller through id.
type dropTargetObj struct {
	vtbl uintptr
	refs int32
	_    int32
	id   uintptr
}

var (
	dropVtblOnce sync.Once
	dropVtbl     [7]uintptr
	dropTargets  sync.Map // id -> *Controller
	dropNextID   atomic.Uintptr
	oleOnce      sync.Once
	oleOK        bool
)

// rawPtr turns an address OLE passed in back into a pointer.
//
//go:noinline
//go:nocheckptr
func rawPtr(p uintptr) unsafe.Pointer { return unsafe.Add(unsafe.Pointer(nil), p) }

func dropObj(this uintptr) *dropTargetObj { return (*dropTargetObj)(rawPtr(this)) }

func dropController(this uintptr) *Controller {
	if this == 0 {
		return nil
	}
	c, _ := dropTargets.Load(dropObj(this).id)
	ctl, _ := c.(*Controller)
	return ctl
}

func dropAddRef(this uintptr) uintptr {
	return uintptr(atomic.AddInt32(&dropObj(this).refs, 1))
}

func dropRelease(this uintptr) uintptr {
	o := dropObj(this)
	n := atomic.AddInt32(&o.refs, -1)
	if n == 0 {
		dropTargets.Delete(o.id)
		heap, _, _ := procGetProcessHeap.Call()
		procHeapFree.Call(heap, 0, this)
	}
	return uintptr(max(n, 0))
}

// pointl unpacks a POINTL passed by value in one register.
func pointl(v uintptr) image.Point { return image.Pt(int(int32(uint32(v))), int(int32(uint32(v>>32)))) }

// effectFor picks the effect to report among those the drag source allows.
func effectFor(ok bool, pEffect uintptr) uintptr {
	if pEffect == 0 {
		return sOK
	}
	e := (*uint32)(rawPtr(pEffect))
	switch {
	case !ok:
		*e = dropEffectNone
	case *e&dropEffectCopy != 0:
		*e = dropEffectCopy
	case *e&dropEffectLink != 0:
		*e = dropEffectLink
	default:
		*e = dropEffectNone
	}
	return sOK
}

func initDropVtbl() {
	dropVtblOnce.Do(func() {
		dropVtbl[0] = syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
			if ppv == 0 {
				return ePointer
			}
			out := (*uintptr)(rawPtr(ppv))
			if riid != 0 {
				if id := *(*windows.GUID)(rawPtr(riid)); id == iidIUnknown || id == iidIDropTarget {
					*out = this
					dropAddRef(this)
					return sOK
				}
			}
			*out = 0
			return eNoInterface
		})
		dropVtbl[1] = syscall.NewCallback(dropAddRef)
		dropVtbl[2] = syscall.NewCallback(dropRelease)
		dropVtbl[3] = syscall.NewCallback(func(this, data, _, pt, pEffect uintptr) uintptr { // DragEnter
			c := dropController(this)
			return effectFor(c != nil && c.dragEnter(hasFiles(data), pointl(pt)), pEffect)
		})
		dropVtbl[4] = syscall.NewCallback(func(this, _, pt, pEffect uintptr) uintptr { // DragOver
			c := dropController(this)
			return effectFor(c != nil && c.dragOver(pointl(pt)), pEffect)
		})
		dropVtbl[5] = syscall.NewCallback(func(this uintptr) uintptr { // DragLeave
			if c := dropController(this); c != nil {
				c.dragLeave()
			}
			return sOK
		})
		dropVtbl[6] = syscall.NewCallback(func(this, data, _, pt, pEffect uintptr) uintptr { // Drop
			c := dropController(this)
			return effectFor(c != nil && c.dropFiles(dropPaths(data), pointl(pt)), pEffect)
		})
	})
}

// newDropTarget makes an IDropTarget for c holding one reference.
func newDropTarget(c *Controller) uintptr {
	initDropVtbl()
	heap, _, _ := procGetProcessHeap.Call()
	const heapZeroMemory = 0x08
	mem, _, _ := procHeapAlloc.Call(heap, heapZeroMemory, unsafe.Sizeof(dropTargetObj{}))
	if mem == 0 {
		return 0
	}
	id := dropNextID.Add(1)
	dropTargets.Store(id, c)
	o := dropObj(mem)
	o.vtbl = uintptr(unsafe.Pointer(&dropVtbl[0]))
	o.refs = 1
	o.id = id
	return mem
}

// comCall calls method slot of the COM object obj.
func comCall(obj uintptr, slot int, args ...uintptr) uintptr {
	vtbl := *(*uintptr)(rawPtr(obj))
	fn := *(*uintptr)(rawPtr(vtbl + uintptr(slot)*unsafe.Sizeof(uintptr(0))))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{obj}, args...)...)
	return r
}

func hdropFormat() formatEtc {
	return formatEtc{Format: cfHDrop, Aspect: dvaspectCont, Lindex: -1, Tymed: tymedHGlobal}
}

// hasFiles reports whether an IDataObject carries files.
func hasFiles(data uintptr) bool {
	if data == 0 {
		return false
	}
	fe := hdropFormat()
	const queryGetData = 5
	return comCall(data, queryGetData, uintptr(unsafe.Pointer(&fe))) == sOK
}

// dropPaths reads the files an IDataObject carries.
func dropPaths(data uintptr) []string {
	if data == 0 {
		return nil
	}
	fe := hdropFormat()
	var stg stgMedium
	const getData = 3
	if hr := comCall(data, getData, uintptr(unsafe.Pointer(&fe)), uintptr(unsafe.Pointer(&stg))); int32(hr) < 0 {
		return nil
	}
	defer procReleaseStgMedium.Call(uintptr(unsafe.Pointer(&stg)))
	if stg.Tymed != tymedHGlobal || stg.HGlobal == 0 {
		return nil
	}
	n, _, _ := procDragQueryFileW.Call(stg.HGlobal, 0xFFFFFFFF, 0, 0)
	var paths []string
	for i := uintptr(0); i < n; i++ {
		cch, _, _ := procDragQueryFileW.Call(stg.HGlobal, i, 0, 0)
		if cch == 0 {
			continue
		}
		buf := make([]uint16, cch+1)
		procDragQueryFileW.Call(stg.HGlobal, i, uintptr(unsafe.Pointer(&buf[0])), cch+1)
		paths = append(paths, windows.UTF16ToString(buf))
	}
	return paths
}

// registerDrop makes hwnd a drop target for c. UI thread.
func (c *Controller) registerDrop(hwnd uintptr) {
	oleOnce.Do(func() {
		hr, _, _ := procOleInitialize.Call(0)
		oleOK = int32(hr) >= 0
	})
	if !oleOK || hwnd == 0 {
		return
	}
	if c.dropObj == 0 {
		if c.dropObj = newDropTarget(c); c.dropObj == 0 {
			return
		}
	}
	if hr, _, _ := procRegisterDragDrop.Call(hwnd, c.dropObj); int32(hr) >= 0 {
		c.dropHwnds = append(c.dropHwnds, hwnd)
	}
}

// revokeDrops stops every window of c taking drops. Call before destroying them. UI thread.
func (c *Controller) revokeDrops() {
	for _, h := range c.dropHwnds {
		procRevokeDragDrop.Call(h)
	}
	c.dropHwnds = nil
	if c.dropObj != 0 {
		dropRelease(c.dropObj)
		c.dropObj = 0
	}
}

// dragEnter opens the drop wheel for files dragged onto the ball and reports whether pt takes them. UI thread.
func (c *Controller) dragEnter(files bool, pt image.Point) bool {
	c.dragFiles = files
	if !files {
		return false
	}
	c.dragGen++ // the drag is back: keep the wheel a DragLeave was about to close
	if !c.wheelOpen || !c.wheelDrop {
		c.closeWheel()
		c.wake()
		c.openWheel(true)
	}
	return c.dragOver(pt)
}

// dragOver highlights the drop action under pt and reports whether pt takes the files. UI thread.
func (c *Controller) dragOver(pt image.Point) bool {
	return c.dragFiles && c.dropActionAt(pt) != ""
}

// dragLeave closes the drop wheel unless the drag comes back to the ball or the wheel soon,
// as it does when it moves from one to the other. UI thread.
func (c *Controller) dragLeave() {
	c.dragGen++
	gen := c.dragGen
	time.AfterFunc(wheelLinger, func() {
		host.Post(func() {
			if c.dragGen == gen && c.wheelDrop {
				c.dragFiles = false
				c.closeWheel()
				c.markLeft()
			}
		})
	})
}

// dropFiles runs the drop action under pt on paths and reports whether there was one. UI thread.
func (c *Controller) dropFiles(paths []string, pt image.Point) bool {
	act := ""
	if c.dragFiles {
		act = c.dropActionAt(pt)
	}
	c.dragGen++
	c.dragFiles = false
	c.closeWheel()
	c.markLeft()
	c.noDwell = true // as after a click: the pointer leaves the ball before its wheel opens again
	if act == "" || len(paths) == 0 {
		return false
	}
	if c.cb.OnDropFiles != nil {
		go c.cb.OnDropFiles(paths, act) // not on the drag: the source waits for Drop to return
	}
	return true
}

// dropActionAt highlights and returns the drop action for files released at pt: the wheel
// button there, the default action on the ball, or "" elsewhere. UI thread.
func (c *Controller) dropActionAt(pt image.Point) string {
	if c.wheelOpen && c.wheelDrop {
		i := c.layout.SlotAt(pt)
		c.setHot(i)
		if i >= 0 {
			return c.wheelIDs[i]
		}
	}
	if w := c.win; w != nil && !w.Closed() && pt.In(w.BoundsPx()) {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.cfg.EffectiveDropAction()
	}
	return ""
}
