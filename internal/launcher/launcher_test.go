//go:build windows

package launcher

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/encoding/simplifiedchinese"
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

func TestFrecencyAndQueryPicks(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "launcher.db")
	st, err := OpenFrecencyStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	st.Record("ch", "app:chrome")
	b1 := st.UsageBonus("app:chrome")
	if b1 <= 0 {
		t.Fatalf("usage bonus after one pick = %d, want > 0", b1)
	}
	st.Record("ch", "app:chrome")
	if b2 := st.UsageBonus("app:chrome"); b2 <= b1 {
		t.Fatalf("usage bonus after two picks = %d, want > %d", b2, b1)
	}
	if _, ok := st.QueryPickedAt(" CH ", "app:chrome"); !ok {
		t.Fatalf("pick under %q not found for the same query typed differently", "ch")
	}
	if _, ok := st.QueryPickedAt("chr", "app:chrome"); ok {
		t.Fatalf("pick under %q leaked to another query", "ch")
	}

	// Re-open from SQLite and verify persistence
	st.Close()
	st2, err := OpenFrecencyStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if _, ok := st2.QueryPickedAt("ch", "app:chrome"); !ok {
		t.Fatalf("pick under %q lost after reopening", "ch")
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
	for _, it := range respShort.Items {
		if it.ProviderID == ProviderFiles {
			t.Fatalf("expected zero disk file hits in ModeAll for privacy, got %+v", it)
		}
	}

	// 2. ModeFiles (`f report`) must pivot to dedicated secondary window instead of listing inline
	respFile := eng.QuerySync("f report.pdf")
	if len(respFile.Items) != 1 || respFile.Items[0].Key != "action:open_filesearch" || respFile.Items[0].Primary == nil {
		t.Fatalf("expected single secondary file search launch row, got %+v", respFile.Items)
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

func TestBestMatchesPutRecentlyUsedFirst(t *testing.T) {
	st, err := OpenFrecencyStore(filepath.Join(t.TempDir(), "frecency.db"))
	if err != nil {
		t.Fatalf("OpenFrecencyStore: %v", err)
	}
	defer st.Close()
	now := time.Now().Unix()
	for _, r := range []RecentRecord{
		{Key: "app:code", ProviderID: ProviderApps, Title: "Visual Studio Code", LastUsed: now - 3600},
		{Key: "app:cursor", ProviderID: ProviderApps, Title: "Cursor", LastUsed: now - 60},
		{Key: "app:calc", ProviderID: ProviderApps, Title: "Calendar", LastUsed: now - 30},
	} {
		st.RecordRecent(r)
	}
	eng := &Engine{frecency: st}
	items := []Item{
		{Key: "app:chrome", ProviderID: ProviderApps, Title: "Chrome", Score: 880, Quality: MatchPrefix},              // never used
		{Key: "app:code", ProviderID: ProviderApps, Title: "Visual Studio Code", Score: 700, Quality: MatchWordStart}, // used an hour ago
		{Key: "smart:calc", ProviderID: ProviderSmart, Title: "c = 299792458 m/s", Score: 1150},
		{Key: "app:cursor", ProviderID: ProviderApps, Title: "Cursor", Score: 860, Quality: MatchPrefix}, // used a minute ago
		{Key: "app:calc", ProviderID: ProviderApps, Title: "Calendar", Score: 450, Quality: MatchFuzzy},  // used just now
	}
	eng.applyRanking("c", items)
	var got []string
	for _, it := range items {
		got = append(got, it.Key)
	}
	want := []string{"smart:calc", "app:cursor", "app:code", "app:chrome", "app:calc"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("ranking = %v, want %v", got, want)
	}
}

func TestMatchQuality(t *testing.T) {
	cases := []struct {
		q, target string
		want      MatchQuality
	}{
		{"and", "GoLand", MatchInfix},
		{"land", "GoLand", MatchWordStart},
		{"gld", "GoLand", MatchFuzzy},
		{"and", "Android Studio", MatchPrefix},
		{"studio", "Android Studio", MatchWordStart},
		{"code", "VSCode", MatchWordStart},
		{"vc", "Visual Studio Code", MatchWordStart},
		{"365", "Office365", MatchWordStart},
		{"s", "Visual Studio", MatchWordStart}, // the "S" of Studio, not the "s" of Visual
		{"qq", "QQ", MatchExact},
		{"weixin", "微信", MatchExact},
		{"wx", "微信", MatchPrefix},
		{"wx", "企业微信", MatchWordStart},
		{"音乐", "QQ音乐", MatchWordStart},
		{"qq", "腾讯QQ", MatchWordStart},
		{"yinyue", "网易云音乐", MatchWordStart},
		{"inyue", "网易云音乐", MatchInfix},
	}
	for _, tc := range cases {
		m, ok := MatchAny(tc.q, tc.target)
		if !ok || m.Quality != tc.want {
			t.Errorf("MatchAny(%q, %q) = ok %v, quality %d, want %d", tc.q, tc.target, ok, m.Quality, tc.want)
		}
	}
	if m, ok := MatchAny("idea", "IntelliJ IDEA Ultimate", "JetBrains"); !ok || m.Quality != MatchWordStart || m.Indices == nil {
		t.Errorf("title match lost to the alias: %+v", m)
	}
	if m, ok := MatchAny("jetbrains", "IntelliJ IDEA Ultimate", "JetBrains"); !ok || m.Quality != MatchExact || m.Indices != nil {
		t.Errorf("exact alias match = %+v", m)
	}
}

func TestRankingPrefersWordStartsOverRecentlyUsedInfix(t *testing.T) {
	st, err := OpenFrecencyStore(filepath.Join(t.TempDir(), "frecency.db"))
	if err != nil {
		t.Fatalf("OpenFrecencyStore: %v", err)
	}
	defer st.Close()
	now := time.Now().Unix()
	for range 20 {
		st.Record("go", "app:goland")
	}
	st.RecordRecent(RecentRecord{Key: "app:goland", ProviderID: ProviderApps, Title: "GoLand", LastUsed: now - 60})
	st.RecordRecent(RecentRecord{Key: "app:qqmusic", ProviderID: ProviderApps, Title: "QQ音乐", LastUsed: now - 60})
	eng := &Engine{frecency: st}

	apps := map[string]string{
		"app:goland":  "GoLand",
		"app:android": "Android Studio",
		"app:command": "Command Prompt",
		"app:qq":      "QQ",
		"app:qqmusic": "QQ音乐",
		"app:notepad": "Notepad",
	}
	rank := func(q string) []string {
		var items []Item
		for key, title := range apps {
			if m, ok := MatchAny(q, title); ok {
				items = append(items, Item{Key: key, ProviderID: ProviderApps, Title: title, Score: m.Score + 40, Quality: m.Quality, MatchIndices: m.Indices})
			}
		}
		eng.applyRanking(q, items)
		var keys []string
		for _, it := range items {
			keys = append(keys, it.Key)
		}
		return keys
	}

	// "and" starts Android Studio but sits inside GoLand and Command: the recently and
	// often used GoLand must not jump the prefix match.
	if got := rank("and"); len(got) != 3 || got[0] != "app:android" || got[1] != "app:goland" {
		t.Fatalf(`rank("and") = %v, want Android Studio, then GoLand above Command Prompt`, got)
	}
	// "land" starts the "Land" of GoLand, so the recent item leads again.
	if got := rank("land"); len(got) == 0 || got[0] != "app:goland" {
		t.Fatalf(`rank("land") = %v, want GoLand first`, got)
	}
	// Typing the whole name beats a recently used item that merely starts with it.
	if got := rank("qq"); len(got) != 2 || got[0] != "app:qq" {
		t.Fatalf(`rank("qq") = %v, want QQ before the recently used QQ音乐`, got)
	}
	// Picking GoLand after typing "and" teaches the launcher that query.
	st.Record("and", "app:goland")
	if got := rank("and"); len(got) == 0 || got[0] != "app:goland" {
		t.Fatalf(`rank("and") after picking GoLand for it = %v, want GoLand first`, got)
	}
	st.Record("and", "app:android")
	st.mu.Lock()
	st.prefix["and"]["app:goland"] = usageRec{count: 3, lastUsed: now - 600} // picked earlier, more often
	st.mu.Unlock()
	if got := rank("and"); len(got) == 0 || got[0] != "app:android" {
		t.Fatalf(`rank("and") after picking Android Studio again = %v, want the last pick first`, got)
	}
}

func TestTypedShortcutKeywordBeatsRecentlyUsed(t *testing.T) {
	st, err := OpenFrecencyStore(filepath.Join(t.TempDir(), "frecency.db"))
	if err != nil {
		t.Fatalf("OpenFrecencyStore: %v", err)
	}
	defer st.Close()
	st.RecordRecent(RecentRecord{Key: "app:devin", ProviderID: ProviderApps, Title: "devin-desktop", LastUsed: time.Now().Unix() - 60})
	sp := NewShortcutsProvider([]CustomShortcut{{ID: "sc_1", Name: "钉钉", Keywords: []string{"dd"}, Target: `C:\DingTalk.exe`}})
	items := append(sp.Query(context.Background(), "dd", ModeAll),
		Item{Key: "app:devin", ProviderID: ProviderApps, Title: "devin-desktop", Score: 860})
	eng := &Engine{frecency: st}
	eng.applyRanking("dd", items)
	if items[0].Key != "shortcut:sc_1" {
		t.Fatalf("first result = %q, want the shortcut whose keyword was typed", items[0].Key)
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

func TestSmartCalculatorEdgeCasesAndNonHijack(t *testing.T) {
	sp := NewSmartProvider(nil, nil)

	// 1. Unary minus precedence: -2^2 = -4, (-2)^2 = 4, 2^-3 = 0.125
	mathCases := []struct {
		q    string
		want string
	}{
		{"-2^2", "-4"},
		{"(-2)^2", "4"},
		{"2^-3", "0.125"},
		{"1e6 + 500", "1000500"},
		{"1.5e-3 * 2", "0.003"},
		{"=1e-10", "1e-10"},
		{"0.1 + 0.2", "0.3"},
		{"300 k to c", "26.85 °C"},
		{"273.15 k to f", "32 °F"},
		{"32 f to k", "273.15 K"},
		{"0xFFFFFFFFFFFFFFFF to dec", "18446744073709551615"},
	}
	for _, tc := range mathCases {
		items := sp.Query(context.Background(), tc.q, ModeAll)
		if len(items) == 0 || items[0].Title != tc.want {
			got := "<none>"
			if len(items) > 0 {
				got = items[0].Title
			}
			t.Fatalf("SmartProvider(%q) = %q, want %q", tc.q, got, tc.want)
		}
	}

	// 2. Huge exponent must format in compact scientific notation instead of 300+ digits
	huge := sp.Query(context.Background(), "2^1000", ModeAll)
	if len(huge) == 0 || !strings.Contains(huge[0].Title, "e+") || len(huge[0].Title) > 24 {
		t.Fatalf("2^1000 formatted unexpectedly: %+v", huge)
	}

	// 3. Dates and hyphenated codes must NOT be hijacked as subtraction (unless '=' prefixed)
	for _, nonMath := range []string{"2026-12-09", "2024-01", "138-0000-0000"} {
		if items := sp.Query(context.Background(), nonMath, ModeAll); len(items) != 0 {
			t.Fatalf("SmartProvider(%q) hijacked non-math input: %+v", nonMath, items)
		}
	}
	if items := sp.Query(context.Background(), "=2026-12-09", ModeAll); len(items) == 0 || items[0].Title != "2005" {
		t.Fatalf("explicit '=2026-12-09' should evaluate to 2005, got %+v", items)
	}
}

func TestPinyinPolyphonesAndExpandedDict(t *testing.T) {
	cases := []struct {
		query  string
		target string
	}{
		{"wangyiyunyinyue", "网易云音乐"},
		{"wangyiyunyinle", "网易云音乐"},
		{"wyyyy", "网易云音乐"},
		{"wyyl", "网易云音乐"},
		{"chongqi", "重启资源管理器"},
		{"zhongqi", "重启资源管理器"},
		{"huohu", "火狐浏览器"},
		{"xunlei", "迅雷"},
		{"huorong", "火绒安全软件"},
	}
	for _, tc := range cases {
		if ok, _, _ := MatchText(tc.query, tc.target); !ok {
			t.Fatalf("MatchText(%q, %q) = false, want true", tc.query, tc.target)
		}
	}
}

func TestReadTextSnippetEncodingsAndSVGPreview(t *testing.T) {
	dir := t.TempDir()

	// 1. UTF-8 with BOM
	u8 := filepath.Join(dir, "u8.txt")
	_ = os.WriteFile(u8, append([]byte{0xEF, 0xBB, 0xBF}, []byte("你好 UTF-8\r\n第二行")...), 0o644)
	if got, ok := readTextSnippet(u8, 4096); !ok || got != "你好 UTF-8\n第二行" {
		t.Fatalf("UTF-8 BOM read = (%q, %v)", got, ok)
	}

	// 2. UTF-16 LE with BOM
	u16le := filepath.Join(dir, "u16le.txt")
	var b16 []byte
	b16 = append(b16, 0xFF, 0xFE)
	for _, r := range "Hello中文" {
		var tmp [2]byte
		binary.LittleEndian.PutUint16(tmp[:], uint16(r))
		b16 = append(b16, tmp[:]...)
	}
	_ = os.WriteFile(u16le, b16, 0o644)
	if got, ok := readTextSnippet(u16le, 4096); !ok || got != "Hello中文" {
		t.Fatalf("UTF-16LE BOM read = (%q, %v)", got, ok)
	}

	// 3. GBK / GB18030 Chinese file
	gbkPath := filepath.Join(dir, "gbk.txt")
	gbkBytes, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("测试中文GBK编码内容"))
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(gbkPath, gbkBytes, 0o644)
	if got, ok := readTextSnippet(gbkPath, 4096); !ok || got != "测试中文GBK编码内容" {
		t.Fatalf("GBK read = (%q, %v)", got, ok)
	}

	// 4. Binary file rejected
	binPath := filepath.Join(dir, "raw.bin")
	_ = os.WriteFile(binPath, []byte{0x7F, 'E', 'L', 'F', 0x00, 0x01, 0x02, 0x00, 0x00, 0xFF}, 0o644)
	if _, ok := readTextSnippet(binPath, 4096); ok {
		t.Fatalf("expected binary file to be rejected")
	}

	// 5. SVG recognized as previewable image
	if !isPreviewableImage("diagram.SVG") {
		t.Fatalf("expected .SVG to be previewable image")
	}
}

func TestFrecencyCapAsyncFlushAndPruneMissing(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "frecency.db")
	st, err := OpenFrecencyStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}

	// Create 2 real files and 1 missing file, plus 70 unpinned + 2 pinned records
	realExe := filepath.Join(dir, "real.exe")
	_ = os.WriteFile(realExe, []byte("stub"), 0o644)
	missingExe := filepath.Join(dir, "deleted.exe")

	st.RecordRecent(RecentRecord{Key: "app:pin1", ProviderID: ProviderApps, Title: "Pin 1", Target: realExe, LastUsed: 1})
	st.TogglePinRecent("app:pin1")
	st.RecordRecent(RecentRecord{Key: "app:pin2", ProviderID: ProviderApps, Title: "Pin 2", Target: realExe, LastUsed: 2})
	st.TogglePinRecent("app:pin2")

	for i := 1; i <= 70; i++ {
		st.RecordRecent(RecentRecord{
			Key:        fmt.Sprintf("app:u%d", i),
			ProviderID: ProviderApps,
			Title:      fmt.Sprintf("App %d", i),
			Target:     realExe,
			LastUsed:   int64(100 + i),
		})
	}
	st.RecordRecent(RecentRecord{Key: "app:gone", ProviderID: ProviderApps, Title: "Gone", Target: missingExe, LastUsed: 9999})

	recs, total := st.RecentItems(0)
	// Cap: 2 pinned + 64 unpinned = 66 total
	if total != 66 || len(recs) != 66 {
		t.Fatalf("expected 66 recent items (2 pinned + 64 unpinned), got total=%d len=%d", total, len(recs))
	}
	if !recs[0].Pinned || !recs[1].Pinned {
		t.Fatalf("expected pinned items preserved at front, got %+v %+v", recs[0], recs[1])
	}

	st.PruneMissingLocalTargets()
	recsAfter, totalAfter := st.RecentItems(0)
	if totalAfter != 65 || len(recsAfter) != 65 {
		t.Fatalf("expected deleted.exe pruned (65 left), got %d", totalAfter)
	}
	st.Close()

	// Re-open to verify async SQLite writes flushed cleanly on Close
	st2, err := OpenFrecencyStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	_, totalReopen := st2.RecentItems(0)
	if totalReopen != 65 {
		t.Fatalf("expected 65 persisted recent items after reopen, got %d", totalReopen)
	}
}

func TestDangerousSystemCommandsRequireConfirmAndDriveBackslashMode(t *testing.T) {
	sp := NewSystemProvider(nil)
	for _, kw := range []string{"sleep", "huishouzhan", "restart explorer"} {
		items := sp.Query(context.Background(), kw, ModeAll)
		if len(items) == 0 || items[0].ConfirmPrompt == "" {
			t.Fatalf("expected destructive system command %q to set ConfirmPrompt, got %+v", kw, items)
		}
	}
	if mode, _ := DetectMode(`f:\`); mode != ModeFiles {
		t.Fatalf("DetectMode(`f:\\`) = %v, want ModeFiles", mode)
	}
}

// A Store app recorded among recent items before Store apps had icons gets the shell's logo
// from its launch target; other records keep theirs.
func TestRecentStoreAppGetsIcon(t *testing.T) {
	e := &Engine{}
	const target = `shell:AppsFolder\Microsoft.WindowsNotepad_8wekyb3d8bbwe!App`
	it, ok := e.recentRecordToItem(RecentRecord{Key: "app:uwp:notepad", ProviderID: ProviderApps, Title: "记事本", Target: target})
	if !ok || it.IconPath != target {
		t.Fatalf("Store app record: ok=%v IconPath=%q; want the target %q", ok, it.IconPath, target)
	}
	it, _ = e.recentRecordToItem(RecentRecord{Key: "app:qq", ProviderID: ProviderApps, Title: "QQ", Target: `C:\QQ.lnk`, IconPath: `C:\QQ.lnk`})
	if it.IconPath != `C:\QQ.lnk` {
		t.Fatalf("shortcut record IconPath %q; want its own", it.IconPath)
	}
	it, _ = e.recentRecordToItem(RecentRecord{Key: "app:site", ProviderID: ProviderApps, Title: "site", Target: "https://example.com"})
	if it.IconPath != "" {
		t.Fatalf("URL record IconPath %q; want none", it.IconPath)
	}
}
