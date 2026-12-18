//go:build windows

package widget

import (
	"image"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
)

// MenuItem describes one entry in a Fluent floating context/tray menu.
type MenuItem struct {
	Text      string
	Shortcut  string
	Icon      icons.ID
	Primary   bool
	Checked   bool
	Disabled  bool
	Danger    bool
	Separator bool
	Submenu   []MenuItem
	OnClick   func()
}

// PopupMenu is a reusable GPU-rendered Fluent Acrylic/Mica popup menu window
// used for context menus and the system tray menu. Closes instantaneously on
// action or blur (matching Argus's snappy menu behavior).
const (
	menuFadeInDur  = 150 * time.Millisecond
	menuFadeOutDur = 110 * time.Millisecond
)

type PopupMenu struct {
	win        *host.Window
	subWin     *PopupMenu
	items      []MenuItem
	hotIdx     int
	rects      []gfx.Rect
	onClose    func()
	leftSlot   float32
	hasIcon    bool
	openUp     bool
	reusable   bool
	excluded   bool // hidden from screen capture (WDA_EXCLUDEFROMCAPTURE)
	baseXPx    int
	targetYPx  int
	travelPx   int
	lastPosYPx int
}

var (
	activeMenu          *PopupMenu
	cachedRootMenu      *PopupMenu
	lastMenuBlurCloseAt time.Time
	// menuOpening is set while ShowPopupMenu shows a menu: activating the menu window
	// deactivates its owner before activeMenu is set.
	menuOpening bool
)

// IsMenuOpen reports whether a floating Fluent PopupMenu is open (or opening, or fading in).
func IsMenuOpen() bool {
	return menuOpening || activeMenu != nil && activeMenu.win != nil && activeMenu.win.Visible()
}

// ConsumeMenuBlurDismiss reports whether the active menu began closing due to
// losing focus within d, and clears the timestamp once consumed so a rapid
// subsequent click can immediately reverse the fade back open.
func ConsumeMenuBlurDismiss(d time.Duration) bool {
	if !lastMenuBlurCloseAt.IsZero() && time.Since(lastMenuBlurCloseAt) < d {
		lastMenuBlurCloseAt = time.Time{}
		return true
	}
	return false
}

// MenuBlurDismissedWithin reports whether a menu closed within d because the activation went
// elsewhere (a click away from it), leaving the timestamp for ConsumeMenuBlurDismiss.
func MenuBlurDismissedWithin(d time.Duration) bool {
	return !lastMenuBlurCloseAt.IsZero() && time.Since(lastMenuBlurCloseAt) < d
}

// ActiveMenuWindow returns the host window of the currently open PopupMenu, or nil.
func ActiveMenuWindow() *host.Window {
	if activeMenu == nil {
		return nil
	}
	return activeMenu.win
}

// DismissActiveMenu hides any open floating Fluent menu immediately (used before
// actions like Screenshot OCR so the menu never appears in a capture).
func DismissActiveMenu() {
	if activeMenu != nil {
		activeMenu.Close()
	}
}

// dismissThenRun closes the menu and lets DWM drop it from the composed desktop before
// running cb. Menus stay visible to capture APIs (so RustDesk / screen sharing can show
// them), and actions such as Screenshot grab the screen right away.
func dismissThenRun(cb func()) {
	DismissActiveMenu()
	if cb != nil {
		host.DwmFlush()
		cb()
	}
}

// DismissActiveMenuAnimated smoothly dissolves any open floating Fluent menu.
func DismissActiveMenuAnimated() {
	if activeMenu != nil {
		activeMenu.DismissAnimated()
	}
}

// DisposeMenuCache destroys the reusable root GPU menu window on app shutdown.
func DisposeMenuCache() {
	DismissActiveMenu()
	if cachedRootMenu != nil {
		if cachedRootMenu.win != nil {
			cachedRootMenu.win.Close()
			cachedRootMenu.win = nil
		}
		cachedRootMenu = nil
	}
}

