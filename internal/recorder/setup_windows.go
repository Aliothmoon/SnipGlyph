//go:build windows

package recorder

import (
	"fmt"
	"image"
	"time"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
)

// SetupCallbacks connects the pre-recording bar to the app.
type SetupCallbacks struct {
	// OnStart runs on the UI thread with the chosen settings and should start recording.
	OnStart func(cfg Config)
}

// Choices offered by the setup bar, in menu order.
var (
	setupFPS       = []int{15, 24, 30, 60}
	setupQualities = []QualityPreset{QualityLight, QualityStandard, QualityOriginal}
	setupDelays    = []int{0, 3, 5, 10}
	setupModes     = []Mode{ModeNormal, ModeQuickMP4}
)

const (
	setupBarH    = 42 // same as the recording toolbar
	setupGripW   = 24
	setupIconBtW = 30
)

// setupPart is one clickable piece of the bar, laid out once when it opens.
type setupPart struct {
	id   string
	x, w float32
}

// Setup is the compact bar shown before recording: it frames the region and lets the
// user pick the frame rate, quality, countdown, output and audio, then start or cancel.
type Setup struct {
	rect       capture.Rect
	cfg        Config
	cb         SetupCallbacks
	maskWin    *host.Window
	maskOrigin image.Point
	win        *host.Window
	done       bool

	fpsIdx, qualIdx, delayIdx, modeIdx int
	sysAudio, mic, input               bool

	parts []setupPart
	width float32
	hot   string
}

// OpenSetup shows the setup bar for rect, preselecting cfg. UI thread.
func OpenSetup(rect capture.Rect, cfg Config, cb SetupCallbacks) (*Setup, error) {
	if rect.Dx() < 16 || rect.Dy() < 16 {
		return nil, fmt.Errorf("recorder: invalid capture rect %dx%d", rect.Dx(), rect.Dy())
	}
	s := newSetup(rect, cfg, cb)
	if dev := host.Device(); dev != nil {
		s.layout(func(text string, st gfx.TextStyle) float32 {
			w, _ := dev.MeasureText(text, st, 400, setupBarH)
			return w
		})
	}
	s.maskWin, s.maskOrigin = openRegionMask(s.renderMask)
	th := theme.Current()
	barW := int(s.width + 0.5)
	w, err := host.NewWindow(host.WindowConfig{
		Title:       "SnipGlyph Recorder Setup",
		WidthDIP:    barW,
		HeightDIP:   setupBarH,
		Frameless:   true,
		PopupStyle:  true,
		ToolWindow:  true,
		OwnedHidden: true,
		TopMost:     true,
		Backdrop:    host.BackdropAcrylic,
		Dark:        th.Dark,
		Round:       host.RoundDefault,
		OnHitTest:   s.hitTest,
		OnRender:    s.render,
		OnEvent:     s.handleEvent,
		OnDestroy:   func() { widget.HidePopupTooltip() },
		OnCloseRequest: func() bool {
			s.cancel()
			return false
		},
	})
	if err != nil {
		if s.maskWin != nil {
			s.maskWin.Close()
		}
		return nil, err
	}
	s.win = w
	b := boundsNearRegion(rect, barW, setupBarH, w.DPI())
	w.SetBoundsPx(b.Min.X, b.Min.Y, b.Dx(), b.Dy())
	if s.maskWin != nil {
		s.maskWin.Show(false)
	}
	w.FadeShow(true, th.ReducedMotion)
	host.ForceForeground(w.HWND())
	return s, nil
}

// newSetup presets the bar's choices from cfg without opening windows.
func newSetup(rect capture.Rect, cfg Config, cb SetupCallbacks) *Setup {
	s := &Setup{
		rect:     rect,
		cfg:      cfg,
		cb:       cb,
		fpsIdx:   nearestIndex(setupFPS, cfg.FPS),
		qualIdx:  indexOf(setupQualities, cfg.Quality, 1),
		delayIdx: nearestIndex(setupDelays, cfg.DelaySec),
		modeIdx:  indexOf(setupModes, cfg.Mode, 0),
		sysAudio: cfg.RecordSystemAudio,
		mic:      cfg.RecordMic,
		input:    cfg.RecordInputEvents,
	}
	// Rough metrics until OpenSetup measures the real text.
	s.layout(func(text string, _ gfx.TextStyle) float32 { return float32(len([]rune(text))) * 12 })
	return s
}

