package capture

import (
	"image"
	"image/color"
	"math"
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
	for i := 0; i < w*h*4 && i+3 < len(bgra); i += 4 {
		img.Pix[i] = bgra[i+2]
		img.Pix[i+1] = bgra[i+1]
		img.Pix[i+2] = bgra[i]
		if forceOpaque {
			img.Pix[i+3] = 255
		} else {
			img.Pix[i+3] = bgra[i+3]
		}
	}
	return img
}

// NRGBAToBGRA converts *image.NRGBA into top-down BGRA bytes.
func NRGBAToBGRA(img *image.NRGBA) []byte {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	out := make([]byte, w*h*4)
	for y := 0; y < h; y++ {
		src := img.Pix[y*img.Stride : y*img.Stride+w*4]
		dst := out[y*w*4 : (y+1)*w*4]
		for x := 0; x < w*4; x += 4 {
			dst[x] = src[x+2]
			dst[x+1] = src[x+1]
			dst[x+2] = src[x]
			dst[x+3] = src[x+3]
		}
	}
	return out
}

// ApplyEffects applies rounded corners, border/shadow, and optional HDPI downscaling.
func ApplyEffects(src *image.NRGBA, opts EffectOptions) *image.NRGBA {
	if src == nil || src.Bounds().Empty() {
		return src
	}
	img := cloneNRGBA(src)

	if opts.CornerRadius > 0 {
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

func applyDropShadow(src *image.NRGBA, blurRadius, cornerRadius int, col color.NRGBA) *image.NRGBA {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	pad := blurRadius * 2
	offY := max(2, blurRadius/3)
	dw, dh := sw+pad*2, sh+pad*2+offY
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))

	// Build silhouette alpha buffer positioned at (pad, pad+offY).
	alpha := make([]float64, dw*dh)
	for y := 0; y < sh; y++ {
		for x := 0; x < sw; x++ {
			a := float64(src.Pix[y*src.Stride+x*4+3]) / 255.0
			alpha[(y+pad+offY)*dw+(x+pad)] = a
		}
	}
	// 3-pass separable box blur approximates Gaussian shadow smoothly.
	boxBlur1D(alpha, dw, dh, max(1, blurRadius/2))
	boxBlur1D(alpha, dw, dh, max(1, blurRadius/2))
	boxBlur1D(alpha, dw, dh, max(1, blurRadius/2))

	ca := float64(col.A) / 255.0
	for y := 0; y < dh; y++ {
		for x := 0; x < dw; x++ {
			a := clamp01(alpha[y*dw+x] * ca)
			if a <= 0 {
				continue
			}
			do := y*dst.Stride + x*4
			dst.Pix[do] = col.R
			dst.Pix[do+1] = col.G
			dst.Pix[do+2] = col.B
			dst.Pix[do+3] = byte(math.Round(a * 255))
		}
	}
	// Composite sharp image on top at (pad, pad).
	for y := 0; y < sh; y++ {
		for x := 0; x < sw; x++ {
			so := y*src.Stride + x*4
			do := (y+pad)*dst.Stride + (x+pad)*4
			blendOver(dst.Pix[do:do+4], src.Pix[so:so+4])
		}
	}
	_ = cornerRadius
	return dst
}

func boxBlur1D(buf []float64, w, h, r int) {
	if r <= 0 || w <= 0 || h <= 0 {
		return
	}
	tmp := make([]float64, len(buf))
	div := float64(2*r + 1)
	// Horizontal pass.
	for y := 0; y < h; y++ {
		row := y * w
		sum := 0.0
		for k := -r; k <= r; k++ {
			sum += buf[row+clampInt(k, 0, w-1)]
		}
		for x := 0; x < w; x++ {
			tmp[row+x] = sum / div
			sum += buf[row+clampInt(x+r+1, 0, w-1)] - buf[row+clampInt(x-r, 0, w-1)]
		}
	}
	// Vertical pass.
	for x := 0; x < w; x++ {
		sum := 0.0
		for k := -r; k <= r; k++ {
			sum += tmp[clampInt(k, 0, h-1)*w+x]
		}
		for y := 0; y < h; y++ {
			buf[y*w+x] = sum / div
			sum += tmp[clampInt(y+r+1, 0, h-1)*w+x] - tmp[clampInt(y-r, 0, h-1)*w+x]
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
func ApplyPolygonMask(img *image.NRGBA, polys [][]PointF, subtract []bool) {
	if img == nil || len(polys) == 0 {
		return
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	for y := 0; y < h; y++ {
		py := float64(y) + 0.5
		for x := 0; x < w; x++ {
			px := float64(x) + 0.5
			inside := false
			for i, poly := range polys {
				if len(poly) < 3 {
					continue
				}
				if pointInPoly(px, py, poly) {
					if i < len(subtract) && subtract[i] {
						inside = false
					} else {
						inside = true
					}
				}
			}
			if !inside {
				img.Pix[y*img.Stride+x*4+3] = 0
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

func pointInPoly(x, y float64, poly []PointF) bool {
	inside := false
	j := len(poly) - 1
	for i := 0; i < len(poly); i++ {
		xi, yi := poly[i].X, poly[i].Y
		xj, yj := poly[j].X, poly[j].Y
		if ((yi > y) != (yj > y)) && (x < (xj-xi)*(y-yi)/(yj-yi+1e-12)+xi) {
			inside = !inside
		}
		j = i
	}
	return inside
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