// ShowPopupMenu opens a Fluent GPU menu anchored at screenPtPx (physical pixels),
// reusing a single pre-allocated root GPU window for instant zero-stall opens
// and seamless mid-fade reversal on rapid tray toggling.
func ShowPopupMenu(screenPtPx image.Point, items []MenuItem, onClose func()) error {
	return showPopupMenu(screenPtPx, items, onClose, false)
}

// ShowCaptureExcludedPopupMenu is ShowPopupMenu for a window that is itself hidden from
// screen capture (the floating ball): its menu is hidden too, so a recording or a shared
// screen never shows a menu floating over nothing. Other menus stay visible to capture.
func ShowCaptureExcludedPopupMenu(screenPtPx image.Point, items []MenuItem, onClose func()) error {
	return showPopupMenu(screenPtPx, items, onClose, true)
}

func showPopupMenu(screenPtPx image.Point, items []MenuItem, onClose func(), excluded bool) error {
	menuOpening = true
	m, err := openMenuWindow(screenPtPx, items, true, onClose, excluded)
	menuOpening = false
	if err != nil {
		return err
	}
	activeMenu = m
	return nil
}

func openMenuWindow(anchorPx image.Point, items []MenuItem, isRoot bool, onClose func(), excluded bool) (*PopupMenu, error) {
	th := theme.Current()
	dev := host.Device()
	if dev == nil {
		return nil, nil
	}

	work, dpi := host.WorkAreaForPoint(anchorPx)
	scale := float32(dpi) / 96.0

	const padX float32 = 6
	const padY float32 = 6
	const itemH float32 = 30
	const sepH float32 = 9

	stText := gfx.TextStyle{Family: th.FontSans, Size: theme.BaseFontSize}
	stShort := gfx.TextStyle{Family: th.FontSans, Size: 11.5, Tabular: true}
	maxTextW := float32(120)
	maxShortW := float32(0)
	hasAnyIcon := false
	hasAnySub := false

	totalH := padY * 2
	for _, it := range items {
		if it.Separator {
			totalH += sepH
			continue
		}
		totalH += itemH
		if it.Icon != icons.None || it.Checked {
			hasAnyIcon = true
		}
		if len(it.Submenu) > 0 {
			hasAnySub = true
		}
		tw, _ := dev.MeasureText(it.Text, stText, 320, itemH)
		if tw > maxTextW {
			maxTextW = tw
		}
		if it.Shortcut != "" {
			sw, _ := dev.MeasureText(it.Shortcut, stShort, 180, itemH)
			if sw > maxShortW {
				maxShortW = sw
			}
		}
	}

	leftSlot := float32(12)
	if hasAnyIcon {
		leftSlot = 32
	}
	rightSlot := float32(14)
	if maxShortW > 0 {
		rightSlot = maxShortW + 28
	}
	if hasAnySub {
		rightSlot = max(rightSlot, 28)
	}
	wDIP := max(180, min(380, padX*2+leftSlot+maxTextW+rightSlot))
	hDIP := max(36, totalH)

	wPx := int(wDIP * scale)
	hPx := int(hDIP * scale)
	xPx := anchorPx.X
	yPx := anchorPx.Y
	openUp := false
	if xPx+wPx > work.Max.X-4 {
		xPx = anchorPx.X - wPx
	}
	if yPx+hPx > work.Max.Y-4 {
		yPx = anchorPx.Y - hPx
		openUp = true
	}
	xPx = max(work.Min.X+4, min(xPx, work.Max.X-wPx-4))
	yPx = max(work.Min.Y+4, min(yPx, work.Max.Y-hPx-4))

	travelPx := 0
	if !th.ReducedMotion {
		travelPx = int(10 * scale)
		if !openUp {
			travelPx = -travelPx
		}
	}

	backdrop := host.BackdropAcrylic
	if th.HostBackdrop == host.BackdropOpaque {
		backdrop = host.BackdropOpaque
	}

	var m *PopupMenu
	if isRoot && cachedRootMenu != nil && cachedRootMenu.win != nil && !cachedRootMenu.win.Closed() {
		m = cachedRootMenu
		if m.subWin != nil {
			m.subWin.Close()
			m.subWin = nil
		}
		if m.onClose != nil {
			prev := m.onClose
			m.onClose = nil
			prev()
		}
		m.win.SetTheme(th.Dark, backdrop, th.Palette.Flyout.WithAlpha(1))
	} else {
		m = &PopupMenu{reusable: isRoot}
		w, err := host.NewWindow(host.WindowConfig{
			Title:              "SnipGlyph Menu",
			WidthDIP:           int(wDIP),
			HeightDIP:          int(hDIP),
			PopupStyle:         true,
			Frameless:          true,
			ToolWindow:         true,
			DisableTransitions: true,
			TopMost:            true,
			Backdrop:           backdrop,
			Dark:               th.Dark,
			Round:              host.RoundDefault,
			OpaqueBg:           th.Palette.Flyout.WithAlpha(1),
			OnRender: func(c *gfx.Canvas, now time.Time) bool {
				return m.render(c, now)
			},
			OnEvent: func(ev host.Event) {
				m.handleEvent(ev, isRoot)
			},
		})
		if err != nil {
			return nil, err
		}
		m.win = w
		if isRoot {
			cachedRootMenu = m
		}
	}

	// The root window is reused across menus, so its capture state is set on every open.
	if m.excluded != excluded {
		host.SetExcludedFromCapture(m.win.HWND(), excluded)
		m.excluded = excluded
	}
	m.items = items
	m.hotIdx = -1
	m.onClose = onClose
	m.leftSlot = leftSlot
	m.hasIcon = hasAnyIcon
	m.openUp = openUp
	m.baseXPx = xPx
	m.targetYPx = yPx
	m.travelPx = travelPx

	wasOnScreen := m.win.ActuallyVisible()
	startY := yPx
	if !wasOnScreen {
		startY = max(work.Min.Y+2, min(yPx+travelPx, work.Max.Y-hPx-2))
		m.lastPosYPx = startY
		m.win.SetBoundsPx(xPx, startY, wPx, hPx)
	} else {
		m.win.SetBoundsPx(xPx, m.lastPosYPx, wPx, hPx)
		m.win.RenderNow()
	}

	glide := func(eased float32, entering bool) {
		if m.win == nil || m.travelPx == 0 {
			return
		}
		var dy int
		if entering {
			dy = int(float32(m.travelPx) * (1 - eased))
		} else {
			dy = int(float32(m.travelPx) * 0.6 * eased)
		}
		ny := m.targetYPx + dy
		if ny != m.lastPosYPx {
			m.lastPosYPx = ny
			m.win.SetPosition(m.baseXPx, ny)
		}
	}
	m.win.FadeShowCustom(isRoot, th.ReducedMotion, menuFadeInDur, glide)
	return m, nil
}

