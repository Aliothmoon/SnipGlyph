//go:build windows

package export

import (
	"context"
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/imgcodec"
	"SnipGlyph/internal/save"
)

// BatchViewOptions wires notifications from the BatchView back to Workspace.
type BatchViewOptions struct {
	OnToast func(msg string)
}

var batchFixedFormats = []save.Format{
	save.FormatWebP,
	save.FormatPNG,
	save.FormatJPG,
	save.FormatQOI,
	save.FormatTIFF,
}

var batchFixedFormatLabels = []string{
	"WebP (VP8L 无损 / 高压缩)",
	"PNG (无损 / PNG-8)",
	"JPEG (兼容分享)",
	"QOI (极速无损)",
	"TIFF (无损印刷)",
}

// BatchView renders the Fluent 2 GPU Batch Compression & Conversion Output Panel
// embedded directly inside SnipGlyph's unified Workspace.
type BatchView struct {
	engine     *BatchEngine
	opts       BatchViewOptions
	invalidate func()

	cfg BatchConfig

	// Top bar controls
	btnAddFiles  widget.Button
	btnAddFolder widget.Button
	btnClear     widget.Button
	progBar      *widget.ProgressBar

	// Queue virtual scroll & selection
	listScroller motion.SmoothScroller
	listRect     gfx.Rect
	selectedID   int64
	hotRow       int

	// Collapsible inline SplitCompareView drawer for inspecting completed rows
	drawerOpen   bool
	drawerItemID int64
	drawerRect   gfx.Rect
	btnCloseDraw widget.Button
	splitView    *save.SplitCompareView
	drawerMu     sync.Mutex
	drawerGen    uint64

	// Right inspector controls
	inspScroller motion.SmoothScroller
	inspRect     gfx.Rect
	presetBtns   []*widget.Button
	segTarget    *widget.SegmentedControl
	ddFmt        *widget.Dropdown
	segMode      *widget.SegmentedControl // PNG/WebP lossless vs lossy
	slQuality    *widget.Slider
	slEffort     *widget.Slider
	togOptAlpha  *widget.Toggle
	togSkipLarge *widget.Toggle
	segPolicy    *widget.SegmentedControl
	edSuffix     *text.Editor
	btnPickOut   widget.Button
	segMeta      *widget.SegmentedControl
	togSRGB      *widget.Toggle
	focusedEd    *text.Editor

	// Footer buttons
	btnOpenOut widget.Button
	btnUndo    widget.Button
	btnPause   widget.Button
	btnCancel  widget.Button
	btnStart   widget.Button

	// Cached engine snapshot (avoids cloning []BatchItem every frame / mousemove)
	cachedVer     uint64
	cachedReady   bool
	cachedStats   BatchStats
	cachedItems   []BatchItem
	closed        bool
	pickerBusy    bool
	lastOwnerHWND uintptr

	// Pre-allocated widget slices (zero per-frame/per-event slice allocations)
	allSliders []*widget.Slider
	allSegs    []*widget.SegmentedControl
	allToggles []*widget.Toggle
	allButtons []*widget.Button
	topBtns    []*widget.Button

	// Conditional layout positions for inspector labels
	secY struct {
		targetY, fmtY, qualY, effortY, alphaY, skipY, policyY, suffixY, outDirY, safeNoteY, metaY, srgbY float32
	}
	lastBounds gfx.Rect
}

// NewBatchView constructs a BatchView ready to embed inside a Workspace page.
func NewBatchView(opts BatchViewOptions, invalidate func()) *BatchView {
	v := &BatchView{
		engine:     NewBatchEngine(),
		opts:       opts,
		invalidate: invalidate,
		cfg:        DefaultBatchConfig(),
		progBar:    widget.NewProgressBar(),
		hotRow:     -1,
		splitView:  save.NewSplitCompareView(),
	}

	v.btnAddFiles = widget.Button{Kind: widget.ButtonStandard, Icon: icons.Plus, Text: i18n.Tr("添加文件")}
	v.btnAddFolder = widget.Button{Kind: widget.ButtonStandard, Icon: icons.Folder, Text: i18n.Tr("添加文件夹")}
	v.btnClear = widget.Button{Kind: widget.ButtonSubtle, Icon: icons.Trash, Text: i18n.Tr("清空")}
	v.btnCloseDraw = widget.Button{Kind: widget.ButtonIcon, Icon: icons.Close, Tooltip: i18n.Tr("收起对比预览")}

	pNames := []string{i18n.Tr("无损归档"), i18n.Tr("截图最优"), i18n.Tr("网页轻量"), "PNG-8"}
	v.presetBtns = make([]*widget.Button, 4)
	for i := range v.presetBtns {
		v.presetBtns[i] = &widget.Button{Kind: widget.ButtonSubtle, Text: pNames[i], Active: i == 0}
	}

	v.segTarget = widget.NewSegmentedControl([]string{i18n.Tr("保持原格式"), i18n.Tr("统一转换")}, 0)
	locFmt := make([]string, len(batchFixedFormatLabels))
	for i, s := range batchFixedFormatLabels {
		locFmt[i] = i18n.Tr(s)
	}
	v.ddFmt = widget.NewDropdown(locFmt, 0)
	v.segMode = widget.NewSegmentedControl([]string{i18n.Tr("无损压缩"), i18n.Tr("有损高压缩")}, 0)

	v.slQuality = widget.NewSlider(15, 100, 1, float32(v.cfg.ExportOpts.Quality))
	v.slQuality.FormatValue = func(val float32) string { return fmt.Sprintf("%d%%", int(math.Round(float64(val)))) }

	v.slEffort = widget.NewSlider(0, 6, 1, float32(v.cfg.ExportOpts.Effort))
	v.slEffort.FormatValue = func(val float32) string {
		e := int(math.Round(float64(val)))
		if e >= 6 {
			return "Max"
		}
		return fmt.Sprintf("L%d", e)
	}

	v.togOptAlpha = widget.NewToggle(v.cfg.ExportOpts.OptimizeAlpha)
	v.togSkipLarge = widget.NewToggle(v.cfg.SkipIfLarger)
	v.segPolicy = widget.NewSegmentedControl([]string{i18n.Tr("加后缀"), i18n.Tr("输出目录"), i18n.Tr("安全覆盖")}, 0)
	v.edSuffix = text.New(text.Config{Placeholder: "_min"})
	v.edSuffix.SetText(v.cfg.Suffix)
	v.btnPickOut = widget.Button{Kind: widget.ButtonStandard, Icon: icons.Folder, Text: i18n.Tr("选择输出目录...")}
	v.segMeta = widget.NewSegmentedControl([]string{i18n.Tr("精简隐私"), i18n.Tr("保留"), i18n.Tr("全部清除")}, 0)
	v.togSRGB = widget.NewToggle(v.cfg.ExportOpts.ConvertSRGB)

	v.btnOpenOut = widget.Button{Kind: widget.ButtonSubtle, Icon: icons.Folder, Text: i18n.Tr("打开输出目录")}
	v.btnUndo = widget.Button{Kind: widget.ButtonStandard, Icon: icons.Undo, Text: i18n.Tr("撤销覆盖")}
	v.btnPause = widget.Button{Kind: widget.ButtonStandard, Icon: icons.Pause, Text: i18n.Tr("暂停")}
	v.btnCancel = widget.Button{Kind: widget.ButtonDanger, Icon: icons.Stop, Text: i18n.Tr("停止")}
	v.btnStart = widget.Button{Kind: widget.ButtonPrimary, Icon: icons.Play, Text: i18n.Tr("开始压缩")}

	v.allSliders = []*widget.Slider{v.slQuality, v.slEffort}
	v.allSegs = []*widget.SegmentedControl{v.segTarget, v.segMode, v.segPolicy, v.segMeta}
	for _, sg := range v.allSegs {
		sg.Choices = true // settings to pick, styled like the workbench inspector's options
	}
	v.allToggles = []*widget.Toggle{v.togOptAlpha, v.togSkipLarge, v.togSRGB}
	v.topBtns = []*widget.Button{&v.btnAddFiles, &v.btnAddFolder, &v.btnClear}
	v.allButtons = make([]*widget.Button, 0, 9+len(v.presetBtns))
	v.allButtons = append(v.allButtons,
		&v.btnAddFiles, &v.btnAddFolder, &v.btnClear,
		&v.btnPickOut, &v.btnOpenOut, &v.btnUndo, &v.btnPause, &v.btnCancel, &v.btnStart,
	)
	v.allButtons = append(v.allButtons, v.presetBtns...)

	v.wireHandlers()
	v.wirePickerHandlers()
	return v
}

