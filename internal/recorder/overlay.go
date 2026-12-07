package recorder

import (
	"encoding/binary"
	"image"
	"image/color"
	"math"
	"strings"
)

// RenderFrame produces the final edited, cropped, and non-destructively overlaid frame
// at original recording timestamp `tsMs` (in milliseconds).
func RenderFrame(src *image.NRGBA, tsMs int64, totalMs int64, events []InputEvent, edit EditParams, webcams []*image.NRGBA) *image.NRGBA {
	if src == nil {
		return nil
	}
	// Clone so we never mutate cached source frames.
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	canvas := image.NewNRGBA(image.Rect(0, 0, w, h))
	copy(canvas.Pix, src.Pix)

	style := edit.Overlay

	// 1. Optional Dual Webcam PiP overlays (up to 2).
	for i := 0; i < len(style.Webcams) && i < 2; i++ {
		wc := style.Webcams[i]
		if !wc.Enabled || i >= len(webcams) || webcams[i] == nil {
			continue
		}
		drawWebcamOverlay(canvas, webcams[i], wc)
	}

	// 2. Non-destructive Mouse cursor & click/wheel ripples.
	if style.ShowCursor {
		drawMouseOverlay(canvas, tsMs, events, style)
	}

	// 3. Non-destructive Keystroke HUD pills.
	if style.ShowKeys {
		drawKeystrokeOverlay(canvas, tsMs, events, style)
	}

	// 4. Progress / countdown bar overlay.
	if style.Progress != ProgressNone && totalMs > 0 {
		drawProgressOverlay(canvas, tsMs, totalMs, style.Progress)
	}

	// 5. Spatial 4-edge crop (applied last so coordinates stay in capture-rect space during overlay).
	crop := sanitizeCrop(edit.Crop, w, h)
	if crop.Left > 0 || crop.Top > 0 || crop.Right > 0 || crop.Bottom > 0 {
		cw := w - crop.Left - crop.Right
		ch := h - crop.Top - crop.Bottom
		cropped := image.NewNRGBA(image.Rect(0, 0, cw, ch))
		for y := 0; y < ch; y++ {
			so := (crop.Top+y)*canvas.Stride + crop.Left*4
			copy(cropped.Pix[y*cropped.Stride:y*cropped.Stride+cw*4], canvas.Pix[so:so+cw*4])
		}
		return cropped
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

// ComputeCursorPosition computes the cursor position at `tsMs`, applying optional temporal smoothing.
func ComputeCursorPosition(tsMs int64, events []InputEvent, smooth bool) (x, y float64, ok bool) {
	var pts []InputEvent
	for _, ev := range events {
		if ev.Kind == EventMouseMove || ev.Kind == EventMouseDown || ev.Kind == EventMouseUp || ev.Kind == EventMouseWheel {
			pts = append(pts, ev)
		}
	}
	if len(pts) == 0 {
		return 0, 0, false
	}
	if !smooth {
		// Find latest event <= tsMs.
		var latest *InputEvent
		for i := range pts {
			if pts[i].TimestampMs <= tsMs {
				latest = &pts[i]
			} else {
				break
			}
		}
		if latest == nil {
			return float64(pts[0].X), float64(pts[0].Y), true
		}
		return float64(latest.X), float64(latest.Y), true
	}

	// Gaussian-weighted temporal smoothing (+/- 90ms window) for silky cursor trajectory!
	const windowMs = 90.0
	var wx, wy, wsum float64
	for _, ev := range pts {
		dt := math.Abs(float64(ev.TimestampMs - tsMs))
		if dt > windowMs*2 {
			continue
		}
		weight := math.Exp(-(dt * dt) / (2 * (windowMs * 0.5) * (windowMs * 0.5)))
		wx += float64(ev.X) * weight
		wy += float64(ev.Y) * weight
		wsum += weight
	}
	if wsum <= 1e-6 {
		return ComputeCursorPosition(tsMs, events, false)
	}
	return wx / wsum, wy / wsum, true
}

func drawMouseOverlay(dst *image.NRGBA, tsMs int64, events []InputEvent, style OverlayStyle) {
	const rippleDurMs = 450.0
	scale := style.CursorScale
	if scale <= 0 {
		scale = 1.0
	}

	// 1. Click & wheel ripples active at tsMs.
	if style.ShowClickRipple {
		for _, ev := range events {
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
					col = color.NRGBA{239, 68, 68, alpha} // Right click = red
				case 3:
					col = color.NRGBA{34, 197, 94, alpha} // Middle click = green
				default:
					col = color.NRGBA{59, 130, 246, alpha} // Left click = blue
				}
			case EventMouseWheel:
				col = color.NRGBA{245, 158, 11, alpha} // Wheel = amber
			default:
				continue
			}
			if style.SimplifyMouseAnim {
				// Simple solid translucent pulse dot.
				r := (10 + 8*prog) * scale
				fillCircleAlpha(dst, float64(ev.X), float64(ev.Y), r, color.NRGBA{col.R, col.G, col.B, alpha / 2})
			} else {
				// Expanding dual concentric ripple ring.
				r1 := (6 + 24*prog) * scale
				strokeCircleAlpha(dst, float64(ev.X), float64(ev.Y), r1, 2.5*scale, col)
				if prog < 0.65 {
					r2 := (4 + 14*prog) * scale
					strokeCircleAlpha(dst, float64(ev.X), float64(ev.Y), r2, 1.5*scale, color.NRGBA{col.R, col.G, col.B, alpha / 2})
				}
			}
		}
	}

	// 2. Cursor pointer arrow glyph.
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
	if !style.ShowKeys {
		return nil
	}
	durMs := int64(max(1, min(10, style.KeyDurationSec))) * 1000
	histMax := max(1, min(10, style.KeyHistoryCount))
	mergeMax := max(1, min(50, style.KeyMergeChars))

	type pill struct {
		text     string
		isChar   bool
		lastTsMs int64
	}
	var pills []pill
	for _, ev := range events {
		if ev.Kind != EventKeyDown || ev.TimestampMs > tsMs || tsMs-ev.TimestampMs > durMs {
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
	// Apply 90° clockwise rotation & horizontal mirror while sampling into (dw x dh).
	cb := cam.Bounds()
	cw, ch := cb.Dx(), cb.Dy()
	if cw <= 0 || ch <= 0 {
		return
	}
	rot := ((wc.RotateDeg % 360) + 360) % 360
	cx := float64(dw) * 0.5
	cy := float64(dh) * 0.5
	rad := math.Min(cx, cy)
	borderW := float64(max(0, wc.BorderWidth))

	for y := 0; y < dh; y++ {
		ty := wc.Y + y
		if ty < 0 || ty >= dst.Bounds().Dy() {
			continue
		}
		for x := 0; x < dw; x++ {
			tx := wc.X + x
			if tx < 0 || tx >= dst.Bounds().Dx() {
				continue
			}
			inBorder := false
			if wc.Circle {
				dx := float64(x) + 0.5 - cx
				dy := float64(y) + 0.5 - cy
				dist := math.Hypot(dx, dy)
				if dist > rad {
					continue
				}
				if borderW > 0 && dist >= rad-borderW {
					inBorder = true
				}
			} else if borderW > 0 {
				if float64(x) < borderW || float64(y) < borderW || float64(x) >= float64(dw)-borderW || float64(y) >= float64(dh)-borderW {
					inBorder = true
				}
			}
			if inBorder {
				blendPixel(dst, tx, ty, wc.BorderColor)
				continue
			}
			u := (float64(x) + 0.5) / float64(dw)
			v := (float64(y) + 0.5) / float64(dh)
			if wc.MirrorH {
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
			sx := min(cw-1, max(0, int(su*float64(cw))))
			sy := min(ch-1, max(0, int(sv*float64(ch))))
			blendPixel(dst, tx, ty, cam.NRGBAAt(cb.Min.X+sx, cb.Min.Y+sy))
		}
	}
}

// MixDualTrackPCM mixes two 48kHz stereo S16LE PCM byte slices with independent volume & mute,
// applying timeline trim [trimStartMs, trimEndMs] and playback speed resampling (0.2X..2.0X).
func MixDualTrackPCM(sysRaw, micRaw []byte, trimStartMs, trimEndMs int64, edit EditParams) []int16 {
	if (edit.SystemMuted || edit.SystemGain <= 0 || len(sysRaw) < 4) &&
		(edit.MicMuted || edit.MicGain <= 0 || len(micRaw) < 4) {
		return nil
	}
	speed := edit.Speed
	if speed < 0.2 {
		speed = 0.2
	}
	if speed > 2.0 {
		speed = 2.0
	}
	const bytesPerFrame = AudioChannels * 2 // 4 bytes per stereo frame
	startFrame := int((trimStartMs * AudioSampleRate) / 1000)
	maxFrames := max(len(sysRaw), len(micRaw)) / bytesPerFrame
	endFrame := maxFrames
	if trimEndMs > trimStartMs {
		ef := int((trimEndMs * AudioSampleRate) / 1000)
		if ef < endFrame {
			endFrame = ef
		}
	}
	if startFrame < 0 {
		startFrame = 0
	}
	if endFrame <= startFrame {
		return nil
	}

	srcSpan := endFrame - startFrame
	outFrames := int(math.Round(float64(srcSpan) / speed))
	if outFrames <= 0 {
		return nil
	}
	out := make([]int16, outFrames*AudioChannels)

	readS16 := func(buf []byte, frame, ch int) float64 {
		off := frame*bytesPerFrame + ch*2
		if off+2 > len(buf) {
			return 0
		}
		return float64(int16(binary.LittleEndian.Uint16(buf[off : off+2])))
	}

	sysG := edit.SystemGain
	if edit.SystemMuted {
		sysG = 0
	}
	micG := edit.MicGain
	if edit.MicMuted {
		micG = 0
	}

	for i := 0; i < outFrames; i++ {
		sf := startFrame + int(float64(i)*speed)
		if sf >= endFrame {
			sf = endFrame - 1
		}
		for ch := 0; ch < AudioChannels; ch++ {
			v := readS16(sysRaw, sf, ch)*sysG + readS16(micRaw, sf, ch)*micG
			if v > 32767 {
				v = 32767
			} else if v < -32768 {
				v = -32768
			}
			out[i*AudioChannels+ch] = int16(math.Round(v))
		}
	}
	return out
}

// ---------- Compact Pixel Blending & 5x7 Bitmap Font Helpers ----------

func blendPixel(dst *image.NRGBA, x, y int, c color.NRGBA) {
	b := dst.Bounds()
	if x < b.Min.X || x >= b.Max.X || y < b.Min.Y || y >= b.Max.Y || c.A == 0 {
		return
	}
	o := (y-b.Min.Y)*dst.Stride + (x-b.Min.X)*4
	if c.A == 255 {
		dst.Pix[o] = c.R
		dst.Pix[o+1] = c.G
		dst.Pix[o+2] = c.B
		dst.Pix[o+3] = 255
		return
	}
	sa := float64(c.A) / 255.0
	inv := 1.0 - sa
	dst.Pix[o] = uint8(float64(c.R)*sa + float64(dst.Pix[o])*inv)
	dst.Pix[o+1] = uint8(float64(c.G)*sa + float64(dst.Pix[o+1])*inv)
	dst.Pix[o+2] = uint8(float64(c.B)*sa + float64(dst.Pix[o+2])*inv)
	dst.Pix[o+3] = 255
}

func fillRectAlpha(dst *image.NRGBA, x0, y0, w, h int, c color.NRGBA) {
	for y := y0; y < y0+h; y++ {
		for x := x0; x < x0+w; x++ {
			blendPixel(dst, x, y, c)
		}
	}
}

func fillRoundedRectAlpha(dst *image.NRGBA, x0, y0, w, h, r int, c color.NRGBA) {
	rf := float64(r)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			dx := 0.0
			if x < r {
				dx = rf - float64(x)
			} else if x >= w-r {
				dx = float64(x-(w-r)) + 1
			}
			dy := 0.0
			if y < r {
				dy = rf - float64(y)
			} else if y >= h-r {
				dy = float64(y-(h-r)) + 1
			}
			if dx*dx+dy*dy <= rf*rf {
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
		for x := x0; x <= x1; x++ {
			dx, dy := float64(x)-cx, float64(y)-cy
			if dx*dx+dy*dy <= r2 {
				blendPixel(dst, x, y, c)
			}
		}
	}
}

func strokeCircleAlpha(dst *image.NRGBA, cx, cy, r, width float64, c color.NRGBA) {
	outer := r + width*0.5
	inner := math.Max(0, r-width*0.5)
	x0, x1 := int(math.Floor(cx-outer)), int(math.Ceil(cx+outer))
	y0, y1 := int(math.Floor(cy-outer)), int(math.Ceil(cy+outer))
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			d := math.Hypot(float64(x)-cx, float64(y)-cy)
			if d >= inner && d <= outer {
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
