//go:build windows

package imgview

import (
	"errors"
	"sync"
	"time"

	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/imgcodec"
)

const (
	animRingSize = 4
	animKeepMax  = 32 << 20 // bytes: an animation whose frames fit is decoded only once
)

// AnimPlayer drives streaming GPU playback for GIF, animated WebP, APNG, and JXL.
// Frames are pre-decoded off the UI thread into a bounded 4-frame ring buffer and uploaded into
// a single persistent ID2D1Bitmap1 via CopyFromMemory.
type AnimPlayer struct {
	mu         sync.Mutex
	stream     imgcodec.AnimStream
	width      int
	height     int
	frameCount int
	format     string
	playing    bool
	speed      float64
	curFrame   imgcodec.AnimFrame
	hasFrame   bool
	nextDue    time.Time
	wake       *time.Timer

	next int                  // the frame to decode next; the decoding goroutine's, like kept
	kept []imgcodec.AnimFrame // the frames decoded so far, or nil for an animation past animKeepMax

	queue       chan imgcodec.AnimFrame
	stopCh      chan struct{}
	seekWakeCh  chan struct{}
	pendingSeek int // -1 when none; guarded by mu so rapid drags coalesce losslessly
	onReady     func()
	wg          sync.WaitGroup
	closed      bool

	gpuBmp   *com.ID2D1Bitmap1
	gpuEpoch uint64
	gpuDirty bool
}

// NewAnimPlayer wraps a streaming AnimStream and starts prefetching frames off-thread.
func NewAnimPlayer(stream imgcodec.AnimStream) *AnimPlayer {
	p := &AnimPlayer{
		stream:      stream,
		width:       stream.Width(),
		height:      stream.Height(),
		frameCount:  stream.FrameCount(),
		format:      stream.Format(),
		playing:     stream.FrameCount() > 1,
		speed:       1.0,
		queue:       make(chan imgcodec.AnimFrame, animRingSize),
		stopCh:      make(chan struct{}),
		seekWakeCh:  make(chan struct{}, 1),
		pendingSeek: -1,
	}
	if (p.width*p.height*4+64)*p.frameCount <= animKeepMax {
		p.kept = make([]imgcodec.AnimFrame, p.frameCount)
	}
	// Synchronously pull frame 0 so first paint has pixels immediately.
	if f, err := p.decode(0); err == nil {
		p.curFrame = f
		p.hasFrame = true
		p.gpuDirty = true
		p.nextDue = time.Now().Add(p.scaledDelay(f.Delay))
	}
	if p.frameCount > 1 {
		p.wg.Go(p.decodeLoop)
	}
	return p
}

// decode returns frame idx, or the first one when idx cannot be decoded.
func (p *AnimPlayer) decode(idx int) (imgcodec.AnimFrame, error) {
	if idx < len(p.kept) && len(p.kept[idx].BGRA) > 0 {
		p.next = (idx + 1) % p.frameCount
		return p.kept[idx], nil
	}
	f, err := p.stream.Seek(idx)
	if err != nil {
		return f, err
	}
	if len(f.BGRA) == 0 {
		return f, errors.New("empty animation frame")
	}
	p.next = (f.Index + 1) % max(1, p.frameCount)
	if f.Index < len(p.kept) {
		p.kept[f.Index] = f
	}
	return f, nil
}

// SetOnFrameReady registers a callback fired when the window has a new frame to draw.
func (p *AnimPlayer) SetOnFrameReady(fn func()) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.onReady = fn
	p.mu.Unlock()
}

func (p *AnimPlayer) takePendingSeek() (int, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pendingSeek < 0 {
		return -1, false
	}
	idx := p.pendingSeek
	p.pendingSeek = -1
	return idx, true
}

