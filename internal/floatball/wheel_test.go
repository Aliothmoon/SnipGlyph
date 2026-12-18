package floatball

import (
	"image"
	"math"
	"math/rand/v2"
	"reflect"
	"testing"
)

// The shortcut for circles well inside the work area lays a wheel out exactly as sampling
// them degree by degree does: where the whole wheel fits, and anywhere else.
func TestLayoutWheelShortcutMatchesSampling(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	scales := []float64{1, 1.25, 1.5, 1.75, 2, 2.5, 3}
	fitting := 0
	for range 3000 {
		scale := scales[rng.IntN(len(scales))]
		n := 1 + rng.IntN(24)
		center := image.Pt(rng.IntN(8000)-4000, rng.IntN(8000)-4000)
		var wa image.Rectangle
		fits := rng.IntN(2) == 0
		if fits {
			// Room for the widest wheel all round, and some more on each side.
			r := int(math.Ceil((wheelMaxRadiusDIP+wheelEdgePadDIP)*scale)) + 2
			wa = image.Rect(center.X-r-rng.IntN(500), center.Y-r-rng.IntN(500), center.X+r+rng.IntN(500), center.Y+r+rng.IntN(500))
		} else {
			// Anything from a tiny work area to a screen, the ball anywhere near it.
			w, h := 60+rng.IntN(3000), 60+rng.IntN(2000)
			wa = image.Rect(0, 0, w, h).Add(center.Sub(image.Pt(rng.IntN(w+200)-100, rng.IntN(h+200)-100)))
		}
		got := layoutWheel(center, n, wa, scale, true)
		want := layoutWheel(center, n, wa, scale, false)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%d slices at %v in %v, scale %.2f:\nshortcut %+v\nsampled  %+v", n, center, wa, scale, got, want)
		}
		if fits {
			fitting++
			for k, r := range got.Rings {
				if !r.Full {
					t.Fatalf("%d slices at %v in %v, scale %.2f: ring %d is not whole with room all round", n, center, wa, scale, k)
				}
			}
		}
	}
	// The settings preview's own rooms.
	for _, room := range []image.Rectangle{image.Rect(-1000, -1000, 1000, 1000), image.Rect(-100000, -100000, 100000, 100000)} {
		for _, scale := range scales {
			for n := 1; n <= 24; n++ {
				if got, want := LayoutWheel(image.Point{}, n, room, scale), layoutWheel(image.Point{}, n, room, scale, false); !reflect.DeepEqual(got, want) {
					t.Fatalf("%d slices in %v, scale %.2f: shortcut %+v, sampled %+v", n, room, scale, got, want)
				}
			}
		}
	}
	if fitting == 0 {
		t.Fatal("no wheel had room all round")
	}
}

// outlineBounds is Bounds taken from the rings' outline, point by point, as the window region
// draws it.
func outlineBounds(l WheelLayout) image.Rectangle {
	m := wheelShadowDIP * l.scale
	b := image.Rectangle{Min: l.Center, Max: l.Center}
	grow := func(p image.Point) {
		b.Min.X, b.Min.Y = min(b.Min.X, p.X), min(b.Min.Y, p.Y)
		b.Max.X, b.Max.Y = max(b.Max.X, p.X+1), max(b.Max.Y, p.Y+1)
	}
	for _, r := range l.Rings {
		if r.Full {
			o := int(math.Ceil(r.Outer + m))
			grow(l.Center.Sub(image.Pt(o, o)))
			grow(l.Center.Add(image.Pt(o, o)))
			continue
		}
		for _, p := range l.arcPolygon(r, ballWindowDIP/2*l.scale-1, r.Outer+m) {
			grow(p)
		}
	}
	return b
}

