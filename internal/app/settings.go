package app

import (
	"context"
	"fmt"
	"image"
	"log/slog"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"SnipGlyph/internal/ai"
	"SnipGlyph/internal/autostart"
	"SnipGlyph/internal/config"
	"SnipGlyph/internal/history"
	"SnipGlyph/internal/hook"
	"SnipGlyph/internal/hotkey"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/imgcodec"
	"SnipGlyph/internal/netx"
	"SnipGlyph/internal/ocr"
	"SnipGlyph/internal/recorder"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/stitch"
	"SnipGlyph/internal/toast"
	"SnipGlyph/internal/tools"
	"SnipGlyph/internal/translate"
	"SnipGlyph/internal/ui"
	"SnipGlyph/internal/updater"
	"SnipGlyph/internal/viewer"
	"SnipGlyph/internal/winclip"
)

// runName is the program's value under the Run key.
const runName = "SnipGlyph"

// ensureWorkspace creates the unified Argus-style application window once. UI thread.
func (a *App) ensureWorkspace() error {
	if a.workspace != nil {
		return nil
	}
	var searchHist func(ctx context.Context, query string, limit int) ([]history.Entry, int, error)
	var deleteHist func(ctx context.Context, id int64) error
	var restoreHist func(ctx context.Context, e history.Entry) error
	var clearHist func(ctx context.Context) error
	var countHistOld func(ctx context.Context, cutoff time.Time) (int, error)
	if st := a.hist; st != nil {
		searchHist = func(ctx context.Context, query string, limit int) ([]history.Entry, int, error) {
			entries, err := st.Search(ctx, query, limit)
			if err != nil {
				return nil, 0, err
			}
			total, err := st.Count(ctx)
			return entries, total, err
		}
		deleteHist = st.Delete
		restoreHist = st.Restore
		clearHist = st.Clear
		countHistOld = st.CountOlderThan
	}

	ws, err := ui.NewWorkspace(ui.WorkspaceOptions{
		FileSearch: a.fileSearchUIOptions(),
		OnLauncherAutoHide: func() {
			a.launcherResume = launcherResumeWorkspace
			a.launcherResumeAt = time.Now()
		},
		OnExplicitHide: func() {
			if a.launcherResume == launcherResumeWorkspace {
				a.launcherResume = launcherResumeNone
			}
		},
		ClipStore: a.clip,
		ClipRecording: a.cfg.Clipboard.Enabled,
		PasteClip:     a.pasteClip,
		CopyClip:      func(id int64) { a.putClip(id, false, nil) },

		HistRecording:  a.cfg.History.Enabled,
		SearchHistory:  searchHist,
		DeleteHistory:  deleteHist,
		RestoreHistory: restoreHist,
		ClearHistory:   clearHist,

		CountHistoryOlderThan: countHistOld,
		OpenEntryPopup:        a.openEntry,

		Engines: func() ([]string, int) {
			names := make([]string, len(a.engines))
			for i, e := range a.engines {
				names[i] = e.Name()
			}
			return names, a.defaultEngine
		},
		TranslateText:              a.translateWorkspace,
		TranslateTextStream:        a.translateWorkspaceStream,
		TriggerScreenshotOCR:       func() { go a.screenshotOCREx(ScreenshotOCR, false, true) },
		TriggerScreenshotTranslate: func() { go a.screenshotOCREx(ScreenshotTranslate, false, true) },
		TriggerScreenshotFormula:   func() { go a.screenshotFormulaToWorkspace() },
		TriggerScreenshotBBox:      func() { go a.screenshotToBBox() },
		RecognizeFormulaImage:      a.recognizeFormulaStrings,
		RecognizeImageText:         a.recognizeImageText,
		OnPinFormula: func(latex string) {
			if a.pinMgr != nil {
				ui.Do(func() { _ = a.pinMgr.PinFormula(latex) })
			}
		},

		CurrentConfig: func() config.Config { return a.cfg },
		OCREngine: func() (builtin bool, version string) {
			return a.ocr.Source() == ocr.SourceBuiltin, a.ocr.Version()
		},
		ProbeOCR: a.probeOCRStatus,
		TestOCR:  a.testOCREngine,
		AutostartStatus: func() bool {
			on, _, err := autostart.Status(runName)
			if err != nil {
				slog.Warn("read autostart", "err", err)
			}
			return on
		},
		SaveSettings:      a.saveSettings,
		HotkeyWarnings:    a.hotkeyWarnings,
		ProbeHotkey:       a.probeHotkey,
		ListenKeys:        a.pauseHotkeys,
		TestBaidu:         testBaidu,
		TestGoogle:        testGoogle,
		TestIndex:         testIndexTranslate,
		StitchRecoveryDir: filepath.Join(a.dataDir(), "stitch_recovery"),
		OnStitchEdit:      func(img *image.NRGBA) { a.openImageEditor(img, nil) },
		OnStitchPin:       func(img *image.NRGBA) { a.pinImageSimple(img) },
		OnPinGIF: func(gifBytes []byte, title string) {
			if a.pinMgr != nil && len(gifBytes) > 0 {
				go func() { _ = a.pinMgr.PinDynamicBytes(".gif", title, gifBytes) }()
			}
		},
		OnStitchSave: func(img *image.NRGBA, caps stitch.ExportCapabilities) string {
			if img == nil {
				return ""
			}
			var sc save.ExportCapabilities
			if !caps.CanJPG {
				sc.AllowedFormats = []save.Format{save.FormatPNG, save.FormatWebP, save.FormatQOI, save.FormatTIFF, save.FormatBMP, save.FormatPDF}
			}
			a.openModernSaveSource(save.ExportSource{
				Image:      img,
				InitialDir: a.cfg.Suite.Save.DefaultDir,
				Meta:       save.Meta{Now: time.Now(), Width: img.Bounds().Dx(), Height: img.Bounds().Dy()},
				Caps:       sc,
			})
			return ""
		},
		OnTestHWAccel:    recorder.TestHardwareAccel,
		MCPCallCount:     func() int64 { return a.mcpCalls.Load() },
		TestCloudProfile: testCloudProfile,
		FetchAIModels: func(ctx context.Context, baseURL, apiKey, proxy string) ([]string, error) {
			cli := ai.NewClient(ai.Config{Provider: ai.ProviderOpenAI, BaseURL: baseURL, APIKey: apiKey, Proxy: proxy, TimeoutSec: 15})
			return cli.FetchModels(ctx)
		},
		StorageSummary: func() (string, string, string, string) {
			st := ComputeStorageStats(a.dataDir(), a.opts.ClipboardPath, a.opts.HistoryPath)
			return FormatByteSize(st.ClipBytes), FormatByteSize(st.PinBytes), FormatByteSize(st.HistoryBytes), FormatByteSize(st.CacheBytes)
		},
		ClearTempCaches: func(keepUpdates bool) error {
			return ClearTempCaches(a.dataDir(), keepUpdates)
		},
		CopyDiagnostics: func() error {
			cfgSnap := a.configSnapshot()
			dataDir := a.dataDir()
			clipPath := a.opts.ClipboardPath
			histPath := a.opts.HistoryPath
			ver := a.opts.Version
			go func() {
				st := ComputeStorageStats(dataDir, clipPath, histPath)
				bundle := BuildRedactedDiagnostics(ver, cfgSnap, st)
				winclip.SetTextAsync(bundle, winclip.WriteOptions{}, nil)
			}()
			return nil
		},
		AppVersion: a.opts.Version,
		CachedUpdate: func() *updater.CheckResult {
			a.updateMu.Lock()
			defer a.updateMu.Unlock()
			if a.lastUpdate == nil {
				return nil
			}
			cp := *a.lastUpdate
			return &cp
		},
		WhatsNew: func() *updater.WhatsNew {
			a.updateMu.Lock()
			defer a.updateMu.Unlock()
			if a.whatsNew == nil {
				return nil
			}
			cp := *a.whatsNew
			return &cp
		},
		CheckUpdate: func(ctx context.Context) (updater.CheckResult, error) {
			cli := updater.NewClient(updater.Options{
				CurrentVersion: a.opts.Version,
				Proxy:          a.configSnapshot().Translate.Baidu.Proxy,
			})
			res, err := cli.CheckLatest(ctx)
			if err == nil {
				a.updateMu.Lock()
				cp := res
				a.lastUpdate = &cp
				a.updateMu.Unlock()
			}
			return res, err
		},
		DownloadUpdate: func(ctx context.Context, res updater.CheckResult, onProgress func(done, total int64)) (string, error) {
			cli := updater.NewClient(updater.Options{
				CurrentVersion: a.opts.Version,
				Proxy:          a.configSnapshot().Translate.Baidu.Proxy,
			})
			return cli.DownloadAndVerify(ctx, res, filepath.Join(a.dataDir(), "updates"), onProgress)
		},
		ApplyUpdate: func(stagedPath string, res updater.CheckResult) error {
			if a.hasActiveWorkForUpdate() {
				return fmt.Errorf("%s", i18n.Tr("当前正在录屏或存在未保存编辑，请先完成后再重启更新"))
			}
			if strings.TrimSpace(res.LatestVersion) == "" {
				a.updateMu.Lock()
				if a.lastUpdate != nil {
					res = *a.lastUpdate
				}
				a.updateMu.Unlock()
			}
			savedNotes := false
			if strings.TrimSpace(res.LatestVersion) != "" {
				if err := updater.SavePendingWhatsNew(a.dataDir(), updater.WhatsNew{
					FromVersion:  a.opts.Version,
					ToVersion:    res.LatestVersion,
					ReleaseNotes: res.ReleaseNotes,
					ReleaseURL:   res.ReleaseURL,
				}); err != nil {
					slog.Warn("save pending release notes", "err", err)
				} else {
					savedNotes = true
				}
			}
			var args []string
			if a.opts.Portable {
				args = append(args, "--portable")
			}
			if err := updater.ApplyAndRelaunch(a.opts.Exe, stagedPath, args); err != nil {
				if savedNotes {
					updater.RemovePendingWhatsNew(a.dataDir())
				}
				return err
			}
			ui.Exit(0)
			return nil
		},
		FloatToolShortcut: a.floatBallToolShortcut,
		RunTool: func(id string) {
			if tools.Covers(id) && a.workspace != nil {
				a.workspace.HideImmediate()
			}
			a.runFloatBallTool(id)
		},
		TriggerHotkeyAction: func(id string) {
			act, ok := actionByID(id)
			if !ok {
				return
			}
			if act.spec().Covers() && a.workspace != nil {
				a.workspace.HideImmediate()
			}
			a.trigger(act)
		},
		OnPrtScTakeover:   hook.SetPrtScTakeover,
		OnExplorerMenu:    func(on bool) error { return hook.SetExplorerContextMenu(on, a.opts.Exe) },
		OnOpenViewer:      a.openViewerMemory,
		OnOpenViewerFiles: func(paths []string) { a.openViewerFiles(paths, viewer.OpenOptions{}) },
		ViewerAssocFormats: func() []ui.ViewerAssocFormat {
			infos := hook.QueryImageAssociations(imgcodec.CommonAssociationExtensions())
			out := make([]ui.ViewerAssocFormat, len(infos))
			for i, in := range infos {
				out[i] = ui.ViewerAssocFormat{Ext: in.Ext, Associated: in.Associated, IsDefault: in.IsDefault, DefaultApp: in.DefaultApp}
			}
			return out
		},
		OnSetViewerAssociations: func(exts []string, on bool) error {
			return hook.SetImageAssociations(a.opts.Exe, exts, on)
		},
		OnOpenDefaultApps: hook.OpenDefaultAppsSettings,
		ViewerAssocStatus: func() (int, int) {
			if !hook.IsImageViewerRegistered() {
				return 0, 0
			}
			exts := hook.AssociatedImageExtensions()
			defaults, _ := hook.QueryDefaultAssociationCount(exts)
			return len(exts), defaults
		},
		OnToast:         func(msg string) { toast.Show(msg, image.Rectangle{}) },
		TrayMin:         a.trayMin,
		OnPinLiveWindow: a.pinLiveTrayWindow,
		OnToggleTrayLivePreview: func(on bool) {
			a.mutateConfig(func(c *config.Config) { c.Suite.TrayMin.LivePreview = on })
			if a.trayMin != nil {
				a.trayMin.SetLivePreviewAndConvert(on)
			}
			if a.workspace != nil {
				a.workspace.SyncTrayLivePreview(on)
			}
			if err := config.Save(a.opts.ConfigPath, a.cfg); err != nil {
				slog.Warn("save tray live preview setting", "err", err)
			}
		},
		LauncherIndexStatus:     a.launcherIndexSummary,
		OnInstallIndexService:   a.installIndexService,
		OnUninstallIndexService: a.uninstallIndexService,
		OnOpenLauncher:            func() { ui.Post(a.toggleLauncher) },
		OnOpenLauncherRegister:    func() { ui.Post(a.openLauncherRegister) },
		SelectionRulePacks:        a.selectionRulePackSummary,
		OnImportSelectionRulePack: a.importSelectionRulePack,
		OnRemoveSelectionRulePack: a.removeSelectionRulePack,
	})
	if err != nil {
		return err
	}
	a.workspace = ws
	return nil
}

