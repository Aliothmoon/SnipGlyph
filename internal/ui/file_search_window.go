//go:build windows

package ui

import (
	"context"
	"errors"
	"image"
	"math"
	"path/filepath"
	"strings"
	"time"

	"github.com/tailscale/win"

	"SnipGlyph/internal/config"
	"SnipGlyph/internal/filesearch"
	"SnipGlyph/internal/fluent/icons"
	"SnipGlyph/internal/fluent/motion"
	"SnipGlyph/internal/fluent/text"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/fluent/widget"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/launcher"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/viewer"
)

const (
	fsWinDefaultW = 1080
	fsWinDefaultH = 660
	fsWinMinW     = 760
	fsWinMinH     = 460

	fsTitleBarH  = 40
	fsSearchBarH = 48
	fsFilterBarH = 38
	fsColHeaderH = 28
	fsRowH       = 38
	fsFooterH    = 28
)

const (
	fsPageSize = 300
	// Pages kept in memory; the farthest from the viewport are dropped first.
	fsMaxCachedPages = 40
	// Concurrent page fetches (a jump deep into a huge list must not flood the service).
	fsMaxPageFetches = 2

	// Live updates: a watch waits this long on the service before asking again.
	fsWatchTimeout = 25 * time.Second
	// Refreshes after changes are at least fsLiveMinGap apart (fsLiveBrowseGap without a
	// query), more for slow queries (nine times the refresh time), up to fsLiveMaxGap.
	fsLiveMinGap    = 300 * time.Millisecond
	fsLiveBrowseGap = time.Second
	fsLiveMaxGap    = 5 * time.Second
)

// fsQuery is the search the loaded pages belong to.
type fsQuery struct {
	q, raw string
	sf     filesearch.SortField
	sa     bool
}

// fsPage is one fetched page of the virtual result list.
type fsPage struct {
	items []launcher.Item
	disp  []fsRowDisplay
	used  uint64 // last use tick, for eviction
}

type fileFilterSpec struct {
	labelZh string
	query   string
}

type fsRowDisplay struct {
	matchIdx []int
	dir      string
	sizeStr  string
	mtimeStr string
}

var fileSearchFilters = []fileFilterSpec{
	{"全部", ""},
	{"文件夹", "folder:"},
	{"图片", "ext:png;jpg;jpeg;gif;webp;bmp;svg;ico;tif;tiff"},
	{"文档", "ext:pdf;doc;docx;xls;xlsx;ppt;pptx;md;txt;csv"},
	{"代码", "ext:go;rs;ts;tsx;js;jsx;py;c;cpp;h;java;kt;cs;json;yaml;yml;toml;sql;html;css;sh;ps1"},
	{"压缩包", "ext:zip;7z;rar;tar;gz;xz"},
	{"音视频", "ext:mp4;mkv;mov;avi;webm;mp3;flac;wav;m4a;ogg"},
}

// FileSearchWindowOptions connects the dedicated secondary File Search GPU window to the app.
type FileSearchWindowOptions struct {
	Engine            *launcher.Engine
	OnActionResult    func(res launcher.ActionResult)
	OnOpenShortcutReg func(draft *launcher.ShortcutDraft)
	// OnReturnToLauncher reopens the launcher in place of the window at `from` (screen
	// pixels; empty when maximized).
	OnReturnToLauncher func(returnQuery string, from image.Rectangle)
	// OnAutoHide runs when an unpinned standalone File Search window auto-hides on external
	// blur while preserving its state for fast resume.
	OnAutoHide func()
	// OnExplicitClose runs when the user explicitly closes or backs out of the standalone
	// File Search window.
	OnExplicitClose   func()
	OnViewImage       func(path string)
	OnPinImage         func(path string)
	OnInstallService   func()
	CanInstallService  func() bool
	// Columns returns the result column widths as last dragged; OnColumnsChange stores new
	// ones after a drag or fit. Either may be nil.
	Columns         func() config.FileSearchColumns
	OnColumnsChange func(config.FileSearchColumns)
}

// FileSearchWindow is SnipGlyph's dedicated secondary Everything-class local file
// search window with multi-column virtualized results and an always-ready partial preview pane.
// All public methods run on the UI thread.
type FileSearchWindow struct {
	opts       FileSearchWindowOptions
	win        *host.Window
	ed         *text.Editor
	unsubTheme func()
	unsubGPU   func()
	icons      *launcherIconCache
	unregIcons func()

	// Window chrome buttons
	backBt    widget.Button
	prevTogBt widget.Button
	pinBt     widget.Button
	minBt     widget.Button
	maxBt     widget.Button
	closeBt   widget.Button

	// Navigation origin (when opened from the built-in Quick Launcher) & pin/auto-hide state
	fromLauncher   bool
	returnQuery    string
	pinned         bool
	suspended      bool // hidden on external blur with full query/scroll/preview state preserved
	shownAt        time.Time
	lastAutoHideAt time.Time
	suppressHide   bool
	oleDragging    bool

	// Search, filter & sort state
	activeFilter int
	sortField    filesearch.SortField
	sortAsc      bool
	searchSeq    uint64
	searchTimer  *time.Timer
	cancelSearch context.CancelFunc
	loading      bool
	// Virtual result list: rowsTotal rows fetched in fsPageSize pages on demand, so any
	// row of a multi-million-hit result can be reached.
	cur       fsQuery
	pages     map[int]*fsPage
	pending   map[int]bool
	listID    uint16
	rowsTotal int
	useTick   uint64
	pageErrAt time.Time
	// listSeq is the index change sequence number the loaded pages reflect (0 = unknown);
	// pageGen changes whenever the loaded pages are replaced, so late pages are dropped.
	listSeq     uint64
	pageGen     uint64
	watchCancel context.CancelFunc
	totalHits   uint32
	elapsedUs   uint32
	syncState   filesearch.SyncState
	usingFB     bool

	// Live index status
	idxStatus        filesearch.StatusResp
	idxUsingFallback bool
	idxLoaded        bool

	// Selection & layout hit rects
	selected    int
	hovered     int
	scroller    motion.SmoothScroller
	listRect    gfx.Rect
	colHdrRect  gfx.Rect
	colNameR    gfx.Rect
	colPathR    gfx.Rect
	colSizeR    gfx.Rect
	colMtimeR   gfx.Rect
	filterRects []gfx.Rect
	sortRect    gfx.Rect
	installR    gfx.Rect
	hoverFilter int
	hoverCol    int // 1=Name, 2=Path, 3=Size, 4=Mtime
	hoverSort   bool
	hoverInst   bool

	// Result column widths and the header dividers that resize them
	// (1 = name|path, 2 = path|size, 3 = size|date).
	cols        config.FileSearchColumns
	hoverDiv    int
	dragDiv     int
	dragDivX    float32                  // pointer x at the grab
	dragDivFrom fsColWidths              // layout at the grab
	dragDivCols config.FileSearchColumns // widths at the grab, to tell whether the drag changed them

	// Right partial preview pane (ON by default) & draggable splitter
	showPreview    bool
	previewWidth   float32 // user-dragged DIP width (0 = default 37% ratio)
	splitterX      float32
	splitterTop    float32
	splitterBottom float32
	dragGrabOffset float32
	hoverSplitter  bool
	dragSplitter   bool
	previewRect    gfx.Rect
	previewEd      *text.Editor
	previewKey     string
	preview        *launcher.Preview
	previewReqSeq  uint64
	previewTimer   *time.Timer
	previewImg     previewImageSurface
	previewViewBt  widget.Button
	previewPinBt   widget.Button
	find           previewFind // Ctrl+F inside a text preview

	// Row OLE drag-out state & Delete 2-step recycle confirmation
	dragRowIdx    int
	dragStartX    float32
	dragStartY    float32
	dragRowActive bool
	delConfirmKey string
	delConfirmEnd time.Time

	tooltip  widget.Tooltip
	disposed bool

	// embed, when set, shows the search as a page of another window instead of in a window
	// of its own: no title bar, drawn into and fed events from embed.rect.
	embed *fsEmbed
}

// fsEmbed places a file search inside a host window (the workspace).
type fsEmbed struct {
	rect        gfx.Rect        // in the host window's DIPs
	active      bool            // the page is showing
	onEscape    func()          // Esc with nothing left to clear or close
	onMenuClose func()          // popup/editor menu closed; lets host check blur auto-hide
	tooltip     *widget.Tooltip // host window's shared tooltip so page & host tooltips never overlap
}

// NewFileSearchPane makes a file search drawn as a page of hostWin. The host draws it with
// drawEmbedded, routes events through handleEmbeddedEvent and calls activate / deactivate as
// the page shows and hides; Esc with nothing left to clear calls onEscape.
func NewFileSearchPane(opts FileSearchWindowOptions, hostWin *host.Window, hostTip *widget.Tooltip, onEscape, onMenuClose func()) *FileSearchWindow {
	w := NewFileSearchWindow(opts)
	w.win = hostWin
	w.embed = &fsEmbed{onEscape: onEscape, onMenuClose: onMenuClose, tooltip: hostTip}
	return w
}

func (w *FileSearchWindow) setTip(text string, r gfx.Rect, now time.Time) {
	if w.embed != nil && w.embed.tooltip != nil {
		r.X += w.embed.rect.X
		r.Y += w.embed.rect.Y
		w.embed.tooltip.SetTarget(text, r, now)
		return
	}
	w.tooltip.SetTarget(text, r, now)
}

func (w *FileSearchWindow) setTipWithShortcut(text, key string, r gfx.Rect, now time.Time) {
	if w.embed != nil && w.embed.tooltip != nil {
		r.X += w.embed.rect.X
		r.Y += w.embed.rect.Y
		w.embed.tooltip.SetTargetWithShortcut(text, key, r, now)
		return
	}
	w.tooltip.SetTargetWithShortcut(text, key, r, now)
}

func (w *FileSearchWindow) dismissTip() {
	if w.embed != nil && w.embed.tooltip != nil {
		w.embed.tooltip.Dismiss()
		return
	}
	w.tooltip.Dismiss()
}

// shown reports whether the search is on screen: its window shown and, as a page, showing.
func (w *FileSearchWindow) shown() bool {
	return w.win != nil && w.win.Visible() && (w.embed == nil || w.embed.active)
}

// viewW is the width the search is laid out in (DIPs).
func (w *FileSearchWindow) viewW() float32 {
	if w.embed != nil {
		return w.embed.rect.W
	}
	return w.win.WidthDIP()
}

// NewFileSearchWindow creates the dedicated secondary File Search window controller.
func NewFileSearchWindow(opts FileSearchWindowOptions) *FileSearchWindow {
	w := &FileSearchWindow{
		opts:        opts,
		sortField:   filesearch.SortRelevance,
		sortAsc:     true,
		hovered:     -1,
		hoverFilter: -1,
		dragRowIdx:  -1,
		showPreview: true, // Preview pane ON by default in the secondary File Search window
		filterRects: make([]gfx.Rect, len(fileSearchFilters)),
	}
	w.ed = text.New(text.Config{
		FontSize:    14.5,
		LeadingIcon: icons.Search,
		ClearButton: true,
		Placeholder: i18n.Tr("搜索文件名或路径…"),
		OnChange: func(string) {
			w.scheduleSearch(60 * time.Millisecond)
		},
		OnEscape: func() {
			w.handleEscape()
		},
		OnMenuClose: w.menuClosed,
	})
	w.previewEd = text.New(text.Config{
		Multiline: true,
		ReadOnly:  true,
		FontSize:  12.2,
		OnCopy: func(string) {
			if w.opts.OnActionResult != nil {
				w.opts.OnActionResult(launcher.ActionResult{Toast: i18n.Tr("已复制选中文本")})
			}
		},
		OnMenuClose: w.menuClosed,
	})
	w.initPreviewFind()
	w.tooltip.OnWake = func() {
		if w.shown() {
			w.win.Invalidate()
		}
	}
	w.initButtons()
	w.icons, w.unregIcons = acquireSharedIconCache(func() {
		if !w.disposed && w.shown() {
			w.win.Invalidate()
		}
	})
	w.unsubGPU = host.OnGPUSuspend(func() {
		if w.disposed {
			return
		}
		w.previewImg.Close()
		w.previewKey = ""
		if w.shown() && w.win.ActuallyVisible() {
			w.refreshPreview()
		}
	})
	w.unsubTheme = theme.Subscribe(func(th *theme.Theme) {
		Post(func() {
			if w.win != nil && !w.win.Closed() && w.embed == nil {
				w.win.SetTheme(th.Dark, th.HostBackdrop, th.Palette.WindowBg)
				w.win.Invalidate()
			}
		})
	})
	return w
}

func (w *FileSearchWindow) initButtons() {
	w.backBt = widget.Button{
		Kind: widget.ButtonIcon,
		Icon: icons.ChevronLeft,
		OnClick: func() {
			w.closeOrReturn()
		},
	}
	w.prevTogBt = widget.Button{
		Kind: widget.ButtonIcon,
		Icon: icons.PanelLeft,
		OnClick: func() {
			w.togglePreview()
		},
	}
	w.pinBt = widget.Button{
		Kind: widget.ButtonIcon,
		Icon: icons.Pin,
		OnClick: func() {
			w.togglePin()
		},
	}
	w.minBt = widget.Button{
		Kind: widget.ButtonIcon,
		Icon: icons.Minimize,
		OnClick: func() {
			if w.win != nil {
				w.win.Minimize()
			}
		},
	}
	w.maxBt = widget.Button{
		Kind: widget.ButtonIcon,
		Icon: icons.Maximize,
		OnClick: func() {
			if w.win != nil {
				w.win.ToggleMaximize()
			}
		},
	}
	w.closeBt = widget.Button{
		Kind:   widget.ButtonIcon,
		Icon:   icons.Close,
		Danger: true,
		OnClick: func() {
			w.closeOrReturn()
		},
	}

	w.previewViewBt = widget.Button{
		Kind:     widget.ButtonStandard,
		Icon:     icons.Image,
		IconSize: 13,
		Text:     i18n.Tr("看图器打开"),
		OnClick: func() {
			if w.preview != nil && w.preview.ImagePath != "" && w.opts.OnViewImage != nil {
				w.opts.OnViewImage(w.preview.ImagePath)
			}
		},
	}
	w.previewPinBt = widget.Button{
		Kind:     widget.ButtonStandard,
		Icon:     icons.Pin,
		IconSize: 13,
		Text:     i18n.Tr("贴到屏幕"),
		OnClick: func() {
			if w.preview != nil && w.preview.ImagePath != "" && w.opts.OnPinImage != nil {
				w.opts.OnPinImage(w.preview.ImagePath)
			}
		},
	}
}

