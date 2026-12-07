//go:build windows

package recorder

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/longshot"
	"SnipGlyph/internal/save"
)

// Callbacks wires recording completion into SnipGlyph's Pin / Toast / Save system.
type Callbacks struct {
	OnPinDynamic func(gifPath string)
	OnToast      func(msg string)
}

type recHit struct {
	id   string
	rect gfx.Rect
}

// LiveSession manages an active screen recording with floating WDA-excluded HUD,
// countdown delay, pause/resume, re-record, dual WASAPI audio tracks, and input hook capture.
type LiveSession struct {
	mu       sync.Mutex
	rect     capture.Rect
	cfg      Config
	cb       Callbacks
	archive  *SessionArchive
	sysAudio *WASAPITrack
	micAudio *WASAPITrack
	inputRec *InputRecorder

	paused       bool
	countdownRem int
	startedAt    time.Time
	pausedAccum  time.Duration
	pauseAt      time.Time
	stopped      bool
	stopCh       chan struct{}

	hudWin *host.Window
	hits   []recHit
	hot    string
}

// StartRecording starts a new Normal or Quick MP4 screen recording for `rect`.
func StartRecording(rect capture.Rect, cfg Config, cb Callbacks) (*LiveSession, error) {
	rw, rh := rect.Right-rect.Left, rect.Bottom-rect.Top
	if rw < 16 || rh < 16 {
		return nil, fmt.Errorf("recorder: invalid capture rect %dx%d", rw, rh)
	}
	if cfg.FPS <= 0 {
		cfg.FPS = 24
	}
	arch, err := CreateArchive(cfg.RecoveryRootDir, rw, rh, cfg.FPS)
	if err != nil {
		return nil, err
	}
	s := &LiveSession{
		rect:         rect,
		cfg:          cfg,
		cb:           cb,
		archive:      arch,
		countdownRem: max(0, cfg.DelaySec),
		stopCh:       make(chan struct{}),
	}
	if err := s.openHUD(); err != nil {
		_ = arch.Cleanup()
		return nil, err
	}
	go s.recordLoop()
	return s, nil
}

// TogglePause pauses or resumes the live recording (also called from JS `SnipGlyph.gifShotPause`).
func (s *LiveSession) TogglePause() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped || s.countdownRem > 0 {
		return
	}
	s.paused = !s.paused
	if s.paused {
		s.pauseAt = time.Now()
	} else {
		s.pausedAccum += time.Since(s.pauseAt)
	}
	if s.sysAudio != nil {
		s.sysAudio.SetPaused(s.paused)
	}
	if s.micAudio != nil {
		s.micAudio.SetPaused(s.paused)
	}
	if s.inputRec != nil {
		s.inputRec.SetPaused(s.paused)
	}
	if s.hudWin != nil && !s.hudWin.Closed() {
		s.hudWin.Invalidate()
	}
}

func (s *LiveSession) openHUD() error {
	th := theme.Current()
	rw := s.rect.Right - s.rect.Left
	barW, barH := 420, 44
	barX := s.rect.Left + (rw-barW)/2
	barY := s.rect.Bottom + 10
	if barX < 8 {
		barX = 8
	}
	var err error
	s.hudWin, err = host.NewWindow(host.WindowConfig{
		Title:       "SnipGlyph Recorder",
		WidthDIP:    barW,
		HeightDIP:   barH,
		Frameless:   true,
		OwnedHidden: true,
		TopMost:     true,
		Backdrop:    host.BackdropAcrylic,
		Dark:        th.Dark,
		Round:       host.RoundSmall,
		OnRender:    s.renderHUD,
		OnEvent:     s.handleHUDEvent,
	})
	if err != nil {
		return err
	}
	s.hudWin.SetBoundsPx(barX, barY, barW, barH)
	if s.cfg.ToolbarOverlap != ToolbarOverlapAlwaysShow {
		longshot.SetWindowExcludedFromCapture(uintptr(s.hudWin.HWND()), true)
	}
	s.hudWin.FadeShow(true, th.ReducedMotion)
	return nil
}

