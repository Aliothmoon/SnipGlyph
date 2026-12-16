package cliphist

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"SnipGlyph/internal/winclip"
)

func picture(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, color.NRGBA{uint8(x), uint8(y), 99, 255})
		}
	}
	return img
}

func pngOf(img image.Image) []byte {
	var b bytes.Buffer
	png.Encode(&b, img)
	return b.Bytes()
}

func TestSnapshotItem(t *testing.T) {
	pic := picture(640, 400)
	html := []byte("Version:0.9 <b>x</b>")

	text, err := Snapshot{Text: "hello", HTML: html, DIB: winclip.EncodeDIB(pic), Source: "excel.exe"}.Item()
	if err != nil || text.Kind != Text || text.Text != "hello" || !bytes.Equal(text.HTML, html) || text.PNG != nil {
		t.Errorf("text wins over a picture: %+v, %v", text, err)
	}

	fromDIB, err := Snapshot{DIB: winclip.EncodeDIB(pic), HTML: html, Files: []string{`C:\tmp\a.png`}}.Item()
	if err != nil || fromDIB.Kind != Image || fromDIB.Width != 640 || fromDIB.Height != 400 || len(fromDIB.PNG) == 0 {
		t.Fatalf("picture wins over files: %+v, %v", fromDIB.Kind, err)
	}
	thumb, err := png.Decode(bytes.NewReader(fromDIB.Thumb))
	if err != nil || thumb.Bounds().Dx() != 320 || thumb.Bounds().Dy() != 200 {
		t.Errorf("thumbnail %v, %v", thumb.Bounds(), err)
	}
	fromPNG, err := Snapshot{PNG: pngOf(pic)}.Item()
	if err != nil || !bytes.Equal(fromPNG.Hash, fromDIB.Hash) {
		t.Errorf("the same picture as PNG and as DIB hash differently (%v)", err)
	}

	files, err := Snapshot{Files: []string{`C:\a.txt`, `D:\b c\d.png`}}.Item()
	if err != nil || files.Kind != Files || !slices.Equal(files.Paths(), []string{`C:\a.txt`, `D:\b c\d.png`}) {
		t.Errorf("files %+v, %v", files, err)
	}

	for _, s := range []Snapshot{{}, {Text: " \r\n\t"}, {Private: true, Text: "password"}} {
		if _, err := s.Item(); !errors.Is(err, ErrSkip) {
			t.Errorf("%+v kept (%v)", s, err)
		}
	}
}

func TestPreview(t *testing.T) {
	got := Preview("\r\n  first   line\r\n\r\n\tsecond\tline \r\nthird\r\n", 2)
	if !slices.Equal(got, []string{"first line", "second line"}) {
		t.Errorf("Preview = %q", got)
	}
}

func openStore(t *testing.T, limit int) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "c.db"), limit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func textItem(s string) Item {
	it, _ := Snapshot{Text: s}.Item()
	return it
}

func listIDs(t *testing.T, s *Store, tab int64, query string) []int64 {
	t.Helper()
	items, err := s.List(context.Background(), tab, query, 100)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	return ids
}

