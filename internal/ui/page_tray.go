//go:build windows

package ui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/traymin"
)

const trayRowH = float32(62)

type trayPage struct {
	ws *Workspace

	// Top bar controls
	liveToggle   *widget.Toggle
	restoreAllBt widget.Button

	// Preview header link buttons
	pipBt     widget.Button
	restoreBt widget.Button
	closeBt   widget.Button

	// Preview footer CTA buttons
	restorePrimaryBt widget.Button
	pipPrimaryBt     widget.Button

	scroller   motion.SmoothScroller
	selBarY    motion.FloatTween
	selBarInit bool

	items    []traymin.WindowInfo
	allCount int
	sel      int
	hot      int
	query    string

	// Live GPU DWM thumbnail preview
	live traymin.LivePreview

	// Cached D2D bitmaps (released on epoch change, item removal, or close)
	iconCache map[uint32]*com.ID2D1Bitmap1
	iconEpoch uint64

	snapBmp   *com.ID2D1Bitmap1
	snapID    uint32
	snapEpoch uint64
	snapW     int
	snapH     int

	// Layout rects (DIP)
	subBarR        gfx.Rect
	liveToggleHitR gfx.Rect
	listCardR      gfx.Rect
	listViewR      gfx.Rect
	previewCardR   gfx.Rect
	previewHdrR    gfx.Rect
	previewStageR  gfx.Rect
	metaFootR      gfx.Rect
}

func newTrayPage(ws *Workspace) *trayPage {
	liveInit := true
	if ws.opts.TrayMin != nil {
		liveInit = ws.opts.TrayMin.LivePreview()
	} else if ws.opts.CurrentConfig != nil {
		liveInit = ws.opts.CurrentConfig().Suite.TrayMin.LivePreview
	}

	p := &trayPage{
		ws:         ws,
		liveToggle: widget.NewToggle(liveInit),
		sel:        -1,
		hot:        -1,
		iconCache:  make(map[uint32]*com.ID2D1Bitmap1),
	}

	p.liveToggle.OnChange = func(on bool) {
		if ws.opts.OnToggleTrayLivePreview != nil {
			ws.opts.OnToggleTrayLivePreview(on)
		} else if ws.opts.TrayMin != nil {
			ws.opts.TrayMin.SetLivePreviewAndConvert(on)
		}
		p.refresh(p.selectedID())
	}

	p.restoreAllBt = widget.Button{
		Kind: widget.ButtonSubtle,
		Icon: icons.Restore,
		Text: "还原全部",
		OnClick: func() {
			if ws.opts.TrayMin != nil {
				ws.opts.TrayMin.RestoreAll()
				p.refresh(0)
			}
		},
	}

	p.pipBt = widget.Button{
		Kind: widget.ButtonLink,
		Icon: icons.WindowPin,
		Text: "画中画",
		OnClick: func() {
			p.openSelectedPiP()
		},
	}

	p.restoreBt = widget.Button{
		Kind: widget.ButtonLink,
		Icon: icons.Restore,
		Text: "还原",
		OnClick: func() {
			p.restoreSelected()
		},
	}

	p.closeBt = widget.Button{
		Kind:   widget.ButtonLink,
		Icon:   icons.Close,
		Text:   "关闭",
		Danger: true,
		OnClick: func() {
			p.confirmCloseSelected()
		},
	}

	p.restorePrimaryBt = widget.Button{
		Kind: widget.ButtonPrimary,
		Icon: icons.Restore,
		Text: "还原并聚焦",
		OnClick: func() {
			p.restoreSelected()
		},
	}

	p.pipPrimaryBt = widget.Button{
		Kind: widget.ButtonStandard,
		Icon: icons.WindowPin,
		Text: "画中画监控",
		OnClick: func() {
			p.openSelectedPiP()
		},
	}

	p.reloadLabels()
	p.refresh(0)
	return p
}

func (p *trayPage) reloadLabels() {
	tr := i18n.Current()
	if tr.Lang == i18n.En {
		p.restoreAllBt.Text = "Restore All"
		p.pipBt.Text = "PiP"
		p.restoreBt.Text = "Restore"
		p.closeBt.Text = "Close"
		p.restorePrimaryBt.Text = "Restore & Focus"
		p.pipPrimaryBt.Text = "Live PiP"
	} else {
		p.restoreAllBt.Text = "还原全部"
		p.pipBt.Text = "画中画"
		p.restoreBt.Text = "还原"
		p.closeBt.Text = "关闭"
		p.restorePrimaryBt.Text = "还原并聚焦"
		p.pipPrimaryBt.Text = "画中画监控"
	}
}

