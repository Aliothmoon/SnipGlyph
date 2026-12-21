//go:build windows

package ui

import (
	"image"
	"slices"
	"strings"
	"time"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/selbar"
)

// selbarEditor visually edits selection toolbar button order and visibility: drag buttons
// along the live Fluent 2 preview bar or into the hidden tray below, or right-click to adjust.
type selbarEditor struct {
	dragTrack
	items    []selbar.ActionItem
	hidden   []selbar.ActionID
	onChange func()

	sc    float32
	barR  gfx.Rect
	btns  []SelectionBarPreviewButton
	tray  hiddenTray
	chips []SelectionBarPreviewButton
	drop  selbarDrop
}

type selbarDrop struct {
	ok      bool
	enabled bool
	index   int
	caret   gfx.Rect
}

const (
	selEdPad  float32 = 16
	selEdChip float32 = 30
)

func (e *selbarEditor) setItems(items []selbar.ActionItem) {
	e.items = selbar.NormalizeActions(items)
	e.hidden = e.hidden[:0]
	for _, it := range e.items {
		if !it.Enabled {
			e.hidden = append(e.hidden, it.ID)
		}
	}
}

func (e *selbarEditor) scaleFor(w float32) float32 {
	barW, _ := SelectionBarPreviewSize(e.items, 1)
	if barW <= 0 {
		return 1
	}
	return min(1, max(0.65, (w-2*selEdPad)/barW))
}

func (e *selbarEditor) trayAt(sc float32) hiddenTray {
	return hiddenTray{chip: selEdChip * sc, pitch: (selEdChip + 4) * sc}
}

func (e *selbarEditor) BlockHeight(w float32) float32 {
	sc := e.scaleFor(w)
	_, barH := SelectionBarPreviewSize(e.items, sc)
	return selEdPad + barH + trayGap + trayHead + e.trayAt(sc).height(w-2*selEdPad, len(e.hidden)) + selEdPad
}

func (e *selbarEditor) SetBounds(r gfx.Rect) {
	e.bounds = r
	e.sc = e.scaleFor(r.W)
}

func (e *selbarEditor) Draw(c *gfx.Canvas, th *theme.Theme, _ time.Time) bool {
	sc := e.sc
	ghost := selbar.ActionID(e.ghost())
	hot := selbar.ActionID(e.hot)
	x, y := e.bounds.X+selEdPad, e.bounds.Y+selEdPad

	e.barR, e.btns = DrawSelectionBarPreview(c, th, e.items, x, y, sc, hot, ghost)

	e.tray = e.trayAt(sc).layoutAt(x, e.barR.Bottom()+trayGap, e.bounds.W-2*selEdPad, len(e.hidden))
	e.tray.drawFrame(c, th, i18n.Tr("隐藏的动作按钮"), i18n.Tr("把按钮拖到这里即可隐藏，拖回工具条即恢复显示"), len(e.hidden),
		e.dragging && e.drop.ok && !e.drop.enabled)
	e.chips = e.chips[:0]
	for i, id := range e.hidden {
		r := e.tray.cell(i)
		DrawSelectionBarChip(c, th, r, id, sc, hot == id, true, ghost == id)
		e.chips = append(e.chips, SelectionBarPreviewButton{ID: id, Rect: r})
	}

	if e.dragging {
		if e.drop.ok {
			c.FillRoundedRect(e.drop.caret, 1, th.Palette.Accent)
		}
		s := selEdChip * sc
		DrawSelectionBarChip(c, th, gfx.Rect{X: e.at.X - s/2, Y: e.at.Y - s/2, W: s, H: s}, selbar.ActionID(e.press), sc, true, true, false)
	}
	return false
}

func (e *selbarEditor) buttonAt(p gfx.Point) (selbar.ActionID, gfx.Rect, bool) {
	for _, list := range [][]SelectionBarPreviewButton{e.btns, e.chips} {
		for _, b := range list {
			if b.Rect.Contains(p.X, p.Y) {
				return b.ID, b.Rect, true
			}
		}
	}
	return "", gfx.Rect{}, false
}

