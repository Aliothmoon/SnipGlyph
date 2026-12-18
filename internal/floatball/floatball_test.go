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
	for k, r := range l.Rings {
		if r.Span() > 360.001 {
			t.Errorf("%s: ring %d covers %.0f°, more than a whole ring", name, k, r.Span())
		}
		if k > 0 && r.Inner < l.Rings[k-1].Outer {
			t.Errorf("%s: ring %d overlaps ring %d", name, k, k-1)
		}
		for deg := 0.0; deg <= r.Span(); deg += 2 {
			x, y := polar(l.Center, r.Outer, r.Start+r.Dir*deg)
			if x < float64(wa.Min.X) || x > float64(wa.Max.X) || y < float64(wa.Min.Y) || y > float64(wa.Max.Y) {
				t.Errorf("%s: ring %d leaves the work area at %.0f°", name, k, r.Start+r.Dir*deg)
				break
			}
		}
		if arc := r.Slice * math.Pi / 180 * (r.Inner + r.Outer) / 2; arc < wheelMinArcDIP*l.scale-0.5 {
			t.Errorf("%s: ring %d's slices are %.0f px wide, too narrow for their icons", name, k, arc)
		}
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
		if r := l.RingOf(i); ordered && i > r.First && s.Y < l.Slots[i-1].Y {
			t.Errorf("%s: slice %d (y=%d) above slice %d (y=%d), want top to bottom", name, i, s.Y, i-1, l.Slots[i-1].Y)
		}
		// Its tooltip stays clear of the wheel.
		anchor, _ := l.TipAnchor(i)
		if anchor.Overlaps(l.Bounds().Inset(1)) && l.InKeepZone(anchor.Min) && l.dist(anchor.Min) < l.OuterEdge() {
			t.Errorf("%s: slice %d's tooltip anchor %v sits on the wheel", name, i, anchor)
		}
	}
}

func dock(wa image.Rectangle, scale float64) int {
	return wa.Max.X - int((ballWindowDIP/2+12)*scale) // where the ball docks by default: 12 DIP in from the right edge
}

