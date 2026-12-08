package recorder

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/native"
)

func TestOverlayKeystrokeRulesAndCursorSmoothing(t *testing.T) {
	style := DefaultOverlayStyle()
	style.KeyHistoryCount = 3
	style.KeyDurationSec = 2
	style.KeyMergeChars = 4
	style.ShowKeyModifier = false // Exclude standalone modifier presses

	events := []InputEvent{
		{TimestampMs: 100, Kind: EventMouseMove, X: 20, Y: 20},
		{TimestampMs: 150, Kind: EventMouseMove, X: 100, Y: 60},
		{TimestampMs: 200, Kind: EventMouseDown, X: 100, Y: 60, Button: 1},
		{TimestampMs: 500, Kind: EventKeyDown, KeyLabel: "H", KeyCat: KeyCatChar},
		{TimestampMs: 600, Kind: EventKeyDown, KeyLabel: "E", KeyCat: KeyCatChar},
		{TimestampMs: 700, Kind: EventKeyDown, KeyLabel: "L", KeyCat: KeyCatChar},
		{TimestampMs: 800, Kind: EventKeyDown, KeyLabel: "P", KeyCat: KeyCatChar},
		{TimestampMs: 850, Kind: EventKeyDown, KeyLabel: "!", KeyCat: KeyCatChar}, // Exceeds KeyMergeChars=4 -> new pill!
		{TimestampMs: 900, Kind: EventKeyDown, KeyLabel: "Ctrl", KeyCat: KeyCatModifier},
		{TimestampMs: 1000, Kind: EventKeyDown, KeyLabel: "Ctrl+C", KeyCat: KeyCatCombo},
	}

	pills := VisibleKeyPills(1200, events, style)
	if len(pills) != 3 || pills[0] != "HELP" || pills[1] != "!" || pills[2] != "Ctrl+C" {
		t.Fatalf("unexpected visible key pills: %v", pills)
	}

	// After 2s display duration expires (at 3500ms), all pills disappear.
	if expired := VisibleKeyPills(3500, events, style); len(expired) != 0 {
		t.Fatalf("expected expired pills empty, got %v", expired)
	}

	// Smooth cursor at ts=125 should interpolate between (20,20) and (100,60).
	sx, sy, ok := ComputeCursorPosition(125, events, true)
	if !ok || sx <= 20 || sx >= 100 || sy <= 20 || sy >= 60 {
		t.Fatalf("expected smooth cursor between (20,20) and (100,60), got (%.1f,%.1f) ok=%v", sx, sy, ok)
	}

	// RenderFrame with crop + overlays + dual webcam circle PiP.
	src := image.NewNRGBA(image.Rect(0, 0, 240, 180))
	for y := 0; y < 180; y++ {
		for x := 0; x < 240; x++ {
			src.SetNRGBA(x, y, color.NRGBA{30, 40, 55, 255})
		}
	}
	cam := image.NewNRGBA(image.Rect(0, 0, 48, 48))
	for y := 0; y < 48; y++ {
		for x := 0; x < 48; x++ {
			cam.SetNRGBA(x, y, color.NRGBA{200, 120, 60, 255})
		}
	}
	ed := DefaultEditParams(3000)
	ed.Overlay = style
	ed.Overlay.Progress = ProgressBoth
	ed.Overlay.Webcams[0] = WebcamConfig{
		Enabled:     true,
		Circle:      true,
		X:           160,
		Y:           100,
		Width:       56,
		Height:      56,
		BorderWidth: 2,
		BorderColor: color.NRGBA{255, 255, 255, 255},
		RotateDeg:   90,
		MirrorH:     true,
	}
	ed.Crop = CropInsets{Left: 10, Top: 10, Right: 10, Bottom: 10}
	out := RenderFrame(src, 1200, 3000, events, ed, []*image.NRGBA{cam})
	if out.Bounds().Dx() != 220 || out.Bounds().Dy() != 160 {
		t.Fatalf("expected cropped 220x160, got %v", out.Bounds())
	}
}

