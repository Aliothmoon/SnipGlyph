//go:build windows

package ui

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	langCodes []i18n.Lang
	langDD    *widget.Dropdown
	autoTog   *widget.Toggle
	histTog   *widget.Toggle
	clipTog   *widget.Toggle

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
	hotkeys []hotkeyRow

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

	// Action bar
	saveBt     widget.Button
	resetBt    widget.Button
	statusText string
	statusErr  bool
	statusOK   bool
	dirty      bool
	previewed  bool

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
		tr.SettingsTranslate,
	}, 0, th)
	p.subTabs.OnSelect = func(int) {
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
	}
	for _, d := range defs {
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
		hb.OnChange = func(string) { markDirty() }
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

	p.reloadFromConfig()
	return p
}

func (p *settingsPage) currentConfig() config.Config {
	if p.ws.opts.CurrentConfig != nil {
		return p.ws.opts.CurrentConfig()
	}
	return config.Default()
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

	p.langDD.Selected = max(0, slices.Index(p.langCodes, i18n.Parse(cfg.Language)))
	instant := &theme.Theme{ReducedMotion: true}
	p.autoTog.SetChecked(autoOn, instant)
	p.histTog.SetChecked(cfg.History.Enabled, instant)
	p.clipTog.SetChecked(cfg.Clipboard.Enabled, instant)

	p.themeDD.Selected = max(0, slices.Index(p.themeModes, cfg.Appearance.Theme))
	p.backdropDD.Selected = max(0, slices.Index(p.backdropModes, cfg.Appearance.Backdrop))
	p.accentDD.Selected = max(0, slices.Index(p.accentModes, cfg.Appearance.Accent))
	p.animDD.Selected = max(0, slices.Index(p.animModes, cfg.Appearance.Animations))

	for _, hk := range p.hotkeys {
		hk.box.Value = *hk.ptr(&cfg.Hotkeys)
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
}

func (p *settingsPage) reloadLabels() {
	tr := i18n.Current()
	th := theme.Current()
	p.subTabs.SetTabs([]string{
		tr.SettingsGeneral,
		tr.SettingsAppearance,
		tr.SettingsHotkeys,
		tr.SettingsTranslate,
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
		tr.ActionClipboardHistory,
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
	return []*widget.Dropdown{p.langDD, p.themeDD, p.backdropDD, p.accentDD, p.animDD, p.targetDD, p.proxyDD}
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
	p.baiduID.Close()
	p.baiduKey.Close()
	p.proxyURL.Close()
}

func (p *settingsPage) statusSummary() (hint, count string, isErr bool) {
	if p.statusText != "" {
		return p.statusText, "", p.statusErr
	}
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

	p.saveBt.Bounds = gfx.Rect{X: p.footerRect.Right() - 96, Y: p.footerRect.Y + 8, W: 96, H: 32}
	p.resetBt.Bounds = gfx.Rect{X: p.saveBt.Bounds.X - 96 - 8, Y: p.footerRect.Y + 8, W: 96, H: 32}

	p.layoutControls()
}

func (p *settingsPage) layoutControls() {
	// Reset hidden controls so stale rects never intercept clicks on another sub-tab.
	for _, dd := range p.allDropdowns() {
		dd.Bounds = gfx.Rect{}
	}
	p.autoTog.Bounds, p.histTog.Bounds, p.clipTog.Bounds = gfx.Rect{}, gfx.Rect{}, gfx.Rect{}
	for _, hk := range p.hotkeys {
		hk.box.Bounds = gfx.Rect{}
	}
	p.baiduID.SetBounds(gfx.Rect{})
	p.baiduKey.SetBounds(gfx.Rect{})
	p.proxyURL.SetBounds(gfx.Rect{})
	p.applyKeyBt.Bounds = gfx.Rect{}
	p.testBt.Bounds = gfx.Rect{}

	r := p.contentRect
	x := r.X + 2
	w := max(220, r.W-14)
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
		p.scroller.SetBounds(256, r.H)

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
		y += 24
		for _, hk := range p.hotkeys {
			hk.box.Bounds = gfx.Rect{X: x + w - 224 - 14, Y: y + 9, W: 224, H: 32}
			y += 54
		}
		p.scroller.SetBounds(float32(len(p.hotkeys)*54+48), r.H)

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
		for _, ed := range []*text.Editor{p.baiduID, p.baiduKey, p.proxyURL} {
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

	for _, bt := range []*widget.Button{&p.saveBt, &p.resetBt, &p.applyKeyBt, &p.testBt} {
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

	for _, tog := range []*widget.Toggle{p.autoTog, p.histTog, p.clipTog} {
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

	for _, ed := range []*text.Editor{p.baiduID, p.baiduKey, p.proxyURL} {
		if c, d := ed.HandleEvent(p.ws.win, ev, th); c {
			return true, true
		} else if d {
			dirty = true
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
	w := max(220, r.W-14)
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
		if clipLimit <= 0 {
			clipLimit = cliphist.DefaultLimit
		}
		drawSettingRow(y, 54, fmt.Sprintf(tr.SettingsSaveClipboard, clipLimit), "", 74)
		if p.clipTog.Draw(c, th, now) {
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
		c.DrawText(tr.SettingsKeyHint, gfx.Rect{X: x + 2, Y: y - 2, W: w, H: 20}, gfx.TextStyle{
			Family: th.FontSans, Size: 12, VAlign: gfx.VAlignCenter,
		}, pal.Ink2)
		y += 24
		for _, hk := range p.hotkeys {
			drawSettingRow(y, 50, hk.label, "", 248)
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

func (p *settingsPage) drawOverlay(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	keep := false
	for _, dd := range p.allDropdowns() {
		if dd.DrawOverlay(c, th, now) {
			keep = true
		}
	}
	return keep
}
