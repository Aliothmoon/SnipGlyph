//go:build windows

package ui

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"SnipGlyph/internal/ai"
	"SnipGlyph/internal/capture/shotbar"
	"SnipGlyph/internal/cliphist"
	"SnipGlyph/internal/config"
	"SnipGlyph/internal/floatball"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/history"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/mcpserver"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/tools"
	"SnipGlyph/internal/translate"
	"SnipGlyph/internal/updater"
)

const baiduSignupURL = "https://fanyi-api.baidu.com"

// Settings apply as they change. A click settles at once; typing waits for a pause so a
// half-typed value is not saved on every keystroke.
const (
	settingsSaveSoon  = 250 * time.Millisecond
	settingsSaveTyped = 900 * time.Millisecond
	settingsStatusTTL = 3 * time.Second
)

// hotkeyRow records the global hotkey of an action of the tools catalog.
type hotkeyRow struct {
	id     string // the action's id (tools.Act*)
	label  string
	icon   icons.ID
	box    *widget.HotkeyBox
	testBt widget.Button
}

// settingsPage is the Settings view inside Workspace: a horizontal TabStrip over a list of
// grouped setting cards (see settingRow). Every change is saved automatically.
type settingsPage struct {
	placedTop     float32      // where the rows were placed from
	searchScratch []settingRow // a category's rows, while searching them

	// The hotkeys' warnings, as hotkeyWarnings last worked them out.
	hkWarns     []string
	hkWarnN     int
	hkWarnFresh bool

	ws       *Workspace
	nav      *widget.NavRail // the categories
	cat      int             // the category shown
	searchEd *text.Editor
	query    string // what searchEd holds, lower-cased; non-empty shows matches from every category
	tabSlide motion.FloatTween
	scroller motion.SmoothScroller
	rows     []settingRow // rows of the active tab as last laid out
	focus    widget.FocusChain

	// General
	langCodes        []i18n.Lang
	langDD           *widget.Dropdown
	startMinTog      *widget.Toggle
	autoTog          *widget.Toggle
	ecoQoSTog        *widget.Toggle
	storDesc         string
	storRefBt        widget.Button
	storClrBt        widget.Button
	diagCopyBt       widget.Button
	diagMsg          string
	autoUpdTog       *widget.Toggle
	updNotesBt       widget.Button
	updCheckBt       widget.Button
	updDlBt          widget.Button
	updCancelBt      widget.Button
	updApplyBt       widget.Button
	updCancelFn      context.CancelFunc
	updBusy          bool
	updDownloading   bool
	updStagedPath    string
	updRes           *updater.CheckResult
	updMsg           string
	updErr           bool
	histTog          *widget.Toggle
	histAutoClearTog *widget.Toggle
	histAutoClearDD  *widget.Dropdown
	clipTog          *widget.Toggle
	clipAutoClearTog *widget.Toggle
	clipAutoClearDD  *widget.Dropdown
	// The auto-clear values the settings carry (saved or about to be), which
	// guardAutoClear compares a change against.
	histAutoClearApplied config.AutoClear
	clipAutoClearApplied config.AutoClear
	clipLimitEd          *text.Editor
	trayLiveTog          *widget.Toggle
	launcherTog          *widget.Toggle
	launcherIdxTog       *widget.Toggle
	fsHiddenTog          *widget.Toggle
	fsSystemTog          *widget.Toggle
	fsPinyinTog          *widget.Toggle
	fsExcludeEd          *text.Editor
	launcherOpenBt       widget.Button
	idxInstallBt         widget.Button
	idxUninstallBt       widget.Button
	idxRefreshBt         widget.Button
	shortcutRegBt        widget.Button
	idxSummary           LauncherIndexSummary
	idxSummaryLoaded     bool

	// Appearance (previewed live)
	themeModes    []string
	themeSeg      *widget.SegmentedControl
	backdropModes []string
	backdropSeg   *widget.SegmentedControl
	accentTog     *widget.Toggle
	animModes     []string
	animSeg       *widget.SegmentedControl

	// Hotkeys
	hotkeys    []hotkeyRow
	liveOSWarn []string

	// Translate
	engineModes      []string
	engineDD         *widget.Dropdown
	langs            []translate.Lang
	targetDD         *widget.Dropdown
	customTargetEd   *text.Editor
	baiduID          *text.Editor
	baiduKey         *text.Editor
	applyKeyBt       widget.Button
	proxySeg         *widget.SegmentedControl
	proxyURL         *text.Editor
	testBt           widget.Button
	testStatus       string
	testErr          bool
	testing          bool
	googleTog        *widget.Toggle
	googleURL        *text.Editor
	googleTestBt     widget.Button
	googleTestStatus string
	googleTestErr    bool
	googleTesting    bool
	indexTog         *widget.Toggle
	indexURL         *text.Editor
	indexModel       *text.Editor
	indexTestBt      widget.Button
	indexTestStatus  string
	indexTestErr     bool
	indexTesting     bool

	// Capture, pin, long shot, desktop and recorder
	incCurTog     *widget.Toggle
	clampAnnTog   *widget.Toggle
	remToolTog    *widget.Toggle
	noWheelSzTog  *widget.Toggle
	pinRestTog    *widget.Toggle
	pinTaskTog    *widget.Toggle
	autoShrinkTog *widget.Toggle
	pinOCRSelTog  *widget.Toggle
	lsTrimTog     *widget.Toggle
	fbTog         *widget.Toggle
	fbDropModes   []string
	fbDropDD      *widget.Dropdown
	fbCenterModes []string
	fbCenterDD    *widget.Dropdown // what a click on the ball runs, or none: then it opens the wheel
	fbWheelEd     *fbWheelEditor   // the floating ball's tools, on previews of its wheels
	fbResetBt     widget.Button
	shotbarEd     *shotbarEditor // the screenshot toolbar's buttons, on a preview of it
	shotbarReset  widget.Button
	gmTog         *widget.Toggle
	mixNumTog     *widget.Toggle
	gamePauseTog  *widget.Toggle
	prtscTog      *widget.Toggle
	expMenuTog    *widget.Toggle
	saveFmtModes  []string
	saveFmtDD     *widget.Dropdown
	ocrModes        []string // config ocr.engine values, "" for auto
	ocrDD           *widget.Dropdown
	ocrDirEd        *text.Editor
	ocrDirBrowseBt  widget.Button
	ocrTestBt       widget.Button
	ocrStatus       OCRStatusSummary
	ocrStatusLoaded bool
	ocrProbeSeq     int
	ocrTesting      bool
	ocrTestOK       bool
	ocrTestErr      bool
	ocrTestMsg      string
	lsEntryModes  []string
	lsEntrySeg    *widget.SegmentedControl
	pinOrderModes []string
	pinOrderSeg   *widget.SegmentedControl
	pinZoomModes  []string
	pinZoomSeg    *widget.SegmentedControl
	ignoreProcEd  *text.Editor
	hwTestBt      widget.Button
	hwTestMsg     string
	hwTestOK      bool

	// AI providers and .sgconf migration
	aiProvModes []string
	aiProvDD    *widget.Dropdown
	aiBaseURL   *text.Editor
	aiModel     *text.Editor
	aiKey       *text.Editor
	aiAppID     *text.Editor
	aiAppSecret *text.Editor
	aiFetchBt   widget.Button
	aiFetchMsg  string
	aiFetchErr  bool
	aiModelsDD  *widget.Dropdown
	aiVisionTog *widget.Toggle
	aiEffort    []string // reasoning_effort value behind each aiEffortSeg segment
	aiEffortSeg *widget.SegmentedControl
	aiConcModes []int
	aiConcSeg   *widget.SegmentedControl
	expConfBt   widget.Button
	impConfBt   widget.Button
	mcpTog      *widget.Toggle
	mcpCopyBt   widget.Button
	// Per-group MCP tool permissions, shown while the server is on.
	mcpScreenTog *widget.Toggle
	mcpClipTog   *widget.Toggle
	mcpFilesTog  *widget.Toggle
	mcpTransTog  *widget.Toggle
	mcpPinTog    *widget.Toggle

	// S3-compatible cloud image upload
	s3Profiles   []config.CloudProfile
	s3Idx        int
	s3ProfDD     *widget.Dropdown
	s3AddBt      widget.Button
	s3CloneBt    widget.Button
	s3DelBt      widget.Button
	s3NameEd     *text.Editor
	s3EndpointEd *text.Editor
	s3RegionEd   *text.Editor
	s3BucketEd   *text.Editor
	s3AKEd       *text.Editor
	s3SKEd       *text.Editor
	s3PrefixEd   *text.Editor
	s3CDNEd      *text.Editor
	s3PathTog    *widget.Toggle
	s3FmtSeg     *widget.SegmentedControl
	s3TestBt     widget.Button
	s3TestMsg    string
	s3TestErr    bool
	s3Testing    bool

	// Image viewer and file associations
	viewerMultiTog     *widget.Toggle
	viewerFreePanTog   *widget.Toggle
	viewerFilmstripTog *widget.Toggle
	viewerWatchTog     *widget.Toggle
	viewerICCTog       *widget.Toggle
	viewerZoomModes    []string
	viewerZoomDD       *widget.Dropdown
	viewerWheelModes   []string
	viewerWheelSeg     *widget.SegmentedControl
	viewerCacheVals    []int
	viewerCacheDD      *widget.Dropdown
	viewerAssocBt      widget.Button
	viewerOpenBt       widget.Button
	viewerAssocCount   int // formats SnipGlyph is registered for
	viewerAssocDefault int // formats SnipGlyph opens now

	// Selection toolbar & mioclip.rules/v1 compatible offline rules
	selEnableTog        *widget.Toggle
	selAutoTog          *widget.Toggle
	selHoldTog          *widget.Toggle
	selHoldVals         []int
	selHoldSeg          *widget.SegmentedControl
	selClipFbTog        *widget.Toggle
	selOffsetVals       []int
	selOffsetSeg        *widget.SegmentedControl
	selBuiltinRulesTog  *widget.Toggle
	selSearchEd         *text.Editor
	selDisabledAppsEd   *text.Editor
	selPureUIAAppsEd    *text.Editor
	selWebsitesEd       *text.Editor
	selbarEd            *selbarEditor
	selResetBt          widget.Button
	selImportPackBt     widget.Button
	selGotoAIBt         widget.Button
	selBuiltinRuleCount int
	selPackViews        []SelectionRulePackView
	selPackDelBts       []widget.Button

	// Autosave and status (shown in the workspace status bar)
	pending           bool // a change waits for its autosave
	saveGen           int  // bumped to cancel a queued autosave
	statusText        string
	statusErr         bool
	statusGen         int
	nonDefaultCount   int
	shortcutCount     int
	savedClipLimit    int
	shortcutConflicts []config.ShortcutConflict

	// Layout rects (DIP)
	bounds      gfx.Rect
	contentRect gfx.Rect
}

