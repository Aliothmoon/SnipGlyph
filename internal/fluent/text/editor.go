//go:build windows

// Package text provides a pure-GPU DirectWrite + IMM32 single-line and
// multi-line text input / read-only selectable viewer with smooth scrolling,
// full CJK IME support, undo/redo, and Fluent 2 focus choreography.
package text

import (
	"context"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/winclip"
)

const (
	vkBack   = 0x08
	vkTab    = 0x09
	vkReturn = 0x0D
	vkEscape = 0x1B
	vkPrior  = 0x21 // PageUp
	vkNext   = 0x22 // PageDown
	vkEnd    = 0x23
	vkHome   = 0x24
	vkLeft   = 0x25
	vkUp     = 0x26
	vkRight  = 0x27
	vkDown   = 0x28
	vkDelete = 0x2E
	vkA      = 0x41
	vkC      = 0x43
	vkV      = 0x56
	vkX      = 0x58
	vkY      = 0x59
	vkZ      = 0x5A
	vkApps   = 0x5D // the context menu key
	vkF10    = 0x79
)

type undoSnap struct {
	text  string
	caret int
	anch  int
}

// Config configures a GPU Text Editor.
type Config struct {
	Multiline   bool
	Monospace   bool
	ReadOnly    bool
	Password    bool
	Borderless  bool // inside a card that already draws its own border
	RTL         bool // right-to-left reading direction and leading-edge right alignment
	Placeholder string
	FontSize    float32 // 0 = theme.BaseFontSize
	LeadingIcon icons.ID
	ClearButton bool
	PasswordEye bool
	OnChange    func(text string)
	OnSubmit    func(text string)
	OnEscape    func()
	OnCopy      func(text string)
	// OnMenuClose runs once the right-click edit menu has closed, however it closed.
	OnMenuClose func()

	// ShortcutHint is a keycap (e.g. "Ctrl+F") shown at the trailing edge while the
	// field is empty and unfocused, the way Argus labels its search box.
	ShortcutHint string
}

// Editor is a pure Direct2D/DirectWrite text input & viewer widget.
type Editor struct {
	cfg Config

	runes  []rune
	caret  int // rune index
	anchor int // selection anchor (rune index; == caret when no selection)

	// IME composition state (not yet committed into runes).
	imeComp   []rune
	imeCursor int

	// imeOffX/Y move the IME caret from the editor's coordinates to its window's, for an
	// editor drawn under a translation.
	imeOffX, imeOffY float32

	// Visual & interaction state.
	bounds       gfx.Rect
	focused      bool
	hovered      bool
	clearHot     bool
	eyeHot       bool
	revealPwd    bool
	dragging     bool
	wordDrag     bool
	wordAnchorLo int
	wordAnchorHi int
	scrollX      float32
	scroller     motion.SmoothScroller
	focusBar     motion.FloatTween
	hoverAnim    motion.FloatTween
	blinkBase    time.Time
	lastClickAt  time.Time
	clickCount   int
	rightDown    bool // a right-click started here: its release opens the edit menu

	// Cached DirectWrite layout.
	contentVer  uint64
	layout      *com.IDWriteTextLayout
	layoutVer   uint64
	layoutMask  bool
	layoutLo    int
	layoutHi    int
	layoutW     float32
	layoutSize  float32
	layoutFam   string
	layoutRTL   bool
	layoutEpoch uint64
	contentH    float32
	lineH       float32

	textCacheVer uint64
	textCache    string
	allBMPVer    uint64
	allBMP       bool

	selCacheVer  uint64
	selCacheW    float32
	selCacheLo   int
	selCacheHi   int
	selCacheRect []com.DWRITE_HIT_TEST_METRICS

	hl highlights

	undoStack []undoSnap
	redoStack []undoSnap
}

//go:noinline
func New(cfg Config) *Editor {
	if cfg.FontSize <= 0 {
		cfg.FontSize = theme.BaseFontSize
	}
	return &Editor{
		cfg:       cfg,
		blinkBase: time.Now(),
		lineH:     cfg.FontSize * theme.LineHeight,
	}
}

func (e *Editor) Close() {
	com.Release(&e.layout)
}

func (e *Editor) fontFamily(th *theme.Theme) string {
	if e.cfg.Monospace {
		return th.FontMono
	}
	return th.FontSans
}

func (e *Editor) Bounds() gfx.Rect     { return e.bounds }
func (e *Editor) SetBounds(r gfx.Rect) { e.bounds = r }
func (e *Editor) Focused() bool        { return e.focused }

// CanUndo reports whether Ctrl+Z has typing to take back.
func (e *Editor) CanUndo() bool           { return !e.cfg.ReadOnly && len(e.undoStack) > 0 }
func (e *Editor) ReadOnly() bool          { return e.cfg.ReadOnly }
func (e *Editor) SetReadOnly(ro bool)     { e.cfg.ReadOnly = ro }
func (e *Editor) SetPlaceholder(s string) { e.cfg.Placeholder = s }
func (e *Editor) RTL() bool               { return e.cfg.RTL }

func (e *Editor) SetRTL(rtl bool) {
	if e.cfg.RTL == rtl {
		return
	}
	e.cfg.RTL = rtl
	e.scrollX = 0
	e.invalidateLayout()
}

//go:noinline
func (e *Editor) Text() string {
	if len(e.runes) == 0 {
		return ""
	}
	if e.textCacheVer != e.contentVer || e.textCacheVer == 0 {
		e.textCache = string(e.runes)
		e.textCacheVer = e.contentVer
		if e.textCacheVer == 0 {
			e.contentVer = 1
			e.textCacheVer = 1
		}
	}
	return e.textCache
}
func (e *Editor) Len() int           { return len(e.runes) }
func (e *Editor) HasSelection() bool { return e.caret != e.anchor }
func (e *Editor) CaretAtEnd() bool   { return e.caret == len(e.runes) && e.anchor == len(e.runes) }
func (e *Editor) Dragging() bool     { return e.dragging }
func (e *Editor) IMEComposing() bool { return len(e.imeComp) > 0 }

