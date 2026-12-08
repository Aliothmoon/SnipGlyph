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

	// Insert multi-megabyte blob payloads plus an animated GIF and verify List() stays sub-50ms
	// and searchable by "GIF" without scanning overflow pages.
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
	if elapsed > 250*time.Millisecond {
		t.Fatalf("List took %v on large blobs (overflow pages leaked into SELECT?)", elapsed)
	}
	if !items[0].Animated || items[0].ID != gifID {
		t.Fatalf("expected newest GIF item Animated=true, got %+v", items[0])
	}
	for _, sm := range items[1:] {
		if sm.Animated {
			t.Fatalf("expected static huge image Animated=false, got %+v", sm)
		}
	}
	// GIF items must also be discoverable when searching "GIF".
	if got := listIDs(t, s, DefaultTab, "GIF"); !slices.Equal(got, []int64{gifID}) {
		t.Fatalf("search GIF = %v, want [%d]", got, gifID)
	}

	// Optional read-only timing verification when SNIPGLYPH_BENCH_RO_DB points to a real database.
	if roPath := os.Getenv("SNIPGLYPH_BENCH_RO_DB"); roPath != "" {
		if fi, statErr := os.Stat(roPath); statErr == nil && fi.Size() > 0 {
			roStore, openErr := Open(roPath, 0)
			if openErr == nil {
				defer roStore.Close()
				t0 := time.Now()
				roItems, listErr := roStore.List(ctx, DefaultTab, "", 5500)
				roDur := time.Since(t0)
				t.Logf("real clipboard.db (%d MiB): List returned %d items in %v (err=%v)",
					fi.Size()>>20, len(roItems), roDur, listErr)
				if listErr != nil {
					t.Fatalf("real clipboard.db List failed: %v", listErr)
				}
			}
		}
	}
}
