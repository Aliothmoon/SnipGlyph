package bind

import "testing"

func TestParseAndMatchKeyCombo(t *testing.T) {
	kt := NewKeyTable(map[string]string{
		"save":       "Ctrl+S",
		"quicksave":  "Ctrl+Shift+S",
		"zoom_in":    "+",
		"zoom_out":   "-",
		"tool_rect":  "Shift+1",
		"color_fmt":  "Shift",
		"cancel":     "Esc",
		"winpin":     "Alt+W",
		"wm_tool":    "Shift+-",
		"mag_tool":   "Shift+=",
		"auto_mos":   "Shift+[",
		"zoom_reset": "Ctrl+0",
	}, true)

	if !kt.Match("save", 'S', true, false, false) {
		t.Fatalf("expected Ctrl+S match")
	}
	if kt.Match("save", 'S', true, true, false) {
		t.Fatalf("Ctrl+Shift+S must not match Ctrl+S")
	}
	if !kt.Match("quicksave", 'S', true, true, false) {
		t.Fatalf("expected Ctrl+Shift+S match")
	}
	// MixNumpad: VK_ADD / VK_SUBTRACT / VK_NUMPAD0 / VK_NUMPAD1
	if !kt.Match("zoom_in", VKAdd, false, false, false) {
		t.Fatalf("expected Numpad + to match '+' with MixNumpad=true")
	}
	if !kt.Match("zoom_out", VKSubtract, false, false, false) {
		t.Fatalf("expected Numpad - to match '-' with MixNumpad=true")
	}
	if !kt.Match("zoom_reset", VKNumpad0, true, false, false) {
		t.Fatalf("expected Ctrl+Numpad0 to match Ctrl+0 with MixNumpad=true")
	}
	if !kt.Match("tool_rect", VKNumpad1(), false, true, false) {
		t.Fatalf("expected Shift+Numpad1 to match Shift+1 with MixNumpad=true")
	}
	// Bare Shift key
	if !kt.Match("color_fmt", VKShift, false, true, false) {
		t.Fatalf("expected Shift keydown to match bare Shift binding")
	}
	if !kt.Match("wm_tool", VKOEMMinus, false, true, false) {
		t.Fatalf("expected Shift+- match")
	}
	if !kt.Match("mag_tool", VKOEMPlus, false, true, false) {
		t.Fatalf("expected Shift+= match")
	}
	if !kt.Match("auto_mos", VKOEM4, false, true, false) {
		t.Fatalf("expected Shift+[ match")
	}

	// MixNumpad = false must NOT map numpad to top-row digits.
	ktNoMix := NewKeyTable(map[string]string{"zoom_reset": "Ctrl+0"}, false)
	if ktNoMix.Match("zoom_reset", VKNumpad0, true, false, false) {
		t.Fatalf("MixNumpad=false should not match Numpad0 to Ctrl+0")
	}
}

func VKNumpad1() uint32 { return VKNumpad0 + 1 }

func TestMouseGestureTable(t *testing.T) {
	gt := NewGestureTable(map[string]string{
		"zoom":       "Wheel",
		"fine_zoom":  "Shift+Wheel",
		"opacity":    "Ctrl+Wheel",
		"destroy":    "Shift+Middle",
		"roi_toggle": "Middle",
		"copy_close": "Ctrl+DoubleLeft",
		"annot_bar":  "Alt+Right",
	})
	if !gt.Match("zoom", "wheel", false, false, false) {
		t.Fatalf("expected plain wheel match")
	}
	if !gt.Match("destroy", "middle", false, true, false) {
		t.Fatalf("expected Shift+Middle destroy match")
	}
	if gt.Match("roi_toggle", "middle", false, true, false) {
		t.Fatalf("Shift+Middle must not match plain Middle")
	}
	if !gt.Match("copy_close", "doubleleft", true, false, false) {
		t.Fatalf("expected Ctrl+DoubleLeft match")
	}
}
