//go:build windows

package imgview

import (
	"image"
	"math"
	"runtime"
	"sync"

	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/imgcodec"
)

// invAlpha255 stores fixed-point Q16 reciprocals (255<<16)/a to eliminate integer division in unpremultiply loops.
var invAlpha255 = func() [256]uint32 {
	var t [256]uint32
	for a := 1; a < 256; a++ {
		t[a] = (255<<16 + uint32(a)/2) / uint32(a)
	}
	return t
}()

// AdjustParams holds real-time non-destructive GPU & export color/tone adjustments.
type AdjustParams struct {
	Exposure   float32 // -2.0 .. +2.0 EV stops
	Contrast   float32 // -100 .. +100
	Highlights float32 // -100 .. +100
	Shadows    float32 // -100 .. +100
	Saturation float32 // -100 .. +100
	Temp       float32 // -100 (cool) .. +100 (warm)
	Tint       float32 // -100 (green) .. +100 (magenta)
	Sharpen    float32 // 0 .. 100
}

// IsZero reports whether all adjustment sliders are at neutral zero.
func (a AdjustParams) IsZero() bool {
	return math.Abs(float64(a.Exposure)) < 0.005 &&
		math.Abs(float64(a.Contrast)) < 0.5 &&
		math.Abs(float64(a.Highlights)) < 0.5 &&
		math.Abs(float64(a.Shadows)) < 0.5 &&
		math.Abs(float64(a.Saturation)) < 0.5 &&
		math.Abs(float64(a.Temp)) < 0.5 &&
		math.Abs(float64(a.Tint)) < 0.5 &&
		a.Sharpen < 0.5
}

// ColorMatrix composes Exposure, Contrast, Highlights/Shadows lift, Saturation, Temp, and Tint
// into a single 5x4 D2D1ColorMatrix for 0.05ms 120 FPS live GPU preview.
func (a AdjustParams) ColorMatrix() com.D2D1_MATRIX_5X4_F {
	m := identityColorMatrix()

	evGain := float32(math.Pow(2.0, float64(a.Exposure)))
	hlGain := 1.0 + a.Highlights*0.0022
	shLift := a.Shadows * 0.0018
	expMat := com.D2D1_MATRIX_5X4_F{M: [5][4]float32{
		{evGain * hlGain, 0, 0, 0},
		{0, evGain * hlGain, 0, 0},
		{0, 0, evGain * hlGain, 0},
		{0, 0, 0, 1},
		{shLift, shLift, shLift, 0},
	}}
	m = multiplyColorMatrix5x4(m, expMat)

	c := 1.0 + a.Contrast/100.0
	if c < 0.1 {
		c = 0.1
	}
	cOff := 0.5 * (1.0 - c)
	conMat := com.D2D1_MATRIX_5X4_F{M: [5][4]float32{
		{c, 0, 0, 0},
		{0, c, 0, 0},
		{0, 0, c, 0},
		{0, 0, 0, 1},
		{cOff, cOff, cOff, 0},
	}}
	m = multiplyColorMatrix5x4(m, conMat)

	s := 1.0 + a.Saturation/100.0
	if s < 0 {
		s = 0
	}
	const lr, lg, lb = float32(0.2126), float32(0.7152), float32(0.0722)
	sr := (1 - s) * lr
	sg := (1 - s) * lg
	sb := (1 - s) * lb
	satMat := com.D2D1_MATRIX_5X4_F{M: [5][4]float32{
		{sr + s, sr, sr, 0},
		{sg, sg + s, sg, 0},
		{sb, sb, sb + s, 0},
		{0, 0, 0, 1},
		{0, 0, 0, 0},
	}}
	m = multiplyColorMatrix5x4(m, satMat)

	tr := 1.0 + a.Temp*0.0028 + a.Tint*0.0012
	tg := 1.0 - a.Tint*0.0024
	tb := 1.0 - a.Temp*0.0028 + a.Tint*0.0012
	wbMat := com.D2D1_MATRIX_5X4_F{M: [5][4]float32{
		{tr, 0, 0, 0},
		{0, tg, 0, 0},
		{0, 0, tb, 0},
		{0, 0, 0, 1},
		{0, 0, 0, 0},
	}}
	m = multiplyColorMatrix5x4(m, wbMat)
	return m
}

