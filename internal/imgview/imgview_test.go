//go:build windows

package imgview

import (
	"image"
	"image/color"
	"math"
	"sync/atomic"
	"testing"
	"time"

	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/imgcodec"
)

func TestCameraZoomModesAndCursorInvariant(t *testing.T) {
	cam := NewCamera()
	view := gfx.Rect{X: 0, Y: 40, W: 1000, H: 600}
	dpi := float32(144) // 150% DPI

	// ZoomAuto must not upscale a small 200x100 image above 1.0 physical pixels
	cam.Mode = ZoomAuto
	cam.ResetForImage(200, 100, view.W, view.H, dpi)
	if cam.Zoom != 1.0 {
		t.Fatalf("ZoomAuto small image expected 1.0, got %v", cam.Zoom)
	}

	// ZoomFit MUST scale a small 200x100 image up to fill viewport
	cam.Mode = ZoomFit
	cam.ResetForImage(200, 100, view.W, view.H, dpi)
	if cam.Zoom <= 1.0 {
		t.Fatalf("ZoomFit small image expected >1.0, got %v", cam.Zoom)
	}

	// ZoomLock must preserve exact zoom across ResetForImage
	cam.Mode = ZoomLock
	cam.Zoom = 2.5
	cam.ResetForImage(4000, 3000, view.W, view.H, dpi)
	if cam.Zoom != 2.5 {
		t.Fatalf("ZoomLock expected 2.5, got %v", cam.Zoom)
	}
	cam.LockPan = true
	cam.PanX, cam.PanY = 45, -30
	cam.ResetForImage(1000, 800, 600, 400, 96)
	if cam.PanX != 45 || cam.PanY != -30 {
		t.Fatalf("ZoomLock+LockPan did not preserve pan: (%v, %v)", cam.PanX, cam.PanY)
	}
	ch := ChannelRGBA
	for i := 0; i < 10; i++ {
		ch = ch.Next()
	}
	if ch != ChannelRGBA || ChannelProtanopia.Label() != "Protan" || ChannelDeuteranopia.Label() != "Deutan" || ChannelTritanopia.Label() != "Tritan" {
		t.Fatalf("CVD channel modes unexpected: ch=%v", ch)
	}

	// Cursor-anchored zoom invariant: image coordinate under cursor stays constant!
	cam.Mode = ZoomAuto
	cam.ResetForImage(2000, 1500, view.W, view.H, dpi)
	cx, cy := float32(310), float32(275)
	ix0, iy0, ok := cam.ScreenToImage(cx, cy, view, 2000, 1500, dpi)
	if !ok {
		t.Fatalf("cursor not inside image")
	}
	cam.ZoomWheel(240, cx, cy, view.X+view.W*0.5, view.Y+view.H*0.5, dpi)
	ix1, iy1, ok := cam.ScreenToImage(cx, cy, view, 2000, 1500, dpi)
	if !ok {
		t.Fatalf("cursor left image after zoom")
	}
	if math.Abs(float64(ix1-ix0)) > 0.05 || math.Abs(float64(iy1-iy0)) > 0.05 {
		t.Fatalf("cursor anchor drifted: (%.3f,%.3f) -> (%.3f,%.3f)", ix0, iy0, ix1, iy1)
	}
}