func (v *BatchView) wirePickerHandlers() {
	v.btnAddFiles.OnClick = func() {
		if v.pickerBusy {
			return
		}
		v.pickerBusy = true
		owner := v.lastOwnerHWND
		go func() {
			paths, ok, _ := save.ShowOpenMultiFilesDialog(owner, "", i18n.Tr("选择要压缩的图片"), [][2]string{
				{i18n.Tr("图片文件"), "*.png;*.jpg;*.jpeg;*.webp;*.bmp;*.tif;*.tiff;*.qoi;*.avif;*.jxl;*.heic"},
				{i18n.Tr("所有文件 (*.*)"), "*.*"},
			})
			if ok && len(paths) > 0 {
				v.AddPaths(paths)
			}
			host.Post(func() {
				v.pickerBusy = false
				if !v.closed && v.invalidate != nil {
					v.invalidate()
				}
			})
		}()
	}
	v.btnAddFolder.OnClick = func() {
		if v.pickerBusy {
			return
		}
		v.pickerBusy = true
		owner := v.lastOwnerHWND
		go func() {
			dir, ok, _ := save.ShowFolderPickerDialog(owner, "", i18n.Tr("选择图片文件夹"))
			if ok && dir != "" {
				n := v.AddPaths([]string{dir})
				if n > 0 {
					v.toast(i18n.Trf("已导入 %d 张图片", n))
				}
			}
			host.Post(func() {
				v.pickerBusy = false
				if !v.closed && v.invalidate != nil {
					v.invalidate()
				}
			})
		}()
	}
	v.btnPickOut.OnClick = func() {
		if v.pickerBusy {
			return
		}
		v.pickerBusy = true
		owner := v.lastOwnerHWND
		initDir := v.cfg.OutputDir
		go func() {
			dir, ok, _ := save.ShowFolderPickerDialog(owner, initDir, i18n.Tr("选择输出目录"))
			host.Post(func() {
				v.pickerBusy = false
				if v.closed {
					return
				}
				if ok && dir != "" {
					v.cfg.OutputDir = dir
					if v.invalidate != nil {
						v.invalidate()
					}
				}
			})
		}()
	}
}

func (v *BatchView) syncSnapshot() (BatchStats, []BatchItem) {
	ver := v.engine.Version()
	if !v.cachedReady || ver != v.cachedVer {
		v.cachedStats = v.engine.Stats()
		v.cachedItems = v.engine.Items()
		v.cachedVer = ver
		v.cachedReady = true
	}
	return v.cachedStats, v.cachedItems
}

// ReleaseGPUBitmaps releases only device-dependent GPU bitmaps held by the
// inline comparison drawer while preserving the active batch queue and state.
func (v *BatchView) ReleaseGPUBitmaps() {
	if v == nil || v.splitView == nil {
		return
	}
	v.splitView.ReleaseGPU()
}

// Release frees GPU resources and cleans up session rollback backups.
func (v *BatchView) Release() {
	v.drawerMu.Lock()
	v.closed = true
	v.drawerGen++
	v.drawerMu.Unlock()
	v.splitView.Close()
	v.engine.Close()
}

// AddPaths queues files/folders into the batch engine and triggers a thread-safe UI repaint.
func (v *BatchView) AddPaths(paths []string) int {
	n := v.engine.AddPaths(paths)
	if n > 0 {
		v.triggerInvalidate()
	}
	return n
}

// HoveredTip is the tooltip of the visible button under (x, y), for the hosting window to show.
func (v *BatchView) HoveredTip(x, y float32) (tip string, r gfx.Rect, ok bool) {
	check := func(b *widget.Button) (string, gfx.Rect, bool) {
		if b != nil && b.Tooltip != "" && !b.Bounds.Empty() && b.Bounds.Contains(x, y) {
			return b.Tooltip, b.Bounds, true
		}
		return "", gfx.Rect{}, false
	}
	if v.drawerOpen {
		if tip, r, ok = check(&v.btnCloseDraw); ok {
			return tip, r, true
		}
	}
	fixed := [...]*widget.Button{&v.btnPickOut, &v.btnOpenOut, &v.btnUndo, &v.btnPause, &v.btnCancel, &v.btnStart}
	for _, b := range fixed {
		if tip, r, ok = check(b); ok {
			return tip, r, true
		}
	}
	for _, b := range v.topBtns {
		if tip, r, ok = check(b); ok {
			return tip, r, true
		}
	}
	for _, b := range v.presetBtns {
		if tip, r, ok = check(b); ok {
			return tip, r, true
		}
	}
	return "", gfx.Rect{}, false
}