func (p *trayPage) syncLiveToggle(on bool) {
	if p.liveToggle != nil && p.liveToggle.Checked != on {
		p.liveToggle.SetChecked(on, theme.Current())
	}
}

func (p *trayPage) hideLivePreview() {
	p.live.Hide()
}

func (p *trayPage) close() {
	p.live.Close()
	com.Release(&p.snapBmp)
	for id, bmp := range p.iconCache {
		com.Release(&bmp)
		delete(p.iconCache, id)
	}
}

func (p *trayPage) selectedID() uint32 {
	if it, ok := p.current(); ok {
		return it.ID
	}
	return 0
}

func (p *trayPage) current() (traymin.WindowInfo, bool) {
	if p.sel < 0 || p.sel >= len(p.items) {
		return traymin.WindowInfo{}, false
	}
	return p.items[p.sel], true
}

func (p *trayPage) onSearchChanged(q string) {
	p.query = q
	p.refresh(p.selectedID())
}

func (p *trayPage) openWindow(id uint32) {
	p.query = ""
	if p.ws.page == PageTrayWindows {
		p.ws.search.SetText("")
	}
	p.refresh(id)
}

func (p *trayPage) refresh(keepID uint32) {
	if p.ws.opts.TrayMin == nil {
		p.items = nil
		p.allCount = 0
		p.sel = -1
		p.syncButtons()
		p.live.Hide()
		return
	}

	all := p.ws.opts.TrayMin.List()
	p.allCount = len(all)

	// Sync toggle with manager state.
	p.syncLiveToggle(p.ws.opts.TrayMin.LivePreview())

	// Prune stale icon cache entries.
	aliveIDs := make(map[uint32]struct{}, len(all))
	for _, it := range all {
		aliveIDs[it.ID] = struct{}{}
	}
	for id, bmp := range p.iconCache {
		if _, ok := aliveIDs[id]; !ok {
			com.Release(&bmp)
			delete(p.iconCache, id)
		}
	}

	q := strings.ToLower(strings.TrimSpace(p.query))
	filtered := make([]traymin.WindowInfo, 0, len(all))
	for _, it := range all {
		if q == "" || strings.Contains(strings.ToLower(it.Title), q) || strings.Contains(strings.ToLower(it.ProcessName), q) {
			filtered = append(filtered, it)
		}
	}
	p.items = filtered

	nextSel := -1
	if len(filtered) > 0 {
		nextSel = 0
		if keepID != 0 {
			for i, it := range filtered {
				if it.ID == keepID {
					nextSel = i
					break
				}
			}
		}
	}
	p.setSel(nextSel, false)
	p.syncButtons()
	p.ws.invalidate()
}

func (p *trayPage) setSel(idx int, ensureVisible bool) {
	if len(p.items) == 0 {
		p.sel = -1
		p.selBarInit = false
		p.live.Hide()
		p.syncButtons()
		return
	}
	if idx < 0 {
		idx = 0
	}
	if idx >= len(p.items) {
		idx = len(p.items) - 1
	}
	p.sel = idx
	targetY := float32(idx)*(trayRowH+4) + 12
	if !p.selBarInit {
		p.selBarY.SetImmediate(targetY)
		p.selBarInit = true
	} else {
		p.selBarY.To(targetY, motion.DurFastIndicator, motion.FluentDecel, theme.Current().ReducedMotion)
	}
	if ensureVisible && p.listViewR.H > 0 {
		rowTop := float32(idx) * (trayRowH + 4)
		p.scroller.EnsureVisible(rowTop-4, rowTop+trayRowH+4, true, time.Now(), theme.Current().ReducedMotion)
	}
	p.syncButtons()
	p.ws.invalidate()
}

func (p *trayPage) syncButtons() {
	p.restoreAllBt.Disabled = p.allCount == 0
	it, ok := p.current()
	p.restoreBt.Disabled = !ok
	p.restorePrimaryBt.Disabled = !ok
	p.closeBt.Disabled = !ok
	canPiP := ok && it.Mode == traymin.ModeLiveKeep && p.ws.opts.OnPinLiveWindow != nil
	p.pipBt.Disabled = !canPiP
	p.pipPrimaryBt.Disabled = !canPiP
}

