package app

import (
	"context"
	"fmt"
	"image"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"SnipGlyph/internal/ai"
	"SnipGlyph/internal/config"
	"SnipGlyph/internal/history"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/input"
	"SnipGlyph/internal/selbar"
	"SnipGlyph/internal/shellexec"
	"SnipGlyph/internal/toast"
	"SnipGlyph/internal/ui"
	"SnipGlyph/internal/winapi"
	"SnipGlyph/internal/winclip"
)

func (a *App) selectionRulesDir() string {
	return filepath.Join(a.dataDir(), "rules")
}

func (a *App) compileSelectionRules(cfg selbar.Config) *selbar.CompiledRules {
	packs, warns := selbar.LoadRulePacks(cfg, a.selectionRulesDir())
	for _, w := range warns {
		slog.Warn("selection rule pack warning", "detail", w)
	}
	return selbar.CompileRules(cfg.AppRules, cfg.ExcludedWebsites, packs)
}

func (a *App) selectionClipHooks() selbar.ClipboardHooks {
	return selbar.ClipboardHooks{
		Pause: func() {
			a.clipPaused.Store(true)
		},
		Resume: func(modified bool) {
			if modified {
				a.ownClipboardChange()
			}
			a.clipPaused.Store(false)
		},
	}
}

// initSelectionBar creates the floating Fluent 2 SelectionBar and starts the selection
// capture service when enabled in settings. Must run on the UI thread (from initSuite).
func (a *App) initSelectionBar() {
	cfg := a.cfg.Suite.SelectionBar
	cfg.Normalize()
	a.selRules = a.compileSelectionRules(cfg)
	a.selBarUI = ui.NewSelectionBar(a.handleSelectionBarInvoke, nil)
	a.selSvc = selbar.NewService(cfg, a.selRules, selbar.ServiceCallbacks{
		OnShow:    a.onSelectionCaptured,
		OnDismiss: func() { ui.Post(a.hideSelectionBar) },
		ClipHooks: a.selectionClipHooks(),
	})
	if cfg.Enabled {
		if err := a.selSvc.Start(); err != nil {
			slog.Warn("start selection bar service failed", "err", err)
		}
	}
}

func (a *App) applySelectionBarConfig() {
	if a.selSvc == nil {
		return
	}
	cfg := a.cfg.Suite.SelectionBar
	cfg.Normalize()
	a.selRules = a.compileSelectionRules(cfg)
	a.selSvc.UpdateConfig(cfg, a.selRules)
	if !cfg.Enabled && a.selBarUI != nil {
		a.selBarUI.Hide()
	}
}

func (a *App) closeSelectionBar() {
	if a.selSvc != nil {
		a.selSvc.Stop()
		a.selSvc = nil
	}
	if a.selBarUI != nil {
		a.selBarUI.Dispose()
		a.selBarUI = nil
	}
}

func (a *App) hideSelectionBar() {
	if a.selBarUI != nil {
		a.selBarUI.Hide()
	}
}

func (a *App) selectionAIReady() bool {
	ac := a.cfg.Suite.AI
	prov := ai.ProviderKind(ac.Provider)
	if prov == "" {
		prov = ai.ProviderOpenAI
	}
	return prov == ai.ProviderOpenAI && (strings.TrimSpace(string(ac.APIKey)) != "" || ai.IsLocalEndpoint(ac.BaseURL))
}

func (a *App) onSelectionCaptured(sel selbar.Selection, hotkey bool) {
	clipHasText := winclip.HasText()
	facts := selbar.AnalyzeText(sel.Text)

	ui.Post(func() {
		if a.selBarUI == nil {
			return
		}
		cfg := a.cfg.Suite.SelectionBar
		if !hotkey && !cfg.Enabled {
			return
		}
		offers := selbar.MatchOffers(cfg, selbar.OfferContext{
			Selection:   sel,
			Facts:       facts,
			ClipboardOK: clipHasText,
			AIConfigOK:  a.selectionAIReady(),
			TranslateOK: len(a.engines) > 0,
		})
		if len(offers) == 0 {
			a.selBarUI.Hide()
			return
		}
		if a.selBarUI.Show(sel, offers, cfg.OffsetYDip) && a.selSvc != nil {
			a.selSvc.SetBarHWND(a.selBarUI.HWND())
		}
	})
}

