package save

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExpandTemplateAndModifiers(t *testing.T) {
	now := time.Date(2026, 12, 7, 21, 5, 9, 123000000, time.Local)
	meta := Meta{
		Now:         now,
		WindowTitle: `Hello:World/Test*File?Name`,
		ProcessName: "Code.exe",
		Width:       1920,
		Height:      1080,
	}

	got := ExpandTemplate(`SnipGlyph_$yyyy-MM-dd_HH-mm-ss$_%process!%_%title#11%_%width%x%height%.png`, meta, false)
	if !strings.HasPrefix(got, "SnipGlyph_2026-12-07_21-05-09_Code_Hello-World_1920x1080.png") {
		t.Fatalf("unexpected filename expansion: %q", got)
	}

	// Escaped $$ and %%
	esc := ExpandTemplate(`cost_$$100_%%ok_%os%.png`, meta, false)
	if esc != "cost_$100_%ok_windows.png" {
		t.Fatalf("escaped expansion got %q", esc)
	}

	// Full path preserves directory separators while sanitizing filename.
	full := ExpandTemplate(`C:\Temp\Shots\Shot_%process!#3%_$yyyy$.png`, meta, true)
	if !strings.HasSuffix(full, filepath.Join("Shots", "Shot_Cod_2026.png")) {
		t.Fatalf("full path expansion got %q", full)
	}
}

func TestEncodeMultiFormatAndEXIF(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 24, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 24; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 4, G: 133, B: 247, A: 200})
		}
	}

	opts := EncodeOptions{Quality: 90, WriteEXIF: true, AppVersion: "SnipGlyph-Test"}
	pngBytes, err := Encode(img, FormatPNG, opts)
	if err != nil || !bytes.Contains(pngBytes, []byte("eXIf")) {
		t.Fatalf("PNG EXIF failed: err=%v len=%d", err, len(pngBytes))
	}
	jpgBytes, err := Encode(img, FormatJPG, opts)
	if err != nil || !bytes.Contains(jpgBytes, []byte("Exif\x00\x00")) {
		t.Fatalf("JPG EXIF failed: err=%v len=%d", err, len(jpgBytes))
	}
	bmpBytes, err := Encode(img, FormatBMP, opts)
	if err != nil || !bytes.HasPrefix(bmpBytes, []byte("BM")) {
		t.Fatalf("BMP failed: err=%v", err)
	}
	tiffBytes, err := Encode(img, FormatTIFF, opts)
	if err != nil || len(tiffBytes) < 32 {
		t.Fatalf("TIFF failed: err=%v", err)
	}
	pdfBytes, err := Encode(img, FormatPDF, opts)
	if err != nil || !bytes.HasPrefix(pdfBytes, []byte("%PDF-1.4")) || !bytes.Contains(pdfBytes, []byte("/SMask 6 0 R")) {
		t.Fatalf("PDF failed: err=%v len=%d", err, len(pdfBytes))
	}
}

func TestAutoSaveDedupAndCleanup(t *testing.T) {
	dir := t.TempDir()
	// User's own pre-existing image (31 days old) and text file MUST NEVER be deleted by AutoSave cleanup.
	handmade := filepath.Join(dir, "handmade.png")
	keepTxt := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(handmade, []byte("user-handmade-png"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keepTxt, []byte("txt"), 0o644); err != nil {
		t.Fatal(err)
	}
	thirtyOneDaysAgo := time.Now().Add(-31 * 24 * time.Hour)
	_ = os.Chtimes(handmade, thirtyOneDaysAgo, thirtyOneDaysAgo)
	_ = os.Chtimes(keepTxt, thirtyOneDaysAgo, thirtyOneDaysAgo)

	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	saver := NewAutoSaver()
	cfg := AutoSaveConfig{
		Enabled:      true,
		PathTemplate: filepath.Join(dir, "Shot_$yyyy-MM-dd$.png"),
		Conflict:     ConflictSuffix,
		CleanupDays:  30,
		EnabledTypes: map[Trigger]bool{TriggerCopy: true, TriggerPin: true},
	}

	// First auto-saved image: backdate its mtime to 31 days ago so the next session cleans it up.
	pOldAuto, err := saver.MaybeSave("sess-old", TriggerCopy, img, Meta{Now: thirtyOneDaysAgo}, cfg)
	if err != nil || pOldAuto == "" {
		t.Fatalf("old autosave failed: %v", err)
	}
	_ = os.Chtimes(pOldAuto, thirtyOneDaysAgo, thirtyOneDaysAgo)

	now := time.Now()
	p1, err := saver.MaybeSave("sess-1", TriggerCopy, img, Meta{Now: now}, cfg)
	if err != nil || p1 == "" {
		t.Fatalf("first autosave failed: %v", err)
	}
	// Same session should deduplicate.
	p2, err := saver.MaybeSave("sess-1", TriggerPin, img, Meta{Now: now}, cfg)
	if err != nil || p2 != p1 {
		t.Fatalf("expected dedup path %q, got %q err=%v", p1, p2, err)
	}
	// New session triggers atomic O_EXCL conflict suffix.
	p3, err := saver.MaybeSave("sess-2", TriggerCopy, img, Meta{Now: now}, cfg)
	if err != nil || p3 == p1 || !strings.HasSuffix(p3, "_1.png") {
		t.Fatalf("expected _1.png conflict suffix, got %q err=%v", p3, err)
	}

	// Auto-saved old image must be deleted, while user's handmade.png and keep.txt MUST remain intact!
	if _, err := os.Stat(pOldAuto); !os.IsNotExist(err) {
		t.Fatalf("expected expired auto-saved image %q to be deleted", pOldAuto)
	}
	if _, err := os.Stat(handmade); err != nil {
		t.Fatalf("expected user's own handmade.png to survive AutoSave cleanup: %v", err)
	}
	if _, err := os.Stat(keepTxt); err != nil {
		t.Fatalf("expected keep.txt to remain intact: %v", err)
	}
}

func TestLegacyTimeTokenExpandsDistinctTimestamps(t *testing.T) {
	t1 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local)
	t2 := t1.Add(time.Hour)
	n1 := ExpandTemplate("SnipGlyph_$time$", Meta{Now: t1}, false)
	n2 := ExpandTemplate("SnipGlyph_$time$", Meta{Now: t2}, false)
	if n1 == "SnipGlyph_time" || n1 == n2 {
		t.Fatalf("expected distinct expanded timestamps for $time$, got n1=%q n2=%q", n1, n2)
	}
}

