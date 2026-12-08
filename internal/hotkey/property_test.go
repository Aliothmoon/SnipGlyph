package hotkey

import (
	"math/rand/v2"
	"strings"
	"testing"
)

// TestPropertyHotkeyRoundTripAndSafety covers historical commits:
//   - ac2b312: reject Shift-only hotkeys on ordinary keys
//   - c34a247: refuse combinations every program relies on (Alt+F4, Ctrl+C/V/Z, etc.)
//   - Counterexample #8: Hotkey.Valid() must reject unknown modifier bits outside 0x0F
//     so that h.Valid() == nil <=> Parse(h.String()) == (h, nil).
func TestPropertyHotkeyRoundTripAndSafety(t *testing.T) {
	// Property 1: Exhaustive check across ALL Mods in [0..0x3F] and ALL VK in [0..0xFF].
	for mods := Modifiers(0); mods <= 0x3F; mods++ {
		for vk := uint32(0); vk <= 0xFF; vk++ {
			h := Hotkey{Mods: mods, Key: vk}
			err := h.Valid()
			if mods&^(ModAlt|ModCtrl|ModShift|ModWin) != 0 {
				if err == nil {
					t.Fatalf("unknown modifier bits 0x%X accepted for key 0x%X", mods, vk)
				}
				continue
			}
			if err == nil {
				s := h.String()
				parsed, perr := Parse(s)
				if perr != nil {
					t.Fatalf("Valid hotkey %+v formatted as %q failed Parse: %v", h, s, perr)
				}
				if parsed != h {
					t.Fatalf("round-trip mismatch: %+v -> %q -> %+v", h, s, parsed)
				}
			} else {
				// Any invalid hotkey whose string can be parsed must ALSO be rejected by Parse.
				if parsed, perr := Parse(h.String()); perr == nil && parsed == h {
					t.Fatalf("invalid hotkey %+v accepted by Parse(%q)", h, h.String())
				}
			}
		}
	}

	// Property 2 (ac2b312): Shift-only and bare ordinary keys are always rejected with ErrNeedsModifier.
	for vk := uint32('A'); vk <= 'Z'; vk++ {
		for _, mods := range []Modifiers{0, ModShift} {
			h := Hotkey{Mods: mods, Key: vk}
			if err := h.Valid(); err != ErrNeedsModifier {
				t.Fatalf("ordinary key %+v: got %v, want ErrNeedsModifier", h, err)
			}
		}
	}

	// Property 3 (c34a247): Reserved combinations are rejected regardless of modifier order or case.
	rng := rand.New(rand.NewPCG(20261208, 1))
	reservedSpecs := [][]string{
		{"Alt", "F4"},
		{"Alt", "Space"},
		{"Ctrl", "Alt", "Delete"},
		{"Ctrl", "A"}, {"Ctrl", "C"}, {"Ctrl", "S"}, {"Ctrl", "V"},
		{"Ctrl", "X"}, {"Ctrl", "Y"}, {"Ctrl", "Z"},
	}
	for _, spec := range reservedSpecs {
		modsPart := append([]string(nil), spec[:len(spec)-1]...)
		keyPart := spec[len(spec)-1]
		for iter := 0; iter < 12; iter++ {
			rng.Shuffle(len(modsPart), func(i, j int) { modsPart[i], modsPart[j] = modsPart[j], modsPart[i] })
			parts := make([]string, len(spec))
			for i, m := range modsPart {
				if rng.IntN(2) == 0 {
					parts[i] = strings.ToLower(m)
				} else {
					parts[i] = strings.ToUpper(m)
				}
			}
			if rng.IntN(2) == 0 {
				parts[len(parts)-1] = strings.ToLower(keyPart)
			} else {
				parts[len(parts)-1] = strings.ToUpper(keyPart)
			}
			raw := strings.Join(parts, "+")
			if _, err := Parse(raw); err == nil {
				t.Fatalf("reserved combination %q was unexpectedly accepted", raw)
			}
		}
	}

	// Property 4: Modifier permutation & casing invariance for 500 random valid hotkeys.
	validKeys := []string{"A", "Z", "0", "9", "F1", "F12", "F24", "Space", "PrintScreen", "Delete", "Home", "End"}
	modNames := []string{"Win", "Ctrl", "Alt", "Shift"}
	for i := 0; i < 500; i++ {
		k := validKeys[rng.IntN(len(validKeys))]
		var picked []string
		for _, m := range modNames {
			if rng.IntN(2) == 1 {
				picked = append(picked, m)
			}
		}
		raw1 := strings.Join(append(append([]string(nil), picked...), k), "+")
		h1, err1 := Parse(raw1)
		if err1 != nil {
			continue
		}
		rng.Shuffle(len(picked), func(a, b int) { picked[a], picked[b] = picked[b], picked[a] })
		raw2 := strings.ToLower(strings.Join(append(append([]string(nil), picked...), k), "+"))
		h2, err2 := Parse(raw2)
		if err2 != nil || h2 != h1 {
			t.Fatalf("permutation invariance violated: %q -> (%+v,%v) vs %q -> (%+v,%v)", raw1, h1, err1, raw2, h2, err2)
		}
	}
}

func FuzzHotkeyParse(f *testing.F) {
	for _, s := range []string{"Win+Shift+Z", "Alt+F4", "Ctrl+Alt+Delete", "F1", "Shift+A", "", "Win++A"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		h, err := Parse(s)
		if err != nil {
			return
		}
		if err := h.Valid(); err != nil {
			t.Fatalf("Parse(%q) returned invalid hotkey %+v: %v", s, h, err)
		}
		h2, err2 := Parse(h.String())
		if err2 != nil || h2 != h {
			t.Fatalf("Parse(%q) -> %+v -> %q failed round-trip: (%+v, %v)", s, h, h.String(), h2, err2)
		}
	})
}