func identityColorMatrix() com.D2D1_MATRIX_5X4_F {
	return com.D2D1_MATRIX_5X4_F{M: [5][4]float32{
		{1, 0, 0, 0},
		{0, 1, 0, 0},
		{0, 0, 1, 0},
		{0, 0, 0, 1},
		{0, 0, 0, 0},
	}}
}

func multiplyColorMatrix5x4(a, b com.D2D1_MATRIX_5X4_F) com.D2D1_MATRIX_5X4_F {
	var out com.D2D1_MATRIX_5X4_F
	for r := 0; r < 4; r++ {
		for c := 0; c < 4; c++ {
			out.M[r][c] = a.M[r][0]*b.M[0][c] + a.M[r][1]*b.M[1][c] + a.M[r][2]*b.M[2][c] + a.M[r][3]*b.M[3][c]
		}
	}
	for c := 0; c < 4; c++ {
		out.M[4][c] = a.M[4][0]*b.M[0][c] + a.M[4][1]*b.M[1][c] + a.M[4][2]*b.M[2][c] + a.M[4][3]*b.M[3][c] + b.M[4][c]
	}
	return out
}

// ApplyToNRGBA bakes full non-linear tone, color, highlights/shadows, and unsharp-mask sharpen onto src.
// Operates directly in [0..255] space with branchless clamping, hoisted tone loops, and multi-core row strips.
func (a AdjustParams) ApplyToNRGBA(src *image.NRGBA) *image.NRGBA {
	if src == nil || a.IsZero() {
		return src
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))

	lin := a
	lin.Highlights = 0
	lin.Shadows = 0
	mat := lin.ColorMatrix()
	// Pre-scale translation column by 255 so per-pixel math stays in [0..255] with zero /255 or *255!
	m00, m10, m20, m40 := mat.M[0][0], mat.M[1][0], mat.M[2][0], mat.M[4][0]*255.0
	m01, m11, m21, m41 := mat.M[0][1], mat.M[1][1], mat.M[2][1], mat.M[4][1]*255.0
	m02, m12, m22, m42 := mat.M[0][2], mat.M[1][2], mat.M[2][2], mat.M[4][2]*255.0

	hl := a.Highlights / 100.0
	sh := a.Shadows / 100.0
	hasTone := math.Abs(float64(hl)) > 0.005 || math.Abs(float64(sh)) > 0.005
	// Match GPU preview lift magnitude (0.24 vs GPU linear 0.18..0.22) while preserving quadratic luma protection.
	shScale := sh * (0.24 * 255.0)
	hlScale := hl * (0.24 * 255.0)
	const inv255 = float32(1.0 / 255.0)

	processRows := func(y0, y1 int) {
		if !hasTone {
			for y := y0; y < y1; y++ {
				sRow := src.Pix[y*src.Stride : y*src.Stride+w*4]
				dRow := dst.Pix[y*dst.Stride : y*dst.Stride+w*4]
				for x := 0; x < len(sRow); x += 4 {
					r := float32(sRow[x])
					g := float32(sRow[x+1])
					bl := float32(sRow[x+2])

					nr := min(float32(255), max(float32(0), r*m00+g*m10+bl*m20+m40))
					ng := min(float32(255), max(float32(0), r*m01+g*m11+bl*m21+m41))
					nb := min(float32(255), max(float32(0), r*m02+g*m12+bl*m22+m42))

					dRow[x] = uint8(nr + 0.5)
					dRow[x+1] = uint8(ng + 0.5)
					dRow[x+2] = uint8(nb + 0.5)
					dRow[x+3] = sRow[x+3]
				}
			}
			return
		}
		for y := y0; y < y1; y++ {
			sRow := src.Pix[y*src.Stride : y*src.Stride+w*4]
			dRow := dst.Pix[y*dst.Stride : y*dst.Stride+w*4]
			for x := 0; x < len(sRow); x += 4 {
				r := float32(sRow[x])
				g := float32(sRow[x+1])
				bl := float32(sRow[x+2])

				nr := min(float32(255), max(float32(0), r*m00+g*m10+bl*m20+m40))
				ng := min(float32(255), max(float32(0), r*m01+g*m11+bl*m21+m41))
				nb := min(float32(255), max(float32(0), r*m02+g*m12+bl*m22+m42))

				luma := (0.2126*nr + 0.7152*ng + 0.0722*nb) * inv255
				invL := 1.0 - luma
				delta := shScale*invL*invL + hlScale*luma*luma
				dRow[x] = uint8(min(float32(255), max(float32(0), nr+delta)) + 0.5)
				dRow[x+1] = uint8(min(float32(255), max(float32(0), ng+delta)) + 0.5)
				dRow[x+2] = uint8(min(float32(255), max(float32(0), nb+delta)) + 0.5)
				dRow[x+3] = sRow[x+3]
			}
		}
	}

	workers := 1
	if w*h >= 65536 {
		workers = min(runtime.GOMAXPROCS(0), max(1, h/64))
	}
	if workers <= 1 {
		processRows(0, h)
	} else {
		var wg sync.WaitGroup
		wg.Add(workers)
		for i := 0; i < workers; i++ {
			y0 := i * h / workers
			y1 := (i + 1) * h / workers
			go func() {
				defer wg.Done()
				processRows(y0, y1)
			}()
		}
		wg.Wait()
	}

	if a.Sharpen > 0.5 && w >= 3 && h >= 3 {
		dst = applyUnsharp3x3(dst, a.Sharpen/100.0*1.4)
	}
	return dst
}