// Close dismisses the bar without recording. UI thread.
func (s *Setup) Close() {
	s.done = true
	widget.HidePopupTooltip()
	if s.win != nil {
		s.win.Close()
		s.win = nil
	}
	if s.maskWin != nil {
		s.maskWin.Close()
		s.maskWin = nil
	}
}

// Chosen returns cfg updated with the bar's current choices.
func (s *Setup) Chosen() Config {
	cfg := s.cfg
	cfg.FPS = setupFPS[clampIndex(s.fpsIdx, len(setupFPS))]
	cfg.Quality = setupQualities[clampIndex(s.qualIdx, len(setupQualities))]
	cfg.DelaySec = setupDelays[clampIndex(s.delayIdx, len(setupDelays))]
	cfg.Mode = setupModes[clampIndex(s.modeIdx, len(setupModes))]
	cfg.RecordSystemAudio = s.sysAudio
	cfg.RecordMic = s.mic
	cfg.RecordInputEvents = s.input
	return cfg
}

func (s *Setup) start() {
	if s.done {
		return
	}
	s.done = true
	widget.DismissActiveMenu()
	// Recording opens its own mask and toolbar before this bar goes, so the frame never blinks.
	if s.cb.OnStart != nil {
		s.cb.OnStart(s.Chosen())
	}
	host.Post(s.Close)
}

func (s *Setup) cancel() {
	if s.done {
		return
	}
	s.done = true
	widget.DismissActiveMenu()
	host.Post(s.Close)
}

// chip returns the options, current index, tooltip and leading icon of the chip with id.
func (s *Setup) chip(id string) (labels []string, cur *int, tip string, icon icons.ID) {
	switch id {
	case "fps":
		labels = make([]string, len(setupFPS))
		for i, f := range setupFPS {
			labels[i] = i18n.Trf("%d 帧", f)
		}
		return labels, &s.fpsIdx, i18n.Tr("帧率"), icons.None
	case "quality":
		return []string{i18n.Tr("轻量画质"), i18n.Tr("标准画质"), i18n.Tr("原画质")}, &s.qualIdx, i18n.Tr("画质"), icons.None
	case "delay":
		return []string{i18n.Tr("立即开始"), i18n.Tr("3 秒"), i18n.Tr("5 秒"), i18n.Tr("10 秒")}, &s.delayIdx, i18n.Tr("开始前倒计时"), icons.History
	case "mode":
		return []string{i18n.Tr("剪辑后导出"), i18n.Tr("直接存 MP4")}, &s.modeIdx, i18n.Tr("录制完成后"), icons.None
	}
	return nil, nil, "", icons.None
}

func setupChipStyle() gfx.TextStyle {
	return gfx.TextStyle{Family: theme.Current().FontSans, Size: 12, Weight: 500, VAlign: gfx.VAlignCenter}
}

func setupStartStyle() gfx.TextStyle {
	return gfx.TextStyle{Family: theme.Current().FontSans, Size: 12, Weight: 600, VAlign: gfx.VAlignCenter}
}

// layout sizes every part from measured text and sets the bar width.
// Chips are as wide as their longest option, so picking one never shifts the bar.
func (s *Setup) layout(measure func(string, gfx.TextStyle) float32) {
	s.parts = s.parts[:0]
	x := float32(setupGripW)
	for _, id := range []string{"fps", "quality", "delay", "mode"} {
		labels, _, _, icon := s.chip(id)
		var textW float32
		for _, l := range labels {
			textW = max(textW, measure(l, setupChipStyle()))
		}
		w := 9 + textW + 4 + 10 + 7 // padding, text, gap, chevron, padding
		if icon != icons.None {
			w += 14 + 5
		}
		s.parts = append(s.parts, setupPart{id: id, x: x, w: w})
		x += w + 2
	}
	x += 9 // divider
	for _, id := range []string{"sys", "mic", "input"} {
		s.parts = append(s.parts, setupPart{id: id, x: x, w: setupIconBtW})
		x += setupIconBtW + 2
	}
	x += 9 // divider
	startW := 26 + measure(i18n.Tr("开始录制"), setupStartStyle()) + 11
	s.parts = append(s.parts, setupPart{id: "start", x: x, w: startW})
	x += startW + 4
	s.parts = append(s.parts, setupPart{id: "cancel", x: x, w: setupIconBtW})
	s.width = x + setupIconBtW + 6
}

