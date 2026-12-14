//go:build windows

package ui

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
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
	"SnipGlyph/internal/history"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/translate"
)

const historyRowH = float32(66)

type historyPage struct {
	ws        *Workspace
	focus     pageFocus
	listFocus areaFocus

	exportBt  widget.Button
	clearBt   widget.Button
	copySrcBt widget.Button
	copyResBt widget.Button
	openTrBt  widget.Button
	openPopBt widget.Button
	delBt     widget.Button
	srcView   *text.Editor
	resView   *text.Editor

	scroller   motion.SmoothScroller
	selBarY    motion.FloatTween
	selBarInit bool

	entries     []history.Entry
	total       int
	sel         int
	hot         int
	query       string
	searchTimer *time.Timer
	statusErr   string

	copySrcTimer *time.Timer
	copyResTimer *time.Timer

	subBarR    gfx.Rect
	listCardR  gfx.Rect
	listViewR  gfx.Rect
	srcCardR   gfx.Rect
	resCardR   gfx.Rect
	detailFoot gfx.Rect
}

func newHistoryPage(ws *Workspace) *historyPage {
	tr := i18n.Current()
	h := &historyPage{ws: ws, sel: -1, hot: -1}
	h.listFocus = areaFocus{r: &h.listCardR, can: func() bool { return len(h.entries) > 0 }}

	h.exportBt = widget.Button{
		Kind:    widget.ButtonSubtle,
		Icon:    icons.Save,
		Text:    i18n.Tr("导出"),
		Tooltip: i18n.Tr("导出当前历史记录 (Markdown / JSON)"),
		OnClick: h.exportCurrentEntries,
	}

	h.clearBt = widget.Button{
		Kind:   widget.ButtonSubtle,
		Icon:   icons.Trash,
		Text:   tr.HistoryClearAll,
		Danger: true,
		OnClick: func() {
			if h.total == 0 {
				return
			}
			curTr := i18n.Current()
			confirmLabel := strings.TrimRight(curTr.HistoryClearAll, ".…")
			ws.confirm.Open(
				curTr.HistoryClearTitle,
				curTr.HistoryClearConfirm,
				confirmLabel,
				curTr.SettingsCancel,
				true,
				h.clearAllConfirmed,
				theme.Current(),
			)
			ws.invalidate()
		},
	}

	h.copySrcBt = widget.Button{
		Kind: widget.ButtonLink,
		Text: tr.PopupCopy,
		OnClick: func() {
			if e, ok := h.current(); ok && e.Source != "" {
				h.copyDetail(&h.copySrcBt, &h.copySrcTimer, e.Source)
			}
		},
	}
	h.copyResBt = widget.Button{
		Kind: widget.ButtonLink,
		Text: tr.PopupCopy,
		OnClick: func() {
			if e, ok := h.current(); ok && e.Translation != "" {
				h.copyDetail(&h.copyResBt, &h.copyResTimer, e.Translation)
			}
		},
	}
	h.openTrBt = widget.Button{
		Kind: widget.ButtonPrimary,
		Icon: icons.Translate,
		Text: tr.NavTranslate,
		OnClick: func() {
			if e, ok := h.current(); ok {
				h.ws.OpenInTranslate(e.Source, e.Translation)
			}
		},
	}
	h.openPopBt = widget.Button{
		Kind:    widget.ButtonStandard,
		Text:    tr.HistoryOpenPopup,
		OnClick: h.openCurrentPopup,
	}
	h.delBt = widget.Button{
		Kind:    widget.ButtonSubtle,
		Icon:    icons.Trash,
		Text:    tr.HistoryDelete,
		Danger:  true,
		OnClick: h.deleteCurrent,
	}

	h.srcView = text.New(text.Config{Multiline: true, ReadOnly: true, Borderless: true, FontSize: 13.5})
	h.resView = text.New(text.Config{Multiline: true, ReadOnly: true, Borderless: true, FontSize: 13.5})

	h.refresh()
	return h
}