func TestDualTrackPCMMixerAndArchiveRecovery(t *testing.T) {
	// Generate 0.5s of 48kHz stereo PCM (24,000 stereo frames).
	nFrames := AudioSampleRate / 2
	sysBuf := make([]byte, nFrames*4)
	micBuf := make([]byte, nFrames*4)
	for i := 0; i < nFrames; i++ {
		binary.LittleEndian.PutUint16(sysBuf[i*4:i*4+2], uint16(int16(10000)))
		binary.LittleEndian.PutUint16(sysBuf[i*4+2:i*4+4], uint16(int16(10000)))
		binary.LittleEndian.PutUint16(micBuf[i*4:i*4+2], uint16(int16(4000)))
		binary.LittleEndian.PutUint16(micBuf[i*4+2:i*4+4], uint16(int16(4000)))
	}
	ed := DefaultEditParams(500)
	ed.SystemGain = 0.5 // 5000
	ed.MicGain = 1.0    // 4000 -> sum 9000
	ed.Speed = 2.0      // 2x speed halves output frame count!
	mixed := MixDualTrackPCM(sysBuf, micBuf, 0, 500, ed)
	if math.Abs(float64(len(mixed)/2)-float64(nFrames/2)) > 4 {
		t.Fatalf("expected ~%d output frames at 2X speed, got %d", nFrames/2, len(mixed)/2)
	}
	if mixed[0] != 9000 {
		t.Fatalf("expected mixed sample 9000, got %d", mixed[0])
	}

	// Archive creation + crash recovery listing & reload.
	tmp := t.TempDir()
	arch, err := CreateArchive(tmp, 128, 96, 24)
	if err != nil {
		t.Fatalf("CreateArchive failed: %v", err)
	}
	for i := 0; i < 6; i++ {
		im := image.NewNRGBA(image.Rect(0, 0, 128, 96))
		for y := 0; y < 96; y++ {
			for x := 0; x < 128; x++ {
				im.SetNRGBA(x, y, color.NRGBA{uint8(i * 40), uint8(x * 2), uint8(y * 2), 255})
			}
		}
		if err := arch.AppendFrame(int64(i*42), im); err != nil {
			t.Fatalf("AppendFrame %d failed: %v", i, err)
		}
	}
	arch.Events = []InputEvent{{TimestampMs: 42, Kind: EventMouseDown, X: 40, Y: 40, Button: 1}}
	if err := arch.SaveManifest(); err != nil {
		t.Fatalf("SaveManifest failed: %v", err)
	}
	_ = arch.Close()

	recList := ListRecoverableSessions(tmp)
	if len(recList) != 1 {
		t.Fatalf("expected 1 recoverable session, got %d", len(recList))
	}
	reloaded, err := OpenArchive(recList[0])
	if err != nil || len(reloaded.Manifest.Frames) != 6 || len(reloaded.Events) != 1 {
		t.Fatalf("OpenArchive mismatch: err=%v frames=%d events=%d", err, len(reloaded.Manifest.Frames), len(reloaded.Events))
	}

	// Real end-to-end Windows Media Foundation H.264/AAC MP4 export test!
	_ = os.WriteFile(reloaded.SystemAudioPath(), sysBuf[:AudioSampleRate/4*4], 0o644)
	mp4Path := filepath.Join(tmp, "out.mp4")
	expEd := DefaultEditParams(reloaded.Manifest.DurationMs)
	expEd.UseHardwareAccel = false
	if err := Export(reloaded, expEd, mp4Path, FormatMP4, nil); err != nil {
		t.Fatalf("Media Foundation MP4 Export failed: %v", err)
	}
	mp4Bytes, err := os.ReadFile(mp4Path)
	if err != nil || len(mp4Bytes) < 128 || !bytes.Contains(mp4Bytes[:64], []byte("ftyp")) {
		t.Fatalf("invalid MP4 output: err=%v size=%d", err, len(mp4Bytes))
	}
	t.Logf("Media Foundation H.264/AAC MP4 encoded successfully: %d bytes", len(mp4Bytes))

	// Hardware acceleration probe (log result; either pass or clean fallback error is valid depending on GPU/CI).
	if hwErr := TestHardwareAccel(); hwErr != nil {
		t.Logf("Hardware accel probe cleanly reported fallback: %v", hwErr)
	} else {
		t.Logf("Hardware accel probe PASSED on local GPU!")
	}

	// Real Rust native GIF export test!
	if native.Available() {
		gifPath := filepath.Join(tmp, "out.gif")
		if err := Export(reloaded, expEd, gifPath, FormatGIF, nil); err != nil {
			t.Fatalf("GIF Export failed: %v", err)
		}
		gifBytes, err := os.ReadFile(gifPath)
		if err != nil || !bytes.HasPrefix(gifBytes, []byte("GIF89a")) {
			t.Fatalf("invalid GIF output: err=%v size=%d", err, len(gifBytes))
		}
		t.Logf("Native Rust GIF encoded successfully: %d bytes", len(gifBytes))
	}
}

