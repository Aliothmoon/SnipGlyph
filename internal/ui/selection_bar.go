//go:build windows

package ui

import (
	"image"
	"math"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/selbar"
)

const (
	selBarPadX        float32 = 5
	selBarPadY        float32 = 4
	selBarBtnSize     float32 = 30
	selBarBtnGap      float32 = 2
	selBarDividerW    float32 = 9
	selBarHeightDIP   float32 = selBarBtnSize + selBarPadY*2 // 38 DIP
	selBarIconSize    float32 = 15
	selBarMarginPx    int32   = 8
	selBarAwayDistDIP float64 = 160
	selBarAwayDelay           = 500 * time.Millisecond
)

// SelectionBarActionMeta describes the visual look of one selection toolbar action.
func SelectionBarActionMeta(id selbar.ActionID) (icons.ID, string) {
	switch id {
	case selbar.ActionCopy:
		return icons.Copy, i18n.Tr("复制")
	case selbar.ActionCut:
		return icons.Cut, i18n.Tr("剪切")
	case selbar.ActionPaste:
		return icons.Clipboard, i18n.Tr("粘贴")
	case selbar.ActionTranslate:
		return icons.Translate, i18n.Tr("翻译")
	case selbar.ActionOpenURL:
		return icons.Link, i18n.Tr("打开链接")
	case selbar.ActionOpenPath:
		return icons.Folder, i18n.Tr("打开路径")
	case selbar.ActionSendMail:
		return icons.Mail, i18n.Tr("发送邮件")
	case selbar.ActionWebSearch:
		return icons.Search, i18n.Tr("网页搜索")
	case selbar.ActionAISummarize:
		return icons.Sparkles, i18n.Tr("AI 总结")
	case selbar.ActionAIPolish:
		return icons.Edit, i18n.Tr("AI 润色")
	case selbar.ActionAIExplain:
		return icons.BookOpen, i18n.Tr("AI 解释")
	default:
		return icons.Sparkles, string(id)
	}
}

// SelectionBarPreviewButton maps an action ID to its preview rect inside DrawSelectionBarPreview.
type SelectionBarPreviewButton struct {
	ID   selbar.ActionID
	Rect gfx.Rect
}

// SelectionBarPreviewSize returns the scaled size of the selection bar for the given enabled items.
func SelectionBarPreviewSize(items []selbar.ActionItem, sc float32) (w, h float32) {
	if sc <= 0 {
		sc = 1
	}
	n := 0
	for _, it := range items {
		if it.Enabled {
			n++
		}
	}
	if n == 0 {
		return (selBarPadX*2 + selBarBtnSize) * sc, selBarHeightDIP * sc
	}
	w = selBarPadX*2 + float32(n)*selBarBtnSize + float32(n-1)*selBarBtnGap
	return w * sc, selBarHeightDIP * sc
}

// DrawSelectionBarPreview paints a live Fluent 2 preview of the selection bar for the settings editor.
func DrawSelectionBarPreview(
	c *gfx.Canvas,
	th *theme.Theme,
	items []selbar.ActionItem,
	x, y, sc float32,
	hotID, ghostID selbar.ActionID,
) (barRect gfx.Rect, buttons []SelectionBarPreviewButton) {
	if sc <= 0 {
		sc = 1
	}
	bw, bh := SelectionBarPreviewSize(items, sc)
	barRect = gfx.Rect{X: x, Y: y, W: bw, H: bh}
	pal := th.Palette
	c.DrawFluentSurface(barRect, theme.RadiusWindow*sc, pal.Flyout, pal.StrokeStrong, pal.Bevel, th.Dark)

	cx := x + selBarPadX*sc
	cy := y + selBarPadY*sc
	sz := selBarBtnSize * sc
	for _, it := range items {
		if !it.Enabled {
			continue
		}
		r := gfx.Rect{X: cx, Y: cy, W: sz, H: sz}
		DrawSelectionBarChip(c, th, r, it.ID, sc, hotID == it.ID, false, ghostID == it.ID)
		buttons = append(buttons, SelectionBarPreviewButton{ID: it.ID, Rect: r})
		cx += (selBarBtnSize + selBarBtnGap) * sc
	}
	return barRect, buttons
}

