//go:build windows

package capture

import (
	"runtime"
	"slices"
	"sync"
	"unsafe"

	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/winapi"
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
	procVariantClear = windows.NewLazySystemDLL("oleaut32.dll").NewProc("VariantClear")

	clsidCUIAutomation  = mustUIAGUID("{ff48dba4-60ef-4201-aa87-54103eef594e}")
	clsidCUIAutomation8 = mustUIAGUID("{e22ad333-b25f-460c-83d0-0581107395c9}")
	iidIUIAutomation    = mustUIAGUID("{30cbe57d-d9d0-452a-ab13-7ac5ac4825ee}")
	iidIUIAutomation2   = mustUIAGUID("{34723aff-0c9d-49d0-9896-7ab52df8cd8a}")
)

// Exact COM vtable slots verified against Windows SDK 10.0.26100.0 UIAutomationClient.h.
const (
	uiaSlotRelease = 2

	// IUIAutomation
	uiaSlotElementFromHandle    = 6
	uiaSlotGetControlViewWalker = 14
	uiaSlotCreateCacheRequest   = 20
	// IUIAutomation2
	uiaSlotPutTransactionTimeout = 63

	// IUIAutomationTreeWalker
	uiaWalkerFirstChild  = 4
	uiaWalkerNextSibling = 6

	// IUIAutomationElement
	uiaElemBuildUpdatedCache       = 9
	uiaElemGetCachedPropertyValue  = 12
	uiaElemGetCachedChildren       = 19
	uiaElemCurrentBoundingRect     = 43
	uiaElemCachedControlType       = 53
	uiaElemCachedIsOffscreen       = 70
	uiaElemCachedBoundingRectangle = 75

	// IUIAutomationCacheRequest
	uiaCacheAddProperty              = 3
	uiaCachePutTreeScope             = 7
	uiaCachePutAutomationElementMode = 11

	// IUIAutomationElementArray
	uiaArrayLength     = 3
	uiaArrayGetElement = 4
)

// UIA property / control type ids and enums (UIAutomationClient.h).
const (
	uiaPropBoundingRectangle        = 30001
	uiaPropControlType              = 30003
	uiaPropIsOffscreen              = 30022
	uiaPropIsScrollPatternAvailable = 30034

	uiaTypeDocument = 50030
	uiaTypeWindow   = 50032
	uiaTypePane     = 50033

	uiaTreeScopeSubtree                = 7
	uiaAutomationElementModeNone       = 0
	uiaTransactionTimeoutMs            = 1500
	uiaMaxSnapshotElements             = 20000
	uiaMaxSnapshotWindows              = 24
	uiaVariantBool               int16 = 11 // VT_BOOL
)

type uiaObj struct{ vtbl *[96]uintptr }

//go:uintptrescapes
func (o *uiaObj) call(slot int, args ...uintptr) uintptr {
	return com.Call(unsafe.Pointer(o), uintptr(slot), args...)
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
}

// uiaSnapshot is one window's visible UIA elements, already clipped and shifted into
// overlay-client coordinates. failed marks windows whose subtree could not be fetched
// (timeout, provider error), which then stay on the per-hover walk.
type uiaSnapshot struct {
	rects  []Rect
	failed bool
}

// uiaProbe runs a strictly asynchronous, deadlock-free MTA UI Automation worker.
// Instead of calling ElementFromPoint (which would hit our own topmost fullscreen overlay
// and deadlock on synchronous WM_GETOBJECT!), it queries ElementFromHandle on the REAL
// underlying window HWND from the pre-capture Z-order snapshot.
//
// Each window's whole control-view subtree is fetched in one cross-process
// BuildUpdatedCache call, and later hovers resolve locally against that snapshot, so
// elements are found at any depth, including web content whose wrapper boxes do not
// contain their children. Two MTA workers keep it responsive: the walk worker answers a
// hover with a quick containment walk while the snapshot worker builds trees (tens of ms
// for a busy page, up to the transaction timeout for a hung app), so a slow tree never
// delays feedback for another window.
type uiaProbe struct {
	vs     Rect
	reqCh  chan uiaReq   // walk requests; the latest replaces any pending one
	snapCh chan struct{} // wakes the snapshot worker
	stopCh chan struct{}

	mu         sync.Mutex
	lastHWND   uintptr
	lastX      int
	lastY      int
	hasLast    bool
	lastRes    []Rect
	trees      map[uintptr]*uiaSnapshot
	treeGen    int       // bumped by invalidate so in-flight snapshots of a stale frame are dropped
	snapQueue  []uintptr // windows awaiting a snapshot, most recently wanted last
	building   uintptr   // window the snapshot worker is fetching right now
	notifyHWND win.HWND  // overlay to wake when a result lands
	notifyMsg  uint32

	fetchTree func(uia, cacheReq *uiaObj, hwnd uintptr) (uiaNode, bool) // snapshotWindow; tests stub it
}

