//go:build windows

package text

import (
	"time"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
)

// highlights marks rune ranges painted behind the text, such as find matches.
type highlights struct {
	ranges  [][2]int
	current int // index into ranges painted as the current match; -1 for none
	ver     uint64

	// Hit-test rectangles in layout space, rebuilt when the ranges or the layout change.
	cacheVer    uint64
	cacheLayout uint64
	cacheW      float32
	rects       []com.DWRITE_HIT_TEST_METRICS
	rectCur     []bool

	// A range to scroll into view at the next Draw, once the layout exists.
	revealLo, revealHi int
	revealPending      bool
	revealAnimate      bool
}

// SetHighlights paints the rune ranges [start, end) behind the text; ranges[current] (if
// current is in range) is painted as the current match. Nil clears them.
func (e *Editor) SetHighlights(ranges [][2]int, current int) {
	e.hl.ranges = append(e.hl.ranges[:0], ranges...)
	e.hl.current = current
	e.hl.ver++
}

// RevealRange scrolls a multiline editor so that the rune range [start, end) is in view,
// placing it about a third of the way down when it has to move.
func (e *Editor) RevealRange(start, end int, animate bool) {
	e.hl.revealLo, e.hl.revealHi = start, max(start, end)
	e.hl.revealPending = true
	e.hl.revealAnimate = animate
}

// ScrollOffset is the vertical scroll position of a multiline editor, in DIPs.
func (e *Editor) ScrollOffset() float32 { return e.scroller.Target() }

func (e *Editor) utf16Range(lo, hi int) (uint32, uint32) {
	n := len(e.runes)
	lo, hi = max(0, min(lo, n)), max(0, min(hi, n))
	if e.isAllBMP() {
		return uint32(lo), uint32(hi)
	}
	return runeIndexToUTF16(e.runes, lo), runeIndexToUTF16(e.runes, hi)
}

// applyReveal resolves a pending RevealRange against the current layout.
func (e *Editor) applyReveal(tl *com.IDWriteTextLayout, now time.Time, reducedMotion bool) {
	if !e.hl.revealPending || tl == nil || !e.cfg.Multiline {
		return
	}
	e.hl.revealPending = false
	uLo, uHi := e.utf16Range(e.hl.revealLo, e.hl.revealHi)
	rects, err := tl.HitTestTextRange(uLo, max(1, uHi-uLo), 0, 0)
	if err != nil || len(rects) == 0 {
		return
	}
	top, bottom := rects[0].Top, rects[0].Top+rects[0].Height
	vp := e.textViewport()
	off := e.scroller.Target()
	if top >= off+4 && bottom <= off+vp.H-4 {
		return
	}
	target := max(0, min(e.scroller.MaxOffset(), top-vp.H/3))
	if e.hl.revealAnimate {
		e.scroller.ScrollTo(target, true, now, reducedMotion)
	} else {
		e.scroller.SetImmediate(target)
	}
}

// drawHighlights paints the highlighted ranges in the text's coordinate space.
func (e *Editor) drawHighlights(c *gfx.Canvas, th *theme.Theme, tl *com.IDWriteTextLayout, vp gfx.Rect, originX, originY float32) {
	if len(e.hl.ranges) == 0 || tl == nil {
		return
	}
	if e.hl.rects == nil || e.hl.cacheVer != e.hl.ver || e.hl.cacheLayout != e.layoutVer || e.hl.cacheW != e.layoutW {
		e.hl.rects = e.hl.rects[:0]
		e.hl.rectCur = e.hl.rectCur[:0]
		for i, r := range e.hl.ranges {
			uLo, uHi := e.utf16Range(r[0], r[1])
			if uHi <= uLo {
				continue
			}
			rects, err := tl.HitTestTextRange(uLo, uHi-uLo, 0, 0)
			if err != nil {
				continue
			}
			for _, rm := range rects {
				e.hl.rects = append(e.hl.rects, rm)
				e.hl.rectCur = append(e.hl.rectCur, i == e.hl.current)
			}
		}
		if e.hl.rects == nil {
			e.hl.rects = []com.DWRITE_HIT_TEST_METRICS{}
		}
		e.hl.cacheVer = e.hl.ver
		e.hl.cacheLayout = e.layoutVer
		e.hl.cacheW = e.layoutW
	}
	pal := th.Palette
	other := pal.Accent.WithAlpha(0.22)
	cur := pal.Accent.WithAlpha(0.55)
	vpTop, vpBot := vp.Y-4, vp.Bottom()+4
	for i, rm := range e.hl.rects {
		top := rm.Top + originY
		if top+rm.Height < vpTop || top > vpBot {
			continue
		}
		col := other
		if e.hl.rectCur[i] {
			col = cur
		}
		c.FillRoundedRect(gfx.Rect{X: rm.Left + originX, Y: top, W: max(rm.Width, 4), H: max(rm.Height+0.5, 6)}, 2, col)
	}
}
