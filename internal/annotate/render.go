package annotate

import (
	"fmt"
	"html"
	"image"
	"image/color"
	"math"
	"strings"
	"time"

	"SnipGlyph/internal/native"
	"SnipGlyph/internal/save"
)

// RenderOptions controls annotation compositing onto a base image.
type RenderOptions struct {
	IncludeWatermark bool // Set false when entering OCR/Translation/Table/Formula 
	Now              time.Time
}

// Composite renders all annotations in doc onto a copy of base, returning the composited NRGBA image.
func Composite(base *image.NRGBA, doc *Document, opts RenderOptions) *image.NRGBA {
	if base == nil {
		return nil
	}
	b := base.Bounds()
	w, h := b.Dx(), b.Dy()
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		copy(out.Pix[y*out.Stride:y*out.Stride+w*4], base.Pix[y*base.Stride:y*base.Stride+w*4])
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
	r := width / 2
	minX := max(0, int(math.Floor(float64(min(ax, bx)-r-2))))
	maxX := min(img.Bounds().Dx()-1, int(math.Ceil(float64(max(ax, bx)+r+2))))
	minY := max(0, int(math.Floor(float64(min(ay, by)-r-2))))
	maxY := min(img.Bounds().Dy()-1, int(math.Ceil(float64(max(ay, by)+r+2))))

	dx, dy := bx-ax, by-ay
	l2 := dx*dx + dy*dy
	l := float32(math.Sqrt(float64(l2)))
	for y := minY; y <= maxY; y++ {
		py := float32(y) + 0.5
		for x := minX; x <= maxX; x++ {
			px := float32(x) + 0.5
			var dist float32
			if l < 1e-4 {
				dist = float32(math.Hypot(float64(px-ax), float64(py-ay)))
			} else {
				t := ((px-ax)*dx + (py-ay)*dy) / l2
				if !roundCap && (t < 0 || t > 1) {
					continue
				}
				t = clampF32(t, 0, 1)
				dist = float32(math.Hypot(float64(px-(ax+t*dx)), float64(py-(ay+t*dy))))
			}
			cov := clampF32(r+0.5-dist, 0, 1)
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
	if len(pts) < 3 {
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
	x0 := max(0, int(math.Floor(float64(minX))))
	y0 := max(0, int(math.Floor(float64(minY))))
	x1 := min(img.Bounds().Dx()-1, int(math.Ceil(float64(maxX))))
	y1 := min(img.Bounds().Dy()-1, int(math.Ceil(float64(maxY))))
	for y := y0; y <= y1; y++ {
		py := float32(y) + 0.5
		for x := x0; x <= x1; x++ {
			px := float32(x) + 0.5
			if ptInPolyF32(px, py, pts) {
				setPixelAlpha(img, x, y, c, op)
			}
		}
	}
}

func ptInPolyF32(x, y float32, pts []Pt) bool {
	inside := false
	j := len(pts) - 1
	for i := 0; i < len(pts); i++ {
		xi, yi := pts[i].X, pts[i].Y
		xj, yj := pts[j].X, pts[j].Y
		if ((yi > y) != (yj > y)) && (x < (xj-xi)*(y-yi)/(yj-yi+1e-7)+xi) {
			inside = !inside
		}
		j = i
	}
	return inside
}

// ---------- 1. Geometry (Rect / RoundedRect / Ellipse / Sector / Annular Sector / Ring) ----------

func drawGeometry(img *image.NRGBA, it *Item) {
	r := it.Rect.Normalized()
	if r.W < 1 || r.H < 1 {
		return
	}
	op := itemOpacity(it)
	sw := max(1, it.StrokeWidth)
	cx, cy := r.X+r.W/2, r.Y+r.H/2
	rad := float64(it.RotationDeg) * math.Pi / 180.0
	cosA, sinA := float32(math.Cos(-rad)), float32(math.Sin(-rad))

	// Conservative rotated bounding box.
	diag := float32(math.Hypot(float64(r.W), float64(r.H)))/2 + sw + 2
	x0 := max(0, int(math.Floor(float64(cx-diag))))
	y0 := max(0, int(math.Floor(float64(cy-diag))))
	x1 := min(img.Bounds().Dx()-1, int(math.Ceil(float64(cx+diag))))
	y1 := min(img.Bounds().Dy()-1, int(math.Ceil(float64(cy+diag))))

	if it.GeoShape == ShapeRect {
		hw, hh := r.W/2, r.H/2
		cr := clampF32(it.CornerRad, 0, min(hw, hh))
		if !it.Filled && it.Dash != DashSolid {
			// Trace rounded-rect outline as dashed polyline.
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

	// Ellipse / Sector / Annular Sector / Ring
	rx, ry := r.W/2, r.H/2
	sweep := it.SweepAngle
	if sweep <= 0 || sweep >= 360 {
		sweep = 360
	}
	inner := clampF32(it.InnerRatio, 0, 0.95)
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
			// Approximate pixel distance from outer & inner ellipse boundaries.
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

	// Tapered filled/contour arrow shapes
	if it.ArrowShape == ArrowFilled || it.ArrowShape == ArrowContour {
		drawTaperedArrow(img, it.Start, it.End, sw, it.ArrowShape == ArrowFilled, it.Dash, it.Color, op)
	} else {
		drawDashedPolyline(img, shaft, sw, it.Dash, it.Color, op, true)
		// Compute end tangent and start tangent.
		endPrev := shaft[len(shaft)-2]
		startNext := shaft[1]
		headLen := max(10, sw*3.6)
		switch it.ArrowShape {
		case ArrowStraight:
			drawArrowHead(img, endPrev, it.End, headLen, true, true, it.Color, op, sw)
		case ArrowStraightBoth:
			drawArrowHead(img, endPrev, it.End, headLen, true, true, it.Color, op, sw)
			drawArrowHead(img, startNext, it.Start, headLen, true, true, it.Color, op, sw)
		case ArrowLine:
			drawArrowHead(img, endPrev, it.End, headLen, false, false, it.Color, op, sw)
		case ArrowLineBoth:
			drawArrowHead(img, endPrev, it.End, headLen, false, false, it.Color, op, sw)
			drawArrowHead(img, startNext, it.Start, headLen, false, false, it.Color, op, sw)
		case ArrowSolid:
			drawArrowHead(img, endPrev, it.End, headLen, true, false, it.Color, op, sw)
		case ArrowSolidBoth:
			drawArrowHead(img, endPrev, it.End, headLen, true, false, it.Color, op, sw)
			drawArrowHead(img, startNext, it.Start, headLen, true, false, it.Color, op, sw)
		case ArrowDimLine:
			drawPerpTick(img, it.Start, startNext, headLen*0.7, sw, it.Color, op)
			drawPerpTick(img, it.End, endPrev, headLen*0.7, sw, it.Color, op)
		case ArrowDimArrow:
			drawPerpTick(img, it.Start, startNext, headLen*0.7, sw, it.Color, op)
			drawPerpTick(img, it.End, endPrev, headLen*0.7, sw, it.Color, op)
			drawArrowHead(img, endPrev, it.End, headLen*0.8, true, false, it.Color, op, sw)
			drawArrowHead(img, startNext, it.Start, headLen*0.8, true, false, it.Color, op, sw)
		}
	}

	// Arrow midpoint comment text (double-click arrow).
	if strings.TrimSpace(it.Comment) != "" {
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
		renderSVGTextBox(img, it.Comment, mid.X, mid.Y-fs, fs, "Microsoft YaHei UI", false, false, col, false, 0, Color{}, it.CommentHasBg, it.CommentBg, 0.85, 4, 4, angDeg, op)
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
	pts := it.Points
	if it.SmoothStroke && len(pts) >= 4 {
		pts = catmullRomSpline(pts, 4)
	}
	drawDashedPolyline(img, pts, max(1, it.StrokeWidth), it.Dash, it.Color, itemOpacity(it), true)
}

func drawHighlighter(img *image.NRGBA, it *Item) {
	op := itemOpacity(it)
	if op >= 0.99 && it.Blend == BlendAlpha {
		op = 0.45
	}
	mult := it.Blend == BlendMultiply
	if it.HighlighterMode == HighlighterRect {
		r := it.Rect.Normalized()
		x0, y0 := max(0, int(r.X)), max(0, int(r.Y))
		x1, y1 := min(img.Bounds().Dx()-1, int(r.X+r.W)), min(img.Bounds().Dy()-1, int(r.Y+r.H))
		for y := y0; y <= y1; y++ {
			for x := x0; x <= x1; x++ {
				if mult {
					setPixelMultiply(img, x, y, it.Color, op)
				} else {
					setPixelAlpha(img, x, y, it.Color, op)
				}
			}
		}
		return
	}
	drawThickSegment(img, it.Start.X, it.Start.Y, it.End.X, it.End.Y, max(8, it.StrokeWidth), it.Color, op, true, mult)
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
		sz = 28
	}
	if it.HasArrow {
		drawArrow(img, &Item{
			Tool:        ToolArrow,
			Start:       it.Start,
			End:         it.ArrowTip,
			Color:       it.Color,
			Opacity:     op,
			StrokeWidth: max(2, sz*0.12),
			ArrowShape:  ArrowSolid,
		})
	}

	label := FormatSerialLabel(it.SerialFormat, it.SerialNumber)
	fg := it.SerialFgColor
	if fg.A == 0 {
		if it.SerialStyle == SerialHollowCircle || it.SerialStyle == SerialTextOnly {
			fg = it.Color
		} else {
			fg = Color{R: 255, G: 255, B: 255, A: 255}
		}
	}
	r := sz / 2
	svgW := int(math.Ceil(float64(sz + 8)))
	svgH := svgW
	cx, cy := float32(svgW)/2, float32(svgH)/2
	colHex := hexRGB(it.Color)
	fgHex := hexRGB(fg)
	var shapeSVG string
	switch it.SerialStyle {
	case SerialSolidCircle:
		shapeSVG = fmt.Sprintf(`<circle cx="%.1f" cy="%.1f" r="%.1f" fill="%s"/>`, cx, cy, r, colHex)
	case SerialOutlinedCircle:
		shapeSVG = fmt.Sprintf(`<circle cx="%.1f" cy="%.1f" r="%.1f" fill="%s" stroke="%s" stroke-width="2"/>`, cx, cy, r-1, colHex, fgHex)
	case SerialHollowCircle:
		shapeSVG = fmt.Sprintf(`<circle cx="%.1f" cy="%.1f" r="%.1f" fill="none" stroke="%s" stroke-width="2.5"/>`, cx, cy, r-1.5, colHex)
	case SerialRoundedSquare:
		shapeSVG = fmt.Sprintf(`<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="%.1f" fill="%s"/>`, cx-r, cy-r, sz, sz, sz*0.22, colHex)
	}
	fs := sz * 0.54
	if len([]rune(label)) >= 2 {
		fs *= 0.8
	}
	svg := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" opacity="%.3f">%s<text x="%.1f" y="%.1f" text-anchor="middle" dominant-baseline="central" font-family="Microsoft YaHei UI, Segoe UI, sans-serif" font-weight="700" font-size="%.1f" fill="%s">%s</text></svg>`,
		svgW, svgH, op, shapeSVG, cx, cy+0.5, fs, fgHex, html.EscapeString(label))
	compositeSVGAt(img, []byte(svg), int(math.Round(float64(it.Start.X-cx))), int(math.Round(float64(it.Start.Y-cy))))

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
	text := save.ExpandTemplate(wm.Text, save.Meta{Now: now}, false)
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
	if strings.TrimSpace(text) == "" {
		return
	}
	lines := strings.Split(text, "\n")
	maxRunes := 1
	for _, ln := range lines {
		if n := len([]rune(ln)); n > maxRunes {
			maxRunes = n
		}
	}
	pad := bgPad
	if !hasBg {
		pad = 4
	}
	boxW := float32(maxRunes)*fontSize*0.85 + pad*2 + 12
	boxH := float32(len(lines))*fontSize*1.35 + pad*2 + 4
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
			bop = 0.8
		}
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%.1f" height="%.1f" rx="%.1f" fill="%s" fill-opacity="%.3f"/>`,
			margin, margin, boxW, boxH, bgRad, hexRGB(bgCol), bop)
	}
	for i, ln := range lines {
		ty := float32(margin) + pad + fontSize*1.05 + float32(i)*fontSize*1.32
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" font-family="%s, Segoe UI, sans-serif" font-weight="%s" font-style="%s" font-size="%.1f" fill="%s"%s>%s</text>`,
			float32(margin)+pad+2, ty, html.EscapeString(fontName), weight, style, fontSize, hexRGB(fg), strokeAttr, html.EscapeString(ln))
	}
	b.WriteString(`</g></svg>`)
	compositeSVGAt(img, []byte(b.String()), int(math.Round(float64(x)))-margin, int(math.Round(float64(y)))-margin)
}

