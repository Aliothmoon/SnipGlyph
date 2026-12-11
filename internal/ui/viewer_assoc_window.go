//go:build windows

package ui

import (
	"image"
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
)

// ViewerAssocFormat is how Windows opens one image format.
type ViewerAssocFormat struct {
	Ext        string // ".png"
	Associated bool   // SnipGlyph is registered for it ("Open with" and Default apps offer it)
	IsDefault  bool   // SnipGlyph is what opens it now
	DefaultApp string // the program that opens it now; "" when there is none
}

const (
	assocWinW    = 560
	assocWinH    = 620
	assocRowH    = float32(44)
	assocHeaderH = float32(32)
)

// viewerAssocWindow lists the image formats SnipGlyph can open, which program opens each
// now, and lets the user register SnipGlyph per format. Windows keeps the choice of the
// default program to its own Default apps settings, which the window links to.
type viewerAssocWindow struct {
	ws  *Workspace
	win *host.Window
	tb  *widget.TitleBar
	tip widget.Tooltip

	rows     []*assocRow
	loading  bool
	loadSeq  uint64
	errText  string
	scroller motion.SmoothScroller
	listR    gfx.Rect // the scrolling rows, below the column header

	allOnBt  widget.Button
	allOffBt widget.Button
	sysBt    widget.Button
	doneBt   widget.Button
}

type assocRow struct {
	f   ViewerAssocFormat
	tog *widget.Toggle
}

// openViewerAssoc shows the association manager, or brings it forward when it is open.
func (ws *Workspace) openViewerAssoc() {
	if a := ws.assocWin; a != nil && a.win != nil && !a.win.Closed() {
		a.win.Activate()
		a.reload()
		return
	}
	a := &viewerAssocWindow{ws: ws}
	if err := a.open(); err != nil {
		if ws.opts.OnToast != nil {
			ws.opts.OnToast(i18n.Tr("无法打开文件关联窗口"))
		}
		return
	}
	ws.assocWin = a
}

func (a *viewerAssocWindow) open() error {
	th := theme.Current()
	a.tb = widget.NewTitleBar(i18n.Tr("看图器文件关联"), icons.Image)
	a.tb.Tip = &a.tip
	a.tb.OnClose = a.close
	a.tip.OnWake = a.invalidate
	a.allOnBt = widget.Button{Kind: widget.ButtonStandard, Icon: icons.Check, IconSize: 13, Text: i18n.Tr("全部关联"),
		Tooltip: i18n.Tr("把 SnipGlyph 登记为所有格式的可选打开方式"), OnClick: func() { a.setAll(true) }}
	a.allOffBt = widget.Button{Kind: widget.ButtonStandard, Text: i18n.Tr("全部取消"),
		Tooltip: i18n.Tr("从所有格式移除 SnipGlyph"), OnClick: func() { a.setAll(false) }}
	a.sysBt = widget.Button{Kind: widget.ButtonPrimary, Icon: icons.Settings, IconSize: 13, Text: i18n.Tr("在系统中设为默认"),
		Tooltip: i18n.Tr("打开 Windows 默认应用，把已关联的格式改为用 SnipGlyph 打开"), OnClick: a.openSystemSettings}
	a.doneBt = widget.Button{Kind: widget.ButtonStandard, Text: i18n.Tr("完成"), OnClick: a.close}

	cfg := host.WindowConfig{
		Title:        i18n.Tr("看图器文件关联"),
		WidthDIP:     assocWinW,
		HeightDIP:    assocWinH,
		MinWidthDIP:  480,
		MinHeightDIP: 420,
		Resizable:    true,
		Frameless:    true,
		OwnedHidden:  true,
		Backdrop:     th.HostBackdrop,
		Dark:         th.Dark,
		Round:        host.RoundDefault,
		OnHitTest:    func(x, y float32) host.HitResult { return a.tb.HitTest(x, y) },
		OnEvent:      a.handleEvent,
		OnRender:     a.render,
		OnDestroy: func() {
			if a.ws.assocWin == a {
				a.ws.assocWin = nil
			}
		},
	}
	// Centered over the main window.
	if hw := a.ws.win; hw != nil && !hw.Closed() {
		if b := hw.BoundsPx(); !b.Empty() {
			dpi := max(96, hw.DPI())
			w, h := assocWinW*dpi/96, assocWinH*dpi/96
			cx, cy := (b.Min.X+b.Max.X)/2, (b.Min.Y+b.Max.Y)/2
			cfg.BoundsPx = image.Rect(cx-w/2, cy-h/2, cx-w/2+w, cy-h/2+h)
		}
	}
	win, err := host.NewWindow(cfg)
	if err != nil {
		return err
	}
	a.win = win
	a.reload()
	win.FadeShow(true, th.ReducedMotion)
	return nil
}

