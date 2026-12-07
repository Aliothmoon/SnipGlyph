package capture

import (
	"sync"
	"time"
)

// ShotRecord stores a completed capture frame and its screen bounds for `,`/`.` history replay.
type ShotRecord struct {
	Bounds    Rect
	Pix       []byte // BGRA top-down
	CreatedAt time.Time
}

// History holds bounded in-memory capture image history and selection-rect history
//.
type History struct {
	mu       sync.RWMutex
	maxShots int
	maxRects int
	shots    []ShotRecord
	rects    []Rect
}

// GlobalHistory is the shared process-wide capture & selection-rect history.
var GlobalHistory = NewHistory(100, 100)

// NewHistory creates a capture history store with given retention limits.
func NewHistory(maxShots, maxRects int) *History {
	return &History{
		maxShots: max(0, maxShots),
		maxRects: max(0, maxRects),
	}
}

// SetLimits updates retention limits and immediately trims excess older entries.
func (h *History) SetLimits(maxShots, maxRects int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.maxShots = max(0, maxShots)
	h.maxRects = max(0, maxRects)
	if len(h.shots) > h.maxShots {
		h.shots = append([]ShotRecord(nil), h.shots[len(h.shots)-h.maxShots:]...)
	}
	if len(h.rects) > h.maxRects {
		h.rects = append([]Rect(nil), h.rects[len(h.rects)-h.maxRects:]...)
	}
}

// PushShot records a screenshot (deep-copying pix so callers can reuse buffers).
func (h *History) PushShot(bounds Rect, pix []byte) {
	if bounds.Empty() || len(pix) == 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.maxShots <= 0 {
		return
	}
	cp := make([]byte, len(pix))
	copy(cp, pix)
	h.shots = append(h.shots, ShotRecord{Bounds: bounds, Pix: cp, CreatedAt: time.Now()})
	if len(h.shots) > h.maxShots {
		h.shots = h.shots[len(h.shots)-h.maxShots:]
	}
}

// PushRect records a finalized selection rectangle (deduping consecutive duplicates).
func (h *History) PushRect(r Rect) {
	if r.Empty() {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.maxRects <= 0 {
		return
	}
	if n := len(h.rects); n > 0 && h.rects[n-1] == r {
		return
	}
	h.rects = append(h.rects, r)
	if len(h.rects) > h.maxRects {
		h.rects = h.rects[len(h.rects)-h.maxRects:]
	}
}

// LastRect returns the most recent selection rectangle if any.
func (h *History) LastRect() (Rect, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if len(h.rects) == 0 {
		return Rect{}, false
	}
	return h.rects[len(h.rects)-1], true
}

// Rects returns a snapshot slice of stored selection rects (oldest -> newest).
func (h *History) Rects() []Rect {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]Rect, len(h.rects))
	copy(out, h.rects)
	return out
}

// Shots returns a snapshot slice of stored screenshot records (oldest -> newest).
func (h *History) Shots() []ShotRecord {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]ShotRecord, len(h.shots))
	copy(out, h.shots)
	return out
}

// ClearShots deletes all stored screenshot history records.
func (h *History) ClearShots() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.shots = nil
}

// ClearRects deletes all stored selection-rectangle history records.
func (h *History) ClearRects() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rects = nil
}
