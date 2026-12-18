//go:build windows

package imglist

import (
	"container/heap"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"sync"
	"testing"
	"time"

	"SnipGlyph/internal/imgcodec"
)

func solidThumb(w, h int) *imgcodec.DecodedImage {
	pix := make([]byte, w*h*4)
	for i := 3; i < len(pix); i += 4 {
		pix[i] = 255
	}
	return &imgcodec.DecodedImage{Width: w, Height: h, Stride: w * 4, PremulBGRA: pix, Meta: imgcodec.Meta{Width: w, Height: h}}
}

func memEntry(key string, load func() (*imgcodec.DecodedImage, error)) Entry {
	return Entry{Key: key, Load: load}
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (tc *ThumbCache) pendingCount() int {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return len(tc.pending)
}

// The newest round goes first, nearest first within it, and prefetches after
// everything on screen.
func TestThumbQueueOrder(t *testing.T) {
	var q thumbQueue
	push := func(key string, round uint64, rank int) {
		heap.Push(&q, &thumbJob{ent: Entry{Key: key}, round: round, rank: rank})
	}
	push("older round", 1, 0)
	push("prefetch", 2, prefetchRank+1)
	push("far", 2, 5)
	push("prefetch nearer", 2, prefetchRank)
	push("near", 2, 1)
	push("focus", 2, 0)
	want := []string{"focus", "near", "far", "prefetch nearer", "prefetch", "older round"}
	for i, w := range want {
		j := heap.Pop(&q).(*thumbJob)
		if j.ent.Key != w {
			t.Fatalf("pop %d = %q, want %q", i, j.ent.Key, w)
		}
		if j.heapIdx != -1 {
			t.Fatalf("popped job keeps heap index %d", j.heapIdx)
		}
	}
}

// A queued thumbnail nobody asks for again in the next round (it scrolled out of
// view) is dropped, not decoded.
func TestThumbCacheDropsJobsNotAskedForAgain(t *testing.T) {
	tc := NewThumbCache(64, 64)
	defer tc.Close()
	gate := make(chan struct{})
	started := make(chan string, 64)
	ent := func(k string) Entry {
		return memEntry(k, func() (*imgcodec.DecodedImage, error) {
			started <- k
			<-gate
			return solidThumb(4, 4), nil
		})
	}
	workers := thumbWorkerCount()
	n := workers + 3
	key := func(i int) string { return fmt.Sprintf("k%02d", i) }

	tc.BeginRound()
	for i := range n {
		tc.GetOrRequest(nil, ent(key(i)), i, nil)
	}
	busy := map[string]bool{}
	for range workers {
		busy[<-started] = true
	}
	// Every worker is now held in Load and the rest are queued.
	var queued []string
	for i := range n {
		if !busy[key(i)] {
			queued = append(queued, key(i))
		}
	}
	if len(queued) != 3 {
		t.Fatalf("%d queued, want 3", len(queued))
	}

	tc.BeginRound()
	keep := queued[2]
	tc.GetOrRequest(nil, ent(keep), 0, nil)
	close(gate)

	waitUntil(t, "the job asked for again", func() bool { return tc.Ready(keep) })
	waitUntil(t, "the queue to empty", func() bool { return tc.pendingCount() == 0 })
	for _, k := range queued[:2] {
		if tc.Ready(k) {
			t.Errorf("%s was decoded though no round after the first asked for it", k)
		}
	}
	close(started)
	for k := range started {
		if k != keep {
			t.Errorf("%s started decoding after it went stale", k)
		}
	}
	for k := range busy {
		if !tc.Ready(k) {
			t.Errorf("%s, decoding when the round changed, was thrown away", k)
		}
	}
}

// Prefetches stop once a round has asked for three quarters of the cache, so they
// never evict thumbnails still on screen.
func TestThumbCachePrefetchStopsAtBudget(t *testing.T) {
	tc := NewThumbCache(64, 40)
	defer tc.Close()
	load := func() (*imgcodec.DecodedImage, error) { return solidThumb(4, 4), nil }
	tc.BeginRound()
	for i := range 10 {
		tc.GetOrRequest(nil, memEntry(fmt.Sprintf("v%d", i), load), i, nil)
	}
	n := 0
	for i := range 100 {
		if !tc.Prefetch(memEntry(fmt.Sprintf("p%d", i), load), i+1) {
			break
		}
		n++
	}
	if want := 40*3/4 - 10; n != want {
		t.Fatalf("prefetched %d, want %d", n, want)
	}
	// The budget is per round.
	tc.BeginRound()
	if !tc.Prefetch(memEntry("next round", load), 1) {
		t.Fatal("a new round refused its first prefetch")
	}
}

// Invalidating a thumbnail while it decodes throws the (stale) result away.
func TestThumbCacheInvalidateDropsDecodeUnderWay(t *testing.T) {
	tc := NewThumbCache(64, 64)
	defer tc.Close()
	gate := make(chan struct{})
	started := make(chan struct{})
	var returned sync.WaitGroup
	returned.Add(1)
	tc.BeginRound()
	tc.GetOrRequest(nil, memEntry("k", func() (*imgcodec.DecodedImage, error) {
		defer returned.Done()
		close(started)
		<-gate
		return solidThumb(4, 4), nil
	}), 0, nil)
	<-started
	tc.Invalidate("k")
	close(gate)
	returned.Wait()
	time.Sleep(100 * time.Millisecond)
	if tc.Ready("k") {
		t.Fatal("the decode under way when the thumbnail was invalidated was kept")
	}
}

// Thumbnails come out upright: the filmstrip and grid draw them as they are.
func TestThumbsAreUpright(t *testing.T) {
	src := solidThumb(2, 1)
	src.PremulBGRA[2] = 255 // left pixel red
	src.PremulBGRA[4] = 255 // right pixel blue
	src.Meta.Orientation = 6
	src.Meta.Format = "JPEG"

	up := uprightThumb(src)
	if up.Width != 1 || up.Height != 2 {
		t.Fatalf("rotated to %dx%d, want 1x2", up.Width, up.Height)
	}
	if up.Meta.Orientation != 1 || up.Meta.Format != "JPEG" {
		t.Fatalf("meta = %+v, want orientation 1 and the rest kept", up.Meta)
	}
	if r, b := up.PremulBGRA[2], up.PremulBGRA[up.Stride]; r != 255 || b != 255 {
		t.Fatalf("top red=%d, bottom blue=%d: want the left pixel on top (90° clockwise)", r, b)
	}

	// Through the cache, from an in-memory image too.
	tc := NewThumbCache(64, 64)
	defer tc.Close()
	tc.BeginRound()
	tc.GetOrRequest(nil, memEntry("rot", func() (*imgcodec.DecodedImage, error) {
		d := solidThumb(300, 100)
		d.Meta.Orientation = 8
		return d, nil
	}), 0, nil)
	waitUntil(t, "the thumbnail", func() bool { return tc.Ready("rot") })
	tc.mu.Lock()
	img := tc.items["rot"].img
	tc.mu.Unlock()
	if img.Width > img.Height || max(img.Width, img.Height) > 64 {
		t.Fatalf("cached %dx%d, want portrait and at most 64", img.Width, img.Height)
	}
}

// The SIIGBF flags must be the SDK's values: SIIGBF_INCACHEONLY written as 0x40
// (SIIGBF_WIDETHUMBNAILS) once made Windows build every thumbnail one at a time.
func TestShellFlagsMatchSDK(t *testing.T) {
	const header = `C:\Program Files (x86)\Windows Kits\10\Include\10.0.26100.0\um\ShObjIdl_core.h`
	src, err := os.ReadFile(header)
	if err != nil {
		t.Skipf("Windows SDK header not found: %v", err)
	}
	m := regexp.MustCompile(`SIIGBF_THUMBNAILONLY\s*=\s*(0x[0-9a-fA-F]+)`).FindSubmatch(src)
	if m == nil {
		t.Fatal("SIIGBF_THUMBNAILONLY not found in the header")
	}
	v, err := strconv.ParseUint(string(m[1]), 0, 32)
	if err != nil {
		t.Fatal(err)
	}
	if v != siigbfThumbnailOnly {
		t.Fatalf("siigbfThumbnailOnly = %#x, SDK says %#x", siigbfThumbnailOnly, v)
	}
}
