package annotate

import (
	"fmt"
	"html"
	"image"
	"image/color"
	"math"
	"runtime"
	"strings"
	"sync"
	"time"

	"SnipGlyph/internal/native"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/simd"
)

// RenderOptions controls annotation compositing onto a base image.
type RenderOptions struct {
	IncludeWatermark bool // Set false when entering OCR/Translation/Table/Formula 
	Now              time.Time
}

// Composite renders all annotations in doc onto a copy of base, returning the composited NRGBA image.
func Composite(base *image.NRGBA, doc *Document, opts RenderOptions) *image.NRGBA {
	return CompositeInto(nil, base, doc, opts)
}

// CompositeScaledInto renders doc scaled by (sx, sy) onto scaledBase (reusing dst if dimensions match).
// Used for sub-4ms interactive preview dragging on high-resolution canvases while preserving full-res export.
func CompositeScaledInto(dst, scaledBase *image.NRGBA, doc *Document, sx, sy float32, opts RenderOptions) *image.NRGBA {
	if scaledBase == nil {
		return nil
	}
	if doc == nil || doc.Hidden || (sx == 1 && sy == 1) || sx <= 0 || sy <= 0 {
		return CompositeInto(dst, scaledBase, doc, opts)
	}
	savg := (sx + sy) * 0.5
	scaledDoc := *doc
	scaledDoc.Items = make([]*Item, len(doc.Items))
	scalePt := func(p Pt) Pt { return Pt{X: p.X * sx, Y: p.Y * sy} }
	scaleRect := func(r RectF) RectF { return RectF{X: r.X * sx, Y: r.Y * sy, W: r.W * sx, H: r.H * sy} }

	for i, it := range doc.Items {
		if it == nil {
			continue
		}
		cp := *it
		cp.Rect = scaleRect(it.Rect)
		cp.Start = scalePt(it.Start)
		cp.End = scalePt(it.End)
		cp.BendPt = scalePt(it.BendPt)
		cp.ArrowTip = scalePt(it.ArrowTip)
		cp.NotePos = scalePt(it.NotePos)
		cp.LensCenter = scalePt(it.LensCenter)
		if len(it.Points) > 0 {
			cp.Points = make([]Pt, len(it.Points))
			for j, pt := range it.Points {
				cp.Points[j] = scalePt(pt)
			}
		}
		cp.StrokeWidth = max(1, it.StrokeWidth*savg)
		cp.CornerRad = it.CornerRad * savg
		if it.FontSize > 0 {
			cp.FontSize = max(6, it.FontSize*savg)
		}
		if it.CommentSize > 0 {
			cp.CommentSize = max(6, it.CommentSize*savg)
		}
		if it.TextStrokeW > 0 {
			cp.TextStrokeW = max(0.5, it.TextStrokeW*savg)
		}
		cp.TextBgRadius = it.TextBgRadius * savg
		cp.TextBgPad = it.TextBgPad * savg
		if it.SerialSize > 0 {
			cp.SerialSize = max(8, it.SerialSize*savg)
		}
		if it.MosaicStrength > 0 {
			cp.MosaicStrength = max(2, int(math.Round(float64(it.MosaicStrength)*float64(savg))))
		}
		scaledDoc.Items[i] = &cp
	}
	if len(doc.AutoTargets) > 0 {
		scaledDoc.AutoTargets = make([]AutoMosaicTarget, len(doc.AutoTargets))
		for i, t := range doc.AutoTargets {
			t.Rect = scaleRect(t.Rect)
			scaledDoc.AutoTargets[i] = t
		}
	}
	if doc.AutoStrength > 0 {
		scaledDoc.AutoStrength = max(2, int(math.Round(float64(doc.AutoStrength)*float64(savg))))
	}
	scaledDoc.SpotlightStrokeW = max(1, doc.SpotlightStrokeW*savg)
	if doc.Watermark != nil {
		wm := *doc.Watermark
		if wm.FontSize > 0 {
			wm.FontSize = max(6, int(math.Round(float64(wm.FontSize)*float64(savg))))
		}
		if wm.Spacing > 0 {
			wm.Spacing = max(4, int(math.Round(float64(wm.Spacing)*float64(savg))))
		}
		scaledDoc.Watermark = &wm
	}
	return CompositeInto(dst, scaledBase, &scaledDoc, opts)
}

// CompositeInto renders all annotations in doc onto dst (reusing dst if dimensions match,
// eliminating full-frame heap allocations during live interactive drawing).
func CompositeInto(dst, base *image.NRGBA, doc *Document, opts RenderOptions) *image.NRGBA {
	if base == nil {
		return nil
	}
	b := base.Bounds()
	w, h := b.Dx(), b.Dy()
	out := dst
	if out == nil || out.Bounds().Dx() != w || out.Bounds().Dy() != h || out.Stride != w*4 {
		out = image.NewNRGBA(image.Rect(0, 0, w, h))
	}
	if base.Stride == w*4 && b.Min.X == base.Rect.Min.X && b.Min.Y == base.Rect.Min.Y {
		copy(out.Pix[:w*h*4], base.Pix[:w*h*4])
	} else {
		for y := 0; y < h; y++ {
			so := (b.Min.Y-base.Rect.Min.Y+y)*base.Stride + (b.Min.X-base.Rect.Min.X)*4
			copy(out.Pix[y*out.Stride:y*out.Stride+w*4], base.Pix[so:so+w*4])
		}
	}
	if doc == nil || doc.Hidden {
		return out
	}

	// 1. Apply active Auto-Mosaic targets directly onto the current canvas.
	for _, tgt := range doc.AutoTargets {
		if tgt.Masked {
			applyMosaicRect(out, base, tgt.Rect.Normalized(), 0, 0, doc.AutoMode, doc.AutoStrength, doc.AutoFillColor)
		}
	}

	// 2. Render items in stacking order; collect Spotlights for merged union pass.
	var spotlights []*Item
	for _, it := range doc.Items {
		switch it.Tool {
		case ToolSpotlight:
			spotlights = append(spotlights, it)
		case ToolMosaic:
			if it.MosaicBrush {
				applyMosaicBrush(out, base, it)
			} else {
				applyMosaicRect(out, base, it.Rect.Normalized(), it.CornerRad, it.RotationDeg, it.MosaicMode, it.MosaicStrength, it.Color)
			}
		case ToolEraser:
			applyEraser(out, base, it)
		case ToolHighlighter:
			drawHighlighter(out, it)
		case ToolGeometry:
			drawGeometry(out, it)
		case ToolArrow:
			drawArrow(out, it)
		case ToolBrokenLine:
			drawBrokenLine(out, it)
		case ToolPencil:
			drawPencil(out, it)
		case ToolText:
			drawTextItem(out, it)
		case ToolSerial:
			drawSerialItem(out, it)
		case ToolMagnifier:
			drawMagnifier(out, base, it)
		case ToolAngle:
			drawAngle(out, it)
		}
	}

	// 3. Multi-spotlight union dimming pass (shared opacity & stroke across all spotlights).
	if len(spotlights) > 0 {
		applySpotlights(out, spotlights, doc.SpotlightOpacity, doc.SpotlightStroke, doc.SpotlightStrokeW, doc.SpotlightColor)
	}

	// 4. Canvas-wide dynamic watermark (excluded when entering OCR/AI recognition).
	if opts.IncludeWatermark && doc.Watermark != nil && strings.TrimSpace(doc.Watermark.Text) != "" {
		now := opts.Now
		if now.IsZero() {
			now = time.Now()
		}
		drawWatermark(out, doc.Watermark, now)
	}
	return out
}

// ---------- Pixel Blending & Primitives ----------

func setPixelAlpha(img *image.NRGBA, x, y int, c Color, alpha float32) {
	b := img.Bounds()
	if x < 0 || y < 0 || x >= b.Dx() || y >= b.Dy() || alpha <= 0 {
		return
	}
	sa := (float32(c.A) / 255.0) * clampF32(alpha, 0, 1)
	if sa <= 0 {
		return
	}
	off := y*img.Stride + x*4
	if sa >= 0.999 {
		img.Pix[off] = c.R
		img.Pix[off+1] = c.G
		img.Pix[off+2] = c.B
		img.Pix[off+3] = 255
		return
	}
	da := float32(img.Pix[off+3]) / 255.0
	outA := sa + da*(1-sa)
	if outA <= 1e-6 {
		return
	}
	img.Pix[off] = byte(clampF32((float32(c.R)*sa+float32(img.Pix[off])*da*(1-sa))/outA, 0, 255))
	img.Pix[off+1] = byte(clampF32((float32(c.G)*sa+float32(img.Pix[off+1])*da*(1-sa))/outA, 0, 255))
	img.Pix[off+2] = byte(clampF32((float32(c.B)*sa+float32(img.Pix[off+2])*da*(1-sa))/outA, 0, 255))
	img.Pix[off+3] = byte(clampF32(outA*255, 0, 255))
}

func setPixelMultiply(img *image.NRGBA, x, y int, c Color, alpha float32) {
	b := img.Bounds()
	if x < 0 || y < 0 || x >= b.Dx() || y >= b.Dy() || alpha <= 0 {
		return
	}
	sa := (float32(c.A) / 255.0) * clampF32(alpha, 0, 1)
	off := y*img.Stride + x*4
	dr, dg, db := float32(img.Pix[off]), float32(img.Pix[off+1]), float32(img.Pix[off+2])
	mr := (dr * float32(c.R)) / 255.0
	mg := (dg * float32(c.G)) / 255.0
	mb := (db * float32(c.B)) / 255.0
	img.Pix[off] = byte(clampF32(dr*(1-sa)+mr*sa, 0, 255))
	img.Pix[off+1] = byte(clampF32(dg*(1-sa)+mg*sa, 0, 255))
	img.Pix[off+2] = byte(clampF32(db*(1-sa)+mb*sa, 0, 255))
}

func drawThickSegment(img *image.NRGBA, ax, ay, bx, by, width float32, c Color, op float32, roundCap bool, multiply bool) {
	if width <= 0 {
		width = 2
	}
	r := width * 0.5
	radPad := r + 1.5
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	minX := max(0, int(math.Floor(float64(min(ax, bx)-radPad))))
	maxX := min(w-1, int(math.Ceil(float64(max(ax, bx)+radPad))))
	minY := max(0, int(math.Floor(float64(min(ay, by)-radPad))))
	maxY := min(h-1, int(math.Ceil(float64(max(ay, by)+radPad))))
	if minX > maxX || minY > maxY {
		return
	}

	dx, dy := bx-ax, by-ay
	l2 := dx*dx + dy*dy
	if l2 < 1e-6 {
		maxDistSq := (r + 0.5) * (r + 0.5)
		innerSq := max(0, r-0.5)
		innerSq *= innerSq
		for y := minY; y <= maxY; y++ {
			py := float32(y) + 0.5 - ay
			py2 := py * py
			for x := minX; x <= maxX; x++ {
				px := float32(x) + 0.5 - ax
				d2 := px*px + py2
				if d2 >= maxDistSq {
					continue
				}
				var cov float32
				if d2 <= innerSq {
					cov = 1
				} else {
					cov = clampF32(r+0.5-float32(math.Sqrt(float64(d2))), 0, 1)
				}
				if cov > 0 {
					if multiply {
						setPixelMultiply(img, x, y, c, op*cov)
					} else {
						setPixelAlpha(img, x, y, c, op*cov)
					}
				}
			}
		}
		return
	}

	invL2 := 1.0 / l2
	l := float32(math.Sqrt(float64(l2)))
	absDy := absF32(dy)
	// Active X-span culling per scanline: skips >98% of empty AABB pixels on diagonal lines!
	useSpanX := absDy > 1.0
	var slopeX, halfSpanX float32
	if useSpanX {
		slopeX = dx / dy
		halfSpanX = radPad*(l/absDy) + 1.5
	}
	maxDistSq := (r + 0.5) * (r + 0.5)
	innerSq := max(0, r-0.5)
	innerSq *= innerSq

	for y := minY; y <= maxY; y++ {
		py := float32(y) + 0.5
		xStart, xEnd := minX, maxX
		if useSpanX {
			xc := ax + (py-ay)*slopeX
			xStart = max(minX, int(math.Floor(float64(xc-halfSpanX))))
			xEnd = min(maxX, int(math.Ceil(float64(xc+halfSpanX))))
		}
		pyAyDy := (py - ay) * dy
		for x := xStart; x <= xEnd; x++ {
			px := float32(x) + 0.5
			t := ((px-ax)*dx + pyAyDy) * invL2
			if !roundCap && (t < 0 || t > 1) {
				continue
			}
			t = clampF32(t, 0, 1)
			qx := px - (ax + t*dx)
			qy := py - (ay + t*dy)
			d2 := qx*qx + qy*qy
			if d2 >= maxDistSq {
				continue
			}
			var cov float32
			if d2 <= innerSq {
				cov = 1
			} else {
				cov = clampF32(r+0.5-float32(math.Sqrt(float64(d2))), 0, 1)
			}
			if cov > 0 {
				if multiply {
					setPixelMultiply(img, x, y, c, op*cov)
				} else {
					setPixelAlpha(img, x, y, c, op*cov)
				}
			}
		}
	}
}

func drawDashedPolyline(img *image.NRGBA, pts []Pt, width float32, dash DashStyle, c Color, op float32, roundCap bool) {
	if len(pts) < 2 {
		if len(pts) == 1 {
			drawThickSegment(img, pts[0].X, pts[0].Y, pts[0].X, pts[0].Y, width, c, op, true, false)
		}
		return
	}
	if dash == DashSolid {
		for i := 0; i+1 < len(pts); i++ {
			drawThickSegment(img, pts[i].X, pts[i].Y, pts[i+1].X, pts[i+1].Y, width, c, op, roundCap, false)
		}
		return
	}
	w := max(1, width)
	var pattern []float32
	switch dash {
	case DashDashed:
		pattern = []float32{w * 4, w * 2.5}
	case DashDotted:
		pattern = []float32{w, w * 2}
	case DashDashDot:
		pattern = []float32{w * 4, w * 2, w, w * 2}
	case DashDashDotDot:
		pattern = []float32{w * 4, w * 2, w, w * 1.6, w, w * 2}
	default:
		pattern = []float32{1e9}
	}
	patIdx := 0
	patRem := pattern[0]
	drawOn := true

	for i := 0; i+1 < len(pts); i++ {
		ax, ay := pts[i].X, pts[i].Y
		bx, by := pts[i+1].X, pts[i+1].Y
		segLen := float32(math.Hypot(float64(bx-ax), float64(by-ay)))
		if segLen < 1e-4 {
			continue
		}
		ux, uy := (bx-ax)/segLen, (by-ay)/segLen
		pos := float32(0)
		for pos < segLen {
			step := min(patRem, segLen-pos)
			if drawOn && step > 0.1 {
				drawThickSegment(img, ax+ux*pos, ay+uy*pos, ax+ux*(pos+step), ay+uy*(pos+step), width, c, op, roundCap, false)
			}
			pos += step
			patRem -= step
			if patRem <= 1e-3 {
				patIdx = (patIdx + 1) % len(pattern)
				patRem = pattern[patIdx]
				drawOn = !drawOn
			}
		}
	}
}

