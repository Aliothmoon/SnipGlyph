//go:build windows

package launcher

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestPinyinAndFuzzyMatch(t *testing.T) {
	cases := []struct {
		q, target string
		want      bool
	}{
		{"wx", "微信", true},
		{"weixin", "微信", true},
		{"jt", "交互截图", true},
		{"jietu", "交互截图", true},
		{"sz", "显示设置", true},
		{"shezhi", "显示设置", true},
		{"vsc", "Visual Studio Code", true},
		{"chr", "Google Chrome", true},
		{"zzz", "微信", false},
	}
	for _, tc := range cases {
		ok, sc, _ := MatchText(tc.q, tc.target)
		if ok != tc.want {
			t.Errorf("MatchText(%q, %q) = %v (score %d), want %v", tc.q, tc.target, ok, sc, tc.want)
		}
	}
}

func TestFrecencyAndPrefixBinding(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "launcher.db")
	st, err := OpenFrecencyStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	st.Record("ch", "app:chrome")
	b1 := st.Bonus("ch", "app:chrome")
	if b1 < 300 {
		t.Fatalf("first prefix bonus too low: %d", b1)
	}
	st.Record("ch", "app:chrome")
	b2 := st.Bonus("ch", "app:chrome")
	if b2 < 600 {
		t.Fatalf("second prefix strong-bind bonus too low: %d", b2)
	}

	// Re-open from SQLite and verify persistence
	st.Close()
	st2, err := OpenFrecencyStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if got := st2.Bonus("ch", "app:chrome"); got < 600 {
		t.Fatalf("reloaded prefix bonus = %d, want >=600", got)
	}
}

func TestSmartProvider(t *testing.T) {
	p := NewSmartProvider(nil, nil)
	ctx := context.Background()

	// Calculator
	its := p.Query(ctx, "(128+128)*4", ModeAll)
	if len(its) == 0 || its[0].Title != "1024" {
		t.Fatalf("calc got %+v", its)
	}
	// Hex literal
	its = p.Query(ctx, "0xff", ModeAll)
	if len(its) == 0 || its[0].Title != "255" {
		t.Fatalf("hex calc got %+v", its)
	}
	// Unit conversion
	its = p.Query(ctx, "2gb to mb", ModeAll)
	if len(its) == 0 || its[0].Title != "2048 MB" {
		t.Fatalf("unit conv got %+v", its)
	}
	// Base conversion
	its = p.Query(ctx, "255 to hex", ModeAll)
	if len(its) == 0 || its[0].Title != "0xFF" {
		t.Fatalf("base conv got %+v", its)
	}
	// Color
	its = p.Query(ctx, "#2563eb", ModeAll)
	if len(its) == 0 || its[0].AccentColor != "#2563EB" {
		t.Fatalf("color got %+v", its)
	}
	// Timestamp
	its = p.Query(ctx, "1700000000", ModeAll)
	if len(its) == 0 || !strings.HasPrefix(its[0].Title, "2023-11-") {
		t.Fatalf("timestamp got %+v", its)
	}
}

func TestDevToolsProvider(t *testing.T) {
	p := NewDevToolsProvider()
	ctx := context.Background()

	its := p.Query(ctx, "b64 hello", ModeAll)
	if len(its) == 0 || its[0].Title != "aGVsbG8=" {
		t.Fatalf("b64 encode got %+v", its)
	}
	its = p.Query(ctx, "b64 aGVsbG8=", ModeAll)
	if len(its) == 0 || its[0].Title != "hello" {
		t.Fatalf("b64 decode got %+v", its)
	}
	its = p.Query(ctx, `json {"a":1}`, ModeAll)
	if len(its) < 2 || !strings.Contains(its[0].CopyText, "\n") {
		t.Fatalf("json format got %+v", its)
	}
	its = p.Query(ctx, "case hello_world_test", ModeAll)
	if len(its) < 4 || its[0].Title != "helloWorldTest" || its[1].Title != "HelloWorldTest" {
		t.Fatalf("case convert got %+v", its)
	}
	its = p.Query(ctx, "uuid", ModeAll)
	if len(its) < 3 || len(its[0].Title) != 36 {
		t.Fatalf("uuid got %+v", its)
	}
}

func TestEngineModeRouting(t *testing.T) {
	if m, q := DetectMode("f ext:go main"); m != ModeFiles || q != "ext:go main" {
		t.Fatalf("f prefix: mode=%v q=%q", m, q)
	}
	if m, q := DetectMode("ext:pdf report"); m != ModeFiles || q != "ext:pdf report" {
		t.Fatalf("ext: auto mode: mode=%v q=%q", m, q)
	}
	if m, q := DetectMode("cb hello"); m != ModeClipboard || q != "hello" {
		t.Fatalf("cb prefix: mode=%v q=%q", m, q)
	}
	if m, q := DetectMode("w chrome"); m != ModeWindows || q != "chrome" {
		t.Fatalf("w prefix: mode=%v q=%q", m, q)
	}

	eng := NewEngine(EngineOptions{
		FrecencyDB: filepath.Join(t.TempDir(), "launcher.db"),
		SnipCmds: []SnipGlyphCmd{
			{ID: "ocr", Title: "截图 OCR", Subtitle: "区域截图识别文字", Aliases: []string{"ocr", "jietu"}},
		},
	})
	defer eng.Close()

	resp := eng.QuerySync("jietu")
	if len(resp.Items) == 0 || resp.Items[0].Key != "snip:ocr" {
		t.Fatalf("expected snip:ocr first, got %+v", resp.Items)
	}
}
