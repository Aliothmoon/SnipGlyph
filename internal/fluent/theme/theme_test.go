//go:build windows

package theme

import "testing"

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
}