func (s *LiveSession) recordLoop() {
	// Countdown phase (0 / 1 / 2 / 3 / 5 / 10 s).
	for {
		s.mu.Lock()
		rem := s.countdownRem
		s.mu.Unlock()
		if rem <= 0 {
			break
		}
		host.Post(func() {
			if s.hudWin != nil && !s.hudWin.Closed() {
				s.hudWin.Invalidate()
			}
		})
		select {
		case <-s.stopCh:
			return
		case <-time.After(time.Second):
			s.mu.Lock()
			s.countdownRem--
			s.mu.Unlock()
		}
	}

	s.mu.Lock()
	s.startedAt = time.Now()
	if s.cfg.RecordSystemAudio && s.cfg.Mode == ModeNormal {
		s.sysAudio = StartWASAPITrack(s.archive.SystemAudioPath(), true)
		s.archive.Manifest.HasSysAudio = true
	}
	if s.cfg.RecordMic && s.cfg.Mode == ModeNormal {
		s.micAudio = StartWASAPITrack(s.archive.MicAudioPath(), false)
		s.archive.Manifest.HasMicAudio = true
	}
	if s.cfg.RecordInputEvents && s.cfg.Mode == ModeNormal {
		s.inputRec = StartInputRecorder(s.rect)
	}
	fps := max(5, s.cfg.FPS)
	s.mu.Unlock()

	interval := time.Second / time.Duration(fps)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	manifestTick := 0
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.mu.Lock()
			paused := s.paused
			tsMs := (time.Since(s.startedAt) - s.pausedAccum).Milliseconds()
			s.mu.Unlock()
			if paused {
				continue
			}
			img, _, err := capture.DirectGrab(s.rect, s.cfg.Mode == ModeQuickMP4)
			if err != nil || img == nil {
				continue
			}
			s.mu.Lock()
			_ = s.archive.AppendFrame(tsMs, img)
			manifestTick++
			if manifestTick%fps == 0 {
				_ = s.archive.SaveManifest()
			}
			s.mu.Unlock()
			host.Post(func() {
				if s.hudWin != nil && !s.hudWin.Closed() {
					s.hudWin.Invalidate()
				}
			})
		}
	}
}

func (s *LiveSession) stopAndFinish(cancel bool) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	close(s.stopCh)
	sysA := s.sysAudio
	micA := s.micAudio
	inpR := s.inputRec
	arch := s.archive
	mode := s.cfg.Mode
	s.mu.Unlock()

	if sysA != nil {
		_ = sysA.Stop()
	}
	if micA != nil {
		_ = micA.Stop()
	}
	if inpR != nil {
		arch.Events = inpR.Stop()
	}
	arch.Manifest.Completed = !cancel
	_ = arch.SaveManifest()
	_ = arch.Close()

	host.Do(func() {
		if s.hudWin != nil && !s.hudWin.Closed() {
			s.hudWin.Close()
		}
	})

	if cancel || len(arch.Manifest.Frames) == 0 {
		_ = arch.Cleanup()
		return
	}

	if mode == ModeQuickMP4 {
		outPath := s.cfg.QuickOutputPath
		if outPath == "" {
			if p, ok, _ := save.ShowClassicSaveDialog("", fmt.Sprintf("recording_%s.mp4", time.Now().Format("20060102_150405"))); ok {
				outPath = p
			}
		}
		if outPath != "" {
			ed := DefaultEditParams(arch.Manifest.DurationMs)
			ed.Quality = s.cfg.Quality
			ed.UseHardwareAccel = s.cfg.UseHardwareAccel
			ed.Overlay.ShowCursor = false
			ed.Overlay.ShowKeys = false
			go func() {
				err := Export(arch, ed, outPath, FormatMP4, nil)
				_ = arch.Cleanup()
				if s.cb.OnToast != nil {
					if err != nil {
						s.cb.OnToast("快速录屏保存失败: " + err.Error())
					} else {
						s.cb.OnToast("已保存快速录屏: " + filepath.Base(outPath))
					}
				}
			}()
		} else {
			_ = arch.Cleanup()
		}
		return
	}

	// Normal mode -> launch Fluent 2 GPU Playback & Edit window on UI thread!
	host.Post(func() {
		_, _ = OpenPlaybackEditor(arch, s.cfg, s.cb)
	})
}

