//go:build windows

package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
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
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/translate"
)

const baiduSignupURL = "https://fanyi-api.baidu.com"

type hotkeyRow struct {
	label string
	ptr   func(*config.Hotkeys) *string
	box   *widget.HotkeyBox
}

// settingsPage is the unified Settings view inside Workspace. It uses a single
// horizontal Argus TabStrip (General / Appearance / Hotkeys / Translate) so it
// never creates a nested double-sidebar inside the main Workspace NavRail.
type settingsPage struct {
	ws         *Workspace
	origAppear config.Appearance
	subTabs    *widget.TabStrip
	tabSlide   motion.FloatTween
	scroller   motion.SmoothScroller

	// General controls
	langCodes        []i18n.Lang
	langDD           *widget.Dropdown
	autoTog          *widget.Toggle
	histTog          *widget.Toggle
	clipTog          *widget.Toggle
	clipLimitEd      *text.Editor
	trayLiveTog      *widget.Toggle
	launcherTog      *widget.Toggle
	launcherIdxTog   *widget.Toggle
	fsHiddenTog      *widget.Toggle
	fsSystemTog      *widget.Toggle
	fsPinyinTog      *widget.Toggle
	fsExcludeEd      *text.Editor
	launcherOpenBt   widget.Button
	idxInstallBt     widget.Button
	idxUninstallBt   widget.Button
	idxRefreshBt     widget.Button
	shortcutRegBt    widget.Button
	idxSummary       LauncherIndexSummary
	idxSummaryLoaded bool

	// Appearance controls (live preview!)
	themeModes    []string
	themeDD       *widget.Dropdown
	backdropModes []string
	backdropDD    *widget.Dropdown
	accentModes   []string
	accentDD      *widget.Dropdown
	animModes     []string
	animDD        *widget.Dropdown

	// Hotkey controls
	hotkeys    []hotkeyRow
	liveOSWarn []string

	// Translate controls
	langs      []translate.Lang
	targetDD   *widget.Dropdown
	baiduID    *text.Editor
	baiduKey   *text.Editor
	applyKeyBt widget.Button
	proxyDD    *widget.Dropdown
	proxyURL   *text.Editor
	testBt     widget.Button
	testStatus string
	testErr    bool
	testing    bool

	// Sub-tab 4: Capture / Pin / Recorder / FloatBall / GlobalMouse
	uiaTog        *widget.Toggle
	incCurTog     *widget.Toggle
	clampAnnTog   *widget.Toggle
	remToolTog    *widget.Toggle
	noWheelSzTog  *widget.Toggle
	pinRestTog    *widget.Toggle
	pinTaskTog    *widget.Toggle
	autoShrinkTog *widget.Toggle
	lsTrimTog     *widget.Toggle
	recSysAudTog  *widget.Toggle
	recMicTog     *widget.Toggle
	fbTog         *widget.Toggle
	gmTog         *widget.Toggle
	mixNumTog     *widget.Toggle
	gamePauseTog  *widget.Toggle
	prtscTog      *widget.Toggle
	expMenuTog    *widget.Toggle
	saveFmtModes  []string
	saveFmtDD     *widget.Dropdown
	recFpsVals    []int
	recFpsDD      *widget.Dropdown
	recQualModes  []string
	recQualDD     *widget.Dropdown
	lsEntryModes  []string
	lsEntryDD     *widget.Dropdown
	pinOrderModes []string
	pinOrderDD    *widget.Dropdown
	ignoreProcEd  *text.Editor
	hwTestBt      widget.Button
	hwTestMsg     string

	// Sub-tab 5: Pluggable AI Providers & .sgconf Migration
	aiProvModes []string
	aiProvDD    *widget.Dropdown
	aiBaseURL   *text.Editor
	aiModel     *text.Editor
	aiKey       *text.Editor
	aiAppID     *text.Editor
	aiAppSecret *text.Editor
	expConfBt   widget.Button
	impConfBt   widget.Button

	// Sub-tab 6: Built-in GPU Image Viewer & Windows File Associations
	viewerMultiTog     *widget.Toggle
	viewerFreePanTog   *widget.Toggle
	viewerFilmstripTog *widget.Toggle
	viewerWatchTog     *widget.Toggle
	viewerICCTog       *widget.Toggle
	viewerZoomModes    []string
	viewerZoomDD       *widget.Dropdown
	viewerWheelModes   []string
	viewerWheelDD      *widget.Dropdown
	viewerCacheVals    []int
	viewerCacheDD      *widget.Dropdown
	viewerRegBt        widget.Button
	viewerUnregBt      widget.Button
	viewerOpenBt       widget.Button
	viewerAssocReg     bool
	viewerAssocOwned   int
	viewerAssocTotal   int

	// Action bar
	saveBt            widget.Button
	resetBt           widget.Button
	statusText        string
	statusErr         bool
	statusOK          bool
	dirty             bool
	previewed         bool
	nonDefaultCount   int
	shortcutConflicts []config.ShortcutConflict

	// Layout rects (DIP)
	bounds      gfx.Rect
	tabBarR     gfx.Rect
	contentRect gfx.Rect
	footerRect  gfx.Rect
}