func TestTransformMatrixMatchesInversePixelAllCases(t *testing.T) {
	rawW, rawH := 7, 5
	for orient := uint8(1); orient <= 8; orient++ {
		for rot := 0; rot < 4; rot++ {
			for _, fh := range []bool{false, true} {
				for _, fv := range []bool{false, true} {
					xf := Transform{EXIFOrient: orient, Rot90: rot, FlipH: fh, FlipV: fv}
					dw, dh := xf.DisplaySize(rawW, rawH)
					m := xf.Matrix(rawW, rawH)
					for ry := 0; ry < rawH; ry++ {
						for rx := 0; rx < rawW; rx++ {
							// Transform pixel center (rx+0.5, ry+0.5) via GPU 3x2 matrix
							px, py := float32(rx)+0.5, float32(ry)+0.5
							dx := int(math.Floor(float64(px*m.M11 + py*m.M21 + m.M31)))
							dy := int(math.Floor(float64(px*m.M12 + py*m.M22 + m.M32)))
							if dx < 0 || dx >= dw || dy < 0 || dy >= dh {
								t.Fatalf("orient=%d rot=%d fh=%v fv=%v: (%d,%d)->(%d,%d) out of [%d,%d]", orient, rot, fh, fv, rx, ry, dx, dy, dw, dh)
							}
							brx, bry := xf.InversePixel(dx, dy, rawW, rawH)
							if brx != rx || bry != ry {
								t.Fatalf("orient=%d rot=%d fh=%v fv=%v: (%d,%d)->(%d,%d)->(%d,%d)", orient, rot, fh, fv, rx, ry, dx, dy, brx, bry)
							}
						}
					}
				}
			}
		}
	}
}

func TestOversizedLongScreenshotTileGrid(t *testing.T) {
	// Simulate a 1200 x 38000 long scrolling screenshot (>16384 D3D11 max texture limit!)
	tiles := BuildTileGrid(1200, 38000, 2048, 2)
	if len(tiles) != 19 {
		t.Fatalf("expected 19 vertical tiles, got %d", len(tiles))
	}
	coveredH := 0
	for i, tile := range tiles {
		if tile.SrcW != 1200 {
			t.Fatalf("tile %d width = %d", i, tile.SrcW)
		}
		if tile.PadX < 0 || tile.PadY < 0 || tile.PadX+tile.PadW > 1200 || tile.PadY+tile.PadH > 38000 {
			t.Fatalf("tile %d padded bounds out of image: %+v", i, tile)
		}
		// Interior tiles must include 2px top and bottom overlap for seam-free cubic filtering
		if i > 0 && tile.SrcY-tile.PadY != 2 {
			t.Fatalf("tile %d missing top overlap", i)
		}
		coveredH += tile.SrcH
	}
	if coveredH != 38000 {
		t.Fatalf("tiles covered height %d != 38000", coveredH)
	}
}

func noisePixels(w, h int) []byte {
	px := make([]byte, w*h*4)
	seed := uint32(1)
	for i := range px {
		seed = seed*1664525 + 1013904223
		px[i] = byte(seed >> 24)
	}
	return px
}

func TestBoxDownsample2xAveragesEachBlock(t *testing.T) {
	for _, size := range [][2]int{{2, 2}, {7, 5}, {640, 513}, {1023, 768}} {
		w, h := size[0], size[1]
		src := noisePixels(w, h)
		dw, dh, dst := boxDownsample2xBGRA(src, w, h)
		if dw != w/2 || dh != h/2 {
			t.Fatalf("%dx%d became %dx%d", w, h, dw, dh)
		}
		for i := range dst {
			x, y, c := i/4%dw*2, i/4/dw*2, i%4
			at := func(x, y int) int { return int(src[(y*w+x)*4+c]) }
			if want := byte((at(x, y) + at(x+1, y) + at(x, y+1) + at(x+1, y+1) + 2) / 4); dst[i] != want {
				t.Fatalf("%dx%d: byte %d is %d, want %d", w, h, i, dst[i], want)
			}
		}
	}
}

func BenchmarkBoxDownsample2x24MP(b *testing.B) {
	src := noisePixels(6000, 4000)
	for b.Loop() {
		boxDownsample2xBGRA(src, 6000, 4000)
	}
}

func BenchmarkOverview96MP(b *testing.B) {
	src := noisePixels(12000, 8000)
	for b.Loop() {
		boxDownsampleToMaxBGRA(src, 12000, 8000, 2048)
	}
}

