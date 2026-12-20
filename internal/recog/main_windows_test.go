//go:build windows

package recog

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"SnipGlyph/internal/gfx/host"
)

// TestMain runs the GPU window tests (SNIPGLYPH_UI_TESTS=1) on one UI thread on a hidden
// desktop, so recognition windows never take the user's screen or foreground.
// SNIPGLYPH_UI_TESTS_VISIBLE=1 shows them.
func TestMain(m *testing.M) {
	if os.Getenv("SNIPGLYPH_UI_TESTS") == "" {
		os.Exit(m.Run())
	}
	if os.Getenv("SNIPGLYPH_UI_TESTS_VISIBLE") == "" {
		if err := host.UsePrivateDesktop(); err != nil {
			panic(err)
		}
	}
	if err := host.Init(); err != nil {
		panic(err)
	}
	code := 0
	go func() {
		code = m.Run()
		host.Exit(code)
	}()
	host.Run()
	host.Shutdown()
	os.Exit(code)
}

func requireUITests(t *testing.T) {
	t.Helper()
	if os.Getenv("SNIPGLYPH_UI_TESTS") == "" {
		t.Skip("set SNIPGLYPH_UI_TESTS=1 to run GPU window tests")
	}
}

// snapWindow saves w's current frame to $SNAP_DIR/name, if SNAP_DIR is set. Call it on the
// UI thread.
func snapWindow(t *testing.T, w *host.Window, name string) {
	dir := os.Getenv("SNAP_DIR")
	if dir == "" || w == nil {
		return
	}
	_ = os.MkdirAll(dir, 0o755)
	img, err := w.CaptureGPU()
	if err != nil {
		t.Logf("capture %s: %v", name, err)
		return
	}
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Logf("create %s: %v", name, err)
		return
	}
	defer f.Close()
	_ = png.Encode(f, img)
}