// applyUnsharp3x3 applies exact fixed-point Q12 3x3 binomial unsharp masking in parallel row strips:
// center - blur(1,2,1;2,4,2;1,2,1)/16 == (12*C - 2*(T+L+R+B) - (TL+TR+BL+BR)) / 16.
func applyUnsharp3x3(src *image.NRGBA, amount float32) *image.NRGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	// Copy only the 1px top and bottom border rows (skips full 8.3 MB frame copy).
	copy(dst.Pix[:w*4], src.Pix[:w*4])
	lastRow := (h - 1) * src.Stride
	copy(dst.Pix[lastRow:lastRow+w*4], src.Pix[lastRow:lastRow+w*4])

	amtQ12 := int32(math.Round(float64(amount) * 4096.0))
	stride := src.Stride
	lastCol := (w - 1) * 4

	processRows := func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			pRow := src.Pix[(y-1)*stride : (y-1)*stride+w*4]
			cRow := src.Pix[y*stride : y*stride+w*4]
			nRow := src.Pix[(y+1)*stride : (y+1)*stride+w*4]
			dRow := dst.Pix[y*stride : y*stride+w*4]

			// Copy 1px left and right borders
			copy(dRow[0:4], cRow[0:4])
			copy(dRow[lastCol:lastCol+4], cRow[lastCol:lastCol+4])

			for x := 4; x < lastCol; x += 4 {
				// R
				cr := int32(cRow[x])
				dr := 12*cr - 2*(int32(pRow[x])+int32(cRow[x-4])+int32(cRow[x+4])+int32(nRow[x])) -
					(int32(pRow[x-4]) + int32(pRow[x+4]) + int32(nRow[x-4]) + int32(nRow[x+4]))
				vr := cr + ((dr*amtQ12 + 32768) >> 16)
				if vr < 0 {
					vr = 0
				} else if vr > 255 {
					vr = 255
				}
				dRow[x] = uint8(vr)

				// G
				cg := int32(cRow[x+1])
				dg := 12*cg - 2*(int32(pRow[x+1])+int32(cRow[x-3])+int32(cRow[x+5])+int32(nRow[x+1])) -
					(int32(pRow[x-3]) + int32(pRow[x+5]) + int32(nRow[x-3]) + int32(nRow[x+5]))
				vg := cg + ((dg*amtQ12 + 32768) >> 16)
				if vg < 0 {
					vg = 0
				} else if vg > 255 {
					vg = 255
				}
				dRow[x+1] = uint8(vg)

				// B
				cb := int32(cRow[x+2])
				db := 12*cb - 2*(int32(pRow[x+2])+int32(cRow[x-2])+int32(cRow[x+6])+int32(nRow[x+2])) -
					(int32(pRow[x-2]) + int32(pRow[x+6]) + int32(nRow[x-2]) + int32(nRow[x+6]))
				vb := cb + ((db*amtQ12 + 32768) >> 16)
				if vb < 0 {
					vb = 0
				} else if vb > 255 {
					vb = 255
				}
				dRow[x+2] = uint8(vb)

				dRow[x+3] = cRow[x+3]
			}
		}
	}

	innerH := h - 2
	workers := 1
	if w*innerH >= 65536 {
		workers = min(runtime.GOMAXPROCS(0), max(1, innerH/64))
	}
	if workers <= 1 {
		processRows(1, h-1)
	} else {
		var wg sync.WaitGroup
		wg.Add(workers)
		for i := 0; i < workers; i++ {
			y0 := 1 + i*innerH/workers
			y1 := 1 + (i+1)*innerH/workers
			go func() {
				defer wg.Done()
				processRows(y0, y1)
			}()
		}
		wg.Wait()
	}
	return dst
}

