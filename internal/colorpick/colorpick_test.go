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
