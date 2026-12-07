//go:build windows

package host

import (
	"testing"
	"time"

	"SnipGlyph/internal/gfx"
)

func TestDWMAndSystemProbes(t *testing.T) {
	b := WindowsBuild()
	t.Logf("Windows build=%d supportsMica=%v dark=%v transparency=%v reducedMotion=%v scrollLines=%d",
		b, SupportsMica(), IsSystemDarkMode(), IsTransparencyEnabled(), IsReducedMotionEnabled(), WheelScrollLines())
	r, g, bl, ok := SystemAccentColor()
	t.Logf("System accent ok=%v rgb=(%d,%d,%d)", ok, r, g, bl)
	if b == 0 {
		t.Fatalf("expected non-zero Windows build number")
	}
}

func TestWindowDirectCompositionAndRender(t *testing.T) {
	errCh := make(chan error, 1)
	go func() {
		if err := Init(); err != nil {
			errCh <- err
			return
		}
		defer Shutdown()

		frames := 0
		w, err := NewWindow(WindowConfig{
			Title:       "SnipGlyph Host Test",
			WidthDIP:    360,
			HeightDIP:   240,
			Frameless:   true,
			ToolWindow:  true,
			NoActivate:  true,
			Backdrop:    BackdropMica,
			Dark:        IsSystemDarkMode(),
			OnRender: func(c *gfx.Canvas, now time.Time) bool {
				frames++
				c.DrawFluentSurface(
					gfx.Rect{X: 12, Y: 12, W: c.Width() - 24, H: c.Height() - 24},
					8,
					gfx.RGBA(255, 255, 255, 0.5),
					gfx.RGBA(0, 0, 0, 0.08),
					gfx.RGBA(0, 0, 0, 0.14),
					false,
				)
				c.DrawText("SnipGlyph GPU Host OK 丝滑测试", gfx.Rect{X: 24, Y: 24, W: 300, H: 40}, gfx.TextStyle{
					Family: "Segoe UI",
					Size:   14,
					Weight: 600,
				}, gfx.RGB(27, 28, 34))
				return frames < 3
			},
		})
		if err != nil {
			errCh <- err
			return
		}
		w.SetPosition(100, 100)
		w.Show(false)

		go func() {
			time.Sleep(120 * time.Millisecond)
			Do(func() {
				w.ResizeDIP(420, 280)
			})
			time.Sleep(120 * time.Millisecond)
			Do(func() {
				w.Close()
				Exit(0)
			})
		}()

		Run()
		if frames < 2 {
			errCh <- errFrames(frames)
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for host window test")
	}
}

type errFrames int

func (e errFrames) Error() string { return "expected >= 2 rendered frames" }
