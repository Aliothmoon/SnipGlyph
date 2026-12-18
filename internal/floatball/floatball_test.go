package floatball

import (
	"image"
	"math"
	"testing"
	"time"
)

func TestHideTodayAutoResumesNextDay(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Enabled = true
	day1 := time.Date(2026, 12, 7, 15, 0, 0, 0, time.Local)
	day2 := day1.Add(24 * time.Hour)

	cfg.HideUntilDate = day1.Format("2006-01-02")
	if cfg.ShouldShowToday(day1) {
		t.Fatalf("expected hidden on same calendar day")
	}
	if !cfg.ShouldShowToday(day2) {
		t.Fatalf("expected automatic restore on next calendar day")
	}
	cfg.PermanentlyClosed = true
	if cfg.ShouldShowToday(day2) {
		t.Fatalf("permanently closed should stay hidden")
	}
}

func TestClampAndWildcardProcessIgnore(t *testing.T) {
	wa := image.Rect(0, 0, 1920, 1040)
	x, y, edge := ClampPositionToScreen(2100, -50, 48, 48, wa)
	if x != 1920-24 || y != -24 || edge != 1 {
		t.Fatalf("unexpected clamp: x=%d y=%d edge=%d", x, y, edge)
	}
	if !MatchIgnoreProcess(`C:\Games\Valorant-Win64-Shipping.exe`, []string{"*valorant*", "cs2.exe"}) {
		t.Fatalf("wildcard ignore failed")
	}
	if MatchIgnoreProcess("notepad.exe", []string{"*valorant*", "cs2.exe"}) {
		t.Fatalf("unexpected match for notepad.exe")
	}
}

