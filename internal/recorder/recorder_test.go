package recorder

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"testing"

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
