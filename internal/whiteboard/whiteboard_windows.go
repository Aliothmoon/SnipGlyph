//go:build windows

package whiteboard

import (
	"image"
	"image/color"
	"math"
	"sync"
	"time"
	"unsafe"

	"SnipGlyph/internal/annotate"
	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/winapi"
)

func cursorPosPx() image.Point {
	var pt struct{ X, Y int32 }
	_, _, _ = winapi.GetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	return image.Pt(int(pt.X), int(pt.Y))
}

// Tool identifies the active drawing instrument on the transparent presentation overlay.
type Tool int

const (
	ToolLaser Tool = iota
	ToolPen
	ToolArrow
	ToolRect
	ToolHighlighter
)

// Callbacks notifies the host app when the whiteboard closes.
type Callbacks struct {
	OnClose func()
}

type barHit struct {
	id   string
	tip  string
	rect gfx.Rect
}

var paletteColors = []color.NRGBA{
	{R: 239, G: 68, B: 68, A: 255},  // Crisp Red
	{R: 245, G: 158, B: 11, A: 255}, // Amber
	{R: 4, G: 133, B: 247, A: 255},  // Brand Blue
	{R: 16, G: 185, B: 129, A: 255}, // Emerald
}

// Overlay is a fullscreen transparent, topmost presentation whiteboard + laser pointer
// paired with a 42 DIP pure-Acrylic floating toolbar that supports click-through passthrough.
type Overlay struct {
	mu sync.Mutex
	cb Callbacks

	canvasWin *host.Window
	barWin    *host.Window

	doc         *annotate.Document
	laser       *LaserTrail
	tool        Tool
	colorIdx    int
	passthrough bool
	closed      bool

	drawing     bool
	draftItem   *annotate.Item
	barHovered  bool
	barHits     []barHit
	hotID       string
	renderItems []*annotate.Item
	laserSegs   []LaserSegment

	// Toolbar drag state
	barDragging bool
	dragStartX  int
	dragStartY  int
	winStartX   int
	winStartY   int
}

// Start opens the fullscreen transparent whiteboard on the active cursor monitor. UI thread.
func Start(cb Callbacks) (*Overlay, error) {
	th := theme.Current()
	mon := capture.VirtualScreen()
	// Center toolbar on the monitor currently holding the cursor (work area).
	pt := cursorPosPx()
	wa, dpi := host.WorkAreaForRect(image.Rect(pt.X, pt.Y, pt.X+1, pt.Y+1))
	if dpi <= 0 {
		dpi = 96
	}

	o := &Overlay{
		cb:       cb,
		doc:      annotate.NewDocument(),
		laser:    NewLaserTrail(),
		tool:     ToolLaser,
		colorIdx: 0,
	}

	var err error
	o.canvasWin, err = host.NewWindow(host.WindowConfig{
		Title:              "SnipGlyph Presentation Whiteboard",
		BoundsPx:           image.Rect(mon.Left, mon.Top, mon.Right, mon.Bottom),
		WidthDIP:           max(320, mon.Dx()),
		HeightDIP:          max(240, mon.Dy()),
		Frameless:          true,
		PopupStyle:         true,
		ToolWindow:         true,
		OwnedHidden:        true,
		TopMost:            true,
		DisableTransitions: true,
		Backdrop:           host.BackdropTransparent,
		Dark:               true,
		Round:              host.RoundNone,
		OnRender:           o.renderCanvas,
		OnEvent:            o.handleCanvasEvent,
	})
	if err != nil {
		return nil, err
	}
	o.canvasWin.SetBoundsPx(mon.Left, mon.Top, mon.Dx(), mon.Dy())

	const barW, barH = 448, 42
	o.barWin, err = host.NewWindow(host.WindowConfig{
		Title:      "SnipGlyph Whiteboard Toolbar",
		WidthDIP:   barW,
		HeightDIP:  barH,
		Frameless:  true,
		PopupStyle: true,
		ToolWindow: true,
		// Owned by the board so it stays in front of it: the board takes the top of the
		// z-order whenever it activates, and clicks on a toolbar behind it would draw.
		Owner:      o.canvasWin,
		TopMost:    true,
		NoActivate: true,
		Backdrop:   host.BackdropAcrylic,
		Dark:       th.Dark,
		Round:      host.RoundDefault,
		OnRender:   o.renderBar,
		OnEvent:    o.handleBarEvent,
		OnDestroy:  func() { widget.HidePopupTooltip() },
	})
	if err != nil {
		o.canvasWin.Close()
		return nil, err
	}

	scale := func(dip int) int { return int(float32(dip)*float32(dpi)/96.0 + 0.5) }
	bwPx, bhPx := scale(barW), scale(barH)
	bx := wa.Min.X + (wa.Dx()-bwPx)/2
	by := wa.Max.Y - bhPx - scale(24)
	o.barWin.SetBoundsPx(bx, by, bwPx, bhPx)

	o.canvasWin.Show(true)
	o.barWin.FadeShow(false, th.ReducedMotion)
	return o, nil
}

