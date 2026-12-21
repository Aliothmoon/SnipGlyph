//go:build windows

package input

import "testing"

func TestBuildChordInputsAltOrderAndModifiers(t *testing.T) {
	// When Alt is held and we synthesize Ctrl+C, RCONTROL down must precede LMENU up
	// so Windows does not interpret Alt-up as SC_KEYMENU menu activation.
	keys := buildChordInputs('C', true, false, heldMods{lalt: true})
	if len(keys) < 4 {
		t.Fatalf("unexpected key count: %d", len(keys))
	}
	if keys[0].Vk != vkRControl || keys[0].Flags&keyUp != 0 {
		t.Fatalf("expected RControl down first, got %+v", keys[0])
	}
	if keys[1].Vk != vkLMenu || keys[1].Flags&keyUp == 0 {
		t.Fatalf("expected LMenu up second, got %+v", keys[1])
	}

	// Shift+Insert should release held Ctrl and mark Insert as extended key.
	pasteKeys := buildChordInputs(vkInsert, false, true, heldMods{lctrl: true})
	foundInsertDown := false
	foundCtrlUp := false
	for _, k := range pasteKeys {
		if k.Vk == vkLControl && k.Flags&keyUp != 0 {
			foundCtrlUp = true
		}
		if k.Vk == vkInsert && k.Flags&keyUp == 0 {
			if k.Flags&keyExtended == 0 {
				t.Fatalf("VK_INSERT must carry KEYEVENTF_EXTENDEDKEY")
			}
			foundInsertDown = true
		}
	}
	if !foundCtrlUp || !foundInsertDown {
		t.Fatalf("missing expected Shift+Insert sequence: ctrlUp=%v insertDown=%v", foundCtrlUp, foundInsertDown)
	}
}
