// Package capture freezes the screen and lets the user pick a region of it,
// by dragging a rectangle or by clicking the window or control under the
// cursor.
package capture

import (
	"math"
	"slices"
)

// Rect is a half-open pixel rectangle: Right and Bottom are exclusive.
type Rect struct {
	Left, Top, Right, Bottom int
}

// rectFromPoints spans two points, including both.
func rectFromPoints(ax, ay, bx, by int) Rect {
	return Rect{min(ax, bx), min(ay, by), max(ax, bx) + 1, max(ay, by) + 1}
}

func (r Rect) Dx() int     { return r.Right - r.Left }
func (r Rect) Dy() int     { return r.Bottom - r.Top }
func (r Rect) Empty() bool { return r.Dx() <= 0 || r.Dy() <= 0 }
func (r Rect) area() int {
	if r.Empty() {
		return 0
	}
	return r.Dx() * r.Dy()
}

func (r Rect) Contains(x, y int) bool {
	return x >= r.Left && x < r.Right && y >= r.Top && y < r.Bottom
}

func (r Rect) Intersect(o Rect) Rect {
	i := Rect{max(r.Left, o.Left), max(r.Top, o.Top), min(r.Right, o.Right), min(r.Bottom, o.Bottom)}
	if i.Empty() {
		return Rect{}
	}
	return i
}

func (r Rect) Union(o Rect) Rect {
	switch {
	case r.Empty():
		return o
	case o.Empty():
		return r
	}
	return Rect{min(r.Left, o.Left), min(r.Top, o.Top), max(r.Right, o.Right), max(r.Bottom, o.Bottom)}
}

// Outset grows r by n on every side.
func (r Rect) Outset(n int) Rect {
	return Rect{r.Left - n, r.Top - n, r.Right + n, r.Bottom + n}
}

func (r Rect) Add(dx, dy int) Rect {
	return Rect{r.Left + dx, r.Top + dy, r.Right + dx, r.Bottom + dy}
}

// window is a top-level window as seen when the screen was frozen.
type window struct {
	hwnd     uintptr // underlying Win32 HWND (for deadlock-free UIA ElementFromHandle)
	rect     Rect
	children []Rect // descendant windows, already clipped to rect
	desktop  bool   // the shell's desktop: pick the monitor instead
}

// layout is everything clickable, in overlay client coordinates.
type layout struct {
	windows  []window // z-order, topmost first
	monitors []Rect
}

// chainAt lists the rectangles under (x, y) from smallest to largest: the
// controls of the topmost window there, the window itself, its monitor.
// windowHWNDAt returns the topmost non-desktop underlying window HWND at overlay coords (x, y).
func (l layout) windowHWNDAt(x, y int) uintptr {
	for _, w := range l.windows {
		if w.rect.Contains(x, y) {
			if w.desktop {
				return 0
			}
			return w.hwnd
		}
	}
	return 0
}

func (l layout) chainAt(x, y int) []Rect {
	var out []Rect
	for _, w := range l.windows {
		if !w.rect.Contains(x, y) {
			continue
		}
		if !w.desktop {
			for _, c := range w.children {
				if c.Contains(x, y) {
					out = append(out, c)
				}
			}
			out = append(out, w.rect)
		}
		break
	}
	for _, m := range l.monitors {
		if m.Contains(x, y) {
			out = append(out, m)
			break
		}
	}
	slices.SortStableFunc(out, func(a, b Rect) int { return a.area() - b.area() })
	return slices.Compact(out)
}

// StandardAspectRatio represents a canonical photography / presentation aspect ratio.
type StandardAspectRatio struct {
	Label string
	Ratio float64
}

// StandardAspectRatios are the presets snapped to by pressing Q during selection.
var StandardAspectRatios = []StandardAspectRatio{
	{Label: "1:1", Ratio: 1.0},
	{Label: "3:2", Ratio: 3.0 / 2.0},
	{Label: "4:3", Ratio: 4.0 / 3.0},
	{Label: "16:9", Ratio: 16.0 / 9.0},
	{Label: "9:16", Ratio: 9.0 / 16.0},
}

// SnapStandardAspect returns the closest standard aspect ratio (by log-ratio distance) for w x h.
func SnapStandardAspect(w, h int) (float64, string) {
	if w <= 0 || h <= 0 {
		return 1.0, "1:1"
	}
	cur := math.Log(float64(w) / float64(h))
	best := StandardAspectRatios[0]
	bestDist := math.Abs(cur - math.Log(best.Ratio))
	for _, cand := range StandardAspectRatios[1:] {
		if d := math.Abs(cur - math.Log(cand.Ratio)); d < bestDist {
			best = cand
			bestDist = d
		}
	}
	return best.Ratio, best.Label
}

// SnapRectToAspect adjusts r to match ratio (w/h) while staying clamped inside bounds.
func SnapRectToAspect(r Rect, ratio float64, bounds Rect) Rect {
	if r.Empty() || ratio <= 0 {
		return r
	}
	w := max(4, r.Dx())
	h := max(4, int(math.Round(float64(w)/ratio)))
	out := Rect{Left: r.Left, Top: r.Top, Right: r.Left + w, Bottom: r.Top + h}
	if !bounds.Empty() {
		if out.Bottom > bounds.Bottom {
			availH := max(4, bounds.Bottom-out.Top)
			out.Bottom = out.Top + availH
			out.Right = out.Left + max(4, int(math.Round(float64(availH)*ratio)))
		}
		if out.Right > bounds.Right {
			availW := max(4, bounds.Right-out.Left)
			out.Right = out.Left + availW
			out.Bottom = out.Top + max(4, int(math.Round(float64(availW)/ratio)))
		}
		out = out.Intersect(bounds)
	}
	return out
}