func (e *selbarEditor) dropAt(id selbar.ActionID, p gfx.Point) selbarDrop {
	sc := e.sc
	hitBar := gfx.Rect{X: e.barR.X - 6*sc, Y: e.barR.Y - 8*sc, W: e.barR.W + 12*sc, H: e.barR.H + 16*sc}
	if hitBar.Contains(p.X, p.Y) {
		var others []SelectionBarPreviewButton
		for _, b := range e.btns {
			if b.ID != id {
				others = append(others, b)
			}
		}
		i := 0
		for i < len(others) && others[i].Rect.X+others[i].Rect.W/2 < p.X {
			i++
		}
		cx := e.barR.X + selBarPadX*sc
		switch {
		case i < len(others):
			cx = others[i].Rect.X - 1*sc
		case len(others) > 0:
			cx = others[len(others)-1].Rect.Right() + 1*sc
		}
		return selbarDrop{
			ok:      true,
			enabled: true,
			index:   i,
			caret:   gfx.Rect{X: cx - 1, Y: e.barR.Y + 6*sc, W: 2, H: e.barR.H - 12*sc},
		}
	}
	if e.tray.rect.Contains(p.X, p.Y) {
		var cells []gfx.Rect
		for _, ch := range e.chips {
			if ch.ID != id {
				cells = append(cells, ch.Rect)
			}
		}
		i, caret := e.tray.insertAt(cells, p)
		return selbarDrop{ok: true, enabled: false, index: i, caret: caret}
	}
	return selbarDrop{}
}

func (e *selbarEditor) applyMove(id selbar.ActionID, enabled bool, visibleIndex int) {
	items := slices.Clone(e.items)
	idx := slices.IndexFunc(items, func(it selbar.ActionItem) bool { return it.ID == id })
	if idx < 0 {
		return
	}
	items[idx].Enabled = enabled
	if enabled {
		// Reorder id among enabled items to land before visibleIndex.
		item := items[idx]
		without := append(slices.Clone(items[:idx]), items[idx+1:]...)
		insertAt := len(without)
		vis := 0
		for i, it := range without {
			if it.Enabled {
				if vis == visibleIndex {
					insertAt = i
					break
				}
				vis++
			}
		}
		reordered := make([]selbar.ActionItem, 0, len(items))
		reordered = append(reordered, without[:insertAt]...)
		reordered = append(reordered, item)
		reordered = append(reordered, without[insertAt:]...)
		items = reordered
	}
	if slices.Equal(items, e.items) {
		return
	}
	e.setItems(items)
	if e.onChange != nil {
		e.onChange()
	}
}

func (e *selbarEditor) showMenu(win *host.Window, id selbar.ActionID, at image.Point) {
	idx := slices.IndexFunc(e.items, func(it selbar.ActionItem) bool { return it.ID == id })
	if idx < 0 {
		return
	}
	enabled := e.items[idx].Enabled
	visPos, visCount := 0, 0
	for i, it := range e.items {
		if it.Enabled {
			if i < idx {
				visPos++
			}
			visCount++
		}
	}
	items := []widget.MenuItem{
		{
			Text:    i18n.Tr("显示在工具条"),
			Checked: enabled,
			Disabled: enabled,
			OnClick: func() {
				e.applyMove(id, true, 1<<20)
				win.Invalidate()
			},
		},
		{
			Text:     i18n.Tr("隐藏"),
			Checked:  !enabled,
			Disabled: !enabled,
			OnClick: func() {
				e.applyMove(id, false, 0)
				win.Invalidate()
			},
		},
	}
	if enabled {
		items = append(items,
			widget.MenuItem{Separator: true},
			widget.MenuItem{
				Text:     i18n.Tr("左移"),
				Disabled: visPos == 0,
				OnClick: func() {
					e.applyMove(id, true, visPos-1)
					win.Invalidate()
				},
			},
			widget.MenuItem{
				Text:     i18n.Tr("右移"),
				Disabled: visPos >= visCount-1,
				OnClick: func() {
					e.applyMove(id, true, visPos+1)
					win.Invalidate()
				},
			},
		)
	}
	_ = widget.ShowPopupMenu(at, items, nil)
}

