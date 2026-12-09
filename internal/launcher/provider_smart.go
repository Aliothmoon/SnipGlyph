package launcher

import (
	"context"
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// SmartProvider automatically recognizes math expressions, Unix timestamps,
// CSS/HEX colors, unit/base conversions, URLs, and direct filesystem paths
// with zero prefix required.
type SmartProvider struct {
	OpenURL  func(u string)
	OpenPath func(p string)
}

func NewSmartProvider(openURL, openPath func(string)) *SmartProvider {
	return &SmartProvider{OpenURL: openURL, OpenPath: openPath}
}

func (p *SmartProvider) ID() string { return ProviderSmart }

var (
	reHexColor = regexp.MustCompile(`^#([0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`)
	reRGBColor = regexp.MustCompile(`(?i)^rgb\(\s*(\d{1,3})\s*,\s*(\d{1,3})\s*,\s*(\d{1,3})\s*\)$`)
	reHSLColor = regexp.MustCompile(`(?i)^hsl\(\s*(\d{1,3})\s*,\s*(\d{1,3})%?\s*,\s*(\d{1,3})%?\s*\)$`)
	reUnitConv = regexp.MustCompile(`(?i)^([+-]?\d+(?:\.\d+)?)\s*([a-zA-Z]+)\s+(?:to|in|=)\s+([a-zA-Z]+)$`)
	reBaseConv = regexp.MustCompile(`(?i)^(0x[0-9a-f]+|0b[01]+|0o[0-7]+|\d+)\s+(?:to|in)\s+(hex|dec|bin|oct)$`)
	reUnixTs   = regexp.MustCompile(`^\d{10}(\d{3})?$`)
)

func (p *SmartProvider) Query(_ context.Context, raw string, mode Mode) []Item {
	if mode != ModeAll {
		return nil
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	var items []Item

	// 1. Direct URL
	sl := strings.ToLower(s)
	if strings.HasPrefix(sl, "https://") || strings.HasPrefix(sl, "http://") {
		u := s
		items = append(items, Item{
			Key:        "smart:url:" + u,
			ProviderID: ProviderSmart,
			Title:      "打开网址 " + u,
			Subtitle:   "",
			Badge:      "网址",
			IconKind:   IconWeb,
			Score:      1150,
			CopyText:   u,
			Primary: func() ActionResult {
				if p.OpenURL != nil {
					p.OpenURL(u)
				}
				return ActionResult{Hide: true}
			},
		})
		return items
	}

	// 2. Direct filesystem path (C:\..., %APPDATA%...), skipping UNC & remote network drives so UI never stalls
	if (len(s) >= 3 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':' && (s[2] == '\\' || s[2] == '/')) ||
		(strings.HasPrefix(s, "%") && strings.Count(s, "%") >= 2) {
		expanded := expandWinEnv(s)
		if isSafeLocalPath(expanded) {
			if st, err := os.Stat(expanded); err == nil {
			kind := IconFile
			badge := "打开文件"
			if st.IsDir() {
				kind = IconFolder
				badge = "打开目录"
			}
			target := expanded
			items = append(items, Item{
				Key:          "smart:path:" + strings.ToLower(target),
				ProviderID:   ProviderSmart,
				Title:        target,
				Subtitle:     "",
				Badge:        badge,
				IconKind:     kind,
				IconPath:     target,
				Score:        1150,
				CopyText:     target,
				CopyFilePath: target,
				Primary: func() ActionResult {
					if p.OpenPath != nil {
						p.OpenPath(target)
					}
					return ActionResult{Hide: true}
				},
			})
				return items
			}
		}
	}

	// 3. Color preview & converter
	if r, g, b, ok := parseColor(s); ok {
		hexStr := fmt.Sprintf("#%02X%02X%02X", r, g, b)
		rgbStr := fmt.Sprintf("rgb(%d, %d, %d)", r, g, b)
		h, sat, l := rgbToHSL(r, g, b)
		hslStr := fmt.Sprintf("hsl(%d, %d%%, %d%%)", h, sat, l)
		items = append(items, Item{
			Key:         "smart:color:" + hexStr,
			ProviderID:  ProviderSmart,
			Title:       fmt.Sprintf("%s   ·   %s   ·   %s", hexStr, rgbStr, hslStr),
			Subtitle:    "HEX / RGB / HSL",
			Badge:       "颜色",
			IconKind:    IconColor,
			AccentColor: hexStr,
			Score:       1140,
			CopyText:    hexStr,
			Primary:     func() ActionResult { return ActionResult{Hide: true, CopyText: hexStr, Toast: "已复制 " + hexStr} },
			Secondary:   func() ActionResult { return ActionResult{Hide: true, CopyText: rgbStr, Toast: "已复制 " + rgbStr} },
			Actions: []Action{
				{ID: "hex", Label: "复制 HEX (" + hexStr + ")", Run: func() ActionResult { return ActionResult{Hide: true, CopyText: hexStr} }},
				{ID: "rgb", Label: "复制 RGB (" + rgbStr + ")", Run: func() ActionResult { return ActionResult{Hide: true, CopyText: rgbStr} }},
				{ID: "hsl", Label: "复制 HSL (" + hslStr + ")", Run: func() ActionResult { return ActionResult{Hide: true, CopyText: hslStr} }},
			},
			Preview: &Preview{
				Kind:     PreviewColor,
				Title:    hexStr,
				Subtitle: rgbStr + "  |  " + hslStr,
				ColorHex: hexStr,
			},
		})
		return items
	}

	// 4. Timestamp ("now" / "ts" or 10/13 digit Unix timestamp)
	if sl == "now" || sl == "ts" || sl == "time" || sl == "timestamp" {
		now := time.Now()
		sec := strconv.FormatInt(now.Unix(), 10)
		ms := strconv.FormatInt(now.UnixMilli(), 10)
		fmtLocal := now.Format("2006-01-02 15:04:05")
		items = append(items,
			Item{
				Key:        "smart:ts:sec",
				ProviderID: ProviderSmart,
				Title:      sec + "  (" + fmtLocal + ")",
				Subtitle:   "Unix 时间戳（秒）",
				Badge:      "时间",
				IconKind:   IconClock,
				Score:      1120,
				CopyText:   sec,
				Primary: func() ActionResult {
					return ActionResult{Hide: true, CopyText: sec, Toast: "已复制时间戳 " + sec}
				},
				Secondary: func() ActionResult {
					return ActionResult{Hide: true, CopyText: ms, Toast: "已复制毫秒时间戳 " + ms}
				},
			},
			Item{
				Key:        "smart:ts:ms",
				ProviderID: ProviderSmart,
				Title:      ms,
				Subtitle:   "Unix 时间戳（毫秒）",
				Badge:      "时间",
				IconKind:   IconClock,
				Score:      1090,
				CopyText:   ms,
				Primary:    func() ActionResult { return ActionResult{Hide: true, CopyText: ms, Toast: "已复制 " + ms} },
			},
		)
		return items
	}
	if reUnixTs.MatchString(s) {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			var tm time.Time
			if len(s) == 13 {
				tm = time.UnixMilli(n)
			} else {
				tm = time.Unix(n, 0)
			}
			localStr := tm.Local().Format("2006-01-02 15:04:05")
			utcStr := tm.UTC().Format(time.RFC3339)
			items = append(items, Item{
				Key:        "smart:ts:decode",
				ProviderID: ProviderSmart,
				Title:      localStr,
				Subtitle:   fmt.Sprintf("UTC %s", utcStr),
				Badge:      "时间戳",
				IconKind:   IconClock,
				Score:      1130,
				CopyText:   localStr,
				Primary: func() ActionResult {
					return ActionResult{Hide: true, CopyText: localStr, Toast: "已复制 " + localStr}
				},
				Secondary: func() ActionResult { return ActionResult{Hide: true, CopyText: utcStr, Toast: "已复制 " + utcStr} },
			})
		}
	}

	// 5. Base conversion (`255 to hex`, `0xff to dec`, full uint64 range)
	if m := reBaseConv.FindStringSubmatch(s); m != nil {
		if val, err := strconv.ParseUint(m[1], 0, 64); err == nil {
			var out string
			switch strings.ToLower(m[2]) {
			case "hex":
				out = fmt.Sprintf("0x%X", val)
			case "bin":
				out = fmt.Sprintf("0b%b", val)
			case "oct":
				out = fmt.Sprintf("0o%o", val)
			default:
				out = strconv.FormatUint(val, 10)
			}
			items = append(items, Item{
				Key:        "smart:base",
				ProviderID: ProviderSmart,
				Title:      out,
				Subtitle:   fmt.Sprintf("%s → %s", m[1], strings.ToUpper(m[2])),
				Badge:      "进制",
				IconKind:   IconCalc,
				Score:      1130,
				CopyText:   out,
				Primary:    func() ActionResult { return ActionResult{Hide: true, CopyText: out, Toast: "已复制 " + out} },
			})
			return items
		}
	}

	// 6. Unit conversion (`128mb to kb`, `100km to mi`, `37c to f`)
	if m := reUnitConv.FindStringSubmatch(s); m != nil {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			if out, ok := convertUnit(v, strings.ToLower(m[2]), strings.ToLower(m[3])); ok {
				items = append(items, Item{
					Key:        "smart:unit",
					ProviderID: ProviderSmart,
					Title:      out,
					Subtitle:   fmt.Sprintf("%s %s → %s", m[1], m[2], m[3]),
					Badge:      "换算",
					IconKind:   IconCalc,
					Score:      1130,
					CopyText:   out,
					Primary:    func() ActionResult { return ActionResult{Hide: true, CopyText: out, Toast: "已复制 " + out} },
				})
				return items
			}
		}
	}

	// 7. Instant Math Calculator (`=128*64` or `128*64` or `0x1f4`)
	expr := strings.TrimSpace(strings.TrimPrefix(s, "="))
	if looksLikeMath(s, expr) {
		if val, ok := evalMath(expr); ok && !math.IsNaN(val) && !math.IsInf(val, 0) {
			formatted := formatNumber(val)
			sub := fmt.Sprintf("= %s · 回车复制结果", formatted)
			if val == math.Trunc(val) && val >= 0 && val <= 1<<52 {
				iv := uint64(val)
				sub = fmt.Sprintf("HEX: 0x%X  |  BIN: 0b%b  · 回车复制", iv, iv)
			}
			items = append(items, Item{
				Key:        "smart:calc",
				ProviderID: ProviderSmart,
				Title:      formatted,
				Subtitle:   sub,
				Badge:      "计算",
				IconKind:   IconCalc,
				Score:      1140,
				CopyText:   formatted,
				Primary: func() ActionResult {
					return ActionResult{Hide: true, CopyText: formatted, Toast: "已复制 " + formatted}
				},
			})
		}
	}

	return items
}