func newSettingsPage(ws *Workspace) *settingsPage {
	tr := i18n.Current()
	th := theme.Current()

	p := &settingsPage{
		ws:       ws,
		nav:      widget.NewNavRail(settingsNavItems()),
		tabSlide: motion.NewFloatTween(0),
	}
	p.nav.Select(catGeneral, th)
	p.nav.OnSelect = p.selectCat
	p.searchEd = p.newSearchEditor()

	soon := func() { p.scheduleSave(settingsSaveSoon) }
	newTog := func(on bool) *widget.Toggle {
		t := widget.NewToggle(on)
		t.OnChange = func(bool) { soon() }
		return t
	}
	newEd := func(cfg text.Config) *text.Editor {
		cfg.OnChange = func(string) { p.scheduleSave(settingsSaveTyped) }
		cfg.OnSubmit = func(string) { p.flush() }
		return text.New(cfg)
	}
	newDD := func(items []string, sel int) *widget.Dropdown {
		d := widget.NewDropdown(items, sel)
		d.OnChange = func(int) { soon() }
		return d
	}
	newSeg := func(items []string) *widget.SegmentedControl {
		s := widget.NewSegmentedControl(items, 0)
		s.OnChange = func(int) { soon() }
		return s
	}
	setStatusFromErr := func(prefix string, err error, okMsg string) {
		if err != nil {
			p.setStatus(prefix+err.Error(), true)
		} else {
			p.setStatus(okMsg, false)
		}
	}

	// General
	p.langCodes = []i18n.Lang{i18n.Auto, i18n.ZhCN, i18n.En}
	p.langDD = newDD([]string{tr.LangAuto, tr.LangZhCN, tr.LangEn}, 0)
	p.startMinTog = newTog(false)
	p.autoTog = newTog(false)
	p.histTog = newTog(true)
	p.histAutoClearTog = newTog(false)
	p.histAutoClearDD = newDD(autoClearPolicyLabels(), 4)
	histAutoClearChanged := func() {
		p.guardAutoClear(p.histAutoClearTog, p.histAutoClearDD, &p.histAutoClearApplied, ws.opts.CountHistoryOlderThan,
			func(n int, keep string) string {
				if n < 0 {
					return i18n.Trf("将立即删除超过 %s 的识别与翻译历史，之后也会按此规则自动清理。此操作不可撤销。", keep)
				}
				return i18n.Trf("将立即删除 %d 条超过 %s 的识别与翻译历史，之后也会按此规则自动清理。此操作不可撤销。", n, keep)
			})
	}
	p.histAutoClearTog.OnChange = func(bool) { histAutoClearChanged() }
	p.histAutoClearDD.OnChange = func(int) { histAutoClearChanged() }
	p.clipTog = newTog(true)
	p.clipAutoClearTog = newTog(false)
	p.clipAutoClearDD = newDD(autoClearPolicyLabels(), 4)
	clipAutoClearChanged := func() {
		var count func(context.Context, time.Time) (int, error)
		if st := ws.opts.ClipStore; st != nil {
			count = st.CountOlderThan
		}
		p.guardAutoClear(p.clipAutoClearTog, p.clipAutoClearDD, &p.clipAutoClearApplied, count,
			func(n int, keep string) string {
				if n < 0 {
					return i18n.Trf("将立即删除超过 %s 未使用的未置顶剪贴板记录，之后也会按此规则自动清理。此操作不可撤销。", keep)
				}
				return i18n.Trf("将立即删除 %d 条超过 %s 未使用的未置顶剪贴板记录，之后也会按此规则自动清理。此操作不可撤销。", n, keep)
			})
	}
	p.clipAutoClearTog.OnChange = func(bool) { clipAutoClearChanged() }
	p.clipAutoClearDD.OnChange = func(int) { clipAutoClearChanged() }
	p.clipLimitEd = newEd(text.Config{Placeholder: strconv.Itoa(cliphist.DefaultLimit)})
	p.trayLiveTog = newTog(true)
	p.ecoQoSTog = newTog(false)
	p.storRefBt = widget.Button{Kind: widget.ButtonStandard, Icon: icons.Refresh, OnClick: func() {
		p.refreshStorageStats()
		ws.invalidate()
	}}
	p.storClrBt = widget.Button{Kind: widget.ButtonStandard, Icon: icons.Trash, OnClick: func() {
		if ws.opts.ClearTempCaches == nil {
			return
		}
		ws.confirm.Open(
			i18n.Tr("清理临时与恢复缓存"),
			i18n.Tr("将删除录屏临时文件与拼图恢复缓存，不影响已保存的贴图、剪贴板与历史记录。"),
			i18n.Tr("确认清理"),
			i18n.Current().SettingsCancel,
			true,
			func() {
				// A downloaded, verified update (or one downloading) is not a cache to throw away.
				keepUpdates := p.updDownloading || p.updStagedPath != ""
				go func() {
					_ = ws.opts.ClearTempCaches(keepUpdates)
					Post(func() {
						if ws.disposed {
							return
						}
						p.refreshStorageStats()
						p.setStatus(i18n.Tr("已清理缓存"), false)
						ws.invalidate()
					})
				}()
			},
			theme.Current(),
		)
		ws.invalidate()
	}}
	p.diagCopyBt = widget.Button{Kind: widget.ButtonStandard, Icon: icons.Copy, OnClick: func() {
		if ws.opts.CopyDiagnostics == nil {
			return
		}
		if err := ws.opts.CopyDiagnostics(); err == nil {
			p.diagMsg = i18n.Tr("已复制脱敏诊断包")
			p.setStatus(p.diagMsg, false)
			ws.invalidate()
		}
	}}
	p.autoUpdTog = newTog(false)
	p.updNotesBt = widget.Button{Kind: widget.ButtonStandard, Icon: icons.Document, OnClick: func() {
		p.openReleaseNotes()
	}}
	p.updCheckBt = widget.Button{Kind: widget.ButtonStandard, Icon: icons.Refresh, OnClick: func() {
		if ws.opts.CheckUpdate == nil || p.updBusy || p.updDownloading {
			return
		}
		p.updBusy = true
		p.updErr = false
		p.updStagedPath = ""
		p.updMsg = i18n.Tr("正在检查更新…")
		p.updCheckBt.Disabled = true
		ws.invalidate()
		go func() {
			ctx, cancel := context.WithTimeout(Context(), 20*time.Second)
			res, err := ws.opts.CheckUpdate(ctx)
			cancel()
			Post(func() {
				if ws.disposed {
					return
				}
				p.updBusy = false
				p.updCheckBt.Disabled = false
				if err != nil {
					p.updErr = true
					p.updMsg = i18n.Tr("检查更新失败: ") + err.Error()
				} else {
					cp := res
					p.updRes = &cp
					p.updErr = false
					if cp.HasUpdate {
						p.updMsg = i18n.Trf("发现新版本 %s", cp.LatestVersion)
					} else {
						p.updMsg = i18n.Trf("已是最新版本 (%s)", cp.LatestVersion)
					}
				}
				p.layoutControls()
				ws.invalidate()
			})
		}()
	}}
	p.updDlBt = widget.Button{Kind: widget.ButtonPrimary, Icon: icons.Save, OnClick: func() {
		if ws.opts.DownloadUpdate == nil || p.updRes == nil || p.updDownloading {
			return
		}
		resCopy := *p.updRes
		ctx, cancel := context.WithCancel(Context())
		p.updCancelFn = cancel
		p.updDownloading = true
		p.updErr = false
		p.updStagedPath = ""
		p.updMsg = i18n.Trf("正在下载 %s (%.0f%%)…", resCopy.LatestVersion, 0.0)
		p.layoutControls()
		ws.invalidate()
		go func() {
			var lastPct float64 = -1
			staged, err := ws.opts.DownloadUpdate(ctx, resCopy, func(done, total int64) {
				pct := 0.0
				if total > 0 {
					pct = float64(done) * 100.0 / float64(total)
				}
				if pct-lastPct >= 2 || pct >= 100 {
					lastPct = pct
					Post(func() {
						if ws.disposed || !p.updDownloading {
							return
						}
						p.updMsg = i18n.Trf("正在下载 %s (%.0f%%)…", resCopy.LatestVersion, pct)
						ws.invalidate()
					})
				}
			})
			cancel()
			Post(func() {
				if ws.disposed {
					return
				}
				p.updDownloading = false
				p.updCancelFn = nil
				if err != nil {
					p.updErr = true
					p.updMsg = i18n.Tr("下载失败: ") + err.Error()
				} else {
					p.updErr = false
					p.updStagedPath = staged
					p.updMsg = i18n.Tr("已校验 SHA256 · 点击重启并应用更新")
				}
				p.layoutControls()
				ws.invalidate()
			})
		}()
	}}
	p.updCancelBt = widget.Button{Kind: widget.ButtonStandard, Icon: icons.Close, OnClick: func() {
		if p.updCancelFn != nil {
			p.updCancelFn()
		}
	}}
	p.updApplyBt = widget.Button{Kind: widget.ButtonPrimary, Icon: icons.Refresh, OnClick: func() {
		if ws.opts.ApplyUpdate == nil || p.updStagedPath == "" {
			return
		}
		p.updMsg = i18n.Tr("正在应用更新并重启…")
		p.updErr = false
		ws.invalidate()
		var res updater.CheckResult
		if p.updRes != nil {
			res = *p.updRes
		}
		if err := ws.opts.ApplyUpdate(p.updStagedPath, res); err != nil {
			p.updErr = true
			p.updMsg = err.Error()
			ws.invalidate()
		}
	}}
	p.launcherTog = newTog(true)
	p.launcherIdxTog = newTog(true)
	p.fsHiddenTog = newTog(false)
	p.fsSystemTog = newTog(false)
	p.fsPinyinTog = newTog(true)
	p.fsExcludeEd = newEd(text.Config{Placeholder: `C:\Windows\WinSxS; D:\Temp`})

	p.launcherOpenBt = widget.Button{Kind: widget.ButtonStandard, OnClick: func() {
		if ws.opts.OnOpenLauncher != nil {
			ws.opts.OnOpenLauncher()
		}
	}}
	p.idxInstallBt = widget.Button{Kind: widget.ButtonPrimary, OnClick: func() {
		if ws.opts.OnInstallIndexService == nil {
			return
		}
		err := ws.opts.OnInstallIndexService()
		setStatusFromErr(i18n.Tr("启动安装失败："), err, i18n.Tr("请在弹出的系统确认窗口中确认操作…"))
		if err == nil {
			time.AfterFunc(1800*time.Millisecond, p.refreshIndexStatusAsync)
		}
	}}
	p.idxUninstallBt = widget.Button{Kind: widget.ButtonStandard, OnClick: func() {
		if ws.opts.OnUninstallIndexService == nil {
			return
		}
		err := ws.opts.OnUninstallIndexService()
		setStatusFromErr(i18n.Tr("卸载服务失败："), err, i18n.Tr("请在弹出的系统确认窗口中确认卸载…"))
		if err == nil {
			time.AfterFunc(1500*time.Millisecond, p.refreshIndexStatusAsync)
		}
	}}
	p.idxRefreshBt = widget.Button{Kind: widget.ButtonStandard, OnClick: p.refreshIndexStatusAsync}
	p.shortcutRegBt = widget.Button{Kind: widget.ButtonStandard, OnClick: func() {
		if ws.opts.OnOpenLauncherRegister != nil {
			ws.opts.OnOpenLauncherRegister()
		}
	}}

	// Appearance: preview at once, save shortly after.
	p.themeModes = []string{"auto", "light", "dark"}
	p.backdropModes = []string{"mica", "acrylic", "opaque"}
	p.animModes = []string{"auto", "on", "off"}
	p.themeSeg = newSeg(nil)
	p.backdropSeg = newSeg(nil)
	p.animSeg = newSeg(nil)
	p.accentTog = newTog(true)
	preview := func() {
		ApplyAppearance(p.currentAppearance())
		soon()
	}
	p.themeSeg.OnChange = func(int) { preview() }
	p.backdropSeg.OnChange = func(int) { preview() }
	p.animSeg.OnChange = func(int) { preview() }
	p.accentTog.OnChange = func(bool) { preview() }

	// Hotkeys, one per action of the tools catalog.
	p.liveOSWarn = make([]string, len(tools.Actions()))
	for rowIdx, act := range tools.Actions() {
		id := act.ID
		hb := widget.NewHotkeyBox("", tr.HotkeyUnset, tr.SettingsKeyHint)
		hb.OnRecord = func(on bool) {
			if on {
				for _, other := range p.hotkeys {
					if other.box != hb && other.box.Recording() {
						other.box.SetRecording(false, theme.Current())
					}
				}
			}
			if ws.win != nil {
				ws.win.SetIMEEnabled(!on)
			}
			if ws.opts.ListenKeys != nil {
				ws.opts.ListenKeys(on)
			}
		}
		hb.OnChange = func(val string) {
			p.staleHotkeyWarnings()
			if val != "" && ws.opts.ProbeHotkey != nil {
				p.liveOSWarn[rowIdx] = ws.opts.ProbeHotkey(val)
			} else {
				p.liveOSWarn[rowIdx] = ""
			}
			p.scheduleSave(0)
		}
		hb.OnReason = func(reason string) { p.setStatus(reason, reason != "") }
		testBt := widget.Button{Kind: widget.ButtonSubtle, Icon: icons.Play, Text: i18n.Tr("试调"), OnClick: func() {
			if ws.opts.TriggerHotkeyAction != nil {
				ws.opts.TriggerHotkeyAction(id)
			}
		}}
		p.hotkeys = append(p.hotkeys, hotkeyRow{id: id, icon: act.Icon(), box: hb, testBt: testBt})
	}

	// Translate
	p.engineModes = []string{"index", "google", "baidu", "ai"}
	p.engineDD = newDD(nil, 0)
	p.engineDD.OnChange = func(idx int) {
		th := theme.Current()
		switch pickMode(p.engineModes, idx) {
		case "google":
			if !p.googleTog.Checked {
				p.googleTog.SetChecked(true, th)
			}
		case "index":
			if !p.indexTog.Checked {
				p.indexTog.SetChecked(true, th)
			}
		}
		soon()
		ws.invalidate()
	}
	p.langs = translate.Targets
	p.targetDD = newDD(nil, 0)
	p.customTargetEd = newEd(text.Config{Placeholder: "fa"})
	p.targetDD.OnChange = func(idx int) {
		if idx == len(p.langs) {
			if ws.win != nil {
				p.customTargetEd.Focus(ws.win, true, theme.Current().ReducedMotion)
			}
			if strings.TrimSpace(p.customTargetEd.Text()) == "" {
				ws.invalidate()
				return // saved once a language code is typed
			}
		}
		soon()
	}
	p.baiduID = newEd(text.Config{Placeholder: "2024xxxxxxxx"})
	p.baiduKey = newEd(text.Config{Password: true, PasswordEye: true, Placeholder: "••••••••••••••••"})
	p.applyKeyBt = widget.Button{Kind: widget.ButtonHyperlink, OnClick: func() { openURL(baiduSignupURL) }}
	p.proxySeg = newSeg(nil)
	p.proxyURL = newEd(text.Config{Placeholder: "http://127.0.0.1:7890"})
	p.proxySeg.OnChange = func(i int) {
		if i == 2 {
			if ws.win != nil {
				p.proxyURL.Focus(ws.win, true, theme.Current().ReducedMotion)
			}
			if strings.TrimSpace(p.proxyURL.Text()) == "" {
				return // saved once an address is typed
			}
		}
		soon()
	}
	p.testBt = widget.Button{Kind: widget.ButtonStandard, OnClick: p.runTestBaidu}
	p.googleTog = newTog(false)
	p.googleURL = newEd(text.Config{Placeholder: translate.GoogleDefaultBaseURL})
	p.googleTestBt = widget.Button{Kind: widget.ButtonStandard, OnClick: p.runTestGoogle}
	p.indexTog = newTog(false)
	p.indexURL = newEd(text.Config{Placeholder: translate.IndexDefaultBaseURL})
	p.indexModel = newEd(text.Config{Placeholder: translate.IndexDefaultModel})
	p.indexTestBt = widget.Button{Kind: widget.ButtonStandard, OnClick: p.runTestIndex}

	// Capture, pin, long shot, desktop and recorder
	p.incCurTog = newTog(false)
	p.clampAnnTog = newTog(true)
	p.remToolTog = newTog(false)
	p.noWheelSzTog = newTog(false)
	p.pinRestTog = newTog(true)
	p.pinTaskTog = newTog(true)
	p.autoShrinkTog = newTog(true)
	p.pinOCRSelTog = newTog(true)
	p.lsTrimTog = newTog(true)
	p.fbTog = newTog(false)
	p.fbDropModes = []string{"pin", "editor", "stitch", "compress"}
	p.fbDropDD = newDD(nil, 0)
	p.fbCenterModes = floatball.CenterChoices()
	p.fbCenterDD = newDD(fbCenterLabels(p.fbCenterModes), 0)
	p.fbWheelEd = &fbWheelEditor{
		quick: func() string { return pickMode(p.fbCenterModes, p.fbCenterDD.Selected) },
		setQuick: func(id string) {
			p.fbCenterDD.Selected = max(0, slices.Index(p.fbCenterModes, id))
			soon()
			ws.invalidate()
		},
		onChange: func() {
			p.layoutControls()
			soon()
			ws.invalidate()
		},
		refuse: func(msg string) {
			p.setStatus(msg, true)
			ws.invalidate()
		},
		shortcut: func(id string) string {
			if ws.opts.FloatToolShortcut != nil {
				return ws.opts.FloatToolShortcut(id)
			}
			return ""
		},
	}
	p.fbWheelEd.setButtons(floatball.DefaultButtons())
	p.shotbarEd = &shotbarEditor{onChange: func() {
		p.layoutControls()
		soon()
		ws.invalidate()
	}}
	p.shotbarEd.setItems(shotbar.Default())
	p.shotbarReset = widget.Button{Kind: widget.ButtonLink, OnClick: func() { p.shotbarEd.apply(shotbar.Default()) }}
	p.fbResetBt = widget.Button{Kind: widget.ButtonLink, OnClick: func() { p.fbWheelEd.apply(floatball.DefaultButtons()) }}
	p.gmTog = newTog(true)
	p.mixNumTog = newTog(true)
	p.gamePauseTog = newTog(true)
	p.saveFmtModes = []string{"png", "jpg", "webp", "bmp", "tiff"}
	p.saveFmtDD = newDD(nil, 0)
	p.ocrModes = []string{"", "oneocr", "builtin"}
	p.ocrDD = newDD(nil, 0)
	p.ocrDD.OnChange = func(int) {
		p.clearOCRTestState()
		p.layoutControls()
		soon()
		p.refreshOCRStatusAsync()
		ws.invalidate()
	}
	p.ocrDirEd = text.New(text.Config{
		Placeholder: i18n.Tr("留空则自动检测 Windows 截图工具"),
		OnChange: func(string) {
			p.clearOCRTestState()
			p.scheduleSave(settingsSaveTyped)
		},
		OnSubmit: func(string) {
			p.flush()
			p.refreshOCRStatusAsync()
		},
	})
	p.ocrDirBrowseBt = widget.Button{Kind: widget.ButtonStandard, OnClick: func() {
		var owner uintptr
		if ws.win != nil {
			owner = ws.win.HWND()
		}
		dir, ok, err := save.ShowFolderPickerDialog(owner, strings.TrimSpace(p.ocrDirEd.Text()), i18n.Tr("选择 OneOCR 目录"))
		if err != nil {
			p.setStatus(err.Error(), true)
			return
		}
		if !ok || strings.TrimSpace(dir) == "" {
			return
		}
		p.clearOCRTestState()
		p.ocrDirEd.SetText(dir)
		p.layoutControls()
		soon()
		p.refreshOCRStatusAsync()
		ws.invalidate()
	}}
	p.ocrTestBt = widget.Button{Kind: widget.ButtonStandard, OnClick: p.runTestOCR}
	p.lsEntryModes = []string{"vertical", "horizontal", "manual"}
	p.lsEntrySeg = newSeg(nil)
	p.pinOrderModes = []string{"closed", "created"}
	p.pinOrderSeg = newSeg(nil)
	p.pinZoomModes = []string{"cursor", "center", "topleft"}
	p.pinZoomSeg = newSeg(nil)
	p.ignoreProcEd = newEd(text.Config{Placeholder: "keepass.exe, 1password.exe"})
	p.prtscTog = widget.NewToggle(false)
	p.prtscTog.OnChange = func(on bool) {
		if ws.opts.OnPrtScTakeover != nil {
			_ = ws.opts.OnPrtScTakeover(on)
		}
		soon()
	}
	p.expMenuTog = widget.NewToggle(false)
	p.expMenuTog.OnChange = func(on bool) {
		if ws.opts.OnExplorerMenu != nil {
			_ = ws.opts.OnExplorerMenu(on)
		}
		soon()
	}
	p.hwTestBt = widget.Button{Kind: widget.ButtonStandard, OnClick: func() {
		if ws.opts.OnTestHWAccel == nil || p.hwTestBt.Disabled {
			return
		}
		p.hwTestMsg = i18n.Tr("测试中...")
		p.hwTestOK = false
		p.hwTestBt.Disabled = true
		ws.invalidate()
		go func() {
			err := ws.opts.OnTestHWAccel()
			Post(func() {
				p.hwTestBt.Disabled = false
				p.hwTestOK = err == nil
				if err == nil {
					p.hwTestMsg = i18n.Tr("GPU 硬件加速可用")
				} else {
					p.hwTestMsg = i18n.Tr("将自动改用软件录屏")
				}
				ws.invalidate()
			})
		}()
	}}

	// AI providers and .sgconf migration
	p.aiProvModes = []string{"openai", "baidu", "youdao"}
	p.aiProvDD = newDD(nil, 0)
	p.aiBaseURL = newEd(text.Config{Placeholder: ai.DefaultBaseURL})
	p.aiModel = newEd(text.Config{Placeholder: ai.DefaultModel})
	p.aiKey = newEd(text.Config{Placeholder: i18n.Tr("API Key（本地服务可留空）"), Password: true, PasswordEye: true})
	p.aiAppID = newEd(text.Config{Placeholder: i18n.Tr("应用 App ID（有道智云 / 百度）")})
	p.aiAppSecret = newEd(text.Config{Placeholder: i18n.Tr("应用密钥 App Secret"), Password: true, PasswordEye: true})
	p.aiVisionTog = newTog(false)
	p.aiEffort = []string{ai.ReasoningNone, ai.ReasoningLow, ai.ReasoningMedium, ai.ReasoningHigh}
	p.aiEffortSeg = newSeg(nil)
	p.aiConcModes = []int{2, 4, 8, 12}
	p.aiConcSeg = newSeg(nil)
	p.aiModelsDD = newDD(nil, 0)
	p.aiModelsDD.OnChange = func(idx int) {
		if idx >= 0 && idx < len(p.aiModelsDD.Items) {
			p.aiModel.SetText(p.aiModelsDD.Items[idx])
			p.scheduleSave(0)
		}
	}
	p.aiFetchBt = widget.Button{Kind: widget.ButtonStandard, Icon: icons.Refresh, OnClick: func() {
		if ws.opts.FetchAIModels == nil || p.aiFetchBt.Disabled {
			return
		}
		p.aiFetchBt.Disabled = true
		p.aiFetchMsg = i18n.Tr("正在拉取模型列表…")
		p.aiFetchErr = false
		ws.invalidate()
		baseURL := strings.TrimSpace(p.aiBaseURL.Text())
		apiKey := strings.TrimSpace(p.aiKey.Text())
		curCfg, _ := p.collect()
		proxy := curCfg.Translate.Baidu.Proxy
		go func() {
			ctx, cancel := context.WithTimeout(Context(), 15*time.Second)
			models, err := ws.opts.FetchAIModels(ctx, baseURL, apiKey, proxy)
			cancel()
			Post(func() {
				if ws.disposed {
					return
				}
				p.aiFetchBt.Disabled = false
				if err != nil {
					p.aiFetchErr = true
					p.aiFetchMsg = i18n.Tr("拉取模型失败: ") + err.Error()
				} else {
					p.aiFetchErr = false
					p.aiFetchMsg = i18n.Trf("已获取 %d 个模型", len(models))
					p.aiModelsDD.Items = models
					p.aiModelsDD.Selected = max(0, slices.Index(models, strings.TrimSpace(p.aiModel.Text())))
					if len(models) > 0 && strings.TrimSpace(p.aiModel.Text()) == "" {
						p.aiModel.SetText(models[0])
						p.scheduleSave(0)
					}
				}
				p.layoutControls()
				ws.invalidate()
			})
		}()
	}}
	p.mcpTog = newTog(false)
	p.mcpScreenTog = newTog(true)
	p.mcpClipTog = newTog(true)
	p.mcpFilesTog = newTog(true)
	p.mcpTransTog = newTog(true)
	p.mcpPinTog = newTog(true)
	p.s3ProfDD = widget.NewDropdown(nil, 0)
	p.s3ProfDD.OnChange = func(idx int) {
		p.syncS3EditorsToProfile() // saves the edits to the profile being left; resets Selected
		if idx >= 0 && idx < len(p.s3Profiles) {
			p.s3Idx = idx
			p.rebuildS3Dropdown() // shows the profile now being edited
			p.loadS3EditorsFromProfile()
			soon()
		}
	}
	p.s3AddBt = widget.Button{Kind: widget.ButtonStandard, Icon: icons.Plus, Text: i18n.Tr("新增"), OnClick: func() {
		p.syncS3EditorsToProfile()
		np := config.CloudProfile{
			ID:         fmt.Sprintf("s3-%d", time.Now().UnixNano()),
			Name:       i18n.Trf("图床 %d", len(p.s3Profiles)+1),
			Region:     "auto",
			CopyFormat: "url",
		}
		p.s3Profiles = append(p.s3Profiles, np)
		p.s3Idx = len(p.s3Profiles) - 1
		p.rebuildS3Dropdown()
		p.loadS3EditorsFromProfile()
		soon()
	}}
	p.s3CloneBt = widget.Button{Kind: widget.ButtonStandard, Icon: icons.Copy, Text: i18n.Tr("克隆"), OnClick: func() {
		p.syncS3EditorsToProfile()
		if p.s3Idx < 0 || p.s3Idx >= len(p.s3Profiles) {
			return
		}
		cp := p.s3Profiles[p.s3Idx]
		cp.ID = fmt.Sprintf("s3-%d", time.Now().UnixNano())
		cp.Name = cp.Name + " " + i18n.Tr("副本")
		p.s3Profiles = append(p.s3Profiles, cp)
		p.s3Idx = len(p.s3Profiles) - 1
		p.rebuildS3Dropdown()
		p.loadS3EditorsFromProfile()
		soon()
	}}
	p.s3DelBt = widget.Button{Kind: widget.ButtonStandard, Icon: icons.Trash, Danger: true, Text: i18n.Tr("删除"), OnClick: func() {
		if p.s3Idx < 0 || p.s3Idx >= len(p.s3Profiles) {
			return
		}
		p.s3Profiles = append(p.s3Profiles[:p.s3Idx], p.s3Profiles[p.s3Idx+1:]...)
		if p.s3Idx >= len(p.s3Profiles) {
			p.s3Idx = max(0, len(p.s3Profiles)-1)
		}
		p.rebuildS3Dropdown()
		p.loadS3EditorsFromProfile()
		soon()
	}}
	p.s3NameEd = newEd(text.Config{Placeholder: "Cloudflare R2 / OSS / MinIO"})
	p.s3EndpointEd = newEd(text.Config{Placeholder: "https://<account>.r2.cloudflarestorage.com"})
	p.s3RegionEd = newEd(text.Config{Placeholder: "auto / us-east-1"})
	p.s3BucketEd = newEd(text.Config{Placeholder: "screenshots"})
	p.s3AKEd = newEd(text.Config{Placeholder: "Access Key ID"})
	p.s3SKEd = newEd(text.Config{Placeholder: "Secret Access Key", Password: true, PasswordEye: true})
	p.s3PrefixEd = newEd(text.Config{Placeholder: "snipglyph/"})
	p.s3CDNEd = newEd(text.Config{Placeholder: "https://cdn.example.com"})
	p.s3PathTog = newTog(false)
	p.s3FmtSeg = newSeg([]string{"URL", "Markdown"})
	p.s3TestBt = widget.Button{Kind: widget.ButtonStandard, Icon: icons.Check, Text: i18n.Tr("测试上传"), OnClick: func() {
		p.syncS3EditorsToProfile()
		if p.ws.opts.TestCloudProfile == nil || p.s3Idx < 0 || p.s3Idx >= len(p.s3Profiles) {
			return
		}
		prof := p.s3Profiles[p.s3Idx]
		proxy := ""
		if p.ws.opts.CurrentConfig != nil {
			proxy = p.ws.opts.CurrentConfig().Translate.Baidu.Proxy
		}
		p.s3Testing = true
		p.s3TestErr = false
		p.s3TestMsg = i18n.Tr("正在测试上传探针…")
		p.s3TestBt.Disabled = true
		p.ws.invalidate()
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			err := p.ws.opts.TestCloudProfile(ctx, prof, proxy)
			Post(func() {
				if p.ws.disposed {
					return
				}
				p.s3Testing = false
				p.s3TestBt.Disabled = false
				if err != nil {
					p.s3TestErr = true
					p.s3TestMsg = err.Error()
				} else {
					p.s3TestErr = false
					p.s3TestMsg = i18n.Tr("连接正常 · 已完成上传与清理探针")
				}
				p.ws.invalidate()
			})
		}()
	}}
	p.mcpCopyBt = widget.Button{Kind: widget.ButtonStandard, Icon: icons.Copy, Text: i18n.Tr("复制 MCP 配置")}
	p.mcpCopyBt.OnClick = func() {
		exe, _ := os.Executable()
		cfgJSON := mcpserver.ClientConfigJSON(exe)
		copyTextAsync(cfgJSON, func(err error) {
			Post(func() {
				if p.ws.disposed {
					return
				}
				if err != nil {
					p.setStatus(err.Error(), true)
				} else {
					p.setStatus(i18n.Tr("已复制零端口 MCP 客户端配置"), false)
				}
				p.ws.invalidate()
			})
		})
	}
	p.expConfBt = widget.Button{Kind: widget.ButtonStandard, OnClick: func() {
		p.flush()
		cfg, _ := p.collect()
		data, err := config.ExportSparseConfig(cfg)
		if err != nil {
			p.setStatus(err.Error(), true)
			return
		}
		if path, ok, _ := save.ShowClassicSaveDialog("", "snipglyph.sgconf"); ok {
			setStatusFromErr("", os.WriteFile(path, data, 0o644), i18n.Tr("配置已导出"))
		}
	}}
	p.impConfBt = widget.Button{Kind: widget.ButtonStandard, OnClick: func() {
		path, ok, _ := save.ShowOpenFileDialog("", i18n.Tr("导入 .sgconf 配置"), i18n.Tr("SnipGlyph 配置文件 (*.sgconf;*.json)"), "*.sgconf;*.json")
		if !ok || ws.opts.SaveSettings == nil {
			return
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			p.setStatus(err.Error(), true)
			return
		}
		merged, err := config.ImportSparseConfig(p.currentConfig(), raw)
		if err != nil {
			p.setStatus(err.Error(), true)
			return
		}
		p.cancelPending() // the imported file wins over unsaved edits
		if _, err := ws.opts.SaveSettings(merged, p.autoTog.Checked); err != nil {
			p.setStatus(fmt.Sprintf(i18n.Current().SettingsNotSaved, err.Error()), true)
			return
		}
		p.reloadFromConfig()
		p.setStatus(i18n.Tr("配置已导入并生效"), false)
	}}

	// Image viewer
	p.viewerMultiTog = newTog(false)
	p.viewerFreePanTog = newTog(true)
	p.viewerFilmstripTog = newTog(true)
	p.viewerWatchTog = newTog(true)
	p.viewerICCTog = newTog(true)
	p.viewerZoomModes = []string{"auto", "fit", "lock", "fill", "width", "height", "actual"}
	p.viewerZoomDD = newDD(nil, 0)
	p.viewerWheelModes = []string{"zoom", "nav"}
	p.viewerWheelSeg = newSeg(nil)
	p.viewerCacheVals = []int{128, 256, 512, 1024}
	p.viewerCacheDD = newDD([]string{"128 MB", "256 MB", "512 MB", "1024 MB"}, 1)
	p.viewerAssocBt = widget.Button{Kind: widget.ButtonStandard, OnClick: func() { ws.openViewerAssoc() }}
	p.viewerOpenBt = widget.Button{Kind: widget.ButtonStandard, OnClick: func() {
		if ws.opts.OnOpenViewerFiles != nil {
			ws.opts.OnOpenViewerFiles(nil)
		}
	}}

	p.initSelBarControls(newTog, newDD, newSeg, func(ph string) *text.Editor {
		ed := text.New(text.Config{
			Placeholder: ph,
			OnChange:    func(string) { p.scheduleSave(settingsSaveTyped) },
		})
		return ed
	})

	p.reloadLabels()
	p.reloadFromConfig()
	return p
}

