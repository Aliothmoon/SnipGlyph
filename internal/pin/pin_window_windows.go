//go:build windows

package pin

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"github.com/tailscale/win"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"

	"SnipGlyph/internal/annotate"
	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/colorpick"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/native"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/winclip"
)

// PinWindow is one GPU-composited floating pin window.
type PinWindow struct {
	mgr *Manager
	rec *PinRecord
	win *host.Window

	// Image / Formula / Dynamic rendering state
	baseImg    *image.NRGBA
	doc        *annotate.Document
	bmp        *com.ID2D1Bitmap1
	bmpDirty   bool
	cachedW    int
	cachedH    int

	// Rich Text (Blitz 0.3) state
	htmlSess   *native.HTMLSession
	htmlDirty  bool
	textSelect bool

	// Color Pin state
	parsedColor color.NRGBA

	// Dynamic Pin animation state
	frames      []*image.NRGBA
	frameDelays []time.Duration
	frameIdx    int
	playing     bool
	playSpeed   float64
	lastTick    time.Time

	// Windows Live Window Pin state
	liveMirror *liveWindowMirror

	// Interactive states
	prevZoom     float64
	prevOpacity  float64
	clickThrough bool
	miniBar      *host.Window
	roiMode      bool
	roiRect      image.Rectangle
	roiDragging  bool
	roiStartX    float32
	roiStartY    float32

	// Dragging + Shake-to-hide-others tracking
	dragging    bool
	dragCurX    int
	dragCurY    int
	dragLastCurX int
	dragWinX    int
	dragWinY    int
	shakeDir    int
	shakeFlips  int
	shakeWindow time.Time
	lockToast   time.Time
}

func (m *Manager) spawnFromRecord(rec *PinRecord, img *image.NRGBA, doc *annotate.Document, liveSrc win.HWND, liveCrop capture.Rect) (*PinWindow, error) {
	th := theme.Current()
	if rec.Zoom <= 0 {
		rec.Zoom = 1.0
	}
	if rec.Opacity <= 0 {
		rec.Opacity = 1.0
	}
	if doc == nil {
		doc = annotate.NewDocument()
	}

	p := &PinWindow{
		mgr:        m,
		rec:        rec,
		baseImg:    img,
		doc:        doc,
		bmpDirty:   true,
		textSelect: true,
		playing:    true,
		playSpeed:  1.0,
		lastTick:   time.Now(),
	}

	// Hydrate payload from disk/native engine.
	switch rec.Kind {
	case KindImage:
		if p.baseImg == nil && rec.BlobPath != "" {
			if loaded, err := loadImageFile(rec.BlobPath); err == nil {
				p.baseImg = loaded
			}
		}
		if p.baseImg != nil {
			rec.Width = p.baseImg.Bounds().Dx()
			rec.Height = p.baseImg.Bounds().Dy()
		}
	case KindColor:
		c, _ := colorpick.ParseColor(rec.TextBody)
		p.parsedColor = c
		if rec.Width < 200 {
			rec.Width, rec.Height = 230, 196
		}
	case KindFormula:
		p.rerenderFormula(1.0)
	case KindDynamic:
		p.loadDynamicFrames(rec.BlobPath)
		if len(p.frames) > 0 {
			rec.Width = p.frames[0].Bounds().Dx()
			rec.Height = p.frames[0].Bounds().Dy()
		}
	case KindText:
		if !rec.IgnoreFmt && (strings.TrimSpace(rec.HTMLBody) != "" || looksLikeMarkdown(rec.TextBody)) && native.Available() {
			isMD := strings.TrimSpace(rec.HTMLBody) == ""
			body := rec.HTMLBody
			if isMD {
				body = rec.TextBody
			}
			if sess, err := native.NewHTMLSession(body, isMD, 560, 1.0, th.Dark); err == nil {
				p.htmlSess = sess
				if mw, mh, err := sess.Measure(560, 1.0); err == nil {
					rec.Width = min(800, max(180, mw))
					rec.Height = min(680, max(48, mh))
				}
				p.htmlDirty = true
			}
		}
	}

	// Auto-shrink oversized pins to fit monitor comfortably.
	mon := capture.MonitorUnderCursorRect()
	maxW := max(240, int(float64(mon.Dx())*0.85))
	maxH := max(180, int(float64(mon.Dy())*0.85))
	w := max(48, int(math.Round(float64(rec.Width)*rec.Zoom)))
	h := max(36, int(math.Round(float64(rec.Height)*rec.Zoom)))
	if w > maxW || h > maxH {
		sc := min(float64(maxW)/float64(w), float64(maxH)/float64(h))
		rec.Zoom *= sc
		w = max(48, int(math.Round(float64(rec.Width)*rec.Zoom)))
		h = max(36, int(math.Round(float64(rec.Height)*rec.Zoom)))
	}

	var err error
	p.win, err = host.NewWindow(host.WindowConfig{
		Title:       p.windowTitleText(),
		WidthDIP:    w,
		HeightDIP:   h,
		Frameless:   true,
		OwnedHidden: rec.TopMost, // Unpinned pins show taskbar icon 
		TopMost:     rec.TopMost,
		Resizable:   true,
		Backdrop:    host.BackdropMica,
		Dark:        th.Dark,
		Round:       host.RoundSmall,
		OnEvent:     p.handleEvent,
		OnRender:    p.render,
		OnDestroy: func() {
			com.Release(&p.bmp)
			if p.htmlSess != nil {
				_ = p.htmlSess.Close()
				p.htmlSess = nil
			}
			if p.liveMirror != nil {
				p.liveMirror.close()
				p.liveMirror = nil
			}
			p.closeMiniBar()
		},
	})
	if err != nil {
		return nil, err
	}

	p.win.SetBoundsPx(rec.X, rec.Y, w, h)
	if rec.Kind == KindWindow && liveSrc != 0 {
		if lm, err := newLiveWindowMirror(win.HWND(p.win.HWND()), liveSrc, liveCrop, m.opts.HideSourceOnWin); err == nil {
			p.liveMirror = lm
			lm.update(w, h, byte(rec.Opacity*255), true)
		}
	}

	m.registerPin(p)
	if rec.State == StateHidden {
		p.win.Hide()
	} else if rec.Opacity < 0.999 {
		p.win.Show(false)
		p.applyOpacity()
	} else {
		p.win.FadeShow(false, th.ReducedMotion)
	}
	return p, nil
}