func (a *App) handleSelectionBarInvoke(sel selbar.Selection, offer selbar.Offer) {
	// Direct editing actions run without waiting for deferred text capture.
	switch offer.ID {
	case selbar.ActionCopy:
		if sel.Deferred {
			a.selBarUI.ShowFlash(i18n.Tr("已复制"), 550*time.Millisecond)
			go func() {
				_ = input.SendCopyShortcut(string(sel.Profile.CopyShortcut))
			}()
			return
		}
		txt := offer.Payload
		if txt == "" {
			txt = sel.Text
		}
		winclip.SetTextAsync(txt, winclip.WriteOptions{}, nil)
		a.selBarUI.ShowFlash(i18n.Tr("已复制"), 550*time.Millisecond)
		return

	case selbar.ActionCut:
		a.selBarUI.Hide()
		go func() {
			_ = input.SendCut()
		}()
		return

	case selbar.ActionPaste:
		a.selBarUI.Hide()
		go func() {
			_ = input.SendPasteShortcut(string(sel.Profile.PasteShortcut))
		}()
		return
	}

	// Non-editing actions hide the toolbar first, fetch deferred text on a worker if needed, then dispatch.
	a.selBarUI.Hide()
	searchTpl := a.cfg.Suite.SelectionBar.SearchURLTemplate

	go func() {
		text := offer.Payload
		if sel.Deferred {
			fetched, _, ok := selbar.FetchDeferredSelection(
				sel.Profile.StagedWriteMs,
				sel.Profile.CopyShortcut,
				false,
				a.selectionClipHooks(),
			)
			if !ok || strings.TrimSpace(fetched) == "" {
				toast.Show(i18n.Current().GrabNoSelection, selectionAnchorRect(sel))
				return
			}
			sel.Text = fetched
			sel.Deferred = false
			facts := selbar.AnalyzeText(fetched)
			switch offer.ID {
			case selbar.ActionOpenURL:
				text = facts.URL
			case selbar.ActionOpenPath:
				text = facts.LocalPath
			case selbar.ActionSendMail:
				text = facts.Email
			default:
				text = facts.TrimmedText
			}
		}
		text = strings.TrimSpace(text)
		if text == "" {
			return
		}
		a.executeSelectionAction(sel, offer.ID, text, searchTpl)
	}()
}

func selectionAnchorRect(sel selbar.Selection) image.Rectangle {
	if sel.PosLevel == selbar.PosSelFull {
		return image.Rect(int(sel.StartTop.X), int(sel.StartTop.Y), int(sel.EndBottom.X), int(sel.EndBottom.Y))
	}
	x0, x1 := int(sel.MouseStart.X), int(sel.MouseEnd.X)
	if x0 > x1 {
		x0, x1 = x1, x0
	}
	y0, y1 := int(sel.MouseStart.Y), int(sel.MouseEnd.Y)
	if y0 > y1 {
		y0, y1 = y1, y0
	}
	return image.Rect(x0, y0, max(x1, x0+1), max(y1, y0+1))
}

func (a *App) executeSelectionAction(sel selbar.Selection, id selbar.ActionID, text, searchTpl string) {
	anchor := selectionAnchorRect(sel)

	switch id {
	case selbar.ActionTranslate:
		ui.Post(func() {
			s, err := a.newSession("SnipGlyph · "+SelectionTranslate.String(), anchor, history.Selection)
			if err != nil {
				slog.Error("open translate popup from selection bar", "err", err)
				return
			}
			s.popup.SetSource(text)
			a.remember(s.rec, text, "", "")
			a.translate(s, text, a.defaultEngine)
		})

	case selbar.ActionOpenURL:
		low := strings.ToLower(text)
		if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
			shellexec.Start(text, "", "")
		}

	case selbar.ActionOpenPath:
		shellexec.Start(text, "", "")

	case selbar.ActionSendMail:
		shellexec.Start("mailto:"+text, "", "")

	case selbar.ActionWebSearch:
		targetURL := selbar.BuildSearchURL(searchTpl, text)
		shellexec.Start(targetURL, "", "")

	case selbar.ActionAISummarize, selbar.ActionAIPolish, selbar.ActionAIExplain:
		ui.Post(func() {
			cli := a.buildAIClient()
			_, err := ui.NewAIQuickPopup(ui.AIQuickPopupOptions{
				Anchor:     anchor,
				SourceText: text,
				InitialID:  id,
				CanReplace: sel.CanPaste() && sel.HWND != 0,
				OnRunPreset: func(ctx context.Context, preset selbar.AIPreset, source string, partial func(string)) (string, error) {
					return cli.PromptStream(ctx, preset.Prompt+source, partial)
				},
				OnReplace: func(result string) {
					go a.pasteIntoWindow(sel.HWND, result, sel.Profile.PasteShortcut, sel.Profile.PasteSettleMs)
				},
			})
			if err != nil {
				slog.Error("open AI quick popup", "err", err)
			}
		})
	}
}

