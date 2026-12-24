//go:build windows

package app

import (
	"bytes"
	"context"
	"testing"
	"time"
)

func TestWaitInFlightWebGIF(t *testing.T) {
	a := &App{}

	// 1. No active fetch -> unmatched.
	if gif, ok := a.waitInFlightWebGIF(context.Background(), 42); ok || gif != nil {
		t.Fatalf("expected (nil, false), got (%v, %v)", gif, ok)
	}

	// 2. Active fetch with different clipboard sequence -> unmatched.
	want := []byte("GIF89a-demo")
	active := &clipGIFInFlight{seq: 100, done: make(chan struct{})}
	a.clipGIFActive = active
	if gif, ok := a.waitInFlightWebGIF(context.Background(), 101); ok || gif != nil {
		t.Fatalf("mismatched seq: got (%v, %v), want (nil, false)", gif, ok)
	}

	// 3. Matching in-flight fetch resolves and hands back the GIF bytes.
	go func() {
		time.Sleep(25 * time.Millisecond)
		active.gif = want
		close(active.done)
	}()
	got, ok := a.waitInFlightWebGIF(context.Background(), 100)
	if !ok || !bytes.Equal(got, want) {
		t.Fatalf("matching in-flight wait = (%q, %v), want (%q, true)", got, ok, want)
	}

	// 4. Completed nil fetch returns (nil, true) immediately so callers skip redundant retries.
	failed := &clipGIFInFlight{seq: 200, done: make(chan struct{})}
	close(failed.done)
	a.clipGIFActive = failed
	got2, ok2 := a.waitInFlightWebGIF(context.Background(), 200)
	if !ok2 || got2 != nil {
		t.Fatalf("completed nil fetch = (%v, %v), want (nil, true)", got2, ok2)
	}

	// 5. Canceled context returns (nil, true) promptly without hanging.
	slow := &clipGIFInFlight{seq: 300, done: make(chan struct{})}
	a.clipGIFActive = slow
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	got3, ok3 := a.waitInFlightWebGIF(ctx, 300)
	if !ok3 || got3 != nil {
		t.Fatalf("canceled wait = (%v, %v), want (nil, true)", got3, ok3)
	}
}
