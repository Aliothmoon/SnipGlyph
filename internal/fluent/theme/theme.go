//go:build windows

// Package theme implements Argus / Windows 11 Fluent 2 design tokens, live
// system light/dark & accent synchronization, and Mica/Opaque fallback palettes.
package theme

import (
	"math"
	"sync"

	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

// Mode controls light/dark theme selection.
type Mode string

const (
	ModeAuto  Mode = "auto"
	ModeLight Mode = "light"
	ModeDark  Mode = "dark"
)

// Backdrop controls window background material.
type Backdrop string

const (
	BackdropMica    Backdrop = "mica"
	BackdropAcrylic Backdrop = "acrylic"
	BackdropOpaque  Backdrop = "opaque"
)

// AccentMode controls whether the Windows system accent replaces the default blue/cyan.
type AccentMode string

const (
	AccentSystem  AccentMode = "system"
	AccentDefault AccentMode = "default"
)

// AnimationMode controls motion/transitions.
type AnimationMode string

const (
	AnimAuto AnimationMode = "auto"
	AnimOn   AnimationMode = "on"
	AnimOff  AnimationMode = "off"
)

// Settings mirrors config.Appearance cleanly without creating a package cycle.
type Settings struct {
	Theme      Mode
	Backdrop   Backdrop
	Accent     AccentMode
	Animations AnimationMode
}

func DefaultSettings() Settings {
	return Settings{
		Theme:      ModeAuto,
		Backdrop:   BackdropMica,
		Accent:     AccentSystem,
		Animations: AnimAuto,
	}
}

// Palette holds all semantic colors for the active mode and backdrop.
type Palette struct {
	Accent           gfx.Color
	AccentHover      gfx.Color
	AccentPress      gfx.Color
	OnAccent         gfx.Color
	WindowBg         gfx.Color
	Ink              gfx.Color
	Ink2             gfx.Color
	Ink3             gfx.Color
	Layer            gfx.Color
	LayerStrong      gfx.Color
	Control          gfx.Color
	ControlHover     gfx.Color
	ControlPress     gfx.Color
	ControlChecked   gfx.Color
	Hover            gfx.Color
	HoverStrong      gfx.Color
	Press            gfx.Color
	SelectedBg       gfx.Color
	SelectionTextBg  gfx.Color
	Stroke           gfx.Color
	StrokeStrong     gfx.Color
	Bevel            gfx.Color
	Flyout           gfx.Color
	Scrim            gfx.Color
	Danger           gfx.Color
	DangerHover      gfx.Color
	OnDanger         gfx.Color
	Success          gfx.Color
	ScrollThumb      gfx.Color
	ScrollThumbHover gfx.Color
	TooltipBg        gfx.Color
}

// Theme is the resolved immutable visual snapshot used during painting.
type Theme struct {
	Dark          bool
	Transparent   bool
	HostBackdrop  host.BackdropMode
	ReducedMotion bool
	Palette       Palette

	FontSans    string
	FontDisplay string
	FontMono    string
}

// Geometry constants matching Argus / Fluent 2 specifications.
const (
	BaseFontSize   float32 = 13.0
	LineHeight     float32 = 1.4
	TitlebarHeight float32 = 44.0
	RadiusWindow   float32 = 8.0
	RadiusCard     float32 = 8.0
	RadiusSubCard  float32 = 6.0
	RadiusControl  float32 = 5.0
	RadiusPill     float32 = 999.0
	IndicatorThick float32 = 3.0
	// IndicatorLen is the fixed length of a tab's selection bar, centred under its label.
	IndicatorLen float32 = 16.0
)

// LabelWeight is the heaviest weight the interface uses: names, headings, tabs and
// buttons. Segoe UI Variable draws it as Medium. Chinese text falls back to Microsoft
// YaHei UI, which ships only Regular and Bold, so 500 stays Regular there while 600
// would jump to YaHei Bold and make every Chinese label heavy. Hierarchy comes from
// size and the Ink/Ink2/Ink3 levels instead of weight.
const LabelWeight uint32 = 500

// Spacing scale. Layouts step through these instead of ad-hoc offsets so gaps line up
// across pages.
const (
	Gap1 float32 = 4
	Gap2 float32 = 8
	Gap3 float32 = 12
	Gap4 float32 = 16
	Gap6 float32 = 24
)

// Category colours (Argus's group palette) tell kinds apart in tags and badges. The
// accent is deliberately not among them: it means "selected" or "focused".
var (
	hueLight = [...]gfx.Color{gfx.Hex(0x0B8273, 1), gfx.Hex(0x4361D8, 1), gfx.Hex(0xC2407A, 1), gfx.Hex(0xC27A00, 1), gfx.Hex(0x5C8700, 1), gfx.Hex(0x5C6E82, 1)}
	hueDark  = [...]gfx.Color{gfx.Hex(0x45C8B4, 1), gfx.Hex(0x9FB4FF, 1), gfx.Hex(0xF28CB8, 1), gfx.Hex(0xF4B446, 1), gfx.Hex(0xB5D64C, 1), gfx.Hex(0x9AABBF, 1)}
)

// Hue returns category colour i (teal, indigo, pink, amber, lime, slate, then repeating).
func (t *Theme) Hue(i int) gfx.Color {
	if i < 0 {
		i = -i
	}
	if t.Dark {
		return hueDark[i%len(hueDark)]
	}
	return hueLight[i%len(hueLight)]
}

// CaptionClose is the hover fill of a window's close button, the same red Windows uses
// in both themes; its glyph turns white.
var CaptionClose = gfx.Hex(0xC42B1C, 1)

var (
	mu       sync.RWMutex
	settings = DefaultSettings()
	current  *Theme
	subs     = map[int]func(*Theme){}
	nextSub  int
	hooked   bool
)

// Current returns the active resolved theme.
func Current() *Theme {
	mu.RLock()
	t := current
	mu.RUnlock()
	if t != nil {
		return t
	}
	return Refresh()
}

// Configure applies new user appearance settings and broadcasts to subscribers.
func Configure(s Settings) *Theme {
	if s.Theme == "" {
		s.Theme = ModeAuto
	}
	if s.Backdrop == "" {
		s.Backdrop = BackdropMica
	}
	if s.Accent == "" {
		s.Accent = AccentSystem
	}
	if s.Animations == "" {
		s.Animations = AnimAuto
	}
	mu.Lock()
	settings = s
	if !hooked {
		hooked = true
		host.OnSystemThemeChange(func() { Refresh() })
	}
	mu.Unlock()
	return Refresh()
}

// Refresh re-evaluates system preferences (dark mode, accent, transparency,
// reduced motion) and notifies all subscribers.
func Refresh() *Theme {
	mu.Lock()
	s := settings
	t := Resolve(s)
	current = t
	list := make([]func(*Theme), 0, len(subs))
	for _, fn := range subs {
		list = append(list, fn)
	}
	mu.Unlock()
	for _, fn := range list {
		fn(t)
	}
	return t
}

// Subscribe registers fn to run whenever appearance settings or system theme changes.
func Subscribe(fn func(*Theme)) func() {
	mu.Lock()
	id := nextSub
	nextSub++
	subs[id] = fn
	if !hooked {
		hooked = true
		host.OnSystemThemeChange(func() { Refresh() })
	}
	mu.Unlock()
	return func() {
		mu.Lock()
		delete(subs, id)
		mu.Unlock()
	}
}

// Resolve builds a Theme from Settings and live Windows preferences.
func Resolve(s Settings) *Theme {
	dark := false
	switch s.Theme {
	case ModeDark:
		dark = true
	case ModeLight:
		dark = false
	default:
		dark = host.IsSystemDarkMode()
	}

	hb := host.BackdropMica
	switch s.Backdrop {
	case BackdropAcrylic:
		hb = host.BackdropAcrylicBase
	case BackdropOpaque:
		hb = host.BackdropOpaque
	default:
		hb = host.BackdropMica
	}
	transparent := hb != host.BackdropOpaque && host.SupportsMica() && host.IsTransparencyEnabled()

	reduced := false
	switch s.Animations {
	case AnimOff:
		reduced = true
	case AnimOn:
		reduced = false
	default:
		reduced = host.IsReducedMotionEnabled()
	}

	var accent gfx.Color
	if s.Accent != AccentDefault {
		if r, g, b, ok := host.SystemAccentColor(); ok {
			accent = tuneAccentForMode(r, g, b, dark)
		}
	}
	if accent.A == 0 {
		if dark {
			accent = gfx.Hex(0x4CC2FF, 1)
		} else {
			accent = gfx.Hex(0x0067C0, 1)
		}
	}

	p := buildPalette(dark, transparent, accent)

	sans := "Segoe UI Variable Text"
	display := "Segoe UI Variable Display"
	if !host.SupportsWin11Corners() {
		sans = "Segoe UI"
		display = "Segoe UI"
	}

	return &Theme{
		Dark:          dark,
		Transparent:   transparent,
		HostBackdrop:  hb,
		ReducedMotion: reduced,
		Palette:       p,
		FontSans:      sans,
		FontDisplay:   display,
		FontMono:      "Cascadia Mono",
	}
}

func buildPalette(dark, transparent bool, accent gfx.Color) Palette {
	if dark {
		layer := gfx.RGBA(255, 255, 255, 0.038)
		layerStrong := gfx.RGBA(255, 255, 255, 0.064)
		control := gfx.RGBA(255, 255, 255, 0.060)
		controlHover := gfx.RGBA(255, 255, 255, 0.088)
		controlPress := gfx.RGBA(255, 255, 255, 0.032)
		if !transparent {
			layer = gfx.Hex(0x27282D, 1)
			layerStrong = gfx.Hex(0x2F3036, 1)
			control = gfx.Hex(0x34353C, 1)
			controlHover = gfx.Hex(0x3D3E46, 1)
			controlPress = gfx.Hex(0x2B2C32, 1)
		}
		return Palette{
			Accent:           accent,
			AccentHover:      adjustLightness(accent, 0.06),
			AccentPress:      adjustLightness(accent, -0.06),
			OnAccent:         onAccentText(accent),
			WindowBg:         gfx.Hex(0x202020, 1),
			Ink:              gfx.Hex(0xF1F2F6, 1),
			Ink2:             gfx.Hex(0xA9ADBB, 1),
			Ink3:             gfx.Hex(0x8B8F9F, 1), // 4.5:1 on the window layer, like all text
			Layer:            layer,
			LayerStrong:      layerStrong,
			Control:          control,
			ControlHover:     controlHover,
			ControlPress:     controlPress,
			ControlChecked:   gfx.RGBA(255, 255, 255, 0.12),
			Hover:            gfx.RGBA(255, 255, 255, 0.048),
			HoverStrong:      gfx.RGBA(255, 255, 255, 0.085),
			Press:            gfx.RGBA(255, 255, 255, 0.030),
			SelectedBg:       accent.WithAlpha(0.16),
			SelectionTextBg:  accent.WithAlpha(0.32),
			Stroke:           gfx.RGBA(255, 255, 255, 0.075),
			StrokeStrong:     gfx.RGBA(255, 255, 255, 0.135),
			Bevel:            gfx.RGBA(255, 255, 255, 0.09),
			Flyout:           gfx.RGBA(40, 41, 48, 0.94),
			Scrim:            gfx.RGBA(0, 0, 0, 0.45),
			Danger:           gfx.Hex(0xFF6A5C, 1),
			DangerHover:      gfx.Hex(0xFF8276, 1),
			OnDanger:         gfx.Hex(0x2A0400, 1), // white on the light coral reads at only 2.8:1
			Success:          gfx.Hex(0x4FD18B, 1),
			ScrollThumb:      gfx.RGBA(255, 255, 255, 0.22),
			ScrollThumbHover: gfx.RGBA(255, 255, 255, 0.38),
			TooltipBg:        gfx.RGBA(44, 45, 52, 0.96),
		}
	}

	layer := gfx.RGBA(255, 255, 255, 0.54)
	layerStrong := gfx.RGBA(255, 255, 255, 0.80)
	control := gfx.RGBA(255, 255, 255, 0.74)
	controlHover := gfx.RGBA(255, 255, 255, 0.88)
	controlPress := gfx.RGBA(255, 255, 255, 0.56)
	if !transparent {
		layer = gfx.Hex(0xFAFAFB, 1)
		layerStrong = gfx.Hex(0xFFFFFF, 1)
		control = gfx.Hex(0xFFFFFF, 1)
		controlHover = gfx.Hex(0xF6F6F7, 1)
		controlPress = gfx.Hex(0xECECEE, 1)
	}
	return Palette{
		Accent:           accent,
		AccentHover:      adjustLightness(accent, -0.05),
		AccentPress:      adjustLightness(accent, -0.10),
		OnAccent:         onAccentText(accent),
		WindowBg:         gfx.Hex(0xF3F3F3, 1),
		Ink:              gfx.Hex(0x1B1C22, 1),
		Ink2:             gfx.Hex(0x5B5F6D, 1),
		Ink3:             gfx.Hex(0x6C7080, 1), // 4.5:1 on the window layer, like all text
		Layer:            layer,
		LayerStrong:      layerStrong,
		Control:          control,
		ControlHover:     controlHover,
		ControlPress:     controlPress,
		ControlChecked:   gfx.RGBA(255, 255, 255, 0.92),
		Hover:            gfx.RGBA(0, 0, 0, 0.036),
		HoverStrong:      gfx.RGBA(0, 0, 0, 0.062),
		Press:            gfx.RGBA(0, 0, 0, 0.024),
		SelectedBg:       accent.WithAlpha(0.11),
		SelectionTextBg:  accent.WithAlpha(0.24),
		Stroke:           gfx.RGBA(0, 0, 0, 0.065),
		StrokeStrong:     gfx.RGBA(0, 0, 0, 0.13),
		Bevel:            gfx.RGBA(255, 255, 255, 0.70),
		Flyout:           gfx.RGBA(250, 250, 252, 0.96),
		Scrim:            gfx.RGBA(0, 0, 0, 0.30),
		Danger:           gfx.Hex(0xC42B1C, 1),
		DangerHover:      gfx.Hex(0xA82012, 1),
		OnDanger:         gfx.Hex(0xFFFFFF, 1),
		Success:          gfx.Hex(0x0F7B45, 1),
		ScrollThumb:      gfx.RGBA(0, 0, 0, 0.22),
		ScrollThumbHover: gfx.RGBA(0, 0, 0, 0.38),
		TooltipBg:        gfx.RGBA(252, 252, 253, 0.98),
	}
}

// tuneAccentForMode ensures system accent colors stay readable in both dark
// (brighter/vivid) and light (slightly deeper) themes, matching WinUI 3.
func tuneAccentForMode(r, g, b uint8, dark bool) gfx.Color {
	h, s, l := rgbToHSL(float64(r)/255, float64(g)/255, float64(b)/255)
	if dark {
		if l < 0.60 {
			l = 0.64
		}
		if s > 0.2 && s < 0.7 {
			s = math.Min(0.85, s+0.15)
		}
	} else {
		if l > 0.45 {
			l = 0.40
		}
	}
	rf, gf, bf := hslToRGB(h, s, l)
	return gfx.Color{R: float32(rf), G: float32(gf), B: float32(bf), A: 1}
}

// AccentOnDark tunes accent the way the dark theme does, for surfaces that stay dark in the
// light theme too (the capture overlay's HUD pills), so the accent stays readable on them.
func AccentOnDark(accent gfx.Color) gfx.Color {
	b := func(v float32) uint8 { return uint8(math.Round(float64(max(0, min(1, v))) * 255)) }
	return tuneAccentForMode(b(accent.R), b(accent.G), b(accent.B), true)
}

// OnAccentFor is the text colour that reads on a fill of accent.
func OnAccentFor(accent gfx.Color) gfx.Color { return onAccentText(accent) }

func adjustLightness(c gfx.Color, delta float64) gfx.Color {
	h, s, l := rgbToHSL(float64(c.R), float64(c.G), float64(c.B))
	l = math.Max(0.05, math.Min(0.95, l+delta))
	r, g, b := hslToRGB(h, s, l)
	return gfx.Color{R: float32(r), G: float32(g), B: float32(b), A: c.A}
}

// onAccentText picks white or dark navy for text on accent, whichever contrasts more.
func onAccentText(accent gfx.Color) gfx.Color {
	white, navy := gfx.Hex(0xFFFFFF, 1), gfx.Hex(0x00213B, 1)
	l := relLuminance(accent)
	if (relLuminance(white)+0.05)/(l+0.05) >= (l+0.05)/(relLuminance(navy)+0.05) {
		return white
	}
	return navy
}

// relLuminance is the WCAG relative luminance of c.
func relLuminance(c gfx.Color) float64 {
	lin := func(v float32) float64 {
		x := float64(v)
		if x <= 0.04045 {
			return x / 12.92
		}
		return math.Pow((x+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.R) + 0.7152*lin(c.G) + 0.0722*lin(c.B)
}

func rgbToHSL(r, g, b float64) (h, s, l float64) {
	mx := math.Max(r, math.Max(g, b))
	mn := math.Min(r, math.Min(g, b))
	l = 0.5 * (mx + mn)
	if mx == mn {
		return 0, 0, l
	}
	d := mx - mn
	if l > 0.5 {
		s = d / (2 - mx - mn)
	} else {
		s = d / (mx + mn)
	}
	switch mx {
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
	h /= 6
	return h, s, l
}

func hslToRGB(h, s, l float64) (r, g, b float64) {
	if s == 0 {
		return l, l, l
	}
	var q float64
	if l < 0.5 {
		q = l * (1 + s)
	} else {
		q = l + s - l*s
	}
	p := 2*l - q
	hue := func(t float64) float64 {
		if t < 0 {
			t++
		}
		if t > 1 {
			t--
		}
		switch {
		case t < 1.0/6.0:
			return p + (q-p)*6*t
		case t < 0.5:
			return q
		case t < 2.0/3.0:
			return p + (q-p)*(2.0/3.0-t)*6
		default:
			return p
		}
	}
	return hue(h + 1.0/3.0), hue(h), hue(h - 1.0/3.0)
}
