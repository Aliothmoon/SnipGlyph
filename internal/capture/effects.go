package capture

import (
	"image"
	"image/color"
	"math"
	"sort"
	"sync"

	"SnipGlyph/internal/simd"
)

// VisualEffect selects the optional outer decoration applied to a capture.
type VisualEffect int

const (
	EffectNone   VisualEffect = iota
	EffectShadow              // Soft outer drop shadow
	EffectBorder              // Solid outer border
)

// EffectOptions configures rounded corners, shadow/border, and HDPI downscale.
type EffectOptions struct {
	CornerRadius    int          // 0..100 px
	Effect          VisualEffect // None / Shadow / Border
	EffectIntensity int          // 1..100 (shadow spread/blur or border thickness)
	EffectColor     color.NRGBA  // Shadow or border color
	TargetScalePct  int          // 0 = no downscale; 100/150/200/250/300 downscale when source DPI scale exceeds target
	SourceScalePct  int          // Current monitor DPI scale percentage (e.g. 150)
}

// BGRAToNRGBA converts top-down BGRA (opaque or premultiplied/straight alpha) into *image.NRGBA.
func BGRAToNRGBA(bgra []byte, w, h int, forceOpaque bool) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	BGRAToNRGBAInto(img, bgra, forceOpaque)
	return img
}

// BGRAToNRGBAInto swizzles top-down BGRA bytes into an existing *image.NRGBA with zero allocations.
func BGRAToNRGBAInto(dst *image.NRGBA, bgra []byte, forceOpaque bool) {
	if dst == nil {
		return
	}
	b := dst.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 || len(bgra) < w*h*4 {
		return
	}
	simd.SwizzleBGRADims(dst.Pix, dst.Stride, bgra, w*4, w, h, forceOpaque)
}

// NRGBAToBGRA converts *image.NRGBA into top-down BGRA bytes.
func NRGBAToBGRA(img *image.NRGBA) []byte {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	out := make([]byte, w*h*4)
	NRGBAToBGRAInto(out, img)
	return out
}

// NRGBAToBGRAInto converts *image.NRGBA into caller-provided top-down BGRA bytes with zero allocations.
func NRGBAToBGRAInto(dst []byte, img *image.NRGBA) {
	if img == nil {
		return
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 || len(dst) < w*h*4 {
		return
	}
	simd.SwizzleBGRADims(dst, w*4, img.Pix, img.Stride, w, h, false)
}

// ApplyEffects applies rounded corners, border/shadow, and optional HDPI downscaling.
// Without any of them it returns src itself.
func ApplyEffects(src *image.NRGBA, opts EffectOptions) *image.NRGBA {
	if src == nil || src.Bounds().Empty() {
		return src
	}
	img := src

	if opts.CornerRadius > 0 {
		img = cloneNRGBA(src)
		applyRoundedMask(img, opts.CornerRadius)
	}

	switch opts.Effect {
	case EffectBorder:
		bw := max(1, opts.EffectIntensity/10)
		if opts.EffectIntensity > 0 && opts.EffectIntensity < 10 {
			bw = opts.EffectIntensity
		}
		col := opts.EffectColor
		if col.A == 0 {
			col = color.NRGBA{0, 103, 192, 255}
		}
		img = applyBorder(img, bw, opts.CornerRadius, col)
	case EffectShadow:
		radius := max(4, opts.EffectIntensity/3)
		col := opts.EffectColor
		if col.A == 0 {
			col = color.NRGBA{0, 0, 0, 140}
		}
		img = applyDropShadow(img, radius, opts.CornerRadius, col)
	}

	if opts.TargetScalePct > 0 && opts.SourceScalePct > opts.TargetScalePct {
		ratio := float64(opts.TargetScalePct) / float64(opts.SourceScalePct)
		nw := max(1, int(math.Round(float64(img.Bounds().Dx())*ratio)))
		nh := max(1, int(math.Round(float64(img.Bounds().Dy())*ratio)))
		img = resizeBilinear(img, nw, nh)
	}
	return img
}

// opaque returns src without transparency, copying it only if it has any.
func opaque(src *image.NRGBA) *image.NRGBA {
	if src.Opaque() {
		return src
	}
	img := cloneNRGBA(src)
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 0xFF
	}
	return img
}

func cloneNRGBA(src *image.NRGBA) *image.NRGBA {
	b := src.Bounds()
	dst := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := 0; y < b.Dy(); y++ {
		copy(dst.Pix[y*dst.Stride:y*dst.Stride+b.Dx()*4], src.Pix[y*src.Stride:y*src.Stride+b.Dx()*4])
	}
	return dst
}

