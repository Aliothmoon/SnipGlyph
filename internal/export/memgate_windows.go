//go:build windows

package export

import (
	"sync"
	"unsafe"

	"SnipGlyph/internal/winapi"
)

const (
	// recodeBytesPerPixel is roughly what decoding and re-encoding one pixel needs at its peak.
	recodeBytesPerPixel = 24
	unknownPixels       = 24_000_000
	minRecodeBudget     = 512 << 20
)

// memGate keeps the images being recoded at the same time within a byte budget.
type memGate struct {
	mu    sync.Mutex
	freed sync.Cond
	total int64
	free  int64
}

func newMemGate(total int64) *memGate {
	g := &memGate{total: total, free: total}
	g.freed.L = &g.mu
	return g
}

// enter waits for n free bytes and returns a function giving them back; an image over the budget runs alone.
func (g *memGate) enter(n int64) (leave func()) {
	n = min(n, g.total)
	g.mu.Lock()
	defer g.mu.Unlock()
	for g.free < n {
		g.freed.Wait()
	}
	g.free -= n
	return func() {
		g.mu.Lock()
		g.free += n
		g.mu.Unlock()
		g.freed.Broadcast()
	}
}

// recodeBudget is half of the physical memory that is free now.
func recodeBudget() int64 {
	var st struct {
		length, load                                      uint32
		totalPhys, availPhys                              uint64
		totalPage, availPage, totalVirt, availVirt, avExt uint64
	}
	st.length = uint32(unsafe.Sizeof(st))
	winapi.GlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&st)))
	return max(minRecodeBudget, int64(st.availPhys/2))
}
