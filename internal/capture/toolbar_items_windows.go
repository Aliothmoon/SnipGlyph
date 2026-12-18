//go:build windows

package capture

import (
	"fmt"
	"slices"

	"SnipGlyph/internal/annotate"
	"SnipGlyph/internal/capture/shotbar"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/i18n"
)

// slotItems names the drawing tool groups of toolbarSlotGroups, in the same order.
var slotItems = [len(toolbarSlotGroups)]string{
	shotbar.Geometry, shotbar.Pencil, shotbar.Arrow, shotbar.Text, shotbar.Serial, shotbar.Mosaic, shotbar.Eraser,
}

// slotIndex returns the index in toolbarSlotGroups of drawing tool group id, or -1.
func slotIndex(id string) int {
	for i, s := range slotItems {
		if s == id {
			return i
		}
	}
	return -1
}

// The two buttons that always end the toolbar.
const (
	tailCancel = "cancel"
	tailCopy   = "copy"
)

// tbButton is how the toolbar shows a button that is not a drawing tool group.
type tbButton struct {
	hitID  string // the id of its hit button on the bar
	icon   icons.ID
	label  string
	hk     string
	action PostAction
}

// menuPrefix starts the id of a More menu row that stands for a button: the row does what the
// button does.
const menuPrefix = "m:"

// The hit ids of the toolbar's cells and menu rows, built once so a frame builds no strings.
var (
	slotIDs, chevIDs [len(toolbarSlotGroups)]string   // a tool group's button "slot:N" and chevron "chev:N"
	subtoolIDs       = map[annotate.ToolKind]string{} // a drawing tool's menu row: "subtool:N", N the tool
	menuIDs          = map[string]string{}            // a button's More menu row, by its hit id: menuPrefix and the hit id
)

func init() {
	for i, g := range toolbarSlotGroups {
		slotIDs[i] = fmt.Sprintf("slot:%d", i)
		chevIDs[i] = fmt.Sprintf("chev:%d", i)
		for _, t := range g {
			subtoolIDs[t] = fmt.Sprintf("subtool:%d", int(t))
		}
	}
	for _, it := range append(shotbar.Default(), shotbar.Item{ID: tailCancel}, shotbar.Item{ID: tailCopy}) {
		if h := toolbarButton(it.ID).hitID; h != "" {
			menuIDs[h] = menuPrefix + h
		}
	}
}

// menuID is the id of its row in the More menu.
func (b tbButton) menuID() string {
	if id, ok := menuIDs[b.hitID]; ok {
		return id
	}
	return menuPrefix + b.hitID
}

// subtoolID is the id of drawing tool t's row in a menu.
func subtoolID(t annotate.ToolKind) string {
	if id, ok := subtoolIDs[t]; ok {
		return id
	}
	return fmt.Sprintf("subtool:%d", int(t))
}

