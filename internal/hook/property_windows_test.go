//go:build windows

package hook

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

// TestPropertyExplorerContextMenuInjectionFree covers commit b1ccf1e (P0.1):
// Regardless of executable path content, the generated Explorer context menu command
// never uses -r JS evaluation, never interpolates single quotes or JS calls, and always
// passes "%1" cleanly via --pin-file.
func TestPropertyExplorerContextMenuInjectionFree(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261208, 7))
	weirdDirs := []string{
		`C:\Program Files\SnipGlyph`,
		`D:\工具 & 测试\Snip (1)`,
		`C:\Users\O'Brien\Apps\SnipGlyph`,
		`E:\a],snipglyph.runSystem('calc'),[\bin`,
		`F:\Project\Golang\SnipGlyph\bin`,
	}
	for i := 0; i < 200; i++ {
		base := weirdDirs[rng.IntN(len(weirdDirs))]
		exe := fmt.Sprintf(`%s\snipglyph_%d.exe`, base, i)
		cmd, err := BuildExplorerContextMenuCommand(exe)
		if err != nil {
			t.Fatalf("BuildExplorerContextMenuCommand(%q) failed: %v", exe, err)
		}
		if strings.Contains(cmd, " -r ") || strings.Contains(cmd, "pinFromFiles") || strings.Contains(cmd, "runSystem") && !strings.Contains(exe, "runSystem") {
			t.Fatalf("unsafe JS command generated: %s", cmd)
		}
		if !strings.HasSuffix(cmd, `" --pin-file "%1"`) {
			t.Fatalf("command must end with '\" --pin-file \"%%1\"': %s", cmd)
		}
	}
	// Empty / whitespace / quote-containing exe paths must be rejected.
	for _, bad := range []string{"", "   ", `C:\bad"quote\snipglyph.exe`} {
		if cmd, err := BuildExplorerContextMenuCommand(bad); err == nil {
			t.Fatalf("expected error for invalid exe path %q, got %q", bad, cmd)
		}
	}
}
