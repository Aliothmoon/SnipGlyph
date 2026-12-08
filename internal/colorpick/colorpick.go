// Package colorpick implements pixel color conversion,
// custom format template expansion, CSS/HEX/RGB color parsing, and Color Pin formatting.
package colorpick

import (
	"fmt"
	"image/color"
	"math"
	"strconv"
	"strings"
)

// FormatSpec defines a named color format template (e.g. "#HEX" -> "#%Rex%Grx%Blx").
type FormatSpec struct {
	Name     string `json:"name"`
	Template string `json:"template"`
	Enabled  bool   `json:"enabled"`
}

// DefaultFormats returns 6 built-in color formats (RGB and #HEX enabled by default).
func DefaultFormats() []FormatSpec {
	return []FormatSpec{
		{Name: "RGB", Template: "rgb(%Re, %Gr, %Bl)", Enabled: true},
		{Name: "BGR", Template: "bgr(%Bl, %Gr, %Re)", Enabled: false},
		{Name: "HEX", Template: "%Rex%Grx%Blx", Enabled: false},
		{Name: "#HEX", Template: "#%Rex%Grx%Blx", Enabled: true},
		{Name: "HSV", Template: "hsv(%Hu, %Sb%, %Va%)", Enabled: false},
		{Name: "HSL", Template: "hsl(%Hu, %Sl%, %Li%)", Enabled: false},
	}
}

// CopyEntry is one raw copy option displayed in a Color Pin context menu.
type CopyEntry struct {
	Label string
	Value string
}

// ColorPinCopyEntries returns 7 Color Pin right-click copy entries (raw values without prefixes).
func ColorPinCopyEntries(c color.NRGBA) []CopyEntry {
	h, sv, v := RGBToHSV(c.R, c.G, c.B)
	_, sl, l := RGBToHSL(c.R, c.G, c.B)
	cy, ma, ye, ke := RGBToCMYK255(c.R, c.G, c.B)

	rgbInt := fmt.Sprintf("%d,%d,%d", c.R, c.G, c.B)
	rgbFloat := fmt.Sprintf("%.3f,%.3f,%.3f", float64(c.R)/255.0, float64(c.G)/255.0, float64(c.B)/255.0)
	hsvStr := fmt.Sprintf("%d,%d,%d", int(math.Round(h)), int(math.Round(sv*100)), int(math.Round(v*100)))
	hslStr := fmt.Sprintf("%d,%d,%d", int(math.Round(h)), int(math.Round(sl*100)), int(math.Round(l*100)))
	cmykStr := fmt.Sprintf("%d,%d,%d,%d", cy, ma, ye, ke)
	hexNoHash := fmt.Sprintf("%02X%02X%02X", c.R, c.G, c.B)
	hexHash := "#" + hexNoHash

	return []CopyEntry{
		{Label: "RGB: " + rgbInt, Value: rgbInt},
		{Label: "RGB: " + rgbFloat, Value: rgbFloat},
		{Label: "HSV: " + hsvStr, Value: hsvStr},
		{Label: "HSL: " + hslStr, Value: hslStr},
		{Label: "CMYK: " + cmykStr, Value: cmykStr},
		{Label: "HEX: " + hexNoHash, Value: hexNoHash},
		{Label: "HEX: " + hexHash, Value: hexHash},
	}
}

// Format expands a color format template for color c.
// Supported tokens:
//   - %Re, %Gr, %Bl, %Al with optional suffix: b (0-255, default), x/X (2-digit hex), h/H (1-digit hex), f (0.50), F (.50)
//   - %Hu (0-360), %Sl (HSL sat 0-100), %Li (HSL light 0-100), %Sb (HSB/HSV sat 0-100), %Va (HSV value 0-100), %Na (CSS color name)
//   - Extended spaces: %Cy, %Ma, %Ye, %Ke (CMYK 0-100), %HsiI (HSI intensity 0-100),
//     %LabL, %LabA, %LabB (CIE Lab), %OkL, %OkA, %OkB (Oklab), %OklchL, %OklchC, %OklchH (Oklch), %XyzX, %XyzY, %XyzZ (XYZ).
//   - %% outputs a literal '%'.
const (
	hexUpperLUT = "0123456789ABCDEF"
	hexLowerLUT = "0123456789abcdef"
)

