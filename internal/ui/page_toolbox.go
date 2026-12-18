//go:build windows

package ui

import (
	"time"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/floatball"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
)

// toolboxGroups lists every tool the toolbox offers, in its sections.
func toolboxGroups() []struct {
	title string
	tools []string
} {
	return []struct {
		title string
		tools []string
	}{
		{i18n.Tr("截图与录制"), []string{floatball.ToolCapture, floatball.ToolCustomCapture, floatball.ToolCaptureCopy, floatball.ToolLongShot, floatball.ToolRecord}},
		{i18n.Tr("识别与翻译"), []string{floatball.ToolOCR, floatball.ToolSilentOCR, floatball.ToolTranslate, floatball.ToolInputTranslate}},
		{i18n.Tr("贴图与白板"), []string{floatball.ToolPin, floatball.ToolRestorePin, floatball.ToolWhiteboard}},
		{i18n.Tr("效率工具"), []string{floatball.ToolClipboard, floatball.ToolLauncher, floatball.ToolFileSearch, floatball.ToolViewer, floatball.ToolStitch, floatball.ToolCompress}},
	}
}

// toolDesc says in a line what tool id does.
func toolDesc(id string) string {
	switch id {
	case floatball.ToolCapture:
		return i18n.Tr("框选区域或窗口，标注后保存、复制或贴到屏幕")
	case floatball.ToolCustomCapture:
		return i18n.Tr("输入精确的区域或设置倒计时后再截图")
	case floatball.ToolCaptureCopy:
		return i18n.Tr("截图时双击选区即复制到剪贴板")
	case floatball.ToolLongShot:
		return i18n.Tr("框选区域后滚动页面，自动拼成长图")
	case floatball.ToolRecord:
		return i18n.Tr("框选区域录制视频或 GIF")
	case floatball.ToolOCR:
		return i18n.Tr("框选屏幕区域，识别其中的文字")
	case floatball.ToolSilentOCR:
		return i18n.Tr("框选后直接复制识别出的文字，不弹窗口")
	case floatball.ToolTranslate:
		return i18n.Tr("框选屏幕区域，识别并翻译其中的文字")
	case floatball.ToolInputTranslate:
		return i18n.Tr("弹出输入框，输入或粘贴文字即译")
	case floatball.ToolPin:
		return i18n.Tr("把剪贴板里的图片或文字贴在屏幕最上层")
	case floatball.ToolRestorePin:
		return i18n.Tr("重新打开最近关闭的贴图")
	case floatball.ToolWhiteboard:
		return i18n.Tr("在屏幕上直接画笔标注，适合演示讲解")
	case floatball.ToolClipboard:
		return i18n.Tr("打开剪贴板历史面板，粘贴以前复制的内容")
	case floatball.ToolLauncher:
		return i18n.Tr("搜索并启动应用、文件与命令")
	case floatball.ToolFileSearch:
		return i18n.Tr("按文件名在本机快速查找文件")
	case floatball.ToolViewer:
		return i18n.Tr("打开看图器浏览图片")
	case floatball.ToolStitch:
		return i18n.Tr("把多张图片拼接、排版成一张")
	case floatball.ToolCompress:
		return i18n.Tr("批量压缩图片体积")
	}
	return ""
}

// toolHotkey returns the config field of tool id's global hotkey, or nil if it has none.
func toolHotkey(id string) func(*config.Hotkeys) *string {
	switch id {
	case floatball.ToolCapture:
		return func(h *config.Hotkeys) *string { return &h.InteractiveCapture }
	case floatball.ToolCustomCapture:
		return func(h *config.Hotkeys) *string { return &h.CustomCapture }
	case floatball.ToolCaptureCopy:
		return func(h *config.Hotkeys) *string { return &h.CaptureAndCopy }
	case floatball.ToolOCR:
		return func(h *config.Hotkeys) *string { return &h.ScreenshotOCR }
	case floatball.ToolSilentOCR:
		return func(h *config.Hotkeys) *string { return &h.SilentOCR }
	case floatball.ToolTranslate:
		return func(h *config.Hotkeys) *string { return &h.ScreenshotTranslate }
	case floatball.ToolInputTranslate:
		return func(h *config.Hotkeys) *string { return &h.InputTranslate }
	case floatball.ToolPin:
		return func(h *config.Hotkeys) *string { return &h.PinClipboard }
	case floatball.ToolRestorePin:
		return func(h *config.Hotkeys) *string { return &h.RestoreClosedPin }
	case floatball.ToolClipboard:
		return func(h *config.Hotkeys) *string { return &h.ClipboardHistory }
	case floatball.ToolLauncher:
		return func(h *config.Hotkeys) *string { return &h.QuickLauncher }
	}
	return nil
}

