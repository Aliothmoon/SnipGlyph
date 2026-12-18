package pin

import (
	"strings"
	"testing"
)

// What a browser copies of a line of text on a page: the page's look inlined on it.
const copiedSpan = `<span style="color: rgb(24, 25, 28); font-family: bilifont, CJKEmDash, &quot;Segoe UI&quot;, sans-serif; font-size: 15px; font-weight: 400; white-space: pre-line; background-color: rgb(255, 255, 255); display: inline !important; float: none;">P1中文配音 / P2英语原声</span>`

func TestThemeHTMLDropsThePageLook(t *testing.T) {
	for _, dark := range []bool{true, false} {
		got := themeHTML(copiedSpan, dark)
		for _, gone := range []string{"background", "font-family", "bilifont"} {
			if strings.Contains(got, gone) {
				t.Errorf("dark=%v: %s kept: %s", dark, gone, got)
			}
		}
		for _, kept := range []string{"font-size: 15px", "white-space: pre-line", "display: inline !important", ">P1中文配音 / P2英语原声</span>"} {
			if !strings.Contains(got, kept) {
				t.Errorf("dark=%v: %q lost: %s", dark, kept, got)
			}
		}
		c := styleColor(t, got, "color")
		bg := richTextBgLight
		if dark {
			bg = richTextBgDark
		}
		if r := contrast(c, bg); r < 4.5 {
			t.Errorf("dark=%v: text %v reads at %.1f:1 on the pin", dark, c, r)
		}
		// Text that already reads keeps its colour.
		if !dark && c != (rgba{24, 25, 28, 1}) {
			t.Errorf("light: text colour %v, want the page's", c)
		}
	}
}

// styleColor returns the colour prop of got's first style attribute.
func styleColor(t *testing.T, got, prop string) rgba {
	t.Helper()
	_, style, _ := strings.Cut(got, `style="`)
	style, _, _ = strings.Cut(style, `"`)
	for _, d := range strings.Split(style, ";") {
		if p, v, ok := strings.Cut(d, ":"); ok && strings.TrimSpace(p) == prop {
			c, ok := parseCSSColor(v)
			if !ok {
				t.Fatalf("%s: %q is not a colour", prop, v)
			}
			return c
		}
	}
	t.Fatalf("no %s in %s", prop, got)
	return rgba{}
}

func TestThemeHTMLKeepsAMarker(t *testing.T) {
	got := themeHTML(`<mark style="background-color: rgb(255, 235, 59)">注意</mark>`, true)
	if !strings.Contains(got, "background-color: rgb(255, 235, 59)") {
		t.Fatalf("marker dropped: %s", got)
	}
	// The theme's light text would not read on yellow: it gets dark text.
	if r := contrast(styleColor(t, got, "color"), rgba{255, 235, 59, 1}); r < 4.5 {
		t.Errorf("text on the marker reads at %.1f:1: %s", r, got)
	}
}

func TestThemeHTMLKeepsHueAndCode(t *testing.T) {
	src := `<pre style="background: rgb(246, 248, 250); font-family: ui-monospace, Consolas, monospace"><span style="color: #8250df">fn</span> <span style="color:rgb(0,0,128)">main</span></pre>`
	got := themeHTML(src, true)
	if strings.Contains(got, "246, 248, 250") {
		t.Errorf("code block's page grey kept: %s", got)
	}
	if !strings.Contains(got, "font-family: ui-monospace, Consolas, monospace") {
		t.Errorf("monospace font dropped: %s", got)
	}
	for _, src := range []rgba{{0x82, 0x50, 0xdf, 1}, {0, 0, 128, 1}} {
		c := readableOn(src, richTextBgDark)
		if r := contrast(c, richTextBgDark); r < 4.5 {
			t.Errorf("%v lightened to %v reads at %.1f:1", src, c, r)
		}
		h0, _, _ := src.hsl()
		h1, _, _ := c.hsl()
		if d := min(abs(h0-h1), 1-abs(h0-h1)); d > 0.02 {
			t.Errorf("%v lightened to %v changed hue by %.2f", src, c, d)
		}
	}
}

func abs(v float64) float64 { return max(v, -v) }