func Format(tmpl string, c color.NRGBA) string {
	switch tmpl {
	case "#%ReX%GrX%BlX":
		buf := [7]byte{'#', hexUpperLUT[c.R>>4], hexUpperLUT[c.R&15], hexUpperLUT[c.G>>4], hexUpperLUT[c.G&15], hexUpperLUT[c.B>>4], hexUpperLUT[c.B&15]}
		return string(buf[:])
	case "#%Rex%Grx%Blx":
		buf := [7]byte{'#', hexLowerLUT[c.R>>4], hexLowerLUT[c.R&15], hexLowerLUT[c.G>>4], hexLowerLUT[c.G&15], hexLowerLUT[c.B>>4], hexLowerLUT[c.B&15]}
		return string(buf[:])
	case "%ReX%GrX%BlX":
		buf := [6]byte{hexUpperLUT[c.R>>4], hexUpperLUT[c.R&15], hexUpperLUT[c.G>>4], hexUpperLUT[c.G&15], hexUpperLUT[c.B>>4], hexUpperLUT[c.B&15]}
		return string(buf[:])
	case "%Rex%Grx%Blx":
		buf := [6]byte{hexLowerLUT[c.R>>4], hexLowerLUT[c.R&15], hexLowerLUT[c.G>>4], hexLowerLUT[c.G&15], hexLowerLUT[c.B>>4], hexLowerLUT[c.B&15]}
		return string(buf[:])
	case "#%ReX%GrX%BlX%AlX":
		buf := [9]byte{'#', hexUpperLUT[c.R>>4], hexUpperLUT[c.R&15], hexUpperLUT[c.G>>4], hexUpperLUT[c.G&15], hexUpperLUT[c.B>>4], hexUpperLUT[c.B&15], hexUpperLUT[c.A>>4], hexUpperLUT[c.A&15]}
		return string(buf[:])
	case "#%Rex%Grx%Blx%Alx":
		buf := [9]byte{'#', hexLowerLUT[c.R>>4], hexLowerLUT[c.R&15], hexLowerLUT[c.G>>4], hexLowerLUT[c.G&15], hexLowerLUT[c.B>>4], hexLowerLUT[c.B&15], hexLowerLUT[c.A>>4], hexLowerLUT[c.A&15]}
		return string(buf[:])
	}
	var (
		hasHSV, hasHSL, hasCMYK, hasHSI, hasXYZ, hasLab, hasOklab bool
		h, sv, v                                                  float64
		sl, l                                                     float64
		cy, ma, ye, ke                                            float64
		hsiI                                                      float64
		xx, yy, zz                                                float64
		labL, labA, labB                                          float64
		okL, okA, okB, okC, okH                                   float64
	)
	ensureHSV := func() {
		if !hasHSV {
			h, sv, v = RGBToHSV(c.R, c.G, c.B)
			hasHSV = true
		}
	}
	ensureHSL := func() {
		if !hasHSL {
			var hh float64
			hh, sl, l = RGBToHSL(c.R, c.G, c.B)
			if !hasHSV {
				h = hh
			}
			hasHSL = true
		}
	}
	ensureCMYK := func() {
		if !hasCMYK {
			cy, ma, ye, ke = RGBToCMYK(c.R, c.G, c.B)
			hasCMYK = true
		}
	}
	ensureHSI := func() {
		if !hasHSI {
			hsiI = (float64(c.R) + float64(c.G) + float64(c.B)) / (3.0 * 255.0)
			hasHSI = true
		}
	}
	ensureXYZ := func() {
		if !hasXYZ {
			xx, yy, zz = RGBToXYZ(c.R, c.G, c.B)
			hasXYZ = true
		}
	}
	ensureLab := func() {
		if !hasLab {
			ensureXYZ()
			labL, labA, labB = XYZToLab(xx, yy, zz)
			hasLab = true
		}
	}
	ensureOklab := func() {
		if !hasOklab {
			okL, okA, okB = RGBToOklab(c.R, c.G, c.B)
			okC = math.Hypot(okA, okB)
			okH = math.Atan2(okB, okA) * 180.0 / math.Pi
			if okH < 0 {
				okH += 360.0
			}
			hasOklab = true
		}
	}

	var b strings.Builder
	b.Grow(len(tmpl) + 8)
	var numBuf [24]byte
	writeInt := func(n int) {
		s := strconv.AppendInt(numBuf[:0], int64(n), 10)
		b.Write(s)
	}

	for i := 0; i < len(tmpl); {
		if tmpl[i] != '%' {
			b.WriteByte(tmpl[i])
			i++
			continue
		}
		if i+1 < len(tmpl) && tmpl[i+1] == '%' {
			b.WriteByte('%')
			i += 2
			continue
		}
		rem := tmpl[i+1:]

		if len(rem) >= 2 {
			tok := rem[:2]
			var ch byte
			matched := true
			switch tok {
			case "Re":
				ch = c.R
			case "Gr":
				ch = c.G
			case "Bl":
				ch = c.B
			case "Al":
				ch = c.A
			default:
				matched = false
			}
			if matched {
				advance := 3
				var suf byte
				if len(rem) >= 3 && isChannelSuffix(rem[2]) {
					suf = rem[2]
					advance = 4
				}
				writeChannel(&b, ch, suf, numBuf[:0])
				i += advance
				continue
			}
		}

		consumed := 0
		switch {
		case strings.HasPrefix(rem, "OklchL"):
			ensureOklab()
			b.Write(strconv.AppendFloat(numBuf[:0], okL, 'f', 3, 64))
			consumed = 6
		case strings.HasPrefix(rem, "OklchC"):
			ensureOklab()
			b.Write(strconv.AppendFloat(numBuf[:0], okC, 'f', 3, 64))
			consumed = 6
		case strings.HasPrefix(rem, "OklchH"):
			ensureOklab()
			b.Write(strconv.AppendFloat(numBuf[:0], okH, 'f', 1, 64))
			consumed = 6
		case strings.HasPrefix(rem, "LabL"):
			ensureLab()
			b.Write(strconv.AppendFloat(numBuf[:0], labL, 'f', 1, 64))
			consumed = 4
		case strings.HasPrefix(rem, "LabA"):
			ensureLab()
			b.Write(strconv.AppendFloat(numBuf[:0], labA, 'f', 1, 64))
			consumed = 4
		case strings.HasPrefix(rem, "LabB"):
			ensureLab()
			b.Write(strconv.AppendFloat(numBuf[:0], labB, 'f', 1, 64))
			consumed = 4
		case strings.HasPrefix(rem, "HsiI"):
			ensureHSI()
			writeInt(int(math.Round(hsiI * 100)))
			consumed = 4
		case strings.HasPrefix(rem, "XyzX"):
			ensureXYZ()
			b.Write(strconv.AppendFloat(numBuf[:0], xx*100, 'f', 2, 64))
			consumed = 4
		case strings.HasPrefix(rem, "XyzY"):
			ensureXYZ()
			b.Write(strconv.AppendFloat(numBuf[:0], yy*100, 'f', 2, 64))
			consumed = 4
		case strings.HasPrefix(rem, "XyzZ"):
			ensureXYZ()
			b.Write(strconv.AppendFloat(numBuf[:0], zz*100, 'f', 2, 64))
			consumed = 4
		case strings.HasPrefix(rem, "OkL"):
			ensureOklab()
			b.Write(strconv.AppendFloat(numBuf[:0], okL, 'f', 3, 64))
			consumed = 3
		case strings.HasPrefix(rem, "OkA"):
			ensureOklab()
			b.Write(strconv.AppendFloat(numBuf[:0], okA, 'f', 3, 64))
			consumed = 3
		case strings.HasPrefix(rem, "OkB"):
			ensureOklab()
			b.Write(strconv.AppendFloat(numBuf[:0], okB, 'f', 3, 64))
			consumed = 3
		case strings.HasPrefix(rem, "Hu"):
			ensureHSV()
			writeInt(int(math.Round(h)))
			consumed = 2
		case strings.HasPrefix(rem, "Sl"):
			ensureHSL()
			writeInt(int(math.Round(sl * 100)))
			consumed = 2
		case strings.HasPrefix(rem, "Li"):
			ensureHSL()
			writeInt(int(math.Round(l * 100)))
			consumed = 2
		case strings.HasPrefix(rem, "Sb"):
			ensureHSV()
			writeInt(int(math.Round(sv * 100)))
			consumed = 2
		case strings.HasPrefix(rem, "Va"):
			ensureHSV()
			writeInt(int(math.Round(v * 100)))
			consumed = 2
		case strings.HasPrefix(rem, "Na"):
			b.WriteString(NearestCSSName(c.R, c.G, c.B))
			consumed = 2
		case strings.HasPrefix(rem, "Cy"):
			ensureCMYK()
			writeInt(int(math.Round(cy * 100)))
			consumed = 2
		case strings.HasPrefix(rem, "Ma"):
			ensureCMYK()
			writeInt(int(math.Round(ma * 100)))
			consumed = 2
		case strings.HasPrefix(rem, "Ye"):
			ensureCMYK()
			writeInt(int(math.Round(ye * 100)))
			consumed = 2
		case strings.HasPrefix(rem, "Ke"):
			ensureCMYK()
			writeInt(int(math.Round(ke * 100)))
			consumed = 2
		}
		if consumed > 0 {
			i += 1 + consumed
			continue
		}

		b.WriteByte('%')
		i++
	}
	return b.String()
}

