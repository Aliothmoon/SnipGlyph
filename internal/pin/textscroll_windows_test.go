//go:build windows

package pin

import (
	"fmt"
	"image"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/native"
)

// runPinTest opens a pin manager on a hidden desktop, has setup pin what it needs, then runs
// each phase on the UI thread a moment apart and fails with what they report.
func runPinTest(t *testing.T, setup func(*Manager) error, phases ...func(*Manager) []string) {
	t.Helper()
	if os.Getenv("SNIPGLYPH_UI_TESTS") == "" {
		t.Skip("set SNIPGLYPH_UI_TESTS=1 to run live GPU pin window tests")
	}
	done := make(chan error, 1)
	go func() {
		if err := initTestHost(); err != nil {
			done <- err
			return
		}
		defer host.Shutdown()
		mgr, err := NewManager(ManagerOptions{StorePath: filepath.Join(t.TempDir(), "pins.db")})
		if err != nil {
			done <- err
			return
		}
		if err := setup(mgr); err != nil {
			mgr.Close()
			done <- err
			return
		}
		var errs []string
		go func() {
			for _, phase := range phases {
				time.Sleep(200 * time.Millisecond)
				host.Do(func() { errs = append(errs, phase(mgr)...) })
			}
			host.Do(func() {
				mgr.CloseAll()
				mgr.Close()
				host.Exit(0)
			})
		}()
		host.Run()
		if len(errs) > 0 {
			done <- fmt.Errorf("%s", strings.Join(errs, "\n"))
			return
		}
		done <- nil
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// pinsOf returns mgr's pins of text bodies starting with prefix.
func pinsOf(mgr *Manager, prefix string) []*PinWindow {
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	var out []*PinWindow
	for _, p := range mgr.pins {
		if strings.HasPrefix(p.rec.TextBody, prefix) {
			out = append(out, p)
		}
	}
	return out
}

// sameImage reports whether a and b match over a's bounds.
func sameImage(a, b *image.RGBA) bool {
	r := a.Bounds()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if a.RGBAAt(x, y) != b.RGBAAt(x, y) {
				return false
			}
		}
	}
	return true
}

func numberedLines(n int, format string) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, format, i)
	}
	return b.String()
}

// A text pin whose text runs past it scrolls under the wheel, plain or formatted, rather
// than zooming, and a short one still zooms; text selected after scrolling is the text
// under the pointer; and the pins follow a change of theme.
func TestTextPinScrollsAndFollowsTheTheme(t *testing.T) {
	theme.Configure(theme.Settings{Theme: theme.ModeDark})
	defer theme.Configure(theme.DefaultSettings())
	plainLong := numberedLines(60, "长文 %02d\n")
	richText := numberedLines(60, "第 %02d 行\n")
	richHTML := numberedLines(60, `<p style="margin:0">第 %02d 行</p>`)

	wheel := func(p *PinWindow, delta, times int) {
		for range times {
			p.handleEvent(host.Event{Kind: host.EventMouseWheel, WheelDelta: delta, X: 30, Y: 40})
		}
	}
	runPinTest(t, func(mgr *Manager) error {
		if err := mgr.PinText(plainLong, ""); err != nil {
			return err
		}
		if err := mgr.PinText("短文", ""); err != nil {
			return err
		}
		if native.Available() {
			return mgr.PinText(richText, richHTML)
		}
		return nil
	}, func(mgr *Manager) []string {
		var errs []string
		for _, p := range pinsOf(mgr, "") {
			name := strings.SplitN(p.rec.TextBody, "\n", 2)[0]
			over := p.textOverflow()
			if p.rec.TextBody == "短文" {
				wheel(p, 120, 1)
				if over != 0 || p.rec.Zoom <= 1 {
					errs = append(errs, fmt.Sprintf("short text pin: overflow %.0f, zoom %.2f after a wheel notch; want it to zoom", over, p.rec.Zoom))
				}
				continue
			}
			if over <= 0 {
				errs = append(errs, fmt.Sprintf("%s pin: its text does not run past it", name))
				continue
			}
			w, h := p.win.WidthPx(), p.win.HeightPx()
			before, _ := p.win.CaptureGPU()
			wheel(p, -120, 2)
			if p.textScroll != 120 || p.rec.Zoom != 1 || p.win.WidthPx() != w || p.win.HeightPx() != h {
				errs = append(errs, fmt.Sprintf("%s pin: two notches down scrolled %.0f DIP, zoom %.2f, %d×%d px (was %d×%d); want 120 DIP and the same pin",
					name, p.textScroll, p.rec.Zoom, p.win.WidthPx(), p.win.HeightPx(), w, h))
			}
			after, _ := p.win.CaptureGPU()
			snapPin(p, "textpin_scrolled_"+strconv.FormatBool(p.richText())+".png")
			// The text moved, not just the scrollbar at the right edge.
			if before != nil && after != nil {
				strip := int(12 * float32(p.win.DPI()) / 96)
				if r := before.Bounds(); sameImage(before.SubImage(image.Rect(r.Min.X, r.Min.Y, r.Max.X-strip, r.Max.Y)).(*image.RGBA), after) {
					errs = append(errs, fmt.Sprintf("%s pin: scrolling left its text where it was", name))
				}
			}
			wheel(p, -120, 100)
			if p.textScroll != over {
				errs = append(errs, fmt.Sprintf("%s pin: scrolled to %.0f DIP, want its end at %.0f", name, p.textScroll, over))
			}
			if p.richText() {
				// At the end, the line across the middle of the pin, as drawn, is one of the
				// last. Drag along it, inside the paragraph: the engine extends a selection
				// only over a paragraph's text.
				_, _ = p.win.CaptureGPU()
				y := textPinHeader + (p.win.HeightDIP()-textPinHeader)/2
				x1 := p.win.WidthDIP() - 14
				p.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: 14, Y: y})
				p.handleEvent(host.Event{Kind: host.EventMouseMove, X: x1, Y: y})
				p.handleEvent(host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: x1, Y: y})
				sel, _ := p.htmlSess.SelectedText()
				m := regexp.MustCompile(`第 (\d+) 行`).FindStringSubmatch(sel)
				if n := 0; m == nil {
					errs = append(errs, fmt.Sprintf("selecting across the scrolled text selected %q", sel))
				} else if n, _ = strconv.Atoi(m[1]); n < 40 {
					errs = append(errs, fmt.Sprintf("selecting across the middle of the text scrolled to its end selected line %d", n))
				}
			}
			wheel(p, 120, 100)
			if p.textScroll != 0 {
				errs = append(errs, fmt.Sprintf("%s pin: scrolled back to %.0f DIP, want 0", name, p.textScroll))
			}
		}
		// Switch to the light theme between phases.
		go theme.Configure(theme.Settings{Theme: theme.ModeLight})
		return errs
	}, func(mgr *Manager) []string {
		var errs []string
		for _, p := range pinsOf(mgr, "") {
			im, err := p.win.CaptureGPU()
			if err != nil {
				errs = append(errs, err.Error())
				continue
			}
			snapPin(p, "textpin_light_"+strconv.FormatBool(p.richText())+".png")
			// The background, in the padding below the text.
			b := im.Bounds()
			if c := im.RGBAAt(b.Min.X+6, b.Max.Y-6); c.R < 200 || c.G < 200 || c.B < 200 {
				errs = append(errs, fmt.Sprintf("%q pin's background is %v after switching to the light theme", strings.SplitN(p.rec.TextBody, "\n", 2)[0], c))
			}
		}
		return errs
	})
}
