package pin

import (
	"html"
	"math"
	"strconv"
	"strings"
)

// Colours a formatted text pin draws on: they match the page the native engine wraps the
// HTML in.
var (
	richTextBgDark  = rgba{0x20, 0x20, 0x20, 1}
	richTextBgLight = rgba{0xFF, 0xFF, 0xFF, 1}
)

// themeHTML adapts HTML copied from a page to a text pin of the dark or light theme. A
// browser copies a selection with the page's look inlined on every element: its background,
// its text colour and its web fonts. On a pin those draw a block of the page's background
// round the text, text the theme can't show, and fonts that aren't there. So, on each
// element:
//   - a grey background (the page's, a panel's) goes, and the pin's shows through; a
//     coloured one (a marker, a badge) stays, with text it can be read on;
//   - a text colour too faint on what it is drawn on is lightened on a dark pin, darkened
//     on a light one, keeping its hue, so grey stays grey and blue stays blue;
//   - a font family goes unless it is monospace, so code stays code.
//
// Style sheets in the HTML (Word and Excel copy theirs, with a class on each paragraph or
// cell) are adapted rule by rule the same way. Everything else, the structure and the rest
// of the styles, is left as it was.
func themeHTML(src string, dark bool) string {
	if !strings.Contains(src, "<") {
		return src
	}
	bg := richTextBgLight
	if dark {
		bg = richTextBgDark
	}
	var b strings.Builder
	b.Grow(len(src))
	for i := 0; i < len(src); {
		lt := strings.IndexByte(src[i:], '<')
		if lt < 0 {
			b.WriteString(src[i:])
			break
		}
		b.WriteString(src[i : i+lt])
		i += lt
		rest := src[i:]
		switch {
		case strings.HasPrefix(rest, "<!--"):
			end := strings.Index(rest[4:], "-->")
			if end < 0 {
				b.WriteString(rest)
				return b.String()
			}
			b.WriteString(rest[:end+7])
			i += end + 7
		case len(rest) > 1 && isTagStart(rest[1]):
			end := tagEnd(rest)
			if end < 0 {
				b.WriteString(rest)
				return b.String()
			}
			tag := rest[:end]
			b.WriteString(themeTag(tag, bg))
			i += end
			// The text of a script or a style sheet is not markup.
			if name := tagName(tag); name == "script" || name == "style" {
				close := strings.Index(strings.ToLower(src[i:]), "</"+name)
				if close < 0 {
					close = len(src) - i
				}
				if name == "style" {
					b.WriteString(themeStyleSheet(src[i:i+close], bg))
				} else {
					b.WriteString(src[i : i+close])
				}
				i += close
			}
		default:
			b.WriteByte('<')
			i++
		}
	}
	return b.String()
}