func (p *trayPage) restoreSelected() {
	it, ok := p.current()
	if !ok || p.ws.opts.TrayMin == nil {
		return
	}
	p.live.Hide()
	p.ws.opts.TrayMin.Restore(it.ID)
	p.refresh(0)
}

func (p *trayPage) openSelectedPiP() {
	it, ok := p.current()
	if !ok {
		return
	}
	if it.Mode != traymin.ModeLiveKeep {
		if p.ws.opts.OnToast != nil {
			p.ws.opts.OnToast("经典隐藏模式不支持实时画中画，请先开启「实时预览保活」")
		}
		return
	}
	if p.ws.opts.OnPinLiveWindow != nil {
		p.ws.opts.OnPinLiveWindow(it.HWND, it.Title)
	}
}

func (p *trayPage) confirmCloseSelected() {
	it, ok := p.current()
	if !ok || p.ws.opts.TrayMin == nil {
		return
	}
	p.live.Hide()
	curTr := i18n.Current()
	title := "关闭后台窗口"
	msg := fmt.Sprintf("确定要向「%s」发送关闭请求吗？未保存的内容将由该程序自行提示。", it.Title)
	okLabel := "关闭窗口"
	if curTr.Lang == i18n.En {
		title = "Close Background Window"
		msg = fmt.Sprintf("Send close request to \"%s\"?", it.Title)
		okLabel = "Close Window"
	}
	id := it.ID
	p.ws.confirm.Open(title, msg, okLabel, curTr.SettingsCancel, true, func() {
		if p.ws.opts.TrayMin != nil {
			p.ws.opts.TrayMin.CloseWindow(id)
			p.refresh(0)
		}
	}, theme.Current())
	p.ws.invalidate()
}

func (p *trayPage) openRowContextMenu(idx int) {
	if idx < 0 || idx >= len(p.items) {
		return
	}
	p.setSel(idx, false)
	it := p.items[idx]
	id := it.ID
	hwnd := it.HWND
	title := it.Title
	canPiP := it.Mode == traymin.ModeLiveKeep && p.ws.opts.OnPinLiveWindow != nil

	items := []widget.MenuItem{
		{
			Text:    "还原此窗口",
			Icon:    icons.Restore,
			Primary: true,
			OnClick: func() {
				if p.ws.opts.TrayMin != nil {
					p.live.Hide()
					p.ws.opts.TrayMin.Restore(id)
					p.refresh(0)
				}
			},
		},
		{
			Text:     "实时画中画监控",
			Icon:     icons.WindowPin,
			Disabled: !canPiP,
			OnClick: func() {
				if p.ws.opts.OnPinLiveWindow != nil {
					p.ws.opts.OnPinLiveWindow(hwnd, title)
				}
			},
		},
		{Separator: true},
		{
			Text:   "关闭此窗口",
			Icon:   icons.Close,
			Danger: true,
			OnClick: func() {
				p.confirmCloseSelected()
			},
		},
	}
	_ = widget.ShowPopupMenu(host.CursorPos(), items, nil)
}

func (p *trayPage) statusSummary() (hint, count string, isErr bool) {
	tr := i18n.Current()
	hk := "Win+Shift+Z"
	if p.ws.opts.CurrentConfig != nil {
		if v := strings.TrimSpace(p.ws.opts.CurrentConfig().Hotkeys.MinimizeToTray); v != "" {
			hk = v
		}
	}
	if tr.Lang == i18n.En {
		hint = fmt.Sprintf("%s minimize foreground · Enter / double-click restore · Del close", hk)
		count = fmt.Sprintf("%d windows", len(p.items))
		return hint, count, false
	}
	hint = fmt.Sprintf("%s 收纳前景窗口 · 双击或 Enter 还原 · 单击托盘图标直接还原", hk)
	if strings.TrimSpace(p.query) != "" {
		count = fmt.Sprintf("找到 %d / %d 个", len(p.items), p.allCount)
	} else {
		count = fmt.Sprintf("已收纳 %d 个", p.allCount)
	}
	return hint, count, false
}

