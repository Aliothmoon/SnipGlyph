//go:build windows

package recorder

import (
	"image"
	"testing"
)

// The decoder never writes into the newest frame or one a reader still holds; with every
// slot taken it drops the frame instead.
func TestFrameRingSkipsHeldSlots(t *testing.T) {
	ws := &WebcamStream{}
	publish := func() *camSlot {
		s := ws.frames.free(ws.latest)
		if s != nil {
			s.img = image.NewNRGBA(image.Rect(0, 0, 2, 2))
			ws.latest = s
		}
		return s
	}
	a := publish()
	img, release := ws.AcquireFrame() // a reader holds frame a
	if img != a.img {
		t.Fatal("AcquireFrame did not return the newest frame")
	}
	b := publish()
	c := publish()
	if b == a || c == a || b == c || b == nil || c == nil {
		t.Fatalf("slots reused while held or newest: a=%p b=%p c=%p", a, b, c)
	}
	// a is held, c is newest: only b is free.
	if d := ws.frames.free(ws.latest); d != b {
		t.Fatalf("free slot = %p, want b %p", d, b)
	}
	_, releaseC := ws.AcquireFrame() // now c is held too
	ws.latest = b                    // and b is the newest
	if s := ws.frames.free(ws.latest); s != nil {
		t.Fatalf("got slot %p although all are held or newest", s)
	}
	release()
	release() // releasing twice must not free a slot someone else holds
	if s := ws.frames.free(ws.latest); s != a {
		t.Fatalf("after release the free slot = %p, want a %p", s, a)
	}
	releaseC()
	if a.readers.Load() != 0 || c.readers.Load() != 0 {
		t.Fatalf("reader counts after release: a=%d c=%d", a.readers.Load(), c.readers.Load())
	}
}
