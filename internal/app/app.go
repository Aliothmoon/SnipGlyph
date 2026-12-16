// Package app wires hotkeys, the tray and the OCR / translation pipelines
// together.
package app

import (
	"context"
	"errors"
	"fmt"
	"image"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tailscale/win"

	"SnipGlyph/internal/annotate"
	"SnipGlyph/internal/config"
	"SnipGlyph/internal/filesearch"
	"SnipGlyph/internal/history"
	"SnipGlyph/internal/hotkey"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/input"
	"SnipGlyph/internal/launcher"
	"SnipGlyph/internal/ocr"
	"SnipGlyph/internal/recorder"
	"SnipGlyph/internal/shellexec"
	"SnipGlyph/internal/toast"
	"SnipGlyph/internal/translate"
	"SnipGlyph/internal/ui"
	"SnipGlyph/internal/updater"
	"SnipGlyph/internal/viewer"
	"SnipGlyph/internal/whiteboard"
)

// Action is something the user can trigger by hotkey or tray menu. Its value
// doubles as the hotkey id.
type Action int

const (
	ScreenshotOCR Action = iota + 1
	SilentOCR
	ScreenshotTranslate
	SelectionTranslate
	InputTranslate
	ClipboardHistory
	InteractiveCapture
	CustomCapture
	CaptureAndCopy
	PinClipboard
	RestoreClosedPin
	SwitchPinGroup
	MinimizeToTray
	RestoreAllTrayWindows
	QuickLauncher
)

var allActions = []Action{
	ScreenshotOCR, SilentOCR, ScreenshotTranslate, SelectionTranslate, InputTranslate, ClipboardHistory,
	InteractiveCapture, CustomCapture, CaptureAndCopy, PinClipboard, RestoreClosedPin, SwitchPinGroup,
	MinimizeToTray, RestoreAllTrayWindows, QuickLauncher,
}

func (a Action) String() string {
	tr := i18n.Current()
	switch a {
	case ScreenshotOCR:
		return tr.ActionScreenshotOCR
	case SilentOCR:
		return tr.ActionSilentOCR
	case ScreenshotTranslate:
		return tr.ActionScreenshotTranslate
	case SelectionTranslate:
		return tr.ActionSelectionTranslate
	case InputTranslate:
		return tr.ActionInputTranslate
	case ClipboardHistory:
		return tr.ActionClipboardHistory
	case InteractiveCapture:
		return i18n.Tr("交互截图")
	case CustomCapture:
		return i18n.Tr("自定义 / 延时截图")
	case CaptureAndCopy:
		return i18n.Tr("截图并复制")
	case PinClipboard:
		return i18n.Tr("贴图 (剪贴板)")
	case RestoreClosedPin:
		return i18n.Tr("恢复贴图")
	case SwitchPinGroup:
		return i18n.Tr("切换贴图组")
	case MinimizeToTray:
		return tr.ActionMinimizeToTray
	case RestoreAllTrayWindows:
		return tr.ActionRestoreAllTray
	case QuickLauncher:
		return tr.ActionQuickLauncher
	}
	return fmt.Sprintf("Action(%d)", int(a))
}

func (a Action) logName() string {
	switch a {
	case ScreenshotOCR:
		return "screenshot_ocr"
	case SilentOCR:
		return "silent_ocr"
	case ScreenshotTranslate:
		return "screenshot_translate"
	case SelectionTranslate:
		return "selection_translate"
	case InputTranslate:
		return "input_translate"
	case ClipboardHistory:
		return "clipboard_history"
	case InteractiveCapture:
		return "interactive_capture"
	case CustomCapture:
		return "custom_capture"
	case CaptureAndCopy:
		return "capture_and_copy"
	case PinClipboard:
		return "pin_clipboard"
	case RestoreClosedPin:
		return "restore_closed_pin"
	case SwitchPinGroup:
		return "switch_pin_group"
	case MinimizeToTray:
		return "minimize_to_tray"
	case RestoreAllTrayWindows:
		return "restore_all_tray_windows"
	case QuickLauncher:
		return "quick_launcher"
	}
	return fmt.Sprintf("action_%d", int(a))
}

