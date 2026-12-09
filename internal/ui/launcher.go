//go:build windows

package ui

import (
	"fmt"
	"image"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/tailscale/win"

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
	"SnipGlyph/internal/imgview"
	"SnipGlyph/internal/launcher"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/winapi"
)

const (
	launcherWidthCompactDIP = 760
	launcherWidthPreviewDIP = 1040
	launcherPreviewPaneDIP  = 300
	launcherSearchBarH      = 60
	launcherModeStripH      = 42
	launcherRowH            = 50
	launcherMaxVisibleRows  = 8
	launcherBottomPadDIP    = 8
	launcherListPadY        = 8

	// Horizontal icon grid geometry (uTools-class 9-column balanced tile grid)
	launcherGridCols          = 9
	launcherGridHeaderH       = 30
	launcherGridTileH         = 92
	launcherGridPadX          = 14
	launcherGridMaxExpRows    = 4
	launcherGridMaxSearchRows = 3
	launcherRegFormHeightDIP  = 348
)

type launcherGridKind uint8

const (
	gridKindNone launcherGridKind = iota
	gridKindRecent
	gridKindStarter
	gridKindSearch
)

// LauncherOptions connects the pure-Go Direct2D launcher window to the app engine.
type LauncherOptions struct {
	Engine            *launcher.Engine
	OnActionResult    func(res launcher.ActionResult)
	OnSaveShortcut    func(sc launcher.CustomShortcut) error
	OnDeleteShortcut  func(id string) error
	OnInstallService  func()
	CanInstallService func() bool
	OnWillShow        func()
}

// Launcher is a zero-WebView2, GPU-composited Windows 11 Mica/Acrylic command
// bar, uTools-class recent/shortcut hub & Everything-style file search panel.
// All public methods run on the UI thread.
type Launcher struct {
	opts LauncherOptions
	win  *host.Window
	ed   *text.Editor

	unsubTheme func()
	icons      *launcherIconCache
	unregIcons func()
	checker    imgview.CheckerBrush

	// Query & result state + zero-alloc cached grid/list partition
	resp            launcher.QueryResponse
	partValid       bool
	partSeq         uint64
	partRawQuery    string
	partMode        launcher.Mode
	partItemsLen    int
	partFirstKey    string
	partRecentsLen  int
	partFirstRecKey string
	partRegOpen     bool
	cachedGridAll   []launcher.Item
	cachedGridTotal int
	cachedGridKind  launcherGridKind
	cachedLowerList []launcher.Item
	selected   int // list selection index when !inRecentGrid
	hovered    int
	scroller   motion.SmoothScroller
	listRect   gfx.Rect
	modeRects  [4]gfx.Rect
	sortRect   gfx.Rect
	addScRect  gfx.Rect
	prevBtnR   gfx.Rect
	hoverMode  int
	hoverSort  bool
	hoverAddSc bool
	hoverPrev  bool

	// Recent icon grid state (active when query is empty in ModeAll)
	inRecentGrid   bool
	recentSelected int
	recentHovered  int
	recentExpanded bool
	recentGridRect gfx.Rect
	recentExpRect  gfx.Rect
	hoverRecentExp bool
	recentScroller motion.SmoothScroller

	// Inline custom shortcut registration / edit overlay
	regOpen     bool
	regEditID   string
	regWorkDir  string
	regIconPath string
	regErr      string

	// Two-step inline safety confirmation state for destructive commands
	confirmKey       string
	confirmSecondary bool
	confirmPrompt    string
	confirmUntil     time.Time
	regNameEd   *text.Editor
	regKwEd     *text.Editor
	regTargetEd *text.Editor
	regArgsEd   *text.Editor
	regBrowseBt widget.Button
	regSaveBt   widget.Button
	regCancelBt widget.Button
	regDeleteBt widget.Button

	// Optional Ctrl+P preview pane state
	showPreview    bool
	previewEd      *text.Editor
	previewKey     string
	preview        *launcher.Preview
	previewImgPath  string
	previewImgCPU   *image.NRGBA
	previewImgBmp   *com.ID2D1Bitmap1
	previewImgEpoch uint64
	previewReqSeq   uint64
	tooltip        widget.Tooltip

	// Window placement anchor (physical pixels of monitor work area on show)
	anchorWork   image.Rectangle
	anchorTopPx  int
	anchorDPI    int
	suppressHide bool
	shownAt      time.Time
	watchStop    chan struct{}
	disposed     bool
}

// NewLauncher constructs the launcher controller (window is created lazily on first Show).
func NewLauncher(opts LauncherOptions) *Launcher {
	l := &Launcher{
		opts:          opts,
		hovered:       -1,
		recentHovered: -1,
		hoverMode:     -1,
	}
	l.ed = text.New(text.Config{
		Borderless:  true,
		FontSize:    18,
		LeadingIcon: icons.Search,
		ClearButton: true,
		Placeholder: i18n.Tr("搜索应用、命令或输入内容…"),
		OnChange: func(s string) {
			l.runQuery(s)
		},
		OnEscape: func() {
			l.handleEscape()
		},
	})
	l.previewEd = text.New(text.Config{
		Multiline: true,
		ReadOnly:  true,
		FontSize:  12,
		OnCopy: func(string) {
			if l.opts.OnActionResult != nil {
				l.opts.OnActionResult(launcher.ActionResult{Toast: i18n.Tr("已复制选中文本")})
			}
		},
	})
	l.tooltip.OnWake = func() {
		if l.win != nil && l.win.Visible() {
			l.win.Invalidate()
		}
	}
	l.initRegFormWidgets()

	l.icons, l.unregIcons = acquireSharedIconCache(func() {
		if !l.disposed && l.win != nil && l.win.Visible() {
			l.win.Invalidate()
		}
	})
	l.unsubTheme = theme.Subscribe(func(th *theme.Theme) {
		Post(func() {
			if l.win != nil && !l.win.Closed() {
				l.win.SetTheme(th.Dark, th.HostBackdrop, th.Palette.WindowBg)
				l.win.Invalidate()
			}
		})
	})
	return l
}

func (l *Launcher) initRegFormWidgets() {
	clearErr := func(string) {
		if l.regErr != "" {
			l.regErr = ""
		}
	}
	l.regNameEd = text.New(text.Config{
		Placeholder: i18n.Tr("名称"),
		FontSize:    13,
		OnChange:    clearErr,
		OnSubmit:    func(string) { l.submitRegForm() },
		OnEscape:    func() { l.closeRegForm() },
	})
	l.regKwEd = text.New(text.Config{
		Placeholder: i18n.Tr("用空格或逗号分隔，支持拼音"),
		FontSize:    13,
		OnChange:    clearErr,
		OnSubmit:    func(string) { l.submitRegForm() },
		OnEscape:    func() { l.closeRegForm() },
	})
	l.regTargetEd = text.New(text.Config{
		Placeholder: i18n.Tr("支持直接拖入文件，用 {query} 代表搜索词"),
		FontSize:    13,
		OnChange: func(s string) {
			clearErr(s)
			t := strings.TrimSpace(s)
			if t == "" || launcher.IsURLLikeTarget(t) {
				l.regIconPath = ""
			} else {
				l.regIconPath = t
			}
		},
		OnSubmit: func(string) { l.submitRegForm() },
		OnEscape: func() { l.closeRegForm() },
	})
	l.regArgsEd = text.New(text.Config{
		Placeholder: i18n.Tr("选填，例如 --incognito"),
		FontSize:    13,
		OnChange:    clearErr,
		OnSubmit:    func(string) { l.submitRegForm() },
		OnEscape:    func() { l.closeRegForm() },
	})

	l.regBrowseBt = widget.Button{
		Kind: widget.ButtonStandard,
		Text: i18n.Tr("浏览…"),
		OnClick: func() {
			if l.suppressHide {
				return
			}
			l.suppressHide = true
			title := i18n.Tr("选择目标程序或文件")
			filterName := i18n.Tr("所有文件 (*.*)")
			go func() {
				p, ok, _ := save.ShowOpenFileDialog("", title, filterName, "*.*")
				Post(func() {
					if l.disposed {
						return
					}
					l.suppressHide = false
					if l.win != nil && l.win.Visible() {
						l.win.Activate()
						host.ForceForeground(l.win.HWND())
					}
					if ok && p != "" && l.regOpen {
						l.regTargetEd.SetText(p)
						l.regIconPath = p
						if strings.TrimSpace(l.regNameEd.Text()) == "" {
							base := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
							if base != "" {
								l.regNameEd.SetText(base)
							}
						}
						l.regErr = ""
						if l.win != nil {
							l.win.Invalidate()
						}
					}
				})
			}()
		},
	}
	l.regSaveBt = widget.Button{
		Kind:    widget.ButtonPrimary,
		Text:    i18n.Tr("保存注册"),
		OnClick: func() { l.submitRegForm() },
	}
	l.regCancelBt = widget.Button{
		Kind:    widget.ButtonStandard,
		Text:    i18n.Tr("取消"),
		OnClick: func() { l.closeRegForm() },
	}
	l.regDeleteBt = widget.Button{
		Kind: widget.ButtonDanger,
		Text: i18n.Tr("删除"),
		OnClick: func() {
			if l.regEditID == "" || l.opts.OnDeleteShortcut == nil {
				return
			}
			id := l.regEditID
			if err := l.opts.OnDeleteShortcut(id); err != nil {
				l.regErr = err.Error()
				if l.win != nil {
					l.win.Invalidate()
				}
				return
			}
			l.closeRegForm()
			l.runQuery(l.ed.Text())
		},
	}
}

func (l *Launcher) regEditors() []*text.Editor {
	return []*text.Editor{l.regNameEd, l.regKwEd, l.regTargetEd, l.regArgsEd}
}

func (l *Launcher) ensureWindow() error {
	if l.win != nil && !l.win.Closed() {
		return nil
	}
	th := theme.Current()
	w, err := host.NewWindow(host.WindowConfig{
		Title:       i18n.Tr("快捷启动器"),
		WidthDIP:    launcherWidthCompactDIP,
		HeightDIP:   l.desiredHeightDIP(),
		Frameless:   true,
		TopMost:     true,
		ToolWindow:  true,
		OwnedHidden: true,
		Backdrop:    th.HostBackdrop,
		Dark:        th.Dark,
		Round:       host.RoundDefault,
		OpaqueBg:    th.Palette.WindowBg,
		OnRender:    l.render,
		OnEvent:     l.handleEvent,
		OnDropFiles: func(paths []string) {
			if len(paths) == 0 {
				return
			}
			p := paths[0]
			base := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
			if base == "" {
				base = filepath.Base(p)
			}
			l.openRegForm(&launcher.ShortcutDraft{
				Name:     base,
				Target:   p,
				IconPath: p,
			})
		},
		OnCloseRequest: func() bool {
			l.Hide()
			return false
		},
	})
	if err != nil {
		return err
	}
	l.win = w
	return nil
}

// Visible reports whether the launcher window is currently shown.
func (l *Launcher) Visible() bool {
	return l.win != nil && !l.win.Closed() && l.win.Visible()
}

// HWND returns the underlying window handle (or 0 if not yet created).
func (l *Launcher) HWND() win.HWND {
	if l.win == nil {
		return 0
	}
	return win.HWND(l.win.HWND())
}

// CurrentQuery returns the current search box query text.
func (l *Launcher) CurrentQuery() string {
	if l == nil || l.ed == nil {
		return ""
	}
	return l.ed.Text()
}

// Toggle shows the launcher if hidden, or hides it if visible.
func (l *Launcher) Toggle() {
	if l.Visible() {
		l.Hide()
		return
	}
	l.Show("")
}

// ShowRegisterShortcut displays the launcher directly in the inline custom shortcut registration form.
func (l *Launcher) ShowRegisterShortcut(draft *launcher.ShortcutDraft) {
	l.Show("")
	if draft == nil {
		draft = &launcher.ShortcutDraft{}
	}
	l.openRegForm(draft)
}

// Show displays the launcher centered near the top of the cursor monitor with optional initial query.
func (l *Launcher) Show(initialQuery string) {
	if l.disposed {
		return
	}
	if l.opts.OnWillShow != nil {
		l.opts.OnWillShow()
	}
	if l.opts.Engine != nil {
		l.opts.Engine.RefreshAppsIfStale(5 * time.Minute)
	}
	l.clearConfirm()
	if err := l.ensureWindow(); err != nil {
		return
	}

	l.regOpen = false
	l.regErr = ""
	l.recentExpanded = false
	l.ed.SetPlaceholder(i18n.Tr("搜索应用、命令或输入内容…"))
	l.ed.SetText(initialQuery)
	if initialQuery != "" {
		l.ed.SelectAll()
	}
	l.selected = 0
	l.hovered = -1
	l.recentSelected = 0
	l.recentHovered = -1
	l.scroller.SetImmediate(0)
	l.recentScroller.SetImmediate(0)

	// Run initial query synchronously so the first frame is populated immediately
	l.runQuery(initialQuery)

	// Anchor near upper 18% of the active cursor monitor
	work, dpi := host.WorkAreaForPoint(host.CursorPos())
	if dpi <= 0 {
		dpi = 96
	}
	l.anchorWork = work
	l.anchorDPI = dpi
	l.anchorTopPx = work.Min.Y + work.Dy()/6

	l.repositionAndSize()
	widget.DismissActiveMenu()
	l.focusSearchBox(theme.Current())

	l.suppressHide = true
	l.shownAt = time.Now()
	l.win.Show(true)
	host.ForceForeground(l.win.HWND())
	l.win.RenderNow()
	l.suppressHide = false

	// Reinforce foreground activation on the next UI pump tick in case Show was triggered
	// during another SnipGlyph window's button click or tray menu dismissal.
	hwnd := l.win.HWND()
	Post(func() {
		if l.disposed || l.win == nil || !l.win.Visible() || l.win.HWND() != hwnd {
			return
		}
		if host.ForegroundWindow() != hwnd {
			l.suppressHide = true
			host.ForceForeground(hwnd)
			l.suppressHide = false
		}
	})
	l.startBlurWatch()
}

