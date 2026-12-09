package splitter

import (
	"image"
	"image/color"
	"testing"
)

func TestDetectSmartCutsAvoidsTextBands(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 200, 600))
	white := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	ink := color.NRGBA{R: 20, G: 20, B: 20, A: 255}
	for y := 0; y < 600; y++ {
		for x := 0; x < 200; x++ {
			inGap := y >= 270 && y <= 320
			if !inGap && (x/4)%2 == 0 {
				img.SetNRGBA(x, y, ink)
			} else {
				img.SetNRGBA(x, y, white)
			}
		}
	}
	cuts := DetectSmartCuts(img, AxisVertical, 300, 120)
	if len(cuts) != 1 {
		t.Fatalf("expected 1 smart cut, got %v", cuts)
	}
	if cuts[0] < 270 || cuts[0] > 320 {
		t.Fatalf("smart cut landed at %d outside whitespace gap [270..320]", cuts[0])
	}
}

func TestSplitImageOverlapAndGrid(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 100, 300))
	for y := 0; y < 300; y++ {
		for x := 0; x < 100; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(y % 256), G: uint8(x), B: 128, A: 255})
		}
	}

	slices := SplitImage(img, []int{150}, AxisVertical, 40)
	if len(slices) != 2 {
		t.Fatalf("got %d slices, want 2", len(slices))
	}
	if slices[0].Bounds().Dy() != 170 || slices[1].Bounds().Dy() != 170 {
		t.Fatalf("slice heights = (%d, %d), want (170, 170)", slices[0].Bounds().Dy(), slices[1].Bounds().Dy())
	}
	for dy := 0; dy < 40; dy++ {
		p0 := slices[0].NRGBAAt(10, 130+dy)
		p1 := slices[1].NRGBAAt(10, dy)
		if p0 != p1 {
			t.Fatalf("overlap mismatch at dy=%d: %+v vs %+v", dy, p0, p1)
		}
	}

	hc, vc := ComputeCuts(img, Options{Mode: ModeGrid, GridRows: 2, GridCols: 3})
	tiles := SplitGrid(img, hc, vc, 0)
	if len(tiles) != 6 {
		t.Fatalf("grid tiles = %d, want 6", len(tiles))
	}
}