func expandWinEnv(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '%' {
			end := strings.IndexByte(s[i+1:], '%')
			if end > 0 {
				name := s[i+1 : i+1+end]
				if val := os.Getenv(name); val != "" {
					out.WriteString(val)
					i += end + 2
					continue
				}
			}
		}
		out.WriteByte(s[i])
		i++
	}
	return out.String()
}

func parseColor(s string) (r, g, b uint8, ok bool) {
	if m := reHexColor.FindStringSubmatch(s); m != nil {
		h := m[1]
		if len(h) == 3 {
			h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
		}
		v, err := strconv.ParseUint(h, 16, 32)
		if err != nil {
			return 0, 0, 0, false
		}
		return uint8(v >> 16), uint8(v >> 8), uint8(v), true
	}
	if m := reRGBColor.FindStringSubmatch(s); m != nil {
		rv, _ := strconv.Atoi(m[1])
		gv, _ := strconv.Atoi(m[2])
		bv, _ := strconv.Atoi(m[3])
		if rv <= 255 && gv <= 255 && bv <= 255 {
			return uint8(rv), uint8(gv), uint8(bv), true
		}
	}
	if m := reHSLColor.FindStringSubmatch(s); m != nil {
		hv, _ := strconv.Atoi(m[1])
		sv, _ := strconv.Atoi(m[2])
		lv, _ := strconv.Atoi(m[3])
		if hv <= 360 && sv <= 100 && lv <= 100 {
			r, g, b = hslToRGB(float64(hv), float64(sv)/100.0, float64(lv)/100.0)
			return r, g, b, true
		}
	}
	return 0, 0, 0, false
}

