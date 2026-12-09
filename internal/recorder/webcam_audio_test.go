//go:build windows

package recorder

import (
	"image"
	"image/color"
	"math"
	"testing"

	"SnipGlyph/internal/capture"
)

func TestBGRXToNRGBATopDownAndBottomUp(t *testing.T) {
	// 2x2 BGRX pixels:
	// row 0: (B=10, G=20, R=30), (B=40, G=50, R=60)
	// row 1: (B=70, G=80, R=90), (B=100, G=110, R=120)
	src := []byte{
		10, 20, 30, 0, 40, 50, 60, 0,
		70, 80, 90, 0, 100, 110, 120, 0,
	}
	topDown := bgrxToNRGBA(src, 2, 2, 8)
	if got := topDown.NRGBAAt(0, 0); got != (color.NRGBA{R: 30, G: 20, B: 10, A: 255}) {
		t.Fatalf("top-down (0,0) = %+v, want {30 20 10 255}", got)
	}
	if got := topDown.NRGBAAt(1, 1); got != (color.NRGBA{R: 120, G: 110, B: 100, A: 255}) {
		t.Fatalf("top-down (1,1) = %+v, want {120 110 100 255}", got)
	}

	bottomUp := bgrxToNRGBA(src, 2, 2, -8)
	if got := bottomUp.NRGBAAt(0, 0); got != (color.NRGBA{R: 90, G: 80, B: 70, A: 255}) {
		t.Fatalf("bottom-up (0,0) = %+v, want {90 80 70 255}", got)
	}
	if got := bottomUp.NRGBAAt(1, 1); got != (color.NRGBA{R: 60, G: 50, B: 40, A: 255}) {
		t.Fatalf("bottom-up (1,1) = %+v, want {60 50 40 255}", got)
	}
}

func TestYUY2AndNV12ToNRGBA(t *testing.T) {
	// Neutral grey Y=128, U=128, V=128 -> approx R=G=B=126..130
	yuy2 := []byte{128, 128, 128, 128, 235, 128, 235, 128}
	img := yuy2ToNRGBA(yuy2, 2, 2, 4)
	p0 := img.NRGBAAt(0, 0)
	if abs(int(p0.R)-128) > 12 || abs(int(p0.G)-128) > 12 || abs(int(p0.B)-128) > 12 || p0.A != 255 {
		t.Fatalf("yuy2 grey pixel out of range: %+v", p0)
	}
	p1 := img.NRGBAAt(0, 1)
	if p1.R < 235 || p1.G < 235 || p1.B < 235 {
		t.Fatalf("yuy2 white pixel expected bright, got %+v", p1)
	}

	// NV12 2x2: Y plane (4 bytes) + UV plane (2 bytes)
	nv12 := []byte{128, 128, 235, 235, 128, 128}
	img2 := nv12ToNRGBA(nv12, 2, 2, 2)
	q0 := img2.NRGBAAt(0, 0)
	if abs(int(q0.R)-128) > 12 || abs(int(q0.G)-128) > 12 || abs(int(q0.B)-128) > 12 {
		t.Fatalf("nv12 grey pixel out of range: %+v", q0)
	}
	q1 := img2.NRGBAAt(1, 1)
	if q1.R < 235 || q1.G < 235 || q1.B < 235 {
		t.Fatalf("nv12 white pixel expected bright, got %+v", q1)
	}
}

func TestDrawWebcamOverlayMirrorV(t *testing.T) {
	cam := image.NewNRGBA(image.Rect(0, 0, 40, 40))
	for y := 0; y < 40; y++ {
		for x := 0; x < 40; x++ {
			if y < 20 {
				cam.SetNRGBA(x, y, color.NRGBA{R: 255, G: 0, B: 0, A: 255}) // top half red
			} else {
				cam.SetNRGBA(x, y, color.NRGBA{R: 0, G: 0, B: 255, A: 255}) // bottom half blue
			}
		}
	}
	dst := image.NewNRGBA(image.Rect(0, 0, 80, 80))
	drawWebcamOverlay(dst, cam, WebcamConfig{
		Enabled: true,
		Circle:  false,
		X:       10,
		Y:       10,
		Width:   40,
		Height:  40,
		MirrorV: true,
	})
	topPx := dst.NRGBAAt(30, 15)
	botPx := dst.NRGBAAt(30, 45)
	if topPx.B != 255 || topPx.R != 0 {
		t.Fatalf("MirrorV top pixel = %+v, want blue", topPx)
	}
	if botPx.R != 255 || botPx.B != 0 {
		t.Fatalf("MirrorV bottom pixel = %+v, want red", botPx)
	}
}

func TestGainDBConversionsAndAudioMeterSample(t *testing.T) {
	if got := GainDBToLinear(0); math.Abs(got-1.0) > 1e-6 {
		t.Fatalf("GainDBToLinear(0) = %v, want 1.0", got)
	}
	for _, db := range []float64{-24, -12, -6, 0, 6, 12, 24} {
		lin := GainDBToLinear(db)
		back := LinearToGainDB(lin)
		if math.Abs(back-db) > 0.05 {
			t.Errorf("round-trip %v dB -> %v -> %v dB", db, lin, back)
		}
	}

	silent := computeAudioMeterSample(make([]int16, 128), 1.0)
	if silent.Peak != 0 || silent.Clipping || silent.DB > -59.9 {
		t.Fatalf("silent meter sample = %+v", silent)
	}

	half := []int16{16384, -16384, 0, 0}
	mid := computeAudioMeterSample(half, 1.0)
	if math.Abs(float64(mid.Peak)-0.5) > 0.02 || mid.Clipping {
		t.Fatalf("half-scale meter sample = %+v", mid)
	}

	// +12 dB (~4x) on half-scale PCM must clip cleanly.
	clipped := computeAudioMeterSample(half, GainDBToLinear(12))
	if !clipped.Clipping || clipped.Peak < 0.99 {
		t.Fatalf("expected clipping at +12 dB, got %+v", clipped)
	}
}

func TestSetupWebcamAndGainChoices(t *testing.T) {
	rect := capture.Rect{Left: 0, Top: 0, Right: 800, Bottom: 600}
	cfg := DefaultConfig()
	s := newSetup(rect, cfg, SetupCallbacks{})
	if s.webcam.Enabled {
		t.Fatalf("webcam must be off by default")
	}

	s.webcam.Enabled = true
	s.webcam.Circle = false
	s.webcam.MirrorV = true
	s.webcamChanged = true
	s.sysGain = GainDBToLinear(6)
	s.sysGainChanged = true
	s.micGain = GainDBToLinear(-6)
	s.micGainChanged = true

	got := s.Chosen()
	if !got.Webcam.Enabled || got.Webcam.Circle || !got.Webcam.MirrorV {
		t.Fatalf("Chosen webcam = %+v", got.Webcam)
	}
	if math.Abs(LinearToGainDB(got.SystemGain)-6) > 0.1 {
		t.Fatalf("Chosen SystemGain = %v dB, want +6", LinearToGainDB(got.SystemGain))
	}
	if math.Abs(LinearToGainDB(got.MicGain)+6) > 0.1 {
		t.Fatalf("Chosen MicGain = %v dB, want -6", LinearToGainDB(got.MicGain))
	}
}
