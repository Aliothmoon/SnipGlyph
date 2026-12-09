package annotate

import (
	"fmt"
	"image"
	"math"
	"strings"
	"time"
)

// ComputeSpeedStrokeWidths converts a sequence of brush vertices and millisecond timestamps
// into smoothly tapered stroke widths (slower movement -> wider ink, faster -> sleeker).
func ComputeSpeedStrokeWidths(pts []Pt, timestampsMs []int64, baseWidth float32) []float32 {
	n := len(pts)
	if n == 0 {
		return nil
	}
	if baseWidth <= 0 {
		baseWidth = 4
	}
	out := make([]float32, n)
	out[0] = baseWidth
	ema := float64(baseWidth)
	for i := 1; i < n; i++ {
		dist := math.Hypot(float64(pts[i].X-pts[i-1].X), float64(pts[i].Y-pts[i-1].Y))
		dt := 16.0
		if i < len(timestampsMs) && timestampsMs[i] > timestampsMs[i-1] {
			dt = float64(timestampsMs[i] - timestampsMs[i-1])
		}
		speed := dist / dt
		t := math.Min(1.0, speed/2.5)
		target := float64(baseWidth) * (1.35 - 0.87*t)
		ema = ema*0.65 + target*0.35
		out[i] = float32(ema)
	}
	return out
}

// TryContinueStroke checks if start lies within maxDist of the last open endpoint of the
// most recent ToolPencil stroke with matching color so the user can seamlessly extend it.
func TryContinueStroke(doc *Document, start Pt, maxDist float32, col Color) *Item {
	if doc == nil || len(doc.Items) == 0 || maxDist <= 0 {
		return nil
	}
	last := doc.Items[len(doc.Items)-1]
	if last == nil || last.Tool != ToolPencil || len(last.Points) == 0 || last.Color != col {
		return nil
	}
	end := last.Points[len(last.Points)-1]
	if float32(math.Hypot(float64(start.X-end.X), float64(start.Y-end.Y))) <= maxDist {
		return last
	}
	return nil
}

// SnapArrowEndpoint snaps an arrow endpoint to the nearest center or edge midpoint of any
// Geometry, Text, or Serial item within tol pixels, returning the anchor for live binding.
func SnapArrowEndpoint(doc *Document, pt Pt, excludeID uint64, tol float32) (snapped Pt, targetID uint64, relAnchor Pt, ok bool) {
	if doc == nil || tol <= 0 {
		return pt, 0, Pt{}, false
	}
	anchors := [5]Pt{
		{X: 0.5, Y: 0.5},
		{X: 0.5, Y: 0.0},
		{X: 0.5, Y: 1.0},
		{X: 0.0, Y: 0.5},
		{X: 1.0, Y: 0.5},
	}
	bestDist := tol + 1
	for _, it := range doc.Items {
		if it == nil || it.ID == excludeID {
			continue
		}
		if it.Tool != ToolGeometry && it.Tool != ToolText && it.Tool != ToolSerial {
			continue
		}
		box := ItemGizmoBounds(it)
		if box.W < 2 || box.H < 2 {
			continue
		}
		for _, a := range anchors {
			cand := Pt{X: box.X + box.W*a.X, Y: box.Y + box.H*a.Y}
			d := float32(math.Hypot(float64(pt.X-cand.X), float64(pt.Y-cand.Y)))
			if d <= tol && d < bestDist {
				bestDist = d
				snapped = cand
				targetID = it.ID
				relAnchor = a
				ok = true
			}
		}
	}
	return snapped, targetID, relAnchor, ok
}

// SyncBoundArrows updates every arrow endpoint bound to movedID so connected diagrams stay intact.
func SyncBoundArrows(doc *Document, movedID uint64) {
	if doc == nil || movedID == 0 {
		return
	}
	target := doc.Find(movedID)
	if target == nil {
		return
	}
	box := ItemGizmoBounds(target)
	for _, it := range doc.Items {
		if it == nil || it.Tool != ToolArrow {
			continue
		}
		if it.StartBindID == movedID {
			it.Start = Pt{X: box.X + box.W*it.StartBindAnchor.X, Y: box.Y + box.H*it.StartBindAnchor.Y}
		}
		if it.EndBindID == movedID {
			it.End = Pt{X: box.X + box.W*it.EndBindAnchor.X, Y: box.Y + box.H*it.EndBindAnchor.Y}
		}
	}
}

// FormatDistanceLabel formats pixel or physical-scale distance cleanly for dimension arrows.
func FormatDistanceLabel(pxDist float64, pxPerUnit float32, unit string) string {
	unit = strings.TrimSpace(unit)
	if pxPerUnit > 0 && unit != "" && !strings.EqualFold(unit, "px") {
		val := pxDist / float64(pxPerUnit)
		return fmt.Sprintf("%.1f %s", val, unit)
	}
	return fmt.Sprintf("%.0f px", math.Round(pxDist))
}

// ComputeAngleDeg calculates the angle (in degrees) at vertex formed by rays vertex->a and vertex->b.
func ComputeAngleDeg(a, vertex, b Pt, full360 bool) float64 {
	angA := math.Atan2(float64(a.Y-vertex.Y), float64(a.X-vertex.X))
	angB := math.Atan2(float64(b.Y-vertex.Y), float64(b.X-vertex.X))
	diff := (angB - angA) * 180.0 / math.Pi
	for diff < 0 {
		diff += 360.0
	}
	for diff >= 360.0 {
		diff -= 360.0
	}
	if !full360 && diff > 180.0 {
		diff = 360.0 - diff
	}
	return diff
}