func fillPolygon(img *image.NRGBA, pts []Pt, c Color, op float32) {
	if len(pts) < 3 || op <= 0 {
		return
	}
	minX, minY := float32(math.MaxFloat32), float32(math.MaxFloat32)
	maxX, maxY := float32(-math.MaxFloat32), float32(-math.MaxFloat32)
	for _, p := range pts {
		if p.X < minX {
			minX = p.X
		}
		if p.Y < minY {
			minY = p.Y
		}
		if p.X > maxX {
			maxX = p.X
		}
		if p.Y > maxY {
			maxY = p.Y
		}
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	x0 := max(0, int(math.Floor(float64(minX))))
	y0 := max(0, int(math.Floor(float64(minY))))
	x1 := min(w-1, int(math.Ceil(float64(maxX))))
	y1 := min(h-1, int(math.Ceil(float64(maxY))))
	if x0 > x1 || y0 > y1 {
		return
	}
	xHits := make([]float32, 0, 16)
	for y := y0; y <= y1; y++ {
		py := float32(y) + 0.5
		xHits = xHits[:0]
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
		for a := 1; a < len(xHits); a++ {
			v := xHits[a]
			b := a - 1
			for b >= 0 && xHits[b] > v {
				xHits[b+1] = xHits[b]
				b--
			}
			xHits[b+1] = v
		}
		for k := 0; k+1 < len(xHits); k += 2 {
			sx0 := max(x0, int(math.Ceil(float64(xHits[k]-0.5))))
			sx1 := min(x1, int(math.Floor(float64(xHits[k+1]-0.5))))
			for x := sx0; x <= sx1; x++ {
				setPixelAlpha(img, x, y, c, op)
			}
		}
	}
}



// ---------- 1. Geometry (Rect / RoundedRect / Ellipse / Sector / Annular Sector / Ring) ----------

func blendSpanAlpha(row []byte, x0, x1 int, c Color, alpha float32) {
	if x0 >= x1 || alpha <= 0 {
		return
	}
	sa := (float32(c.A) / 255.0) * clampF32(alpha, 0, 1)
	if sa <= 0 {
		return
	}
	span := row[x0*4 : x1*4]
	if sa >= 0.999 {
		simd.FillRGBA32(span, c.R, c.G, c.B, 255)
		return
	}
	if simd.AllOpaque(span) {
		a256 := uint32(sa*256.0 + 0.5)
		inv := 256 - a256
		sr := uint32(c.R) * a256
		sg := uint32(c.G) * a256
		sb := uint32(c.B) * a256
		for i := 0; i < len(span); i += 4 {
			span[i] = byte((sr + uint32(span[i])*inv) >> 8)
			span[i+1] = byte((sg + uint32(span[i+1])*inv) >> 8)
			span[i+2] = byte((sb + uint32(span[i+2])*inv) >> 8)
		}
		return
	}
	for i := 0; i < len(span); i += 4 {
		da := float32(span[i+3]) / 255.0
		outA := sa + da*(1-sa)
		if outA <= 1e-6 {
			continue
		}
		span[i] = byte(clampF32((float32(c.R)*sa+float32(span[i])*da*(1-sa))/outA, 0, 255))
		span[i+1] = byte(clampF32((float32(c.G)*sa+float32(span[i+1])*da*(1-sa))/outA, 0, 255))
		span[i+2] = byte(clampF32((float32(c.B)*sa+float32(span[i+2])*da*(1-sa))/outA, 0, 255))
		span[i+3] = byte(clampF32(outA*255, 0, 255))
	}
}

func drawGeometry(img *image.NRGBA, it *Item) {
	r := it.Rect.Normalized()
	if r.W < 1 || r.H < 1 {
		return
	}
	op := itemOpacity(it)
	sw := max(1, it.StrokeWidth)
	cx, cy := r.X+r.W/2, r.Y+r.H/2
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	if it.GeoShape == ShapeBracket {
		drawBracket(img, r, sw, it.Color, op)
		return
	}

	// Ultra-fast axis-aligned rectangle path (RotationDeg == 0):
	// Tight AABB, SIMD span fill/blend on flat interior/edges, SDF only on the 4 cr x cr corners.
	if it.GeoShape == ShapeRect && it.RotationDeg == 0 {
		hw, hh := r.W/2, r.H/2
		cr := clampF32(it.CornerRad, 0, min(hw, hh))
		if !it.Filled && it.Dash != DashSolid {
			pts := sampleRoundedRect(r, cr, 0)
			drawDashedPolyline(img, pts, sw, it.Dash, it.Color, op, true)
			return
		}
		pad := float32(1.5)
		if !it.Filled {
			pad = sw*0.5 + 1.5
		}
		x0 := max(0, int(math.Floor(float64(r.X-pad))))
		y0 := max(0, int(math.Floor(float64(r.Y-pad))))
		x1 := min(w-1, int(math.Ceil(float64(r.X+r.W+pad))))
		y1 := min(h-1, int(math.Ceil(float64(r.Y+r.H+pad))))
		if x0 > x1 || y0 > y1 {
			return
		}

		midX0 := max(x0, int(math.Ceil(float64(cx-(hw-cr)-0.5))))
		midX1 := min(x1, int(math.Floor(float64(cx+(hw-cr)-0.5))))
		if it.Filled {
			inX0 := max(x0, int(math.Ceil(float64(cx-(hw-0.5)-0.5))))
			inX1 := min(x1, int(math.Floor(float64(cx+(hw-0.5)-0.5))))
			for y := y0; y <= y1; y++ {
				ly := float32(y) + 0.5 - cy
				absLy := absF32(ly)
				if absLy >= hh+0.5 {
					continue
				}
				row := img.Pix[y*img.Stride:]
				if absLy <= hh-cr-0.5 && inX0 <= inX1 {
					blendSpanAlpha(row, inX0, inX1+1, it.Color, op)
					for x := x0; x < inX0; x++ {
						cov := clampF32(0.5-(absF32(float32(x)+0.5-cx)-hw), 0, 1)
						if cov > 0 {
							setPixelAlpha(img, x, y, it.Color, op*cov)
						}
					}
					for x := inX1 + 1; x <= x1; x++ {
						cov := clampF32(0.5-(absF32(float32(x)+0.5-cx)-hw), 0, 1)
						if cov > 0 {
							setPixelAlpha(img, x, y, it.Color, op*cov)
						}
					}
					continue
				}
				if midX0 <= midX1 {
					cov := clampF32(0.5-(absLy-hh), 0, 1)
					if cov > 0 {
						blendSpanAlpha(row, midX0, midX1+1, it.Color, op*cov)
					}
					for x := x0; x < midX0; x++ {
						d := sdRoundedBox(float32(x)+0.5-cx, ly, hw, hh, cr)
						if cov := clampF32(0.5-d, 0, 1); cov > 0 {
							setPixelAlpha(img, x, y, it.Color, op*cov)
						}
					}
					for x := midX1 + 1; x <= x1; x++ {
						d := sdRoundedBox(float32(x)+0.5-cx, ly, hw, hh, cr)
						if cov := clampF32(0.5-d, 0, 1); cov > 0 {
							setPixelAlpha(img, x, y, it.Color, op*cov)
						}
					}
				} else {
					for x := x0; x <= x1; x++ {
						d := sdRoundedBox(float32(x)+0.5-cx, ly, hw, hh, cr)
						if cov := clampF32(0.5-d, 0, 1); cov > 0 {
							setPixelAlpha(img, x, y, it.Color, op*cov)
						}
					}
				}
			}
			return
		}

		halfSW := sw * 0.5
		strokeInset := max(cr, halfSW+0.5)
		sMidX0 := max(x0, int(math.Ceil(float64(cx-(hw-strokeInset)-0.5))))
		sMidX1 := min(x1, int(math.Floor(float64(cx+(hw-strokeInset)-0.5))))
		vertFlatLimit := hh - strokeInset
		leftEnd := min(x1, int(math.Ceil(float64(r.X+halfSW+0.5))))
		rightStart := max(x0, int(math.Floor(float64(r.X+r.W-halfSW-1.5))))
		for y := y0; y <= y1; y++ {
			ly := float32(y) + 0.5 - cy
			absLy := absF32(ly)
			if absLy >= hh+halfSW+0.5 {
				continue
			}
			row := img.Pix[y*img.Stride:]
			if absLy <= vertFlatLimit && leftEnd < rightStart {
				for x := x0; x <= leftEnd; x++ {
					d := absF32(float32(x)+0.5-cx) - hw
					if cov := clampF32(halfSW+0.5-absF32(d), 0, 1); cov > 0 {
						setPixelAlpha(img, x, y, it.Color, op*cov)
					}
				}
				for x := rightStart; x <= x1; x++ {
					d := absF32(float32(x)+0.5-cx) - hw
					if cov := clampF32(halfSW+0.5-absF32(d), 0, 1); cov > 0 {
						setPixelAlpha(img, x, y, it.Color, op*cov)
					}
				}
				continue
			}
			if sMidX0 <= sMidX1 {
				if cov := clampF32(halfSW+0.5-absF32(absLy-hh), 0, 1); cov > 0 {
					blendSpanAlpha(row, sMidX0, sMidX1+1, it.Color, op*cov)
				}
				for x := x0; x < sMidX0; x++ {
					d := sdRoundedBox(float32(x)+0.5-cx, ly, hw, hh, cr)
					if cov := clampF32(halfSW+0.5-absF32(d), 0, 1); cov > 0 {
						setPixelAlpha(img, x, y, it.Color, op*cov)
					}
				}
				for x := sMidX1 + 1; x <= x1; x++ {
					d := sdRoundedBox(float32(x)+0.5-cx, ly, hw, hh, cr)
					if cov := clampF32(halfSW+0.5-absF32(d), 0, 1); cov > 0 {
						setPixelAlpha(img, x, y, it.Color, op*cov)
					}
				}
			} else {
				for x := x0; x <= x1; x++ {
					d := sdRoundedBox(float32(x)+0.5-cx, ly, hw, hh, cr)
					if cov := clampF32(halfSW+0.5-absF32(d), 0, 1); cov > 0 {
						setPixelAlpha(img, x, y, it.Color, op*cov)
					}
				}
			}
		}
		return
	}

	rad := float64(it.RotationDeg) * math.Pi / 180.0
	cosA, sinA := float32(math.Cos(-rad)), float32(math.Sin(-rad))

	diag := float32(math.Hypot(float64(r.W), float64(r.H)))/2 + sw + 2
	x0 := max(0, int(math.Floor(float64(cx-diag))))
	y0 := max(0, int(math.Floor(float64(cy-diag))))
	x1 := min(w-1, int(math.Ceil(float64(cx+diag))))
	y1 := min(h-1, int(math.Ceil(float64(cy+diag))))

	if it.GeoShape == ShapeRect {
		hw, hh := r.W/2, r.H/2
		cr := clampF32(it.CornerRad, 0, min(hw, hh))
		if !it.Filled && it.Dash != DashSolid {
			pts := sampleRoundedRect(r, cr, it.RotationDeg)
			drawDashedPolyline(img, pts, sw, it.Dash, it.Color, op, true)
			return
		}
		for y := y0; y <= y1; y++ {
			for x := x0; x <= x1; x++ {
				lx := (float32(x)+0.5-cx)*cosA - (float32(y)+0.5-cy)*sinA
				ly := (float32(x)+0.5-cx)*sinA + (float32(y)+0.5-cy)*cosA
				d := sdRoundedBox(lx, ly, hw, hh, cr)
				if it.Filled {
					cov := clampF32(0.5-d, 0, 1)
					if cov > 0 {
						setPixelAlpha(img, x, y, it.Color, op*cov)
					}
				} else {
					cov := clampF32(sw/2+0.5-absF32(d), 0, 1)
					if cov > 0 {
						setPixelAlpha(img, x, y, it.Color, op*cov)
					}
				}
			}
		}
		return
	}

	rx, ry := r.W/2, r.H/2
	sweep := it.SweepAngle
	if sweep <= 0 || sweep >= 360 {
		sweep = 360
	}
	inner := clampF32(it.InnerRatio, 0, 0.95)
	if it.RotationDeg == 0 && sweep == 360 && inner == 0 {
		avgR := (rx + ry) / 2
		pad := float32(1.5)
		if !it.Filled {
			pad = sw*0.5 + 1.5
		}
		ex0 := max(0, int(math.Floor(float64(r.X-pad))))
		ey0 := max(0, int(math.Floor(float64(r.Y-pad))))
		ex1 := min(w-1, int(math.Ceil(float64(r.X+r.W+pad))))
		ey1 := min(h-1, int(math.Ceil(float64(r.Y+r.H+pad))))
		invRx, invRy := 1.0/rx, 1.0/ry
		outerNorm := 1.0 + pad/max(1, avgR)
		outerNormSq := outerNorm * outerNorm
		innerNorm := float32(0)
		if !it.Filled {
			innerNorm = max(0, 1.0-pad/max(1, avgR))
		}
		innerNormSq := innerNorm * innerNorm
		halfSW := sw * 0.5
		for y := ey0; y <= ey1; y++ {
			ny := (float32(y) + 0.5 - cy) * invRy
			ny2 := ny * ny
			if ny2 > outerNormSq {
				continue
			}
			hxOut := rx * float32(math.Sqrt(float64(outerNormSq-ny2)))
			sx0 := max(ex0, int(math.Floor(float64(cx-hxOut))))
			sx1 := min(ex1, int(math.Ceil(float64(cx+hxOut))))
			if sx0 > sx1 {
				continue
			}
			if it.Filled {
				solidNorm := max(0, 1.0-0.6/max(1, avgR))
				solidSq := solidNorm * solidNorm
				if ny2 < solidSq {
					hxIn := rx * float32(math.Sqrt(float64(solidSq-ny2)))
					ix0 := max(sx0, int(math.Ceil(float64(cx-hxIn))))
					ix1 := min(sx1, int(math.Floor(float64(cx+hxIn))))
					if ix0 <= ix1 {
						blendSpanAlpha(img.Pix[y*img.Stride:], ix0, ix1+1, it.Color, op)
						for x := sx0; x < ix0; x++ {
							nx := (float32(x) + 0.5 - cx) * invRx
							distOut := (float32(math.Sqrt(float64(nx*nx+ny2))) - 1.0) * avgR
							if cov := clampF32(0.5-distOut, 0, 1); cov > 0 {
								setPixelAlpha(img, x, y, it.Color, op*cov)
							}
						}
						for x := ix1 + 1; x <= sx1; x++ {
							nx := (float32(x) + 0.5 - cx) * invRx
							distOut := (float32(math.Sqrt(float64(nx*nx+ny2))) - 1.0) * avgR
							if cov := clampF32(0.5-distOut, 0, 1); cov > 0 {
								setPixelAlpha(img, x, y, it.Color, op*cov)
							}
						}
						continue
					}
				}
				for x := sx0; x <= sx1; x++ {
					nx := (float32(x) + 0.5 - cx) * invRx
					distOut := (float32(math.Sqrt(float64(nx*nx+ny2))) - 1.0) * avgR
					if cov := clampF32(0.5-distOut, 0, 1); cov > 0 {
						setPixelAlpha(img, x, y, it.Color, op*cov)
					}
				}
				continue
			}
			if innerNormSq > ny2 {
				hxIn := rx * float32(math.Sqrt(float64(innerNormSq-ny2)))
				hole0 := max(sx0, int(math.Ceil(float64(cx-hxIn))))
				hole1 := min(sx1, int(math.Floor(float64(cx+hxIn))))
				for x := sx0; x < hole0; x++ {
					nx := (float32(x) + 0.5 - cx) * invRx
					distOut := (float32(math.Sqrt(float64(nx*nx+ny2))) - 1.0) * avgR
					if cov := clampF32(halfSW+0.5-absF32(distOut), 0, 1); cov > 0 {
						setPixelAlpha(img, x, y, it.Color, op*cov)
					}
				}
				for x := hole1 + 1; x <= sx1; x++ {
					nx := (float32(x) + 0.5 - cx) * invRx
					distOut := (float32(math.Sqrt(float64(nx*nx+ny2))) - 1.0) * avgR
					if cov := clampF32(halfSW+0.5-absF32(distOut), 0, 1); cov > 0 {
						setPixelAlpha(img, x, y, it.Color, op*cov)
					}
				}
			} else {
				for x := sx0; x <= sx1; x++ {
					nx := (float32(x) + 0.5 - cx) * invRx
					distOut := (float32(math.Sqrt(float64(nx*nx+ny2))) - 1.0) * avgR
					if cov := clampF32(halfSW+0.5-absF32(distOut), 0, 1); cov > 0 {
						setPixelAlpha(img, x, y, it.Color, op*cov)
					}
				}
			}
		}
		return
	}
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			lx := (float32(x)+0.5-cx)*cosA - (float32(y)+0.5-cy)*sinA
			ly := (float32(x)+0.5-cx)*sinA + (float32(y)+0.5-cy)*cosA
			nx, ny := lx/rx, ly/ry
			normR := float32(math.Hypot(float64(nx), float64(ny)))
			if sweep < 360 {
				ang := float32(math.Atan2(float64(ny), float64(nx)) * 180 / math.Pi)
				if ang < 0 {
					ang += 360
				}
				start := float32(math.Mod(float64(it.StartAngle), 360))
				if start < 0 {
					start += 360
				}
				rel := ang - start
				if rel < 0 {
					rel += 360
				}
				if rel > sweep {
					continue
				}
			}
			avgR := (rx + ry) / 2
			distOut := (normR - 1.0) * avgR
			if it.Filled {
				covOut := clampF32(0.5-distOut, 0, 1)
				covIn := float32(1)
				if inner > 0 {
					distIn := (inner - normR) * avgR
					covIn = clampF32(0.5-distIn, 0, 1)
				}
				cov := min(covOut, covIn)
				if cov > 0 {
					setPixelAlpha(img, x, y, it.Color, op*cov)
				}
			} else {
				cov := clampF32(sw/2+0.5-absF32(distOut), 0, 1)
				if inner > 0 {
					distIn := (normR - inner) * avgR
					cov = max(cov, clampF32(sw/2+0.5-absF32(distIn), 0, 1))
				}
				if cov > 0 {
					setPixelAlpha(img, x, y, it.Color, op*cov)
				}
			}
		}
	}
}

