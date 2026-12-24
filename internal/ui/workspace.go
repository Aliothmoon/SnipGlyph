//go:build windows

package ui

import (
	"context"
	"fmt"
	"image"
	"strings"
	"sync"
	"time"

	"SnipGlyph/internal/cliphist"
	"SnipGlyph/internal/config"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/history"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/stitch"
	"SnipGlyph/internal/translate"
	"SnipGlyph/internal/traymin"
	"SnipGlyph/internal/updater"
)

// Page identifies one top-level page inside the unified Argus-style Workspace.
type Page int

const (
	PageClipboard Page = iota // pages in sidebar order: nav index == Page
	PageFileSearch
	PageTranslate
	PageHistory
	PageToolbox
	PageStitch
	PageCompress
	PageFormula
	PageTrayWindows
	PageSettings
)

const (
	workspaceDefaultW = 940
	workspaceDefaultH = 640
	workspaceTitleH   = float32(48)
	workspaceStatusH  = float32(28)
	navWidthExpanded  = float32(162)
	navWidthCollapsed = float32(56)
)

// WorkspaceOptions wires all SnipGlyph capabilities into the unified window.
// SelectionRulePackView summarizes one offline imported mioclip.rules/v1 pack for Settings.
type SelectionRulePackView struct {
	FileName  string
	Name      string
	Version   string
	RuleCount int
	Enabled   bool
	Err       string
}

type WorkspaceOptions struct {
	// Clipboard
	ClipStore     *cliphist.Store
	ClipRecording bool
	PasteClip     func(id int64, plain bool)
	CopyClip      func(id int64)

	// History
	HistRecording  bool
	SearchHistory  func(ctx context.Context, query string, limit int) ([]history.Entry, int, error)
	DeleteHistory  func(ctx context.Context, id int64) error
	RestoreHistory func(ctx context.Context, e history.Entry) error // undoes DeleteHistory
	ClearHistory   func(ctx context.Context) error
	// CountHistoryOlderThan reports how many entries an auto-clear prune at cutoff would delete.
	CountHistoryOlderThan func(ctx context.Context, cutoff time.Time) (int, error)
	OpenEntryPopup        func(e history.Entry)

	// Translate workbench
	Engines                    func() (names []string, defaultIdx int)
	TranslateText              func(ctx context.Context, text string, engine int) (direction, translated string, err error)
	TranslateTextStream        func(ctx context.Context, text string, engine int, target translate.Lang, partial func(string)) (direction, translated string, err error)
	TriggerScreenshotOCR       func()
	TriggerScreenshotTranslate func()
	TriggerScreenshotFormula   func()
	RecognizeFormulaImage      func(ctx context.Context, img *image.NRGBA) ([]string, error)
	RecognizeImageText         func(ctx context.Context, img *image.NRGBA) (string, error)
	OnPinFormula               func(latex string)
	TriggerScreenshotBBox      func()

	// Settings
	CurrentConfig   func() config.Config
	AutostartStatus func() bool
	SaveSettings    func(cfg config.Config, autostart bool) ([]string, error)
	HotkeyWarnings  func() map[string]string // why each action's hotkey failed to register, by action id
	ProbeHotkey     func(raw string) string
	ListenKeys      func(on bool)
	TestBaidu       func(ctx context.Context, b config.Baidu) (string, error)
	TestGoogle      func(ctx context.Context, g config.GoogleTranslate, proxy string, target translate.Lang) (string, error)
	TestIndex       func(ctx context.Context, idx config.IndexTranslate, proxy string, target translate.Lang) (string, error)
	// OCREngine reports the engine the OCR worker loaded, version "" when
	// none has loaded since the last settings change.
	OCREngine func() (builtin bool, version string)
	// ProbeOCR checks OneOCR and built-in OCR availability (fast, no worker spawn).
	ProbeOCR func(customDir string) OCRStatusSummary
	// TestOCR runs a real end-to-end self-test on the chosen engine and custom OneOCR dir.
	TestOCR func(ctx context.Context, engine, customDir string) (builtin bool, version string, elapsed time.Duration, err error)

	// Stitching & Extended Settings hooks
	StitchRecoveryDir       string
	OnStitchEdit            func(img *image.NRGBA)
	OnStitchPin             func(img *image.NRGBA)
	OnPinGIF                func(gifBytes []byte, title string)
	OnStitchSave            func(img *image.NRGBA, caps stitch.ExportCapabilities) string
	OnOpenBBox              func(img *image.NRGBA, name string)
	OnTestHWAccel           func() error
	MCPCallCount            func() int64
	TestCloudProfile        func(ctx context.Context, p config.CloudProfile, proxy string) error
	FetchAIModels           func(ctx context.Context, baseURL, apiKey, proxy string) ([]string, error)
	TriggerHotkeyAction     func(actionID string)
	FloatToolShortcut       func(toolID string) string // the hotkey bound to a floating ball tool, "" for none
	RunTool                 func(toolID string)        // runs a floating ball tool, from the toolbox
	StorageSummary          func() (clip, pin, hist, cache string)
	ClearTempCaches         func(keepUpdates bool) error
	CopyDiagnostics         func() error
	AppVersion              string
	CachedUpdate            func() *updater.CheckResult
	WhatsNew                func() *updater.WhatsNew
	CheckUpdate             func(ctx context.Context) (updater.CheckResult, error)
	DownloadUpdate          func(ctx context.Context, res updater.CheckResult, onProgress func(done, total int64)) (string, error)
	ApplyUpdate             func(stagedPath string, res updater.CheckResult) error
	OnPrtScTakeover         func(enable bool) error
	OnExplorerMenu          func(enable bool) error
	OnOpenViewer            func(initial *image.NRGBA, title string, gallery []ImageViewerEntry, initialIdx int)
	OnOpenViewerFiles       func(paths []string)
	ViewerAssocFormats      func() []ViewerAssocFormat // how Windows opens each image format; slow, so off the UI thread
	OnSetViewerAssociations func(exts []string, on bool) error
	OnOpenDefaultApps       func() error
	ViewerAssocStatus       func() (associated, defaults int)
	OnToast                 func(msg string)

	// Tray-minimized background windows (Traymond-style)
	TrayMin                 *traymin.Manager
	OnPinLiveWindow         func(hwnd uintptr, title string)
	OnToggleTrayLivePreview func(on bool)

	// Quick Launcher & Everything-class File Search
	LauncherIndexStatus     func() LauncherIndexSummary
	OnInstallIndexService   func() error
	OnUninstallIndexService func() error
	OnOpenLauncher          func()
	OnOpenLauncherRegister  func()
	// FileSearch wires the file search page (its OnReturnToLauncher is not used).
	FileSearch FileSearchWindowOptions
	// OnLauncherAutoHide runs when an unpinned Workspace opened from Quick Launcher auto-hides
	// on external blur while preserving its active page and state.
	OnLauncherAutoHide func()
	// OnExplicitHide runs when the user explicitly closes or hides Workspace.
	OnExplicitHide func()

	// Selection toolbar offline rule pack management (mioclip.rules/v1 compatible).
	SelectionRulePacks        func() (builtinCount int, packs []SelectionRulePackView)
	OnImportSelectionRulePack func(path string) (string, error)
	OnRemoveSelectionRulePack func(fileName string) error
}

// OCRStatusSummary reports live OCR engine availability for Settings.
type OCRStatusSummary struct {
	OneOCRAvailable  bool
	OneOCRSource     string // "snipping_tool", "local", "custom", or ""
	OneOCRVersion    string
	OneOCRDir        string
	OneOCRErr        string
	BuiltinAvailable bool
	BuiltinVersion   string
	RunningBuiltin   bool
	RunningVersion   string
}

// LauncherIndexSummary reports live NTFS index service or portable fallback health for Settings.
type LauncherIndexSummary struct {
	ServiceOnline   bool
	ServiceExeReady bool
	UsingFallback   bool
	Scanning        bool
	TotalEntries    uint64
	BootReadyMs     uint32
}

