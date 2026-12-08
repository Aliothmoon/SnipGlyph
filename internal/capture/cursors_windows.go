//go:build windows

package capture

import (
	"context"
	"fmt"
	"sync"
	"time"
	"unsafe"

	"github.com/tailscale/win"
	"golang.org/x/sys/windows"

	"SnipGlyph/internal/annotate"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
)

var (
	procLoadCursorCap         = user32.NewProc("LoadCursorW")
	procSetCursorCap          = user32.NewProc("SetCursor")
	procCreateIconIndirectCap = user32.NewProc("CreateIconIndirect")
	procCreateBitmapCap       = windows.NewLazySystemDLL("gdi32.dll").NewProc("CreateBitmap")

	cursorOnce      sync.Once
	curArrow        win.HCURSOR
	curHand         win.HCURSOR
	curIBeam        win.HCURSOR
	curSizeAll      win.HCURSOR
	curSizeNWSE     win.HCURSOR
	curSizeNESW     win.HCURSOR
	curSizeWE       win.HCURSOR
	curSizeNS       win.HCURSOR
	curHiCrosshair  win.HCURSOR
)

func initCaptureCursors() {
	cursorOnce.Do(func() {
		load := func(id uintptr) win.HCURSOR {
			h, _, _ := procLoadCursorCap.Call(0, id)
			return win.HCURSOR(h)
		}
		curArrow = load(32512)    // IDC_ARROW
		curIBeam = load(32513)    // IDC_IBEAM
		curSizeNWSE = load(32642) // IDC_SIZENWSE
		curSizeNESW = load(32643) // IDC_SIZENESW
		curSizeWE = load(32644)   // IDC_SIZEWE
		curSizeNS = load(32645)   // IDC_SIZENS
		curSizeAll = load(32646)  // IDC_SIZEALL
		curHand = load(32649)     // IDC_HAND
		curHiCrosshair = buildHighContrastCrosshairCursor()
		if curHiCrosshair == 0 {
			curHiCrosshair = load(32515) // fallback IDC_CROSS
		}
	})
}

// buildHighContrastCrosshairCursor creates a 32x32 32-bit ARGB crosshair cursor
// with a white outer halo, dark/accent inner arms, and a clear 3x3 center aperture
// so the cursor is 100% visible over both dark-mode black and pure white windows.
func buildHighContrastCrosshairCursor() win.HCURSOR {
	const sz = 32
	const cx, cy = 15, 15
	screenDC := win.GetDC(0)
	if screenDC == 0 {
		return 0
	}
	defer win.ReleaseDC(0, screenDC)

	var d dib
	if err := d.init(screenDC, sz, sz); err != nil {
		return 0
	}
	// Note: CreateIconIndirect copies the HBITMAP pixels so we can close d after creation.
	defer d.close()

	setPx := func(x, y int, r, g, b, a byte) {
		if x < 0 || x >= sz || y < 0 || y >= sz {
			return
		}
		o := (y*sz + x) * 4
		// Premultiplied BGRA
		d.pix[o] = byte((uint32(b)*uint32(a) + 127) / 255)
		d.pix[o+1] = byte((uint32(g)*uint32(a) + 127) / 255)
		d.pix[o+2] = byte((uint32(r)*uint32(a) + 127) / 255)
		d.pix[o+3] = a
	}

	// White outer halo arms (gap 2px around center so center pixel stays visible)
	for dxy := 3; dxy <= 13; dxy++ {
		for w := -1; w <= 1; w++ {
			setPx(cx+w, cy-dxy, 255, 255, 255, 235)
			setPx(cx+w, cy+dxy, 255, 255, 255, 235)
			setPx(cx-dxy, cy+w, 255, 255, 255, 235)
			setPx(cx+dxy, cy+w, 255, 255, 255, 235)
		}
		// Caps at ends
		setPx(cx, cy-14, 255, 255, 255, 220)
		setPx(cx, cy+14, 255, 255, 255, 220)
		setPx(cx-14, cy, 255, 255, 255, 220)
		setPx(cx+14, cy, 255, 255, 255, 220)
	}
	// Crisp dark-charcoal inner cross + subtle accent center ring ticks
	for dxy := 3; dxy <= 13; dxy++ {
		setPx(cx, cy-dxy, 20, 24, 30, 255)
		setPx(cx, cy+dxy, 20, 24, 30, 255)
		setPx(cx-dxy, cy, 20, 24, 30, 255)
		setPx(cx+dxy, cy, 20, 24, 30, 255)
	}
	// Tiny accent ticks at dxy=3
	setPx(cx, cy-2, 4, 133, 247, 255)
	setPx(cx, cy+2, 4, 133, 247, 255)
	setPx(cx-2, cy, 4, 133, 247, 255)
	setPx(cx+2, cy, 4, 133, 247, 255)

	emptyMask := make([]byte, (sz*sz)/8)
	hMask, _, _ := procCreateBitmapCap.Call(sz, sz, 1, 1, uintptr(unsafe.Pointer(&emptyMask[0])))
	if hMask == 0 {
		return 0
	}
	defer win.DeleteObject(win.HGDIOBJ(hMask))

	ii := iconInfo{
		fIcon:    0, // FALSE = cursor
		xHotspot: cx,
		yHotspot: cy,
		hbmMask:  win.HBITMAP(hMask),
		hbmColor: d.bmp,
	}
	hCur, _, _ := procCreateIconIndirectCap.Call(uintptr(unsafe.Pointer(&ii)))
	return win.HCURSOR(hCur)
}