func (p *PinWindow) windowTitleText() string {
	if p.rec.Title != "" {
		return p.rec.Title
	}
	return "SnipGlyph Pin"
}

func (p *PinWindow) applyOpacity() {
	if p.win == nil || p.win.Closed() {
		return
	}
	op := p.rec.Opacity
	if p.clickThrough && op > p.mgr.opts.PassthroughOp {
		op = p.mgr.opts.PassthroughOp
	}
	if op < 0.1 {
		op = 0.1
	}
	if op > 1.0 {
		op = 1.0
	}
	hwnd := p.win.HWND()
	const gwlExStyle = ^uintptr(19) // -20
	const wsExLayered = 0x00080000
	const wsExTransparent = 0x00000020
	ex, _, _ := procGetWindowLongPtr.Call(hwnd, gwlExStyle)
	if op < 0.999 || p.clickThrough {
		ex |= wsExLayered
	}
	if p.clickThrough {
		ex |= wsExTransparent
	} else {
		ex &^= wsExTransparent
	}
	procSetWindowLongPtr.Call(hwnd, gwlExStyle, ex)
	if ex&wsExLayered != 0 {
		procSetLayeredAttr.Call(hwnd, 0, uintptr(byte(math.Round(op*255))), 2) // LWA_ALPHA = 2
	}
	if p.liveMirror != nil {
		p.liveMirror.update(p.win.WidthPx(), p.win.HeightPx(), byte(math.Round(op*255)), true)
	}
}

// SetHidden transitions between StateOpen and StateHidden (`B` key / Hide All).
func (p *PinWindow) SetHidden(hide bool) {
	if p.win == nil || p.win.Closed() {
		return
	}
	th := theme.Current()
	if hide {
		p.rec.State = StateHidden
		p.win.FadeHide(th.ReducedMotion)
	} else {
		p.rec.State = StateOpen
		p.win.FadeShow(false, th.ReducedMotion)
	}
	_ = p.mgr.store.SavePin(p.rec)
}

// CloseToHistory dismisses the pin into its group's closed history (recoverable via Ctrl+3).
func (p *PinWindow) CloseToHistory() {
	if p.rec.Locked {
		p.lockToast = time.Now().Add(1500 * time.Millisecond)
		if p.win != nil {
			p.win.Invalidate()
		}
		return
	}
	p.rec.State = StateClosed
	p.rec.ClosedAt = time.Now()
	_ = p.mgr.store.SavePin(p.rec)
	p.mgr.unregisterPin(p.rec.ID)
	if p.win != nil && !p.win.Closed() {
		p.win.FadeClose(theme.Current().ReducedMotion, nil)
	}
}

// Destroy permanently deletes the pin and its history record (`Ctrl+D` / `Shift+Esc`).
func (p *PinWindow) Destroy() {
	if p.rec.Locked {
		p.lockToast = time.Now().Add(1500 * time.Millisecond)
		if p.win != nil {
			p.win.Invalidate()
		}
		return
	}
	p.rec.State = StateDestroyed
	if p.rec.ID > 0 {
		_ = p.mgr.store.DestroyPin(p.rec.ID)
	}
	p.mgr.unregisterPin(p.rec.ID)
	if p.win != nil && !p.win.Closed() {
		p.win.FadeClose(theme.Current().ReducedMotion, nil)
	}
}

func (p *PinWindow) disposeNoStateChange() {
	if p.win != nil && !p.win.Closed() {
		p.win.Close()
	}
}

// SetClickThrough toggles Mouse Passthrough mode with floating exit mini-toolbar.
func (p *PinWindow) SetClickThrough(on bool) {
	if p.clickThrough == on {
		return
	}
	p.clickThrough = on
	p.applyOpacity()
	if on {
		p.openMiniBar()
	} else {
		p.closeMiniBar()
	}
	if p.win != nil {
		p.win.Invalidate()
	}
}

func (p *PinWindow) openMiniBar() {
	p.closeMiniBar()
	if p.win == nil || p.win.Closed() {
		return
	}
	th := theme.Current()
	b := p.win.BoundsPx()
	var mb *host.Window
	exitBtn := widget.Button{Kind: widget.ButtonPrimary, Text: "退出鼠标穿透"}
	exitBtn.OnClick = func() { p.SetClickThrough(false) }

	mb, _ = host.NewWindow(host.WindowConfig{
		Title:       "穿透控制",
		WidthDIP:    116,
		HeightDIP:   30,
		Frameless:   true,
		OwnedHidden: true,
		TopMost:     true,
		PopupStyle:  true,
		Backdrop:    host.BackdropAcrylic,
		Dark:        th.Dark,
		Round:       host.RoundSmall,
		OnEvent: func(ev host.Event) {
			if c, d := exitBtn.HandleEvent(mb, ev, theme.Current()); c || d {
				mb.Invalidate()
			}
		},
		OnRender: func(c *gfx.Canvas, now time.Time) bool {
			exitBtn.Bounds = gfx.Rect{X: 3, Y: 3, W: c.Width() - 6, H: c.Height() - 6}
			return exitBtn.Draw(c, theme.Current(), now)
		},
	})
	if mb != nil {
		mb.SetPosition(b.Min.X, max(0, b.Min.Y-34))
		mb.FadeShow(false, th.ReducedMotion)
		p.miniBar = mb
	}
}

func (p *PinWindow) closeMiniBar() {
	if p.miniBar != nil && !p.miniBar.Closed() {
		p.miniBar.Close()
	}
	p.miniBar = nil
}

// SetThumbnailMode toggles Thumbnail / ROI Viewport mode (`R`).
func (p *PinWindow) SetThumbnailMode(on bool) {
	p.roiMode = on
	if on && p.roiRect.Empty() && p.baseImg != nil {
		b := p.baseImg.Bounds()
		p.roiRect = image.Rect(b.Dx()/4, b.Dy()/4, b.Dx()*3/4, b.Dy()*3/4)
	}
	p.bmpDirty = true
	if p.win != nil {
		p.win.Invalidate()
	}
}

