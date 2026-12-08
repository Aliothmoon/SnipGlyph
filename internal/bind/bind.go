// Package bind provides a zero-dependency, unified parser and matcher for
// SnipGlyph's rebindable built-in keyboard shortcuts and Pin Window mouse gestures.
package bind

import (
	"strconv"
	"strings"
)

// Common Win32 virtual-key codes used across capture, pin, and longshot handlers.
const (
	VKBack      uint32 = 0x08
	VKTab       uint32 = 0x09
	VKReturn    uint32 = 0x0D
	VKShift     uint32 = 0x10
	VKControl   uint32 = 0x11
	VKMenu      uint32 = 0x12
	VKEscape    uint32 = 0x1B
	VKSpace     uint32 = 0x20
	VKPageUp    uint32 = 0x21
	VKPageDown  uint32 = 0x22
	VKEnd       uint32 = 0x23
	VKHome      uint32 = 0x24
	VKLeft      uint32 = 0x25
	VKUp        uint32 = 0x26
	VKRight     uint32 = 0x27
	VKDown      uint32 = 0x28
	VKInsert    uint32 = 0x2D
	VKDelete    uint32 = 0x2E
	VKNumpad0   uint32 = 0x60
	VKNumpad9   uint32 = 0x69
	VKAdd       uint32 = 0x6B
	VKSubtract  uint32 = 0x6D
	VKDecimal   uint32 = 0x6E
	VKF1        uint32 = 0x70
	VKF24       uint32 = 0x87
	VKOEM1      uint32 = 0xBA // ; :
	VKOEMPlus   uint32 = 0xBB
	VKOEMComma  uint32 = 0xBC
	VKOEMMinus  uint32 = 0xBD
	VKOEMPeriod uint32 = 0xBE
	VKOEM2      uint32 = 0xBF // / ?
	VKOEM3      uint32 = 0xC0 // ` ~
	VKOEM4      uint32 = 0xDB // [ {
	VKOEM5      uint32 = 0xDC // \ |
	VKOEM6      uint32 = 0xDD // ] }
	VKOEM7      uint32 = 0xDE // ' "
)

// KeyCombo represents one parsed keyboard shortcut combination.
type KeyCombo struct {
	VK    uint32
	Ctrl  bool
	Shift bool
	Alt   bool
	Raw   string
}

// NormalizeVK maps numpad digits and +/-/. keys to their main-keyboard equivalents when mixNumpad is true.
func NormalizeVK(vk uint32, mixNumpad bool) uint32 {
	if !mixNumpad {
		return vk
	}
	if vk >= VKNumpad0 && vk <= VKNumpad9 {
		return '0' + (vk - VKNumpad0)
	}
	switch vk {
	case VKAdd:
		return VKOEMPlus
	case VKSubtract:
		return VKOEMMinus
	case VKDecimal:
		return VKOEMPeriod
	}
	return vk
}

// ParseKeyCombo parses human-readable bindings such as "Ctrl+Shift+S", "Alt+W", "Shift+1", "+", "-", "Esc", "F5".
func ParseKeyCombo(raw string) (KeyCombo, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return KeyCombo{}, false
	}

	var tokens []string
	if s == "+" {
		tokens = []string{"+"}
	} else if strings.HasSuffix(s, "++") {
		prefix := strings.TrimSuffix(s, "++")
		if prefix == "" {
			return KeyCombo{}, false
		}
		tokens = append(tokens, strings.Split(prefix, "+")...)
		tokens = append(tokens, "+")
	} else {
		tokens = strings.Split(s, "+")
	}

	var kc KeyCombo
	kc.Raw = s
	for i, tok := range tokens {
		t := strings.TrimSpace(tok)
		if t == "" {
			return KeyCombo{}, false
		}
		lower := strings.ToLower(t)
		isLast := i == len(tokens)-1
		if !isLast {
			switch lower {
			case "ctrl", "control":
				if kc.Ctrl {
					return KeyCombo{}, false
				}
				kc.Ctrl = true
			case "shift":
				if kc.Shift {
					return KeyCombo{}, false
				}
				kc.Shift = true
			case "alt", "menu":
				if kc.Alt {
					return KeyCombo{}, false
				}
				kc.Alt = true
			default:
				return KeyCombo{}, false
			}
			continue
		}
		vk, ok := parseKeyToken(lower)
		if !ok {
			return KeyCombo{}, false
		}
		kc.VK = vk
	}
	if kc.VK == 0 {
		return KeyCombo{}, false
	}
	return kc, true
}

func parseKeyToken(lower string) (uint32, bool) {
	if len(lower) == 1 {
		b := lower[0]
		if b >= 'a' && b <= 'z' {
			return uint32(b - 'a' + 'A'), true
		}
		if b >= '0' && b <= '9' {
			return uint32(b), true
		}
		switch b {
		case '+', '=':
			return VKOEMPlus, true
		case '-':
			return VKOEMMinus, true
		case ',':
			return VKOEMComma, true
		case '.':
			return VKOEMPeriod, true
		case '`':
			return VKOEM3, true
		case '[':
			return VKOEM4, true
		case ']':
			return VKOEM6, true
		case ';':
			return VKOEM1, true
		case '/':
			return VKOEM2, true
		case '\\':
			return VKOEM5, true
		case '\'':
			return VKOEM7, true
		}
	}
	if strings.HasPrefix(lower, "f") && len(lower) >= 2 && len(lower) <= 3 {
		if n, err := strconv.Atoi(lower[1:]); err == nil && n >= 1 && n <= 24 {
			return VKF1 + uint32(n-1), true
		}
	}
	switch lower {
	case "esc", "escape":
		return VKEscape, true
	case "enter", "return":
		return VKReturn, true
	case "space":
		return VKSpace, true
	case "tab":
		return VKTab, true
	case "home":
		return VKHome, true
	case "end":
		return VKEnd, true
	case "pageup", "pgup":
		return VKPageUp, true
	case "pagedown", "pgdn":
		return VKPageDown, true
	case "ins", "insert":
		return VKInsert, true
	case "del", "delete":
		return VKDelete, true
	case "back", "backspace":
		return VKBack, true
	case "up":
		return VKUp, true
	case "down":
		return VKDown, true
	case "left":
		return VKLeft, true
	case "right":
		return VKRight, true
	case "shift":
		return VKShift, true
	case "ctrl", "control":
		return VKControl, true
	case "alt", "menu":
		return VKMenu, true
	case "plus":
		return VKOEMPlus, true
	case "minus":
		return VKOEMMinus, true
	}
	return 0, false
}