func cursorForHandle(h dragHandle) win.HCURSOR {
	switch h {
	case handleNW, handleSE:
		return curSizeNWSE
	case handleNE, handleSW:
		return curSizeNESW
	case handleN, handleS:
		return curSizeNS
	case handleE, handleW:
		return curSizeWE
	case handleMove:
		return curSizeAll
	default:
		return curHiCrosshair
	}
}

func (s *interactiveSession) desiredCursor(x, y int) win.HCURSOR {
	initCaptureCursors()
	if s.tbDragging {
		return curSizeAll
	}
	if s.dragging && s.activeHandle != handleNone {
		return cursorForHandle(s.activeHandle)
	}
	if s.resizingAnnCorner.IsCorner() {
		if s.resizingAnnCorner == annotate.GizmoNW || s.resizingAnnCorner == annotate.GizmoSE {
			return curSizeNWSE
		}
		return curSizeNESW
	}
	if s.movingAnnItem || s.textDraggingBox {
		return curSizeAll
	}
	// Floating popovers & toolbars take top cursor priority.
	if btn, ok := s.hitTestButtons(x, y); ok {
		if btn.disabled {
			return curArrow
		}
		if btn.id == "tb:grip" {
			return curSizeAll
		}
		return curHand
	}
	if s.hoverBtnID == "st:wm_input" {
		return curIBeam
	}
	if s.anyPanelContains(x, y) {
		return curArrow
	}
	if s.colorPickMode || s.stage == stagePreSelect {
		return curHiCrosshair
	}
	// Active text box or selected annotation 4-corner / border / × delete gizmo cursor!
	if part := s.computeHotGizmoPart(x, y); part != annotate.GizmoNone {
		switch part {
		case annotate.GizmoDelete:
			return curHand
		case annotate.GizmoNW, annotate.GizmoSE:
			return curSizeNWSE
		case annotate.GizmoNE, annotate.GizmoSW:
			return curSizeNESW
		case annotate.GizmoBorder:
			return curSizeAll
		case annotate.GizmoInside:
			if s.typingText && s.draftItem != nil {
				if len(s.textEdit.Runes) == 0 && s.textEdit.IMEComp == "" || keyDown(win.VK_MENU) {
					return curSizeAll
				}
				return curIBeam
			}
			return curSizeAll
		}
	}
	// Outer border resize handles stay active in both Adjusting and Annotating!
	if h := s.hitTestBorderHandleOnly(x, y); h != handleNone {
		return cursorForHandle(h)
	}
	if s.stage == stageAnnotating && s.activeTool != annotate.ToolNone {
		if s.sel.Contains(x, y) {
			lx, ly := float32(x-s.sel.Left), float32(y-s.sel.Top)
			if hit := s.doc.HitTest(lx, ly, s.activeTool, s.hlMode, !s.mosaicBrush, !s.eraserBrush); hit != nil && !s.drawingAnn {
				return curSizeAll
			}
			if s.activeTool == annotate.ToolText {
				return curIBeam
			}
			return curHiCrosshair
		}
		return curArrow
	}
	// Adjusting stage: hovering any selectable annotation shows 4-way move cursor!
	if s.sel.Contains(x, y) {
		lx, ly := float32(x-s.sel.Left), float32(y-s.sel.Top)
		if hit := s.doc.HitTest(lx, ly, annotate.ToolNone, s.hlMode, !s.mosaicBrush, !s.eraserBrush); hit != nil {
			return curSizeAll
		}
	}
	if h := s.hitTestHandle(x, y); h != handleNone {
		return cursorForHandle(h)
	}
	return curHiCrosshair
}

