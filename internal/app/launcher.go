package app

import (
	"context"
	"errors"
	"image"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/tailscale/win"

	"fmt"

	"SnipGlyph/internal/cliphist"
	"SnipGlyph/internal/config"
	"SnipGlyph/internal/filesearch"
	"SnipGlyph/internal/history"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/imgcodec"
	"SnipGlyph/internal/input"
	"SnipGlyph/internal/launcher"
	"SnipGlyph/internal/toast"
	"SnipGlyph/internal/tools"
	"SnipGlyph/internal/ui"
	"SnipGlyph/internal/viewer"
	"SnipGlyph/internal/winclip"
)

func (a *App) initLauncher() {
	fsEng := filesearch.NewEngine(a.opts.Exe, a.cfg.Launcher.FallbackFolders)
	fsEng.SetUseService(a.cfg.Launcher.UseIndexService)
	fsEng.SetSearchOptions(fileSearchOptions(a.cfg.Launcher))
	a.fileSearch = fsEng

	a.launcherEng = launcher.NewEngine(launcher.EngineOptions{
		Files: fsEng,
		FileHooks: launcher.FileActionHooks{
			ViewImage: func(path string) {
				a.openViewerFiles([]string{path}, viewer.OpenOptions{})
			},
			PinImage: func(path string) {
				go a.pinLocalImageFile(path)
			},
		},
		FrecencyDB: filepath.Join(a.dataDir(), "launcher.db"),
		SnipCmds:   a.buildLauncherSnipCmds(),
		Shortcuts:  configShortcutsToLauncher(a.cfg.Launcher.Shortcuts),
		ClipHooks:  a.launcherClipHooks(),
	})

	// Warm apps index and probe NTFS index service / fallback off the startup critical path.
	a.launcherEng.StartAsync()
}

// fileSearchOptions maps the launcher settings to file search preferences.
func fileSearchOptions(c config.LauncherConfig) filesearch.SearchOptions {
	return filesearch.SearchOptions{
		HideHidden: c.HideHidden,
		HideSystem: c.HideSystem,
		Pinyin:     !c.DisablePinyin,
		Exclude:    c.ExcludeFolders,
	}
}

func (a *App) applyLauncherConfig() {
	if a.fileSearch != nil {
		a.fileSearch.SetSearchOptions(fileSearchOptions(a.cfg.Launcher))
		a.fileSearch.SetUseService(a.cfg.Launcher.UseIndexService)
		a.fileSearch.UpdateFallbackFolders(a.cfg.Launcher.FallbackFolders)
	}
	if a.launcherEng != nil {
		a.launcherEng.UpdateSnipCmds(a.buildLauncherSnipCmds())
		a.launcherEng.UpdateShortcuts(configShortcutsToLauncher(a.cfg.Launcher.Shortcuts))
	}
	if !a.cfg.Launcher.Enabled && a.launcherUI != nil && a.launcherUI.Visible() {
		a.launcherUI.Hide()
	}
}

func (a *App) closeLauncher() {
	if a.fileSearchUI != nil {
		a.fileSearchUI.Dispose()
		a.fileSearchUI = nil
	}
	if a.launcherUI != nil {
		a.launcherUI.Dispose()
		a.launcherUI = nil
	}
	if a.launcherEng != nil {
		a.launcherEng.Close()
		a.launcherEng = nil
	}
	if a.fileSearch != nil {
		a.fileSearch.Close()
		a.fileSearch = nil
	}
}

const launcherResumeTTL = 3 * time.Minute

func (a *App) ensureLauncherUI() *ui.Launcher {
	if a.launcherUI != nil {
		return a.launcherUI
	}
	a.launcherUI = ui.NewLauncher(ui.LauncherOptions{
		Engine:           a.launcherEng,
		OnActionResult:   a.handleLauncherResult,
		OnSaveShortcut:   a.saveLauncherShortcut,
		OnDeleteShortcut: a.deleteLauncherShortcut,
		OnOpenMainPanel:  a.openMainPanelFromLauncher,
		OnWillShow: func() {
			fg := win.GetForegroundWindow()
			if fg != 0 &&
				(a.launcherUI == nil || fg != a.launcherUI.HWND()) &&
				(a.fileSearchUI == nil || fg != a.fileSearchUI.HWND()) {
				a.launcherPrev = fg
			}
		},
	})
	return a.launcherUI
}

