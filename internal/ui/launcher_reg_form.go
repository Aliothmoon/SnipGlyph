//go:build windows

package ui

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/tailscale/win"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/launcher"
	"SnipGlyph/internal/save"
)

func (l *Launcher) initRegFormWidgets() {
	clearErr := func(string) {
		if l.regErr != "" {
			l.regErr = ""
		}
	}
	l.regNameEd = text.New(text.Config{
		Placeholder: i18n.Tr("名称"),
		FontSize:    13,
		OnChange:    clearErr,
		OnSubmit:    func(string) { l.submitRegForm() },
		OnEscape:    func() { l.closeRegForm() },
	})
	l.regKwEd = text.New(text.Config{
		Placeholder: i18n.Tr("用空格或逗号分隔，支持拼音"),
		FontSize:    13,
		OnChange:    clearErr,
		OnSubmit:    func(string) { l.submitRegForm() },
		OnEscape:    func() { l.closeRegForm() },
	})
	l.regTargetEd = text.New(text.Config{
		Placeholder: i18n.Tr("支持直接拖入文件，用 {query} 代表搜索词"),
		FontSize:    13,
		OnChange: func(s string) {
			clearErr(s)
			t := strings.TrimSpace(s)
			if t == "" || launcher.IsURLLikeTarget(t) {
				l.regIconPath = ""
			} else {
				l.regIconPath = t
			}
		},
		OnSubmit: func(string) { l.submitRegForm() },
		OnEscape: func() { l.closeRegForm() },
	})
	l.regArgsEd = text.New(text.Config{
		Placeholder: i18n.Tr("选填，例如 --incognito"),
		FontSize:    13,
		OnChange:    clearErr,
		OnSubmit:    func(string) { l.submitRegForm() },
		OnEscape:    func() { l.closeRegForm() },
	})

	l.regBrowseBt = widget.Button{
		Kind: widget.ButtonStandard,
		Text: i18n.Tr("浏览…"),
		OnClick: func() {
			if l.suppressHide {
				return
			}
			l.suppressHide = true
			title := i18n.Tr("选择目标程序或文件")
			filterName := i18n.Tr("所有文件 (*.*)")
			go func() {
				p, ok, _ := save.ShowOpenFileDialog("", title, filterName, "*.*")
				Post(func() {
					if l.disposed {
						return
					}
					l.suppressHide = false
					if l.win != nil && l.win.Visible() {
						l.win.Activate()
						host.ForceForeground(l.win.HWND())
					}
					if ok && p != "" && l.regOpen {
						l.regTargetEd.SetText(p)
						l.regIconPath = p
						if strings.TrimSpace(l.regNameEd.Text()) == "" {
							base := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
							if base != "" {
								l.regNameEd.SetText(base)
							}
						}
						l.regErr = ""
						if l.win != nil {
							l.win.Invalidate()
						}
					}
				})
			}()
		},
	}
	l.regSaveBt = widget.Button{
		Kind:    widget.ButtonPrimary,
		Text:    i18n.Tr("保存注册"),
		OnClick: func() { l.submitRegForm() },
	}
	l.regCancelBt = widget.Button{
		Kind:    widget.ButtonStandard,
		Text:    i18n.Tr("取消"),
		OnClick: func() { l.closeRegForm() },
	}
	l.regDeleteBt = widget.Button{
		Kind: widget.ButtonDanger,
		Text: i18n.Tr("删除"),
		OnClick: func() {
			if l.regEditID == "" || l.opts.OnDeleteShortcut == nil {
				return
			}
			id := l.regEditID
			if err := l.opts.OnDeleteShortcut(id); err != nil {
				l.regErr = err.Error()
				if l.win != nil {
					l.win.Invalidate()
				}
				return
			}
			l.closeRegForm()
			l.runQuery(l.ed.Text())
		},
	}
}

func (l *Launcher) regEditors() []*text.Editor {
	return []*text.Editor{l.regNameEd, l.regKwEd, l.regTargetEd, l.regArgsEd}
}