// Matches checks whether a raw Win32 key event satisfies kc.
func (kc KeyCombo) Matches(vk uint32, ctrl, shift, alt, mixNumpad bool) bool {
	if kc.VK == 0 {
		return false
	}
	nvk := NormalizeVK(vk, mixNumpad)
	if nvk != kc.VK {
		return false
	}
	// Bare modifier keys (e.g. "Shift" for cycling color format) report themselves as down on WM_KEYDOWN.
	if kc.VK == VKShift {
		return ctrl == kc.Ctrl && alt == kc.Alt
	}
	if kc.VK == VKControl {
		return shift == kc.Shift && alt == kc.Alt
	}
	if kc.VK == VKMenu {
		return ctrl == kc.Ctrl && shift == kc.Shift
	}
	return ctrl == kc.Ctrl && shift == kc.Shift && alt == kc.Alt
}

// KeyTable stores compiled action-ID -> KeyCombo entries for fast dispatch.
type KeyTable struct {
	combos    map[string]KeyCombo
	mixNumpad bool
}

// NewKeyTable compiles an action-ID -> binding string map into a KeyTable.
func NewKeyTable(bindings map[string]string, mixNumpad bool) *KeyTable {
	kt := &KeyTable{
		combos:    make(map[string]KeyCombo, len(bindings)),
		mixNumpad: mixNumpad,
	}
	for id, raw := range bindings {
		if kc, ok := ParseKeyCombo(raw); ok {
			kt.combos[id] = kc
		}
	}
	return kt
}

// Match reports whether the given key event matches the shortcut bound to id.
// If t is nil or id is unbound/cleared, returns false.
func (t *KeyTable) Match(id string, vk uint32, ctrl, shift, alt bool) bool {
	if t == nil {
		return false
	}
	kc, ok := t.combos[id]
	if !ok {
		return false
	}
	return kc.Matches(vk, ctrl, shift, alt, t.mixNumpad)
}

// MixNumpad reports whether numpad keys are normalized to main-keyboard keys.
func (t *KeyTable) MixNumpad() bool {
	if t == nil {
		return true
	}
	return t.mixNumpad
}

// Binding returns the raw configured binding string for id, or "" if unset.
func (t *KeyTable) Binding(id string) string {
	if t == nil {
		return ""
	}
	return t.combos[id].Raw
}

// MouseGesture represents one parsed mouse trigger + modifier combination for Pin Windows.
type MouseGesture struct {
	Trigger string // "wheel", "left", "doubleleft", "middle", "right", "leftdrag", "rightdrag"
	Ctrl    bool
	Shift   bool
	Alt     bool
	Raw     string
}

// ParseMouseGesture parses strings like "Wheel", "Ctrl+Wheel", "Shift+Middle", "Ctrl+DoubleLeft", "Alt+LeftDrag".
func ParseMouseGesture(raw string) (MouseGesture, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return MouseGesture{}, false
	}
	parts := strings.Split(s, "+")
	var mg MouseGesture
	mg.Raw = s
	for i, tok := range parts {
		lower := strings.ToLower(strings.TrimSpace(tok))
		if lower == "" {
			continue
		}
		if i < len(parts)-1 {
			switch lower {
			case "ctrl", "control":
				mg.Ctrl = true
				continue
			case "shift":
				mg.Shift = true
				continue
			case "alt", "menu":
				mg.Alt = true
				continue
			}
		}
		switch lower {
		case "wheel", "left", "doubleleft", "middle", "right", "leftdrag", "rightdrag", "x1", "x2":
			mg.Trigger = lower
		default:
			return MouseGesture{}, false
		}
	}
	if mg.Trigger == "" {
		return MouseGesture{}, false
	}
	return mg, true
}

// Matches checks whether a mouse trigger + modifier state satisfies mg.
func (mg MouseGesture) Matches(trigger string, ctrl, shift, alt bool) bool {
	return mg.Trigger != "" &&
		strings.EqualFold(mg.Trigger, trigger) &&
		mg.Ctrl == ctrl && mg.Shift == shift && mg.Alt == alt
}

// GestureTable maps gesture action IDs to compiled MouseGestures.
type GestureTable struct {
	gestures map[string]MouseGesture
}

// NewGestureTable compiles an ID -> gesture string map.
func NewGestureTable(bindings map[string]string) *GestureTable {
	gt := &GestureTable{gestures: make(map[string]MouseGesture, len(bindings))}
	for id, raw := range bindings {
		if mg, ok := ParseMouseGesture(raw); ok {
			gt.gestures[id] = mg
		}
	}
	return gt
}

// Match reports whether (trigger, ctrl, shift, alt) matches the gesture bound to id.
func (t *GestureTable) Match(id, trigger string, ctrl, shift, alt bool) bool {
	if t == nil {
		return false
	}
	mg, ok := t.gestures[id]
	if !ok {
		return false
	}
	return mg.Matches(trigger, ctrl, shift, alt)
}