func (e *Editor) isAllBMP() bool {
	if e.allBMPVer != e.contentVer || e.allBMPVer == 0 {
		ok := true
		for _, r := range e.runes {
			if r > 0xFFFF {
				ok = false
				break
			}
		}
		e.allBMP = ok
		if e.contentVer == 0 {
			e.contentVer = 1
		}
		e.allBMPVer = e.contentVer
	}
	return e.allBMP
}

func (e *Editor) SetMonospace(mono bool) {
	if e.cfg.Monospace == mono {
		return
	}
	e.cfg.Monospace = mono
	e.invalidateLayout()
}

func (e *Editor) SetFontSize(sz float32) {
	if sz <= 0 {
		sz = theme.BaseFontSize
	}
	if e.cfg.FontSize == sz {
		return
	}
	e.cfg.FontSize = sz
	e.lineH = sz * theme.LineHeight
	e.invalidateLayout()
}

func (e *Editor) ClearSelection() {
	e.anchor = e.caret
	e.wordDrag = false
}

func (e *Editor) ScrollToTop() {
	e.scrollX = 0
	e.scroller.SetImmediate(0)
}

// CopySelection copies the current selection to the system clipboard and invokes OnCopy if
// configured. A hidden password is never copied out.
func (e *Editor) CopySelection() string {
	s := e.SelectedText()
	if s == "" || e.secret() {
		return ""
	}
	clipWrite(s)
	if e.cfg.OnCopy != nil {
		e.cfg.OnCopy(s)
	}
	return s
}

func (e *Editor) SetText(s string) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	if !e.cfg.Multiline {
		s = strings.ReplaceAll(s, "\n", " ")
	}
	e.runes = []rune(s)
	e.hl.ranges = e.hl.ranges[:0] // they index the old text
	e.hl.ver++
	if e.cfg.ReadOnly && e.cfg.Multiline {
		e.caret = 0
	} else {
		e.caret = len(e.runes)
	}
	e.anchor = e.caret
	e.wordDrag = false
	e.imeComp = nil
	e.imeCursor = 0
	e.scrollX = 0
	e.scroller.SetImmediate(0)
	e.undoStack = nil
	e.redoStack = nil
	e.invalidateLayout()
}

func (e *Editor) SelectAll() {
	e.anchor = 0
	e.caret = len(e.runes)
	e.resetBlink()
}

// SelectRange selects the rune slice [start, end), clamped safely to current text length.
func (e *Editor) SelectRange(start, end int) {
	n := len(e.runes)
	if start < 0 {
		start = 0
	} else if start > n {
		start = n
	}
	if end < start {
		end = start
	} else if end > n {
		end = n
	}
	e.anchor = start
	e.caret = end
	e.resetBlink()
}

func (e *Editor) SelectedText() string {
	lo, hi := e.selRange()
	if lo == hi {
		return ""
	}
	return string(e.runes[lo:hi])
}

func (e *Editor) selRange() (int, int) {
	if e.caret < e.anchor {
		return e.caret, e.anchor
	}
	return e.anchor, e.caret
}

func (e *Editor) Focus(win *host.Window, on bool, reducedMotion bool) {
	if e.focused == on {
		return
	}
	e.focused = on
	e.noteFocus(win, on)
	e.dragging = false
	e.wordDrag = false
	if on {
		e.resetBlink()
		e.focusBar.To(1, motion.DurFastIndicator, motion.FluentDecel, reducedMotion)
		if win != nil {
			if e.cfg.Password {
				win.SetIMEEnabled(false)
			} else if !e.cfg.ReadOnly {
				win.SetIMEEnabled(true)
				e.syncIMECaret(win)
			}
		}
	} else {
		e.rightDown = false // its release may come after the focus has gone: no menu then
		hadIME := len(e.imeComp) > 0
		if hadIME && win != nil {
			win.CancelIME()
		}
		e.imeComp = nil
		e.imeCursor = 0
		if hadIME {
			e.invalidateLayout()
		}
		e.focusBar.To(0, motion.DurFastIndicator, motion.FluentDecel, reducedMotion)
		if e.cfg.Password && win != nil {
			win.SetIMEEnabled(true)
		}
	}
}

//go:noinline
func (e *Editor) resetBlink() { e.blinkBase = time.Now() }

func (e *Editor) invalidateLayout() {
	e.contentVer++
	e.selCacheRect = nil
	com.Release(&e.layout)
}

func (e *Editor) leadingIconMetrics() (offX, size float32) {
	size = 15
	if e.cfg.FontSize >= 16 {
		size = 18
	}
	offX = 11
	if e.cfg.Borderless {
		offX = 8
	}
	return offX, size
}

func (e *Editor) textViewport() gfx.Rect {
	padL := float32(10)
	padR := float32(10)
	padY := float32(6)
	if !e.cfg.Multiline && !e.cfg.Borderless && e.bounds.H > 0 {
		padY = min(6, max(2, (e.bounds.H-18)*0.5))
	}
	if e.cfg.Multiline {
		padR = 13
		padY = 8
	}
	if e.cfg.Borderless {
		padL, padR, padY = 4, 12, 2
	}
	if e.cfg.LeadingIcon != icons.None {
		offX, sz := e.leadingIconMetrics()
		padL = offX + sz + 11 // crisp 11 DIP optical gap between icon and first glyph
	}
	if e.hasClearBtn() || e.cfg.PasswordEye {
		padR += 26
	}
	return gfx.Rect{
		X: e.bounds.X + padL,
		Y: e.bounds.Y + padY,
		W: max(1, e.bounds.W-padL-padR),
		H: max(1, e.bounds.H-2*padY),
	}
}

func (e *Editor) hasClearBtn() bool {
	return e.cfg.ClearButton && !e.cfg.ReadOnly && len(e.runes) > 0
}

// TrailingTip names the clear or show-password button while the pointer is on it, for the
// owner's tooltip.
func (e *Editor) TrailingTip() (tip string, r gfx.Rect, ok bool) {
	switch {
	case e.hasClearBtn():
		if e.clearHot {
			return i18n.Tr("清除"), e.trailingBtnRect(), true
		}
	case e.cfg.PasswordEye && e.eyeHot:
		if e.revealPwd {
			return i18n.Tr("隐藏密码"), e.trailingBtnRect(), true
		}
		return i18n.Tr("显示密码"), e.trailingBtnRect(), true
	}
	return "", gfx.Rect{}, false
}