func (p *settingsPage) currentConfig() config.Config {
	if p.ws.opts.CurrentConfig != nil {
		return p.ws.opts.CurrentConfig()
	}
	return config.Default()
}

func (p *settingsPage) refreshCachedStats(cfg config.Config) {
	p.nonDefaultCount = len(config.NonDefaultPaths(cfg))
	p.shortcutCount = len(cfg.Launcher.Shortcuts)
	p.savedClipLimit = cfg.Clipboard.Limit
	if p.savedClipLimit <= 0 {
		p.savedClipLimit = cliphist.DefaultLimit
	}
	p.shortcutConflicts = config.DetectShortcutConflicts(cfg.Suite.EffectiveBuiltInShortcuts())
	p.refreshViewerAssoc()
}

func (p *settingsPage) refreshViewerAssoc() {
	if p.ws != nil && p.ws.opts.ViewerAssocStatus != nil {
		p.viewerAssocCount, p.viewerAssocDefault = p.ws.opts.ViewerAssocStatus()
	}
}

func (p *settingsPage) refreshIndexStatusAsync() {
	if p.ws == nil || p.ws.opts.LauncherIndexStatus == nil {
		return
	}
	fn := p.ws.opts.LauncherIndexStatus
	go func() {
		sum := fn()
		Post(func() {
			p.idxSummary = sum
			p.idxSummaryLoaded = true
			p.syncIndexServiceButton()
			if p.ws != nil {
				p.ws.invalidate()
			}
		})
	}()
}

func (p *settingsPage) syncIndexServiceButton() {
	if p.idxSummaryLoaded && p.idxSummary.ServiceOnline {
		p.idxInstallBt.Text = i18n.Tr("更新 / 重启服务")
		p.idxInstallBt.Kind = widget.ButtonStandard
		return
	}
	p.idxInstallBt.Text = i18n.Tr("安装索引服务")
	p.idxInstallBt.Kind = widget.ButtonPrimary
}

// reloadFromConfig shows the saved configuration, first saving any change still waiting.
func (p *settingsPage) reloadFromConfig() {
	p.staleHotkeyWarnings()
	p.flush()
	cfg := p.currentConfig()
	autoOn := false
	if p.ws.opts.AutostartStatus != nil {
		autoOn = p.ws.opts.AutostartStatus()
	}
	p.cancelPending()
	p.statusText = ""
	p.statusErr = false
	p.refreshCachedStats(cfg)
	p.refreshOCRStatusAsync()

	instant := &theme.Theme{ReducedMotion: true}
	pickSeg := func(s *widget.SegmentedControl, modes []string, v string) {
		s.SetSelected(max(0, slices.Index(modes, strings.ToLower(v))), instant)
	}

	p.langDD.Selected = max(0, slices.Index(p.langCodes, i18n.Parse(cfg.Language)))
	p.startMinTog.SetChecked(cfg.StartMinimized, instant)
	p.autoTog.SetChecked(autoOn, instant)
	p.histTog.SetChecked(cfg.History.Enabled, instant)
	p.histAutoClearTog.SetChecked(cfg.History.AutoClear.Enabled, instant)
	p.histAutoClearDD.Selected = autoClearPolicyIndex(cfg.History.AutoClear.NormalizedPolicy())
	p.histAutoClearApplied = cfg.History.AutoClear
	p.clipTog.SetChecked(cfg.Clipboard.Enabled, instant)
	p.clipAutoClearTog.SetChecked(cfg.Clipboard.AutoClear.Enabled, instant)
	p.clipAutoClearDD.Selected = autoClearPolicyIndex(cfg.Clipboard.AutoClear.NormalizedPolicy())
	p.clipAutoClearApplied = cfg.Clipboard.AutoClear
	p.clipLimitEd.SetText(strconv.Itoa(p.savedClipLimit))
	p.trayLiveTog.SetChecked(cfg.Suite.TrayMin.LivePreview, instant)
	p.ecoQoSTog.SetChecked(cfg.Suite.EcoQoS, instant)
	p.autoUpdTog.SetChecked(cfg.Suite.AutoCheckUpdates, instant)
	if p.updRes == nil && p.ws != nil && p.ws.opts.CachedUpdate != nil {
		if cached := p.ws.opts.CachedUpdate(); cached != nil {
			cp := *cached
			p.updRes = &cp
			if cp.HasUpdate {
				p.updMsg = i18n.Trf("发现新版本 %s", cp.LatestVersion)
			}
		}
	}
	p.refreshStorageStats()
	p.launcherTog.SetChecked(cfg.Launcher.Enabled, instant)
	p.launcherIdxTog.SetChecked(cfg.Launcher.UseIndexService, instant)
	p.fsHiddenTog.SetChecked(cfg.Launcher.HideHidden, instant)
	p.fsSystemTog.SetChecked(cfg.Launcher.HideSystem, instant)
	p.fsPinyinTog.SetChecked(!cfg.Launcher.DisablePinyin, instant)
	p.fsExcludeEd.SetText(strings.Join(cfg.Launcher.ExcludeFolders, "; "))
	p.refreshIndexStatusAsync()

	pickSeg(p.themeSeg, p.themeModes, cfg.Appearance.Theme)
	pickSeg(p.backdropSeg, p.backdropModes, cfg.Appearance.Backdrop)
	pickSeg(p.animSeg, p.animModes, cfg.Appearance.Animations)
	p.accentTog.SetChecked(cfg.Appearance.Accent != "default", instant)

	for i, hk := range p.hotkeys {
		hk.box.Value = *cfg.Hotkeys.Field(hk.id)
		p.liveOSWarn[i] = ""
	}

	engID := strings.ToLower(strings.TrimSpace(cfg.Translate.Engine))
	if engID == "youdao" {
		engID = "ai"
	}
	p.engineDD.Selected = max(0, slices.Index(p.engineModes, engID))
	tl := translate.Lang(strings.TrimSpace(cfg.Translate.TargetLang))
	if idx := slices.Index(p.langs, tl); idx >= 0 {
		p.targetDD.Selected = idx
		p.customTargetEd.SetText("")
	} else if tl != "" {
		p.targetDD.Selected = len(p.langs)
		p.customTargetEd.SetText(string(tl))
	} else {
		p.targetDD.Selected = 0
		p.customTargetEd.SetText("")
	}
	p.baiduID.SetText(cfg.Translate.Baidu.AppID)
	p.baiduKey.SetText(string(cfg.Translate.Baidu.Key))
	proxyIdx, customURL := 0, ""
	switch cfg.Translate.Baidu.Proxy {
	case "":
	case "direct":
		proxyIdx = 1
	default:
		proxyIdx = 2
		customURL = cfg.Translate.Baidu.Proxy
	}
	p.proxySeg.SetSelected(proxyIdx, instant)
	p.proxyURL.SetText(customURL)
	p.googleTog.SetChecked(cfg.Translate.Google.Enabled, instant)
	p.googleURL.SetText(cfg.Translate.Google.BaseURL)
	p.indexTog.SetChecked(cfg.Translate.Index.Enabled, instant)
	p.indexURL.SetText(cfg.Translate.Index.BaseURL)
	p.indexModel.SetText(cfg.Translate.Index.Model)

	p.incCurTog.SetChecked(cfg.Suite.Capture.IncludeCursor, instant)
	p.clampAnnTog.SetChecked(cfg.Suite.Capture.ClampAnnotToSelection, instant)
	p.remToolTog.SetChecked(cfg.Suite.Capture.RememberAnnotTool, instant)
	p.noWheelSzTog.SetChecked(cfg.Suite.Capture.DisableWheelToolResize, instant)
	p.pinRestTog.SetChecked(cfg.Suite.Pin.RestoreOnStartup, instant)
	p.pinTaskTog.SetChecked(cfg.Suite.Pin.UnpinnedShowsTaskbar, instant)
	p.autoShrinkTog.SetChecked(cfg.Suite.Pin.AutoShrinkOversized, instant)
	p.pinOCRSelTog.SetChecked(cfg.Suite.Pin.OCRSelectMode != "off", instant)
	p.lsTrimTog.SetChecked(cfg.Suite.LongShot.AutoTrim, instant)
	p.fbTog.SetChecked(cfg.Suite.FloatBall.Enabled, instant)
	p.fbDropDD.Selected = max(0, slices.Index(p.fbDropModes, cfg.Suite.FloatBall.EffectiveDropAction()))
	p.fbCenterDD.Selected = max(0, slices.Index(p.fbCenterModes, cfg.Suite.FloatBall.QuickAction()))
	p.shotbarEd.setItems(shotbar.Normalize(cfg.Suite.Capture.Toolbar))
	p.fbWheelEd.setButtons(floatball.NormalizeButtons(cfg.Suite.FloatBall.Buttons))
	p.gmTog.SetChecked(cfg.Suite.GlobalMouse.Enabled, instant)
	p.mixNumTog.SetChecked(cfg.Suite.MixNumpad, instant)
	p.gamePauseTog.SetChecked(cfg.Suite.PauseInFullscreenGame, instant)
	p.prtscTog.SetChecked(cfg.Suite.PrtScTakeover, instant)
	p.expMenuTog.SetChecked(cfg.Suite.ExplorerContextMenu, instant)
	p.saveFmtDD.Selected = max(0, slices.Index(p.saveFmtModes, strings.ToLower(cfg.Suite.Save.DefaultFormat)))
	p.ocrDD.Selected = max(0, slices.Index(p.ocrModes, strings.ToLower(strings.TrimSpace(cfg.OCR.Engine))))
	p.ocrDirEd.SetText(cfg.OCR.Dir)
	p.clearOCRTestState()
	p.refreshOCRStatusAsync()
	pickSeg(p.lsEntrySeg, p.lsEntryModes, cfg.Suite.LongShot.EntryBehavior)
	pickSeg(p.pinOrderSeg, p.pinOrderModes, cfg.Suite.Pin.RestoreOrder)
	pickSeg(p.pinZoomSeg, p.pinZoomModes, cfg.Suite.Pin.ZoomAnchor)
	p.ignoreProcEd.SetText(strings.Join(cfg.Suite.ProcessIgnoreList, ", "))
	p.aiProvDD.Selected = max(0, slices.Index(p.aiProvModes, cfg.Suite.AI.Provider))
	p.aiBaseURL.SetText(cfg.Suite.AI.BaseURL)
	p.aiModel.SetText(cfg.Suite.AI.Model)
	p.aiKey.SetText(string(cfg.Suite.AI.APIKey))
	p.aiAppID.SetText(cfg.Suite.AI.AppID)
	p.aiAppSecret.SetText(string(cfg.Suite.AI.AppSecret))
	p.aiVisionTog.SetChecked(cfg.Suite.AI.Vision, instant)
	p.aiEffortSeg.Selected = 1
	effort := ai.NormalizeReasoningEffort(cfg.Suite.AI.ReasoningEffort)
	for i, v := range p.aiEffort {
		if v == effort {
			p.aiEffortSeg.Selected = i
		}
	}
	concIdx := 1
	for i, v := range p.aiConcModes {
		if v == cfg.Suite.AI.MaxConcurrency {
			concIdx = i
			break
		}
	}
	p.aiConcSeg.Selected = concIdx
	p.mcpTog.SetChecked(cfg.Suite.MCP.Enabled, instant)
	p.mcpScreenTog.SetChecked(cfg.Suite.MCP.AllowScreen, instant)
	p.mcpClipTog.SetChecked(cfg.Suite.MCP.AllowClipboard, instant)
	p.mcpFilesTog.SetChecked(cfg.Suite.MCP.AllowFiles, instant)
	p.mcpTransTog.SetChecked(cfg.Suite.MCP.AllowTranslate, instant)
	p.mcpPinTog.SetChecked(cfg.Suite.MCP.AllowPin, instant)
	p.s3Profiles = append([]config.CloudProfile(nil), cfg.Suite.Cloud.Profiles...)
	p.s3Idx = 0
	for i, pr := range p.s3Profiles {
		if pr.ID != "" && pr.ID == cfg.Suite.Cloud.DefaultProfileID {
			p.s3Idx = i
			break
		}
	}
	p.rebuildS3Dropdown()
	p.loadS3EditorsFromProfile()

	p.viewerMultiTog.SetChecked(cfg.Suite.Viewer.MultiWindow, instant)
	p.viewerFreePanTog.SetChecked(cfg.Suite.Viewer.FreePan, instant)
	p.viewerFilmstripTog.SetChecked(cfg.Suite.Viewer.ShowFilmstrip, instant)
	p.viewerWatchTog.SetChecked(cfg.Suite.Viewer.WatchDirectory, instant)
	p.viewerICCTog.SetChecked(cfg.Suite.Viewer.ColorManagement, instant)
	p.viewerZoomDD.Selected = max(0, slices.Index(p.viewerZoomModes, strings.ToLower(cfg.Suite.Viewer.DefaultZoomMode)))
	pickSeg(p.viewerWheelSeg, p.viewerWheelModes, cfg.Suite.Viewer.WheelAction)
	cacheIdx := slices.Index(p.viewerCacheVals, cfg.Suite.Viewer.CacheMemoryMB)
	if cacheIdx < 0 {
		cacheIdx = 1
	}
	p.viewerCacheDD.Selected = cacheIdx
	p.loadSelBarFromConfig(cfg, instant)
}

