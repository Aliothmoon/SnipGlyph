//go:build windows

package host

import (
	"os"
	"testing"
	"time"

	"golang.org/x/sys/windows"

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

func isInteractiveDesktopSession() bool {
	var sessionID uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &sessionID); err != nil {
		return false
	}
	return sessionID != 0
}

func TestWindowDirectCompositionAndRender(t *testing.T) {
	if os.Getenv("SNIPGLYPH_UI_TESTS") == "" && (!isInteractiveDesktopSession() || os.Getenv("CI") != "") {
		t.Skip("skipping live DirectComposition desktop window test in headless CI/Session 0 (set SNIPGLYPH_UI_TESTS=1 on an interactive desktop)")
	}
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
		if !w.FadeShow(false, false) {
			errCh <- errFadeUnsupported
			return
		}

		go func() {
			time.Sleep(70 * time.Millisecond)
			var a1, a2, a3 uint8
			Do(func() {
				a1 = w.FadeAlpha()
				w.ResizeDIP(420, 280)
				// Interrupt mid-fade-in and reverse toward hidden!
				w.FadeHide(false)
			})
			time.Sleep(45 * time.Millisecond)
			Do(func() {
				a2 = w.FadeAlpha()
				// Interrupt mid-fade-out and reverse back to visible!
				w.FadeShow(false, false)
			})
			time.Sleep(240 * time.Millisecond)
			Do(func() {
				a3 = w.FadeAlpha()
				t.Logf("whole-window layered fade reversal: midIn=%d midOut=%d final=%d visible=%v", a1, a2, a3, w.Visible())
				if a3 != 255 || !w.Visible() {
					errCh <- errFadeDidNotFinish
				}
				w.Close()

				// Regression test: Default monitor centering + OnDestroy execution + Minimize/Restore/Close!
				var w2 *Window
				destroyCalls := 0
				w2, err = NewWindow(WindowConfig{
					Title:      "SnipGlyph Minimize Test",
					WidthDIP:   480,
					HeightDIP:  320,
					Frameless:  true,
					NoActivate: true,
					Backdrop:   BackdropMica,
					OnCloseRequest: func() bool {
						w2.FadeHide(false)
						return false
					},
					OnDestroy: func() {
						destroyCalls++
					},
					OnRender: func(c *gfx.Canvas, _ time.Time) bool {
						c.FillRect(c.Bounds(), gfx.RGB(30, 32, 38))
						return false
					},
				})
				if err != nil {
					errCh <- err
					Exit(0)
					return
				}
				initB := w2.BoundsPx()
				wa, _ := WorkAreaForPoint(CursorPos())
				if !wa.Empty() && (initB.Min.X <= wa.Min.X+16 || initB.Min.Y <= wa.Min.Y+16) {
					errCh <- errHost("expected non-PopupStyle window to spawn centered on cursor monitor, not at (0,0)")
					w2.Close()
					Exit(0)
					return
				}
				w2.SetPosition(120, 120)
				w2.Show(false)
				w2.Minimize()
				if !w2.Minimized() || w2.Visible() {
					errCh <- errHost("expected Minimized()=true and Visible()=false after Minimize()")
					w2.Close()
					Exit(0)
					return
				}
				// 1. Simulate tray left-click while minimized -> must un-minimize via SW_RESTORE!
				w2.FadeShow(false, false)
				if w2.Minimized() || !w2.Visible() || w2.BoundsPx().Dx() < 300 {
					errCh <- errHost("expected FadeShow on minimized window to restore normal bounds")
					w2.Close()
					Exit(0)
					return
				}
				// 2. Minimize again -> simulate taskbar right-click "Close window" (WM_CLOSE) -> must hide taskbar entry!
				w2.Minimize()
				procSendMessageW.Call(w2.hwnd, wmClose, 0, 0)
				if w2.ActuallyVisible() {
					errCh <- errHost("expected WM_CLOSE while minimized to hide window from taskbar")
					w2.Close()
					Exit(0)
					return
				}
				// 3. Simulate tray left-click after taskbar close while iconic -> must restore full normal bounds!
				w2.FadeShow(false, false)
				if w2.Minimized() || !w2.Visible() || w2.BoundsPx().Dx() < 300 {
					errCh <- errHost("expected FadeShow after minimized taskbar close to restore normal bounds")
					w2.Close()
					Exit(0)
					return
				}
				w2.Close()
				if destroyCalls != 1 {
					errCh <- errHost("expected OnDestroy to run exactly once on Close()")
				}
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

type errHost string

func (e errHost) Error() string { return string(e) }

const (
	errFadeUnsupported  errHost = "SetLayeredWindowAttributes(LWA_ALPHA) failed on WS_EX_NOREDIRECTIONBITMAP + Mica window"
	errFadeDidNotFinish errHost = "reversed fade did not reach alpha=255 and visible=true"
)