func toolbarButton(id string) tbButton {
	switch id {
	case shotbar.Undo:
		return tbButton{"op:undo", icons.Undo, i18n.Tr("撤销"), "Ctrl+Z", ActionNone}
	case shotbar.Redo:
		return tbButton{"op:redo", icons.Redo, i18n.Tr("重做"), "Ctrl+Y", ActionNone}
	case shotbar.LongShot:
		return tbButton{"a:long", icons.LongShot, i18n.Tr("滚动长截图"), "L", ActionLongShot}
	case shotbar.Record:
		return tbButton{"a:rec", icons.RecordVideo, i18n.Tr("录屏 / GIF"), "G", ActionRecord}
	case shotbar.OCR:
		return tbButton{"a:ocr", icons.OCR, i18n.Tr("识别文字"), "Shift+C", ActionOCR}
	case shotbar.Translate:
		return tbButton{"a:tr", icons.Translate, i18n.Tr("截图翻译"), "Ctrl+Q", ActionTranslate}
	case shotbar.More:
		return tbButton{"tb:more", icons.More, i18n.Tr("更多识别与工具"), "", ActionNone}
	case shotbar.TableOCR:
		return tbButton{"a:tbl", icons.Table, i18n.Tr("表格识别"), "Shift+Q", ActionTableOCR}
	case shotbar.FormulaOCR:
		return tbButton{"a:fml", icons.Formula, i18n.Tr("公式识别"), "Shift+F", ActionFormulaOCR}
	case shotbar.DocOCR:
		return tbButton{"a:doc", icons.Document, i18n.Tr("文档识别"), "Shift+E", ActionDocOCR}
	case shotbar.WindowPin:
		return tbButton{"a:win", icons.WindowPin, i18n.Tr("实时窗口贴图"), "Alt+W", ActionWindowPin}
	case shotbar.Stitch:
		return tbButton{"a:sti", icons.Stitch, i18n.Tr("拼图工作台"), "Alt+D", ActionStitch}
	case shotbar.Editor:
		return tbButton{"a:edt", icons.ImageEditor, i18n.Tr("独立标注编辑器"), "E", ActionEdit}
	case shotbar.QuickSave:
		return tbButton{"a:qsv", icons.QuickSave, i18n.Tr("快速保存图像"), "Ctrl+Shift+S", ActionQuickSave}
	case shotbar.CloudUpload:
		return tbButton{"a:cld", icons.Globe, i18n.Tr("上传云图床并复制链接"), "", ActionCloudUpload}
	case shotbar.Save:
		return tbButton{"a:save", icons.Save, i18n.Tr("保存图像"), "Ctrl+S", ActionSave}
	case shotbar.Pin:
		return tbButton{"a:pin", icons.Pin, i18n.Tr("贴到屏幕"), "F3", ActionPin}
	case tailCancel:
		return tbButton{"op:cancel", icons.Close, i18n.Tr("取消截图"), "Esc", ActionNone}
	case tailCopy:
		return tbButton{"a:copy", icons.Check, i18n.Tr("复制并完成"), "Enter", ActionCopy}
	}
	return tbButton{}
}

// ToolbarItemLook returns the icon and name of toolbar button id, as the toolbar shows it
// before any tool of a drawing group has been picked.
func ToolbarItemLook(id string) (icons.ID, string) {
	if i := slotIndex(id); i >= 0 {
		ic, lbl, _ := toolMeta(toolbarSlotGroups[i][0], annotate.ShapeRect)
		return ic, lbl
	}
	b := toolbarButton(id)
	return b.icon, b.label
}

type tbCellKind int

const (
	cellGrip tbCellKind = iota
	cellDivider
	cellSlot    // a drawing tool group's button
	cellChevron // its sub-tool menu
	cellButton
)

// tbCell is one cell of the toolbar, placed relative to the bar's top-left corner.
type tbCell struct {
	kind tbCellKind
	item string // the button: a shotbar id, or tailCancel / tailCopy
	slot int    // cellSlot, cellChevron: index in toolbarSlotGroups
	r    Rect
}

// toolbarCells lays the toolbar out at scale sc for the buttons on it, in order: the grip,
// the buttons with a divider wherever their kind changes, then cancel and copy. More shows
// only when showMore. It returns the cells and the bar's size.
func toolbarCells(bar []string, showMore bool, sc float32) (cells []tbCell, w, h int) {
	return appendToolbarCells(nil, bar, showMore, sc)
}

// appendToolbarCells is toolbarCells appending the cells to dst.
func appendToolbarCells(cells []tbCell, bar []string, showMore bool, sc float32) (_ []tbCell, w, h int) {
	barH := int(38 * sc)
	btnSz := int(30 * sc)
	chevW := int(12 * sc)
	divW := int(11 * sc)
	gripW := int(16 * sc)
	padX := int(6 * sc)
	itemGap := int(2 * sc)
	cy := (barH - btnSz) / 2

	x := padX
	cells = append(cells, tbCell{kind: cellGrip, r: Rect{x, cy, x + gripW, cy + btnSz}})
	x += gripW
	divider := func() {
		cells = append(cells, tbCell{kind: cellDivider, r: Rect{x, 0, x + divW, barH}})
		x += divW
	}
	divider()
	prev := shotbar.Kind(-1)
	put := func(id string, k shotbar.Kind) {
		if prev >= 0 && k != prev {
			divider()
		}
		prev = k
		if i := slotIndex(id); i >= 0 {
			cells = append(cells, tbCell{kind: cellSlot, item: id, slot: i, r: Rect{x, cy, x + btnSz, cy + btnSz}})
			x += btnSz
			if len(toolbarSlotGroups[i]) > 1 {
				cells = append(cells, tbCell{kind: cellChevron, item: id, slot: i, r: Rect{x, cy, x + chevW, cy + btnSz}})
				x += chevW
			}
			x += itemGap
			return
		}
		cells = append(cells, tbCell{kind: cellButton, item: id, r: Rect{x, cy, x + btnSz, cy + btnSz}})
		x += btnSz + itemGap
	}
	for _, id := range bar {
		if id == shotbar.More && !showMore {
			continue
		}
		put(id, shotbar.KindOf(id))
	}
	put(tailCancel, shotbar.KindOutput)
	put(tailCopy, shotbar.KindOutput)
	return cells, x - itemGap + padX, barH
}

