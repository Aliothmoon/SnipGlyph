//go:build windows

package filesearch

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func TestExtractEmbeddedIdxRoundTripAndCleanup(t *testing.T) {
	want := []byte("MZ\x90\x00test-snipglyph-idx-pe-payload")
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(want); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}

	exePath, cleanup, err := extractEmbeddedIdx(buf.Bytes())
	if err != nil {
		t.Fatalf("extractEmbeddedIdx: %v", err)
	}
	if filepath.Base(exePath) != "snipglyph-idx.exe" {
		t.Fatalf("unexpected filename: %s", exePath)
	}
	got, err := os.ReadFile(exePath)
	if err != nil {
		t.Fatalf("read extracted exe: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("payload mismatch: got %q, want %q", got, want)
	}

	dir := filepath.Dir(exePath)
	cleanup()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("expected temp dir %s to be removed, stat err=%v", dir, err)
	}
}

func TestExtractEmbeddedIdxRejectsInvalidPayloads(t *testing.T) {
	if _, _, err := extractEmbeddedIdx(nil); err == nil {
		t.Fatal("expected error for empty payload")
	}
	if _, _, err := extractEmbeddedIdx([]byte("not-gzip")); err == nil {
		t.Fatal("expected error for corrupt gzip")
	}

	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write([]byte("ELF-not-windows-pe"))
	_ = zw.Close()
	if _, _, err := extractEmbeddedIdx(buf.Bytes()); err == nil {
		t.Fatal("expected error for non-PE payload")
	}
}

func TestRealEmbeddedIdxWhenBuiltWithTag(t *testing.T) {
	if !HasEmbeddedIndexService() {
		t.Skip("built without -tags=embedidx")
	}
	exePath, cleanup, err := extractEmbeddedIdx(embeddedIdxGZ)
	if err != nil {
		t.Fatalf("extractEmbeddedIdx(embeddedIdxGZ): %v", err)
	}
	defer cleanup()

	st, err := os.Stat(exePath)
	if err != nil {
		t.Fatalf("stat extracted exe: %v", err)
	}
	if st.Size() < 100*1024 {
		t.Fatalf("extracted snipglyph-idx.exe unexpectedly small: %d bytes", st.Size())
	}
}
