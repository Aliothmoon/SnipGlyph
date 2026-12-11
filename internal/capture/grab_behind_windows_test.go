package capture

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/tailscale/win"
	"golang.org/x/sys/windows"

	"SnipGlyph/internal/gfx/host"
)

var (
	procCreateSolidBrush = windows.NewLazySystemDLL("gdi32.dll").NewProc("CreateSolidBrush")
	procDefWindowProcW   = windows.NewLazySystemDLL("user32.dll").NewProc("DefWindowProcW")
)

var probeClass = sync.OnceValues(func() (*uint16, error) {
	// The magenta class brush lives as long as the class, i.e. the test process.
	brush, _, _ := procCreateSolidBrush.Call(0x00FF00FF) // COLORREF 0x00BBGGRR
	if brush == 0 {
		return nil, errors.New("CreateSolidBrush failed")
	}
	cls, _ := windows.UTF16PtrFromString("SnipGlyphGrabBehindProbe")
	wc := win.WNDCLASSEX{
		LpfnWndProc:   procDefWindowProcW.Addr(),
		HInstance:     win.GetModuleHandle(nil),
		HbrBackground: win.HBRUSH(brush),
		LpszClassName: cls,
	}
	wc.CbSize = uint32(unsafe.Sizeof(wc))
	if win.RegisterClassEx(&wc) == 0 {
		return nil, fmt.Errorf("RegisterClassEx: %w", windows.GetLastError())
	}
	return cls, nil
})

// showProbeWindow flashes a solid magenta, topmost, non-activating popup over r so a
// screen grab can tell whether the window was captured. It never takes the foreground.
func showProbeWindow(t *testing.T, r Rect) win.HWND {
	t.Helper()
	cls, err := probeClass()
	if err != nil {
		t.Fatal(err)
	}
	inst := win.GetModuleHandle(nil)
	const wsExNoActivate = 0x08000000
	hwnd := win.CreateWindowEx(
		win.WS_EX_TOPMOST|win.WS_EX_TOOLWINDOW|wsExNoActivate, cls, nil, win.WS_POPUP,
		int32(r.Left), int32(r.Top), int32(r.Dx()), int32(r.Dy()), 0, 0, inst, nil,
	)
	if hwnd == 0 {
		t.Fatalf("CreateWindowEx: %v", windows.GetLastError())
	}
	t.Cleanup(func() {
		win.ShowWindow(hwnd, win.SW_HIDE)
		host.DwmFlush()
		win.DestroyWindow(hwnd)
	})
	win.ShowWindow(hwnd, win.SW_SHOWNOACTIVATE)
	win.UpdateWindow(hwnd) // paints the class brush synchronously
	host.DwmFlush()
	return hwnd
}

func grabShowsProbe(t *testing.T, f *frame, err error) bool {
	t.Helper()
	if err != nil || f == nil {
		t.Fatalf("grab: %v", err)
	}
	defer f.close()
	i := (f.h/2*f.w + f.w/2) * 4
	b, g, r := f.pix[i], f.pix[i+1], f.pix[i+2]
	return r > 240 && g < 16 && b > 240
}

// The overlay used to carry WDA_EXCLUDEFROMCAPTURE for its whole lifetime, which also
// blanked it in RustDesk and screen sharing. grabBehind must hide the window from its own
// grab yet leave it capturable before and after.
func TestGrabBehindExcludesWindowOnlyDuringGrab(t *testing.T) {
	requireUITests(t)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	area := Rect{Left: 8, Top: 8, Right: 72, Bottom: 72}
	hwnd := showProbeWindow(t, area)

	f, err := grab(area)
	if !grabShowsProbe(t, f, err) {
		t.Fatal("baseline grab does not see the probe window; is something covering the top-left corner?")
	}

	f, ok, err := grabBehind(hwnd, area)
	if !ok {
		t.Skip("WDA_EXCLUDEFROMCAPTURE unsupported on this build")
	}
	if grabShowsProbe(t, f, err) {
		t.Fatal("grabBehind captured the window it should have excluded")
	}

	host.DwmFlush()
	f, err = grab(area)
	if !grabShowsProbe(t, f, err) {
		t.Fatal("window stayed excluded from capture after grabBehind returned")
	}
}

var procGetWindowDisplayAffinity = windows.NewLazySystemDLL("user32.dll").NewProc("GetWindowDisplayAffinity")

func displayAffinity(t *testing.T, hwnd win.HWND) uint32 {
	t.Helper()
	var aff uint32
	if r, _, err := procGetWindowDisplayAffinity.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&aff))); r == 0 {
		t.Fatalf("GetWindowDisplayAffinity: %v", err)
	}
	return aff
}

// Remote-control and screen-sharing tools only see the overlay if it is not excluded from
// capture outside the instant of its own refresh grab.
func TestOverlayStaysCapturableAcrossRefresh(t *testing.T) {
	requireUITests(t)
	ctx, cancel := context.WithCancel(context.Background())
	ch := startSelect(ctx)
	defer func() {
		cancel()
		<-ch
	}()
	hwnd := waitOverlay(t)
	if aff := displayAffinity(t, hwnd); aff != 0 {
		t.Fatalf("overlay display affinity = %#x, want WDA_NONE", aff)
	}

	win.PostMessage(hwnd, win.WM_KEYDOWN, win.VK_F5, 0)
	time.Sleep(300 * time.Millisecond) // let the overlay thread run the refresh
	if aff := displayAffinity(t, hwnd); aff != 0 {
		t.Fatalf("overlay display affinity after F5 refresh = %#x, want WDA_NONE", aff)
	}
}