func (a *viewerAssocWindow) invalidate() {
	if a.win != nil && !a.win.Closed() {
		a.win.Invalidate()
	}
}

func (a *viewerAssocWindow) close() {
	if a.win != nil && !a.win.Closed() {
		a.win.FadeClose(theme.Current().ReducedMotion, nil)
	}
}

// reload asks Windows again how each format opens, off the UI thread.
func (a *viewerAssocWindow) reload() {
	query := a.ws.opts.ViewerAssocFormats
	if query == nil {
		return
	}
	a.loading = true
	a.loadSeq++
	seq := a.loadSeq
	go func() {
		formats := query()
		Post(func() {
			if a.loadSeq != seq || a.win == nil || a.win.Closed() {
				return
			}
			a.loading = false
			a.setFormats(formats)
			if a.ws.setP != nil {
				a.ws.setP.refreshViewerAssoc()
				a.ws.invalidate()
			}
			a.invalidate()
		})
	}()
	a.invalidate()
}

func (a *viewerAssocWindow) setFormats(formats []ViewerAssocFormat) {
	th := theme.Current()
	old := map[string]*assocRow{}
	for _, r := range a.rows {
		old[r.f.Ext] = r
	}
	a.rows = a.rows[:0]
	for _, f := range formats {
		r := old[f.Ext]
		if r == nil {
			r = &assocRow{tog: widget.NewToggle(f.Associated)}
		} else {
			r.tog.SetChecked(f.Associated, th)
		}
		r.f = f
		ext := f.Ext
		r.tog.OnChange = func(on bool) { a.set([]string{ext}, on) }
		a.rows = append(a.rows, r)
	}
}

// set registers SnipGlyph for the formats, or takes it off them, then reloads.
func (a *viewerAssocWindow) set(exts []string, on bool) {
	apply := a.ws.opts.OnSetViewerAssociations
	if apply == nil || len(exts) == 0 {
		return
	}
	a.errText = ""
	go func() {
		err := apply(exts, on)
		Post(func() {
			if a.win == nil || a.win.Closed() {
				return
			}
			if err != nil {
				a.errText = i18n.Tr("修改关联失败：") + err.Error()
			}
			a.reload()
		})
	}()
}

func (a *viewerAssocWindow) setAll(on bool) {
	th := theme.Current()
	var exts []string
	for _, r := range a.rows {
		if r.f.Associated != on {
			exts = append(exts, r.f.Ext)
			r.tog.SetChecked(on, th)
		}
	}
	a.set(exts, on)
	a.invalidate()
}

func (a *viewerAssocWindow) openSystemSettings() {
	if f := a.ws.opts.OnOpenDefaultApps; f != nil {
		if err := f(); err != nil {
			a.errText = i18n.Tr("无法打开系统默认应用设置：") + err.Error()
			a.invalidate()
		}
	}
}

// counts reports how many formats SnipGlyph is registered for and how many it opens now.
func (a *viewerAssocWindow) counts() (associated, defaults int) {
	for _, r := range a.rows {
		if r.f.Associated {
			associated++
		}
		if r.f.IsDefault {
			defaults++
		}
	}
	return
}

func (a *viewerAssocWindow) buttons() []*widget.Button {
	return []*widget.Button{&a.allOnBt, &a.allOffBt, &a.sysBt, &a.doneBt}
}

// layout places everything for a w x h window and the rows at the current scroll offset.
func (a *viewerAssocWindow) layout(w, h float32) (intro, card, header gfx.Rect) {
	a.tb.Layout(w, a.win.Maximized())
	const pad = float32(20)
	y := a.tb.Height + 4
	intro = gfx.Rect{X: pad, Y: y, W: w - pad*2, H: 40}
	y = intro.Bottom() + 10

	a.allOnBt.Bounds = gfx.Rect{X: pad, Y: y, W: uiBtnWidth(&a.allOnBt), H: 32}
	a.allOffBt.Bounds = gfx.Rect{X: a.allOnBt.Bounds.Right() + 8, Y: y, W: uiBtnWidth(&a.allOffBt), H: 32}
	sw := uiBtnWidth(&a.sysBt)
	a.sysBt.Bounds = gfx.Rect{X: w - pad - sw, Y: y, W: sw, H: 32}
	y += 32 + 12

	footY := h - 52
	a.doneBt.Bounds = gfx.Rect{X: w - pad - 88, Y: footY + 10, W: 88, H: 32}

	card = gfx.Rect{X: pad, Y: y, W: w - pad*2, H: max(120, footY-y)}
	header = gfx.Rect{X: card.X, Y: card.Y, W: card.W, H: assocHeaderH}
	a.listR = gfx.Rect{X: card.X + 1, Y: header.Bottom(), W: card.W - 2, H: max(0, card.H-assocHeaderH-2)}
	a.scroller.SetBounds(float32(len(a.rows))*assocRowH, a.listR.H)
	return
}