func (p *AnimPlayer) decodeLoop() {
	for {
		// Prioritize pending coalesced seek requests before decoding sequential frames.
		select {
		case <-p.stopCh:
			return
		default:
		}
		if idx, ok := p.takePendingSeek(); ok {
			// Drain stale buffered frames
			for len(p.queue) > 0 {
				select {
				case <-p.queue:
				default:
				}
			}
			if f, err := p.decode(idx); err == nil {
				p.mu.Lock()
				p.curFrame = f
				p.hasFrame = true
				p.gpuDirty = true
				p.nextDue = time.Now().Add(p.scaledDelay(f.Delay))
				cb := p.onReady
				p.mu.Unlock()
				if cb != nil {
					cb()
				}
			}
			continue
		}

		// Prefetch next frame and enqueue (interruptible by stop or seek)
		f, err := p.decode(p.next)
		if err != nil {
			select {
			case <-p.stopCh:
				return
			case <-p.seekWakeCh:
				continue
			case <-time.After(50 * time.Millisecond):
				continue
			}
		}
		select {
		case p.queue <- f:
		case <-p.seekWakeCh:
		case <-p.stopCh:
			return
		}
	}
}

func (p *AnimPlayer) scaledDelay(d time.Duration) time.Duration {
	if d <= 0 {
		d = 100 * time.Millisecond
	}
	sp := p.speed
	if sp <= 0.05 {
		sp = 1.0
	}
	out := time.Duration(float64(d) / sp)
	if out < 8*time.Millisecond {
		out = 8 * time.Millisecond
	}
	if out > 10*time.Second {
		out = 10 * time.Second
	}
	return out
}

// Advance takes the next frame when it is due, and calls the ready callback when the one after is.
func (p *AnimPlayer) Advance(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || !p.playing {
		return
	}
	if p.nextDue.IsZero() {
		p.nextDue = now.Add(p.scaledDelay(p.curFrame.Delay))
	}
	if !now.Before(p.nextDue) {
		select {
		case f := <-p.queue:
			p.curFrame = f
			p.hasFrame = true
			p.gpuDirty = true
			// Drift-compensated schedule (clamped so tab/sleep pauses never fast-forward wildly)
			step := p.scaledDelay(f.Delay)
			next := p.nextDue.Add(step)
			if now.Sub(next) > 250*time.Millisecond {
				next = now.Add(step)
			}
			p.nextDue = next
		default: // the decoder is behind
		}
	}
	wait := max(p.nextDue.Sub(now), 4*time.Millisecond)
	if p.wake == nil {
		p.wake = time.AfterFunc(wait, p.frameDue)
	} else {
		p.wake.Reset(wait)
	}
}

func (p *AnimPlayer) frameDue() {
	p.mu.Lock()
	cb := p.onReady
	if p.closed || !p.playing {
		cb = nil
	}
	p.mu.Unlock()
	if cb != nil {
		cb()
	}
}

// Upload ensures the single persistent ID2D1Bitmap1 matches the current frame and GPU epoch.
func (p *AnimPlayer) Upload(surf *gfx.Surface) *com.ID2D1Bitmap1 {
	if p == nil || surf == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.hasFrame || len(p.curFrame.BGRA) == 0 {
		return nil
	}
	ep := surf.Device().Epoch()
	if p.gpuBmp != nil && p.gpuEpoch != ep {
		com.Release(&p.gpuBmp)
		p.gpuDirty = true
	}
	if p.gpuDirty || p.gpuBmp == nil {
		_ = surf.UpdateBitmapFromPremulBGRA(&p.gpuBmp, p.curFrame.Width, p.curFrame.Height, p.curFrame.Width*4, p.curFrame.BGRA)
		p.gpuEpoch = ep
		p.gpuDirty = false
	}
	return p.gpuBmp
}

// ReleaseGPU eagerly releases the persistent GPU bitmap while preserving CPU
// animation playback state so the next Upload restores it seamlessly.
func (p *AnimPlayer) ReleaseGPU() {
	if p == nil {
		return
	}
	p.mu.Lock()
	com.Release(&p.gpuBmp)
	p.gpuEpoch = 0
	p.gpuDirty = true
	p.mu.Unlock()
}

func (p *AnimPlayer) Playing() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.playing
}

