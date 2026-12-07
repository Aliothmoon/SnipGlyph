//go:build windows

package ui

import (
	"image"
	"testing"
)

func TestCenterIn(t *testing.T) {
	work := image.Rect(1920, 0, 3840, 1040)
	if got, want := centerIn(work, 960, 510), (Rect{X: 2400, Y: 265, Width: 960, Height: 510}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	small := image.Rect(0, 0, 800, 560)
	if got, want := centerIn(small, 960, 870), (Rect{X: 0, Y: 0, Width: 800, Height: 560}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestResizeAround(t *testing.T) {
	work := image.Rect(0, 0, 1920, 1040)
	tests := []struct {
		name string
		b    Rect
		w, h int
		want Rect
	}{
		{"keeps the centre", Rect{X: 480, Y: 265, Width: 960, Height: 510}, 1000, 870, Rect{X: 460, Y: 85, Width: 1000, Height: 870}},
		{"shrinks around the centre", Rect{X: 480, Y: 265, Width: 960, Height: 510}, 600, 300, Rect{X: 660, Y: 370, Width: 600, Height: 300}},
		{"pushed down from the top", Rect{X: 0, Y: 10, Width: 960, Height: 200}, 960, 600, Rect{X: 0, Y: 0, Width: 960, Height: 600}},
		{"pushed up from the bottom", Rect{X: 0, Y: 900, Width: 960, Height: 100}, 960, 600, Rect{X: 0, Y: 440, Width: 960, Height: 600}},
		{"clamped to the work area", Rect{X: 0, Y: 0, Width: 960, Height: 100}, 3000, 2000, Rect{X: 0, Y: 0, Width: 1920, Height: 1040}},
	}
	for _, tt := range tests {
		if got := resizeAround(tt.b, tt.w, tt.h, work); got != tt.want {
			t.Errorf("%s: got %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

func TestGrowDown(t *testing.T) {
	work := image.Rect(0, 0, 1920, 1040)
	b := Rect{X: 400, Y: 200, Width: 480, Height: 220}
	if got, want := growDown(b, 480, 500, work), (Rect{X: 400, Y: 200, Width: 480, Height: 500}); got != want {
		t.Errorf("growDown = %+v, want %+v", got, want)
	}
	low := Rect{X: 400, Y: 800, Width: 480, Height: 200}
	if got, want := growDown(low, 480, 500, work), (Rect{X: 400, Y: 540, Width: 480, Height: 500}); got != want {
		t.Errorf("growDown clamped = %+v, want %+v", got, want)
	}
}