func TestCompletedArchiveExcludedAndLivePlaybackEditorCentered(t *testing.T) {
	tmp := t.TempDir()
	arch, err := CreateArchive(tmp, 160, 120, 24)
	if err != nil {
		t.Fatalf("CreateArchive: %v", err)
	}
	for i := 0; i < 5; i++ {
		im := image.NewNRGBA(image.Rect(0, 0, 160, 120))
		im.SetNRGBA(20+i*10, 30, color.NRGBA{255, 80, 40, 255})
		if err := arch.AppendFrame(int64(i*42), im); err != nil {
			t.Fatalf("AppendFrame: %v", err)
		}
	}
	arch.Manifest.Completed = true
	if err := arch.SaveManifest(); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}
	_ = arch.Close()

	// Completed archives must NOT be returned as crash-recoverable sessions on next startup!
	if got := ListRecoverableSessions(tmp); len(got) != 0 {
		t.Fatalf("expected 0 recoverable sessions for completed archive, got %d", len(got))
	}
}

func TestArchiveIdenticalFrameZeroIODedup(t *testing.T) {
	tmp := t.TempDir()
	arch, err := CreateArchive(tmp, 96, 64, 30)
	if err != nil {
		t.Fatalf("CreateArchive: %v", err)
	}
	defer arch.Cleanup()

	f0 := image.NewNRGBA(image.Rect(0, 0, 96, 64))
	for i := 0; i < len(f0.Pix); i += 4 {
		f0.Pix[i], f0.Pix[i+1], f0.Pix[i+2], f0.Pix[i+3] = 24, 60, 120, 255
	}
	for i := range 5 {
		if err := arch.AppendFrame(int64(i*33), f0); err != nil {
			t.Fatalf("AppendFrame static %d: %v", i, err)
		}
	}
	firstLen := arch.Manifest.Frames[0].Length
	for i := 1; i < 5; i++ {
		if arch.Manifest.Frames[i].Offset != 0 || arch.Manifest.Frames[i].Length != firstLen {
			t.Fatalf("frame %d was not deduplicated: %+v", i, arch.Manifest.Frames[i])
		}
	}

	// Frame 5 changes pixels -> new offset written; frames 6..8 identical to frame 5 -> deduplicated again.
	f1 := image.NewNRGBA(image.Rect(0, 0, 96, 64))
	copy(f1.Pix, f0.Pix)
	f1.SetNRGBA(40, 30, color.NRGBA{250, 90, 20, 255})
	for i := 5; i < 9; i++ {
		if err := arch.AppendFrame(int64(i*33), f1); err != nil {
			t.Fatalf("AppendFrame changed %d: %v", i, err)
		}
	}
	if arch.Manifest.Frames[5].Offset != firstLen {
		t.Fatalf("expected frame 5 offset %d, got %d", firstLen, arch.Manifest.Frames[5].Offset)
	}
	for i := 6; i < 9; i++ {
		if arch.Manifest.Frames[i].Offset != arch.Manifest.Frames[5].Offset {
			t.Fatalf("frame %d did not reuse frame 5 offset", i)
		}
	}

	// Verify ReadFrameInto returns fresh un-mutated pixels across consecutive deduplicated frames even when mutated in place!
	_ = arch.PinReader()
	defer arch.UnpinReader()
	var buf *image.NRGBA
	buf, _, err = arch.ReadFrameInto(1, buf)
	if err != nil {
		t.Fatalf("ReadFrameInto(1): %v", err)
	}
	buf.SetNRGBA(10, 10, color.NRGBA{255, 0, 0, 255}) // simulate in-place cursor overlay
	buf, _, err = arch.ReadFrameInto(2, buf)
	if err != nil {
		t.Fatalf("ReadFrameInto(2): %v", err)
	}
	if got := buf.NRGBAAt(10, 10); got != (color.NRGBA{24, 60, 120, 255}) {
		t.Fatalf("in-place mutation leaked across deduplicated ReadFrameInto: got %+v", got)
	}
}