func compositeSVGAt(dst *image.NRGBA, svgBytes []byte, ox, oy int) {
	if !native.Available() {
		return
	}
	ras, err := native.SVGToBGRA(svgBytes, 0, 0, 1.0)
	if err != nil || ras.Width <= 0 || ras.Height <= 0 {
		return
	}
	dw, dh := dst.Bounds().Dx(), dst.Bounds().Dy()
	for y := 0; y < ras.Height; y++ {
		dy := oy + y
		if dy < 0 || dy >= dh {
			continue
		}
		for x := 0; x < ras.Width; x++ {
			dx := ox + x
			if dx < 0 || dx >= dw {
				continue
			}
			so := (y*ras.Width + x) * 4
			sa := ras.Pix[so+3]
			if sa == 0 {
				continue
			}
			// ras.Pix is premultiplied BGRA; unpremultiply for straight NRGBA dst.
			var r, g, b byte
			if sa == 255 {
				b, g, r = ras.Pix[so], ras.Pix[so+1], ras.Pix[so+2]
			} else {
				f := 255.0 / float64(sa)
				b = byte(min(255, int(math.Round(float64(ras.Pix[so])*f))))
				g = byte(min(255, int(math.Round(float64(ras.Pix[so+1])*f))))
				r = byte(min(255, int(math.Round(float64(ras.Pix[so+2])*f))))
			}
			setPixelAlpha(dst, dx, dy, Color{R: r, G: g, B: b, A: sa}, 1.0)
		}
	}
}