// toggleWorkspace opens or hides the unified workspace on tray icon left-click. UI thread.
func (a *App) toggleWorkspace() {
	if a.workspace != nil && a.workspace.Visible() {
		a.workspace.Hide()
		return
	}
	if a.workspace != nil && a.workspace.RecentlyAutoHidden(180*time.Millisecond) {
		return
	}
	a.openMainPanel()
}

// openMainPanel shows the unified workspace on the page it was last on. UI thread.
func (a *App) openMainPanel() {
	page := ui.PageClipboard
	if a.workspace != nil {
		page = a.workspace.ActivePage()
	}
	a.openWorkspacePage(page)
}

// openWorkspacePage opens the unified workspace switched to page p. UI thread.
func (a *App) openWorkspacePage(p ui.Page) {
	if a.launcherResume == launcherResumeWorkspace {
		a.launcherResume = launcherResumeNone
	}
	if err := a.ensureWorkspace(); err != nil {
		slog.Error("open unified workspace", "err", err)
		tr := i18n.Current()
		a.tray.Warn(tr.TrayOpenMain, fmt.Sprintf(tr.OpenWindowFailed, err.Error()))
		return
	}
	a.workspace.OpenPage(p)
}

// openMainPanelFromLauncher opens the unified workspace from Quick Launcher on its last active page
// so that clicking outside while unpinned auto-hides it with state preserved. UI thread.
func (a *App) openMainPanelFromLauncher() {
	page := ui.PageClipboard
	if a.workspace != nil {
		page = a.workspace.ActivePage()
	}
	a.openWorkspacePageFromLauncher(page)
}

