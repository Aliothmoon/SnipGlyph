//go:build windows

package ui

import (
	"context"
	"image"
	"math"
	"strings"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/selbar"
	"SnipGlyph/internal/winclip"
)

const (
	aiPopupWidthDIP  = 460
	aiPopupHeightDIP = 340
)

// AIQuickPopupOptions configures a Fluent 2 streaming AI quick-action window (summarize/polish/explain).
type AIQuickPopupOptions struct {
	Anchor      image.Rectangle
	SourceText  string
	InitialID   selbar.ActionID
	CanReplace  bool
	OnRunPreset func(ctx context.Context, preset selbar.AIPreset, source string, partial func(string)) (string, error)
	OnReplace   func(result string)
	OnClose     func()
}

// AIQuickPopup displays streaming AI quick action output in a Fluent 2 card window matching Popup.
type AIQuickPopup struct {
	opts       AIQuickPopupOptions
	win        *host.Window
	unsub      func()
	titleBar   *widget.TitleBar
	pinBt      *widget.Button
	modeTabs   []*widget.Button
	modeIDs    []selbar.ActionID
	resultEd   *text.Editor
	copyBt     widget.Button
	replaceBt  widget.Button
	retryBt    widget.Button
	tooltip    widget.Tooltip

	activeID     selbar.ActionID
	streaming    bool
	resultErr    bool
	pinned       bool
	disposed     bool
	shimmerStart time.Time
	seq          int
	cancel       context.CancelFunc
	copyTimer    *time.Timer

	tabsR   gfx.Rect
	cardR   gfx.Rect
	footerR gfx.Rect
}

// NewAIQuickPopup opens a Fluent 2 streaming AI quick-action popup near opts.Anchor. UI thread only.
func NewAIQuickPopup(opts AIQuickPopupOptions) (*AIQuickPopup, error) {
	th := theme.Current()
	presets := selbar.DefaultAIPresets()
	initID := opts.InitialID
	if _, ok := selbar.LookupAIPreset(initID); !ok {
		initID = selbar.ActionAISummarize
	}

	p := &AIQuickPopup{
		opts:     opts,
		activeID: initID,
	}

	p.pinBt = &widget.Button{
		Kind:    widget.ButtonIcon,
		Icon:    icons.Pin,
		Tooltip: i18n.Current().PopupPinTip,
		OnClick: func() { p.setPinned(!p.pinned) },
	}
	p.titleBar = widget.NewTitleBar("SnipGlyph · "+i18n.Tr("AI 快捷操作"), icons.Sparkles)
	p.titleBar.Tip = &p.tooltip
	p.titleBar.Extra = []*widget.Button{p.pinBt}
	p.titleBar.OnClose = p.Close

	for _, pr := range presets {
		presetID := pr.ID
		ic, label := SelectionBarActionMeta(presetID)
		btn := &widget.Button{
			Kind:     widget.ButtonLink,
			Icon:     ic,
			IconSize: 14,
			Text:     label,
			Active:   presetID == initID,
			OnClick:  func() { p.RunPreset(presetID) },
		}
		p.modeTabs = append(p.modeTabs, btn)
		p.modeIDs = append(p.modeIDs, presetID)
	}

	p.resultEd = text.New(text.Config{
		Multiline:  true,
		ReadOnly:   true,
		Borderless: true,
		FontSize:   14,
	})

	p.copyBt = widget.Button{
		Kind:     widget.ButtonPrimary,
		Icon:     icons.Copy,
		Text:     i18n.Tr("复制结果"),
		Disabled: true,
		OnClick:  p.copyResult,
	}
	p.replaceBt = widget.Button{
		Kind:     widget.ButtonStandard,
		Icon:     icons.Clipboard,
		Text:     i18n.Tr("替换原文"),
		Disabled: true,
		OnClick: func() {
			res := strings.TrimSpace(lf(p.resultEd.Text()))
			if res == "" || p.opts.OnReplace == nil {
				return
			}
			cb := p.opts.OnReplace
			p.Close()
			cb(res)
		},
	}
	p.retryBt = widget.Button{
		Kind:    widget.ButtonLink,
		Icon:    icons.Refresh,
		Text:    i18n.Tr("重新生成"),
		OnClick: func() { p.RunPreset(p.activeID) },
	}

	w, err := host.NewWindow(host.WindowConfig{
		Title:        "SnipGlyph · AI",
		WidthDIP:     aiPopupWidthDIP,
		HeightDIP:    aiPopupHeightDIP,
		MinWidthDIP:  360,
		MinHeightDIP: 220,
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
			p.Close()
			return false
		},
	})
	if err != nil {
		return nil, err
	}
	p.win = w
	p.tooltip.OnWake = func() {
		if !p.disposed && p.win != nil && !p.win.Closed() {
			p.win.Invalidate()
		}
	}
	p.unsub = theme.Subscribe(func(t *theme.Theme) {
		Post(func() {
			if !p.disposed && p.win != nil && !p.win.Closed() {
				p.win.SetTheme(t.Dark, t.HostBackdrop, t.Palette.WindowBg)
			}
		})
	})

	p.placeNear(opts.Anchor)
	p.win.FadeShow(true, th.ReducedMotion)
	p.RunPreset(initID)
	return p, nil
}

