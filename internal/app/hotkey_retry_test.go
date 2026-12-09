//go:build windows

package app

import (
	"strings"
	"testing"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/hotkey"
)

func pickFreeTestHotkey(t *testing.T, mgr *hotkey.Manager) (string, hotkey.Hotkey) {
	t.Helper()
	candidates := []string{
		"Ctrl+Alt+Shift+F11",
		"Ctrl+Alt+Shift+F10",
		"Ctrl+Alt+Shift+F9",
		"Ctrl+Alt+Shift+F8",
		"Ctrl+Alt+Shift+F7",
	}
	for _, raw := range candidates {
		hk, err := hotkey.Parse(raw)
		if err != nil {
			continue
		}
		if err := mgr.Register(999, hk); err == nil {
			return raw, hk
		}
	}
	t.Skip("no free test hotkey available on this desktop session")
	return "", hotkey.Hotkey{}
}

func TestHotkeyRetryReclaimsTakenHotkey(t *testing.T) {
	blocker, err := hotkey.NewManager()
	if err != nil {
		t.Fatalf("blocker NewManager: %v", err)
	}
	defer blocker.Close()

	rawHK, parsedHK := pickFreeTestHotkey(t, blocker)
	// blocker currently holds rawHK at id=999.

	appMgr, err := hotkey.NewManager()
	if err != nil {
		t.Fatalf("app NewManager: %v", err)
	}
	defer appMgr.Close()

	a := &App{
		hk: appMgr,
		cfg: config.Config{
			Hotkeys: config.Hotkeys{
				QuickLauncher: rawHK,
			},
		},
	}
	defer a.stopHotkeyTimers()

	// 1. Initial register fails with IsTaken and queues QuickLauncher for auto-reclaim.
	problems := a.registerHotkeys()
	if len(problems) != 1 {
		t.Fatalf("expected 1 registration problem while occupied, got %v", problems)
	}
	if _, ok := a.bound[QuickLauncher]; ok {
		t.Fatalf("QuickLauncher should not be bound while occupied")
	}
	if a.hotkeyConflicts[QuickLauncher] == "" {
		t.Fatalf("expected conflict reason recorded for QuickLauncher")
	}
	if got, ok := a.pendingHotkeys[QuickLauncher]; !ok || got != parsedHK {
		t.Fatalf("expected QuickLauncher queued in pendingHotkeys, got ok=%v hk=%v", ok, got)
	}
	if msg := a.startupHotkeyConflictMessage(); !strings.Contains(msg, rawHK) {
		t.Fatalf("expected startup conflict message to include %s, got %q", rawHK, msg)
	}

	// 2. Retrying while still occupied must stay pending without disturbing state.
	reclaimed, rem := a.retryPendingHotkeys()
	if len(reclaimed) != 0 || rem != 1 {
		t.Fatalf("expected (0 reclaimed, 1 remaining) while occupied, got (%v, %d)", reclaimed, rem)
	}

	// 3. While paused for hotkey recording, retry must do nothing even if key frees up.
	if err := blocker.Unregister(999); err != nil {
		t.Fatalf("blocker Unregister: %v", err)
	}
	a.pauseHotkeys(true)
	reclaimed, rem = a.retryPendingHotkeys()
	if len(reclaimed) != 0 || rem != 0 {
		t.Fatalf("expected retry no-op while paused, got (%v, %d)", reclaimed, rem)
	}

	// Re-occupy, unpause (fails again -> re-queues pending), then release and reclaim!
	if err := blocker.Register(999, parsedHK); err != nil {
		t.Fatalf("blocker re-Register: %v", err)
	}
	a.pauseHotkeys(false)
	if len(a.pendingHotkeys) != 1 {
		t.Fatalf("expected QuickLauncher re-queued after unpause while occupied, got %d", len(a.pendingHotkeys))
	}

	// 4. Conflicting app exits (unregisters hotkey) -> retry reclaims it cleanly!
	if err := blocker.Unregister(999); err != nil {
		t.Fatalf("blocker Unregister #2: %v", err)
	}
	reclaimed, rem = a.retryPendingHotkeys()
	if len(reclaimed) != 1 || reclaimed[0] != QuickLauncher || rem != 0 {
		t.Fatalf("expected QuickLauncher reclaimed with 0 remaining, got reclaimed=%v rem=%d", reclaimed, rem)
	}
	if a.bound[QuickLauncher] != parsedHK {
		t.Fatalf("expected QuickLauncher bound=%v, got %v", parsedHK, a.bound[QuickLauncher])
	}
	if a.hotkeyConflicts[QuickLauncher] != "" {
		t.Fatalf("expected conflict cleared after reclaim, got %q", a.hotkeyConflicts[QuickLauncher])
	}
	if msg := a.startupHotkeyConflictMessage(); msg != "" {
		t.Fatalf("expected empty startup conflict message after reclaim, got %q", msg)
	}

	// 5. Verify SnipGlyph truly owns the OS hotkey now.
	if err := blocker.Register(999, parsedHK); !hotkey.IsTaken(err) {
		t.Fatalf("expected OS hotkey to be owned by SnipGlyph after reclaim, blocker.Register err=%v", err)
	}
}

func TestHotkeyRetryIntervalBackoff(t *testing.T) {
	for i := 0; i < hotkeyRetryFastAttempts; i++ {
		if d := hotkeyRetryInterval(i); d != hotkeyRetryFastInterval {
			t.Fatalf("attempt %d: got %v want %v", i, d, hotkeyRetryFastInterval)
		}
	}
	if d := hotkeyRetryInterval(hotkeyRetryFastAttempts); d != hotkeyRetrySlowInterval {
		t.Fatalf("slow attempt: got %v want %v", d, hotkeyRetrySlowInterval)
	}
}
