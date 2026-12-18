//go:build windows

package ui

import (
	"image"
	"math"
	"strings"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/translate"
)

const (
	popupWidthDIP  = 480
	popupMinHeight = 210
	popupMaxHeight = 640
)

// PopupOptions configures a floating OCR / translation window.
type PopupOptions struct {
	Title      string
	Anchor     image.Rectangle
	Engines    []string
	Engine     int
	TargetLang translate.Lang
	// OnTranslate runs when the user asks to translate text with engine index.
	OnTranslate func(text string, engine int)
	// OnTranslateTarget runs when the user selects an explicit temporary target language.
	OnTranslateTarget func(text string, engine int, target translate.Lang)
	// OnOpenMain opens the current source/translation inside the unified Workspace.
	OnOpenMain func(source, translation string)
	// OnClose runs when the popup closes.
	OnClose func()
}

// Popup is the Argus-style GPU Mica floating OCR & translation window.
type Popup struct {
	opts         PopupOptions
	win          *host.Window
	unsub        func()
	titleBar     *widget.TitleBar
	pinBt        *widget.Button
	source       *text.Editor
	result       *text.Editor
	copySrc      widget.Button
	pasteSrc     widget.Button
	copyRes      widget.Button
	translBt     widget.Button
	targetLangs  []translate.Lang
	targetDD     *widget.Dropdown
	customLangEd *text.Editor
	engineDD     *widget.Dropdown
	tooltip      widget.Tooltip

	heightAnim    motion.FloatTween
	shimmerStart  time.Time
	pinned        bool
	expanded      bool
	translating   bool
	sourceBusy    bool
	sourceErr     bool
	resultErr     bool
	resultLang    translate.Lang
	directionText string
	hintText      string
	heightArmed   bool
	heightPending float32
	closing       bool
	disposed      bool

	copySrcTimer *time.Timer
	pasteTimer   *time.Timer
	copyResTimer *time.Timer

	// Layout rects (DIP)
	srcCardR gfx.Rect
	trCardR  gfx.Rect
	footerR  gfx.Rect
}

