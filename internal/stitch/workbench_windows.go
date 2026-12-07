//go:build windows

package stitch

import (
	"context"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/winclip"
)

// WorkbenchOptions configures either an embedded Workspace stitching view or a standalone window.
type WorkbenchOptions struct {
	InitialImages []*image.NRGBA
	RecoveryDir   string
	OnEditImage   func(img *image.NRGBA)
	OnPinImage    func(img *image.NRGBA)
	OnSaveImage   func(img *image.NRGBA, caps ExportCapabilities) string
	OnToast       func(msg string)
	OnRequestClose func()
}

type uiHit struct {
	id   string
	idx  int
	rect gfx.Rect
}

// WorkbenchView is a reusable Fluent 2 GPU stitching workbench that can be hosted either inside
// SnipGlyph's unified Workspace ("拼图" tab) or in a standalone resizable window (`Alt+D`).
type WorkbenchView struct {
	doc  *Document
	opts WorkbenchOptions

	// Cached per-item GPU bitmaps (zero CPU re-stitch during live drag!) + debounced recovery save
	previewBmp   *com.ID2D1Bitmap1
	itemBmps     map[int64]*com.ID2D1Bitmap1
	itemBmpEpoch uint64
	previewDirty bool
	previewRect  gfx.Rect // Rendered canvas destination rect in DIP
	previewScale float32
	saveMu       sync.Mutex
	saveTimer    *time.Timer

	// Freeform interactive drag & alignment guides
	draggingID   int64
	dragStartX   float32
	dragStartY   float32
	dragItemX0   float64
	dragItemY0   float64
	activeGuides []SnapGuide

	// Per-gap interactive drag in Vertical/Horizontal modes
	draggingGapIdx int
	dragGapStart   float32
	dragGapOrigPx  int

	// UI buttons hit map & layer/inspector scroll
	hits        []uiHit
	hot         string
	layerScroll int
	rightScroll float32
	rightMaxScr float32
	leftRect    gfx.Rect
	rightRect   gfx.Rect

	invalidate func()
}

// NewWorkbenchView constructs an embeddable stitching workbench view.
func NewWorkbenchView(opts WorkbenchOptions, invalidate func()) *WorkbenchView {
	var doc *Document
	if len(opts.InitialImages) == 0 && opts.RecoveryDir != "" && HasRecoveryState(opts.RecoveryDir) {
		if restored, err := LoadRecoveryState(opts.RecoveryDir); err == nil {
			doc = restored
		}
	}
	if doc == nil {
		doc = NewDocument()
	}
	for i, im := range opts.InitialImages {
		if im != nil {
			doc.AddImage(im, fmt.Sprintf("图 %d", i+1), "")
		}
	}
	return &WorkbenchView{
		doc:            doc,
		opts:           opts,
		previewDirty:   true,
		draggingGapIdx: -1,
		invalidate:     invalidate,
	}
}

// Document returns the underlying stitching Document for programmatic inspection or batch import.
func (v *WorkbenchView) Document() *Document { return v.doc }

// Release releases GPU bitmap resources and flushes any pending recovery save.
func (v *WorkbenchView) Release() {
	v.saveMu.Lock()
	if v.saveTimer != nil {
		if v.saveTimer.Stop() && v.opts.RecoveryDir != "" {
			_ = v.doc.SaveRecoveryState(v.opts.RecoveryDir)
		}
		v.saveTimer = nil
	}
	v.saveMu.Unlock()
	com.Release(&v.previewBmp)
	for id, bmp := range v.itemBmps {
		com.Release(&bmp)
		delete(v.itemBmps, id)
	}
}

// AddImages appends images to the workbench and marks preview dirty.
func (v *WorkbenchView) AddImages(imgs ...*image.NRGBA) {
	for _, im := range imgs {
		if im != nil {
			v.doc.AddImage(im, "", "")
		}
	}
	v.markDirty()
}

// AddFiles decodes image files from disk and appends them to the workbench.
func (v *WorkbenchView) AddFiles(paths []string) int {
	added := 0
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		im, _, err := image.Decode(f)
		_ = f.Close()
		if err != nil {
			continue
		}
		v.doc.AddImage(toNRGBA(im), filepath.Base(p), p)
		added++
	}
	if added > 0 {
		v.markDirty()
	}
	return added
}

func (v *WorkbenchView) markDirty() {
	v.previewDirty = true
	if dir := v.opts.RecoveryDir; dir != "" {
		v.saveMu.Lock()
		if v.saveTimer != nil {
			v.saveTimer.Reset(500 * time.Millisecond)
		} else {
			v.saveTimer = time.AfterFunc(500*time.Millisecond, func() {
				_ = v.doc.SaveRecoveryState(dir)
			})
		}
		v.saveMu.Unlock()
	}
	if v.invalidate != nil {
		v.invalidate()
	}
}

