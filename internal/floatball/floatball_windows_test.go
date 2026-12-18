//go:build windows

package floatball

import (
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/winapi"
)

func TestMain(m *testing.M) {
	if os.Getenv("SNIPGLYPH_UI_TESTS") == "" {
		os.Exit(m.Run())
	}
	// Keep the ball and its wheel on a hidden desktop, away from the user's screen and pointer.
	// SNIPGLYPH_UI_TESTS_VISIBLE=1 shows them.
	if os.Getenv("SNIPGLYPH_UI_TESTS_VISIBLE") == "" {
		if err := host.UsePrivateDesktop(); err != nil {
			panic(err)
		}
	}
	if err := host.Init(); err != nil {
		panic(err)
	}
	code := 0
	go func() {
		code = m.Run()
		host.Exit(code)
	}()
	host.Run()
	host.Shutdown()
	os.Exit(code)
}

func TestMonitorExitsOnHideAndRestartsOnReShow(t *testing.T) {
	c := NewController(DefaultConfig(), Callbacks{})
	defer close(c.stopCh)

	c.mu.Lock()
	c.shown = true
	c.ensureMonitorLocked()
	running1 := c.monitorRunning
	c.mu.Unlock()
	if !running1 {
		t.Fatalf("expected monitorRunning=true on initial show")
	}

	// Simulate Hide(): c.shown becomes false and monitor exits cleanly on next tick (since c.win == nil).
	c.mu.Lock()
	c.shown = false
	c.mu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		r := c.monitorRunning
		c.mu.Unlock()
		if !r {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	c.mu.Lock()
	if c.monitorRunning {
		c.mu.Unlock()
		t.Fatalf("expected idleMonitorLoop to exit when hidden")
	}
	// Simulate re-show on existing window branch: ensureMonitorLocked MUST restart idleMonitorLoop.
	c.shown = true
	c.ensureMonitorLocked()
	restarted := c.monitorRunning
	c.mu.Unlock()
	if !restarted {
		t.Fatalf("expected ensureMonitorLocked to restart idleMonitorLoop on re-show")
	}
}

func requireUITests(t *testing.T) {
	if os.Getenv("SNIPGLYPH_UI_TESTS") == "" {
		t.Skip("set SNIPGLYPH_UI_TESTS=1 to run GPU UI window tests")
	}
}

var procGetWindow = winapi.User32.NewProc("GetWindow")

// above reports whether hwnd a is in front of hwnd b in the z-order.
func above(a, b uintptr) bool {
	const gwHwndPrev = 3
	for w, _, _ := procGetWindow.Call(b, gwHwndPrev); w != 0; w, _, _ = procGetWindow.Call(w, gwHwndPrev) {
		if w == a {
			return true
		}
	}
	return false
}

func windowAt(pt image.Point) uintptr {
	h, _, _ := winapi.WindowFromPoint.Call(uintptr(uint32(pt.X)) | uintptr(uint32(pt.Y))<<32)
	return h
}

func snap(t *testing.T, w *host.Window, name string) {
	dir := os.Getenv("SNAP_DIR")
	if dir == "" || w == nil {
		return
	}
	_ = os.MkdirAll(dir, 0o755)
	img, err := w.CaptureGPU()
	if err != nil {
		t.Logf("capture %s: %v", name, err)
		return
	}
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		return
	}
	defer f.Close()
	_ = png.Encode(f, img)
}

// snapComposite draws windows (bottom first) where they sit on screen, over gray, into SNAP_DIR.
func snapComposite(t *testing.T, name string, top *host.Window, below ...*host.Window) {
	dir := os.Getenv("SNAP_DIR")
	if dir == "" {
		return
	}
	wins := append(slices.Clone(below), top)
	var area image.Rectangle
	for _, w := range wins {
		area = area.Union(w.BoundsPx())
	}
	area = area.Inset(-16)
	out := image.NewRGBA(image.Rect(0, 0, area.Dx(), area.Dy()))
	draw.Draw(out, out.Bounds(), image.NewUniform(color.RGBA{128, 128, 132, 255}), image.Point{}, draw.Src)
	for _, w := range wins {
		img, err := w.CaptureGPU()
		if err != nil {
			t.Logf("capture: %v", err)
			return
		}
		// Captures clear to opaque black where the window is see-through: key it out.
		o := w.BoundsPx().Min.Sub(area.Min)
		for y := range img.Bounds().Dy() {
			for x := range img.Bounds().Dx() {
				if p := img.RGBAAt(x, y); p.R|p.G|p.B != 0 {
					out.SetRGBA(o.X+x, o.Y+y, p)
				}
			}
		}
	}
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		return
	}
	defer f.Close()
	_ = png.Encode(f, out)
}

