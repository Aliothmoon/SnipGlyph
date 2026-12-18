//go:build windows

package viewer

import (
	"os"
	"testing"

	"SnipGlyph/internal/gfx/host"
)

// TestMain runs the GPU window tests (SNIPGLYPH_UI_TESTS=1) on one UI thread on a
// hidden desktop, so viewer windows never take the user's screen or foreground.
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
		t.Skip("set SNIPGLYPH_UI_TESTS=1 to run GPU UI window tests")
	}
}
