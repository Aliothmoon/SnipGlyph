//go:build windows

package ui

import (
	"image"
	"image/color"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/ai"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/ocr"
	"SnipGlyph/internal/recog"
)

var procPostMessageW = windows.NewLazySystemDLL("user32.dll").NewProc("PostMessageW")

// The translate window's 原图译图 view shows the capture at 1:1 physical pixels, split
// against its translation, and the mouse wheel zooms it.
func TestTranslateWindowZoomGPU(t *testing.T) {
	requireUITests(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"[\"你好，世界\",\"第二行译文\"]"}}]}`))
	}))
	defer srv.Close()

	img := image.NewNRGBA(image.Rect(0, 0, 360, 140))
	for y := 0; y < 140; y++ {
		for x := 0; x < 360; x++ {
			c := uint8(245)
			if (x/6+y/6)%2 == 0 && y > 20 && y < 120 {
				c = 40 // a pattern that changes visibly when zoomed
			}
			img.SetNRGBA(x, y, color.NRGBA{c, c, c, 255})
		}
	}
	quad := func(x0, y0, x1, y1 float32) ocr.Quad {
		return ocr.Quad{{X: x0, Y: y0}, {X: x1, Y: y0}, {X: x1, Y: y1}, {X: x0, Y: y1}}
	}
	res := ocr.Result{Lines: []ocr.Line{
		{Text: "Hello, world", Box: quad(20, 24, 200, 54)},
		{Text: "Second line", Box: quad(20, 84, 220, 114)},
	}}
	client := ai.NewClient(ai.Config{Provider: ai.ProviderOpenAI, BaseURL: srv.URL, Model: "test"})

	var win *host.Window
	var openErr error
	Do(func() {
		win, openErr = recog.OpenTranslateWindow(img, res, "", client, "zh", "en", recog.CommonCallbacks{})
	})
	if openErr != nil {
		t.Fatalf("open translate window: %v", openErr)
	}
	defer Do(func() {
		if win != nil && !win.Closed() {
			win.Close()
		}
	})
	time.Sleep(900 * time.Millisecond) // the fade-in and the stub translation

	capture := func(name string) *image.RGBA {
		var out *image.RGBA
		Do(func() {
			win.RenderNow()
			if shot, err := win.CaptureGPU(); err == nil {
				out = toRGBA(shot)
			}
			snapWindowIfRequested(t, win, name)
		})
		if out == nil {
			t.Fatalf("capture %s failed", name)
		}
		return out
	}
	before := capture("translate_compare.png")

	// Two wheel notches over the middle of the view zoom in.
	var hwnd uintptr
	var b image.Rectangle
	Do(func() { hwnd, b = win.HWND(), win.BoundsPx() })
	cx, cy := (b.Min.X+b.Max.X)/2, (b.Min.Y+b.Max.Y)/2+40
	for i := 0; i < 2; i++ {
		procPostMessageW.Call(hwnd, 0x020A, uintptr(120)<<16, uintptr(uint16(cx))|uintptr(uint16(cy))<<16)
	}
	time.Sleep(300 * time.Millisecond)
	after := capture("translate_compare_zoomed.png")

	changed := 0
	for i := 0; i+3 < len(before.Pix) && i+3 < len(after.Pix); i += 4 {
		if d := int(before.Pix[i]) - int(after.Pix[i]); d > 40 || d < -40 {
			changed++
		}
	}
	if changed < 2000 {
		t.Fatalf("the wheel changed only %d pixels; want the image zoomed", changed)
	}
}