func partRect(p setupPart) gfx.Rect {
	return gfx.Rect{X: p.x, Y: 6, W: p.w, H: setupBarH - 12}
}

func (s *Setup) partAt(x, y float32) (setupPart, bool) {
	for _, p := range s.parts {
		if partRect(p).Contains(x, y) {
			return p, true
		}
	}
	return setupPart{}, false
}

func (s *Setup) tooltip(id string) (tip, hk string) {
	onOff := func(on bool) string {
		if on {
			return i18n.Tr("已开启")
		}
		return i18n.Tr("已关闭")
	}
	switch id {
	case "sys":
		return i18n.Tr("系统声音") + " · " + onOff(s.sysAudio), ""
	case "mic":
		return i18n.Tr("麦克风") + " · " + onOff(s.mic), ""
	case "input":
		return i18n.Tr("记录键盘与鼠标") + " · " + onOff(s.input), ""
	case "start":
		return i18n.Tr("开始录制"), "Enter"
	case "cancel":
		return i18n.Tr("取消"), "Esc"
	}
	_, _, tip, _ = s.chip(id)
	return tip, ""
}

// hitTest drags the bar by its grip.
func (s *Setup) hitTest(x, _ float32) host.HitResult {
	if x < setupGripW {
		return host.HitCaption
	}
	return host.HitClient
}

func (s *Setup) handleEvent(ev host.Event) {
	if s.done || s.win == nil {
		return
	}
	switch ev.Kind {
	case host.EventKeyDown:
		switch ev.VK {
		case 0x0D: // Enter
			s.start()
		case 0x1B: // Esc
			s.cancel()
		}
	case host.EventMouseMove:
		p, ok := s.partAt(ev.X, ev.Y)
		if ok {
			s.win.SetCursor(host.CursorHand)
		} else {
			s.win.SetCursor(host.CursorArrow)
		}
		if p.id != s.hot {
			s.hot = p.id
			s.showTooltip(p, ok)
			s.win.Invalidate()
		}
	case host.EventMouseLeave:
		if s.hot != "" {
			s.hot = ""
			s.win.Invalidate()
		}
		widget.HidePopupTooltip()
	case host.EventMouseDown:
		widget.HidePopupTooltip()
		if ev.Button != host.ButtonLeft {
			return
		}
		p, ok := s.partAt(ev.X, ev.Y)
		if !ok {
			return
		}
		switch p.id {
		case "sys":
			s.sysAudio = !s.sysAudio
		case "mic":
			s.mic = !s.mic
		case "input":
			s.input = !s.input
		case "start":
			s.start()
			return
		case "cancel":
			s.cancel()
			return
		default:
			s.openChipMenu(p)
			return
		}
		s.showTooltip(p, true)
		s.win.Invalidate()
	}
}

func (s *Setup) showTooltip(p setupPart, ok bool) {
	if !ok || s.win == nil {
		widget.HidePopupTooltip()
		return
	}
	tip, hk := s.tooltip(p.id)
	wb := s.win.BoundsPx()
	sc := float32(s.win.DPI()) / 96.0
	r := partRect(p)
	widget.ShowPopupTooltip(image.Rect(
		wb.Min.X+int(r.X*sc), wb.Min.Y+int(r.Y*sc),
		wb.Min.X+int(r.Right()*sc), wb.Min.Y+int(r.Bottom()*sc),
	), tip, hk)
}

// openChipMenu lists a chip's options under it; picking one updates the chip.
func (s *Setup) openChipMenu(p setupPart) {
	labels, cur, _, _ := s.chip(p.id)
	if cur == nil {
		return
	}
	items := make([]widget.MenuItem, len(labels))
	for i, l := range labels {
		items[i] = widget.MenuItem{Text: l, Checked: i == *cur, OnClick: func() {
			*cur = i
			if s.win != nil {
				s.win.Invalidate()
			}
		}}
	}
	wb := s.win.BoundsPx()
	sc := float32(s.win.DPI()) / 96.0
	anchor := image.Pt(wb.Min.X+int(p.x*sc), wb.Max.Y+int(4*sc))
	_ = widget.ShowPopupMenu(anchor, items, func() {
		// Take the keyboard back so Enter / Esc keep working.
		if !s.done && s.win != nil {
			host.ForceForeground(s.win.HWND())
		}
	})
}

