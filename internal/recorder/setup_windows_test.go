//go:build windows

package recorder

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/tailscale/win"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

func TestSetupPresetsAndReturnsChoices(t *testing.T) {
	rect := capture.Rect{Left: 100, Top: 100, Right: 900, Bottom: 600}
	cfg := Config{FPS: 16, DelaySec: 4, Quality: QualityOriginal, Mode: ModeQuickMP4,
		RecordSystemAudio: true, RecordMic: false, RecordInputEvents: true, RecoveryRootDir: "keep"}
	s := newSetup(rect, cfg, SetupCallbacks{})

	// Saved values the bar does not offer snap to the nearest choice.
	got := s.Chosen()
	want := cfg
	want.FPS, want.DelaySec = 15, 3
	if got != want {
		t.Fatalf("preset Chosen() = %+v, want %+v", got, want)
	}

	s.fpsIdx, s.qualIdx, s.delayIdx, s.modeIdx = 3, 0, 3, 0
	s.sysAudio, s.mic, s.input = false, true, false
	got = s.Chosen()
	if got.FPS != 60 || got.Quality != QualityLight || got.DelaySec != 10 || got.Mode != ModeNormal ||
		got.RecordSystemAudio || !got.RecordMic || got.RecordInputEvents || got.RecoveryRootDir != "keep" {
		t.Fatalf("edited Chosen() = %+v", got)
	}
}

func TestRegionDragAtPicksEdgesInsideAndOutside(t *testing.T) {
	hole := gfx.Rect{X: 100, Y: 100, W: 200, H: 100}
	for _, tc := range []struct {
		x, y float32
		want regionDrag
	}{
		{100, 100, dragEdgeL | dragEdgeT},
		{96, 150, dragEdgeL},
		{304, 150, dragEdgeR},
		{200, 98, dragEdgeT},
		{302, 202, dragEdgeR | dragEdgeB},
		{98, 203, dragEdgeL | dragEdgeB},
		{200, 150, dragMove},
		{50, 150, dragNew},
		{200, 260, dragNew},
	} {
		if got := regionDragAt(hole, tc.x, tc.y); got != tc.want {
			t.Errorf("regionDragAt(%v, %v) = %v, want %v", tc.x, tc.y, got, tc.want)
		}
	}
}

