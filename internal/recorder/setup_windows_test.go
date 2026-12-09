//go:build windows

package recorder

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tailscale/win"

	"SnipGlyph/internal/capture"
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

// The bar is one toolbar-high row, toggles switch on click, Enter starts recording with
// the choices and Esc closes without starting.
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
		var s *Setup
		host.Do(func() {
			var err error
			s, err = OpenSetup(rect, cfg, SetupCallbacks{OnStart: func(c Config) { started = append(started, c) }})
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
			})
		}
		host.Do(func() {
			if h := s.win.HeightDIP(); h < setupBarH-1 || h > setupBarH+1 {
				t.Errorf("bar height = %v DIP, want %d", h, setupBarH)
			}
			if w := s.win.WidthDIP(); w > 640 {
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
			s.fpsIdx = 3 // 60 FPS
			win.SendMessage(win.HWND(s.win.HWND()), win.WM_KEYDOWN, win.VK_RETURN, 0)
		})
		time.Sleep(200 * time.Millisecond)
		host.Do(func() {
			if len(started) != 1 || started[0].FPS != 60 {
				t.Errorf("after Enter: started = %+v, want one start at 60 FPS", started)
			}
			if s.win != nil || s.maskWin != nil {
				t.Errorf("bar still open after starting")
			}
		})

		host.Do(func() {
			var err error
			s, err = OpenSetup(rect, cfg, SetupCallbacks{OnStart: func(c Config) { started = append(started, c) }})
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
