//go:build windows

package app

import (
	"testing"
	"time"
)

func TestLauncherResumeTTLAndClear(t *testing.T) {
	a := &App{
		launcherResume:   launcherResumeFileSearch,
		launcherResumeAt: time.Now().Add(-(launcherResumeTTL + time.Second)),
	}
	if a.resumeLauncherTarget() {
		t.Fatalf("expired launcher resume should return false")
	}
	if a.launcherResume != launcherResumeNone {
		t.Fatalf("expired launcher resume should be cleared, got %v", a.launcherResume)
	}

	// Missing target window should fail cleanly and clear stale resume marker.
	a.launcherResume = launcherResumeWorkspace
	a.launcherResumeAt = time.Now()
	if a.resumeLauncherTarget() {
		t.Fatalf("resume without workspace should return false")
	}
	if a.launcherResume != launcherResumeNone {
		t.Fatalf("consumed launcher resume should be cleared, got %v", a.launcherResume)
	}
}
