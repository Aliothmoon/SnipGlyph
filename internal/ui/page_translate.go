//go:build windows

package ui

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/translate"
)

// translatePage is the built-in Translation & OCR Workbench inside Workspace.
// It shares the exact Fluent card aesthetics and shimmer motion of the floating
// Popup while offering quick screenshot actions and side-by-side workspace cards.
type translatePage struct {
	ws    *Workspace
	focus pageFocus

	// Toolbar controls
	ocrBt        widget.Button
	shotTrBt     widget.Button
	targetLangs  []translate.Lang
	targetDD     *widget.Dropdown
	customLangEd *text.Editor
	engineDD     *widget.Dropdown
	translBt     widget.Button

	// Card controls
	source      *text.Editor
	result      *text.Editor
	clearSrc    widget.Button
	copySrc     widget.Button
	pasteSrc    widget.Button
	pasteSrcTm  *time.Timer
	copyRes     widget.Button
	copySrcTm   *time.Timer
	copyResTm   *time.Timer
	autoTransBt widget.Button
	autoTransOn bool
	debounceTm  *time.Timer
	startedKey  string // source, engine and target of the latest translation started

	// Request state
	seq           int
	cancel        context.CancelFunc
	translating   bool
	resultErr     bool
	directionText string
	shimmerStart  time.Time
	hasEngines    bool
	engineDef     int // the settings' default engine index when the engines were last synced

	// Layout rects (DIP)
	bounds   gfx.Rect
	toolbarR gfx.Rect
	srcCardR gfx.Rect
	resCardR gfx.Rect
}

