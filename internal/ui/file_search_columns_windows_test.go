//go:build windows

package ui

import (
	"testing"

	"SnipGlyph/internal/config"
)

const fsColFixed = fsColLead + fsColGapNP + 2*fsColGap + fsColTrail

func (cw fsColWidths) sum() float32 { return cw.name + cw.path + cw.size + cw.mtime }

func TestFileSearchColumnsFillTheRow(t *testing.T) {
	for _, tc := range []struct {
		total float32
		c     config.FileSearchColumns
	}{
		{900, config.FileSearchColumns{}},
		{900, config.FileSearchColumns{Name: 420, Size: 90, Mtime: 140}},
		{1600, config.FileSearchColumns{Name: 600}},
		{480, config.FileSearchColumns{Name: 400}},  // too wide a name for the row: it gives way
		{400, config.FileSearchColumns{Mtime: 240}}, // a wide date in a narrow row: size and date give way too
		{360, config.FileSearchColumns{Size: 240, Mtime: 240}},
	} {
		cw := fsColumnWidths(tc.total, tc.c)
		if got := cw.sum() + fsColFixed; got != tc.total {
			t.Errorf("%v at %v: columns %+v span %v", tc.c, tc.total, cw, got)
		}
		if cw.path < fsColMinPt || cw.name < fsColMinNm || cw.size < fsColMinSz || cw.mtime < fsColMinMt {
			t.Errorf("%v at %v: %+v below a minimum", tc.c, tc.total, cw)
		}
	}
}

func TestFileSearchColumnsDefault(t *testing.T) {
	// The old fixed layout at 900 DIPs: 44% of what size and date leave for the name.
	cw := fsColumnWidths(900, config.FileSearchColumns{})
	if cw.size != fsColDefSz || cw.mtime != fsColDefMt || cw.name != 280 {
		t.Fatalf("default layout %+v; want size %d, date %d, name 280", cw, fsColDefSz, fsColDefMt)
	}
	// Resizing size or date leaves a default name where it is.
	if moved := fsColumnWidths(900, config.FileSearchColumns{Size: 120, Mtime: 150}); moved.name != cw.name {
		t.Fatalf("name %v after resizing size and date; want %v", moved.name, cw.name)
	}
}

func TestFileSearchDividerDragMovesOnlyThatDivider(t *testing.T) {
	const total = 900
	from := fsColumnWidths(total, config.FileSearchColumns{})
	edges := func(cw fsColWidths) [3]float32 {
		d1 := fsColLead + cw.name
		d2 := d1 + fsColGapNP + cw.path
		return [3]float32{d1, d2, d2 + fsColGap + cw.size}
	}
	before := edges(from)
	for div := 1; div <= 3; div++ {
		for _, dx := range []float32{-25, 30} {
			after := edges(fsColumnWidths(total, fsDragDivider(from, div, dx, config.FileSearchColumns{})))
			for k := range 3 {
				want := before[k]
				if k == div-1 {
					want += dx
				}
				if after[k] != want {
					t.Errorf("divider %d moved %v: divider %d at %v, want %v", div, dx, k+1, after[k], want)
				}
			}
		}
	}
}

func TestFileSearchDividerDragClamps(t *testing.T) {
	from := fsColumnWidths(900, config.FileSearchColumns{})
	if c := fsDragDivider(from, 1, 5000, config.FileSearchColumns{}); fsColumnWidths(900, c).path != fsColMinPt {
		t.Errorf("name dragged far right: path %v, want its minimum %v", fsColumnWidths(900, c).path, fsColMinPt)
	}
	if c := fsDragDivider(from, 1, -5000, config.FileSearchColumns{}); c.Name != fsColMinNm {
		t.Errorf("name dragged far left: %v, want %v", c.Name, fsColMinNm)
	}
	if c := fsDragDivider(from, 2, 5000, config.FileSearchColumns{}); c.Size != fsColMinSz {
		t.Errorf("path|size dragged far right: size %v, want %v", c.Size, fsColMinSz)
	}
	c := fsDragDivider(from, 3, 5000, config.FileSearchColumns{})
	if c.Mtime != fsColMinMt || c.Size+c.Mtime != from.size+from.mtime {
		t.Errorf("size|date dragged far right: size %v date %v; want date %v and their sum kept", c.Size, c.Mtime, fsColMinMt)
	}
}