// NewPopup creates and displays a GPU Fluent popup near opts.Anchor. UI thread only.
func NewPopup(opts PopupOptions) (*Popup, error) {
	tr := i18n.Current()
	th := theme.Current()

	p := &Popup{
		opts:          opts,
		heightAnim:    motion.NewFloatTween(popupMinHeight),
		directionText: tr.PopupResult,
		hintText:      tr.PopupHint,
	}

	p.pinBt = &widget.Button{
		Kind:    widget.ButtonIcon,
		Icon:    icons.Pin,
		Tooltip: tr.PopupPinTip,
		OnClick: func() { p.setPinned(!p.pinned) },
	}
	p.titleBar = widget.NewTitleBar(opts.Title, icons.Translate)
	p.titleBar.Tip = &p.tooltip
	if opts.OnOpenMain != nil {
		openMainBt := &widget.Button{
			Kind:    widget.ButtonIcon,
			Icon:    icons.PanelLeft,
			Tooltip: tr.WorkspaceOpenMainTip,
			OnClick: func() {
				src := p.Source()
				res := ""
				if p.expanded && !p.translating && !p.resultErr {
					res = lf(p.result.Text())
				}
				cb := p.opts.OnOpenMain
				p.closeAnimated()
				if cb != nil {
					cb(src, res)
				}
			},
		}
		p.titleBar.Extra = []*widget.Button{openMainBt, p.pinBt}
	} else {
		p.titleBar.Extra = []*widget.Button{p.pinBt}
	}
	p.titleBar.OnClose = p.closeAnimated

	p.source = text.New(text.Config{
		Multiline:   true,
		Borderless:  true,
		FontSize:    14,
		OnMenuClose: p.menuClosed,
		OnChange: func(s string) {
			p.source.SetRTL(translate.IsRTLText(s))
			has := s != ""
			p.copySrc.Disabled = !has
			p.copySrc.Text = i18n.Current().PopupCopy
			p.copySrc.Icon = icons.None
			p.translBt.Disabled = !has || len(p.opts.Engines) == 0
			p.refit(true)
		},
	})
	p.result = text.New(text.Config{
		Multiline:   true,
		ReadOnly:    true,
		Borderless:  true,
		FontSize:    14,
		OnMenuClose: p.menuClosed,
	})

	p.copySrc = widget.Button{
		Kind:     widget.ButtonLink,
		Text:     tr.PopupCopy,
		Disabled: true,
		OnClick:  func() { p.copyFrom(&p.copySrc, &p.copySrcTimer, p.Source()) },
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
		OnClick:  func() { p.copyFrom(&p.copyRes, &p.copyResTimer, lf(p.result.Text())) },
	}
	p.translBt = widget.Button{
		Kind:     widget.ButtonPrimary,
		Text:     tr.PopupTranslate,
		Disabled: true,
		OnClick:  p.requestTranslation,
	}

	p.targetLangs = buildTargetLangs(opts.TargetLang)
	p.customLangEd = text.New(text.Config{
		FontSize:    12,
		Placeholder: "fa",
		OnMenuClose: p.menuClosed,
		OnSubmit: func(string) {
			if p.expanded && p.Source() != "" {
				p.requestTranslation()
			}
		},
	})
	p.targetDD = widget.NewDropdown(p.targetLangLabels(), 0)
	p.targetDD.OnChange = func(idx int) {
		if p.win != nil {
			p.layout(p.win.WidthDIP(), p.win.HeightDIP())
		}
		reduced := theme.Current().ReducedMotion
		if idx == len(p.targetLangs) {
			if p.win != nil {
				p.source.Focus(p.win, false, reduced)
				p.result.Focus(p.win, false, reduced)
				p.customLangEd.Focus(p.win, true, reduced)
			}
			if strings.TrimSpace(p.customLangEd.Text()) != "" && p.expanded && p.Source() != "" {
				p.requestTranslation()
			}
			if p.win != nil {
				p.win.Invalidate()
			}
			return
		}
		if p.customLangEd.Focused() && p.win != nil {
			p.customLangEd.Focus(p.win, false, reduced)
		}
		if p.expanded && p.Source() != "" {
			p.requestTranslation()
		}
		if p.win != nil {
			p.win.Invalidate()
		}
	}

	p.engineDD = widget.NewDropdown(opts.Engines, max(0, opts.Engine))
	p.engineDD.OnChange = func(int) {
		if p.expanded && p.Source() != "" {
			p.requestTranslation()
		}
	}

	w, err := host.NewWindow(host.WindowConfig{
		Title:        opts.Title,
		WidthDIP:     popupWidthDIP,
		HeightDIP:    popupMinHeight,
		MinWidthDIP:  360,
		MinHeightDIP: 180,
		Resizable:    true,
		Frameless:    true,
		OwnedHidden:  true,
		TopMost:      true,
		Backdrop:     th.HostBackdrop,
		Dark:         th.Dark,
		Round:        host.RoundDefault,
		OpaqueBg:     th.Palette.WindowBg,
		OnHitTest:    func(x, y float32) host.HitResult { return p.titleBar.HitTest(x, y) },
		OnRender:     p.render,
		OnEvent:      p.handleEvent,
		OnCloseRequest: func() bool {
			p.closeAnimated()
			return false
		},
	})
	if err != nil {
		return nil, err
	}
	p.win = w
	p.tooltip.OnWake = func() {
		if !p.gone() {
			p.win.Invalidate()
		}
	}
	p.unsub = theme.Subscribe(func(t *theme.Theme) {
		Post(func() {
			if !p.disposed && p.win != nil {
				p.win.SetTheme(t.Dark, t.HostBackdrop, t.Palette.WindowBg)
			}
		})
	})

	// Place popup near anchor (centered on anchor's monitor)
	work, dpi := host.WorkAreaForPoint(host.CursorPos())
	if !opts.Anchor.Empty() {
		work, dpi = host.WorkAreaForRect(opts.Anchor)
	}
	wPx := popupWidthDIP * dpi / 96
	hPx := popupMinHeight * dpi / 96
	b := centerIn(work, wPx, hPx)
	p.win.SetBoundsPx(b.X, b.Y, b.Width, b.Height)

	p.win.FadeShow(true, th.ReducedMotion)
	return p, nil
}