// Workspace is SnipGlyph's unified Argus-style Windows 11 Mica application
// window combining Clipboard, History, Translate Workbench, and Settings in
// one seamless shell with a 48px centered-search titlebar, collapsible left
// navigation rail, 250ms page slide transitions, and bottom status bar.
type Workspace struct {
	opts     WorkspaceOptions
	win      *host.Window
	unsub    func()
	unsubGPU func()
	disposed bool

	// Unified shell chrome
	navToggleBt widget.Button
	pinBt       widget.Button
	minBt       widget.Button
	maxBt       widget.Button
	closeBt     widget.Button
	brandBmp    *com.ID2D1Bitmap1 // the app icon beside the title, see brandBitmap
	brandEpoch  uint64
	search      *text.Editor
	nav         *widget.NavRail
	confirm     *widget.ConfirmDialog
	notesDlg    *releaseNotesDialog
	tooltip     widget.Tooltip

	// Pages
	clipP     *clipPage
	histP     *historyPage
	transP    *translatePage
	stitchP   *stitchPage
	formulaP  *formulaPage
	compressP *compressPage
	toolboxP  *toolboxPage
	trayP     *trayPage
	fsP       *fileSearchPage
	setP      *settingsPage
	assocWin  *viewerAssocWindow // the image viewer's file association manager, while open

	// Shell motion & mode state
	navWidthAnim   motion.FloatTween
	pageSlide      motion.FloatTween
	navCollapsed   bool
	pinned         bool
	quickMode      bool // true when summoned by Alt+V quick paste
	launcherMode   bool // true when opened from Quick Launcher (unpinned auto-hides on blur keeping state)
	suspended      bool // true when auto-hidden on blur with active page state & bounds preserved
	shownAt        time.Time
	captureActive  bool // true while a SnipGlyph screen capture overlay is active
	holdOpen       bool // test helper to prevent blur auto-hide
	lastBlurHideAt time.Time
	page           Page

	// Layout rects (DIP)
	titleR gfx.Rect
	navR   gfx.Rect
	// The size the window was last laid out at, and how many times it was.
	laidW, laidH float32
	layouts      int
	pageR        gfx.Rect
	statusR      gfx.Rect

	recChipR   gfx.Rect // recording chip in the status bar; empty on pages without one
	recChipHot bool

	undo     undoBar  // offers to undo the last delete
	clipTips clipTips // text cut short in the last frame
}

// NewWorkspace creates the unified hidden SnipGlyph GPU workspace. UI thread only.
func NewWorkspace(opts WorkspaceOptions) (*Workspace, error) {
	tr := i18n.Current()
	th := theme.Current()

	ws := &Workspace{
		opts:         opts,
		navWidthAnim: motion.NewFloatTween(navWidthExpanded),
		pageSlide:    motion.NewFloatTween(0),
		confirm:      widget.NewConfirmDialog(),
		notesDlg:     newReleaseNotesDialog(),
		page:         PageClipboard,
	}

	ws.navToggleBt = widget.Button{
		Kind:    widget.ButtonIcon,
		Icon:    icons.Menu,
		Tooltip: tr.WorkspaceToggleNavTip,
		OnClick: ws.toggleNavCollapse,
	}
	ws.pinBt = widget.Button{
		Kind:    widget.ButtonIcon,
		Icon:    icons.Pin,
		Tooltip: tr.PopupPinTip,
		OnClick: func() {
			ws.SetPinned(!ws.pinned)
		},
	}
	ws.minBt = widget.Button{Kind: widget.ButtonIcon, Icon: icons.Minimize, OnClick: func() {
		ws.quickMode = false
		if ws.trayP != nil {
			ws.trayP.hideLivePreview()
		}
		if !ws.pinned {
			ws.win.SetTopMost(false)
		}
		ws.win.Minimize()
	}}
	ws.maxBt = widget.Button{Kind: widget.ButtonIcon, Icon: icons.Maximize, OnClick: func() { ws.win.ToggleMaximize() }}
	ws.closeBt = widget.Button{Kind: widget.ButtonIcon, Icon: icons.Close, Danger: true, OnClick: ws.Hide}

	ws.search = text.New(text.Config{
		Placeholder:  tr.ClipSearchCue,
		LeadingIcon:  icons.Search,
		ClearButton:  true,
		ShortcutHint: "Ctrl+F",
		OnChange: func(s string) {
			switch ws.page {
			case PageClipboard:
				ws.clipP.onSearchChanged(s)
			case PageHistory:
				ws.histP.onSearchChanged(s)
			case PageTrayWindows:
				ws.trayP.onSearchChanged(s)
			}
		},
		OnMenuClose: func() { ws.menuClosed() },
	})

	ws.nav = widget.NewNavRail(workspaceNavItems(tr))
	ws.nav.OnSelect = func(i int) { ws.SelectPage(Page(i)) }

	w, err := host.NewWindow(host.WindowConfig{
		Title:        "SnipGlyph",
		WidthDIP:     workspaceDefaultW,
		HeightDIP:    workspaceDefaultH,
		MinWidthDIP:  660,
		MinHeightDIP: 520, // room for every page in the navigation rail
		Resizable:    true,
		Maximizable:  true,
		Frameless:    true,
		Backdrop:     th.HostBackdrop,
		Dark:         th.Dark,
		Round:        host.RoundDefault,
		OpaqueBg:     th.Palette.WindowBg,
		OnHitTest:    ws.hitTest,
		OnRender:     ws.render,
		OnEvent:      ws.handleEvent,
		OnDropFiles: func(paths []string) {
			if len(paths) == 0 {
				return
			}
			if ws.page == PageCompress && ws.compressP != nil {
				ws.compressP.AddPaths(paths)
				return
			}
			if ws.page == PageStitch && ws.stitchP != nil && ws.stitchP.view != nil {
				ws.stitchP.view.DropFiles(paths) // coordinate mode measures the first file alone
				return
			}
			if ws.stitchP != nil && ws.stitchP.view != nil {
				if ws.stitchP.view.AddFiles(paths) > 0 {
					ws.SelectPage(PageStitch)
				}
			}
		},
		OnCloseRequest: func() bool {
			ws.Hide()
			return false
		},
	})
	if err != nil {
		return nil, err
	}
	ws.win = w
	ws.tooltip.OnWake = ws.invalidate

	ws.clipP = newClipPage(ws)
	ws.histP = newHistoryPage(ws)
	ws.transP = newTranslatePage(ws)
	ws.stitchP = newStitchPage(ws)
	ws.formulaP = newFormulaPage(ws)
	ws.compressP = newCompressPage(ws)
	ws.toolboxP = newToolboxPage(ws)
	ws.trayP = newTrayPage(ws)
	ws.fsP = newFileSearchPage(ws)
	ws.setP = newSettingsPage(ws)
	if ws.opts.OnOpenBBox == nil {
		ws.opts.OnOpenBBox = ws.OpenInBBox
	}

	ws.unsubGPU = host.OnGPUSuspend(ws.releaseGPUResources)
	ws.unsub = theme.Subscribe(func(t *theme.Theme) {
		Post(func() {
			if !ws.disposed && ws.win != nil {
				ws.win.SetTheme(t.Dark, t.HostBackdrop, t.Palette.WindowBg)
			}
		})
	})

	work, dpi := host.WorkAreaForPoint(host.CursorPos())
	b := centerIn(work, workspaceDefaultW*dpi/96, workspaceDefaultH*dpi/96)
	ws.win.SetBoundsPx(b.X, b.Y, b.Width, b.Height)
	return ws, nil
}

func (ws *Workspace) Visible() bool {
	return !ws.disposed && ws.win != nil && ws.win.Visible()
}

func (ws *Workspace) ActuallyVisible() bool {
	return !ws.disposed && ws.win != nil && ws.win.ActuallyVisible() && !ws.win.Minimized()
}

func (ws *Workspace) Minimized() bool {
	return !ws.disposed && ws.win != nil && ws.win.Minimized()
}

func (ws *Workspace) HWND() uintptr {
	if ws.disposed || ws.win == nil {
		return 0
	}
	return ws.win.HWND()
}

func (ws *Workspace) ActivePage() Page { return ws.page }

