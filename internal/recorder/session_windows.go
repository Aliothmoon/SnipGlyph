//go:build windows

package recorder

import (
	"fmt"
	"image"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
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
	tip  string
	hk   string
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
	loopDone     chan struct{}

	maskWin      *host.Window
	maskOrigin   image.Point
	hudWin       *host.Window
	hits         []recHit
	hot          string
	hudDragging  bool
	hudDragX     int
	hudDragY     int
	hudWinX      int
	hudWinY      int
	restartArmAt time.Time
	retireOld    []*SessionArchive

	// follow is the follow-mouse camera while recording with it (guarded by mu). followAt is
	// when it was last stepped.
	follow   *FollowMouseTracker
	followAt time.Time
}

// stepFollow advances the follow-mouse camera to now, towards cursor, and moves the recorded
// region with it. The capture loop steps it for each frame and the region mask for each display
// frame, so the region glides at the display's refresh rate rather than the recording's frame
// rate, and each frame is grabbed where the camera is at that moment. It returns the region
// and whether the camera is still moving.
func (s *LiveSession) stepFollow(now time.Time, cursor image.Point) (rect capture.Rect, moving bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stepFollowLocked(now, cursor)
}

func (s *LiveSession) stepFollowLocked(now time.Time, cursor image.Point) (rect capture.Rect, moving bool) {
	if s.follow == nil || s.stopped {
		return s.rect, false
	}
	dt := now.Sub(s.followAt).Seconds()
	if dt <= 0 {
		return s.rect, s.follow.Moving() // stepped already, by the other caller
	}
	s.followAt = now
	if s.paused {
		return s.rect, false // the camera holds still, and resumes from here
	}
	s.rect = s.follow.Step(cursor.X, cursor.Y, dt)
	return s.rect, s.follow.Moving()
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
		loopDone:     make(chan struct{}),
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
		if s.follow != nil {
			s.follow.Stop()
		}
	} else {
		now := time.Now()
		s.pausedAccum += now.Sub(s.pauseAt)
		s.followAt = now
		if s.follow != nil {
			s.follow.Stop()
		}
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
	if s.maskWin != nil && !s.maskWin.Closed() {
		s.maskWin.Invalidate()
	}
}

func (s *LiveSession) openHUD() error {
	th := theme.Current()

	// 0. Fullscreen click-through dimmed mask + live recording frame (WDA-excluded from capture).
	s.maskWin, s.maskOrigin = openRegionMask(s.renderMaskOverlay, nil)
	barW, barH := 356, 42
	var err error
	s.hudWin, err = host.NewWindow(host.WindowConfig{
		Title:       "SnipGlyph Recorder",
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
		OnRender:    s.renderHUD,
		OnEvent:     s.handleHUDEvent,
		OnDestroy:   func() { widget.HidePopupTooltip() },
	})
	if err != nil {
		if s.maskWin != nil {
			s.maskWin.Close()
		}
		return err
	}
	b := boundsNearRegion(s.rect, barW, barH, s.hudWin.DPI())
	s.hudWin.SetBoundsPx(b.Min.X, b.Min.Y, b.Dx(), b.Dy())
	if s.cfg.ToolbarOverlap != ToolbarOverlapAlwaysShow {
		longshot.SetWindowExcludedFromCapture(uintptr(s.hudWin.HWND()), true)
	}
	if s.maskWin != nil {
		s.maskWin.Show(false)
	}
	s.hudWin.FadeShow(true, th.ReducedMotion)
	return nil
}