func (p *Popup) gone() bool { return p.disposed || p.closing || p.win == nil }

// menuClosed closes an unpinned popup when a text box's edit menu was dismissed by a click on
// another window: the popup had lent its activation to the menu, so that click brings it no
// deactivation of its own. A pick from the menu hands the activation back and keeps it open.
func (p *Popup) menuClosed() {
	if p.gone() || p.pinned || p.engineDD.IsOpen() || p.targetDD.IsOpen() || widget.IsMenuOpen() {
		return
	}
	if widget.MenuBlurDismissedWithin(time.Second) && host.ForegroundWindow() != p.win.HWND() {
		p.closeAnimated()
	}
}

func (p *Popup) setPinned(on bool) {
	p.pinned = on
	p.pinBt.Active = on
	if on {
		p.pinBt.Icon = icons.PinFilled
	} else {
		p.pinBt.Icon = icons.Pin
	}
	if p.win != nil {
		p.win.SetTopMost(true)
		p.win.Invalidate()
	}
}

func (p *Popup) closeAnimated() {
	if p.disposed || p.closing {
		return
	}
	p.closing = true
	p.source.Focus(p.win, false, true)
	p.result.Focus(p.win, false, true)
	p.customLangEd.Focus(p.win, false, true)
	// Dissolve the whole Mica popup smoothly via layered alpha before destroying HWND.
	p.win.FadeClose(theme.Current().ReducedMotion, p.finishClose)
}

func (p *Popup) finishClose() {
	if p.disposed {
		return
	}
	p.disposed = true
	if p.copySrcTimer != nil {
		p.copySrcTimer.Stop()
	}
	if p.pasteTimer != nil {
		p.pasteTimer.Stop()
	}
	if p.copyResTimer != nil {
		p.copyResTimer.Stop()
	}
	if p.unsub != nil {
		p.unsub()
	}
	p.source.Close()
	p.result.Close()
	p.customLangEd.Close()
	if p.win != nil {
		p.win.Close()
		p.win = nil
	}
	if p.opts.OnClose != nil {
		p.opts.OnClose()
	}
}

func (p *Popup) isCustomTarget() bool {
	return p.targetDD != nil && p.targetDD.Selected == len(p.targetLangs)
}

func (p *Popup) targetLangLabels() []string {
	tr := i18n.Current()
	out := make([]string, len(p.targetLangs)+1)
	for i, l := range p.targetLangs {
		if l == translate.Auto {
			if tr.Lang == i18n.En {
				out[i] = "Auto"
			} else {
				out[i] = i18n.Tr("自动")
			}
		} else {
			out[i] = l.Name()
		}
	}
	out[len(p.targetLangs)] = i18n.Tr("自定义…")
	return out
}

func (p *Popup) selectedTarget() translate.Lang {
	if p.isCustomTarget() {
		if code := strings.TrimSpace(p.customLangEd.Text()); code != "" {
			return translate.Lang(code)
		}
		return translate.Auto
	}
	if p.targetDD != nil && p.targetDD.Selected >= 0 && p.targetDD.Selected < len(p.targetLangs) {
		return p.targetLangs[p.targetDD.Selected]
	}
	return translate.Auto
}

func (p *Popup) requestTranslation() {
	if p.gone() || len(p.opts.Engines) == 0 || (p.opts.OnTranslate == nil && p.opts.OnTranslateTarget == nil) || p.source.ReadOnly() {
		return
	}
	s := p.Source()
	if s == "" {
		return
	}
	if p.isCustomTarget() && strings.TrimSpace(p.customLangEd.Text()) == "" {
		// "Custom…" with no code yet: ask for the code instead of translating automatically.
		if p.win != nil {
			p.customLangEd.Focus(p.win, true, theme.Current().ReducedMotion)
			p.win.Invalidate()
		}
		return
	}
	target := p.selectedTarget()
	if p.opts.OnTranslateTarget != nil {
		p.opts.OnTranslateTarget(s, p.engineDD.Selected, target)
		return
	}
	p.opts.OnTranslate(s, p.engineDD.Selected)
}