func (s *LiveSession) restartRecording() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	rw, rh := s.rect.Right-s.rect.Left, s.rect.Bottom-s.rect.Top
	old := s.archive
	if next, err := CreateArchive(s.cfg.RecoveryRootDir, rw, rh, s.cfg.FPS); err == nil {
		s.archive = next
		s.startedAt = time.Now()
		s.pausedAccum = 0
		s.paused = false
		go func() { _ = old.Cleanup() }()
	}
	s.mu.Unlock()
	if s.hudWin != nil {
		s.hudWin.Invalidate()
	}
}

func (s *LiveSession) handleHUDEvent(ev host.Event) {
	switch ev.Kind {
	case host.EventMouseMove:
		old := s.hot
		s.hot = ""
		for _, h := range s.hits {
			if h.rect.Contains(ev.X, ev.Y) {
				s.hot = h.id
				break
			}
		}
		if s.hot != old && s.hudWin != nil {
			s.hudWin.Invalidate()
		}
	case host.EventMouseDown:
		if ev.Button != host.ButtonLeft {
			return
		}
		for _, h := range s.hits {
			if h.rect.Contains(ev.X, ev.Y) {
				switch h.id {
				case "pause":
					s.TogglePause()
				case "restart":
					s.restartRecording()
				case "stop":
					go s.stopAndFinish(false)
				case "cancel":
					go s.stopAndFinish(true)
				}
				return
			}
		}
	case host.EventKeyDown:
		if ev.VK == 0x1B {
			go s.stopAndFinish(true)
		} else if ev.VK == 0x20 {
			s.TogglePause()
		}
	}
}