// openWorkspacePageFromLauncher opens page p in launcher auto-hide mode. UI thread.
func (a *App) openWorkspacePageFromLauncher(p ui.Page) {
	if a.launcherResume == launcherResumeWorkspace {
		a.launcherResume = launcherResumeNone
	}
	if err := a.ensureWorkspace(); err != nil {
		slog.Error("open unified workspace from launcher", "err", err)
		tr := i18n.Current()
		a.tray.Warn(tr.TrayOpenMain, fmt.Sprintf(tr.OpenWindowFailed, err.Error()))
		return
	}
	a.workspace.OpenPageFromLauncher(p)
}

// openWorkspaceCoords opens the Image Workbench in coordinate mode, measuring img when it is
// non-nil. UI thread.
func (a *App) openWorkspaceCoords(img *image.NRGBA, name string) {
	if a.launcherResume == launcherResumeWorkspace {
		a.launcherResume = launcherResumeNone
	}
	if err := a.ensureWorkspace(); err != nil {
		slog.Error("open unified workspace", "err", err)
		return
	}
	a.workspace.OpenInBBox(img, name)
}

// openWorkspaceCoordsFromLauncher opens the Image Workbench in coordinate mode from Quick Launcher. UI thread.
func (a *App) openWorkspaceCoordsFromLauncher(img *image.NRGBA, name string) {
	if a.launcherResume == launcherResumeWorkspace {
		a.launcherResume = launcherResumeNone
	}
	if err := a.ensureWorkspace(); err != nil {
		slog.Error("open unified workspace from launcher", "err", err)
		return
	}
	a.workspace.OpenBBoxFromLauncher(img, name)
}