func (h *historyPage) reloadLabels() {
	tr := i18n.Current()
	h.clearBt.Text = tr.HistoryClearAll
	h.copySrcBt.Text = tr.PopupCopy
	h.copySrcBt.Icon = icons.None
	h.copyResBt.Text = tr.PopupCopy
	h.copyResBt.Icon = icons.None
	h.openTrBt.Text = tr.NavTranslate
	h.openPopBt.Text = tr.HistoryOpenPopup
	h.delBt.Text = tr.HistoryDelete
}

func (h *historyPage) close() {
	if h.searchTimer != nil {
		h.searchTimer.Stop()
	}
	if h.copySrcTimer != nil {
		h.copySrcTimer.Stop()
	}
	if h.copyResTimer != nil {
		h.copyResTimer.Stop()
	}
	h.srcView.Close()
	h.resView.Close()
}

func (h *historyPage) onSearchChanged(q string) {
	h.query = q
	if h.searchTimer != nil {
		h.searchTimer.Stop()
	}
	h.searchTimer = time.AfterFunc(120*time.Millisecond, func() {
		Post(func() {
			if !h.ws.disposed {
				h.refresh()
			}
		})
	})
}

func (h *historyPage) refresh() {
	if h.ws.disposed || h.ws.opts.SearchHistory == nil {
		return
	}
	q := strings.TrimSpace(h.query)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		entries, total, err := h.ws.opts.SearchHistory(ctx, q, history.DefaultLimit)
		Post(func() {
			if h.ws.disposed {
				return
			}
			h.showEntries(entries, total, err)
		})
	}()
}

func (h *historyPage) showEntries(entries []history.Entry, total int, err error) {
	if err != nil {
		slog.Warn("load history", "err", err)
		h.statusErr = fmt.Sprintf(i18n.Current().OpFailed, err.Error())
		h.ws.invalidate()
		return
	}
	h.statusErr = ""
	var keepID int64
	if cur, ok := h.current(); ok {
		keepID = cur.ID
	}
	h.entries = entries
	h.total = total
	h.sel = -1
	if len(entries) > 0 {
		h.sel = 0
		for i, e := range entries {
			if e.ID == keepID {
				h.sel = i
				break
			}
		}
	}
	h.clearBt.Disabled = total == 0
	h.exportBt.Disabled = len(h.entries) == 0
	h.selBarInit = false
	h.syncDetail()
	h.ws.invalidate()
}

func (h *historyPage) current() (history.Entry, bool) {
	if h.sel < 0 || h.sel >= len(h.entries) {
		return history.Entry{}, false
	}
	return h.entries[h.sel], true
}

func (h *historyPage) setSel(i int, animate bool) {
	if len(h.entries) == 0 {
		h.sel = -1
		h.syncDetail()
		return
	}
	i = max(0, min(i, len(h.entries)-1))
	h.sel = i
	top := 6 + float32(i)*(historyRowH+4)
	h.scroller.EnsureVisible(top-4, top+historyRowH+4, animate, time.Now(), theme.Current().ReducedMotion)
	targetY := top + (historyRowH-28)*0.5
	if !h.selBarInit || !animate {
		h.selBarY.SetImmediate(targetY)
		h.selBarInit = true
	} else {
		h.selBarY.To(targetY, motion.DurFastIndicator, motion.EaseMove, theme.Current().ReducedMotion)
	}
	h.syncDetail()
	h.ws.invalidate()
}

func (h *historyPage) syncDetail() {
	tr := i18n.Current()
	e, ok := h.current()
	h.copySrcBt.Text = tr.PopupCopy
	h.copySrcBt.Icon = icons.None
	h.copyResBt.Text = tr.PopupCopy
	h.copyResBt.Icon = icons.None
	if !ok {
		h.srcView.SetRTL(false)
		h.srcView.SetText("")
		h.resView.SetRTL(false)
		h.resView.SetText("")
		h.copySrcBt.Disabled = true
		h.copyResBt.Disabled = true
		h.openTrBt.Disabled = true
		h.openPopBt.Disabled = true
		h.delBt.Disabled = true
		return
	}
	h.srcView.SetRTL(translate.IsRTLText(e.Source))
	h.srcView.SetText(e.Source)
	h.resView.SetRTL(translate.IsRTLText(e.Translation))
	h.resView.SetText(e.Translation)
	h.copySrcBt.Disabled = e.Source == ""
	h.copyResBt.Disabled = e.Translation == ""
	h.openTrBt.Disabled = false
	h.openPopBt.Disabled = h.ws.opts.OpenEntryPopup == nil
	h.delBt.Disabled = false
}

