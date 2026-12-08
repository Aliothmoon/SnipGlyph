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

// gestureDragOverlay renders a live click-through dashed selection outline during
// Global Mouse gestures (e.g. Win + Left-drag to Pin). It uses an unowned top-level
// ToolWindow so WDA_EXCLUDEFROMCAPTURE succeeds, draws zero interior color fill,
// places the dashed outline outside the captured rect, and hides synchronously
// with a DWM flush before DirectGrab reads pixels.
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

// HideImmediate synchronously hides the gesture overlay window and flushes DWM
// composition so DirectGrab never captures any overlay pixels even if WDA is unsupported.
func (o *gestureDragOverlay) HideImmediate() {
	o.mu.Lock()
	o.active = false
	o.rect = capture.Rect{}
	o.mu.Unlock()

	wasVis := false
	ui.Do(func() {
		if o.win != nil && o.win.ActuallyVisible() {
			o.win.Hide()
			wasVis = true
		}
	})
	if wasVis {
		host.DwmFlush()
		time.Sleep(16 * time.Millisecond)
		host.DwmFlush()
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
		OwnedHidden:        false, // Must be unowned top-level for SetWindowDisplayAffinity(WDA_EXCLUDEFROMCAPTURE)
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
		host.SetExcludedFromCapture(w.HWND(), true)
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

	// Pure hollow exterior dashed frame (zero interior tint fill so screen colors stay 100% pure).
	outer := box.Inset(-1.5, -1.5)
	c.StrokeRect(outer, gfx.RGBA(255, 255, 255, 0.78), 1.5)
	c.StrokeDashedRect(outer, accent, 2.0)

	// Compact pixel-dimension badge placed outside selection box whenever space permits.
	dimTxt := fmt.Sprintf("%d × %d", r.Dx(), r.Dy())
	st := gfx.TextStyle{
		Family:  th.FontMono,
		Size:    11.5,
		Weight:  com.DWRITE_FONT_WEIGHT_SEMI_BOLD,
		Align:   gfx.AlignCenter,
		VAlign:  gfx.VAlignCenter,
		Tabular: true,
	}
	tw, _ := c.Device().MeasureText(dimTxt, st, 180, 22)
	pillW := max(64, tw+16)
	pillH := float32(22)
	pillY := outer.Y - pillH - 6
	if pillY < 4 {
		if outer.Bottom()+pillH+6 <= c.Height()-4 {
			pillY = outer.Bottom() + 6
		} else {
			pillY = outer.Y + 6
		}
	}
	pillR := gfx.Rect{X: max(4, outer.X), Y: pillY, W: pillW, H: pillH}
	c.FillRoundedRect(pillR, 5, gfx.RGBA(24, 26, 32, 0.88))
	c.StrokeRoundedRect(pillR, 5, gfx.RGBA(255, 255, 255, 0.22), 1)
	c.DrawText(dimTxt, pillR, st, gfx.RGB(255, 255, 255))
	return false
}