func (l *Launcher) stopBlurWatch() {
	if l.watchStop != nil {
		close(l.watchStop)
		l.watchStop = nil
	}
}

// startBlurWatch runs a lightweight, zero-hook foreground & outside-click watcher ONLY
// while the launcher window is visible (stopped immediately on Hide/Dispose). This guarantees
// clicking outside ALWAYS dismisses the launcher even if UIPI prevented initial foreground
// acquisition or the user clicks empty desktop / taskbar / non-activating surfaces.
func (l *Launcher) startBlurWatch() {
	l.stopBlurWatch()
	if l.win == nil || l.win.Closed() {
		return
	}
	hwnd := l.win.HWND()
	stop := make(chan struct{})
	l.watchStop = stop
	fgInitial := host.ForegroundWindow()
	everFG := (fgInitial == hwnd)
	shownAt := l.shownAt

	go func() {
		ticker := time.NewTicker(35 * time.Millisecond)
		defer ticker.Stop()

		const (
			vkLButton = 0x01
			vkRButton = 0x02
			vkMButton = 0x04
		)
		anyMouseDown := func() bool {
			for _, vk := range []uintptr{vkLButton, vkRButton, vkMButton} {
				if s, _, _ := winapi.GetAsyncKeyState.Call(vk); s&0x8000 != 0 {
					return true
				}
			}
			return false
		}
		// Wait until any mouse button held during trigger (e.g. clicking Settings/Tray button) is released.
		prevDown := anyMouseDown()
		mouseArmed := !prevDown
		lastNotifiedFG := uintptr(0)

		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if time.Since(shownAt) < 110*time.Millisecond {
					d := anyMouseDown()
					if !d {
						mouseArmed = true
					}
					prevDown = d
					continue
				}
				fg := host.ForegroundWindow()
				if fg == hwnd {
					everFG = true
					lastNotifiedFG = 0
				}
				down := anyMouseDown()
				if !mouseArmed {
					if !down {
						mouseArmed = true
					}
					prevDown = down
					continue
				}

				// Edge-trigger clicks and foreground transitions so we never flood the UI message queue.
				clickEdge := down && !prevDown
				prevDown = down
				fgChangedAway := ((everFG && fg != hwnd) || (!everFG && fg != 0 && fg != fgInitial && fg != hwnd)) && fg != lastNotifiedFG
				if fgChangedAway {
					lastNotifiedFG = fg
				}

				if fgChangedAway || clickEdge {
					pt := host.CursorPos()
					clicked := clickEdge
					Post(func() {
						if l.disposed || l.win == nil || !l.win.Visible() || l.win.HWND() != hwnd || l.suppressHide || l.regOpen || l.ed.IMEComposing() {
							return
						}
						// If a context menu is open, keep open when focus/click is inside the menu or launcher.
						if widget.IsMenuOpen() {
							if mw := widget.ActiveMenuWindow(); mw != nil {
								curFG := host.ForegroundWindow()
								if curFG == mw.HWND() || curFG == hwnd {
									if !clicked || pt.In(mw.BoundsPx()) || pt.In(l.win.BoundsPx()) {
										return
									}
								}
							}
						}
						if clicked {
							if pt.In(l.win.BoundsPx()) {
								return
							}
							l.Hide()
							return
						}
						// Foreground moved away from launcher
						curFG := host.ForegroundWindow()
						if curFG != hwnd {
							l.Hide()
						}
					})
				}
			}
		}
	}()
}

// Hide dismisses the launcher cleanly and releases transient preview bitmaps.
func (l *Launcher) Hide() {
	l.stopBlurWatch()
	if l.win == nil || l.win.Closed() {
		return
	}
	widget.DismissActiveMenu()
	l.tooltip.Dismiss()
	l.regOpen = false
	l.clearConfirm()
	rm := theme.Current().ReducedMotion
	l.ed.Focus(l.win, false, rm)
	if l.previewEd != nil {
		l.previewEd.Focus(l.win, false, rm)
		l.previewEd.ClearSelection()
	}
	for _, ed := range l.regEditors() {
		ed.Focus(l.win, false, rm)
	}
	l.win.Hide()
	l.clearPreviewBitmap()
	if dev := host.Device(); dev != nil {
		dev.Trim()
	}
}

// Dispose permanently releases GPU resources, caches, and theme subscriptions.
func (l *Launcher) Dispose() {
	if l.disposed {
		return
	}
	l.disposed = true
	l.stopBlurWatch()
	if l.unsubTheme != nil {
		l.unsubTheme()
		l.unsubTheme = nil
	}
	l.clearPreviewBitmap()
	l.checker.Close()
	if l.unregIcons != nil {
		l.unregIcons()
		l.unregIcons = nil
	}
	l.icons = nil
	if l.ed != nil {
		l.ed.Close()
	}
	if l.previewEd != nil {
		l.previewEd.Close()
	}
	for _, ed := range l.regEditors() {
		if ed != nil {
			ed.Close()
		}
	}
	if l.win != nil && !l.win.Closed() {
		l.win.Close()
		l.win = nil
	}
}

func (l *Launcher) openRegForm(draft *launcher.ShortcutDraft) {
	if draft == nil {
		draft = &launcher.ShortcutDraft{}
	}
	l.regOpen = true
	l.regEditID = draft.ID
	l.regWorkDir = draft.WorkDir
	l.regIconPath = draft.IconPath
	l.regErr = ""
	l.regNameEd.SetText(draft.Name)
	l.regKwEd.SetText(draft.Keywords)
	l.regTargetEd.SetText(draft.Target)
	l.regArgsEd.SetText(draft.Args)

	// Refresh localized labels on form controls
	l.regNameEd.SetPlaceholder(i18n.Tr("名称"))
	l.regKwEd.SetPlaceholder(i18n.Tr("用空格或逗号分隔，支持拼音"))
	l.regTargetEd.SetPlaceholder(i18n.Tr("支持直接拖入文件，用 {query} 代表搜索词"))
	l.regArgsEd.SetPlaceholder(i18n.Tr("选填，例如 --incognito"))
	l.regBrowseBt.Text = i18n.Tr("浏览…")
	l.regSaveBt.Text = i18n.Tr("保存注册")
	l.regCancelBt.Text = i18n.Tr("取消")
	l.regDeleteBt.Text = i18n.Tr("删除")

	l.repositionAndSize()
	if l.win != nil {
		rm := theme.Current().ReducedMotion
		l.ed.Focus(l.win, false, rm)
		for _, ed := range l.regEditors() {
			ed.Focus(l.win, false, rm)
		}
		// Focus Keywords directly if Name & Target were pre-filled (e.g. from drag-drop or Tab menu!)
		if draft.Name != "" && draft.Target != "" && draft.Keywords == "" {
			l.regKwEd.Focus(l.win, true, rm)
		} else {
			l.regNameEd.Focus(l.win, true, rm)
		}
		l.win.Invalidate()
	}
}

func (l *Launcher) closeRegForm() {
	if !l.regOpen {
		return
	}
	l.regOpen = false
	l.regErr = ""
	if l.win != nil {
		rm := theme.Current().ReducedMotion
		for _, ed := range l.regEditors() {
			ed.Focus(l.win, false, rm)
		}
		l.ed.Focus(l.win, true, rm)
	}
	l.repositionAndSize()
	if l.win != nil {
		l.win.Invalidate()
	}
}

func (l *Launcher) submitRegForm() {
	name := strings.TrimSpace(l.regNameEd.Text())
	target := strings.TrimSpace(l.regTargetEd.Text())
	if name == "" || target == "" {
		l.regErr = i18n.Tr("请输入名称和目标路径/网址")
		if l.win != nil {
			l.win.Invalidate()
		}
		return
	}
	sc := launcher.CustomShortcut{
		ID:       l.regEditID,
		Name:     name,
		Keywords: launcher.ParseKeywords(l.regKwEd.Text()),
		Target:   target,
		Args:     strings.TrimSpace(l.regArgsEd.Text()),
		WorkDir:  l.regWorkDir,
		IconPath: l.regIconPath,
	}
	if l.opts.OnSaveShortcut != nil {
		if err := l.opts.OnSaveShortcut(sc); err != nil {
			l.regErr = err.Error()
			if l.win != nil {
				l.win.Invalidate()
			}
			return
		}
	}
	l.closeRegForm()
	l.runQuery(l.ed.Text())
}

// recentGridItems returns the active tile items for the uTools-style grid when
// the input box is empty in ModeAll, plus whether they are real recents (vs first-run starter grid)
// and the total count for "展开 (N)".
func isInstantAnswerItem(it launcher.Item) bool {
	return it.ProviderID == launcher.ProviderSmart || it.ProviderID == launcher.ProviderDevTools
}

func (l *Launcher) ensurePartitionCache() {
	firstKey := ""
	if len(l.resp.Items) > 0 {
		firstKey = l.resp.Items[0].Key
	}
	firstRecKey := ""
	if len(l.resp.RecentItems) > 0 {
		firstRecKey = l.resp.RecentItems[0].Key
	}
	if l.partValid &&
		l.partSeq == l.resp.Seq &&
		l.partRawQuery == l.resp.RawQuery &&
		l.partMode == l.resp.Mode &&
		l.partItemsLen == len(l.resp.Items) &&
		l.partFirstKey == firstKey &&
		l.partRecentsLen == len(l.resp.RecentItems) &&
		l.partFirstRecKey == firstRecKey &&
		l.partRegOpen == l.regOpen {
		return
	}
	l.partValid = true
	l.partSeq = l.resp.Seq
	l.partRawQuery = l.resp.RawQuery
	l.partMode = l.resp.Mode
	l.partItemsLen = len(l.resp.Items)
	l.partFirstKey = firstKey
	l.partRecentsLen = len(l.resp.RecentItems)
	l.partFirstRecKey = firstRecKey
	l.partRegOpen = l.regOpen

	l.cachedGridAll = nil
	l.cachedGridTotal = 0
	l.cachedGridKind = gridKindNone
	l.cachedLowerList = nil

	if l.regOpen {
		return
	}
	if l.resp.Mode != launcher.ModeAll {
		l.cachedLowerList = l.resp.Items
		return
	}
	if strings.TrimSpace(l.resp.RawQuery) == "" {
		if len(l.resp.RecentItems) > 0 {
			l.cachedGridAll = l.resp.RecentItems
			l.cachedGridTotal = l.resp.RecentTotal
			l.cachedGridKind = gridKindRecent
		} else if len(l.resp.Items) > 0 {
			l.cachedGridAll = l.resp.Items
			l.cachedGridTotal = len(l.resp.Items)
			l.cachedGridKind = gridKindStarter
		}
		return
	}

	grid := make([]launcher.Item, 0, len(l.resp.Items))
	var answers []launcher.Item
	for _, it := range l.resp.Items {
		if isInstantAnswerItem(it) {
			answers = append(answers, it)
		} else {
			grid = append(grid, it)
		}
	}
	if len(grid) > 0 {
		l.cachedGridAll = grid
		l.cachedGridTotal = len(grid)
		l.cachedGridKind = gridKindSearch
	}
	l.cachedLowerList = answers
}

func (l *Launcher) gridSection() (items []launcher.Item, total int, kind launcherGridKind) {
	l.ensurePartitionCache()
	return l.cachedGridAll, l.cachedGridTotal, l.cachedGridKind
}

func (l *Launcher) visibleGridItems() []launcher.Item {
	items, _, kind := l.gridSection()
	if len(items) == 0 {
		return nil
	}
	if (kind == gridKindRecent || kind == gridKindStarter) && !l.recentExpanded && len(items) > launcherGridCols {
		return items[:launcherGridCols]
	}
	return items
}

func (l *Launcher) gridVisibleRows(itemCount int, kind launcherGridKind) int {
	if itemCount <= 0 {
		return 0
	}
	rows := (itemCount + launcherGridCols - 1) / launcherGridCols
	switch kind {
	case gridKindSearch:
		if rows > launcherGridMaxSearchRows {
			rows = launcherGridMaxSearchRows
		}
	default:
		if l.recentExpanded && rows > launcherGridMaxExpRows {
			rows = launcherGridMaxExpRows
		}
	}
	return rows
}

func (l *Launcher) lowerListItems() []launcher.Item {
	l.ensurePartitionCache()
	return l.cachedLowerList
}

func (l *Launcher) desiredWidthDIP() int {
	if !l.regOpen && l.showPreview && len(l.resp.Items) > 0 {
		return launcherWidthPreviewDIP
	}
	return launcherWidthCompactDIP
}

func (l *Launcher) desiredHeightDIP() int {
	if l.regOpen {
		return launcherSearchBarH + launcherRegFormHeightDIP
	}
	_, _, kind := l.gridSection()
	gridItems := l.visibleGridItems()
	listItems := l.lowerListItems()

	bodyH := 0
	if len(listItems) > 0 {
		rows := min(len(listItems), launcherMaxVisibleRows)
		if len(gridItems) > 0 {
			rows = min(rows, 3)
		}
		bodyH += rows*launcherRowH + launcherListPadY*2
	}
	if len(gridItems) > 0 {
		visRows := l.gridVisibleRows(len(gridItems), kind)
		bodyH += launcherGridHeaderH + visRows*launcherGridTileH + 8
	}
	if bodyH == 0 {
		bodyH = 76
	}

	if l.showPreview && bodyH < 280 {
		bodyH = 280
	}
	return launcherSearchBarH + launcherModeStripH + bodyH + launcherBottomPadDIP
}