func (a Action) hotkey(h config.Hotkeys) string {
	switch a {
	case ScreenshotOCR:
		return h.ScreenshotOCR
	case SilentOCR:
		return h.SilentOCR
	case ScreenshotTranslate:
		return h.ScreenshotTranslate
	case SelectionTranslate:
		return h.SelectionTranslate
	case InputTranslate:
		return h.InputTranslate
	case ClipboardHistory:
		return h.ClipboardHistory
	case InteractiveCapture:
		return h.InteractiveCapture
	case CustomCapture:
		return h.CustomCapture
	case CaptureAndCopy:
		return h.CaptureAndCopy
	case PinClipboard:
		return h.PinClipboard
	case RestoreClosedPin:
		return h.RestoreClosedPin
	case SwitchPinGroup:
		return h.SwitchPinGroup
	case MinimizeToTray:
		return h.MinimizeToTray
	case RestoreAllTrayWindows:
		return h.RestoreAllTrayWindows
	case QuickLauncher:
		return h.QuickLauncher
	}
	return ""
}

type Options struct {
	Version               string
	Portable              bool
	StartInBackground     bool
	ConfigPath            string
	ConfigDir             string
	DataDir               string
	LogDir                string
	StartupScriptInline   string
	StartupScriptFile     string
	StartupPinFiles       []string
	StartupViewOpen       bool
	StartupViewFiles      []string
	StartupViewFullscreen bool
	StartupViewSlideshow  bool
	// HistoryPath is the translation history database, ClipboardPath the
	// clipboard history database.
	HistoryPath   string
	ClipboardPath string
	// Exe is this program, for the autostart entry and local OneOCR lookup.
	Exe string
	// AutostartArgs are extra flags preserved in the Windows Run command.
	AutostartArgs []string
	// OCRWorker returns the command for an OCR worker process: one that
	// calls ocr.ServeWorkerWith on its stdin/stdout.
	OCRWorker func(customDir string) *exec.Cmd
}

// ocrIdle is how long an unused OCR worker (~150 MB) stays alive.
const ocrIdle = 10 * time.Minute

type App struct {
	opts            Options
	cfgMu           sync.RWMutex
	mcpMu           sync.Mutex    // MCP screen grabs, OCR and barcode scans run one at a time
	ready           chan struct{} // closed once startup is done; MCP calls wait for it
	cfg             config.Config
	hk              *hotkey.Manager
	tray            *ui.Tray
	bound           map[Action]hotkey.Hotkey
	hotkeyConflicts map[Action]string
	pendingHotkeys  map[Action]hotkey.Hotkey
	hotkeysPaused   bool
	hkRetryMu       sync.Mutex
	hkRetryTimer    *time.Timer
	hkRetryGen      uint64
	hkRetryAttempts int
	ocr             *ocr.Client
	ocrDir          atomic.Value // string; custom OneOCR dir read off UI thread
	busy            atomic.Bool  // a screenshot flow is running

	grabbing atomic.Bool  // a selection is being read
	mcpCalls atomic.Int64 // count of MCP tool calls served over named-pipe IPC

	// Translation engines from the config, rebuilt on reload. UI thread only.
	engines       []translate.Engine
	engineIDs     []string
	defaultEngine int

	hist     *history.Store // nil when the database could not be opened
	histq    chan func()    // writes, run in order by one goroutine
	histDone chan struct{}

	// Single unified Argus-style application workspace. UI thread only.
	workspace *ui.Workspace

	// Native Quick Launcher + Everything-style file search engine.
	fileSearch   *filesearch.Engine
	launcherEng  *launcher.Engine
	launcherUI   *ui.Launcher
	fileSearchUI *ui.FileSearchWindow
	launcherPrev win.HWND

	whiteboard *whiteboard.Overlay
	updateMu   sync.Mutex
	lastUpdate *updater.CheckResult
	whatsNew   *updater.WhatsNew

	autoClearStop context.CancelFunc
	autoClearWake chan struct{}
	autoClearDone chan struct{}

	clipboard
	suiteState
}