func (e *Editor) trailingBtnRect() gfx.Rect {
	if !e.hasClearBtn() && !e.cfg.PasswordEye {
		return gfx.Rect{}
	}
	sz := float32(24)
	return gfx.Rect{
		X: e.bounds.Right() - sz - 5,
		Y: e.bounds.Y + (e.bounds.H-sz)*0.5,
		W: sz,
		H: sz,
	}
}

func (e *Editor) displayRunes() (out []rune, compStart, compLen int) {
	mask := e.cfg.Password && !e.revealPwd
	n := len(e.runes)
	if len(e.imeComp) == 0 {
		if !mask {
			return e.runes, 0, 0
		}
		out = make([]rune, n)
		for i := range out {
			out[i] = '•'
		}
		return out, 0, 0
	}
	lo, hi := e.selRange()
	out = make([]rune, 0, n-(hi-lo)+len(e.imeComp))
	out = append(out, e.runes[:lo]...)
	compStart = len(out)
	out = append(out, e.imeComp...)
	compLen = len(e.imeComp)
	out = append(out, e.runes[hi:]...)
	if mask {
		for i := range out {
			out[i] = '•'
		}
	}
	return out, compStart, compLen
}

func (e *Editor) ensureLayout(dev *gfx.Device, th *theme.Theme) *com.IDWriteTextLayout {
	if dev == nil {
		return nil
	}
	vp := e.textViewport()
	maxW := vp.W
	if !e.cfg.Multiline && !e.cfg.RTL {
		maxW = 100000 // single-line LTR extends horizontally
	}
	mask := e.cfg.Password && !e.revealPwd
	lo, hi := e.selRange()
	fam := e.fontFamily(th)
	epoch := dev.Epoch()

	if e.layout != nil &&
		e.layoutVer == e.contentVer &&
		e.layoutMask == mask &&
		(len(e.imeComp) == 0 || (e.layoutLo == lo && e.layoutHi == hi)) &&
		math.Abs(float64(e.layoutW-maxW)) < 0.5 &&
		e.layoutSize == e.cfg.FontSize &&
		e.layoutFam == fam &&
		e.layoutRTL == e.cfg.RTL &&
		e.layoutEpoch == epoch {
		return e.layout
	}
	com.Release(&e.layout)

	disp, compStart, compLen := e.displayRunes()
	style := gfx.TextStyle{
		Family:      fam,
		Size:        e.cfg.FontSize,
		Weight:      com.DWRITE_FONT_WEIGHT_REGULAR,
		Wrap:        e.cfg.Multiline,
		LineSpacing: e.cfg.FontSize * theme.LineHeight,
		RTL:         e.cfg.RTL,
	}
	tf, err := dev.TextFormat(style)
	if err != nil {
		return nil
	}
	u16 := utf16.Encode(disp)
	tl, err := dev.DWrite.CreateTextLayoutUTF16(u16, tf, maxW, 100000)
	if err != nil {
		return nil
	}
	if compLen > 0 {
		uStart := runeIndexToUTF16(disp, compStart)
		uEnd := runeIndexToUTF16(disp, compStart+compLen)
		tl.SetUnderline(true, uStart, uEnd-uStart)
	}
	if m, err := tl.GetMetrics(); err == nil {
		e.contentH = max(m.Height, e.cfg.FontSize*theme.LineHeight)
		e.lineH = e.cfg.FontSize * theme.LineHeight
	}
	e.layout = tl
	e.layoutVer = e.contentVer
	e.layoutMask = mask
	e.layoutLo = lo
	e.layoutHi = hi
	e.layoutW = maxW
	e.layoutSize = e.cfg.FontSize
	e.layoutFam = fam
	e.layoutRTL = e.cfg.RTL
	e.layoutEpoch = epoch
	if e.cfg.Multiline {
		e.scroller.SetBounds(e.contentH, vp.H)
	}
	return e.layout
}

// MeasureHeight returns the natural content height (DIP) for auto-sizing multiline popups.
func (e *Editor) MeasureHeight(dev *gfx.Device, th *theme.Theme, width float32) float32 {
	old := e.bounds
	e.bounds = gfx.Rect{W: width, H: 10000}
	e.ensureLayout(dev, th)
	e.bounds = old
	padY := float32(12)
	if e.cfg.Borderless {
		padY = 4
	}
	return e.contentH + padY
}

func (e *Editor) caretOriginDIP(dev *gfx.Device, th *theme.Theme) (x, y, h float32) {
	vp := e.textViewport()
	tl := e.ensureLayout(dev, th)
	disp, compStart, compLen := e.displayRunes()
	caretIdx := e.caret
	if compLen > 0 {
		caretIdx = compStart + min(e.imeCursor, compLen)
	}
	uPos := runeIndexToUTF16(disp, caretIdx)
	if tl != nil {
		cx, cy, hm, err := tl.HitTestTextPosition(uPos, false)
		if err == nil {
			lineH := hm.Height
			if lineH < 8 {
				lineH = e.lineH
			}
			if !e.cfg.Multiline {
				return vp.X + cx - e.scrollX, vp.Y + (vp.H-lineH)*0.5, lineH
			}
			return vp.X + cx, vp.Y + cy - e.scroller.Offset(), lineH
		}
	}
	fallbackX := vp.X
	if e.cfg.RTL {
		fallbackX = vp.Right()
	}
	if !e.cfg.Multiline {
		return fallbackX, vp.Y + (vp.H-e.lineH)*0.5, e.lineH
	}
	return fallbackX, vp.Y, e.lineH
}

func (e *Editor) keepCaretVisible(dev *gfx.Device, th *theme.Theme, now time.Time) {
	e.keepCaretVisibleMode(dev, th, now, true)
}

