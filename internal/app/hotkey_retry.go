package app

import (
	"log/slog"
	"time"

	"SnipGlyph/internal/hotkey"
	"SnipGlyph/internal/ui"
)

const (
	hotkeyRetryFastInterval = 5 * time.Second
	hotkeyRetrySlowInterval = 15 * time.Second
	hotkeyRetryFastAttempts = 12 // ~60s at 5s cadence for boot-time startup races
)

func hotkeyRetryInterval(attempt int) time.Duration {
	if attempt < hotkeyRetryFastAttempts {
		return hotkeyRetryFastInterval
	}
	return hotkeyRetrySlowInterval
}

func (a *App) stopHotkeyRetry() {
	a.hkRetryMu.Lock()
	a.hkRetryGen++
	if a.hkRetryTimer != nil {
		a.hkRetryTimer.Stop()
		a.hkRetryTimer = nil
	}
	a.hkRetryMu.Unlock()
}

func (a *App) scheduleHotkeyRetry() {
	if a.hotkeysPaused || a.hk == nil || len(a.pendingHotkeys) == 0 {
		return
	}
	delay := hotkeyRetryInterval(a.hkRetryAttempts)
	a.hkRetryMu.Lock()
	if a.hkRetryTimer != nil {
		a.hkRetryTimer.Stop()
		a.hkRetryTimer = nil
	}
	a.hkRetryGen++
	gen := a.hkRetryGen
	a.hkRetryTimer = time.AfterFunc(delay, func() {
		ui.Post(func() {
			a.hkRetryMu.Lock()
			match := a.hkRetryGen == gen
			if match {
				a.hkRetryTimer = nil
			}
			a.hkRetryMu.Unlock()
			if !match || a.hotkeysPaused {
				return
			}
			a.hkRetryAttempts++
			_, remaining := a.retryPendingHotkeys()
			if remaining > 0 {
				a.scheduleHotkeyRetry()
			}
		})
	})
	a.hkRetryMu.Unlock()
}

// retryPendingHotkeys attempts to register only hotkeys that previously failed
// with ERROR_HOTKEY_ALREADY_REGISTERED without disturbing already-bound keys.
// Must run on the UI thread.
func (a *App) retryPendingHotkeys() (reclaimed []Action, remaining int) {
	if a.hotkeysPaused || a.hk == nil || len(a.pendingHotkeys) == 0 {
		return nil, 0
	}
	for _, act := range allActions {
		hk, ok := a.pendingHotkeys[act]
		if !ok {
			continue
		}
		if err := a.hk.Register(int(act), hk); err != nil {
			if !hotkey.IsTaken(err) {
				delete(a.pendingHotkeys, act)
				slog.Warn("stop retrying hotkey", "action", act.logName(), "hotkey", hk, "err", err)
			}
			continue
		}
		delete(a.pendingHotkeys, act)
		delete(a.hotkeyConflicts, act)
		if a.bound == nil {
			a.bound = map[Action]hotkey.Hotkey{}
		}
		a.bound[act] = hk
		reclaimed = append(reclaimed, act)
		slog.Info("hotkey reclaimed", "action", act.logName(), "hotkey", hk)
	}
	if len(reclaimed) > 0 {
		if a.tray != nil {
			if err := a.tray.SetMenu(a.menu()); err != nil {
				slog.Error("rebuild tray menu", "err", err)
			}
		}
		if a.workspace != nil {
			a.workspace.Invalidate()
		}
	}
	return reclaimed, len(a.pendingHotkeys)
}
