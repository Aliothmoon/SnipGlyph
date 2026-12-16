package app

import (
	"context"
	"log/slog"
	"time"

	"SnipGlyph/internal/ui"
)

const autoClearInterval = 5 * time.Minute

// startAutoClear runs the startup auto-clear pass synchronously (so initial
// workspace renders never flash already-expired records) and spawns the
// periodic background pruner.
func (a *App) startAutoClear() {
	if a.clip == nil && a.hist == nil {
		return
	}
	a.runAutoClear(true, time.Now())

	ctx, stop := context.WithCancel(context.Background())
	wake := make(chan struct{}, 1)
	done := make(chan struct{})
	a.autoClearStop = stop
	a.autoClearWake = wake
	a.autoClearDone = done

	go func() {
		defer close(done)
		ticker := time.NewTicker(autoClearInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				a.runAutoClear(false, time.Now())
			case <-wake:
				a.runAutoClear(false, time.Now())
			}
		}
	}()
}

// stopAutoClear terminates the background pruner and waits for any in-flight
// database operation to finish before stores are closed.
func (a *App) stopAutoClear() {
	if a.autoClearStop == nil {
		return
	}
	a.autoClearStop()
	if a.autoClearDone != nil {
		<-a.autoClearDone
	}
	a.autoClearStop = nil
	a.autoClearWake = nil
	a.autoClearDone = nil
}

// triggerAutoClearNow wakes the background pruner after settings are saved
// when a time-based policy is active. Restart-only policies wait for restart.
func (a *App) triggerAutoClearNow() {
	if a.autoClearWake == nil {
		return
	}
	cfg := a.configSnapshot()
	_, clipTimed := cfg.Clipboard.AutoClear.MaxAge()
	_, histTimed := cfg.History.AutoClear.MaxAge()
	if !clipTimed && !histTimed {
		return
	}
	select {
	case a.autoClearWake <- struct{}{}:
	default:
	}
}

// runAutoClear applies the configured clipboard and history auto-clear policies.
// When startup is true, "on_restart" policies are executed in addition to
// time-based policies (catching up on items that expired while the app was off).
func (a *App) runAutoClear(startup bool, now time.Time) (clipDeleted, histDeleted int64) {
	cfg := a.configSnapshot()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if a.clip != nil {
		switch {
		case startup && cfg.Clipboard.AutoClear.ClearOnRestart():
			n, err := a.clip.ClearUnpinned(ctx)
			if err != nil {
				slog.Warn("auto-clear clipboard on restart failed", "err", err)
			} else if n > 0 {
				clipDeleted = n
				slog.Info("auto-cleared unpinned clipboard items on restart", "deleted", n)
			}
		default:
			if dur, ok := cfg.Clipboard.AutoClear.MaxAge(); ok {
				n, err := a.clip.PruneOlderThan(ctx, now.Add(-dur))
				if err != nil {
					slog.Warn("auto-prune clipboard failed", "err", err)
				} else if n > 0 {
					clipDeleted = n
					slog.Info("auto-pruned expired clipboard items", "deleted", n, "policy", cfg.Clipboard.AutoClear.NormalizedPolicy())
				}
			}
		}
	}

	if a.hist != nil {
		switch {
		case startup && cfg.History.AutoClear.ClearOnRestart():
			cnt, err := a.hist.Count(ctx)
			if err != nil {
				slog.Warn("count history before restart auto-clear failed", "err", err)
			} else if cnt > 0 {
				if err := a.hist.Clear(ctx); err != nil {
					slog.Warn("auto-clear history on restart failed", "err", err)
				} else {
					histDeleted = int64(cnt)
					slog.Info("auto-cleared history on restart", "deleted", cnt)
				}
			}
		default:
			if dur, ok := cfg.History.AutoClear.MaxAge(); ok {
				n, err := a.hist.PruneOlderThan(ctx, now.Add(-dur))
				if err != nil {
					slog.Warn("auto-prune history failed", "err", err)
				} else if n > 0 {
					histDeleted = n
					slog.Info("auto-pruned expired history entries", "deleted", n, "policy", cfg.History.AutoClear.NormalizedPolicy())
				}
			}
		}
	}

	if !startup && (clipDeleted > 0 || histDeleted > 0) {
		ui.Post(func() {
			if a.workspace == nil {
				return
			}
			if clipDeleted > 0 {
				a.workspace.RefreshClipboard()
			}
			if histDeleted > 0 {
				a.workspace.RefreshHistory()
			}
		})
	}
	return clipDeleted, histDeleted
}