// Open reports whether the whiteboard windows are currently active.
func (o *Overlay) Open() bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return !o.closed && o.canvasWin != nil && !o.canvasWin.Closed()
}

// Close tears down both the transparent overlay and floating toolbar cleanly.
func (o *Overlay) Close() {
	if o == nil {
		return
	}
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return
	}
	o.closed = true
	cb := o.cb.OnClose
	cw, bw := o.canvasWin, o.barWin
	o.mu.Unlock()

	widget.HidePopupTooltip()
	if bw != nil && !bw.Closed() {
		bw.Close()
	}
	if cw != nil && !cw.Closed() {
		cw.Close()
	}
	if cb != nil {
		cb()
	}
}

func (o *Overlay) setPassthrough(on bool) {
	o.mu.Lock()
	o.passthrough = on
	if on {
		o.drawing = false
		o.draftItem = nil
		o.laser.End()
	}
	cw, bw := o.canvasWin, o.barWin
	o.mu.Unlock()

	if cw != nil && !cw.Closed() {
		cw.SetClickThrough(on)
		cw.Invalidate()
	}
	if bw != nil && !bw.Closed() {
		bw.Invalidate()
	}
}

func (o *Overlay) activeColor() color.NRGBA {
	if o.colorIdx >= 0 && o.colorIdx < len(paletteColors) {
		return paletteColors[o.colorIdx]
	}
	return paletteColors[0]
}