func newSettingsPage(ws *Workspace) *settingsPage {
	tr := i18n.Current()
	th := theme.Current()

	p := &settingsPage{
		ws:       ws,
		subTabs:  widget.NewTabStrip(),
		tabSlide: motion.NewFloatTween(0),
	}
	p.subTabs.SetTabs([]string{
		tr.SettingsGeneral,
		tr.SettingsAppearance,
		tr.SettingsHotkeys,
		tr.SettingsTranslate, i18n.Tr("截图与贴图"), i18n.Tr("AI 与迁移"), i18n.Tr("看图器"),
	}, 0, th)
	p.subTabs.OnSelect = func(idx int) {
		if idx == 0 {
			p.refreshIndexStatusAsync()
		}
		if idx == 6 {
			p.refreshViewerAssoc()
		}
		p.closeAllDropdowns()
		p.stopAllHotkeyRec()
		p.scroller.SetImmediate(0)
		p.tabSlide.SetImmediate(14)
		p.tabSlide.To(0, motion.DurPageSlide, motion.EaseOutCubic, theme.Current().ReducedMotion)
		ws.invalidate()
	}

	markDirty := func() {
		p.dirty = true
		p.statusOK = false
		p.statusErr = false
		p.statusText = i18n.Current().SettingsUnsaved
		ws.invalidate()
	}

	// Sub-tab 0: General
	p.langCodes = []i18n.Lang{i18n.Auto, i18n.ZhCN, i18n.En}
	p.langDD = widget.NewDropdown([]string{tr.LangAuto, tr.LangZhCN, tr.LangEn}, 0)
	p.langDD.OnChange = func(int) { markDirty() }

	p.autoTog = widget.NewToggle(false)
	p.autoTog.OnChange = func(bool) { markDirty() }
	p.histTog = widget.NewToggle(true)
	p.histTog.OnChange = func(bool) { markDirty() }
	p.clipTog = widget.NewToggle(true)
	p.clipTog.OnChange = func(bool) { markDirty() }
	p.clipLimitEd = text.New(text.Config{
		Placeholder: strconv.Itoa(cliphist.DefaultLimit),
		OnChange:    func(string) { markDirty() },
	})
	p.trayLiveTog = widget.NewToggle(true)
	p.trayLiveTog.OnChange = func(bool) { markDirty() }
	p.launcherTog = widget.NewToggle(true)
	p.launcherTog.OnChange = func(bool) { markDirty() }
	p.launcherIdxTog = widget.NewToggle(true)
	p.launcherIdxTog.OnChange = func(bool) { markDirty() }
	p.fsHiddenTog = widget.NewToggle(false)
	p.fsHiddenTog.OnChange = func(bool) { markDirty() }
	p.fsSystemTog = widget.NewToggle(false)
	p.fsSystemTog.OnChange = func(bool) { markDirty() }
	p.fsPinyinTog = widget.NewToggle(true)
	p.fsPinyinTog.OnChange = func(bool) { markDirty() }
	p.fsExcludeEd = text.New(text.Config{
		Placeholder: `C:\Windows\WinSxS; D:\Temp`,
		OnChange:    func(string) { markDirty() },
	})

	p.launcherOpenBt = widget.Button{Kind: widget.ButtonStandard, Text: i18n.Tr("打开启动器"), OnClick: func() {
		if ws.opts.OnOpenLauncher != nil {
			ws.opts.OnOpenLauncher()
		}
	}}
	p.idxInstallBt = widget.Button{Kind: widget.ButtonPrimary, Text: i18n.Tr("安装索引服务"), OnClick: func() {
		if ws.opts.OnInstallIndexService == nil {
			return
		}
		if err := ws.opts.OnInstallIndexService(); err != nil {
			p.statusText = i18n.Tr("启动安装失败：") + err.Error()
			p.statusErr = true
			p.statusOK = false
		} else {
			p.statusText = i18n.Tr("请在弹出的系统确认窗口中确认操作…")
			p.statusErr = false
			p.statusOK = true
			go func() {
				time.Sleep(1800 * time.Millisecond)
				p.refreshIndexStatusAsync()
			}()
		}
		ws.invalidate()
	}}
	p.idxUninstallBt = widget.Button{Kind: widget.ButtonStandard, Text: i18n.Tr("卸载服务"), OnClick: func() {
		if ws.opts.OnUninstallIndexService == nil {
			return
		}
		if err := ws.opts.OnUninstallIndexService(); err != nil {
			p.statusText = i18n.Tr("卸载服务失败：") + err.Error()
			p.statusErr = true
			p.statusOK = false
		} else {
			p.statusText = i18n.Tr("请在弹出的系统确认窗口中确认卸载…")
			p.statusErr = false
			p.statusOK = true
			go func() {
				time.Sleep(1500 * time.Millisecond)
				p.refreshIndexStatusAsync()
			}()
		}
		ws.invalidate()
	}}
	p.idxRefreshBt = widget.Button{Kind: widget.ButtonStandard, Text: i18n.Tr("刷新状态"), OnClick: func() {
		p.refreshIndexStatusAsync()
	}}
	p.shortcutRegBt = widget.Button{Kind: widget.ButtonStandard, Text: i18n.Tr("注册 / 管理快捷项"), OnClick: func() {
		if ws.opts.OnOpenLauncherRegister != nil {
			ws.opts.OnOpenLauncherRegister()
		}
	}}

	// Sub-tab 1: Appearance & Motion (live preview!)
	p.themeModes = []string{"auto", "light", "dark"}
	p.themeDD = widget.NewDropdown([]string{tr.ThemeAuto, tr.ThemeLight, tr.ThemeDark}, 0)
	p.backdropModes = []string{"mica", "acrylic", "opaque"}
	p.backdropDD = widget.NewDropdown([]string{tr.BackdropMica, tr.BackdropAcrylic, tr.BackdropOpaque}, 0)
	p.accentModes = []string{"system", "default"}
	p.accentDD = widget.NewDropdown([]string{tr.AccentSystem, tr.AccentDefault}, 0)
	p.animModes = []string{"auto", "on", "off"}
	p.animDD = widget.NewDropdown([]string{tr.AnimAuto, tr.AnimOn, tr.AnimOff}, 0)

	livePreview := func(int) {
		p.previewed = true
		ApplyAppearance(p.currentAppearance())
		markDirty()
	}
	p.themeDD.OnChange = livePreview
	p.backdropDD.OnChange = livePreview
	p.accentDD.OnChange = livePreview
	p.animDD.OnChange = livePreview

	// Sub-tab 2: Hotkeys
	defs := []struct {
		label string
		ptr   func(*config.Hotkeys) *string
	}{
		{tr.ActionScreenshotOCR, func(h *config.Hotkeys) *string { return &h.ScreenshotOCR }},
		{tr.ActionSilentOCR, func(h *config.Hotkeys) *string { return &h.SilentOCR }},
		{tr.ActionScreenshotTranslate, func(h *config.Hotkeys) *string { return &h.ScreenshotTranslate }},
		{tr.ActionSelectionTranslate, func(h *config.Hotkeys) *string { return &h.SelectionTranslate }},
		{tr.ActionInputTranslate, func(h *config.Hotkeys) *string { return &h.InputTranslate }},
		{tr.ActionClipboardHistory, func(h *config.Hotkeys) *string { return &h.ClipboardHistory }},
		{i18n.Tr("区域截图"), func(h *config.Hotkeys) *string { return &h.InteractiveCapture }},
		{i18n.Tr("自定义截图"), func(h *config.Hotkeys) *string { return &h.CustomCapture }},
		{i18n.Tr("截图并直接复制"), func(h *config.Hotkeys) *string { return &h.CaptureAndCopy }},
		{i18n.Tr("贴图 (剪贴板)"), func(h *config.Hotkeys) *string { return &h.PinClipboard }},
		{i18n.Tr("恢复最近关闭贴图"), func(h *config.Hotkeys) *string { return &h.RestoreClosedPin }},
		{i18n.Tr("切换贴图分组"), func(h *config.Hotkeys) *string { return &h.SwitchPinGroup }},
		{tr.ActionMinimizeToTray, func(h *config.Hotkeys) *string { return &h.MinimizeToTray }},
		{tr.ActionRestoreAllTray, func(h *config.Hotkeys) *string { return &h.RestoreAllTrayWindows }},
		{tr.ActionQuickLauncher, func(h *config.Hotkeys) *string { return &h.QuickLauncher }},
	}
	p.liveOSWarn = make([]string, len(defs))
	for idx, d := range defs {
		rowIdx := idx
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
			if rowIdx < len(p.liveOSWarn) {
				if val != "" && ws.opts.ProbeHotkey != nil {
					p.liveOSWarn[rowIdx] = ws.opts.ProbeHotkey(val)
				} else {
					p.liveOSWarn[rowIdx] = ""
				}
			}
			markDirty()
		}
		hb.OnReason = func(reason string) {
			p.statusText = reason
			p.statusErr = reason != ""
			p.statusOK = false
			ws.invalidate()
		}
		p.hotkeys = append(p.hotkeys, hotkeyRow{label: d.label, ptr: d.ptr, box: hb})
	}

	// Sub-tab 3: Translate
	p.langs = translate.Targets
	langNames := make([]string, len(p.langs))
	for i, l := range p.langs {
		langNames[i] = l.Name()
	}
	p.targetDD = widget.NewDropdown(langNames, 0)
	p.targetDD.OnChange = func(int) { markDirty() }

	p.baiduID = text.New(text.Config{
		Placeholder: "2024xxxxxxxx",
		OnChange:    func(string) { markDirty() },
	})
	p.baiduKey = text.New(text.Config{
		Password:    true,
		PasswordEye: true,
		Placeholder: "••••••••••••••••",
		OnChange:    func(string) { markDirty() },
	})
	p.applyKeyBt = widget.Button{
		Kind:    widget.ButtonLink,
		Text:    tr.BaiduApplyKey,
		OnClick: func() { openURL(baiduSignupURL) },
	}

	p.proxyDD = widget.NewDropdown([]string{tr.ProxySystem, tr.ProxyDirect, tr.ProxyCustom}, 0)
	p.proxyURL = text.New(text.Config{
		Placeholder: "http://127.0.0.1:7890",
		OnChange:    func(string) { markDirty() },
	})
	p.proxyDD.OnChange = func(i int) {
		p.proxyURL.SetReadOnly(i != 2)
		if i == 2 && ws.win != nil {
			p.proxyURL.Focus(ws.win, true, theme.Current().ReducedMotion)
		}
		markDirty()
	}

	p.testBt = widget.Button{
		Kind:    widget.ButtonStandard,
		Icon:    icons.Globe,
		Text:    tr.SettingsTest,
		OnClick: p.runTestBaidu,
	}

	p.saveBt = widget.Button{
		Kind:    widget.ButtonPrimary,
		Icon:    icons.Check,
		Text:    tr.SettingsSave,
		OnClick: p.save,
	}
	p.resetBt = widget.Button{
		Kind:    widget.ButtonStandard,
		Icon:    icons.Refresh,
		Text:    tr.SettingsReset,
		OnClick: p.resetChanges,
	}

	// Sub-tab 4: Capture / Pin / Recorder / FloatBall / GlobalMouse
	p.uiaTog = widget.NewToggle(true)
	p.uiaTog.OnChange = func(bool) { markDirty() }
	p.incCurTog = widget.NewToggle(false)
	p.incCurTog.OnChange = func(bool) { markDirty() }
	p.clampAnnTog = widget.NewToggle(true)
	p.clampAnnTog.OnChange = func(bool) { markDirty() }
	p.remToolTog = widget.NewToggle(false)
	p.remToolTog.OnChange = func(bool) { markDirty() }
	p.noWheelSzTog = widget.NewToggle(false)
	p.noWheelSzTog.OnChange = func(bool) { markDirty() }
	p.pinRestTog = widget.NewToggle(true)
	p.pinRestTog.OnChange = func(bool) { markDirty() }
	p.pinTaskTog = widget.NewToggle(true)
	p.pinTaskTog.OnChange = func(bool) { markDirty() }
	p.autoShrinkTog = widget.NewToggle(true)
	p.autoShrinkTog.OnChange = func(bool) { markDirty() }
	p.lsTrimTog = widget.NewToggle(true)
	p.lsTrimTog.OnChange = func(bool) { markDirty() }
	p.recSysAudTog = widget.NewToggle(true)
	p.recSysAudTog.OnChange = func(bool) { markDirty() }
	p.recMicTog = widget.NewToggle(true)
	p.recMicTog.OnChange = func(bool) { markDirty() }
	p.fbTog = widget.NewToggle(false)
	p.fbTog.OnChange = func(bool) { markDirty() }
	p.gmTog = widget.NewToggle(true)
	p.gmTog.OnChange = func(bool) { markDirty() }
	p.mixNumTog = widget.NewToggle(true)
	p.mixNumTog.OnChange = func(bool) { markDirty() }
	p.gamePauseTog = widget.NewToggle(true)
	p.gamePauseTog.OnChange = func(bool) { markDirty() }
	p.saveFmtModes = []string{"png", "jpg", "webp", "bmp", "tiff"}
	p.saveFmtDD = widget.NewDropdown([]string{i18n.Tr("PNG (无损)"), "JPG", "WebP", "BMP", "TIFF"}, 0)
	p.saveFmtDD.OnChange = func(int) { markDirty() }
	p.recFpsVals = []int{16, 24, 30, 60}
	p.recFpsDD = widget.NewDropdown([]string{"16 FPS", "24 FPS", "30 FPS", "60 FPS"}, 1)
	p.recFpsDD.OnChange = func(int) { markDirty() }
	p.recQualModes = []string{"light", "standard", "original"}
	p.recQualDD = widget.NewDropdown([]string{i18n.Tr("轻量"), i18n.Tr("标准"), i18n.Tr("原画")}, 1)
	p.recQualDD.OnChange = func(int) { markDirty() }
	p.lsEntryModes = []string{"vertical", "horizontal", "manual"}
	p.lsEntryDD = widget.NewDropdown([]string{i18n.Tr("纵向滚动"), i18n.Tr("横向滚动"), i18n.Tr("手动拼接")}, 0)
	p.lsEntryDD.OnChange = func(int) { markDirty() }
	p.pinOrderModes = []string{"closed", "created"}
	p.pinOrderDD = widget.NewDropdown([]string{i18n.Tr("按最近关闭"), i18n.Tr("按创建时间")}, 0)
	p.pinOrderDD.OnChange = func(int) { markDirty() }
	p.ignoreProcEd = text.New(text.Config{
		Placeholder: "keepass.exe, 1password.exe",
		OnChange:    func(string) { markDirty() },
	})
	p.prtscTog = widget.NewToggle(false)
	p.prtscTog.OnChange = func(on bool) {
		markDirty()
		if ws.opts.OnPrtScTakeover != nil {
			_ = ws.opts.OnPrtScTakeover(on)
		}
	}
	p.expMenuTog = widget.NewToggle(false)
	p.expMenuTog.OnChange = func(on bool) {
		markDirty()
		if ws.opts.OnExplorerMenu != nil {
			_ = ws.opts.OnExplorerMenu(on)
		}
	}
	p.hwTestBt = widget.Button{Kind: widget.ButtonStandard, Text: i18n.Tr("测试 GPU 录屏加速"), OnClick: func() {
		if ws.opts.OnTestHWAccel == nil {
			return
		}
		p.hwTestMsg = i18n.Tr("测试中...")
		ws.invalidate()
		go func() {
			err := ws.opts.OnTestHWAccel()
			Post(func() {
				if err == nil {
					p.hwTestMsg = i18n.Tr("GPU 硬件加速可用")
				} else {
					p.hwTestMsg = i18n.Tr("将自动改用软件录屏")
				}
				ws.invalidate()
			})
		}()
	}}

	// Sub-tab 5: AI Providers & .sgconf Export/Import
	p.aiProvModes = []string{"openai", "baidu", "youdao"}
	p.aiProvDD = widget.NewDropdown([]string{i18n.Tr("OpenAI 兼容接口"), i18n.Tr("百度翻译"), i18n.Tr("有道智云")}, 0)
	p.aiProvDD.OnChange = func(int) { markDirty() }
	p.aiBaseURL = text.New(text.Config{Placeholder: "https://api.openai.com/v1", OnChange: func(string) { markDirty() }})
	p.aiModel = text.New(text.Config{Placeholder: "gpt-4o-mini", OnChange: func(string) { markDirty() }})
	p.aiKey = text.New(text.Config{Placeholder: i18n.Tr("API Key（本地服务可留空）"), Password: true, PasswordEye: true, OnChange: func(string) { markDirty() }})
	p.aiAppID = text.New(text.Config{Placeholder: i18n.Tr("应用 App ID（有道智云 / 百度）"), OnChange: func(string) { markDirty() }})
	p.aiAppSecret = text.New(text.Config{Placeholder: i18n.Tr("应用密钥 App Secret"), Password: true, PasswordEye: true, OnChange: func(string) { markDirty() }})
	p.expConfBt = widget.Button{Kind: widget.ButtonStandard, Text: i18n.Tr("导出 .sgconf"), OnClick: func() {
		cfg, err := p.collect()
		if err != nil {
			return
		}
		if data, err := config.ExportSparseConfig(cfg); err == nil {
			if path, ok, _ := save.ShowClassicSaveDialog("", "snipglyph.sgconf"); ok {
				_ = os.WriteFile(path, data, 0o644)
				p.statusText = i18n.Tr("配置已导出")
				p.statusOK = true
				ws.invalidate()
			}
		}
	}}
	p.impConfBt = widget.Button{Kind: widget.ButtonStandard, Text: i18n.Tr("导入 .sgconf"), OnClick: func() {
		if path, ok, _ := save.ShowOpenFileDialog("", i18n.Tr("导入 .sgconf 配置"), i18n.Tr("SnipGlyph 配置文件 (*.sgconf;*.json)"), "*.sgconf;*.json"); ok {
			if raw, err := os.ReadFile(path); err == nil {
				if merged, err := config.ImportSparseConfig(p.currentConfig(), raw); err == nil && ws.opts.SaveSettings != nil {
					_, _ = ws.opts.SaveSettings(merged, p.autoTog.Checked)
					p.reloadFromConfig()
					p.statusText = i18n.Tr("配置已导入并生效")
					p.statusOK = true
					ws.invalidate()
				}
			}
		}
	}}

	// Sub-tab 6: Built-in GPU Image Viewer
	p.viewerMultiTog = widget.NewToggle(false)
	p.viewerMultiTog.OnChange = func(bool) { markDirty() }
	p.viewerFreePanTog = widget.NewToggle(true)
	p.viewerFreePanTog.OnChange = func(bool) { markDirty() }
	p.viewerFilmstripTog = widget.NewToggle(true)
	p.viewerFilmstripTog.OnChange = func(bool) { markDirty() }
	p.viewerWatchTog = widget.NewToggle(true)
	p.viewerWatchTog.OnChange = func(bool) { markDirty() }
	p.viewerICCTog = widget.NewToggle(true)
	p.viewerICCTog.OnChange = func(bool) { markDirty() }

	p.viewerZoomModes = []string{"auto", "fit", "lock", "fill", "width", "height", "actual"}
	p.viewerZoomDD = widget.NewDropdown([]string{
		i18n.Tr("自动适应"), i18n.Tr("适应窗口"), i18n.Tr("锁定缩放"),
		i18n.Tr("填充窗口"), i18n.Tr("适应宽度"), i18n.Tr("适应高度"), i18n.Tr("实际像素 1:1"),
	}, 0)
	p.viewerZoomDD.OnChange = func(int) { markDirty() }

	p.viewerWheelModes = []string{"zoom", "nav"}
	p.viewerWheelDD = widget.NewDropdown([]string{i18n.Tr("缩放视图"), i18n.Tr("切换上下张")}, 0)
	p.viewerWheelDD.OnChange = func(int) { markDirty() }

	p.viewerCacheVals = []int{128, 256, 512, 1024}
	p.viewerCacheDD = widget.NewDropdown([]string{"128 MB", "256 MB", "512 MB", "1024 MB"}, 1)
	p.viewerCacheDD.OnChange = func(int) { markDirty() }

	p.viewerRegBt = widget.Button{Kind: widget.ButtonPrimary, Text: i18n.Tr("设为默认看图器"), OnClick: func() {
		if ws.opts.OnRegisterViewerAssoc == nil {
			return
		}
		if err := ws.opts.OnRegisterViewerAssoc(); err != nil {
			p.statusText = i18n.Tr("注册失败：") + err.Error()
			p.statusErr = true
			p.statusOK = false
		} else {
			p.refreshViewerAssoc()
			p.statusText = i18n.Tr("已注册，请在系统默认应用中确认")
			p.statusErr = false
			p.statusOK = true
		}
		ws.invalidate()
	}}
	p.viewerUnregBt = widget.Button{Kind: widget.ButtonStandard, Text: i18n.Tr("取消关联"), OnClick: func() {
		if ws.opts.OnUnregisterViewerAssoc == nil {
			return
		}
		if err := ws.opts.OnUnregisterViewerAssoc(); err != nil {
			p.statusText = i18n.Tr("取消关联失败：") + err.Error()
			p.statusErr = true
			p.statusOK = false
		} else {
			p.refreshViewerAssoc()
			p.statusText = i18n.Tr("已取消看图器文件关联")
			p.statusErr = false
			p.statusOK = true
		}
		ws.invalidate()
	}}
	p.viewerOpenBt = widget.Button{Kind: widget.ButtonStandard, Text: i18n.Tr("打开看图器"), OnClick: func() {
		if ws.opts.OnOpenViewerFiles != nil {
			ws.opts.OnOpenViewerFiles(nil)
		}
	}}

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
	p.shortcutConflicts = config.DetectShortcutConflicts(cfg.Suite.BuiltInShortcuts)
	p.refreshViewerAssoc()
}