// Histogram stores 256-bin R, G, B, and Rec.709 Luminance counts plus clipping ratios.
type Histogram struct {
	R             [256]uint32
	G             [256]uint32
	B             [256]uint32
	Luma          [256]uint32
	MaxCount      uint32
	Samples       uint32
	ShadowClipPct float32
	HighClipPct   float32
	P02           uint8
	P98           uint8
	MeanLuma      float32
}

// ComputeHistogram computes a fast stride-sampled 256-bin RGB + Luma histogram from a DecodedImage.
func ComputeHistogram(dec *imgcodec.DecodedImage) Histogram {
	var h Histogram
	if dec == nil || dec.Width <= 0 || dec.Height <= 0 || len(dec.PremulBGRA) < dec.Height*dec.Stride {
		return h
	}
	w, ht := dec.Width, dec.Height
	totalPx := w * ht
	step := 1
	if totalPx > 500_000 {
		step = int(math.Sqrt(float64(totalPx) / 350_000.0))
		if step < 1 {
			step = 1
		}
	}
	stepBytes := step * 4
	rowEnd := w * 4

	if !dec.Meta.HasAlpha {
		// Fast opaque branchless loop (no alpha==0 / unpremultiply divisions).
		for y := 0; y < ht; y += step {
			row := dec.PremulBGRA[y*dec.Stride : y*dec.Stride+rowEnd]
			for o := 0; o < len(row); o += stepBytes {
				b, g, r := row[o], row[o+1], row[o+2]
				l := uint8((uint32(r)*54 + uint32(g)*183 + uint32(b)*19) >> 8)
				h.R[r]++
				h.G[g]++
				h.B[b]++
				h.Luma[l]++
			}
		}
	} else {
		for y := 0; y < ht; y += step {
			row := dec.PremulBGRA[y*dec.Stride : y*dec.Stride+rowEnd]
			for o := 0; o < len(row); o += stepBytes {
				a := row[o+3]
				if a == 0 {
					continue
				}
				b, g, r := row[o], row[o+1], row[o+2]
				if a < 255 {
					inv := invAlpha255[a]
					r = uint8(min(uint32(255), (uint32(r)*inv)>>16))
					g = uint8(min(uint32(255), (uint32(g)*inv)>>16))
					b = uint8(min(uint32(255), (uint32(b)*inv)>>16))
				}
				l := uint8((uint32(r)*54 + uint32(g)*183 + uint32(b)*19) >> 8)
				h.R[r]++
				h.G[g]++
				h.B[b]++
				h.Luma[l]++
			}
		}
	}

	finalizeHistogramStats(&h)
	return h
}

