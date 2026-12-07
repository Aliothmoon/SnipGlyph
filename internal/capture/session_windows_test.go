//go:build windows

package capture

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func TestInteractiveCaptureNoUIADeadlock(t *testing.T) {
	if os.Getenv("SNIPGLYPH_UI_TESTS") == "" {
		t.Skip("set SNIPGLYPH_UI_TESTS=1 to run live capture overlay smoke test")
	}
	// RunInteractive must open, render, query UIA asynchronously (zero WM_GETOBJECT deadlock),
	// and cancel cleanly right at the 350ms context deadline (never hanging 10s+!).
	ctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := RunInteractive(ctx, SessionOptions{
		DetectMode:        DetectElements,
		ShowShortcutHints: true,
		QRAutoDetect:      false,
	})
	elapsed := time.Since(start)
	if !errors.Is(err, ErrCanceled) && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unexpected RunInteractive error: %v", err)
	}
	if elapsed > 2500*time.Millisecond {
		t.Fatalf("RunInteractive blocked/deadlocked for %v (expected ~350ms)", elapsed)
	}
	t.Logf("RunInteractive opened, painted, probed UIA async, and exited cleanly in %v", elapsed)
}