func (p *AIQuickPopup) placeNear(anchor image.Rectangle) {
	wa, dpi := host.WorkAreaForRect(anchor)
	if dpi <= 0 {
		dpi = p.win.DPI()
	}
	sc := float32(dpi) / 96.0
	wPx := int(float32(aiPopupWidthDIP)*sc + 0.5)
	hPx := int(float32(aiPopupHeightDIP)*sc + 0.5)
	x := anchor.Min.X + (anchor.Dx()-wPx)/2
	y := anchor.Max.Y + int(10*sc)
	if y+hPx > wa.Max.Y-8 {
		y = anchor.Min.Y - hPx - int(10*sc)
	}
	x = max(wa.Min.X+8, min(x, wa.Max.X-wPx-8))
	y = max(wa.Min.Y+8, min(y, wa.Max.Y-hPx-8))
	p.win.SetBoundsPx(x, y, wPx, hPx)
}

func (p *AIQuickPopup) setPinned(v bool) {
	p.pinned = v
	if v {
		p.pinBt.Icon = icons.PinFilled
		p.pinBt.Active = true
	} else {
		p.pinBt.Icon = icons.Pin
		p.pinBt.Active = false
	}
	if p.win != nil && !p.win.Closed() {
		p.win.SetTopMost(true)
		p.win.Invalidate()
	}
}

// RunPreset starts streaming execution of presetID for the popup's source text. UI thread only.
func (p *AIQuickPopup) RunPreset(presetID selbar.ActionID) {
	if p.disposed {
		return
	}
	preset, ok := selbar.LookupAIPreset(presetID)
	if !ok {
		return
	}
	p.activeID = presetID
	for i, btn := range p.modeTabs {
		btn.Active = p.modeIDs[i] == presetID
	}
	if p.cancel != nil {
		p.cancel()
	}
	p.seq++
	seq := p.seq
	p.streaming = true
	p.resultErr = false
	p.shimmerStart = time.Now()
	p.resultEd.SetText("")
	p.copyBt.Disabled = true
	p.replaceBt.Disabled = true
	p.win.Invalidate()

	if p.opts.OnRunPreset == nil {
		p.streaming = false
		p.resultErr = true
		p.resultEd.SetText(i18n.Tr("未配置 AI 引擎"))
		p.win.Invalidate()
		return
	}

	ctx, cancel := context.WithTimeout(Context(), 60*time.Second)
	p.cancel = cancel
	src := p.opts.SourceText

	go func() {
		defer cancel()
		out, err := p.opts.OnRunPreset(ctx, preset, src, func(partial string) {
			Post(func() {
				if p.disposed || p.seq != seq {
					return
				}
				p.resultEd.SetText(partial)
				has := strings.TrimSpace(partial) != ""
				p.copyBt.Disabled = !has
				p.replaceBt.Disabled = !has || !p.opts.CanReplace
				p.win.Invalidate()
			})
		})
		Post(func() {
			if p.disposed || p.seq != seq {
				return
			}
			p.streaming = false
			if err != nil {
				p.resultErr = true
				p.resultEd.SetText(err.Error())
				p.copyBt.Disabled = true
				p.replaceBt.Disabled = true
			} else {
				p.resultErr = false
				p.resultEd.SetText(out)
				has := strings.TrimSpace(out) != ""
				p.copyBt.Disabled = !has
				p.replaceBt.Disabled = !has || !p.opts.CanReplace
			}
			p.win.Invalidate()
		})
	}()
}

func (p *AIQuickPopup) copyResult() {
	txt := strings.TrimSpace(lf(p.resultEd.Text()))
	if txt == "" {
		return
	}
	winclip.SetTextAsync(txt, winclip.WriteOptions{}, nil)
	p.copyBt.Text = i18n.Tr("已复制")
	p.copyBt.Icon = icons.Check
	if p.copyTimer != nil {
		p.copyTimer.Stop()
	}
	p.copyTimer = time.AfterFunc(1200*time.Millisecond, func() {
		Post(func() {
			if !p.disposed {
				p.copyBt.Text = i18n.Tr("复制结果")
				p.copyBt.Icon = icons.Copy
				if p.win != nil && !p.win.Closed() {
					p.win.Invalidate()
				}
			}
		})
	})
	p.win.Invalidate()
}

// Close terminates in-flight requests and closes the popup window. UI thread only.
func (p *AIQuickPopup) Close() {
	if p == nil || p.disposed {
		return
	}
	p.disposed = true
	p.seq++
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
	if p.copyTimer != nil {
		p.copyTimer.Stop()
		p.copyTimer = nil
	}
	if p.unsub != nil {
		p.unsub()
		p.unsub = nil
	}
	if p.win != nil && !p.win.Closed() {
		p.win.Close()
	}
	if p.opts.OnClose != nil {
		p.opts.OnClose()
	}
}

