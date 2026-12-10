//go:build windows

package pin

import (
	"image"
	"math"
	"strings"
	"time"
	"unicode"

	"SnipGlyph/internal/annotate"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/ocr"
	"SnipGlyph/internal/winclip"
)

type pinOCRWord struct {
	Text    string
	LineIdx int
	Box     annotate.RectF
}

type pinMarkupKind uint8

const (
	markupHighlight pinMarkupKind = iota + 1
	markupUnderline
	markupWavy
	markupStrike
)

type pinMarkupHit struct {
	id   string
	tip  string
	rect gfx.Rect
}

const pinMarkupBarH = 34

func quadToRectF(q ocr.Quad) annotate.RectF {
	minX, minY := q[0].X, q[0].Y
	maxX, maxY := q[0].X, q[0].Y
	for i := 1; i < 4; i++ {
		if q[i].X < minX {
			minX = q[i].X
		}
		if q[i].Y < minY {
			minY = q[i].Y
		}
		if q[i].X > maxX {
			maxX = q[i].X
		}
		if q[i].Y > maxY {
			maxY = q[i].Y
		}
	}
	return annotate.RectF{X: minX, Y: minY, W: max(1, maxX-minX), H: max(1, maxY-minY)}
}

func buildPinOCRWords(res ocr.Result) []pinOCRWord {
	var out []pinOCRWord
	for li, ln := range res.Lines {
		if len(ln.Words) > 0 {
			for _, w := range ln.Words {
				if strings.TrimSpace(w.Text) == "" {
					continue
				}
				out = append(out, pinOCRWord{
					Text:    w.Text,
					LineIdx: li,
					Box:     quadToRectF(w.Box),
				})
			}
			continue
		}
		if strings.TrimSpace(ln.Text) != "" {
			out = append(out, pinOCRWord{
				Text:    ln.Text,
				LineIdx: li,
				Box:     quadToRectF(ln.Box),
			})
		}
	}
	return out
}

func hitTestPinOCRWords(words []pinOCRWord, bx, by float32) int {
	for i, w := range words {
		if bx >= w.Box.X-2 && bx <= w.Box.X+w.Box.W+2 && by >= w.Box.Y-2 && by <= w.Box.Y+w.Box.H+2 {
			return i
		}
	}
	return -1
}

func nearestPinOCRWord(words []pinOCRWord, bx, by float32) int {
	if idx := hitTestPinOCRWords(words, bx, by); idx >= 0 {
		return idx
	}
	best := -1
	bestD := float64(math.MaxFloat64)
	for i, w := range words {
		cx := w.Box.X + w.Box.W*0.5
		cy := w.Box.Y + w.Box.H*0.5
		dx := float64(bx - cx)
		dy := float64(by-cy) * 2.5
		d := dx*dx + dy*dy
		if d < bestD {
			bestD = d
			best = i
		}
	}
	return best
}