func record(t *testing.T, s *Store, it Item) int64 {
	t.Helper()
	id, err := s.Record(context.Background(), it)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestRecordDedupesAndTrims(t *testing.T) {
	s := openStore(t, 3)
	ctx := context.Background()
	a := record(t, s, textItem("alpha"))
	b := record(t, s, textItem("bravo"))
	again := textItem("alpha")
	again.HTML = []byte("<i>alpha</i>")
	if id := record(t, s, again); id != a {
		t.Fatalf("copying alpha again made item %d, want %d", id, a)
	}
	if got := listIDs(t, s, DefaultTab, ""); !slices.Equal(got, []int64{a, b}) {
		t.Fatalf("order %v, want alpha moved to the top", got)
	}
	if it, _ := s.Get(ctx, a); string(it.HTML) != "<i>alpha</i>" {
		t.Errorf("formats not refreshed: %q", it.HTML)
	}

	// Pinned items do not count towards the limit and are never dropped.
	if err := s.SetPinned(ctx, b, true); err != nil {
		t.Fatal(err)
	}
	c := record(t, s, textItem("charlie"))
	d := record(t, s, textItem("delta"))
	e := record(t, s, textItem("echo"))
	if got := listIDs(t, s, DefaultTab, ""); !slices.Equal(got, []int64{b, e, d, c}) {
		t.Errorf("after trimming %v, want pinned bravo then echo delta charlie", got)
	}
}

func TestSearchEditAndTabs(t *testing.T) {
	s := openStore(t, 0)
	ctx := context.Background()
	hello := record(t, s, textItem("Hello, 世界"))
	weather := record(t, s, textItem("天气预报：明天晴"))
	if got := listIDs(t, s, DefaultTab, "hello"); !slices.Equal(got, []int64{hello}) {
		t.Errorf("search hello: %v", got)
	}
	if got := listIDs(t, s, DefaultTab, "天气"); !slices.Equal(got, []int64{weather}) {
		t.Errorf("search 天气: %v", got)
	}

	rich := textItem("rich")
	rich.HTML, rich.RTF = []byte("<b>rich</b>"), []byte(`{\rtf1 rich}`)
	id := record(t, s, rich)
	if err := s.SetText(ctx, id, "edited text"); err != nil {
		t.Fatal(err)
	}
	if it, _ := s.Get(ctx, id); it.Text != "edited text" || it.HTML != nil || it.RTF != nil {
		t.Errorf("after edit %+v", it)
	}
	if got := listIDs(t, s, DefaultTab, "edited"); !slices.Equal(got, []int64{id}) {
		t.Errorf("edited text not searchable: %v", got)
	}

	work, err := s.AddTab(ctx, "工作")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddTab(ctx, " 工作 "); !errors.Is(err, ErrTabExists) {
		t.Errorf("duplicate tab name: %v", err)
	}
	if err := s.MoveTo(ctx, hello, work.ID); err != nil {
		t.Fatal(err)
	}
	copied, err := s.CopyTo(ctx, weather, work.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := listIDs(t, s, work.ID, ""); !slices.Equal(got, []int64{copied, hello}) {
		t.Errorf("work tab %v", got)
	}
	if got := listIDs(t, s, DefaultTab, ""); slices.Contains(got, hello) || !slices.Contains(got, weather) {
		t.Errorf("default tab after move and copy %v", got)
	}
	if err := s.RenameTab(ctx, work.ID, "常用"); err != nil {
		t.Fatal(err)
	}
	tabs, _ := s.Tabs(ctx)
	if len(tabs) != 2 || tabs[0].ID != DefaultTab || tabs[0].Name != "剪贴板" || tabs[1].Name != "常用" {
		t.Errorf("tabs %+v", tabs)
	}
	if err := s.DeleteTab(ctx, DefaultTab); err == nil {
		t.Error("deleted the default tab")
	}
	if err := s.DeleteTab(ctx, work.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, hello); !errors.Is(err, ErrNotFound) {
		t.Errorf("items of a deleted tab survive: %v", err)
	}
}

func TestImageRoundTrip(t *testing.T) {
	s := openStore(t, 0)
	ctx := context.Background()
	pic, _ := Snapshot{DIB: winclip.EncodeDIB(picture(50, 30))}.Item()
	id := record(t, s, pic)
	items, _ := s.List(ctx, DefaultTab, "", 10)
	if len(items) != 1 || items[0].Kind != Image || !items[0].HasThumb || items[0].Width != 50 {
		t.Fatalf("listed %+v", items)
	}
	it, err := s.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	formats, err := Formats(it, false)
	if err != nil {
		t.Fatal(err)
	}
	var dib []byte
	for _, f := range formats {
		if f.Format == winclip.CFDIB {
			dib = f.Data
		}
	}
	back, err := winclip.DecodeDIB(dib)
	if err != nil || !bytes.Equal(back.Pix, picture(50, 30).Pix) {
		t.Errorf("pasted picture differs (%v)", err)
	}
}

func sampleAnimatedGIF(t *testing.T) []byte {
	t.Helper()
	pal := color.Palette{
		color.NRGBA{0, 0, 0, 0},
		color.NRGBA{220, 40, 40, 255},
		color.NRGBA{40, 180, 90, 255},
	}
	f0 := image.NewPaletted(image.Rect(0, 0, 24, 18), pal)
	for y := 0; y < 18; y++ {
		for x := 0; x < 12; x++ {
			f0.SetColorIndex(x, y, 1)
		}
	}
	f1 := image.NewPaletted(image.Rect(0, 0, 24, 18), pal)
	for y := 0; y < 18; y++ {
		for x := 12; x < 24; x++ {
			f1.SetColorIndex(x, y, 2)
		}
	}
	var buf bytes.Buffer
	err := gif.EncodeAll(&buf, &gif.GIF{
		Image:    []*image.Paletted{f0, f1},
		Delay:    []int{1, 8}, // 1cs -> clamped to 100ms; 8cs -> 80ms
		Disposal: []byte{gif.DisposalBackground, gif.DisposalNone},
		Config:   image.Config{ColorModel: pal, Width: 24, Height: 18},
	})
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestAnimatedGIFCaptureAndRoundTripFormats(t *testing.T) {
	gifRaw := sampleAnimatedGIF(t)

	// Verify GIF89a disposal + HTML5 delay clamping in DecodeGIFAnimation.
	frames, delays, origW, origH, err := winclip.DecodeGIFAnimation(gifRaw, 0)
	if err != nil || len(frames) != 2 || origW != 24 || origH != 18 {
		t.Fatalf("DecodeGIFAnimation: frames=%d size=%dx%d err=%v", len(frames), origW, origH, err)
	}
	if delays[0].Milliseconds() != 100 || delays[1].Milliseconds() != 80 {
		t.Fatalf("unexpected GIF delays: %v", delays)
	}
	if got := frames[1].NRGBAAt(2, 2); got.A != 0 {
		t.Fatalf("DisposalBackground did not clear previous frame rect: got %+v", got)
	}
	if got := frames[1].NRGBAAt(16, 2); got.G != 180 || got.A != 255 {
		t.Fatalf("Frame 1 right half pixel mismatch: got %+v", got)
	}

	// Case 1: NTQQ / WeChat copies a GIF87a/GIF89a emoji saved on disk with a fake .jpg extension
	// alongside 1-frame CF_DIB and <img src="file:///...jpg"> HTML!
	fakeJPGPath := filepath.Join(t.TempDir(), "dba9732b044aa0ab.jpg")
	if err := os.WriteFile(fakeJPGPath, gifRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	ntqqHTML := []byte(`<html><body><!--StartFragment--><img src="file:///` + fakeJPGPath + `"><!--EndFragment--></body></html>`)
	fromChat, err := Snapshot{
		DIB:    winclip.EncodeDIB(frames[0]),
		HTML:   ntqqHTML,
		Files:  []string{fakeJPGPath},
		Source: "QQ.exe",
	}.Item()
	if err != nil {
		t.Fatalf("Snapshot.Item from NTQQ .jpg-named GIF: %v", err)
	}
	if fromChat.Kind != Image || fromChat.Text != "GIF" || !winclip.IsGIFBytes(fromChat.PNG) || !bytes.Equal(fromChat.PNG, gifRaw) {
		t.Fatalf("expected raw animated GIF bytes preserved even with .jpg filename, got kind=%s text=%q len=%d isGIF=%v",
			fromChat.Kind, fromChat.Text, len(fromChat.PNG), winclip.IsGIFBytes(fromChat.PNG))
	}

	// Case 2: Retroactive recovery for legacy items already in clipboard.db where PNG holds 1-frame static PNG
	// and HTML holds <img src="file:///...jpg"> pointing to the GIF87a/GIF89a file on disk.
	legacyItem := Item{
		Kind: Image,
		PNG:  pngOf(frames[0]),
		HTML: ntqqHTML,
	}
	if recovered := ResolveGIFBytes(legacyItem); !bytes.Equal(recovered, gifRaw) {
		t.Fatalf("ResolveGIFBytes failed to recover GIF from legacy NTQQ HTML item: got len=%d", len(recovered))
	}

	// Case 3: Browser / app provides registered "GIF" / "image/gif" stream alongside static PNG.
	fromBrowser, err := Snapshot{
		GIF:    gifRaw,
		PNG:    pngOf(frames[0]),
		Source: "chrome.exe",
	}.Item()
	if err != nil || !bytes.Equal(fromBrowser.Hash, fromChat.Hash) {
		t.Fatalf("browser GIF item mismatch: err=%v", err)
	}

	// Persist in SQLite Store and verify Summary.Animated flag and round-trip Formats().
	s := openStore(t, 0)
	ctx := context.Background()
	id := record(t, s, fromChat)

	gifPath := filepath.Join(t.TempDir(), "sticker.gif")
	if err := os.WriteFile(gifPath, gifRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	explorerItem, err := Snapshot{Files: []string{gifPath}, Source: "explorer.exe"}.Item()
	if err != nil {
		t.Fatal(err)
	}
	fileID := record(t, s, explorerItem)

	listed, err := s.List(ctx, DefaultTab, "", 10)
	if err != nil || len(listed) != 2 {
		t.Fatalf("List: %+v, err=%v", listed, err)
	}
	for _, sm := range listed {
		if !sm.Animated {
			t.Errorf("expected Summary.Animated=true for item %d (kind=%s)", sm.ID, sm.Kind)
		}
	}

	storedGIF, err := s.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	fmts, err := Formats(storedGIF, false)
	if err != nil {
		t.Fatalf("Formats(storedGIF): %v", err)
	}
	var hasHDrop, hasGIFStream, hasDIB, hasPNG, hasHTML, hasText bool
	for _, f := range fmts {
		switch f.Format {
		case winclip.CFHDrop:
			paths, decErr := winclip.DecodeDrop(f.Data)
			if decErr != nil || len(paths) != 1 || !strings.EqualFold(filepath.Ext(paths[0]), ".gif") {
				t.Fatalf("expected materialized .gif CF_HDROP path (never .jpg), got %v (%v)", paths, decErr)
			}
			hasHDrop = true
		case cfGIF, cfMimeGIF:
			if bytes.Equal(f.Data, gifRaw) {
				hasGIFStream = true
			}
		case winclip.CFDIB:
			hasDIB = true
		case cfPNG:
			hasPNG = true
		case cfHTML:
			hasHTML = true
		case winclip.CFUnicodeText:
			hasText = true
		}
	}
	if !hasHDrop || !hasGIFStream {
		t.Fatalf("missing expected GIF clipboard formats: hdrop=%v gif=%v", hasHDrop, hasGIFStream)
	}
	if hasDIB || hasPNG || hasHTML || hasText {
		t.Fatalf("animated GIF Formats must not emit static bitmap/HTML/text: dib=%v png=%v html=%v text=%v",
			hasDIB, hasPNG, hasHTML, hasText)
	}
	if fmts[0].Format != winclip.CFHDrop {
		t.Fatalf("CF_HDROP must come first, got format %d first", fmts[0].Format)
	}

	// Verify Explorer-copied .gif Files item does NOT pollute CF_UNICODETEXT on normal paste,
	// while plain=true emits CF_UNICODETEXT file path.
	storedFile, err := s.Get(ctx, fileID)
	if err != nil {
		t.Fatal(err)
	}
	fileFmts, err := Formats(storedFile, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fileFmts {
		if f.Format == winclip.CFUnicodeText {
			t.Fatal("normal Files paste must not emit CF_UNICODETEXT alongside CF_HDROP")
		}
	}
	plainFmts, err := Formats(storedFile, true)
	if err != nil || len(plainFmts) != 1 || plainFmts[0].Format != winclip.CFUnicodeText {
		t.Fatalf("plain Files paste should emit CF_UNICODETEXT path, got %+v (%v)", plainFmts, err)
	}

	// Optional read-only verification on live Windows clipboard when SNIPGLYPH_VERIFY_LIVE_CLIP=1.
	if os.Getenv("SNIPGLYPH_VERIFY_LIVE_CLIP") == "1" {
		snap, rErr := Read(ctx)
		if rErr == nil {
			liveIt, iErr := snap.Item()
			if iErr == nil && winclip.IsGIFBytes(liveIt.PNG) {
				frms, dls, w, h, gErr := winclip.DecodeGIFAnimation(liveIt.PNG, 640)
				liveFmts, fErr := Formats(liveIt, false)
				var hdropPath string
				for _, f := range liveFmts {
					if f.Format == winclip.CFHDrop {
						if ps, _ := winclip.DecodeDrop(f.Data); len(ps) > 0 {
							hdropPath = ps[0]
						}
					}
				}
				t.Logf("LIVE CLIPBOARD VERIFIED: source=%q kind=%s text=%q bytes=%d orig=%dx%d frames=%d delay0=%v hdrop=%q gErr=%v fErr=%v",
					liveIt.Source, liveIt.Kind, liveIt.Text, len(liveIt.PNG), w, h, len(frms), dls[0], hdropPath, gErr, fErr)
			} else {
				t.Logf("LIVE CLIPBOARD SNAPSHOT: source=%q files=%v gifLen=%d iErr=%v", snap.Source, snap.Files, len(snap.GIF), iErr)
			}
		}
	}
}

func TestListSkipsLargePNGOverflowPages(t *testing.T) {
	s := openStore(t, 0)
	ctx := context.Background()

	// Insert multi-megabyte blob payloads plus an animated GIF and verify List() touches ONLY
	// the slim items metadata table via items_order index without scanning item_blobs.
	hugeBlob := bytes.Repeat([]byte{0x89, 0x50, 0x4E, 0x47, 0xAA, 0x55, 0xCC, 0x33}, 512*1024) // 4 MiB each
	for i := range 12 {
		_, err := s.Record(ctx, Item{
			Kind:   Image,
			PNG:    hugeBlob,
			Thumb:  []byte{1, 2, 3, 4},
			Width:  3840,
			Height: 2160,
			Hash:   []byte{byte(i + 1), 9, 9, 9},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	gifIt, err := Snapshot{GIF: sampleAnimatedGIF(t), Source: "WeChat.exe"}.Item()
	if err != nil {
		t.Fatal(err)
	}
	gifID := record(t, s, gifIt)

	start := time.Now()
	items, err := s.List(ctx, DefaultTab, "", 5500)
	elapsed := time.Since(start)
	if err != nil || len(items) != 13 {
		t.Fatalf("List err=%v len=%d", err, len(items))
	}
	if elapsed > 100*time.Millisecond {
		t.Fatalf("List took %v on split blob schema", elapsed)
	}
	if !items[0].Animated || items[0].ID != gifID {
		t.Fatalf("expected newest GIF item Animated=true, got %+v", items[0])
	}
	for _, sm := range items[1:] {
		if sm.Animated {
			t.Fatalf("expected static huge image Animated=false, got %+v", sm)
		}
	}
	if got := listIDs(t, s, DefaultTab, "GIF"); !slices.Equal(got, []int64{gifID}) {
		t.Fatalf("search GIF = %v, want [%d]", got, gifID)
	}

	// Verify EXPLAIN QUERY PLAN for List() uses items_order index and NEVER touches item_blobs or TEMP B-TREE.
	rows, err := s.db.QueryContext(ctx, `EXPLAIN QUERY PLAN
		SELECT id, kind, substr(text, 1, 400), width, height, source, pinned,
			has_rich <> 0, used, has_thumb <> 0,
			CASE kind WHEN 'files' THEN length(text) - length(replace(text, char(10), '')) + 1 ELSE 0 END,
			is_gif <> 0
		FROM items WHERE tab = ? ORDER BY pinned DESC, used DESC, id DESC LIMIT ?`, DefaultTab, 5500)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plans []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		plans = append(plans, detail)
	}
	planText := strings.Join(plans, " | ")
	t.Logf("List() QUERY PLAN: %s", planText)
	if !strings.Contains(planText, "items_order") || strings.Contains(planText, "item_blobs") || strings.Contains(planText, "TEMP B-TREE") {
		t.Fatalf("unexpected List() query plan: %s", planText)
	}
}

func TestMigrateV1ToV2SplitsBlobsAndCascades(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "v1.db")
	ctx := context.Background()

	// 1. Build a genuine v1 database containing monolithic items with inline + overflow blobs.
	rawDB, err := openRawSQLiteForTest(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	const v1Schema = `
CREATE TABLE tabs (
	id       INTEGER PRIMARY KEY AUTOINCREMENT,
	name     TEXT NOT NULL UNIQUE,
	position INTEGER NOT NULL
);
INSERT INTO tabs (id, name, position) VALUES (1, '剪贴板', 0);
INSERT INTO tabs (id, name, position) VALUES (2, '工作', 1);
CREATE TABLE items (
	id      INTEGER PRIMARY KEY AUTOINCREMENT,
	tab     INTEGER NOT NULL REFERENCES tabs(id) ON DELETE CASCADE,
	kind    TEXT NOT NULL,
	width   INTEGER NOT NULL DEFAULT 0,
	height  INTEGER NOT NULL DEFAULT 0,
	source  TEXT NOT NULL DEFAULT '',
	hash    BLOB NOT NULL,
	pinned  INTEGER NOT NULL DEFAULT 0,
	created INTEGER NOT NULL,
	used    INTEGER NOT NULL,
	text    TEXT NOT NULL DEFAULT '',
	html    BLOB,
	rtf     BLOB,
	thumb   BLOB,
	png     BLOB
);
CREATE INDEX items_order ON items(tab, pinned DESC, used DESC);
CREATE INDEX items_hash ON items(tab, hash);
CREATE VIRTUAL TABLE items_fts USING fts5(
	text, content='items', content_rowid='id', tokenize='trigram'
);
CREATE TRIGGER items_ai AFTER INSERT ON items BEGIN
	INSERT INTO items_fts(rowid, text) VALUES (new.id, new.text);
END;
PRAGMA user_version = 1;
`
	if _, err := rawDB.ExecContext(ctx, v1Schema); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	picBytes := pngOf(picture(40, 24))
	thumbBytes := pngOf(picture(20, 12))
	gifBytes := sampleAnimatedGIF(t)
	if _, err := rawDB.ExecContext(ctx,
		`INSERT INTO items (id, tab, kind, width, height, source, hash, pinned, created, used, text, html, rtf, thumb, png)
		 VALUES (10, 1, 'text', 0, 0, 'code.exe', X'01', 0, 1000, 1000, 'plain note', NULL, NULL, NULL, NULL),
		        (11, 1, 'text', 0, 0, 'chrome.exe', X'02', 1, 2000, 2000, 'rich hello world', ?, ?, NULL, NULL),
		        (12, 1, 'image', 40, 24, 'snip.exe', X'03', 0, 3000, 3000, '', NULL, NULL, ?, ?),
		        (13, 2, 'image', 24, 18, 'QQ.exe', X'04', 0, 4000, 4000, 'GIF', NULL, NULL, ?, ?)`,
		[]byte("<b>rich</b>"), []byte(`{\rtf1 rich}`),
		thumbBytes, picBytes,
		thumbBytes, gifBytes,
	); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	rawDB.Close()

	// 2. Open with Store (triggers migrateV1ToV2).
	s, err := Open(dbPath, 10)
	if err != nil {
		t.Fatalf("Open(v1 db): %v", err)
	}
	defer s.Close()

	var ver int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&ver); err != nil || ver != 3 {
		t.Fatalf("expected user_version=3 (v1 -> v2 -> v3), got %d (err=%v)", ver, err)
	}

	// Verify foreign_key_check is 100% clean and plain-text row did not allocate an item_blobs row.
	fkRows, err := s.db.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	if fkRows.Next() {
		fkRows.Close()
		t.Fatal("PRAGMA foreign_key_check reported violations after v1->v2 migration")
	}
	fkRows.Close()

	var blobCount int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM item_blobs").Scan(&blobCount); err != nil || blobCount != 3 {
		t.Fatalf("expected 3 item_blobs rows (skipping plain text), got %d (err=%v)", blobCount, err)
	}

	// Verify metadata, FTS5 search, Thumb(), Get(), CopyTo(), SetText(), Delete(), and DeleteTab() cascade!
	list1, err := s.List(ctx, DefaultTab, "", 10)
	if err != nil || len(list1) != 3 {
		t.Fatalf("List tab 1: %+v (%v)", list1, err)
	}
	if !list1[0].Pinned || !list1[0].Rich || list1[1].Kind != Image || !list1[1].HasThumb {
		t.Fatalf("unexpected migrated metadata: %+v", list1)
	}
	list2, err := s.List(ctx, 2, "", 10)
	if err != nil || len(list2) != 1 || !list2[0].Animated {
		t.Fatalf("List tab 2 GIF metadata: %+v (%v)", list2, err)
	}
	if got := listIDs(t, s, DefaultTab, "hello"); !slices.Equal(got, []int64{11}) {
		t.Fatalf("FTS search after v1->v2 rebuild = %v, want [11]", got)
	}
	gotThumb, err := s.Thumb(ctx, 12)
	if err != nil || !bytes.Equal(gotThumb, thumbBytes) {
		t.Fatalf("Thumb(12) mismatch: err=%v", err)
	}
	gotImg, err := s.Get(ctx, 12)
	if err != nil || !bytes.Equal(gotImg.PNG, picBytes) || !bytes.Equal(gotImg.Thumb, thumbBytes) {
		t.Fatalf("Get(12) mismatch: err=%v", err)
	}

	// CopyTo must duplicate both items and item_blobs.
	copiedID, err := s.CopyTo(ctx, 13, DefaultTab)
	if err != nil {
		t.Fatalf("CopyTo(13): %v", err)
	}
	copiedIt, err := s.Get(ctx, copiedID)
	if err != nil || !bytes.Equal(copiedIt.PNG, gifBytes) {
		t.Fatalf("Get(copied %d) lost GIF blob: err=%v", copiedID, err)
	}

	// SetText on rich item 11 must drop its item_blobs row.
	if err := s.SetText(ctx, 11, "now plain"); err != nil {
		t.Fatal(err)
	}
	edited11, err := s.Get(ctx, 11)
	if err != nil || edited11.HTML != nil || edited11.RTF != nil {
		t.Fatalf("SetText did not clear blobs: %+v (%v)", edited11, err)
	}

	// Delete(12) and DeleteTab(2) must cascade-delete from item_blobs!
	if err := s.Delete(ctx, 12); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteTab(ctx, 2); err != nil {
		t.Fatal(err)
	}
	// Only copiedID in DefaultTab should still have a row in item_blobs!
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM item_blobs").Scan(&blobCount); err != nil || blobCount != 1 {
		t.Fatalf("expected ON DELETE CASCADE to leave exactly 1 item_blobs row, got %d (err=%v)", blobCount, err)
	}
}

func TestTrimTrailingPostVacuumPages(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "padded.db")
	s, err := Open(dbPath, 100)
	if err != nil {
		t.Fatal(err)
	}
	record(t, s, textItem("compact me"))
	s.Close()

	origFi, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	origSize := origFi.Size()

	// Append 2 MiB of dead trailing bytes simulating a Windows mmap-blocked SetEndOfFile after online VACUUM.
	f, err := os.OpenFile(dbPath, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(make([]byte, 2<<20)); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	s2, err := Open(dbPath, 100)
	if err != nil {
		t.Fatal(err)
	}
	var integrity string
	if err := s2.db.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		s2.Close()
		t.Fatalf("integrity_check = %q (%v)", integrity, err)
	}
	s2.Close()

	afterFi, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if afterFi.Size() != origSize {
		t.Fatalf("expected physical size trimmed back to %d, got %d", origSize, afterFi.Size())
	}
}

func TestListFilteredSourcesUpdateOCRAndExport(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, 50)

	t1, _ := Snapshot{Text: "hello world", Source: "Notepad.exe"}.Item()
	t2, _ := Snapshot{Text: "Visit https://example.com/docs for details", Source: "chrome.exe"}.Item()
	f1, _ := Snapshot{Files: []string{`C:\work\spec.pdf`}, Source: "explorer.exe"}.Item()
	i1, _ := Snapshot{PNG: pngOf(picture(120, 80)), Source: "SnipGlyph.exe"}.Item()

	if _, err := s.Record(ctx, t1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Record(ctx, t2); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Record(ctx, f1); err != nil {
		t.Fatal(err)
	}
	imgID, err := s.Record(ctx, i1)
	if err != nil {
		t.Fatal(err)
	}

	// Update OCR text for the image item and verify FTS search finds the image.
	if err := s.UpdateOCRText(ctx, imgID, "发票号码 INV-2026-8848 金额 128.00"); err != nil {
		t.Fatalf("UpdateOCRText: %v", err)
	}
	found, err := s.ListFiltered(ctx, DefaultTab, "INV-2026", Filter{Kind: Image}, 20)
	if err != nil {
		t.Fatalf("ListFiltered OCR search: %v", err)
	}
	if len(found) != 1 || found[0].ID != imgID || !strings.Contains(found[0].Preview, "INV-2026-8848") {
		t.Fatalf("expected OCR-indexed image, got %+v", found)
	}

	// Filter by LinkOnly
	links, err := s.ListFiltered(ctx, DefaultTab, "", Filter{LinkOnly: true}, 20)
	if err != nil {
		t.Fatalf("ListFiltered LinkOnly: %v", err)
	}
	if len(links) != 1 || !strings.Contains(links[0].Preview, "https://example.com") {
		t.Fatalf("expected 1 link item, got %+v", links)
	}

	// Filter by Source (case-insensitive)
	bySrc, err := s.ListFiltered(ctx, DefaultTab, "", Filter{Source: "notepad.exe"}, 20)
	if err != nil {
		t.Fatalf("ListFiltered Source: %v", err)
	}
	if len(bySrc) != 1 || bySrc[0].Source != "Notepad.exe" {
		t.Fatalf("expected 1 Notepad item, got %+v", bySrc)
	}

	// Distinct Sources list
	sources, err := s.Sources(ctx, DefaultTab)
	if err != nil {
		t.Fatalf("Sources: %v", err)
	}
	if len(sources) != 4 {
		t.Fatalf("expected 4 distinct sources, got %v", sources)
	}

	// ExportRecords + Markdown/JSON formatting
	recs, err := s.ExportRecords(ctx, DefaultTab, "", Filter{}, 100)
	if err != nil {
		t.Fatalf("ExportRecords: %v", err)
	}
	if len(recs) != 4 {
		t.Fatalf("expected 4 export records, got %d", len(recs))
	}
	md := FormatMarkdown(recs)
	if !strings.Contains(md, "INV-2026-8848") || !strings.Contains(md, "https://example.com/docs") {
		t.Fatalf("unexpected markdown export:\n%s", md)
	}
	js, err := FormatJSON(recs)
	if err != nil || !strings.Contains(string(js), "INV-2026-8848") {
		t.Fatalf("unexpected json export: err=%v body=%s", err, string(js))
	}
}

func TestListFilteredAllTabsAndPagination(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, 100)

	workTab, err := s.AddTab(ctx, "工作")
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		it, _ := Snapshot{Text: "default-note-" + string(rune('A'+i)), Source: "notepad.exe"}.Item()
		if _, err := s.Record(ctx, it); err != nil {
			t.Fatal(err)
		}
	}
	workItem, _ := Snapshot{Text: "secret-cross-tab-error-E409", Source: "code.exe"}.Item()
	workID, err := s.Record(ctx, workItem)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MoveTo(ctx, workID, workTab.ID); err != nil {
		t.Fatal(err)
	}

	// Single-tab search on DefaultTab should not find the moved work item.
	single, err := s.ListFiltered(ctx, DefaultTab, "E409", Filter{}, 20)
	if err != nil || len(single) != 0 {
		t.Fatalf("expected 0 in DefaultTab, got %+v err=%v", single, err)
	}
	// AllTabs search MUST find it across tabs.
	across, err := s.ListFiltered(ctx, DefaultTab, "E409", Filter{AllTabs: true}, 20)
	if err != nil || len(across) != 1 || across[0].ID != workID {
		t.Fatalf("expected 1 in AllTabs search, got %+v err=%v", across, err)
	}
	// Sources(ctx, 0) returns sources across all tabs.
	allSrc, err := s.Sources(ctx, 0)
	if err != nil || len(allSrc) != 2 {
		t.Fatalf("expected 2 sources across all tabs, got %v err=%v", allSrc, err)
	}

	// Pagination via Offset
	p1, err := s.ListFiltered(ctx, DefaultTab, "", Filter{}, 2)
	if err != nil || len(p1) != 2 {
		t.Fatalf("page 1: len=%d err=%v", len(p1), err)
	}
	p2, err := s.ListFiltered(ctx, DefaultTab, "", Filter{Offset: 2}, 2)
	if err != nil || len(p2) != 2 {
		t.Fatalf("page 2: len=%d err=%v", len(p2), err)
	}
	if p1[0].ID == p2[0].ID || p1[1].ID == p2[0].ID {
		t.Fatalf("pagination pages overlapped: p1=%v p2=%v", p1, p2)
	}
}

func TestRemoveAndRestore(t *testing.T) {
	s := openStore(t, 0)
	ctx := context.Background()
	rich := textItem("rich 撤销 text")
	rich.HTML = []byte("<b>rich</b>")
	a := record(t, s, rich)
	b := record(t, s, textItem("newer"))
	if err := s.SetPinned(ctx, a, true); err != nil {
		t.Fatal(err)
	}
	before := listIDs(t, s, DefaultTab, "")

	r, err := s.Remove(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if got := listIDs(t, s, DefaultTab, ""); !slices.Equal(got, []int64{b}) {
		t.Fatalf("after remove: %v", got)
	}
	if id, err := s.Restore(ctx, r); err != nil || id != a {
		t.Fatalf("restore = %d, %v; want %d", id, err, a)
	}
	if got := listIDs(t, s, DefaultTab, ""); !slices.Equal(got, before) {
		t.Errorf("order after restore: %v, want %v (pinned item back on top)", got, before)
	}
	if got := listIDs(t, s, DefaultTab, "撤销"); !slices.Equal(got, []int64{a}) {
		t.Errorf("restored text not searchable: %v", got)
	}
	if it, err := s.Get(ctx, a); err != nil || string(it.HTML) != "<b>rich</b>" || !it.Pinned {
		t.Errorf("restored item lost its payload or pin: %+v, %v", it, err)
	}

	// Copied again before the undo: the new copy stays and no duplicate appears.
	r, _ = s.Remove(ctx, b)
	again := record(t, s, textItem("newer"))
	if id, err := s.Restore(ctx, r); err != nil || id != again {
		t.Errorf("restore over a fresh copy = %d, %v; want %d", id, err, again)
	}

	// The item's tab was deleted meanwhile: it returns to the default tab.
	work, err := s.AddTab(ctx, "工作")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MoveTo(ctx, a, work.ID); err != nil {
		t.Fatal(err)
	}
	r, _ = s.Remove(ctx, a)
	if err := s.DeleteTab(ctx, work.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Restore(ctx, r); err != nil {
		t.Fatal(err)
	}
	if got := listIDs(t, s, DefaultTab, "撤销"); !slices.Equal(got, []int64{a}) {
		t.Errorf("item of a deleted tab not back in the default tab: %v", got)
	}
	if _, err := s.Remove(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Errorf("remove missing = %v, want ErrNotFound", err)
	}
}

func TestNotesAreSearchable(t *testing.T) {
	s := openStore(t, 0)
	ctx := context.Background()
	a := record(t, s, textItem("SELECT * FROM orders"))
	b := record(t, s, textItem("another snippet"))
	if err := s.SetNote(ctx, a, "  上线前跑的  对账\nSQL  "); err != nil {
		t.Fatal(err)
	}
	items, err := s.List(ctx, DefaultTab, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.ID == a && it.Note != "上线前跑的 对账 SQL" {
			t.Errorf("note = %q, want it on one line with spaces collapsed", it.Note)
		}
	}
	for _, q := range []string{"对账", "上线前", "对账 orders", "sql"} {
		if got := listIDs(t, s, DefaultTab, q); !slices.Equal(got, []int64{a}) {
			t.Errorf("search %q = %v, want [%d] (found through the note)", q, got, a)
		}
	}
	if got := listIDs(t, s, DefaultTab, "snippet"); !slices.Equal(got, []int64{b}) {
		t.Errorf("text search broke: %v", got)
	}

	work, err := s.AddTab(ctx, "工作")
	if err != nil {
		t.Fatal(err)
	}
	cp, err := s.CopyTo(ctx, a, work.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := listIDs(t, s, work.ID, "对账"); !slices.Equal(got, []int64{cp}) {
		t.Errorf("a copy lost its note: %v", got)
	}
	r, _ := s.Remove(ctx, a)
	if _, err := s.Restore(ctx, r); err != nil {
		t.Fatal(err)
	}
	if got := listIDs(t, s, DefaultTab, "对账"); !slices.Equal(got, []int64{a}) {
		t.Errorf("undoing a delete lost the note: %v", got)
	}
	recs, err := s.ExportRecords(ctx, DefaultTab, "对账", Filter{}, 0)
	if err != nil || len(recs) != 1 || !strings.Contains(FormatMarkdown(recs), "备注：上线前跑的") {
		t.Errorf("export lost the note: %+v, %v", recs, err)
	}

	if err := s.SetNote(ctx, a, " "); err != nil {
		t.Fatal(err)
	}
	if got := listIDs(t, s, DefaultTab, "对账"); len(got) != 0 {
		t.Errorf("cleared note still found: %v", got)
	}
	if err := s.SetNote(ctx, 9999, "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("note on a missing item = %v, want ErrNotFound", err)
	}
}

// A version 2 database (before notes) opens with its items still searchable and takes notes.
func TestMigrateV2ToV3AddsNotes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v2.db")
	db, err := openRawSQLiteForTest(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
CREATE TABLE tabs (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, position INTEGER NOT NULL);
INSERT INTO tabs (id, name, position) VALUES (1, '剪贴板', 0);
CREATE TABLE items (
	id INTEGER PRIMARY KEY AUTOINCREMENT, tab INTEGER NOT NULL REFERENCES tabs(id) ON DELETE CASCADE,
	kind TEXT NOT NULL, width INTEGER NOT NULL DEFAULT 0, height INTEGER NOT NULL DEFAULT 0,
	source TEXT NOT NULL DEFAULT '', hash BLOB NOT NULL, pinned INTEGER NOT NULL DEFAULT 0,
	has_rich INTEGER NOT NULL DEFAULT 0, has_thumb INTEGER NOT NULL DEFAULT 0, is_gif INTEGER NOT NULL DEFAULT 0,
	created INTEGER NOT NULL, used INTEGER NOT NULL, text TEXT NOT NULL DEFAULT ''
);
CREATE TABLE item_blobs (item_id INTEGER PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE, thumb BLOB, html BLOB, rtf BLOB, png BLOB);
CREATE VIRTUAL TABLE items_fts USING fts5(text, content='items', content_rowid='id', tokenize='trigram');
CREATE TRIGGER items_ai AFTER INSERT ON items BEGIN
	INSERT INTO items_fts(rowid, text) VALUES (new.id, new.text);
END;
INSERT INTO items (tab, kind, hash, created, used, text) VALUES (1, 'text', x'01', 1, 1, '迁移之前的旧条目');
PRAGMA user_version = 2;
`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err := Open(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	got := listIDs(t, s, DefaultTab, "旧条目")
	if len(got) != 1 {
		t.Fatalf("old item not searchable after migration: %v", got)
	}
	if err := s.SetNote(ctx, got[0], "迁移后的备注"); err != nil {
		t.Fatal(err)
	}
	if again := listIDs(t, s, DefaultTab, "后的备"); !slices.Equal(again, got) {
		t.Errorf("note not searchable after migration: %v", again)
	}
}

func TestClearUnpinnedKeepsPinnedAndCustomTabs(t *testing.T) {
	s := openStore(t, 50)
	ctx := context.Background()

	unpinned1 := record(t, s, textItem("temp one"))
	pinned := record(t, s, textItem("keep pinned"))
	unpinned2 := record(t, s, textItem("temp two"))
	if err := s.SetPinned(ctx, pinned, true); err != nil {
		t.Fatal(err)
	}
	tab, err := s.AddTab(ctx, "Snippets")
	if err != nil {
		t.Fatal(err)
	}
	inCustom := record(t, s, textItem("in custom tab"))
	if err := s.MoveTo(ctx, inCustom, tab.ID); err != nil {
		t.Fatal(err)
	}
	_ = unpinned1
	_ = unpinned2

	n, err := s.ClearUnpinned(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("ClearUnpinned deleted %d, want 2", n)
	}
	if got := listIDs(t, s, DefaultTab, ""); !slices.Equal(got, []int64{pinned}) {
		t.Fatalf("default tab after ClearUnpinned = %v, want [%d]", got, pinned)
	}
	if got := listIDs(t, s, tab.ID, ""); !slices.Equal(got, []int64{inCustom}) {
		t.Fatalf("custom tab after ClearUnpinned = %v, want [%d]", got, inCustom)
	}
	// FTS index must also drop deleted entries.
	if got := listIDs(t, s, DefaultTab, "temp"); len(got) != 0 {
		t.Fatalf("deleted unpinned text still matched FTS: %v", got)
	}
}

func TestPruneOlderThanRespectsUsedPinnedAndCustomTabs(t *testing.T) {
	s := openStore(t, 50)
	ctx := context.Background()

	now := time.Now().Truncate(time.Millisecond)
	oldTime := now.Add(-10 * time.Hour)
	freshTime := now.Add(-2 * time.Hour)
	cutoff := now.Add(-6 * time.Hour)

	oldUnpinned := record(t, s, textItem("old unpinned"))
	oldPinned := record(t, s, textItem("old pinned"))
	freshUnpinned := record(t, s, textItem("fresh unpinned"))
	if err := s.SetPinned(ctx, oldPinned, true); err != nil {
		t.Fatal(err)
	}
	tab, err := s.AddTab(ctx, "Favorites")
	if err != nil {
		t.Fatal(err)
	}
	oldCustom := record(t, s, textItem("old custom"))
	if err := s.MoveTo(ctx, oldCustom, tab.ID); err != nil {
		t.Fatal(err)
	}

	// Backdate timestamps directly to test deterministic age cutoff.
	for _, id := range []int64{oldUnpinned, oldPinned, oldCustom} {
		if _, err := s.db.ExecContext(ctx, `UPDATE items SET created = ?, used = ? WHERE id = ?`, oldTime.UnixMilli(), oldTime.UnixMilli(), id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE items SET created = ?, used = ? WHERE id = ?`, freshTime.UnixMilli(), freshTime.UnixMilli(), freshUnpinned); err != nil {
		t.Fatal(err)
	}

	if c, err := s.CountOlderThan(ctx, cutoff); err != nil || c != 1 {
		t.Fatalf("CountOlderThan = (%d, %v), want (1, nil)", c, err)
	}
	n, err := s.PruneOlderThan(ctx, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("PruneOlderThan deleted %d, want 1", n)
	}
	if c, err := s.CountOlderThan(ctx, cutoff); err != nil || c != 0 {
		t.Fatalf("CountOlderThan after prune = (%d, %v), want (0, nil)", c, err)
	}
	if got := listIDs(t, s, DefaultTab, ""); !slices.Equal(got, []int64{oldPinned, freshUnpinned}) {
		t.Fatalf("default tab after prune = %v, want [%d %d]", got, oldPinned, freshUnpinned)
	}
	if got := listIDs(t, s, tab.ID, ""); !slices.Equal(got, []int64{oldCustom}) {
		t.Fatalf("custom tab after prune = %v, want [%d]", got, oldCustom)
	}
}