func (o *Overlay) handleCanvasEvent(ev host.Event) {
	switch ev.Kind {
	case host.EventKeyDown:
		switch ev.VK {
		case 0x1B: // Esc
			o.Close()
		case 'Z':
			if ev.Mods.Ctrl {
				o.mu.Lock()
				if ev.Mods.Shift {
					o.doc.Redo()
				} else {
					o.doc.Undo()
				}
				o.mu.Unlock()
				o.invalidateBoth()
			}
		case 'P', 0x09: // P or Tab toggles click-through
			o.mu.Lock()
			next := !o.passthrough
			o.mu.Unlock()
			o.setPassthrough(next)
		case 'C':
			if ev.Mods.Ctrl || ev.Mods.Alt {
				return // Ctrl+C is a copy, not "clear the board"
			}
			o.mu.Lock()
			o.doc.ClearAllUndoable()
			o.laser.Reset()
			o.mu.Unlock()
			o.invalidateBoth()
		case '1':
			o.selectTool(ToolLaser)
		case '2':
			o.selectTool(ToolPen)
		case '3':
			o.selectTool(ToolArrow)
		case '4':
			o.selectTool(ToolRect)
		case '5':
			o.selectTool(ToolHighlighter)
		}

	case host.EventMouseDown:
		if ev.Button != host.ButtonLeft {
			return
		}
		o.mu.Lock()
		if o.passthrough {
			o.mu.Unlock()
			return
		}
		o.drawing = true
		col := o.activeColor()
		pt := annotate.Pt{X: ev.X, Y: ev.Y}
		switch o.tool {
		case ToolLaser:
			o.laser.Begin(ev.X, ev.Y, time.Now())
		case ToolPen:
			o.draftItem = &annotate.Item{
				Tool:        annotate.ToolPencil,
				Color:       col,
				StrokeWidth: 3.5,
				Points:      []annotate.Pt{pt},
			}
		case ToolHighlighter:
			hlCol := col
			hlCol.A = 115
			o.draftItem = &annotate.Item{
				Tool:        annotate.ToolHighlighter,
				Color:       hlCol,
				StrokeWidth: 16,
				Points:      []annotate.Pt{pt},
			}
		case ToolArrow:
			o.draftItem = &annotate.Item{
				Tool:        annotate.ToolArrow,
				Color:       col,
				StrokeWidth: 3.5,
				Start:       pt,
				End:         pt,
			}
		case ToolRect:
			o.draftItem = &annotate.Item{
				Tool:        annotate.ToolGeometry,
				Color:       col,
				StrokeWidth: 3.0,
				Rect:        annotate.RectF{X: ev.X, Y: ev.Y, W: 0, H: 0},
				Start:       pt,
			}
		}
		o.mu.Unlock()
		if o.canvasWin != nil {
			o.canvasWin.SetCapture()
			o.canvasWin.Invalidate()
		}

	case host.EventMouseMove:
		o.mu.Lock()
		if !o.drawing {
			o.mu.Unlock()
			return
		}
		switch o.tool {
		case ToolLaser:
			o.laser.Add(ev.X, ev.Y, time.Now())
		case ToolPen, ToolHighlighter:
			if o.draftItem != nil {
				pts := o.draftItem.Points
				if n := len(pts); n == 0 || (ev.X-pts[n-1].X)*(ev.X-pts[n-1].X)+(ev.Y-pts[n-1].Y)*(ev.Y-pts[n-1].Y) >= 4 {
					o.draftItem.Points = append(o.draftItem.Points, annotate.Pt{X: ev.X, Y: ev.Y})
				}
			}
		case ToolArrow:
			if o.draftItem != nil {
				o.draftItem.End = annotate.Pt{X: ev.X, Y: ev.Y}
			}
		case ToolRect:
			if o.draftItem != nil {
				sx, sy := o.draftItem.Start.X, o.draftItem.Start.Y
				o.draftItem.Rect = annotate.RectF{
					X: min(sx, ev.X),
					Y: min(sy, ev.Y),
					W: float32(math.Abs(float64(ev.X - sx))),
					H: float32(math.Abs(float64(ev.Y - sy))),
				}
			}
		}
		o.mu.Unlock()
		if o.canvasWin != nil {
			o.canvasWin.Invalidate()
		}

	case host.EventMouseUp:
		if ev.Button != host.ButtonLeft {
			return
		}
		o.mu.Lock()
		if !o.drawing {
			o.mu.Unlock()
			return
		}
		o.drawing = false
		if o.tool == ToolLaser {
			o.laser.End()
		} else if o.draftItem != nil {
			keep := true
			switch o.tool {
			case ToolArrow:
				dx := o.draftItem.End.X - o.draftItem.Start.X
				dy := o.draftItem.End.Y - o.draftItem.Start.Y
				keep = dx*dx+dy*dy >= 16
			case ToolRect:
				keep = o.draftItem.Rect.W >= 4 && o.draftItem.Rect.H >= 4
			}
			if keep {
				o.doc.Add(o.draftItem) // Add saves the undo step
			}
			o.draftItem = nil
		}
		o.mu.Unlock()
		if o.canvasWin != nil {
			o.canvasWin.ReleaseCapture()
			o.canvasWin.Invalidate()
		}
	}
}

func (o *Overlay) selectTool(t Tool) {
	o.mu.Lock()
	o.tool = t
	wasPass := o.passthrough
	o.mu.Unlock()
	if wasPass {
		o.setPassthrough(false)
	}
	o.invalidateBoth()
}

func (o *Overlay) invalidateBoth() {
	if o.canvasWin != nil && !o.canvasWin.Closed() {
		o.canvasWin.Invalidate()
	}
	if o.barWin != nil && !o.barWin.Closed() {
		o.barWin.Invalidate()
	}
}