func TestDragRegionKeepsRegionValid(t *testing.T) {
	bounds := capture.Rect{Left: 0, Top: 0, Right: 1920, Bottom: 1080}
	start := capture.Rect{Left: 100, Top: 100, Right: 500, Bottom: 400}
	for _, tc := range []struct {
		name   string
		d      regionDrag
		dx, dy int
		want   capture.Rect
	}{
		{"grow right", dragEdgeR, 50, 0, capture.Rect{Left: 100, Top: 100, Right: 550, Bottom: 400}},
		{"corner", dragEdgeL | dragEdgeT, -20, 30, capture.Rect{Left: 80, Top: 130, Right: 500, Bottom: 400}},
		{"left edge cannot cross the right", dragEdgeL, 1000, 0, capture.Rect{Left: 500 - regionMinPx, Top: 100, Right: 500, Bottom: 400}},
		{"bottom edge stops at the screen", dragEdgeB, 0, 5000, capture.Rect{Left: 100, Top: 100, Right: 500, Bottom: 1080}},
		{"move", dragMove, 10, -20, capture.Rect{Left: 110, Top: 80, Right: 510, Bottom: 380}},
		{"move stops at the screen", dragMove, -500, 5000, capture.Rect{Left: 0, Top: 780, Right: 400, Bottom: 1080}},
	} {
		if got := dragRegion(start, tc.d, tc.dx, tc.dy, bounds); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
	if got, want := spanRegion(300, 50, -40, 200, bounds), (capture.Rect{Left: 0, Top: 50, Right: 300, Bottom: 200}); got != want {
		t.Errorf("spanRegion = %+v, want %+v", got, want)
	}
}

// The bar is one toolbar-high row, toggles switch on click, Enter starts recording with
// the choices and the region as adjusted on the mask, and Esc closes without starting.
func TestSetupBarStartsOnEnterAndCancelsOnEsc(t *testing.T) {
	if os.Getenv("SNIPGLYPH_UI_TESTS") == "" {
		t.Skip("set SNIPGLYPH_UI_TESTS=1 to run GPU UI window tests")
	}
	if err := host.Init(); err != nil {
		t.Fatalf("host.Init: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer host.Exit(0)
		rect := capture.Rect{Left: 200, Top: 150, Right: 1000, Bottom: 650}
		cfg := DefaultConfig()

		var started []Config
		var startedRect capture.Rect
		onStart := func(r capture.Rect, c Config) {
			started = append(started, c)
			startedRect = r
		}
		var s *Setup
		host.Do(func() {
			var err error
			s, err = OpenSetup(rect, cfg, SetupCallbacks{OnStart: onStart})
			if err != nil {
				t.Errorf("OpenSetup: %v", err)
			}
		})
		if s == nil {
			return
		}
		time.Sleep(300 * time.Millisecond)
		if dir := os.Getenv("SNAP_DIR"); dir != "" {
			host.Do(func() {
				if img, err := s.win.CaptureGPU(); err == nil {
					_ = os.MkdirAll(dir, 0o755)
					if f, err := os.Create(filepath.Join(dir, "recorder_setup.png")); err == nil {
						_ = png.Encode(f, img)
						f.Close()
					}
				}
				if img, err := s.maskWin.CaptureGPU(); err == nil {
					o := s.maskOrigin
					crop := image.Rect(rect.Left-o.X-60, rect.Top-o.Y-60, rect.Right-o.X+60, rect.Bottom-o.Y+60).Intersect(img.Bounds())
					if f, err := os.Create(filepath.Join(dir, "recorder_setup_mask.png")); err == nil {
						_ = png.Encode(f, img.SubImage(crop))
						f.Close()
					}
				}
			})
		}
		host.Do(func() {
			if h := s.win.HeightDIP(); h < setupBarH-1 || h > setupBarH+1 {
				t.Errorf("bar height = %v DIP, want %d", h, setupBarH)
			}
			// One row of four chips, five toggles, start and cancel; it must still fit
			// above a region on a 1280-px-wide screen at 175% (731 DIP).
			if w := s.win.WidthDIP(); w > 700 {
				t.Errorf("bar width = %v DIP, want a compact bar", w)
			}
			mic := s.mic
			for _, p := range s.parts {
				if p.id == "mic" {
					r := partRect(p)
					s.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: r.X + r.W/2, Y: r.Y + r.H/2})
				}
			}
			if s.mic == mic {
				t.Errorf("clicking the mic switch did not toggle it")
			}

			// Clicking the mask must not activate or raise it over the bar.
			const wmMouseActivate, htClient, maNoActivate = 0x0021, 1, 3
			if r := win.SendMessage(win.HWND(s.maskWin.HWND()), wmMouseActivate, uintptr(s.win.HWND()), htClient|win.WM_LBUTTONDOWN<<16); r != maNoActivate {
				t.Errorf("mask answers WM_MOUSEACTIVATE with %d, want MA_NOACTIVATE", r)
			}

			// Drag the right edge of the frame 100 px further right on the mask.
			sc := float32(s.maskWin.DPI()) / 96.0
			dip := func(px, origin int) float32 { return float32(px-origin) / sc }
			ex, ey := dip(rect.Right, s.maskOrigin.X), dip((rect.Top+rect.Bottom)/2, s.maskOrigin.Y)
			s.handleMaskEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: ex, Y: ey})
			barBefore := s.win.BoundsPx()
			if a := barAlpha(s.win.HWND()); a != 255 {
				t.Errorf("before the drag the bar alpha = %d, want opaque", a)
			}
			s.handleMaskEvent(host.Event{Kind: host.EventMouseMove, X: ex + 100/sc, Y: ey})
			// It fades like the screenshot toolbar while the region is dragged.
			if a, want := barAlpha(s.win.HWND()), int(dragBarAlpha); a != want {
				t.Errorf("mid-drag the bar alpha = %d, want %d", a, want)
			}
			// The bar follows the region during the drag, not only when the button is released.
			if want, got := boundsNearRegion(s.rect, int(s.width+0.5), setupBarH, s.win.DPI()), s.win.BoundsPx(); got.Min != want.Min || got.Min == barBefore.Min {
				t.Errorf("mid-drag the bar is at %v (was %v), want it moved under the region at %v", got.Min, barBefore.Min, want.Min)
			}
			s.handleMaskEvent(host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: ex + 100/sc, Y: ey})
			if a := barAlpha(s.win.HWND()); a != 255 {
				t.Errorf("after the drag the bar alpha = %d, want opaque again", a)
			}
			if want := (capture.Rect{Left: 200, Top: 150, Right: 1100, Bottom: 650}); s.rect != want {
				t.Errorf("after dragging the right edge: region = %+v, want %+v", s.rect, want)
			}
			s.fpsIdx = 3 // 60 FPS
			win.SendMessage(win.HWND(s.win.HWND()), win.WM_KEYDOWN, win.VK_RETURN, 0)
		})
		time.Sleep(200 * time.Millisecond)
		host.Do(func() {
			if len(started) != 1 || started[0].FPS != 60 {
				t.Errorf("after Enter: started = %+v, want one start at 60 FPS", started)
			}
			if startedRect.Right != 1100 {
				t.Errorf("recording started on %+v, want the resized region", startedRect)
			}
			if s.win != nil || s.maskWin != nil {
				t.Errorf("bar still open after starting")
			}
		})

		host.Do(func() {
			var err error
			s, err = OpenSetup(rect, cfg, SetupCallbacks{OnStart: onStart})
			if err != nil {
				t.Errorf("OpenSetup #2: %v", err)
			}
		})
		if s == nil {
			return
		}
		time.Sleep(300 * time.Millisecond)
		host.Do(func() { win.SendMessage(win.HWND(s.win.HWND()), win.WM_KEYDOWN, win.VK_ESCAPE, 0) })
		time.Sleep(200 * time.Millisecond)
		host.Do(func() {
			if len(started) != 1 {
				t.Errorf("Esc started recording: %+v", started)
			}
			if s.win != nil || s.maskWin != nil {
				t.Errorf("bar still open after Esc")
			}
		})
	}()
	host.Run()
	<-done
	host.Shutdown()
}

// barAlpha returns the window's layered alpha, 255 when it is not layered.
func barAlpha(hwnd uintptr) int {
	const gwlExStyle, wsExLayered, lwaAlpha = -20, 0x00080000, 0x2
	if win.GetWindowLong(win.HWND(hwnd), gwlExStyle)&wsExLayered == 0 {
		return 255
	}
	var key uint32
	var alpha uint8
	var flags uint32
	r, _, _ := procGetLayeredWindowAttributes.Call(hwnd, uintptr(unsafe.Pointer(&key)), uintptr(unsafe.Pointer(&alpha)), uintptr(unsafe.Pointer(&flags)))
	if r == 0 || flags&lwaAlpha == 0 {
		return 255
	}
	return int(alpha)
}

var procGetLayeredWindowAttributes = syscall.NewLazyDLL("user32.dll").NewProc("GetLayeredWindowAttributes")
