//go:build windows

package ui

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/launcher"
)

const (
	// findMaxMatches caps how many matches a find collects in one file.
	findMaxMatches = 10000
	// findMaxHighlights caps how many matches are painted in the shown part of the file.
	findMaxHighlights = 4000
	// findBarH is the height of the find bar above the text preview.
	findBarH = float32(30)
)

// previewFind is Ctrl+F inside a text preview: it searches the whole file (up to
// launcher.MaxFindTextBytes, loaded when find opens) and, since the preview only lays out
// launcher.PreviewTextBytes at a time, moves the preview to the part of the file holding
// the current match.
type previewFind struct {
	open bool
	ed   *text.Editor

	openBt  widget.Button // magnifier in the preview header
	prevBt  widget.Button
	nextBt  widget.Button
	closeBt widget.Button
	statusR gfx.Rect

	// The whole file, loaded when find opens.
	path      string // file the text belongs to; "" until a load starts
	full      string
	fold      string // full with ASCII letters lower-cased, for case-insensitive search
	truncated bool   // the file goes on past launcher.MaxFindTextBytes
	loading   bool
	loadSeq   uint64

	query   string
	matches []int // byte offsets in full
	capped  bool
	cur     int

	// shown reports that the preview editor holds full[winLo:winHi] (after a line of
	// prefixRunes runes saying what is above) instead of the preview's own snippet.
	shown        bool
	winLo, winHi int
	prefixRunes  int
}

func (w *FileSearchWindow) initPreviewFind() {
	f := &w.find
	f.ed = text.New(text.Config{
		FontSize:    12.5,
		LeadingIcon: icons.Search,
		Placeholder: i18n.Tr("在预览中查找"),
		OnChange: func(string) {
			w.updateFindMatches()
		},
		OnEscape: func() {
			w.closeFind()
		},
	})
	f.openBt = widget.Button{Kind: widget.ButtonIcon, Icon: icons.Search, OnClick: func() { w.openFind() }}
	f.prevBt = widget.Button{Kind: widget.ButtonIcon, Icon: icons.ChevronUp, OnClick: func() { w.stepFind(-1) }}
	f.nextBt = widget.Button{Kind: widget.ButtonIcon, Icon: icons.ChevronDown, OnClick: func() { w.stepFind(1) }}
	f.closeBt = widget.Button{Kind: widget.ButtonIcon, Icon: icons.Close, OnClick: func() { w.closeFind() }}
}

func (w *FileSearchWindow) findButtons() []*widget.Button {
	return []*widget.Button{&w.find.openBt, &w.find.prevBt, &w.find.nextBt, &w.find.closeBt}
}

// resetFindBounds hides the find controls until the preview pane places them this frame.
func (w *FileSearchWindow) resetFindBounds() {
	for _, b := range w.findButtons() {
		b.Bounds = gfx.Rect{}
	}
	w.find.statusR = gfx.Rect{}
	if w.find.ed != nil {
		w.find.ed.SetBounds(gfx.Rect{})
	}
}

// previewFindPath is the file whose text the preview shows, or "" when it shows no text.
func (w *FileSearchWindow) previewFindPath() string {
	p := w.preview
	if p == nil || (p.Kind != launcher.PreviewText && p.Kind != launcher.PreviewCode) {
		return ""
	}
	it, ok := w.itemAt(w.selected)
	if !ok || it.Key != w.previewKey || it.IsDir {
		return ""
	}
	return it.CopyFilePath
}

// wantsPreviewFind reports whether Ctrl+F belongs to the preview: it shows text and has
// the keyboard, or its find bar has.
func (w *FileSearchWindow) wantsPreviewFind() bool {
	if w.previewFindPath() == "" {
		return false
	}
	return (w.previewEd != nil && w.previewEd.Focused()) || (w.find.ed != nil && w.find.ed.Focused())
}

