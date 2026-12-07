//go:build windows

package pin

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/native"
)

func TestPinWindowsLiveGPUSmoke(t *testing.T) {
	if os.Getenv("SNIPGLYPH_UI_TESTS") == "" {
		t.Skip("set SNIPGLYPH_UI_TESTS=1 to run live GPU pin window tests")
	}
	done := make(chan error, 1)
	go func() {
		if err := host.Init(); err != nil {
			done <- err
			return
		}
		defer host.Shutdown()

		mgr, err := NewManager(ManagerOptions{
			StorePath: filepath.Join(t.TempDir(), "pins.db"),
		})
		if err != nil {
			done <- err
			return
		}

		img := image.NewNRGBA(image.Rect(0, 0, 140, 90))
		for y := 0; y < 90; y++ {
			for x := 0; x < 140; x++ {
				img.SetNRGBA(x, y, color.NRGBA{40, 120, 220, 255})
			}
		}
		if err := mgr.PinImage(img, capture.Rect{Left: 100, Top: 100, Right: 240, Bottom: 190}, nil); err != nil {
			done <- err
			return
		}
		if err := mgr.PinText("Hello SnipGlyph Pin", "<b>Hello</b> SnipGlyph"); err != nil {
			done <- err
			return
		}
		if err := mgr.PinColor("#0485F7"); err != nil {
			done <- err
			return
		}
		if err := mgr.PinFormula(`E = mc^2`); err != nil {
			done <- err
			return
		}

		var verifyErr error
		go func() {
			time.Sleep(120 * time.Millisecond)
			host.Do(func() {
				defer func() {
					mgr.CloseAll()
					mgr.Close()
					host.Exit(0)
				}()

				mgr.mu.Lock()
				var imgPin, formulaPin *PinWindow
				for _, pw := range mgr.pins {
					if !pw.highlighted {
						verifyErr = fmt.Errorf("expected newly spawned pin (%s) to default highlighted=true", pw.rec.Kind)
						mgr.mu.Unlock()
						return
					}
					if pw.rec.Kind == KindImage {
						imgPin = pw
					} else if pw.rec.Kind == KindFormula {
						formulaPin = pw
					}
				}
				mgr.mu.Unlock()

				if imgPin == nil {
					verifyErr = fmt.Errorf("missing KindImage pin window")
					return
				}

				// 1. Verify annotation mode right-click step-down (deselect tool -> close external annotBar)
				//    AND verify right-click menu item 0 ("✓ 高亮边框") toggles the permanent highlight border cleanly!
				imgPin.setAnnotating(true)
				if !imgPin.annotating || imgPin.annotBar == nil {
					verifyErr = fmt.Errorf("expected setAnnotating(true) to spawn external annotBar")
					return
				}
				// Step A: 1st right-click in annotation mode deselects active drawing tool
				imgPin.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonRight, X: 20, Y: 20})
				imgPin.handleEvent(host.Event{Kind: host.EventMouseUp, Button: host.ButtonRight, X: 20, Y: 20})
				if !imgPin.annotating || imgPin.annotTool != 0 {
					verifyErr = fmt.Errorf("step A right-click expected annotating=true & annotTool=None, got annotating=%v tool=%v",
						imgPin.annotating, imgPin.annotTool)
					return
				}
				// Step B: 2nd right-click closes external annotBar while keeping permanent highlighted=true
				imgPin.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonRight, X: 20, Y: 20})
				imgPin.handleEvent(host.Event{Kind: host.EventMouseUp, Button: host.ButtonRight, X: 20, Y: 20})
				if imgPin.annotating || imgPin.annotBar != nil || !imgPin.highlighted {
					verifyErr = fmt.Errorf("step B right-click unexpected state: annotating=%v annotBar=%v highlighted=%v",
						imgPin.annotating, imgPin.annotBar != nil, imgPin.highlighted)
					return
				}
				// Step C: Context menu item[0] is "✓ 高亮边框" and toggles permanent highlight off & back on!
				menuItems := imgPin.buildContextMenuItems()
				if len(menuItems) == 0 || menuItems[0].Text != "✓ 高亮边框" {
					verifyErr = fmt.Errorf("expected menu item 0 to be '✓ 高亮边框', got %+v", menuItems)
					return
				}
				menuItems[0].OnClick()
				if imgPin.highlighted || imgPin.buildContextMenuItems()[0].Text != "高亮边框" {
					verifyErr = fmt.Errorf("expected menu item 0 click to disable highlight border")
					return
				}
				imgPin.buildContextMenuItems()[0].OnClick()
				if !imgPin.highlighted {
					verifyErr = fmt.Errorf("expected menu item 0 second click to re-enable highlight border")
					return
				}

				// 2. Verify Formula Pin zoom is strictly linear (not quadratic z^2) when native DLL is available.
				if formulaPin != nil && native.Available() && formulaPin.rec.Width > 0 {
					baseW := formulaPin.rec.Width
					w1, _ := formulaPin.targetWindowPx()
					formulaPin.setZoom(2.0)
					w2, _ := formulaPin.targetWindowPx()
					if formulaPin.rec.Width != baseW {
						verifyErr = fmt.Errorf("formula rec.Width mutated from %d to %d during zoom", baseW, formulaPin.rec.Width)
						return
					}
					ratio := float64(w2) / float64(max(1, w1))
					if math.Abs(ratio-2.0) > 0.25 {
						verifyErr = fmt.Errorf("expected linear ~2.0x formula window width at zoom=2.0, got ratio=%.2f (w1=%d w2=%d)", ratio, w1, w2)
						return
					}
				}
			})
		}()

		host.Run()
		done <- verifyErr
	}()

	if err := <-done; err != nil {
		t.Fatalf("live pin GPU test failed: %v", err)
	}
}
