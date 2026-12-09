package autostart

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// scratch isolates both registry keys under HKCU and the Startup folder inside
// t.TempDir(), so tests never touch the user's real startup configuration.
func scratch(t *testing.T) string {
	t.Helper()
	const root = `Software\SnipGlyphTest`
	dir := t.TempDir()

	oldRun, oldRunApp, oldStartApp, oldDirFn := runKey, runApprovedKey, startupApprovedKey, startupDirFunc
	runKey = root + `\Run`
	runApprovedKey = root + `\StartupApproved\Run`
	startupApprovedKey = root + `\StartupApproved\StartupFolder`
	startupDirFunc = func() (string, error) { return dir, nil }

	t.Cleanup(func() {
		runKey, runApprovedKey, startupApprovedKey, startupDirFunc = oldRun, oldRunApp, oldStartApp, oldDirFn
		for _, k := range []string{
			root + `\StartupApproved\StartupFolder`,
			root + `\StartupApproved\Run`,
			root + `\StartupApproved`,
			root + `\Run`,
			root,
		} {
			_ = registry.DeleteKey(registry.CURRENT_USER, k)
		}
	})
	return dir
}

func TestEnableDisable(t *testing.T) {
	dir := scratch(t)
	const name = "SnipGlyphTest"
	exe := filepath.Join(t.TempDir(), "Snip Glyph", "snipglyph.exe")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("stub"), 0o644); err != nil {
		t.Fatal(err)
	}

	if on, _, err := Status(name); err != nil || on {
		t.Fatalf("before: on=%v err=%v", on, err)
	}
	if err := Enable(name, exe); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, name+".lnk")); err != nil {
		t.Fatalf("expected startup .lnk to exist: %v", err)
	}

	// Verify explicit 12-byte StartupApproved\StartupFolder value was written.
	ak, err := registry.OpenKey(registry.CURRENT_USER, startupApprovedKey, registry.QUERY_VALUE)
	if err != nil {
		t.Fatalf("open startupApprovedKey: %v", err)
	}
	raw, _, err := ak.GetBinaryValue(name + ".lnk")
	ak.Close()
	if err != nil || !bytes.Equal(raw, approvedEnabled) {
		t.Fatalf("StartupApproved value=%x err=%v, want %x", raw, err, approvedEnabled)
	}

	on, cmd, err := Status(name)
	if err != nil || !on || !Points(cmd, exe) {
		t.Fatalf("after enable: on=%v cmd=%q err=%v", on, cmd, err)
	}
	if NeedsSync(name, exe) {
		t.Error("NeedsSync should be false right after Enable")
	}

	// Missing StartupApproved record should be flagged by NeedsSync.
	if err := deleteValue(startupApprovedKey, name+".lnk"); err != nil {
		t.Fatal(err)
	}
	if !NeedsSync(name, exe) {
		t.Error("NeedsSync should be true when StartupApproved value is missing")
	}

	// Switched off in Task Manager.
	k, _, err := registry.CreateKey(registry.CURRENT_USER, startupApprovedKey, registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	_ = k.SetBinaryValue(name+".lnk", []byte{3, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	k.Close()
	if on, _, _ := Status(name); on {
		t.Error("an entry disabled in Task Manager reported as enabled")
	}

	// Enabling again restores explicit 0x02 approval.
	if err := Enable(name, exe); err != nil {
		t.Fatal(err)
	}
	if on, _, _ := Status(name); !on {
		t.Error("Enable did not clear the Task Manager switch")
	}
	if NeedsSync(name, exe) {
		t.Error("NeedsSync should be false after re-enabling")
	}

	if err := Disable(name); err != nil {
		t.Fatal(err)
	}
	if on, cmd, err := Status(name); err != nil || on || cmd != "" {
		t.Errorf("after disable: on=%v cmd=%q err=%v", on, cmd, err)
	}
	if _, err := os.Stat(filepath.Join(dir, name+".lnk")); !os.IsNotExist(err) {
		t.Errorf("shortcut still exists after Disable: err=%v", err)
	}
	if err := Disable(name); err != nil {
		t.Errorf("disabling twice: %v", err)
	}
}

func TestEnableWithArgs(t *testing.T) {
	scratch(t)
	const name = "SnipGlyphTestArgs"
	exe := filepath.Join(t.TempDir(), "Snip Glyph", "snipglyph.exe")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("stub"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := Enable(name, exe, "--portable", "--background"); err != nil {
		t.Fatal(err)
	}
	on, cmd, err := Status(name)
	if err != nil || !on {
		t.Fatalf("after enable: on=%v cmd=%q err=%v", on, cmd, err)
	}
	if !Points(cmd, exe, "--portable", "--background") {
		t.Errorf("Points with matching args returned false for %q", cmd)
	}
	if Points(cmd, exe) {
		t.Errorf("Points without args should be false for %q", cmd)
	}
	if Points(cmd, exe, "--other") {
		t.Errorf("Points with different args should be false for %q", cmd)
	}
	if NeedsSync(name, exe, "--portable", "--background") {
		t.Error("NeedsSync should be false for matching args")
	}
	if !NeedsSync(name, exe, "--background") {
		t.Error("NeedsSync should be true when args differ")
	}
}

func TestLegacyRunMigration(t *testing.T) {
	dir := scratch(t)
	const name = "SnipGlyphLegacy"
	exe := filepath.Join(t.TempDir(), "snipglyph.exe")
	if err := os.WriteFile(exe, []byte("stub"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Simulate an older version's HKCU\...\Run entry (with missing StartupApproved).
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	if err := k.SetStringValue(name, Command(exe, "--background")); err != nil {
		k.Close()
		t.Fatal(err)
	}
	k.Close()

	on, cmd, err := Status(name)
	if err != nil || !on || !Points(cmd, exe, "--background") {
		t.Fatalf("legacy status: on=%v cmd=%q err=%v", on, cmd, err)
	}
	if !NeedsSync(name, exe, "--background") {
		t.Fatal("legacy Run entry should trigger NeedsSync for migration")
	}

	// Migration via Enable creates Startup .lnk and removes legacy Run key.
	if err := Enable(name, exe, "--background"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, name+".lnk")); err != nil {
		t.Fatalf("migrated .lnk missing: %v", err)
	}
	if _, exists, err := readRunValue(name); err != nil || exists {
		t.Fatalf("legacy Run value should have been removed: exists=%v err=%v", exists, err)
	}
	if NeedsSync(name, exe, "--background") {
		t.Error("NeedsSync should be false after migration")
	}

	// Respect Task Manager disable on a legacy Run entry without migrating.
	_ = Disable(name)
	k, _, _ = registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	_ = k.SetStringValue(name, Command(exe, "--background"))
	k.Close()
	ak, _, _ := registry.CreateKey(registry.CURRENT_USER, runApprovedKey, registry.SET_VALUE)
	_ = ak.SetBinaryValue(name, []byte{3, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	ak.Close()
	if on, _, err := Status(name); err != nil || on {
		t.Fatalf("disabled legacy Run should report disabled: on=%v err=%v", on, err)
	}
}

func TestNormalizeExePath(t *testing.T) {
	dir := t.TempDir()
	realExe := filepath.Join(dir, "snipglyph.exe")
	oldExe := filepath.Join(dir, "snipglyph.exe.old.20261209013225")
	if err := os.WriteFile(realExe, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldExe, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	if got := NormalizeExePath(oldExe); got != realExe {
		t.Errorf("NormalizeExePath(%q) = %q, want %q", oldExe, got, realExe)
	}
	if got := NormalizeExePath(realExe); got != realExe {
		t.Errorf("NormalizeExePath(%q) = %q, want %q", realExe, got, realExe)
	}
	// Also normalize "<stem>.old.<ts>.exe" style rename-swap backups.
	altOld := filepath.Join(filepath.Dir(realExe), "snipglyph.old.1796791460.exe")
	if got := NormalizeExePath(altOld); got != realExe {
		t.Errorf("NormalizeExePath(%q) = %q, want %q", altOld, got, realExe)
	}
	missingOld := filepath.Join(t.TempDir(), "snipglyph.exe.old.123")
	if got := NormalizeExePath(missingOld); got != missingOld {
		t.Errorf("NormalizeExePath without sibling = %q, want %q", got, missingOld)
	}
}

func TestUnicodePathAndCorruptedLinkRepair(t *testing.T) {
	dir := scratch(t)
	const name = "SnipGlyphUnicode"
	exe := filepath.Join(t.TempDir(), "测试 目录", "snipglyph.exe")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("stub"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := Enable(name, exe, "--background"); err != nil {
		t.Fatalf("Enable unicode path: %v", err)
	}
	on, cmd, err := Status(name)
	if err != nil || !on || !Points(cmd, exe, "--background") {
		t.Fatalf("unicode round-trip: on=%v cmd=%q err=%v", on, cmd, err)
	}

	// Simulate a leftover duplicate Run entry alongside the valid .lnk.
	rk, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	_ = rk.SetStringValue(name, Command(exe, "--background"))
	rk.Close()
	if !NeedsSync(name, exe, "--background") {
		t.Fatal("NeedsSync should detect leftover duplicate Run value")
	}
	if err := Enable(name, exe, "--background"); err != nil {
		t.Fatal(err)
	}
	if _, exists, _ := readRunValue(name); exists {
		t.Fatal("Enable should remove leftover duplicate Run value")
	}

	// Corrupt the .lnk file; NeedsSync must flag it and Enable/Disable must recover cleanly.
	lnk := filepath.Join(dir, name+".lnk")
	if err := os.WriteFile(lnk, []byte("not-a-valid-lnk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !NeedsSync(name, exe, "--background") {
		t.Fatal("NeedsSync should flag corrupted .lnk")
	}
	if err := Enable(name, exe, "--background"); err != nil {
		t.Fatalf("Enable should overwrite corrupted .lnk: %v", err)
	}
	if on, cmd, err := Status(name); err != nil || !on || !Points(cmd, exe, "--background") {
		t.Fatalf("after repair: on=%v cmd=%q err=%v", on, cmd, err)
	}
}

func TestPointsMatchesShortPath(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "Snip Glyph Long Folder", "snipglyph.exe")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("stub"), 0o644); err != nil {
		t.Fatal(err)
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetShortPathName(windows.StringToUTF16Ptr(exe), &buf[0], uint32(len(buf)))
	if err != nil || n == 0 {
		t.Skipf("GetShortPathName: %v", err)
	}
	short := windows.UTF16ToString(buf[:n])
	if !Points(`"`+short+`" --background`, exe, "--background") || !Points(Command(exe), short) {
		t.Fatalf("short path %q should point at %q", short, exe)
	}
	if Points(`"`+short+`"`, filepath.Join(filepath.Dir(exe), "other.exe")) {
		t.Fatal("different exe matched")
	}
}
