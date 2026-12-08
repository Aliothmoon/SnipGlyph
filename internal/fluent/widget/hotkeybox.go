//go:build windows

package widget

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/hotkey"
	"SnipGlyph/internal/i18n"
)

// HotkeyBox renders a shortcut as crisp Fluent keycaps (e.g. [Win] + [Alt] + [V])
// and records new combinations live on click with real-time modifier previews.
type HotkeyBox struct {
	Value       string
	EmptyLabel  string
	PromptLabel string
	Warning     string
	Bounds      gfx.Rect
	OnRecord    func(recording bool) // pause global hotkeys while recording
	OnChange    func(val string)
	OnReason    func(reason string) // validation error message, or ""

	recording bool
	preview   string
	hovered   bool
	focusAnim motion.FloatTween
}

func NewHotkeyBox(val, emptyLabel, promptLabel string) *HotkeyBox {
	return &HotkeyBox{
		Value:       val,
		EmptyLabel:  emptyLabel,
		PromptLabel: promptLabel,
	}
}

func (h *HotkeyBox) Recording() bool { return h.recording }

func (h *HotkeyBox) SetRecording(on bool, th *theme.Theme) {
	if h.recording == on {
		return
	}
	h.recording = on
	h.preview = ""
	target := float32(0)
	if on {
		target = 1
	}
	h.focusAnim.To(target, motion.DurFastIndicator, motion.FluentDecel, th.ReducedMotion)
	if h.OnRecord != nil {
		h.OnRecord(on)
	}
}

func (h *HotkeyBox) HandleEvent(win *host.Window, ev host.Event, th *theme.Theme) (consumed, dirty bool) {
	switch ev.Kind {
	case host.EventMouseMove:
		in := h.Bounds.Contains(ev.X, ev.Y)
		if in != h.hovered {
			h.hovered = in
			dirty = true
		}
		if in {
			if win != nil {
				win.SetCursor(host.CursorHand)
			}
			return true, dirty
		}
	case host.EventMouseLeave:
		if h.hovered {
			h.hovered = false
			dirty = true
		}
	case host.EventMouseDown:
		if ev.Button == host.ButtonLeft && h.Bounds.Contains(ev.X, ev.Y) {
			h.SetRecording(!h.recording, th)
			return true, true
		}
		if h.recording {
			h.SetRecording(false, th)
			return false, true
		}
	case host.EventKeyUp:
		if !h.recording {
			return false, false
		}
		if modsFromEvent(ev.Mods) == 0 && h.preview != "" {
			h.preview = ""
			return true, true
		}
		return true, false
	case host.EventKeyDown:
		if !h.recording {
			return false, false
		}
		vk := ev.VK
		mods := modsFromEvent(ev.Mods)
		switch {
		case isModifierVK(vk):
			if mods != 0 {
				h.preview = hotkey.Hotkey{Mods: mods}.Prefix() + "…"
			}
			return true, true
		case vk == 0x1B && mods == 0: // Escape cancels recording
			h.SetRecording(false, th)
			return true, true
		case (vk == 0x08 || vk == 0x2E) && mods == 0: // Backspace / Delete clears
			h.Value = ""
			h.SetRecording(false, th)
			if h.OnReason != nil {
				h.OnReason("")
			}
			if h.OnChange != nil {
				h.OnChange("")
			}
			return true, true
		}

		hk := hotkey.Hotkey{Mods: mods, Key: vk}
		tr := i18n.Current()
		if err := hk.Valid(); err != nil {
			h.preview = ""
			if h.OnReason != nil {
				switch {
				case errors.Is(err, hotkey.ErrReserved):
					h.OnReason(fmt.Sprintf(tr.HotkeyReserved, hk.String()))
				case errors.Is(err, hotkey.ErrNeedsModifier):
					h.OnReason(tr.HotkeyNeedsMod)
				default:
					h.OnReason(tr.HotkeyUnsupported)
				}
			}
			return !errors.Is(err, hotkey.ErrReserved), true
		}
		h.Value = hk.String()
		h.SetRecording(false, th)
		if h.OnReason != nil {
			h.OnReason("")
		}
		if h.OnChange != nil {
			h.OnChange(h.Value)
		}
		return true, true
	}
	return false, dirty
}

