//go:build windows

package longshot

import (
	"fmt"
	"image"
	"sync"

	"time"
	"unsafe"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/winapi"
	"SnipGlyph/internal/winclip"
)

const (
	wdaNone               = 0x00000000
	wdaExcludeFromCapture = 0x00000011

	inputMouse        = 0
	mouseEventWheel   = 0x0800
	mouseEventHWheel  = 0x1000
	wheelDeltaDefault = 120
)

type mouseInputStruct struct {
	dx          int32
	dy          int32
	mouseData   uint32
	dwFlags     uint32
	time        uint32
	dwExtraInfo uintptr
}

type winInputStruct struct {
	typ uint32
	_   uint32 // 64-bit alignment padding before union
	mi  mouseInputStruct
}

type winPoint struct {
	X, Y int32
}

// SetWindowExcludedFromCapture calls Win32 SetWindowDisplayAffinity(WDA_EXCLUDEFROMCAPTURE)
// so our own control bar and live preview window never pollute captured scroll frames.
func SetWindowExcludedFromCapture(hwnd uintptr, exclude bool) bool {
	if hwnd == 0 {
		return false
	}
	flag := uintptr(wdaNone)
	if exclude {
		flag = wdaExcludeFromCapture
	}
	r, _, _ := winapi.SetWindowDisplayAffinity.Call(hwnd, flag)
	return r != 0
}

// SendMouseWheel injects a smooth vertical or horizontal mouse wheel event via Win32 SendInput.
func SendMouseWheel(notches int32, horizontal bool) {
	if notches == 0 {
		return
	}
	flag := uint32(mouseEventWheel)
	data := uint32(int32(-notches * wheelDeltaDefault))
	if horizontal {
		flag = mouseEventHWheel
		data = uint32(int32(notches * wheelDeltaDefault))
	}
	inp := winInputStruct{
		typ: inputMouse,
		mi: mouseInputStruct{
			mouseData: data,
			dwFlags:   flag,
		},
	}
	_, _, _ = winapi.SendInput.Call(1, uintptr(unsafe.Pointer(&inp)), unsafe.Sizeof(inp))
}

func cursorPosPx() image.Point {
	var pt winPoint
	_, _, _ = winapi.GetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	return image.Pt(int(pt.X), int(pt.Y))
}

// OutputAction indicates how the user completed the long-screenshot session.
type OutputAction int

const (
	ActionCancel OutputAction = iota
	ActionCopy
	ActionPin
	ActionEdit
	ActionOCR
	ActionSave
	ActionQuickSave
)

// Result is returned when a live long-screenshot session completes.
type Result struct {
	Action    OutputAction
	Image     *image.NRGBA // Nil in ultra-long mode (use SavedPath) or when canceled
	SavedPath string
	Width     int
	Height    int
	UltraLong bool
}

// Callbacks connects the live long-screenshot session to host actions (Pin/Edit/OCR/Save/QuickSave/Toast).
type Callbacks struct {
	OnCopy      func(img *image.NRGBA)
	OnPin       func(img *image.NRGBA, rect capture.Rect)
	OnEdit      func(img *image.NRGBA)
	OnOCR       func(img *image.NRGBA)
	OnSave      func(img *image.NRGBA, stitcher *Stitcher) string
	OnQuickSave func(img *image.NRGBA, stitcher *Stitcher) string
	OnToast     func(msg string)
}

type btnHit struct {
	id       string
	tip      string
	hk       string
	rect     gfx.Rect
	disabled bool // still names itself on hover, but ignores clicks
}

// Session manages an interactive live long-screenshot capture with floating control bar
// and side real-time stitched preview (with green viewport tracker).
type Session struct {
	mu       sync.Mutex
	rect     capture.Rect
	cfg      Config
	stitcher *Stitcher
	cb       Callbacks

	capturing   bool
	autoScroll  bool
	scrollStep  int32
	lastRes     MatchResult
	failDismiss bool
	done        chan Result
	stopCh      chan struct{}
	loopDone    chan struct{}
	closed      bool

	maskWin    *host.Window
	maskOrigin image.Point
	ctrlWin    *host.Window
	previewWin *host.Window

	previewBmp      *com.ID2D1Bitmap1
	previewDirty    bool
	previewImg      *image.NRGBA
	previewGreen    image.Rectangle
	previewImgRect  gfx.Rect
	hoveringPreview bool
	hoverFrac       float64
	seamSliceImg    *image.NRGBA
	seamSliceOffset int
	seamSliceDirty  bool
	seamSliceBmp    *com.ID2D1Bitmap1
	lastHoverAt     time.Time

	hits       []btnHit
	hot        string
	dragging   bool
	dragStartX int
	dragStartY int
	winStartX  int
	winStartY  int
}

// StartSession opens the live long-screenshot control bar and side preview for `rect`
// and begins capturing scroll frames immediately (or awaits Start if EntryStartStopButtons).
func StartSession(rect capture.Rect, cfg Config, cb Callbacks) (*Session, error) {
	rw, rh := rect.Right-rect.Left, rect.Bottom-rect.Top
	if rw < 16 || rh < 16 {
		return nil, fmt.Errorf("longshot: invalid selection %dx%d", rw, rh)
	}
	if cfg.EntryBehavior == EntryHorizontal {
		cfg.Direction = DirHorizontal
	}
	st := NewStitcher(cfg)
	s := &Session{
		rect:       rect,
		cfg:        cfg,
		stitcher:   st,
		cb:         cb,
		capturing:  cfg.EntryBehavior != EntryManual && cfg.EntryBehavior != EntryStartStopButtons,
		scrollStep: 2,
		done:       make(chan Result, 1),
		stopCh:     make(chan struct{}),
		loopDone:   make(chan struct{}),
	}

	if err := s.openWindows(); err != nil {
		_ = st.Close()
		return nil, err
	}

	go s.captureLoop()
	return s, nil
}