// HandleEvent processes mouse and keyboard interactions within bounds `area`.
func (v *WorkbenchView) HandleEvent(ev host.Event, area gfx.Rect) {
	_, _ = v.HandleEventWithWin(nil, ev, area)
}

// HandleEventWithWin processes mouse/keyboard events, sets live cursors when win != nil,
// and returns accurate (consumed, dirty) flags so embedded Workspace avoids idle repaint thrash.
func (v *WorkbenchView) HandleEventWithWin(win *host.Window, ev host.Event, area gfx.Rect) (consumed, dirty bool) {
	switch ev.Kind {
	case host.EventKeyDown:
		if ev.Mods.Ctrl {
			switch ev.VK {
			case 'V':
				v.pasteFromClipboard()
				return true, true
			case 'Z':
				if v.doc.Undo() {
					v.markDirty()
					return true, true
				}
			case 'Y':
				if v.doc.Redo() {
					v.markDirty()
					return true, true
				}
			case 'C':
				v.exportCopy()
				return true, false
			case 'S':
				v.exportSave()
				return true, false
			}
		} else if ev.VK == 0x2E { // Delete
			v.deleteSelected()
			return true, true
		}

	case host.EventMouseWheel:
		if v.rightRect.Contains(ev.X, ev.Y) && v.rightMaxScr > 0 {
			old := v.rightScroll
			delta := (float32(-ev.WheelDelta) / 120.0) * 44.0
			v.rightScroll = max(0, min(v.rightMaxScr, v.rightScroll+delta))
			if v.rightScroll != old {
				if v.invalidate != nil {
					v.invalidate()
				}
				return true, true
			}
		}
		if v.leftRect.Contains(ev.X, ev.Y) {
			v.doc.mu.Lock()
			n := len(v.doc.Items)
			v.doc.mu.Unlock()
			old := v.layerScroll
			if ev.WheelDelta > 0 {
				v.layerScroll = max(0, v.layerScroll-2)
			} else if ev.WheelDelta < 0 {
				v.layerScroll = min(max(0, n-1), v.layerScroll+2)
			}
			if v.layerScroll != old {
				if v.invalidate != nil {
					v.invalidate()
				}
				return true, true
			}
		}

	case host.EventMouseMove:
		if v.draggingGapIdx >= 0 && v.previewScale > 0 {
			deltaPx := int(math.Round(float64((ev.Y - v.dragGapStart) / v.previewScale)))
			if v.doc.Layout == LayoutHorizontal {
				deltaPx = int(math.Round(float64((ev.X - v.dragGapStart) / v.previewScale)))
			}
			v.doc.SetPerGapLive(v.draggingGapIdx, max(0, v.dragGapOrigPx+deltaPx))
			v.markDirty()
			return true, true
		}
		if v.draggingID != 0 && v.previewScale > 0 {
			nx := v.dragItemX0 + float64((ev.X-v.dragStartX)/v.previewScale)
			ny := v.dragItemY0 + float64((ev.Y-v.dragStartY)/v.previewScale)
			v.activeGuides = v.doc.DragFreeItem(v.draggingID, nx, ny, ev.Mods.Ctrl)
			v.markDirty()
			return true, true
		}
		old := v.hot
		v.hot = ""
		cur := host.CursorArrow
		for _, h := range v.hits {
			if h.rect.Contains(ev.X, ev.Y) {
				v.hot = fmt.Sprintf("%s:%d", h.id, h.idx)
				cur = host.CursorHand
				break
			}
		}
		if v.hot == "" && v.previewRect.Contains(ev.X, ev.Y) && v.previewScale > 0 {
			cx := float64((ev.X - v.previewRect.X) / v.previewScale)
			cy := float64((ev.Y - v.previewRect.Y) / v.previewScale)
			if v.doc.Layout != LayoutFree {
				for _, gh := range v.doc.GapHandles {
					if int(cx) >= gh.Rect.Min.X && int(cx) <= gh.Rect.Max.X && int(cy) >= gh.Rect.Min.Y && int(cy) <= gh.Rect.Max.Y {
						if v.doc.Layout == LayoutHorizontal {
							cur = host.CursorSizeWE
						} else {
							cur = host.CursorSizeNS
						}
						break
					}
				}
			} else {
				v.doc.mu.Lock()
				for i := len(v.doc.Items) - 1; i >= 0; i-- {
					it := v.doc.Items[i]
					if cx >= it.X && cx <= it.X+it.Width && cy >= it.Y && cy <= it.Y+it.Height {
						cur = host.CursorSizeAll
						break
					}
				}
				v.doc.mu.Unlock()
			}
		}
		if win != nil {
			win.SetCursor(cur)
		}
		if v.hot != old {
			if v.invalidate != nil {
				v.invalidate()
			}
			return false, true
		}
		return false, false

	case host.EventMouseLeave:
		if v.hot != "" {
			v.hot = ""
			if v.invalidate != nil {
				v.invalidate()
			}
			return false, true
		}

	case host.EventMouseUp:
		if v.draggingID != 0 || v.draggingGapIdx >= 0 {
			v.draggingID = 0
			v.draggingGapIdx = -1
			v.activeGuides = nil
			if win != nil {
				win.ReleaseCapture()
			}
			if v.invalidate != nil {
				v.invalidate()
			}
			return true, true
		}

	case host.EventMouseDown:
		if ev.Button != host.ButtonLeft {
			return false, false
		}
		for _, h := range v.hits {
			if h.rect.Contains(ev.X, ev.Y) {
				v.invokeHit(h)
				return true, true
			}
		}
		if v.previewRect.Contains(ev.X, ev.Y) && v.previewScale > 0 {
			cx := float64((ev.X - v.previewRect.X) / v.previewScale)
			cy := float64((ev.Y - v.previewRect.Y) / v.previewScale)

			if v.doc.Layout != LayoutFree {
				for _, gh := range v.doc.GapHandles {
					if int(cx) >= gh.Rect.Min.X && int(cx) <= gh.Rect.Max.X && int(cy) >= gh.Rect.Min.Y && int(cy) <= gh.Rect.Max.Y {
						v.doc.BeginUndoSnapshot()
						v.draggingGapIdx = gh.Index
						v.dragGapOrigPx = gh.Size
						if v.doc.Layout == LayoutHorizontal {
							v.dragGapStart = ev.X
						} else {
							v.dragGapStart = ev.Y
						}
						if win != nil {
							win.SetCapture()
						}
						return true, false
					}
				}
			} else {
				v.doc.mu.Lock()
				var hit *Item
				for i := len(v.doc.Items) - 1; i >= 0; i-- {
					it := v.doc.Items[i]
					if cx >= it.X && cx <= it.X+it.Width && cy >= it.Y && cy <= it.Y+it.Height {
						hit = it
						break
					}
				}
				if hit != nil {
					if !ev.Mods.Shift {
						for _, it := range v.doc.Items {
							it.Selected = false
						}
					}
					hit.Selected = true
					v.draggingID = hit.ID
					v.dragStartX, v.dragStartY = ev.X, ev.Y
					v.dragItemX0, v.dragItemY0 = hit.X, hit.Y
					if win != nil {
						win.SetCapture()
					}
				}
				v.doc.mu.Unlock()
				if v.invalidate != nil {
					v.invalidate()
				}
				return hit != nil, hit != nil
			}
		}
	}
	return false, false
}