// AdjustAngleDeg rotates ray B (Points[2]) around vertex (Points[1]) by deltaDeg degrees.
func AdjustAngleDeg(it *Item, deltaDeg float64) {
	if it == nil || len(it.Points) < 3 {
		return
	}
	v := it.Points[1]
	b := it.Points[2]
	dx := float64(b.X - v.X)
	dy := float64(b.Y - v.Y)
	rad := deltaDeg * math.Pi / 180.0
	cosR, sinR := math.Cos(rad), math.Sin(rad)
	it.Points[2] = Pt{
		X: v.X + float32(dx*cosR-dy*sinR),
		Y: v.Y + float32(dx*sinR+dy*cosR),
	}
}

// ExpandWatermarkTokens expands modern curly-brace watermark placeholders.
func ExpandWatermarkTokens(tpl, customText string, now time.Time) string {
	if now.IsZero() {
		now = time.Now()
	}
	repl := strings.NewReplacer(
		"{text}", customText,
		"{YYYY-MM-DD_HH-mm-ss}", now.Format("2006-01-02_15-04-05"),
		"{YYYY-MM-DD}", now.Format("2006-01-02"),
		"{HH:mm:ss}", now.Format("15:04:05"),
		"{YYYY}", now.Format("2006"),
		"{MM}", now.Format("01"),
		"{DD}", now.Format("02"),
	)
	return repl.Replace(tpl)
}

func drawBracket(img *image.NRGBA, r RectF, sw float32, col Color, op float32) {
	if r.W < 4 || r.H < 4 {
		return
	}
	var pts []Pt
	if r.H >= r.W {
		x0, xMid, x1 := r.X, r.X+r.W*0.5, r.X+r.W
		y0, yMid, y1 := r.Y, r.Y+r.H*0.5, r.Y+r.H
		rad := min(r.W*0.45, r.H*0.15)
		pts = []Pt{
			{X: x1, Y: y0},
			{X: xMid, Y: y0 + rad*0.2},
			{X: xMid, Y: yMid - rad},
			{X: x0, Y: yMid},
			{X: xMid, Y: yMid + rad},
			{X: xMid, Y: y1 - rad*0.2},
			{X: x1, Y: y1},
		}
	} else {
		x0, xMid, x1 := r.X, r.X+r.W*0.5, r.X+r.W
		y0, yMid, y1 := r.Y, r.Y+r.H*0.5, r.Y+r.H
		rad := min(r.H*0.45, r.W*0.15)
		pts = []Pt{
			{X: x0, Y: y0},
			{X: x0 + rad*0.2, Y: yMid},
			{X: xMid - rad, Y: yMid},
			{X: xMid, Y: y1},
			{X: xMid + rad, Y: yMid},
			{X: x1 - rad*0.2, Y: yMid},
			{X: x1, Y: y0},
		}
	}
	drawDashedPolyline(img, pts, sw, DashSolid, col, op, true)
}

func drawAngle(img *image.NRGBA, it *Item) {
	if len(it.Points) < 3 {
		return
	}
	a, v, b := it.Points[0], it.Points[1], it.Points[2]
	op := itemOpacity(it)
	sw := max(1.5, it.StrokeWidth)
	drawThickSegment(img, v.X, v.Y, a.X, a.Y, sw, it.Color, op, true, false)
	drawThickSegment(img, v.X, v.Y, b.X, b.Y, sw, it.Color, op, true, false)

	angA := math.Atan2(float64(a.Y-v.Y), float64(a.X-v.X))
	angB := math.Atan2(float64(b.Y-v.Y), float64(b.X-v.X))
	sweep := angB - angA
	for sweep < 0 {
		sweep += 2 * math.Pi
	}
	if !it.Angle360 && sweep > math.Pi {
		sweep = sweep - 2*math.Pi
	}
	rad := math.Min(36, 0.35*math.Min(
		math.Hypot(float64(a.X-v.X), float64(a.Y-v.Y)),
		math.Hypot(float64(b.X-v.X), float64(b.Y-v.Y)),
	))
	if rad >= 8 {
		const steps = 18
		arc := make([]Pt, steps+1)
		for i := 0; i <= steps; i++ {
			th := angA + sweep*float64(i)/steps
			arc[i] = Pt{X: v.X + float32(rad*math.Cos(th)), Y: v.Y + float32(rad*math.Sin(th))}
		}
		drawDashedPolyline(img, arc, max(1.2, sw*0.75), DashSolid, it.Color, op, true)
	}

	deg := ComputeAngleDeg(a, v, b, it.Angle360)
	format := "%.0f°"
	if it.AnglePrecision > 0 {
		format = "%.1f°"
	}
	lbl := fmt.Sprintf(format, deg)
	midAng := angA + sweep*0.5
	lx := v.X + float32((rad+16)*math.Cos(midAng))
	ly := v.Y + float32((rad+16)*math.Sin(midAng))
	fs := max(13, sw*3.6)
	renderSVGTextBox(img, lbl, lx, ly-fs*0.5, fs, "Microsoft YaHei UI", false, false, it.Color, true, 1.0, ContrastOutlineColor(it.Color), false, Color{}, 0, 0, 0, 0, op)
}