// tbMenuRow is one row of the More menu.
type tbMenuRow struct {
	item   string // the shotbar id it comes from
	id     string // its hit id
	icon   icons.ID
	label  string
	hk     string
	tool   annotate.ToolKind // a drawing tool row picks this tool
	action PostAction
}

// moreMenuRows lists the More menu's rows for the buttons in it: a drawing tool group gives
// a row for each of its tools.
func moreMenuRows(more []string, geo annotate.GeometryShape) []tbMenuRow {
	return appendMoreMenuRows(nil, more, geo)
}

// appendMoreMenuRows is moreMenuRows appending the rows to dst.
func appendMoreMenuRows(rows []tbMenuRow, more []string, geo annotate.GeometryShape) []tbMenuRow {
	for _, id := range more {
		if i := slotIndex(id); i >= 0 {
			for _, t := range toolbarSlotGroups[i] {
				ic, lbl, hk := toolMeta(t, geo)
				rows = append(rows, tbMenuRow{item: id, id: subtoolID(t), icon: ic, label: lbl, hk: hk, tool: t})
			}
			continue
		}
		b := toolbarButton(id)
		rows = append(rows, tbMenuRow{item: id, id: b.menuID(), icon: b.icon, label: b.label, hk: b.hk, action: b.action})
	}
	return rows
}

// tbScratch is room for laying a whole toolbar and its More menu out: one declared in the
// function drawing a frame stays on its stack, so the frame's layout allocates nothing. A
// list that outgrows its room spills to the heap.
type tbScratch struct {
	bar, more [32]string    // every button fits
	cells     [64]tbCell    // every layout fits, even one with a divider between each button
	rows      [32]tbMenuRow // every tool and button fits
}

// barCells lays out the toolbar for the buttons of items on it, as toolbarCells does.
func (tb *tbScratch) barCells(items []shotbar.Item, showMore bool, sc float32) (cells []tbCell, w, h int) {
	return appendToolbarCells(tb.cells[:0], shotbar.AppendIDs(tb.bar[:0], items, shotbar.OnBar), showMore, sc)
}

// moreRows lists the More menu's rows for the buttons of items in it, as moreMenuRows does.
func (tb *tbScratch) moreRows(items []shotbar.Item, geo annotate.GeometryShape) []tbMenuRow {
	return appendMoreMenuRows(tb.rows[:0], shotbar.AppendIDs(tb.more[:0], items, shotbar.InMore), geo)
}

// moreMenuSize returns the More menu's width, row height and padding at scale sc.
func moreMenuSize(sc float32) (w, rowH, pad int) { return int(268 * sc), int(32 * sc), int(5 * sc) }