// DrawSelectionBarChip draws one selection toolbar icon chip (used in both preview and hidden tray).
func DrawSelectionBarChip(c *gfx.Canvas, th *theme.Theme, r gfx.Rect, id selbar.ActionID, sc float32, hot, card, faded bool) {
	pal := th.Palette
	alpha := float32(1)
	if faded {
		alpha = 0.3
	}
	if card {
		c.DrawFluentSurface(r, theme.RadiusSubCard*sc, pal.Control.MulAlpha(alpha), pal.Stroke.MulAlpha(alpha), pal.Bevel.MulAlpha(alpha), th.Dark)
	}
	if hot {
		c.FillRoundedRect(r, theme.RadiusControl*sc, pal.HoverStrong.MulAlpha(alpha))
	}
	ic, _ := SelectionBarActionMeta(id)
	fg := pal.Ink2
	if hot {
		fg = pal.Ink
	}
	is := selBarIconSize * sc
	ir := gfx.Rect{X: r.X + (r.W-is)*0.5, Y: r.Y + (r.H-is)*0.5, W: is, H: is}
	icons.Draw(c, ic, ir, fg.MulAlpha(alpha))
}

// SelectionBar is a reusable, non-activating Fluent 2 floating action toolbar anchored near
// selected text or an editable input field. All methods must be called on the UI thread.
type SelectionBar struct {
	win     *host.Window
	unsub   func()
	visible bool
	disposed bool

	onInvoke func(sel selbar.Selection, offer selbar.Offer)
	onHide   func()

	sel        selbar.Selection
	offers     []selbar.Offer
	buttons    []*widget.Button
	dividersX  []float32
	place      selbar.Place
	hoverIdx   int
	boundsPx   image.Rectangle
	scale      float64
	enterAnim  motion.FloatTween
	gen        uint64
	awaySince  time.Time
	awayTimer  *time.Timer
	flashText  string
	flashTimer *time.Timer
}

// NewSelectionBar creates a hidden, reusable Fluent 2 selection toolbar controller. UI thread only.
func NewSelectionBar(onInvoke func(sel selbar.Selection, offer selbar.Offer), onHide func()) *SelectionBar {
	return &SelectionBar{
		onInvoke: onInvoke,
		onHide:   onHide,
		hoverIdx: -1,
	}
}

// HWND returns the underlying Win32 window handle (0 before first Show).
func (b *SelectionBar) HWND() uintptr {
	if b == nil || b.win == nil || b.win.Closed() {
		return 0
	}
	return b.win.HWND()
}

// Visible reports whether the selection toolbar is currently shown on screen.
func (b *SelectionBar) Visible() bool {
	return b != nil && b.visible
}