func isChannelSuffix(ch byte) bool {
	switch ch {
	case 'b', 'x', 'X', 'h', 'H', 'f', 'F':
		return true
	}
	return false
}

const (
	hexLowerDigits = "0123456789abcdef"
	hexUpperDigits = "0123456789ABCDEF"
)

func writeChannel(b *strings.Builder, v byte, suf byte, scratch []byte) {
	switch suf {
	case 'x':
		b.WriteByte(hexLowerDigits[v>>4])
		b.WriteByte(hexLowerDigits[v&0x0F])
	case 'X':
		b.WriteByte(hexUpperDigits[v>>4])
		b.WriteByte(hexUpperDigits[v&0x0F])
	case 'h':
		b.WriteByte(hexLowerDigits[v>>4])
	case 'H':
		b.WriteByte(hexUpperDigits[v>>4])
	case 'f':
		b.Write(strconv.AppendFloat(scratch, float64(v)/255.0, 'f', 3, 64))
	case 'F':
		buf := strconv.AppendFloat(scratch, float64(v)/255.0, 'f', 3, 64)
		if len(buf) > 1 && buf[0] == '0' {
			buf = buf[1:]
		}
		b.Write(buf)
	default:
		b.Write(strconv.AppendInt(scratch, int64(v), 10))
	}
}