func (a *App) currentOCRDir() string {
	if s, ok := a.ocrDir.Load().(string); ok {
		return s
	}
	return ""
}

// Run starts the tray app and blocks until the user exits. It must be called
// from the main goroutine.
func Run(opts Options) error {
	if err := ui.Init(); err != nil {
		return fmt.Errorf("init UI: %w", err)
	}
	defer ui.Shutdown()

	a := &App{opts: opts, ready: make(chan struct{})}
	a.ocrDir.Store("")
	a.ocr = ocr.NewClient(func() *exec.Cmd { return opts.OCRWorker(a.currentOCRDir()) }, ocrIdle)
	defer a.ocr.Close()
	var problems []string
	if err := a.loadConfig(); err != nil {
		if errors.Is(err, config.ErrSecretUnreadable) {
			problems = append(problems, i18n.Current().TraySecretUnreadable)
		} else {
			problems = append(problems, fmt.Sprintf(i18n.Current().TrayConfigError, err.Error()))
		}
	}

	var err error
	if a.hk, err = hotkey.NewManager(); err != nil {
		return fmt.Errorf("start hotkey manager: %w", err)
	}
	defer a.hk.Close()
	defer a.stopHotkeyRetry()

	go shellexec.Init() // baseline for picking up environment changes made while running
	_ = a.registerHotkeys()
	problems = append(problems, a.buildEngines()...)
	if p := a.openHistory(); p != "" {
		problems = append(problems, p)
	}
	defer a.closeHistory()
	if p := a.openClipboard(); p != "" {
		problems = append(problems, p)
	}
	defer a.closeClipboard()
	a.startAutoClear()
	defer a.stopAutoClear()
	a.initSuite()
	if a.cfg.Suite.EcoQoS {
		_ = ApplyEcoQoS(true)
	}
	if a.cfg.Suite.AutoCheckUpdates {
		a.scheduleQuietUpdateCheck()
	}
	defer a.closeSuite()
	a.initLauncher()
	close(a.ready)
	defer a.closeWhiteboard()
	defer a.closeLauncher()
	if a.tray, err = ui.NewTray("SnipGlyph", a.menu()); err != nil {
		return fmt.Errorf("create tray icon: %w", err)
	}
	a.tray.SetPrimaryAction(a.toggleWorkspace)
	if a.trayMin != nil {
		a.tray.SetOnTaskbarCreated(a.trayMin.ReaddAllIcons)
	}
	ui.OnShowExisting(func() {
		page := ui.PageClipboard
		if a.workspace != nil {
			page = a.workspace.ActivePage()
		}
		a.openWorkspacePage(page)
	})
	defer ui.OnShowExisting(nil)
	defer a.tray.Dispose()
	defer func() {
		if a.workspace != nil {
			a.workspace.Dispose()
		}
	}()

	if inst, err := ocr.LocateWith(ocr.LocateOptions{
		ExeDir:    filepath.Dir(opts.Exe),
		CustomDir: a.cfg.OCR.Dir,
	}); err != nil {
		problems = append(problems, fmt.Sprintf(i18n.Current().TrayOCRUnavailable, formatOCRError(err)))
	} else {
		slog.Info("oneocr located", "source", inst.Source, "version", inst.Version, "dir", inst.Dir)
	}
	if len(problems) > 0 {
		a.tray.Warn(i18n.Current().TrayStartupProblemsTitle, strings.Join(problems, "\n"))
	}

	go func() {
		for id := range a.hk.Events() {
			a.trigger(Action(id))
		}
	}()
	// Sync any existing autostart entry so sign-in launches stay silent (--background).
	a.syncExistingAutostart()

	// Consume any release notes saved right before a self-update relaunch.
	if wn, err := updater.ConsumePendingWhatsNew(a.dataDir(), opts.Version); err != nil {
		slog.Warn("consume pending release notes", "err", err)
	} else if wn != nil {
		a.updateMu.Lock()
		a.whatsNew = wn
		a.updateMu.Unlock()
	}

	// Pre-create the unified Workspace once the message loop runs; when launched
	// manually (without --background), show it immediately instead of hiding straight to tray.
	ui.Post(func() {
		if err := a.ensureWorkspace(); err != nil {
			slog.Error("make unified workspace", "err", err)
			return
		}
		a.updateMu.Lock()
		var wnCopy *updater.WhatsNew
		if a.whatsNew != nil {
			cp := *a.whatsNew
			wnCopy = &cp
		}
		a.updateMu.Unlock()

		openNow := shouldOpenWorkspaceOnStartup(opts, a.cfg)
		if !openNow && wnCopy != nil && !opts.StartInBackground {
			openNow = true
		}
		if openNow {
			a.workspace.OpenPage(ui.PageClipboard)
		}
		if wnCopy != nil && !opts.StartInBackground {
			a.workspace.ShowWhatsNew(*wnCopy)
		}
		a.onStartupReady()
	})

	slog.Info("ready", "lang", i18n.Active(), "portable", opts.Portable)
	ui.Run()
	slog.Info("exiting")
	return nil
}