// hotkeyBoxFor returns the settings page's box recording tool id's hotkey, or nil. The
// toolbox shows the same box, so recording, conflicts and saving all work as in settings.
func (p *settingsPage) hotkeyBoxFor(id string) *widget.HotkeyBox {
	f := toolHotkey(id)
	if f == nil {
		return nil
	}
	var h config.Hotkeys
	want := f(&h)
	for i := range p.hotkeys {
		if p.hotkeys[i].ptr(&h) == want {
			return p.hotkeys[i].box
		}
	}
	return nil
}

// toolboxPage lists every tool as a card: click one to run it; its hotkey can be recorded
// right on the card.
type toolboxPage struct {
	ws       *Workspace
	bounds   gfx.Rect
	scroller motion.SmoothScroller

	cards   []toolCard // placed by layout
	heads   []toolHead
	hot     int
	pressed int
}

type toolCard struct {
	id   string
	rect gfx.Rect
	hk   *widget.HotkeyBox
}

type toolHead struct {
	title string
	rect  gfx.Rect
}

const (
	tbCardMinW = float32(230)
	tbCardH    = float32(110)
	tbGap      = float32(12)
)

func newToolboxPage(ws *Workspace) *toolboxPage {
	return &toolboxPage{ws: ws, hot: -1, pressed: -1}
}

func (p *toolboxPage) layout(r gfx.Rect) {
	p.bounds = r
	w := max(220, motion.ContentRect(r).W)
	cols := max(1, int((w+tbGap)/(tbCardMinW+tbGap)))
	cw := (w - float32(cols-1)*tbGap) / float32(cols)
	y := r.Y + 6 - p.scroller.Offset()
	p.cards, p.heads = p.cards[:0], p.heads[:0]
	for gi, g := range toolboxGroups() {
		if gi > 0 {
			y += 14
		}
		p.heads = append(p.heads, toolHead{g.title, gfx.Rect{X: r.X, Y: y, W: w, H: 26}})
		y += 26 + 6
		for i, id := range g.tools {
			col := i % cols
			if col == 0 && i > 0 {
				y += tbCardH + tbGap
			}
			card := toolCard{id: id, rect: gfx.Rect{X: r.X + float32(col)*(cw+tbGap), Y: y, W: cw, H: tbCardH}}
			if card.hk = p.ws.setP.hotkeyBoxFor(id); card.hk != nil {
				card.hk.Bounds = gfx.Rect{X: card.rect.X + 14, Y: card.rect.Bottom() - 12 - 28, W: min(260, cw-28), H: 28}
			}
			p.cards = append(p.cards, card)
		}
		y += tbCardH
	}
	p.scroller.SetBounds(y+p.scroller.Offset()-r.Y+20, r.H)
}

func (p *toolboxPage) cardAt(x, y float32) int {
	if !p.bounds.Contains(x, y) {
		return -1
	}
	for i, c := range p.cards {
		if c.rect.Contains(x, y) {
			return i
		}
	}
	return -1
}

// recording returns the card's hotkey box that is recording, if any.
func (p *toolboxPage) recording() *widget.HotkeyBox {
	for _, c := range p.cards {
		if c.hk != nil && c.hk.Recording() {
			return c.hk
		}
	}
	return nil
}

func (p *toolboxPage) leave() { p.ws.setP.stopAllHotkeyRec() }