// RecentlyAutoHidden reports whether Workspace auto-hid from blur within d
// (used so tray left-click toggles cleanly instead of bouncing back open).
func (ws *Workspace) RecentlyAutoHidden(d time.Duration) bool {
	return !ws.lastBlurHideAt.IsZero() && time.Since(ws.lastBlurHideAt) < d
}

// Invalidate requests a repaint of the workspace if currently visible.
// Invalidate redraws the window after something outside it changed what it shows (a hotkey
// taken back from another program, say).
func (ws *Workspace) Invalidate() {
	if ws.setP != nil {
		ws.setP.staleHotkeyWarnings()
	}
	ws.invalidate()
}

//go:noinline
func (ws *Workspace) invalidate() {
	if !ws.disposed && ws.win != nil {
		ws.win.Invalidate()
	}
}

// configuredTarget is the default target language from the settings.
func (ws *Workspace) configuredTarget() translate.Lang {
	if ws == nil || ws.opts.CurrentConfig == nil {
		return ""
	}
	return translate.Lang(strings.TrimSpace(ws.opts.CurrentConfig().Translate.TargetLang))
}

// autoTarget is the language a translation of src without an explicit target
// goes into, mirroring how the app picks it (see translate.Direction).
func (ws *Workspace) autoTarget(src string) translate.Lang {
	_, to := translate.Direction(src, ws.configuredTarget())
	return to
}

func workspaceNavItems(tr *i18n.Catalog) []widget.NavItem {
	return []widget.NavItem{
		{Icon: icons.Clipboard, Label: tr.NavClipboard},
		{Icon: icons.Search, Label: i18n.Tr("文件搜索")},
		{Icon: icons.Translate, Label: tr.NavTranslate},
		{Icon: icons.History, Label: tr.NavHistory},
		{Icon: icons.Apps, Label: i18n.Tr("工具箱"), Section: i18n.Tr("工具")},
		{Icon: icons.Image, Label: tr.NavWorkbench},
		{Icon: icons.Compress, Label: tr.NavCompress},
		{Icon: icons.Formula, Label: tr.NavFormula},
		{Icon: icons.WindowPin, Label: tr.NavTrayWindows},
		{Icon: icons.Settings, Label: tr.NavSettings, Bottom: true},
	}
}

// buttonTip shows bt's tooltip while the pointer rests on it (including disabled buttons,
// so icon-only buttons still name themselves). Call straight after bt.HandleEvent.
func (ws *Workspace) buttonTip(bt *widget.Button, ev host.Event, now time.Time) {
	if ev.Kind == host.EventMouseMove && bt.Tooltip != "" && !bt.Bounds.Empty() && bt.Bounds.Contains(ev.X, ev.Y) {
		ws.tooltip.SetTargetWithShortcut(bt.Tooltip, bt.Shortcut, bt.Bounds, now)
	}
}

// editorTip shows the tooltip of ed's clear or show-password button while the pointer rests
// on it. Call it straight after ed.HandleEvent, like buttonTip.
func (ws *Workspace) editorTip(ed *text.Editor, ev host.Event, now time.Time) {
	if ev.Kind != host.EventMouseMove {
		return
	}
	if tip, r, ok := ed.TrailingTip(); ok && r.Contains(ev.X, ev.Y) {
		ws.tooltip.SetTarget(tip, r, now)
	}
}

// pageShortcutDigit is the digit that, with Ctrl, opens the page at nav index i: 1 to 9, then 0.
func pageShortcutDigit(i int) string {
	return fmt.Sprint((i + 1) % 10)
}

func (ws *Workspace) toggleNavCollapse() {
	ws.navCollapsed = !ws.navCollapsed
	target := navWidthExpanded
	if ws.navCollapsed {
		target = navWidthCollapsed
	}
	ws.navWidthAnim.To(target, 200*time.Millisecond, motion.FluentDecel, theme.Current().ReducedMotion)
	ws.invalidate()
}

// SelectPage smoothly switches the active workspace page with Argus's 250ms
// ease-out-cubic slide choreography.
func (ws *Workspace) SelectPage(p Page) {
	if ws.disposed {
		return
	}
	th := theme.Current()
	prev := ws.page
	if prev == PageSettings && p != PageSettings {
		ws.setP.leave()
	}
	if prev == PageToolbox && p != PageToolbox {
		ws.toolboxP.leave()
	}
	if prev == PageTrayWindows && p != PageTrayWindows && ws.trayP != nil {
		ws.trayP.hideLivePreview()
	}
	if prev == PageFileSearch && p != PageFileSearch {
		ws.fsP.deactivate()
	}
	if p != PageClipboard {
		ws.quickMode = false // browsing other pages keeps the workspace open
	}
	ws.win.SetTopMost(ws.pinned)
	if p != prev {
		ws.dismissUndo() // the offer belongs to the page the item was deleted on
		ws.transP.focus.Clear()
		ws.histP.focus.Clear()
	}
	ws.page = p
	ws.nav.Select(int(p), th)
	ws.syncSearchForPage()

	switch p {
	case PageClipboard:
		ws.clipP.reload(0)
		ws.search.Focus(ws.win, true, th.ReducedMotion)
	case PageHistory:
		ws.histP.refresh()
	case PageTranslate:
		ws.transP.syncTargets()
		ws.transP.syncEngines()
		ws.search.Focus(ws.win, false, true)
		ws.transP.source.Focus(ws.win, true, th.ReducedMotion)
	case PageStitch:
		ws.search.Focus(ws.win, false, true)
	case PageFormula:
		ws.search.Focus(ws.win, false, true)
		ws.formulaP.latexEd.Focus(ws.win, true, th.ReducedMotion)
	case PageCompress:
		ws.search.Focus(ws.win, false, true)
	case PageToolbox:
		ws.search.Focus(ws.win, false, true)
		ws.setP.reloadFromConfig() // its hotkey boxes are the settings page's
	case PageTrayWindows:
		ws.search.Focus(ws.win, false, true)
		ws.trayP.refresh(ws.trayP.selectedID())
	case PageFileSearch:
		ws.search.Focus(ws.win, false, true)
		ws.fsP.activate()
	case PageSettings:
		ws.search.Focus(ws.win, false, true)
		ws.setP.reloadFromConfig()
	}

	if prev != p {
		dir := float32(16)
		if p < prev {
			dir = -16
		}
		ws.pageSlide.SetImmediate(dir)
		ws.pageSlide.To(0, motion.DurPageSlide, motion.EaseEnter, th.ReducedMotion)
	}
	ws.invalidate()
}

func (ws *Workspace) syncSearchForPage() {
	tr := i18n.Current()
	switch ws.page {
	case PageClipboard:
		ws.search.SetPlaceholder(tr.ClipSearchCue)
		ws.search.SetText(ws.clipP.query)
	case PageHistory:
		ws.search.SetPlaceholder(tr.HistorySearchCue)
		ws.search.SetText(ws.histP.query)
	case PageTrayWindows:
		if tr.Lang == i18n.En {
			ws.search.SetPlaceholder("Search trayed windows or processes…")
		} else {
			ws.search.SetPlaceholder(i18n.Tr("搜索已收纳窗口或进程…"))
		}
		ws.search.SetText(ws.trayP.query)
	default:
		ws.search.SetPlaceholder(tr.WorkspaceSearchAll)
	}
}

func (ws *Workspace) showSearchBar() bool {
	return ws.page == PageClipboard || ws.page == PageHistory || ws.page == PageTrayWindows
}

