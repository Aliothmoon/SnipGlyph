//go:build windows

package app

import (
	"fmt"
	"image"
	"sync"
	"time"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/ui"
)

// gestureDragOverlay renders a live click-through dashed selection box during
// Global Mouse gestures (e.g. Win + Left-drag to Pin). It uses WDA_EXCLUDEFROMCAPTURE
// so DirectGrab never captures the dashed overlay itself.
type gestureDragOverlay struct {
	mu     sync.Mutex
	active bool
	rect   capture.Rect
	posted bool

	win    *host.Window
	origin image.Point
}

func newGestureDragOverlay() *gestureDragOverlay {
	return &gestureDragOverlay{}
}

func (o *gestureDragOverlay) Update(r capture.Rect, active bool) {
	o.mu.Lock()
	o.rect = r
	o.active = active && !r.Empty()
	needPost := !o.posted
	o.posted = true
	o.mu.Unlock()

	if needPost {
		ui.Post(o.syncUI)
	}
}

func (o *gestureDragOverlay) Close() {
	ui.Do(func() {
		if o.win != nil {
			o.win.Close()
			o.win = nil
		}
	})
}

func (o *gestureDragOverlay) ensureWindow() *host.Window {
	if o.win != nil && !o.win.Closed() {
		return o.win
	}
	vs := capture.VirtualScreen()
	o.origin = image.Pt(vs.Left, vs.Top)
	w, err := host.NewWindow(host.WindowConfig{
		Title:              "SnipGlyph Gesture Selection",
		BoundsPx:           image.Rect(vs.Left, vs.Top, vs.Right, vs.Bottom),
		WidthDIP:           max(320, vs.Dx()),
		HeightDIP:          max(240, vs.Dy()),
		PopupStyle:         true,
		Frameless:          true,
		ToolWindow:         true,
		OwnedHidden:        true,
		TopMost:            true,
		NoActivate:         true,
		ClickThrough:       true,
		DisableTransitions: true,
		Backdrop:           host.BackdropTransparent,
		Round:              host.RoundNone,
		OnRender:           o.render,
	})
	if err != nil {
		return nil
	}
	w.SetBoundsPx(vs.Left, vs.Top, vs.Dx(), vs.Dy())
	host.SetExcludedFromCapture(w.HWND(), true)
	host.SetShadowEnabled(w.HWND(), false)
	o.win = w
	return w
}

func (o *gestureDragOverlay) syncUI() {
	o.mu.Lock()
	o.posted = false
	active := o.active
	o.mu.Unlock()

	if !active {
		if o.win != nil && o.win.ActuallyVisible() {
			o.win.Hide()
		}
		return
	}
	w := o.ensureWindow()
	if w == nil {
		return
	}
	vs := capture.VirtualScreen()
	o.origin = image.Pt(vs.Left, vs.Top)
	cur := w.BoundsPx()
	if cur.Min.X != vs.Left || cur.Min.Y != vs.Top || cur.Dx() != vs.Dx() || cur.Dy() != vs.Dy() {
		w.SetBoundsPx(vs.Left, vs.Top, vs.Dx(), vs.Dy())
	}
	if !w.ActuallyVisible() {
		w.Show(false)
	} else {
		w.Invalidate()
	}
}

func (o *gestureDragOverlay) render(c *gfx.Canvas, _ time.Time) bool {
	o.mu.Lock()
	active := o.active
	r := o.rect
	o.mu.Unlock()
	if !active || r.Empty() || o.win == nil {
		return false
	}

	dpi := float32(max(96, o.win.DPI()))
	inv := 96.0 / dpi
	box := gfx.Rect{
		X: float32(r.Left-o.origin.X) * inv,
		Y: float32(r.Top-o.origin.Y) * inv,
		W: float32(r.Dx()) * inv,
		H: float32(r.Dy()) * inv,
	}
	if box.W < 2 || box.H < 2 {
		return false
	}

	th := theme.Current()
	accent := th.Palette.Accent

	// Soft translucent selection tint + high-contrast white shadow outline + crisp dashed frame.
	c.FillRect(box, accent.WithAlpha(0.10))
	c.StrokeRect(box.Inset(-1, -1), gfx.RGBA(255, 255, 255, 0.72), 1.0)
	c.StrokeDashedRect(box, accent, 2.0)

	// Compact pixel-dimension badge near top-left of selection.
	dimTxt := fmt.Sprintf("%d × %d", r.Dx(), r.Dy())
	st := gfx.TextStyle{
		Family:  th.FontMono,
		Size:    11.5,
		Weight:  com.DWRITE_FONT_WEIGHT_SEMI_BOLD,
		Align:   gfx.AlignCenter,
		VAlign:  gfx.VAlignCenter,
		Tabular: true,
	}
	tw, _ := c.Device().MeasureText(dimTxt, st, 160, 22)
	pillW := max(64, tw+16)
	pillH := float32(22)
	pillY := box.Y - pillH - 6
	if pillY < 4 {
		pillY = box.Y + 6
	}
	pillR := gfx.Rect{X: box.X, Y: pillY, W: pillW, H: pillH}
	c.FillRoundedRect(pillR, 5, gfx.RGBA(24, 26, 32, 0.88))
	c.StrokeRoundedRect(pillR, 5, gfx.RGBA(255, 255, 255, 0.22), 1)
	c.DrawText(dimTxt, pillR, st, gfx.RGB(255, 255, 255))
	return false
}
