// Package splitter splits tall or wide screenshots into clean slices using smart
// whitespace-valley detection, equal counts, fixed pixels/percent, or MxN grids,
// with configurable pixel overlap to avoid cutting lines mid-sentence.
package splitter

import (
	"image"
	"math"
	"sort"
)

type Axis uint8

const (
	AxisVertical Axis = iota
	AxisHorizontal
)

type Mode uint8

const (
	ModeSmart Mode = iota
	ModeEqual
	ModeFixedPx
	ModePercent
	ModeGrid
)

type Options struct {
	Mode       Mode
	Axis       Axis
	Count      int
	FixedPx    int
	Percent    float64
	GridRows   int
	GridCols   int
	OverlapPx  int
	MinSlicePx int
}

func DefaultOptions() Options {
	return Options{
		Mode:       ModeSmart,
		Axis:       AxisVertical,
		Count:      3,
		FixedPx:    1200,
		Percent:    33.33,
		GridRows:   2,
		GridCols:   2,
		OverlapPx:  0,
		MinSlicePx: 160,
	}
}

func ComputeCuts(img *image.NRGBA, opts Options) (hCuts, vCuts []int) {
	if img == nil || img.Bounds().Empty() {
		return nil, nil
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	switch opts.Mode {
	case ModeGrid:
		rows := max(1, opts.GridRows)
		cols := max(1, opts.GridCols)
		for r := 1; r < rows; r++ {
			hCuts = append(hCuts, int(math.Round(float64(h)*float64(r)/float64(rows))))
		}
		for c := 1; c < cols; c++ {
			vCuts = append(vCuts, int(math.Round(float64(w)*float64(c)/float64(cols))))
		}
		return sanitizeCuts(hCuts, h), sanitizeCuts(vCuts, w)
	case ModeEqual:
		n := max(2, opts.Count)
		dim := h
		if opts.Axis == AxisHorizontal {
			dim = w
		}
		var cuts []int
		for i := 1; i < n; i++ {
			cuts = append(cuts, int(math.Round(float64(dim)*float64(i)/float64(n))))
		}
		cuts = sanitizeCuts(cuts, dim)
		if opts.Axis == AxisHorizontal {
			return nil, cuts
		}
		return cuts, nil
	case ModeFixedPx:
		step := max(16, opts.FixedPx)
		dim := h
		if opts.Axis == AxisHorizontal {
			dim = w
		}
		var cuts []int
		for pos := step; pos < dim; pos += step {
			cuts = append(cuts, pos)
		}
		cuts = sanitizeCuts(cuts, dim)
		if opts.Axis == AxisHorizontal {
			return nil, cuts
		}
		return cuts, nil
	case ModePercent:
		pct := opts.Percent
		if pct <= 1 || pct >= 100 {
			pct = 50
		}
		dim := h
		if opts.Axis == AxisHorizontal {
			dim = w
		}
		step := max(16.0, float64(dim)*pct/100.0)
		var cuts []int
		for pos := step; pos < float64(dim)-4; pos += step {
			cuts = append(cuts, int(math.Round(pos)))
		}
		cuts = sanitizeCuts(cuts, dim)
		if opts.Axis == AxisHorizontal {
			return nil, cuts
		}
		return cuts, nil
	default:
		target := opts.FixedPx
		if target <= 0 {
			target = 1200
		}
		minSlice := opts.MinSlicePx
		if minSlice <= 0 {
			minSlice = max(64, target/4)
		}
		cuts := DetectSmartCuts(img, opts.Axis, target, minSlice)
		if opts.Axis == AxisHorizontal {
			return nil, cuts
		}
		return cuts, nil
	}
}

func DetectSmartCuts(img *image.NRGBA, axis Axis, targetSlicePx, minSlicePx int) []int {
	if img == nil || img.Bounds().Empty() {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	dim := h
	if axis == AxisHorizontal {
		dim = w
	}
	if targetSlicePx <= 0 {
		targetSlicePx = 1200
	}
	if minSlicePx <= 0 {
		minSlicePx = max(48, targetSlicePx/4)
	}
	if dim <= targetSlicePx+minSlicePx/2 {
		return nil
	}

	energy := make([]float64, dim)
	if axis == AxisVertical {
		stepX := max(1, w/256)
		for y := 0; y < h; y++ {
			row := img.Pix[y*img.Stride:]
			var sum, sumSq, grad, prevL float64
			cnt := 0
			for x := 0; x < w; x += stepX {
				o := x * 4
				l := 0.299*float64(row[o]) + 0.587*float64(row[o+1]) + 0.114*float64(row[o+2])
				sum += l
				sumSq += l * l
				if cnt > 0 {
					grad += math.Abs(l - prevL)
				}
				prevL = l
				cnt++
			}
			if cnt > 0 {
				mean := sum / float64(cnt)
				variance := max(0, sumSq/float64(cnt)-mean*mean)
				energy[y] = grad/float64(cnt) + math.Sqrt(variance)*0.6
			}
		}
	} else {
		stepY := max(1, h/256)
		for x := 0; x < w; x++ {
			var sum, sumSq, grad, prevL float64
			cnt := 0
			for y := 0; y < h; y += stepY {
				o := y*img.Stride + x*4
				l := 0.299*float64(img.Pix[o]) + 0.587*float64(img.Pix[o+1]) + 0.114*float64(img.Pix[o+2])
				sum += l
				sumSq += l * l
				if cnt > 0 {
					grad += math.Abs(l - prevL)
				}
				prevL = l
				cnt++
			}
			if cnt > 0 {
				mean := sum / float64(cnt)
				variance := max(0, sumSq/float64(cnt)-mean*mean)
				energy[x] = grad/float64(cnt) + math.Sqrt(variance)*0.6
			}
		}
	}

	smooth := make([]float64, dim)
	for i := 0; i < dim; i++ {
		lo := max(0, i-2)
		hi := min(dim-1, i+2)
		var acc float64
		for j := lo; j <= hi; j++ {
			acc += energy[j]
		}
		smooth[i] = acc / float64(hi-lo+1)
	}

	var cuts []int
	searchRad := max(24, int(float64(targetSlicePx)*0.32))
	prev := 0
	for {
		ideal := prev + targetSlicePx
		if ideal >= dim-minSlicePx {
			break
		}
		lo := max(prev+minSlicePx, ideal-searchRad)
		hi := min(dim-minSlicePx, ideal+searchRad)
		if lo >= hi {
			break
		}
		bestPos := ideal
		bestScore := math.MaxFloat64
		for p := lo; p <= hi; p++ {
			distPenalty := math.Abs(float64(p-ideal)) / float64(max(1, searchRad)) * 2.5
			score := smooth[p] + distPenalty
			if score < bestScore {
				bestScore = score
				bestPos = p
			}
		}
		cuts = append(cuts, bestPos)
		prev = bestPos
	}
	return sanitizeCuts(cuts, dim)
}

func sanitizeCuts(cuts []int, limit int) []int {
	if len(cuts) == 0 || limit <= 1 {
		return nil
	}
	cp := append([]int(nil), cuts...)
	sort.Ints(cp)
	out := cp[:0]
	for _, c := range cp {
		if c <= 0 || c >= limit {
			continue
		}
		if len(out) > 0 && out[len(out)-1] == c {
			continue
		}
		out = append(out, c)
	}
	return out
}

func SplitImage(img *image.NRGBA, cuts []int, axis Axis, overlapPx int) []*image.NRGBA {
	if axis == AxisHorizontal {
		return SplitGrid(img, nil, cuts, overlapPx)
	}
	return SplitGrid(img, cuts, nil, overlapPx)
}

func SplitGrid(img *image.NRGBA, hCuts, vCuts []int, overlapPx int) []*image.NRGBA {
	if img == nil || img.Bounds().Empty() {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	hc := sanitizeCuts(hCuts, h)
	vc := sanitizeCuts(vCuts, w)
	if overlapPx < 0 {
		overlapPx = 0
	}
	halfLo := overlapPx / 2
	halfHi := overlapPx - halfLo

	yBounds := append(append([]int{0}, hc...), h)
	xBounds := append(append([]int{0}, vc...), w)

	out := make([]*image.NRGBA, 0, (len(yBounds)-1)*(len(xBounds)-1))
	for r := 0; r+1 < len(yBounds); r++ {
		y0, y1 := yBounds[r], yBounds[r+1]
		if r > 0 && overlapPx > 0 {
			y0 = max(0, y0-halfLo)
		}
		if r+2 < len(yBounds) && overlapPx > 0 {
			y1 = min(h, y1+halfHi)
		}
		for c := 0; c+1 < len(xBounds); c++ {
			x0, x1 := xBounds[c], xBounds[c+1]
			if c > 0 && overlapPx > 0 {
				x0 = max(0, x0-halfLo)
			}
			if c+2 < len(xBounds) && overlapPx > 0 {
				x1 = min(w, x1+halfHi)
			}
			out = append(out, cropSubNRGBA(img, x0, y0, x1, y1))
		}
	}
	return out
}

func cropSubNRGBA(src *image.NRGBA, x0, y0, x1, y1 int) *image.NRGBA {
	w := max(1, x1-x0)
	h := max(1, y1-y0)
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	b := src.Bounds()
	for y := 0; y < h; y++ {
		sOff := (b.Min.Y+y0+y-src.Rect.Min.Y)*src.Stride + (b.Min.X+x0-src.Rect.Min.X)*4
		dOff := y * dst.Stride
		copy(dst.Pix[dOff:dOff+w*4], src.Pix[sOff:sOff+w*4])
	}
	return dst
}