func (p *Popup) copyFrom(btn *widget.Button, timer **time.Timer, val string) {
	copyTextAsync(val, func(err error) {
		if p.gone() {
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
					if !p.gone() {
						btn.Text = i18n.Current().PopupCopy
						btn.Icon = icons.None
						p.win.Invalidate()
					}
				})
			})
		}
		p.win.Invalidate()
	})
}

// pasteSource replaces the source with the clipboard's text and translates it.
func (p *Popup) pasteSource() {
	pasteTextAsync(func(s string) {
		if p.gone() {
			return
		}
		if strings.TrimSpace(s) == "" {
			flashButton(&p.pasteSrc, &p.pasteTimer, i18n.Tr("无文字"), func() string { return i18n.Tr("粘贴") },
				func() bool { return !p.gone() }, p.win.Invalidate)
			p.win.Invalidate()
			return
		}
		p.SetSource(s)
		p.requestTranslation()
	})
}

// Source returns the user-editable source text.
func (p *Popup) Source() string {
	if p.disposed {
		return ""
	}
	return lf(p.source.Text())
}

// SetSourceBusy shows a placeholder while OCR or selection grab runs.
func (p *Popup) SetSourceBusy(msg string) {
	if p.gone() {
		return
	}
	p.sourceBusy = true
	p.sourceErr = false
	p.source.SetReadOnly(true)
	p.source.SetRTL(false)
	p.pasteSrc.Disabled = true // the source is on its way
	p.source.SetText(msg)
	p.copySrc.Disabled = true
	p.translBt.Disabled = true
	p.refit(false)
}

// SetSource displays editable OCR / input text.
func (p *Popup) SetSource(s string) {
	if p.gone() {
		return
	}
	p.sourceBusy = false
	p.sourceErr = false
	p.source.SetReadOnly(false)
	p.pasteSrc.Disabled = false
	p.source.SetRTL(translate.IsRTLText(s))
	p.source.SetText(s)
	p.copySrc.Text = i18n.Current().PopupCopy
	p.copySrc.Icon = icons.None
	p.copySrc.Disabled = s == ""
	p.translBt.Disabled = s == "" || len(p.opts.Engines) == 0
	p.source.Focus(p.win, true, theme.Current().ReducedMotion)
	p.refit(true)
}

// SelectSource selects all source text so typing replaces it immediately.
func (p *Popup) SelectSource() {
	if p.gone() {
		return
	}
	p.source.SelectAll()
	p.win.Invalidate()
}

// SetSourceError shows a failure in the source card.
func (p *Popup) SetSourceError(msg string) {
	if p.gone() {
		return
	}
	p.sourceBusy = false
	p.sourceErr = true
	p.pasteSrc.Disabled = false // pasting text in is a way past the failure
	p.source.SetReadOnly(true)
	p.source.SetRTL(false)
	p.source.SetText(msg)
	p.copySrc.Disabled = true
	p.translBt.Disabled = true
	p.refit(true)
}

// SetHint updates the footer shortcut hint.
func (p *Popup) SetHint(s string) {
	if p.gone() {
		return
	}
	p.hintText = s
	p.win.Invalidate()
}

// SetResultLang records the target language of the current or upcoming
// translation so RTL layout follows the target language even when the output
// begins with an untranslated Latin word or nickname.
func (p *Popup) SetResultLang(lang translate.Lang) {
	if p.gone() {
		return
	}
	p.resultLang = lang
	if p.expanded && !p.translating && !p.resultErr && p.result.Text() != "" {
		p.result.SetRTL(translate.UseRTL(lang, p.result.Text()))
		p.win.Invalidate()
	}
}

