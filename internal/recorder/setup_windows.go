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

// SetupCallbacks connects the pre-recording panel to the app.
type SetupCallbacks struct {
	// OnStart runs on the UI thread with the chosen settings and should start recording.
	OnStart func(cfg Config)
}

// Choices offered by the setup panel, in display order.
var (
	setupFPS       = []int{15, 24, 30, 60}
	setupQualities = []QualityPreset{QualityLight, QualityStandard, QualityOriginal}
	setupDelays    = []int{0, 3, 5, 10}
	setupModes     = []Mode{ModeNormal, ModeQuickMP4}
)

const (
	setupW       = 400
	setupHeaderH = 48
	setupSegRowH = 40
	setupTogRowH = 36
	setupFooterH = 60
	setupH       = setupHeaderH + 6 + 4*setupSegRowH + 3*setupTogRowH + 6 + setupFooterH
)

// Setup is the panel shown before recording: it frames the region and lets the user
// pick the frame rate, quality, countdown, output and audio, then start or cancel.
type Setup struct {
	rect       capture.Rect
	cfg        Config
	cb         SetupCallbacks
	maskWin    *host.Window
	maskOrigin image.Point
	win        *host.Window
	done       bool

	fps, quality, delay, mode *widget.SegmentedControl
	sysAudio, mic, input      *widget.Toggle
	startBt, cancelBt         widget.Button
}