func (h *historyPage) copyDetail(btn *widget.Button, timer **time.Timer, val string) {
	copyTextAsync(val, func(err error) {
		if h.ws.disposed {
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
					if !h.ws.disposed {
						btn.Text = i18n.Current().PopupCopy
						btn.Icon = icons.None
						h.ws.invalidate()
					}
				})
			})
		}
		h.ws.invalidate()
	})
}

func (h *historyPage) openCurrentPopup() {
	if e, ok := h.current(); ok && h.ws.opts.OpenEntryPopup != nil {
		h.ws.opts.OpenEntryPopup(e)
	}
}

func (h *historyPage) deleteCurrent() {
	e, ok := h.current()
	if !ok || h.ws.opts.DeleteHistory == nil {
		return
	}
	h.background(func(ctx context.Context) error { return h.ws.opts.DeleteHistory(ctx, e.ID) }, func() {
		restore := h.ws.opts.RestoreHistory
		if restore == nil {
			return
		}
		h.ws.offerUndo(i18n.Tr("已删除 1 条记录"), func() {
			h.background(func(ctx context.Context) error { return restore(ctx, e) }, nil)
		})
	})
}

func (h *historyPage) clearAllConfirmed() {
	if h.ws.opts.ClearHistory == nil {
		return
	}
	h.background(func(ctx context.Context) error { return h.ws.opts.ClearHistory(ctx) }, nil)
}

// background runs change off the UI thread, then refreshes the list and calls done (if
// any) once it has succeeded.
func (h *historyPage) background(change func(ctx context.Context) error, done func()) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := change(ctx)
		cancel()
		Post(func() {
			if h.ws.disposed {
				return
			}
			if err != nil {
				h.statusErr = fmt.Sprintf(i18n.Current().OpFailed, err.Error())
				h.ws.invalidate()
				return
			}
			h.refresh()
			if done != nil {
				done()
			}
		})
	}()
}

func (h *historyPage) statusSummary() (hint, count string, isErr bool) {
	tr := i18n.Current()
	if h.statusErr != "" {
		return h.statusErr, "", true
	}
	if strings.TrimSpace(h.query) != "" {
		count = fmt.Sprintf(tr.HistoryFoundCount, len(h.entries))
	} else {
		count = fmt.Sprintf(tr.HistoryTotalCount, h.total)
	}
	return i18n.Tr("Enter 在翻译页打开 · Del 删除"), count, false
}