// applyRoundedMask applies smooth antialiased rounded-rectangle corner alpha.
func applyRoundedMask(img *image.NRGBA, radius int) {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	maxR := min(w, h) / 2
	if radius > maxR {
		radius = maxR
	}
	if radius <= 0 {
		return
	}
	rf := float64(radius)
	for y := 0; y < h; y++ {
		if y >= radius && y < h-radius {
			continue
		}
		for x := 0; x < w; x++ {
			if x >= radius && x < w-radius {
				continue
			}
			var cx, cy float64
			if x < radius {
				cx = rf - 0.5
			} else {
				cx = float64(w) - rf - 0.5
			}
			if y < radius {
				cy = rf - 0.5
			} else {
				cy = float64(h) - rf - 0.5
			}
			dist := math.Hypot(float64(x)-cx, float64(y)-cy)
			cov := clamp01(rf + 0.5 - dist)
			if cov < 1 {
				off := y*img.Stride + x*4
				img.Pix[off+3] = byte(math.Round(float64(img.Pix[off+3]) * cov))
			}
		}
	}
}

func applyBorder(src *image.NRGBA, bw, cornerRadius int, col color.NRGBA) *image.NRGBA {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	dw, dh := sw+bw*2, sh+bw*2
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))

	// Fill rounded outer rect with border color.
	outerR := cornerRadius
	if outerR > 0 {
		outerR += bw
	}
	for y := 0; y < dh; y++ {
		for x := 0; x < dw; x++ {
			off := y*dst.Stride + x*4
			dst.Pix[off] = col.R
			dst.Pix[off+1] = col.G
			dst.Pix[off+2] = col.B
			dst.Pix[off+3] = col.A
		}
	}
	if outerR > 0 {
		applyRoundedMask(dst, outerR)
	}
	// Composite src centered on top.
	for y := 0; y < sh; y++ {
		for x := 0; x < sw; x++ {
			so := y*src.Stride + x*4
			do := (y+bw)*dst.Stride + (x+bw)*4
			blendOver(dst.Pix[do:do+4], src.Pix[so:so+4])
		}
	}
	return dst
}

var shadowScratchPool = sync.Pool{
	New: func() any { return new(shadowScratch) },
}

type shadowScratch struct {
	alpha   []uint8
	tmp     []uint8
	colSums []uint32
}

func (s *shadowScratch) ensure(n, w int) {
	if cap(s.alpha) < n {
		s.alpha = make([]uint8, n)
	} else {
		s.alpha = s.alpha[:n]
	}
	if cap(s.tmp) < n {
		s.tmp = make([]uint8, n)
	} else {
		s.tmp = s.tmp[:n]
	}
	if cap(s.colSums) < w {
		s.colSums = make([]uint32, w)
	} else {
		s.colSums = s.colSums[:w]
	}
}

// isSymmetricOpaqueRoundedRect verifies whether src has an opaque interior [cr..sw-cr) x [cr..sh-cr)
// and 4-way mirror-symmetric alpha in its four cr x cr corners.
func isSymmetricOpaqueRoundedRect(src *image.NRGBA, cr int) bool {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	if cr < 0 || cr*2 > sw || cr*2 > sh {
		return false
	}
	if sw*4 == src.Stride {
		if sh > cr*2 && !simd.AllOpaque(src.Pix[cr*src.Stride:(sh-cr)*src.Stride]) {
			return false
		}
	} else {
		for y := cr; y < sh-cr; y++ {
			if !simd.AllOpaque(src.Pix[y*src.Stride : y*src.Stride+sw*4]) {
				return false
			}
		}
	}
	if cr == 0 {
		return true
	}
	for y := 0; y < cr; y++ {
		topRow := src.Pix[y*src.Stride:]
		botRow := src.Pix[(sh-1-y)*src.Stride:]
		if !simd.AllOpaque(topRow[cr*4 : (sw-cr)*4]) {
			return false
		}
		if !simd.AllOpaque(botRow[cr*4 : (sw-cr)*4]) {
			return false
		}
		for x := 0; x < cr; x++ {
			a := topRow[x*4+3]
			if topRow[(sw-1-x)*4+3] != a || botRow[x*4+3] != a || botRow[(sw-1-x)*4+3] != a {
				return false
			}
		}
	}
	return true
}

