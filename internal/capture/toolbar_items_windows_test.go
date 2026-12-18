//go:build windows

package capture

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"SnipGlyph/internal/annotate"
	"SnipGlyph/internal/capture/shotbar"
)

// customToolbar is a toolbar set up away from the default: tool groups and undo in More, an
// action first on the bar, a button hidden.
func customToolbar() []shotbar.Item {
	items := shotbar.Move(shotbar.Default(), shotbar.Arrow, shotbar.InMore, 0)
	items = shotbar.Move(items, shotbar.Text, shotbar.InMore, 99)
	items = shotbar.Move(items, shotbar.Undo, shotbar.InMore, 1)
	items = shotbar.Move(items, shotbar.TableOCR, shotbar.OnBar, 0)
	return shotbar.Move(items, shotbar.Pin, shotbar.Hidden, 0)
}

// toolbarDump lists, a line each, the toolbar's cells for items at scale sc, its size, its
// More menu's rows and the preview's sizes.
func toolbarDump(items []shotbar.Item, sc float32) string {
	var b strings.Builder
	cells, w, h := toolbarCells(shotbar.IDs(items, shotbar.OnBar), len(shotbar.IDs(items, shotbar.InMore)) > 0, sc)
	for _, c := range cells {
		fmt.Fprintf(&b, "cell %d %s %d %v\n", c.kind, c.item, c.slot, c.r)
	}
	fmt.Fprintf(&b, "bar %dx%d\n", w, h)
	for _, r := range moreMenuRows(shotbar.IDs(items, shotbar.InMore), annotate.ShapeEllipse) {
		fmt.Fprintf(&b, "row %s %s %d %q %q %d %d\n", r.item, r.id, r.icon, r.label, r.hk, r.tool, r.action)
	}
	bw, bh, mw, mh := ToolbarPreviewSize(items, sc)
	fmt.Fprintf(&b, "preview %v %v %v %v\n", bw, bh, mw, mh)
	return b.String()
}

// The toolbar lays out, and lists its More menu, exactly as it did before its layout stopped
// allocating: the default buttons at a fractional scale, and a customized toolbar.
func TestToolbarLayoutUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name  string
		items []shotbar.Item
		sc    float32
		want  string
	}{
		{"default", shotbar.Default(), 1.5, goldenDefaultToolbar},
		{"custom", customToolbar(), 1.25, goldenCustomToolbar},
	} {
		if got := toolbarDump(tc.items, tc.sc); got != tc.want {
			t.Errorf("%s toolbar changed; got:\n%s", tc.name, got)
		}
	}
}

// A frame lays the toolbar and its More menu out on its stack, as toolbarCells and
// moreMenuRows do, without allocating.
func TestToolbarScratchMatchesAndDoesNotAllocate(t *testing.T) {
	none := shotbar.Default()
	for i := range none {
		if none[i].Place == shotbar.InMore {
			none[i].Place = shotbar.Hidden
		}
	}
	for _, items := range [][]shotbar.Item{shotbar.Default(), customToolbar(), none} {
		showMore := shotbar.Count(items, shotbar.InMore) > 0
		var tb tbScratch
		cells, w, h := tb.barCells(items, showMore, 1.25)
		wantCells, wantW, wantH := toolbarCells(shotbar.IDs(items, shotbar.OnBar), showMore, 1.25)
		if !slices.Equal(cells, wantCells) || w != wantW || h != wantH {
			t.Errorf("barCells = %v %dx%d, want %v %dx%d", cells, w, h, wantCells, wantW, wantH)
		}
		if rows, want := tb.moreRows(items, annotate.ShapeEllipse), moreMenuRows(shotbar.IDs(items, shotbar.InMore), annotate.ShapeEllipse); !slices.Equal(rows, want) {
			t.Errorf("moreRows = %v, want %v", rows, want)
		}
		if n := testing.AllocsPerRun(10, func() {
			var tb tbScratch
			tb.barCells(items, showMore, 1.25)
			tb.moreRows(items, annotate.ShapeRect)
		}); n != 0 {
			t.Errorf("laying out a frame's toolbar allocated %v times", n)
		}
	}
}