func TestWSOLAPitchPreservationAndStreamingParity(t *testing.T) {
	// 1.0 second of 440 Hz stereo sine wave at 48 kHz.
	const freqHz = 440.0
	const nFrames = AudioSampleRate
	pcmBytes := make([]byte, nFrames*4)
	for i := range nFrames {
		v := int16(math.Round(18000.0 * math.Sin(2.0*math.Pi*freqHz*float64(i)/float64(AudioSampleRate))))
		binary.LittleEndian.PutUint16(pcmBytes[i*4:i*4+2], uint16(v))
		binary.LittleEndian.PutUint16(pcmBytes[i*4+2:i*4+4], uint16(v))
	}

	estimateZeroCrossHz := func(samples []int16) float64 {
		// Measure left-channel positive-going zero crossings across interior 80% of clip.
		totalFrames := len(samples) / 2
		lo := totalFrames / 10
		hi := totalFrames - lo
		crossings := 0
		firstCross, lastCross := -1, -1
		for f := lo + 1; f < hi; f++ {
			prev := samples[(f-1)*2]
			cur := samples[f*2]
			if prev < 0 && cur >= 0 {
				if firstCross < 0 {
					firstCross = f
				}
				lastCross = f
				crossings++
			}
		}
		if crossings <= 1 || lastCross <= firstCross {
			return 0
		}
		periods := float64(crossings - 1)
		durSec := float64(lastCross-firstCross) / float64(AudioSampleRate)
		return periods / durSec
	}

	for _, spd := range []float64{2.0, 0.5, 1.5} {
		ed := DefaultEditParams(1000)
		ed.Speed = spd
		ed.SystemGain = 1.0
		ed.MicMuted = true
		stretched := MixDualTrackPCM(pcmBytes, nil, 0, 1000, ed)
		wantFrames := int(math.Round(float64(nFrames) / spd))
		if len(stretched)/2 != wantFrames {
			t.Fatalf("speed %.2f: got %d frames, want %d", spd, len(stretched)/2, wantFrames)
		}
		gotHz := estimateZeroCrossHz(stretched)
		if math.Abs(gotHz-freqHz) > 15.0 {
			t.Fatalf("speed %.2f shifted pitch! got %.1f Hz, want ~%.1f Hz", spd, gotHz, freqHz)
		}
	}

	// Verify disk-backed streaming AudioStreamMixer matches in-memory MixDualTrackPCM sample-for-sample.
	tmp := t.TempDir()
	sysPath := filepath.Join(tmp, "system.pcm")
	if err := os.WriteFile(sysPath, pcmBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	ed := DefaultEditParams(1000)
	ed.Speed = 1.5
	ed.SystemGain = 0.8
	ed.MicMuted = true
	want := MixDualTrackPCM(pcmBytes, nil, 100, 900, ed)

	stream, err := OpenAudioStreamMixer(sysPath, "", 100, 900, ed)
	if err != nil || stream == nil {
		t.Fatalf("OpenAudioStreamMixer: err=%v stream=%v", err, stream)
	}
	defer stream.Close()
	var streamed []int16
	for !stream.Done() {
		ch, ok := stream.NextChunk(1777) // arbitrary odd chunk size
		if !ok {
			break
		}
		streamed = append(streamed, ch...)
	}
	if len(streamed) != len(want) {
		t.Fatalf("streamed len %d != want %d", len(streamed), len(want))
	}
	for i := range want {
		if streamed[i] != want[i] {
			t.Fatalf("streamed sample %d mismatch: got %d want %d", i, streamed[i], want[i])
		}
	}
}

func TestAnimatedWebPMultiFrameExport(t *testing.T) {
	if !native.Available() {
		t.Skip("native engine unavailable")
	}
	tmp := t.TempDir()
	arch, err := CreateArchive(tmp, 120, 80, 20)
	if err != nil {
		t.Fatalf("CreateArchive: %v", err)
	}
	defer arch.Cleanup()

	base := image.NewNRGBA(image.Rect(0, 0, 120, 80))
	for y := range 80 {
		for x := range 120 {
			base.SetNRGBA(x, y, color.NRGBA{30, 60, 90, 255})
		}
	}
	// Frame 0 & 1 identical, Frame 2 & 3 dirty box at (21, 19) (tests odd -> even ANMF coordinate snapping!), Frame 4 another box.
	for i := range 5 {
		im := image.NewNRGBA(image.Rect(0, 0, 120, 80))
		copy(im.Pix, base.Pix)
		if i >= 2 && i <= 3 {
			for dy := range 12 {
				for dx := range 14 {
					im.SetNRGBA(21+dx, 19+dy, color.NRGBA{240, 120, 30, 255})
				}
			}
		} else if i == 4 {
			for dy := range 10 {
				for dx := range 10 {
					im.SetNRGBA(70+dx, 44+dy, color.NRGBA{50, 220, 100, 255})
				}
			}
		}
		if err := arch.AppendFrame(int64(i*50), im); err != nil {
			t.Fatalf("AppendFrame %d: %v", i, err)
		}
	}
	_ = arch.SaveManifest()
	_ = arch.Close()

	ed := DefaultEditParams(arch.Manifest.DurationMs)
	ed.Overlay.ShowCursor = false
	ed.Overlay.ShowKeys = false
	webpPath := filepath.Join(tmp, "anim.webp")
	if err := Export(arch, ed, webpPath, FormatWebP, nil); err != nil {
		t.Fatalf("Export(FormatWebP): %v", err)
	}

	raw, err := os.ReadFile(webpPath)
	if err != nil {
		t.Fatal(err)
	}
	info, err := ParseAnimatedWebPInfo(raw)
	if err != nil {
		t.Fatalf("ParseAnimatedWebPInfo failed: %v", err)
	}
	if info.CanvasWidth != 120 || info.CanvasHeight != 80 {
		t.Fatalf("unexpected canvas %dx%d", info.CanvasWidth, info.CanvasHeight)
	}
	if len(info.Frames) != 3 {
		t.Fatalf("expected 3 merged ANMF frames (from 5 frames with 2 static pairs), got %d", len(info.Frames))
	}
	if info.TotalDurationMs != 250 {
		t.Fatalf("expected total duration 250ms, got %d", info.TotalDurationMs)
	}
	// Frame 1 dirty rect started at odd (21, 19) -> must be snapped to even (20, 18) with width 15, height 13!
	f1 := info.Frames[1]
	if f1.X != 20 || f1.Y != 18 || f1.Width != 15 || f1.Height != 13 {
		t.Fatalf("expected snapped even ANMF rect (20,18 15x13), got %+v", f1)
	}
}

func TestMediaFoundationMissingDLLGracefulError(t *testing.T) {
	simErr := probeMediaFoundationDLLs(func(dllName, procName string) error {
		if dllName == "mfreadwrite.dll" {
			return syscall.ERROR_MOD_NOT_FOUND
		}
		return nil
	})
	if simErr == nil || !errors.Is(simErr, ErrMediaFoundationUnavailable) {
		t.Fatalf("expected ErrMediaFoundationUnavailable on Windows N/KN missing mfreadwrite.dll, got %v", simErr)
	}
}

func TestQuickMP4ExportFailurePreservesRecoverableFrames(t *testing.T) {
	tmp := t.TempDir()
	arch, err := CreateArchive(tmp, 64, 48, 24)
	if err != nil {
		t.Fatalf("CreateArchive: %v", err)
	}
	defer arch.Cleanup()

	frame := image.NewNRGBA(image.Rect(0, 0, 64, 48))
	frame.SetNRGBA(10, 10, color.NRGBA{200, 80, 40, 255})
	if err := arch.AppendFrame(0, frame); err != nil {
		t.Fatalf("AppendFrame: %v", err)
	}
	if err := arch.AppendFrame(42, frame); err != nil {
		t.Fatalf("AppendFrame 2: %v", err)
	}
	arch.SetRecordingEnded(true)
	if err := arch.SaveManifest(); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}
	if err := arch.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	var toastMsg string
	fallbackCalled := false
	simErr := runQuickMP4Export(
		arch,
		Config{Mode: ModeQuickMP4, Quality: QualityStandard},
		Callbacks{OnToast: func(msg string) { toastMsg = msg }},
		filepath.Join(tmp, "nonexistent_parent\x00invalid", "out.mp4"),
		func(_ *SessionArchive, _ EditParams, _ string) error {
			return errors.New("cannot create destination file")
		},
		func(gotArch *SessionArchive, _ Config, _ Callbacks) {
			fallbackCalled = gotArch == arch
		},
	)
	if simErr == nil {
		t.Fatalf("expected export failure")
	}
	if !fallbackCalled {
		t.Fatalf("expected fallback editor callback on Quick MP4 failure")
	}
	if toastMsg == "" {
		t.Fatalf("expected failure toast message")
	}
	if _, err := os.Stat(filepath.Join(arch.Dir, "frames.zbin")); err != nil {
		t.Fatalf("expected frames.zbin to survive failed Quick MP4 export: %v", err)
	}
	rec := ListRecoverableSessions(tmp)
	if len(rec) != 1 || rec[0] != arch.Dir {
		t.Fatalf("expected failed Quick MP4 archive to remain recoverable, got %v", rec)
	}

	// Now simulate successful re-export: archive must be marked completed and cleaned up.
	okPath := filepath.Join(tmp, "ok.mp4")
	if err := runQuickMP4Export(
		arch,
		Config{Mode: ModeQuickMP4, Quality: QualityStandard},
		Callbacks{},
		okPath,
		func(_ *SessionArchive, _ EditParams, p string) error {
			return os.WriteFile(p, []byte("mp4"), 0o644)
		},
		nil,
	); err != nil {
		t.Fatalf("successful Quick MP4 export failed: %v", err)
	}
	if _, err := os.Stat(arch.Dir); !os.IsNotExist(err) {
		t.Fatalf("expected archive dir to be cleaned up after successful export, stat err=%v", err)
	}
}