func (e *Editor) keepCaretVisibleMode(dev *gfx.Device, th *theme.Theme, now time.Time, smooth bool) {
	vp := e.textViewport()
	tl := e.ensureLayout(dev, th)
	if tl == nil {
		return
	}
	disp, compStart, compLen := e.displayRunes()
	caretIdx := e.caret
	if compLen > 0 {
		caretIdx = compStart + min(e.imeCursor, compLen)
	}
	cx, cy, hm, err := tl.HitTestTextPosition(runeIndexToUTF16(disp, caretIdx), false)
	if err != nil {
		return
	}
	if !e.cfg.Multiline {
		if e.cfg.RTL {
			if cx-e.scrollX > vp.W-4 {
				e.scrollX = min(0, cx-vp.W+8)
			} else if cx-e.scrollX < 4 {
				e.scrollX = min(0, cx-8)
			}
			return
		}
		if cx-e.scrollX > vp.W-4 {
			e.scrollX = cx - vp.W + 8
		} else if cx-e.scrollX < 0 {
			e.scrollX = max(0, cx-8)
		}
		return
	}
	e.scroller.SetBounds(e.contentH, vp.H)
	e.scroller.EnsureVisible(cy, cy+max(hm.Height, e.lineH), smooth, now, th.ReducedMotion)
}

func (e *Editor) syncIMECaret(win *host.Window) {
	if win == nil || !e.focused || e.cfg.ReadOnly {
		return
	}
	x, y, h := e.caretOriginDIP(host.Device(), theme.Current())
	win.SetIMECaretDIP(x+e.imeOffX, y+e.imeOffY, h)
}

// SetIMEOffset tells an editor drawn under a translation of (dx, dy) where it is in its window,
// so the IME candidate window opens at the caret.
func (e *Editor) SetIMEOffset(dx, dy float32) { e.imeOffX, e.imeOffY = dx, dy }

// IMEOffset is the offset set by SetIMEOffset.
func (e *Editor) IMEOffset() (dx, dy float32) { return e.imeOffX, e.imeOffY }

func (e *Editor) pushUndo() {
	if len(e.undoStack) >= 100 {
		copy(e.undoStack, e.undoStack[1:])
		e.undoStack = e.undoStack[:99]
	}
	e.undoStack = append(e.undoStack, undoSnap{text: string(e.runes), caret: e.caret, anch: e.anchor})
	e.redoStack = nil
}

func (e *Editor) replaceSelection(insert string, recordUndo bool) {
	if e.cfg.ReadOnly {
		return
	}
	if !e.cfg.Multiline {
		insert = strings.ReplaceAll(strings.ReplaceAll(insert, "\r\n", " "), "\n", " ")
	} else {
		insert = strings.ReplaceAll(strings.ReplaceAll(insert, "\r\n", "\n"), "\r", "\n")
	}
	if recordUndo {
		e.pushUndo()
	}
	lo, hi := e.selRange()
	ins := []rune(insert)
	next := make([]rune, 0, len(e.runes)-(hi-lo)+len(ins))
	next = append(next, e.runes[:lo]...)
	next = append(next, ins...)
	next = append(next, e.runes[hi:]...)
	e.runes = next
	e.caret = lo + len(ins)
	e.anchor = e.caret
	e.invalidateLayout()
	e.resetBlink()
	if e.cfg.OnChange != nil {
		e.cfg.OnChange(string(e.runes))
	}
}

func (e *Editor) hitIndex(dev *gfx.Device, th *theme.Theme, x, y float32) int {
	vp := e.textViewport()
	tl := e.ensureLayout(dev, th)
	if tl == nil {
		return len(e.runes)
	}
	lx := x - vp.X + e.scrollX
	ly := y - vp.Y + e.scroller.Offset()
	if !e.cfg.Multiline {
		ly = e.lineH * 0.5
	}
	trailing, _, m, err := tl.HitTestPoint(lx, ly)
	if err != nil {
		return len(e.runes)
	}
	uPos := m.TextPosition
	if trailing {
		uPos += m.Length
	}
	disp, _, _ := e.displayRunes()
	idx := utf16IndexToRune(disp, uPos)
	if idx > len(e.runes) {
		idx = len(e.runes)
	}
	return idx
}

