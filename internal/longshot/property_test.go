package longshot

import (
	"math/rand/v2"
	"testing"
)

// TestPropertyLongshotInvariants covers commit 98b721e (longshot data-loss prevention)
// and Counterexamples #3 & #4 (TrimHead + AutoTrim canvas wipe, TrimTail viewportPos bounds),
// plus hint-first O(1) velocity matching accuracy in both vertical and horizontal modes.
func TestPropertyLongshotInvariants(t *testing.T) {
	for _, dir := range []Direction{DirVertical, DirHorizontal} {
		horiz := dir == DirHorizontal
		vpW, vpH, step, nFrames := 200, 160, 50, 12
		totalW, totalH := vpW, vpH+step*nFrames+80
		if horiz {
			totalW, totalH = vpW+step*nFrames+80, vpH
		}
		frames := makeScrollFrames(totalW, totalH, vpW, vpH, step, nFrames, horiz)

		// Counterexample #3 explicit regression: TrimHead + reverse scroll with AutoTrim MUST preserve logicalLen >= 16!
		cfg := DefaultConfig()
		cfg.Direction = dir
		cfg.AutoTrim = true
		st := NewStitcher(cfg)
		for i := 0; i < 6; i++ {
			res := st.Feed(frames[i])
			if !res.Matched {
				t.Fatalf("dir=%v frame %d failed to match", dir, i)
			}
		}
		// Aggressively trim head leaving 60 px, then scroll back toward frame 0.
		w0, h0 := st.Dimensions()
		origLen := h0
		if horiz {
			origLen = w0
		}
		if !st.TrimHead(origLen - 60) {
			t.Fatalf("dir=%v TrimHead failed", dir)
		}
		for i := 5; i >= 0; i-- {
			_ = st.Feed(frames[i])
			dw, dh := st.Dimensions()
			curLen := dh
			if horiz {
				curLen = dw
			}
			if curLen < 16 {
				t.Fatalf("Counterexample #3 regression (dir=%v, i=%d): logicalLen=%d < 16", dir, i, curLen)
			}
			img, err := st.ExportImage()
			if err != nil || img == nil {
				t.Fatalf("Counterexample #3 regression (dir=%v, i=%d): ExportImage failed: %v", dir, i, err)
			}
		}
		_ = st.Close()

		// Randomized 100-step state machine: forward/backward Feed, TrimHead, TrimTail, ExportImage.
		rng := rand.New(rand.NewPCG(20261208, uint64(11+dir)))
		st2 := NewStitcher(cfg)
		idx := 0
		st2.Feed(frames[idx])
		for op := 0; op < 100; op++ {
			switch rng.IntN(5) {
			case 0, 1:
				if idx+1 < len(frames) {
					idx++
				}
				st2.Feed(frames[idx])
			case 2:
				if idx > 0 {
					idx--
				}
				st2.Feed(frames[idx])
			case 3:
				st2.TrimHead(1 + rng.IntN(40))
			case 4:
				st2.TrimTail(1 + rng.IntN(40))
			}

			// Invariants MUST hold after every operation!
			st2.mu.Lock()
			raw := st2.rawTotalLenLocked()
			logical := st2.logicalLenLocked()
			ht := st2.headTrim
			vp := st2.viewportPos
			vlen := st2.viewportLen
			st2.mu.Unlock()

			if ht < 0 || logical < 16 || ht+16 > raw {
				t.Fatalf("dir=%v op=%d invariant violated: headTrim=%d logical=%d raw=%d", dir, op, ht, logical, raw)
			}
			if raw >= vlen && vp+vlen > raw {
				t.Fatalf("Counterexample #4 regression (dir=%v op=%d): viewportPos(%d)+viewportLen(%d) > raw(%d)", dir, op, vp, vlen, raw)
			}
			if op%10 == 0 {
				img, err := st2.ExportImage()
				if err != nil || img == nil {
					t.Fatalf("dir=%v op=%d ExportImage failed: %v", dir, op, err)
				}
			}
		}
		_ = st2.Close()
	}
}
