//go:build windows

package stitch

import (
	"bytes"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteExportFileJPGDowngradeRewritesExtensionToPNG(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	img.SetNRGBA(0, 0, color.NRGBA{R: 12, G: 34, B: 56, A: 255})

	dir := t.TempDir()
	reqPath := filepath.Join(dir, "oversized.jpg")
	caps := ExportCapabilities{Width: 70000, Height: 16, CanJPG: false}

	finalPath, downgraded, err := writeExportFile(img, reqPath, caps)
	if err != nil {
		t.Fatalf("writeExportFile failed: %v", err)
	}
	if !downgraded {
		t.Fatalf("expected downgraded=true when CanJPG=false")
	}
	wantPath := filepath.Join(dir, "oversized.png")
	if finalPath != wantPath {
		t.Fatalf("expected extension rewritten to .png:\n got: %s\nwant: %s", finalPath, wantPath)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Fatalf("stale .jpg file should not exist at %s", reqPath)
	}
	raw, err := os.ReadFile(finalPath)
	if err != nil {
		t.Fatalf("read written png: %v", err)
	}
	pngMagic := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	if !bytes.HasPrefix(raw, pngMagic) {
		t.Fatalf("expected PNG header in %s", finalPath)
	}
}

func TestWriteExportFileReturnsErrorOnMissingDirectory(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	badPath := filepath.Join(t.TempDir(), "nonexistent_subdir", "out.png")
	caps := ExportCapabilities{Width: 8, Height: 8, CanJPG: true}

	if _, _, err := writeExportFile(img, badPath, caps); err == nil {
		t.Fatalf("expected error when writing into nonexistent directory, got nil")
	}
}
