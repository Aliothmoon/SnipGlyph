//go:build windows

package recorder

import "testing"

func TestProbeHardwareH264Encoders(t *testing.T) {
	n, err := probeHardwareH264Encoders()
	if err != nil {
		t.Fatalf("probeHardwareH264Encoders failed: %v", err)
	}
	t.Logf("detected %d hardware H.264 MFT encoder(s)", n)
	err = TestHardwareAccel()
	if n == 0 && err == nil {
		t.Fatalf("TestHardwareAccel succeeded with 0 hardware encoders (software fallback false positive)")
	}
	t.Logf("TestHardwareAccel result: %v", err)
}