func sdRoundedBox(px, py, bx, by, r float32) float32 {
	qx := absF32(px) - bx + r
	qy := absF32(py) - by + r
	return float32(math.Hypot(float64(max(qx, 0)), float64(max(qy, 0)))) + min(max(qx, qy), 0) - r
}

func sampleRoundedRect(r RectF, cr, rotDeg float32) []Pt {
	cx, cy := r.X+r.W/2, r.Y+r.H/2
	rad := float64(rotDeg) * math.Pi / 180
	c, s := float32(math.Cos(rad)), float32(math.Sin(rad))
	rot := func(x, y float32) Pt {
		dx, dy := x-cx, y-cy
		return Pt{X: cx + dx*c - dy*s, Y: cy + dx*s + dy*c}
	}
	pts := []Pt{
		rot(r.X+cr, r.Y), rot(r.X+r.W-cr, r.Y),
		rot(r.X+r.W, r.Y+cr), rot(r.X+r.W, r.Y+r.H-cr),
		rot(r.X+r.W-cr, r.Y+r.H), rot(r.X+cr, r.Y+r.H),
		rot(r.X, r.Y+r.H-cr), rot(r.X, r.Y+cr),
		rot(r.X+cr, r.Y),
	}
	return pts
}

// ---------- 2. Arrow (10 shapes, curved Bezier, comment text) ----------

func drawArrow(img *image.NRGBA, it *Item) {
	op := itemOpacity(it)
	sw := max(1.5, it.StrokeWidth)
	var shaft []Pt
	if it.HasBend {
		const steps = 24
		shaft = make([]Pt, 0, steps+1)
		for i := 0; i <= steps; i++ {
			t := float32(i) / steps
			u := 1 - t
			shaft = append(shaft, Pt{
				X: u*u*it.Start.X + 2*u*t*it.BendPt.X + t*t*it.End.X,
				Y: u*u*it.Start.Y + 2*u*t*it.BendPt.Y + t*t*it.End.Y,
			})
		}
	} else {
		shaft = []Pt{it.Start, it.End}
	}

	drawArrowPass := func(passCol Color, passSW, headExtra float32, passOp float32) {
		if it.ArrowShape == ArrowFilled || it.ArrowShape == ArrowContour {
			drawTaperedArrow(img, it.Start, it.End, passSW, it.ArrowShape == ArrowFilled, it.Dash, passCol, passOp)
			return
		}
		drawDashedPolyline(img, shaft, passSW, it.Dash, passCol, passOp, true)
		endPrev := shaft[len(shaft)-2]
		startNext := shaft[1]
		headLen := max(10, sw*3.6) + headExtra
		switch it.ArrowShape {
		case ArrowStraight:
			drawArrowHead(img, endPrev, it.End, headLen, true, true, passCol, passOp, passSW)
		case ArrowStraightBoth:
			drawArrowHead(img, endPrev, it.End, headLen, true, true, passCol, passOp, passSW)
			drawArrowHead(img, startNext, it.Start, headLen, true, true, passCol, passOp, passSW)
		case ArrowLine:
			drawArrowHead(img, endPrev, it.End, headLen, false, false, passCol, passOp, passSW)
		case ArrowLineBoth:
			drawArrowHead(img, endPrev, it.End, headLen, false, false, passCol, passOp, passSW)
			drawArrowHead(img, startNext, it.Start, headLen, false, false, passCol, passOp, passSW)
		case ArrowSolid:
			drawArrowHead(img, endPrev, it.End, headLen, true, false, passCol, passOp, passSW)
		case ArrowSolidBoth:
			drawArrowHead(img, endPrev, it.End, headLen, true, false, passCol, passOp, passSW)
			drawArrowHead(img, startNext, it.Start, headLen, true, false, passCol, passOp, passSW)
		case ArrowDimLine:
			drawPerpTick(img, it.Start, startNext, headLen*0.7, passSW, passCol, passOp)
			drawPerpTick(img, it.End, endPrev, headLen*0.7, passSW, passCol, passOp)
		case ArrowDimArrow:
			drawPerpTick(img, it.Start, startNext, headLen*0.7, passSW, passCol, passOp)
			drawPerpTick(img, it.End, endPrev, headLen*0.7, passSW, passCol, passOp)
			drawArrowHead(img, endPrev, it.End, headLen*0.8, true, false, passCol, passOp, passSW)
			drawArrowHead(img, startNext, it.Start, headLen*0.8, true, false, passCol, passOp, passSW)
		}
	}
	if it.ArrowOutline {
		halo := ContrastOutlineColor(it.Color)
		drawArrowPass(halo, sw+3.0, 2.5, op*0.90)
	}
	drawArrowPass(it.Color, sw, 0, op)

	// Arrow midpoint comment text or calibrated physical-scale measurement readout.
	labelTxt := strings.TrimSpace(it.Comment)
	if labelTxt == "" && (it.ArrowShape == ArrowDimLine || it.ArrowShape == ArrowDimArrow) && (it.ShowMeasure || it.ScaleUnit != "") {
		pxDist := math.Hypot(float64(it.End.X-it.Start.X), float64(it.End.Y-it.Start.Y))
		labelTxt = FormatDistanceLabel(pxDist, it.ScalePxPerUnit, it.ScaleUnit)
	}
	if labelTxt != "" {
		mid := shaft[len(shaft)/2]
		angDeg := float32(0)
		if it.CommentFollow && len(shaft) >= 2 {
			idx := len(shaft) / 2
			a, b := shaft[max(0, idx-1)], shaft[min(len(shaft)-1, idx+1)]
			angDeg = float32(math.Atan2(float64(b.Y-a.Y), float64(b.X-a.X)) * 180 / math.Pi)
			if angDeg > 90 || angDeg < -90 {
				angDeg += 180
			}
		}
		fs := it.CommentSize
		if fs <= 0 {
			fs = max(13, sw*3.5)
		}
		col := it.CommentColor
		if col.A == 0 {
			col = it.Color
		}
		renderSVGTextBox(img, labelTxt, mid.X, mid.Y-fs, fs, "Microsoft YaHei UI", false, false, col, false, 0, Color{}, it.CommentHasBg, it.CommentBg, 0.85, 4, 4, angDeg, op)
	}
}

func drawArrowHead(img *image.NRGBA, from, tip Pt, headLen float32, filled, concave bool, c Color, op, sw float32) {
	dx, dy := tip.X-from.X, tip.Y-from.Y
	l := float32(math.Hypot(float64(dx), float64(dy)))
	if l < 1e-3 {
		return
	}
	ux, uy := dx/l, dy/l
	px, py := -uy, ux
	halfW := headLen * 0.45
	left := Pt{X: tip.X - ux*headLen + px*halfW, Y: tip.Y - uy*headLen + py*halfW}
	right := Pt{X: tip.X - ux*headLen - px*halfW, Y: tip.Y - uy*headLen - py*halfW}
	if !filled {
		drawThickSegment(img, left.X, left.Y, tip.X, tip.Y, sw, c, op, true, false)
		drawThickSegment(img, right.X, right.Y, tip.X, tip.Y, sw, c, op, true, false)
		return
	}
	if concave {
		notch := Pt{X: tip.X - ux*headLen*0.72, Y: tip.Y - uy*headLen*0.72}
		fillPolygon(img, []Pt{tip, left, notch, right}, c, op)
	} else {
		fillPolygon(img, []Pt{tip, left, right}, c, op)
	}
}

func drawTaperedArrow(img *image.NRGBA, start, tip Pt, sw float32, filled bool, dash DashStyle, c Color, op float32) {
	dx, dy := tip.X-start.X, tip.Y-start.Y
	l := float32(math.Hypot(float64(dx), float64(dy)))
	if l < 2 {
		return
	}
	ux, uy := dx/l, dy/l
	px, py := -uy, ux
	headLen := min(l*0.45, max(12, sw*4))
	neckHalf := max(2, sw*0.9)
	headHalf := max(6, sw*2.1)
	neck := Pt{X: tip.X - ux*headLen, Y: tip.Y - uy*headLen}
	poly := []Pt{
		start,
		{X: neck.X + px*neckHalf, Y: neck.Y + py*neckHalf},
		{X: neck.X + px*headHalf, Y: neck.Y + py*headHalf},
		tip,
		{X: neck.X - px*headHalf, Y: neck.Y - py*headHalf},
		{X: neck.X - px*neckHalf, Y: neck.Y - py*neckHalf},
	}
	if filled {
		fillPolygon(img, poly, c, op)
	} else {
		closed := append(poly, poly[0])
		drawDashedPolyline(img, closed, max(1.5, sw*0.5), dash, c, op, true)
	}
}

func drawPerpTick(img *image.NRGBA, at, toward Pt, tickLen, sw float32, c Color, op float32) {
	dx, dy := toward.X-at.X, toward.Y-at.Y
	l := float32(math.Hypot(float64(dx), float64(dy)))
	if l < 1e-3 {
		return
	}
	px, py := -dy/l*tickLen, dx/l*tickLen
	drawThickSegment(img, at.X-px, at.Y-py, at.X+px, at.Y+py, sw, c, op, true, false)
}

// ---------- 3. Broken-line (Polyline / Smooth Curve / Wavy / Filled / End Markers) ----------

func drawBrokenLine(img *image.NRGBA, it *Item) {
	if len(it.Points) < 2 {
		return
	}
	op := itemOpacity(it)
	sw := max(1.5, it.StrokeWidth)
	pts := it.Points
	if it.SmoothCurve && len(pts) >= 3 {
		pts = catmullRomSpline(pts, 10)
	}
	if it.Dash == DashFilled && len(pts) >= 3 {
		fillPolygon(img, pts, it.Color, op)
		return
	}
	if it.Dash == DashWavy {
		pts = generateWavyPath(pts, max(3, sw*1.2), max(10, sw*4))
		drawDashedPolyline(img, pts, sw, DashSolid, it.Color, op, it.RoundCap)
	} else {
		drawDashedPolyline(img, pts, sw, it.Dash, it.Color, op, it.RoundCap)
	}
	// Endpoint markers.
	if it.StartMarker != MarkerNone && len(pts) >= 2 {
		drawEndpointMarker(img, pts[1], pts[0], it.StartMarker, sw, it.Color, op)
	}
	if it.EndMarker != MarkerNone && len(pts) >= 2 {
		drawEndpointMarker(img, pts[len(pts)-2], pts[len(pts)-1], it.EndMarker, sw, it.Color, op)
	}
}