func shouldOpenWorkspaceOnStartup(opts Options, cfg config.Config) bool {
	return !opts.StartInBackground && !cfg.StartMinimized && !opts.StartupViewOpen && len(opts.StartupViewFiles) == 0
}

// loadConfig reads the settings file, writing the defaults on first run.
func (a *App) loadConfig() error {
	_, statErr := os.Stat(a.opts.ConfigPath)
	firstRun := errors.Is(statErr, fs.ErrNotExist)

	cfg, err := config.Load(a.opts.ConfigPath)
	if firstRun && err == nil && i18n.SystemLang() != i18n.ZhCN {
		cfg.Translate.TargetLang = string(translate.English)
	}
	a.mutateConfig(func(c *config.Config) { *c = cfg })
	i18n.Set(i18n.Parse(cfg.Language))
	ui.ApplyAppearance(cfg.Appearance)
	a.ocrDir.Store(cfg.OCR.Dir)

	if errors.Is(err, config.ErrSecretUnreadable) {
		// Saving would replace the stored secret with nothing. Leave the
		// file alone until the user enters the secret again.
		return err
	}
	if err != nil {
		slog.Error("load config", "err", err)
		return err
	}
	if saveErr := config.Save(a.opts.ConfigPath, cfg); saveErr != nil {
		slog.Warn("save config", "err", saveErr)
	}
	return nil
}

// applyLanguageChange updates the unified Workspace in-place after the UI
// language changes. UI thread only.
func (a *App) applyLanguageChange() {
	if a.workspace != nil {
		a.workspace.ReloadLabels()
	}
}

