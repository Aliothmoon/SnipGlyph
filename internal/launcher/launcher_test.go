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

func TestRecentItemsPersistenceAndPinning(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "launcher.db")
	st, err := OpenFrecencyStore(dbPath)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	st.RecordRecent(RecentRecord{Key: "app:a", ProviderID: "apps", Title: "App A", Target: `C:\a.exe`, IconKind: IconApp, LastUsed: 100})
	st.RecordRecent(RecentRecord{Key: "app:b", ProviderID: "apps", Title: "App B", Target: `C:\b.exe`, IconKind: IconApp, LastUsed: 200})
	st.RecordRecent(RecentRecord{Key: "file:c", ProviderID: "files", Title: "Doc C", Target: `C:\c.pdf`, IconKind: IconFile, LastUsed: 150})

	recs, total := st.RecentItems(10)
	if total != 3 || len(recs) != 3 {
		t.Fatalf("got total=%d len=%d, want 3", total, len(recs))
	}
	if recs[0].Key != "app:b" {
		t.Fatalf("expected newest app:b first, got %q", recs[0].Key)
	}

	if !st.TogglePinRecent("app:a") {
		t.Fatalf("expected app:a to become pinned")
	}
	recs, _ = st.RecentItems(10)
	if recs[0].Key != "app:a" || !recs[0].Pinned {
		t.Fatalf("expected pinned app:a first, got %+v", recs[0])
	}

	st.RemoveRecent("file:c")
	st.Close()

	// Re-open from disk and verify SQLite persistence.
	st2, err := OpenFrecencyStore(dbPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer st2.Close()
	recs2, total2 := st2.RecentItems(10)
	if total2 != 2 || len(recs2) != 2 || recs2[0].Key != "app:a" || !recs2[0].Pinned {
		t.Fatalf("persisted recents mismatch: total=%d recs=%+v", total2, recs2)
	}
}

func TestCustomShortcutsKeywordAndParameterizedQuery(t *testing.T) {
	p := NewShortcutsProvider([]CustomShortcut{
		{ID: "s1", Name: "Android Studio", Keywords: []string{"as", "studio"}, Target: `C:\as\studio64.exe`},
		{ID: "s2", Name: "GitHub 搜索", Keywords: []string{"gh"}, Target: "https://github.com/search?q={query}"},
	})

	// Exact keyword trigger
	hits := p.Query(context.Background(), "as", ModeAll)
	if len(hits) == 0 || hits[0].Key != "shortcut:s1" || hits[0].Score < 1300 {
		t.Fatalf("expected high-priority shortcut s1 for keyword 'as', got %+v", hits)
	}

	// Parameterized {query} trigger
	ghHits := p.Query(context.Background(), "gh snipglyph launcher", ModeAll)
	if len(ghHits) == 0 || ghHits[0].Key != "shortcut:s2" {
		t.Fatalf("expected parameterized shortcut s2 for 'gh snipglyph launcher', got %+v", ghHits)
	}
	if !strings.Contains(ghHits[0].LaunchTarget, "snipglyph+launcher") {
		t.Fatalf("expected URL-encoded query substitution, got %q", ghHits[0].LaunchTarget)
	}

	// Built-in registration command discovery
	regHits := p.Query(context.Background(), "reg", ModeAll)
	foundReg := false
	for _, h := range regHits {
		if h.Key == "shortcut:action:register" {
			foundReg = true
		}
	}
	if !foundReg {
		t.Fatalf("expected built-in register shortcut command on 'reg'")
	}
}

