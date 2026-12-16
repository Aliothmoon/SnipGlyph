package app

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"SnipGlyph/internal/cliphist"
	"SnipGlyph/internal/config"
	"SnipGlyph/internal/history"
)

func openTestAutoClearApp(t *testing.T, cfg config.Config) *App {
	t.Helper()
	dir := t.TempDir()
	cs, err := cliphist.Open(filepath.Join(dir, cliphist.FileName), 100)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	hs, err := history.Open(filepath.Join(dir, history.FileName), 100)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hs.Close() })

	return &App{
		cfg:       cfg,
		hist:      hs,
		clipboard: clipboard{clip: cs},
	}
}

func makeClipText(t *testing.T, s string) cliphist.Item {
	t.Helper()
	it, err := (cliphist.Snapshot{Text: s}).Item()
	if err != nil {
		t.Fatal(err)
	}
	return it
}

func TestAutoClearOnRestartOnlyRunsAtStartup(t *testing.T) {
	cfg := config.Default()
	cfg.Clipboard.AutoClear = config.AutoClear{Enabled: true, Policy: config.AutoClearOnRestart}
	cfg.History.AutoClear = config.AutoClear{Enabled: true, Policy: config.AutoClearOnRestart}
	a := openTestAutoClearApp(t, cfg)
	ctx := context.Background()

	pinnedID, err := a.clip.Record(ctx, makeClipText(t, "pinned note"))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.clip.SetPinned(ctx, pinnedID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := a.clip.Record(ctx, makeClipText(t, "ephemeral")); err != nil {
		t.Fatal(err)
	}
	if _, err := a.hist.Add(ctx, history.Entry{Kind: history.OCR, Source: "ocr line"}); err != nil {
		t.Fatal(err)
	}

	// Periodic tick while running must NOT wipe on_restart items.
	cDel, hDel := a.runAutoClear(false, time.Now())
	if cDel != 0 || hDel != 0 {
		t.Fatalf("non-startup on_restart deleted (%d, %d), want (0, 0)", cDel, hDel)
	}

	// Startup pass clears unpinned clipboard items and history while keeping pinned.
	cDel, hDel = a.runAutoClear(true, time.Now())
	if cDel != 1 || hDel != 1 {
		t.Fatalf("startup on_restart deleted (%d, %d), want (1, 1)", cDel, hDel)
	}
	items, err := a.clip.List(ctx, cliphist.DefaultTab, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ID != pinnedID {
		t.Fatalf("clipboard after restart clear = %+v, want only pinned %d", items, pinnedID)
	}
	cnt, err := a.hist.Count(ctx)
	if err != nil || cnt != 0 {
		t.Fatalf("history count after restart clear = %d (%v), want 0", cnt, err)
	}
}

func TestAutoClearTimedAndLifecycle(t *testing.T) {
	cfg := config.Default()
	cfg.Clipboard.AutoClear = config.AutoClear{Enabled: true, Policy: config.AutoClear6Hours}
	cfg.History.AutoClear = config.AutoClear{Enabled: true, Policy: config.AutoClear12Hours}
	a := openTestAutoClearApp(t, cfg)
	ctx := context.Background()

	now := time.Now().Truncate(time.Millisecond)
	pinnedID, err := a.clip.Record(ctx, makeClipText(t, "pinned clip"))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.clip.SetPinned(ctx, pinnedID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := a.clip.Record(ctx, makeClipText(t, "unpinned clip")); err != nil {
		t.Fatal(err)
	}
	if _, err := a.hist.Add(ctx, history.Entry{Kind: history.OCR, Source: "old hist", Time: now.Add(-20 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.hist.Add(ctx, history.Entry{Kind: history.OCR, Source: "recent hist", Time: now.Add(-2 * time.Hour)}); err != nil {
		t.Fatal(err)
	}

	// Start runs startup pass (catches up on already-expired history) and launches background ticker.
	a.startAutoClear()
	defer a.stopAutoClear()

	hCnt, err := a.hist.Count(ctx)
	if err != nil || hCnt != 1 {
		t.Fatalf("history count after startup timed prune = %d (%v), want 1", hCnt, err)
	}
	// Clipboard entries were just recorded now, so neither is expired yet.
	cCnt, err := a.clip.Count(ctx, cliphist.DefaultTab)
	if err != nil || cCnt != 2 {
		t.Fatalf("clipboard count right after record = %d (%v), want 2", cCnt, err)
	}

	// Advance clock by 7 hours: unpinned clipboard item (>6h) is pruned, pinned stays; recent history (9h < 12h) stays.
	cDel, hDel := a.runAutoClear(false, time.Now().Add(7*time.Hour))
	if cDel != 1 || hDel != 0 {
		t.Fatalf("prune at +7h deleted (%d, %d), want (1, 0)", cDel, hDel)
	}
	items, err := a.clip.List(ctx, cliphist.DefaultTab, "", 10)
	if err != nil || len(items) != 1 || items[0].ID != pinnedID {
		t.Fatalf("clipboard after +7h = %+v (%v), want only pinned %d", items, err, pinnedID)
	}

	// Advance clock by 15 hours: recent history (>12h) is pruned too.
	cDel, hDel = a.runAutoClear(false, time.Now().Add(15*time.Hour))
	if cDel != 0 || hDel != 1 {
		t.Fatalf("prune at +15h deleted (%d, %d), want (0, 1)", cDel, hDel)
	}

	// Trigger wake and stop cleanly.
	a.triggerAutoClearNow()
	a.stopAutoClear()
}