func (l *Launcher) openRegForm(draft *launcher.ShortcutDraft) {
	if draft == nil {
		draft = &launcher.ShortcutDraft{}
	}
	l.regOpen = true
	l.regEditID = draft.ID
	l.regWorkDir = draft.WorkDir
	l.regIconPath = draft.IconPath
	l.regErr = ""
	l.regNameEd.SetText(draft.Name)
	l.regKwEd.SetText(draft.Keywords)
	l.regTargetEd.SetText(draft.Target)
	l.regArgsEd.SetText(draft.Args)

	// Refresh localized labels on form controls
	l.regNameEd.SetPlaceholder(i18n.Tr("名称"))
	l.regKwEd.SetPlaceholder(i18n.Tr("用空格或逗号分隔，支持拼音"))
	l.regTargetEd.SetPlaceholder(i18n.Tr("支持直接拖入文件，用 {query} 代表搜索词"))
	l.regArgsEd.SetPlaceholder(i18n.Tr("选填，例如 --incognito"))
	l.regBrowseBt.Text = i18n.Tr("浏览…")
	l.regSaveBt.Text = i18n.Tr("保存注册")
	l.regCancelBt.Text = i18n.Tr("取消")
	l.regDeleteBt.Text = i18n.Tr("删除")

	l.repositionAndSize()
	if l.win != nil {
		rm := theme.Current().ReducedMotion
		l.ed.Focus(l.win, false, rm)
		for _, ed := range l.regEditors() {
			ed.Focus(l.win, false, rm)
		}
		// Focus Keywords directly if Name & Target were pre-filled (e.g. from drag-drop or Tab menu!)
		if draft.Name != "" && draft.Target != "" && draft.Keywords == "" {
			l.regKwEd.Focus(l.win, true, rm)
		} else {
			l.regNameEd.Focus(l.win, true, rm)
		}
		l.win.Invalidate()
	}
}

func (l *Launcher) closeRegForm() {
	if !l.regOpen {
		return
	}
	l.regOpen = false
	l.regErr = ""
	if l.win != nil {
		rm := theme.Current().ReducedMotion
		for _, ed := range l.regEditors() {
			ed.Focus(l.win, false, rm)
		}
		l.ed.Focus(l.win, true, rm)
	}
	l.repositionAndSize()
	if l.win != nil {
		l.win.Invalidate()
	}
}

func (l *Launcher) submitRegForm() {
	name := strings.TrimSpace(l.regNameEd.Text())
	target := strings.TrimSpace(l.regTargetEd.Text())
	if name == "" || target == "" {
		l.regErr = i18n.Tr("请输入名称和目标路径/网址")
		if l.win != nil {
			l.win.Invalidate()
		}
		return
	}
	sc := launcher.CustomShortcut{
		ID:       l.regEditID,
		Name:     name,
		Keywords: launcher.ParseKeywords(l.regKwEd.Text()),
		Target:   target,
		Args:     strings.TrimSpace(l.regArgsEd.Text()),
		WorkDir:  l.regWorkDir,
		IconPath: l.regIconPath,
	}
	if l.opts.OnSaveShortcut != nil {
		if err := l.opts.OnSaveShortcut(sc); err != nil {
			l.regErr = err.Error()
			if l.win != nil {
				l.win.Invalidate()
			}
			return
		}
	}
	l.closeRegForm()
	l.runQuery(l.ed.Text())
}

func (l *Launcher) handleRegFormEvent(ev host.Event, th *theme.Theme) {
	rm := th.ReducedMotion
	eds := l.regEditors()

	switch ev.Kind {
	case host.EventKeyDown:
		anyIME := false
		for _, ed := range eds {
			if ed.IMEComposing() {
				anyIME = true
				break
			}
		}
		if !anyIME {
			if ev.VK == win.VK_ESCAPE {
				l.closeRegForm()
				return
			}
			if ev.VK == win.VK_RETURN && ev.Mods.Ctrl {
				l.submitRegForm()
				return
			}
			if ev.VK == win.VK_TAB {
				cur := 0
				for i, ed := range eds {
					if ed.Focused() {
						cur = i
						break
					}
				}
				eds[cur].Focus(l.win, false, rm)
				delta := 1
				if ev.Mods.Shift {
					delta = -1
				}
				next := (cur + delta + len(eds)) % len(eds)
				eds[next].Focus(l.win, true, rm)
				eds[next].SelectAll()
				l.win.Invalidate()
				return
			}
		}
		for _, ed := range eds {
			if ed.Focused() {
				if _, dirty := ed.HandleEvent(l.win, ev, th); dirty {
					l.win.Invalidate()
				}
				return
			}
		}
		return

	case host.EventChar, host.EventIMEStart, host.EventIMEUpdate, host.EventIMECommit, host.EventIMEEnd:
		for _, ed := range eds {
			if ed.Focused() {
				if _, dirty := ed.HandleEvent(l.win, ev, th); dirty {
					l.win.Invalidate()
				}
				return
			}
		}
		return
	}

	if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft {
		for _, ed := range eds {
			if !ed.Bounds().Contains(ev.X, ev.Y) {
				ed.Focus(l.win, false, rm)
			}
		}
	}

	dirty := false
	bts := []*widget.Button{&l.regBrowseBt, &l.regSaveBt, &l.regCancelBt}
	if l.regEditID != "" {
		bts = append(bts, &l.regDeleteBt)
	}
	for _, bt := range bts {
		c, d := bt.HandleEvent(l.win, ev, th)
		if d {
			dirty = true
		}
		if c {
			if dirty || ev.Kind == host.EventMouseDown || ev.Kind == host.EventMouseUp {
				l.win.Invalidate()
			}
			return
		}
	}
	for _, ed := range eds {
		c, d := ed.HandleEvent(l.win, ev, th)
		if d {
			dirty = true
		}
		if c {
			if dirty || ev.Kind == host.EventMouseDown || ev.Kind == host.EventMouseUp {
				l.win.Invalidate()
			}
			return
		}
	}
	if dirty {
		l.win.Invalidate()
	}
}