// OpenQuickClip summons the unified workspace in quick clipboard paste mode (Alt+V).
func (ws *Workspace) OpenQuickClip() {
	if ws.disposed {
		return
	}
	th := theme.Current()
	ws.quickMode = true
	ws.launcherMode = false
	ws.suspended = false
	ws.shownAt = time.Now()
	ws.win.SetTheme(th.Dark, th.HostBackdrop, th.Palette.WindowBg)
	ws.win.SetTopMost(ws.pinned)

	ws.clipP.editing = 0
	ws.clipP.onPrompt = nil
	ws.clipP.query = ""
	ws.clipP.clearInlineTranslate()
	ws.fsP.deactivate() // Alt+V can come while the file search page shows
	ws.page = PageClipboard
	ws.nav.Select(int(PageClipboard), th)
	ws.syncSearchForPage()
	_ = ws.clipP.loadTabs(ws.clipP.tabID())
	ws.clipP.reload(0)

	wasOnScreen := ws.win.ActuallyVisible() || ws.win.Minimized()
	if !wasOnScreen {
		work, dpi := host.WorkAreaForPoint(host.CursorPos())
		wDIP, hDIP := int(ws.win.WidthDIP()), int(ws.win.HeightDIP())
		if wDIP < 400 || hDIP < 300 {
			wDIP, hDIP = workspaceDefaultW, workspaceDefaultH
		}
		wPx, hPx := wDIP*dpi/96, hDIP*dpi/96
		b := centerIn(work, wPx, hPx)
		ws.win.SetBoundsPx(b.X, b.Y, b.Width, b.Height)
	}
	ws.search.Focus(ws.win, true, th.ReducedMotion)
	ws.win.FadeShow(true, th.ReducedMotion)
	if !wasOnScreen && !th.ReducedMotion {
		ws.pageSlide.SetImmediate(10)
		ws.pageSlide.To(0, 220*time.Millisecond, motion.EaseEnter, false)
		ws.invalidate()
	}
}

// Pinned reports whether Workspace is currently pinned always-on-top.
func (ws *Workspace) Pinned() bool {
	return ws != nil && ws.pinned
}

// SetPinned toggles always-on-top pinning on Workspace.
func (ws *Workspace) SetPinned(on bool) {
	if ws == nil || ws.disposed {
		return
	}
	ws.pinned = on
	ws.pinBt.Active = on
	if on {
		ws.pinBt.Icon = icons.PinFilled
		ws.suspended = false
	} else {
		ws.pinBt.Icon = icons.Pin
	}
	if ws.win != nil {
		ws.win.SetTopMost(on)
		ws.invalidate()
	}
}

// LauncherMode reports whether Workspace is currently in launcher-opened auto-hide mode.
func (ws *Workspace) LauncherMode() bool {
	return ws != nil && ws.launcherMode
}

// Suspended reports whether Workspace was auto-hidden on blur with its page state preserved.
func (ws *Workspace) Suspended() bool {
	return ws != nil && ws.suspended
}

// OpenPage opens or activates the unified workspace in persistent mode on page p.
func (ws *Workspace) OpenPage(p Page) {
	ws.openPageInternal(p, false)
}

// OpenPageFromLauncher opens the unified workspace on page p in launcher mode: when unpinned,
// clicking outside SnipGlyph auto-hides the window while preserving its page state and geometry.
func (ws *Workspace) OpenPageFromLauncher(p Page) {
	ws.openPageInternal(p, true)
}

// OpenMainFromLauncher opens the unified workspace from Quick Launcher on its last active page.
func (ws *Workspace) OpenMainFromLauncher() {
	ws.openPageInternal(ws.ActivePage(), true)
}

// OpenBBoxFromLauncher opens the Image Workbench in coordinate mode from Quick Launcher.
func (ws *Workspace) OpenBBoxFromLauncher(img *image.NRGBA, name string) {
	if ws.disposed {
		return
	}
	if ws.stitchP != nil && ws.stitchP.view != nil {
		ws.stitchP.view.OpenCoords(img, name)
	}
	ws.openPageInternal(PageStitch, true)
}

// ResumeFromLauncher restores a Workspace that was auto-hidden on blur while in launcher mode.
func (ws *Workspace) ResumeFromLauncher() bool {
	if ws == nil || ws.disposed || !ws.suspended || !ws.launcherMode {
		return false
	}
	ws.openPageInternal(ws.page, true)
	return true
}

func (ws *Workspace) openPageInternal(p Page, fromLauncher bool) {
	if ws.disposed {
		return
	}
	th := theme.Current()
	wasVisible := ws.win.Visible() || ws.win.Minimized()
	wasOnScreen := ws.win.ActuallyVisible() || ws.win.Minimized()
	resumingSamePage := !wasVisible && ws.suspended && p == ws.page
	keepPlacement := !wasVisible && ws.suspended && !ws.win.BoundsPx().Empty()

	ws.quickMode = false
	ws.launcherMode = fromLauncher
	ws.suspended = false
	ws.shownAt = time.Now()
	ws.win.SetTheme(th.Dark, th.HostBackdrop, th.Palette.WindowBg)
	ws.win.SetTopMost(ws.pinned)

	if !wasOnScreen && !keepPlacement {
		work, dpi := host.WorkAreaForPoint(host.CursorPos())
		wDIP, hDIP := int(ws.win.WidthDIP()), int(ws.win.HeightDIP())
		if wDIP < 400 || hDIP < 300 {
			wDIP, hDIP = workspaceDefaultW, workspaceDefaultH
		}
		wPx, hPx := wDIP*dpi/96, hDIP*dpi/96
		b := centerIn(work, wPx, hPx)
		ws.win.SetBoundsPx(b.X, b.Y, b.Width, b.Height)
	}
	if resumingSamePage {
		ws.resumeActivePage(th)
	} else {
		ws.SelectPage(p)
	}
	ws.win.FadeShow(true, th.ReducedMotion)
	if fromLauncher {
		host.ForceForeground(ws.win.HWND())
	}
	if !wasOnScreen && !resumingSamePage && !th.ReducedMotion {
		ws.pageSlide.SetImmediate(10)
		ws.pageSlide.To(0, 220*time.Millisecond, motion.EaseEnter, false)
		ws.invalidate()
	}
}

// resumeActivePage restores keyboard focus and live watchers for ws.page after a blur auto-hide
// without clearing search queries, selection, scroll offsets, or unsaved edits.
func (ws *Workspace) resumeActivePage(th *theme.Theme) {
	ws.nav.Select(int(ws.page), th)
	switch ws.page {
	case PageClipboard:
		var keepID int64
		if sel, ok := ws.clipP.selected(); ok {
			keepID = sel.ID
		}
		ws.clipP.reload(keepID)
		ws.search.Focus(ws.win, true, th.ReducedMotion)
	case PageTranslate:
		ws.search.Focus(ws.win, false, true)
		ws.transP.source.Focus(ws.win, true, th.ReducedMotion)
	case PageFormula:
		ws.search.Focus(ws.win, false, true)
		ws.formulaP.latexEd.Focus(ws.win, true, th.ReducedMotion)
	case PageTrayWindows:
		ws.search.Focus(ws.win, false, true)
		ws.trayP.refresh(ws.trayP.selectedID())
	case PageFileSearch:
		ws.search.Focus(ws.win, false, true)
		ws.fsP.resume()
	default:
		ws.search.Focus(ws.win, false, true)
	}
	ws.invalidate()
}

// OpenInTranslate switches to the built-in Translate Workbench prefilled with text.
func (ws *Workspace) OpenInTranslate(source, translation string) {
	ws.OpenPage(PageTranslate)
	ws.transP.LoadText(source, translation)
}

// OpenInTranslateAndRun switches to the Translate Workbench and immediately translates source.
// OpenStitchImages switches Workspace to PageStitch and imports optional initial images (Alt+D).
func (ws *Workspace) OpenStitchImages(imgs ...*image.NRGBA) {
	if ws.disposed {
		return
	}
	if len(imgs) > 0 && ws.stitchP != nil && ws.stitchP.view != nil {
		ws.stitchP.view.AddImages(imgs...)
	}
	ws.OpenPage(PageStitch)
}

// OpenStitchFiles switches Workspace to PageStitch and imports local image files.
func (ws *Workspace) OpenStitchFiles(paths []string) {
	if ws.disposed {
		return
	}
	if len(paths) > 0 && ws.stitchP != nil && ws.stitchP.view != nil {
		ws.stitchP.view.AddFiles(paths)
	}
	ws.OpenPage(PageStitch)
}