// HandleEvent processes mouse, wheel, keyboard, and IME events.
// Returns (consumed, needRedraw).
func (e *Editor) HandleEvent(win *host.Window, ev host.Event, th *theme.Theme) (consumed, dirty bool) {
	now := time.Now()
	vp := e.textViewport()
	btnR := e.trailingBtnRect()

	if e.cfg.Multiline {
		barVP := gfx.Rect{X: e.bounds.X, Y: vp.Y, W: e.bounds.W, H: vp.H}
		var ptrKind uint8
		switch ev.Kind {
		case host.EventMouseMove:
			ptrKind = 1
		case host.EventMouseLeave:
			ptrKind = 2
		case host.EventMouseDown:
			ptrKind = 3
		case host.EventMouseUp:
			ptrKind = 4
		}
		if ptrKind != 0 {
			cBar, dBar := e.scroller.HandlePointer(ptrKind, ev.Button == host.ButtonLeft, ev.X, ev.Y, barVP, now, th.ReducedMotion, func(capOn bool) {
				if win != nil {
					if capOn {
						win.SetCapture()
					} else {
						win.ReleaseCapture()
					}
				}
			})
			if dBar {
				dirty = true
			}
			if cBar {
				if win != nil {
					win.SetCursor(host.CursorArrow)
				}
				return true, true
			}
		}
	}

	switch ev.Kind {
	case host.EventMouseMove:
		inBox := e.bounds.Contains(ev.X, ev.Y)
		if inBox != e.hovered {
			e.hovered = inBox
			target := float32(0)
			if inBox {
				target = 1
			}
			e.hoverAnim.To(target, motion.DurHover, motion.FluentDecel, th.ReducedMotion)
			dirty = true
		}
		if e.hasClearBtn() {
			ch := btnR.Contains(ev.X, ev.Y)
			if ch != e.clearHot {
				e.clearHot = ch
				dirty = true
			}
		} else if e.cfg.PasswordEye {
			eh := btnR.Contains(ev.X, ev.Y)
			if eh != e.eyeHot {
				e.eyeHot = eh
				dirty = true
			}
		}

		if e.dragging {
			idx := e.hitIndex(host.Device(), th, ev.X, ev.Y)
			if e.wordDrag {
				lo, hi := e.wordBoundsAt(idx)
				if idx < e.wordAnchorLo {
					e.anchor = e.wordAnchorHi
					e.caret = lo
				} else {
					e.anchor = e.wordAnchorLo
					e.caret = hi
				}
			} else {
				e.caret = idx
			}
			e.keepCaretVisibleMode(host.Device(), th, now, false)
			e.resetBlink()
			return true, true
		}
		if inBox {
			if win != nil {
				if (e.hasClearBtn() || e.cfg.PasswordEye) && btnR.Contains(ev.X, ev.Y) {
					win.SetCursor(host.CursorHand)
				} else if e.cfg.Multiline && e.scroller.MaxOffset() > 0 && ev.X >= e.bounds.Right()-12 {
					win.SetCursor(host.CursorArrow)
				} else {
					win.SetCursor(host.CursorIBeam)
				}
			}
			return true, dirty
		}

	case host.EventMouseLeave:
		if e.hovered || e.clearHot || e.eyeHot {
			e.hovered, e.clearHot, e.eyeHot = false, false, false
			e.hoverAnim.To(0, motion.DurHoverOut, motion.FluentDecel, th.ReducedMotion)
			dirty = true
		}
		if e.scroller.SetBarHovered(false, now, th.ReducedMotion) {
			dirty = true
		}

	case host.EventMouseDown:
		if ev.Button == host.ButtonRight && e.bounds.Contains(ev.X, ev.Y) {
			// Focus, and move the caret to the click unless it lands in the selection the
			// menu is about to act on.
			e.takeFocus(win, th)
			idx := e.hitIndex(host.Device(), th, ev.X, ev.Y)
			if lo, hi := e.selRange(); idx < lo || idx > hi || lo == hi {
				e.caret, e.anchor = idx, idx
			}
			e.rightDown = true
			e.resetBlink()
			e.syncIMECaret(win)
			return true, true
		}
		if ev.Button != host.ButtonLeft {
			return false, false
		}
		if !e.bounds.Contains(ev.X, ev.Y) {
			return false, false
		}
		if e.hasClearBtn() && btnR.Contains(ev.X, ev.Y) {
			e.pushUndo()
			e.runes = nil
			e.caret, e.anchor = 0, 0
			e.scrollX = 0
			e.invalidateLayout()
			e.Focus(win, true, th.ReducedMotion)
			if e.cfg.OnChange != nil {
				e.cfg.OnChange("")
			}
			return true, true
		}
		if e.cfg.PasswordEye && btnR.Contains(ev.X, ev.Y) {
			e.revealPwd = !e.revealPwd
			e.invalidateLayout()
			return true, true
		}
		e.Focus(win, true, th.ReducedMotion)
		idx := e.hitIndex(host.Device(), th, ev.X, ev.Y)
		if now.Sub(e.lastClickAt) < 420*time.Millisecond {
			e.clickCount++
		} else {
			e.clickCount = 1
		}
		e.lastClickAt = now

		switch e.clickCount {
		case 2:
			e.selectWordAt(idx)
			e.wordAnchorLo, e.wordAnchorHi = e.selRange()
			e.wordDrag = true
			e.dragging = true
			if win != nil {
				win.SetCapture()
			}
		case 3:
			e.selectLineAt(idx)
			e.wordDrag = false
			e.dragging = false
			e.clickCount = 0
		default:
			e.wordDrag = false
			e.caret = idx
			if !ev.Mods.Shift {
				e.anchor = idx
			}
			e.dragging = true
			if win != nil {
				win.SetCapture()
			}
		}
		e.resetBlink()
		e.syncIMECaret(win)
		return true, true

	case host.EventMouseDoubleClick:
		if ev.Button == host.ButtonLeft && e.bounds.Contains(ev.X, ev.Y) {
			e.Focus(win, true, th.ReducedMotion)
			idx := e.hitIndex(host.Device(), th, ev.X, ev.Y)
			e.selectWordAt(idx)
			e.wordAnchorLo, e.wordAnchorHi = e.selRange()
			e.clickCount = 2
			e.lastClickAt = now
			e.wordDrag = true
			e.dragging = true
			if win != nil {
				win.SetCapture()
			}
			e.resetBlink()
			return true, true
		}

	case host.EventMouseUp:
		if ev.Button == host.ButtonRight && e.rightDown {
			e.rightDown = false
			if e.bounds.Contains(ev.X, ev.Y) {
				e.showContextMenu(win, host.CursorPos())
			}
			return true, false
		}
		if e.dragging && ev.Button == host.ButtonLeft {
			e.dragging = false
			e.wordDrag = false
			if win != nil {
				win.ReleaseCapture()
			}
			return true, true
		}

	case host.EventMouseWheel:
		if e.cfg.Multiline && !ev.Horizontal && e.bounds.Contains(ev.X, ev.Y) && e.scroller.MaxOffset() > 0 {
			e.scroller.OnWheel(ev.WheelDelta, host.WheelScrollLines(), now, th.ReducedMotion)
			return true, true
		}

	case host.EventIMEStart:
		if e.focused && !e.cfg.ReadOnly {
			e.syncIMECaret(win)
			return true, true
		}

	case host.EventIMEUpdate:
		if e.focused && !e.cfg.ReadOnly {
			e.imeComp = []rune(ev.Text)
			e.imeCursor = max(0, min(ev.CursorPos, len(e.imeComp)))
			e.invalidateLayout()
			e.keepCaretVisible(host.Device(), th, now)
			e.syncIMECaret(win)
			e.resetBlink()
			return true, true
		}

	case host.EventIMECommit:
		if e.focused && !e.cfg.ReadOnly {
			e.imeComp = nil
			e.imeCursor = 0
			if ev.Text != "" {
				e.replaceSelection(ev.Text, true)
			} else {
				e.invalidateLayout()
			}
			e.keepCaretVisible(host.Device(), th, now)
			e.syncIMECaret(win)
			return true, true
		}

	case host.EventIMEEnd:
		if len(e.imeComp) > 0 {
			e.imeComp = nil
			e.imeCursor = 0
			e.invalidateLayout()
			return true, true
		}

	case host.EventChar:
		if !e.focused || e.cfg.ReadOnly || ev.Mods.Ctrl || ev.Mods.Alt {
			return false, false
		}
		if ev.Rune < 0x20 || ev.Rune == 0x7F {
			return false, false
		}
		e.replaceSelection(string(ev.Rune), true)
		e.keepCaretVisible(host.Device(), th, now)
		e.syncIMECaret(win)
		return true, true

	case host.EventKeyDown:
		if !e.focused {
			return false, false
		}
		return e.handleKeyDown(win, ev, th, now)
	}
	return false, dirty
}

