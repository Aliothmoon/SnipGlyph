//go:build windows

package ui

import (
	"image"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/launcher"
)

func TestLauncherFormatHelpers(t *testing.T) {
	if col, ok := parseHexColor("#1A2B3C"); !ok || col.A != 1 {
		t.Fatalf("parseHexColor(#1A2B3C) failed: ok=%v col=%+v", ok, col)
	}
	if _, ok := parseHexColor("invalid"); ok {
		t.Fatalf("expected invalid hex color to fail")
	}

	if got := formatFileBytesShort(512); got != "512 B" {
		t.Fatalf("formatFileBytesShort(512) = %q", got)
	}
	if got := formatFileBytesShort(2048); got != "2.0 KB" {
		t.Fatalf("formatFileBytesShort(2048) = %q", got)
	}
	if got := formatFileBytesShort(5 << 20); got != "5.0 MB" {
		t.Fatalf("formatFileBytesShort(5MB) = %q", got)
	}

	if got := formatMicros(420); got != "420 µs" {
		t.Fatalf("formatMicros(420) = %q", got)
	}
	if got := formatMicros(1500); got != "1.5 ms" {
		t.Fatalf("formatMicros(1500) = %q", got)
	}

	if got := formatCompactCount(1_250_000); got != "1.2M" && got != "1.3M" {
		t.Fatalf("formatCompactCount(1.25M) = %q", got)
	}
	if got := formatCompactCount(4200); got != "4.2K" {
		t.Fatalf("formatCompactCount(4200) = %q", got)
	}
	if got := formatIntWithCommas(0); got != "0" {
		t.Fatalf("formatIntWithCommas(0) = %q", got)
	}
	if got := formatIntWithCommas(987); got != "987" {
		t.Fatalf("formatIntWithCommas(987) = %q", got)
	}
	if got := formatIntWithCommas(10396279); got != "10,396,279" {
		t.Fatalf("formatIntWithCommas(10396279) = %q", got)
	}
}

func TestLauncherIconCacheKey(t *testing.T) {
	if k, byExt := iconCacheKey(`C:\Windows\notepad.exe`, false); byExt || k != `path:c:\windows\notepad.exe` {
		t.Fatalf("exe key = (%q, %v)", k, byExt)
	}
	if k, byExt := iconCacheKey(`C:\Docs\report.PDF`, false); !byExt || k != "ext:.pdf" {
		t.Fatalf("pdf key = (%q, %v)", k, byExt)
	}
	if k, byExt := iconCacheKey(`C:\Docs`, true); !byExt || k != "dir:" {
		t.Fatalf("dir key = (%q, %v)", k, byExt)
	}
}

func TestFileSearchWindowCloseOrReturn(t *testing.T) {
	var returned []string
	w := &FileSearchWindow{
		opts: FileSearchWindowOptions{
			OnReturnToLauncher: func(q string, _ image.Rectangle) {
				returned = append(returned, q)
			},
		},
		fromLauncher: true,
		returnQuery:  "hello world",
	}
	// Trigger closeOrReturn without a live UI loop: verify state reset and post behavior.
	shouldReturn, retQ := w.takeReturnToLauncher()
	if !shouldReturn || retQ != "hello world" {
		t.Fatalf("takeReturnToLauncher() = (%v, %q), want (true, %q)", shouldReturn, retQ, "hello world")
	}
	// Second call must not re-trigger after reset.
	shouldReturn2, retQ2 := w.takeReturnToLauncher()
	if shouldReturn2 || retQ2 != "" {
		t.Fatalf("second takeReturnToLauncher() = (%v, %q), want (false, \"\")", shouldReturn2, retQ2)
	}

	// Standalone open (from tray) must never return to launcher.
	w2 := &FileSearchWindow{
		opts: FileSearchWindowOptions{
			OnReturnToLauncher: func(q string, _ image.Rectangle) {
				returned = append(returned, q)
			},
		},
		fromLauncher: false,
		returnQuery:  "ignored",
	}
	if sr, _ := w2.takeReturnToLauncher(); sr {
		t.Fatalf("expected standalone FileSearchWindow not to return to launcher")
	}
	_ = returned
}

func TestComputeFilenameMatchIndices(t *testing.T) {
	got := computeFilenameMatchIndices("config_launcher.go", "ext:go launcher")
	// "launcher" starts at rune index 7..14
	want := []int{7, 8, 9, 10, 11, 12, 13, 14}
	if len(got) != len(want) {
		t.Fatalf("computeFilenameMatchIndices = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("computeFilenameMatchIndices[%d] = %d, want %d", i, got[i], want[i])
		}
	}
	// Pure operator queries highlight nothing
	if none := computeFilenameMatchIndices("notes.txt", "ext:txt size:>1kb"); len(none) != 0 {
		t.Fatalf("expected no match indices for operator-only query, got %v", none)
	}
}