// Wait blocks until the long-screenshot session completes or is canceled.
func (s *Session) Wait() Result {
	return <-s.done
}

func (s *Session) openWindows() error {
	th := theme.Current()
	rw, rh := s.rect.Right-s.rect.Left, s.rect.Bottom-s.rect.Top

	// 0. Fullscreen click-through dimmed mask + glowing selection frame (excluded from capture).
	vs := capture.VirtualScreen()
	s.maskOrigin = image.Pt(vs.Left, vs.Top)
	var maskErr error
	s.maskWin, maskErr = host.NewWindow(host.WindowConfig{
		Title:              "SnipGlyph LongShot Mask",
		BoundsPx:           image.Rect(vs.Left, vs.Top, vs.Right, vs.Bottom),
		WidthDIP:           max(320, vs.Dx()),
		HeightDIP:          max(240, vs.Dy()),
		Frameless:          true,
		PopupStyle:         true,
		ToolWindow:         true,
		OwnedHidden:        true,
		TopMost:            true,
		NoActivate:         true,
		ClickThrough:       true,
		DisableTransitions: true,
		Backdrop:           host.BackdropTransparent,
		Dark:               true,
		Round:              host.RoundNone,
		OnRender:           s.renderMaskOverlay,
		OnDestroy: func() {
			com.Release(&s.seamSliceBmp)
		},
	})
	if maskErr == nil && s.maskWin != nil {
		s.maskWin.SetBoundsPx(vs.Left, vs.Top, vs.Dx(), vs.Dy())
		SetWindowExcludedFromCapture(uintptr(s.maskWin.HWND()), true)
	}

	// 1. Floating icon control bar with smart 3-tier DPI-aware screen-edge placement.
	barW, barH := 560, 42
	var err error
	s.ctrlWin, err = host.NewWindow(host.WindowConfig{
		Title:       "SnipGlyph LongShot",
		WidthDIP:    barW,
		HeightDIP:   barH,
		Frameless:   true,
		PopupStyle:  true,
		ToolWindow:  true,
		OwnedHidden: true,
		TopMost:     true,
		Backdrop:    host.BackdropAcrylic,
		Dark:        th.Dark,
		Round:       host.RoundDefault,
		OnRender:    s.renderControlBar,
		OnEvent:     s.handleControlEvent,
		OnDestroy:   func() { widget.HidePopupTooltip() },
	})
	if err != nil {
		return err
	}
	wa, dpi := host.WorkAreaForRect(image.Rect(s.rect.Left, s.rect.Top, s.rect.Right, s.rect.Bottom))
	if dpi <= 0 {
		dpi = s.ctrlWin.DPI()
	}
	lsScale := func(dip int) int { return int(float32(dip)*float32(dpi)/96.0 + 0.5) }
	barWPx, barHPx := lsScale(barW), lsScale(barH)
	gapPx := lsScale(10)
	barX := max(wa.Min.X+8, min(s.rect.Left+(rw-barWPx)/2, wa.Max.X-barWPx-8))
	barY := s.rect.Bottom + gapPx
	if barY+barHPx > wa.Max.Y-8 {
		barY = s.rect.Top - barHPx - gapPx
		if barY < wa.Min.Y+8 {
			barY = wa.Max.Y - barHPx - 16
		}
	}
	s.ctrlWin.SetBoundsPx(barX, barY, barWPx, barHPx)
	if s.cfg.ExcludeToolbarWDA {
		SetWindowExcludedFromCapture(uintptr(s.ctrlWin.HWND()), true)
	}

	// 2. Side real-time stitched preview panel (flips left or docks inside top-right near monitor edge!).
	prevW, prevH := 236, min(640, max(280, rh*96/max(96, dpi)))
	s.previewWin, err = host.NewWindow(host.WindowConfig{
		Title:       "SnipGlyph LongShot Preview",
		WidthDIP:    prevW,
		HeightDIP:   prevH,
		Frameless:   true,
		PopupStyle:  true,
		ToolWindow:  true,
		OwnedHidden: true,
		TopMost:     true,
		NoActivate:  true,
		Backdrop:    host.BackdropAcrylic,
		Dark:        th.Dark,
		Round:       host.RoundDefault,
		OnRender:    s.renderPreview,
		OnEvent:     s.handlePreviewEvent,
		OnDestroy: func() {
			com.Release(&s.previewBmp)
		},
	})
	if err != nil {
		s.ctrlWin.Close()
		if s.maskWin != nil {
			s.maskWin.Close()
		}
		return err
	}
	prevWPx, prevHPx := lsScale(prevW), lsScale(prevH)
	prevX := s.rect.Right + lsScale(12)
	if prevX+prevWPx > wa.Max.X-6 {
		prevX = s.rect.Left - prevWPx - lsScale(12)
		if prevX < wa.Min.X+6 {
			prevX = wa.Max.X - prevWPx - 12
		}
	}
	prevY := max(wa.Min.Y+8, min(s.rect.Top, wa.Max.Y-prevHPx-8))
	s.previewWin.SetBoundsPx(prevX, prevY, prevWPx, prevHPx)
	if s.cfg.ExcludeToolbarWDA {
		SetWindowExcludedFromCapture(uintptr(s.previewWin.HWND()), true)
	}

	if s.maskWin != nil {
		s.maskWin.Show(false)
	}
	s.ctrlWin.FadeShow(true, th.ReducedMotion)
	s.previewWin.FadeShow(false, th.ReducedMotion)
	return nil
}