func (e *Editor) handleKeyDown(win *host.Window, ev host.Event, th *theme.Theme, now time.Time) (bool, bool) {
	// Ctrl shortcuts
	if ev.Mods.Ctrl && !ev.Mods.Alt {
		switch ev.VK {
		case vkA:
			e.SelectAll()
			return true, true
		case vkC:
			e.CopySelection()
			return true, false
		case vkX:
			if !e.cfg.ReadOnly {
				e.cut(win, th)
				return true, true
			}
		case vkV:
			if !e.cfg.ReadOnly {
				e.paste(win, th)
				return true, true
			}
		case vkZ:
			if e.undo(win, th) {
				return true, true
			}
		case vkY:
			if e.redo(win, th) {
				return true, true
			}
		}
	}
	// The menu key or Shift+F10 opens the edit menu under the caret.
	if ev.VK == vkApps || (ev.VK == vkF10 && ev.Mods.Shift && !ev.Mods.Ctrl && !ev.Mods.Alt) {
		e.showContextMenu(win, e.caretScreenPoint(win, th))
		return true, false
	}

	switch ev.VK {
	case vkEscape:
		if e.cfg.OnEscape != nil {
			e.cfg.OnEscape()
			return true, true
		}
		return false, false

	case vkReturn:
		if e.cfg.Multiline {
			if !e.cfg.ReadOnly {
				e.replaceSelection("\n", true)
				e.keepCaretVisible(host.Device(), th, now)
				e.syncIMECaret(win)
				return true, true
			}
		} else if e.cfg.OnSubmit != nil {
			e.cfg.OnSubmit(e.Text())
			return true, true
		}

	case vkBack:
		if e.cfg.ReadOnly {
			return true, false
		}
		if e.HasSelection() {
			e.replaceSelection("", true)
		} else if e.caret > 0 {
			prev := e.caret - 1
			if ev.Mods.Ctrl {
				prev = prevWordBoundary(e.runes, e.caret)
			}
			e.anchor = prev
			e.replaceSelection("", true)
		}
		e.keepCaretVisible(host.Device(), th, now)
		e.syncIMECaret(win)
		return true, true

	case vkDelete:
		if e.cfg.ReadOnly {
			return true, false
		}
		if e.HasSelection() {
			e.replaceSelection("", true)
		} else if e.caret < len(e.runes) {
			next := e.caret + 1
			if ev.Mods.Ctrl {
				next = nextWordBoundary(e.runes, e.caret)
			}
			e.anchor = next
			e.replaceSelection("", true)
		}
		e.keepCaretVisible(host.Device(), th, now)
		e.syncIMECaret(win)
		return true, true

	case vkLeft, vkRight:
		forward := ev.VK == vkRight
		if e.cfg.RTL {
			forward = !forward
		}
		if e.HasSelection() && !ev.Mods.Shift {
			lo, hi := e.selRange()
			if forward {
				e.caret = hi
			} else {
				e.caret = lo
			}
		} else if ev.Mods.Ctrl {
			if forward {
				e.caret = nextWordBoundary(e.runes, e.caret)
			} else {
				e.caret = prevWordBoundary(e.runes, e.caret)
			}
		} else if forward {
			if e.caret < len(e.runes) {
				e.caret++
			}
		} else if e.caret > 0 {
			e.caret--
		}
		if !ev.Mods.Shift {
			e.anchor = e.caret
		}
		e.resetBlink()
		e.keepCaretVisible(host.Device(), th, now)
		e.syncIMECaret(win)
		return true, true

	case vkHome:
		if e.cfg.Multiline && !ev.Mods.Ctrl {
			e.caret = lineStart(e.runes, e.caret)
		} else {
			e.caret = 0
		}
		if !ev.Mods.Shift {
			e.anchor = e.caret
		}
		e.resetBlink()
		e.keepCaretVisible(host.Device(), th, now)
		e.syncIMECaret(win)
		return true, true

	case vkEnd:
		if e.cfg.Multiline && !ev.Mods.Ctrl {
			e.caret = lineEnd(e.runes, e.caret)
		} else {
			e.caret = len(e.runes)
		}
		if !ev.Mods.Shift {
			e.anchor = e.caret
		}
		e.resetBlink()
		e.keepCaretVisible(host.Device(), th, now)
		e.syncIMECaret(win)
		return true, true

	case vkUp, vkDown:
		if !e.cfg.Multiline {
			return false, false
		}
		x, y, h := e.caretOriginDIP(host.Device(), th)
		dy := -h
		if ev.VK == vkDown {
			dy = h
		}
		e.caret = e.hitIndex(host.Device(), th, x, y+h*0.5+dy)
		if !ev.Mods.Shift {
			e.anchor = e.caret
		}
		e.resetBlink()
		e.keepCaretVisible(host.Device(), th, now)
		e.syncIMECaret(win)
		return true, true

	case vkPrior, vkNext:
		if !e.cfg.Multiline {
			return false, false
		}
		vp := e.textViewport()
		delta := -vp.H * 0.85
		if ev.VK == vkNext {
			delta = vp.H * 0.85
		}
		e.scroller.ScrollTo(e.scroller.Target()+delta, true, now, th.ReducedMotion)
		return true, true
	}
	return false, false
}

