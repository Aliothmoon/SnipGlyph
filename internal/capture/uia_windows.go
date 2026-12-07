//go:build windows

package capture

import (
	"runtime"
	"slices"
	"sync"
	"syscall"
	"unsafe"

	"github.com/tailscale/win"
	"golang.org/x/sys/windows"
)

// DetectMode mirrors UI detection setting.
type DetectMode string

const (
	DetectElements    DetectMode = "elements"
	DetectWindowsOnly DetectMode = "windows"
	DetectNone        DetectMode = "none"
)

var (
	uiaOle32                = windows.NewLazySystemDLL("ole32.dll")
	uiaProcCoCreateInstance = uiaOle32.NewProc("CoCreateInstance")

	clsidCUIAutomation = mustUIAGUID("{ff48dba4-60ef-4201-aa87-54103eef594e}")
	iidIUIAutomation   = mustUIAGUID("{30cbe57d-d9d0-452a-ab13-7ac5ac4825ee}")
)

// Exact COM vtable slots verified against Windows SDK 10.0.26100.0 UIAutomationClient.h.
const (
	uiaSlotRelease = 2

	// IUIAutomation
	uiaSlotElementFromHandle    = 6
	uiaSlotGetControlViewWalker = 14

	// IUIAutomationTreeWalker
	uiaWalkerFirstChild  = 4
	uiaWalkerNextSibling = 6

	// IUIAutomationElement
	uiaElemCurrentBoundingRect = 43
)

type uiaObj struct{ vtbl *[96]uintptr }

func (o *uiaObj) call(slot int, args...uintptr) uintptr {
	all := make([]uintptr, 1+len(args))
	all[0] = uintptr(unsafe.Pointer(o))
	copy(all[1:], args)
	r, _, _ := syscall.SyscallN(o.vtbl[slot], all...)
	return r
}

func (o *uiaObj) release() {
	if o != nil {
		o.call(uiaSlotRelease)
	}
}

func mustUIAGUID(s string) windows.GUID {
	g, err := windows.GUIDFromString(s)
	if err != nil {
		panic(err)
	}
	return g
}

type uiaReq struct {
	screenX    int
	screenY    int
	targetHWND uintptr
	notifyHWND win.HWND
	notifyMsg  uint32
}

// uiaProbe runs a strictly asynchronous, deadlock-free MTA UI Automation worker.
// Instead of calling ElementFromPoint (which would hit our own topmost fullscreen overlay
// and deadlock on synchronous WM_GETOBJECT!), it queries ElementFromHandle on the REAL
// underlying window HWND from the pre-capture Z-order snapshot and walks only children
// containing (screenX, screenY), posting a Win32 notification message when done.
type uiaProbe struct {
	vs     Rect
	reqCh  chan uiaReq
	stopCh chan struct{}

	mu      sync.Mutex
	lastX   int
	lastY   int
	hasLast bool
	lastRes []Rect
}

func newUIAProbe(vs Rect) *uiaProbe {
	p := &uiaProbe{
		vs:     vs,
		reqCh:  make(chan uiaReq, 1),
		stopCh: make(chan struct{}),
	}
	go p.loop()
	return p
}

func (p *uiaProbe) close() {
	if p == nil {
		return
	}
	select {
	case <-p.stopCh:
	default:
		close(p.stopCh)
	}
}

