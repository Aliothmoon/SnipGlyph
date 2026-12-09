package capture

import (
	"slices"
	"testing"
)

func TestRectFromPointsIncludesBothEnds(t *testing.T) {
	r := rectFromPoints(10, 20, 4, 5)
	if r != (Rect{4, 5, 11, 21}) {
		t.Fatalf("got %+v", r)
	}
	if !r.Contains(10, 20) || !r.Contains(4, 5) {
		t.Fatal("endpoints not contained")
	}
}

func TestIntersectUnion(t *testing.T) {
	a, b := Rect{0, 0, 10, 10}, Rect{5, 5, 20, 20}
	if got := a.Intersect(b); got != (Rect{5, 5, 10, 10}) {
		t.Errorf("Intersect = %+v", got)
	}
	if got := a.Intersect(Rect{10, 0, 20, 10}); !got.Empty() {
		t.Errorf("touching rects intersect: %+v", got)
	}
	if got := a.Union(b); got != (Rect{0, 0, 20, 20}) {
		t.Errorf("Union = %+v", got)
	}
	if got := (Rect{}).Union(b); got != b {
		t.Errorf("empty Union = %+v", got)
	}
}

func TestChainAt(t *testing.T) {
	mon1, mon2 := Rect{0, 0, 1920, 1080}, Rect{1920, 0, 3840, 1080}
	editor := window{
		rect: Rect{100, 100, 900, 700},
		children: []Rect{
			{100, 100, 900, 700}, // client area same as window: deduplicated
			{120, 150, 880, 680}, // text area
			{120, 150, 300, 200}, // a button inside it
		},
	}
	behind := window{rect: Rect{0, 0, 1000, 1000}}
	l := layout{
		windows:  []window{editor, behind, {rect: Rect{0, 0, 3840, 1080}, desktop: true}},
		monitors: []Rect{mon1, mon2},
	}

	tests := []struct {
		name string
		x, y int
		want []Rect
	}{
		{"button", 130, 160, []Rect{{120, 150, 300, 200}, {120, 150, 880, 680}, editor.rect, mon1}},
		{"text area", 500, 500, []Rect{{120, 150, 880, 680}, editor.rect, mon1}},
		{"window behind", 950, 950, []Rect{behind.rect, mon1}},
		{"desktop", 3000, 500, []Rect{mon2}},
	}
	for _, tt := range tests {
		if got := l.chainAt(tt.x, tt.y); !slices.Equal(got, tt.want) {
			t.Errorf("%s: chainAt(%d,%d) = %v, want %v", tt.name, tt.x, tt.y, got, tt.want)
		}
	}
}

func TestHistoryEnforcesByteCapAndEvictsOldestFirst(t *testing.T) {
	h := NewHistory(100, 100)
	const frameBytes = 1 << 20 // 1 MiB per frame
	h.SetByteLimit(4 * frameBytes)

	for i := 0; i < 10; i++ {
		buf := make([]byte, frameBytes)
		buf[0] = byte(i + 1)
		h.PushShot(Rect{Left: 0, Top: 0, Right: 512, Bottom: 512}, buf)
	}

	shots := h.Shots()
	if len(shots) != 4 {
		t.Fatalf("expected byte cap to retain 4 shots, got %d", len(shots))
	}
	if h.ByteSize() != 4*frameBytes {
		t.Fatalf("expected ByteSize %d, got %d", 4*frameBytes, h.ByteSize())
	}
	// Surviving shots must be the 4 most recent (7, 8, 9, 10).
	for idx, wantTag := range []byte{7, 8, 9, 10} {
		if shots[idx].Pixels()[0] != wantTag {
			t.Fatalf("shot[%d] tag = %d, want %d", idx, shots[idx].Pixels()[0], wantTag)
		}
	}

	// Tightening byte cap dynamically immediately evicts oldest remaining entries.
	h.SetByteLimit(2 * frameBytes)
	shots = h.Shots()
	if len(shots) != 2 || shots[0].Pixels()[0] != 9 || shots[1].Pixels()[0] != 10 {
		t.Fatalf("unexpected shots after dynamic SetByteLimit: len=%d", len(shots))
	}
}
