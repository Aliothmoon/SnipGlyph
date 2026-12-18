//go:build windows

package ui

import (
	"SnipGlyph/internal/floatball"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/i18n"
)

// settingsTabCapture is the settings tab holding the capture, pin and floating ball sections.
const settingsTabCapture = 4

func fbToolsHeader() string { return i18n.Tr("悬浮球工具") }

// fbToolRows lists the floating ball tool section: its wheels' editor.
func (p *settingsPage) fbToolRows(add func(settingRow)) {
	add(settingRow{header: fbToolsHeader(), btns: []*widget.Button{&p.fbResetBt}})
	add(settingRow{plain: i18n.Trf("把工具拖进轮盘（最多 %d 个）、“更多”轮盘或隐藏区，拖到中间的球上即设为单击快捷操作；右键工具可直接选位置。", floatball.MaxWheelTools)})
	add(settingRow{block: p.fbWheelEd})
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
