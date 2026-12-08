//go:build windows

package host

import (
	"sync/atomic"
	"time"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/winapi"
)

// FrameClock is a demand-driven VSync pacer. It consumes 0% CPU when idle, and
// synchronizes animation frames to the Windows 11 compositor clock (60–240 Hz)
// or Windows 10 DwmFlush when active.
type FrameClock struct {
	wakeEvent windows.Handle
	active    atomic.Bool
	closed    atomic.Bool
	onTick    func()
	done      chan struct{}
}

// NewFrameClock creates and starts a background VSync wait loop. onTick is
// invoked from the clock goroutine whenever a VBlank arrives while active.
func NewFrameClock(onTick func()) (*FrameClock, error) {
	ev, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		return nil, err
	}
	c := &FrameClock{
		wakeEvent: ev,
		onTick:    onTick,
		done:      make(chan struct{}),
	}
	go c.run()
	return c, nil
}

// Request marks animations active and wakes the clock immediately if sleeping.
func (c *FrameClock) Request() {
	if c == nil || c.closed.Load() {
		return
	}
	if !c.active.Swap(true) {
		_ = windows.SetEvent(c.wakeEvent)
	}
}

// SetIdle pauses VSync waiting until the next Request call.
func (c *FrameClock) SetIdle() {
	if c == nil {
		return
	}
	c.active.Store(false)
}

func (c *FrameClock) Close() {
	if c == nil || c.closed.Swap(true) {
		return
	}
	c.active.Store(false)
	_ = windows.SetEvent(c.wakeEvent)
	<-c.done
	_ = windows.CloseHandle(c.wakeEvent)
}

func (c *FrameClock) run() {
	defer close(c.done)
	hasCompClock := com.HasCompositorClock()
	handles := []windows.Handle{c.wakeEvent}

	for !c.closed.Load() {
		if !c.active.Load() {
			_, _ = windows.WaitForSingleObject(c.wakeEvent, windows.INFINITE)
			continue
		}
		if hasCompClock {
			// Wait up to 33ms for the next DWM compositor clock vblank (or wake event).
			com.WaitForCompositorClock(handles, 33)
		} else {
			r1, _, _ := winapi.DwmFlush.Call()
			if int32(r1) < 0 {
				time.Sleep(16 * time.Millisecond)
			}
		}
		if c.closed.Load() {
			break
		}
		if c.active.Load() && c.onTick != nil {
			c.onTick()
		}
	}
}