func applyDropShadow(src *image.NRGBA, blurRadius, cornerRadius int, col color.NRGBA) *image.NRGBA {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	pad := blurRadius * 2
	offY := max(2, blurRadius/3)
	dw, dh := sw+pad*2, sh+pad*2+offY
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))

	r := max(1, blurRadius/2)
	cr := max(0, cornerRadius)
	reach := 3 * r

	// Bit-exact 4-way symmetric rounded-rect fast path:
	// Since pad = 2*blurRadius >= 4*r > 3*r, the 3-pass box blur never touches canvas edges
	// and is mathematically identical to blurring a compact miniature proxy silhouette,
	// while skipping shadow writes behind src's opaque interior.
	if sw >= 2*(cr+reach+2) && sh >= 2*(cr+reach+2) && pad > reach && isSymmetricOpaqueRoundedRect(src, cr) {
		margin := reach + 1
		halfRect := cr + reach + 1
		mRect := 2*halfRect + 1
		mSize := mRect + 2*margin

		sc := shadowScratchPool.Get().(*shadowScratch)
		sc.ensure(mSize*mSize, mSize)
		clear(sc.alpha)
		for y := 0; y < mRect; y++ {
			row := sc.alpha[(y+margin)*mSize+margin : (y+margin)*mSize+margin+mRect]
			for i := range row {
				row[i] = 255
			}
		}
		for y := 0; y < cr; y++ {
			sRow := src.Pix[y*src.Stride:]
			tRow := sc.alpha[(margin+y)*mSize:]
			bRow := sc.alpha[(margin+mRect-1-y)*mSize:]
			for x := 0; x < cr; x++ {
				a := sRow[x*4+3]
				tRow[margin+x] = a
				tRow[margin+mRect-1-x] = a
				bRow[margin+x] = a
				bRow[margin+mRect-1-x] = a
			}
		}
		boxBlurAlphaPass(sc.alpha, sc.tmp, sc.colSums, mSize, mSize, r)
		boxBlurAlphaPass(sc.alpha, sc.tmp, sc.colSums, mSize, mSize, r)
		boxBlurAlphaPass(sc.alpha, sc.tmp, sc.colSums, mSize, mSize, r)

		var saLUT [256]uint8
		ca := uint32(col.A)
		for av := 1; av < 256; av++ {
			t := uint32(av)*ca + 128
			saLUT[av] = uint8((t + (t >> 8)) >> 8)
		}

		sy0 := max(0, pad+offY-reach)
		sy1 := min(dh, pad+offY+sh+reach)
		sx0 := max(0, pad-reach)
		sx1 := min(dw, pad+sw+reach)
		midX0 := pad + cr + reach
		midX1 := pad + sw - cr - reach
		midY0 := pad + offY + cr + reach
		midY1 := pad + offY + sh - cr - reach
		mMid := margin + halfRect

		paintShadowSpan := func(dRow []byte, mRow []uint8, xa, xb int) {
			if xa >= xb {
				return
			}
			lEnd := min(xb, midX0)
			for x := xa; x < lEnd; x++ {
				sa := saLUT[mRow[margin+(x-pad)]]
				if sa != 0 {
					do := x * 4
					dRow[do], dRow[do+1], dRow[do+2], dRow[do+3] = col.R, col.G, col.B, sa
				}
			}
			mStart := max(xa, midX0)
			mEnd := min(xb, midX1)
			if mStart < mEnd {
				sa := saLUT[mRow[mMid]]
				if sa != 0 {
					simd.FillRGBA32(dRow[mStart*4:mEnd*4], col.R, col.G, col.B, sa)
				}
			}
			rStart := max(xa, midX1)
			for x := rStart; x < xb; x++ {
				mx := mSize - 1 - margin - (pad + sw - 1 - x)
				sa := saLUT[mRow[mx]]
				if sa != 0 {
					do := x * 4
					dRow[do], dRow[do+1], dRow[do+2], dRow[do+3] = col.R, col.G, col.B, sa
				}
			}
		}

		for y := sy0; y < sy1; y++ {
			var my int
			if y < midY0 {
				my = margin + (y - (pad + offY))
			} else if y < midY1 {
				my = mMid
			} else {
				my = mSize - 1 - margin - (pad + offY + sh - 1 - y)
			}
			mRow := sc.alpha[my*mSize : (my+1)*mSize]
			dRow := dst.Pix[y*dst.Stride:]
			if y >= pad+cr && y < pad+sh-cr {
				paintShadowSpan(dRow, mRow, sx0, pad)
				paintShadowSpan(dRow, mRow, pad+sw, sx1)
			} else if y >= pad && y < pad+sh {
				paintShadowSpan(dRow, mRow, sx0, pad+cr)
				paintShadowSpan(dRow, mRow, pad+sw-cr, sx1)
			} else {
				paintShadowSpan(dRow, mRow, sx0, sx1)
			}
		}
		shadowScratchPool.Put(sc)

		for y := 0; y < sh; y++ {
			sRow := src.Pix[y*src.Stride : y*src.Stride+sw*4]
			dRow := dst.Pix[(y+pad)*dst.Stride+pad*4 : (y+pad)*dst.Stride+(pad+sw)*4]
			if y >= cr && y < sh-cr {
				copy(dRow, sRow)
				continue
			}
			copy(dRow[cr*4:(sw-cr)*4], sRow[cr*4:(sw-cr)*4])
			for x := 0; x < cr; x++ {
				o := x * 4
				sa := sRow[o+3]
				if sa == 255 {
					dRow[o], dRow[o+1], dRow[o+2], dRow[o+3] = sRow[o], sRow[o+1], sRow[o+2], 255
				} else if sa > 0 {
					blendOver(dRow[o:o+4], sRow[o:o+4])
				}
			}
			for x := sw - cr; x < sw; x++ {
				o := x * 4
				sa := sRow[o+3]
				if sa == 255 {
					dRow[o], dRow[o+1], dRow[o+2], dRow[o+3] = sRow[o], sRow[o+1], sRow[o+2], 255
				} else if sa > 0 {
					blendOver(dRow[o:o+4], sRow[o:o+4])
				}
			}
		}
		return dst
	}

	// General arbitrary-alpha silhouette fallback (e.g., lasso polygon or translucent PNG).
	sc := shadowScratchPool.Get().(*shadowScratch)
	sc.ensure(dw*dh, dw)
	alpha := sc.alpha
	clear(alpha)
	for y := 0; y < sh; y++ {
		sRow := src.Pix[y*src.Stride:]
		aRow := alpha[(y+pad+offY)*dw+pad:]
		for x := 0; x < sw; x++ {
			aRow[x] = sRow[x*4+3]
		}
	}

	boxBlurAlphaPass(alpha, sc.tmp, sc.colSums, dw, dh, r)
	boxBlurAlphaPass(alpha, sc.tmp, sc.colSums, dw, dh, r)
	boxBlurAlphaPass(alpha, sc.tmp, sc.colSums, dw, dh, r)

	ca := uint32(col.A)
	for y := 0; y < dh; y++ {
		aRow := alpha[y*dw : (y+1)*dw]
		dRow := dst.Pix[y*dst.Stride:]
		for x := 0; x < dw; x++ {
			av := uint32(aRow[x])
			if av == 0 {
				continue
			}
			t := av*ca + 128
			sa := byte((t + (t >> 8)) >> 8)
			if sa == 0 {
				continue
			}
			do := x * 4
			dRow[do] = col.R
			dRow[do+1] = col.G
			dRow[do+2] = col.B
			dRow[do+3] = sa
		}
	}
	shadowScratchPool.Put(sc)

	for y := 0; y < sh; y++ {
		sRow := src.Pix[y*src.Stride : y*src.Stride+sw*4]
		dRow := dst.Pix[(y+pad)*dst.Stride+pad*4 : (y+pad)*dst.Stride+(pad+sw)*4]
		if y >= cr && y < sh-cr && simd.AllOpaque(sRow) {
			copy(dRow, sRow)
			continue
		}
		for x := 0; x < sw; x++ {
			o := x * 4
			sa := sRow[o+3]
			if sa == 255 {
				dRow[o], dRow[o+1], dRow[o+2], dRow[o+3] = sRow[o], sRow[o+1], sRow[o+2], 255
			} else if sa > 0 {
				blendOver(dRow[o:o+4], sRow[o:o+4])
			}
		}
	}
	return dst
}