// StatusSummary returns bottom status bar hint & counter text for Workspace.
func (v *BatchView) StatusSummary() (hint, count string, isErr bool) {
	st := v.engine.Stats()
	if st.Total == 0 {
		return i18n.Tr("拖入图片或文件夹开始批量无损压缩"), i18n.Tr("0 个文件"), false
	}
	if st.Running {
		return i18n.Trf("正在压缩 %d / %d", st.Completed, st.Total), i18n.Trf("%d 个文件", st.Total), false
	}
	if st.Completed > 0 {
		return i18n.Trf("已完成 %d · 跳过 %d · 节省 %s (%.1f%%)", st.Done, st.Skipped, save.FormatBytes(max(int64(0), st.SavedBytes)), st.SavedPct), i18n.Trf("%d 个文件", st.Total), st.Failed > 0
	}
	return i18n.Trf("待压缩总计 %s", save.FormatBytes(st.OrigBytes)), i18n.Trf("%d 个文件", st.Total), false
}

func (v *BatchView) triggerInvalidate() {
	if v.invalidate != nil {
		host.Post(v.invalidate)
	}
}

func (v *BatchView) toast(msg string) {
	if v.opts.OnToast != nil && msg != "" {
		v.opts.OnToast(msg)
	}
}

func (v *BatchView) wireHandlers() {
	presetsOrder := []save.ExportPreset{
		save.PresetLosslessArchive,
		save.PresetScreenshotBest,
		save.PresetWebLite,
		save.PresetPngQuant,
	}
	for i, pk := range presetsOrder {
		idx := i
		preset := pk
		v.presetBtns[i].OnClick = func() {
			th := theme.Current()
			po := save.PresetOptions(preset)
			po.MaxThreads = 1
			v.cfg.ExportOpts = po
			for j, b := range v.presetBtns {
				b.Active = j == idx
			}
			switch preset {
			case save.PresetLosslessArchive:
				v.cfg.TargetMode = TargetKeepOriginal
				v.segTarget.SetSelected(0, th)
				v.segMode.SetSelected(0, th)
			case save.PresetScreenshotBest:
				v.cfg.TargetMode = TargetFixedFormat
				v.segTarget.SetSelected(1, th)
				v.ddFmt.Selected = 0 // WebP
				v.segMode.SetSelected(0, th)
			case save.PresetWebLite:
				v.cfg.TargetMode = TargetFixedFormat
				v.segTarget.SetSelected(1, th)
				v.ddFmt.Selected = 0 // WebP
				v.segMode.SetSelected(1, th)
			case save.PresetPngQuant:
				v.cfg.TargetMode = TargetFixedFormat
				v.segTarget.SetSelected(1, th)
				v.ddFmt.Selected = 1 // PNG
				v.segMode.SetSelected(1, th)
			}
			v.slQuality.SetValue(float32(po.Quality))
			v.slEffort.SetValue(float32(po.Effort))
			v.togOptAlpha.SetChecked(po.OptimizeAlpha, th)
			v.togSRGB.SetChecked(po.ConvertSRGB, th)
			if v.invalidate != nil {
				v.invalidate()
			}
		}
	}

	clearPresetHighlight := func() {
		for _, b := range v.presetBtns {
			b.Active = false
		}
	}

	v.segTarget.OnChange = func(idx int) {
		clearPresetHighlight()
		if idx == 1 {
			v.cfg.TargetMode = TargetFixedFormat
			v.cfg.ExportOpts.Format = batchFixedFormats[v.ddFmt.Selected]
		} else {
			v.cfg.TargetMode = TargetKeepOriginal
		}
	}
	v.ddFmt.OnChange = func(idx int) {
		clearPresetHighlight()
		v.cfg.ExportOpts.Format = batchFixedFormats[idx]
		if v.cfg.ExportOpts.Format == save.FormatJPG {
			v.cfg.ExportOpts.Lossless = false
			v.segMode.SetSelected(1, theme.Current())
		}
	}
	v.segMode.OnChange = func(idx int) {
		clearPresetHighlight()
		lossless := idx == 0
		v.cfg.ExportOpts.Lossless = lossless
		v.cfg.ExportOpts.PNGQuantize = !lossless
	}
	v.slQuality.OnChange = func(val float32) {
		clearPresetHighlight()
		v.cfg.ExportOpts.Quality = int(math.Round(float64(val)))
	}
	v.slEffort.OnChange = func(val float32) {
		clearPresetHighlight()
		v.cfg.ExportOpts.Effort = int(math.Round(float64(val)))
	}
	v.togOptAlpha.OnChange = func(on bool) {
		clearPresetHighlight()
		v.cfg.ExportOpts.OptimizeAlpha = on
	}
	v.togSkipLarge.OnChange = func(on bool) {
		v.cfg.SkipIfLarger = on
	}
	v.segPolicy.OnChange = func(idx int) {
		v.cfg.OutputPolicy = OutputPolicy(idx)
	}
	v.segMeta.OnChange = func(idx int) {
		clearPresetHighlight()
		switch idx {
		case 1:
			v.cfg.ExportOpts.MetadataMode = save.MetadataKeep
		case 2:
			v.cfg.ExportOpts.MetadataMode = save.MetadataStrip
		default:
			v.cfg.ExportOpts.MetadataMode = save.MetadataPrivacy
		}
	}
	v.togSRGB.OnChange = func(on bool) {
		clearPresetHighlight()
		v.cfg.ExportOpts.ConvertSRGB = on
	}

	closeDrawer := func() {
		v.drawerOpen = false
		v.btnCloseDraw.Bounds = gfx.Rect{}
		v.btnCloseDraw.HandleEvent(nil, host.Event{Kind: host.EventMouseLeave}, theme.Current())
	}
	v.btnClear.OnClick = func() {
		if v.engine.Clear() {
			closeDrawer()
			v.selectedID = 0
			v.splitView.Close()
			if v.invalidate != nil {
				v.invalidate()
			}
		}
	}
	v.btnCloseDraw.OnClick = func() {
		closeDrawer()
		if v.invalidate != nil {
			v.invalidate()
		}
	}
	v.btnOpenOut.OnClick = func() {
		dir := v.engine.LastOutputDir()
		if dir != "" {
			go func() { _ = exec.Command("explorer.exe", filepath.Clean(dir)).Start() }()
		}
	}
	v.btnUndo.OnClick = func() {
		go func() {
			n, err := v.engine.UndoAll()
			if err != nil {
				v.toast(i18n.Tr("撤销覆盖失败: ") + err.Error())
			} else if n > 0 {
				v.toast(i18n.Trf("已恢复 %d 个原始文件", n))
			}
			v.triggerInvalidate()
		}()
	}
	v.btnPause.OnClick = func() {
		st := v.engine.Stats()
		if st.Paused {
			v.engine.Resume()
		} else {
			v.engine.Pause()
		}
		if v.invalidate != nil {
			v.invalidate()
		}
	}
	v.btnCancel.OnClick = func() {
		v.engine.Cancel()
		if v.invalidate != nil {
			v.invalidate()
		}
	}
	v.btnStart.OnClick = func() {
		cfgSnap := v.cfg
		if s := strings.TrimSpace(v.edSuffix.Text()); s != "" {
			cfgSnap.Suffix = s
		}
		if err := v.engine.Start(cfgSnap, v.triggerInvalidate); err != nil {
			v.toast(err.Error())
		}
	}
}

