//go:build windows

package pin

import (
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/native"
)

// A text pin opens about the size of its text: a word gets a small pin, a few short lines a
// narrow one, and a long text one as wide as a text pin gets and no taller than its limit;
// rich text (HTML) too, when the native engine is linked; and a small capture keeps its size.
// The pins open on a hidden desktop.
func TestTextPinFitsItsText(t *testing.T) {
	if os.Getenv("SNIPGLYPH_UI_TESTS") == "" {
		t.Skip("set SNIPGLYPH_UI_TESTS=1 to run live GPU pin window tests")
	}
	long := strings.Repeat("SnipGlyph 文字贴图会按文字的大小打开。", 40)
	type want struct {
		maxW, maxH float32 // DIP for plain text, px for rich text (which is laid out in px)
		minW, minH float32
	}
	plain := map[string]want{
		"hello":          {maxW: 90, maxH: 50},
		"苹果\n香蕉\n橙子\n葡萄": {maxW: 90, minH: 80, maxH: 130},
		long:             {minW: textPinMaxW - 40, maxW: textPinMaxW + 1, minH: 200, maxH: textPinMaxH + 1},
	}
	rich := map[string]want{
		"<b>hello</b>":        {maxW: 120, maxH: 100},
		"<p>" + long + "</p>": {minW: 500},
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
		for text := range plain {
			if err := mgr.PinText(text, ""); err != nil {
				done <- err
				return
			}
		}
		// A small capture keeps its size too.
		img := image.NewNRGBA(image.Rect(0, 0, 60, 30))
		if err := mgr.PinImage(img, capture.Rect{Left: 100, Top: 100, Right: 160, Bottom: 130}, nil); err != nil {
			done <- err
			return
		}
		if native.Available() {
			for html := range rich {
				if err := mgr.PinText(html, html); err != nil {
					done <- err
					return
				}
			}
		}

		var errs []string
		go func() {
			time.Sleep(200 * time.Millisecond)
			host.Do(func() {
				defer func() {
					mgr.CloseAll()
					mgr.Close()
					host.Exit(0)
				}()
				mgr.mu.Lock()
				defer mgr.mu.Unlock()
				for _, p := range mgr.pins {
					if p.rec.Kind == KindImage {
						// Not padded out to Windows' minimum width for resizable windows (about
						// 136 DIP); a window keeps the few pixels its implied caption needs.
						if w := p.win.WidthPx(); w > 80 {
							errs = append(errs, fmt.Sprintf("a 60×30 capture's pin opened %d px wide", w))
						}
						continue
					}
					w, h := p.win.WidthDIP(), p.win.HeightDIP()
					want, ok := plain[p.rec.TextBody]
					kind := "plain"
					if p.rec.HTMLBody != "" {
						want, ok, kind = rich[p.rec.HTMLBody], true, "rich"
						w, h = float32(p.win.WidthPx()), float32(p.win.HeightPx())
					}
					if !ok {
						continue
					}
					name := p.rec.TextBody
					if len([]rune(name)) > 12 {
						name = string([]rune(name)[:12]) + "…"
					}
					snapPin(p, fmt.Sprintf("textpin_%s_%d.png", kind, len(p.rec.TextBody)))
					if (want.maxW > 0 && w > want.maxW) || w < want.minW || (want.maxH > 0 && h > want.maxH) || h < want.minH {
						errs = append(errs, fmt.Sprintf("%s pin %q opened %.0f×%.0f, want width %.0f–%.0f and height %.0f–%.0f",
							kind, name, w, h, want.minW, want.maxW, want.minH, want.maxH))
					}
				}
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

// initTestHost starts the UI host on the calling goroutine's thread, on a hidden desktop away
// from the user's screen, focus and pointer; SNIPGLYPH_UI_TESTS_VISIBLE=1 shows the windows.
func initTestHost() error {
	if os.Getenv("SNIPGLYPH_UI_TESTS_VISIBLE") == "" {
		if err := host.UsePrivateDesktop(); err != nil {
			return err
		}
	}
	return host.Init()
}

// snapPin saves p's window as a PNG in SNAP_DIR, when it is set.
func snapPin(p *PinWindow, name string) {
	dir := os.Getenv("SNAP_DIR")
	if dir == "" {
		return
	}
	img, err := p.win.CaptureGPU()
	if err != nil {
		return
	}
	_ = os.MkdirAll(dir, 0o755)
	if f, err := os.Create(filepath.Join(dir, name)); err == nil {
		_ = png.Encode(f, img)
		_ = f.Close()
	}
}