func (s *Session) captureLoop() {
	defer close(s.loopDone)
	ticker := time.NewTicker(80 * time.Millisecond)
	defer ticker.Stop()

	grabber, _ := capture.NewRegionGrabber(s.rect)
	if grabber != nil {
		defer grabber.Close()
	}

	autoTick := 0
	staleAutoTicks := 0
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.mu.Lock()
			capturing := s.capturing
			autoScroll := s.autoScroll
			dir := s.cfg.Direction
			step := s.scrollStep
			s.mu.Unlock()

			if !capturing {
				continue
			}

			// Adaptive auto-scroll (only active while cursor stays inside the selection rect).
			cursorInRect := false
			if autoScroll {
				pt := cursorPosPx()
				cursorInRect = pt.X >= s.rect.Left && pt.X <= s.rect.Right && pt.Y >= s.rect.Top && pt.Y <= s.rect.Bottom
				autoTick++
				if autoTick%2 == 0 && cursorInRect {
					SendMouseWheel(step, dir == DirHorizontal)
				}
			} else {
				staleAutoTicks = 0
			}

			var (
				img *image.NRGBA
				err error
			)
			if grabber != nil {
				img, err = grabber.Grab(false, !s.cfg.ExcludeToolbarWDA)
			} else {
				img, _, err = capture.DirectGrab(s.rect, false)
			}
			if err != nil || img == nil {
				continue
			}

			res := s.stitcher.Feed(img)

			s.mu.Lock()
			s.lastRes = res
			if res.Matched {
				s.failDismiss = false
				// Adapt auto-scroll speed so overlap remains ~35-55% of viewport.
				if autoScroll && res.Delta > 0 {
					ratio := float64(res.Delta) / float64(max(1, res.ViewportLen))
					if ratio > 0.60 && s.scrollStep > 1 {
						s.scrollStep--
					} else if ratio < 0.18 && s.scrollStep < 6 {
						s.scrollStep++
					}
				}
			}
			reachedBottom := false
			if autoScroll && cursorInRect {
				if res.Changed || res.Delta > 0 {
					staleAutoTicks = 0
				} else {
					staleAutoTicks++
					if staleAutoTicks >= 10 {
						s.autoScroll = false
						staleAutoTicks = 0
						reachedBottom = true
					}
				}
			} else {
				staleAutoTicks = 0
			}
			if reachedBottom && s.cb.OnToast != nil {
				cbToast := s.cb.OnToast
				go cbToast(i18n.Tr("已到达页面底部，自动停止滚动"))
			}
			if res.Changed || s.previewImg == nil {
				thumb, green := s.stitcher.PreviewThumbnail(220, 620)
				s.previewImg = thumb
				s.previewGreen = green
				s.previewDirty = true
			}
			s.mu.Unlock()

			host.Post(func() {
				if s.ctrlWin != nil && !s.ctrlWin.Closed() {
					s.ctrlWin.Invalidate()
				}
				if s.previewWin != nil && !s.previewWin.Closed() {
					s.previewWin.Invalidate()
				}
			})
		}
	}
}

func (s *Session) finish(action OutputAction) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.capturing = false
	s.autoScroll = false
	close(s.stopCh)
	s.mu.Unlock()

	// Immediately dismiss all TopMost overlays & tooltips on the UI thread so export
	// dialogs (Save / Edit / OCR) never open trapped behind a fullscreen dimmed mask.
	widget.HidePopupTooltip()
	if s.previewWin != nil && !s.previewWin.Closed() {
		s.previewWin.Close()
	}
	if s.ctrlWin != nil && !s.ctrlWin.Closed() {
		s.ctrlWin.Close()
	}
	if s.maskWin != nil && !s.maskWin.Closed() {
		s.maskWin.Close()
	}

	go func() {
		<-s.loopDone
		w, h := s.stitcher.Dimensions()
		ultra := s.stitcher.IsUltraLong()
		res := Result{
			Action:    action,
			Width:     w,
			Height:    h,
			UltraLong: ultra,
		}

		if action != ActionCancel {
			if !ultra {
				if img, err := s.stitcher.ExportImage(); err == nil {
					res.Image = img
				}
			}
			switch action {
			case ActionCopy:
				if res.Image != nil {
					if s.cb.OnCopy != nil {
						s.cb.OnCopy(res.Image)
					} else {
						winclip.SetImageAsync(res.Image, true, nil)
					}
				}
			case ActionPin:
				if res.Image != nil && s.cb.OnPin != nil {
					s.cb.OnPin(res.Image, s.rect)
				}
			case ActionEdit:
				if res.Image != nil && s.cb.OnEdit != nil {
					s.cb.OnEdit(res.Image)
				}
			case ActionOCR:
				if res.Image != nil && s.cb.OnOCR != nil {
					s.cb.OnOCR(res.Image)
				}
			case ActionSave:
				if s.cb.OnSave != nil {
					var saved string
					host.Do(func() {
						saved = s.cb.OnSave(res.Image, s.stitcher)
					})
					res.SavedPath = saved
				} else {
					for {
						var picked string
						var ok bool
						host.Do(func() {
							picked, ok, _ = save.ShowClassicSaveDialog("", fmt.Sprintf("longshot_%dx%d.png", w, h))
						})
						if !ok || picked == "" {
							break
						}
						if err := s.stitcher.SaveToFile(picked, 92); err == nil {
							res.SavedPath = picked
							break
						} else if s.cb.OnToast != nil {
							s.cb.OnToast(i18n.Trf("保存失败（%v），请换目录重试", err))
						}
					}
				}
			case ActionQuickSave:
				if s.cb.OnQuickSave != nil {
					res.SavedPath = s.cb.OnQuickSave(res.Image, s.stitcher)
				}
			}
		}

		_ = s.stitcher.Close()
		s.done <- res
	}()
}