func (m *PopupMenu) DismissAnimated() {
	if m.subWin != nil {
		m.subWin.Close()
		m.subWin = nil
	}
	if m.win == nil || !m.win.ActuallyVisible() {
		m.finishNotifyClose()
		return
	}
	glideOut := func(eased float32, _ bool) {
		if m.win == nil || m.travelPx == 0 {
			return
		}
		ny := m.targetYPx + int(float32(m.travelPx)*0.6*eased)
		if ny != m.lastPosYPx {
			m.lastPosYPx = ny
			m.win.SetPosition(m.baseXPx, ny)
		}
	}
	if m.reusable {
		m.win.FadeHideCustom(theme.Current().ReducedMotion, menuFadeOutDur, glideOut, func() {
			if m.win != nil && m.win.Visible() {
				return
			}
			m.finishNotifyClose()
		})
	} else {
		m.Close()
	}
}

func (m *PopupMenu) finishNotifyClose() {
	if activeMenu == m && (m.win == nil || !m.win.Visible()) {
		activeMenu = nil
	}
	if m.onClose != nil {
		cb := m.onClose
		m.onClose = nil
		cb()
	}
}

func (m *PopupMenu) Close() {
	if m.subWin != nil {
		m.subWin.Close()
		m.subWin = nil
	}
	if activeMenu == m {
		activeMenu = nil
	}
	if m.win != nil {
		if m.reusable {
			m.win.Hide()
		} else {
			m.win.Close()
			m.win = nil
		}
	}
	if m.onClose != nil {
		cb := m.onClose
		m.onClose = nil
		cb()
	}
}