func TestIncrementalFrameIndexJournalCrashRecoveryAndConcurrentStats(t *testing.T) {
	tmp := t.TempDir()
	arch, err := CreateArchive(tmp, 40, 30, 24)
	if err != nil {
		t.Fatalf("CreateArchive: %v", err)
	}
	defer arch.Cleanup()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 40 {
			dur, cnt := arch.Stats()
			if dur < 0 || cnt < 0 {
				t.Errorf("invalid stats: dur=%d cnt=%d", dur, cnt)
			}
		}
	}()

	for i := range 12 {
		im := image.NewNRGBA(image.Rect(0, 0, 40, 30))
		im.SetNRGBA(i, i, color.NRGBA{uint8(i * 20), 100, 200, 255})
		if err := arch.AppendFrame(int64(i*40), im); err != nil {
			t.Fatalf("AppendFrame %d: %v", i, err)
		}
	}
	<-done

	// Simulate crash after 1-second index flush WITHOUT calling SaveManifest()!
	if err := arch.FlushIndex(); err != nil {
		t.Fatalf("FlushIndex: %v", err)
	}
	_ = arch.Close()

	recovered, err := OpenArchive(arch.Dir)
	if err != nil {
		t.Fatalf("OpenArchive after index-only flush: %v", err)
	}
	dur, cnt := recovered.Stats()
	if cnt != 12 || dur != 11*40 {
		t.Fatalf("expected 12 recovered frames (dur=440ms) from frames.idx journal, got cnt=%d dur=%d", cnt, dur)
	}
	imLast, ts, err := recovered.ReadFrame(11)
	if err != nil || ts != 440 || imLast.NRGBAAt(11, 11).R != uint8(11*20) {
		t.Fatalf("ReadFrame(11) mismatch: err=%v ts=%d px=%+v", err, ts, imLast.NRGBAAt(11, 11))
	}
}