func newTranslatePage(ws *Workspace) *translatePage {
	tr := i18n.Current()
	p := &translatePage{
		ws:            ws,
		directionText: tr.PopupResult,
	}

	p.ocrBt = widget.Button{
		Kind:     widget.ButtonStandard,
		Icon:     icons.Camera,
		Text:     tr.ActionScreenshotOCR,
		Disabled: ws.opts.TriggerScreenshotOCR == nil,
		OnClick: func() {
			if ws.opts.TriggerScreenshotOCR != nil {
				ws.HideImmediate()
				ws.opts.TriggerScreenshotOCR()
			}
		},
	}
	p.shotTrBt = widget.Button{
		Kind:     widget.ButtonStandard,
		Icon:     icons.Translate,
		Text:     tr.ActionScreenshotTranslate,
		Disabled: ws.opts.TriggerScreenshotTranslate == nil,
		OnClick: func() {
			if ws.opts.TriggerScreenshotTranslate != nil {
				ws.HideImmediate()
				ws.opts.TriggerScreenshotTranslate()
			}
		},
	}

	p.targetLangs = buildTargetLangs(p.ws.configuredTarget())
	p.customLangEd = text.New(text.Config{
		FontSize:    12.5,
		Placeholder: "fa",
		// A half-typed code ("f" on the way to "fa") is no language: the code is used
		// on Enter, as in the popup, not on each pause while it is typed.
		OnChange: func(string) { ws.invalidate() },
		OnSubmit: func(string) {
			if strings.TrimSpace(p.source.Text()) != "" {
				p.startTranslate()
			}
		},
	})
	p.targetDD = widget.NewDropdown(p.targetLangLabels(), 0)
	p.targetDD.OnChange = func(idx int) {
		if idx == len(p.targetLangs) {
			if !p.bounds.Empty() {
				p.layout(p.bounds)
			}
			if ws.win != nil {
				p.customLangEd.Focus(ws.win, true, theme.Current().ReducedMotion)
			}
			if strings.TrimSpace(p.customLangEd.Text()) != "" && strings.TrimSpace(p.source.Text()) != "" {
				p.startTranslate()
			}
			ws.invalidate()
			return
		}
		if p.customLangEd.Focused() && ws.win != nil {
			p.customLangEd.Focus(ws.win, false, theme.Current().ReducedMotion)
		}
		if !p.bounds.Empty() {
			p.layout(p.bounds)
		}
		if strings.TrimSpace(p.source.Text()) != "" {
			p.startTranslate()
		}
		ws.invalidate()
	}

	p.engineDD = widget.NewDropdown(nil, 0)
	p.engineDD.OnChange = func(int) {
		if strings.TrimSpace(p.source.Text()) != "" && p.result.Text() != "" {
			p.startTranslate()
		}
	}

	p.autoTransBt = widget.Button{
		Kind:    widget.ButtonSubtle,
		Text:    i18n.Tr("自动翻译"),
		Tooltip: i18n.Tr("输入停顿 550ms 自动翻译（输入法拼写期间延迟触发）"),
		OnClick: func() {
			p.autoTransOn = !p.autoTransOn
			if p.autoTransOn {
				p.autoTransBt.Kind = widget.ButtonStandard
				p.scheduleAutoTranslate()
			} else {
				p.autoTransBt.Kind = widget.ButtonSubtle
				if p.debounceTm != nil {
					p.debounceTm.Stop()
				}
			}
			p.ws.invalidate()
		},
	}

	p.translBt = widget.Button{
		Kind:     widget.ButtonPrimary,
		Icon:     icons.Translate,
		Text:     tr.PopupTranslate,
		Disabled: true,
		OnClick:  p.startTranslate,
	}

	p.source = text.New(text.Config{
		Multiline:   true,
		Borderless:  true,
		FontSize:    14,
		Placeholder: tr.InputHintEmpty,
		OnChange: func(s string) {
			p.source.SetRTL(translate.IsRTLText(s))
			has := strings.TrimSpace(s) != ""
			p.clearSrc.Disabled = s == ""
			p.copySrc.Disabled = !has
			p.copySrc.Text = i18n.Current().PopupCopy
			p.copySrc.Icon = icons.None
			p.translBt.Disabled = !has || !p.hasEngines
			p.scheduleAutoTranslate()
			ws.invalidate()
		},
	})
	p.result = text.New(text.Config{
		Multiline:  true,
		ReadOnly:   true,
		Borderless: true,
		FontSize:   14,
	})

	p.clearSrc = widget.Button{
		Kind:     widget.ButtonIcon,
		Icon:     icons.Clear,
		Tooltip:  i18n.Tr("清空"),
		Disabled: true,
		OnClick: func() {
			p.cancelInFlight()
			p.source.SetRTL(false)
			p.source.SetText("")
			p.result.SetRTL(false)
			p.result.SetText("")
			p.resultErr = false
			p.directionText = i18n.Current().PopupResult
			p.clearSrc.Disabled = true
			p.copySrc.Disabled = true
			p.copyRes.Disabled = true
			p.translBt.Disabled = true
			p.source.Focus(ws.win, true, theme.Current().ReducedMotion)
			ws.invalidate()
		},
	}
	p.copySrc = widget.Button{
		Kind:     widget.ButtonLink,
		Text:     tr.PopupCopy,
		Disabled: true,
		OnClick:  func() { p.copyFrom(&p.copySrc, &p.copySrcTm, lf(p.source.Text())) },
	}
	p.pasteSrc = widget.Button{
		Kind:    widget.ButtonLink,
		Text:    i18n.Tr("粘贴"),
		Tooltip: i18n.Tr("用剪贴板中的文字替换原文并翻译"),
		OnClick: p.pasteSource,
	}
	p.copyRes = widget.Button{
		Kind:     widget.ButtonLink,
		Text:     tr.PopupCopy,
		Disabled: true,
		OnClick:  func() { p.copyFrom(&p.copyRes, &p.copyResTm, lf(p.result.Text())) },
	}

	p.syncEngines()
	return p
}

func buildTargetLangs(custom translate.Lang) []translate.Lang {
	out := make([]translate.Lang, 0, len(translate.Targets)+2)
	out = append(out, translate.Auto)
	out = append(out, translate.Targets...)
	trimmed := translate.Lang(strings.TrimSpace(string(custom)))
	if trimmed != "" && trimmed != translate.Auto && !translate.IsBuiltinTarget(trimmed) {
		out = append(out, trimmed)
	}
	return out
}

func (p *translatePage) isCustomTarget() bool {
	return p.targetDD != nil && p.targetDD.Selected == len(p.targetLangs)
}

