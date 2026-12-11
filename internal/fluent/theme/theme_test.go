//go:build windows

package theme

import (
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

func TestResolveLightDarkAndFallbacks(t *testing.T) {
	light := Resolve(Settings{Theme: ModeLight, Backdrop: BackdropMica, Accent: AccentDefault, Animations: AnimOn})
	if light.Dark {
		t.Fatalf("expected light mode")
	}
	if light.Palette.Ink.R > 0.3 {
		t.Fatalf("expected dark ink in light mode, got %+v", light.Palette.Ink)
	}

	dark := Resolve(Settings{Theme: ModeDark, Backdrop: BackdropOpaque, Accent: AccentSystem, Animations: AnimOff})
	if !dark.Dark || dark.Transparent || !dark.ReducedMotion {
		t.Fatalf("unexpected dark opaque resolved flags: dark=%v transp=%v reduced=%v", dark.Dark, dark.Transparent, dark.ReducedMotion)
	}
	if dark.Palette.Layer.A != 1 {
		t.Fatalf("opaque fallback layer should be solid, got alpha=%v", dark.Palette.Layer.A)
	}
	if dark.Palette.Accent.R == 0 && dark.Palette.Accent.G == 0 && dark.Palette.Accent.B == 0 {
		t.Fatalf("invalid accent color %+v", dark.Palette.Accent)
	}

	// The acrylic setting asks for acrylic under a window-coloured tint, not the bare flyout
	// material, which washes the whole window out.
	if acr := Resolve(Settings{Theme: ModeDark, Backdrop: BackdropAcrylic, Accent: AccentDefault, Animations: AnimOn}); acr.HostBackdrop != host.BackdropAcrylicBase {
		t.Fatalf("acrylic setting resolved to host backdrop %v, want BackdropAcrylicBase", acr.HostBackdrop)
	}
}

func contrast(a, b gfx.Color) float64 {
	la, lb := relLuminance(a), relLuminance(b)
	return (math.Max(la, lb) + 0.05) / (math.Min(la, lb) + 0.05)
}

// Text on the solid accent and danger fills must stay readable in both themes.
func TestFilledButtonTextContrast(t *testing.T) {
	for _, dark := range []bool{false, true} {
		for _, accent := range []gfx.Color{gfx.Hex(0x0067C0, 1), gfx.Hex(0x4CC2FF, 1)} {
			p := buildPalette(dark, true, accent)
			if got := contrast(p.Accent, p.OnAccent); got < 4.5 {
				t.Errorf("dark=%v accent %+v: text contrast %.2f, want >= 4.5", dark, accent, got)
			}
		}
		p := buildPalette(dark, true, gfx.Hex(0x0067C0, 1))
		for name, bg := range map[string]gfx.Color{"danger": p.Danger, "danger hover": p.DangerHover} {
			if got := contrast(bg, p.OnDanger); got < 4.5 {
				t.Errorf("dark=%v %s: text contrast %.2f, want >= 4.5", dark, name, got)
			}
		}
	}
}

// over composites fg onto an opaque bg.
func over(fg, bg gfx.Color) gfx.Color {
	a := fg.A
	return gfx.Color{R: fg.R*a + bg.R*(1-a), G: fg.G*a + bg.G*(1-a), B: fg.B*a + bg.B*(1-a), A: 1}
}

// Secondary and tertiary text (hints, timestamps, section labels) must reach 4.5:1 on the
// window layer too, with Mica and without.
func TestSecondaryTextContrast(t *testing.T) {
	for _, dark := range []bool{false, true} {
		for _, transparent := range []bool{false, true} {
			p := buildPalette(dark, transparent, gfx.Hex(0x0067C0, 1))
			bg := over(p.Layer, p.WindowBg)
			for name, ink := range map[string]gfx.Color{"Ink2": p.Ink2, "Ink3": p.Ink3} {
				if got := contrast(ink, bg); got < 4.5 {
					t.Errorf("dark=%v transparent=%v %s: contrast %.2f, want >= 4.5", dark, transparent, name, got)
				}
			}
		}
	}
}

// Interface text never asks for more than LabelWeight: 600 and up turn Chinese text into
// Microsoft YaHei UI Bold. The annotation tool's user-chosen bold text and a glyph-only
// drag handle are the only exceptions.
func TestInterfaceTextStaysAtLabelWeight(t *testing.T) {
	allowed := map[string]bool{
		"annotate/text_measure_windows.go": true,
		"save/splitview_windows.go":        true,
	}
	heavy := regexp.MustCompile(`DWRITE_FONT_WEIGHT_(SEMI_BOLD|BOLD|EXTRA_BOLD|BLACK)\b|Weight:\s*([6-9]\d\d)\b`)
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator)))
		if d.IsDir() {
			if rel == "gfx/com" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") || allowed[rel] {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(src), "\n") {
			if heavy.MatchString(line) {
				t.Errorf("%s:%d uses a weight above LabelWeight: %s", rel, i+1, strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The light theme's deep accent is lifted for the capture HUD pills, which stay dark.
func TestAccentOnDarkReadsOnDarkHUD(t *testing.T) {
	hud := gfx.RGBA(24, 26, 32, 1)
	for _, accent := range []gfx.Color{gfx.Hex(0x0067C0, 1), gfx.Hex(0x4CC2FF, 1), gfx.Hex(0x8A2BE2, 1), gfx.Hex(0x107C10, 1)} {
		a := AccentOnDark(accent)
		if got := contrast(a, hud); got < 3 {
			t.Errorf("accent %+v on the dark HUD: contrast %.2f, want >= 3", accent, got)
		}
		// Text on the pill takes whichever of white and navy reads better; mid-tone accents
		// such as purple can't reach 4.5:1 with either, so only the Windows blues must.
		got := contrast(a, OnAccentFor(a))
		if other := max(contrast(a, gfx.Hex(0xFFFFFF, 1)), contrast(a, gfx.Hex(0x00213B, 1))); got < other {
			t.Errorf("accent %+v: text contrast %.2f, but the other colour reads at %.2f", accent, got, other)
		}
		if blue := accent.B > 0.7 && accent.R < 0.35; blue && got < 4.5 {
			t.Errorf("accent %+v: text on the filled pill contrast %.2f, want >= 4.5", accent, got)
		}
	}
}