// ---------- 8. Mosaic & 9. Auto-Mosaic (Pixelate / Gaussian Blur / Solid Fill) ----------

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

	switch mode {
	case MosaicSolidFill:
		if fillCol.A == 0 {
			fillCol = Color{R: 0, G: 0, B: 0, A: 255}
		}
		for y := y0; y < y1; y++ {
			for x := x0; x < x1; x++ {
				if inRoundedRect(float32(x)+0.5, float32(y)+0.5, r, cornerRad, rotDeg) {
					setPixelAlpha(dst, x, y, fillCol, 1.0)
				}
			}
		}
	case MosaicPixelate:
		blk := max(2, strength)
		for by := y0; by < y1; by += blk {
			for bx := x0; bx < x1; bx += blk {
				var sr, sg, sb, sa, cnt int
				for y := by; y < min(y1, by+blk); y++ {
					for x := bx; x < min(x1, bx+blk); x++ {
						off := y*dst.Stride + x*4
						sr += int(dst.Pix[off])
						sg += int(dst.Pix[off+1])
						sb += int(dst.Pix[off+2])
						sa += int(dst.Pix[off+3])
						cnt++
					}
				}
				if cnt == 0 {
					continue
				}
				avg := Color{R: byte(sr / cnt), G: byte(sg / cnt), B: byte(sb / cnt), A: byte(sa / cnt)}
				for y := by; y < min(y1, by+blk); y++ {
					for x := bx; x < min(x1, bx+blk); x++ {
						if inRoundedRect(float32(x)+0.5, float32(y)+0.5, r, cornerRad, rotDeg) {
							off := y*dst.Stride + x*4
							dst.Pix[off] = avg.R
							dst.Pix[off+1] = avg.G
							dst.Pix[off+2] = avg.B
							dst.Pix[off+3] = avg.A
						}
					}
				}
			}
		}
	case MosaicBlur:
		rad := max(1, strength/2)
		patch := make([]byte, rw*rh*4)
		for y := 0; y < rh; y++ {
			copy(patch[y*rw*4:(y+1)*rw*4], dst.Pix[(y0+y)*dst.Stride+x0*4:(y0+y)*dst.Stride+x1*4])
		}
		blurRGBA(patch, rw, rh, rad)
		blurRGBA(patch, rw, rh, rad)
		for y := 0; y < rh; y++ {
			for x := 0; x < rw; x++ {
				if inRoundedRect(float32(x0+x)+0.5, float32(y0+y)+0.5, r, cornerRad, rotDeg) {
					so := (y*rw + x) * 4
					do := (y0+y)*dst.Stride + (x0+x)*4
					copy(dst.Pix[do:do+4], patch[so:so+4])
				}
			}
		}
	}
	_ = base
}