func rgbToHSL(r, g, b uint8) (h, s, l int) {
	rf, gf, bf := float64(r)/255, float64(g)/255, float64(b)/255
	mx := math.Max(rf, math.Max(gf, bf))
	mn := math.Min(rf, math.Min(gf, bf))
	lf := (mx + mn) / 2
	var hf, sf float64
	if mx != mn {
		d := mx - mn
		if lf > 0.5 {
			sf = d / (2 - mx - mn)
		} else {
			sf = d / (mx + mn)
		}
		switch mx {
		case rf:
			hf = (gf - bf) / d
			if gf < bf {
				hf += 6
			}
		case gf:
			hf = (bf-rf)/d + 2
		case bf:
			hf = (rf-gf)/d + 4
		}
		hf *= 60
	}
	return int(math.Round(hf)), int(math.Round(sf * 100)), int(math.Round(lf * 100))
}

func hslToRGB(h, s, l float64) (uint8, uint8, uint8) {
	c := (1 - math.Abs(2*l-1)) * s
	x := c * (1 - math.Abs(math.Mod(h/60, 2)-1))
	m := l - c/2
	var rf, gf, bf float64
	switch {
	case h < 60:
		rf, gf, bf = c, x, 0
	case h < 120:
		rf, gf, bf = x, c, 0
	case h < 180:
		rf, gf, bf = 0, c, x
	case h < 240:
		rf, gf, bf = 0, x, c
	case h < 300:
		rf, gf, bf = x, 0, c
	default:
		rf, gf, bf = c, 0, x
	}
	return uint8(math.Round((rf + m) * 255)), uint8(math.Round((gf + m) * 255)), uint8(math.Round((bf + m) * 255))
}

