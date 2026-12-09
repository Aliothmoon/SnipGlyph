//go:build windows

package recorder

import (
	"fmt"
	"image"
	"math"
	"time"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
)

const (
	meterFlyoutW = 224
	meterFlyoutH = 92
)

// audioMeterFlyout is a compact pure-Acrylic hover popover attached to the Setup bar's
// system-audio or microphone toggle. It streams live WASAPI peak levels, flags clipping
// (>= 0 dB), and adjusts gain in [-24 dB, +24 dB] without enlarging the 42 DIP bar.
type audioMeterFlyout struct {
	owner    *Setup
	loopback bool
	win      *host.Window
	mon      *AudioLevelMonitor

	dragging   bool
	hovered    bool
	sliderRect gfx.Rect
	clipUntil  time.Time
	closeTimer *time.Timer
	lastClick  time.Time
}

func (s *Setup) openAudioMeter(p setupPart, loopback bool) {
	if s.done || s.win == nil {
		return
	}
	if s.meter != nil {
		s.meter.cancelClose()
		if s.meter.loopback == loopback {
			return
		}
		s.closeAudioMeter()
	}
	f := &audioMeterFlyout{
		owner:    s,
		loopback: loopback,
	}
	gainFn := func() float64 {
		if loopback {
			return s.sysGain
		}
		return s.micGain
	}
	f.mon = StartAudioLevelMonitor(loopback, gainFn)

	th := theme.Current()
	w, err := host.NewWindow(host.WindowConfig{
		Title:       "SnipGlyph Audio Meter",
		WidthDIP:    meterFlyoutW,
		HeightDIP:   meterFlyoutH,
		Frameless:   true,
		PopupStyle:  true,
		ToolWindow:  true,
		OwnedHidden: true,
		TopMost:     true,
		Backdrop:    host.BackdropAcrylic,
		Dark:        th.Dark,
		Round:       host.RoundDefault,
		OnRender:    f.render,
		OnEvent:     f.handleEvent,
	})
	if err != nil {
		f.mon.Close()
		return
	}
	f.win = w
	wb := s.win.BoundsPx()
	sc := float32(s.win.DPI()) / 96.0
	pr := partRect(p)
	btnCX := wb.Min.X + int((pr.X+pr.W*0.5)*sc)
	fw := int(float32(meterFlyoutW) * sc)
	fh := int(float32(meterFlyoutH) * sc)
	fx := btnCX - fw/2
	fy := wb.Min.Y - fh - int(6*sc)
	if fy < s.bounds.Top+4 {
		fy = wb.Max.Y + int(6*sc)
	}
	if fx < s.bounds.Left+4 {
		fx = s.bounds.Left + 4
	}
	if fx+fw > s.bounds.Right-4 {
		fx = s.bounds.Right - 4 - fw
	}
	w.SetBoundsPx(fx, fy, fw, fh)
	w.Show(false)
	s.meter = f
}

func (s *Setup) scheduleCloseAudioMeter() {
	if s.meter == nil {
		return
	}
	f := s.meter
	f.cancelClose()
	f.closeTimer = time.AfterFunc(260*time.Millisecond, func() {
		host.Post(func() {
			if s.meter == f && !f.hovered && !f.dragging {
				if (f.loopback && s.hot == "sys") || (!f.loopback && s.hot == "mic") {
					return
				}
				s.closeAudioMeter()
			}
		})
	})
}

func (s *Setup) closeAudioMeter() {
	if s.meter == nil {
		return
	}
	f := s.meter
	s.meter = nil
	f.cancelClose()
	if f.mon != nil {
		f.mon.Close()
		f.mon = nil
	}
	if f.win != nil {
		f.win.Close()
		f.win = nil
	}
}

func (f *audioMeterFlyout) cancelClose() {
	if f.closeTimer != nil {
		f.closeTimer.Stop()
		f.closeTimer = nil
	}
}

func (f *audioMeterFlyout) currentGain() float64 {
	if f.loopback {
		return f.owner.sysGain
	}
	return f.owner.micGain
}

func (f *audioMeterFlyout) setGainDB(db float64) {
	lin := GainDBToLinear(db)
	if f.loopback {
		f.owner.sysGain = lin
		f.owner.sysGainChanged = true
	} else {
		f.owner.micGain = lin
		f.owner.micGainChanged = true
	}
	if f.win != nil {
		f.win.Invalidate()
	}
}

func (f *audioMeterFlyout) setGainFromX(x float32) {
	if f.sliderRect.W <= 1 {
		return
	}
	t := float64((x - f.sliderRect.X) / f.sliderRect.W)
	if t < 0 {
		t = 0
	}
	if t > 1 {
		t = 1
	}
	db := math.Round(-24.0 + t*48.0)
	f.setGainDB(db)
}

func (f *audioMeterFlyout) handleEvent(ev host.Event) {
	switch ev.Kind {
	case host.EventMouseMove:
		f.hovered = true
		f.cancelClose()
		if f.dragging {
			f.setGainFromX(ev.X)
			return
		}
		if f.sliderRect.Inset(-4, -8).Contains(ev.X, ev.Y) {
			f.win.SetCursor(host.CursorHand)
		} else {
			f.win.SetCursor(host.CursorArrow)
		}
	case host.EventMouseLeave:
		f.hovered = false
		if !f.dragging {
			f.owner.scheduleCloseAudioMeter()
		}
	case host.EventMouseDown:
		if ev.Button != host.ButtonLeft {
			return
		}
		if f.sliderRect.Inset(-4, -10).Contains(ev.X, ev.Y) {
			now := time.Now()
			if now.Sub(f.lastClick) < 320*time.Millisecond {
				// Double-click resets gain to 0 dB.
				f.setGainDB(0)
				f.lastClick = time.Time{}
				return
			}
			f.lastClick = now
			f.dragging = true
			f.win.SetCapture()
			f.setGainFromX(ev.X)
		}
	case host.EventMouseUp:
		if f.dragging && ev.Button == host.ButtonLeft {
			f.dragging = false
			f.win.ReleaseCapture()
		}
	}
}