func applyMosaicBrush(dst, base *image.NRGBA, it *Item) {
	if len(it.Points) == 0 {
		return
	}
	// Compute bounding box of brush stroke, apply effect into temp copy, then transfer along stroke mask.
	rad := max(6, it.StrokeWidth/2)
	minX, minY := float32(math.MaxFloat32), float32(math.MaxFloat32)
	maxX, maxY := float32(-math.MaxFloat32), float32(-math.MaxFloat32)
	for _, p := range it.Points {
		minX = min(minX, p.X-rad)
		minY = min(minY, p.Y-rad)
		maxX = max(maxX, p.X+rad)
		maxY = max(maxY, p.Y+rad)
	}
	box := RectF{X: minX, Y: minY, W: maxX - minX, H: maxY - minY}.Normalized()
	tmp := image.NewNRGBA(dst.Bounds())
	copy(tmp.Pix, dst.Pix)
	applyMosaicRect(tmp, base, box, 0, 0, it.MosaicMode, it.MosaicStrength, it.Color)

	x0 := max(0, int(box.X))
	y0 := max(0, int(box.Y))
	x1 := min(dst.Bounds().Dx()-1, int(box.X+box.W))
	y1 := min(dst.Bounds().Dy()-1, int(box.Y+box.H))
	for y := y0; y <= y1; y++ {
		py := float32(y) + 0.5
		for x := x0; x <= x1; x++ {
			px := float32(x) + 0.5
			if hitStroke(px, py, it.Points, rad) {
				off := y*dst.Stride + x*4
				copy(dst.Pix[off:off+4], tmp.Pix[off:off+4])
			}
		}
	}
}

