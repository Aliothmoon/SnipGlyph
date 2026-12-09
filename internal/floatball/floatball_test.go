package floatball

import (
	"image"
	"testing"
	"time"
)

func TestHideTodayAutoResumesNextDay(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Enabled = true
	day1 := time.Date(2026, 12, 7, 15, 0, 0, 0, time.Local)
	day2 := day1.Add(24 * time.Hour)

	cfg.HideUntilDate = day1.Format("2006-01-02")
	if cfg.ShouldShowToday(day1) {
		t.Fatalf("expected hidden on same calendar day")
	}
	if !cfg.ShouldShowToday(day2) {
		t.Fatalf("expected automatic restore on next calendar day")
	}
	cfg.PermanentlyClosed = true
	if cfg.ShouldShowToday(day2) {
		t.Fatalf("permanently closed should stay hidden")
	}
}

func TestClampAndWildcardProcessIgnore(t *testing.T) {
	wa := image.Rect(0, 0, 1920, 1040)
	x, y, edge := ClampPositionToScreen(2100, -50, 48, 48, wa)
	if x != 1920-24 || y != -24 || edge != 1 {
		t.Fatalf("unexpected clamp: x=%d y=%d edge=%d", x, y, edge)
	}
	if !MatchIgnoreProcess(`C:\Games\Valorant-Win64-Shipping.exe`, []string{"*valorant*", "cs2.exe"}) {
		t.Fatalf("wildcard ignore failed")
	}
	if MatchIgnoreProcess("notepad.exe", []string{"*valorant*", "cs2.exe"}) {
		t.Fatalf("unexpected match for notepad.exe")
	}
}

func TestConfigEffectiveDropAction(t *testing.T) {
	var c Config
	if got := c.EffectiveDropAction(); got != DropActionPin {
		t.Fatalf("empty DropAction = %q, want %q", got, DropActionPin)
	}
	for _, tc := range []struct {
		in, want string
	}{
		{"editor", DropActionEditor},
		{" STITCH ", DropActionStitch},
		{"Compress", DropActionCompress},
		{"unknown", DropActionPin},
	} {
		c.DropAction = tc.in
		got := c.EffectiveDropAction()
		if got != tc.want {
			t.Errorf("EffectiveDropAction(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if DropActionLabel(got) == "" {
			t.Errorf("empty DropActionLabel(%q)", got)
		}
	}
}