// ParseColor parses supported clipboard color strings:
//   - HEX: #RGB, #RGBA, #RRGGBB, #RRGGBBAA
//   - CSS functions: rgb(...), rgba(...), hsl(...), hsla(...)
//   - CSS color names: red, skyblue, cornflowerblue,...
//   - Comma-separated channels: "4,133,247" or "4,133,247,128" (0..255)
func ParseColor(raw string) (color.NRGBA, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 64 {
		return color.NRGBA{}, false
	}
	lower := strings.ToLower(s)

	if strings.HasPrefix(lower, "#") {
		return parseHex(lower[1:])
	}
	if named, ok := cssNamedColors[lower]; ok {
		return named, true
	}
	if strings.HasPrefix(lower, "rgb(") && strings.HasSuffix(lower, ")") {
		return parseRGBFunc(lower[4:len(lower)-1], false)
	}
	if strings.HasPrefix(lower, "rgba(") && strings.HasSuffix(lower, ")") {
		return parseRGBFunc(lower[5:len(lower)-1], true)
	}
	if strings.HasPrefix(lower, "hsl(") && strings.HasSuffix(lower, ")") {
		return parseHSLFunc(lower[4:len(lower)-1], false)
	}
	if strings.HasPrefix(lower, "hsla(") && strings.HasSuffix(lower, ")") {
		return parseHSLFunc(lower[5:len(lower)-1], true)
	}
	if strings.Contains(s, ",") {
		return parseCommaRGB(s)
	}
	return color.NRGBA{}, false
}

func parseHex(h string) (color.NRGBA, bool) {
	switch len(h) {
	case 3, 4:
		r, ok1 := hexNibble(h[0])
		g, ok2 := hexNibble(h[1])
		b, ok3 := hexNibble(h[2])
		if !ok1 || !ok2 || !ok3 {
			return color.NRGBA{}, false
		}
		a := byte(0xFF)
		if len(h) == 4 {
			n, ok4 := hexNibble(h[3])
			if !ok4 {
				return color.NRGBA{}, false
			}
			a = n | (n << 4)
		}
		return color.NRGBA{R: r | (r << 4), G: g | (g << 4), B: b | (b << 4), A: a}, true
	case 6, 8:
		v, err := strconv.ParseUint(h, 16, 32)
		if err != nil {
			return color.NRGBA{}, false
		}
		if len(h) == 6 {
			return color.NRGBA{R: byte(v >> 16), G: byte(v >> 8), B: byte(v), A: 0xFF}, true
		}
		return color.NRGBA{R: byte(v >> 24), G: byte(v >> 16), B: byte(v >> 8), A: byte(v)}, true
	}
	return color.NRGBA{}, false
}