// Draw renders the Fluent input chrome, text, selection, IME underline, caret,
// and overlay scrollbar. Returns keepAnimating.
func (e *Editor) Draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	if e.bounds.Empty() {
		return false
	}
	pal := th.Palette
	keep := false

	if e.hl.revealPending {
		e.applyReveal(e.ensureLayout(c.Device(), th), now, th.ReducedMotion)
	}
	focusProg, fa := e.focusBar.Sample(now)
	hoverProg, ha := e.hoverAnim.Sample(now)
	scrollY, sa := e.scroller.Update(now)
	if fa || ha || sa {
		keep = true
	}

	// 1. Control surface & border
	if !e.cfg.Borderless {
		if e.cfg.ReadOnly && e.cfg.Multiline {
			// Recessed reading surface for selectable preview viewers
			bg := pal.Layer
			stroke := pal.Stroke.Lerp(pal.StrokeStrong, hoverProg)
			if e.focused {
				stroke = pal.Accent.WithAlpha(0.55)
			}
			c.FillRoundedRect(e.bounds, theme.RadiusCard, bg)
			c.StrokeRoundedRect(e.bounds, theme.RadiusCard, stroke, 1)
		} else {
			bg := pal.Control.Lerp(pal.ControlHover, hoverProg)
			if e.focused {
				bg = pal.LayerStrong
			}
			bevel := pal.Bevel
			if e.focused {
				bevel = gfx.Color{}
			}
			c.DrawFluentSurface(e.bounds, theme.RadiusControl, bg, pal.Stroke, bevel, th.Dark)
		}
	}

	// 2. Leading icon (e.g. search magnifying glass)
	if e.cfg.LeadingIcon != icons.None {
		offX, sz := e.leadingIconMetrics()
		icR := gfx.Rect{X: e.bounds.X + offX, Y: e.bounds.Y + (e.bounds.H-sz)*0.5, W: sz, H: sz}
		icCol := pal.Ink3
		if e.focused {
			if e.cfg.Borderless && len(e.runes) == 0 {
				icCol = pal.Ink2
			} else {
				icCol = pal.Accent
			}
		}
		icons.Draw(c, e.cfg.LeadingIcon, icR, icCol)
	}

	// 3. Text viewport (clipped)
	vp := e.textViewport()
	tl := e.ensureLayout(c.Device(), th)

	// Keycap hint for the field's shortcut, kept clear of the placeholder.
	placeholderW := vp.W
	if e.cfg.ShortcutHint != "" && !e.focused && len(e.runes) == 0 && len(e.imeComp) == 0 && !e.cfg.Multiline {
		st := gfx.TextStyle{Family: th.FontSans, Size: 10.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}
		tw, _ := c.Device().MeasureText(e.cfg.ShortcutHint, st, 200, 18)
		kw := float32(math.Ceil(float64(tw))) + 12
		kr := gfx.Rect{X: e.bounds.Right() - 8 - kw, Y: e.bounds.Y + (e.bounds.H-18)*0.5, W: kw, H: 18}
		if kr.X > vp.X+60 {
			c.StrokeRoundedRect(kr, 4, pal.StrokeStrong, 1)
			c.DrawText(e.cfg.ShortcutHint, kr, st, pal.Ink3)
			placeholderW = max(1, kr.X-8-vp.X)
		}
	}

	c.PushClip(vp)
	originY := vp.Y - scrollY
	if !e.cfg.Multiline {
		originY = vp.Y + (vp.H-e.lineH)*0.5
	}
	originX := vp.X - e.scrollX

	// Placeholder
	if len(e.runes) == 0 && len(e.imeComp) == 0 && e.cfg.Placeholder != "" {
		c.DrawText(e.cfg.Placeholder, gfx.Rect{X: vp.X, Y: originY, W: placeholderW, H: max(e.lineH, vp.H)}, gfx.TextStyle{
			Family:      th.FontSans,
			Size:        e.cfg.FontSize,
			Wrap:        e.cfg.Multiline,
			Ellipsis:    !e.cfg.Multiline,
			LineSpacing: e.cfg.FontSize * theme.LineHeight,
		}, pal.Ink3)
	}

	// Selection rectangles (cached in layout-local space & viewport-culled for 60/120fps scrolling)
	if e.HasSelection() && tl != nil && len(e.imeComp) == 0 {
		lo, hi := e.selRange()
		if e.selCacheRect == nil || e.selCacheVer != e.layoutVer || e.selCacheW != e.layoutW || e.selCacheLo != lo || e.selCacheHi != hi {
			var uLo, uHi uint32
			if !e.cfg.Password && e.isAllBMP() {
				uLo = uint32(lo)
				uHi = uint32(hi)
			} else {
				disp, _, _ := e.displayRunes()
				uLo = runeIndexToUTF16(disp, lo)
				uHi = runeIndexToUTF16(disp, hi)
			}
			if rects, err := tl.HitTestTextRange(uLo, uHi-uLo, 0, 0); err == nil {
				e.selCacheRect = rects
				e.selCacheVer = e.layoutVer
				e.selCacheW = e.layoutW
				e.selCacheLo = lo
				e.selCacheHi = hi
			}
		}
		if len(e.selCacheRect) > 0 {
			selCol := pal.SelectionTextBg
			if !e.focused {
				selCol = pal.SelectionTextBg.MulAlpha(0.45)
			}
			vpTop := vp.Y - 4
			vpBot := vp.Bottom() + 4
			for _, rm := range e.selCacheRect {
				top := rm.Top + originY
				if top+rm.Height < vpTop || top > vpBot {
					continue
				}
				left := rm.Left + originX
				w := rm.Width
				if w < 5 {
					w = 6
				}
				if e.cfg.Multiline {
					c.FillRoundedRect(gfx.Rect{X: left, Y: top, W: w, H: max(rm.Height+0.5, 6)}, 2, selCol)
				} else {
					c.FillRoundedRect(gfx.Rect{X: left, Y: top + 0.5, W: w, H: max(rm.Height-1, 4)}, 2.5, selCol)
				}
			}
		}
	}

	e.drawHighlights(c, th, tl, vp, originX, originY)

	// Text content + IME pre-edit underline
	if tl != nil && (len(e.runes) > 0 || len(e.imeComp) > 0) {
		c.DrawTextLayout(gfx.Point{X: originX, Y: originY}, tl, pal.Ink)
		if len(e.imeComp) > 0 {
			disp, compStart, compLen := e.displayRunes()
			if compLen > 0 {
				uStart := runeIndexToUTF16(disp, compStart)
				uLen := runeIndexToUTF16(disp, compStart+compLen) - uStart
				if rects, err := tl.HitTestTextRange(uStart, uLen, originX, originY); err == nil {
					for _, rm := range rects {
						c.Line(rm.Left, rm.Top+rm.Height-1, rm.Left+rm.Width, rm.Top+rm.Height-1, pal.Accent, 1.5, false)
					}
				}
			}
		}
	}

	// Caret (shown when focused; subtly rendered in ReadOnly viewers so click/Shift+Arrow placement is crisp)
	if e.focused && (!e.cfg.ReadOnly || !e.HasSelection()) {
		elapsed := now.Sub(e.blinkBase)
		phase := (elapsed / (530 * time.Millisecond)) % 2
		if phase == 0 {
			cx, cy, ch := e.caretOriginDIP(c.Device(), th)
			if cx > vp.Right()-1.5 && cx <= vp.Right()+0.5 {
				cx = vp.Right() - 1.5
			}
			c.FillRoundedRect(gfx.Rect{X: cx, Y: cy + 1, W: 1.5, H: max(ch-2, 10)}, 0.75, pal.Accent)
		}
		// Keep gentle blink cadence only while focused.
		// Note: we don't spin VSync every frame for a 530ms blink unless another
		// animation is active; window triggers blink invalidation on timer if needed.
	}
	c.PopClip()

	// 4. Trailing clear / password visibility button
	if e.hasClearBtn() {
		br := e.trailingBtnRect()
		if e.clearHot {
			c.FillRoundedRect(br, 4, pal.HoverStrong)
		}
		icons.Draw(c, icons.Close, br.Inset(5, 5), pal.Ink2)
	} else if e.cfg.PasswordEye {
		br := e.trailingBtnRect()
		if e.eyeHot {
			c.FillRoundedRect(br, 4, pal.HoverStrong)
		}
		ic := icons.Eye
		if e.revealPwd {
			ic = icons.EyeOff
		}
		icons.Draw(c, ic, br.Inset(4, 4), pal.Ink2)
	}

	// 5. Fluent animated focus accent bar (for editable inputs; ReadOnly viewers use a full perimeter focus border)
	if !e.cfg.Borderless && !e.cfg.ReadOnly && focusProg > 0.01 {
		barW := (e.bounds.W - 6) * focusProg
		barX := e.bounds.X + (e.bounds.W-barW)*0.5
		c.FillRoundedRect(gfx.Rect{X: barX, Y: e.bounds.Bottom() - 2, W: barW, H: 2}, 1, pal.Accent)
	}

	// 6. Multiline overlay scrollbar (aligned flush to e.bounds right edge, not inset vp!)
	if e.cfg.Multiline {
		barVP := gfx.Rect{X: e.bounds.X, Y: vp.Y, W: e.bounds.W, H: vp.H}
		if thumb, ok := e.scroller.ThumbRect(barVP); ok {
			op, _ := e.scroller.BarState()
			col := pal.ScrollThumb
			if thumb.W > 5 {
				col = pal.ScrollThumbHover
			}
			c.FillRoundedRect(thumb, thumb.W*0.5, col.MulAlpha(op))
		}
	}

	return keep
}

