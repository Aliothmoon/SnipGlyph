// Package shotbar describes which buttons the screenshot toolbar shows, in what order, and
// which it keeps in its More menu or hides. It holds no drawing; the capture overlay and the
// settings page's toolbar editor both read it.
package shotbar

import "slices"

// Place is where a button sits.
type Place int

const (
	OnBar  Place = iota // on the toolbar itself
	InMore              // in the toolbar's More menu
	Hidden              // nowhere (its shortcut still works)
)

// Item is one button and its place; a list of them gives the order on the bar and in More.
type Item struct {
	ID    string `json:"id"`
	Place Place  `json:"place"`
}

// The buttons. The drawing tool groups are named after their first tool; each shows the
// group's last-used tool and opens the rest from its chevron.
const (
	Geometry = "geometry" // rectangle / ellipse, spotlight
	Pencil   = "pencil"   // pencil, highlighter
	Arrow    = "arrow"    // arrow, line, magnifier
	Text     = "text"     // text, watermark
	Serial   = "serial"
	Mosaic   = "mosaic" // mosaic, smart redaction
	Eraser   = "eraser"

	Undo = "undo"
	Redo = "redo"

	LongShot  = "longshot"
	Record    = "record"
	OCR       = "ocr"
	Translate = "translate"
	More      = "more" // opens the More menu; always on the bar, shown while More holds anything

	TableOCR    = "table_ocr"
	FormulaOCR  = "formula_ocr"
	DocOCR      = "doc_ocr"
	WindowPin   = "window_pin"
	Stitch      = "stitch"
	Editor      = "editor"
	QuickSave   = "quick_save"
	CloudUpload = "cloud_upload"

	Save = "save"
	Pin  = "pin"
)

// Kind groups buttons; the toolbar puts a divider wherever the kind changes.
type Kind int

const (
	KindTool   Kind = iota // drawing tools
	KindEdit               // undo, redo
	KindAction             // capture, recognition and workbench actions
	KindOutput             // saving and pinning
)

var defaults = []Item{
	{Geometry, OnBar}, {Pencil, OnBar}, {Arrow, OnBar}, {Text, OnBar}, {Serial, OnBar}, {Mosaic, OnBar}, {Eraser, OnBar},
	{Undo, OnBar}, {Redo, OnBar},
	{LongShot, OnBar}, {Record, OnBar}, {OCR, OnBar}, {Translate, OnBar}, {More, OnBar},
	{Save, OnBar}, {Pin, OnBar},
	{TableOCR, InMore}, {FormulaOCR, InMore}, {DocOCR, InMore}, {WindowPin, InMore},
	{Stitch, InMore}, {Editor, InMore}, {QuickSave, InMore}, {CloudUpload, InMore},
}

// Default returns every button in its default order and place.
func Default() []Item { return slices.Clone(defaults) }

// Known reports whether id names a toolbar button.
func Known(id string) bool {
	return slices.ContainsFunc(defaults, func(it Item) bool { return it.ID == id })
}

// KindOf returns the kind of button id.
func KindOf(id string) Kind {
	switch id {
	case Geometry, Pencil, Arrow, Text, Serial, Mosaic, Eraser:
		return KindTool
	case Undo, Redo:
		return KindEdit
	case Save, Pin, WindowPin, QuickSave, CloudUpload:
		return KindOutput
	default:
		return KindAction
	}
}

// CanPlace reports whether button id may go to place p: More stays on the bar.
func CanPlace(id string, p Place) bool { return id != More || p == OnBar }

// Normalize drops unknown and repeated buttons, fixes places that are not allowed, and adds
// buttons the list lacks (ones added in a later version) in their default place at the end.
// An empty list is the default.
func Normalize(in []Item) []Item {
	if len(in) == 0 {
		return Default()
	}
	out := make([]Item, 0, len(defaults))
	seen := make(map[string]bool, len(defaults))
	add := func(it Item) {
		if !Known(it.ID) || seen[it.ID] {
			return
		}
		seen[it.ID] = true
		if it.Place < OnBar || it.Place > Hidden || !CanPlace(it.ID, it.Place) {
			it.Place = OnBar
		}
		out = append(out, it)
	}
	for _, it := range in {
		add(it)
	}
	for _, it := range defaults {
		add(it)
	}
	return out
}

// IDs returns, in order, the buttons of items at place p; nil if there are none.
func IDs(items []Item, p Place) []string {
	n := Count(items, p)
	if n == 0 {
		return nil
	}
	return AppendIDs(make([]string, 0, n), items, p)
}

// AppendIDs appends to dst, in order, the buttons of items at place p, and returns the
// extended slice. A caller with room in dst lists them without allocating.
func AppendIDs(dst []string, items []Item, p Place) []string {
	for _, it := range items {
		if it.Place == p {
			dst = append(dst, it.ID)
		}
	}
	return dst
}

// Count returns how many of items are at place p.
func Count(items []Item, p Place) int {
	n := 0
	for _, it := range items {
		if it.Place == p {
			n++
		}
	}
	return n
}

// Move puts button id at place p, before the button at index before of that place's buttons
// (or at its end when before is out of range), and returns the new list. A move that is not
// allowed returns the list as it was.
func Move(items []Item, id string, p Place, before int) []Item {
	i := slices.IndexFunc(items, func(it Item) bool { return it.ID == id })
	if i < 0 || !CanPlace(id, p) {
		return items
	}
	out := slices.Delete(slices.Clone(items), i, i+1)
	at := len(out) // after everything: the end of place p
	n := 0
	for j, it := range out {
		if it.Place != p {
			continue
		}
		if n == before {
			at = j
			break
		}
		n++
	}
	return slices.Insert(out, at, Item{ID: id, Place: p})
}
