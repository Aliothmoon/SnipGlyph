//go:build windows

package ui

import (
	"time"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
)

// The status bar of the clipboard and history pages carries a chip that shows whether new
// items are being recorded; clicking it pauses or resumes recording.

// recordingState reports the recording switch of the current page, if it has one.
func (ws *Workspace) recordingState() (on, ok bool) {
	switch ws.page {
	case PageClipboard:
		return ws.opts.ClipRecording, true
	case PageHistory:
		return ws.opts.HistRecording, true
	}
	return false, false
}

func (ws *Workspace) recChipTip() string {
	on, _ := ws.recordingState()
	switch {
	case ws.page == PageClipboard && on:
		return i18n.Tr("点击暂停剪贴板记录")
	case ws.page == PageClipboard:
		return i18n.Tr("点击恢复剪贴板记录")
	case on:
		return i18n.Tr("点击暂停历史记录")
	default:
		return i18n.Tr("点击恢复历史记录")
	}
}

// drawRecChip draws the chip with its right edge at right and returns its left edge.
func (ws *Workspace) drawRecChip(c *gfx.Canvas, th *theme.Theme, right float32) float32 {
	ws.recChipR = gfx.Rect{}
	on, ok := ws.recordingState()
	dev := host.Device()
	if !ok || dev == nil {
		return right
	}
	pal := th.Palette
	label, dot := i18n.Tr("记录中"), pal.Success
	if !on {
		label, dot = i18n.Tr("已暂停"), pal.Ink3
	}
	st := gfx.TextStyle{Family: th.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter}
	tw, _ := dev.MeasureText(label, st, 200, 20)
	w := ceilf(tw) + 28
	r := gfx.Rect{X: right - w, Y: ws.statusR.Y + 4, W: w, H: ws.statusR.H - 8}
	if ws.recChipHot {
		c.FillRoundedRect(r, r.H*0.5, pal.Hover)
	}
	c.FillCircle(r.X+11, r.Y+r.H*0.5, 3.5, dot)
	c.DrawText(label, gfx.Rect{X: r.X + 20, Y: r.Y, W: w - 22, H: r.H}, st, pal.Ink2)
	ws.recChipR = r
	return r.X
}

// handleRecChip handles pointer events over the chip and reports whether it used ev.
func (ws *Workspace) handleRecChip(ev host.Event, now time.Time) bool {
	if ws.recChipR.Empty() {
		return false
	}
	switch ev.Kind {
	case host.EventMouseMove:
		hot := ws.recChipR.Contains(ev.X, ev.Y)
		if hot != ws.recChipHot {
			ws.recChipHot = hot
			ws.invalidate()
		}
		if hot {
			ws.win.SetCursor(host.CursorHand)
			ws.tooltip.SetTarget(ws.recChipTip(), ws.recChipR, now)
			return true
		}
	case host.EventMouseLeave:
		if ws.recChipHot {
			ws.recChipHot = false
			ws.invalidate()
		}
	case host.EventMouseDown:
		if ev.Button == host.ButtonLeft && ws.recChipR.Contains(ev.X, ev.Y) {
			ws.toggleRecording(ws.page == PageClipboard)
			return true
		}
	}
	return false
}

// toggleRecording flips clipboard (clip) or history recording and saves the setting.
func (ws *Workspace) toggleRecording(clip bool) {
	if ws.opts.SaveSettings == nil || ws.opts.CurrentConfig == nil {
		return
	}
	cfg := ws.opts.CurrentConfig()
	if clip {
		cfg.Clipboard.Enabled = !cfg.Clipboard.Enabled
	} else {
		cfg.History.Enabled = !cfg.History.Enabled
	}
	auto := ws.setP.autoTog.Checked
	if ws.opts.AutostartStatus != nil {
		auto = ws.opts.AutostartStatus()
	}
	if _, err := ws.opts.SaveSettings(cfg, auto); err != nil {
		return
	}
	th := theme.Current()
	ws.setP.clipTog.SetChecked(cfg.Clipboard.Enabled, th)
	ws.setP.histTog.SetChecked(cfg.History.Enabled, th)
	ws.SyncRecording(cfg.Clipboard.Enabled, cfg.History.Enabled)
	ws.tooltip.Dismiss()
}