// customTargetEmpty reports whether "Custom…" is chosen but no code is entered yet: there
// is no target to translate into, and it must not quietly become the automatic one.
func (p *translatePage) customTargetEmpty() bool {
	return p.isCustomTarget() && strings.TrimSpace(p.customLangEd.Text()) == ""
}

func (p *translatePage) syncTargets() {
	wasCustom := p.isCustomTarget()
	prev := p.selectedTarget()
	p.targetLangs = buildTargetLangs(p.ws.configuredTarget())
	if p.targetDD == nil {
		return
	}
	p.targetDD.Items = p.targetLangLabels()
	if wasCustom {
		p.targetDD.Selected = len(p.targetLangs)
		return
	}
	sel := 0
	for i, l := range p.targetLangs {
		if l == prev {
			sel = i
			break
		}
	}
	p.targetDD.Selected = sel
}

func (p *translatePage) syncEngines() {
	p.syncEnginesReset(false)
}

func (p *translatePage) syncEnginesReset(resetDefault bool) {
	var names []string
	def := 0
	if p.ws.opts.Engines != nil {
		names, def = p.ws.opts.Engines()
	}
	p.hasEngines = len(names) > 0
	// The engine picked here is kept across settings saves; only a change of the default
	// engine in the settings moves it back to the default.
	defChanged := def != p.engineDef
	p.engineDef = def
	if len(names) == 0 {
		p.engineDD.Items = []string{i18n.Current().NoTranslateEngine}
		p.engineDD.Selected = 0
	} else {
		prev := p.engineDD.Selected
		prevName := ""
		if prev >= 0 && prev < len(p.engineDD.Items) {
			prevName = p.engineDD.Items[prev]
		}
		sameLen := len(p.engineDD.Items) == len(names)
		p.engineDD.Items = names
		sel := -1
		if !resetDefault || !defChanged {
			sel = slices.Index(names, prevName)
			if sel < 0 && !resetDefault && sameLen && prev >= 0 && prev < len(names) {
				sel = prev // same engines, names relabeled for a new UI language
			}
		}
		if sel < 0 {
			sel = max(0, min(def, len(names)-1))
		}
		p.engineDD.Selected = sel
	}
	p.translBt.Disabled = strings.TrimSpace(p.source.Text()) == "" || !p.hasEngines
}

func (p *translatePage) LoadText(source, translation string) {
	p.cancelInFlight()
	tr := i18n.Current()
	p.source.SetRTL(translate.IsRTLText(source))
	p.source.SetText(source)
	p.result.SetRTL(translate.IsRTLText(translation))
	p.result.SetText(translation)
	p.resultErr = false
	p.directionText = tr.PopupResult
	hasSrc := strings.TrimSpace(source) != ""
	p.clearSrc.Disabled = source == ""
	p.copySrc.Disabled = !hasSrc
	p.copySrc.Text = tr.PopupCopy
	p.copySrc.Icon = icons.None
	p.copyRes.Disabled = strings.TrimSpace(translation) == ""
	p.copyRes.Text = tr.PopupCopy
	p.copyRes.Icon = icons.None
	p.translBt.Disabled = !hasSrc || !p.hasEngines
	p.ws.invalidate()
}

func (p *translatePage) reloadLabels() {
	tr := i18n.Current()
	p.ocrBt.Text = tr.ActionScreenshotOCR
	p.shotTrBt.Text = tr.ActionScreenshotTranslate
	p.translBt.Text = tr.PopupTranslate
	p.autoTransBt.Text = i18n.Tr("自动翻译")
	p.autoTransBt.Tooltip = i18n.Tr("输入停顿 550ms 自动翻译（输入法拼写期间延迟触发）")
	p.clearSrc.Tooltip = i18n.Tr("清空")
	p.pasteSrc.Tooltip = i18n.Tr("用剪贴板中的文字替换原文并翻译")
	if p.pasteSrcTm == nil {
		p.pasteSrc.Text = i18n.Tr("粘贴")
	}
	p.source.SetPlaceholder(tr.InputHintEmpty)
	if p.copySrc.Icon == icons.None {
		p.copySrc.Text = tr.PopupCopy
	}
	if p.copyRes.Icon == icons.None {
		p.copyRes.Text = tr.PopupCopy
	}
	if !p.translating && !p.resultErr && p.result.Text() == "" {
		p.directionText = tr.PopupResult
	}
	p.syncTargets()
	p.syncEngines()
}

