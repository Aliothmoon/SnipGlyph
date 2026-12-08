package toast

import (
	"math/rand/v2"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// TestPropertyToastClipAndTiming covers commit ebf34dc ("cap the text at 4 lines and 160 characters").
func TestPropertyToastClipAndTiming(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261208, 4))
	alphabet := []rune("abcXYZ0123456789 错误信息测试🔥🎉 \r\n\t")

	for i := 0; i < 600; i++ {
		n := rng.IntN(400)
		var b strings.Builder
		for j := 0; j < n; j++ {
			b.WriteRune(alphabet[rng.IntN(len(alphabet))])
		}
		in := b.String()
		out := clip(in)

		// Property 1: Output is always valid UTF-8.
		if !utf8.ValidString(out) {
			t.Fatalf("clip produced invalid UTF-8 for input len=%d", len(in))
		}
		// Property 2: Never exceeds maxLines (4 lines -> at most 3 '\n').
		if lines := strings.Count(out, "\n") + 1; lines > maxLines {
			t.Fatalf("clip exceeded %d lines: got %d", maxLines, lines)
		}
		// Property 3: Never exceeds maxRunes + 1 (trailing ellipsis '…').
		if rc := utf8.RuneCountInString(out); rc > maxRunes+1 {
			t.Fatalf("clip exceeded %d+1 runes: got %d", maxRunes, rc)
		}
		// Property 4: Short already-trimmed strings are unchanged.
		trimmed := strings.TrimSpace(in)
		if strings.Count(trimmed, "\n")+1 <= maxLines && utf8.RuneCountInString(trimmed) <= maxRunes {
			if out != trimmed {
				t.Fatalf("short string mutated:\n got: %q\nwant: %q", out, trimmed)
			}
		}
		// Property 5: holdFor is strictly bounded within [minHold, maxHold].
		h := holdFor(out)
		if h < minHold || h > maxHold {
			t.Fatalf("holdFor(%q) = %v outside [%v, %v]", out, h, minHold, maxHold)
		}
	}

	// Property 6: opacity stays in [0, 1] for all non-negative durations and terminates after fadeIn+hold+fadeOut.
	for _, hold := range []time.Duration{minHold, 2 * time.Second, maxHold} {
		total := fadeIn + hold + fadeOut
		for step := 0; step <= 200; step++ {
			elapsed := time.Duration(step) * total / 180
			a, ok := opacity(elapsed, hold)
			if a < 0 || a > 1 {
				t.Fatalf("opacity(%v, %v) = %v out of [0,1]", elapsed, hold, a)
			}
			if elapsed >= total && ok {
				t.Fatalf("opacity(%v, %v) still active after total=%v", elapsed, hold, total)
			}
		}
	}
}
