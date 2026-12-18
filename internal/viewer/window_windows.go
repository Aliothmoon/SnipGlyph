//go:build windows

package viewer

import (
	"context"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"SnipGlyph/internal/bind"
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
	"SnipGlyph/internal/imglist"
	"SnipGlyph/internal/imgview"
	"SnipGlyph/internal/native"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/winclip"
)

const (
	toolbarH    float32 = 48
	statusBarH  float32 = 28
	filmstripH  float32 = 78
	filmThumbW  float32 = 64
	filmThumbH  float32 = 56
	filmGap     float32 = 6
	exifDrawerW float32 = 340
)

type infoDrawerCache struct {
	valid     bool
	loadGen   uint64
	width     float32
	title     string
	fileSize  int64
	rot90     int
	flipH     bool
	flipV     bool
	genPrompt string
	basic     []infoKVItem
	exif      []infoKVItem
	basicH    []float32
	exifH     []float32
	promptH   float32
}

// Window is SnipGlyph's unified GPU-accelerated Fluent 2 Image Viewer window.
type Window struct {
	mgr      *Manager
	win      *host.Window
	unsubGPU func()
	settings Settings
	keys     *bind.KeyTable
	cb       Callbacks

	// Core unified engines
	col       *imglist.Collection
	preloader *imglist.SpiralPreloader
	thumbs    *imglist.ThumbCache
	watcher   *imglist.DirWatcher
	watchDir  string

	imgSurf imgview.ImageSurface
	camera  imgview.Camera
	xform   imgview.Transform
	checker imgview.CheckerBrush
	chkMode imgview.CheckerMode

	// Active media state
	curEntry       imglist.Entry
	curRawBytes    []byte
	curMeta        imgcodec.Meta
	curFileModTime time.Time
	curPageIdx     int
	loading        bool
	loadErr        string
	loadGen        atomic.Uint64
	loadCancel     context.CancelFunc

	// Window modes (combinable: Frameless + WindowFit; Fullscreen exclusive)
	frameless     bool
	windowFit     bool
	topMost       bool
	showToolbar   bool
	showFilmstrip bool
	showStatus    bool
	showInfo      bool
	slideshow     bool
	slideStart    time.Time

	// Interaction state
	panning      bool
	panStartX    float32
	panStartY    float32
	panBaseX     float32
	panBaseY     float32
	interacting  bool
	settleTimer  *time.Timer
	hoverX       float32
	hoverY       float32
	hoverInStage bool
	hoverInfo    string
	hoverHex     string

	// Filmstrip scroll state
	filmScrollX float32
	filmHover   int

	// UI widgets
	tb           *widget.TitleBar
	tbDividers   []float32
	tip          widget.Tooltip
	toolBtns     []*widget.Button
	btnPrev      widget.Button
	btnNext      widget.Button
	btnZoomOut   widget.Button
	btnZoomIn    widget.Button
	btnZoomMode  widget.Button
	btnActual    widget.Button
	btnRotCCW    widget.Button
	btnRotCW     widget.Button
	btnFlipH     widget.Button
	btnFlipV     widget.Button
	btnChecker   widget.Button
	btnChannel   widget.Button
	btnInfo      widget.Button
	btnFilm      widget.Button
	btnGrid      widget.Button
	btnCompare   widget.Button
	btnCrop      widget.Button
	btnAdjust    widget.Button
	btnDragOut   widget.Button
	btnFrameless widget.Button
	btnWinFit    widget.Button
	btnFull      widget.Button
	btnTop       widget.Button
	btnPin       widget.Button
	btnOCR       widget.Button
	btnTrans     widget.Button
	btnBBox      widget.Button
	btnQR        widget.Button
	btnEdit      widget.Button
	btnSave      widget.Button

	// Dynamic nav / anim / drawer buttons
	edgePrevRect    gfx.Rect
	edgeNextRect    gfx.Rect
	edgeHot         int // -1 prev, +1 next, 0 none
	animPlayRect    gfx.Rect
	animPrevRect    gfx.Rect
	animNextRect    gfx.Rect
	animSpdRect     gfx.Rect
	animTrackRect   gfx.Rect
	animTrackHover  bool
	animScrubbing   bool
	animWasPlaying  bool
	animScrubIdx    int
	animCopyRect    gfx.Rect
	animExtractRect gfx.Rect
	statusInfoRect  gfx.Rect
	statusLockRect  gfx.Rect

	// P0 inspection, overlay, palette, and external editor state
	showPixelGrid bool
	loupeActive   bool
	rulerMode     bool
	rulerDragging bool
	rulerHasLine  bool
	rulerX0       float32
	rulerY0       float32
	rulerX1       float32
	rulerY1       float32
	winOpacityPct int
	clickThrough  bool
	paletteColors [][3]uint8
	paletteRects  []gfx.Rect
	editors       []ExternalEditor
	editorsLoaded bool

	// P1-1 Contact-sheet Grid View & multi-select marks
	gridMode         bool
	gridCellDIP      float32
	gridScroll       motion.SmoothScroller
	gridHoverIdx     int
	gridLastClickIdx int
	selectedKeys     map[string]bool
	gridBarRects     []gfx.Rect

	// P1-2 2~4-Up Synced Compare + Split Wipe + Pixel Diff Heatmap
	compareMode      bool
	compareSub       compareSubMode
	compareSlots     []compareSlot
	compareGen       atomic.Uint64
	compareWipePos   float32
	compareWipeDrag  bool
	compareAltSlot   int
	comparePillRects []gfx.Rect
	compareDiffSurf  imgview.ImageSurface
	compareDiffStats string

	// P1-3 Instant In-Viewer Crop
	cropMode      bool
	cropRect      gfx.Rect
	cropAspectIdx int
	cropDrag      cropDragKind
	cropStartIX   float32
	cropStartIY   float32
	cropStartRect gfx.Rect
	cropBarRects  []gfx.Rect

	// P1-4 Live Histogram + Clipping Blinkies + Real-Time GPU Adjustments
	showAdjust       bool
	showClipBlinkies bool
	curHist          imgview.Histogram
	histGen          uint64
	histCacheGen     uint64
	histCacheAdj     imgview.AdjustParams
	histCacheDark    bool
	histDisp         imgview.Histogram
	histStatTxt      string
	histBmp          *com.ID2D1Bitmap1
	histBmpEpoch     uint64
	adjPanel         adjustPanelState

	// Companion click-through exit bar + reusable per-frame caches (zero GC churn)
	clickThroughBar *host.Window
	filmVisBuf      []imglist.Entry
	gridVisBuf      []imglist.Entry
	prefetchBuf     []imglist.Entry
	thumbReadyCb    func()
	infoCache       infoDrawerCache

	// P1-6 Quick File Triage + Session Undo Stack
	triageActive   bool
	triageCopyMode bool
	triagePickBusy bool
	triageFolders  []string
	triageCardRect gfx.Rect
	triageModeRect gfx.Rect
	triageRowRects []gfx.Rect
	triageAddRect  gfx.Rect
	triagePickRect gfx.Rect
	undoStack      []viewerUndoEntry
	undoMu         sync.Mutex
	undoWG         sync.WaitGroup
	undoClosed     bool
	undoBackupDir  string
	infoScroll     motion.SmoothScroller
	infoBodyRect   gfx.Rect
	infoCloseBt    widget.Button
	infoCopyBt     widget.Button
	infoRenameBt   widget.Button
	infoRevealBt   widget.Button
	infoPropsBt    widget.Button
	copyPromptBt   widget.Button

	// Overlays: inline F2 rename + permanent delete confirm
	confirmDlg   *widget.ConfirmDialog
	renameActive bool
	renameEd     *text.Editor
	renameOkBt   widget.Button
	renameCancel widget.Button
	renameCardR  gfx.Rect

	closed bool
}

func newViewerWindow(mgr *Manager, settings Settings, keys *bind.KeyTable, cb Callbacks) (*Window, error) {
	th := theme.Current()
	v := &Window{
		mgr:            mgr,
		settings:       settings,
		keys:           keys,
		cb:             cb,
		col:            imglist.NewCollection(imglist.ParseSortField(settings.SortField), settings.SortDesc),
		preloader:      imglist.NewSpiralPreloader(settings.CacheMemoryMB),
		thumbs:         imglist.NewThumbCache(128, 192),
		camera:         imgview.NewCamera(),
		chkMode:        imgview.CheckerMode(settings.CheckerMode % 3),
		showToolbar:    settings.ShowToolbar,
		showFilmstrip:  settings.ShowFilmstrip,
		showStatus:     settings.ShowStatusBar,
		showPixelGrid:  true,
		winOpacityPct:  100,
		filmHover:      -1,
		gridCellDIP:    164,
		gridHoverIdx:   -1,
		compareAltSlot: -1,
		compareWipePos: 0.5,
		selectedKeys:   make(map[string]bool),
		confirmDlg:     widget.NewConfirmDialog(),
	}
	v.camera.Mode = imgview.ParseZoomMode(settings.DefaultZoomMode)
	v.camera.FreePan = settings.FreePan
	v.tip.OnWake = func() {
		if !v.closed && v.win != nil {
			v.win.Invalidate()
		}
	}
	v.thumbReadyCb = func() {
		host.Post(func() {
			if !v.closed && v.win != nil {
				v.win.Invalidate()
			}
		})
	}
	v.initButtons()

	wDIP := settings.WindowWidth
	hDIP := settings.WindowHeight
	if wDIP < 640 {
		wDIP = 1080
	}
	if hDIP < 440 {
		hDIP = 740
	}

	win, err := host.NewWindow(host.WindowConfig{
		Title:        i18n.Tr("SnipGlyph 看图器"),
		WidthDIP:     wDIP,
		HeightDIP:    hDIP,
		MinWidthDIP:  520,
		MinHeightDIP: 360,
		Resizable:    true,
		Maximizable:  true,
		Frameless:    true,
		Backdrop:     host.BackdropMica,
		Dark:         th.Dark,
		Round:        host.RoundDefault,
		OpaqueBg:     th.Palette.WindowBg,
		OnHitTest:    v.onHitTest,
		OnRender:     v.onRender,
		OnEvent:      v.onEvent,
		OnDropFiles:  v.onDropFiles,
		OnDestroy:    v.onDestroy,
	})
	if err != nil {
		v.cleanup()
		return nil, err
	}
	v.win = win
	v.unsubGPU = host.OnGPUSuspend(v.releaseGPUBitmaps)
	v.tb.OnMinimize = func() { win.Minimize() }
	v.tb.OnMaximize = func() { win.ToggleMaximize() }
	v.tb.OnClose = func() { win.Close() }
	return v, nil
}

func (v *Window) shortcutFor(action, fallback string) string {
	if v.keys != nil {
		if b := v.keys.Binding(action); b != "" {
			return b
		}
	}
	return fallback
}

func (v *Window) initButtons() {
	v.tb = widget.NewTitleBar(i18n.Tr("SnipGlyph 看图器"), icons.Image)
	v.tb.ShowMin = true
	v.tb.ShowMax = true
	v.tb.Tip = &v.tip

	mkIcon := func(ic icons.ID, tip, sc string, fn func()) widget.Button {
		return widget.Button{Kind: widget.ButtonIcon, Icon: ic, IconSize: 19, Tooltip: tip, Shortcut: sc, OnClick: fn}
	}
	mkSubtle := func(txt, tip, sc string, fn func()) widget.Button {
		return widget.Button{Kind: widget.ButtonSubtle, Text: txt, Tooltip: tip, Shortcut: sc, OnClick: fn}
	}

	v.btnPrev = mkIcon(icons.ChevronLeft, i18n.Tr("上一张图像"), v.shortcutFor("viewer.prev", "←"), func() { v.navigate(-1) })
	v.btnNext = mkIcon(icons.ChevronRight, i18n.Tr("下一张图像"), v.shortcutFor("viewer.next", "→"), func() { v.navigate(+1) })
	v.btnZoomOut = mkIcon(icons.ZoomOut, i18n.Tr("缩小视图"), v.shortcutFor("viewer.zoom_out", "-"), func() { v.zoomStepCenter(-1) })
	v.btnZoomIn = mkIcon(icons.ZoomIn, i18n.Tr("放大视图"), v.shortcutFor("viewer.zoom_in", "+"), func() { v.zoomStepCenter(+1) })
	v.btnZoomMode = mkSubtle(i18n.Tr("适应"), i18n.Tr("切换缩放模式"), v.shortcutFor("viewer.zoom_fit", "0"), func() { v.cycleZoomMode() })
	v.btnActual = mkSubtle("1:1", i18n.Tr("实际像素 1:1"), v.shortcutFor("viewer.zoom_actual", "1"), func() { v.toggleActualSize() })
	v.btnRotCCW = mkIcon(icons.RotateCCW, i18n.Tr("逆时针旋转 90°"), v.shortcutFor("viewer.rotate_ccw", "Shift+R"), func() { v.rotate(-1) })
	v.btnRotCW = mkIcon(icons.RotateCW, i18n.Tr("顺时针旋转 90°"), v.shortcutFor("viewer.rotate_cw", "R"), func() { v.rotate(+1) })
	v.btnFlipH = mkIcon(icons.FlipH, i18n.Tr("水平翻转"), v.shortcutFor("viewer.flip_h", "H"), func() { v.flipH() })
	v.btnFlipV = mkIcon(icons.FlipV, i18n.Tr("垂直翻转"), v.shortcutFor("viewer.flip_v", "V"), func() { v.flipV() })
	v.btnChecker = mkIcon(icons.Checker, i18n.Tr("切换透明背景"), v.shortcutFor("viewer.checker", "B"), func() { v.cycleChecker() })
	v.btnChannel = mkSubtle("RGBA", i18n.Tr("切换颜色通道 / 反相"), v.shortcutFor("viewer.invert", "Ctrl+I"), func() { v.cycleChannel() })
	v.btnInfo = mkIcon(icons.Info, i18n.Tr("图像详细信息 / EXIF"), v.shortcutFor("viewer.info", "I"), func() { v.toggleInfo() })
	v.btnFilm = mkIcon(icons.Filmstrip, i18n.Tr("显示底部缩略图条"), v.shortcutFor("viewer.filmstrip", "F"), func() { v.toggleFilmstrip() })
	v.btnGrid = mkIcon(icons.Image, i18n.Tr("缩略图网格视图"), v.shortcutFor("viewer.grid", "G"), func() { v.toggleGridMode() })
	v.btnCompare = mkIcon(icons.Stitch, i18n.Tr("多图同步对比"), v.shortcutFor("viewer.compare", "C"), func() { v.toggleCompareMode() })
	v.btnCrop = mkIcon(icons.Crop, i18n.Tr("即时裁切"), v.shortcutFor("viewer.crop", "X"), func() { v.toggleCropMode() })
	v.btnAdjust = mkIcon(icons.Palette, i18n.Tr("直方图与实时调色"), v.shortcutFor("viewer.adjust", "A"), func() { v.toggleAdjustPanel() })
	v.btnDragOut = mkIcon(icons.GripDots, i18n.Tr("按住拖出文件到其他应用 (Ctrl+Alt+拖动)"), "", nil)
	v.btnFrameless = mkIcon(icons.Frameless, i18n.Tr("无边框模式"), v.shortcutFor("viewer.frameless", "F10"), func() { v.toggleFrameless() })
	v.btnWinFit = mkIcon(icons.Crop, i18n.Tr("窗口贴合图片"), v.shortcutFor("viewer.window_fit", "F9"), func() { v.toggleWindowFit() })
	v.btnFull = mkIcon(icons.Fullscreen, i18n.Tr("全屏模式"), v.shortcutFor("viewer.fullscreen", "F11"), func() { v.toggleFullscreen() })
	v.btnTop = mkIcon(icons.Topmost, i18n.Tr("置顶窗口"), v.shortcutFor("viewer.topmost", "Ctrl+T"), func() { v.toggleTopMost() })

	v.btnPin = mkIcon(icons.Pin, i18n.Tr("贴图到屏幕"), v.shortcutFor("viewer.pin", "P"), func() { v.actionPin() })
	v.btnOCR = mkIcon(icons.OCR, i18n.Tr("识别文字"), v.shortcutFor("viewer.ocr", "O"), func() { v.actionOCR() })
	v.btnTrans = mkIcon(icons.Translate, i18n.Tr("图片翻译"), v.shortcutFor("viewer.translate", "T"), func() { v.actionTranslate() })
	v.btnBBox = mkIcon(icons.BBox, i18n.Tr("发送到坐标标注 (BBox)"), v.shortcutFor("viewer.bbox", "Shift+B"), func() { v.actionOpenBBox() })
	v.btnQR = mkIcon(icons.QRCode, i18n.Tr("识别二维码 / 条码"), v.shortcutFor("viewer.barcode", "Q"), func() { v.actionScanBarcode() })
	v.btnEdit = mkIcon(icons.Edit, i18n.Tr("标注编辑"), v.shortcutFor("viewer.edit", "E"), func() { v.actionEdit() })
	v.btnSave = mkIcon(icons.Save, i18n.Tr("另存为"), v.shortcutFor("viewer.save", "Ctrl+S"), func() { v.actionSave() })

	v.toolBtns = []*widget.Button{
		&v.btnPrev, &v.btnNext,
		&v.btnZoomOut, &v.btnZoomIn, &v.btnZoomMode, &v.btnActual,
		&v.btnRotCCW, &v.btnRotCW, &v.btnFlipH, &v.btnFlipV,
		&v.btnChecker, &v.btnChannel,
		&v.btnGrid, &v.btnCompare, &v.btnCrop, &v.btnAdjust, &v.btnDragOut,
		&v.btnInfo, &v.btnFilm, &v.btnFrameless, &v.btnWinFit, &v.btnFull, &v.btnTop,
		&v.btnPin, &v.btnOCR, &v.btnTrans, &v.btnQR, &v.btnBBox, &v.btnEdit, &v.btnSave,
	}

	v.infoCloseBt = widget.Button{
		Kind:     widget.ButtonIcon,
		Icon:     icons.Close,
		IconSize: 14,
		Tooltip:  i18n.Tr("关闭信息面板"),
		Shortcut: v.shortcutFor("viewer.info", "I"),
		OnClick:  func() { v.toggleInfo() },
	}
	v.infoCopyBt = widget.Button{
		Kind:    widget.ButtonStandard,
		Text:    i18n.Tr("复制信息"),
		Icon:    icons.Copy,
		Tooltip: i18n.Tr("复制全部图像详细信息"),
		OnClick: func() { v.copyDetailedInfo() },
	}
	v.infoRenameBt = widget.Button{
		Kind:     widget.ButtonStandard,
		Text:     i18n.Tr("重命名"),
		Icon:     icons.Edit,
		Tooltip:  i18n.Tr("重命名本地文件"),
		Shortcut: v.shortcutFor("viewer.rename", "F2"),
		OnClick:  func() { v.startRename() },
	}
	v.infoRevealBt = widget.Button{
		Kind:    widget.ButtonStandard,
		Text:    i18n.Tr("打开位置"),
		Icon:    icons.Folder,
		Tooltip: i18n.Tr("在资源管理器中定位文件"),
		OnClick: func() { v.actionReveal() },
	}
	v.infoPropsBt = widget.Button{
		Kind:     widget.ButtonStandard,
		Text:     i18n.Tr("属性"),
		Icon:     icons.Settings,
		Tooltip:  i18n.Tr("打开系统文件属性"),
		Shortcut: v.shortcutFor("viewer.properties", "Alt+Enter"),
		OnClick:  func() { v.actionProperties() },
	}
	v.copyPromptBt = widget.Button{
		Kind:    widget.ButtonStandard,
		Text:    i18n.Tr("复制提示词"),
		Icon:    icons.Copy,
		Tooltip: i18n.Tr("复制 AI 生成提示词"),
		OnClick: func() { v.copyGenPrompt() },
	}
	v.renameOkBt = widget.Button{Kind: widget.ButtonPrimary, Text: i18n.Tr("重命名"), OnClick: func() { v.commitRename() }}
	v.renameCancel = widget.Button{Kind: widget.ButtonStandard, Text: i18n.Tr("取消"), OnClick: func() { v.cancelRename() }}
	v.renameEd = text.New(text.Config{
		Placeholder: i18n.Tr("输入新文件名"),
		OnSubmit:    func(string) { v.commitRename() },
		OnEscape:    func() { v.cancelRename() },
	})
}

