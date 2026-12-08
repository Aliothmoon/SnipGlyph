package bind

import (
	"math/rand/v2"
	"strings"
	"testing"
)

// TestPropertyBindParseAndNormalize covers commit 71e7a06 (unified shortcut dispatch & MixNumpad)
// and Counterexample #7 (reject multi-key "A+B", trailing "+", and duplicate modifiers).
func TestPropertyBindParseAndNormalize(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261208, 2))

	// Property 1: NormalizeVK is idempotent for all virtual key codes and both mixNumpad modes.
	for vk := uint32(0); vk <= 0xFF; vk++ {
		for _, mix := range []bool{false, true} {
			n1 := NormalizeVK(vk, mix)
			n2 := NormalizeVK(n1, mix)
			if n1 != n2 {
				t.Fatalf("NormalizeVK(0x%X, %v) not idempotent: %X -> %X", vk, mix, n1, n2)
			}
			if !mix && n1 != vk {
				t.Fatalf("NormalizeVK(0x%X, false) = 0x%X, want identity", vk, n1)
			}
		}
	}

	// Property 2: MixNumpad=true maps every numpad digit/operator identically to its main-keyboard twin.
	var numpadPairs [][2]uint32
	for i := uint32(0); i <= 9; i++ {
		numpadPairs = append(numpadPairs, [2]uint32{VKNumpad0 + i, '0' + i})
	}
	numpadPairs = append(numpadPairs, [2]uint32{VKAdd, VKOEMPlus}, [2]uint32{VKSubtract, VKOEMMinus}, [2]uint32{VKDecimal, VKOEMPeriod})
	for _, p := range numpadPairs {
		if NormalizeVK(p[0], true) != p[1] {
			t.Fatalf("NormalizeVK(0x%X, true) = 0x%X, want 0x%X", p[0], NormalizeVK(p[0], true), p[1])
		}
		if NormalizeVK(p[0], false) == p[1] {
			t.Fatalf("NormalizeVK(0x%X, false) unexpectedly collapsed to 0x%X", p[0], p[1])
		}
	}

	// Property 3: Multi-key combos, trailing/leading '+', and duplicate modifiers are ALWAYS rejected.
	keys := []string{"A", "B", "C", "1", "9", "F1", "F12", "Esc", "Enter", "Space", "Tab", "Del", "+", "-"}
	mods := []string{"Ctrl", "Shift", "Alt"}
	for i := 0; i < 400; i++ {
		k1 := keys[rng.IntN(len(keys))]
		k2 := keys[rng.IntN(len(keys))]
		if k1 != "+" && k2 != "+" {
			if _, ok := ParseKeyCombo(k1 + "+" + k2); ok {
				t.Fatalf("multi-key combo %q should be rejected", k1+"+"+k2)
			}
			m := mods[rng.IntN(len(mods))]
			if _, ok := ParseKeyCombo(m + "+" + k1 + "+" + k2); ok {
				t.Fatalf("multi-key combo %q should be rejected", m+"+"+k1+"+"+k2)
			}
			if _, ok := ParseKeyCombo(k1 + "+"); ok {
				t.Fatalf("trailing '+' combo %q should be rejected", k1+"+")
			}
			if _, ok := ParseKeyCombo(m + "+" + m + "+" + k1); ok {
				t.Fatalf("duplicate modifier combo %q should be rejected", m+"+"+m+"+"+k1)
			}
		}
	}

	// Property 4: Valid modifier permutations parse to identical KeyCombos and match identically.
	for i := 0; i < 300; i++ {
		k := keys[rng.IntN(len(keys))]
		perm := []string{"Ctrl", "Shift", "Alt"}
		rng.Shuffle(len(perm), func(a, b int) { perm[a], perm[b] = perm[b], perm[a] })
		nMods := rng.IntN(4)
		chosen := perm[:nMods]
		var s string
		if len(chosen) == 0 {
			s = k
		} else {
			s = strings.Join(chosen, "+") + "+" + k
		}
		kc, ok := ParseKeyCombo(s)
		if !ok {
			t.Fatalf("valid combo %q failed to parse", s)
		}
		// Reverse modifier order must yield identical VK and modifier flags.
		rev := make([]string, len(chosen))
		for j := range chosen {
			rev[j] = chosen[len(chosen)-1-j]
		}
		var sRev string
		if len(rev) == 0 {
			sRev = k
		} else {
			sRev = strings.Join(rev, "+") + "+" + k
		}
		kc2, ok2 := ParseKeyCombo(sRev)
		if !ok2 || kc2.VK != kc.VK || kc2.Ctrl != kc.Ctrl || kc2.Shift != kc.Shift || kc2.Alt != kc.Alt {
			t.Fatalf("permutation mismatch: %q -> %+v vs %q -> %+v", s, kc, sRev, kc2)
		}
	}
}

func FuzzBindParseKeyCombo(f *testing.F) {
	for _, s := range []string{"Ctrl+Shift+S", "+", "Ctrl++", "A+B", "A+", "Shift+F12", "Alt+Esc", "+++"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		kc, ok := ParseKeyCombo(s)
		if ok && kc.VK == 0 {
			t.Fatalf("ParseKeyCombo(%q) returned ok=true with VK=0", s)
		}
		_, _ = ParseMouseGesture(s)
	})
}
