package updater

import (
	"os"
	"strings"
	"testing"
)

func TestPendingWhatsNewRoundTripAndConsumeOnce(t *testing.T) {
	dir := t.TempDir()

	// Missing file yields nil, nil.
	got, err := ConsumePendingWhatsNew(dir, "v0.5.0")
	if err != nil || got != nil {
		t.Fatalf("empty dir consume = (%+v, %v), want (nil, nil)", got, err)
	}

	want := WhatsNew{
		FromVersion:  "v0.4.0",
		ToVersion:    "v0.5.0",
		ReleaseNotes: "## What's Changed\n- Auto clear clipboard\n",
		ReleaseURL:   "https://github.com/Aliothmoon/SnipGlyph/releases/tag/v0.5.0",
	}
	if err := SavePendingWhatsNew(dir, want); err != nil {
		t.Fatal(err)
	}

	// Matching version (even without leading 'v') consumes once and deletes file.
	got, err = ConsumePendingWhatsNew(dir, "0.5.0")
	if err != nil || got == nil {
		t.Fatalf("matching consume = (%+v, %v), want non-nil", got, err)
	}
	if got.ToVersion != want.ToVersion || got.ReleaseNotes != want.ReleaseNotes || got.ReleaseURL != want.ReleaseURL {
		t.Fatalf("consumed = %+v, want %+v", got, want)
	}

	// Second consume must return nil (shown only once).
	again, err := ConsumePendingWhatsNew(dir, "v0.5.0")
	if err != nil || again != nil {
		t.Fatalf("second consume = (%+v, %v), want (nil, nil)", again, err)
	}
}

func TestPendingWhatsNewIgnoresRollbackMismatch(t *testing.T) {
	dir := t.TempDir()
	err := SavePendingWhatsNew(dir, WhatsNew{
		FromVersion:  "v0.4.0",
		ToVersion:    "v0.5.0",
		ReleaseNotes: "- New feature",
	})
	if err != nil {
		t.Fatal(err)
	}
	// If update failed and rolled back to v0.4.0, do not falsely show v0.5.0 notes.
	got, err := ConsumePendingWhatsNew(dir, "v0.4.0")
	if err != nil || got != nil {
		t.Fatalf("rollback consume = (%+v, %v), want (nil, nil)", got, err)
	}
	if _, statErr := os.Stat(PendingWhatsNewPath(dir)); !os.IsNotExist(statErr) {
		t.Fatalf("expected stale pending file removed, statErr=%v", statErr)
	}
}

func TestFormatReleaseNotes(t *testing.T) {
	raw := "<!-- hidden comment -->\r\n" +
		"## What's Changed\r\n" +
		"- Added **auto clear** with `pinned` protection ([#4](https://github.com/Aliothmoon/SnipGlyph/issues/4))\r\n" +
		"  - Sub item with `auto_clear` option\r\n" +
		"---\r\n" +
		"### Bug Fixes\r\n" +
		"* [x] Fixed crash on startup\r\n"

	got := FormatReleaseNotes(raw)
	if strings.Contains(got, "<!--") || strings.Contains(got, "##") || strings.Contains(got, "**") || strings.Contains(got, "`") {
		t.Fatalf("raw markdown syntax leaked:\n%s", got)
	}
	for _, want := range []string{
		"What's Changed",
		"• Added auto clear with pinned protection (#4)",
		"◦ Sub item with auto_clear option",
		"Bug Fixes",
		"• Fixed crash on startup",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("formatted notes missing %q:\n%s", want, got)
		}
	}
}
