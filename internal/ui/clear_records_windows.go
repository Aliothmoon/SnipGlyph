//go:build windows

package ui

import (
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

// ClearRecordsSelection captures the 4 independent checkboxes of Tray "清除记录" dialog.
type ClearRecordsSelection struct {
	PinHistory      bool // 贴图历史 (已关闭贴图队列)
	ActivePins      bool // 屏幕贴图 (当前未关闭/隐藏贴图)
	CaptureHistory  bool // 截图历史
	CaptureRectHist bool // 截图范围历史
}

// OpenClearRecordsDialog displays the centered 4-checkbox Clear Records Fluent 2 Mica modal window.
func OpenClearRecordsDialog(onConfirm func(ClearRecordsSelection)) (*host.Window, error) {
	th := theme.Current()
	sel := ClearRecordsSelection{
		PinHistory:      true,
		CaptureHistory:  true,
		CaptureRectHist: true,
	}
	type hit struct {
		id   string
		rect gfx.Rect
	}
	var (
		win  *host.Window
		tb   = widget.NewTitleBar("清除记录 · SnipGlyph", icons.Broom)
		hits []hit
		hot  string
	)
	closeWin := func() {
		if win != nil && !win.Closed() {
			win.FadeClose(theme.Current().ReducedMotion, nil)
		}
	}
	tb.OnClose = closeWin

	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:       "清除记录",
		WidthDIP:    392,
		HeightDIP:   302,
		Frameless:   true,
		OwnedHidden: true,
		TopMost:     true,
		Backdrop:    th.HostBackdrop,
		Dark:        th.Dark,
		Round:       host.RoundDefault,
		OnHitTest:   func(x, y float32) host.HitResult { return tb.HitTest(x, y) },
		OnRender: func(c *gfx.Canvas, now time.Time) bool {
			th := theme.Current()
			pal := th.Palette
			w, h := c.Width(), c.Height()
			tb.Layout(w, false)
			if !win.Transparent() {
				c.FillRect(c.Bounds(), pal.WindowBg)
			}
			anim := tb.Draw(c, th, now)

			c.DrawText("选择需要清除的记录项", gfx.Rect{X: 18, Y: tb.Height + 4, W: w - 36, H: 22},
				gfx.TextStyle{Family: th.FontSans, Size: 13, Weight: 600, VAlign: gfx.VAlignCenter}, pal.Ink2)

			hits = hits[:0]
			items := []struct {
				id, label string
				checked   bool
			}{
				{"pin_hist", "贴图历史记录 (Ctrl+3 恢复队列)", sel.PinHistory},
				{"active_pins", "当前屏幕上的全部贴图", sel.ActivePins},
				{"cap_hist", "截图历史记录 (, / . 切换)", sel.CaptureHistory},
				{"rect_hist", "截图范围历史记录 (R 恢复范围)", sel.CaptureRectHist},
			}
			y := tb.Height + 32
			for _, it := range items {
				r := gfx.Rect{X: 18, Y: y, W: w - 36, H: 38}
				hits = append(hits, hit{id: it.id, rect: r})
				bg := pal.Layer
				if hot == it.id {
					bg = pal.ControlHover
				}
				c.FillRoundedRect(r, theme.RadiusSubCard, bg)
				c.StrokeRoundedRect(r, theme.RadiusSubCard, pal.Stroke, 1)
				box := gfx.Rect{X: r.X + 11, Y: r.Y + 10, W: 18, H: 18}
				if it.checked {
					c.FillRoundedRect(box, 4, pal.Accent)
					icons.Draw(c, icons.Check, box.Inset(3, 3), pal.OnAccent)
				} else {
					c.StrokeRoundedRect(box, 4, pal.StrokeStrong, 1.2)
				}
				c.DrawText(it.label, gfx.Rect{X: box.Right() + 10, Y: r.Y, W: r.W - 46, H: r.H},
					gfx.TextStyle{Family: th.FontSans, Size: 12.5, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink)
				y += 43
			}

			anyChecked := sel.PinHistory || sel.ActivePins || sel.CaptureHistory || sel.CaptureRectHist
			cancelR := gfx.Rect{X: w - 188, Y: h - 46, W: 80, H: 32}
			okR := gfx.Rect{X: w - 98, Y: h - 46, W: 80, H: 32}
			hits = append(hits, hit{id: "cancel", rect: cancelR})
			if anyChecked {
				hits = append(hits, hit{id: "ok", rect: okR})
			}
			widget.DrawPillButton(c, th, cancelR, "取消", icons.None, hot == "cancel", false, false, false, false)
			widget.DrawPillButton(c, th, okR, "清除", icons.Trash, hot == "ok", false, false, true, !anyChecked)
			return anim
		},
		OnEvent: func(ev host.Event) {
			curTh := theme.Current()
			if c, d := tb.HandleEvent(win, ev, curTh); c || d {
				if d {
					win.Invalidate()
				}
				if c {
					return
				}
			}
			switch ev.Kind {
			case host.EventMouseMove:
				old := hot
				hot = ""
				for _, h := range hits {
					if h.rect.Contains(ev.X, ev.Y) {
						hot = h.id
						break
					}
				}
				if hot != "" {
					win.SetCursor(host.CursorHand)
				} else {
					win.SetCursor(host.CursorArrow)
				}
				if hot != old {
					win.Invalidate()
				}
			case host.EventMouseLeave:
				if hot != "" {
					hot = ""
					win.Invalidate()
				}
			case host.EventMouseDown:
				if ev.Button != host.ButtonLeft {
					return
				}
				for _, h := range hits {
					if h.rect.Contains(ev.X, ev.Y) {
						switch h.id {
						case "pin_hist":
							sel.PinHistory = !sel.PinHistory
						case "active_pins":
							sel.ActivePins = !sel.ActivePins
						case "cap_hist":
							sel.CaptureHistory = !sel.CaptureHistory
						case "rect_hist":
							sel.CaptureRectHist = !sel.CaptureRectHist
						case "cancel":
							closeWin()
							return
						case "ok":
							if onConfirm != nil {
								onConfirm(sel)
							}
							closeWin()
							return
						}
						win.Invalidate()
						return
					}
				}
			case host.EventKeyDown:
				if ev.VK == 0x1B {
					closeWin()
				} else if ev.VK == 0x0D && (sel.PinHistory || sel.ActivePins || sel.CaptureHistory || sel.CaptureRectHist) {
					if onConfirm != nil {
						onConfirm(sel)
					}
					closeWin()
				}
			}
		},
	})
	if err != nil {
		return nil, err
	}
	win.FadeShow(true, th.ReducedMotion)
	return win, nil
}
