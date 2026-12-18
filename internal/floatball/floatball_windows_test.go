//go:build windows

package floatball

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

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

// startBall shows an enabled ball docked at the right edge and returns it with the tools it ran.
func startBall(t *testing.T, cfg Config) (*Controller, chan string) {
	t.Helper()
	ran := make(chan string, 8)
	cfg.Enabled = true
	cfg.X, cfg.Y = -1, 300
	cfg.IdleDelaySec = 60
	c := NewController(cfg, Callbacks{
		OnAction: func(id string) { ran <- id },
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
	return c, ran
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

func TestWheelOpensOnHoverAndLetsClicksThroughItsGaps(t *testing.T) {
	requireUITests(t)
	c, _ := startBall(t, DefaultConfig())
	hoverBall(t, c)
	time.Sleep(250 * time.Millisecond) // let the buttons pop in
	type result struct {
		ids                  []string
		inFront, onButton    bool
		gapOwner, ballHandle uintptr
		wheelHandle          uintptr
	}
	var r result
	host.Do(func() {
		snap(t, c.wheel, "floatball_wheel.png")
		r.ids = append(r.ids, c.wheelIDs...)
		r.wheelHandle, r.ballHandle = c.wheel.HWND(), c.win.HWND()
		r.inFront = above(r.wheelHandle, r.ballHandle)
		mid := c.layout.Slots[len(c.layout.Slots)/2]
		r.onButton = windowAt(mid) == r.wheelHandle
		// Halfway from the ball to a button lies outside every button.
		gap := image.Pt((mid.X+c.layout.Center.X)/2, (mid.Y+c.layout.Center.Y)/2)
		r.gapOwner = windowAt(gap)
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
	if !r.inFront {
		t.Error("the wheel opens behind the ball")
	}
	if !r.onButton {
		t.Error("a wheel button does not take the click on it")
	}
	if r.gapOwner == r.wheelHandle {
		t.Error("the space between the ball and a button belongs to the wheel; clicks there should reach the window below")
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
