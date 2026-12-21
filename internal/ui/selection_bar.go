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
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/selbar"
)

const (
	selBarPadX        float32 = 6
	selBarPadY        float32 = 5
	selBarBtnH        float32 = 32
	selBarIconBtnW    float32 = 32
	selBarBtnGap      float32 = 2
	selBarDividerW    float32 = 11
	selBarHeightDIP   float32 = selBarBtnH + selBarPadY*2 // 42 DIP
	selBarIconSize    float32 = 15.5
	selBarPillRadius  float32 = 6
	selBarMarginPx    int32   = 8
	selBarAwayDistDIP float64 = 160
	selBarAwayDelay           = 500 * time.Millisecond
	selBarFadeInDur           = 135 * time.Millisecond
	selBarGlideDIP    float32 = 6
)

// SelectionBarActionMeta describes the icon and full tooltip label of one selection toolbar action.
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

// selectionBarShortLabel returns a concise inline label for semantic/AI actions so the bar
// is immediately scannable at a glance. When compactOnly is false (e.g. Hold paste pill with
// <= 3 buttons), even basic edit actions display their short label.
func selectionBarShortLabel(id selbar.ActionID, compactOnly bool) string {
	switch id {
	case selbar.ActionCopy:
		if compactOnly {
			return ""
		}
		return i18n.Tr("复制")
	case selbar.ActionCut:
		if compactOnly {
			return ""
		}
		return i18n.Tr("剪切")
	case selbar.ActionPaste:
		if compactOnly {
			return ""
		}
		return i18n.Tr("粘贴")
	case selbar.ActionTranslate:
		return i18n.Tr("翻译")
	case selbar.ActionWebSearch:
		return i18n.Tr("搜索")
	case selbar.ActionOpenURL:
		return i18n.Tr("链接")
	case selbar.ActionOpenPath:
		return i18n.Tr("路径")
	case selbar.ActionSendMail:
		return i18n.Tr("邮件")
	case selbar.ActionAISummarize:
		return i18n.Tr("总结")
	case selbar.ActionAIPolish:
		return i18n.Tr("润色")
	case selbar.ActionAIExplain:
		return i18n.Tr("解释")
	default:
		return ""
	}
}

// selectionBarIconColor gives each action group a restrained, theme-aware Fluent 2 accent hue
// so users can visually distinguish Edit / Translate / Search / Open / AI groups effortlessly.
func selectionBarIconColor(id selbar.ActionID, th *theme.Theme, hot bool) gfx.Color {
	pal := th.Palette
	switch id {
	case selbar.ActionTranslate:
		return pal.Accent
	case selbar.ActionWebSearch:
		return th.Hue(0) // Teal
	case selbar.ActionOpenURL, selbar.ActionOpenPath, selbar.ActionSendMail:
		return th.Hue(3) // Warm amber
	case selbar.ActionAISummarize, selbar.ActionAIPolish, selbar.ActionAIExplain:
		return th.Hue(1) // Indigo / AI violet
	default:
		if hot {
			return pal.Ink
		}
		return pal.Ink.MulAlpha(0.88)
	}
}