// ExportImage produces the current rendered image (transformed + annotated) or raw original.
func (p *PinWindow) ExportImage(current bool) *image.NRGBA {
	switch p.rec.Kind {
	case KindWindow:
		if p.liveMirror != nil {
			img := p.liveMirror.snapshot()
			if img != nil && current {
				return ApplyImageTransform(img, p.rec.Transform)
			}
			return img
		}
	case KindDynamic:
		if len(p.frames) > 0 {
			return p.frames[p.frameIdx%len(p.frames)]
		}
	case KindImage, KindFormula:
		if p.baseImg == nil {
			return nil
		}
		if !current {
			return p.baseImg
		}
		img := annotate.Composite(p.baseImg, p.doc, annotate.RenderOptions{IncludeWatermark: true, Now: time.Now()})
		img = ApplyImageTransform(img, p.rec.Transform)
		if p.roiMode && !p.roiRect.Empty() {
			r := p.roiRect.Intersect(img.Bounds())
			if !r.Empty() {
				sub := image.NewNRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
				draw.Draw(sub, sub.Bounds(), img, r.Min, draw.Src)
				return sub
			}
		}
		return img
	}
	return nil
}

func (p *PinWindow) rerenderFormula(scale float32) {
	if !native.Available() {
		return
	}
	th := theme.Current()
	fg := uint32(0x111111FF)
	if th.Dark {
		fg = 0xF3F3F3FF
	}
	if ras, err := native.MathToBGRA(p.rec.TextBody, true, 32, max(1.0, scale), fg); err == nil && ras.Width > 0 && ras.Height > 0 {
		// Add clean padding around formula
		pad := 16
		w, h := ras.Width+pad*2, ras.Height+pad*2
		img := image.NewNRGBA(image.Rect(0, 0, w, h))
		bg := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
		if th.Dark {
			bg = color.NRGBA{R: 32, G: 32, B: 36, A: 255}
		}
		for i := 0; i < len(img.Pix); i += 4 {
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = bg.R, bg.G, bg.B, bg.A
		}
		for y := 0; y < ras.Height; y++ {
			for x := 0; x < ras.Width; x++ {
				so := (y*ras.Width + x) * 4
				sa := ras.Pix[so+3]
				if sa == 0 {
					continue
				}
				do := (y+pad)*img.Stride + (x+pad)*4
				a := float64(sa) / 255.0
				// Premultiplied BGRA over opaque bg
				img.Pix[do] = byte(min(255, int(float64(ras.Pix[so+2])+float64(bg.R)*(1-a))))
				img.Pix[do+1] = byte(min(255, int(float64(ras.Pix[so+1])+float64(bg.G)*(1-a))))
				img.Pix[do+2] = byte(min(255, int(float64(ras.Pix[so])+float64(bg.B)*(1-a))))
				img.Pix[do+3] = 255
			}
		}
		p.baseImg = img
		p.rec.Width = w
		p.rec.Height = h
		p.bmpDirty = true
	}
}