// OpenSetup shows the setup panel for rect, preselecting cfg. UI thread.
func OpenSetup(rect capture.Rect, cfg Config, cb SetupCallbacks) (*Setup, error) {
	if rect.Dx() < 16 || rect.Dy() < 16 {
		return nil, fmt.Errorf("recorder: invalid capture rect %dx%d", rect.Dx(), rect.Dy())
	}
	s := newSetup(rect, cfg, cb)
	s.maskWin, s.maskOrigin = openRegionMask(s.renderMask)
	th := theme.Current()
	w, err := host.NewWindow(host.WindowConfig{
		Title:       "SnipGlyph Recorder Setup",
		WidthDIP:    setupW,
		HeightDIP:   setupH,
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
	b := boundsNearRegion(rect, setupW, setupH, w.DPI())
	w.SetBoundsPx(b.Min.X, b.Min.Y, b.Dx(), b.Dy())
	if s.maskWin != nil {
		s.maskWin.Show(false)
	}
	w.FadeShow(true, th.ReducedMotion)
	host.ForceForeground(w.HWND())
	return s, nil
}

// newSetup builds the panel's controls preset from cfg, without opening windows.
func newSetup(rect capture.Rect, cfg Config, cb SetupCallbacks) *Setup {
	s := &Setup{rect: rect, cfg: cfg, cb: cb}
	s.fps = widget.NewSegmentedControl([]string{"15", "24", "30", "60"}, nearestIndex(setupFPS, cfg.FPS))
	s.quality = widget.NewSegmentedControl([]string{i18n.Tr("轻量"), i18n.Tr("标准"), i18n.Tr("原画")}, indexOf(setupQualities, cfg.Quality, 1))
	s.delay = widget.NewSegmentedControl([]string{i18n.Tr("无"), i18n.Tr("3 秒"), i18n.Tr("5 秒"), i18n.Tr("10 秒")}, nearestIndex(setupDelays, cfg.DelaySec))
	s.mode = widget.NewSegmentedControl([]string{i18n.Tr("剪辑后导出"), i18n.Tr("直接保存 MP4")}, indexOf(setupModes, cfg.Mode, 0))
	s.sysAudio = widget.NewToggle(cfg.RecordSystemAudio)
	s.mic = widget.NewToggle(cfg.RecordMic)
	s.input = widget.NewToggle(cfg.RecordInputEvents)
	s.startBt = widget.Button{Kind: widget.ButtonPrimary, Icon: icons.RecordVideo, Text: i18n.Tr("开始录制"), OnClick: s.start}
	s.cancelBt = widget.Button{Kind: widget.ButtonStandard, Text: i18n.Tr("取消"), OnClick: s.cancel}
	return s
}

// Close dismisses the panel without recording. UI thread.
func (s *Setup) Close() {
	s.done = true
	if s.win != nil {
		s.win.Close()
		s.win = nil
	}
	if s.maskWin != nil {
		s.maskWin.Close()
		s.maskWin = nil
	}
}

// Chosen returns cfg updated with the panel's current choices.
func (s *Setup) Chosen() Config {
	cfg := s.cfg
	cfg.FPS = setupFPS[clampIndex(s.fps.Selected, len(setupFPS))]
	cfg.Quality = setupQualities[clampIndex(s.quality.Selected, len(setupQualities))]
	cfg.DelaySec = setupDelays[clampIndex(s.delay.Selected, len(setupDelays))]
	cfg.Mode = setupModes[clampIndex(s.mode.Selected, len(setupModes))]
	cfg.RecordSystemAudio = s.sysAudio.Checked
	cfg.RecordMic = s.mic.Checked
	cfg.RecordInputEvents = s.input.Checked
	return cfg
}

func (s *Setup) start() {
	if s.done {
		return
	}
	s.done = true
	// Recording opens its own mask and toolbar before this panel goes, so the frame never blinks.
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
	host.Post(s.Close)
}

// hitTest drags the panel by its header.
func (s *Setup) hitTest(_, y float32) host.HitResult {
	if y < setupHeaderH {
		return host.HitCaption
	}
	return host.HitClient
}

func (s *Setup) handleEvent(ev host.Event) {
	if s.done || s.win == nil {
		return
	}
	if ev.Kind == host.EventKeyDown {
		switch ev.VK {
		case 0x0D: // Enter
			s.start()
			return
		case 0x1B: // Esc
			s.cancel()
			return
		}
	}
	if ev.Kind == host.EventMouseMove {
		s.win.SetCursor(host.CursorArrow)
	}
	th := theme.Current()
	dirty := false
	for _, seg := range []*widget.SegmentedControl{s.fps, s.quality, s.delay, s.mode} {
		if _, d := seg.HandleEvent(s.win, ev, th); d {
			dirty = true
		}
	}
	for _, tg := range []*widget.Toggle{s.sysAudio, s.mic, s.input} {
		if _, d := tg.HandleEvent(s.win, ev, th); d {
			dirty = true
		}
	}
	for _, bt := range []*widget.Button{&s.startBt, &s.cancelBt} {
		if _, d := bt.HandleEvent(s.win, ev, th); d {
			dirty = true
		}
	}
	if dirty && s.win != nil {
		s.win.Invalidate()
	}
}

func (s *Setup) render(c *gfx.Canvas, now time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	w, h := c.Width(), c.Height()
	keep := false
	c.DrawFluentSurface(gfx.Rect{W: w, H: h}, 8, pal.Flyout, pal.StrokeStrong, pal.Bevel, th.Dark)

	// Header: title and region size; dragging it moves the panel.
	icons.Draw(c, icons.RecordVideo, gfx.Rect{X: 16, Y: (setupHeaderH - 18) * 0.5, W: 18, H: 18}, pal.Accent)
	c.DrawText(i18n.Tr("录屏设置"), gfx.Rect{X: 42, Y: 0, W: 180, H: setupHeaderH},
		gfx.TextStyle{Family: th.FontSans, Size: 14, Weight: 600, VAlign: gfx.VAlignCenter}, pal.Ink)
	c.DrawText(fmt.Sprintf("%d × %d", s.rect.Dx(), s.rect.Dy()), gfx.Rect{X: w - 196, Y: 0, W: 180, H: setupHeaderH},
		gfx.TextStyle{Family: th.FontMono, Size: 11.5, Align: gfx.AlignTrailing, VAlign: gfx.VAlignCenter, Tabular: true}, pal.Ink3)
	c.Line(16, setupHeaderH, w-16, setupHeaderH, pal.Stroke, 1, false)

	labelStyle := gfx.TextStyle{Family: th.FontSans, Size: 12.5, VAlign: gfx.VAlignCenter}
	y := float32(setupHeaderH + 6)
	const segW = 236
	for _, row := range []struct {
		label string
		seg   *widget.SegmentedControl
	}{
		{i18n.Tr("帧率"), s.fps},
		{i18n.Tr("画质"), s.quality},
		{i18n.Tr("倒计时"), s.delay},
		{i18n.Tr("录制完成后"), s.mode},
	} {
		c.DrawText(row.label, gfx.Rect{X: 16, Y: y, W: w - segW - 40, H: setupSegRowH}, labelStyle, pal.Ink2)
		row.seg.Bounds = gfx.Rect{X: w - 16 - segW, Y: y + 5, W: segW, H: setupSegRowH - 10}
		if row.seg.Draw(c, th, now) {
			keep = true
		}
		y += setupSegRowH
	}
	for _, row := range []struct {
		label string
		tog   *widget.Toggle
	}{
		{i18n.Tr("系统声音"), s.sysAudio},
		{i18n.Tr("麦克风"), s.mic},
		{i18n.Tr("记录键盘与鼠标"), s.input},
	} {
		c.DrawText(row.label, gfx.Rect{X: 16, Y: y, W: w - 100, H: setupTogRowH}, labelStyle, pal.Ink2)
		row.tog.Bounds = gfx.Rect{X: w - 16 - 40, Y: y + (setupTogRowH-20)*0.5, W: 40, H: 20}
		if row.tog.Draw(c, th, now) {
			keep = true
		}
		y += setupTogRowH
	}

	// Footer: keyboard hint and the two actions.
	footY := h - setupFooterH
	c.Line(16, footY, w-16, footY, pal.Stroke, 1, false)
	c.DrawText(i18n.Tr("Enter 开始 · Esc 取消"), gfx.Rect{X: 16, Y: footY, W: 160, H: setupFooterH},
		gfx.TextStyle{Family: th.FontSans, Size: 11, VAlign: gfx.VAlignCenter}, pal.Ink3)
	s.startBt.Bounds = gfx.Rect{X: w - 16 - 116, Y: footY + 14, W: 116, H: 32}
	s.cancelBt.Bounds = gfx.Rect{X: s.startBt.Bounds.X - 8 - 72, Y: footY + 14, W: 72, H: 32}
	if s.cancelBt.Draw(c, th, now) {
		keep = true
	}
	if s.startBt.Draw(c, th, now) {
		keep = true
	}
	return keep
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