func newUIAProbe(vs Rect) *uiaProbe {
	return startUIAProbe(vs, nil)
}

// startUIAProbe launches the workers; fetch overrides the subtree fetch (tests only).
func startUIAProbe(vs Rect, fetch func(uia, cacheReq *uiaObj, hwnd uintptr) (uiaNode, bool)) *uiaProbe {
	p := &uiaProbe{
		vs:        vs,
		reqCh:     make(chan uiaReq, 1),
		snapCh:    make(chan struct{}, 1),
		stopCh:    make(chan struct{}),
		trees:     map[uintptr]*uiaSnapshot{},
		fetchTree: fetch,
	}
	if p.fetchTree == nil {
		p.fetchTree = p.snapshotWindow
	}
	go p.walkLoop()
	go p.snapshotLoop()
	return p
}

// prefetch starts fetching hwnd's element tree before any hover asks for it.
func (p *uiaProbe) prefetch(hwnd uintptr) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.enqueueSnapshotLocked(hwnd)
	p.mu.Unlock()
}

// enqueueSnapshotLocked queues hwnd unless its tree is known or already being fetched;
// re-queuing moves it to the front so the window under the cursor is served first.
func (p *uiaProbe) enqueueSnapshotLocked(hwnd uintptr) {
	if hwnd == 0 || p.building == hwnd {
		return
	}
	if _, ok := p.trees[hwnd]; ok {
		return
	}
	p.snapQueue = slices.DeleteFunc(p.snapQueue, func(h uintptr) bool { return h == hwnd })
	if len(p.snapQueue) >= uiaMaxSnapshotWindows {
		p.snapQueue = p.snapQueue[1:]
	}
	p.snapQueue = append(p.snapQueue, hwnd)
	select {
	case p.snapCh <- struct{}{}:
	default:
	}
}

func (p *uiaProbe) notifyLocked() {
	if p.notifyHWND != 0 && p.notifyMsg != 0 {
		win.PostMessage(p.notifyHWND, p.notifyMsg, 0, 0)
	}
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

// invalidate drops every snapshot and walk result, e.g. after the frozen frame is
// refreshed and the on-screen layout may have changed.
func (p *uiaProbe) invalidate() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.trees = map[uintptr]*uiaSnapshot{}
	p.hasLast = false
	p.lastRes = nil
	p.snapQueue = nil
	p.building = 0 // a fetch still in flight is dropped by the generation check
	p.treeGen++
	p.mu.Unlock()
}