// assocColumns splits a row into the format, current-default and toggle columns.
func assocColumns(r gfx.Rect) (fmtR, appR, togR gfx.Rect) {
	cr := motion.ContentRect(r)
	togW := float32(96)
	fmtW := max(120, cr.W*0.34)
	fmtR = gfx.Rect{X: cr.X + 14, Y: r.Y, W: fmtW - 14, H: r.H}
	togR = gfx.Rect{X: cr.Right() - togW, Y: r.Y, W: togW - 14, H: r.H}
	appR = gfx.Rect{X: fmtR.Right() + 8, Y: r.Y, W: max(40, togR.X-8-fmtR.Right()-8), H: r.H}
	return
}

func (a *viewerAssocWindow) render(c *gfx.Canvas, now time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	w, h := c.Width(), c.Height()
	intro, card, header := a.layout(w, h)
	off, anim := a.scroller.Update(now)
	if !a.win.Transparent() {
		c.FillRect(c.Bounds(), pal.WindowBg)
	}
	if a.tb.Draw(c, th, now) {
		anim = true
	}

	introSt := gfx.TextStyle{Family: th.FontSans, Size: 12, Wrap: true, LineSpacing: 12 * theme.LineHeight}
	c.DrawText(i18n.Tr("开启的格式会把 SnipGlyph 登记为可选的打开方式。Windows 只允许在系统设置里更改默认应用：点「在系统中设为默认」，再把对应格式改为 SnipGlyph。"),
		intro, introSt, pal.Ink2)

	for _, b := range a.buttons() {
		if b.Draw(c, th, now) {
			anim = true
		}
	}

	// Card with column header.
	c.DrawFluentSurface(card, theme.RadiusCard, pal.Layer, pal.Stroke, pal.Bevel, th.Dark)
	hdrSt := gfx.TextStyle{Family: th.FontSans, Size: 11.5, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter, Ellipsis: true}
	fR, aR, tR := assocColumns(header)
	c.DrawText(i18n.Tr("格式"), fR, hdrSt, pal.Ink2)
	c.DrawText(i18n.Tr("当前默认打开方式"), aR, hdrSt, pal.Ink2)
	togHdr := hdrSt
	togHdr.Align = gfx.AlignTrailing
	c.DrawText(i18n.Tr("关联"), tR, togHdr, pal.Ink2)
	c.Line(card.X+1, header.Bottom(), card.Right()-1, header.Bottom(), pal.Stroke, 1, false)

	c.PushClip(a.listR)
	switch {
	case a.loading && len(a.rows) == 0:
		c.DrawText(i18n.Tr("正在读取系统关联…"), a.listR, gfx.TextStyle{Family: th.FontSans, Size: 12.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.Ink3)
	default:
		badgeSt := gfx.TextStyle{Family: th.FontSans, Size: 11, Weight: com.DWRITE_FONT_WEIGHT_SEMI_BOLD, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}
		extSt := gfx.TextStyle{Family: th.FontMono, Size: 11.5, VAlign: gfx.VAlignCenter}
		appSt := gfx.TextStyle{Family: th.FontSans, Size: 12.5, VAlign: gfx.VAlignCenter, Ellipsis: true}
		for i, r := range a.rows {
			rr := gfx.Rect{X: a.listR.X, Y: a.listR.Y + float32(i)*assocRowH - off, W: a.listR.W, H: assocRowH}
			if rr.Bottom() < a.listR.Y || rr.Y > a.listR.Bottom() {
				r.tog.Bounds = gfx.Rect{}
				continue
			}
			if i > 0 {
				c.Line(rr.X+12, rr.Y, motion.ContentRect(rr).Right()-12, rr.Y, pal.Stroke.MulAlpha(0.6), 1, false)
			}
			fR, aR, tR := assocColumns(rr)
			label := strings.ToUpper(strings.TrimPrefix(r.f.Ext, "."))
			bw, _ := c.Device().MeasureText(label, badgeSt, 120, 20)
			badge := gfx.Rect{X: fR.X, Y: rr.Y + (assocRowH-22)*0.5, W: max(44, bw+14), H: 22}
			c.FillRoundedRect(badge, 5, pal.Accent.WithAlpha(0.14))
			c.DrawText(label, badge, badgeSt, pal.Accent)
			c.DrawText(r.f.Ext, gfx.Rect{X: badge.Right() + 10, Y: rr.Y, W: max(10, fR.Right()-badge.Right()-10), H: rr.H}, extSt, pal.Ink3)

			app, col := r.f.DefaultApp, pal.Ink
			if app == "" {
				app, col = i18n.Tr("未设置"), pal.Ink3
			}
			if r.f.IsDefault {
				icons.Draw(c, icons.Check, gfx.Rect{X: aR.X, Y: rr.Y + (assocRowH-14)*0.5, W: 14, H: 14}, pal.Success)
				aR.X += 20
				aR.W -= 20
				col = pal.Success
			}
			c.DrawText(app, aR, appSt, col)

			r.tog.Bounds = gfx.Rect{X: tR.Right() - 40, Y: rr.Y + (assocRowH-20)*0.5, W: 40, H: 20}
			if r.tog.Draw(c, th, now) {
				anim = true
			}
		}
	}
	c.PopClip()
	if thumb, ok := a.scroller.ThumbRect(a.listR); ok {
		if op, _ := a.scroller.BarState(); op > 0.01 {
			c.FillRoundedRect(thumb, thumb.W*0.5, pal.ScrollThumb.MulAlpha(op))
		}
	}

	// Footer: what is associated now, or the last error.
	assoc, defs := a.counts()
	foot := i18n.Trf("已关联 %d 种格式 · %d 种默认用 SnipGlyph 打开", assoc, defs)
	footCol := pal.Ink2
	if a.errText != "" {
		foot, footCol = a.errText, pal.Danger
	}
	c.DrawText(foot, gfx.Rect{X: card.X + 2, Y: a.doneBt.Bounds.Y, W: max(40, a.doneBt.Bounds.X-12-card.X), H: a.doneBt.Bounds.H},
		gfx.TextStyle{Family: th.FontSans, Size: 12, VAlign: gfx.VAlignCenter, Ellipsis: true}, footCol)

	if a.tip.Draw(c, th, now) {
		anim = true
	}
	return anim
}

func (a *viewerAssocWindow) handleEvent(ev host.Event) {
	th := theme.Current()
	now := time.Now()
	switch ev.Kind {
	case host.EventActivate:
		a.reload() // back from the system settings: show what changed there
		return
	case host.EventResize, host.EventDPIChange:
		a.invalidate()
		return
	case host.EventKeyDown:
		if ev.VK == 0x1B { // Esc
			a.close()
		}
		return
	case host.EventMouseWheel:
		if a.listR.Contains(ev.X, ev.Y) {
			a.scroller.OnWheel(ev.WheelDelta, host.WheelScrollLines(), now, th.ReducedMotion)
			a.invalidate()
		}
		return
	}
	if c, d := a.tb.HandleEvent(a.win, ev, th); c || d {
		if d {
			a.invalidate()
		}
		if c {
			return
		}
	}
	var kind uint8
	switch ev.Kind {
	case host.EventMouseMove:
		kind = 1
	case host.EventMouseLeave:
		kind = 2
	case host.EventMouseDown:
		kind = 3
	case host.EventMouseUp:
		kind = 4
	}
	if kind != 0 {
		if c, d := a.scroller.HandlePointer(kind, ev.Button == host.ButtonLeft, ev.X, ev.Y, a.listR, now, th.ReducedMotion, func(capOn bool) {
			if capOn {
				a.win.SetCapture()
			} else {
				a.win.ReleaseCapture()
			}
		}); c || d {
			a.invalidate()
			if c {
				return
			}
		}
	}
	if c, _ := widget.HandleButtons(a.win, ev, th, a.buttons(), &a.tip, now); c {
		a.invalidate()
		return
	}
	inList := a.listR.Contains(ev.X, ev.Y)
	for _, r := range a.rows {
		if r.tog.Bounds.Empty() {
			continue
		}
		if !inList && ev.Kind != host.EventMouseLeave && ev.Kind != host.EventMouseUp {
			continue
		}
		if c, d := r.tog.HandleEvent(a.win, ev, th); c || d {
			if d {
				a.invalidate()
			}
			if c {
				return
			}
		}
	}
}