func (l *Launcher) repositionAndSize() {
	if l.win == nil || l.win.Closed() {
		return
	}
	dpi := l.anchorDPI
	if dpi <= 0 {
		dpi = l.win.DPI()
	}
	if dpi <= 0 {
		dpi = 96
	}
	scale := float64(dpi) / 96.0
	wPx := int(math.Round(float64(l.desiredWidthDIP()) * scale))
	hPx := int(math.Round(float64(l.desiredHeightDIP()) * scale))

	work := l.anchorWork
	if work.Empty() {
		work, _ = host.WorkAreaForWindow(l.win.HWND())
	}
	if wPx > work.Dx()-24 {
		wPx = max(480, work.Dx()-24)
	}
	if hPx > work.Dy()-48 {
		hPx = max(240, work.Dy()-48)
	}
	x := work.Min.X + (work.Dx()-wPx)/2
	y := l.anchorTopPx
	if y+hPx > work.Max.Y-16 {
		y = max(work.Min.Y+16, work.Max.Y-hPx-16)
	}
	l.win.SetBoundsPx(x, y, wPx, hPx)
	l.syncScrollerBounds()
}

func (l *Launcher) syncScrollerBounds() {
	if l.win == nil {
		return
	}
	listItems := l.lowerListItems()
	if !l.listRect.Empty() {
		l.scroller.SetBounds(float32(len(listItems)*launcherRowH), l.listRect.H)
	} else {
		h := l.win.HeightDIP()
		viewH := max(0, h-launcherSearchBarH-launcherModeStripH-launcherBottomPadDIP-launcherListPadY*2)
		l.scroller.SetBounds(float32(len(listItems)*launcherRowH), viewH)
	}

	_, _, kind := l.gridSection()
	gridItems := l.visibleGridItems()
	if len(gridItems) > 0 {
		totalRows := (len(gridItems) + launcherGridCols - 1) / launcherGridCols
		visRows := l.gridVisibleRows(len(gridItems), kind)
		l.recentScroller.SetBounds(float32(totalRows*launcherGridTileH), float32(visRows*launcherGridTileH))
	} else {
		l.recentScroller.SetBounds(0, 0)
	}
}

func (l *Launcher) runQuery(raw string) {
	if l.opts.Engine == nil {
		return
	}
	syncResp := l.opts.Engine.QueryAsync(raw, func(asyncResp launcher.QueryResponse) {
		Post(func() {
			if l.disposed || asyncResp.Seq != l.resp.Seq {
				return
			}
			l.applyResponse(asyncResp)
		})
	})
	l.applyResponse(syncResp)
}

func (l *Launcher) applyResponse(resp launcher.QueryResponse) {
	prevKey := ""
	if cur, ok := l.activeSelectedItem(); ok {
		prevKey = cur.Key
	}
	l.resp = resp
	l.clearConfirm()
	l.recentScroller.SetImmediate(0)

	gridItems := l.visibleGridItems()
	listItems := l.lowerListItems()

	// Instant answer cards (calc/devtool) or text-heavy modes (clipboard/windows) take priority when present.
	if len(listItems) > 0 {
		l.inRecentGrid = false
		newSel := 0
		if prevKey != "" {
			for i, it := range listItems {
				if it.Key == prevKey {
					newSel = i
					break
				}
			}
		}
		l.selected = min(newSel, len(listItems)-1)
		l.recentSelected = 0
	} else if len(gridItems) > 0 {
		l.inRecentGrid = true
		newSel := 0
		if prevKey != "" {
			for i, it := range gridItems {
				if it.Key == prevKey {
					newSel = i
					break
				}
			}
		}
		l.recentSelected = min(newSel, len(gridItems)-1)
		l.selected = 0
	} else {
		l.inRecentGrid = false
		l.selected = 0
		l.recentSelected = 0
	}
	l.hovered = -1
	l.recentHovered = -1
	l.repositionAndSize()
	l.ensureSelectionVisible(false)
	if l.showPreview {
		l.refreshPreview()
	}
	if l.win != nil {
		l.win.Invalidate()
	}
}

func (l *Launcher) activeSelectedItem() (launcher.Item, bool) {
	if l.inRecentGrid {
		grid := l.visibleGridItems()
		if l.recentSelected >= 0 && l.recentSelected < len(grid) {
			return grid[l.recentSelected], true
		}
		return launcher.Item{}, false
	}
	list := l.lowerListItems()
	if l.selected >= 0 && l.selected < len(list) {
		return list[l.selected], true
	}
	return launcher.Item{}, false
}

func (l *Launcher) ensureSelectionVisible(animate bool) {
	rm := theme.Current().ReducedMotion
	if l.inRecentGrid {
		if l.recentScroller.MaxOffset() > 0 {
			row := l.recentSelected / launcherGridCols
			top := float32(row * launcherGridTileH)
			l.recentScroller.EnsureVisible(top, top+launcherGridTileH, animate, time.Now(), rm)
		}
		return
	}
	list := l.lowerListItems()
	if l.selected < 0 || l.selected >= len(list) {
		return
	}
	top := float32(l.selected * launcherRowH)
	l.scroller.EnsureVisible(top, top+launcherRowH, animate, time.Now(), rm)
}

func (l *Launcher) moveSelectionVertical(delta int) {
	l.clearConfirm()
	grid := l.visibleGridItems()
	list := l.lowerListItems()

	if l.inRecentGrid && len(grid) > 0 {
		// Single-row grid with no list: let Up/Down step horizontally so 1-handed selection works smoothly.
		if len(grid) <= launcherGridCols && len(list) == 0 {
			step := 1
			if delta < 0 {
				step = -1
			}
			l.recentSelected = (l.recentSelected + step + len(grid)) % len(grid)
		} else {
			rowsStep := delta
			if rowsStep == 0 {
				rowsStep = 1
			}
			if rowsStep > 0 {
				next := l.recentSelected + rowsStep*launcherGridCols
				if next < len(grid) {
					l.recentSelected = next
				} else if rowsStep > 1 && l.recentSelected < len(grid)-1 {
					// PageDown clamps to last row same column (or final tile) instead of wrapping unexpectedly
					lastRowStart := ((len(grid) - 1) / launcherGridCols) * launcherGridCols
					l.recentSelected = min(len(grid)-1, lastRowStart+(l.recentSelected%launcherGridCols))
				} else if len(list) > 0 {
					l.inRecentGrid = false
					l.selected = 0
				} else {
					l.recentSelected = l.recentSelected % launcherGridCols
				}
			} else {
				prev := l.recentSelected + rowsStep*launcherGridCols
				if prev >= 0 {
					l.recentSelected = prev
				} else if rowsStep < -1 && l.recentSelected >= launcherGridCols {
					// PageUp clamps to top row same column
					l.recentSelected = l.recentSelected % launcherGridCols
				} else if len(list) > 0 {
					l.inRecentGrid = false
					l.selected = len(list) - 1
				} else {
					lastRowStart := ((len(grid) - 1) / launcherGridCols) * launcherGridCols
					l.recentSelected = min(len(grid)-1, lastRowStart+(l.recentSelected%launcherGridCols))
				}
			}
		}
	} else if len(list) > 0 {
		if delta > 0 && l.selected == len(list)-1 && len(grid) > 0 {
			l.inRecentGrid = true
			l.recentSelected = 0
		} else if delta < 0 && l.selected == 0 && len(grid) > 0 {
			l.inRecentGrid = true
			l.recentSelected = min(len(grid)-1, ((len(grid)-1)/launcherGridCols)*launcherGridCols)
		} else {
			l.selected = (l.selected + delta) % len(list)
			if l.selected < 0 {
				l.selected += len(list)
			}
		}
	} else if len(grid) > 0 {
		l.inRecentGrid = true
		l.recentSelected = 0
	}

	l.ensureSelectionVisible(true)
	if l.showPreview {
		l.refreshPreview()
	}
	if l.win != nil {
		l.win.Invalidate()
	}
}

func (l *Launcher) moveGridHorizontal(delta int) bool {
	grid := l.visibleGridItems()
	if !l.inRecentGrid || len(grid) == 0 {
		return false
	}
	l.recentSelected = (l.recentSelected + delta) % len(grid)
	if l.recentSelected < 0 {
		l.recentSelected += len(grid)
	}
	l.ensureSelectionVisible(true)
	if l.showPreview {
		l.refreshPreview()
	}
	if l.win != nil {
		l.win.Invalidate()
	}
	return true
}

func (l *Launcher) setModePrefix(mode launcher.Mode) {
	l.regOpen = false
	_, inner := launcher.DetectMode(l.ed.Text())
	var q string
	switch mode {
	case launcher.ModeAll:
		q = inner
	case launcher.ModeFiles:
		// Privacy-first: clicking the Files tab opens the dedicated secondary File Search window directly.
		l.applyActionResult(launcher.ActionResult{Hide: true, OpenFileSearch: inner, OpenFileSearchEmpty: inner == ""})
		return
	case launcher.ModeClipboard:
		q = "cb " + inner
	case launcher.ModeWindows:
		q = "w " + inner
	}
	l.ed.SetText(q)
	if l.win != nil {
		l.ed.Focus(l.win, true, theme.Current().ReducedMotion)
	}
	l.runQuery(q)
}

func (l *Launcher) cycleFileSort() {
	if l.opts.Engine == nil {
		return
	}
	field, asc := l.opts.Engine.FileSort()
	switch field {
	case filesearch.SortRelevance:
		field, asc = filesearch.SortName, true
	case filesearch.SortName:
		field, asc = filesearch.SortSize, false
	case filesearch.SortSize:
		field, asc = filesearch.SortMtime, false
	default:
		field, asc = filesearch.SortRelevance, true
	}
	l.opts.Engine.SetFileSort(field, asc)
	l.runQuery(l.ed.Text())
}

func (l *Launcher) togglePreview() {
	l.showPreview = !l.showPreview
	if l.showPreview {
		l.refreshPreview()
	} else {
		l.clearPreviewBitmap()
		if l.previewEd != nil {
			l.previewEd.ClearSelection()
			if l.previewEd.Focused() {
				l.focusSearchBox(theme.Current())
			}
		}
	}
	l.repositionAndSize()
	if l.win != nil {
		l.win.Invalidate()
	}
}

func (l *Launcher) clearPreviewBitmap() {
	if l.previewImgBmp != nil {
		l.previewImgBmp.Release()
		l.previewImgBmp = nil
	}
	l.previewImgEpoch = 0
	l.previewImgCPU = nil
	l.previewImgPath = ""
}

func (l *Launcher) focusSearchBox(th *theme.Theme) {
	if l.previewEd != nil && l.previewEd.Focused() {
		l.previewEd.Focus(l.win, false, th.ReducedMotion)
	}
	if l.ed != nil {
		l.ed.Focus(l.win, true, th.ReducedMotion)
	}
}

func (l *Launcher) focusPreview(th *theme.Theme) {
	if l.ed != nil && l.ed.Focused() {
		l.ed.Focus(l.win, false, th.ReducedMotion)
	}
	if l.previewEd != nil {
		l.previewEd.Focus(l.win, true, th.ReducedMotion)
	}
}

func (l *Launcher) syncPreviewEditor(p *launcher.Preview) {
	if l.previewEd == nil {
		return
	}
	if p != nil && p.Body != "" {
		l.previewEd.SetMonospace(p.Kind == launcher.PreviewCode)
		if p.Kind == launcher.PreviewCode {
			l.previewEd.SetFontSize(11.5)
		} else {
			l.previewEd.SetFontSize(12)
		}
		l.previewEd.SetText(p.Body)
	} else {
		l.previewEd.SetText("")
		if l.previewEd.Focused() {
			l.focusSearchBox(theme.Current())
		}
	}
}

func (l *Launcher) openPreviewContextMenu(anchorPx image.Point) {
	if l.previewEd == nil {
		return
	}
	items := []widget.MenuItem{
		{
			Text:     i18n.Tr("复制"),
			Shortcut: "Ctrl+C",
			Disabled: !l.previewEd.HasSelection(),
			OnClick: func() {
				l.previewEd.CopySelection()
			},
		},
		{
			Text:     i18n.Tr("全选"),
			Shortcut: "Ctrl+A",
			Disabled: l.previewEd.Len() == 0,
			OnClick: func() {
				l.previewEd.SelectAll()
				if l.win != nil {
					l.win.Invalidate()
				}
			},
		},
	}
	_ = widget.ShowPopupMenu(anchorPx, items, func() {
		Post(func() {
			if l.win != nil && l.win.Visible() {
				l.win.Activate()
				l.win.Invalidate()
			}
		})
	})
}

func (l *Launcher) refreshPreview() {
	it, ok := l.activeSelectedItem()
	if !ok {
		l.preview = nil
		l.previewKey = ""
		l.clearPreviewBitmap()
		l.syncPreviewEditor(nil)
		return
	}
	if it.Key == l.previewKey && l.preview != nil {
		return
	}
	l.previewKey = it.Key
	l.previewReqSeq++
	reqSeq := l.previewReqSeq

	if it.Preview != nil {
		l.preview = it.Preview
		l.syncPreviewEditor(it.Preview)
		l.maybeLoadPreviewThumb(reqSeq, it.Preview)
		return
	}

	if it.ProviderID == launcher.ProviderFiles && it.CopyFilePath != "" {
		itemCopy := it
		go func() {
			p := launcher.BuildFilePreview(itemCopy.CopyFilePath, itemCopy.IsDir, itemCopy.FileSize, itemCopy.FileMtime)
			var thumb *image.NRGBA
			if p != nil && p.Kind == launcher.PreviewImage && p.ImagePath != "" {
				thumb = loadPreviewThumbnailNRGBA(p.ImagePath)
			}
			Post(func() {
				if l.disposed || l.previewReqSeq != reqSeq {
					return
				}
				l.preview = p
				l.syncPreviewEditor(p)
				l.clearPreviewBitmap()
				if thumb != nil && p != nil {
					l.previewImgCPU = thumb
					l.previewImgPath = p.ImagePath
				}
				if l.win != nil && l.win.Visible() {
					l.win.Invalidate()
				}
			})
		}()
		return
	}

	p := &launcher.Preview{
		Kind:     launcher.PreviewText,
		Title:    it.Title,
		Subtitle: it.Subtitle,
		Body:     it.Subtitle,
	}
	l.preview = p
	l.syncPreviewEditor(p)
	l.clearPreviewBitmap()
}