// toggleLauncher shows or hides the native GPU quick launcher window, resuming a recently
// auto-hidden launcher page (e.g. File Search or Workspace) with its state intact when present. UI thread.
func (a *App) toggleLauncher() {
	if !a.cfg.Launcher.Enabled || a.launcherEng == nil {
		return
	}
	if a.launcherUI != nil && a.launcherUI.Visible() {
		a.launcherUI.Hide()
		return
	}
	if a.resumeLauncherTarget() {
		return
	}
	l := a.ensureLauncherUI()
	l.Toggle()
}

func (a *App) resumeLauncherTarget() bool {
	if a.launcherResume == launcherResumeNone || time.Since(a.launcherResumeAt) > launcherResumeTTL {
		a.launcherResume = launcherResumeNone
		return false
	}
	switch a.launcherResume {
	case launcherResumeFileSearch:
		a.launcherResume = launcherResumeNone
		if a.fileSearchUI != nil && a.fileSearchUI.Suspended() && !a.fileSearchUI.Visible() && !a.fileSearchUI.Pinned() {
			return a.fileSearchUI.Resume()
		}
	case launcherResumeWorkspace:
		a.launcherResume = launcherResumeNone
		if a.workspace != nil && a.workspace.Suspended() && !a.workspace.Visible() && !a.workspace.Pinned() {
			return a.workspace.ResumeFromLauncher()
		}
	}
	return false
}

// openLauncherRegister opens the launcher directly into the inline custom shortcut registration form. UI thread.
func (a *App) openLauncherRegister() {
	if a.launcherEng == nil {
		return
	}
	a.launcherResume = launcherResumeNone
	l := a.ensureLauncherUI()
	l.ShowRegisterShortcut(nil)
}

func (a *App) ensureFileSearchUI() *ui.FileSearchWindow {
	if a.fileSearchUI != nil {
		return a.fileSearchUI
	}
	opts := a.fileSearchUIOptions()
	opts.OnReturnToLauncher = func(returnQuery string, from image.Rectangle) {
		if !a.cfg.Launcher.Enabled || a.launcherEng == nil {
			return
		}
		l := a.ensureLauncherUI()
		l.ShowFrom(returnQuery, from)
	}
	opts.OnAutoHide = func() {
		a.launcherResume = launcherResumeFileSearch
		a.launcherResumeAt = time.Now()
	}
	opts.OnExplicitClose = func() {
		if a.launcherResume == launcherResumeFileSearch {
			a.launcherResume = launcherResumeNone
		}
	}
	a.fileSearchUI = ui.NewFileSearchWindow(opts)
	return a.fileSearchUI
}

// fileSearchUIOptions connects a file search, the window's or the workspace page's, to the app.
func (a *App) fileSearchUIOptions() ui.FileSearchWindowOptions {
	return ui.FileSearchWindowOptions{
		Engine:         a.launcherEng,
		OnActionResult: a.handleLauncherResult,
		OnOpenShortcutReg: func(draft *launcher.ShortcutDraft) {
			l := a.ensureLauncherUI()
			l.ShowRegisterShortcut(draft)
		},
		OnViewImage: func(path string) {
			a.openViewerFiles([]string{path}, viewer.OpenOptions{})
		},
		OnPinImage: func(path string) {
			go a.pinLocalImageFile(path)
		},
		OnInstallService: func() {
			go func() {
				if err := a.installIndexService(); err != nil {
					toast.Show(i18n.Tr("启动安装失败：")+err.Error(), cursorAnchor())
				} else {
					toast.Show(i18n.Tr("请在弹出的系统确认窗口中确认操作…"), cursorAnchor())
				}
			}()
		},
		CanInstallService: func() bool {
			return a.fileSearch != nil && a.fileSearch.ServiceExeReady()
		},
		Columns: func() config.FileSearchColumns { return a.cfg.Launcher.Columns },
		OnColumnsChange: func(c config.FileSearchColumns) {
			a.mutateConfig(func(cfg *config.Config) { cfg.Launcher.Columns = c })
			if a.opts.ConfigPath == "" {
				return
			}
			_ = config.SaveAsync(a.opts.ConfigPath, a.cfg, func(err error) {
				if err != nil {
					slog.Warn("save file search columns failed", "err", err)
				}
			})
		},
	}
}

