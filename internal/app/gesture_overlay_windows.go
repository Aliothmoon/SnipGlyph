//go:build windows

package app

import (
	"fmt"
	"image"
	"math"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/ui"
)

var (
	user32GO   = windows.NewLazySystemDLL("user32.dll")
	gdi32GO    = windows.NewLazySystemDLL("gdi32.dll")
	kernel32GO = windows.NewLazySystemDLL("kernel32.dll")
	dwmapiGO   = windows.NewLazySystemDLL("dwmapi.dll")

	procRegisterClassExGO     = user32GO.NewProc("RegisterClassExW")
	procCreateWindowExGO      = user32GO.NewProc("CreateWindowExW")
	procDestroyWindowGO       = user32GO.NewProc("DestroyWindow")
	procDefWindowProcGO       = user32GO.NewProc("DefWindowProcW")
	procShowWindowGO          = user32GO.NewProc("ShowWindow")
	procIsWindowVisibleGO     = user32GO.NewProc("IsWindowVisible")
	procSetWindowPosGO        = user32GO.NewProc("SetWindowPos")
	procSetWindowRgnGO        = user32GO.NewProc("SetWindowRgn")
	procSetLayeredWindowAttGO = user32GO.NewProc("SetLayeredWindowAttributes")
	procInvalidateRectGO      = user32GO.NewProc("InvalidateRect")
	procUpdateWindowGO        = user32GO.NewProc("UpdateWindow")
	procBeginPaintGO          = user32GO.NewProc("BeginPaint")
	procEndPaintGO            = user32GO.NewProc("EndPaint")
	procFillRectGO            = user32GO.NewProc("FillRect")
	procDrawTextWGO           = user32GO.NewProc("DrawTextW")
	procGetModuleHandleGO     = kernel32GO.NewProc("GetModuleHandleW")
	procDwmSetWinAttrGO       = dwmapiGO.NewProc("DwmSetWindowAttribute")

	procCreateRectRgnGO      = gdi32GO.NewProc("CreateRectRgn")
	procCreateRoundRectRgnGO = gdi32GO.NewProc("CreateRoundRectRgn")
	procCombineRgnGO         = gdi32GO.NewProc("CombineRgn")
	procCreateSolidBrushGO   = gdi32GO.NewProc("CreateSolidBrush")
	procCreatePenGO          = gdi32GO.NewProc("CreatePen")
	procCreateFontWGO        = gdi32GO.NewProc("CreateFontW")
	procSelectObjectGO       = gdi32GO.NewProc("SelectObject")
	procDeleteObjectGO       = gdi32GO.NewProc("DeleteObject")
	procRoundRectGO          = gdi32GO.NewProc("RoundRect")
	procSetBkModeGO          = gdi32GO.NewProc("SetBkMode")
	procSetTextColorGO       = gdi32GO.NewProc("SetTextColor")
	procGetTextExtentPt32GO  = gdi32GO.NewProc("GetTextExtentPoint32W")
)

const (
	gestureFrameClassName = "SnipGlyphGestureHollowFrame"

	wsPopupGO         = 0x80000000
	wsExTopMostGO     = 0x00000008
	wsExTransparentGO = 0x00000020
	wsExToolWindowGO  = 0x00000080
	wsExLayeredGO     = 0x00080000
	wsExNoActivateGO  = 0x08000000

	swHideGO         = 0
	swShowNoActiveGO = 4

	swpNoActivateGO = 0x0010
	swpShowWindowGO = 0x0040
	swpHideWindowGO = 0x0080
	hwndTopMostGO   = ^uintptr(0)

	lwaAlphaGO = 0x00000002

	rgnOrGO   = 2
	rgnDiffGO = 4

	wmPaintGO      = 0x000F
	wmEraseBkgndGO = 0x0014
	wmNCHitTestGO  = 0x0084
	htTransparent  = ^uintptr(0) // -1

	dtCenterGO     = 0x0001
	dtVCenterGO    = 0x0004
	dtSingleLineGO = 0x0020
	dtNoPrefixGO   = 0x0800
)