func (s *Session) handleControlEvent(ev host.Event) {
	switch ev.Kind {
	case host.EventMouseMove:
		if s.dragging && s.ctrlWin != nil {
			cur := host.CursorPos()
			nx := s.winStartX + (cur.X - s.dragStartX)
			ny := s.winStartY + (cur.Y - s.dragStartY)
			s.ctrlWin.SetPosition(nx, ny)
			s.ctrlWin.SetCursor(host.CursorSizeAll)
			return
		}
		old := s.hot
		s.hot = ""
		var hit btnHit
		for _, b := range s.hits {
			if b.rect.Contains(ev.X, ev.Y) {
				s.hot = b.id
				hit = b
				break
			}
		}
		if s.ctrlWin != nil {
			if s.hot == "grip" {
				s.ctrlWin.SetCursor(host.CursorSizeAll)
			} else if s.hot != "" && !hit.disabled {
				s.ctrlWin.SetCursor(host.CursorHand)
			} else {
				s.ctrlWin.SetCursor(host.CursorArrow)
			}
		}
		if s.hot != old && s.ctrlWin != nil {
			s.ctrlWin.Invalidate()
			if hit.tip != "" {
				wb := s.ctrlWin.BoundsPx()
				sc := float32(s.ctrlWin.DPI()) / 96.0
				anchor := image.Rect(
					wb.Min.X+int(hit.rect.X*sc),
					wb.Min.Y+int(hit.rect.Y*sc),
					wb.Min.X+int(hit.rect.Right()*sc),
					wb.Min.Y+int(hit.rect.Bottom()*sc),
				)
				widget.ShowPopupTooltip(anchor, hit.tip, hit.hk)
			} else {
				widget.HidePopupTooltip()
			}
		}
	case host.EventMouseLeave:
		s.hot = ""
		widget.HidePopupTooltip()
		if s.ctrlWin != nil {
			s.ctrlWin.Invalidate()
		}
	case host.EventMouseDown:
		widget.HidePopupTooltip()
		if ev.Button != host.ButtonLeft {
			return
		}
		for _, b := range s.hits {
			if b.rect.Contains(ev.X, ev.Y) {
				if b.disabled {
					return
				}
				if b.id == "grip" && s.ctrlWin != nil {
					cur := host.CursorPos()
					wb := s.ctrlWin.BoundsPx()
					s.dragging = true
					s.dragStartX, s.dragStartY = cur.X, cur.Y
					s.winStartX, s.winStartY = wb.Min.X, wb.Min.Y
					s.ctrlWin.SetCapture()
					return
				}
				s.invokeButton(b.id)
				return
			}
		}
	case host.EventMouseUp:
		if s.dragging {
			s.dragging = false
			if s.ctrlWin != nil {
				s.ctrlWin.ReleaseCapture()
			}
		}
	case host.EventKeyDown:
		s.handleKeyDown(ev)
	}
}

func (s *Session) keyMatch(id string, ev host.Event, fallbackVK uint32, fCtrl, fShift, fAlt bool) bool {
	if s.cfg.Shortcuts != nil {
		return s.cfg.Shortcuts.Match(id, ev.VK, ev.Mods.Ctrl, ev.Mods.Shift, ev.Mods.Alt)
	}
	return ev.VK == fallbackVK && ev.Mods.Ctrl == fCtrl && ev.Mods.Shift == fShift && ev.Mods.Alt == fAlt
}

func (s *Session) notifyUltraLongUnsupported(action string) {
	if s.cfg.OnToast != nil {
		s.cfg.OnToast(i18n.Tr("超长截图暂不支持") + action + i18n.Tr("，请使用保存 (Ctrl+S) 或快速保存 (Ctrl+Shift+S)"))
	}
}

func (s *Session) handleKeyDown(ev host.Event) {
	ultra := s.stitcher.IsUltraLong()
	switch {
	case s.keyMatch("shared.cancel", ev, 0x1B, false, false, false):
		s.finish(ActionCancel)
	case s.keyMatch("shared.quicksave", ev, 'S', true, true, false):
		s.finish(ActionQuickSave)
	case s.keyMatch("shared.save", ev, 'S', true, false, false):
		s.finish(ActionSave)
	case s.keyMatch("shared.copy", ev, 'C', true, false, false):
		if ultra {
			s.notifyUltraLongUnsupported(i18n.Tr("复制到剪贴板"))
		} else {
			s.finish(ActionCopy)
		}
	case s.keyMatch("shared.ocr", ev, 'C', false, true, false):
		if ultra {
			s.notifyUltraLongUnsupported(i18n.Tr("文字识别"))
		} else {
			s.finish(ActionOCR)
		}
	case s.keyMatch("cap.pin", ev, 'T', true, false, false):
		if ultra {
			s.notifyUltraLongUnsupported(i18n.Tr("贴图"))
		} else {
			s.finish(ActionPin)
		}
	case s.cfg.SingleKeyShortcuts && s.keyMatch("ls.autoscroll", ev, 'A', false, false, false):
		s.invokeButton("auto")
	case s.cfg.SingleKeyShortcuts && ev.VK == 'J' && ev.Mods.Shift && !ev.Mods.Ctrl && !ev.Mods.Alt:
		if s.stitcher.TrimHead(-48) {
			s.refreshPreviewNow()
		}
	case s.cfg.SingleKeyShortcuts && ev.VK == 'K' && ev.Mods.Shift && !ev.Mods.Ctrl && !ev.Mods.Alt:
		if s.stitcher.TrimTail(-48) {
			s.refreshPreviewNow()
		}
	case s.cfg.SingleKeyShortcuts && ev.VK == 'L' && ev.Mods.Shift && !ev.Mods.Ctrl && !ev.Mods.Alt:
		if s.stitcher.ResetTrim() {
			s.refreshPreviewNow()
		}
	case s.cfg.SingleKeyShortcuts && s.keyMatch("ls.trim_head", ev, 'J', false, false, false):
		s.invokeButton("trim_head")
	case s.cfg.SingleKeyShortcuts && s.keyMatch("ls.trim_tail", ev, 'K', false, false, false):
		s.invokeButton("trim_tail")
	case s.cfg.SingleKeyShortcuts && s.keyMatch("ls.reset", ev, 'L', false, false, false):
		s.invokeButton("reset")
	case s.cfg.SingleKeyShortcuts && s.keyMatch("ls.edit", ev, 'E', false, false, false):
		if ultra {
			s.notifyUltraLongUnsupported(i18n.Tr("进入编辑"))
		} else {
			s.finish(ActionEdit)
		}
	}
}