func (p *translatePage) targetLangLabels() []string {
	tr := i18n.Current()
	out := make([]string, len(p.targetLangs)+1)
	for i, l := range p.targetLangs {
		if l == translate.Auto {
			if tr.Lang == i18n.En {
				out[i] = "Auto target"
			} else {
				out[i] = i18n.Tr("自动方向")
			}
		} else {
			out[i] = l.Name()
		}
	}
	out[len(p.targetLangs)] = i18n.Tr("自定义…")
	return out
}

func (p *translatePage) selectedTarget() translate.Lang {
	if p.isCustomTarget() {
		if code := strings.TrimSpace(p.customLangEd.Text()); code != "" {
			return translate.Lang(code)
		}
		return translate.Auto
	}
	if p.targetDD == nil || p.targetDD.Selected < 0 || p.targetDD.Selected >= len(p.targetLangs) {
		return translate.Auto
	}
	return p.targetLangs[p.targetDD.Selected]
}

func (p *translatePage) cancelInFlight() {
	p.seq++
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
	p.translating = false
}

func (p *translatePage) startTranslate() {
	src := strings.TrimSpace(lf(p.source.Text()))
	if src == "" {
		return
	}
	if p.customTargetEmpty() {
		if p.ws.win != nil {
			p.customLangEd.Focus(p.ws.win, true, theme.Current().ReducedMotion)
		}
		p.ws.invalidate()
		return
	}
	if !p.hasEngines || p.ws.opts.TranslateText == nil {
		p.resultErr = true
		p.result.SetRTL(false)
		p.result.SetText(i18n.Current().NoTranslateEngine)
		p.copyRes.Disabled = true
		p.ws.invalidate()
		return
	}

	p.cancelInFlight()
	p.startedKey = p.autoKey()
	seq := p.seq
	ctx, cancel := context.WithTimeout(Context(), 60*time.Second)
	p.cancel = cancel
	p.translating = true
	p.resultErr = false
	p.shimmerStart = time.Now()
	p.result.SetRTL(false)
	p.result.SetText(i18n.Current().PopupTranslating)
	p.copyRes.Disabled = true
	p.ws.invalidate()

	engIdx := p.engineDD.Selected
	target := p.selectedTarget()
	resolvedTarget := target
	if resolvedTarget == "" || resolvedTarget == translate.Auto {
		resolvedTarget = p.ws.autoTarget(src)
	}
	go func() {
		var dir, translated string
		var err error
		if p.ws.opts.TranslateTextStream != nil {
			dir, translated, err = p.ws.opts.TranslateTextStream(ctx, src, engIdx, target, func(partial string) {
				Post(func() {
					if !p.ws.disposed && seq == p.seq {
						p.result.SetRTL(translate.UseRTL(resolvedTarget, partial))
						p.result.SetText(partial)
						p.ws.invalidate()
					}
				})
			})
		} else {
			dir, translated, err = p.ws.opts.TranslateText(ctx, src, engIdx)
		}
		cancel()
		Post(func() {
			if p.ws.disposed || seq != p.seq {
				return
			}
			p.translating = false
			p.cancel = nil
			if dir != "" {
				p.directionText = dir
			}
			if err != nil {
				p.resultErr = true
				p.result.SetRTL(false)
				p.result.SetText(err.Error())
				p.copyRes.Disabled = true
			} else {
				p.resultErr = false
				p.result.SetRTL(translate.UseRTL(resolvedTarget, translated))
				p.result.SetText(translated)
				p.copyRes.Text = i18n.Current().PopupCopy
				p.copyRes.Icon = icons.None
				p.copyRes.Disabled = strings.TrimSpace(translated) == ""
			}
			p.ws.invalidate()
		})
	}()
}