func (s *Setup) render(c *gfx.Canvas, _ time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	w, h := c.Width(), c.Height()
	c.DrawFluentSurface(gfx.Rect{W: w, H: h}, 8, pal.Flyout, pal.StrokeStrong, pal.Bevel, th.Dark)
	icons.Draw(c, icons.GripDots, gfx.Rect{X: 7, Y: (h - 14) * 0.5, W: 14, H: 14}, pal.Ink3)

	chipStyle := setupChipStyle()
	for _, p := range s.parts {
		r := partRect(p)
		hot := s.hot == p.id
		switch p.id {
		case "sys", "mic", "input":
			var on bool
			var ic icons.ID
			switch p.id {
			case "sys":
				on, ic = s.sysAudio, icons.Speaker
				if !on {
					ic = icons.SpeakerMute
				}
			case "mic":
				on, ic = s.mic, icons.Mic
				if !on {
					ic = icons.MicOff
				}
			default:
				on, ic = s.input, icons.Keyboard
			}
			fg := pal.Ink3
			if on {
				c.FillRoundedRect(r, 5, pal.Accent.WithAlpha(0.16))
				fg = pal.Accent
			}
			if hot {
				c.FillRoundedRect(r, 5, pal.Hover)
			}
			icons.Draw(c, ic, gfx.Rect{X: r.X + (r.W-16)*0.5, Y: r.Y + (r.H-16)*0.5, W: 16, H: 16}, fg)
		case "start":
			bg := gfx.RGBA(220, 38, 38, 1)
			if hot {
				bg = gfx.RGBA(239, 68, 68, 1)
			}
			c.FillRoundedRect(r, 5, bg)
			white := gfx.Hex(0xFFFFFF, 1)
			c.FillCircle(r.X+15, r.Y+r.H*0.5, 4.5, white)
			c.DrawText(i18n.Tr("开始录制"), gfx.Rect{X: r.X + 26, Y: r.Y, W: r.W - 26, H: r.H}, setupStartStyle(), white)
		case "cancel":
			fg := pal.Ink2
			if hot {
				c.FillRoundedRect(r, 5, pal.Danger.MulAlpha(0.18))
				fg = pal.Danger
			}
			icons.Draw(c, icons.Close, gfx.Rect{X: r.X + (r.W-14)*0.5, Y: r.Y + (r.H-14)*0.5, W: 14, H: 14}, fg)
		default:
			labels, cur, _, icon := s.chip(p.id)
			if hot {
				c.FillRoundedRect(r, 5, pal.HoverStrong)
			}
			x := r.X + 9
			if icon != icons.None {
				icons.Draw(c, icon, gfx.Rect{X: x, Y: r.Y + (r.H-14)*0.5, W: 14, H: 14}, pal.Ink2)
				x += 14 + 5
			}
			c.DrawText(labels[clampIndex(*cur, len(labels))], gfx.Rect{X: x, Y: r.Y, W: r.Right() - x - 17, H: r.H}, chipStyle, pal.Ink)
			icons.Draw(c, icons.ChevronDown, gfx.Rect{X: r.Right() - 17, Y: r.Y + (r.H-10)*0.5, W: 10, H: 10}, pal.Ink3)
		}
	}
	// Dividers before the switches and before the actions.
	for _, p := range s.parts {
		if p.id == "sys" || p.id == "start" {
			c.Line(p.x-5.5, 11, p.x-5.5, h-11, pal.Stroke, 1, false)
		}
	}
	return false
}

func (s *Setup) renderMask(c *gfx.Canvas, _ time.Time) bool {
	if s.maskWin == nil {
		return false
	}
	drawRegionMask(c, s.maskWin.DPI(), s.rect, s.maskOrigin, regionAccentBlue,
		i18n.Trf("录屏区域  %d×%d", s.rect.Dx(), s.rect.Dy()))
	return false
}

// nearestIndex returns the index of the value in vals closest to v.
func nearestIndex(vals []int, v int) int {
	best := 0
	for i, x := range vals {
		if abs(x-v) < abs(vals[best]-v) {
			best = i
		}
	}
	return best
}

func indexOf[T comparable](vals []T, v T, fallback int) int {
	for i, x := range vals {
		if x == v {
			return i
		}
	}
	return fallback
}

func clampIndex(i, n int) int {
	return max(0, min(i, n-1))
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