func (s *Session) invokeButton(id string) {
	ultra := s.stitcher.IsUltraLong()
	switch id {
	case "play":
		s.mu.Lock()
		s.capturing = !s.capturing
		s.mu.Unlock()
	case "dir":
		s.mu.Lock()
		if s.cfg.Direction == DirVertical {
			s.cfg.Direction = DirHorizontal
		} else {
			s.cfg.Direction = DirVertical
		}
		d := s.cfg.Direction
		s.mu.Unlock()
		s.stitcher.SetDirection(d)
	case "auto":
		s.mu.Lock()
		s.autoScroll = !s.autoScroll
		if s.autoScroll {
			s.capturing = true
		}
		s.mu.Unlock()
	case "autotrim":
		s.mu.Lock()
		s.cfg.AutoTrim = !s.cfg.AutoTrim
		on := s.cfg.AutoTrim
		s.mu.Unlock()
		s.stitcher.SetAutoTrim(on)
	case "trim_head":
		s.stitcher.TrimHead(48)
		s.refreshPreviewNow()
	case "trim_tail":
		s.stitcher.TrimTail(48)
		s.refreshPreviewNow()
	case "reset":
		s.stitcher.Reset()
		s.refreshPreviewNow()
	case "edit":
		if !ultra {
			s.finish(ActionEdit)
		}
	case "ocr":
		if !ultra {
			s.finish(ActionOCR)
		}
	case "pin":
		if !ultra {
			s.finish(ActionPin)
		}
	case "copy":
		if !ultra {
			s.finish(ActionCopy)
		}
	case "save":
		s.finish(ActionSave)
	case "cancel":
		s.finish(ActionCancel)
	}
	if s.ctrlWin != nil && !s.ctrlWin.Closed() {
		s.ctrlWin.Invalidate()
	}
	if s.maskWin != nil && !s.maskWin.Closed() {
		s.maskWin.Invalidate()
	}
}

func (s *Session) refreshPreviewNow() {
	thumb, green := s.stitcher.PreviewThumbnail(220, 620)
	s.mu.Lock()
	s.previewImg = thumb
	s.previewGreen = green
	s.previewDirty = true
	s.mu.Unlock()
	if s.previewWin != nil && !s.previewWin.Closed() {
		s.previewWin.Invalidate()
	}
}

func (s *Session) handlePreviewEvent(ev host.Event) {
	switch ev.Kind {
	case host.EventMouseDown:
		if ev.Button == host.ButtonLeft {
			s.mu.Lock()
			if !s.lastRes.Matched && !s.failDismiss {
				s.failDismiss = true
				s.mu.Unlock()
				s.previewWin.Invalidate()
				return
			}
			s.mu.Unlock()
		}
	case host.EventMouseMove:
		s.mu.Lock()
		r := s.previewImgRect
		dir := s.cfg.Direction
		wasHovering := s.hoveringPreview
		prevOff := s.seamSliceOffset
		lastHover := s.lastHoverAt
		s.mu.Unlock()
		if r.W > 4 && r.H > 4 && r.Contains(ev.X, ev.Y) {
			now := time.Now()
			if wasHovering && now.Sub(lastHover) < 25*time.Millisecond {
				return
			}
			var frac float64
			var viewLen int
			if dir == DirHorizontal {
				frac = float64(ev.X-r.X) / float64(r.W)
				viewLen = s.rect.Dx()
			} else {
				frac = float64(ev.Y-r.Y) / float64(r.H)
				viewLen = s.rect.Dy()
			}
			queryPrev := -1
			if wasHovering {
				queryPrev = prevOff
			}
			slice, off, changed := s.stitcher.PreviewSliceAtIfChanged(frac, viewLen, queryPrev)
			if !changed {
				return
			}
			s.mu.Lock()
			s.lastHoverAt = now
			s.hoveringPreview = slice != nil
			s.hoverFrac = frac
			s.seamSliceImg = slice
			s.seamSliceOffset = off
			s.seamSliceDirty = true
			s.mu.Unlock()
			if s.previewWin != nil && !s.previewWin.Closed() {
				s.previewWin.Invalidate()
			}
			if s.maskWin != nil && !s.maskWin.Closed() {
				s.maskWin.Invalidate()
			}
		} else {
			s.clearSeamHover()
		}
	case host.EventMouseLeave:
		s.clearSeamHover()
	case host.EventMouseWheel:
		// Reversible wheel trim on preview: Ctrl+Wheel adjusts head, Shift+Wheel adjusts tail.
		step := 32
		if ev.WheelDelta > 0 {
			step = -32 // scroll up restores trimmed pixels
		}
		if ev.Mods.Ctrl {
			if s.stitcher.TrimHead(step) {
				s.refreshPreviewNow()
			}
		} else if ev.Mods.Shift {
			if s.stitcher.TrimTail(step) {
				s.refreshPreviewNow()
			}
		}
	}
}