func (p *settingsPage) reloadLabels() {
	p.staleHotkeyWarnings()
	tr := i18n.Current()
	p.nav.Items = settingsNavItems()
	p.searchEd.SetPlaceholder(i18n.Tr("搜索设置"))

	p.langDD.Items = []string{tr.LangAuto, tr.LangZhCN, tr.LangEn}
	p.themeSeg.Items = []string{tr.ThemeAuto, tr.ThemeLight, tr.ThemeDark}
	p.backdropSeg.Items = []string{tr.BackdropMica, tr.BackdropAcrylic, tr.BackdropOpaque}
	p.animSeg.Items = []string{tr.AnimAuto, tr.AnimOn, tr.AnimOff}
	p.proxySeg.Items = []string{tr.ProxySystem, tr.ProxyDirect, tr.ProxyCustom}
	p.engineDD.Items = []string{"Index-Translate", i18n.Tr("Google 翻译"), tr.BaiduName, i18n.Tr("AI 服务")}
	langNames := make([]string, len(p.langs)+1)
	for i, l := range p.langs {
		langNames[i] = l.Name()
	}
	langNames[len(p.langs)] = i18n.Tr("自定义语言代码…")
	p.targetDD.Items = langNames

	for i := range p.hotkeys {
		p.hotkeys[i].label = tools.Actions()[i].Label()
		p.hotkeys[i].box.EmptyLabel = tr.HotkeyUnset
		p.hotkeys[i].box.PromptLabel = tr.SettingsKeyHint
	}

	p.applyKeyBt.Text = tr.BaiduApplyKey
	p.testBt.Text = tr.SettingsTest
	p.googleTestBt.Text = tr.SettingsTest
	p.indexTestBt.Text = tr.SettingsTest
	p.saveFmtDD.Items = []string{i18n.Tr("PNG (无损)"), "JPG", "WebP", "BMP", "TIFF"}
	p.syncOCRDropdownItems()
	p.ocrDirEd.SetPlaceholder(i18n.Tr("留空则自动检测 Windows 截图工具"))
	p.ocrDirBrowseBt.Text = i18n.Tr("浏览…")
	p.ocrTestBt.Text = i18n.Tr("立即检测")
	p.fbDropDD.Items = []string{i18n.Tr("贴到屏幕"), i18n.Tr("标注编辑"), i18n.Tr("图片工作台"), i18n.Tr("图片压缩")}
	p.fbCenterDD.Items = fbCenterLabels(p.fbCenterModes)
	p.fbResetBt.Text = i18n.Tr("恢复默认")
	p.shotbarReset.Text = i18n.Tr("恢复默认")
	p.lsEntrySeg.Items = []string{i18n.Tr("纵向滚动"), i18n.Tr("横向滚动"), i18n.Tr("手动拼接")}
	p.pinOrderSeg.Items = []string{i18n.Tr("按最近关闭"), i18n.Tr("按创建时间")}
	p.pinZoomSeg.Items = []string{i18n.Tr("鼠标指针"), i18n.Tr("窗口中心"), i18n.Tr("左上角")}
	p.hwTestBt.Text = i18n.Tr("立即检测")
	p.aiProvDD.Items = []string{i18n.Tr("OpenAI 兼容接口"), i18n.Tr("百度翻译"), i18n.Tr("有道智云")}
	p.aiFetchBt.Text = i18n.Tr("拉取模型")
	p.storRefBt.Text = i18n.Tr("刷新")
	p.storClrBt.Text = i18n.Tr("清理缓存")
	p.diagCopyBt.Text = i18n.Tr("复制诊断包")
	p.histAutoClearDD.Items = autoClearPolicyLabels()
	p.clipAutoClearDD.Items = autoClearPolicyLabels()
	p.updNotesBt.Text = i18n.Tr("更新内容")
	p.updCheckBt.Text = i18n.Tr("检查更新")
	p.updDlBt.Text = i18n.Tr("下载并校验")
	p.updCancelBt.Text = i18n.Tr("取消下载")
	p.updApplyBt.Text = i18n.Tr("重启并更新")
	p.aiConcSeg.Items = []string{"2", "4", "8", "12"}
	p.aiEffortSeg.Items = []string{"None", "Low", "Medium", "High"} // the API's own effort names, in every language
	for i := range p.hotkeys {
		p.hotkeys[i].testBt.Text = i18n.Tr("试调")
	}
	p.mcpCopyBt.Text = i18n.Tr("复制 MCP 配置")
	p.s3AddBt.Text = i18n.Tr("新增")
	p.s3CloneBt.Text = i18n.Tr("克隆")
	p.s3DelBt.Text = i18n.Tr("删除")
	p.s3TestBt.Text = i18n.Tr("测试上传")
	p.expConfBt.Text = i18n.Tr("导出 .sgconf")
	p.impConfBt.Text = i18n.Tr("导入 .sgconf")
	p.viewerZoomDD.Items = []string{
		i18n.Tr("自动适应"), i18n.Tr("适应窗口"), i18n.Tr("锁定缩放"),
		i18n.Tr("填充窗口"), i18n.Tr("适应宽度"), i18n.Tr("适应高度"), i18n.Tr("实际像素 1:1"),
	}
	p.viewerWheelSeg.Items = []string{i18n.Tr("缩放视图"), i18n.Tr("切换上下张")}
	p.viewerAssocBt.Text = i18n.Tr("管理文件关联…")
	p.viewerOpenBt.Text = i18n.Tr("打开看图器")
	p.launcherOpenBt.Text = i18n.Tr("打开启动器")
	p.syncIndexServiceButton()
	p.idxUninstallBt.Text = i18n.Tr("卸载服务")
	p.idxRefreshBt.Text = i18n.Tr("刷新状态")
	p.shortcutRegBt.Text = i18n.Tr("注册 / 管理快捷项")
	p.reloadSelBarLabels()
}

func (p *settingsPage) clearOCRTestState() {
	p.ocrTestMsg = ""
	p.ocrTestOK = false
	p.ocrTestErr = false
}

func (p *settingsPage) syncOCRDropdownItems() {
	if !p.ocrStatusLoaded {
		p.ocrDD.Items = []string{i18n.Tr("自动"), "OneOCR", i18n.Tr("内置引擎")}
		return
	}
	s := p.ocrStatus
	autoLabel := i18n.Tr("自动 (不可用)")
	switch {
	case s.OneOCRAvailable:
		autoLabel = i18n.Tr("自动 (OneOCR)")
	case s.BuiltinAvailable:
		autoLabel = i18n.Tr("自动 (内置引擎)")
	}
	oneLabel := i18n.Tr("OneOCR (未检测到)")
	if s.OneOCRAvailable {
		oneLabel = i18n.Tr("OneOCR (可用)")
	}
	builtinLabel := i18n.Tr("内置引擎 (不可用)")
	if s.BuiltinAvailable {
		builtinLabel = i18n.Tr("内置引擎 (可用)")
	}
	p.ocrDD.Items = []string{autoLabel, oneLabel, builtinLabel}
}

func (p *settingsPage) refreshOCRStatusAsync() {
	if p.ws == nil || p.ws.opts.ProbeOCR == nil {
		return
	}
	fn := p.ws.opts.ProbeOCR
	dir := strings.TrimSpace(p.ocrDirEd.Text())
	p.ocrProbeSeq++
	seq := p.ocrProbeSeq
	go func() {
		sum := fn(dir)
		Post(func() {
			if p.ws == nil || p.ws.disposed || seq != p.ocrProbeSeq {
				return
			}
			p.ocrStatus = sum
			p.ocrStatusLoaded = true
			p.syncOCRDropdownItems()
			p.layoutControls()
			p.ws.invalidate()
		})
	}()
}

func (p *settingsPage) runTestOCR() {
	if p.ocrTesting {
		return
	}
	if p.ws == nil || p.ws.opts.TestOCR == nil {
		p.refreshOCRStatusAsync()
		return
	}
	mode := pickMode(p.ocrModes, p.ocrDD.Selected)
	dir := strings.TrimSpace(p.ocrDirEd.Text())
	testFn := p.ws.opts.TestOCR
	p.ocrTesting = true
	p.ocrTestBt.Disabled = true
	p.ocrTestOK = false
	p.ocrTestErr = false
	p.ocrTestMsg = i18n.Tr("正在检测所选 OCR 引擎…")
	p.ws.invalidate()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		builtin, ver, elapsed, err := testFn(ctx, mode, dir)
		Post(func() {
			if p.ws == nil || p.ws.disposed {
				return
			}
			p.ocrTesting = false
			p.ocrTestBt.Disabled = false
			if err != nil {
				p.ocrTestOK = false
				p.ocrTestErr = true
				p.ocrTestMsg = i18n.Trf("检测失败：%s", err.Error())
			} else {
				p.ocrTestOK = true
				p.ocrTestErr = false
				if builtin {
					p.ocrTestMsg = i18n.Trf("检测通过：内置引擎 %s (%d ms)", ver, elapsed.Milliseconds())
				} else {
					p.ocrTestMsg = i18n.Trf("检测通过：OneOCR %s (%d ms)", ver, elapsed.Milliseconds())
				}
			}
			p.refreshOCRStatusAsync()
			p.layoutControls()
			p.ws.invalidate()
		})
	}()
}

func oneOCRSourceLabel(s OCRStatusSummary) string {
	switch s.OneOCRSource {
	case "local":
		return i18n.Tr("程序目录")
	case "custom":
		return i18n.Tr("自定义目录")
	default:
		if s.OneOCRVersion != "" {
			return i18n.Tr("Windows 截图工具") + " " + s.OneOCRVersion
		}
		return i18n.Tr("Windows 截图工具")
	}
}

func oneOCRDisplayVersion(s OCRStatusSummary) string {
	switch s.OneOCRSource {
	case "local":
		return i18n.Tr("程序目录")
	case "custom":
		return i18n.Tr("自定义目录")
	}
	if s.OneOCRVersion != "" {
		return s.OneOCRVersion
	}
	return i18n.Tr("Windows 截图工具")
}

// ocrEngineDesc names the engine the OCR worker is running, the auto-probed
// availability of the selected mode, or a static explanation before probing.
func (p *settingsPage) ocrEngineDesc() string {
	desc, _, _ := p.ocrEngineStatus(theme.Current().Palette)
	return desc
}

func (p *settingsPage) ocrEngineStatus(pal theme.Palette) (desc string, dot gfx.Color, warn bool) {
	if p.ocrTestMsg != "" {
		switch {
		case p.ocrTesting:
			return p.ocrTestMsg, pal.Ink3, false
		case p.ocrTestErr:
			return p.ocrTestMsg, pal.Danger, true
		default:
			return p.ocrTestMsg, pal.Success, false
		}
	}
	if p.ws != nil && p.ws.opts.OCREngine != nil {
		if builtin, ver := p.ws.opts.OCREngine(); ver != "" {
			if builtin {
				return i18n.Trf("正在使用内置引擎 %s", ver), pal.Success, false
			}
			return i18n.Trf("正在使用 Windows 截图工具的 OneOCR %s", ver), pal.Success, false
		}
	}
	mode := pickMode(p.ocrModes, p.ocrDD.Selected)
	if p.ocrStatusLoaded {
		s := p.ocrStatus
		if s.RunningVersion != "" {
			if s.RunningBuiltin {
				return i18n.Trf("正在使用内置引擎 %s", s.RunningVersion), pal.Success, false
			}
			return i18n.Trf("正在使用 Windows 截图工具的 OneOCR %s", s.RunningVersion), pal.Success, false
		}
		oneVer := oneOCRDisplayVersion(s)
		switch mode {
		case "oneocr":
			if s.OneOCRAvailable {
				return i18n.Trf("已检测到 OneOCR %s（可用）", oneVer), pal.Success, false
			}
			if s.OneOCRErr != "" {
				return s.OneOCRErr, pal.Danger, true
			}
			return i18n.Tr("未检测到 OneOCR；可切换为“自动”或“内置引擎”"), pal.Danger, true
		case "builtin":
			if s.BuiltinAvailable {
				return i18n.Trf("内置引擎 %s 可用，无需额外文件；比 OneOCR 慢，不识别韩文等", s.BuiltinVersion), pal.Success, false
			}
			return i18n.Tr("当前构建未包含内置 OCR 引擎"), pal.Danger, true
		default: // auto
			switch {
			case s.OneOCRAvailable && s.BuiltinAvailable:
				return i18n.Trf("已检测到 OneOCR %s 与内置引擎 %s，将优先使用 OneOCR", oneVer, s.BuiltinVersion), pal.Success, false
			case s.OneOCRAvailable:
				return i18n.Trf("已检测到 OneOCR %s（可用）", oneVer), pal.Success, false
			case s.BuiltinAvailable && strings.TrimSpace(p.ocrDirEd.Text()) != "":
				return i18n.Trf("自定义目录中的 OneOCR 不可用，已自动回退内置引擎 %s", s.BuiltinVersion), theme.Current().Hue(3), false
			case s.BuiltinAvailable:
				return i18n.Trf("未检测到 OneOCR，将自动使用内置引擎 %s", s.BuiltinVersion), pal.Success, false
			default:
				return i18n.Tr("未检测到可用 OCR 引擎，请安装 Windows 截图工具或指定 OneOCR 目录"), pal.Danger, true
			}
		}
	}
	switch mode {
	case "oneocr":
		return i18n.Tr("只用 Windows 截图工具的 OneOCR，找不到时报错"), gfx.Color{}, false
	case "builtin":
		return i18n.Tr("内置 PP-OCRv6，无需额外文件；比 OneOCR 慢，不识别韩文等"), gfx.Color{}, false
	}
	return i18n.Tr("优先使用 Windows 截图工具的 OneOCR，找不到时改用内置引擎"), gfx.Color{}, false
}

func (p *settingsPage) ocrDirRow(pal theme.Palette) settingRow {
	row := settingRow{
		icon:  icons.Folder,
		title: i18n.Tr("OneOCR 目录"),
		ed:    p.ocrDirEd,
		ctrlW: 240,
		btns:  []*widget.Button{&p.ocrDirBrowseBt},
	}
	dir := strings.TrimSpace(p.ocrDirEd.Text())
	if dir != "" {
		switch {
		case p.ocrStatusLoaded && !p.ocrStatus.OneOCRAvailable && p.ocrStatus.OneOCRErr != "":
			row.desc = p.ocrStatus.OneOCRErr
			row.dot = pal.Danger
			row.warn = true
		case p.ocrStatusLoaded && p.ocrStatus.OneOCRAvailable:
			row.desc = i18n.Tr("已从自定义目录检测到 OneOCR")
			row.dot = pal.Success
		default:
			row.desc = i18n.Tr("指定包含 oneocr.dll、onnxruntime.dll 与 oneocr.onemodel 的目录")
		}
		return row
	}
	switch {
	case p.ocrStatusLoaded && p.ocrStatus.OneOCRAvailable:
		row.desc = i18n.Trf("留空自动检测；当前已找到 OneOCR (%s)", oneOCRSourceLabel(p.ocrStatus))
		row.dot = pal.Success
	case p.ocrStatusLoaded:
		row.desc = i18n.Tr("留空则自动查找；未检测到系统 OneOCR，可手动指定目录")
	default:
		row.desc = i18n.Tr("可选：留空则自动查找 Windows 截图工具或程序目录下的 OneOCR")
	}
	return row
}

func pickMode(modes []string, i int) string {
	return modes[max(0, min(i, len(modes)-1))]
}

func (p *settingsPage) currentAppearance() config.Appearance {
	accent := "default"
	if p.accentTog.Checked {
		accent = "system"
	}
	return config.Appearance{
		Theme:      pickMode(p.themeModes, p.themeSeg.Selected),
		Backdrop:   pickMode(p.backdropModes, p.backdropSeg.Selected),
		Accent:     accent,
		Animations: pickMode(p.animModes, p.animSeg.Selected),
	}
}

