//go:build windows

package ui

import (
	"strings"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/i18n"
)

// The settings categories, in the order the navigation lists them.
const (
	catGeneral = iota
	catAppearance
	catHotkeys
	catCapture
	catPin
	catFloatBall
	catSelectionBar
	catClipboard
	catTranslate
	catSearch
	catViewer
	catCloud
	catCount
)

func settingsNavItems() []widget.NavItem {
	tr := i18n.Current()
	return []widget.NavItem{
		{Icon: icons.Settings, Label: tr.SettingsGeneral},
		{Icon: icons.Palette, Label: tr.SettingsAppearance},
		{Icon: icons.Keyboard, Label: i18n.Tr("快捷键与手势")},
		{Icon: icons.Camera, Label: i18n.Tr("截图与录屏")},
		{Icon: icons.Pin, Label: i18n.Tr("贴图")},
		{Icon: icons.RecordDot, Label: i18n.Tr("悬浮球")},
		{Icon: icons.Text, Label: i18n.Tr("划词工具条")},
		{Icon: icons.Clipboard, Label: i18n.Tr("剪贴板与历史")},
		{Icon: icons.Translate, Label: i18n.Tr("翻译与 AI")},
		{Icon: icons.Search, Label: i18n.Tr("启动器与文件搜索")},
		{Icon: icons.Image, Label: i18n.Tr("看图器")},
		{Icon: icons.Globe, Label: i18n.Tr("云图床")},
	}
}

// selectCat shows settings category cat, leaving any search.
func (p *settingsPage) selectCat(cat int) {
	if cat < 0 || cat >= catCount {
		return
	}
	th := theme.Current()
	if p.nav.Active != cat {
		p.nav.Select(cat, th)
	}
	if p.query != "" {
		p.searchEd.SetText("")
		p.query = ""
	}
	p.cat = cat
	switch cat {
	case catSearch:
		p.refreshIndexStatusAsync()
	case catCapture:
		p.refreshOCRStatusAsync()
	case catViewer:
		p.refreshViewerAssoc()
	case catSelectionBar:
		p.refreshSelRulePacks()
	}
	p.leaveView()
	p.tabSlide.SetImmediate(14)
	p.tabSlide.To(0, motion.DurPageSlide, motion.EaseEnter, th.ReducedMotion)
	p.ws.invalidate()
}

// leaveView tidies up before the page shows other rows: open menus and fields close, edits
// are saved and the view goes back to the top.
func (p *settingsPage) leaveView() {
	p.leave()
	p.blurEditors()
	p.scroller.SetImmediate(0)
}

func (p *settingsPage) newSearchEditor() *text.Editor {
	return text.New(text.Config{
		Placeholder: i18n.Tr("搜索设置"),
		LeadingIcon: icons.Search,
		ClearButton: true,
		OnChange:    p.setQuery,
		OnEscape:    func() { p.escape() },
	})
}

// setQuery shows the settings matching s, or the current category again when s is empty.
func (p *settingsPage) setQuery(s string) {
	q := strings.ToLower(strings.TrimSpace(s))
	if q == p.query {
		return
	}
	p.query = q
	// While searching no category is the one shown.
	if q != "" {
		p.nav.Active = -1
	} else {
		p.nav.Select(p.cat, theme.Current())
	}
	p.closeAllDropdowns()
	p.stopAllHotkeyRec()
	p.scroller.SetImmediate(0)
	p.ws.invalidate()
}

// escape handles Esc on the page: it clears the search, or leaves the empty search box.
// It reports false when there is nothing to back out of, so Esc goes on to hide the window.
func (p *settingsPage) escape() bool {
	if p.searchEd.Text() != "" || p.query != "" {
		p.searchEd.SetText("")
		p.setQuery("")
		return true
	}
	if p.searchEd.Focused() {
		p.searchEd.Focus(p.ws.win, false, theme.Current().ReducedMotion)
		p.ws.invalidate()
		return true
	}
	return false
}

// openSettingsSection opens settings at the section headed header in category cat.
func (ws *Workspace) openSettingsSection(cat int, header string) {
	if ws.disposed {
		return
	}
	ws.OpenPage(PageSettings)
	ws.setP.showSection(cat, header)
}

// navCompact reports whether the page is too narrow for the navigation's labels.
func navCompact(w float32) bool { return w < 640 }