func (p *trayPage) layout(area gfx.Rect) {
	p.subBarR = gfx.Rect{X: area.X, Y: area.Y, W: area.W, H: 34}
	p.liveToggle.Bounds = gfx.Rect{X: p.subBarR.X + 4, Y: p.subBarR.Y + 6, W: 40, H: 20}
	p.liveToggleHitR = gfx.Rect{X: p.subBarR.X + 48, Y: p.subBarR.Y + 2, W: 112, H: 28}
	p.restoreAllBt.Bounds = gfx.Rect{X: p.subBarR.Right() - 104, Y: p.subBarR.Y + 2, W: 104, H: 30}

	y := area.Y + 40
	bodyH := max(160, area.Bottom()-y)
	leftW := max(240, min(330, (area.W-12)*0.38))
	rightX := area.X + leftW + 12
	rightW := max(260, area.Right()-rightX)

	p.listCardR = gfx.Rect{X: area.X, Y: y, W: leftW, H: bodyH}
	p.listViewR = p.listCardR.Inset(1, 1)
	p.scroller.SetBounds(10+float32(len(p.items))*(trayRowH+4), p.listViewR.H)

	p.previewCardR = gfx.Rect{X: rightX, Y: y, W: rightW, H: bodyH}
	p.previewHdrR = gfx.Rect{X: rightX + 12, Y: y + 8, W: max(80, rightW-24), H: 28}

	// Equalized right-aligned preview header link buttons (matching clipboard/history/translate pages)
	const linkGap = float32(6)
	wClose := uiLinkBtnWidth(&p.closeBt)
	wRestore := uiLinkBtnWidth(&p.restoreBt)
	wPip := uiLinkBtnWidth(&p.pipBt)
	rx := p.previewCardR.Right() - 10
	p.closeBt.Bounds = gfx.Rect{X: rx - wClose, Y: y + 9, W: wClose, H: 24}
	rx -= wClose + linkGap
	p.restoreBt.Bounds = gfx.Rect{X: rx - wRestore, Y: y + 9, W: wRestore, H: 24}
	rx -= wRestore + linkGap
	p.pipBt.Bounds = gfx.Rect{X: rx - wPip, Y: y + 9, W: wPip, H: 24}

	const footH = float32(46)
	stageTop := y + 42
	stageH := max(80, bodyH-42-footH-6)
	p.previewStageR = gfx.Rect{X: rightX + 12, Y: stageTop, W: max(80, rightW-24), H: stageH}

	p.metaFootR = gfx.Rect{X: rightX + 12, Y: p.previewCardR.Bottom() - footH, W: max(80, rightW-24), H: footH}
	btnY := p.metaFootR.Y + 7
	p.restorePrimaryBt.Bounds = gfx.Rect{X: p.metaFootR.Right() - 114, Y: btnY, W: 114, H: 32}
	p.pipPrimaryBt.Bounds = gfx.Rect{X: p.restorePrimaryBt.Bounds.X - 118, Y: btnY, W: 110, H: 32}
}

func (p *trayPage) rowAt(y float32) int {
	if y < p.listViewR.Y || y > p.listViewR.Bottom() {
		return -1
	}
	rel := y - p.listViewR.Y + p.scroller.Offset() - 5
	if rel < 0 {
		return -1
	}
	idx := int(rel / (trayRowH + 4))
	if idx < 0 || idx >= len(p.items) {
		return -1
	}
	return idx
}

