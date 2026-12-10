//go:build windows

package recorder

import (
	"image"
	"image/color"
	"math"
	"time"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
)

const (
	webcamMinPx      = 50
	webcamMaxPx      = 500
	webcamBarH       = 32
	webcamHandleSize = 14
	webcamBarGap     = 6
)

type camActionHit struct {
	id   string
	tip  string
	icon icons.ID
	rect gfx.Rect
}

// webcamPreview displays a live floating PiP webcam preview inside the pre-recording
// region. Users can drag to move, drag the top-right handle to resize (50..500 px),
// switch circle/square, rotate 90 deg, flip horizontally/vertically, or cycle cameras.
type webcamPreview struct {
	owner   *Setup
	stream  *WebcamStream
	devices []WebcamDevice

	win        *host.Window
	barWin     *host.Window
	frameBm    *com.ID2D1Bitmap1
	previewImg *image.NRGBA
	lastSeq    uint64

	draggingMove   bool
	draggingResize bool
	dragStartX     int
	dragStartY     int
	dragStartCfg   WebcamConfig

	barHits []camActionHit
	barHot  string
	hovered bool
	barHov  bool
	dimmed  bool
	hideTmr *time.Timer
}

func (s *Setup) toggleWebcam(p setupPart) {
	if s.webcam.Enabled {
		s.webcam.Enabled = false
		s.webcamChanged = true
		s.stopWebcamPreview()
		s.showTooltip(p, true)
		if s.win != nil {
			s.win.Invalidate()
		}
		return
	}
	s.camOpGen++
	gen := s.camOpGen
	go func() {
		devs, err := EnumerateWebcams()
		host.Post(func() {
			if s.done || s.camOpGen != gen {
				return
			}
			if err != nil || len(devs) == 0 {
				msg := i18n.Tr("未检测到可用摄像头")
				if err != nil {
					msg = err.Error()
				}
				if s.win != nil && !s.win.Closed() {
					wb := s.win.BoundsPx()
					sc := float32(s.win.DPI()) / 96.0
					r := partRect(p)
					widget.ShowPopupTooltip(image.Rect(
						wb.Min.X+int(r.X*sc), wb.Min.Y+int(r.Y*sc),
						wb.Min.X+int(r.Right()*sc), wb.Min.Y+int(r.Bottom()*sc),
					), msg, "")
				}
				return
			}
			if s.webcam.DeviceIndex < 0 || s.webcam.DeviceIndex >= len(devs) {
				s.webcam.DeviceIndex = 0
			}
			if s.webcam.Width < webcamMinPx || s.webcam.Height < webcamMinPx {
				def := DefaultWebcamConfig(s.rect.Dx(), s.rect.Dy())
				s.webcam = def
			}
			s.webcam.Enabled = true
			s.webcamChanged = true
			s.clampWebcamToRegion()
			if s.win != nil && !s.win.Closed() {
				s.win.Invalidate()
			}
			s.startWebcamPreview(devs)
		})
	}()
}

func (s *Setup) clampWebcamToRegion() {
	rw := max(webcamMinPx, s.rect.Dx())
	rh := max(webcamMinPx, s.rect.Dy())
	maxW := min(webcamMaxPx, rw)
	maxH := min(webcamMaxPx, rh)
	s.webcam.Width = clampInt(s.webcam.Width, webcamMinPx, maxW)
	s.webcam.Height = clampInt(s.webcam.Height, webcamMinPx, maxH)
	if s.webcam.Circle {
		side := min(s.webcam.Width, s.webcam.Height)
		s.webcam.Width, s.webcam.Height = side, side
	}
	s.webcam.X = clampInt(s.webcam.X, 0, max(0, rw-s.webcam.Width))
	s.webcam.Y = clampInt(s.webcam.Y, 0, max(0, rh-s.webcam.Height))
}

