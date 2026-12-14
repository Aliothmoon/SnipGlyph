//go:build windows

package gfx

import (
	"testing"

	"SnipGlyph/internal/gfx/com"
)

func TestDirectWriteRTLReadingDirectionAndBiDiOrder(t *testing.T) {
	dev, err := NewDeviceLazy(true)
	if err != nil {
		t.Fatalf("NewDeviceLazy: %v", err)
	}
	defer dev.Close()

	ltrStyle := TextStyle{
		Family: "Segoe UI",
		Size:   14,
		Wrap:   true,
		Align:  AlignLeading,
		RTL:    false,
	}
	rtlStyle := ltrStyle
	rtlStyle.RTL = true

	tfLTR, err := dev.TextFormat(ltrStyle)
	if err != nil {
		t.Fatalf("TextFormat(LTR): %v", err)
	}
	tfRTL, err := dev.TextFormat(rtlStyle)
	if err != nil {
		t.Fatalf("TextFormat(RTL): %v", err)
	}
	if tfLTR == tfRTL {
		t.Fatal("expected distinct cached IDWriteTextFormat for LTR and RTL styles")
	}
	if got := tfLTR.GetReadingDirection(); got != com.DWRITE_READING_DIRECTION_LEFT_TO_RIGHT {
		t.Fatalf("LTR GetReadingDirection() = %d, want %d", got, com.DWRITE_READING_DIRECTION_LEFT_TO_RIGHT)
	}
	if got := tfRTL.GetReadingDirection(); got != com.DWRITE_READING_DIRECTION_RIGHT_TO_LEFT {
		t.Fatalf("RTL GetReadingDirection() = %d, want %d", got, com.DWRITE_READING_DIRECTION_RIGHT_TO_LEFT)
	}

	// Exact example from GitHub Issue #3: untranslated Latin nickname + Persian sentence.
	const sample = "GGGGGG یک آزمایش است"
	const maxW float32 = 420

	tlLTR, err := dev.CreateTextLayout(sample, ltrStyle, maxW, 200)
	if err != nil {
		t.Fatalf("CreateTextLayout(LTR): %v", err)
	}
	defer com.Release(&tlLTR)

	tlRTL, err := dev.CreateTextLayout(sample, rtlStyle, maxW, 200)
	if err != nil {
		t.Fatalf("CreateTextLayout(RTL): %v", err)
	}
	defer com.Release(&tlRTL)

	mLTR, err := tlLTR.GetMetrics()
	if err != nil {
		t.Fatalf("LTR GetMetrics: %v", err)
	}
	mRTL, err := tlRTL.GetMetrics()
	if err != nil {
		t.Fatalf("RTL GetMetrics: %v", err)
	}

	// LTR aligns near left edge (0); RTL leading edge aligns near right edge (maxW).
	if mLTR.Left > 4 {
		t.Fatalf("LTR Left = %.2f, want near 0", mLTR.Left)
	}
	if mRTL.Left < maxW*0.35 || mRTL.Left+mRTL.Width < maxW-8 {
		t.Fatalf("RTL text not right-aligned: Left=%.2f Width=%.2f maxW=%.2f", mRTL.Left, mRTL.Width, maxW)
	}

	// Position 0 is 'G' (Latin nickname); position 7 is 'ی' (first Persian letter).
	_, _, ltrG, err := tlLTR.HitTestTextPosition(0, false)
	if err != nil {
		t.Fatalf("LTR HitTestTextPosition(0): %v", err)
	}
	_, _, ltrFa, err := tlLTR.HitTestTextPosition(7, false)
	if err != nil {
		t.Fatalf("LTR HitTestTextPosition(7): %v", err)
	}
	if ltrG.Left >= ltrFa.Left {
		t.Fatalf("LTR expected 'G' (%.2f) left of Persian 'ی' (%.2f)", ltrG.Left, ltrFa.Left)
	}

	_, _, rtlG, err := tlRTL.HitTestTextPosition(0, false)
	if err != nil {
		t.Fatalf("RTL HitTestTextPosition(0): %v", err)
	}
	_, _, rtlFa, err := tlRTL.HitTestTextPosition(7, false)
	if err != nil {
		t.Fatalf("RTL HitTestTextPosition(7): %v", err)
	}
	if rtlG.Left <= rtlFa.Left {
		t.Fatalf("RTL expected 'G' (%.2f) to the RIGHT of Persian 'ی' (%.2f)", rtlG.Left, rtlFa.Left)
	}
}
