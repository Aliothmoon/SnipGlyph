//go:build windows

package selbar

import (
	"runtime"
	"testing"
	"unsafe"
)

func TestWin64StructSizesAndDismissKeys(t *testing.T) {
	if got := unsafe.Sizeof(variant{}); got != 24 {
		t.Fatalf("VARIANT size = %d, want 24 on amd64", got)
	}
	for _, vk := range []uint32{0x10, 0x11, 0x12, 0x5B, 0x5C, 0x14, 0x2C, 0xAD, 0xB3} {
		if isDismissKey(vk) {
			t.Errorf("modifier/lock/media vk %#x must not dismiss toolbar", vk)
		}
	}
	for _, vk := range []uint32{'A', '0', 0x20, 0x08, 0x0D, 0x1B, 0x25, 0xE5} {
		if !isDismissKey(vk) {
			t.Errorf("typing/editing vk %#x should dismiss toolbar", vk)
		}
	}
}

func TestUIAClientSmokeAndPropertyConditions(t *testing.T) {
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		cli, err := newUIAClient()
		if err != nil {
			done <- err
			return
		}
		defer cli.close()

		// Verify I4 VARIANT CreatePropertyCondition (exercises Win64 >8-byte struct ABI).
		vI4 := makeVariantI4(ctToolBar)
		cond1 := cli.createPropertyCondition(uiaControlTypePropertyID, &vI4)
		if cond1 == nil {
			t.Errorf("createPropertyCondition(ControlType=ToolBar) returned nil")
		} else {
			releaseCOM(cond1)
		}

		// Verify BSTR VARIANT CreatePropertyCondition.
		vStr := makeVariantBSTR("addressEditBox")
		cond2 := cli.createPropertyCondition(uiaAutomationIDPropertyID, &vStr)
		vStr.clear()
		if cond2 == nil {
			t.Errorf("createPropertyCondition(AutomationId) returned nil")
		} else {
			releaseCOM(cond2)
		}

		if w := cli.getControlViewWalker(); w == nil {
			t.Errorf("getControlViewWalker returned nil")
		} else {
			releaseCOM(w)
		}
		done <- nil
	}()
	if err := <-done; err != nil {
		t.Fatalf("UIA smoke test failed: %v", err)
	}
}

func TestMouseHookStartWakeStop(t *testing.T) {
	hk, err := StartMouseHook()
	if err != nil {
		t.Fatalf("StartMouseHook failed: %v", err)
	}
	hk.Wake()
	ev := <-hk.Events()
	if ev.Kind != EventWake {
		t.Fatalf("expected EventWake, got %v", ev.Kind)
	}
	hk.Stop()
}

func TestCursorMatchingAndInteriorProbePoints(t *testing.T) {
	initCursors()
	if !IsCursorIBeam(hCursorIBeam) {
		t.Fatal("expected hCursorIBeam to match IsCursorIBeam")
	}
	if !CursorMatches(0, []CursorKind{CursorHidden}) {
		t.Fatal("expected 0 cursor to match CursorHidden")
	}
	if !CursorMatches(hCursorIBeam, []CursorKind{CursorIbeam, CursorArrow}) {
		t.Fatal("expected ibeam to match allowed list")
	}
	if !CursorMatches(999999, []CursorKind{CursorCustom}) {
		t.Fatal("expected custom cursor handle to match CursorCustom")
	}
	pts := dragInteriorProbePoints(Point{X: 100, Y: 100}, Point{X: 400, Y: 700})
	want := [3]Point{{X: 250, Y: 400}, {X: 200, Y: 300}, {X: 300, Y: 500}}
	if pts != want {
		t.Fatalf("dragInteriorProbePoints = %+v, want %+v", pts, want)
	}
}