// lookup returns the UIA rects under (sx, sy) inside hwnd, smallest first. fresh is false
// when nothing current is known for that point yet and the caller should requestAsync.
func (p *uiaProbe) lookup(hwnd uintptr, sx, sy int) (rects []Rect, fresh bool) {
	if p == nil || hwnd == 0 {
		return nil, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if t, ok := p.trees[hwnd]; ok && !t.failed {
		return chainFromRects(t.rects, sx-p.vs.Left, sy-p.vs.Top), true
	}
	// No usable snapshot (still building, or failed): fall back to the last walk.
	if p.hasLast && p.lastHWND == hwnd && abs(p.lastX-sx) <= 2 && abs(p.lastY-sy) <= 2 {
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
	req := uiaReq{screenX: sx, screenY: sy, targetHWND: targetHWND}
	p.mu.Lock()
	if notifyHWND != 0 {
		p.notifyHWND, p.notifyMsg = notifyHWND, notifyMsg
	}
	p.enqueueSnapshotLocked(targetHWND) // runs alongside the walk below
	p.mu.Unlock()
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

// newUIAutomation prefers CUIAutomation8 so the per-call transaction timeout can be
// bounded; a hung target app then fails fast instead of stalling every later hover.
func newUIAutomation() *uiaObj {
	var uia *uiaObj
	hr, _, _ := winapi.CoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidCUIAutomation8)), 0,
		windows.CLSCTX_INPROC_SERVER,
		uintptr(unsafe.Pointer(&iidIUIAutomation2)),
		uintptr(unsafe.Pointer(&uia)),
	)
	if int32(hr) >= 0 && uia != nil {
		uia.call(uiaSlotPutTransactionTimeout, uiaTransactionTimeoutMs)
		return uia
	}
	uia = nil
	hr, _, _ = winapi.CoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidCUIAutomation)), 0,
		windows.CLSCTX_INPROC_SERVER,
		uintptr(unsafe.Pointer(&iidIUIAutomation)),
		uintptr(unsafe.Pointer(&uia)),
	)
	if int32(hr) < 0 {
		return nil
	}
	return uia
}

// newSubtreeCacheRequest asks for every control-view descendant with just the properties
// the snapshot needs, without live element references.
func newSubtreeCacheRequest(uia *uiaObj) *uiaObj {
	var req *uiaObj
	if int32(uia.call(uiaSlotCreateCacheRequest, uintptr(unsafe.Pointer(&req)))) < 0 || req == nil {
		return nil
	}
	for _, prop := range []uintptr{uiaPropBoundingRectangle, uiaPropControlType, uiaPropIsOffscreen, uiaPropIsScrollPatternAvailable} {
		if int32(req.call(uiaCacheAddProperty, prop)) < 0 {
			req.release()
			return nil
		}
	}
	req.call(uiaCachePutTreeScope, uiaTreeScopeSubtree)
	req.call(uiaCachePutAutomationElementMode, uiaAutomationElementModeNone)
	return req
}

// withUIA runs fn on a dedicated MTA thread holding its own IUIAutomation instance.
func withUIA(fn func(uia *uiaObj)) {
	runtime.LockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED); err != nil {
		return
	}
	defer windows.CoUninitialize()
	uia := newUIAutomation()
	if uia == nil {
		return
	}
	defer uia.release()
	fn(uia)
}

// walkLoop answers hovers that no snapshot covers yet with a quick containment walk.
func (p *uiaProbe) walkLoop() {
	withUIA(func(uia *uiaObj) {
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
				p.mu.Lock()
				snap, have := p.trees[req.targetHWND]
				p.mu.Unlock()
				if have && !snap.failed {
					p.mu.Lock()
					p.notifyLocked() // lookup already answers locally from the snapshot
					p.mu.Unlock()
					continue
				}
				rects := p.collectInWindow(uia, walker, req.targetHWND, req.screenX, req.screenY, boundsClient)
				p.mu.Lock()
				p.lastHWND = req.targetHWND
				p.lastX = req.screenX
				p.lastY = req.screenY
				p.hasLast = true
				p.lastRes = rects
				p.notifyLocked()
				p.mu.Unlock()
			}
		}
	})
}

// snapshotLoop fetches queued windows' element trees, most recently wanted first.
func (p *uiaProbe) snapshotLoop() {
	withUIA(func(uia *uiaObj) {
		cacheReq := newSubtreeCacheRequest(uia)
		if cacheReq != nil {
			defer cacheReq.release()
		}
		for {
			select {
			case <-p.stopCh:
				return
			case <-p.snapCh:
			}
			for {
				p.mu.Lock()
				if len(p.snapQueue) == 0 {
					p.mu.Unlock()
					break
				}
				hwnd := p.snapQueue[len(p.snapQueue)-1]
				p.snapQueue = p.snapQueue[:len(p.snapQueue)-1]
				p.building = hwnd
				gen := p.treeGen
				p.mu.Unlock()

				snap := &uiaSnapshot{failed: true}
				if cacheReq != nil {
					if tree, ok := p.fetchTree(uia, cacheReq, hwnd); ok {
						snap = &uiaSnapshot{rects: flattenUIATree(tree, p.vs)}
					}
				}

				p.mu.Lock()
				if gen == p.treeGen {
					if len(p.trees) >= uiaMaxSnapshotWindows {
						clear(p.trees)
					}
					p.trees[hwnd] = snap
					p.building = 0
					p.notifyLocked()
				}
				p.mu.Unlock()
				select {
				case <-p.stopCh:
					return
				default:
				}
			}
		}
	})
}