func catmullRomSpline(pts []Pt, subdiv int) []Pt {
	n := len(pts)
	out := make([]Pt, 0, (n-1)*subdiv+1)
	for i := 0; i < n-1; i++ {
		p0 := pts[max(0, i-1)]
		p1 := pts[i]
		p2 := pts[i+1]
		p3 := pts[min(n-1, i+2)]
		for s := 0; s < subdiv; s++ {
			t := float32(s) / float32(subdiv)
			t2, t3 := t*t, t*t*t
			x := 0.5 * ((2 * p1.X) + (-p0.X+p2.X)*t + (2*p0.X-5*p1.X+4*p2.X-p3.X)*t2 + (-p0.X+3*p1.X-3*p2.X+p3.X)*t3)
			y := 0.5 * ((2 * p1.Y) + (-p0.Y+p2.Y)*t + (2*p0.Y-5*p1.Y+4*p2.Y-p3.Y)*t2 + (-p0.Y+3*p1.Y-3*p2.Y+p3.Y)*t3)
			out = append(out, Pt{X: x, Y: y})
		}
	}
	out = append(out, pts[n-1])
	return out
}

func generateWavyPath(pts []Pt, amp, wavelength float32) []Pt {
	var out []Pt
	phase := float32(0)
	for i := 0; i+1 < len(pts); i++ {
		ax, ay := pts[i].X, pts[i].Y
		bx, by := pts[i+1].X, pts[i+1].Y
		l := float32(math.Hypot(float64(bx-ax), float64(by-ay)))
		if l < 1 {
			continue
		}
		ux, uy := (bx-ax)/l, (by-ay)/l
		px, py := -uy, ux
		steps := max(2, int(l/2))
		for s := 0; s <= steps; s++ {
			d := l * float32(s) / float32(steps)
			off := amp * float32(math.Sin(float64(phase+d)*2*math.Pi/float64(wavelength)))
			out = append(out, Pt{X: ax + ux*d + px*off, Y: ay + uy*d + py*off})
		}
		phase += l
	}
	return out
}

func drawEndpointMarker(img *image.NRGBA, from, at Pt, m EndpointMarker, sw float32, c Color, op float32) {
	sz := max(8, sw*3)
	switch m {
	case MarkerArrow:
		drawArrowHead(img, from, at, sz, true, false, c, op, sw)
	case MarkerDot:
		drawThickSegment(img, at.X, at.Y, at.X, at.Y, sz*0.9, c, op, true, false)
	case MarkerDiamond:
		r := sz * 0.55
		fillPolygon(img, []Pt{{at.X, at.Y - r}, {at.X + r, at.Y}, {at.X, at.Y + r}, {at.X - r, at.Y}}, c, op)
	case MarkerSlash:
		drawThickSegment(img, at.X-sz*0.4, at.Y+sz*0.4, at.X+sz*0.4, at.Y-sz*0.4, sw, c, op, true, false)
	case MarkerCross:
		drawThickSegment(img, at.X-sz*0.4, at.Y-sz*0.4, at.X+sz*0.4, at.Y+sz*0.4, sw, c, op, true, false)
		drawThickSegment(img, at.X-sz*0.4, at.Y+sz*0.4, at.X+sz*0.4, at.Y-sz*0.4, sw, c, op, true, false)
	}
}

// ---------- 4. Pencil & 5. Highlighter ----------

func drawPencil(img *image.NRGBA, it *Item) {
	if len(it.Points) == 0 {
		return
	}
	op := itemOpacity(it)
	sw := max(1, it.StrokeWidth)
	// Variable width is drawn segment by segment, which has no dash pattern; a dashed
	// stroke keeps its dashes at the base width instead.
	if it.SpeedPressure && it.Dash == DashSolid && len(it.PointWidths) == len(it.Points) && len(it.Points) >= 2 {
		for i := 0; i < len(it.Points)-1; i++ {
			wSeg := (it.PointWidths[i] + it.PointWidths[i+1]) * 0.5
			drawThickSegment(img, it.Points[i].X, it.Points[i].Y, it.Points[i+1].X, it.Points[i+1].Y, max(1, wSeg), it.Color, op, true, false)
		}
		return
	}
	pts := it.Points
	if it.SmoothStroke && len(pts) >= 4 {
		pts = catmullRomSpline(pts, 4)
	}
	drawDashedPolyline(img, pts, sw, it.Dash, it.Color, op, true)
}

func drawHighlighter(img *image.NRGBA, it *Item) {
	op := itemOpacity(it)
	mult := it.Blend == BlendMultiply
	if op >= 0.99 && !mult {
		op = 0.42
	}
	bw, bh := img.Bounds().Dx(), img.Bounds().Dy()
	if bw <= 0 || bh <= 0 {
		return
	}

	if it.HighlighterMode == HighlighterRect {
		r := it.Rect.Normalized()
		if r.W < 1 || r.H < 1 {
			return
		}
		rad := min(7.0, min(r.W, r.H)*0.22)
		x0 := max(0, int(math.Floor(float64(r.X-1))))
		y0 := max(0, int(math.Floor(float64(r.Y-1))))
		x1 := min(bw-1, int(math.Ceil(float64(r.X+r.W+1))))
		y1 := min(bh-1, int(math.Ceil(float64(r.Y+r.H+1))))
		cx, cy := r.X+r.W*0.5, r.Y+r.H*0.5
		hx, hy := max(0, r.W*0.5-rad), max(0, r.H*0.5-rad)
		for y := y0; y <= y1; y++ {
			py := float32(y) + 0.5
			dy := max(float32(0), float32(math.Abs(float64(py-cy)))-hy)
			for x := x0; x <= x1; x++ {
				px := float32(x) + 0.5
				dx := max(float32(0), float32(math.Abs(float64(px-cx)))-hx)
				dist := float32(math.Sqrt(float64(dx*dx+dy*dy))) - rad
				cov := clampF32(0.5-dist, 0, 1)
				if cov <= 0.004 {
					continue
				}
				if mult {
					setPixelMultiply(img, x, y, it.Color, op*cov)
				} else {
					setPixelAlpha(img, x, y, it.Color, op*cov)
				}
			}
		}
		return
	}

	// Freehand chisel-nib marker pen: rasterize smooth spline into a single-pass coverage
	// mask first so overlapping / back-and-forth strokes never double-darken!
	pts := it.Points
	if len(pts) >= 4 {
		pts = catmullRomSpline(pts, 4)
	} else if len(pts) < 2 {
		pts = []Pt{it.Start, it.End}
	}

	sw := max(12, it.StrokeWidth)
	// Chisel highlighter tip: slightly taller vertically than horizontally like a real angled felt nib.
	rx := max(3.5, sw*0.32)
	ry := max(5.0, sw*0.52)

	minX, maxX := pts[0].X, pts[0].X
	minY, maxY := pts[0].Y, pts[0].Y
	for _, p := range pts[1:] {
		minX, maxX = min(minX, p.X), max(maxX, p.X)
		minY, maxY = min(minY, p.Y), max(maxY, p.Y)
	}
	bx0 := max(0, int(math.Floor(float64(minX-rx-2))))
	by0 := max(0, int(math.Floor(float64(minY-ry-2))))
	bx1 := min(bw-1, int(math.Ceil(float64(maxX+rx+2))))
	by1 := min(bh-1, int(math.Ceil(float64(maxY+ry+2))))
	if bx1 < bx0 || by1 < by0 {
		return
	}
	mw, mh := bx1-bx0+1, by1-by0+1
	mask := make([]uint8, mw*mh)

	stampChiselSeg := func(ax, ay, cx2, cy2 float32) {
		sx0 := max(bx0, int(math.Floor(float64(min(ax, cx2)-rx-1.5))))
		sy0 := max(by0, int(math.Floor(float64(min(ay, cy2)-ry-1.5))))
		sx1 := min(bx1, int(math.Ceil(float64(max(ax, cx2)+rx+1.5))))
		sy1 := min(by1, int(math.Ceil(float64(max(ay, cy2)+ry+1.5))))
		vx, vy := (cx2-ax)/rx, (cy2-ay)/ry
		vLen2 := vx*vx + vy*vy
		avgR := (rx + ry) * 0.5
		for y := sy0; y <= sy1; y++ {
			py := (float32(y) + 0.5 - ay) / ry
			rowOff := (y - by0) * mw
			for x := sx0; x <= sx1; x++ {
				px := (float32(x) + 0.5 - ax) / rx
				var t float32
				if vLen2 > 1e-6 {
					t = clampF32((px*vx+py*vy)/vLen2, 0, 1)
				}
				dx := px - t*vx
				dy := py - t*vy
				normDist := float32(math.Sqrt(float64(dx*dx + dy*dy)))
				pxDist := (normDist - 1.0) * avgR
				cov := clampF32(0.5-pxDist, 0, 1)
				if cov > 0 {
					c8 := uint8(cov*255.0 + 0.5)
					idx := rowOff + (x - bx0)
					if c8 > mask[idx] {
						mask[idx] = c8
					}
				}
			}
		}
	}

	if len(pts) == 1 {
		stampChiselSeg(pts[0].X, pts[0].Y, pts[0].X, pts[0].Y)
	} else {
		for i := 0; i+1 < len(pts); i++ {
			stampChiselSeg(pts[i].X, pts[i].Y, pts[i+1].X, pts[i+1].Y)
		}
	}

	for y := by0; y <= by1; y++ {
		rowOff := (y - by0) * mw
		for x := bx0; x <= bx1; x++ {
			c8 := mask[rowOff+(x-bx0)]
			if c8 == 0 {
				continue
			}
			a := op * (float32(c8) / 255.0)
			if mult {
				setPixelMultiply(img, x, y, it.Color, a)
			} else {
				setPixelAlpha(img, x, y, it.Color, a)
			}
		}
	}
}

// ---------- 6. Text & 7. Serial & 13. Watermark (SVG -> resvg system-font crisp raster) ----------

func drawTextItem(img *image.NRGBA, it *Item) {
	op := itemOpacity(it)
	r := it.Rect.Normalized()
	if it.HasArrow {
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		drawArrow(img, &Item{
			Tool:        ToolArrow,
			Start:       Pt{cx, cy},
			End:         it.ArrowTip,
			Color:       it.Color,
			Opacity:     op,
			StrokeWidth: max(2, it.FontSize/8),
			ArrowShape:  ArrowSolid,
		})
	}
	fontName := it.FontName
	if fontName == "" {
		fontName = "Microsoft YaHei UI"
	}
	fs := it.FontSize
	if fs <= 0 {
		fs = 18
	}
	renderSVGTextBox(img, it.Text, r.X, r.Y, fs, fontName, it.Bold, it.Italic, it.Color,
		it.TextStroke, it.TextStrokeW, it.TextStrokeCol,
		it.TextBg, it.TextBgCol, it.TextBgOpacity, it.TextBgRadius, it.TextBgPad, it.RotationDeg, op)
}

