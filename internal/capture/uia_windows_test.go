package capture

import (
	"runtime"
	"testing"
	"time"
	"unsafe"

	"github.com/tailscale/win"
	"golang.org/x/sys/windows"
)

const uiaTypeGroup, uiaTypeButton = 50026, 50000

// Web pages expose wrappers whose boxes do not contain their children (absolute
// positioning, virtual lists), scroll content past the viewport, and Chrome adds a
// childless full-window pane; the flattened snapshot must still find the deep element
// and never let hidden content claim visible screen area.
func TestFlattenUIATreeWebLayouts(t *testing.T) {
	vs := Rect{-1920, 0, 1920, 1080} // secondary monitor left of the primary
	button := Rect{200, 320, 300, 360}
	root := uiaNode{rect: Rect{80, 20, 920, 720}, ctrlType: uiaTypeWindow, children: []uiaNode{
		{rect: Rect{90, 30, 910, 710}, ctrlType: uiaTypePane}, // Chrome's "Intermediate D3D Window"
		{rect: Rect{100, 100, 900, 700}, ctrlType: uiaTypeDocument, scrollable: true, children: []uiaNode{
			{rect: Rect{100, 250, 900, 280}, ctrlType: uiaTypeGroup, children: []uiaNode{ // wrapper box not containing its child
				{rect: button, ctrlType: uiaTypeButton},
			}},
			{rect: Rect{100, 40, 900, 160}, ctrlType: uiaTypeGroup}, // half scrolled above the viewport
			{rect: Rect{100, -500, 900, -400}, ctrlType: uiaTypeGroup, offscreen: true, // scrolled away
				children: []uiaNode{{rect: Rect{120, 400, 200, 440}, ctrlType: uiaTypeButton}}},
		}},
	}}
	rects := flattenUIATree(root, vs)
	client := func(r Rect) Rect { return r.Add(-vs.Left, -vs.Top) }

	chain := chainFromRects(rects, 250-vs.Left, 340-vs.Top)
	if len(chain) == 0 || chain[0] != client(button) {
		t.Fatalf("deepest element at the button = %v, want %v (chain %v)", chain, client(button), chain)
	}
	for _, r := range chainFromRects(rects, 500-vs.Left, 60-vs.Top) {
		if r.Top == client(Rect{0, 100, 0, 0}).Top {
			t.Fatalf("content scrolled above the viewport claims the toolbar point: %v", r)
		}
	}
	if chain := chainFromRects(rects, 150-vs.Left, 130-vs.Top); len(chain) == 0 || chain[0] != client(Rect{100, 100, 900, 160}) {
		t.Fatalf("half-scrolled group should be clipped to the viewport, chain %v", chain)
	}
	// The offscreen group is skipped, but its visible (mis-flagged parent) child is kept.
	if chain := chainFromRects(rects, 150-vs.Left, 420-vs.Top); len(chain) == 0 || chain[0] != client(Rect{120, 400, 200, 440}) {
		t.Fatalf("child of an offscreen group lost, chain %v", chain)
	}
	for _, r := range rects {
		if r == client(Rect{100, 100, 900, 100}) || r.Dy() < 4 {
			t.Fatalf("degenerate or offscreen rect kept: %v", r)
		}
	}
}

func TestChainFromRectsFoldsNearDuplicates(t *testing.T) {
	rects := []Rect{{0, 0, 200, 200}, {0, 0, 101, 101}, {0, 0, 100, 100}, {300, 300, 400, 400}}
	got := chainFromRects(rects, 50, 50)
	want := []Rect{{0, 0, 100, 100}, {0, 0, 200, 200}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("chain = %v, want %v", got, want)
	}
}

// pumpUntil dispatches this thread's messages (UIA's Win32 proxies send WM_GETOBJECT to
// the window thread) until done reports true or the deadline passes.
func pumpUntil(t *testing.T, timeout time.Duration, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var msg win.MSG
	for !done() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for UIA")
		}
		for win.PeekMessage(&msg, 0, 0, 0, win.PM_REMOVE) {
			win.TranslateMessage(&msg)
			win.DispatchMessage(&msg)
		}
		time.Sleep(time.Millisecond)
	}
}