func (p *AnimPlayer) TogglePlay() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.playing = !p.playing && p.frameCount > 1
	if p.playing {
		p.nextDue = time.Now().Add(p.scaledDelay(p.curFrame.Delay))
	}
	return p.playing
}

func (p *AnimPlayer) SetPlaying(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.playing = on && p.frameCount > 1
	if p.playing {
		p.nextDue = time.Now().Add(p.scaledDelay(p.curFrame.Delay))
	}
}

func (p *AnimPlayer) Speed() float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.speed
}

func (p *AnimPlayer) SetSpeed(sp float64) {
	if sp < 0.1 {
		sp = 0.1
	}
	if sp > 8.0 {
		sp = 8.0
	}
	p.mu.Lock()
	p.speed = sp
	p.mu.Unlock()
}

func (p *AnimPlayer) CycleSpeed() float64 {
	steps := []float64{0.25, 0.5, 1.0, 1.5, 2.0, 4.0}
	cur := p.Speed()
	for _, s := range steps {
		if s > cur+0.05 {
			p.SetSpeed(s)
			return s
		}
	}
	p.SetSpeed(steps[0])
	return steps[0]
}

func (p *AnimPlayer) FrameIndex() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.curFrame.Index
}

func (p *AnimPlayer) FrameCount() int {
	if p == nil {
		return 0
	}
	return p.frameCount
}

func (p *AnimPlayer) Width() int {
	if p == nil {
		return 0
	}
	return p.width
}

func (p *AnimPlayer) Height() int {
	if p == nil {
		return 0
	}
	return p.height
}

// Seek jumps directly to frame index idx (clamped to [0, FrameCount-1]) without changing play/pause state.
// Rapid consecutive calls (e.g. timeline dragging) coalesce cleanly so the decode worker always jumps to the latest frame.
func (p *AnimPlayer) Seek(idx int) {
	if p == nil {
		return
	}
	n := p.frameCount
	if n <= 1 {
		return
	}
	if idx < 0 {
		idx = 0
	} else if idx >= n {
		idx = n - 1
	}
	p.mu.Lock()
	p.pendingSeek = idx
	p.mu.Unlock()
	select {
	case p.seekWakeCh <- struct{}{}:
	default:
	}
}

// Step pauses playback and seeks forward or backward by delta frames.
func (p *AnimPlayer) Step(delta int) {
	if p == nil {
		return
	}
	n := p.frameCount
	if n <= 1 {
		return
	}
	p.mu.Lock()
	p.playing = false
	base := p.curFrame.Index
	if p.pendingSeek >= 0 {
		base = p.pendingSeek
	}
	target := ((base+delta)%n + n) % n
	p.pendingSeek = target
	p.mu.Unlock()
	select {
	case p.seekWakeCh <- struct{}{}:
	default:
	}
}

// CurrentDecoded returns a DecodedImage snapshot of the currently displayed frame (for pixel inspector / export).
func (p *AnimPlayer) CurrentDecoded() *imgcodec.DecodedImage {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.hasFrame || len(p.curFrame.BGRA) == 0 {
		return nil
	}
	cp := make([]byte, len(p.curFrame.BGRA))
	copy(cp, p.curFrame.BGRA)
	return &imgcodec.DecodedImage{
		Width:      p.curFrame.Width,
		Height:     p.curFrame.Height,
		Stride:     p.curFrame.Width * 4,
		PremulBGRA: cp,
		Meta: imgcodec.Meta{
			Width:       p.curFrame.Width,
			Height:      p.curFrame.Height,
			Kind:        imgcodec.MediaAnimated,
			FrameCount:  p.frameCount,
			Orientation: 1,
			Format:      p.format,
			HasAlpha:    true,
		},
	}
}

// Close stops the decode goroutine and releases both the stream and GPU bitmap.
func (p *AnimPlayer) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	close(p.stopCh)
	if p.wake != nil {
		p.wake.Stop()
	}
	p.mu.Unlock()

	p.wg.Wait()
	p.mu.Lock()
	st := p.stream
	p.stream = nil
	p.mu.Unlock()
	if st != nil {
		st.Close()
	}
	com.Release(&p.gpuBmp)
}
