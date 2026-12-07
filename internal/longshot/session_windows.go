//go:build windows

package longshot

import (
	"context"
	"fmt"
	"image"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/winclip"
)

var (
	user32LS           = syscall.NewLazyDLL("user32.dll")
	procSetWinDispAff  = user32LS.NewProc("SetWindowDisplayAffinity")
	procSendInputLS    = user32LS.NewProc("SendInput")
	procGetCursorPosLS = user32LS.NewProc("GetCursorPos")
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
	r, _, _ := procSetWinDispAff.Call(hwnd, flag)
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
	_, _, _ = procSendInputLS.Call(1, uintptr(unsafe.Pointer(&inp)), unsafe.Sizeof(inp))
}

func cursorPosPx() image.Point {
	var pt winPoint
	_, _, _ = procGetCursorPosLS.Call(uintptr(unsafe.Pointer(&pt)))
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
	id   string
	rect gfx.Rect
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
	closed      bool

	ctrlWin    *host.Window
	previewWin *host.Window

	previewBmp   *com.ID2D1Bitmap1
	previewDirty bool
	previewImg   *image.NRGBA
	previewGreen image.Rectangle

	hits []btnHit
	hot  string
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

	// 1. Floating control bar directly below (or above) the selection.
	barW, barH := 640, 44
	barX := s.rect.Left + (rw-barW)/2
	barY := s.rect.Bottom + 10
	if barX < 8 {
		barX = 8
	}

	var err error
	s.ctrlWin, err = host.NewWindow(host.WindowConfig{
		Title:       "SnipGlyph LongShot",
		WidthDIP:    barW,
		HeightDIP:   barH,
		Frameless:   true,
		OwnedHidden: true,
		TopMost:     true,
		Backdrop:    host.BackdropAcrylic,
		Dark:        th.Dark,
		Round:       host.RoundSmall,
		OnRender:    s.renderControlBar,
		OnEvent:     s.handleControlEvent,
	})
	if err != nil {
		return err
	}
	s.ctrlWin.SetBoundsPx(barX, barY, barW, barH)
	if s.cfg.ExcludeToolbarWDA {
		SetWindowExcludedFromCapture(uintptr(s.ctrlWin.HWND()), true)
	}

	// 2. Side real-time stitched preview panel to the right (or left) of selection.
	prevW, prevH := 240, min(680, max(280, rh))
	prevX := s.rect.Right + 12
	prevY := s.rect.Top
	s.previewWin, err = host.NewWindow(host.WindowConfig{
		Title:       "SnipGlyph LongShot Preview",
		WidthDIP:    prevW,
		HeightDIP:   prevH,
		Frameless:   true,
		OwnedHidden: true,
		TopMost:     true,
		Backdrop:    host.BackdropAcrylic,
		Dark:        th.Dark,
		Round:       host.RoundSmall,
		OnRender:    s.renderPreview,
		OnEvent:     s.handlePreviewEvent,
		OnDestroy: func() {
			com.Release(&s.previewBmp)
		},
	})
	if err != nil {
		s.ctrlWin.Close()
		return err
	}
	s.previewWin.SetBoundsPx(prevX, prevY, prevW, prevH)
	if s.cfg.ExcludeToolbarWDA {
		SetWindowExcludedFromCapture(uintptr(s.previewWin.HWND()), true)
	}

	s.ctrlWin.FadeShow(true, th.ReducedMotion)
	s.previewWin.FadeShow(false, th.ReducedMotion)
	return nil
}

