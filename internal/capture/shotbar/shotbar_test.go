package shotbar

import (
	"slices"
	"testing"
)

func TestNormalize(t *testing.T) {
	if got := Normalize(nil); !slices.Equal(got, Default()) {
		t.Fatalf("Normalize(nil) = %v, want the default", got)
	}
	got := Normalize([]Item{
		{OCR, InMore}, {"bogus", OnBar}, {OCR, OnBar}, {More, Hidden}, {Pencil, Place(9)},
	})
	if got[0] != (Item{OCR, InMore}) {
		t.Errorf("first = %v, want OCR kept in More", got[0])
	}
	if got[1] != (Item{More, OnBar}) {
		t.Errorf("More = %v, want it forced onto the bar", got[1])
	}
	if got[2] != (Item{Pencil, OnBar}) {
		t.Errorf("Pencil = %v, want a bad place mended to the bar", got[2])
	}
	if len(got) != len(defaults) {
		t.Fatalf("got %d buttons, want all %d, each once", len(got), len(defaults))
	}
	if i := slices.Index(IDs(got, InMore), TableOCR); i < 0 {
		t.Error("a button the list lacked did not come back in its default place")
	}
}

func TestIDsCountAppendIDs(t *testing.T) {
	items := Move(Default(), Pin, Hidden, 0)
	for _, p := range []Place{OnBar, InMore, Hidden} {
		var want []string
		for _, it := range items {
			if it.Place == p {
				want = append(want, it.ID)
			}
		}
		if got := IDs(items, p); !slices.Equal(got, want) {
			t.Errorf("IDs(%d) = %v, want %v", p, got, want)
		}
		if n := Count(items, p); n != len(want) {
			t.Errorf("Count(%d) = %d, want %d", p, n, len(want))
		}
		if got := AppendIDs([]string{"x"}, items, p); !slices.Equal(got, append([]string{"x"}, want...)) {
			t.Errorf("AppendIDs(%d) = %v, want x then %v", p, got, want)
		}
	}
	if got := IDs(Default(), Hidden); got != nil {
		t.Errorf("IDs of an empty place = %#v, want nil", got)
	}
	var room [8]string
	if n := testing.AllocsPerRun(10, func() { AppendIDs(room[:0], items, InMore) }); n != 0 {
		t.Errorf("AppendIDs with room allocated %v times", n)
	}
}

func TestMove(t *testing.T) {
	items := Default()
	// Onto the bar, first.
	items = Move(items, TableOCR, OnBar, 0)
	if bar := IDs(items, OnBar); bar[0] != TableOCR {
		t.Errorf("bar starts %v, want %s first", bar[:3], TableOCR)
	}
	// Within the bar, before what is then (without it) the fourth button.
	items = Move(items, TableOCR, OnBar, 3)
	if bar := IDs(items, OnBar); bar[3] != TableOCR {
		t.Errorf("bar = %v, want %s fourth", bar, TableOCR)
	}
	// Into More, past its end.
	items = Move(items, Geometry, InMore, 99)
	if more := IDs(items, InMore); more[len(more)-1] != Geometry {
		t.Errorf("More = %v, want %s last", more, Geometry)
	}
	// Hidden.
	items = Move(items, Pin, Hidden, 0)
	if h := IDs(items, Hidden); !slices.Equal(h, []string{Pin}) {
		t.Errorf("hidden = %v, want [%s]", h, Pin)
	}
	// More stays on the bar.
	if got := Move(items, More, Hidden, 0); !slices.Equal(got, items) {
		t.Error("More moved off the bar")
	}
	if len(Normalize(items)) != len(items) {
		t.Error("moves lost or doubled a button")
	}
}