// collectInWindow drills top-down through ControlViewWalker children of targetHWND whose
// bounding rectangle contains (sx, sy), bounding total COM calls so it stays a few ms.
// It is only the first-hover stopgap and the fallback when no subtree snapshot exists.
func (p *uiaProbe) collectInWindow(uia, walker *uiaObj, targetHWND uintptr, sx, sy int, boundsClient Rect) []Rect {
	var root *uiaObj
	hr := uia.call(uiaSlotElementFromHandle, targetHWND, uintptr(unsafe.Pointer(&root)))
	if int32(hr) < 0 || root == nil {
		return nil
	}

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
		root.release()
		return out
	}

	type hit struct {
		e    *uiaObj
		area int
	}
	// Drill into the smallest child containing (sx, sy) that has children of its own:
	// a childless sibling (e.g. Chrome's full-window "Intermediate D3D Window") would
	// otherwise win on area and end the walk at the window level.
	cur := root
	visits := 0
	for depth := 0; depth < 24 && visits < 96; depth++ {
		var hits []hit
		var child *uiaObj
		if int32(walker.call(uiaWalkerFirstChild, uintptr(unsafe.Pointer(cur)), uintptr(unsafe.Pointer(&child)))) < 0 {
			child = nil
		}
		for child != nil && visits < 96 {
			visits++
			var next *uiaObj
			if int32(walker.call(uiaWalkerNextSibling, uintptr(unsafe.Pointer(child)), uintptr(unsafe.Pointer(&next)))) < 0 {
				next = nil
			}
			if r, ok := addRect(child); ok {
				hits = append(hits, hit{child, r.area()})
			} else {
				child.release()
			}
			child = next
		}
		if child != nil {
			child.release()
		}
		slices.SortStableFunc(hits, func(a, b hit) int { return a.area - b.area })
		var nextCur *uiaObj
		for _, h := range hits {
			if nextCur == nil {
				var gc *uiaObj
				if int32(walker.call(uiaWalkerFirstChild, uintptr(unsafe.Pointer(h.e)), uintptr(unsafe.Pointer(&gc)))) >= 0 && gc != nil {
					gc.release()
					nextCur = h.e
					continue
				}
			}
			h.e.release()
		}
		cur.release()
		if nextCur == nil {
			cur = nil
			break
		}
		cur = nextCur
	}
	if cur != nil {
		cur.release()
	}

	slices.SortStableFunc(out, func(a, b Rect) int { return a.area() - b.area() })
	return slices.Compact(out)
}

// uiaNode is a plain-Go copy of one cached UIA element (screen coordinates).
type uiaNode struct {
	rect       Rect
	ctrlType   int32
	offscreen  bool
	scrollable bool
	children   []uiaNode
}

// snapshotWindow fetches hwnd's control-view subtree in a single BuildUpdatedCache
// round trip and copies it into Go memory, capped at uiaMaxSnapshotElements.
func (p *uiaProbe) snapshotWindow(uia, cacheReq *uiaObj, hwnd uintptr) (uiaNode, bool) {
	var root *uiaObj
	if int32(uia.call(uiaSlotElementFromHandle, hwnd, uintptr(unsafe.Pointer(&root)))) < 0 || root == nil {
		return uiaNode{}, false
	}
	defer root.release()
	var cached *uiaObj
	if int32(root.call(uiaElemBuildUpdatedCache, uintptr(unsafe.Pointer(cacheReq)), uintptr(unsafe.Pointer(&cached)))) < 0 || cached == nil {
		return uiaNode{}, false
	}
	defer cached.release()
	budget := uiaMaxSnapshotElements
	return readCachedNode(cached, &budget), true
}

