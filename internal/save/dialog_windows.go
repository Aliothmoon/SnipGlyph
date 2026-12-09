//go:build windows

package save

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strconv"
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
	"SnipGlyph/internal/native"
)

// ModernSaveOptions configures the GPU Single-Image Export & Compression Studio.
type ModernSaveOptions struct {
	Image            *image.NRGBA
	Source           *ExportSource
	Meta             Meta
	InitialDir       string
	FilenameTemplate string
	FavoriteDirs     []string
	Presets          []SizePreset
	Quality          int
	WriteEXIF        bool
	Conflict         ConflictPolicy
	OnSaved          func(savedPath string)
	OnClassic        func()
	OnOpenBatch      func(initialPaths []string)
}

var (
	saveWinMu       sync.Mutex
	saveLastW       = 940
	saveLastH       = 620
	saveLastTopMost = false
)

type formatSpec struct {
	fmt   Format
	label string
}

var allFormatSpecs = []formatSpec{
	{FormatPNG, "PNG (无损 / PNG-8)"},
	{FormatWebP, "WebP (VP8L 无损 / 高压缩)"},
	{FormatJPG, "JPEG (兼容分享)"},
	{FormatQOI, "QOI (极速无损)"},
	{FormatTIFF, "TIFF (无损印刷)"},
	{FormatBMP, "BMP (原始位图)"},
	{FormatPDF, "PDF (单页文档)"},
}

var resizeFilterSpecs = []struct {
	filter native.ResizeFilter
	label  string
}{
	{native.ResizeLanczos3, "Lanczos3 (锐利)"},
	{native.ResizeCatmullRom, "Catmull-Rom (均衡)"},
	{native.ResizeBilinear, "双线性 (平滑)"},
	{native.ResizeNearest, "邻近 (像素画)"},
}

// OpenExportStudio opens the full Squoosh-grade Export & Compression Studio for src.
func OpenExportStudio(src ExportSource, opts ModernSaveOptions) (*host.Window, error) {
	opts.Source = &src
	if opts.Image == nil {
		opts.Image = src.Image
	}
	if opts.InitialDir == "" {
		opts.InitialDir = src.InitialDir
	}
	if opts.Meta.Width == 0 && src.Meta.Width > 0 {
		opts.Meta = src.Meta
	}
	return OpenModernSaveDialog(opts)
}

