package save

import (
	"bytes"
	"image"
	"image/color"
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
	oldFile := filepath.Join(dir, "old.png")
	keepTxt := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(oldFile, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keepTxt, []byte("txt"), 0o644); err != nil {
		t.Fatal(err)
	}
	tenDaysAgo := time.Now().Add(-10 * 24 * time.Hour)
	_ = os.Chtimes(oldFile, tenDaysAgo, tenDaysAgo)
	_ = os.Chtimes(keepTxt, tenDaysAgo, tenDaysAgo)

	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	saver := NewAutoSaver()
	cfg := AutoSaveConfig{
		Enabled:      true,
		PathTemplate: filepath.Join(dir, "Shot_$yyyy-MM-dd$.png"),
		Conflict:     ConflictSuffix,
		CleanupDays:  7,
		EnabledTypes: map[Trigger]bool{TriggerCopy: true, TriggerPin: true},
	}

	p1, err := saver.MaybeSave("sess-1", TriggerCopy, img, Meta{}, cfg)
	if err != nil || p1 == "" {
		t.Fatalf("first autosave failed: %v", err)
	}
	// Same session should deduplicate.
	p2, err := saver.MaybeSave("sess-1", TriggerPin, img, Meta{}, cfg)
	if err != nil || p2 != p1 {
		t.Fatalf("expected dedup path %q, got %q err=%v", p1, p2, err)
	}
	// New session triggers conflict suffix.
	p3, err := saver.MaybeSave("sess-2", TriggerCopy, img, Meta{}, cfg)
	if err != nil || p3 == p1 || !strings.HasSuffix(p3, "_1.png") {
		t.Fatalf("expected _1.png conflict suffix, got %q err=%v", p3, err)
	}
	// Old .png should have been cleaned; old .txt must survive.
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("expected old.png to be deleted")
	}
	if _, err := os.Stat(keepTxt); err != nil {
		t.Fatalf("expected keep.txt to remain intact: %v", err)
	}
}