func hexNibble(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

func parseRGBFunc(inner string, allowAlpha bool) (color.NRGBA, bool) {
	parts := splitArgs(inner)
	if len(parts) < 3 || len(parts) > 4 || (!allowAlpha && len(parts) == 4) {
		return color.NRGBA{}, false
	}
	r, ok1 := parseByte255(parts[0])
	g, ok2 := parseByte255(parts[1])
	b, ok3 := parseByte255(parts[2])
	if !ok1 || !ok2 || !ok3 {
		return color.NRGBA{}, false
	}
	a := byte(255)
	if len(parts) == 4 {
		af, ok := parseAlpha(parts[3])
		if !ok {
			return color.NRGBA{}, false
		}
		a = af
	}
	return color.NRGBA{R: r, G: g, B: b, A: a}, true
}

func parseHSLFunc(inner string, allowAlpha bool) (color.NRGBA, bool) {
	parts := splitArgs(inner)
	if len(parts) < 3 || len(parts) > 4 || (!allowAlpha && len(parts) == 4) {
		return color.NRGBA{}, false
	}
	h, err1 := strconv.ParseFloat(strings.TrimSuffix(parts[0], "deg"), 64)
	s, ok2 := parsePercent(parts[1])
	l, ok3 := parsePercent(parts[2])
	if err1 != nil || !ok2 || !ok3 {
		return color.NRGBA{}, false
	}
	a := byte(255)
	if len(parts) == 4 {
		af, ok := parseAlpha(parts[3])
		if !ok {
			return color.NRGBA{}, false
		}
		a = af
	}
	r, g, b := HSLToRGB(h, s, l)
	return color.NRGBA{R: r, G: g, B: b, A: a}, true
}

func parseCommaRGB(s string) (color.NRGBA, bool) {
	parts := strings.Split(s, ",")
	if len(parts) != 3 && len(parts) != 4 {
		return color.NRGBA{}, false
	}
	vals := [4]byte{0, 0, 0, 255}
	for i, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil || n < 0 || n > 255 {
			return color.NRGBA{}, false
		}
		vals[i] = byte(n)
	}
	return color.NRGBA{R: vals[0], G: vals[1], B: vals[2], A: vals[3]}, true
}