func TestLauncherSearchUsesIconGridExceptInstantAnswers(t *testing.T) {
	l := &Launcher{
		resp: launcher.QueryResponse{
			Mode:     launcher.ModeAll,
			RawQuery: "qq",
			Items: []launcher.Item{
				{Key: "app:qq", ProviderID: launcher.ProviderApps, Title: "QQ"},
				{Key: "app:qqmusic", ProviderID: launcher.ProviderApps, Title: "QQ音乐"},
				{Key: "suggest:translate", ProviderID: launcher.ProviderSuggest, Title: "翻译"},
			},
		},
	}
	grid, total, kind := l.gridSection()
	if kind != gridKindSearch || total != 3 || len(grid) != 3 {
		t.Fatalf("gridSection() = (len %d, total %d, kind %d), want (3, 3, gridKindSearch)", len(grid), total, kind)
	}
	if list := l.lowerListItems(); len(list) != 0 {
		t.Fatalf("expected no row-list items for app search, got %d", len(list))
	}

	// Real smart/devtools instant answers stay in compact banner list while matching apps stay in icon grid.
	l.resp.RawQuery = "1+1"
	l.resp.Items = []launcher.Item{
		{Key: "smart:calc", ProviderID: launcher.ProviderSmart, Title: "= 2"},
		{Key: "dev:uuid", ProviderID: launcher.ProviderDevTools, Title: "uuid-1234"},
		{Key: "app:calc", ProviderID: launcher.ProviderApps, Title: "计算器"},
	}
	grid2, _, kind2 := l.gridSection()
	list2 := l.lowerListItems()
	if kind2 != gridKindSearch || len(grid2) != 1 || grid2[0].Key != "app:calc" {
		t.Fatalf("expected app in icon grid, got %+v", grid2)
	}
	if len(list2) != 2 || list2[0].Key != "smart:calc" || list2[1].Key != "dev:uuid" {
		t.Fatalf("expected smart+devtools answers in row banner, got %+v", list2)
	}
}

func TestLauncherTabCyclesModeTabs(t *testing.T) {
	var files []launcher.ActionResult
	l := NewLauncher(LauncherOptions{OnActionResult: func(res launcher.ActionResult) { files = append(files, res) }})
	steps := []struct {
		text string
		back bool
		want string
	}{
		{"cb notes", false, "w notes"},
		{"w notes", false, "notes"},
		{"notes", true, "w notes"},
		{"w notes", true, "cb notes"},
		{"v notes", false, "w notes"},
	}
	for _, s := range steps {
		l.ed.SetText(s.text)
		l.cycleMode(s.back)
		if got := l.ed.Text(); got != s.want {
			t.Fatalf("cycleMode(%q, back=%v) = %q, want %q", s.text, s.back, got, s.want)
		}
	}
	if len(files) != 0 {
		t.Fatalf("unexpected file search hand-off: %+v", files)
	}
	// The Files tab opens the file search window with the query, like clicking it.
	for _, s := range []struct {
		text string
		back bool
	}{{"notes", false}, {"cb notes", true}} {
		l.ed.SetText(s.text)
		l.cycleMode(s.back)
	}
	if len(files) != 2 || files[0].OpenFileSearch != "notes" || files[1].OpenFileSearch != "notes" {
		t.Fatalf("Files tab hand-offs = %+v, want two with query notes", files)
	}
}

func TestLauncherTabStepsThroughResultsInReadingOrder(t *testing.T) {
	l := &Launcher{
		resp: launcher.QueryResponse{
			Mode:     launcher.ModeAll,
			RawQuery: "c",
			Items: []launcher.Item{
				{Key: "smart:calc", ProviderID: launcher.ProviderSmart},
				{Key: "app:a", ProviderID: launcher.ProviderApps},
				{Key: "app:b", ProviderID: launcher.ProviderApps},
			},
		},
	}
	key := func() string {
		it, _ := l.activeSelectedItem()
		return it.Key
	}
	// Answer rows come first, then grid tiles, wrapping both ways.
	for _, want := range []string{"app:a", "app:b", "smart:calc", "app:a"} {
		l.moveSelectionLinear(1)
		if got := key(); got != want {
			t.Fatalf("Tab selected %q, want %q", got, want)
		}
	}
	for _, want := range []string{"smart:calc", "app:b"} {
		l.moveSelectionLinear(-1)
		if got := key(); got != want {
			t.Fatalf("Shift+Tab selected %q, want %q", got, want)
		}
	}
	// Starting from an invalid selection lands on the first (or last) result.
	l.inRecentGrid, l.selected = false, 9
	if l.moveSelectionLinear(-1); key() != "app:b" {
		t.Fatalf("Shift+Tab from no selection selected %q, want app:b", key())
	}
}

