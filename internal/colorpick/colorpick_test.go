package colorpick

import (
	"image/color"
	"testing"
)

func TestBuiltInColorFormats(t *testing.T) {
	c := color.NRGBA{R: 4, G: 133, B: 247, A: 255}
	cases := []struct {
		tmpl string
		want string
	}{
		{"rgb(%Re, %Gr, %Bl)", "rgb(4, 133, 247)"},
		{"bgr(%Bl, %Gr, %Re)", "bgr(247, 133, 4)"},
		{"%Rex%Grx%Blx", "0485f7"},
		{"#%Rex%Grx%Blx", "#0485f7"},
		{"--brand: #%ReX%GrX%BlX;", "--brand: #0485F7;"},
		{"hsv(%Hu, %Sb%, %Va%)", "hsv(208, 98%, 97%)"},
		{"hsl(%Hu, %Sl%, %Li%)", "hsl(208, 97%, 49%)"},
		{"100%%", "100%"},
	}
	for _, tc := range cases {
		if got := Format(tc.tmpl, c); got != tc.want {
			t.Errorf("Format(%q) = %q, want %q", tc.tmpl, got, tc.want)
		}
	}
}

func TestParseColorAndCopyEntries(t *testing.T) {
	cases := []struct {
		in   string
		want color.NRGBA
	}{
		{"#0485F7", color.NRGBA{4, 133, 247, 255}},
		{"#08F", color.NRGBA{0, 136, 255, 255}},
		{"rgb(4, 133, 247)", color.NRGBA{4, 133, 247, 255}},
		{"rgba(4, 133, 247, 0.5)", color.NRGBA{4, 133, 247, 128}},
		{"hsl(208, 97%, 49%)", color.NRGBA{4, 132, 246, 255}},
		{"skyblue", color.NRGBA{135, 206, 235, 255}},
		{"4,133,247", color.NRGBA{4, 133, 247, 255}},
		{"4,133,247,128", color.NRGBA{4, 133, 247, 128}},
	}
	for _, tc := range cases {
		got, ok := ParseColor(tc.in)
		if !ok {
			t.Fatalf("ParseColor(%q) failed", tc.in)
		}
		// Allow ±2 rounding tolerance for HSL roundtrip.
		if absInt(int(got.R)-int(tc.want.R)) > 2 || absInt(int(got.G)-int(tc.want.G)) > 2 ||
			absInt(int(got.B)-int(tc.want.B)) > 2 || absInt(int(got.A)-int(tc.want.A)) > 1 {
			t.Errorf("ParseColor(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
	if _, ok := ParseColor("not a color"); ok {
		t.Fatal("invalid color parsed")
	}

	entries := ColorPinCopyEntries(color.NRGBA{4, 133, 247, 255})
	if len(entries) != 7 {
		t.Fatalf("got %d entries, want 7", len(entries))
	}
	if entries[0].Value != "4,133,247" || entries[6].Value != "#0485F7" {
		t.Fatalf("unexpected entries: %+v", entries)
	}
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func TestNearestCSSNameExactGrid(t *testing.T) {
	brute := func(r, g, b byte) string {
		bestName := "black"
		bestDist := 1 << 30
		ri, gi, bi := int(r), int(g), int(b)
		for i := range cssColorSlice {
			e := &cssColorSlice[i]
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
	// Verify every cell corner, midpoint, and a dense 32^3 lattice (32,768 RGB points) + all exact CSS colors.
	for _, e := range cssColorSlice {
		if got, want := NearestCSSName(e.r, e.g, e.b), brute(e.r, e.g, e.b); got != want {
			t.Fatalf("exact color (%d,%d,%d): got %q, want %q", e.r, e.g, e.b, got, want)
		}
	}
	for r := 0; r < 256; r += 8 {
		for g := 0; g < 256; g += 8 {
			for b := 0; b < 256; b += 8 {
				if got, want := NearestCSSName(byte(r), byte(g), byte(b)), brute(byte(r), byte(g), byte(b)); got != want {
					t.Fatalf("RGB(%d,%d,%d): got %q, want %q", r, g, b, got, want)
				}
			}
		}
	}
	// Also test boundary points (15, 16, 255) on all axes.
	edges := []byte{0, 1, 15, 16, 17, 127, 128, 239, 240, 254, 255}
	for _, r := range edges {
		for _, g := range edges {
			for _, b := range edges {
				if got, want := NearestCSSName(r, g, b), brute(r, g, b); got != want {
					t.Fatalf("edge RGB(%d,%d,%d): got %q, want %q", r, g, b, got, want)
				}
			}
		}
	}
}