func (s *Setup) startWebcamPreview(devs []WebcamDevice) {
	s.stopWebcamPreview()
	gen := s.camOpGen
	devIdx := s.webcam.DeviceIndex
	wp := &webcamPreview{
		owner:   s,
		devices: devs,
	}
	var lastInv time.Time
	go func() {
		stream, err := OpenWebcamStream(devIdx, func() {
			now := time.Now()
			if now.Sub(lastInv) < 28*time.Millisecond {
				return
			}
			lastInv = now
			host.Post(func() {
				if wp.win != nil && !wp.win.Closed() {
					wp.win.Invalidate()
				}
			})
		})
		host.Post(func() {
			if s.done || s.camOpGen != gen {
				if stream != nil {
					stream.CloseAsync()
				}
				return
			}
			if err != nil {
				s.webcam.Enabled = false
				if s.win != nil && !s.win.Closed() {
					s.win.Invalidate()
				}
				return
			}
			wp.stream = stream
			s.camStream = stream

			th := theme.Current()
			w, err := host.NewWindow(host.WindowConfig{
				Title:       "SnipGlyph Webcam Preview",
				WidthDIP:    s.webcam.Width,
				HeightDIP:   s.webcam.Height,
				Frameless:   true,
				PopupStyle:  true,
				ToolWindow:  true,
				OwnedHidden: true,
				TopMost:     true,
				Backdrop:    host.BackdropTransparent,
				Dark:        th.Dark,
				Round:       host.RoundNone,
				OnRender:    wp.render,
				OnEvent:     wp.handleEvent,
				OnDestroy: func() {
					com.Release(&wp.frameBm)
				},
			})
			if err != nil {
				stream.CloseAsync()
				s.camStream = nil
				s.webcam.Enabled = false
				if s.win != nil && !s.win.Closed() {
					s.win.Invalidate()
				}
				return
			}
			wp.win = w
			s.camPreview = wp
			wp.syncToRegion(s.rect)
			w.Show(false)
		})
	}()
}

func (s *Setup) stopWebcamPreview() {
	s.camOpGen++
	if s.camPreview != nil {
		s.camPreview.close()
		s.camPreview = nil
	}
	if s.camStream != nil {
		s.camStream.CloseAsync()
		s.camStream = nil
	}
}

func (wp *webcamPreview) close() {
	if wp.hideTmr != nil {
		wp.hideTmr.Stop()
		wp.hideTmr = nil
	}
	if wp.barWin != nil {
		wp.barWin.Close()
		wp.barWin = nil
	}
	if wp.win != nil {
		wp.win.Close()
		wp.win = nil
	}
}

func (wp *webcamPreview) setDimmed(on bool) {
	if wp.dimmed == on {
		return
	}
	wp.dimmed = on
	alpha := uint8(255)
	if on {
		alpha = dragBarAlpha
		wp.hideBar()
	}
	if wp.win != nil {
		wp.win.SetOpacity(alpha)
	}
}

func (wp *webcamPreview) syncToRegion(rect capture.Rect) {
	if wp.win == nil {
		return
	}
	wp.owner.clampWebcamToRegion()
	wc := wp.owner.webcam
	x := rect.Left + wc.X
	y := rect.Top + wc.Y
	wp.win.SetBoundsPx(x, y, wc.Width, wc.Height)
	if wp.barWin != nil && !wp.barWin.Closed() {
		wp.placeBar()
	}
}

func (wp *webcamPreview) showBar() {
	if wp.win == nil || wp.dimmed {
		return
	}
	if wp.hideTmr != nil {
		wp.hideTmr.Stop()
		wp.hideTmr = nil
	}
	if wp.barWin != nil && !wp.barWin.Closed() {
		wp.placeBar()
		wp.barWin.Invalidate()
		return
	}
	btnCount := 5
	if len(wp.devices) > 1 {
		btnCount = 6
	}
	barW := btnCount*28 + 12
	th := theme.Current()
	bw, err := host.NewWindow(host.WindowConfig{
		Title:       "SnipGlyph Webcam Controls",
		WidthDIP:    barW,
		HeightDIP:   webcamBarH,
		Frameless:   true,
		PopupStyle:  true,
		ToolWindow:  true,
		OwnedHidden: true,
		TopMost:     true,
		Backdrop:    host.BackdropAcrylic,
		Dark:        th.Dark,
		Round:       host.RoundDefault,
		OnRender:    wp.renderBar,
		OnEvent:     wp.handleBarEvent,
	})
	if err != nil {
		return
	}
	wp.barWin = bw
	wp.placeBar()
	bw.Show(false)
}

func (wp *webcamPreview) hideBar() {
	if wp.hideTmr != nil {
		wp.hideTmr.Stop()
		wp.hideTmr = nil
	}
	if wp.barWin != nil {
		wp.barWin.Close()
		wp.barWin = nil
	}
}