// Show displays or repositions the toolbar for sel and offers. UI thread only.
func (b *SelectionBar) Show(sel selbar.Selection, offers []selbar.Offer, offsetYDip int) bool {
	if b == nil || b.disposed || len(offers) == 0 {
		b.Hide()
		return false
	}
	if !b.ensureWindow() {
		return false
	}

	b.cancelTimers()
	b.gen++
	b.sel = sel
	b.offers = append([]selbar.Offer(nil), offers...)
	b.hoverIdx = -1
	b.flashText = ""
	b.awaySince = time.Time{}

	// Build widget.Button instances matching the project's Fluent 2 icon button style.
	b.buttons = make([]*widget.Button, len(offers))
	b.dividersX = b.dividersX[:0]
	x := selBarPadX
	for i, of := range offers {
		if of.Separator {
			b.dividersX = append(b.dividersX, x+selBarDividerW*0.5)
			x += selBarDividerW
		}
		ic, label := SelectionBarActionMeta(of.ID)
		if of.Title != "" {
			label = i18n.Tr(of.Title)
		}
		idx := i
		btn := &widget.Button{
			Kind:     widget.ButtonIcon,
			Icon:     ic,
			IconSize: selBarIconSize,
			Tooltip:  label,
			Bounds:   gfx.Rect{X: x, Y: selBarPadY, W: selBarBtnSize, H: selBarBtnSize},
			OnClick:  func() { b.invokeIndex(idx) },
		}
		b.buttons[i] = btn
		x += selBarBtnSize
		if i+1 < len(offers) && !offers[i+1].Separator {
			x += selBarBtnGap
		}
	}
	barWDIP := x + selBarPadX
	barHDIP := selBarHeightDIP

	// Compute monitor DPI & multi-monitor safe placement around selection keep-clear band.
	anchorPt := sel.MouseEnd
	if sel.PosLevel == selbar.PosSelFull {
		anchorPt = sel.EndBottom
	}
	work, scale := selbar.MonitorWorkAreaAndScale(anchorPt, sel.HWND)
	if work.Right <= work.Left || work.Bottom <= work.Top {
		wa, dpi := host.WorkAreaForRect(image.Rect(int(anchorPt.X), int(anchorPt.Y), int(anchorPt.X)+1, int(anchorPt.Y)+1))
		work = selbar.Rect{Left: int32(wa.Min.X), Top: int32(wa.Min.Y), Right: int32(wa.Max.X), Bottom: int32(wa.Max.Y)}
		if dpi >= 96 {
			scale = float64(dpi) / 96.0
		}
	}
	if scale < 1.0 {
		scale = 1.0
	}
	b.scale = scale

	anchor, ok := sel.AnchorWith(offsetYDip, scale)
	if !ok {
		anchor = selbar.AnchorAt(sel.MouseEnd, selbar.PlaceBelow)
	}
	wPx := max(32, int32(math.Round(float64(barWDIP)*scale)))
	hPx := max(28, int32(math.Round(float64(barHDIP)*scale)))
	pxX, pxY, finalPlace := selbar.FitBarRect(anchor, wPx, hPx, work, selBarMarginPx)
	b.place = finalPlace
	b.boundsPx = image.Rect(int(pxX), int(pxY), int(pxX+wPx), int(pxY+hPx))

	th := theme.Current()
	b.enterAnim.SetImmediate(0)
	b.enterAnim.To(1, 130*time.Millisecond, motion.FluentDecel, th.ReducedMotion)

	b.win.SetBoundsPx(int(pxX), int(pxY), int(wPx), int(hPx))
	b.visible = true
	selbar.SetBarActive(true)
	b.win.Show(false)
	b.win.SetTopMost(true)
	b.win.Invalidate()
	b.startAwayWatch(b.gen)
	return true
}

// ShowFlash briefly displays a crisp Fluent confirmation pill (e.g. "已复制") before auto-hiding.
func (b *SelectionBar) ShowFlash(message string, dur time.Duration) {
	if b == nil || b.disposed || !b.visible || b.win == nil || b.win.Closed() {
		return
	}
	b.cancelTimers()
	b.flashText = message
	b.buttons = nil
	b.dividersX = nil
	widget.HidePopupTooltip()

	dev := host.Device()
	th := theme.Current()
	wDIP := float32(96)
	if dev != nil {
		tw, _ := dev.MeasureText(message, gfx.TextStyle{Family: th.FontSans, Size: 12.5, VAlign: gfx.VAlignCenter}, 260, 32)
		wDIP = max(84, tw+38)
	}
	scale := max(1.0, b.scale)
	wPx := int(math.Round(float64(wDIP) * scale))
	hPx := b.boundsPx.Dy()
	cx := b.boundsPx.Min.X + b.boundsPx.Dx()/2
	newX := cx - wPx/2
	b.boundsPx = image.Rect(newX, b.boundsPx.Min.Y, newX+wPx, b.boundsPx.Min.Y+hPx)
	b.win.SetBoundsPx(newX, b.boundsPx.Min.Y, wPx, hPx)
	b.win.Invalidate()

	gen := b.gen
	b.flashTimer = time.AfterFunc(dur, func() {
		host.Post(func() {
			if b != nil && b.gen == gen {
				b.Hide()
			}
		})
	})
}

// Hide immediately dismisses the floating selection toolbar. UI thread only.
func (b *SelectionBar) Hide() {
	if b == nil {
		return
	}
	b.cancelTimers()
	b.gen++
	wasVis := b.visible
	b.visible = false
	b.hoverIdx = -1
	b.flashText = ""
	selbar.SetBarActive(false)
	widget.HidePopupTooltip()
	if b.win != nil && !b.win.Closed() && wasVis {
		b.win.Hide()
	}
	if wasVis && b.onHide != nil {
		b.onHide()
	}
}

