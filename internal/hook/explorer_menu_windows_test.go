//go:build windows

package hook

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildExplorerContextMenuCommandIsInjectionSafe(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "snipglyph.exe")
	cmd, err := BuildExplorerContextMenuCommand(exe)
	if err != nil {
		t.Fatalf("BuildExplorerContextMenuCommand failed: %v", err)
	}
	want := `"` + exe + `" --pin-file "%1"`
	if cmd != want {
		t.Fatalf("unexpected command:\n got: %s\nwant: %s", cmd, want)
	}
	if strings.Contains(cmd, "-r") || strings.Contains(cmd, "pinFromFiles") || strings.Contains(cmd, "'") {
		t.Fatalf("explorer context menu command must never interpolate JS: %s", cmd)
	}
}