func boxBlurAlphaPass(buf, tmp []uint8, colSums []uint32, w, h, r int) {
	if r <= 0 || w <= 0 || h <= 0 {
		return
	}
	div := uint32(2*r + 1)
	recip := ((uint32(1) << 24) + div/2) / div
	midEnd := w - r - 1

	for y := 0; y < h; y++ {
		sRow := buf[y*w : (y+1)*w]
		dRow := tmp[y*w : (y+1)*w]
		_ = sRow[w-1]
		_ = dRow[w-1]
		sum := uint32(sRow[0]) * uint32(r+1)
		for k := 1; k <= r; k++ {
			sum += uint32(sRow[min(k, w-1)])
		}
		if r+1 < midEnd {
			first := uint32(sRow[0])
			for x := 0; x <= r; x++ {
				dRow[x] = uint8((sum * recip) >> 24)
				sum += uint32(sRow[x+r+1]) - first
			}
			for x := r + 1; x < midEnd; x++ {
				dRow[x] = uint8((sum * recip) >> 24)
				sum += uint32(sRow[x+r+1]) - uint32(sRow[x-r])
			}
			last := uint32(sRow[w-1])
			for x := midEnd; x < w; x++ {
				dRow[x] = uint8((sum * recip) >> 24)
				sum += last - uint32(sRow[x-r])
			}
		} else {
			for x := 0; x < w; x++ {
				dRow[x] = uint8((sum * recip) >> 24)
				sum += uint32(sRow[min(x+r+1, w-1)]) - uint32(sRow[max(x-r, 0)])
			}
		}
	}

	firstRow := tmp[:w]
	cs := colSums[:w]
	_ = firstRow[w-1]
	_ = cs[w-1]
	rPlus1 := uint32(r + 1)
	for x := 0; x < w; x++ {
		cs[x] = uint32(firstRow[x]) * rPlus1
	}
	for k := 1; k <= r; k++ {
		kRow := tmp[min(k, h-1)*w : (min(k, h-1)+1)*w]
		_ = kRow[w-1]
		for x := 0; x < w; x++ {
			cs[x] += uint32(kRow[x])
		}
	}
	for y := 0; y < h; y++ {
		outRow := buf[y*w : (y+1)*w]
		addRow := tmp[min(y+r+1, h-1)*w : (min(y+r+1, h-1)+1)*w]
		subRow := tmp[max(y-r, 0)*w : (max(y-r, 0)+1)*w]
		_ = outRow[w-1]
		_ = addRow[w-1]
		_ = subRow[w-1]
		for x := 0; x < w; x++ {
			outRow[x] = uint8((cs[x] * recip) >> 24)
			cs[x] += uint32(addRow[x]) - uint32(subRow[x])
		}
	}
}