func (v *BatchView) openInlineCompare(it BatchItem) {
	if it.Status != StatusDone || it.OutPath == "" {
		return
	}
	v.drawerOpen = true
	v.drawerItemID = it.ID
	v.splitView.Encoding = true
	v.drawerMu.Lock()
	v.drawerGen++
	myGen := v.drawerGen
	v.drawerMu.Unlock()

	// For PolicySafeReplace, it.Path was already overwritten in place; read the session backup as Before.
	origPath := it.Path
	if it.BackupPath != "" {
		origPath = it.BackupPath
	}
	outPath := it.OutPath
	go func() {
		bImg, _ := imgcodec.DecodeFile(context.Background(), origPath, imgcodec.DecodeOptions{})
		aImg, _ := imgcodec.DecodeFile(context.Background(), outPath, imgcodec.DecodeOptions{})
		v.drawerMu.Lock()
		latest := !v.closed && v.drawerGen == myGen
		v.drawerMu.Unlock()
		if !latest {
			return
		}
		host.Post(func() {
			v.drawerMu.Lock()
			stillValid := !v.closed && v.drawerGen == myGen
			v.drawerMu.Unlock()
			if !stillValid {
				return
			}
			v.splitView.Encoding = false
			if bImg != nil {
				v.splitView.SetBefore(bImg)
			}
			if aImg != nil {
				v.splitView.SetAfter(aImg)
			}
			if v.invalidate != nil {
				v.invalidate()
			}
		})
	}()
}

