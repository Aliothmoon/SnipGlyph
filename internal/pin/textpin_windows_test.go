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
	"SnipGlyph/internal/fluent/theme"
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
		maxW, maxH float32 // DIP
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

// A text pin's text zooms with the pin, plain or formatted, and wraps where it did; and
// text copied from a page shows on the pin's dark theme, not on the page's white. The pins
// open on a hidden desktop.
func TestTextPinTextZooms(t *testing.T) {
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
		theme.Configure(theme.Settings{Theme: theme.ModeDark})
		defer theme.Configure(theme.DefaultSettings())
		mgr, err := NewManager(ManagerOptions{StorePath: filepath.Join(t.TempDir(), "pins.db")})
		if err != nil {
			done <- err
			return
		}
		if err := mgr.PinText("hello SnipGlyph\n文字贴图", ""); err != nil {
			done <- err
			return
		}
		if native.Available() {
			if err := mgr.PinText("P1中文配音 / P2英语原声", copiedSpan); err != nil {
				done <- err
				return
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
				var pins []*PinWindow
				for _, p := range mgr.pins {
					pins = append(pins, p)
				}
				mgr.mu.Unlock()
				for _, p := range pins {
					kind := "plain"
					if p.richText() {
						kind = "rich"
					}
					// The text, inside the pin's highlight frame and below the drag header.
					text := func() (*image.RGBA, image.Rectangle) {
						im, err := p.win.CaptureGPU()
						if err != nil {
							errs = append(errs, err.Error())
							return nil, image.Rectangle{}
						}
						px := func(dip float32) int { return int(dip * float32(p.win.DPI()) / 96) }
						r := im.Bounds().Inset(px(5))
						if p.richText() {
							r.Min.Y = px(textPinHeader + 3)
						}
						return im, inkRect(im, r)
					}
					im, r1 := text()
					if im == nil {
						continue
					}
					snapPin(p, "textpin_zoom1_"+kind+".png")
					// Light text on the pin's dark, not dark text on the page's white.
					if f := lightShare(im, r1); p.richText() && f > 0.5 {
						errs = append(errs, fmt.Sprintf("copied text pin's text is %.0f%% white on the dark theme", f*100))
					}
					p.setZoom(2)
					im, r2 := text()
					if im == nil {
						continue
					}
					snapPin(p, "textpin_zoom2_"+kind+".png")
					rw, rh := float64(r2.Dx())/float64(max(1, r1.Dx())), float64(r2.Dy())/float64(max(1, r1.Dy()))
					if r1.Dx() < 10 || rw < 1.8 || rw > 2.2 || rh < 1.8 || rh > 2.2 {
						errs = append(errs, fmt.Sprintf("%s pin's text went from %d×%d px to %d×%d px at 200%%, want twice the size", kind, r1.Dx(), r1.Dy(), r2.Dx(), r2.Dy()))
					}
					if !p.richText() {
						continue
					}
					// Dragging across the zoomed text selects it.
					y := textPinHeader + (p.win.HeightDIP()-textPinHeader)/2
					x1 := p.win.WidthDIP() - 3
					p.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: 3, Y: y})
					p.handleEvent(host.Event{Kind: host.EventMouseMove, X: x1, Y: y})
					p.handleEvent(host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: x1, Y: y})
					if sel, _ := p.htmlSess.SelectedText(); !strings.Contains(sel, "中文配音 / P2英语") {
						errs = append(errs, fmt.Sprintf("dragging across the zoomed text selected %q", sel))
					}
					// Plain text (F) refits the pin to the plain text at its zoom, and back.
					for _, wantRich := range []bool{false, true} {
						p.toggleIgnoreFmt()
						w, h := plainTextPinSize(p.rec.TextBody)
						if wantRich {
							w, h = p.richW, p.richH
						}
						wantH := float32(h) * 2
						if wantRich {
							wantH = textPinHeader + float32(h-textPinHeader)*2
						}
						if p.richText() != wantRich || p.rec.Width != w || p.rec.Height != h ||
							absF(p.win.WidthDIP()-float32(w)*2) > 2 || absF(p.win.HeightDIP()-wantH) > 2 {
							errs = append(errs, fmt.Sprintf("formatted=%v: pin %d×%d DIP at 200%% (record %d×%d), want %d×%d (%.0f×%.0f)",
								wantRich, int(p.win.WidthDIP()), int(p.win.HeightDIP()), p.rec.Width, p.rec.Height, w, h, float32(w)*2, wantH))
						}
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

// inkRect returns the bounds of what is drawn in r of im on the pin's background: the
// colour of r's bottom left corner.
func inkRect(im *image.RGBA, r image.Rectangle) image.Rectangle {
	bg := im.RGBAAt(r.Min.X, r.Max.Y-1)
	ink := image.Rectangle{}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			c := im.RGBAAt(x, y)
			if absInt(int(c.R)-int(bg.R))+absInt(int(c.G)-int(bg.G))+absInt(int(c.B)-int(bg.B)) > 96 {
				ink = ink.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	return ink
}

// lightShare returns the share of r of im that is near white.
func lightShare(im *image.RGBA, r image.Rectangle) float64 {
	n, light := 0, 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			c := im.RGBAAt(x, y)
			n++
			if c.R > 200 && c.G > 200 && c.B > 200 {
				light++
			}
		}
	}
	return float64(light) / float64(max(1, n))
}

func absInt(v int) int { return max(v, -v) }

func absF(v float32) float32 { return max(v, -v) }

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