type wndClassExGO struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

type rectGO struct {
	Left, Top, Right, Bottom int32
}

type sizeGO struct {
	CX, CY int32
}

type paintStructGO struct {
	HDC         uintptr
	Erase       int32
	RcPaint     rectGO
	Restore     int32
	IncUpdate   int32
	RgbReserved [32]byte
}

func gdiRGB(r, g, b uint8) uintptr {
	return uintptr(uint32(r) | uint32(g)<<8 | uint32(b)<<16)
}

var (
	gestureClsOnce sync.Once
	gestureRegMu   sync.RWMutex
	gestureByHWND  = map[uintptr]*gestureDragOverlay{}
)

// gestureDragOverlay renders a live click-through dashed selection frame during
// Global Mouse gestures (e.g. Win + Left-drag to Pin) using a pure Win32 GDI
// hollow-region (SetWindowRgn) window.
//
// Because the interior of the captured rectangle is cut out of the HWND's Win32
// region (HRGN) via RGN_DIFF, zero window pixels and zero DWM surfaces ever cover
// the interior of the selection—eliminating any possibility of blue tint or glass
// bleed on full-screen video, Mica, or desktop captures.
type gestureDragOverlay struct {
	mu         sync.Mutex
	active     bool
	rect       capture.Rect
	posted     bool
	needsFlush bool // true whenever HWND has been shown since last HideImmediate DWM flush

	hwnd    uintptr
	font    uintptr
	fontDPI int

	// Cached window-local paint geometry (written & read exclusively on UI thread).
	winX, winY int
	winW, winH int
	ringOut    rectGO
	ringHole   rectGO
	pillLocal  rectGO
	pillRad    int32
	dashLen    int
	gapLen     int
	dimText    string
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

// HideImmediate synchronously clears the overlay region, hides the HWND on the UI
// thread, and performs a full DWM composition flush whenever the overlay was shown
// during the drag (immune to races with asynchronous Update(..., false) posts).
func (o *gestureDragOverlay) HideImmediate() {
	o.mu.Lock()
	o.active = false
	o.rect = capture.Rect{}
	o.mu.Unlock()

	mustFlush := false
	ui.Do(func() {
		o.mu.Lock()
		fl := o.needsFlush
		o.needsFlush = false
		o.mu.Unlock()

		if o.hwnd != 0 {
			vis, _, _ := procIsWindowVisibleGO.Call(o.hwnd)
			if vis != 0 || fl {
				mustFlush = true
			}
			emptyRgn, _, _ := procCreateRectRgnGO.Call(0, 0, 0, 0)
			if emptyRgn != 0 {
				if ok, _, _ := procSetWindowRgnGO.Call(o.hwnd, emptyRgn, 0); ok == 0 {
					procDeleteObjectGO.Call(emptyRgn)
				}
			}
			procShowWindowGO.Call(o.hwnd, swHideGO)
		}
	})
	if mustFlush {
		host.DwmFlush()
		time.Sleep(18 * time.Millisecond)
		host.DwmFlush()
	}
}

func (o *gestureDragOverlay) Close() {
	ui.Do(func() {
		if o.hwnd != 0 {
			hwnd := o.hwnd
			o.hwnd = 0
			gestureRegMu.Lock()
			delete(gestureByHWND, hwnd)
			gestureRegMu.Unlock()
			procDestroyWindowGO.Call(hwnd)
		}
		if o.font != 0 {
			procDeleteObjectGO.Call(o.font)
			o.font = 0
			o.fontDPI = 0
		}
	})
}

func ensureGestureClass() {
	gestureClsOnce.Do(func() {
		hInst, _, _ := procGetModuleHandleGO.Call(0)
		clsPtr, _ := windows.UTF16PtrFromString(gestureFrameClassName)
		wc := wndClassExGO{
			Size:      uint32(unsafe.Sizeof(wndClassExGO{})),
			Style:     0x0003, // CS_HREDRAW | CS_VREDRAW
			WndProc:   syscall.NewCallback(gestureFrameWndProc),
			Instance:  hInst,
			ClassName: clsPtr,
		}
		procRegisterClassExGO.Call(uintptr(unsafe.Pointer(&wc)))
	})
}

func (o *gestureDragOverlay) ensureHWND() uintptr {
	if o.hwnd != 0 {
		return o.hwnd
	}
	ensureGestureClass()
	hInst, _, _ := procGetModuleHandleGO.Call(0)
	clsPtr, _ := windows.UTF16PtrFromString(gestureFrameClassName)
	titlePtr, _ := windows.UTF16PtrFromString("SnipGlyph Gesture Frame")

	exStyle := uintptr(wsExTopMostGO | wsExToolWindowGO | wsExLayeredGO | wsExTransparentGO | wsExNoActivateGO)
	hwnd, _, _ := procCreateWindowExGO.Call(
		exStyle,
		uintptr(unsafe.Pointer(clsPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		wsPopupGO,
		0, 0, 1, 1,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return 0
	}
	procSetLayeredWindowAttGO.Call(hwnd, 0, 245, lwaAlphaGO)
	host.SetExcludedFromCapture(hwnd, true)
	host.SetTransitionsDisabled(hwnd, true)

	// Disable DWM non-client shadow & rounded corner frame on this region window.
	var ncrpDisabled uint32 = 1 // DWMNCRP_DISABLED
	procDwmSetWinAttrGO.Call(hwnd, 2, uintptr(unsafe.Pointer(&ncrpDisabled)), 4)
	if host.SupportsWin11Corners() {
		var doNotRound uint32 = 1 // DWMWCP_DONOTROUND
		procDwmSetWinAttrGO.Call(hwnd, 33, uintptr(unsafe.Pointer(&doNotRound)), 4)
	}

	gestureRegMu.Lock()
	gestureByHWND[hwnd] = o
	gestureRegMu.Unlock()
	o.hwnd = hwnd
	return hwnd
}

func (o *gestureDragOverlay) ensureFont(dpi int) uintptr {
	if dpi <= 0 {
		dpi = 96
	}
	if o.font != 0 && o.fontDPI == dpi {
		return o.font
	}
	if o.font != 0 {
		procDeleteObjectGO.Call(o.font)
		o.font = 0
	}
	h := -int32(math.Round(12.0 * float64(dpi) / 96.0))
	facePtr, _ := windows.UTF16PtrFromString("Cascadia Mono")
	const (
		fwSemiBold          = 600
		defaultCharset      = 1
		cleartypeQuality    = 5
		ffModernFixedPitch  = 0x30 | 0x01
	)
	f, _, _ := procCreateFontWGO.Call(
		uintptr(h), 0, 0, 0,
		fwSemiBold, 0, 0, 0,
		defaultCharset, 0, 0,
		cleartypeQuality, ffModernFixedPitch,
		uintptr(unsafe.Pointer(facePtr)),
	)
	o.font = f
	o.fontDPI = dpi
	return f
}

func (o *gestureDragOverlay) syncUI() {
	o.mu.Lock()
	o.posted = false
	active := o.active
	r := o.rect
	o.mu.Unlock()

	if !active || r.Dx() < 2 || r.Dy() < 2 {
		if o.hwnd != 0 {
			vis, _, _ := procIsWindowVisibleGO.Call(o.hwnd)
			if vis != 0 {
				procShowWindowGO.Call(o.hwnd, swHideGO)
			}
		}
		return
	}

	hwnd := o.ensureHWND()
	if hwnd == 0 {
		return
	}

	_, dpi := host.WorkAreaForRect(image.Rect(r.Left, r.Top, r.Right, r.Bottom))
	if dpi <= 0 {
		dpi = 96
	}
	vs := capture.VirtualScreen()
	dimTxt := fmt.Sprintf("%d × %d", r.Dx(), r.Dy())
	font := o.ensureFont(dpi)
	lay := computeGestureFrameLayout(r, vs, dpi, dimTxt)

	winL, winT, winW, winH := lay.winL, lay.winT, lay.winW, lay.winH
	o.winX, o.winY, o.winW, o.winH = winL, winT, winW, winH
	o.ringOut = lay.ringOut
	o.ringHole = lay.ringHole
	o.pillLocal = lay.pillLocal
	o.pillRad = lay.pillRad
	o.dashLen = lay.dashLen
	o.gapLen = lay.gapLen
	o.dimText = dimTxt
	_ = font

	// Construct hollow HRGN = (ringOut \ ringHole) U pillLocal.
	outerRgn, _, _ := procCreateRectRgnGO.Call(
		uintptr(o.ringOut.Left), uintptr(o.ringOut.Top),
		uintptr(o.ringOut.Right), uintptr(o.ringOut.Bottom),
	)
	if outerRgn != 0 {
		if o.ringHole.Right > o.ringHole.Left && o.ringHole.Bottom > o.ringHole.Top {
			holeRgn, _, _ := procCreateRectRgnGO.Call(
				uintptr(o.ringHole.Left), uintptr(o.ringHole.Top),
				uintptr(o.ringHole.Right), uintptr(o.ringHole.Bottom),
			)
			if holeRgn != 0 {
				procCombineRgnGO.Call(outerRgn, outerRgn, holeRgn, rgnDiffGO)
				procDeleteObjectGO.Call(holeRgn)
			}
		}
		// Add +1 px to CreateRoundRectRgn bottom/right because GDI excludes the right/bottom pixel on round regions.
		pillRgn, _, _ := procCreateRoundRectRgnGO.Call(
			uintptr(o.pillLocal.Left), uintptr(o.pillLocal.Top),
			uintptr(o.pillLocal.Right+1), uintptr(o.pillLocal.Bottom+1),
			uintptr(o.pillRad), uintptr(o.pillRad),
		)
		if pillRgn != 0 {
			procCombineRgnGO.Call(outerRgn, outerRgn, pillRgn, rgnOrGO)
			procDeleteObjectGO.Call(pillRgn)
		}
	}

	o.mu.Lock()
	o.needsFlush = true
	o.mu.Unlock()

	host.SetExcludedFromCapture(hwnd, true)
	vis, _, _ := procIsWindowVisibleGO.Call(hwnd)
	flags := uintptr(swpNoActivateGO)
	if vis == 0 {
		flags |= swpShowWindowGO
	}
	procSetWindowPosGO.Call(hwnd, hwndTopMostGO, uintptr(winL), uintptr(winT), uintptr(winW), uintptr(winH), flags)
	if outerRgn != 0 {
		// On success SetWindowRgn transfers HRGN ownership to the OS; do not DeleteObject.
		if ok, _, _ := procSetWindowRgnGO.Call(hwnd, outerRgn, 1); ok == 0 {
			procDeleteObjectGO.Call(outerRgn)
		}
	}
	if vis == 0 {
		procShowWindowGO.Call(hwnd, swShowNoActiveGO)
	}
	procInvalidateRectGO.Call(hwnd, 0, 0)
	procUpdateWindowGO.Call(hwnd)
}

func (o *gestureDragOverlay) paint(hdc uintptr) {
	accentBr, _, _ := procCreateSolidBrushGO.Call(gdiRGB(4, 133, 247))  // #0485F7
	whiteBr, _, _ := procCreateSolidBrushGO.Call(gdiRGB(255, 255, 255)) // #FFFFFF
	pillBr, _, _ := procCreateSolidBrushGO.Call(gdiRGB(24, 26, 32))     // #181A20
	borderPen, _, _ := procCreatePenGO.Call(0, 1, gdiRGB(88, 96, 112))
	defer func() {
		if accentBr != 0 {
			procDeleteObjectGO.Call(accentBr)
		}
		if whiteBr != 0 {
			procDeleteObjectGO.Call(whiteBr)
		}
		if pillBr != 0 {
			procDeleteObjectGO.Call(pillBr)
		}
		if borderPen != 0 {
			procDeleteObjectGO.Call(borderPen)
		}
	}()

	// 1. Paint high-contrast alternating blue/white dashed strips along all 4 sides of the frame ring.
	dash := max(4, o.dashLen)
	whiteDash := max(3, o.gapLen)
	period := dash + whiteDash

	fillSpan := func(l, t, r, b int32, br uintptr) {
		if r > l && b > t && br != 0 {
			rc := rectGO{Left: l, Top: t, Right: r, Bottom: b}
			procFillRectGO.Call(hdc, uintptr(unsafe.Pointer(&rc)), br)
		}
	}

	drawHStrip := func(x0, x1, y0, y1 int32) {
		if y1 <= y0 || x1 <= x0 {
			return
		}
		for x := int(x0); x < int(x1); x += period {
			mid := min(int(x1), x+dash)
			end := min(int(x1), x+period)
			fillSpan(int32(x), y0, int32(mid), y1, accentBr)
			fillSpan(int32(mid), y0, int32(end), y1, whiteBr)
		}
	}
	drawVStrip := func(x0, x1, y0, y1 int32) {
		if x1 <= x0 || y1 <= y0 {
			return
		}
		for y := int(y0); y < int(y1); y += period {
			mid := min(int(y1), y+dash)
			end := min(int(y1), y+period)
			fillSpan(x0, int32(y), x1, int32(mid), accentBr)
			fillSpan(x0, int32(mid), x1, int32(end), whiteBr)
		}
	}

	topB := min(o.ringOut.Bottom, max(o.ringOut.Top, o.ringHole.Top))
	botT := max(o.ringOut.Top, min(o.ringOut.Bottom, o.ringHole.Bottom))
	leftR := min(o.ringOut.Right, max(o.ringOut.Left, o.ringHole.Left))
	rightL := max(o.ringOut.Left, min(o.ringOut.Right, o.ringHole.Right))

	drawHStrip(o.ringOut.Left, o.ringOut.Right, o.ringOut.Top, topB)
	drawHStrip(o.ringOut.Left, o.ringOut.Right, botT, o.ringOut.Bottom)
	drawVStrip(o.ringOut.Left, leftR, topB, botT)
	drawVStrip(rightL, o.ringOut.Right, topB, botT)

	// 2. Paint W × H dimension badge.
	if o.pillLocal.Right > o.pillLocal.Left && o.pillLocal.Bottom > o.pillLocal.Top {
		oldBr, _, _ := procSelectObjectGO.Call(hdc, pillBr)
		oldPen, _, _ := procSelectObjectGO.Call(hdc, borderPen)
		procRoundRectGO.Call(
			hdc,
			uintptr(o.pillLocal.Left), uintptr(o.pillLocal.Top),
			uintptr(o.pillLocal.Right), uintptr(o.pillLocal.Bottom),
			uintptr(o.pillRad), uintptr(o.pillRad),
		)
		if oldBr != 0 {
			procSelectObjectGO.Call(hdc, oldBr)
		}
		if oldPen != 0 {
			procSelectObjectGO.Call(hdc, oldPen)
		}

		if o.dimText != "" {
			var oldFont uintptr
			if o.font != 0 {
				oldFont, _, _ = procSelectObjectGO.Call(hdc, o.font)
			}
			procSetBkModeGO.Call(hdc, 1) // TRANSPARENT
			procSetTextColorGO.Call(hdc, gdiRGB(255, 255, 255))
			u16, _ := windows.UTF16FromString(o.dimText)
			if len(u16) > 1 {
				var sz sizeGO
				procGetTextExtentPt32GO.Call(hdc, uintptr(unsafe.Pointer(&u16[0])), uintptr(len(u16)-1), uintptr(unsafe.Pointer(&sz)))
				tr := o.pillLocal
				procDrawTextWGO.Call(
					hdc,
					uintptr(unsafe.Pointer(&u16[0])),
					uintptr(len(u16)-1),
					uintptr(unsafe.Pointer(&tr)),
					dtCenterGO|dtVCenterGO|dtSingleLineGO|dtNoPrefixGO,
				)
			}
			if oldFont != 0 {
				procSelectObjectGO.Call(hdc, oldFont)
			}
		}
	}
}

type gestureFrameLayout struct {
	winL, winT, winW, winH int
	ringOut                rectGO
	ringHole               rectGO
	pillLocal              rectGO
	pillRad                int32
	dashLen                int
	gapLen                 int
}

// computeGestureFrameLayout computes the hollow-region window bounds, exterior
// dashed border ring, cutout hole, and dimension badge placement in physical pixels.
func computeGestureFrameLayout(r, vs capture.Rect, dpi int, dimTxt string) gestureFrameLayout {
	if dpi <= 0 {
		dpi = 96
	}
	scale := float64(dpi) / 96.0
	t := max(2, int(math.Round(2.0*scale)))

	// Place the dashed border strictly OUTSIDE the captured rectangle r.
	// Only if r is dragged flush against an outer virtual-screen edge (where an
	// exterior border would be clipped off-screen), keep a t-px visible edge ring.
	outL := max(vs.Left, r.Left-t)
	outT := max(vs.Top, r.Top-t)
	outR := min(vs.Right, r.Right+t)
	outB := min(vs.Bottom, r.Bottom+t)

	holeL := max(r.Left, outL+t)
	holeT := max(r.Top, outT+t)
	holeR := min(r.Right, outR-t)
	holeB := min(r.Bottom, outB-t)
	if holeR < holeL {
		holeR = holeL
	}
	if holeB < holeT {
		holeB = holeT
	}

	pillW := max(int(math.Round(68*scale)), len(dimTxt)*int(math.Round(7.5*scale))+int(math.Round(18*scale)))
	pillH := max(20, int(math.Round(22*scale)))

	gap := max(4, int(math.Round(6*scale)))
	pillY := outT - gap - pillH
	if pillY < vs.Top+2 {
		if outB+gap+pillH <= vs.Bottom-2 {
			pillY = outB + gap
		} else {
			pillY = outT + gap
		}
	}
	pillX := max(vs.Left+2, min(outL, max(vs.Left+2, vs.Right-pillW-2)))

	winL := min(outL, pillX)
	winT := min(outT, pillY)
	winR := max(outR, pillX+pillW)
	winB := max(outB, pillY+pillH)
	winW := max(1, winR-winL)
	winH := max(1, winB-winT)

	return gestureFrameLayout{
		winL: winL,
		winT: winT,
		winW: winW,
		winH: winH,
		ringOut: rectGO{
			Left:   int32(outL - winL),
			Top:    int32(outT - winT),
			Right:  int32(outR - winL),
			Bottom: int32(outB - winT),
		},
		ringHole: rectGO{
			Left:   int32(holeL - winL),
			Top:    int32(holeT - winT),
			Right:  int32(holeR - winL),
			Bottom: int32(holeB - winT),
		},
		pillLocal: rectGO{
			Left:   int32(pillX - winL),
			Top:    int32(pillY - winT),
			Right:  int32(pillX + pillW - winL),
			Bottom: int32(pillY + pillH - winT),
		},
		pillRad: int32(math.Round(6.0 * scale)),
		dashLen: max(5, int(math.Round(6.0*scale))),
		gapLen:  max(3, int(math.Round(4.0*scale))),
	}
}

func gestureFrameWndProc(hwnd, msg, wp, lp uintptr) uintptr {
	switch uint32(msg) {
	case wmNCHitTestGO:
		return htTransparent
	case wmEraseBkgndGO:
		return 1
	case wmPaintGO:
		gestureRegMu.RLock()
		o := gestureByHWND[hwnd]
		gestureRegMu.RUnlock()
		var ps paintStructGO
		hdc, _, _ := procBeginPaintGO.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		if hdc != 0 && o != nil {
			o.paint(hdc)
		}
		procEndPaintGO.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		return 0
	}
	ret, _, _ := procDefWindowProcGO.Call(hwnd, msg, wp, lp)
	return ret
}
