//go:build windows

package floatball

import (
	"testing"
	"time"
)

func TestMonitorExitsOnHideAndRestartsOnReShow(t *testing.T) {
	c := NewController(DefaultConfig(), Callbacks{})
	defer close(c.stopCh)

	c.mu.Lock()
	c.shown = true
	c.ensureMonitorLocked()
	running1 := c.monitorRunning
	c.mu.Unlock()
	if !running1 {
		t.Fatalf("expected monitorRunning=true on initial show")
	}

	// Simulate Hide(): c.shown becomes false and monitor exits cleanly on next tick (since c.win == nil).
	c.mu.Lock()
	c.shown = false
	c.mu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		r := c.monitorRunning
		c.mu.Unlock()
		if !r {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	c.mu.Lock()
	if c.monitorRunning {
		c.mu.Unlock()
		t.Fatalf("expected idleMonitorLoop to exit when hidden")
	}
	// Simulate re-show on existing window branch: ensureMonitorLocked MUST restart idleMonitorLoop.
	c.shown = true
	c.ensureMonitorLocked()
	restarted := c.monitorRunning
	c.mu.Unlock()
	if !restarted {
		t.Fatalf("expected ensureMonitorLocked to restart idleMonitorLoop on re-show")
	}
}