func drawSerialItem(img *image.NRGBA, it *Item) {
	op := itemOpacity(it)
	sz := it.SerialSize
	if sz <= 0 {
		sz = 30
	}
	r := sz * 0.5
	colHex := hexRGB(it.Color)
	topCol := Color{
		R: uint8(min(255, int(it.Color.R)+26)),
		G: uint8(min(255, int(it.Color.G)+26)),
		B: uint8(min(255, int(it.Color.B)+26)),
		A: 255,
	}
	topHex := hexRGB(topCol)

	lum := 0.299*float64(it.Color.R) + 0.587*float64(it.Color.G) + 0.114*float64(it.Color.B)
	ringHex := "#FFFFFF"
	if lum > 228 {
		ringHex = "#27272A"
	}

	fg := it.SerialFgColor
	if fg.A == 0 {
		if it.SerialStyle == SerialHollowCircle || it.SerialStyle == SerialTextOnly {
			fg = it.Color
		} else if lum > 185 {
			fg = Color{R: 24, G: 24, B: 27, A: 255}
		} else {
			fg = Color{R: 255, G: 255, B: 255, A: 255}
		}
	}
	fgHex := hexRGB(fg)

	// Integrated callout pointer when dragged away from badge center:
	// - Close range (< 2.8*r): tangent teardrop pin tail rendered seamlessly inside the badge SVG;
	// - Long range (>= 2.8*r): crisp white-haloed callout arrow starting at badge perimeter (r + 2).
	useTeardrop := false
	var tipDX, tipDY, tipDist float32
	if it.HasArrow {
		tipDX = it.ArrowTip.X - it.Start.X
		tipDY = it.ArrowTip.Y - it.Start.Y
		tipDist = float32(math.Hypot(float64(tipDX), float64(tipDY)))
		if tipDist > r+4 {
			if tipDist < r*2.85 && it.SerialStyle != SerialHollowCircle && it.SerialStyle != SerialTextOnly {
				useTeardrop = true
			} else {
				ux, uy := tipDX/tipDist, tipDY/tipDist
				startPt := Pt{X: it.Start.X + ux*(r+1.5), Y: it.Start.Y + uy*(r+1.5)}
				sw := max(2.2, sz*0.115)
				// Subtle white contrast halo behind callout arrow
				drawArrow(img, &Item{
					Tool:        ToolArrow,
					Start:       startPt,
					End:         it.ArrowTip,
					Color:       Color{R: 255, G: 255, B: 255, A: 255},
					Opacity:     op * 0.85,
					StrokeWidth: sw + 2.0,
					ArrowShape:  ArrowSolid,
				})
				drawArrow(img, &Item{
					Tool:        ToolArrow,
					Start:       startPt,
					End:         it.ArrowTip,
					Color:       it.Color,
					Opacity:     op,
					StrokeWidth: sw,
					ArrowShape:  ArrowSolid,
				})
			}
		}
	}

	pad := max(10, sz*0.35)
	if useTeardrop {
		pad = tipDist + 8
	}
	half := float32(math.Ceil(float64(r + pad)))
	svgW := int(half * 2)
	svgH := svgW
	cx, cy := half, half

	ringW := max(1.6, sz*0.068)
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" opacity="%.3f">`, svgW, svgH, op)
	fmt.Fprintf(&b, `<defs><linearGradient id="sgBg" x1="0" y1="0" x2="0" y2="1"><stop offset="0%%" stop-color="%s"/><stop offset="100%%" stop-color="%s"/></linearGradient></defs>`, topHex, colHex)

	if useTeardrop {
		ang := math.Atan2(float64(tipDY), float64(tipDX))
		halfSpread := math.Acos(math.Min(0.92, math.Max(0.28, float64(r/tipDist))))
		a1, a2 := ang-halfSpread, ang+halfSpread
		p1x, p1y := cx+r*float32(math.Cos(a1)), cy+r*float32(math.Sin(a1))
		p2x, p2y := cx+r*float32(math.Cos(a2)), cy+r*float32(math.Sin(a2))
		tx, ty := cx+tipDX, cy+tipDY
		so := max(1.2, sz*0.055)
		fmt.Fprintf(&b, `<polygon points="%.1f,%.1f %.1f,%.1f %.1f,%.1f" fill="#000000" fill-opacity="0.22"/>`, p1x, p1y+so, tx, ty+so, p2x, p2y+so)
		fmt.Fprintf(&b, `<polygon points="%.1f,%.1f %.1f,%.1f %.1f,%.1f" fill="url(#sgBg)" stroke="%s" stroke-width="%.2f" stroke-linejoin="round"/>`,
			p1x, p1y, tx, ty, p2x, p2y, ringHex, ringW)
	}

	shOff := max(1.2, sz*0.06)
	switch it.SerialStyle {
	case SerialHollowCircle:
		hw := max(2.4, sz*0.095)
		fmt.Fprintf(&b, `<circle cx="%.1f" cy="%.1f" r="%.1f" fill="#FFFFFF" fill-opacity="0.82"/>`, cx, cy, r-hw*0.5)
		fmt.Fprintf(&b, `<circle cx="%.1f" cy="%.1f" r="%.1f" fill="none" stroke="#000000" stroke-opacity="0.20" stroke-width="%.2f"/>`, cx, cy+shOff*0.7, r-hw*0.5, hw+1.2)
		fmt.Fprintf(&b, `<circle cx="%.1f" cy="%.1f" r="%.1f" fill="none" stroke="%s" stroke-width="%.2f"/>`, cx, cy, r-hw*0.5, colHex, hw)
	case SerialRoundedSquare:
		rx := sz * 0.26
		fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="%.1f" fill="#000000" fill-opacity="0.24"/>`, cx-r, cy-r+shOff, sz, sz, rx)
		fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="%.1f" fill="url(#sgBg)" stroke="%s" stroke-width="%.2f"/>`,
			cx-r+ringW*0.5, cy-r+ringW*0.5, sz-ringW, sz-ringW, rx, ringHex, ringW)
	case SerialTextOnly:
		// Crisp floating text with contrast halo
	default: // SerialSolidCircle & SerialOutlinedCircle -> unified elevated Fluent pill badge
		fmt.Fprintf(&b, `<circle cx="%.1f" cy="%.1f" r="%.1f" fill="#000000" fill-opacity="0.14"/>`, cx, cy+shOff*1.15, r+0.9)
		fmt.Fprintf(&b, `<circle cx="%.1f" cy="%.1f" r="%.1f" fill="#000000" fill-opacity="0.24"/>`, cx, cy+shOff*0.75, r)
		fmt.Fprintf(&b, `<circle cx="%.1f" cy="%.1f" r="%.1f" fill="url(#sgBg)" stroke="%s" stroke-width="%.2f"/>`, cx, cy, r-ringW*0.45, ringHex, ringW)
		if useTeardrop {
			// Seamless inner fill patch over the circle-tail seam so only the outer white perimeter remains!
			fmt.Fprintf(&b, `<circle cx="%.1f" cy="%.1f" r="%.1f" fill="url(#sgBg)"/>`, cx, cy, r-ringW*0.95)
		}
	}

	label := FormatSerialLabel(it.SerialFormat, it.SerialNumber)
	runeCount := len([]rune(label))
	fs := sz * 0.54
	if runeCount == 2 {
		fs = sz * 0.45
	} else if runeCount >= 3 {
		fs = sz * 0.37
	}
	textStroke := ""
	if it.SerialStyle == SerialTextOnly {
		textStroke = fmt.Sprintf(` stroke="%s" stroke-width="2.4" paint-order="stroke"`, ringHex)
	}
	// Cap-height baseline calibration (0.355 * fs) centers Western digits/letters and CJK numerals cleanly!
	ty := cy + fs*0.355
	fmt.Fprintf(&b, `<text x="%.2f" y="%.2f" text-anchor="middle" font-family="Segoe UI, Bahnschrift, Microsoft YaHei UI, sans-serif" font-weight="700" font-size="%.2f" fill="%s"%s>%s</text></svg>`,
		cx, ty, fs, fgHex, textStroke, html.EscapeString(label))
	compositeSVGAt(img, []byte(b.String()), int(math.Round(float64(it.Start.X-cx))), int(math.Round(float64(it.Start.Y-cy))))

	if strings.TrimSpace(it.NoteText) != "" {
		nx, ny := it.NotePos.X, it.NotePos.Y
		if nx == 0 && ny == 0 {
			nx, ny = it.Start.X+r+10, it.Start.Y-r/2
		}
		if it.NoteLeader {
			drawThickSegment(img, it.Start.X, it.Start.Y, nx, ny+8, 1.5, it.Color, op, true, false)
		}
		renderSVGTextBox(img, it.NoteText, nx, ny, max(14, sz*0.52), "Microsoft YaHei UI", false, false, it.Color, false, 0, Color{}, false, Color{}, 0, 0, 0, 0, op)
	}
}

func drawWatermark(img *image.NRGBA, wm *WatermarkSpec, now time.Time) {
	text := ExpandWatermarkTokens(save.ExpandTemplate(wm.Text, save.Meta{Now: now}, false), "", now)
	if strings.TrimSpace(text) == "" {
		return
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	op := clampF32(float32(wm.Opacity)/100.0, 0.1, 1.0)
	fs := max(8, min(80, wm.FontSize))
	font := wm.FontName
	if font == "" {
		font = "Microsoft YaHei UI"
	}
	strokeAttr := ""
	if wm.Stroke {
		lum := 0.299*float64(wm.Color.R) + 0.587*float64(wm.Color.G) + 0.114*float64(wm.Color.B)
		sc := "#FFFFFF"
		if lum > 140 {
			sc = "#000000"
		}
		strokeAttr = fmt.Sprintf(` stroke="%s" stroke-width="1.2" paint-order="stroke"`, sc)
	}
	lines := strings.Split(text, "\n")
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d">`, w, h)

	emitText := func(x, y float64, anchor string, rotate float32) {
		rot := ""
		if rotate != 0 {
			rot = fmt.Sprintf(` transform="rotate(%.1f %.1f %.1f)"`, rotate, x, y)
		}
		for li, ln := range lines {
			fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" text-anchor="%s" font-family="%s, Segoe UI, sans-serif" font-size="%d" fill="%s" fill-opacity="%.3f"%s%s>%s</text>`,
				x, y+float64(li)*float64(fs)*1.3, anchor, html.EscapeString(font), fs, hexRGB(wm.Color), op, strokeAttr, rot, html.EscapeString(ln))
		}
	}

	if wm.Position == WatermarkTile {
		angle := wm.TileAngle
		if angle == 0 {
			angle = -30
		}
		stepX := max(80, len([]rune(lines[0]))*fs+wm.Spacing*4)
		stepY := max(60, len(lines)*fs*2+wm.Spacing*3)
		for y := -h / 2; y < h*3/2; y += stepY {
			for x := -w / 2; x < w*3/2; x += stepX {
				emitText(float64(x), float64(y), "start", angle)
			}
		}
	} else {
		pad := float64(fs)
		blockH := float64(len(lines)*fs) * 1.25
		switch wm.Position {
		case WatermarkTopLeft:
			emitText(pad, pad+float64(fs), "start", 0)
		case WatermarkTopCenter:
			emitText(float64(w)/2, pad+float64(fs), "middle", 0)
		case WatermarkTopRight:
			emitText(float64(w)-pad, pad+float64(fs), "end", 0)
		case WatermarkCenter:
			emitText(float64(w)/2, float64(h)/2-blockH/2+float64(fs), "middle", 0)
		case WatermarkBottomLeft:
			emitText(pad, float64(h)-pad-blockH+float64(fs), "start", 0)
		case WatermarkBottomCenter:
			emitText(float64(w)/2, float64(h)-pad-blockH+float64(fs), "middle", 0)
		case WatermarkBottomRight:
			emitText(float64(w)-pad, float64(h)-pad-blockH+float64(fs), "end", 0)
		}
	}
	b.WriteString(`</svg>`)
	compositeSVGAt(img, []byte(b.String()), 0, 0)
}

func renderSVGTextBox(
	img *image.NRGBA, text string, x, y, fontSize float32, fontName string, bold, italic bool,
	fg Color, hasStroke bool, strokeW float32, strokeCol Color,
	hasBg bool, bgCol Color, bgOp, bgRad, bgPad, rotDeg, op float32,
) {
	if text == "" || (!hasBg && strings.TrimSpace(text) == "") {
		return
	}
	lines := strings.Split(text, "\n")
	padX, padY, lineH := TextPaddingAndLineHeight(fontSize, hasBg, bgPad)
	boxW, boxH := MeasureTextBounds(text, fontSize, bold, hasBg, bgPad)
	margin := int(math.Ceil(float64(max(boxW, boxH) * 0.5)))
	svgW := int(math.Ceil(float64(boxW))) + margin*2
	svgH := int(math.Ceil(float64(boxH))) + margin*2

	weight := "400"
	if bold {
		weight = "700"
	}
	style := "normal"
	if italic {
		style = "italic"
	}
	strokeAttr := ""
	if hasStroke {
		sw := max(1, strokeW)
		strokeAttr = fmt.Sprintf(` stroke="%s" stroke-width="%.1f" paint-order="stroke"`, hexRGB(strokeCol), sw)
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" opacity="%.3f">`, svgW, svgH, op)
	cx, cy := float32(margin)+boxW/2, float32(margin)+boxH/2
	fmt.Fprintf(&b, `<g transform="rotate(%.1f %.1f %.1f)">`, rotDeg, cx, cy)
	if hasBg {
		bop := bgOp
		if bop <= 0 {
			bop = 0.85
		}
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%.1f" height="%.1f" rx="%.1f" fill="%s" fill-opacity="%.3f"/>`,
			margin, margin, boxW, boxH, bgRad, hexRGB(bgCol), bop)
	}
	for i, ln := range lines {
		ty := float32(margin) + padY + fontSize*1.02 + float32(i)*lineH
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" xml:space="preserve" font-family="%s, Segoe UI, sans-serif" font-weight="%s" font-style="%s" font-size="%.1f" fill="%s"%s>%s</text>`,
			float32(margin)+padX+1, ty, html.EscapeString(fontName), weight, style, fontSize, hexRGB(fg), strokeAttr, html.EscapeString(ln))
	}
	b.WriteString(`</g></svg>`)
	compositeSVGAt(img, []byte(b.String()), int(math.Round(float64(x)))-margin, int(math.Round(float64(y)))-margin)
}

type cachedSVGRaster struct {
	w, h int
	pix  []byte
}

var (
	svgCacheMu  sync.Mutex
	svgCacheCur = make(map[uint64]cachedSVGRaster, 64)
	svgCacheOld = make(map[uint64]cachedSVGRaster)
)

func fnv64aBytes(p []byte) uint64 {
	var h uint64 = 14695981039346656037
	for _, b := range p {
		h ^= uint64(b)
		h *= 1099511628211
	}
	return h
}

func compositeSVGAt(dst *image.NRGBA, svgBytes []byte, ox, oy int) {
	if !native.Available() {
		return
	}
	sum := fnv64aBytes(svgBytes)
	svgCacheMu.Lock()
	ent, ok := svgCacheCur[sum]
	if !ok {
		if oldEnt, okOld := svgCacheOld[sum]; okOld {
			delete(svgCacheOld, sum)
			svgCacheCur[sum] = oldEnt
			ent = oldEnt
			ok = true
		}
	}
	svgCacheMu.Unlock()

	if ok && ent.w > 0 && ent.h > 0 && len(ent.pix) == ent.w*ent.h*4 {
		blitPremulBGRAAt(dst, ent.pix, ent.w, ent.h, ox, oy)
		return
	}

	ras, err := native.SVGToBGRA(svgBytes, 0, 0, 1.0)
	if err != nil || ras.Width <= 0 || ras.Height <= 0 {
		return
	}
	// Cache reasonably sized text/badge/comment rasters (<= 512 KB each, max 64 per gen).
	if len(ras.Pix) <= 512*1024 {
		svgCacheMu.Lock()
		if len(svgCacheCur) >= 64 {
			svgCacheOld = svgCacheCur
			svgCacheCur = make(map[uint64]cachedSVGRaster, 64)
		}
		svgCacheCur[sum] = cachedSVGRaster{w: ras.Width, h: ras.Height, pix: ras.Pix}
		svgCacheMu.Unlock()
	}
	blitPremulBGRAAt(dst, ras.Pix, ras.Width, ras.Height, ox, oy)
}

func blitPremulBGRAAt(dst *image.NRGBA, rasPix []byte, rasW, rasH, ox, oy int) {
	ras := struct {
		Pix           []byte
		Width, Height int
	}{Pix: rasPix, Width: rasW, Height: rasH}
	dw, dh := dst.Bounds().Dx(), dst.Bounds().Dy()
	yStart := max(0, -oy)
	yEnd := min(ras.Height, dh-oy)
	xStart := max(0, -ox)
	xEnd := min(ras.Width, dw-ox)
	if xStart >= xEnd || yStart >= yEnd {
		return
	}
	for y := yStart; y < yEnd; y++ {
		dy := oy + y
		dstRow := dst.Pix[dy*dst.Stride:]
		srcRow := ras.Pix[y*ras.Width*4:]
		for x := xStart; x < xEnd; x++ {
			so := x * 4
			sa := uint32(srcRow[so+3])
			if sa == 0 {
				continue
			}
			do := (ox + x) * 4
			if sa == 255 {
				dstRow[do] = srcRow[so+2]
				dstRow[do+1] = srcRow[so+1]
				dstRow[do+2] = srcRow[so]
				dstRow[do+3] = 255
				continue
			}
			da := uint32(dstRow[do+3])
			if da == 255 {
				inv := 255 - sa
				tr := uint32(dstRow[do])*inv + 128
				tg := uint32(dstRow[do+1])*inv + 128
				tb := uint32(dstRow[do+2])*inv + 128
				dstRow[do] = byte(min(255, uint32(srcRow[so+2])+((tr+(tr>>8))>>8)))
				dstRow[do+1] = byte(min(255, uint32(srcRow[so+1])+((tg+(tg>>8))>>8)))
				dstRow[do+2] = byte(min(255, uint32(srcRow[so])+((tb+(tb>>8))>>8)))
			} else {
				f := 255.0 / float64(sa)
				b := byte(min(255, int(math.Round(float64(srcRow[so])*f))))
				g := byte(min(255, int(math.Round(float64(srcRow[so+1])*f))))
				r := byte(min(255, int(math.Round(float64(srcRow[so+2])*f))))
				setPixelAlpha(dst, ox+x, dy, Color{R: r, G: g, B: b, A: byte(sa)}, 1.0)
			}
		}
	}
}

