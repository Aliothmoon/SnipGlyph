//go:build windows

package stitch

import (
	"context"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/webp"

	"SnipGlyph/internal/annotate"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/splitter"
	"SnipGlyph/internal/winclip"
)

// WorkbenchOptions configures either an embedded Workspace Image Workbench view or a standalone window.
type WorkbenchOptions struct {
	InitialImages  []*image.NRGBA
	RecoveryDir    string
	OnEditImage    func(img *image.NRGBA)
	OnPinImage     func(img *image.NRGBA)
	OnSaveImage    func(img *image.NRGBA, caps ExportCapabilities) string
	OnViewImage    func(img *image.NRGBA)
	OnToast        func(msg string)
	OnRequestClose func()
}

type uiHit struct {
	id   string
	idx  int
	rect gfx.Rect
	tip  string
}

type wbUndoKind uint8

const (
	wbUndoStitch wbUndoKind = iota + 1
	wbUndoAnnot
	wbUndoCropBoth
)

// WorkbenchView is SnipGlyph's unified Fluent 2 GPU Image Workbench combining multi-image stitching,
// screenshot-toolbar annotation & modification tools, interactive canvas cropping, 90° rotation / flip,
// inline Chinese IME text editing, and built-in Image Viewer integration.
type WorkbenchView struct {
	doc      *Document
	annotDoc *annotate.Document
	opts     WorkbenchOptions

	// Cached per-item GPU bitmaps + composited annotation GPU bitmap
	previewBmp         *com.ID2D1Bitmap1
	dragPreviewBmp     *com.ID2D1Bitmap1
	previewEpoch       uint64
	itemBmps           map[int64]*com.ID2D1Bitmap1
	itemBmpImgs        map[int64]*image.NRGBA
	itemBmpEpoch       uint64
	baseCache          *image.NRGBA
	baseDragSmall      *image.NRGBA
	annotCompBuf       *image.NRGBA
	annotDragBuf       *image.NRGBA
	wasInteractiveDrag bool
	baseDirty          bool
	annotDirty         bool
	previewDirty       bool
	previewRect        gfx.Rect // Rendered canvas destination rect in DIP
	previewScale       float32
	saveMu             sync.Mutex
	saveTimer          *time.Timer

	// Unified LIFO undo/redo history bridging layout/crop and annotation edits
	undoHist []wbUndoKind
	redoHist []wbUndoKind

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

	// In-place Screenshot-Toolbar Annotation & Modification State (#17)
	activeTool     annotate.ToolKind
	geoShape       annotate.GeometryShape
	geoFilled      bool
	spotShape      annotate.GeometryShape
	polyMode       bool
	mosaicMode     annotate.MosaicMode
	mosaicBrush    bool
	serialStyle    annotate.SerialStyle
	serialNext     int
	textBg         bool
	textBold       bool
	toolColor      annotate.Color
	hlColor        annotate.Color
	strokeW        float32
	fontSize       float32
	drawingAnn     bool
	polyActive     bool
	typing         bool
	textEdit       annotate.TextEditBuffer
	draft          *annotate.Item
	movingAnn      bool
	moveLastPt     annotate.Pt
	pressPt        annotate.Pt
	wasAnnSelected bool
	textPressInBox bool
	textDragBox    bool
	resizingPart   annotate.GizmoPart
	resizeOrigItem *annotate.Item
	resizeOrigBox  annotate.RectF
	hotGizmo       annotate.GizmoPart
	wmEd           *text.Editor
	swatchHits     []struct {
		col  annotate.Color
		rect gfx.Rect
	}

	// Interactive Canvas Crop State
	cropMode     bool
	cropDragging bool
	cropHasBox   bool
	cropStartPt  annotate.Pt
	cropRectPx   image.Rectangle

	// UI buttons hit map, tooltip & layer/inspector scroll
	hits        []uiHit
	hot         string
	tip         widget.Tooltip
	layerScroll int
	rightScroll float32
	rightMaxScr float32
	rightConH   float32 // how tall the inspector's content was when last drawn
	leftRect    gfx.Rect
	rightRect   gfx.Rect
	lastWin     *host.Window

	// Embedded mode switcher (0=Stitch, 1=Split, 2=PDF, 3=Coordinates) — zero extra nav pages
	wbMode        int
	modeSeg       *widget.SegmentedControl
	splitOpts     splitter.Options
	splitHCuts    []int
	splitVCuts    []int
	splitDragIdx  int
	splitDragVert bool // true = dragging horizontal cut (Y), false = vertical cut (X)
	splitSelIdx   int
	splitSelVert  bool
	pdfOpts       save.PDFLayoutOptions
	pdfSlices     []*image.NRGBA
	pdfSeparate   bool
	co            coordState // coordinate mode (wbModeCoords)

	// Toolbar overflow and the image list's visibility
	layersPref int8              // 0 = automatic, 1 = shown, -1 = hidden
	moreTools  []widget.MenuItem // tools that did not fit the toolbar, last frame
	moreHits   []uiHit           // what each of moreTools runs
	moreRect   gfx.Rect          // the "more" button, last frame

	invalidate func()
}

// NewWorkbenchView constructs an embeddable GPU Image Workbench view.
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
			doc.AddImage(im, i18n.Trf("图 %d", i+1), "")
		}
	}
	annotDoc := annotate.NewDocument()
	commonPal := annotate.DefaultCommonPalette()
	hlPal := annotate.DefaultHighlighterPalette()
	v := &WorkbenchView{
		doc:            doc,
		annotDoc:       annotDoc,
		opts:           opts,
		baseDirty:      true,
		annotDirty:     true,
		previewDirty:   true,
		draggingGapIdx: -1,
		activeTool:     annotate.ToolNone,
		geoShape:       annotate.ShapeRect,
		spotShape:      annotate.ShapeEllipse,
		polyMode:       true,
		mosaicMode:     annotate.MosaicPixelate,
		mosaicBrush:    true,
		serialStyle:    annotate.SerialSolidCircle,
		serialNext:     1,
		toolColor:      commonPal[0],
		hlColor:        hlPal[0],
		strokeW:        4,
		fontSize:       20,
		splitOpts:      splitter.DefaultOptions(),
		splitDragIdx:   -1,
		splitSelIdx:    -1,
		pdfOpts:        save.DefaultPDFLayoutOptions(),
		invalidate:     invalidate,
	}
	v.modeSeg = widget.NewSegmentedControl(workbenchModeNames(), 0)
	v.modeSeg.OnChange = func(idx int) {
		v.setWorkbenchMode(idx)
	}
	v.wmEd = text.New(text.Config{
		Placeholder: i18n.Tr("输入水印或图章文字…"),
		LeadingIcon: icons.Edit,
		ClearButton: true,
		OnChange: func(val string) {
			if v.annotDoc.Watermark == nil {
				wm := annotate.DefaultWatermarkSpec()
				wm.Color = v.toolColor
				v.annotDoc.Watermark = &wm
			}
			v.annotDoc.Watermark.Text = val
			v.markAnnotDirty()
		},
	})
	v.wmEd.SetText("SnipGlyph $yyyy-MM-dd$")
	v.initCoords()
	v.tip.OnWake = func() {
		if v.invalidate != nil {
			v.invalidate()
		}
	}
	return v
}

// Document returns the underlying stitching Document for programmatic inspection or batch import.
func (v *WorkbenchView) Document() *Document { return v.doc }

// AnnotDocument returns the active annotation overlay document on the workbench canvas.
func (v *WorkbenchView) AnnotDocument() *annotate.Document { return v.annotDoc }

func (v *WorkbenchView) hasAnnotations() bool {
	return v.annotDoc != nil && (len(v.annotDoc.Items) > 0 || v.annotDoc.Watermark != nil)
}

func (v *WorkbenchView) pushHistory(k wbUndoKind) {
	v.undoHist = append(v.undoHist, k)
	if len(v.undoHist) > 64 {
		v.undoHist = v.undoHist[len(v.undoHist)-64:]
	}
	v.redoHist = nil
}

// CanUndo reports whether any layout, crop, transform, or annotation action can be undone.
func (v *WorkbenchView) CanUndo() bool {
	return v.doc.CanUndo() || v.annotDoc.CanUndo()
}

// CanRedo reports whether any undone action can be redone.
func (v *WorkbenchView) CanRedo() bool {
	return v.doc.CanRedo() || v.annotDoc.CanRedo()
}

// Undo reverts the most recent annotation, crop, transform, or layout edit.
func (v *WorkbenchView) Undo() bool {
	v.commitTextEdit()
	v.finishPolyline()
	for len(v.undoHist) > 0 {
		last := v.undoHist[len(v.undoHist)-1]
		v.undoHist = v.undoHist[:len(v.undoHist)-1]
		switch last {
		case wbUndoCropBoth:
			ok1 := v.doc.Undo()
			ok2 := v.annotDoc.Undo()
			if ok1 || ok2 {
				v.redoHist = append(v.redoHist, wbUndoCropBoth)
				v.serialNext = v.annotDoc.NextSerialNumber(annotate.SerialArabic)
				v.markDirty()
				v.markAnnotDirty()
				return true
			}
		case wbUndoAnnot:
			if v.annotDoc.Undo() {
				v.redoHist = append(v.redoHist, wbUndoAnnot)
				v.serialNext = v.annotDoc.NextSerialNumber(annotate.SerialArabic)
				v.markAnnotDirty()
				return true
			}
		case wbUndoStitch:
			if v.doc.Undo() {
				v.redoHist = append(v.redoHist, wbUndoStitch)
				v.markDirty()
				return true
			}
		}
	}
	if v.annotDoc.Undo() {
		v.redoHist = append(v.redoHist, wbUndoAnnot)
		v.serialNext = v.annotDoc.NextSerialNumber(annotate.SerialArabic)
		v.markAnnotDirty()
		return true
	}
	if v.doc.Undo() {
		v.redoHist = append(v.redoHist, wbUndoStitch)
		v.markDirty()
		return true
	}
	return false
}

// Redo reapplies the most recently undone annotation, crop, transform, or layout edit.
func (v *WorkbenchView) Redo() bool {
	v.commitTextEdit()
	v.finishPolyline()
	for len(v.redoHist) > 0 {
		last := v.redoHist[len(v.redoHist)-1]
		v.redoHist = v.redoHist[:len(v.redoHist)-1]
		switch last {
		case wbUndoCropBoth:
			ok1 := v.doc.Redo()
			ok2 := v.annotDoc.Redo()
			if ok1 || ok2 {
				v.undoHist = append(v.undoHist, wbUndoCropBoth)
				v.serialNext = v.annotDoc.NextSerialNumber(annotate.SerialArabic)
				v.markDirty()
				v.markAnnotDirty()
				return true
			}
		case wbUndoAnnot:
			if v.annotDoc.Redo() {
				v.undoHist = append(v.undoHist, wbUndoAnnot)
				v.serialNext = v.annotDoc.NextSerialNumber(annotate.SerialArabic)
				v.markAnnotDirty()
				return true
			}
		case wbUndoStitch:
			if v.doc.Redo() {
				v.undoHist = append(v.undoHist, wbUndoStitch)
				v.markDirty()
				return true
			}
		}
	}
	if v.annotDoc.Redo() {
		v.undoHist = append(v.undoHist, wbUndoAnnot)
		v.serialNext = v.annotDoc.NextSerialNumber(annotate.SerialArabic)
		v.markAnnotDirty()
		return true
	}
	if v.doc.Redo() {
		v.undoHist = append(v.undoHist, wbUndoStitch)
		v.markDirty()
		return true
	}
	return false
}

// ApplyCrop crops the workbench canvas to rect (in canvas pixels) and translates all annotations
// so they stay editable at their exact visual locations. Fully undoable via Undo().
func (v *WorkbenchView) ApplyCrop(rect image.Rectangle) bool {
	v.commitTextEdit()
	v.finishPolyline()
	hadAnn := v.hasAnnotations()
	if hadAnn {
		v.annotDoc.SaveUndo()
	}
	applied, ok := v.doc.CropCanvas(rect)
	if !ok {
		if hadAnn {
			_ = v.annotDoc.Undo()
		}
		return false
	}
	if hadAnn {
		v.annotDoc.TranslateAll(-float32(applied.Min.X), -float32(applied.Min.Y))
		v.pushHistory(wbUndoCropBoth)
	} else {
		v.pushHistory(wbUndoStitch)
	}
	v.cropMode = false
	v.cropDragging = false
	v.cropHasBox = false
	v.cropRectPx = image.Rectangle{}
	v.markDirty()
	v.markAnnotDirty()
	return true
}

// RenderFinal composites the multi-image layout and all annotations/watermarks at full pixel resolution.
func (v *WorkbenchView) RenderFinal() (*image.NRGBA, error) {
	v.commitTextEdit()
	v.finishPolyline()
	img, err := v.doc.Render()
	if err != nil || img == nil {
		return nil, err
	}
	if v.hasAnnotations() {
		return annotate.Composite(img, v.annotDoc, annotate.RenderOptions{
			IncludeWatermark: true,
			Now:              time.Now(),
		}), nil
	}
	return img, nil
}