// cachedAt returns previously computed UIA rects if the cursor is within 2px of the last query.
func (p *uiaProbe) cachedAt(sx, sy int) ([]Rect, bool) {
	if p == nil {
		return nil, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.hasLast && abs(p.lastX-sx) <= 2 && abs(p.lastY-sy) <= 2 {
		return append([]Rect(nil), p.lastRes...), true
	}
	return nil, false
}

// requestAsync enqueues a non-blocking UIA probe for (sx, sy) inside targetHWND.
// Never blocks the capture overlay thread!
func (p *uiaProbe) requestAsync(sx, sy int, targetHWND uintptr, notifyHWND win.HWND, notifyMsg uint32) {
	if p == nil || targetHWND == 0 {
		return
	}
	req := uiaReq{
		screenX:    sx,
		screenY:    sy,
		targetHWND: targetHWND,
		notifyHWND: notifyHWND,
		notifyMsg:  notifyMsg,
	}
	// Replace any stale pending request so rapid mouse movement never queues a backlog.
	select {
	case <-p.reqCh:
	default:
	}
	select {
	case p.reqCh <- req:
	default:
	}
}

func (p *uiaProbe) loop() {
	runtime.LockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED); err != nil {
		return
	}
	defer windows.CoUninitialize()

	var uia *uiaObj
	hr, _, _ := uiaProcCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidCUIAutomation)), 0,
		windows.CLSCTX_INPROC_SERVER,
		uintptr(unsafe.Pointer(&iidIUIAutomation)),
		uintptr(unsafe.Pointer(&uia)),
	)
	if int32(hr) < 0 || uia == nil {
		return
	}
	defer uia.release()

	var walker *uiaObj
	if hr := uia.call(uiaSlotGetControlViewWalker, uintptr(unsafe.Pointer(&walker))); int32(hr) < 0 {
		walker = nil
	}
	if walker != nil {
		defer walker.release()
	}

	boundsClient := Rect{0, 0, p.vs.Dx(), p.vs.Dy()}
	for {
		select {
		case <-p.stopCh:
			return
		case req := <-p.reqCh:
			rects := p.collectInWindow(uia, walker, req.targetHWND, req.screenX, req.screenY, boundsClient)
			p.mu.Lock()
			p.lastX = req.screenX
			p.lastY = req.screenY
			p.hasLast = true
			p.lastRes = rects
			p.mu.Unlock()
			if req.notifyHWND != 0 && req.notifyMsg != 0 {
				win.PostMessage(req.notifyHWND, req.notifyMsg, 0, 0)
			}
		}
	}
}

// collectInWindow drills top-down through ControlViewWalker children of targetHWND whose
// bounding rectangle contains (sx, sy), bounding total COM calls so even deep DOMs stay <5ms!
func (p *uiaProbe) collectInWindow(uia, walker *uiaObj, targetHWND uintptr, sx, sy int, boundsClient Rect) []Rect {
	var root *uiaObj
	hr := uia.call(uiaSlotElementFromHandle, targetHWND, uintptr(unsafe.Pointer(&root)))
	if int32(hr) < 0 || root == nil {
		return nil
	}
	defer root.release()

	var out []Rect
	addRect := func(elem *uiaObj) (Rect, bool) {
		var wr win.RECT
		if int32(elem.call(uiaElemCurrentBoundingRect, uintptr(unsafe.Pointer(&wr)))) < 0 {
			return Rect{}, false
		}
		if sx < int(wr.Left) || sx >= int(wr.Right) || sy < int(wr.Top) || sy >= int(wr.Bottom) {
			return Rect{}, false
		}
		r := Rect{int(wr.Left), int(wr.Top), int(wr.Right), int(wr.Bottom)}.
			Add(-p.vs.Left, -p.vs.Top).
			Intersect(boundsClient)
		if r.Dx() >= 4 && r.Dy() >= 4 {
			out = append(out, r)
			return r, true
		}
		return Rect{}, false
	}

	if _, ok := addRect(root); !ok || walker == nil {
		return out
	}

	// Iteratively drill into the smallest child containing (sx, sy), capped at depth 8 and 96 visits.
	cur := root
	ownedCur := false
	visits := 0
	for depth := 0; depth < 8 && visits < 96; depth++ {
		var child *uiaObj
		if int32(walker.call(uiaWalkerFirstChild, uintptr(unsafe.Pointer(cur)), uintptr(unsafe.Pointer(&child)))) < 0 || child == nil {
			break
		}
		var bestChild *uiaObj
		bestArea := 1 << 30
		for child != nil && visits < 96 {
			visits++
			if r, hit := addRect(child); hit && r.area() < bestArea {
				if bestChild != nil {
					bestChild.release()
				}
				bestChild = child
				bestArea = r.area()
			} else {
				deferChild := child
				var next *uiaObj
				nhr := walker.call(uiaWalkerNextSibling, uintptr(unsafe.Pointer(child)), uintptr(unsafe.Pointer(&next)))
				deferChild.release()
				if int32(nhr) < 0 {
					child = nil
				} else {
					child = next
				}
				continue
			}
			// Advance sibling from bestChild without releasing bestChild.
			var next *uiaObj
			nhr := walker.call(uiaWalkerNextSibling, uintptr(unsafe.Pointer(bestChild)), uintptr(unsafe.Pointer(&next)))
			if int32(nhr) < 0 {
				child = nil
			} else {
				child = next
			}
		}
		if ownedCur {
			cur.release()
		}
		if bestChild == nil {
			ownedCur = false
			break
		}
		cur = bestChild
		ownedCur = true
	}
	if ownedCur && cur != nil {
		cur.release()
	}

	slices.SortStableFunc(out, func(a, b Rect) int { return a.area() - b.area() })
	return slices.Compact(out)
}