func (p *translatePage) copyFrom(btn *widget.Button, timer **time.Timer, val string) {
	copyTextAsync(val, func(err error) {
		if p.ws.disposed {
			return
		}
		tr := i18n.Current()
		if err != nil {
			btn.Text = tr.PopupCopyRetry
			btn.Icon = icons.None
		} else {
			btn.Text = tr.PopupCopied
			btn.Icon = icons.Check
			if *timer != nil {
				(*timer).Stop()
			}
			*timer = time.AfterFunc(1600*time.Millisecond, func() {
				Post(func() {
					if !p.ws.disposed {
						btn.Text = i18n.Current().PopupCopy
						btn.Icon = icons.None
						p.ws.invalidate()
					}
				})
			})
		}
		p.ws.invalidate()
	})
}

// pasteSource replaces the source with the clipboard's text and translates it.
func (p *translatePage) pasteSource() {
	pasteTextAsync(func(s string) {
		if p.ws.disposed {
			return
		}
		if strings.TrimSpace(s) == "" {
			flashButton(&p.pasteSrc, &p.pasteSrcTm, i18n.Tr("剪贴板没有文字"), func() string { return i18n.Tr("粘贴") },
				func() bool { return !p.ws.disposed }, p.ws.invalidate)
			p.ws.invalidate()
			return
		}
		p.LoadText(s, "")
		if p.ws.win != nil {
			p.source.Focus(p.ws.win, true, theme.Current().ReducedMotion)
		}
		p.startTranslate()
	})
}

func (p *translatePage) close() {
	p.cancelInFlight()
	if p.copySrcTm != nil {
		p.copySrcTm.Stop()
	}
	if p.pasteSrcTm != nil {
		p.pasteSrcTm.Stop()
	}
	if p.copyResTm != nil {
		p.copyResTm.Stop()
	}
	if p.debounceTm != nil {
		p.debounceTm.Stop()
	}
	p.customLangEd.Close()
	p.source.Close()
	p.result.Close()
}

func (p *translatePage) statusSummary() (hint, count string, isErr bool) {
	n := utf8.RuneCountInString(p.source.Text())
	if n > 0 {
		count = i18n.Trf("%d 字符", n)
	}
	if p.resultErr {
		return p.result.Text(), count, true
	}
	return i18n.Current().PopupHint, count, false
}