func TestThemeHTMLLeavesTextAndScriptsAlone(t *testing.T) {
	for _, src := range []string{
		`<p>write <code>&lt;div style="color: black"&gt;</code> like style="color: black"</p>`,
		`<script>if (a<b) { x.style="color: black" }</script>`,
		`<!-- style="color: black" --><p>x</p>`,
		`no markup, style="color: black"`,
		`<p title='a > b' style=''>x</p>`,
	} {
		want := src
		if strings.Contains(src, "style=''") {
			want = `<p title='a > b' >x</p>`
		}
		if got := themeHTML(src, true); got != want {
			t.Errorf("themeHTML(%q)\n got %q\nwant %q", src, got, want)
		}
	}
}

func TestThemeHTMLAttributes(t *testing.T) {
	got := themeHTML(`<table bgcolor="#ffffff"><tr><td bgcolor=#ffeb3b><font color="black">x</font></td></tr></table>`, true)
	if strings.Contains(got, "#ffffff") {
		t.Errorf("white table background kept: %s", got)
	}
	if !strings.Contains(got, "bgcolor=#ffeb3b") {
		t.Errorf("yellow cell dropped: %s", got)
	}
	if strings.Contains(got, `color="black"`) {
		t.Errorf("black text kept on a dark pin: %s", got)
	}
}

func TestParseCSSColor(t *testing.T) {
	for in, want := range map[string]rgba{
		"#fff":                      {255, 255, 255, 1},
		"#00000080":                 {0, 0, 0, 128.0 / 255},
		"rgb(1, 2, 3)":              {1, 2, 3, 1},
		"rgba(1,2,3,0.5)":           {1, 2, 3, 0.5},
		"rgb(1 2 3 / 50%)":          {1, 2, 3, 0.5},
		"rgb(100%, 0%, 0%)":         {255, 0, 0, 1},
		"hsl(0, 100%, 50%)":         {255, 0, 0, 1},
		" Transparent ":             {0, 0, 0, 0},
		"hsla(120deg 100% 25% / 1)": {0, 127.5, 0, 1},
	} {
		got, ok := parseCSSColor(in)
		if !ok || abs(got.r-want.r) > 0.6 || abs(got.g-want.g) > 0.6 || abs(got.b-want.b) > 0.6 || abs(got.a-want.a) > 0.01 {
			t.Errorf("parseCSSColor(%q) = %v, %v; want %v", in, got, ok, want)
		}
	}
	for _, in := range []string{"var(--fg)", "currentcolor", "#12", "rgb(1,2)", "inherit"} {
		if _, ok := parseCSSColor(in); ok {
			t.Errorf("parseCSSColor(%q) read a colour", in)
		}
	}
}

// Word and Excel copy a style sheet, wrapped in a comment, whose classes carry the look.
func TestThemeHTMLStyleSheets(t *testing.T) {
	src := `<style><!--
@font-face {font-family:等线; panose-1:2 1 6 0 3 1 1 1 1 1;}
p.MsoNormal {margin:0cm; font-size:10.5pt; font-family:等线; color:windowtext;}
td.xl65 {background:#FFC000; mso-pattern:black none;}
td.xl66 {content:"{ } ;"; background:white;}
@media print { body {background:white; color:black;} }
/* a comment { color: black } */
--></style><p class=MsoNormal>x</p>`
	got := themeHTML(src, true)
	for _, gone := range []string{"等线", "windowtext", "background:white", "background: white", "color:black"} {
		if strings.Contains(got, gone) {
			t.Errorf("%q kept:\n%s", gone, got)
		}
	}
	for _, kept := range []string{"<!--", "-->", "@font-face {", "margin: 0cm", "font-size: 10.5pt", "background: #FFC000",
		"mso-pattern: black none", `content: "{ } ;"`, "@media print {", "/* a comment { color: black } */", "<p class=MsoNormal>x</p>"} {
		if !strings.Contains(got, kept) {
			t.Errorf("%q lost:\n%s", kept, got)
		}
	}
	// Word's black text reads on the dark pin; the yellow cell gets dark text.
	if !strings.Contains(got, "p.MsoNormal {margin: 0cm; font-size: 10.5pt; color: rgb(255, 255, 255)}") {
		t.Errorf("Word's text colour not adapted:\n%s", got)
	}
	if !strings.Contains(got, "td.xl65 {background: #FFC000; mso-pattern: black none; color: rgb(") {
		t.Errorf("the yellow cell's text not given a colour:\n%s", got)
	}
}