func TestJPGTransparentFlattensOverWhite(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	// Leave corners completely transparent (alpha=0), paint center opaque red.
	for y := 4; y < 12; y++ {
		for x := 4; x < 12; x++ {
			img.SetNRGBA(x, y, color.NRGBA{220, 20, 20, 255})
		}
	}
	raw, err := Encode(img, FormatJPG, EncodeOptions{Quality: 98})
	if err != nil {
		t.Fatalf("Encode JPG: %v", err)
	}
	dec, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("Decode JPG: %v", err)
	}
	r, g, b, _ := dec.At(0, 0).RGBA()
	if r>>8 < 245 || g>>8 < 245 || b>>8 < 245 {
		t.Fatalf("expected transparent corner to composite onto white, got RGB=(%d,%d,%d)", r>>8, g>>8, b>>8)
	}
}

func TestAutoSaveCleanupRecursiveCrossFormat(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.Local)
	oldTime := now.Add(-10 * 24 * time.Hour)

	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	saver := NewAutoSaver()

	// Auto-save an older JPG inside a date subdirectory {YYYY}/{MM}.
	oldCfg := AutoSaveConfig{
		Enabled:      true,
		PathTemplate: filepath.Join(root, "{YYYY}", "{MM}", "shot_{HHmmss}.jpg"),
		Conflict:     ConflictSuffix,
		Quality:      90,
	}
	oldPath, err := saver.MaybeSave("old-jpg", TriggerCopy, img, Meta{Now: oldTime}, oldCfg)
	if err != nil {
		t.Fatalf("old MaybeSave: %v", err)
	}
	_ = os.Chtimes(oldPath, oldTime, oldTime)

	// Place an untracked user JPG in the same old subdir to verify it survives.
	userFile := filepath.Join(filepath.Dir(oldPath), "user_keep.jpg")
	if err := os.WriteFile(userFile, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(userFile, oldTime, oldTime)

	// Now user switches format to PNG and triggers a new auto-save in a different month subdir.
	newCfg := AutoSaveConfig{
		Enabled:      true,
		PathTemplate: filepath.Join(root, "{YYYY}", "{MM}", "shot_{HHmmss}.png"),
		Conflict:     ConflictSuffix,
		CleanupDays:  7,
		Quality:      90,
	}
	newPath, err := saver.MaybeSave("new-png", TriggerCopy, img, Meta{Now: now}, newCfg)
	if err != nil {
		t.Fatalf("new MaybeSave: %v", err)
	}

	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("expected expired cross-format subdir autosave %q to be deleted", oldPath)
	}
	if _, err := os.Stat(userFile); err != nil {
		t.Fatalf("expected untracked user file %q to survive cleanup: %v", userFile, err)
	}
	if _, err := os.Stat(newPath); err != nil {
		t.Fatalf("expected fresh autosave %q to exist: %v", newPath, err)
	}
}

func TestEnsureFormatExt(t *testing.T) {
	dir := filepath.Join("C:", "Shots")
	cases := []struct {
		name   string
		format Format
		want   string
	}{
		{"shot", FormatPNG, "shot.png"},
		{"shot", FormatWebP, "shot.webp"},
		{"shot.png", FormatPNG, "shot.png"},
		{"shot.PNG", FormatPNG, "shot.PNG"},
		{"shot.jpeg", FormatJPG, "shot.jpeg"},
		{"shot.tif", FormatTIFF, "shot.tif"},
		{"shot.png", FormatJPG, "shot.jpg"},
		{"shot.jpg", FormatPDF, "shot.pdf"},
		{"release v1.2", FormatPNG, "release v1.2.png"},
		{"截图 2026.12.11", FormatQOI, "截图 2026.12.11.qoi"},
		{"shot.", FormatBMP, "shot.bmp"},
		{"shot. ", FormatPNG, "shot.png"},
	}
	for _, c := range cases {
		got := EnsureFormatExt(filepath.Join(dir, c.name), c.format)
		if want := filepath.Join(dir, c.want); got != want {
			t.Errorf("EnsureFormatExt(%q, %s) = %q, want %q", c.name, c.format, got, want)
		}
	}
	if got := EnsureFormatExt("shot", ""); got != "shot" {
		t.Errorf("empty format must leave the path alone, got %q", got)
	}
}