func (s *LiveSession) recordLoop() {
	defer close(s.loopDone)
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
			if s.maskWin != nil && !s.maskWin.Closed() {
				s.maskWin.Invalidate()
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

	now := time.Now()
	var (
		sysTrack *WASAPITrack
		micTrack *WASAPITrack
		inpTrack *InputRecorder
	)
	s.mu.Lock()
	arch0 := s.archive
	cfg0 := s.cfg
	rect0 := s.rect
	fps := max(5, s.cfg.FPS)
	s.mu.Unlock()

	if cfg0.Mode == ModeNormal && arch0 != nil {
		if cfg0.RecordSystemAudio {
			sysTrack = StartWASAPITrackWithError(arch0.SystemAudioPath(), true, func(err error) {
				slog.Warn("system audio capture failed", "err", err)
				if s.cb.OnToast != nil {
					s.cb.OnToast(i18n.Tr("系统音频录制异常（将继续录制画面）：") + err.Error())
				}
			})
			arch0.mu.Lock()
			arch0.Manifest.HasSysAudio = true
			arch0.mu.Unlock()
		}
		if cfg0.RecordMic {
			micTrack = StartWASAPITrackWithError(arch0.MicAudioPath(), false, func(err error) {
				slog.Warn("microphone audio capture failed", "err", err)
				if s.cb.OnToast != nil {
					s.cb.OnToast(i18n.Tr("麦克风录制异常（请检查设备）：") + err.Error())
				}
			})
			arch0.mu.Lock()
			arch0.Manifest.HasMicAudio = true
			arch0.mu.Unlock()
		}
		if cfg0.RecordInputEvents {
			inpTrack = StartInputRecorderAt(rect0, now)
		}
	}

	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		if sysTrack != nil {
			_ = sysTrack.Stop()
		}
		if micTrack != nil {
			_ = micTrack.Stop()
		}
		if inpTrack != nil {
			_ = inpTrack.Stop()
		}
		return
	}
	s.startedAt = now
	s.sysAudio = sysTrack
	s.micAudio = micTrack
	s.inputRec = inpTrack
	s.mu.Unlock()

	host.Post(func() {
		if s.maskWin != nil && !s.maskWin.Closed() {
			s.maskWin.Invalidate()
		}
	})

	s.mu.Lock()
	initRect := s.rect
	if s.cfg.FollowMouse {
		s.follow, s.followAt = NewFollowMouseTracker(initRect, capture.VirtualScreen()), time.Now()
	}
	s.mu.Unlock()
	grabber, _ := capture.NewRegionGrabber(initRect)
	if grabber != nil {
		defer grabber.Close()
	}
	var camStream *WebcamStream
	if s.cfg.Webcam.Enabled {
		if cs, err := OpenWebcamStream(s.cfg.Webcam.DeviceIndex, nil); err == nil {
			camStream = cs
			defer camStream.Close()
		} else {
			slog.Warn("webcam stream unavailable during recording", "err", err)
		}
	}
	captureLayered := s.cfg.ToolbarOverlap == ToolbarOverlapAlwaysShow

	// Decouple screen BitBlt capture from zlib compression / disk I/O via a 4-buffer reusable ring.
	type capturedFrame struct {
		arch       *SessionArchive
		tsMs       int64
		originX    int
		originY    int
		img        *image.NRGBA
		flushIndex bool
		checkpoint bool
		retired    []*SessionArchive
	}
	const poolSize = 4
	rw, rh := initRect.Right-initRect.Left, initRect.Bottom-initRect.Top
	freeCh := make(chan *image.NRGBA, poolSize)
	for range poolSize {
		freeCh <- image.NewNRGBA(image.Rect(0, 0, rw, rh))
	}
	workCh := make(chan capturedFrame, poolSize)
	writerDone := make(chan struct{})

	go func() {
		defer close(writerDone)
		var hudAt time.Time
		for item := range workCh {
			if item.arch != nil && item.img != nil {
				_ = item.arch.AppendFrameAt(item.tsMs, item.img, item.originX, item.originY)
				if item.flushIndex {
					_ = item.arch.FlushIndex()
				}
				if item.checkpoint {
					_ = item.arch.SaveCheckpoint()
				}
			}
			if item.img != nil {
				freeCh <- item.img
			}
			for _, old := range item.retired {
				_ = old.Cleanup()
			}
			if time.Since(hudAt) < 100*time.Millisecond {
				continue
			}
			hudAt = time.Now()
			host.Post(func() {
				if s.hudWin != nil && !s.hudWin.Closed() {
					s.hudWin.Invalidate()
				}
			})
		}
	}()
	defer func() {
		close(workCh)
		<-writerDone
	}()

	interval := time.Second / time.Duration(fps)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	manifestTick := 0
	prevRect := initRect
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.mu.Lock()
			paused := s.paused
			tsMs := (time.Since(s.startedAt) - s.pausedAccum).Milliseconds()
			arch := s.archive
			retired := s.retireOld
			s.retireOld = nil
			s.mu.Unlock()

			if paused {
				for _, old := range retired {
					workCh <- capturedFrame{retired: []*SessionArchive{old}}
				}
				continue
			}

			var buf *image.NRGBA
			select {
			case buf = <-freeCh:
			default:
				// Writer queue momentarily full: put back any retired list and skip tick without blocking capture clock.
				if len(retired) > 0 {
					s.mu.Lock()
					s.retireOld = append(retired, s.retireOld...)
					s.mu.Unlock()
				}
				continue
			}

			var (
				img *image.NRGBA
				err error
			)
			curRect := prevRect
			if s.cfg.FollowMouse {
				curRect, _ = s.stepFollow(time.Now(), host.CursorPos())
				if curRect != prevRect {
					prevRect = curRect
					if grabber != nil {
						grabber.SetOrigin(curRect.Left, curRect.Top)
					}
					if s.inputRec != nil {
						s.inputRec.SetOrigin(curRect.Left, curRect.Top)
					}
					host.Post(func() {
						if s.maskWin != nil && !s.maskWin.Closed() {
							s.maskWin.Invalidate()
						}
					})
				}
			}
			if grabber != nil {
				img, err = grabber.GrabInto(buf, s.cfg.Mode == ModeQuickMP4, captureLayered)
			} else {
				var fresh *image.NRGBA
				fresh, err = capture.DirectGrab(curRect, s.cfg.Mode == ModeQuickMP4)
				if err == nil && fresh != nil {
					copy(buf.Pix, fresh.Pix)
					img = buf
				}
			}
			if err != nil || img == nil {
				freeCh <- buf
				if len(retired) > 0 {
					s.mu.Lock()
					s.retireOld = append(retired, s.retireOld...)
					s.mu.Unlock()
				}
				continue
			}
			if camStream != nil && s.cfg.Webcam.Enabled {
				camFrame, release := camStream.AcquireFrame()
				if camFrame != nil {
					drawWebcamOverlay(img, camFrame, s.cfg.Webcam)
				}
				release()
			}

			manifestTick++
			workCh <- capturedFrame{
				arch:       arch,
				tsMs:       tsMs,
				originX:    curRect.Left,
				originY:    curRect.Top,
				img:        img,
				flushIndex: manifestTick%fps == 0,
				checkpoint: manifestTick%(fps*30) == 0,
				retired:    retired,
			}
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
	s.mu.Unlock()

	// Wait for recordLoop() to exit so AppendFrame/StartWASAPITrack never race with Close().
	<-s.loopDone

	s.mu.Lock()
	sysA := s.sysAudio
	micA := s.micAudio
	inpR := s.inputRec
	arch := s.archive
	mode := s.cfg.Mode
	retired := s.retireOld
	s.retireOld = nil
	s.mu.Unlock()
	for _, old := range retired {
		_ = old.Cleanup()
	}

	if sysA != nil {
		if err := sysA.Stop(); err != nil {
			slog.Warn("system audio track finished with error", "err", err)
		}
	}
	if micA != nil {
		if err := micA.Stop(); err != nil {
			slog.Warn("microphone audio track finished with error", "err", err)
		}
	}
	if inpR != nil && arch != nil {
		evs := inpR.Stop()
		arch.mu.Lock()
		arch.Events = evs
		arch.mu.Unlock()
	}
	if arch != nil {
		if !cancel {
			arch.SetRecordingEnded(true)
			_ = arch.SaveManifest()
		}
		_ = arch.Close()
	}

	host.Do(func() {
		widget.HidePopupTooltip()
		if s.hudWin != nil && !s.hudWin.Closed() {
			s.hudWin.Close()
		}
		if s.maskWin != nil && !s.maskWin.Closed() {
			s.maskWin.Close()
		}
	})

	if arch == nil {
		return
	}
	_, frameCount := arch.Stats()
	if cancel || frameCount == 0 {
		_ = arch.Cleanup()
		return
	}

	if mode == ModeQuickMP4 {
		outPath := s.cfg.QuickOutputPath
		if outPath == "" {
			defFile := fmt.Sprintf("recording_%s.mp4", time.Now().Format("20060102_150405"))
			host.Do(func() {
				if p, ok, _ := save.ShowMediaSaveDialog(0, "", defFile, i18n.Tr("保存快速录屏 (MP4)"), "mp4", i18n.Tr("MP4 视频 (*.mp4)"), "*.mp4", i18n.Tr("所有文件 (*.*)"), "*.*"); ok {
					outPath = p
				}
			})
		}
		go func() {
			_ = runQuickMP4Export(arch, s.cfg, s.cb, outPath, nil, nil)
		}()
		return
	}

	// Normal mode -> launch centered Fluent 2 GPU Playback & Edit window on UI thread!
	host.Post(func() {
		_, _ = OpenPlaybackEditor(arch, s.cfg, s.cb)
	})
}

func runQuickMP4Export(
	arch *SessionArchive,
	cfg Config,
	cb Callbacks,
	outPath string,
	exportFn func(*SessionArchive, EditParams, string) error,
	openFallback func(*SessionArchive, Config, Callbacks),
) error {
	if openFallback == nil {
		openFallback = func(a *SessionArchive, c Config, callbacks Callbacks) {
			host.Post(func() {
				_, _ = OpenPlaybackEditor(a, c, callbacks)
			})
		}
	}
	if outPath == "" {
		// User cancelled the save dialog: preserve source frames and fall back to PlaybackEditor
		// so they can choose another path/format or close to discard.
		openFallback(arch, cfg, cb)
		return nil
	}
	durMs, _ := arch.Stats()
	ed := DefaultEditParams(durMs)
	ed.Quality = cfg.Quality
	ed.UseHardwareAccel = cfg.UseHardwareAccel
	ed.SystemGain = EffectiveGain(cfg.SystemGain)
	ed.MicGain = EffectiveGain(cfg.MicGain)
	ed.Overlay.ShowCursor = false
	ed.Overlay.ShowKeys = false

	if exportFn == nil {
		exportFn = func(a *SessionArchive, params EditParams, dst string) error {
			return Export(a, params, dst, FormatMP4, nil)
		}
	}
	err := exportFn(arch, ed, outPath)
	if err != nil {
		if cb.OnToast != nil {
			cb.OnToast(i18n.Tr("快速录屏保存失败，已保留源帧可重新导出: ") + err.Error())
		}
		openFallback(arch, cfg, cb)
		return err
	}
	_ = arch.MarkCompleted()
	_ = arch.Cleanup()
	if cb.OnToast != nil {
		cb.OnToast(i18n.Tr("已保存快速录屏: ") + filepath.Base(outPath))
	}
	return nil
}