// openWorkspaceTranslate opens the built-in Translate Workbench prefilled with text. UI thread.
func (a *App) openWorkspaceTranslate(source, translation string) {
	if err := a.ensureWorkspace(); err != nil {
		slog.Error("open unified workspace", "err", err)
		return
	}
	a.workspace.OpenInTranslate(source, translation)
}

// openSettings switches the unified workspace to the Settings page. UI thread.
func (a *App) openSettings() {
	a.openWorkspacePage(ui.PageSettings)
}

// saveSettings checks, stores and applies settings from the settings
// window. UI thread.
func (a *App) saveSettings(cfg config.Config, autostartOn bool) ([]string, error) {
	tr := i18n.Current()
	if err := checkHotkeys(cfg.Hotkeys); err != nil {
		return nil, err
	}
	if _, err := netx.Client(cfg.Translate.Baidu.Proxy); err != nil {
		return nil, fmt.Errorf(tr.BaiduProxyBad, err.Error())
	}
	if err := config.Save(a.opts.ConfigPath, cfg); err != nil {
		return nil, fmt.Errorf(tr.SaveConfigFailed, err.Error())
	}
	slog.Info("settings saved")

	prevLang := i18n.Active()
	prevOCR := a.cfg.OCR
	a.mutateConfig(func(c *config.Config) { *c = cfg })
	i18n.Set(i18n.Parse(cfg.Language))
	ui.ApplyAppearance(cfg.Appearance)
	a.ocrCfg.Store(cfg.OCR)
	if cfg.OCR.Dir != prevOCR.Dir || ocr.NormalizeEngine(cfg.OCR.Engine) != ocr.NormalizeEngine(prevOCR.Engine) {
		a.ocr.CloseAsync() // non-blocking on UI thread; next request starts a worker with the new choice
	}

	// Re-register hotkeys so inline hotkey conflict indicators stay fresh,
	// without re-surfacing OS occupancy warnings as Save errors.
	_ = a.registerHotkeys()
	problems := a.buildEngines()
	if err := a.tray.SetMenu(a.menu()); err != nil {
		slog.Error("rebuild tray menu", "err", err)
	}
	if err := a.setAutostart(autostartOn); err != nil {
		slog.Warn("set autostart", "on", autostartOn, "err", err)
		problems = append(problems, fmt.Sprintf(i18n.Current().AutostartFailed, err.Error()))
	}
	if p := a.applyClipboard(); p != "" {
		problems = append(problems, p)
	}
	a.triggerAutoClearNow()
	a.applySuiteConfig()
	a.applyLauncherConfig()
	if a.workspace != nil {
		a.workspace.SyncRecording(cfg.Clipboard.Enabled, cfg.History.Enabled)
		a.workspace.SyncTranslate()
		if i18n.Active() != prevLang {
			a.workspace.ReloadLabels()
		}
	}
	return problems, nil
}