// registerHotkeys (re)binds every action and returns human-readable problems.
func (a *App) registerHotkeys() []string {
	tr := i18n.Current()
	a.stopHotkeyRetry()
	a.bound = map[Action]hotkey.Hotkey{}
	a.hotkeyConflicts = map[Action]string{}
	a.pendingHotkeys = map[Action]hotkey.Hotkey{}
	// Release them all first, so two actions can swap hotkeys.
	for _, act := range allActions {
		_ = a.hk.Unregister(int(act))
	}
	var problems []string
	for _, act := range allActions {
		s := act.hotkey(a.cfg.Hotkeys)
		if s == "" {
			continue
		}
		hk, err := hotkey.Parse(s)
		if err != nil {
			reason := fmt.Sprintf(tr.TrayHotkeyBadFormat, act, s)
			a.hotkeyConflicts[act] = reason
			problems = append(problems, reason)
			slog.Warn("bad hotkey", "action", act.logName(), "hotkey", s, "err", err)
			continue
		}
		if err := a.hk.Register(int(act), hk); err != nil {
			reason := tr.TrayHotkeyRegFailed
			if hotkey.IsTaken(err) {
				reason = tr.TrayHotkeyTaken
				a.pendingHotkeys[act] = hk
			}
			a.hotkeyConflicts[act] = reason
			problems = append(problems, fmt.Sprintf(tr.TrayHotkeyRegErr, act, hk, reason))
			slog.Warn("register hotkey", "action", act.logName(), "hotkey", hk, "err", err)
			continue
		}
		a.bound[act] = hk
		slog.Info("hotkey registered", "action", act.logName(), "hotkey", hk)
	}
	if !a.hotkeysPaused && len(a.pendingHotkeys) > 0 {
		a.hkRetryAttempts = 0
		a.scheduleHotkeyRetry()
	}
	return problems
}

func (a *App) hotkeyWarnings() []string {
	out := make([]string, len(allActions))
	for i, act := range allActions {
		if a.hotkeyConflicts != nil {
			out[i] = a.hotkeyConflicts[act]
		}
	}
	return out
}

func (a *App) menu() []ui.MenuItem {
	tr := i18n.Current()
	item := func(act Action) ui.MenuItem {
		it := ui.MenuItem{Text: act.String(), OnClick: func() { a.trigger(act) }}
		if hk, ok := a.bound[act]; ok {
			it.Shortcut = hk.String()
		}
		return it
	}
	items := []ui.MenuItem{
		{Text: tr.TrayOpenMain, Primary: true, OnClick: func() { a.openWorkspacePage(ui.PageClipboard) }},
		item(QuickLauncher),
		{Text: i18n.Tr("本地文件搜索"), OnClick: func() { ui.Do(func() { a.openFileSearchWindow("", false, "") }) }},
		{},
		item(InteractiveCapture),
		item(PinClipboard),
		item(ScreenshotOCR),
		item(SilentOCR),
		item(ScreenshotTranslate),
		item(MinimizeToTray),
		{Text: i18n.Tr("打开看图器"), OnClick: func() { a.openViewerFiles(nil, viewer.OpenOptions{}) }},
		{Text: i18n.Tr("演示白板"), OnClick: func() { ui.Do(a.toggleWhiteboard) }},
	}
	if a.trayMin != nil {
		if wins := a.trayMin.List(); len(wins) > 0 {
			sub := make([]ui.MenuItem, 0, len(wins)+3)
			for _, w := range wins {
				id := w.ID
				label := w.Title
				if rs := []rune(label); len(rs) > 36 {
					label = string(rs[:35]) + "…"
				}
				if w.ProcessName != "" {
					label = fmt.Sprintf("%s (%s)", label, w.ProcessName)
				}
				sub = append(sub, ui.MenuItem{
					Text: label,
					OnClick: func() {
						ui.Do(func() { a.trayMin.Restore(id) })
					},
				})
			}
			sub = append(sub,
				ui.MenuItem{},
				ui.MenuItem{
					Text: i18n.Tr("在工作区预览"),
					OnClick: func() {
						ui.Do(func() { a.openTrayWindowPage(0) })
					},
				},
				ui.MenuItem{
					Text: i18n.Tr("还原全部窗口"),
					OnClick: func() {
						ui.Do(a.runRestoreAllTrayWindows)
					},
				},
			)
			items = append(items, ui.MenuItem{
				Text:    i18n.Trf("已收纳窗口 (%d)", len(wins)),
				Submenu: sub,
			})
		}
	}
	for _, ca := range a.cfg.Suite.CustomActions {
		if ca.ShowInTray && ca.Script != "" {
			code := ca.Script
			name := ca.Name
			items = append(items, ui.MenuItem{Text: i18n.Tr("脚本: ") + name, Shortcut: ca.Hotkey, OnClick: func() {
				if a.scriptEng != nil {
					_, _ = a.scriptEng.ExecInline(code)
				}
			}})
		}
	}
	items = append(items,
		ui.MenuItem{},
		ui.MenuItem{Text: tr.TraySettings, OnClick: a.openSettings},
		ui.MenuItem{Text: tr.TrayExit, OnClick: func() { ui.Exit(0) }},
	)
	return items
}