func convertUnit(val float64, from, to string) (string, bool) {
	// Temperature (Celsius, Fahrenheit, Kelvin)
	isC := func(u string) bool { return u == "c" || u == "celsius" }
	isF := func(u string) bool { return u == "f" || u == "fahrenheit" }
	isK := func(u string) bool { return u == "k" || u == "kelvin" }
	switch {
	case isC(from) && isF(to):
		return formatNumber(val*9/5+32) + " °F", true
	case isF(from) && isC(to):
		return formatNumber((val-32)*5/9) + " °C", true
	case isC(from) && isK(to):
		return formatNumber(val+273.15) + " K", true
	case isK(from) && isC(to):
		return formatNumber(val-273.15) + " °C", true
	case isF(from) && isK(to):
		return formatNumber((val-32)*5/9+273.15) + " K", true
	case isK(from) && isF(to):
		return formatNumber((val-273.15)*9/5+32) + " °F", true
	}
	// Data size (binary IEC/Windows)
	bytesMap := map[string]float64{
		"b": 1, "byte": 1, "bytes": 1,
		"kb": 1024, "kib": 1024,
		"mb": 1024 * 1024, "mib": 1024 * 1024,
		"gb": 1024 * 1024 * 1024, "gib": 1024 * 1024 * 1024,
		"tb": 1024 * 1024 * 1024 * 1024, "tib": 1024 * 1024 * 1024 * 1024,
	}
	if fm, ok1 := bytesMap[from]; ok1 {
		if tm, ok2 := bytesMap[to]; ok2 {
			return formatNumber(val*fm/tm) + " " + strings.ToUpper(to), true
		}
	}
	// Length (meters base)
	lenMap := map[string]float64{
		"mm": 0.001, "cm": 0.01, "m": 1, "km": 1000,
		"in": 0.0254, "ft": 0.3048, "yd": 0.9144, "mi": 1609.344,
	}
	if fm, ok1 := lenMap[from]; ok1 {
		if tm, ok2 := lenMap[to]; ok2 {
			return formatNumber(val*fm/tm) + " " + to, true
		}
	}
	// Mass (grams base)
	massMap := map[string]float64{
		"mg": 0.001, "g": 1, "kg": 1000, "oz": 28.349523125, "lb": 453.59237,
	}
	if fm, ok1 := massMap[from]; ok1 {
		if tm, ok2 := massMap[to]; ok2 {
			return formatNumber(val*fm/tm) + " " + to, true
		}
	}
	return "", false
}

