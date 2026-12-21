//go:build windows

package ui

import (
	"context"
	"image"
	"testing"
	"time"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/selbar"
)

func TestSelectionBarGPUShowClickFlashHide(t *testing.T) {
	requireUITests(t)

	invoked := make(chan selbar.ActionID, 4)
	var bar *SelectionBar
	var shown bool
	var barHWND, fgHWND uintptr

	sel := selbar.Selection{
		Text:        "https://github.com/mioclip/mioclip",
		Method:      selbar.CaptureUIAutomation,
		PosLevel:    selbar.PosSelFull,
		StartTop:    selbar.Point{X: 300, Y: 300},
		StartBottom: selbar.Point{X: 300, Y: 322},
		EndTop:      selbar.Point{X: 620, Y: 300},
		EndBottom:   selbar.Point{X: 620, Y: 322},
		MouseStart:  selbar.Point{X: 305, Y: 310},
		MouseEnd:    selbar.Point{X: 615, Y: 312},
		TriggerKind: selbar.TriggerDrag,
		IsEditable:  true,
	}
	cfg := selbar.DefaultConfig()
	offers := selbar.MatchOffers(cfg, selbar.OfferContext{
		Selection:   sel,
		Facts:       selbar.AnalyzeText(sel.Text),
		ClipboardOK: true,
		AIConfigOK:  true,
		TranslateOK: true,
	})

	Do(func() {
		bar = NewSelectionBar(func(_ selbar.Selection, of selbar.Offer) {
			invoked <- of.ID
		}, nil)
		shown = bar.Show(sel, offers, 0)
		barHWND = bar.HWND()
		fgHWND = host.ForegroundWindow()
	})
	if !shown || barHWND == 0 {
		t.Fatalf("SelectionBar failed to show (shown=%v hwnd=%#x)", shown, barHWND)
	}
	if fgHWND == barHWND {
		t.Errorf("SelectionBar must be non-activating (WS_EX_NOACTIVATE), but stole foreground")
	}
	defer Do(func() { bar.Dispose() })

	time.Sleep(180 * time.Millisecond)

	// Hover the Translate button (index 3) so the sliding Fluent hover pill and colored icons show in the capture,
	// then click the first button (Copy).
	Do(func() {
		if len(bar.buttons) > 3 {
			trBtn := bar.buttons[3]
			bar.handleEvent(host.Event{Kind: host.EventMouseMove, X: trBtn.Bounds.X + trBtn.Bounds.W*0.5, Y: trBtn.Bounds.Y + trBtn.Bounds.H*0.5})
		}
	})
	time.Sleep(150 * time.Millisecond)
	Do(func() {
		snapWindowIfRequested(t, bar.win, "selection_bar.png")
		btn := bar.buttons[0]
		cx := btn.Bounds.X + btn.Bounds.W*0.5
		cy := btn.Bounds.Y + btn.Bounds.H*0.5
		bar.handleEvent(host.Event{Kind: host.EventMouseMove, X: cx, Y: cy})
		bar.handleEvent(host.Event{Kind: host.EventMouseDown, Button: host.ButtonLeft, X: cx, Y: cy})
		bar.handleEvent(host.Event{Kind: host.EventMouseUp, Button: host.ButtonLeft, X: cx, Y: cy})
	})

	select {
	case got := <-invoked:
		if got != selbar.ActionCopy {
			t.Fatalf("clicked first button -> got %q, want %q", got, selbar.ActionCopy)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("clicking SelectionBar button did not invoke callback")
	}

	Do(func() {
		bar.ShowFlash("已复制", 180*time.Millisecond)
	})
	time.Sleep(80 * time.Millisecond)
	Do(func() {
		snapWindowIfRequested(t, bar.win, "selection_bar_flash.png")
	})
	time.Sleep(240 * time.Millisecond)

	var stillVis bool
	Do(func() { stillVis = bar.Visible() })
	if stillVis {
		t.Errorf("SelectionBar should auto-hide after ShowFlash duration")
	}

	// Verify Hold single-button pill renders "图标 + 粘贴" cleanly.
	holdSel := selbar.Selection{
		TriggerKind: selbar.TriggerHold,
		IsEditable:  true,
		PosLevel:    selbar.PosMouseSingle,
		MouseStart:  selbar.Point{X: 400, Y: 400},
		MouseEnd:    selbar.Point{X: 400, Y: 400},
	}
	holdOffers := selbar.MatchOffers(cfg, selbar.OfferContext{
		Selection:   holdSel,
		ClipboardOK: true,
	})
	Do(func() {
		bar.Show(holdSel, holdOffers, 0)
	})
	time.Sleep(160 * time.Millisecond)
	Do(func() {
		snapWindowIfRequested(t, bar.win, "selection_bar_hold.png")
		bar.Hide()
	})
}

func TestAIQuickPopupGPUStreaming(t *testing.T) {
	requireUITests(t)

	var p *AIQuickPopup
	var openErr error
	closed := make(chan struct{})

	Do(func() {
		p, openErr = NewAIQuickPopup(AIQuickPopupOptions{
			Anchor:     image.Rect(300, 260, 620, 300),
			SourceText: "SnipGlyph native Fluent 2 selection toolbar.",
			InitialID:  selbar.ActionAISummarize,
			CanReplace: true,
			OnRunPreset: func(_ context.Context, preset selbar.AIPreset, _ string, partial func(string)) (string, error) {
				partial("正在流式输出…")
				time.Sleep(40 * time.Millisecond)
				final := preset.Title + "结果：简洁原生 Fluent 2 划词工具条。"
				partial(final)
				return final, nil
			},
			OnClose: func() { close(closed) },
		})
		if openErr == nil {
			p.setPinned(true)
		}
	})
	if openErr != nil {
		t.Fatal(openErr)
	}
	time.Sleep(260 * time.Millisecond)

	var resultText string
	var copyDisabled, replaceDisabled bool
	Do(func() {
		resultText = p.resultEd.Text()
		copyDisabled = p.copyBt.Disabled
		replaceDisabled = p.replaceBt.Disabled
		snapWindowIfRequested(t, p.win, "ai_quick_popup.png")
		p.Close()
	})
	if resultText == "" {
		t.Fatal("expected streamed AI quick popup result")
	}
	if copyDisabled || replaceDisabled {
		t.Errorf("expected copy & replace enabled after stream: copyDisabled=%v replaceDisabled=%v", copyDisabled, replaceDisabled)
	}
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("AIQuickPopup OnClose did not fire")
	}
}