// beyond returns the point dist px from the ball's center through the middle of slice i.
func beyond(l WheelLayout, i int, dist float64) image.Point {
	x, y := polar(l.Center, dist, l.SliceMid(i))
	return image.Pt(int(x), int(y))
}

// startBall shows an enabled ball docked at the right edge and returns it with the tools it ran.
func startBall(t *testing.T, cfg Config) (*Controller, chan string) {
	c, ran, _ := startBallDrops(t, cfg)
	return c, ran
}

type dropped struct {
	paths  []string
	action string
}

func startBallDrops(t *testing.T, cfg Config) (*Controller, chan string, chan dropped) {
	t.Helper()
	ran := make(chan string, 8)
	drops := make(chan dropped, 8)
	cfg.Enabled = true
	cfg.X, cfg.Y = -1, 300
	cfg.IdleDelaySec = 60
	cfg.HideInFullscreen = false // a full-screen window elsewhere must not hide the ball under test
	c := NewController(cfg, Callbacks{
		OnAction:    func(id string) { ran <- id },
		OnDropFiles: func(paths []string, act string) { drops <- dropped{paths, act} },
		Shortcut: func(id string) string {
			if id == ToolCapture {
				return "Ctrl+F1"
			}
			return ""
		},
	})
	if err := c.Show(); err != nil {
		t.Fatalf("Show: %v", err)
	}
	t.Cleanup(func() {
		c.Close()
		widget.HidePopupTooltip()
	})
	time.Sleep(300 * time.Millisecond)
	return c, ran, drops
}

