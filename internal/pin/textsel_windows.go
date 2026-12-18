//go:build windows

package pin

import (
	"unicode"
	"unicode/utf16"

	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
)

// plainText is a plain text pin's text laid out at the pin's zoom: what it draws, and where
// its characters are, to select them.
type plainText struct {
	u16    []uint16
	layout *com.IDWriteTextLayout
	style  gfx.TextStyle
	width  float32
	epoch  uint64

	// The selection, from anchor to caret, as UTF-16 offsets; empty when they are equal.
	anchor, caret int
	pressed       bool // selecting, the button held

	sel          []com.DWRITE_HIT_TEST_METRICS // the selection's rectangles
	selLo, selHi int
}

func (t *plainText) close() {
	com.Release(&t.layout)
	t.sel = nil
}

// laidOut returns text laid out in style, wrapped at width, on dev.
func (t *plainText) laidOut(dev *gfx.Device, text string, style gfx.TextStyle, width float32) *com.IDWriteTextLayout {
	if dev == nil {
		return nil
	}
	if t.layout != nil && t.style == style && t.width == width && t.epoch == dev.Epoch() {
		return t.layout
	}
	t.close()
	if t.u16 == nil {
		t.u16 = utf16.Encode([]rune(text))
	}
	tf, err := dev.TextFormat(style)
	if err != nil {
		return nil
	}
	tl, err := dev.DWrite.CreateTextLayoutUTF16(t.u16, tf, width, 1e6)
	if err != nil {
		return nil
	}
	t.layout, t.style, t.width, t.epoch = tl, style, width, dev.Epoch()
	return tl
}

// hit returns, for the point in the layout's coordinates, the offset nearest to it, the
// offset of the character under it, and whether it is on the text.
func (t *plainText) hit(x, y float32) (pos, char int, onText bool) {
	if t.layout == nil {
		return 0, 0, false
	}
	trailing, inside, m, err := t.layout.HitTestPoint(x, y)
	if err != nil {
		return 0, 0, false
	}
	char = int(m.TextPosition)
	pos = char
	if trailing {
		pos += int(m.Length)
	}
	return min(pos, len(t.u16)), min(char, len(t.u16)), inside
}

func (t *plainText) hasSelection() bool { return t.anchor != t.caret }

func (t *plainText) clearSelection() { t.anchor = t.caret }

func (t *plainText) selectAll() { t.anchor, t.caret = 0, len(t.u16) }

func (t *plainText) selected() string {
	lo, hi := min(t.anchor, t.caret), max(t.anchor, t.caret)
	return string(utf16.Decode(t.u16[lo:hi]))
}

// selectWordAt selects the word at offset pos: a run of letters and digits, of spaces, or
// of other characters, as a double-click selects in a text box.
func (t *plainText) selectWordAt(pos int) {
	if len(t.u16) == 0 {
		return
	}
	at := min(max(pos, 0), len(t.u16)-1)
	if utf16.IsSurrogate(rune(t.u16[at])) && at > 0 && t.u16[at] >= 0xDC00 {
		at-- // the start of a surrogate pair
	}
	class := wordClass(t.runeAt(at))
	lo, hi := at, at
	for lo > 0 {
		prev := lo - 1
		if prev > 0 && t.u16[prev] >= 0xDC00 && t.u16[prev] <= 0xDFFF {
			prev--
		}
		if wordClass(t.runeAt(prev)) != class {
			break
		}
		lo = prev
	}
	for hi < len(t.u16) && wordClass(t.runeAt(hi)) == class {
		hi += runeLen16(t.runeAt(hi))
	}
	t.anchor, t.caret = lo, min(hi, len(t.u16))
}

func (t *plainText) runeAt(i int) rune {
	if i+1 < len(t.u16) && utf16.IsSurrogate(rune(t.u16[i])) {
		return utf16.DecodeRune(rune(t.u16[i]), rune(t.u16[i+1]))
	}
	return rune(t.u16[i])
}

func runeLen16(r rune) int {
	if r >= 0x10000 {
		return 2
	}
	return 1
}

func wordClass(r rune) int {
	switch {
	case unicode.IsSpace(r):
		return 0
	case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_':
		return 1
	default:
		return 2
	}
}

// drawSelection fills the selection's rectangles, the layout drawn at x, y.
func (t *plainText) drawSelection(c *gfx.Canvas, x, y float32, col gfx.Color) {
	if !t.hasSelection() || t.layout == nil {
		return
	}
	lo, hi := min(t.anchor, t.caret), max(t.anchor, t.caret)
	if t.sel == nil || t.selLo != lo || t.selHi != hi {
		rects, err := t.layout.HitTestTextRange(uint32(lo), uint32(hi-lo), 0, 0)
		if err != nil {
			return
		}
		t.sel, t.selLo, t.selHi = rects, lo, hi
	}
	for _, r := range t.sel {
		c.FillRect(gfx.Rect{X: x + r.Left, Y: y + r.Top, W: max(r.Width, 4), H: r.Height}, col)
	}
}