func TestLauncherDragsFromBlankChrome(t *testing.T) {
	l := NewLauncher(LauncherOptions{})
	l.ed.SetBounds(gfx.Rect{X: 12, Y: 8, W: 732, H: 44})
	l.modeRects[0] = gfx.Rect{X: 19, Y: 70, W: 50, H: 24}
	l.addScRect = gfx.Rect{X: 660, Y: 67, W: 84, H: 30}
	cases := []struct {
		name string
		x, y float32
		want host.HitResult
	}{
		{"search bar margin", 4, 4, host.HitCaption},
		{"search box", 100, 30, host.HitClient},
		{"search box right end", 740, 30, host.HitClient},
		{"blank mode strip", 400, 80, host.HitCaption},
		{"mode tab", 30, 80, host.HitClient},
		{"add shortcut", 700, 80, host.HitClient},
		{"results", 400, 200, host.HitClient},
	}
	for _, c := range cases {
		if got := l.hitTest(c.x, c.y); got != c.want {
			t.Errorf("hitTest(%s) = %v, want %v", c.name, got, c.want)
		}
	}
	// The registration form header drags; its fields do not.
	l.regOpen = true
	if got := l.hitTest(100, 30); got != host.HitCaption {
		t.Errorf("hitTest(reg header) = %v, want caption", got)
	}
	if got := l.hitTest(100, 120); got != host.HitClient {
		t.Errorf("hitTest(reg field) = %v, want client", got)
	}
}

func TestExtractShellIconHighResNoShortcutArrow(t *testing.T) {
	// Find a real .lnk in Windows Start Menu to verify clean 48x48 extraction via SHGetImageList.
	var lnkPath string
	roots := []string{
		filepath.Join(os.Getenv("ProgramData"), `Microsoft\Windows\Start Menu\Programs`),
		filepath.Join(os.Getenv("APPDATA"), `Microsoft\Windows\Start Menu\Programs`),
	}
	for _, root := range roots {
		if root == "" {
			continue
		}
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if strings.EqualFold(filepath.Ext(p), ".lnk") {
				lnkPath = p
				return filepath.SkipAll
			}
			return nil
		})
		if lnkPath != "" {
			break
		}
	}
	if lnkPath == "" {
		t.Skip("no .lnk shortcut found in Start Menu")
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := procLauncherCoInitEx.Call(0, coinitApartmentThreaded)
	if int32(hr) >= 0 {
		defer procLauncherCoUninit.Call()
	}

	img := extractShellIconNRGBA(lnkPath, false, false)
	if img == nil {
		t.Fatalf("extractShellIconNRGBA(%q) returned nil", lnkPath)
	}
	b := img.Bounds()
	t.Logf("extracted clean icon for %s: %dx%d", filepath.Base(lnkPath), b.Dx(), b.Dy())
	if b.Dx() < 48 || b.Dy() < 48 {
		t.Fatalf("expected 48x48 SHIL_EXTRALARGE icon, got %dx%d", b.Dx(), b.Dy())
	}
}

func TestFileSearchWindowPreviewSplitterAndClose(t *testing.T) {
	w := &FileSearchWindow{
		showPreview: true,
	}
	// Default width ~37% clamped [320, 430]
	if pw := w.computePreviewWidth(1080); pw < 399 || pw > 400 {
		t.Fatalf("default computePreviewWidth(1080) = %.1f, want ~399.6", pw)
	}
	// Custom dragged width respected and clamped cleanly
	w.previewWidth = 520
	if pw := w.computePreviewWidth(1080); pw != 520 {
		t.Fatalf("custom computePreviewWidth(1080) = %.1f, want 520", pw)
	}
	// Clamped so left table stays >= 320 DIP
	w.previewWidth = 900
	if pw := w.computePreviewWidth(1080); pw != 760 {
		t.Fatalf("clamped max computePreviewWidth(1080) = %.1f, want 760", pw)
	}
	// Splitter hit-test works across 10 DIP grab rail
	w.splitterX = 560
	w.splitterTop = 120
	w.splitterBottom = 600
	if !w.hitSplitter(556, 300) || !w.hitSplitter(564, 300) || w.hitSplitter(572, 300) {
		t.Fatalf("unexpected hitSplitter boundary behavior")
	}
	// Closing preview collapses width to 0, resets previewKey, and disables splitter hit
	w.previewKey = "file:sample.png"
	w.closePreview()
	if w.showPreview || w.computePreviewWidth(1080) != 0 || w.hitSplitter(560, 300) {
		t.Fatalf("expected closePreview() to hide preview and disable splitter")
	}
	if w.previewKey != "" {
		t.Fatalf("expected closePreview() to clear previewKey, got %q", w.previewKey)
	}
}