func (e *selbarEditor) tip(rawID string) (string, string) {
	_, label := SelectionBarActionMeta(selbar.ActionID(rawID))
	return label, i18n.Tr("拖动排序或右键显隐")
}

func (e *selbarEditor) HandleEvent(win *host.Window, ev host.Event, _ *theme.Theme) (bool, bool) {
	p := gfx.Point{X: ev.X, Y: ev.Y}
	switch ev.Kind {
	case host.EventMouseMove:
		if e.pressed() {
			if !e.follow(p) {
				return true, false
			}
			e.drop = e.dropAt(selbar.ActionID(e.press), p)
			win.SetCursor(host.CursorSizeAll)
			return true, true
		}
		id, r, ok := e.buttonAt(p)
		return e.hover(win, p, string(id), r, ok, e.tip)

	case host.EventMouseLeave:
		if !e.dragging {
			return false, e.setHot(win, "", gfx.Rect{}, e.tip)
		}

	case host.EventMouseDown:
		if !e.bounds.Contains(p.X, p.Y) {
			return false, false
		}
		id, _, ok := e.buttonAt(p)
		if !ok {
			return true, false
		}
		switch ev.Button {
		case host.ButtonRight:
			widget.HidePopupTooltip()
			e.showMenu(win, id, host.CursorPos())
			return true, true
		case host.ButtonLeft:
			e.begin(win, string(id), p)
			return true, true
		}

	case host.EventMouseUp:
		if ev.Button != host.ButtonLeft || !e.pressed() {
			return false, false
		}
		idStr, dragged := e.end(win)
		e.drop = selbarDrop{}
		if dragged {
			if d := e.dropAt(selbar.ActionID(idStr), p); d.ok {
				e.applyMove(selbar.ActionID(idStr), d.enabled, d.index)
			}
		}
		return true, true
	}
	return false, false
}

func (e *selbarEditor) reset(win *host.Window) {
	e.clear(win)
	e.drop = selbarDrop{}
}

// ---------- Settings Page Wiring Helpers for catSelectionBar ----------

func (p *settingsPage) initSelBarControls(
	newTog func(bool) *widget.Toggle,
	newDD func([]string, int) *widget.Dropdown,
	newSeg func([]string) *widget.SegmentedControl,
	newEd func(string) *text.Editor,
) {
	p.selEnableTog = newTog(false)
	p.selAutoTog = newTog(true)
	p.selHoldTog = newTog(true)
	p.selHoldVals = []int{350, 500, 700, 900}
	p.selHoldSeg = newSeg([]string{"350ms", "500ms", "700ms", "900ms"})
	p.selClipFbTog = newTog(true)
	p.selOffsetVals = []int{0, 6, 12, 18}
	p.selOffsetSeg = newSeg([]string{"0", "6", "12", "18"})
	p.selBuiltinRulesTog = newTog(true)

	p.selSearchEd = newEd(selbar.DefaultSearchURLTemplate)
	p.selDisabledAppsEd = newEd("gameviewer.exe, mstsc.exe")
	p.selPureUIAAppsEd = newEd("winword.exe, wps.exe")
	p.selWebsitesEd = newEd("figma.com, *.github.com, !docs.figma.com")

	p.selbarEd = &selbarEditor{
		onChange: func() { p.scheduleSave(settingsSaveSoon) },
	}
	p.selResetBt = widget.Button{
		Kind: widget.ButtonLink,
		OnClick: func() {
			p.selbarEd.setItems(selbar.DefaultActions())
			p.scheduleSave(settingsSaveSoon)
			p.layoutControls()
			p.ws.invalidate()
		},
	}
	p.selImportPackBt = widget.Button{
		Kind: widget.ButtonStandard,
		OnClick: func() {
			if p.ws.opts.OnImportSelectionRulePack == nil {
				return
			}
			path, ok, _ := save.ShowOpenFileDialog("", i18n.Tr("导入 mioclip.rules/v1 规则包"), i18n.Tr("规则包文件 (*.json)"), "*.json")
			if !ok {
				return
			}
			summary, err := p.ws.opts.OnImportSelectionRulePack(path)
			if err != nil {
				p.setStatus(i18n.Trf("导入规则包失败：%s", err.Error()), true)
				return
			}
			p.refreshSelRulePacks()
			p.reloadFromConfig()
			p.layoutControls()
			p.setStatus(i18n.Trf("已导入规则包：%s", summary), false)
		},
	}
	p.selGotoAIBt = widget.Button{
		Kind: widget.ButtonLink,
		OnClick: func() {
			p.selectCat(catTranslate)
		},
	}
	_ = newDD
}