func (l *Launcher) maybeLoadPreviewThumb(reqSeq uint64, p *launcher.Preview) {
	l.clearPreviewBitmap()
	if p == nil || p.Kind != launcher.PreviewImage || p.ImagePath == "" {
		return
	}
	imgPath := p.ImagePath
	go func() {
		thumb := loadPreviewThumbnailNRGBA(imgPath)
		Post(func() {
			if l.disposed || l.previewReqSeq != reqSeq {
				return
			}
			l.previewImgCPU = thumb
			l.previewImgPath = imgPath
			if l.win != nil && l.win.Visible() {
				l.win.Invalidate()
			}
		})
	}()
}

func (l *Launcher) executeActiveItem(secondary bool) {
	it, ok := l.activeSelectedItem()
	if !ok {
		return
	}
	l.executeGivenItem(it, secondary)
}

func (l *Launcher) clearConfirm() {
	l.confirmKey = ""
	l.confirmSecondary = false
	l.confirmPrompt = ""
	l.confirmUntil = time.Time{}
}

func (l *Launcher) hasPendingConfirm(now time.Time) bool {
	return l.confirmKey != "" && now.Before(l.confirmUntil)
}

// ExecuteQuickIndex runs the 0-based quick-select item (Alt+1..9) when the launcher is visible.
func (l *Launcher) ExecuteQuickIndex(idx int) bool {
	if l == nil || !l.Visible() || l.regOpen || idx < 0 {
		return false
	}
	if l.inRecentGrid {
		if grid := l.visibleGridItems(); idx < len(grid) {
			l.executeGivenItem(grid[idx], false)
			return true
		}
		return false
	}
	if list := l.lowerListItems(); idx < len(list) {
		l.executeGivenItem(list[idx], false)
		return true
	}
	return false
}

func (l *Launcher) executeGivenItem(it launcher.Item, secondary bool) {
	fn := it.Primary
	confirmPrompt := it.ConfirmPrompt
	if secondary && it.Secondary != nil {
		fn = it.Secondary
		confirmPrompt = it.SecondaryConfirmPrompt
	}
	if fn == nil {
		return
	}
	if confirmPrompt != "" {
		now := time.Now()
		if !(l.confirmKey == it.Key && l.confirmSecondary == secondary && now.Before(l.confirmUntil)) {
			l.confirmKey = it.Key
			l.confirmSecondary = secondary
			l.confirmPrompt = confirmPrompt
			l.confirmUntil = now.Add(4 * time.Second)
			if l.win != nil {
				l.win.Invalidate()
			}
			if l.opts.OnActionResult != nil {
				msg := i18n.Trf("再次按 Enter 确认：%s", confirmPrompt)
				if secondary {
					msg = i18n.Trf("再次按 Ctrl+Enter 确认：%s", confirmPrompt)
				}
				l.opts.OnActionResult(launcher.ActionResult{Toast: msg})
			}
			return
		}
		l.clearConfirm()
	} else {
		l.clearConfirm()
	}
	if l.opts.Engine != nil {
		l.opts.Engine.RecordSelection(l.ed.Text(), it)
	}
	res := fn()
	l.applyActionResult(res)
}

func (l *Launcher) executeCopyActive(pathOnly bool) {
	it, ok := l.activeSelectedItem()
	if !ok {
		return
	}
	if it.ProviderID == launcher.ProviderClipboard && !pathOnly && it.Secondary != nil {
		res := it.Secondary()
		l.applyActionResult(res)
		return
	}
	var res launcher.ActionResult
	if pathOnly {
		txt := it.CopyFilePath
		if txt == "" {
			txt = it.CopyText
		}
		if txt == "" {
			txt = it.Subtitle
		}
		if txt == "" {
			txt = it.Title
		}
		res = launcher.ActionResult{Hide: true, CopyText: txt, Toast: i18n.Tr("已复制路径")}
	} else if it.CopyFilePath != "" {
		res = launcher.ActionResult{Hide: true, CopyFile: it.CopyFilePath, Toast: i18n.Tr("已复制文件")}
	} else {
		txt := it.CopyText
		if txt == "" {
			txt = it.Title
		}
		res = launcher.ActionResult{Hide: true, CopyText: txt, Toast: i18n.Tr("已复制")}
	}
	l.applyActionResult(res)
}

func (l *Launcher) applyActionResult(res launcher.ActionResult) {
	if res.OpenShortcutReg != nil {
		l.openRegForm(res.OpenShortcutReg)
		return
	}
	if res.EditShortcutID != "" && l.opts.Engine != nil {
		if sc, ok := l.opts.Engine.ShortcutByID(res.EditShortcutID); ok {
			l.openRegForm(&launcher.ShortcutDraft{
				ID:       sc.ID,
				Name:     sc.Name,
				Keywords: strings.Join(sc.Keywords, ", "),
				Target:   sc.Target,
				Args:     sc.Args,
				WorkDir:  sc.WorkDir,
				IconPath: sc.IconPath,
			})
			return
		}
	}
	if res.DeleteShortcutID != "" && l.opts.OnDeleteShortcut != nil {
		_ = l.opts.OnDeleteShortcut(res.DeleteShortcutID)
		l.runQuery(l.ed.Text())
		return
	}
	if res.RefreshQuery {
		l.runQuery(l.ed.Text())
		return
	}
	if res.SetQuery != "" {
		l.ed.SetText(res.SetQuery)
		if l.win != nil {
			l.ed.Focus(l.win, true, theme.Current().ReducedMotion)
		}
		l.runQuery(res.SetQuery)
		return
	}
	if res.Hide {
		l.Hide()
	}
	if l.opts.OnActionResult != nil {
		l.opts.OnActionResult(res)
	}
}

func (l *Launcher) openActionMenuForItem(it launcher.Item, anchorScreenPx image.Point) {
	if l.win == nil || len(it.Actions) == 0 {
		return
	}
	rawQuery := l.ed.Text()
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
				if l.opts.Engine != nil && a.ID != "remove_recent" && a.ID != "toggle_pin_recent" && a.ID != "delete" && a.ID != "edit" && a.ID != "register_shortcut" {
					l.opts.Engine.RecordSelection(rawQuery, it)
				}
				res := a.Run()
				l.applyActionResult(res)
			},
		})
	}
	_ = widget.ShowPopupMenu(anchorScreenPx, items, func() {
		Post(func() {
			if l.win == nil || !l.win.Visible() {
				return
			}
			// If the context menu closed because the user clicked outside both menu and launcher, hide the launcher too.
			if widget.ConsumeMenuBlurDismiss(250 * time.Millisecond) {
				pt := host.CursorPos()
				if !pt.In(l.win.BoundsPx()) {
					l.Hide()
					return
				}
			}
			l.win.Activate()
			if !l.regOpen {
				l.ed.Focus(l.win, true, theme.Current().ReducedMotion)
			}
			l.win.Invalidate()
		})
	})
}

func (l *Launcher) handleEscape() {
	if widget.IsMenuOpen() {
		widget.DismissActiveMenu()
		return
	}
	if l.hasPendingConfirm(time.Now()) {
		l.clearConfirm()
		if l.win != nil {
			l.win.Invalidate()
		}
		return
	}
	if l.regOpen {
		l.closeRegForm()
		return
	}
	if l.previewEd != nil && l.previewEd.Focused() {
		if l.previewEd.HasSelection() {
			l.previewEd.ClearSelection()
		} else {
			l.focusSearchBox(theme.Current())
		}
		if l.win != nil {
			l.win.Invalidate()
		}
		return
	}
	if l.showPreview {
		l.togglePreview()
		return
	}
	if l.recentExpanded {
		l.recentExpanded = false
		l.recentScroller.SetImmediate(0)
		l.repositionAndSize()
		if l.win != nil {
			l.win.Invalidate()
		}
		return
	}
	if strings.TrimSpace(l.ed.Text()) != "" {
		l.ed.SetText("")
		l.runQuery("")
		return
	}
	l.Hide()
}

func (l *Launcher) handleRegFormEvent(ev host.Event, th *theme.Theme) {
	rm := th.ReducedMotion
	eds := l.regEditors()

	switch ev.Kind {
	case host.EventKeyDown:
		anyIME := false
		for _, ed := range eds {
			if ed.IMEComposing() {
				anyIME = true
				break
			}
		}
		if !anyIME {
			if ev.VK == win.VK_ESCAPE {
				l.closeRegForm()
				return
			}
			if ev.VK == win.VK_RETURN && ev.Mods.Ctrl {
				l.submitRegForm()
				return
			}
			if ev.VK == win.VK_TAB {
				cur := 0
				for i, ed := range eds {
					if ed.Focused() {
						cur = i
						break
					}
				}
				eds[cur].Focus(l.win, false, rm)
				delta := 1
				if ev.Mods.Shift {
					delta = -1
				}
				next := (cur + delta + len(eds)) % len(eds)
				eds[next].Focus(l.win, true, rm)
				eds[next].SelectAll()
				l.win.Invalidate()
				return
			}
		}
		for _, ed := range eds {
			if ed.Focused() {
				if _, dirty := ed.HandleEvent(l.win, ev, th); dirty {
					l.win.Invalidate()
				}
				return
			}
		}
		return

	case host.EventChar, host.EventIMEStart, host.EventIMEUpdate, host.EventIMECommit, host.EventIMEEnd:
		for _, ed := range eds {
			if ed.Focused() {
				if _, dirty := ed.HandleEvent(l.win, ev, th); dirty {
					l.win.Invalidate()
				}
				return
			}
		}
		return
	}

	if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft {
		for _, ed := range eds {
			if !ed.Bounds().Contains(ev.X, ev.Y) {
				ed.Focus(l.win, false, rm)
			}
		}
	}

	dirty := false
	bts := []*widget.Button{&l.regBrowseBt, &l.regSaveBt, &l.regCancelBt}
	if l.regEditID != "" {
		bts = append(bts, &l.regDeleteBt)
	}
	for _, bt := range bts {
		c, d := bt.HandleEvent(l.win, ev, th)
		if d {
			dirty = true
		}
		if c {
			if dirty || ev.Kind == host.EventMouseDown || ev.Kind == host.EventMouseUp {
				l.win.Invalidate()
			}
			return
		}
	}
	for _, ed := range eds {
		c, d := ed.HandleEvent(l.win, ev, th)
		if d {
			dirty = true
		}
		if c {
			if dirty || ev.Kind == host.EventMouseDown || ev.Kind == host.EventMouseUp {
				l.win.Invalidate()
			}
			return
		}
	}
	if dirty {
		l.win.Invalidate()
	}
}