// collect builds the configuration the form shows. A field that does not validate keeps
// its saved value and is reported in problems, so one half-typed field never blocks the
// rest of the form from saving.
func (p *settingsPage) collect() (config.Config, []string) {
	tr := i18n.Current()
	cfg := p.currentConfig()
	var problems []string
	cfg.Language = string(p.langCodes[max(0, min(p.langDD.Selected, len(p.langCodes)-1))])
	cfg.StartMinimized = p.startMinTog.Checked
	cfg.Appearance = p.currentAppearance()
	cfg.History.Enabled = p.histTog.Checked
	cfg.History.AutoClear = config.AutoClear{
		Enabled: p.histAutoClearTog.Checked,
		Policy:  pickAutoClearPolicy(p.histAutoClearDD.Selected),
	}
	cfg.Clipboard.Enabled = p.clipTog.Checked
	cfg.Clipboard.AutoClear = config.AutoClear{
		Enabled: p.clipAutoClearTog.Checked,
		Policy:  pickAutoClearPolicy(p.clipAutoClearDD.Selected),
	}
	if raw := strings.TrimSpace(p.clipLimitEd.Text()); raw == "" {
		cfg.Clipboard.Limit = cliphist.DefaultLimit
	} else if lim, err := strconv.Atoi(raw); err != nil || lim < 10 || lim > 1000000 {
		problems = append(problems, tr.SettingsClipboardLimitErr)
	} else {
		cfg.Clipboard.Limit = lim
	}
	cfg.Suite.TrayMin.LivePreview = p.trayLiveTog.Checked
	cfg.Suite.EcoQoS = p.ecoQoSTog.Checked
	cfg.Suite.AutoCheckUpdates = p.autoUpdTog.Checked
	cfg.Launcher.Enabled = p.launcherTog.Checked
	cfg.Launcher.UseIndexService = p.launcherIdxTog.Checked
	cfg.Launcher.HideHidden = p.fsHiddenTog.Checked
	cfg.Launcher.HideSystem = p.fsSystemTog.Checked
	cfg.Launcher.DisablePinyin = !p.fsPinyinTog.Checked
	cfg.Launcher.ExcludeFolders = parseFolderList(p.fsExcludeEd.Text())
	for _, hk := range p.hotkeys {
		*cfg.Hotkeys.Field(hk.id) = hk.box.Value
	}
	cfg.Translate.Engine = pickMode(p.engineModes, p.engineDD.Selected)
	if p.targetDD.Selected == len(p.langs) {
		if code := strings.TrimSpace(p.customTargetEd.Text()); code != "" {
			cfg.Translate.TargetLang = code
		} else {
			problems = append(problems, i18n.Tr("请输入自定义目标语言代码，例如 fa"))
		}
	} else if p.targetDD.Selected >= 0 && p.targetDD.Selected < len(p.langs) {
		cfg.Translate.TargetLang = string(p.langs[p.targetDD.Selected])
	}
	b := &cfg.Translate.Baidu
	if id, key := strings.TrimSpace(p.baiduID.Text()), strings.TrimSpace(p.baiduKey.Text()); (id == "") != (key == "") {
		problems = append(problems, tr.SettingsNeedBothCreds)
	} else {
		b.AppID, b.Key = id, config.Secret(key)
	}
	switch p.proxySeg.Selected {
	case 0:
		b.Proxy = ""
	case 1:
		b.Proxy = "direct"
	case 2:
		if u := strings.TrimSpace(p.proxyURL.Text()); u != "" {
			b.Proxy = u
		} else {
			problems = append(problems, tr.SettingsNeedProxy)
		}
	}
	cfg.Translate.Google = config.GoogleTranslate{
		Enabled: p.googleTog.Checked,
		BaseURL: strings.TrimSpace(p.googleURL.Text()),
	}
	cfg.Translate.Index = config.IndexTranslate{
		Enabled: p.indexTog.Checked,
		BaseURL: strings.TrimSpace(p.indexURL.Text()),
		Model:   strings.TrimSpace(p.indexModel.Text()),
	}
	cfg.Suite.Capture.IncludeCursor = p.incCurTog.Checked
	cfg.Suite.Capture.ClampAnnotToSelection = p.clampAnnTog.Checked
	cfg.Suite.Capture.RememberAnnotTool = p.remToolTog.Checked
	cfg.Suite.Capture.DisableWheelToolResize = p.noWheelSzTog.Checked
	cfg.Suite.Pin.RestoreOnStartup = p.pinRestTog.Checked
	cfg.Suite.Pin.UnpinnedShowsTaskbar = p.pinTaskTog.Checked
	cfg.Suite.Pin.AutoShrinkOversized = p.autoShrinkTog.Checked
	if p.pinOCRSelTog.Checked {
		cfg.Suite.Pin.OCRSelectMode = "always"
	} else {
		cfg.Suite.Pin.OCRSelectMode = "off"
	}
	cfg.Suite.Pin.RestoreOrder = pickMode(p.pinOrderModes, p.pinOrderSeg.Selected)
	cfg.Suite.Pin.ZoomAnchor = pickMode(p.pinZoomModes, p.pinZoomSeg.Selected)
	cfg.Suite.LongShot.AutoTrim = p.lsTrimTog.Checked
	cfg.Suite.LongShot.EntryBehavior = pickMode(p.lsEntryModes, p.lsEntrySeg.Selected)
	cfg.Suite.Save.DefaultFormat = pickMode(p.saveFmtModes, p.saveFmtDD.Selected)
	cfg.OCR.Engine = pickMode(p.ocrModes, p.ocrDD.Selected)
	cfg.OCR.Dir = strings.TrimSpace(p.ocrDirEd.Text())
	cfg.Suite.FloatBall.Enabled = p.fbTog.Checked
	cfg.Suite.FloatBall.PermanentlyClosed = !p.fbTog.Checked
	cfg.Suite.FloatBall.DropAction = pickMode(p.fbDropModes, p.fbDropDD.Selected)
	cfg.Suite.FloatBall.CenterAction = pickMode(p.fbCenterModes, p.fbCenterDD.Selected)
	cfg.Suite.Capture.Toolbar = slices.Clone(p.shotbarEd.items)
	cfg.Suite.FloatBall.Buttons = slices.Clone(p.fbWheelEd.buttons)
	cfg.Suite.GlobalMouse.Enabled = p.gmTog.Checked
	cfg.Suite.GlobalMouse.PauseInFullscreenGame = p.gamePauseTog.Checked
	cfg.Suite.MixNumpad = p.mixNumTog.Checked
	cfg.Suite.PauseInFullscreenGame = p.gamePauseTog.Checked
	cfg.Suite.PrtScTakeover = p.prtscTog.Checked
	cfg.Suite.ExplorerContextMenu = p.expMenuTog.Checked
	var ignoreList []string
	for _, part := range strings.Split(p.ignoreProcEd.Text(), ",") {
		if s := strings.TrimSpace(part); s != "" {
			ignoreList = append(ignoreList, s)
		}
	}
	cfg.Suite.ProcessIgnoreList = ignoreList
	cfg.Suite.AI.Provider = pickMode(p.aiProvModes, p.aiProvDD.Selected)
	cfg.Suite.AI.BaseURL = strings.TrimSpace(p.aiBaseURL.Text())
	cfg.Suite.AI.Model = strings.TrimSpace(p.aiModel.Text())
	cfg.Suite.AI.APIKey = config.Secret(strings.TrimSpace(p.aiKey.Text()))
	cfg.Suite.AI.AppID = strings.TrimSpace(p.aiAppID.Text())
	cfg.Suite.AI.AppSecret = config.Secret(strings.TrimSpace(p.aiAppSecret.Text()))
	cfg.Suite.AI.Vision = p.aiVisionTog.Checked
	if i := p.aiEffortSeg.Selected; i >= 0 && i < len(p.aiEffort) {
		cfg.Suite.AI.ReasoningEffort = p.aiEffort[i]
	}
	if p.aiConcSeg.Selected >= 0 && p.aiConcSeg.Selected < len(p.aiConcModes) {
		cfg.Suite.AI.MaxConcurrency = p.aiConcModes[p.aiConcSeg.Selected]
	}
	cfg.Suite.MCP.Enabled = p.mcpTog.Checked
	cfg.Suite.MCP.AllowScreen = p.mcpScreenTog.Checked
	cfg.Suite.MCP.AllowClipboard = p.mcpClipTog.Checked
	cfg.Suite.MCP.AllowFiles = p.mcpFilesTog.Checked
	cfg.Suite.MCP.AllowTranslate = p.mcpTransTog.Checked
	cfg.Suite.MCP.AllowPin = p.mcpPinTog.Checked
	p.syncS3EditorsToProfile()
	cfg.Suite.Cloud.Profiles = append([]config.CloudProfile(nil), p.s3Profiles...)
	if p.s3Idx >= 0 && p.s3Idx < len(p.s3Profiles) {
		cfg.Suite.Cloud.DefaultProfileID = p.s3Profiles[p.s3Idx].ID
	} else {
		cfg.Suite.Cloud.DefaultProfileID = ""
	}
	cfg.Suite.Viewer.MultiWindow = p.viewerMultiTog.Checked
	cfg.Suite.Viewer.FreePan = p.viewerFreePanTog.Checked
	cfg.Suite.Viewer.ShowFilmstrip = p.viewerFilmstripTog.Checked
	cfg.Suite.Viewer.WatchDirectory = p.viewerWatchTog.Checked
	cfg.Suite.Viewer.ColorManagement = p.viewerICCTog.Checked
	cfg.Suite.Viewer.DefaultZoomMode = pickMode(p.viewerZoomModes, p.viewerZoomDD.Selected)
	cfg.Suite.Viewer.WheelAction = pickMode(p.viewerWheelModes, p.viewerWheelSeg.Selected)
	cfg.Suite.Viewer.CacheMemoryMB = p.viewerCacheVals[max(0, min(p.viewerCacheDD.Selected, len(p.viewerCacheVals)-1))]
	p.collectSelBarConfig(&cfg)
	return cfg, problems
}

// scheduleSave saves the form after d unless another change comes first.
func (p *settingsPage) scheduleSave(d time.Duration) {
	p.pending = true
	p.saveGen++
	gen := p.saveGen
	time.AfterFunc(d, func() {
		Post(func() {
			if !p.ws.disposed && p.pending && gen == p.saveGen {
				p.save()
			}
		})
	})
}

// flush saves a change still waiting for its autosave.
func (p *settingsPage) flush() {
	if p.pending {
		p.save()
	}
}

func (p *settingsPage) cancelPending() {
	p.pending = false
	p.saveGen++
}

// setStatus shows msg in the status bar. Confirmations fade back to the hint after a few
// seconds; errors stay until the next change.
func (p *settingsPage) setStatus(msg string, isErr bool) {
	p.statusText = msg
	p.statusErr = isErr
	p.statusGen++
	gen := p.statusGen
	if !isErr && msg != "" {
		time.AfterFunc(settingsStatusTTL, func() {
			Post(func() {
				if gen == p.statusGen && !p.ws.disposed {
					p.statusText = ""
					p.ws.invalidate()
				}
			})
		})
	}
	p.ws.invalidate()
}

func (p *settingsPage) save() {
	tr := i18n.Current()
	p.cancelPending()
	cfg, problems := p.collect()
	var saveProblems []string
	if p.ws.opts.SaveSettings != nil {
		var err error
		saveProblems, err = p.ws.opts.SaveSettings(cfg, p.autoTog.Checked)
		if err != nil {
			p.setStatus(fmt.Sprintf(tr.SettingsNotSaved, err.Error()), true)
			return
		}
		for i := range p.liveOSWarn {
			p.liveOSWarn[i] = ""
		}
		p.staleHotkeyWarnings() // the keys are registered anew
		p.ws.SyncRecording(cfg.Clipboard.Enabled, cfg.History.Enabled)
		if p.ws.clipP != nil {
			p.ws.clipP.reload(p.ws.clipP.detailID)
		}
		if p.ws.trayP != nil {
			p.ws.trayP.syncLiveToggle(cfg.Suite.TrayMin.LivePreview)
		}
		p.ws.transP.syncEngines()
	}
	p.refreshCachedStats(cfg)
	p.refreshOCRStatusAsync()
	switch {
	case len(problems) > 0:
		p.setStatus(problems[0], true)
	case len(saveProblems) > 0:
		msg := fmt.Sprintf(tr.SettingsSavedWithProblems, strings.Join(saveProblems, "; "))
		p.setStatus(strings.ReplaceAll(msg, "\n", " "), true)
	default:
		p.setStatus(tr.SettingsSavedOK, false)
	}
}

func (p *settingsPage) runTestBaidu() {
	if p.testing || p.ws.opts.TestBaidu == nil {
		return
	}
	tr := i18n.Current()
	fail := func(msg string) {
		p.testStatus = msg
		p.testErr = true
		p.ws.invalidate()
	}
	// Test what is typed, even if it is not saved yet.
	b := p.currentConfig().Translate.Baidu
	b.AppID = strings.TrimSpace(p.baiduID.Text())
	b.Key = config.Secret(strings.TrimSpace(p.baiduKey.Text()))
	switch p.proxySeg.Selected {
	case 0:
		b.Proxy = ""
	case 1:
		b.Proxy = "direct"
	case 2:
		b.Proxy = strings.TrimSpace(p.proxyURL.Text())
		if b.Proxy == "" {
			fail(tr.SettingsNeedProxy)
			return
		}
	}
	if !b.Configured() {
		fail(tr.SettingsNeedCredsFirst)
		return
	}
	p.testing = true
	p.testBt.Disabled = true
	p.testStatus = tr.SettingsTesting
	p.testErr = false
	p.ws.invalidate()

	go func() {
		ctx, cancel := context.WithTimeout(Context(), 15*time.Second)
		got, err := p.ws.opts.TestBaidu(ctx, b)
		cancel()
		Post(func() {
			if p.ws.disposed {
				return
			}
			p.testing = false
			p.testBt.Disabled = false
			if err != nil {
				p.testStatus = fmt.Sprintf(i18n.Current().SettingsTestFailed, err.Error())
				p.testErr = true
			} else {
				p.testStatus = fmt.Sprintf(i18n.Current().SettingsTestOK, got)
				p.testErr = false
			}
			p.ws.invalidate()
		})
	}()
}

func (p *settingsPage) runTestGoogle() {
	if p.googleTesting || p.ws.opts.TestGoogle == nil {
		return
	}
	tr := i18n.Current()
	fail := func(msg string) {
		p.googleTestStatus = msg
		p.googleTestErr = true
		p.ws.invalidate()
	}
	g := config.GoogleTranslate{
		Enabled: true,
		BaseURL: strings.TrimSpace(p.googleURL.Text()),
	}
	var proxy string
	switch p.proxySeg.Selected {
	case 0:
		proxy = ""
	case 1:
		proxy = "direct"
	case 2:
		proxy = strings.TrimSpace(p.proxyURL.Text())
		if proxy == "" {
			fail(tr.SettingsNeedProxy)
			return
		}
	}
	var target translate.Lang
	if p.targetDD.Selected == len(p.langs) {
		target = translate.Lang(strings.TrimSpace(p.customTargetEd.Text()))
	} else if p.targetDD.Selected >= 0 && p.targetDD.Selected < len(p.langs) {
		target = p.langs[p.targetDD.Selected]
	}

	p.googleTesting = true
	p.googleTestBt.Disabled = true
	p.googleTestStatus = tr.SettingsTesting
	p.googleTestErr = false
	p.ws.invalidate()

	go func() {
		ctx, cancel := context.WithTimeout(Context(), 15*time.Second)
		got, err := p.ws.opts.TestGoogle(ctx, g, proxy, target)
		cancel()
		Post(func() {
			if p.ws.disposed {
				return
			}
			p.googleTesting = false
			p.googleTestBt.Disabled = false
			if err != nil {
				p.googleTestStatus = fmt.Sprintf(i18n.Current().SettingsTestFailed, err.Error())
				p.googleTestErr = true
			} else {
				p.googleTestStatus = fmt.Sprintf(i18n.Current().SettingsTestOK, got)
				p.googleTestErr = false
			}
			p.ws.invalidate()
		})
	}()
}

func (p *settingsPage) runTestIndex() {
	if p.indexTesting || p.ws.opts.TestIndex == nil {
		return
	}
	tr := i18n.Current()
	fail := func(msg string) {
		p.indexTestStatus = msg
		p.indexTestErr = true
		p.ws.invalidate()
	}
	idx := config.IndexTranslate{
		Enabled: true,
		BaseURL: strings.TrimSpace(p.indexURL.Text()),
		Model:   strings.TrimSpace(p.indexModel.Text()),
	}
	var proxy string
	switch p.proxySeg.Selected {
	case 0:
		proxy = ""
	case 1:
		proxy = "direct"
	case 2:
		proxy = strings.TrimSpace(p.proxyURL.Text())
		if proxy == "" {
			fail(tr.SettingsNeedProxy)
			return
		}
	}
	var target translate.Lang
	if p.targetDD.Selected == len(p.langs) {
		target = translate.Lang(strings.TrimSpace(p.customTargetEd.Text()))
	} else if p.targetDD.Selected >= 0 && p.targetDD.Selected < len(p.langs) {
		target = p.langs[p.targetDD.Selected]
	}

	p.indexTesting = true
	p.indexTestBt.Disabled = true
	p.indexTestStatus = tr.SettingsTesting
	p.indexTestErr = false
	p.ws.invalidate()

	go func() {
		ctx, cancel := context.WithTimeout(Context(), 15*time.Second)
		got, err := p.ws.opts.TestIndex(ctx, idx, proxy, target)
		cancel()
		Post(func() {
			if p.ws.disposed {
				return
			}
			p.indexTesting = false
			p.indexTestBt.Disabled = false
			if err != nil {
				p.indexTestStatus = fmt.Sprintf(i18n.Current().SettingsTestFailed, err.Error())
				p.indexTestErr = true
			} else {
				p.indexTestStatus = fmt.Sprintf(i18n.Current().SettingsTestOK, got)
				p.indexTestErr = false
			}
			p.ws.invalidate()
		})
	}()
}

func (p *settingsPage) allDropdowns() []*widget.Dropdown {
	return []*widget.Dropdown{p.langDD, p.histAutoClearDD, p.clipAutoClearDD, p.engineDD, p.targetDD, p.saveFmtDD, p.ocrDD, p.fbDropDD, p.fbCenterDD, p.aiProvDD, p.aiModelsDD, p.s3ProfDD, p.viewerZoomDD, p.viewerCacheDD}
}

// parseFolderList splits a `;`-separated folder list, dropping blanks and trailing
// separators (`C:\` keeps its root separator).
func parseFolderList(s string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ';' || r == '\n' || r == '\r' }) {
		f = strings.TrimSpace(strings.Trim(strings.TrimSpace(f), `"`))
		if len(f) > 3 {
			f = strings.TrimRight(f, `\/`)
		}
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}

func (p *settingsPage) allEditors() []*text.Editor {
	return []*text.Editor{
		p.clipLimitEd, p.fsExcludeEd, p.customTargetEd, p.baiduID, p.baiduKey, p.proxyURL, p.googleURL, p.indexURL, p.indexModel, p.ignoreProcEd, p.ocrDirEd,
		p.aiBaseURL, p.aiModel, p.aiKey, p.aiAppID, p.aiAppSecret,
		p.s3NameEd, p.s3EndpointEd, p.s3RegionEd, p.s3BucketEd, p.s3AKEd, p.s3SKEd, p.s3PrefixEd, p.s3CDNEd,
		p.selSearchEd, p.selDisabledAppsEd, p.selPureUIAAppsEd, p.selWebsitesEd,
		p.searchEd,
	}
}

func (p *settingsPage) blurEditors() {
	for _, ed := range p.allEditors() {
		if ed.Focused() {
			ed.Focus(p.ws.win, false, true)
		}
	}
}

func (p *settingsPage) closeAllDropdowns() {
	th := theme.Current()
	for _, dd := range p.allDropdowns() {
		dd.Close(th)
	}
}

func (p *settingsPage) stopAllHotkeyRec() {
	th := theme.Current()
	for _, hk := range p.hotkeys {
		if hk.box.Recording() {
			hk.box.SetRecording(false, th)
		}
	}
}