func finalizeHistogramStats(h *Histogram) {
	var samples uint32
	var sumLuma uint64
	var maxCnt uint32
	for i := 0; i < 256; i++ {
		c := h.Luma[i]
		samples += c
		sumLuma += uint64(c) * uint64(i)
		if i >= 2 && i < 254 {
			if h.R[i] > maxCnt {
				maxCnt = h.R[i]
			}
			if h.G[i] > maxCnt {
				maxCnt = h.G[i]
			}
			if h.B[i] > maxCnt {
				maxCnt = h.B[i]
			}
			if c > maxCnt {
				maxCnt = c
			}
		}
	}
	h.Samples = samples
	if samples == 0 {
		h.MaxCount = 0
		h.MeanLuma = 0
		h.ShadowClipPct = 0
		h.HighClipPct = 0
		return
	}
	if maxCnt == 0 {
		for i := 0; i < 256; i++ {
			if h.Luma[i] > maxCnt {
				maxCnt = h.Luma[i]
			}
		}
	}
	h.MaxCount = maxCnt
	lowClip := h.Luma[0] + h.Luma[1] + h.Luma[2]
	highClip := h.Luma[253] + h.Luma[254] + h.Luma[255]
	h.MeanLuma = float32(sumLuma) / float32(samples)
	h.ShadowClipPct = float32(lowClip) * 100.0 / float32(samples)
	h.HighClipPct = float32(highClip) * 100.0 / float32(samples)

	p02Target := uint32(float64(samples) * 0.02)
	p98Target := uint32(float64(samples) * 0.98)
	var acc uint32
	got02 := false
	for i := 0; i < 256; i++ {
		acc += h.Luma[i]
		if !got02 && acc >= p02Target {
			h.P02 = uint8(i)
			got02 = true
		}
		if acc >= p98Target {
			h.P98 = uint8(i)
			break
		}
	}
}

// TransformHistogram projects a base 256-bin histogram through adj's color/tone curve in <2µs (0 allocs)
// so the live Adjust Drawer histogram tracks Exposure/Contrast/Highlights/Shadows/Temp/Tint at 120 FPS.
func TransformHistogram(base Histogram, adj AdjustParams) Histogram {
	if base.Samples == 0 || adj.IsZero() {
		return base
	}
	mat := adj.ColorMatrix()
	mapChan := func(src [256]uint32, scale, offset float32) (dst [256]uint32) {
		for i := 0; i < 256; i++ {
			cnt := src[i]
			if cnt == 0 {
				continue
			}
			v := float32(i)*scale + offset*255.0
			if v < 0 {
				v = 0
			} else if v > 255 {
				v = 255
			}
			dst[uint8(v+0.5)] += cnt
		}
		return dst
	}
	rScale := mat.M[0][0] + mat.M[1][0] + mat.M[2][0]
	gScale := mat.M[0][1] + mat.M[1][1] + mat.M[2][1]
	bScale := mat.M[0][2] + mat.M[1][2] + mat.M[2][2]
	lScale := 0.2126*rScale + 0.7152*gScale + 0.0722*bScale
	lOff := 0.2126*mat.M[4][0] + 0.7152*mat.M[4][1] + 0.0722*mat.M[4][2]

	var out Histogram
	out.R = mapChan(base.R, rScale, mat.M[4][0])
	out.G = mapChan(base.G, gScale, mat.M[4][1])
	out.B = mapChan(base.B, bScale, mat.M[4][2])
	out.Luma = mapChan(base.Luma, lScale, lOff)
	finalizeHistogramStats(&out)
	return out
}

// AutoEnhanceFromHistogram computes balanced one-click Exposure, Contrast, and Saturation adjustments.
func AutoEnhanceFromHistogram(h Histogram) AdjustParams {
	if h.Samples == 0 {
		return AdjustParams{}
	}
	var p AdjustParams
	if h.MeanLuma < 108 {
		p.Exposure = min(0.75, (118.0-h.MeanLuma)/95.0)
	} else if h.MeanLuma > 160 {
		p.Exposure = max(-0.65, (148.0-h.MeanLuma)/110.0)
	}
	span := float32(int(h.P98) - int(h.P02))
	if span > 10 && span < 210 {
		p.Contrast = min(35, (215.0-span)/4.5)
	}
	p.Saturation = 8
	p.Sharpen = 15
	return p
}