func (p *translatePage) layout(r gfx.Rect) {
	p.bounds = r
	const barH float32 = 36
	p.toolbarR = gfx.Rect{X: r.X, Y: r.Y, W: r.W, H: barH}

	// Left quick capture buttons
	p.ocrBt.Bounds = gfx.Rect{X: r.X, Y: r.Y + 2, W: 112, H: 32}
	p.shotTrBt.Bounds = gfx.Rect{X: p.ocrBt.Bounds.Right() + 8, Y: r.Y + 2, W: 112, H: 32}

	// Right [custom-lang editor] + target-lang selector + engine selector + primary translate CTA
	p.translBt.Bounds = gfx.Rect{X: r.Right() - 96, Y: r.Y + 2, W: 96, H: 32}
	avail := max(180, p.translBt.Bounds.X-p.shotTrBt.Bounds.Right()-24)
	if p.isCustomTarget() {
		customW := float32(76)
		rem := max(168, avail-customW-8)
		ddW := min(152, max(92, rem*0.54))
		langW := min(108, max(76, rem-ddW-8))
		p.engineDD.Bounds = gfx.Rect{X: p.translBt.Bounds.X - ddW - 8, Y: r.Y + 2, W: ddW, H: 32}
		p.targetDD.Bounds = gfx.Rect{X: p.engineDD.Bounds.X - langW - 8, Y: r.Y + 2, W: langW, H: 32}
		p.customLangEd.SetBounds(gfx.Rect{X: p.targetDD.Bounds.X - customW - 8, Y: r.Y + 2, W: customW, H: 32})
	} else {
		ddW := min(160, max(108, avail*0.56))
		langW := min(116, max(88, avail-ddW-8))
		p.engineDD.Bounds = gfx.Rect{X: p.translBt.Bounds.X - ddW - 8, Y: r.Y + 2, W: ddW, H: 32}
		p.targetDD.Bounds = gfx.Rect{X: p.engineDD.Bounds.X - langW - 8, Y: r.Y + 2, W: langW, H: 32}
		p.customLangEd.SetBounds(gfx.Rect{})
	}

	// Side-by-side split workbench cards
	bodyY := p.toolbarR.Bottom() + 10
	bodyH := max(140, r.Bottom()-bodyY)
	const gap float32 = 12
	colW := (r.W - gap) * 0.5
	p.srcCardR = gfx.Rect{X: r.X, Y: bodyY, W: colW, H: bodyH}
	p.resCardR = gfx.Rect{X: p.srcCardR.Right() + gap, Y: bodyY, W: r.W - colW - gap, H: bodyH}

	wCopySrc := uiLinkBtnWidth(&p.copySrc)
	p.copySrc.Bounds = gfx.Rect{X: p.srcCardR.Right() - 10 - wCopySrc, Y: p.srcCardR.Y + 8, W: wCopySrc, H: 24}
	wPaste := uiLinkBtnWidth(&p.pasteSrc)
	p.pasteSrc.Bounds = gfx.Rect{X: p.copySrc.Bounds.X - 2 - wPaste, Y: p.srcCardR.Y + 8, W: wPaste, H: 24}
	p.clearSrc.Bounds = gfx.Rect{X: p.pasteSrc.Bounds.X - 4 - 24, Y: p.srcCardR.Y + 8, W: 24, H: 24}
	wAuto := uiLinkBtnWidth(&p.autoTransBt) + 8
	p.autoTransBt.Bounds = gfx.Rect{X: p.clearSrc.Bounds.X - 6 - wAuto, Y: p.srcCardR.Y + 8, W: wAuto, H: 24}
	p.source.SetBounds(gfx.Rect{
		X: p.srcCardR.X + 12,
		Y: p.srcCardR.Y + 38,
		W: max(40, p.srcCardR.W-14),
		H: max(40, p.srcCardR.H-48),
	})

	wCopyRes := uiLinkBtnWidth(&p.copyRes)
	p.copyRes.Bounds = gfx.Rect{X: p.resCardR.Right() - 10 - wCopyRes, Y: p.resCardR.Y + 8, W: wCopyRes, H: 24}
	p.result.SetBounds(gfx.Rect{
		X: p.resCardR.X + 12,
		Y: p.resCardR.Y + 38,
		W: max(40, p.resCardR.W-14),
		H: max(40, p.resCardR.H-48),
	})
}

func (p *translatePage) handleOverlay(ev host.Event, th *theme.Theme) bool {
	for _, dd := range []*widget.Dropdown{p.targetDD, p.engineDD} {
		if dd.IsOpen() {
			if c, d := dd.HandleOverlayEvent(p.ws.win, ev, th, p.ws.win.HeightDIP()); c || d {
				if c {
					return true
				}
				p.ws.invalidate()
			}
		}
	}
	return false
}

// focusables lists the controls in Tab order: the toolbar, then each card.
func (p *translatePage) focusables() []widget.Focusable {
	items := []widget.Focusable{&p.ocrBt, &p.shotTrBt}
	if p.isCustomTarget() {
		items = append(items, editorFocus{p.customLangEd})
	}
	items = append(items, p.targetDD)
	if p.hasEngines {
		items = append(items, p.engineDD)
	}
	items = append(items, &p.translBt, editorFocus{p.source}, &p.clearSrc, &p.pasteSrc, &p.copySrc)
	if p.result.Text() != "" {
		items = append(items, editorFocus{p.result})
	}
	return append(items, &p.copyRes)
}

