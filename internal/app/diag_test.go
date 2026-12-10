package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"SnipGlyph/internal/config"
)

func TestStorageStatsAndRedactedDiagnosticsNeverLeakSecrets(t *testing.T) {
	dir := t.TempDir()
	clipDB := filepath.Join(dir, "clipboard.db")
	histDB := filepath.Join(dir, "history.db")
	pinDB := filepath.Join(dir, "pins.db")
	cacheDir := filepath.Join(dir, "stitch_recovery")
	_ = os.MkdirAll(cacheDir, 0o755)

	_ = os.WriteFile(clipDB, make([]byte, 2048), 0o600)
	_ = os.WriteFile(histDB, make([]byte, 1024), 0o600)
	_ = os.WriteFile(pinDB, make([]byte, 4096), 0o600)
	_ = os.WriteFile(filepath.Join(cacheDir, "tmp.png"), make([]byte, 3072), 0o600)

	st := ComputeStorageStats(dir, clipDB, histDB)
	if st.ClipBytes != 2048 || st.HistoryBytes != 1024 || st.PinBytes != 4096 || st.CacheBytes != 3072 {
		t.Fatalf("unexpected StorageStats: %+v", st)
	}

	cfg := config.Default()
	cfg.Translate.Baidu.Key = config.Secret("SUPER_SECRET_BAIDU_KEY_123")
	cfg.Translate.Baidu.Proxy = "http://user:pass@127.0.0.1:7890"
	cfg.Suite.AI.APIKey = config.Secret("sk-live-secret-token-999")
	cfg.Suite.AI.AppSecret = config.Secret("youdao-secret-888")
	cfg.Suite.Cloud.Profiles = []config.CloudProfile{
		{Name: "R2", SecretKey: config.Secret("r2-top-secret-777")},
	}

	diag := BuildRedactedDiagnostics("v0.4.0", cfg, st)
	for _, secret := range []string{"SUPER_SECRET_BAIDU_KEY_123", "sk-live-secret-token-999", "youdao-secret-888", "r2-top-secret-777", "user:pass"} {
		if strings.Contains(diag, secret) {
			t.Fatalf("redacted diagnostics leaked sensitive string %q:\n%s", secret, diag)
		}
	}
	if !strings.Contains(diag, "Version: v0.4.0") || !strings.Contains(diag, "KeySet=true") {
		t.Fatalf("diagnostics missing expected summary fields:\n%s", diag)
	}

	// While an update waits to be applied its download stays.
	staged := filepath.Join(dir, "updates", "SnipGlyph-new.exe")
	if err := os.MkdirAll(filepath.Dir(staged), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, []byte("exe"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ClearTempCaches(dir, true); err != nil {
		t.Fatalf("ClearTempCaches failed: %v", err)
	}
	if _, err := os.Stat(staged); err != nil {
		t.Fatalf("clearing caches removed the staged update: %v", err)
	}
	if err := ClearTempCaches(dir, false); err != nil {
		t.Fatalf("ClearTempCaches failed: %v", err)
	}
	st2 := ComputeStorageStats(dir, clipDB, histDB)
	if st2.CacheBytes != 0 || st2.ClipBytes != 2048 || st2.PinBytes != 4096 {
		t.Fatalf("ClearTempCaches touched non-cache data or left cache behind: %+v", st2)
	}
}