func selBarButtonWidth(dev *gfx.Device, th *theme.Theme, label string) float32 {
	if label == "" {
		return selBarIconBtnW
	}
	var tw float32
	if dev != nil {
		st := gfx.TextStyle{Family: th.FontSans, Size: 12.5, Weight: theme.LabelWeight, VAlign: gfx.VAlignCenter}
		tw, _ = dev.MeasureText(label, st, 140, selBarBtnH)
	} else {
		for _, r := range label {
			if r > 127 {
				tw += 13
			} else {
				tw += 7.5
			}
		}
	}
	// Left pad 9 + icon 15 + gap 5 + text + right pad 10.
	return float32(math.Ceil(float64(9 + 15 + 5 + tw + 10)))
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
		return (selBarPadX*2 + selBarIconBtnW) * sc, selBarHeightDIP * sc
	}
	w = selBarPadX*2 + float32(n)*selBarIconBtnW + float32(n-1)*selBarBtnGap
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
	c.DrawShadow(barRect, theme.RadiusWindow*sc, 0.32)
	c.DrawFluentSurface(barRect, theme.RadiusWindow*sc, pal.Flyout, pal.StrokeStrong, pal.Bevel, th.Dark)

	cx := x + selBarPadX*sc
	cy := y + selBarPadY*sc
	sz := selBarIconBtnW * sc
	for _, it := range items {
		if !it.Enabled {
			continue
		}
		r := gfx.Rect{X: cx, Y: cy, W: sz, H: sz}
		DrawSelectionBarChip(c, th, r, it.ID, sc, hotID == it.ID, false, ghostID == it.ID)
		buttons = append(buttons, SelectionBarPreviewButton{ID: it.ID, Rect: r})
		cx += (selBarIconBtnW + selBarBtnGap) * sc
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
		c.FillRoundedRect(r, selBarPillRadius*sc, pal.HoverStrong.MulAlpha(alpha))
		c.StrokeRoundedRect(r, selBarPillRadius*sc, pal.Stroke.MulAlpha(alpha), 1)
	}
	ic, _ := SelectionBarActionMeta(id)
	fg := selectionBarIconColor(id, th, hot)
	is := selBarIconSize * sc
	ir := gfx.Rect{X: r.X + (r.W-is)*0.5, Y: r.Y + (r.H-is)*0.5, W: is, H: is}
	icons.Draw(c, ic, ir, fg.MulAlpha(alpha))
}

type selBarButton struct {
	id      selbar.ActionID
	icon    icons.ID
	label   string // short inline label (empty for icon-only edit buttons in multi-action mode)
	tooltip string
	Bounds  gfx.Rect
}