// Dispose permanently destroys the floating toolbar window and theme subscription.
func (b *SelectionBar) Dispose() {
	if b == nil || b.disposed {
		return
	}
	b.Hide()
	b.disposed = true
	if b.unsub != nil {
		b.unsub()
		b.unsub = nil
	}
	if b.win != nil && !b.win.Closed() {
		b.win.Close()
		b.win = nil
	}
}

func (b *SelectionBar) cancelTimers() {
	if b.awayTimer != nil {
		b.awayTimer.Stop()
		b.awayTimer = nil
	}
	if b.flashTimer != nil {
		b.flashTimer.Stop()
		b.flashTimer = nil
	}
}

func (b *SelectionBar) startAwayWatch(gen uint64) {
	if host.OnPrivateDesktop() {
		// In headless private-desktop GPU tests there is no real user pointer roaming outside.
		return
	}
	b.awayTimer = time.AfterFunc(160*time.Millisecond, func() {
		host.Post(func() {
			b.checkAwayOnUI(gen)
		})
	})
}

func (b *SelectionBar) checkAwayOnUI(gen uint64) {
	if b == nil || b.disposed || !b.visible || b.gen != gen || b.flashText != "" {
		return
	}
	pt := host.CursorPos()
	scale := max(1.0, b.scale)
	dx := float64(max(0, max(b.boundsPx.Min.X-pt.X, pt.X-b.boundsPx.Max.X))) / scale
	dy := float64(max(0, max(b.boundsPx.Min.Y-pt.Y, pt.Y-b.boundsPx.Max.Y))) / scale
	dist := math.Hypot(dx, dy)
	if dist > selBarAwayDistDIP {
		if b.awaySince.IsZero() {
			b.awaySince = time.Now()
		} else if time.Since(b.awaySince) >= selBarAwayDelay {
			b.Hide()
			return
		}
	} else {
		b.awaySince = time.Time{}
	}
	b.awayTimer = time.AfterFunc(160*time.Millisecond, func() {
		host.Post(func() {
			b.checkAwayOnUI(gen)
		})
	})
}

func (b *SelectionBar) ensureWindow() bool {
	if b.win != nil && !b.win.Closed() {
		return true
	}
	th := theme.Current()
	w, err := host.NewWindow(host.WindowConfig{
		Title:              "SnipGlyph Selection Bar",
		WidthDIP:           180,
		HeightDIP:          int(selBarHeightDIP),
		Frameless:          true,
		PopupStyle:         true,
		ToolWindow:         true,
		OwnedHidden:        true,
		TopMost:            true,
		NoActivate:         true,
		NoMouseActivate:    true,
		DisableTransitions: true,
		Backdrop:           th.HostBackdrop,
		Dark:               th.Dark,
		Round:              host.RoundDefault,
		OpaqueBg:           th.Palette.Flyout,
		OnRender:           b.render,
		OnEvent:            b.handleEvent,
	})
	if err != nil {
		return false
	}
	host.SetExcludedFromCapture(w.HWND(), true)
	b.win = w
	if b.unsub == nil {
		b.unsub = theme.Subscribe(func(t *theme.Theme) {
			Post(func() {
				if !b.disposed && b.win != nil && !b.win.Closed() {
					b.win.SetTheme(t.Dark, t.HostBackdrop, t.Palette.Flyout)
				}
			})
		})
	}
	return true
}

func (b *SelectionBar) invokeIndex(idx int) {
	if idx < 0 || idx >= len(b.offers) {
		return
	}
	sel := b.sel
	offer := b.offers[idx]
	widget.HidePopupTooltip()
	if b.onInvoke != nil {
		b.onInvoke(sel, offer)
	}
}