// dragEditors lists the page's editors whose items are dragged about.
func (p *settingsPage) dragEditors() []dragEditor {
	return []dragEditor{p.shotbarEd, p.fbWheelEd, p.selbarEd}
}

// resetDrags drops any drag or hover in the drag editors.
func (p *settingsPage) resetDrags() {
	for _, ed := range p.dragEditors() {
		ed.reset(p.ws.win)
	}
}

// leave runs when the page is hidden: it closes popups and saves what is still waiting.
func (p *settingsPage) leave() {
	p.resetDrags()
	p.closeAllDropdowns()
	p.stopAllHotkeyRec()
	p.focus.Clear()
	p.flush()
}

// moveFocus moves keyboard focus to the next (or previous) control of the active tab and
// scrolls its row into view.
func (p *settingsPage) moveFocus(back bool, th *theme.Theme, now time.Time) {
	items, rects := settingFocusables(p.rows)
	if ef, ok := p.focus.Current().(editorFocus); ok && ef.ed.Focused() {
		ef.ed.Focus(p.ws.win, false, th.ReducedMotion)
		p.flush()
	}
	next := p.focus.Move(items, back)
	if next == nil {
		return
	}
	if ef, ok := next.(editorFocus); ok {
		ef.ed.Focus(p.ws.win, true, th.ReducedMotion)
	}
	for i, it := range items {
		if it == next {
			// Content coordinates: rows start 6 DIP below the viewport top at offset 0.
			top := rects[i].Y - (p.contentRect.Y + 6 - p.scroller.Offset() + p.tabSlide.Value())
			p.scroller.EnsureVisible(top-8, top+rects[i].H+8, true, now, th.ReducedMotion)
			break
		}
	}
}

// focusAt moves focus quietly to the control under a click, or drops it.
func (p *settingsPage) focusAt(x, y float32) {
	items, _ := settingFocusables(p.rows)
	for _, it := range items {
		r, _ := it.FocusRect()
		if ef, ok := it.(editorFocus); ok {
			r = ef.ed.Bounds()
		}
		if r.Contains(x, y) {
			p.focus.SetQuiet(it)
			return
		}
	}
	p.focus.Clear()
}

func (p *settingsPage) close() {
	if p.updCancelFn != nil {
		p.updCancelFn()
		p.updCancelFn = nil
	}
	p.stopAllHotkeyRec()
	for _, ed := range p.allEditors() {
		ed.Close()
	}
}

func (p *settingsPage) statusSummary() (hint, count string, isErr bool) {
	hint = p.statusText
	if hint == "" {
		hint = i18n.Tr("更改会自动保存")
	}
	if p.nonDefaultCount > 0 {
		count = i18n.Trf("已修改 %d 项", p.nonDefaultCount)
	}
	return hint, count, p.statusErr && p.statusText != ""
}

func (p *settingsPage) layout(r gfx.Rect) {
	p.bounds = r
	p.contentRect = p.layoutNav(r)
	p.nav.SyncIndicatorBounds()
	p.layoutControls()
}

// layoutControls rebuilds the rows of the active tab and places them at the current
// scroll offset. Only these rows receive events, so controls of other tabs stay inert.
func (p *settingsPage) layoutControls() {
	if host.Device() == nil {
		return
	}
	p.rows = p.buildRows(p.rows[:0])
	p.placeControls()
}

// rowsTop is where the first row goes: the scroll offset and the category's slide move it.
func (p *settingsPage) rowsTop() float32 {
	return p.contentRect.Y + 6 - p.scroller.Offset() + p.tabSlide.Value()
}

// placeControls places the rows built last at the current scroll offset.
func (p *settingsPage) placeControls() {
	dev := host.Device()
	if dev == nil {
		return
	}
	r := p.contentRect
	x := r.X                               // flush with the page edge, like the other pages
	w := max(220, motion.ContentRect(r).W) // cards stop at the scrollbar gutter
	p.placedTop = p.rowsTop()
	h := placeSettingRows(p.rows, x, p.placedTop, w, dev, theme.Current())
	p.scroller.SetBounds(h+20, r.H)
}

// buildRows lists the rows of the active category.
func (p *settingsPage) buildRows(rows []settingRow) []settingRow {
	if p.query != "" {
		return p.searchRows(rows)
	}
	return p.catRows(rows, p.cat)
}