// OpenInFormula opens the Workspace on the Formula Workbench prefilled with optional LaTeX.
func (ws *Workspace) OpenInFormula(latex string) {
	if ws.disposed {
		return
	}
	ws.OpenPage(PageFormula)
	if strings.TrimSpace(latex) != "" && ws.formulaP != nil {
		ws.formulaP.LoadFormulas([]string{latex})
	}
}

// OpenFormulaImage opens the Workspace on the Formula Workbench and starts recognizing img.
func (ws *Workspace) OpenFormulaImage(img *image.NRGBA, sourceLabel string) {
	if ws.disposed {
		return
	}
	ws.OpenPage(PageFormula)
	if img != nil && ws.formulaP != nil {
		ws.formulaP.RecognizeImage(img, sourceLabel)
	}
}

// OpenInBBox opens the Image Workbench in coordinate mode; a non-nil img replaces its canvas.
func (ws *Workspace) OpenInBBox(img *image.NRGBA, name string) {
	if ws.disposed {
		return
	}
	if ws.stitchP != nil && ws.stitchP.view != nil {
		ws.stitchP.view.OpenCoords(img, name)
	}
	ws.OpenPage(PageStitch)
}

// OpenInCompress opens the Workspace on the Image Compression page preloaded with optional paths.
func (ws *Workspace) OpenInCompress(paths []string) {
	if ws.disposed {
		return
	}
	if len(paths) > 0 && ws.compressP != nil {
		ws.compressP.AddPaths(paths)
	}
	ws.OpenPage(PageCompress)
}

// OpenImageViewer launches SnipGlyph's unified GPU Image Viewer wired to Pin, OCR, Translate, Annotate, Save, Workbench, and BBox callbacks.
func (ws *Workspace) OpenImageViewer(initial *image.NRGBA, title string, gallery []ImageViewerEntry, initialIdx int) {
	if ws.disposed || ws.opts.OnOpenViewer == nil {
		return
	}
	ws.opts.OnOpenViewer(initial, title, gallery, initialIdx)
}

// StitchView exposes the embedded stitching workbench for recovery checks.

func (ws *Workspace) OpenInTranslateAndRun(source string) {
	ws.OpenPage(PageTranslate)
	ws.transP.LoadText(source, "")
	ws.transP.startTranslate()
}

// Hide dismisses the unified workspace smoothly back to the system tray.
func (ws *Workspace) Hide() { ws.hideMode(false) }

// HideImmediate hides the workspace window synchronously with zero fade delay
// (used before screen capture so the workspace itself is never captured).
func (ws *Workspace) HideImmediate() { ws.hideMode(true) }

// FinishFadeImmediate snaps any in-flight show fade to solid alpha=255 so screen capture grabs a crisp window.
func (ws *Workspace) FinishFadeImmediate() {
	if !ws.disposed && ws.win != nil && ws.win.ActuallyVisible() {
		ws.win.CancelFadeToSolid()
	}
}

// SetCaptureActive suppresses external-blur auto-hide / z-order lowering while a screenshot session runs.
func (ws *Workspace) SetCaptureActive(active bool) {
	ws.captureActive = active
}

func (ws *Workspace) hideMode(immediate bool) {
	ws.hideWithMode(immediate, false)
}

func (ws *Workspace) autoHideFromLauncher() {
	ws.lastBlurHideAt = time.Now()
	ws.hideWithMode(false, true)
	if ws.opts.OnLauncherAutoHide != nil {
		ws.opts.OnLauncherAutoHide()
	}
}

func (ws *Workspace) hideWithMode(immediate, preserveLauncher bool) {
	if ws.disposed || ws.win == nil || !ws.win.ActuallyVisible() {
		return
	}
	widget.DismissActiveMenu()
	ws.tooltip.Dismiss()
	ws.dismissUndo()
	switch ws.page {
	case PageSettings:
		ws.setP.leave()
	case PageToolbox:
		ws.toolboxP.leave()
	}
	if ws.trayP != nil {
		ws.trayP.hideLivePreview()
	}
	ws.fsP.deactivate()
	ws.search.Focus(ws.win, false, true)
	ws.clipP.previewEd.Focus(ws.win, false, true)
	ws.clipP.trResultEd.Focus(ws.win, false, true)
	ws.transP.source.Focus(ws.win, false, true)
	ws.formulaP.latexEd.Focus(ws.win, false, true)
	ws.stitchP.view.BlurInputs(ws.win)
	ws.quickMode = false
	if preserveLauncher {
		ws.suspended = true
	} else {
		ws.launcherMode = false
		ws.suspended = false
		if !immediate && ws.opts.OnExplicitHide != nil {
			ws.opts.OnExplicitHide()
		}
	}
	if immediate {
		ws.win.Hide()
		return
	}
	// Smooth whole-window hardware alpha fade (Mica + shadow + content dissolve
	// together over 140ms EaseInQuad and reverse smoothly in-place if reopened mid-flight).
	ws.win.FadeHide(theme.Current().ReducedMotion)
}

func (ws *Workspace) modalActive() bool {
	return ws.confirm.Active() || (ws.notesDlg != nil && ws.notesDlg.Active())
}

// ShowWhatsNew opens the scrollable post-update release notes dialog. UI thread.
func (ws *Workspace) ShowWhatsNew(wn updater.WhatsNew) {
	if ws == nil || ws.disposed || ws.notesDlg == nil {
		return
	}
	sub := ""
	if strings.TrimSpace(wn.FromVersion) != "" && strings.TrimSpace(wn.ToVersion) != "" {
		sub = fmt.Sprintf("%s → %s", wn.FromVersion, wn.ToVersion)
	}
	ws.showReleaseNotes(releaseNotesSpec{
		Title:      i18n.Trf("已更新至 %s", wn.ToVersion),
		Subtitle:   sub,
		Body:       wn.ReleaseNotes,
		ReleaseURL: wn.ReleaseURL,
		CloseText:  i18n.Tr("知道了"),
	})
}

func (ws *Workspace) showReleaseNotes(spec releaseNotesSpec) {
	if ws == nil || ws.disposed || ws.notesDlg == nil {
		return
	}
	ws.notesDlg.Open(spec, theme.Current())
	ws.invalidate()
}

func (ws *Workspace) anyIMEComposing() bool {
	if ws.search != nil && ws.search.IMEComposing() {
		return true
	}
	if ws.page == PageFileSearch && ws.fsP != nil && ws.fsP.imeComposing() {
		return true
	}
	return false
}

func (ws *Workspace) menuClosed() {
	if ws.disposed || ws.win == nil || ws.win.Closed() || !ws.Visible() {
		return
	}
	if widget.IsMenuOpen() {
		return
	}
	if widget.MenuBlurDismissedWithin(time.Second) && !host.IsCurrentProcessWindow(host.ForegroundWindow()) {
		ws.onExternalBlur()
		return
	}
	ws.win.Activate()
	ws.invalidate()
}

func (ws *Workspace) onExternalBlur() {
	if ws.disposed || ws.win == nil || ws.pinned || ws.captureActive || ws.holdOpen || ws.clipP.menuOpen || ws.modalActive() || !ws.Visible() {
		return
	}
	if widget.IsMenuOpen() || ws.anyIMEComposing() {
		return
	}
	if !ws.shownAt.IsZero() && time.Since(ws.shownAt) < 120*time.Millisecond {
		return
	}
	// Focus moving to another SnipGlyph window (capture overlay, viewer, pin, popup, dialog)
	// is an internal transition, never an external blur that should hide or lower Workspace.
	fg := host.ForegroundWindow()
	if fg != 0 && host.IsCurrentProcessWindow(fg) {
		return
	}
	ws.win.SetTopMost(false)
	if ws.launcherMode {
		ws.autoHideFromLauncher()
		return
	}
	if ws.quickMode && ws.page == PageClipboard {
		ws.lastBlurHideAt = time.Now()
		ws.Hide()
		return
	}
	// If the user clicked empty desktop wallpaper (Progman/WorkerW) while unpinned,
	// lower Workspace to the bottom of the normal Z-order so it does not keep
	// occupying the top visual layer above other non-topmost windows.
	if host.IsDesktopShellWindow(host.ForegroundWindow()) {
		host.SendToBottom(ws.win.HWND())
	}
}