func (o *Overlay) renderCanvas(c *gfx.Canvas, now time.Time) bool {
	o.mu.Lock()
	o.renderItems = append(o.renderItems[:0], o.doc.Items...)
	if o.draftItem != nil {
		o.renderItems = append(o.renderItems, o.draftItem)
	}
	items := o.renderItems
	laserAlive := o.laser.Prune(now)
	o.laserSegs = o.laser.AppendSegments(o.laserSegs, now)
	segs := o.laserSegs
	hx, hy, ha, headOK := o.laser.Head(now)
	o.mu.Unlock()

	for _, it := range items {
		drawVectorItem(c, it)
	}

	// Render glowing red presentation laser trail.
	for _, seg := range segs {
		halo := gfx.RGBA(239, 68, 68, seg.Alpha*0.32)
		core := gfx.RGBA(255, 224, 224, seg.Alpha*0.95)
		c.Line(seg.X0, seg.Y0, seg.X1, seg.Y1, halo, seg.Width*2.6, true)
		c.Line(seg.X0, seg.Y0, seg.X1, seg.Y1, core, max(1.2, seg.Width*0.8), true)
	}
	if headOK && ha > 0.02 {
		c.FillCircle(hx, hy, 11, gfx.RGBA(239, 68, 68, ha*0.28))
		c.FillCircle(hx, hy, 5.5, gfx.RGBA(239, 68, 68, ha*0.92))
		c.FillCircle(hx, hy, 2.6, gfx.RGBA(255, 255, 255, ha))
	}

	return laserAlive
}

func drawVectorItem(c *gfx.Canvas, it *annotate.Item) {
	if it == nil {
		return
	}
	col := gfx.RGBA(it.Color.R, it.Color.G, it.Color.B, float32(it.Color.A)/255.0)
	switch it.Tool {
	case annotate.ToolPencil, annotate.ToolHighlighter:
		if len(it.Points) == 1 {
			c.FillCircle(it.Points[0].X, it.Points[0].Y, it.StrokeWidth*0.5, col)
			return
		}
		for i := 1; i < len(it.Points); i++ {
			p0, p1 := it.Points[i-1], it.Points[i]
			c.Line(p0.X, p0.Y, p1.X, p1.Y, col, it.StrokeWidth, true)
		}
	case annotate.ToolGeometry:
		r := gfx.Rect{X: it.Rect.X, Y: it.Rect.Y, W: it.Rect.W, H: it.Rect.H}
		if r.W > 1 && r.H > 1 {
			c.StrokeRoundedRect(r, 3, col, it.StrokeWidth)
		}
	case annotate.ToolArrow:
		x0, y0, x1, y1 := it.Start.X, it.Start.Y, it.End.X, it.End.Y
		dx, dy := float64(x1-x0), float64(y1-y0)
		dist := math.Hypot(dx, dy)
		if dist < 2 {
			return
		}
		c.Line(x0, y0, x1, y1, col, it.StrokeWidth, true)
		ang := math.Atan2(dy, dx)
		headLen := math.Min(20, math.Max(11, dist*0.24))
		spread := 0.48
		lx := x1 - float32(headLen*math.Cos(ang-spread))
		ly := y1 - float32(headLen*math.Sin(ang-spread))
		rx := x1 - float32(headLen*math.Cos(ang+spread))
		ry := y1 - float32(headLen*math.Sin(ang+spread))
		c.Line(x1, y1, lx, ly, col, it.StrokeWidth, true)
		c.Line(x1, y1, rx, ry, col, it.StrokeWidth, true)
	}
}