func (w *FileSearchWindow) ensureWindow() error {
	if w.win != nil && !w.win.Closed() {
		return nil
	}
	th := theme.Current()
	winHost, err := host.NewWindow(host.WindowConfig{
		Title:        "SnipGlyph · " + i18n.Tr("本地文件搜索"),
		WidthDIP:     fsWinDefaultW,
		HeightDIP:    fsWinDefaultH,
		MinWidthDIP:  fsWinMinW,
		MinHeightDIP: fsWinMinH,
		Resizable:    true,
		Maximizable:  true,
		Frameless:    true,
		Backdrop:     th.HostBackdrop,
		Dark:         th.Dark,
		Round:        host.RoundDefault,
		OpaqueBg:     th.Palette.WindowBg,
		OnHitTest:    w.hitTest,
		OnRender:     w.render,
		OnEvent:      w.handleEvent,
		OnCloseRequest: func() bool {
			w.closeOrReturn()
			return false
		},
	})
	if err != nil {
		return err
	}
	w.win = winHost
	return nil
}

func (w *FileSearchWindow) hitTest(x, y float32) host.HitResult {
	if y >= 0 && y < fsTitleBarH {
		for _, r := range []gfx.Rect{w.backBt.Bounds, w.prevTogBt.Bounds, w.pinBt.Bounds, w.minBt.Bounds, w.maxBt.Bounds, w.closeBt.Bounds, w.installR} {
			if !r.Empty() && r.Contains(x, y) {
				return host.HitClient
			}
		}
		return host.HitCaption
	}
	return host.HitClient
}

// HWND returns the underlying Win32 handle, or 0 if not yet created / closed.
func (w *FileSearchWindow) HWND() win.HWND {
	if w == nil || w.win == nil || w.win.Closed() {
		return 0
	}
	return win.HWND(w.win.HWND())
}

// Visible reports whether the standalone File Search window is currently shown.
func (w *FileSearchWindow) Visible() bool {
	return w != nil && w.embed == nil && w.win != nil && !w.win.Closed() && w.win.Visible()
}

// Pinned reports whether the standalone File Search window is pinned on top.
func (w *FileSearchWindow) Pinned() bool {
	return w != nil && w.pinned
}

// SetPinned toggles always-on-top pinning (pinned windows stay visible on external blur).
func (w *FileSearchWindow) SetPinned(on bool) {
	if w == nil || w.disposed {
		return
	}
	w.pinned = on
	w.pinBt.Active = on
	if on {
		w.pinBt.Icon = icons.PinFilled
		w.suspended = false
	} else {
		w.pinBt.Icon = icons.Pin
	}
	if w.win != nil && !w.win.Closed() && w.embed == nil {
		w.win.SetTopMost(on)
		w.win.Invalidate()
	}
}

func (w *FileSearchWindow) togglePin() {
	w.SetPinned(!w.pinned)
}

// Suspended reports whether the standalone window was auto-hidden on blur with its state preserved.
func (w *FileSearchWindow) Suspended() bool {
	return w != nil && w.embed == nil && w.suspended
}

// RecentlyAutoHidden reports whether the window auto-hid within the given window.
func (w *FileSearchWindow) RecentlyAutoHidden(d time.Duration) bool {
	return w != nil && !w.lastAutoHideAt.IsZero() && time.Since(w.lastAutoHideAt) < d
}

// Resume restores a standalone File Search window that was auto-hidden on external blur,
// preserving its query, filter, sort, selection, scroll position, preview, and geometry.
func (w *FileSearchWindow) Resume() bool {
	if w == nil || w.disposed || w.embed != nil || !w.suspended {
		return false
	}
	w.openInternal("", w.fromLauncher, w.returnQuery, image.Rectangle{})
	return true
}

// Open shows the dedicated secondary File Search window standalone (e.g. from the system tray).
func (w *FileSearchWindow) Open(initialQuery string) {
	w.openInternal(initialQuery, false, "", image.Rectangle{})
}

// OpenFromLauncher opens the File Search window from the built-in Quick Launcher so that
// closing it (×, Back button, or empty Esc) returns seamlessly to the Quick Launcher.
// `from` is the launcher's screen rect: the window fades in over it with the search
// boxes on the same line.
func (w *FileSearchWindow) OpenFromLauncher(initialQuery, returnQuery string, from image.Rectangle) {
	w.openInternal(initialQuery, true, returnQuery, from)
}

func (w *FileSearchWindow) openInternal(initialQuery string, fromLauncher bool, returnQuery string, from image.Rectangle) {
	if w.disposed {
		return
	}
	shown := w.win != nil && !w.win.Closed() && w.win.Visible()
	q := strings.TrimSpace(initialQuery)
	resuming := !shown && w.suspended && q == ""

	w.fromLauncher = fromLauncher
	if !fromLauncher {
		w.returnQuery = ""
	} else if !resuming || returnQuery != "" {
		w.returnQuery = returnQuery
	}
	w.suspended = false
	w.ed.SetPlaceholder(i18n.Tr("搜索文件名或路径…"))
	w.refreshLabels()
	w.loadColumns()

	if !resuming && (q != "" || !shown) {
		w.ed.SetText(q)
		if q != "" {
			w.ed.SelectAll()
		}
		w.activeFilter = 0
		w.selected = 0
		w.hovered = -1
		w.scroller.SetImmediate(0)
	}

	// Start the search and status check before window creation/show so the index query
	// overlaps with HWND setup and the handoff fade instead of running sequentially after it.
	if !resuming || (w.rowCount() == 0 && len(w.pages) == 0) {
		w.runSearch()
	}
	w.refreshIndexStatusAsync()

	if err := w.ensureWindow(); err != nil {
		return
	}
	w.win.SetTopMost(w.pinned)
	w.suppressHide = true
	w.shownAt = time.Now()
	if !resuming && fromLauncher && !shown && !from.Empty() && !w.win.Maximized() {
		w.placeOver(from)
		w.win.FadeShowCustom(true, theme.Current().ReducedMotion, handoffFadeInDur, nil)
	} else if resuming {
		w.win.FadeShow(true, theme.Current().ReducedMotion)
	} else {
		w.win.Show(true)
	}
	host.ForceForeground(w.win.HWND())
	w.focusSearchBox(theme.Current())
	w.suppressHide = false
	if resuming {
		w.startWatch()
		w.restorePreviewIfCleared()
		w.win.Invalidate()
	}
}

// placeOver centers the window on the launcher rect `from` with the search boxes on one line.
func (w *FileSearchWindow) placeOver(from image.Rectangle) {
	r := w.win.BoundsPx()
	wPx, hPx := r.Dx(), r.Dy()
	work, dpi := host.WorkAreaForRect(from)
	if work.Empty() || wPx <= 0 || hPx <= 0 {
		return
	}
	x := (from.Min.X+from.Max.X)/2 - wPx/2
	y := from.Min.Y - handoffSearchShiftPx(dpi)
	x = max(work.Min.X, min(x, work.Max.X-wPx))
	y = max(work.Min.Y, min(y, work.Max.Y-hPx))
	w.win.SetPosition(x, y)
}

// takeReturnToLauncher consumes and resets the pending return-to-launcher state.
func (w *FileSearchWindow) takeReturnToLauncher() (bool, string) {
	shouldReturn := w.fromLauncher && w.opts.OnReturnToLauncher != nil
	retQ := w.returnQuery
	w.fromLauncher = false
	w.returnQuery = ""
	return shouldReturn, retQ
}

// closeOrReturn hides the File Search window and, when opened from the built-in
// Quick Launcher, cross-fades back to the Quick Launcher in its place.
func (w *FileSearchWindow) closeOrReturn() {
	if w.embed != nil {
		if w.embed.onEscape != nil {
			w.embed.onEscape()
		}
		return
	}
	w.suspended = false
	shouldReturn, retQ := w.takeReturnToLauncher()
	if !shouldReturn {
		w.Hide()
		return
	}
	var from image.Rectangle
	if w.win != nil && !w.win.Closed() && !w.win.Maximized() && !w.win.Minimized() {
		from = w.win.BoundsPx()
	}
	w.hideInternal(true, false)
	if w.opts.OnExplicitClose != nil {
		w.opts.OnExplicitClose()
	}
	cb := w.opts.OnReturnToLauncher
	Post(func() {
		cb(retQ, from)
	})
}

// Hide hides the secondary window while keeping resources warm for fast re-open.
func (w *FileSearchWindow) Hide() {
	w.suspended = false
	w.hideInternal(false, false)
	if w.embed == nil && w.opts.OnExplicitClose != nil {
		w.opts.OnExplicitClose()
	}
}

// autoHide hides an unpinned standalone window on external blur while keeping all search,
// filter, scroll, preview, and geometry state intact for the next resume.
func (w *FileSearchWindow) autoHide() {
	if w.disposed || w.embed != nil || w.win == nil || w.win.Closed() || !w.win.Visible() {
		return
	}
	w.suspended = true
	w.lastAutoHideAt = time.Now()
	w.hideInternal(true, true)
	if w.opts.OnAutoHide != nil {
		w.opts.OnAutoHide()
	}
}

func (w *FileSearchWindow) onExternalBlur() {
	if w.disposed || w.embed != nil || w.win == nil || w.win.Closed() || !w.win.Visible() {
		return
	}
	if w.pinned || w.suppressHide || w.oleDragging || widget.IsMenuOpen() {
		return
	}
	if time.Since(w.shownAt) < 120*time.Millisecond {
		return
	}
	if (w.ed != nil && w.ed.IMEComposing()) || (w.find.ed != nil && w.find.ed.IMEComposing()) {
		return
	}
	fg := host.ForegroundWindow()
	if fg != 0 && host.IsCurrentProcessWindow(fg) {
		return
	}
	// Launcher-opened sessions auto-hide on any external blur (desktop, taskbar, or another app);
	// standalone tray sessions auto-hide when clicking empty desktop wallpaper.
	if !w.fromLauncher && !host.IsDesktopShellWindow(fg) {
		return
	}
	w.autoHide()
}

func (w *FileSearchWindow) menuClosed() {
	if w.disposed {
		return
	}
	if w.embed != nil {
		if w.embed.onMenuClose != nil {
			w.embed.onMenuClose()
		}
		return
	}
	if w.win == nil || w.win.Closed() || !w.win.Visible() {
		return
	}
	if widget.IsMenuOpen() {
		return
	}
	if widget.MenuBlurDismissedWithin(time.Second) && !host.IsCurrentProcessWindow(host.ForegroundWindow()) {
		w.onExternalBlur()
		return
	}
	w.win.Activate()
	w.win.Invalidate()
}

func (w *FileSearchWindow) imeComposing() bool {
	return (w.ed != nil && w.ed.IMEComposing()) || (w.find.ed != nil && w.find.ed.IMEComposing())
}

func (w *FileSearchWindow) restorePreviewIfCleared() {
	if !w.showPreview {
		return
	}
	if w.preview == nil {
		w.refreshPreview()
		return
	}
	if w.preview.Kind == launcher.PreviewImage && w.previewImg.Empty() {
		w.refreshPreviewNow(true)
	}
}

// hideInternal hides the window, optionally fading out and/or preserving session state.
func (w *FileSearchWindow) hideInternal(fade, preserveState bool) {
	w.stopWatch()
	if !preserveState {
		w.fromLauncher = false
		w.returnQuery = ""
		w.suspended = false
	}
	if w.searchTimer != nil {
		w.searchTimer.Stop()
		w.searchTimer = nil
	}
	if w.previewTimer != nil {
		w.previewTimer.Stop()
		w.previewTimer = nil
	}
	if w.win == nil || w.win.Closed() {
		return
	}
	widget.DismissActiveMenu()
	w.dismissTip()
	if w.dragSplitter {
		w.win.ReleaseCapture()
	}
	w.dragSplitter = false
	w.hoverSplitter = false
	w.endColumnDrag()
	w.hoverDiv = 0
	w.dragRowIdx = -1
	w.dragRowActive = false
	w.delConfirmKey = ""
	if w.cancelSearch != nil {
		w.cancelSearch()
		w.cancelSearch = nil
	}
	rm := theme.Current().ReducedMotion
	w.ed.Focus(w.win, false, rm)
	if w.previewEd != nil {
		w.previewEd.Focus(w.win, false, rm)
		if !preserveState {
			w.previewEd.ClearSelection()
		}
	}
	if w.find.ed != nil {
		w.find.ed.Focus(w.win, false, rm)
	}
	release := func() {
		if w.disposed || w.shown() {
			return
		}
		w.clearPreviewBitmap()
		if dev := host.Device(); dev != nil {
			dev.Trim()
		}
	}
	if w.embed != nil {
		w.clearPreviewBitmap() // the host window stays: let go only of what the page holds
		return
	}
	if fade {
		dur := handoffFadeOutDur
		if preserveState {
			dur = 120 * time.Millisecond
		}
		w.win.FadeHideCustom(rm, dur, nil, release)
		return
	}
	w.win.Hide()
	release()
}