func (ws *Workspace) RefreshClipboard() {
	if !ws.disposed && ws.Visible() && ws.page == PageClipboard && ws.clipP.editing == 0 {
		var keepID int64
		if sel, ok := ws.clipP.selected(); ok {
			keepID = sel.ID
		}
		ws.clipP.reload(keepID)
	}
}

func (ws *Workspace) RefreshHistory() {
	if !ws.disposed && ws.Visible() && ws.page == PageHistory {
		ws.histP.refresh()
	}
}

// RefreshTrayWindows reloads the tray-minimized windows list and live preview.
func (ws *Workspace) RefreshTrayWindows() {
	if !ws.disposed && ws.trayP != nil {
		ws.trayP.refresh(ws.trayP.selectedID())
	}
}

// OpenTrayWindow opens Workspace on the Tray Windows page and focuses the given window ID.
func (ws *Workspace) OpenTrayWindow(id uint32) {
	ws.OpenPage(PageTrayWindows)
	if ws.trayP != nil {
		ws.trayP.openWindow(id)
	}
}

// SyncTrayLivePreview updates the live-preview toggle across both the Tray Windows
// page and the Settings page when changed externally.
func (ws *Workspace) SyncTrayLivePreview(on bool) {
	if ws.disposed {
		return
	}
	if ws.trayP != nil {
		ws.trayP.syncLiveToggle(on)
	}
	if ws.setP != nil && ws.setP.trayLiveTog != nil {
		ws.setP.trayLiveTog.SetChecked(on, theme.Current())
	}
	ws.invalidate()
}

func (ws *Workspace) SyncRecording(clipOn, histOn bool) {
	ws.opts.ClipRecording = clipOn
	ws.opts.HistRecording = histOn
	ws.invalidate()
}

// SyncTranslate refreshes the translate page's engine list, default selection,
// and custom target language after settings are saved.
func (ws *Workspace) SyncTranslate() {
	if ws.disposed || ws.transP == nil {
		return
	}
	ws.transP.syncTargets()
	ws.transP.syncEnginesReset(true)
	ws.invalidate()
}

// ReloadLabels updates every UI string in-place after a language or engine change.
func (ws *Workspace) ReloadLabels() {
	if ws.disposed {
		return
	}
	tr := i18n.Current()
	ws.navToggleBt.Tooltip = tr.WorkspaceToggleNavTip
	ws.pinBt.Tooltip = tr.PopupPinTip
	ws.nav.Items = workspaceNavItems(tr)
	ws.clipP.reloadLabels()
	ws.histP.reloadLabels()
	ws.transP.reloadLabels()
	if ws.trayP != nil {
		ws.trayP.reloadLabels()
	}
	ws.fsP.reloadLabels()
	ws.setP.reloadLabels()
	ws.syncSearchForPage()
	ws.invalidate()
}

// brandIconPx is the size the title-bar app icon is loaded at; the GPU scales it down
// with a high-quality cubic filter, so it stays crisp up to 350% display scaling.
const brandIconPx = 64

var (
	brandIconOnce sync.Once
	brandIconImg  *image.NRGBA
)

// brandIconImage is the app icon embedded in the executable, or nil without one.
func brandIconImage() *image.NRGBA {
	brandIconOnce.Do(func() {
		h := host.AppIconSized(brandIconPx)
		if h == 0 {
			return
		}
		defer procLauncherDestroyIcon.Call(h)
		brandIconImg = launcherHIconToNRGBA(h)
	})
	return brandIconImg
}

// brandBitmap uploads the app icon for the title bar once per GPU device, or returns nil
// when there is no icon to draw. UI thread.
func (ws *Workspace) brandBitmap() *com.ID2D1Bitmap1 {
	img := brandIconImage()
	if img == nil || ws.win == nil || ws.win.Surface() == nil {
		return nil
	}
	ep := host.Device().Epoch()
	if ws.brandBmp != nil && ws.brandEpoch == ep {
		return ws.brandBmp
	}
	com.Release(&ws.brandBmp)
	b := img.Bounds()
	bmp, err := ws.win.Surface().NewBitmapFromNRGBA(b.Dx(), b.Dy(), img.Pix)
	if err != nil {
		return nil
	}
	ws.brandBmp, ws.brandEpoch = bmp, ep
	return bmp
}

func (ws *Workspace) releaseGPUResources() {
	if ws == nil || ws.disposed {
		return
	}
	com.Release(&ws.brandBmp)
	if ws.clipP != nil {
		ws.clipP.releaseGPUBitmaps()
	}
	if ws.trayP != nil {
		ws.trayP.releaseGPUBitmaps()
	}
	if ws.formulaP != nil {
		ws.formulaP.releaseGPUBitmaps()
	}
	if ws.stitchP != nil {
		ws.stitchP.releaseGPUBitmaps()
	}
	if ws.compressP != nil {
		ws.compressP.releaseGPUBitmaps()
	}
}

func (ws *Workspace) Dispose() {
	if ws.disposed {
		return
	}
	ws.setP.flush() // save a settings change still waiting, while the other pages are alive
	ws.disposed = true
	if ws.unsubGPU != nil {
		ws.unsubGPU()
		ws.unsubGPU = nil
	}
	if ws.unsub != nil {
		ws.unsub()
	}
	ws.search.Close()
	ws.clipP.close()
	ws.histP.close()
	ws.transP.close()
	ws.stitchP.close()
	ws.formulaP.close()
	if ws.compressP != nil {
		ws.compressP.close()
	}
	if ws.trayP != nil {
		ws.trayP.close()
	}
	ws.fsP.close()
	ws.setP.close()
	if a := ws.assocWin; a != nil && a.win != nil && !a.win.Closed() {
		a.win.Close()
	}
	ws.assocWin = nil
	com.Release(&ws.brandBmp)
	if ws.win != nil {
		ws.win.Close()
		ws.win = nil
	}
}

func (ws *Workspace) layout(w, h float32) {
	ws.laidW, ws.laidH = w, h
	ws.layouts++
	ws.titleR = gfx.Rect{X: 0, Y: 0, W: w, H: workspaceTitleH}

	// Titlebar buttons
	const btnW float32 = 38
	const btnH float32 = 30
	btnY := (workspaceTitleH - btnH) * 0.5
	ws.navToggleBt.Bounds = gfx.Rect{X: 10, Y: btnY, W: 32, H: btnH}

	var rx float32
	if ws.win.Maximized() {
		ws.closeBt.Bounds = gfx.Rect{X: w - 44, Y: 0, W: 44, H: workspaceTitleH}
		rx = w - 44 - btnW - 2
	} else {
		rx = w - 8 - btnW
		ws.closeBt.Bounds = gfx.Rect{X: rx, Y: btnY, W: btnW, H: btnH}
		rx -= btnW + 2
	}
	if ws.win.Maximized() {
		ws.maxBt.Icon, ws.maxBt.Tooltip = icons.Restore, i18n.Tr("还原")
	} else {
		ws.maxBt.Icon, ws.maxBt.Tooltip = icons.Maximize, i18n.Tr("最大化")
	}
	ws.minBt.Tooltip = i18n.Tr("最小化")
	ws.closeBt.Tooltip, ws.closeBt.Shortcut = i18n.Tr("关闭"), "Esc"
	ws.maxBt.Bounds = gfx.Rect{X: rx, Y: btnY, W: btnW, H: btnH}
	rx -= btnW + 2
	ws.minBt.Bounds = gfx.Rect{X: rx, Y: btnY, W: btnW, H: btnH}
	rx -= 34 + 6
	ws.pinBt.Bounds = gfx.Rect{X: rx, Y: btnY, W: 32, H: btnH}

	// Centered Argus-style global search bar in titlebar
	if ws.showSearchBar() {
		leftEdge := float32(168)
		rightEdge := ws.pinBt.Bounds.X - 16
		avail := rightEdge - leftEdge
		sw := min(420, max(160, avail))
		sx := max(leftEdge, (w-sw)*0.5)
		if sx+sw > rightEdge {
			sx = rightEdge - sw
		}
		ws.search.SetBounds(gfx.Rect{X: sx, Y: (workspaceTitleH - 32) * 0.5, W: sw, H: 32})
	} else {
		ws.search.SetBounds(gfx.Rect{})
	}

	// Collapsible left navigation rail
	navW := ws.navWidthAnim.Value()
	if navW < 40 {
		navW = navWidthExpanded
	}
	bodyTop := workspaceTitleH + 2
	bodyH := max(120, h-bodyTop-workspaceStatusH)
	ws.navR = gfx.Rect{X: 0, Y: bodyTop, W: navW, H: bodyH}
	ws.nav.Bounds = ws.navR
	ws.nav.SyncIndicatorBounds()

	// Active page workspace area
	ws.pageR = gfx.Rect{
		X: navW + 6,
		Y: bodyTop + 2 + ws.pageSlide.Value(),
		W: max(200, w-navW-20),
		H: max(120, bodyH-8),
	}
	switch ws.page {
	case PageClipboard:
		ws.clipP.layout(ws.pageR)
	case PageHistory:
		ws.histP.layout(ws.pageR)
	case PageTranslate:
		ws.transP.layout(ws.pageR)
	case PageStitch:
		ws.stitchP.layout(ws.pageR)
	case PageFormula:
		ws.formulaP.layout(ws.pageR)
	case PageCompress:
		ws.compressP.layout(ws.pageR)
	case PageToolbox:
		ws.toolboxP.layout(ws.pageR)
	case PageTrayWindows:
		ws.trayP.layout(ws.pageR)
	case PageFileSearch:
		ws.fsP.layout(ws.pageR)
	case PageSettings:
		ws.setP.layout(ws.pageR)
	}

	// Bottom status bar
	ws.statusR = gfx.Rect{X: 0, Y: h - workspaceStatusH, W: w, H: workspaceStatusH}
}