func (v *WorkbenchView) pasteFromClipboard() {
	rc, err := winclip.ReadRich(context.Background())
	if err != nil {
		return
	}
	if rc.Image != nil {
		v.AddImages(rc.Image)
	} else if len(rc.Files) > 0 {
		v.AddFiles(rc.Files)
	}
}

func (v *WorkbenchView) deleteSelected() {
	v.doc.mu.Lock()
	var ids []int64
	for _, it := range v.doc.Items {
		if it.Selected {
			ids = append(ids, it.ID)
		}
	}
	v.doc.mu.Unlock()
	for _, id := range ids {
		v.doc.RemoveByID(id)
	}
	if len(ids) > 0 {
		v.markDirty()
	}
}

func (v *WorkbenchView) invokeHit(h uiHit) {
	switch h.id {
	case "import":
		if p, ok, _ := save.ShowOpenFileDialog("", "导入拼图图片", "图片文件 (*.png;*.jpg;*.jpeg;*.bmp;*.gif;*.webp)", "*.png;*.jpg;*.jpeg;*.bmp;*.gif;*.webp"); ok && p != "" {
			v.AddFiles([]string{p})
		}
	case "paste":
		v.pasteFromClipboard()
	case "clear":
		v.layerScroll = 0
		v.doc = NewDocument()
		ClearRecoveryState(v.opts.RecoveryDir)
		v.markDirty()
	case "layout_v":
		v.doc.SetLayout(LayoutVertical)
		v.markDirty()
	case "layout_h":
		v.doc.SetLayout(LayoutHorizontal)
		v.markDirty()
	case "layout_f":
		v.doc.SetLayout(LayoutFree)
		v.markDirty()
	case "align_s":
		v.doc.SetAlign(AlignStart)
		v.markDirty()
	case "align_c":
		v.doc.SetAlign(AlignCenter)
		v.markDirty()
	case "align_e":
		v.doc.SetAlign(AlignEnd)
		v.markDirty()
	case "gap_dec":
		v.doc.SetUniformGap(max(0, v.doc.UniformGap-8), true)
		v.markDirty()
	case "gap_inc":
		v.doc.SetUniformGap(v.doc.UniformGap+8, true)
		v.markDirty()
	case "margin_dec":
		m := v.doc.Margin
		m.Uniform = true
		m.Top = max(0, m.Top-8)
		v.doc.SetMargin(m)
		v.markDirty()
	case "margin_inc":
		m := v.doc.Margin
		m.Uniform = true
		m.Top += 8
		v.doc.SetMargin(m)
		v.markDirty()
	case "bg_trans":
		v.doc.SetBackground(BgTransparent, color.NRGBA{})
		v.markDirty()
	case "bg_auto":
		v.doc.SetBackground(BgAutoEdge, color.NRGBA{})
		v.markDirty()
	case "bg_white":
		v.doc.SetBackground(BgWhite, color.NRGBA{255, 255, 255, 255})
		v.markDirty()
	case "bg_black":
		v.doc.SetBackground(BgBlack, color.NRGBA{0, 0, 0, 255})
		v.markDirty()
	case "grid":
		v.doc.AutoArrangeGrid(0, max(8, v.doc.UniformGap))
		v.markDirty()
	case "close_after":
		v.doc.CloseAfterExport = !v.doc.CloseAfterExport
		if v.invalidate != nil {
			v.invalidate()
		}
	case "item_up":
		if h.idx > 0 && v.doc.Reorder(h.idx, h.idx-1) {
			v.markDirty()
		}
	case "item_dn":
		if v.doc.Reorder(h.idx, h.idx+1) {
			v.markDirty()
		}
	case "item_del":
		v.doc.mu.Lock()
		var id int64
		if h.idx >= 0 && h.idx < len(v.doc.Items) {
			id = v.doc.Items[h.idx].ID
		}
		v.doc.mu.Unlock()
		if id != 0 && v.doc.RemoveByID(id) {
			v.markDirty()
		}
	case "edit":
		v.exportEdit()
	case "pin":
		v.exportPin()
	case "copy":
		v.exportCopy()
	case "save":
		v.exportSave()
	}
}