func (v *BatchView) layout(r gfx.Rect) {
	v.lastBounds = r
	st, _ := v.syncSnapshot()
	// Flush with the page edges like every other Workspace page; gap separates the columns.
	const gap = float32(12)
	const topH = float32(34)
	const footH = float32(46)
	const inspW = float32(292)

	// Top bar
	topY := r.Y + 2
	v.btnAddFiles.Bounds = gfx.Rect{X: r.X, Y: topY, W: 96, H: 30}
	v.btnAddFolder.Bounds = gfx.Rect{X: v.btnAddFiles.Bounds.Right() + 6, Y: topY, W: 108, H: 30}
	v.btnClear.Bounds = gfx.Rect{X: v.btnAddFolder.Bounds.Right() + 6, Y: topY, W: 64, H: 30}
	v.btnClear.Disabled = st.Running || st.Total == 0

	kpiX := v.btnClear.Bounds.Right() + 12
	kpiW := max(140, r.Right()-kpiX)
	v.progBar.Bounds = gfx.Rect{X: kpiX + 10, Y: topY + 24, W: max(40, kpiW-20), H: 4}
	if st.Total > 0 {
		v.progBar.Progress = float32(st.Completed) / float32(st.Total)
	} else {
		v.progBar.Progress = 0
	}
	v.progBar.Indeterminate = st.Running && st.Completed == 0

	// Main body: left queue (+ optional inline compare drawer) + right inspector
	bodyY := r.Y + topH + 10
	bodyH := max(120, r.H-topH-10-footH-8)
	leftX := r.X
	leftW := max(260, r.W-inspW-gap)

	if v.drawerOpen && bodyH >= 320 {
		drawH := min(float32(220), bodyH*0.46)
		v.listRect = gfx.Rect{X: leftX, Y: bodyY, W: leftW, H: bodyH - drawH - 8}
		v.drawerRect = gfx.Rect{X: leftX, Y: v.listRect.Bottom() + 8, W: leftW, H: drawH}
		v.btnCloseDraw.Bounds = gfx.Rect{X: v.drawerRect.Right() - 28, Y: v.drawerRect.Y + 4, W: 24, H: 24}
		v.splitView.Bounds = gfx.Rect{X: v.drawerRect.X + 4, Y: v.drawerRect.Y + 28, W: v.drawerRect.W - 8, H: max(40, v.drawerRect.H-32)}
	} else {
		v.listRect = gfx.Rect{X: leftX, Y: bodyY, W: leftW, H: bodyH}
		v.drawerRect = gfx.Rect{}
		v.btnCloseDraw.Bounds = gfx.Rect{}
		v.splitView.Bounds = gfx.Rect{}
	}

	items := v.engine.Items()
	const headerH = float32(28)
	const rowH = float32(34)
	v.listScroller.SetBounds(float32(len(items))*rowH, max(1, v.listRect.H-headerH))

	// Right inspector
	v.inspRect = gfx.Rect{X: leftX + leftW + gap, Y: bodyY, W: inspW, H: bodyH}
	ix := v.inspRect.X + 10
	iw := motion.ContentRect(v.inspRect).W - 10
	y := v.inspRect.Y + 8 - v.inspScroller.Offset()
	startY := y

	// Reset conditional bounds
	v.ddFmt.Bounds = gfx.Rect{}
	v.slQuality.Bounds = gfx.Rect{}
	v.edSuffix.SetBounds(gfx.Rect{})
	v.btnPickOut.Bounds = gfx.Rect{}
	v.secY = struct {
		targetY, fmtY, qualY, effortY, alphaY, skipY, policyY, suffixY, outDirY, safeNoteY, metaY, srgbY float32
	}{}

	// Smart presets
	pGap := float32(4)
	pW := (iw - pGap*3) / 4
	for i, b := range v.presetBtns {
		b.Bounds = gfx.Rect{X: ix + float32(i)*(pW+pGap), Y: y, W: pW, H: 26}
		b.Disabled = st.Running
	}
	y += 34

	// Target format mode
	v.secY.targetY = y
	y += 18
	v.segTarget.Bounds = gfx.Rect{X: ix, Y: y, W: iw, H: 28}
	v.segTarget.Disabled = st.Running
	y += 34

	if v.cfg.TargetMode == TargetFixedFormat {
		v.secY.fmtY = y
		y += 18
		v.ddFmt.Bounds = gfx.Rect{X: ix, Y: y, W: iw, H: 28}
		v.ddFmt.Disabled = st.Running
		y += 34
	}

	// Compression mode (Lossless vs Lossy)
	v.segMode.Bounds = gfx.Rect{X: ix, Y: y, W: iw, H: 28}
	v.segMode.Disabled = st.Running
	y += 34

	if !v.cfg.ExportOpts.Lossless {
		v.secY.qualY = y
		v.slQuality.Bounds = gfx.Rect{X: ix + 58, Y: y - 2, W: iw - 58, H: 24}
		v.slQuality.Disabled = st.Running
		y += 28
	}

	v.secY.effortY = y
	v.slEffort.Bounds = gfx.Rect{X: ix + 58, Y: y - 2, W: iw - 58, H: 24}
	v.slEffort.Disabled = st.Running
	y += 28

	v.secY.alphaY = y
	v.togOptAlpha.Bounds = gfx.Rect{X: ix + iw - 40, Y: y, W: 40, H: 20}
	v.togOptAlpha.Disabled = st.Running
	y += 28

	v.secY.skipY = y
	v.togSkipLarge.Bounds = gfx.Rect{X: ix + iw - 40, Y: y, W: 40, H: 20}
	v.togSkipLarge.Disabled = st.Running
	y += 32

	// Output policy
	v.secY.policyY = y
	y += 18
	v.segPolicy.Bounds = gfx.Rect{X: ix, Y: y, W: iw, H: 28}
	v.segPolicy.Disabled = st.Running
	y += 34

	switch v.cfg.OutputPolicy {
	case PolicySuffix:
		v.secY.suffixY = y
		v.edSuffix.SetBounds(gfx.Rect{X: ix + 78, Y: y - 2, W: iw - 78, H: 28})
		y += 34
	case PolicyOutputDir:
		v.btnPickOut.Bounds = gfx.Rect{X: ix, Y: y, W: iw, H: 28}
		v.btnPickOut.Disabled = st.Running
		y += 32
		v.secY.outDirY = y
		y += 20
	case PolicySafeReplace:
		v.secY.safeNoteY = y
		y += 28
	}

	// Metadata & sRGB
	v.secY.metaY = y
	y += 18
	v.segMeta.Bounds = gfx.Rect{X: ix, Y: y, W: iw, H: 28}
	v.segMeta.Disabled = st.Running
	y += 34
	v.secY.srgbY = y
	v.togSRGB.Bounds = gfx.Rect{X: ix + iw - 40, Y: y, W: 40, H: 20}
	v.togSRGB.Disabled = st.Running
	y += 30

	v.inspScroller.SetBounds((y-startY)+12, v.inspRect.H)

	// Footer buttons
	footY := r.Bottom() - 33
	v.btnOpenOut.Bounds = gfx.Rect{X: r.X, Y: footY, W: 112, H: 32}
	v.btnOpenOut.Disabled = st.Total == 0

	if st.UndoCount > 0 && !st.Running {
		v.btnUndo.Text = i18n.Trf("撤销覆盖 (%d)", st.UndoCount)
		v.btnUndo.Bounds = gfx.Rect{X: v.btnOpenOut.Bounds.Right() + 8, Y: footY, W: 118, H: 32}
	} else {
		v.btnUndo.Bounds = gfx.Rect{}
	}

	if st.Running {
		v.btnStart.Bounds = gfx.Rect{}
		v.btnCancel.Bounds = gfx.Rect{X: r.Right() - 82, Y: footY, W: 82, H: 32}
		if st.Paused {
			v.btnPause.Icon = icons.Play
			v.btnPause.Text = i18n.Tr("继续")
		} else {
			v.btnPause.Icon = icons.Pause
			v.btnPause.Text = i18n.Tr("暂停")
		}
		v.btnPause.Bounds = gfx.Rect{X: v.btnCancel.Bounds.X - 88, Y: footY, W: 80, H: 32}
	} else {
		v.btnPause.Bounds = gfx.Rect{}
		v.btnCancel.Bounds = gfx.Rect{}
		v.btnStart.Disabled = st.Total == 0
		v.btnStart.Bounds = gfx.Rect{X: r.Right() - 114, Y: footY - 1, W: 114, H: 34}
	}
}