var (
	reDateLike   = regexp.MustCompile(`^\d{4}-\d{1,2}(?:-\d{1,2})?$`)
	reDashedCode = regexp.MustCompile(`^\d{2,4}(?:-\d{2,4}){2,}$`)
)

func looksLikeMath(raw, expr string) bool {
	if expr == "" {
		return false
	}
	if strings.HasPrefix(raw, "=") {
		return true
	}
	el := strings.ToLower(expr)
	if strings.HasPrefix(el, "0x") || strings.HasPrefix(el, "0b") || strings.HasPrefix(el, "0o") {
		return true
	}
	// Do not hijack dates (`2026-12-09`, `2024-01`) or hyphenated IDs/phone numbers as subtraction.
	if reDateLike.MatchString(expr) || reDashedCode.MatchString(expr) {
		return false
	}
	hasOp := strings.ContainsAny(expr, "+-*/%^()")
	hasDigit := strings.ContainsAny(expr, "0123456789")
	if !hasOp || !hasDigit {
		return false
	}
	// Avoid hijacking pure filenames like `my-file-2.txt` or paths
	if strings.ContainsAny(expr, `\/:@#`) {
		return false
	}
	return true
}

func formatNumber(v float64) string {
	if v == 0 {
		return "0"
	}
	av := math.Abs(v)
	if av >= 1e15 || av < 1e-6 {
		return strconv.FormatFloat(v, 'g', 10, 64)
	}
	if math.Abs(v-math.Round(v)) < 1e-9 {
		return strconv.FormatInt(int64(math.Round(v)), 10)
	}
	// 12 significant digits strips IEEE-754 binary noise (e.g. 0.1+0.2 -> 0.3, 300-273.15 -> 26.85)
	// while avoiding scientific notation for values under 1e12.
	if av < 1e12 {
		return strconv.FormatFloat(v, 'g', 12, 64)
	}
	return strings.TrimRight(strings.TrimRight(strconv.FormatFloat(v, 'f', 6, 64), "0"), ".")
}

// Recursive-descent math evaluator: supports +, -, *, /, %, ^, parens, functions, hex/bin/oct.
type mathParser struct {
	s   string
	pos int
	ok  bool
}

func evalMath(expr string) (float64, bool) {
	p := &mathParser{s: expr, ok: true}
	v := p.parseAddSub()
	p.skipWS()
	if !p.ok || p.pos != len(p.s) {
		return 0, false
	}
	return v, true
}

func (p *mathParser) skipWS() {
	for p.pos < len(p.s) && (p.s[p.pos] == ' ' || p.s[p.pos] == '\t') {
		p.pos++
	}
}

func (p *mathParser) parseAddSub() float64 {
	v := p.parseMulDiv()
	for p.ok {
		p.skipWS()
		if p.pos >= len(p.s) {
			break
		}
		op := p.s[p.pos]
		if op != '+' && op != '-' {
			break
		}
		p.pos++
		rhs := p.parseMulDiv()
		if op == '+' {
			v += rhs
		} else {
			v -= rhs
		}
	}
	return v
}

func (p *mathParser) parseMulDiv() float64 {
	v := p.parseUnary()
	for p.ok {
		p.skipWS()
		if p.pos >= len(p.s) {
			break
		}
		op := p.s[p.pos]
		if op != '*' && op != '/' && op != '%' {
			break
		}
		p.pos++
		rhs := p.parseUnary()
		switch op {
		case '*':
			v *= rhs
		case '/':
			if rhs == 0 {
				p.ok = false
				return 0
			}
			v /= rhs
		case '%':
			if rhs == 0 {
				p.ok = false
				return 0
			}
			v = math.Mod(v, rhs)
		}
	}
	return v
}

func (p *mathParser) parsePow() float64 {
	base := p.parsePrimary()
	p.skipWS()
	if p.ok && p.pos < len(p.s) && p.s[p.pos] == '^' {
		p.pos++
		exp := p.parseUnary()
		return math.Pow(base, exp)
	}
	return base
}

