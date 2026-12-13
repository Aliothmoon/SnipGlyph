package app

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"SnipGlyph/internal/ai"
	"SnipGlyph/internal/config"
)

// StorageStats summarizes SnipGlyph's on-disk footprint across its 4 local buckets.
type StorageStats struct {
	ClipBytes    int64
	PinBytes     int64
	HistoryBytes int64
	CacheBytes   int64
}

// FormatByteSize formats a byte count into a concise human-readable unit string.
func FormatByteSize(n int64) string {
	if n < 0 {
		n = 0
	}
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case n >= gb:
		return fmt.Sprintf("%.2f GB", float64(n)/gb)
	case n >= mb:
		return fmt.Sprintf("%.1f MB", float64(n)/mb)
	case n >= kb:
		return fmt.Sprintf("%.1f KB", float64(n)/kb)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func sqliteFileBytes(base string) int64 {
	if base == "" {
		return 0
	}
	var total int64
	for _, suf := range []string{"", "-wal", "-shm"} {
		if st, err := os.Stat(base + suf); err == nil && !st.IsDir() {
			total += st.Size()
		}
	}
	return total
}

func dirBytes(root string) int64 {
	if root == "" {
		return 0
	}
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// ComputeStorageStats calculates disk usage for clipboard, pins, history, and temp caches.
func ComputeStorageStats(dataDir, clipPath, histPath string) StorageStats {
	var st StorageStats
	st.ClipBytes = sqliteFileBytes(clipPath)
	st.HistoryBytes = sqliteFileBytes(histPath)
	if dataDir != "" {
		st.PinBytes = sqliteFileBytes(filepath.Join(dataDir, "pins.db")) + dirBytes(filepath.Join(dataDir, "pin_blobs"))
		st.CacheBytes = dirBytes(filepath.Join(dataDir, "stitch_recovery")) +
			dirBytes(filepath.Join(dataDir, "recorder_cache")) +
			dirBytes(filepath.Join(dataDir, "updates"))
	}
	return st
}

// ClearTempCaches removes non-essential stitch recovery and temporary recorder/update caches
// without touching saved pins, clipboard history, or translation history. keepUpdates leaves
// the update downloads alone while one is downloading or waiting to be applied.
func ClearTempCaches(dataDir string, keepUpdates bool) error {
	if dataDir == "" {
		return nil
	}
	subs := []string{"stitch_recovery", "recorder_cache"}
	if !keepUpdates {
		subs = append(subs, "updates")
	}
	var firstErr error
	for _, sub := range subs {
		p := filepath.Join(dataDir, sub)
		if err := os.RemoveAll(p); err != nil && !os.IsNotExist(err) && firstErr == nil {
			firstErr = err
		}
	}
	for _, tmpSub := range []string{"SnipGlyphMCP", "SnipGlyphDrag"} {
		_ = os.RemoveAll(filepath.Join(os.TempDir(), tmpSub))
	}
	return firstErr
}

// BuildRedactedDiagnostics produces a plain-text diagnostic snapshot safe to paste into
// GitHub issues or support threads: strictly omits all API keys, secrets, tokens, and user data.
func BuildRedactedDiagnostics(version string, cfg config.Config, stats StorageStats) string {
	if strings.TrimSpace(version) == "" {
		version = "dev"
	}
	proxyMode := "system"
	switch strings.ToLower(strings.TrimSpace(cfg.Translate.Baidu.Proxy)) {
	case "direct":
		proxyMode = "direct"
	case "", "system":
		proxyMode = "system"
	default:
		proxyMode = "custom (redacted)"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "SnipGlyph Diagnostics (%s)\n", time.Now().UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "Version: %s\n", version)
	fmt.Fprintf(&b, "Platform: %s/%s (Go %s, CPUs %d)\n", runtime.GOOS, runtime.GOARCH, runtime.Version(), runtime.NumCPU())
	fmt.Fprintf(&b, "Theme: %s | Backdrop: %s | Animations: %s | Lang: %s\n",
		cfg.Appearance.Theme, cfg.Appearance.Backdrop, cfg.Appearance.Animations, cfg.Language)
	fmt.Fprintf(&b, "Features: Clip=%v Hist=%v Launcher=%v MCP=%v EcoQoS=%v FloatBall=%v\n",
		cfg.Clipboard.Enabled, cfg.History.Enabled, cfg.Launcher.Enabled,
		cfg.Suite.MCP.Enabled, cfg.Suite.EcoQoS, cfg.Suite.FloatBall.Enabled)
	fmt.Fprintf(&b, "AI Provider: %s | Vision=%v | Reasoning=%s | MaxConc=%d | KeySet=%v\n",
		cfg.Suite.AI.Provider, cfg.Suite.AI.Vision, ai.NormalizeReasoningEffort(cfg.Suite.AI.ReasoningEffort),
		cfg.Suite.AI.MaxConcurrency, strings.TrimSpace(string(cfg.Suite.AI.APIKey)) != "")
	fmt.Fprintf(&b, "Translate: Engine=%s Target=%s Index=%v Google=%v Baidu=%v\n",
		cfg.Translate.Engine, cfg.Translate.TargetLang,
		cfg.Translate.Index.Enabled, cfg.Translate.Google.Enabled, cfg.Translate.Baidu.Configured())
	fmt.Fprintf(&b, "Cloud Profiles: %d | Proxy: %s\n", len(cfg.Suite.Cloud.Profiles), proxyMode)
	fmt.Fprintf(&b, "Storage: Clipboard=%s Pins=%s History=%s Cache=%s\n",
		FormatByteSize(stats.ClipBytes), FormatByteSize(stats.PinBytes),
		FormatByteSize(stats.HistoryBytes), FormatByteSize(stats.CacheBytes))
	return b.String()
}