func (p *translatePage) handleEvent(ev host.Event, th *theme.Theme) (bool, bool) {
	dirty := false

	if widget.IsTabKey(ev) {
		p.focus.move(p.ws.win, p.focusables(), ev.Mods.Shift, th)
		return true, true
	}
	if ev.Kind == host.EventKeyDown && p.focus.key(p.ws.win, ev, th) {
		return true, true
	}

	if ev.Kind == host.EventKeyDown && ev.VK == 0x0D && ev.Mods.Ctrl {
		p.startTranslate()
		return true, true
	}

	if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft {
		p.focus.at(p.focusables(), ev.X, ev.Y)
		if !p.isCustomTarget() || !p.customLangEd.Bounds().Contains(ev.X, ev.Y) {
			p.customLangEd.Focus(p.ws.win, false, th.ReducedMotion)
		}
		if !p.source.Bounds().Contains(ev.X, ev.Y) {
			p.source.Focus(p.ws.win, false, th.ReducedMotion)
		}
		if !p.result.Bounds().Contains(ev.X, ev.Y) {
			p.result.Focus(p.ws.win, false, th.ReducedMotion)
		}
	}

	now := time.Now()
	for _, bt := range []*widget.Button{&p.ocrBt, &p.shotTrBt, &p.translBt, &p.autoTransBt, &p.clearSrc, &p.pasteSrc, &p.copySrc, &p.copyRes} {
		c, d := bt.HandleEvent(p.ws.win, ev, th)
		p.ws.buttonTip(bt, ev, now)
		if c {
			return true, true
		} else if d {
			dirty = true
		}
	}

	if c, d := p.targetDD.HandleEvent(p.ws.win, ev, th); c {
		p.engineDD.Close(th)
		return true, true
	} else if d {
		dirty = true
	}
	if p.hasEngines {
		if c, d := p.engineDD.HandleEvent(p.ws.win, ev, th); c {
			p.targetDD.Close(th)
			return true, true
		} else if d {
			dirty = true
		}
	}

	if p.isCustomTarget() {
		if c, d := p.customLangEd.HandleEvent(p.ws.win, ev, th); c {
			return true, true
		} else if d {
			dirty = true
		}
	}
	if c, d := p.source.HandleEvent(p.ws.win, ev, th); c {
		return true, true
	} else if d {
		dirty = true
	}
	if c, d := p.result.HandleEvent(p.ws.win, ev, th); c {
		return true, true
	} else if d {
		dirty = true
	}

	return false, dirty
}

func (p *translatePage) draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	pal := th.Palette
	tr := i18n.Current()
	keep := false

	for _, bt := range []*widget.Button{&p.ocrBt, &p.shotTrBt, &p.translBt} {
		if bt.Draw(c, th, now) {
			keep = true
		}
	}
	if p.isCustomTarget() {
		if p.customLangEd.Draw(c, th, now) {
			keep = true
		}
	}
	if p.targetDD.Draw(c, th, now) {
		keep = true
	}
	if p.engineDD.Draw(c, th, now) {
		keep = true
	}

	// Source card
	c.DrawFluentSurface(p.srcCardR, theme.RadiusCard, pal.LayerStrong, pal.Stroke, pal.Bevel, th.Dark)
	c.DrawText(tr.PopupSource, gfx.Rect{X: p.srcCardR.X + 14, Y: p.srcCardR.Y + 8, W: 140, H: 24}, gfx.TextStyle{
		Family: th.FontSans, Size: 12.5, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter,
	}, pal.Ink2)
	if p.autoTransBt.Draw(c, th, now) {
		keep = true
	}
	if p.clearSrc.Draw(c, th, now) {
		keep = true
	}
	if p.pasteSrc.Draw(c, th, now) {
		keep = true
	}
	if p.copySrc.Draw(c, th, now) {
		keep = true
	}
	c.Line(p.srcCardR.X+12, p.srcCardR.Y+35, p.srcCardR.Right()-12, p.srcCardR.Y+35, pal.Stroke, 1, false)
	if p.source.Draw(c, th, now) {
		keep = true
	}

	// Translation card
	resStroke := pal.Stroke
	if p.resultErr {
		resStroke = pal.Danger.WithAlpha(0.5)
	}
	c.DrawFluentSurface(p.resCardR, theme.RadiusCard, pal.LayerStrong, resStroke, pal.Bevel, th.Dark)
	if p.translating && !th.ReducedMotion {
		keep = true
		phase := float32(math.Mod(now.Sub(p.shimmerStart).Seconds()*1.3, 1.0))
		c.PushRoundedClip(p.resCardR, theme.RadiusCard)
		barW := p.resCardR.W * 0.34
		bx := p.resCardR.X - barW + (p.resCardR.W+barW)*phase
		c.FillRoundedRect(gfx.Rect{X: bx, Y: p.resCardR.Y, W: barW, H: 2.5}, 1.25, pal.Accent)
		c.PopRoundedClip()
	}

	dirCol := pal.Ink2
	if p.resultErr {
		dirCol = pal.Danger
	}
	c.DrawText(p.directionText, gfx.Rect{
		X: p.resCardR.X + 14, Y: p.resCardR.Y + 8,
		W: max(40, p.copyRes.Bounds.X-(p.resCardR.X+20)), H: 24,
	}, gfx.TextStyle{
		Family: th.FontSans, Size: 12.5, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter, Ellipsis: true,
	}, dirCol)
	if p.copyRes.Draw(c, th, now) {
		keep = true
	}
	c.Line(p.resCardR.X+12, p.resCardR.Y+35, p.resCardR.Right()-12, p.resCardR.Y+35, pal.Stroke, 1, false)
	if p.result.Text() == "" && !p.translating && !p.resultErr {
		p.drawEmptyResult(c, th)
	} else if p.result.Draw(c, th, now) {
		keep = true
	}
	p.focus.Draw(c, th)

	return keep
}