func (wp *webcamPreview) scheduleHideBar() {
	if wp.hideTmr != nil {
		wp.hideTmr.Stop()
	}
	wp.hideTmr = time.AfterFunc(260*time.Millisecond, func() {
		host.Post(func() {
			if !wp.hovered && !wp.barHov && !wp.draggingMove && !wp.draggingResize {
				wp.hideBar()
			}
		})
	})
}

// placeBar positions the orientation strip above the preview and flips below it if near the top edge.
func (wp *webcamPreview) placeBar() {
	if wp.win == nil || wp.barWin == nil {
		return
	}
	pb := wp.win.BoundsPx()
	sc := float32(wp.barWin.DPI()) / 96.0
	btnCount := 5
	if len(wp.devices) > 1 {
		btnCount = 6
	}
	bw := int(float32(btnCount*28+12) * sc)
	bh := int(float32(webcamBarH) * sc)
	gap := int(float32(webcamBarGap) * sc)
	x := pb.Min.X + (pb.Dx()-bw)/2
	y := pb.Min.Y - bh - gap
	// Automatically avoid top of virtual screen by flipping underneath the preview.
	if y < wp.owner.bounds.Top+4 {
		y = pb.Max.Y + gap
	}
	if x < wp.owner.bounds.Left+4 {
		x = wp.owner.bounds.Left + 4
	}
	if x+bw > wp.owner.bounds.Right-4 {
		x = wp.owner.bounds.Right - 4 - bw
	}
	wp.barWin.SetBoundsPx(x, y, bw, bh)
}

func (wp *webcamPreview) inResizeHandle(x, y float32) bool {
	if wp.win == nil {
		return false
	}
	sc := float32(wp.win.DPI()) / 96.0
	w := float32(wp.owner.webcam.Width) / sc
	return x >= w-webcamHandleSize-4 && y <= webcamHandleSize+4
}

func (wp *webcamPreview) handleEvent(ev host.Event) {
	if wp.win == nil {
		return
	}
	sc := float32(wp.win.DPI()) / 96.0
	toScreen := func(lx, ly float32) (int, int) {
		b := wp.win.BoundsPx()
		return b.Min.X + int(math.Round(float64(lx*sc))), b.Min.Y + int(math.Round(float64(ly*sc)))
	}
	switch ev.Kind {
	case host.EventMouseMove:
		wp.hovered = true
		if !wp.draggingMove && !wp.draggingResize {
			wp.showBar()
			if wp.inResizeHandle(ev.X, ev.Y) {
				wp.win.SetCursor(host.CursorSizeNESW)
			} else {
				wp.win.SetCursor(host.CursorSizeAll)
			}
			return
		}
		sx, sy := toScreen(ev.X, ev.Y)
		dx := sx - wp.dragStartX
		dy := sy - wp.dragStartY
		if wp.draggingMove {
			wp.owner.webcam.X = wp.dragStartCfg.X + dx
			wp.owner.webcam.Y = wp.dragStartCfg.Y + dy
			wp.owner.webcamChanged = true
			wp.syncToRegion(wp.owner.rect)
		} else if wp.draggingResize {
			// Top-right corner handle grows right (+dx) and up (-dy), anchoring bottom-left.
			delta := dx
			if -dy > delta {
				delta = -dy
			}
			newW := clampInt(wp.dragStartCfg.Width+delta, webcamMinPx, min(webcamMaxPx, wp.owner.rect.Dx()))
			newH := newW
			if !wp.owner.webcam.Circle {
				ratio := float64(wp.dragStartCfg.Height) / float64(max(1, wp.dragStartCfg.Width))
				newH = clampInt(int(math.Round(float64(newW)*ratio)), webcamMinPx, min(webcamMaxPx, wp.owner.rect.Dy()))
			}
			bottom := wp.dragStartCfg.Y + wp.dragStartCfg.Height
			wp.owner.webcam.Width = newW
			wp.owner.webcam.Height = newH
			wp.owner.webcam.Y = bottom - newH
			wp.owner.webcamChanged = true
			wp.syncToRegion(wp.owner.rect)
		}
	case host.EventMouseLeave:
		wp.hovered = false
		wp.scheduleHideBar()
	case host.EventMouseDown:
		if ev.Button != host.ButtonLeft {
			return
		}
		sx, sy := toScreen(ev.X, ev.Y)
		wp.dragStartX, wp.dragStartY = sx, sy
		wp.dragStartCfg = wp.owner.webcam
		if wp.inResizeHandle(ev.X, ev.Y) {
			wp.draggingResize = true
		} else {
			wp.draggingMove = true
		}
		wp.win.SetCapture()
	case host.EventMouseUp:
		if ev.Button != host.ButtonLeft {
			return
		}
		if wp.draggingMove || wp.draggingResize {
			wp.draggingMove = false
			wp.draggingResize = false
			wp.win.ReleaseCapture()
			wp.placeBar()
		}
	}
}

