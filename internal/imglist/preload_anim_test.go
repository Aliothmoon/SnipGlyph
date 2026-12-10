//go:build windows

package imglist

import (
	"bytes"
	"image"
	"image/color"
	"image/color/palette"
	"image/gif"
	"image/png"
	"testing"
	"time"

	"SnipGlyph/internal/imgcodec"
	"SnipGlyph/internal/native"
)

// An animated picture next to the current one (the clipboard viewer's in-memory gallery)
// is not preloaded as its first frame: the viewer would show that frame and never play it.
func TestPreloaderLeavesAnimatedMemoryEntriesToTheViewer(t *testing.T) {
	if !native.Available() {
		t.Skip("telling an animated GIF apart needs the native engine (run with cgo)")
	}
	var gifBuf bytes.Buffer
	anim := &gif.GIF{}
	for i := range 2 {
		fr := image.NewPaletted(image.Rect(0, 0, 8, 8), palette.Plan9)
		for p := range fr.Pix {
			fr.Pix[p] = uint8(i * 40)
		}
		anim.Image = append(anim.Image, fr)
		anim.Delay = append(anim.Delay, 10)
	}
	if err := gif.EncodeAll(&gifBuf, anim); err != nil {
		t.Fatal(err)
	}
	still := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	for i := range still.Pix {
		still.Pix[i] = 200
	}
	var pngBuf bytes.Buffer
	png.Encode(&pngBuf, still)
	stillNRGBA := func() (*imgcodec.DecodedImage, error) { return imgcodec.FromNRGBA(still), nil }
	firstFrame := func() (*imgcodec.DecodedImage, error) {
		g, err := gif.Decode(bytes.NewReader(gifBuf.Bytes()))
		if err != nil {
			return nil, err
		}
		n := image.NewNRGBA(g.Bounds())
		for y := range 8 {
			for x := range 8 {
				n.Set(x, y, color.NRGBAModel.Convert(g.At(x, y)))
			}
		}
		return imgcodec.FromNRGBA(n), nil
	}
	col := NewCollection(SortName, false)
	col.OpenMemory([]Entry{
		{Key: "still-0", Title: "still", Load: stillNRGBA, LoadRaw: func() ([]byte, error) { return pngBuf.Bytes(), nil }},
		{Key: "gif-1", Title: "GIF", Load: firstFrame, LoadRaw: func() ([]byte, error) { return gifBuf.Bytes(), nil }},
		{Key: "still-2", Title: "still", Load: stillNRGBA, LoadRaw: func() ([]byte, error) { return pngBuf.Bytes(), nil }},
	}, 0)

	pre := NewSpiralPreloader(64)
	pre.ScheduleAround(col, 0, false) // neighbours in order: the GIF, then the still
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := pre.Get("still-2"); ok {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, ok := pre.Get("still-2"); !ok {
		t.Fatal("the still neighbour was not preloaded")
	}
	if img, ok := pre.Get("gif-1"); ok {
		t.Fatalf("the animated GIF was preloaded as a %v still frame", img.Meta.Kind)
	}
}