func (m *PopupMenu) handleEvent(ev host.Event, isRoot bool) {
	switch ev.Kind {
	case host.EventDeactivate:
		// Hiding the menu (an item was chosen, Esc) deactivates it too; that is no blur dismiss.
		if m.win == nil || !m.win.Visible() {
			return
		}
		// If activating our own submenu, keep root open; otherwise dismiss.
		if m.subWin != nil && m.subWin.win != nil && host.ForegroundWindow() == m.subWin.win.HWND() {
			return
		}
		lastMenuBlurCloseAt = time.Now()
		if isRoot {
			m.DismissAnimated()
		} else if activeMenu != nil {
			activeMenu.DismissAnimated()
		}

	case host.EventMouseMove:
		idx := m.hitItem(ev.X, ev.Y)
		if idx != m.hotIdx {
			m.hotIdx = idx
			m.win.Invalidate()
			m.syncSubmenu(idx)
		}
		if idx >= 0 && !m.items[idx].Disabled && !m.items[idx].Separator {
			m.win.SetCursor(host.CursorHand)
		} else {
			m.win.SetCursor(host.CursorArrow)
		}

	case host.EventMouseLeave:
		if m.subWin == nil && m.hotIdx != -1 {
			m.hotIdx = -1
			m.win.Invalidate()
		}

	case host.EventMouseUp:
		if ev.Button != host.ButtonLeft {
			return
		}
		idx := m.hitItem(ev.X, ev.Y)
		if idx >= 0 && idx < len(m.items) {
			it := m.items[idx]
			if it.Separator || it.Disabled {
				return
			}
			if len(it.Submenu) > 0 {
				m.syncSubmenu(idx)
				return
			}
			dismissThenRun(it.OnClick)
		}

	case host.EventKeyDown:
		switch ev.VK {
		case 0x1B: // Esc
			DismissActiveMenuAnimated()
		case 0x26: // Up
			m.moveHot(-1)
		case 0x28: // Down
			m.moveHot(1)
		case 0x0D: // Enter
			if m.hotIdx >= 0 && m.hotIdx < len(m.items) {
				it := m.items[m.hotIdx]
				if !it.Separator && !it.Disabled && it.OnClick != nil {
					dismissThenRun(it.OnClick)
				}
			}
		}
	}
}

func (m *PopupMenu) moveHot(dir int) {
	n := len(m.items)
	if n == 0 {
		return
	}
	cur := m.hotIdx
	for range n {
		cur = (cur + dir + n) % n
		if !m.items[cur].Separator && !m.items[cur].Disabled {
			m.hotIdx = cur
			m.win.Invalidate()
			return
		}
	}
}

func (m *PopupMenu) syncSubmenu(idx int) {
	if m.subWin != nil {
		m.subWin.Close()
		m.subWin = nil
	}
	if idx < 0 || idx >= len(m.items) || len(m.items[idx].Submenu) == 0 || m.items[idx].Disabled {
		return
	}
	if idx >= len(m.rects) {
		return
	}
	wr := m.win.BoundsPx()
	scale := float32(m.win.DPI()) / 96.0
	anchor := image.Pt(wr.Max.X-2, wr.Min.Y+int(m.rects[idx].Y*scale))
	sub, err := openMenuWindow(anchor, m.items[idx].Submenu, false, nil, m.excluded)
	if err == nil {
		m.subWin = sub
	}
}