func (l *Launcher) handleEvent(ev host.Event) {
	th := theme.Current()
	now := time.Now()

	if ev.Kind == host.EventDeactivate || ev.Kind == host.EventBlur {
		if l.suppressHide || l.regOpen || widget.IsMenuOpen() || l.ed.IMEComposing() || time.Since(l.shownAt) < 60*time.Millisecond {
			return
		}
		if ev.Kind == host.EventBlur && l.win != nil && host.ForegroundWindow() == l.win.HWND() {
			return
		}
		l.Hide()
		return
	}
	if ev.Kind == host.EventResize || ev.Kind == host.EventDPIChange {
		l.syncScrollerBounds()
		l.win.Invalidate()
		return
	}

	if l.regOpen {
		l.handleRegFormEvent(ev, th)
		return
	}

	switch ev.Kind {
	case host.EventKeyDown:
		if ev.Mods.Ctrl && !ev.Mods.Alt && ev.VK == 'P' {
			l.togglePreview()
			return
		}
		if ev.Mods.Ctrl && !ev.Mods.Alt && (ev.VK == 'F' || ev.VK == 'L') {
			l.focusSearchBox(th)
			l.ed.SelectAll()
			l.win.Invalidate()
			return
		}
		if l.previewEd != nil && l.previewEd.Focused() {
			if ev.VK == win.VK_ESCAPE {
				l.handleEscape()
				return
			}
			if consumed, dirty := l.previewEd.HandleEvent(l.win, ev, th); consumed || dirty {
				if dirty {
					l.win.Invalidate()
				}
				return
			}
		}
		if !l.ed.IMEComposing() {
			switch ev.VK {
			case win.VK_ESCAPE:
				l.handleEscape()
				return
			case win.VK_DOWN:
				l.moveSelectionVertical(1)
				return
			case win.VK_UP:
				l.moveSelectionVertical(-1)
				return
			case win.VK_LEFT:
				if !ev.Mods.Ctrl && !ev.Mods.Shift && !ev.Mods.Alt &&
					(l.ed.Len() == 0 || (l.ed.CaretAtEnd() && l.recentSelected > 0)) && l.moveGridHorizontal(-1) {
					return
				}
			case win.VK_RIGHT:
				if !ev.Mods.Ctrl && !ev.Mods.Shift && !ev.Mods.Alt &&
					(l.ed.Len() == 0 || l.ed.CaretAtEnd()) && l.moveGridHorizontal(1) {
					return
				}
			case win.VK_NEXT: // PageDown
				l.moveSelectionVertical(launcherMaxVisibleRows - 1)
				return
			case win.VK_PRIOR: // PageUp
				l.moveSelectionVertical(-(launcherMaxVisibleRows - 1))
				return
			case win.VK_RETURN:
				l.executeActiveItem(ev.Mods.Ctrl)
				return
			case win.VK_TAB:
				if it, ok := l.activeSelectedItem(); ok {
					l.openActionMenuForItem(it, l.selectedMenuAnchorPx())
				}
				return
			case win.VK_BACK:
				if l.ed.Text() == "f " || l.ed.Text() == "cb " || l.ed.Text() == "w " || l.ed.Text() == "v " {
					l.ed.SetText("")
					l.runQuery("")
					return
				}
			}

			if ev.Mods.Ctrl && !ev.Mods.Alt && ev.VK == 'N' {
				l.openRegForm(&launcher.ShortcutDraft{})
				return
			}
			if ev.Mods.Ctrl && !ev.Mods.Alt && ev.VK == 'E' {
				if it, ok := l.activeSelectedItem(); ok && it.ProviderID == launcher.ProviderShortcuts && strings.HasPrefix(it.Key, "shortcut:") {
					id := strings.TrimPrefix(it.Key, "shortcut:")
					if id != "" && id != "action:register" {
						l.applyActionResult(launcher.ActionResult{EditShortcutID: id})
						return
					}
				}
			}
			if ev.Mods.Ctrl && !ev.Mods.Alt && ev.VK == 'C' && !l.ed.HasSelection() {
				l.executeCopyActive(ev.Mods.Shift)
				return
			}
			if ev.Mods.Alt && !ev.Mods.Ctrl && ev.VK >= '1' && ev.VK <= '9' {
				l.ExecuteQuickIndex(int(ev.VK - '1'))
				return
			}
		}

		if _, dirty := l.ed.HandleEvent(l.win, ev, th); dirty {
			l.win.Invalidate()
		}
		return

	case host.EventChar, host.EventIMEStart, host.EventIMEUpdate, host.EventIMECommit, host.EventIMEEnd:
		if l.previewEd != nil && l.previewEd.Focused() {
			if ev.Kind == host.EventChar && (ev.Mods.Ctrl || ev.Mods.Alt || ev.Rune < 0x20 || ev.Rune == 0x7F) {
				return
			}
			l.focusSearchBox(th)
		}
		if _, dirty := l.ed.HandleEvent(l.win, ev, th); dirty {
			l.win.Invalidate()
		}
		return

	case host.EventMouseWheel:
		if l.showPreview && l.previewEd != nil && !l.previewEd.Bounds().Empty() && l.previewEd.Bounds().Contains(ev.X, ev.Y) {
			if _, dirty := l.previewEd.HandleEvent(l.win, ev, th); dirty {
				l.win.Invalidate()
			}
			return
		}
		if l.recentScroller.MaxOffset() > 0 && l.recentGridRect.Contains(ev.X, ev.Y) {
			l.recentScroller.OnWheel(ev.WheelDelta, host.WheelScrollLines(), now, th.ReducedMotion)
			l.win.Invalidate()
			return
		}
		if l.listRect.Contains(ev.X, ev.Y) || !l.ed.Bounds().Contains(ev.X, ev.Y) {
			l.scroller.OnWheel(ev.WheelDelta, host.WheelScrollLines(), now, th.ReducedMotion)
			l.win.Invalidate()
		}
		return

	case host.EventMouseMove:
		if l.previewEd != nil && l.previewEd.Dragging() {
			if _, dirty := l.previewEd.HandleEvent(l.win, ev, th); dirty {
				l.win.Invalidate()
			}
			return
		}
		if !l.listRect.Empty() {
			if consumed, dirty := l.scroller.HandlePointer(1, false, ev.X, ev.Y, l.listRect, now, th.ReducedMotion, func(cap bool) {
				if cap {
					l.win.SetCapture()
				} else {
					l.win.ReleaseCapture()
				}
			}); consumed || dirty {
				l.win.Invalidate()
				if consumed {
					return
				}
			}
		}
		l.updateHover(ev.X, ev.Y, now)
		if l.showPreview && l.previewEd != nil && !l.previewEd.Bounds().Empty() {
			if _, dirty := l.previewEd.HandleEvent(l.win, ev, th); dirty {
				l.win.Invalidate()
			}
		}
		if _, dirty := l.ed.HandleEvent(l.win, ev, th); dirty {
			l.win.Invalidate()
		}
		return

	case host.EventMouseLeave:
		_, dirty := l.scroller.HandlePointer(2, false, ev.X, ev.Y, l.listRect, now, th.ReducedMotion, nil)
		changed := dirty || l.hovered != -1 || l.recentHovered != -1 || l.hoverMode != -1 || l.hoverSort || l.hoverAddSc || l.hoverPrev || l.hoverRecentExp
		l.hovered = -1
		l.recentHovered = -1
		l.hoverMode = -1
		l.hoverSort = false
		l.hoverAddSc = false
		l.hoverPrev = false
		l.hoverRecentExp = false
		l.tooltip.Dismiss()
		_, edDirty := l.ed.HandleEvent(l.win, ev, th)
		var pvDirty bool
		if l.previewEd != nil {
			_, pvDirty = l.previewEd.HandleEvent(l.win, ev, th)
		}
		if edDirty || pvDirty || changed {
			l.win.Invalidate()
		}
		return

	case host.EventMouseDown:
		if !l.listRect.Empty() {
			if consumed, dirty := l.scroller.HandlePointer(3, ev.Button == host.ButtonLeft, ev.X, ev.Y, l.listRect, now, th.ReducedMotion, func(cap bool) {
				if cap {
					l.win.SetCapture()
				} else {
					l.win.ReleaseCapture()
				}
			}); consumed {
				if dirty {
					l.win.Invalidate()
				}
				return
			}
		}

		if l.showPreview && l.previewEd != nil && !l.previewEd.Bounds().Empty() && l.previewEd.Bounds().Contains(ev.X, ev.Y) {
			l.focusPreview(th)
			if ev.Button == host.ButtonRight {
				l.win.Invalidate()
				l.openPreviewContextMenu(host.CursorPos())
				return
			}
			if _, dirty := l.previewEd.HandleEvent(l.win, ev, th); dirty {
				l.win.Invalidate()
			}
			return
		}
		l.focusSearchBox(th)
		if ev.Button == host.ButtonLeft {
			if l.prevBtnR.Contains(ev.X, ev.Y) {
				l.togglePreview()
				return
			}
			for i, mr := range l.modeRects {
				if mr.Contains(ev.X, ev.Y) {
					l.setModePrefix(launcher.Mode(i))
					return
				}
			}
			if !l.sortRect.Empty() && l.sortRect.Contains(ev.X, ev.Y) {
				l.cycleFileSort()
				return
			}
			if !l.addScRect.Empty() && l.addScRect.Contains(ev.X, ev.Y) {
				l.openRegForm(&launcher.ShortcutDraft{})
				return
			}
			if !l.recentExpRect.Empty() && l.recentExpRect.Contains(ev.X, ev.Y) {
				l.recentExpanded = !l.recentExpanded
				l.recentScroller.SetImmediate(0)
				l.repositionAndSize()
				l.win.Invalidate()
				return
			}
			if gIdx := l.hitGridTile(ev.X, ev.Y); gIdx >= 0 {
				l.inRecentGrid = true
				l.recentSelected = gIdx
				if grid := l.visibleGridItems(); gIdx < len(grid) {
					// Single-click launches icon grid tiles immediately (just like uTools!).
					l.executeGivenItem(grid[gIdx], ev.Mods.Ctrl)
				}
				return
			}
			if idx := l.hitRow(ev.X, ev.Y); idx >= 0 {
				l.inRecentGrid = false
				l.selected = idx
				if l.showPreview {
					l.refreshPreview()
				}
				l.win.Invalidate()
				return
			}
		} else if ev.Button == host.ButtonRight {
			if gIdx := l.hitGridTile(ev.X, ev.Y); gIdx >= 0 {
				l.inRecentGrid = true
				l.recentSelected = gIdx
				l.win.Invalidate()
				if grid := l.visibleGridItems(); gIdx < len(grid) {
					l.openActionMenuForItem(grid[gIdx], host.CursorPos())
				}
				return
			}
			if idx := l.hitRow(ev.X, ev.Y); idx >= 0 {
				l.inRecentGrid = false
				l.selected = idx
				l.win.Invalidate()
				if list := l.lowerListItems(); idx < len(list) {
					l.openActionMenuForItem(list[idx], host.CursorPos())
				}
				return
			}
		}

		if _, dirty := l.ed.HandleEvent(l.win, ev, th); dirty {
			l.win.Invalidate()
		}
		return

	case host.EventMouseDoubleClick:
		if ev.Button == host.ButtonLeft {
			if l.showPreview && l.previewEd != nil && !l.previewEd.Bounds().Empty() && l.previewEd.Bounds().Contains(ev.X, ev.Y) {
				l.focusPreview(th)
				if _, dirty := l.previewEd.HandleEvent(l.win, ev, th); dirty {
					l.win.Invalidate()
				}
				return
			}
			if idx := l.hitRow(ev.X, ev.Y); idx >= 0 {
				if list := l.lowerListItems(); idx < len(list) {
					l.executeGivenItem(list[idx], ev.Mods.Ctrl)
				}
				return
			}
		}
		if _, dirty := l.ed.HandleEvent(l.win, ev, th); dirty {
			l.win.Invalidate()
		}
		return

	case host.EventMouseUp:
		if l.previewEd != nil && l.previewEd.Dragging() {
			if _, dirty := l.previewEd.HandleEvent(l.win, ev, th); dirty {
				l.win.Invalidate()
			}
			return
		}
		if consumed, dirty := l.scroller.HandlePointer(4, ev.Button == host.ButtonLeft, ev.X, ev.Y, l.listRect, now, th.ReducedMotion, func(cap bool) {
			if cap {
				l.win.SetCapture()
			} else {
				l.win.ReleaseCapture()
			}
		}); consumed || dirty {
			l.win.Invalidate()
			if consumed {
				return
			}
		}
		if _, dirty := l.ed.HandleEvent(l.win, ev, th); dirty {
			l.win.Invalidate()
		}
		return
	}
}

func (l *Launcher) selectedMenuAnchorPx() image.Point {
	bounds := l.win.BoundsPx()
	scale := float32(l.win.DPI()) / 96.0
	if scale <= 0 {
		scale = 1
	}
	if l.inRecentGrid && !l.recentGridRect.Empty() {
		col := l.recentSelected % launcherGridCols
		row := l.recentSelected / launcherGridCols
		tileW := l.recentGridRect.W / float32(launcherGridCols)
		xDIP := l.recentGridRect.X + float32(col)*tileW + tileW*0.5
		yDIP := l.recentGridRect.Y + float32(row)*launcherGridTileH - l.recentScroller.Offset() + launcherGridTileH*0.6
		return image.Pt(
			bounds.Min.X+int(math.Round(float64(xDIP*scale))),
			bounds.Min.Y+int(math.Round(float64(yDIP*scale))),
		)
	}
	rowY := l.listRect.Y + float32(l.selected*launcherRowH) - l.scroller.Offset() + launcherRowH*0.5
	rowY = max(l.listRect.Y+16, min(rowY, l.listRect.Bottom()-16))
	xDIP := l.listRect.Right() - 180
	return image.Pt(
		bounds.Min.X+int(math.Round(float64(xDIP*scale))),
		bounds.Min.Y+int(math.Round(float64(rowY*scale))),
	)
}

func (l *Launcher) hitGridTile(x, y float32) int {
	grid := l.visibleGridItems()
	if len(grid) == 0 || !l.recentGridRect.Contains(x, y) {
		return -1
	}
	tileW := l.recentGridRect.W / float32(launcherGridCols)
	if tileW <= 1 {
		return -1
	}
	col := int((x - l.recentGridRect.X) / tileW)
	if col < 0 || col >= launcherGridCols {
		return -1
	}
	relY := y - l.recentGridRect.Y + l.recentScroller.Offset()
	if relY < 0 {
		return -1
	}
	row := int(relY) / launcherGridTileH
	idx := row*launcherGridCols + col
	if idx < 0 || idx >= len(grid) {
		return -1
	}
	return idx
}

func (l *Launcher) hitRow(x, y float32) int {
	list := l.lowerListItems()
	if !l.listRect.Contains(x, y) || len(list) == 0 {
		return -1
	}
	relY := y - l.listRect.Y + l.scroller.Offset()
	if relY < 0 {
		return -1
	}
	idx := int(relY) / launcherRowH
	if idx < 0 || idx >= len(list) {
		return -1
	}
	return idx
}

func (l *Launcher) gridTileRect(idx int) gfx.Rect {
	if idx < 0 || l.recentGridRect.Empty() {
		return gfx.Rect{}
	}
	tileW := l.recentGridRect.W / float32(launcherGridCols)
	col := idx % launcherGridCols
	row := idx / launcherGridCols
	ty := l.recentGridRect.Y + float32(row*launcherGridTileH) - l.recentScroller.Offset()
	return gfx.Rect{
		X: l.recentGridRect.X + float32(col)*tileW + 2,
		Y: ty + 3,
		W: tileW - 4,
		H: launcherGridTileH - 6,
	}
}