func (p *settingsPage) refreshViewerAssoc() {
	if p.ws != nil && p.ws.opts.ViewerAssocStatus != nil {
		p.viewerAssocReg, p.viewerAssocOwned, p.viewerAssocTotal = p.ws.opts.ViewerAssocStatus()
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

func (p *settingsPage) reloadFromConfig() {
	cfg := p.currentConfig()
	autoOn := false
	if p.ws.opts.AutostartStatus != nil {
		autoOn = p.ws.opts.AutostartStatus()
	}
	p.origAppear = cfg.Appearance
	p.previewed = false
	p.dirty = false
	p.statusText = ""
	p.statusErr = false
	p.statusOK = false
	p.refreshCachedStats(cfg)

	p.langDD.Selected = max(0, slices.Index(p.langCodes, i18n.Parse(cfg.Language)))
	instant := &theme.Theme{ReducedMotion: true}
	p.autoTog.SetChecked(autoOn, instant)
	p.histTog.SetChecked(cfg.History.Enabled, instant)
	p.clipTog.SetChecked(cfg.Clipboard.Enabled, instant)
	clipLim := cfg.Clipboard.Limit
	if clipLim <= 0 {
		clipLim = cliphist.DefaultLimit
	}
	p.clipLimitEd.SetText(strconv.Itoa(clipLim))
	p.trayLiveTog.SetChecked(cfg.Suite.TrayMin.LivePreview, instant)
	p.launcherTog.SetChecked(cfg.Launcher.Enabled, instant)
	p.launcherIdxTog.SetChecked(cfg.Launcher.UseIndexService, instant)
	p.fsHiddenTog.SetChecked(cfg.Launcher.HideHidden, instant)
	p.fsSystemTog.SetChecked(cfg.Launcher.HideSystem, instant)
	p.fsPinyinTog.SetChecked(!cfg.Launcher.DisablePinyin, instant)
	p.fsExcludeEd.SetText(strings.Join(cfg.Launcher.ExcludeFolders, "; "))
	p.refreshIndexStatusAsync()

	p.themeDD.Selected = max(0, slices.Index(p.themeModes, cfg.Appearance.Theme))
	p.backdropDD.Selected = max(0, slices.Index(p.backdropModes, cfg.Appearance.Backdrop))
	p.accentDD.Selected = max(0, slices.Index(p.accentModes, cfg.Appearance.Accent))
	p.animDD.Selected = max(0, slices.Index(p.animModes, cfg.Appearance.Animations))

	for i, hk := range p.hotkeys {
		hk.box.Value = *hk.ptr(&cfg.Hotkeys)
		if i < len(p.liveOSWarn) {
			p.liveOSWarn[i] = ""
		}
	}

	p.targetDD.Selected = max(0, slices.Index(p.langs, translate.Lang(cfg.Translate.TargetLang)))
	p.baiduID.SetText(cfg.Translate.Baidu.AppID)
	p.baiduKey.SetText(string(cfg.Translate.Baidu.Key))

	proxyIdx := 0
	customURL := ""
	switch cfg.Translate.Baidu.Proxy {
	case "":
		proxyIdx = 0
	case "direct":
		proxyIdx = 1
	default:
		proxyIdx = 2
		customURL = cfg.Translate.Baidu.Proxy
	}
	p.proxyDD.Selected = proxyIdx
	p.proxyURL.SetText(customURL)
	p.proxyURL.SetReadOnly(proxyIdx != 2)

	p.uiaTog.SetChecked(cfg.Suite.Capture.AutoDetectElements, instant)
	p.incCurTog.SetChecked(cfg.Suite.Capture.IncludeCursor, instant)
	p.clampAnnTog.SetChecked(cfg.Suite.Capture.ClampAnnotToSelection, instant)
	p.remToolTog.SetChecked(cfg.Suite.Capture.RememberAnnotTool, instant)
	p.noWheelSzTog.SetChecked(cfg.Suite.Capture.DisableWheelToolResize, instant)
	p.pinRestTog.SetChecked(cfg.Suite.Pin.RestoreOnStartup, instant)
	p.pinTaskTog.SetChecked(cfg.Suite.Pin.UnpinnedShowsTaskbar, instant)
	p.autoShrinkTog.SetChecked(cfg.Suite.Pin.AutoShrinkOversized, instant)
	p.lsTrimTog.SetChecked(cfg.Suite.LongShot.AutoTrim, instant)
	p.recSysAudTog.SetChecked(cfg.Suite.Recorder.RecordSystemAudio, instant)
	p.recMicTog.SetChecked(cfg.Suite.Recorder.RecordMic, instant)
	p.fbTog.SetChecked(cfg.Suite.FloatBall.Enabled, instant)
	p.gmTog.SetChecked(cfg.Suite.GlobalMouse.Enabled, instant)
	p.mixNumTog.SetChecked(cfg.Suite.MixNumpad, instant)
	p.gamePauseTog.SetChecked(cfg.Suite.PauseInFullscreenGame, instant)
	p.prtscTog.SetChecked(cfg.Suite.PrtScTakeover, instant)
	p.expMenuTog.SetChecked(cfg.Suite.ExplorerContextMenu, instant)
	p.saveFmtDD.Selected = max(0, slices.Index(p.saveFmtModes, strings.ToLower(cfg.Suite.Save.DefaultFormat)))
	fpsIdx := slices.Index(p.recFpsVals, cfg.Suite.Recorder.FPS)
	if fpsIdx < 0 {
		fpsIdx = 1
	}
	p.recFpsDD.Selected = fpsIdx
	p.recQualDD.Selected = max(0, slices.Index(p.recQualModes, cfg.Suite.Recorder.Quality))
	p.lsEntryDD.Selected = max(0, slices.Index(p.lsEntryModes, cfg.Suite.LongShot.EntryBehavior))
	p.pinOrderDD.Selected = max(0, slices.Index(p.pinOrderModes, cfg.Suite.Pin.RestoreOrder))
	p.ignoreProcEd.SetText(strings.Join(cfg.Suite.ProcessIgnoreList, ", "))
	p.aiProvDD.Selected = max(0, slices.Index(p.aiProvModes, cfg.Suite.AI.Provider))
	p.aiBaseURL.SetText(cfg.Suite.AI.BaseURL)
	p.aiModel.SetText(cfg.Suite.AI.Model)
	p.aiKey.SetText(string(cfg.Suite.AI.APIKey))
	p.aiAppID.SetText(cfg.Suite.AI.AppID)
	p.aiAppSecret.SetText(string(cfg.Suite.AI.AppSecret))

	p.viewerMultiTog.SetChecked(cfg.Suite.Viewer.MultiWindow, instant)
	p.viewerFreePanTog.SetChecked(cfg.Suite.Viewer.FreePan, instant)
	p.viewerFilmstripTog.SetChecked(cfg.Suite.Viewer.ShowFilmstrip, instant)
	p.viewerWatchTog.SetChecked(cfg.Suite.Viewer.WatchDirectory, instant)
	p.viewerICCTog.SetChecked(cfg.Suite.Viewer.ColorManagement, instant)
	p.viewerZoomDD.Selected = max(0, slices.Index(p.viewerZoomModes, strings.ToLower(cfg.Suite.Viewer.DefaultZoomMode)))
	p.viewerWheelDD.Selected = max(0, slices.Index(p.viewerWheelModes, strings.ToLower(cfg.Suite.Viewer.WheelAction)))
	cacheIdx := slices.Index(p.viewerCacheVals, cfg.Suite.Viewer.CacheMemoryMB)
	if cacheIdx < 0 {
		cacheIdx = 1
	}
	p.viewerCacheDD.Selected = cacheIdx
}

func (p *settingsPage) reloadLabels() {
	tr := i18n.Current()
	th := theme.Current()
	p.subTabs.SetTabs([]string{
		tr.SettingsGeneral,
		tr.SettingsAppearance,
		tr.SettingsHotkeys,
		tr.SettingsTranslate, i18n.Tr("截图与贴图"), i18n.Tr("AI 与迁移"), i18n.Tr("看图器"),
	}, p.subTabs.Active, th)

	p.langDD.Items = []string{tr.LangAuto, tr.LangZhCN, tr.LangEn}
	p.themeDD.Items = []string{tr.ThemeAuto, tr.ThemeLight, tr.ThemeDark}
	p.backdropDD.Items = []string{tr.BackdropMica, tr.BackdropAcrylic, tr.BackdropOpaque}
	p.accentDD.Items = []string{tr.AccentSystem, tr.AccentDefault}
	p.animDD.Items = []string{tr.AnimAuto, tr.AnimOn, tr.AnimOff}
	p.proxyDD.Items = []string{tr.ProxySystem, tr.ProxyDirect, tr.ProxyCustom}

	langNames := make([]string, len(p.langs))
	for i, l := range p.langs {
		langNames[i] = l.Name()
	}
	p.targetDD.Items = langNames

	hkLabels := []string{
		tr.ActionScreenshotOCR,
		tr.ActionSilentOCR,
		tr.ActionScreenshotTranslate,
		tr.ActionSelectionTranslate,
		tr.ActionInputTranslate,
		tr.ActionClipboardHistory, i18n.Tr("区域截图"), i18n.Tr("自定义截图"), i18n.Tr("截图并直接复制"), i18n.Tr("贴图 (剪贴板)"), i18n.Tr("恢复最近关闭贴图"), i18n.Tr("切换贴图分组"), tr.ActionMinimizeToTray,
		tr.ActionRestoreAllTray,
		tr.ActionQuickLauncher,
	}
	for i := range p.hotkeys {
		if i < len(hkLabels) {
			p.hotkeys[i].label = hkLabels[i]
		}
		p.hotkeys[i].box.EmptyLabel = tr.HotkeyUnset
		p.hotkeys[i].box.PromptLabel = tr.SettingsKeyHint
	}

	p.applyKeyBt.Text = tr.BaiduApplyKey
	p.testBt.Text = tr.SettingsTest
	p.saveBt.Text = tr.SettingsSave
	p.resetBt.Text = tr.SettingsReset
	p.viewerZoomDD.Items = []string{
		i18n.Tr("自动适应"), i18n.Tr("适应窗口"), i18n.Tr("锁定缩放"),
		i18n.Tr("填充窗口"), i18n.Tr("适应宽度"), i18n.Tr("适应高度"), i18n.Tr("实际像素 1:1"),
	}
	p.viewerWheelDD.Items = []string{i18n.Tr("缩放视图"), i18n.Tr("切换上下张")}
	p.viewerRegBt.Text = i18n.Tr("设为默认看图器")
	p.viewerUnregBt.Text = i18n.Tr("取消关联")
	p.viewerOpenBt.Text = i18n.Tr("打开看图器")
	p.launcherOpenBt.Text = i18n.Tr("打开启动器")
	p.syncIndexServiceButton()
	p.idxUninstallBt.Text = i18n.Tr("卸载服务")
	p.idxRefreshBt.Text = i18n.Tr("刷新状态")
	p.shortcutRegBt.Text = i18n.Tr("注册 / 管理快捷项")
}

func (p *settingsPage) revertPreviewIfUnsaved() {
	if p.previewed && p.dirty {
		ApplyAppearance(p.origAppear)
		p.previewed = false
	}
}

func (p *settingsPage) resetChanges() {
	p.closeAllDropdowns()
	p.stopAllHotkeyRec()
	p.revertPreviewIfUnsaved()
	p.reloadFromConfig()
	p.ws.invalidate()
}

func (p *settingsPage) currentAppearance() config.Appearance {
	return config.Appearance{
		Theme:      p.themeModes[max(0, min(p.themeDD.Selected, len(p.themeModes)-1))],
		Backdrop:   p.backdropModes[max(0, min(p.backdropDD.Selected, len(p.backdropModes)-1))],
		Accent:     p.accentModes[max(0, min(p.accentDD.Selected, len(p.accentModes)-1))],
		Animations: p.animModes[max(0, min(p.animDD.Selected, len(p.animModes)-1))],
	}
}

func (p *settingsPage) collect() (config.Config, error) {
	tr := i18n.Current()
	cfg := p.currentConfig()
	cfg.Language = string(p.langCodes[max(0, min(p.langDD.Selected, len(p.langCodes)-1))])
	cfg.Appearance = p.currentAppearance()
	cfg.History.Enabled = p.histTog.Checked
	cfg.Clipboard.Enabled = p.clipTog.Checked
	rawClipLim := strings.TrimSpace(p.clipLimitEd.Text())
	if rawClipLim == "" {
		cfg.Clipboard.Limit = cliphist.DefaultLimit
	} else {
		lim, err := strconv.Atoi(rawClipLim)
		if err != nil || lim < 10 || lim > 1000000 {
			return cfg, errors.New(tr.SettingsClipboardLimitErr)
		}
		cfg.Clipboard.Limit = lim
	}
	cfg.Suite.TrayMin.LivePreview = p.trayLiveTog.Checked
	cfg.Launcher.Enabled = p.launcherTog.Checked
	cfg.Launcher.UseIndexService = p.launcherIdxTog.Checked
	cfg.Launcher.HideHidden = p.fsHiddenTog.Checked
	cfg.Launcher.HideSystem = p.fsSystemTog.Checked
	cfg.Launcher.DisablePinyin = !p.fsPinyinTog.Checked
	cfg.Launcher.ExcludeFolders = parseFolderList(p.fsExcludeEd.Text())
	for _, hk := range p.hotkeys {
		*hk.ptr(&cfg.Hotkeys) = hk.box.Value
	}
	if p.targetDD.Selected >= 0 && p.targetDD.Selected < len(p.langs) {
		cfg.Translate.TargetLang = string(p.langs[p.targetDD.Selected])
	}
	b := &cfg.Translate.Baidu
	b.AppID = strings.TrimSpace(p.baiduID.Text())
	b.Key = config.Secret(strings.TrimSpace(p.baiduKey.Text()))
	if (b.AppID == "") != (b.Key == "") {
		return cfg, errors.New(tr.SettingsNeedBothCreds)
	}
	switch p.proxyDD.Selected {
	case 0:
		b.Proxy = ""
	case 1:
		b.Proxy = "direct"
	case 2:
		b.Proxy = strings.TrimSpace(p.proxyURL.Text())
		if b.Proxy == "" {
			return cfg, errors.New(tr.SettingsNeedProxy)
		}
	}
	cfg.Suite.Capture.AutoDetectElements = p.uiaTog.Checked
	cfg.Suite.Capture.IncludeCursor = p.incCurTog.Checked
	cfg.Suite.Capture.ClampAnnotToSelection = p.clampAnnTog.Checked
	cfg.Suite.Capture.RememberAnnotTool = p.remToolTog.Checked
	cfg.Suite.Capture.DisableWheelToolResize = p.noWheelSzTog.Checked
	cfg.Suite.Pin.RestoreOnStartup = p.pinRestTog.Checked
	cfg.Suite.Pin.UnpinnedShowsTaskbar = p.pinTaskTog.Checked
	cfg.Suite.Pin.AutoShrinkOversized = p.autoShrinkTog.Checked
	cfg.Suite.Pin.RestoreOrder = p.pinOrderModes[max(0, min(p.pinOrderDD.Selected, len(p.pinOrderModes)-1))]
	cfg.Suite.LongShot.AutoTrim = p.lsTrimTog.Checked
	cfg.Suite.LongShot.EntryBehavior = p.lsEntryModes[max(0, min(p.lsEntryDD.Selected, len(p.lsEntryModes)-1))]
	cfg.Suite.Save.DefaultFormat = p.saveFmtModes[max(0, min(p.saveFmtDD.Selected, len(p.saveFmtModes)-1))]
	cfg.Suite.Recorder.FPS = p.recFpsVals[max(0, min(p.recFpsDD.Selected, len(p.recFpsVals)-1))]
	cfg.Suite.Recorder.Quality = p.recQualModes[max(0, min(p.recQualDD.Selected, len(p.recQualModes)-1))]
	cfg.Suite.Recorder.RecordSystemAudio = p.recSysAudTog.Checked
	cfg.Suite.Recorder.RecordMic = p.recMicTog.Checked
	cfg.Suite.FloatBall.Enabled = p.fbTog.Checked
	cfg.Suite.FloatBall.PermanentlyClosed = !p.fbTog.Checked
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
	cfg.Suite.AI.Provider = p.aiProvModes[max(0, min(p.aiProvDD.Selected, len(p.aiProvModes)-1))]
	cfg.Suite.AI.BaseURL = strings.TrimSpace(p.aiBaseURL.Text())
	cfg.Suite.AI.Model = strings.TrimSpace(p.aiModel.Text())
	cfg.Suite.AI.APIKey = config.Secret(strings.TrimSpace(p.aiKey.Text()))
	cfg.Suite.AI.AppID = strings.TrimSpace(p.aiAppID.Text())
	cfg.Suite.AI.AppSecret = config.Secret(strings.TrimSpace(p.aiAppSecret.Text()))
	cfg.Suite.Viewer.MultiWindow = p.viewerMultiTog.Checked
	cfg.Suite.Viewer.FreePan = p.viewerFreePanTog.Checked
	cfg.Suite.Viewer.ShowFilmstrip = p.viewerFilmstripTog.Checked
	cfg.Suite.Viewer.WatchDirectory = p.viewerWatchTog.Checked
	cfg.Suite.Viewer.ColorManagement = p.viewerICCTog.Checked
	cfg.Suite.Viewer.DefaultZoomMode = p.viewerZoomModes[max(0, min(p.viewerZoomDD.Selected, len(p.viewerZoomModes)-1))]
	cfg.Suite.Viewer.WheelAction = p.viewerWheelModes[max(0, min(p.viewerWheelDD.Selected, len(p.viewerWheelModes)-1))]
	cfg.Suite.Viewer.CacheMemoryMB = p.viewerCacheVals[max(0, min(p.viewerCacheDD.Selected, len(p.viewerCacheVals)-1))]
	return cfg, nil
}

func (p *settingsPage) save() {
	tr := i18n.Current()
	cfg, err := p.collect()
	if err != nil {
		p.statusText = err.Error()
		p.statusErr = true
		p.statusOK = false
		p.ws.invalidate()
		return
	}
	if p.ws.opts.SaveSettings != nil {
		problems, err := p.ws.opts.SaveSettings(cfg, p.autoTog.Checked)
		if err != nil {
			p.statusText = fmt.Sprintf(tr.SettingsNotSaved, err.Error())
			p.statusErr = true
			p.statusOK = false
			p.ws.invalidate()
			return
		}
		p.dirty = false
		p.previewed = false
		p.origAppear = cfg.Appearance
		for i := range p.liveOSWarn {
			p.liveOSWarn[i] = ""
		}
		p.refreshCachedStats(cfg)
		if len(problems) > 0 {
			p.statusText = fmt.Sprintf(i18n.Current().SettingsSavedWithProblems, strings.Join(problems, "; "))
			p.statusErr = true
			p.statusOK = false
		} else {
			p.statusText = i18n.Current().SettingsSavedOK
			p.statusErr = false
			p.statusOK = true
		}
		p.ws.SyncRecording(cfg.Clipboard.Enabled, cfg.History.Enabled)
		if p.ws.clipP != nil {
			p.ws.clipP.reload(p.ws.clipP.detailID)
		}
		if p.ws.trayP != nil {
			p.ws.trayP.syncLiveToggle(cfg.Suite.TrayMin.LivePreview)
		}
		p.ws.transP.syncEngines()
		p.ws.invalidate()
		return
	}
	p.dirty = false
	p.previewed = false
	p.origAppear = cfg.Appearance
	p.statusText = tr.SettingsSavedOK
	p.statusErr = false
	p.statusOK = true
	p.ws.invalidate()
}

func (p *settingsPage) runTestBaidu() {
	if p.testing || p.ws.opts.TestBaidu == nil {
		return
	}
	tr := i18n.Current()
	cfg, err := p.collect()
	if err != nil {
		p.testStatus = err.Error()
		p.testErr = true
		p.ws.invalidate()
		return
	}
	if !cfg.Translate.Baidu.Configured() {
		p.testStatus = tr.SettingsNeedCredsFirst
		p.testErr = true
		p.ws.invalidate()
		return
	}
	p.testing = true
	p.testBt.Disabled = true
	p.testStatus = tr.SettingsTesting
	p.testErr = false
	p.ws.invalidate()

	go func() {
		ctx, cancel := context.WithTimeout(Context(), 15*time.Second)
		got, err := p.ws.opts.TestBaidu(ctx, cfg.Translate.Baidu)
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

func (p *settingsPage) allDropdowns() []*widget.Dropdown {
	return []*widget.Dropdown{p.langDD, p.themeDD, p.backdropDD, p.accentDD, p.animDD, p.targetDD, p.proxyDD, p.saveFmtDD, p.recFpsDD, p.recQualDD, p.lsEntryDD, p.pinOrderDD, p.aiProvDD, p.viewerZoomDD, p.viewerWheelDD, p.viewerCacheDD}
}

func (p *settingsPage) allViewerToggles() []*widget.Toggle {
	return []*widget.Toggle{p.viewerMultiTog, p.viewerFreePanTog, p.viewerFilmstripTog, p.viewerWatchTog, p.viewerICCTog}
}

func (p *settingsPage) allSuiteToggles() []*widget.Toggle {
	return []*widget.Toggle{
		p.uiaTog, p.incCurTog, p.clampAnnTog, p.remToolTog, p.noWheelSzTog,
		p.pinRestTog, p.pinTaskTog, p.autoShrinkTog, p.lsTrimTog,
		p.recSysAudTog, p.recMicTog, p.fbTog, p.gmTog, p.mixNumTog,
		p.gamePauseTog, p.prtscTog, p.expMenuTog,
	}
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
	return []*text.Editor{p.clipLimitEd, p.fsExcludeEd, p.baiduID, p.baiduKey, p.proxyURL, p.ignoreProcEd, p.aiBaseURL, p.aiModel, p.aiKey, p.aiAppID, p.aiAppSecret}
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

func (p *settingsPage) close() {
	p.stopAllHotkeyRec()
	for _, ed := range p.allEditors() {
		ed.Close()
	}
}

func (p *settingsPage) statusSummary() (hint, count string, isErr bool) {
	// Action bar directly above the bottom status bar already displays p.statusText.
	return "", "", false
}

func (p *settingsPage) layout(r gfx.Rect) {
	p.bounds = r
	const tabH float32 = 36
	const footH float32 = 48

	p.tabBarR = gfx.Rect{X: r.X, Y: r.Y, W: r.W, H: tabH}
	p.subTabs.Bounds = p.tabBarR
	p.contentRect = gfx.Rect{X: r.X, Y: p.tabBarR.Bottom() + 8, W: r.W, H: max(120, r.H-tabH-footH-12)}
	p.footerRect = gfx.Rect{X: r.X, Y: r.Bottom() - footH, W: r.W, H: footH}

	p.saveBt.Bounds = gfx.Rect{X: p.footerRect.Right() - 124, Y: p.footerRect.Y + 8, W: 124, H: 32}
	p.resetBt.Bounds = gfx.Rect{X: p.saveBt.Bounds.X - 96 - 8, Y: p.footerRect.Y + 8, W: 96, H: 32}

	p.layoutControls()
}

func (p *settingsPage) layoutControls() {
	// Reset hidden controls so stale rects never intercept clicks on another sub-tab.
	for _, dd := range p.allDropdowns() {
		dd.Bounds = gfx.Rect{}
	}
	p.autoTog.Bounds, p.histTog.Bounds, p.clipTog.Bounds, p.trayLiveTog.Bounds = gfx.Rect{}, gfx.Rect{}, gfx.Rect{}, gfx.Rect{}
	p.launcherTog.Bounds, p.launcherIdxTog.Bounds = gfx.Rect{}, gfx.Rect{}
	p.fsHiddenTog.Bounds, p.fsSystemTog.Bounds, p.fsPinyinTog.Bounds = gfx.Rect{}, gfx.Rect{}, gfx.Rect{}
	p.launcherOpenBt.Bounds, p.idxInstallBt.Bounds, p.idxUninstallBt.Bounds, p.idxRefreshBt.Bounds = gfx.Rect{}, gfx.Rect{}, gfx.Rect{}, gfx.Rect{}
	p.shortcutRegBt.Bounds = gfx.Rect{}
	for _, hk := range p.hotkeys {
		hk.box.Bounds = gfx.Rect{}
	}
	for _, ed := range p.allEditors() {
		ed.SetBounds(gfx.Rect{})
	}
	p.applyKeyBt.Bounds = gfx.Rect{}
	p.testBt.Bounds = gfx.Rect{}
	for _, tg := range p.allSuiteToggles() {
		tg.Bounds = gfx.Rect{}
	}
	for _, tg := range p.allViewerToggles() {
		tg.Bounds = gfx.Rect{}
	}
	p.hwTestBt.Bounds, p.expConfBt.Bounds, p.impConfBt.Bounds = gfx.Rect{}, gfx.Rect{}, gfx.Rect{}
	p.viewerRegBt.Bounds, p.viewerUnregBt.Bounds, p.viewerOpenBt.Bounds = gfx.Rect{}, gfx.Rect{}, gfx.Rect{}

	r := p.contentRect
	x := r.X + 2
	w := max(220, motion.ContentRect(r).W-2) // cards stop at the scrollbar gutter
	y := r.Y + 6 - p.scroller.Offset() + p.tabSlide.Value()

	switch p.subTabs.Active {
	case 0: // General
		p.langDD.Bounds = gfx.Rect{X: x + w - 190 - 16, Y: y + 11, W: 190, H: 32}
		y += 62
		p.autoTog.Bounds = gfx.Rect{X: x + w - 44 - 16, Y: y + 17, W: 44, H: 22}
		y += 58
		p.histTog.Bounds = gfx.Rect{X: x + w - 44 - 16, Y: y + 17, W: 44, H: 22}
		y += 58
		p.clipTog.Bounds = gfx.Rect{X: x + w - 44 - 16, Y: y + 17, W: 44, H: 22}
		y += 58
		p.clipLimitEd.SetBounds(gfx.Rect{X: x + w - 128 - 16, Y: y + 11, W: 128, H: 32})
		y += 58
		p.trayLiveTog.Bounds = gfx.Rect{X: x + w - 44 - 16, Y: y + 17, W: 44, H: 22}
		y += 66 // section header gap
		y += 26 // section header height
		p.launcherTog.Bounds = gfx.Rect{X: x + w - 44 - 16, Y: y + 17, W: 44, H: 22}
		y += 58
		p.launcherIdxTog.Bounds = gfx.Rect{X: x + w - 44 - 16, Y: y + 17, W: 44, H: 22}
		y += 58
		p.fsHiddenTog.Bounds = gfx.Rect{X: x + w - 44 - 16, Y: y + 17, W: 44, H: 22}
		y += 58
		p.fsSystemTog.Bounds = gfx.Rect{X: x + w - 44 - 16, Y: y + 17, W: 44, H: 22}
		y += 58
		p.fsPinyinTog.Bounds = gfx.Rect{X: x + w - 44 - 16, Y: y + 17, W: 44, H: 22}
		y += 58
		p.fsExcludeEd.SetBounds(gfx.Rect{X: x + w - 300 - 16, Y: y + 11, W: 300, H: 32})
		y += 58
		// Index service status card (height 92) with action buttons on bottom row
		btnY := y + 48
		bx := x + 16
		p.launcherOpenBt.Bounds = gfx.Rect{X: bx, Y: btnY, W: 102, H: 30}
		bx += 110
		p.idxInstallBt.Bounds = gfx.Rect{X: bx, Y: btnY, W: 156, H: 30}
		bx += 164
		p.idxUninstallBt.Bounds = gfx.Rect{X: bx, Y: btnY, W: 108, H: 30}
		bx += 116
		p.idxRefreshBt.Bounds = gfx.Rect{X: bx, Y: btnY, W: 100, H: 30}
		y += 100
		p.shortcutRegBt.Bounds = gfx.Rect{X: x + w - 146 - 16, Y: y + 12, W: 146, H: 30}
		p.scroller.SetBounds(980, r.H)

	case 1: // Appearance & Motion
		p.themeDD.Bounds = gfx.Rect{X: x + w - 200 - 16, Y: y + 11, W: 200, H: 32}
		y += 60
		p.backdropDD.Bounds = gfx.Rect{X: x + w - 200 - 16, Y: y + 11, W: 200, H: 32}
		y += 60
		p.accentDD.Bounds = gfx.Rect{X: x + w - 200 - 16, Y: y + 11, W: 200, H: 32}
		y += 60
		p.animDD.Bounds = gfx.Rect{X: x + w - 200 - 16, Y: y + 11, W: 200, H: 32}
		p.scroller.SetBounds(260, r.H)

	case 2: // Hotkeys
		_, warnCount := p.computeHotkeyWarnings()
		y += 24
		extraH := float32(0)
		if warnCount > 0 {
			y += 44
			extraH = 44
		}
		for _, hk := range p.hotkeys {
			hk.box.Bounds = gfx.Rect{X: x + w - 224 - 14, Y: y + 9, W: 224, H: 32}
			y += 54
		}
		p.scroller.SetBounds(float32(len(p.hotkeys)*54+48)+extraH, r.H)

	case 3: // Translate
		p.targetDD.Bounds = gfx.Rect{X: x + w - 190 - 16, Y: y + 13, W: 190, H: 32}
		y += 70
		p.applyKeyBt.Bounds = gfx.Rect{X: x + w - 92 - 14, Y: y + 10, W: 92, H: 26}
		inputX := x + 112
		inputW := max(140, w-128)
		p.baiduID.SetBounds(gfx.Rect{X: inputX, Y: y + 46, W: inputW, H: 32})
		p.baiduKey.SetBounds(gfx.Rect{X: inputX, Y: y + 88, W: inputW, H: 32})
		p.proxyDD.Bounds = gfx.Rect{X: inputX, Y: y + 130, W: 150, H: 32}
		p.proxyURL.SetBounds(gfx.Rect{X: inputX + 158, Y: y + 130, W: max(80, inputW-158), H: 32})
		p.testBt.Bounds = gfx.Rect{X: inputX, Y: y + 174, W: 100, H: 32}
		p.scroller.SetBounds(320, r.H)

	case 4: // Capture / Pin / FloatBall / GlobalMouse / Recorder
		togs := p.allSuiteToggles()
		for _, tg := range togs {
			tg.Bounds = gfx.Rect{X: x + w - 44 - 16, Y: y + 15, W: 44, H: 22}
			y += 56
		}
		dds := []*widget.Dropdown{p.saveFmtDD, p.recFpsDD, p.recQualDD, p.lsEntryDD, p.pinOrderDD}
		for _, dd := range dds {
			dd.Bounds = gfx.Rect{X: x + w - 180 - 16, Y: y + 11, W: 180, H: 32}
			y += 58
		}
		p.ignoreProcEd.SetBounds(gfx.Rect{X: x + w - 240 - 16, Y: y + 11, W: 240, H: 32})
		y += 60
		p.hwTestBt.Bounds = gfx.Rect{X: x + 16, Y: y + 10, W: 156, H: 32}
		p.scroller.SetBounds(float32(len(togs)*56+len(dds)*58+60+76), r.H)

	case 5: // Pluggable AI Providers & .sgconf Migration
		p.aiProvDD.Bounds = gfx.Rect{X: x + w - 220 - 16, Y: y + 11, W: 220, H: 32}
		y += 62
		inputX := x + 112
		inputW := max(140, w-128)
		if p.aiProvDD.Selected == 0 {
			p.aiBaseURL.SetBounds(gfx.Rect{X: inputX, Y: y + 12, W: inputW, H: 32})
			p.aiModel.SetBounds(gfx.Rect{X: inputX, Y: y + 54, W: inputW, H: 32})
			p.aiKey.SetBounds(gfx.Rect{X: inputX, Y: y + 96, W: inputW, H: 32})
			y += 156
		} else {
			p.aiAppID.SetBounds(gfx.Rect{X: inputX, Y: y + 12, W: inputW, H: 32})
			p.aiAppSecret.SetBounds(gfx.Rect{X: inputX, Y: y + 54, W: inputW, H: 32})
			y += 116
		}
		p.expConfBt.Bounds = gfx.Rect{X: x + 16, Y: y + 12, W: 132, H: 32}
		p.impConfBt.Bounds = gfx.Rect{X: x + 158, Y: y + 12, W: 132, H: 32}
		p.scroller.SetBounds(300, r.H)

	case 6: // Built-in GPU Image Viewer
		p.viewerRegBt.Bounds = gfx.Rect{X: x + 16, Y: y + 48, W: 148, H: 32}
		p.viewerUnregBt.Bounds = gfx.Rect{X: x + 174, Y: y + 48, W: 100, H: 32}
		p.viewerOpenBt.Bounds = gfx.Rect{X: x + 284, Y: y + 48, W: 112, H: 32}
		y += 102
		vtogs := p.allViewerToggles()
		for _, tg := range vtogs {
			tg.Bounds = gfx.Rect{X: x + w - 44 - 16, Y: y + 15, W: 44, H: 22}
			y += 56
		}
		vdds := []*widget.Dropdown{p.viewerZoomDD, p.viewerWheelDD, p.viewerCacheDD}
		for _, dd := range vdds {
			dd.Bounds = gfx.Rect{X: x + w - 180 - 16, Y: y + 11, W: 180, H: 32}
			y += 58
		}
		p.scroller.SetBounds(float32(102+len(vtogs)*56+len(vdds)*58+24), r.H)
	}
}

func (p *settingsPage) handleOverlay(ev host.Event, th *theme.Theme) bool {
	for _, dd := range p.allDropdowns() {
		if dd.IsOpen() {
			if c, d := dd.HandleOverlayEvent(p.ws.win, ev, th, p.ws.win.HeightDIP()); c || d {
				if c {
					return true
				}
				p.ws.invalidate()
			}
		}
	}
	for _, hk := range p.hotkeys {
		if hk.box.Recording() {
			if c, d := hk.box.HandleEvent(p.ws.win, ev, th); c || d {
				if c {
					return true
				}
				p.ws.invalidate()
			}
		}
	}
	return false
}

func (p *settingsPage) handleEvent(ev host.Event, th *theme.Theme) (bool, bool) {
	now := time.Now()
	dirty := false

	if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft {
		for _, ed := range p.allEditors() {
			if !ed.Bounds().Contains(ev.X, ev.Y) {
				ed.Focus(p.ws.win, false, th.ReducedMotion)
			}
		}
	}

	if ev.Kind == host.EventKeyDown && ev.Mods.Ctrl && ev.VK == 'S' {
		p.save()
		return true, true
	}

	if c, d := p.subTabs.HandleEvent(p.ws.win, ev, th); c {
		return true, true
	} else if d {
		dirty = true
	}

	for _, bt := range []*widget.Button{&p.saveBt, &p.resetBt, &p.applyKeyBt, &p.testBt, &p.hwTestBt, &p.expConfBt, &p.impConfBt, &p.viewerRegBt, &p.viewerUnregBt, &p.viewerOpenBt, &p.launcherOpenBt, &p.idxInstallBt, &p.idxUninstallBt, &p.idxRefreshBt, &p.shortcutRegBt} {
		if c, d := bt.HandleEvent(p.ws.win, ev, th); c {
			return true, true
		} else if d {
			dirty = true
		}
	}

	for _, dd := range p.allDropdowns() {
		if c, d := dd.HandleEvent(p.ws.win, ev, th); c {
			return true, true
		} else if d {
			dirty = true
		}
	}

	allTogs := append([]*widget.Toggle{p.autoTog, p.histTog, p.clipTog, p.trayLiveTog, p.launcherTog, p.launcherIdxTog, p.fsHiddenTog, p.fsSystemTog, p.fsPinyinTog}, p.allSuiteToggles()...)
	allTogs = append(allTogs, p.allViewerToggles()...)
	for _, tog := range allTogs {
		if c, d := tog.HandleEvent(p.ws.win, ev, th); c {
			return true, true
		} else if d {
			dirty = true
		}
	}

	for _, hk := range p.hotkeys {
		if c, d := hk.box.HandleEvent(p.ws.win, ev, th); c {
			return true, true
		} else if d {
			dirty = true
		}
	}

	for _, ed := range p.allEditors() {
		if c, d := ed.HandleEvent(p.ws.win, ev, th); c {
			return true, true
		} else if d {
			dirty = true
		}
	}

	{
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
	}
	if ev.Kind == host.EventMouseWheel && !ev.Horizontal && p.contentRect.Contains(ev.X, ev.Y) {
		p.scroller.OnWheel(ev.WheelDelta, host.WheelScrollLines(), now, th.ReducedMotion)
		dirty = true
	}

	return false, dirty
}

func (p *settingsPage) draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	pal := th.Palette
	tr := i18n.Current()
	keep := false

	_, scrollAnim := p.scroller.Update(now)
	_, slideAnim := p.tabSlide.Sample(now)
	if scrollAnim || slideAnim {
		keep = true
	}
	p.layoutControls()

	// Horizontal sub-tabs strip (no double sidebar!)
	if p.subTabs.Draw(c, th, now) {
		keep = true
	}

	// Scrollable setting cards
	c.PushClip(p.contentRect)
	r := p.contentRect
	x := r.X + 2
	w := max(220, motion.ContentRect(r).W-2) // cards stop at the scrollbar gutter
	y := r.Y + 6 - p.scroller.Offset() + p.tabSlide.Value()

	drawSettingRow := func(rowY, rowH float32, title, desc string, rightReserve float32) {
		cardR := gfx.Rect{X: x, Y: rowY, W: w, H: rowH}
		c.DrawFluentSurface(cardR, theme.RadiusCard, pal.Layer, pal.Stroke, pal.Bevel, th.Dark)
		labelW := max(80, w-rightReserve-24)
		if desc == "" {
			c.DrawText(title, gfx.Rect{X: cardR.X + 16, Y: cardR.Y, W: labelW, H: rowH}, gfx.TextStyle{
				Family: th.FontSans, Size: 13.5, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter, Ellipsis: true,
			}, pal.Ink)
		} else {
			c.DrawText(title, gfx.Rect{X: cardR.X + 16, Y: cardR.Y + 9, W: labelW, H: 20}, gfx.TextStyle{
				Family: th.FontSans, Size: 13.5, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter, Ellipsis: true,
			}, pal.Ink)
			c.DrawText(desc, gfx.Rect{X: cardR.X + 16, Y: cardR.Y + 29, W: labelW, H: 18}, gfx.TextStyle{
				Family: th.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter, Ellipsis: true,
			}, pal.Ink2)
		}
	}

	switch p.subTabs.Active {
	case 0: // General
		drawSettingRow(y, 54, tr.SettingsLanguage, "", 218)
		if p.langDD.Draw(c, th, now) {
			keep = true
		}
		y += 62
		drawSettingRow(y, 54, tr.SettingsAutostart, "", 74)
		if p.autoTog.Draw(c, th, now) {
			keep = true
		}
		y += 58
		drawSettingRow(y, 54, fmt.Sprintf(tr.SettingsSaveHistory, history.DefaultLimit), "", 74)
		if p.histTog.Draw(c, th, now) {
			keep = true
		}
		y += 58
		clipLimit := p.currentConfig().Clipboard.Limit
		if v, err := strconv.Atoi(strings.TrimSpace(p.clipLimitEd.Text())); err == nil && v >= 10 && v <= 1000000 {
			clipLimit = v
		}
		if clipLimit <= 0 {
			clipLimit = cliphist.DefaultLimit
		}
		drawSettingRow(y, 54, fmt.Sprintf(tr.SettingsSaveClipboard, clipLimit), "", 74)
		if p.clipTog.Draw(c, th, now) {
			keep = true
		}
		y += 58
		drawSettingRow(y, 54, tr.SettingsClipboardLimit, tr.SettingsClipboardLimitDesc, 156)
		if p.clipLimitEd.Draw(c, th, now) {
			keep = true
		}
		y += 58
		drawSettingRow(y, 54, tr.SettingsTrayLivePreview, tr.SettingsTrayLivePreviewDesc, 74)
		if p.trayLiveTog.Draw(c, th, now) {
			keep = true
		}
		y += 66
		c.DrawText(i18n.Tr("快捷启动与文件搜索"), gfx.Rect{X: x + 2, Y: y, W: w, H: 20}, gfx.TextStyle{
			Family: th.FontSans, Size: 12, Weight: 600, VAlign: gfx.VAlignCenter,
		}, pal.Ink2)
		y += 26
		drawSettingRow(y, 54, i18n.Tr("启用快捷启动器"), "", 74)
		if p.launcherTog.Draw(c, th, now) {
			keep = true
		}
		y += 58
		drawSettingRow(y, 54, i18n.Tr("启用全盘文件搜索"), i18n.Tr("未开启服务时，仅搜索桌面、文档、下载等常用目录"), 74)
		if p.launcherIdxTog.Draw(c, th, now) {
			keep = true
		}
		y += 58
		drawSettingRow(y, 54, i18n.Tr("不显示隐藏文件"), i18n.Tr("同时略过隐藏文件夹中的全部内容"), 74)
		if p.fsHiddenTog.Draw(c, th, now) {
			keep = true
		}
		y += 58
		drawSettingRow(y, 54, i18n.Tr("不显示系统文件"), i18n.Tr("同时略过系统文件夹中的全部内容"), 74)
		if p.fsSystemTog.Draw(c, th, now) {
			keep = true
		}
		y += 58
		drawSettingRow(y, 54, i18n.Tr("拼音匹配文件名"), i18n.Tr("输入全拼或首字母即可找到中文文件名，如 wjj 找到「文件夹」"), 74)
		if p.fsPinyinTog.Draw(c, th, now) {
			keep = true
		}
		y += 58
		drawSettingRow(y, 54, i18n.Tr("排除的文件夹"), i18n.Tr("这些文件夹及其内容不出现在搜索结果中，用分号分隔"), 330)
		if p.fsExcludeEd.Draw(c, th, now) {
			keep = true
		}
		y += 58
		// Index service live status & management card
		idxCard := gfx.Rect{X: x, Y: y, W: w, H: 92}
		c.DrawFluentSurface(idxCard, theme.RadiusCard, pal.Layer, pal.Stroke, pal.Bevel, th.Dark)
		idxDesc := i18n.Tr("常用目录模式 · 正在扫描…")
		dotCol := pal.Ink3
		if p.idxSummaryLoaded {
			if p.idxSummary.ServiceOnline {
				dotCol = pal.Success
				idxDesc = i18n.Trf("全盘搜索已就绪 · 已收录 %s 个文件", formatIntWithCommas(p.idxSummary.TotalEntries))
			} else if !p.idxSummary.Scanning {
				idxDesc = i18n.Trf("常用目录模式 · 已收录 %s 个文件（安装服务后可秒搜全盘）", formatIntWithCommas(p.idxSummary.TotalEntries))
			}
		}
		c.FillCircle(idxCard.X+20, idxCard.Y+24, 4, dotCol)
		c.DrawText(idxDesc, gfx.Rect{X: idxCard.X + 32, Y: idxCard.Y + 12, W: idxCard.W - 48, H: 24}, gfx.TextStyle{
			Family: th.FontSans, Size: 12.5, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter, Ellipsis: true, Tabular: true,
		}, pal.Ink)
		if p.launcherOpenBt.Draw(c, th, now) {
			keep = true
		}
		if p.idxInstallBt.Draw(c, th, now) {
			keep = true
		}
		if p.idxUninstallBt.Draw(c, th, now) {
			keep = true
		}
		if p.idxRefreshBt.Draw(c, th, now) {
			keep = true
		}
		y += 100
		scCount := len(p.currentConfig().Launcher.Shortcuts)
		drawSettingRow(y, 54, i18n.Tr("快捷启动项"), i18n.Trf("已注册 %d 项", scCount), 178)
		if p.shortcutRegBt.Draw(c, th, now) {
			keep = true
		}

	case 1: // Appearance & Motion
		drawSettingRow(y, 54, tr.SettingsTheme, "", 228)
		if p.themeDD.Draw(c, th, now) {
			keep = true
		}
		y += 60
		drawSettingRow(y, 54, tr.SettingsBackdrop, "", 228)
		if p.backdropDD.Draw(c, th, now) {
			keep = true
		}
		y += 60
		drawSettingRow(y, 54, tr.SettingsAccent, "", 228)
		if p.accentDD.Draw(c, th, now) {
			keep = true
		}
		y += 60
		drawSettingRow(y, 54, tr.SettingsAnimations, "", 228)
		if p.animDD.Draw(c, th, now) {
			keep = true
		}

	case 2: // Hotkeys
		warns, warnCount := p.computeHotkeyWarnings()
		c.DrawText(tr.SettingsKeyHint, gfx.Rect{X: x + 2, Y: y - 2, W: w, H: 20}, gfx.TextStyle{
			Family: th.FontSans, Size: 12, VAlign: gfx.VAlignCenter,
		}, pal.Ink2)
		y += 24
		if warnCount > 0 {
			banR := gfx.Rect{X: x, Y: y, W: w, H: 36}
			c.FillRoundedRect(banR, theme.RadiusCard, pal.Danger.WithAlpha(0.12))
			c.StrokeRoundedRect(banR, theme.RadiusCard, pal.Danger.WithAlpha(0.45), 1)
			icons.Draw(c, icons.Warning, gfx.Rect{X: banR.X + 12, Y: banR.Y + 10, W: 16, H: 16}, pal.Danger)
			c.DrawText(i18n.Trf("检测到 %d 项快捷键冲突或被其他程序占用，请点击对应项更换", warnCount), gfx.Rect{X: banR.X + 34, Y: banR.Y, W: max(80, banR.W-46), H: banR.H},
				gfx.TextStyle{Family: th.FontSans, Size: 12.5, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter, Ellipsis: true},
				pal.Danger)
			y += 44
		}
		for i, hk := range p.hotkeys {
			wmsg := ""
			if i < len(warns) {
				wmsg = warns[i]
			}
			hk.box.Warning = wmsg
			if wmsg == "" {
				drawSettingRow(y, 50, hk.label, "", 248)
			} else {
				cardR := gfx.Rect{X: x, Y: y, W: w, H: 50}
				c.DrawFluentSurface(cardR, theme.RadiusCard, pal.Layer, pal.Danger.WithAlpha(0.45), pal.Bevel, th.Dark)
				labelW := max(80, w-248-24)
				c.DrawText(hk.label, gfx.Rect{X: cardR.X + 16, Y: cardR.Y + 7, W: labelW, H: 19}, gfx.TextStyle{
					Family: th.FontSans, Size: 13.5, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter, Ellipsis: true,
				}, pal.Ink)
				c.DrawText("⚠ "+wmsg, gfx.Rect{X: cardR.X + 16, Y: cardR.Y + 26, W: labelW, H: 17}, gfx.TextStyle{
					Family: th.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter, Ellipsis: true,
				}, pal.Danger)
			}
			if hk.box.Draw(c, th, now) {
				keep = true
			}
			y += 54
		}

	case 3: // Translate
		drawSettingRow(y, 58, tr.SettingsTargetLang, tr.SettingsTargetNote, 218)
		if p.targetDD.Draw(c, th, now) {
			keep = true
		}
		y += 70

		cardR := gfx.Rect{X: x, Y: y, W: w, H: 222}
		c.DrawFluentSurface(cardR, theme.RadiusCard, pal.Layer, pal.Stroke, pal.Bevel, th.Dark)
		c.DrawText(tr.BaiduName, gfx.Rect{X: x + 16, Y: y + 10, W: 240, H: 26}, gfx.TextStyle{
			Family: th.FontSans, Size: 13.5, Weight: com.DWRITE_FONT_WEIGHT_SEMI_BOLD, VAlign: gfx.VAlignCenter,
		}, pal.Ink)
		if p.applyKeyBt.Draw(c, th, now) {
			keep = true
		}
		lblStyle := gfx.TextStyle{Family: th.FontSans, Size: 12.5, VAlign: gfx.VAlignCenter}
		c.DrawText(tr.BaiduAppID, gfx.Rect{X: x + 16, Y: y + 46, W: 90, H: 32}, lblStyle, pal.Ink2)
		if p.baiduID.Draw(c, th, now) {
			keep = true
		}
		c.DrawText(tr.BaiduKey, gfx.Rect{X: x + 16, Y: y + 88, W: 90, H: 32}, lblStyle, pal.Ink2)
		if p.baiduKey.Draw(c, th, now) {
			keep = true
		}
		c.DrawText(tr.SettingsProxy, gfx.Rect{X: x + 16, Y: y + 130, W: 90, H: 32}, lblStyle, pal.Ink2)
		if p.proxyDD.Draw(c, th, now) {
			keep = true
		}
		if p.proxyURL.Draw(c, th, now) {
			keep = true
		}
		if p.testBt.Draw(c, th, now) {
			keep = true
		}
		if p.testStatus != "" {
			tc := pal.Success
			if p.testErr {
				tc = pal.Danger
			} else if p.testing {
				tc = pal.Ink2
			}
			c.DrawText(p.testStatus, gfx.Rect{X: p.testBt.Bounds.Right() + 12, Y: y + 174, W: max(40, cardR.Right()-(p.testBt.Bounds.Right()+24)), H: 32}, gfx.TextStyle{
				Family: th.FontSans, Size: 12, VAlign: gfx.VAlignCenter, Ellipsis: true,
			}, tc)
		}

	case 4: // Capture / Pin / Recorder / FloatBall / GlobalMouse
		rows := []struct {
			title, desc string
			tog         *widget.Toggle
		}{
			{i18n.Tr("自动识别窗口与控件"), i18n.Tr("截图时自动高亮鼠标指向的窗口或控件"), p.uiaTog},
			{i18n.Tr("截图默认包含鼠标光标"), i18n.Tr("开启后在截图结果中保留鼠标指针"), p.incCurTog},
			{i18n.Tr("标注限制在选区内"), i18n.Tr("关闭后点击选区外可自动扩展截图范围"), p.clampAnnTog},
			{i18n.Tr("记住上次使用的标注工具"), i18n.Tr("下次截图时默认选中上次使用的标注工具"), p.remToolTog},
			{i18n.Tr("禁用滚轮调整画笔粗细"), i18n.Tr("防止标注时误滚滑轮改变线宽或字号"), p.noWheelSzTog},
			{i18n.Tr("启动时恢复未关闭的贴图"), i18n.Tr("自动重新打开上次退出时保留在屏幕上的贴图"), p.pinRestTog},
			{i18n.Tr("取消置顶的贴图显示在任务栏"), i18n.Tr("便于通过任务栏或 Alt+Tab 切换贴图窗口"), p.pinTaskTog},
			{i18n.Tr("超大贴图自动缩放适配屏幕"), i18n.Tr("图片超出当前屏幕 85% 时自动按比例缩小展示"), p.autoShrinkTog},
			{i18n.Tr("长截图往回滚动时自动裁剪"), i18n.Tr("向上回滚时自动去除多余拼接部分"), p.lsTrimTog},
			{i18n.Tr("录屏采集系统声音"), i18n.Tr("录制电脑当前播放的声音"), p.recSysAudTog},
			{i18n.Tr("录屏采集麦克风"), i18n.Tr("同时录制默认麦克风语音输入"), p.recMicTog},
			{i18n.Tr("显示桌面悬浮球"), i18n.Tr("停靠在屏幕边缘，可快速截图或拖入文件贴图"), p.fbTog},
			{i18n.Tr("启用全局鼠标手势"), i18n.Tr("按住 Win 键拖拽鼠标即可快捷贴图、复制或识字"), p.gmTog},
			{i18n.Tr("小键盘按键与主键盘通用"), i18n.Tr("数字小键盘 0-9 和 +/- 等效主键盘快捷键"), p.mixNumTog},
			{i18n.Tr("全屏应用或游戏中暂停快捷键与手势"), i18n.Tr("防止全屏运行游戏或演示时误触"), p.gamePauseTog},
			{i18n.Tr("使用 PrintScreen 键截图"), i18n.Tr("接管系统默认截图键"), p.prtscTog},
			{i18n.Tr("添加到文件资源管理器右键菜单"), i18n.Tr("右键图片或文件即可安全贴到屏幕"), p.expMenuTog},
		}
		for _, rw := range rows {
			drawSettingRow(y, 50, rw.title, rw.desc, 74)
			if rw.tog.Draw(c, th, now) {
				keep = true
			}
			y += 56
		}
		ddRows := []struct {
			title, desc string
			dd          *widget.Dropdown
		}{
			{i18n.Tr("默认保存图像格式"), i18n.Tr("用于快速保存与另存为默认格式"), p.saveFmtDD},
			{i18n.Tr("录屏帧率"), i18n.Tr("高帧率更流畅，文件体积相应增大"), p.recFpsDD},
			{i18n.Tr("录屏画质"), i18n.Tr("控制 MP4 导出码率与清晰度"), p.recQualDD},
			{i18n.Tr("长截图入口方向"), i18n.Tr("进入长截图时的默认滚动拼接模式"), p.lsEntryDD},
			{i18n.Tr("贴图恢复顺序"), i18n.Tr("按 Ctrl+3 恢复已关闭贴图时的弹出顺序"), p.pinOrderDD},
		}
		for _, rw := range ddRows {
			drawSettingRow(y, 52, rw.title, rw.desc, 206)
			if rw.dd.Draw(c, th, now) {
				keep = true
			}
			y += 58
		}
		drawSettingRow(y, 54, i18n.Tr("进程忽略名单"), i18n.Tr("逗号分隔进程名（不记录这些程序的剪贴板并忽略全局手势）"), 268)
		if p.ignoreProcEd.Draw(c, th, now) {
			keep = true
		}
		y += 60
		if p.hwTestBt.Draw(c, th, now) {
			keep = true
		}
		conflicts := p.shortcutConflicts
		summary := p.hwTestMsg
		if len(conflicts) > 0 {
			cMsg := i18n.Trf("检测到 %d 项快捷键冲突", len(conflicts))
			if summary != "" {
				summary += " · " + cMsg
			} else {
				summary = cMsg
			}
		}
		if summary != "" {
			c.DrawText(summary, gfx.Rect{X: p.hwTestBt.Bounds.Right() + 12, Y: y + 10, W: max(80, w-200), H: 32},
				gfx.TextStyle{Family: th.FontSans, Size: 12, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink2)
		}

	case 5: // Pluggable AI Providers & .sgconf Migration
		drawSettingRow(y, 54, i18n.Tr("AI 识别与翻译服务"), i18n.Tr("用于表格、公式、文档识别、图片翻译及流式翻译"), 240)
		if p.aiProvDD.Draw(c, th, now) {
			keep = true
		}
		y += 62
		lblStyle := gfx.TextStyle{Family: th.FontSans, Size: 12.5, VAlign: gfx.VAlignCenter}
		if p.aiProvDD.Selected == 0 {
			cardR := gfx.Rect{X: x, Y: y, W: w, H: 146}
			c.DrawFluentSurface(cardR, theme.RadiusCard, pal.Layer, pal.Stroke, pal.Bevel, th.Dark)
			c.DrawText("Base URL", gfx.Rect{X: x + 16, Y: y + 12, W: 90, H: 32}, lblStyle, pal.Ink2)
			if p.aiBaseURL.Draw(c, th, now) {
				keep = true
			}
			c.DrawText("Model", gfx.Rect{X: x + 16, Y: y + 54, W: 90, H: 32}, lblStyle, pal.Ink2)
			if p.aiModel.Draw(c, th, now) {
				keep = true
			}
			c.DrawText("API Key", gfx.Rect{X: x + 16, Y: y + 96, W: 90, H: 32}, lblStyle, pal.Ink2)
			if p.aiKey.Draw(c, th, now) {
				keep = true
			}
			y += 156
		} else {
			cardR := gfx.Rect{X: x, Y: y, W: w, H: 104}
			c.DrawFluentSurface(cardR, theme.RadiusCard, pal.Layer, pal.Stroke, pal.Bevel, th.Dark)
			c.DrawText("App ID", gfx.Rect{X: x + 16, Y: y + 12, W: 90, H: 32}, lblStyle, pal.Ink2)
			if p.aiAppID.Draw(c, th, now) {
				keep = true
			}
			c.DrawText("App Secret", gfx.Rect{X: x + 16, Y: y + 54, W: 90, H: 32}, lblStyle, pal.Ink2)
			if p.aiAppSecret.Draw(c, th, now) {
				keep = true
			}
			y += 116
		}
		drawSettingRow(y, 56, "", "", 0)
		if p.expConfBt.Draw(c, th, now) {
			keep = true
		}
		if p.impConfBt.Draw(c, th, now) {
			keep = true
		}
		nd := p.nonDefaultCount
		c.DrawText(i18n.Trf("已修改 %d 项设置（导出不包含密钥）", nd), gfx.Rect{X: p.impConfBt.Bounds.Right() + 12, Y: y + 12, W: max(80, w-316), H: 32},
			gfx.TextStyle{Family: th.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink2)

	case 6: // Built-in GPU Image Viewer
		cardR := gfx.Rect{X: x, Y: y, W: w, H: 92}
		c.DrawFluentSurface(cardR, theme.RadiusCard, pal.Layer, pal.Stroke, pal.Bevel, th.Dark)
		c.DrawText(i18n.Tr("Windows 默认看图器（免管理员权限）"), gfx.Rect{X: x + 16, Y: y + 10, W: max(120, w-32), H: 18},
			gfx.TextStyle{Family: th.FontSans, Size: 13.5, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink)
		assocSub := i18n.Tr("尚未注册到系统默认应用")
		if p.viewerAssocReg {
			assocSub = i18n.Trf("已注册 · 当前默认接管 %d/%d 项常见格式", p.viewerAssocOwned, p.viewerAssocTotal)
		}
		c.DrawText(assocSub, gfx.Rect{X: x + 16, Y: y + 29, W: max(120, w-32), H: 16},
			gfx.TextStyle{Family: th.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink2)
		if p.viewerRegBt.Draw(c, th, now) {
			keep = true
		}
		if p.viewerUnregBt.Draw(c, th, now) {
			keep = true
		}
		if p.viewerOpenBt.Draw(c, th, now) {
			keep = true
		}
		y += 102

		viewerToggleRows := []struct {
			t   string
			sub string
			tg  *widget.Toggle
		}{
			{i18n.Tr("多窗口模式"), i18n.Tr("关闭时复用单个看图窗口"), p.viewerMultiTog},
			{i18n.Tr("自由拖动画布"), i18n.Tr("允许在任意缩放比例下平移图片"), p.viewerFreePanTog},
			{i18n.Tr("显示底部缩略图条"), i18n.Tr("浏览目录时显示快速导航胶片条"), p.viewerFilmstripTog},
			{i18n.Tr("监视目录文件变更"), i18n.Tr("图片增删改时自动同步当前列表"), p.viewerWatchTog},
			{i18n.Tr("ICC 色彩管理"), i18n.Tr("按图片内嵌色彩配置文件还原显示"), p.viewerICCTog},
		}
		for _, r := range viewerToggleRows {
			drawSettingRow(y, 50, r.t, r.sub, 72)
			if r.tg.Draw(c, th, now) {
				keep = true
			}
			y += 56
		}
		viewerDDRows := []struct {
			t  string
			dd *widget.Dropdown
		}{
			{i18n.Tr("默认缩放模式"), p.viewerZoomDD},
			{i18n.Tr("鼠标滚轮行为"), p.viewerWheelDD},
			{i18n.Tr("预加载内存上限"), p.viewerCacheDD},
		}
		for _, r := range viewerDDRows {
			drawSettingRow(y, 52, r.t, "", 208)
			if r.dd.Draw(c, th, now) {
				keep = true
			}
			y += 58
		}
	}

	if thumb, ok := p.scroller.ThumbRect(p.contentRect); ok {
		op, _ := p.scroller.BarState()
		c.FillRoundedRect(thumb, thumb.W*0.5, pal.ScrollThumb.MulAlpha(op))
	}
	c.PopClip()

	// Bottom page action bar
	c.Line(p.footerRect.X, p.footerRect.Y, p.footerRect.Right(), p.footerRect.Y, pal.Stroke, 1, false)
	if p.statusText != "" {
		sc := pal.Ink2
		if p.statusErr {
			sc = pal.Danger
		} else if p.statusOK {
			sc = pal.Success
		}
		c.DrawText(p.statusText, gfx.Rect{X: p.footerRect.X + 4, Y: p.footerRect.Y, W: max(40, p.resetBt.Bounds.X-p.footerRect.X-16), H: p.footerRect.H}, gfx.TextStyle{
			Family: th.FontSans, Size: 12.5, VAlign: gfx.VAlignCenter, Ellipsis: true,
		}, sc)
	}
	if p.resetBt.Draw(c, th, now) {
		keep = true
	}
	if p.saveBt.Draw(c, th, now) {
		keep = true
	}
	return keep
}

func (p *settingsPage) computeHotkeyWarnings() ([]string, int) {
	warns := make([]string, len(p.hotkeys))
	var osWarns []string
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
		if i < len(p.liveOSWarn) && p.liveOSWarn[i] != "" {
			warns[i] = p.liveOSWarn[i]
			continue
		}
		if i < len(osWarns) && osWarns[i] != "" && hasSaved {
			savedVal := strings.TrimSpace(*hk.ptr(&savedCfg.Hotkeys))
			if strings.EqualFold(v, savedVal) {
				warns[i] = osWarns[i]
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