// Typing moves the selection back to the first result; refreshing the same query keeps
// the selected item.
func TestLauncherNewQuerySelectsFirstResult(t *testing.T) {
	l := NewLauncher(LauncherOptions{})
	grid := func(q string, keys ...string) launcher.QueryResponse {
		r := launcher.QueryResponse{Mode: launcher.ModeAll, RawQuery: q}
		for _, k := range keys {
			r.Items = append(r.Items, launcher.Item{Key: k, ProviderID: launcher.ProviderApps, Title: k})
		}
		return r
	}
	key := func() string {
		it, _ := l.activeSelectedItem()
		return it.Key
	}
	l.applyResponse(grid("q", "app:a", "app:b", "app:c"))
	l.moveSelectionLinear(1)
	if key() != "app:b" {
		t.Fatalf("selected %q, want app:b", key())
	}
	// app:b is still a result for the longer text, but the first result is selected.
	l.applyResponse(grid("qq", "app:x", "app:b"))
	if key() != "app:x" {
		t.Fatalf("after typing, selected %q, want the first result app:x", key())
	}
	// A refresh of the same text keeps the selected item, wherever it moved.
	l.moveSelectionLinear(1)
	l.applyResponse(grid("qq", "app:z", "app:x", "app:b"))
	if key() != "app:b" {
		t.Fatalf("after a refresh, selected %q, want app:b", key())
	}

	// Instant answers in the row list behave the same way.
	answers := func(q string, keys ...string) launcher.QueryResponse {
		r := launcher.QueryResponse{Mode: launcher.ModeAll, RawQuery: q}
		for _, k := range keys {
			r.Items = append(r.Items, launcher.Item{Key: k, ProviderID: launcher.ProviderSmart, Title: k})
		}
		return r
	}
	l.applyResponse(answers("1+", "smart:a", "smart:b"))
	l.moveSelectionLinear(1)
	l.applyResponse(answers("1+1", "smart:c", "smart:b"))
	if key() != "smart:c" {
		t.Fatalf("after typing, selected answer %q, want smart:c", key())
	}
}

func TestLauncherDoubleClickConfirmsArmedRow(t *testing.T) {
	ran := 0
	l := NewLauncher(LauncherOptions{})
	l.resp = launcher.QueryResponse{
		Mode:     launcher.ModeAll,
		RawQuery: "restart",
		Items: []launcher.Item{{
			Key:           "smart:restart",
			ProviderID:    launcher.ProviderSmart,
			ConfirmPrompt: "restart",
			Primary:       func() launcher.ActionResult { ran++; return launcher.ActionResult{} },
		}},
	}
	if len(l.lowerListItems()) != 1 {
		t.Fatalf("expected one list row, got %d", len(l.lowerListItems()))
	}
	l.listRect = gfx.Rect{X: 0, Y: 100, W: 600, H: float32(launcherRowH)}
	at := host.Event{Button: host.ButtonLeft, X: 50, Y: 110}

	// A double-click on a row with nothing armed does nothing more.
	dbl := at
	dbl.Kind = host.EventMouseDoubleClick
	l.handleEvent(dbl)
	if ran != 0 || l.confirmKey != "" {
		t.Fatalf("unarmed double-click: ran=%d armed=%q", ran, l.confirmKey)
	}

	// The first click arms the confirmation; the second, reported as a double-click,
	// confirms it.
	l.executeGivenItem(l.lowerListItems()[0], false)
	if ran != 0 || l.confirmKey != "smart:restart" {
		t.Fatalf("first click: ran=%d armed=%q", ran, l.confirmKey)
	}
	l.handleEvent(dbl)
	if ran != 1 {
		t.Fatalf("double-click on the armed row ran it %d times, want 1", ran)
	}
}