// ShowTranslating expands the translation card with a smooth shimmer indicator.
func (p *Popup) ShowTranslating(direction string) {
	if p.gone() {
		return
	}
	p.expanded = true
	p.translating = true
	p.resultErr = false
	p.shimmerStart = time.Now()
	if direction != "" {
		p.directionText = direction
	}
	p.result.SetRTL(false)
	p.result.SetText(i18n.Current().PopupTranslating)
	p.copyRes.Disabled = true
	p.refit(true)
}

// SetTranslation populates the translated text and stops the loading shimmer.
func (p *Popup) SetTranslation(direction, s string) {
	if p.gone() {
		return
	}
	p.expanded = true
	p.translating = false
	p.resultErr = false
	if direction != "" {
		p.directionText = direction
	}
	p.result.SetRTL(translate.UseRTL(p.resultLang, s))
	p.result.SetText(s)
	p.copyRes.Text = i18n.Current().PopupCopy
	p.copyRes.Icon = icons.None
	p.copyRes.Disabled = s == ""
	p.refit(true)
}

// SetTranslationError shows an error in the translation card.
func (p *Popup) SetTranslationError(msg string) {
	if p.gone() {
		return
	}
	p.expanded = true
	p.translating = false
	p.resultErr = true
	p.result.SetRTL(false)
	p.result.SetText(msg)
	p.copyRes.Disabled = true
	p.refit(true)
}

// refit calculates ideal popup height and glides smoothly to it (keep-top anchoring).
func (p *Popup) refit(animate bool) {
	if p.gone() || host.Device() == nil {
		return
	}
	th := theme.Current()
	w := max(360, p.win.WidthDIP())
	innerW := w - 52

	srcH := clampF(p.source.MeasureHeight(host.Device(), th, innerW), 56, 220) + 44
	totalH := theme.TitlebarHeight + 8 + srcH + 46
	if p.expanded {
		resH := clampF(p.result.MeasureHeight(host.Device(), th, innerW), 56, 240) + 46
		totalH += 10 + resH
	}
	targetH := clampF(totalH, popupMinHeight, popupMaxHeight)

	if !animate || th.ReducedMotion {
		p.heightAnim.SetImmediate(targetH)
		p.applyWindowHeight(targetH)
		p.win.Invalidate()
		return
	}
	p.heightAnim.SetImmediate(p.win.HeightDIP())
	p.heightAnim.To(targetH, motion.DurFastIndicator, motion.FluentDecel, false)
	p.win.Invalidate()
}

func (p *Popup) applyWindowHeight(hDIP float32) {
	if p.win == nil {
		return
	}
	dpi := p.win.DPI()
	curPx := p.win.BoundsPx()
	newHPx := int(hDIP*float32(dpi)/96.0 + 0.5)
	if absInt(newHPx-curPx.Dy()) <= 1 {
		return
	}
	work, _ := host.WorkAreaForWindow(p.win.HWND())
	b := growDown(Rect{X: curPx.Min.X, Y: curPx.Min.Y, Width: curPx.Dx(), Height: curPx.Dy()}, curPx.Dx(), newHPx, work)
	p.win.SetBoundsPx(b.X, b.Y, b.Width, b.Height)
}

