//go:build windows

package filesearch

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
	"time"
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

func gzipPayload(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

// withEmbeddedIdx swaps the embedded payload and points %TMP% at a private dir so
// staging and sweeping never touch the real temp folder.
func withEmbeddedIdx(t *testing.T, gz []byte) (tmp string) {
	t.Helper()
	prev := embeddedIdxGZ
	embeddedIdxGZ = gz
	t.Cleanup(func() { embeddedIdxGZ = prev })
	tmp = t.TempDir()
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	return tmp
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestSweepStaleIdxStaging(t *testing.T) {
	root := t.TempDir()
	old := time.Now().Add(-2 * time.Hour)
	mk := func(name string, isDir bool, mtime time.Time) string {
		p := filepath.Join(root, name)
		if isDir {
			writeFile(t, filepath.Join(p, "snipglyph-idx.exe"), []byte("MZ"))
		} else {
			writeFile(t, p, []byte("x"))
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatalf("chtimes %s: %v", p, err)
		}
		return p
	}
	stale := mk(idxStagingPrefix+"stale", true, old)
	fresh := mk(idxStagingPrefix+"fresh", true, time.Now())
	foreign := mk("other-stale", true, old)
	file := mk(idxStagingPrefix+"file", false, old)

	if n := sweepStaleIdxStaging(root, time.Now().Add(-idxStagingMaxAge)); n != 1 {
		t.Fatalf("removed %d entries, want 1", n)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale staging dir survived, stat err=%v", err)
	}
	for _, keep := range []string{fresh, foreign, file} {
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("%s should be kept: %v", keep, err)
		}
	}
}

func TestResolveIdxExePrefersEmbeddedOverSidecar(t *testing.T) {
	payload := []byte("MZ\x90\x00embedded-idx")
	tmp := withEmbeddedIdx(t, gzipPayload(t, payload))

	staleStage := filepath.Join(tmp, idxStagingPrefix+"leftover")
	writeFile(t, filepath.Join(staleStage, "snipglyph-idx.exe"), []byte("MZ"))
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(staleStage, old, old); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	appDir := t.TempDir()
	mainExe := filepath.Join(appDir, "SnipGlyph.exe")
	writeFile(t, filepath.Join(appDir, "snipglyph-idx.exe"), []byte("MZ-stale-sidecar"))

	exe, cleanup, err := resolveIdxExe(mainExe, false)
	if err != nil {
		t.Fatalf("resolveIdxExe: %v", err)
	}
	if cleanup == nil {
		t.Fatal("embedded staging must return a cleanup func")
	}
	defer cleanup()
	got, err := os.ReadFile(exe)
	if err != nil {
		t.Fatalf("read resolved exe: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("resolved %s with %q, want the embedded payload", exe, got)
	}
	if _, err := os.Stat(staleStage); !os.IsNotExist(err) {
		t.Fatalf("leftover staging dir not swept, stat err=%v", err)
	}
}

func TestResolveIdxExeFallbacks(t *testing.T) {
	appDir := t.TempDir()
	mainExe := filepath.Join(appDir, "SnipGlyph.exe")
	sidecar := filepath.Join(appDir, "snipglyph-idx.exe")
	writeFile(t, sidecar, []byte("MZ-sidecar"))

	for name, gz := range map[string][]byte{"no-embed": nil, "corrupt-embed": []byte("not-gzip")} {
		t.Run(name, func(t *testing.T) {
			withEmbeddedIdx(t, gz)
			exe, cleanup, err := resolveIdxExe(mainExe, false)
			if err != nil {
				t.Fatalf("resolveIdxExe: %v", err)
			}
			if exe != sidecar || cleanup != nil {
				t.Fatalf("got (%s, cleanup=%v), want sidecar %s without cleanup", exe, cleanup != nil, sidecar)
			}
		})
	}

	t.Run("installed-only-for-uninstall", func(t *testing.T) {
		withEmbeddedIdx(t, nil)
		pf := t.TempDir()
		t.Setenv("ProgramFiles", pf)
		installed := filepath.Join(pf, "SnipGlyph", "snipglyph-idx.exe")
		writeFile(t, installed, []byte("MZ-installed"))
		bare := filepath.Join(t.TempDir(), "SnipGlyph.exe")

		if _, _, err := resolveIdxExe(bare, false); err == nil {
			t.Fatal("install must not fall back to the Program Files copy")
		}
		exe, cleanup, err := resolveIdxExe(bare, true)
		if err != nil {
			t.Fatalf("resolveIdxExe(allowInstalled): %v", err)
		}
		if exe != installed || cleanup != nil {
			t.Fatalf("got (%s, cleanup=%v), want %s", exe, cleanup != nil, installed)
		}
	})
}