// The hit ids built once are the ones the toolbar always built as it drew.
func TestToolbarHitIDs(t *testing.T) {
	for i, g := range toolbarSlotGroups {
		if want := fmt.Sprintf("slot:%d", i); slotIDs[i] != want {
			t.Errorf("slotIDs[%d] = %q, want %q", i, slotIDs[i], want)
		}
		if want := fmt.Sprintf("chev:%d", i); chevIDs[i] != want {
			t.Errorf("chevIDs[%d] = %q, want %q", i, chevIDs[i], want)
		}
		for _, tool := range g {
			if want := fmt.Sprintf("subtool:%d", int(tool)); subtoolID(tool) != want {
				t.Errorf("subtoolID(%d) = %q, want %q", tool, subtoolID(tool), want)
			}
		}
	}
	for _, id := range []string{
		shotbar.Undo, shotbar.Redo, shotbar.LongShot, shotbar.Record, shotbar.OCR, shotbar.Translate, shotbar.More,
		shotbar.TableOCR, shotbar.FormulaOCR, shotbar.DocOCR, shotbar.WindowPin, shotbar.Stitch, shotbar.Editor,
		shotbar.QuickSave, shotbar.CloudUpload, shotbar.Save, shotbar.Pin, tailCancel, tailCopy,
	} {
		b := toolbarButton(id)
		if b.hitID == "" || b.menuID() != "m:"+b.hitID {
			t.Errorf("%s: hit id %q, menu id %q", id, b.hitID, b.menuID())
		}
	}
}

const goldenDefaultToolbar = `cell 0  0 {9 6 33 51}
cell 1  0 {33 0 49 57}
cell 2 geometry 0 {49 6 94 51}
cell 3 geometry 0 {94 6 112 51}
cell 2 pencil 1 {115 6 160 51}
cell 3 pencil 1 {160 6 178 51}
cell 2 arrow 2 {181 6 226 51}
cell 3 arrow 2 {226 6 244 51}
cell 2 text 3 {247 6 292 51}
cell 3 text 3 {292 6 310 51}
cell 2 serial 4 {313 6 358 51}
cell 2 mosaic 5 {361 6 406 51}
cell 3 mosaic 5 {406 6 424 51}
cell 2 eraser 6 {427 6 472 51}
cell 1  0 {475 0 491 57}
cell 4 undo 0 {491 6 536 51}
cell 4 redo 0 {539 6 584 51}
cell 1  0 {587 0 603 57}
cell 4 longshot 0 {603 6 648 51}
cell 4 record 0 {651 6 696 51}
cell 4 ocr 0 {699 6 744 51}
cell 4 translate 0 {747 6 792 51}
cell 4 more 0 {795 6 840 51}
cell 1  0 {843 0 859 57}
cell 4 save 0 {859 6 904 51}
cell 4 pin 0 {907 6 952 51}
cell 4 cancel 0 {955 6 1000 51}
cell 4 copy 0 {1003 6 1048 51}
bar 1057x57
row table_ocr m:a:tbl 59 "表格识别" "Shift+Q" 0 9
row formula_ocr m:a:fml 60 "公式识别" "Shift+F" 0 10
row doc_ocr m:a:doc 61 "文档识别" "Shift+E" 0 8
row window_pin m:a:win 66 "实时窗口贴图" "Alt+W" 0 13
row stitch m:a:sti 67 "拼图工作台" "Alt+D" 0 14
row editor m:a:edt 68 "独立标注编辑器" "E" 0 19
row quick_save m:a:qsv 70 "快速保存图像" "Ctrl+Shift+S" 0 4
row cloud_upload m:a:cld 29 "上传云图床并复制链接" "" 0 20
preview 1057 57 402 398
`