// escape answers Esc: it clears the title bar's search, or backs out of what the page has
// open (its own search, say), and hides the window when there is nothing to back out of.
func (ws *Workspace) escape() {
	if ws.showSearchBar() && ws.search.Text() != "" {
		ws.search.SetText("")
		switch ws.page {
		case PageClipboard:
			ws.clipP.onSearchChanged("")
		case PageHistory:
			ws.histP.onSearchChanged("")
		case PageTrayWindows:
			ws.trayP.onSearchChanged("")
		}
		ws.invalidate()
		return
	}
	if ws.pageEscape() {
		return
	}
	ws.Hide()
}

// pageEscape lets the page back out of what it has open on Esc, and reports whether it did.
func (ws *Workspace) pageEscape() bool {
	switch ws.page {
	case PageSettings:
		return ws.setP.escape()
	}
	return false
}

func (ws *Workspace) hitTest(x, y float32) host.HitResult {
	if !ws.titleR.Contains(x, y) {
		return host.HitClient
	}
	for _, r := range []gfx.Rect{
		ws.navToggleBt.Bounds, ws.pinBt.Bounds, ws.minBt.Bounds, ws.maxBt.Bounds, ws.closeBt.Bounds, ws.search.Bounds(),
	} {
		if !r.Empty() && r.Contains(x, y) {
			return host.HitClient
		}
	}
	return host.HitCaption
}

func (ws *Workspace) handleEvent(ev host.Event) {
	if ws.disposed || ws.win == nil {
		return
	}
	th := theme.Current()
	now := time.Now()
	// Each frame lays out what it draws, so the controls are where the screen shows them
	// until something changes: only then, or when the window's size changed, lay out again.
	// A stream of pointer moves over a window that stays as it is costs no layout.
	if w, h := ws.win.WidthDIP(), ws.win.HeightDIP(); ws.win.Dirty() || abs32(w-ws.laidW) > 0.01 || abs32(h-ws.laidH) > 0.01 {
		ws.layout(w, h)
	}

	if ev.Kind == host.EventDeactivate {
		ws.onExternalBlur()
		return
	}
	if ev.Kind == host.EventKeyDown || ev.Kind == host.EventMouseDown || ev.Kind == host.EventMouseWheel || ev.Kind == host.EventMouseLeave {
		ws.tooltip.Dismiss()
	}
	if ev.Kind == host.EventMouseMove {
		ws.win.SetCursor(host.CursorArrow)
		ws.tooltip.BeginMove()
		defer func() {
			// Nothing under the pointer has a tooltip of its own: name text cut short there.
			if !ws.tooltip.Touched() && !ws.modalActive() {
				if ct, ok := ws.clipTips.at(ev.X, ev.Y); ok {
					ws.tooltip.SetTarget(ct.text, ct.r, now)
				}
			}
			ws.tooltip.EndMove()
		}()
	}

	// 1. Modal dialogs intercept everything
	if ws.confirm.Active() {
		if _, d := ws.confirm.HandleEvent(ws.win, ev, th); d {
			ws.invalidate()
		}
		return
	}
	if ws.notesDlg != nil && ws.notesDlg.Active() {
		if _, d := ws.notesDlg.HandleEvent(ws.win, ev, th, now); d {
			ws.invalidate()
		}
		return
	}

	// 2. Open page dropdown overlays & hotkey recording take priority
	if ws.page == PageClipboard && ws.clipP.handleOverlay(ev, th) {
		ws.invalidate()
		return
	}
	if ws.page == PageTranslate && ws.transP.handleOverlay(ev, th) {
		ws.invalidate()
		return
	}
	if ws.page == PageSettings && ws.setP.handleOverlay(ev, th) {
		ws.invalidate()
		return
	}
	if ws.page == PageToolbox && ws.toolboxP.handleOverlay(ev, th) {
		ws.invalidate()
		return
	}

	if ws.handleUndoBar(ev, th, now) {
		return
	}

	// 3. Global workspace shortcuts: Ctrl+1..9 and 0 pick a page, Ctrl+Tab / Ctrl+Shift+Tab cycle
	// through them, Ctrl+F focuses search, Esc hides.
	if ev.Kind == host.EventKeyDown {
		if ev.Mods.Ctrl && !ev.Mods.Alt && ev.VK == 0x09 {
			n := int(PageSettings) + 1
			step := 1
			if ev.Mods.Shift {
				step = n - 1
			}
			ws.SelectPage(Page((int(ws.page) + step) % n))
			return
		}
		if ev.Mods.Ctrl && !ev.Mods.Alt && !ev.Mods.Shift && ev.VK == 'Z' && ws.undoActive() && !ws.editorWantsUndo() {
			ws.runUndo()
			return
		}
		if ev.Mods.Ctrl && !ev.Mods.Alt && !ev.Mods.Shift {
			if ev.VK >= '0' && ev.VK <= '9' {
				// Ctrl+1..9 then 0 open the pages in sidebar order (see pageShortcutDigit).
				if i := (int(ev.VK-'0') + 9) % 10; i < len(ws.nav.Items) {
					ws.SelectPage(Page(i))
					return
				}
			}
			switch ev.VK {
			case 'F':
				if ws.showSearchBar() {
					ws.search.Focus(ws.win, true, th.ReducedMotion)
					ws.search.SelectAll()
					ws.invalidate()
					return
				}
			}
		}
		if ev.VK == 0x1B && ws.page != PageFileSearch && ws.clipP.editing == 0 && ws.clipP.onPrompt == nil {
			ws.escape()
			return
		}
	}

	if ws.handleRecChip(ev, now) {
		return
	}

	dirty := false
	// 4. Titlebar buttons
	for _, bt := range []*widget.Button{&ws.navToggleBt, &ws.pinBt, &ws.minBt, &ws.maxBt, &ws.closeBt} {
		c, d := bt.HandleEvent(ws.win, ev, th)
		ws.buttonTip(bt, ev, now)
		if c {
			ws.invalidate()
			return
		} else if d {
			dirty = true
		}
	}

	// 5. Titlebar search input
	if ws.showSearchBar() {
		if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft && !ws.search.Bounds().Contains(ev.X, ev.Y) {
			ws.search.Focus(ws.win, false, th.ReducedMotion)
		}
		c, d := ws.search.HandleEvent(ws.win, ev, th)
		ws.editorTip(ws.search, ev, now)
		if c {
			ws.invalidate()
			return
		} else if d {
			dirty = true
		}
	}

	// 6. Left navigation rail; collapsed to icons, it names the hovered page in a tooltip.
	navC, navD := ws.nav.HandleEvent(ws.win, ev, th)
	if i, label, r, ok := ws.nav.HotHidden(); ok && ev.Kind == host.EventMouseMove {
		ws.tooltip.SetTargetBeside(label, "Ctrl+"+pageShortcutDigit(i), r, now)
	}
	if c, d := navC, navD; c {
		ws.invalidate()
		return
	} else if d {
		dirty = true
	}

	// 8. Active page dispatch
	var pc, pd bool
	switch ws.page {
	case PageClipboard:
		pc, pd = ws.clipP.handleEvent(ev, th)
	case PageHistory:
		pc, pd = ws.histP.handleEvent(ev, th)
	case PageTranslate:
		pc, pd = ws.transP.handleEvent(ev, th)
	case PageStitch:
		pc, pd = ws.stitchP.handleEvent(ev, th)
	case PageFormula:
		pc, pd = ws.formulaP.handleEvent(ev, th)
	case PageCompress:
		pc, pd = ws.compressP.handleEvent(ev, th)
	case PageToolbox:
		pc, pd = ws.toolboxP.handleEvent(ev, th)
	case PageTrayWindows:
		pc, pd = ws.trayP.handleEvent(ev, th)
	case PageFileSearch:
		pc, pd = ws.fsP.handleEvent(ev, th)
	case PageSettings:
		pc, pd = ws.setP.handleEvent(ev, th)
	}
	if pc || pd || dirty {
		ws.invalidate()
	}
}

