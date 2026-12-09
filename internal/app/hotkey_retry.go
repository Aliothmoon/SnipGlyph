package app

import (
	"fmt"
	"log/slog"
	"strings"
	"time"

	"SnipGlyph/internal/hotkey"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/ui"
)

const (
	hotkeyRetryFastInterval = 5 * time.Second
	hotkeyRetrySlowInterval = 15 * time.Second
	hotkeyRetryFastAttempts = 12 // ~60s at 5s cadence for boot-time startup races
	startupHotkeyWarnDelay  = 15 * time.Second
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

func (a *App) stopStartupHotkeyWarn() {
	a.hkRetryMu.Lock()
	a.hkWarnGen++
	if a.hkWarnTimer != nil {
		a.hkWarnTimer.Stop()
		a.hkWarnTimer = nil
	}
	a.hkRetryMu.Unlock()
}

func (a *App) stopHotkeyTimers() {
	a.stopHotkeyRetry()
	a.stopStartupHotkeyWarn()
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
	if len(a.hotkeyConflicts) == 0 {
		a.stopStartupHotkeyWarn()
	}
	return reclaimed, len(a.pendingHotkeys)
}

func (a *App) startupHotkeyConflictMessage() string {
	if len(a.hotkeyConflicts) == 0 {
		return ""
	}
	tr := i18n.Current()
	var lines []string
	for _, act := range allActions {
		reason, ok := a.hotkeyConflicts[act]
		if !ok || reason == "" {
			continue
		}
		raw := act.hotkey(a.cfg.Hotkeys)
		if hk, err := hotkey.Parse(raw); err == nil {
			lines = append(lines, fmt.Sprintf(tr.TrayHotkeyRegErr, act, hk, reason))
		} else {
			lines = append(lines, reason)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	if len(a.pendingHotkeys) > 0 {
		lines = append(lines, i18n.Tr("冲突程序退出后将自动恢复绑定"))
	}
	return strings.Join(lines, "\n")
}

// scheduleStartupHotkeyWarn posts a single delayed tray notification if any
// startup hotkey remains occupied after the initial boot grace window.
func (a *App) scheduleStartupHotkeyWarn() {
	if a.hotkeysPaused || a.tray == nil || len(a.hotkeyConflicts) == 0 {
		return
	}
	a.hkRetryMu.Lock()
	if a.hkWarnTimer != nil {
		a.hkWarnTimer.Stop()
		a.hkWarnTimer = nil
	}
	a.hkWarnGen++
	gen := a.hkWarnGen
	a.hkWarnTimer = time.AfterFunc(startupHotkeyWarnDelay, func() {
		ui.Post(func() {
			a.hkRetryMu.Lock()
			match := a.hkWarnGen == gen
			if match {
				a.hkWarnTimer = nil
			}
			a.hkRetryMu.Unlock()
			if !match || a.hotkeysPaused || a.tray == nil {
				return
			}
			// Give pending hotkeys one last check right before alerting the user.
			a.retryPendingHotkeys()
			if msg := a.startupHotkeyConflictMessage(); msg != "" {
				a.tray.Warn(i18n.Current().TrayStartupProblemsTitle, msg)
			}
		})
	})
	a.hkRetryMu.Unlock()
}