func (v *Window) IsClosed() bool { return v == nil || v.closed }

func (v *Window) Activate() {
	if v == nil || v.closed || v.win == nil {
		return
	}
	v.win.Activate()
}

func (v *Window) Close() {
	if v == nil || v.closed {
		return
	}
	if v.win != nil {
		v.win.Close()
	}
}

func (v *Window) applyOpenOptions(opts OpenOptions) {
	if opts.Fullscreen && !v.win.IsFullscreen() {
		v.toggleFullscreen()
	}
	if opts.Slideshow && !v.slideshow {
		v.toggleSlideshow()
	}
}

func (v *Window) applySettings(s Settings, keys *bind.KeyTable) {
	v.settings = s
	v.keys = keys
	v.camera.FreePan = s.FreePan
	v.preloader.SetMaxMemoryMB(s.CacheMemoryMB)
	if !s.WatchDirectory {
		v.stopWatcher()
	} else if dir := v.col.Dir(); dir != "" {
		v.ensureWatcher(dir)
	}
	if v.win != nil {
		v.win.Invalidate()
	}
}

// ---------- Loading & Directory Navigation ----------

// LoadFiles loads one or more disk paths/folders with instant first-frame priority.
func (v *Window) LoadFiles(paths []string) {
	if len(paths) == 0 {
		return
	}
	v.col.OpenFiles(paths, func(dir string, count int) {
		host.Post(func() {
			if v.closed {
				return
			}
			if v.settings.WatchDirectory && dir != "" {
				v.ensureWatcher(dir)
			}
			_, idx, _, ok := v.col.Current()
			if ok {
				v.preloader.ScheduleAround(v.col, idx, v.slideshow)
				v.centerFilmstrip(idx)
			}
			v.updateWindowTitle()
			v.win.Invalidate()
		})
	})
	v.loadCurrentEntry(true)
}

// LoadMemoryImage loads a single in-memory decoded image.
func (v *Window) LoadMemoryImage(img *imgcodec.DecodedImage, title string) {
	if img == nil {
		return
	}
	v.stopWatcher()
	if title == "" {
		title = i18n.Tr("图片预览")
	}
	v.col.OpenMemory([]imglist.Entry{{
		Key:   "mem:" + title,
		Title: title,
		Load:  func() (*imgcodec.DecodedImage, error) { return img, nil },
	}}, 0)
	v.loadCurrentEntry(true)
}

// LoadMemoryGallery loads a lazy in-memory gallery (e.g., Clipboard History).
func (v *Window) LoadMemoryGallery(entries []imglist.Entry, initialIdx int) {
	v.stopWatcher()
	v.col.OpenMemory(entries, initialIdx)
	v.loadCurrentEntry(true)
}