func (l *Launcher) updateHover(x, y float32, now time.Time) {
	newTile := l.hitGridTile(x, y)
	newRow := l.hitRow(x, y)
	newMode := -1
	for i, mr := range l.modeRects {
		if mr.Contains(x, y) {
			newMode = i
			break
		}
	}
	newSort := !l.sortRect.Empty() && l.sortRect.Contains(x, y)
	newAddSc := !l.addScRect.Empty() && l.addScRect.Contains(x, y)
	newPrev := l.prevBtnR.Contains(x, y)
	newExp := !l.recentExpRect.Empty() && l.recentExpRect.Contains(x, y)

	if newPrev {
		l.tooltip.SetTargetWithShortcut(i18n.Tr("切换预览"), "Ctrl+P", l.prevBtnR, now)
	} else if newTile >= 0 {
		if grid := l.visibleGridItems(); newTile < len(grid) {
			it := grid[newTile]
			tip := it.Title
			if it.Subtitle != "" && it.Subtitle != it.Title && it.Subtitle != "应用程序" {
				tip = it.Title + " · " + it.Subtitle
			}
			l.tooltip.SetTarget(tip, l.gridTileRect(newTile), now)
		}
	} else {
		l.tooltip.Dismiss()
	}

	if newTile != l.recentHovered || newRow != l.hovered || newMode != l.hoverMode ||
		newSort != l.hoverSort || newAddSc != l.hoverAddSc || newPrev != l.hoverPrev ||
		newExp != l.hoverRecentExp {
		l.recentHovered = newTile
		l.hovered = newRow
		l.hoverMode = newMode
		l.hoverSort = newSort
		l.hoverAddSc = newAddSc
		l.hoverPrev = newPrev
		l.hoverRecentExp = newExp
		l.win.Invalidate()
	}

	// Always set accurate cursor so IBeam never sticks outside editable/selectable regions.
	inPrevEd := l.showPreview && l.previewEd != nil && !l.previewEd.Bounds().Empty() && l.previewEd.Bounds().Contains(x, y)
	if newTile >= 0 || newRow >= 0 || newMode >= 0 || newSort || newAddSc || newPrev || newExp {
		l.win.SetCursor(host.CursorHand)
	} else if !inPrevEd && !l.ed.Bounds().Contains(x, y) {
		l.win.SetCursor(host.CursorArrow)
	}
}

func (l *Launcher) render(c *gfx.Canvas, now time.Time) bool {
	th := theme.Current()
	pal := th.Palette
	w, h := c.Width(), c.Height()
	keepAnim := false

	// Root Fluent surface
	if !th.Transparent {
		c.FillRect(gfx.Rect{W: w, H: h}, pal.WindowBg)
	} else {
		c.FillRect(gfx.Rect{W: w, H: h}, pal.WindowBg.WithAlpha(0.76))
	}
	c.StrokeRoundedRect(gfx.Rect{X: 0.5, Y: 0.5, W: w - 1, H: h - 1}, theme.RadiusWindow, pal.StrokeStrong, 1)

	// 1. Top Search Bar (or Registration Form Header)
	if l.regOpen {
		l.drawRegHeader(c, th, w)
		c.Line(12, launcherSearchBarH, w-12, launcherSearchBarH, pal.Stroke, 1, false)
		bodyR := gfx.Rect{X: 0, Y: launcherSearchBarH, W: w, H: max(0, h-launcherSearchBarH)}
		if l.drawRegFormBody(c, th, bodyR, now) {
			keepAnim = true
		}
		return keepAnim
	}

	l.prevBtnR = gfx.Rect{X: w - 48, Y: 14, W: 32, H: 32}
	l.ed.SetBounds(gfx.Rect{X: 12, Y: 8, W: w - 68, H: launcherSearchBarH - 16})
	if l.ed.Draw(c, th, now) {
		keepAnim = true
	}

	// Preview pane toggle icon button (optically aligned with right 16 DIP margin)
	prevBg := gfx.Color{}
	if l.showPreview {
		prevBg = pal.Accent.WithAlpha(0.15)
	} else if l.hoverPrev {
		prevBg = pal.Hover
	}
	if prevBg.A > 0 {
		c.FillRoundedRect(l.prevBtnR, 6, prevBg)
	}
	if l.showPreview {
		c.StrokeRoundedRect(l.prevBtnR, 6, pal.Accent.WithAlpha(0.32), 1)
	}
	prevCol := pal.Ink2
	if l.showPreview {
		prevCol = pal.Accent
	}
	icons.Draw(c, icons.PanelLeft, l.prevBtnR.Inset(8, 8), prevCol)

	// Subtle inset hairline under search header (no double-boxed divider below mode bar)
	c.Line(16, launcherSearchBarH, w-16, launcherSearchBarH, pal.Stroke.MulAlpha(0.65), 1, false)

	// 2. Unified Segmented Mode Bar + Quick Action
	stripY := float32(launcherSearchBarH)
	l.drawModeStrip(c, th, stripY, w)

	// 3. Main Body (Recent Icon Grid + Result List + optional Preview Pane)
	bodyTop := stripY + launcherModeStripH
	bodyH := max(0, h-bodyTop-launcherBottomPadDIP)
	mainW := w
	var previewRect gfx.Rect
	if l.showPreview && w >= launcherWidthPreviewDIP-40 && len(l.resp.Items) > 0 {
		mainW = w - launcherPreviewPaneDIP
		previewRect = gfx.Rect{X: mainW, Y: bodyTop, W: launcherPreviewPaneDIP, H: bodyH}
	}

	curY := bodyTop
	l.recentGridRect = gfx.Rect{}
	l.recentExpRect = gfx.Rect{}
	l.listRect = gfx.Rect{}

	gridItems, gridTotal, gridKind := l.gridSection()
	listItems := l.lowerListItems()

	// Compact answer rows (calc / devtool) or text-heavy modes (clipboard / windows)
	if len(listItems) > 0 {
		listH := max(0, bodyTop+bodyH-curY-launcherListPadY*2)
		if len(gridItems) > 0 {
			rows := min(len(listItems), 3)
			listH = float32(rows * launcherRowH)
		}
		l.listRect = gfx.Rect{X: 8, Y: curY + launcherListPadY, W: mainW - 16, H: listH}
		scrollOff, scrollAnim := l.scroller.Update(now)
		if scrollAnim {
			keepAnim = true
		}
		l.drawResultList(c, th, l.listRect, listItems, scrollOff)
		curY = l.listRect.Bottom() + launcherListPadY
		if len(gridItems) > 0 {
			c.Line(14, curY, mainW-14, curY, pal.Stroke.MulAlpha(0.75), 1, false)
			curY += 2
		}
	}

	// Horizontal 9-column icon grid (Recently Used / Quick Start / Search Best Matches)
	if len(gridItems) > 0 {
		visItems := l.visibleGridItems()
		visRows := l.gridVisibleRows(len(visItems), gridKind)
		gridH := float32(visRows * launcherGridTileH)
		headerR := gfx.Rect{X: launcherGridPadX, Y: curY, W: mainW - launcherGridPadX*2, H: launcherGridHeaderH}
		gridR := gfx.Rect{X: launcherGridPadX, Y: curY + launcherGridHeaderH, W: mainW - launcherGridPadX*2, H: gridH}
		l.recentGridRect = gridR

		gridOff, gridAnim := l.recentScroller.Update(now)
		if gridAnim {
			keepAnim = true
		}
		l.drawRecentGrid(c, th, headerR, gridR, visItems, gridTotal, gridKind, gridOff)
	} else if len(listItems) == 0 {
		remH := max(0, bodyTop+bodyH-curY-launcherListPadY*2)
		l.listRect = gfx.Rect{X: 8, Y: curY + launcherListPadY, W: mainW - 16, H: remH}
		l.drawResultList(c, th, l.listRect, nil, 0)
	}

	if l.previewEd != nil {
		l.previewEd.SetBounds(gfx.Rect{})
	}
	if !previewRect.Empty() {
		c.FillRect(previewRect, pal.Layer.MulAlpha(0.42))
		c.Line(previewRect.X, previewRect.Y, previewRect.X, previewRect.Bottom(), pal.Stroke, 1, false)
		if l.drawPreviewPane(c, th, previewRect, now) {
			keepAnim = true
		}
	}

	if l.hasPendingConfirm(now) {
		barR := gfx.Rect{X: 16, Y: h - 34, W: w - 32, H: 26}
		c.FillRoundedRect(barR, 6, pal.Danger.WithAlpha(0.18))
		c.StrokeRoundedRect(barR, 6, pal.Danger.WithAlpha(0.55), 1)
		msg := i18n.Trf("再次按 Enter 确认：%s", l.confirmPrompt)
		if l.confirmSecondary {
			msg = i18n.Trf("再次按 Ctrl+Enter 确认：%s", l.confirmPrompt)
		}
		c.DrawText(msg, barR.Inset(10, 0), gfx.TextStyle{
			Family: th.FontSans, Size: 12, Weight: 600, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Ellipsis: true,
		}, pal.Danger)
	}

	if l.tooltip.Draw(c, th, now) {
		keepAnim = true
	}

	return keepAnim
}