func (b *SelectionBar) handleEvent(ev host.Event) {
	if !b.visible || b.win == nil || b.win.Closed() || b.flashText != "" {
		return
	}
	th := theme.Current()
	switch ev.Kind {
	case host.EventMouseMove:
		b.awaySince = time.Time{}
		found := -1
		dirty := false
		for i, btn := range b.buttons {
			c, d := btn.HandleEvent(b.win, ev, th)
			if d {
				dirty = true
			}
			if c || btn.Bounds.Contains(ev.X, ev.Y) {
				found = i
			}
		}
		if found != b.hoverIdx {
			b.hoverIdx = found
			if found >= 0 && found < len(b.buttons) {
				b.showButtonTooltip(b.buttons[found])
			} else {
				widget.HidePopupTooltip()
			}
		}
		if dirty {
			b.win.Invalidate()
		}
	case host.EventMouseLeave:
		b.hoverIdx = -1
		widget.HidePopupTooltip()
		dirty := false
		for _, btn := range b.buttons {
			_, d := btn.HandleEvent(b.win, ev, th)
			if d {
				dirty = true
			}
		}
		if dirty {
			b.win.Invalidate()
		}
	case host.EventMouseDown, host.EventMouseUp, host.EventMouseDoubleClick:
		if ev.Button == host.ButtonRight {
			b.Hide()
			return
		}
		dirty := false
		for _, btn := range b.buttons {
			c, d := btn.HandleEvent(b.win, ev, th)
			if d {
				dirty = true
			}
			if c {
				break
			}
		}
		if dirty && b.win != nil && !b.win.Closed() {
			b.win.Invalidate()
		}
	}
}

func (b *SelectionBar) showButtonTooltip(btn *widget.Button) {
	if btn == nil || btn.Tooltip == "" {
		widget.HidePopupTooltip()
		return
	}
	sc := max(1.0, b.scale)
	ax0 := b.boundsPx.Min.X + int(math.Round(float64(btn.Bounds.X)*sc))
	ay0 := b.boundsPx.Min.Y + int(math.Round(float64(btn.Bounds.Y)*sc))
	ax1 := b.boundsPx.Min.X + int(math.Round(float64(btn.Bounds.Right())*sc))
	ay1 := b.boundsPx.Min.Y + int(math.Round(float64(btn.Bounds.Bottom())*sc))
	side := widget.TooltipBelow
	if b.place == selbar.PlaceAbove {
		side = widget.TooltipAbove
	}
	widget.ShowPopupTooltipSide(image.Rect(ax0, ay0, ax1, ay1), btn.Tooltip, btn.Shortcut, side)
}

func (b *SelectionBar) render(c *gfx.Canvas, now time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	bounds := c.Bounds()
	keep := false

	alpha, anim := b.enterAnim.Sample(now)
	if anim {
		keep = true
	}
	if alpha <= 0.01 {
		alpha = 1
	}

	// Fluent 2 floating flyout surface matching Popup / Launcher / Shotbar.
	if b.win != nil && b.win.Transparent() {
		// Mica/Acrylic DWM backdrop is active underneath; paint a subtle translucent surface tint + crisp border.
		c.FillRoundedRect(bounds, theme.RadiusWindow, pal.Layer.MulAlpha(0.75*alpha))
		c.StrokeRoundedRect(bounds.Inset(0.5, 0.5), theme.RadiusWindow, pal.StrokeStrong.MulAlpha(alpha), 1)
	} else {
		c.DrawFluentSurface(bounds, theme.RadiusWindow, pal.Flyout.MulAlpha(alpha), pal.StrokeStrong.MulAlpha(alpha), pal.Bevel.MulAlpha(alpha), th.Dark)
	}

	if b.flashText != "" {
		icR := gfx.Rect{X: 12, Y: (bounds.H - 14) * 0.5, W: 14, H: 14}
		icons.Draw(c, icons.Check, icR, pal.Success)
		txtR := gfx.Rect{X: icR.Right() + 6, Y: 0, W: max(1, bounds.W-icR.Right()-14), H: bounds.H}
		c.DrawText(b.flashText, txtR, gfx.TextStyle{
			Family: th.FontSans, Size: 12.5, VAlign: gfx.VAlignCenter, Ellipsis: true,
		}, pal.Ink)
		return keep
	}

	// Group dividers.
	for _, dx := range b.dividersX {
		c.Line(dx, 9, dx, bounds.H-9, pal.Stroke.MulAlpha(alpha), 1, false)
	}

	for _, btn := range b.buttons {
		if btn.Draw(c, th, now) {
			keep = true
		}
	}
	return keep
}