func (a *App) pasteIntoWindow(targetHWND uintptr, text string, shortcut selbar.PasteShortcut, settleMs int) {
	if targetHWND == 0 || text == "" {
		return
	}
	if settleMs <= 0 {
		settleMs = 150
	}
	hooks := a.selectionClipHooks()
	hooks.Pause()
	defer hooks.Resume(true)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	saved, _ := winclip.Save(ctx)
	cancel()

	wctx, wcancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	err := winclip.SetText(wctx, text, winclip.WriteOptions{Hidden: true})
	wcancel()
	if err != nil {
		return
	}

	winapi.SetForegroundWindow.Call(targetHWND)
	time.Sleep(55 * time.Millisecond)
	_ = input.SendPasteShortcut(string(shortcut))
	time.Sleep(time.Duration(settleMs) * time.Millisecond)

	if len(saved) > 0 {
		rctx, rcancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
		_ = winclip.Restore(rctx, saved)
		rcancel()
	}
}

// ---------- Rule Pack Offline Management (mioclip.rules/v1 JSON) ----------

func (a *App) importSelectionRulePack(srcPath string) (string, error) {
	data, err := os.ReadFile(srcPath)
	if err != nil {
		return "", err
	}
	manifest, err := selbar.ParseManifest(data)
	if err != nil {
		return "", err
	}
	dir := a.selectionRulesDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	fileName := manifest.ID + ".json"
	destPath := filepath.Join(dir, fileName)
	if err := os.WriteFile(destPath, data, 0o644); err != nil {
		return "", err
	}

	a.mutateConfig(func(c *config.Config) {
		idx := slices.IndexFunc(c.Suite.SelectionBar.ImportedPacks, func(p selbar.ImportedPackInfo) bool {
			return strings.EqualFold(p.FileName, fileName)
		})
		if idx >= 0 {
			c.Suite.SelectionBar.ImportedPacks[idx].Enabled = true
		} else {
			c.Suite.SelectionBar.ImportedPacks = append(c.Suite.SelectionBar.ImportedPacks, selbar.ImportedPackInfo{
				FileName: fileName,
				Enabled:  true,
			})
		}
	})
	if a.opts.ConfigPath != "" {
		if err := config.Save(a.opts.ConfigPath, a.cfg); err != nil {
			slog.Warn("save config after importing rule pack", "err", err)
		}
	}
	a.applySelectionBarConfig()

	eng := i18n.Active() == i18n.En
	return fmt.Sprintf("%s (%d)", manifest.Name.Resolve(eng), len(manifest.Items)), nil
}

func (a *App) removeSelectionRulePack(fileName string) error {
	base := filepath.Base(fileName)
	if base == "" || base != fileName || base == "." || base == ".." {
		return fmt.Errorf("invalid pack file name")
	}
	_ = os.Remove(filepath.Join(a.selectionRulesDir(), base))
	a.mutateConfig(func(c *config.Config) {
		c.Suite.SelectionBar.ImportedPacks = slices.DeleteFunc(c.Suite.SelectionBar.ImportedPacks, func(p selbar.ImportedPackInfo) bool {
			return strings.EqualFold(p.FileName, base)
		})
	})
	if a.opts.ConfigPath != "" {
		if err := config.Save(a.opts.ConfigPath, a.cfg); err != nil {
			slog.Warn("save config after removing rule pack", "err", err)
		}
	}
	a.applySelectionBarConfig()
	return nil
}

func (a *App) selectionRulePackSummary() (builtinCount int, packs []ui.SelectionRulePackView) {
	cfg := a.cfg.Suite.SelectionBar
	eng := i18n.Active() == i18n.En
	if m, err := selbar.BuiltinOfficialManifest(); err == nil {
		builtinCount = len(m.Items)
	}
	dir := a.selectionRulesDir()
	for _, imp := range cfg.ImportedPacks {
		base := filepath.Base(imp.FileName)
		view := ui.SelectionRulePackView{
			FileName: base,
			Name:     base,
			Enabled:  imp.Enabled,
		}
		if data, err := os.ReadFile(filepath.Join(dir, base)); err == nil {
			if m, err := selbar.ParseManifest(data); err == nil {
				view.Name = m.Name.Resolve(eng)
				view.Version = m.Version
				view.RuleCount = len(m.Items)
			} else {
				view.Err = err.Error()
			}
		} else {
			view.Err = err.Error()
		}
		packs = append(packs, view)
	}
	return builtinCount, packs
}