func (o *Overlay) handleBarEvent(ev host.Event) {
	switch ev.Kind {
	case host.EventMouseMove:
		if o.barDragging {
			pt := cursorPosPx()
			b := o.barWin.BoundsPx()
			o.barWin.SetBoundsPx(o.winStartX+(pt.X-o.dragStartX), o.winStartY+(pt.Y-o.dragStartY), b.Dx(), b.Dy())
			return
		}
		o.mu.Lock()
		wasHovered := o.barHovered
		o.barHovered = true
		hot := ""
		var hotHit barHit
		for _, h := range o.barHits {
			if h.rect.Contains(ev.X, ev.Y) {
				hot = h.id
				hotHit = h
				break
			}
		}
		changed := hot != o.hotID || !wasHovered
		o.hotID = hot
		o.mu.Unlock()
		if changed {
			if hot != "" && hotHit.tip != "" {
				b := o.barWin.BoundsPx()
				sc := float32(o.barWin.DPI()) / 96.0
				anchor := image.Rect(
					b.Min.X+int(hotHit.rect.X*sc),
					b.Min.Y+int(hotHit.rect.Y*sc),
					b.Min.X+int((hotHit.rect.X+hotHit.rect.W)*sc),
					b.Min.Y+int((hotHit.rect.Y+hotHit.rect.H)*sc),
				)
				widget.ShowPopupTooltip(anchor, hotHit.tip, "")
			} else {
				widget.HidePopupTooltip()
			}
			o.barWin.Invalidate()
		}

	case host.EventMouseLeave:
		o.mu.Lock()
		changed := o.barHovered || o.hotID != ""
		o.barHovered = false
		o.hotID = ""
		o.mu.Unlock()
		widget.HidePopupTooltip()
		if changed {
			o.barWin.Invalidate()
		}

	case host.EventMouseDown:
		if ev.Button != host.ButtonLeft {
			return
		}
		o.mu.Lock()
		clicked := ""
		for _, h := range o.barHits {
			if h.rect.Contains(ev.X, ev.Y) {
				clicked = h.id
				break
			}
		}
		o.mu.Unlock()
		if clicked != "" {
			o.invokeBarAction(clicked)
			return
		}
		// Drag toolbar by empty background.
		pt := cursorPosPx()
		b := o.barWin.BoundsPx()
		o.barDragging = true
		o.dragStartX, o.dragStartY = pt.X, pt.Y
		o.winStartX, o.winStartY = b.Min.X, b.Min.Y
		o.barWin.SetCapture()

	case host.EventMouseUp:
		if o.barDragging {
			o.barDragging = false
			o.barWin.ReleaseCapture()
		}
	}
}

func (o *Overlay) invokeBarAction(id string) {
	switch id {
	case "laser":
		o.selectTool(ToolLaser)
	case "pen":
		o.selectTool(ToolPen)
	case "arrow":
		o.selectTool(ToolArrow)
	case "rect":
		o.selectTool(ToolRect)
	case "hl":
		o.selectTool(ToolHighlighter)
	case "col0", "col1", "col2", "col3":
		o.mu.Lock()
		o.colorIdx = int(id[3] - '0')
		o.mu.Unlock()
		o.invalidateBoth()
	case "undo":
		o.mu.Lock()
		o.doc.Undo()
		o.mu.Unlock()
		o.invalidateBoth()
	case "clear":
		o.mu.Lock()
		o.doc.ClearAllUndoable()
		o.laser.Reset()
		o.mu.Unlock()
		o.invalidateBoth()
	case "pass":
		o.mu.Lock()
		next := !o.passthrough
		o.mu.Unlock()
		o.setPassthrough(next)
	case "close":
		o.Close()
	}
}