// reload re-reads the settings file, rebinds hotkeys and rebuilds the
// translation engines. UI thread.

// trigger starts an action without waiting for it. Safe to call from any
// goroutine, including the UI thread.
func altDigitHotkey(hk string) (int, bool) {
	s := strings.ToLower(strings.TrimSpace(hk))
	if len(s) == 5 && strings.HasPrefix(s, "alt+") && s[4] >= '1' && s[4] <= '9' {
		return int(s[4] - '1'), true
	}
	return 0, false
}

func (a *App) trigger(act Action) {
	if act != QuickLauncher && a.launcherUI != nil && a.launcherUI.Visible() {
		if idx, ok := altDigitHotkey(act.hotkey(a.cfg.Hotkeys)); ok {
			ui.Post(func() {
				if a.launcherUI != nil && a.launcherUI.Visible() {
					a.launcherUI.ExecuteQuickIndex(idx)
				}
			})
			return
		}
	}
	slog.Info("action triggered", "action", act.logName())
	switch act {
	case ScreenshotOCR, ScreenshotTranslate:
		go a.screenshotOCR(act, false)
	case SilentOCR:
		go a.screenshotOCR(act, true)
	case SelectionTranslate:
		// Right away, while the hotkey's modifiers are still down.
		input.MaskHotkey()
		go a.selectionTranslate()
	case InputTranslate:
		go a.inputTranslate()
	case ClipboardHistory:
		// Right away, while Alt is still down: releasing it alone would put
		// the panel into menu mode and swallow the first key typed.
		input.MaskHotkey()
		ui.Do(a.toggleClipPanel)
	case InteractiveCapture:
		go a.runInteractiveCapture(a.defaultCaptureOptions())
	case CustomCapture:
		ui.Do(a.runCustomCapture)
	case CaptureAndCopy:
		go a.runCaptureAndCopy()
	case PinClipboard:
		ui.Do(a.runPinClipboard)
	case RestoreClosedPin:
		ui.Do(a.runRestoreClosedPin)
	case SwitchPinGroup:
		ui.Do(a.runSwitchPinGroup)
	case MinimizeToTray:
		ui.Do(a.runMinimizeToTray)
	case RestoreAllTrayWindows:
		ui.Do(a.runRestoreAllTrayWindows)
	case QuickLauncher:
		input.MaskHotkey()
		ui.Post(a.toggleLauncher)
	default:
		a.tray.Info(act.String(), i18n.Current().TrayFeatureWIP)
	}
}

func formatOCRError(err error) string {
	var oe *ocr.Error
	if !errors.As(err, &oe) {
		return err.Error()
	}
	tr := i18n.Current()
	switch oe.Code {
	case ocr.ErrCodeNotInstalled:
		return tr.OCRNotInstalled
	case ocr.ErrCodeCustomDirMissing:
		return fmt.Sprintf(tr.OCRCustomDirMissing, oe.Arg, oe.Detail)
	case ocr.ErrCodeStageFailed:
		return fmt.Sprintf(tr.OCRStageFailed, oe.Detail)
	case ocr.ErrCodeLoadDLL:
		return fmt.Sprintf(tr.OCRLoadDLL, oe.Arg, oe.Detail)
	case ocr.ErrCodeBadArch:
		return fmt.Sprintf(tr.OCRBadArch, oe.Arg, oe.Detail)
	case ocr.ErrCodeMissingProc:
		return fmt.Sprintf(tr.OCRMissingProc, oe.Arg, oe.Detail)
	case ocr.ErrCodeModelPathEncoding:
		return fmt.Sprintf(tr.OCRModelPathEncoding, oe.Arg)
	case ocr.ErrCodeModelOpen:
		return fmt.Sprintf(tr.OCRModelOpen, oe.Arg)
	case ocr.ErrCodeModelKey:
		return tr.OCRModelKey
	case ocr.ErrCodePipelineInit:
		return fmt.Sprintf(tr.OCRPipelineInit, oe.Arg, oe.Detail)
	case ocr.ErrCodeSelfTest:
		return fmt.Sprintf(tr.OCRSelfTest, oe.Detail)
	case ocr.ErrCodeWorkerStart:
		return fmt.Sprintf(tr.OCRWorkerStart, oe.Detail)
	case ocr.ErrCodeWorkerTimeout:
		return tr.OCRWorkerTimeout
	case ocr.ErrCodeWorkerIO:
		return fmt.Sprintf(tr.OCRWorkerIO, oe.Detail)
	}
	return oe.Error()
}