func (h *historyPage) layout(area gfx.Rect) {
	h.subBarR = gfx.Rect{X: area.X, Y: area.Y, W: area.W, H: 32}
	h.clearBt.Bounds = gfx.Rect{X: h.subBarR.Right() - 108, Y: h.subBarR.Y + 1, W: 108, H: 30}
	h.exportBt.Bounds = gfx.Rect{X: h.clearBt.Bounds.X - 84, Y: h.subBarR.Y + 1, W: 78, H: 30}

	y := area.Y + 38
	bodyH := max(140, area.Bottom()-y)
	leftW := max(240, (area.W-12)*0.44)
	rightX := area.X + leftW + 12
	rightW := max(240, area.Right()-rightX)

	h.listCardR = gfx.Rect{X: area.X, Y: y, W: leftW, H: bodyH}
	h.listViewR = h.listCardR.Inset(1, 1)
	h.scroller.SetBounds(10+float32(len(h.entries))*(historyRowH+4), h.listViewR.H)

	actionH := float32(40)
	cardsH := max(120, bodyH-actionH)
	// Recognition-only entries have no translation: the source then takes the whole
	// height instead of sitting above an empty card.
	e, hasSel := h.current()
	withResult := !hasSel || e.Translation != ""
	srcH := cardsH
	if withResult {
		srcH = (cardsH - 10) * 0.5
	}
	resH := cardsH - 10 - srcH

	h.srcCardR = gfx.Rect{X: rightX, Y: y, W: rightW, H: srcH}
	wCopySrc := uiLinkBtnWidth(&h.copySrcBt)
	h.copySrcBt.Bounds = gfx.Rect{X: h.srcCardR.Right() - 10 - wCopySrc, Y: h.srcCardR.Y + 8, W: wCopySrc, H: 24}
	h.srcView.SetBounds(gfx.Rect{X: h.srcCardR.X + 12, Y: h.srcCardR.Y + 34, W: max(40, rightW-14), H: max(20, srcH-42)})

	if withResult {
		h.resCardR = gfx.Rect{X: rightX, Y: h.srcCardR.Bottom() + 10, W: rightW, H: resH}
		wCopyRes := uiLinkBtnWidth(&h.copyResBt)
		h.copyResBt.Bounds = gfx.Rect{X: h.resCardR.Right() - 10 - wCopyRes, Y: h.resCardR.Y + 8, W: wCopyRes, H: 24}
		h.resView.SetBounds(gfx.Rect{X: h.resCardR.X + 12, Y: h.resCardR.Y + 34, W: max(40, rightW-14), H: max(20, resH-42)})
	} else {
		h.resCardR = gfx.Rect{}
		h.copyResBt.Bounds = gfx.Rect{}
		h.resView.SetBounds(gfx.Rect{})
	}

	h.detailFoot = gfx.Rect{X: rightX, Y: y + cardsH + 8, W: rightW, H: 32}
	h.openTrBt.Bounds = gfx.Rect{X: h.detailFoot.Right() - 104, Y: h.detailFoot.Y, W: 104, H: 30}
	h.openPopBt.Bounds = gfx.Rect{X: h.openTrBt.Bounds.X - 116, Y: h.detailFoot.Y, W: 110, H: 30}
	h.delBt.Bounds = gfx.Rect{X: h.detailFoot.X, Y: h.detailFoot.Y, W: 84, H: 30}
}

func (h *historyPage) rowAt(yDIP float32) int {
	if !h.listViewR.Contains(h.listViewR.X+1, yDIP) || len(h.entries) == 0 {
		return -1
	}
	cy := yDIP - h.listViewR.Y + h.scroller.Offset() - 6
	if cy < 0 {
		return -1
	}
	idx := int(cy / (historyRowH + 4))
	if idx < 0 || idx >= len(h.entries) {
		return -1
	}
	return idx
}

// focusables lists the controls in Tab order: the header, the list, then the detail.
func (h *historyPage) focusables() []widget.Focusable {
	return []widget.Focusable{&h.exportBt, &h.clearBt, &h.listFocus, &h.copySrcBt, &h.copyResBt, &h.delBt, &h.openPopBt, &h.openTrBt}
}