// SelectionBar is a reusable, non-activating Fluent 2 Acrylic floating action toolbar anchored
// near selected text or an editable input field. All methods must be called on the UI thread.
type SelectionBar struct {
	win      *host.Window
	unsub    func()
	visible  bool
	disposed bool

	onInvoke func(sel selbar.Selection, offer selbar.Offer)
	onHide   func()

	sel       selbar.Selection
	offers    []selbar.Offer
	buttons   []*selBarButton
	dividersX []float32
	place     selbar.Place
	hoverIdx  int
	pressIdx  int
	boundsPx  image.Rectangle
	scale     float64
	gen       uint64

	// Smooth sliding Fluent hover pill + press transition
	pillX     motion.FloatTween
	pillW     motion.FloatTween
	pillAlpha motion.FloatTween
	pressAnim motion.FloatTween
	pillInit  bool

	// Glide-in entrance animation coordinates
	baseXPx   int
	targetYPx int
	travelPx  int
	lastPosY  int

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
		pressIdx: -1,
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

func selectionBarBackdrop(th *theme.Theme) host.BackdropMode {
	if th.HostBackdrop == host.BackdropOpaque {
		return host.BackdropOpaque
	}
	// Win11 Transient Acrylic (DWMSBT_TRANSIENTWINDOW) is specifically designed for floating
	// command bars and flyouts, giving crisp frosted glass depth instead of flat Mica grey.
	return host.BackdropAcrylic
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
	b.pressIdx = -1
	b.flashText = ""
	b.awaySince = time.Time{}
	b.pillInit = false
	b.pillAlpha.SetImmediate(0)
	b.pressAnim.SetImmediate(0)

	th := theme.Current()
	dev := host.Device()
	compactEdit := len(offers) > 3

	b.buttons = make([]*selBarButton, len(offers))
	b.dividersX = b.dividersX[:0]
	x := selBarPadX
	for i, of := range offers {
		if of.Separator {
			b.dividersX = append(b.dividersX, x+selBarDividerW*0.5)
			x += selBarDividerW
		}
		ic, fullLabel := SelectionBarActionMeta(of.ID)
		if of.Title != "" {
			fullLabel = i18n.Tr(of.Title)
		}
		shortLbl := selectionBarShortLabel(of.ID, compactEdit)
		btnW := selBarButtonWidth(dev, th, shortLbl)
		b.buttons[i] = &selBarButton{
			id:      of.ID,
			icon:    ic,
			label:   shortLbl,
			tooltip: fullLabel,
			Bounds:  gfx.Rect{X: x, Y: selBarPadY, W: btnW, H: selBarBtnH},
		}
		x += btnW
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
	wPx := max(44, int32(math.Round(float64(barWDIP)*scale)))
	hPx := max(32, int32(math.Round(float64(barHDIP)*scale)))
	pxX, pxY, finalPlace := selbar.FitBarRect(anchor, wPx, hPx, work, selBarMarginPx)
	b.place = finalPlace
	b.boundsPx = image.Rect(int(pxX), int(pxY), int(pxX+wPx), int(pxY+hPx))

	b.baseXPx = int(pxX)
	b.targetYPx = int(pxY)
	travelPx := 0
	if !th.ReducedMotion {
		travelPx = int(math.Round(float64(selBarGlideDIP) * scale))
		if finalPlace == selbar.PlaceBelow {
			travelPx = -travelPx
		}
	}
	b.travelPx = travelPx

	wasVis := b.visible
	b.visible = true
	selbar.SetBarActive(true)

	if wasVis || travelPx == 0 {
		b.lastPosY = b.targetYPx
		b.win.SetBoundsPx(b.baseXPx, b.targetYPx, int(wPx), int(hPx))
		b.win.Show(false)
		b.win.SetTopMost(true)
		b.win.Invalidate()
	} else {
		startY := max(int(work.Top)+2, min(b.targetYPx+travelPx, int(work.Bottom)-int(hPx)-2))
		b.lastPosY = startY
		b.win.SetBoundsPx(b.baseXPx, startY, int(wPx), int(hPx))
		b.win.FadeShowCustom(false, th.ReducedMotion, selBarFadeInDur, func(eased float32, entering bool) {
			if b.win == nil || b.win.Closed() || !entering {
				return
			}
			ny := b.targetYPx + int(float32(b.travelPx)*(1-eased))
			if ny != b.lastPosY {
				b.lastPosY = ny
				b.win.SetPosition(b.baseXPx, ny)
			}
		})
		b.win.SetTopMost(true)
	}
	b.startAwayWatch(b.gen)
	return true
}

// ShowFlash briefly displays a refined Fluent confirmation pill (e.g. "已复制") before auto-hiding.
func (b *SelectionBar) ShowFlash(message string, dur time.Duration) {
	if b == nil || b.disposed || !b.visible || b.win == nil || b.win.Closed() {
		return
	}
	b.cancelTimers()
	b.flashText = message
	b.buttons = nil
	b.dividersX = nil
	b.hoverIdx = -1
	b.pressIdx = -1
	b.pillAlpha.SetImmediate(0)
	widget.HidePopupTooltip()

	dev := host.Device()
	th := theme.Current()
	wDIP := float32(106)
	if dev != nil {
		tw, _ := dev.MeasureText(message, gfx.TextStyle{Family: th.FontSans, Size: 12.5, Weight: theme.LabelWeight, VAlign: gfx.VAlignCenter}, 260, 32)
		wDIP = max(92, tw+46)
	}
	scale := max(1.0, b.scale)
	wPx := int(math.Round(float64(wDIP) * scale))
	hPx := b.boundsPx.Dy()
	cx := b.boundsPx.Min.X + b.boundsPx.Dx()/2
	newX := cx - wPx/2
	b.boundsPx = image.Rect(newX, b.targetYPx, newX+wPx, b.targetYPx+hPx)
	b.win.SetBoundsPx(newX, b.targetYPx, wPx, hPx)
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
	b.pressIdx = -1
	b.flashText = ""
	b.pillInit = false
	b.pillAlpha.SetImmediate(0)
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
	bd := selectionBarBackdrop(th)
	w, err := host.NewWindow(host.WindowConfig{
		Title:              "SnipGlyph Selection Bar",
		WidthDIP:           220,
		HeightDIP:          int(selBarHeightDIP),
		Frameless:          true,
		PopupStyle:         true,
		ToolWindow:         true,
		OwnedHidden:        true,
		TopMost:            true,
		NoActivate:         true,
		NoMouseActivate:    true,
		DisableTransitions: true,
		Backdrop:           bd,
		Dark:               th.Dark,
		Round:              host.RoundDefault,
		OpaqueBg:           th.Palette.Flyout.WithAlpha(1),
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
					b.win.SetTheme(t.Dark, selectionBarBackdrop(t), t.Palette.Flyout.WithAlpha(1))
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

func (b *SelectionBar) hitButton(x, y float32) int {
	for i, btn := range b.buttons {
		if btn.Bounds.Contains(x, y) {
			return i
		}
	}
	return -1
}

func (b *SelectionBar) updateHover(idx int, th *theme.Theme) bool {
	if idx == b.hoverIdx {
		return false
	}
	b.hoverIdx = idx
	if idx >= 0 && idx < len(b.buttons) {
		r := b.buttons[idx].Bounds
		if !b.pillInit {
			b.pillX.SetImmediate(r.X)
			b.pillW.SetImmediate(r.W)
			b.pillInit = true
		} else {
			b.pillX.To(r.X, 120*time.Millisecond, motion.FluentDecel, th.ReducedMotion)
			b.pillW.To(r.W, 120*time.Millisecond, motion.FluentDecel, th.ReducedMotion)
		}
		b.pillAlpha.To(1, motion.DurHover, motion.FluentDecel, th.ReducedMotion)
		b.showButtonTooltip(b.buttons[idx])
	} else {
		b.pillAlpha.To(0, motion.DurHoverOut, motion.FluentDecel, th.ReducedMotion)
		widget.HidePopupTooltip()
	}
	return true
}

func (b *SelectionBar) handleEvent(ev host.Event) {
	if !b.visible || b.win == nil || b.win.Closed() || b.flashText != "" {
		return
	}
	th := theme.Current()
	switch ev.Kind {
	case host.EventMouseMove:
		b.awaySince = time.Time{}
		idx := b.hitButton(ev.X, ev.Y)
		if idx >= 0 {
			b.win.SetCursor(host.CursorHand)
		} else {
			b.win.SetCursor(host.CursorArrow)
		}
		if b.updateHover(idx, th) {
			b.win.Invalidate()
		}

	case host.EventMouseLeave:
		b.pressIdx = -1
		b.pressAnim.To(0, motion.DurPress, motion.FluentDecel, th.ReducedMotion)
		if b.updateHover(-1, th) {
			b.win.Invalidate()
		}

	case host.EventMouseDown, host.EventMouseDoubleClick:
		if ev.Button == host.ButtonRight {
			b.Hide()
			return
		}
		if ev.Button != host.ButtonLeft {
			return
		}
		idx := b.hitButton(ev.X, ev.Y)
		if idx >= 0 {
			b.pressIdx = idx
			b.updateHover(idx, th)
			b.pressAnim.To(1, motion.DurPress, motion.FluentDecel, th.ReducedMotion)
			b.win.Invalidate()
		}

	case host.EventMouseUp:
		if ev.Button != host.ButtonLeft {
			return
		}
		pressed := b.pressIdx
		b.pressIdx = -1
		b.pressAnim.To(0, motion.DurPress, motion.FluentDecel, th.ReducedMotion)
		idx := b.hitButton(ev.X, ev.Y)
		if pressed >= 0 && pressed == idx {
			b.invokeIndex(idx)
			return
		}
		if b.win != nil && !b.win.Closed() {
			b.win.Invalidate()
		}
	}
}

func (b *SelectionBar) showButtonTooltip(btn *selBarButton) {
	if btn == nil || btn.tooltip == "" {
		widget.HidePopupTooltip()
		return
	}
	// If the button already displays its exact full label inline, skip redundant tooltip clutter.
	if btn.label != "" && btn.label == btn.tooltip {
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
	widget.ShowPopupTooltipSide(image.Rect(ax0, ay0, ax1, ay1), btn.tooltip, "", side)
}

func (b *SelectionBar) render(c *gfx.Canvas, now time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	bounds := c.Bounds()
	keep := false

	// Native Win11 Acrylic flyout backing (matching PopupMenu's frosted glass finish).
	bg := pal.Flyout
	if th.Transparent && b.win != nil && b.win.Transparent() {
		if th.Dark {
			bg = pal.Flyout.WithAlpha(0.78)
		} else {
			bg = pal.Flyout.WithAlpha(0.86)
		}
	}
	c.FillRect(bounds, bg)
	c.StrokeRoundedRect(bounds, theme.RadiusWindow, pal.StrokeStrong, 1)
	if pal.Bevel.A > 0 && bounds.W > 18 {
		bevelY := bounds.Bottom() - 0.5
		if th.Dark {
			bevelY = bounds.Y + 0.5
		}
		c.Line(bounds.X+7, bevelY, bounds.Right()-7, bevelY, pal.Bevel, 1, false)
	}

	if b.flashText != "" {
		badgeR := gfx.Rect{X: 11, Y: (bounds.H - 20) * 0.5, W: 20, H: 20}
		c.FillCircle(badgeR.X+10, badgeR.Y+10, 10, pal.Success.WithAlpha(0.18))
		icons.DrawWeighted(c, icons.Check, badgeR.Inset(4, 4), pal.Success, 1.2)
		txtR := gfx.Rect{X: badgeR.Right() + 7, Y: 0, W: max(1, bounds.W-badgeR.Right()-16), H: bounds.H}
		c.DrawText(b.flashText, txtR, gfx.TextStyle{
			Family: th.FontSans, Size: 12.5, Weight: theme.LabelWeight, VAlign: gfx.VAlignCenter, Ellipsis: true,
		}, pal.Ink)
		return false
	}

	// Sliding Fluent 2 hover/press highlight pill behind the active button.
	pa, paAnim := b.pillAlpha.Sample(now)
	px, pxAnim := b.pillX.Sample(now)
	pw, pwAnim := b.pillW.Sample(now)
	pr, prAnim := b.pressAnim.Sample(now)
	if paAnim || pxAnim || pwAnim || prAnim {
		keep = true
	}
	if pa > 0.01 && pw > 1 {
		pillRect := gfx.Rect{X: px, Y: selBarPadY, W: pw, H: selBarBtnH}
		if pr > 0.01 {
			inset := pr * 0.8
			pillRect = pillRect.Inset(inset, inset)
		}
		fill := pal.HoverStrong.Lerp(pal.Press, pr).MulAlpha(pa)
		c.FillRoundedRect(pillRect, selBarPillRadius, fill)
		c.StrokeRoundedRect(pillRect, selBarPillRadius, pal.Stroke.MulAlpha(pa*0.9), 1)
	}

	// Subtle vertical dividers separating logical groups.
	for _, dx := range b.dividersX {
		c.Line(dx, 11, dx, bounds.H-11, pal.Stroke, 1, false)
	}

	// Draw action icons and concise inline labels.
	lblStyle := gfx.TextStyle{
		Family: th.FontSans,
		Size:   12.5,
		Weight: theme.LabelWeight,
		VAlign: gfx.VAlignCenter,
	}
	for i, btn := range b.buttons {
		hot := i == b.hoverIdx
		pressed := i == b.pressIdx
		r := btn.Bounds
		if pressed {
			r.Y += 0.5
		}
		icCol := selectionBarIconColor(btn.id, th, hot)
		if btn.label == "" {
			ir := gfx.Rect{
				X: r.X + (r.W-selBarIconSize)*0.5,
				Y: r.Y + (r.H-selBarIconSize)*0.5,
				W: selBarIconSize,
				H: selBarIconSize,
			}
			icons.DrawWeighted(c, btn.icon, ir, icCol, 1.05)
			continue
		}

		// Icon + concise label chip.
		const iconSz float32 = 15
		ir := gfx.Rect{
			X: r.X + 9,
			Y: r.Y + (r.H-iconSz)*0.5,
			W: iconSz,
			H: iconSz,
		}
		icons.DrawWeighted(c, btn.icon, ir, icCol, 1.05)

		txtCol := pal.Ink2
		if hot {
			txtCol = pal.Ink
		}
		tr := gfx.Rect{
			X: ir.Right() + 5,
			Y: r.Y,
			W: max(1, r.Right()-ir.Right()-8),
			H: r.H,
		}
		c.DrawText(btn.label, tr, lblStyle, txtCol)
	}

	return keep
}

var _ = com.DWRITE_FONT_WEIGHT_MEDIUM