func readCachedNode(e *uiaObj, budget *int) uiaNode {
	*budget--
	var n uiaNode
	var wr win.RECT
	if int32(e.call(uiaElemCachedBoundingRectangle, uintptr(unsafe.Pointer(&wr)))) >= 0 {
		n.rect = Rect{int(wr.Left), int(wr.Top), int(wr.Right), int(wr.Bottom)}
	}
	e.call(uiaElemCachedControlType, uintptr(unsafe.Pointer(&n.ctrlType)))
	var off int32
	if int32(e.call(uiaElemCachedIsOffscreen, uintptr(unsafe.Pointer(&off)))) >= 0 {
		n.offscreen = off != 0
	}
	var v struct {
		vt  int16
		_   [3]int16
		val int64
		_   int64
	}
	if int32(e.call(uiaElemGetCachedPropertyValue, uiaPropIsScrollPatternAvailable, uintptr(unsafe.Pointer(&v)))) >= 0 {
		n.scrollable = v.vt == uiaVariantBool && int16(v.val) != 0
		if v.vt != uiaVariantBool {
			// e.g. the VT_UNKNOWN "not supported" sentinel, which holds a reference.
			procVariantClear.Call(uintptr(unsafe.Pointer(&v)))
		}
	}

	var arr *uiaObj
	if int32(e.call(uiaElemGetCachedChildren, uintptr(unsafe.Pointer(&arr)))) < 0 || arr == nil {
		return n
	}
	defer arr.release()
	var count int32
	arr.call(uiaArrayLength, uintptr(unsafe.Pointer(&count)))
	for i := int32(0); i < count && *budget > 0; i++ {
		var c *uiaObj
		if int32(arr.call(uiaArrayGetElement, uintptr(i), uintptr(unsafe.Pointer(&c)))) < 0 || c == nil {
			continue
		}
		n.children = append(n.children, readCachedNode(c, budget))
		c.release()
	}
	return n
}

// flattenUIATree lists every visible element of n as an overlay-client rect. Each
// element is clipped by its viewport ancestors (documents, windows, panes, scrollable
// containers), so content scrolled out of view never claims screen area it does not
// show. Plain groups do not clip: web wrappers often have boxes that do not contain
// their children, and must not hide them.
func flattenUIATree(root uiaNode, vs Rect) []Rect {
	var out []Rect
	var walk func(n uiaNode, clip Rect)
	walk = func(n uiaNode, clip Rect) {
		vis := n.rect.Intersect(clip)
		if !n.offscreen && vis.Dx() >= 4 && vis.Dy() >= 4 {
			out = append(out, vis.Add(-vs.Left, -vs.Top))
		}
		if !n.rect.Empty() && (n.scrollable || n.ctrlType == uiaTypeDocument || n.ctrlType == uiaTypeWindow || n.ctrlType == uiaTypePane) {
			clip = clip.Intersect(n.rect)
		}
		for _, c := range n.children {
			walk(c, clip)
		}
	}
	walk(root, vs)
	return out
}

// chainFromRects returns the rects containing (x, y), smallest first, folding rects that
// differ by at most 2px per edge so each scroll step reaches a visibly larger element.
func chainFromRects(rects []Rect, x, y int) []Rect {
	var hits []Rect
	for _, r := range rects {
		if r.Contains(x, y) {
			hits = append(hits, r)
		}
	}
	slices.SortStableFunc(hits, func(a, b Rect) int { return a.area() - b.area() })
	out := hits[:0]
	for _, r := range hits {
		if len(out) > 0 && nearlySameRect(out[len(out)-1], r, 2) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func nearlySameRect(a, b Rect, tol int) bool {
	return abs(a.Left-b.Left) <= tol && abs(a.Top-b.Top) <= tol &&
		abs(a.Right-b.Right) <= tol && abs(a.Bottom-b.Bottom) <= tol
}