func (h *historyPage) handleEvent(ev host.Event, th *theme.Theme) (consumed, dirty bool) {
	win := pWin(h.ws)
	now := time.Now()

	if widget.IsTabKey(ev) {
		h.ws.search.Focus(win, false, true)
		h.focus.move(win, h.focusables(), ev.Mods.Shift, th)
		return true, true
	}
	if ev.Kind == host.EventKeyDown && h.focus.key(win, ev, th) {
		return true, true
	}

	if ev.Kind == host.EventKeyDown {
		switch ev.VK {
		case 0x26:
			if !h.srcView.Focused() && !h.resView.Focused() {
				h.setSel(h.sel-1, true)
				return true, true
			}
		case 0x28:
			if !h.srcView.Focused() && !h.resView.Focused() {
				h.setSel(h.sel+1, true)
				return true, true
			}
		case 0x0D:
			if !h.srcView.Focused() && !h.resView.Focused() {
				if e, ok := h.current(); ok {
					h.ws.OpenInTranslate(e.Source, e.Translation)
				}
				return true, true
			}
		case 0x2E:
			if !h.ws.search.Focused() {
				h.deleteCurrent()
				return true, true
			}
		}
	}

	if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft {
		h.focus.at(h.focusables(), ev.X, ev.Y)
		if !h.srcView.Bounds().Contains(ev.X, ev.Y) {
			h.srcView.Focus(win, false, th.ReducedMotion)
		}
		if !h.resView.Bounds().Contains(ev.X, ev.Y) {
			h.resView.Focus(win, false, th.ReducedMotion)
		}
	}

	for _, bt := range []*widget.Button{&h.exportBt, &h.clearBt, &h.copySrcBt, &h.copyResBt, &h.openTrBt, &h.openPopBt, &h.delBt} {
		c, d := bt.HandleEvent(win, ev, th)
		h.ws.buttonTip(bt, ev, now)
		if c {
			return true, true
		} else if d {
			dirty = true
		}
	}
	for _, ed := range []*text.Editor{h.srcView, h.resView} {
		if c, d := ed.HandleEvent(win, ev, th); c {
			return true, true
		} else if d {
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
		cBar, dBar := h.scroller.HandlePointer(ptrKind, ev.Button == host.ButtonLeft, ev.X, ev.Y, h.listViewR, now, th.ReducedMotion, func(capOn bool) {
			if win != nil {
				if capOn {
					win.SetCapture()
				} else {
					win.ReleaseCapture()
				}
			}
		})
		if dBar {
			dirty = true
		}
		if cBar {
			if win != nil {
				win.SetCursor(host.CursorArrow)
			}
			return true, true
		}
	}

	switch ev.Kind {
	case host.EventMouseWheel:
		if !ev.Horizontal && h.listViewR.Contains(ev.X, ev.Y) {
			h.scroller.OnWheel(ev.WheelDelta, host.WheelScrollLines(), now, th.ReducedMotion)
			return true, true
		}
	case host.EventMouseMove:
		r := -1
		if h.listViewR.Contains(ev.X, ev.Y) {
			r = h.rowAt(ev.Y)
		}
		if r >= 0 {
			win.SetCursor(host.CursorHand)
		}
		if r != h.hot {
			h.hot = r
			dirty = true
		}
	case host.EventMouseLeave:
		if h.hot != -1 {
			h.hot = -1
			dirty = true
		}
		if h.scroller.SetBarHovered(false, now, th.ReducedMotion) {
			dirty = true
		}
	case host.EventMouseDown:
		if ev.Button == host.ButtonLeft && h.listViewR.Contains(ev.X, ev.Y) {
			if r := h.rowAt(ev.Y); r >= 0 {
				h.setSel(r, true)
				return true, true
			}
		}
	case host.EventMouseDoubleClick:
		if ev.Button == host.ButtonLeft && h.listViewR.Contains(ev.X, ev.Y) {
			if r := h.rowAt(ev.Y); r >= 0 {
				h.setSel(r, false)
				if e, ok := h.current(); ok {
					h.ws.OpenInTranslate(e.Source, e.Translation)
				}
				return true, true
			}
		}
	}
	return false, dirty
}

func (h *historyPage) draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	pal := th.Palette
	tr := i18n.Current()
	keep := false

	// Sub-bar heading + clear button
	c.DrawText(tr.NavHistory, gfx.Rect{X: h.subBarR.X + 2, Y: h.subBarR.Y, W: 220, H: h.subBarR.H}, gfx.TextStyle{
		Family: th.FontDisplay, Size: 18, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter,
	}, pal.Ink)
	if h.exportBt.Draw(c, th, now) {
		keep = true
	}
	if h.clearBt.Draw(c, th, now) {
		keep = true
	}

	// Master list
	c.DrawFluentSurface(h.listCardR, theme.RadiusCard, pal.Layer, pal.Stroke, gfx.Color{}, th.Dark)
	scrollY, sa := h.scroller.Update(now)
	selY, sya := h.selBarY.Sample(now)
	if sa || sya {
		keep = true
	}

	if len(h.entries) == 0 {
		icon, title, hint := icons.History, i18n.Tr("暂无历史记录"), i18n.Tr("截图识字与翻译的结果会保存在这里")
		switch {
		case strings.TrimSpace(h.query) != "":
			icon, title, hint = icons.Search, tr.ClipEmptySearch, i18n.Tr("换个关键词试试")
		case !h.ws.opts.HistRecording:
			icon, title, hint = icons.Pause, i18n.Tr("历史记录已关闭"), i18n.Tr("在「设置 › 常规」中开启后，新的结果会保存在这里")
		}
		drawEmptyState(c, th, h.listViewR, icon, title, hint)
	} else {
		c.PushClip(h.listViewR)
		stride := historyRowH + 4
		first := max(0, int((scrollY-6)/stride))
		for i := first; i < len(h.entries); i++ {
			y := h.listViewR.Y + 6 + float32(i)*stride - scrollY
			if y > h.listViewR.Bottom() {
				break
			}
			h.drawRow(c, th, i, gfx.Rect{X: h.listViewR.X + 6, Y: y, W: motion.ContentRect(h.listViewR).W - 6, H: historyRowH}, now)
		}
		if h.sel >= 0 && h.sel < len(h.entries) {
			if !h.selBarInit {
				selY = 6 + float32(h.sel)*stride + (historyRowH-28)*0.5
				h.selBarY.SetImmediate(selY)
				h.selBarInit = true
			}
			iy := h.listViewR.Y + selY - scrollY
			if iy+28 > h.listViewR.Y && iy < h.listViewR.Bottom() {
				c.FillRoundedRect(gfx.Rect{X: h.listViewR.X + 6, Y: iy, W: theme.IndicatorThick, H: 28}, 1.5, pal.Accent)
			}
		}
		if thumb, ok := h.scroller.ThumbRect(h.listViewR); ok {
			op, _ := h.scroller.BarState()
			col := pal.ScrollThumb
			if thumb.W > 5 {
				col = pal.ScrollThumbHover
			}
			c.FillRoundedRect(thumb, thumb.W*0.5, col.MulAlpha(op))
		}
		c.PopClip()
	}

	drawDetail := func(r gfx.Rect, heading string, bt *widget.Button, v *text.Editor) {
		if r.Empty() {
			return
		}
		c.DrawFluentSurface(r, theme.RadiusCard, pal.LayerStrong, pal.Stroke, pal.Bevel, th.Dark)
		c.DrawText(heading, gfx.Rect{X: r.X + 14, Y: r.Y + 8, W: r.W - 100, H: 22}, gfx.TextStyle{
			Family: th.FontSans, Size: 12, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter,
		}, pal.Ink2)
		if bt.Draw(c, th, now) {
			keep = true
		}
		if v.Draw(c, th, now) {
			keep = true
		}
	}
	drawDetail(h.srcCardR, tr.HistoryColSource, &h.copySrcBt, h.srcView)
	drawDetail(h.resCardR, tr.HistoryColResult, &h.copyResBt, h.resView)

	for _, bt := range []*widget.Button{&h.delBt, &h.openPopBt, &h.openTrBt} {
		if bt.Draw(c, th, now) {
			keep = true
		}
	}
	h.focus.Draw(c, th)
	return keep
}