// ---------- 8. Mosaic & 9. Auto-Mosaic (Pixelate / Gaussian Blur / Solid Fill) ----------

type blurScratch struct {
	patch   []byte
	tmp     []byte
	colSums []uint32
}

func (s *blurScratch) ensure(w, h int) {
	n := w * h * 4
	if cap(s.patch) < n {
		s.patch = make([]byte, n)
	} else {
		s.patch = s.patch[:n]
	}
	if cap(s.tmp) < n {
		s.tmp = make([]byte, n)
	} else {
		s.tmp = s.tmp[:n]
	}
	stride := w * 4
	if cap(s.colSums) < stride {
		s.colSums = make([]uint32, stride)
	} else {
		s.colSums = s.colSums[:stride]
	}
}

var blurScratchPool = sync.Pool{
	New: func() any { return new(blurScratch) },
}

func applyMosaicRect(dst, base *image.NRGBA, r RectF, cornerRad, rotDeg float32, mode MosaicMode, strength int, fillCol Color) {
	w, h := dst.Bounds().Dx(), dst.Bounds().Dy()
	x0 := max(0, int(math.Floor(float64(r.X))))
	y0 := max(0, int(math.Floor(float64(r.Y))))
	x1 := min(w, int(math.Ceil(float64(r.X+r.W))))
	y1 := min(h, int(math.Ceil(float64(r.Y+r.H))))
	if x1 <= x0 || y1 <= y0 {
		return
	}
	rw, rh := x1-x0, y1-y0
	if strength <= 0 {
		strength = 10
	}
	simpleRect := cornerRad <= 0.01 && rotDeg == 0

	switch mode {
	case MosaicInpaint:
		// The inpaint bounds are inclusive; x1, y1 are one past the box.
		if simpleRect {
			InpaintRect(dst, x0, y0, x1-1, y1-1)
			return
		}
		// Rounded or rotated: fill only the pixels inside the shape, as the other modes do.
		mask := make([]uint8, rw*rh)
		inside := false
		for y := y0; y < y1; y++ {
			for x := x0; x < x1; x++ {
				if inRoundedRect(float32(x)+0.5, float32(y)+0.5, r, cornerRad, rotDeg) {
					mask[(y-y0)*rw+(x-x0)] = 1
					inside = true
				}
			}
		}
		if inside {
			InpaintMask(dst, x0, y0, x1-1, y1-1, mask, rw)
		}
		return
	case MosaicSolidFill:
		if fillCol.A == 0 {
			fillCol = Color{R: 0, G: 0, B: 0, A: 255}
		}
		if simpleRect && fillCol.A == 255 {
			rowBuf := make([]byte, rw*4)
			simd.FillRGBA32(rowBuf, fillCol.R, fillCol.G, fillCol.B, 255)
			for y := y0; y < y1; y++ {
				copy(dst.Pix[y*dst.Stride+x0*4:y*dst.Stride+x1*4], rowBuf)
			}
			return
		}
		for y := y0; y < y1; y++ {
			for x := x0; x < x1; x++ {
				if simpleRect || inRoundedRect(float32(x)+0.5, float32(y)+0.5, r, cornerRad, rotDeg) {
					setPixelAlpha(dst, x, y, fillCol, 1.0)
				}
			}
		}
	case MosaicPixelate:
		blk := max(2, strength)
		var rowFill []byte
		if simpleRect {
			rowFill = make([]byte, blk*4)
		}
		for by := y0; by < y1; by += blk {
			ey := min(y1, by+blk)
			for bx := x0; bx < x1; bx += blk {
				ex := min(x1, bx+blk)
				var sr, sg, sb, sa, cnt int
				for y := by; y < ey; y++ {
					row := dst.Pix[y*dst.Stride:]
					for x := bx; x < ex; x++ {
						off := x * 4
						sr += int(row[off])
						sg += int(row[off+1])
						sb += int(row[off+2])
						sa += int(row[off+3])
						cnt++
					}
				}
				if cnt == 0 {
					continue
				}
				ar, ag, ab, aa := byte(sr/cnt), byte(sg/cnt), byte(sb/cnt), byte(sa/cnt)
				if simpleRect {
					spanBytes := (ex - bx) * 4
					simd.FillRGBA32(rowFill[:spanBytes], ar, ag, ab, aa)
					for y := by; y < ey; y++ {
						copy(dst.Pix[y*dst.Stride+bx*4:y*dst.Stride+ex*4], rowFill[:spanBytes])
					}
				} else {
					for y := by; y < ey; y++ {
						row := dst.Pix[y*dst.Stride:]
						for x := bx; x < ex; x++ {
							if inRoundedRect(float32(x)+0.5, float32(y)+0.5, r, cornerRad, rotDeg) {
								off := x * 4
								row[off], row[off+1], row[off+2], row[off+3] = ar, ag, ab, aa
							}
						}
					}
				}
			}
		}
	case MosaicBlur:
		rad := max(1, strength/2)
		sc := blurScratchPool.Get().(*blurScratch)
		sc.ensure(rw, rh)
		patch := sc.patch
		for y := 0; y < rh; y++ {
			copy(patch[y*rw*4:(y+1)*rw*4], dst.Pix[(y0+y)*dst.Stride+x0*4:(y0+y)*dst.Stride+x1*4])
		}
		blurRGBAFast(patch, sc.tmp, sc.colSums, rw, rh, rad)
		blurRGBAFast(patch, sc.tmp, sc.colSums, rw, rh, rad)
		if simpleRect {
			for y := 0; y < rh; y++ {
				copy(dst.Pix[(y0+y)*dst.Stride+x0*4:(y0+y)*dst.Stride+x1*4], patch[y*rw*4:(y+1)*rw*4])
			}
		} else {
			for y := 0; y < rh; y++ {
				dstRow := dst.Pix[(y0+y)*dst.Stride:]
				srcRow := patch[y*rw*4:]
				for x := 0; x < rw; x++ {
					if inRoundedRect(float32(x0+x)+0.5, float32(y0+y)+0.5, r, cornerRad, rotDeg) {
						so := x * 4
						do := (x0 + x) * 4
						dstRow[do], dstRow[do+1], dstRow[do+2], dstRow[do+3] = srcRow[so], srcRow[so+1], srcRow[so+2], srcRow[so+3]
					}
				}
			}
		}
		blurScratchPool.Put(sc)
	}
	_ = base
}

var mosaicBrushMaskPool = sync.Pool{
	New: func() any { return new([]uint8) },
}

func applyMosaicBrush(dst, base *image.NRGBA, it *Item) {
	if len(it.Points) == 0 {
		return
	}
	w, h := dst.Bounds().Dx(), dst.Bounds().Dy()
	rad := max(6, it.StrokeWidth/2)
	minX, minY := float32(math.MaxFloat32), float32(math.MaxFloat32)
	maxX, maxY := float32(-math.MaxFloat32), float32(-math.MaxFloat32)
	for _, p := range it.Points {
		minX = min(minX, p.X-rad)
		minY = min(minY, p.Y-rad)
		maxX = max(maxX, p.X+rad)
		maxY = max(maxY, p.Y+rad)
	}
	blk := max(2, it.MosaicStrength)
	x0 := max(0, (int(math.Floor(float64(minX)))/blk)*blk)
	y0 := max(0, (int(math.Floor(float64(minY)))/blk)*blk)
	x1 := min(w, ((int(math.Ceil(float64(maxX)))+blk-1)/blk)*blk)
	y1 := min(h, ((int(math.Ceil(float64(maxY)))+blk-1)/blk)*blk)
	if x1 <= x0 || y1 <= y0 {
		return
	}
	pw, ph := x1-x0, y1-y0
	maskPtr := mosaicBrushMaskPool.Get().(*[]uint8)
	mask := *maskPtr
	if cap(mask) < pw*ph {
		mask = make([]uint8, pw*ph)
	} else {
		mask = mask[:pw*ph]
		clear(mask)
	}
	defer func() {
		*maskPtr = mask
		mosaicBrushMaskPool.Put(maskPtr)
	}()

	rasterizeCapsuleMask(mask, pw, ph, x0, y0, it.Points, rad)

	switch it.MosaicMode {
	case MosaicPixelate:
		for by := 0; by < ph; by += blk {
			ey := min(ph, by+blk)
			for bx := 0; bx < pw; bx += blk {
				ex := min(pw, bx+blk)
				touched := false
				for ly := by; ly < ey && !touched; ly++ {
					mRow := mask[ly*pw+bx : ly*pw+ex]
					for _, mv := range mRow {
						if mv != 0 {
							touched = true
							break
						}
					}
				}
				if !touched {
					continue
				}
				var sr, sg, sb, sa, cnt int
				for ly := by; ly < ey; ly++ {
					row := dst.Pix[(y0+ly)*dst.Stride:]
					for lx := bx; lx < ex; lx++ {
						off := (x0 + lx) * 4
						sr += int(row[off])
						sg += int(row[off+1])
						sb += int(row[off+2])
						sa += int(row[off+3])
						cnt++
					}
				}
				if cnt == 0 {
					continue
				}
				ar, ag, ab, aa := byte(sr/cnt), byte(sg/cnt), byte(sb/cnt), byte(sa/cnt)
				for ly := by; ly < ey; ly++ {
					mRow := mask[ly*pw:]
					dRow := dst.Pix[(y0+ly)*dst.Stride:]
					for lx := bx; lx < ex; lx++ {
						if mRow[lx] != 0 {
							do := (x0 + lx) * 4
							dRow[do], dRow[do+1], dRow[do+2], dRow[do+3] = ar, ag, ab, aa
						}
					}
				}
			}
		}
	case MosaicInpaint:
		InpaintMask(dst, x0, y0, x0+pw-1, y0+ph-1, mask, pw)
		return
	case MosaicSolidFill:
		fillCol := it.Color
		if fillCol.A == 0 {
			fillCol = Color{R: 0, G: 0, B: 0, A: 255}
		}
		for y := 0; y < ph; y++ {
			mRow := mask[y*pw : (y+1)*pw]
			dRow := dst.Pix[(y0+y)*dst.Stride:]
			for x := 0; x < pw; x++ {
				if mRow[x] != 0 {
					if fillCol.A == 255 {
						do := (x0 + x) * 4
						dRow[do], dRow[do+1], dRow[do+2], dRow[do+3] = fillCol.R, fillCol.G, fillCol.B, 255
					} else {
						setPixelAlpha(dst, x0+x, y0+y, fillCol, 1.0)
					}
				}
			}
		}
	case MosaicBlur:
		radBlur := max(1, it.MosaicStrength/2)
		sc := blurScratchPool.Get().(*blurScratch)
		sc.ensure(pw, ph)
		patch := sc.patch
		for y := 0; y < ph; y++ {
			copy(patch[y*pw*4:(y+1)*pw*4], dst.Pix[(y0+y)*dst.Stride+x0*4:(y0+y)*dst.Stride+x1*4])
		}
		blurRGBAFast(patch, sc.tmp, sc.colSums, pw, ph, radBlur)
		blurRGBAFast(patch, sc.tmp, sc.colSums, pw, ph, radBlur)
		for y := 0; y < ph; y++ {
			mRow := mask[y*pw : (y+1)*pw]
			dRow := dst.Pix[(y0+y)*dst.Stride:]
			pRow := patch[y*pw*4:]
			for x := 0; x < pw; x++ {
				if mRow[x] != 0 {
					do := (x0 + x) * 4
					so := x * 4
					dRow[do], dRow[do+1], dRow[do+2], dRow[do+3] = pRow[so], pRow[so+1], pRow[so+2], pRow[so+3]
				}
			}
		}
		blurScratchPool.Put(sc)
	}
	_ = base
}

func capsuleScanlineSpan(y int, ax, ay, bx, by, dx, dy, l, invL2, rad, radSq float32, w int) (int, int, bool) {
	py := float32(y) + 0.5
	lo := float32(math.MaxFloat32)
	hi := float32(-math.MaxFloat32)
	hit := false

	if da := py - ay; da*da <= radSq {
		h := float32(math.Sqrt(float64(radSq - da*da)))
		lo = min(lo, ax-h)
		hi = max(hi, ax+h)
		hit = true
	}
	if db := py - by; db*db <= radSq {
		h := float32(math.Sqrt(float64(radSq - db*db)))
		lo = min(lo, bx-h)
		hi = max(hi, bx+h)
		hit = true
	}
	if l > 1e-6 {
		absDy := absF32(dy)
		if absDy > 1e-6 {
			xc := ax + (py-ay)*(dx/dy)
			halfW := rad * (l / absDy)
			sLo, sHi := xc-halfW, xc+halfW
			if absF32(dx) <= 1e-6 {
				t := (py - ay) / dy
				if t >= 0 && t <= 1 {
					lo = min(lo, sLo)
					hi = max(hi, sHi)
					hit = true
				}
			} else {
				p0 := ax - (py-ay)*(dy/dx)
				p1 := ax + (l*l-(py-ay)*dy)/dx
				if p0 > p1 {
					p0, p1 = p1, p0
				}
				cLo := max(sLo, p0)
				cHi := min(sHi, p1)
				if cLo <= cHi {
					lo = min(lo, cLo)
					hi = max(hi, cHi)
					hit = true
				}
			}
		} else if absF32(py-ay) <= rad {
			lo = min(lo, min(ax, bx))
			hi = max(hi, max(ax, bx))
			hit = true
		}
	}
	if !hit {
		return 0, 0, false
	}
	ix0 := max(0, int(math.Ceil(float64(lo-0.5))))
	ix1 := min(w-1, int(math.Floor(float64(hi-0.5))))
	if ix0 > ix1 {
		return 0, 0, false
	}
	pyAyDy := (py - ay) * dy
	inCap := func(x int) bool {
		px := float32(x) + 0.5
		t := clampF32(((px-ax)*dx+pyAyDy)*invL2, 0, 1)
		qx := px - (ax + t*dx)
		qy := py - (ay + t*dy)
		return qx*qx+qy*qy <= radSq
	}
	for ix0 > 0 && inCap(ix0-1) {
		ix0--
	}
	for ix0 <= ix1 && !inCap(ix0) {
		ix0++
	}
	for ix1+1 < w && inCap(ix1+1) {
		ix1++
	}
	for ix1 >= ix0 && !inCap(ix1) {
		ix1--
	}
	if ix0 > ix1 {
		return 0, 0, false
	}
	return ix0, ix1, true
}