func (s *LiveSession) restartRecording() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	if s.countdownRem > 0 {
		s.countdownRem = max(0, s.cfg.DelaySec)
		s.mu.Unlock()
		if s.hudWin != nil {
			s.hudWin.Invalidate()
		}
		if s.maskWin != nil {
			s.maskWin.Invalidate()
		}
		return
	}
	rw, rh := s.rect.Right-s.rect.Left, s.rect.Bottom-s.rect.Top
	cfg := s.cfg
	rect := s.rect
	oldSys := s.sysAudio
	oldMic := s.micAudio
	oldInp := s.inputRec
	s.sysAudio = nil
	s.micAudio = nil
	s.inputRec = nil
	s.mu.Unlock()

	// Stop old audio & input recorders first so PCM file handles in old.Dir close before Cleanup()
	// and the package-level input hook is cleanly released before installing the new one.
	if oldSys != nil {
		_ = oldSys.Stop()
	}
	if oldMic != nil {
		_ = oldMic.Stop()
	}
	if oldInp != nil {
		_ = oldInp.Stop()
	}

	next, err := CreateArchive(cfg.RecoveryRootDir, rw, rh, cfg.FPS)
	if err != nil {
		return
	}
	now := time.Now()
	var (
		newSys *WASAPITrack
		newMic *WASAPITrack
		newInp *InputRecorder
	)
	if cfg.Mode == ModeNormal {
		if cfg.RecordSystemAudio {
			newSys = StartWASAPITrackWithError(next.SystemAudioPath(), true, func(err error) {
				slog.Warn("system audio capture failed", "err", err)
				if s.cb.OnToast != nil {
					s.cb.OnToast(i18n.Tr("系统音频录制异常（将继续录制画面）：") + err.Error())
				}
			})
			next.mu.Lock()
			next.Manifest.HasSysAudio = true
			next.mu.Unlock()
		}
		if cfg.RecordMic {
			newMic = StartWASAPITrackWithError(next.MicAudioPath(), false, func(err error) {
				slog.Warn("microphone audio capture failed", "err", err)
				if s.cb.OnToast != nil {
					s.cb.OnToast(i18n.Tr("麦克风录制异常（请检查设备）：") + err.Error())
				}
			})
			next.mu.Lock()
			next.Manifest.HasMicAudio = true
			next.mu.Unlock()
		}
		if cfg.RecordInputEvents {
			newInp = StartInputRecorderAt(rect, now)
		}
	}

	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		if newSys != nil {
			_ = newSys.Stop()
		}
		if newMic != nil {
			_ = newMic.Stop()
		}
		if newInp != nil {
			_ = newInp.Stop()
		}
		_ = next.Cleanup()
		return
	}
	old := s.archive
	s.archive = next
	s.sysAudio = newSys
	s.micAudio = newMic
	s.inputRec = newInp
	s.startedAt = now
	s.pausedAccum = 0
	s.paused = false
	s.followAt = now
	if s.follow != nil {
		s.follow.Stop()
	}
	if old != nil {
		// Hand old archive to the writer goroutine (or stopAndFinish) so Cleanup never races with an in-flight AppendFrame.
		s.retireOld = append(s.retireOld, old)
	}
	s.mu.Unlock()

	if s.hudWin != nil {
		s.hudWin.Invalidate()
	}
	if s.maskWin != nil {
		s.maskWin.Invalidate()
	}
}