func (h *historyPage) drawRow(c *gfx.Canvas, th *theme.Theme, i int, r gfx.Rect, now time.Time) {
	e := h.entries[i]
	pal := th.Palette
	switch {
	case i == h.sel:
		c.FillRoundedRect(r, 6, pal.SelectedBg)
	case i == h.hot:
		c.FillRoundedRect(r, 6, pal.Hover)
	}
	kindLabel := e.Kind.String()
	kw, _ := c.Device().MeasureText(kindLabel, gfx.TextStyle{Family: th.FontSans, Size: 11, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM}, 120, 18)
	badgeR := gfx.Rect{X: r.X + 12, Y: r.Y + 8, W: kw + 12, H: 18}
	hue := th.Hue(historyKindHue(e.Kind))
	c.FillRoundedRect(badgeR, 4, hue.WithAlpha(0.14))
	c.DrawText(kindLabel, badgeR, gfx.TextStyle{
		Family: th.FontSans, Size: 11, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter,
	}, hue)

	c.DrawText(shortTime(e.Time, now), gfx.Rect{X: badgeR.Right() + 8, Y: r.Y + 8, W: max(1, r.Right()-badgeR.Right()-18), H: 18}, gfx.TextStyle{
		Family: th.FontSans, Size: 11, Align: gfx.AlignTrailing, VAlign: gfx.VAlignCenter, Tabular: true,
	}, pal.Ink3)

	// Regular weight: Medium would render the Latin words of mixed text heavier than the Chinese ones.
	srcLine := preview(e.Source)
	c.DrawText(srcLine, gfx.Rect{X: r.X + 12, Y: r.Y + 29, W: r.W - 24, H: 16}, gfx.TextStyle{
		Family: th.FontSans, Size: 12.5, VAlign: gfx.VAlignCenter, Ellipsis: true, RTL: translate.IsRTLText(srcLine),
	}, pal.Ink)

	if e.Translation != "" {
		trLine := preview(e.Translation)
		c.DrawText(trLine, gfx.Rect{X: r.X + 12, Y: r.Y + 46, W: r.W - 24, H: 15}, gfx.TextStyle{
			Family: th.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter, Ellipsis: true, RTL: translate.IsRTLText(trLine),
		}, pal.Ink2)
	}
}