func (v *WorkbenchView) exportCopy() {
	caps := v.doc.Capabilities()
	if !caps.CanCopyEdit {
		if v.opts.OnToast != nil {
			v.opts.OnToast("拼图超过 29,000 px，仅支持保存文件")
		}
		return
	}
	img, err := v.doc.Render()
	if err != nil {
		return
	}
	_ = winclip.SetImage(context.Background(), img, true)
	if v.opts.OnToast != nil {
		v.opts.OnToast("拼图已复制到剪贴板")
	}
	if v.doc.CloseAfterExport && v.opts.OnRequestClose != nil {
		ClearRecoveryState(v.opts.RecoveryDir)
		v.opts.OnRequestClose()
	}
}

func (v *WorkbenchView) exportPin() {
	caps := v.doc.Capabilities()
	if !caps.CanCopyEdit || v.opts.OnPinImage == nil {
		return
	}
	if img, err := v.doc.Render(); err == nil {
		v.opts.OnPinImage(img)
		if v.doc.CloseAfterExport && v.opts.OnRequestClose != nil {
			ClearRecoveryState(v.opts.RecoveryDir)
			v.opts.OnRequestClose()
		}
	}
}

func (v *WorkbenchView) exportEdit() {
	caps := v.doc.Capabilities()
	if !caps.CanCopyEdit || v.opts.OnEditImage == nil {
		return
	}
	if img, err := v.doc.Render(); err == nil {
		v.opts.OnEditImage(img)
	}
}

func (v *WorkbenchView) exportSave() {
	caps := v.doc.Capabilities()
	img, err := v.doc.Render()
	if err != nil {
		return
	}
	if v.opts.OnSaveImage != nil {
		if saved := v.opts.OnSaveImage(img, caps); saved != "" && v.doc.CloseAfterExport && v.opts.OnRequestClose != nil {
			ClearRecoveryState(v.opts.RecoveryDir)
			v.opts.OnRequestClose()
		}
		return
	}
	if path, ok, _ := save.ShowClassicSaveDialog("", fmt.Sprintf("stitch_%dx%d.png", caps.Width, caps.Height)); ok {
		fmtKind := save.FormatFromExt(path)
		if fmtKind == save.FormatJPG && !caps.CanJPG {
			fmtKind = save.FormatPNG
		}
		if data, err := save.Encode(img, fmtKind, save.EncodeOptions{Quality: 92}); err == nil {
			_ = os.WriteFile(path, data, 0o644)
			v.doc.Dirty = false
			if v.doc.CloseAfterExport && v.opts.OnRequestClose != nil {
				ClearRecoveryState(v.opts.RecoveryDir)
				v.opts.OnRequestClose()
			}
		}
	}
}