func isCJKRune(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

func joinPinOCRRange(words []pinOCRWord, start, end int) string {
	if len(words) == 0 || start < 0 || end < start || end >= len(words) {
		return ""
	}
	var sb strings.Builder
	for i := start; i <= end; i++ {
		w := words[i]
		if i > start {
			prev := words[i-1]
			if w.LineIdx != prev.LineIdx {
				sb.WriteByte('\n')
			} else {
				prevRunes := []rune(prev.Text)
				curRunes := []rune(w.Text)
				if len(prevRunes) > 0 && len(curRunes) > 0 && (!isCJKRune(prevRunes[len(prevRunes)-1]) || !isCJKRune(curRunes[0])) {
					sb.WriteByte(' ')
				}
			}
		}
		sb.WriteString(w.Text)
	}
	return sb.String()
}

func lineBoundsForRange(words []pinOCRWord, start, end int) []annotate.RectF {
	if len(words) == 0 || start < 0 || end < start || end >= len(words) {
		return nil
	}
	var rects []annotate.RectF
	curLine := -1
	for i := start; i <= end; i++ {
		w := words[i]
		if w.LineIdx != curLine || len(rects) == 0 {
			curLine = w.LineIdx
			rects = append(rects, w.Box)
		} else {
			last := &rects[len(rects)-1]
			x0 := min(last.X, w.Box.X)
			y0 := min(last.Y, w.Box.Y)
			x1 := max(last.X+last.W, w.Box.X+w.Box.W)
			y1 := max(last.Y+last.H, w.Box.Y+w.Box.H)
			*last = annotate.RectF{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}
		}
	}
	return rects
}

func markupTagFor(kind pinMarkupKind, r annotate.RectF) string {
	return string([]byte{'m', 'k', byte('0' + kind)}) +
		":" + intStr(int(math.Round(float64(r.X)))) +
		"," + intStr(int(math.Round(float64(r.Y)))) +
		"," + intStr(int(math.Round(float64(r.W))))
}

func intStr(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [16]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func toggleOCRQuickMarkup(doc *annotate.Document, words []pinOCRWord, start, end int, kind pinMarkupKind) bool {
	if doc == nil {
		return false
	}
	lines := lineBoundsForRange(words, start, end)
	if len(lines) == 0 {
		return false
	}
	tagSet := make(map[string]bool, len(lines))
	for _, r := range lines {
		tagSet[markupTagFor(kind, r)] = true
	}

	var matchedIDs []uint64
	for _, it := range doc.Items {
		if it.Comment != "" && tagSet[it.Comment] {
			matchedIDs = append(matchedIDs, it.ID)
		}
	}
	if len(matchedIDs) > 0 {
		doc.SaveUndo()
		keep := doc.Items[:0]
		rm := make(map[uint64]bool, len(matchedIDs))
		for _, id := range matchedIDs {
			rm[id] = true
		}
		for _, it := range doc.Items {
			if !rm[it.ID] {
				keep = append(keep, it)
			}
		}
		doc.Items = keep
		return false
	}

	added := make([]*annotate.Item, 0, len(lines))
	for _, r := range lines {
		tag := markupTagFor(kind, r)
		var it *annotate.Item
		switch kind {
		case markupHighlight:
			it = &annotate.Item{
				Tool:            annotate.ToolHighlighter,
				HighlighterMode: annotate.HighlighterRect,
				Blend:           annotate.BlendMultiply,
				Color:           annotate.Color{R: 255, G: 230, B: 64, A: 145},
				Opacity:         1,
				Rect:            r,
				Comment:         tag,
			}
		case markupUnderline:
			y := r.Y + r.H + 1
			it = &annotate.Item{
				Tool:        annotate.ToolBrokenLine,
				Dash:        annotate.DashSolid,
				Color:       annotate.Color{R: 229, G: 57, B: 53, A: 245},
				Opacity:     1,
				StrokeWidth: max(2, r.H*0.11),
				Points:      []annotate.Pt{{X: r.X, Y: y}, {X: r.X + r.W, Y: y}},
				Comment:     tag,
			}
		case markupWavy:
			y := r.Y + r.H + 1.5
			it = &annotate.Item{
				Tool:        annotate.ToolBrokenLine,
				Dash:        annotate.DashWavy,
				Color:       annotate.Color{R: 230, G: 81, B: 0, A: 245},
				Opacity:     1,
				StrokeWidth: max(2, r.H*0.10),
				Points:      []annotate.Pt{{X: r.X, Y: y}, {X: r.X + r.W, Y: y}},
				Comment:     tag,
			}
		case markupStrike:
			y := r.Y + r.H*0.54
			it = &annotate.Item{
				Tool:        annotate.ToolBrokenLine,
				Dash:        annotate.DashSolid,
				Color:       annotate.Color{R: 211, G: 47, B: 47, A: 235},
				Opacity:     1,
				StrokeWidth: max(2, r.H*0.10),
				Points:      []annotate.Pt{{X: r.X, Y: y}, {X: r.X + r.W, Y: y}},
				Comment:     tag,
			}
		}
		if it != nil {
			added = append(added, it)
		}
	}
	doc.AddAll(added) // one undo step for the whole markup
	return true
}

func (p *PinWindow) triggerBackgroundOCR() {
	if p.rec.Kind != KindImage || p.rec.State == StateHidden || p.baseImg == nil || p.ocrRunning || p.ocrReady || p.mgr == nil || p.mgr.opts.OnOCRResult == nil {
		return
	}
	p.ocrRunning = true
	p.ocrGen++
	gen := p.ocrGen
	imgSnap := p.baseImg
	sem := p.mgr.ocrSem
	ocrFn := p.mgr.opts.OnOCRResult
	go func() {
		if sem != nil {
			sem <- struct{}{}
			defer func() { <-sem }()
		}
		res, err := ocrFn(imgSnap)
		host.Post(func() {
			if p.ocrGen != gen {
				return
			}
			p.ocrRunning = false
			if p.win == nil || p.win.Closed() || err != nil {
				return
			}
			p.ocrWords = buildPinOCRWords(res)
			p.ocrReady = true
			p.ocrSelStart = -1
			p.ocrSelEnd = -1
			p.win.Invalidate()
		})
	}()
}

func (p *PinWindow) hasOCRSelection() bool {
	return p.ocrReady && p.ocrSelStart >= 0 && p.ocrSelEnd >= p.ocrSelStart && p.ocrSelEnd < len(p.ocrWords)
}

func (p *PinWindow) clearOCRSelection() {
	p.ocrSelStart = -1
	p.ocrSelEnd = -1
	p.closeMarkupBar()
	if p.win != nil {
		p.win.Invalidate()
	}
}

func (p *PinWindow) hitTestOCRWordDIP(xDIP, yDIP float32) int {
	if !p.ocrReady || len(p.ocrWords) == 0 {
		return -1
	}
	bx, by := p.mapPinToBaseCoords(xDIP, yDIP)
	return hitTestPinOCRWords(p.ocrWords, bx, by)
}

func (p *PinWindow) nearestOCRWordDIP(xDIP, yDIP float32) int {
	if !p.ocrReady || len(p.ocrWords) == 0 {
		return -1
	}
	bx, by := p.mapPinToBaseCoords(xDIP, yDIP)
	return nearestPinOCRWord(p.ocrWords, bx, by)
}

func (p *PinWindow) drawOCRSelectionOverlay(c *gfx.Canvas, th *theme.Theme) {
	if !p.hasOCRSelection() {
		return
	}
	selBg := th.Palette.SelectionTextBg
	for _, r := range lineBoundsForRange(p.ocrWords, p.ocrSelStart, p.ocrSelEnd) {
		dr := p.mapBaseBoxToPinDIP(r, 1.0)
		c.FillRoundedRect(dr, 2.5, selBg)
	}
}

func (p *PinWindow) copySelectedOCRText() {
	if !p.hasOCRSelection() {
		return
	}
	txt := joinPinOCRRange(p.ocrWords, p.ocrSelStart, p.ocrSelEnd)
	if txt == "" {
		return
	}
	winclip.SetTextAsync(txt, winclip.WriteOptions{}, func(err error) {
		p.reportCopyResult(i18n.Tr("已复制选中文字"), err)
	})
	p.clearOCRSelection()
}

func (p *PinWindow) showMarkupBar() {
	if !p.hasOCRSelection() || p.win == nil || p.win.Closed() {
		return
	}
	if p.markupBar != nil && !p.markupBar.Closed() {
		p.repositionMarkupBar()
		p.markupBar.Invalidate()
		return
	}
	th := theme.Current()
	barW := 5*28 + 12
	w, err := host.NewWindow(host.WindowConfig{
		Title:       "SnipGlyph Quick Markup",
		WidthDIP:    barW,
		HeightDIP:   pinMarkupBarH,
		Frameless:   true,
		PopupStyle:  true,
		ToolWindow:  true,
		OwnedHidden: true,
		TopMost:     true,
		Backdrop:    host.BackdropAcrylic,
		Dark:        th.Dark,
		Round:       host.RoundDefault,
		OnRender:    p.renderMarkupBar,
		OnEvent:     p.handleMarkupBarEvent,
	})
	if err != nil {
		return
	}
	p.markupBar = w
	p.repositionMarkupBar()
	w.Show(false)
}

func (p *PinWindow) closeMarkupBar() {
	if p.markupBar != nil {
		p.markupBar.Close()
		p.markupBar = nil
	}
	p.markupHot = ""
}

func (p *PinWindow) repositionMarkupBar() {
	if p.markupBar == nil || p.markupBar.Closed() || p.win == nil || !p.hasOCRSelection() {
		return
	}
	lines := lineBoundsForRange(p.ocrWords, p.ocrSelStart, p.ocrSelEnd)
	if len(lines) == 0 {
		return
	}
	firstDIP := p.mapBaseBoxToPinDIP(lines[0], 0)
	lastDIP := p.mapBaseBoxToPinDIP(lines[len(lines)-1], 0)
	wb := p.win.BoundsPx()
	sc := float32(p.win.DPI()) / 96.0
	bw := int(float32(5*28+12) * sc)
	bh := int(float32(pinMarkupBarH) * sc)
	gap := int(6 * sc)
	cx := wb.Min.X + int((firstDIP.X+firstDIP.W*0.5)*sc)
	x := cx - bw/2
	y := wb.Min.Y + int(firstDIP.Y*sc) - bh - gap
	if y < 8 {
		y = wb.Min.Y + int(lastDIP.Bottom()*sc) + gap
	}
	p.markupBar.SetBoundsPx(x, y, bw, bh)
}

func (p *PinWindow) renderMarkupBar(c *gfx.Canvas, _ time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	w, h := c.Width(), c.Height()
	c.DrawFluentSurface(gfx.Rect{W: w, H: h}, 7, pal.Flyout, pal.StrokeStrong, pal.Bevel, th.Dark)

	p.markupHits = p.markupHits[:0]
	x := float32(6)
	defs := []struct {
		id  string
		tip string
		ic  icons.ID
	}{
		{"hl", i18n.Tr("高亮"), icons.Highlighter},
		{"ul", i18n.Tr("下划线"), icons.LineStraight},
		{"wv", i18n.Tr("波浪线"), icons.Pencil},
		{"st", i18n.Tr("删除线"), icons.Text},
		{"cp", i18n.Tr("复制"), icons.Copy},
	}
	for _, d := range defs {
		r := gfx.Rect{X: x, Y: 4, W: 26, H: h - 8}
		p.markupHits = append(p.markupHits, pinMarkupHit{id: d.id, tip: d.tip, rect: r})
		fg := pal.Ink2
		if p.markupHot == d.id {
			c.FillRoundedRect(r, 4, pal.HoverStrong)
			fg = pal.Ink
		}
		icons.Draw(c, d.ic, gfx.Rect{X: r.X + 6, Y: r.Y + (r.H-14)*0.5, W: 14, H: 14}, fg)
		x += 28
	}
	return false
}

func (p *PinWindow) handleMarkupBarEvent(ev host.Event) {
	if p.markupBar == nil {
		return
	}
	switch ev.Kind {
	case host.EventMouseMove:
		hot := ""
		var hit pinMarkupHit
		for _, h := range p.markupHits {
			if h.rect.Contains(ev.X, ev.Y) {
				hot = h.id
				hit = h
				break
			}
		}
		if hot != "" {
			p.markupBar.SetCursor(host.CursorHand)
		} else {
			p.markupBar.SetCursor(host.CursorArrow)
		}
		if hot != p.markupHot {
			p.markupHot = hot
			if hot != "" {
				wb := p.markupBar.BoundsPx()
				sc := float32(p.markupBar.DPI()) / 96.0
				widget.ShowPopupTooltip(image.Rect(
					wb.Min.X+int(hit.rect.X*sc), wb.Min.Y+int(hit.rect.Y*sc),
					wb.Min.X+int(hit.rect.Right()*sc), wb.Min.Y+int(hit.rect.Bottom()*sc),
				), hit.tip, "")
			} else {
				widget.HidePopupTooltip()
			}
			p.markupBar.Invalidate()
		}
	case host.EventMouseLeave:
		p.markupHot = ""
		widget.HidePopupTooltip()
		p.markupBar.Invalidate()
	case host.EventMouseDown:
		if ev.Button != host.ButtonLeft {
			return
		}
		widget.HidePopupTooltip()
		for _, h := range p.markupHits {
			if !h.rect.Contains(ev.X, ev.Y) {
				continue
			}
			switch h.id {
			case "hl":
				p.applyQuickOCRMarkup(markupHighlight)
			case "ul":
				p.applyQuickOCRMarkup(markupUnderline)
			case "wv":
				p.applyQuickOCRMarkup(markupWavy)
			case "st":
				p.applyQuickOCRMarkup(markupStrike)
			case "cp":
				p.copySelectedOCRText()
			}
			return
		}
	}
}

func (p *PinWindow) applyQuickOCRMarkup(kind pinMarkupKind) {
	if !p.hasOCRSelection() || p.doc == nil {
		return
	}
	toggleOCRQuickMarkup(p.doc, p.ocrWords, p.ocrSelStart, p.ocrSelEnd, kind)
	p.bmpDirty = true
	p.syncAnnotRecord()
	p.persistPin("quick_markup")
	if p.win != nil {
		p.win.Invalidate()
	}
}

var _ = time.Now