// Mirrors Chrome's window: a childless pane slightly smaller than the window covers the
// whole client area, so it wins on area over the sibling that holds the real content.
func TestUIAProbeFindsControlPastChildlessCoverPane(t *testing.T) {
	requireUITests(t)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	top := showProbeWindow(t, Rect{Left: 40, Top: 40, Right: 360, Bottom: 260})
	cls, err := probeClass()
	if err != nil {
		t.Fatal(err)
	}
	inst := win.GetModuleHandle(nil)
	child := func(class *uint16, parent win.HWND, style uint32, x, y, w, h int32) win.HWND {
		hwnd := win.CreateWindowEx(0, class, nil, win.WS_CHILD|win.WS_VISIBLE|style, x, y, w, h, parent, 0, inst, nil)
		if hwnd == 0 {
			t.Fatalf("CreateWindowEx child: %v", windows.GetLastError())
		}
		return hwnd
	}
	btnCls, _ := windows.UTF16PtrFromString("BUTTON")
	panel := child(cls, top, 0, 0, 0, 320, 220)
	btn := child(btnCls, panel, win.BS_PUSHBUTTON, 100, 80, 120, 40)
	child(cls, top, 0, 0, 0, 319, 219) // created last: first in z-order, like the D3D pane
	var br win.RECT
	win.GetWindowRect(btn, &br)
	sx, sy := int(br.Left+br.Right)/2, int(br.Top+br.Bottom)/2

	vs := VirtualScreen()
	want := Rect{int(br.Left), int(br.Top), int(br.Right), int(br.Bottom)}.Add(-vs.Left, -vs.Top)
	p := newUIAProbe(vs)
	defer p.close()

	// Per-hover walk, run off this thread so the window can answer WM_GETOBJECT.
	walkDone := make(chan []Rect, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED)
		defer windows.CoUninitialize()
		uia := newUIAutomation()
		if uia == nil {
			walkDone <- nil
			return
		}
		defer uia.release()
		var walker *uiaObj
		uia.call(uiaSlotGetControlViewWalker, uintptr(unsafe.Pointer(&walker)))
		defer walker.release()
		walkDone <- p.collectInWindow(uia, walker, uintptr(top), sx, sy, Rect{0, 0, vs.Dx(), vs.Dy()})
	}()
	var walked []Rect
	pumpUntil(t, 10*time.Second, func() bool {
		select {
		case walked = <-walkDone:
			return true
		default:
			return false
		}
	})
	if len(walked) == 0 || walked[0] != want {
		t.Fatalf("walk: smallest rect %v, want the button %v", walked, want)
	}

	// Subtree snapshot through the probe worker, answered locally afterwards.
	p.requestAsync(sx, sy, uintptr(top), 0, 0)
	pumpUntil(t, 10*time.Second, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.trees[uintptr(top)] != nil
	})
	p.mu.Lock()
	failed := p.trees[uintptr(top)].failed
	p.mu.Unlock()
	if failed {
		t.Fatal("subtree snapshot failed")
	}
	chain, fresh := p.lookup(uintptr(top), sx, sy)
	if !fresh || len(chain) == 0 || chain[0] != want {
		t.Fatalf("snapshot lookup: fresh=%v chain %v, want the button %v first", fresh, chain, want)
	}
}

// A slow app (a huge tree, or one hanging until the UIA timeout) keeps the snapshot
// worker busy; a hover over another window must still get the quick walk right away.
func TestUIAProbeSlowTreeDoesNotStallOtherHovers(t *testing.T) {
	requireUITests(t)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	const slowHWND = 0x5104
	started := make(chan struct{})
	release := make(chan struct{})
	p := startUIAProbe(VirtualScreen(), func(_, _ *uiaObj, hwnd uintptr) (uiaNode, bool) {
		if hwnd == slowHWND {
			close(started)
			<-release
		}
		return uiaNode{}, false
	})
	defer p.close()
	defer close(release)

	target := showProbeWindow(t, Rect{Left: 40, Top: 40, Right: 200, Bottom: 140})
	p.prefetch(slowHWND)
	<-started

	hoverAt := time.Now()
	p.requestAsync(120, 90, uintptr(target), 0, 0)
	pumpUntil(t, 5*time.Second, func() bool {
		rects, fresh := p.lookup(uintptr(target), 120, 90)
		return fresh && len(rects) > 0
	})
	if d := time.Since(hoverAt); d > 500*time.Millisecond {
		t.Fatalf("hover answered after %v while another window's tree was being fetched", d)
	}
}