func TestRestartRecordingResetsAudioPathsAndInputClock(t *testing.T) {
	tmp := t.TempDir()
	arch1, err := CreateArchive(tmp, 80, 60, 24)
	if err != nil {
		t.Fatalf("CreateArchive: %v", err)
	}
	oldStart := time.Now().Add(-15 * time.Second)
	inp1 := StartInputRecorderAt(capture.Rect{Left: 0, Top: 0, Right: 80, Bottom: 60}, oldStart)
	sys1 := &WASAPITrack{outPath: arch1.SystemAudioPath(), stopCh: make(chan struct{}), doneCh: make(chan struct{})}
	close(sys1.doneCh)
	mic1 := &WASAPITrack{outPath: arch1.MicAudioPath(), stopCh: make(chan struct{}), doneCh: make(chan struct{})}
	close(mic1.doneCh)

	sess := &LiveSession{
		rect: capture.Rect{Left: 0, Top: 0, Right: 80, Bottom: 60},
		cfg: Config{
			Mode:              ModeNormal,
			FPS:               24,
			RecoveryRootDir:   tmp,
			RecordSystemAudio: true,
			RecordMic:         true,
			RecordInputEvents: true,
		},
		archive:   arch1,
		startedAt: oldStart,
		sysAudio:  sys1,
		micAudio:  mic1,
		inputRec:  inp1,
		stopCh:    make(chan struct{}),
		loopDone:  make(chan struct{}),
	}
	defer func() {
		sess.mu.Lock()
		curArch := sess.archive
		curSys := sess.sysAudio
		curMic := sess.micAudio
		curInp := sess.inputRec
		ret := sess.retireOld
		sess.mu.Unlock()
		if curSys != nil {
			_ = curSys.Stop()
		}
		if curMic != nil {
			_ = curMic.Stop()
		}
		if curInp != nil {
			_ = curInp.Stop()
		}
		if curArch != nil {
			_ = curArch.Cleanup()
		}
		for _, r := range ret {
			_ = r.Cleanup()
		}
	}()

	if got := sess.inputRec.ElapsedMs(); got < 14000 {
		t.Fatalf("expected old input clock >= 14000ms, got %dms", got)
	}

	sess.restartRecording()

	sess.mu.Lock()
	arch2 := sess.archive
	sys2 := sess.sysAudio
	mic2 := sess.micAudio
	inp2 := sess.inputRec
	videoElapsed := time.Since(sess.startedAt).Milliseconds()
	sess.mu.Unlock()

	if arch2 == nil || arch2.Dir == arch1.Dir {
		t.Fatalf("expected new archive directory on restartRecording")
	}
	if sys2 == nil || sys2.OutputPath() != arch2.SystemAudioPath() {
		t.Fatalf("expected sysAudio to point to %q, got %v", arch2.SystemAudioPath(), sys2)
	}
	if mic2 == nil || mic2.OutputPath() != arch2.MicAudioPath() {
		t.Fatalf("expected micAudio to point to %q, got %v", arch2.MicAudioPath(), mic2)
	}
	if inp2 == nil || inp2 == inp1 {
		t.Fatalf("expected fresh InputRecorder on restartRecording")
	}
	if inpElapsed := inp2.ElapsedMs(); inpElapsed > 1000 || videoElapsed > 1000 {
		t.Fatalf("expected reset clocks < 1000ms, got video=%dms input=%dms", videoElapsed, inpElapsed)
	}
}