// HandleEvent processes pointer, wheel, and keyboard input for BatchView.
func (v *BatchView) HandleEvent(win *host.Window, ev host.Event, bounds gfx.Rect) (consumed, dirty bool) {
	th := theme.Current()
	now := time.Now()
	if win != nil {
		v.lastOwnerHWND = win.HWND()
	}
	_, items := v.syncSnapshot()
	v.layout(bounds)

	// 1) Open dropdown overlay takes priority
	winH := float32(bounds.Bottom())
	if win != nil {
		winH = win.HeightDIP()
	}
	if c, d := v.ddFmt.HandleOverlayEvent(win, ev, th, winH); c || d {
		return c, d
	}

	// 2) Inline compare drawer interactions
	if v.drawerOpen && !v.drawerRect.Empty() {
		if c, d := v.btnCloseDraw.HandleEvent(win, ev, th); c || d {
			return c, d
		}
		dpi := float32(96)
		if win != nil {
			dpi = float32(win.DPI())
		}
		if c, d := v.splitView.HandleEvent(win, ev, dpi); c || d {
			return c, d
		}
	}

	// 3) Wheel scrolling in queue or inspector
	if ev.Kind == host.EventMouseWheel {
		if v.listRect.Contains(ev.X, ev.Y) && v.listScroller.MaxOffset() > 0 {
			v.listScroller.OnWheel(ev.WheelDelta, host.WheelScrollLines(), now, th.ReducedMotion)
			return true, true
		}
		if v.inspRect.Contains(ev.X, ev.Y) {
			for _, sl := range v.allSliders {
				if !sl.Bounds.Empty() && sl.Bounds.Contains(ev.X, ev.Y) {
					return sl.HandleEvent(win, ev, th)
				}
			}
			if v.inspScroller.MaxOffset() > 0 {
				v.inspScroller.OnWheel(ev.WheelDelta, host.WheelScrollLines(), now, th.ReducedMotion)
				return true, true
			}
		}
	}

	// 4) Suffix text editor
	if !v.edSuffix.Bounds().Empty() {
		if ev.Kind == host.EventMouseDown {
			in := v.edSuffix.Bounds().Contains(ev.X, ev.Y)
			v.edSuffix.Focus(win, in, th.ReducedMotion)
			if in {
				v.focusedEd = v.edSuffix
			} else {
				v.focusedEd = nil
			}
		}
		if v.focusedEd == v.edSuffix || ev.Kind == host.EventMouseMove || ev.Kind == host.EventMouseDown || ev.Kind == host.EventMouseUp {
			before := v.edSuffix.Text()
			c, d := v.edSuffix.HandleEvent(win, ev, th)
			if v.edSuffix.Text() != before {
				v.cfg.Suffix = v.edSuffix.Text()
				d = true
			}
			if c || d {
				return c, d
			}
		}
	}

	// 5) Sliders, segmented controls, toggles, dropdowns
	for _, sl := range v.allSliders {
		if !sl.Bounds.Empty() {
			if c, d := sl.HandleEvent(win, ev, th); c || d {
				return c, d
			}
		}
	}
	for _, seg := range v.allSegs {
		if !seg.Bounds.Empty() {
			if c, d := seg.HandleEvent(win, ev, th); c || d {
				return c, d
			}
		}
	}
	for _, tog := range v.allToggles {
		if !tog.Bounds.Empty() {
			if c, d := tog.HandleEvent(win, ev, th); c || d {
				return c, d
			}
		}
	}
	if !v.ddFmt.Bounds.Empty() {
		if c, d := v.ddFmt.HandleEvent(win, ev, th); c || d {
			return c, d
		}
	}

	// 6) Buttons
	for _, b := range v.allButtons {
		if b.Bounds.Empty() {
			continue
		}
		if c, d := b.HandleEvent(win, ev, th); c || d {
			return c, d
		}
	}

	// 7) Queue table row hover / click / delete key
	const headerH = float32(28)
	const rowH = float32(34)
	bodyR := gfx.Rect{X: v.listRect.X, Y: v.listRect.Y + headerH, W: v.listRect.W, H: max(0, v.listRect.H-headerH)}
	switch ev.Kind {
	case host.EventMouseMove:
		if bodyR.Contains(ev.X, ev.Y) {
			idx := int((ev.Y - bodyR.Y + v.listScroller.Offset()) / rowH)
			if idx < 0 || idx >= len(items) {
				idx = -1
			}
			if idx != v.hotRow {
				v.hotRow = idx
				return false, true
			}
		} else if v.hotRow != -1 {
			v.hotRow = -1
			return false, true
		}
	case host.EventMouseDown:
		if ev.Button == host.ButtonLeft && bodyR.Contains(ev.X, ev.Y) {
			idx := int((ev.Y - bodyR.Y + v.listScroller.Offset()) / rowH)
			if idx >= 0 && idx < len(items) {
				it := items[idx]
				v.selectedID = it.ID
				if it.Status == StatusDone && it.OutPath != "" {
					v.openInlineCompare(it)
				}
				return true, true
			}
		}
	case host.EventKeyDown:
		if ev.VK == 0x2E && v.selectedID != 0 { // Delete removes selected item
			if v.engine.Remove(v.selectedID) {
				if v.drawerItemID == v.selectedID {
					v.drawerOpen = false
				}
				v.selectedID = 0
				return true, true
			}
		}
	}

	return false, false
}