func blurRGBA(pix []byte, w, h, r int) {
	if r <= 0 || w <= 0 || h <= 0 {
		return
	}
	tmp := make([]byte, len(pix))
	div := 2*r + 1
	for y := 0; y < h; y++ {
		var sum [4]int
		for k := -r; k <= r; k++ {
			o := (y*w + clampI(k, 0, w-1)) * 4
			for c := 0; c < 4; c++ {
				sum[c] += int(pix[o+c])
			}
		}
		for x := 0; x < w; x++ {
			o := (y*w + x) * 4
			for c := 0; c < 4; c++ {
				tmp[o+c] = byte(sum[c] / div)
			}
			addO := (y*w + clampI(x+r+1, 0, w-1)) * 4
			subO := (y*w + clampI(x-r, 0, w-1)) * 4
			for c := 0; c < 4; c++ {
				sum[c] += int(pix[addO+c]) - int(pix[subO+c])
			}
		}
	}
	for x := 0; x < w; x++ {
		var sum [4]int
		for k := -r; k <= r; k++ {
			o := (clampI(k, 0, h-1)*w + x) * 4
			for c := 0; c < 4; c++ {
				sum[c] += int(tmp[o+c])
			}
		}
		for y := 0; y < h; y++ {
			o := (y*w + x) * 4
			for c := 0; c < 4; c++ {
				pix[o+c] = byte(sum[c] / div)
			}
			addO := (clampI(y+r+1, 0, h-1)*w + x) * 4
			subO := (clampI(y-r, 0, h-1)*w + x) * 4
			for c := 0; c < 4; c++ {
				sum[c] += int(tmp[addO+c]) - int(tmp[subO+c])
			}
		}
	}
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
	rad := max(6, it.StrokeWidth/2)
	for y := 0; y < h; y++ {
		py := float32(y) + 0.5
		for x := 0; x < w; x++ {
			if hitStroke(float32(x)+0.5, py, it.Points, rad) {
				do := y*dst.Stride + x*4
				bo := y*base.Stride + x*4
				copy(dst.Pix[do:do+4], base.Pix[bo:bo+4])
			}
		}
	}
}