// Render draws the 3-pane Stitching Workbench (Left Layer List | Center Live Canvas | Right Inspector).
func (v *WorkbenchView) Render(c *gfx.Canvas, surf *gfx.Surface, area gfx.Rect, _ time.Time) {
	th := theme.Current()
	pal := th.Palette
	v.hits = v.hits[:0]

	leftW := float32(196)
	rightW := float32(238)
	if area.W < 720 {
		leftW = 154
		rightW = 200
	}
	centerRect := gfx.Rect{X: area.X + leftW + 8, Y: area.Y + 8, W: max(120, area.W-leftW-rightW-16), H: max(120, area.H-16)}
	leftRect := gfx.Rect{X: area.X + 8, Y: area.Y + 8, W: leftW - 8, H: area.H - 16}
	rightRect := gfx.Rect{X: area.X + area.W - rightW, Y: area.Y + 8, W: rightW - 8, H: area.H - 16}
	v.leftRect = leftRect
	v.rightRect = rightRect

	addBtn := func(id string, idx int, r gfx.Rect, label string, ic icons.ID, active, primary, danger, disabled bool) {
		if !disabled {
			v.hits = append(v.hits, uiHit{id: id, idx: idx, rect: r})
		}
		isHot := v.hot == fmt.Sprintf("%s:%d", id, idx) && !disabled
		widget.DrawPillButton(c, th, r, label, ic, isHot, active, primary, danger, disabled)
	}

	// ---- Left pane: Layer list (Z-order & order) ----
	c.FillRoundedRect(leftRect, theme.RadiusCard, pal.Layer)
	c.StrokeRoundedRect(leftRect, theme.RadiusCard, pal.Stroke, 1)
	c.DrawText("图片列表 / 图层", gfx.Rect{X: leftRect.X + 10, Y: leftRect.Y + 8, W: leftRect.W - 20, H: 20},
		gfx.TextStyle{Family: th.FontSans, Size: 12, Weight: 600, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter}, pal.Ink)

	topBtnW := (leftRect.W - 24) / 3
	addBtn("import", 0, gfx.Rect{X: leftRect.X + 8, Y: leftRect.Y + 34, W: topBtnW, H: 26}, "导入", icons.None, false, false, false, false)
	addBtn("paste", 0, gfx.Rect{X: leftRect.X + 12 + topBtnW, Y: leftRect.Y + 34, W: topBtnW, H: 26}, "粘贴", icons.None, false, false, false, false)
	addBtn("clear", 0, gfx.Rect{X: leftRect.X + 16 + topBtnW*2, Y: leftRect.Y + 34, W: topBtnW, H: 26}, "清空", icons.None, false, false, false, false)

	v.doc.mu.Lock()
	itemsCopy := append([]*Item(nil), v.doc.Items...)
	v.doc.mu.Unlock()

	if v.layerScroll >= len(itemsCopy) {
		v.layerScroll = max(0, len(itemsCopy)-1)
	}
	ly := leftRect.Y + 68
	for i := v.layerScroll; i < len(itemsCopy); i++ {
		it := itemsCopy[i]
		if ly+30 > leftRect.Y+leftRect.H-8 {
			break
		}
		rowR := gfx.Rect{X: leftRect.X + 8, Y: ly, W: leftRect.W - 16, H: 28}
		bg := pal.Control
		if it.Selected {
			bg = pal.SelectedBg
		}
		c.FillRoundedRect(rowR, 5, bg)
		c.StrokeRoundedRect(rowR, 5, pal.Stroke, 1)
		c.DrawText(fmt.Sprintf("%d. %s", i+1, it.Label), gfx.Rect{X: rowR.X + 6, Y: rowR.Y, W: rowR.W - 72, H: rowR.H},
			gfx.TextStyle{Family: th.FontSans, Size: 11, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Ellipsis: true, Tabular: true}, pal.Ink)
		addBtn("item_up", i, gfx.Rect{X: rowR.X + rowR.W - 64, Y: rowR.Y + 3, W: 19, H: 22}, "", icons.ChevronUp, false, false, false, i == 0)
		addBtn("item_dn", i, gfx.Rect{X: rowR.X + rowR.W - 43, Y: rowR.Y + 3, W: 19, H: 22}, "", icons.ChevronDown, false, false, false, i == len(itemsCopy)-1)
		addBtn("item_del", i, gfx.Rect{X: rowR.X + rowR.W - 22, Y: rowR.Y + 3, W: 19, H: 22}, "", icons.Close, false, false, true, false)
		ly += 32
	}

	// ---- Center pane: Live GPU preview + smart snap guides ----
	c.FillRoundedRect(centerRect, theme.RadiusCard, pal.Layer)
	c.StrokeRoundedRect(centerRect, theme.RadiusCard, pal.Stroke, 1)
	caps := v.doc.Capabilities()

	if len(itemsCopy) == 0 {
		c.DrawText("按 Ctrl+V 粘贴图片、从截图/贴图按 Alt+D 导入，或拖入本地图片开始拼图", centerRect.Inset(16, 16),
			gfx.TextStyle{Family: th.FontSans, Size: 13, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Wrap: true}, pal.Ink2)
	} else {
		// Upload per-item GPU textures once (evicting deleted items & handling device-lost epoch)
		// so dragging items, gaps, margins, or background colors composites at 120+ FPS on Direct2D with 0 CPU re-stitch!
		var curEpoch uint64
		if c.Device() != nil {
			curEpoch = c.Device().Epoch()
		}
		if v.itemBmps == nil || v.itemBmpEpoch != curEpoch {
			for id, bmp := range v.itemBmps {
				com.Release(&bmp)
				delete(v.itemBmps, id)
			}
			v.itemBmps = make(map[int64]*com.ID2D1Bitmap1, len(itemsCopy))
			v.itemBmpEpoch = curEpoch
		}
		alive := make(map[int64]struct{}, len(itemsCopy))
		for _, it := range itemsCopy {
			alive[it.ID] = struct{}{}
			if _, ok := v.itemBmps[it.ID]; !ok && it.Image != nil {
				tex := it.Image
				if tex.Bounds().Dx() > 2048 || tex.Bounds().Dy() > 2048 {
					sc := min(2048.0/float64(tex.Bounds().Dx()), 2048.0/float64(tex.Bounds().Dy()))
					tw := max(1, int(float64(tex.Bounds().Dx())*sc))
					tht := max(1, int(float64(tex.Bounds().Dy())*sc))
					small := image.NewNRGBA(image.Rect(0, 0, tw, tht))
					blitScaledOver(small, tex, 0, 0, tw, tht)
					tex = small
				}
				if bmp, err := surf.NewBitmapFromNRGBA(tex.Bounds().Dx(), tex.Bounds().Dy(), tex.Pix); err == nil && bmp != nil {
					v.itemBmps[it.ID] = bmp
				}
			}
		}
		for id, bmp := range v.itemBmps {
			if _, ok := alive[id]; !ok {
				com.Release(&bmp)
				delete(v.itemBmps, id)
			}
		}
		v.previewDirty = false

		if caps.Width > 0 && caps.Height > 0 {
			pad := float32(16)
			availW := max(1, centerRect.W-pad*2)
			availH := max(1, centerRect.H-pad*2-24)
			sc := float32(math.Min(float64(availW)/float64(caps.Width), float64(availH)/float64(caps.Height)))
			if sc > 1.0 {
				sc = 1.0
			}
			dw := float32(caps.Width) * sc
			dh := float32(caps.Height) * sc
			ox := centerRect.X + (centerRect.W-dw)*0.5
			oy := centerRect.Y + 12 + (availH-dh)*0.5
			v.previewRect = gfx.Rect{X: ox, Y: oy, W: dw, H: dh}
			v.previewScale = sc

			bg := v.doc.ResolvedBackground()
			if bg.A > 0 {
				c.FillRect(v.previewRect, gfx.RGBA(bg.R, bg.G, bg.B, float32(bg.A)/255))
			}
			c.PushClip(v.previewRect)
			for _, it := range itemsCopy {
				if bmp := v.itemBmps[it.ID]; bmp != nil {
					dstR := gfx.Rect{
						X: ox + float32(it.X)*sc,
						Y: oy + float32(it.Y)*sc,
						W: max(1, float32(it.Width)*sc),
						H: max(1, float32(it.Height)*sc),
					}
					c.DrawBitmap(bmp, dstR, 1.0, false)
				}
			}
			c.PopClip()
			c.StrokeRect(v.previewRect, pal.StrokeStrong, 1)

			for _, g := range v.activeGuides {
				if g.Vertical {
					gx := ox + float32(g.Pos)*sc
					c.Line(gx, oy+float32(g.Start)*sc, gx, oy+float32(g.End)*sc, gfx.RGBA(239, 68, 68, 0.9), 1.5, false)
				} else {
					gy := oy + float32(g.Pos)*sc
					c.Line(ox+float32(g.Start)*sc, gy, ox+float32(g.End)*sc, gy, gfx.RGBA(239, 68, 68, 0.9), 1.5, false)
				}
			}
		}
		footer := fmt.Sprintf("画布 %d × %d px · %d 张图片", caps.Width, caps.Height, len(itemsCopy))
		if !caps.CanCopyEdit {
			footer += " (超 29,000 px 仅支持保存)"
		}
		c.DrawText(footer, gfx.Rect{X: centerRect.X + 10, Y: centerRect.Y + centerRect.H - 22, W: centerRect.W - 20, H: 18},
			gfx.TextStyle{Family: th.FontMono, Size: 11, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Tabular: true, Ellipsis: true}, pal.Ink2)
	}

	// ---- Right pane: Scrollable Inspector + Pinned Bottom Export Bar (zero overlap at any window height!) ----
	c.FillRoundedRect(rightRect, theme.RadiusCard, pal.Layer)
	c.StrokeRoundedRect(rightRect, theme.RadiusCard, pal.Stroke, 1)
	rx := rightRect.X + 10
	rw := rightRect.W - 20
	bw3 := (rw - 8) / 3
	bw2 := (rw - 6) / 2

	footerTop := rightRect.Bottom() - 74
	inspClip := gfx.Rect{X: rightRect.X + 2, Y: rightRect.Y + 4, W: rightRect.W - 4, H: max(40, footerTop-rightRect.Y-8)}

	contentH := float32(316)
	if v.opts.OnRequestClose != nil {
		contentH += 32
	}
	v.rightMaxScr = max(0, contentH-inspClip.H)
	v.rightScroll = max(0, min(v.rightMaxScr, v.rightScroll))

	c.PushClip(inspClip)
	ry := rightRect.Y + 10 - v.rightScroll
	addInspBtn := func(id string, r gfx.Rect, label string, active bool) {
		vis := r.Bottom() > inspClip.Y && r.Y < inspClip.Bottom()
		if vis {
			// Clamp hit rect to visible inspector viewport so scrolled buttons never overlap bottom export CTAs!
			hitY0 := max(r.Y, inspClip.Y)
			hitY1 := min(r.Bottom(), inspClip.Bottom())
			if hitY1 > hitY0 {
				v.hits = append(v.hits, uiHit{id: id, idx: 0, rect: gfx.Rect{X: r.X, Y: hitY0, W: r.W, H: hitY1 - hitY0}})
			}
			isHot := v.hot == fmt.Sprintf("%s:0", id)
			widget.DrawPillButton(c, th, r, label, icons.None, isHot, active, false, false, false)
		}
	}
	secTitle := func(txt string) {
		c.DrawText(txt, gfx.Rect{X: rx, Y: ry, W: rw, H: 18},
			gfx.TextStyle{Family: th.FontSans, Size: 11.5, Weight: 600, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Ellipsis: true, Tabular: true}, pal.Ink2)
		ry += 21
	}

	secTitle("布局模式")
	addInspBtn("layout_v", gfx.Rect{X: rx, Y: ry, W: bw3, H: 26}, "纵向", v.doc.Layout == LayoutVertical)
	addInspBtn("layout_h", gfx.Rect{X: rx + bw3 + 4, Y: ry, W: bw3, H: 26}, "横向", v.doc.Layout == LayoutHorizontal)
	addInspBtn("layout_f", gfx.Rect{X: rx + (bw3+4)*2, Y: ry, W: bw3, H: 26}, "自由", v.doc.Layout == LayoutFree)
	ry += 33

	if v.doc.Layout != LayoutFree {
		secTitle("对齐方式")
		addInspBtn("align_s", gfx.Rect{X: rx, Y: ry, W: bw3, H: 26}, "起端", v.doc.Align == AlignStart)
		addInspBtn("align_c", gfx.Rect{X: rx + bw3 + 4, Y: ry, W: bw3, H: 26}, "居中", v.doc.Align == AlignCenter)
		addInspBtn("align_e", gfx.Rect{X: rx + (bw3+4)*2, Y: ry, W: bw3, H: 26}, "末端", v.doc.Align == AlignEnd)
		ry += 33
	} else {
		secTitle("自由画布排版 (按住 Ctrl 禁吸附)")
		addInspBtn("grid", gfx.Rect{X: rx, Y: ry, W: rw, H: 26}, "自动网格排列", false)
		ry += 33
	}

	secTitle(fmt.Sprintf("图片间距: %d px (可拖动缝隙)", v.doc.UniformGap))
	addInspBtn("gap_dec", gfx.Rect{X: rx, Y: ry, W: bw2, H: 26}, "- 8px", false)
	addInspBtn("gap_inc", gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 26}, "+ 8px", false)
	ry += 33

	mt, _, _, _ := v.doc.Margin.Effective()
	secTitle(fmt.Sprintf("画布外边距: %d px", mt))
	addInspBtn("margin_dec", gfx.Rect{X: rx, Y: ry, W: bw2, H: 26}, "- 8px", false)
	addInspBtn("margin_inc", gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 26}, "+ 8px", false)
	ry += 33

	secTitle("画布背景")
	addInspBtn("bg_auto", gfx.Rect{X: rx, Y: ry, W: bw2, H: 25}, "自动取色", v.doc.BgMode == BgAutoEdge)
	addInspBtn("bg_trans", gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 25}, "透明", v.doc.BgMode == BgTransparent)
	ry += 29
	addInspBtn("bg_white", gfx.Rect{X: rx, Y: ry, W: bw2, H: 25}, "纯白", v.doc.BgMode == BgWhite)
	addInspBtn("bg_black", gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 25}, "纯黑", v.doc.BgMode == BgBlack)
	ry += 32

	if v.opts.OnRequestClose != nil {
		closeLbl := "导出后关闭: 关"
		if v.doc.CloseAfterExport {
			closeLbl = "导出后关闭: 开"
		}
		addInspBtn("close_after", gfx.Rect{X: rx, Y: ry, W: rw, H: 26}, closeLbl, v.doc.CloseAfterExport)
	}
	c.PopClip()

	// Subtle divider + Pinned bottom export action bar.
	c.Line(rx, footerTop, rx+rw, footerTop, pal.Stroke, 1, false)
	by := footerTop + 6
	addBtn("edit", 0, gfx.Rect{X: rx, Y: by, W: bw2, H: 28}, "标注编辑", icons.Edit, false, false, false, !caps.CanCopyEdit || len(itemsCopy) == 0)
	addBtn("pin", 0, gfx.Rect{X: rx + bw2 + 6, Y: by, W: bw2, H: 28}, "贴到屏幕", icons.Pin, false, false, false, !caps.CanCopyEdit || len(itemsCopy) == 0)
	by += 32
	addBtn("copy", 0, gfx.Rect{X: rx, Y: by, W: bw2, H: 28}, "复制", icons.Copy, false, false, false, !caps.CanCopyEdit || len(itemsCopy) == 0)
	addBtn("save", 0, gfx.Rect{X: rx + bw2 + 6, Y: by, W: bw2, H: 28}, "保存", icons.Save, false, true, false, len(itemsCopy) == 0)
}

