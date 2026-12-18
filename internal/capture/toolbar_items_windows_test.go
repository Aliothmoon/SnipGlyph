//go:build windows

package capture

import (
	"slices"
	"testing"

	"SnipGlyph/internal/annotate"
	"SnipGlyph/internal/capture/shotbar"
)

// The default buttons lay the toolbar out as it always was: 7 tool groups | undo redo |
// long shot, record, OCR, translate, More | save, pin, cancel, copy.
func TestToolbarCellsKeepTheDefaultLayout(t *testing.T) {
	for _, sc := range []float32{1, 1.5} {
		cells, w, h := toolbarCells(shotbar.IDs(shotbar.Default(), shotbar.OnBar), true, sc)
		btnSz, chevW, divW, gripW, padX, gap := int(30*sc), int(12*sc), int(11*sc), int(16*sc), int(6*sc), int(2*sc)
		want := padX*2 + gripW + divW
		for _, g := range toolbarSlotGroups {
			want += btnSz + gap
			if len(g) > 1 {
				want += chevW
			}
		}
		want += divW + 2*(btnSz+gap) + divW + 5*(btnSz+gap) + divW + 4*(btnSz+gap) - gap
		if w != want || h != int(38*sc) {
			t.Errorf("scale %v: bar %dx%d, want %dx%d", sc, w, h, want, int(38*sc))
		}
		var dividers int
		for _, c := range cells {
			if c.kind == cellDivider {
				dividers++
			}
		}
		if dividers != 4 {
			t.Errorf("scale %v: %d dividers, want 4", sc, dividers)
		}
	}
}

// Buttons moved into More leave the bar and come back as its rows (a tool group as a row per
// tool); with More empty, the bar drops the More button.
func TestToolbarCellsFollowTheButtonsPlaces(t *testing.T) {
	items := shotbar.Move(shotbar.Default(), shotbar.OCR, shotbar.InMore, 0)
	items = shotbar.Move(items, shotbar.Arrow, shotbar.InMore, 0)
	cells, _, _ := toolbarCells(shotbar.IDs(items, shotbar.OnBar), true, 1)
	for _, c := range cells {
		if c.item == shotbar.OCR || c.item == shotbar.Arrow {
			t.Errorf("%s is still on the bar", c.item)
		}
	}
	rows := moreMenuRows(shotbar.IDs(items, shotbar.InMore), 0)
	var got []string
	for _, r := range rows {
		got = append(got, r.item)
	}
	if got[0] != shotbar.Arrow || got[len(toolbarSlotGroups[2])] != shotbar.OCR {
		t.Errorf("More rows %v, want the arrow group's %d tools, then OCR", got, len(toolbarSlotGroups[2]))
	}

	var none []shotbar.Item
	for _, it := range shotbar.Default() {
		if it.Place == shotbar.InMore {
			it.Place = shotbar.Hidden
		}
		none = append(none, it)
	}
	cells, _, _ = toolbarCells(shotbar.IDs(none, shotbar.OnBar), len(shotbar.IDs(none, shotbar.InMore)) > 0, 1)
	if slices.ContainsFunc(cells, func(c tbCell) bool { return c.item == shotbar.More }) {
		t.Error("the bar shows More with nothing in it")
	}
}

// Undo and redo moved into the More menu still undo and redo, and close the menu.
func TestMoreMenuUndoRedo(t *testing.T) {
	s := &interactiveSession{doc: annotate.NewDocument(), openSlotMenu: -1}
	s.doc.Add(&annotate.Item{})
	if !s.doc.CanUndo() {
		t.Fatal("adding an item left nothing to undo")
	}

	s.moreMenuOpen = true
	s.onButtonClick(hitButton{id: toolbarButton(shotbar.Undo).menuID()})
	if s.doc.CanUndo() || !s.doc.CanRedo() {
		t.Fatalf("the More menu's undo row did not undo: canUndo=%v canRedo=%v", s.doc.CanUndo(), s.doc.CanRedo())
	}
	if s.moreMenuOpen {
		t.Fatal("the More menu stayed open after undo")
	}

	s.moreMenuOpen = true
	s.onButtonClick(hitButton{id: toolbarButton(shotbar.Redo).menuID()})
	if !s.doc.CanUndo() || s.doc.CanRedo() {
		t.Fatalf("the More menu's redo row did not redo: canUndo=%v canRedo=%v", s.doc.CanUndo(), s.doc.CanRedo())
	}
	if s.moreMenuOpen {
		t.Fatal("the More menu stayed open after redo")
	}
}