// cursorAnchor is a one-pixel rectangle at the mouse pointer, for placing
// popups and toasts on the screen the user is looking at.
func cursorAnchor() image.Rectangle {
	var pt win.POINT
	win.GetCursorPos(&pt)
	return image.Rect(int(pt.X), int(pt.Y), int(pt.X)+1, int(pt.Y)+1)
}

// toggleWhiteboard toggles the fullscreen transparent presentation whiteboard overlay. UI thread.
func (a *App) toggleWhiteboard() {
	if a.whiteboard != nil && a.whiteboard.Open() {
		a.whiteboard.Close()
		a.whiteboard = nil
		return
	}
	ov, err := whiteboard.Start(whiteboard.Callbacks{
		OnClose: func() {
			a.whiteboard = nil
		},
	})
	if err != nil {
		toast.Show(i18n.Tr("无法打开演示白板: ")+err.Error(), image.Rectangle{})
		return
	}
	a.whiteboard = ov
}

func (a *App) closeWhiteboard() {
	if a.whiteboard != nil {
		a.whiteboard.Close()
		a.whiteboard = nil
	}
}

// scheduleQuietUpdateCheck runs a single quiet GitHub Releases check shortly after launch
// when enabled by the user. Results are cached for the Settings page with zero popup banners.
// configSnapshot returns a deep copy of the settings for goroutines off the UI thread.
func (a *App) configSnapshot() config.Config {
	a.cfgMu.RLock()
	defer a.cfgMu.RUnlock()
	return a.cfg.Clone()
}

// mutateConfig changes the settings under the write lock, so configSnapshot readers on other
// goroutines never see a half-written value. Every write to a.cfg goes through here (UI
// thread); reads on the UI thread need no lock.
func (a *App) mutateConfig(f func(c *config.Config)) {
	a.cfgMu.Lock()
	defer a.cfgMu.Unlock()
	f(&a.cfg)
}

func (a *App) scheduleQuietUpdateCheck() {
	go func() {
		time.Sleep(12 * time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cli := updater.NewClient(updater.Options{
			CurrentVersion: a.opts.Version,
			Proxy:          a.configSnapshot().Translate.Baidu.Proxy,
		})
		res, err := cli.CheckLatest(ctx)
		if err != nil {
			slog.Debug("quiet update check skipped", "err", err)
			return
		}
		a.updateMu.Lock()
		cp := res
		a.lastUpdate = &cp
		a.updateMu.Unlock()
	}()
}

// hasActiveWorkForUpdate guards against restarting while a screen recording or capture is active.
func (a *App) hasActiveWorkForUpdate() bool {
	if a.busy.Load() {
		return true
	}
	a.recMu.Lock()
	recording := a.activeRec != nil || a.recSetup != nil
	a.recMu.Unlock()
	if recording || recorder.ActivePlaybackCount() > 0 || annotate.ActiveEditorCount() > 0 {
		return true
	}
	return a.whiteboard != nil && a.whiteboard.Open()
}
