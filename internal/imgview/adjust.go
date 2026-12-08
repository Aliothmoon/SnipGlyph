//go:build windows

package imgview

import (
	"image"
	"math"

	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/imgcodec"
)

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
	hl := a.Highlights / 100.0
	sh := a.Shadows / 100.0
	hasTone := math.Abs(float64(hl)) > 0.005 || math.Abs(float64(sh)) > 0.005

	clamp01 := func(v float32) float32 {
		if v < 0 {
			return 0
		}
		if v > 1 {
			return 1
		}
		return v
	}

	for y := 0; y < h; y++ {
		sRow := src.Pix[y*src.Stride : y*src.Stride+w*4]
		dRow := dst.Pix[y*dst.Stride : y*dst.Stride+w*4]
		for x := 0; x < w*4; x += 4 {
			r := float32(sRow[x]) / 255.0
			g := float32(sRow[x+1]) / 255.0
			bl := float32(sRow[x+2]) / 255.0

			nr := r*mat.M[0][0] + g*mat.M[1][0] + bl*mat.M[2][0] + mat.M[4][0]
			ng := r*mat.M[0][1] + g*mat.M[1][1] + bl*mat.M[2][1] + mat.M[4][1]
			nb := r*mat.M[0][2] + g*mat.M[1][2] + bl*mat.M[2][2] + mat.M[4][2]

			nr, ng, nb = clamp01(nr), clamp01(ng), clamp01(nb)
			if hasTone {
				luma := 0.2126*nr + 0.7152*ng + 0.0722*nb
				shMask := (1.0 - luma) * (1.0 - luma)
				hlMask := luma * luma
				delta := sh*0.35*shMask + hl*0.35*hlMask
				nr = clamp01(nr + delta)
				ng = clamp01(ng + delta)
				nb = clamp01(nb + delta)
			}
			dRow[x] = uint8(nr*255.0 + 0.5)
			dRow[x+1] = uint8(ng*255.0 + 0.5)
			dRow[x+2] = uint8(nb*255.0 + 0.5)
			dRow[x+3] = sRow[x+3]
		}
	}

	if a.Sharpen > 0.5 && w >= 3 && h >= 3 {
		dst = applyUnsharp3x3(dst, a.Sharpen/100.0*1.4)
	}
	return dst
}

func applyUnsharp3x3(src *image.NRGBA, amount float32) *image.NRGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	copy(dst.Pix, src.Pix)
	for y := 1; y < h-1; y++ {
		for x := 1; x < w-1; x++ {
			o := y*src.Stride + x*4
			for c := 0; c < 3; c++ {
				center := float32(src.Pix[o+c])
				blur := (float32(src.Pix[o-src.Stride-4+c]) +
					2*float32(src.Pix[o-src.Stride+c]) +
					float32(src.Pix[o-src.Stride+4+c]) +
					2*float32(src.Pix[o-4+c]) +
					4*center +
					2*float32(src.Pix[o+4+c]) +
					float32(src.Pix[o+src.Stride-4+c]) +
					2*float32(src.Pix[o+src.Stride+c]) +
					float32(src.Pix[o+src.Stride+4+c])) / 16.0
				v := center + (center-blur)*amount
				if v < 0 {
					v = 0
				} else if v > 255 {
					v = 255
				}
				dst.Pix[o+c] = uint8(v + 0.5)
			}
		}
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
	var sumLuma uint64
	var lowClip, highClip uint32
	for y := 0; y < ht; y += step {
		row := dec.PremulBGRA[y*dec.Stride : y*dec.Stride+w*4]
		for x := 0; x < w; x += step {
			o := x * 4
			a := row[o+3]
			if a == 0 {
				continue
			}
			b, g, r := row[o], row[o+1], row[o+2]
			if a < 255 {
				ia := uint32(a)
				r = uint8(min(255, int(uint32(r)*255/ia)))
				g = uint8(min(255, int(uint32(g)*255/ia)))
				b = uint8(min(255, int(uint32(b)*255/ia)))
			}
			l := uint8((uint32(r)*54 + uint32(g)*183 + uint32(b)*19) >> 8)
			h.R[r]++
			h.G[g]++
			h.B[b]++
			h.Luma[l]++
			h.Samples++
			sumLuma += uint64(l)
			if l <= 2 {
				lowClip++
			}
			if l >= 253 {
				highClip++
			}
		}
	}
	if h.Samples == 0 {
		return h
	}
	for i := 2; i < 254; i++ {
		if h.R[i] > h.MaxCount {
			h.MaxCount = h.R[i]
		}
		if h.G[i] > h.MaxCount {
			h.MaxCount = h.G[i]
		}
		if h.B[i] > h.MaxCount {
			h.MaxCount = h.B[i]
		}
		if h.Luma[i] > h.MaxCount {
			h.MaxCount = h.Luma[i]
		}
	}
	if h.MaxCount == 0 {
		for i := 0; i < 256; i++ {
			if h.Luma[i] > h.MaxCount {
				h.MaxCount = h.Luma[i]
			}
		}
	}
	h.MeanLuma = float32(sumLuma) / float32(h.Samples)
	h.ShadowClipPct = float32(lowClip) * 100.0 / float32(h.Samples)
	h.HighClipPct = float32(highClip) * 100.0 / float32(h.Samples)

	p02Target := uint32(float64(h.Samples) * 0.02)
	p98Target := uint32(float64(h.Samples) * 0.98)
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
	return h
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