func (f *audioMeterFlyout) render(c *gfx.Canvas, now time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	w, h := c.Width(), c.Height()
	c.DrawFluentSurface(gfx.Rect{W: w, H: h}, 8, pal.Flyout, pal.StrokeStrong, pal.Bevel, th.Dark)

	title := i18n.Tr("麦克风音量")
	if f.loopback {
		title = i18n.Tr("系统声音")
	}
	sample := f.mon.Snapshot()
	if sample.Clipping {
		f.clipUntil = now.Add(900 * time.Millisecond)
	}
	clipping := now.Before(f.clipUntil)

	// Header row: title + clipping warning or current dB readout.
	c.DrawText(title, gfx.Rect{X: 12, Y: 8, W: w - 92, H: 18},
		gfx.TextStyle{Family: th.FontSans, Size: 12, Weight: theme.LabelWeight, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink)

	db := math.Round(LinearToGainDB(f.currentGain()))
	gainText := fmt.Sprintf("%+.0f dB", db)
	if db == 0 {
		gainText = "0 dB"
	}
	if clipping {
		badgeR := gfx.Rect{X: w - 62, Y: 8, W: 50, H: 18}
		c.FillRoundedRect(badgeR, 4, pal.Danger)
		c.DrawText(i18n.Tr("削波"), badgeR,
			gfx.TextStyle{Family: th.FontSans, Size: 11, Weight: theme.LabelWeight, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, pal.OnDanger)
	} else {
		c.DrawText(gainText, gfx.Rect{X: w - 76, Y: 8, W: 64, H: 18},
			gfx.TextStyle{Family: th.FontSans, Size: 11.5, Weight: theme.LabelWeight, Align: gfx.AlignTrailing, VAlign: gfx.VAlignCenter, Tabular: true}, pal.Ink2)
	}

	// Real-time peak level bar (green -> amber -> red).
	meterR := gfx.Rect{X: 12, Y: 33, W: w - 24, H: 8}
	c.FillRoundedRect(meterR, 4, pal.Control)
	if sample.Err != "" {
		c.DrawText(sample.Err, gfx.Rect{X: 12, Y: 29, W: w - 24, H: 16},
			gfx.TextStyle{Family: th.FontSans, Size: 11, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink3)
	} else if sample.Peak > 0.005 {
		fillW := max(float32(4), meterR.W*min(float32(1), sample.Peak))
		col := pal.Success
		if sample.Peak > 0.88 {
			col = pal.Danger
		} else if sample.Peak > 0.68 {
			col = gfx.Hex(0xE89B0C, 1)
		}
		c.FillRoundedRect(gfx.Rect{X: meterR.X, Y: meterR.Y, W: fillW, H: meterR.H}, 4, col)
	}

	// Gain slider [-24 dB .. +24 dB] with center 0 dB notch.
	f.sliderRect = gfx.Rect{X: 12, Y: 58, W: w - 24, H: 14}
	trackY := f.sliderRect.Y + f.sliderRect.H*0.5
	c.FillRoundedRect(gfx.Rect{X: f.sliderRect.X, Y: trackY - 2, W: f.sliderRect.W, H: 4}, 2, pal.Control)
	// Center 0 dB tick
	midX := f.sliderRect.X + f.sliderRect.W*0.5
	c.Line(midX, trackY-5, midX, trackY+5, pal.StrokeStrong, 1, false)

	t := float32((db + 24.0) / 48.0)
	if t < 0 {
		t = 0
	}
	if t > 1 {
		t = 1
	}
	knobX := f.sliderRect.X + f.sliderRect.W*t
	fillStart := min(midX, knobX)
	fillEnd := max(midX, knobX)
	if fillEnd-fillStart > 1 {
		c.FillRoundedRect(gfx.Rect{X: fillStart, Y: trackY - 2, W: fillEnd - fillStart, H: 4}, 2, pal.Accent)
	}
	c.FillCircle(knobX, trackY, 6, pal.Accent)
	c.FillCircle(knobX, trackY, 3, pal.OnAccent)

	// Quiet bottom scale labels (-24, 0, +24)
	labelStyle := gfx.TextStyle{Family: th.FontSans, Size: 10.5, Tabular: true}
	c.DrawText("-24", gfx.Rect{X: 12, Y: 74, W: 36, H: 14}, labelStyle, pal.Ink3)
	centerStyle := labelStyle
	centerStyle.Align = gfx.AlignCenter
	c.DrawText("0 dB", gfx.Rect{X: midX - 24, Y: 74, W: 48, H: 14}, centerStyle, pal.Ink3)
	rightStyle := labelStyle
	rightStyle.Align = gfx.AlignTrailing
	c.DrawText("+24", gfx.Rect{X: w - 48, Y: 74, W: 36, H: 14}, rightStyle, pal.Ink3)

	// Keep live meter animating while visible (~30fps).
	_ = image.Point{}
	return sample.Active
}