// checkHotkeys rejects malformed hotkeys and one hotkey used twice.
func checkHotkeys(h config.Hotkeys) error {
	tr := i18n.Current()
	seen := map[hotkey.Hotkey]Action{}
	for _, act := range allActions {
		s := act.hotkey(h)
		if s == "" {
			continue
		}
		hk, err := hotkey.Parse(s)
		if err != nil {
			return fmt.Errorf(tr.HotkeyFormatErr, act, s)
		}
		if other, dup := seen[hk]; dup {
			return fmt.Errorf(tr.HotkeyDupErr, other, act, hk)
		}
		seen[hk] = act
	}
	return nil
}

const probeHotkeyID = 0x7FFF

// probeHotkey immediately checks whether raw is already occupied by another program
// without altering SnipGlyph's active bindings. UI thread.
func (a *App) probeHotkey(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || a.hk == nil {
		return ""
	}
	tr := i18n.Current()
	hk, err := hotkey.Parse(raw)
	if err != nil {
		return tr.TrayHotkeyRegFailed
	}
	for _, bound := range a.bound {
		if bound == hk {
			return ""
		}
	}
	if err := a.hk.Register(probeHotkeyID, hk); err != nil {
		if hotkey.IsTaken(err) {
			return tr.TrayHotkeyTaken
		}
		return tr.TrayHotkeyRegFailed
	}
	_ = a.hk.Unregister(probeHotkeyID)
	return ""
}

