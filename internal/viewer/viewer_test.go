//go:build windows

package viewer

import (
	"os"
	"path/filepath"
	"testing"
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
}