func (m *PopupMenu) hitItem(x, y float32) int {
	for i, r := range m.rects {
		if r.Contains(x, y) {
			return i
		}
	}
	return -1
}

func (m *PopupMenu) render(c *gfx.Canvas, now time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	leftSlot := m.leftSlot
	hasIcon := m.hasIcon

	bounds := c.Bounds()
	bg := pal.Flyout
	if th.Transparent {
		bg = pal.Flyout.WithAlpha(0.82)
	}
	c.FillRect(bounds, bg)
	c.StrokeRoundedRect(bounds, theme.RadiusWindow, pal.StrokeStrong, 1)

	c.PushClip(bounds.Inset(1, 2))

	const padX float32 = 5
	const itemH float32 = 30
	const sepH float32 = 9
	y := float32(6)

	m.rects = m.rects[:0]
	for i, it := range m.items {
		if it.Separator {
			m.rects = append(m.rects, gfx.Rect{})
			cy := y + sepH*0.5
			c.Line(10, cy, bounds.W-10, cy, pal.Stroke, 1, false)
			y += sepH
			continue
		}
		ir := gfx.Rect{X: padX, Y: y, W: bounds.W - 2*padX, H: itemH}
		m.rects = append(m.rects, ir)

		if i == m.hotIdx && !it.Disabled {
			hl := pal.HoverStrong
			if it.Danger {
				hl = pal.Danger.WithAlpha(0.14)
			}
			c.FillRoundedRect(ir, 5, hl)
		}

		fg := pal.Ink
		if it.Danger {
			fg = pal.Danger
		}
		if it.Disabled {
			fg = pal.Ink3
		}

		if hasIcon {
			ic := it.Icon
			if it.Checked {
				ic = icons.Check
			}
			if ic != icons.None {
				icCol := pal.Ink2
				if it.Checked || it.Primary {
					icCol = pal.Accent
				} else if it.Danger {
					icCol = pal.Danger
				}
				if it.Disabled {
					icCol = pal.Ink3
				}
				icons.Draw(c, ic, gfx.Rect{X: ir.X + 8, Y: ir.Y + (itemH-14)*0.5, W: 14, H: 14}, icCol)
			}
		}

		textX := ir.X + leftSlot
		textRight := ir.Right() - 10
		if len(it.Submenu) > 0 {
			icons.Draw(c, icons.ChevronRight, gfx.Rect{X: ir.Right() - 18, Y: ir.Y + (itemH-12)*0.5, W: 12, H: 12}, pal.Ink3)
			textRight -= 18
		} else if it.Shortcut != "" {
			sw, _ := c.Device().MeasureText(it.Shortcut, gfx.TextStyle{Family: th.FontSans, Size: 11, Tabular: true}, 160, itemH)
			sr := gfx.Rect{X: ir.Right() - sw - 10, Y: ir.Y, W: sw + 4, H: itemH}
			c.DrawText(it.Shortcut, sr, gfx.TextStyle{
				Family:  th.FontSans,
				Size:    11,
				Align:   gfx.AlignTrailing,
				VAlign:  gfx.VAlignCenter,
				Tabular: true,
			}, pal.Ink3)
			textRight = sr.X - 8
		}

		weight := com.DWRITE_FONT_WEIGHT_REGULAR
		if it.Primary {
			weight = com.DWRITE_FONT_WEIGHT_MEDIUM
		}
		c.DrawText(it.Text, gfx.Rect{X: textX, Y: ir.Y, W: max(1, textRight-textX), H: itemH}, gfx.TextStyle{
			Family:   th.FontSans,
			Size:     theme.BaseFontSize,
			Weight:   weight,
			VAlign:   gfx.VAlignCenter,
			Ellipsis: true,
		}, fg)
		y += itemH
	}
	c.PopClip()
	return false
}