// catRows appends the rows of settings category cat to rows.
func (p *settingsPage) catRows(rows []settingRow, cat int) []settingRow {
	tr := i18n.Current()
	pal := theme.Current().Palette
	add := func(r settingRow) { rows = append(rows, r) }
	header := func(s string, btns ...*widget.Button) { rows = append(rows, settingRow{header: s, btns: btns}) }
	btns := func(b ...*widget.Button) []*widget.Button { return b }

	switch cat {
	case catGeneral:
		header(i18n.Tr("通用"))
		add(settingRow{icon: icons.Globe, title: tr.SettingsLanguage, desc: i18n.Tr("跟随系统，或指定界面显示的语言"), dd: p.langDD})
		add(settingRow{icon: icons.Minimize, title: i18n.Tr("启动时最小化到托盘"), desc: i18n.Tr("手动启动软件时不自动弹出主窗口，直接在托盘中静默运行"), tog: p.startMinTog})
		add(settingRow{icon: icons.Power, title: tr.SettingsAutostart, desc: i18n.Tr("登录 Windows 后在托盘中静默运行"), tog: p.autoTog})
		add(settingRow{icon: icons.Eye, title: tr.SettingsTrayLivePreview, desc: tr.SettingsTrayLivePreviewDesc, tog: p.trayLiveTog})
		add(settingRow{icon: icons.Sparkles, title: i18n.Tr("省电模式 (EcoQoS)"), desc: i18n.Tr("启用 Windows 11 效率模式并在后台适度回收工作集内存"), tog: p.ecoQoSTog})

		header(i18n.Tr("存储与诊断"))
		storText := p.storDesc
		if storText == "" {
			storText = i18n.Tr("本地数据占用")
		}
		add(settingRow{icon: icons.Database, title: i18n.Tr("本地数据占用"), desc: storText, btns: btns(&p.storRefBt, &p.storClrBt)})
		diagDesc := i18n.Tr("复制不含任何密钥与隐私内容的版本/配置摘要，便于排查问题")
		if p.diagMsg != "" {
			diagDesc = p.diagMsg
		}
		add(settingRow{icon: icons.Copy, title: i18n.Tr("脱敏诊断包"), desc: diagDesc, btns: btns(&p.diagCopyBt)})

		header(i18n.Tr("配置迁移"))
		add(settingRow{icon: icons.File, title: i18n.Tr("导入与导出配置"), desc: i18n.Trf("已修改 %d 项设置（导出不包含密钥）", p.nonDefaultCount), btns: btns(&p.impConfBt, &p.expConfBt)})

		header(i18n.Tr("软件更新"))
		ver := "dev"
		if p.ws != nil && strings.TrimSpace(p.ws.opts.AppVersion) != "" {
			ver = p.ws.opts.AppVersion
		}
		updRow := settingRow{icon: icons.Refresh, title: i18n.Trf("当前版本 %s", ver), desc: i18n.Tr("检查更新")}
		wn := p.currentWhatsNew()
		switch {
		case p.updMsg != "":
			updRow.desc = p.updMsg
		case wn != nil:
			updRow.desc = i18n.Trf("已更新至 %s · 可查看更新内容", wn.ToVersion)
		}
		switch {
		case p.updErr:
			updRow.dot = pal.Danger
		case p.updStagedPath != "":
			updRow.dot = pal.Success
		case p.updRes != nil && p.updRes.HasUpdate:
			updRow.dot = pal.Accent
		case p.updRes != nil && !p.updRes.HasUpdate:
			updRow.dot = pal.Success
		case wn != nil:
			updRow.dot = pal.Success
		default:
			updRow.dot = pal.Ink3
		}
		showNotes := p.hasReleaseNotes()
		switch {
		case p.updDownloading:
			if showNotes {
				updRow.btns = btns(&p.updNotesBt, &p.updCancelBt)
			} else {
				updRow.btns = btns(&p.updCancelBt)
			}
		case p.updStagedPath != "":
			if showNotes {
				updRow.btns = btns(&p.updNotesBt, &p.updApplyBt, &p.updCheckBt)
			} else {
				updRow.btns = btns(&p.updApplyBt, &p.updCheckBt)
			}
		case p.updRes != nil && p.updRes.HasUpdate && p.updRes.AssetURL != "":
			if showNotes {
				updRow.btns = btns(&p.updNotesBt, &p.updDlBt, &p.updCheckBt)
			} else {
				updRow.btns = btns(&p.updDlBt, &p.updCheckBt)
			}
		default:
			if showNotes {
				updRow.btns = btns(&p.updNotesBt, &p.updCheckBt)
			} else {
				updRow.btns = btns(&p.updCheckBt)
			}
		}
		add(updRow)
		add(settingRow{icon: icons.Sparkles, title: i18n.Tr("静默定期检查更新"), desc: i18n.Tr("启动后按需静默检查 GitHub Releases，仅在设置页提示，不弹打扰横幅"), tog: p.autoUpdTog})

	case catAppearance:
		header(i18n.Tr("外观"))
		add(settingRow{icon: icons.Palette, title: tr.SettingsTheme, desc: i18n.Tr("浅色、深色，或跟随 Windows 设置"), seg: p.themeSeg})
		add(settingRow{icon: icons.Monitor, title: tr.SettingsBackdrop, desc: i18n.Tr("主窗口与弹出面板的背景效果"), seg: p.backdropSeg})
		add(settingRow{icon: icons.EllipseFilled, title: tr.AccentSystem, desc: i18n.Tr("使用 Windows 个性化中的主题色；关闭则使用默认蓝色"), tog: p.accentTog})
		header(i18n.Tr("动效"))
		add(settingRow{icon: icons.Sparkles, title: tr.SettingsAnimations, desc: i18n.Tr("跟随系统时，遵从 Windows 的「动画效果」开关"), seg: p.animSeg})

	case catHotkeys:
		warns, n := p.hotkeyWarnings()
		add(settingRow{plain: tr.SettingsKeyHint})
		if n > 0 {
			add(settingRow{icon: icons.Warning, warn: true,
				title: i18n.Trf("检测到 %d 项快捷键冲突或被其他程序占用", n),
				desc:  i18n.Tr("点击标红的项重新录制，Backspace 可清除")})
		}
		groups := []struct {
			title   string
			actions []string
		}{
			{i18n.Tr("截图与识别"), []string{tools.ActInteractiveCapture, tools.ActCustomCapture, tools.ActCaptureAndCopy, tools.ActScreenshotOCR, tools.ActSilentOCR}},
			{i18n.Tr("翻译"), []string{tools.ActScreenshotTranslate, tools.ActSelectionTranslate, tools.ActInputTranslate}},
			{i18n.Tr("贴图"), []string{tools.ActPinClipboard, tools.ActRestoreClosedPin, tools.ActSwitchPinGroup}},
			{i18n.Tr("窗口与工具"), []string{tools.ActClipboardHistory, tools.ActMinimizeToTray, tools.ActRestoreAllTray, tools.ActQuickLauncher}},
		}
		for _, g := range groups {
			header(g.title)
			for _, id := range g.actions {
				i := p.hotkeyIndex(id)
				hk := &p.hotkeys[i]
				add(settingRow{icon: hk.icon, title: hk.label, desc: warns[i], warn: warns[i] != "", hk: hk.box, btns: btns(&hk.testBt)})
			}
		}

		header(i18n.Tr("按键与手势"))
		add(settingRow{icon: icons.Keyboard, title: i18n.Tr("使用 PrintScreen 键截图"), desc: i18n.Tr("接管系统默认截图键"), tog: p.prtscTog})
		add(settingRow{icon: icons.Arrow, title: i18n.Tr("启用全局鼠标手势"), desc: i18n.Tr("按住 Win 键拖拽鼠标即可快捷贴图、复制或识字"), tog: p.gmTog})
		add(settingRow{icon: icons.Serial, title: i18n.Tr("小键盘按键与主键盘通用"), desc: i18n.Tr("数字小键盘 0-9 和 +/- 等效主键盘快捷键"), tog: p.mixNumTog})
		add(settingRow{icon: icons.Pause, title: i18n.Tr("全屏应用或游戏中暂停快捷键与手势"), desc: i18n.Tr("防止全屏运行游戏或演示时误触"), tog: p.gamePauseTog})
		add(settingRow{icon: icons.EyeOff, title: i18n.Tr("进程忽略名单"), desc: i18n.Tr("逗号分隔进程名（不记录这些程序的剪贴板并忽略全局手势）"), ed: p.ignoreProcEd})

	case catCapture:
		if n := len(p.shortcutConflicts); n > 0 {
			// "Esc (Exit capture / Close pin); K (…)": each key with the actions sharing it.
			parts := make([]string, 0, n)
			for _, c := range p.shortcutConflicts {
				labels := make([]string, 0, len(c.Items))
				for _, it := range c.Items {
					labels = append(labels, i18n.Tr(it.Label))
				}
				parts = append(parts, fmt.Sprintf("%s (%s)", c.Binding, strings.Join(labels, " / ")))
			}
			add(settingRow{icon: icons.Warning, warn: true, title: i18n.Trf("检测到 %d 项快捷键冲突", n), desc: strings.Join(parts, "; ")})
		}
		header(i18n.Tr("截图"))
		add(settingRow{icon: icons.Cursor, title: i18n.Tr("截图默认包含鼠标光标"), desc: i18n.Tr("开启后在截图结果中保留鼠标指针"), tog: p.incCurTog})
		add(settingRow{icon: icons.Crop, title: i18n.Tr("标注限制在选区内"), desc: i18n.Tr("关闭后点击选区外可自动扩展截图范围"), tog: p.clampAnnTog})
		add(settingRow{icon: icons.Pencil, title: i18n.Tr("记住上次使用的标注工具"), desc: i18n.Tr("下次截图时默认选中上次使用的标注工具"), tog: p.remToolTog})
		add(settingRow{icon: icons.Mouse, title: i18n.Tr("禁用滚轮调整画笔粗细"), desc: i18n.Tr("防止标注时误滚滑轮改变线宽或字号"), tog: p.noWheelSzTog})
		add(settingRow{icon: icons.Save, title: i18n.Tr("默认保存图像格式"), desc: i18n.Tr("用于快速保存与另存为默认格式"), dd: p.saveFmtDD})

		add(settingRow{header: shotbarHeader(), btns: []*widget.Button{&p.shotbarReset}})
		add(settingRow{plain: i18n.Tr("拖动按钮调整顺序，拖进“更多”菜单或下方隐藏区即移出工具栏；右键按钮可直接选位置。取消与完成固定在末尾。")})
		add(settingRow{block: p.shotbarEd})

		header(i18n.Tr("长截图"))
		add(settingRow{icon: icons.LongShot, title: i18n.Tr("长截图入口方向"), desc: i18n.Tr("进入长截图时的默认滚动拼接模式"), seg: p.lsEntrySeg})
		add(settingRow{icon: icons.TrimBottom, title: i18n.Tr("长截图往回滚动时自动裁剪"), desc: i18n.Tr("向上回滚时自动去除多余拼接部分"), tog: p.lsTrimTog})

		header(i18n.Tr("录屏"))
		hwRow := settingRow{icon: icons.RecordVideo, title: i18n.Tr("GPU 硬件加速"), desc: i18n.Tr("检测显卡能否为录屏编码；不可用时自动改用软件编码"), btns: btns(&p.hwTestBt)}
		if p.hwTestMsg != "" {
			hwRow.desc = p.hwTestMsg
			switch {
			case p.hwTestBt.Disabled:
				hwRow.dot = pal.Ink3
			case p.hwTestOK:
				hwRow.dot = pal.Success
			default:
				hwRow.dot = theme.Current().Hue(3) // amber: works, but slower
			}
		}
		add(hwRow)

		header(i18n.Tr("文字识别"))
		ocrDesc, ocrDot, ocrWarn := p.ocrEngineStatus(pal)
		ocrRow := settingRow{
			icon:  icons.OCR,
			title: i18n.Tr("OCR 引擎"),
			desc:  ocrDesc,
			dot:   ocrDot,
			warn:  ocrWarn,
			dd:    p.ocrDD,
			btns:  btns(&p.ocrTestBt),
		}
		add(ocrRow)
		if pickMode(p.ocrModes, p.ocrDD.Selected) != "builtin" {
			add(p.ocrDirRow(pal))
		}

	case catPin:
		header(i18n.Tr("贴图"))
		orderDesc := i18n.Tr("恢复已关闭贴图时的弹出顺序")
		if v := p.hotkeyBox(tools.ActRestoreClosedPin).Value; v != "" {
			orderDesc = i18n.Trf("按 %s 恢复已关闭贴图时的弹出顺序", v)
		}
		add(settingRow{icon: icons.Pin, title: i18n.Tr("启动时恢复未关闭的贴图"), desc: i18n.Tr("自动重新打开上次退出时保留在屏幕上的贴图"), tog: p.pinRestTog})
		add(settingRow{icon: icons.Topmost, title: i18n.Tr("取消置顶的贴图显示在任务栏"), desc: i18n.Tr("便于通过任务栏或 Alt+Tab 切换贴图窗口"), tog: p.pinTaskTog})
		add(settingRow{icon: icons.ZoomOut, title: i18n.Tr("超大贴图自动缩放适配屏幕"), desc: i18n.Tr("图片超出当前屏幕 85% 时自动按比例缩小展示"), tog: p.autoShrinkTog})
		add(settingRow{icon: icons.OCR, title: i18n.Tr("贴图原图直接划选文字"), desc: i18n.Tr("后台静默识别贴图文字，直接拖选复制或划词快标；按住 Alt 拖动平移贴图"), tog: p.pinOCRSelTog})
		add(settingRow{icon: icons.History, title: i18n.Tr("贴图恢复顺序"), desc: orderDesc, seg: p.pinOrderSeg})
		add(settingRow{icon: icons.ZoomOut, title: i18n.Tr("贴图滚轮缩放锚点"), desc: i18n.Tr("滚动滚轮缩放贴图时保持固定的参考基准点"), seg: p.pinZoomSeg})
		add(settingRow{icon: icons.Menu, title: i18n.Tr("添加到文件资源管理器右键菜单"), desc: i18n.Tr("右键图片或文件即可安全贴到屏幕"), tog: p.expMenuTog})

	case catFloatBall:
		header(i18n.Tr("悬浮球"))
		add(settingRow{icon: icons.RecordDot, title: i18n.Tr("显示桌面悬浮球"), desc: i18n.Tr("停靠在屏幕边缘，可快速截图或拖入文件处理"), tog: p.fbTog})
		if p.fbTog.Checked {
			add(settingRow{icon: icons.File, title: i18n.Tr("悬浮球拖放动作"), desc: i18n.Tr("拖入图片或文件到悬浮球时执行的默认动作"), dd: p.fbDropDD})
			add(settingRow{icon: icons.Cursor, title: i18n.Tr("悬浮球中心快捷操作"), desc: i18n.Tr("单击悬浮球直接执行；选“无”时单击和悬停都会展开轮盘"), dd: p.fbCenterDD})
			p.fbToolRows(add)
		}

	case catSelectionBar:
		p.selBarRows(add)

	case catClipboard:
		header(i18n.Tr("历史与剪贴板"))
		clipLimit := p.savedClipLimit
		if v, err := strconv.Atoi(strings.TrimSpace(p.clipLimitEd.Text())); err == nil && v >= 10 && v <= 1000000 {
			clipLimit = v
		}
		add(settingRow{icon: icons.History, title: fmt.Sprintf(tr.SettingsSaveHistory, history.DefaultLimit), desc: i18n.Tr("保留截图识字与翻译的结果，可在「历史」页查找"), tog: p.histTog})
		add(settingRow{icon: icons.Broom, title: i18n.Tr("自动清空识别与翻译历史"), desc: i18n.Tr("定时或重启后自动清理历史记录中的过期条目"), dd: p.histAutoClearDD, ctrlW: 124, tog: p.histAutoClearTog})
		add(settingRow{icon: icons.Clipboard, title: fmt.Sprintf(tr.SettingsSaveClipboard, clipLimit), desc: i18n.Tr("记录复制过的文本、图片与文件"), tog: p.clipTog})
		add(settingRow{icon: icons.Broom, title: i18n.Tr("自动清空剪贴板"), desc: i18n.Tr("定时或重启后清理默认列表中的未置顶条目，已置顶内容与自定义分组不受影响"), dd: p.clipAutoClearDD, ctrlW: 124, tog: p.clipAutoClearTog})
		add(settingRow{icon: icons.Serial, title: tr.SettingsClipboardLimit, desc: tr.SettingsClipboardLimitDesc, ed: p.clipLimitEd, ctrlW: 120})

	case catTranslate:
		header(i18n.Tr("翻译"))
		add(settingRow{icon: icons.Sparkles, title: i18n.Tr("默认翻译引擎"), desc: i18n.Tr("选择默认引擎并在下方配置参数；已启用的其他引擎仍可在翻译窗口中随时切换"), dd: p.engineDD})
		add(settingRow{icon: icons.Translate, title: tr.SettingsTargetLang, desc: tr.SettingsTargetNote, dd: p.targetDD})
		if p.targetDD.Selected == len(p.langs) {
			add(settingRow{icon: icons.Edit, title: i18n.Tr("自定义语言代码"), desc: i18n.Tr("手动输入 ISO / BCP-47 语言代码，例如 fa（波斯语）、ar（阿拉伯语）、vi（越南语）"), ed: p.customTargetEd, ctrlW: 160})
		}
		add(settingRow{icon: icons.Globe, title: tr.SettingsProxy, desc: i18n.Tr("访问翻译与 AI 接口时使用的网络代理"), seg: p.proxySeg})
		if p.proxySeg.Selected == 2 {
			add(settingRow{icon: icons.Edit, title: i18n.Tr("代理地址"), ed: p.proxyURL, ctrlW: 260})
		}

		switch pickMode(p.engineModes, p.engineDD.Selected) {
		case "index":
			header("Index-Translate")
			add(settingRow{icon: icons.Sparkles, title: i18n.Tr("启用 Index-Translate"), desc: i18n.Tr("哔哩哔哩开源的翻译大模型，官方接口免费且无需密钥；开启后待翻译文本会发送到该接口"), tog: p.indexTog})
			if p.indexTog.Checked {
				add(settingRow{icon: icons.Globe, title: i18n.Tr("接口地址"), desc: i18n.Tr("留空使用官方免费接口，也可填写自部署的 vLLM / SGLang 地址"), ed: p.indexURL, ctrlW: 280})
				add(settingRow{icon: icons.Document, title: i18n.Tr("模型"), ed: p.indexModel, ctrlW: 220})
				iTestRow := settingRow{icon: icons.Check, title: i18n.Tr("连接测试"), desc: i18n.Tr("用当前代理与目标语言翻译测试词，检查网络连通性"), btns: btns(&p.indexTestBt)}
				if p.indexTestStatus != "" {
					iTestRow.desc = p.indexTestStatus
					switch {
					case p.indexTesting:
						iTestRow.dot = pal.Ink3
					case p.indexTestErr:
						iTestRow.dot = pal.Danger
					default:
						iTestRow.dot = pal.Success
					}
				}
				add(iTestRow)
			}
		case "google":
			header(i18n.Tr("Google 翻译"))
			add(settingRow{icon: icons.Globe, title: i18n.Tr("启用 Google 翻译"), desc: i18n.Tr("使用 Google 翻译免费接口，无需密钥，支持手动输入任意语言代码（如 fa）"), tog: p.googleTog})
			if p.googleTog.Checked {
				add(settingRow{icon: icons.Globe, title: i18n.Tr("接口地址"), desc: i18n.Tr("留空使用官方免费接口，也可填写自建反向代理地址"), ed: p.googleURL, ctrlW: 280})
				gTestRow := settingRow{icon: icons.Check, title: i18n.Tr("连接测试"), desc: i18n.Tr("用当前代理与目标语言翻译测试词，检查网络连通性"), btns: btns(&p.googleTestBt)}
				if p.googleTestStatus != "" {
					gTestRow.desc = p.googleTestStatus
					switch {
					case p.googleTesting:
						gTestRow.dot = pal.Ink3
					case p.googleTestErr:
						gTestRow.dot = pal.Danger
					default:
						gTestRow.dot = pal.Success
					}
				}
				add(gTestRow)
			}
		case "baidu":
			header(tr.BaiduName, &p.applyKeyBt)
			add(settingRow{icon: icons.Document, title: tr.BaiduAppID, desc: i18n.Tr("在百度翻译开放平台的管理控制台中查看"), ed: p.baiduID, ctrlW: 260})
			add(settingRow{icon: icons.Key, title: tr.BaiduKey, ed: p.baiduKey, ctrlW: 260})
			testRow := settingRow{icon: icons.Check, title: i18n.Tr("连接测试"), desc: i18n.Tr("用当前填写的凭据翻译一句话，检查密钥与网络"), btns: btns(&p.testBt)}
			if p.testStatus != "" {
				testRow.desc = p.testStatus
				switch {
				case p.testing:
					testRow.dot = pal.Ink3
				case p.testErr:
					testRow.dot = pal.Danger
				default:
					testRow.dot = pal.Success
				}
			}
			add(testRow)
		}

		header(i18n.Tr("AI 服务"))
		add(settingRow{icon: icons.Sparkles, title: i18n.Tr("AI 识别与翻译服务"), desc: i18n.Tr("用于表格、公式、文档识别、图片翻译及流式翻译"), dd: p.aiProvDD})
		if p.aiProvDD.Selected == 0 {
			add(settingRow{icon: icons.Globe, title: i18n.Tr("接口地址"), ed: p.aiBaseURL, ctrlW: 280})
			modelRow := settingRow{icon: icons.Document, title: i18n.Tr("模型"), ed: p.aiModel, ctrlW: 220, btns: btns(&p.aiFetchBt)}
			if p.aiFetchMsg != "" {
				modelRow.desc = p.aiFetchMsg
				if p.aiFetchErr {
					modelRow.dot = pal.Danger
				} else {
					modelRow.dot = pal.Success
				}
			}
			add(modelRow)
			if len(p.aiModelsDD.Items) > 0 {
				add(settingRow{icon: icons.Sparkles, title: i18n.Tr("模型"), desc: i18n.Trf("已获取 %d 个模型", len(p.aiModelsDD.Items)), dd: p.aiModelsDD})
			}
			add(settingRow{icon: icons.Key, title: "API Key", ed: p.aiKey, ctrlW: 280})
			add(settingRow{icon: icons.Eye, title: i18n.Tr("支持视觉 (Vision)"), desc: i18n.Tr("允许向该模型发送图片用于表格、公式与原位翻译"), tog: p.aiVisionTog})
			add(settingRow{icon: icons.Sparkles, title: i18n.Tr("推理强度"), desc: i18n.Tr("思考型模型的推理深度，越高越准但越慢；模型不支持时自动忽略"), seg: p.aiEffortSeg})
			add(settingRow{icon: icons.Refresh, title: i18n.Tr("最大并发请求数"), desc: i18n.Tr("批量翻译或并发识别时的最大同时请求数"), seg: p.aiConcSeg})
		} else {
			add(settingRow{icon: icons.Document, title: "App ID", ed: p.aiAppID, ctrlW: 280})
			add(settingRow{icon: icons.Key, title: "App Secret", ed: p.aiAppSecret, ctrlW: 280})
		}
		header(i18n.Tr("本机 MCP 服务"))
		mcpDot := pal.Ink3
		mcpDesc := i18n.Tr("已关闭 · 零端口 stdio（--mcp-server）供本机 AI 客户端按需调用")
		if p.mcpTog.Checked {
			mcpDot = pal.Success
			var calls int64
			if p.ws.opts.MCPCallCount != nil {
				calls = p.ws.opts.MCPCallCount()
			}
			if calls > 0 {
				mcpDesc = i18n.Trf("运行中 · 零端口 stdio（已响应 %d 次调用）", calls)
			} else {
				mcpDesc = i18n.Tr("运行中 · 零端口 stdio（仅本机当前用户 Named Pipe 可访问）")
			}
		}
		add(settingRow{icon: icons.Sparkles, title: i18n.Tr("启用本机 MCP 服务"), desc: mcpDesc, dot: mcpDot, tog: p.mcpTog})
		add(settingRow{icon: icons.Copy, title: i18n.Tr("客户端配置片段"), desc: i18n.Tr("复制含当前可执行路径的 JSON 配置到 AI 客户端"), btns: btns(&p.mcpCopyBt)})
		if p.mcpTog.Checked {
			add(settingRow{icon: icons.Camera, title: i18n.Tr("允许读取屏幕"), desc: i18n.Tr("截图、获取屏幕布局，以及识别屏幕上的文字与条码"), tog: p.mcpScreenTog})
			add(settingRow{icon: icons.Clipboard, title: i18n.Tr("允许读取剪贴板历史"), desc: i18n.Tr("搜索并读取已记录的剪贴板条目"), tog: p.mcpClipTog})
			add(settingRow{icon: icons.Search, title: i18n.Tr("允许搜索文件"), desc: i18n.Tr("按文件名或路径搜索本机文件"), tog: p.mcpFilesTog})
			add(settingRow{icon: icons.Translate, title: i18n.Tr("允许翻译"), desc: i18n.Tr("调用已配置的翻译引擎并检索翻译历史；文本会发送到对应的在线服务"), tog: p.mcpTransTog})
			add(settingRow{icon: icons.Pin, title: i18n.Tr("允许钉图到桌面"), desc: i18n.Tr("把文本、公式、图片或文件钉成桌面置顶窗口"), tog: p.mcpPinTog})
		}

	case catSearch:
		header(i18n.Tr("快捷启动器"))
		launchDesc := i18n.Tr("尚未设置呼出快捷键")
		if v := p.hotkeyBox(tools.ActQuickLauncher).Value; v != "" {
			launchDesc = i18n.Trf("按 %s 搜索应用、文件与命令", v)
		}
		add(settingRow{icon: icons.Search, title: i18n.Tr("启用快捷启动器"), desc: launchDesc, btns: btns(&p.launcherOpenBt), tog: p.launcherTog})
		add(settingRow{icon: icons.Plus, title: i18n.Tr("快捷启动项"), desc: i18n.Trf("已注册 %d 项", p.shortcutCount), btns: btns(&p.shortcutRegBt)})

		header(i18n.Tr("文件搜索"))
		add(settingRow{icon: icons.File, title: i18n.Tr("启用全盘文件搜索"), desc: i18n.Tr("未开启服务时，仅搜索桌面、文档、下载等常用目录"), tog: p.launcherIdxTog})
		idxDesc := i18n.Tr("常用目录模式 · 正在扫描…")
		dot := pal.Ink3
		if p.idxSummaryLoaded {
			if p.idxSummary.ServiceOnline {
				dot = pal.Success
				idxDesc = i18n.Trf("全盘搜索已就绪 · 已收录 %s 个文件", formatIntWithCommas(p.idxSummary.TotalEntries))
			} else if !p.idxSummary.Scanning && p.idxSummary.TotalEntries == 0 {
				idxDesc = i18n.Tr("常用目录模式 · 首次搜索时扫描（安装服务后可秒搜全盘）")
			} else if !p.idxSummary.Scanning {
				idxDesc = i18n.Trf("常用目录模式 · 已收录 %s 个文件（安装服务后可秒搜全盘）", formatIntWithCommas(p.idxSummary.TotalEntries))
			}
		}
		idxBtns := btns(&p.idxRefreshBt)
		if p.idxSummaryLoaded && p.idxSummary.ServiceOnline {
			idxBtns = append(idxBtns, &p.idxUninstallBt)
		}
		idxBtns = append(idxBtns, &p.idxInstallBt)
		add(settingRow{icon: icons.Database, title: i18n.Tr("索引服务"), desc: idxDesc, dot: dot, btns: idxBtns})
		add(settingRow{icon: icons.EyeOff, title: i18n.Tr("不显示隐藏文件"), desc: i18n.Tr("同时略过隐藏文件夹中的全部内容"), tog: p.fsHiddenTog})
		add(settingRow{icon: icons.Lock, title: i18n.Tr("不显示系统文件"), desc: i18n.Tr("同时略过系统文件夹中的全部内容"), tog: p.fsSystemTog})
		add(settingRow{icon: icons.Text, title: i18n.Tr("拼音匹配文件名"), desc: i18n.Tr("输入全拼或首字母即可找到中文文件名，如 wjj 找到「文件夹」"), tog: p.fsPinyinTog})
		add(settingRow{icon: icons.Folder, title: i18n.Tr("排除的文件夹"), desc: i18n.Tr("这些文件夹及其内容不出现在搜索结果中，用分号分隔"), ed: p.fsExcludeEd, ctrlW: 280})

	case catViewer:
		header(i18n.Tr("文件关联"))
		p.viewerAssocBt.Kind = widget.ButtonPrimary
		assocRow := settingRow{icon: icons.Image, title: i18n.Tr("Windows 默认看图器"), desc: i18n.Tr("尚未关联；可按格式逐项设置，无需管理员权限"), dot: pal.Ink3, btns: btns(&p.viewerOpenBt, &p.viewerAssocBt)}
		if p.viewerAssocCount > 0 {
			p.viewerAssocBt.Kind = widget.ButtonStandard
			assocRow.desc = i18n.Trf("已关联 %d 种格式 · %d 种默认用 SnipGlyph 打开", p.viewerAssocCount, p.viewerAssocDefault)
			assocRow.dot = pal.Success
		}
		add(assocRow)
		header(i18n.Tr("浏览"))
		add(settingRow{icon: icons.Restore, title: i18n.Tr("多窗口模式"), desc: i18n.Tr("关闭时复用单个看图窗口"), tog: p.viewerMultiTog})
		add(settingRow{icon: icons.GripDots, title: i18n.Tr("自由拖动画布"), desc: i18n.Tr("允许在任意缩放比例下平移图片"), tog: p.viewerFreePanTog})
		add(settingRow{icon: icons.Filmstrip, title: i18n.Tr("显示底部缩略图条"), desc: i18n.Tr("浏览目录时显示快速导航胶片条"), tog: p.viewerFilmstripTog})
		add(settingRow{icon: icons.Refresh, title: i18n.Tr("监视目录文件变更"), desc: i18n.Tr("图片增删改时自动同步当前列表"), tog: p.viewerWatchTog})
		add(settingRow{icon: icons.Palette, title: i18n.Tr("ICC 色彩管理"), desc: i18n.Tr("按图片内嵌色彩配置文件还原显示"), tog: p.viewerICCTog})
		header(i18n.Tr("缩放与性能"))
		add(settingRow{icon: icons.ZoomIn, title: i18n.Tr("默认缩放模式"), desc: i18n.Tr("打开图片时的初始缩放方式"), dd: p.viewerZoomDD})
		add(settingRow{icon: icons.Mouse, title: i18n.Tr("鼠标滚轮行为"), seg: p.viewerWheelSeg})
		add(settingRow{icon: icons.Database, title: i18n.Tr("预加载内存上限"), desc: i18n.Tr("预读相邻图片可占用的内存"), dd: p.viewerCacheDD})

	case catCloud:
		header(i18n.Tr("S3 兼容云图床"))
		if len(p.s3Profiles) == 0 {
			add(settingRow{icon: icons.Globe, title: i18n.Tr("添加 S3 图床配置"), desc: i18n.Tr("支持 Cloudflare R2、阿里云 OSS、腾讯云 COS 与 MinIO，密钥由 Windows DPAPI 加密"), btns: btns(&p.s3AddBt)})
		} else {
			add(settingRow{icon: icons.Globe, title: i18n.Tr("默认图床配置"), desc: i18n.Tr("用于截图、贴图一键上传并自动复制外链"), dd: p.s3ProfDD, btns: btns(&p.s3AddBt, &p.s3CloneBt, &p.s3DelBt)})
			add(settingRow{icon: icons.Edit, title: i18n.Tr("配置名称"), ed: p.s3NameEd, ctrlW: 260})
			add(settingRow{icon: icons.Globe, title: "Endpoint", desc: i18n.Tr("对象存储服务地址，例如 https://<account>.r2.cloudflarestorage.com"), ed: p.s3EndpointEd, ctrlW: 280})
			add(settingRow{icon: icons.Globe, title: "Region", desc: i18n.Tr("区域标识，R2 可填 auto"), ed: p.s3RegionEd, ctrlW: 200})
			add(settingRow{icon: icons.Database, title: "Bucket", ed: p.s3BucketEd, ctrlW: 240})
			add(settingRow{icon: icons.Key, title: "Access Key", ed: p.s3AKEd, ctrlW: 260})
			add(settingRow{icon: icons.Key, title: "Secret Key", ed: p.s3SKEd, ctrlW: 260})
			add(settingRow{icon: icons.Folder, title: i18n.Tr("对象路径前缀"), desc: i18n.Tr("可选，例如 screenshots/"), ed: p.s3PrefixEd, ctrlW: 240})
			add(settingRow{icon: icons.Globe, title: i18n.Tr("CDN 自定义域名"), desc: i18n.Tr("可选，留空则直接使用存储桶地址"), ed: p.s3CDNEd, ctrlW: 280})
			add(settingRow{icon: icons.Settings, title: i18n.Tr("Path-Style 寻址"), desc: i18n.Tr("MinIO 或部分兼容接口建议开启"), tog: p.s3PathTog})
			add(settingRow{icon: icons.Copy, title: i18n.Tr("复制链接格式"), seg: p.s3FmtSeg})
			s3TestRow := settingRow{icon: icons.Check, title: i18n.Tr("图床连接测试"), desc: i18n.Tr("上传并立即清理一个极小探针文件，验证密钥与写入权限"), btns: btns(&p.s3TestBt)}
			if p.s3TestMsg != "" {
				s3TestRow.desc = p.s3TestMsg
				switch {
				case p.s3Testing:
					s3TestRow.dot = pal.Ink3
				case p.s3TestErr:
					s3TestRow.dot = pal.Danger
				default:
					s3TestRow.dot = pal.Success
				}
			}
			add(s3TestRow)
		}
	}
	return rows
}

