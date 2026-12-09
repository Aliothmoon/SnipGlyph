package pin

import (
	"image"
	"sort"
)

// AlignMode selects one of the 8 multi-pin alignment / distribution operations.
type AlignMode int

const (
	AlignLeft AlignMode = iota
	AlignCenterX
	AlignRight
	AlignTop
	AlignCenterY
	AlignBottom
	DistributeH
	DistributeV
)

// AlignPinRects computes new top-left window positions for a set of selected pin rectangles.
// The returned slice has the same order and length as rects.
func AlignPinRects(rects []image.Rectangle, mode AlignMode) []image.Point {
	n := len(rects)
	out := make([]image.Point, n)
	for i, r := range rects {
		out[i] = r.Min
	}
	if n < 2 {
		return out
	}

	minX, minY := rects[0].Min.X, rects[0].Min.Y
	maxX, maxY := rects[0].Max.X, rects[0].Max.Y
	for _, r := range rects[1:] {
		if r.Min.X < minX {
			minX = r.Min.X
		}
		if r.Min.Y < minY {
			minY = r.Min.Y
		}
		if r.Max.X > maxX {
			maxX = r.Max.X
		}
		if r.Max.Y > maxY {
			maxY = r.Max.Y
		}
	}

	switch mode {
	case AlignLeft:
		for i := range rects {
			out[i].X = minX
		}
	case AlignCenterX:
		cx := (minX + maxX) / 2
		for i, r := range rects {
			out[i].X = cx - r.Dx()/2
		}
	case AlignRight:
		for i, r := range rects {
			out[i].X = maxX - r.Dx()
		}
	case AlignTop:
		for i := range rects {
			out[i].Y = minY
		}
	case AlignCenterY:
		cy := (minY + maxY) / 2
		for i, r := range rects {
			out[i].Y = cy - r.Dy()/2
		}
	case AlignBottom:
		for i, r := range rects {
			out[i].Y = maxY - r.Dy()
		}
	case DistributeH:
		if n < 3 {
			return out
		}
		idx := make([]int, n)
		totalW := 0
		for i, r := range rects {
			idx[i] = i
			totalW += r.Dx()
		}
		sort.SliceStable(idx, func(a, b int) bool {
			return rects[idx[a]].Min.X < rects[idx[b]].Min.X
		})
		first := rects[idx[0]]
		last := rects[idx[n-1]]
		span := last.Max.X - first.Min.X
		gap := float64(span-totalW) / float64(n-1)
		cur := float64(first.Min.X)
		for k, i := range idx {
			if k == 0 {
				out[i].X = first.Min.X
			} else if k == n-1 {
				out[i].X = last.Min.X
			} else {
				out[i].X = int(cur + 0.5)
			}
			cur += float64(rects[i].Dx()) + gap
		}
	case DistributeV:
		if n < 3 {
			return out
		}
		idx := make([]int, n)
		totalH := 0
		for i, r := range rects {
			idx[i] = i
			totalH += r.Dy()
		}
		sort.SliceStable(idx, func(a, b int) bool {
			return rects[idx[a]].Min.Y < rects[idx[b]].Min.Y
		})
		first := rects[idx[0]]
		last := rects[idx[n-1]]
		span := last.Max.Y - first.Min.Y
		gap := float64(span-totalH) / float64(n-1)
		cur := float64(first.Min.Y)
		for k, i := range idx {
			if k == 0 {
				out[i].Y = first.Min.Y
			} else if k == n-1 {
				out[i].Y = last.Min.Y
			} else {
				out[i].Y = int(cur + 0.5)
			}
			cur += float64(rects[i].Dy()) + gap
		}
	}
	return out
}