func TestPrivacyAndLongTextSuggestions(t *testing.T) {
	eng := NewEngine(EngineOptions{
		FrecencyDB: filepath.Join(t.TempDir(), "launcher.db"),
		SnipCmds: []SnipGlyphCmd{
			{ID: "ocr", Title: "截图 OCR", Subtitle: "区域截图识别文字", Aliases: []string{"ocr"}},
		},
	})
	defer eng.Close()

	// 1. Privacy: ModeAll must never auto-query local files in background
	respShort := eng.QuerySync("ocr")
	if respShort.FilesLoading {
		t.Fatalf("expected FilesLoading=false in ModeAll for privacy")
	}

	// 2. ModeFiles (`f report`) must pivot to dedicated secondary window instead of listing inline
	respFile := eng.QuerySync("f report.pdf")
	if respFile.FilesLoading {
		t.Fatalf("expected FilesLoading=false for inline launcher bar")
	}
	if len(respFile.Items) == 0 || respFile.Items[0].Primary == nil {
		t.Fatalf("expected secondary file search launch row, got %+v", respFile.Items)
	}
	ar := respFile.Items[0].Primary()
	if ar.OpenFileSearch != "report.pdf" || !ar.Hide {
		t.Fatalf("expected OpenFileSearch='report.pdf', got %+v", ar)
	}

	// 3. Long text input recommends Translate and File Search prominently
	longTxt := "how to diagnose memory leak in golang direct2d renderer"
	respLong := eng.QuerySync(longTxt)
	foundTr, foundFS := false, false
	for _, it := range respLong.Items {
		if it.Key == "suggest:translate" {
			foundTr = true
			if it.Primary().TranslateText != longTxt {
				t.Fatalf("translate suggestion lost full text: %q", it.Primary().TranslateText)
			}
		}
		if it.Key == "suggest:filesearch" {
			foundFS = true
			if it.Primary().OpenFileSearch != longTxt {
				t.Fatalf("filesearch suggestion lost full text: %q", it.Primary().OpenFileSearch)
			}
		}
	}
	if !foundTr || !foundFS {
		t.Fatalf("expected both translate (%v) and filesearch (%v) suggestions for long text; got %+v", foundTr, foundFS, respLong.Items)
	}
	if respLong.Items[0].Key != "suggest:translate" {
		t.Fatalf("expected translate suggestion ranked #1 for English sentence, got %q", respLong.Items[0].Key)
	}
}

func TestRecordSelectionExcludesLocalFilesFromRecent(t *testing.T) {
	st, err := OpenFrecencyStore(filepath.Join(t.TempDir(), "frecency.db"))
	if err != nil {
		t.Fatalf("OpenFrecencyStore: %v", err)
	}
	defer st.Close()

	eng := &Engine{frecency: st}
	eng.RecordSelection("readme", Item{
		Key:          "file:C:\\README.txt",
		ProviderID:   "files",
		Title:        "README.txt",
		CopyFilePath: `C:\README.txt`,
		IconKind:     IconFile,
	})
	eng.RecordSelection("qq", Item{
		Key:          "app:qq",
		ProviderID:   "apps",
		Title:        "QQ",
		LaunchTarget: `C:\QQ.exe`,
		IconKind:     IconApp,
	})

	items, total := eng.RecentItems(16)
	if total != 1 || len(items) != 1 || items[0].Key != "app:qq" {
		t.Fatalf("expected only app:qq in RecentItems, got total=%d items=%+v", total, items)
	}
}

func TestMatchTextNonASCIIUnicodeNoPanic(t *testing.T) {
	cases := []struct {
		query  string
		target string
		want   bool
	}{
		{"tw", "µTorrent Web", true},
		{"pg", "Pokémon Go", true},
		{"ut", "µTorrent", false},
		{"abc", "日本語 ABC テスト", true},
		{"kr", "한국어 KR App", true},
		{"qq", "腾讯QQ音乐", true},
	}
	for _, tc := range cases {
		ok, _, _ := MatchText(tc.query, tc.target)
		if ok != tc.want {
			t.Fatalf("MatchText(%q, %q) = %v, want %v", tc.query, tc.target, ok, tc.want)
		}
	}
}

func TestCutKeywordPrefixUnicodeCaseFoldingNoPanic(t *testing.T) {
	_, _ = cutKeywordPrefix("İtest hello", "i\u0307test")
	if arg, ok := cutKeywordPrefix("gh golang/go", "gh"); !ok || arg != "golang/go" {
		t.Fatalf("cutKeywordPrefix ASCII failed: ok=%v arg=%q", ok, arg)
	}
	if arg, ok := cutKeywordPrefix("搜 天气预报", "搜"); !ok || arg != "天气预报" {
		t.Fatalf("cutKeywordPrefix CJK failed: ok=%v arg=%q", ok, arg)
	}
}

func TestFormatWTDirArgSafeQuoting(t *testing.T) {
	if got := formatWTDirArg(""); got != "" {
		t.Fatalf("empty dir = %q, want empty", got)
	}
	if got := formatWTDirArg(`C:\`); got != `-d "C:\."` {
		t.Fatalf("root dir = %q, want -d \"C:\\.\"", got)
	}
	if got := formatWTDirArg(`D:\a;b\proj\`); got != `-d "D:\a\;b\proj"` {
		t.Fatalf("semicolon dir = %q", got)
	}
}

func TestEnumerateVisibleWindowsNoCallbackLeak(t *testing.T) {
	for i := 0; i < 20; i++ {
		_ = enumerateVisibleWindows()
	}
	if enumWindowsCB == 0 {
		t.Fatalf("expected package-level enumWindowsCB to be initialized")
	}
}