func (p *settingsPage) handleOverlay(ev host.Event, th *theme.Theme) bool {
	for _, ed := range p.dragEditors() {
		c, d := trackDragEditor(ed, p.ws.win, ev, th)
		if d {
			p.ws.invalidate()
		}
		if c {
			return true
		}
	}
	if p.ws.handleDropdownOverlays(ev, th, p.allDropdowns()...) {
		return true
	}
	return p.ws.handleRecordingHotkey(ev, th, p.recordingHotkey())
}

// recordingHotkey returns the hotkey box that is recording, if any.
func (p *settingsPage) recordingHotkey() *widget.HotkeyBox {
	for _, hk := range p.hotkeys {
		if hk.box.Recording() {
			return hk.box
		}
	}
	return nil
}

// handleDropdownOverlays gives the open one of dds the event before the page beneath: its
// list overlays the page. It reports whether the list consumed the event.
func (ws *Workspace) handleDropdownOverlays(ev host.Event, th *theme.Theme, dds ...*widget.Dropdown) bool {
	for _, dd := range dds {
		if dd == nil || !dd.IsOpen() {
			continue
		}
		c, d := dd.HandleOverlayEvent(ws.win, ev, th, ws.win.HeightDIP())
		if c {
			return true
		}
		if d {
			ws.invalidate()
		}
	}
	return false
}

// handleRecordingHotkey gives hk, a hotkey box recording a key (or nil), the event before
// anything else: while it records, every key is its own, even one it refuses, so none
// reaches the window's shortcuts (Esc hiding it, Ctrl+digit switching pages). It reports
// whether the event was consumed.
func (ws *Workspace) handleRecordingHotkey(ev host.Event, th *theme.Theme, hk *widget.HotkeyBox) bool {
	if hk == nil {
		return false
	}
	c, d := hk.HandleEvent(ws.win, ev, th)
	if d {
		ws.invalidate()
	}
	return c || isKeyEvent(ev)
}

// isKeyEvent reports whether ev is a keystroke.
func isKeyEvent(ev host.Event) bool {
	switch ev.Kind {
	case host.EventKeyDown, host.EventKeyUp, host.EventChar:
		return true
	}
	return false
}

func (p *settingsPage) handleEvent(ev host.Event, th *theme.Theme) (bool, bool) {
	now := time.Now()
	dirty := false

	if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft {
		p.focusAt(ev.X, ev.Y)
		blurred := false
		for _, ed := range p.allEditors() {
			if ed.Focused() && !ed.Bounds().Contains(ev.X, ev.Y) {
				ed.Focus(p.ws.win, false, th.ReducedMotion)
				blurred = true
			}
		}
		if blurred {
			p.flush() // leaving a field saves it without waiting for the typing pause
		}
	}

	if ev.Kind == host.EventKeyDown && ev.Mods.Ctrl && ev.VK == 'S' {
		p.save()
		return true, true
	}
	if widget.IsTabKey(ev) {
		p.moveFocus(ev.Mods.Shift, th, now)
		return true, true
	}
	if _, inField := p.focus.Current().(editorFocus); !inField && p.focus.Key(p.ws.win, ev, th) {
		return true, true
	}

	if ev.Kind == host.EventKeyDown && ev.Mods.Ctrl && ev.VK == 'F' {
		p.searchEd.Focus(p.ws.win, true, th.ReducedMotion)
		p.searchEd.SelectAll()
		return true, true
	}
	if c, d := p.searchEd.HandleEvent(p.ws.win, ev, th); c {
		return true, true
	} else if d {
		dirty = true
	}
	navC, navD := p.nav.HandleEvent(p.ws.win, ev, th)
	if ev.Kind == host.EventMouseMove {
		p.navTip(now)
	}
	if navC {
		return true, true
	} else if navD {
		dirty = true
	}

	// Rows scrolled out of view under the pointer are not there to press.
	if rev, ok := clipPointer(ev, p.contentRect, p.ws.win); ok {
		c, d := handleSettingRows(p.rows, p.ws.win, rev, th)
		if c {
			for i := range p.rows {
				r := &p.rows[i]
				for _, b := range r.btns {
					p.ws.buttonTip(b, ev, now)
				}
				if r.ed != nil {
					p.ws.editorTip(r.ed, ev, now)
				}
			}
			return true, true
		}
		if d {
			dirty = true
		}
	}

	var ptrKind uint8
	switch ev.Kind {
	case host.EventMouseMove:
		ptrKind = 1
	case host.EventMouseLeave:
		ptrKind = 2
	case host.EventMouseDown:
		ptrKind = 3
	case host.EventMouseUp:
		ptrKind = 4
	}
	if ptrKind != 0 {
		cBar, dBar := p.scroller.HandlePointer(ptrKind, ev.Button == host.ButtonLeft, ev.X, ev.Y, p.contentRect, now, th.ReducedMotion, func(capOn bool) {
			if p.ws.win != nil {
				if capOn {
					p.ws.win.SetCapture()
				} else {
					p.ws.win.ReleaseCapture()
				}
			}
		})
		if dBar {
			dirty = true
		}
		if cBar {
			if p.ws.win != nil {
				p.ws.win.SetCursor(host.CursorArrow)
			}
			return true, true
		}
	}
	if ev.Kind == host.EventMouseWheel && !ev.Horizontal && p.contentRect.Contains(ev.X, ev.Y) {
		p.scroller.OnWheel(ev.WheelDelta, host.WheelScrollLines(), now, th.ReducedMotion)
		dirty = true
	}
	return false, dirty
}

func (p *settingsPage) draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	keep := false
	if _, a := p.scroller.Update(now); a {
		keep = true
	}
	if _, a := p.tabSlide.Sample(now); a {
		keep = true
	}
	// The frame laid the rows out already; a scroll or slide moving on since only moves them.
	if p.rowsTop() != p.placedTop {
		p.placeControls()
	}

	if p.nav.Draw(c, th, now) {
		keep = true
	}
	if p.searchEd.Draw(c, th, now) {
		keep = true
	}
	// The clip reaches 1 DIP past the left edge so the cards' outer hairline survives.
	c.PushClip(gfx.Rect{X: p.contentRect.X - 1, Y: p.contentRect.Y, W: p.contentRect.W + 1, H: p.contentRect.H})
	if drawSettingRows(c, th, p.rows, p.contentRect, &p.ws.clipTips, now) {
		keep = true
	}
	p.focus.Draw(c, th)
	if thumb, ok := p.scroller.ThumbRect(p.contentRect); ok {
		op, _ := p.scroller.BarState()
		c.FillRoundedRect(thumb, thumb.W*0.5, th.Palette.ScrollThumb.MulAlpha(op))
	}
	c.PopClip()
	return keep
}

// hotkeyIndex returns the index in p.hotkeys of action id's row, -1 if there is none.
func (p *settingsPage) hotkeyIndex(id string) int {
	for i := range p.hotkeys {
		if p.hotkeys[i].id == id {
			return i
		}
	}
	return -1
}

// hotkeyBox returns the box recording action id's hotkey, nil for an unknown id.
func (p *settingsPage) hotkeyBox(id string) *widget.HotkeyBox {
	if i := p.hotkeyIndex(id); i >= 0 {
		return p.hotkeys[i].box
	}
	return nil
}

// hotkeyWarnings returns why each hotkey is marked (a conflict, or a key another program
// holds) and how many are, and marks their boxes, which the toolbox shares. It works them
// out again only once something they depend on changed (see staleHotkeyWarnings).
func (p *settingsPage) hotkeyWarnings() ([]string, int) {
	if !p.hkWarnFresh {
		p.hkWarns, p.hkWarnN = p.computeHotkeyWarnings()
		p.hkWarnFresh = true
		for i := range p.hotkeys {
			p.hotkeys[i].box.Warning = p.hkWarns[i]
		}
	}
	return p.hkWarns, p.hkWarnN
}

// staleHotkeyWarnings has the hotkey warnings worked out again when next asked for: a key
// was recorded, the configuration reloaded or saved, the language changed, or the app took
// a key back from another program.
func (p *settingsPage) staleHotkeyWarnings() { p.hkWarnFresh = false }

func (p *settingsPage) computeHotkeyWarnings() ([]string, int) {
	warns := make([]string, len(p.hotkeys))
	var osWarns map[string]string
	var savedCfg config.Config
	hasSaved := false
	if p.ws != nil && p.ws.opts.HotkeyWarnings != nil {
		osWarns = p.ws.opts.HotkeyWarnings()
	}
	if p.ws != nil && p.ws.opts.CurrentConfig != nil {
		savedCfg = p.ws.opts.CurrentConfig()
		hasSaved = true
	}

	firstIdx := make(map[string]int, len(p.hotkeys))
	for i, hk := range p.hotkeys {
		v := strings.TrimSpace(hk.box.Value)
		if v == "" {
			continue
		}
		key := strings.ToUpper(v)
		if prev, dup := firstIdx[key]; dup {
			if warns[prev] == "" {
				warns[prev] = i18n.Trf("与「%s」快捷键冲突", hk.label)
			}
			warns[i] = i18n.Trf("与「%s」快捷键冲突", p.hotkeys[prev].label)
			continue
		}
		firstIdx[key] = i
		if p.liveOSWarn[i] != "" {
			warns[i] = p.liveOSWarn[i]
			continue
		}
		if w := osWarns[hk.id]; w != "" && hasSaved {
			if strings.EqualFold(v, strings.TrimSpace(*savedCfg.Hotkeys.Field(hk.id))) {
				warns[i] = w
			}
		}
	}

	count := 0
	for _, w := range warns {
		if w != "" {
			count++
		}
	}
	return warns, count
}

func (p *settingsPage) drawOverlay(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	keep := false
	for _, dd := range p.allDropdowns() {
		if dd.DrawOverlay(c, th, now) {
			keep = true
		}
	}
	return keep
}

func (p *settingsPage) rebuildS3Dropdown() {
	names := make([]string, len(p.s3Profiles))
	for i, pr := range p.s3Profiles {
		n := strings.TrimSpace(pr.Name)
		if n == "" {
			n = i18n.Trf("图床 %d", i+1)
		}
		names[i] = n
	}
	p.s3ProfDD.Items = names
	if p.s3Idx < 0 || p.s3Idx >= len(p.s3Profiles) {
		p.s3Idx = 0
	}
	p.s3ProfDD.Selected = p.s3Idx
}

func (p *settingsPage) loadS3EditorsFromProfile() {
	if p.s3Idx < 0 || p.s3Idx >= len(p.s3Profiles) {
		return
	}
	pr := p.s3Profiles[p.s3Idx]
	p.s3NameEd.SetText(pr.Name)
	p.s3EndpointEd.SetText(pr.Endpoint)
	p.s3RegionEd.SetText(pr.Region)
	p.s3BucketEd.SetText(pr.Bucket)
	p.s3AKEd.SetText(pr.AccessKey)
	p.s3SKEd.SetText(string(pr.SecretKey))
	p.s3PrefixEd.SetText(pr.KeyPrefix)
	p.s3CDNEd.SetText(pr.CDNBaseURL)
	p.s3PathTog.SetChecked(pr.PathStyle, theme.Current())
	fmtIdx := 0
	if strings.EqualFold(pr.CopyFormat, "markdown") {
		fmtIdx = 1
	}
	p.s3FmtSeg.SetSelected(fmtIdx, theme.Current())
}

func (p *settingsPage) syncS3EditorsToProfile() {
	if p.s3Idx < 0 || p.s3Idx >= len(p.s3Profiles) {
		return
	}
	pr := &p.s3Profiles[p.s3Idx]
	pr.Name = strings.TrimSpace(p.s3NameEd.Text())
	pr.Endpoint = strings.TrimSpace(p.s3EndpointEd.Text())
	pr.Region = strings.TrimSpace(p.s3RegionEd.Text())
	pr.Bucket = strings.TrimSpace(p.s3BucketEd.Text())
	pr.AccessKey = strings.TrimSpace(p.s3AKEd.Text())
	pr.SecretKey = config.Secret(strings.TrimSpace(p.s3SKEd.Text()))
	pr.KeyPrefix = strings.TrimSpace(p.s3PrefixEd.Text())
	pr.CDNBaseURL = strings.TrimSpace(p.s3CDNEd.Text())
	pr.PathStyle = p.s3PathTog.Checked
	if p.s3FmtSeg.Selected == 1 {
		pr.CopyFormat = "markdown"
	} else {
		pr.CopyFormat = "url"
	}
	p.rebuildS3Dropdown()
}

func (p *settingsPage) refreshStorageStats() {
	if p.ws == nil || p.ws.opts.StorageSummary == nil {
		return
	}
	go func() {
		clipS, pinS, histS, cacheS := p.ws.opts.StorageSummary()
		Post(func() {
			if p.ws.disposed {
				return
			}
			p.storDesc = i18n.Trf("剪贴板 %s · 贴图 %s · 历史 %s · 缓存 %s", clipS, pinS, histS, cacheS)
			p.ws.invalidate()
		})
	}()
}

func autoClearPolicyLabels() []string {
	return []string{
		i18n.Tr("重启后"),
		i18n.Tr("1 小时"),
		i18n.Tr("6 小时"),
		i18n.Tr("12 小时"),
		i18n.Tr("24 小时"),
		i18n.Tr("7 天"),
	}
}

func autoClearPolicyIndex(policy string) int {
	if idx := slices.Index(config.AutoClearPolicies, policy); idx >= 0 {
		return idx
	}
	return slices.Index(config.AutoClearPolicies, config.AutoClear24Hours)
}

func pickAutoClearPolicy(idx int) string {
	if idx >= 0 && idx < len(config.AutoClearPolicies) {
		return config.AutoClearPolicies[idx]
	}
	return config.AutoClear24Hours
}

// guardAutoClear runs after an auto-clear toggle or policy changes. Settings save on
// their own a moment later, and a saved timed policy prunes at once, so a change that
// would delete records right away is held back for confirmation: the controls snap
// back to the applied value (keeping any pending save from persisting it) and only
// the confirm button applies it. message gets the record count, or -1 when counting
// failed, and the retention label.
func (p *settingsPage) guardAutoClear(tog *widget.Toggle, dd *widget.Dropdown, applied *config.AutoClear,
	count func(ctx context.Context, cutoff time.Time) (int, error), message func(n int, keep string) string) {
	next := config.AutoClear{Enabled: tog.Checked, Policy: pickAutoClearPolicy(dd.Selected)}
	accept := func() {
		*applied = next
		p.scheduleSave(settingsSaveSoon)
	}
	keep, tightens := next.TightensFrom(*applied)
	if !tightens || count == nil {
		accept()
		return
	}
	ctx, cancel := storeCtx()
	n, err := count(ctx, time.Now().Add(-keep))
	cancel()
	if err == nil && n == 0 {
		accept()
		return
	}
	if err != nil {
		slog.Warn("count records an auto-clear change would delete", "err", err)
		n = -1
	}

	th := theme.Current()
	prev := *applied
	tog.SetChecked(prev.Enabled, th)
	dd.Selected = autoClearPolicyIndex(prev.NormalizedPolicy())
	label := autoClearPolicyLabels()[autoClearPolicyIndex(next.NormalizedPolicy())]
	p.ws.confirm.Open(i18n.Tr("立即清理过期记录？"), message(n, label), i18n.Tr("确认清理"), i18n.Current().SettingsCancel, true,
		func() {
			tog.SetChecked(next.Enabled, theme.Current())
			dd.Selected = autoClearPolicyIndex(next.NormalizedPolicy())
			accept()
			p.ws.invalidate()
		},
		th,
	)
	p.ws.invalidate()
}

func (p *settingsPage) currentWhatsNew() *updater.WhatsNew {
	if p.ws == nil || p.ws.opts.WhatsNew == nil {
		return nil
	}
	return p.ws.opts.WhatsNew()
}

func (p *settingsPage) hasReleaseNotes() bool {
	if p.updRes != nil && (p.updRes.HasUpdate || strings.TrimSpace(p.updRes.ReleaseNotes) != "" || strings.TrimSpace(p.updRes.ReleaseURL) != "") {
		return true
	}
	return p.currentWhatsNew() != nil
}

func (p *settingsPage) openReleaseNotes() {
	if p.ws == nil {
		return
	}
	if p.updRes != nil && (p.updRes.HasUpdate || strings.TrimSpace(p.updRes.ReleaseNotes) != "" || strings.TrimSpace(p.updRes.ReleaseURL) != "") {
		res := *p.updRes
		spec := releaseNotesSpec{
			Body:       res.ReleaseNotes,
			ReleaseURL: res.ReleaseURL,
		}
		if res.HasUpdate {
			spec.Title = i18n.Trf("发现新版本 %s", res.LatestVersion)
			if strings.TrimSpace(res.CurrentVersion) != "" {
				spec.Subtitle = fmt.Sprintf("%s → %s", res.CurrentVersion, res.LatestVersion)
			}
			switch {
			case p.updStagedPath != "":
				spec.PrimaryText = i18n.Tr("重启并更新")
				spec.OnPrimary = p.updApplyBt.OnClick
				spec.CloseText = i18n.Tr("关闭")
			case res.AssetURL != "" && !p.updDownloading:
				spec.PrimaryText = i18n.Tr("下载并校验")
				spec.OnPrimary = p.updDlBt.OnClick
				spec.CloseText = i18n.Tr("关闭")
			default:
				spec.CloseText = i18n.Tr("知道了")
			}
		} else {
			spec.Title = i18n.Trf("版本 %s", res.LatestVersion)
			spec.Subtitle = i18n.Trf("当前版本 %s", res.CurrentVersion)
			spec.CloseText = i18n.Tr("知道了")
		}
		p.ws.showReleaseNotes(spec)
		return
	}
	if wn := p.currentWhatsNew(); wn != nil {
		p.ws.ShowWhatsNew(*wn)
	}
}