func TestLayoutWheelIsAPieAroundTheBall(t *testing.T) {
	wa := image.Rect(0, 0, 1920, 1040)
	for _, scale := range []float64{1, 1.5} {
		for n := 1; n <= MaxWheelTools+1; n++ {
			x := dock(wa, scale)
			right := LayoutWheel(image.Pt(x, 300), n, wa, scale)
			checkWheel(t, "right edge", right, n, wa, true)
			if len(right.Rings) != 1 || right.Rings[0].Full {
				t.Errorf("right edge, %d slices: %d rings, full=%v; want one ring, open toward the screen", n, len(right.Rings), right.Rings[0].Full)
			}
			if mid := right.Slots[n/2]; n > 1 && mid.X >= x {
				t.Errorf("right edge: middle slice at x=%d, want it left of the ball", mid.X)
			}
			// It hugs the ball, moving out a little only for the fullest wheels.
			limit := 6.0
			if n > 5 {
				limit = wheelGrowDIP
			}
			if gap := right.Rings[0].Inner - BallDIP/2*scale; gap > limit*scale {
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
			if !free.Rings[0].Full {
				t.Errorf("mid-screen: %d slices cover %.0f°, want a whole ring", n, free.Rings[0].Span())
			}
			if top := free.Slots[0]; abs(top.X-1200) > 2 || top.Y >= 520 {
				t.Errorf("mid-screen: first slice at %v, want it straight above the ball", top)
			}
		}
	}
}

// Every tool in More: rings outward from the ball, the first still hugging it.
func TestLayoutWheelAddsRingsForManySlices(t *testing.T) {
	wa := image.Rect(0, 0, 1920, 1040)
	_, more := DefaultConfig().VisibleButtons()
	for _, scale := range []float64{1, 1.5} {
		for _, c := range []struct {
			name    string
			center  image.Point
			ordered bool
		}{
			{"right edge", image.Pt(dock(wa, scale), 400), true},
			{"bottom-right corner", image.Pt(1890, 1015), true},
			{"mid-screen", image.Pt(1200, 520), false},
		} {
			l := LayoutWheel(c.center, len(more), wa, scale)
			checkWheel(t, c.name, l, len(more), wa, c.ordered)
			if gap := l.Rings[0].Inner - BallDIP/2*scale; gap > 6*scale {
				t.Errorf("%s at scale %.1f: first ring %.0f px from the ball, want it hugging", c.name, scale, gap)
			}
			for k := 1; k < len(l.Rings); k++ {
				if gap := l.Rings[k].Inner - l.Rings[k-1].Outer; gap > 6*scale {
					t.Errorf("%s at scale %.1f: %.0f px between rings %d and %d, want them close", c.name, scale, gap, k-1, k)
				}
			}
		}
	}
	if l := LayoutWheel(image.Pt(dock(wa, 1), 400), len(more), wa, 1); len(l.Rings) < 2 {
		t.Errorf("%d slices against the right edge fit one ring of %.0f°; want more rings, not a ring pushed far out", len(more), l.Rings[0].Span())
	}
}

func abs(v int) int { return max(v, -v) }

func TestWheelPicksBySliceDirection(t *testing.T) {
	wa := image.Rect(0, 0, 1920, 1040)
	l := LayoutWheel(image.Pt(1880, 500), 5, wa, 1)
	r := l.Rings[0]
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
	for _, d := range []float64{r.Inner - 1, r.Outer - 1} {
		if got := l.SlotAt(toward(d)); got != 2 {
			t.Errorf("%.0f px out toward slice 2: SlotAt = %d", d, got)
		}
	}
	if far := toward(r.Outer + 40); l.SlotAt(far) != -1 || l.InKeepZone(far) {
		t.Errorf("%v, well past the ring, picks a slice or keeps the wheel open", far)
	}
	if behind := image.Pt(l.Center.X+50, l.Center.Y); l.SlotAt(behind) != -1 || l.InKeepZone(behind) {
		t.Errorf("%v, on the screen-edge side where the ring has no slices, picks one or keeps the wheel open", behind)
	}
}

func TestQuickAction(t *testing.T) {
	for in, want := range map[string]string{
		"":      CenterNone, // the default
		ToolOCR: ToolOCR,
		"bogus": CenterNone,
	} {
		if got := (Config{CenterAction: in}).QuickAction(); got != want {
			t.Errorf("QuickAction(%q) = %q, want %q", in, got, want)
		}
	}
	choices := CenterChoices()
	if len(choices) != len(defaultTools)+1 || choices[0] != CenterNone {
		t.Fatalf("CenterChoices = %v, want none then every tool", choices)
	}
	for _, id := range choices[1:] {
		if (Config{CenterAction: id}).QuickAction() != id {
			t.Errorf("choice %q is not a quick action", id)
		}
	}
}

func TestMoveButton(t *testing.T) {
	bs := DefaultButtons()
	bs, ok := MoveButton(bs, ToolWhiteboard, VisWheel, 0)
	if w := ButtonIDs(bs, VisWheel); !ok || w[0] != ToolWhiteboard || len(w) != 5 {
		t.Fatalf("wheel %v (ok %v), want the whiteboard first of five", w, ok)
	}
	bs, _ = MoveButton(bs, ToolOCR, VisWheel, 99)
	if _, ok := MoveButton(bs, ToolTranslate, VisWheel, 0); ok {
		t.Error("a seventh tool went onto a full wheel")
	}
	if _, ok := MoveButton(bs, ToolOCR, VisWheel, 0); !ok {
		t.Error("reordering within a full wheel was refused")
	}
	bs, _ = MoveButton(bs, ToolPin, VisHidden, 0)
	if h := ButtonIDs(bs, VisHidden); len(h) != 1 || h[0] != ToolPin {
		t.Errorf("hidden %v, want [pin]", h)
	}
	if len(NormalizeButtons(bs)) != len(bs) {
		t.Error("moves lost or doubled a tool")
	}
}

// A drop on the first half of a slice goes before it, on the second half after it.
func TestInsertAt(t *testing.T) {
	room := image.Rect(-1000, -1000, 1000, 1000)
	l := LayoutWheel(image.Point{}, 4, room, 1)
	at := func(i int, f float64) image.Point {
		r, start := l.SliceEdge(i)
		x, y := polar(l.Center, (r.Inner+r.Outer)/2, start+r.Dir*r.Slice*f)
		return image.Pt(int(math.Round(x)), int(math.Round(y)))
	}
	for _, c := range []struct {
		slot int
		f    float64
		want int
	}{{0, 0.2, 0}, {0, 0.8, 1}, {2, 0.3, 2}, {3, 0.9, 4}} {
		if got, ok := l.InsertAt(at(c.slot, c.f)); !ok || got != c.want {
			t.Errorf("drop %.1f into slot %d: InsertAt = %d (ok %v), want %d", c.f, c.slot, got, ok, c.want)
		}
	}
	if _, ok := l.InsertAt(image.Point{}); ok {
		t.Error("a drop on the ball counts as one on the rings")
	}
}