func (wp *webcamPreview) render(c *gfx.Canvas, _ time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	w, h := c.Width(), c.Height()
	wc := wp.owner.webcam
	frame, release := wp.stream.AcquireFrame()
	defer release()
	if frame != nil {
		// Compose the preview using the exact same drawWebcamOverlay transform as recording.
		pw := max(32, wc.Width)
		ph := max(32, wc.Height)
		if wp.previewImg == nil || wp.previewImg.Rect.Dx() != pw || wp.previewImg.Rect.Dy() != ph {
			wp.previewImg = image.NewNRGBA(image.Rect(0, 0, pw, ph))
		} else if wc.Circle {
			clear(wp.previewImg.Pix)
		}
		localWC := wc
		localWC.X, localWC.Y = 0, 0
		drawWebcamOverlay(wp.previewImg, frame, localWC)

		_ = wp.win.Surface().UpdateBitmapFromNRGBA(&wp.frameBm, pw, ph, wp.previewImg.Stride, wp.previewImg.Pix)
		if wp.frameBm != nil {
			c.DrawBitmap(wp.frameBm, gfx.Rect{W: w, H: h}, 1.0, true)
		}
	} else {
		// Calm fallback while camera initializes.
		bg := pal.Flyout
		if wc.Circle {
			r := min(w, h) * 0.5
			c.FillCircle(w*0.5, h*0.5, r-1, bg)
			c.StrokeCircle(w*0.5, h*0.5, r-1.5, pal.StrokeStrong, 2)
		} else {
			c.FillRoundedRect(gfx.Rect{W: w, H: h}, 8, bg)
			c.StrokeRoundedRect(gfx.Rect{X: 1, Y: 1, W: w - 2, H: h - 2}, 8, pal.StrokeStrong, 2)
		}
		icons.Draw(c, icons.Camera, gfx.Rect{X: (w - 24) * 0.5, Y: (h - 24) * 0.5, W: 24, H: 24}, pal.Ink2)
	}

	// Top-right resize handle (visible while hovered or resizing).
	if wp.hovered || wp.draggingResize {
		hr := gfx.Rect{X: w - webcamHandleSize - 3, Y: 3, W: webcamHandleSize, H: webcamHandleSize}
		c.FillRoundedRect(hr, 4, pal.Flyout)
		c.StrokeRoundedRect(hr, 4, pal.Accent, 1.5)
	}
	return false
}

func (wp *webcamPreview) renderBar(c *gfx.Canvas, _ time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	w, h := c.Width(), c.Height()
	c.DrawFluentSurface(gfx.Rect{W: w, H: h}, 7, pal.Flyout, pal.StrokeStrong, pal.Bevel, th.Dark)

	wc := wp.owner.webcam
	shapeIcon, shapeTip := icons.Rect, i18n.Tr("切换为方形")
	if !wc.Circle {
		shapeIcon, shapeTip = icons.Ellipse, i18n.Tr("切换为圆形")
	}
	wp.barHits = wp.barHits[:0]
	x := float32(6)
	addBtn := func(id, tip string, ic icons.ID, active bool) {
		r := gfx.Rect{X: x, Y: 4, W: 26, H: h - 8}
		wp.barHits = append(wp.barHits, camActionHit{id: id, tip: tip, icon: ic, rect: r})
		fg := pal.Ink2
		if active {
			c.FillRoundedRect(r, 4, pal.Accent.WithAlpha(0.16))
			fg = pal.Accent
		}
		if wp.barHot == id {
			c.FillRoundedRect(r, 4, pal.HoverStrong)
			fg = pal.Ink
		}
		icons.Draw(c, ic, gfx.Rect{X: r.X + 6, Y: r.Y + (r.H-14)*0.5, W: 14, H: 14}, fg)
		x += 28
	}
	addBtn("shape", shapeTip, shapeIcon, wc.Circle)
	addBtn("rot_ccw", i18n.Tr("逆时针旋转 90°"), icons.RotateCCW, false)
	addBtn("rot_cw", i18n.Tr("顺时针旋转 90°"), icons.RotateCW, false)
	addBtn("flip_h", i18n.Tr("水平镜像"), icons.FlipH, wc.MirrorH)
	addBtn("flip_v", i18n.Tr("垂直翻转"), icons.FlipV, wc.MirrorV)
	if len(wp.devices) > 1 {
		addBtn("next_cam", i18n.Tr("切换摄像头"), icons.Camera, false)
	}
	return false
}