func (s *LiveSession) renderHUD(c *gfx.Canvas, _ time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	w, h := c.Width(), c.Height()
	c.FillRect(c.Bounds(), pal.WindowBg)
	c.FillRoundedRect(gfx.Rect{W: w, H: h}, 8, pal.LayerStrong)
	c.StrokeRoundedRect(gfx.Rect{X: 0.5, Y: 0.5, W: w - 1, H: h - 1}, 8, pal.Stroke, 1)

	s.mu.Lock()
	rem := s.countdownRem
	paused := s.paused
	durMs := s.archive.Manifest.DurationMs
	fps := s.cfg.FPS
	s.mu.Unlock()

	dotCol := gfx.RGBA(239, 68, 68, 1)
	if paused {
		dotCol = gfx.RGBA(245, 158, 11, 1)
	}
	c.FillCircle(18, h*0.5, 5, dotCol)

	status := fmt.Sprintf("%s · %dFPS", formatMMSS(int(durMs/1000)), fps)
	if rem > 0 {
		status = fmt.Sprintf("倒计时 %ds", rem)
	}
	c.DrawText(status, gfx.Rect{X: 30, Y: 0, W: 118, H: h},
		gfx.TextStyle{Family: th.FontMono, Size: 12, Weight: 600, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Tabular: true}, pal.Ink)

	s.hits = s.hits[:0]
	addBtn := func(id, label string, x, bw float32, primary bool) {
		r := gfx.Rect{X: x, Y: 7, W: bw, H: h - 14}
		s.hits = append(s.hits, recHit{id: id, rect: r})
		bg := pal.Control
		fg := pal.Ink
		if primary {
			bg = gfx.RGBA(220, 38, 38, 1)
			fg = gfx.RGBA(255, 255, 255, 1)
		} else if s.hot == id {
			bg = pal.ControlHover
		}
		c.FillRoundedRect(r, 5, bg)
		c.DrawText(label, r, gfx.TextStyle{Family: th.FontSans, Size: 11.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, fg)
	}
	pauseLbl := "暂停"
	if paused {
		pauseLbl = "继续"
	}
	addBtn("pause", pauseLbl, 156, 56, false)
	addBtn("restart", "重录", 218, 56, false)
	addBtn("stop", "完成", 280, 68, true)
	addBtn("cancel", "取消", 354, 56, false)
	return false
}

// ---------- Fluent 2 GPU Playback & Non-Destructive Edit Window ----------

// PlaybackEditor hosts interactive playback, timeline trimming, 4-edge crop, 0.2..2.0X speed,
// dual-track audio mixing, live mouse/keystroke/progress overlay styling, and MP4/GIF/WebP export.
type PlaybackEditor struct {
	mu      sync.Mutex
	archive *SessionArchive
	edit    EditParams
	cb      Callbacks

	playing   bool
	playTsMs  int64
	lastTick  time.Time
	exporting bool
	exportPct float64
	statusMsg string

	win      *host.Window
	frameBmp *com.ID2D1Bitmap1
	dirty    bool
	hits     []recHit
	hot      string
}

// OpenPlaybackEditor opens the non-destructive recording playback and editing window.
func OpenPlaybackEditor(arch *SessionArchive, cfg Config, cb Callbacks) (*PlaybackEditor, error) {
	th := theme.Current()
	ed := DefaultEditParams(arch.Manifest.DurationMs)
	ed.Quality = cfg.Quality
	ed.UseHardwareAccel = cfg.UseHardwareAccel

	pe := &PlaybackEditor{
		archive:  arch,
		edit:     ed,
		cb:       cb,
		playing:  true,
		lastTick: time.Now(),
		dirty:    true,
	}
	var err error
	pe.win, err = host.NewWindow(host.WindowConfig{
		Title:     "SnipGlyph 录屏回放与剪辑",
		WidthDIP:  980,
		HeightDIP: 660,
		Resizable: true,
		Backdrop:  host.BackdropMica,
		Dark:      th.Dark,
		Round:     host.RoundDefault,
		OnRender:  pe.render,
		OnEvent:   pe.handleEvent,
		OnDestroy: func() {
			com.Release(&pe.frameBmp)
		},
	})
	if err != nil {
		return nil, err
	}
	pe.win.FadeShow(true, th.ReducedMotion)
	return pe, nil
}

func (pe *PlaybackEditor) handleEvent(ev host.Event) {
	switch ev.Kind {
	case host.EventMouseMove:
		old := pe.hot
		pe.hot = ""
		for _, h := range pe.hits {
			if h.rect.Contains(ev.X, ev.Y) {
				pe.hot = h.id
				break
			}
		}
		if pe.hot != old {
			pe.win.Invalidate()
		}
	case host.EventMouseDown:
		if ev.Button != host.ButtonLeft {
			return
		}
		for _, h := range pe.hits {
			if h.rect.Contains(ev.X, ev.Y) {
				pe.invokeAction(h.id, ev.X, h.rect)
				return
			}
		}
	case host.EventKeyDown:
		if ev.VK == 0x20 {
			pe.mu.Lock()
			pe.playing = !pe.playing
			pe.lastTick = time.Now()
			pe.mu.Unlock()
			pe.win.Invalidate()
		}
	}
}

func (pe *PlaybackEditor) invokeAction(id string, clickX float32, r gfx.Rect) {
	pe.mu.Lock()
	dur := max(int64(1), pe.archive.Manifest.DurationMs)
	switch id {
	case "timeline":
		frac := float64(clickX-r.X) / float64(max(1, r.W))
		pe.playTsMs = int64(math.Round(math.Max(0, math.Min(1, frac)) * float64(dur)))
		pe.dirty = true
	case "play":
		pe.playing = !pe.playing
		pe.lastTick = time.Now()
	case "trim_in":
		pe.edit.TrimStartMs = pe.playTsMs
		if pe.edit.TrimEndMs <= pe.edit.TrimStartMs {
			pe.edit.TrimEndMs = dur
		}
	case "trim_out":
		pe.edit.TrimEndMs = pe.playTsMs
		if pe.edit.TrimEndMs <= pe.edit.TrimStartMs {
			pe.edit.TrimStartMs = 0
		}
	case "speed":
		speeds := []float64{0.2, 0.5, 1.0, 1.25, 1.5, 2.0}
		next := speeds[0]
		for i, sp := range speeds {
			if math.Abs(pe.edit.Speed-sp) < 0.05 {
				next = speeds[(i+1)%len(speeds)]
				break
			}
		}
		pe.edit.Speed = next
	case "cursor":
		pe.edit.Overlay.ShowCursor = !pe.edit.Overlay.ShowCursor
		pe.dirty = true
	case "smooth":
		pe.edit.Overlay.SmoothCursor = !pe.edit.Overlay.SmoothCursor
		pe.dirty = true
	case "keys":
		pe.edit.Overlay.ShowKeys = !pe.edit.Overlay.ShowKeys
		pe.dirty = true
	case "progress":
		pe.edit.Overlay.Progress = (pe.edit.Overlay.Progress + 1) % 4
		pe.dirty = true
	case "sys_mute":
		pe.edit.SystemMuted = !pe.edit.SystemMuted
	case "mic_mute":
		pe.edit.MicMuted = !pe.edit.MicMuted
	case "quality":
		pe.edit.Quality = (pe.edit.Quality + 1) % 3
	case "hw_test":
		pe.statusMsg = "正在测试 GPU 硬件加速..."
		go func() {
			err := TestHardwareAccel()
			pe.mu.Lock()
			if err == nil {
				pe.edit.UseHardwareAccel = true
				pe.statusMsg = "硬件加速测试通过，已启用"
			} else {
				pe.edit.UseHardwareAccel = false
				pe.statusMsg = "硬件加速不可用，保持软件编码"
			}
			pe.mu.Unlock()
			host.Post(func() {
				if pe.win != nil && !pe.win.Closed() {
					pe.win.Invalidate()
				}
			})
		}()
	case "exp_mp4":
		pe.mu.Unlock()
		pe.triggerExport(FormatMP4, false)
		return
	case "exp_gif":
		pe.mu.Unlock()
		pe.triggerExport(FormatGIF, false)
		return
	case "exp_webp":
		pe.mu.Unlock()
		pe.triggerExport(FormatWebP, false)
		return
	case "pin_gif":
		pe.mu.Unlock()
		pe.triggerExport(FormatGIF, true)
		return
	}
	pe.mu.Unlock()
	pe.win.Invalidate()
}

func (pe *PlaybackEditor) triggerExport(fmtKind ExportFormat, pinDynamic bool) {
	pe.mu.Lock()
	if pe.exporting {
		pe.mu.Unlock()
		return
	}
	ed := pe.edit
	pe.mu.Unlock()

	var outPath string
	if pinDynamic {
		outPath = filepath.Join(os.TempDir(), fmt.Sprintf("snipglyph_pin_%d.gif", time.Now().UnixNano()))
	} else {
		defName := fmt.Sprintf("recording_%s.%s", time.Now().Format("20060102_150405"), string(fmtKind))
		p, ok, _ := save.ShowClassicSaveDialog("", defName)
		if !ok || p == "" {
			return
		}
		outPath = p
	}

	pe.mu.Lock()
	pe.exporting = true
	pe.exportPct = 0
	pe.statusMsg = "正在导出 " + string(fmtKind) + "..."
	pe.mu.Unlock()
	pe.win.Invalidate()

	go func() {
		err := Export(pe.archive, ed, outPath, fmtKind, func(frac float64) {
			pe.mu.Lock()
			pe.exportPct = frac
			pe.mu.Unlock()
			host.Post(func() {
				if pe.win != nil && !pe.win.Closed() {
					pe.win.Invalidate()
				}
			})
		})
		pe.mu.Lock()
		pe.exporting = false
		if err != nil {
			pe.statusMsg = "导出失败: " + err.Error()
		} else {
			pe.statusMsg = "已导出: " + filepath.Base(outPath)
		}
		pe.mu.Unlock()
		host.Post(func() {
			if pe.win != nil && !pe.win.Closed() {
				pe.win.Invalidate()
			}
		})

		if err == nil && pinDynamic && pe.cb.OnPinDynamic != nil {
			pe.cb.OnPinDynamic(outPath)
		}
	}()
}

func (pe *PlaybackEditor) render(c *gfx.Canvas, now time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	w, h := c.Width(), c.Height()
	c.FillRect(c.Bounds(), pal.WindowBg)

	pe.mu.Lock()
	dur := max(int64(1), pe.archive.Manifest.DurationMs)
	if pe.playing && !pe.exporting {
		dt := now.Sub(pe.lastTick)
		pe.lastTick = now
		pe.playTsMs += int64(float64(dt.Milliseconds()) * pe.edit.Speed)
		endMs := pe.edit.TrimEndMs
		if endMs <= pe.edit.TrimStartMs || endMs > dur {
			endMs = dur
		}
		if pe.playTsMs > endMs || pe.playTsMs < pe.edit.TrimStartMs {
			pe.playTsMs = pe.edit.TrimStartMs
		}
		pe.dirty = true
	} else {
		pe.lastTick = now
	}
	curTs := pe.playTsMs
	dirty := pe.dirty
	pe.dirty = false
	ed := pe.edit
	playing := pe.playing
	status := pe.statusMsg
	exporting := pe.exporting
	exportPct := pe.exportPct
	pe.mu.Unlock()

	rightW := float32(250)
	videoArea := gfx.Rect{X: 12, Y: 12, W: max(200, w-rightW-28), H: max(180, h-112)}
	timeArea := gfx.Rect{X: 12, Y: videoArea.Y + videoArea.H + 10, W: videoArea.W, H: 84}
	sideArea := gfx.Rect{X: w - rightW - 12, Y: 12, W: rightW, H: h - 24}

	// Render current video frame with live non-destructive overlays!
	c.FillRoundedRect(videoArea, 8, pal.Layer)
	c.StrokeRoundedRect(videoArea, 8, pal.Stroke, 1)
	if dirty || pe.frameBmp == nil {
		idx := pe.archive.FrameIndexAtMs(curTs)
		if raw, ts, err := pe.archive.ReadFrame(idx); err == nil {
			rendered := RenderFrame(raw, ts, dur, pe.archive.Events, ed, nil)
			com.Release(&pe.frameBmp)
			if bmp, err := pe.win.Surface().NewBitmapFromNRGBA(rendered.Bounds().Dx(), rendered.Bounds().Dy(), rendered.Pix); err == nil {
				pe.frameBmp = bmp
			}
		}
	}
	if pe.frameBmp != nil {
		bw := float32(max(1, pe.archive.Manifest.Width-ed.Crop.Left-ed.Crop.Right))
		bh := float32(max(1, pe.archive.Manifest.Height-ed.Crop.Top-ed.Crop.Bottom))
		sc := float32(math.Min(float64(videoArea.W-20)/float64(bw), float64(videoArea.H-20)/float64(bh)))
		if sc > 1.0 {
			sc = 1.0
		}
		dw, dh := bw*sc, bh*sc
		c.DrawBitmap(pe.frameBmp, gfx.Rect{X: videoArea.X + (videoArea.W-dw)*0.5, Y: videoArea.Y + (videoArea.H-dh)*0.5, W: dw, H: dh}, 1.0, false)
	}

	// Timeline & transport bar.
	pe.hits = pe.hits[:0]
	addBtn := func(id, lbl string, r gfx.Rect, active, primary bool) {
		pe.hits = append(pe.hits, recHit{id: id, rect: r})
		bg := pal.Control
		fg := pal.Ink
		if primary {
			bg = pal.Accent
			fg = gfx.RGBA(255, 255, 255, 1)
		} else if active {
			bg = pal.SelectedBg
			fg = pal.Accent
		} else if pe.hot == id {
			bg = pal.ControlHover
		}
		c.FillRoundedRect(r, 5, bg)
		c.DrawText(lbl, r, gfx.TextStyle{Family: th.FontSans, Size: 11.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, fg)
	}

	c.FillRoundedRect(timeArea, 8, pal.Layer)
	c.StrokeRoundedRect(timeArea, 8, pal.Stroke, 1)
	track := gfx.Rect{X: timeArea.X + 12, Y: timeArea.Y + 14, W: timeArea.W - 24, H: 18}
	pe.hits = append(pe.hits, recHit{id: "timeline", rect: track})
	c.FillRoundedRect(track, 4, pal.Control)
	startFrac := float32(ed.TrimStartMs) / float32(dur)
	endFrac := float32(ed.TrimEndMs) / float32(dur)
	if endFrac <= startFrac {
		endFrac = 1
	}
	c.FillRoundedRect(gfx.Rect{X: track.X + track.W*startFrac, Y: track.Y, W: max(4, track.W*(endFrac-startFrac)), H: track.H}, 4, pal.SelectedBg)
	curX := track.X + track.W*(float32(curTs)/float32(dur))
	c.FillRect(gfx.Rect{X: curX - 1.5, Y: track.Y - 2, W: 3, H: track.H + 4}, pal.Accent)

	playLbl := "播放"
	if playing {
		playLbl = "暂停"
	}
	ty := timeArea.Y + 42
	addBtn("play", playLbl, gfx.Rect{X: timeArea.X + 12, Y: ty, W: 58, H: 28}, playing, false)
	addBtn("trim_in", "设为起点", gfx.Rect{X: timeArea.X + 76, Y: ty, W: 72, H: 28}, false, false)
	addBtn("trim_out", "设为终点", gfx.Rect{X: timeArea.X + 154, Y: ty, W: 72, H: 28}, false, false)
	addBtn("speed", fmt.Sprintf("%.2gX 倍速", ed.Speed), gfx.Rect{X: timeArea.X + 232, Y: ty, W: 82, H: 28}, ed.Speed != 1.0, false)

	c.DrawText(fmt.Sprintf("%s / %s", formatMMSS(int(curTs/1000)), formatMMSS(int(dur/1000))),
		gfx.Rect{X: timeArea.X + 320, Y: ty, W: timeArea.W - 332, H: 28},
		gfx.TextStyle{Family: th.FontMono, Size: 11.5, Align: gfx.AlignTrailing, VAlign: gfx.VAlignCenter, Tabular: true}, pal.Ink2)

	// Right inspector panel: Overlays, Audio Mixer, Export.
	c.FillRoundedRect(sideArea, 8, pal.Layer)
	c.StrokeRoundedRect(sideArea, 8, pal.Stroke, 1)
	rx, rw := sideArea.X+10, sideArea.W-20
	ry := sideArea.Y + 12
	bw2 := (rw - 6) / 2

	c.DrawText("非破坏性键鼠/进度叠加", gfx.Rect{X: rx, Y: ry, W: rw, H: 18},
		gfx.TextStyle{Family: th.FontSans, Size: 11.5, Weight: 600, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter}, pal.Ink2)
	ry += 22
	addBtn("cursor", "鼠标波纹", gfx.Rect{X: rx, Y: ry, W: bw2, H: 26}, ed.Overlay.ShowCursor, false)
	addBtn("smooth", "平滑轨迹", gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 26}, ed.Overlay.SmoothCursor, false)
	ry += 30
	addBtn("keys", "按键显示", gfx.Rect{X: rx, Y: ry, W: bw2, H: 26}, ed.Overlay.ShowKeys, false)
	addBtn("progress", "进度条/倒计", gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 26}, ed.Overlay.Progress != ProgressNone, false)
	ry += 38

	c.DrawText("双轨独立音频混音", gfx.Rect{X: rx, Y: ry, W: rw, H: 18},
		gfx.TextStyle{Family: th.FontSans, Size: 11.5, Weight: 600, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter}, pal.Ink2)
	ry += 22
	sysLbl := "系统音: 开"
	if ed.SystemMuted {
		sysLbl = "系统音: 静音"
	}
	micLbl := "麦克风: 开"
	if ed.MicMuted {
		micLbl = "麦克风: 静音"
	}
	addBtn("sys_mute", sysLbl, gfx.Rect{X: rx, Y: ry, W: bw2, H: 26}, !ed.SystemMuted, false)
	addBtn("mic_mute", micLbl, gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 26}, !ed.MicMuted, false)
	ry += 38

	qNames := [3]string{"画质: 轻量", "画质: 标准", "画质: 原始"}
	addBtn("quality", qNames[ed.Quality%3], gfx.Rect{X: rx, Y: ry, W: bw2, H: 26}, false, false)
	addBtn("hw_test", "测试硬件加速", gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 26}, ed.UseHardwareAccel, false)
	ry += 38

	if status != "" {
		msg := status
		if exporting {
			msg = fmt.Sprintf("%s %.0f%%", status, exportPct*100)
		}
		c.DrawText(msg, gfx.Rect{X: rx, Y: ry, W: rw, H: 36},
			gfx.TextStyle{Family: th.FontSans, Size: 11, Align: gfx.AlignLeading, VAlign: gfx.VAlignNear, Wrap: true}, pal.Ink2)
	}

	by := sideArea.Y + sideArea.H - 72
	addBtn("exp_gif", "导出 GIF", gfx.Rect{X: rx, Y: by, W: bw2, H: 30}, false, false)
	addBtn("exp_webp", "导出 WebP", gfx.Rect{X: rx + bw2 + 6, Y: by, W: bw2, H: 30}, false, false)
	by += 34
	addBtn("pin_gif", "贴为动图", gfx.Rect{X: rx, Y: by, W: bw2, H: 30}, false, false)
	addBtn("exp_mp4", "导出 MP4", gfx.Rect{X: rx + bw2 + 6, Y: by, W: bw2, H: 30}, false, true)

	return playing || exporting
}