// openFileSearchWindow opens the dedicated secondary File Search GPU window. UI thread.
func (a *App) openFileSearchWindow(initialQuery string, fromLauncher bool, returnQuery string) {
	if a.launcherEng == nil {
		return
	}
	if a.launcherResume == launcherResumeFileSearch {
		a.launcherResume = launcherResumeNone
	}
	w := a.ensureFileSearchUI()
	if fromLauncher {
		var from image.Rectangle
		if a.launcherUI != nil {
			from = a.launcherUI.BoundsPx()
		}
		w.OpenFromLauncher(initialQuery, returnQuery, from)
	} else {
		w.Open(initialQuery)
	}
}

func launcherReturnQuery(l *ui.Launcher) string {
	if l == nil {
		return ""
	}
	raw := strings.TrimSpace(l.CurrentQuery())
	if raw == "" {
		return ""
	}
	if mode, _ := launcher.DetectMode(raw); mode == launcher.ModeFiles {
		return ""
	}
	return raw
}

// openTranslateWithText opens SnipGlyph's instant Translate popup pre-filled with text and starts translating.
func (a *App) openTranslateWithText(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	anchor := cursorAnchor()
	ui.Post(func() {
		tr := i18n.Current()
		s, err := a.newSession("SnipGlyph · "+InputTranslate.String(), anchor, history.Input)
		if err != nil {
			slog.Error("open launcher translate popup", "err", err)
			toast.Show(fmt.Sprintf(tr.OpenWindowFailed, err.Error()), anchor)
			return
		}
		s.popup.SetSource(text)
		if len(a.engines) == 0 {
			s.popup.SetTranslationError(tr.NoTranslateEngine)
			return
		}
		a.remember(s.rec, text, "", "")
		a.translate(s, text, a.defaultEngine)
	})
}

func configShortcutsToLauncher(src []config.LauncherShortcut) []launcher.CustomShortcut {
	out := make([]launcher.CustomShortcut, 0, len(src))
	for _, s := range src {
		out = append(out, launcher.CustomShortcut{
			ID:       s.ID,
			Name:     s.Name,
			Keywords: append([]string(nil), s.Keywords...),
			Target:   s.Target,
			Args:     s.Args,
			WorkDir:  s.WorkDir,
			IconPath: s.IconPath,
		})
	}
	return out
}

func (a *App) saveLauncherShortcut(sc launcher.CustomShortcut) error {
	if sc.ID == "" {
		sc.ID = fmt.Sprintf("sc_%d", time.Now().UnixNano())
	}
	cfgSc := config.LauncherShortcut{
		ID:       sc.ID,
		Name:     sc.Name,
		Keywords: append([]string(nil), sc.Keywords...),
		Target:   sc.Target,
		Args:     sc.Args,
		WorkDir:  sc.WorkDir,
		IconPath: sc.IconPath,
	}
	a.mutateConfig(func(c *config.Config) {
		for i := range c.Launcher.Shortcuts {
			if c.Launcher.Shortcuts[i].ID == sc.ID {
				c.Launcher.Shortcuts[i] = cfgSc
				return
			}
		}
		c.Launcher.Shortcuts = append(c.Launcher.Shortcuts, cfgSc)
	})
	if err := config.SaveAsync(a.opts.ConfigPath, a.cfg, func(err error) {
		if err != nil {
			slog.Warn("save launcher shortcut failed", "err", err)
		}
	}); err != nil {
		return err
	}
	if a.launcherEng != nil {
		a.launcherEng.UpdateShortcuts(configShortcutsToLauncher(a.cfg.Launcher.Shortcuts))
	}
	toast.Show(i18n.Tr("已保存快捷启动项：")+sc.Name, cursorAnchor())
	return nil
}