// ReleaseGPUBitmaps drops all device-dependent D2D1 bitmaps while keeping the
// CPU stitch document and annotations intact for seamless lazy re-upload.
func (v *WorkbenchView) ReleaseGPUBitmaps() {
	if v == nil {
		return
	}
	com.Release(&v.previewBmp)
	com.Release(&v.dragPreviewBmp)
	for id, bmp := range v.itemBmps {
		com.Release(&bmp)
		delete(v.itemBmps, id)
	}
	v.itemBmpImgs = nil
	v.itemBmpEpoch = 0
	v.annotDirty = true
}

// Release releases GPU bitmap resources and flushes any pending recovery save.
func (v *WorkbenchView) Release() {
	v.commitTextEdit()
	v.saveMu.Lock()
	if v.saveTimer != nil {
		if v.saveTimer.Stop() && v.opts.RecoveryDir != "" {
			_ = v.doc.SaveRecoveryState(v.opts.RecoveryDir)
		}
		v.saveTimer = nil
	}
	v.saveMu.Unlock()
	com.Release(&v.previewBmp)
	com.Release(&v.dragPreviewBmp)
	for id, bmp := range v.itemBmps {
		com.Release(&bmp)
		delete(v.itemBmps, id)
	}
	v.itemBmpImgs = nil
	for _, ed := range v.coordEditors() {
		ed.Close()
	}
}

// AddImages appends images to the workbench and marks preview dirty.
func (v *WorkbenchView) AddImages(imgs ...*image.NRGBA) {
	added := 0
	for _, im := range imgs {
		if im != nil {
			v.doc.AddImage(im, "", "")
			added++
		}
	}
	if added > 0 {
		for i := 0; i < added; i++ {
			v.pushHistory(wbUndoStitch)
		}
		v.markDirty()
	}
}

func decodeImageFile(path string) (*image.NRGBA, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	im, _, err := image.Decode(f)
	if err != nil {
		return nil, err
	}
	return toNRGBA(im), nil
}

// DropFiles takes image files dropped or pasted in: coordinate mode measures the first one
// alone, the other modes add them all. It reports how many it took.
func (v *WorkbenchView) DropFiles(paths []string) int {
	if v.wbMode != wbModeCoords {
		return v.AddFiles(paths)
	}
	for _, p := range paths {
		if im, err := decodeImageFile(p); err == nil {
			v.OpenCoords(im, filepath.Base(p))
			return 1
		}
	}
	return 0
}

// AddFiles decodes image files from disk and appends them to the workbench.
func (v *WorkbenchView) AddFiles(paths []string) int {
	added := 0
	for _, p := range paths {
		im, err := decodeImageFile(p)
		if err != nil {
			continue
		}
		v.doc.AddImage(im, filepath.Base(p), p)
		v.pushHistory(wbUndoStitch)
		added++
	}
	if added > 0 {
		v.markDirty()
	}
	return added
}