func (p *settingsPage) refreshSelRulePacks() {
	if p.ws == nil || p.ws.opts.SelectionRulePacks == nil {
		if m, err := selbar.BuiltinOfficialManifest(); err == nil {
			p.selBuiltinRuleCount = len(m.Items)
		}
		p.selPackViews = nil
		p.selPackDelBts = nil
		return
	}
	builtinCount, packs := p.ws.opts.SelectionRulePacks()
	p.selBuiltinRuleCount = builtinCount
	p.selPackViews = packs
	p.selPackDelBts = make([]widget.Button, len(packs))
	for i, pk := range packs {
		fn := pk.FileName
		p.selPackDelBts[i] = widget.Button{
			Kind:   widget.ButtonLink,
			Text:   i18n.Tr("移除"),
			Danger: true,
			OnClick: func() {
				if p.ws.opts.OnRemoveSelectionRulePack == nil {
					return
				}
				if err := p.ws.opts.OnRemoveSelectionRulePack(fn); err != nil {
					p.setStatus(err.Error(), true)
					return
				}
				p.refreshSelRulePacks()
				p.reloadFromConfig()
				p.layoutControls()
				p.setStatus(i18n.Tr("已移除规则包"), false)
			},
		}
	}
}

func (p *settingsPage) loadSelBarFromConfig(cfg config.Config, instant *theme.Theme) {
	sc := cfg.Suite.SelectionBar
	sc.Normalize()

	p.selEnableTog.SetChecked(sc.Enabled, instant)
	p.selAutoTog.SetChecked(sc.AutoTrigger, instant)
	p.selHoldTog.SetChecked(sc.HoldTrigger, instant)
	holdIdx := 1
	for i, v := range p.selHoldVals {
		if v == sc.HoldDelayMs {
			holdIdx = i
			break
		}
	}
	p.selHoldSeg.Selected = holdIdx
	p.selClipFbTog.SetChecked(sc.ClipboardFallback, instant)
	offIdx := 0
	for i, v := range p.selOffsetVals {
		if v == sc.OffsetYDip {
			offIdx = i
			break
		}
	}
	p.selOffsetSeg.Selected = offIdx
	p.selBuiltinRulesTog.SetChecked(sc.UseBuiltinRules, instant)
	p.selSearchEd.SetText(sc.SearchURLTemplate)
	p.selbarEd.setItems(sc.Actions)

	var disabledApps, pureUIAApps []string
	for _, r := range sc.AppRules {
		if !r.Enabled || strings.TrimSpace(r.Process) == "" {
			continue
		}
		switch r.Mode {
		case selbar.CaptureModeDisabled:
			disabledApps = append(disabledApps, r.Process)
		case selbar.CaptureModePureUIA:
			pureUIAApps = append(pureUIAApps, r.Process)
		}
	}
	p.selDisabledAppsEd.SetText(strings.Join(disabledApps, ", "))
	p.selPureUIAAppsEd.SetText(strings.Join(pureUIAApps, ", "))
	p.selWebsitesEd.SetText(strings.Join(sc.ExcludedWebsites, ", "))
	p.refreshSelRulePacks()
}