func (s *Session) captureLoop() {
	ticker := time.NewTicker(80 * time.Millisecond)
	defer ticker.Stop()

	autoTick := 0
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
			if autoScroll {
				autoTick++
				if autoTick%2 == 0 {
					pt := cursorPosPx()
					if pt.X >= s.rect.Left && pt.X <= s.rect.Right && pt.Y >= s.rect.Top && pt.Y <= s.rect.Bottom {
						SendMouseWheel(step, dir == DirHorizontal)
					}
				}
			}

			img, _, err := capture.DirectGrab(s.rect, false)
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
	w, h := s.stitcher.Dimensions()
	ultra := s.stitcher.IsUltraLong()
	s.mu.Unlock()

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
					_ = winclip.SetImage(context.Background(), res.Image, true)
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
				res.SavedPath = s.cb.OnSave(res.Image, s.stitcher)
			} else if p, ok, _ := save.ShowClassicSaveDialog("", fmt.Sprintf("longshot_%dx%d.png", w, h)); ok {
				if err := s.stitcher.SaveToFile(p, 92); err == nil {
					res.SavedPath = p
				}
			}
		case ActionQuickSave:
			if s.cb.OnQuickSave != nil {
				res.SavedPath = s.cb.OnQuickSave(res.Image, s.stitcher)
			}
		}
	}

	_ = s.stitcher.Close()
	if s.previewWin != nil && !s.previewWin.Closed() {
		s.previewWin.Close()
	}
	if s.ctrlWin != nil && !s.ctrlWin.Closed() {
		s.ctrlWin.Close()
	}
	s.done <- res
}