// pauseHotkeys releases the hotkeys while the settings window records a
// new one, and takes them back after. UI thread.
func (a *App) pauseHotkeys(pause bool) {
	a.hotkeysPaused = pause
	if pause {
		a.stopHotkeyRetry()
		slog.Info("hotkeys paused for recording")
		for _, act := range allActions {
			_ = a.hk.Unregister(int(act))
		}
		return
	}
	// Problems were reported when the hotkeys were first bound; a hotkey
	// another program took meanwhile shows up as missing from the menu.
	a.registerHotkeys()
	if a.tray != nil {
		if err := a.tray.SetMenu(a.menu()); err != nil {
			slog.Error("rebuild tray menu", "err", err)
		}
	}
}

// syncExistingAutostart migrates legacy Run entries to Startup folder shortcuts
// and repairs missing StartupApproved records or changed exe/flags while
// respecting a user's Task Manager switch-off.
func (a *App) syncExistingAutostart() {
	enabled, _, err := autostart.Status(runName)
	if err != nil {
		slog.Warn("read autostart during sync", "err", err)
		return
	}
	if !enabled {
		return
	}
	exe := autostart.NormalizeExePath(a.opts.Exe)
	if autostart.NeedsSync(runName, exe, a.opts.AutostartArgs...) {
		if err := autostart.Enable(runName, exe, a.opts.AutostartArgs...); err != nil {
			slog.Warn("sync autostart", "err", err)
		} else {
			slog.Info("autostart synced", "exe", exe, "args", a.opts.AutostartArgs)
		}
	}
}

// setAutostart points the Startup folder shortcut at this executable, or removes it.
func (a *App) setAutostart(on bool) error {
	enabled, cmd, err := autostart.Status(runName)
	if err != nil {
		slog.Warn("read autostart before update; repairing", "err", err)
		if on {
			exe := autostart.NormalizeExePath(a.opts.Exe)
			slog.Info("autostart enabled", "exe", exe, "args", a.opts.AutostartArgs)
			return autostart.Enable(runName, exe, a.opts.AutostartArgs...)
		}
		slog.Info("autostart disabled")
		return autostart.Disable(runName)
	}
	exe := autostart.NormalizeExePath(a.opts.Exe)
	switch {
	case on && (!enabled || autostart.NeedsSync(runName, exe, a.opts.AutostartArgs...)):
		slog.Info("autostart enabled", "exe", exe, "args", a.opts.AutostartArgs)
		return autostart.Enable(runName, exe, a.opts.AutostartArgs...)
	case !on:
		if enabled || cmd != "" {
			slog.Info("autostart disabled")
		}
		return autostart.Disable(runName)
	}
	return nil
}

// testBaidu translates a sample word with credentials from the settings
// window, before they are saved.
func testBaidu(ctx context.Context, b config.Baidu) (string, error) {
	hc, err := netx.Client(b.Proxy)
	if err != nil {
		return "", err
	}
	eng := &translate.Baidu{AppID: b.AppID, Key: string(b.Key), HTTP: hc}
	res, err := eng.Translate(ctx, translate.Request{Text: "hello", From: translate.English, To: translate.ChineseSimplified}, nil)
	return res.Text, err
}

// testGoogle translates a sample word with Google Translate settings from the
// settings window, before they are saved.
func testGoogle(ctx context.Context, g config.GoogleTranslate, proxy string, target translate.Lang) (string, error) {
	hc, err := netx.Client(proxy)
	if err != nil {
		return "", err
	}
	to := translate.Lang(strings.TrimSpace(string(target)))
	if to == "" || to == translate.Auto || to == translate.English {
		to = translate.ChineseSimplified
	}
	eng := &translate.Google{BaseURL: g.BaseURL, HTTP: hc}
	res, err := eng.Translate(ctx, translate.Request{Text: "hello", From: translate.English, To: to}, nil)
	return res.Text, err
}