func (s *interactiveSession) applyLiveCursor() {
	h := s.desiredCursor(s.mouseX, s.mouseY)
	if h != 0 {
		procSetCursorCap.Call(uintptr(h))
	}
}

func (s *interactiveSession) isBrushToolActive() (bool, float32) {
	if s.stage != stageAnnotating {
		return false, 0
	}
	switch s.activeTool {
	case annotate.ToolPencil:
		return true, max(3, s.strokeWidth*0.5)
	case annotate.ToolHighlighter:
		if s.hlMode == annotate.HighlighterLine {
			return true, max(8, s.strokeWidth*2)
		}
	case annotate.ToolMosaic:
		if s.mosaicBrush {
			return true, max(6, s.strokeWidth*1.2)
		}
	case annotate.ToolEraser:
		if s.eraserBrush {
			return true, max(6, s.strokeWidth*1.5)
		}
	}
	return false, 0
}

// ShowCountdown displays a visible top-center floating countdown HUD pill (0.5s..60s)
// before grabbing the desktop, allowing Esc or click-cancel to abort cleanly.
func ShowCountdown(ctx context.Context, sec float64) error {
	if sec <= 0 {
		return nil
	}
	dur := time.Duration(sec * float64(time.Second))
	deadline := time.Now().Add(dur)

	// If host GPU loop is running, display a sleek non-activating countdown pill window.
	if host.Device() != nil {
		canceled := make(chan struct{})
		cancelOnce := sync.Once{}
		triggerCancel := func() {
			cancelOnce.Do(func() { close(canceled) })
		}
		var winHUD *host.Window
		host.Do(func() {
			th := theme.Current()
			wa, monDPI := host.WorkAreaForPoint(host.CursorPos())
			wDIP, hDIP := 242, 38
			w, err := host.NewWindow(host.WindowConfig{
				Title:              "SnipGlyph Countdown",
				WidthDIP:           wDIP,
				HeightDIP:          hDIP,
				Frameless:          true,
				PopupStyle:         true,
				ToolWindow:         true,
				OwnedHidden:        true,
				TopMost:            true,
				DisableTransitions: true,
				Backdrop:           host.BackdropAcrylic,
				Dark:               th.Dark,
				Round:              host.RoundDefault,
				OnRender: func(c *gfx.Canvas, now time.Time) bool {
					if keyDown(win.VK_ESCAPE) {
						triggerCancel()
						return false
					}
					rem := time.Until(deadline).Seconds()
					if rem < 0 {
						rem = 0
					}
					pal := th.Palette
					b := c.Bounds()
					c.DrawFluentSurface(b, 8, pal.Flyout, pal.Accent, pal.Bevel, th.Dark)
					txt := fmt.Sprintf("延时截图 %.1fs  (Esc / 点击取消)", rem)
					c.DrawText(txt, b, gfx.TextStyle{Family: th.FontSans, Size: 12.5, Weight: 600, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Tabular: true}, pal.Ink)
					return rem > 0
				},
				OnEvent: func(ev host.Event) {
					if (ev.Kind == host.EventMouseDown) || (ev.Kind == host.EventKeyDown && ev.VK == 0x1B) {
						triggerCancel()
					}
				},
			})
			if err == nil {
				winHUD = w
				host.SetExcludedFromCapture(w.HWND(), true)
				dpi := monDPI
				if dpi < 72 {
					dpi = w.DPI()
				}
				wPx := wDIP * dpi / 96
				hPx := hDIP * dpi / 96
				x := wa.Min.X + (wa.Dx()-wPx)/2
				y := wa.Min.Y + int(24*float32(dpi)/96.0)
				w.SetBoundsPx(x, y, wPx, hPx)
				w.Show(false)
			}
		})
		defer func() {
			if winHUD != nil {
				host.Do(func() {
					winHUD.Hide()
					winHUD.Close()
				})
				time.Sleep(45 * time.Millisecond)
			}
		}()

		t := time.NewTimer(dur)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ErrCanceled
		case <-canceled:
			return ErrCanceled
		case <-t.C:
			return nil
		}
	}

	t := time.NewTimer(dur)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ErrCanceled
	case <-t.C:
		return nil
	}
}