func (p *settingsPage) collectSelBarConfig(cfg *config.Config) {
	sc := &cfg.Suite.SelectionBar
	sc.Enabled = p.selEnableTog.Checked
	sc.AutoTrigger = p.selAutoTog.Checked
	sc.HoldTrigger = p.selHoldTog.Checked
	if i := p.selHoldSeg.Selected; i >= 0 && i < len(p.selHoldVals) {
		sc.HoldDelayMs = p.selHoldVals[i]
	}
	sc.ClipboardFallback = p.selClipFbTog.Checked
	if i := p.selOffsetSeg.Selected; i >= 0 && i < len(p.selOffsetVals) {
		sc.OffsetYDip = p.selOffsetVals[i]
	}
	sc.UseBuiltinRules = p.selBuiltinRulesTog.Checked
	sc.SearchURLTemplate = strings.TrimSpace(p.selSearchEd.Text())
	sc.Actions = slices.Clone(p.selbarEd.items)

	// Preserve any Aggressive rules set directly in config.json while applying UI-edited Disabled/PureUIA rules.
	var rules []selbar.AppRule
	for _, r := range sc.AppRules {
		if r.Mode == selbar.CaptureModeAggressive {
			rules = append(rules, r)
		}
	}
	for _, part := range splitRuleList(p.selDisabledAppsEd.Text()) {
		rules = append(rules, selbar.AppRule{Process: part, Mode: selbar.CaptureModeDisabled, Enabled: true})
	}
	for _, part := range splitRuleList(p.selPureUIAAppsEd.Text()) {
		rules = append(rules, selbar.AppRule{Process: part, Mode: selbar.CaptureModePureUIA, Enabled: true})
	}
	sc.AppRules = rules
	sc.ExcludedWebsites = splitRuleList(p.selWebsitesEd.Text())
	sc.Normalize()
}