func (v *WorkbenchView) markDirty() {
	v.previewDirty = true
	v.baseDirty = true
	v.annotDirty = true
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

func (v *WorkbenchView) markAnnotDirty() {
	v.annotDirty = true
	if v.invalidate != nil {
		v.invalidate()
	}
}

func (v *WorkbenchView) syncTextDraft() {
	if v.draft == nil {
		return
	}
	v.draft.Text = v.textEdit.DisplayString()
	annotate.SyncTextItemBounds(v.draft)
	v.markAnnotDirty()
}

func (v *WorkbenchView) commitTextEdit() {
	if !v.typing {
		return
	}
	if v.lastWin != nil {
		v.lastWin.CancelIME()
		v.lastWin.SetIMEEnabled(false)
	}
	v.textEdit.ClearIME()
	if v.draft != nil {
		finalTxt := v.textEdit.String()
		v.draft.Text = finalTxt
		if strings.TrimSpace(finalTxt) == "" {
			v.annotDoc.Delete(v.draft.ID)
		} else {
			annotate.SyncTextItemBounds(v.draft)
			v.annotDoc.SelectedID = v.draft.ID
		}
	}
	v.typing = false
	v.textPressInBox = false
	v.textDragBox = false
	v.draft = nil
	v.textEdit.SetText("")
	v.markAnnotDirty()
}

func (v *WorkbenchView) startTextEdit(win *host.Window, it *annotate.Item) {
	if it == nil {
		return
	}
	if v.typing && v.draft != nil && v.draft != it {
		v.commitTextEdit()
	}
	v.lastWin = win
	v.annotDoc.SelectedID = it.ID
	v.draft = it
	v.typing = true
	v.textEdit.SetText(it.Text)
	annotate.SyncTextItemBounds(it)
	if win != nil {
		win.SetIMEEnabled(true)
	}
	v.markAnnotDirty()
}

func (v *WorkbenchView) finishPolyline() {
	if !v.polyActive || v.draft == nil {
		return
	}
	pts := v.draft.Points
	// Deduplicate trailing preview/double-click vertex
	for len(pts) > 2 {
		last := pts[len(pts)-1]
		prev := pts[len(pts)-2]
		if math.Hypot(float64(last.X-prev.X), float64(last.Y-prev.Y)) < 3.0 {
			pts = pts[:len(pts)-1]
		} else {
			break
		}
	}
	v.draft.Points = pts
	if len(pts) < 2 || (len(pts) == 2 && math.Hypot(float64(pts[1].X-pts[0].X), float64(pts[1].Y-pts[0].Y)) < 2.0) {
		v.annotDoc.Delete(v.draft.ID)
	}
	v.polyActive = false
	v.drawingAnn = false
	v.draft = nil
	v.annotDoc.SelectedID = 0
	v.markAnnotDirty()
}

func (v *WorkbenchView) selectTool(win *host.Window, kind annotate.ToolKind) {
	v.lastWin = win
	if kind != annotate.ToolNone && v.wbMode == wbModeCoords {
		v.SetMode(0) // the canvas belongs to the coordinate marks in coordinate mode
	}
	v.commitTextEdit()
	v.finishPolyline()
	v.cropMode = false
	v.cropDragging = false
	if v.activeTool == kind && kind != annotate.ToolNone {
		v.activeTool = annotate.ToolNone
	} else {
		v.activeTool = kind
	}
	if v.activeTool == annotate.ToolWatermark {
		if v.annotDoc.Watermark == nil {
			v.annotDoc.SaveUndo()
			v.pushHistory(wbUndoAnnot)
			wm := annotate.DefaultWatermarkSpec()
			wm.Text = v.wmEd.Text()
			if strings.TrimSpace(wm.Text) == "" {
				wm.Text = "SnipGlyph $yyyy-MM-dd$"
				v.wmEd.SetText(wm.Text)
			}
			wm.Color = v.toolColor
			v.annotDoc.Watermark = &wm
			v.annotDirty = true
		} else if v.wmEd.Text() != v.annotDoc.Watermark.Text {
			v.wmEd.SetText(v.annotDoc.Watermark.Text)
		}
		if win != nil {
			v.wmEd.Focus(win, true, theme.Current().ReducedMotion)
		}
	} else if win != nil {
		v.wmEd.Focus(win, false, true)
	}
	if v.invalidate != nil {
		v.invalidate()
	}
}

func (v *WorkbenchView) toCanvasPt(x, y float32) (annotate.Pt, bool) {
	if v.previewRect.Empty() || v.previewScale <= 0 || !v.previewRect.Contains(x, y) {
		return annotate.Pt{}, false
	}
	return annotate.Pt{
		X: (x - v.previewRect.X) / v.previewScale,
		Y: (y - v.previewRect.Y) / v.previewScale,
	}, true
}

func (v *WorkbenchView) toCanvasUnclamped(x, y float32) annotate.Pt {
	if v.previewRect.Empty() || v.previewScale <= 0 {
		return annotate.Pt{X: x, Y: y}
	}
	return annotate.Pt{
		X: (x - v.previewRect.X) / v.previewScale,
		Y: (y - v.previewRect.Y) / v.previewScale,
	}
}

func (v *WorkbenchView) toDIPBox(b annotate.RectF, padDIP float32) gfx.Rect {
	sc := max(0.001, v.previewScale)
	return gfx.Rect{
		X: v.previewRect.X + b.X*sc - padDIP,
		Y: v.previewRect.Y + b.Y*sc - padDIP,
		W: b.W*sc + padDIP*2,
		H: b.H*sc + padDIP*2,
	}
}

func (v *WorkbenchView) gizmoTolsInBase() (float32, float32) {
	inv := 1.0 / max(0.01, v.previewScale)
	return 8.5 * inv, 6.5 * inv
}

func (v *WorkbenchView) computeHotGizmo(x, y float32) annotate.GizmoPart {
	if v.previewRect.Empty() || v.previewScale <= 0 || v.cropMode {
		return annotate.GizmoNone
	}
	pt := v.toCanvasUnclamped(x, y)
	cTol, bTol := v.gizmoTolsInBase()
	if v.typing && v.draft != nil {
		box := annotate.ItemGizmoBounds(v.draft)
		padD := float32(1.5)
		if v.draft.TextBg {
			padD = 3.0
		}
		if annotate.HitTestGizmoDeleteDIP(v.toDIPBox(box, padD), 1.0, v.previewRect.Y, x, y) {
			return annotate.GizmoDelete
		}
		return annotate.HitTestGizmo(box, pt.X, pt.Y, cTol, bTol)
	}
	if !v.drawingAnn && !v.polyActive {
		if sel := v.annotDoc.Selected(); sel != nil {
			box := annotate.ItemGizmoBounds(sel)
			if annotate.HitTestGizmoDeleteDIP(v.toDIPBox(box, 4.0), 1.0, v.previewRect.Y, x, y) {
				return annotate.GizmoDelete
			}
			return annotate.HitTestGizmo(box, pt.X, pt.Y, cTol, bTol)
		}
	}
	return annotate.GizmoNone
}

// HandleEvent processes mouse and keyboard interactions within bounds `area`.
func (v *WorkbenchView) HandleEvent(ev host.Event, area gfx.Rect) {
	_, _ = v.HandleEventWithWin(nil, ev, area)
}

// HandleEventWithWin processes mouse/keyboard/IME events, sets live cursors when win != nil,
// and returns accurate (consumed, dirty) flags so embedded Workspace avoids idle repaint thrash.
func (v *WorkbenchView) HandleEventWithWin(win *host.Window, ev host.Event, area gfx.Rect) (consumed, dirty bool) {
	v.lastWin = win
	curTh := theme.Current()
	now := time.Now()

	// 1. Watermark text editor gets first priority when active
	if v.activeTool == annotate.ToolWatermark && !v.wmEd.Bounds().Empty() {
		if c, d := v.wmEd.HandleEvent(win, ev, curTh); c || d {
			if d && v.invalidate != nil {
				v.invalidate()
			}
			if c {
				if ev.Kind == host.EventMouseMove {
					wmTip, wmR, _ := v.wmEd.TrailingTip()
					v.tip.SetTarget(wmTip, wmR, now) // "" takes a button's tooltip down
				} else if ev.Kind == host.EventMouseDown || ev.Kind == host.EventMouseLeave || ev.Kind == host.EventKeyDown {
					v.tip.Dismiss()
				}
				return true, d
			}
		}
	}

	// 2. Inline Chinese IME & text editing on canvas
	switch ev.Kind {
	case host.EventChar:
		if v.typing && v.draft != nil && ev.Rune >= 0x20 {
			v.textEdit.InsertChar(ev.Rune)
			v.syncTextDraft()
			return true, true
		}
	case host.EventIMECommit:
		if v.typing && v.draft != nil {
			v.textEdit.CommitIME(ev.Text)
			v.syncTextDraft()
			return true, true
		}
	case host.EventIMEUpdate:
		if v.typing && v.draft != nil {
			v.textEdit.UpdateIME(ev.Text, ev.CursorPos)
			v.syncTextDraft()
			return true, true
		}
	case host.EventIMEEnd:
		if v.typing && v.draft != nil {
			v.textEdit.ClearIME()
			v.syncTextDraft()
			return true, true
		}
	}

	th := theme.Current()
	if v.modeSeg != nil && !v.modeSeg.Bounds.Empty() {
		if c, d := v.modeSeg.HandleEvent(win, ev, th); c {
			return true, true
		} else if d {
			dirty = true
		}
	}
	if v.wbMode == 1 {
		if c, d := v.handleSplitCanvasEvent(win, ev); c {
			return true, true
		} else if d {
			dirty = true
		}
	}
	if v.wbMode == wbModeCoords {
		if c, d := v.handleCoordsEvent(win, ev, th, now); c {
			return true, true
		} else if d {
			dirty = true
		}
	}
	switch ev.Kind {
	case host.EventKeyDown:
		if v.typing && v.draft != nil {
			switch ev.VK {
			case 0x1B: // Esc
				v.commitTextEdit()
				return true, true
			case 0x0D: // Enter
				if ev.Mods.Shift {
					v.textEdit.InsertNewline()
					v.syncTextDraft()
				} else {
					v.commitTextEdit()
				}
				return true, true
			case 0x08:
				if v.textEdit.Backspace() {
					v.syncTextDraft()
				}
				return true, true
			case 0x2E:
				if v.textEdit.Delete() {
					v.syncTextDraft()
				}
				return true, true
			case 0x25:
				v.textEdit.MoveLeft()
				v.markAnnotDirty()
				return true, true
			case 0x27:
				v.textEdit.MoveRight()
				v.markAnnotDirty()
				return true, true
			case 0x24:
				v.textEdit.MoveHome()
				v.markAnnotDirty()
				return true, true
			case 0x23:
				v.textEdit.MoveEnd()
				v.markAnnotDirty()
				return true, true
			case 'V':
				if ev.Mods.Ctrl {
					if txt, err := winclip.Text(context.Background()); err == nil && txt != "" {
						v.textEdit.Paste(txt)
						v.syncTextDraft()
					}
				}
				return true, true
			}
			return true, false
		}

		if ev.VK == 0x1B { // Esc
			if v.polyActive {
				v.finishPolyline()
				return true, true
			}
			if v.cropMode {
				v.cropMode = false
				v.cropDragging = false
				v.cropHasBox = false
				if v.invalidate != nil {
					v.invalidate()
				}
				return true, true
			}
			if v.annotDoc.SelectedID != 0 {
				v.annotDoc.SelectedID = 0
				if v.invalidate != nil {
					v.invalidate()
				}
				return true, true
			}
			if v.activeTool != annotate.ToolNone {
				v.selectTool(win, annotate.ToolNone)
				return true, true
			}
		}
		if ev.VK == 0x0D { // Enter
			if v.polyActive {
				v.finishPolyline()
				return true, true
			}
			if v.cropMode && v.cropHasBox {
				if v.ApplyCrop(v.cropRectPx) {
					return true, true
				}
			}
		}

		if ev.Mods.Ctrl {
			switch ev.VK {
			case 'V':
				v.pasteFromClipboard()
				return true, true
			case 'Z':
				if v.Undo() {
					return true, true
				}
			case 'Y':
				if v.Redo() {
					return true, true
				}
			case 'C':
				v.exportCopy()
				return true, false
			case 'S':
				v.exportSave()
				return true, false
			}
		} else if ev.VK == 0x2E || ev.VK == 0x08 { // Delete / Backspace
			if v.annotDoc.SelectedID != 0 && v.annotDoc.DeleteSelected() {
				v.pushHistory(wbUndoAnnot)
				v.serialNext = v.annotDoc.NextSerialNumber(annotate.SerialArabic)
				v.markAnnotDirty()
				return true, true
			}
			if ev.VK == 0x2E {
				v.deleteSelected()
				return true, true
			}
		} else if !ev.Mods.Alt && !v.wmEd.Focused() {
			switch ev.VK {
			case '1':
				v.selectTool(win, annotate.ToolGeometry)
				return true, true
			case '2':
				v.selectTool(win, annotate.ToolArrow)
				return true, true
			case '3':
				v.selectTool(win, annotate.ToolBrokenLine)
				return true, true
			case '4':
				v.selectTool(win, annotate.ToolSerial)
				return true, true
			case '5':
				v.selectTool(win, annotate.ToolPencil)
				return true, true
			case '6':
				v.selectTool(win, annotate.ToolHighlighter)
				return true, true
			case '7':
				v.selectTool(win, annotate.ToolMosaic)
				return true, true
			case '8':
				v.selectTool(win, annotate.ToolText)
				return true, true
			case '9':
				v.selectTool(win, annotate.ToolEraser)
				return true, true
			case '0':
				v.selectTool(win, annotate.ToolSpotlight)
				return true, true
			}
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
		if v.previewRect.Contains(ev.X, ev.Y) && (v.activeTool != annotate.ToolNone || v.annotDoc.Selected() != nil) {
			step := float32(1)
			if ev.WheelDelta < 0 {
				step = -1
			}
			if v.activeTool == annotate.ToolText || (v.annotDoc.Selected() != nil && v.annotDoc.Selected().Tool == annotate.ToolText) {
				v.fontSize = max(10, min(96, v.fontSize+step*2))
				if v.draft != nil && v.draft.Tool == annotate.ToolText {
					v.draft.FontSize = v.fontSize
					annotate.SyncTextItemBounds(v.draft)
					v.markAnnotDirty()
				} else if sel := v.annotDoc.Selected(); sel != nil && sel.Tool == annotate.ToolText {
					sel.FontSize = v.fontSize
					annotate.SyncTextItemBounds(sel)
					v.markAnnotDirty()
				}
			} else {
				v.strokeW = max(1, min(32, v.strokeW+step))
				if sel := v.annotDoc.Selected(); sel != nil && sel.Tool != annotate.ToolText {
					sel.StrokeWidth = v.strokeW
					v.markAnnotDirty()
				} else if v.invalidate != nil {
					v.invalidate()
				}
			}
			return true, true
		}

	case host.EventMouseDoubleClick:
		if ev.Button == host.ButtonLeft {
			if v.polyActive {
				v.finishPolyline()
				return true, true
			}
			if pt, ok := v.toCanvasPt(ev.X, ev.Y); ok {
				if hit := v.annotDoc.HitTestText(pt.X, pt.Y); hit != nil {
					v.activeTool = annotate.ToolText
					v.startTextEdit(win, hit)
					return true, true
				}
			}
		}

	case host.EventMouseMove:
		pt := v.toCanvasUnclamped(ev.X, ev.Y)
		if v.cropMode && v.cropDragging {
			caps := v.doc.Capabilities()
			x0 := max(0, min(caps.Width, int(math.Round(float64(v.cropStartPt.X)))))
			y0 := max(0, min(caps.Height, int(math.Round(float64(v.cropStartPt.Y)))))
			x1 := max(0, min(caps.Width, int(math.Round(float64(pt.X)))))
			y1 := max(0, min(caps.Height, int(math.Round(float64(pt.Y)))))
			v.cropRectPx = image.Rect(x0, y0, x1, y1).Canon()
			v.cropHasBox = v.cropRectPx.Dx() >= 2 && v.cropRectPx.Dy() >= 2
			if v.invalidate != nil {
				v.invalidate()
			}
			return true, true
		}
		if v.resizingPart.IsCorner() && v.resizeOrigItem != nil {
			var target *annotate.Item
			if v.typing && v.draft != nil {
				target = v.draft
			} else {
				target = v.annotDoc.Selected()
			}
			if target != nil {
				annotate.ScaleItemFromCorner(v.resizeOrigItem, target, v.resizingPart, v.resizeOrigBox, pt)
				if target.Tool == annotate.ToolText {
					v.fontSize = target.FontSize
				}
				v.markAnnotDirty()
			}
			return true, true
		}
		if v.textPressInBox && v.typing && v.draft != nil {
			if !v.textDragBox && math.Hypot(float64(pt.X-v.pressPt.X), float64(pt.Y-v.pressPt.Y)) >= 3.0 {
				v.annotDoc.SaveUndo()
				v.pushHistory(wbUndoAnnot)
				v.textDragBox = true
			}
			if v.textDragBox {
				v.draft.Translate(pt.X-v.moveLastPt.X, pt.Y-v.moveLastPt.Y)
				v.moveLastPt = pt
				v.markAnnotDirty()
			}
			return true, true
		}
		if v.movingAnn {
			if sel := v.annotDoc.Selected(); sel != nil {
				sel.Translate(pt.X-v.moveLastPt.X, pt.Y-v.moveLastPt.Y)
				v.moveLastPt = pt
				v.markAnnotDirty()
			}
			return true, true
		}
		if v.polyActive && v.draft != nil && len(v.draft.Points) >= 2 {
			v.draft.Points[len(v.draft.Points)-1] = pt
			v.markAnnotDirty()
			return true, true
		}
		if v.drawingAnn && v.draft != nil {
			switch v.draft.Tool {
			case annotate.ToolPencil, annotate.ToolEraser:
				v.draft.Points = append(v.draft.Points, pt)
				v.draft.End = pt
			case annotate.ToolHighlighter:
				if v.draft.HighlighterMode == annotate.HighlighterRect {
					v.draft.Rect = annotate.RectF{X: v.draft.Start.X, Y: v.draft.Start.Y, W: pt.X - v.draft.Start.X, H: pt.Y - v.draft.Start.Y}
				} else {
					v.draft.Points = append(v.draft.Points, pt)
					v.draft.End = pt
				}
			case annotate.ToolMosaic:
				if v.draft.MosaicBrush {
					v.draft.Points = append(v.draft.Points, pt)
				} else {
					v.draft.Rect = annotate.RectF{X: v.draft.Start.X, Y: v.draft.Start.Y, W: pt.X - v.draft.Start.X, H: pt.Y - v.draft.Start.Y}
				}
			case annotate.ToolBrokenLine:
				if len(v.draft.Points) >= 2 {
					v.draft.Points[len(v.draft.Points)-1] = pt
				}
			case annotate.ToolArrow:
				v.draft.End = pt
			case annotate.ToolMagnifier:
				v.draft.Rect = annotate.RectF{X: v.draft.Start.X, Y: v.draft.Start.Y, W: pt.X - v.draft.Start.X, H: pt.Y - v.draft.Start.Y}
				r := v.draft.Rect.Normalized()
				v.draft.LensCenter = annotate.Pt{X: r.X + r.W*0.5, Y: r.Y + r.H*0.5}
			case annotate.ToolSerial:
				if math.Hypot(float64(pt.X-v.draft.Start.X), float64(pt.Y-v.draft.Start.Y)) > 16 {
					v.draft.HasArrow = true
					v.draft.ArrowTip = pt
				} else {
					v.draft.HasArrow = false
				}
			default:
				v.draft.Rect = annotate.RectF{X: v.draft.Start.X, Y: v.draft.Start.Y, W: pt.X - v.draft.Start.X, H: pt.Y - v.draft.Start.Y}
			}
			v.markAnnotDirty()
			return true, true
		}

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
		var hovTip string
		var hovRect gfx.Rect
		cur := host.CursorArrow
		for _, h := range v.hits {
			if h.rect.Contains(ev.X, ev.Y) {
				v.hot = fmt.Sprintf("%s:%d", h.id, h.idx)
				hovTip = h.tip
				hovRect = h.rect
				cur = host.CursorHand
				break
			}
		}
		if v.hot == "" {
			for _, sw := range v.swatchHits {
				if sw.rect.Contains(ev.X, ev.Y) {
					cur = host.CursorHand
					break
				}
			}
		}
		v.tip.SetTarget(hovTip, hovRect, now)

		newGizmo := v.computeHotGizmo(ev.X, ev.Y)
		gizmoChanged := newGizmo != v.hotGizmo
		v.hotGizmo = newGizmo

		if v.hot == "" && v.previewRect.Contains(ev.X, ev.Y) && v.previewScale > 0 {
			switch newGizmo {
			case annotate.GizmoDelete:
				cur = host.CursorHand
			case annotate.GizmoNW, annotate.GizmoSE:
				cur = host.CursorSizeNWSE
			case annotate.GizmoNE, annotate.GizmoSW:
				cur = host.CursorSizeNESW
			case annotate.GizmoBorder:
				cur = host.CursorSizeAll
			case annotate.GizmoInside:
				if v.typing && v.draft != nil && (len(v.textEdit.Runes) > 0 || v.textEdit.IMEComp != "") && !ev.Mods.Alt {
					cur = host.CursorIBeam
				} else {
					cur = host.CursorSizeAll
				}
			default:
				if v.cropMode {
					cur = host.CursorCross
				} else if v.hasAnnotations() && v.annotDoc.HitTest(pt.X, pt.Y, v.activeTool, annotate.HighlighterLine, false, false) != nil {
					cur = host.CursorSizeAll
				} else if v.activeTool == annotate.ToolText {
					cur = host.CursorIBeam
				} else if v.activeTool != annotate.ToolNone {
					cur = host.CursorCross
				} else {
					cx, cy := float64(pt.X), float64(pt.Y)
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
			}
		}
		if win != nil {
			win.SetCursor(cur)
		}
		if v.hot != old || gizmoChanged {
			if v.invalidate != nil {
				v.invalidate()
			}
			return false, true
		}
		return false, false

	case host.EventMouseLeave:
		v.tip.Dismiss()
		if v.hot != "" || v.hotGizmo != annotate.GizmoNone {
			v.hot = ""
			v.hotGizmo = annotate.GizmoNone
			if v.invalidate != nil {
				v.invalidate()
			}
			return false, true
		}

	case host.EventMouseUp:
		if v.cropMode && v.cropDragging && ev.Button == host.ButtonLeft {
			v.cropDragging = false
			if win != nil {
				win.ReleaseCapture()
			}
			if v.invalidate != nil {
				v.invalidate()
			}
			return true, true
		}
		if v.resizingPart != annotate.GizmoNone && ev.Button == host.ButtonLeft {
			v.resizingPart = annotate.GizmoNone
			v.resizeOrigItem = nil
			if win != nil {
				win.ReleaseCapture()
			}
			v.markAnnotDirty()
			return true, true
		}
		if v.textPressInBox && ev.Button == host.ButtonLeft {
			v.textPressInBox = false
			v.textDragBox = false
			if win != nil {
				win.ReleaseCapture()
			}
			v.markAnnotDirty()
			return true, true
		}
		if v.movingAnn && ev.Button == host.ButtonLeft {
			pt := v.toCanvasUnclamped(ev.X, ev.Y)
			moved := math.Hypot(float64(pt.X-v.pressPt.X), float64(pt.Y-v.pressPt.Y))
			wasSel := v.wasAnnSelected
			v.movingAnn = false
			v.wasAnnSelected = false
			if win != nil {
				win.ReleaseCapture()
			}
			if wasSel && moved < 3.0 {
				if sel := v.annotDoc.Selected(); sel != nil && sel.Tool == annotate.ToolText {
					v.startTextEdit(win, sel)
					return true, true
				}
			}
			v.markAnnotDirty()
			return true, true
		}
		if v.drawingAnn && !v.polyActive && ev.Button == host.ButtonLeft {
			v.drawingAnn = false
			v.draft = nil
			v.annotDoc.SelectedID = 0
			if win != nil {
				win.ReleaseCapture()
			}
			v.markAnnotDirty()
			return true, true
		}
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
		if ev.Button == host.ButtonRight {
			if v.polyActive {
				v.finishPolyline()
				return true, true
			}
			if v.typing {
				v.commitTextEdit()
				return true, true
			}
			if v.cropMode {
				v.cropMode = false
				v.cropDragging = false
				v.cropHasBox = false
				if v.invalidate != nil {
					v.invalidate()
				}
				return true, true
			}
			if v.annotDoc.SelectedID != 0 {
				v.annotDoc.SelectedID = 0
				if v.invalidate != nil {
					v.invalidate()
				}
				return true, true
			}
			if v.activeTool != annotate.ToolNone {
				v.selectTool(win, annotate.ToolNone)
				return true, true
			}
			return false, false
		}
		if ev.Button != host.ButtonLeft {
			return false, false
		}

		// UI buttons & color swatches
		for _, h := range v.hits {
			if h.rect.Contains(ev.X, ev.Y) {
				v.tip.Dismiss()
				v.invokeHit(win, h)
				return true, true
			}
		}
		for _, sw := range v.swatchHits {
			if sw.rect.Contains(ev.X, ev.Y) {
				if v.activeTool == annotate.ToolHighlighter {
					v.hlColor = sw.col
				} else {
					v.toolColor = sw.col
					if v.activeTool == annotate.ToolWatermark && v.annotDoc.Watermark != nil {
						v.annotDoc.Watermark.Color = sw.col
						v.annotDirty = true
					}
				}
				if v.typing && v.draft != nil {
					v.draft.Color = sw.col
					v.annotDirty = true
				} else if sel := v.annotDoc.Selected(); sel != nil {
					sel.Color = sw.col
					v.annotDirty = true
				}
				if v.invalidate != nil {
					v.invalidate()
				}
				return true, true
			}
		}

		if v.previewRect.Contains(ev.X, ev.Y) && v.previewScale > 0 {
			pt := v.toCanvasUnclamped(ev.X, ev.Y)

			// A. Interactive Canvas Crop Drag
			if v.cropMode {
				v.cropStartPt = pt
				x0 := int(math.Round(float64(pt.X)))
				y0 := int(math.Round(float64(pt.Y)))
				v.cropRectPx = image.Rect(x0, y0, x0, y0)
				v.cropHasBox = false
				v.cropDragging = true
				if win != nil {
					win.SetCapture()
				}
				return true, true
			}

			// B. Multi-segment polyline continuation click
			if v.polyActive && v.draft != nil {
				v.draft.Points = append(v.draft.Points, pt)
				v.markAnnotDirty()
				return true, true
			}

			// C. Gizmo delete ('×') & 4-corner resize handles
			cTol, bTol := v.gizmoTolsInBase()
			if v.typing && v.draft != nil {
				box := annotate.ItemGizmoBounds(v.draft)
				padD := float32(1.5)
				if v.draft.TextBg {
					padD = 3.0
				}
				if annotate.HitTestGizmoDeleteDIP(v.toDIPBox(box, padD), 1.0, v.previewRect.Y, ev.X, ev.Y) {
					id := v.draft.ID
					v.typing = false
					v.draft = nil
					v.textEdit.SetText("")
					if win != nil {
						win.SetIMEEnabled(false)
					}
					v.annotDoc.Delete(id)
					v.hotGizmo = annotate.GizmoNone
					v.markAnnotDirty()
					return true, true
				}
				part := annotate.HitTestGizmo(box, pt.X, pt.Y, cTol, bTol)
				if part.IsCorner() {
					v.annotDoc.SaveUndo()
					v.pushHistory(wbUndoAnnot)
					v.resizingPart = part
					v.resizeOrigItem = v.draft.Clone()
					v.resizeOrigBox = box
					if win != nil {
						win.SetCapture()
					}
					return true, true
				}
				if part == annotate.GizmoBorder || part == annotate.GizmoInside {
					v.textPressInBox = true
					v.textDragBox = part == annotate.GizmoBorder || (len(v.textEdit.Runes) == 0 && v.textEdit.IMEComp == "") || ev.Mods.Alt
					if v.textDragBox {
						v.annotDoc.SaveUndo()
						v.pushHistory(wbUndoAnnot)
					}
					v.pressPt = pt
					v.moveLastPt = pt
					if win != nil {
						win.SetCapture()
					}
					return true, true
				}
				v.commitTextEdit()
			} else if !v.drawingAnn {
				if sel := v.annotDoc.Selected(); sel != nil {
					box := annotate.ItemGizmoBounds(sel)
					if annotate.HitTestGizmoDeleteDIP(v.toDIPBox(box, 4.0), 1.0, v.previewRect.Y, ev.X, ev.Y) {
						v.annotDoc.DeleteSelected()
						v.pushHistory(wbUndoAnnot)
						v.serialNext = v.annotDoc.NextSerialNumber(annotate.SerialArabic)
						v.hotGizmo = annotate.GizmoNone
						v.markAnnotDirty()
						return true, true
					}
					part := annotate.HitTestGizmo(box, pt.X, pt.Y, cTol, bTol)
					if part.IsCorner() {
						v.annotDoc.SaveUndo()
						v.pushHistory(wbUndoAnnot)
						v.resizingPart = part
						v.resizeOrigItem = sel.Clone()
						v.resizeOrigBox = box
						if win != nil {
							win.SetCapture()
						}
						return true, true
					}
				}
			}

			if v.activeTool == annotate.ToolWatermark {
				if win != nil {
					v.wmEd.Focus(win, true, curTh.ReducedMotion)
				}
				if v.invalidate != nil {
					v.invalidate()
				}
				return true, true
			}

			// D. Select / Drag existing annotation
			if v.hasAnnotations() {
				if hit := v.annotDoc.HitTest(pt.X, pt.Y, v.activeTool, annotate.HighlighterLine, false, false); hit != nil {
					if ev.Mods.Alt {
						if dup := v.annotDoc.DuplicateAltDrag(hit.ID, 12, 12); dup != nil {
							v.pushHistory(wbUndoAnnot)
							v.annotDoc.SelectedID = dup.ID
							v.movingAnn = true
							v.moveLastPt = pt
							if win != nil {
								win.SetCapture()
							}
							v.markAnnotDirty()
							return true, true
						}
					}
					v.wasAnnSelected = (v.annotDoc.SelectedID == hit.ID)
					v.pressPt = pt
					v.annotDoc.SelectedID = hit.ID
					v.annotDoc.SaveUndo()
					v.pushHistory(wbUndoAnnot)
					v.movingAnn = true
					v.moveLastPt = pt
					if win != nil {
						win.SetCapture()
					}
					v.markAnnotDirty()
					return true, true
				}
			}

			hadAnnSel := v.annotDoc.SelectedID != 0
			v.annotDoc.SelectedID = 0

			// E. Create new annotation when an annotation tool is active
			if v.activeTool != annotate.ToolNone {
				if v.activeTool == annotate.ToolText {
					if hadAnnSel {
						if v.invalidate != nil {
							v.invalidate()
						}
						return true, true
					}
					tw, tht := annotate.MeasureTextBounds("", v.fontSize, v.textBold, v.textBg, 4)
					it := &annotate.Item{
						Tool:          annotate.ToolText,
						Color:         v.toolColor,
						Opacity:       1,
						Rect:          annotate.RectF{X: pt.X, Y: pt.Y, W: tw, H: tht},
						FontName:      "Microsoft YaHei UI",
						FontSize:      v.fontSize,
						Bold:          v.textBold,
						TextBg:        v.textBg,
						TextBgCol:     annotate.Color{R: 20, G: 22, B: 28, A: 255},
						TextBgOpacity: 0.82,
						Wrap:          annotate.WrapWordOrAnywhere,
					}
					v.annotDoc.Add(it)
					v.pushHistory(wbUndoAnnot)
					v.startTextEdit(win, it)
					return true, true
				}

				col := v.toolColor
				if v.activeTool == annotate.ToolHighlighter {
					col = v.hlColor
				}
				shape := v.geoShape
				if v.activeTool == annotate.ToolSpotlight {
					shape = v.spotShape
				}
				it := &annotate.Item{
					Tool:            v.activeTool,
					Color:           col,
					Opacity:         1,
					Start:           pt,
					End:             pt,
					Rect:            annotate.RectF{X: pt.X, Y: pt.Y},
					StrokeWidth:     v.strokeW,
					GeoShape:        shape,
					Filled:          v.geoFilled && v.activeTool == annotate.ToolGeometry,
					ArrowShape:      annotate.ArrowSolid,
					RoundJoin:       true,
					RoundCap:        true,
					SmoothStroke:    true,
					HighlighterMode: annotate.HighlighterLine,
					Blend:           annotate.BlendMultiply,
					SerialFormat:    annotate.SerialArabic,
					SerialStyle:     v.serialStyle,
					SerialNumber:    v.serialNext,
					SerialSize:      28,
					MosaicMode:      v.mosaicMode,
					MosaicBrush:     v.mosaicBrush,
					MosaicStrength:  16,
					EraserBrush:     true,
					MagShape:        annotate.ShapeEllipse,
					MagZoom:         2.0,
					LensCenter:      pt,
					MagEraseMarks:   true,
					MagAntiAlias:    true,
				}
				switch v.activeTool {
				case annotate.ToolPencil, annotate.ToolEraser, annotate.ToolHighlighter:
					it.Points = []annotate.Pt{pt}
					if v.activeTool == annotate.ToolEraser {
						it.StrokeWidth = max(14, v.strokeW*3)
					} else if v.activeTool == annotate.ToolHighlighter {
						it.StrokeWidth = max(16, v.strokeW*4)
					}
				case annotate.ToolMosaic:
					if v.mosaicBrush {
						it.Points = []annotate.Pt{pt}
						it.StrokeWidth = max(14, v.strokeW*3)
					}
				case annotate.ToolBrokenLine:
					it.Points = []annotate.Pt{pt, pt}
					it.SmoothStroke = false
				case annotate.ToolSerial:
					v.serialNext++
				}
				v.annotDoc.Add(it)
				v.pushHistory(wbUndoAnnot)
				v.draft = it
				v.drawingAnn = true
				if v.activeTool == annotate.ToolBrokenLine && v.polyMode {
					v.polyActive = true
				} else if win != nil {
					win.SetCapture()
				}
				v.markAnnotDirty()
				return true, true
			}

			// F. Default Layout / Gap / Freeform Move mode
			cx, cy := float64(pt.X), float64(pt.Y)
			if v.doc.Layout != LayoutFree {
				for _, gh := range v.doc.GapHandles {
					if int(cx) >= gh.Rect.Min.X && int(cx) <= gh.Rect.Max.X && int(cy) >= gh.Rect.Min.Y && int(cy) <= gh.Rect.Max.Y {
						v.doc.BeginUndoSnapshot()
						v.pushHistory(wbUndoStitch)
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
					v.doc.pushUndoLocked()
					v.pushHistory(wbUndoStitch)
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
				return hit != nil, hit != nil || hadAnnSel
			}
			if hadAnnSel && v.invalidate != nil {
				v.invalidate()
				return true, true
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
		if v.wbMode == wbModeCoords {
			v.OpenCoords(rc.Image, "")
			return
		}
		v.AddImages(rc.Image)
	} else if len(rc.Files) > 0 {
		v.DropFiles(rc.Files)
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
		if v.doc.RemoveByID(id) {
			v.pushHistory(wbUndoStitch)
		}
	}
	if len(ids) > 0 {
		v.markDirty()
	}
}

// openMoreTools drops the toolbar's overflow menu below its "more" button.
func (v *WorkbenchView) openMoreTools(win *host.Window) {
	if win == nil || len(v.moreTools) == 0 {
		return
	}
	items := make([]widget.MenuItem, len(v.moreTools))
	for i, it := range v.moreTools {
		h := v.moreHits[i]
		it.OnClick = func() {
			v.invokeHit(win, h)
			if v.invalidate != nil {
				v.invalidate()
			}
		}
		items[i] = it
	}
	b := win.BoundsPx()
	scale := float32(win.DPI()) / 96
	if scale <= 0 {
		scale = 1
	}
	pt := image.Pt(b.Min.X+int(math.Round(float64(v.moreRect.X*scale))), b.Min.Y+int(math.Round(float64((v.moreRect.Bottom()+4)*scale))))
	_ = widget.ShowPopupMenu(pt, items, nil)
}

func (v *WorkbenchView) invokeHit(win *host.Window, h uiHit) {
	switch h.id {
	case "import":
		if p, ok, _ := save.ShowOpenFileDialog("", i18n.Tr("导入图片到工作台"), i18n.Tr("图片文件 (*.png;*.jpg;*.jpeg;*.bmp;*.gif;*.webp)"), "*.png;*.jpg;*.jpeg;*.bmp;*.gif;*.webp"); ok && p != "" {
			v.DropFiles([]string{p})
		}
	case "paste":
		v.pasteFromClipboard()
	case "layers_toggle":
		v.doc.mu.Lock()
		n := len(v.doc.Items)
		v.doc.mu.Unlock()
		shown := v.layersPref > 0 || (v.layersPref == 0 && n >= 2)
		v.layersPref = 1
		if shown {
			v.layersPref = -1
		}
		if v.invalidate != nil {
			v.invalidate()
		}
	case "tools_more":
		v.openMoreTools(win)
	case "clear":
		v.commitTextEdit()
		v.finishPolyline()
		v.layerScroll = 0
		v.doc = NewDocument()
		v.annotDoc = annotate.NewDocument()
		v.undoHist = nil
		v.redoHist = nil
		v.serialNext = 1
		v.cropMode = false
		v.cropHasBox = false
		ClearRecoveryState(v.opts.RecoveryDir)
		v.markDirty()
	case "tool_select":
		v.selectTool(win, annotate.ToolNone)
	case "tool_crop":
		v.commitTextEdit()
		v.finishPolyline()
		if v.wbMode == wbModeCoords {
			v.SetMode(0) // the canvas belongs to the coordinate marks in coordinate mode
		}
		v.activeTool = annotate.ToolNone
		v.cropMode = !v.cropMode
		v.cropDragging = false
		if !v.cropMode {
			v.cropHasBox = false
		}
		if win != nil {
			v.wmEd.Focus(win, false, true)
		}
		if v.invalidate != nil {
			v.invalidate()
		}
	case "crop_apply":
		if v.cropMode && v.cropHasBox {
			v.ApplyCrop(v.cropRectPx)
		}
	case "crop_cancel":
		v.cropMode = false
		v.cropDragging = false
		v.cropHasBox = false
		if v.invalidate != nil {
			v.invalidate()
		}
	case "xf_rot_l":
		v.commitTextEdit()
		if v.doc.TransformCanvasOrSelected(TransformRotateCCW) {
			v.pushHistory(wbUndoStitch)
			v.markDirty()
		}
	case "xf_rot_r":
		v.commitTextEdit()
		if v.doc.TransformCanvasOrSelected(TransformRotateCW) {
			v.pushHistory(wbUndoStitch)
			v.markDirty()
		}
	case "xf_flip_h":
		v.commitTextEdit()
		if v.doc.TransformCanvasOrSelected(TransformFlipH) {
			v.pushHistory(wbUndoStitch)
			v.markDirty()
		}
	case "tool_ann":
		v.selectTool(win, annotate.ToolKind(h.idx))
	case "wb_undo":
		v.Undo()
	case "wb_redo":
		v.Redo()
	case "wb_clear_ann":
		v.commitTextEdit()
		v.finishPolyline()
		if v.hasAnnotations() {
			v.annotDoc.ClearAllUndoable()
			v.pushHistory(wbUndoAnnot)
			v.serialNext = 1
			v.markAnnotDirty()
		}
	case "wb_view":
		v.exportView()
	case "st_geo_shape":
		if v.geoShape == annotate.ShapeRect {
			v.geoShape = annotate.ShapeEllipse
		} else {
			v.geoShape = annotate.ShapeRect
		}
		if sel := v.annotDoc.Selected(); sel != nil && sel.Tool == annotate.ToolGeometry {
			sel.GeoShape = v.geoShape
			v.markAnnotDirty()
		} else if v.invalidate != nil {
			v.invalidate()
		}
	case "st_geo_fill":
		v.geoFilled = !v.geoFilled
		if sel := v.annotDoc.Selected(); sel != nil && sel.Tool == annotate.ToolGeometry {
			sel.Filled = v.geoFilled
			v.markAnnotDirty()
		} else if v.invalidate != nil {
			v.invalidate()
		}
	case "st_poly":
		v.finishPolyline()
		v.polyMode = !v.polyMode
		if v.invalidate != nil {
			v.invalidate()
		}
	case "st_spot_shape":
		if v.spotShape == annotate.ShapeEllipse {
			v.spotShape = annotate.ShapeRect
		} else {
			v.spotShape = annotate.ShapeEllipse
		}
		if sel := v.annotDoc.Selected(); sel != nil && sel.Tool == annotate.ToolSpotlight {
			sel.GeoShape = v.spotShape
			v.markAnnotDirty()
		} else if v.invalidate != nil {
			v.invalidate()
		}
	case "st_mosaic_mode":
		if v.mosaicMode == annotate.MosaicPixelate {
			v.mosaicMode = annotate.MosaicBlur
		} else {
			v.mosaicMode = annotate.MosaicPixelate
		}
		if sel := v.annotDoc.Selected(); sel != nil && sel.Tool == annotate.ToolMosaic {
			sel.MosaicMode = v.mosaicMode
			v.markAnnotDirty()
		} else if v.invalidate != nil {
			v.invalidate()
		}
	case "st_mosaic_brush":
		v.mosaicBrush = !v.mosaicBrush
		if v.invalidate != nil {
			v.invalidate()
		}
	case "st_ser_style":
		switch v.serialStyle {
		case annotate.SerialSolidCircle:
			v.serialStyle = annotate.SerialHollowCircle
		case annotate.SerialHollowCircle:
			v.serialStyle = annotate.SerialRoundedSquare
		default:
			v.serialStyle = annotate.SerialSolidCircle
		}
		if sel := v.annotDoc.Selected(); sel != nil && sel.Tool == annotate.ToolSerial {
			sel.SerialStyle = v.serialStyle
			v.markAnnotDirty()
		} else if v.invalidate != nil {
			v.invalidate()
		}
	case "st_txt_bg":
		v.textBg = !v.textBg
		if v.typing && v.draft != nil {
			v.draft.TextBg = v.textBg
			v.draft.TextBgCol = annotate.Color{R: 20, G: 22, B: 28, A: 255}
			v.draft.TextBgOpacity = 0.82
			annotate.SyncTextItemBounds(v.draft)
			v.markAnnotDirty()
		} else if sel := v.annotDoc.Selected(); sel != nil && sel.Tool == annotate.ToolText {
			sel.TextBg = v.textBg
			sel.TextBgCol = annotate.Color{R: 20, G: 22, B: 28, A: 255}
			sel.TextBgOpacity = 0.82
			annotate.SyncTextItemBounds(sel)
			v.markAnnotDirty()
		} else if v.invalidate != nil {
			v.invalidate()
		}
	case "st_txt_bold":
		v.textBold = !v.textBold
		if v.typing && v.draft != nil {
			v.draft.Bold = v.textBold
			annotate.SyncTextItemBounds(v.draft)
			v.markAnnotDirty()
		} else if sel := v.annotDoc.Selected(); sel != nil && sel.Tool == annotate.ToolText {
			sel.Bold = v.textBold
			annotate.SyncTextItemBounds(sel)
			v.markAnnotDirty()
		} else if v.invalidate != nil {
			v.invalidate()
		}
	case "st_stroke":
		v.strokeW = float32(h.idx)
		if sel := v.annotDoc.Selected(); sel != nil && sel.Tool != annotate.ToolText {
			sel.StrokeWidth = v.strokeW
			v.markAnnotDirty()
		} else if v.invalidate != nil {
			v.invalidate()
		}
	case "layout_v":
		v.doc.SetLayout(LayoutVertical)
		v.undoHist = nil
		v.redoHist = nil
		v.markDirty()
	case "layout_h":
		v.doc.SetLayout(LayoutHorizontal)
		v.undoHist = nil
		v.redoHist = nil
		v.markDirty()
	case "layout_f":
		v.doc.SetLayout(LayoutFree)
		v.undoHist = nil
		v.redoHist = nil
		v.markDirty()
	case "align_s":
		v.doc.SetAlign(AlignStart)
		v.pushHistory(wbUndoStitch)
		v.markDirty()
	case "align_c":
		v.doc.SetAlign(AlignCenter)
		v.pushHistory(wbUndoStitch)
		v.markDirty()
	case "align_e":
		v.doc.SetAlign(AlignEnd)
		v.pushHistory(wbUndoStitch)
		v.markDirty()
	case "gap_dec":
		v.doc.SetUniformGap(max(0, v.doc.UniformGap-8), true)
		v.pushHistory(wbUndoStitch)
		v.markDirty()
	case "gap_inc":
		v.doc.SetUniformGap(v.doc.UniformGap+8, true)
		v.pushHistory(wbUndoStitch)
		v.markDirty()
	case "margin_dec":
		m := v.doc.Margin
		m.Uniform = true
		m.Top = max(0, m.Top-8)
		v.doc.SetMargin(m)
		v.pushHistory(wbUndoStitch)
		v.markDirty()
	case "margin_inc":
		m := v.doc.Margin
		m.Uniform = true
		m.Top += 8
		v.doc.SetMargin(m)
		v.pushHistory(wbUndoStitch)
		v.markDirty()
	case "bg_trans":
		v.doc.SetBackground(BgTransparent, color.NRGBA{})
		v.pushHistory(wbUndoStitch)
		v.markDirty()
	case "bg_auto":
		v.doc.SetBackground(BgAutoEdge, color.NRGBA{})
		v.pushHistory(wbUndoStitch)
		v.markDirty()
	case "bg_white":
		v.doc.SetBackground(BgWhite, color.NRGBA{255, 255, 255, 255})
		v.pushHistory(wbUndoStitch)
		v.markDirty()
	case "bg_black":
		v.doc.SetBackground(BgBlack, color.NRGBA{0, 0, 0, 255})
		v.pushHistory(wbUndoStitch)
		v.markDirty()
	case "grid":
		v.doc.AutoArrangeGrid(0, max(8, v.doc.UniformGap))
		v.pushHistory(wbUndoStitch)
		v.markDirty()
	case "close_after":
		v.doc.CloseAfterExport = !v.doc.CloseAfterExport
		if v.invalidate != nil {
			v.invalidate()
		}
	case "item_up":
		if h.idx > 0 && v.doc.Reorder(h.idx, h.idx-1) {
			v.pushHistory(wbUndoStitch)
			v.markDirty()
		}
	case "item_dn":
		if v.doc.Reorder(h.idx, h.idx+1) {
			v.pushHistory(wbUndoStitch)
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
			v.pushHistory(wbUndoStitch)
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
	default:
		if !v.invokeCoordsHit(h) {
			v.invokeSplitPDFHit(h)
		}
	}
}

func (v *WorkbenchView) exportView() {
	if v.opts.OnViewImage == nil {
		return
	}
	caps := v.doc.Capabilities()
	if !caps.CanCopyEdit || caps.Width == 0 {
		return
	}
	if img, err := v.RenderFinal(); err == nil && img != nil {
		v.opts.OnViewImage(img)
	}
}

func (v *WorkbenchView) exportCopy() {
	caps := v.doc.Capabilities()
	if !caps.CanCopyEdit {
		if v.opts.OnToast != nil {
			v.opts.OnToast(i18n.Tr("超过 29,000 px，仅支持保存文件"))
		}
		return
	}
	img, err := v.RenderFinal()
	if err != nil || img == nil {
		return
	}
	toastFn := v.opts.OnToast
	winclip.SetImageAsync(img, true, func(err error) {
		if err == nil && toastFn != nil {
			toastFn(i18n.Tr("图片已复制到剪贴板"))
		}
	})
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
	if img, err := v.RenderFinal(); err == nil && img != nil {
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
	if img, err := v.RenderFinal(); err == nil && img != nil {
		v.opts.OnEditImage(img)
	}
}

func (v *WorkbenchView) exportSave() {
	caps := v.doc.Capabilities()
	img, err := v.RenderFinal()
	if err != nil || img == nil {
		return
	}
	if v.opts.OnSaveImage != nil {
		if saved := v.opts.OnSaveImage(img, caps); saved != "" && v.doc.CloseAfterExport && v.opts.OnRequestClose != nil {
			ClearRecoveryState(v.opts.RecoveryDir)
			v.opts.OnRequestClose()
		}
		return
	}
	if path, ok, _ := save.ShowClassicSaveDialog("", fmt.Sprintf("workbench_%dx%d.png", caps.Width, caps.Height)); ok {
		finalPath, downgraded, err := writeExportFile(img, path, caps)
		if err != nil {
			slog.Error("stitch workbench export save failed", "path", path, "err", err)
			if v.opts.OnToast != nil {
				v.opts.OnToast(i18n.Tr("保存失败：") + err.Error())
			}
			return
		}
		v.doc.Dirty = false
		if v.opts.OnToast != nil {
			if downgraded {
				v.opts.OnToast(i18n.Tr("尺寸超出 JPG 限制，已自动保存为 PNG：") + filepath.Base(finalPath))
			} else {
				v.opts.OnToast(i18n.Tr("已保存：") + filepath.Base(finalPath))
			}
		}
		if v.doc.CloseAfterExport && v.opts.OnRequestClose != nil {
			ClearRecoveryState(v.opts.RecoveryDir)
			v.opts.OnRequestClose()
		}
	}
}

// writeExportFile encodes and atomically writes img to path. When the target format is JPG
// but caps.CanJPG is false, it downgrades to PNG and updates the filename extension to .png
// so the extension always matches the encoded file contents.
func writeExportFile(img *image.NRGBA, path string, caps ExportCapabilities) (finalPath string, downgraded bool, err error) {
	if img == nil {
		return "", false, i18n.Errorf("导出图像为空")
	}
	fmtKind := save.FormatFromExt(path)
	finalPath = path
	if fmtKind == save.FormatJPG && !caps.CanJPG {
		fmtKind = save.FormatPNG
		ext := filepath.Ext(finalPath)
		if ext != "" {
			finalPath = strings.TrimSuffix(finalPath, ext) + ".png"
		} else {
			finalPath += ".png"
		}
		downgraded = true
	}
	data, err := save.Encode(img, fmtKind, save.EncodeOptions{Quality: 92})
	if err != nil {
		return finalPath, downgraded, i18n.Errorf("图像编码失败: %w", err)
	}
	dir := filepath.Dir(finalPath)
	tmp, err := os.CreateTemp(dir, ".snipglyph_stitch_*.tmp")
	if err != nil {
		return finalPath, downgraded, i18n.Errorf("创建临时文件失败: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return finalPath, downgraded, i18n.Errorf("写入文件失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return finalPath, downgraded, i18n.Errorf("刷新文件失败: %w", err)
	}
	if err := os.Rename(tmpName, finalPath); err != nil {
		_ = os.Remove(tmpName)
		return finalPath, downgraded, i18n.Errorf("保存文件失败: %w", err)
	}
	return finalPath, downgraded, nil
}

// Render draws the 3-pane Image Workbench (Left Layer List | Center Modification Toolbar + Live Canvas | Right Inspector).
func (v *WorkbenchView) Render(c *gfx.Canvas, surf *gfx.Surface, area gfx.Rect, now time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	v.hits = v.hits[:0]
	v.swatchHits = v.swatchHits[:0]
	anim := false

	v.doc.mu.Lock()
	itemsCopy := append([]*Item(nil), v.doc.Items...)
	v.doc.mu.Unlock()
	hasCanvas := len(itemsCopy) > 0
	// The image list only earns its column once there is something to order; the toolbar
	// button shows or hides it for good.
	showLayers := v.layersPref > 0 || (v.layersPref == 0 && len(itemsCopy) >= 2)

	// Columns sit flush with the page edges, like every other Workspace page.
	const gap = float32(12)
	leftW := float32(176)
	rightW := float32(218)
	if area.W < 820 {
		leftW = 150
		rightW = 184
	}
	var leftRect gfx.Rect
	centerX := area.X
	if showLayers {
		leftRect = gfx.Rect{X: area.X, Y: area.Y, W: leftW, H: area.H}
		centerX = leftRect.Right() + gap
	}
	rightRect := gfx.Rect{X: area.Right() - rightW, Y: area.Y, W: rightW, H: area.H}
	centerCol := gfx.Rect{X: centerX, Y: area.Y, W: max(160, rightRect.X-gap-centerX), H: max(140, area.H)}
	v.leftRect = leftRect
	v.rightRect = rightRect

	addBtnTip := func(id string, idx int, r gfx.Rect, label string, ic icons.ID, tip string, active, primary, danger, disabled bool) {
		if !disabled {
			v.hits = append(v.hits, uiHit{id: id, idx: idx, rect: r, tip: tip})
		}
		isHot := v.hot == fmt.Sprintf("%s:%d", id, idx) && !disabled
		widget.DrawPillButton(c, th, r, label, ic, isHot, active, primary, danger, disabled)
	}
	addBtn := func(id string, idx int, r gfx.Rect, label string, ic icons.ID, active, primary, danger, disabled bool) {
		addBtnTip(id, idx, r, label, ic, "", active, primary, danger, disabled)
	}

	// ---- Left pane: image list (order and Z-order) ----
	if showLayers {
		c.FillRoundedRect(leftRect, theme.RadiusCard, pal.Layer)
		c.StrokeRoundedRect(leftRect, theme.RadiusCard, pal.Stroke, 1)
		c.DrawText(i18n.Trf("图片 · %d", len(itemsCopy)), gfx.Rect{X: leftRect.X + 10, Y: leftRect.Y + 8, W: leftRect.W - 20, H: 20},
			gfx.TextStyle{Family: th.FontSans, Size: 12, Weight: 500, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Tabular: true}, pal.Ink)
		if v.layerScroll >= len(itemsCopy) {
			v.layerScroll = max(0, len(itemsCopy)-1)
		}
		ly := leftRect.Y + 36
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
			addBtnTip("item_up", i, gfx.Rect{X: rowR.X + rowR.W - 64, Y: rowR.Y + 3, W: 19, H: 22}, "", icons.ChevronUp, i18n.Tr("上移"), false, false, false, i == 0)
			addBtnTip("item_dn", i, gfx.Rect{X: rowR.X + rowR.W - 43, Y: rowR.Y + 3, W: 19, H: 22}, "", icons.ChevronDown, i18n.Tr("下移"), false, false, false, i == len(itemsCopy)-1)
			addBtnTip("item_del", i, gfx.Rect{X: rowR.X + rowR.W - 22, Y: rowR.Y + 3, W: 19, H: 22}, "", icons.Close, i18n.Tr("移除这张图"), false, false, true, false)
			ly += 32
		}
	}

	// ---- Center Top: Screenshot-Toolbar Image Modification Strip (#17) ----
	showSubBar := hasCanvas && (v.cropMode || v.activeTool != annotate.ToolNone || v.annotDoc.Selected() != nil)
	barH := float32(36)
	if showSubBar {
		barH = 70
	}
	toolBarR := gfx.Rect{X: centerCol.X, Y: centerCol.Y, W: centerCol.W, H: barH}
	c.FillRoundedRect(toolBarR, theme.RadiusCard, pal.Layer)
	c.StrokeRoundedRect(toolBarR, theme.RadiusCard, pal.Stroke, 1)

	type wbToolDef struct {
		id  string
		idx int
		ic  icons.ID
		lbl string
		tip string
		act bool
		dis bool
	}
	geoIc := icons.Rect
	if v.geoShape == annotate.ShapeEllipse {
		geoIc = icons.Ellipse
	}
	lineIc := icons.Polyline
	if !v.polyMode {
		lineIc = icons.LineStraight
	}
	mosIc := icons.Mosaic
	if v.mosaicMode == annotate.MosaicBlur {
		mosIc = icons.Blur
	}
	tDefs := []wbToolDef{
		{"tool_select", 0, icons.Cursor, "", i18n.Tr("排版与选择 (Esc)"), !v.cropMode && v.activeTool == annotate.ToolNone, !hasCanvas},
		{"tool_crop", 0, icons.Crop, "", i18n.Tr("裁剪画布"), v.cropMode, !hasCanvas},
		{"xf_rot_l", 0, icons.RotateCCW, "", i18n.Tr("逆时针旋转 90°"), false, !hasCanvas},
		{"xf_rot_r", 0, icons.RotateCW, "", i18n.Tr("顺时针旋转 90°"), false, !hasCanvas},
		{"xf_flip_h", 0, icons.FlipH, "", i18n.Tr("水平镜像翻转"), false, !hasCanvas},
		{"tool_ann", int(annotate.ToolGeometry), geoIc, "", i18n.Tr("矩形 / 椭圆 (1)"), v.activeTool == annotate.ToolGeometry, !hasCanvas},
		{"tool_ann", int(annotate.ToolArrow), icons.Arrow, "", i18n.Tr("箭头 (2)"), v.activeTool == annotate.ToolArrow, !hasCanvas},
		{"tool_ann", int(annotate.ToolBrokenLine), lineIc, "", i18n.Tr("多段折线 / 直线 (3)"), v.activeTool == annotate.ToolBrokenLine, !hasCanvas},
		{"tool_ann", int(annotate.ToolSerial), icons.Serial, "", i18n.Tr("步骤序号 (4)"), v.activeTool == annotate.ToolSerial, !hasCanvas},
		{"tool_ann", int(annotate.ToolPencil), icons.Pencil, "", i18n.Tr("自由铅笔 (5)"), v.activeTool == annotate.ToolPencil, !hasCanvas},
		{"tool_ann", int(annotate.ToolHighlighter), icons.Highlighter, "", i18n.Tr("荧光马克笔 (6)"), v.activeTool == annotate.ToolHighlighter, !hasCanvas},
		{"tool_ann", int(annotate.ToolMosaic), mosIc, "", i18n.Tr("马赛克 / 模糊打码 (7)"), v.activeTool == annotate.ToolMosaic, !hasCanvas},
		{"tool_ann", int(annotate.ToolText), icons.Text, "", i18n.Tr("文字标注 (8)"), v.activeTool == annotate.ToolText, !hasCanvas},
		{"tool_ann", int(annotate.ToolSpotlight), icons.Spotlight, "", i18n.Tr("聚光灯高亮 (0)"), v.activeTool == annotate.ToolSpotlight, !hasCanvas},
		{"tool_ann", int(annotate.ToolMagnifier), icons.Magnifier, "", i18n.Tr("局部放大镜"), v.activeTool == annotate.ToolMagnifier, !hasCanvas},
		{"tool_ann", int(annotate.ToolWatermark), icons.Watermark, "", i18n.Tr("水印图章"), v.activeTool == annotate.ToolWatermark, !hasCanvas},
		{"tool_ann", int(annotate.ToolEraser), icons.Eraser, "", i18n.Tr("橡皮擦 (9)"), v.activeTool == annotate.ToolEraser, !hasCanvas},
		{"wb_undo", 0, icons.Undo, "", i18n.Tr("撤销 (Ctrl+Z)"), false, !v.CanUndo()},
		{"wb_redo", 0, icons.Redo, "", i18n.Tr("重做 (Ctrl+Y)"), false, !v.CanRedo()},
		{"wb_clear_ann", 0, icons.Broom, "", i18n.Tr("清空标注"), false, !v.hasAnnotations()},
	}
	if v.opts.OnViewImage != nil {
		tDefs = append(tDefs, wbToolDef{"wb_view", 0, icons.Eye, "", i18n.Tr("在内置看图器中打开"), false, !hasCanvas})
	}
	tDefs = append(tDefs, wbToolDef{"clear", 0, icons.Trash, "", i18n.Tr("清空全部图片"), false, !hasCanvas})

	// Leading group: the image list toggle and the ways in, then the tools. Tools that do not
	// fit collapse into a "more" menu instead of shrinking into slivers.
	const btnStep, btnW = float32(28), float32(26)
	tx := toolBarR.X + 6
	ty := toolBarR.Y + 5
	lead := []wbToolDef{
		{"layers_toggle", 0, icons.PanelLeft, "", i18n.Trf("图片列表 (%d)", len(itemsCopy)), showLayers, false},
		{"import", 0, icons.Folder, "", i18n.Tr("导入图片"), false, false},
		{"paste", 0, icons.Clipboard, "", i18n.Tr("粘贴图片 (Ctrl+V)"), false, false},
	}
	for _, td := range lead {
		addBtnTip(td.id, td.idx, gfx.Rect{X: tx, Y: ty, W: btnW, H: 26}, td.lbl, td.ic, td.tip, td.act, false, false, td.dis)
		tx += btnStep
	}
	c.Line(tx+2, ty+5, tx+2, ty+21, pal.Stroke, 1, false)
	tx += 7
	room := int((toolBarR.Right() - 4 - tx + (btnStep - btnW)) / btnStep)
	shown := len(tDefs)
	if room < len(tDefs) {
		shown = max(0, room-1) // the last slot holds the "more" button
	}
	for _, td := range tDefs[:shown] {
		addBtnTip(td.id, td.idx, gfx.Rect{X: tx, Y: ty, W: btnW, H: 26}, td.lbl, td.ic, td.tip, td.act, false, false, td.dis)
		tx += btnStep
	}
	v.moreTools, v.moreHits, v.moreRect = v.moreTools[:0], v.moreHits[:0], gfx.Rect{}
	if shown < len(tDefs) {
		anyActive := false
		for _, td := range tDefs[shown:] {
			v.moreTools = append(v.moreTools, widget.MenuItem{Text: td.tip, Icon: td.ic, Checked: td.act, Disabled: td.dis})
			v.moreHits = append(v.moreHits, uiHit{id: td.id, idx: td.idx})
			anyActive = anyActive || td.act
		}
		r := gfx.Rect{X: tx, Y: ty, W: btnW, H: 26}
		v.moreRect = r
		addBtnTip("tools_more", 0, r, "", icons.More, i18n.Tr("更多工具"), anyActive, false, false, false)
	}

	if showSubBar {
		v.wmEd.SetBounds(gfx.Rect{})
		sy := toolBarR.Y + 38
		sx := toolBarR.X + 8
		c.Line(toolBarR.X+8, toolBarR.Y+34, toolBarR.Right()-8, toolBarR.Y+34, pal.Stroke, 1, false)
		if v.cropMode {
			info := i18n.Tr("在画布上拖拽框选裁剪区域 (Enter 应用 · Esc 取消)")
			if v.cropHasBox {
				info = i18n.Trf("裁剪框: (%d, %d)  %d × %d px", v.cropRectPx.Min.X, v.cropRectPx.Min.Y, v.cropRectPx.Dx(), v.cropRectPx.Dy())
			}
			applyR := gfx.Rect{X: toolBarR.Right() - 146, Y: sy, W: 76, H: 26}
			cancelR := gfx.Rect{X: toolBarR.Right() - 64, Y: sy, W: 56, H: 26}
			addBtn("crop_apply", 0, applyR, i18n.Tr("应用裁剪"), icons.Check, false, true, false, !v.cropHasBox)
			addBtn("crop_cancel", 0, cancelR, i18n.Tr("取消"), icons.None, false, false, false, false)
			c.DrawText(info, gfx.Rect{X: sx, Y: sy, W: max(40, applyR.X-sx-8), H: 26},
				gfx.TextStyle{Family: th.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter, Ellipsis: true, Tabular: true}, pal.Ink2)
		} else {
			effTool := v.activeTool
			if effTool == annotate.ToolNone {
				if sel := v.annotDoc.Selected(); sel != nil {
					effTool = sel.Tool
				}
			}
			if effTool == annotate.ToolWatermark {
				wmW := min(220, max(110, toolBarR.W-240))
				v.wmEd.SetBounds(gfx.Rect{X: sx, Y: sy - 1, W: wmW, H: 28})
				if v.wmEd.Draw(c, th, now) {
					anim = true
				}
				sx += wmW + 8
			}
			// Color swatches
			swatches := annotate.DefaultCommonPalette()
			curCol := v.toolColor
			if effTool == annotate.ToolHighlighter {
				swatches = annotate.DefaultHighlighterPalette()
				curCol = v.hlColor
			} else if sel := v.annotDoc.Selected(); sel != nil {
				curCol = sel.Color
			}
			for _, sw := range swatches {
				if sx+20 > toolBarR.Right()-130 {
					break
				}
				r := gfx.Rect{X: sx, Y: sy + 4, W: 18, H: 18}
				v.swatchHits = append(v.swatchHits, struct {
					col  annotate.Color
					rect gfx.Rect
				}{col: sw, rect: r})
				c.FillRoundedRect(r, 4, gfx.RGBA(sw.R, sw.G, sw.B, 1))
				c.StrokeRoundedRect(r, 4, pal.StrokeStrong, 1)
				if sw == curCol {
					c.StrokeRoundedRect(r.Inset(-2, -2), 5.5, pal.Accent, 2)
				}
				sx += 22
			}
			sx += 4

			// Contextual sub-mode pills
			rxSub := toolBarR.Right() - 8
			placeSubRight := func(id string, idx int, w float32, lbl string, act bool) {
				if rxSub-w < sx {
					return
				}
				rxSub -= w
				addBtn(id, idx, gfx.Rect{X: rxSub, Y: sy + 1, W: w, H: 24}, lbl, icons.None, act, false, false, false)
				rxSub -= 4
			}
			if effTool != annotate.ToolText && effTool != annotate.ToolSerial && effTool != annotate.ToolSpotlight && effTool != annotate.ToolMagnifier && effTool != annotate.ToolWatermark {
				placeSubRight("st_stroke", 8, 26, i18n.Tr("粗"), v.strokeW > 6)
				placeSubRight("st_stroke", 4, 26, i18n.Tr("中"), v.strokeW > 2.5 && v.strokeW <= 6)
				placeSubRight("st_stroke", 2, 26, i18n.Tr("细"), v.strokeW <= 2.5)
			}
			switch effTool {
			case annotate.ToolGeometry:
				placeSubRight("st_geo_fill", 0, 40, i18n.Tr("实心"), v.geoFilled)
				shLbl := i18n.Tr("矩形")
				if v.geoShape == annotate.ShapeEllipse {
					shLbl = i18n.Tr("椭圆")
				}
				placeSubRight("st_geo_shape", 0, 42, shLbl, false)
			case annotate.ToolBrokenLine:
				pLbl := i18n.Tr("折线")
				if !v.polyMode {
					pLbl = i18n.Tr("直线")
				}
				placeSubRight("st_poly", 0, 44, pLbl, v.polyMode)
			case annotate.ToolSpotlight:
				sLbl := i18n.Tr("圆形")
				if v.spotShape == annotate.ShapeRect {
					sLbl = i18n.Tr("矩形")
				}
				placeSubRight("st_spot_shape", 0, 44, sLbl, false)
			case annotate.ToolMosaic:
				bLbl := i18n.Tr("涂抹")
				if !v.mosaicBrush {
					bLbl = i18n.Tr("框选")
				}
				placeSubRight("st_mosaic_brush", 0, 42, bLbl, !v.mosaicBrush)
				mLbl := i18n.Tr("像素")
				if v.mosaicMode == annotate.MosaicBlur {
					mLbl = i18n.Tr("模糊")
				}
				placeSubRight("st_mosaic_mode", 0, 42, mLbl, v.mosaicMode == annotate.MosaicBlur)
			case annotate.ToolSerial:
				sLbl := i18n.Tr("实心")
				if v.serialStyle == annotate.SerialHollowCircle {
					sLbl = i18n.Tr("圆环")
				} else if v.serialStyle == annotate.SerialRoundedSquare {
					sLbl = i18n.Tr("方章")
				}
				placeSubRight("st_ser_style", 0, 42, sLbl, false)
			case annotate.ToolText:
				placeSubRight("st_txt_bold", 0, 40, i18n.Tr("加粗"), v.textBold)
				placeSubRight("st_txt_bg", 0, 40, i18n.Tr("底框"), v.textBg)
			}
		}
	} else {
		v.wmEd.SetBounds(gfx.Rect{})
	}

	// ---- Center Stage: Live GPU preview + annotations + crop overlay + smart snap guides ----
	centerRect := gfx.Rect{
		X: centerCol.X,
		Y: centerCol.Y + barH + 6,
		W: centerCol.W,
		H: max(80, centerCol.H-barH-6),
	}
	c.FillRoundedRect(centerRect, theme.RadiusCard, pal.Layer)
	c.StrokeRoundedRect(centerRect, theme.RadiusCard, pal.Stroke, 1)
	caps := v.doc.Capabilities()

	if len(itemsCopy) == 0 {
		v.previewRect = gfx.Rect{}
		c.DrawText(i18n.Tr("Ctrl+V 粘贴、点击导入或拖入图片"), centerRect.Inset(16, 16),
			gfx.TextStyle{Family: th.FontSans, Size: 13, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Wrap: true}, pal.Ink2)
	} else {
		var curEpoch uint64
		if c.Device() != nil {
			curEpoch = c.Device().Epoch()
		}

		if caps.Width > 0 && caps.Height > 0 {
			pad := float32(14)
			availW := max(1, centerRect.W-pad*2)
			availH := max(1, centerRect.H-pad*2-22)
			sc := float32(math.Min(float64(availW)/float64(caps.Width), float64(availH)/float64(caps.Height)))
			if sc > 1.0 && v.wbMode != wbModeCoords {
				sc = 1.0 // coordinate mode enlarges small images so single pixels can be picked
			}
			dw := float32(caps.Width) * sc
			dh := float32(caps.Height) * sc
			ox := centerRect.X + (centerRect.W-dw)*0.5
			oy := centerRect.Y + 10 + (availH-dh)*0.5
			v.previewRect = gfx.Rect{X: ox, Y: oy, W: dw, H: dh}
			v.previewScale = sc

			if v.hasAnnotations() && caps.CanCopyEdit && surf != nil {
				interactiveDrag := v.drawingAnn || v.movingAnn || v.textDragBox || v.resizingPart != annotate.GizmoNone
				if v.wasInteractiveDrag && !interactiveDrag {
					// Mouse drag just ended: promote preview back to full 1:1 canvas resolution.
					v.annotDirty = true
				}
				v.wasInteractiveDrag = interactiveDrag

				if v.baseDirty || v.baseCache == nil {
					if rendered, err := v.doc.Render(); err == nil {
						v.baseCache = rendered
						v.baseDragSmall = nil
						v.baseDirty = false
						v.annotDirty = true
					}
				}
				if v.previewEpoch != curEpoch {
					com.Release(&v.previewBmp)
					com.Release(&v.dragPreviewBmp)
					v.previewEpoch = curEpoch
					v.annotDirty = true
				}

				const dragPreviewCapPx = 960
				useScaledDrag := false
				if interactiveDrag && v.baseCache != nil {
					bw, bh := v.baseCache.Bounds().Dx(), v.baseCache.Bounds().Dy()
					if max(bw, bh) > dragPreviewCapPx {
						useScaledDrag = true
						if v.baseDragSmall == nil {
							dsc := float64(dragPreviewCapPx) / float64(max(bw, bh))
							sw := max(1, int(math.Round(float64(bw)*dsc)))
							sh := max(1, int(math.Round(float64(bh)*dsc)))
							v.baseDragSmall = image.NewNRGBA(image.Rect(0, 0, sw, sh))
							blitScaledOver(v.baseDragSmall, v.baseCache, 0, 0, sw, sh)
						}
						if v.annotDirty || v.dragPreviewBmp == nil {
							sw, sh := v.baseDragSmall.Bounds().Dx(), v.baseDragSmall.Bounds().Dy()
							sx := float32(sw) / float32(max(1, bw))
							sy := float32(sh) / float32(max(1, bh))
							v.annotDragBuf = annotate.CompositeScaledInto(v.annotDragBuf, v.baseDragSmall, v.annotDoc, sx, sy, annotate.RenderOptions{
								IncludeWatermark: true,
								Now:              now,
							})
							if v.annotDragBuf != nil {
								_ = surf.UpdateBitmapFromNRGBA(&v.dragPreviewBmp, sw, sh, v.annotDragBuf.Stride, v.annotDragBuf.Pix)
							}
							v.annotDirty = false
						}
						if v.dragPreviewBmp != nil {
							c.DrawBitmap(v.dragPreviewBmp, v.previewRect, 1.0, false)
						}
					}
				}
				if !useScaledDrag && v.baseCache != nil {
					if v.annotDirty || v.previewBmp == nil {
						v.annotCompBuf = annotate.CompositeInto(v.annotCompBuf, v.baseCache, v.annotDoc, annotate.RenderOptions{
							IncludeWatermark: true,
							Now:              now,
						})
						if v.annotCompBuf != nil {
							_ = surf.UpdateBitmapFromNRGBA(&v.previewBmp, v.annotCompBuf.Bounds().Dx(), v.annotCompBuf.Bounds().Dy(), v.annotCompBuf.Stride, v.annotCompBuf.Pix)
						}
						v.annotDirty = false
					}
					if v.previewBmp != nil {
						c.DrawBitmap(v.previewBmp, v.previewRect, 1.0, sc >= 2)
					}
				}
			} else {
				v.wasInteractiveDrag = false
				// Fast per-item Direct2D GPU composition when no annotations are active
				if v.itemBmps == nil || v.itemBmpEpoch != curEpoch {
					for id, bmp := range v.itemBmps {
						com.Release(&bmp)
						delete(v.itemBmps, id)
					}
					v.itemBmps = make(map[int64]*com.ID2D1Bitmap1, len(itemsCopy))
					v.itemBmpImgs = make(map[int64]*image.NRGBA, len(itemsCopy))
					v.itemBmpEpoch = curEpoch
				}
				if v.itemBmpImgs == nil {
					v.itemBmpImgs = make(map[int64]*image.NRGBA, len(itemsCopy))
				}
				alive := make(map[int64]struct{}, len(itemsCopy))
				for _, it := range itemsCopy {
					alive[it.ID] = struct{}{}
					bmp, ok := v.itemBmps[it.ID]
					if ok && v.itemBmpImgs[it.ID] != it.Image {
						com.Release(&bmp)
						delete(v.itemBmps, it.ID)
						delete(v.itemBmpImgs, it.ID)
						ok = false
					}
					if !ok && it.Image != nil && surf != nil {
						tex := it.Image
						if tex.Bounds().Dx() > 2048 || tex.Bounds().Dy() > 2048 {
							rsc := min(2048.0/float64(tex.Bounds().Dx()), 2048.0/float64(tex.Bounds().Dy()))
							tw := max(1, int(float64(tex.Bounds().Dx())*rsc))
							tht := max(1, int(float64(tex.Bounds().Dy())*rsc))
							small := image.NewNRGBA(image.Rect(0, 0, tw, tht))
							blitScaledOver(small, tex, 0, 0, tw, tht)
							tex = small
						}
						if newBmp, err := surf.NewBitmapFromNRGBA(tex.Bounds().Dx(), tex.Bounds().Dy(), tex.Pix); err == nil && newBmp != nil {
							v.itemBmps[it.ID] = newBmp
							v.itemBmpImgs[it.ID] = it.Image
						}
					}
				}
				for id, bmp := range v.itemBmps {
					if _, ok := alive[id]; !ok {
						com.Release(&bmp)
						delete(v.itemBmps, id)
						delete(v.itemBmpImgs, id)
					}
				}
				v.previewDirty = false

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
						c.DrawBitmap(bmp, dstR, 1.0, sc >= 2) // crisp pixels when coordinate mode enlarges
					}
				}
				c.PopClip()
			}

			c.StrokeRect(v.previewRect, pal.StrokeStrong, 1)

			// Draw inline text editor caret / selection gizmo with exterior '×' close button
			c.PushClip(centerRect.Inset(2, 2))
			if v.typing && v.draft != nil {
				padD := float32(1.5)
				if v.draft.TextBg {
					padD = 3.0
				}
				boxR := v.toDIPBox(annotate.ItemGizmoBounds(v.draft), padD)
				caretOn := (now.UnixMilli()/520)%2 == 0
				cx, cy, lh := annotate.DrawInlineTextEditorOverlay(c, v.draft, boxR, 1.0, &v.textEdit, caretOn, v.hotGizmo)
				if v.lastWin != nil {
					v.lastWin.SetIMECaretDIP(cx, cy, max(16, lh))
				}
				anim = true
			} else if sel := v.annotDoc.Selected(); sel != nil && !v.drawingAnn && !v.polyActive && !v.cropMode {
				boxR := v.toDIPBox(annotate.ItemGizmoBounds(sel), 4.0)
				annotate.DrawSelectionGizmo(c, boxR, 1.0, v.hotGizmo, sel.Tool == annotate.ToolText)
			}

			// Draw interactive Crop overlay
			if v.cropMode && v.cropHasBox {
				cr := gfx.Rect{
					X: ox + float32(v.cropRectPx.Min.X)*sc,
					Y: oy + float32(v.cropRectPx.Min.Y)*sc,
					W: max(2, float32(v.cropRectPx.Dx())*sc),
					H: max(2, float32(v.cropRectPx.Dy())*sc),
				}
				mask := gfx.RGBA(0, 0, 0, 0.52)
				if cr.Y > v.previewRect.Y {
					c.FillRect(gfx.Rect{X: v.previewRect.X, Y: v.previewRect.Y, W: v.previewRect.W, H: cr.Y - v.previewRect.Y}, mask)
				}
				if cr.Bottom() < v.previewRect.Bottom() {
					c.FillRect(gfx.Rect{X: v.previewRect.X, Y: cr.Bottom(), W: v.previewRect.W, H: v.previewRect.Bottom() - cr.Bottom()}, mask)
				}
				if cr.X > v.previewRect.X {
					c.FillRect(gfx.Rect{X: v.previewRect.X, Y: cr.Y, W: cr.X - v.previewRect.X, H: cr.H}, mask)
				}
				if cr.Right() < v.previewRect.Right() {
					c.FillRect(gfx.Rect{X: cr.Right(), Y: cr.Y, W: v.previewRect.Right() - cr.Right(), H: cr.H}, mask)
				}
				c.StrokeRect(cr, gfx.RGBA(255, 255, 255, 0.9), 1.5)
				c.StrokeDashedRect(cr, pal.Accent, 1.5)
			}
			c.PopClip()

			for _, g := range v.activeGuides {
				if g.Vertical {
					gx := ox + float32(g.Pos)*sc
					c.Line(gx, oy+float32(g.Start)*sc, gx, oy+float32(g.End)*sc, gfx.RGBA(239, 68, 68, 0.9), 1.5, false)
				} else {
					gy := oy + float32(g.Pos)*sc
					c.Line(ox+float32(g.Start)*sc, gy, ox+float32(g.End)*sc, gy, gfx.RGBA(239, 68, 68, 0.9), 1.5, false)
				}
			}
			if v.wbMode == 1 {
				v.drawSplitOverlay(c, th, ox, oy, sc, caps.Width, caps.Height)
			}
			if v.wbMode == wbModeCoords {
				v.drawCoordsOverlay(c, th, centerRect.Inset(2, 2))
			}
		}

		footer := i18n.Trf("画布 %d × %d px · %d 张图片", caps.Width, caps.Height, len(itemsCopy))
		if nAnn := len(v.annotDoc.Items); nAnn > 0 {
			footer += i18n.Trf(" · %d 处标注", nAnn)
		}
		if !caps.CanCopyEdit {
			footer += i18n.Tr(" (超 29,000 px 仅支持保存)")
		}
		c.DrawText(footer, gfx.Rect{X: centerRect.X + 10, Y: centerRect.Y + centerRect.H - 22, W: centerRect.W - 20, H: 18},
			gfx.TextStyle{Family: th.FontSans, Size: 11, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Tabular: true, Ellipsis: true}, pal.Ink2)
	}

	// ---- Right pane: Scrollable Inspector + Pinned Bottom Export Bar ----
	c.FillRoundedRect(rightRect, theme.RadiusCard, pal.Layer)
	c.StrokeRoundedRect(rightRect, theme.RadiusCard, pal.Stroke, 1)
	rx := rightRect.X + 10
	rw := rightRect.W - 20
	bw3 := (rw - 8) / 3
	bw2 := (rw - 6) / 2

	// Top 3-mode SegmentedControl inside Right Inspector (Stitch | Split | PDF)
	if v.modeSeg != nil {
		v.modeSeg.Items = workbenchModeNames()
		v.modeSeg.Bounds = gfx.Rect{X: rx, Y: rightRect.Y + 8, W: rw, H: 28}
		if v.modeSeg.Draw(c, th, now) {
			anim = true
		}
	}

	footerTop := rightRect.Bottom() - 74
	inspTop := rightRect.Y + 42
	inspClip := gfx.Rect{X: rightRect.X + 2, Y: inspTop, W: rightRect.W - 4, H: max(40, footerTop-inspTop-4)}

	// The inspector scrolls over what it took last frame; each mode lays out a different height.
	contentH := max(v.rightConH, 120)
	v.rightMaxScr = max(0, contentH-inspClip.H)
	v.rightScroll = max(0, min(v.rightMaxScr, v.rightScroll))

	c.PushClip(inspClip)
	ry := inspTop + 6 - v.rightScroll
	addInspBtn := func(id string, r gfx.Rect, label string, active bool) {
		vis := r.Bottom() > inspClip.Y && r.Y < inspClip.Bottom()
		if vis {
			hitY0 := max(r.Y, inspClip.Y)
			hitY1 := min(r.Bottom(), inspClip.Bottom())
			if hitY1 > hitY0 {
				v.hits = append(v.hits, uiHit{id: id, idx: 0, rect: gfx.Rect{X: r.X, Y: hitY0, W: r.W, H: hitY1 - hitY0}})
			}
			isHot := v.hot == fmt.Sprintf("%s:0", id)
			widget.DrawPillButton(c, th, r, label, icons.None, isHot, active, false, false, false)
		}
	}
	contentTop := ry
	// secTitleAt draws a section title at y and returns where the section's controls start.
	secTitleAt := func(txt string, y float32) float32 {
		c.DrawText(txt, gfx.Rect{X: rx, Y: y, W: rw, H: 18},
			gfx.TextStyle{Family: th.FontSans, Size: 11.5, Weight: 500, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Ellipsis: true, Tabular: true}, pal.Ink2)
		return y + 21
	}
	secTitle := func(txt string) { ry = secTitleAt(txt, ry) }

	if v.wbMode == 1 {
		v.rightConH = v.renderSplitInspector(c, th, pal, rx, ry, rw, bw2, bw3, footerTop, hasCanvas, addBtn, addInspBtn, secTitleAt) - contentTop + 6
		c.PopClip()
		v.renderSplitFooter(c, pal, rx, rw, bw2, footerTop, hasCanvas, addBtn)
		if v.tip.Draw(c, th, now) {
			anim = true
		}
		return anim
	}
	if v.wbMode == wbModeCoords {
		end, edAnim := v.renderCoordsInspector(c, th, now, rx, ry, rw, inspClip, addInspBtn, secTitleAt)
		v.rightConH = end - contentTop + 6
		c.PopClip()
		v.renderCoordsFooter(c, pal, rx, rw, bw2, footerTop, hasCanvas, addBtnTip)
		if v.tip.Draw(c, th, now) || edAnim {
			anim = true
		}
		return anim
	}
	for _, ed := range v.coordEditors() {
		ed.SetBounds(gfx.Rect{})
	}
	if v.wbMode == 2 {
		v.rightConH = v.renderPDFInspector(c, th, pal, rx, ry, rw, bw2, bw3, footerTop, hasCanvas, addBtn, addInspBtn, secTitleAt) - contentTop + 6
		c.PopClip()
		v.renderPDFFooter(c, pal, rx, rw, bw2, footerTop, hasCanvas, addBtn)
		if v.tip.Draw(c, th, now) {
			anim = true
		}
		return anim
	}

	secTitle(i18n.Tr("布局模式"))
	addInspBtn("layout_v", gfx.Rect{X: rx, Y: ry, W: bw3, H: 26}, i18n.Tr("纵向"), v.doc.Layout == LayoutVertical)
	addInspBtn("layout_h", gfx.Rect{X: rx + bw3 + 4, Y: ry, W: bw3, H: 26}, i18n.Tr("横向"), v.doc.Layout == LayoutHorizontal)
	addInspBtn("layout_f", gfx.Rect{X: rx + (bw3+4)*2, Y: ry, W: bw3, H: 26}, i18n.Tr("自由"), v.doc.Layout == LayoutFree)
	ry += 33

	if v.doc.Layout != LayoutFree {
		secTitle(i18n.Tr("对齐方式"))
		addInspBtn("align_s", gfx.Rect{X: rx, Y: ry, W: bw3, H: 26}, i18n.Tr("起端"), v.doc.Align == AlignStart)
		addInspBtn("align_c", gfx.Rect{X: rx + bw3 + 4, Y: ry, W: bw3, H: 26}, i18n.Tr("居中"), v.doc.Align == AlignCenter)
		addInspBtn("align_e", gfx.Rect{X: rx + (bw3+4)*2, Y: ry, W: bw3, H: 26}, i18n.Tr("末端"), v.doc.Align == AlignEnd)
		ry += 33
	} else {
		secTitle(i18n.Tr("自由排版"))
		addInspBtn("grid", gfx.Rect{X: rx, Y: ry, W: rw, H: 26}, i18n.Tr("自动网格排列"), false)
		ry += 33
	}

	secTitle(i18n.Trf("图片间距: %d px", v.doc.UniformGap))
	addInspBtn("gap_dec", gfx.Rect{X: rx, Y: ry, W: bw2, H: 26}, "- 8px", false)
	addInspBtn("gap_inc", gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 26}, "+ 8px", false)
	ry += 33

	mt, _, _, _ := v.doc.Margin.Effective()
	secTitle(i18n.Trf("画布外边距: %d px", mt))
	addInspBtn("margin_dec", gfx.Rect{X: rx, Y: ry, W: bw2, H: 26}, "- 8px", false)
	addInspBtn("margin_inc", gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 26}, "+ 8px", false)
	ry += 33

	secTitle(i18n.Tr("画布背景"))
	addInspBtn("bg_auto", gfx.Rect{X: rx, Y: ry, W: bw2, H: 25}, i18n.Tr("自动取色"), v.doc.BgMode == BgAutoEdge)
	addInspBtn("bg_trans", gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 25}, i18n.Tr("透明"), v.doc.BgMode == BgTransparent)
	ry += 29
	addInspBtn("bg_white", gfx.Rect{X: rx, Y: ry, W: bw2, H: 25}, i18n.Tr("纯白"), v.doc.BgMode == BgWhite)
	addInspBtn("bg_black", gfx.Rect{X: rx + bw2 + 6, Y: ry, W: bw2, H: 25}, i18n.Tr("纯黑"), v.doc.BgMode == BgBlack)
	ry += 32

	if v.opts.OnRequestClose != nil {
		closeLbl := i18n.Tr("导出后关闭: 关")
		if v.doc.CloseAfterExport {
			closeLbl = i18n.Tr("导出后关闭: 开")
		}
		addInspBtn("close_after", gfx.Rect{X: rx, Y: ry, W: rw, H: 26}, closeLbl, v.doc.CloseAfterExport)
		ry += 32
	}
	v.rightConH = ry - contentTop + 6
	c.PopClip()

	// Subtle divider + Pinned bottom export action bar
	c.Line(rx, footerTop, rx+rw, footerTop, pal.Stroke, 1, false)
	by := footerTop + 6
	addBtn("edit", 0, gfx.Rect{X: rx, Y: by, W: bw2, H: 28}, i18n.Tr("独立标注"), icons.Edit, false, false, false, !caps.CanCopyEdit || !hasCanvas)
	addBtn("pin", 0, gfx.Rect{X: rx + bw2 + 6, Y: by, W: bw2, H: 28}, i18n.Tr("贴到屏幕"), icons.Pin, false, false, false, !caps.CanCopyEdit || !hasCanvas)
	by += 32
	addBtn("copy", 0, gfx.Rect{X: rx, Y: by, W: bw2, H: 28}, i18n.Tr("复制"), icons.Copy, false, false, false, !caps.CanCopyEdit || !hasCanvas)
	addBtn("save", 0, gfx.Rect{X: rx + bw2 + 6, Y: by, W: bw2, H: 28}, i18n.Tr("保存"), icons.Save, false, true, false, !hasCanvas)

	if v.tip.Draw(c, th, now) {
		anim = true
	}
	return anim
}

// OpenWorkbench launches the Image Workbench in a standalone Fluent 2 Mica window (e.g., via Alt+D).