func (p *Popup) layout(w, h float32) {
	p.titleBar.Layout(w, false)
	const pad float32 = 14
	y := theme.TitlebarHeight + 4
	const footH float32 = 42
	availH := max(90, h-y-footH-6)

	if !p.expanded {
		p.srcCardR = gfx.Rect{X: pad, Y: y, W: w - 2*pad, H: availH}
		p.trCardR = gfx.Rect{}
	} else {
		half := (availH - 10) * 0.5
		p.srcCardR = gfx.Rect{X: pad, Y: y, W: w - 2*pad, H: half}
		p.trCardR = gfx.Rect{X: pad, Y: p.srcCardR.Bottom() + 10, W: w - 2*pad, H: availH - 10 - half}
	}

	// The copy button's label sits centered in a slot wide enough for its "copied" state; the
	// button is only as wide as the label, so paste beside it takes its own clicks.
	const copySlotW float32 = 78
	wCopy := min(copySlotW, uiLinkBtnWidth(&p.copySrc))
	p.copySrc.Bounds = gfx.Rect{X: p.srcCardR.Right() - 86 + (copySlotW-wCopy)/2, Y: p.srcCardR.Y + 8, W: wCopy, H: 24}
	wPaste := uiLinkBtnWidth(&p.pasteSrc)
	p.pasteSrc.Bounds = gfx.Rect{X: p.copySrc.Bounds.X - 2 - wPaste, Y: p.srcCardR.Y + 8, W: wPaste, H: 24}
	p.source.SetBounds(gfx.Rect{
		X: p.srcCardR.X + 12,
		Y: p.srcCardR.Y + 34,
		W: max(40, p.srcCardR.W-24),
		H: max(24, p.srcCardR.H-42),
	})

	if p.expanded {
		p.copyRes.Bounds = gfx.Rect{X: p.trCardR.Right() - 86, Y: p.trCardR.Y + 8, W: 78, H: 24}
		if len(p.opts.Engines) > 0 {
			const gap float32 = 6
			avail := max(0, p.copyRes.Bounds.X-(p.trCardR.X+12)-8)
			if p.isCustomTarget() {
				engineW := float32(108)
				targetW := float32(86)
				customW := float32(60)
				const minDirW float32 = 44
				if need := engineW + gap + targetW + gap + customW + minDirW; avail < need {
					over := need - avail
					shrink := min(over, engineW-76)
					engineW -= shrink
					over -= shrink
					shrink = min(over, targetW-72)
					targetW -= shrink
					over -= shrink
					shrink = min(over, customW-48)
					customW -= shrink
				}
				p.engineDD.Bounds = gfx.Rect{X: p.copyRes.Bounds.X - engineW - 8, Y: p.trCardR.Y + 6, W: engineW, H: 26}
				p.targetDD.Bounds = gfx.Rect{X: p.engineDD.Bounds.X - targetW - gap, Y: p.trCardR.Y + 6, W: targetW, H: 26}
				p.customLangEd.SetBounds(gfx.Rect{X: p.targetDD.Bounds.X - customW - gap, Y: p.trCardR.Y + 6, W: customW, H: 26})
			} else {
				p.engineDD.Bounds = gfx.Rect{X: p.copyRes.Bounds.X - 116, Y: p.trCardR.Y + 6, W: 108, H: 26}
				p.targetDD.Bounds = gfx.Rect{X: p.engineDD.Bounds.X - 92, Y: p.trCardR.Y + 6, W: 86, H: 26}
				p.customLangEd.SetBounds(gfx.Rect{})
			}
		} else {
			p.engineDD.Bounds = gfx.Rect{}
			p.targetDD.Bounds = gfx.Rect{}
			p.customLangEd.SetBounds(gfx.Rect{})
		}
		p.result.SetBounds(gfx.Rect{
			X: p.trCardR.X + 12,
			Y: p.trCardR.Y + 36,
			W: max(40, p.trCardR.W-24),
			H: max(24, p.trCardR.H-44),
		})
	} else {
		p.targetDD.Bounds = gfx.Rect{}
		p.customLangEd.SetBounds(gfx.Rect{})
		p.engineDD.Bounds = gfx.Rect{}
		p.copyRes.Bounds = gfx.Rect{}
	}

	p.footerR = gfx.Rect{X: pad, Y: h - footH, W: w - 2*pad, H: footH}
	p.translBt.Bounds = gfx.Rect{X: p.footerR.Right() - 92, Y: p.footerR.Y + 5, W: 92, H: 30}
}