func splitRuleList(raw string) []string {
	var out []string
	for _, tok := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ';' || r == '\n' || r == '\r' }) {
		if s := strings.TrimSpace(tok); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (p *settingsPage) reloadSelBarLabels() {
	p.selResetBt.Text = i18n.Tr("恢复默认")
	p.selImportPackBt.Text = i18n.Tr("导入 JSON 规则包…")
	p.selGotoAIBt.Text = i18n.Tr("配置 AI 接口")
	p.selSearchEd.SetPlaceholder(selbar.DefaultSearchURLTemplate)
	p.selDisabledAppsEd.SetPlaceholder(i18n.Tr("例如：gameviewer.exe, photoshop.exe（逗号分隔，支持 *）"))
	p.selPureUIAAppsEd.SetPlaceholder(i18n.Tr("例如：winword.exe, wps.exe（仅无感 UIA / 延迟取词）"))
	p.selWebsitesEd.SetPlaceholder(i18n.Tr("例如：figma.com, *.github.com, !docs.figma.com"))
	for i := range p.selPackDelBts {
		p.selPackDelBts[i].Text = i18n.Tr("移除")
	}
}

func (p *settingsPage) selBarRows(add func(settingRow)) {
	add(settingRow{header: i18n.Tr("划词工具条")})
	add(settingRow{
		icon:  icons.Text,
		title: i18n.Tr("启用划词工具条"),
		desc:  i18n.Tr("选中文本时自动在选区附近弹出 Fluent 悬浮工具条（默认关闭，随时可开关）"),
		tog:   p.selEnableTog,
	})
	add(settingRow{
		icon:  icons.Mouse,
		title: i18n.Tr("自动划词触发"),
		desc:  i18n.Tr("支持鼠标拖选、双击/三击选词与 Shift+单击扩选，自动避让窗口拖拽与全屏游戏"),
		tog:   p.selAutoTog,
	})
	add(settingRow{
		icon:  icons.Clipboard,
		title: i18n.Tr("长按空白输入框弹出粘贴"),
		desc:  i18n.Tr("在可编辑输入框内按住左键静止达到阈值时弹出粘贴按钮，只读区域自动静默"),
		tog:   p.selHoldTog,
	})
	if p.selHoldTog.Checked {
		add(settingRow{
			icon:  icons.History,
			title: i18n.Tr("长按触发时长"),
			desc:  i18n.Tr("左键静止保持多久后呼出粘贴工具条"),
			seg:   p.selHoldSeg,
		})
	}
	add(settingRow{
		icon:  icons.Copy,
		title: i18n.Tr("剪贴板无损回退"),
		desc:  i18n.Tr("优先零干扰 UIA 与终端自动复制监听；仅在不支持 UIA 的窗口无损借用剪贴板并在连续异常时自动熔断"),
		tog:   p.selClipFbTog,
	})
	add(settingRow{
		icon:  icons.TrimTop,
		title: i18n.Tr("工具条垂直间距 (DIP)"),
		desc:  i18n.Tr("增加悬浮工具条与选区文字之间的额外留白距离"),
		seg:   p.selOffsetSeg,
	})

	add(settingRow{header: i18n.Tr("工具条按钮"), btns: []*widget.Button{&p.selResetBt}})
	add(settingRow{plain: i18n.Tr("拖动按钮可调整顺序或拖入下方隐藏区，右键也可切换显隐；剪切/粘贴/链接/路径/邮件按选区上下文自动显隐。")})
	add(settingRow{block: p.selbarEd})

	add(settingRow{header: i18n.Tr("搜索与 AI 快捷操作")})
	add(settingRow{
		icon:  icons.Search,
		title: i18n.Tr("网页搜索地址模板"),
		desc:  i18n.Tr("使用 %s 作为搜索词占位符，如 Bing、Google 或百度"),
		ed:    p.selSearchEd,
		ctrlW: 260,
	})
	add(settingRow{
		icon:  icons.Sparkles,
		title: i18n.Tr("AI 快捷总结 / 润色 / 解释"),
		desc:  i18n.Tr("直接复用「翻译与 AI」中的 OpenAI 兼容模型与密钥配置，支持流式展示与一键替换原文"),
		btns:  []*widget.Button{&p.selGotoAIBt},
	})

	add(settingRow{header: i18n.Tr("应用与网站规则（兼容 mioclip.rules/v1）"), btns: []*widget.Button{&p.selImportPackBt}})
	builtinDesc := i18n.Tr("内置 MIT 开源官方适配规则（Office/WPS、终端、文件管理器、看图器、浏览器）")
	if p.selBuiltinRuleCount > 0 {
		builtinDesc = i18n.Trf("内置 MIT 官方规则种子（%d 条），自动适配 Office/WPS、终端、文件管理器、看图器与主流浏览器", p.selBuiltinRuleCount)
	}
	add(settingRow{
		icon:  icons.Apps,
		title: i18n.Tr("启用内置官方规则库"),
		desc:  builtinDesc,
		tog:   p.selBuiltinRulesTog,
	})
	for i, pk := range p.selPackViews {
		desc := i18n.Trf("%s · %d 条规则", pk.FileName, pk.RuleCount)
		if pk.Version != "" {
			desc = i18n.Trf("%s · v%s · %d 条规则", pk.FileName, pk.Version, pk.RuleCount)
		}
		if pk.Err != "" {
			desc = i18n.Trf("加载异常：%s", pk.Err)
		}
		add(settingRow{
			icon:  icons.File,
			title: pk.Name,
			desc:  desc,
			btns:  []*widget.Button{&p.selPackDelBts[i]},
		})
	}
	add(settingRow{
		icon:  icons.EyeOff,
		title: i18n.Tr("静默应用列表（本地优先）"),
		desc:  i18n.Tr("在这些进程中彻底禁止自动弹出划词工具条，优先级高于所有规则包"),
		ed:    p.selDisabledAppsEd,
		ctrlW: 260,
	})
	add(settingRow{
		icon:  icons.Cursor,
		title: i18n.Tr("无感取词应用（仅 UIA / 延迟取词）"),
		desc:  i18n.Tr("禁止自动发送复制快捷键，UIA 读不到时仅在点击动作后再取词"),
		ed:    p.selPureUIAAppsEd,
		ctrlW: 260,
	})
	add(settingRow{
		icon:  icons.Globe,
		title: i18n.Tr("网站排除与白名单规则"),
		desc:  i18n.Tr("支持精确域名、*.子域名、路径通配符、!白名单例外与 regex: 正则"),
		ed:    p.selWebsitesEd,
		ctrlW: 260,
	})
}
