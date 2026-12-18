//go:build windows

package pin

import (
	"fmt"
	"strings"

	"testing"

	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/native"
)

// The text of a text pin, plain or formatted, selects like text: dragging on it selects,
// dragging off it (or with Alt) moves the pin, a double-click selects a word without
// closing the pin, Shift extends the selection and Ctrl+A selects it all; and what is
// selected is what Ctrl+C copies.
func TestTextPinSelectsItsText(t *testing.T) {
	const plain = "hello world\n第二行文字"
	const richText = "P1中文配音 / P2英语原声"
	key := func(p *PinWindow, vk uint32, ctrl bool) {
		p.handleEvent(host.Event{Kind: host.EventKeyDown, VK: vk, Mods: host.Modifiers{Ctrl: ctrl}})
	}
	down := func(p *PinWindow, x, y float32, mods host.Modifiers) {
		p.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: x, Y: y, Mods: mods})
	}
	up := func(p *PinWindow, x, y float32) {
		p.handleEvent(host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: x, Y: y})
	}
	drag := func(p *PinWindow, x0, y0, x1, y1 float32) {
		down(p, x0, y0, host.Modifiers{})
		p.handleEvent(host.Event{Kind: host.EventMouseMove, X: x1, Y: y1})
		up(p, x1, y1)
	}
	runPinTest(t, func(mgr *Manager) error {
		if err := mgr.PinText(plain, ""); err != nil {
			return err
		}
		if native.Available() {
			return mgr.PinText(richText, copiedSpan)
		}
		return nil
	}, func(mgr *Manager) []string {
		var errs []string
		fail := func(p *PinWindow, format string, args ...any) {
			kind := "plain"
			if p.richText() {
				kind = "rich"
			}
			errs = append(errs, kind+" pin: "+fmt.Sprintf(format, args...))
		}
		for _, p := range pinsOf(mgr, "") {
			_, _ = p.win.CaptureGPU() // lay the text out, as it is when the user sees it
			w, h := p.win.WidthDIP(), p.win.HeightDIP()
			z := float32(p.rec.Zoom)
			// Where the first line's text runs, and a word on it: "world", laid out.
			var lineY, x0, x1 float32
			word, all := "world", plain
			if p.richText() {
				lineY, x0, x1, word, all = h/2, 16, w-16, "P1中文配音", richText
			} else {
				rects, err := p.plain.layout.HitTestTextRange(6, 5, 0, 0)
				if err != nil || len(rects) != 1 {
					fail(p, "laying out %q: %v", plain, err)
					continue
				}
				ox, oy := p.plainOrigin()
				r := rects[0]
				lineY, x0, x1 = oy+r.Top+r.Height/2, textPinPad*z+2, ox+r.Left+r.Width-3
			}

			// Off the text, the pin moves.
			down(p, 2, 2, host.Modifiers{})
			if !p.dragging || p.htmlPressed || p.plain.pressed {
				fail(p, "pressing its corner did not move it")
			}
			up(p, 2, 2)
			// With Alt, even on the text.
			down(p, x0, lineY, host.Modifiers{Alt: true})
			if !p.dragging {
				fail(p, "Alt+pressing its text did not move it")
			}
			up(p, x0, lineY)

			// On the text, dragging selects.
			drag(p, x0, lineY, x1, lineY)
			if p.dragging {
				fail(p, "dragging on its text moved it")
			}
			sel := p.selectedText()
			if want := all[:5]; !strings.HasPrefix(sel, want) || strings.Contains(sel, "第二") {
				fail(p, "dragging along its first line selected %q, want the line", sel)
			}

			// A double-click selects a word and leaves the pin open.
			down(p, x1, lineY, host.Modifiers{})
			up(p, x1, lineY)
			if !p.richText() {
				p.handleEvent(host.Event{Kind: host.EventMouseDoubleClick, Button: host.ButtonLeft, X: x1, Y: lineY})
			} else {
				p.handleEvent(host.Event{Kind: host.EventMouseDoubleClick, Button: host.ButtonLeft, X: x0 + 4, Y: lineY})
			}
			up(p, x1, lineY)
			if p.win.Closed() {
				fail(p, "a double-click on its text closed it")
				continue
			}
			if sel := p.selectedText(); sel != word {
				fail(p, "a double-click selected %q, want %q", sel, word)
			}

			// Ctrl+A selects it all.
			key(p, 'A', true)
			if sel := p.selectedText(); sel != all {
				fail(p, "Ctrl+A selected %q, want all of %q", sel, all)
			}
			// Highlighted in the theme's selection colour, not the engine's light blue.
			if im, err := p.win.CaptureGPU(); err == nil {
				n := 0
				for i := 0; i+3 < len(im.Pix); i += 4 {
					if im.Pix[i] == 180 && im.Pix[i+1] == 213 && im.Pix[i+2] == 255 {
						n++
					}
				}
				if n > 0 {
					fail(p, "%d pixels of its selection are the engine's light blue", n)
				}
			}

			// Shift+click extends a selection.
			if !p.richText() {
				drag(p, x0, lineY, x0+20*z, lineY)
				first := p.selectedText()
				down(p, x1, lineY, host.Modifiers{Shift: true})
				up(p, x1, lineY)
				if sel := p.selectedText(); len(sel) <= len(first) || !strings.HasPrefix(sel, first) {
					fail(p, "Shift+click after selecting %q selected %q", first, sel)
				}
			}
			snapPin(p, "textpin_selected_"+fmt.Sprint(p.richText())+".png")
		}
		return errs
	})
}