func (e *Editor) wordBoundsAt(idx int) (int, int) {
	if len(e.runes) == 0 {
		return 0, 0
	}
	idx = min(max(idx, 0), len(e.runes)-1)
	cls := charClass(e.runes[idx])
	lo, hi := idx, idx+1
	for lo > 0 && charClass(e.runes[lo-1]) == cls {
		lo--
	}
	for hi < len(e.runes) && charClass(e.runes[hi]) == cls {
		hi++
	}
	return lo, hi
}

func (e *Editor) selectWordAt(idx int) {
	e.anchor, e.caret = e.wordBoundsAt(idx)
}

func (e *Editor) selectLineAt(idx int) {
	e.anchor = lineStart(e.runes, idx)
	e.caret = lineEnd(e.runes, idx)
}

func charClass(r rune) int {
	switch {
	case unicode.IsSpace(r):
		return 0
	case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_':
		return 1
	default:
		return 2
	}
}

func prevWordBoundary(rs []rune, i int) int {
	if i <= 0 {
		return 0
	}
	i--
	for i > 0 && unicode.IsSpace(rs[i]) {
		i--
	}
	cls := charClass(rs[i])
	for i > 0 && charClass(rs[i-1]) == cls {
		i--
	}
	return i
}

func nextWordBoundary(rs []rune, i int) int {
	n := len(rs)
	if i >= n {
		return n
	}
	cls := charClass(rs[i])
	for i < n && charClass(rs[i]) == cls {
		i++
	}
	for i < n && unicode.IsSpace(rs[i]) {
		i++
	}
	return i
}

func lineStart(rs []rune, i int) int {
	for i > 0 && rs[i-1] != '\n' {
		i--
	}
	return i
}

func lineEnd(rs []rune, i int) int {
	for i < len(rs) && rs[i] != '\n' {
		i++
	}
	return i
}

func runeIndexToUTF16(rs []rune, idx int) uint32 {
	if idx > len(rs) {
		idx = len(rs)
	}
	var u uint32
	for _, r := range rs[:idx] {
		if r > 0xFFFF {
			u += 2
		} else {
			u++
		}
	}
	return u
}

func utf16IndexToRune(rs []rune, uTarget uint32) int {
	var u uint32
	for i, r := range rs {
		if u >= uTarget {
			return i
		}
		if r > 0xFFFF {
			u += 2
		} else {
			u++
		}
	}
	return len(rs)
}

func writeClipboardAsync(s string) {
	winclip.SetTextAsync(s, winclip.WriteOptions{}, nil)
}

func readClipboardSync() string {
	ch := make(chan string, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		s, _ := winclip.Text(ctx)
		ch <- s
	}()
	return <-ch
}