// drawEmptyResult fills the empty result card with where the translation will appear and
// the other ways to start one.
func (p *translatePage) drawEmptyResult(c *gfx.Canvas, th *theme.Theme) {
	// The source placeholder already says how to translate typed text.
	hint := ""
	if p.ws.opts.CurrentConfig != nil {
		hk := p.ws.opts.CurrentConfig().Hotkeys
		hk.ScreenshotTranslate, hk.SelectionTranslate = keyNoBreak(hk.ScreenshotTranslate), keyNoBreak(hk.SelectionTranslate)
		switch {
		case hk.ScreenshotTranslate != "" && hk.SelectionTranslate != "":
			hint = i18n.Trf("也可以按 %s 截图翻译，或选中文字后按 %s 划词翻译", hk.ScreenshotTranslate, hk.SelectionTranslate)
		case hk.ScreenshotTranslate != "":
			hint = i18n.Trf("也可以按 %s 截图翻译", hk.ScreenshotTranslate)
		case hk.SelectionTranslate != "":
			hint = i18n.Trf("也可以选中文字后按 %s 划词翻译", hk.SelectionTranslate)
		}
	}
	drawEmptyState(c, th, p.result.Bounds(), icons.Translate, i18n.Tr("译文会显示在这里"), hint)
}

func (p *translatePage) drawOverlay(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	if p.targetDD.DrawOverlay(c, th, now) {
		return true
	}
	if p.engineDD.DrawOverlay(c, th, now) {
		return true
	}
	return false
}

// autoKey identifies what a translation would be for: the source text, engine and target.
func (p *translatePage) autoKey() string {
	return fmt.Sprintf("%d\x00%s\x00%s", p.engineDD.Selected, p.selectedTarget(), strings.TrimSpace(lf(p.source.Text())))
}

// scheduleAutoTranslate debounces live typing translation by 550ms and defers automatically
// while the user is actively composing CJK text in an IME.
func (p *translatePage) scheduleAutoTranslate() {
	if !p.autoTransOn {
		return
	}
	if p.debounceTm != nil {
		p.debounceTm.Stop()
	}
	if strings.TrimSpace(p.source.Text()) == "" || !p.hasEngines || p.customTargetEmpty() {
		return
	}
	p.debounceTm = time.AfterFunc(550*time.Millisecond, func() {
		Post(func() {
			if p.ws.disposed || !p.autoTransOn {
				return
			}
			if p.source.IMEComposing() {
				p.scheduleAutoTranslate()
				return
			}
			// Text typed while a translation runs still gets translated: a new request
			// replaces the one in flight. The same text is not sent twice.
			if strings.TrimSpace(p.source.Text()) != "" && !p.customTargetEmpty() && p.autoKey() != p.startedKey {
				p.startTranslate()
			}
		})
	})
}