// OpenWorkbench launches the Stitching Workbench in a standalone Fluent 2 Mica window (e.g., via Alt+D).
func OpenWorkbench(opts WorkbenchOptions) (*host.Window, *WorkbenchView, error) {
	th := theme.Current()
	var win *host.Window
	var view *WorkbenchView
	tb := widget.NewTitleBar("SnipGlyph 拼图工作台", icons.Stitch)
	tb.ShowMin = true
	tb.ShowMax = true

	closeWin := func() {
		if win != nil && !win.Closed() {
			win.FadeClose(theme.Current().ReducedMotion, nil)
		}
	}
	tb.OnClose = closeWin
	tb.OnMinimize = func() {
		if win != nil {
			win.Minimize()
		}
	}
	tb.OnMaximize = func() {
		if win != nil {
			win.ToggleMaximize()
		}
	}

	opts.OnRequestClose = closeWin
	view = NewWorkbenchView(opts, func() {
		if win != nil && !win.Closed() {
			win.Invalidate()
		}
	})
	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:        "SnipGlyph 拼图工作台",
		WidthDIP:     1040,
		HeightDIP:    680,
		MinWidthDIP:  760,
		MinHeightDIP: 480,
		Resizable:    true,
		Maximizable:  true,
		Frameless:    true,
		Backdrop:     th.HostBackdrop,
		Dark:         th.Dark,
		Round:        host.RoundDefault,
		OnHitTest:    func(x, y float32) host.HitResult { return tb.HitTest(x, y) },
		OnRender: func(c *gfx.Canvas, now time.Time) bool {
			curTh := theme.Current()
			tb.Layout(c.Width(), win.Maximized())
			if !win.Transparent() {
				c.FillRect(c.Bounds(), curTh.Palette.WindowBg)
			}
			anim := tb.Draw(c, curTh, now)
			body := gfx.Rect{X: 0, Y: tb.Height, W: c.Width(), H: max(120, c.Height()-tb.Height)}
			view.Render(c, win.Surface(), body, now)
			return anim
		},
		OnEvent: func(ev host.Event) {
			curTh := theme.Current()
			if c, d := tb.HandleEvent(win, ev, curTh); c || d {
				if d {
					win.Invalidate()
				}
				if c {
					return
				}
			}
			if ev.Kind == host.EventKeyDown && ev.VK == 0x1B {
				closeWin()
				return
			}
			body := gfx.Rect{X: 0, Y: tb.Height, W: win.WidthDIP(), H: max(120, win.HeightDIP()-tb.Height)}
			view.HandleEventWithWin(win, ev, body)
		},
		OnDropFiles: func(paths []string) {
			view.AddFiles(paths)
		},
		OnDestroy: func() {
			view.Release()
			if !view.doc.Dirty {
				ClearRecoveryState(opts.RecoveryDir)
			}
		},
	})
	if err != nil {
		view.Release()
		return nil, nil, err
	}
	win.FadeShow(true, th.ReducedMotion)
	return win, view, nil
}