func blendOver(dst, src []byte) {
	sa := float64(src[3]) / 255.0
	if sa <= 0 {
		return
	}
	if sa >= 1 {
		copy(dst, src)
		return
	}
	da := float64(dst[3]) / 255.0
	outA := sa + da*(1-sa)
	if outA <= 0 {
		dst[0], dst[1], dst[2], dst[3] = 0, 0, 0, 0
		return
	}
	for c := 0; c < 3; c++ {
		val := (float64(src[c])*sa + float64(dst[c])*da*(1-sa)) / outA
		dst[c] = byte(clampInt(int(math.Round(val)), 0, 255))
	}
	dst[3] = byte(clampInt(int(math.Round(outA*255)), 0, 255))
}

func resizeBilinear(src *image.NRGBA, dw, dh int) *image.NRGBA {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	xRatio := float64(sw) / float64(dw)
	yRatio := float64(sh) / float64(dh)
	for y := 0; y < dh; y++ {
		sy := (float64(y)+0.5)*yRatio - 0.5
		y0 := clampInt(int(math.Floor(sy)), 0, sh-1)
		y1 := clampInt(y0+1, 0, sh-1)
		fy := clamp01(sy - float64(y0))
		for x := 0; x < dw; x++ {
			sx := (float64(x)+0.5)*xRatio - 0.5
			x0 := clampInt(int(math.Floor(sx)), 0, sw-1)
			x1 := clampInt(x0+1, 0, sw-1)
			fx := clamp01(sx - float64(x0))

			o00 := y0*src.Stride + x0*4
			o10 := y0*src.Stride + x1*4
			o01 := y1*src.Stride + x0*4
			o11 := y1*src.Stride + x1*4
			do := y*dst.Stride + x*4
			for c := 0; c < 4; c++ {
				top := float64(src.Pix[o00+c])*(1-fx) + float64(src.Pix[o10+c])*fx
				bot := float64(src.Pix[o01+c])*(1-fx) + float64(src.Pix[o11+c])*fx
				dst.Pix[do+c] = byte(clampInt(int(math.Round(top*(1-fy)+bot*fy)), 0, 255))
			}
		}
	}
	return dst
}

// PointF is a floating-point 2D coordinate for freehand/polygon capture masks.
type PointF struct {
	X, Y float64
}