// toolbarThemeFor is the toolbar's palette in theme th (nil: dark, the default accent),
// faded to alpha.
func toolbarThemeFor(th *theme.Theme, alpha float32) tbSurfaceTheme {
	m := func(c gfx.Color) gfx.Color { return c.MulAlpha(alpha) }
	acc := gfx.Hex(0x0485F7, 1)
	if th != nil {
		acc = th.Palette.Accent
	}
	if th != nil && !th.Dark {
		return tbSurfaceTheme{
			cardBg:     m(gfx.RGBA(255, 255, 255, 0.97)),
			cardBorder: m(gfx.RGBA(0, 0, 0, 0.12)),
			divider:    m(gfx.RGBA(0, 0, 0, 0.10)),
			fg:         m(gfx.Hex(0x18181B, 1)),
			fgMuted:    m(gfx.Hex(0x71717A, 1)),
			fgDisabled: m(gfx.Hex(0xC4C4CC, 1)),
			hoverBg:    m(gfx.RGBA(0, 0, 0, 0.065)),
			activeBg:   m(acc.WithAlpha(0.14)),
			accent:     m(acc),
			danger:     m(gfx.Hex(0xE53935, 1)),
			success:    m(gfx.Hex(0x12A150, 1)),
		}
	}
	return tbSurfaceTheme{
		cardBg:     m(gfx.RGBA(33, 35, 40, 0.96)),
		cardBorder: m(gfx.RGBA(255, 255, 255, 0.14)),
		divider:    m(gfx.RGBA(255, 255, 255, 0.12)),
		fg:         m(gfx.Hex(0xF8FAFC, 1)),
		fgMuted:    m(gfx.Hex(0xA1A1AA, 1)),
		fgDisabled: m(gfx.Hex(0x52525B, 1)),
		hoverBg:    m(gfx.RGBA(255, 255, 255, 0.10)),
		activeBg:   m(acc.WithAlpha(0.22)),
		accent:     m(acc),
		danger:     m(gfx.Hex(0xFF5252, 1)),
		success:    m(gfx.Hex(0x22C55E, 1)),
	}
}

func paintCard(cv *gfx.Canvas, fr gfx.Rect, rad float32, tt tbSurfaceTheme, shadowAlpha float32) {
	cv.DrawShadow(fr, rad, shadowAlpha)
	cv.FillRoundedRect(fr, rad, tt.cardBg)
	cv.StrokeRoundedRect(fr, rad, tt.cardBorder, 1)
}

func paintIconCell(cv *gfx.Canvas, fr gfx.Rect, sc float32, ic icons.ID, active, hovered, disabled, danger bool, fgOverride gfx.Color, tt tbSurfaceTheme) {
	rad := 5 * sc
	switch {
	case disabled:
		// no background
	case danger && hovered:
		cv.FillRoundedRect(fr, rad, tt.danger.MulAlpha(0.16))
	case active && hovered:
		cv.FillRoundedRect(fr, rad, tt.accent.MulAlpha(0.26))
	case active:
		cv.FillRoundedRect(fr, rad, tt.activeBg)
	case hovered:
		cv.FillRoundedRect(fr, rad, tt.hoverBg)
	}
	col := tt.fg
	switch {
	case disabled:
		col = tt.fgDisabled
	case danger && hovered:
		col = tt.danger
	case active:
		col = tt.accent
	case fgOverride.A > 0:
		col = fgOverride
	}
	iconSide := min(17.5*sc, min(fr.W, fr.H)-8*sc)
	icons.Draw(cv, ic, gfx.Rect{X: fr.X + (fr.W-iconSide)*0.5, Y: fr.Y + (fr.H-iconSide)*0.5, W: iconSide, H: iconSide}, col)
	if active && !disabled {
		indW := min(12*sc, fr.W*0.45)
		indH := max(2, 2.2*sc)
		cv.FillRoundedRect(gfx.Rect{X: fr.X + (fr.W-indW)*0.5, Y: fr.Bottom() - indH - 1*sc, W: indW, H: indH}, indH*0.5, tt.accent)
	}
}

func paintChevron(cv *gfx.Canvas, fr gfx.Rect, sc float32, lit bool, tt tbSurfaceTheme) {
	if lit {
		cv.FillRoundedRect(fr, 4*sc, tt.hoverBg)
	}
	chevSz := 8.5 * sc
	icons.Draw(cv, icons.ChevronDown, gfx.Rect{X: fr.X + (fr.W-chevSz)*0.5, Y: fr.Y + (fr.H-chevSz)*0.5, W: chevSz, H: chevSz}, tt.fgMuted)
}

func paintDivider(cv *gfx.Canvas, x, top, h, sc float32, col gfx.Color) {
	pad := 10 * sc
	cv.Line(x+0.5, top+pad, x+0.5, top+h-pad, col, 1, false)
}

