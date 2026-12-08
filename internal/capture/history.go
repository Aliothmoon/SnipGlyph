package capture

import (
	"sync"
	"time"
)

// DefaultMaxShotBytes bounds resident memory retained by GlobalHistory to 128 MiB
// (~16 full 1080p frames or 4 full 4K frames, down from up to 3.09 GiB unbounded).
const DefaultMaxShotBytes int64 = 128 << 20

// ShotRecord stores a completed capture frame and its screen bounds for `,`/`.` history replay.
type ShotRecord struct {
	Bounds    Rect
	Pix       []byte // BGRA top-down
	CreatedAt time.Time
}

// History holds bounded in-memory capture image history and selection-rect history.
type History struct {
	mu       sync.RWMutex
	maxShots int
	maxBytes int64
	curBytes int64
	maxRects int
	shots    []ShotRecord
	rects    []Rect
}

// GlobalHistory is the shared process-wide capture & selection-rect history.
var GlobalHistory = NewHistory(100, 100)

// NewHistory creates a capture history store with given count retention limits
// and the default 128 MiB pixel memory cap.
func NewHistory(maxShots, maxRects int) *History {
	return &History{
		maxShots: max(0, maxShots),
		maxBytes: DefaultMaxShotBytes,
		maxRects: max(0, maxRects),
	}
}

// SetLimits updates count retention limits and immediately evicts excess older entries.
func (h *History) SetLimits(maxShots, maxRects int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.maxShots = max(0, maxShots)
	h.maxRects = max(0, maxRects)
	h.trimShotsLocked()
	if len(h.rects) > h.maxRects {
		h.rects = append([]Rect(nil), h.rects[len(h.rects)-h.maxRects:]...)
	}
}

// SetByteLimit updates the maximum total pixel bytes retained across screenshot history
// (0 disables the byte cap, enforcing only maxShots) and immediately evicts oldest entries.
func (h *History) SetByteLimit(maxBytes int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.maxBytes = max(0, maxBytes)
	h.trimShotsLocked()
}

// ByteSize returns the current total pixel byte size held in screenshot history.
func (h *History) ByteSize() int64 {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.curBytes
}

func (h *History) trimShotsLocked() {
	if h.maxShots == 0 {
		clear(h.shots)
		h.shots = nil
		h.curBytes = 0
		return
	}
	drop := 0
	for len(h.shots)-drop > h.maxShots || (h.maxBytes > 0 && h.curBytes > h.maxBytes && drop < len(h.shots)) {
		h.curBytes -= int64(len(h.shots[drop].Pix))
		drop++
	}
	if h.curBytes < 0 {
		h.curBytes = 0
	}
	if drop > 0 {
		keep := len(h.shots) - drop
		copy(h.shots[:keep], h.shots[drop:])
		// Zero trailing ShotRecords so evicted pixel slices are never pinned by the backing array.
		clear(h.shots[keep:])
		h.shots = h.shots[:keep]
	}
}

// PushShot records a screenshot (deep-copying pix so callers can reuse buffers)
// and evicts oldest frames whenever either the count limit or total byte limit is exceeded.
func (h *History) PushShot(bounds Rect, pix []byte) {
	if bounds.Empty() || len(pix) == 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.maxShots <= 0 || (h.maxBytes > 0 && int64(len(pix)) > h.maxBytes) {
		return
	}
	cp := make([]byte, len(pix))
	copy(cp, pix)
	h.shots = append(h.shots, ShotRecord{Bounds: bounds, Pix: cp, CreatedAt: time.Now()})
	h.curBytes += int64(len(cp))
	h.trimShotsLocked()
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
		keep := h.maxRects
		drop := len(h.rects) - keep
		copy(h.rects[:keep], h.rects[drop:])
		h.rects = h.rects[:keep]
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

// ClearShots deletes all stored screenshot history records and releases pixel memory.
func (h *History) ClearShots() {
	h.mu.Lock()
	defer h.mu.Unlock()
	clear(h.shots)
	h.shots = nil
	h.curBytes = 0
}

// ClearRects deletes all stored selection-rectangle history records.
func (h *History) ClearRects() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rects = nil
}