func (s *Session) clearSeamHover() {
	s.mu.Lock()
	was := s.hoveringPreview
	s.hoveringPreview = false
	s.seamSliceImg = nil
	s.mu.Unlock()
	if was {
		if s.previewWin != nil && !s.previewWin.Closed() {
			s.previewWin.Invalidate()
		}
		if s.maskWin != nil && !s.maskWin.Closed() {
			s.maskWin.Invalidate()
		}
	}
}

func (s *Session) renderControlBar(c *gfx.Canvas, _ time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	w, h := c.Width(), c.Height()
	c.DrawFluentSurface(gfx.Rect{W: w, H: h}, 8, pal.Flyout, pal.StrokeStrong, pal.Bevel, th.Dark)

	s.mu.Lock()
	capturing := s.capturing
	autoScroll := s.autoScroll
	autoTrim := s.cfg.AutoTrim
	dir := s.cfg.Direction
	s.mu.Unlock()

	cw, ch := s.stitcher.Dimensions()
	ultra := s.stitcher.IsUltraLong()

	type item struct {
		id       string
		tip      string
		hk       string
		ic       icons.ID
		text     string
		w        float32
		active   bool
		disabled bool
		primary  bool
		danger   bool
		divider  bool
	}
	dirIc, dirTip := icons.ScrollV, i18n.Tr("当前纵向拼接 (点击切换横向)")
	if dir == DirHorizontal {
		dirIc, dirTip = icons.ScrollH, i18n.Tr("当前横向拼接 (点击切换纵向)")
	}
	playIc, playTip := icons.Play, i18n.Tr("继续拼接捕获")
	if capturing {
		playIc, playTip = icons.Pause, i18n.Tr("暂停拼接捕获")
	}
	items := []item{
		{id: "grip", tip: i18n.Tr("拖拽移动控制栏"), ic: icons.GripDots, w: 16},
		{divider: true, w: 7},
		{id: "play", tip: playTip, ic: playIc, w: 30, active: capturing},
		{id: "dir", tip: dirTip, ic: dirIc, w: 30},
		{id: "auto", tip: i18n.Tr("自动滚动页面"), hk: "A", ic: icons.LongShot, w: 30, active: autoScroll},
		{id: "autotrim", tip: i18n.Tr("自动裁剪首尾重复边栏"), ic: icons.Crop, w: 30, active: autoTrim},
		{divider: true, w: 7},
		{id: "trim_head", tip: i18n.Tr("裁剪顶部/左侧"), hk: "J", ic: icons.TrimTop, w: 28},
		{id: "trim_tail", tip: i18n.Tr("裁剪底部/右侧"), hk: "K", ic: icons.TrimBottom, w: 28},
		{id: "reset", tip: i18n.Tr("清空重新开始"), hk: "L", ic: icons.Refresh, w: 28},
		{divider: true, w: 7},
		{id: "edit", tip: i18n.Tr("完成后标注编辑"), hk: "E", ic: icons.Pencil, w: 30, disabled: ultra},
		{id: "ocr", tip: i18n.Tr("识别长图文字"), hk: "Shift+C", ic: icons.OCR, w: 30, disabled: ultra},
		{id: "pin", tip: i18n.Tr("贴到屏幕"), hk: "Ctrl+T", ic: icons.Pin, w: 30, disabled: ultra},
		{id: "copy", tip: i18n.Tr("复制到剪贴板"), hk: "Ctrl+C", ic: icons.Copy, w: 30, disabled: ultra},
		{id: "save", tip: i18n.Tr("保存长截图"), hk: "Ctrl+S", ic: icons.Save, text: i18n.Tr("保存"), w: 62, primary: true},
		{id: "cancel", tip: i18n.Tr("取消长截图"), hk: "Esc", ic: icons.Close, w: 28, danger: true},
	}

	s.hits = s.hits[:0]
	x := float32(6)
	y := float32(6)
	bh := h - 12
	for _, it := range items {
		if it.divider {
			c.Line(x+3.5, 11, x+3.5, h-11, pal.Stroke, 1, false)
			x += it.w
			continue
		}
		r := gfx.Rect{X: x, Y: y, W: it.w, H: bh}
		hitTip := it.tip
		if it.disabled {
			hitTip += i18n.Tr("（超长截图不支持）")
		}
		s.hits = append(s.hits, btnHit{id: it.id, tip: hitTip, hk: it.hk, rect: r, disabled: it.disabled})
		fg := pal.Ink
		if it.primary {
			c.FillRoundedRect(r, 5, pal.Accent)
			fg = pal.OnAccent
		} else if it.danger && s.hot == it.id {
			c.FillRoundedRect(r, 5, pal.Danger.MulAlpha(0.18))
			fg = pal.Danger
		} else if it.active {
			c.FillRoundedRect(r, 5, pal.SelectedBg)
			fg = pal.Accent
		} else if s.hot == it.id && !it.disabled && it.id != "grip" {
			c.FillRoundedRect(r, 5, pal.HoverStrong)
		}
		if it.disabled {
			fg = pal.Ink3.MulAlpha(0.45)
		} else if it.id == "grip" {
			fg = pal.Ink3
		}
		if it.text != "" {
			icons.Draw(c, it.ic, gfx.Rect{X: r.X + 7, Y: r.Y + (r.H-15)*0.5, W: 15, H: 15}, fg)
			c.DrawText(it.text, gfx.Rect{X: r.X + 24, Y: r.Y, W: r.W - 28, H: r.H}, gfx.TextStyle{
				Family: th.FontSans, Size: 12, Weight: 500, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter,
			}, fg)
		} else {
			icSz := float32(16)
			if it.id == "grip" {
				icSz = 14
			}
			icons.Draw(c, it.ic, gfx.Rect{X: r.X + (r.W-icSz)*0.5, Y: r.Y + (r.H-icSz)*0.5, W: icSz, H: icSz}, fg)
		}
		x += it.w + 2.5
	}

	// Trailing live dimensions pill (always fits inside 560 DIP!).
	status := fmt.Sprintf("%d×%d", cw, ch)
	if ultra {
		status = i18n.Tr("超长 ") + status
	}
	c.DrawText(status, gfx.Rect{X: x + 2, Y: 0, W: max(40, w-x-8), H: h}, gfx.TextStyle{
		Family:  th.FontSans,
		Size:    11,
		Weight:  500,
		Align:   gfx.AlignTrailing,
		VAlign:  gfx.VAlignCenter,
		Tabular: true,
	}, pal.Ink2)
	return false
}

