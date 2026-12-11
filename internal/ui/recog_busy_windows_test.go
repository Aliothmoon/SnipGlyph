//go:build windows

package ui

import (
	"bytes"
	"image"
	"image/color"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"SnipGlyph/internal/ai"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/recog"
)

// The AI table window spins a progress ring while the model works, and stops redrawing
// once the table arrives.
func TestTableRecognitionShowsProgressRingGPU(t *testing.T) {
	requireUITests(t)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"rows\":[[\"a\",\"b\"],[\"c\",\"d\"]]}"}}]}`))
	}))
	defer srv.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()

	img := image.NewNRGBA(image.Rect(0, 0, 120, 60))
	for i := range img.Pix {
		img.Pix[i] = 0xFF
	}
	client := ai.NewClient(ai.Config{Provider: ai.ProviderOpenAI, BaseURL: srv.URL, Model: "test", Vision: true})

	var win *host.Window
	var openErr error
	Do(func() { win, openErr = recog.OpenTableWindow(img, client, recog.CommonCallbacks{}) })
	if openErr != nil {
		t.Fatalf("open table window: %v", openErr)
	}
	defer Do(func() {
		if win != nil && !win.Closed() {
			win.Close()
		}
	})

	capture := func(name string) *image.RGBA {
		var out *image.RGBA
		Do(func() {
			if img, err := win.CaptureGPU(); err == nil {
				out = toRGBA(img)
			}
			snapWindowIfRequested(t, win, name)
		})
		if out == nil {
			t.Fatalf("capture %s failed", name)
		}
		return out
	}

	animating := func() (on bool) {
		Do(func() { on = win.Animating() })
		return on
	}

	time.Sleep(700 * time.Millisecond) // past the fade-in
	if !animating() {
		t.Fatal("the busy table window stopped asking for frames")
	}
	a := capture("table_busy_a.png")
	time.Sleep(250 * time.Millisecond)
	b := capture("table_busy_b.png")
	if bytes.Equal(a.Pix, b.Pix) {
		t.Fatal("the busy table window did not move between frames 250 ms apart")
	}

	close(release)
	time.Sleep(600 * time.Millisecond)
	if animating() {
		t.Fatal("the table window kept asking for frames after the result arrived")
	}
	c := capture("table_done_a.png")
	time.Sleep(250 * time.Millisecond)
	d := capture("table_done_b.png")
	if !bytes.Equal(c.Pix, d.Pix) {
		t.Fatal("the table window still changes after the result arrived")
	}
	if bytes.Equal(b.Pix, c.Pix) {
		t.Fatal("the table window did not leave the busy state after the result arrived")
	}
}

func toRGBA(img image.Image) *image.RGBA {
	if r, ok := img.(*image.RGBA); ok {
		return r
	}
	b := img.Bounds()
	out := image.NewRGBA(b)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			out.Set(x, y, color.RGBAModel.Convert(img.At(x, y)))
		}
	}
	return out
}