// Bounds, worked out from the rings' corners and the points where they cross an axis, keeps
// within a pixel of their outline, and costs no allocation.
func TestWheelBoundsMatchTheOutline(t *testing.T) {
	wa := image.Rect(0, 0, 1920, 1040)
	rng := rand.New(rand.NewPCG(3, 4))
	partial := 0
	for range 4000 {
		scale := []float64{1, 1.25, 1.5, 2, 2.5}[rng.IntN(5)]
		n := 1 + rng.IntN(20)
		// Mostly near an edge or a corner, where the rings do not go all the way round.
		pick := func(lo, hi int) int {
			if rng.IntN(3) > 0 {
				return []int{lo, hi}[rng.IntN(2)] + []int{1, -1}[rng.IntN(2)]*rng.IntN(120)
			}
			return lo + rng.IntN(hi-lo)
		}
		l := LayoutWheel(image.Pt(pick(wa.Min.X, wa.Max.X), pick(wa.Min.Y, wa.Max.Y)), n, wa, scale)
		for _, r := range l.Rings {
			if !r.Full {
				partial++
			}
		}
		got, want := l.Bounds(), outlineBounds(l)
		if abs(got.Min.X-want.Min.X) > 1 || abs(got.Min.Y-want.Min.Y) > 1 || abs(got.Max.X-want.Max.X) > 1 || abs(got.Max.Y-want.Max.Y) > 1 {
			t.Fatalf("%d slices at %v, scale %.2f: Bounds %v, outline %v", n, l.Center, scale, got, want)
		}
		for i := range l.Slots {
			if !l.Slots[i].In(got) {
				t.Fatalf("%d slices at %v, scale %.2f: slice %d at %v outside Bounds %v", n, l.Center, scale, i, l.Slots[i], got)
			}
		}
	}
	if partial == 0 {
		t.Fatal("every ring went all the way round")
	}
	l := LayoutWheel(image.Pt(dock(wa, 1.5), 400), 15, wa, 1.5)
	if a := testing.AllocsPerRun(100, func() { l.TipAnchor(7) }); a != 0 {
		t.Errorf("TipAnchor allocates %.0f times", a)
	}
}

// The settings preview lays its wheels out with room all round them.
func BenchmarkLayoutWheel(b *testing.B) {
	wa := image.Rect(0, 0, 1920, 1040)
	room := image.Rect(-100000, -100000, 100000, 100000)
	for _, c := range []struct {
		name   string
		center image.Point
		n      int
		wa     image.Rectangle
	}{
		{"preview/5", image.Pt(180, 140), 5, room},
		{"preview/15", image.Pt(180, 140), 15, room},
		{"mid-screen/5", image.Pt(1200, 520), 5, wa},
		{"right-edge/5", image.Pt(dock(wa, 1.5), 400), 5, wa},
		{"right-edge/15", image.Pt(dock(wa, 1.5), 400), 15, wa},
	} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				LayoutWheel(c.center, c.n, c.wa, 1.5)
			}
		})
	}
}

// A wheel against the screen edge, whose rings do not go all the way round.
func BenchmarkWheelTipAnchor(b *testing.B) {
	wa := image.Rect(0, 0, 1920, 1040)
	for _, n := range []int{5, 15} {
		l := LayoutWheel(image.Pt(dock(wa, 1.5), 400), n, wa, 1.5)
		b.Run(map[int]string{5: "5", 15: "15"}[n], func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				l.TipAnchor(n / 2)
			}
		})
	}
}

// A wheel with room all round reaches as far out as LayoutWheel lays it, at any size and
// scale, worked out without laying it out or allocating.
func TestFreeWheelOuterEdgeMatchesLayout(t *testing.T) {
	room := image.Rect(-100000, -100000, 100000, 100000)
	for _, sc := range []float64{0.5, 0.6, 0.75, 0.9, 1, 1.25, 1.5, 1.75, 2, 2.5, 3} {
		for n := 0; n <= 80; n++ {
			want := LayoutWheel(image.Point{}, max(1, n), room, sc).OuterEdge()
			if got := freeWheelOuterEdge(n, sc); got != want {
				t.Errorf("n=%d scale=%v: outer edge %v, LayoutWheel's %v", n, sc, got, want)
			}
		}
	}
	if a := testing.AllocsPerRun(100, func() { _ = freeWheelOuterEdge(MaxWheelTools, 1.25) }); a != 0 {
		t.Errorf("freeWheelOuterEdge allocates %v times", a)
	}
}