// OpenModernSaveDialog opens the GPU-accelerated Single-Image Export & Compression Studio
// featuring real-time Squoosh Before/After split-compare, live delta pill, smart presets,
// format-adaptive native compression controls, Target-KB solver, SIMD resize, privacy metadata,
// and cached zero-reencode instant commit.
func OpenModernSaveDialog(opts ModernSaveOptions) (*host.Window, error) {
	if opts.Image == nil && (opts.Source == nil || opts.Source.Image == nil) {
		return nil, fmt.Errorf("nil image")
	}
	var src ExportSource
	if opts.Source != nil {
		src = *opts.Source
	}
	if src.Image == nil {
		src.Image = opts.Image
	}
	if opts.Image == nil {
		opts.Image = src.Image
	}

	th := theme.Current()
	origW, origH := src.Image.Bounds().Dx(), src.Image.Bounds().Dy()
	aspect := float64(origW) / float64(max(1, origH))
	imgHasAlpha := imageHasTransparency(src.Image)

	curDir := opts.InitialDir
	if curDir == "" {
		curDir = src.InitialDir
	}
	if curDir == "" && src.SourcePath != "" {
		curDir = filepath.Dir(src.SourcePath)
	}
	if curDir == "" {
		home, _ := os.UserHomeDir()
		curDir = filepath.Join(home, "Desktop")
	}

	tmpl := opts.FilenameTemplate
	if tmpl == "" {
		tmpl = DefaultFilenameTemplate
	}
	opts.Meta.Width = origW
	opts.Meta.Height = origH
	if opts.Meta.Now.IsZero() {
		opts.Meta.Now = time.Now()
	}
	initName := ExpandTemplate(tmpl, opts.Meta, false)
	if src.SourcePath != "" {
		initName = filepath.Base(src.SourcePath)
	}

	// Build allowed formats list honoring ExportCapabilities.
	formats := make([]Format, 0, len(allFormatSpecs))
	fmtLabels := make([]string, 0, len(allFormatSpecs))
	allowedSet := map[Format]bool{}
	for _, f := range src.Caps.AllowedFormats {
		allowedSet[f] = true
	}
	for _, sp := range allFormatSpecs {
		if len(allowedSet) > 0 && !allowedSet[sp.fmt] {
			continue
		}
		formats = append(formats, sp.fmt)
		fmtLabels = append(fmtLabels, i18n.Tr(sp.label))
	}
	if len(formats) == 0 {
		formats = []Format{FormatPNG}
		fmtLabels = []string{i18n.Tr(allFormatSpecs[0].label)}
	}

	favDirs := append([]string(nil), opts.FavoriteDirs...)
	if len(favDirs) == 0 {
		home, _ := os.UserHomeDir()
		favDirs = []string{
			filepath.Join(home, "Desktop"),
			filepath.Join(home, "Pictures"),
			filepath.Join(home, "Documents"),
		}
	}

	sizePresets := opts.Presets
	if len(sizePresets) == 0 {
		sizePresets = DefaultSizePresets()
	}
	sizePresetLabels := []string{i18n.Tr("原始尺寸")}
	for _, p := range sizePresets {
		if p.HasSize {
			sizePresetLabels = append(sizePresetLabels, fmt.Sprintf("%s (%d×%d)", p.Title, p.Width, p.Height))
		}
	}

	filterLabels := make([]string, len(resizeFilterSpecs))
	for i, fs := range resizeFilterSpecs {
		filterLabels[i] = i18n.Tr(fs.label)
	}

	saveWinMu.Lock()
	winW, winH, topMost := saveLastW, saveLastH, saveLastTopMost
	saveWinMu.Unlock()

	// Initial export options derived from filename extension & caller defaults.
	initFmt := FormatFromExt(initName)
	curFmtIdx := 0
	for i, f := range formats {
		if f == initFmt {
			curFmtIdx = i
			break
		}
	}
	expOpts := DefaultExportOptions(formats[curFmtIdx])
	if opts.Quality > 0 && opts.Quality <= 100 {
		expOpts.Quality = opts.Quality
	}
	expOpts.WriteEXIF = opts.WriteEXIF
	if opts.WriteEXIF {
		expOpts.MetadataMode = MetadataKeep
	}
	expOpts.Now = opts.Meta.Now

	outW, outH := origW, origH
	usePercent := false
	lockAspect := true
	syncingWH := false
	advancedOpen := false
	statusMsg := ""
	saving := false

	// Baseline reference size (original file size on disk, or unoptimized Go stdlib PNG baseline).
	var baselineMu sync.Mutex
	baselineBytes := src.SourceSize
	if baselineBytes <= 0 && len(src.SourceBytes) > 0 {
		baselineBytes = int64(len(src.SourceBytes))
	}

	// Preview cache + 140ms debounce state.
	var prevMu sync.Mutex
	var prevGen uint64
	var prevTimer *time.Timer
	var prevRunning bool
	var prevPending bool
	var prevPendingGen uint64
	var prevPendingOpts ExportOptions
	var cachedOpts ExportOptions
	var cachedRes ExportResult
	var hasCached bool
	var prevErr string
	var browseBusy bool

	var win *host.Window
	var tip widget.Tooltip
	var scroller motion.SmoothScroller
	splitView := NewSplitCompareView()
	beforeDec := imgcodec.FromNRGBA(src.Image)
	splitView.SetBefore(beforeDec)

	tb := widget.NewTitleBar(i18n.Tr("导出与压缩 · SnipGlyph"), icons.Save)
	pinBtn := widget.Button{Kind: widget.ButtonIcon, Icon: icons.Pin, Active: topMost, Tooltip: i18n.Tr("置顶窗口")}
	tb.Extra = []*widget.Button{&pinBtn}

	// Left pane toolbar controls
	segView := widget.NewSegmentedControl([]string{i18n.Tr("对比"), i18n.Tr("结果"), i18n.Tr("原图")}, 0)
	btnZoomOut := widget.Button{Kind: widget.ButtonSubtle, Text: "−", Tooltip: i18n.Tr("缩小预览")}
	btnZoomFit := widget.Button{Kind: widget.ButtonSubtle, Text: i18n.Tr("适配"), Tooltip: i18n.Tr("适配画布")}
	btnZoom100 := widget.Button{Kind: widget.ButtonSubtle, Text: "1:1", Tooltip: i18n.Tr("100% 原始像素")}
	btnZoomIn := widget.Button{Kind: widget.ButtonSubtle, Text: "+", Tooltip: i18n.Tr("放大预览")}

	// Smart preset chips
	presetNames := []string{i18n.Tr("无损归档"), i18n.Tr("截图最优"), i18n.Tr("网页轻量"), "PNG-8"}
	presetBtns := make([]*widget.Button, 4)
	for i := range presetBtns {
		presetBtns[i] = &widget.Button{Kind: widget.ButtonSubtle, Text: presetNames[i]}
	}

	// Path & filename controls
	tabBtns := make([]*widget.Button, min(3, len(favDirs)))
	for i := range tabBtns {
		d := favDirs[i]
		lbl := filepath.Base(d)
		if lbl == "" || lbl == "." || lbl == `\` {
			lbl = d
		}
		b := &widget.Button{Kind: widget.ButtonSubtle, Text: lbl, Tooltip: d, Active: strings.EqualFold(d, curDir)}
		dirCopy := d
		idx := i
		b.OnClick = func() {
			curDir = dirCopy
			for j, ob := range tabBtns {
				ob.Active = j == idx
			}
			win.Invalidate()
		}
		tabBtns[i] = b
	}
	btnBrowse := widget.Button{Kind: widget.ButtonIcon, Icon: icons.Folder, Tooltip: i18n.Tr("选择保存文件夹...")}

	edName := text.New(text.Config{Placeholder: i18n.Tr("文件名或粘贴 file:// 路径")})
	edName.SetText(initName)

	ddFmt := widget.NewDropdown(fmtLabels, curFmtIdx)

	// Format-adaptive controls
	segPNGMode := widget.NewSegmentedControl([]string{i18n.Tr("无损 oxipng"), i18n.Tr("PNG-8 量化")}, 0)
	segWebPMode := widget.NewSegmentedControl([]string{i18n.Tr("无损 VP8L"), i18n.Tr("近无损"), i18n.Tr("有损 VP8")}, 0)
	segPDFMode := widget.NewSegmentedControl([]string{i18n.Tr("无损 Flate"), i18n.Tr("JPEG 压缩")}, 0)

	slQuality := widget.NewSlider(10, 100, 1, float32(expOpts.Quality))
	slQuality.FormatValue = func(v float32) string { return fmt.Sprintf("%d%%", int(math.Round(float64(v)))) }

	slEffort := widget.NewSlider(0, 6, 1, float32(expOpts.Effort))
	slEffort.FormatValue = func(v float32) string {
		e := int(math.Round(float64(v)))
		if expOpts.Format == FormatPNG && e >= 6 {
			return "Zopfli"
		}
		return fmt.Sprintf("L%d", e)
	}

	slPNGColors := widget.NewSlider(16, 256, 16, float32(expOpts.PNGColors))
	slPNGColors.FormatValue = func(v float32) string { return i18n.Trf("%d 色", int(math.Round(float64(v)))) }

	togOptAlpha := widget.NewToggle(expOpts.OptimizeAlpha)
	togDither := widget.NewToggle(expOpts.PNGDither)
	togChroma444 := widget.NewToggle(expOpts.Chroma444)
	togProgressive := widget.NewToggle(expOpts.Progressive)

	btnMatteWhite := widget.Button{Kind: widget.ButtonSubtle, Text: i18n.Tr("白"), Active: true, Tooltip: i18n.Tr("白色背景 (#FFFFFF)")}
	btnMatteBlack := widget.Button{Kind: widget.ButtonSubtle, Text: i18n.Tr("黑"), Tooltip: i18n.Tr("黑色背景 (#000000)")}
	btnMatteGray := widget.Button{Kind: widget.ButtonSubtle, Text: i18n.Tr("灰"), Tooltip: i18n.Tr("中性灰背景 (#808080)")}

	// Collapsible Advanced drawer controls
	btnAdvToggle := widget.Button{Kind: widget.ButtonSubtle, Text: i18n.Tr("高级选项 ▾")}
	edTargetKB := text.New(text.Config{Placeholder: i18n.Tr("不限")})
	togAutoScale := widget.NewToggle(expOpts.AllowAutoScale)

	ddPreset := widget.NewDropdown(sizePresetLabels, 0)
	btnResetSz := widget.Button{Kind: widget.ButtonSubtle, Text: i18n.Tr("重置")}
	edW := text.New(text.Config{Placeholder: i18n.Tr("宽")})
	edH := text.New(text.Config{Placeholder: i18n.Tr("高")})
	edW.SetText(strconv.Itoa(outW))
	edH.SetText(strconv.Itoa(outH))
	btnLockAspect := widget.Button{Kind: widget.ButtonIcon, Icon: icons.Lock, Active: true, Tooltip: i18n.Tr("锁定宽高比")}
	btnUnit := widget.Button{Kind: widget.ButtonStandard, Text: "px", Tooltip: i18n.Tr("切换像素 / 百分比缩放")}
	ddFilter := widget.NewDropdown(filterLabels, 0)

	metaInitIdx := 0
	if expOpts.MetadataMode == MetadataKeep {
		metaInitIdx = 1
	} else if expOpts.MetadataMode == MetadataStrip {
		metaInitIdx = 2
	}
	segMeta := widget.NewSegmentedControl([]string{i18n.Tr("精简隐私"), i18n.Tr("保留"), i18n.Tr("全部清除")}, metaInitIdx)
	togSRGB := widget.NewToggle(expOpts.ConvertSRGB)

	// Footer buttons
	btnClassic := widget.Button{Kind: widget.ButtonSubtle, Text: i18n.Tr("经典另存为...")}
	btnBatch := widget.Button{Kind: widget.ButtonSubtle, Text: i18n.Tr("批量压缩…")}
	btnCancel := widget.Button{Kind: widget.ButtonStandard, Text: i18n.Tr("取消")}
	btnSave := widget.Button{Kind: widget.ButtonPrimary, Icon: icons.Save, Text: i18n.Tr("保存")}

	startBaselineCalc := func() {
		if baselineBytes > 0 {
			return
		}
		go func() {
			var buf bytes.Buffer
			enc := png.Encoder{CompressionLevel: png.DefaultCompression}
			if err := enc.Encode(&buf, src.Image); err == nil && buf.Len() > 0 {
				baselineMu.Lock()
				baselineBytes = int64(buf.Len())
				baselineMu.Unlock()
				host.Post(func() {
					if win != nil && !win.Closed() {
						win.Invalidate()
					}
				})
			}
		}()
	}

	syncExt := func(fmtKind Format) {
		name := strings.TrimSpace(edName.Text())
		if name == "" {
			name = "SnipGlyph"
		}
		ext := filepath.Ext(name)
		stem := strings.TrimSuffix(name, ext)
		edName.SetText(stem + "." + string(fmtKind))
	}

	snapshotExportOpts := func() ExportOptions {
		o := expOpts
		o.Format = formats[ddFmt.Selected]
		o.ResizeW = outW
		o.ResizeH = outH
		if src.Caps.DisableResize {
			o.ResizeW = origW
			o.ResizeH = origH
		}
		o.ResizeFilter = resizeFilterSpecs[ddFilter.Selected].filter
		o.MaxThreads = 0 // Interactive single image: use full Rayon parallelism
		return o
	}

	var launchPreviewWorker func()
	launchPreviewWorker = func() {
		go func() {
			for {
				prevMu.Lock()
				if !prevPending {
					prevRunning = false
					prevMu.Unlock()
					return
				}
				myGen := prevPendingGen
				optsSnap := prevPendingOpts
				prevPending = false
				prevMu.Unlock()

				host.Post(func() {
					prevMu.Lock()
					stillCur := prevGen == myGen
					prevMu.Unlock()
					if stillCur && win != nil && !win.Closed() {
						splitView.Encoding = true
						win.Invalidate()
					}
				})

				res, err := Export(src, optsSnap)
				var decodedAfter *imgcodec.DecodedImage
				if err == nil && len(res.Data) > 0 {
					isBitExact := res.Width == origW && res.Height == origH && !optsSnap.ConvertSRGB &&
						((res.Format == FormatPNG && !optsSnap.PNGQuantize && optsSnap.Lossless) ||
							(res.Format == FormatWebP && optsSnap.Lossless && !optsSnap.NearLossless) ||
							res.Format == FormatQOI || res.Format == FormatTIFF)
					if isBitExact && beforeDec != nil {
						// Bit-exact lossless & unresized: reuse original decoded raster without redundant decode!
						decodedAfter = beforeDec
					} else if res.Format == FormatPDF {
						if res.Width != origW || res.Height != origH {
							if rz, rerr := resizeRGBABest(imgToContiguousRGBA(src.Image), origW, origH, res.Width, res.Height, optsSnap.ResizeFilter); rerr == nil {
								decodedAfter = imgcodec.FromNRGBA(rgbaToNRGBA(rz, res.Width, res.Height))
							}
						}
						if decodedAfter == nil {
							decodedAfter = beforeDec
						}
					} else {
						dec, derr := imgcodec.DecodeBytes(context.Background(), res.Data, "."+string(res.Format), imgcodec.DecodeOptions{})
						if derr == nil && dec != nil {
							decodedAfter = dec
						}
					}
				}

				prevMu.Lock()
				isLatest := prevGen == myGen
				if isLatest {
					if err != nil {
						prevErr = err.Error()
						hasCached = false
					} else {
						prevErr = ""
						cachedOpts = optsSnap
						cachedRes = res
						hasCached = true
					}
				}
				prevMu.Unlock()

				if isLatest {
					host.Post(func() {
						prevMu.Lock()
						stillLatest := prevGen == myGen
						prevMu.Unlock()
						if stillLatest && win != nil && !win.Closed() {
							splitView.Encoding = false
							if decodedAfter != nil {
								splitView.SetAfter(decodedAfter)
							}
							win.Invalidate()
						}
					})
				}
			}
		}()
	}

	enqueuePreview := func(myGen uint64, optsSnap ExportOptions) {
		prevMu.Lock()
		if prevGen != myGen {
			prevMu.Unlock()
			return
		}
		prevPending = true
		prevPendingGen = myGen
		prevPendingOpts = optsSnap
		if !prevRunning {
			prevRunning = true
			prevMu.Unlock()
			launchPreviewWorker()
			return
		}
		prevMu.Unlock()
	}

	schedulePreview := func(immediate bool) {
		prevMu.Lock()
		prevGen++
		myGen := prevGen
		if prevTimer != nil {
			prevTimer.Stop()
			prevTimer = nil
		}
		optsSnap := snapshotExportOpts()
		prevMu.Unlock()

		if immediate {
			enqueuePreview(myGen, optsSnap)
			return
		}
		prevMu.Lock()
		prevTimer = time.AfterFunc(140*time.Millisecond, func() {
			enqueuePreview(myGen, optsSnap)
		})
		prevMu.Unlock()
	}

	syncControlsFromOpts := func(curTh *theme.Theme) {
		for i, f := range formats {
			if f == expOpts.Format {
				ddFmt.Selected = i
				break
			}
		}
		if expOpts.PNGQuantize {
			segPNGMode.SetSelected(1, curTh)
		} else {
			segPNGMode.SetSelected(0, curTh)
		}
		if expOpts.Lossless && !expOpts.NearLossless {
			segWebPMode.SetSelected(0, curTh)
		} else if expOpts.NearLossless {
			segWebPMode.SetSelected(1, curTh)
		} else {
			segWebPMode.SetSelected(2, curTh)
		}
		if expOpts.PDFUseJPEG {
			segPDFMode.SetSelected(1, curTh)
		} else {
			segPDFMode.SetSelected(0, curTh)
		}
		slQuality.SetValue(float32(expOpts.Quality))
		slEffort.SetValue(float32(expOpts.Effort))
		slPNGColors.SetValue(float32(expOpts.PNGColors))
		togOptAlpha.SetChecked(expOpts.OptimizeAlpha, curTh)
		togDither.SetChecked(expOpts.PNGDither, curTh)
		togChroma444.SetChecked(expOpts.Chroma444, curTh)
		togProgressive.SetChecked(expOpts.Progressive, curTh)
		togSRGB.SetChecked(expOpts.ConvertSRGB, curTh)
		togAutoScale.SetChecked(expOpts.AllowAutoScale, curTh)
		switch expOpts.MetadataMode {
		case MetadataKeep:
			segMeta.SetSelected(1, curTh)
		case MetadataStrip:
			segMeta.SetSelected(2, curTh)
		default:
			segMeta.SetSelected(0, curTh)
		}
	}

	clearActivePreset := func() {
		for _, b := range presetBtns {
			b.Active = false
		}
	}

	// Wire preset chips
	presetsOrder := []ExportPreset{PresetLosslessArchive, PresetScreenshotBest, PresetWebLite, PresetPngQuant}
	for i, pKind := range presetsOrder {
		idx := i
		pk := pKind
		presetBtns[i].OnClick = func() {
			po := PresetOptions(pk)
			// Ensure preset format is allowed under ExportCapabilities.
			allowed := false
			for _, f := range formats {
				if f == po.Format {
					allowed = true
					break
				}
			}
			if !allowed {
				po.Format = formats[0]
			}
			po.ResizeW = outW
			po.ResizeH = outH
			po.ResizeFilter = expOpts.ResizeFilter
			po.TargetKB = expOpts.TargetKB
			po.AllowAutoScale = expOpts.AllowAutoScale
			po.Now = opts.Meta.Now
			expOpts = po
			for j, b := range presetBtns {
				b.Active = j == idx
			}
			syncControlsFromOpts(theme.Current())
			syncExt(expOpts.Format)
			schedulePreview(true)
			win.Invalidate()
		}
	}

	// Wire canvas toolbar controls
	segView.OnChange = func(idx int) {
		switch idx {
		case 1:
			splitView.Mode = CompareModeAfter
		case 2:
			splitView.Mode = CompareModeBefore
		default:
			splitView.Mode = CompareModeSplit
		}
		win.Invalidate()
	}
	btnZoomOut.OnClick = func() {
		splitView.StepZoom(-1, float32(win.DPI()))
		win.Invalidate()
	}
	btnZoomIn.OnClick = func() {
		splitView.StepZoom(1, float32(win.DPI()))
		win.Invalidate()
	}
	btnZoomFit.OnClick = func() {
		splitView.Fit(float32(win.DPI()))
		win.Invalidate()
	}
	btnZoom100.OnClick = func() {
		splitView.SetZoom100(float32(win.DPI()))
		win.Invalidate()
	}

	// Wire real native COM folder picker (FOS_PICKFOLDERS)
	btnBrowse.OnClick = func() {
		if browseBusy || win == nil || win.Closed() {
			return
		}
		browseBusy = true
		owner := win.HWND()
		initDir := curDir
		go func() {
			picked, ok, err := ShowFolderPickerDialog(owner, initDir, i18n.Tr("选择保存文件夹"))
			host.Post(func() {
				browseBusy = false
				if err != nil || !ok || picked == "" {
					return
				}
				if win != nil && !win.Closed() {
					curDir = picked
					for _, ob := range tabBtns {
						ob.Active = strings.EqualFold(ob.Tooltip, curDir)
					}
					win.Invalidate()
				}
			})
		}()
	}

	ddFmt.OnChange = func(idx int) {
		clearActivePreset()
		f := formats[idx]
		expOpts.Format = f
		if f == FormatPNG {
			expOpts.Lossless = !expOpts.PNGQuantize
		} else if f == FormatWebP {
			expOpts.Lossless = segWebPMode.Selected == 0
			expOpts.NearLossless = segWebPMode.Selected == 1
		} else if f == FormatJPG {
			expOpts.Lossless = false
		} else {
			expOpts.Lossless = true
		}
		syncExt(f)
		schedulePreview(true)
		win.Invalidate()
	}

	segPNGMode.OnChange = func(idx int) {
		clearActivePreset()
		expOpts.PNGQuantize = idx == 1
		expOpts.Lossless = idx == 0
		schedulePreview(true)
		win.Invalidate()
	}
	segWebPMode.OnChange = func(idx int) {
		clearActivePreset()
		expOpts.Lossless = idx == 0
		expOpts.NearLossless = idx == 1
		if idx == 1 && expOpts.Quality > 90 {
			expOpts.Quality = 60
			slQuality.SetValue(60)
		}
		schedulePreview(true)
		win.Invalidate()
	}
	segPDFMode.OnChange = func(idx int) {
		clearActivePreset()
		expOpts.PDFUseJPEG = idx == 1
		schedulePreview(true)
		win.Invalidate()
	}

	slQuality.OnChange = func(v float32) {
		clearActivePreset()
		expOpts.Quality = int(math.Round(float64(v)))
		schedulePreview(false)
	}
	slQuality.OnCommit = func(v float32) {
		expOpts.Quality = int(math.Round(float64(v)))
		schedulePreview(true)
	}
	slEffort.OnChange = func(v float32) {
		clearActivePreset()
		expOpts.Effort = int(math.Round(float64(v)))
		schedulePreview(false)
	}
	slEffort.OnCommit = func(v float32) {
		expOpts.Effort = int(math.Round(float64(v)))
		schedulePreview(true)
	}
	slPNGColors.OnChange = func(v float32) {
		clearActivePreset()
		expOpts.PNGColors = int(math.Round(float64(v)))
		schedulePreview(false)
	}
	slPNGColors.OnCommit = func(v float32) {
		expOpts.PNGColors = int(math.Round(float64(v)))
		schedulePreview(true)
	}

	togOptAlpha.OnChange = func(v bool) {
		clearActivePreset()
		expOpts.OptimizeAlpha = v
		schedulePreview(true)
	}
	togDither.OnChange = func(v bool) {
		clearActivePreset()
		expOpts.PNGDither = v
		schedulePreview(true)
	}
	togChroma444.OnChange = func(v bool) {
		clearActivePreset()
		expOpts.Chroma444 = v
		schedulePreview(true)
	}
	togProgressive.OnChange = func(v bool) {
		clearActivePreset()
		expOpts.Progressive = v
		schedulePreview(true)
	}
	setMatte := func(rgb [3]uint8, activeIdx int) {
		clearActivePreset()
		expOpts.MatteRGB = rgb
		expOpts.HasMatte = true
		btnMatteWhite.Active = activeIdx == 0
		btnMatteBlack.Active = activeIdx == 1
		btnMatteGray.Active = activeIdx == 2
		schedulePreview(true)
		win.Invalidate()
	}
	btnMatteWhite.OnClick = func() { setMatte([3]uint8{255, 255, 255}, 0) }
	btnMatteBlack.OnClick = func() { setMatte([3]uint8{0, 0, 0}, 1) }
	btnMatteGray.OnClick = func() { setMatte([3]uint8{128, 128, 128}, 2) }

	btnAdvToggle.OnClick = func() {
		advancedOpen = !advancedOpen
		if advancedOpen {
			btnAdvToggle.Text = i18n.Tr("高级选项 ▴")
		} else {
			btnAdvToggle.Text = i18n.Tr("高级选项 ▾")
		}
		win.Invalidate()
	}
	togAutoScale.OnChange = func(v bool) {
		expOpts.AllowAutoScale = v
		if expOpts.TargetKB > 0 {
			schedulePreview(true)
		}
	}
	segMeta.OnChange = func(idx int) {
		clearActivePreset()
		switch idx {
		case 1:
			expOpts.MetadataMode = MetadataKeep
		case 2:
			expOpts.MetadataMode = MetadataStrip
		default:
			expOpts.MetadataMode = MetadataPrivacy
		}
		schedulePreview(true)
		win.Invalidate()
	}
	togSRGB.OnChange = func(v bool) {
		clearActivePreset()
		expOpts.ConvertSRGB = v
		schedulePreview(true)
	}
	ddFilter.OnChange = func(idx int) {
		expOpts.ResizeFilter = resizeFilterSpecs[idx].filter
		if outW != origW || outH != origH {
			schedulePreview(true)
		}
		win.Invalidate()
	}

	onTargetKBEdited := func(txt string) {
		s := strings.TrimSpace(txt)
		if s == "" {
			if expOpts.TargetKB != 0 {
				expOpts.TargetKB = 0
				schedulePreview(false)
			}
			return
		}
		v, err := strconv.Atoi(s)
		if err != nil || v < 0 {
			return
		}
		if v != expOpts.TargetKB {
			expOpts.TargetKB = v
			schedulePreview(false)
		}
	}

	onWidthEdited := func(txt string) {
		if syncingWH {
			return
		}
		v, err := strconv.Atoi(strings.TrimSpace(txt))
		if err != nil || v <= 0 {
			return
		}
		syncingWH = true
		if usePercent {
			outW = max(1, int(math.Round(float64(origW)*float64(v)/100)))
			if lockAspect {
				outH = max(1, int(math.Round(float64(origH)*float64(v)/100)))
				edH.SetText(strconv.Itoa(v))
			}
		} else {
			outW = min(16384, v)
			if lockAspect {
				outH = max(1, int(math.Round(float64(outW)/aspect)))
				edH.SetText(strconv.Itoa(outH))
			}
		}
		syncingWH = false
		schedulePreview(false)
	}
	onHeightEdited := func(txt string) {
		if syncingWH {
			return
		}
		v, err := strconv.Atoi(strings.TrimSpace(txt))
		if err != nil || v <= 0 {
			return
		}
		syncingWH = true
		if usePercent {
			outH = max(1, int(math.Round(float64(origH)*float64(v)/100)))
			if lockAspect {
				outW = max(1, int(math.Round(float64(origW)*float64(v)/100)))
				edW.SetText(strconv.Itoa(v))
			}
		} else {
			outH = min(16384, v)
			if lockAspect {
				outW = max(1, int(math.Round(float64(outH)*aspect)))
				edW.SetText(strconv.Itoa(outW))
			}
		}
		syncingWH = false
		schedulePreview(false)
	}

	btnLockAspect.OnClick = func() {
		lockAspect = !lockAspect
		btnLockAspect.Active = lockAspect
		if lockAspect {
			btnLockAspect.Icon = icons.Lock
		} else {
			btnLockAspect.Icon = icons.Unlock
		}
		win.Invalidate()
	}
	ddPreset.OnChange = func(idx int) {
		syncingWH = true
		if idx == 0 {
			outW, outH = origW, origH
		} else {
			si := 0
			for _, p := range sizePresets {
				if !p.HasSize {
					continue
				}
				si++
				if si == idx {
					outW, outH = p.Width, p.Height
					lockAspect = p.LockAspect
					btnLockAspect.Active = lockAspect
					break
				}
			}
		}
		if usePercent {
			edW.SetText(strconv.Itoa(int(math.Round(float64(outW) * 100 / float64(origW)))))
			edH.SetText(strconv.Itoa(int(math.Round(float64(outH) * 100 / float64(origH)))))
		} else {
			edW.SetText(strconv.Itoa(outW))
			edH.SetText(strconv.Itoa(outH))
		}
		syncingWH = false
		schedulePreview(true)
		win.Invalidate()
	}
	btnUnit.OnClick = func() {
		syncingWH = true
		usePercent = !usePercent
		if usePercent {
			btnUnit.Text = "%"
			edW.SetText(strconv.Itoa(int(math.Round(float64(outW) * 100 / float64(origW)))))
			edH.SetText(strconv.Itoa(int(math.Round(float64(outH) * 100 / float64(origH)))))
		} else {
			btnUnit.Text = "px"
			edW.SetText(strconv.Itoa(outW))
			edH.SetText(strconv.Itoa(outH))
		}
		syncingWH = false
		win.Invalidate()
	}
	btnResetSz.OnClick = func() {
		syncingWH = true
		outW, outH = origW, origH
		ddPreset.Selected = 0
		if usePercent {
			edW.SetText("100")
			edH.SetText("100")
		} else {
			edW.SetText(strconv.Itoa(origW))
			edH.SetText(strconv.Itoa(origH))
		}
		syncingWH = false
		schedulePreview(true)
		win.Invalidate()
	}

	closeWin := func() {
		prevMu.Lock()
		prevGen++
		if prevTimer != nil {
			prevTimer.Stop()
			prevTimer = nil
		}
		prevMu.Unlock()
		if win != nil && !win.Closed() {
			saveWinMu.Lock()
			saveLastW = int(win.WidthDIP())
			saveLastH = int(win.HeightDIP())
			saveLastTopMost = topMost
			saveWinMu.Unlock()
			win.FadeClose(th.ReducedMotion, nil)
		}
	}
	tb.OnClose = closeWin
	btnCancel.OnClick = closeWin
	pinBtn.OnClick = func() {
		topMost = !topMost
		pinBtn.Active = topMost
		if win != nil {
			win.SetTopMost(topMost)
			win.Invalidate()
		}
	}

	commitExportToPath := func(targetPath string, conflict ConflictPolicy, overrideFmt Format) {
		if saving {
			return
		}
		saving = true
		btnSave.Disabled = true
		statusMsg = i18n.Tr("正在保存...")
		win.Invalidate()

		optsSnap := snapshotExportOpts()
		if overrideFmt != "" {
			optsSnap.Format = overrideFmt
		}

		go func() {
			var payload []byte
			prevMu.Lock()
			if hasCached && cachedOpts == optsSnap && len(cachedRes.Data) > 0 {
				payload = cachedRes.Data
			}
			prevMu.Unlock()

			if len(payload) == 0 {
				res, err := Export(src, optsSnap)
				if err != nil {
					host.Post(func() {
						if win != nil && !win.Closed() {
							saving = false
							btnSave.Disabled = false
							statusMsg = i18n.Tr("编码失败: ") + err.Error()
							win.Invalidate()
						}
					})
					return
				}
				payload = res.Data
			}

			saved, err := WriteBytes(targetPath, payload, conflict, true)
			if err != nil {
				host.Post(func() {
					if win != nil && !win.Closed() {
						saving = false
						btnSave.Disabled = false
						statusMsg = i18n.Tr("保存失败: ") + err.Error()
						win.Invalidate()
					}
				})
				return
			}
			host.Post(func() {
				closeWin()
				if opts.OnSaved != nil {
					go opts.OnSaved(saved)
				}
			})
		}()
	}

	btnClassic.OnClick = func() {
		curName := strings.TrimSpace(edName.Text())
		if curName == "" {
			curName = initName
		}
		dirSnap := curDir
		go func() {
			if picked, ok, _ := ShowClassicSaveDialog(dirSnap, curName); ok && picked != "" {
				host.Post(func() {
					if win != nil && !win.Closed() {
						commitExportToPath(picked, ConflictOverwrite, FormatFromExt(picked))
					}
				})
				return
			}
			if opts.OnClassic != nil {
				host.Post(func() {
					closeWin()
					go opts.OnClassic()
				})
			}
		}()
	}

	btnBatch.OnClick = func() {
		if opts.OnOpenBatch == nil {
			return
		}
		var initial []string
		if src.SourcePath != "" {
			initial = []string{src.SourcePath}
		}
		closeWin()
		go opts.OnOpenBatch(initial)
	}

	btnSave.OnClick = func() {
		rawName := strings.TrimSpace(edName.Text())
		if d, f, ok := ParseFileURL(rawName); ok {
			curDir = d
			rawName = f
		}
		if rawName == "" {
			rawName = ExpandTemplate(DefaultFilenameTemplate, opts.Meta, false)
		}
		target := filepath.Join(curDir, ExpandTemplate(rawName, opts.Meta, false))
		commitExportToPath(target, opts.Conflict, formats[ddFmt.Selected])
	}

	// Initial baseline + preview jobs start right after host.NewWindow succeeds.

	// Layout state variables computed every frame (supports smooth scrolling in right inspector).
	var panelRect gfx.Rect
	var deltaRect gfx.Rect
	var compCardRect gfx.Rect
	var secPos struct {
		pathY    float32
		fmtY     float32
		qualY    float32
		effortY  float32
		colorsY  float32
		alphaY   float32
		ditherY  float32
		chromaY  float32
		progY    float32
		matteY   float32
		staticY  float32
		targetY  float32
		scaleY   float32
		resizeY  float32
		filterY  float32
		metaY    float32
		srgbY    float32
	}

	allEds := []*text.Editor{edName, edTargetKB, edW, edH}
	focusedEd := edName

	layout := func(w, h float32) {
		tb.Layout(w, false)
		rightW := float32(356)
		footerH := float32(52)
		topY := tb.Height + 8

		// Left Squoosh preview column
		leftX := float32(14)
		leftW := max(260, w-rightW-28)
		segView.Bounds = gfx.Rect{X: leftX, Y: topY, W: 168, H: 28}
		btnZoomIn.Bounds = gfx.Rect{X: leftX + leftW - 28, Y: topY, W: 28, H: 28}
		btnZoom100.Bounds = gfx.Rect{X: btnZoomIn.Bounds.X - 40, Y: topY, W: 36, H: 28}
		btnZoomFit.Bounds = gfx.Rect{X: btnZoom100.Bounds.X - 48, Y: topY, W: 44, H: 28}
		btnZoomOut.Bounds = gfx.Rect{X: btnZoomFit.Bounds.X - 32, Y: topY, W: 28, H: 28}

		deltaH := float32(34)
		canvasY := topY + 36
		canvasH := max(160, h-footerH-deltaH-canvasY-12)
		splitView.Bounds = gfx.Rect{X: leftX, Y: canvasY, W: leftW, H: canvasH}
		deltaRect = gfx.Rect{X: leftX, Y: splitView.Bounds.Bottom() + 8, W: leftW, H: deltaH}

		// Right scrollable inspector viewport
		panelRect = gfx.Rect{X: w - rightW, Y: topY, W: rightW - 10, H: max(120, h-footerH-topY-6)}
		rx := panelRect.X + 8
		rw := motion.ContentRect(panelRect).W - 8 // stop at the scrollbar gutter
		scrollOff := scroller.Offset()
		y := panelRect.Y + 2 - scrollOff
		startY := y

		// Reset conditional control bounds to empty so hidden controls never hit-test.
		segPNGMode.Bounds = gfx.Rect{}
		segWebPMode.Bounds = gfx.Rect{}
		segPDFMode.Bounds = gfx.Rect{}
		slQuality.Bounds = gfx.Rect{}
		slEffort.Bounds = gfx.Rect{}
		slPNGColors.Bounds = gfx.Rect{}
		togOptAlpha.Bounds = gfx.Rect{}
		togDither.Bounds = gfx.Rect{}
		togChroma444.Bounds = gfx.Rect{}
		togProgressive.Bounds = gfx.Rect{}
		btnMatteWhite.Bounds = gfx.Rect{}
		btnMatteBlack.Bounds = gfx.Rect{}
		btnMatteGray.Bounds = gfx.Rect{}
		edTargetKB.SetBounds(gfx.Rect{})
		togAutoScale.Bounds = gfx.Rect{}
		ddPreset.Bounds = gfx.Rect{}
		btnResetSz.Bounds = gfx.Rect{}
		edW.SetBounds(gfx.Rect{})
		btnLockAspect.Bounds = gfx.Rect{}
		edH.SetBounds(gfx.Rect{})
		btnUnit.Bounds = gfx.Rect{}
		ddFilter.Bounds = gfx.Rect{}
		segMeta.Bounds = gfx.Rect{}
		togSRGB.Bounds = gfx.Rect{}
		secPos = struct {
			pathY, fmtY, qualY, effortY, colorsY, alphaY, ditherY, chromaY, progY, matteY, staticY, targetY, scaleY, resizeY, filterY, metaY, srgbY float32
		}{}

		// 1) Smart preset chips (4 equal buttons)
		pGap := float32(5)
		pW := (rw - pGap*3) / 4
		for i, b := range presetBtns {
			b.Bounds = gfx.Rect{X: rx + float32(i)*(pW+pGap), Y: y, W: pW, H: 27}
		}
		y += 35

		// 2) Favorite folder chips + native Folder Picker button + dir readout + filename
		tx := rx
		maxTabRight := rx + rw - 34
		for _, b := range tabBtns {
			bw := min(84, max(54, float32(len([]rune(b.Text))*11+18)))
			if tx+bw > maxTabRight {
				bw = max(0, maxTabRight-tx)
			}
			b.Bounds = gfx.Rect{X: tx, Y: y, W: bw, H: 26}
			tx += bw + 5
		}
		btnBrowse.Bounds = gfx.Rect{X: rx + rw - 28, Y: y, W: 28, H: 26}
		y += 30
		secPos.pathY = y
		y += 18
		edName.SetBounds(gfx.Rect{X: rx, Y: y, W: rw, H: 30})
		y += 38

		// 3) Output format dropdown
		secPos.fmtY = y
		y += 18
		ddFmt.Bounds = gfx.Rect{X: rx, Y: y, W: rw, H: 30}
		y += 38

		// 4) Format-adaptive compression card
		cardTop := y
		cx := rx + 10
		cw := rw - 20
		y += 10
		curFmt := formats[ddFmt.Selected]

		switch curFmt {
		case FormatPNG:
			segPNGMode.Bounds = gfx.Rect{X: cx, Y: y, W: cw, H: 28}
			y += 36
			if expOpts.PNGQuantize {
				secPos.colorsY = y
				slPNGColors.Bounds = gfx.Rect{X: cx + 76, Y: y - 2, W: cw - 76, H: 24}
				y += 28
				secPos.ditherY = y
				togDither.Bounds = gfx.Rect{X: cx + cw - 40, Y: y, W: 40, H: 20}
				y += 28
				secPos.effortY = y
				slEffort.Bounds = gfx.Rect{X: cx + 76, Y: y - 2, W: cw - 76, H: 24}
				y += 26
			} else {
				secPos.effortY = y
				slEffort.Bounds = gfx.Rect{X: cx + 76, Y: y - 2, W: cw - 76, H: 24}
				y += 28
				secPos.alphaY = y
				togOptAlpha.Bounds = gfx.Rect{X: cx + cw - 40, Y: y, W: 40, H: 20}
				y += 26
			}
		case FormatWebP:
			segWebPMode.Bounds = gfx.Rect{X: cx, Y: y, W: cw, H: 28}
			y += 36
			if !expOpts.Lossless || expOpts.NearLossless {
				secPos.qualY = y
				slQuality.Bounds = gfx.Rect{X: cx + 64, Y: y - 2, W: cw - 64, H: 24}
				y += 28
			}
			secPos.effortY = y
			slEffort.Bounds = gfx.Rect{X: cx + 64, Y: y - 2, W: cw - 64, H: 24}
			y += 26
		case FormatJPG:
			secPos.qualY = y
			slQuality.Bounds = gfx.Rect{X: cx + 64, Y: y - 2, W: cw - 64, H: 24}
			y += 28
			secPos.chromaY = y
			togChroma444.Bounds = gfx.Rect{X: cx + cw - 40, Y: y, W: 40, H: 20}
			y += 28
			secPos.progY = y
			togProgressive.Bounds = gfx.Rect{X: cx + cw - 40, Y: y, W: 40, H: 20}
			y += 26
			if imgHasAlpha {
				secPos.matteY = y
				mw := float32(34)
				btnMatteGray.Bounds = gfx.Rect{X: cx + cw - mw, Y: y - 2, W: mw, H: 24}
				btnMatteBlack.Bounds = gfx.Rect{X: btnMatteGray.Bounds.X - mw - 4, Y: y - 2, W: mw, H: 24}
				btnMatteWhite.Bounds = gfx.Rect{X: btnMatteBlack.Bounds.X - mw - 4, Y: y - 2, W: mw, H: 24}
				y += 28
			}
		case FormatPDF:
			segPDFMode.Bounds = gfx.Rect{X: cx, Y: y, W: cw, H: 28}
			y += 34
			if expOpts.PDFUseJPEG {
				secPos.qualY = y
				slQuality.Bounds = gfx.Rect{X: cx + 64, Y: y - 2, W: cw - 64, H: 24}
				y += 26
			}
		default: // QOI / TIFF / BMP
			secPos.staticY = y
			y += 24
		}
		y += 6
		compCardRect = gfx.Rect{X: rx, Y: cardTop, W: rw, H: y - cardTop}
		y += 10

		// 5) Collapsible Advanced Options drawer
		btnAdvToggle.Bounds = gfx.Rect{X: rx, Y: y, W: rw, H: 28}
		y += 34
		if advancedOpen {
			// Target KB + auto-scale
			secPos.targetY = y
			edTargetKB.SetBounds(gfx.Rect{X: rx + 104, Y: y - 2, W: 76, H: 28})
			togAutoScale.Bounds = gfx.Rect{X: rx + rw - 40, Y: y + 2, W: 40, H: 20}
			secPos.scaleY = y
			y += 36

			// Resize controls (if permitted)
			if !src.Caps.DisableResize {
				secPos.resizeY = y
				y += 18
				ddPreset.Bounds = gfx.Rect{X: rx, Y: y, W: rw - 64, H: 28}
				btnResetSz.Bounds = gfx.Rect{X: rx + rw - 58, Y: y, W: 58, H: 28}
				y += 34
				edW.SetBounds(gfx.Rect{X: rx, Y: y, W: 78, H: 28})
				btnLockAspect.Bounds = gfx.Rect{X: rx + 82, Y: y, W: 28, H: 28}
				edH.SetBounds(gfx.Rect{X: rx + 114, Y: y, W: 78, H: 28})
				btnUnit.Bounds = gfx.Rect{X: rx + 198, Y: y, W: rw - 198, H: 28}
				y += 34
				secPos.filterY = y
				ddFilter.Bounds = gfx.Rect{X: rx + 72, Y: y - 2, W: rw - 72, H: 28}
				y += 36
			}

			// Metadata policy & sRGB conversion
			secPos.metaY = y
			y += 18
			segMeta.Bounds = gfx.Rect{X: rx, Y: y, W: rw, H: 28}
			y += 34
			secPos.srgbY = y
			togSRGB.Bounds = gfx.Rect{X: rx + rw - 40, Y: y, W: 40, H: 20}
			y += 30
		}

		contentH := (y - startY) + 12
		scroller.SetBounds(contentH, panelRect.H)

		// Footer buttons
		footY := h - footerH + 9
		btnClassic.Bounds = gfx.Rect{X: 14, Y: footY, W: 108, H: 32}
		if opts.OnOpenBatch != nil && !src.Caps.DisableBatch {
			btnBatch.Bounds = gfx.Rect{X: btnClassic.Bounds.Right() + 8, Y: footY, W: 96, H: 32}
		} else {
			btnBatch.Bounds = gfx.Rect{}
		}
		btnSave.Bounds = gfx.Rect{X: w - 14 - 96, Y: footY, W: 96, H: 34}
		btnCancel.Bounds = gfx.Rect{X: btnSave.Bounds.X - 84, Y: footY, W: 76, H: 34}
	}

	var err error
	win, err = host.NewWindow(host.WindowConfig{
		Title:        i18n.Tr("导出与压缩"),
		WidthDIP:     winW,
		HeightDIP:    winH,
		MinWidthDIP:  760,
		MinHeightDIP: 520,
		Resizable:    true,
		Frameless:    true,
		TopMost:      topMost,
		Backdrop:     th.HostBackdrop,
		Dark:         th.Dark,
		Round:        host.RoundDefault,
		OnHitTest:    func(x, y float32) host.HitResult { return tb.HitTest(x, y) },
		OnDestroy: func() {
			prevMu.Lock()
			prevGen++
			if prevTimer != nil {
				prevTimer.Stop()
				prevTimer = nil
			}
			prevMu.Unlock()
			splitView.Close()
		},
		OnEvent: func(ev host.Event) {
			curTh := theme.Current()
			now := time.Now()

			// 1) Open dropdown overlays always take top priority
			for _, dd := range []*widget.Dropdown{ddFmt, ddPreset, ddFilter} {
				if c, d := dd.HandleOverlayEvent(win, ev, curTh, win.HeightDIP()); c || d {
					if d {
						win.Invalidate()
					}
					if c {
						return
					}
				}
			}

			// 2) Global keyboard shortcuts (Esc, Enter, Space hold-to-peek original, Tab)
			if ev.Kind == host.EventKeyDown {
				switch ev.VK {
				case 0x1B: // Esc
					closeWin()
					return
				case 0x0D: // Enter -> Instant Save
					btnSave.OnClick()
					return
				case 0x20: // Space -> Hold to peek original when not typing
					if focusedEd == nil {
						if !splitView.PeekBefore {
							splitView.PeekBefore = true
							win.Invalidate()
						}
						return
					}
				case 0x09: // Tab cycles visible editors
					var visEds []*text.Editor
					for _, ed := range allEds {
						if !ed.Bounds().Empty() {
							visEds = append(visEds, ed)
						}
					}
					if len(visEds) > 0 {
						curIdx := 0
						for i, ed := range visEds {
							if ed == focusedEd {
								curIdx = i
								break
							}
						}
						nextIdx := (curIdx + 1) % len(visEds)
						if ev.Mods.Shift {
							nextIdx = (curIdx + len(visEds) - 1) % len(visEds)
						}
						for _, ed := range allEds {
							ed.Focus(win, ed == visEds[nextIdx], curTh.ReducedMotion)
						}
						focusedEd = visEds[nextIdx]
						win.Invalidate()
						return
					}
				}
			} else if ev.Kind == host.EventKeyUp && ev.VK == 0x20 {
				if splitView.PeekBefore {
					splitView.PeekBefore = false
					win.Invalidate()
					return
				}
			}

			// 3) Title bar
			if c, d := tb.HandleEvent(win, ev, curTh); c || d {
				if d {
					win.Invalidate()
				}
				if c {
					return
				}
			}

			// 4) Left SplitCompareView canvas interaction (split drag, pan, wheel zoom, dbl-click)
			if c, d := splitView.HandleEvent(win, ev, float32(win.DPI())); c || d {
				if ev.Kind == host.EventMouseDown && focusedEd != nil {
					for _, ed := range allEds {
						ed.Focus(win, false, curTh.ReducedMotion)
					}
					focusedEd = nil
				}
				if d {
					win.Invalidate()
				}
				if c {
					return
				}
			}

			// 5) Right inspector wheel scroll (only if not captured by a slider)
			if ev.Kind == host.EventMouseWheel && panelRect.Contains(ev.X, ev.Y) {
				handledBySlider := false
				for _, sl := range []*widget.Slider{slQuality, slEffort, slPNGColors} {
					if !sl.Bounds.Empty() && sl.Bounds.Contains(ev.X, ev.Y) {
						if c, d := sl.HandleEvent(win, ev, curTh); c || d {
							handledBySlider = c
							if d {
								win.Invalidate()
							}
						}
					}
				}
				if handledBySlider {
					return
				}
				if scroller.MaxOffset() > 0 {
					scroller.OnWheel(ev.WheelDelta, host.WheelScrollLines(), now, curTh.ReducedMotion)
					win.Invalidate()
					return
				}
			}

			// 6) Text editors focus & input
			if ev.Kind == host.EventMouseDown {
				focusedEd = nil
				for _, ed := range allEds {
					in := !ed.Bounds().Empty() && ed.Bounds().Contains(ev.X, ev.Y)
					ed.Focus(win, in, curTh.ReducedMotion)
					if in {
						focusedEd = ed
					}
				}
			}
			for _, ed := range allEds {
				if ed.Bounds().Empty() {
					continue
				}
				if ed == focusedEd || ev.Kind == host.EventMouseMove || ev.Kind == host.EventMouseDown || ev.Kind == host.EventMouseUp {
					before := ed.Text()
					c, d := ed.HandleEvent(win, ev, curTh)
					if ed.Text() != before {
						switch ed {
						case edW:
							onWidthEdited(edW.Text())
						case edH:
							onHeightEdited(edH.Text())
						case edTargetKB:
							onTargetKBEdited(edTargetKB.Text())
						}
						d = true
					}
					if d {
						win.Invalidate()
					}
					if c {
						return
					}
				}
			}

			// 7) Sliders, SegmentedControls, Toggles, Dropdowns
			for _, sl := range []*widget.Slider{slQuality, slEffort, slPNGColors} {
				if c, d := sl.HandleEvent(win, ev, curTh); c || d {
					if d {
						win.Invalidate()
					}
					if c {
						return
					}
				}
			}
			for _, seg := range []*widget.SegmentedControl{segView, segPNGMode, segWebPMode, segPDFMode, segMeta} {
				if c, d := seg.HandleEvent(win, ev, curTh); c || d {
					if d {
						win.Invalidate()
					}
					if c {
						return
					}
				}
			}
			for _, tog := range []*widget.Toggle{togOptAlpha, togDither, togChroma444, togProgressive, togAutoScale, togSRGB} {
				if c, d := tog.HandleEvent(win, ev, curTh); c || d {
					if d {
						win.Invalidate()
					}
					if c {
						return
					}
				}
			}
			for _, dd := range []*widget.Dropdown{ddFmt, ddPreset, ddFilter} {
				if dd.Bounds.Empty() {
					continue
				}
				if c, d := dd.HandleEvent(win, ev, curTh); c || d {
					if d {
						win.Invalidate()
					}
					if c {
						return
					}
				}
			}

			// 8) Buttons + tooltips
			allBtns := []*widget.Button{
				&btnZoomOut, &btnZoomFit, &btnZoom100, &btnZoomIn,
				&btnBrowse, &btnMatteWhite, &btnMatteBlack, &btnMatteGray,
				&btnAdvToggle, &btnResetSz, &btnLockAspect, &btnUnit,
				&btnClassic, &btnBatch, &btnCancel, &btnSave,
			}
			allBtns = append(allBtns, presetBtns...)
			allBtns = append(allBtns, tabBtns...)

			var hovTip string
			var hovRect gfx.Rect
			for _, b := range allBtns {
				if b.Bounds.Empty() {
					continue
				}
				if c, d := b.HandleEvent(win, ev, curTh); c || d {
					if d {
						win.Invalidate()
					}
					if c {
						tip.Dismiss()
						return
					}
				}
				if !b.Disabled && b.Tooltip != "" && b.Bounds.Contains(ev.X, ev.Y) {
					hovTip = b.Tooltip
					hovRect = b.Bounds
				}
			}
			if ev.Kind == host.EventMouseMove {
				tip.SetTarget(hovTip, hovRect, now)
			} else if ev.Kind == host.EventMouseLeave {
				tip.Dismiss()
			}
		},
		OnRender: func(c *gfx.Canvas, now time.Time) bool {
			curTh := theme.Current()
			pal := curTh.Palette
			w, h := c.Width(), c.Height()
			_, anim := scroller.Update(now)
			layout(w, h)

			if !win.Transparent() {
				c.FillRect(c.Bounds(), pal.WindowBg)
			}
			if tb.Draw(c, curTh, now) {
				anim = true
			}

			// Left column: Canvas controls + Squoosh SplitCompareView + Live Delta Pill
			if segView.Draw(c, curTh, now) {
				anim = true
			}
			for _, b := range []*widget.Button{&btnZoomOut, &btnZoomFit, &btnZoom100, &btnZoomIn} {
				if b.Draw(c, curTh, now) {
					anim = true
				}
			}
			splitView.Draw(c, win.Surface(), curTh)

			// Live Delta Pill bar below canvas
			c.FillRoundedRect(deltaRect, 7, pal.Layer)
			c.StrokeRoundedRect(deltaRect, 7, pal.Stroke, 1)

			prevMu.Lock()
			hasRes := hasCached
			resSnap := cachedRes
			errSnap := prevErr
			prevMu.Unlock()
			baselineMu.Lock()
			baseB := baselineBytes
			baselineMu.Unlock()

			leftMetaTxt := fmt.Sprintf("%d × %d px", outW, outH)
			if hasRes {
				leftMetaTxt = fmt.Sprintf("%d × %d px · %s", resSnap.Width, resSnap.Height, strings.ToUpper(string(resSnap.Format)))
			}
			c.DrawText(leftMetaTxt, gfx.Rect{X: deltaRect.X + 10, Y: deltaRect.Y, W: 165, H: deltaRect.H}, gfx.TextStyle{
				Family: curTh.FontMono, Size: 11.5, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter, Tabular: true, Ellipsis: true,
			}, pal.Ink2)

			var rightTxt string
			rightCol := pal.Ink2
			if statusMsg != "" {
				rightTxt = statusMsg
				rightCol = pal.Danger
				if saving {
					rightCol = pal.Accent
				}
			} else if errSnap != "" {
				rightTxt = errSnap
				rightCol = pal.Danger
			} else if hasRes {
				_, deltaLbl, bloated := FormatDelta(baseB, int64(len(resSnap.Data)))
				ms := max(1, int(resSnap.Duration.Milliseconds()))
				if resSnap.FloorExceeded {
					rightTxt = fmt.Sprintf("%s · %s", deltaLbl, i18n.Tr("已达极限仍超目标"))
					rightCol = pal.Danger
				} else if bloated {
					rightTxt = fmt.Sprintf("%s · %dms", deltaLbl, ms)
					rightCol = pal.Danger
				} else {
					rightTxt = fmt.Sprintf("%s · %dms", deltaLbl, ms)
					rightCol = pal.Success
				}
			} else {
				rightTxt = i18n.Tr("按住空格对比原图")
			}
			c.DrawText(rightTxt, gfx.Rect{X: deltaRect.X + 178, Y: deltaRect.Y, W: max(60, deltaRect.W-188), H: deltaRect.H}, gfx.TextStyle{
				Family: curTh.FontMono, Size: 11.5, Weight: com.DWRITE_FONT_WEIGHT_SEMI_BOLD, Align: gfx.AlignTrailing, VAlign: gfx.VAlignCenter, Tabular: true, Ellipsis: true,
			}, rightCol)

			// Right scrollable inspector
			c.PushClip(panelRect)
			rx := panelRect.X + 8
			rw := motion.ContentRect(panelRect).W - 8 // stop at the scrollbar gutter
			lblSt := gfx.TextStyle{Family: curTh.FontSans, Size: 11.5, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter}
			subSt := gfx.TextStyle{Family: curTh.FontSans, Size: 11, Weight: com.DWRITE_FONT_WEIGHT_REGULAR, VAlign: gfx.VAlignCenter, Ellipsis: true}

			for _, b := range presetBtns {
				if b.Draw(c, curTh, now) {
					anim = true
				}
			}
			for _, b := range tabBtns {
				if b.Draw(c, curTh, now) {
					anim = true
				}
			}
			if btnBrowse.Draw(c, curTh, now) {
				anim = true
			}
			c.DrawText(curDir, gfx.Rect{X: rx, Y: secPos.pathY, W: rw, H: 16}, subSt, pal.Ink3)
			if edName.Draw(c, curTh, now) {
				anim = true
			}

			c.DrawText(i18n.Tr("输出格式"), gfx.Rect{X: rx, Y: secPos.fmtY, W: rw, H: 16}, lblSt, pal.Ink2)
			if ddFmt.Draw(c, curTh, now) {
				anim = true
			}

			// Compression card background
			c.FillRoundedRect(compCardRect, 8, pal.Layer)
			c.StrokeRoundedRect(compCardRect, 8, pal.Stroke, 1)

			cx := rx + 10
			cw := rw - 20
			for _, seg := range []*widget.SegmentedControl{segPNGMode, segWebPMode, segPDFMode} {
				if !seg.Bounds.Empty() && seg.Draw(c, curTh, now) {
					anim = true
				}
			}
			if !slQuality.Bounds.Empty() {
				c.DrawText(i18n.Tr("画质"), gfx.Rect{X: cx, Y: secPos.qualY, W: 62, H: 20}, lblSt, pal.Ink2)
				if slQuality.Draw(c, curTh, now) {
					anim = true
				}
			}
			if !slPNGColors.Bounds.Empty() {
				c.DrawText(i18n.Tr("色板数"), gfx.Rect{X: cx, Y: secPos.colorsY, W: 72, H: 20}, lblSt, pal.Ink2)
				if slPNGColors.Draw(c, curTh, now) {
					anim = true
				}
			}
			if !slEffort.Bounds.Empty() {
				c.DrawText(i18n.Tr("压缩力度"), gfx.Rect{X: cx, Y: secPos.effortY, W: 72, H: 20}, lblSt, pal.Ink2)
				if slEffort.Draw(c, curTh, now) {
					anim = true
				}
			}
			if !togOptAlpha.Bounds.Empty() {
				c.DrawText(i18n.Tr("优化透明像素"), gfx.Rect{X: cx, Y: secPos.alphaY, W: cw - 48, H: 20}, lblSt, pal.Ink)
				if togOptAlpha.Draw(c, curTh, now) {
					anim = true
				}
			}
			if !togDither.Bounds.Empty() {
				c.DrawText(i18n.Tr("误差扩散抖动"), gfx.Rect{X: cx, Y: secPos.ditherY, W: cw - 48, H: 20}, lblSt, pal.Ink)
				if togDither.Draw(c, curTh, now) {
					anim = true
				}
			}
			if !togChroma444.Bounds.Empty() {
				c.DrawText(i18n.Tr("4:4:4 锐利文字"), gfx.Rect{X: cx, Y: secPos.chromaY, W: cw - 48, H: 20}, lblSt, pal.Ink)
				if togChroma444.Draw(c, curTh, now) {
					anim = true
				}
			}
			if !togProgressive.Bounds.Empty() {
				c.DrawText(i18n.Tr("渐进式扫描"), gfx.Rect{X: cx, Y: secPos.progY, W: cw - 48, H: 20}, lblSt, pal.Ink)
				if togProgressive.Draw(c, curTh, now) {
					anim = true
				}
			}
			if !btnMatteWhite.Bounds.Empty() {
				c.DrawText(i18n.Tr("透明底色"), gfx.Rect{X: cx, Y: secPos.matteY, W: 80, H: 20}, lblSt, pal.Ink)
				for _, mb := range []*widget.Button{&btnMatteWhite, &btnMatteBlack, &btnMatteGray} {
					if mb.Draw(c, curTh, now) {
						anim = true
					}
				}
			}
			if secPos.staticY > 0 {
				c.DrawText(i18n.Tr("纯无损直出 · 保留全部原始像素"), gfx.Rect{X: cx, Y: secPos.staticY, W: cw, H: 20}, subSt, pal.Ink2)
			}

			// Collapsible Advanced section
			if btnAdvToggle.Draw(c, curTh, now) {
				anim = true
			}
			if advancedOpen {
				c.DrawText(i18n.Tr("限制体积 ≤ KB"), gfx.Rect{X: rx, Y: secPos.targetY + 2, W: 100, H: 20}, lblSt, pal.Ink2)
				if edTargetKB.Draw(c, curTh, now) {
					anim = true
				}
				c.DrawText(i18n.Tr("缩图"), gfx.Rect{X: rx + rw - 78, Y: secPos.scaleY + 2, W: 36, H: 20}, subSt, pal.Ink2)
				if togAutoScale.Draw(c, curTh, now) {
					anim = true
				}

				if !src.Caps.DisableResize {
					c.DrawText(i18n.Tr("尺寸缩放"), gfx.Rect{X: rx, Y: secPos.resizeY, W: rw, H: 16}, lblSt, pal.Ink2)
					if ddPreset.Draw(c, curTh, now) {
						anim = true
					}
					if btnResetSz.Draw(c, curTh, now) {
						anim = true
					}
					if edW.Draw(c, curTh, now) {
						anim = true
					}
					if btnLockAspect.Draw(c, curTh, now) {
						anim = true
					}
					if edH.Draw(c, curTh, now) {
						anim = true
					}
					if btnUnit.Draw(c, curTh, now) {
						anim = true
					}
					c.DrawText(i18n.Tr("缩放算法"), gfx.Rect{X: rx, Y: secPos.filterY + 2, W: 70, H: 20}, lblSt, pal.Ink2)
					if ddFilter.Draw(c, curTh, now) {
						anim = true
					}
				}

				c.DrawText(i18n.Tr("元数据策略"), gfx.Rect{X: rx, Y: secPos.metaY, W: rw, H: 16}, lblSt, pal.Ink2)
				if segMeta.Draw(c, curTh, now) {
					anim = true
				}
				c.DrawText(i18n.Tr("转为标准 sRGB"), gfx.Rect{X: rx, Y: secPos.srgbY, W: rw - 48, H: 20}, lblSt, pal.Ink)
				if togSRGB.Draw(c, curTh, now) {
					anim = true
				}
			}

			// Overlay scrollbar for right inspector
			if thumb, ok := scroller.ThumbRect(panelRect); ok {
				op, _ := scroller.BarState()
				if op > 0.01 {
					c.FillRoundedRect(thumb, thumb.W*0.5, pal.ScrollThumb.MulAlpha(op))
				}
			}
			c.PopClip()

			// Footer hairline + buttons
			c.Line(0, h-52, w, h-52, pal.Stroke, 1, false)
			for _, b := range []*widget.Button{&btnClassic, &btnBatch, &btnCancel, &btnSave} {
				if !b.Bounds.Empty() && b.Draw(c, curTh, now) {
					anim = true
				}
			}

			// Draw dropdown popups AFTER PopClip so menus float freely over everything!
			for _, dd := range []*widget.Dropdown{ddFmt, ddPreset, ddFilter} {
				if dd.DrawOverlay(c, curTh, now) {
					anim = true
				}
			}
			if tip.Draw(c, curTh, now) {
				anim = true
			}
			return anim
		},
	})
	if err != nil {
		splitView.Close()
		return nil, err
	}

	startBaselineCalc()
	schedulePreview(true)

	tip.OnWake = func() {
		if win != nil && !win.Closed() {
			win.Invalidate()
		}
	}
	// Auto-focus filename editor with stem selected for instant Enter-to-save!
	edName.Focus(win, true, th.ReducedMotion)
	if dot := strings.LastIndex(initName, "."); dot > 0 {
		edName.SelectRange(0, len([]rune(initName[:dot])))
	} else {
		edName.SelectAll()
	}
	win.FadeShow(true, th.ReducedMotion)
	return win, nil
}

func imageHasTransparency(img *image.NRGBA) bool {
	if img == nil {
		return false
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	// Stride sample for huge images (>4MP) for sub-millisecond detection
	step := 1
	if w*h > 2_000_000 {
		step = 4
	}
	for y := 0; y < h; y += step {
		row := img.Pix[y*img.Stride : y*img.Stride+w*4]
		for x := 3; x < len(row); x += 4 * step {
			if row[x] != 255 {
				return true
			}
		}
	}
	return false
}