func (s *Session) renderPreview(c *gfx.Canvas, _ time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	w, h := c.Width(), c.Height()
	if s.previewWin == nil || !s.previewWin.Transparent() {
		c.FillRect(c.Bounds(), pal.WindowBg)
	}
	c.FillRoundedRect(gfx.Rect{X: 0, Y: 0, W: w, H: h}, 8, pal.LayerStrong)
	c.StrokeRoundedRect(gfx.Rect{X: 0, Y: 0, W: w, H: h}, 8, pal.Stroke, 1)

	s.mu.Lock()
	img := s.previewImg
	green := s.previewGreen
	dirty := s.previewDirty
	s.previewDirty = false
	res := s.lastRes
	dismissed := s.failDismiss
	s.mu.Unlock()

	cw, ch := s.stitcher.Dimensions()
	hdr := i18n.Trf("长截图实时预览 · %dx%d", cw, ch)
	if res.UltraLong {
		hdr += i18n.Tr(" (超长)")
	}
	c.DrawText(hdr, gfx.Rect{X: 10, Y: 6, W: w - 20, H: 20}, gfx.TextStyle{
		Family: th.FontSans,
		Size:   11.5,
		Weight: 500,
		Align:  gfx.AlignLeading,
		VAlign: gfx.VAlignCenter,
	}, pal.Ink)

	if img != nil {
		if dirty || s.previewBmp == nil {
			com.Release(&s.previewBmp)
			if bmp, err := s.previewWin.Surface().NewBitmapFromNRGBA(img.Bounds().Dx(), img.Bounds().Dy(), img.Pix); err == nil {
				s.previewBmp = bmp
			}
		}
		if s.previewBmp != nil {
			iw := float32(img.Bounds().Dx())
			ih := float32(img.Bounds().Dy())
			ox := (w - iw) * 0.5
			oy := float32(30)
			if oy+ih > h-10 {
				sc := (h - 40) / ih
				iw *= sc
				ih *= sc
				ox = (w - iw) * 0.5
			}
			imgR := gfx.Rect{X: ox, Y: oy, W: iw, H: ih}
			s.mu.Lock()
			s.previewImgRect = imgR
			hovering := s.hoveringPreview
			hFrac := s.hoverFrac
			dir := s.cfg.Direction
			s.mu.Unlock()
			c.DrawBitmap(s.previewBmp, imgR, 1.0, false)

			// Hover scanline indicating the 1:1 seam detail currently shown in the capture frame.
			if hovering {
				if dir == DirHorizontal {
					sx := imgR.X + imgR.W*float32(hFrac)
					c.Line(sx, imgR.Y, sx, imgR.Y+imgR.H, pal.Accent, 2, false)
				} else {
					sy := imgR.Y + imgR.H*float32(hFrac)
					c.Line(imgR.X, sy, imgR.X+imgR.W, sy, pal.Accent, 2, false)
				}
			}

			// Draw green viewport tracker rectangle!
			if !green.Empty() {
				sx := iw / float32(max(1, img.Bounds().Dx()))
				sy := ih / float32(max(1, img.Bounds().Dy()))
				gr := gfx.Rect{
					X: ox + float32(green.Min.X)*sx,
					Y: oy + float32(green.Min.Y)*sy,
					W: float32(green.Dx()) * sx,
					H: float32(green.Dy()) * sy,
				}
				c.StrokeRoundedRect(gr, 2, gfx.RGBA(34, 197, 94, 1), 2.0)
			}
		}
	}

	// Dismissible match failure banner.
	if !res.Matched && res.FailMessage != "" && !dismissed {
		br := gfx.Rect{X: 8, Y: h - 46, W: w - 16, H: 38}
		c.FillRoundedRect(br, 6, gfx.RGBA(180, 48, 48, 0.92))
		c.DrawText(res.FailMessage+i18n.Tr(" (点击忽略)"), br, gfx.TextStyle{
			Family: th.FontSans,
			Size:   10.5,
			Align:  gfx.AlignCenter,
			VAlign: gfx.VAlignCenter,
			Wrap:   true,
		}, gfx.RGBA(255, 255, 255, 1))
	}
	return false
}