func TestHistogramAndAdjustmentsPipeline(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 64, 48))
	for y := 0; y < 48; y++ {
		for x := 0; x < 64; x++ {
			v := uint8(40 + x*2)
			img.SetNRGBA(x, y, color.NRGBA{R: v, G: v / 2, B: 80, A: 255})
		}
	}
	dec := imgcodec.FromNRGBA(img)
	h := ComputeHistogram(dec)
	if h.Samples == 0 || h.MaxCount == 0 || h.MeanLuma <= 0 {
		t.Fatalf("unexpected empty histogram: %+v", h)
	}
	auto := AutoEnhanceFromHistogram(h)
	if auto.IsZero() {
		t.Fatalf("expected non-zero auto enhance params")
	}
	mat := auto.ColorMatrix()
	if mat.M[3][3] != 1 {
		t.Fatalf("expected alpha identity 1, got %v", mat.M[3][3])
	}
	baked := auto.ApplyToNRGBA(img)
	if baked == nil || baked.Bounds() != img.Bounds() {
		t.Fatalf("ApplyToNRGBA failed")
	}
}

// countingStream is an animation whose frames hold their own number.
type countingStream struct {
	side, frames int
	decoded      atomic.Int32
}

func (s *countingStream) Width() int      { return s.side }
func (s *countingStream) Height() int     { return s.side }
func (s *countingStream) FrameCount() int { return s.frames }
func (s *countingStream) LoopCount() int  { return 0 }
func (s *countingStream) Format() string  { return "GIF" }
func (s *countingStream) Close()          {}

func (s *countingStream) NextFrame() (imgcodec.AnimFrame, error) { return s.Seek(0) }

func (s *countingStream) Seek(i int) (imgcodec.AnimFrame, error) {
	s.decoded.Add(1)
	px := make([]byte, s.side*s.side*4)
	px[0] = byte(i)
	return imgcodec.AnimFrame{Width: s.side, Height: s.side, BGRA: px, Delay: 10 * time.Millisecond, Index: i}, nil
}

func TestAnimPlayerLoops(t *testing.T) {
	for _, tc := range []struct {
		name       string
		side       int
		decodeOnce bool
	}{
		{"short", 2, true},
		{"long", 1400, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &countingStream{side: tc.side, frames: 5}
			p := NewAnimPlayer(s)
			defer p.Close()
			due := make(chan struct{}, 1)
			p.SetOnFrameReady(func() { due <- struct{}{} })
			for shown, last := 0, 0; shown < 3*s.frames; {
				p.Advance(time.Now())
				if i := p.FrameIndex(); i != last {
					if i != (last+1)%s.frames || p.CurrentDecoded().PremulBGRA[0] != byte(i) {
						t.Fatalf("frame %d follows frame %d", i, last)
					}
					shown, last = shown+1, i
				}
				select {
				case <-due:
				case <-time.After(5 * time.Second):
					t.Fatal("no frame came due")
				}
			}
			if n := int(s.decoded.Load()); (n == s.frames) != tc.decodeOnce {
				t.Errorf("decoded %d frames of %d", n, s.frames)
			}
			p.Step(-1)
			if p.Playing() {
				t.Error("still playing after a step")
			}
		})
	}
}

func TestAnimPlayerWithOneFrameStaysStill(t *testing.T) {
	s := &countingStream{side: 2, frames: 1}
	p := NewAnimPlayer(s)
	defer p.Close()
	if p.TogglePlay() || p.Playing() || s.decoded.Load() != 1 {
		t.Errorf("playing %v after decoding %d frames", p.Playing(), s.decoded.Load())
	}
}

// The histogram of an animation's pixel-less placeholder is empty, not a panic.
func TestComputeHistogramSkipsPlaceholder(t *testing.T) {
	for _, alpha := range []bool{false, true} {
		dec := &imgcodec.DecodedImage{Width: 320, Height: 200, Meta: imgcodec.Meta{HasAlpha: alpha}}
		if h := ComputeHistogram(dec); h != (Histogram{}) {
			t.Errorf("hasAlpha=%v: histogram of a placeholder is not empty", alpha)
		}
	}
}