func (ws *Workspace) render(c *gfx.Canvas, now time.Time) bool {
	ws.clipTips.reset()
	th := theme.Current()
	pal := th.Palette
	keep := false

	_, nwa := ws.navWidthAnim.Sample(now)
	_, psa := ws.pageSlide.Sample(now)
	if nwa || psa {
		keep = true
	}

	bounds := c.Bounds()
	ws.layout(bounds.W, bounds.H)

	if !ws.win.Transparent() {
		c.StrokeRoundedRect(bounds, theme.RadiusWindow, pal.StrokeStrong, 1)
	}

	// 1. Unified 48px Argus TitleBar
	if ws.navToggleBt.Draw(c, th, now) {
		keep = true
	}
	if bmp := ws.brandBitmap(); bmp != nil {
		c.DrawBitmapSrc(bmp, gfx.Rect{X: 49, Y: (workspaceTitleH - 18) * 0.5, W: 18, H: 18}, nil, 1, com.D2D1_INTERPOLATION_MODE_HIGH_QUALITY_CUBIC)
	} else {
		icons.Draw(c, icons.Sparkles, gfx.Rect{X: 50, Y: (workspaceTitleH - 16) * 0.5, W: 16, H: 16}, pal.Accent)
	}
	c.DrawText("SnipGlyph", gfx.Rect{X: 72, Y: 0, W: 92, H: workspaceTitleH}, gfx.TextStyle{
		Family: th.FontDisplay, Size: 13.5, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter,
	}, pal.Ink)

	if ws.showSearchBar() && ws.search.Draw(c, th, now) {
		keep = true
	}
	for _, bt := range []*widget.Button{&ws.pinBt, &ws.minBt, &ws.maxBt, &ws.closeBt} {
		if bt.Draw(c, th, now) {
			keep = true
		}
	}

	// 2. Left collapsible navigation rail
	if ws.nav.Draw(c, th, now) {
		keep = true
	}

	// 3. Active page (clipped to workspace body so slide animation never bleeds into titlebar/statusbar)
	clipArea := gfx.Rect{X: ws.navR.Right(), Y: workspaceTitleH, W: bounds.W - ws.navR.Right(), H: bounds.H - workspaceTitleH - workspaceStatusH}
	c.PushClip(clipArea)
	switch ws.page {
	case PageClipboard:
		if ws.clipP.draw(c, th, now) {
			keep = true
		}
	case PageHistory:
		if ws.histP.draw(c, th, now) {
			keep = true
		}
	case PageTranslate:
		if ws.transP.draw(c, th, now) {
			keep = true
		}
	case PageStitch:
		if ws.stitchP.draw(c, th, now) {
			keep = true
		}
	case PageFormula:
		if ws.formulaP.draw(c, th, now) {
			keep = true
		}
	case PageCompress:
		if ws.compressP.draw(c, th, now) {
			keep = true
		}
	case PageToolbox:
		if ws.toolboxP.draw(c, th, now) {
			keep = true
		}
	case PageTrayWindows:
		if ws.trayP.draw(c, th, now) {
			keep = true
		}
	case PageFileSearch:
		if ws.fsP.draw(c, th, now) {
			keep = true
		}
	case PageSettings:
		if ws.setP.draw(c, th, now) {
			keep = true
		}
	}
	c.PopClip()

	// 4. Minimal bottom status bar (contextual hint on left, item count on right)
	c.Line(0, ws.statusR.Y, bounds.W, ws.statusR.Y, pal.Stroke, 1, false)

	var hint, count string
	var isErr bool
	switch ws.page {
	case PageClipboard:
		hint, count, isErr = ws.clipP.statusSummary()
	case PageHistory:
		hint, count, isErr = ws.histP.statusSummary()
	case PageTranslate:
		hint, count, isErr = ws.transP.statusSummary()
	case PageStitch:
		hint, count, isErr = ws.stitchP.statusSummary()
	case PageFormula:
		hint, count, isErr = ws.formulaP.statusSummary()
	case PageCompress:
		hint, count, isErr = ws.compressP.statusSummary()
	case PageToolbox:
		hint, count, isErr = ws.toolboxP.statusSummary()
	case PageTrayWindows:
		hint, count, isErr = ws.trayP.statusSummary()
	case PageFileSearch:
		hint, count, isErr = ws.fsP.statusSummary()
	case PageSettings:
		hint, count, isErr = ws.setP.statusSummary()
	}

	rightEdge := bounds.W - 14
	if count != "" {
		countSt := gfx.TextStyle{Family: th.FontSans, Size: 11.5, Align: gfx.AlignTrailing, VAlign: gfx.VAlignCenter, Tabular: true}
		cw := float32(104)
		if dev := host.Device(); dev != nil {
			w, _ := dev.MeasureText(count, countSt, 400, ws.statusR.H)
			cw = ceilf(w) + 2
		}
		c.DrawText(count, gfx.Rect{X: rightEdge - cw, Y: ws.statusR.Y, W: cw, H: ws.statusR.H}, countSt, pal.Ink2)
		rightEdge -= cw + 12
	}
	if left := ws.drawRecChip(c, th, rightEdge+4); left < rightEdge {
		rightEdge = left - 8
	}
	if hint != "" && rightEdge > 36 {
		hc := pal.Ink3
		if isErr {
			hc = pal.Danger
		}
		c.DrawText(hint, gfx.Rect{X: 16, Y: ws.statusR.Y, W: rightEdge - 20, H: ws.statusR.H}, gfx.TextStyle{
			Family: th.FontSans, Size: 11.5, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Ellipsis: true,
		}, hc)
	}

	if ws.drawUndoBar(c, th, now) {
		keep = true
	}

	// 5. Top-most overlays (dropdowns, modal confirm dialog, tooltip)
	if ws.page == PageClipboard && ws.clipP.drawOverlay(c, th, now) {
		keep = true
	}
	if ws.page == PageTranslate && ws.transP.drawOverlay(c, th, now) {
		keep = true
	}
	if ws.page == PageSettings && ws.setP.drawOverlay(c, th, now) {
		keep = true
	}
	if ws.confirm.Draw(c, th, now) {
		keep = true
	}
	if ws.notesDlg != nil && ws.notesDlg.Draw(c, th, now) {
		keep = true
	}
	if ws.tooltip.Draw(c, th, now) {
		keep = true
	}
	if ws.page == PageFileSearch && ws.fsP.drawOverlay(c, th, now) {
		keep = true
	}
	return keep
}
