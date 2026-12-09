//go:build windows

package ui

import (
	"context"
	"fmt"
	"image"
	"math"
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
	"SnipGlyph/internal/launcher"
)

const (
	launcherWidthCompactDIP = 680
	launcherWidthPreviewDIP = 960
	launcherPreviewPaneDIP  = 292
	launcherSearchBarH      = 56
	launcherModeStripH      = 32
	launcherRowH            = 52
	launcherMaxVisibleRows  = 8
	launcherFooterH         = 30
	launcherListPadY        = 6
)

// LauncherOptions connects the pure-Go Direct2D launcher window to the app engine.
type LauncherOptions struct {
	Engine            *launcher.Engine
	OnActionResult    func(res launcher.ActionResult)
	OnInstallService  func()
	CanInstallService func() bool
	OnWillShow        func()
}

// Launcher is a zero-WebView2, GPU-composited Windows 11 Mica/Acrylic command
// bar & Everything-style file search panel. All public methods run on the UI thread.
type Launcher struct {
	opts LauncherOptions
	win  *host.Window
	ed   *text.Editor

	unsubTheme func()
	icons      *launcherIconCache

	// Query & result state
	resp      launcher.QueryResponse
	selected  int
	hovered   int
	scroller  motion.SmoothScroller
	listRect  gfx.Rect
	modeRects [4]gfx.Rect
	sortRect  gfx.Rect
	prevBtnR  gfx.Rect
	installR  gfx.Rect
	hoverMode int
	hoverSort bool
	hoverPrev bool
	hoverInst bool

	// Index status cache (refreshed on show)
	idxStatus        filesearch.StatusResp
	idxUsingFallback bool
	idxStatusLoaded  bool

	// Optional Ctrl+P preview pane state
	showPreview    bool
	previewKey     string
	preview        *launcher.Preview
	previewImgPath string
	previewImgCPU  *image.NRGBA
	previewImgBmp  *com.ID2D1Bitmap1
	previewReqSeq  uint64

	// Window placement anchor (physical pixels of monitor work area on show)
	anchorWork   image.Rectangle
	anchorTopPx  int
	anchorDPI    int
	suppressHide bool
	disposed     bool
}