// ApplyPolygonMask masks img so pixels outside the union/subtract polygon list become transparent.
// subtract[i] == true carves out polygon[i]; false unions polygon[i].
// Uses O(H*V + W*H) scanline X-intersection span filling instead of O(W*H*V) per-pixel ray casting.
func ApplyPolygonMask(img *image.NRGBA, polys [][]PointF, subtract []bool) {
	if img == nil || len(polys) == 0 {
		return
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	if w <= 0 || h <= 0 {
		return
	}

	type polyMeta struct {
		pts        []PointF
		minY, maxY float64
		sub        bool
	}
	valid := make([]polyMeta, 0, len(polys))
	for i, p := range polys {
		if len(p) < 3 {
			continue
		}
		minY, maxY := p[0].Y, p[0].Y
		for _, v := range p[1:] {
			if v.Y < minY {
				minY = v.Y
			}
			if v.Y > maxY {
				maxY = v.Y
			}
		}
		sub := i < len(subtract) && subtract[i]
		valid = append(valid, polyMeta{pts: p, minY: minY, maxY: maxY, sub: sub})
	}

	insideRow := make([]uint8, w)
	xHits := make([]float64, 0, 32)

	for y := 0; y < h; y++ {
		py := float64(y) + 0.5
		clear(insideRow)
		anyHit := false
		for _, pm := range valid {
			if py < pm.minY || py > pm.maxY {
				continue
			}
			xHits = xHits[:0]
			pts := pm.pts
			j := len(pts) - 1
			for i := 0; i < len(pts); i++ {
				xi, yi := pts[i].X, pts[i].Y
				xj, yj := pts[j].X, pts[j].Y
				if (yi > py) != (yj > py) {
					xHits = append(xHits, xi+(xj-xi)*(py-yi)/(yj-yi))
				}
				j = i
			}
			if len(xHits) < 2 {
				continue
			}
			if len(xHits) <= 16 {
				for a := 1; a < len(xHits); a++ {
					v := xHits[a]
					b := a - 1
					for b >= 0 && xHits[b] > v {
						xHits[b+1] = xHits[b]
						b--
					}
					xHits[b+1] = v
				}
			} else {
				sort.Float64s(xHits)
			}
			val := uint8(1)
			if pm.sub {
				val = 0
			}
			for k := 0; k+1 < len(xHits); k += 2 {
				x0 := max(0, int(math.Ceil(xHits[k]-0.5)))
				x1 := min(w-1, int(math.Floor(xHits[k+1]-0.5)))
				if x0 <= x1 {
					anyHit = true
					for x := x0; x <= x1; x++ {
						insideRow[x] = val
					}
				}
			}
		}
		row := img.Pix[y*img.Stride : y*img.Stride+w*4]
		if !anyHit {
			for x := 0; x < w; x++ {
				row[x*4+3] = 0
			}
			continue
		}
		for x := 0; x < w; x++ {
			if insideRow[x] == 0 {
				row[x*4+3] = 0
			}
		}
	}
}

// RoundPolygonCorners converts sharp polygon vertices into smoothed quadratic-rounded vertices
// using polyline corner radius (0..10).
func RoundPolygonCorners(pts []PointF, radiusPx float64) []PointF {
	n := len(pts)
	if n < 3 || radiusPx <= 0 {
		return pts
	}
	out := make([]PointF, 0, n*5)
	for i := 0; i < n; i++ {
		prev := pts[(i+n-1)%n]
		cur := pts[i]
		next := pts[(i+1)%n]
		v1x, v1y := prev.X-cur.X, prev.Y-cur.Y
		v2x, v2y := next.X-cur.X, next.Y-cur.Y
		l1, l2 := math.Hypot(v1x, v1y), math.Hypot(v2x, v2y)
		if l1 < 1e-3 || l2 < 1e-3 {
			out = append(out, cur)
			continue
		}
		r := math.Min(radiusPx, math.Min(l1, l2)*0.45)
		p1 := PointF{X: cur.X + v1x/l1*r, Y: cur.Y + v1y/l1*r}
		p2 := PointF{X: cur.X + v2x/l2*r, Y: cur.Y + v2y/l2*r}
		const steps = 4
		for s := 0; s <= steps; s++ {
			t := float64(s) / steps
			u := 1 - t
			out = append(out, PointF{
				X: u*u*p1.X + 2*u*t*cur.X + t*t*p2.X,
				Y: u*u*p1.Y + 2*u*t*cur.Y + t*t*p2.Y,
			})
		}
	}
	return out
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