func (v *Window) loadCurrentEntry(resetView bool) {
	ent, idx, _, ok := v.col.Current()
	if !ok {
		v.imgSurf.Close()
		v.curEntry = imglist.Entry{}
		v.curRawBytes = nil
		v.curMeta = imgcodec.Meta{}
		v.loading = false
		v.loadErr = ""
		v.updateWindowTitle()
		if v.win != nil {
			v.win.Invalidate()
		}
		return
	}
	v.curEntry = ent
	v.curPageIdx = 0
	v.loadErr = ""
	if v.animScrubbing {
		v.animScrubbing = false
		if v.win != nil {
			v.win.ReleaseCapture()
		}
	}
	v.updateWindowTitle()
	v.centerFilmstrip(idx)

	if v.loadCancel != nil {
		v.loadCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	v.loadCancel = cancel
	gen := v.loadGen.Add(1)

	// Instant hit from SpiralPreloader cache (only for static non-animated/non-vector files)
	if cached, hit := v.preloader.Get(ent.Key); hit && cached.Meta.Kind == imgcodec.MediaStatic {
		v.applyDecoded(cached, nil, nil, nil, resetView)
		v.preloader.ScheduleAround(v.col, idx, v.slideshow)
		return
	}

	v.loading = true
	if v.win != nil {
		v.win.Invalidate()
	}

	go func() {
		var (
			decoded *imgcodec.DecodedImage
			raw     []byte
			anim    imgcodec.AnimStream
			svgDoc  *native.SVGDocument
			modTime time.Time
			err     error
		)
		if ent.Path != "" {
			if fi, serr := os.Stat(ent.Path); serr == nil {
				modTime = fi.ModTime()
			}
			raw, err = os.ReadFile(ent.Path)
			if err == nil {
				ext := filepath.Ext(ent.Path)
				fmtTag := imgcodec.SniffFormat(raw)
				// Check animated or vector before rasterizing
				if fmtTag == "GIF" || fmtTag == "WebP" || fmtTag == "APNG" || fmtTag == "JXL" {
					if probe, perr := imgcodec.ProbeBytes(ctx, raw, ext); perr == nil && probe.Kind == imgcodec.MediaAnimated {
						if st, aerr := imgcodec.OpenAnimBytes(raw); aerr == nil {
							anim = st
							decoded = &imgcodec.DecodedImage{
								Width:  st.Width(),
								Height: st.Height(),
								Meta:   probe,
							}
						}
					}
				}
				if anim == nil {
					decoded, err = imgcodec.DecodeBytes(ctx, raw, ext, imgcodec.DecodeOptions{FastPreview: true})
					if err == nil && decoded != nil && (fmtTag == "SVG" || fmtTag == "SVGZ") {
						svgDoc, _ = imgcodec.OpenSVGBytes(raw)
					}
				}
				if decoded != nil {
					decoded.Meta.FileSize = int64(len(raw))
				}
			}
		} else {
			var probedMeta *imgcodec.Meta
			if ent.LoadRaw != nil {
				raw, _ = ent.LoadRaw()
				if len(raw) > 0 {
					fmtTag := imgcodec.SniffFormat(raw)
					if probe, perr := imgcodec.ProbeBytes(ctx, raw, ""); perr == nil {
						probe.FileSize = int64(len(raw))
						pCopy := probe
						probedMeta = &pCopy
						if (fmtTag == "GIF" || fmtTag == "WebP" || fmtTag == "APNG") && probe.Kind == imgcodec.MediaAnimated {
							if st, aerr := imgcodec.OpenAnimBytes(raw); aerr == nil {
								anim = st
								decoded = &imgcodec.DecodedImage{Width: st.Width(), Height: st.Height(), Meta: probe}
							}
						}
					}
				}
			}
			if anim == nil && ent.Load != nil {
				decoded, err = ent.Load()
				if err == nil && decoded != nil {
					if probedMeta != nil {
						mergeProbedMeta(&decoded.Meta, *probedMeta)
					} else if len(raw) > 0 {
						decoded.Meta.FileSize = int64(len(raw))
						if decoded.Meta.Format == "" {
							decoded.Meta.Format = imgcodec.SniffFormat(raw)
						}
					}
				}
			}
		}

		host.Post(func() {
			if v.closed || v.loadGen.Load() != gen {
				if anim != nil {
					anim.Close()
				}
				if svgDoc != nil {
					svgDoc.Close()
				}
				return
			}
			v.loading = false
			if err != nil || decoded == nil {
				if anim != nil {
					anim.Close()
				}
				if svgDoc != nil {
					svgDoc.Close()
				}
				v.imgSurf.Close()
				v.loadErr = fmt.Sprintf("%v", err)
				v.win.Invalidate()
				return
			}
			if anim == nil && decoded.Meta.Kind == imgcodec.MediaStatic {
				v.preloader.Put(ent.Key, decoded)
			}
			v.curFileModTime = modTime
			v.infoScroll.SetImmediate(0)
			v.applyDecoded(decoded, raw, anim, svgDoc, resetView)
			v.preloader.ScheduleAround(v.col, idx, v.slideshow)
		})
	}()
}

func (v *Window) applyDecoded(decoded *imgcodec.DecodedImage, raw []byte, anim imgcodec.AnimStream, svgDoc *native.SVGDocument, resetView bool) {
	v.curRawBytes = raw
	v.curMeta = decoded.Meta
	v.loadErr = ""
	if anim != nil {
		ap := imgview.NewAnimPlayer(anim)
		ap.SetOnFrameReady(func() {
			host.Post(func() {
				if !v.closed && v.win != nil {
					v.win.Invalidate()
				}
			})
		})
		v.imgSurf.SetAnimation(ap)
	} else {
		v.imgSurf.SetStatic(decoded, svgDoc)
	}
	v.xform = imgview.Transform{
		EXIFOrient: decoded.Meta.Orientation,
		Channel:    v.xform.Channel,
	}
	if resetView {
		v.resetCamera()
	}
	if v.windowFit && !v.win.IsFullscreen() {
		v.applyWindowFit()
	}
	v.rulerHasLine = false
	v.cropMode = false
	v.xform.Adjust = imgview.AdjustParams{}
	v.syncAdjustSliders()
	v.refreshDominantPaletteAsync(v.loadGen.Load(), decoded)
	v.refreshHistogramAsync(v.loadGen.Load(), decoded)
	v.slideStart = time.Now()
	v.updateWindowTitle()
	v.win.Invalidate()
}

func (v *Window) loadPage(pageIdx int) {
	if v.curMeta.Kind != imgcodec.MediaMultiPage || v.curMeta.FrameCount <= 1 || len(v.curRawBytes) == 0 {
		return
	}
	n := v.curMeta.FrameCount
	pageIdx = ((pageIdx % n) + n) % n
	if pageIdx == v.curPageIdx {
		return
	}
	v.curPageIdx = pageIdx
	ext := filepath.Ext(v.curEntry.Path)
	raw := v.curRawBytes
	gen := v.loadGen.Add(1)
	go func() {
		dec, err := imgcodec.DecodeBytes(context.Background(), raw, ext, imgcodec.DecodeOptions{FrameIndex: pageIdx})
		host.Post(func() {
			if v.closed || v.loadGen.Load() != gen || err != nil || dec == nil {
				return
			}
			dec.Meta.FileSize = int64(len(raw))
			v.applyDecoded(dec, raw, nil, nil, false)
		})
	}()
}

func (v *Window) navigate(delta int) {
	if _, _, changed := v.col.Move(delta); changed {
		v.loadCurrentEntry(true)
	}
}

func (v *Window) jumpFirst() {
	if _, ok := v.col.SetIndex(0); ok {
		v.loadCurrentEntry(true)
	}
}

func (v *Window) jumpLast() {
	if n := v.col.Len(); n > 0 {
		if _, ok := v.col.SetIndex(n - 1); ok {
			v.loadCurrentEntry(true)
		}
	}
}

// ---------- Directory Live Watcher ----------

func (v *Window) ensureWatcher(dir string) {
	if !v.settings.WatchDirectory || dir == "" {
		return
	}
	if strings.EqualFold(v.watchDir, dir) && v.watcher != nil {
		return
	}
	v.stopWatcher()
	w, err := imglist.NewDirWatcher(dir, func(ev imglist.DirEvent) {
		host.Post(func() {
			if v.closed {
				return
			}
			for k := range ev.ModifiedKeys {
				v.preloader.Invalidate(k)
				v.thumbs.Invalidate(k)
			}
			if ev.ModifiedKeys[v.curEntry.Key] {
				v.loadCurrentEntry(false)
			}
			if ev.StructureChanged {
				v.col.RefreshDir(func(_ bool, activeDeleted bool) {
					host.Post(func() {
						if v.closed {
							return
						}
						if activeDeleted {
							v.loadCurrentEntry(true)
						} else {
							v.updateWindowTitle()
							v.win.Invalidate()
						}
					})
				})
			}
		})
	})
	if err == nil {
		v.watcher = w
		v.watchDir = dir
	}
}

func (v *Window) stopWatcher() {
	if v.watcher != nil {
		v.watcher.Close()
		v.watcher = nil
		v.watchDir = ""
	}
}

// ---------- Layout & Viewport Geometry ----------

func (v *Window) chromeVisible() bool {
	if v.frameless || (v.win != nil && v.win.IsFullscreen()) {
		return false
	}
	return true
}

func (v *Window) floatingToolbarVisible() bool {
	if v.chromeVisible() {
		return false
	}
	return v.hoverY >= 0 && v.hoverY <= 66
}

func (v *Window) stageRect() gfx.Rect {
	w, h := v.win.WidthDIP(), v.win.HeightDIP()
	var top, bot, right float32
	if v.chromeVisible() {
		top = theme.TitlebarHeight
		if v.showToolbar {
			top += toolbarH
		}
		if v.showStatus {
			bot += statusBarH
		}
		if v.showFilmstrip && v.col.Len() > 1 {
			bot += filmstripH
		}
	}
	if v.showInfo {
		right = exifDrawerW
	} else if v.showAdjust {
		right = adjustDrawerW
	}
	sw := max(1, w-right)
	sh := max(1, h-top-bot)
	return gfx.Rect{X: 0, Y: top, W: sw, H: sh}
}

func (v *Window) filmstripRect() gfx.Rect {
	if !v.chromeVisible() || !v.showFilmstrip || v.col.Len() <= 1 {
		return gfx.Rect{}
	}
	w, h := v.win.WidthDIP(), v.win.HeightDIP()
	bot := float32(0)
	if v.showStatus {
		bot = statusBarH
	}
	rw := w
	if v.showInfo {
		rw = max(1, w-exifDrawerW)
	}
	return gfx.Rect{X: 0, Y: h - bot - filmstripH, W: rw, H: filmstripH}
}

func (v *Window) statusRect() gfx.Rect {
	if !v.chromeVisible() || !v.showStatus {
		return gfx.Rect{}
	}
	w, h := v.win.WidthDIP(), v.win.HeightDIP()
	return gfx.Rect{X: 0, Y: h - statusBarH, W: w, H: statusBarH}
}

func (v *Window) infoDrawerRect() gfx.Rect {
	if !v.showInfo {
		return gfx.Rect{}
	}
	w, h := v.win.WidthDIP(), v.win.HeightDIP()
	top := float32(0)
	bot := float32(0)
	if v.chromeVisible() {
		top = theme.TitlebarHeight
		if v.showToolbar {
			top += toolbarH
		}
		if v.showStatus {
			bot = statusBarH
		}
	}
	return gfx.Rect{X: max(0, w-exifDrawerW), Y: top, W: exifDrawerW, H: max(1, h-top-bot)}
}

func (v *Window) layoutChrome() {
	w := v.win.WidthDIP()
	v.tb.Layout(w, v.win.Maximized())

	v.tbDividers = v.tbDividers[:0]
	showTB := (v.chromeVisible() && v.showToolbar) || v.floatingToolbarVisible()
	if !showTB {
		for _, b := range v.toolBtns {
			b.Bounds = gfx.Rect{}
		}
		return
	}

	btnH := float32(36)
	y := float32(9)
	if v.chromeVisible() {
		y = theme.TitlebarHeight + (toolbarH-btnH)*0.5
	}
	x := float32(10)
	rightLimit := w - 10

	// Update dynamic button labels/states
	v.btnZoomMode.Text = zoomModeLabel(v.camera.Mode)
	v.btnChannel.Text = v.xform.Channel.Label()
	v.btnChannel.Active = v.xform.Channel != imgview.ChannelRGBA
	v.btnChecker.Active = v.chkMode != imgview.CheckerNone
	v.btnInfo.Active = v.showInfo
	v.btnFilm.Active = v.showFilmstrip
	v.btnGrid.Active = v.gridMode
	v.btnCompare.Active = v.compareMode
	v.btnCrop.Active = v.cropMode
	v.btnAdjust.Active = v.showAdjust
	v.btnFrameless.Active = v.frameless
	v.btnWinFit.Active = v.windowFit
	v.btnFull.Active = v.win.IsFullscreen()
	v.btnTop.Active = v.topMost

	// Right-aligned SnipGlyph ecosystem handoff buttons (generous 36x36 DIP touch targets)
	rightBtns := []*widget.Button{&v.btnSave, &v.btnEdit, &v.btnBBox, &v.btnQR, &v.btnTrans, &v.btnOCR, &v.btnPin}
	rx := rightLimit
	for _, b := range rightBtns {
		bw := float32(36)
		rx -= bw
		b.Bounds = gfx.Rect{X: rx, Y: y, W: bw, H: btnH}
		rx -= 4
	}

	// Left-aligned viewer controls grouped with subtle vertical separators
	type tbSpec struct {
		b      *widget.Button
		w      float32
		divEnd bool // draw vertical group divider after this button
	}
	leftSpecs := []tbSpec{
		{&v.btnPrev, 36, false}, {&v.btnNext, 36, true},
		{&v.btnZoomOut, 36, false}, {&v.btnZoomIn, 36, false}, {&v.btnZoomMode, 52, false}, {&v.btnActual, 42, true},
		{&v.btnRotCCW, 36, false}, {&v.btnRotCW, 36, false}, {&v.btnFlipH, 36, false}, {&v.btnFlipV, 36, true},
		{&v.btnChecker, 36, false}, {&v.btnChannel, 52, true},
		{&v.btnGrid, 36, false}, {&v.btnCompare, 36, false}, {&v.btnCrop, 36, false}, {&v.btnAdjust, 36, false}, {&v.btnDragOut, 36, true},
		{&v.btnInfo, 36, false}, {&v.btnFilm, 36, false}, {&v.btnFrameless, 36, false}, {&v.btnWinFit, 36, false}, {&v.btnFull, 36, false}, {&v.btnTop, 36, false},
	}
	for i, sp := range leftSpecs {
		if x+sp.w > rx-8 {
			sp.b.Bounds = gfx.Rect{}
			continue
		}
		sp.b.Bounds = gfx.Rect{X: x, Y: y, W: sp.w, H: btnH}
		x += sp.w
		if sp.divEnd {
			// Only emit divider if at least one more button fits after it
			if i+1 < len(leftSpecs) && x+13+leftSpecs[i+1].w <= rx-8 {
				v.tbDividers = append(v.tbDividers, x+6.5)
				x += 13
			}
		} else {
			x += 3
		}
	}
}

func zoomModeLabel(m imgview.ZoomMode) string {
	switch m {
	case imgview.ZoomLock:
		return i18n.Tr("锁定")
	case imgview.ZoomFit:
		return i18n.Tr("适应")
	case imgview.ZoomFill:
		return i18n.Tr("填充")
	case imgview.ZoomScaleToWidth:
		return i18n.Tr("适宽")
	case imgview.ZoomScaleToHeight:
		return i18n.Tr("适高")
	case imgview.ZoomActual:
		return "1:1"
	default:
		return i18n.Tr("自动")
	}
}

// ---------- Camera, Transforms & Modes ----------

func (v *Window) resetCamera() {
	rw, rh := v.imgSurf.RawSize()
	if rw <= 0 || rh <= 0 {
		return
	}
	dw, dh := v.xform.DisplaySize(rw, rh)
	st := v.stageRect()
	v.camera.ResetForImage(float32(dw), float32(dh), st.W, st.H, float32(v.win.DPI()))
}

func (v *Window) markInteracting() {
	v.interacting = true
	if v.settleTimer != nil {
		v.settleTimer.Reset(85 * time.Millisecond)
	} else {
		v.settleTimer = time.AfterFunc(85*time.Millisecond, func() {
			host.Post(func() {
				if v.closed {
					return
				}
				v.interacting = false
				v.win.Invalidate()
			})
		})
	}
}

func (v *Window) zoomStepCenter(dir int) {
	st := v.stageRect()
	v.markInteracting()
	v.camera.ZoomStep(dir, st.X+st.W*0.5, st.Y+st.H*0.5, st.X+st.W*0.5, st.Y+st.H*0.5, float32(v.win.DPI()))
	v.clampCamera()
	v.win.Invalidate()
}

func (v *Window) cycleZoomMode() {
	order := []imgview.ZoomMode{
		imgview.ZoomAuto, imgview.ZoomFit, imgview.ZoomFill,
		imgview.ZoomScaleToWidth, imgview.ZoomScaleToHeight, imgview.ZoomLock,
	}
	next := order[0]
	for i, m := range order {
		if m == v.camera.Mode {
			next = order[(i+1)%len(order)]
			break
		}
	}
	v.camera.Mode = next
	v.resetCamera()
	v.toast(i18n.Tr("缩放模式：") + zoomModeLabel(next))
	v.win.Invalidate()
}

func (v *Window) toggleActualSize() {
	if math.Abs(float64(v.camera.Zoom-1.0)) < 0.02 {
		v.resetCamera()
	} else {
		v.camera.Zoom = 1.0
		v.camera.PanX, v.camera.PanY = 0, 0
	}
	v.win.Invalidate()
}

func (v *Window) clampCamera() {
	rw, rh := v.imgSurf.RawSize()
	if rw <= 0 || rh <= 0 {
		return
	}
	dw, dh := v.xform.DisplaySize(rw, rh)
	st := v.stageRect()
	v.camera.ClampPan(float32(dw), float32(dh), st.W, st.H, float32(v.win.DPI()))
}

func (v *Window) rotate(delta int) {
	v.xform.Rot90 = ((v.xform.Rot90+delta)%4 + 4) % 4
	v.resetCamera()
	if v.windowFit && !v.win.IsFullscreen() {
		v.applyWindowFit()
	}
	v.win.Invalidate()
}

func (v *Window) flipH() {
	v.xform.FlipH = !v.xform.FlipH
	v.win.Invalidate()
}

func (v *Window) flipV() {
	v.xform.FlipV = !v.xform.FlipV
	v.win.Invalidate()
}

func (v *Window) cycleChecker() {
	v.chkMode = v.chkMode.Next()
	v.win.Invalidate()
}

func (v *Window) cycleChannel() {
	v.xform.Channel = v.xform.Channel.Next()
	v.toast(i18n.Tr("颜色通道：") + v.xform.Channel.Label())
	v.win.Invalidate()
}

func (v *Window) toggleInvert() {
	if v.xform.Channel == imgview.ChannelInvert {
		v.xform.Channel = imgview.ChannelRGBA
	} else {
		v.xform.Channel = imgview.ChannelInvert
	}
	v.win.Invalidate()
}

func (v *Window) toggleInfo() {
	v.showInfo = !v.showInfo
	v.clampCamera()
	v.win.Invalidate()
}

func (v *Window) toggleFilmstrip() {
	v.showFilmstrip = !v.showFilmstrip
	v.clampCamera()
	v.win.Invalidate()
}

func (v *Window) toggleFrameless() {
	v.frameless = !v.frameless
	if v.windowFit && !v.win.IsFullscreen() {
		v.applyWindowFit()
	} else {
		v.resetCamera()
	}
	v.win.Invalidate()
}

func (v *Window) toggleWindowFit() {
	v.windowFit = !v.windowFit
	if v.windowFit && !v.win.IsFullscreen() {
		v.applyWindowFit()
	}
	v.win.Invalidate()
}

func (v *Window) applyWindowFit() {
	rw, rh := v.imgSurf.RawSize()
	if rw <= 0 || rh <= 0 || v.win == nil || v.win.IsFullscreen() {
		return
	}
	dw, dh := v.xform.DisplaySize(rw, rh)
	wa, dpi := host.WorkAreaForWindow(v.win.HWND())
	if wa.Empty() {
		return
	}
	if dpi <= 0 {
		dpi = 96
	}
	var extraH int
	if v.chromeVisible() {
		cDIP := theme.TitlebarHeight
		if v.showToolbar {
			cDIP += toolbarH
		}
		if v.showStatus {
			cDIP += statusBarH
		}
		if v.showFilmstrip && v.col.Len() > 1 {
			cDIP += filmstripH
		}
		extraH = int(cDIP * float32(dpi) / 96.0)
	}
	maxW := int(float64(wa.Dx()) * 0.88)
	maxH := int(float64(wa.Dy())*0.88) - extraH
	if maxH < 240 {
		maxH = 240
	}
	scale := 1.0
	if dw > maxW || dh > maxH {
		scale = math.Min(float64(maxW)/float64(dw), float64(maxH)/float64(dh))
	}
	tw := max(420, int(math.Round(float64(dw)*scale)))
	th := max(300, int(math.Round(float64(dh)*scale))+extraH)
	if v.showInfo {
		tw += int(exifDrawerW * float32(dpi) / 96.0)
	}
	cur := v.win.BoundsPx()
	cx := cur.Min.X + cur.Dx()/2
	cy := cur.Min.Y + cur.Dy()/2
	nx := max(wa.Min.X, min(wa.Max.X-tw, cx-tw/2))
	ny := max(wa.Min.Y, min(wa.Max.Y-th, cy-th/2))
	v.win.SetBoundsPx(nx, ny, tw, th)
	v.resetCamera()
}

func (v *Window) toggleFullscreen() {
	v.win.SetFullscreen(!v.win.IsFullscreen())
	v.resetCamera()
	v.win.Invalidate()
}

func (v *Window) toggleTopMost() {
	v.topMost = !v.topMost
	v.win.SetTopMost(v.topMost)
	v.win.Invalidate()
}

func (v *Window) toggleSlideshow() {
	v.slideshow = !v.slideshow
	v.slideStart = time.Now()
	if v.slideshow {
		v.toast(i18n.Tr("幻灯片已开始"))
	} else {
		v.toast(i18n.Tr("幻灯片已暂停"))
	}
	v.win.Invalidate()
}

func (v *Window) updateWindowTitle() {
	if v.win == nil {
		return
	}
	ent, idx, total, ok := v.col.Current()
	if !ok {
		t := i18n.Tr("SnipGlyph 看图器")
		v.tb.Title = t
		v.tb.Subtitle = ""
		v.win.SetTitle(t)
		return
	}
	v.tb.Title = ent.Title
	if total > 1 {
		v.tb.Subtitle = fmt.Sprintf("%d / %d", idx+1, total)
		v.win.SetTitle(fmt.Sprintf("%s (%d/%d) - SnipGlyph", ent.Title, idx+1, total))
	} else {
		v.tb.Subtitle = ""
		v.win.SetTitle(ent.Title + " - SnipGlyph")
	}
}

// ---------- Rendering ----------

func (v *Window) onRender(c *gfx.Canvas, now time.Time) bool {
	th := theme.Current()
	w, h := c.Width(), c.Height()
	keepAnim := false
	// Thumbnails asked for in an earlier frame and not in this one are dropped.
	v.thumbs.BeginRound()

	// Slideshow advance
	if v.slideshow && v.col.Len() > 1 {
		sec := v.settings.SlideshowIntervalSec
		if sec < 1 {
			sec = 4
		}
		if now.Sub(v.slideStart) >= time.Duration(sec)*time.Second {
			v.slideStart = now
			v.navigate(+1)
		}
		keepAnim = true
	}

	// Animation playback tick
	if anim := v.imgSurf.Anim(); anim != nil {
		_, playing := anim.Advance(now)
		if playing {
			keepAnim = true
		}
	}

	v.layoutChrome()

	// Window base backdrop
	if v.win.IsFullscreen() {
		c.FillRect(gfx.Rect{W: w, H: h}, gfx.RGB(12, 12, 14))
	} else if !v.win.Transparent() {
		c.FillRect(gfx.Rect{W: w, H: h}, th.Palette.WindowBg)
	}

	st := v.stageRect()
	stageBg := gfx.RGBA(18, 18, 22, 0.92)
	if !th.Dark {
		stageBg = gfx.RGBA(240, 242, 246, 0.94)
	}
	if v.win.IsFullscreen() {
		stageBg = gfx.RGB(10, 10, 12)
	}
	c.FillRect(st, stageBg)

	// Checkerboard (Full Canvas mode)
	if v.chkMode == imgview.CheckerCanvas {
		v.checker.Draw(c, v.win.Surface(), st, th.Dark, v.settings.CheckerSize)
	}

	if v.gridMode {
		if v.drawGridView(c, st, th, now) {
			keepAnim = true
		}
	} else if v.compareMode {
		v.drawCompareView(c, st, th)
	} else {
		rw, rh := v.imgSurf.RawSize()
		if rw > 0 && rh > 0 {
			dw, dh := v.xform.DisplaySize(rw, rh)
			dr := v.camera.DisplayRect(st, float32(dw), float32(dh), c.DPI())
			if v.chkMode == imgview.CheckerImage {
				cx0, cy0 := max(st.X, dr.X), max(st.Y, dr.Y)
				cx1, cy1 := min(st.Right(), dr.Right()), min(st.Bottom(), dr.Bottom())
				if cx1 > cx0 && cy1 > cy0 {
					v.checker.Draw(c, v.win.Surface(), gfx.Rect{X: cx0, Y: cy0, W: cx1 - cx0, H: cy1 - cy0}, th.Dark, v.settings.CheckerSize)
				}
			}
			v.imgSurf.Draw(c, v.win.Surface(), st, &v.camera, v.xform, imgview.RenderOptions{
				NearestThreshold: v.settings.NearestThreshold,
				Interacting:      v.interacting,
				ColorManagement:  v.settings.ColorManagement,
				MaxTileVRAMBytes: 256 << 20,
			})
			v.drawPixelGrid(c, st, dr, dw, dh, th)
			v.drawClipBlinkiesOverlay(c, st, th)
			v.drawRuler(c, st, dr, dw, dh, th)
			v.drawCropOverlay(c, st, th)
			v.drawLoupe(c, st, th)
		} else if v.loading {
			drawTxt(c, th, i18n.Tr("正在加载图像…"), st, 14, 400, th.Palette.Ink2, gfx.AlignCenter, gfx.VAlignCenter, false)
		} else if v.loadErr != "" {
			drawTxt(c, th, i18n.Tr("无法打开图像：")+v.loadErr, st.Inset(32, 32), 13, 400, th.Palette.Danger, gfx.AlignCenter, gfx.VAlignCenter, true)
		} else {
			drawTxt(c, th, i18n.Tr("拖入图片文件，或按 Ctrl+O 打开 / Ctrl+V 粘贴"), st, 14, 400, th.Palette.Ink3, gfx.AlignCenter, gfx.VAlignCenter, false)
		}

		if !v.cropMode {
			v.drawEdgeNavArrows(c, st, th)
			v.drawMediaControlPill(c, st, th)
		}
	}

	// Slideshow thin top accent progress bar
	if v.slideshow && v.col.Len() > 1 {
		sec := max(1, v.settings.SlideshowIntervalSec)
		prog := float32(now.Sub(v.slideStart).Seconds()) / float32(sec)
		if prog > 1 {
			prog = 1
		}
		c.FillRect(gfx.Rect{X: st.X, Y: st.Y, W: st.W * prog, H: 2.5}, th.Palette.Accent)
	}

	// Titlebar & Toolbar
	if v.chromeVisible() {
		v.tb.Draw(c, th, now)
		if v.showToolbar {
			tbRect := gfx.Rect{X: 0, Y: theme.TitlebarHeight, W: w, H: toolbarH}
			c.FillRect(tbRect, th.Palette.Layer)
			c.Line(0, tbRect.Bottom(), w, tbRect.Bottom(), th.Palette.Stroke, 1, false)
			for _, dx := range v.tbDividers {
				c.Line(dx, tbRect.Y+14, dx, tbRect.Bottom()-14, th.Palette.Stroke, 1, false)
			}
			for _, b := range v.toolBtns {
				if !b.Bounds.Empty() && b.Draw(c, th, now) {
					keepAnim = true
				}
			}
		}
	} else if v.floatingToolbarVisible() {
		pill := gfx.Rect{X: 6, Y: 4, W: w - 12, H: 46}
		c.DrawFluentSurface(pill, 8, th.Palette.Flyout, th.Palette.StrokeStrong, th.Palette.Bevel, th.Dark)
		for _, dx := range v.tbDividers {
			c.Line(dx, pill.Y+13, dx, pill.Bottom()-13, th.Palette.Stroke, 1, false)
		}
		for _, b := range v.toolBtns {
			if !b.Bounds.Empty() && b.Draw(c, th, now) {
				keepAnim = true
			}
		}
	}

	// Bottom Filmstrip Thumbnail Bar
	v.drawFilmstrip(c, th)

	// Right-side EXIF + AI Prompt Drawer OR Live Histogram & Adjustments Drawer
	if v.showInfo {
		if v.drawInfoDrawer(c, th, now) {
			keepAnim = true
		}
	} else if v.showAdjust {
		if v.drawAdjustDrawer(c, th, now) {
			keepAnim = true
		}
	}

	// Bottom Status Bar
	v.drawStatusBar(c, th)

	// Inline F2 Rename Modal
	if v.renameActive {
		if v.drawRenameModal(c, th, now) {
			keepAnim = true
		}
	}

	// Quick File Triage Modal (M)
	if v.triageActive {
		v.drawTriageModal(c, th)
	}

	// Confirm Dialog overlay (e.g. permanent Shift+Delete)
	if v.confirmDlg.Active() {
		if v.confirmDlg.Draw(c, th, now) {
			keepAnim = true
		}
	}

	// Fluent 2 Hover Tooltip (top-most layer, never clipped by toolbar/drawer)
	if v.tip.Draw(c, th, now) {
		keepAnim = true
	}

	return keepAnim
}

func (v *Window) drawEdgeNavArrows(c *gfx.Canvas, st gfx.Rect, th *theme.Theme) {
	v.edgePrevRect = gfx.Rect{}
	v.edgeNextRect = gfx.Rect{}
	if v.col.Len() <= 1 || !v.hoverInStage || v.panning {
		return
	}
	const sz float32 = 40
	cy := st.Y + (st.H-sz)*0.5
	leftZone := v.hoverX >= st.X && v.hoverX <= st.X+84
	rightZone := v.hoverX >= st.Right()-84 && v.hoverX <= st.Right()
	if leftZone {
		v.edgePrevRect = gfx.Rect{X: st.X + 14, Y: cy, W: sz, H: sz}
		bg := gfx.RGBA(28, 28, 32, 0.72)
		if v.edgeHot == -1 {
			bg = th.Palette.Accent
		}
		c.FillRoundedRect(v.edgePrevRect, 20, bg)
		icons.Draw(c, icons.ChevronLeft, v.edgePrevRect.Inset(10, 10), gfx.RGBA(255, 255, 255, 0.94))
	}
	if rightZone {
		v.edgeNextRect = gfx.Rect{X: st.Right() - 14 - sz, Y: cy, W: sz, H: sz}
		bg := gfx.RGBA(28, 28, 32, 0.72)
		if v.edgeHot == 1 {
			bg = th.Palette.Accent
		}
		c.FillRoundedRect(v.edgeNextRect, 20, bg)
		icons.Draw(c, icons.ChevronRight, v.edgeNextRect.Inset(10, 10), gfx.RGBA(255, 255, 255, 0.94))
	}
}

func (v *Window) animFrameFromX(x float32, total int) int {
	if total <= 1 || v.animTrackRect.W <= 1 {
		return 0
	}
	const pad float32 = 8
	usable := max(1, v.animTrackRect.W-pad*2)
	t := (x - (v.animTrackRect.X + pad)) / usable
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	return int(math.Round(float64(t) * float64(total-1)))
}

func (v *Window) drawMediaControlPill(c *gfx.Canvas, st gfx.Rect, th *theme.Theme) {
	v.animPlayRect = gfx.Rect{}
	v.animPrevRect = gfx.Rect{}
	v.animNextRect = gfx.Rect{}
	v.animSpdRect = gfx.Rect{}
	v.animTrackRect = gfx.Rect{}
	v.animCopyRect = gfx.Rect{}
	v.animExtractRect = gfx.Rect{}

	anim := v.imgSurf.Anim()
	isMulti := anim == nil && v.curMeta.Kind == imgcodec.MediaMultiPage && v.curMeta.FrameCount > 1
	if anim == nil && !isMulti {
		return
	}
	if anim != nil {
		pillW := min(max(float32(360), st.W*0.56), min(float32(540), max(260, st.W-24)))
		pillH := float32(42)
		pill := gfx.Rect{X: st.X + (st.W-pillW)*0.5, Y: st.Bottom() - pillH - 12, W: pillW, H: pillH}
		c.DrawShadow(pill, 21, 0.32)
		c.DrawFluentSurface(pill, 21, th.Palette.Flyout, th.Palette.StrokeStrong, th.Palette.Bevel, th.Dark)

		cy := pill.Y + (pillH-30)*0.5
		v.animPrevRect = gfx.Rect{X: pill.X + 8, Y: cy, W: 28, H: 30}
		v.animPlayRect = gfx.Rect{X: pill.X + 38, Y: cy, W: 30, H: 30}
		v.animNextRect = gfx.Rect{X: pill.X + 70, Y: cy, W: 28, H: 30}
		v.animExtractRect = gfx.Rect{X: pill.Right() - 34, Y: cy, W: 26, H: 30}
		v.animCopyRect = gfx.Rect{X: v.animExtractRect.X - 28, Y: cy, W: 26, H: 30}
		v.animSpdRect = gfx.Rect{X: v.animCopyRect.X - 46, Y: cy, W: 44, H: 30}
		lblRect := gfx.Rect{X: v.animSpdRect.X - 58, Y: pill.Y, W: 56, H: pillH}

		// Subtle hover pills on buttons
		for _, r := range []gfx.Rect{v.animPrevRect, v.animPlayRect, v.animNextRect, v.animSpdRect, v.animCopyRect, v.animExtractRect} {
			if !v.animScrubbing && r.Contains(v.hoverX, v.hoverY) {
				c.FillRoundedRect(r, 6, th.Palette.HoverStrong)
			}
		}

		icons.Draw(c, icons.ChevronLeft, v.animPrevRect.Inset(6, 7), th.Palette.Ink)
		ic := icons.Play
		if anim.Playing() && !v.animScrubbing {
			ic = icons.Pause
		}
		icons.Draw(c, ic, v.animPlayRect.Inset(6, 6), th.Palette.Accent)
		icons.Draw(c, icons.ChevronRight, v.animNextRect.Inset(6, 7), th.Palette.Ink)
		icons.Draw(c, icons.Copy, v.animCopyRect.Inset(5, 7), th.Palette.Ink2)
		icons.Draw(c, icons.Folder, v.animExtractRect.Inset(5, 7), th.Palette.Ink2)

		total := max(1, anim.FrameCount())
		curIdx := anim.FrameIndex()
		if v.animScrubbing {
			curIdx = max(0, min(total-1, v.animScrubIdx))
		}

		// Draggable Fluent 2 frame timeline scrubber
		trackX := v.animNextRect.Right() + 8
		trackW := lblRect.X - trackX - 6
		if trackW >= 48 {
			v.animTrackRect = gfx.Rect{X: trackX, Y: pill.Y + 6, W: trackW, H: pillH - 12}
			const pad float32 = 8
			barX := v.animTrackRect.X + pad
			barW := max(1, v.animTrackRect.W-pad*2)
			barH := float32(4)
			barY := pill.Y + (pillH-barH)*0.5
			var frac float32
			if total > 1 {
				frac = float32(curIdx) / float32(total-1)
			}
			// Background rail
			c.FillRoundedRect(gfx.Rect{X: barX, Y: barY, W: barW, H: barH}, 2, th.Palette.StrokeStrong)
			// Active progress fill
			fillW := barW * frac
			if fillW > 0 {
				c.FillRoundedRect(gfx.Rect{X: barX, Y: barY, W: fillW, H: barH}, 2, th.Palette.Accent)
			}
			// Fluent 2 circular thumb knob
			knobX := barX + fillW
			knobY := pill.Y + pillH*0.5
			knobR := float32(6.5)
			if v.animScrubbing || v.animTrackHover {
				knobR = 8.0
			}
			c.FillCircle(knobX, knobY, knobR, th.Palette.Accent)
			c.StrokeCircle(knobX, knobY, knobR, th.Palette.Flyout, 1.5)
			innerR := knobR * 0.45
			if v.animScrubbing {
				innerR = knobR * 0.34
			}
			c.FillCircle(knobX, knobY, innerR, th.Palette.OnAccent)
		}

		lbl := fmt.Sprintf("%d/%d", curIdx+1, total)
		drawTxt(c, th, lbl, lblRect, 11.5, 500, th.Palette.Ink2, gfx.AlignCenter, gfx.VAlignCenter, false)
		drawTxt(c, th, fmt.Sprintf("%.2gx", anim.Speed()), v.animSpdRect, 11.5, 600, th.Palette.Ink, gfx.AlignCenter, gfx.VAlignCenter, false)
	} else {
		pillW := float32(164)
		pill := gfx.Rect{X: st.X + (st.W-pillW)*0.5, Y: st.Bottom() - 46, W: pillW, H: 34}
		c.DrawFluentSurface(pill, 17, th.Palette.Flyout, th.Palette.StrokeStrong, th.Palette.Bevel, th.Dark)
		v.animPrevRect = gfx.Rect{X: pill.X + 8, Y: pill.Y + 3, W: 28, H: 28}
		v.animNextRect = gfx.Rect{X: pill.Right() - 36, Y: pill.Y + 3, W: 28, H: 28}
		icons.Draw(c, icons.ChevronLeft, v.animPrevRect.Inset(6, 6), th.Palette.Ink)
		icons.Draw(c, icons.ChevronRight, v.animNextRect.Inset(6, 6), th.Palette.Ink)
		lbl := i18n.Trf("第 %d/%d 页", v.curPageIdx+1, v.curMeta.FrameCount)
		drawTxt(c, th, lbl, gfx.Rect{X: pill.X + 38, Y: pill.Y, W: pill.W - 76, H: pill.H}, 11.5, 500, th.Palette.Ink, gfx.AlignCenter, gfx.VAlignCenter, false)
	}
}

func (v *Window) drawFilmstrip(c *gfx.Canvas, th *theme.Theme) {
	fr := v.filmstripRect()
	if fr.Empty() {
		return
	}
	c.FillRect(fr, th.Palette.Layer)
	c.Line(fr.X, fr.Y, fr.Right(), fr.Y, th.Palette.Stroke, 1, false)

	totalLen := v.col.Len()
	if totalLen == 0 {
		return
	}
	step := filmThumbW + filmGap
	totalW := float32(totalLen)*step + filmGap
	maxScroll := max(0, totalW-fr.W)
	if v.filmScrollX < 0 {
		v.filmScrollX = 0
	}
	if v.filmScrollX > maxScroll {
		v.filmScrollX = maxScroll
	}

	c.PushClip(fr)
	defer c.PopClip()

	firstVis := max(0, int((v.filmScrollX-filmGap)/step)-1)
	lastVis := min(totalLen-1, int((v.filmScrollX+fr.W)/step)+1)
	vis, activeIdx, _ := v.col.SliceRange(firstVis, lastVis+1, v.filmVisBuf)
	v.filmVisBuf = vis
	focus := thumbFocus(firstVis, lastVis, activeIdx)
	ty := fr.Y + (fr.H-filmThumbH)*0.5

	for i := firstVis; i <= lastVis; i++ {
		rel := i - firstVis
		if rel < 0 || rel >= len(vis) {
			break
		}
		tx := fr.X + filmGap + float32(i)*step - v.filmScrollX
		tile := gfx.Rect{X: tx, Y: ty, W: filmThumbW, H: filmThumbH}
		bg := th.Palette.Control
		if i == v.filmHover {
			bg = th.Palette.ControlHover
		}
		c.FillRoundedRect(tile, 6, bg)

		bmp := v.thumbs.GetOrRequest(v.win.Surface(), vis[rel], abs(i-focus), v.thumbReadyCb)
		if bmp != nil {
			sz := bmp.GetPixelSize()
			bw, bh := float32(max(1, int(sz.Width))), float32(max(1, int(sz.Height)))
			inner := tile.Inset(3, 3)
			sc := min(inner.W/bw, inner.H/bh)
			dw, dh := bw*sc, bh*sc
			dst := gfx.Rect{X: inner.X + (inner.W-dw)*0.5, Y: inner.Y + (inner.H-dh)*0.5, W: dw, H: dh}
			c.DrawBitmap(bmp, dst, 1.0, false)
		} else {
			icons.Draw(c, icons.Image, tile.Inset(20, 16), th.Palette.Ink3)
		}

		if i == activeIdx {
			c.StrokeRoundedRect(tile, 6, th.Palette.Accent, 2.0)
		} else {
			c.StrokeRoundedRect(tile, 6, th.Palette.Stroke, 1.0)
		}
	}
	v.prefetchThumbs(firstVis, lastVis)
}

// thumbPrefetch is how many thumbnails past each end of the visible ones get
// decoded ahead once those on screen are done.
const thumbPrefetch = 32

// thumbFocus is the index thumbnails load outward from: the open image when it
// is among first..last, otherwise the middle of them.
func thumbFocus(first, last, active int) int {
	if active >= first && active <= last {
		return active
	}
	return (first + last) / 2
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// prefetchThumbs queues the thumbnails just past first..last, nearest first, so
// scrolling a little shows them at once.
func (v *Window) prefetchThumbs(first, last int) {
	lo, hi := max(0, first-thumbPrefetch), min(v.col.Len(), last+1+thumbPrefetch)
	if lo >= hi {
		return
	}
	ents, _, _ := v.col.SliceRange(lo, hi, v.prefetchBuf)
	v.prefetchBuf = ents
	for d := 1; d <= thumbPrefetch; d++ {
		for _, i := range [2]int{last + d, first - d} {
			if i < lo || i-lo >= len(ents) {
				continue
			}
			if !v.thumbs.Prefetch(ents[i-lo], d) {
				return
			}
		}
	}
}

func (v *Window) centerFilmstrip(idx int) {
	fr := v.filmstripRect()
	if fr.Empty() {
		return
	}
	step := filmThumbW + filmGap
	target := filmGap + float32(idx)*step + filmThumbW*0.5 - fr.W*0.5
	totalW := float32(v.col.Len())*step + filmGap
	maxScroll := max(0, totalW-fr.W)
	v.filmScrollX = max(0, min(maxScroll, target))
}

func mergeProbedMeta(dst *imgcodec.Meta, src imgcodec.Meta) {
	if dst == nil {
		return
	}
	if dst.Format == "" {
		dst.Format = src.Format
	}
	if dst.FileSize == 0 && src.FileSize > 0 {
		dst.FileSize = src.FileSize
	}
	if dst.BitsPerPixel == 0 && src.BitsPerPixel > 0 {
		dst.BitsPerPixel = src.BitsPerPixel
	}
	if src.HasAlpha {
		dst.HasAlpha = true
	}
	if src.IsHDR {
		dst.IsHDR = true
	}
	if dst.Orientation <= 1 && src.Orientation > 1 {
		dst.Orientation = src.Orientation
	}
	if dst.FrameCount <= 1 && src.FrameCount > 1 {
		dst.FrameCount = src.FrameCount
		dst.Kind = src.Kind
	}
	if len(dst.ICCProfile) == 0 && len(src.ICCProfile) > 0 {
		dst.ICCProfile = src.ICCProfile
	}
	if dst.GenPrompt == "" && src.GenPrompt != "" {
		dst.GenPrompt = src.GenPrompt
	}
	if dst.EXIF.CameraMake == "" {
		dst.EXIF.CameraMake = src.EXIF.CameraMake
	}
	if dst.EXIF.CameraModel == "" {
		dst.EXIF.CameraModel = src.EXIF.CameraModel
	}
	if dst.EXIF.LensModel == "" {
		dst.EXIF.LensModel = src.EXIF.LensModel
	}
	if dst.EXIF.DateTaken == "" {
		dst.EXIF.DateTaken = src.EXIF.DateTaken
	}
	if dst.EXIF.ExposureTime == "" {
		dst.EXIF.ExposureTime = src.EXIF.ExposureTime
	}
	if dst.EXIF.FNumber == "" {
		dst.EXIF.FNumber = src.EXIF.FNumber
	}
	if dst.EXIF.ISO == "" {
		dst.EXIF.ISO = src.EXIF.ISO
	}
	if dst.EXIF.FocalLength == "" {
		dst.EXIF.FocalLength = src.EXIF.FocalLength
	}
	if dst.EXIF.GPSLat == nil && src.EXIF.GPSLat != nil {
		dst.EXIF.GPSLat = src.EXIF.GPSLat
		dst.EXIF.GPSLon = src.EXIF.GPSLon
	}
}

func (v *Window) infoButtons() []*widget.Button {
	return []*widget.Button{&v.infoCloseBt, &v.infoCopyBt, &v.infoRenameBt, &v.infoRevealBt, &v.infoPropsBt, &v.copyPromptBt}
}

func (v *Window) updateTooltip(mx, my float32, now time.Time) {
	for _, b := range v.toolBtns {
		if !b.Bounds.Empty() && b.Bounds.Contains(mx, my) && b.Tooltip != "" {
			v.tip.SetTargetWithShortcut(b.Tooltip, b.Shortcut, b.Bounds, now)
			return
		}
	}
	if v.showInfo {
		for _, b := range v.infoButtons() {
			if !b.Bounds.Empty() && b.Bounds.Contains(mx, my) && b.Tooltip != "" {
				v.tip.SetTargetWithShortcut(b.Tooltip, b.Shortcut, b.Bounds, now)
				return
			}
		}
	}
	if v.showAdjust {
		for _, b := range v.adjPanel.allButtons {
			if !b.Bounds.Empty() && b.Bounds.Contains(mx, my) && b.Tooltip != "" {
				v.tip.SetTargetWithShortcut(b.Tooltip, b.Shortcut, b.Bounds, now)
				return
			}
		}
	}
	if !v.edgePrevRect.Empty() && v.edgePrevRect.Contains(mx, my) {
		v.tip.SetTargetWithShortcut(i18n.Tr("上一张图像"), v.shortcutFor("viewer.prev", "←"), v.edgePrevRect, now)
		return
	}
	if !v.edgeNextRect.Empty() && v.edgeNextRect.Contains(mx, my) {
		v.tip.SetTargetWithShortcut(i18n.Tr("下一张图像"), v.shortcutFor("viewer.next", "→"), v.edgeNextRect, now)
		return
	}
	if anim := v.imgSurf.Anim(); anim != nil {
		if !v.animPrevRect.Empty() && v.animPrevRect.Contains(mx, my) {
			v.tip.SetTargetWithShortcut(i18n.Tr("上一帧"), ",", v.animPrevRect, now)
			return
		}
		if !v.animPlayRect.Empty() && v.animPlayRect.Contains(mx, my) {
			v.tip.SetTargetWithShortcut(i18n.Tr("播放 / 暂停"), "Space", v.animPlayRect, now)
			return
		}
		if !v.animNextRect.Empty() && v.animNextRect.Contains(mx, my) {
			v.tip.SetTargetWithShortcut(i18n.Tr("下一帧"), ".", v.animNextRect, now)
			return
		}
		if !v.animSpdRect.Empty() && v.animSpdRect.Contains(mx, my) {
			v.tip.SetTargetWithShortcut(i18n.Tr("切换播放倍速"), "S", v.animSpdRect, now)
			return
		}
		if !v.animTrackRect.Empty() && v.animTrackRect.Contains(mx, my) {
			total := max(1, anim.FrameCount())
			hoverFrame := v.animFrameFromX(mx, total)
			anchor := gfx.Rect{X: mx - 16, Y: v.animTrackRect.Y, W: 32, H: v.animTrackRect.H}
			v.tip.SetTarget(i18n.Trf("第 %d / %d 帧（拖动定位）", hoverFrame+1, total), anchor, now)
			return
		}
	} else if v.curMeta.Kind == imgcodec.MediaMultiPage && v.curMeta.FrameCount > 1 {
		if !v.animPrevRect.Empty() && v.animPrevRect.Contains(mx, my) {
			v.tip.SetTargetWithShortcut(i18n.Tr("上一页"), ",", v.animPrevRect, now)
			return
		}
		if !v.animNextRect.Empty() && v.animNextRect.Contains(mx, my) {
			v.tip.SetTargetWithShortcut(i18n.Tr("下一页"), ".", v.animNextRect, now)
			return
		}
	}
	if !v.statusInfoRect.Empty() && v.statusInfoRect.Contains(mx, my) {
		v.tip.SetTargetWithShortcut(i18n.Tr("图像详细信息 / EXIF"), v.shortcutFor("viewer.info", "I"), v.statusInfoRect, now)
		return
	}
	fr := v.filmstripRect()
	if !fr.Empty() && fr.Contains(mx, my) {
		step := filmThumbW + filmGap
		idx := int((mx - fr.X + v.filmScrollX - filmGap) / step)
		entries, _ := v.col.Snapshot()
		if idx >= 0 && idx < len(entries) {
			tx := fr.X + filmGap + float32(idx)*step - v.filmScrollX
			ty := fr.Y + (fr.H-filmThumbH)*0.5
			v.tip.SetTarget(entries[idx].Title, gfx.Rect{X: tx, Y: ty, W: filmThumbW, H: filmThumbH}, now)
			return
		}
	}
	v.tip.Dismiss()
}

func gcdInt(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	if a <= 0 {
		return 1
	}
	return a
}

func formatAspectRatio(w, h int) string {
	if w <= 0 || h <= 0 {
		return ""
	}
	g := gcdInt(w, h)
	rw, rh := w/g, h/g
	dec := float64(w) / float64(h)
	if rw <= 64 && rh <= 64 {
		return fmt.Sprintf("%d:%d (%.2f:1)", rw, rh, dec)
	}
	return fmt.Sprintf("%.2f:1", dec)
}

func formatOrientLabel(o uint8) string {
	switch o {
	case 2:
		return i18n.Tr("2 (水平翻转)")
	case 3:
		return i18n.Tr("3 (旋转 180°)")
	case 4:
		return i18n.Tr("4 (垂直翻转)")
	case 5:
		return i18n.Tr("5 (转置)")
	case 6:
		return i18n.Tr("6 (顺时针 90°)")
	case 7:
		return i18n.Tr("7 (横轴转置)")
	case 8:
		return i18n.Tr("8 (逆时针 90°)")
	default:
		return i18n.Tr("1 (正常)")
	}
}

func formatBytesExact(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%s (%d B)", formatFileSize(n), n)
}

func mediaKindLabel(k imgcodec.MediaKind) string {
	switch k {
	case imgcodec.MediaAnimated:
		return i18n.Tr("动态图像")
	case imgcodec.MediaMultiPage:
		return i18n.Tr("多页图像")
	case imgcodec.MediaVector:
		return i18n.Tr("矢量图形")
	default:
		return i18n.Tr("静态图像")
	}
}

type infoKVItem struct {
	key  string
	val  string
	wrap bool
}

func (v *Window) collectDetailSections() (basic []infoKVItem, exifItems []infoKVItem) {
	m := v.curMeta
	rw, rh := v.imgSurf.RawSize()
	dw, dh := v.xform.DisplaySize(rw, rh)
	add := func(dst *[]infoKVItem, k, val string, wrap bool) {
		if strings.TrimSpace(val) != "" {
			*dst = append(*dst, infoKVItem{key: k, val: val, wrap: wrap})
		}
	}

	if v.curEntry.Title != "" {
		add(&basic, i18n.Tr("文件名"), v.curEntry.Title, true)
	}
	if v.curEntry.Path != "" {
		add(&basic, i18n.Tr("所在目录"), filepath.Dir(v.curEntry.Path), true)
	} else {
		add(&basic, i18n.Tr("来源"), i18n.Tr("剪贴板 / 内存图像"), false)
	}

	fmtStr := m.Format
	if fmtStr == "" {
		fmtStr = "RGBA"
	}
	add(&basic, i18n.Tr("格式"), fmtStr+" · "+mediaKindLabel(m.Kind), false)

	if dw > 0 && dh > 0 {
		mp := float64(dw*dh) / 1_000_000.0
		add(&basic, i18n.Tr("分辨率"), fmt.Sprintf("%d × %d px (%.2f MP)", dw, dh, mp), false)
		add(&basic, i18n.Tr("宽高比"), formatAspectRatio(dw, dh), false)
		rawRAM := int64(dw) * int64(dh) * 4
		add(&basic, i18n.Tr("像素内存"), formatFileSize(rawRAM), false)
	}
	if m.FileSize > 0 {
		add(&basic, i18n.Tr("文件大小"), formatBytesExact(m.FileSize), false)
	}
	bpp := m.BitsPerPixel
	if bpp == 0 && dw > 0 {
		if m.HasAlpha {
			bpp = 32
		} else {
			bpp = 24
		}
	}
	if bpp > 0 {
		alphaTxt := i18n.Tr("不含透明通道")
		if m.HasAlpha {
			alphaTxt = i18n.Tr("含透明通道")
		}
		if m.IsHDR {
			alphaTxt += " · HDR"
		}
		add(&basic, i18n.Tr("色彩深度"), fmt.Sprintf("%d-bit · %s", bpp, alphaTxt), false)
	}
	if len(m.ICCProfile) > 0 {
		add(&basic, i18n.Tr("色彩配置"), i18n.Trf("内嵌 ICC (%d B)", len(m.ICCProfile)), false)
	} else if dw > 0 {
		add(&basic, i18n.Tr("色彩配置"), i18n.Tr("sRGB（默认）"), false)
	}
	if m.FrameCount > 1 {
		add(&basic, i18n.Tr("帧数/页数"), fmt.Sprintf("%d", m.FrameCount), false)
	}
	if m.Orientation > 1 {
		add(&basic, i18n.Tr("EXIF 方向"), formatOrientLabel(m.Orientation), false)
	}
	if !v.curFileModTime.IsZero() {
		add(&basic, i18n.Tr("修改时间"), v.curFileModTime.Format("2006-01-02 15:04:05"), false)
	}
	if m.IsPreview {
		add(&basic, i18n.Tr("解码状态"), i18n.Tr("RAW 瞬时预览"), false)
	}

	if dw > 0 {
		viewState := fmt.Sprintf("%.0f%%", v.camera.Zoom*100)
		if v.xform.Rot90 != 0 {
			viewState += fmt.Sprintf(" · %d°", v.xform.Rot90*90)
		}
		if v.xform.FlipH {
			viewState += " · " + i18n.Tr("水平翻转")
		}
		if v.xform.FlipV {
			viewState += " · " + i18n.Tr("垂直翻转")
		}
		if v.xform.Channel != imgview.ChannelRGBA {
			viewState += " · " + v.xform.Channel.Label()
		}
		if v.imgSurf.IsTiled() {
			viewState += " · " + i18n.Tr("GPU 虚拟分块")
		}
		add(&basic, i18n.Tr("当前视图"), viewState, false)
	}

	ex := m.EXIF
	cam := strings.TrimSpace(ex.CameraMake + " " + ex.CameraModel)
	add(&exifItems, i18n.Tr("相机"), cam, true)
	add(&exifItems, i18n.Tr("镜头"), ex.LensModel, true)
	add(&exifItems, i18n.Tr("曝光"), strings.TrimSpace(ex.ExposureTime+"  "+ex.FNumber), false)
	add(&exifItems, "ISO", ex.ISO, false)
	add(&exifItems, i18n.Tr("焦距"), ex.FocalLength, false)
	add(&exifItems, i18n.Tr("拍摄时间"), ex.DateTaken, false)
	if ex.GPSLat != nil && ex.GPSLon != nil {
		add(&exifItems, "GPS", fmt.Sprintf("%.5f, %.5f", *ex.GPSLat, *ex.GPSLon), false)
	}
	return basic, exifItems
}

func (v *Window) copyDetailedInfo() {
	basic, exifItems := v.collectDetailSections()
	var sb strings.Builder
	for _, it := range basic {
		fmt.Fprintf(&sb, "%s: %s\n", it.key, it.val)
	}
	if len(exifItems) > 0 {
		sb.WriteString("\n[EXIF]\n")
		for _, it := range exifItems {
			fmt.Fprintf(&sb, "%s: %s\n", it.key, it.val)
		}
	}
	if v.curMeta.GenPrompt != "" {
		sb.WriteString("\n[AI Prompt]\n")
		sb.WriteString(v.curMeta.GenPrompt)
		sb.WriteByte('\n')
	}
	txt := strings.TrimSpace(sb.String())
	if txt == "" {
		return
	}
	winclip.SetTextAsync(txt, winclip.WriteOptions{}, nil)
	v.toast(i18n.Tr("已复制图像详细信息"))
}

func (v *Window) drawInfoDrawer(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	dr := v.infoDrawerRect()
	if dr.Empty() {
		v.infoBodyRect = gfx.Rect{}
		for _, b := range v.infoButtons() {
			b.Bounds = gfx.Rect{}
		}
		return false
	}

	keep := false
	c.FillRect(dr, th.Palette.Layer)
	c.Line(dr.X, dr.Y, dr.X, dr.Bottom(), th.Palette.Stroke, 1, false)

	// Fixed drawer header + quick action bar
	x := dr.X + 14
	w := dr.W - 28
	hdrH := float32(42)
	drawTxt(c, th, i18n.Tr("图像信息"), gfx.Rect{X: x, Y: dr.Y + 8, W: w - 34, H: 26}, 14.5, 600, th.Palette.Ink, gfx.AlignLeading, gfx.VAlignCenter, false)
	v.infoCloseBt.Bounds = gfx.Rect{X: dr.Right() - 38, Y: dr.Y + 7, W: 28, H: 28}
	if v.infoCloseBt.Draw(c, th, now) {
		keep = true
	}

	// Quick actions strip (2x2 clean Fluent buttons for disk files: Copy / Rename / Open Folder / Properties)
	actY := dr.Y + hdrH
	actH := float32(34)
	isDisk := v.curEntry.Path != ""
	if isDisk {
		actH = 68
		bw := (w - 6) / 2
		v.infoCopyBt.Bounds = gfx.Rect{X: x, Y: actY, W: bw, H: 28}
		v.infoRenameBt.Bounds = gfx.Rect{X: x + bw + 6, Y: actY, W: bw, H: 28}
		v.infoRevealBt.Bounds = gfx.Rect{X: x, Y: actY + 34, W: bw, H: 28}
		v.infoPropsBt.Bounds = gfx.Rect{X: x + bw + 6, Y: actY + 34, W: bw, H: 28}
		for _, bt := range []*widget.Button{&v.infoCopyBt, &v.infoRenameBt, &v.infoRevealBt, &v.infoPropsBt} {
			if bt.Draw(c, th, now) {
				keep = true
			}
		}
	} else {
		v.infoCopyBt.Bounds = gfx.Rect{X: x, Y: actY, W: w, H: 28}
		v.infoRenameBt.Bounds = gfx.Rect{}
		v.infoRevealBt.Bounds = gfx.Rect{}
		v.infoPropsBt.Bounds = gfx.Rect{}
		if v.infoCopyBt.Draw(c, th, now) {
			keep = true
		}
	}

	bodyTop := actY + actH + 4
	c.Line(dr.X, bodyTop, dr.Right(), bodyTop, th.Palette.Stroke, 1, false)
	bodyR := gfx.Rect{X: dr.X, Y: bodyTop + 1, W: dr.W, H: max(1, dr.Bottom()-bodyTop-1)}
	v.infoBodyRect = bodyR

	scrollY, scrollAnim := v.infoScroll.Update(now)
	if scrollAnim {
		keep = true
	}

	c.PushClip(bodyR)
	defer c.PopClip()

	y := bodyR.Y + 12 - scrollY
	contentStartY := y
	keyW := float32(76)
	valW := max(80, w-keyW-8)
	valStyle := gfx.TextStyle{Family: th.FontSans, Size: 12, Wrap: true, Align: gfx.AlignLeading, VAlign: gfx.VAlignNear}

	curGen := v.loadGen.Load()
	ic := &v.infoCache
	if !ic.valid || ic.loadGen != curGen || ic.width != w || ic.title != v.curEntry.Title ||
		ic.fileSize != v.curMeta.FileSize || ic.rot90 != v.xform.Rot90 ||
		ic.flipH != v.xform.FlipH || ic.flipV != v.xform.FlipV || ic.genPrompt != v.curMeta.GenPrompt {
		basic, exifItems := v.collectDetailSections()
		measureRows := func(items []infoKVItem) []float32 {
			hs := make([]float32, len(items))
			for i, it := range items {
				h := float32(22)
				if it.wrap {
					_, mh := c.Device().MeasureText(it.val, valStyle, valW-16, 120)
					h = max(22, mh+6)
				}
				hs[i] = h
			}
			return hs
		}
		ic.basic = basic
		ic.exif = exifItems
		ic.basicH = measureRows(basic)
		ic.exifH = measureRows(exifItems)
		ic.promptH = 0
		if v.curMeta.GenPrompt != "" {
			promptStyle := gfx.TextStyle{Family: th.FontSans, Size: 11.5, Wrap: true, Align: gfx.AlignLeading, VAlign: gfx.VAlignNear}
			_, ic.promptH = c.Device().MeasureText(v.curMeta.GenPrompt, promptStyle, w-18, 1200)
		}
		ic.valid = true
		ic.loadGen = curGen
		ic.width = w
		ic.title = v.curEntry.Title
		ic.fileSize = v.curMeta.FileSize
		ic.rot90 = v.xform.Rot90
		ic.flipH = v.xform.FlipH
		ic.flipV = v.xform.FlipV
		ic.genPrompt = v.curMeta.GenPrompt
	}

	drawSection := func(title string, items []infoKVItem, rowH []float32) {
		if len(items) == 0 {
			return
		}
		drawTxt(c, th, title, gfx.Rect{X: x, Y: y, W: w, H: 20}, 12, 600, th.Palette.Accent, gfx.AlignLeading, gfx.VAlignCenter, false)
		y += 24
		cardTop := y
		totalH := float32(10)
		for _, h := range rowH {
			totalH += h + 2
		}
		totalH += 6
		cardR := gfx.Rect{X: x, Y: cardTop, W: w, H: totalH}
		c.DrawFluentSurface(cardR, theme.RadiusCard, th.Palette.Control, th.Palette.Stroke, th.Palette.Bevel, th.Dark)
		ry := cardTop + 8
		for i, it := range items {
			drawTxt(c, th, it.key, gfx.Rect{X: x + 10, Y: ry, W: keyW, H: 20}, 11.5, 500, th.Palette.Ink3, gfx.AlignLeading, gfx.VAlignNear, false)
			if it.wrap {
				c.DrawText(it.val, gfx.Rect{X: x + 10 + keyW + 4, Y: ry, W: valW - 16, H: rowH[i]}, valStyle, th.Palette.Ink)
			} else {
				drawTxt(c, th, it.val, gfx.Rect{X: x + 10 + keyW + 4, Y: ry, W: valW - 16, H: 20}, 12, 400, th.Palette.Ink, gfx.AlignLeading, gfx.VAlignNear, false)
			}
			ry += rowH[i] + 2
		}
		y = cardTop + totalH + 14
	}

	basic, exifItems, exifH := ic.basic, ic.exif, ic.exifH
	drawSection(i18n.Tr("基本属性"), basic, ic.basicH)

	// 5-Swatch Dominant Color Palette (click any swatch to copy #RRGGBB)
	v.paletteRects = v.paletteRects[:0]
	if len(v.paletteColors) > 0 {
		drawTxt(c, th, i18n.Tr("主题色板（点击复制色值）"), gfx.Rect{X: x, Y: y, W: w, H: 20}, 12, 600, th.Palette.Accent, gfx.AlignLeading, gfx.VAlignCenter, false)
		y += 24
		n := len(v.paletteColors)
		gap := float32(6)
		swW := (w - gap*float32(n-1)) / float32(n)
		for i, rgb := range v.paletteColors {
			sr := gfx.Rect{X: x + float32(i)*(swW+gap), Y: y, W: swW, H: 32}
			v.paletteRects = append(v.paletteRects, sr)
			c.FillRoundedRect(sr, 6, gfx.RGB(rgb[0], rgb[1], rgb[2]))
			bCol := th.Palette.Stroke
			if sr.Contains(v.hoverX, v.hoverY) {
				bCol = th.Palette.Accent
			}
			c.StrokeRoundedRect(sr, 6, bCol, 1.2)
			hexStr := fmt.Sprintf("#%02X%02X%02X", rgb[0], rgb[1], rgb[2])
			c.DrawText(hexStr, gfx.Rect{X: sr.X, Y: sr.Bottom() + 2, W: sr.W, H: 16}, gfx.TextStyle{
				Family: th.FontSans, Size: 9.5, Weight: 500, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Tabular: true,
			}, th.Palette.Ink2)
		}
		y += 58
	}

	if v.curHist.Samples > 0 {
		drawTxt(c, th, i18n.Tr("RGB / 亮度直方图"), gfx.Rect{X: x, Y: y, W: w, H: 20}, 12, 600, th.Palette.Accent, gfx.AlignLeading, gfx.VAlignCenter, false)
		y += 24
		v.drawHistogramCardCached(c, th, gfx.Rect{X: x, Y: y, W: w, H: 96}, v.showClipBlinkies)
		y += 108
	}

	drawSection(i18n.Tr("拍摄信息 / EXIF"), exifItems, exifH)

	// AI Generation Prompt (SD WebUI / ComfyUI / NovelAI)
	v.copyPromptBt.Bounds = gfx.Rect{}
	if v.curMeta.GenPrompt != "" {
		drawTxt(c, th, i18n.Tr("AI 生成提示词"), gfx.Rect{X: x, Y: y, W: w - 98, H: 26}, 12, 600, th.Palette.Accent, gfx.AlignLeading, gfx.VAlignCenter, false)
		v.copyPromptBt.Bounds = gfx.Rect{X: x + w - 94, Y: y, W: 94, H: 26}
		if v.copyPromptBt.Draw(c, th, now) {
			keep = true
		}
		y += 32
		promptStyle := gfx.TextStyle{Family: th.FontSans, Size: 11.5, Wrap: true, Align: gfx.AlignLeading, VAlign: gfx.VAlignNear}
		boxH := max(54, v.infoCache.promptH+16)
		box := gfx.Rect{X: x, Y: y, W: w, H: boxH}
		c.DrawFluentSurface(box, theme.RadiusCard, th.Palette.Control, th.Palette.Stroke, th.Palette.Bevel, th.Dark)
		c.DrawText(v.curMeta.GenPrompt, box.Inset(9, 8), promptStyle, th.Palette.Ink2)
		y += boxH + 14
	}

	contentH := (y - contentStartY) + 16
	v.infoScroll.SetBounds(contentH, bodyR.H)
	if thumb, ok := v.infoScroll.ThumbRect(bodyR); ok {
		op, _ := v.infoScroll.BarState()
		c.FillRoundedRect(thumb, thumb.W*0.5, th.Palette.ScrollThumb.MulAlpha(op))
	}
	return keep
}

func (v *Window) drawStatusBar(c *gfx.Canvas, th *theme.Theme) {
	sr := v.statusRect()
	if sr.Empty() {
		return
	}
	c.FillRect(sr, th.Palette.Layer)
	c.Line(sr.X, sr.Y, sr.Right(), sr.Y, th.Palette.Stroke, 1, false)

	var parts []string
	_, idx, total, ok := v.col.Current()
	if ok {
		parts = append(parts, fmt.Sprintf("%d/%d", idx+1, total))
	}
	rw, rh := v.imgSurf.RawSize()
	if rw > 0 && rh > 0 {
		dw, dh := v.xform.DisplaySize(rw, rh)
		parts = append(parts, fmt.Sprintf("%d×%d", dw, dh))
		parts = append(parts, fmt.Sprintf("%.0f%%", v.camera.Zoom*100))
	}
	if v.curMeta.Format != "" {
		f := v.curMeta.Format
		if v.curMeta.IsPreview {
			f += " Preview"
		}
		if len(v.curMeta.ICCProfile) > 0 {
			f += " ICC"
		}
		if v.imgSurf.IsTiled() {
			f += " Tiled"
		}
		parts = append(parts, f)
	}
	if v.curMeta.FileSize > 0 {
		parts = append(parts, formatFileSize(v.curMeta.FileSize))
	}
	if v.xform.Channel != imgview.ChannelRGBA {
		parts = append(parts, "["+v.xform.Channel.Label()+"]")
	}
	if v.winOpacityPct > 0 && v.winOpacityPct < 100 {
		parts = append(parts, fmt.Sprintf("%d%%", v.winOpacityPct))
	}
	if v.clickThrough {
		parts = append(parts, i18n.Tr("[穿透]"))
	}

	// Clickable Zoom+Pan Lock toggle badge at far left of status bar
	locked := v.camera.Mode == imgview.ZoomLock && v.camera.LockPan
	v.statusLockRect = gfx.Rect{X: 6, Y: sr.Y + 3, W: 22, H: sr.H - 6}
	lockCol := th.Palette.Ink3
	if locked {
		c.FillRoundedRect(v.statusLockRect, 4, th.Palette.Accent.WithAlpha(0.18))
		lockCol = th.Palette.Accent
	} else if v.statusLockRect.Contains(v.hoverX, v.hoverY) {
		c.FillRoundedRect(v.statusLockRect, 4, th.Palette.Hover)
	}
	lockIcon := icons.Unlock
	if locked {
		lockIcon = icons.Lock
	}
	icons.Draw(c, lockIcon, v.statusLockRect.Inset(4, 3), lockCol)

	left := strings.Join(parts, "  ·  ")
	v.statusInfoRect = gfx.Rect{X: 32, Y: sr.Y, W: min(sr.W*0.62, max(150, float32(len([]rune(left)))*7.6+20)), H: sr.H}
	drawTxt(c, th, left, gfx.Rect{X: 34, Y: sr.Y, W: sr.W * 0.62, H: sr.H}, 11.5, 400, th.Palette.Ink2, gfx.AlignLeading, gfx.VAlignCenter, false)
	if v.hoverInfo != "" {
		drawTxt(c, th, v.hoverInfo, gfx.Rect{X: sr.W * 0.65, Y: sr.Y, W: sr.W*0.35 - 12, H: sr.H}, 11.5, 500, th.Palette.Ink, gfx.AlignTrailing, gfx.VAlignCenter, false)
	}
}

func (v *Window) drawRenameModal(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	w, h := c.Width(), c.Height()
	c.FillRect(gfx.Rect{W: w, H: h}, th.Palette.Scrim)
	cw, ch := min(float32(420), w-40), float32(152)
	v.renameCardR = gfx.Rect{X: (w - cw) * 0.5, Y: (h - ch) * 0.5, W: cw, H: ch}
	c.DrawFluentSurface(v.renameCardR, 10, th.Palette.Flyout, th.Palette.StrokeStrong, th.Palette.Bevel, th.Dark)
	drawTxt(c, th, i18n.Tr("重命名文件"), gfx.Rect{X: v.renameCardR.X + 18, Y: v.renameCardR.Y + 14, W: cw - 36, H: 24}, 14, 600, th.Palette.Ink, gfx.AlignLeading, gfx.VAlignCenter, false)

	edR := gfx.Rect{X: v.renameCardR.X + 18, Y: v.renameCardR.Y + 48, W: cw - 36, H: 34}
	v.renameEd.SetBounds(edR)
	keep := v.renameEd.Draw(c, th, now)

	v.renameCancel.Bounds = gfx.Rect{X: v.renameCardR.Right() - 18 - 84, Y: v.renameCardR.Bottom() - 44, W: 84, H: 30}
	v.renameOkBt.Bounds = gfx.Rect{X: v.renameCancel.Bounds.X - 8 - 84, Y: v.renameCardR.Bottom() - 44, W: 84, H: 30}
	if v.renameOkBt.Draw(c, th, now) {
		keep = true
	}
	if v.renameCancel.Draw(c, th, now) {
		keep = true
	}
	return keep
}

// ---------- Events & Input Handling ----------

func (v *Window) onHitTest(xDIP, yDIP float32) host.HitResult {
	if v.renameActive || v.confirmDlg.Active() {
		return host.HitClient
	}
	if v.chromeVisible() {
		if hr := v.tb.HitTest(xDIP, yDIP); hr != host.HitClient {
			return hr
		}
	}
	return host.HitClient
}

func (v *Window) onEvent(ev host.Event) {
	th := theme.Current()

	// Modal Confirm Dialog takes priority
	if v.confirmDlg.Active() {
		if consumed, dirty := v.confirmDlg.HandleEvent(v.win, ev, th); consumed || dirty {
			v.win.Invalidate()
			if consumed {
				return
			}
		}
	}

	// Quick Triage Modal takes priority
	if v.triageActive {
		if v.handleTriageEvent(ev) {
			return
		}
	}

	// Inline F2 Rename Modal takes priority
	if v.renameActive {
		if ev.Kind == host.EventKeyDown && ev.VK == bind.VKEscape {
			v.cancelRename()
			return
		}
		if ev.Kind == host.EventMouseDown && !v.renameCardR.Empty() && !v.renameCardR.Contains(ev.X, ev.Y) {
			v.cancelRename()
			return
		}
		if c, dirty := v.renameOkBt.HandleEvent(v.win, ev, th); c || dirty {
			v.win.Invalidate()
			if c {
				return
			}
		}
		if c, dirty := v.renameCancel.HandleEvent(v.win, ev, th); c || dirty {
			v.win.Invalidate()
			if c {
				return
			}
		}
		if _, dirty := v.renameEd.HandleEvent(v.win, ev, th); dirty {
			v.win.Invalidate()
		}
		return
	}

	// Window resize -> keep camera fit when in Auto/Fit/Fill modes
	if ev.Kind == host.EventResize {
		if !v.win.Maximized() && !v.win.IsFullscreen() && !v.windowFit && v.cb.OnWindowSizeSave != nil {
			v.cb.OnWindowSizeSave(int(ev.WidthDIP), int(ev.HeightDIP))
		}
		if v.camera.Mode != imgview.ZoomLock {
			v.resetCamera()
		} else {
			v.clampCamera()
		}
		return
	}

	now := time.Now()
	if ev.Kind == host.EventMouseMove {
		v.hoverX, v.hoverY = ev.X, ev.Y
	}
	if ev.Kind == host.EventMouseDown || ev.Kind == host.EventKeyDown || ev.Kind == host.EventMouseWheel || ev.Kind == host.EventMouseLeave {
		v.tip.Dismiss()
	}

	// Titlebar & Toolbar controls
	if v.chromeVisible() {
		if consumed, dirty := v.tb.HandleEvent(v.win, ev, th); consumed || dirty {
			v.win.Invalidate()
			if consumed {
				return
			}
		}
	}
	// Direct OLE Drag-Out handle in toolbar (must intercept BEFORE v.toolBtns swallows left MouseDown!)
	if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft && !v.btnDragOut.Bounds.Empty() && v.btnDragOut.Bounds.Contains(ev.X, ev.Y) {
		v.actionStartDragOut()
		return
	}

	// Dispatch across all toolbar + drawer buttons on MouseMove so stale hover states always clear cleanly.
	tbConsumed := false
	tbDirty := false
	for _, b := range v.toolBtns {
		c, d := b.HandleEvent(v.win, ev, th)
		if c {
			tbConsumed = true
		}
		if d {
			tbDirty = true
		}
	}
	if v.showInfo {
		for _, b := range v.infoButtons() {
			if b.Bounds.Empty() {
				continue
			}
			c, d := b.HandleEvent(v.win, ev, th)
			if c {
				tbConsumed = true
			}
			if d {
				tbDirty = true
			}
		}
	}
	if ev.Kind == host.EventMouseMove {
		v.updateTooltip(ev.X, ev.Y, now)
	}
	if tbDirty {
		v.win.Invalidate()
	}
	if tbConsumed {
		return
	}

	// Right-side Live Adjustments & Histogram Drawer
	if v.showAdjust {
		if c, d := v.handleAdjustPanelEvent(ev, th); c || d {
			if d {
				v.win.Invalidate()
			}
			if c {
				return
			}
		}
	}

	// Active P1 Stage Modes: Grid, Compare, Crop
	if v.gridMode && v.handleGridEvent(ev) {
		return
	}
	if v.compareMode && v.handleCompareEvent(ev) {
		return
	}
	if v.cropMode && v.handleCropEvent(ev) {
		return
	}

	switch ev.Kind {
	case host.EventKeyDown:
		v.handleKeyDown(ev)
	case host.EventKeyUp:
		if bind.NormalizeVK(ev.VK, true) == 'Z' && v.loupeActive {
			v.loupeActive = false
			v.win.Invalidate()
		}
	case host.EventMouseMove:
		v.handleMouseMove(ev)
	case host.EventMouseLeave:
		v.hoverInStage = false
		v.hoverInfo = ""
		v.edgeHot = 0
		v.filmHover = -1
		v.tip.Dismiss()
		v.win.Invalidate()
	case host.EventMouseDown:
		v.handleMouseDown(ev)
	case host.EventMouseUp:
		if ev.Button == host.ButtonLeft && v.animScrubbing {
			v.animScrubbing = false
			v.win.ReleaseCapture()
			if anim := v.imgSurf.Anim(); anim != nil && v.animWasPlaying {
				anim.SetPlaying(true)
			}
			v.win.SetCursor(host.CursorArrow)
			v.win.Invalidate()
		} else if ev.Button == host.ButtonLeft && v.rulerDragging {
			v.rulerDragging = false
			v.win.ReleaseCapture()
			v.win.Invalidate()
		} else if ev.Button == host.ButtonLeft && v.panning {
			v.panning = false
			v.win.ReleaseCapture()
			v.win.SetCursor(host.CursorArrow)
		}
	case host.EventMouseDoubleClick:
		if ev.Button == host.ButtonLeft && v.stageRect().Contains(ev.X, ev.Y) {
			v.handleDoubleClick(ev.X, ev.Y)
		}
	case host.EventMouseWheel:
		v.handleWheel(ev)
	}
}

func (v *Window) matchKey(action string, ev host.Event, fallbackVK uint32, ctrl, shift, alt bool) bool {
	if v.keys != nil && v.keys.Binding(action) != "" {
		return v.keys.Match(action, ev.VK, ev.Mods.Ctrl, ev.Mods.Shift, ev.Mods.Alt)
	}
	return bind.NormalizeVK(ev.VK, true) == fallbackVK && ev.Mods.Ctrl == ctrl && ev.Mods.Shift == shift && ev.Mods.Alt == alt
}

func (v *Window) handleKeyDown(ev host.Event) {
	switch {
	case v.matchKey("viewer.prev", ev, bind.VKLeft, false, false, false) || v.matchKey("viewer.prev_page", ev, bind.VKPageUp, false, false, false):
		v.navigate(-1)
	case v.matchKey("viewer.next", ev, bind.VKRight, false, false, false) || v.matchKey("viewer.next_page", ev, bind.VKPageDown, false, false, false):
		v.navigate(+1)
	case v.matchKey("viewer.first", ev, bind.VKHome, false, false, false):
		v.jumpFirst()
	case v.matchKey("viewer.last", ev, bind.VKEnd, false, false, false):
		v.jumpLast()
	case v.matchKey("viewer.zoom_in", ev, bind.VKOEMPlus, false, false, false) || (ev.Mods.Ctrl && bind.NormalizeVK(ev.VK, true) == bind.VKOEMPlus):
		v.zoomStepCenter(+1)
	case v.matchKey("viewer.zoom_out", ev, bind.VKOEMMinus, false, false, false) || (ev.Mods.Ctrl && bind.NormalizeVK(ev.VK, true) == bind.VKOEMMinus):
		v.zoomStepCenter(-1)
	case v.matchKey("viewer.zoom_fit", ev, '0', false, false, false) || (ev.Mods.Ctrl && bind.NormalizeVK(ev.VK, true) == '0'):
		v.resetCamera()
		v.win.Invalidate()
	case ev.Mods.Ctrl && !ev.Mods.Shift && !ev.Mods.Alt && bind.NormalizeVK(ev.VK, true) >= '1' && bind.NormalizeVK(ev.VK, true) <= '4':
		slot := int(bind.NormalizeVK(ev.VK, true) - '1')
		if slot < len(v.cachedEditors()) {
			v.actionOpenInExternalEditor(slot)
		} else if slot == 0 {
			v.toggleActualSize()
		}
	case v.matchKey("viewer.zoom_actual", ev, '1', false, false, false):
		v.toggleActualSize()
	case v.matchKey("viewer.rotate_cw", ev, 'R', false, false, false):
		v.rotate(+1)
	case v.matchKey("viewer.rotate_ccw", ev, 'R', false, true, false):
		v.rotate(-1)
	case v.matchKey("viewer.flip_h", ev, 'H', false, false, false):
		v.flipH()
	case v.matchKey("viewer.flip_v", ev, 'V', false, false, false):
		v.flipV()
	case v.matchKey("viewer.checker", ev, 'B', false, false, false):
		v.cycleChecker()
	case v.matchKey("viewer.invert", ev, 'I', true, false, false):
		v.toggleInvert()
	case v.matchKey("viewer.info", ev, 'I', false, false, false):
		v.toggleInfo()
	case v.matchKey("viewer.filmstrip", ev, 'F', false, false, false):
		v.toggleFilmstrip()
	case v.matchKey("viewer.window_fit", ev, bind.VKF1+8, false, false, false): // F9
		v.toggleWindowFit()
	case v.matchKey("viewer.frameless", ev, bind.VKF1+9, false, false, false): // F10
		v.toggleFrameless()
	case v.matchKey("viewer.fullscreen", ev, bind.VKF1+10, false, false, false): // F11
		v.toggleFullscreen()
	case v.matchKey("viewer.slideshow", ev, bind.VKF1+11, false, false, false): // F12
		v.toggleSlideshow()
	case v.matchKey("viewer.topmost", ev, 'T', true, false, false):
		v.toggleTopMost()
	case v.matchKey("viewer.copy_image", ev, 'C', true, false, false):
		v.actionCopyImage()
	case v.matchKey("viewer.copy_file", ev, 'C', true, true, false):
		v.actionCopyFile(false)
	case v.matchKey("viewer.copy_path", ev, 'C', true, false, true):
		v.actionCopyPath()
	case v.matchKey("viewer.cut_file", ev, 'X', true, false, false):
		v.actionCopyFile(true)
	case v.matchKey("viewer.paste", ev, 'V', true, false, false):
		v.actionPaste()
	case v.matchKey("viewer.open", ev, 'O', true, false, false):
		v.actionOpenFileDialog()
	case v.matchKey("viewer.save", ev, 'S', true, false, false):
		v.actionSave()
	case v.matchKey("viewer.print", ev, 'P', true, false, false):
		v.actionPrint()
	case v.matchKey("viewer.rename", ev, bind.VKF1+1, false, false, false): // F2
		v.startRename()
	case v.matchKey("viewer.properties", ev, bind.VKReturn, false, false, true): // Alt+Enter
		v.actionProperties()
	case v.matchKey("viewer.delete", ev, bind.VKDelete, false, false, false):
		v.actionDelete(false)
	case v.matchKey("viewer.delete_perm", ev, bind.VKDelete, false, true, false):
		v.actionDelete(true)
	case v.matchKey("viewer.pin", ev, 'P', false, false, false):
		v.actionPin()
	case v.matchKey("viewer.ocr", ev, 'O', false, false, false):
		v.actionOCR()
	case v.matchKey("viewer.translate", ev, 'T', false, false, false):
		v.actionTranslate()
	case v.matchKey("viewer.edit", ev, 'E', false, false, false):
		v.actionEdit()
	case v.matchKey("viewer.bbox", ev, 'B', false, true, false):
		v.actionOpenBBox()
	case v.matchKey("viewer.barcode", ev, 'Q', false, false, false):
		v.actionScanBarcode()
	case v.matchKey("viewer.lock_view", ev, 'L', false, false, false):
		v.actionToggleLockView()
	case v.matchKey("viewer.ruler", ev, 'U', false, false, false):
		v.actionToggleRuler()
	case v.matchKey("viewer.click_through", ev, 'T', true, false, true):
		v.actionToggleClickThrough()
	case v.matchKey("viewer.grid", ev, 'G', false, false, false) || (ev.VK == 0x0D && !ev.Mods.Ctrl && !ev.Mods.Shift && !ev.Mods.Alt):
		v.toggleGridMode()
	case v.matchKey("viewer.compare", ev, 'C', false, false, false):
		v.toggleCompareMode()
	case v.matchKey("viewer.crop", ev, 'X', false, false, false):
		v.toggleCropMode()
	case v.matchKey("viewer.adjust", ev, 'A', false, false, false):
		v.toggleAdjustPanel()
	case v.matchKey("viewer.triage", ev, 'M', false, false, false):
		v.openTriageModal()
	case v.matchKey("viewer.undo", ev, 'Z', true, false, false):
		v.actionUndo()
	case ev.Mods.Alt && !ev.Mods.Ctrl && bind.NormalizeVK(ev.VK, true) >= '1' && bind.NormalizeVK(ev.VK, true) <= '9':
		v.actionTriageToSlot(int(bind.NormalizeVK(ev.VK, true)-'1'), ev.Mods.Shift)
	case bind.NormalizeVK(ev.VK, true) == 'Z' && !ev.Mods.Ctrl && !ev.Mods.Shift && !ev.Mods.Alt:
		if !v.loupeActive {
			v.loupeActive = true
			v.win.Invalidate()
		}
	case v.matchKey("viewer.copy_color", ev, 'K', false, false, false):
		if v.hoverHex != "" {
			winclip.SetTextAsync(v.hoverHex, winclip.WriteOptions{}, nil)
			v.toast(i18n.Tr("已复制颜色：") + v.hoverHex)
		}
	case ev.VK == bind.VKSpace:
		if anim := v.imgSurf.Anim(); anim != nil {
			anim.TogglePlay()
			v.win.Invalidate()
		} else if v.slideshow {
			v.toggleSlideshow()
		}
	case ev.VK == bind.VKOEMComma: // , prev frame/page
		if anim := v.imgSurf.Anim(); anim != nil {
			anim.Step(-1)
			v.win.Invalidate()
		} else if v.curMeta.Kind == imgcodec.MediaMultiPage {
			v.loadPage(v.curPageIdx - 1)
		}
	case ev.VK == bind.VKOEMPeriod: // . next frame/page
		if anim := v.imgSurf.Anim(); anim != nil {
			anim.Step(+1)
			v.win.Invalidate()
		} else if v.curMeta.Kind == imgcodec.MediaMultiPage {
			v.loadPage(v.curPageIdx + 1)
		}
	case ev.VK == 'S' && !ev.Mods.Ctrl && !ev.Mods.Shift && !ev.Mods.Alt:
		if anim := v.imgSurf.Anim(); anim != nil {
			sp := anim.CycleSpeed()
			v.toast(i18n.Trf("播放倍速：%.2gx", sp))
			v.win.Invalidate()
		}
	case ev.VK == bind.VKEscape:
		if v.rulerMode {
			v.actionToggleRuler()
		} else if v.slideshow {
			v.toggleSlideshow()
		} else if v.win.IsFullscreen() {
			v.toggleFullscreen()
		} else if v.frameless {
			v.toggleFrameless()
		} else {
			v.win.Close()
		}
	}
}

func (v *Window) handleMouseMove(ev host.Event) {
	v.hoverX, v.hoverY = ev.X, ev.Y
	st := v.stageRect()
	v.hoverInStage = st.Contains(ev.X, ev.Y)

	if v.animScrubbing {
		if anim := v.imgSurf.Anim(); anim != nil {
			total := max(1, anim.FrameCount())
			target := v.animFrameFromX(ev.X, total)
			if target != v.animScrubIdx {
				v.animScrubIdx = target
				anim.Seek(target)
			}
			v.win.SetCursor(host.CursorHand)
			v.win.Invalidate()
		}
		return
	}

	if v.rulerDragging {
		rw, rh := v.imgSurf.RawSize()
		if rw > 0 && rh > 0 {
			dw, dh := v.xform.DisplaySize(rw, rh)
			ix, iy, _ := v.camera.ScreenToImage(ev.X, ev.Y, st, float32(dw), float32(dh), float32(v.win.DPI()))
			v.rulerX1, v.rulerY1 = ix, iy
			v.rulerHasLine = true
			v.win.Invalidate()
		}
		return
	}

	if v.panning {
		v.markInteracting()
		v.camera.PanX = v.panBaseX + (ev.X - v.panStartX)
		v.camera.PanY = v.panBaseY + (ev.Y - v.panStartY)
		v.clampCamera()
		v.win.Invalidate()
		return
	}

	v.animTrackHover = !v.animTrackRect.Empty() && v.animTrackRect.Contains(ev.X, ev.Y)

	// Edge nav & media pill hover check
	hot := 0
	inMediaBtn := v.animTrackHover ||
		(!v.animPrevRect.Empty() && v.animPrevRect.Contains(ev.X, ev.Y)) ||
		(!v.animPlayRect.Empty() && v.animPlayRect.Contains(ev.X, ev.Y)) ||
		(!v.animNextRect.Empty() && v.animNextRect.Contains(ev.X, ev.Y)) ||
		(!v.animSpdRect.Empty() && v.animSpdRect.Contains(ev.X, ev.Y)) ||
		(!v.animCopyRect.Empty() && v.animCopyRect.Contains(ev.X, ev.Y)) ||
		(!v.animExtractRect.Empty() && v.animExtractRect.Contains(ev.X, ev.Y)) ||
		(!v.statusLockRect.Empty() && v.statusLockRect.Contains(ev.X, ev.Y))
	if inMediaBtn {
		v.win.SetCursor(host.CursorHand)
	} else if !v.edgePrevRect.Empty() && v.edgePrevRect.Contains(ev.X, ev.Y) {
		hot = -1
		v.win.SetCursor(host.CursorHand)
	} else if !v.edgeNextRect.Empty() && v.edgeNextRect.Contains(ev.X, ev.Y) {
		hot = 1
		v.win.SetCursor(host.CursorHand)
	} else if !v.statusInfoRect.Empty() && v.statusInfoRect.Contains(ev.X, ev.Y) {
		v.win.SetCursor(host.CursorHand)
	} else {
		v.win.SetCursor(host.CursorArrow)
	}
	v.edgeHot = hot

	// Filmstrip hover
	fr := v.filmstripRect()
	if !fr.Empty() && fr.Contains(ev.X, ev.Y) {
		step := filmThumbW + filmGap
		idx := int((ev.X - fr.X + v.filmScrollX - filmGap) / step)
		if idx >= 0 && idx < v.col.Len() {
			v.filmHover = idx
			v.win.SetCursor(host.CursorHand)
		} else {
			v.filmHover = -1
		}
	} else {
		v.filmHover = -1
	}

	// Pixel coordinate & RGBA color inspector
	v.hoverInfo = ""
	v.hoverHex = ""
	rw, rh := v.imgSurf.RawSize()
	if v.hoverInStage && rw > 0 && rh > 0 {
		dw, dh := v.xform.DisplaySize(rw, rh)
		ix, iy, inside := v.camera.ScreenToImage(ev.X, ev.Y, st, float32(dw), float32(dh), float32(v.win.DPI()))
		if inside {
			px, py := int(ix), int(iy)
			rx, ry := v.xform.InversePixel(px, py, rw, rh)
			var src *imgcodec.DecodedImage
			if anim := v.imgSurf.Anim(); anim != nil {
				src = anim.CurrentDecoded()
			} else {
				src = v.imgSurf.Decoded()
			}
			if src != nil {
				if r, g, b, a, ok := src.PixelAt(rx, ry); ok {
					if a < 255 {
						v.hoverHex = fmt.Sprintf("#%02X%02X%02X%02X", r, g, b, a)
					} else {
						v.hoverHex = fmt.Sprintf("#%02X%02X%02X", r, g, b)
					}
					v.hoverInfo = fmt.Sprintf("(%d, %d)  %s", px, py, v.hoverHex)
				}
			}
		}
	}
	v.win.Invalidate()
}

func (v *Window) handleMouseDown(ev host.Event) {
	// Side mouse XButtons -> Prev / Next image!
	if ev.Button == host.ButtonX1 {
		v.navigate(-1)
		return
	}
	if ev.Button == host.ButtonX2 {
		v.navigate(+1)
		return
	}
	if ev.Button == host.ButtonRight {
		v.showContextMenu()
		return
	}
	if ev.Button == host.ButtonMiddle {
		v.resetCamera()
		v.win.Invalidate()
		return
	}
	if ev.Button != host.ButtonLeft {
		return
	}

	// Check floating edge arrows
	if !v.edgePrevRect.Empty() && v.edgePrevRect.Contains(ev.X, ev.Y) {
		v.navigate(-1)
		return
	}
	if !v.edgeNextRect.Empty() && v.edgeNextRect.Contains(ev.X, ev.Y) {
		v.navigate(+1)
		return
	}

	// Check animation / multi-page control pill
	if anim := v.imgSurf.Anim(); anim != nil {
		if !v.animTrackRect.Empty() && v.animTrackRect.Contains(ev.X, ev.Y) {
			total := max(1, anim.FrameCount())
			target := v.animFrameFromX(ev.X, total)
			v.animScrubbing = true
			v.animWasPlaying = anim.Playing()
			v.animScrubIdx = target
			anim.SetPlaying(false)
			anim.Seek(target)
			v.win.SetCapture()
			v.win.SetCursor(host.CursorHand)
			v.win.Invalidate()
			return
		}
		if v.animPlayRect.Contains(ev.X, ev.Y) {
			anim.TogglePlay()
			v.win.Invalidate()
			return
		}
		if v.animPrevRect.Contains(ev.X, ev.Y) {
			anim.Step(-1)
			v.win.Invalidate()
			return
		}
		if v.animNextRect.Contains(ev.X, ev.Y) {
			anim.Step(+1)
			v.win.Invalidate()
			return
		}
		if v.animSpdRect.Contains(ev.X, ev.Y) {
			anim.CycleSpeed()
			v.win.Invalidate()
			return
		}
		if v.animCopyRect.Contains(ev.X, ev.Y) {
			v.actionCopyCurrentFrame()
			return
		}
		if v.animExtractRect.Contains(ev.X, ev.Y) {
			v.actionExtractAllFrames()
			return
		}
	} else if v.curMeta.Kind == imgcodec.MediaMultiPage && v.curMeta.FrameCount > 1 {
		if v.animPrevRect.Contains(ev.X, ev.Y) {
			v.loadPage(v.curPageIdx - 1)
			return
		}
		if v.animNextRect.Contains(ev.X, ev.Y) {
			v.loadPage(v.curPageIdx + 1)
			return
		}
	}

	// Click Dominant Palette Swatch inside Info Drawer -> copy #RRGGBB
	if v.showInfo {
		for i, pr := range v.paletteRects {
			if i < len(v.paletteColors) && pr.Contains(ev.X, ev.Y) {
				rgb := v.paletteColors[i]
				hex := fmt.Sprintf("#%02X%02X%02X", rgb[0], rgb[1], rgb[2])
				winclip.SetTextAsync(hex, winclip.WriteOptions{}, nil)
				v.toast(i18n.Tr("已复制颜色：") + hex)
				return
			}
		}
	}

	// Click bottom status bar Lock badge -> toggle Lock Zoom + Pan
	if !v.statusLockRect.Empty() && v.statusLockRect.Contains(ev.X, ev.Y) {
		v.actionToggleLockView()
		return
	}

	// Click bottom status bar info summary -> toggle Detailed Image Info Drawer
	if !v.statusInfoRect.Empty() && v.statusInfoRect.Contains(ev.X, ev.Y) {
		v.toggleInfo()
		return
	}

	// Check filmstrip click
	fr := v.filmstripRect()
	if !fr.Empty() && fr.Contains(ev.X, ev.Y) {
		step := filmThumbW + filmGap
		idx := int((ev.X - fr.X + v.filmScrollX - filmGap) / step)
		if idx >= 0 && idx < v.col.Len() {
			if _, ok := v.col.SetIndex(idx); ok {
				v.loadCurrentEntry(true)
			}
		}
		return
	}

	// Stage left-drag: Ctrl+Alt OLE Drag-Out, Ruler measurement, or pan image
	st := v.stageRect()
	if st.Contains(ev.X, ev.Y) {
		if ev.Mods.Ctrl && ev.Mods.Alt {
			v.actionStartDragOut()
			return
		}
		if v.rulerMode {
			rw, rh := v.imgSurf.RawSize()
			if rw > 0 && rh > 0 {
				dw, dh := v.xform.DisplaySize(rw, rh)
				ix, iy, _ := v.camera.ScreenToImage(ev.X, ev.Y, st, float32(dw), float32(dh), float32(v.win.DPI()))
				v.rulerX0, v.rulerY0 = ix, iy
				v.rulerX1, v.rulerY1 = ix, iy
				v.rulerHasLine = true
				v.rulerDragging = true
				v.win.SetCapture()
				v.win.Invalidate()
				return
			}
		}
		v.panning = true
		v.panStartX, v.panStartY = ev.X, ev.Y
		v.panBaseX, v.panBaseY = v.camera.PanX, v.camera.PanY
		v.win.SetCapture()
		v.win.SetCursor(host.CursorSizeAll)
	}
}

func (v *Window) handleDoubleClick(x, y float32) {
	st := v.stageRect()
	dpi := float32(v.win.DPI())
	if math.Abs(float64(v.camera.Zoom-1.0)) < 0.02 {
		v.resetCamera()
	} else {
		v.camera.ZoomAround(1.0, x, y, st.X+st.W*0.5, st.Y+st.H*0.5, dpi)
		v.clampCamera()
	}
	v.win.Invalidate()
}

func (v *Window) handleWheel(ev host.Event) {
	// Ctrl+Shift+Wheel adjusts whole-window hardware opacity (20%..100%)
	if ev.Mods.Ctrl && ev.Mods.Shift && !ev.Horizontal {
		delta := 5
		if ev.WheelDelta < 0 {
			delta = -5
		}
		v.actionAdjustOpacity(delta)
		return
	}
	// Vertical smooth scroll inside the right-side Detailed Image Info Drawer
	if v.showInfo && !v.infoBodyRect.Empty() && v.infoBodyRect.Contains(ev.X, ev.Y) {
		v.infoScroll.OnWheel(ev.WheelDelta, host.WheelScrollLines(), time.Now(), theme.Current().ReducedMotion)
		v.win.Invalidate()
		return
	}
	// Horizontal scroll on filmstrip
	fr := v.filmstripRect()
	if !fr.Empty() && fr.Contains(ev.X, ev.Y) {
		v.filmScrollX -= float32(ev.WheelDelta) * 0.65
		v.win.Invalidate()
		return
	}
	if ev.Horizontal {
		if ev.WheelDelta > 0 {
			v.navigate(+1)
		} else {
			v.navigate(-1)
		}
		return
	}
	navMode := strings.EqualFold(v.settings.WheelAction, "nav")
	if ev.Mods.Ctrl {
		navMode = !navMode
	}
	if navMode {
		if ev.WheelDelta > 0 {
			v.navigate(-1)
		} else {
			v.navigate(+1)
		}
		return
	}
	st := v.stageRect()
	v.markInteracting()
	v.camera.ZoomWheel(ev.WheelDelta, ev.X, ev.Y, st.X+st.W*0.5, st.Y+st.H*0.5, float32(v.win.DPI()))
	v.clampCamera()
	v.win.Invalidate()
}

func (v *Window) onDropFiles(paths []string) {
	if len(paths) > 0 {
		v.LoadFiles(paths)
	}
}

// ---------- Actions, Export, Context Menu & Shell Operations ----------

func (v *Window) currentBakedNRGBA() *image.NRGBA {
	var src *imgcodec.DecodedImage
	if anim := v.imgSurf.Anim(); anim != nil {
		src = anim.CurrentDecoded()
	} else {
		src = v.imgSurf.Decoded()
	}
	if src == nil {
		return nil
	}
	n := src.ToNRGBA()
	if n == nil {
		return nil
	}
	out := imgcodec.BakeTransformNRGBA(n, v.xform.EXIFOrient, v.xform.Rot90, v.xform.FlipH, v.xform.FlipV)
	if !v.xform.Adjust.IsZero() {
		out = v.xform.Adjust.ApplyToNRGBA(out)
	}
	return out
}

func (v *Window) actionCopyImage() {
	if v.imgSurf.Anim() != nil && len(v.curRawBytes) > 0 && winclip.IsGIFBytes(v.curRawBytes) &&
		v.xform.Rot90 == 0 && !v.xform.FlipH && !v.xform.FlipV && v.xform.Channel == imgview.ChannelRGBA && v.xform.Adjust.IsZero() {
		winclip.SetGIFBytesAsync(v.curRawBytes, func(err error) {
			if err == nil {
				v.toast(i18n.Tr("已复制动态 GIF"))
			}
		})
		return
	}
	v.actionCopyCurrentFrame()
}

func (v *Window) actionCopyCurrentFrame() {
	img := v.currentBakedNRGBA()
	if img == nil {
		return
	}
	winclip.SetImageAsync(img, true, func(err error) {
		if err == nil {
			v.toast(i18n.Tr("已复制图像"))
		} else {
			v.toast(i18n.Tr("复制失败：") + err.Error())
		}
	})
}

func (v *Window) actionCopyFile(cut bool) {
	if v.curEntry.Path == "" {
		v.actionCopyImage()
		return
	}
	p := v.curEntry.Path
	go func() {
		err := CopyOrCutFilesToClipboard([]string{p}, cut)
		host.Post(func() {
			if err != nil {
				v.toast(i18n.Tr("操作失败：") + err.Error())
				return
			}
			if cut {
				v.toast(i18n.Tr("已剪切文件"))
			} else {
				v.toast(i18n.Tr("已复制文件"))
			}
		})
	}()
}

func (v *Window) actionCopyPath() {
	if v.curEntry.Path == "" {
		return
	}
	winclip.SetTextAsync(v.curEntry.Path, winclip.WriteOptions{}, func(err error) {
		if err == nil {
			v.toast(i18n.Tr("已复制文件路径"))
		}
	})
}

func (v *Window) copyGenPrompt() {
	if v.curMeta.GenPrompt == "" {
		return
	}
	winclip.SetTextAsync(v.curMeta.GenPrompt, winclip.WriteOptions{}, func(err error) {
		if err == nil {
			v.toast(i18n.Tr("已复制提示词"))
		}
	})
}

func (v *Window) actionPaste() {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		rc, err := winclip.ReadRich(ctx)
		host.Post(func() {
			if v.closed || err != nil {
				return
			}
			if len(rc.Files) > 0 {
				v.LoadFiles(rc.Files)
				return
			}
			if len(rc.GIF) > 0 {
				gifBytes := append([]byte(nil), rc.GIF...)
				v.LoadMemoryGallery([]imglist.Entry{{
					Key:     "clip:gif",
					Title:   i18n.Tr("剪贴板动图"),
					LoadRaw: func() ([]byte, error) { return gifBytes, nil },
				}}, 0)
				return
			}
			if rc.Image != nil {
				v.LoadMemoryImage(imgcodec.FromNRGBA(rc.Image), i18n.Tr("剪贴板图片"))
				return
			}
			txt := strings.Trim(strings.TrimSpace(rc.Text), `"`)
			if txt != "" {
				if _, stErr := os.Stat(txt); stErr == nil {
					v.LoadFiles([]string{txt})
				}
			}
		})
	}()
}

func (v *Window) actionOpenFileDialog() {
	go func() {
		p, ok, _ := save.ShowOpenFileDialog(
			v.col.Dir(),
			i18n.Tr("打开图片"),
			i18n.Tr("图片文件"),
			"*.png;*.jpg;*.jpeg;*.webp;*.gif;*.bmp;*.tif;*.tiff;*.ico;*.svg;*.svgz;*.avif;*.heic;*.heif;*.jxl;*.psd;*.qoi;*.dds;*.tga;*.cr2;*.cr3;*.nef;*.arw;*.dng",
		)
		if !ok || p == "" {
			return
		}
		host.Post(func() {
			if !v.closed {
				v.LoadFiles([]string{p})
			}
		})
	}()
}

func (v *Window) actionSave() {
	img := v.currentBakedNRGBA()
	if img == nil {
		return
	}
	if v.cb.OnSaveSource != nil {
		src := save.ExportSource{
			Image:      img,
			SourcePath: v.curEntry.Path,
			SourceSize: v.curMeta.FileSize,
			ICCProfile: v.curMeta.ICCProfile,
			InitialDir: v.col.Dir(),
			Meta: save.Meta{
				Now:    time.Now(),
				Width:  img.Bounds().Dx(),
				Height: img.Bounds().Dy(),
			},
		}
		if src.SourceSize <= 0 && v.curEntry.Size > 0 {
			src.SourceSize = v.curEntry.Size
		}
		// Pass raw source bytes ONLY when image pixels are completely unedited (enables zero-decode oxipng fast path).
		if v.curEntry.Path != "" && v.xform.Rot90 == 0 && !v.xform.FlipH && !v.xform.FlipV &&
			v.xform.Channel == imgview.ChannelRGBA && v.xform.Adjust.IsZero() &&
			v.xform.EXIFOrient == 1 && v.imgSurf.Anim() == nil && src.SourceSize > 0 && src.SourceSize <= 32<<20 {
			if raw, err := os.ReadFile(v.curEntry.Path); err == nil {
				src.SourceBytes = raw
			}
		}
		v.cb.OnSaveSource(src)
		return
	}
	if v.cb.OnSave != nil {
		v.cb.OnSave(img)
		return
	}
	initDir := v.col.Dir()
	initTitle := v.curEntry.Title
	go func() {
		if p, ok, _ := save.ShowClassicSaveDialog(initDir, initTitle); ok && p != "" {
			fmtOut := save.FormatFromExt(filepath.Ext(p))
			if _, err := save.WriteImage(p, img, fmtOut, save.EncodeOptions{Quality: 92}, save.ConflictOverwrite); err != nil {
				v.toast(i18n.Tr("保存失败：") + err.Error())
			} else {
				v.toast(i18n.Tr("已保存：") + filepath.Base(p))
			}
		}
	}()
}

func (v *Window) actionPrint() {
	img := v.currentBakedNRGBA()
	if img == nil {
		return
	}
	go func() {
		if err := save.PrintImage(img); err != nil {
			v.toast(i18n.Tr("打印失败：") + err.Error())
		}
	}()
}

func (v *Window) actionProperties() {
	if v.curEntry.Path == "" {
		return
	}
	_ = ShowFileProperties(v.win.HWND(), v.curEntry.Path)
}

func (v *Window) actionReveal() {
	if v.curEntry.Path == "" {
		return
	}
	go save.RevealInExplorer(v.curEntry.Path)
}

func (v *Window) actionWallpaper() {
	if v.curEntry.Path == "" {
		return
	}
	p := v.curEntry.Path
	go func() {
		if err := SetDesktopWallpaper(p); err != nil {
			v.toast(i18n.Tr("设置壁纸失败：") + err.Error())
		} else {
			v.toast(i18n.Tr("已设为桌面壁纸"))
		}
	}()
}

func (v *Window) actionDelete(permanent bool) {
	if v.curEntry.Path == "" {
		return
	}
	p := v.curEntry.Path
	key := v.curEntry.Key
	doDel := func() {
		v.preloader.Invalidate(key)
		v.thumbs.Invalidate(key)
		if !v.beginUndoOp() {
			return
		}
		go func() {
			defer v.endUndoOp()
			var err error
			var bakPath string
			if permanent {
				err = os.Remove(p)
			} else {
				bakPath = v.backupForRecycleDelete(p)
				err = RecycleFile(p)
			}
			host.Post(func() {
				if v.closed {
					return
				}
				if err != nil {
					if bakPath != "" {
						_ = os.Remove(bakPath)
					}
					v.toast(i18n.Tr("删除失败：") + err.Error())
					return
				}
				if permanent {
					v.toast(i18n.Tr("已永久删除：") + filepath.Base(p))
				} else {
					if bakPath != "" {
						v.pushUndo(viewerUndoEntry{kind: undoDelete, origPath: p, backupPath: bakPath})
					}
					v.toast(i18n.Tr("已移至回收站 (Ctrl+Z 可撤销)：") + filepath.Base(p))
				}
				v.col.RemoveByPath(p)
				v.loadCurrentEntry(true)
			})
		}()
	}
	if permanent {
		v.confirmDlg.Open(
			i18n.Tr("永久删除文件"),
			i18n.Trf("确定永久删除「%s」？此操作不可撤销。", filepath.Base(p)),
			i18n.Tr("永久删除"),
			i18n.Tr("取消"),
			true,
			doDel,
			theme.Current(),
		)
		v.win.Invalidate()
		return
	}
	doDel()
}

func (v *Window) startRename() {
	if v.curEntry.Path == "" {
		v.toast(i18n.Tr("仅支持重命名本地文件，请先另存为 (Ctrl+S)"))
		return
	}
	base := filepath.Base(v.curEntry.Path)
	ext := filepath.Ext(base)
	stemLen := len([]rune(strings.TrimSuffix(base, ext)))
	v.renameActive = true
	v.tip.Dismiss()
	v.renameEd.SetText(base)
	if stemLen > 0 {
		v.renameEd.SelectRange(0, stemLen)
	} else {
		v.renameEd.SelectAll()
	}
	v.renameEd.Focus(v.win, true, theme.Current().ReducedMotion)
	v.win.Invalidate()
}

func (v *Window) cancelRename() {
	v.renameActive = false
	v.renameEd.Focus(v.win, false, theme.Current().ReducedMotion)
	v.win.Invalidate()
}

func resolveRenameTarget(oldPath, input string) (newPath, finalName string, errMsg string) {
	newName := strings.TrimSpace(input)
	if newName == "" {
		return "", "", ""
	}
	if newName == "." || newName == ".." || strings.ContainsAny(newName, `/\:*?"<>|`) {
		return "", "", i18n.Tr("文件名包含非法字符")
	}
	// Preserve original extension if user only typed a bare stem without extension.
	if filepath.Ext(newName) == "" {
		if oldExt := filepath.Ext(oldPath); oldExt != "" {
			newName += oldExt
		}
	}
	return filepath.Join(filepath.Dir(oldPath), newName), newName, ""
}

func (v *Window) commitRename() {
	rawInput := v.renameEd.Text()
	v.cancelRename()
	if v.curEntry.Path == "" {
		return
	}
	oldPath := v.curEntry.Path
	newPath, newName, errMsg := resolveRenameTarget(oldPath, rawInput)
	if errMsg != "" {
		v.toast(errMsg)
		return
	}
	if newPath == "" || oldPath == newPath {
		return
	}
	// Reject overwriting a different existing file, while still allowing case-only renames on Windows NTFS.
	if !strings.EqualFold(oldPath, newPath) {
		if _, statErr := os.Stat(newPath); statErr == nil {
			v.toast(i18n.Tr("目标文件名已存在"))
			return
		}
	}
	if err := os.Rename(oldPath, newPath); err != nil {
		v.toast(i18n.Tr("重命名失败：") + err.Error())
		return
	}
	v.preloader.Invalidate(v.curEntry.Key)
	v.thumbs.Invalidate(v.curEntry.Key)
	v.pushUndo(viewerUndoEntry{kind: undoRename, origPath: oldPath, newPath: newPath})
	v.col.RenameAt(v.col.Index(), newPath)
	v.curEntry, _, _, _ = v.col.Current()
	v.updateWindowTitle()
	v.toast(i18n.Tr("已重命名为：") + newName)
	v.win.Invalidate()
}

func (v *Window) actionPin() {
	if v.imgSurf.Anim() != nil && len(v.curRawBytes) > 0 && winclip.IsGIFBytes(v.curRawBytes) && v.cb.OnPinGIF != nil &&
		v.xform.Rot90 == 0 && !v.xform.FlipH && !v.xform.FlipV && v.xform.Channel == imgview.ChannelRGBA && v.xform.Adjust.IsZero() {
		v.cb.OnPinGIF(v.curRawBytes, v.curEntry.Title)
		return
	}
	if img := v.currentBakedNRGBA(); img != nil && v.cb.OnPin != nil {
		v.cb.OnPin(img)
	}
}

func (v *Window) actionOCR() {
	if img := v.currentBakedNRGBA(); img != nil && v.cb.OnOCR != nil {
		v.cb.OnOCR(img)
	}
}

func (v *Window) actionTranslate() {
	if img := v.currentBakedNRGBA(); img != nil && v.cb.OnTranslate != nil {
		v.cb.OnTranslate(img)
	}
}

func (v *Window) actionEdit() {
	if img := v.currentBakedNRGBA(); img != nil && v.cb.OnEdit != nil {
		v.cb.OnEdit(img)
	}
}

func (v *Window) actionOpenBench() {
	if img := v.currentBakedNRGBA(); img != nil && v.cb.OnOpenBench != nil {
		v.cb.OnOpenBench(img, v.curEntry.Title)
	}
}

func (v *Window) actionOpenBBox() {
	if img := v.currentBakedNRGBA(); img != nil && v.cb.OnOpenBBox != nil {
		v.cb.OnOpenBBox(img, v.curEntry.Title)
	}
}

func (v *Window) showContextMenu() {
	hasDisk := v.curEntry.Path != ""
	hasImg := v.imgSurf.Decoded() != nil || v.imgSurf.Anim() != nil

	sortSub := []widget.MenuItem{
		{Text: i18n.Tr("名称（自然排序）"), OnClick: func() { v.col.SetSort(imglist.SortName, false); v.win.Invalidate() }},
		{Text: i18n.Tr("修改时间（最新优先）"), OnClick: func() { v.col.SetSort(imglist.SortDateModified, true); v.win.Invalidate() }},
		{Text: i18n.Tr("文件大小（从大到小）"), OnClick: func() { v.col.SetSort(imglist.SortSize, true); v.win.Invalidate() }},
		{Text: i18n.Tr("扩展名"), OnClick: func() { v.col.SetSort(imglist.SortExtension, false); v.win.Invalidate() }},
		{Text: i18n.Tr("随机乱序"), OnClick: func() { v.col.SetSort(imglist.SortRandom, false); v.win.Invalidate() }},
	}

	modeSub := []widget.MenuItem{
		{Text: i18n.Tr("缩略图网格视图"), Shortcut: "G", Checked: v.gridMode, OnClick: func() { v.toggleGridMode() }},
		{Text: i18n.Tr("多图同步对比"), Shortcut: "C", Checked: v.compareMode, OnClick: func() { v.toggleCompareMode() }},
		{Text: i18n.Tr("即时裁切"), Shortcut: "X", Checked: v.cropMode, OnClick: func() { v.toggleCropMode() }},
		{Text: i18n.Tr("直方图与实时调色"), Shortcut: "A", Checked: v.showAdjust, OnClick: func() { v.toggleAdjustPanel() }},
		{Separator: true},
		{Text: i18n.Tr("锁定缩放与位置"), Shortcut: "L", Checked: v.camera.Mode == imgview.ZoomLock && v.camera.LockPan, OnClick: func() { v.actionToggleLockView() }},
		{Text: i18n.Tr("像素测量标尺"), Shortcut: "U", Checked: v.rulerMode, OnClick: func() { v.actionToggleRuler() }},
		{Text: i18n.Tr("像素网格 (≥800%)"), Checked: v.showPixelGrid, OnClick: func() { v.showPixelGrid = !v.showPixelGrid; v.win.Invalidate() }},
		{Text: i18n.Tr("窗口贴合图片"), Shortcut: "F9", Checked: v.windowFit, OnClick: func() { v.toggleWindowFit() }},
		{Text: i18n.Tr("无边框模式"), Shortcut: "F10", Checked: v.frameless, OnClick: func() { v.toggleFrameless() }},
		{Text: i18n.Tr("全屏模式"), Shortcut: "F11", Checked: v.win.IsFullscreen(), OnClick: func() { v.toggleFullscreen() }},
		{Text: i18n.Tr("幻灯片播放"), Shortcut: "F12", Checked: v.slideshow, OnClick: func() { v.toggleSlideshow() }},
		{Text: i18n.Tr("窗口置顶"), Shortcut: "Ctrl+T", Checked: v.topMost, OnClick: func() { v.toggleTopMost() }},
		{Text: i18n.Tr("鼠标穿透模式"), Shortcut: "Ctrl+Alt+T", Checked: v.clickThrough, OnClick: func() { v.actionToggleClickThrough() }},
		{Separator: true},
		{Text: i18n.Tr("显示工具栏"), Checked: v.showToolbar, OnClick: func() { v.showToolbar = !v.showToolbar; v.clampCamera(); v.win.Invalidate() }},
		{Text: i18n.Tr("显示胶片缩略图"), Shortcut: "F", Checked: v.showFilmstrip, OnClick: func() { v.toggleFilmstrip() }},
		{Text: i18n.Tr("显示图像信息 / EXIF"), Shortcut: "I", Checked: v.showInfo, OnClick: func() { v.toggleInfo() }},
	}

	setChan := func(ch imgview.ChannelMode) func() {
		return func() {
			v.xform.Channel = ch
			v.btnChannel.Text = ch.Label()
			v.win.Invalidate()
		}
	}
	channelSub := []widget.MenuItem{
		{Text: "RGBA", Checked: v.xform.Channel == imgview.ChannelRGBA, OnClick: setChan(imgview.ChannelRGBA)},
		{Text: i18n.Tr("红通道 (R)"), Checked: v.xform.Channel == imgview.ChannelR, OnClick: setChan(imgview.ChannelR)},
		{Text: i18n.Tr("绿通道 (G)"), Checked: v.xform.Channel == imgview.ChannelG, OnClick: setChan(imgview.ChannelG)},
		{Text: i18n.Tr("蓝通道 (B)"), Checked: v.xform.Channel == imgview.ChannelB, OnClick: setChan(imgview.ChannelB)},
		{Text: i18n.Tr("透明通道 (A)"), Checked: v.xform.Channel == imgview.ChannelA, OnClick: setChan(imgview.ChannelA)},
		{Text: i18n.Tr("灰度"), Checked: v.xform.Channel == imgview.ChannelGrayscale, OnClick: setChan(imgview.ChannelGrayscale)},
		{Text: i18n.Tr("反相"), Shortcut: "Ctrl+I", Checked: v.xform.Channel == imgview.ChannelInvert, OnClick: setChan(imgview.ChannelInvert)},
		{Separator: true},
		{Text: i18n.Tr("红色盲模拟 (Protanopia)"), Checked: v.xform.Channel == imgview.ChannelProtanopia, OnClick: setChan(imgview.ChannelProtanopia)},
		{Text: i18n.Tr("绿色盲模拟 (Deuteranopia)"), Checked: v.xform.Channel == imgview.ChannelDeuteranopia, OnClick: setChan(imgview.ChannelDeuteranopia)},
		{Text: i18n.Tr("蓝色盲模拟 (Tritanopia)"), Checked: v.xform.Channel == imgview.ChannelTritanopia, OnClick: setChan(imgview.ChannelTritanopia)},
	}

	advCopySub := []widget.MenuItem{
		{Text: i18n.Tr("复制为 DataURL"), Disabled: !hasImg, OnClick: func() { v.actionCopyEncoded("dataurl") }},
		{Text: i18n.Tr("复制为 Base64"), Disabled: !hasImg, OnClick: func() { v.actionCopyEncoded("base64") }},
		{Text: i18n.Tr("复制为 Markdown"), Disabled: !hasImg, OnClick: func() { v.actionCopyEncoded("markdown") }},
	}

	var openWithSub []widget.MenuItem
	for i, ed := range v.cachedEditors() {
		slot := i
		sc := ""
		if i < 4 {
			sc = fmt.Sprintf("Ctrl+%d", i+1)
		}
		openWithSub = append(openWithSub, widget.MenuItem{
			Text: ed.Name, Shortcut: sc, OnClick: func() { v.actionOpenInExternalEditor(slot) },
		})
	}
	if hasDisk {
		if len(openWithSub) > 0 {
			openWithSub = append(openWithSub, widget.MenuItem{Separator: true})
		}
		pSnap := v.curEntry.Path
		openWithSub = append(openWithSub, widget.MenuItem{
			Text: i18n.Tr("选择其他程序…"), OnClick: func() { go OpenWithSystemDialog(pSnap) },
		})
	}

	wallpaperSub := []widget.MenuItem{
		{Text: i18n.Tr("填充 (Fill)"), OnClick: func() { v.actionWallpaperPos(WallpaperFill, i18n.Tr("填充")) }},
		{Text: i18n.Tr("适应 (Fit)"), OnClick: func() { v.actionWallpaperPos(WallpaperFit, i18n.Tr("适应")) }},
		{Text: i18n.Tr("拉伸 (Stretch)"), OnClick: func() { v.actionWallpaperPos(WallpaperStretch, i18n.Tr("拉伸")) }},
		{Text: i18n.Tr("平铺 (Tile)"), OnClick: func() { v.actionWallpaperPos(WallpaperTile, i18n.Tr("平铺")) }},
		{Text: i18n.Tr("居中 (Center)"), OnClick: func() { v.actionWallpaperPos(WallpaperCenter, i18n.Tr("居中")) }},
		{Text: i18n.Tr("多屏跨区 (Span)"), OnClick: func() { v.actionWallpaperPos(WallpaperSpan, i18n.Tr("多屏跨区")) }},
	}

	items := []widget.MenuItem{
		{Text: i18n.Tr("复制图像"), Shortcut: "Ctrl+C", Icon: icons.Copy, Disabled: !hasImg, OnClick: func() { v.actionCopyImage() }},
		{Text: i18n.Tr("高级复制"), Disabled: !hasImg, Submenu: advCopySub},
		{Text: i18n.Tr("复制文件"), Shortcut: "Ctrl+Shift+C", Disabled: !hasDisk, OnClick: func() { v.actionCopyFile(false) }},
		{Text: i18n.Tr("复制文件路径"), Shortcut: "Ctrl+Alt+C", Disabled: !hasDisk, OnClick: func() { v.actionCopyPath() }},
		{Text: i18n.Tr("剪切文件"), Shortcut: "Ctrl+X", Disabled: !hasDisk, OnClick: func() { v.actionCopyFile(true) }},
		{Text: i18n.Tr("粘贴"), Shortcut: "Ctrl+V", OnClick: func() { v.actionPaste() }},
		{Separator: true},
		{Text: i18n.Tr("贴图到屏幕"), Shortcut: "P", Icon: icons.Pin, Disabled: !hasImg, OnClick: func() { v.actionPin() }},
		{Text: i18n.Tr("识别文字 (OCR)"), Shortcut: "O", Icon: icons.OCR, Disabled: !hasImg, OnClick: func() { v.actionOCR() }},
		{Text: i18n.Tr("识别二维码 / 条码"), Shortcut: "Q", Icon: icons.QRCode, Disabled: !hasImg, OnClick: func() { v.actionScanBarcode() }},
		{Text: i18n.Tr("图片翻译"), Shortcut: "T", Icon: icons.Translate, Disabled: !hasImg, OnClick: func() { v.actionTranslate() }},
		{Text: i18n.Tr("标注编辑"), Shortcut: "E", Icon: icons.Edit, Disabled: !hasImg, OnClick: func() { v.actionEdit() }},
		{Text: i18n.Tr("发送到拼图工作台"), Icon: icons.Stitch, Disabled: !hasImg, OnClick: func() { v.actionOpenBench() }},
		{Text: i18n.Tr("发送到坐标标注 (BBox)"), Shortcut: v.shortcutFor("viewer.bbox", "Shift+B"), Disabled: !hasImg, OnClick: func() { v.actionOpenBBox() }},
		{Separator: true},
		{Text: i18n.Tr("颜色通道与色盲模拟"), Submenu: channelSub},
		{Text: i18n.Tr("视图与窗口模式"), Submenu: modeSub},
		{Text: i18n.Tr("排序方式"), Submenu: sortSub},
	}
	if v.imgSurf.Anim() != nil {
		items = append(items, widget.MenuItem{
			Text: i18n.Tr("动图帧操作"),
			Submenu: []widget.MenuItem{
				{Text: i18n.Tr("复制当前帧"), OnClick: func() { v.actionCopyCurrentFrame() }},
				{Text: i18n.Tr("导出当前帧…"), OnClick: func() { v.actionSave() }},
				{Text: i18n.Tr("导出全部帧到文件夹…"), OnClick: func() { v.actionExtractAllFrames() }},
			},
		})
	}
	items = append(items, []widget.MenuItem{
		{Text: i18n.Tr("另存为…"), Shortcut: "Ctrl+S", Icon: icons.Save, Disabled: !hasImg, OnClick: func() { v.actionSave() }},
		{Text: i18n.Tr("压缩文件夹中的图片…"), Icon: icons.Compress, Disabled: !hasDisk || v.cb.OnOpenBatch == nil, OnClick: func() {
			if v.cb.OnOpenBatch != nil {
				dir := v.col.Dir()
				if dir == "" && v.curEntry.Path != "" {
					dir = filepath.Dir(v.curEntry.Path)
				}
				if dir != "" {
					v.cb.OnOpenBatch([]string{dir})
				}
			}
		}},
		{Text: i18n.Tr("打印…"), Shortcut: "Ctrl+P", Disabled: !hasImg, OnClick: func() { v.actionPrint() }},
		{Separator: true},
		{Text: i18n.Tr("快速分拣至文件夹…"), Shortcut: "M", Icon: icons.Folder, Disabled: !hasDisk, OnClick: func() { v.openTriageModal() }},
		{Text: i18n.Tr("撤销文件操作"), Shortcut: "Ctrl+Z", Icon: icons.Undo, Disabled: len(v.undoStack) == 0, OnClick: func() { v.actionUndo() }},
		{Text: i18n.Tr("重命名"), Shortcut: "F2", Disabled: !hasDisk, OnClick: func() { v.startRename() }},
		{Text: i18n.Tr("在资源管理器中显示"), Icon: icons.Folder, Disabled: !hasDisk, OnClick: func() { v.actionReveal() }},
		{Text: i18n.Tr("文件属性"), Shortcut: "Alt+Enter", Disabled: !hasDisk, OnClick: func() { v.actionProperties() }},
		{Text: i18n.Tr("打开方式"), Disabled: !hasImg, Submenu: openWithSub},
		{Text: i18n.Tr("设为桌面壁纸"), Disabled: !hasDisk, Submenu: wallpaperSub},
		{Text: i18n.Tr("移至回收站"), Shortcut: "Delete", Icon: icons.Trash, Danger: true, Disabled: !hasDisk, OnClick: func() { v.actionDelete(false) }},
	}...)
	if v.cb.OnOpenSettings != nil {
		items = append(items, widget.MenuItem{Separator: true}, widget.MenuItem{
			Text: i18n.Tr("看图器设置与文件关联…"), Icon: icons.Settings, OnClick: v.cb.OnOpenSettings,
		})
	}
	_ = widget.ShowPopupMenu(host.CursorPos(), items, nil)
}

func (v *Window) toast(msg string) {
	if v.cb.OnToast != nil {
		v.cb.OnToast(msg)
	}
}

func (v *Window) onDestroy() {
	v.cleanup()
	if v.mgr != nil {
		v.mgr.removeWindow(v)
	}
}

func (v *Window) releaseGPUBitmaps() {
	if v == nil || v.closed {
		return
	}
	com.Release(&v.histBmp)
	v.histBmpEpoch = 0
	if v.thumbs != nil {
		v.thumbs.ReleaseGPUBitmaps()
	}
	for i := range v.compareSlots {
		v.compareSlots[i].surf.ReleaseGPU()
	}
	v.compareDiffSurf.ReleaseGPU()
	v.imgSurf.ReleaseGPU()
	v.checker.Close()
}

func (v *Window) cleanup() {
	if v.closed {
		return
	}
	v.closed = true
	if v.unsubGPU != nil {
		v.unsubGPU()
		v.unsubGPU = nil
	}
	if v.loadCancel != nil {
		v.loadCancel()
		v.loadCancel = nil
	}
	if v.settleTimer != nil {
		v.settleTimer.Stop()
		v.settleTimer = nil
	}
	v.stopWatcher()
	v.closeClickThroughBar()
	com.Release(&v.histBmp)
	v.preloader.Clear()
	v.thumbs.Close()
	v.closeCompareResources()
	v.cleanupUndoDir()
	v.imgSurf.Close()
	v.checker.Close()
	if v.renameEd != nil {
		v.renameEd.Close()
	}
}

func formatFileSize(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024.0)
	case n < 1024*1024*1024:
		return fmt.Sprintf("%.2f MB", float64(n)/(1024.0*1024.0))
	default:
		return fmt.Sprintf("%.2f GB", float64(n)/(1024.0*1024.0*1024.0))
	}
}

func drawTxt(c *gfx.Canvas, th *theme.Theme, s string, r gfx.Rect, size float32, weight uint32, col gfx.Color, align gfx.TextAlign, valign gfx.TextVAlign, wrap bool) {
	c.DrawText(s, r, gfx.TextStyle{
		Family:   th.FontSans,
		Size:     size,
		Weight:   weight,
		Align:    align,
		VAlign:   valign,
		Wrap:     wrap,
		Ellipsis: !wrap,
	}, col)
}