func (s *Session) handleControlEvent(ev host.Event) {
	switch ev.Kind {
	case host.EventMouseMove:
		old := s.hot
		s.hot = ""
		for _, b := range s.hits {
			if b.rect.Contains(ev.X, ev.Y) {
				s.hot = b.id
				break
			}
		}
		if s.hot != old && s.ctrlWin != nil {
			s.ctrlWin.Invalidate()
		}
	case host.EventMouseDown:
		if ev.Button != host.ButtonLeft {
			return
		}
		for _, b := range s.hits {
			if b.rect.Contains(ev.X, ev.Y) {
				s.invokeButton(b.id)
				return
			}
		}
	case host.EventKeyDown:
		ctrl := ev.Mods.Ctrl
		shift := ev.Mods.Shift
		switch ev.VK {
		case 0x1B: // Esc
			s.finish(ActionCancel)
		case 'C':
			if ctrl && !s.stitcher.IsUltraLong() {
				s.finish(ActionCopy)
			} else if shift && !s.stitcher.IsUltraLong() {
				s.finish(ActionOCR)
			}
		case 'T':
			if ctrl && !s.stitcher.IsUltraLong() {
				s.finish(ActionPin)
			}
		case 'S':
			if ctrl && shift {
				s.finish(ActionQuickSave)
			} else if ctrl {
				s.finish(ActionSave)
			}
		default:
			if !s.cfg.SingleKeyShortcuts || ctrl {
				return
			}
			switch ev.VK {
			case 'A':
				s.invokeButton("auto")
			case 'J':
				s.invokeButton("trim_head")
			case 'K':
				s.invokeButton("trim_tail")
			case 'L':
				s.invokeButton("reset")
			case 'E':
				if !s.stitcher.IsUltraLong() {
					s.finish(ActionEdit)
				}
			}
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
	if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft {
		s.mu.Lock()
		if !s.lastRes.Matched && !s.failDismiss {
			s.failDismiss = true
			s.mu.Unlock()
			s.previewWin.Invalidate()
			return
		}
		s.mu.Unlock()
	}
}

func (s *Session) renderControlBar(c *gfx.Canvas, _ time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	w, h := c.Width(), c.Height()
	c.FillRect(c.Bounds(), pal.WindowBg)
	c.FillRoundedRect(gfx.Rect{X: 0, Y: 0, W: w, H: h}, 8, pal.LayerStrong)
	c.StrokeRoundedRect(gfx.Rect{X: 0.5, Y: 0.5, W: w - 1, H: h - 1}, 8, pal.Stroke, 1)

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
		label    string
		w        float32
		active   bool
		disabled bool
		primary  bool
	}
	dirLbl := "纵向"
	if dir == DirHorizontal {
		dirLbl = "横向"
	}
	playLbl := "开始"
	if capturing {
		playLbl = "暂停"
	}
	items := []item{
		{id: "play", label: playLbl, w: 46, active: capturing},
		{id: "dir", label: dirLbl, w: 44},
		{id: "auto", label: "自动滚", w: 54, active: autoScroll},
		{id: "autotrim", label: "回退裁", w: 54, active: autoTrim},
		{id: "trim_head", label: "裁头", w: 40},
		{id: "trim_tail", label: "裁尾", w: 40},
		{id: "reset", label: "重来", w: 40},
		{id: "edit", label: "编辑", w: 40, disabled: ultra},
		{id: "ocr", label: "OCR", w: 40, disabled: ultra},
		{id: "pin", label: "贴图", w: 40, disabled: ultra},
		{id: "copy", label: "复制", w: 40, disabled: ultra},
		{id: "save", label: "保存", w: 44, primary: true},
		{id: "cancel", label: "✕", w: 28},
	}

	s.hits = s.hits[:0]
	x := float32(8)
	y := float32(7)
	bh := h - 14
	for _, it := range items {
		r := gfx.Rect{X: x, Y: y, W: it.w, H: bh}
		s.hits = append(s.hits, btnHit{id: it.id, rect: r})

		bg := pal.Control
		fg := pal.Ink
		if it.primary {
			bg = pal.Accent
			fg = gfx.RGBA(255, 255, 255, 1)
		} else if it.active {
			bg = pal.SelectedBg
			fg = pal.Accent
		} else if s.hot == it.id && !it.disabled {
			bg = pal.ControlHover
		}
		if it.disabled {
			fg = pal.Ink3
		}
		c.FillRoundedRect(r, 5, bg)
		c.DrawText(it.label, r, gfx.TextStyle{
			Family: th.FontSans,
			Size:   11.5,
			Align:  gfx.AlignCenter,
			VAlign: gfx.VAlignCenter,
		}, fg)
		x += it.w + 4
	}

	// Trailing status dimensions badge.
	status := fmt.Sprintf("%dx%d", cw, ch)
	if ultra {
		status = "超长 " + status
	}
	if x+30 < w {
		c.DrawText(status, gfx.Rect{X: x + 2, Y: y, W: w - x - 8, H: bh}, gfx.TextStyle{
			Family:  th.FontMono,
			Size:    10.5,
			Align:   gfx.AlignTrailing,
			VAlign:  gfx.VAlignCenter,
			Tabular: true,
		}, pal.Ink2)
	}
	return false
}

func (s *Session) renderPreview(c *gfx.Canvas, _ time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	w, h := c.Width(), c.Height()
	c.FillRect(c.Bounds(), pal.WindowBg)
	c.FillRoundedRect(gfx.Rect{X: 0, Y: 0, W: w, H: h}, 8, pal.LayerStrong)
	c.StrokeRoundedRect(gfx.Rect{X: 0.5, Y: 0.5, W: w - 1, H: h - 1}, 8, pal.Stroke, 1)

	s.mu.Lock()
	img := s.previewImg
	green := s.previewGreen
	dirty := s.previewDirty
	s.previewDirty = false
	res := s.lastRes
	dismissed := s.failDismiss
	s.mu.Unlock()

	cw, ch := s.stitcher.Dimensions()
	hdr := fmt.Sprintf("长截图实时预览 · %dx%d", cw, ch)
	if res.UltraLong {
		hdr += " (超长)"
	}
	c.DrawText(hdr, gfx.Rect{X: 10, Y: 6, W: w - 20, H: 20}, gfx.TextStyle{
		Family: th.FontSans,
		Size:   11.5,
		Weight: 600,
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
			c.DrawBitmap(s.previewBmp, gfx.Rect{X: ox, Y: oy, W: iw, H: ih}, 1.0, false)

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
		c.DrawText(res.FailMessage+" (点击忽略)", br, gfx.TextStyle{
			Family: th.FontSans,
			Size:   10.5,
			Align:  gfx.AlignCenter,
			VAlign: gfx.VAlignCenter,
			Wrap:   true,
		}, gfx.RGBA(255, 255, 255, 1))
	}
	return false
}
