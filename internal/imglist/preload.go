//go:build windows

package imglist

import (
	"context"
	"os"
	"sync"

	"SnipGlyph/internal/imgcodec"
)

type cachedImg struct {
	key     string
	img     *imgcodec.DecodedImage
	bytes   int64
	lastUse uint64
}

// SpiralPreloader maintains a strictly memory-budgeted LRU cache of decoded images
// preloaded in spiral order (+1, -1, +2, -2, ...) around the active image, cancelling
// stale in-flight decodes immediately on rapid arrow-key navigation.
type SpiralPreloader struct {
	mu           sync.Mutex
	maxBytes     int64
	maxFileBytes int64
	curBytes     int64
	clock        uint64
	items        map[string]*cachedImg
	inFlight     map[string]bool

	gen    uint64
	cancel context.CancelFunc
}

func NewSpiralPreloader(maxMemoryMB int) *SpiralPreloader {
	if maxMemoryMB < 32 {
		maxMemoryMB = 256
	}
	if maxMemoryMB > 2048 {
		maxMemoryMB = 2048
	}
	return &SpiralPreloader{
		maxBytes:     int64(maxMemoryMB) << 20,
		maxFileBytes: 96 << 20, // skip eagerly preloading giant >96MB PSD/RAW files
		items:        make(map[string]*cachedImg, 16),
		inFlight:     make(map[string]bool, 8),
	}
}

func (p *SpiralPreloader) SetMaxMemoryMB(mb int) {
	if mb < 32 {
		mb = 32
	}
	if mb > 2048 {
		mb = 2048
	}
	p.mu.Lock()
	p.maxBytes = int64(mb) << 20
	p.evictLocked("")
	p.mu.Unlock()
}

func (p *SpiralPreloader) Get(key string) (*imgcodec.DecodedImage, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	it, ok := p.items[key]
	if !ok || it.img == nil {
		return nil, false
	}
	p.clock++
	it.lastUse = p.clock
	return it.img, true
}

func (p *SpiralPreloader) Put(key string, img *imgcodec.DecodedImage) {
	if key == "" || img == nil {
		return
	}
	sz := int64(len(img.PremulBGRA))
	if sz <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if old, ok := p.items[key]; ok {
		p.curBytes -= old.bytes
		delete(p.items, key)
	}
	// Never let a single massive image exceed our entire cache budget
	if sz > p.maxBytes {
		return
	}
	p.clock++
	p.items[key] = &cachedImg{key: key, img: img, bytes: sz, lastUse: p.clock}
	p.curBytes += sz
	p.evictLocked(key)
}

func (p *SpiralPreloader) Invalidate(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if old, ok := p.items[key]; ok {
		p.curBytes -= old.bytes
		delete(p.items, key)
	}
}

func (p *SpiralPreloader) Clear() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
	p.gen++
	clear(p.items)
	clear(p.inFlight)
	p.curBytes = 0
}

func (p *SpiralPreloader) Stats() (count int, bytes int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.items), p.curBytes
}

func (p *SpiralPreloader) evictLocked(protectKey string) {
	for p.curBytes > p.maxBytes && len(p.items) > 1 {
		var victimKey string
		var oldest uint64 = ^uint64(0)
		for k, it := range p.items {
			if k == protectKey {
				continue
			}
			if it.lastUse < oldest {
				oldest = it.lastUse
				victimKey = k
			}
		}
		if victimKey == "" {
			break
		}
		p.curBytes -= p.items[victimKey].bytes
		delete(p.items, victimKey)
	}
}

// GenerateSpiralOrder yields neighbor indexes around center: +1, -1, +2, -2, ...
// (or forward-only +1, +2, +3 when forwardOnly is true, e.g., Slideshow mode).
func GenerateSpiralOrder(center, total, radius int, forwardOnly bool) []int {
	if total <= 1 || radius <= 0 {
		return nil
	}
	seen := make(map[int]bool, radius*2+1)
	seen[center] = true
	out := make([]int, 0, radius*2)
	for step := 1; step <= radius; step++ {
		fwd := (center + step) % total
		if !seen[fwd] {
			seen[fwd] = true
			out = append(out, fwd)
		}
		if !forwardOnly {
			bwd := ((center - step) % total + total) % total
			if !seen[bwd] {
				seen[bwd] = true
				out = append(out, bwd)
			}
		}
	}
	return out
}

// ScheduleAround cancels stale preload jobs and pre-decodes neighbors around centerIdx within budget.
func (p *SpiralPreloader) ScheduleAround(col *Collection, centerIdx int, forwardOnly bool) {
	if p == nil || col == nil {
		return
	}
	entries, _ := col.Snapshot()
	if len(entries) <= 1 || centerIdx < 0 || centerIdx >= len(entries) {
		return
	}
	order := GenerateSpiralOrder(centerIdx, len(entries), 3, forwardOnly)
	if len(order) == 0 {
		return
	}

	p.mu.Lock()
	if p.cancel != nil {
		p.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	p.gen++
	gen := p.gen
	maxFile := p.maxFileBytes
	p.mu.Unlock()

	go func() {
		for _, idx := range order {
			if ctx.Err() != nil {
				return
			}
			ent := entries[idx]
			p.mu.Lock()
			if p.gen != gen {
				p.mu.Unlock()
				return
			}
			_, cached := p.items[ent.Key]
			busy := p.inFlight[ent.Key]
			if cached || busy {
				p.mu.Unlock()
				continue
			}
			// Guard against preloading huge files
			if ent.Path != "" {
				if fi, err := os.Stat(ent.Path); err == nil && fi.Size() > maxFile {
					p.mu.Unlock()
					continue
				}
			}
			p.inFlight[ent.Key] = true
			p.mu.Unlock()

			var img *imgcodec.DecodedImage
			var err error
			if ent.Path != "" {
				img, err = imgcodec.DecodeFile(ctx, ent.Path, imgcodec.DecodeOptions{FastPreview: true})
			} else if ent.Load != nil {
				if isAnimatedRaw(ctx, ent) {
					// Load gives one still frame of it. Cached, the viewer would show that
					// frame instead of playing the picture, so it loads it itself.
					p.mu.Lock()
					delete(p.inFlight, ent.Key)
					p.mu.Unlock()
					continue
				}
				img, err = ent.Load()
			}

			p.mu.Lock()
			delete(p.inFlight, ent.Key)
			valid := p.gen == gen && ctx.Err() == nil
			p.mu.Unlock()

			if err == nil && img != nil && valid {
				// Skip caching animated frames directly (handled by AnimPlayer) unless first frame is small
				p.Put(ent.Key, img)
			}
		}
	}()
}

// isAnimatedRaw reports whether an in-memory entry's original bytes are an animated picture.
func isAnimatedRaw(ctx context.Context, ent Entry) bool {
	if ent.LoadRaw == nil {
		return false
	}
	raw, err := ent.LoadRaw()
	if err != nil || len(raw) == 0 {
		return false
	}
	probe, err := imgcodec.ProbeBytes(ctx, raw, "")
	return err == nil && probe.Kind == imgcodec.MediaAnimated
}
