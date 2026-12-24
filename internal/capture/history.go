package capture

import (
	"bytes"
	"image"
	"sync"
	"time"

	"SnipGlyph/internal/native"
)

// DefaultMaxShotBytes caps the uncompressed pixel bytes GlobalHistory retains at 128 MiB
// (~16 full 1080p frames or 4 full 4K frames, down from up to 3.09 GiB unbounded).
// Frames are stored DEFLATE-compressed, so the resident cost is typically ~10x lower.
const DefaultMaxShotBytes int64 = 128 << 20

// ShotRecord stores a completed capture frame and its screen bounds for `,`/`.` history replay.
type ShotRecord struct {
	Bounds    Rect
	CreatedAt time.Time

	seq    uint64
	size   int         // bytes of the uncompressed pixels
	frame  image.NRGBA // without pixels once packed holds them
	packed []byte      // zlib
}

// Image returns the frame, to be treated as read-only, or nil if it cannot be decoded.
func (r ShotRecord) Image() *image.NRGBA {
	img := r.frame
	if img.Pix == nil {
		img.Pix = make([]byte, r.size)
		if err := native.ZlibUnpack(img.Pix, r.packed); err != nil {
			return nil
		}
	}
	return &img
}

// History holds bounded in-memory capture image history and selection-rect history.
type History struct {
	mu       sync.RWMutex
	maxShots int
	maxBytes int64
	curBytes int64 // uncompressed bytes, so retention does not depend on frame content
	maxRects int
	nextSeq  uint64
	shots    []ShotRecord
	rects    []Rect
	packing  sync.WaitGroup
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

// SetByteLimit updates the maximum total pixel bytes retained across screenshot history
// (0 disables the byte cap, enforcing only maxShots) and immediately evicts oldest entries.
func (h *History) SetByteLimit(maxBytes int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.maxBytes = max(0, maxBytes)
	h.trimShotsLocked()
}

// ByteSize returns the uncompressed pixel byte size of the frames in screenshot history.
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
		h.curBytes -= int64(h.shots[drop].size)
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

// PushShot records a screenshot, whose pixels must not change from here on, and evicts
// the oldest frames whenever either the count limit or total byte limit is exceeded.
func (h *History) PushShot(bounds Rect, img *image.NRGBA) {
	if bounds.Empty() || img == nil || len(img.Pix) == 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	size := len(img.Pix)
	if h.maxShots <= 0 || (h.maxBytes > 0 && int64(size) > h.maxBytes) {
		return
	}
	h.nextSeq++
	h.shots = append(h.shots, ShotRecord{Bounds: bounds, CreatedAt: time.Now(), seq: h.nextSeq, size: size, frame: *img})
	h.curBytes += int64(size)
	h.trimShotsLocked()
	h.packing.Add(1)
	go h.pack(h.nextSeq, img.Pix)
}

// pack compresses a frame and swaps it in for the pixels, unless the frame was evicted first.
func (h *History) pack(seq uint64, pix []byte) {
	defer h.packing.Done()
	packed, err := native.ZlibPack(make([]byte, native.ZlibBound(len(pix))), pix, 1)
	if err != nil {
		return
	}
	packed = bytes.Clone(packed) // drop the slack
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.shots {
		if h.shots[i].seq == seq {
			h.shots[i].packed = packed
			h.shots[i].frame.Pix = nil
			return
		}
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

// ClearRects deletes all stored selection-rectangle history records.
func (h *History) ClearRects() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rects = nil
}
