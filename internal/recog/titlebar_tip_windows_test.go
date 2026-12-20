//go:build windows

package recog

import (
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/ocr"
)

var (
	procFindWindowW     = windows.NewLazySystemDLL("user32.dll").NewProc("FindWindowW")
	procIsWindowVisible = windows.NewLazySystemDLL("user32.dll").NewProc("IsWindowVisible")
)

// popupTipVisible reports whether the shared floating tooltip is on screen.
func popupTipVisible() bool {
	title, _ := windows.UTF16PtrFromString("SnipGlyph Tooltip")
	var vis bool
	host.Do(func() {
		h, _, _ := procFindWindowW.Call(0, uintptr(unsafe.Pointer(title)))
		if h != 0 {
			r, _, _ := procIsWindowVisible.Call(h)
			vis = r != 0
		}
	})
	return vis
}

// Clicking a title bar's close button takes its tooltip down with the window, even when the
// pointer stirs over the button while the window fades out.
func TestClosingWindowTakesTitleBarTipDown(t *testing.T) {
	requireUITests(t)
	res := ocr.Result{Lines: []ocr.Line{{Text: "tooltip test"}}}
	var win *host.Window
	var openErr error
	host.Do(func() { win, openErr = OpenOCRWindow(nil, res, CommonCallbacks{}) })
	if openErr != nil {
		t.Fatalf("OpenOCRWindow: %v", openErr)
	}
	defer host.Do(func() {
		if !win.Closed() {
			win.Close()
		}
	})
	time.Sleep(300 * time.Millisecond)

	var closeX float32
	host.Do(func() { closeX = win.WidthDIP() - 8 - 18 })
	const closeY = 22
	postMouse(win, 0x0200, closeX, closeY) // WM_MOUSEMOVE
	waitFor(t, "the close button's tooltip", popupTipVisible)

	postMouse(win, 0x0201, closeX, closeY) // WM_LBUTTONDOWN
	postMouse(win, 0x0202, closeX, closeY) // WM_LBUTTONUP: close, fading out
	postMouse(win, 0x0200, closeX+1, closeY)
	waitFor(t, "the window to close", func() bool {
		var closed bool
		host.Do(func() { closed = win.Closed() })
		return closed
	})
	time.Sleep(400 * time.Millisecond) // past the tooltip's show delay
	if popupTipVisible() {
		t.Fatal("the close button's tooltip is still up after its window closed")
	}
}