func (s *Session) renderMaskOverlay(c *gfx.Canvas, _ time.Time) bool {
	if s.maskWin == nil {
		return false
	}
	w, h := c.Width(), c.Height()
	scale := float32(s.maskWin.DPI()) / 96.0
	if scale <= 0 {
		scale = 1
	}

	hx := float32(s.rect.Left-s.maskOrigin.X) / scale
	hy := float32(s.rect.Top-s.maskOrigin.Y) / scale
	hw := float32(s.rect.Right-s.rect.Left) / scale
	hh := float32(s.rect.Bottom-s.rect.Top) / scale

	// 4 outer dimmed shadow quadrants (interior hole remains 100% alpha=0 clear).
	dim := gfx.RGBA(0, 0, 0, 0.44)
	if hy > 0 {
		c.FillRect(gfx.Rect{X: 0, Y: 0, W: w, H: hy}, dim)
	}
	if bot := hy + hh; bot < h {
		c.FillRect(gfx.Rect{X: 0, Y: bot, W: w, H: h - bot}, dim)
	}
	if hx > 0 {
		c.FillRect(gfx.Rect{X: 0, Y: max(0, hy), W: hx, H: min(hh, h-max(0, hy))}, dim)
	}
	if rt := hx + hw; rt < w {
		c.FillRect(gfx.Rect{X: rt, Y: max(0, hy), W: w - rt, H: min(hh, h-max(0, hy))}, dim)
	}

	s.mu.Lock()
	capturing := s.capturing
	autoScroll := s.autoScroll
	hovering := s.hoveringPreview
	seamImg := s.seamSliceImg
	seamOff := s.seamSliceOffset
	seamDirty := s.seamSliceDirty
	s.seamSliceDirty = false
	dir := s.cfg.Direction
	s.mu.Unlock()

	if hovering && seamImg != nil {
		if seamDirty || s.seamSliceBmp == nil {
			_ = s.maskWin.Surface().UpdateBitmapFromNRGBA(&s.seamSliceBmp, seamImg.Bounds().Dx(), seamImg.Bounds().Dy(), seamImg.Stride, seamImg.Pix)
		}
		if s.seamSliceBmp != nil {
			dw := float32(seamImg.Bounds().Dx()) / scale
			dh := float32(seamImg.Bounds().Dy()) / scale
			// Center 1:1 native-pixel seam preview cleanly inside the capture hole.
			dx := hx + (hw-dw)*0.5
			dy := hy + (hh-dh)*0.5
			c.FillRect(gfx.Rect{X: hx, Y: hy, W: hw, H: hh}, gfx.RGBA(12, 14, 18, 0.92))
			c.DrawBitmap(s.seamSliceBmp, gfx.Rect{X: dx, Y: dy, W: dw, H: dh}, 1.0, false)
		}
	}

	accent := gfx.RGBA(4, 133, 247, 1) // #0485F7 Brand Blue
	badgeTxt := i18n.Trf("长截图 · 滚动捕获中  %d×%d", s.rect.Dx(), s.rect.Dy())
	if autoScroll && capturing {
		badgeTxt = i18n.Trf("长截图 · 自动滚动中  %d×%d", s.rect.Dx(), s.rect.Dy())
	} else if !capturing {
		accent = gfx.RGBA(245, 158, 11, 1) // Amber paused
		badgeTxt = i18n.Trf("长截图 · 已暂停  %d×%d", s.rect.Dx(), s.rect.Dy())
	}
	if hovering && seamImg != nil {
		if dir == DirHorizontal {
			badgeTxt = i18n.Trf("1:1 接缝预览 · X=%d", seamOff)
		} else {
			badgeTxt = i18n.Trf("1:1 接缝预览 · Y=%d", seamOff)
		}
	}

	// Draw outer halo + crisp 2 DIP frame + 4 corner L-brackets strictly OUTSIDE the hole.
	hole := gfx.Rect{X: hx, Y: hy, W: hw, H: hh}
	c.StrokeRect(hole.Inset(-2.5, -2.5), accent.WithAlpha(0.28), 3.0)
	c.StrokeRect(hole.Inset(-1.0, -1.0), accent, 2.0)

	arm := min(float32(16), min(hw, hh)*0.25)
	if arm >= 6 {
		ox0, oy0 := hx-1.5, hy-1.5
		ox1, oy1 := hx+hw+1.5, hy+hh+1.5
		bw := float32(3.0)
		// NW
		c.Line(ox0, oy0, ox0+arm, oy0, accent, bw, true)
		c.Line(ox0, oy0, ox0, oy0+arm, accent, bw, true)
		// NE
		c.Line(ox1-arm, oy0, ox1, oy0, accent, bw, true)
		c.Line(ox1, oy0, ox1, oy0+arm, accent, bw, true)
		// SW
		c.Line(ox0, oy1-arm, ox0, oy1, accent, bw, true)
		c.Line(ox0, oy1, ox0+arm, oy1, accent, bw, true)
		// SE
		c.Line(ox1-arm, oy1, ox1, oy1, accent, bw, true)
		c.Line(ox1, oy1-arm, ox1, oy1, accent, bw, true)
	}

	// Top-left status badge outside the capture hole.
	th := theme.Current()
	pillW := float32(216)
	pillH := float32(24)
	pillY := hy - pillH - 6
	if pillY >= 4 {
		pillX := max(4, min(hx, w-pillW-4))
		pillR := gfx.Rect{X: pillX, Y: pillY, W: pillW, H: pillH}
		c.FillRoundedRect(pillR, 6, gfx.RGBA(18, 20, 26, 0.86))
		c.StrokeRoundedRect(pillR, 6, accent.WithAlpha(0.65), 1)
		c.FillCircle(pillR.X+11, pillR.Y+pillH*0.5, 3.5, accent)
		c.DrawText(badgeTxt, gfx.Rect{X: pillR.X + 20, Y: pillR.Y, W: pillR.W - 26, H: pillH},
			gfx.TextStyle{Family: th.FontSans, Size: 11, Weight: 500, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Tabular: true},
			gfx.RGBA(248, 250, 252, 1))
	}
	return false
}