func (a *App) deleteLauncherShortcut(id string) error {
	filtered := make([]config.LauncherShortcut, 0, len(a.cfg.Launcher.Shortcuts))
	for _, s := range a.cfg.Launcher.Shortcuts {
		if s.ID != id {
			filtered = append(filtered, s)
		}
	}
	a.mutateConfig(func(c *config.Config) { c.Launcher.Shortcuts = filtered })
	if err := config.SaveAsync(a.opts.ConfigPath, a.cfg, func(err error) {
		if err != nil {
			slog.Warn("save launcher shortcut delete failed", "err", err)
		}
	}); err != nil {
		return err
	}
	if a.launcherEng != nil {
		a.launcherEng.UpdateShortcuts(configShortcutsToLauncher(a.cfg.Launcher.Shortcuts))
	}
	toast.Show(i18n.Tr("已删除快捷启动项"), cursorAnchor())
	return nil
}

func (a *App) handleLauncherResult(res launcher.ActionResult) {
	if res.Err != nil {
		slog.Warn("launcher action failed", "err", res.Err)
		toast.Show(res.Err.Error(), cursorAnchor())
		return
	}
	if res.OpenFileSearch != "" || res.OpenFileSearchEmpty {
		q := res.OpenFileSearch
		retQ := launcherReturnQuery(a.launcherUI)
		a.openFileSearchWindow(q, true, retQ)
		return
	}
	if res.TranslateText != "" {
		a.openTranslateWithText(res.TranslateText)
		return
	}
	if res.PasteText != "" {
		txt := res.PasteText
		prev := a.launcherPrev
		winclip.SetTextAsync(txt, winclip.WriteOptions{}, func(err error) {
			if err != nil {
				slog.Warn("launcher paste copy failed", "err", err)
				return
			}
			a.ownClipboardChange()
			executeVerifiedPaste(
				prev,
				isValidWindow,
				win.SetForegroundWindow,
				win.GetForegroundWindow,
				func(ctx context.Context) error { return input.WaitReleased(ctx, 2*time.Second) },
				func() error { return input.Ctrl('V') },
			)
		})
		return
	}
	if res.CopyFile != "" {
		path := res.CopyFile
		msg := res.Toast
		winclip.SetFilesAsync([]string{path}, func(err error) {
			if err != nil {
				slog.Warn("launcher copy file failed", "err", err)
				return
			}
			a.ownClipboardChange()
			if msg != "" {
				toast.Show(msg, cursorAnchor())
			}
		})
		return
	}
	if res.CopyText != "" {
		txt := res.CopyText
		msg := res.Toast
		winclip.SetTextAsync(txt, winclip.WriteOptions{}, func(err error) {
			if err != nil {
				slog.Warn("launcher copy text failed", "err", err)
				return
			}
			a.ownClipboardChange()
			if msg != "" {
				toast.Show(msg, cursorAnchor())
			}
		})
		return
	}
	if res.Toast != "" {
		toast.Show(res.Toast, cursorAnchor())
	}
}

func (a *App) launcherClipHooks() launcher.ClipboardHooks {
	return launcher.ClipboardHooks{
		Search: func(ctx context.Context, query string, limit int) []launcher.ClipboardEntry {
			if a.clip == nil {
				return nil
			}
			sums, err := a.clip.List(ctx, cliphist.DefaultTab, query, limit)
			if err != nil {
				return nil
			}
			out := make([]launcher.ClipboardEntry, 0, len(sums))
			for _, s := range sums {
				out = append(out, launcher.ClipboardEntry{
					ID:      s.ID,
					Kind:    string(s.Kind),
					Preview: s.Preview,
					Source:  s.Source,
					Pinned:  s.Pinned,
					Width:   s.Width,
					Height:  s.Height,
				})
			}
			return out
		},
		FullText: func(id int64) string {
			if a.clip == nil {
				return ""
			}
			txt, err := a.clip.GetText(context.Background(), id)
			if err != nil {
				slog.Warn("launcher read clipboard text failed", "err", err)
			}
			return txt
		},
		Paste: func(id int64) error {
			if a.clip == nil {
				return nil
			}
			prev := a.launcherPrev
			ui.Post(func() {
				a.putClip(id, false, func() {
					executeVerifiedPaste(
						prev,
						isValidWindow,
						win.SetForegroundWindow,
						win.GetForegroundWindow,
						func(ctx context.Context) error { return input.WaitReleased(ctx, 2*time.Second) },
						func() error { return input.Ctrl('V') },
					)
				})
			})
			return nil
		},
		Copy: func(id int64) error {
			if a.clip == nil {
				return nil
			}
			ui.Post(func() { a.putClip(id, false, nil) })
			return nil
		},
	}
}