// NewLauncher constructs the launcher controller (window is created lazily on first Show).
func NewLauncher(opts LauncherOptions) *Launcher {
	l := &Launcher{
		opts:      opts,
		hovered:   -1,
		hoverMode: -1,
	}
	l.ed = text.New(text.Config{
		Borderless:  true,
		FontSize:    17,
		LeadingIcon: icons.Search,
		ClearButton: true,
		Placeholder: i18n.Tr("搜索应用、全盘文件 (f)、剪贴板 (cb)、窗口 (w)、计算与工具…"),
		OnChange: func(s string) {
			l.runQuery(s)
		},
		OnEscape: func() {
			l.handleEscape()
		},
	})
	l.icons = newLauncherIconCache(func() {
		Post(func() {
			if l.win != nil && l.win.Visible() {
				l.win.Invalidate()
			}
		})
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

func (l *Launcher) ensureWindow() error {
	if l.win != nil && !l.win.Closed() {
		return nil
	}
	th := theme.Current()
	w, err := host.NewWindow(host.WindowConfig{
		Title:       i18n.Tr("快捷启动器与全盘搜索"),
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

// Toggle shows the launcher if hidden, or hides it if visible.
func (l *Launcher) Toggle() {
	if l.Visible() {
		l.Hide()
		return
	}
	l.Show("")
}

// Show displays the launcher centered near the top of the cursor monitor with optional initial query.
func (l *Launcher) Show(initialQuery string) {
	if l.disposed {
		return
	}
	if l.opts.OnWillShow != nil {
		l.opts.OnWillShow()
	}
	if err := l.ensureWindow(); err != nil {
		return
	}

	l.ed.SetPlaceholder(i18n.Tr("搜索应用、全盘文件 (f)、剪贴板 (cb)、窗口 (w)、计算与工具…"))
	l.ed.SetText(initialQuery)
	if initialQuery != "" {
		l.ed.SelectAll()
	}
	l.selected = 0
	l.hovered = -1
	l.scroller.SetImmediate(0)

	// Refresh live index service status asynchronously
	l.refreshIndexStatusAsync()

	// Run initial query synchronously so the first frame is populated immediately
	l.runQuery(initialQuery)

	// Anchor near upper 20% of the active cursor monitor
	work, dpi := host.WorkAreaForPoint(host.CursorPos())
	if dpi <= 0 {
		dpi = 96
	}
	l.anchorWork = work
	l.anchorDPI = dpi
	l.anchorTopPx = work.Min.Y + work.Dy()/5

	l.repositionAndSize()
	l.ed.Focus(l.win, true, theme.Current().ReducedMotion)
	l.win.Show(true)
	host.ForceForeground(l.win.HWND())
	l.win.RenderNow()
}

// Hide dismisses the launcher cleanly and releases transient preview bitmaps.
func (l *Launcher) Hide() {
	if l.win == nil || l.win.Closed() {
		return
	}
	widget.DismissActiveMenu()
	l.ed.Focus(l.win, false, theme.Current().ReducedMotion)
	l.win.Hide()
	l.clearPreviewBitmap()
}

// Dispose permanently releases GPU resources, caches, and theme subscriptions.
func (l *Launcher) Dispose() {
	if l.disposed {
		return
	}
	l.disposed = true
	if l.unsubTheme != nil {
		l.unsubTheme()
		l.unsubTheme = nil
	}
	l.clearPreviewBitmap()
	if l.icons != nil {
		l.icons.Close()
		l.icons = nil
	}
	if l.ed != nil {
		l.ed.Close()
	}
	if l.win != nil && !l.win.Closed() {
		l.win.Close()
		l.win = nil
	}
}

func (l *Launcher) refreshIndexStatusAsync() {
	if l.opts.Engine == nil || l.opts.Engine.FilesEngine() == nil {
		return
	}
	fe := l.opts.Engine.FilesEngine()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		st, fb, err := fe.Status(ctx)
		cancel()
		if err != nil {
			return
		}
		Post(func() {
			if l.disposed {
				return
			}
			l.idxStatus = st
			l.idxUsingFallback = fb
			l.idxStatusLoaded = true
			if l.win != nil && l.win.Visible() {
				l.win.Invalidate()
			}
		})
	}()
}

func (l *Launcher) desiredWidthDIP() int {
	if l.showPreview && len(l.resp.Items) > 0 {
		return launcherWidthPreviewDIP
	}
	return launcherWidthCompactDIP
}

func (l *Launcher) desiredHeightDIP() int {
	n := len(l.resp.Items)
	listH := 0
	if n == 0 {
		listH = 72 // clean empty state row
	} else {
		rows := min(n, launcherMaxVisibleRows)
		listH = rows*launcherRowH + launcherListPadY*2
	}
	if l.showPreview && listH < 280 {
		listH = 280
	}
	return launcherSearchBarH + launcherModeStripH + listH + launcherFooterH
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
	h := l.win.HeightDIP()
	viewH := max(0, h-launcherSearchBarH-launcherModeStripH-launcherFooterH-launcherListPadY*2)
	contentH := float32(len(l.resp.Items) * launcherRowH)
	l.scroller.SetBounds(contentH, viewH)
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
	if l.selected >= 0 && l.selected < len(l.resp.Items) {
		prevKey = l.resp.Items[l.selected].Key
	}
	l.resp = resp
	if len(resp.Items) == 0 {
		l.selected = 0
	} else {
		// Preserve selection if same item still exists in updated async list
		newSel := 0
		if prevKey != "" {
			for i, it := range resp.Items {
				if it.Key == prevKey {
					newSel = i
					break
				}
			}
		}
		l.selected = min(newSel, len(resp.Items)-1)
	}
	l.hovered = -1
	l.repositionAndSize()
	l.ensureSelectionVisible(false)
	if l.showPreview {
		l.refreshPreview()
	}
	if l.win != nil {
		l.win.Invalidate()
	}
}

func (l *Launcher) ensureSelectionVisible(animate bool) {
	if l.selected < 0 || l.selected >= len(l.resp.Items) {
		return
	}
	top := float32(l.selected * launcherRowH)
	bot := top + launcherRowH
	l.scroller.EnsureVisible(top, bot, animate, time.Now(), theme.Current().ReducedMotion)
}

func (l *Launcher) moveSelection(delta int) {
	n := len(l.resp.Items)
	if n == 0 {
		return
	}
	l.selected = (l.selected + delta) % n
	if l.selected < 0 {
		l.selected += n
	}
	l.ensureSelectionVisible(true)
	if l.showPreview {
		l.refreshPreview()
	}
	if l.win != nil {
		l.win.Invalidate()
	}
}

func (l *Launcher) setModePrefix(mode launcher.Mode) {
	_, inner := launcher.DetectMode(l.ed.Text())
	var q string
	switch mode {
	case launcher.ModeAll:
		q = inner
	case launcher.ModeFiles:
		q = "f " + inner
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
	l.previewImgCPU = nil
	l.previewImgPath = ""
}

func (l *Launcher) refreshPreview() {
	if l.selected < 0 || l.selected >= len(l.resp.Items) {
		l.preview = nil
		l.previewKey = ""
		l.clearPreviewBitmap()
		return
	}
	it := l.resp.Items[l.selected]
	if it.Key == l.previewKey && l.preview != nil {
		return
	}
	l.previewKey = it.Key
	l.previewReqSeq++
	reqSeq := l.previewReqSeq

	if it.Preview != nil {
		l.preview = it.Preview
		l.maybeLoadPreviewThumb(reqSeq, it.Preview)
		return
	}

	// Build file preview off-thread (reads head of text/code or metadata without blocking UI)
	if it.ProviderID == "files" && it.CopyFilePath != "" {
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

	l.preview = &launcher.Preview{
		Kind:     launcher.PreviewText,
		Title:    it.Title,
		Subtitle: it.Subtitle,
		Body:     it.Subtitle,
	}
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

func (l *Launcher) executeItem(idx int, secondary bool) {
	if idx < 0 || idx >= len(l.resp.Items) {
		return
	}
	it := l.resp.Items[idx]
	fn := it.Primary
	if secondary && it.Secondary != nil {
		fn = it.Secondary
	}
	if fn == nil {
		return
	}
	if l.opts.Engine != nil {
		l.opts.Engine.RecordSelection(l.ed.Text(), it)
	}
	res := fn()
	l.applyActionResult(res)
}

func (l *Launcher) executeCopyItem(idx int, pathOnly bool) {
	if idx < 0 || idx >= len(l.resp.Items) {
		return
	}
	it := l.resp.Items[idx]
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

func (l *Launcher) openActionMenu(idx int, anchorScreenPx image.Point) {
	if idx < 0 || idx >= len(l.resp.Items) || l.win == nil {
		return
	}
	it := l.resp.Items[idx]
	if len(it.Actions) == 0 {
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
				if l.opts.Engine != nil {
					l.opts.Engine.RecordSelection(rawQuery, it)
				}
				res := a.Run()
				l.applyActionResult(res)
			},
		})
	}
	_ = widget.ShowPopupMenu(anchorScreenPx, items, func() {
		Post(func() {
			if l.win != nil && l.win.Visible() {
				l.win.Activate()
				l.ed.Focus(l.win, true, theme.Current().ReducedMotion)
				l.win.Invalidate()
			}
		})
	})
}

func (l *Launcher) handleEscape() {
	if widget.IsMenuOpen() {
		widget.DismissActiveMenu()
		return
	}
	if l.showPreview {
		l.togglePreview()
		return
	}
	if strings.TrimSpace(l.ed.Text()) != "" {
		l.ed.SetText("")
		l.runQuery("")
		return
	}
	l.Hide()
}

func (l *Launcher) handleEvent(ev host.Event) {
	th := theme.Current()
	now := time.Now()

	switch ev.Kind {
	case host.EventDeactivate:
		if !l.suppressHide && !widget.IsMenuOpen() {
			l.Hide()
		}
		return

	case host.EventKeyDown:
		// Never hijack navigation/submit keys while IME is actively composing CJK input!
		if !l.ed.IMEComposing() {
			switch ev.VK {
			case win.VK_ESCAPE:
				l.handleEscape()
				return
			case win.VK_DOWN:
				l.moveSelection(1)
				return
			case win.VK_UP:
				l.moveSelection(-1)
				return
			case win.VK_NEXT: // PageDown
				l.moveSelection(launcherMaxVisibleRows - 1)
				return
			case win.VK_PRIOR: // PageUp
				l.moveSelection(-(launcherMaxVisibleRows - 1))
				return
			case win.VK_RETURN:
				l.executeItem(l.selected, ev.Mods.Ctrl)
				return
			case win.VK_TAB:
				if l.selected >= 0 && l.selected < len(l.resp.Items) {
					l.openActionMenu(l.selected, l.selectedRowMenuAnchorPx())
				}
				return
			case win.VK_BACK:
				// Backspace on a bare mode prefix ("f ", "cb ", "w ") clears straight back to ModeAll.
				if l.ed.Text() == "f " || l.ed.Text() == "cb " || l.ed.Text() == "w " || l.ed.Text() == "v " {
					l.ed.SetText("")
					l.runQuery("")
					return
				}
			}

			// Ctrl+P toggles preview pane
			if ev.Mods.Ctrl && !ev.Mods.Alt && ev.VK == 'P' {
				l.togglePreview()
				return
			}
			// Ctrl+C copies item when input box has no active text selection
			if ev.Mods.Ctrl && !ev.Mods.Alt && ev.VK == 'C' && !l.ed.HasSelection() {
				l.executeCopyItem(l.selected, ev.Mods.Shift)
				return
			}
			// Alt+1..9 instant-launch top 9 results
			if ev.Mods.Alt && !ev.Mods.Ctrl && ev.VK >= '1' && ev.VK <= '9' {
				idx := int(ev.VK - '1')
				if idx < len(l.resp.Items) {
					l.executeItem(idx, false)
				}
				return
			}
		}

		if _, dirty := l.ed.HandleEvent(l.win, ev, th); dirty {
			l.win.Invalidate()
		}
		return

	case host.EventChar, host.EventIMEStart, host.EventIMEUpdate, host.EventIMECommit, host.EventIMEEnd:
		if _, dirty := l.ed.HandleEvent(l.win, ev, th); dirty {
			l.win.Invalidate()
		}
		return

	case host.EventMouseWheel:
		if l.listRect.Contains(ev.X, ev.Y) || !l.ed.Bounds().Contains(ev.X, ev.Y) {
			l.scroller.OnWheel(ev.WheelDelta, host.WheelScrollLines(), now, th.ReducedMotion)
			l.win.Invalidate()
		}
		return

	case host.EventMouseMove:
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
		l.updateHover(ev.X, ev.Y)
		if _, dirty := l.ed.HandleEvent(l.win, ev, th); dirty {
			l.win.Invalidate()
		}
		return

	case host.EventMouseLeave:
		_, dirty := l.scroller.HandlePointer(2, false, ev.X, ev.Y, l.listRect, now, th.ReducedMotion, nil)
		changed := dirty || l.hovered != -1 || l.hoverMode != -1 || l.hoverSort || l.hoverPrev || l.hoverInst
		l.hovered = -1
		l.hoverMode = -1
		l.hoverSort = false
		l.hoverPrev = false
		l.hoverInst = false
		_, edDirty := l.ed.HandleEvent(l.win, ev, th)
		if edDirty || changed {
			l.win.Invalidate()
		}
		return

	case host.EventMouseDown:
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
			if !l.installR.Empty() && l.installR.Contains(ev.X, ev.Y) {
				if l.opts.OnInstallService != nil {
					l.suppressHide = true
					l.opts.OnInstallService()
					l.suppressHide = false
					l.Hide()
				}
				return
			}
			if idx := l.hitRow(ev.X, ev.Y); idx >= 0 {
				l.selected = idx
				if l.showPreview {
					l.refreshPreview()
				}
				l.win.Invalidate()
				return
			}
		} else if ev.Button == host.ButtonRight {
			if idx := l.hitRow(ev.X, ev.Y); idx >= 0 {
				l.selected = idx
				l.win.Invalidate()
				l.openActionMenu(idx, host.CursorPos())
				return
			}
		}

		if _, dirty := l.ed.HandleEvent(l.win, ev, th); dirty {
			l.win.Invalidate()
		}
		return

	case host.EventMouseDoubleClick:
		if ev.Button == host.ButtonLeft {
			if idx := l.hitRow(ev.X, ev.Y); idx >= 0 {
				l.executeItem(idx, ev.Mods.Ctrl)
				return
			}
		}
		if _, dirty := l.ed.HandleEvent(l.win, ev, th); dirty {
			l.win.Invalidate()
		}
		return

	case host.EventMouseUp:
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

	case host.EventResize, host.EventDPIChange:
		l.syncScrollerBounds()
		l.win.Invalidate()
	}
}

func (l *Launcher) selectedRowMenuAnchorPx() image.Point {
	bounds := l.win.BoundsPx()
	scale := float32(l.win.DPI()) / 96.0
	if scale <= 0 {
		scale = 1
	}
	rowY := l.listRect.Y + float32(l.selected*launcherRowH) - l.scroller.Offset() + launcherRowH*0.5
	rowY = max(l.listRect.Y+16, min(rowY, l.listRect.Bottom()-16))
	xDIP := l.listRect.Right() - 180
	return image.Pt(
		bounds.Min.X+int(math.Round(float64(xDIP*scale))),
		bounds.Min.Y+int(math.Round(float64(rowY*scale))),
	)
}

func (l *Launcher) hitRow(x, y float32) int {
	if !l.listRect.Contains(x, y) || len(l.resp.Items) == 0 {
		return -1
	}
	relY := y - l.listRect.Y + l.scroller.Offset()
	if relY < 0 {
		return -1
	}
	idx := int(relY) / launcherRowH
	if idx < 0 || idx >= len(l.resp.Items) {
		return -1
	}
	return idx
}

func (l *Launcher) updateHover(x, y float32) {
	newRow := l.hitRow(x, y)
	newMode := -1
	for i, mr := range l.modeRects {
		if mr.Contains(x, y) {
			newMode = i
			break
		}
	}
	newSort := !l.sortRect.Empty() && l.sortRect.Contains(x, y)
	newPrev := l.prevBtnR.Contains(x, y)
	newInst := !l.installR.Empty() && l.installR.Contains(x, y)

	if newRow != l.hovered || newMode != l.hoverMode || newSort != l.hoverSort || newPrev != l.hoverPrev || newInst != l.hoverInst {
		l.hovered = newRow
		l.hoverMode = newMode
		l.hoverSort = newSort
		l.hoverPrev = newPrev
		l.hoverInst = newInst
		if newMode >= 0 || newSort || newPrev || newInst || newRow >= 0 {
			l.win.SetCursor(host.CursorHand)
		} else if l.ed.Bounds().Contains(x, y) {
			l.win.SetCursor(host.CursorIBeam)
		} else {
			l.win.SetCursor(host.CursorArrow)
		}
		l.win.Invalidate()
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
		c.FillRect(gfx.Rect{W: w, H: h}, pal.WindowBg.WithAlpha(0.72))
	}
	c.StrokeRoundedRect(gfx.Rect{X: 0.5, Y: 0.5, W: w - 1, H: h - 1}, theme.RadiusWindow, pal.StrokeStrong, 1)

	// 1. Top Search Bar
	l.prevBtnR = gfx.Rect{X: w - 42, Y: 12, W: 30, H: 32}
	l.ed.SetBounds(gfx.Rect{X: 12, Y: 6, W: w - 60, H: launcherSearchBarH - 12})
	if l.ed.Draw(c, th, now) {
		keepAnim = true
	}

	// Preview pane toggle icon button
	prevBg := gfx.Color{}
	if l.showPreview {
		prevBg = pal.SelectedBg
	} else if l.hoverPrev {
		prevBg = pal.Hover
	}
	if prevBg.A > 0 {
		c.FillRoundedRect(l.prevBtnR, theme.RadiusControl, prevBg)
	}
	prevCol := pal.Ink2
	if l.showPreview {
		prevCol = pal.Accent
	}
	icons.Draw(c, icons.PanelLeft, l.prevBtnR.Inset(7, 8), prevCol)

	// Hairline divider under search bar
	c.Line(12, launcherSearchBarH, w-12, launcherSearchBarH, pal.Stroke, 1, false)

	// 2. Mode & Sort Strip
	stripY := float32(launcherSearchBarH)
	l.drawModeStrip(c, th, stripY, w)
	c.Line(12, stripY+launcherModeStripH, w-12, stripY+launcherModeStripH, pal.Stroke, 1, false)

	// 3. Main Body (Results List + optional Preview Pane)
	bodyTop := stripY + launcherModeStripH
	bodyH := max(0, h-bodyTop-launcherFooterH)
	listW := w
	var previewRect gfx.Rect
	if l.showPreview && w >= launcherWidthPreviewDIP-40 && len(l.resp.Items) > 0 {
		listW = w - launcherPreviewPaneDIP
		previewRect = gfx.Rect{X: listW, Y: bodyTop, W: launcherPreviewPaneDIP, H: bodyH}
	}
	l.listRect = gfx.Rect{X: 8, Y: bodyTop + launcherListPadY, W: listW - 16, H: max(0, bodyH-launcherListPadY*2)}

	scrollOff, scrollAnim := l.scroller.Update(now)
	if scrollAnim {
		keepAnim = true
	}
	l.drawResultList(c, th, l.listRect, scrollOff)

	if !previewRect.Empty() {
		c.Line(previewRect.X, previewRect.Y+6, previewRect.X, previewRect.Bottom()-6, pal.Stroke, 1, false)
		l.drawPreviewPane(c, th, previewRect)
	}

	// 4. Footer Status Bar
	footerY := h - launcherFooterH
	c.Line(0, footerY, w, footerY, pal.Stroke, 1, false)
	l.drawFooter(c, th, gfx.Rect{X: 0, Y: footerY, W: w, H: launcherFooterH})

	return keepAnim
}

func (l *Launcher) drawModeStrip(c *gfx.Canvas, th *theme.Theme, y, w float32) {
	pal := th.Palette
	labels := [4]string{
		i18n.Tr("全部"),
		i18n.Tr("文件") + " (f)",
		i18n.Tr("剪贴板") + " (cb)",
		i18n.Tr("窗口") + " (w)",
	}
	style := gfx.TextStyle{
		Family: th.FontSans,
		Size:   11.5,
		Weight: 500,
		Align:  gfx.AlignCenter,
		VAlign: gfx.VAlignCenter,
	}
	x := float32(14)
	for i, lbl := range labels {
		tw, _ := c.Device().MeasureText(lbl, style, 160, 22)
		pw := tw + 18
		r := gfx.Rect{X: x, Y: y + 5, W: pw, H: 22}
		l.modeRects[i] = r

		active := l.resp.Mode == launcher.Mode(i)
		if active {
			c.FillRoundedRect(r, theme.RadiusPill, pal.Accent.WithAlpha(0.16))
			c.StrokeRoundedRect(r, theme.RadiusPill, pal.Accent.WithAlpha(0.45), 1)
			c.DrawText(lbl, r, style, pal.Accent)
		} else {
			if l.hoverMode == i {
				c.FillRoundedRect(r, theme.RadiusPill, pal.Hover)
			}
			c.DrawText(lbl, r, style, pal.Ink2)
		}
		x += pw + 6
	}

	// Right-side sort pill when in File Search mode
	l.sortRect = gfx.Rect{}
	if l.resp.Mode == launcher.ModeFiles && l.opts.Engine != nil {
		sf, asc := l.opts.Engine.FileSort()
		var sortLbl string
		switch sf {
		case filesearch.SortName:
			sortLbl = i18n.Tr("按文件名")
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
		tw, _ := c.Device().MeasureText(sortLbl, style, 160, 22)
		pw := tw + 18
		r := gfx.Rect{X: w - pw - 14, Y: y + 5, W: pw, H: 22}
		l.sortRect = r
		bg := pal.Control
		if l.hoverSort {
			bg = pal.ControlHover
		}
		c.FillRoundedRect(r, theme.RadiusControl, bg)
		c.StrokeRoundedRect(r, theme.RadiusControl, pal.Stroke, 1)
		c.DrawText(sortLbl, r, style, pal.Ink2)
	}
}

func (l *Launcher) drawResultList(c *gfx.Canvas, th *theme.Theme, rect gfx.Rect, scrollOff float32) {
	pal := th.Palette
	items := l.resp.Items

	if len(items) == 0 {
		msg := i18n.Tr("未找到匹配结果")
		if l.resp.FilesLoading {
			msg = i18n.Tr("正在检索文件…")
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
	selected := idx == l.selected
	hovered := idx == l.hovered

	if selected {
		c.FillRoundedRect(r, theme.RadiusSubCard, pal.SelectedBg)
		// Fluent 2 left accent pill bar
		ind := gfx.Rect{X: r.X + 2, Y: r.Y + 12, W: theme.IndicatorThick, H: r.H - 24}
		c.FillRoundedRect(ind, 2, pal.Accent)
	} else if hovered {
		c.FillRoundedRect(r, theme.RadiusSubCard, pal.Hover)
	}

	// Left 32x32 icon slot
	iconBox := gfx.Rect{X: r.X + 12, Y: r.Y + (r.H-32)*0.5, W: 32, H: 32}
	l.drawItemIcon(c, th, iconBox, it)

	// Right metadata / badge area
	rightEdge := r.Right() - 12
	if l.resp.Mode == launcher.ModeFiles && it.ProviderID == "files" {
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
		// Hotkey hint (↵ on selected, Alt+N on top 9)
		hint := ""
		if selected {
			hint = "↵"
		} else if idx < 9 {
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
			br := gfx.Rect{X: rightEdge - (bw + 14), Y: r.Y + (r.H-20)*0.5, W: bw + 14, H: 20}
			bg := pal.Control
			fg := pal.Ink2
			if selected {
				bg = pal.Accent.WithAlpha(0.15)
				fg = pal.Accent
			}
			c.FillRoundedRect(br, theme.RadiusPill, bg)
			c.DrawText(it.Badge, br, bs, fg)
			rightEdge = br.X - 10
		}
	}

	// Title + Subtitle
	textX := iconBox.Right() + 12
	textW := max(60, rightEdge-textX)
	titleR := gfx.Rect{X: textX, Y: r.Y + 5, W: textW, H: 21}
	subR := gfx.Rect{X: textX, Y: r.Y + 26, W: textW, H: 17}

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
			c.FillRoundedRect(box.Inset(2, 2), 7, col)
			c.StrokeRoundedRect(box.Inset(2, 2), 7, pal.StrokeStrong, 1)
			return
		}
	}

	if it.IconPath != "" && l.win != nil && l.icons != nil {
		if bmp := l.icons.Bitmap(l.win.Surface(), it.IconPath, it.IsDir); bmp != nil {
			c.DrawBitmap(bmp, box.Inset(2, 2), 1, false)
			return
		}
	}

	c.FillRoundedRect(box, 7, pal.Control)
	c.StrokeRoundedRect(box, 7, pal.Stroke, 1)
	id, col := mapLauncherVectorIcon(it.IconKind, pal)
	icons.Draw(c, id, box.Inset(7, 7), col)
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
	default:
		return icons.Sparkles, pal.Accent
	}
}

func (l *Launcher) drawPreviewPane(c *gfx.Canvas, th *theme.Theme, r gfx.Rect) {
	pal := th.Palette
	pad := r.Inset(14, 12)
	p := l.preview
	if p == nil {
		c.DrawText(i18n.Tr("预览"), pad, gfx.TextStyle{
			Family: th.FontSans, Size: 12, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter,
		}, pal.Ink3)
		return
	}

	// Title + Subtitle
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
		// Lazily upload decoded thumbnail to GPU on UI thread
		if l.previewImgBmp == nil && l.previewImgCPU != nil && l.win != nil {
			if bmp, err := l.win.Surface().NewBitmapFromNRGBA(l.previewImgCPU.Bounds().Dx(), l.previewImgCPU.Bounds().Dy(), l.previewImgCPU.Pix); err == nil {
				l.previewImgBmp = bmp
				l.previewImgCPU = nil
			}
		}
		imgBox := gfx.Rect{X: pad.X, Y: y, W: pad.W, H: 164}
		c.FillRoundedRect(imgBox, theme.RadiusSubCard, pal.Layer)
		c.StrokeRoundedRect(imgBox, theme.RadiusSubCard, pal.Stroke, 1)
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
				c.DrawBitmap(l.previewImgBmp, dst, 1, false)
			}
		}
		y = imgBox.Bottom() + 10
	}

	// Body text / code preview
	if p.Body != "" {
		metaH := float32(len(p.Meta) * 20)
		availH := max(60, pad.Bottom()-y-metaH-6)
		bodyBox := gfx.Rect{X: pad.X, Y: y, W: pad.W, H: availH}
		c.FillRoundedRect(bodyBox, theme.RadiusSubCard, pal.Layer)
		c.StrokeRoundedRect(bodyBox, theme.RadiusSubCard, pal.Stroke, 1)
		fam := th.FontSans
		sz := float32(12)
		if p.Kind == launcher.PreviewCode {
			fam = th.FontMono
			sz = 11.5
		}
		c.DrawText(p.Body, bodyBox.Inset(8, 8), gfx.TextStyle{
			Family:   fam,
			Size:     sz,
			Wrap:     true,
			Ellipsis: true,
		}, pal.Ink)
		y = bodyBox.Bottom() + 8
	}

	// Key-value metadata table
	for _, kv := range p.Meta {
		if y+18 > pad.Bottom() {
			break
		}
		c.DrawText(kv[0], gfx.Rect{X: pad.X, Y: y, W: 64, H: 18}, gfx.TextStyle{
			Family: th.FontSans, Size: 11, Weight: 500, Ellipsis: true,
		}, pal.Ink3)
		c.DrawText(kv[1], gfx.Rect{X: pad.X + 68, Y: y, W: pad.W - 68, H: 18}, gfx.TextStyle{
			Family: th.FontSans, Size: 11, Ellipsis: true,
		}, pal.Ink2)
		y += 20
	}
}

func (l *Launcher) drawFooter(c *gfx.Canvas, th *theme.Theme, r gfx.Rect) {
	pal := th.Palette
	l.installR = gfx.Rect{}

	// Determine index status pill
	usingFallback := l.idxUsingFallback || l.resp.UsingFallback
	syncState := l.idxStatus.SyncState
	if l.resp.FileTotalHits > 0 || l.resp.Mode == launcher.ModeFiles {
		syncState = l.resp.FileSyncState
	}

	dotCol := pal.Success
	statusLbl := i18n.Tr("全盘索引就绪")
	if usingFallback {
		dotCol = pal.Ink3
		statusLbl = i18n.Tr("便携模式")
	} else {
		switch syncState {
		case filesearch.SyncCatchingUp:
			dotCol = gfx.Hex(0xE8A838, 1)
			statusLbl = i18n.Tr("索引同步中…")
		case filesearch.SyncBuilding:
			dotCol = gfx.Hex(0xE8A838, 1)
			statusLbl = i18n.Tr("索引构建中…")
		}
	}

	x := r.X + 14
	c.FillCircle(x+4, r.Y+r.H*0.5, 3.5, dotCol)
	x += 12

	infoParts := []string{statusLbl}
	if l.resp.FileTotalHits > 0 {
		lat := formatMicros(l.resp.FileElapsedUs)
		infoParts = append(infoParts, fmt.Sprintf("%d · %s", l.resp.FileTotalHits, lat))
	} else if l.idxStatusLoaded && l.idxStatus.TotalEntries > 0 {
		infoParts = append(infoParts, formatCompactCount(l.idxStatus.TotalEntries))
	}
	leftTxt := strings.Join(infoParts, "  ")
	fs := gfx.TextStyle{Family: th.FontSans, Size: 11, VAlign: gfx.VAlignCenter, Tabular: true}
	lw, _ := c.Device().MeasureText(leftTxt, fs, 260, r.H)
	c.DrawText(leftTxt, gfx.Rect{X: x, Y: r.Y, W: lw + 4, H: r.H}, fs, pal.Ink3)
	x += lw + 12

	// One-click UAC install button when running in portable fallback and binary exists
	if usingFallback && l.opts.CanInstallService != nil && l.opts.CanInstallService() {
		btnLbl := i18n.Tr("安装全盘索引 (UAC)")
		bs := gfx.TextStyle{Family: th.FontSans, Size: 11, Weight: 500, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter}
		bw, _ := c.Device().MeasureText(btnLbl, bs, 180, 20)
		br := gfx.Rect{X: x, Y: r.Y + 5, W: bw + 14, H: 20}
		l.installR = br
		bg := pal.Accent.WithAlpha(0.14)
		if l.hoverInst {
			bg = pal.Accent.WithAlpha(0.24)
		}
		c.FillRoundedRect(br, theme.RadiusPill, bg)
		c.DrawText(btnLbl, br, bs, pal.Accent)
	}

	// Right-side keyboard shortcut hints
	hint := i18n.Tr("↵ 执行 · Tab 动作 · Ctrl+P 预览")
	if l.resp.Mode == launcher.ModeFiles {
		hint = i18n.Tr("↵ 打开 · Ctrl+Enter 定位 · Tab 动作 · Ctrl+P 预览")
	}
	c.DrawText(hint, gfx.Rect{X: r.X + 260, Y: r.Y, W: r.W - 274, H: r.H}, gfx.TextStyle{
		Family:   th.FontSans,
		Size:     11,
		Align:    gfx.AlignTrailing,
		VAlign:   gfx.VAlignCenter,
		Ellipsis: true,
	}, pal.Ink3)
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

	// Render contiguous matched/unmatched segments cleanly clipped to r
	c.PushClip(r)
	segStyle := style
	segStyle.Ellipsis = false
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
		segW, _ := c.Device().MeasureText(seg, st, r.Right()-x+200, r.H)
		c.DrawText(seg, gfx.Rect{X: x, Y: r.Y, W: segW + 2, H: r.H}, st, col)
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
