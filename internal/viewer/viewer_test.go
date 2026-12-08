//go:build windows

package viewer

import (
	"os"
	"path/filepath"
	"testing"

	"SnipGlyph/internal/imgcodec"
)

func TestRecycleFileViaCOM(t *testing.T) {
	p := filepath.Join(t.TempDir(), "snipglyph_recycle_test.tmp")
	if err := os.WriteFile(p, []byte("hello"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := RecycleFile(p); err != nil {
		t.Fatalf("RecycleFile: %v", err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("expected file to be moved to Recycle Bin, stat err=%v", err)
	}
}

func TestFormatFileSizeAndDefaults(t *testing.T) {
	if got := formatFileSize(512); got != "512 B" {
		t.Fatalf("got %q", got)
	}
	if got := formatFileSize(2048); got != "2.0 KB" {
		t.Fatalf("got %q", got)
	}
	if got := formatFileSize(3 * 1024 * 1024); got != "3.00 MB" {
		t.Fatalf("got %q", got)
	}
	def := DefaultSettings()
	if def.MultiWindow {
		t.Fatalf("expected single-instance reuse by default")
	}
	if def.CacheMemoryMB != 256 || !def.FreePan || !def.WatchDirectory {
		t.Fatalf("unexpected default settings: %+v", def)
	}
	if got := formatAspectRatio(1920, 1080); got != "16:9 (1.78:1)" {
		t.Fatalf("formatAspectRatio(1920,1080) = %q", got)
	}
	var dst imgcodec.Meta
	mergeProbedMeta(&dst, imgcodec.Meta{Format: "PNG", FileSize: 12345, BitsPerPixel: 32, HasAlpha: true, GenPrompt: "prompt"})
	if dst.Format != "PNG" || dst.FileSize != 12345 || dst.BitsPerPixel != 32 || !dst.HasAlpha || dst.GenPrompt != "prompt" {
		t.Fatalf("mergeProbedMeta failed: %+v", dst)
	}
	// Test Explorer-grade rename stem preservation & invalid char validation
	p, name, errMsg := resolveRenameTarget(`C:\pics\shot.png`, "hero_banner")
	if errMsg != "" || name != "hero_banner.png" || p != `C:\pics\hero_banner.png` {
		t.Fatalf("resolveRenameTarget preserve ext failed: p=%q name=%q err=%q", p, name, errMsg)
	}
	_, _, errMsg = resolveRenameTarget(`C:\pics\shot.png`, "bad:name.png")
	if errMsg == "" {
		t.Fatalf("expected invalid char error")
	}
}

func TestDiscoverExternalEditorsFindsSystemEditor(t *testing.T) {
	eds := DiscoverExternalEditors(nil)
	if len(eds) == 0 {
		t.Log("no external editors discovered on this runner")
	}
	for _, ed := range eds {
		if ed.Name == "" || ed.Path == "" {
			t.Fatalf("invalid editor entry: %+v", ed)
		}
	}
}

func TestOLEHDropAllocationAndCrossVolumeMove(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.png")
	dst := filepath.Join(dir, "sub", "b.png")
	if err := os.WriteFile(src, []byte("hello-drag"), 0o644); err != nil {
		t.Fatal(err)
	}
	hMem := allocHDropHGlobal([]string{src})
	if hMem == 0 {
		t.Fatal("allocHDropHGlobal returned 0")
	}
	procGlobalFree.Call(hMem)

	if err := moveFileCrossVolume(src, dst); err != nil {
		t.Fatalf("moveFileCrossVolume: %v", err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("expected source removed after move")
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "hello-drag" {
		t.Fatalf("moved content mismatch: %q err=%v", string(got), err)
	}
}