// menuText draws a menu row's label (mono false) or shortcut (mono true) in r.
type menuText func(txt string, mono bool, r gfx.Rect, col gfx.Color)

// paintMenuRow draws a row of a toolbar menu in fr; a disabled one greyed, without hover.
func paintMenuRow(cv *gfx.Canvas, fr gfx.Rect, sc float32, ic icons.ID, label, hk string, active, hovered, disabled bool, tt tbSurfaceTheme, text menuText) {
	switch {
	case disabled:
	case active:
		cv.FillRoundedRect(fr, 5*sc, tt.activeBg)
	case hovered:
		cv.FillRoundedRect(fr, 5*sc, tt.hoverBg)
	}
	fg := tt.fg
	switch {
	case disabled:
		fg = tt.fgDisabled
	case active:
		fg = tt.accent
	}
	icons.Draw(cv, ic, gfx.Rect{X: fr.X + 8*sc, Y: fr.Y + (fr.H-16*sc)*0.5, W: 16 * sc, H: 16 * sc}, fg)
	text(label, false, gfx.Rect{X: fr.X + 32*sc, Y: fr.Y, W: fr.W - 132*sc, H: fr.H}, fg)
	if hk != "" {
		text(hk, true, gfx.Rect{X: fr.Right() - 98*sc, Y: fr.Y, W: 92 * sc, H: fr.H}, tt.fgMuted)
	}
}

// PreviewButton is where a toolbar preview put button ID.
type PreviewButton struct {
	ID   string
	Rect gfx.Rect
}

// ToolbarPreview is where DrawToolbarPreview put things.
type ToolbarPreview struct {
	Bar      gfx.Rect
	Buttons  []PreviewButton // the bar's movable buttons, in order (More included)
	Fixed    []gfx.Rect      // its grip, cancel and copy, which stay put
	Menu     gfx.Rect        // the More menu, open under More
	MenuRows []PreviewButton // a button's rows: a drawing tool group has one per tool
}

// PreviewStyle tunes a toolbar preview for an editor.
type PreviewStyle struct {
	Hot    string                // the button under the pointer
	Ghost  string                // the button being dragged: drawn faint where it was
	MenuAt func() (x, y float32) // where to open the More menu; nil: under More, right-aligned to it
}

// ToolbarPreviewSize returns the size DrawToolbarPreview gives the toolbar for items at scale
// sc, and that of its More menu.
func ToolbarPreviewSize(items []shotbar.Item, sc float32) (barW, barH, menuW, menuH float32) {
	var tb tbScratch
	_, w, h := tb.barCells(items, true, sc)
	mw, rowH, pad := moreMenuSize(sc)
	n := max(1, len(tb.moreRows(items, annotate.ShapeRect)))
	return float32(w), float32(h), float32(mw), float32(pad*2 + n*rowH)
}

// DrawToolbarButton draws button id in r as the toolbar shows it, on a toolbar-coloured
// card of its own when card; faint when faded.
func DrawToolbarButton(cv *gfx.Canvas, th *theme.Theme, r gfx.Rect, id string, sc float32, hot, card, faded bool) {
	tt := toolbarThemeFor(th, 1)
	if faded {
		tt = toolbarThemeFor(th, 0.3)
	}
	if card {
		paintCard(cv, r, 6*sc, tt, 0.3)
	}
	ic, _ := ToolbarItemLook(id)
	paintIconCell(cv, r, sc, ic, false, hot, false, false, gfx.Color{}, tt)
}

