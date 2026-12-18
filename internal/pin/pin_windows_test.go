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

	"SnipGlyph/internal/annotate"
	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/native"
)

func TestPinWindowsLiveGPUSmoke(t *testing.T) {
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
				// Step C: Context menu item[0] is the checked "高亮边框" and toggles permanent highlight off & back on!
				menuItems := imgPin.buildContextMenuItems()
				if len(menuItems) == 0 || menuItems[0].Text != "高亮边框" || !menuItems[0].Checked {
					verifyErr = fmt.Errorf("expected menu item 0 to be a checked '高亮边框', got %+v", menuItems)
					return
				}
				menuItems[0].OnClick()
				if first := imgPin.buildContextMenuItems()[0]; imgPin.highlighted || first.Text != "高亮边框" || first.Checked {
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
					// The pin opens topmost mid-screen, so a stray wheel over it can change its
					// zoom before this runs; the expected ratio starts from whatever it is.
					z1 := formulaPin.rec.Zoom
					formulaPin.setZoom(2.0)
					w2, _ := formulaPin.targetWindowPx()
					if formulaPin.rec.Width != baseW {
						verifyErr = fmt.Errorf("formula rec.Width mutated from %d to %d during zoom", baseW, formulaPin.rec.Width)
						return
					}
					ratio := float64(w2) / float64(max(1, w1))
					if want := 2.0 / z1; math.Abs(ratio-want) > 0.125*want {
						verifyErr = fmt.Errorf("expected linear %.2fx formula window width from zoom %.2f to 2.0, got ratio=%.2f (w1=%d w2=%d)", want, z1, ratio, w1, w2)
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

// A two-stage crop stays inside the image even for a sliver at the edge of a zoomed pin,
// follows the pin's rotation, and Ctrl+Z / Ctrl+Y switch the whole crop back and forth.
func TestPinTwoStageCropBoundsRotationAndUndo(t *testing.T) {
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
		// Each pixel carries its own coordinates, so a crop shows which source pixels it took.
		img := image.NewNRGBA(image.Rect(0, 0, 120, 80))
		for y := 0; y < 80; y++ {
			for x := 0; x < 120; x++ {
				img.SetNRGBA(x, y, color.NRGBA{uint8(x), uint8(y), 0, 255})
			}
		}
		if err := mgr.PinImage(img, capture.Rect{Left: 100, Top: 100, Right: 220, Bottom: 180}, nil); err != nil {
			done <- err
			return
		}
		var verifyErr error
		go func() {
			time.Sleep(150 * time.Millisecond)
			host.Do(func() {
				defer func() {
					if r := recover(); r != nil {
						verifyErr = fmt.Errorf("crop panicked: %v", r)
					}
					mgr.CloseAll()
					mgr.Close()
					host.Exit(0)
				}()
				var p *PinWindow
				mgr.mu.Lock()
				for _, pw := range mgr.pins {
					if pw.rec.Kind == KindImage {
						p = pw
					}
				}
				mgr.mu.Unlock()
				if p == nil {
					verifyErr = fmt.Errorf("no image pin")
					return
				}
				orig := p.baseImg
				p.doc.Add(&annotate.Item{Tool: annotate.ToolGeometry, Rect: annotate.RectF{X: 100, Y: 60, W: 10, H: 10}})

				// 1. At 8x zoom an 8 DIP box in the bottom-right corner covers about one pixel.
				p.setZoom(8)
				wD, hD := p.win.WidthDIP(), p.win.HeightDIP()
				p.cropBoxDIP = gfx.Rect{X: wD - 9, Y: hD - 9, W: 9, H: 9}
				p.applyTwoStageCrop()
				if got := p.baseImg.Bounds(); got.Dx() != 4 || got.Dy() != 4 {
					verifyErr = fmt.Errorf("corner crop is %v, want 4x4 inside the image", got)
					return
				}
				if c := p.baseImg.NRGBAAt(3, 3); c.R != 119 || c.G != 79 {
					verifyErr = fmt.Errorf("corner crop ends at source pixel (%d,%d), want (119,79)", c.R, c.G)
					return
				}
				moved := p.doc.Items[0].Rect

				// 2. Ctrl+Z restores the image, its size and the annotation together; Ctrl+Y redoes.
				p.undoAction()
				if p.baseImg != orig || p.rec.Width != 120 || p.rec.Height != 80 {
					verifyErr = fmt.Errorf("undo left the image %v (%dx%d), want the original", p.baseImg.Bounds(), p.rec.Width, p.rec.Height)
					return
				}
				if r := p.doc.Items[0].Rect; r.X != 100 || r.Y != 60 {
					verifyErr = fmt.Errorf("undo left the annotation at %+v, want (100,60)", r)
					return
				}
				p.redoAction()
				if p.baseImg.Bounds().Dx() != 4 || p.doc.Items[0].Rect != moved {
					verifyErr = fmt.Errorf("redo did not bring the crop back: %v, annotation %+v", p.baseImg.Bounds(), p.doc.Items[0].Rect)
					return
				}
				p.undoAction()

				// 3. Rotated 90 degrees clockwise, the top-left quarter of the pin shows the source's
				//    bottom-left: x 0..60, y 40..80.
				p.setZoom(1)
				p.rec.Transform = TransformState{Rot90: 1}
				p.setZoom(1)
				wD, hD = p.win.WidthDIP(), p.win.HeightDIP()
				p.cropBoxDIP = gfx.Rect{X: 0, Y: 0, W: wD / 2, H: hD / 2}
				p.applyTwoStageCrop()
				first, last := p.baseImg.NRGBAAt(0, 0), p.baseImg.NRGBAAt(p.baseImg.Bounds().Dx()-1, p.baseImg.Bounds().Dy()-1)
				if first.R != 0 || first.G != 40 || last.R != 59 || last.G != 79 {
					verifyErr = fmt.Errorf("rotated crop spans source (%d,%d)..(%d,%d), want (0,40)..(59,79)", first.R, first.G, last.R, last.G)
					return
				}
			})
		}()
		host.Run()
		done <- verifyErr
	}()
	if err := <-done; err != nil {
		t.Fatalf("pin crop: %v", err)
	}
}