func splitArgs(inner string) []string {
	inner = strings.ReplaceAll(inner, "/", " ")
	var raw []string
	if strings.Contains(inner, ",") {
		raw = strings.Split(inner, ",")
	} else {
		raw = strings.Fields(inner)
	}
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseByte255(s string) (byte, bool) {
	if strings.HasSuffix(s, "%") {
		p, ok := parsePercent(s)
		if !ok {
			return 0, false
		}
		return byte(math.Round(p * 255)), true
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v < 0 || v > 255 {
		return 0, false
	}
	return byte(math.Round(v)), true
}

func parsePercent(s string) (float64, bool) {
	if !strings.HasSuffix(s, "%") {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.TrimSuffix(s, "%"), 64)
	if err != nil || v < 0 || v > 100 {
		return 0, false
	}
	return v / 100.0, true
}

func parseAlpha(s string) (byte, bool) {
	if strings.HasSuffix(s, "%") {
		p, ok := parsePercent(s)
		if !ok {
			return 0, false
		}
		return byte(math.Round(p * 255)), true
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v < 0 {
		return 0, false
	}
	if v <= 1.0 {
		return byte(math.Round(v * 255)), true
	}
	if v <= 255 {
		return byte(math.Round(v)), true
	}
	return 0, false
}

// ---------- Color Space Conversions ----------

func RGBToHSV(r, g, b byte) (h, s, v float64) {
	rf, gf, bf := float64(r)/255, float64(g)/255, float64(b)/255
	mx := math.Max(rf, math.Max(gf, bf))
	mn := math.Min(rf, math.Min(gf, bf))
	d := mx - mn
	v = mx
	if mx > 0 {
		s = d / mx
	}
	if d > 0 {
		switch mx {
		case rf:
			h = math.Mod((gf-bf)/d, 6)
		case gf:
			h = (bf-rf)/d + 2
		default:
			h = (rf-gf)/d + 4
		}
		h *= 60
		if h < 0 {
			h += 360
		}
	}
	return h, s, v
}

func RGBToHSL(r, g, b byte) (h, s, l float64) {
	rf, gf, bf := float64(r)/255, float64(g)/255, float64(b)/255
	mx := math.Max(rf, math.Max(gf, bf))
	mn := math.Min(rf, math.Min(gf, bf))
	d := mx - mn
	l = (mx + mn) / 2
	if d > 0 {
		s = d / (1 - math.Abs(2*l-1))
		switch mx {
		case rf:
			h = math.Mod((gf-bf)/d, 6)
		case gf:
			h = (bf-rf)/d + 2
		default:
			h = (rf-gf)/d + 4
		}
		h *= 60
		if h < 0 {
			h += 360
		}
	}
	return h, s, l
}

func HSLToRGB(h, s, l float64) (byte, byte, byte) {
	h = math.Mod(h, 360)
	if h < 0 {
		h += 360
	}
	c := (1 - math.Abs(2*l-1)) * s
	x := c * (1 - math.Abs(math.Mod(h/60, 2)-1))
	m := l - c/2
	var r1, g1, b1 float64
	switch {
	case h < 60:
		r1, g1, b1 = c, x, 0
	case h < 120:
		r1, g1, b1 = x, c, 0
	case h < 180:
		r1, g1, b1 = 0, c, x
	case h < 240:
		r1, g1, b1 = 0, x, c
	case h < 300:
		r1, g1, b1 = x, 0, c
	default:
		r1, g1, b1 = c, 0, x
	}
	return byte(math.Round((r1 + m) * 255)), byte(math.Round((g1 + m) * 255)), byte(math.Round((b1 + m) * 255))
}

func RGBToCMYK(r, g, b byte) (c, m, y, k float64) {
	rf, gf, bf := float64(r)/255, float64(g)/255, float64(b)/255
	k = 1 - math.Max(rf, math.Max(gf, bf))
	if k >= 1 {
		return 0, 0, 0, 1
	}
	c = (1 - rf - k) / (1 - k)
	m = (1 - gf - k) / (1 - k)
	y = (1 - bf - k) / (1 - k)
	return c, m, y, k
}

// RGBToCMYK255 returns CMYK channels scaled to 0..255.
func RGBToCMYK255(r, g, b byte) (c, m, y, k int) {
	cf, mf, yf, kf := RGBToCMYK(r, g, b)
	return int(math.Round(cf * 255)), int(math.Round(mf * 255)), int(math.Round(yf * 255)), int(math.Round(kf * 255))
}



var srgbLinearLUT [256]float64

func srgbLinear(v byte) float64 {
	return srgbLinearLUT[v]
}

func RGBToXYZ(r, g, b byte) (x, y, z float64) {
	rl, gl, bl := srgbLinear(r), srgbLinear(g), srgbLinear(b)
	x = 0.4124564*rl + 0.3575761*gl + 0.1804375*bl
	y = 0.2126729*rl + 0.7151522*gl + 0.0721750*bl
	z = 0.0193339*rl + 0.1191920*gl + 0.9503041*bl
	return
}

func XYZToLab(x, y, z float64) (l, a, b float64) {
	f := func(t float64) float64 {
		if t > 0.008856 {
			return math.Cbrt(t)
		}
		return 7.787*t + 16.0/116.0
	}
	fx := f(x / 0.95047)
	fy := f(y / 1.00000)
	fz := f(z / 1.08883)
	l = 116*fy - 16
	a = 500 * (fx - fy)
	b = 200 * (fy - fz)
	return
}

func RGBToOklab(r, g, b byte) (l, a, okb float64) {
	rl, gl, bl := srgbLinear(r), srgbLinear(g), srgbLinear(b)
	l_ := math.Cbrt(0.4122214708*rl + 0.5363325363*gl + 0.0514459929*bl)
	m_ := math.Cbrt(0.2119034982*rl + 0.6806995451*gl + 0.1073969566*bl)
	s_ := math.Cbrt(0.0883024619*rl + 0.2817188376*gl + 0.6299787005*bl)
	l = 0.2104542553*l_ + 0.7936177850*m_ - 0.0040720468*s_
	a = 1.9779984951*l_ - 2.4285922050*m_ + 0.4505937099*s_
	okb = 0.0259040371*l_ + 0.7827717662*m_ - 0.8086757660*s_
	return
}

type cssColorEntry struct {
	r, g, b byte
	name    string
}

var cssColorSlice []cssColorEntry

type cssGridCell struct {
	off uint16
	n   uint8
}

var (
	cssGridCells [4096]cssGridCell
	cssGridData  []uint8
)

func init() {
	for i := 0; i < 256; i++ {
		f := float64(i) / 255.0
		if f <= 0.04045 {
			srgbLinearLUT[i] = f / 12.92
		} else {
			srgbLinearLUT[i] = math.Pow((f+0.055)/1.055, 2.4)
		}
	}
	cssColorSlice = make([]cssColorEntry, 0, len(cssNamedColors))
	for name, col := range cssNamedColors {
		cssColorSlice = append(cssColorSlice, cssColorEntry{r: col.R, g: col.G, b: col.B, name: name})
	}
	for i := 1; i < len(cssColorSlice); i++ {
		cur := cssColorSlice[i]
		j := i - 1
		for j >= 0 && cssColorSlice[j].name > cur.name {
			cssColorSlice[j+1] = cssColorSlice[j]
			j--
		}
		cssColorSlice[j+1] = cur
	}

	// Build exact 16x16x16 RGB spatial cell candidate index.
	// Proof of exactness: for every cell cube C = [r0,r1]x[g0,g1]x[b0,b1],
	// let U = min_k max_{p in C} d^2(p, k). Any color j with min_{p in C} d^2(p, j) > U
	// is strictly dominated on every point of C and can never be nearest (nor tie).
	// Candidates are stored in ascending cssColorSlice index order, preserving exact tie-breaking.
	cssGridData = make([]uint8, 0, 8192)
	for cr := 0; cr < 16; cr++ {
		r0, r1 := cr*16, cr*16+15
		for cg := 0; cg < 16; cg++ {
			g0, g1 := cg*16, cg*16+15
			for cb := 0; cb < 16; cb++ {
				b0, b1 := cb*16, cb*16+15
				minMaxD := math.MaxInt
				for k := range cssColorSlice {
					e := &cssColorSlice[k]
					dr := max(absIntDiff(int(e.r)-r0), absIntDiff(int(e.r)-r1))
					dg := max(absIntDiff(int(e.g)-g0), absIntDiff(int(e.g)-g1))
					db := max(absIntDiff(int(e.b)-b0), absIntDiff(int(e.b)-b1))
					if md := dr*dr + dg*dg + db*db; md < minMaxD {
						minMaxD = md
					}
				}
				off := uint16(len(cssGridData))
				for k := range cssColorSlice {
					e := &cssColorSlice[k]
					dr := clampBoxDist(int(e.r), r0, r1)
					dg := clampBoxDist(int(e.g), g0, g1)
					db := clampBoxDist(int(e.b), b0, b1)
					if dr*dr+dg*dg+db*db <= minMaxD {
						cssGridData = append(cssGridData, uint8(k))
					}
				}
				cssGridCells[(cr<<8)|(cg<<4)|cb] = cssGridCell{
					off: off,
					n:   uint8(len(cssGridData) - int(off)),
				}
			}
		}
	}
}

func absIntDiff(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func clampBoxDist(v, lo, hi int) int {
	if v < lo {
		return lo - v
	}
	if v > hi {
		return v - hi
	}
	return 0
}

// NearestCSSName returns the exact or closest CSS named color using an exact 16x16x16 RGB spatial index.
func NearestCSSName(r, g, b byte) string {
	cell := cssGridCells[(int(r>>4)<<8)|(int(g>>4)<<4)|int(b>>4)]
	if cell.n == 1 {
		return cssColorSlice[cssGridData[cell.off]].name
	}
	cands := cssGridData[cell.off : int(cell.off)+int(cell.n)]
	bestName := "black"
	bestDist := math.MaxInt
	ri, gi, bi := int(r), int(g), int(b)
	for _, idx := range cands {
		e := &cssColorSlice[idx]
		dr := ri - int(e.r)
		dg := gi - int(e.g)
		db := bi - int(e.b)
		d := dr*dr + dg*dg + db*db
		if d < bestDist {
			bestDist = d
			bestName = e.name
			if d == 0 {
				return bestName
			}
		}
	}
	return bestName
}

var cssNamedColors = map[string]color.NRGBA{
	"aliceblue": {240, 248, 255, 255}, "antiquewhite": {250, 235, 215, 255}, "aqua": {0, 255, 255, 255},
	"aquamarine": {127, 255, 212, 255}, "azure": {240, 255, 255, 255}, "beige": {245, 245, 220, 255},
	"bisque": {255, 228, 196, 255}, "black": {0, 0, 0, 255}, "blanchedalmond": {255, 235, 205, 255},
	"blue": {0, 0, 255, 255}, "blueviolet": {138, 43, 226, 255}, "brown": {165, 42, 42, 255},
	"burlywood": {222, 184, 135, 255}, "cadetblue": {95, 158, 160, 255}, "chartreuse": {127, 255, 0, 255},
	"chocolate": {210, 105, 30, 255}, "coral": {255, 127, 80, 255}, "cornflowerblue": {100, 149, 237, 255},
	"cornsilk": {255, 248, 220, 255}, "crimson": {220, 20, 60, 255}, "cyan": {0, 255, 255, 255},
	"darkblue": {0, 0, 139, 255}, "darkcyan": {0, 139, 139, 255}, "darkgoldenrod": {184, 134, 11, 255},
	"darkgray": {169, 169, 169, 255}, "darkgreen": {0, 100, 0, 255}, "darkkhaki": {189, 183, 107, 255},
	"darkmagenta": {139, 0, 139, 255}, "darkolivegreen": {85, 107, 47, 255}, "darkorange": {255, 140, 0, 255},
	"darkorchid": {153, 50, 204, 255}, "darkred": {139, 0, 0, 255}, "darksalmon": {233, 150, 122, 255},
	"darkseagreen": {143, 188, 143, 255}, "darkslateblue": {72, 61, 139, 255}, "darkslategray": {47, 79, 79, 255},
	"darkturquoise": {0, 206, 209, 255}, "darkviolet": {148, 0, 211, 255}, "deeppink": {255, 20, 147, 255},
	"deepskyblue": {0, 191, 255, 255}, "dimgray": {105, 105, 105, 255}, "dodgerblue": {30, 144, 255, 255},
	"firebrick": {178, 34, 34, 255}, "floralwhite": {255, 250, 240, 255}, "forestgreen": {34, 139, 34, 255},
	"fuchsia": {255, 0, 255, 255}, "gainsboro": {220, 220, 220, 255}, "ghostwhite": {248, 248, 255, 255},
	"gold": {255, 215, 0, 255}, "goldenrod": {218, 165, 32, 255}, "gray": {128, 128, 128, 255},
	"green": {0, 128, 0, 255}, "greenyellow": {173, 255, 47, 255}, "honeydew": {240, 255, 240, 255},
	"hotpink": {255, 105, 180, 255}, "indianred": {205, 92, 92, 255}, "indigo": {75, 0, 130, 255},
	"ivory": {255, 255, 240, 255}, "khaki": {240, 230, 140, 255}, "lavender": {230, 230, 250, 255},
	"lavenderblush": {255, 240, 245, 255}, "lawngreen": {124, 252, 0, 255}, "lemonchiffon": {255, 250, 205, 255},
	"lightblue": {173, 216, 230, 255}, "lightcoral": {240, 128, 128, 255}, "lightcyan": {224, 255, 255, 255},
	"lightgoldenrodyellow": {250, 250, 210, 255}, "lightgray": {211, 211, 211, 255}, "lightgreen": {144, 238, 144, 255},
	"lightpink": {255, 182, 193, 255}, "lightsalmon": {255, 160, 122, 255}, "lightseagreen": {32, 178, 170, 255},
	"lightskyblue": {135, 206, 250, 255}, "lightslategray": {119, 136, 153, 255}, "lightsteelblue": {176, 196, 222, 255},
	"lightyellow": {255, 255, 224, 255}, "lime": {0, 255, 0, 255}, "limegreen": {50, 205, 50, 255},
	"linen": {250, 240, 230, 255}, "magenta": {255, 0, 255, 255}, "maroon": {128, 0, 0, 255},
	"mediumaquamarine": {102, 205, 170, 255}, "mediumblue": {0, 0, 205, 255}, "mediumorchid": {186, 85, 211, 255},
	"mediumpurple": {147, 112, 219, 255}, "mediumseagreen": {60, 179, 113, 255}, "mediumslateblue": {123, 104, 238, 255},
	"mediumspringgreen": {0, 250, 154, 255}, "mediumturquoise": {72, 209, 204, 255}, "mediumvioletred": {199, 21, 133, 255},
	"midnightblue": {25, 25, 112, 255}, "mintcream": {245, 255, 250, 255}, "mistyrose": {255, 228, 225, 255},
	"moccasin": {255, 228, 181, 255}, "navajowhite": {255, 222, 173, 255}, "navy": {0, 0, 128, 255},
	"oldlace": {253, 245, 230, 255}, "olive": {128, 128, 0, 255}, "olivedrab": {107, 142, 35, 255},
	"orange": {255, 165, 0, 255}, "orangered": {255, 69, 0, 255}, "orchid": {218, 112, 214, 255},
	"palegoldenrod": {238, 232, 170, 255}, "palegreen": {152, 251, 152, 255}, "paleturquoise": {175, 238, 238, 255},
	"palevioletred": {219, 112, 147, 255}, "papayawhip": {255, 239, 213, 255}, "peachpuff": {255, 218, 185, 255},
	"peru": {205, 133, 63, 255}, "pink": {255, 192, 203, 255}, "plum": {221, 160, 221, 255},
	"powderblue": {176, 224, 230, 255}, "purple": {128, 0, 128, 255}, "rebeccapurple": {102, 51, 153, 255},
	"red": {255, 0, 0, 255}, "rosybrown": {188, 143, 143, 255}, "royalblue": {65, 105, 225, 255},
	"saddlebrown": {139, 69, 19, 255}, "salmon": {250, 128, 114, 255}, "sandybrown": {244, 164, 96, 255},
	"seagreen": {46, 139, 87, 255}, "seashell": {255, 245, 238, 255}, "sienna": {160, 82, 45, 255},
	"silver": {192, 192, 192, 255}, "skyblue": {135, 206, 235, 255}, "slateblue": {106, 90, 205, 255},
	"slategray": {112, 128, 144, 255}, "snow": {255, 250, 250, 255}, "springgreen": {0, 255, 127, 255},
	"steelblue": {70, 130, 180, 255}, "tan": {210, 180, 140, 255}, "teal": {0, 128, 128, 255},
	"thistle": {216, 191, 216, 255}, "tomato": {255, 99, 71, 255}, "turquoise": {64, 224, 208, 255},
	"violet": {238, 130, 238, 255}, "wheat": {245, 222, 179, 255}, "white": {255, 255, 255, 255},
	"whitesmoke": {245, 245, 245, 255}, "yellow": {255, 255, 0, 255}, "yellowgreen": {154, 205, 50, 255},
}