// ---------- 11. Spotlight (Multi-spotlight Union Dimming + Shared Stroke) ----------

func applySpotlights(dst *image.NRGBA, spots []*Item, dimOp float32, stroke bool, strokeW float32, strokeCol Color) {
	w, h := dst.Bounds().Dx(), dst.Bounds().Dy()
	op := clampF32(dimOp, 0, 1)
	black := Color{R: 0, G: 0, B: 0, A: 255}
	for y := 0; y < h; y++ {
		py := float32(y) + 0.5
		for x := 0; x < w; x++ {
			px := float32(x) + 0.5
			bright := false
			for _, sp := range spots {
				r := sp.Rect.Normalized()
				if sp.GeoShape == ShapeEllipse {
					rx, ry := max(1, r.W/2), max(1, r.H/2)
					nx := (px - (r.X + rx)) / rx
					ny := (py - (r.Y + ry)) / ry
					if nx*nx+ny*ny <= 1 {
						bright = true
						break
					}
				} else if inRoundedRect(px, py, r, sp.CornerRad, 0) {
					bright = true
					break
				}
			}
			if !bright {
				setPixelAlpha(dst, x, y, black, op)
			}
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

	// Snapshot sampling source BEFORE drawing lens/connector.
	sampleSrc := base
	if !it.MagEraseMarks {
		snap := image.NewNRGBA(dst.Bounds())
		copy(snap.Pix, dst.Pix)
		sampleSrc = snap
	}

	// Draw connector line if lens moved off sample center.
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

	// Fill magnified lens pixels.
	dw, dh := dst.Bounds().Dx(), dst.Bounds().Dy()
	swImg, shImg := sampleSrc.Bounds().Dx(), sampleSrc.Bounds().Dy()
	x0, y0 := max(0, int(math.Floor(float64(lensRect.X)))), max(0, int(math.Floor(float64(lensRect.Y))))
	x1, y1 := min(dw-1, int(math.Ceil(float64(lensRect.X+lensRect.W)))), min(dh-1, int(math.Ceil(float64(lensRect.Y+lensRect.H))))
	for y := y0; y <= y1; y++ {
		py := float32(y) + 0.5
		for x := x0; x <= x1; x++ {
			px := float32(x) + 0.5
			if it.MagShape == ShapeEllipse {
				nx := (px - lc.X) / (lw / 2)
				ny := (py - lc.Y) / (lh / 2)
				if nx*nx+ny*ny > 1 {
					continue
				}
			} else if !inRoundedRect(px, py, lensRect, it.CornerRad*zoom, 0) {
				continue
			}
			sx := sr.X + (px-lensRect.X)/zoom
			sy := sr.Y + (py-lensRect.Y)/zoom
			var c Color
			if it.MagAntiAlias {
				c = sampleBilinear(sampleSrc, sx, sy, swImg, shImg)
			} else {
				ix := clampI(int(math.Floor(float64(sx))), 0, swImg-1)
				iy := clampI(int(math.Floor(float64(sy))), 0, shImg-1)
				o := iy*sampleSrc.Stride + ix*4
				c = Color{R: sampleSrc.Pix[o], G: sampleSrc.Pix[o+1], B: sampleSrc.Pix[o+2], A: sampleSrc.Pix[o+3]}
			}
			setPixelAlpha(dst, x, y, c, 1.0)
		}
	}

	// Lens border.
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

func hitStroke(px, py float32, pts []Pt, rad float32) bool {
	if len(pts) == 1 {
		return float32(math.Hypot(float64(px-pts[0].X), float64(py-pts[0].Y))) <= rad
	}
	for i := 0; i+1 < len(pts); i++ {
		if distPointToSeg(px, py, pts[i].X, pts[i].Y, pts[i+1].X, pts[i+1].Y) <= rad {
			return true
		}
	}
	return false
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
