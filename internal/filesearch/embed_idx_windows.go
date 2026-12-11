//go:build windows

package filesearch

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const maxEmbeddedIdxBytes = 32 << 20 // 32 MiB safety cap

// HasEmbeddedIndexService reports whether this binary was built with an embedded
// gzip-compressed snipglyph-idx.exe payload (-tags embedidx).
func HasEmbeddedIndexService() bool {
	return len(embeddedIdxGZ) > 0
}

// FindInstalledServiceExe locates an already-installed protected service binary
// under %ProgramFiles%\SnipGlyph\snipglyph-idx.exe.
func FindInstalledServiceExe() string {
	pf := strings.TrimSpace(os.Getenv("ProgramFiles"))
	if pf == "" {
		pf = `C:\Program Files`
	}
	cand := filepath.Join(pf, "SnipGlyph", "snipglyph-idx.exe")
	if st, err := os.Stat(cand); err == nil && !st.IsDir() {
		return cand
	}
	return ""
}

// HasInstallableServiceBinary reports whether snipglyph-idx.exe is available
// either side-by-side next to mainExe or embedded inside this binary.
// Does not write anything to disk.
func HasInstallableServiceBinary(mainExe string) bool {
	return FindIndexServiceExe(mainExe) != "" || HasEmbeddedIndexService()
}

// HasUninstallableServiceBinary reports whether a binary capable of running
// `--uninstall` is available (side-by-side, embedded, or already staged in Program Files).
func HasUninstallableServiceBinary(mainExe string) bool {
	return HasInstallableServiceBinary(mainExe) || FindInstalledServiceExe() != ""
}

// extractEmbeddedIdx decompresses a gzipped Windows PE executable into a private
// per-user temporary directory and returns its path plus a cleanup closure.
func extractEmbeddedIdx(gz []byte) (exePath string, cleanup func(), err error) {
	if len(gz) == 0 {
		return "", nil, errors.New("embedded snipglyph-idx.exe payload is empty")
	}
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return "", nil, fmt.Errorf("open embedded idx gzip: %w", err)
	}
	defer zr.Close()

	raw, err := io.ReadAll(io.LimitReader(zr, maxEmbeddedIdxBytes+1))
	if err != nil {
		return "", nil, fmt.Errorf("decompress embedded idx: %w", err)
	}
	if len(raw) > maxEmbeddedIdxBytes {
		return "", nil, errors.New("embedded snipglyph-idx.exe exceeds size limit")
	}
	if len(raw) < 2 || raw[0] != 'M' || raw[1] != 'Z' {
		return "", nil, errors.New("embedded snipglyph-idx.exe is not a valid PE executable")
	}

	dir, err := os.MkdirTemp("", "snipglyph-idx-*")
	if err != nil {
		return "", nil, fmt.Errorf("create temp dir for idx: %w", err)
	}
	removeDir := func() { _ = os.RemoveAll(dir) }

	dst := filepath.Join(dir, "snipglyph-idx.exe")
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		removeDir()
		return "", nil, fmt.Errorf("create staged idx exe: %w", err)
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		removeDir()
		return "", nil, fmt.Errorf("write staged idx exe: %w", err)
	}
	if err := f.Close(); err != nil {
		removeDir()
		return "", nil, fmt.Errorf("close staged idx exe: %w", err)
	}
	return dst, removeDir, nil
}