func (a *App) buildLauncherSnipCmds() []launcher.SnipGlyphCmd {
	return []launcher.SnipGlyphCmd{
		{
			ID: "file_search", Title: tools.Label(tools.FileSearch), Icon: launcher.IconSearch,
			Aliases: []string{"files", "everything", "wenjian", "wj", "sousuo", "ss", "local", "search"},
			Action: func() launcher.ActionResult {
				return launcher.ActionResult{Hide: true, OpenFileSearchEmpty: true}
			},
		},
		{
			ID: "interactive_capture", Title: InteractiveCapture.String(), Icon: launcher.IconSnip,
			Aliases: []string{"capture", "screenshot", "jietu", "jt", "snip"},
			Run:     func() { a.trigger(InteractiveCapture) },
		},
		{
			ID: "screenshot_ocr", Title: ScreenshotOCR.String(), Icon: launcher.IconOCR,
			Aliases: []string{"ocr", "text", "jietushibie", "sb", "wenzi"},
			Run:     func() { a.trigger(ScreenshotOCR) },
		},
		{
			ID: "silent_ocr", Title: SilentOCR.String(), Icon: launcher.IconOCR,
			Aliases: []string{"silent", "jingmo", "jmocr"},
			Run:     func() { a.trigger(SilentOCR) },
		},
		{
			ID: "screenshot_translate", Title: ScreenshotTranslate.String(), Icon: launcher.IconTranslate,
			Aliases: []string{"translate", "fanyi", "fy", "jietufanyi"},
			Run:     func() { a.trigger(ScreenshotTranslate) },
		},
		{
			ID: "input_translate", Title: InputTranslate.String(), Icon: launcher.IconTranslate,
			Aliases: []string{"shurufanyi", "trans", "tr"},
			Run:     func() { a.trigger(InputTranslate) },
		},
		{
			ID: "pin_clipboard", Title: PinClipboard.String(), Icon: launcher.IconPin,
			Aliases: []string{"pin", "tietu", "tt"},
			Run:     func() { a.trigger(PinClipboard) },
		},
		{
			ID: "clipboard_history", Title: ClipboardHistory.String(), Icon: launcher.IconClipboard,
			Aliases: []string{"clip", "clipboard", "jianqieban", "jqb"},
			Run:     func() { a.openWorkspacePageFromLauncher(ui.PageClipboard) },
		},
		{
			ID: "whiteboard", Title: tools.Label(tools.Whiteboard), Icon: launcher.IconSnip,
			Aliases: []string{"whiteboard", "baiban", "bb", "laser", "jiguang", "jg", "present", "annotate"},
			Run:     func() { ui.Do(a.toggleWhiteboard) },
		},
		{
			ID: "image_viewer", Title: tools.Label(tools.Viewer), Icon: launcher.IconImage,
			Aliases: []string{"viewer", "kantu", "kt", "image"},
			Run:     func() { a.openViewerFiles(nil, viewer.OpenOptions{}) },
		},
		{
			ID: "compress", Title: tools.Label(tools.Compress), Icon: launcher.IconImage,
			Aliases: []string{"compress", "yasuo", "ys", "png", "webp"},
			Run:     func() { a.openWorkspacePageFromLauncher(ui.PageCompress) },
		},
		{
			ID: "stitch", Title: tools.Label(tools.Stitch), Icon: launcher.IconImage,
			Aliases: []string{"stitch", "pinjie", "changjietu", "pj"},
			Run:     func() { a.openWorkspacePageFromLauncher(ui.PageStitch) },
		},
		{
			ID: "formula", Title: i18n.Tr("公式识别"), Icon: launcher.IconCalc,
			Aliases: []string{"formula", "latex", "gongshi", "gs"},
			Run:     func() { a.openWorkspacePageFromLauncher(ui.PageFormula) },
		},
		{
			ID: "bbox", Title: i18n.Tr("坐标标注 (BBox)"), Icon: launcher.IconImage,
			Aliases: []string{"bbox", "biaozhu", "zuobiao"},
			Run:     func() { a.openWorkspaceCoordsFromLauncher(nil, "") },
		},
		{
			ID: "minimize_to_tray", Title: MinimizeToTray.String(), Icon: launcher.IconWindow,
			Aliases: []string{"tray", "shouna", "tuopan", "sn"},
			Run:     func() { a.trigger(MinimizeToTray) },
		},
		{
			ID: "restore_all_tray", Title: RestoreAllTrayWindows.String(), Icon: launcher.IconWindow,
			Aliases: []string{"restore", "huanyuan", "hy"},
			Run:     func() { a.trigger(RestoreAllTrayWindows) },
		},
		{
			ID: "main_panel", Title: i18n.Tr("打开主面板"), Icon: launcher.IconSnip,
			Aliases: []string{"主窗口", "主界面", "main", "panel", "home", "workspace", "snipglyph", "zhumianban", "mianban", "zhuchuangkou", "zck"},
			Run:     func() { a.openMainPanelFromLauncher() },
		},
		{
			ID: "history", Title: i18n.Tr("打开历史记录"), Icon: launcher.IconClock,
			Aliases: []string{"history", "lishi", "ls"},
			Run:     func() { a.openWorkspacePageFromLauncher(ui.PageHistory) },
		},
		{
			ID: "settings", Title: i18n.Tr("打开设置"), Icon: launcher.IconSystem,
			Aliases: []string{"settings", "config", "shezhi", "sz", "pref"},
			Run:     func() { a.openWorkspacePageFromLauncher(ui.PageSettings) },
		},
	}
}

