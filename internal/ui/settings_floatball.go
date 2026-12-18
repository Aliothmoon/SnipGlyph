//go:build windows

package ui

import (
	"slices"

	"SnipGlyph/internal/floatball"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/i18n"
)

// settingsTabCapture is the settings tab holding the capture, pin and floating ball sections.
const settingsTabCapture = 4

// fbToolRow places one floating ball tool on the wheel, in the More menu or nowhere, and
// moves it up or down the list.
type fbToolRow struct {
	id       string
	seg      *widget.SegmentedControl // indexed by floatball.ButtonVisibility
	prev     int                      // the placement before the latest change, restored when the wheel is full
	up, down widget.Button
}

func fbPlacementLabels() []string {
	return []string{i18n.Tr("轮盘"), i18n.Tr("更多"), i18n.Tr("隐藏")}
}

func fbToolsHeader() string { return i18n.Tr("悬浮球工具") }

// fbButtons returns the tool list the rows show.
func (p *settingsPage) fbButtons() []floatball.ToolButton {
	out := make([]floatball.ToolButton, len(p.fbTools))
	for i, r := range p.fbTools {
		out[i] = floatball.ToolButton{ID: r.id, Visibility: floatball.ButtonVisibility(r.seg.Selected)}
	}
	return out
}

// setFBTools shows a complete tool list (see floatball.NormalizeButtons).
func (p *settingsPage) setFBTools(list []floatball.ToolButton, th *theme.Theme) {
	order := make(map[string]int, len(list))
	for i, b := range list {
		order[b.ID] = i
	}
	slices.SortStableFunc(p.fbTools, func(a, b fbToolRow) int { return order[a.id] - order[b.id] })
	for i := range p.fbTools {
		r := &p.fbTools[i]
		vis := int(floatball.VisMoreTools)
		if j, ok := order[r.id]; ok {
			vis = int(list[j].Visibility)
		}
		r.seg.SetSelected(vis, th)
		r.prev = vis
	}
	if !p.bounds.Empty() {
		p.layoutControls()
	}
	p.ws.invalidate()
}

func (p *settingsPage) fbToolIndex(id string) int {
	return slices.IndexFunc(p.fbTools, func(r fbToolRow) bool { return r.id == id })
}

// placeFBTool takes a tool's new placement, or puts the tool back and says why when the wheel
// is already full. It reports whether the placement changed.
func (p *settingsPage) placeFBTool(id string) bool {
	i := p.fbToolIndex(id)
	if i < 0 {
		return false
	}
	r := &p.fbTools[i]
	if r.seg.Selected == int(floatball.VisWheel) && r.prev != int(floatball.VisWheel) {
		n := 0
		for _, o := range p.fbTools {
			if o.seg.Selected == int(floatball.VisWheel) {
				n++
			}
		}
		if n > floatball.MaxWheelTools {
			r.seg.SetSelected(r.prev, theme.Current())
			p.setStatus(i18n.Trf("轮盘最多放 %d 个工具，请先把其他工具移到“更多”", floatball.MaxWheelTools), true)
			p.ws.invalidate()
			return false
		}
	}
	r.prev = r.seg.Selected
	return true
}

// moveFBTool moves a tool up (delta -1) or down (+1) the list.
func (p *settingsPage) moveFBTool(id string, delta int) {
	i := p.fbToolIndex(id)
	j := i + delta
	if i < 0 || j < 0 || j >= len(p.fbTools) {
		return
	}
	p.fbTools[i], p.fbTools[j] = p.fbTools[j], p.fbTools[i]
	p.layoutControls()
	p.ws.invalidate()
}

// fbToolRows lists the floating ball tool section.
func (p *settingsPage) fbToolRows(add func(settingRow)) {
	add(settingRow{header: fbToolsHeader(), btns: []*widget.Button{&p.fbResetBt}})
	add(settingRow{plain: i18n.Trf("轮盘最多放 %d 个工具，其余进“更多”菜单；列表顺序即轮盘上的排列顺序。", floatball.MaxWheelTools)})
	for i := range p.fbTools {
		r := &p.fbTools[i]
		r.up.Disabled = i == 0
		r.down.Disabled = i == len(p.fbTools)-1
		desc := ""
		if p.ws.opts.FloatToolShortcut != nil {
			if hk := p.ws.opts.FloatToolShortcut(r.id); hk != "" {
				desc = i18n.Trf("快捷键 %s", hk)
			}
		}
		add(settingRow{icon: floatball.ToolIcon(r.id), title: floatball.ToolLabel(r.id), desc: desc, seg: r.seg, btns: []*widget.Button{&r.up, &r.down}})
	}
}

// showSection opens settings tab tab scrolled to the section titled header.
func (p *settingsPage) showSection(tab int, header string) {
	if p.subTabs.Active != tab {
		p.subTabs.SetTabs(settingsTabLabels(), tab, theme.Current())
		p.subTabs.OnSelect(tab)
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

// OpenFloatBallToolSettings opens settings at the section that places the floating ball's tools.
func (ws *Workspace) OpenFloatBallToolSettings() {
	if ws.disposed {
		return
	}
	ws.OpenPage(PageSettings)
	ws.setP.showSection(settingsTabCapture, fbToolsHeader())
}

// fbCenterLabels names the choices for what a click on the floating ball runs.
func fbCenterLabels(modes []string) []string {
	out := make([]string, len(modes))
	for i, m := range modes {
		if m == floatball.CenterNone {
			out[i] = i18n.Tr("无")
		} else {
			out[i] = floatball.ToolLabel(m)
		}
	}
	return out
}

// fbCenterMode is the choice cfg's click on the floating ball matches.
func fbCenterMode(cfg floatball.Config) string {
	if a := cfg.QuickAction(); a != "" {
		return a
	}
	return floatball.CenterNone
}
