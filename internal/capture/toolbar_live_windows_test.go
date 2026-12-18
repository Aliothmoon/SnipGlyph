//go:build windows

package capture

import (
	"context"
	"errors"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/tailscale/win"

	"SnipGlyph/internal/capture/shotbar"
)

// send delivers a mouse message at client point (x, y) and waits for the overlay to handle it.
func send(hwnd win.HWND, msg uint32, x, y int) {
	win.SendMessage(hwnd, msg, 0, uintptr(uint16(x))|uintptr(uint16(y))<<16)
}

// inSession runs f on the session's thread, where it may look at the session, and waits.
func inSession(hwnd win.HWND, f func(s *interactiveSession)) {
	testCall = f
	win.SendMessage(hwnd, wmTestCall, 0, 0)
	testCall = nil
}

func clickAt(hwnd win.HWND, r Rect) {
	x, y := (r.Left+r.Right)/2, (r.Top+r.Bottom)/2
	send(hwnd, win.WM_MOUSEMOVE, x, y)
	send(hwnd, win.WM_LBUTTONDOWN, x, y)
	send(hwnd, win.WM_LBUTTONUP, x, y)
}

// startShot runs a capture session with toolbar items, waits for its overlay and selects a
// region, so the toolbar shows.
func startShot(t *testing.T, ctx context.Context, opts SessionOptions) (win.HWND, <-chan selectResult2) {
	t.Helper()
	done := make(chan selectResult2, 1)
	go func() {
		res, err := RunInteractive(ctx, opts)
		done <- selectResult2{res, err}
	}()
	hwnd := waitOverlay(t)
	send(hwnd, win.WM_MOUSEMOVE, 160, 160)
	send(hwnd, win.WM_LBUTTONDOWN, 160, 160)
	send(hwnd, win.WM_MOUSEMOVE, 420, 320)
	send(hwnd, win.WM_LBUTTONUP, 420, 320)
	time.Sleep(250 * time.Millisecond) // the toolbar paints
	return hwnd, done
}

// snapScreen saves screen rect r into SNAP_DIR, when set.
func snapScreen(t *testing.T, r Rect, name string) {
	dir := os.Getenv("SNAP_DIR")
	if dir == "" {
		return
	}
	img, _, err := DirectGrab(r, false)
	if err != nil {
		t.Logf("grab %s: %v", name, err)
		return
	}
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		return
	}
	defer f.Close()
	_ = png.Encode(f, img)
}

type selectResult2 struct {
	res SessionResult
	err error
}

func buttonIDs(list []hitButton) []string {
	var ids []string
	for _, b := range list {
		ids = append(ids, b.id)
	}
	return ids
}

func findButton(list []hitButton, id string) (Rect, bool) {
	for _, b := range list {
		if b.id == id {
			return b.rect, true
		}
	}
	return Rect{}, false
}

// TestToolbarFollowsItsConfigLive opens real screenshot overlays (on the real desktop: they
// need the screen): the toolbar shows the buttons its config puts on it, the More menu the ones
// moved there, which then work from it; a right-click on the toolbar offers to customize it,
// which ends the capture and asks for the toolbar's settings.
func TestToolbarFollowsItsConfigLive(t *testing.T) {
	requireUITests(t)
	items := shotbar.Move(shotbar.Default(), shotbar.OCR, shotbar.InMore, 0)
	items = shotbar.Move(items, shotbar.Pin, shotbar.Hidden, 0)
	items = shotbar.Move(items, shotbar.TableOCR, shotbar.OnBar, 0)

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	hwnd, done := startShot(t, ctx, SessionOptions{Toolbar: items})

	var bar []hitButton
	inSession(hwnd, func(s *interactiveSession) { bar = slices.Clone(s.toolbarButtons) })
	ids := buttonIDs(bar)
	for _, gone := range []string{"a:ocr", "a:pin"} {
		if slices.Contains(ids, gone) {
			t.Errorf("toolbar %v shows %s, which its config moved off it", ids, gone)
		}
	}
	for _, want := range []string{"a:tbl", "tb:more", "op:cancel", "a:copy"} {
		if !slices.Contains(ids, want) {
			t.Errorf("toolbar %v lacks %s", ids, want)
		}
	}
	if i, j := slices.Index(ids, "a:tbl"), slices.Index(ids, "slot:0"); i > j {
		t.Errorf("table OCR at %d, after the first tool group at %d; the config put it first", i, j)
	}

	// More opens with OCR first; picking it ends the capture with OCR.
	more, _ := findButton(bar, "tb:more")
	clickAt(hwnd, more)
	time.Sleep(150 * time.Millisecond)
	var menu []hitButton
	var shown Rect
	inSession(hwnd, func(s *interactiveSession) {
		menu = slices.Clone(s.popButtons)
		shown = s.tbPanelR.Union(s.popPanelR).Outset(12).Add(s.vs.Left, s.vs.Top)
	})
	snapScreen(t, shown, "capture_toolbar_live.png")
	if len(menu) == 0 || menu[0].id != "m:a:ocr" {
		t.Fatalf("More menu %v, want OCR first", buttonIDs(menu))
	}
	clickAt(hwnd, menu[0].rect)
	select {
	case r := <-done:
		if r.err != nil || r.res.Action != ActionOCR {
			t.Errorf("picking OCR from More ended with action %v, err %v; want OCR", r.res.Action, r.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("picking OCR from More did not end the capture")
	}

	// A right-click on the toolbar offers to customize it.
	customized := make(chan struct{}, 1)
	hwnd, done = startShot(t, ctx, SessionOptions{Toolbar: items, OnCustomizeToolbar: func() { customized <- struct{}{} }})
	inSession(hwnd, func(s *interactiveSession) { bar = slices.Clone(s.toolbarButtons) })
	grip, ok := findButton(bar, "tb:grip")
	if !ok {
		t.Fatal("the toolbar has no grip")
	}
	gx, gy := (grip.Left+grip.Right)/2, (grip.Top+grip.Bottom)/2
	send(hwnd, win.WM_RBUTTONDOWN, gx, gy)
	send(hwnd, win.WM_RBUTTONUP, gx, gy)
	time.Sleep(150 * time.Millisecond)
	inSession(hwnd, func(s *interactiveSession) { menu = slices.Clone(s.popButtons) })
	item, ok := findButton(menu, "tb:customize")
	if !ok {
		t.Fatalf("right-clicking the toolbar showed %v, want its customize item", buttonIDs(menu))
	}
	clickAt(hwnd, item)
	select {
	case r := <-done:
		if !errors.Is(r.err, ErrCanceled) {
			t.Errorf("customizing ended the capture with %v, want it canceled", r.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("customizing did not end the capture")
	}
	select {
	case <-customized:
	case <-time.After(time.Second):
		t.Error("customizing did not ask for the toolbar's settings")
	}
}