// hoverBall rests the pointer on the ball until the wheel opens.
func hoverBall(t *testing.T, c *Controller) {
	t.Helper()
	var ball image.Rectangle
	host.Do(func() { ball = c.win.BoundsPx() })
	center := image.Pt((ball.Min.X+ball.Max.X)/2, (ball.Min.Y+ball.Max.Y)/2)
	host.SetVirtualCursorPos(center)
	host.Do(func() { c.handleEvent(host.Event{Kind: host.EventMouseMove, X: 22, Y: 22}) })
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		open := false
		host.Do(func() { open = c.wheelOpen })
		if open {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the wheel did not open while the pointer rested on the ball")
}

func TestWheelOpensOnHoverAndLetsClicksAroundIt(t *testing.T) {
	requireUITests(t)
	c, _ := startBall(t, DefaultConfig())
	hoverBall(t, c)
	time.Sleep(250 * time.Millisecond) // let the buttons pop in
	type result struct {
		ids                  []string
		inFront, onButton    bool
		cornerOwner, center  uintptr
		gapOwner, ballHandle uintptr
		wheelHandle          uintptr
	}
	var r result
	host.Do(func() {
		snap(t, c.wheel, "floatball_wheel.png")
		snapComposite(t, "floatball_wheel_composite.png", c.wheel, c.win)
		b := c.win.BoundsPx()
		r.cornerOwner = windowAt(b.Min.Add(image.Pt(2, 2)))
		r.center = windowAt(image.Pt((b.Min.X+b.Max.X)/2, (b.Min.Y+b.Max.Y)/2))
		r.ids = append(r.ids, c.wheelIDs...)
		r.wheelHandle, r.ballHandle = c.wheel.HWND(), c.win.HWND()
		r.inFront = above(r.wheelHandle, r.ballHandle)
		mid := c.layout.Slots[len(c.layout.Slots)/2]
		r.onButton = windowAt(mid) == r.wheelHandle
		// Just past the ring, in the window's square but outside the ring.
		r.gapOwner = windowAt(beyond(c.layout, 2, c.layout.OuterEdge()+14))
	})
	want := []string{ToolCapture, ToolPin, ToolLongShot, ToolRecord, moreID}
	if len(r.ids) != len(want) {
		t.Fatalf("wheel buttons %v, want %v", r.ids, want)
	}
	for i := range want {
		if r.ids[i] != want[i] {
			t.Fatalf("wheel buttons %v, want %v", r.ids, want)
		}
	}
	if r.center != r.ballHandle {
		t.Error("the middle of the ball does not take clicks")
	}
	if r.cornerOwner == r.ballHandle {
		t.Error("the ball's square corners take clicks; want a round ball")
	}
	if !r.inFront {
		t.Error("the wheel opens behind the ball")
	}
	if !r.onButton {
		t.Error("a wheel button does not take the click on it")
	}
	if r.gapOwner == r.wheelHandle {
		t.Error("the space just past the ring belongs to the wheel; clicks there should reach the window below")
	}

	// Away from the ball and the wheel, it closes after a moment.
	var ball image.Rectangle
	host.Do(func() { ball = c.win.BoundsPx() })
	host.SetVirtualCursorPos(image.Pt(ball.Min.X-600, ball.Min.Y+400))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		open := true
		host.Do(func() { open = c.wheelOpen })
		if !open {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Error("the wheel stayed open after the pointer left it")
}

func TestClickingAWheelButtonRunsItsTool(t *testing.T) {
	requireUITests(t)
	c, ran := startBall(t, DefaultConfig())
	hoverBall(t, c)
	host.Do(func() {
		s := c.layout.Slots[2] // long shot
		o := c.wheel.BoundsPx().Min
		sc := float32(c.wheel.DPI()) / 96
		ev := host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: float32(s.X-o.X) / sc, Y: float32(s.Y-o.Y) / sc}
		c.handleWheelEvent(ev)
	})
	select {
	case id := <-ran:
		if id != ToolLongShot {
			t.Errorf("ran %q, want %q", id, ToolLongShot)
		}
	case <-time.After(time.Second):
		t.Fatal("clicking a wheel button ran nothing")
	}
	open := true
	host.Do(func() { open = c.wheelOpen })
	if open {
		t.Error("the wheel stayed open after running a tool")
	}
}

// Files dragged onto the ball open the drop wheel; released on one of its buttons they go to
// that action, on the ball to the default one, and between the buttons nowhere.
func TestDraggingFilesOntoTheBallOpensTheDropWheel(t *testing.T) {
	requireUITests(t)
	c, _, drops := startBallDrops(t, DefaultConfig())
	host.SetVirtualCursorPos(image.Pt(-10000, -10000)) // off the ball: no hover wheel
	var center, editor, gap image.Point
	var registered int
	var enterOK, wheelDrop, overEditor, overGap, dropped bool
	var ids []string
	var hot int
	host.Do(func() {
		b := c.win.BoundsPx()
		center = image.Pt((b.Min.X+b.Max.X)/2, (b.Min.Y+b.Max.Y)/2)
		enterOK = c.dragEnter(true, center)
		wheelDrop = c.wheelOpen && c.wheelLevel == levelDrop
		ids = append(ids, c.wheelIDs...)
		registered = len(c.dropHwnds)
		editor = c.layout.Slots[1]
		gap = beyond(c.layout, 1, c.layout.OuterEdge()+30)
		overEditor = c.dragOver(editor)
		hot = c.wheelHot
		overGap = c.dragOver(gap)
		dropped = c.dropFiles([]string{`C:\a.png`}, editor)
	})
	if registered != 2 {
		t.Errorf("%d windows take file drops, want the ball and its wheel", registered)
	}
	if !enterOK || !wheelDrop {
		t.Fatalf("dragging files onto the ball: accepted=%v drop wheel=%v, want both", enterOK, wheelDrop)
	}
	if len(ids) != len(dropActions) || ids[1] != DropActionEditor {
		t.Errorf("drop wheel %v, want %v", ids, dropActions)
	}
	if !overEditor || hot != 1 {
		t.Errorf("over the editor button: accepted=%v hot=%d, want it accepted and highlighted", overEditor, hot)
	}
	if overGap {
		t.Error("files are accepted past the ring")
	}
	if !dropped {
		t.Error("dropping on the editor button was refused")
	}
	select {
	case d := <-drops:
		if d.action != DropActionEditor || len(d.paths) != 1 {
			t.Errorf("dropped %v to %q, want one file to %q", d.paths, d.action, DropActionEditor)
		}
	case <-time.After(time.Second):
		t.Fatal("dropping on the editor button ran nothing")
	}

	// On the ball itself, the default action; a drag without files is refused.
	var onBall, noFiles, openWithoutFiles bool
	host.Do(func() {
		c.dragEnter(true, center)
		onBall = c.dropFiles([]string{`C:\b.png`}, center)
		noFiles = c.dragEnter(false, center)
		openWithoutFiles = c.wheelOpen
	})
	if !onBall {
		t.Error("dropping on the ball was refused")
	} else if d := <-drops; d.action != DefaultConfig().EffectiveDropAction() {
		t.Errorf("dropping on the ball ran %q, want the default %q", d.action, DefaultConfig().EffectiveDropAction())
	}
	if noFiles || openWithoutFiles {
		t.Error("a drag without files opened the drop wheel")
	}

	// Moving from the ball to the wheel leaves one and enters the other: the wheel stays.
	host.Do(func() {
		c.dragEnter(true, center)
		c.dragLeave()
		c.dragEnter(true, editor)
	})
	time.Sleep(wheelLinger + 200*time.Millisecond)
	var stayed bool
	host.Do(func() { stayed = c.wheelOpen; c.dragLeave() })
	if !stayed {
		t.Error("the drop wheel closed while the drag moved from the ball onto it")
	}
	time.Sleep(wheelLinger + 200*time.Millisecond)
	var open bool
	host.Do(func() { open = c.wheelOpen })
	if open {
		t.Error("the drop wheel stayed open after the drag left")
	}
}

// The COM side of the drop target: a real shell data object for a real file goes through the
// IDropTarget methods OLE calls, and the file reaches the action it is released on.
func TestDropTargetTakesShellFiles(t *testing.T) {
	requireUITests(t)
	c, _, drops := startBallDrops(t, DefaultConfig())
	host.SetVirtualCursorPos(image.Pt(-10000, -10000))
	path := filepath.Join(t.TempDir(), "shot.png")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	var (
		shParse  = winapi.Shell32.NewProc("SHParseDisplayName")
		shBind   = winapi.Shell32.NewProc("SHBindToParent")
		taskFree = winapi.Ole32.NewProc("CoTaskMemFree")
	)
	iidDataObject := windows.GUID{Data1: 0x0000010E, Data4: [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidShellFolder := windows.GUID{Data1: 0x000214E6, Data4: [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	type result struct {
		enter, over, drop uint32
		hot               int
		err               string
	}
	var r result
	host.Do(func() {
		p16, _ := windows.UTF16PtrFromString(path)
		var pidl uintptr
		if hr, _, _ := shParse.Call(uintptr(unsafe.Pointer(p16)), 0, uintptr(unsafe.Pointer(&pidl)), 0, 0); int32(hr) < 0 {
			r.err = "SHParseDisplayName failed"
			return
		}
		defer taskFree.Call(pidl)
		// The data object Explorer hands a drag: the parent folder's, for the file's child ID.
		var folder, child uintptr
		if hr, _, _ := shBind.Call(pidl, uintptr(unsafe.Pointer(&iidShellFolder)), uintptr(unsafe.Pointer(&folder)), uintptr(unsafe.Pointer(&child))); int32(hr) < 0 || folder == 0 {
			r.err = "SHBindToParent failed"
			return
		}
		defer comCall(folder, 2) // Release
		var data uintptr
		const getUIObjectOf = 10
		if hr := comCall(folder, getUIObjectOf, 0, 1, uintptr(unsafe.Pointer(&child)), uintptr(unsafe.Pointer(&iidDataObject)), 0, uintptr(unsafe.Pointer(&data))); int32(hr) < 0 || data == 0 {
			r.err = "IShellFolder::GetUIObjectOf failed"
			return
		}
		defer comCall(data, 2) // Release
		pack := func(p image.Point) uintptr { return uintptr(uint32(int32(p.X))) | uintptr(uint32(int32(p.Y)))<<32 }
		b := c.win.BoundsPx()
		center := image.Pt((b.Min.X+b.Max.X)/2, (b.Min.Y+b.Max.Y)/2)
		const allowed = dropEffectCopy | 2 | dropEffectLink
		r.enter = allowed
		comCall(c.dropObj, 3, data, 0, pack(center), uintptr(unsafe.Pointer(&r.enter)))
		if c.wheelLevel != levelDrop {
			r.err = "DragEnter did not open the drop wheel"
			return
		}
		editor := c.layout.Slots[1]
		r.over = allowed
		comCall(c.dropObj, 4, 0, pack(editor), uintptr(unsafe.Pointer(&r.over)))
		r.hot = c.wheelHot
		r.drop = allowed
		comCall(c.dropObj, 6, data, 0, pack(editor), uintptr(unsafe.Pointer(&r.drop)))
	})
	if r.err != "" {
		t.Fatal(r.err)
	}
	if r.enter != dropEffectCopy || r.over != dropEffectCopy || r.drop != dropEffectCopy {
		t.Errorf("effects enter=%d over=%d drop=%d, want copy (%d) throughout", r.enter, r.over, r.drop, dropEffectCopy)
	}
	if r.hot != 1 {
		t.Errorf("DragOver the editor button highlighted %d, want 1", r.hot)
	}
	select {
	case d := <-drops:
		if d.action != DropActionEditor || len(d.paths) != 1 || !strings.EqualFold(d.paths[0], path) {
			t.Errorf("dropped %v to %q, want [%s] to %q", d.paths, d.action, path, DropActionEditor)
		}
	case <-time.After(time.Second):
		t.Fatal("the drop ran nothing")
	}
}

func click(c *Controller, button host.MouseButton) {
	c.handleEvent(host.Event{Kind: host.EventMouseDown, Button: button, X: 22, Y: 22})
	c.handleEvent(host.Event{Kind: host.EventMouseUp, Button: button, X: 22, Y: 22})
}

func ballCenter(c *Controller) image.Point {
	b := c.win.BoundsPx()
	return image.Pt((b.Min.X+b.Max.X)/2, (b.Min.Y+b.Max.Y)/2)
}

// A right-click turns the wheel into the floating ball's settings, and from there into the
// drop actions; picking one saves it, and further right-clicks step back.
func TestRightClickOpensTheSettingsWheel(t *testing.T) {
	requireUITests(t)
	c, _ := startBall(t, DefaultConfig())
	saved := make(chan Config, 4)
	var level, levelAgain, pickLevel, backLevel int
	var ids, pickIDs []string
	var openAfterPick bool
	host.Do(func() {
		c.cb.OnConfigChange = func(cfg Config) { saved <- cfg }
		c.cb.OnCustomize = func() {}
		host.SetVirtualCursorPos(ballCenter(c)) // on the ball: the wheel stays open
		click(c, host.ButtonRight)
		level, ids = c.wheelLevel, slices.Clone(c.wheelIDs)
	})
	time.Sleep(250 * time.Millisecond)
	host.Do(func() {
		snapComposite(t, "floatball_settings_wheel.png", c.wheel, c.win)
		click(c, host.ButtonRight)
		levelAgain = c.wheelLevel
		click(c, host.ButtonRight)
		c.activate(slices.Index(c.wheelIDs, setDropPick))
		pickLevel, pickIDs = c.wheelLevel, slices.Clone(c.wheelIDs)
		click(c, host.ButtonRight)
		backLevel = c.wheelLevel
		c.activate(slices.Index(c.wheelIDs, setDropPick))
	})
	time.Sleep(250 * time.Millisecond)
	host.Do(func() {
		snapComposite(t, "floatball_droppick_wheel.png", c.wheel, c.win)
		c.activate(slices.Index(c.wheelIDs, DropActionStitch))
		openAfterPick = c.wheelOpen
	})
	if level != levelSettings || !slices.Equal(ids, settingsSlices) {
		t.Errorf("right-click: level %d with %v, want the settings %v", level, ids, settingsSlices)
	}
	if levelAgain != levelTools {
		t.Errorf("a second right-click: level %d, want back to the tools", levelAgain)
	}
	if pickLevel != levelDropPick || !slices.Equal(pickIDs, dropActions) {
		t.Errorf("drop action slice: level %d with %v, want the drop actions", pickLevel, pickIDs)
	}
	if backLevel != levelSettings {
		t.Errorf("right-click among the drop actions: level %d, want back to the settings", backLevel)
	}
	if openAfterPick {
		t.Error("the wheel stayed open after a drop action was picked")
	}
	select {
	case cfg := <-saved:
		if cfg.EffectiveDropAction() != DropActionStitch {
			t.Errorf("saved drop action %q, want %q", cfg.DropAction, DropActionStitch)
		}
	case <-time.After(time.Second):
		t.Error("picking a drop action saved nothing")
	}
}

// A ball without a quick action opens the wheel both when the pointer rests on it and on a
// click, which leaves an open wheel be and brings another level back to the tools; it runs no
// tool. It looks like a plain touch button rather than an accent disc. Balls start this way.
func TestBallWithoutQuickActionOpensTheWheel(t *testing.T) {
	requireUITests(t)
	c, ran := startBall(t, DefaultConfig())
	host.Do(func() {
		snapComposite(t, "floatball_ball_plain.png", c.win)
		host.SetVirtualCursorPos(ballCenter(c))
		c.handleEvent(host.Event{Kind: host.EventMouseMove, X: 22, Y: 22})
	})
	time.Sleep(wheelDwell + 300*time.Millisecond)
	var hoverOpened, clickKept, clickOpened bool
	var level, back = -1, -1
	host.Do(func() {
		hoverOpened = c.wheelOpen
		click(c, host.ButtonLeft)
		clickKept, level = c.wheelOpen, c.wheelLevel
		c.openLevel(levelSettings)
		click(c, host.ButtonLeft)
		back = c.wheelLevel
		c.closeWheel()
		click(c, host.ButtonLeft)
		clickOpened = c.wheelOpen
	})
	if !hoverOpened {
		t.Error("resting on a ball without a quick action did not open the wheel")
	}
	if !clickKept || level != levelTools {
		t.Errorf("a click on the open wheel: open=%v level=%d, want the tools wheel kept open", clickKept, level)
	}
	if back != levelTools {
		t.Errorf("a click on the settings level went to level %d, want the tools", back)
	}
	if !clickOpened {
		t.Error("a click did not open the wheel")
	}
	select {
	case id := <-ran:
		t.Errorf("a click ran %q; a ball without a quick action should only open the wheel", id)
	default:
	}
}

// A ball given a quick action runs it on a click, and shows its icon.
func TestClickingTheBallRunsItsQuickAction(t *testing.T) {
	requireUITests(t)
	cfg := DefaultConfig()
	cfg.CenterAction = ToolOCR
	c, ran := startBall(t, cfg)
	var opened bool
	host.Do(func() {
		snapComposite(t, "floatball_ball_ocr.png", c.win)
		host.SetVirtualCursorPos(ballCenter(c))
		click(c, host.ButtonLeft)
		opened = c.wheelOpen
	})
	select {
	case id := <-ran:
		if id != ToolOCR {
			t.Errorf("a click ran %q, want %q", id, ToolOCR)
		}
	case <-time.After(2 * time.Second):
		t.Error("a click on the ball ran nothing")
	}
	if opened {
		t.Error("a click that ran the quick action opened the wheel too")
	}
}

var procFindWindowW = winapi.User32.NewProc("FindWindowW")
var procGetWindowRgnBox = winapi.User32.NewProc("GetWindowRgnBox")

// Moved onto a monitor with another DPI, the ball's window grows; its round clip grows with it
// rather than cutting the ball short.
func TestBallReclipsOnDPIChange(t *testing.T) {
	requireUITests(t)
	c, _ := startBall(t, DefaultConfig())
	var box image.Rectangle
	var sz int
	host.Do(func() {
		b := c.win.BoundsPx()
		sz = b.Dx() * 3 / 2
		c.win.SetBoundsPx(b.Min.X, b.Min.Y, sz, sz) // as WM_DPICHANGED does before telling it
		c.handleEvent(host.Event{Kind: host.EventDPIChange})
		var r [4]int32
		procGetWindowRgnBox.Call(c.win.HWND(), uintptr(unsafe.Pointer(&r)))
		box = image.Rect(int(r[0]), int(r[1]), int(r[2]), int(r[3]))
	})
	if box.Dx() < sz-1 || box.Dy() < sz-1 {
		t.Errorf("the clip after a DPI change spans %v, want the whole %dx%d window", box, sz, sz)
	}
}

// Closed, the wheel keeps drawing itself as it was while it fades out, so a frame redrawn then
// (one is while its slices still pop in) does not blank it at once.
func TestClosingWheelKeepsDrawingWhileItFades(t *testing.T) {
	requireUITests(t)
	c, _ := startBall(t, DefaultConfig())
	host.Do(func() {
		host.SetVirtualCursorPos(ballCenter(c))
		c.openLevel(levelSettings)
	})
	time.Sleep(wheelPopDur + wheelPopSpread + 100*time.Millisecond)
	var lit int
	var capErr error
	host.Do(func() {
		c.closeWheel()
		img, err := c.wheel.CaptureGPU()
		if err != nil {
			capErr = err
			return
		}
		for y := range img.Bounds().Dy() {
			for x := range img.Bounds().Dx() {
				if p := img.RGBAAt(x, y); p.R|p.G|p.B != 0 {
					lit++
				}
			}
		}
	})
	if capErr != nil {
		t.Fatal(capErr)
	}
	if lit == 0 {
		t.Error("the wheel drew nothing once closed, so a redraw during its fade-out blanks it")
	}
}

// More opens as a level of the wheel, like the right-click ones: its tools on rings round the
// ball; their tooltips show in front of the wheel and clear of it; a right-click goes back.
func TestMoreOpensAsAWheelLevel(t *testing.T) {
	requireUITests(t)
	c, ran := startBall(t, DefaultConfig())
	_, more := DefaultConfig().VisibleButtons()
	// The tooltip window already exists, made before the wheel window, as after any earlier
	// hover: newer windows start in front of it.
	title, _ := windows.UTF16PtrFromString("SnipGlyph Tooltip")
	widget.ShowPopupTooltip(image.Rect(10, 10, 20, 20), "x", "")
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		var h uintptr
		host.Do(func() { h, _, _ = procFindWindowW.Call(0, uintptr(unsafe.Pointer(title))) })
		if h != 0 {
			break
		}
	}
	widget.HidePopupTooltip()
	host.Do(func() {
		if c.wheel != nil {
			c.wheel.Close() // made again, after the tooltip
			c.wheel = nil
		}
	})
	var level, rings, back int
	var ids []string
	host.Do(func() {
		host.SetVirtualCursorPos(ballCenter(c))
		c.openLevel(levelTools)
		c.activate(slices.Index(c.wheelIDs, moreID))
		level, ids, rings = c.wheelLevel, slices.Clone(c.wheelIDs), len(c.layout.Rings)
		host.SetVirtualCursorPos(c.layout.Slots[len(c.wheelIDs)-1]) // on an outer slice: the pointer tracking highlights it
	})
	// Wait out the pop-in and the tooltip's show delay.
	var tip, wheel uintptr
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		visible := uintptr(0)
		host.Do(func() {
			tip, _, _ = procFindWindowW.Call(0, uintptr(unsafe.Pointer(title)))
			visible, _, _ = winapi.IsWindowVisible.Call(tip)
		})
		if tip != 0 && visible != 0 {
			break
		}
	}
	time.Sleep(wheelPopDur + wheelPopSpread) // the pop-in, for the snapshot
	var tipRect, wheelBox image.Rectangle
	var onRing bool
	var tipVisible, inFront bool
	host.Do(func() {
		snapComposite(t, "floatball_more_wheel.png", c.wheel, c.win)
		wheel = c.wheel.HWND()
		v, _, _ := winapi.IsWindowVisible.Call(tip)
		tipVisible, inFront = v != 0, above(tip, wheel)
		var r struct{ L, T, R, B int32 }
		winapi.GetWindowRect.Call(tip, uintptr(unsafe.Pointer(&r)))
		tipRect = image.Rect(int(r.L), int(r.T), int(r.R), int(r.B))
		wheelBox = c.layout.Bounds()
		for y := tipRect.Min.Y; y < tipRect.Max.Y && !onRing; y += 2 {
			for x := tipRect.Min.X; x < tipRect.Max.X; x += 2 {
				if c.layout.SlotAt(image.Pt(x, y)) >= 0 {
					onRing = true
					break
				}
			}
		}
		click(c, host.ButtonRight)
		back = c.wheelLevel
		c.activate(slices.Index(c.wheelIDs, moreID))
		c.activate(0)
	})
	if level != levelMore || !slices.Equal(ids, more) {
		t.Fatalf("More: level %d with %v, want the More tools %v", level, ids, more)
	}
	if rings < 2 {
		t.Errorf("%d More tools on %d ring; want them on rings round the ball", len(ids), rings)
	}
	if tip == 0 {
		t.Fatal("no tooltip window")
	}
	if !tipVisible {
		t.Fatal("hovering a More slice showed no tooltip")
	}
	if !inFront {
		t.Error("the tooltip is behind the wheel")
	}
	if onRing {
		t.Errorf("the tooltip %v covers the wheel %v", tipRect, wheelBox)
	}
	if back != levelTools {
		t.Errorf("right-click in More: level %d, want back to the tools", back)
	}
	select {
	case id := <-ran:
		if id != more[0] {
			t.Errorf("a More slice ran %q, want %q", id, more[0])
		}
	case <-time.After(time.Second):
		t.Error("a More slice ran nothing")
	}
}