const goldenCustomToolbar = `cell 0  0 {7 5 27 42}
cell 1  0 {27 0 40 47}
cell 4 table_ocr 0 {40 5 77 42}
cell 1  0 {79 0 92 47}
cell 2 geometry 0 {92 5 129 42}
cell 3 geometry 0 {129 5 144 42}
cell 2 pencil 1 {146 5 183 42}
cell 3 pencil 1 {183 5 198 42}
cell 2 serial 4 {200 5 237 42}
cell 2 mosaic 5 {239 5 276 42}
cell 3 mosaic 5 {276 5 291 42}
cell 2 eraser 6 {293 5 330 42}
cell 1  0 {332 0 345 47}
cell 4 redo 0 {345 5 382 42}
cell 1  0 {384 0 397 47}
cell 4 longshot 0 {397 5 434 42}
cell 4 record 0 {436 5 473 42}
cell 4 ocr 0 {475 5 512 42}
cell 4 translate 0 {514 5 551 42}
cell 4 more 0 {553 5 590 42}
cell 1  0 {592 0 605 47}
cell 4 save 0 {605 5 642 42}
cell 4 cancel 0 {644 5 681 42}
cell 4 copy 0 {683 5 720 42}
bar 727x47
row arrow subtool:3 43 "箭头标注" "Shift+3" 3 0
row arrow subtool:4 41 "直线 / 折线" "Shift+2" 4 0
row arrow subtool:5 53 "局部放大镜" "Shift+=" 5 0
row undo m:op:undo 55 "撤销" "Ctrl+Z" 0 0
row formula_ocr m:a:fml 60 "公式识别" "Shift+F" 0 10
row doc_ocr m:a:doc 61 "文档识别" "Shift+E" 0 8
row window_pin m:a:win 66 "实时窗口贴图" "Alt+W" 0 13
row stitch m:a:sti 67 "拼图工作台" "Alt+D" 0 14
row editor m:a:edt 68 "独立标注编辑器" "E" 0 19
row quick_save m:a:qsv 70 "快速保存图像" "Ctrl+Shift+S" 0 4
row cloud_upload m:a:cld 29 "上传云图床并复制链接" "" 0 20
row text subtool:11 22 "文字标注" "Shift+8" 11 0
row text subtool:12 54 "水印图章" "Shift+-" 12 0
preview 727 47 335 532
`

var benchToolbars = []struct {
	name  string
	items []shotbar.Item
}{{"default", shotbar.Default()}, {"custom", customToolbar()}}

// BenchmarkToolbarCells lays the toolbar out from its buttons' places: "frame" as a frame
// does, on its stack; "lists" through the id list and cells each call returns.
func BenchmarkToolbarCells(b *testing.B) {
	for _, bc := range benchToolbars {
		b.Run(bc.name+"/frame", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var tb tbScratch
				tb.barCells(bc.items, true, 1.5)
			}
		})
		b.Run(bc.name+"/lists", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				toolbarCells(shotbar.IDs(bc.items, shotbar.OnBar), true, 1.5)
			}
		})
	}
}

// BenchmarkMoreMenuRows lists the More menu's rows from the buttons' places: "frame" as a
// frame does, on its stack; "lists" through the id list and rows each call returns.
func BenchmarkMoreMenuRows(b *testing.B) {
	for _, bc := range benchToolbars {
		b.Run(bc.name+"/frame", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var tb tbScratch
				tb.moreRows(bc.items, annotate.ShapeRect)
			}
		})
		b.Run(bc.name+"/lists", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				moreMenuRows(shotbar.IDs(bc.items, shotbar.InMore), annotate.ShapeRect)
			}
		})
	}
}

// BenchmarkToolbarPreviewSize sizes the settings page's toolbar preview, as each frame does.
func BenchmarkToolbarPreviewSize(b *testing.B) {
	items := customToolbar()
	b.ReportAllocs()
	for b.Loop() {
		ToolbarPreviewSize(items, 1.5)
	}
}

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