// Render paints the BatchView GPU canvas.
func (v *BatchView) Render(c *gfx.Canvas, surf *gfx.Surface, bounds gfx.Rect, now time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	_, animL := v.listScroller.Update(now)
	_, animI := v.inspScroller.Update(now)
	anim := animL || animI
	st, items := v.syncSnapshot()
	v.layout(bounds)

	// Top bar buttons
	for _, b := range v.topBtns {
		if b.Draw(c, th, now) {
			anim = true
		}
	}

	// KPI Summary Card
	kpiX := v.btnClear.Bounds.Right() + 12
	kpiR := gfx.Rect{X: kpiX, Y: v.btnAddFiles.Bounds.Y - 2, W: max(140, bounds.Right()-kpiX), H: 34}
	c.FillRoundedRect(kpiR, 7, pal.Layer)
	c.StrokeRoundedRect(kpiR, 7, pal.Stroke, 1)

	var kpiTxt string
	kpiCol := pal.Ink2
	if st.Total == 0 {
		kpiTxt = i18n.Tr("拖入图片或文件夹 · 支持无损压缩与格式转换")
	} else if st.Completed > 0 && st.SavedBytes > 0 {
		kpiTxt = i18n.Trf("共 %d 个 · 已完成 %d · 节省 %s (%.1f%%)", st.Total, st.Completed, save.FormatBytes(st.SavedBytes), st.SavedPct)
		kpiCol = pal.Success
	} else {
		kpiTxt = i18n.Trf("共 %d 个文件 · 原始总计 %s", st.Total, save.FormatBytes(st.OrigBytes))
		kpiCol = pal.Ink
	}
	c.DrawText(kpiTxt, gfx.Rect{X: kpiR.X + 10, Y: kpiR.Y + 3, W: kpiR.W - 20, H: 18}, gfx.TextStyle{
		Family: th.FontSans, Size: 11.5, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter, Tabular: true, Ellipsis: true,
	}, kpiCol)
	if v.progBar.Draw(c, th, now) {
		anim = true
	}

	// Left Virtualized File Queue Card
	c.FillRoundedRect(v.listRect, 8, pal.Layer)
	c.StrokeRoundedRect(v.listRect, 8, pal.Stroke, 1)

	const headerH = float32(28)
	const rowH = float32(34)
	hdrR := gfx.Rect{X: v.listRect.X, Y: v.listRect.Y, W: v.listRect.W, H: headerH}
	c.Line(hdrR.X, hdrR.Bottom(), hdrR.Right(), hdrR.Bottom(), pal.Stroke, 1, false)

	// Column layout inside queue table
	colNameX := hdrR.X + 10
	colStatW := float32(76)
	colSaveW := float32(66)
	colOutW := float32(68)
	colOrigW := float32(68)
	colStatX := hdrR.Right() - colStatW - motion.BarGutter - 2 // last column stays clear of the scrollbar gutter
	colSaveX := colStatX - colSaveW - 4
	colOutX := colSaveX - colOutW - 4
	colOrigX := colOutX - colOrigW - 4
	colNameW := max(80, colOrigX-colNameX-8)

	hdrSt := gfx.TextStyle{Family: th.FontSans, Size: 11, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter}
	hdrRSt := gfx.TextStyle{Family: th.FontSans, Size: 11, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, Align: gfx.AlignTrailing, VAlign: gfx.VAlignCenter}
	c.DrawText(i18n.Tr("文件名"), gfx.Rect{X: colNameX, Y: hdrR.Y, W: colNameW, H: headerH}, hdrSt, pal.Ink2)
	c.DrawText(i18n.Tr("原大小"), gfx.Rect{X: colOrigX, Y: hdrR.Y, W: colOrigW, H: headerH}, hdrRSt, pal.Ink2)
	c.DrawText(i18n.Tr("输出"), gfx.Rect{X: colOutX, Y: hdrR.Y, W: colOutW, H: headerH}, hdrRSt, pal.Ink2)
	c.DrawText(i18n.Tr("节省"), gfx.Rect{X: colSaveX, Y: hdrR.Y, W: colSaveW, H: headerH}, hdrRSt, pal.Ink2)
	c.DrawText(i18n.Tr("状态"), gfx.Rect{X: colStatX, Y: hdrR.Y, W: colStatW, H: headerH}, hdrRSt, pal.Ink2)

	bodyR := gfx.Rect{X: v.listRect.X + 1, Y: hdrR.Bottom(), W: v.listRect.W - 2, H: max(0, v.listRect.H-headerH-1)}
	if len(items) == 0 {
		c.DrawText(i18n.Tr("将图片或整个文件夹拖放到此处\n支持 PNG / WebP / JPEG / TIFF / BMP / QOI 批量压缩与转换"), bodyR, gfx.TextStyle{
			Family: th.FontSans, Size: 13, Weight: com.DWRITE_FONT_WEIGHT_REGULAR, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Wrap: true,
		}, pal.Ink3)
	} else {
		c.PushClip(bodyR)
		off := v.listScroller.Offset()
		first := max(0, int(off/rowH))
		last := min(len(items)-1, int((off+bodyR.H)/rowH)+1)

		nameSt := gfx.TextStyle{Family: th.FontSans, Size: 12, Weight: com.DWRITE_FONT_WEIGHT_REGULAR, VAlign: gfx.VAlignCenter, Ellipsis: true}
		numSt := gfx.TextStyle{Family: th.FontSans, Size: 11.5, Weight: com.DWRITE_FONT_WEIGHT_REGULAR, Align: gfx.AlignTrailing, VAlign: gfx.VAlignCenter, Tabular: true}
		statSt := gfx.TextStyle{Family: th.FontSans, Size: 11, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, Align: gfx.AlignTrailing, VAlign: gfx.VAlignCenter, Ellipsis: true}

		for i := first; i <= last; i++ {
			it := items[i]
			ry := bodyR.Y + float32(i)*rowH - off
			rr := gfx.Rect{X: bodyR.X + 4, Y: ry + 1, W: motion.ContentRect(bodyR).W - 4, H: rowH - 2}
			if it.ID == v.selectedID {
				c.FillRoundedRect(rr, 5, pal.SelectedBg)
			} else if i == v.hotRow {
				c.FillRoundedRect(rr, 5, pal.Hover)
			}

			c.DrawText(filepath.Base(it.Path), gfx.Rect{X: colNameX, Y: ry, W: colNameW, H: rowH}, nameSt, pal.Ink)
			c.DrawText(save.FormatBytes(it.OrigSize), gfx.Rect{X: colOrigX, Y: ry, W: colOrigW, H: rowH}, numSt, pal.Ink2)

			outStr, saveStr, statStr := "—", "—", i18n.Tr("等待")
			saveCol, statCol := pal.Ink3, pal.Ink3
			switch it.Status {
			case StatusRunning:
				statStr = i18n.Tr("压缩中")
				statCol = pal.Accent
			case StatusDone:
				outStr = save.FormatBytes(it.OutSize)
				pct := float64(it.OutSize-it.OrigSize) / float64(max(int64(1), it.OrigSize)) * 100.0
				if it.OutSize <= it.OrigSize {
					saveStr = fmt.Sprintf("%.1f%%", pct)
					saveCol = pal.Success
				} else {
					saveStr = fmt.Sprintf("+%.1f%%", pct)
					saveCol = pal.Danger
				}
				statStr = i18n.Tr("完成")
				statCol = pal.Success
			case StatusSkippedLarger:
				outStr = save.FormatBytes(it.OrigSize)
				saveStr = "0%"
				statStr = i18n.Tr("已跳过")
				statCol = pal.Ink2
			case StatusError:
				statStr = i18n.Tr("失败")
				statCol = pal.Danger
			case StatusCanceled:
				statStr = i18n.Tr("已取消")
			}

			c.DrawText(outStr, gfx.Rect{X: colOutX, Y: ry, W: colOutW, H: rowH}, numSt, pal.Ink)
			c.DrawText(saveStr, gfx.Rect{X: colSaveX, Y: ry, W: colSaveW, H: rowH}, numSt, saveCol)
			c.DrawText(statStr, gfx.Rect{X: colStatX, Y: ry, W: colStatW, H: rowH}, statSt, statCol)
		}
		if thumb, ok := v.listScroller.ThumbRect(bodyR); ok {
			op, _ := v.listScroller.BarState()
			if op > 0.01 {
				c.FillRoundedRect(thumb, thumb.W*0.5, pal.ScrollThumb.MulAlpha(op))
			}
		}
		c.PopClip()
	}

	// Collapsible Inline Split-Compare Drawer
	if v.drawerOpen && !v.drawerRect.Empty() {
		c.FillRoundedRect(v.drawerRect, 8, pal.Layer)
		c.StrokeRoundedRect(v.drawerRect, 8, pal.Stroke, 1)
		c.DrawText(i18n.Tr("分屏质量对比（拖动中线检查细节）"), gfx.Rect{X: v.drawerRect.X + 10, Y: v.drawerRect.Y + 2, W: v.drawerRect.W - 44, H: 24}, hdrSt, pal.Ink2)
		if v.btnCloseDraw.Draw(c, th, now) {
			anim = true
		}
		v.splitView.Draw(c, surf, th)
	}

	// Right Inspector Card
	c.FillRoundedRect(v.inspRect, 8, pal.Layer)
	c.StrokeRoundedRect(v.inspRect, 8, pal.Stroke, 1)
	c.PushClip(v.inspRect)

	ix := v.inspRect.X + 10
	iw := motion.ContentRect(v.inspRect).W - 10
	lblSt := gfx.TextStyle{Family: th.FontSans, Size: 11.5, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter}
	subSt := gfx.TextStyle{Family: th.FontSans, Size: 11, Weight: com.DWRITE_FONT_WEIGHT_REGULAR, VAlign: gfx.VAlignCenter, Ellipsis: true}

	for _, b := range v.presetBtns {
		if b.Draw(c, th, now) {
			anim = true
		}
	}
	c.DrawText(i18n.Tr("目标格式"), gfx.Rect{X: ix, Y: v.secY.targetY, W: iw, H: 16}, lblSt, pal.Ink2)
	if v.segTarget.Draw(c, th, now) {
		anim = true
	}
	if !v.ddFmt.Bounds.Empty() {
		c.DrawText(i18n.Tr("统一输出为"), gfx.Rect{X: ix, Y: v.secY.fmtY, W: iw, H: 16}, lblSt, pal.Ink2)
		if v.ddFmt.Draw(c, th, now) {
			anim = true
		}
	}
	if v.segMode.Draw(c, th, now) {
		anim = true
	}
	if !v.slQuality.Bounds.Empty() {
		c.DrawText(i18n.Tr("画质"), gfx.Rect{X: ix, Y: v.secY.qualY, W: 54, H: 20}, lblSt, pal.Ink2)
		if v.slQuality.Draw(c, th, now) {
			anim = true
		}
	}
	c.DrawText(i18n.Tr("力度"), gfx.Rect{X: ix, Y: v.secY.effortY, W: 54, H: 20}, lblSt, pal.Ink2)
	if v.slEffort.Draw(c, th, now) {
		anim = true
	}
	c.DrawText(i18n.Tr("优化透明像素"), gfx.Rect{X: ix, Y: v.secY.alphaY, W: iw - 48, H: 20}, lblSt, pal.Ink)
	if v.togOptAlpha.Draw(c, th, now) {
		anim = true
	}
	c.DrawText(i18n.Tr("跳过体积增大文件"), gfx.Rect{X: ix, Y: v.secY.skipY, W: iw - 48, H: 20}, lblSt, pal.Ink)
	if v.togSkipLarge.Draw(c, th, now) {
		anim = true
	}

	c.DrawText(i18n.Tr("输出位置策略"), gfx.Rect{X: ix, Y: v.secY.policyY, W: iw, H: 16}, lblSt, pal.Ink2)
	if v.segPolicy.Draw(c, th, now) {
		anim = true
	}
	switch v.cfg.OutputPolicy {
	case PolicySuffix:
		c.DrawText(i18n.Tr("文件名后缀"), gfx.Rect{X: ix, Y: v.secY.suffixY + 2, W: 74, H: 20}, lblSt, pal.Ink2)
		if v.edSuffix.Draw(c, th, now) {
			anim = true
		}
	case PolicyOutputDir:
		if v.btnPickOut.Draw(c, th, now) {
			anim = true
		}
		dirTxt := v.cfg.OutputDir
		if dirTxt == "" {
			dirTxt = i18n.Tr("默认：原目录/compressed")
		}
		c.DrawText(dirTxt, gfx.Rect{X: ix, Y: v.secY.outDirY, W: iw, H: 16}, subSt, pal.Ink3)
	case PolicySafeReplace:
		c.DrawText(i18n.Tr("原文件移入回收站并支持本会话一键撤销"), gfx.Rect{X: ix, Y: v.secY.safeNoteY, W: iw, H: 22}, subSt, pal.Accent)
	}

	c.DrawText(i18n.Tr("元数据策略"), gfx.Rect{X: ix, Y: v.secY.metaY, W: iw, H: 16}, lblSt, pal.Ink2)
	if v.segMeta.Draw(c, th, now) {
		anim = true
	}
	c.DrawText(i18n.Tr("转为标准 sRGB"), gfx.Rect{X: ix, Y: v.secY.srgbY, W: iw - 48, H: 20}, lblSt, pal.Ink)
	if v.togSRGB.Draw(c, th, now) {
		anim = true
	}

	if thumb, ok := v.inspScroller.ThumbRect(v.inspRect); ok {
		op, _ := v.inspScroller.BarState()
		if op > 0.01 {
			c.FillRoundedRect(thumb, thumb.W*0.5, pal.ScrollThumb.MulAlpha(op))
		}
	}
	c.PopClip()

	// Footer Bar
	c.Line(bounds.X, bounds.Bottom()-46, bounds.Right(), bounds.Bottom()-46, pal.Stroke, 1, false)
	for _, b := range []*widget.Button{&v.btnOpenOut, &v.btnUndo, &v.btnPause, &v.btnCancel, &v.btnStart} {
		if !b.Bounds.Empty() && b.Draw(c, th, now) {
			anim = true
		}
	}

	// Dropdown overlay outside clips
	if v.ddFmt.DrawOverlay(c, th, now) {
		anim = true
	}
	return anim
}
