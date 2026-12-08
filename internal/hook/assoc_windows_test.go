//go:build windows

package hook

import (
	"strings"
	"testing"
)

func TestBuildViewerCommandSafety(t *testing.T) {
	cmd, err := BuildViewerCommand(`C:\Apps\SnipGlyph\snipglyph.exe`)
	if err != nil {
		t.Fatalf("BuildViewerCommand: %v", err)
	}
	if !strings.Contains(cmd, `--view "%1"`) {
		t.Fatalf("unexpected command: %s", cmd)
	}
	for _, bad := range []string{"", "   ", "a\"b.exe", "a\nb.exe", "a\x00b.exe"} {
		if _, err := BuildViewerCommand(bad); err == nil {
			t.Fatalf("expected error for invalid exe %q", bad)
		}
	}
}

func TestViewerAssocQuerySmoke(t *testing.T) {
	if got := ViewerProgID(".PNG"); got != "SnipGlyph.Image.png" {
		t.Fatalf("ViewerProgID(.PNG) = %q", got)
	}
	// Verify COM IApplicationAssociationRegistration::QueryCurrentDefault runs cleanly without crashing.
	owned, total := QueryDefaultAssociationCount([]string{".png", ".jpg"})
	if total != 2 || owned < 0 || owned > 2 {
		t.Fatalf("unexpected QueryDefaultAssociationCount: %d/%d", owned, total)
	}
	t.Logf("Current default viewer associations owned=%d/%d registered=%v", owned, total, IsImageViewerRegistered())
}