func TestConfigEffectiveDropAction(t *testing.T) {
	var c Config
	if got := c.EffectiveDropAction(); got != DropActionPin {
		t.Fatalf("empty DropAction = %q, want %q", got, DropActionPin)
	}
	for _, tc := range []struct {
		in, want string
	}{
		{"editor", DropActionEditor},
		{" STITCH ", DropActionStitch},
		{"Compress", DropActionCompress},
		{"unknown", DropActionPin},
	} {
		c.DropAction = tc.in
		got := c.EffectiveDropAction()
		if got != tc.want {
			t.Errorf("EffectiveDropAction(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if DropActionLabel(got) == "" {
			t.Errorf("empty DropActionLabel(%q)", got)
		}
	}
}

// An old saved list (the first eight tools, with labels) keeps its order and places and
// gains the newer tools in More; unknown and repeated IDs are dropped.
func TestNormalizeButtonsMigratesOldLists(t *testing.T) {
	old := []ToolButton{
		{ID: ToolRecord, Visibility: VisWheel},
		{ID: ToolCapture, Visibility: VisWheel},
		{ID: "gone", Visibility: VisWheel},
		{ID: ToolCapture, Visibility: VisHidden},
		{ID: ToolOCR, Visibility: VisHidden},
	}
	got := NormalizeButtons(old)
	if len(got) != len(DefaultButtons()) {
		t.Fatalf("%d tools, want every known tool (%d)", len(got), len(DefaultButtons()))
	}
	want := []ToolButton{{ToolRecord, VisWheel}, {ToolCapture, VisWheel}, {ToolOCR, VisHidden}}
	for i, w := range want {
		if got[i] != w {
			t.Errorf("tool %d = %+v, want %+v", i, got[i], w)
		}
	}
	for _, b := range got {
		if b.ID == ToolWhiteboard && b.Visibility != VisMoreTools {
			t.Errorf("new tool %q placed %d, want More", b.ID, b.Visibility)
		}
	}
	if d := NormalizeButtons(nil); len(d) != len(DefaultButtons()) || d[0] != (ToolButton{ToolCapture, VisWheel}) {
		t.Errorf("empty list = %+v, want the defaults", d)
	}
}

func TestNormalizeButtonsCapsTheWheel(t *testing.T) {
	var all []ToolButton
	for _, b := range DefaultButtons() {
		all = append(all, ToolButton{b.ID, VisWheel})
	}
	wheel, more := Config{Buttons: all}.VisibleButtons()
	if len(wheel) != MaxWheelTools {
		t.Errorf("%d tools on the wheel, want %d", len(wheel), MaxWheelTools)
	}
	if len(wheel)+len(more) != len(all) {
		t.Errorf("wheel %d + more %d, want all %d tools shown", len(wheel), len(more), len(all))
	}
}

func checkWheel(t *testing.T, name string, l WheelLayout, n int, wa image.Rectangle) {
	t.Helper()
	if len(l.Slots) != n {
		t.Fatalf("%s: %d slots, want %d", name, len(l.Slots), n)
	}
	pad := int(l.ButtonR)
	for i, s := range l.Slots {
		if s.X-pad < wa.Min.X || s.X+pad > wa.Max.X || s.Y-pad < wa.Min.Y || s.Y+pad > wa.Max.Y {
			t.Errorf("%s: button %d at %v leaves the work area %v", name, i, s, wa)
		}
		if i > 0 {
			p := l.Slots[i-1]
			if s.Y < p.Y {
				t.Errorf("%s: button %d (y=%d) above button %d (y=%d), want top to bottom", name, i, s.Y, i-1, p.Y)
			}
			if d := math.Hypot(float64(s.X-p.X), float64(s.Y-p.Y)); d < 2*l.ButtonR+4 {
				t.Errorf("%s: buttons %d and %d only %.0f px apart", name, i-1, i, d)
			}
		}
		if got := l.SlotAt(s); got != i {
			t.Errorf("%s: SlotAt(button %d) = %d", name, i, got)
		}
		if !l.InKeepZone(s) {
			t.Errorf("%s: button %d outside the keep zone", name, i)
		}
		if !s.In(l.Bounds()) {
			t.Errorf("%s: button %d outside Bounds %v", name, i, l.Bounds())
		}
	}
}

func TestLayoutWheelOpensTowardTheScreen(t *testing.T) {
	wa := image.Rect(0, 0, 1920, 1040)
	for _, scale := range []float64{1, 1.5} {
		for n := 1; n <= MaxWheelTools+1; n++ {
			right := LayoutWheel(image.Pt(1880, 300), n, wa, scale)
			checkWheel(t, "right edge", right, n, wa)
			for _, s := range right.Slots {
				if s.X > 1880 {
					t.Errorf("right edge: button at x=%d, want it left of the ball", s.X)
				}
			}
			left := LayoutWheel(image.Pt(30, 500), n, wa, scale)
			checkWheel(t, "left edge", left, n, wa)
			for _, s := range left.Slots {
				if s.X < 30 {
					t.Errorf("left edge: button at x=%d, want it right of the ball", s.X)
				}
			}
			checkWheel(t, "bottom-right corner", LayoutWheel(image.Pt(1890, 1015), n, wa, scale), n, wa)
			checkWheel(t, "top-left corner", LayoutWheel(image.Pt(20, 20), n, wa, scale), n, wa)
		}
	}
}

func TestWheelKeepZoneCoversThePathFromTheBall(t *testing.T) {
	wa := image.Rect(0, 0, 1920, 1040)
	l := LayoutWheel(image.Pt(1880, 500), 5, wa, 1)
	mid := l.Slots[2]
	half := image.Pt((mid.X+l.Center.X)/2, (mid.Y+l.Center.Y)/2)
	if !l.InKeepZone(half) {
		t.Errorf("halfway from the ball to a button (%v) closes the wheel", half)
	}
	if l.SlotAt(half) != -1 {
		t.Errorf("halfway from the ball picks button %d", l.SlotAt(half))
	}
	if far := image.Pt(l.Center.X-400, l.Center.Y); l.InKeepZone(far) {
		t.Errorf("%v, far past the buttons, keeps the wheel open", far)
	}
	if behind := image.Pt(l.Center.X+60, l.Center.Y); l.InKeepZone(behind) {
		t.Errorf("%v, on the far side of the ball, keeps the wheel open", behind)
	}
}