func rasterizeCapsuleMask(mask []uint8, mw, mh, ox, oy int, pts []Pt, rad float32) {
	radSq := rad * rad
	if len(pts) == 1 {
		ax, ay := pts[0].X-float32(ox), pts[0].Y-float32(oy)
		ly0 := max(0, int(math.Floor(float64(ay-rad))))
		ly1 := min(mh-1, int(math.Ceil(float64(ay+rad))))
		for y := ly0; y <= ly1; y++ {
			dy := float32(y) + 0.5 - ay
			rem := radSq - dy*dy
			if rem < 0 {
				continue
			}
			half := float32(math.Sqrt(float64(rem)))
			ix0 := max(0, int(math.Ceil(float64(ax-half-0.5))))
			ix1 := min(mw-1, int(math.Floor(float64(ax+half-0.5))))
			row := mask[y*mw:]
			for x := ix0; x <= ix1; x++ {
				row[x] = 1
			}
		}
		return
	}
	for i := 0; i+1 < len(pts); i++ {
		ax, ay := pts[i].X-float32(ox), pts[i].Y-float32(oy)
		bx, by := pts[i+1].X-float32(ox), pts[i+1].Y-float32(oy)
		ly0 := max(0, int(math.Floor(float64(min(ay, by)-rad))))
		ly1 := min(mh-1, int(math.Ceil(float64(max(ay, by)+rad))))
		if ly0 > ly1 {
			continue
		}
		dx, dy := bx-ax, by-ay
		l2 := dx*dx + dy*dy
		l := float32(math.Sqrt(float64(l2)))
		invL2 := float32(0)
		if l2 > 1e-6 {
			invL2 = 1.0 / l2
		}
		for y := ly0; y <= ly1; y++ {
			ix0, ix1, ok := capsuleScanlineSpan(y, ax, ay, bx, by, dx, dy, l, invL2, rad, radSq, mw)
			if !ok {
				continue
			}
			row := mask[y*mw:]
			for x := ix0; x <= ix1; x++ {
				row[x] = 1
			}
		}
	}
}



func blurRGBAFast(pix, tmp []byte, colSums []uint32, w, h, r int) {
	if r <= 0 || w <= 0 || h <= 0 {
		return
	}
	div := uint32(2*r + 1)
	recip := ((uint32(1) << 24) + div/2) / div
	stride := w * 4

	blurHorizRows := func(y0, y1 int) {
		midEnd := w - r - 1
		for y := y0; y < y1; y++ {
			sRow := pix[y*stride : (y+1)*stride]
			dRow := tmp[y*stride : (y+1)*stride]
			_ = sRow[stride-1]
			_ = dRow[stride-1]
			r0 := uint32(sRow[0]) * uint32(r+1)
			g0 := uint32(sRow[1]) * uint32(r+1)
			b0 := uint32(sRow[2]) * uint32(r+1)
			a0 := uint32(sRow[3]) * uint32(r+1)
			for k := 1; k <= r; k++ {
				o := min(k, w-1) * 4
				r0 += uint32(sRow[o])
				g0 += uint32(sRow[o+1])
				b0 += uint32(sRow[o+2])
				a0 += uint32(sRow[o+3])
			}
			if r+1 < midEnd {
				for x := 0; x <= r; x++ {
					o := x * 4
					dRow[o] = byte((r0 * recip) >> 24)
					dRow[o+1] = byte((g0 * recip) >> 24)
					dRow[o+2] = byte((b0 * recip) >> 24)
					dRow[o+3] = byte((a0 * recip) >> 24)
					addO := (x + r + 1) * 4
					r0 += uint32(sRow[addO]) - uint32(sRow[0])
					g0 += uint32(sRow[addO+1]) - uint32(sRow[1])
					b0 += uint32(sRow[addO+2]) - uint32(sRow[2])
					a0 += uint32(sRow[addO+3]) - uint32(sRow[3])
				}
				for x := r + 1; x < midEnd; x++ {
					o := x * 4
					dRow[o] = byte((r0 * recip) >> 24)
					dRow[o+1] = byte((g0 * recip) >> 24)
					dRow[o+2] = byte((b0 * recip) >> 24)
					dRow[o+3] = byte((a0 * recip) >> 24)
					addO := (x + r + 1) * 4
					subO := (x - r) * 4
					r0 += uint32(sRow[addO]) - uint32(sRow[subO])
					g0 += uint32(sRow[addO+1]) - uint32(sRow[subO+1])
					b0 += uint32(sRow[addO+2]) - uint32(sRow[subO+2])
					a0 += uint32(sRow[addO+3]) - uint32(sRow[subO+3])
				}
				lastO := (w - 1) * 4
				lr, lg, lb, la := uint32(sRow[lastO]), uint32(sRow[lastO+1]), uint32(sRow[lastO+2]), uint32(sRow[lastO+3])
				for x := midEnd; x < w; x++ {
					o := x * 4
					dRow[o] = byte((r0 * recip) >> 24)
					dRow[o+1] = byte((g0 * recip) >> 24)
					dRow[o+2] = byte((b0 * recip) >> 24)
					dRow[o+3] = byte((a0 * recip) >> 24)
					subO := (x - r) * 4
					r0 += lr - uint32(sRow[subO])
					g0 += lg - uint32(sRow[subO+1])
					b0 += lb - uint32(sRow[subO+2])
					a0 += la - uint32(sRow[subO+3])
				}
			} else {
				for x := 0; x < w; x++ {
					o := x * 4
					dRow[o] = byte((r0 * recip) >> 24)
					dRow[o+1] = byte((g0 * recip) >> 24)
					dRow[o+2] = byte((b0 * recip) >> 24)
					dRow[o+3] = byte((a0 * recip) >> 24)
					addO := min(x+r+1, w-1) * 4
					subO := max(x-r, 0) * 4
					r0 += uint32(sRow[addO]) - uint32(sRow[subO])
					g0 += uint32(sRow[addO+1]) - uint32(sRow[subO+1])
					b0 += uint32(sRow[addO+2]) - uint32(sRow[subO+2])
					a0 += uint32(sRow[addO+3]) - uint32(sRow[subO+3])
				}
			}
		}
	}

	blurVertCols := func(c0, c1 int) {
		firstRow := tmp[:stride]
		for i := c0; i < c1; i++ {
			colSums[i] = uint32(firstRow[i]) * uint32(r+1)
		}
		for k := 1; k <= r; k++ {
			kRow := tmp[min(k, h-1)*stride : (min(k, h-1)+1)*stride]
			for i := c0; i < c1; i++ {
				colSums[i] += uint32(kRow[i])
			}
		}
		for y := 0; y < h; y++ {
			outRow := pix[y*stride : (y+1)*stride]
			addIdx := min(y+r+1, h-1) * stride
			subIdx := max(y-r, 0) * stride
			addRow := tmp[addIdx : addIdx+stride]
			subRow := tmp[subIdx : subIdx+stride]
			cs := colSums[c0:c1]
			or := outRow[c0:c1]
			ar := addRow[c0:c1]
			sr := subRow[c0:c1]
			for i := 0; i < len(cs); i++ {
				or[i] = byte((cs[i] * recip) >> 24)
				cs[i] += uint32(ar[i]) - uint32(sr[i])
			}
		}
	}

	workers := min(runtime.GOMAXPROCS(0), 8)
	if w*h >= 32768 && workers > 1 {
		var wg sync.WaitGroup
		wg.Add(workers)
		for p := 0; p < workers; p++ {
			y0 := (p * h) / workers
			y1 := ((p + 1) * h) / workers
			go func(y0, y1 int) {
				defer wg.Done()
				blurHorizRows(y0, y1)
			}(y0, y1)
		}
		wg.Wait()

		wg.Add(workers)
		for p := 0; p < workers; p++ {
			c0 := ((p * w) / workers) * 4
			c1 := (((p + 1) * w) / workers) * 4
			go func(c0, c1 int) {
				defer wg.Done()
				blurVertCols(c0, c1)
			}(c0, c1)
		}
		wg.Wait()
		return
	}

	blurHorizRows(0, h)
	blurVertCols(0, stride)
}

// ---------- 10. Eraser (Non-destructive Rect Mask & Brush restoring base) ----------

func applyEraser(dst, base *image.NRGBA, it *Item) {
	w, h := dst.Bounds().Dx(), dst.Bounds().Dy()
	if !it.EraserBrush {
		r := it.Rect.Normalized()
		x0, y0 := max(0, int(r.X)), max(0, int(r.Y))
		x1, y1 := min(w, int(math.Ceil(float64(r.X+r.W)))), min(h, int(math.Ceil(float64(r.Y+r.H))))
		for y := y0; y < y1; y++ {
			copy(dst.Pix[y*dst.Stride+x0*4:y*dst.Stride+x1*4], base.Pix[y*base.Stride+x0*4:y*base.Stride+x1*4])
		}
		return
	}
	if len(it.Points) == 0 {
		return
	}
	rad := max(6, it.StrokeWidth/2)
	radSq := rad * rad
	if len(it.Points) == 1 {
		ax, ay := it.Points[0].X, it.Points[0].Y
		y0 := max(0, int(math.Floor(float64(ay-rad))))
		y1 := min(h-1, int(math.Ceil(float64(ay+rad))))
		for y := y0; y <= y1; y++ {
			dy := float32(y) + 0.5 - ay
			rem := radSq - dy*dy
			if rem < 0 {
				continue
			}
			half := float32(math.Sqrt(float64(rem)))
			ix0 := max(0, int(math.Ceil(float64(ax-half-0.5))))
			ix1 := min(w-1, int(math.Floor(float64(ax+half-0.5))))
			if ix0 <= ix1 {
				copy(dst.Pix[y*dst.Stride+ix0*4:y*dst.Stride+(ix1+1)*4], base.Pix[y*base.Stride+ix0*4:y*base.Stride+(ix1+1)*4])
			}
		}
		return
	}
	for i := 0; i+1 < len(it.Points); i++ {
		ax, ay := it.Points[i].X, it.Points[i].Y
		bx, by := it.Points[i+1].X, it.Points[i+1].Y
		y0 := max(0, int(math.Floor(float64(min(ay, by)-rad))))
		y1 := min(h-1, int(math.Ceil(float64(max(ay, by)+rad))))
		if y0 > y1 {
			continue
		}
		dx, dy := bx-ax, by-ay
		l2 := dx*dx + dy*dy
		l := float32(math.Sqrt(float64(l2)))
		invL2 := float32(0)
		if l2 > 1e-6 {
			invL2 = 1.0 / l2
		}
		for y := y0; y <= y1; y++ {
			ix0, ix1, ok := capsuleScanlineSpan(y, ax, ay, bx, by, dx, dy, l, invL2, rad, radSq, w)
			if ok {
				copy(dst.Pix[y*dst.Stride+ix0*4:y*dst.Stride+(ix1+1)*4], base.Pix[y*base.Stride+ix0*4:y*base.Stride+(ix1+1)*4])
			}
		}
	}
}

// ---------- 11. Spotlight (Multi-spotlight Union Dimming + Shared Stroke) ----------