// historyKindHue gives each kind of entry its own category colour.
func historyKindHue(k history.Kind) int {
	switch k {
	case history.OCR:
		return 0 // teal
	case history.Screenshot:
		return 1 // indigo
	case history.Selection:
		return 2 // pink
	case history.Input:
		return 3 // amber
	}
	return 5 // slate
}

// preview collapses runs of whitespace and truncates at 120 runes in a single bounded pass
// without scanning or allocating across multi-kilobyte OCR/translation payloads.
func preview(s string) string {
	const limit = 120
	var b strings.Builder
	b.Grow(min(len(s), limit*3))
	count := 0
	inSpace := true
	pendingSpace := false
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			if !inSpace {
				pendingSpace = true
				inSpace = true
			}
			continue
		}
		inSpace = false
		if count >= limit {
			b.WriteString("…")
			return b.String()
		}
		if pendingSpace {
			b.WriteByte(' ')
			pendingSpace = false
			count++
			if count >= limit {
				b.WriteString("…")
				return b.String()
			}
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}

func pWin(ws *Workspace) *host.Window { return ws.win }

func (h *historyPage) exportCurrentEntries() {
	if len(h.entries) == 0 {
		return
	}
	entries := append([]history.Entry(nil), h.entries...)
	var hwnd uintptr
	if h.ws != nil && h.ws.win != nil {
		hwnd = uintptr(h.ws.win.HWND())
	}
	defaultName := fmt.Sprintf("snipglyph_history_%s.md", time.Now().Format("20060102_150405"))
	go func() {
		outPath, ok, err := save.ShowMediaSaveDialog(
			hwnd, "", defaultName, i18n.Tr("导出翻译与 OCR 历史"), "md", i18n.Tr("Markdown 文档 (*.md)"), "*.md", i18n.Tr("JSON 文件 (*.json)"), "*.json",
		)
		if err != nil || !ok || strings.TrimSpace(outPath) == "" {
			return
		}
		var data []byte
		if strings.EqualFold(filepath.Ext(outPath), ".json") {
			data, err = history.FormatJSON(entries)
		} else {
			data = []byte(history.FormatMarkdown(entries))
		}
		if err == nil {
			err = os.WriteFile(outPath, data, 0o644)
		}
		host.Post(func() {
			if err != nil {
				h.statusErr = i18n.Trf("导出失败: %v", err)
			} else {
				h.statusErr = ""
			}
			if h.ws != nil {
				h.ws.invalidate()
			}
		})
	}()
}