func TestSettingsSelectionBarCategoryGPU(t *testing.T) {
	requireUITests(t)
	clipStore, _ := clipFixture(t)
	cfg := config.Default()
	saved := make(chan config.Config, 8)

	var ws *Workspace
	var wsErr error
	Do(func() {
		ws, wsErr = NewWorkspace(WorkspaceOptions{
			ClipStore:     clipStore,
			CurrentConfig: func() config.Config { return cfg },
			SaveSettings: func(c config.Config, _ bool) ([]string, error) {
				cfg = c
				saved <- c
				return nil, nil
			},
		})
		if wsErr == nil {
			ws.holdOpen = true
			ws.OpenPage(PageSettings)
			ws.setP.selectCat(catSelectionBar)
		}
	})
	if wsErr != nil {
		t.Fatal(wsErr)
	}
	defer Do(func() { ws.Dispose() })
	time.Sleep(350 * time.Millisecond)

	var defaultEnabled bool
	var builtinCount int
	var hasEditor bool
	Do(func() {
		p := ws.setP
		p.layoutControls()
		defaultEnabled = p.selEnableTog.Checked
		builtinCount = p.selBuiltinRuleCount
		hasEditor = p.selbarEd != nil && len(p.selbarEd.items) >= 10
		snapWindowIfRequested(t, ws.win, "settings_selbar.png")
	})
	if defaultEnabled {
		t.Errorf("selection toolbar should default to disabled")
	}
	if builtinCount < 10 {
		t.Errorf("expected >=10 bundled official MIT rules, got %d", builtinCount)
	}
	if !hasEditor {
		t.Fatalf("expected selbarEditor initialized with default actions")
	}

	// Scroll to the visual toolbar editor so its preview chips are in view and painted.
	Do(func() {
		ws.setP.showSection(catSelectionBar, i18n.Tr("工具条按钮"))
		ws.win.Invalidate()
	})
	time.Sleep(220 * time.Millisecond)

	// Drag the last enabled action into the hidden tray and verify config saves.
	var initialHidden int
	Do(func() {
		snapWindowIfRequested(t, ws.win, "settings_selbar_editor.png")
		e := ws.setP.selbarEd
		initialHidden = len(e.hidden)
		if len(e.btns) > 0 {
			from := e.btns[len(e.btns)-1].Rect
			to := gfx.Point{X: e.tray.rect.X + e.tray.rect.W*0.5, Y: e.tray.rect.Y + e.tray.rect.H*0.5}
			dragTo(ws.handleEvent, from, to)
		}
		ws.setP.flush()
	})
	if initialHidden != 2 {
		t.Errorf("expected 2 default hidden actions (AI Summarize & AI Polish), got %d", initialHidden)
	}

	select {
	case got := <-saved:
		hiddenN := 0
		for _, a := range got.Suite.SelectionBar.Actions {
			if !a.Enabled {
				hiddenN++
			}
		}
		if hiddenN != initialHidden+1 {
			t.Errorf("expected %d hidden actions after dragging into tray, got %d", initialHidden+1, hiddenN)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("dragging button in selbarEditor did not save settings")
	}
}
