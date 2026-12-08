package export

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"SnipGlyph/internal/save"
)

func writeSamplePNG(t *testing.T, path string, w, h int, seed byte) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if y < 24 {
				img.SetNRGBA(x, y, color.NRGBA{R: 28 + seed, G: 36, B: 48, A: 255})
			} else if (x/12+y/12)%2 == 0 {
				img.SetNRGBA(x, y, color.NRGBA{R: 240, G: 244, B: 248, A: 255})
			} else {
				img.SetNRGBA(x, y, color.NRGBA{R: 220, G: 230, B: 242, A: 255})
			}
		}
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.NoCompression} // Uncompressed baseline so lossless always shrinks cleanly
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestBatchLosslessSuffixAndOutputDirTree(t *testing.T) {
	srcDir := t.TempDir()
	outDir := t.TempDir()

	p1 := filepath.Join(srcDir, "a.png")
	p2 := filepath.Join(srcDir, "sub", "b.png")
	orig1 := writeSamplePNG(t, p1, 160, 120, 1)
	orig2 := writeSamplePNG(t, p2, 160, 120, 2)

	eng := NewBatchEngine()
	defer eng.Close()

	if n := eng.AddPaths([]string{srcDir}); n != 2 {
		t.Fatalf("expected 2 added files from dir walk, got %d", n)
	}
	// Duplicate add must be deduplicated cleanly.
	if n := eng.AddPaths([]string{p1}); n != 0 {
		t.Fatalf("expected 0 duplicate adds, got %d", n)
	}

	cfg := DefaultBatchConfig()
	cfg.OutputPolicy = PolicyOutputDir
	cfg.OutputDir = outDir
	if err := eng.Start(cfg, nil); err != nil {
		t.Fatal(err)
	}
	eng.Wait()

	st := eng.Stats()
	if st.Done != 2 || st.Failed != 0 {
		t.Fatalf("unexpected stats: %+v", st)
	}
	if st.OutBytes >= int64(len(orig1)+len(orig2)) {
		t.Fatalf("expected compressed total (%d) < original (%d)", st.OutBytes, len(orig1)+len(orig2))
	}
	if _, err := os.Stat(filepath.Join(outDir, "a.png")); err != nil {
		t.Fatalf("missing root output: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "sub", "b.png")); err != nil {
		t.Fatalf("missing nested subtree output: %v", err)
	}
}

func TestBatchSkipIfLargerGuard(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "tiny.png")

	// Pre-compress with maximum compression so re-encoding cannot shrink it further.
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 12, G: 34, B: 56, A: 255})
		}
	}
	res, err := save.Export(save.ExportSource{Image: img}, save.PresetOptions(save.PresetLosslessArchive))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, res.Data, 0o644); err != nil {
		t.Fatal(err)
	}

	eng := NewBatchEngine()
	defer eng.Close()
	eng.AddPaths([]string{p})

	cfg := DefaultBatchConfig()
	cfg.SkipIfLarger = true
	cfg.OutputPolicy = PolicySuffix
	cfg.Suffix = "_min"
	if err := eng.Start(cfg, nil); err != nil {
		t.Fatal(err)
	}
	eng.Wait()

	items := eng.Items()
	if len(items) != 1 {
		t.Fatalf("expected 1 item, got %d", len(items))
	}
	if items[0].Status != StatusSkippedLarger && items[0].OutSize > items[0].OrigSize {
		t.Fatalf("never-bloat guard failed: status=%v orig=%d out=%d", items[0].Status, items[0].OrigSize, items[0].OutSize)
	}
}

func TestBatchSafeReplaceAndUndoAll(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "replace_me.png")
	origBytes := writeSamplePNG(t, p, 140, 100, 7)

	eng := NewBatchEngine()
	defer eng.Close()
	eng.AddPaths([]string{p})

	cfg := DefaultBatchConfig()
	cfg.OutputPolicy = PolicySafeReplace
	if err := eng.Start(cfg, nil); err != nil {
		t.Fatal(err)
	}
	eng.Wait()

	st := eng.Stats()
	if st.Done != 1 || st.UndoCount != 1 {
		t.Fatalf("expected 1 done & 1 undo entry, got %+v", st)
	}
	replacedBytes, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(replacedBytes) >= len(origBytes) {
		t.Fatalf("expected replaced file (%d) < original (%d)", len(replacedBytes), len(origBytes))
	}

	restored, err := eng.UndoAll()
	if err != nil || restored != 1 {
		t.Fatalf("UndoAll failed: restored=%d err=%v", restored, err)
	}
	afterUndo, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterUndo, origBytes) {
		t.Fatalf("UndoAll did not restore exact original bytes (%d vs %d)", len(afterUndo), len(origBytes))
	}
}

func TestBatchOutputDirDuplicateBasenameNoClobber(t *testing.T) {
	dir := t.TempDir()
	dirA := filepath.Join(dir, "a")
	dirB := filepath.Join(dir, "b")
	outDir := filepath.Join(dir, "out")
	_ = os.MkdirAll(dirA, 0o755)
	_ = os.MkdirAll(dirB, 0o755)
	p1 := filepath.Join(dirA, "same.png")
	p2 := filepath.Join(dirB, "same.png")
	writeSamplePNG(t, p1, 120, 80, 1)
	writeSamplePNG(t, p2, 120, 80, 2)

	eng := NewBatchEngine()
	defer eng.Close()
	if n := eng.AddPaths([]string{p1, p2}); n != 2 {
		t.Fatalf("expected 2 queued items, got %d", n)
	}
	cfg := DefaultBatchConfig()
	cfg.OutputPolicy = PolicyOutputDir
	cfg.OutputDir = outDir
	cfg.SkipIfLarger = false
	cfg.Concurrency = 2
	if err := eng.Start(cfg, nil); err != nil {
		t.Fatal(err)
	}
	eng.Wait()

	items := eng.Items()
	if len(items) != 2 || items[0].Status != StatusDone || items[1].Status != StatusDone {
		t.Fatalf("expected both items done, got %+v", items)
	}
	if items[0].OutPath == items[1].OutPath {
		t.Fatalf("duplicate basename outputs collided on %q", items[0].OutPath)
	}
	for _, it := range items {
		if st, err := os.Stat(it.OutPath); err != nil || st.Size() == 0 {
			t.Fatalf("missing output %q: err=%v", it.OutPath, err)
		}
	}
}
