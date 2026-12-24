//go:build windows

package widget

import (
	"image"
	"sync"
	"time"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

// PopupTooltip manages a shared top-level non-activating floating tooltip window
// (`WS_POPUP | WS_EX_TOPMOST | WS_EX_TOOLWINDOW | WS_EX_NOACTIVATE`, excluded from
// screen capture) so compact 38-48 DIP floating toolbars (Floating Ball, LongShot HUD,
// Recorder HUD, Pin external annotation bar) can display crisp "功能名称 (快捷键)"
// hover tooltips outside their own client bounds.
type popupTooltipMgr struct {
	mu       sync.Mutex
	win      *host.Window
	label    string
	shortcut string
	anchor   image.Rectangle
	side     TooltipSide
	gen      uint64
	lastHide time.Time
	visible  bool
}

var sharedPopupTip popupTooltipMgr

// TooltipSide picks where the tooltip sits around its anchor.
type TooltipSide int

const (
	TooltipBelow TooltipSide = iota // below, or above when there is no room
	TooltipLeft                     // left, or right when there is no room
	TooltipRight                    // right, or left when there is no room
	TooltipAbove                    // above, or below when there is no room
)

// ShowPopupTooltip schedules or updates the shared top-level hover tooltip anchored
// outside screenAnchor (physical screen pixels). Must be called on or posted to UI thread.
func ShowPopupTooltip(screenAnchor image.Rectangle, label, shortcut string) {
	ShowPopupTooltipSide(screenAnchor, label, shortcut, TooltipBelow)
}

// ShowPopupTooltipSide is ShowPopupTooltip placed on the given side of screenAnchor.
func ShowPopupTooltipSide(screenAnchor image.Rectangle, label, shortcut string, side TooltipSide) {
	if label == "" {
		HidePopupTooltip()
		return
	}
	host.Post(func() {
		sharedPopupTip.mu.Lock()
		if sharedPopupTip.visible && sharedPopupTip.label == label && sharedPopupTip.shortcut == shortcut && sharedPopupTip.anchor == screenAnchor && sharedPopupTip.side == side {
			sharedPopupTip.mu.Unlock()
			return
		}
		sharedPopupTip.gen++
		gen := sharedPopupTip.gen
		sharedPopupTip.label = label
		sharedPopupTip.shortcut = shortcut
		sharedPopupTip.anchor = screenAnchor
		sharedPopupTip.side = side
		warm := sharedPopupTip.visible || time.Since(sharedPopupTip.lastHide) < 350*time.Millisecond
		sharedPopupTip.mu.Unlock()

		if warm {
			sharedPopupTip.presentOnUI(gen)
			return
		}
		time.AfterFunc(260*time.Millisecond, func() {
			host.Post(func() {
				sharedPopupTip.presentOnUI(gen)
			})
		})
	})
}

// HidePopupTooltip immediately hides the shared floating hover tooltip.
//
//go:noinline
func HidePopupTooltip() {
	host.Post(func() {
		sharedPopupTip.mu.Lock()
		sharedPopupTip.gen++
		w := sharedPopupTip.win
		wasVis := sharedPopupTip.visible
		sharedPopupTip.visible = false
		sharedPopupTip.label = ""
		sharedPopupTip.shortcut = ""
		if wasVis {
			sharedPopupTip.lastHide = time.Now()
		}
		sharedPopupTip.mu.Unlock()
		if w != nil && !w.Closed() && wasVis {
			w.Hide()
		}
	})
}

func (m *popupTooltipMgr) ensureWindowOnUI() *host.Window {
	if m.win != nil && !m.win.Closed() {
		return m.win
	}
	th := theme.Current()
	w, err := host.NewWindow(host.WindowConfig{
		Title:              "SnipGlyph Tooltip",
		WidthDIP:           140,
		HeightDIP:          28,
		Frameless:          true,
		PopupStyle:         true,
		ToolWindow:         true,
		OwnedHidden:        true,
		TopMost:            true,
		NoActivate:         true,
		DisableTransitions: true,
		Backdrop:           host.BackdropOpaque,
		Dark:               th.Dark,
		Round:              host.RoundSmall,
		OpaqueBg:           th.Palette.TooltipBg,
		OnRender:           m.render,
	})
	if err != nil {
		return nil
	}
	host.SetExcludedFromCapture(w.HWND(), true)
	m.win = w
	return w
}

func (m *popupTooltipMgr) presentOnUI(gen uint64) {
	m.mu.Lock()
	if m.gen != gen || m.label == "" {
		m.mu.Unlock()
		return
	}
	lbl, sc, anchor, side := m.label, m.shortcut, m.anchor, m.side
	m.mu.Unlock()

	w := m.ensureWindowOnUI()
	if w == nil {
		return
	}
	dev := host.Device()
	if dev == nil {
		return
	}
	th := theme.Current()
	stLbl := gfx.TextStyle{Family: th.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter}
	lw, _ := dev.MeasureText(lbl, stLbl, 320, 32)
	totalWDIP := lw + 18
	if sc != "" {
		stKey := gfx.TextStyle{Family: th.FontSans, Size: 10.5, VAlign: gfx.VAlignCenter}
		kw, _ := dev.MeasureText(sc, stKey, 160, 28)
		totalWDIP += kw + 16
	}
	totalHDIP := float32(28)

	wa, dpi := host.WorkAreaForRect(anchor)
	if dpi <= 0 {
		dpi = w.DPI()
	}
	scale := float32(dpi) / 96.0
	wPx := int(totalWDIP*scale + 0.5)
	hPx := int(totalHDIP*scale + 0.5)
	gapPx := int(6*scale + 0.5)

	x := anchor.Min.X + (anchor.Dx()-wPx)/2
	y := anchor.Max.Y + gapPx
	switch side {
	case TooltipLeft, TooltipRight:
		y = anchor.Min.Y + (anchor.Dy()-hPx)/2
		left, right := anchor.Min.X-wPx-gapPx, anchor.Max.X+gapPx
		x = left
		if (side == TooltipRight && right+wPx <= wa.Max.X-6) || (side == TooltipLeft && left < wa.Min.X+6) {
			x = right
		}
		y = max(wa.Min.Y+4, min(y, wa.Max.Y-hPx-4))
	case TooltipAbove:
		y = anchor.Min.Y - hPx - gapPx
		if y < wa.Min.Y+4 {
			y = anchor.Max.Y + gapPx
		}
	default:
		if y+hPx > wa.Max.Y-4 {
			y = anchor.Min.Y - hPx - gapPx
		}
	}
	if x < wa.Min.X+6 {
		x = wa.Min.X + 6
	}
	if x+wPx > wa.Max.X-6 {
		x = wa.Max.X - wPx - 6
	}

	w.SetBoundsPx(x, y, max(32, wPx), max(22, hPx))
	m.mu.Lock()
	m.visible = true
	m.mu.Unlock()
	w.Show(false)
	w.SetTopMost(true) // in front of other topmost windows shown since, such as the one it describes
	w.Invalidate()
}

func (m *popupTooltipMgr) render(c *gfx.Canvas, _ time.Time) bool {
	m.mu.Lock()
	lbl, sc := m.label, m.shortcut
	m.mu.Unlock()

	th := theme.Current()
	pal := th.Palette
	b := c.Bounds()
	c.FillRect(b, pal.TooltipBg)
	c.StrokeRoundedRect(b, 5, pal.StrokeStrong, 1)

	stLbl := gfx.TextStyle{Family: th.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter}
	if sc == "" {
		c.DrawText(lbl, b.Inset(8, 0), stLbl, pal.Ink)
		return false
	}
	lw, _ := c.Device().MeasureText(lbl, stLbl, 320, 28)
	c.DrawText(lbl, gfx.Rect{X: 9, Y: 0, W: lw + 2, H: b.H}, stLbl, pal.Ink)

	stKey := gfx.TextStyle{Family: th.FontSans, Size: 10.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}
	kw, _ := c.Device().MeasureText(sc, stKey, 160, 24)
	capW := kw + 10
	capR := gfx.Rect{X: b.W - capW - 7, Y: (b.H - 18) * 0.5, W: capW, H: 18}
	c.FillRoundedRect(capR, 4, pal.HoverStrong)
	c.StrokeRoundedRect(capR, 4, pal.Stroke, 1)
	c.DrawText(sc, capR, stKey, pal.Ink2)
	return false
}