func (l *Launcher) drawRegHeader(c *gfx.Canvas, th *theme.Theme, w float32) {
	pal := th.Palette
	title := i18n.Tr("注册快捷启动项")
	if l.regEditID != "" {
		title = i18n.Tr("编辑快捷启动项")
	}
	icons.Draw(c, icons.Sparkles, gfx.Rect{X: 18, Y: 18, W: 20, H: 20}, pal.Accent)
	c.DrawText(title, gfx.Rect{X: 46, Y: 0, W: w - 80, H: launcherSearchBarH}, gfx.TextStyle{
		Family: th.FontSans,
		Size:   15.5,
		Weight: 500,
		VAlign: gfx.VAlignCenter,
	}, pal.Ink)
}

func (l *Launcher) drawRegFormBody(c *gfx.Canvas, th *theme.Theme, r gfx.Rect, now time.Time) bool {
	pal := th.Palette
	keep := false

	padX := float32(20)
	fw := r.W - padX*2
	y := r.Y + 14

	drawFieldLabel := func(lbl string) {
		c.DrawText(lbl, gfx.Rect{X: padX, Y: y, W: fw, H: 18}, gfx.TextStyle{
			Family: th.FontSans, Size: 12, Weight: 500, VAlign: gfx.VAlignCenter,
		}, pal.Ink2)
		y += 22
	}

	// 1. Name
	drawFieldLabel(i18n.Tr("名称"))
	l.regNameEd.SetBounds(gfx.Rect{X: padX, Y: y, W: fw, H: 34})
	if l.regNameEd.Draw(c, th, now) {
		keep = true
	}
	y += 44

	// 2. Keywords
	drawFieldLabel(i18n.Tr("触发关键字"))
	l.regKwEd.SetBounds(gfx.Rect{X: padX, Y: y, W: fw, H: 34})
	if l.regKwEd.Draw(c, th, now) {
		keep = true
	}
	y += 44

	// 3. Target + Browse button
	drawFieldLabel(i18n.Tr("目标程序、文件夹或网址"))
	browseW := float32(82)
	l.regTargetEd.SetBounds(gfx.Rect{X: padX, Y: y, W: fw - browseW - 8, H: 34})
	l.regBrowseBt.Bounds = gfx.Rect{X: padX + fw - browseW, Y: y, W: browseW, H: 34}
	if l.regTargetEd.Draw(c, th, now) {
		keep = true
	}
	if l.regBrowseBt.Draw(c, th, now) {
		keep = true
	}
	y += 44

	// 4. Optional args
	drawFieldLabel(i18n.Tr("附加参数（可选）"))
	l.regArgsEd.SetBounds(gfx.Rect{X: padX, Y: y, W: fw, H: 34})
	if l.regArgsEd.Draw(c, th, now) {
		keep = true
	}
	y += 44

	// Validation error message (if any)
	if l.regErr != "" {
		c.DrawText(l.regErr, gfx.Rect{X: padX, Y: y, W: fw, H: 20}, gfx.TextStyle{
			Family: th.FontSans, Size: 12, VAlign: gfx.VAlignCenter, Ellipsis: true,
		}, pal.Danger)
	}

	// Action buttons row
	btnY := r.Bottom() - 46
	l.regSaveBt.Bounds = gfx.Rect{X: padX + fw - 112, Y: btnY, W: 112, H: 32}
	l.regCancelBt.Bounds = gfx.Rect{X: l.regSaveBt.Bounds.X - 88, Y: btnY, W: 80, H: 32}
	if l.regEditID != "" {
		l.regDeleteBt.Bounds = gfx.Rect{X: padX, Y: btnY, W: 80, H: 32}
		if l.regDeleteBt.Draw(c, th, now) {
			keep = true
		}
	} else {
		l.regDeleteBt.Bounds = gfx.Rect{}
	}
	if l.regCancelBt.Draw(c, th, now) {
		keep = true
	}
	if l.regSaveBt.Draw(c, th, now) {
		keep = true
	}
	return keep
}
