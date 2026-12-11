//go:build windows

package hook

import "testing"

// TestQueryImageAssociationsReadsSystem only reads the current user's associations: one
// entry per extension, normalized, with a program name for formats Windows can open.
func TestQueryImageAssociationsReadsSystem(t *testing.T) {
	got := QueryImageAssociations([]string{"PNG", ".jpg", " .bmp "})
	if len(got) != 3 {
		t.Fatalf("%d entries, want 3", len(got))
	}
	for i, want := range []string{".png", ".jpg", ".bmp"} {
		if got[i].Ext != want {
			t.Fatalf("entry %d is %q, want %q", i, got[i].Ext, want)
		}
		t.Logf("%s: associated=%v default=%v app=%q", got[i].Ext, got[i].Associated, got[i].IsDefault, got[i].DefaultApp)
	}
}