func (p *toolboxPage) handleEvent(ev host.Event, th *theme.Theme) (bool, bool) {
	win := p.ws.win
	if hk := p.recording(); hk != nil {
		if c, d := hk.HandleEvent(win, ev, th); c || d {
			return c, d
		}
	}
	if ev.Kind == host.EventMouseWheel && !ev.Horizontal && p.bounds.Contains(ev.X, ev.Y) {
		p.scroller.OnWheel(ev.WheelDelta, host.WheelScrollLines(), time.Now(), th.ReducedMotion)
		return true, true
	}
	dirty := false
	for _, c := range p.cards {
		if c.hk == nil {
			continue
		}
		if cc, d := c.hk.HandleEvent(win, ev, th); cc {
			return true, true
		} else if d {
			dirty = true
		}
	}
	switch ev.Kind {
	case host.EventMouseMove:
		if i := p.cardAt(ev.X, ev.Y); i != p.hot {
			p.hot = i
			dirty = true
		}
		if p.hot >= 0 {
			win.SetCursor(host.CursorHand)
			return true, dirty
		}
	case host.EventMouseLeave:
		if p.hot >= 0 {
			p.hot = -1
			dirty = true
		}
	case host.EventMouseDown:
		if ev.Button == host.ButtonLeft {
			p.pressed = p.cardAt(ev.X, ev.Y)
			return p.pressed >= 0, true
		}
	case host.EventMouseUp:
		if ev.Button == host.ButtonLeft && p.pressed >= 0 {
			i := p.pressed
			p.pressed = -1
			if p.cardAt(ev.X, ev.Y) == i && p.ws.opts.RunTool != nil {
				p.ws.opts.RunTool(p.cards[i].id)
			}
			return true, true
		}
	}
	return false, dirty
}

func (p *toolboxPage) draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	pal := th.Palette
	keep := false
	if _, a := p.scroller.Update(now); a {
		keep = true
	}
	p.layout(p.bounds)
	c.PushClip(gfx.Rect{X: p.bounds.X - 1, Y: p.bounds.Y, W: p.bounds.W + 1, H: p.bounds.H})
	for _, h := range p.heads {
		c.DrawText(h.title, h.rect, gfx.TextStyle{Family: th.FontSans, Size: 13.5, Weight: theme.LabelWeight, VAlign: gfx.VAlignCenter}, pal.Ink)
	}
	for i, card := range p.cards {
		r := card.rect
		if r.Bottom() < p.bounds.Y || r.Y > p.bounds.Bottom() {
			continue
		}
		fill := pal.Layer
		if i == p.hot {
			fill = pal.LayerStrong
		}
		c.DrawFluentSurface(r, theme.RadiusCard, fill, pal.Stroke, pal.Bevel, th.Dark)
		if i == p.pressed && i == p.hot {
			c.FillRoundedRect(r, theme.RadiusCard, pal.Hover)
		}
		// The tool's icon on an accent tile, its name and what it does.
		tile := gfx.Rect{X: r.X + 14, Y: r.Y + 14, W: 36, H: 36}
		c.FillRoundedRect(tile, 8, pal.Accent.WithAlpha(0.14))
		icons.Draw(c, floatball.ToolIcon(card.id), tile.Inset(9, 9), pal.Accent)
		tx := r.X + 64
		c.DrawText(floatball.ToolLabel(card.id), gfx.Rect{X: tx, Y: r.Y + 12, W: r.Right() - tx - 12, H: 20},
			gfx.TextStyle{Family: th.FontSans, Size: 13.5, Weight: theme.LabelWeight, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink)
		c.DrawText(toolDesc(card.id), gfx.Rect{X: tx, Y: r.Y + 34, W: r.Right() - tx - 12, H: 32},
			gfx.TextStyle{Family: th.FontSans, Size: 11.5, Wrap: true, Ellipsis: true, LineSpacing: 16}, pal.Ink2)
		if card.hk != nil {
			if card.hk.Draw(c, th, now) {
				keep = true
			}
		} else {
			c.DrawText(i18n.Tr("无全局快捷键"), gfx.Rect{X: r.X + 16, Y: r.Bottom() - 12 - 28, W: r.W - 28, H: 28},
				gfx.TextStyle{Family: th.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink3)
		}
	}
	if thumb, ok := p.scroller.ThumbRect(p.bounds); ok {
		op, _ := p.scroller.BarState()
		c.FillRoundedRect(thumb, thumb.W*0.5, pal.ScrollThumb.MulAlpha(op))
	}
	c.PopClip()
	return keep
}

func (p *toolboxPage) statusSummary() (hint, count string, isErr bool) {
	return i18n.Tr("点击卡片即可打开工具；点快捷键框可重新录制"), i18n.Trf("%d 个工具", len(p.cards)), false
}