func (p *mathParser) parseUnary() float64 {
	p.skipWS()
	if p.pos < len(p.s) {
		if p.s[p.pos] == '+' {
			p.pos++
			return p.parseUnary()
		}
		if p.s[p.pos] == '-' {
			p.pos++
			return -p.parseUnary()
		}
	}
	return p.parsePow()
}

func (p *mathParser) parsePrimary() float64 {
	p.skipWS()
	if p.pos >= len(p.s) {
		p.ok = false
		return 0
	}
	if p.s[p.pos] == '(' {
		p.pos++
		v := p.parseAddSub()
		p.skipWS()
		if p.pos >= len(p.s) || p.s[p.pos] != ')' {
			p.ok = false
			return 0
		}
		p.pos++
		return v
	}
	// Hex / Binary / Octal literals (full uint64 range)
	if p.pos+2 < len(p.s) && p.s[p.pos] == '0' && (p.s[p.pos+1] == 'x' || p.s[p.pos+1] == 'X' || p.s[p.pos+1] == 'b' || p.s[p.pos+1] == 'B' || p.s[p.pos+1] == 'o' || p.s[p.pos+1] == 'O') {
		start := p.pos
		p.pos += 2
		for p.pos < len(p.s) && isHexDigit(p.s[p.pos]) {
			p.pos++
		}
		uv, err := strconv.ParseUint(p.s[start:p.pos], 0, 64)
		if err != nil {
			p.ok = false
			return 0
		}
		return float64(uv)
	}
	// Decimal & scientific notation (e.g. 123.45, 1e6, 1.5e-3)
	if (p.s[p.pos] >= '0' && p.s[p.pos] <= '9') || p.s[p.pos] == '.' {
		start := p.pos
		for p.pos < len(p.s) && ((p.s[p.pos] >= '0' && p.s[p.pos] <= '9') || p.s[p.pos] == '.') {
			p.pos++
		}
		if p.pos < len(p.s) && (p.s[p.pos] == 'e' || p.s[p.pos] == 'E') {
			savePos := p.pos
			p.pos++
			if p.pos < len(p.s) && (p.s[p.pos] == '+' || p.s[p.pos] == '-') {
				p.pos++
			}
			expStart := p.pos
			for p.pos < len(p.s) && p.s[p.pos] >= '0' && p.s[p.pos] <= '9' {
				p.pos++
			}
			if p.pos == expStart {
				p.pos = savePos
			}
		}
		f, err := strconv.ParseFloat(p.s[start:p.pos], 64)
		if err != nil {
			p.ok = false
			return 0
		}
		return f
	}
	// Identifiers (constants & functions)
	if (p.s[p.pos] >= 'a' && p.s[p.pos] <= 'z') || (p.s[p.pos] >= 'A' && p.s[p.pos] <= 'Z') {
		start := p.pos
		for p.pos < len(p.s) && ((p.s[p.pos] >= 'a' && p.s[p.pos] <= 'z') || (p.s[p.pos] >= 'A' && p.s[p.pos] <= 'Z') || (p.s[p.pos] >= '0' && p.s[p.pos] <= '9')) {
			p.pos++
		}
		name := strings.ToLower(p.s[start:p.pos])
		switch name {
		case "pi":
			return math.Pi
		case "e":
			return math.E
		}
		p.skipWS()
		if p.pos >= len(p.s) || p.s[p.pos] != '(' {
			p.ok = false
			return 0
		}
		p.pos++
		arg := p.parseAddSub()
		p.skipWS()
		if p.pos >= len(p.s) || p.s[p.pos] != ')' {
			p.ok = false
			return 0
		}
		p.pos++
		switch name {
		case "sqrt":
			return math.Sqrt(arg)
		case "abs":
			return math.Abs(arg)
		case "sin":
			return math.Sin(arg)
		case "cos":
			return math.Cos(arg)
		case "tan":
			return math.Tan(arg)
		case "ln":
			return math.Log(arg)
		case "log", "log10":
			return math.Log10(arg)
		case "log2":
			return math.Log2(arg)
		case "round":
			return math.Round(arg)
		case "floor":
			return math.Floor(arg)
		case "ceil":
			return math.Ceil(arg)
		default:
			p.ok = false
			return 0
		}
	}
	p.ok = false
	return 0
}

func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}