// themeStyleSheet adapts the declarations of each rule of a style sheet as themeStyle does
// an element's, keeping its selectors, at-rules and comments.
func themeStyleSheet(css string, page rgba) string {
	var b strings.Builder
	b.Grow(len(css))
	for i := 0; i < len(css); {
		c := css[i]
		switch {
		case c == '/' && strings.HasPrefix(css[i:], "/*"):
			end := strings.Index(css[i+2:], "*/")
			if end < 0 {
				b.WriteString(css[i:])
				return b.String()
			}
			b.WriteString(css[i : i+end+4])
			i += end + 4
		case c == '"' || c == '\'':
			end := strings.IndexByte(css[i+1:], c)
			if end < 0 {
				b.WriteString(css[i:])
				return b.String()
			}
			b.WriteString(css[i : i+end+2])
			i += end + 2
		case c == '{':
			end := blockEnd(css, i)
			body := css[i+1 : end]
			if hasBlock(body) {
				// @media and the like: rules inside rules.
				b.WriteByte('{')
				b.WriteString(themeStyleSheet(body, page))
			} else {
				b.WriteByte('{')
				b.WriteString(themeStyle(body, page))
			}
			if end < len(css) {
				b.WriteByte('}')
			}
			i = end + 1
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String()
}

// hasBlock reports whether css opens a block outside its strings and comments.
func hasBlock(css string) bool {
	var quote byte
	for i := 0; i < len(css); i++ {
		c := css[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '/' && strings.HasPrefix(css[i:], "/*"):
			end := strings.Index(css[i+2:], "*/")
			if end < 0 {
				return false
			}
			i += end + 3
		case c == '{':
			return true
		}
	}
	return false
}

// blockEnd returns the index of the '}' closing the block opened at css[open], or len(css).
func blockEnd(css string, open int) int {
	depth := 0
	var quote byte
	for i := open; i < len(css); i++ {
		c := css[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '/' && strings.HasPrefix(css[i:], "/*"):
			if end := strings.Index(css[i+2:], "*/"); end >= 0 {
				i += end + 3
			} else {
				return len(css)
			}
		case c == '{':
			depth++
		case c == '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return len(css)
}

func isTagStart(c byte) bool {
	return c == '/' || c == '!' || c == '?' || (c|0x20 >= 'a' && c|0x20 <= 'z')
}

// tagEnd returns the length of the tag src starts with, through its '>', or -1.
func tagEnd(src string) int {
	var quote byte
	for i := 1; i < len(src); i++ {
		c := src[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '>':
			return i + 1
		}
	}
	return -1
}

// tagNameEnd returns where the name of tag ends.
func tagNameEnd(tag string) int {
	n := 1
	for n < len(tag) && !isSpace(tag[n]) && tag[n] != '/' && tag[n] != '>' {
		n++
	}
	return n
}

func tagName(tag string) string { return strings.ToLower(tag[1:tagNameEnd(tag)]) }

// themeTag rewrites the colour and font attributes of one start tag.
func themeTag(tag string, page rgba) string {
	if tag[1] == '/' || tag[1] == '!' || tag[1] == '?' {
		return tag
	}
	low := strings.ToLower(tag)
	if !strings.Contains(low, "style") && !strings.Contains(low, "color") {
		return tag
	}
	var b strings.Builder
	b.Grow(len(tag))
	i := tagNameEnd(tag)
	b.WriteString(tag[:i])
	for i < len(tag) {
		// Space and stray characters between attributes.
		j := i
		for j < len(tag) && !isAttrNameByte(tag[j]) {
			j++
		}
		b.WriteString(tag[i:j])
		i = j
		if i >= len(tag) {
			break
		}
		for j < len(tag) && isAttrNameByte(tag[j]) {
			j++
		}
		name := strings.ToLower(tag[i:j])
		// An optional value: = then quoted or bare.
		k := j
		for k < len(tag) && isSpace(tag[k]) {
			k++
		}
		raw, value, end := "", "", j
		if k < len(tag) && tag[k] == '=' {
			k++
			for k < len(tag) && isSpace(tag[k]) {
				k++
			}
			switch {
			case k < len(tag) && (tag[k] == '"' || tag[k] == '\''):
				q := strings.IndexByte(tag[k+1:], tag[k])
				if q < 0 {
					b.WriteString(tag[i:])
					return b.String()
				}
				raw, end = tag[k+1:k+1+q], k+2+q
			default:
				e := k
				for e < len(tag) && !isSpace(tag[e]) && tag[e] != '>' {
					e++
				}
				raw, end = tag[k:e], e
			}
			value = html.UnescapeString(raw)
		}
		switch name {
		case "style":
			if s := themeStyle(value, page); s != "" {
				b.WriteString(`style="`)
				b.WriteString(html.EscapeString(s))
				b.WriteByte('"')
			}
		case "bgcolor":
			if c, ok := parseCSSColor(value); !ok || !c.plain() {
				b.WriteString(tag[i:end])
			}
		case "color":
			if c, ok := parseCSSColor(value); ok {
				b.WriteString(`color="`)
				b.WriteString(readableOn(c, page).css())
				b.WriteByte('"')
			} else {
				b.WriteString(tag[i:end])
			}
		default:
			b.WriteString(tag[i:end])
		}
		i = end
	}
	return b.String()
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }

func isAttrNameByte(c byte) bool {
	return !isSpace(c) && c != '/' && c != '>' && c != '=' && c != '"' && c != '\''
}

// themeStyle rewrites one style attribute, returning "" when nothing is left of it.
func themeStyle(style string, page rgba) string {
	decls := splitCSS(style, ';')
	type decl struct{ prop, value, important string }
	out := make([]decl, 0, len(decls))
	under := page // what the element's text is drawn on
	for _, d := range decls {
		prop, value, ok := strings.Cut(d, ":")
		if !ok {
			continue
		}
		prop = strings.ToLower(strings.TrimSpace(prop))
		value = strings.TrimSpace(value)
		important := ""
		if v, ok := cutSuffixFold(value, "!important"); ok {
			value, important = strings.TrimSpace(v), " !important"
		}
		switch prop {
		case "background", "background-color":
			c, ok := backgroundColor(value, prop == "background")
			if ok && c.plain() {
				continue
			}
			if ok {
				under = c.over(page)
			}
		case "font-family":
			if !monospace(value) {
				continue
			}
		}
		out = append(out, decl{prop, value, important})
	}
	hasColor := false
	for i := range out {
		switch out[i].prop {
		case "color", "-webkit-text-fill-color":
			hasColor = true
			if c, ok := parseCSSColor(out[i].value); ok {
				out[i].value = readableOn(c.over(under), under).css()
			}
		}
	}
	// On a background of its own, text left in the theme's colour may not show: give it
	// one that does.
	if !hasColor && under != page {
		fg := rgba{0xF3, 0xF3, 0xF3, 1}
		if page.light() {
			fg = rgba{0x1B, 0x1B, 0x1B, 1}
		}
		if contrast(fg, under) < 4.5 {
			fg = readableOn(fg, under)
			out = append(out, decl{"color", fg.css(), ""})
		}
	}
	var b strings.Builder
	for i, d := range out {
		if i > 0 {
			b.WriteString("; ")
		}
		b.WriteString(d.prop)
		b.WriteString(": ")
		b.WriteString(d.value)
		b.WriteString(d.important)
	}
	return b.String()
}

func cutSuffixFold(s, suffix string) (string, bool) {
	if len(s) >= len(suffix) && strings.EqualFold(s[len(s)-len(suffix):], suffix) {
		return s[:len(s)-len(suffix)], true
	}
	return s, false
}

// splitCSS splits s at sep outside quotes and brackets.
func splitCSS(s string, sep byte) []string {
	var parts []string
	depth, start := 0, 0
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			depth = max(0, depth-1)
		case c == sep && depth == 0:
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	return append(parts, s[start:])
}

// backgroundColor returns the colour a background declaration paints, ok false when it
// paints something else too (an image, a gradient) or a colour this can't read.
func backgroundColor(value string, shorthand bool) (rgba, bool) {
	if !shorthand {
		return parseCSSColor(value)
	}
	low := strings.ToLower(value)
	if strings.Contains(low, "url(") || strings.Contains(low, "gradient(") || strings.Contains(low, "image(") {
		return rgba{}, false
	}
	for _, tok := range splitCSS(strings.TrimSpace(value), ' ') {
		if c, ok := parseCSSColor(tok); ok {
			return c, true
		}
	}
	// No colour: transparent.
	return rgba{}, true
}

func monospace(family string) bool {
	f := strings.ToLower(family)
	for _, m := range []string{"mono", "consolas", "courier", "menlo", "monaco", "code", "fixed"} {
		if strings.Contains(f, m) {
			return true
		}
	}
	return false
}

// rgba is a colour in 0–255 channels and a 0–1 alpha.
type rgba struct {
	r, g, b float64
	a       float64
}

// plain reports whether c is a background to drop: nearly transparent, or grey (white,
// black and the near-white and near-black of panels).
func (c rgba) plain() bool {
	return c.a < 0.1 || (max(c.r, c.g, c.b)-min(c.r, c.g, c.b))*c.a < 24
}

func (c rgba) over(under rgba) rgba {
	if c.a >= 1 {
		return c
	}
	return rgba{
		c.r*c.a + under.r*(1-c.a),
		c.g*c.a + under.g*(1-c.a),
		c.b*c.a + under.b*(1-c.a),
		1,
	}
}

func (c rgba) css() string {
	return "rgb(" + strconv.Itoa(int(math.Round(c.r))) + ", " + strconv.Itoa(int(math.Round(c.g))) + ", " + strconv.Itoa(int(math.Round(c.b))) + ")"
}

func (c rgba) luminance() float64 {
	lin := func(v float64) float64 {
		v /= 255
		if v <= 0.04045 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.r) + 0.7152*lin(c.g) + 0.0722*lin(c.b)
}

func (c rgba) light() bool { return c.luminance() > 0.18 }

// contrast is the WCAG contrast ratio of a and b, from 1 to 21.
func contrast(a, b rgba) float64 {
	la, lb := a.luminance(), b.luminance()
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// readableOn returns c as is when it reads on bg, and otherwise with its lightness
// mirrored and then pushed away from bg's until it does, keeping its hue and saturation.
func readableOn(c, bg rgba) rgba {
	const enough = 4.5
	if contrast(c, bg) >= enough {
		return c
	}
	h, s, l := c.hsl()
	up := !bg.light()
	if up {
		l = max(l, 1-l)
	} else {
		l = min(l, 1-l)
	}
	for range 20 {
		out := hslColor(h, s, l)
		if contrast(out, bg) >= enough {
			return out
		}
		if up {
			l = min(1, l+0.05)
		} else {
			l = max(0, l-0.05)
		}
	}
	return hslColor(h, s, l)
}

func (c rgba) hsl() (h, s, l float64) {
	r, g, b := c.r/255, c.g/255, c.b/255
	hi, lo := max(r, g, b), min(r, g, b)
	l = (hi + lo) / 2
	if hi == lo {
		return 0, 0, l
	}
	d := hi - lo
	if l > 0.5 {
		s = d / (2 - hi - lo)
	} else {
		s = d / (hi + lo)
	}
	switch hi {
	case r:
		h = (g - b) / d
		if g < b {
			h += 6
		}
	case g:
		h = (b-r)/d + 2
	default:
		h = (r-g)/d + 4
	}
	return h / 6, s, l
}

func hslColor(h, s, l float64) rgba {
	if s == 0 {
		return rgba{l * 255, l * 255, l * 255, 1}
	}
	q := l * (1 + s)
	if l >= 0.5 {
		q = l + s - l*s
	}
	p := 2*l - q
	ch := func(t float64) float64 {
		t -= math.Floor(t)
		switch {
		case t < 1.0/6:
			return p + (q-p)*6*t
		case t < 0.5:
			return q
		case t < 2.0/3:
			return p + (q-p)*(2.0/3-t)*6
		}
		return p
	}
	return rgba{ch(h+1.0/3) * 255, ch(h) * 255, ch(h-1.0/3) * 255, 1}
}

var namedColors = map[string]rgba{
	"transparent": {0, 0, 0, 0},
	// System colours, which Word and Excel write: as on a default light Windows.
	"windowtext": {0, 0, 0, 1},
	"window":     {255, 255, 255, 1},
	"canvastext": {0, 0, 0, 1},
	"canvas":     {255, 255, 255, 1},
	"buttontext": {0, 0, 0, 1},
	"buttonface": {240, 240, 240, 1},
	"black":      {0, 0, 0, 1},
	"white":      {255, 255, 255, 1},
	"gray":       {128, 128, 128, 1},
	"grey":       {128, 128, 128, 1},
	"silver":     {192, 192, 192, 1},
	"lightgray":  {211, 211, 211, 1},
	"lightgrey":  {211, 211, 211, 1},
	"darkgray":   {169, 169, 169, 1},
	"darkgrey":   {169, 169, 169, 1},
	"dimgray":    {105, 105, 105, 1},
	"dimgrey":    {105, 105, 105, 1},
	"whitesmoke": {245, 245, 245, 1},
	"gainsboro":  {220, 220, 220, 1},
	"red":        {255, 0, 0, 1},
	"maroon":     {128, 0, 0, 1},
	"orange":     {255, 165, 0, 1},
	"yellow":     {255, 255, 0, 1},
	"olive":      {128, 128, 0, 1},
	"lime":       {0, 255, 0, 1},
	"green":      {0, 128, 0, 1},
	"aqua":       {0, 255, 255, 1},
	"cyan":       {0, 255, 255, 1},
	"teal":       {0, 128, 128, 1},
	"blue":       {0, 0, 255, 1},
	"navy":       {0, 0, 128, 1},
	"fuchsia":    {255, 0, 255, 1},
	"magenta":    {255, 0, 255, 1},
	"purple":     {128, 0, 128, 1},
}

// parseCSSColor reads a hex, rgb(), hsl() or basic named colour.
func parseCSSColor(s string) (rgba, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if c, ok := namedColors[s]; ok {
		return c, true
	}
	if hex, ok := strings.CutPrefix(s, "#"); ok {
		return parseHexColor(hex)
	}
	fn, args, ok := strings.Cut(s, "(")
	if !ok || !strings.HasSuffix(args, ")") {
		return rgba{}, false
	}
	args = strings.TrimSuffix(args, ")")
	// rgb(1, 2, 3), rgb(1 2 3 / 50%) and the same with an alpha.
	args = strings.NewReplacer(",", " ", "/", " ").Replace(args)
	f := strings.Fields(args)
	if len(f) != 3 && len(f) != 4 {
		return rgba{}, false
	}
	alpha := 1.0
	if len(f) == 4 {
		a, ok := cssNumber(f[3], 1)
		if !ok {
			return rgba{}, false
		}
		alpha = min(1, max(0, a))
	}
	switch fn {
	case "rgb", "rgba":
		var v [3]float64
		for i := range 3 {
			n, ok := cssNumber(f[i], 255)
			if !ok {
				return rgba{}, false
			}
			v[i] = min(255, max(0, n))
		}
		return rgba{v[0], v[1], v[2], alpha}, true
	case "hsl", "hsla":
		h, ok1 := strconv.ParseFloat(strings.TrimSuffix(f[0], "deg"), 64)
		sat, ok2 := cssNumber(f[1], 1)
		lig, ok3 := cssNumber(f[2], 1)
		if ok1 != nil || !ok2 || !ok3 {
			return rgba{}, false
		}
		c := hslColor(h/360, min(1, max(0, sat)), min(1, max(0, lig)))
		c.a = alpha
		return c, true
	}
	return rgba{}, false
}

// cssNumber reads a number, or a percentage of full.
func cssNumber(s string, full float64) (float64, bool) {
	if p, ok := strings.CutSuffix(s, "%"); ok {
		v, err := strconv.ParseFloat(p, 64)
		return v / 100 * full, err == nil
	}
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil
}

func parseHexColor(h string) (rgba, bool) {
	var v []uint64
	switch len(h) {
	case 3, 4:
		for i := range len(h) {
			n, err := strconv.ParseUint(h[i:i+1], 16, 8)
			if err != nil {
				return rgba{}, false
			}
			v = append(v, n*17)
		}
	case 6, 8:
		for i := 0; i < len(h); i += 2 {
			n, err := strconv.ParseUint(h[i:i+2], 16, 8)
			if err != nil {
				return rgba{}, false
			}
			v = append(v, n)
		}
	default:
		return rgba{}, false
	}
	c := rgba{float64(v[0]), float64(v[1]), float64(v[2]), 1}
	if len(v) == 4 {
		c.a = float64(v[3]) / 255
	}
	return c, true
}
