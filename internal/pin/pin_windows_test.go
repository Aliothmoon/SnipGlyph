//go:build windows

package pin

import (
	"image"
	"image/color"
	"os"
	"path/filepath"
	"testing"
	"time"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/gfx/host"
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

		// Spawn 4 pin types on UI thread!
		img := image.NewNRGBA(image.Rect(0, 0, 120, 80))
		for y := 0; y < 80; y++ {
			for x := 0; x < 120; x++ {
				img.SetNRGBA(x, y, color.NRGBA{40, 120, 220, 255})
			}
		}
		if err := mgr.PinImage(img, capture.Rect{Left: 100, Top: 100, Right: 220, Bottom: 180}, nil); err != nil {
			done <- err
			return
		}
		if err := mgr.PinText("Hello SnipGlyph Pin", "<b>Hello</b> SnipGlyph"); err != nil {
			done <- err
			return
		}
		if err := mgr.PinColor("#3B82F6"); err != nil {
			done <- err
			return
		}
		if err := mgr.PinFormula(`E = mc^2`); err != nil {
			done <- err
			return
		}

		go func() {
			time.Sleep(250 * time.Millisecond)
			host.Do(func() {
				mgr.CloseAll()
				mgr.Close()
				host.Exit(0)
			})
		}()

		host.Run()
		done <- nil
	}()

	if err := <-done; err != nil {
		t.Fatalf("live pin GPU test failed: %v", err)
	}
}