// Launcher <-> file search hand-off: the leaving window fades out in place while the
// other fades in over it, with both search boxes on the same screen line.
const (
	handoffFadeInDur  = 75 * time.Millisecond
	handoffFadeOutDur = 60 * time.Millisecond
	// handoffSearchShiftDIP is how much lower the file search box sits in its window than
	// the launcher's: the centers of fsTitleBarH+fsSearchBarH/2 and launcherSearchBarH/2.
	handoffSearchShiftDIP = fsTitleBarH + fsSearchBarH/2 - launcherSearchBarH/2
)

func handoffSearchShiftPx(dpi int) int {
	if dpi <= 0 {
		dpi = 96
	}
	return (handoffSearchShiftDIP*dpi + 48) / 96
}

// Dispose permanently releases GPU resources and background caches.
func (w *FileSearchWindow) Dispose() {
	if w.disposed {
		return
	}
	w.disposed = true
	w.stopWatch()
	if w.searchTimer != nil {
		w.searchTimer.Stop()
		w.searchTimer = nil
	}
	if w.previewTimer != nil {
		w.previewTimer.Stop()
		w.previewTimer = nil
	}
	if w.cancelSearch != nil {
		w.cancelSearch()
		w.cancelSearch = nil
	}
	if w.unsubGPU != nil {
		w.unsubGPU()
		w.unsubGPU = nil
	}
	if w.unsubTheme != nil {
		w.unsubTheme()
		w.unsubTheme = nil
	}
	w.previewImg.Close()
	if w.unregIcons != nil {
		w.unregIcons()
		w.unregIcons = nil
	}
	w.icons = nil
	if w.ed != nil {
		w.ed.Close()
	}
	if w.previewEd != nil {
		w.previewEd.Close()
	}
	if w.find.ed != nil {
		w.find.ed.Close()
	}
	if w.win != nil && !w.win.Closed() && w.embed == nil {
		w.win.Close()
	}
	w.win = nil
}

func (w *FileSearchWindow) refreshLabels() {
	if w.ed != nil {
		w.ed.SetPlaceholder(i18n.Tr("搜索文件名或路径…"))
	}
	if w.find.ed != nil {
		w.find.ed.SetPlaceholder(i18n.Tr("在预览中查找"))
	}
	w.previewViewBt.Text = i18n.Tr("看图器打开")
	w.previewPinBt.Text = i18n.Tr("贴到屏幕")
}

func (w *FileSearchWindow) focusSearchBox(th *theme.Theme) {
	if w.previewEd != nil && w.previewEd.Focused() {
		w.previewEd.Focus(w.win, false, th.ReducedMotion)
	}
	if w.find.ed != nil && w.find.ed.Focused() {
		w.find.ed.Focus(w.win, false, th.ReducedMotion)
	}
	if w.ed != nil {
		w.ed.Focus(w.win, true, th.ReducedMotion)
	}
}

func (w *FileSearchWindow) focusPreview(th *theme.Theme) {
	if w.ed != nil && w.ed.Focused() {
		w.ed.Focus(w.win, false, th.ReducedMotion)
	}
	if w.find.ed != nil && w.find.ed.Focused() {
		w.find.ed.Focus(w.win, false, th.ReducedMotion)
	}
	if w.previewEd != nil {
		w.previewEd.Focus(w.win, true, th.ReducedMotion)
	}
}

func (w *FileSearchWindow) refreshIndexStatusAsync() {
	if w.opts.Engine == nil || w.opts.Engine.FilesEngine() == nil {
		return
	}
	fe := w.opts.Engine.FilesEngine()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		st, fb, err := fe.Status(ctx)
		cancel()
		if err != nil {
			return
		}
		Post(func() {
			if w.disposed {
				return
			}
			w.idxStatus = st
			w.idxUsingFallback = fb
			w.idxLoaded = true
			if w.shown() {
				w.win.Invalidate()
			}
		})
	}()
}

func (w *FileSearchWindow) effectiveQuery() string {
	raw := strings.TrimSpace(w.ed.Text())
	flt := ""
	if w.activeFilter >= 0 && w.activeFilter < len(fileSearchFilters) {
		flt = fileSearchFilters[w.activeFilter].query
	}
	switch {
	case raw == "" && flt == "":
		return ""
	case raw == "":
		return flt
	case flt == "":
		return raw
	default:
		return flt + " " + raw
	}
}

func (w *FileSearchWindow) scheduleSearch(delay time.Duration) {
	if w.searchTimer != nil {
		w.searchTimer.Stop()
	}
	w.searchTimer = time.AfterFunc(delay, func() {
		Post(func() {
			if w.disposed {
				return
			}
			w.runSearch()
		})
	})
}

func buildRowDisplay(items []launcher.Item, rawQuery string, folderSizes bool) []fsRowDisplay {
	out := make([]fsRowDisplay, 0, len(items))
	for _, it := range items {
		disp := fsRowDisplay{
			matchIdx: computeFilenameMatchIndices(it.Title, rawQuery),
			dir:      filepath.Dir(it.CopyFilePath),
		}
		// The index service reports a folder's total content size; the fallback scan does not.
		if !it.IsDir || (folderSizes && it.FileSize > 0) {
			disp.sizeStr = formatFileBytesShort(it.FileSize)
		}
		if it.FileMtime > 0 {
			disp.mtimeStr = time.Unix(int64(it.FileMtime), 0).Format("06-01-02 15:04")
		}
		out = append(out, disp)
	}
	return out
}

func (w *FileSearchWindow) rowCount() int { return w.rowsTotal }

// pageOf locates a loaded row.
func (w *FileSearchWindow) pageOf(i int) (*fsPage, int) {
	if i < 0 || i >= w.rowsTotal {
		return nil, 0
	}
	pg := w.pages[i/fsPageSize]
	j := i % fsPageSize
	if pg == nil || j >= len(pg.items) {
		return nil, 0
	}
	return pg, j
}

// itemAt returns row i when its page is loaded.
func (w *FileSearchWindow) itemAt(i int) (launcher.Item, bool) {
	pg, j := w.pageOf(i)
	if pg == nil {
		return launcher.Item{}, false
	}
	return pg.items[j], true
}

// ensurePages fetches the missing pages covering rows first..last.
func (w *FileSearchWindow) ensurePages(first, last int) {
	if w.opts.Engine == nil || w.rowsTotal == 0 || w.loading || time.Since(w.pageErrAt) < time.Second {
		return
	}
	if w.pending == nil {
		w.pending = map[int]bool{}
	}
	first, last = max(0, first), min(w.rowsTotal-1, last)
	for p := first / fsPageSize; p <= last/fsPageSize; p++ {
		if pg := w.pages[p]; pg != nil {
			w.useTick++
			pg.used = w.useTick
			continue
		}
		if w.pending[p] || len(w.pending) >= fsMaxPageFetches {
			continue
		}
		w.fetchPage(p)
	}
}

func (w *FileSearchWindow) fetchPage(p int) {
	w.pending[p] = true
	seq, gen, cur, listID, minSeq := w.searchSeq, w.pageGen, w.cur, w.listID, w.listSeq
	go func() {
		// Pages past the first window come from a full sorted list the service builds once,
		// which takes a few seconds on multi-million-hit queries.
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		items, meta, err := w.opts.Engine.SearchFilesPage(ctx, cur.q, cur.sf, cur.sa, uint32(p*fsPageSize), fsPageSize, uint32(listID), minSeq)
		Post(func() {
			if w.disposed || w.searchSeq != seq || w.pageGen != gen {
				return
			}
			delete(w.pending, p)
			if err != nil {
				w.pageErrAt = time.Now()
				return
			}
			w.storePage(p, items, meta)
		})
	}()
}

func (w *FileSearchWindow) storePage(p int, items []launcher.Item, meta filesearch.SearchResult) {
	if meta.ListID != w.listID {
		// Another list may order equal-ranked rows differently: refetch the rest from it.
		clear(w.pages)
		w.listID = meta.ListID
		w.listSeq = max(w.listSeq, meta.ChangeSeq)
	}
	w.useTick++
	w.pages[p] = &fsPage{items: items, disp: buildRowDisplay(items, w.cur.raw, !meta.UsingFallback), used: w.useTick}
	w.rowsTotal = max(int(meta.TotalHits), p*fsPageSize+len(items))
	w.totalHits = meta.TotalHits
	w.selected = min(w.selected, max(0, w.rowsTotal-1))
	for len(w.pages) > fsMaxCachedPages {
		victim, oldest := -1, uint64(0)
		for k, pg := range w.pages {
			if k != p && (victim < 0 || pg.used < oldest) {
				victim, oldest = k, pg.used
			}
		}
		delete(w.pages, victim)
	}
	if w.showPreview && w.selected/fsPageSize == p {
		w.refreshPreview()
	}
	if w.shown() {
		w.win.Invalidate()
	}
}

