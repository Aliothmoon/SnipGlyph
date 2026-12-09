//go:build windows

package ui

import (
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
)

// A delete takes effect at once; the undo bar then floats over the bottom of the page for a
// few seconds and offers to put the item back (click 撤销 or press Ctrl+Z). The countdown
// waits while the pointer rests on the bar.

const undoBarH = 44

var undoTimeout = 5 * time.Second // a variable so tests can wait less

type undoBar struct {
	msg  string
	undo func() // nil once taken, dismissed or expired
	gen  int
	show motion.FloatTween
	rect gfx.Rect // hit area; empty while hidden or leaving
	btn  widget.Button
	hot  bool
}

// offerUndo shows the bar with msg; undo puts the deleted item back. A newer offer replaces
// an older one, whose delete then stays.
func (ws *Workspace) offerUndo(msg string, undo func()) {
	u := &ws.undo
	u.msg, u.undo, u.hot = msg, undo, false
	u.gen++
	u.btn = widget.Button{Kind: widget.ButtonHyperlink, Text: i18n.Tr("撤销"), OnClick: ws.runUndo}
	u.show.To(1, motion.DurDropdownOpen, motion.EaseEnter, theme.Current().ReducedMotion)
	ws.armUndo(u.gen, undoTimeout)
	ws.invalidate()
}

func (ws *Workspace) armUndo(gen int, d time.Duration) {
	time.AfterFunc(d, func() {
		Post(func() {
			if ws.disposed || ws.undo.gen != gen || ws.undo.undo == nil {
				return
			}
			if ws.undo.hot {
				ws.armUndo(gen, 1500*time.Millisecond)
				return
			}
			ws.dismissUndo()
		})
	})
}

func (ws *Workspace) undoActive() bool { return ws.undo.undo != nil }

func (ws *Workspace) dismissUndo() {
	if ws.undo.undo == nil {
		return
	}
	ws.undo.undo, ws.undo.hot = nil, false
	ws.undo.rect = gfx.Rect{}
	ws.undo.show.To(0, motion.DurDropdownClose, motion.EaseExit, theme.Current().ReducedMotion)
	ws.invalidate()
}

func (ws *Workspace) runUndo() {
	fn := ws.undo.undo
	ws.dismissUndo()
	ws.tooltip.Dismiss()
	if fn != nil {
		fn()
	}
}

// editorWantsUndo reports whether a focused text field has its own typing to undo, which
// Ctrl+Z then goes to instead.
func (ws *Workspace) editorWantsUndo() bool {
	if ws.clipP.editing != 0 || ws.clipP.onPrompt != nil {
		return true
	}
	for _, ed := range []interface {
		Focused() bool
		CanUndo() bool
	}{ws.search, ws.clipP.previewEd, ws.clipP.trResultEd} {
		if ed != nil && ed.Focused() && ed.CanUndo() {
			return true
		}
	}
	return false
}

// handleUndoBar routes pointer events over the bar and reports whether it used ev.
func (ws *Workspace) handleUndoBar(ev host.Event, th *theme.Theme, now time.Time) bool {
	u := &ws.undo
	if !ws.undoActive() || u.rect.Empty() {
		return false
	}
	switch ev.Kind {
	case host.EventMouseMove:
		u.hot = u.rect.Contains(ev.X, ev.Y)
	case host.EventMouseLeave:
		u.hot = false
	}
	c, d := u.btn.HandleEvent(ws.win, ev, th)
	if c || d {
		ws.invalidate()
	}
	if u.btn.Hovered() {
		ws.tooltip.SetTargetWithShortcut(i18n.Tr("恢复刚删除的内容"), "Ctrl+Z", u.btn.Bounds, now)
	}
	if c {
		return true
	}
	switch ev.Kind {
	case host.EventMouseDown, host.EventMouseDoubleClick, host.EventMouseUp, host.EventMouseWheel:
		return u.rect.Contains(ev.X, ev.Y) // the bar covers what lies under it
	}
	return false
}

// drawUndoBar paints the bar at the bottom left of the page area.
func (ws *Workspace) drawUndoBar(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	u := &ws.undo
	v, keep := u.show.Sample(now)
	if v <= 0.01 {
		u.rect = gfx.Rect{}
		return keep
	}
	pal := th.Palette
	st := gfx.TextStyle{Family: th.FontSans, Size: theme.BaseFontSize, VAlign: gfx.VAlignCenter}
	mw, bw := float32(150), float32(48)
	if dev := host.Device(); dev != nil {
		w, _ := dev.MeasureText(u.msg, st, 600, undoBarH)
		mw = ceilf(w)
		w, _ = dev.MeasureText(u.btn.Text, st, 200, undoBarH)
		bw = ceilf(w) + 20
	}
	const iconS = 16
	w := 14 + iconS + 10 + mw + 16 + bw + 6
	w = min(w, ws.pageR.W-32)
	r := gfx.Rect{X: ws.pageR.X + 16, Y: ws.statusR.Y - undoBarH - 14 + (1-v)*8, W: w, H: undoBarH}
	if ws.undoActive() {
		u.rect = r
	}

	c.PushOpacity(r.Inset(-12, -12), v)
	for i := 1; i <= 2; i++ {
		off := float32(i * 2)
		c.FillRoundedRect(gfx.Rect{X: r.X - off*0.5, Y: r.Y + off*0.75, W: r.W + off, H: r.H + off*0.5}, theme.RadiusWindow+float32(i), gfx.RGBA(0, 0, 0, 0.10))
	}
	c.DrawFluentSurface(r, theme.RadiusWindow, pal.Flyout, pal.StrokeStrong, pal.Bevel, th.Dark)
	icons.Draw(c, icons.Trash, gfx.Rect{X: r.X + 14, Y: r.Y + (r.H-iconS)*0.5, W: iconS, H: iconS}, pal.Ink2)
	tx := r.X + 14 + iconS + 10
	u.btn.Bounds = gfx.Rect{X: r.Right() - 6 - bw, Y: r.Y + 6, W: bw, H: r.H - 12}
	c.DrawText(u.msg, gfx.Rect{X: tx, Y: r.Y, W: u.btn.Bounds.X - 16 - tx, H: r.H}, gfx.TextStyle{
		Family: th.FontSans, Size: theme.BaseFontSize, VAlign: gfx.VAlignCenter, Ellipsis: true,
	}, pal.Ink)
	if u.btn.Draw(c, th, now) {
		keep = true
	}
	c.PopOpacity()
	return keep
}