// layoutNav places the navigation and the search box, and returns the room left for the rows.
func (p *settingsPage) layoutNav(r gfx.Rect) gfx.Rect {
	const searchH float32 = 34
	if navCompact(r.W) {
		const navW float32 = 56
		p.nav.Bounds = gfx.Rect{X: r.X - 8, Y: r.Y, W: navW, H: r.H}
		cx := r.X + navW - 8 + theme.Gap4
		p.searchEd.SetBounds(gfx.Rect{X: cx, Y: r.Y + 2, W: max(120, r.Right()-cx-12), H: searchH})
		return gfx.Rect{X: cx, Y: r.Y + searchH + 10, W: r.Right() - cx, H: max(120, r.H-searchH-10)}
	}
	const navW float32 = 184
	p.searchEd.SetBounds(gfx.Rect{X: r.X, Y: r.Y + 2, W: navW - 16, H: searchH})
	p.nav.Bounds = gfx.Rect{X: r.X - 8, Y: r.Y + searchH + 8, W: navW, H: r.H - searchH - 8}
	cx := r.X + navW - 8 + theme.Gap4
	return gfx.Rect{X: cx, Y: r.Y, W: r.Right() - cx, H: r.H}
}

// matches reports whether s contains the search query, ignoring case.
func (p *settingsPage) matches(s string) bool {
	return s != "" && strings.Contains(strings.ToLower(s), p.query)
}

// searchRows lists, from every category, the settings matching the query under headers that
// name their category and section. A section whose header (or category) matches comes whole.
// The rows keep their live controls.
func (p *settingsPage) searchRows(rows []settingRow) []settingRow {
	labels := settingsNavItems()
	found := false
	for cat := range catCount {
		p.searchScratch = p.catRows(p.searchScratch[:0], cat)
		var hit bool
		rows, hit = p.appendMatchedCatRows(rows, p.searchScratch, labels[cat].Label)
		found = found || hit
	}
	if !found {
		rows = append(rows, settingRow{plain: i18n.Trf("没有找到与“%s”相关的设置", strings.TrimSpace(p.searchEd.Text()))})
	}
	return rows
}

// appendMatchedCatRows appends to rows the sections of category cat's rows (all) that match
// the search, each under a header naming category and section, and reports whether any did.
// A section is a header and the rows after it up to the next one; a section, or a category,
// whose own name matches comes whole.
func (p *settingsPage) appendMatchedCatRows(rows, all []settingRow, cat string) ([]settingRow, bool) {
	catHit := p.matches(cat)
	found := false
	for i := 0; i < len(all); {
		j := i + 1
		if all[i].header == "" {
			j = i // rows before any header form a section of their own
		}
		for j < len(all) && all[j].header == "" {
			j++
		}
		head, body := settingRow{header: cat}, all[i:j]
		if all[i].header != "" {
			head = all[i]
			if all[i].header != cat {
				head.header = cat + "  ›  " + all[i].header
			}
			body = all[i+1 : j]
		}
		whole := catHit || (all[i].header != "" && p.matches(all[i].header))
		// The section's header, then its matching rows; taken back if none match.
		start := len(rows)
		rows = append(rows, head)
		for _, r := range body {
			if whole || (r.plain == "" && r.block == nil && (p.matches(r.title) || p.matches(r.desc))) {
				rows = append(rows, r)
			}
		}
		if len(rows) > start+1 || (whole && all[i].header != "") {
			found = true
		} else {
			rows = rows[:start]
		}
		i = j
	}
	return rows, found
}

// showSection opens settings category cat scrolled to the section titled header.
func (p *settingsPage) showSection(cat int, header string) {
	if p.cat != cat || p.query != "" {
		p.selectCat(cat)
	}
	p.layoutControls()
	for _, r := range p.rows {
		if r.header == header {
			top := p.contentRect.Y + 6 - p.scroller.Offset() + p.tabSlide.Value()
			p.scroller.SetImmediate(r.rect.Y - top)
			p.layoutControls()
			break
		}
	}
	p.ws.invalidate()
}

// navTip names the hovered category while the navigation shows only icons.
func (p *settingsPage) navTip(now time.Time) {
	if _, label, r, ok := p.nav.HotHidden(); ok {
		p.ws.tooltip.SetTargetBeside(label, "", r, now)
	}
}