func (p *Popup) handleEvent(ev host.Event) {
	if p.gone() {
		return
	}
	th := theme.Current()
	p.layout(p.win.WidthDIP(), p.win.HeightDIP())

	if ev.Kind == host.EventDeactivate {
		// A menu it opened (a text box's right-click menu) takes the activation: no reason to close.
		if !p.pinned && !p.engineDD.IsOpen() && !p.targetDD.IsOpen() && !widget.IsMenuOpen() {
			p.closeAnimated()
		}
		return
	}
	if ev.Kind == host.EventKeyDown || ev.Kind == host.EventMouseDown || ev.Kind == host.EventMouseWheel || ev.Kind == host.EventMouseLeave {
		p.tooltip.Dismiss()
	}
	if ev.Kind == host.EventMouseMove {
		p.win.SetCursor(host.CursorArrow)
	}

	// Dropdown overlays get first crack when open
	if p.expanded {
		for _, dd := range []*widget.Dropdown{p.targetDD, p.engineDD} {
			if dd.IsOpen() {
				if c, d := dd.HandleOverlayEvent(p.win, ev, th, p.win.HeightDIP()); c || d {
					p.win.Invalidate()
					if c {
						return
					}
				}
			}
		}
	}

	if c, d := p.titleBar.HandleEvent(p.win, ev, th); c {
		if d && !p.disposed {
			p.win.Invalidate()
		}
		return
	} else if d {
		p.win.Invalidate()
	}

	if ev.Kind == host.EventKeyDown {
		switch {
		case ev.VK == 0x1B: // Escape
			p.closeAnimated()
			return
		case ev.VK == 0x0D && ev.Mods.Ctrl: // Ctrl+Enter triggers translation
			p.requestTranslation()
			return
		}
	}

	if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft {
		if !p.source.Bounds().Contains(ev.X, ev.Y) {
			p.source.Focus(p.win, false, th.ReducedMotion)
		}
		if !p.result.Bounds().Contains(ev.X, ev.Y) {
			p.result.Focus(p.win, false, th.ReducedMotion)
		}
		if !p.customLangEd.Bounds().Contains(ev.X, ev.Y) {
			p.customLangEd.Focus(p.win, false, th.ReducedMotion)
		}
	}

	dirty := false
	for _, bt := range []*widget.Button{&p.copySrc, &p.pasteSrc, &p.copyRes, &p.translBt} {
		if c, d := bt.HandleEvent(p.win, ev, th); c {
			p.win.Invalidate()
			return
		} else if d {
			dirty = true
		}
	}
	if p.expanded && len(p.opts.Engines) > 0 {
		if p.isCustomTarget() {
			if c, d := p.customLangEd.HandleEvent(p.win, ev, th); c {
				p.win.Invalidate()
				return
			} else if d {
				dirty = true
			}
		}
		if c, d := p.targetDD.HandleEvent(p.win, ev, th); c {
			p.engineDD.Close(th)
			p.win.Invalidate()
			return
		} else if d {
			dirty = true
		}
		if c, d := p.engineDD.HandleEvent(p.win, ev, th); c {
			p.targetDD.Close(th)
			p.win.Invalidate()
			return
		} else if d {
			dirty = true
		}
	}
	if c, d := p.source.HandleEvent(p.win, ev, th); c {
		p.win.Invalidate()
		return
	} else if d {
		dirty = true
	}
	if p.expanded {
		if c, d := p.result.HandleEvent(p.win, ev, th); c {
			p.win.Invalidate()
			return
		} else if d {
			dirty = true
		}
	}

	if dirty {
		p.win.Invalidate()
	}
}

