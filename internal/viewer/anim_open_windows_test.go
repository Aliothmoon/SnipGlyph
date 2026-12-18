//go:build windows

package viewer

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"os"
	"path/filepath"
	"testing"
	"time"

	"SnipGlyph/internal/gfx/host"
)

// Opening an animated GIF must not crash: its placeholder image has a size but no pixels,
// and the palette and histogram workers used to slice that empty buffer in a goroutine.
func TestOpenAnimatedGIFDoesNotCrash(t *testing.T) {
	requireUITests(t)
	pal := color.Palette{color.RGBA{255, 0, 0, 255}, color.RGBA{0, 0, 255, 255}}
	var buf bytes.Buffer
	g := &gif.GIF{}
	for i := range 2 {
		fr := image.NewPaletted(image.Rect(0, 0, 320, 200), pal)
		for j := range fr.Pix {
			fr.Pix[j] = uint8(i)
		}
		g.Image = append(g.Image, fr)
		g.Delay = append(g.Delay, 10)
	}
	if err := gif.EncodeAll(&buf, g); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "anim.gif")
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	m := NewManager(Settings{}, nil, Callbacks{})
	var w *Window
	var openErr error
	host.Do(func() { w, openErr = m.OpenFiles([]string{path}, OpenOptions{}) })
	if openErr != nil || w == nil {
		t.Fatalf("OpenFiles: %v", openErr)
	}
	defer host.Do(func() { w.Close() })
	// Long enough for the decode, the palette and the histogram workers to run.
	time.Sleep(1500 * time.Millisecond)
	var loadErr string
	var frames int
	host.Do(func() { loadErr, frames = w.loadErr, w.curMeta.FrameCount })
	if loadErr != "" {
		t.Errorf("load error: %s", loadErr)
	}
	if frames < 2 {
		t.Errorf("opened as %d frame(s), want the animation", frames)
	}
}