func (wp *webcamPreview) handleBarEvent(ev host.Event) {
	if wp.barWin == nil {
		return
	}
	switch ev.Kind {
	case host.EventMouseMove:
		wp.barHov = true
		if wp.hideTmr != nil {
			wp.hideTmr.Stop()
			wp.hideTmr = nil
		}
		hot := ""
		var hit camActionHit
		for _, h := range wp.barHits {
			if h.rect.Contains(ev.X, ev.Y) {
				hot = h.id
				hit = h
				break
			}
		}
		if hot != "" {
			wp.barWin.SetCursor(host.CursorHand)
		} else {
			wp.barWin.SetCursor(host.CursorArrow)
		}
		if hot != wp.barHot {
			wp.barHot = hot
			if hot != "" {
				wb := wp.barWin.BoundsPx()
				sc := float32(wp.barWin.DPI()) / 96.0
				widget.ShowPopupTooltip(image.Rect(
					wb.Min.X+int(hit.rect.X*sc), wb.Min.Y+int(hit.rect.Y*sc),
					wb.Min.X+int(hit.rect.Right()*sc), wb.Min.Y+int(hit.rect.Bottom()*sc),
				), hit.tip, "")
			} else {
				widget.HidePopupTooltip()
			}
			wp.barWin.Invalidate()
		}
	case host.EventMouseLeave:
		wp.barHov = false
		wp.barHot = ""
		widget.HidePopupTooltip()
		wp.barWin.Invalidate()
		wp.scheduleHideBar()
	case host.EventMouseDown:
		if ev.Button != host.ButtonLeft {
			return
		}
		widget.HidePopupTooltip()
		for _, h := range wp.barHits {
			if !h.rect.Contains(ev.X, ev.Y) {
				continue
			}
			switch h.id {
			case "shape":
				wp.owner.webcam.Circle = !wp.owner.webcam.Circle
				if wp.owner.webcam.Circle {
					side := min(wp.owner.webcam.Width, wp.owner.webcam.Height)
					wp.owner.webcam.Width, wp.owner.webcam.Height = side, side
				} else {
					wp.owner.webcam.Height = clampInt(int(math.Round(float64(wp.owner.webcam.Width)*0.75)), webcamMinPx, webcamMaxPx)
				}
				wp.owner.webcamChanged = true
				wp.syncToRegion(wp.owner.rect)
			case "rot_ccw":
				wp.owner.webcam.RotateDeg = (wp.owner.webcam.RotateDeg + 270) % 360
				wp.owner.webcamChanged = true
			case "rot_cw":
				wp.owner.webcam.RotateDeg = (wp.owner.webcam.RotateDeg + 90) % 360
				wp.owner.webcamChanged = true
			case "flip_h":
				wp.owner.webcam.MirrorH = !wp.owner.webcam.MirrorH
				wp.owner.webcamChanged = true
			case "flip_v":
				wp.owner.webcam.MirrorV = !wp.owner.webcam.MirrorV
				wp.owner.webcamChanged = true
			case "next_cam":
				if len(wp.devices) > 1 {
					wp.owner.webcam.DeviceIndex = (wp.owner.webcam.DeviceIndex + 1) % len(wp.devices)
					wp.owner.webcamChanged = true
					wp.owner.startWebcamPreview(wp.devices)
					return
				}
			}
			if wp.win != nil {
				wp.win.Invalidate()
			}
			if wp.barWin != nil {
				wp.barWin.Invalidate()
			}
			return
		}
	}
}

var _ = color.NRGBA{}