func applySpotlights(dst *image.NRGBA, spots []*Item, dimOp float32, stroke bool, strokeW float32, strokeCol Color) {
	w, h := dst.Bounds().Dx(), dst.Bounds().Dy()
	op := clampF32(dimOp, 0, 1)
	keepFactor := uint8(clampF32((1.0-op)*256.0+0.5, 0, 255))

	type preSpot struct {
		r       RectF
		x0, y0  int
		x1, y1  int
		inX0    int
		inX1    int
		inY0    int
		inY1    int
		isEllip bool
		cx, cy  float32
		rx, ry  float32
		invRx   float32
		invRy   float32
		minR    float32
		hx, hy  float32
		cornerR float32
		feather float32
		invFeat float32
	}
	ps := make([]preSpot, 0, len(spots))
	minSpotY, maxSpotY := h, -1
	for _, sp := range spots {
		r := sp.Rect.Normalized()
		if r.W < 2 || r.H < 2 {
			continue
		}
		rx, ry := max(1, r.W*0.5), max(1, r.H*0.5)
		feather := clampF32(min(r.W, r.H)*0.11, 8, 20)
		cr := sp.CornerRad
		if sp.GeoShape != ShapeEllipse && cr <= 0 {
			cr = min(14, min(rx, ry))
		}
		cr = min(cr, min(rx, ry))
		sx0 := max(0, int(math.Floor(float64(r.X-feather-2))))
		sy0 := max(0, int(math.Floor(float64(r.Y-feather-2))))
		sx1 := min(w, int(math.Ceil(float64(r.X+r.W+feather+2))))
		sy1 := min(h, int(math.Ceil(float64(r.Y+r.H+feather+2))))
		if sy0 < minSpotY {
			minSpotY = sy0
		}
		if sy1 > maxSpotY {
			maxSpotY = sy1
		}
		var inX0, inX1, inY0, inY1 int
		if sp.GeoShape != ShapeEllipse {
			inX0 = max(0, int(math.Ceil(float64(r.X+cr))))
			inX1 = min(w, int(math.Floor(float64(r.X+r.W-cr))))
			inY0 = max(0, int(math.Ceil(float64(r.Y))))
			inY1 = min(h, int(math.Floor(float64(r.Y+r.H))))
		}
		ps = append(ps, preSpot{
			r:       r,
			x0:      sx0,
			y0:      sy0,
			x1:      sx1,
			y1:      sy1,
			inX0:    inX0,
			inX1:    inX1,
			inY0:    inY0,
			inY1:    inY1,
			isEllip: sp.GeoShape == ShapeEllipse,
			cx:      r.X + rx,
			cy:      r.Y + ry,
			rx:      rx,
			ry:      ry,
			invRx:   1.0 / rx,
			invRy:   1.0 / ry,
			minR:    min(rx, ry),
			hx:      max(0, rx-cr),
			hy:      max(0, ry-cr),
			cornerR: cr,
			feather: feather,
			invFeat: 1.0 / feather,
		})
	}

	dimSpan := func(row []byte, xa, xb int) {
		if xa >= xb {
			return
		}
		span := row[xa*4 : xb*4]
		if simd.AllOpaque(span) {
			simd.DarkenBGRA(span, span, keepFactor)
			return
		}
		for x := xa; x < xb; x++ {
			o := x * 4
			if row[o+3] == 255 {
				row[o] = byte((uint32(row[o]) * uint32(keepFactor)) >> 8)
				row[o+1] = byte((uint32(row[o+1]) * uint32(keepFactor)) >> 8)
				row[o+2] = byte((uint32(row[o+2]) * uint32(keepFactor)) >> 8)
			} else {
				da := float32(row[o+3]) / 255.0
				outA := op + da*(1-op)
				if outA > 1e-6 {
					scale := da * (1 - op) / outA
					row[o] = byte(clampF32(float32(row[o])*scale, 0, 255))
					row[o+1] = byte(clampF32(float32(row[o+1])*scale, 0, 255))
					row[o+2] = byte(clampF32(float32(row[o+2])*scale, 0, 255))
					row[o+3] = byte(clampF32(outA*255, 0, 255))
				}
			}
		}
	}

	dimPixelPartial := func(row []byte, x int, localDim float32) {
		o := x * 4
		if row[o+3] == 255 {
			kf := uint32(clampF32((1.0-localDim)*256.0+0.5, 0, 256))
			row[o] = byte((uint32(row[o]) * kf) >> 8)
			row[o+1] = byte((uint32(row[o+1]) * kf) >> 8)
			row[o+2] = byte((uint32(row[o+2]) * kf) >> 8)
		} else {
			da := float32(row[o+3]) / 255.0
			outA := localDim + da*(1-localDim)
			if outA > 1e-6 {
				scale := da * (1 - localDim) / outA
				row[o] = byte(clampF32(float32(row[o])*scale, 0, 255))
				row[o+1] = byte(clampF32(float32(row[o+1])*scale, 0, 255))
				row[o+2] = byte(clampF32(float32(row[o+2])*scale, 0, 255))
				row[o+3] = byte(clampF32(outA*255, 0, 255))
			}
		}
	}

	for y := 0; y < h; y++ {
		row := dst.Pix[y*dst.Stride : y*dst.Stride+w*4]
		if y < minSpotY || y >= maxSpotY || len(ps) == 0 {
			dimSpan(row, 0, w)
			continue
		}
		rowMinX, rowMaxX := w, 0
		for i := range ps {
			if y >= ps[i].y0 && y < ps[i].y1 {
				if ps[i].x0 < rowMinX {
					rowMinX = ps[i].x0
				}
				if ps[i].x1 > rowMaxX {
					rowMaxX = ps[i].x1
				}
			}
		}
		if rowMinX >= rowMaxX {
			dimSpan(row, 0, w)
			continue
		}
		if rowMinX > 0 {
			dimSpan(row, 0, rowMinX)
		}
		py := float32(y) + 0.5
		spanStart := rowMinX
		for x := rowMinX; x < rowMaxX; x++ {
			skipTo := -1
			for i := range ps {
				sp := &ps[i]
				if !sp.isEllip && y >= sp.inY0 && y < sp.inY1 && x >= sp.inX0 && x < sp.inX1 {
					if sp.inX1 > skipTo {
						skipTo = sp.inX1
					}
				}
			}
			if skipTo > x {
				if spanStart < x {
					dimSpan(row, spanStart, x)
				}
				spanStart = skipTo
				x = skipTo - 1
				continue
			}

			px := float32(x) + 0.5
			maxLit := float32(0)
			for i := range ps {
				sp := &ps[i]
				if x < sp.x0 || x >= sp.x1 || y < sp.y0 || y >= sp.y1 {
					continue
				}
				var sdf float32
				if sp.isEllip {
					nx := (px - sp.cx) * sp.invRx
					ny := (py - sp.cy) * sp.invRy
					d2 := nx*nx + ny*ny
					if d2 <= 1.0 {
						maxLit = 1.0
						break
					}
					sdf = (float32(math.Sqrt(float64(d2))) - 1.0) * sp.minR
				} else {
					dx := max(float32(0), absF32(px-sp.cx)-sp.hx)
					dy := max(float32(0), absF32(py-sp.cy)-sp.hy)
					if dx == 0 && dy == 0 {
						maxLit = 1.0
						break
					}
					if dx == 0 {
						sdf = dy - sp.cornerR
					} else if dy == 0 {
						sdf = dx - sp.cornerR
					} else {
						sdf = float32(math.Sqrt(float64(dx*dx+dy*dy))) - sp.cornerR
					}
				}
				if sdf <= 0 {
					maxLit = 1.0
					break
				}
				if sdf < sp.feather {
					t := 1.0 - sdf*sp.invFeat
					lit := t * t * (3.0 - 2.0*t)
					if lit > maxLit {
						maxLit = lit
					}
				}
			}
			if maxLit <= 0 {
				continue
			}
			if spanStart < x {
				dimSpan(row, spanStart, x)
			}
			if maxLit < 0.999 {
				dimPixelPartial(row, x, op*(1.0-maxLit))
			}
			spanStart = x + 1
		}
		if spanStart < w {
			dimSpan(row, spanStart, w)
		}
	}
	if stroke {
		for _, sp := range spots {
			outline := *sp
			outline.Filled = false
			outline.StrokeWidth = max(1, strokeW)
			outline.Color = strokeCol
			outline.Opacity = 1
			outline.Dash = DashSolid
			drawGeometry(dst, &outline)
		}
	}
}

// ---------- 12. Magnifier (1.0-8.0x, 4 connectors, EraseMarks, AA, Shadow) ----------

func drawMagnifier(dst, base *image.NRGBA, it *Item) {
	sr := it.Rect.Normalized()
	if sr.W < 2 || sr.H < 2 {
		return
	}
	zoom := clampF32(it.MagZoom, 1.0, 8.0)
	lw, lh := sr.W*zoom, sr.H*zoom
	lc := it.LensCenter
	if lc.X == 0 && lc.Y == 0 {
		lc = Pt{X: sr.X + sr.W/2, Y: sr.Y + sr.H/2}
	}
	lensRect := RectF{X: lc.X - lw/2, Y: lc.Y - lh/2, W: lw, H: lh}
	sc := Pt{X: sr.X + sr.W/2, Y: sr.Y + sr.H/2}
	sw := max(1.5, it.StrokeWidth)
	op := itemOpacity(it)

	// Snapshot ONLY the sampled sub-rectangle sr (+2px bilinear border) when !MagEraseMarks
	// instead of cloning the entire 33 MB canvas!
	sampleSrc := base
	srSample := sr
	if !it.MagEraseMarks {
		dw, dh := dst.Bounds().Dx(), dst.Bounds().Dy()
		sx0 := max(0, int(math.Floor(float64(sr.X)))-2)
		sy0 := max(0, int(math.Floor(float64(sr.Y)))-2)
		sx1 := min(dw, int(math.Ceil(float64(sr.X+sr.W)))+2)
		sy1 := min(dh, int(math.Ceil(float64(sr.Y+sr.H)))+2)
		if sx1 > sx0 && sy1 > sy0 {
			pw, ph := sx1-sx0, sy1-sy0
			snap := image.NewNRGBA(image.Rect(0, 0, pw, ph))
			for y := 0; y < ph; y++ {
				copy(snap.Pix[y*snap.Stride:y*snap.Stride+pw*4], dst.Pix[(sy0+y)*dst.Stride+sx0*4:(sy0+y)*dst.Stride+sx1*4])
			}
			sampleSrc = snap
			srSample = RectF{X: sr.X - float32(sx0), Y: sr.Y - float32(sy0), W: sr.W, H: sr.H}
		}
	}

	if it.MagConnector != ConnectorHidden && math.Hypot(float64(lc.X-sc.X), float64(lc.Y-sc.Y)) > 4 {
		drawThickSegment(dst, sc.X, sc.Y, lc.X, lc.Y, sw, it.Color, op, true, false)
		switch it.MagConnector {
		case ConnectorDotLine:
			drawThickSegment(dst, sc.X, sc.Y, sc.X, sc.Y, sw*3, it.Color, op, true, false)
		case ConnectorShape:
			drawGeometry(dst, &Item{
				Tool: ToolGeometry, GeoShape: it.MagShape, Rect: sr,
				CornerRad: it.CornerRad, Color: it.Color, Opacity: op, StrokeWidth: sw,
			})
		}
	}

	dw, dh := dst.Bounds().Dx(), dst.Bounds().Dy()
	swImg, shImg := sampleSrc.Bounds().Dx(), sampleSrc.Bounds().Dy()
	x0, y0 := max(0, int(math.Floor(float64(lensRect.X)))), max(0, int(math.Floor(float64(lensRect.Y))))
	x1, y1 := min(dw-1, int(math.Ceil(float64(lensRect.X+lensRect.W)))), min(dh-1, int(math.Ceil(float64(lensRect.Y+lensRect.H))))
	invZoom := 1.0 / zoom
	halfLW, halfLH := lw*0.5, lh*0.5
	for y := y0; y <= y1; y++ {
		py := float32(y) + 0.5
		rx0, rx1 := x0, x1
		if it.MagShape == ShapeEllipse {
			ny := (py - lc.Y) / halfLH
			rem := 1.0 - ny*ny
			if rem < 0 {
				continue
			}
			hx := halfLW * float32(math.Sqrt(float64(rem)))
			rx0 = max(x0, int(math.Ceil(float64(lc.X-hx-0.5))))
			rx1 = min(x1, int(math.Floor(float64(lc.X+hx-0.5))))
			if rx0 > rx1 {
				continue
			}
		}
		sy := srSample.Y + (py-lensRect.Y)*invZoom
		dRow := dst.Pix[y*dst.Stride:]
		if !it.MagAntiAlias {
			iy := clampI(int(math.Floor(float64(sy))), 0, shImg-1)
			sRow := sampleSrc.Pix[iy*sampleSrc.Stride:]
			for x := rx0; x <= rx1; x++ {
				px := float32(x) + 0.5
				if it.MagShape != ShapeEllipse && !inRoundedRect(px, py, lensRect, it.CornerRad*zoom, 0) {
					continue
				}
				sx := srSample.X + (px-lensRect.X)*invZoom
				ix := clampI(int(math.Floor(float64(sx))), 0, swImg-1)
				so := ix * 4
				if sRow[so+3] == 255 {
					do := x * 4
					dRow[do], dRow[do+1], dRow[do+2], dRow[do+3] = sRow[so], sRow[so+1], sRow[so+2], 255
				} else {
					setPixelAlpha(dst, x, y, Color{R: sRow[so], G: sRow[so+1], B: sRow[so+2], A: sRow[so+3]}, 1.0)
				}
			}
			continue
		}
		for x := rx0; x <= rx1; x++ {
			px := float32(x) + 0.5
			if it.MagShape != ShapeEllipse && !inRoundedRect(px, py, lensRect, it.CornerRad*zoom, 0) {
				continue
			}
			sx := srSample.X + (px-lensRect.X)*invZoom
			c := sampleBilinear(sampleSrc, sx, sy, swImg, shImg)
			if c.A == 255 {
				do := x * 4
				dRow[do], dRow[do+1], dRow[do+2], dRow[do+3] = c.R, c.G, c.B, 255
			} else {
				setPixelAlpha(dst, x, y, c, 1.0)
			}
		}
	}

	drawGeometry(dst, &Item{
		Tool: ToolGeometry, GeoShape: it.MagShape, Rect: lensRect,
		CornerRad: it.CornerRad * zoom, Color: it.Color, Opacity: op, StrokeWidth: sw,
	})
}

func sampleBilinear(img *image.NRGBA, sx, sy float32, w, h int) Color {
	x0 := clampI(int(math.Floor(float64(sx-0.5))), 0, w-1)
	y0 := clampI(int(math.Floor(float64(sy-0.5))), 0, h-1)
	x1 := clampI(x0+1, 0, w-1)
	y1 := clampI(y0+1, 0, h-1)
	fx := clampF32(sx-0.5-float32(x0), 0, 1)
	fy := clampF32(sy-0.5-float32(y0), 0, 1)
	o00 := y0*img.Stride + x0*4
	o10 := y0*img.Stride + x1*4
	o01 := y1*img.Stride + x0*4
	o11 := y1*img.Stride + x1*4
	lerp := func(c int) byte {
		top := float32(img.Pix[o00+c])*(1-fx) + float32(img.Pix[o10+c])*fx
		bot := float32(img.Pix[o01+c])*(1-fx) + float32(img.Pix[o11+c])*fx
		return byte(clampF32(top*(1-fy)+bot*fy, 0, 255))
	}
	return Color{R: lerp(0), G: lerp(1), B: lerp(2), A: lerp(3)}
}

// ---------- Helpers ----------

func inRoundedRect(px, py float32, r RectF, cr, rotDeg float32) bool {
	cx, cy := r.X+r.W/2, r.Y+r.H/2
	lx, ly := px-cx, py-cy
	if rotDeg != 0 {
		rad := float64(-rotDeg) * math.Pi / 180
		c, s := float32(math.Cos(rad)), float32(math.Sin(rad))
		lx, ly = lx*c-ly*s, lx*s+ly*c
	}
	hw, hh := r.W/2, r.H/2
	return sdRoundedBox(lx, ly, hw, hh, clampF32(cr, 0, min(hw, hh))) <= 0
}



func itemOpacity(it *Item) float32 {
	if it.Opacity <= 0 {
		return 1.0
	}
	return clampF32(it.Opacity, 0, 1)
}

func hexRGB(c color.NRGBA) string {
	return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
}

func clampF32(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func absF32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

func clampI(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// ContrastOutlineColor picks a crisp light or dark contrasting outline color for c
// so arrows remain legible across both bright and dark screenshots.
func ContrastOutlineColor(c Color) Color {
	luma := 0.2126*float64(c.R) + 0.7152*float64(c.G) + 0.0722*float64(c.B)
	if luma >= 150 {
		return Color{R: 18, G: 20, B: 26, A: 240}
	}
	return Color{R: 255, G: 255, B: 255, A: 245}
}