func (l *Launcher) drawModeStrip(c *gfx.Canvas, th *theme.Theme, y, w float32) {
	pal := th.Palette
	tabs := [4]struct {
		label string
		key   string
	}{
		{i18n.Tr("全部"), ""},
		{i18n.Tr("文件"), "f"},
		{i18n.Tr("剪贴板"), "cb"},
		{i18n.Tr("窗口"), "w"},
	}

	lblStyle := gfx.TextStyle{
		Family: th.FontSans,
		Size:   12,
		Weight: 500,
		Align:  gfx.AlignLeading,
		VAlign: gfx.VAlignCenter,
	}
	keyStyle := gfx.TextStyle{
		Family: th.FontMono,
		Size:   10,
		Weight: 500,
		Align:  gfx.AlignLeading,
		VAlign: gfx.VAlignCenter,
	}

	// Pre-measure tabs with matching style & bounds so DrawText reuses the cached DWrite layouts.
	var tabW, lblW, keyTextW, keyW [4]float32
	totalTrackW := float32(6)
	for i, tab := range tabs {
		st := lblStyle
		if l.resp.Mode == launcher.Mode(i) {
			st.Weight = 600
		}
		tw, _ := c.Device().MeasureText(tab.label, st, 100, 24)
		lblW[i] = tw
		if tab.key != "" {
			mw, _ := c.Device().MeasureText(tab.key, keyStyle, 40, 15)
			keyTextW[i] = mw
			keyW[i] = mw + 8
		}
		pw := 10 + tw + 10
		if keyW[i] > 0 {
			pw += 5 + keyW[i]
		}
		tabW[i] = pw
		totalTrackW += pw + 2
	}
	totalTrackW += 2

	trackR := gfx.Rect{X: 16, Y: y + 7, W: totalTrackW, H: 30}
	c.FillRoundedRect(trackR, 8, pal.Layer)
	c.StrokeRoundedRect(trackR, 8, pal.Stroke.MulAlpha(0.75), 1)

	x := trackR.X + 3
	for i, tab := range tabs {
		r := gfx.Rect{X: x, Y: trackR.Y + 3, W: tabW[i], H: 24}
		l.modeRects[i] = r

		active := l.resp.Mode == launcher.Mode(i)
		if active {
			c.FillRoundedRect(r, 6, pal.LayerStrong)
			c.StrokeRoundedRect(r, 6, pal.StrokeStrong, 1)
		} else if l.hoverMode == i {
			c.FillRoundedRect(r, 6, pal.Hover)
		}

		fg := pal.Ink2
		st := lblStyle
		if active {
			fg = pal.Ink
			st.Weight = 600
		}
		c.DrawText(tab.label, gfx.Rect{X: r.X + 10, Y: r.Y, W: 100, H: 24}, st, fg)

		if keyW[i] > 0 {
			kr := gfx.Rect{X: r.X + 10 + lblW[i] + 5, Y: r.Y + (r.H-15)*0.5, W: keyW[i], H: 15}
			kBg := pal.Control.MulAlpha(0.85)
			kFg := pal.Ink3
			if active {
				kBg = pal.Accent.WithAlpha(0.16)
				kFg = pal.Accent
			}
			c.FillRoundedRect(kr, 4, kBg)
			c.DrawText(tab.key, gfx.Rect{X: kr.X + (kr.W-keyTextW[i])*0.5, Y: kr.Y, W: 40, H: 15}, keyStyle, kFg)
		}
		x += tabW[i] + 2
	}

	// Right side: optically matched "+ 快捷项" action button (or Sort button in ModeFiles)
	l.sortRect = gfx.Rect{}
	l.addScRect = gfx.Rect{}
	btnStyle := gfx.TextStyle{
		Family: th.FontSans,
		Size:   11.5,
		Weight: 500,
		Align:  gfx.AlignCenter,
		VAlign: gfx.VAlignCenter,
	}
	if l.resp.Mode == launcher.ModeFiles && l.opts.Engine != nil {
		sf, asc := l.opts.Engine.FileSort()
		var sortLbl string
		switch sf {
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
		if sf != filesearch.SortRelevance {
			if asc {
				sortLbl += " ↑"
			} else {
				sortLbl += " ↓"
			}
		}
		tw, _ := c.Device().MeasureText(sortLbl, btnStyle, 140, 24)
		pw := tw + 18
		r := gfx.Rect{X: w - pw - 16, Y: trackR.Y, W: pw, H: 30}
		l.sortRect = r
		bg := pal.Layer
		fg := pal.Ink2
		if l.hoverSort {
			bg = pal.ControlHover
			fg = pal.Ink
		}
		c.FillRoundedRect(r, 7, bg)
		c.StrokeRoundedRect(r, 7, pal.Stroke, 1)
		c.DrawText(sortLbl, r, btnStyle, fg)
	} else {
		addLbl := i18n.Tr("+ 快捷项")
		tw, _ := c.Device().MeasureText(addLbl, btnStyle, 120, 24)
		pw := tw + 18
		r := gfx.Rect{X: w - pw - 16, Y: trackR.Y, W: pw, H: 30}
		l.addScRect = r
		bg := pal.Layer
		fg := pal.Ink2
		stroke := pal.Stroke
		if l.hoverAddSc {
			bg = pal.Accent.WithAlpha(0.14)
			fg = pal.Accent
			stroke = pal.Accent.WithAlpha(0.35)
		}
		c.FillRoundedRect(r, 7, bg)
		c.StrokeRoundedRect(r, 7, stroke, 1)
		c.DrawText(addLbl, r, btnStyle, fg)
	}
}

func (l *Launcher) drawRecentGrid(c *gfx.Canvas, th *theme.Theme, headerR, gridR gfx.Rect, items []launcher.Item, total int, kind launcherGridKind, scrollOff float32) {
	pal := th.Palette

	var hdrTitle string
	switch kind {
	case gridKindRecent:
		hdrTitle = i18n.Tr("最近使用")
	case gridKindSearch:
		hdrTitle = i18n.Tr("最佳匹配")
	default:
		hdrTitle = i18n.Tr("快速开始")
	}
	c.DrawText(hdrTitle, gfx.Rect{X: headerR.X + 4, Y: headerR.Y + 4, W: 180, H: headerR.H - 4}, gfx.TextStyle{
		Family: th.FontSans,
		Size:   12,
		Weight: 600,
		VAlign: gfx.VAlignCenter,
	}, pal.Ink2)

	if kind != gridKindSearch && (total > launcherGridCols || l.recentExpanded) {
		expLbl := i18n.Trf("展开 (%d)", total)
		if l.recentExpanded {
			expLbl = i18n.Tr("收起")
		}
		es := gfx.TextStyle{
			Family:  th.FontSans,
			Size:    11.5,
			Weight:  500,
			Align:   gfx.AlignCenter,
			VAlign:  gfx.VAlignCenter,
			Tabular: true,
		}
		ew, _ := c.Device().MeasureText(expLbl, es, 120, 22)
		er := gfx.Rect{X: headerR.Right() - (ew + 12), Y: headerR.Y + 5, W: ew + 12, H: 22}
		l.recentExpRect = er
		fg := pal.Ink3
		if l.hoverRecentExp {
			c.FillRoundedRect(er, 5, pal.Hover)
			fg = pal.Accent
		}
		c.DrawText(expLbl, er, es, fg)
	}

	// 9-column balanced horizontal icon tiles
	c.PushClip(gridR)
	tileW := gridR.W / float32(launcherGridCols)
	for i, it := range items {
		col := i % launcherGridCols
		row := i / launcherGridCols
		ty := gridR.Y + float32(row*launcherGridTileH) - scrollOff
		if ty+launcherGridTileH < gridR.Y || ty > gridR.Bottom() {
			continue
		}
		tileR := gfx.Rect{
			X: gridR.X + float32(col)*tileW + 2,
			Y: ty + 3,
			W: tileW - 4,
			H: launcherGridTileH - 6,
		}

		selected := l.inRecentGrid && i == l.recentSelected
		hovered := i == l.recentHovered
		if selected {
			// Calm elevated neutral card + crisp subtle accent rim so vibrant app icons never clash.
			c.FillRoundedRect(tileR, 10, pal.LayerStrong)
			c.FillRoundedRect(tileR, 10, pal.Accent.WithAlpha(0.08))
			c.StrokeRoundedRect(tileR, 10, pal.Accent.WithAlpha(0.45), 1)
		} else if hovered {
			c.FillRoundedRect(tileR, 10, pal.Hover)
		}

		// Centered 40x40 app / tool icon slot
		iconR := gfx.Rect{
			X: tileR.X + (tileR.W-40)*0.5,
			Y: tileR.Y + 9,
			W: 40,
			H: 40,
		}
		l.drawGridTileIcon(c, th, iconR, it)

		if it.Pinned {
			c.FillCircle(tileR.Right()-8, tileR.Y+9, 2.5, pal.Accent)
		}

		lblCol := pal.Ink2
		if selected || hovered {
			lblCol = pal.Ink
		}
		lblR := gfx.Rect{
			X: tileR.X + 3,
			Y: iconR.Bottom() + 6,
			W: tileR.W - 6,
			H: tileR.Bottom() - iconR.Bottom() - 8,
		}
		c.DrawText(it.Title, lblR, gfx.TextStyle{
			Family:      th.FontSans,
			Size:        11.5,
			Weight:      400,
			Align:       gfx.AlignCenter,
			VAlign:      gfx.VAlignNear,
			Wrap:        true,
			Ellipsis:    true,
			LineSpacing: 14.5,
		}, lblCol)
	}
	c.PopClip()

	if l.recentScroller.MaxOffset() > 0 {
		if thumb, ok := l.recentScroller.ThumbRect(gridR); ok {
			op, _ := l.recentScroller.BarState()
			col := pal.ScrollThumb
			if thumb.W > 5 {
				col = pal.ScrollThumbHover
			}
			c.FillRoundedRect(thumb, thumb.W*0.5, col.MulAlpha(op))
		}
	}
}

func (l *Launcher) drawGridTileIcon(c *gfx.Canvas, th *theme.Theme, box gfx.Rect, it launcher.Item) {
	if it.IconPath != "" && l.win != nil && l.icons != nil {
		if bmp := l.icons.Bitmap(l.win.Surface(), it.IconPath, it.IsDir); bmp != nil {
			// Crisp arrow-free shell icon with high-quality cubic resampling for both 1x and HiDPI.
			c.DrawBitmapSrc(bmp, box.Inset(1, 1), nil, 1, com.D2D1_INTERPOLATION_MODE_HIGH_QUALITY_CUBIC)
			return
		}
	}
	drawBuiltInAppBadge(c, th, box, it.IconKind)
}

// builtInIconFill returns a clean, modern flat brand color for each first-party SnipGlyph tool.
func builtInIconFill(kind launcher.IconKind) gfx.Color {
	switch kind {
	case launcher.IconSearch:
		return gfx.Hex(0x2563EB, 1) // Crisp Cobalt Blue
	case launcher.IconSnip:
		return gfx.Hex(0x0EA5E9, 1) // Clean Sky Blue
	case launcher.IconOCR:
		return gfx.Hex(0x4F46E5, 1) // Deep Indigo
	case launcher.IconTranslate:
		return gfx.Hex(0x7C3AED, 1) // Clear Violet
	case launcher.IconPin:
		return gfx.Hex(0xEA580C, 1) // Warm Tangerine
	case launcher.IconImage:
		return gfx.Hex(0xE11D48, 1) // Coral Rose
	case launcher.IconCalc:
		return gfx.Hex(0x10B981, 1) // Fresh Emerald
	case launcher.IconCode:
		return gfx.Hex(0x14B8A6, 1) // Crisp Teal
	case launcher.IconClipboard:
		return gfx.Hex(0x0284C7, 1) // Ocean Cyan
	case launcher.IconWindow:
		return gfx.Hex(0x3B82F6, 1) // Bright Blue
	case launcher.IconWeb:
		return gfx.Hex(0x2563EB, 1) // Azure
	case launcher.IconClock:
		return gfx.Hex(0x64748B, 1) // Cool Slate
	case launcher.IconSystem:
		return gfx.Hex(0x52525B, 1) // Neutral Graphite
	case launcher.IconFolder:
		return gfx.Hex(0xD97706, 1) // Warm Amber
	default:
		return gfx.Hex(0x4F46E5, 1) // Indigo
	}
}

// drawBuiltInAppBadge paints a crisp, flat modern rounded-square app icon with
// zero specular glare or heavy shadows, matching clean native utility tiles.
func drawBuiltInAppBadge(c *gfx.Canvas, th *theme.Theme, box gfx.Rect, kind launcher.IconKind) {
	pal := th.Palette
	rad := box.W * 0.24
	fill := builtInIconFill(kind)

	c.FillRoundedRect(box, rad, fill)

	inset := box.W * 0.23
	glyphR := box.Inset(inset, inset)
	id, _ := mapLauncherVectorIcon(kind, pal)
	icons.DrawWeighted(c, id, glyphR, gfx.RGBA(255, 255, 255, 0.96), 1.30)
}

func iconAccentTone(k launcher.IconKind, pal theme.Palette) gfx.Color {
	switch k {
	case launcher.IconSearch:
		return gfx.Hex(0x3B82F6, 1) // crisp blue
	case launcher.IconSnip:
		return gfx.Hex(0x0EA5E9, 1) // sky cyan
	case launcher.IconOCR:
		return gfx.Hex(0x818CF8, 1) // soft indigo
	case launcher.IconTranslate:
		return gfx.Hex(0x2DD4BF, 1) // refined teal
	case launcher.IconPin:
		return gfx.Hex(0xF59E0B, 1) // warm amber
	case launcher.IconClipboard:
		return gfx.Hex(0xA78BFA, 1) // calm violet
	case launcher.IconImage:
		return gfx.Hex(0x34D399, 1) // fresh emerald
	case launcher.IconFolder:
		return gfx.Hex(0xEAB308, 1) // folder gold
	case launcher.IconFile:
		return gfx.Hex(0x60A5FA, 1) // file blue
	case launcher.IconWeb:
		return gfx.Hex(0x10B981, 1) // web green
	case launcher.IconWindow:
		return gfx.Hex(0x38BDF8, 1) // window sky
	case launcher.IconCalc:
		return gfx.Hex(0xF472B6, 1) // rose math
	case launcher.IconClock:
		return gfx.Hex(0xFB923C, 1) // warm orange
	case launcher.IconSystem:
		return pal.Ink2
	default:
		return pal.Accent
	}
}

func (l *Launcher) drawRegHeader(c *gfx.Canvas, th *theme.Theme, w float32) {
	pal := th.Palette
	title := i18n.Tr("注册快捷启动项")
	if l.regEditID != "" {
		title = i18n.Tr("编辑快捷启动项")
	}
	icons.Draw(c, icons.Sparkles, gfx.Rect{X: 18, Y: 18, W: 20, H: 20}, pal.Accent)
	c.DrawText(title, gfx.Rect{X: 46, Y: 0, W: w - 80, H: launcherSearchBarH}, gfx.TextStyle{
		Family: th.FontSans,
		Size:   15.5,
		Weight: 600,
		VAlign: gfx.VAlignCenter,
	}, pal.Ink)
}

func (l *Launcher) drawRegFormBody(c *gfx.Canvas, th *theme.Theme, r gfx.Rect, now time.Time) bool {
	pal := th.Palette
	keep := false

	padX := float32(20)
	fw := r.W - padX*2
	y := r.Y + 14

	drawFieldLabel := func(lbl string) {
		c.DrawText(lbl, gfx.Rect{X: padX, Y: y, W: fw, H: 18}, gfx.TextStyle{
			Family: th.FontSans, Size: 12, Weight: 500, VAlign: gfx.VAlignCenter,
		}, pal.Ink2)
		y += 22
	}

	// 1. Name
	drawFieldLabel(i18n.Tr("名称"))
	l.regNameEd.SetBounds(gfx.Rect{X: padX, Y: y, W: fw, H: 34})
	if l.regNameEd.Draw(c, th, now) {
		keep = true
	}
	y += 44

	// 2. Keywords
	drawFieldLabel(i18n.Tr("触发关键字"))
	l.regKwEd.SetBounds(gfx.Rect{X: padX, Y: y, W: fw, H: 34})
	if l.regKwEd.Draw(c, th, now) {
		keep = true
	}
	y += 44

	// 3. Target + Browse button
	drawFieldLabel(i18n.Tr("目标程序、文件夹或网址"))
	browseW := float32(82)
	l.regTargetEd.SetBounds(gfx.Rect{X: padX, Y: y, W: fw - browseW - 8, H: 34})
	l.regBrowseBt.Bounds = gfx.Rect{X: padX + fw - browseW, Y: y, W: browseW, H: 34}
	if l.regTargetEd.Draw(c, th, now) {
		keep = true
	}
	if l.regBrowseBt.Draw(c, th, now) {
		keep = true
	}
	y += 44

	// 4. Optional args
	drawFieldLabel(i18n.Tr("附加参数（可选）"))
	l.regArgsEd.SetBounds(gfx.Rect{X: padX, Y: y, W: fw, H: 34})
	if l.regArgsEd.Draw(c, th, now) {
		keep = true
	}
	y += 44

	// Validation error message (if any)
	if l.regErr != "" {
		c.DrawText(l.regErr, gfx.Rect{X: padX, Y: y, W: fw, H: 20}, gfx.TextStyle{
			Family: th.FontSans, Size: 12, VAlign: gfx.VAlignCenter, Ellipsis: true,
		}, pal.Danger)
	}

	// Action buttons row
	btnY := r.Bottom() - 46
	l.regSaveBt.Bounds = gfx.Rect{X: padX + fw - 112, Y: btnY, W: 112, H: 32}
	l.regCancelBt.Bounds = gfx.Rect{X: l.regSaveBt.Bounds.X - 88, Y: btnY, W: 80, H: 32}
	if l.regEditID != "" {
		l.regDeleteBt.Bounds = gfx.Rect{X: padX, Y: btnY, W: 80, H: 32}
		if l.regDeleteBt.Draw(c, th, now) {
			keep = true
		}
	} else {
		l.regDeleteBt.Bounds = gfx.Rect{}
	}
	if l.regCancelBt.Draw(c, th, now) {
		keep = true
	}
	if l.regSaveBt.Draw(c, th, now) {
		keep = true
	}
	return keep
}

func (l *Launcher) drawResultList(c *gfx.Canvas, th *theme.Theme, rect gfx.Rect, items []launcher.Item, scrollOff float32) {
	pal := th.Palette

	if len(items) == 0 {
		msg := i18n.Tr("未找到匹配结果")
		if l.resp.FilesLoading {
			msg = i18n.Tr("正在搜索…")
		}
		c.DrawText(msg, rect, gfx.TextStyle{
			Family: th.FontSans,
			Size:   13.5,
			Align:  gfx.AlignCenter,
			VAlign: gfx.VAlignCenter,
		}, pal.Ink3)
		return
	}

	c.PushClip(rect)
	first := max(0, int(scrollOff)/launcherRowH)
	last := min(len(items)-1, int(scrollOff+rect.H)/launcherRowH+1)

	for i := first; i <= last; i++ {
		ry := rect.Y + float32(i*launcherRowH) - scrollOff
		rowRect := gfx.Rect{X: rect.X, Y: ry + 2, W: rect.W - 6, H: launcherRowH - 4}
		l.drawRow(c, th, rowRect, i, items[i])
	}
	c.PopClip()

	// Overlay scrollbar
	if thumb, ok := l.scroller.ThumbRect(rect); ok {
		op, _ := l.scroller.BarState()
		c.FillRoundedRect(thumb, thumb.W*0.5, pal.ScrollThumb.MulAlpha(op))
	}
}

func (l *Launcher) drawRow(c *gfx.Canvas, th *theme.Theme, r gfx.Rect, idx int, it launcher.Item) {
	pal := th.Palette
	selected := !l.inRecentGrid && idx == l.selected
	hovered := idx == l.hovered

	if selected {
		c.FillRoundedRect(r, 8, pal.SelectedBg)
		c.StrokeRoundedRect(r, 8, pal.Accent.WithAlpha(0.32), 1)
	} else if hovered {
		c.FillRoundedRect(r, 8, pal.Hover)
	}

	// Left 32x32 icon slot
	iconBox := gfx.Rect{X: r.X + 12, Y: r.Y + (r.H-32)*0.5, W: 32, H: 32}
	l.drawItemIcon(c, th, iconBox, it)

	// Right metadata / badge area
	rightEdge := r.Right() - 12
	if l.resp.Mode == launcher.ModeFiles && it.ProviderID == launcher.ProviderFiles {
		metaStyle := gfx.TextStyle{
			Family:  th.FontSans,
			Size:    11,
			Align:   gfx.AlignTrailing,
			VAlign:  gfx.VAlignCenter,
			Tabular: true,
		}
		metaW := float32(138)
		if !it.IsDir && it.FileSize > 0 {
			sz := formatFileBytesShort(it.FileSize)
			c.DrawText(sz, gfx.Rect{X: rightEdge - metaW, Y: r.Y + 6, W: metaW, H: 18}, metaStyle, pal.Ink2)
		}
		if it.FileMtime > 0 {
			mt := time.Unix(int64(it.FileMtime), 0).Format("06-01-02 15:04")
			c.DrawText(mt, gfx.Rect{X: rightEdge - metaW, Y: r.Y + 24, W: metaW, H: 16}, metaStyle, pal.Ink3)
		}
		rightEdge -= metaW + 10
	} else {
		hint := ""
		if selected {
			hint = "↵"
		} else if !l.inRecentGrid && idx < 9 {
			hint = fmt.Sprintf("Alt+%d", idx+1)
		}
		if hint != "" {
			hs := gfx.TextStyle{Family: th.FontSans, Size: 10.5, Weight: 500, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Tabular: true}
			hw, _ := c.Device().MeasureText(hint, hs, 60, 20)
			hr := gfx.Rect{X: rightEdge - (hw + 10), Y: r.Y + (r.H-20)*0.5, W: hw + 10, H: 20}
			c.FillRoundedRect(hr, 4, pal.Control)
			c.StrokeRoundedRect(hr, 4, pal.Stroke, 1)
			c.DrawText(hint, hr, hs, pal.Ink3)
			rightEdge = hr.X - 8
		}
		if it.Badge != "" {
			bs := gfx.TextStyle{Family: th.FontSans, Size: 10.5, Weight: 500, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}
			bw, _ := c.Device().MeasureText(it.Badge, bs, 96, 20)
			br := gfx.Rect{X: rightEdge - (bw + 12), Y: r.Y + (r.H-20)*0.5, W: bw + 12, H: 20}
			bg := pal.Control
			fg := pal.Ink2
			if selected {
				bg = pal.Accent.WithAlpha(0.15)
				fg = pal.Accent
			}
			// Crisp 5 DIP rounded badge chip (no oval distortion!)
			c.FillRoundedRect(br, theme.RadiusControl, bg)
			c.DrawText(it.Badge, br, bs, fg)
			rightEdge = br.X - 10
		}
	}

	// Title + Subtitle (vertically center Title when there is no subtitle)
	textX := iconBox.Right() + 12
	textW := max(60, rightEdge-textX)
	titleR := gfx.Rect{X: textX, Y: r.Y + 5, W: textW, H: 21}
	subR := gfx.Rect{X: textX, Y: r.Y + 26, W: textW, H: 17}
	if it.Subtitle == "" {
		titleR = gfx.Rect{X: textX, Y: r.Y, W: textW, H: r.H}
	}

	titleWeight := uint32(500)
	if selected {
		titleWeight = 600
	}
	titleStyle := gfx.TextStyle{
		Family:   th.FontSans,
		Size:     13.5,
		Weight:   titleWeight,
		VAlign:   gfx.VAlignCenter,
		Ellipsis: true,
	}
	drawHighlightedTitle(c, it.Title, it.MatchIndices, titleR, titleStyle, pal.Ink, pal.Accent)

	if it.Subtitle != "" {
		c.DrawText(it.Subtitle, subR, gfx.TextStyle{
			Family:   th.FontSans,
			Size:     11.5,
			VAlign:   gfx.VAlignCenter,
			Ellipsis: true,
		}, pal.Ink2)
	}
}

func (l *Launcher) drawItemIcon(c *gfx.Canvas, th *theme.Theme, box gfx.Rect, it launcher.Item) {
	pal := th.Palette
	if it.IconKind == launcher.IconColor && it.AccentColor != "" {
		if col, ok := parseHexColor(it.AccentColor); ok {
			c.FillRoundedRect(box.Inset(2, 2), 8, col)
			c.StrokeRoundedRect(box.Inset(2, 2), 8, pal.StrokeStrong, 1)
			return
		}
	}

	if it.IconPath != "" && l.win != nil && l.icons != nil {
		if bmp := l.icons.Bitmap(l.win.Surface(), it.IconPath, it.IsDir); bmp != nil {
			c.DrawBitmapSrc(bmp, box.Inset(1, 1), nil, 1, com.D2D1_INTERPOLATION_MODE_HIGH_QUALITY_CUBIC)
			return
		}
	}

	drawBuiltInAppBadge(c, th, box.Inset(1, 1), it.IconKind)
}

func mapLauncherVectorIcon(k launcher.IconKind, pal theme.Palette) (icons.ID, gfx.Color) {
	switch k {
	case launcher.IconFolder:
		return icons.Folder, gfx.Hex(0xE8B339, 1)
	case launcher.IconFile:
		return icons.File, pal.Ink2
	case launcher.IconCalc:
		return icons.Formula, pal.Accent
	case launcher.IconColor:
		return icons.Palette, pal.Accent
	case launcher.IconClock:
		return icons.History, pal.Accent
	case launcher.IconCode:
		return icons.Text, pal.Accent
	case launcher.IconClipboard:
		return icons.Clipboard, pal.Accent
	case launcher.IconWindow:
		return icons.WindowPin, pal.Accent
	case launcher.IconWeb:
		return icons.Globe, pal.Accent
	case launcher.IconSystem:
		return icons.Settings, pal.Ink2
	case launcher.IconSnip:
		return icons.Camera, pal.Accent
	case launcher.IconTranslate:
		return icons.Translate, pal.Accent
	case launcher.IconSearch:
		return icons.Search, pal.Accent
	case launcher.IconOCR:
		return icons.OCR, pal.Accent
	case launcher.IconPin:
		return icons.Pin, pal.Accent
	case launcher.IconImage:
		return icons.Image, pal.Accent
	default:
		return icons.Sparkles, pal.Accent
	}
}

func (l *Launcher) drawPreviewPane(c *gfx.Canvas, th *theme.Theme, r gfx.Rect, now time.Time) bool {
	pal := th.Palette
	keep := false
	pad := r.Inset(14, 12)
	p := l.preview
	if p == nil {
		c.DrawText(i18n.Tr("预览"), pad, gfx.TextStyle{
			Family: th.FontSans, Size: 12, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter,
		}, pal.Ink3)
		return false
	}

	y := pad.Y
	c.DrawText(p.Title, gfx.Rect{X: pad.X, Y: y, W: pad.W, H: 22}, gfx.TextStyle{
		Family: th.FontSans, Size: 13.5, Weight: 600, Ellipsis: true,
	}, pal.Ink)
	y += 22
	if p.Subtitle != "" {
		c.DrawText(p.Subtitle, gfx.Rect{X: pad.X, Y: y, W: pad.W, H: 18}, gfx.TextStyle{
			Family: th.FontSans, Size: 11, Ellipsis: true,
		}, pal.Ink2)
		y += 22
	} else {
		y += 6
	}

	switch p.Kind {
	case launcher.PreviewColor:
		swatchR := gfx.Rect{X: pad.X, Y: y, W: pad.W, H: 92}
		if col, ok := parseHexColor(p.ColorHex); ok {
			c.FillRoundedRect(swatchR, theme.RadiusCard, col)
			c.StrokeRoundedRect(swatchR, theme.RadiusCard, pal.StrokeStrong, 1)
		}
		y = swatchR.Bottom() + 12

	case launcher.PreviewImage:
		surf := l.win.Surface()
		curEp := uint64(0)
		if surf != nil && surf.Device() != nil {
			curEp = surf.Device().Epoch()
		}
		if l.previewImgBmp != nil && curEp != 0 && l.previewImgEpoch != curEp {
			l.clearPreviewBitmap()
			l.previewKey = ""
			l.refreshPreview()
		}
		if l.previewImgBmp == nil && l.previewImgCPU != nil && surf != nil {
			if bmp, err := surf.NewBitmapFromNRGBA(l.previewImgCPU.Bounds().Dx(), l.previewImgCPU.Bounds().Dy(), l.previewImgCPU.Pix); err == nil {
				l.previewImgBmp = bmp
				l.previewImgEpoch = curEp
				l.previewImgCPU = nil
			}
		}
		imgBox := gfx.Rect{X: pad.X, Y: y, W: pad.W, H: 164}
		c.FillRoundedRect(imgBox, theme.RadiusCard, pal.Layer)
		l.checker.Draw(c, surf, imgBox.Inset(1, 1), th.Dark, 8)
		c.StrokeRoundedRect(imgBox, theme.RadiusCard, pal.Stroke, 1)
		if l.previewImgBmp != nil {
			sz := l.previewImgBmp.GetPixelSize()
			if sz.Width > 0 && sz.Height > 0 {
				inner := imgBox.Inset(6, 6)
				sw, sh := float32(sz.Width), float32(sz.Height)
				scale := min(inner.W/sw, inner.H/sh)
				dw, dh := sw*scale, sh*scale
				dst := gfx.Rect{
					X: inner.X + (inner.W-dw)*0.5,
					Y: inner.Y + (inner.H-dh)*0.5,
					W: dw,
					H: dh,
				}
				c.DrawBitmapSrc(l.previewImgBmp, dst, nil, 1, com.D2D1_INTERPOLATION_MODE_HIGH_QUALITY_CUBIC)
			}
		}
		y = imgBox.Bottom() + 10
	}

	if p.Body != "" && l.previewEd != nil {
		metaH := float32(len(p.Meta) * 20)
		availH := max(68, pad.Bottom()-y-metaH-6)
		bodyBox := gfx.Rect{X: pad.X, Y: y, W: pad.W, H: availH}
		l.previewEd.SetBounds(bodyBox)
		if l.previewEd.Draw(c, th, now) {
			keep = true
		}
		y = bodyBox.Bottom() + 8
	}

	for _, kv := range p.Meta {
		if y+18 > pad.Bottom() {
			break
		}
		c.DrawText(kv[0], gfx.Rect{X: pad.X, Y: y, W: 64, H: 18}, gfx.TextStyle{
			Family: th.FontSans, Size: 11, Weight: 500, Ellipsis: true,
		}, pal.Ink3)
		c.DrawText(kv[1], gfx.Rect{X: pad.X + 68, Y: y, W: max(40, pad.W-68), H: 18}, gfx.TextStyle{
			Family: th.FontSans, Size: 11, Ellipsis: true,
		}, pal.Ink2)
		y += 20
	}
	return keep
}

func drawHighlightedTitle(c *gfx.Canvas, title string, matchIdx []int, r gfx.Rect, style gfx.TextStyle, normalCol, accentCol gfx.Color) {
	if len(matchIdx) == 0 || title == "" {
		c.DrawText(title, r, style, normalCol)
		return
	}
	runes := []rune(title)
	marks := make([]bool, len(runes))
	anyHit := false
	for _, idx := range matchIdx {
		if idx >= 0 && idx < len(runes) {
			marks[idx] = true
			anyHit = true
		}
	}
	if !anyHit {
		c.DrawText(title, r, style, normalCol)
		return
	}

	c.PushClip(r)
	segStyle := style
	segStyle.Ellipsis = false
	segStyle.Align = gfx.AlignLeading
	const segMaxW = float32(4096)
	x := r.X
	for i := 0; i < len(runes) && x < r.Right(); {
		j := i + 1
		for j < len(runes) && marks[j] == marks[i] {
			j++
		}
		seg := string(runes[i:j])
		col := normalCol
		st := segStyle
		if marks[i] {
			col = accentCol
			st.Weight = 700
		}
		// Use the same constant segMaxW for both MeasureText and DrawText so DirectWrite
		// hits a single cached layout regardless of column width or horizontal offset.
		segW, _ := c.Device().MeasureText(seg, st, segMaxW, r.H)
		c.DrawText(seg, gfx.Rect{X: x, Y: r.Y, W: segMaxW, H: r.H}, st, col)
		x += segW
		i = j
	}
	c.PopClip()
}

func parseHexColor(s string) (gfx.Color, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "#")
	if len(s) != 6 {
		return gfx.Color{}, false
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return gfx.Color{}, false
	}
	return gfx.Hex(uint32(v), 1), true
}

func formatFileBytesShort(b uint64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(b)/float64(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(b)/float64(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(b)/float64(1<<10))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func formatMicros(us uint32) string {
	if us < 1000 {
		return fmt.Sprintf("%d µs", us)
	}
	return fmt.Sprintf("%.1f ms", float64(us)/1000.0)
}

func formatCompactCount(n uint64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000.0)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1_000.0)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func formatIntWithCommas(n uint64) string {
	s := strconv.FormatUint(n, 10)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
	}
	for i := rem; i < len(s); i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}
