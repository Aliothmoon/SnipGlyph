package selbar

import (
	"math"
	"testing"
)

func TestGestureDetectorCoreFlows(t *testing.T) {
	const hwnd uintptr = 0x1234
	winRect := Rect{Left: 0, Top: 0, Right: 1000, Bottom: 700}
	mkEv := func(kind MouseEventKind, x, y int32, tm uint32) RawMouseEvent {
		return RawMouseEvent{
			Kind:           kind,
			Point:          Point{X: x, Y: y},
			TimeMs:         tm,
			HWND:           hwnd,
			RootHWND:       hwnd,
			WindowRect:     winRect,
			ForegroundHWND: hwnd,
			ForegroundRect: winRect,
		}
	}

	t.Run("EuclideanJitterVsDrag", func(t *testing.T) {
		d := NewGestureDetector(500)
		d.OnEvent(mkEv(EventLeftDown, 100, 100, 1000))
		// (5,4) has distance 6.4 < 8px
		if out := d.OnEvent(mkEv(EventLeftUp, 105, 104, 1100)); out.Action != GestureNone {
			t.Fatalf("expected jitter ignored, got %+v", out)
		}
		d.OnEvent(mkEv(EventLeftDown, 100, 100, 2000))
		// (6,6) has distance 8.49 >= 8px
		out := d.OnEvent(mkEv(EventLeftUp, 106, 106, 2150))
		if out.Action != GestureTrigger || out.Trigger.Kind != TriggerDrag {
			t.Fatalf("expected drag trigger, got %+v", out)
		}
	})

	t.Run("WindowMoveRejected", func(t *testing.T) {
		d := NewGestureDetector(500)
		d.OnEvent(mkEv(EventLeftDown, 100, 10, 1000))
		up := mkEv(EventLeftUp, 240, 10, 1300)
		up.WindowRect = Rect{Left: 140, Top: 0, Right: 1140, Bottom: 700}
		up.ForegroundRect = up.WindowRect
		if out := d.OnEvent(up); out.Action != GestureNone {
			t.Fatalf("window drag must be ignored, got %+v", out)
		}
	})

	t.Run("OvershotDragFromForegroundAllowed", func(t *testing.T) {
		d := NewGestureDetector(500)
		d.OnEvent(mkEv(EventLeftDown, 100, 100, 1000))
		up := mkEv(EventLeftUp, 1500, 800, 1300)
		up.HWND = 0x9999
		up.RootHWND = 0x9999
		// Foreground window stayed the same and unmoved.
		out := d.OnEvent(up)
		if out.Action != GestureTrigger || out.Trigger.Kind != TriggerDrag || out.Trigger.HWND != hwnd {
			t.Fatalf("expected overshot drag to keep down HWND, got %+v", out)
		}
	})

	t.Run("DoubleAndTripleClick", func(t *testing.T) {
		d := NewGestureDetector(500)
		d.OnEvent(mkEv(EventLeftDown, 200, 200, 1000))
		d.OnEvent(mkEv(EventLeftUp, 200, 200, 1040))
		d.OnEvent(mkEv(EventLeftDown, 201, 200, 1200))
		out2 := d.OnEvent(mkEv(EventLeftUp, 201, 200, 1240))
		if out2.Action != GestureTrigger || out2.Trigger.Kind != TriggerDoubleClick {
			t.Fatalf("expected double-click, got %+v", out2)
		}
		d.OnEvent(mkEv(EventLeftDown, 201, 200, 1400))
		out3 := d.OnEvent(mkEv(EventLeftUp, 201, 200, 1440))
		if out3.Action != GestureTrigger || out3.Trigger.Kind != TriggerDoubleClick {
			t.Fatalf("expected triple-click re-trigger, got %+v", out3)
		}
	})

	t.Run("HoldFiresOnceAndSuppressesRelease", func(t *testing.T) {
		d := NewGestureDetector(500)
		d.OnEvent(mkEv(EventLeftDown, 300, 300, 1000))
		if out := d.Tick(1400, 500); out.Action != GestureNone {
			t.Fatalf("hold fired too early: %+v", out)
		}
		out := d.Tick(1500, 500)
		if out.Action != GestureTrigger || out.Trigger.Kind != TriggerHold {
			t.Fatalf("expected hold trigger, got %+v", out)
		}
		if out := d.Tick(1700, 500); out.Action != GestureNone {
			t.Fatalf("hold fired twice: %+v", out)
		}
		if out := d.OnEvent(mkEv(EventLeftUp, 320, 300, 1750)); out.Action != GestureNone {
			t.Fatalf("release after hold must be inert, got %+v", out)
		}
	})

	t.Run("TickRolloverSafety", func(t *testing.T) {
		before := uint32(math.MaxUint32 - 20)
		after := uint32(25)
		if IsStaleEvent(after, before) {
			t.Fatalf("event after wrap should not be stale")
		}
		if !IsStaleEvent(before, after) {
			t.Fatalf("event before wrap should be stale")
		}
	})
}

func TestAnchorAvoidBandAndMultiMonitorFlip(t *testing.T) {
	// Secondary monitor to the left of primary (negative X).
	s := Selection{
		Text:        "hello world",
		PosLevel:    PosSelFull,
		StartTop:    Point{X: -1400, Y: 500},
		StartBottom: Point{X: -1400, Y: 524},
		EndTop:      Point{X: -900, Y: 500},
		EndBottom:   Point{X: -900, Y: 524},
		MouseStart:  Point{X: -1395, Y: 515},
		MouseEnd:    Point{X: -905, Y: 507}, // Slight upward wobble on single line
	}
	a, ok := s.AnchorWith(0, 1.0)
	if !ok {
		t.Fatal("expected valid anchor")
	}
	if a.Place != PlaceBelow || a.X != -900 {
		t.Fatalf("wobble should stay forward/below at end X=-900, got %+v", a)
	}

	// Near bottom edge of secondary monitor: must flip above selection without covering it.
	work := Rect{Left: -1920, Top: 0, Right: 0, Bottom: 550}
	x, y, place := FitBarRect(a, 240, 40, work, 8)
	if place != PlaceAbove {
		t.Fatalf("expected flip to PlaceAbove near bottom edge, got %v", place)
	}
	if y+40 > s.StartTop.Y {
		t.Fatalf("flipped bar bottom (%d) overlaps selection top (%d)", y+40, s.StartTop.Y)
	}
	if x < work.Left+8 || x+240 > work.Right-8 {
		t.Fatalf("bar x=%d out of secondary monitor bounds %+v", x, work)
	}
}

func TestCleanUIATextAndMeaningfulness(t *testing.T) {
	if got := CleanUIAText("foo\n\uFFFC\nbar"); got != "foobar" {
		t.Fatalf("unexpected cleaned text: %q", got)
	}
	if IsMeaningfulText("  \t\r\n\x00 ") {
		t.Fatal("whitespace/control-only text should not be meaningful")
	}
	if !IsMeaningfulText("你好") {
		t.Fatal("CJK text should be meaningful")
	}
}