func modsFromEvent(m host.Modifiers) hotkey.Modifiers {
	var out hotkey.Modifiers
	if m.Win {
		out |= hotkey.ModWin
	}
	if m.Ctrl {
		out |= hotkey.ModCtrl
	}
	if m.Alt {
		out |= hotkey.ModAlt
	}
	if m.Shift {
		out |= hotkey.ModShift
	}
	return out
}

func isModifierVK(vk uint32) bool {
	switch vk {
	case 0x10, 0x11, 0x12, 0xA0, 0xA1, 0xA2, 0xA3, 0xA4, 0xA5, 0x5B, 0x5C:
		return true
	}
	return false
}

func (h *HotkeyBox) Draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	if h.Bounds.Empty() {
		return false
	}
	pal := th.Palette
	fp, anim := h.focusAnim.Sample(now)

	bg := pal.Control
	if h.hovered {
		bg = pal.ControlHover
	}
	if h.recording {
		bg = pal.LayerStrong
	}
	stroke := pal.Stroke.Lerp(pal.Accent, fp)
	if h.Warning != "" && !h.recording {
		stroke = pal.Danger.WithAlpha(0.85)
	}
	c.DrawFluentSurface(h.Bounds, theme.RadiusControl, bg, stroke, pal.Bevel.MulAlpha(1-fp), th.Dark)

	if h.recording {
		txt := h.PromptLabel
		if h.preview != "" {
			txt = h.preview
		}
		c.DrawText(txt, h.Bounds.Inset(10, 0), gfx.TextStyle{
			Family:   th.FontSans,
			Size:     12,
			Weight:   com.DWRITE_FONT_WEIGHT_MEDIUM,
			VAlign:   gfx.VAlignCenter,
			Ellipsis: true,
		}, pal.Accent)
	} else if h.Value == "" {
		c.DrawText(h.EmptyLabel, h.Bounds.Inset(10, 0), gfx.TextStyle{
			Family:   th.FontSans,
			Size:     12,
			VAlign:   gfx.VAlignCenter,
			Ellipsis: true,
		}, pal.Ink3)
	} else {
		parts := strings.Split(h.Value, "+")
		x := h.Bounds.X + 8
		capH := float32(20)
		capY := h.Bounds.Y + (h.Bounds.H-capH)*0.5
		mono := gfx.TextStyle{
			Family: th.FontMono,
			Size:   11.5,
			Weight: com.DWRITE_FONT_WEIGHT_MEDIUM,
			Align:  gfx.AlignCenter,
			VAlign: gfx.VAlignCenter,
		}
		for i, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			if i > 0 {
				c.DrawText("+", gfx.Rect{X: x, Y: capY, W: 10, H: capH}, gfx.TextStyle{
					Family: th.FontSans, Size: 11, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter,
				}, pal.Ink3)
				x += 10
			}
			tw, _ := c.Device().MeasureText(p, mono, 80, capH)
			capW := max(22, tw+12)
			if x+capW > h.Bounds.Right()-6 {
				break
			}
			capR := gfx.Rect{X: x, Y: capY, W: capW, H: capH}
			c.DrawFluentSurface(capR, 4, pal.LayerStrong, pal.StrokeStrong, pal.Bevel, th.Dark)
			c.DrawText(p, capR, mono, pal.Ink)
			x += capW + 2
		}
	}

	if fp > 0.01 {
		barW := (h.Bounds.W - 6) * fp
		barX := h.Bounds.X + (h.Bounds.W-barW)*0.5
		c.FillRoundedRect(gfx.Rect{X: barX, Y: h.Bounds.Bottom() - 2, W: barW, H: 2}, 1, pal.Accent)
	}
	return anim
}