func (o *Overlay) renderBar(c *gfx.Canvas, _ time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	w, h := c.Width(), c.Height()

	o.mu.Lock()
	tool := o.tool
	colIdx := o.colorIdx
	pass := o.passthrough
	hovered := o.barHovered
	hot := o.hotID
	canUndo := o.doc.CanUndo()
	o.mu.Unlock()

	alpha := float32(1.0)
	if pass && !hovered {
		alpha = capture.DragHUDOpacity
	}

	c.DrawFluentSurface(
		gfx.Rect{W: w, H: h},
		8,
		pal.Flyout.WithAlpha(pal.Flyout.A*alpha),
		pal.StrokeStrong.WithAlpha(pal.StrokeStrong.A*alpha),
		pal.Bevel.WithAlpha(pal.Bevel.A*alpha),
		th.Dark,
	)

	var hits []barHit
	x := float32(8)
	const btnW, btnH = float32(30), float32(30)
	y := (h - btnH) * 0.5

	drawToolBtn := func(id, tip string, ic icons.ID, active, danger, disabled bool) {
		r := gfx.Rect{X: x, Y: y, W: btnW, H: btnH}
		hits = append(hits, barHit{id: id, tip: tip, rect: r})
		isHot := hot == id && !disabled
		bg := gfx.Color{}
		fg := pal.Ink
		if disabled {
			fg = pal.Ink3
		} else if active {
			bg = pal.Accent
			fg = pal.OnAccent
		} else if danger && isHot {
			bg = pal.Danger.WithAlpha(0.16)
			fg = pal.Danger
		} else if isHot {
			bg = pal.ControlHover
		}
		if bg.A > 0 {
			c.FillRoundedRect(r, 6, bg.WithAlpha(bg.A*alpha))
		}
		if ic == icons.None {
			// Crisp glowing dot icon for laser pointer.
			cx, cy := r.X+r.W*0.5, r.Y+r.H*0.5
			dotCol := gfx.RGBA(239, 68, 68, alpha)
			if active {
				dotCol = fg.WithAlpha(alpha)
			}
			c.FillCircle(cx, cy, 6.5, dotCol.WithAlpha(0.28*alpha))
			c.FillCircle(cx, cy, 3.4, dotCol)
		} else {
			icons.Draw(c, ic, r.Inset(7, 7), fg.WithAlpha(fg.A*alpha))
		}
		x += btnW + 3
	}

	drawDiv := func() {
		x += 3
		c.FillRect(gfx.Rect{X: x, Y: 10, W: 1, H: h - 20}, pal.Stroke.WithAlpha(pal.Stroke.A*alpha))
		x += 6
	}

	drawToolBtn("laser", i18n.Tr("激光笔")+" (1)", icons.None, !pass && tool == ToolLaser, false, false)
	drawToolBtn("pen", i18n.Tr("画笔")+" (2)", icons.Pencil, !pass && tool == ToolPen, false, false)
	drawToolBtn("arrow", i18n.Tr("箭头")+" (3)", icons.Arrow, !pass && tool == ToolArrow, false, false)
	drawToolBtn("rect", i18n.Tr("矩形")+" (4)", icons.Rect, !pass && tool == ToolRect, false, false)
	drawToolBtn("hl", i18n.Tr("荧光笔")+" (5)", icons.Highlighter, !pass && tool == ToolHighlighter, false, false)
	drawDiv()

	for i, pc := range paletteColors {
		id := string([]byte{'c', 'o', 'l', byte('0' + i)})
		r := gfx.Rect{X: x, Y: y + 4, W: 22, H: 22}
		hits = append(hits, barHit{id: id, rect: r})
		cx, cy := r.X+r.W*0.5, r.Y+r.H*0.5
		if i == colIdx {
			c.StrokeCircle(cx, cy, 8.5, pal.Ink.WithAlpha(0.85*alpha), 1.5)
		}
		c.FillCircle(cx, cy, 5.5, gfx.RGBA(pc.R, pc.G, pc.B, alpha))
		x += 24
	}
	drawDiv()

	drawToolBtn("undo", i18n.Tr("撤销")+" (Ctrl+Z)", icons.Undo, false, false, !canUndo)
	drawToolBtn("clear", i18n.Tr("清屏")+" (C)", icons.Trash, false, false, false)

	// Passthrough toggle pill (clear active state when mouse click-through is ON).
	passTip := i18n.Tr("穿透") + " (P)"
	if pass {
		passTip = i18n.Tr("已穿透") + " (P)"
	}
	drawToolBtn("pass", passTip, icons.Cursor, pass, false, false)
	drawToolBtn("close", i18n.Tr("退出白板")+" (Esc)", icons.Close, false, true, false)

	o.mu.Lock()
	o.barHits = hits
	o.mu.Unlock()
	return false
}