func (w *FileSearchWindow) runSearch() {
	if w.searchTimer != nil {
		w.searchTimer.Stop()
		w.searchTimer = nil
	}
	if w.opts.Engine == nil {
		return
	}
	if w.cancelSearch != nil {
		w.cancelSearch()
		w.cancelSearch = nil
	}
	w.stopWatch()
	rawQ := w.ed.Text()
	q := w.effectiveQuery()
	w.searchSeq++
	seq := w.searchSeq

	w.loading = true
	timeout := 5 * time.Second
	if strings.Contains(strings.ToLower(q), "content:") {
		timeout = time.Minute // content: reads up to thousands of files
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	w.cancelSearch = cancel
	sf, sa := w.sortField, w.sortAsc
	// On an empty browse query with Relevance selected, default to newest modified first (like Everything).
	if q == "" && sf == filesearch.SortRelevance {
		sf, sa = filesearch.SortMtime, false
	}
	cur := fsQuery{q: q, raw: rawQ, sf: sf, sa: sa}

	go func() {
		defer cancel()
		items, meta, err := w.opts.Engine.SearchFilesOffset(ctx, q, sf, sa, 0, fsPageSize)
		if err != nil {
			if ctx.Err() == context.Canceled {
				return
			}
			Post(func() {
				if w.disposed || w.searchSeq != seq || !w.shown() {
					return
				}
				w.loading = false
				if w.win != nil {
					w.win.Invalidate()
				}
			})
			return
		}
		Post(func() {
			if w.disposed || w.searchSeq != seq || !w.shown() {
				return
			}
			prevKey := ""
			if it, ok := w.itemAt(w.selected); ok {
				prevKey = it.Key
			}
			w.loading = false
			w.cur = cur
			w.pages = map[int]*fsPage{0: {items: items, disp: buildRowDisplay(items, rawQ, !meta.UsingFallback)}}
			w.pending = map[int]bool{}
			w.listID = meta.ListID
			w.listSeq = meta.ChangeSeq
			w.pageGen++
			w.rowsTotal = max(int(meta.TotalHits), len(items))
			w.totalHits = meta.TotalHits
			w.elapsedUs = meta.ElapsedUs
			w.syncState = meta.SyncState
			w.usingFB = meta.UsingFallback
			if !meta.UsingFallback && w.idxUsingFallback {
				w.idxUsingFallback = false
				w.refreshIndexStatusAsync()
			}

			if len(items) == 0 {
				w.selected = 0
			} else {
				newSel := 0
				if prevKey != "" {
					for i, it := range items {
						if it.Key == prevKey {
							newSel = i
							break
						}
					}
				}
				w.selected = min(newSel, len(items)-1)
			}
			w.hovered = -1
			w.scroller.SetBounds(float32(w.rowsTotal)*fsRowH, w.listRect.H)
			if w.showPreview {
				w.refreshPreview()
			}
			w.startWatch()
			if w.win != nil {
				w.win.Invalidate()
			}
		})
	}()

	if w.win != nil {
		w.win.Invalidate()
	}
}

// fsRefreshDone reports a live refresh to the watch loop: the sequence number the new
// pages reflect (0 = skipped) and how long fetching them took.
type fsRefreshDone struct {
	seq    uint64
	took   time.Duration
	hidden bool // skipped as nobody sees the window
	partly bool // the index is still being built
}

// startWatch follows the shown results like Everything: when the service reports a change
// to an entry matching the query, the visible pages are re-fetched in place.
func (w *FileSearchWindow) startWatch() {
	w.stopWatch()
	partly := w.usingFB && w.syncState == filesearch.SyncBuilding
	if w.opts.Engine == nil || !partly && (w.usingFB || w.listSeq == 0) || !w.shown() {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	w.watchCancel = cancel
	seq, cur, since := w.searchSeq, w.cur, w.listSeq
	refresh := func(minSeq uint64) (r fsRefreshDone, ok bool) {
		for {
			done := make(chan fsRefreshDone, 1)
			Post(func() { w.liveRefresh(seq, minSeq, done) })
			select {
			case r = <-done:
			case <-ctx.Done():
				return r, false
			}
			if !r.hidden {
				return r, true
			}
			if !sleepCtx(ctx, time.Second) {
				return r, false
			}
		}
	}
	if partly {
		go func() {
			for sleepCtx(ctx, time.Second) {
				if r, ok := refresh(0); !ok || !r.partly {
					return
				}
			}
		}()
		return
	}
	minGap := fsLiveMinGap
	if cur.q == "" {
		minGap = fsLiveBrowseGap
	}
	go func() {
		backoff := time.Second
		for ctx.Err() == nil {
			res, err := w.opts.Engine.WatchFiles(ctx, cur.q, cur.sf, cur.sa, since, fsWatchTimeout)
			if err != nil {
				if ctx.Err() != nil || errors.Is(err, filesearch.ErrWatchUnsupported) {
					return
				}
				// The service restarted or is updating: try again later.
				if !sleepCtx(ctx, backoff) {
					return
				}
				backoff = min(2*backoff, 30*time.Second)
				continue
			}
			backoff = time.Second
			since = res.Seq
			if !res.Changed {
				continue
			}
			r, ok := refresh(res.Seq)
			if !ok || !sleepCtx(ctx, min(max(minGap, 9*r.took), fsLiveMaxGap)) {
				return
			}
			since = max(since, r.seq)
		}
	}()
}

func (w *FileSearchWindow) stopWatch() {
	if w.watchCancel != nil {
		w.watchCancel()
		w.watchCancel = nil
	}
}

// sleepCtx waits d unless ctx ends first (false).
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// liveRefresh re-fetches the visible pages reflecting at least change minSeq and swaps them
// in at once, keeping the scroll position and the selected item. Always reports to done.
func (w *FileSearchWindow) liveRefresh(seq, minSeq uint64, done chan<- fsRefreshDone) {
	if w.disposed || w.searchSeq != seq || w.loading || w.opts.Engine == nil {
		done <- fsRefreshDone{}
		return
	}
	if !w.shown() {
		done <- fsRefreshDone{hidden: true}
		return
	}
	top := max(0, int(w.scroller.Offset()/fsRowH))
	bottom := max(top, int((w.scroller.Offset()+w.listRect.H)/fsRowH))
	first, last := top/fsPageSize, bottom/fsPageSize
	gen, cur, listID := w.pageGen, w.cur, uint32(w.listID)
	go func() {
		t0 := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		pages := map[int][]launcher.Item{}
		var meta filesearch.SearchResult
		for p := first; p <= last; p++ {
			items, m, err := w.opts.Engine.SearchFilesPage(ctx, cur.q, cur.sf, cur.sa, uint32(p*fsPageSize), fsPageSize, listID, minSeq)
			if err != nil {
				done <- fsRefreshDone{took: time.Since(t0)}
				return
			}
			if p > first && m.ListID != meta.ListID {
				clear(pages) // pages of different lists don't mix
			}
			meta, pages[p] = m, items
			// Later pages come from the same list (or cache) as this one.
			listID, minSeq = uint32(m.ListID), max(minSeq, m.ChangeSeq)
			if p*fsPageSize+len(items) >= int(m.TotalHits) {
				break
			}
		}
		took := time.Since(t0)
		Post(func() {
			w.applyLiveRefresh(seq, gen, cur, pages, meta)
			done <- fsRefreshDone{seq: meta.ChangeSeq, took: took, partly: meta.SyncState == filesearch.SyncBuilding}
		})
	}()
}

func (w *FileSearchWindow) applyLiveRefresh(seq, gen uint64, cur fsQuery, pages map[int][]launcher.Item, meta filesearch.SearchResult) {
	if w.disposed || w.searchSeq != seq || w.pageGen != gen || w.cur != cur || w.loading {
		return
	}
	prevKey := ""
	if it, ok := w.itemAt(w.selected); ok {
		prevKey = it.Key
	}
	w.pageGen++
	w.pages = make(map[int]*fsPage, len(pages))
	rows := 0
	for p, items := range pages {
		w.useTick++
		w.pages[p] = &fsPage{items: items, disp: buildRowDisplay(items, cur.raw, !meta.UsingFallback), used: w.useTick}
		rows = max(rows, p*fsPageSize+len(items))
	}
	w.pending = map[int]bool{}
	w.listID = meta.ListID
	w.listSeq = meta.ChangeSeq
	w.rowsTotal = max(int(meta.TotalHits), rows)
	w.totalHits = meta.TotalHits
	w.syncState = meta.SyncState
	// Keep the selected item selected where it moved to; a removed one hands its row over.
	if prevKey != "" {
		for p, pg := range w.pages {
			for j, it := range pg.items {
				if it.Key == prevKey {
					w.selected = p*fsPageSize + j
				}
			}
		}
	}
	w.selected = min(w.selected, max(0, w.rowsTotal-1))
	w.scroller.SetBounds(float32(w.rowsTotal)*fsRowH, w.listRect.H)
	if it, ok := w.itemAt(w.selected); w.showPreview && (!ok || it.Key != prevKey) {
		w.refreshPreview()
	}
	if w.shown() {
		w.win.Invalidate()
	}
}

// maybeLoadMorePage fetches the pages around the viewport and the selection.
func (w *FileSearchWindow) maybeLoadMorePage() {
	top := int(w.scroller.Offset() / fsRowH)
	bottom := int((w.scroller.Offset()+w.listRect.H)/fsRowH) + 1
	w.ensurePages(w.selected, w.selected)
	w.ensurePages(top-fsPageSize/6, bottom+fsPageSize/6)
}

func (w *FileSearchWindow) computePreviewWidth(winW float32) float32 {
	if !w.showPreview || winW < 580 {
		return 0
	}
	minPrev := float32(220)
	maxPrev := max(minPrev, winW-320)
	pw := w.previewWidth
	if pw <= 0 {
		pw = max(320, min(430, winW*0.37))
	}
	return max(minPrev, min(maxPrev, pw))
}

func (w *FileSearchWindow) hitSplitter(x, y float32) bool {
	return w.showPreview && w.splitterX > 0 &&
		x >= w.splitterX-5 && x <= w.splitterX+5 &&
		y >= w.splitterTop && y <= w.splitterBottom
}

func (w *FileSearchWindow) closePreview() {
	if !w.showPreview {
		return
	}
	w.showPreview = false
	w.hoverSplitter = false
	w.dragSplitter = false
	w.previewKey = ""
	w.clearPreviewBitmap()
	if w.previewEd != nil {
		w.previewEd.ClearSelection()
		if w.previewEd.Focused() {
			w.focusSearchBox(theme.Current())
		}
	}
	w.tooltip.Dismiss()
	if w.win != nil {
		w.win.Invalidate()
	}
}

func (w *FileSearchWindow) togglePreview() {
	if w.showPreview {
		w.closePreview()
		return
	}
	w.showPreview = true
	w.refreshPreview()
	if w.win != nil {
		w.win.Invalidate()
	}
}

func (w *FileSearchWindow) clearPreviewBitmap() {
	w.previewImg.Clear()
}

func (w *FileSearchWindow) desiredPreviewThumbDim() int {
	scale := float32(1)
	if w.win != nil && w.win.DPI() > 0 {
		scale = float32(w.win.DPI()) / 96.0
	}
	pw := w.previewRect.W
	if pw <= 0 && w.win != nil {
		pw = w.computePreviewWidth(w.viewW())
	}
	ph := w.previewRect.H - 170
	dim := int(math.Ceil(float64(max(pw-32, ph) * scale)))
	if dim < 420 {
		dim = 420
	}
	if dim > 1400 {
		dim = 1400
	}
	return dim
}

func (w *FileSearchWindow) maybeUpgradePreviewImageResolution() {
	if !w.showPreview || w.preview == nil || w.preview.Kind != launcher.PreviewImage {
		return
	}
	if w.previewImg.NeedsHigherRes(w.desiredPreviewThumbDim()) {
		w.refreshPreviewNow(true)
	}
}

func (w *FileSearchWindow) schedulePreviewRefresh(delay time.Duration) {
	if w.previewTimer != nil {
		w.previewTimer.Stop()
	}
	w.previewReqSeq++
	seq := w.previewReqSeq
	w.previewTimer = time.AfterFunc(delay, func() {
		Post(func() {
			if w.disposed || w.previewReqSeq != seq || !w.showPreview {
				return
			}
			w.refreshPreviewNow(false)
		})
	})
}

func (w *FileSearchWindow) refreshPreview() {
	if w.previewTimer != nil {
		w.previewTimer.Stop()
		w.previewTimer = nil
	}
	w.refreshPreviewNow(false)
}

func (w *FileSearchWindow) refreshPreviewNow(force bool) {
	it, ok := w.itemAt(w.selected)
	if !ok {
		w.preview = nil
		w.previewKey = ""
		w.clearPreviewBitmap()
		if w.previewEd != nil {
			w.previewEd.SetText("")
		}
		w.onPreviewTextChanged()
		return
	}
	if !force && it.Key == w.previewKey && w.preview != nil {
		return
	}
	w.previewKey = it.Key
	w.previewReqSeq++
	reqSeq := w.previewReqSeq
	maxDim := w.desiredPreviewThumbDim()

	itemCopy := it
	go func() {
		p := launcher.BuildFilePreview(itemCopy.CopyFilePath, itemCopy.IsDir, itemCopy.FileSize)
		var thumb *image.NRGBA
		var ow, oh int
		if p != nil && p.Kind == launcher.PreviewImage && p.ImagePath != "" {
			thumb, ow, oh = loadPreviewThumbnailWithDims(p.ImagePath, maxDim)
		}
		Post(func() {
			if w.disposed || w.previewReqSeq != reqSeq {
				return
			}
			w.preview = p
			w.previewImg.SetCPU(thumb, ow, oh, maxDim)
			if w.previewEd != nil {
				w.previewEd.ClearSelection()
				if p != nil && (p.Kind == launcher.PreviewCode || p.Kind == launcher.PreviewText) {
					w.previewEd.SetMonospace(p.Kind == launcher.PreviewCode)
					if p.Kind == launcher.PreviewCode {
						w.previewEd.SetFontSize(11.5)
					} else {
						w.previewEd.SetFontSize(12.2)
					}
					w.previewEd.SetText(p.Body)
					w.previewEd.ScrollToTop()
				} else {
					w.previewEd.SetText("")
					if w.previewEd.Focused() {
						w.focusSearchBox(theme.Current())
					}
				}
			}
			w.onPreviewTextChanged()
			if w.shown() {
				w.win.Invalidate()
			}
		})
	}()
}

func (w *FileSearchWindow) moveSelection(delta int) {
	if w.rowCount() == 0 {
		return
	}
	w.selected = max(0, min(w.rowCount()-1, w.selected+delta))
	top := float32(w.selected * fsRowH)
	w.scroller.EnsureVisible(top, top+fsRowH, true, time.Now(), theme.Current().ReducedMotion)
	w.maybeLoadMorePage()
	if w.showPreview {
		w.schedulePreviewRefresh(75 * time.Millisecond)
	}
	if w.win != nil {
		w.win.Invalidate()
	}
}

func (w *FileSearchWindow) cycleSort() {
	switch w.sortField {
	case filesearch.SortRelevance:
		w.sortField, w.sortAsc = filesearch.SortName, true
	case filesearch.SortName:
		w.sortField, w.sortAsc = filesearch.SortPath, true
	case filesearch.SortPath:
		w.sortField, w.sortAsc = filesearch.SortSize, false
	case filesearch.SortSize:
		w.sortField, w.sortAsc = filesearch.SortMtime, false
	default:
		w.sortField, w.sortAsc = filesearch.SortRelevance, true
	}
	w.scroller.SetImmediate(0)
	w.runSearch()
}

func (w *FileSearchWindow) toggleColumnSort(field filesearch.SortField) {
	// On an empty browse query with Relevance selected, the UI displays Mtime DESC;
	// clicking the Mtime column should immediately flip to Mtime ASC instead of no-oping.
	effectiveField := w.sortField
	effectiveAsc := w.sortAsc
	if w.effectiveQuery() == "" && effectiveField == filesearch.SortRelevance {
		effectiveField, effectiveAsc = filesearch.SortMtime, false
	}
	if effectiveField == field {
		w.sortField = field
		w.sortAsc = !effectiveAsc
	} else {
		w.sortField = field
		w.sortAsc = (field == filesearch.SortName || field == filesearch.SortPath)
	}
	w.scroller.SetImmediate(0)
	w.runSearch()
}

func (w *FileSearchWindow) executeSelected(secondary bool) {
	it, ok := w.itemAt(w.selected)
	if !ok {
		return
	}
	fn := it.Primary
	if secondary && it.Secondary != nil {
		fn = it.Secondary
	}
	if fn == nil {
		return
	}
	res := fn()
	w.dispatchResult(res)
}

func (w *FileSearchWindow) copySelected(pathOnly bool) {
	it, ok := w.itemAt(w.selected)
	if !ok {
		return
	}
	if pathOnly {
		w.dispatchResult(launcher.ActionResult{CopyText: it.CopyFilePath, Toast: i18n.Tr("已复制路径")})
	} else {
		w.dispatchResult(launcher.ActionResult{CopyFile: it.CopyFilePath, Toast: i18n.Tr("已复制文件")})
	}
}

func (w *FileSearchWindow) dispatchResult(res launcher.ActionResult) {
	if res.OpenShortcutReg != nil && w.opts.OnOpenShortcutReg != nil {
		w.opts.OnOpenShortcutReg(res.OpenShortcutReg)
		return
	}
	// Do NOT auto-hide the secondary File Search window on copy/reveal/toast!
	res.Hide = false
	if w.opts.OnActionResult != nil {
		w.opts.OnActionResult(res)
	}
}

func (w *FileSearchWindow) openContextMenu(idx int, anchorPx image.Point) {
	it, ok := w.itemAt(idx)
	if !ok || len(it.Actions) == 0 {
		return
	}
	items := make([]widget.MenuItem, 0, len(it.Actions))
	for i, act := range it.Actions {
		a := act
		items = append(items, widget.MenuItem{
			Text:     a.Label,
			Shortcut: a.Shortcut,
			Primary:  i == 0,
			Danger:   a.Danger,
			OnClick: func() {
				if a.Run == nil {
					return
				}
				res := a.Run()
				w.dispatchResult(res)
				if a.ID == "recycle" && res.Err == nil {
					w.runSearch()
				}
			},
		})
	}
	_ = widget.ShowPopupMenu(anchorPx, items, func() {
		Post(func() {
			if w.embed == nil || w.embed.onMenuClose != nil {
				w.menuClosed()
				return
			}
			if w.shown() {
				w.win.Activate()
				w.win.Invalidate()
			}
		})
	})
}

func (w *FileSearchWindow) handleEscape() {
	if widget.IsMenuOpen() {
		widget.DismissActiveMenu()
		return
	}
	if w.previewEd != nil && w.previewEd.Focused() {
		if w.previewEd.HasSelection() {
			w.previewEd.ClearSelection()
		} else {
			w.focusSearchBox(theme.Current())
		}
		if w.win != nil {
			w.win.Invalidate()
		}
		return
	}
	if strings.TrimSpace(w.ed.Text()) != "" || w.activeFilter != 0 {
		w.ed.SetText("")
		w.activeFilter = 0
		w.runSearch()
		return
	}
	w.closeOrReturn()
}

func (w *FileSearchWindow) openPreviewContextMenu(anchorPx image.Point) {
	var extra []widget.MenuItem
	if w.previewFindPath() != "" {
		extra = append(extra, widget.MenuItem{
			Text: i18n.Tr("在预览中查找"), Shortcut: "Ctrl+F",
			OnClick: func() { w.openFind() },
		})
	}
	var onClose func()
	if w.embed == nil || w.embed.onMenuClose != nil {
		onClose = w.menuClosed
	}
	showPreviewTextContextMenu(w.win, w.previewEd, anchorPx, onClose, extra...)
}

func (w *FileSearchWindow) handleEvent(ev host.Event) {
	th := theme.Current()
	now := time.Now()

	switch ev.Kind {
	case host.EventDeactivate:
		w.onExternalBlur()
		return

	case host.EventResize, host.EventDPIChange:
		w.win.Invalidate()
		return

	case host.EventCaptureLost:
		w.dragRowIdx = -1
		w.dragRowActive = false
		if w.dragSplitter {
			w.dragSplitter = false
			w.hoverSplitter = false
			w.win.Invalidate()
		}
		w.endColumnDrag()
		return

	case host.EventKeyDown:
		// Window-level shortcuts active regardless of whether search or preview has focus
		if ev.Mods.Alt && !ev.Mods.Ctrl && ev.VK == win.VK_LEFT && w.fromLauncher {
			w.closeOrReturn()
			return
		}
		if ev.Mods.Ctrl && !ev.Mods.Alt {
			switch ev.VK {
			case 'T':
				if w.embed == nil {
					w.togglePin()
					return
				}
			case 'P':
				w.togglePreview()
				return
			case 'F', 'L':
				if ev.VK == 'F' && w.wantsPreviewFind() {
					w.openFind()
					return
				}
				w.focusSearchBox(th)
				w.ed.SelectAll()
				w.win.Invalidate()
				return
			}
		}
		if ev.VK == win.VK_F3 && w.find.open && !ev.Mods.Ctrl && !ev.Mods.Alt {
			w.stepFind(findStep(ev.Mods.Shift))
			return
		}

		// The preview's find bar keeps the keys while it has the keyboard.
		if w.find.ed.Focused() {
			switch {
			case ev.VK == win.VK_ESCAPE:
				w.closeFind()
			case ev.VK == win.VK_RETURN && !w.find.ed.IMEComposing():
				w.stepFind(findStep(ev.Mods.Shift))
			default:
				if _, dirty := w.find.ed.HandleEvent(w.win, ev, th); dirty {
					w.win.Invalidate()
				}
			}
			return
		}

		// When preview text viewer has focus, route selection/copy/scroll keys directly to it
		if w.previewEd != nil && w.previewEd.Focused() {
			if ev.VK == win.VK_ESCAPE {
				w.handleEscape()
				return
			}
			if consumed, dirty := w.previewEd.HandleEvent(w.win, ev, th); consumed || dirty {
				if dirty {
					w.win.Invalidate()
				}
				return
			}
		}

		if !w.ed.IMEComposing() {
			switch ev.VK {
			case win.VK_ESCAPE:
				if w.delConfirmKey != "" {
					w.delConfirmKey = ""
					w.win.Invalidate()
					return
				}
				w.handleEscape()
				return
			case win.VK_DOWN:
				w.delConfirmKey = ""
				w.moveSelection(1)
				return
			case win.VK_UP:
				w.delConfirmKey = ""
				w.moveSelection(-1)
				return
			case win.VK_NEXT:
				w.delConfirmKey = ""
				w.moveSelection(max(1, int(w.listRect.H)/fsRowH-1))
				return
			case win.VK_PRIOR:
				w.delConfirmKey = ""
				w.moveSelection(-max(1, int(w.listRect.H)/fsRowH-1))
				return
			case win.VK_HOME:
				if (ev.Mods.Ctrl || w.ed.Len() == 0) && w.rowCount() > 0 {
					w.delConfirmKey = ""
					w.moveSelection(-w.selected)
					return
				}
			case win.VK_END:
				if (ev.Mods.Ctrl || w.ed.Len() == 0) && w.rowCount() > 0 {
					w.delConfirmKey = ""
					w.moveSelection(w.rowCount() - 1 - w.selected)
					return
				}
			case win.VK_F5:
				w.delConfirmKey = ""
				w.refreshIndexStatusAsync()
				w.runSearch()
				return
			case win.VK_DELETE:
				if it, ok := w.itemAt(w.selected); ok && !w.ed.HasSelection() && w.ed.CaretAtEnd() {
					if it.CopyFilePath != "" {
						if w.delConfirmKey == it.Key && now.Before(w.delConfirmEnd) {
							w.delConfirmKey = ""
							target := it.CopyFilePath
							title := it.Title
							go func() {
								err := save.RecycleFile(target)
								Post(func() {
									if w.disposed {
										return
									}
									if err != nil {
										w.dispatchResult(launcher.ActionResult{Err: err})
										return
									}
									w.dispatchResult(launcher.ActionResult{Toast: i18n.Trf("已移入回收站：%s", title)})
									w.runSearch()
								})
							}()
						} else {
							w.delConfirmKey = it.Key
							w.delConfirmEnd = now.Add(3500 * time.Millisecond)
							w.dispatchResult(launcher.ActionResult{Toast: i18n.Trf("再次按 Delete 将「%s」移入回收站", it.Title)})
						}
						return
					}
				}
			case win.VK_RETURN:
				if it, ok := w.itemAt(w.selected); ok && ev.Mods.Alt && !ev.Mods.Ctrl {
					if p := it.CopyFilePath; p != "" {
						launcher.ShellShowProperties(p)
					}
					return
				}
				w.executeSelected(ev.Mods.Ctrl)
				return
			case win.VK_TAB:
				if _, ok := w.itemAt(w.selected); ok {
					w.openContextMenu(w.selected, w.selectedMenuAnchorPx())
				}
				return
			}
			if ev.Mods.Ctrl && !ev.Mods.Alt && ev.VK == 'C' && !w.ed.HasSelection() {
				w.copySelected(ev.Mods.Shift)
				return
			}
		}
		if _, dirty := w.ed.HandleEvent(w.win, ev, th); dirty {
			w.win.Invalidate()
		}
		return

	case host.EventChar, host.EventIMEStart, host.EventIMEUpdate, host.EventIMECommit, host.EventIMEEnd:
		if w.find.ed.Focused() {
			if _, dirty := w.find.ed.HandleEvent(w.win, ev, th); dirty {
				w.win.Invalidate()
			}
			return
		}
		if w.previewEd != nil && w.previewEd.Focused() {
			if ev.Kind == host.EventChar && (ev.Mods.Ctrl || ev.Mods.Alt || ev.Rune < 0x20 || ev.Rune == 0x7F) {
				return
			}
			// Seamlessly glide focus back to search box when the user starts typing a new query
			w.focusSearchBox(th)
		}
		if _, dirty := w.ed.HandleEvent(w.win, ev, th); dirty {
			w.win.Invalidate()
		}
		return

	case host.EventMouseWheel:
		if w.showPreview && w.previewEd != nil && !w.previewEd.Bounds().Empty() && w.previewEd.Bounds().Contains(ev.X, ev.Y) {
			if _, dirty := w.previewEd.HandleEvent(w.win, ev, th); dirty {
				w.win.Invalidate()
			}
			return
		}
		if w.listRect.Contains(ev.X, ev.Y) {
			w.scroller.OnWheel(ev.WheelDelta, host.WheelScrollLines(), now, th.ReducedMotion)
			w.maybeLoadMorePage()
			w.win.Invalidate()
		}
		return
	}

	// Handle active splitter resize drag across the entire window
	if w.dragSplitter {
		switch ev.Kind {
		case host.EventMouseMove:
			winW := w.viewW()
			rawW := winW - (ev.X - w.dragGrabOffset)
			if rawW < 120 {
				// Dragged all the way to the right edge: snap preview closed cleanly.
				w.dragSplitter = false
				w.hoverSplitter = false
				w.win.ReleaseCapture()
				w.closePreview()
				return
			}
			minPrev := float32(220)
			maxPrev := max(minPrev, winW-320)
			clamped := max(minPrev, min(maxPrev, rawW))
			// Quantize to 4 DIP steps during drag so DirectWrite layout cache isn't invalidated every 1px.
			quant := float32(math.Round(float64(clamped)/4.0) * 4.0)
			quant = max(minPrev, min(maxPrev, quant))
			if quant != w.previewWidth {
				w.previewWidth = quant
				w.win.Invalidate()
			}
			w.win.SetCursor(host.CursorSizeWE)
			return
		case host.EventMouseUp:
			if ev.Button == host.ButtonLeft {
				w.dragSplitter = false
				w.win.ReleaseCapture()
				w.maybeUpgradePreviewImageResolution()
				w.win.Invalidate()
				return
			}
		case host.EventMouseLeave:
			return
		}
	}

	// A header divider being dragged follows the pointer across the whole window.
	if w.dragDiv != 0 {
		switch ev.Kind {
		case host.EventMouseMove:
			w.dragColumn(ev.X)
			return
		case host.EventMouseUp:
			if ev.Button == host.ButtonLeft {
				w.endColumnDrag()
				return
			}
		case host.EventMouseLeave:
			return
		}
	}

	// Keep active drag-selection inside preview box smooth even when pointer leaves its bounds
	if w.find.ed.Dragging() && (ev.Kind == host.EventMouseMove || ev.Kind == host.EventMouseUp) {
		if _, dirty := w.find.ed.HandleEvent(w.win, ev, th); dirty {
			w.win.Invalidate()
		}
		return
	}
	if w.previewEd != nil && w.previewEd.Dragging() && (ev.Kind == host.EventMouseMove || ev.Kind == host.EventMouseUp) {
		if _, dirty := w.previewEd.HandleEvent(w.win, ev, th); dirty {
			w.win.Invalidate()
		}
		return
	}

	// Chrome & Preview buttons
	dirty := false
	for _, bt := range w.allButtons() {
		if bt.Bounds.Empty() {
			continue
		}
		c, d := bt.HandleEvent(w.win, ev, th)
		if d {
			dirty = true
		}
		if c {
			if ev.Kind == host.EventMouseMove {
				if w.hovered != -1 || w.hoverFilter != -1 || w.hoverCol != 0 || w.hoverDiv != 0 || w.hoverSort || w.hoverInst || w.hoverSplitter {
					w.hovered = -1
					w.hoverFilter = -1
					w.hoverCol = 0
					w.hoverDiv = 0
					w.hoverSort = false
					w.hoverInst = false
					w.hoverSplitter = false
					dirty = true
				}
				w.updateChromeTooltip(ev.X, ev.Y, now)
			} else if ev.Kind == host.EventMouseDown {
				w.tooltip.Dismiss()
				dirty = true
			}
			if dirty {
				w.win.Invalidate()
			}
			return
		}
	}

	switch ev.Kind {
	case host.EventMouseMove:
		// Native Win32 OLE drag-out when left-dragging a file row past 6 DIP threshold
		if it, ok := w.itemAt(w.dragRowIdx); ok && w.dragRowActive {
			dx := ev.X - w.dragStartX
			dy := ev.Y - w.dragStartY
			if dx*dx+dy*dy >= 36 {
				p := it.CopyFilePath
				w.dragRowActive = false
				w.dragRowIdx = -1
				if p != "" {
					w.oleDragging = true
					viewer.StartOLEFileDragOut([]string{p})
					w.oleDragging = false
				}
				return
			}
		}
		if consumed, d := w.scroller.HandlePointer(1, false, ev.X, ev.Y, w.listRect, now, th.ReducedMotion, func(cap bool) {
			if cap {
				w.win.SetCapture()
			} else {
				w.win.ReleaseCapture()
			}
		}); consumed || d {
			w.maybeLoadMorePage()
			w.win.Invalidate()
			if consumed {
				return
			}
		}
		w.updateHover(ev.X, ev.Y, now)
		if w.showPreview && w.previewEd != nil && !w.previewEd.Bounds().Empty() {
			if _, d := w.previewEd.HandleEvent(w.win, ev, th); d {
				dirty = true
			}
		}
		if !w.find.ed.Bounds().Empty() {
			if _, d := w.find.ed.HandleEvent(w.win, ev, th); d {
				dirty = true
			}
		}
		if _, d := w.ed.HandleEvent(w.win, ev, th); d {
			dirty = true
		}
		if tip, r, ok := w.ed.TrailingTip(); ok && r.Contains(ev.X, ev.Y) {
			w.setTip(tip, r, now)
		}

	case host.EventMouseLeave:
		w.dismissTip()
		_, d := w.scroller.HandlePointer(2, false, ev.X, ev.Y, w.listRect, now, th.ReducedMotion, nil)
		if d || w.hovered != -1 || w.hoverFilter != -1 || w.hoverCol != 0 || w.hoverDiv != 0 || w.hoverSort || w.hoverInst || w.hoverSplitter {
			w.hovered = -1
			w.hoverFilter = -1
			w.hoverCol = 0
			w.hoverDiv = 0
			w.hoverSort = false
			w.hoverInst = false
			w.hoverSplitter = false
			dirty = true
		}
		if w.previewEd != nil {
			if _, pvD := w.previewEd.HandleEvent(w.win, ev, th); pvD {
				dirty = true
			}
		}
		if _, fD := w.find.ed.HandleEvent(w.win, ev, th); fD {
			dirty = true
		}
		if _, edD := w.ed.HandleEvent(w.win, ev, th); edD {
			dirty = true
		}

	case host.EventMouseDown:
		w.tooltip.Dismiss()
		if ev.Button == host.ButtonLeft && w.hitSplitter(ev.X, ev.Y) {
			w.dragSplitter = true
			w.dragGrabOffset = ev.X - w.splitterX
			w.hoverSplitter = true
			w.win.SetCapture()
			w.win.SetCursor(host.CursorSizeWE)
			w.win.Invalidate()
			return
		}
		if ev.Button == host.ButtonLeft {
			if div := w.hitColumnDivider(ev.X, ev.Y); div != 0 {
				w.beginColumnDrag(div, ev.X)
				return
			}
		}
		if consumed, d := w.scroller.HandlePointer(3, ev.Button == host.ButtonLeft, ev.X, ev.Y, w.listRect, now, th.ReducedMotion, func(cap bool) {
			if cap {
				w.win.SetCapture()
			} else {
				w.win.ReleaseCapture()
			}
		}); consumed {
			if d {
				w.win.Invalidate()
			}
			return
		}
		if fb := w.find.ed.Bounds(); !fb.Empty() && fb.Contains(ev.X, ev.Y) {
			w.focusFind(th)
			if _, d := w.find.ed.HandleEvent(w.win, ev, th); d {
				w.win.Invalidate()
			}
			return
		}
		// Click inside selectable preview text box
		if w.showPreview && w.previewEd != nil && !w.previewEd.Bounds().Empty() && w.previewEd.Bounds().Contains(ev.X, ev.Y) {
			w.focusPreview(th)
			if ev.Button == host.ButtonRight {
				w.win.Invalidate()
				w.openPreviewContextMenu(host.CursorPos())
				return
			}
			if _, d := w.previewEd.HandleEvent(w.win, ev, th); d {
				w.win.Invalidate()
			}
			return
		}
		if ev.Button == host.ButtonLeft {
			for i, r := range w.filterRects {
				if r.Contains(ev.X, ev.Y) {
					w.focusSearchBox(th)
					w.activeFilter = i
					w.runSearch()
					return
				}
			}
			if !w.sortRect.Empty() && w.sortRect.Contains(ev.X, ev.Y) {
				w.focusSearchBox(th)
				w.cycleSort()
				return
			}
			if !w.installR.Empty() && w.installR.Contains(ev.X, ev.Y) {
				if w.opts.OnInstallService != nil {
					w.opts.OnInstallService()
				}
				return
			}
			if w.colNameR.Contains(ev.X, ev.Y) {
				w.focusSearchBox(th)
				w.toggleColumnSort(filesearch.SortName)
				return
			}
			if w.colPathR.Contains(ev.X, ev.Y) {
				w.focusSearchBox(th)
				w.toggleColumnSort(filesearch.SortPath)
				return
			}
			if w.colSizeR.Contains(ev.X, ev.Y) {
				w.focusSearchBox(th)
				w.toggleColumnSort(filesearch.SortSize)
				return
			}
			if w.colMtimeR.Contains(ev.X, ev.Y) {
				w.focusSearchBox(th)
				w.toggleColumnSort(filesearch.SortMtime)
				return
			}
			if idx := w.hitRow(ev.X, ev.Y); idx >= 0 {
				w.focusSearchBox(th)
				w.selected = idx
				w.delConfirmKey = ""
				w.dragRowIdx = idx
				w.dragStartX = ev.X
				w.dragStartY = ev.Y
				w.dragRowActive = true
				if w.showPreview {
					w.refreshPreview()
				}
				w.win.Invalidate()
				return
			}
		} else if ev.Button == host.ButtonRight {
			if idx := w.hitRow(ev.X, ev.Y); idx >= 0 {
				w.focusSearchBox(th)
				w.selected = idx
				if w.showPreview {
					w.refreshPreview()
				}
				w.win.Invalidate()
				w.openContextMenu(idx, host.CursorPos())
				return
			}
		}
		if w.ed.Bounds().Contains(ev.X, ev.Y) {
			w.focusSearchBox(th)
		}
		if _, d := w.ed.HandleEvent(w.win, ev, th); d {
			dirty = true
		}

	case host.EventMouseDoubleClick:
		if ev.Button == host.ButtonLeft {
			if w.hitSplitter(ev.X, ev.Y) {
				w.previewWidth = 0 // double-click divider restores balanced 37% ratio
				w.maybeUpgradePreviewImageResolution()
				w.win.Invalidate()
				return
			}
			if div := w.hitColumnDivider(ev.X, ev.Y); div != 0 {
				w.fitColumns(div)
				return
			}
			if fb := w.find.ed.Bounds(); !fb.Empty() && fb.Contains(ev.X, ev.Y) {
				if _, d := w.find.ed.HandleEvent(w.win, ev, th); d {
					w.win.Invalidate()
				}
				return
			}
			if w.showPreview && w.previewEd != nil && !w.previewEd.Bounds().Empty() && w.previewEd.Bounds().Contains(ev.X, ev.Y) {
				w.focusPreview(th)
				if _, d := w.previewEd.HandleEvent(w.win, ev, th); d {
					w.win.Invalidate()
				}
				return
			}
			if idx := w.hitRow(ev.X, ev.Y); idx >= 0 {
				w.selected = idx
				w.executeSelected(ev.Mods.Ctrl)
				return
			}
		}
		if _, d := w.ed.HandleEvent(w.win, ev, th); d {
			dirty = true
		}

	case host.EventMouseUp:
		w.dragRowIdx = -1
		w.dragRowActive = false
		if consumed, d := w.scroller.HandlePointer(4, ev.Button == host.ButtonLeft, ev.X, ev.Y, w.listRect, now, th.ReducedMotion, func(cap bool) {
			if cap {
				w.win.SetCapture()
			} else {
				w.win.ReleaseCapture()
			}
		}); consumed || d {
			w.maybeLoadMorePage()
			w.win.Invalidate()
			if consumed {
				return
			}
		}
		if w.previewEd != nil {
			if _, d := w.previewEd.HandleEvent(w.win, ev, th); d {
				dirty = true
			}
		}
		if _, d := w.find.ed.HandleEvent(w.win, ev, th); d {
			dirty = true
		}
		if _, d := w.ed.HandleEvent(w.win, ev, th); d {
			dirty = true
		}
	}

	if dirty {
		w.win.Invalidate()
	}
}

func (w *FileSearchWindow) allButtons() []*widget.Button {
	return append([]*widget.Button{
		&w.backBt, &w.prevTogBt, &w.pinBt, &w.minBt, &w.maxBt, &w.closeBt,
		&w.previewViewBt, &w.previewPinBt,
	}, w.findButtons()...)
}

func (w *FileSearchWindow) hitRow(x, y float32) int {
	if !w.listRect.Contains(x, y) || w.rowCount() == 0 {
		return -1
	}
	relY := y - w.listRect.Y + w.scroller.Offset()
	if relY < 0 {
		return -1
	}
	idx := int(relY) / fsRowH
	if idx < 0 || idx >= w.rowCount() {
		return -1
	}
	return idx
}

func (w *FileSearchWindow) selectedMenuAnchorPx() image.Point {
	bounds := w.win.BoundsPx()
	scale := float32(w.win.DPI()) / 96.0
	if scale <= 0 {
		scale = 1
	}
	rowY := w.listRect.Y + float32(w.selected*fsRowH) - w.scroller.Offset() + fsRowH*0.5
	rowY = max(w.listRect.Y+16, min(rowY, w.listRect.Bottom()-16))
	x := w.listRect.X + 220
	if w.embed != nil {
		x, rowY = x+w.embed.rect.X, rowY+w.embed.rect.Y
	}
	return image.Pt(
		bounds.Min.X+int(math.Round(float64(x*scale))),
		bounds.Min.Y+int(math.Round(float64(rowY*scale))),
	)
}

func (w *FileSearchWindow) updateChromeTooltip(x, y float32, now time.Time) {
	switch {
	case !w.backBt.Bounds.Empty() && w.backBt.Bounds.Contains(x, y):
		w.setTipWithShortcut(i18n.Tr("返回启动器"), "Alt+←", w.backBt.Bounds, now)
	case !w.prevTogBt.Bounds.Empty() && w.prevTogBt.Bounds.Contains(x, y):
		w.setTipWithShortcut(i18n.Tr("切换预览"), "Ctrl+P", w.prevTogBt.Bounds, now)
	case !w.pinBt.Bounds.Empty() && w.pinBt.Bounds.Contains(x, y):
		lbl := i18n.Tr("固定窗口（未固定时点击外部自动隐藏）")
		if w.pinned {
			lbl = i18n.Tr("取消固定置顶")
		}
		w.setTipWithShortcut(lbl, "Ctrl+T", w.pinBt.Bounds, now)
	case !w.minBt.Bounds.Empty() && w.minBt.Bounds.Contains(x, y):
		w.setTip(i18n.Tr("最小化"), w.minBt.Bounds, now)
	case !w.maxBt.Bounds.Empty() && w.maxBt.Bounds.Contains(x, y):
		lbl := i18n.Tr("最大化")
		if w.win != nil && w.win.Maximized() {
			lbl = i18n.Tr("还原")
		}
		w.setTip(lbl, w.maxBt.Bounds, now)
	case !w.closeBt.Bounds.Empty() && w.closeBt.Bounds.Contains(x, y):
		lbl := i18n.Tr("关闭")
		if w.fromLauncher {
			lbl = i18n.Tr("返回启动器")
		}
		w.setTip(lbl, w.closeBt.Bounds, now)
	case w.findTooltip(x, y, now):
	default:
		w.dismissTip()
	}
}

func (w *FileSearchWindow) updateHover(x, y float32, now time.Time) {
	w.updateChromeTooltip(x, y, now)

	newSplit := w.hitSplitter(x, y)
	newRow := w.hitRow(x, y)
	if newSplit {
		newRow = -1
	}
	newFlt := -1
	for i, r := range w.filterRects {
		if r.Contains(x, y) {
			newFlt = i
			break
		}
	}
	newDiv := 0
	if !newSplit {
		newDiv = w.hitColumnDivider(x, y)
	}
	newCol := 0
	switch {
	case newDiv != 0:
	case w.colNameR.Contains(x, y):
		newCol = 1
	case w.colPathR.Contains(x, y):
		newCol = 2
	case w.colSizeR.Contains(x, y):
		newCol = 3
	case w.colMtimeR.Contains(x, y):
		newCol = 4
	}
	newSort := !w.sortRect.Empty() && w.sortRect.Contains(x, y)
	newInst := !w.installR.Empty() && w.installR.Contains(x, y)

	if newSplit != w.hoverSplitter || newRow != w.hovered || newFlt != w.hoverFilter || newCol != w.hoverCol || newDiv != w.hoverDiv || newSort != w.hoverSort || newInst != w.hoverInst {
		w.hoverSplitter = newSplit
		w.hovered = newRow
		w.hoverFilter = newFlt
		w.hoverCol = newCol
		w.hoverDiv = newDiv
		w.hoverSort = newSort
		w.hoverInst = newInst
		w.win.Invalidate()
	}

	// Always update cursor accurately when moving across regions (avoids sticky IBeam/Hand/Resize cursors).
	inPrevEd := w.showPreview && w.previewEd != nil && !w.previewEd.Bounds().Empty() && w.previewEd.Bounds().Contains(x, y)
	if newSplit || newDiv != 0 {
		w.win.SetCursor(host.CursorSizeWE)
	} else if newRow >= 0 || newFlt >= 0 || newCol > 0 || newSort || newInst {
		w.win.SetCursor(host.CursorHand)
	} else if !inPrevEd && !w.ed.Bounds().Contains(x, y) {
		w.win.SetCursor(host.CursorArrow)
	}
}

func (w *FileSearchWindow) render(c *gfx.Canvas, now time.Time) bool {
	th := theme.Current()
	keep := w.renderView(c, c.Width(), c.Height(), now)
	if w.tooltip.Draw(c, th, now) {
		keep = true
	}
	return keep
}

// drawEmbedded draws the search as a page into r of its host window.
func (w *FileSearchWindow) drawEmbedded(c *gfx.Canvas, r gfx.Rect, now time.Time) bool {
	w.embed.rect = r
	w.ed.SetIMEOffset(r.X, r.Y)
	c.PushTransform(com.MatrixTranslation(r.X, r.Y))
	defer c.PopTransform()
	return w.renderView(c, r.W, r.H, now)
}

// drawEmbeddedOverlay draws the page's own tooltip only when it does not share the host's tooltip.
func (w *FileSearchWindow) drawEmbeddedOverlay(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	if w.embed != nil && w.embed.tooltip != nil {
		return false
	}
	return w.tooltip.DrawOffset(c, th, now, w.embed.rect.X, w.embed.rect.Y)
}

// handleEmbeddedEvent takes an event of the host window, in its coordinates.
func (w *FileSearchWindow) handleEmbeddedEvent(ev host.Event) {
	w.ed.SetIMEOffset(w.embed.rect.X, w.embed.rect.Y)
	w.find.ed.SetIMEOffset(w.embed.rect.X, w.embed.rect.Y)
	ev.X -= w.embed.rect.X
	ev.Y -= w.embed.rect.Y
	w.handleEvent(ev)
}

// activate shows the page: it searches again and takes the keyboard.
func (w *FileSearchWindow) activate() {
	if w.disposed || w.embed == nil {
		return
	}
	th := theme.Current()
	if w.embed.active {
		w.focusSearchBox(th)
		return
	}
	w.embed.active = true
	w.refreshLabels()
	w.loadColumns()
	w.refreshIndexStatusAsync()
	w.focusSearchBox(th)
	w.runSearch()
}

// deactivate hides the page: live updates stop and the keyboard goes back to the host.
func (w *FileSearchWindow) deactivate() {
	if w.embed == nil || !w.embed.active {
		return
	}
	w.embed.active = false
	w.hideInternal(false, true)
}

// resumeEmbedded brings back an embedded file search page after its host window auto-hid,
// keeping the loaded results, selection, scroll offset, and preview intact.
func (w *FileSearchWindow) resumeEmbedded() {
	if w.disposed || w.embed == nil {
		return
	}
	th := theme.Current()
	w.embed.active = true
	w.refreshLabels()
	w.loadColumns()
	w.refreshIndexStatusAsync()
	w.focusSearchBox(th)
	if w.rowCount() == 0 && len(w.pages) == 0 {
		w.runSearch()
	} else {
		w.startWatch()
		w.restorePreviewIfCleared()
	}
	if w.win != nil {
		w.win.Invalidate()
	}
}

// renderView draws the search into a width x height area at the canvas origin: on its own,
// the window's backdrop and title bar; then the search bar, filters, results, preview and footer.
func (w *FileSearchWindow) renderView(c *gfx.Canvas, width, height float32, now time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	keepAnim := false

	// Reset dynamic preview & splitter bounds each frame
	w.previewViewBt.Bounds = gfx.Rect{}
	w.previewPinBt.Bounds = gfx.Rect{}
	w.resetFindBounds()
	w.splitterX = 0
	if w.previewEd != nil {
		w.previewEd.SetBounds(gfx.Rect{})
	}

	searchY := float32(0)
	edge := w.edgeInset()
	searchW := width - 2*edge
	if w.embed != nil {
		// As a page, its preview toggle sits at the end of the search bar.
		searchW -= 44
		w.prevTogBt.Active = w.showPreview
		w.prevTogBt.Bounds = gfx.Rect{X: width - edge - 36, Y: searchY + 5, W: 36, H: fsSearchBarH - 10}
		if w.prevTogBt.Draw(c, th, now) {
			keepAnim = true
		}
	} else {
		keepAnim = w.drawWindowChrome(c, th, width, height, now)
		searchY = fsTitleBarH
	}

	// 2. Search Bar
	w.ed.SetBounds(gfx.Rect{X: edge, Y: searchY + 4, W: searchW, H: fsSearchBarH - 8})
	if w.ed.Draw(c, th, now) {
		keepAnim = true
	}

	// 3. Filter Chips & Sort Bar
	fltY := searchY + fsSearchBarH
	w.drawFilterBar(c, th, fltY, width)
	c.Line(max(edge-4, 0), fltY+fsFilterBarH, width-max(edge-4, 0), fltY+fsFilterBarH, pal.Stroke, 1, false)

	// 4. Split Body: Left Multi-Column File Table + Right Partial Preview Pane
	bodyTop := fltY + fsFilterBarH
	bodyH := max(0, height-bodyTop-fsFooterH)

	previewW := w.computePreviewWidth(width)
	leftW := width - previewW
	// Recessed column header bar for clear scroll-under hierarchy
	hdrBand := gfx.Rect{X: 1, Y: bodyTop, W: leftW - 1, H: fsColHeaderH}
	c.FillRect(hdrBand, pal.Layer.MulAlpha(0.36))
	// The list viewport reaches 2 DIP from the splitter so the scrollbar sits against it;
	// rows and header columns share its ContentRect so they stay aligned and clear of the
	// scrollbar gutter.
	w.listRect = gfx.Rect{X: 10, Y: bodyTop + fsColHeaderH, W: leftW - 12, H: max(0, bodyH-fsColHeaderH-4)}
	w.colHdrRect = gfx.Rect{X: 10, Y: bodyTop, W: motion.ContentRect(w.listRect).W, H: fsColHeaderH}
	w.scroller.SetBounds(float32(w.rowCount())*fsRowH, w.listRect.H)

	w.drawColumnHeader(c, th, w.colHdrRect)
	c.Line(1, w.colHdrRect.Bottom(), leftW, w.colHdrRect.Bottom(), pal.Stroke, 1, false)

	scrollOff, scrollAnim := w.scroller.Update(now)
	if scrollAnim {
		keepAnim = true
	}
	w.drawFileTable(c, th, w.listRect, scrollOff)

	if previewW > 0 {
		w.previewRect = gfx.Rect{X: leftW, Y: bodyTop, W: previewW, H: bodyH}
		w.splitterX = leftW
		w.splitterTop = bodyTop
		w.splitterBottom = bodyTop + bodyH
		// Distinct neutral inspector layer for right preview pane
		c.FillRect(w.previewRect, pal.Layer.MulAlpha(0.42))
		if w.drawPreviewPane(c, th, w.previewRect, now) {
			keepAnim = true
		}
		// Draggable vertical splitter hairline with active hover/drag highlight
		if w.dragSplitter {
			c.FillRect(gfx.Rect{X: leftW - 1, Y: bodyTop, W: 2.5, H: bodyH}, pal.Accent.WithAlpha(0.85))
		} else if w.hoverSplitter {
			c.FillRect(gfx.Rect{X: leftW - 1, Y: bodyTop, W: 2, H: bodyH}, pal.Accent.WithAlpha(0.55))
			gripY := bodyTop + (bodyH-32)*0.5
			c.FillRoundedRect(gfx.Rect{X: leftW - 1.5, Y: gripY, W: 3, H: 32}, 1.5, pal.Accent)
		} else {
			c.Line(leftW, bodyTop, leftW, bodyTop+bodyH, pal.Stroke, 1, false)
		}
	} else {
		w.previewRect = gfx.Rect{}
		w.splitterX = 0
	}

	// 5. Recessed Footer Status Bar (matches Quick Launcher visual language)
	footerY := height - fsFooterH
	c.FillRect(gfx.Rect{X: 1, Y: footerY, W: width - 2, H: fsFooterH - 1}, pal.Layer.MulAlpha(0.55))
	c.Line(0, footerY, width, footerY, pal.Stroke, 1, false)
	w.drawFooter(c, th, gfx.Rect{X: 0, Y: footerY, W: width, H: fsFooterH})
	return keepAnim
}

// edgeInset is the horizontal margin of the search and filter bars: a standalone window
// keeps one off its border, while a Workspace page sits flush with the page edges like
// every other page.
func (w *FileSearchWindow) edgeInset() float32 {
	if w.embed != nil {
		return 0
	}
	return 16
}

// drawWindowChrome draws the window's backdrop and title bar, when the search has a window
// of its own.
func (w *FileSearchWindow) drawWindowChrome(c *gfx.Canvas, th *theme.Theme, width, height float32, now time.Time) bool {
	pal := th.Palette
	keepAnim := false
	// Root Fluent backdrop
	if !th.Transparent {
		c.FillRect(gfx.Rect{W: width, H: height}, pal.WindowBg)
	} else {
		c.FillRect(gfx.Rect{W: width, H: height}, pal.WindowBg.WithAlpha(0.80))
	}
	c.StrokeRoundedRect(gfx.Rect{X: 0.5, Y: 0.5, W: width - 1, H: height - 1}, theme.RadiusWindow, pal.StrokeStrong, 1)

	// 1. Custom Fluent 2 Titlebar
	titleLeft := float32(16)
	// Start titlebar buttons at Y=6 to stay completely clear of the top 6 DIP Win32 resize border.
	if w.fromLauncher && w.opts.OnReturnToLauncher != nil {
		w.backBt.Bounds = gfx.Rect{X: 8, Y: 6, W: 32, H: 30}
		if w.backBt.Draw(c, th, now) {
			keepAnim = true
		}
		titleLeft = 44
	} else {
		w.backBt.Bounds = gfx.Rect{}
	}
	icons.Draw(c, icons.Search, gfx.Rect{X: titleLeft, Y: 13, W: 16, H: 16}, pal.Accent)
	c.DrawText(i18n.Tr("本地文件搜索"), gfx.Rect{X: titleLeft + 22, Y: 1, W: 220, H: fsTitleBarH}, gfx.TextStyle{
		Family: th.FontSans, Size: 13.5, Weight: 500, VAlign: gfx.VAlignCenter,
	}, pal.Ink)

	w.maxBt.Icon = icons.Maximize
	if w.win != nil && w.win.Maximized() {
		w.maxBt.Icon = icons.Restore
	}
	w.closeBt.Bounds = gfx.Rect{X: width - 42, Y: 6, W: 36, H: 30}
	w.maxBt.Bounds = gfx.Rect{X: width - 80, Y: 6, W: 36, H: 30}
	w.minBt.Bounds = gfx.Rect{X: width - 118, Y: 6, W: 36, H: 30}
	c.Line(width-124, 12, width-124, 30, pal.Stroke, 1, false)
	w.pinBt.Active = w.pinned
	if w.pinned {
		w.pinBt.Icon = icons.PinFilled
	} else {
		w.pinBt.Icon = icons.Pin
	}
	w.pinBt.Bounds = gfx.Rect{X: width - 166, Y: 6, W: 36, H: 30}
	w.prevTogBt.Active = w.showPreview
	w.prevTogBt.Bounds = gfx.Rect{X: width - 204, Y: 6, W: 36, H: 30}
	for _, bt := range []*widget.Button{&w.prevTogBt, &w.pinBt, &w.minBt, &w.maxBt, &w.closeBt} {
		if bt.Draw(c, th, now) {
			keepAnim = true
		}
	}
	return keepAnim
}

func (w *FileSearchWindow) drawFilterBar(c *gfx.Canvas, th *theme.Theme, y, width float32) {
	pal := th.Palette
	baseStyle := gfx.TextStyle{
		Family: th.FontSans, Size: 12, Weight: 500, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter,
	}
	activeStyle := baseStyle
	activeStyle.Weight = 600

	// Measure filter buttons with matching (100, 24) bounds so DrawText reuses the exact same cached DWrite layout.
	var textW [7]float32
	var widths [7]float32
	totalW := float32(6)
	for i, flt := range fileSearchFilters {
		st := baseStyle
		if w.activeFilter == i {
			st = activeStyle
		}
		tw, _ := c.Device().MeasureText(i18n.Tr(flt.labelZh), st, 100, 24)
		textW[i] = tw
		widths[i] = tw + 18
		totalW += widths[i] + 2
	}
	totalW += 2

	trackR := gfx.Rect{X: w.edgeInset(), Y: y + 4, W: totalW, H: 30}
	c.FillRoundedRect(trackR, 8, pal.Layer)
	c.StrokeRoundedRect(trackR, 8, pal.Stroke.MulAlpha(0.75), 1)

	x := trackR.X + 3
	for i, flt := range fileSearchFilters {
		lbl := i18n.Tr(flt.labelZh)
		r := gfx.Rect{X: x, Y: trackR.Y + 3, W: widths[i], H: 24}
		w.filterRects[i] = r

		active := w.activeFilter == i
		drawR := gfx.Rect{X: r.X + (r.W-textW[i])*0.5, Y: r.Y, W: 100, H: 24}
		if active {
			c.FillRoundedRect(r, 6, pal.LayerStrong)
			c.StrokeRoundedRect(r, 6, pal.StrokeStrong, 1)
			c.DrawText(lbl, drawR, activeStyle, pal.Ink)
		} else {
			if w.hoverFilter == i {
				c.FillRoundedRect(r, 6, pal.Hover)
			}
			c.DrawText(lbl, drawR, baseStyle, pal.Ink2)
		}
		x += widths[i] + 2
	}

	// Right sort cycle button
	var sortLbl string
	switch w.sortField {
	case filesearch.SortName:
		sortLbl = i18n.Tr("按文件名")
	case filesearch.SortPath:
		sortLbl = i18n.Tr("按路径")
	case filesearch.SortSize:
		sortLbl = i18n.Tr("按大小")
	case filesearch.SortMtime:
		sortLbl = i18n.Tr("按修改时间")
	default:
		sortLbl = i18n.Tr("按相关性")
	}
	if w.sortField != filesearch.SortRelevance {
		if w.sortAsc {
			sortLbl += " ↑"
		} else {
			sortLbl += " ↓"
		}
	}
	sw, _ := c.Device().MeasureText(sortLbl, baseStyle, 140, 24)
	pw := sw + 18
	sr := gfx.Rect{X: width - pw - w.edgeInset(), Y: y + 4, W: pw, H: 30}
	w.sortRect = sr
	bg := pal.Layer
	fg := pal.Ink2
	if w.hoverSort {
		bg = pal.ControlHover
		fg = pal.Ink
	}
	c.FillRoundedRect(sr, 7, bg)
	c.StrokeRoundedRect(sr, 7, pal.Stroke, 1)
	c.DrawText(sortLbl, gfx.Rect{X: sr.X + (sr.W-sw)*0.5, Y: sr.Y + 3, W: 140, H: 24}, baseStyle, fg)
}

func (w *FileSearchWindow) drawColumnHeader(c *gfx.Canvas, th *theme.Theme, r gfx.Rect) {
	pal := th.Palette
	nameR, pathR, sizeR, mtimeR := w.columnLayout(r)
	w.colNameR, w.colPathR, w.colSizeR, w.colMtimeR = nameR, pathR, sizeR, mtimeR

	activeField := w.sortField
	activeAsc := w.sortAsc
	if w.effectiveQuery() == "" && activeField == filesearch.SortRelevance {
		activeField, activeAsc = filesearch.SortMtime, false
	}

	drawCol := func(colID int, field filesearch.SortField, label string, rect gfx.Rect, align gfx.TextAlign) {
		isActive := activeField == field
		if w.hoverCol == colID {
			c.FillRoundedRect(rect.Inset(-3, 2), 4, pal.Hover)
		}
		txt := label
		col := pal.Ink3
		if isActive {
			if activeAsc {
				txt += " ↑"
			} else {
				txt += " ↓"
			}
			col = pal.Accent
		} else if w.hoverCol == colID {
			col = pal.Ink
		}
		c.DrawText(txt, rect, gfx.TextStyle{
			Family: th.FontSans, Size: 11.5, Weight: 500, Align: align, VAlign: gfx.VAlignCenter,
		}, col)
	}

	drawCol(1, filesearch.SortName, i18n.Tr("名称"), nameR, gfx.AlignLeading)
	drawCol(2, filesearch.SortPath, i18n.Tr("路径"), pathR, gfx.AlignLeading)
	drawCol(3, filesearch.SortSize, i18n.Tr("大小"), sizeR, gfx.AlignTrailing)
	drawCol(4, filesearch.SortMtime, i18n.Tr("修改时间"), mtimeR, gfx.AlignTrailing)
	w.drawColumnDividers(c, &pal, r)
}

func (w *FileSearchWindow) drawFileTable(c *gfx.Canvas, th *theme.Theme, rect gfx.Rect, scrollOff float32) {
	pal := th.Palette

	if w.rowCount() == 0 {
		msg := i18n.Tr("输入文件名开始搜索")
		sub := ""
		ic := icons.Search
		if w.loading {
			msg = i18n.Tr("正在搜索…")
		} else if w.effectiveQuery() != "" {
			msg = i18n.Tr("未找到匹配结果")
			ic = icons.Folder
			if w.activeFilter > 0 {
				sub = i18n.Tr("当前已按分类筛选，点击「全部」可查看所有结果")
			}
		}
		cx := rect.X + rect.W*0.5
		cy := rect.Y + rect.H*0.44
		c.FillCircle(cx, cy-22, 22, pal.Layer)
		c.StrokeRoundedRect(gfx.Rect{X: cx - 22, Y: cy - 44, W: 44, H: 44}, 22, pal.Stroke, 1)
		icons.Draw(c, ic, gfx.Rect{X: cx - 10, Y: cy - 32, W: 20, H: 20}, pal.Ink3)
		c.DrawText(msg, gfx.Rect{X: rect.X + 24, Y: cy + 10, W: max(80, rect.W-48), H: 22}, gfx.TextStyle{
			Family: th.FontSans, Size: 13.5, Weight: 500, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter,
		}, pal.Ink2)
		if sub != "" {
			c.DrawText(sub, gfx.Rect{X: rect.X + 24, Y: cy + 34, W: max(80, rect.W-48), H: 20}, gfx.TextStyle{
				Family: th.FontSans, Size: 11.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Ellipsis: true,
			}, pal.Ink3)
		}
		return
	}

	c.PushClip(rect)
	first := max(0, int(scrollOff/fsRowH))
	last := min(w.rowCount()-1, int((scrollOff+rect.H)/fsRowH)+1)
	w.ensurePages(first, last)

	for i := first; i <= last; i++ {
		// Row offsets in float64: float32 loses whole pixels past ~400K rows.
		ry := rect.Y + float32(float64(i)*fsRowH-float64(scrollOff))
		rowR := gfx.Rect{X: rect.X, Y: ry + 1, W: motion.ContentRect(rect).W, H: fsRowH - 2}

		selected := i == w.selected
		hovered := i == w.hovered
		if selected {
			c.FillRoundedRect(rowR, 6, pal.SelectedBg)
			c.StrokeRoundedRect(rowR, 6, pal.Accent.WithAlpha(0.32), 1)
		} else if hovered {
			c.FillRoundedRect(rowR, 6, pal.Hover)
		}

		nameR, pathR, sizeR, mtimeR := w.columnLayout(rowR)
		pg, j := w.pageOf(i)
		if pg == nil {
			// Page still loading: placeholder bars where the name and folder go.
			c.FillRoundedRect(gfx.Rect{X: nameR.X + 30, Y: rowR.Y + rowR.H*0.5 - 4, W: min(160, nameR.W*0.6), H: 8}, 4, pal.Layer)
			c.FillRoundedRect(gfx.Rect{X: pathR.X, Y: rowR.Y + rowR.H*0.5 - 4, W: min(220, pathR.W*0.7), H: 8}, 4, pal.Layer)
			continue
		}
		it, disp := pg.items[j], pg.disp[j]
		iconR := gfx.Rect{X: nameR.X + 2, Y: rowR.Y + (rowR.H-20)*0.5, W: 20, H: 20}
		if it.IconPath != "" && w.win != nil && w.icons != nil {
			if bmp := w.icons.Bitmap(w.win.Surface(), it.IconPath, it.IsDir); bmp != nil {
				c.DrawBitmapSrc(bmp, iconR, nil, 1, com.D2D1_INTERPOLATION_MODE_HIGH_QUALITY_CUBIC)
			} else {
				id, col := mapLauncherVectorIcon(it.IconKind, pal)
				icons.Draw(c, id, iconR.Inset(2, 2), col)
			}
		} else {
			id, col := mapLauncherVectorIcon(it.IconKind, pal)
			icons.Draw(c, id, iconR.Inset(2, 2), col)
		}

		nameTextR := gfx.Rect{X: iconR.Right() + 8, Y: nameR.Y, W: max(40, nameR.W-28), H: nameR.H}
		wt := uint32(400)
		if selected {
			wt = 600
		}
		nameStyle := gfx.TextStyle{
			Family: th.FontSans, Size: 12.5, Weight: wt, VAlign: gfx.VAlignCenter, Ellipsis: true,
		}
		drawHighlightedTitle(c, it.Title, disp.matchIdx, nameTextR, nameStyle, pal.Ink, pal.Accent)

		pathCol := pal.Ink3
		if selected || hovered {
			pathCol = pal.Ink2
		}
		c.DrawText(disp.dir, pathR, gfx.TextStyle{
			Family: th.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter, Ellipsis: true,
		}, pathCol)

		if disp.sizeStr != "" {
			c.DrawText(disp.sizeStr, sizeR, gfx.TextStyle{
				Family: th.FontSans, Size: 11.5, Align: gfx.AlignTrailing, VAlign: gfx.VAlignCenter, Tabular: true,
			}, pal.Ink2)
		}
		if disp.mtimeStr != "" {
			c.DrawText(disp.mtimeStr, mtimeR, gfx.TextStyle{
				Family: th.FontSans, Size: 11, Align: gfx.AlignTrailing, VAlign: gfx.VAlignCenter, Tabular: true,
			}, pal.Ink3)
		}
	}
	c.PopClip()

	if thumb, ok := w.scroller.ThumbRect(rect); ok {
		op, _ := w.scroller.BarState()
		col := pal.ScrollThumb
		if thumb.W > 5 {
			col = pal.ScrollThumbHover
		}
		c.FillRoundedRect(thumb, thumb.W*0.5, col.MulAlpha(op))
	}
}

func (w *FileSearchWindow) drawPreviewPane(c *gfx.Canvas, th *theme.Theme, r gfx.Rect, now time.Time) bool {
	pal := th.Palette
	keep := false
	pad := r.Inset(16, 14)

	p := w.preview
	_, ok := w.itemAt(w.selected)
	if p == nil || !ok {
		cx := pad.X + pad.W*0.5
		cy := pad.Y + pad.H*0.44
		c.FillCircle(cx, cy-18, 20, pal.Layer)
		c.StrokeRoundedRect(gfx.Rect{X: cx - 20, Y: cy - 38, W: 40, H: 40}, 20, pal.Stroke, 1)
		icons.Draw(c, icons.File, gfx.Rect{X: cx - 9, Y: cy - 27, W: 18, H: 18}, pal.Ink3)
		c.DrawText(i18n.Tr("点击左侧文件即可预览内容"), gfx.Rect{X: pad.X, Y: cy + 12, W: pad.W, H: 24}, gfx.TextStyle{
			Family: th.FontSans, Size: 12.5, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Wrap: true,
		}, pal.Ink3)
		return keep
	}

	y := pad.Y
	findable := p.Kind == launcher.PreviewText || p.Kind == launcher.PreviewCode
	if findable && w.find.open {
		if w.drawFindBar(c, th, gfx.Rect{X: pad.X, Y: y, W: pad.W, H: findBarH}, now) {
			keep = true
		}
		y += findBarH + 8
	}

	// Maximize vertical space for preview content; file actions live cleanly in the right-click / Tab menu.
	availContentH := max(130, pad.Bottom()-y)

	// Content preview area
	switch p.Kind {
	case launcher.PreviewImage:
		imgH := max(140, availContentH-38)
		imgBox := gfx.Rect{X: pad.X, Y: y, W: pad.W, H: imgH}
		w.previewImg.DrawBox(c, w.win.Surface(), th, imgBox, 8, func() {
			w.previewKey = ""
			w.refreshPreviewNow(true)
		})
		y = imgBox.Bottom() + 8
		// Image-specific quick actions (View in SnipGlyph Viewer / Pin)
		bw := (pad.W - 8) * 0.5
		w.previewViewBt.Bounds = gfx.Rect{X: pad.X, Y: y, W: bw, H: 30}
		w.previewPinBt.Bounds = gfx.Rect{X: pad.X + bw + 8, Y: y, W: bw, H: 30}
		if w.previewViewBt.Draw(c, th, now) {
			keep = true
		}
		if w.previewPinBt.Draw(c, th, now) {
			keep = true
		}

	case launcher.PreviewCode, launcher.PreviewText:
		// Full-height native selectable & scrollable GPU text viewer (drag, double/triple click, Ctrl+A, Ctrl+C)
		boxH := max(130, availContentH)
		bodyBox := gfx.Rect{X: pad.X, Y: y, W: pad.W, H: boxH}
		if w.previewEd != nil {
			w.previewEd.SetBounds(bodyBox)
			if w.previewEd.Draw(c, th, now) {
				keep = true
			}
		}
	}
	return keep
}

func (w *FileSearchWindow) drawFooter(c *gfx.Canvas, th *theme.Theme, r gfx.Rect) {
	pal := th.Palette
	w.installR = gfx.Rect{}

	usingFB := w.idxUsingFallback || w.usingFB
	dotCol := pal.Success
	statusLbl := i18n.Tr("全盘搜索")
	if usingFB {
		dotCol = pal.Ink3
		statusLbl = i18n.Tr("常用目录")
	} else if w.syncState == filesearch.SyncCatchingUp || w.idxStatus.SyncState == filesearch.SyncCatchingUp {
		dotCol = gfx.Hex(0xE8A838, 1)
		statusLbl = i18n.Tr("更新索引中…")
	} else if w.syncState == filesearch.SyncBuilding || w.idxStatus.SyncState == filesearch.SyncBuilding {
		dotCol = gfx.Hex(0xE8A838, 1)
		statusLbl = i18n.Tr("建立索引中…")
	}

	x := r.X + 14
	c.FillCircle(x+4, r.Y+r.H*0.5, 3.5, dotCol)
	x += 12

	parts := []string{statusLbl}
	if w.totalHits > 0 {
		parts = append(parts, i18n.Trf("找到 %s 项 · %s", formatIntWithCommas(uint64(w.totalHits)), formatMicros(w.elapsedUs)))
	} else if w.idxLoaded && w.idxStatus.TotalEntries > 0 {
		parts = append(parts, formatCompactCount(w.idxStatus.TotalEntries))
	}
	leftTxt := strings.Join(parts, "  ·  ")
	fs := gfx.TextStyle{Family: th.FontSans, Size: 11, VAlign: gfx.VAlignCenter, Tabular: true}
	lw, _ := c.Device().MeasureText(leftTxt, fs, 320, r.H)
	c.DrawText(leftTxt, gfx.Rect{X: x, Y: r.Y, W: lw + 4, H: r.H}, fs, pal.Ink3)
	x += lw + 12

	if usingFB && w.opts.CanInstallService != nil && w.opts.CanInstallService() {
		btnLbl := i18n.Tr("开启全盘搜索")
		bs := gfx.TextStyle{Family: th.FontSans, Size: 11, Weight: 500, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}
		bw, _ := c.Device().MeasureText(btnLbl, bs, 180, 19)
		br := gfx.Rect{X: x, Y: r.Y + 4.5, W: bw + 14, H: 19}
		w.installR = br
		bg := pal.Accent.WithAlpha(0.14)
		if w.hoverInst {
			bg = pal.Accent.WithAlpha(0.24)
		}
		c.FillRoundedRect(br, theme.RadiusControl, bg)
		c.DrawText(btnLbl, br, bs, pal.Accent)
	}

	c.DrawText(i18n.Tr("↵ 打开 · Ctrl+Enter 定位 · Ctrl+C 复制文件 · Tab 动作 · Ctrl+P 预览"), gfx.Rect{X: r.X + 320, Y: r.Y, W: r.W - 334, H: r.H}, gfx.TextStyle{
		Family: th.FontSans, Size: 11, Align: gfx.AlignTrailing, VAlign: gfx.VAlignCenter, Ellipsis: true,
	}, pal.Ink3)
}

// computeFilenameMatchIndices finds rune positions in title matching non-operator terms in query.
func computeFilenameMatchIndices(title, query string) []int {
	q := strings.TrimSpace(query)
	if title == "" || q == "" {
		return nil
	}
	titleRunes := []rune(strings.ToLower(title))
	if len(titleRunes) == 0 {
		return nil
	}
	marks := make([]bool, len(titleRunes))
	any := false

	for _, rawTok := range strings.Fields(q) {
		tok := strings.Trim(rawTok, `"!*?`)
		if tok == "" || strings.Contains(tok, ":") {
			continue
		}
		if idx := strings.LastIndexAny(tok, `\/`); idx >= 0 {
			tok = tok[idx+1:]
		}
		tok = strings.Trim(tok, `*?`)
		if tok == "" {
			continue
		}
		needle := []rune(strings.ToLower(tok))
		if len(needle) == 0 {
			continue
		}
		if !strings.Contains(string(titleRunes), string(needle)) && len(needle) >= 2 && isASCIIAlnum(tok) {
			// No literal hit: the service may have matched a Chinese name by pinyin.
			if ok, score, idx := launcher.MatchText(tok, title); ok && score > 560 { // above the fuzzy subsequence tier
				for _, k := range idx {
					if k >= 0 && k < len(marks) {
						marks[k] = true
						any = true
					}
				}
			}
			continue
		}
		if len(needle) > len(titleRunes) {
			continue
		}
		for i := 0; i <= len(titleRunes)-len(needle); i++ {
			match := true
			for j := range needle {
				if titleRunes[i+j] != needle[j] {
					match = false
					break
				}
			}
			if match {
				for j := range needle {
					marks[i+j] = true
				}
				any = true
				break
			}
		}
	}
	if !any {
		return nil
	}
	out := make([]int, 0, len(titleRunes))
	for i, m := range marks {
		if m {
			out = append(out, i)
		}
	}
	return out
}

func isASCIIAlnum(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}