func (w *FileSearchWindow) focusFind(th *theme.Theme) {
	if w.ed != nil && w.ed.Focused() {
		w.ed.Focus(w.win, false, th.ReducedMotion)
	}
	if w.previewEd != nil && w.previewEd.Focused() {
		w.previewEd.Focus(w.win, false, th.ReducedMotion)
	}
	w.find.ed.Focus(w.win, true, th.ReducedMotion)
}

// openFind shows the find bar for the previewed text file and loads the whole file.
func (w *FileSearchWindow) openFind() {
	path := w.previewFindPath()
	if path == "" {
		return
	}
	f := &w.find
	f.open = true
	w.focusFind(theme.Current())
	f.ed.SelectAll()
	w.loadFindText(path)
	if w.win != nil {
		w.win.Invalidate()
	}
}

// closeFind hides the find bar and its highlights and hands the keyboard back to the preview.
func (w *FileSearchWindow) closeFind() {
	f := &w.find
	if !f.open {
		return
	}
	f.open = false
	th := theme.Current()
	if f.ed.Focused() {
		f.ed.Focus(w.win, false, th.ReducedMotion)
		if w.previewFindPath() != "" {
			w.focusPreview(th)
		} else {
			w.focusSearchBox(th)
		}
	}
	if w.previewEd != nil {
		w.previewEd.SetHighlights(nil, -1)
	}
	if w.win != nil {
		w.win.Invalidate()
	}
}

// onPreviewTextChanged runs after the preview shows another file: an open find moves on
// to it, searching it for the same text.
func (w *FileSearchWindow) onPreviewTextChanged() {
	f := &w.find
	f.shown = false
	f.matches = f.matches[:0]
	f.cur = 0
	if !f.open {
		f.path, f.full, f.fold = "", "", ""
		return
	}
	path := w.previewFindPath()
	if path == "" {
		w.closeFind()
		return
	}
	w.loadFindText(path)
}

func (w *FileSearchWindow) loadFindText(path string) {
	f := &w.find
	if f.path == path && (f.loading || f.full != "") {
		w.updateFindMatches()
		return
	}
	f.path = path
	f.full, f.fold = "", ""
	f.loading = true
	f.loadSeq++
	seq := f.loadSeq
	go func() {
		s, truncated, ok := launcher.LoadPreviewText(path, launcher.MaxFindTextBytes)
		if !ok {
			s = ""
		}
		// The editor turns every "\r" into "\n"; doing it here keeps byte and rune offsets in
		// step with what the editor shows.
		s = strings.ReplaceAll(s, "\r", "\n")
		fold := asciiLower(s)
		Post(func() {
			if w.disposed || w.find.loadSeq != seq {
				return
			}
			f.loading = false
			f.full, f.fold, f.truncated = s, fold, truncated
			w.updateFindMatches()
			if w.shown() {
				w.win.Invalidate()
			}
		})
	}()
}

