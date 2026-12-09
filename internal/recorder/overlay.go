package recorder

import (
	"image"
	"image/color"
	"math"
	"sort"
	"strings"
)

// RenderFrame produces the final edited, cropped, and non-destructively overlaid frame
// at original recording timestamp `tsMs` (in milliseconds) without mutating `src`.
func RenderFrame(src *image.NRGBA, tsMs int64, totalMs int64, events []InputEvent, edit EditParams, webcams []*image.NRGBA) *image.NRGBA {
	if src == nil {
		return nil
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	canvas := image.NewNRGBA(image.Rect(0, 0, w, h))
	if src.Stride == w*4 && b.Min.X == src.Rect.Min.X && b.Min.Y == src.Rect.Min.Y {
		copy(canvas.Pix, src.Pix[:w*h*4])
	} else {
		for y := 0; y < h; y++ {
			so := (b.Min.Y-src.Rect.Min.Y+y)*src.Stride + (b.Min.X-src.Rect.Min.X)*4
			copy(canvas.Pix[y*canvas.Stride:y*canvas.Stride+w*4], src.Pix[so:so+w*4])
		}
	}
	return RenderFrameInPlace(canvas, tsMs, totalMs, events, edit, webcams)
}

// RenderFrameInPlace renders overlays directly onto `canvas` (must have origin (0,0))
// and applies spatial 4-edge cropping via a zero-copy SubImage view!
func RenderFrameInPlace(canvas *image.NRGBA, tsMs int64, totalMs int64, events []InputEvent, edit EditParams, webcams []*image.NRGBA) *image.NRGBA {
	if canvas == nil {
		return nil
	}
	b := canvas.Bounds()
	w, h := b.Dx(), b.Dy()
	style := edit.Overlay

	for i := 0; i < len(style.Webcams) && i < 2; i++ {
		wc := style.Webcams[i]
		if !wc.Enabled || i >= len(webcams) || webcams[i] == nil {
			continue
		}
		drawWebcamOverlay(canvas, webcams[i], wc)
	}
	if style.ShowCursor {
		drawMouseOverlay(canvas, tsMs, events, style)
	}
	if style.ShowKeys {
		drawKeystrokeOverlay(canvas, tsMs, events, style)
	}
	if style.Progress != ProgressNone && totalMs > 0 {
		drawProgressOverlay(canvas, tsMs, totalMs, style.Progress)
	}

	crop := sanitizeCrop(edit.Crop, w, h)
	if crop.Left > 0 || crop.Top > 0 || crop.Right > 0 || crop.Bottom > 0 {
		sub := canvas.SubImage(image.Rect(crop.Left, crop.Top, w-crop.Right, h-crop.Bottom)).(*image.NRGBA)
		return &image.NRGBA{
			Pix:    sub.Pix,
			Stride: sub.Stride,
			Rect:   image.Rect(0, 0, w-crop.Left-crop.Right, h-crop.Top-crop.Bottom),
		}
	}
	return canvas
}

func sanitizeCrop(c CropInsets, w, h int) CropInsets {
	if c.Left < 0 {
		c.Left = 0
	}
	if c.Top < 0 {
		c.Top = 0
	}
	if c.Right < 0 {
		c.Right = 0
	}
	if c.Bottom < 0 {
		c.Bottom = 0
	}
	if c.Left+c.Right >= w-16 {
		c.Left, c.Right = 0, 0
	}
	if c.Top+c.Bottom >= h-16 {
		c.Top, c.Bottom = 0, 0
	}
	return c
}

func isMouseEvent(k InputEventKind) bool {
	return k == EventMouseMove || k == EventMouseDown || k == EventMouseUp || k == EventMouseWheel
}

// ComputeCursorPosition computes the cursor position at `tsMs` in O(log E) via binary search
// (zero slice allocations per frame!), applying optional Gaussian temporal smoothing.
func ComputeCursorPosition(tsMs int64, events []InputEvent, smooth bool) (x, y float64, ok bool) {
	n := len(events)
	if n == 0 {
		return 0, 0, false
	}

	findLatestAtOrBefore := func(t int64) (float64, float64, bool) {
		idx := sort.Search(n, func(i int) bool { return events[i].TimestampMs > t })
		for i := idx - 1; i >= 0; i-- {
			if isMouseEvent(events[i].Kind) {
				return float64(events[i].X), float64(events[i].Y), true
			}
		}
		for i := idx; i < n; i++ {
			if isMouseEvent(events[i].Kind) {
				return float64(events[i].X), float64(events[i].Y), true
			}
		}
		return 0, 0, false
	}

	if !smooth {
		return findLatestAtOrBefore(tsMs)
	}

	const windowMs = 90.0
	minTs := tsMs - int64(windowMs*2)
	maxTs := tsMs + int64(windowMs*2)
	startIdx := sort.Search(n, func(i int) bool { return events[i].TimestampMs >= minTs })

	const invTwoSigmaSq = 1.0 / (2.0 * (windowMs * 0.5) * (windowMs * 0.5))
	var wx, wy, wsum float64
	for i := startIdx; i < n; i++ {
		ev := events[i]
		if ev.TimestampMs > maxTs {
			break
		}
		if !isMouseEvent(ev.Kind) {
			continue
		}
		dt := float64(ev.TimestampMs - tsMs)
		weight := math.Exp(-(dt * dt) * invTwoSigmaSq)
		wx += float64(ev.X) * weight
		wy += float64(ev.Y) * weight
		wsum += weight
	}
	if wsum <= 1e-6 {
		return findLatestAtOrBefore(tsMs)
	}
	return wx / wsum, wy / wsum, true
}

func drawMouseOverlay(dst *image.NRGBA, tsMs int64, events []InputEvent, style OverlayStyle) {
	const rippleDurMs = 450.0
	scale := style.CursorScale
	if scale <= 0 {
		scale = 1.0
	}

	if style.ShowClickRipple && len(events) > 0 {
		minTs := tsMs - int64(rippleDurMs)
		startIdx := sort.Search(len(events), func(i int) bool { return events[i].TimestampMs >= minTs })
		for i := startIdx; i < len(events); i++ {
			ev := events[i]
			if ev.TimestampMs > tsMs {
				break
			}
			dt := float64(tsMs - ev.TimestampMs)
			if dt < 0 || dt > rippleDurMs {
				continue
			}
			prog := dt / rippleDurMs
			alpha := uint8(math.Round((1.0 - prog) * 220))
			var col color.NRGBA
			switch ev.Kind {
			case EventMouseDown:
				switch ev.Button {
				case 2:
					col = color.NRGBA{239, 68, 68, alpha}
				case 3:
					col = color.NRGBA{34, 197, 94, alpha}
				default:
					col = color.NRGBA{59, 130, 246, alpha}
				}
			case EventMouseWheel:
				col = color.NRGBA{245, 158, 11, alpha}
			default:
				continue
			}
			if style.SimplifyMouseAnim {
				r := (10 + 8*prog) * scale
				fillCircleAlpha(dst, float64(ev.X), float64(ev.Y), r, color.NRGBA{col.R, col.G, col.B, alpha / 2})
			} else {
				r1 := (6 + 24*prog) * scale
				strokeCircleAlpha(dst, float64(ev.X), float64(ev.Y), r1, 2.5*scale, col)
				if prog < 0.65 {
					r2 := (4 + 14*prog) * scale
					strokeCircleAlpha(dst, float64(ev.X), float64(ev.Y), r2, 1.5*scale, color.NRGBA{col.R, col.G, col.B, alpha / 2})
				}
			}
		}
	}

	cx, cy, ok := ComputeCursorPosition(tsMs, events, style.SmoothCursor)
	if !ok {
		return
	}
	drawArrowCursor(dst, int(math.Round(cx)), int(math.Round(cy)), scale)
}

func drawArrowCursor(dst *image.NRGBA, x0, y0 int, scale float64) {
	// Clean vector triangle arrow polygon (white fill with dark outline).
	size := int(math.Round(18 * scale))
	if size < 8 {
		size = 8
	}
	b := dst.Bounds()
	for dy := 0; dy <= size; dy++ {
		maxDX := int(math.Round(float64(dy) * 0.65))
		if dy > int(float64(size)*0.72) {
			// Taper tail notch
			maxDX = int(math.Round(float64(size-dy) * 0.45))
		}
		for dx := 0; dx <= maxDX; dx++ {
			px, py := x0+dx, y0+dy
			if px < b.Min.X || px >= b.Max.X || py < b.Min.Y || py >= b.Max.Y {
				continue
			}
			isBorder := dx == 0 || dx == maxDX || dy == size || dy == 0
			if isBorder {
				blendPixel(dst, px, py, color.NRGBA{20, 20, 24, 245})
			} else {
				blendPixel(dst, px, py, color.NRGBA{255, 255, 255, 250})
			}
		}
	}
}

// VisibleKeyPills computes the active keystroke badges at `tsMs` obeying all rules:
//   - Category filters (Char / Modifier / Combo / Other)
//   - Display duration (1..10s, default 2s)
//   - Consecutive character merging (1..50 chars, default 5)
//   - History cap (1..10 pills, default 5)
func VisibleKeyPills(tsMs int64, events []InputEvent, style OverlayStyle) []string {
	if !style.ShowKeys || len(events) == 0 {
		return nil
	}
	durMs := int64(max(1, min(10, style.KeyDurationSec))) * 1000
	histMax := max(1, min(10, style.KeyHistoryCount))
	mergeMax := max(1, min(50, style.KeyMergeChars))

	minTs := tsMs - durMs
	startIdx := sort.Search(len(events), func(i int) bool { return events[i].TimestampMs >= minTs })

	type pill struct {
		text     string
		isChar   bool
		lastTsMs int64
	}
	var pills []pill
	for i := startIdx; i < len(events); i++ {
		ev := events[i]
		if ev.TimestampMs > tsMs {
			break
		}
		if ev.Kind != EventKeyDown {
			continue
		}
		switch ev.KeyCat {
		case KeyCatChar:
			if !style.ShowKeyChar {
				continue
			}
		case KeyCatModifier:
			if !style.ShowKeyModifier {
				continue
			}
		case KeyCatCombo:
			if !style.ShowKeyCombo {
				continue
			}
		case KeyCatOther:
			if !style.ShowKeyOther {
				continue
			}
		}
		lbl := strings.TrimSpace(ev.KeyLabel)
		if lbl == "" {
			continue
		}
		// Merge consecutive single-character keypresses within mergeMax limit.
		if ev.KeyCat == KeyCatChar && len(pills) > 0 && pills[len(pills)-1].isChar &&
			len([]rune(pills[len(pills)-1].text))+len([]rune(lbl)) <= mergeMax &&
			ev.TimestampMs-pills[len(pills)-1].lastTsMs <= 900 {
			pills[len(pills)-1].text += lbl
			pills[len(pills)-1].lastTsMs = ev.TimestampMs
		} else {
			pills = append(pills, pill{
				text:     lbl,
				isChar:   ev.KeyCat == KeyCatChar,
				lastTsMs: ev.TimestampMs,
			})
		}
	}
	if len(pills) > histMax {
		pills = pills[len(pills)-histMax:]
	}
	out := make([]string, len(pills))
	for i, p := range pills {
		out[i] = p.text
	}
	return out
}

func drawKeystrokeOverlay(dst *image.NRGBA, tsMs int64, events []InputEvent, style OverlayStyle) {
	pills := VisibleKeyPills(tsMs, events, style)
	if len(pills) == 0 {
		return
	}
	b := dst.Bounds()
	w, h := b.Dx(), b.Dy()
	pillH := 28
	y := h - pillH - 22
	if y < 8 {
		y = 8
	}
	// Estimate total width (using compact 7x11 bitmap font so overlays work with zero external deps!).
	totalW := 0
	widths := make([]int, len(pills))
	for i, p := range pills {
		pw := len([]rune(p))*8 + 18
		if pw < 32 {
			pw = 32
		}
		widths[i] = pw
		totalW += pw
		if i > 0 {
			totalW += 8
		}
	}
	x := (w - totalW) / 2
	if x < 8 {
		x = 8
	}
	for i, p := range pills {
		pw := widths[i]
		fillRoundedRectAlpha(dst, x, y, pw, pillH, 6, color.NRGBA{20, 22, 28, 215})
		strokeRoundedRectAlpha(dst, x, y, pw, pillH, 6, color.NRGBA{255, 255, 255, 90})
		drawMiniText(dst, p, x+9, y+9, color.NRGBA{248, 250, 252, 255})
		x += pw + 8
	}
}

func drawProgressOverlay(dst *image.NRGBA, tsMs, totalMs int64, style ProgressStyle) {
	b := dst.Bounds()
	w, h := b.Dx(), b.Dy()
	frac := math.Max(0, math.Min(1, float64(tsMs)/float64(max(int64(1), totalMs))))
	if style == ProgressBar || style == ProgressBoth {
		barH := 4
		fillRectAlpha(dst, 0, h-barH, w, barH, color.NRGBA{0, 0, 0, 120})
		fillRectAlpha(dst, 0, h-barH, int(math.Round(float64(w)*frac)), barH, color.NRGBA{59, 130, 246, 235})
	}
	if style == ProgressText || style == ProgressBoth {
		remSec := int(math.Ceil(float64(max(int64(0), totalMs-tsMs)) / 1000.0))
		lbl := formatMMSS(remSec)
		pw := len(lbl)*8 + 14
		fillRoundedRectAlpha(dst, w-pw-12, 12, pw, 22, 5, color.NRGBA{20, 22, 28, 195})
		drawMiniText(dst, lbl, w-pw-5, 18, color.NRGBA{255, 255, 255, 255})
	}
}

func formatMMSS(sec int) string {
	m := sec / 60
	s := sec % 60
	digits := [5]byte{
		byte('0' + (m/10)%10),
		byte('0' + m%10),
		':',
		byte('0' + (s/10)%10),
		byte('0' + s%10),
	}
	return string(digits[:])
}

func drawWebcamOverlay(dst, cam *image.NRGBA, wc WebcamConfig) {
	dw := max(32, wc.Width)
	dh := max(32, wc.Height)
	cb := cam.Bounds()
	cw, ch := cb.Dx(), cb.Dy()
	if cw <= 0 || ch <= 0 {
		return
	}
	db := dst.Bounds()
	dstW, dstH := db.Dx(), db.Dy()
	if dstW <= 0 || dstH <= 0 {
		return
	}
	yStart := max(0, -wc.Y)
	yEnd := min(dh, dstH-wc.Y)
	xStart := max(0, -wc.X)
	xEnd := min(dw, dstW-wc.X)
	if xStart >= xEnd || yStart >= yEnd {
		return
	}

	rot := ((wc.RotateDeg % 360) + 360) % 360
	cx := float64(dw) * 0.5
	cy := float64(dh) * 0.5
	rad := math.Min(cx, cy)
	rad2 := rad * rad
	borderW := float64(max(0, wc.BorderWidth))
	innerRad := max(0.0, rad-borderW)
	innerRad2 := innerRad * innerRad
	borderWInt := int(borderW)
	invDW := 1.0 / float64(dw)
	invDH := 1.0 / float64(dh)
	cwF := float64(cw)
	chF := float64(ch)
	cwMax := cw - 1
	chMax := ch - 1

	dstPix := dst.Pix
	dstStride := dst.Stride
	camPix := cam.Pix
	camStride := cam.Stride
	camOX := (cb.Min.X - cam.Rect.Min.X) * 4
	camOY := cb.Min.Y - cam.Rect.Min.Y
	dstOX := (db.Min.X - dst.Rect.Min.X) * 4
	dstOY := db.Min.Y - dst.Rect.Min.Y

	bc := wc.BorderColor
	bcA := uint32(bc.A)
	bcInvA := 255 - bcA
	mirrorH := wc.MirrorH
	mirrorV := wc.MirrorV
	circle := wc.Circle

	for y := yStart; y < yEnd; y++ {
		ty := wc.Y + y
		dRowOff := (dstOY+ty)*dstStride + dstOX
		v := (float64(y) + 0.5) * invDH
		if mirrorV {
			v = 1.0 - v
		}
		dy := float64(y) + 0.5 - cy
		dy2 := dy * dy
		yEdge := borderWInt > 0 && (y < borderWInt || y >= dh-borderWInt)

		for x := xStart; x < xEnd; x++ {
			inBorder := false
			if circle {
				dx := float64(x) + 0.5 - cx
				d2 := dx*dx + dy2
				if d2 > rad2 {
					continue
				}
				if borderW > 0 && d2 >= innerRad2 {
					inBorder = true
				}
			} else if borderWInt > 0 && (yEdge || x < borderWInt || x >= dw-borderWInt) {
				inBorder = true
			}

			do := dRowOff + (wc.X+x)*4
			if inBorder {
				if bcA == 255 {
					dstPix[do] = bc.R
					dstPix[do+1] = bc.G
					dstPix[do+2] = bc.B
					dstPix[do+3] = 255
				} else if bcA > 0 {
					dstPix[do] = uint8((uint32(bc.R)*bcA + uint32(dstPix[do])*bcInvA) / 255)
					dstPix[do+1] = uint8((uint32(bc.G)*bcA + uint32(dstPix[do+1])*bcInvA) / 255)
					dstPix[do+2] = uint8((uint32(bc.B)*bcA + uint32(dstPix[do+2])*bcInvA) / 255)
					dstPix[do+3] = 255
				}
				continue
			}

			u := (float64(x) + 0.5) * invDW
			if mirrorH {
				u = 1.0 - u
			}
			var su, sv float64
			switch rot {
			case 90:
				su, sv = v, 1.0-u
			case 180:
				su, sv = 1.0-u, 1.0-v
			case 270:
				su, sv = 1.0-v, u
			default:
				su, sv = u, v
			}
			sx := int(su * cwF)
			if sx < 0 {
				sx = 0
			} else if sx > cwMax {
				sx = cwMax
			}
			sy := int(sv * chF)
			if sy < 0 {
				sy = 0
			} else if sy > chMax {
				sy = chMax
			}
			so := (camOY+sy)*camStride + camOX + sx*4
			sa := camPix[so+3]
			if sa == 255 {
				dstPix[do] = camPix[so]
				dstPix[do+1] = camPix[so+1]
				dstPix[do+2] = camPix[so+2]
				dstPix[do+3] = 255
			} else if sa > 0 {
				a := uint32(sa)
				inv := 255 - a
				dstPix[do] = uint8((uint32(camPix[so])*a + uint32(dstPix[do])*inv) / 255)
				dstPix[do+1] = uint8((uint32(camPix[so+1])*a + uint32(dstPix[do+1])*inv) / 255)
				dstPix[do+2] = uint8((uint32(camPix[so+2])*a + uint32(dstPix[do+2])*inv) / 255)
				dstPix[do+3] = 255
			}
		}
	}
}

// MixDualTrackPCM mixes two 48kHz stereo S16LE PCM byte slices with independent volume & mute,
// applying timeline trim [trimStartMs, trimEndMs] and pitch-preserving WSOLA time-stretching (0.2X..2.0X).
func MixDualTrackPCM(sysRaw, micRaw []byte, trimStartMs, trimEndMs int64, edit EditParams) []int16 {
	mixer := NewMemoryAudioStreamMixer(sysRaw, micRaw, trimStartMs, trimEndMs, edit)
	if mixer == nil {
		return nil
	}
	defer mixer.Close()
	return mixer.ReadAll()
}

// ---------- Compact Pixel Blending & 5x7 Bitmap Font Helpers ----------

func blendPixel(dst *image.NRGBA, x, y int, c color.NRGBA) {
	b := dst.Bounds()
	if x < b.Min.X || x >= b.Max.X || y < b.Min.Y || y >= b.Max.Y || c.A == 0 {
		return
	}
	o := (y-dst.Rect.Min.Y)*dst.Stride + (x-dst.Rect.Min.X)*4
	if c.A == 255 {
		dst.Pix[o] = c.R
		dst.Pix[o+1] = c.G
		dst.Pix[o+2] = c.B
		dst.Pix[o+3] = 255
		return
	}
	sa := uint32(c.A)
	inv := 255 - sa
	tr := uint32(c.R)*sa + uint32(dst.Pix[o])*inv + 128
	tg := uint32(c.G)*sa + uint32(dst.Pix[o+1])*inv + 128
	tb := uint32(c.B)*sa + uint32(dst.Pix[o+2])*inv + 128
	dst.Pix[o] = byte((tr + (tr >> 8)) >> 8)
	dst.Pix[o+1] = byte((tg + (tg >> 8)) >> 8)
	dst.Pix[o+2] = byte((tb + (tb >> 8)) >> 8)
	dst.Pix[o+3] = 255
}

func fillRectAlpha(dst *image.NRGBA, x0, y0, w, h int, c color.NRGBA) {
	b := dst.Bounds()
	xa := max(b.Min.X, x0)
	xb := min(b.Max.X, x0+w)
	ya := max(b.Min.Y, y0)
	yb := min(b.Max.Y, y0+h)
	for y := ya; y < yb; y++ {
		for x := xa; x < xb; x++ {
			blendPixel(dst, x, y, c)
		}
	}
}

func fillRoundedRectAlpha(dst *image.NRGBA, x0, y0, w, h, r int, c color.NRGBA) {
	rf := float64(r)
	r2 := rf * rf
	for y := 0; y < h; y++ {
		dy := 0.0
		if y < r {
			dy = rf - float64(y)
		} else if y >= h-r {
			dy = float64(y-(h-r)) + 1
		}
		dy2 := dy * dy
		for x := 0; x < w; x++ {
			dx := 0.0
			if x < r {
				dx = rf - float64(x)
			} else if x >= w-r {
				dx = float64(x-(w-r)) + 1
			}
			if dx*dx+dy2 <= r2 {
				blendPixel(dst, x0+x, y0+y, c)
			}
		}
	}
}

func strokeRoundedRectAlpha(dst *image.NRGBA, x0, y0, w, h, r int, c color.NRGBA) {
	for x := r; x < w-r; x++ {
		blendPixel(dst, x0+x, y0, c)
		blendPixel(dst, x0+x, y0+h-1, c)
	}
	for y := r; y < h-r; y++ {
		blendPixel(dst, x0, y0+y, c)
		blendPixel(dst, x0+w-1, y0+y, c)
	}
}

func fillCircleAlpha(dst *image.NRGBA, cx, cy, r float64, c color.NRGBA) {
	x0, x1 := int(math.Floor(cx-r)), int(math.Ceil(cx+r))
	y0, y1 := int(math.Floor(cy-r)), int(math.Ceil(cy+r))
	r2 := r * r
	for y := y0; y <= y1; y++ {
		dy := float64(y) - cy
		dy2 := dy * dy
		for x := x0; x <= x1; x++ {
			dx := float64(x) - cx
			if dx*dx+dy2 <= r2 {
				blendPixel(dst, x, y, c)
			}
		}
	}
}

func strokeCircleAlpha(dst *image.NRGBA, cx, cy, r, width float64, c color.NRGBA) {
	outer := r + width*0.5
	inner := math.Max(0, r-width*0.5)
	outer2 := outer * outer
	inner2 := inner * inner
	x0, x1 := int(math.Floor(cx-outer)), int(math.Ceil(cx+outer))
	y0, y1 := int(math.Floor(cy-outer)), int(math.Ceil(cy+outer))
	for y := y0; y <= y1; y++ {
		dy := float64(y) - cy
		dy2 := dy * dy
		for x := x0; x <= x1; x++ {
			dx := float64(x) - cx
			d2 := dx*dx + dy2
			if d2 >= inner2 && d2 <= outer2 {
				blendPixel(dst, x, y, c)
			}
		}
	}
}

// Compact 5x7 ASCII glyph bitmap for self-contained keystroke pills & countdown badges.
var miniFont5x7 = map[rune][7]uint8{
	'0': {0x0E, 0x11, 0x13, 0x15, 0x19, 0x11, 0x0E},
	'1': {0x04, 0x0C, 0x04, 0x04, 0x04, 0x04, 0x0E},
	'2': {0x0E, 0x11, 0x01, 0x06, 0x08, 0x10, 0x1F},
	'3': {0x1E, 0x01, 0x01, 0x0E, 0x01, 0x01, 0x1E},
	'4': {0x02, 0x06, 0x0A, 0x12, 0x1F, 0x02, 0x02},
	'5': {0x1F, 0x10, 0x1E, 0x01, 0x01, 0x11, 0x0E},
	'6': {0x0E, 0x10, 0x1E, 0x11, 0x11, 0x11, 0x0E},
	'7': {0x1F, 0x01, 0x02, 0x04, 0x08, 0x08, 0x08},
	'8': {0x0E, 0x11, 0x11, 0x0E, 0x11, 0x11, 0x0E},
	'9': {0x0E, 0x11, 0x11, 0x0F, 0x01, 0x02, 0x0C},
	':': {0x00, 0x04, 0x04, 0x00, 0x04, 0x04, 0x00},
	'+': {0x00, 0x04, 0x04, 0x1F, 0x04, 0x04, 0x00},
	'-': {0x00, 0x00, 0x00, 0x1F, 0x00, 0x00, 0x00},
	'A': {0x0E, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
	'B': {0x1E, 0x11, 0x11, 0x1E, 0x11, 0x11, 0x1E},
	'C': {0x0E, 0x11, 0x10, 0x10, 0x10, 0x11, 0x0E},
	'D': {0x1C, 0x12, 0x11, 0x11, 0x11, 0x12, 0x1C},
	'E': {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x1F},
	'F': {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x10},
	'G': {0x0E, 0x11, 0x10, 0x17, 0x11, 0x11, 0x0F},
	'H': {0x11, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
	'I': {0x0E, 0x04, 0x04, 0x04, 0x04, 0x04, 0x0E},
	'J': {0x07, 0x02, 0x02, 0x02, 0x12, 0x12, 0x0C},
	'K': {0x11, 0x12, 0x14, 0x18, 0x14, 0x12, 0x11},
	'L': {0x10, 0x10, 0x10, 0x10, 0x10, 0x10, 0x1F},
	'M': {0x11, 0x1B, 0x15, 0x15, 0x11, 0x11, 0x11},
	'N': {0x11, 0x19, 0x15, 0x13, 0x11, 0x11, 0x11},
	'O': {0x0E, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0E},
	'P': {0x1E, 0x11, 0x11, 0x1E, 0x10, 0x10, 0x10},
	'Q': {0x0E, 0x11, 0x11, 0x11, 0x15, 0x12, 0x0D},
	'R': {0x1E, 0x11, 0x11, 0x1E, 0x14, 0x12, 0x11},
	'S': {0x0F, 0x10, 0x10, 0x0E, 0x01, 0x01, 0x1E},
	'T': {0x1F, 0x04, 0x04, 0x04, 0x04, 0x04, 0x04},
	'U': {0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0E},
	'V': {0x11, 0x11, 0x11, 0x11, 0x11, 0x0A, 0x04},
	'W': {0x11, 0x11, 0x11, 0x15, 0x15, 0x1B, 0x11},
	'X': {0x11, 0x11, 0x0A, 0x04, 0x0A, 0x11, 0x11},
	'Y': {0x11, 0x11, 0x0A, 0x04, 0x04, 0x04, 0x04},
	'Z': {0x1F, 0x01, 0x02, 0x04, 0x08, 0x10, 0x1F},
}

func drawMiniText(dst *image.NRGBA, text string, x0, y0 int, col color.NRGBA) {
	cx := x0
	for _, r := range strings.ToUpper(text) {
		glyph, ok := miniFont5x7[r]
		if ok {
			for row := 0; row < 7; row++ {
				bits := glyph[row]
				for colBit := 0; colBit < 5; colBit++ {
					if bits&(1<<(4-colBit)) != 0 {
						blendPixel(dst, cx+colBit, y0+row, col)
					}
				}
			}
		}
		cx += 7
	}
}