func (s *LiveSession) handleHUDEvent(ev host.Event) {
	switch ev.Kind {
	case host.EventMouseMove:
		if s.hudDragging && s.hudWin != nil {
			cur := host.CursorPos()
			s.hudWin.SetPosition(s.hudWinX+(cur.X-s.hudDragX), s.hudWinY+(cur.Y-s.hudDragY))
			s.hudWin.SetCursor(host.CursorSizeAll)
			return
		}
		old := s.hot
		s.hot = ""
		var hit recHit
		for _, h := range s.hits {
			if h.rect.Contains(ev.X, ev.Y) {
				s.hot = h.id
				hit = h
				break
			}
		}
		if s.hudWin != nil {
			if s.hot == "grip" {
				s.hudWin.SetCursor(host.CursorSizeAll)
			} else if s.hot != "" {
				s.hudWin.SetCursor(host.CursorHand)
			} else {
				s.hudWin.SetCursor(host.CursorArrow)
			}
		}
		if s.hot != old && s.hudWin != nil {
			s.hudWin.Invalidate()
			if hit.tip != "" {
				wb := s.hudWin.BoundsPx()
				sc := float32(s.hudWin.DPI()) / 96.0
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
		if s.hudWin != nil {
			s.hudWin.Invalidate()
		}
	case host.EventMouseDown:
		widget.HidePopupTooltip()
		if ev.Button != host.ButtonLeft {
			return
		}
		for _, h := range s.hits {
			if h.rect.Contains(ev.X, ev.Y) {
				switch h.id {
				case "grip":
					if s.hudWin != nil {
						cur := host.CursorPos()
						wb := s.hudWin.BoundsPx()
						s.hudDragging = true
						s.hudDragX, s.hudDragY = cur.X, cur.Y
						s.hudWinX, s.hudWinY = wb.Min.X, wb.Min.Y
						s.hudWin.SetCapture()
					}
				case "pause":
					s.TogglePause()
				case "restart":
					if time.Now().Before(s.restartArmAt) {
						s.restartArmAt = time.Time{}
						s.restartRecording()
					} else {
						s.restartArmAt = time.Now().Add(2500 * time.Millisecond)
						if s.hudWin != nil {
							s.hudWin.Invalidate()
						}
					}
				case "stop":
					go s.stopAndFinish(false)
				case "cancel":
					go s.stopAndFinish(true)
				}
				return
			}
		}
	case host.EventMouseUp:
		if s.hudDragging {
			s.hudDragging = false
			if s.hudWin != nil {
				s.hudWin.ReleaseCapture()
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

func (s *LiveSession) renderHUD(c *gfx.Canvas, now time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	w, h := c.Width(), c.Height()
	armed := now.Before(s.restartArmAt)
	targetW := 356
	if armed {
		targetW = 386
	}
	if s.hudWin != nil && s.hudWin.WidthDIP() != float32(targetW) {
		wb := s.hudWin.BoundsPx()
		sc := float32(s.hudWin.DPI()) / 96.0
		s.hudWin.SetBoundsPx(wb.Min.X, wb.Min.Y, int(float32(targetW)*sc+0.5), wb.Dy())
	}
	c.DrawFluentSurface(gfx.Rect{W: w, H: h}, 8, pal.Flyout, pal.StrokeStrong, pal.Bevel, th.Dark)

	s.mu.Lock()
	rem := s.countdownRem
	paused := s.paused
	arch := s.archive
	s.mu.Unlock()
	var durMs int64
	var nFrames int
	if arch != nil {
		durMs, nFrames = arch.Stats()
	}

	s.hits = s.hits[:0]
	gripR := gfx.Rect{X: 6, Y: 6, W: 16, H: h - 12}
	s.hits = append(s.hits, recHit{id: "grip", tip: i18n.Tr("拖拽移动录屏控制栏"), rect: gripR})
	icons.Draw(c, icons.GripDots, gfx.Rect{X: 7, Y: (h - 14) * 0.5, W: 14, H: 14}, pal.Ink3)

	dotCol := gfx.RGBA(239, 68, 68, 1)
	if paused {
		dotCol = gfx.RGBA(245, 158, 11, 1)
	}
	c.FillCircle(30, h*0.5, 4.8, dotCol)

	status := fmt.Sprintf("%s · %df", formatMMSS(int(durMs/1000)), nFrames)
	if paused {
		status = i18n.Tr("已暂停 ") + formatMMSS(int(durMs/1000))
	}
	if rem > 0 {
		status = i18n.Trf("倒计时 %ds", rem)
	}
	c.DrawText(status, gfx.Rect{X: 41, Y: 0, W: 108, H: h},
		gfx.TextStyle{Family: th.FontSans, Size: 11.5, Weight: 500, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Tabular: true}, pal.Ink)

	c.Line(152, 11, 152, h-11, pal.Stroke, 1, false)

	addIconBtn := func(id, tip, hk string, ic icons.ID, text string, x, bw float32, primary, danger, isArmed bool) {
		r := gfx.Rect{X: x, Y: 6, W: bw, H: h - 12}
		s.hits = append(s.hits, recHit{id: id, tip: tip, hk: hk, rect: r})
		fg := pal.Ink
		if primary {
			bg := gfx.RGBA(220, 38, 38, 1)
			if s.hot == id {
				bg = gfx.RGBA(239, 68, 68, 1)
			}
			c.FillRoundedRect(r, 5, bg)
			fg = gfx.Hex(0xFFFFFF, 1)
		} else if isArmed {
			c.FillRoundedRect(r, 5, gfx.RGBA(245, 158, 11, 0.25))
			fg = gfx.RGBA(245, 158, 11, 1)
		} else if danger && s.hot == id {
			c.FillRoundedRect(r, 5, pal.Danger.MulAlpha(0.18))
			fg = pal.Danger
		} else if s.hot == id {
			c.FillRoundedRect(r, 5, pal.HoverStrong)
		}
		if text != "" {
			icons.Draw(c, ic, gfx.Rect{X: r.X + 8, Y: r.Y + (r.H-14)*0.5, W: 14, H: 14}, fg)
			c.DrawText(text, gfx.Rect{X: r.X + 24, Y: r.Y, W: r.W - 28, H: r.H},
				gfx.TextStyle{Family: th.FontSans, Size: 11.5, Weight: 500, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}, fg)
		} else {
			icons.Draw(c, ic, gfx.Rect{X: r.X + (r.W-16)*0.5, Y: r.Y + (r.H-16)*0.5, W: 16, H: 16}, fg)
		}
	}

	pauseIc, pauseTip := icons.Pause, i18n.Tr("暂停录制")
	if paused {
		pauseIc, pauseTip = icons.Play, i18n.Tr("继续录制")
	}
	restTip := i18n.Tr("重新录制 (点击两次确认)")
	restTxt := ""
	restW := float32(32)
	if armed {
		restTip = i18n.Tr("再次点击确认清空重录")
		restTxt = i18n.Tr("确认?")
		restW = 62
	}
	x := float32(159)
	addIconBtn("pause", pauseTip, "Space", pauseIc, "", x, 32, false, false, false)
	x += 36
	addIconBtn("restart", restTip, "", icons.Refresh, restTxt, x, restW, false, false, armed)
	x += restW + 4
	addIconBtn("stop", i18n.Tr("完成录制并进入剪辑"), "", icons.Stop, i18n.Tr("完成"), x, 66, true, false, false)
	x += 70
	addIconBtn("cancel", i18n.Tr("取消录制"), "Esc", icons.Close, "", x, 30, false, true, false)
	return armed
}

// ---------- Fluent 2 GPU Playback & Non-Destructive Edit Window ----------

// PlaybackEditor hosts interactive playback, timeline trimming, 4-edge crop, 0.2..2.0X speed,
// dual-track audio mixing, live mouse/keystroke/progress overlay styling, and MP4/GIF/WebP export.
// All zlib frame decompression and overlay compositing execute asynchronously on a background worker
// so the Win32 UI thread stays 100% responsive with zero VSync spin or disk-I/O stalls.
type PlaybackEditor struct {
	mu      sync.Mutex
	archive *SessionArchive
	edit    EditParams
	editSeq uint64
	cb      Callbacks

	playing            bool
	playPosMs          float64
	playTsMs           int64
	exporting          bool
	exportPct          float64
	statusMsg          string
	statusErr          bool
	exportedPath       string // the file the status reports as exported; "" hides "Open folder"
	closed             bool
	cleanupAfterExport bool

	pendingImg *image.NRGBA
	stopPlayCh chan struct{}
	wakePlayCh chan struct{}

	win           *host.Window
	tb            *widget.TitleBar
	frameBmp      *com.ID2D1Bitmap1
	trackDragging bool
	trackRect     gfx.Rect
	hits          []recHit
	hot           string
}

var activePlaybacks atomic.Int32

// ActivePlaybackCount returns the number of currently open recording playback editor windows.
func ActivePlaybackCount() int {
	return int(activePlaybacks.Load())
}

// OpenPlaybackEditor opens the centered, non-blocking recording playback and editing window.
func OpenPlaybackEditor(arch *SessionArchive, cfg Config, cb Callbacks) (*PlaybackEditor, error) {
	th := theme.Current()
	ed := DefaultEditParams(arch.Manifest.DurationMs)
	ed.Quality = cfg.Quality
	ed.UseHardwareAccel = cfg.UseHardwareAccel
	ed.SystemGain = EffectiveGain(cfg.SystemGain)
	ed.MicGain = EffectiveGain(cfg.MicGain)

	tb := widget.NewTitleBar(i18n.Tr("录屏回放与剪辑 · SnipGlyph"), icons.RecordVideo)
	tb.ShowMin = true
	tb.ShowMax = true

	pe := &PlaybackEditor{
		archive:    arch,
		edit:       ed,
		editSeq:    1,
		cb:         cb,
		tb:         tb,
		playing:    len(arch.Manifest.Frames) > 1 && arch.Manifest.DurationMs > 0,
		stopPlayCh: make(chan struct{}),
		wakePlayCh: make(chan struct{}, 1),
	}

	_ = arch.PinReader()
	// Pre-decode frame 0 synchronously ONLY if tiny, or prime via worker immediately;
	// frame 0 decode takes <8ms once (reusing cached readFile) so the opening frame isn't blank.
	if len(arch.Manifest.Frames) > 0 {
		if raw, ts, err := arch.ReadFrame(0); err == nil && raw != nil {
			pe.pendingImg = RenderFrame(raw, ts, max(int64(1), arch.Manifest.DurationMs), arch.Events, ed, nil)
		}
	}

	var err error
	pe.win, err = host.NewWindow(host.WindowConfig{
		Title:        i18n.Tr("录屏回放与剪辑 · SnipGlyph"),
		WidthDIP:     980,
		HeightDIP:    660,
		MinWidthDIP:  800,
		MinHeightDIP: 540,
		Resizable:    true,
		Maximizable:  true,
		Frameless:    true,
		Backdrop:     th.HostBackdrop,
		Dark:         th.Dark,
		Round:        host.RoundDefault,
		OnHitTest:    func(x, y float32) host.HitResult { return tb.HitTest(x, y) },
		OnRender:     pe.render,
		OnEvent:      pe.handleEvent,
		OnDestroy: func() {
			activePlaybacks.Add(-1)
			com.Release(&pe.frameBmp)
			pe.mu.Lock()
			if !pe.closed {
				pe.closed = true
				close(pe.stopPlayCh)
			}
			doCleanup := !pe.exporting
			if pe.exporting {
				pe.cleanupAfterExport = true
			}
			pe.mu.Unlock()
			if pe.archive != nil {
				pe.archive.UnpinReader()
			}
			if doCleanup && pe.archive != nil {
				_ = pe.archive.MarkCompleted()
				_ = pe.archive.Cleanup()
			}
		},
	})
	if err != nil {
		arch.UnpinReader()
		close(pe.stopPlayCh)
		return nil, err
	}
	tb.OnClose = func() { pe.win.FadeClose(th.ReducedMotion, nil) }
	tb.OnMinimize = func() { pe.win.Minimize() }
	tb.OnMaximize = func() { pe.win.ToggleMaximize() }

	go pe.playbackWorker()
	activePlaybacks.Add(1)
	pe.win.FadeShow(true, th.ReducedMotion)
	return pe, nil
}

func (pe *PlaybackEditor) signalWorker() {
	select {
	case pe.wakePlayCh <- struct{}{}:
	default:
	}
}

func (pe *PlaybackEditor) playbackWorker() {
	lastIdx := -1
	var lastSeq uint64
	if pe.pendingImg != nil {
		lastIdx = 0
		lastSeq = 1
	}

	var decodeBufs [2]*image.NRGBA
	bufSlot := 0

	fps := max(10, min(60, pe.archive.Manifest.FPS))
	tickInterval := time.Second / time.Duration(fps)
	if tickInterval < 16*time.Millisecond {
		tickInterval = 16 * time.Millisecond
	}
	lastWall := time.Now()
	timer := time.NewTimer(tickInterval)
	defer timer.Stop()

	for {
		select {
		case <-pe.stopPlayCh:
			return
		case <-pe.wakePlayCh:
			lastWall = time.Now()
		case <-timer.C:
		}

		now := time.Now()
		dtSec := now.Sub(lastWall).Seconds()
		lastWall = now
		if dtSec < 0 || dtSec > 0.25 {
			dtSec = float64(tickInterval) / float64(time.Second)
		}

		pe.mu.Lock()
		if pe.closed {
			pe.mu.Unlock()
			return
		}
		dur := max(int64(1), pe.archive.Manifest.DurationMs)
		nFrames := len(pe.archive.Manifest.Frames)
		if nFrames <= 1 {
			pe.playing = false
		}
		playing := pe.playing && !pe.exporting
		ed := pe.edit
		seq := pe.editSeq
		tsChanged := false
		if playing {
			pe.playPosMs += dtSec * 1000.0 * ed.Speed
			endMs := float64(ed.TrimEndMs)
			startMs := float64(ed.TrimStartMs)
			if endMs <= startMs {
				endMs = float64(dur)
			}
			if pe.playPosMs > endMs || pe.playPosMs < startMs {
				pe.playPosMs = startMs
			}
			newTs := int64(math.Round(pe.playPosMs))
			if newTs != pe.playTsMs {
				pe.playTsMs = newTs
				tsChanged = true
			}
		}
		curTs := pe.playTsMs
		pe.mu.Unlock()

		idx := pe.archive.FrameIndexAtMs(curTs)
		needDecode := idx >= 0 && (idx != lastIdx || seq != lastSeq)
		if needDecode {
			raw, ts, err := pe.archive.ReadFrameInto(idx, decodeBufs[bufSlot])
			if err == nil && raw != nil {
				decodeBufs[bufSlot] = raw
				rendered := RenderFrameInPlace(raw, ts, dur, pe.archive.Events, ed, nil)
				bufSlot ^= 1
				lastIdx = idx
				lastSeq = seq
				pe.mu.Lock()
				pe.pendingImg = rendered
				pe.mu.Unlock()
				host.Post(func() {
					if pe.win != nil && !pe.win.Closed() {
						pe.win.Invalidate()
					}
				})
			}
		} else if tsChanged {
			// Update smooth playhead indicator along timeline without re-decoding unchanged frame.
			host.Post(func() {
				if pe.win != nil && !pe.win.Closed() {
					pe.win.Invalidate()
				}
			})
		}

		if playing {
			timer.Reset(tickInterval)
		} else {
			// Park completely idle until user clicks/scrubs/resumes!
			select {
			case <-pe.stopPlayCh:
				return
			case <-pe.wakePlayCh:
				lastWall = time.Now()
				timer.Reset(1 * time.Millisecond)
			}
		}
	}
}

func (pe *PlaybackEditor) handleEvent(ev host.Event) {
	curTh := theme.Current()
	if pe.tb != nil {
		if c, d := pe.tb.HandleEvent(pe.win, ev, curTh); c || d {
			if d {
				pe.win.Invalidate()
			}
			if c {
				return
			}
		}
	}
	switch ev.Kind {
	case host.EventMouseMove:
		if pe.trackDragging && !pe.trackRect.Empty() {
			pe.mu.Lock()
			dur := max(int64(1), pe.archive.Manifest.DurationMs)
			frac := float64(ev.X-pe.trackRect.X) / float64(max(1, pe.trackRect.W))
			clamped := math.Max(0, math.Min(1, frac)) * float64(dur)
			pe.playPosMs = clamped
			pe.playTsMs = int64(math.Round(clamped))
			pe.mu.Unlock()
			pe.signalWorker()
			pe.win.Invalidate()
			return
		}
		old := pe.hot
		pe.hot = ""
		for _, h := range pe.hits {
			if h.rect.Contains(ev.X, ev.Y) {
				pe.hot = h.id
				break
			}
		}
		if pe.hot != "" {
			pe.win.SetCursor(host.CursorHand)
		} else {
			pe.win.SetCursor(host.CursorArrow)
		}
		if pe.hot != old {
			pe.win.Invalidate()
		}
	case host.EventMouseLeave:
		if pe.hot != "" {
			pe.hot = ""
			pe.win.Invalidate()
		}
	case host.EventMouseDown:
		if ev.Button != host.ButtonLeft {
			return
		}
		for _, h := range pe.hits {
			if h.rect.Contains(ev.X, ev.Y) {
				if h.id == "timeline" {
					pe.trackDragging = true
					pe.win.SetCapture()
				}
				pe.invokeAction(h.id, ev.X, h.rect)
				return
			}
		}
	case host.EventMouseUp:
		if pe.trackDragging {
			pe.trackDragging = false
			pe.win.ReleaseCapture()
		}
	case host.EventKeyDown:
		switch ev.VK {
		case 0x20:
			pe.mu.Lock()
			if len(pe.archive.Manifest.Frames) > 1 {
				pe.playing = !pe.playing
			}
			pe.mu.Unlock()
			pe.signalWorker()
			pe.win.Invalidate()
		case 0x25: // Left arrow -> step back 1 frame (~40ms)
			pe.mu.Lock()
			pe.playing = false
			pe.playTsMs = max(0, pe.playTsMs-40)
			pe.playPosMs = float64(pe.playTsMs)
			pe.mu.Unlock()
			pe.signalWorker()
			pe.win.Invalidate()
		case 0x27: // Right arrow -> step forward 1 frame (~40ms)
			pe.mu.Lock()
			pe.playing = false
			pe.playTsMs = min(pe.archive.Manifest.DurationMs, pe.playTsMs+40)
			pe.playPosMs = float64(pe.playTsMs)
			pe.mu.Unlock()
			pe.signalWorker()
			pe.win.Invalidate()
		case 0x1B:
			pe.win.FadeClose(curTh.ReducedMotion, nil)
		}
	}
}

func (pe *PlaybackEditor) invokeAction(id string, clickX float32, r gfx.Rect) {
	pe.mu.Lock()
	dur := max(int64(1), pe.archive.Manifest.DurationMs)
	switch id {
	case "timeline":
		frac := float64(clickX-r.X) / float64(max(1, r.W))
		clamped := math.Max(0, math.Min(1, frac)) * float64(dur)
		pe.playPosMs = clamped
		pe.playTsMs = int64(math.Round(clamped))
	case "play":
		if len(pe.archive.Manifest.Frames) > 1 {
			pe.playing = !pe.playing
		}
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
		pe.editSeq++
	case "smooth":
		pe.edit.Overlay.SmoothCursor = !pe.edit.Overlay.SmoothCursor
		pe.editSeq++
	case "keys":
		pe.edit.Overlay.ShowKeys = !pe.edit.Overlay.ShowKeys
		pe.editSeq++
	case "progress":
		pe.edit.Overlay.Progress = (pe.edit.Overlay.Progress + 1) % 4
		pe.editSeq++
	case "sys_mute":
		pe.edit.SystemMuted = !pe.edit.SystemMuted
	case "mic_mute":
		pe.edit.MicMuted = !pe.edit.MicMuted
	case "sep_tracks":
		pe.edit.SeparateAudioTracks = !pe.edit.SeparateAudioTracks
	case "quality":
		pe.edit.Quality = (pe.edit.Quality + 1) % 3
	case "reveal":
		if p := pe.exportedPath; p != "" {
			go save.RevealInExplorer(p)
		}
	case "hw_test":
		pe.statusMsg = i18n.Tr("正在测试 GPU 硬件加速...")
		pe.statusErr = false
		pe.exportedPath = ""
		go func() {
			err := TestHardwareAccel()
			pe.mu.Lock()
			if err == nil {
				pe.edit.UseHardwareAccel = true
				pe.statusMsg = i18n.Tr("硬件加速测试通过，已启用")
				pe.statusErr = false
			} else {
				pe.edit.UseHardwareAccel = false
				pe.statusMsg = i18n.Tr("硬件加速不可用，保持软件编码")
				pe.statusErr = false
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
	pe.signalWorker()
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
		ext := string(fmtKind)
		defName := fmt.Sprintf("recording_%s.%s", time.Now().Format("20060102_150405"), ext)
		var filterLabel, filterPat, title string
		switch fmtKind {
		case FormatMP4:
			title = i18n.Tr("导出 MP4 视频")
			filterLabel, filterPat = i18n.Tr("MP4 视频 (*.mp4)"), "*.mp4"
		case FormatGIF:
			title = i18n.Tr("导出 GIF 动图")
			filterLabel, filterPat = i18n.Tr("GIF 动图 (*.gif)"), "*.gif"
		case FormatWebP:
			title = i18n.Tr("导出动态 WebP")
			filterLabel, filterPat = i18n.Tr("WebP 动图 (*.webp)"), "*.webp"
		default:
			title = i18n.Tr("导出录屏")
			filterLabel, filterPat = i18n.Tr("所有文件 (*.*)"), "*.*"
		}
		var owner uintptr
		if pe.win != nil {
			owner = uintptr(pe.win.HWND())
		}
		p, ok, _ := save.ShowMediaSaveDialog(owner, "", defName, title, ext,
			filterLabel, filterPat, i18n.Tr("所有文件 (*.*)"), "*.*",
		)
		if !ok || p == "" {
			return
		}
		outPath = p
	}

	pe.mu.Lock()
	pe.exporting = true
	pe.exportPct = 0
	pe.statusMsg = i18n.Tr("正在导出 ") + string(fmtKind) + "..."
	pe.statusErr = false
	pe.exportedPath = ""
	pe.mu.Unlock()
	pe.signalWorker()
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
		doCleanup := pe.cleanupAfterExport
		if err != nil {
			pe.statusMsg = i18n.Tr("导出失败: ") + err.Error()
			pe.statusErr = true
		} else {
			pe.statusMsg = i18n.Tr("已导出: ") + filepath.Base(outPath)
			pe.statusErr = false
			if !pinDynamic { // a pinned GIF is a temp file
				pe.exportedPath = outPath
			}
		}
		pe.mu.Unlock()

		if doCleanup && err == nil && pe.archive != nil {
			_ = pe.archive.MarkCompleted()
			_ = pe.archive.Cleanup()
			return
		}

		pe.signalWorker()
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
	if pe.win == nil || !pe.win.Transparent() {
		c.FillRect(c.Bounds(), pal.WindowBg)
	}

	pe.mu.Lock()
	dur := max(int64(1), pe.archive.Manifest.DurationMs)
	curTs := pe.playTsMs
	pending := pe.pendingImg
	pe.pendingImg = nil
	ed := pe.edit
	playing := pe.playing
	status := pe.statusMsg
	statusErr := pe.statusErr
	exportedPath := pe.exportedPath
	exporting := pe.exporting
	exportPct := pe.exportPct
	pe.mu.Unlock()

	keep := false
	if pe.tb != nil {
		pe.tb.Layout(w, pe.win != nil && pe.win.Maximized())
		if pe.tb.Draw(c, th, now) {
			keep = true
		}
	}
	topY := float32(44)
	rightW := float32(256)
	videoArea := gfx.Rect{X: 12, Y: topY, W: max(200, w-rightW-28), H: max(180, h-topY-102)}
	timeArea := gfx.Rect{X: 12, Y: videoArea.Y + videoArea.H + 8, W: videoArea.W, H: 82}
	sideArea := gfx.Rect{X: w - rightW - 12, Y: topY, W: rightW, H: h - topY - 12}

	// Upload newly decoded frame bitmap (<0.3ms GPU upload; zero disk/zlib I/O on UI thread).
	c.FillRoundedRect(videoArea, theme.RadiusCard, pal.Layer)
	c.StrokeRoundedRect(videoArea, theme.RadiusCard, pal.Stroke, 1)
	if pending != nil && pe.win != nil && pe.win.Surface() != nil {
		pb := pending.Bounds()
		off := (pb.Min.Y-pending.Rect.Min.Y)*pending.Stride + (pb.Min.X-pending.Rect.Min.X)*4
		_ = pe.win.Surface().UpdateBitmapFromNRGBA(&pe.frameBmp, pb.Dx(), pb.Dy(), pending.Stride, pending.Pix[off:])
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
	addBtn := func(id, lbl string, ic icons.ID, r gfx.Rect, active, primary, disabled bool) {
		if !disabled {
			pe.hits = append(pe.hits, recHit{id: id, rect: r})
		}
		widget.DrawPillButton(c, th, r, lbl, ic, pe.hot == id && !disabled, active, primary, false, disabled)
	}

	c.FillRoundedRect(timeArea, theme.RadiusCard, pal.Layer)
	c.StrokeRoundedRect(timeArea, theme.RadiusCard, pal.Stroke, 1)
	track := gfx.Rect{X: timeArea.X + 12, Y: timeArea.Y + 14, W: timeArea.W - 24, H: 16}
	pe.trackRect = track
	pe.hits = append(pe.hits, recHit{id: "timeline", rect: track.Inset(0, -4)})
	c.FillRoundedRect(track, 4, pal.Control)
	c.StrokeRoundedRect(track, 4, pal.Stroke, 1)
	startFrac := float32(ed.TrimStartMs) / float32(dur)
	endFrac := float32(ed.TrimEndMs) / float32(dur)
	if endFrac <= startFrac {
		endFrac = 1
	}
	c.FillRoundedRect(gfx.Rect{X: track.X + track.W*startFrac, Y: track.Y, W: max(4, track.W*(endFrac-startFrac)), H: track.H}, 4, pal.SelectedBg)
	curX := track.X + track.W*(float32(curTs)/float32(dur))
	c.FillRoundedRect(gfx.Rect{X: curX - 2, Y: track.Y - 3, W: 4, H: track.H + 6}, 2, pal.Accent)

	playLbl, playIc := i18n.Tr("播放"), icons.Play
	if playing {
		playLbl, playIc = i18n.Tr("暂停"), icons.Pause
	}
	ty := timeArea.Y + 42
	addBtn("play", playLbl, playIc, gfx.Rect{X: timeArea.X + 12, Y: ty, W: 68, H: 28}, playing, false, len(pe.archive.Manifest.Frames) <= 1)
	addBtn("trim_in", i18n.Tr("设为起点"), icons.None, gfx.Rect{X: timeArea.X + 86, Y: ty, W: 72, H: 28}, false, false, false)
	addBtn("trim_out", i18n.Tr("设为终点"), icons.None, gfx.Rect{X: timeArea.X + 164, Y: ty, W: 72, H: 28}, false, false, false)
	addBtn("speed", i18n.Trf("%.2gX 倍速", ed.Speed), icons.None, gfx.Rect{X: timeArea.X + 242, Y: ty, W: 82, H: 28}, ed.Speed != 1.0, false, false)

	c.DrawText(fmt.Sprintf("%s / %s", formatMMSS(int(curTs/1000)), formatMMSS(int(dur/1000))),
		gfx.Rect{X: timeArea.X + 330, Y: ty, W: max(60, timeArea.W-342), H: 28},
		gfx.TextStyle{Family: th.FontSans, Size: 11.5, Align: gfx.AlignTrailing, VAlign: gfx.VAlignCenter, Tabular: true}, pal.Ink2)

	// Right inspector panel: Overlays, Audio Mixer, Export.
	c.FillRoundedRect(sideArea, theme.RadiusCard, pal.Layer)
	c.StrokeRoundedRect(sideArea, theme.RadiusCard, pal.Stroke, 1)
	rx, rw := sideArea.X+12, sideArea.W-24
	ry := sideArea.Y + 12
	bw2 := (rw - 6) / 2

	c.DrawText(i18n.Tr("非破坏性键鼠/进度叠加"), gfx.Rect{X: rx, Y: ry, W: rw, H: 18},
		gfx.TextStyle{Family: th.FontSans, Size: 11.5, Weight: 500, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter}, pal.Ink2)
	ry += 22
	addBtn("cursor", i18n.Tr("鼠标波纹"), icons.None, gfx.Rect{X: rx, Y: ry, W: bw2, H: 28}, ed.Overlay.ShowCursor, false, false)
	addBtn("smooth", i18n.Tr("平滑轨迹"), icons.None, gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 28}, ed.Overlay.SmoothCursor, false, false)
	ry += 32
	addBtn("keys", i18n.Tr("按键显示"), icons.None, gfx.Rect{X: rx, Y: ry, W: bw2, H: 28}, ed.Overlay.ShowKeys, false, false)
	addBtn("progress", i18n.Tr("进度条/倒计"), icons.None, gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 28}, ed.Overlay.Progress != ProgressNone, false, false)
	ry += 38

	c.DrawText(i18n.Tr("双轨独立音频混音"), gfx.Rect{X: rx, Y: ry, W: rw, H: 18},
		gfx.TextStyle{Family: th.FontSans, Size: 11.5, Weight: 500, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter}, pal.Ink2)
	ry += 22
	sysLbl := i18n.Tr("系统音: 开")
	if ed.SystemMuted {
		sysLbl = i18n.Tr("系统音: 静音")
	}
	micLbl := i18n.Tr("麦克风: 开")
	if ed.MicMuted {
		micLbl = i18n.Tr("麦克风: 静音")
	}
	addBtn("sys_mute", sysLbl, icons.None, gfx.Rect{X: rx, Y: ry, W: bw2, H: 28}, !ed.SystemMuted, false, false)
	addBtn("mic_mute", micLbl, icons.None, gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 28}, !ed.MicMuted, false, false)
	if pe.archive.Manifest.HasSysAudio && pe.archive.Manifest.HasMicAudio {
		ry += 32
		canDual := !ed.SystemMuted && !ed.MicMuted
		addBtn("sep_tracks", i18n.Tr("MP4 保留独立双音轨"), icons.None, gfx.Rect{X: rx, Y: ry, W: rw, H: 26}, ed.SeparateAudioTracks && canDual, false, !canDual)
	}
	ry += 38

	c.DrawText(i18n.Tr("编码画质与硬件加速"), gfx.Rect{X: rx, Y: ry, W: rw, H: 18},
		gfx.TextStyle{Family: th.FontSans, Size: 11.5, Weight: 500, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter}, pal.Ink2)
	ry += 22
	qNames := [3]string{i18n.Tr("画质: 轻量"), i18n.Tr("画质: 标准"), i18n.Tr("画质: 原始")}
	addBtn("quality", qNames[ed.Quality%3], icons.None, gfx.Rect{X: rx, Y: ry, W: bw2, H: 28}, false, false, false)
	addBtn("hw_test", i18n.Tr("硬件加速"), icons.None, gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 28}, ed.UseHardwareAccel, false, false)
	ry += 36

	if status != "" {
		msg := status
		if exporting {
			msg = fmt.Sprintf("%s %.0f%%", status, exportPct*100)
		}
		stCol := pal.Ink2
		if statusErr {
			stCol = pal.Danger
		}
		c.DrawText(msg, gfx.Rect{X: rx, Y: ry, W: rw, H: 32},
			gfx.TextStyle{Family: th.FontSans, Size: 11, Align: gfx.AlignLeading, VAlign: gfx.VAlignNear, Wrap: true, Tabular: true}, stCol)
		if exporting {
			barR := gfx.Rect{X: rx, Y: ry + 34, W: rw, H: 5}
			c.FillRoundedRect(barR, 2.5, pal.Control)
			fillW := max(4, barR.W*float32(math.Max(0, math.Min(1, exportPct))))
			c.FillRoundedRect(gfx.Rect{X: barR.X, Y: barR.Y, W: fillW, H: barR.H}, 2.5, pal.Accent)
		} else if exportedPath != "" {
			addBtn("reveal", i18n.Tr("打开所在文件夹"), icons.Folder, gfx.Rect{X: rx, Y: ry + 36, W: rw, H: 28}, false, false, false)
		}
	}

	by := sideArea.Y + sideArea.H - 74
	addBtn("exp_gif", i18n.Tr("导出 GIF"), icons.Save, gfx.Rect{X: rx, Y: by, W: bw2, H: 30}, false, false, exporting)
	addBtn("exp_webp", i18n.Tr("导出 WebP"), icons.Save, gfx.Rect{X: rx + bw2 + 6, Y: by, W: bw2, H: 30}, false, false, exporting)
	by += 36
	addBtn("pin_gif", i18n.Tr("贴为动图"), icons.Pin, gfx.Rect{X: rx, Y: by, W: bw2, H: 30}, false, false, exporting)
	addBtn("exp_mp4", i18n.Tr("导出 MP4"), icons.Save, gfx.Rect{X: rx + bw2 + 6, Y: by, W: bw2, H: 30}, false, true, exporting)

	return keep
}

func (s *LiveSession) renderMaskOverlay(c *gfx.Canvas, now time.Time) bool {
	if s.maskWin == nil {
		return false
	}
	cur := host.CursorPos()
	s.mu.Lock()
	rect, following := s.stepFollowLocked(now, cur)
	rem := s.countdownRem
	paused := s.paused
	s.mu.Unlock()

	accent := gfx.RGBA(239, 68, 68, 1) // Recording Red
	badgeTxt := i18n.Trf("录屏中  %d×%d", rect.Dx(), rect.Dy())
	if rem > 0 {
		accent = regionAccentBlue
		badgeTxt = i18n.Trf("准备录屏 (%ds)  %d×%d", rem, rect.Dx(), rect.Dy())
	} else if paused {
		accent = gfx.RGBA(245, 158, 11, 1) // Paused Amber
		badgeTxt = i18n.Trf("录屏已暂停  %d×%d", rect.Dx(), rect.Dy())
	}
	hole := drawRegionMask(c, s.maskWin.DPI(), rect, s.maskOrigin, accent, badgeTxt)
	hx, hy, hw, hh := hole.X, hole.Y, hole.W, hole.H
	th := theme.Current()

	// Centered visual countdown card during 3..2..1 countdown (WDA-excluded so never recorded!).
	if rem > 0 && hw >= 100 && hh >= 80 {
		cdW, cdH := float32(88), float32(88)
		cdR := gfx.Rect{X: hx + (hw-cdW)*0.5, Y: hy + (hh-cdH)*0.5, W: cdW, H: cdH}
		c.FillRoundedRect(cdR, 18, gfx.RGBA(15, 18, 24, 0.82))
		c.StrokeRoundedRect(cdR, 18, accent.WithAlpha(0.8), 2)
		c.DrawText(fmt.Sprintf("%d", rem), cdR,
			gfx.TextStyle{Family: th.FontSans, Size: 42, Weight: 500, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Tabular: true},
			gfx.RGBA(255, 255, 255, 1))
	}
	return following // the region still gliding after the cursor: draw it again next frame
}

// regionAccentBlue frames the region before recording starts (setup and countdown).
var regionAccentBlue = gfx.RGBA(4, 133, 247, 1)

// openRegionMask opens the fullscreen mask that dims everything but the recorded region;
// it is excluded from capture so it never shows up in the video. With onEvent nil the mask
// is click-through; otherwise it takes the mouse (without activating) and reports to onEvent.
func openRegionMask(render func(c *gfx.Canvas, now time.Time) bool, onEvent func(host.Event)) (*host.Window, image.Point) {
	vs := capture.VirtualScreen()
	origin := image.Pt(vs.Left, vs.Top)
	w, err := host.NewWindow(host.WindowConfig{
		Title:              "SnipGlyph Recorder Mask",
		BoundsPx:           image.Rect(vs.Left, vs.Top, vs.Right, vs.Bottom),
		WidthDIP:           max(320, vs.Dx()),
		HeightDIP:          max(240, vs.Dy()),
		Frameless:          true,
		PopupStyle:         true,
		ToolWindow:         true,
		OwnedHidden:        true,
		TopMost:            true,
		NoActivate:         true,
		NoMouseActivate:    true, // dragging the region must leave the setup bar on top and focused
		ClickThrough:       onEvent == nil,
		DisableTransitions: true,
		Backdrop:           host.BackdropTransparent,
		Dark:               true,
		Round:              host.RoundNone,
		OnRender:           render,
		OnEvent:            onEvent,
	})
	if err != nil || w == nil {
		return nil, origin
	}
	w.SetBoundsPx(vs.Left, vs.Top, vs.Dx(), vs.Dy())
	longshot.SetWindowExcludedFromCapture(uintptr(w.HWND()), true)
	return w, origin
}

// drawRegionMask dims the screen around rect, frames it in accent with a size badge
// above it, and returns the region in mask DIPs.
func drawRegionMask(c *gfx.Canvas, dpi int, rect capture.Rect, origin image.Point, accent gfx.Color, badge string) gfx.Rect {
	w, h := c.Width(), c.Height()
	hole := regionHoleDIP(rect, origin, dpi)
	hx, hy, hw, hh := hole.X, hole.Y, hole.W, hole.H

	// 4 outer dimmed shadow quadrants around the recorded region.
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

	// Outer halo + crisp 2 DIP border + 4 bold L-corner brackets strictly OUTSIDE rect.
	c.StrokeRect(hole.Inset(-2.5, -2.5), accent.WithAlpha(0.28), 3.0)
	c.StrokeRect(hole.Inset(-1.0, -1.0), accent, 2.0)

	arm := min(float32(16), min(hw, hh)*0.25)
	if arm >= 6 {
		ox0, oy0 := hx-1.5, hy-1.5
		ox1, oy1 := hx+hw+1.5, hy+hh+1.5
		bw := float32(3.0)
		c.Line(ox0, oy0, ox0+arm, oy0, accent, bw, true)
		c.Line(ox0, oy0, ox0, oy0+arm, accent, bw, true)
		c.Line(ox1-arm, oy0, ox1, oy0, accent, bw, true)
		c.Line(ox1, oy0, ox1, oy0+arm, accent, bw, true)
		c.Line(ox0, oy1-arm, ox0, oy1, accent, bw, true)
		c.Line(ox0, oy1, ox0+arm, oy1, accent, bw, true)
		c.Line(ox1-arm, oy1, ox1, oy1, accent, bw, true)
		c.Line(ox1, oy1-arm, ox1, oy1, accent, bw, true)
	}

	th := theme.Current()
	pillW := float32(188)
	pillH := float32(24)
	pillY := hy - pillH - 6
	if pillY >= 4 {
		pillX := max(4, min(hx, w-pillW-4))
		pillR := gfx.Rect{X: pillX, Y: pillY, W: pillW, H: pillH}
		c.FillRoundedRect(pillR, 6, gfx.RGBA(18, 20, 26, 0.86))
		c.StrokeRoundedRect(pillR, 6, accent.WithAlpha(0.65), 1)
		c.FillCircle(pillR.X+11, pillR.Y+pillH*0.5, 3.8, accent)
		c.DrawText(badge, gfx.Rect{X: pillR.X + 20, Y: pillR.Y, W: pillR.W - 26, H: pillH},
			gfx.TextStyle{Family: th.FontSans, Size: 11, Weight: 500, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Tabular: true},
			gfx.RGBA(248, 250, 252, 1))
	}
	return hole
}

// regionHoleDIP returns rect (screen px) in the DIPs of a mask whose top-left is origin.
func regionHoleDIP(rect capture.Rect, origin image.Point, dpi int) gfx.Rect {
	scale := float32(dpi) / 96.0
	if scale <= 0 {
		scale = 1
	}
	return gfx.Rect{
		X: float32(rect.Left-origin.X) / scale,
		Y: float32(rect.Top-origin.Y) / scale,
		W: float32(rect.Right-rect.Left) / scale,
		H: float32(rect.Bottom-rect.Top) / scale,
	}
}

// boundsNearRegion places a wDIP x hDIP window centered under rect, above it when
// there is no room below, inside rect's work area.
func boundsNearRegion(rect capture.Rect, wDIP, hDIP, fallbackDPI int) image.Rectangle {
	wa, dpi := host.WorkAreaForRect(image.Rect(rect.Left, rect.Top, rect.Right, rect.Bottom))
	if dpi <= 0 {
		dpi = fallbackDPI
	}
	if dpi <= 0 {
		dpi = 96
	}
	wPx := int(float32(wDIP)*float32(dpi)/96.0 + 0.5)
	hPx := int(float32(hDIP)*float32(dpi)/96.0 + 0.5)
	gapPx := int(10*float32(dpi)/96.0 + 0.5)

	x := max(wa.Min.X+8, min(rect.Left+(rect.Right-rect.Left-wPx)/2, wa.Max.X-wPx-8))
	y := rect.Bottom + gapPx
	if y+hPx > wa.Max.Y-8 {
		y = rect.Top - hPx - gapPx
		if y < wa.Min.Y+8 {
			y = wa.Max.Y - hPx - 16
		}
	}
	return image.Rect(x, y, x+wPx, y+hPx)
}
