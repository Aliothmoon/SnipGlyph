package ui

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/updater"
)

// TestSettingsAutoClearAndReleaseNotesGPU verifies:
//   - Clipboard and history auto-clear toggles + policy dropdowns render and save into Config.
//   - Pre-update release notes dialog opens from Settings, scrolls, triggers DownloadUpdate,
//     and closes on Esc.
//   - Post-update ShowWhatsNew dialog opens with formatted release notes and closes cleanly.
func TestSettingsAutoClearAndReleaseNotesGPU(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	cfg := config.Default()

	var longNotes strings.Builder
	longNotes.WriteString("## What's Changed\n")
	for i := 1; i <= 18; i++ {
		longNotes.WriteString("- Added **feature item** with `auto_clear` protection and pinned guard\n")
	}
	longNotes.WriteString("\n### Fixes\n- Fixed tray update dialog scrolling\n")

	cachedRes := updater.CheckResult{
		CurrentVersion: "v0.8.0",
		LatestVersion:  "v0.9.0",
		HasUpdate:      true,
		AssetName:      "snipglyph-windows-amd64.exe",
		AssetURL:       "https://github.com/Aliothmoon/SnipGlyph/releases/download/v0.9.0/snipglyph-windows-amd64.exe",
		ReleaseURL:     "https://github.com/Aliothmoon/SnipGlyph/releases/tag/v0.9.0",
		ReleaseNotes:   longNotes.String(),
	}
	var dlTriggered atomic.Bool
	var histExpired atomic.Int64 // what CountHistoryOlderThan reports

	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore: clipStore,
			CountHistoryOlderThan: func(context.Context, time.Time) (int, error) {
				return int(histExpired.Load()), nil
			},
			AppVersion:    "v0.8.0",
			CurrentConfig: func() config.Config { return cfg },
			SaveSettings: func(c config.Config, _ bool) ([]string, error) {
				cfg = c
				return nil, nil
			},
			CachedUpdate: func() *updater.CheckResult {
				cp := cachedRes
				return &cp
			},
			DownloadUpdate: func(_ context.Context, _ updater.CheckResult, _ func(done, total int64)) (string, error) {
				dlTriggered.Store(true)
				return "staged.exe", nil
			},
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenPage(PageSettings)
			ws.setP.selectCat(catClipboard)
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	time.Sleep(250 * time.Millisecond)

	// 1. Verify auto-clear controls exist, toggle both ON, pick distinct policies, and save.
	var clipBoundsOK, histBoundsOK bool
	Do(func() {
		p := ws.setP
		p.layoutControls()
		clipBoundsOK = !p.clipAutoClearTog.Bounds.Empty() && !p.clipAutoClearDD.Bounds.Empty()
		histBoundsOK = !p.histAutoClearTog.Bounds.Empty() && !p.histAutoClearDD.Bounds.Empty()

		p.clipAutoClearDD.Selected = 0 // on_restart
		p.clipAutoClearDD.OnChange(0)
		p.clipAutoClearTog.SetChecked(true, theme.Current())
		p.clipAutoClearTog.OnChange(true)

		p.histAutoClearDD.Selected = 2 // 6h
		p.histAutoClearDD.OnChange(2)
		p.histAutoClearTog.SetChecked(true, theme.Current())
		p.histAutoClearTog.OnChange(true)
		ws.invalidate()
	})
	if !clipBoundsOK || !histBoundsOK {
		t.Fatalf("auto-clear control bounds empty: clip=%v hist=%v", clipBoundsOK, histBoundsOK)
	}
	time.Sleep(3 * settingsSaveSoon)

	var savedClip, savedHist config.AutoClear
	Do(func() {
		savedClip = cfg.Clipboard.AutoClear
		savedHist = cfg.History.AutoClear
	})
	if !savedClip.Enabled || savedClip.Policy != config.AutoClearOnRestart {
		t.Fatalf("saved Clipboard.AutoClear = %+v, want Enabled=true Policy=%q", savedClip, config.AutoClearOnRestart)
	}
	if !savedHist.Enabled || savedHist.Policy != config.AutoClear6Hours {
		t.Fatalf("saved History.AutoClear = %+v, want Enabled=true Policy=%q", savedHist, config.AutoClear6Hours)
	}

	// 2. Shortening the retention while records would expire asks first; nothing is
	// saved (so nothing pruned) until the user confirms.
	histExpired.Store(3)
	var confirmOpen bool
	var histSel int
	tightenHist := func() {
		p := ws.setP
		p.histAutoClearDD.Selected = 1 // 1h, tighter than the saved 6h
		p.histAutoClearDD.OnChange(1)
	}
	Do(func() {
		tightenHist()
		confirmOpen, histSel = ws.confirm.Active(), ws.setP.histAutoClearDD.Selected
	})
	if !confirmOpen || histSel != 2 {
		t.Fatalf("tightening history auto-clear: confirm open=%v dropdown=%d, want true and held at 2 (6h)", confirmOpen, histSel)
	}
	Do(func() { snapWindowIfRequested(t, ws.win, "settings_autoclear_confirm.png") })
	time.Sleep(3 * settingsSaveSoon)
	Do(func() { savedHist = cfg.History.AutoClear })
	if savedHist.Policy != config.AutoClear6Hours {
		t.Fatalf("unconfirmed change saved: History.AutoClear = %+v, want policy %q", savedHist, config.AutoClear6Hours)
	}

	Do(func() { ws.handleEvent(host.Event{Kind: host.EventKeyDown, VK: 0x1B}) }) // Esc cancels
	time.Sleep(400 * time.Millisecond)
	Do(func() { confirmOpen, histSel = ws.confirm.Active(), ws.setP.histAutoClearDD.Selected })
	if confirmOpen || histSel != 2 {
		t.Fatalf("after cancel: confirm open=%v dropdown=%d, want false and 2 (6h)", confirmOpen, histSel)
	}

	Do(func() {
		tightenHist()
		ws.handleEvent(host.Event{Kind: host.EventKeyDown, VK: 0x25}) // Left: focus the confirm button
		ws.handleEvent(host.Event{Kind: host.EventKeyDown, VK: 0x0D}) // Enter presses it
		histSel = ws.setP.histAutoClearDD.Selected
	})
	time.Sleep(3 * settingsSaveSoon)
	Do(func() { savedHist = cfg.History.AutoClear })
	if histSel != 1 || savedHist.Policy != config.AutoClear1Hour {
		t.Fatalf("after confirm: dropdown=%d saved=%+v, want 1 and policy %q", histSel, savedHist, config.AutoClear1Hour)
	}
	time.Sleep(400 * time.Millisecond) // let the confirm dialog finish closing

	// Scroll to show History & Clipboard section and snap if requested.
	Do(func() {
		ws.setP.scroller.SetImmediate(220)
		ws.invalidate()
	})
	time.Sleep(150 * time.Millisecond)
	Do(func() { snapWindowIfRequested(t, ws.win, "settings_autoclear.png") })

	// Scroll to bottom to verify Software Update row layout as well.
	Do(func() {
		ws.setP.scroller.SetImmediate(ws.setP.scroller.MaxOffset())
		ws.invalidate()
	})
	time.Sleep(150 * time.Millisecond)
	Do(func() { snapWindowIfRequested(t, ws.win, "settings_update_row.png") })

	// 2. Open pre-update release notes dialog from Settings, verify formatting & scroll, then Esc close.
	var notesBtnOK, dlgActive, hasPrimary bool
	var bodyText string
	var scrollAfterWheel float32
	Do(func() {
		p := ws.setP
		p.layoutControls()
		notesBtnOK = !p.updNotesBt.Bounds.Empty()
		p.updNotesBt.OnClick()
		dlgActive = ws.notesDlg.Active()
		hasPrimary = ws.notesDlg.hasPrimary
		bodyText = ws.notesDlg.body
	})
	if !notesBtnOK {
		t.Fatalf("expected updNotesBt to be visible when CachedUpdate has update")
	}
	if !dlgActive || !hasPrimary {
		t.Fatalf("pre-update release notes dialog state: active=%v hasPrimary=%v", dlgActive, hasPrimary)
	}
	if strings.Contains(bodyText, "##") || strings.Contains(bodyText, "**") || !strings.Contains(bodyText, "• Added feature item") {
		t.Fatalf("unexpected formatted body text:\n%s", bodyText)
	}
	time.Sleep(280 * time.Millisecond)
	Do(func() { snapWindowIfRequested(t, ws.win, "release_notes_pre_update.png") })

	Do(func() {
		cx := ws.notesDlg.cardRect.X + ws.notesDlg.cardRect.W*0.5
		cy := ws.notesDlg.cardRect.Y + ws.notesDlg.cardRect.H*0.5
		ws.notesDlg.HandleEvent(ws.win, host.Event{
			Kind:       host.EventMouseWheel,
			X:          cx,
			Y:          cy,
			WheelDelta: -120,
		}, theme.Current(), time.Now())
		scrollAfterWheel = ws.notesDlg.scroller.Target()
	})
	if scrollAfterWheel <= 0 {
		t.Fatalf("expected scrollable release notes to advance on wheel, got target=%v", scrollAfterWheel)
	}

	// Trigger primary action inside pre-update dialog -> starts DownloadUpdate and closes dialog.
	Do(func() {
		ws.notesDlg.primaryBt.OnClick()
	})
	time.Sleep(250 * time.Millisecond)
	if !dlTriggered.Load() {
		t.Fatalf("expected clicking primary action in pre-update release notes to invoke DownloadUpdate")
	}

	// 3. Post-update ShowWhatsNew dialog opens with info-only buttons and closes on Esc.
	var wnActive, wnPrimary bool
	Do(func() {
		ws.ShowWhatsNew(updater.WhatsNew{
			FromVersion:  "v0.8.0",
			ToVersion:    "v0.9.0",
			ReleaseNotes: "## Highlights\n- Clipboard auto-clear\n- What's New dialog",
			ReleaseURL:   cachedRes.ReleaseURL,
		})
		wnActive = ws.notesDlg.Active()
		wnPrimary = ws.notesDlg.hasPrimary
	})
	if !wnActive || wnPrimary {
		t.Fatalf("post-update ShowWhatsNew state: active=%v hasPrimary=%v, want true/false", wnActive, wnPrimary)
	}
	time.Sleep(280 * time.Millisecond)
	Do(func() { snapWindowIfRequested(t, ws.win, "release_notes_post_update.png") })

	Do(func() {
		ws.handleEvent(host.Event{Kind: host.EventKeyDown, VK: 0x1B})
	})
	time.Sleep(300 * time.Millisecond)
	Do(func() { wnActive = ws.notesDlg.Active() })
	if wnActive {
		t.Fatalf("expected Esc to close release notes dialog")
	}
}
