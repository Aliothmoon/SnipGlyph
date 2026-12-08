//go:build windows

package capture

import (
	"context"
	"errors"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

var (
	// ErrCanceled means the user dismissed the overlay (Esc, right click,
	// switching away) or the context was cancelled.
	ErrCanceled = errors.New("capture canceled")
	// ErrBusy means another selection is already on screen.
	ErrBusy = errors.New("capture already in progress")
)

// Shot is the selected region.
type Shot struct {
	Bounds Rect   // in screen coordinates (physical pixels)
	Pix    []byte // BGRA, top-down, Bounds.Dx()*Bounds.Dy()*4 bytes
}

var busy sync.Mutex

// Select freezes the screen and blocks until the user picks a region or
// cancels. Consolidated onto RunInteractive(SelectOnly: true) so OCR,
// Translate, LongShot, and Screen Recorder share the unified single-path
// Direct2D/UIA/HiDPI selection engine.
func Select(ctx context.Context) (Shot, error) {
	res, err := RunInteractive(ctx, SessionOptions{
		SelectOnly: true,
		DetectMode: DetectElements,
	})
	if err != nil {
		return Shot{}, err
	}
	return Shot{
		Bounds: res.Bounds,
		Pix:    res.Pix,
	}, nil
}

var (
	user32                           = windows.NewLazySystemDLL("user32.dll")
	procSetThreadDpiAwarenessContext = user32.NewProc("SetThreadDpiAwarenessContext")
	procTranslateMessage             = user32.NewProc("TranslateMessage")
	procSetTimer                     = user32.NewProc("SetTimer")
	procKillTimer                    = user32.NewProc("KillTimer")
)

const (
	dpiAwarenessPerMonitorV2 = ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 (-4)
	clickSlop                = 3           // px the mouse may move and still count as a click
	animTimerID              = 1
	snapGlideDur             = 85 * time.Millisecond
)

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
