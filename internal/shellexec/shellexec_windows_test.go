//go:build windows

package shellexec

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows/registry"
)

func TestRegistryEnvHasPath(t *testing.T) {
	env, err := registryEnv()
	if err != nil {
		t.Fatal(err)
	}
	if env["Path"] == "" && env["PATH"] == "" {
		t.Fatalf("registry environment has no Path: %d variables", len(env))
	}
	for k := range env {
		if strings.HasPrefix(k, "=") || k == "" {
			t.Fatalf("per-process entry %q in the registry environment", k)
		}
	}
}

func TestApplyEnvDropsOnlyDeleted(t *testing.T) {
	t.Setenv("SNIPGLYPH_SHELLEXEC_KEEP", "mine")
	t.Setenv("SNIPGLYPH_SHELLEXEC_GONE", "old")
	t.Setenv("SNIPGLYPH_SHELLEXEC_SET", "old")
	applyEnv(
		map[string]string{"SNIPGLYPH_SHELLEXEC_GONE": "old", "SNIPGLYPH_SHELLEXEC_SET": "old"},
		map[string]string{"SNIPGLYPH_SHELLEXEC_SET": "new", "SNIPGLYPH_SHELLEXEC_ADD": "added"},
	)
	defer os.Unsetenv("SNIPGLYPH_SHELLEXEC_ADD")
	if _, ok := os.LookupEnv("SNIPGLYPH_SHELLEXEC_GONE"); ok {
		t.Error("a variable deleted from the registry is still set")
	}
	for k, want := range map[string]string{"SNIPGLYPH_SHELLEXEC_KEEP": "mine", "SNIPGLYPH_SHELLEXEC_SET": "new", "SNIPGLYPH_SHELLEXEC_ADD": "added"} {
		if got := os.Getenv(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}

// TestExplorerStartsWithFreshEnv sets a user variable in the registry without telling anyone,
// then has a hidden PowerShell started: it must be explorer's child and see the variable.
// It changes HKCU\Environment for a moment, so it runs only with SNIPGLYPH_SHELL_TESTS=1.
func TestExplorerStartsWithFreshEnv(t *testing.T) {
	if os.Getenv("SNIPGLYPH_SHELL_TESTS") == "" {
		t.Skip("set SNIPGLYPH_SHELL_TESTS=1 to launch through explorer and touch HKCU\\Environment")
	}
	const name = "SNIPGLYPH_ENV_PROBE"
	k, err := registry.OpenKey(registry.CURRENT_USER, "Environment", registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	Init()
	time.Sleep(20 * time.Millisecond) // the write must land after the process start / last look
	probe := strconv.FormatInt(time.Now().UnixNano(), 36)
	if err := k.SetStringValue(name, probe); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = k.DeleteValue(name)
		time.Sleep(20 * time.Millisecond)
		RefreshEnv() // explorer forgets it again
		if _, ok := os.LookupEnv(name); ok {
			t.Errorf("%s still set in this process after it was deleted from the registry", name)
		}
	}()

	dir := t.TempDir()
	out := filepath.Join(dir, "out.txt")
	script := fmt.Sprintf(`$p=(Get-CimInstance Win32_Process -Filter ('ProcessId='+$PID)).ParentProcessId; `+
		`Set-Content -LiteralPath '%s' -Value ($env:%s+'|'+$p) -Encoding ascii`, out, name)
	u := utf16.Encode([]rune(script))
	b := make([]byte, 2*len(u))
	for i, c := range u {
		b[2*i], b[2*i+1] = byte(c), byte(c>>8)
	}
	args := "-NoProfile -NonInteractive -EncodedCommand " + base64.StdEncoding.EncodeToString(b)
	if err := Run("open", "powershell.exe", args, dir, ShowHidden); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv(name); got != probe {
		t.Errorf("this process's %s = %q after RefreshEnv, want %q", name, got, probe)
	}

	var data []byte
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if data, err = os.ReadFile(out); err == nil && len(strings.TrimSpace(string(data))) > 0 {
			break
		}
	}
	got := strings.TrimSpace(string(data))
	val, ppid, _ := strings.Cut(got, "|")
	if val != probe {
		t.Errorf("launched program saw %s=%q, want %q (output %q)", name, val, probe, got)
	}
	if want := shellPID(); ppid != strconv.Itoa(int(want)) {
		t.Errorf("launched program's parent is %s, want explorer %d", ppid, want)
	}
}
