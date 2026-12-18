//go:build windows

package viewer

import (
	"bufio"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/imglist"
)

// The filmstrip loads the open image's thumbnail first, then its neighbours, and
// goes on to the ones just off screen so that scrolling a little shows them at once.
func TestFilmstripLoadsThumbnailsAroundTheOpenImage(t *testing.T) {
	requireUITests(t)
	const n, open = 60, 30
	dir := t.TempDir()
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	for i := range n {
		im := image.NewNRGBA(image.Rect(0, 0, 800, 600))
		for p := 0; p < len(im.Pix); p += 4 {
			im.Pix[p], im.Pix[p+1], im.Pix[p+2], im.Pix[p+3] = uint8(i*4), 90, uint8(255-i*4), 255
		}
		f, err := os.Create(filepath.Join(dir, fmt.Sprintf("img_%02d.png", i)))
		if err != nil {
			t.Fatal(err)
		}
		bw := bufio.NewWriter(f)
		err = enc.Encode(bw, im)
		if err == nil {
			err = bw.Flush()
		}
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
	}

	m := NewManager(DefaultSettings(), nil, Callbacks{})
	var w *Window
	var openErr error
	host.Do(func() {
		w, openErr = m.OpenFiles([]string{filepath.Join(dir, fmt.Sprintf("img_%02d.png", open))}, OpenOptions{})
	})
	if openErr != nil || w == nil {
		t.Fatalf("OpenFiles: %v", openErr)
	}
	defer host.Do(func() { w.Close() })

	// The folder listing fills in asynchronously.
	var ents []imglist.Entry
	var active int
	deadline := time.Now().Add(10 * time.Second)
	for len(ents) < n || active != open {
		if time.Now().After(deadline) {
			t.Fatalf("folder listed %d of %d images, active %d", len(ents), n, active)
		}
		time.Sleep(10 * time.Millisecond)
		host.Do(func() { ents, active, _ = w.col.SliceRange(0, n, nil) })
	}

	// The hidden desktop has no frame clock: render by hand, noting the frame
	// each thumbnail became ready in.
	readyAt := map[string]int{}
	var firstVis, lastVis int
	for frame := 0; len(readyAt) < n; frame++ {
		if time.Now().After(deadline) {
			t.Fatalf("only %d of %d thumbnails ready", len(readyAt), n)
		}
		host.Do(func() {
			w.win.RenderNow()
			fr := w.filmstripRect()
			step := filmThumbW + filmGap
			firstVis = int((w.filmScrollX - filmGap) / step)
			lastVis = int((w.filmScrollX + fr.W) / step)
			for _, e := range ents {
				if _, ok := readyAt[e.Key]; !ok && w.thumbs.Ready(e.Key) {
					readyAt[e.Key] = frame
				}
			}
		})
		time.Sleep(3 * time.Millisecond)
	}
	if firstVis <= 0 || lastVis >= n-1 {
		t.Fatalf("filmstrip shows %d..%d of %d: the test needs images off screen at both ends", firstVis, lastVis, n)
	}
	cur := readyAt[ents[open].Key]
	for _, far := range []int{0, n - 1} {
		if readyAt[ents[far].Key] < cur {
			t.Errorf("off-screen thumbnail %d (frame %d) was ready before the open image's (frame %d)", far, readyAt[ents[far].Key], cur)
		}
	}
}