func (p *trayPage) handleEvent(ev host.Event, th *theme.Theme) (bool, bool) {
	now := time.Now()
	dirty := false
	win := p.ws.win

	if ev.Kind == host.EventKeyDown && !p.ws.search.Focused() {
		switch ev.VK {
		case 0x26: // Up
			if len(p.items) > 0 {
				p.setSel(p.sel-1, true)
				return true, true
			}
		case 0x28: // Down
			if len(p.items) > 0 {
				p.setSel(p.sel+1, true)
				return true, true
			}
		case 0x0D: // Enter
			if _, ok := p.current(); ok {
				p.restoreSelected()
				return true, true
			}
		case 0x2E: // Delete
			if _, ok := p.current(); ok {
				p.confirmCloseSelected()
				return true, true
			}
		}
	}

	if c, d := p.liveToggle.HandleEvent(win, ev, th); c {
		return true, true
	} else if d {
		dirty = true
	}

	if ev.Kind == host.EventMouseMove && p.liveToggleHitR.Contains(ev.X, ev.Y) {
		if win != nil {
			win.SetCursor(host.CursorHand)
		}
	}
	if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft && p.liveToggleHitR.Contains(ev.X, ev.Y) {
		next := !p.liveToggle.Checked
		p.liveToggle.SetChecked(next, th)
		if p.liveToggle.OnChange != nil {
			p.liveToggle.OnChange(next)
		}
		return true, true
	}

	for _, bt := range []*widget.Button{&p.restoreAllBt, &p.pipBt, &p.restoreBt, &p.closeBt, &p.restorePrimaryBt, &p.pipPrimaryBt} {
		if c, d := bt.HandleEvent(win, ev, th); c {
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
		cBar, dBar := p.scroller.HandlePointer(ptrKind, ev.Button == host.ButtonLeft, ev.X, ev.Y, p.listViewR, now, th.ReducedMotion, func(capOn bool) {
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
		if !ev.Horizontal && p.listViewR.Contains(ev.X, ev.Y) {
			p.scroller.OnWheel(ev.WheelDelta, host.WheelScrollLines(), now, th.ReducedMotion)
			return true, true
		}
	case host.EventMouseMove:
		r := -1
		if p.listViewR.Contains(ev.X, ev.Y) {
			r = p.rowAt(ev.Y)
		}
		if r >= 0 && win != nil {
			win.SetCursor(host.CursorHand)
		}
		if r != p.hot {
			p.hot = r
			dirty = true
		}
	case host.EventMouseLeave:
		if p.hot != -1 {
			p.hot = -1
			dirty = true
		}
		if p.scroller.SetBarHovered(false, now, th.ReducedMotion) {
			dirty = true
		}
	case host.EventMouseDown:
		if p.listViewR.Contains(ev.X, ev.Y) {
			if r := p.rowAt(ev.Y); r >= 0 {
				if ev.Button == host.ButtonLeft {
					p.setSel(r, true)
					return true, true
				}
				if ev.Button == host.ButtonRight {
					p.openRowContextMenu(r)
					return true, true
				}
			}
		}
	case host.EventMouseDoubleClick:
		if ev.Button == host.ButtonLeft && p.listViewR.Contains(ev.X, ev.Y) {
			if r := p.rowAt(ev.Y); r >= 0 {
				p.setSel(r, false)
				p.restoreSelected()
				return true, true
			}
		}
	}

	return false, dirty
}

func (p *trayPage) ensureIconBitmap(it traymin.WindowInfo) *com.ID2D1Bitmap1 {
	if it.IconRGBA == nil || p.ws.win == nil || p.ws.win.Surface() == nil {
		return nil
	}
	ep := host.Device().Epoch()
	if p.iconEpoch != ep {
		for id, bmp := range p.iconCache {
			com.Release(&bmp)
			delete(p.iconCache, id)
		}
		p.iconEpoch = ep
	}
	if bmp, ok := p.iconCache[it.ID]; ok {
		return bmp
	}
	b := it.IconRGBA.Bounds()
	bmp, err := p.ws.win.Surface().NewBitmapFromNRGBA(b.Dx(), b.Dy(), it.IconRGBA.Pix)
	if err != nil {
		return nil
	}
	p.iconCache[it.ID] = bmp
	return bmp
}

func (p *trayPage) ensureSnapBitmap(it traymin.WindowInfo) (*com.ID2D1Bitmap1, int, int) {
	if it.Snapshot == nil || p.ws.win == nil || p.ws.win.Surface() == nil {
		return nil, 0, 0
	}
	ep := host.Device().Epoch()
	if p.snapBmp != nil && p.snapID == it.ID && p.snapEpoch == ep {
		return p.snapBmp, p.snapW, p.snapH
	}
	com.Release(&p.snapBmp)
	b := it.Snapshot.Bounds()
	bmp, err := p.ws.win.Surface().NewBitmapFromNRGBA(b.Dx(), b.Dy(), it.Snapshot.Pix)
	if err != nil {
		return nil, 0, 0
	}
	p.snapBmp = bmp
	p.snapID = it.ID
	p.snapEpoch = ep
	p.snapW, p.snapH = b.Dx(), b.Dy()
	return p.snapBmp, p.snapW, p.snapH
}

func fitAspectRect(container gfx.Rect, srcW, srcH int) gfx.Rect {
	if srcW <= 0 || srcH <= 0 || container.W <= 2 || container.H <= 2 {
		return container
	}
	sw, sh := float32(srcW), float32(srcH)
	scale := min(container.W/sw, container.H/sh)
	dw := max(16, sw*scale)
	dh := max(16, sh*scale)
	return gfx.Rect{
		X: container.X + (container.W-dw)*0.5,
		Y: container.Y + (container.H-dh)*0.5,
		W: dw,
		H: dh,
	}
}

func (p *trayPage) draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	pal := th.Palette
	tr := i18n.Current()
	keep := false

	_, scrollAnim := p.scroller.Update(now)
	selY, selAnim := p.selBarY.Sample(now)
	if scrollAnim || selAnim {
		keep = true
	}

	// 1. Top sub-bar: inline Live-Preview toggle + mode explanation + Restore All
	if p.liveToggle.Draw(c, th, now) {
		keep = true
	}
	togLabel := "实时预览保活"
	togSub := "后台画面 60 FPS 实时刷新"
	if !p.liveToggle.Checked {
		togSub = "经典省电隐藏（静态快照）"
	}
	if tr.Lang == i18n.En {
		togLabel = "Live Preview"
		if p.liveToggle.Checked {
			togSub = "60 FPS DWM live stream"
		} else {
			togSub = "Power-saving SW_HIDE snapshot"
		}
	}
	c.DrawText(togLabel, gfx.Rect{X: p.liveToggleHitR.X, Y: p.subBarR.Y, W: 100, H: p.subBarR.H}, gfx.TextStyle{
		Family: th.FontSans, Size: 13, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter,
	}, pal.Ink)
	subX := p.liveToggleHitR.X + 94
	subW := max(40, p.restoreAllBt.Bounds.X-subX-12)
	if subW > 60 {
		c.DrawText("· "+togSub, gfx.Rect{X: subX, Y: p.subBarR.Y, W: subW, H: p.subBarR.H}, gfx.TextStyle{
			Family: th.FontSans, Size: 12, VAlign: gfx.VAlignCenter, Ellipsis: true,
		}, pal.Ink3)
	}
	if p.restoreAllBt.Draw(c, th, now) {
		keep = true
	}

	// 2. Left list card
	c.DrawFluentSurface(p.listCardR, theme.RadiusCard, pal.Layer, pal.Stroke, pal.Bevel, th.Dark)
	c.PushClip(p.listViewR)
	if len(p.items) == 0 {
		emptyTitle := "暂无已收纳的后台窗口"
		emptyDesc := "按 Win+Shift+Z 将当前活动窗口收纳到托盘\n单击托盘图标立即还原，或在此实时预览后台画面"
		if p.ws.opts.CurrentConfig != nil {
			if hk := strings.TrimSpace(p.ws.opts.CurrentConfig().Hotkeys.MinimizeToTray); hk != "" {
				emptyDesc = fmt.Sprintf("按 %s 将当前活动窗口收纳到托盘\n单击托盘图标立即还原，或在此实时预览后台画面", hk)
			}
		}
		if tr.Lang == i18n.En {
			emptyTitle = "No tray-minimized windows"
			emptyDesc = "Press Win+Shift+Z to hide the active window to tray.\nSingle-click its tray icon to restore anytime."
		}
		cy := p.listViewR.Y + p.listViewR.H*0.5 - 38
		iconR := gfx.Rect{X: p.listViewR.X + (p.listViewR.W-28)*0.5, Y: cy, W: 28, H: 28}
		icons.Draw(c, icons.WindowPin, iconR, pal.Ink3)
		c.DrawText(emptyTitle, gfx.Rect{X: p.listViewR.X + 16, Y: cy + 36, W: p.listViewR.W - 32, H: 22}, gfx.TextStyle{
			Family: th.FontSans, Size: 13.5, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter,
		}, pal.Ink2)
		c.DrawText(emptyDesc, gfx.Rect{X: p.listViewR.X + 16, Y: cy + 62, W: p.listViewR.W - 32, H: 46}, gfx.TextStyle{
			Family: th.FontSans, Size: 11.5, Align: gfx.AlignCenter, Wrap: true,
		}, pal.Ink3)
	} else {
		off := p.scroller.Offset()
		first := max(0, int((off-8)/(trayRowH+4)))
		last := min(len(p.items)-1, int((off+p.listViewR.H+8)/(trayRowH+4)))
		for i := first; i <= last; i++ {
			it := p.items[i]
			rowR := gfx.Rect{
				X: p.listViewR.X + 6,
				Y: p.listViewR.Y + 5 + float32(i)*(trayRowH+4) - off,
				W: p.listViewR.W - 14,
				H: trayRowH,
			}
			if i == p.sel {
				c.FillRoundedRect(rowR, 6, pal.SelectedBg)
			} else if i == p.hot {
				c.FillRoundedRect(rowR, 6, pal.Hover)
			}

			// App icon box
			iconBox := gfx.Rect{X: rowR.X + 12, Y: rowR.Y + (rowR.H-30)*0.5, W: 30, H: 30}
			if bmp := p.ensureIconBitmap(it); bmp != nil {
				c.DrawBitmapRounded(bmp, iconBox, 6, 1)
			} else {
				c.FillRoundedRect(iconBox, 6, pal.HoverStrong)
				icons.Draw(c, icons.WindowPin, iconBox.Inset(6, 6), pal.Ink2)
			}

			tx := iconBox.Right() + 10
			tw := max(40, rowR.Right()-tx-10)
			c.DrawText(it.Title, gfx.Rect{X: tx, Y: rowR.Y + 10, W: tw, H: 20}, gfx.TextStyle{
				Family: th.FontSans, Size: 13, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter, Ellipsis: true,
			}, pal.Ink)

			// Second line: process name + mode badge + hidden time
			badge := "实时"
			badgeCol := pal.Accent
			if it.Mode != traymin.ModeLiveKeep {
				badge = "经典"
				badgeCol = pal.Ink3
			}
			if tr.Lang == i18n.En {
				if it.Mode == traymin.ModeLiveKeep {
					badge = "Live"
				} else {
					badge = "Hidden"
				}
			}
			timeStr := it.HiddenAt.Format("15:04")
			meta := it.ProcessName
			if meta == "" {
				meta = "app"
			}
			badgeW := float32(36)
			c.DrawText(badge, gfx.Rect{X: tx, Y: rowR.Y + 34, W: badgeW, H: 18}, gfx.TextStyle{
				Family: th.FontSans, Size: 11, Weight: com.DWRITE_FONT_WEIGHT_SEMI_BOLD, VAlign: gfx.VAlignCenter,
			}, badgeCol)
			c.DrawText(meta+" · "+timeStr, gfx.Rect{X: tx + badgeW + 4, Y: rowR.Y + 34, W: max(20, tw-badgeW-4), H: 18}, gfx.TextStyle{
				Family: th.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter, Ellipsis: true,
			}, pal.Ink3)
		}

		// Fluent vertical selection pill
		if p.sel >= 0 && p.sel < len(p.items) {
			pillY := p.listViewR.Y + 5 + selY - off
			if pillY+24 >= p.listViewR.Y && pillY <= p.listViewR.Bottom() {
				c.FillRoundedRect(gfx.Rect{X: p.listViewR.X + 7, Y: pillY, W: 3, H: 36}, 1.5, pal.Accent)
			}
		}
		if thumb, ok := p.scroller.ThumbRect(p.listViewR); ok {
			op, _ := p.scroller.BarState()
			col := pal.ScrollThumb
			if thumb.W > 5 {
				col = pal.ScrollThumbHover
			}
			c.FillRoundedRect(thumb, thumb.W*0.5, col.MulAlpha(op))
		}
	}
	c.PopClip()

	// 3. Right live preview card
	c.DrawFluentSurface(p.previewCardR, theme.RadiusCard, pal.Layer, pal.Stroke, pal.Bevel, th.Dark)

	it, hasSel := p.current()
	if !hasSel {
		p.live.Hide()
		placeholder := "选择左侧已收纳的窗口以查看后台预览"
		if tr.Lang == i18n.En {
			placeholder = "Select a tray-minimized window to inspect its background preview"
		}
		c.DrawText(placeholder, p.previewCardR.Inset(24, 24), gfx.TextStyle{
			Family: th.FontSans, Size: 13, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Wrap: true,
		}, pal.Ink3)
		return keep
	}

	// Header title (clipped before action link buttons)
	titleW := max(60, p.pipBt.Bounds.X-p.previewHdrR.X-10)
	c.DrawText(it.Title, gfx.Rect{X: p.previewHdrR.X, Y: p.previewHdrR.Y, W: titleW, H: p.previewHdrR.H}, gfx.TextStyle{
		Family: th.FontSans, Size: 13.5, Weight: com.DWRITE_FONT_WEIGHT_SEMI_BOLD, VAlign: gfx.VAlignCenter, Ellipsis: true,
	}, pal.Ink)

	for _, bt := range []*widget.Button{&p.pipBt, &p.restoreBt, &p.closeBt} {
		if bt.Draw(c, th, now) {
			keep = true
		}
	}

	// Stage background
	stageBg := pal.Control
	if th.Dark {
		stageBg = gfx.RGBA(14, 16, 20, 220)
	}
	c.FillRoundedRect(p.previewStageR, 8, stageBg)
	c.StrokeRoundedRect(p.previewStageR, 8, pal.Stroke, 1)

	innerStage := p.previewStageR.Inset(10, 10)
	canRenderLive := it.Mode == traymin.ModeLiveKeep &&
		p.ws.win != nil &&
		p.ws.win.Visible() &&
		!p.ws.win.Minimized() &&
		!p.ws.confirm.Active() &&
		p.ws.page == PageTrayWindows

	liveDrawn := false
	if canRenderLive {
		srcW, srcH, okSize := p.live.SourceSize()
		if !okSize || srcW <= 0 || srcH <= 0 {
			srcW, srcH = it.OrigWidth, it.OrigHeight
		}
		fitR := fitAspectRect(innerStage, srcW, srcH)
		scale := float32(p.ws.win.DPI()) / 96.0
		if scale <= 0 {
			scale = 1
		}
		l := int32(math.Round(float64(fitR.X * scale)))
		t := int32(math.Round(float64(fitR.Y * scale)))
		r := int32(math.Round(float64(fitR.Right() * scale)))
		b := int32(math.Round(float64(fitR.Bottom() * scale)))
		if p.live.Update(p.ws.win.HWND(), it.HWND, l, t, r, b, true) {
			liveDrawn = true
			// Re-check source size right after first bind so next frame fits exact DWM dimensions.
			if nw, nh, ok2 := p.live.SourceSize(); ok2 && (nw != srcW || nh != srcH) && nw > 0 && nh > 0 {
				fit2 := fitAspectRect(innerStage, nw, nh)
				l2 := int32(math.Round(float64(fit2.X * scale)))
				t2 := int32(math.Round(float64(fit2.Y * scale)))
				r2 := int32(math.Round(float64(fit2.Right() * scale)))
				b2 := int32(math.Round(float64(fit2.Bottom() * scale)))
				p.live.Update(p.ws.win.HWND(), it.HWND, l2, t2, r2, b2, true)
			}
		}
	} else {
		p.live.Hide()
	}

	if !liveDrawn {
		// Static pre-hide snapshot fallback (used in Classic SW_HIDE mode or while modal confirm is open)
		snapArea := innerStage
		if it.Mode == traymin.ModeClassicSWHide {
			snapArea.H = max(40, innerStage.H-24)
		}
		if bmp, sw, sh := p.ensureSnapBitmap(it); bmp != nil && sw > 0 && sh > 0 {
			fitR := fitAspectRect(snapArea, sw, sh)
			c.DrawBitmapRounded(bmp, fitR, 6, 1)
			c.StrokeRoundedRect(fitR, 6, pal.StrokeStrong, 1)
		} else {
			noPrev := "该窗口无法捕获预览画面（可点击下方「还原并聚焦」查看）"
			if tr.Lang == i18n.En {
				noPrev = "Preview unavailable for this window. Click Restore to view."
			}
			c.DrawText(noPrev, snapArea, gfx.TextStyle{
				Family: th.FontSans, Size: 12.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Wrap: true,
			}, pal.Ink3)
		}
		if it.Mode == traymin.ModeClassicSWHide {
			classicNote := "经典省电隐藏模式（显示收纳前快照）· 开启上方「实时预览保活」可实时刷新画面"
			if tr.Lang == i18n.En {
				classicNote = "Classic SW_HIDE mode (static snapshot) · Enable Live Preview above for 60 FPS stream"
			}
			c.DrawText(classicNote, gfx.Rect{X: innerStage.X, Y: innerStage.Bottom() - 20, W: innerStage.W, H: 20}, gfx.TextStyle{
				Family: th.FontSans, Size: 11, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Ellipsis: true,
			}, pal.Ink3)
		}
	}

	// Footer metadata + primary buttons
	modeTag := it.Mode.Label()
	metaLine := fmt.Sprintf("%s · %d×%d · %s · %s 收纳", it.ProcessName, it.OrigWidth, it.OrigHeight, modeTag, it.HiddenAt.Format("15:04"))
	metaW := max(40, p.pipPrimaryBt.Bounds.X-p.metaFootR.X-10)
	c.DrawText(metaLine, gfx.Rect{X: p.metaFootR.X, Y: p.metaFootR.Y, W: metaW, H: p.metaFootR.H}, gfx.TextStyle{
		Family: th.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter, Ellipsis: true,
	}, pal.Ink2)

	for _, bt := range []*widget.Button{&p.pipPrimaryBt, &p.restorePrimaryBt} {
		if bt.Draw(c, th, now) {
			keep = true
		}
	}
	return keep
}
