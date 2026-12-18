//go:build windows

package ui

import (
	"SnipGlyph/internal/floatball"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/i18n"
)

func fbToolsHeader() string { return i18n.Tr("悬浮球工具") }

// fbToolRows lists the floating ball tool section: its wheels' editor.
func (p *settingsPage) fbToolRows(add func(settingRow)) {
	add(settingRow{header: fbToolsHeader(), btns: []*widget.Button{&p.fbResetBt}})
	add(settingRow{plain: i18n.Trf("把工具拖进轮盘（最多 %d 个）、“更多”轮盘或隐藏区，拖到中间的球上即设为单击快捷操作；右键工具可直接选位置。", floatball.MaxWheelTools)})
	add(settingRow{block: p.fbWheelEd})
}

// OpenFloatBallToolSettings opens settings at the section that places the floating ball's tools.
func (ws *Workspace) OpenFloatBallToolSettings() {
	if ws.disposed {
		return
	}
	ws.OpenPage(PageSettings)
	ws.setP.showSection(catFloatBall, fbToolsHeader())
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