// testIndexTranslate translates a sample word with Index-Translate settings
// from the settings window, before they are saved.
func testIndexTranslate(ctx context.Context, idx config.IndexTranslate, proxy string, target translate.Lang) (string, error) {
	hc, err := netx.Client(proxy)
	if err != nil {
		return "", err
	}
	to := translate.Lang(strings.TrimSpace(string(target)))
	if to == "" || to == translate.Auto || to == translate.English {
		to = translate.ChineseSimplified
	}
	eng := &translate.IndexTranslate{BaseURL: idx.BaseURL, Model: idx.Model, HTTP: hc}
	res, err := eng.Translate(ctx, translate.Request{Text: "hello", From: translate.English, To: to}, nil)
	return res.Text, err
}

// probeOCRStatus inspects OneOCR and built-in PP-OCRv6 availability plus any
// currently loaded OCR worker without spawning a process.
func (a *App) probeOCRStatus(customDir string) ui.OCRStatusSummary {
	av := ocr.Probe(ocr.LocateOptions{CustomDir: strings.TrimSpace(customDir)})
	sum := ui.OCRStatusSummary{
		OneOCRAvailable:  av.OneOCRAvailable,
		OneOCRSource:     string(av.OneOCRSource),
		OneOCRVersion:    av.OneOCRVersion,
		OneOCRDir:        av.OneOCRDir,
		BuiltinAvailable: av.BuiltinAvailable,
		BuiltinVersion:   av.BuiltinVersion,
	}
	if av.OneOCRError != nil {
		sum.OneOCRErr = formatOCRError(av.OneOCRError)
	}
	if a.ocr != nil {
		sum.RunningBuiltin = a.ocr.Source() == ocr.SourceBuiltin
		sum.RunningVersion = a.ocr.Version()
	}
	return sum
}

// testOCREngine starts a one-shot OCR worker for (engine, customDir) and runs
// the embedded self-test image to verify DLL loading, model init, and output.
func (a *App) testOCREngine(ctx context.Context, engine, customDir string) (bool, string, time.Duration, error) {
	if a.opts.OCRWorker == nil {
		return false, "", 0, fmt.Errorf("%s", formatOCRError(&ocr.Error{Code: ocr.ErrCodeWorkerStart}))
	}
	img, err := ocr.SelfTestImage()
	if err != nil {
		return false, "", 0, err
	}
	eng := ocr.NormalizeEngine(engine)
	dir := strings.TrimSpace(customDir)
	client := ocr.NewClient(func() *exec.Cmd {
		return a.opts.OCRWorker(dir, eng)
	}, 2*time.Second)
	defer client.CloseAsync()

	start := time.Now()
	res, err := client.Recognize(ctx, img)
	elapsed := time.Since(start)
	if err != nil {
		return false, "", elapsed, fmt.Errorf("%s", formatOCRError(err))
	}
	if !strings.Contains(res.Text(), "SnipGlyph") {
		return false, "", elapsed, fmt.Errorf("%s", formatOCRError(&ocr.Error{
			Code:   ocr.ErrCodeSelfTest,
			Detail: fmt.Sprintf("got %q", res.Text()),
		}))
	}
	return client.Source() == ocr.SourceBuiltin, client.Version(), elapsed, nil
}

// openHistoryWindow switches the unified workspace to the History page. UI thread.

// openEntry reopens a saved result in a popup. Edits and new translations
// there update the same entry. UI thread.
func (a *App) openEntry(e history.Entry) {
	s, err := a.newSession("SnipGlyph · "+i18n.Current().TrayHistory, cursorAnchor(), e.Kind)
	if err != nil {
		slog.Error("open popup", "err", err)
		return
	}
	s.rec = &record{kind: e.Kind, id: e.ID}
	s.popup.SetSource(e.Source)
	if e.Translation != "" {
		src := e.Source
		if s.fromOCR {
			src = ocr.Unwrap(src)
		}
		s.popup.SetResultLang(translate.Auto)
		s.popup.SetTranslation(direction(translate.Direction(src, translate.Lang(a.cfg.Translate.TargetLang))), e.Translation)
	}
}
