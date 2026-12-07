//go:build windows

package ui

import (
	"time"

	"SnipGlyph/internal/fluent/theme"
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

// OpenClearRecordsDialog displays 4-checkbox Clear Records modal window.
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
		hits []hit
		hot  string
	)
	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:     "清除记录",
		WidthDIP:  380,
		HeightDIP: 270,
		TopMost:   true,
		Backdrop:  host.BackdropMica,
		Dark:      th.Dark,
		Round:     host.RoundDefault,
		OnRender: func(c *gfx.Canvas, _ time.Time) bool {
			th := theme.Current()
			pal := th.Palette
			w, h := c.Width(), c.Height()
			c.FillRect(c.Bounds(), pal.WindowBg)

			c.DrawText("选择需要清除的记录项", gfx.Rect{X: 18, Y: 14, W: w - 36, H: 24},
				gfx.TextStyle{Family: th.FontSans, Size: 14, Weight: 600, VAlign: gfx.VAlignCenter}, pal.Ink)

			hits = hits[:0]
			items := []struct {
				id, label string
				checked   bool
			}{
				{"pin_hist", "贴图历史记录 (Ctrl+3 恢复队列)", sel.PinHistory},
				{"active_pins", "当前屏幕上的全部贴图", sel.ActivePins},
				{"cap_hist", "截图历史记录 (, /. 切换)", sel.CaptureHistory},
				{"rect_hist", "截图范围历史记录 (R 恢复范围)", sel.CaptureRectHist},
			}
			y := float32(48)
			for _, it := range items {
				r := gfx.Rect{X: 18, Y: y, W: w - 36, H: 36}
				hits = append(hits, hit{id: it.id, rect: r})
				bg := pal.Layer
				if hot == it.id {
					bg = pal.ControlHover
				}
				c.FillRoundedRect(r, 6, bg)
				c.StrokeRoundedRect(r, 6, pal.Stroke, 1)
				box := gfx.Rect{X: r.X + 10, Y: r.Y + 9, W: 18, H: 18}
				if it.checked {
					c.FillRoundedRect(box, 4, pal.Accent)
					c.DrawText("✓", box, gfx.TextStyle{Family: th.FontSans, Size: 12, Weight: 700, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, gfx.RGBA(255, 255, 255, 1))
				} else {
					c.StrokeRoundedRect(box, 4, pal.StrokeStrong, 1.2)
				}
				c.DrawText(it.label, gfx.Rect{X: box.Right() + 10, Y: r.Y, W: r.W - 44, H: r.H},
					gfx.TextStyle{Family: th.FontSans, Size: 12.5, VAlign: gfx.VAlignCenter}, pal.Ink)
				y += 42
			}

			cancelR := gfx.Rect{X: w - 184, Y: h - 46, W: 78, H: 32}
			okR := gfx.Rect{X: w - 96, Y: h - 46, W: 78, H: 32}
			hits = append(hits, hit{id: "cancel", rect: cancelR}, hit{id: "ok", rect: okR})
			c.FillRoundedRect(cancelR, 6, pal.Control)
			c.DrawText("取消", cancelR, gfx.TextStyle{Family: th.FontSans, Size: 12, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.Ink)
			c.FillRoundedRect(okR, 6, pal.Danger)
			c.DrawText("清除", okR, gfx.TextStyle{Family: th.FontSans, Size: 12, Weight: 600, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, gfx.RGBA(255, 255, 255, 1))
			return false
		},
		OnEvent: func(ev host.Event) {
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
				if hot != old {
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
							win.Close()
							return
						case "ok":
							if onConfirm != nil {
								onConfirm(sel)
							}
							win.Close()
							return
						}
						win.Invalidate()
						return
					}
				}
			case host.EventKeyDown:
				if ev.VK == 0x1B {
					win.Close()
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