func (p *AIQuickPopup) layout(w, h float32) {
	p.titleBar.Layout(w, false)
	const pad float32 = 14
	const footerH float32 = 34
	const tabH float32 = 28

	p.tabsR = gfx.Rect{X: pad, Y: theme.TitlebarHeight + 4, W: max(1, w-pad*2), H: tabH}
	tx := p.tabsR.X
	for _, btn := range p.modeTabs {
		bw := float32(94)
		btn.Bounds = gfx.Rect{X: tx, Y: p.tabsR.Y, W: bw, H: tabH}
		tx += bw + 6
	}

	cardY := p.tabsR.Bottom() + 8
	cardH := max(96, h-cardY-footerH-pad-10)
	p.cardR = gfx.Rect{X: pad, Y: cardY, W: max(1, w-pad*2), H: cardH}
	p.resultEd.SetBounds(gfx.Rect{
		X: p.cardR.X + 10,
		Y: p.cardR.Y + 10,
		W: max(1, p.cardR.W-20),
		H: max(1, p.cardR.H-20),
	})

	p.footerR = gfx.Rect{X: pad, Y: h - footerH - pad + 2, W: max(1, w-pad*2), H: footerH}
	p.retryBt.Bounds = gfx.Rect{X: p.footerR.X, Y: p.footerR.Y + 2, W: 92, H: 30}
	rx := p.footerR.Right()
	copyW := float32(96)
	p.copyBt.Bounds = gfx.Rect{X: rx - copyW, Y: p.footerR.Y + 2, W: copyW, H: 30}
	rx = p.copyBt.Bounds.X - 8
	if p.opts.CanReplace {
		repW := float32(96)
		p.replaceBt.Bounds = gfx.Rect{X: rx - repW, Y: p.footerR.Y + 2, W: repW, H: 30}
	} else {
		p.replaceBt.Bounds = gfx.Rect{}
	}
}

func (p *AIQuickPopup) handleEvent(ev host.Event) {
	if p.disposed || p.win == nil || p.win.Closed() {
		return
	}
	th := theme.Current()
	now := time.Now()
	switch ev.Kind {
	case host.EventKeyDown:
		if ev.VK == 0x1B {
			p.Close()
			return
		}
	case host.EventDeactivate:
		if !p.pinned {
			p.Close()
			return
		}
	}

	if ev.Kind == host.EventMouseMove {
		p.tooltip.BeginMove()
		defer p.tooltip.EndMove()
	}
	if c, d := p.titleBar.HandleEvent(p.win, ev, th); c || d {
		p.win.Invalidate()
		if c {
			return
		}
	}

	btns := make([]*widget.Button, 0, len(p.modeTabs)+3)
	btns = append(btns, p.modeTabs...)
	btns = append(btns, &p.retryBt, &p.copyBt)
	if p.opts.CanReplace {
		btns = append(btns, &p.replaceBt)
	}
	if consumed, _ := widget.HandleButtons(p.win, ev, th, btns, &p.tooltip, now); consumed {
		p.win.Invalidate()
		return
	}
	if c, d := p.resultEd.HandleEvent(p.win, ev, th); c || d {
		p.win.Invalidate()
	}
}

func (p *AIQuickPopup) render(c *gfx.Canvas, now time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	bounds := c.Bounds()
	p.layout(bounds.W, bounds.H)
	keep := false

	if !p.win.Transparent() {
		c.StrokeRoundedRect(bounds, theme.RadiusWindow, pal.StrokeStrong, 1)
	}
	if p.titleBar.Draw(c, th, now) {
		keep = true
	}
	for _, btn := range p.modeTabs {
		if btn.Draw(c, th, now) {
			keep = true
		}
	}

	stroke := pal.Stroke
	if p.resultErr {
		stroke = pal.Danger.WithAlpha(0.5)
	}
	c.DrawFluentSurface(p.cardR, theme.RadiusCard, pal.LayerStrong, stroke, pal.Bevel, th.Dark)
	if p.streaming && !th.ReducedMotion {
		keep = true
		phase := float32(math.Mod(now.Sub(p.shimmerStart).Seconds()*1.3, 1.0))
		c.PushRoundedClip(p.cardR, theme.RadiusCard)
		barW := p.cardR.W * 0.34
		bx := p.cardR.X - barW + (p.cardR.W+barW)*phase
		c.FillRoundedRect(gfx.Rect{X: bx, Y: p.cardR.Y, W: barW, H: 2.5}, 1.25, pal.Accent)
		c.PopRoundedClip()
	}
	if p.resultEd.Draw(c, th, now) {
		keep = true
	}
	if p.streaming && strings.TrimSpace(p.resultEd.Text()) == "" {
		c.DrawText(i18n.Tr("正在生成…"), p.cardR.Inset(16, 14), gfx.TextStyle{
			Family: th.FontSans, Size: 13,
		}, pal.Ink3)
	}

	if p.retryBt.Draw(c, th, now) {
		keep = true
	}
	if p.opts.CanReplace && p.replaceBt.Draw(c, th, now) {
		keep = true
	}
	if p.copyBt.Draw(c, th, now) {
		keep = true
	}
	if p.tooltip.Draw(c, th, now) {
		keep = true
	}
	return keep
}