// DrawToolbarPreview draws the screenshot toolbar for items in theme th, as the capture
// overlay does, with its More menu open beneath More (always shown here, as a place to drop
// buttons), its top-left corner at (x, y) at scale sc.
func DrawToolbarPreview(cv *gfx.Canvas, th *theme.Theme, items []shotbar.Item, x, y, sc float32, st PreviewStyle) ToolbarPreview {
	tt := toolbarThemeFor(th, 1)
	var tb tbScratch
	cells, w, h := tb.barCells(items, true, sc)
	rows := tb.moreRows(items, annotate.ShapeRect)
	pv := ToolbarPreview{
		Buttons:  slices.Grow([]PreviewButton(nil), shotbar.Count(items, shotbar.OnBar)),
		Fixed:    make([]gfx.Rect, 0, 3),
		MenuRows: slices.Grow([]PreviewButton(nil), len(rows)),
	}
	pv.Bar = gfx.Rect{X: x, Y: y, W: float32(w), H: float32(h)}
	paintCard(cv, pv.Bar, 8*sc, tt, 0.42)
	at := func(r Rect) gfx.Rect {
		return gfx.Rect{X: x + float32(r.Left), Y: y + float32(r.Top), W: float32(r.Dx()), H: float32(r.Dy())}
	}
	ghost := func(id string) tbSurfaceTheme {
		if id != "" && id == st.Ghost {
			return toolbarThemeFor(th, 0.3)
		}
		return tt
	}
	var more gfx.Rect
	for _, c := range cells {
		fr := at(c.r)
		switch c.kind {
		case cellGrip:
			pv.Fixed = append(pv.Fixed, fr)
			icons.Draw(cv, icons.GripDots, gfx.Rect{X: fr.X, Y: fr.Y + 6*sc, W: fr.W, H: fr.H - 12*sc}, tt.fgMuted)
		case cellDivider:
			paintDivider(cv, fr.X+fr.W/2, y, float32(h), sc, tt.divider)
		case cellSlot:
			ic, _ := ToolbarItemLook(c.item)
			paintIconCell(cv, fr, sc, ic, false, st.Hot == c.item, false, false, gfx.Color{}, ghost(c.item))
			pv.Buttons = append(pv.Buttons, PreviewButton{c.item, fr})
		case cellChevron:
			paintChevron(cv, fr, sc, false, ghost(c.item))
			// The chevron belongs to its group's button.
			last := &pv.Buttons[len(pv.Buttons)-1]
			last.Rect.W = fr.Right() - last.Rect.X
		case cellButton:
			b := toolbarButton(c.item)
			switch c.item {
			case tailCancel:
				paintIconCell(cv, fr, sc, b.icon, false, false, false, true, gfx.Color{}, tt)
				pv.Fixed = append(pv.Fixed, fr)
			case tailCopy:
				paintIconCell(cv, fr, sc, b.icon, false, false, false, false, tt.success, tt)
				pv.Fixed = append(pv.Fixed, fr)
			default:
				paintIconCell(cv, fr, sc, b.icon, c.item == shotbar.More, st.Hot == c.item, false, false, gfx.Color{}, ghost(c.item))
				pv.Buttons = append(pv.Buttons, PreviewButton{c.item, fr})
				if c.item == shotbar.More {
					more = fr
				}
			}
		}
	}

	// The More menu, open as when More is clicked: under the bar, right-aligned to More.
	mw, rowH, pad := moreMenuSize(sc)
	mx, my := max(x, more.Right()-float32(mw)), pv.Bar.Bottom()+6*sc
	if st.MenuAt != nil {
		mx, my = st.MenuAt()
	}
	n := max(1, len(rows)) // an empty menu keeps a row's room, to drop buttons in
	pv.Menu = gfx.Rect{X: mx, Y: my, W: float32(mw), H: float32(pad*2 + n*rowH)}
	paintCard(cv, pv.Menu, 8*sc, tt, 0.48)
	text := func(txt string, mono bool, r gfx.Rect, col gfx.Color) {
		ts := gfx.TextStyle{Family: "Microsoft YaHei UI", Size: 12 * sc, VAlign: gfx.VAlignCenter, Ellipsis: true}
		if mono {
			ts = gfx.TextStyle{Family: th.FontMono, Size: 11.5 * sc, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}
		}
		cv.DrawText(txt, r, ts, col)
	}
	ry := my + float32(pad)
	for _, r := range rows {
		fr := gfx.Rect{X: mx + float32(pad), Y: ry, W: float32(mw - 2*pad), H: float32(rowH)}
		rt := ghost(r.item)
		paintMenuRow(cv, fr, sc, r.icon, r.label, r.hk, false, st.Hot == r.item, false, rt, text)
		pv.MenuRows = append(pv.MenuRows, PreviewButton{r.item, fr})
		ry += float32(rowH)
	}
	return pv
}
