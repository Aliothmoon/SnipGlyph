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

func checkWheel(t *testing.T, name string, l WheelLayout, n int, wa image.Rectangle, ordered bool) {
	t.Helper()
	if len(l.Slots) != n {
		t.Fatalf("%s: %d slices, want %d", name, len(l.Slots), n)
	}
	if l.Span() > 360.001 {
		t.Errorf("%s: slices cover %.0f°, more than a whole ring", name, l.Span())
	}
	for deg := 0.0; deg <= l.Span(); deg += 2 {
		x, y := polar(l.Center, l.Outer, l.Start+l.Dir*deg)
		if x < float64(wa.Min.X) || x > float64(wa.Max.X) || y < float64(wa.Min.Y) || y > float64(wa.Max.Y) {
			t.Errorf("%s: the ring leaves the work area at %.0f°", name, l.Start+l.Dir*deg)
			break
		}
	}
	if arc := l.Slice * math.Pi / 180 * (l.Inner + l.Outer) / 2; arc < wheelMinArcDIP*l.scale-0.5 {
		t.Errorf("%s: slices %.0f px wide, too narrow for their icons", name, arc)
	}
	for i, s := range l.Slots {
		if got := l.SlotAt(s); got != i {
			t.Errorf("%s: SlotAt(slice %d) = %d", name, i, got)
		}
		if !l.InKeepZone(s) {
			t.Errorf("%s: slice %d outside the keep zone", name, i)
		}
		if !s.In(l.Bounds()) {
			t.Errorf("%s: slice %d outside Bounds %v", name, i, l.Bounds())
		}
		if ordered && i > 0 && s.Y < l.Slots[i-1].Y {
			t.Errorf("%s: slice %d (y=%d) above slice %d (y=%d), want top to bottom", name, i, s.Y, i-1, l.Slots[i-1].Y)
		}
	}
}

func TestLayoutWheelIsAPieAroundTheBall(t *testing.T) {
	wa := image.Rect(0, 0, 1920, 1040)
	for _, scale := range []float64{1, 1.5} {
		for n := 1; n <= MaxWheelTools+1; n++ {
			// Docked where the ball docks by default: 12 DIP in from the right edge.
			dock := wa.Max.X - int((ballWindowDIP/2+12)*scale)
			right := LayoutWheel(image.Pt(dock, 300), n, wa, scale)
			checkWheel(t, "right edge", right, n, wa, true)
			if right.Full {
				t.Errorf("right edge: a whole ring runs off the screen")
			}
			if mid := right.Slots[n/2]; n > 1 && mid.X >= dock {
				t.Errorf("right edge: middle slice at x=%d, want it left of the ball", mid.X)
			}
			// It hugs the ball, moving out a little only for the fullest wheels.
			limit := 6.0
			if n > 5 {
				limit = 12
			}
			if gap := right.Inner - BallDIP/2*scale; gap > limit*scale {
				t.Errorf("right edge, %d slices at scale %.1f: %.0f px between the ball and the ring, want it close", n, scale, gap)
			}
			left := LayoutWheel(image.Pt(30, 500), n, wa, scale)
			checkWheel(t, "left edge", left, n, wa, true)
			if mid := left.Slots[n/2]; n > 1 && mid.X <= 30 {
				t.Errorf("left edge: middle slice at x=%d, want it right of the ball", mid.X)
			}
			checkWheel(t, "bottom-right corner", LayoutWheel(image.Pt(1890, 1015), n, wa, scale), n, wa, true)
			checkWheel(t, "top-left corner", LayoutWheel(image.Pt(20, 20), n, wa, scale), n, wa, true)

			// With room all round, a whole ring, its first slice on top.
			free := LayoutWheel(image.Pt(1200, 520), n, wa, scale)
			checkWheel(t, "mid-screen", free, n, wa, false)
			if !free.Full {
				t.Errorf("mid-screen: %d slices cover %.0f°, want a whole ring", n, free.Span())
			}
			if top := free.Slots[0]; abs(top.X-1200) > 2 || top.Y >= 520 {
				t.Errorf("mid-screen: first slice at %v, want it straight above the ball", top)
			}
		}
	}
}

func abs(v int) int { return max(v, -v) }

func TestWheelPicksBySliceDirection(t *testing.T) {
	wa := image.Rect(0, 0, 1920, 1040)
	l := LayoutWheel(image.Pt(1880, 500), 5, wa, 1)
	mid := l.Slots[2]
	toward := func(d float64) image.Point {
		dx, dy := float64(mid.X-l.Center.X), float64(mid.Y-l.Center.Y)
		k := d / math.Hypot(dx, dy)
		return image.Pt(l.Center.X+int(dx*k), l.Center.Y+int(dy*k))
	}
	if got := l.SlotAt(toward(10)); got != -1 {
		t.Errorf("on the ball: SlotAt = %d, want none", got)
	}
	// Between the ball and the ring, and on the ring's outer edge, the direction decides.
	for _, d := range []float64{l.Inner - 1, l.Outer - 1} {
		if got := l.SlotAt(toward(d)); got != 2 {
			t.Errorf("%.0f px out toward slice 2: SlotAt = %d", d, got)
		}
	}
	if far := toward(l.Outer + 40); l.SlotAt(far) != -1 || l.InKeepZone(far) {
		t.Errorf("%v, well past the ring, picks a slice or keeps the wheel open", far)
	}
	if behind := image.Pt(l.Center.X+50, l.Center.Y); l.SlotAt(behind) != -1 || l.InKeepZone(behind) {
		t.Errorf("%v, on the screen-edge side where the ring has no slices, picks one or keeps the wheel open", behind)
	}
}