// asciiLower lower-cases ASCII letters only, so byte offsets stay those of s.
func asciiLower(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if c := b[j]; c >= 'A' && c <= 'Z' {
					b[j] = c + 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

// updateFindMatches searches the file for the query, keeping the current match on the
// first one at or after where the previous current match was.
func (w *FileSearchWindow) updateFindMatches() {
	f := &w.find
	anchor := 0
	if f.cur >= 0 && f.cur < len(f.matches) {
		anchor = f.matches[f.cur]
	} else if f.shown {
		anchor = f.winLo
	}
	f.query = f.ed.Text()
	f.matches = f.matches[:0]
	f.capped = false
	f.cur = 0
	if f.query != "" && f.full != "" {
		q := asciiLower(f.query)
		for off := 0; ; {
			i := strings.Index(f.fold[off:], q)
			if i < 0 {
				break
			}
			if len(f.matches) == findMaxMatches {
				f.capped = true
				break
			}
			f.matches = append(f.matches, off+i)
			off += i + len(q)
		}
		for i, m := range f.matches {
			if m >= anchor {
				f.cur = i
				break
			}
		}
	}
	w.showFindMatch(false)
}

// stepFind moves the current match by delta, wrapping around the file.
func (w *FileSearchWindow) stepFind(delta int) {
	f := &w.find
	if !f.open || len(f.matches) == 0 {
		return
	}
	n := len(f.matches)
	f.cur = ((f.cur+delta)%n + n) % n
	w.showFindMatch(true)
}

// showFindMatch paints the matches in the shown part of the file and scrolls to the
// current one, moving the shown part first when the match lies outside it.
func (w *FileSearchWindow) showFindMatch(animate bool) {
	f := &w.find
	if w.previewEd == nil {
		return
	}
	if len(f.matches) == 0 {
		w.previewEd.SetHighlights(nil, -1)
		if w.win != nil {
			w.win.Invalidate()
		}
		return
	}
	m := f.matches[f.cur]
	qLen := len(f.query)
	if !f.shown || m < f.winLo || m+qLen > f.winHi {
		w.showFindWindow(m, m+qLen)
		animate = false
	}

	// Matches in the shown part, as rune ranges of the editor's text.
	first := 0
	for first < len(f.matches) && f.matches[first] < f.winLo {
		first++
	}
	// Keep the current match among the painted ones when there are too many.
	if f.cur-first >= findMaxHighlights {
		first = f.cur - findMaxHighlights/2
	}
	var ranges [][2]int
	curRange := -1
	runeAt, byteAt := f.prefixRunes, f.winLo
	for i := first; i < len(f.matches) && len(ranges) < findMaxHighlights; i++ {
		mo := f.matches[i]
		if mo+qLen > f.winHi {
			break
		}
		runeAt += utf8.RuneCountInString(f.full[byteAt:mo])
		byteAt = mo
		end := runeAt + utf8.RuneCountInString(f.full[mo:mo+qLen])
		if i == f.cur {
			curRange = len(ranges)
		}
		ranges = append(ranges, [2]int{runeAt, end})
	}
	w.previewEd.SetHighlights(ranges, curRange)
	if curRange >= 0 {
		w.previewEd.RevealRange(ranges[curRange][0], ranges[curRange][1], animate)
	}
	if w.win != nil {
		w.win.Invalidate()
	}
}

// showFindWindow puts the part of the file around bytes [lo, hi) into the preview editor.
func (w *FileSearchWindow) showFindWindow(lo, hi int) {
	f := &w.find
	full := f.full
	winLo, winHi := 0, len(full)
	if len(full) > launcher.PreviewTextBytes {
		winLo = lineStartNear(full, max(0, lo-launcher.PreviewTextBytes/3))
		winHi = lineEndNear(full, max(hi, min(len(full), winLo+launcher.PreviewTextBytes)))
	}
	var b strings.Builder
	if winLo > 0 {
		b.WriteString(i18n.Trf("… 上文 %d 行未显示", strings.Count(full[:winLo], "\n")))
		b.WriteByte('\n')
	}
	f.prefixRunes = utf8.RuneCountInString(b.String())
	b.WriteString(full[winLo:winHi])
	if winHi < len(full) || f.truncated {
		b.WriteString("\n")
		b.WriteString(i18n.Tr("… 下文未显示"))
	}
	w.previewEd.SetText(b.String())
	f.winLo, f.winHi = winLo, winHi
	f.shown = true
}

// lineStartNear moves i back to the start of its line, or only to a rune boundary when the
// line starts more than 4 KB earlier (minified files can be one long line).
func lineStartNear(s string, i int) int {
	if i <= 0 {
		return 0
	}
	floor := max(0, i-4096)
	if j := strings.LastIndexByte(s[floor:i], '\n'); j >= 0 {
		return floor + j + 1
	}
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}

// lineEndNear moves i forward to the end of its line (before the "\n"), or only to a rune
// boundary when the line ends more than 4 KB later.
func lineEndNear(s string, i int) int {
	if i >= len(s) {
		return len(s)
	}
	ceil := min(len(s), i+4096)
	if j := strings.IndexByte(s[i:ceil], '\n'); j >= 0 {
		return i + j
	}
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return i
}

// findStatus is the "3/120" label of the find bar.
func (w *FileSearchWindow) findStatus() string {
	f := &w.find
	switch {
	case f.loading:
		return i18n.Tr("读取中…")
	case f.query == "":
		return ""
	case len(f.matches) == 0:
		return i18n.Tr("无结果")
	case f.capped:
		return fmt.Sprintf("%d/%d+", f.cur+1, len(f.matches))
	}
	s := fmt.Sprintf("%d/%d", f.cur+1, len(f.matches))
	if f.truncated {
		s += " · " + i18n.Tr("仅前 8 MB")
	}
	return s
}

// drawFindBar lays out and draws the find bar in r.
func (w *FileSearchWindow) drawFindBar(c *gfx.Canvas, th *theme.Theme, r gfx.Rect, now time.Time) bool {
	f := &w.find
	pal := th.Palette
	keep := false
	const btn = float32(28)
	y := r.Y + (r.H-btn)*0.5
	f.closeBt.Bounds = gfx.Rect{X: r.Right() - btn, Y: y, W: btn, H: btn}
	f.nextBt.Bounds = gfx.Rect{X: f.closeBt.Bounds.X - btn - 2, Y: y, W: btn, H: btn}
	f.prevBt.Bounds = gfx.Rect{X: f.nextBt.Bounds.X - btn - 2, Y: y, W: btn, H: btn}
	has := len(f.matches) > 0
	f.prevBt.Disabled = !has
	f.nextBt.Disabled = !has

	status := w.findStatus()
	stSt := gfx.TextStyle{Family: th.FontSans, Size: 11.5, Align: gfx.AlignTrailing, VAlign: gfx.VAlignCenter, Tabular: true}
	stW := float32(0)
	if status != "" {
		tw, _ := c.Device().MeasureText(status, stSt, 200, r.H)
		stW = tw + 4
	}
	f.statusR = gfx.Rect{X: f.prevBt.Bounds.X - 8 - stW, Y: r.Y, W: stW, H: r.H}
	f.ed.SetBounds(gfx.Rect{X: r.X, Y: r.Y, W: max(60, f.statusR.X-8-r.X), H: r.H})
	if f.ed.Draw(c, th, now) {
		keep = true
	}
	if status != "" {
		col := pal.Ink2
		if f.query != "" && !f.loading && len(f.matches) == 0 {
			col = pal.Danger
		}
		c.DrawText(status, f.statusR, stSt, col)
	}
	for _, b := range []*widget.Button{&f.prevBt, &f.nextBt, &f.closeBt} {
		if b.Draw(c, th, now) {
			keep = true
		}
	}
	return keep
}

// findTooltip shows the tooltip of the find control under (x, y), if any.
func (w *FileSearchWindow) findTooltip(x, y float32, now time.Time) bool {
	f := &w.find
	switch {
	case !f.openBt.Bounds.Empty() && f.openBt.Bounds.Contains(x, y):
		w.setTipWithShortcut(i18n.Tr("在预览中查找"), "Ctrl+F", f.openBt.Bounds, now)
	case !f.prevBt.Bounds.Empty() && f.prevBt.Bounds.Contains(x, y):
		w.setTipWithShortcut(i18n.Tr("上一个"), "Shift+Enter", f.prevBt.Bounds, now)
	case !f.nextBt.Bounds.Empty() && f.nextBt.Bounds.Contains(x, y):
		w.setTipWithShortcut(i18n.Tr("下一个"), "Enter", f.nextBt.Bounds, now)
	case !f.closeBt.Bounds.Empty() && f.closeBt.Bounds.Contains(x, y):
		w.setTipWithShortcut(i18n.Tr("关闭查找"), "Esc", f.closeBt.Bounds, now)
	default:
		return false
	}
	return true
}

// findStep is the direction Enter / F3 moves the current match: back with Shift.
func findStep(shift bool) int {
	if shift {
		return -1
	}
	return 1
}