func (a *App) pinLocalImageFile(path string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	nrgba, _, err := imgcodec.DecodeFileNRGBA(ctx, path)
	if err != nil || nrgba == nil || nrgba.Bounds().Empty() {
		return
	}
	ui.Post(func() { a.pinImageSimple(nrgba) })
}

func (a *App) launcherIndexSummary() ui.LauncherIndexSummary {
	if a.fileSearch == nil {
		return ui.LauncherIndexSummary{UsingFallback: true}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	_ = a.fileSearch.ForceProbe()
	st, fb, _ := a.fileSearch.Status(ctx)
	return ui.LauncherIndexSummary{
		ServiceOnline:   !fb,
		ServiceExeReady: a.fileSearch.ServiceExeReady(),
		UsingFallback:   fb,
		Scanning:        st.SyncState == filesearch.SyncBuilding || st.SyncState == filesearch.SyncCatchingUp,
		TotalEntries:    st.TotalEntries,
		BootReadyMs:     st.BootReadyMs,
	}
}

func (a *App) installIndexService() error {
	if a.fileSearch == nil || !a.fileSearch.ServiceExeReady() {
		return errors.New(i18n.Tr("未找到全盘搜索服务组件（snipglyph-idx.exe）"))
	}
	if err := a.fileSearch.InstallService(); err != nil {
		return err
	}
	// Poll briefly in background for service pipe startup so UI updates smoothly after UAC approval.
	go func() {
		for range 20 {
			time.Sleep(500 * time.Millisecond)
			if a.fileSearch != nil && a.fileSearch.ForceProbe() {
				toast.Show(i18n.Tr("全盘搜索服务已就绪"), cursorAnchor())
				return
			}
		}
	}()
	return nil
}

func (a *App) uninstallIndexService() error {
	if a.fileSearch == nil || !a.fileSearch.ServiceUninstallReady() {
		return errors.New(i18n.Tr("未找到全盘搜索服务组件（snipglyph-idx.exe）"))
	}
	return a.fileSearch.UninstallService()
}
