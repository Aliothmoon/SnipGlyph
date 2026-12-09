//go:build windows

package host

import (
	"fmt"
	"os"
	"testing"
	"time"

	"SnipGlyph/internal/gfx"
)

func TestHostIdleGPUSuspendAndWake(t *testing.T) {
	if os.Getenv("SNIPGLYPH_UI_TESTS") == "" && (!isInteractiveDesktopSession() || os.Getenv("CI") != "") {
		t.Skip("skipping live DirectComposition idle GPU test in headless CI/Session 0")
	}

	errCh := make(chan error, 1)
	go func() {
		if err := Init(); err != nil {
			errCh <- err
			return
		}
		defer Shutdown()
		SetIdleGPUDelay(80 * time.Millisecond)

		if Device().GPUActive() {
			errCh <- fmt.Errorf("expected lazy GPUActive() == false immediately after Init()")
			return
		}

		w, err := NewWindow(WindowConfig{
			Title:      "SnipGlyph Idle GPU Test",
			WidthDIP:   160,
			HeightDIP:  120,
			Frameless:  true,
			ToolWindow: true,
			NoActivate: true,
			Backdrop:   BackdropOpaque,
			OpaqueBg:   gfx.RGB(0x22, 0x88, 0xEE),
			OnRender: func(c *gfx.Canvas, now time.Time) bool {
				c.FillRect(c.Bounds(), gfx.RGB(0x22, 0x88, 0xEE))
				return false
			},
		})
		if err != nil {
			errCh <- err
			return
		}

		if Device().GPUActive() || w.Surface().Attached() {
			w.Close()
			errCh <- fmt.Errorf("expected hidden NewWindow not to wake GPU or attach surface")
			return
		}

		suspendCh := make(chan struct{}, 4)
		unsub := OnGPUSuspend(func() {
			select {
			case suspendCh <- struct{}{}:
			default:
			}
		})
		defer unsub()

		// 1. Offscreen CaptureGPU lazily brings up GPU + Surface and renders exact color.
		t0 := time.Now()
		img1, err := w.CaptureGPU()
		coldMs := float64(time.Since(t0).Microseconds()) / 1000.0
		if err != nil {
			w.Close()
			errCh <- fmt.Errorf("CaptureGPU #1: %w", err)
			return
		}
		if !Device().GPUActive() || !w.Surface().Attached() {
			w.Close()
			errCh <- fmt.Errorf("expected GPU active and surface attached after CaptureGPU #1")
			return
		}
		p1 := img1.RGBAAt(img1.Bounds().Dx()/2, img1.Bounds().Dy()/2)
		if p1.R != 0x22 || p1.G != 0x88 || p1.B != 0xEE {
			w.Close()
			errCh <- fmt.Errorf("CaptureGPU #1 center pixel=(%02x,%02x,%02x) want (22,88,ee)", p1.R, p1.G, p1.B)
			return
		}

		// 2. Explicit SuspendGPUIfIdle while hidden suspends GPU cleanly.
		if !SuspendGPUIfIdle() {
			w.Close()
			errCh <- fmt.Errorf("expected SuspendGPUIfIdle() == true when all windows hidden")
			return
		}
		if Device().GPUActive() || w.Surface().Attached() {
			w.Close()
			errCh <- fmt.Errorf("expected GPU suspended and surface detached after SuspendGPUIfIdle")
			return
		}
		select {
		case <-suspendCh:
		default:
			w.Close()
			errCh <- fmt.Errorf("expected OnGPUSuspend hook to fire during SuspendGPUIfIdle")
			return
		}

		// 3. Show window -> wakes GPU; SuspendGPUIfIdle MUST refuse while visible!
		w.Show(false)
		if !Device().GPUActive() || !w.Surface().Attached() {
			w.Close()
			errCh <- fmt.Errorf("expected GPU active after Show")
			return
		}
		if SuspendGPUIfIdle() {
			w.Close()
			errCh <- fmt.Errorf("SuspendGPUIfIdle must return false while a window is visible")
			return
		}

		// 4. Hide window -> automatic idle timer (~80ms) must fire SuspendGPUIfIdle on UI thread.
		w.Hide()
		go func() {
			select {
			case <-suspendCh:
				// Verify CaptureGPU recovers cleanly after automatic idle GPU suspension.
				Do(func() {
					if Device().GPUActive() {
						errCh <- fmt.Errorf("expected GPUActive() == false after automatic idle suspend")
						w.Close()
						Exit(1)
						return
					}
					t1 := time.Now()
					img2, capErr := w.CaptureGPU()
					warmMs := float64(time.Since(t1).Microseconds()) / 1000.0
					t.Logf("host GPU latency: cold_wake=%.1fms warm_wake_after_idle_suspend=%.1fms", coldMs, warmMs)
					if capErr != nil {
						errCh <- fmt.Errorf("CaptureGPU #2 after idle suspend: %w", capErr)
					} else {
						p2 := img2.RGBAAt(img2.Bounds().Dx()/2, img2.Bounds().Dy()/2)
						if p2.R != 0x22 || p2.G != 0x88 || p2.B != 0xEE {
							errCh <- fmt.Errorf("CaptureGPU #2 center pixel=(%02x,%02x,%02x) want (22,88,ee)", p2.R, p2.G, p2.B)
						} else {
							errCh <- nil
						}
					}
					w.Close()
					Exit(0)
				})
			case <-time.After(3 * time.Second):
				Post(func() {
					w.Close()
					Exit(1)
				})
				errCh <- fmt.Errorf("timed out waiting for automatic idle GPU suspend")
			}
		}()

		Run()
	}()

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("timed out waiting for host idle GPU test")
	}
}