func (p *PinWindow) loadDynamicFrames(path string) {
	if path == "" {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	if g, err := gif.DecodeAll(bytes.NewReader(raw)); err == nil && len(g.Image) > 0 {
		canvas := image.NewNRGBA(image.Rect(0, 0, g.Config.Width, g.Config.Height))
		for i, frm := range g.Image {
			draw.Draw(canvas, frm.Bounds(), frm, frm.Bounds().Min, draw.Over)
			snap := image.NewNRGBA(canvas.Bounds())
			copy(snap.Pix, canvas.Pix)
			p.frames = append(p.frames, snap)
			d := 100 * time.Millisecond
			if i < len(g.Delay) && g.Delay[i] > 0 {
				d = time.Duration(g.Delay[i]) * 10 * time.Millisecond
			}
			p.frameDelays = append(p.frameDelays, d)
		}
		return
	}
	// Fallback single frame for static/WebP
	if img, _, err := image.Decode(bytes.NewReader(raw)); err == nil {
		b := img.Bounds()
		nrgba := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
		draw.Draw(nrgba, nrgba.Bounds(), img, b.Min, draw.Src)
		p.frames = []*image.NRGBA{nrgba}
		p.frameDelays = []time.Duration{100 * time.Millisecond}
	}
}

// ---------- Event Handling (All Built-in Pin Shortcuts & Mouse Bindings) ----------

func (p *PinWindow) handleEvent(ev host.Event) {
	switch ev.Kind {
	case host.EventMouseWheel:
		step := 1
		if ev.WheelDelta < 0 {
			step = -1
		}
		if ev.Mods.Ctrl {
			p.adjustOpacity(float64(step*p.mgr.opts.OpacityStepPct) / 100.0)
			return
		}
		pct := p.mgr.opts.ZoomStepPct
		if ev.Mods.Alt {
			pct = p.mgr.opts.FineZoomStepPct
		}
		p.adjustZoom(float64(step*pct) / 100.0)
		return

	case host.EventMouseDown:
		if ev.Button == host.ButtonMiddle {
			// Reset 100% <-> previous zoom/opacity
			if math.Abs(p.rec.Zoom-1.0) > 0.01 || math.Abs(p.rec.Opacity-1.0) > 0.01 {
				p.prevZoom, p.prevOpacity = p.rec.Zoom, p.rec.Opacity
				p.setZoom(1.0)
				p.rec.Opacity = 1.0
				p.applyOpacity()
			} else if p.prevZoom > 0 {
				p.setZoom(p.prevZoom)
				p.rec.Opacity = p.prevOpacity
				p.applyOpacity()
			}
			return
		}
		if ev.Button == host.ButtonRight {
			if ev.Mods.Shift && p.rec.Kind == KindImage && p.mgr.opts.OnOCR != nil {
				go p.mgr.opts.OnOCR(p.ExportImage(true))
				return
			}
			p.roiDragging = true
			p.roiStartX, p.roiStartY = ev.X, ev.Y
			return
		}
		if ev.Button == host.ButtonLeft {
			if ev.Mods.Ctrl {
				p.mgr.toggleSelectPin(p.rec.ID)
				p.win.Invalidate()
				return
			}
			// Blitz rich text selection if selectable and Alt is NOT held
			if p.rec.Kind == KindText && !p.rec.IgnoreFmt && p.htmlSess != nil && p.textSelect && !ev.Mods.Alt {
				_ = p.htmlSess.Pointer(native.PointerDown, int32(ev.X), int32(ev.Y), 1, 0)
				p.htmlDirty = true
				p.win.Invalidate()
				return
			}
			if p.rec.Locked {
				p.lockToast = time.Now().Add(1500 * time.Millisecond)
				p.win.Invalidate()
				return
			}
			p.dragging = true
			cur := host.CursorPos()
			p.dragCurX, p.dragCurY = cur.X, cur.Y
			p.dragLastCurX = cur.X
			b := p.win.BoundsPx()
			p.dragWinX, p.dragWinY = b.Min.X, b.Min.Y
			p.win.SetCapture()
		}

	case host.EventMouseMove:
		if p.dragging {
			cur := host.CursorPos()
			nx := p.dragWinX + (cur.X - p.dragCurX)
			ny := p.dragWinY + (cur.Y - p.dragCurY)
			stepX := cur.X - p.dragLastCurX
			p.dragLastCurX = cur.X
			p.win.SetPosition(nx, ny)
			p.rec.X, p.rec.Y = nx, ny
			// Shake-to-hide-others detection (rapid horizontal reversals within 650ms)
			if absI(stepX) >= 10 {
				dir := 1
				if stepX < 0 {
					dir = -1
				}
				now := time.Now()
				if now.After(p.shakeWindow) {
					p.shakeFlips = 0
					p.shakeWindow = now.Add(650 * time.Millisecond)
				}
				if p.shakeDir != 0 && dir != p.shakeDir {
					p.shakeFlips++
					if p.shakeFlips >= 4 {
						p.shakeFlips = 0
						p.mgr.HideOrShowExcept(p.rec.ID)
					}
				}
				p.shakeDir = dir
			}
			return
		}
		if p.rec.Kind == KindText && !p.rec.IgnoreFmt && p.htmlSess != nil && p.textSelect {
			_ = p.htmlSess.Pointer(native.PointerMove, int32(ev.X), int32(ev.Y), 0, 0)
		}

	case host.EventMouseUp:
		if ev.Button == host.ButtonLeft {
			if p.dragging {
				p.dragging = false
				p.win.ReleaseCapture()
				_ = p.mgr.store.SavePin(p.rec)
			} else if p.rec.Kind == KindText && !p.rec.IgnoreFmt && p.htmlSess != nil && p.textSelect {
				_ = p.htmlSess.Pointer(native.PointerUp, int32(ev.X), int32(ev.Y), 0, 0)
				p.htmlDirty = true
				p.win.Invalidate()
			}
		}
		if ev.Button == host.ButtonRight {
			wasDrag := p.roiDragging && (math.Hypot(float64(ev.X-p.roiStartX), float64(ev.Y-p.roiStartY)) > 12)
			p.roiDragging = false
			if wasDrag && p.baseImg != nil {
				// Define Thumbnail/ROI slice via right-drag!
				w, h := p.win.WidthDIP(), p.win.HeightDIP()
				bw, bh := float32(p.baseImg.Bounds().Dx()), float32(p.baseImg.Bounds().Dy())
				x0, x1 := min(p.roiStartX, ev.X), max(p.roiStartX, ev.X)
				y0, y1 := min(p.roiStartY, ev.Y), max(p.roiStartY, ev.Y)
				p.roiRect = image.Rect(int(x0*bw/w), int(y0*bh/h), int(x1*bw/w), int(y1*bh/h))
				p.roiMode = true
				p.bmpDirty = true
				p.win.Invalidate()
				return
			}
			p.showContextMenu(ev.X, ev.Y)
		}

	case host.EventMouseDoubleClick:
		if ev.Button == host.ButtonLeft {
			if ev.Mods.Shift {
				p.SetThumbnailMode(!p.roiMode)
				return
			}
			p.CloseToHistory()
		}

	case host.EventKeyDown:
		p.handleKeyDown(ev)
	}
}

func (p *PinWindow) handleKeyDown(ev host.Event) {
	vk := ev.VK
	// Dynamic Pin overrides Space, Arrows, and R!
	if p.rec.Kind == KindDynamic {
		switch vk {
		case 0x20: // Space -> Play/Pause
			p.playing = !p.playing
			p.lastTick = time.Now()
			p.win.Invalidate()
			return
		case 0x25: // Left -> Prev frame
			p.playing = false
			if len(p.frames) > 0 {
				p.frameIdx = (p.frameIdx + len(p.frames) - 1) % len(p.frames)
				p.bmpDirty = true
				p.win.Invalidate()
			}
			return
		case 0x27: // Right -> Next frame
			p.playing = false
			if len(p.frames) > 0 {
				p.frameIdx = (p.frameIdx + 1) % len(p.frames)
				p.bmpDirty = true
				p.win.Invalidate()
			}
			return
		case 0x26: // Up -> Speed * 1.5 (max 8x)
			p.playSpeed = min(8.0, p.playSpeed*1.5)
			return
		case 0x28: // Down -> Speed * 2/3 (min 0.1x)
			p.playSpeed = max(0.1, p.playSpeed*2.0/3.0)
			return
		case 'R':
			p.playSpeed = 1.0
			return
		}
	}

	switch vk {
	case 0x1B: // Esc -> Close (Shift+Esc -> Destroy)
		if ev.Mods.Shift {
			p.Destroy()
		} else {
			p.CloseToHistory()
		}
	case 'W':
		if ev.Mods.Ctrl {
			p.CloseToHistory()
		}
	case 'D':
		if ev.Mods.Ctrl {
			p.Destroy()
		} else if ev.Mods.Alt {
			p.mgr.openStitchForSelection(p)
		} else if ev.Mods.Shift && p.rec.Kind == KindImage {
			p.decodeQRAndCopy()
		}
	case 'T':
		p.rec.TopMost = !p.rec.TopMost
		p.win.SetTopMost(p.rec.TopMost)
		_ = p.mgr.store.SavePin(p.rec)
	case 'L':
		p.rec.Locked = !p.rec.Locked
		_ = p.mgr.store.SavePin(p.rec)
		p.win.Invalidate()
	case 'Y':
		p.rec.Shadow = !p.rec.Shadow
		_ = p.mgr.store.SavePin(p.rec)
		p.win.Invalidate()
	case 'B':
		p.SetHidden(true)
	case 'V':
		p.mgr.HideOrShowExcept(p.rec.ID)
	case 'R':
		if p.rec.Kind != KindWindow {
			p.SetThumbnailMode(!p.roiMode)
		}
	case 'H':
		p.doc.Hidden = !p.doc.Hidden
		p.bmpDirty = true
		p.win.Invalidate()
	case 'E':
		p.textSelect = !p.textSelect
		p.win.Invalidate()
	case 'F':
		if ev.Mods.Shift && p.mgr.opts.OnFormulaOCR != nil {
			if im := p.ExportImage(true); im != nil {
				go p.mgr.opts.OnFormulaOCR(im)
			}
			return
		}
		if p.rec.Kind == KindText {
			p.rec.IgnoreFmt = !p.rec.IgnoreFmt
			_ = p.mgr.store.SavePin(p.rec)
			p.win.Invalidate()
		}
	case 'P':
		if p.rec.Kind == KindWindow && p.liveMirror != nil {
			// Freeze live window pin into static Image Pin preserving exact pos/zoom/opacity!
			if snap := p.liveMirror.snapshot(); snap != nil {
				b := p.win.BoundsPx()
				_ = p.mgr.PinImage(snap, capture.Rect{Left: b.Min.X, Top: b.Min.Y, Right: b.Max.X, Bottom: b.Max.Y}, nil)
				p.Destroy()
			}
		}
	case 0x20: // Space -> Open annotation editor on image pin
		if p.rec.Kind == KindImage && p.baseImg != nil {
			_, _ = annotate.OpenImageEditor(annotate.EditorOptions{
				Title:  "标注贴图 · SnipGlyph",
				Base:   p.baseImg,
				Doc:    p.doc,
				OnCopy: func(img *image.NRGBA) { _ = winclip.SetImage(context.Background(), img, true) },
				OnSave: func(img *image.NRGBA) {
					if p.mgr.opts.OnOpenSave != nil {
						p.mgr.opts.OnOpenSave(img)
					}
				},
				OnPin: func(base *image.NRGBA, doc *annotate.Document) {
					p.doc = doc
					p.bmpDirty = true
					host.Post(func() { p.win.Invalidate() })
				},
				OnDocOCR: p.mgr.opts.OnDocOCR,
			})
		}
	case 'C':
		if ev.Mods.Ctrl {
			p.copyPinContent(ev.Mods.Shift, ev.Mods.Alt)
		} else if ev.Mods.Shift && p.mgr.opts.OnOCR != nil {
			if im := p.ExportImage(true); im != nil {
				go p.mgr.opts.OnOCR(im)
			}
		}
	case 'S':
		if ev.Mods.Ctrl && p.mgr.opts.OnOpenSave != nil {
			if im := p.ExportImage(true); im != nil {
				go p.mgr.opts.OnOpenSave(im)
			}
		}
	case 'Q':
		if ev.Mods.Ctrl && p.mgr.opts.OnTranslate != nil {
			go p.mgr.opts.OnTranslate(p.ExportImage(true), p.rec.TextBody)
		} else if ev.Mods.Shift && p.mgr.opts.OnTableOCR != nil {
			if im := p.ExportImage(true); im != nil {
				go p.mgr.opts.OnTableOCR(im)
			}
		}
	case 0xDB: // '[' Opacity -10%
		p.adjustOpacity(-0.10)
	case 0xDD: // ']' Opacity +10%
		p.adjustOpacity(+0.10)
	// Image / Window Pin processing shortcuts 1..8, 0
	case '1':
		p.rec.Transform.Rot90 = (p.rec.Transform.Rot90 + 1) % 4
		p.bmpDirty = true
		p.win.Invalidate()
	case '2':
		p.rec.Transform.Rot90 = (p.rec.Transform.Rot90 + 3) % 4
		p.bmpDirty = true
		p.win.Invalidate()
	case '3':
		p.rec.Transform.FlipH = !p.rec.Transform.FlipH
		p.bmpDirty = true
		p.win.Invalidate()
	case '4':
		p.rec.Transform.FlipV = !p.rec.Transform.FlipV
		p.bmpDirty = true
		p.win.Invalidate()
	case '5':
		if p.rec.Kind != KindWindow {
			p.rec.Transform.Grayscale = !p.rec.Transform.Grayscale
			p.bmpDirty = true
			p.win.Invalidate()
		}
	case '6':
		if p.rec.Kind != KindWindow {
			p.rec.Transform.Invert = !p.rec.Transform.Invert
			p.bmpDirty = true
			p.win.Invalidate()
		}
	case '7':
		if p.rec.Kind != KindWindow {
			p.rec.Transform.Brightness = min(100, p.rec.Transform.Brightness+10)
			p.bmpDirty = true
			p.win.Invalidate()
		}
	case '8':
		if p.rec.Kind != KindWindow {
			p.rec.Transform.Brightness = max(-90, p.rec.Transform.Brightness-10)
			p.bmpDirty = true
			p.win.Invalidate()
		}
	case '0':
		p.rec.Transform = TransformState{}
		p.rec.Opacity = p.mgr.opts.DefaultOpacity
		p.applyOpacity()
		p.bmpDirty = true
		p.win.Invalidate()
	// Arrow key 1px window move
	case 0x25, 0x26, 0x27, 0x28:
		if !p.rec.Locked {
			dx, dy := 0, 0
			switch vk {
			case 0x25:
				dx = -1
			case 0x27:
				dx = 1
			case 0x26:
				dy = -1
			case 0x28:
				dy = 1
			}
			b := p.win.BoundsPx()
			p.win.SetPosition(b.Min.X+dx, b.Min.Y+dy)
			p.rec.X, p.rec.Y = b.Min.X+dx, b.Min.Y+dy
		}
	}
}

func (p *PinWindow) adjustZoom(delta float64) {
	p.setZoom(p.rec.Zoom + delta)
}

func (p *PinWindow) setZoom(z float64) {
	z = max(0.15, min(8.0, z))
	p.rec.Zoom = z
	if p.rec.Kind == KindFormula {
		p.rerenderFormula(float32(z))
	}
	w := max(48, int(math.Round(float64(p.rec.Width)*z)))
	h := max(36, int(math.Round(float64(p.rec.Height)*z)))
	b := p.win.BoundsPx()
	p.win.SetBoundsPx(b.Min.X, b.Min.Y, w, h)
	if p.liveMirror != nil {
		p.liveMirror.update(w, h, byte(p.rec.Opacity*255), true)
	}
	_ = p.mgr.store.SavePin(p.rec)
}

func (p *PinWindow) adjustOpacity(delta float64) {
	p.rec.Opacity = max(0.10, min(1.0, p.rec.Opacity+delta))
	p.applyOpacity()
	_ = p.mgr.store.SavePin(p.rec)
}

func (p *PinWindow) copyPinContent(plainOnly, htmlOnly bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	switch p.rec.Kind {
	case KindImage, KindWindow:
		if im := p.ExportImage(true); im != nil {
			_ = winclip.SetImage(ctx, im, true)
		}
	case KindDynamic:
		// Dual-format copy: current frame bitmap + animated file path!
		if im := p.ExportImage(true); im != nil {
			_ = winclip.SetImageAndFile(ctx, im, p.rec.BlobPath)
		}
	case KindColor:
		_ = winclip.SetText(ctx, p.rec.TextBody, winclip.WriteOptions{})
	case KindFormula:
		_ = winclip.SetText(ctx, p.rec.TextBody, winclip.WriteOptions{})
	case KindFile:
		_ = winclip.SetFiles(ctx, p.rec.Files)
	case KindText:
		if !plainOnly && !htmlOnly && p.htmlSess != nil {
			if sel, err := p.htmlSess.SelectedText(); err == nil && sel != "" {
				_ = winclip.SetText(ctx, sel, winclip.WriteOptions{})
				return
			}
		}
		if htmlOnly && p.rec.HTMLBody != "" {
			_ = winclip.SetText(ctx, p.rec.HTMLBody, winclip.WriteOptions{})
			return
		}
		_ = winclip.SetText(ctx, p.rec.TextBody, winclip.WriteOptions{})
	}
}

func (p *PinWindow) decodeQRAndCopy() {
	im := p.ExportImage(true)
	if im == nil || !native.Available() {
		return
	}
	bgra := capture.NRGBAToBGRA(im)
	if hits, err := native.DecodeBarcodesBGRA(bgra, im.Bounds().Dx(), im.Bounds().Dy(), false); err == nil && len(hits) > 0 {
		_ = winclip.SetText(context.Background(), hits[0].Text, winclip.WriteOptions{})
		if p.mgr.opts.OnToast != nil {
			p.mgr.opts.OnToast("已复制条码/二维码: " + hits[0].Text)
		}
	}
}

func (p *PinWindow) showContextMenu(xDIP, yDIP float32) {
	var items []widget.MenuItem
	add := func(lbl string, fn func()) { items = append(items, widget.MenuItem{Text: lbl, OnClick: fn}) }
	sep := func() { items = append(items, widget.MenuItem{Separator: true}) }

	switch p.rec.Kind {
	case KindColor:
		for _, e := range colorpick.ColorPinCopyEntries(p.parsedColor) {
			val := e.Value
			add("复制 "+e.Label, func() { _ = winclip.SetText(context.Background(), val, winclip.WriteOptions{}) })
		}
		sep()
	case KindFormula:
		add("复制为 LaTeX 代码", func() { _ = winclip.SetText(context.Background(), p.rec.TextBody, winclip.WriteOptions{}) })
		add("复制为 MathML 公式", func() {
			if mml, err := native.ConvertMath(p.rec.TextBody, native.MathML, true); err == nil {
				_ = winclip.SetText(context.Background(), mml, winclip.WriteOptions{})
			}
		})
		add("复制为 Typst", func() {
			if ty, err := native.ConvertMath(p.rec.TextBody, native.MathTypst, true); err == nil {
				_ = winclip.SetText(context.Background(), ty, winclip.WriteOptions{})
			}
		})
		add("复制为 AsciiMath", func() {
			if am, err := native.ConvertMath(p.rec.TextBody, native.AsciiMath, true); err == nil {
				_ = winclip.SetText(context.Background(), am, winclip.WriteOptions{})
			}
		})
		add("打开 Word 文档 (OMML)", func() {
			if omml, err := native.ConvertMath(p.rec.TextBody, native.MathOMML, true); err == nil {
				if docx, err := BuildDOCXWithOMML(omml); err == nil {
					if tmp, err := os.CreateTemp("", "snipglyph-formula-*.docx"); err == nil {
						_, _ = tmp.Write(docx)
						name := tmp.Name()
						_ = tmp.Close()
						_ = exec.Command("cmd", "/c", "start", "", name).Start()
					}
				}
			}
		})
		add("另存为 SVG", func() {
			if svg, err := native.MathToSVG(p.rec.TextBody, true, 36, 0x111111FF); err == nil {
				if path, ok, _ := save.ShowClassicSaveDialog("", "formula.svg"); ok {
					_ = os.WriteFile(path, []byte(svg), 0o644)
				}
			}
		})
		sep()
	case KindFile:
		if len(p.rec.Files) > 0 {
			first := p.rec.Files[0]
			add("打开", func() { _ = exec.Command("cmd", "/c", "start", "", first).Start() })
			add("复制所有文件", func() { _ = winclip.SetFiles(context.Background(), p.rec.Files) })
			add("复制所有文件路径", func() { _ = winclip.SetText(context.Background(), strings.Join(p.rec.Files, "\n"), winclip.WriteOptions{}) })
			add("在资源管理器中查看", func() { save.RevealInExplorer(first) })
			sep()
		}
	case KindDynamic:
		status := fmt.Sprintf("速度: %.1fx · 帧: %d/%d", p.playSpeed, p.frameIdx+1, max(1, len(p.frames)))
		add(status, func() {})
		add("播放 / 暂停 (Space)", func() { p.playing = !p.playing; p.win.Invalidate() })
		add("复制动图/当前帧", func() { p.copyPinContent(false, false) })
		sep()
	case KindWindow:
		add("转换为图像贴图 (P)", func() { p.handleKeyDown(host.Event{VK: 'P'}) })
		sep()
	default:
		add("复制 (Ctrl+C)", func() { p.copyPinContent(false, false) })
		if p.rec.Kind == KindImage {
			add("保存图像 (Ctrl+S)", func() {
				if p.mgr.opts.OnOpenSave != nil {
					go p.mgr.opts.OnOpenSave(p.ExportImage(true))
				}
			})
			add("标注 (Space)", func() { p.handleKeyDown(host.Event{VK: 0x20}) })
			add("识别文字 (Shift+C)", func() {
				if p.mgr.opts.OnOCR != nil {
					go p.mgr.opts.OnOCR(p.ExportImage(true))
				}
			})
			add("翻译 (Ctrl+Q)", func() {
				if p.mgr.opts.OnTranslate != nil {
					go p.mgr.opts.OnTranslate(p.ExportImage(true), "")
				}
			})
			add("打开拼图窗口 (Alt+D)", func() { p.mgr.openStitchForSelection(p) })
			if p.roiMode {
				add("裁剪贴图 (压平标注)", func() {
					if cropped := p.ExportImage(true); cropped != nil {
						p.baseImg = cropped
						p.doc = annotate.NewDocument()
						p.roiMode = false
						p.roiRect = image.Rectangle{}
						p.rec.Width, p.rec.Height = cropped.Bounds().Dx(), cropped.Bounds().Dy()
						p.bmpDirty = true
						p.setZoom(1.0)
					}
				})
			}
		} else if p.rec.Kind == KindText {
			add("忽略/保留格式 (F)", func() { p.rec.IgnoreFmt = !p.rec.IgnoreFmt; p.win.Invalidate() })
			add("翻译", func() {
				if p.mgr.opts.OnTranslate != nil {
					go p.mgr.opts.OnTranslate(nil, p.rec.TextBody)
				}
			})
		}
		sep()
	}

	add("窗口置顶 (T)", func() { p.handleKeyDown(host.Event{VK: 'T'}) })
	add("锁定 (L)", func() { p.handleKeyDown(host.Event{VK: 'L'}) })
	add("鼠标穿透", func() { p.SetClickThrough(!p.clickThrough) })
	if p.rec.Kind != KindWindow {
		add("缩略图模式 (R)", func() { p.SetThumbnailMode(!p.roiMode) })
	}
	add("隐藏选中贴图 (B)", func() { p.SetHidden(true) })
	add("切换贴图组 (Ctrl+`)", func() { p.mgr.ShowGroupSwitcherHUD() })
	sep()
	add("关闭 (Esc)", func() { p.CloseToHistory() })
	add("销毁 (Ctrl+D)", func() { p.Destroy() })

	b := p.win.BoundsPx()
	scale := float32(p.win.DPI()) / 96.0
	sx := b.Min.X + int(xDIP*scale)
	sy := b.Min.Y + int(yDIP*scale)
	widget.ShowPopupMenu(image.Pt(sx, sy), items, nil)
}

// ---------- GPU Rendering ----------

func (p *PinWindow) render(c *gfx.Canvas, now time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	w, h := c.Width(), c.Height()
	keepAnim := false

	switch p.rec.Kind {
	case KindWindow:
		alive, minimized := false, false
		if p.liveMirror != nil {
			alive, minimized = p.liveMirror.state()
		}
		if !alive || minimized {
			c.FillRect(c.Bounds(), pal.WindowBg)
			msg := "源窗口已关闭\n此窗口贴图已失效"
			if alive && minimized {
				msg = "源窗口已最小化\n还原源窗口后自动恢复"
			}
			c.DrawText(msg, c.Bounds().Inset(12, 12), gfx.TextStyle{
				Family: th.FontSans, Size: 13, Weight: 500, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Wrap: true,
			}, pal.Ink)
		} else if p.liveMirror != nil {
			p.liveMirror.update(p.win.WidthPx(), p.win.HeightPx(), byte(p.rec.Opacity*255), true)
		}

	case KindColor:
		c.FillRect(c.Bounds(), pal.WindowBg)
		swR := gfx.Rect{X: 10, Y: 10, W: w - 20, H: 66}
		c.FillRoundedRect(swR, 6, gfx.RGBA(p.parsedColor.R, p.parsedColor.G, p.parsedColor.B, float32(p.parsedColor.A)/255.0))
		c.StrokeRoundedRect(swR, 6, pal.Stroke, 1)
		c.DrawText(p.rec.TextBody, gfx.Rect{X: 12, Y: 82, W: w - 24, H: 22}, gfx.TextStyle{
			Family: th.FontMono, Size: 13, Weight: 600, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter,
		}, pal.Ink)
		entries := colorpick.ColorPinCopyEntries(p.parsedColor)
		info := fmt.Sprintf("RGB %s\nHSV %s\nHSL %s\nHEX %s", entries[0].Value, entries[2].Value, entries[3].Value, entries[6].Value)
		c.DrawText(info, gfx.Rect{X: 12, Y: 106, W: w - 24, H: h - 114}, gfx.TextStyle{
			Family: th.FontMono, Size: 11.5, Weight: 400, Align: gfx.AlignLeading, VAlign: gfx.VAlignNear, Wrap: true,
		}, pal.Ink2)

	case KindFile:
		c.FillRect(c.Bounds(), pal.WindowBg)
		y := float32(10)
		for i, fp := range p.rec.Files {
			if y+26 > h-24 {
				c.DrawText(fmt.Sprintf("...共 %d 项", len(p.rec.Files)), gfx.Rect{X: 12, Y: h - 24, W: w - 24, H: 20}, gfx.TextStyle{
					Family: th.FontSans, Size: 11.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter,
				}, pal.Ink2)
				break
			}
			szStr := "0.00 B"
			if st, err := os.Stat(fp); err == nil && !st.IsDir() {
				szStr = formatByteSize(st.Size())
			}
			row := gfx.Rect{X: 10, Y: y, W: w - 20, H: 24}
			if i%2 == 1 {
				c.FillRoundedRect(row, 4, pal.Layer)
			}
			c.DrawText(filepath.Base(fp), gfx.Rect{X: 16, Y: y, W: w - 92, H: 24}, gfx.TextStyle{
				Family: th.FontSans, Size: 12.5, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Ellipsis: true,
			}, pal.Ink)
			c.DrawText(szStr, gfx.Rect{X: w - 76, Y: y, W: 64, H: 24}, gfx.TextStyle{
				Family: th.FontMono, Size: 11, Align: gfx.AlignTrailing, VAlign: gfx.VAlignCenter,
			}, pal.Ink2)
			y += 26
		}

	case KindText:
		if !p.rec.IgnoreFmt && p.htmlSess != nil {
			if p.htmlDirty || p.bmp == nil || p.cachedW != p.win.WidthPx() || p.cachedH != p.win.HeightPx() {
				if ras, err := p.htmlSess.RenderBGRA(uint32(max(1, p.win.WidthPx())), uint32(max(1, p.win.HeightPx())), 0); err == nil && len(ras.Pix) > 0 {
					com.Release(&p.bmp)
					nrgba := unpremultiplyBGRA(ras.Pix, ras.Width, ras.Height)
					p.bmp, _ = p.win.Surface().NewBitmapFromNRGBA(ras.Width, ras.Height, nrgba.Pix)
					p.cachedW, p.cachedH = ras.Width, ras.Height
					p.htmlDirty = false
				}
			}
			if p.bmp != nil {
				c.DrawBitmap(p.bmp, c.Bounds(), 1.0, false)
			}
		} else {
			c.FillRect(c.Bounds(), pal.WindowBg)
			c.DrawText(p.rec.TextBody, c.Bounds().Inset(10, 10), gfx.TextStyle{
				Family: th.FontSans, Size: 14, Weight: 400, Align: gfx.AlignLeading, VAlign: gfx.VAlignNear, Wrap: true,
			}, pal.Ink)
		}

	case KindDynamic:
		if len(p.frames) > 0 {
			if p.playing && len(p.frames) > 1 {
				delay := time.Duration(float64(p.frameDelays[p.frameIdx]) / p.playSpeed)
				if delay < 16*time.Millisecond {
					delay = 16 * time.Millisecond
				}
				if now.Sub(p.lastTick) >= delay {
					p.frameIdx = (p.frameIdx + 1) % len(p.frames)
					p.lastTick = now
					p.bmpDirty = true
				}
				keepAnim = true
			}
			if p.bmpDirty || p.bmp == nil {
				com.Release(&p.bmp)
				frm := p.frames[p.frameIdx]
				p.bmp, _ = p.win.Surface().NewBitmapFromNRGBA(frm.Bounds().Dx(), frm.Bounds().Dy(), frm.Pix)
				p.bmpDirty = false
			}
			if p.bmp != nil {
				c.DrawBitmap(p.bmp, c.Bounds(), 1.0, false)
			}
		}

	default: // KindImage, KindFormula
		if p.bmpDirty || p.bmp == nil {
			com.Release(&p.bmp)
			if im := p.ExportImage(true); im != nil {
				p.bmp, _ = p.win.Surface().NewBitmapFromNRGBA(im.Bounds().Dx(), im.Bounds().Dy(), im.Pix)
			}
			p.bmpDirty = false
		}
		if p.rec.AlphaMode == AlphaCheckerboard {
			drawCheckerboard(c, c.Bounds())
		}
		if p.bmp != nil {
			c.DrawBitmap(p.bmp, c.Bounds(), 1.0, false)
		}
	}

	// Visual borders: Green (click-through overrides lock), Orange (locked), Accent (multi-selected), Hairline (default)
	borderCol := pal.Stroke
	borderW := float32(1)
	if p.clickThrough {
		borderCol = gfx.RGBA(34, 197, 94, 0.85)
		borderW = 2
	} else if p.rec.Locked {
		borderCol = gfx.RGBA(249, 115, 22, 0.9)
		borderW = 2
	} else if p.mgr.selectedIDs[p.rec.ID] {
		borderCol = pal.Accent
		borderW = 2
	}
	c.StrokeRect(c.Bounds().Inset(borderW/2, borderW/2), borderCol, borderW)

	// Optional title pill
	if p.rec.Title != "" {
		tr := gfx.Rect{X: w/2 - 80, Y: h - 24, W: 160, H: 20}
		c.FillRoundedRect(tr, 4, gfx.RGBA(20, 22, 28, 0.82))
		c.DrawText(p.rec.Title, tr, gfx.TextStyle{
			Family: th.FontSans, Size: 11, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Ellipsis: true,
		}, gfx.Hex(0xFFFFFF, 1))
	}

	// Locked feedback toast ("已锁定，右键解锁")
	if now.Before(p.lockToast) {
		tr := gfx.Rect{X: w/2 - 76, Y: h/2 - 14, W: 152, H: 28}
		c.FillRoundedRect(tr, 6, gfx.RGBA(249, 115, 22, 0.92))
		c.DrawText("已锁定，右键解锁", tr, gfx.TextStyle{
			Family: th.FontSans, Size: 12, Weight: 600, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter,
		}, gfx.Hex(0xFFFFFF, 1))
		keepAnim = true
	}

	return keepAnim
}

// unpremultiplyBGRA converts premultiplied BGRA8888 (from Blitz/resvg) into straight-alpha NRGBA
// so Direct2D NewBitmapFromNRGBA does not double-premultiply anti-aliased edges.
func unpremultiplyBGRA(bgra []byte, w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	n := w * h
	for i := 0; i < n && i*4+3 < len(bgra); i++ {
		o := i * 4
		a := bgra[o+3]
		if a == 0 {
			continue
		}
		if a == 255 {
			img.Pix[o] = bgra[o+2]
			img.Pix[o+1] = bgra[o+1]
			img.Pix[o+2] = bgra[o]
			img.Pix[o+3] = 255
			continue
		}
		af := float64(a)
		img.Pix[o] = byte(min(255, int(math.Round(float64(bgra[o+2])*255.0/af))))
		img.Pix[o+1] = byte(min(255, int(math.Round(float64(bgra[o+1])*255.0/af))))
		img.Pix[o+2] = byte(min(255, int(math.Round(float64(bgra[o])*255.0/af))))
		img.Pix[o+3] = a
	}
	return img
}

func drawCheckerboard(c *gfx.Canvas, r gfx.Rect) {
	const cell = float32(10)
	c1 := gfx.RGBA(236, 236, 236, 1)
	c2 := gfx.RGBA(208, 208, 208, 1)
	c.FillRect(r, c1)
	for y := r.Y; y < r.Bottom(); y += cell {
		rowIdx := int((y - r.Y) / cell)
		for x := r.X; x < r.Right(); x += cell {
			colIdx := int((x - r.X) / cell)
			if (rowIdx+colIdx)%2 == 1 {
				c.FillRect(gfx.Rect{X: x, Y: y, W: min(cell, r.Right()-x), H: min(cell, r.Bottom()-y)}, c2)
			}
		}
	}
}

func loadImageFile(path string) (*image.NRGBA, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	dst := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Src)
	return dst, nil
}

func looksLikeMarkdown(s string) bool {
	return strings.Contains(s, "\n# ") || strings.HasPrefix(s, "# ") ||
		strings.Contains(s, "```") || strings.Contains(s, "$$") ||
		(strings.Contains(s, "|---") && strings.Contains(s, "|"))
}

func formatByteSize(sz int64) string {
	switch {
	case sz >= 1<<30:
		return fmt.Sprintf("%.2f GB", float64(sz)/(1<<30))
	case sz >= 1<<20:
		return fmt.Sprintf("%.2f MB", float64(sz)/(1<<20))
	case sz >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(sz)/(1<<10))
	default:
		return fmt.Sprintf("%d B", sz)
	}
}

func absI(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

var _ = unsafe.Pointer(nil)
