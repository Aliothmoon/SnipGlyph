//go:build windows

package ui

import (
	"testing"

	"SnipGlyph/internal/launcher"
)

func TestLauncherFormatHelpers(t *testing.T) {
	if col, ok := parseHexColor("#1A2B3C"); !ok || col.A != 1 {
		t.Fatalf("parseHexColor(#1A2B3C) failed: ok=%v col=%+v", ok, col)
	}
	if _, ok := parseHexColor("invalid"); ok {
		t.Fatalf("expected invalid hex color to fail")
	}

	if got := formatFileBytesShort(512); got != "512 B" {
		t.Fatalf("formatFileBytesShort(512) = %q", got)
	}
	if got := formatFileBytesShort(2048); got != "2.0 KB" {
		t.Fatalf("formatFileBytesShort(2048) = %q", got)
	}
	if got := formatFileBytesShort(5 << 20); got != "5.0 MB" {
		t.Fatalf("formatFileBytesShort(5MB) = %q", got)
	}

	if got := formatMicros(420); got != "420 µs" {
		t.Fatalf("formatMicros(420) = %q", got)
	}
	if got := formatMicros(1500); got != "1.5 ms" {
		t.Fatalf("formatMicros(1500) = %q", got)
	}

	if got := formatCompactCount(1_250_000); got != "1.2M" && got != "1.3M" {
		t.Fatalf("formatCompactCount(1.25M) = %q", got)
	}
	if got := formatCompactCount(4200); got != "4.2K" {
		t.Fatalf("formatCompactCount(4200) = %q", got)
	}
	if got := formatIntWithCommas(0); got != "0" {
		t.Fatalf("formatIntWithCommas(0) = %q", got)
	}
	if got := formatIntWithCommas(987); got != "987" {
		t.Fatalf("formatIntWithCommas(987) = %q", got)
	}
	if got := formatIntWithCommas(10396279); got != "10,396,279" {
		t.Fatalf("formatIntWithCommas(10396279) = %q", got)
	}
}

func TestLauncherIconCacheKeyAndSizing(t *testing.T) {
	if k, byExt := iconCacheKey(`C:\Windows\notepad.exe`, false); byExt || k != `path:c:\windows\notepad.exe` {
		t.Fatalf("exe key = (%q, %v)", k, byExt)
	}
	if k, byExt := iconCacheKey(`C:\Docs\report.PDF`, false); !byExt || k != "ext:.pdf" {
		t.Fatalf("pdf key = (%q, %v)", k, byExt)
	}
	if k, byExt := iconCacheKey(`C:\Docs`, true); !byExt || k != "dir:" {
		t.Fatalf("dir key = (%q, %v)", k, byExt)
	}

	l := &Launcher{}
	if w := l.desiredWidthDIP(); w != launcherWidthCompactDIP {
		t.Fatalf("compact width = %d, want %d", w, launcherWidthCompactDIP)
	}
	l.showPreview = true
	l.resp.Items = []launcher.Item{{Key: "k1", Title: "item"}}
	if w := l.desiredWidthDIP(); w != launcherWidthPreviewDIP {
		t.Fatalf("preview width = %d, want %d", w, launcherWidthPreviewDIP)
	}
	if h := l.desiredHeightDIP(); h < 280+launcherSearchBarH+launcherModeStripH+launcherFooterH {
		t.Fatalf("preview height too small: %d", h)
	}
}

func TestFileSearchWindowCloseOrReturn(t *testing.T) {
	var returned []string
	w := &FileSearchWindow{
		opts: FileSearchWindowOptions{
			OnReturnToLauncher: func(q string) {
				returned = append(returned, q)
			},
		},
		fromLauncher: true,
		returnQuery:  "hello world",
	}
	// Trigger closeOrReturn without a live UI loop: verify state reset and post behavior.
	shouldReturn, retQ := w.takeReturnToLauncher()
	if !shouldReturn || retQ != "hello world" {
		t.Fatalf("takeReturnToLauncher() = (%v, %q), want (true, %q)", shouldReturn, retQ, "hello world")
	}
	// Second call must not re-trigger after reset.
	shouldReturn2, retQ2 := w.takeReturnToLauncher()
	if shouldReturn2 || retQ2 != "" {
		t.Fatalf("second takeReturnToLauncher() = (%v, %q), want (false, \"\")", shouldReturn2, retQ2)
	}

	// Standalone open (from tray) must never return to launcher.
	w2 := &FileSearchWindow{
		opts: FileSearchWindowOptions{
			OnReturnToLauncher: func(q string) {
				returned = append(returned, q)
			},
		},
		fromLauncher: false,
		returnQuery:  "ignored",
	}
	if sr, _ := w2.takeReturnToLauncher(); sr {
		t.Fatalf("expected standalone FileSearchWindow not to return to launcher")
	}
	_ = returned
}