func (p *Popup) render(c *gfx.Canvas, now time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	tr := i18n.Current()
	keep := false

	// Smooth animated window height glide (deferred outside Direct2D BeginDraw via host.Post)
	if hVal, ha := p.heightAnim.Sample(now); ha {
		keep = true
		p.heightPending = hVal
		if !p.heightArmed {
			p.heightArmed = true
			host.Post(func() {
				p.heightArmed = false
				if !p.disposed && !p.closing && p.win != nil && !p.win.Closed() {
					p.applyWindowHeight(p.heightPending)
				}
			})
		}
	}

	bounds := c.Bounds()
	p.layout(bounds.W, bounds.H)

	if !p.win.Transparent() {
		c.StrokeRoundedRect(bounds, theme.RadiusWindow, pal.StrokeStrong, 1)
	}

	if p.titleBar.Draw(c, th, now) {
		keep = true
	}

	// Source card
	srcStroke := pal.Stroke
	if p.sourceErr {
		srcStroke = pal.Danger.WithAlpha(0.5)
	}
	c.DrawFluentSurface(p.srcCardR, theme.RadiusCard, pal.LayerStrong, srcStroke, pal.Bevel, th.Dark)
	srcTitleCol := pal.Ink2
	if p.sourceErr {
		srcTitleCol = pal.Danger
	}
	c.DrawText(tr.PopupSource, gfx.Rect{X: p.srcCardR.X + 12, Y: p.srcCardR.Y + 8, W: 140, H: 22}, gfx.TextStyle{
		Family: th.FontSans, Size: 12, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter,
	}, srcTitleCol)
	if p.copySrc.Draw(c, th, now) {
		keep = true
	}
	if p.pasteSrc.Draw(c, th, now) {
		keep = true
	}
	if p.source.Draw(c, th, now) {
		keep = true
	}

	// Translation card (when expanded)
	if p.expanded && !p.trCardR.Empty() {
		trStroke := pal.Stroke
		if p.resultErr {
			trStroke = pal.Danger.WithAlpha(0.5)
		}
		c.DrawFluentSurface(p.trCardR, theme.RadiusCard, pal.LayerStrong, trStroke, pal.Bevel, th.Dark)

		// Indeterminate Accent shimmer line along top of card while translating
		if p.translating && !th.ReducedMotion {
			keep = true
			phase := float32(math.Mod(now.Sub(p.shimmerStart).Seconds()*1.3, 1.0))
			c.PushRoundedClip(p.trCardR, theme.RadiusCard)
			barW := p.trCardR.W * 0.34
			bx := p.trCardR.X - barW + (p.trCardR.W+barW)*phase
			c.FillRoundedRect(gfx.Rect{X: bx, Y: p.trCardR.Y, W: barW, H: 2.5}, 1.25, pal.Accent)
			c.PopRoundedClip()
		}

		dirCol := pal.Ink2
		if p.resultErr {
			dirCol = pal.Danger
		}
		dirRight := p.copyRes.Bounds.X - 8
		if len(p.opts.Engines) > 0 {
			dirRight = p.targetDD.Bounds.X - 8
			if p.isCustomTarget() && !p.customLangEd.Bounds().Empty() {
				dirRight = p.customLangEd.Bounds().X - 8
			}
		}
		if dirW := dirRight - (p.trCardR.X + 12); dirW >= 16 {
			c.DrawText(p.directionText, gfx.Rect{X: p.trCardR.X + 12, Y: p.trCardR.Y + 8, W: dirW, H: 22}, gfx.TextStyle{
				Family: th.FontSans, Size: 12, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter, Ellipsis: true,
			}, dirCol)
		}
		if len(p.opts.Engines) > 0 {
			if p.isCustomTarget() && p.customLangEd.Draw(c, th, now) {
				keep = true
			}
			if p.targetDD.Draw(c, th, now) {
				keep = true
			}
			if p.engineDD.Draw(c, th, now) {
				keep = true
			}
		}
		if p.copyRes.Draw(c, th, now) {
			keep = true
		}
		if p.result.Draw(c, th, now) {
			keep = true
		}
	}

	// Footer hint + Primary Translate button
	c.DrawText(p.hintText, gfx.Rect{X: p.footerR.X + 2, Y: p.footerR.Y, W: max(1, p.translBt.Bounds.X-p.footerR.X-10), H: p.footerR.H}, gfx.TextStyle{
		Family: th.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter, Ellipsis: true,
	}, pal.Ink3)
	if p.translBt.Draw(c, th, now) {
		keep = true
	}

	// Dropdown overlays draw above everything
	if p.expanded {
		if p.targetDD.DrawOverlay(c, th, now) {
			keep = true
		}
		if p.engineDD.DrawOverlay(c, th, now) {
			keep = true
		}
	}
	if p.tooltip.Draw(c, th, now) {
		keep = true
	}
	return keep
}

func clampF(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
