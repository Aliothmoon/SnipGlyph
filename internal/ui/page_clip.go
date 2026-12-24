//go:build windows

package ui

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"SnipGlyph/internal/cliphist"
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
	"SnipGlyph/internal/imgio"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/translate"
	"SnipGlyph/internal/viewer"
	"SnipGlyph/internal/winclip"
)

const (
	clipSearchWait = 120 * time.Millisecond
	clipPageSize   = 100
)

type thumbEntry struct {
	bmp   *com.ID2D1Bitmap1
	epoch uint64
	w, h  int
}

type clipPage struct {
	ws *Workspace

	tabs     *widget.TabStrip
	sourceDD *widget.Dropdown
	exportBt widget.Button
	promptEd *text.Editor

	// Right-side live preview, inline translation & inline editor
	previewEd      *text.Editor
	trResultEd     *text.Editor
	pasteBt        widget.Button
	pastePlainBt   widget.Button
	noteBt         widget.Button // shows the selected item's note, or offers to add one
	copyBt         widget.Button
	translateBt    widget.Button
	copyTrBt       widget.Button
	openTrBt       widget.Button
	closeTrBt      widget.Button
	pinItemBt      widget.Button
	editBt         widget.Button
	viewImgBt      widget.Button
	saveEdBt       widget.Button
	cancelEdBt     widget.Button
	promptOkBt     widget.Button
	promptCancelBt widget.Button
	copyTimer      *time.Timer
	copyTrTimer    *time.Timer

	// Inline clipboard text translation state
	trOpen    bool
	trItemID  int64
	trSource  string
	trDir     string
	trLoading bool
	trErr     bool
	trShimmer time.Time
	trSeq     int
	trCancel  context.CancelFunc

	// List state
	scroller   motion.SmoothScroller
	selBarY    motion.FloatTween
	selBarH    motion.FloatTween
	selBarInit bool

	tabList      []cliphist.Tab
	tabIdx       int
	items        []cliphist.Summary
	rowMeta      []clipRowMeta
	rowTop       []float32
	listSeq      uint64
	detailSeq    uint64
	closed       bool
	sel          int
	hot          int
	hotAct       int // 0=none, 1=pin, 2=translate, 3=edit, 4=delete
	dragArmed    bool
	dragDetail   bool
	dragRow      int
	dragStartX   float32
	dragStartY   float32
	query        string
	filterMode   int // 0=all, 1=text, 2=image, 3=files, 4=links
	hotFilter    int
	allTabs      bool
	hotAllTabs   bool
	allTabsR     gfx.Rect
	sourceFilter string
	sources      []string
	filterPillR  [5]gfx.Rect
	filterBarR   gfx.Rect
	hasMore      bool
	loadingMore  bool

	// Full selected item detail for right preview pane
	detailID            int64
	detailWant          atomic.Int64 // detailID for the background loaders
	detailLoad          sync.Mutex   // held by the one background loader at work
	detailItem          *cliphist.Item
	detailBmp           *com.ID2D1Bitmap1
	detailEpoch         uint64
	detailNeedsRedecode bool
	detailW             int
	detailH             int
	detailOrigW         int
	detailOrigH         int
	detailImgR          gfx.Rect
	detailImgHot        bool
	detailFrames        []*image.NRGBA
	detailDelays        []time.Duration
	detailFrameIdx      int
	detailLastTick      time.Time
	detailAnimTimer     *time.Timer

	// Sub-modes
	editing     int64
	promptLabel string
	promptEmpty bool // an empty answer is valid (clears a note)
	onPrompt    func(name string) error
	statusErr   string
	searchTimer *time.Timer
	menuOpen    bool

	// Layout rects
	subBarR  gfx.Rect
	promptR  gfx.Rect
	listCard gfx.Rect
	listView gfx.Rect
	prevCard gfx.Rect
	trBoxR   gfx.Rect
	prevFoot gfx.Rect

	// Async GPU thumbnail cache (LRU 64)
	thumbMu      sync.Mutex
	thumbs       map[int64]*thumbEntry
	thumbLoading map[int64]bool
	thumbOrder   []int64
}

//go:noinline
func storeCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Second)
}

func newClipPage(ws *Workspace) *clipPage {
	tr := i18n.Current()
	cp := &clipPage{
		ws:           ws,
		sel:          -1,
		hot:          -1,
		thumbs:       make(map[int64]*thumbEntry),
		thumbLoading: make(map[int64]bool),
	}

	cp.hotFilter = -1
	cp.sourceDD = widget.NewDropdown([]string{i18n.Tr("全部来源")}, 0)
	cp.sourceDD.OnChange = func(idx int) {
		if idx <= 0 || idx-1 >= len(cp.sources) {
			cp.sourceFilter = ""
		} else {
			cp.sourceFilter = cp.sources[idx-1]
		}
		cp.reload(0)
	}
	cp.exportBt = widget.Button{
		Kind:    widget.ButtonSubtle,
		Icon:    icons.Save,
		Text:    i18n.Tr("导出"),
		Tooltip: i18n.Tr("导出当前剪贴板列表 (Markdown / JSON)"),
		OnClick: cp.exportCurrentList,
	}

	cp.tabs = widget.NewTabStrip()
	cp.tabs.ShowAdd = true
	cp.tabs.OnSelect = func(i int) { cp.switchTab(i) }
	cp.tabs.OnAdd = func() { cp.addTab() }
	cp.tabs.AddTip = strings.TrimSuffix(stripMenuShortcut(tr.ClipTabNew), "…")
	cp.tabs.OnRightClick = func(i int, x, y float32) { cp.openTabMenu(i) }

	cp.promptEd = text.New(text.Config{
		Placeholder: i18n.Tr("输入名称…"),
		OnSubmit:    func(string) { cp.endPrompt(true) },
		OnEscape:    func() { cp.endPrompt(false) },
	})
	cp.promptOkBt = widget.Button{Kind: widget.ButtonPrimary, Text: i18n.Tr("确定"), OnClick: func() { cp.endPrompt(true) }}
	cp.promptCancelBt = widget.Button{Kind: widget.ButtonIcon, Icon: icons.Close, Tooltip: tr.SettingsCancel, OnClick: func() { cp.endPrompt(false) }}

	cp.previewEd = text.New(text.Config{
		Multiline:  true,
		ReadOnly:   true,
		Borderless: true,
		FontSize:   13.5,
	})
	cp.trResultEd = text.New(text.Config{
		Multiline:  true,
		ReadOnly:   true,
		Borderless: true,
		FontSize:   13.5,
	})

	cp.pasteBt = widget.Button{Kind: widget.ButtonPrimary, Icon: icons.Clipboard, Text: stripMenuShortcut(tr.ClipMenuPaste), OnClick: func() { cp.paste(false) }}
	cp.pastePlainBt = widget.Button{Kind: widget.ButtonStandard, Text: stripMenuShortcut(tr.ClipMenuPastePlain), OnClick: func() { cp.paste(true) }}
	cp.noteBt = widget.Button{Kind: widget.ButtonSubtle, Icon: icons.Note, Tooltip: i18n.Tr("备注 (Shift+F2)，搜索时也会匹配"), OnClick: func() {
		if sel, ok := cp.selected(); ok {
			cp.editNote(sel)
		}
	}}
	cp.copyBt = widget.Button{Kind: widget.ButtonLink, Icon: icons.Copy, Text: tr.PopupCopy, OnClick: cp.copyPreview}
	cp.translateBt = widget.Button{Kind: widget.ButtonLink, Icon: icons.Translate, Text: tr.ClipMenuTranslate, OnClick: func() {
		if sel, ok := cp.selected(); ok && sel.Kind == cliphist.Text {
			cp.translateItem(sel.ID, false)
		}
	}}
	cp.copyTrBt = widget.Button{Kind: widget.ButtonLink, Text: tr.PopupCopy, Disabled: true, OnClick: cp.copyInlineTranslation}
	cp.openTrBt = widget.Button{Kind: widget.ButtonIcon, Icon: icons.PanelLeft, Tooltip: tr.ClipMenuOpenTranslate, OnClick: cp.openInlineInWorkbench}
	cp.closeTrBt = widget.Button{Kind: widget.ButtonIcon, Icon: icons.Close, Tooltip: i18n.Tr("关闭翻译"), OnClick: func() {
		cp.clearInlineTranslate()
		ws.invalidate()
	}}
	cp.pinItemBt = widget.Button{Kind: widget.ButtonLink, Icon: icons.Pin, Text: i18n.Tr("置顶"), Tooltip: i18n.Tr("置顶后将保留在顶部，不会被条数上限或自动清空删除 (Ctrl+P)"), OnClick: func() {
		if sel, ok := cp.selected(); ok {
			cp.togglePinItem(sel.ID, sel.Pinned)
		}
	}}
	cp.viewImgBt = widget.Button{Kind: widget.ButtonLink, Icon: icons.Eye, Text: i18n.Tr("看图"), Tooltip: i18n.Tr("打开内置看图器"), OnClick: cp.openSelectedInViewer}
	cp.editBt = widget.Button{Kind: widget.ButtonLink, Icon: icons.Edit, Text: tr.WorkspaceEdit, OnClick: func() {
		if sel, ok := cp.selected(); ok && sel.Kind == cliphist.Text {
			cp.startEdit(sel.ID)
		}
	}}
	cp.saveEdBt = widget.Button{Kind: widget.ButtonPrimary, Text: tr.CommonSave, OnClick: func() { cp.endEdit(true) }}
	cp.cancelEdBt = widget.Button{Kind: widget.ButtonStandard, Text: tr.SettingsCancel, OnClick: func() { cp.endEdit(false) }}

	if ws.opts.ClipStore != nil {
		_ = cp.loadTabs(0)
		cp.reload(0)
	}
	return cp
}

func splitMenuShortcut(s string) (label, key string) {
	if i := strings.IndexByte(s, '\t'); i >= 0 {
		return s[:i], s[i+1:]
	}
	return s, ""
}

func stripMenuShortcut(s string) string {
	label, _ := splitMenuShortcut(s)
	return label
}

func (p *clipPage) reloadLabels() {
	tr := i18n.Current()
	p.pasteBt.Text = stripMenuShortcut(tr.ClipMenuPaste)
	p.pastePlainBt.Text = stripMenuShortcut(tr.ClipMenuPastePlain)
	if p.copyBt.Icon != icons.Check {
		p.copyBt.Text = tr.PopupCopy
		p.copyBt.Icon = icons.Copy
	}
	p.translateBt.Text = tr.ClipMenuTranslate
	if p.copyTrBt.Icon == icons.None {
		p.copyTrBt.Text = tr.PopupCopy
	}
	p.openTrBt.Tooltip = tr.ClipMenuOpenTranslate
	p.editBt.Text = tr.WorkspaceEdit
	p.saveEdBt.Text = tr.CommonSave
	p.cancelEdBt.Text = tr.SettingsCancel
	p.promptCancelBt.Tooltip = tr.SettingsCancel
	p.closeTrBt.Tooltip = i18n.Tr("关闭翻译")
	p.tabs.AddTip = strings.TrimSuffix(stripMenuShortcut(tr.ClipTabNew), "…")
	_ = p.loadTabs(p.tabID())
}

func (p *clipPage) releaseGPUBitmaps() {
	p.stopDetailAnim()
	p.dropThumbs()
	hadStaticDetail := p.detailBmp != nil && len(p.detailFrames) == 0
	com.Release(&p.detailBmp)
	p.detailEpoch = 0
	if hadStaticDetail {
		p.detailNeedsRedecode = true
	}
}

func (p *clipPage) close() {
	p.closed = true
	p.listSeq++
	p.detailSeq++
	p.clearInlineTranslate()
	if p.searchTimer != nil {
		p.searchTimer.Stop()
	}
	if p.copyTimer != nil {
		p.copyTimer.Stop()
	}
	if p.copyTrTimer != nil {
		p.copyTrTimer.Stop()
	}
	p.stopDetailAnim()
	p.dropThumbs()
	com.Release(&p.detailBmp)
	p.promptEd.Close()
	p.previewEd.Close()
	p.trResultEd.Close()
}

func (p *clipPage) onSearchChanged(q string) {
	p.query = q
	if p.searchTimer != nil {
		p.searchTimer.Stop()
	}
	p.searchTimer = time.AfterFunc(clipSearchWait, func() {
		Post(func() {
			if !p.ws.disposed {
				p.reload(0)
			}
		})
	})
}

func (p *clipPage) tabID() int64 {
	if p.tabIdx >= 0 && p.tabIdx < len(p.tabList) {
		return p.tabList[p.tabIdx].ID
	}
	return 0
}

func (p *clipPage) loadTabs(keepID int64) error {
	if p.ws.opts.ClipStore == nil {
		return nil
	}
	ctx, cancel := storeCtx()
	defer cancel()
	tabs, err := p.ws.opts.ClipStore.Tabs(ctx)
	if err != nil {
		slog.Warn("load clipboard tabs", "err", err)
		return err
	}
	p.tabList = tabs
	cur := 0
	for i, t := range tabs {
		if t.ID == keepID {
			cur = i
			break
		}
	}
	p.tabIdx = cur
	labels := make([]string, len(tabs))
	for i, t := range tabs {
		if t.ID == cliphist.DefaultTab {
			labels[i] = i18n.Current().ClipDefaultTab
		} else {
			labels[i] = t.Name
		}
	}
	p.tabs.SetTabs(labels, cur, theme.Current())
	return nil
}

type clipRowMeta struct {
	textLines [2]string
	lineCount int
	fileTitle string
	fileDir   string
	imgMeta   string
	imgOCR    string
}

func makeClipRowMeta(it cliphist.Summary, tr *i18n.Catalog) clipRowMeta {
	var m clipRowMeta
	switch it.Kind {
	case cliphist.Image:
		m.imgMeta = fmt.Sprintf(tr.ClipImageMeta, it.Width, it.Height)
		if it.Animated {
			m.imgMeta = "GIF · " + m.imgMeta
		}
		if ocrLines := cliphist.Preview(it.Preview, 1); len(ocrLines) > 0 {
			m.imgOCR = ocrLines[0]
		}
	case cliphist.Files:
		if it.IsImageSet() {
			m.imgMeta = i18n.Trf("%d 张图片", it.Count)
			break
		}
		firstPath, _, _ := strings.Cut(it.Preview, "\n")
		title := filepath.Base(firstPath)
		if it.Count > 1 {
			title = fmt.Sprintf(tr.ClipFilesMore, title, it.Count)
		} else if it.Animated {
			title = "GIF · " + title
		}
		m.fileTitle = title
		m.fileDir = filepath.Dir(firstPath)
	default:
		lines := cliphist.Preview(it.Preview, 2)
		m.lineCount = min(2, len(lines))
		for k := 0; k < m.lineCount; k++ {
			m.textLines[k] = lines[k]
		}
	}
	return m
}

func buildClipRowMeta(items []cliphist.Summary, tr *i18n.Catalog) []clipRowMeta {
	if len(items) == 0 {
		return nil
	}
	out := make([]clipRowMeta, len(items))
	for i, it := range items {
		out[i] = makeClipRowMeta(it, tr)
	}
	return out
}

func (p *clipPage) reload(keepID int64) {
	p.reloadAt(keepID, 0)
}

func (p *clipPage) reloadAt(keepID int64, fallbackSel int) {
	if p.ws.opts.ClipStore == nil {
		return
	}
	p.listSeq++
	seq := p.listSeq
	p.loadingMore = false
	store := p.ws.opts.ClipStore
	tabID := p.tabID()
	query := strings.TrimSpace(p.query)
	filter := p.activeFilter()
	tr := i18n.Current()

	// Load only the first screen (clipPageSize = 100) for instant Alt+V open (~0.2ms
	// instead of ~34ms for 20,000 rows); scrolling lazily fetches subsequent pages.
	// When refreshing in-place with keepID, retain the currently loaded window up to 500 rows.
	fetchLimit := clipPageSize
	if keepID != 0 && len(p.items) > clipPageSize {
		fetchLimit = min(len(p.items), 500)
	}
	srcTabID := tabID
	if filter.AllTabs {
		srcTabID = 0
	}

	go func() {
		ctx, cancel := storeCtx()
		defer cancel()
		items, err := store.ListFiltered(ctx, tabID, query, filter, fetchLimit+1)
		hasMore := len(items) > fetchLimit
		if hasMore {
			items = items[:fetchLimit]
		}
		var meta []clipRowMeta
		if err == nil {
			meta = buildClipRowMeta(items, tr)
		}
		host.Post(func() {
			if p.closed || seq != p.listSeq {
				return
			}
			if err != nil {
				slog.Warn("list clipboard items", "tab", tabID, "query", query, "err", err)
				p.statusErr = fmt.Sprintf(i18n.Current().OpFailed, err.Error())
				p.ws.invalidate()
				return
			}
			p.statusErr = ""
			p.items = items
			p.exportBt.Disabled = len(items) == 0
			p.rowMeta = meta
			p.hasMore = hasMore
			p.loadingMore = false
			p.sel = -1
			if len(items) > 0 {
				p.sel = max(0, min(fallbackSel, len(items)-1))
				if keepID != 0 {
					for i, it := range items {
						if it.ID == keepID {
							p.sel = i
							break
						}
					}
				}
			}
			p.hot = -1
			p.hotAct = 0
			p.rebuildRowHeights()
			if keepID == 0 && fallbackSel == 0 {
				p.scroller.SetImmediate(0)
			}
			p.selBarInit = false
			if p.sel >= 0 {
				p.ensureSelVisible(false)
			}
			p.loadSelectedDetail()
			p.ws.invalidate()
		})
		sources, _ := store.Sources(ctx, srcTabID)
		host.Post(func() {
			if !p.closed && seq == p.listSeq {
				p.setSources(sources)
				p.ws.invalidate()
			}
		})
	}()
}

func (p *clipPage) setSources(sources []string) {
	p.sources = sources
	if p.sourceDD == nil {
		return
	}
	opts := make([]string, 0, len(sources)+1)
	opts = append(opts, i18n.Tr("全部来源"))
	selIdx := 0
	for i, src := range sources {
		opts = append(opts, src)
		if p.sourceFilter != "" && strings.EqualFold(src, p.sourceFilter) {
			selIdx = i + 1
		}
	}
	p.sourceDD.Items = opts
	p.sourceDD.Selected = selIdx
}

func (p *clipPage) selected() (cliphist.Summary, bool) {
	if p.sel < 0 || p.sel >= len(p.items) {
		return cliphist.Summary{}, false
	}
	return p.items[p.sel], true
}

func (p *clipPage) setSel(i int, animate bool) {
	if len(p.items) == 0 {
		p.sel = -1
		p.loadSelectedDetail()
		return
	}
	i = max(0, min(i, len(p.items)-1))
	changed := i != p.sel
	p.sel = i
	p.ensureSelVisible(animate)
	p.updateSelIndicator(animate)
	if changed {
		p.loadSelectedDetail()
	}
	if p.hasMore && !p.loadingMore && i >= len(p.items)-15 {
		p.loadMore()
	}
}

func (p *clipPage) loadSelectedDetail() {
	sel, ok := p.selected()
	if !ok || p.ws.opts.ClipStore == nil {
		p.detailSeq++
		p.detailID = 0
		p.detailWant.Store(0)
		p.detailItem = nil
		p.stopDetailAnim()
		p.detailFrames = nil
		p.detailDelays = nil
		p.detailFrameIdx = 0
		p.detailLastTick = time.Time{}
		p.clearInlineTranslate()
		com.Release(&p.detailBmp)
		p.previewEd.SetText("")
		p.copyBt.Disabled = true
		p.translateBt.Disabled = true
		p.pasteBt.Disabled = true
		p.pastePlainBt.Disabled = true
		p.editBt.Disabled = true
		p.pinItemBt.Disabled = true
		return
	}
	if p.detailID == sel.ID && p.detailItem != nil && p.editing == 0 {
		if sel.Animated && !winclip.IsGIFBytes(p.detailItem.PNG) {
			// Item was upgraded asynchronously from static bitmap to animated GIF: reload full item.
		} else {
			p.detailItem.Pinned = sel.Pinned
			p.syncDetailButtons()
			return
		}
	}
	if p.trOpen && p.trItemID != sel.ID {
		p.clearInlineTranslate()
	}
	p.detailID = sel.ID
	p.detailWant.Store(sel.ID)
	p.detailItem = nil
	p.stopDetailAnim()
	p.detailFrames = nil
	p.detailDelays = nil
	p.detailFrameIdx = 0
	p.detailLastTick = time.Time{}
	p.copyBt.Text = i18n.Current().PopupCopy
	p.copyBt.Icon = icons.Copy
	com.Release(&p.detailBmp)
	p.detailNeedsRedecode = false
	p.detailW, p.detailH = 0, 0
	p.detailOrigW, p.detailOrigH = 0, 0
	p.detailImgR = gfx.Rect{}

	// Immediate zero-latency preview from Summary while full SQLite row loads off-thread.
	if sel.Kind == cliphist.Text || sel.Kind == cliphist.Files {
		p.previewEd.SetReadOnly(true)
		p.previewEd.SetText(lf(sel.Preview))
	} else {
		p.previewEd.SetText("")
	}
	p.syncDetailButtons()

	p.detailSeq++
	seq := p.detailSeq
	targetID := sel.ID
	fallbackPreview := sel.Preview
	store := p.ws.opts.ClipStore

	p.loadDetail(targetID, func() {
		ctx, cancel := storeCtx()
		it, err := store.Get(ctx, targetID)
		cancel()
		host.Post(func() {
			if p.closed || seq != p.detailSeq || p.editing != 0 || p.detailID != targetID {
				return
			}
			if err != nil {
				p.detailItem = nil
				p.previewEd.SetText(fallbackPreview)
				p.syncDetailButtons()
				p.ws.invalidate()
				return
			}
			p.detailItem = &it
			switch it.Kind {
			case cliphist.Text:
				p.previewEd.SetReadOnly(true)
				p.previewEd.SetText(lf(it.Text))
			case cliphist.Files:
				paths := it.Paths()
				if it.IsImageSet() {
					p.previewEd.SetText("")
					p.decodeDetailSetAsync(it.ID, it.SetImages())
				} else if len(paths) == 1 && IsImageFilePath(paths[0]) {
					p.previewEd.SetText("")
					p.decodeDetailFileImageAsync(it.ID, paths[0])
				} else {
					p.previewEd.SetReadOnly(true)
					p.previewEd.SetText(strings.Join(paths, "\n"))
				}
			case cliphist.Image:
				p.previewEd.SetText("")
				p.decodeDetailImageAsync(it.ID, it)
			}
			p.syncDetailButtons()
			p.ws.invalidate()
		})
	})
}

// loadDetail runs load in the background, one at a time, unless another item is selected by then.
func (p *clipPage) loadDetail(id int64, load func()) {
	go func() {
		p.detailLoad.Lock()
		defer p.detailLoad.Unlock()
		if p.detailWant.Load() == id {
			load()
		}
	}()
}

func (p *clipPage) syncDetailButtons() {
	sel, ok := p.selected()
	p.pasteBt.Disabled = !ok
	p.pastePlainBt.Disabled = !ok || (!sel.Rich && sel.Kind != cliphist.Files)
	p.copyBt.Disabled = !ok
	p.viewImgBt.Disabled = !ok || !p.isItemPreviewableImage(sel)
	p.translateBt.Disabled = !ok || sel.Kind != cliphist.Text
	p.editBt.Disabled = !ok || sel.Kind != cliphist.Text
	p.pinItemBt.Disabled = !ok
	if ok && sel.Pinned {
		p.pinItemBt.Icon = icons.PinFilled
		p.pinItemBt.Active = true
	} else {
		p.pinItemBt.Icon = icons.Pin
		p.pinItemBt.Active = false
	}
}

func (p *clipPage) stopDetailAnim() {
	if p.detailAnimTimer != nil {
		p.detailAnimTimer.Stop()
		p.detailAnimTimer = nil
	}
}

func (p *clipPage) scheduleDetailAnimWake(d time.Duration) {
	p.stopDetailAnim()
	targetID := p.detailID
	p.detailAnimTimer = time.AfterFunc(d, func() {
		Post(func() {
			if p.closed || p.ws == nil || p.ws.disposed || p.detailID != targetID || len(p.detailFrames) <= 1 {
				return
			}
			if p.ws.page != PageClipboard || p.ws.win == nil || !p.ws.win.ActuallyVisible() || p.ws.win.Minimized() {
				return
			}
			p.ws.invalidate()
		})
	})
}

func (p *clipPage) applyDecodedDetailFrames(id int64, frames []*image.NRGBA, delays []time.Duration, origW, origH int) {
	if len(frames) == 0 {
		return
	}
	Post(func() {
		if p.closed || p.ws == nil || p.ws.disposed || p.detailID != id || p.ws.win == nil || p.ws.win.Surface() == nil {
			return
		}
		if !p.ws.win.Surface().Attached() {
			if len(frames) == 1 {
				p.detailNeedsRedecode = true
			}
			return
		}
		p.stopDetailAnim()
		com.Release(&p.detailBmp)
		first := frames[0]
		dw, dh := first.Bounds().Dx(), first.Bounds().Dy()
		bmp, err := p.ws.win.Surface().NewBitmapFromNRGBA(dw, dh, first.Pix)
		if err != nil || bmp == nil {
			if len(frames) == 1 {
				p.detailNeedsRedecode = true
			}
			return
		}
		p.detailBmp = bmp
		p.detailEpoch = host.Device().Epoch()
		p.detailNeedsRedecode = false
		p.detailW, p.detailH = dw, dh
		p.detailOrigW, p.detailOrigH = origW, origH
		if len(frames) > 1 {
			p.detailFrames = frames
			p.detailDelays = delays
			p.detailFrameIdx = 0
			p.detailLastTick = time.Now()
		} else {
			p.detailFrames = nil
			p.detailDelays = nil
			p.detailFrameIdx = 0
			p.detailLastTick = time.Time{}
		}
		p.ws.invalidate()
	})
}

func (p *clipPage) decodeDetailImageAsync(id int64, it cliphist.Item) {
	if len(it.PNG) == 0 && len(it.HTML) == 0 {
		return
	}
	p.loadDetail(id, func() {
		if gifRaw := cliphist.ResolveGIFBytes(it); len(gifRaw) > 0 {
			if frames, delays, origW, origH, err := winclip.DecodeGIFAnimation(gifRaw, 640); err == nil && len(frames) > 0 {
				p.applyDecodedDetailFrames(id, frames, delays, origW, origH)
				return
			}
		}
		if len(it.PNG) > 0 {
			p.showDetailPicture(id, cliphist.SetImage{Data: it.PNG})
		}
	})
}

// showDetailPicture decodes a picture just large enough for the detail pane and shows it there.
func (p *clipPage) showDetailPicture(id int64, si cliphist.SetImage) {
	img, w, h, err := decodeCapped(context.Background(), si, 720)
	if err != nil {
		slog.Warn("decode clipboard preview", "err", err)
		return
	}
	p.applyDecodedDetailFrames(id, []*image.NRGBA{img}, nil, w, h)
}

func (p *clipPage) isItemPreviewableImage(s cliphist.Summary) bool {
	if s.Kind == cliphist.Image || s.IsImageSet() {
		return true
	}
	if s.Kind == cliphist.Files {
		line := strings.TrimSpace(s.Preview)
		if line != "" && !strings.ContainsAny(line, "\r\n") && IsImageFilePath(line) {
			return true
		}
		if p.detailItem != nil && p.detailItem.ID == s.ID {
			paths := p.detailItem.Paths()
			return len(paths) == 1 && IsImageFilePath(paths[0])
		}
	}
	return false
}

func (p *clipPage) isDetailPreviewImage() bool {
	if p.detailItem == nil {
		return false
	}
	if p.detailItem.Kind == cliphist.Image || p.detailItem.IsImageSet() {
		return true
	}
	if p.detailItem.Kind == cliphist.Files {
		paths := p.detailItem.Paths()
		return len(paths) == 1 && IsImageFilePath(paths[0])
	}
	return false
}

// decodeSetImage decodes a picture of an image set: its kept bytes, else its file.
func decodeSetImage(si cliphist.SetImage) (*image.NRGBA, error) {
	if len(si.Data) > 0 {
		return DecodeImageBytes(si.Data)
	}
	return DecodeImageFile(si.Path)
}

// decodeCapped decodes a picture no larger than maxDim pixels, upright, and returns its full size.
func decodeCapped(ctx context.Context, si cliphist.SetImage, maxDim int) (img *image.NRGBA, w, h int, err error) {
	var d *imgcodec.DecodedImage
	if len(si.Data) > 0 {
		d, err = imgcodec.DecodeBytes(ctx, si.Data, filepath.Ext(si.Path), imgcodec.DecodeOptions{MaxDim: maxDim, FastPreview: true})
	} else {
		d, err = imgcodec.DecodeThumbFile(ctx, si.Path, maxDim)
	}
	if err != nil {
		return nil, 0, 0, err
	}
	img, w, h = d.ToNRGBA(), d.Meta.Width, d.Meta.Height
	if img == nil {
		return nil, 0, 0, errors.New("empty decoded image")
	}
	if o := d.Meta.Orientation; o >= 2 && o <= 8 {
		img = imgcodec.BakeTransformNRGBA(img, o, 0, false, false)
		if o >= 5 {
			w, h = h, w
		}
	}
	return img, w, h, nil
}

// decodeFitted decodes a picture and shrinks it into a square of side px.
func decodeFitted(ctx context.Context, im cliphist.SetImage, side int) (*image.NRGBA, error) {
	src, _, _, err := decodeCapped(ctx, im, 2*side)
	if err != nil {
		return nil, err
	}
	w, h := src.Rect.Dx(), src.Rect.Dy()
	if w <= side && h <= side {
		return src, nil
	}
	scale := min(float64(side)/float64(w), float64(side)/float64(h))
	return imgio.Scale(src, max(1, int(float64(w)*scale)), max(1, int(float64(h)*scale)), imgio.CatmullRom)
}

// decodeDetailSetAsync shows the pictures of an image set in the detail pane, as a contact
// sheet of the first dozen.
func (p *clipPage) decodeDetailSetAsync(id int64, imgs []cliphist.SetImage) {
	if len(imgs) == 0 {
		return
	}
	p.loadDetail(id, func() {
		const maxShown, cell, gap = 12, 220, 8
		n := min(len(imgs), maxShown)
		cols := min(n, 3)
		if n == 4 {
			cols = 2
		}
		rows := (n + cols - 1) / cols
		sheet := image.NewNRGBA(image.Rect(0, 0, cols*cell+(cols-1)*gap, rows*cell+(rows-1)*gap))
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		for i := range n {
			x, y := (i%cols)*(cell+gap), (i/cols)*(cell+gap)
			src, err := decodeFitted(ctx, imgs[i], cell)
			if err != nil {
				// A picture that is gone keeps its place.
				draw.Draw(sheet, image.Rect(x, y, x+cell, y+cell), image.NewUniform(color.NRGBA{128, 128, 128, 48}), image.Point{}, draw.Src)
				continue
			}
			corner := image.Pt(x+(cell-src.Rect.Dx())/2, y+(cell-src.Rect.Dy())/2)
			draw.Draw(sheet, src.Rect.Add(corner), src, image.Point{}, draw.Src)
		}
		p.applyDecodedDetailFrames(id, []*image.NRGBA{sheet}, nil, sheet.Rect.Dx(), sheet.Rect.Dy())
	})
}

// setViewerEntries lists the pictures of an image set for the image viewer. The set is
// read from the database once, when the first of them is shown.
func (p *clipPage) setViewerEntries(s cliphist.Summary) []ImageViewerEntry {
	var once sync.Once
	var imgs []cliphist.SetImage
	var loadErr error
	picture := func(i int) (cliphist.SetImage, error) {
		once.Do(func() {
			ctx, cancel := storeCtx()
			defer cancel()
			var it cliphist.Item
			it, loadErr = p.ws.opts.ClipStore.Get(ctx, s.ID)
			imgs = it.SetImages()
		})
		if loadErr != nil {
			return cliphist.SetImage{}, loadErr
		}
		if i >= len(imgs) {
			return cliphist.SetImage{}, fmt.Errorf("picture %d of the set is missing", i+1)
		}
		return imgs[i], nil
	}
	out := make([]ImageViewerEntry, s.Count)
	for i := range out {
		title := i18n.Trf("图片 %d/%d", i+1, s.Count)
		if s.Source != "" {
			title = s.Source + " · " + title
		}
		out[i] = ImageViewerEntry{
			Title: title,
			Load: func() (*image.NRGBA, error) {
				si, err := picture(i)
				if err != nil {
					return nil, err
				}
				return decodeSetImage(si)
			},
			LoadRaw: func() ([]byte, error) {
				si, err := picture(i)
				if err != nil {
					return nil, err
				}
				if raw, err := si.Bytes(); err == nil && winclip.IsGIFBytes(raw) {
					return raw, nil
				}
				return nil, nil
			},
		}
	}
	return out
}

func (p *clipPage) decodeDetailFileImageAsync(id int64, filePath string) {
	if filePath == "" {
		return
	}
	p.loadDetail(id, func() {
		if raw := winclip.ReadGIFFileLimited(filePath, 64<<20); len(raw) > 0 {
			if frames, delays, origW, origH, err := winclip.DecodeGIFAnimation(raw, 640); err == nil && len(frames) > 0 {
				p.applyDecodedDetailFrames(id, frames, delays, origW, origH)
				return
			}
		}
		p.showDetailPicture(id, cliphist.SetImage{Path: filePath})
	})
}

func (p *clipPage) loadFullClipImage(id int64) (*image.NRGBA, string, error) {
	if p.ws == nil || p.ws.opts.ClipStore == nil {
		return nil, "", fmt.Errorf("store unavailable")
	}
	ctx, cancel := storeCtx()
	it, err := p.ws.opts.ClipStore.Get(ctx, id)
	cancel()
	if err != nil {
		return nil, "", err
	}
	if it.Kind == cliphist.Image && len(it.PNG) > 0 {
		im, decErr := DecodeImageBytes(it.PNG)
		kindLabel := i18n.Tr("剪贴板图片")
		if winclip.IsGIFBytes(it.PNG) {
			kindLabel = i18n.Tr("剪贴板 GIF")
		}
		title := fmt.Sprintf("%s %d×%d", kindLabel, it.Width, it.Height)
		if it.Source != "" {
			title = it.Source + " · " + title
		}
		return im, title, decErr
	}
	if imgs := it.SetImages(); len(imgs) > 0 {
		im, err := decodeSetImage(imgs[0])
		return im, imgs[0].Path, err
	}
	if it.Kind == cliphist.Files {
		paths := it.Paths()
		if len(paths) == 1 && IsImageFilePath(paths[0]) {
			im, decErr := DecodeImageFile(paths[0])
			return im, paths[0], decErr
		}
	}
	return nil, "", fmt.Errorf("not an image item")
}

func (p *clipPage) loadFullClipRawBytes(id int64) ([]byte, error) {
	if p.ws == nil || p.ws.opts.ClipStore == nil {
		return nil, fmt.Errorf("store unavailable")
	}
	ctx, cancel := storeCtx()
	it, err := p.ws.opts.ClipStore.Get(ctx, id)
	cancel()
	if err != nil {
		return nil, err
	}
	if raw := cliphist.ResolveGIFBytes(it); len(raw) > 0 {
		return raw, nil
	}
	if imgs := it.SetImages(); len(imgs) > 0 {
		if raw, err := imgs[0].Bytes(); err == nil && winclip.IsGIFBytes(raw) {
			return raw, nil
		}
	}
	return nil, nil
}

func (p *clipPage) pinClipItem(targetID int64) {
	go func() {
		if raw, err := p.loadFullClipRawBytes(targetID); err == nil && winclip.IsGIFBytes(raw) {
			if p.ws != nil && p.ws.opts.OnPinGIF != nil {
				p.ws.opts.OnPinGIF(raw, i18n.Tr("剪贴板 GIF"))
				return
			}
		}
		im, _, err := p.loadFullClipImage(targetID)
		if err == nil && im != nil && p.ws != nil && p.ws.opts.OnStitchPin != nil {
			Post(func() {
				if p.ws != nil && !p.ws.disposed {
					p.ws.opts.OnStitchPin(im)
				}
			})
		}
	}()
}

func (p *clipPage) openSelectedInViewer() {
	if sel, ok := p.selected(); ok {
		p.openItemInViewer(sel.ID)
	}
}

func (p *clipPage) openItemInViewer(targetID int64) {
	if p.ws == nil || p.ws.opts.ClipStore == nil {
		return
	}
	var gallery []ImageViewerEntry
	initIdx := 0
	for _, s := range p.items {
		if !p.isItemPreviewableImage(s) {
			continue
		}
		itemID := s.ID
		if s.IsImageSet() {
			if itemID == targetID {
				initIdx = len(gallery)
			}
			gallery = append(gallery, p.setViewerEntries(s)...)
			continue
		}
		label := i18n.Trf("图片 #%d", itemID)
		if s.Kind == cliphist.Image && s.Width > 0 && s.Height > 0 {
			label = fmt.Sprintf("%d × %d", s.Width, s.Height)
			if s.Animated {
				label = "GIF · " + label
			}
			if s.Source != "" {
				label = s.Source + " · " + label
			}
		} else if s.Kind == cliphist.Files {
			label = strings.TrimSpace(s.Preview)
		}
		if itemID == targetID {
			initIdx = len(gallery)
		}
		gallery = append(gallery, ImageViewerEntry{
			Title: label,
			Load: func() (*image.NRGBA, error) {
				im, _, err := p.loadFullClipImage(itemID)
				return im, err
			},
			LoadRaw: func() ([]byte, error) {
				return p.loadFullClipRawBytes(itemID)
			},
		})
	}
	if len(gallery) == 0 {
		gallery = []ImageViewerEntry{{
			Title: i18n.Trf("图片 #%d", targetID),
			Load: func() (*image.NRGBA, error) {
				im, _, err := p.loadFullClipImage(targetID)
				return im, err
			},
			LoadRaw: func() ([]byte, error) {
				return p.loadFullClipRawBytes(targetID)
			},
		}}
		initIdx = 0
	}
	p.ws.OpenImageViewer(nil, "", gallery, initIdx)
}

func (p *clipPage) sendItemToWorkbench(targetID int64) {
	go func() {
		im, _, err := p.loadFullClipImage(targetID)
		if err != nil || im == nil {
			return
		}
		Post(func() {
			if p.ws != nil && !p.ws.disposed {
				p.ws.OpenStitchImages(im)
			}
		})
	}()
}

func (p *clipPage) sendItemToBBox(targetID int64) {
	go func() {
		im, title, err := p.loadFullClipImage(targetID)
		if err != nil || im == nil {
			return
		}
		Post(func() {
			if p.ws != nil && !p.ws.disposed {
				p.ws.OpenInBBox(im, filepath.Base(title))
			}
		})
	}()
}

func (p *clipPage) copyPreview() {
	if p.detailItem == nil {
		return
	}
	flashCopied := func(err error) {
		if p.ws.disposed {
			return
		}
		tr := i18n.Current()
		if err != nil {
			p.copyBt.Text = tr.PopupCopyRetry
			p.copyBt.Icon = icons.Copy
		} else {
			p.copyBt.Text = tr.PopupCopied
			p.copyBt.Icon = icons.Check
			if p.copyTimer != nil {
				p.copyTimer.Stop()
			}
			p.copyTimer = time.AfterFunc(1600*time.Millisecond, func() {
				Post(func() {
					if !p.ws.disposed {
						p.copyBt.Text = i18n.Current().PopupCopy
						p.copyBt.Icon = icons.Copy
						p.ws.invalidate()
					}
				})
			})
		}
		p.ws.invalidate()
	}
	if p.detailItem.Kind != cliphist.Text {
		if p.ws.opts.CopyClip != nil {
			p.ws.opts.CopyClip(p.detailItem.ID)
			flashCopied(nil)
		}
		return
	}
	val := lf(p.detailItem.Text)
	if val == "" {
		return
	}
	copyTextAsync(val, func(err error) {
		if p.ws.disposed {
			return
		}
		tr := i18n.Current()
		if err != nil {
			p.copyBt.Text = tr.PopupCopyRetry
			p.copyBt.Icon = icons.Copy
		} else {
			p.copyBt.Text = tr.PopupCopied
			p.copyBt.Icon = icons.Check
			if p.copyTimer != nil {
				p.copyTimer.Stop()
			}
			p.copyTimer = time.AfterFunc(1600*time.Millisecond, func() {
				Post(func() {
					if !p.ws.disposed {
						p.copyBt.Text = i18n.Current().PopupCopy
						p.copyBt.Icon = icons.Copy
						p.ws.invalidate()
					}
				})
			})
		}
		p.ws.invalidate()
	})
}

func (p *clipPage) ensureSelVisible(animate bool) {
	if p.sel < 0 || p.sel+1 >= len(p.rowTop) || p.listView.H <= 0 {
		return
	}
	p.scroller.EnsureVisible(p.rowTop[p.sel]-4, p.rowTop[p.sel+1]+4, animate, time.Now(), theme.Current().ReducedMotion)
}

func (p *clipPage) updateSelIndicator(animate bool) {
	if p.sel < 0 || p.sel+1 >= len(p.rowTop) {
		p.selBarInit = false
		return
	}
	rowH := p.rowTop[p.sel+1] - p.rowTop[p.sel] - 4
	barH := max(16, rowH*0.52)
	barY := p.rowTop[p.sel] + (rowH-barH)*0.5
	if !p.selBarInit || !animate {
		p.selBarY.SetImmediate(barY)
		p.selBarH.SetImmediate(barH)
		p.selBarInit = true
		return
	}
	rm := theme.Current().ReducedMotion
	p.selBarY.To(barY, motion.DurFastIndicator, motion.EaseMove, rm)
	p.selBarH.To(barH, motion.DurFastIndicator, motion.EaseMove, rm)
}

func (p *clipPage) rebuildRowHeights() {
	p.rowTop = p.rowTop[:0]
	y := float32(6)
	const rowGap float32 = 4
	for i, it := range p.items {
		p.rowTop = append(p.rowTop, y)
		y += p.itemHeight(i, it) + rowGap
	}
	p.rowTop = append(p.rowTop, y+2)
	if !p.listView.Empty() {
		p.scroller.SetBounds(y+2, p.listView.H)
	}
}

// clipNoteH is the line a note adds at the bottom of a list row.
const clipNoteH float32 = 20

func (p *clipPage) itemHeight(idx int, it cliphist.Summary) float32 {
	if it.Note != "" {
		return p.bodyHeight(idx, it) + clipNoteH
	}
	return p.bodyHeight(idx, it)
}

func (p *clipPage) bodyHeight(idx int, it cliphist.Summary) float32 {
	const padY float32 = 10
	const lineH float32 = 19.5
	switch {
	case it.Kind == cliphist.Image || it.IsImageSet():
		_, h := thumbSizeDIP(it)
		return padY*2 + max(h, 42)
	case it.Kind == cliphist.Files:
		return padY*2 + lineH*2
	default:
		if idx >= 0 && idx < len(p.rowMeta) && p.rowMeta[idx].lineCount > 0 {
			return padY*2 + float32(p.rowMeta[idx].lineCount)*lineH
		}
		lines := cliphist.Preview(it.Preview, 2)
		return padY*2 + float32(max(1, len(lines)))*lineH
	}
}

func thumbSizeDIP(it cliphist.Summary) (float32, float32) {
	w, h := float32(max(it.Width, 1)), float32(max(it.Height, 1))
	maxW := float32(100)
	if it.IsImageSet() {
		maxW = cliphist.SetStripTiles*56 + (cliphist.SetStripTiles-1)*2
	}
	scale := min(maxW/w, 56/h, 1)
	return max(24, w*scale), max(24, h*scale)
}

func (p *clipPage) rowAt(yDIP float32) int {
	if len(p.items) == 0 || !p.listView.Contains(p.listView.X+1, yDIP) {
		return -1
	}
	cy := yDIP - p.listView.Y + p.scroller.Offset()
	i := sort.Search(len(p.items), func(i int) bool { return p.rowTop[i+1] > cy })
	if i < 0 || i >= len(p.items) || cy < p.rowTop[i] || cy >= p.rowTop[i+1]-4 {
		return -1
	}
	return i
}

func (p *clipPage) rowRectInView(i int) gfx.Rect {
	top := p.listView.Y + p.rowTop[i] - p.scroller.Offset()
	h := p.rowTop[i+1] - p.rowTop[i] - 4
	return gfx.Rect{X: p.listView.X + 6, Y: top, W: motion.ContentRect(p.listView).W - 6, H: h}
}

func (p *clipPage) rowActionRects(it cliphist.Summary, rowR gfx.Rect) (pinR, trR, editR, delR gfx.Rect) {
	const sz float32 = 24
	const gap float32 = 4
	y := rowR.Y + (rowR.H-sz)*0.5
	x := rowR.Right() - 8 - sz
	delR = gfx.Rect{X: x, Y: y, W: sz, H: sz}
	x -= sz + gap
	if it.Kind == cliphist.Text {
		editR = gfx.Rect{X: x, Y: y, W: sz, H: sz}
		x -= sz + gap
		trR = gfx.Rect{X: x, Y: y, W: sz, H: sz}
		x -= sz + gap
	}
	pinR = gfx.Rect{X: x, Y: y, W: sz, H: sz}
	return
}

// rowActionTip names row quick action act (1 pin, 2 translate, 3 edit, 4 delete) of it.
func (p *clipPage) rowActionTip(it cliphist.Summary, act int, pinR, trR, editR, delR gfx.Rect) (tip, key string, r gfx.Rect) {
	tr := i18n.Current()
	switch act {
	case 1:
		label := tr.ClipMenuPin
		if it.Pinned {
			label = tr.ClipMenuUnpin
		}
		tip, key = splitMenuShortcut(label)
		return tip, key, pinR
	case 2:
		return tr.ClipMenuTranslate, "Ctrl+T", trR
	case 3:
		tip, key = splitMenuShortcut(tr.ClipMenuEdit)
		return tip, key, editR
	default:
		tip, key = splitMenuShortcut(tr.ClipMenuDelete)
		return tip, key, delR
	}
}

func (p *clipPage) switchTab(i int) {
	if p.onPrompt != nil {
		p.endPrompt(false)
	}
	if i < 0 || i >= len(p.tabList) {
		return
	}
	if i == p.tabIdx && !p.allTabs {
		return
	}
	p.tabIdx = i
	p.allTabs = false
	p.sourceFilter = ""
	p.tabs.Select(i, theme.Current())
	p.reload(0)
}

func (p *clipPage) paste(plain bool) {
	sel, ok := p.selected()
	if !ok {
		return
	}
	p.ws.hideMode(true)
	if p.ws.opts.PasteClip != nil {
		p.ws.opts.PasteClip(sel.ID, plain)
	}
}

func (p *clipPage) copySelected() {
	sel, ok := p.selected()
	if !ok {
		return
	}
	p.ws.hideMode(true)
	if p.ws.opts.CopyClip != nil {
		p.ws.opts.CopyClip(sel.ID)
	}
}

func (p *clipPage) togglePinItem(id int64, pinned bool) {
	if p.ws.opts.ClipStore == nil {
		return
	}
	ctx, cancel := storeCtx()
	err := p.ws.opts.ClipStore.SetPinned(ctx, id, !pinned)
	cancel()
	if err != nil {
		p.statusErr = fmt.Sprintf(i18n.Current().OpFailed, err.Error())
		p.ws.invalidate()
		return
	}
	p.reload(id)
}

func (p *clipPage) deleteItem(id int64) {
	if p.ws.opts.ClipStore == nil {
		return
	}
	nextSel := p.sel
	ctx, cancel := storeCtx()
	removed, err := p.ws.opts.ClipStore.Remove(ctx, id)
	cancel()
	if err != nil {
		p.statusErr = fmt.Sprintf(i18n.Current().OpFailed, err.Error())
		p.ws.invalidate()
		return
	}
	p.dropThumb(id)
	p.reloadAt(0, nextSel)
	p.ws.offerUndo(i18n.Tr("已删除 1 条记录"), func() { p.restoreItem(removed) })
}

// restoreItem undoes deleteItem and selects the item again.
func (p *clipPage) restoreItem(r cliphist.Removed) {
	if p.ws.opts.ClipStore == nil {
		return
	}
	ctx, cancel := storeCtx()
	id, err := p.ws.opts.ClipStore.Restore(ctx, r)
	cancel()
	if err != nil {
		p.statusErr = fmt.Sprintf(i18n.Current().OpFailed, err.Error())
		p.ws.invalidate()
		return
	}
	p.reload(id)
}

func (p *clipPage) moveItem(id, tabID int64) {
	if p.ws.opts.ClipStore == nil {
		return
	}
	ctx, cancel := storeCtx()
	err := p.ws.opts.ClipStore.MoveTo(ctx, id, tabID)
	cancel()
	if err != nil {
		p.statusErr = fmt.Sprintf(i18n.Current().OpFailed, err.Error())
		p.ws.invalidate()
		return
	}
	p.reload(0)
}

func (p *clipPage) clearInlineTranslate() {
	p.trSeq++
	if p.trCancel != nil {
		p.trCancel()
		p.trCancel = nil
	}
	p.trOpen = false
	p.trItemID = 0
	p.trSource = ""
	p.trLoading = false
	p.trErr = false
	p.trResultEd.SetRTL(false)
	p.trResultEd.SetText("")
	p.copyTrBt.Disabled = true
}

func (p *clipPage) translateItem(id int64, openWorkbench bool) {
	var src string
	if p.detailItem != nil && p.detailID == id && p.detailItem.Kind == cliphist.Text {
		src = strings.TrimSpace(lf(p.detailItem.Text))
	} else if p.ws.opts.ClipStore != nil {
		ctx, cancel := storeCtx()
		it, err := p.ws.opts.ClipStore.Get(ctx, id)
		cancel()
		if err != nil {
			p.statusErr = fmt.Sprintf(i18n.Current().OpFailed, err.Error())
			p.ws.invalidate()
			return
		}
		if it.Kind != cliphist.Text {
			return
		}
		src = strings.TrimSpace(lf(it.Text))
	}
	if src == "" {
		return
	}
	if openWorkbench || p.prevCard.Empty() {
		p.ws.OpenInTranslateAndRun(src)
		return
	}

	tr := i18n.Current()
	p.trSeq++
	if p.trCancel != nil {
		p.trCancel()
		p.trCancel = nil
	}
	p.trOpen = true
	p.trItemID = id
	p.trSource = src
	p.trDir = tr.PopupResult
	p.copyTrBt.Text = tr.PopupCopy
	p.copyTrBt.Icon = icons.None
	p.copyTrBt.Disabled = true

	if p.ws.opts.TranslateText == nil {
		p.trLoading = false
		p.trErr = true
		p.trResultEd.SetRTL(false)
		p.trResultEd.SetText(tr.NoTranslateEngine)
		p.ws.invalidate()
		return
	}

	seq := p.trSeq
	ctx, cancel := context.WithTimeout(Context(), 60*time.Second)
	p.trCancel = cancel
	p.trLoading = true
	p.trErr = false
	p.trShimmer = time.Now()
	p.trResultEd.SetRTL(false)
	p.trResultEd.SetText(tr.PopupTranslating)
	p.ws.invalidate()
	target := p.ws.autoTarget(src)

	go func() {
		dir, translated, err := p.ws.opts.TranslateText(ctx, src, -1)
		cancel()
		Post(func() {
			if p.ws.disposed || seq != p.trSeq || !p.trOpen {
				return
			}
			p.trLoading = false
			p.trCancel = nil
			if dir != "" {
				p.trDir = dir
			}
			if err != nil {
				p.trErr = true
				p.trResultEd.SetRTL(false)
				p.trResultEd.SetText(err.Error())
				p.copyTrBt.Disabled = true
			} else {
				p.trErr = false
				p.trResultEd.SetRTL(translate.UseRTL(target, translated))
				p.trResultEd.SetText(translated)
				p.copyTrBt.Text = i18n.Current().PopupCopy
				p.copyTrBt.Icon = icons.None
				p.copyTrBt.Disabled = strings.TrimSpace(translated) == ""
			}
			p.ws.invalidate()
		})
	}()
}

func (p *clipPage) openInlineInWorkbench() {
	src := p.trSource
	if src == "" && p.detailItem != nil && p.detailItem.Kind == cliphist.Text {
		src = strings.TrimSpace(lf(p.detailItem.Text))
	}
	if src == "" {
		return
	}
	if !p.trLoading && !p.trErr && strings.TrimSpace(p.trResultEd.Text()) != "" {
		p.ws.OpenInTranslate(src, lf(p.trResultEd.Text()))
	} else {
		p.ws.OpenInTranslateAndRun(src)
	}
}

func (p *clipPage) copyInlineTranslation() {
	if p.trLoading || p.trErr {
		return
	}
	val := lf(p.trResultEd.Text())
	if val == "" {
		return
	}
	copyTextAsync(val, func(err error) {
		if p.ws.disposed {
			return
		}
		tr := i18n.Current()
		if err != nil {
			p.copyTrBt.Text = tr.PopupCopyRetry
			p.copyTrBt.Icon = icons.None
		} else {
			p.copyTrBt.Text = tr.PopupCopied
			p.copyTrBt.Icon = icons.Check
			if p.copyTrTimer != nil {
				p.copyTrTimer.Stop()
			}
			p.copyTrTimer = time.AfterFunc(1600*time.Millisecond, func() {
				Post(func() {
					if !p.ws.disposed {
						p.copyTrBt.Text = i18n.Current().PopupCopy
						p.copyTrBt.Icon = icons.None
						p.ws.invalidate()
					}
				})
			})
		}
		p.ws.invalidate()
	})
}

func (p *clipPage) startEdit(id int64) {
	p.clearInlineTranslate()
	if p.ws.opts.ClipStore == nil {
		return
	}
	ctx, cancel := storeCtx()
	it, err := p.ws.opts.ClipStore.Get(ctx, id)
	cancel()
	if err != nil {
		p.statusErr = fmt.Sprintf(i18n.Current().OpFailed, err.Error())
		p.ws.invalidate()
		return
	}
	p.editing = it.ID
	p.detailItem = &it
	p.previewEd.SetReadOnly(false)
	p.previewEd.SetText(lf(it.Text))
	p.ws.search.Focus(p.ws.win, false, true)
	p.previewEd.Focus(p.ws.win, true, theme.Current().ReducedMotion)
	p.ws.invalidate()
}

func (p *clipPage) endEdit(save bool) {
	id := p.editing
	if save && id != 0 && p.ws.opts.ClipStore != nil {
		ctx, cancel := storeCtx()
		err := p.ws.opts.ClipStore.SetText(ctx, id, p.previewEd.Text())
		cancel()
		if err != nil {
			p.statusErr = fmt.Sprintf(i18n.Current().OpFailed, err.Error())
			p.ws.invalidate()
			return
		}
	}
	p.editing = 0
	p.previewEd.SetReadOnly(true)
	p.previewEd.Focus(p.ws.win, false, true)
	p.ws.search.Focus(p.ws.win, true, theme.Current().ReducedMotion)
	p.detailID = 0
	if save {
		p.reload(id)
	} else {
		p.loadSelectedDetail()
		p.ws.invalidate()
	}
}

func (p *clipPage) askName(label, initial string, onOK func(string) error) {
	p.askText(label, initial, i18n.Tr("输入名称…"), false, onOK)
}

// askText opens the inline prompt; allowEmpty accepts an empty answer instead of treating
// it as a cancel.
func (p *clipPage) askText(label, initial, placeholder string, allowEmpty bool, onOK func(string) error) {
	p.promptLabel = label
	p.promptEmpty = allowEmpty
	p.promptEd.SetPlaceholder(placeholder)
	p.promptEd.SetText(initial)
	p.promptEd.SelectAll()
	p.onPrompt = onOK
	p.ws.search.Focus(p.ws.win, false, true)
	p.promptEd.Focus(p.ws.win, true, theme.Current().ReducedMotion)
	p.ws.invalidate()
}

func (p *clipPage) endPrompt(confirm bool) {
	if confirm && p.onPrompt != nil {
		name := strings.TrimSpace(p.promptEd.Text())
		if name == "" && !p.promptEmpty {
			confirm = false
		} else if err := p.onPrompt(name); err != nil {
			if errors.Is(err, cliphist.ErrTabExists) {
				err = errors.New(i18n.Current().ClipTabExists)
			}
			p.statusErr = fmt.Sprintf(i18n.Current().OpFailed, err.Error())
			p.ws.invalidate()
			return
		}
	}
	p.onPrompt = nil
	p.statusErr = ""
	p.promptEd.Focus(p.ws.win, false, true)
	p.ws.search.Focus(p.ws.win, true, theme.Current().ReducedMotion)
	p.ws.invalidate()
}

// editNote asks for the note of item it; an empty answer removes the note.
func (p *clipPage) editNote(it cliphist.Summary) {
	if p.ws.opts.ClipStore == nil {
		return
	}
	id := it.ID
	p.askText(i18n.Tr("备注"), it.Note, i18n.Tr("写一句备注，搜索时也能找到；留空则删除"), true, func(note string) error {
		ctx, cancel := storeCtx()
		defer cancel()
		if err := p.ws.opts.ClipStore.SetNote(ctx, id, note); err != nil {
			return err
		}
		p.reload(id)
		return nil
	})
}

func (p *clipPage) addTab() {
	if p.onPrompt != nil {
		p.endPrompt(false)
		return
	}
	p.askName(i18n.Current().ClipNewTabLabel, "", func(name string) error {
		ctx, cancel := storeCtx()
		defer cancel()
		t, err := p.ws.opts.ClipStore.AddTab(ctx, name)
		if err != nil {
			return err
		}
		if err := p.loadTabs(t.ID); err != nil {
			return err
		}
		p.reload(0)
		return nil
	})
}

func (p *clipPage) renameTab(i int) {
	if i < 0 || i >= len(p.tabList) {
		return
	}
	t := p.tabList[i]
	p.askName(i18n.Current().ClipRenameTabLabel, t.Name, func(name string) error {
		ctx, cancel := storeCtx()
		defer cancel()
		if err := p.ws.opts.ClipStore.RenameTab(ctx, t.ID, name); err != nil {
			return err
		}
		return p.loadTabs(p.tabID())
	})
}

func (p *clipPage) deleteTab(i int) {
	if i < 0 || i >= len(p.tabList) || p.tabList[i].ID == cliphist.DefaultTab {
		return
	}
	t := p.tabList[i]
	ctx, cancel := storeCtx()
	cnt, err := p.ws.opts.ClipStore.Count(ctx, t.ID)
	cancel()
	if err == nil && cnt > 0 && p.ws != nil {
		tabID := t.ID
		p.ws.confirm.Open(i18n.Trf("删除标签「%s」？", t.Name), i18n.Trf("删除「%s」及其中 %d 条记录（包含置顶内容）？此操作不可撤销。", t.Name, cnt), i18n.Tr("删除"), i18n.Current().SettingsCancel,
			true,
			func() { p.deleteTabConfirmed(tabID) },
			theme.Current(),
		)
		p.ws.invalidate()
		return
	}
	p.deleteTabConfirmed(t.ID)
}

func (p *clipPage) deleteTabConfirmed(tabID int64) {
	ctx, cancel := storeCtx()
	err := p.ws.opts.ClipStore.DeleteTab(ctx, tabID)
	cancel()
	if err != nil {
		p.statusErr = fmt.Sprintf(i18n.Current().OpFailed, err.Error())
		p.ws.invalidate()
		return
	}
	_ = p.loadTabs(0)
	p.reload(0)
}

func (p *clipPage) openTabMenu(i int) {
	tr := i18n.Current()
	var items []widget.MenuItem
	items = append(items, widget.MenuItem{Text: tr.ClipTabNew, Icon: icons.Plus, OnClick: p.addTab})
	if i >= 0 && i < len(p.tabList) && p.tabList[i].ID != cliphist.DefaultTab {
		idx := i
		items = append(items,
			widget.MenuItem{Separator: true},
			widget.MenuItem{Text: tr.ClipTabRename, Icon: icons.Edit, OnClick: func() { p.renameTab(idx) }},
			widget.MenuItem{Text: tr.ClipTabDelete, Icon: icons.Trash, Danger: true, OnClick: func() { p.deleteTab(idx) }},
		)
	}
	p.menuOpen = true
	_ = widget.ShowPopupMenu(host.CursorPos(), items, func() {
		p.menuOpen = false
		if p.ws != nil && p.ws.win != nil && host.ForegroundWindow() != p.ws.win.HWND() {
			p.ws.onExternalBlur()
		}
	})
}

func (p *clipPage) openItemMenu(idx int) {
	if idx < 0 || idx >= len(p.items) {
		return
	}
	p.setSel(idx, true)
	it := p.items[idx]
	tr := i18n.Current()

	var items []widget.MenuItem
	items = append(items, widget.MenuItem{Text: stripMenuShortcut(tr.ClipMenuPaste), Shortcut: "Enter", Icon: icons.Clipboard, OnClick: func() { p.paste(false) }})
	if it.Rich || it.Kind == cliphist.Files {
		items = append(items, widget.MenuItem{Text: stripMenuShortcut(tr.ClipMenuPastePlain), Shortcut: "Shift+Enter", Icon: icons.Text, OnClick: func() { p.paste(true) }})
	}
	items = append(items, widget.MenuItem{Text: stripMenuShortcut(tr.ClipMenuCopy), Shortcut: "Ctrl+C", Icon: icons.Copy, OnClick: p.copySelected})
	if it.Kind == cliphist.Text {
		items = append(items,
			widget.MenuItem{Text: tr.ClipMenuTranslate, Shortcut: "Ctrl+T", Icon: icons.Translate, OnClick: func() { p.translateItem(it.ID, false) }},
			widget.MenuItem{Text: tr.ClipMenuOpenTranslate, Icon: icons.PanelLeft, OnClick: func() { p.translateItem(it.ID, true) }},
		)
	} else if p.isItemPreviewableImage(it) {
		itemID := it.ID
		items = append(items,
			widget.MenuItem{Text: i18n.Tr("提取并复制文字"), Icon: icons.OCR, OnClick: func() { p.extractAndCopyImageOCR(itemID) }},
			widget.MenuItem{Text: i18n.Tr("查看图片"), Icon: icons.Eye, OnClick: func() { p.openItemInViewer(itemID) }},
			widget.MenuItem{Text: i18n.Tr("在标注编辑器中编辑"), Icon: icons.ImageEditor, OnClick: func() { p.editItemInAnnotator(itemID) }},
			widget.MenuItem{Text: i18n.Tr("贴到屏幕"), Icon: icons.Pin, OnClick: func() { p.pinClipItem(itemID) }},
			widget.MenuItem{Text: i18n.Tr("发送到图片工作台"), Icon: icons.Stitch, OnClick: func() { p.sendItemToWorkbench(itemID) }},
			widget.MenuItem{Text: i18n.Tr("发送到 BBox 坐标工具"), Icon: icons.Crop, OnClick: func() { p.sendItemToBBox(itemID) }},
		)
	}
	items = append(items, widget.MenuItem{Separator: true})

	pinLabel := stripMenuShortcut(tr.ClipMenuPin)
	if it.Pinned {
		pinLabel = stripMenuShortcut(tr.ClipMenuUnpin)
	}
	items = append(items, widget.MenuItem{Text: pinLabel, Shortcut: "Ctrl+P", Icon: icons.Pin, Checked: it.Pinned, OnClick: func() { p.togglePinItem(it.ID, it.Pinned) }})

	if len(p.tabList) > 1 {
		var sub []widget.MenuItem
		for _, tb := range p.tabList {
			if tb.ID == p.tabID() {
				continue
			}
			tid := tb.ID
			name := tb.Name
			if tb.ID == cliphist.DefaultTab {
				name = tr.ClipDefaultTab
			}
			sub = append(sub, widget.MenuItem{Text: name, OnClick: func() { p.moveItem(it.ID, tid) }})
		}
		if len(sub) > 0 {
			items = append(items, widget.MenuItem{Text: tr.ClipMenuMoveTo, Submenu: sub})
		}
	}
	if it.Kind == cliphist.Text {
		items = append(items, widget.MenuItem{Text: stripMenuShortcut(tr.ClipMenuEdit), Shortcut: "F2", Icon: icons.Edit, OnClick: func() { p.startEdit(it.ID) }})
	}
	noteLabel := i18n.Tr("添加备注…")
	if it.Note != "" {
		noteLabel = i18n.Tr("编辑备注…")
	}
	items = append(items, widget.MenuItem{Text: noteLabel, Shortcut: "Shift+F2", Icon: icons.Note, OnClick: func() { p.editNote(it) }})
	items = append(items,
		widget.MenuItem{Separator: true},
		widget.MenuItem{Text: stripMenuShortcut(tr.ClipMenuDelete), Shortcut: "Del", Icon: icons.Trash, Danger: true, OnClick: func() { p.deleteItem(it.ID) }},
	)
	p.menuOpen = true
	_ = widget.ShowPopupMenu(host.CursorPos(), items, func() {
		p.menuOpen = false
		if p.ws != nil && p.ws.win != nil && host.ForegroundWindow() != p.ws.win.HWND() {
			p.ws.onExternalBlur()
		}
	})
}

func (p *clipPage) statusSummary() (hint, count string, isErr bool) {
	tr := i18n.Current()
	if p.statusErr != "" {
		return p.statusErr, "", true
	}
	if p.editing != 0 {
		hint = tr.ClipEditHint
	} else if p.onPrompt != nil {
		hint = tr.ClipPromptHint
	} else {
		hint = tr.ClipHint
	}
	if strings.TrimSpace(p.query) != "" {
		count = fmt.Sprintf(tr.ClipFoundCount, len(p.items))
	} else {
		count = fmt.Sprintf(tr.ClipTotalCount, len(p.items))
	}
	if p.hasMore {
		count += "+"
	}
	return hint, count, false
}

func (p *clipPage) layout(area gfx.Rect) {
	y := area.Y
	p.subBarR = gfx.Rect{X: area.X, Y: y, W: area.W, H: 32}
	p.tabs.Bounds = p.subBarR
	y += 36

	p.filterBarR = gfx.Rect{X: area.X, Y: y, W: area.W, H: 28}
	px := p.filterBarR.X
	const pillW float32 = 46
	const pillGap float32 = 4
	for i := range p.filterPillR {
		p.filterPillR[i] = gfx.Rect{X: px, Y: p.filterBarR.Y + 2, W: pillW, H: 24}
		px += pillW + pillGap
	}
	px += 12 // room for the hairline before the scope chip
	const allTabsW float32 = 66
	p.allTabsR = gfx.Rect{X: px, Y: p.filterBarR.Y + 2, W: allTabsW, H: 24}
	px += allTabsW + 8

	const expW float32 = 72
	p.exportBt.Bounds = gfx.Rect{X: p.filterBarR.Right() - expW, Y: p.filterBarR.Y + 1, W: expW, H: 26}
	ddW := min(float32(146), max(float32(84), p.exportBt.Bounds.X-px-6))
	p.sourceDD.Bounds = gfx.Rect{X: p.exportBt.Bounds.X - 6 - ddW, Y: p.filterBarR.Y + 1, W: ddW, H: 26}
	y += 34

	if p.onPrompt != nil {
		p.promptR = gfx.Rect{X: area.X, Y: y, W: area.W, H: 36}
		p.promptCancelBt.Bounds = gfx.Rect{X: p.promptR.Right() - 32, Y: p.promptR.Y + 4, W: 28, H: 28}
		p.promptOkBt.Bounds = gfx.Rect{X: p.promptCancelBt.Bounds.X - 60, Y: p.promptR.Y + 4, W: 56, H: 28}
		p.promptEd.SetBounds(gfx.Rect{X: p.promptR.X + 90, Y: p.promptR.Y + 3, W: max(80, p.promptOkBt.Bounds.X-p.promptR.X-98), H: 30})
		y += 42
	} else {
		p.promptR = gfx.Rect{}
		p.promptEd.SetBounds(gfx.Rect{})
		p.promptOkBt.Bounds, p.promptCancelBt.Bounds = gfx.Rect{}, gfx.Rect{}
	}

	bodyH := max(120, area.Bottom()-y)
	showPreview := area.W >= 540
	if !showPreview {
		p.listCard = gfx.Rect{X: area.X, Y: y, W: area.W, H: bodyH}
		p.prevCard = gfx.Rect{}
		p.trBoxR = gfx.Rect{}
		p.prevFoot = gfx.Rect{}
		p.previewEd.SetBounds(gfx.Rect{})
		p.trResultEd.SetBounds(gfx.Rect{})
		p.translateBt.Bounds, p.copyTrBt.Bounds, p.openTrBt.Bounds, p.closeTrBt.Bounds = gfx.Rect{}, gfx.Rect{}, gfx.Rect{}, gfx.Rect{}
	} else {
		leftW := max(260, (area.W-12)*0.52)
		p.listCard = gfx.Rect{X: area.X, Y: y, W: leftW, H: bodyH}
		rx := area.X + leftW + 12
		rw := max(220, area.Right()-rx)
		p.prevCard = gfx.Rect{X: rx, Y: y, W: rw, H: bodyH}
		if sel, ok := p.selected(); ok && p.editing == 0 {
			const hdrGap float32 = 4
			hx := p.prevCard.Right() - 10
			placeHdrBtn := func(bt *widget.Button) {
				bw := uiLinkBtnWidth(bt)
				bt.Bounds = gfx.Rect{X: hx - bw, Y: p.prevCard.Y + 7, W: bw, H: 25}
				hx = bt.Bounds.X - hdrGap
			}

			placeHdrBtn(&p.copyBt)
			if sel.Kind == cliphist.Text {
				placeHdrBtn(&p.translateBt)
				placeHdrBtn(&p.editBt)
				p.viewImgBt.Bounds = gfx.Rect{}
			} else {
				p.translateBt.Bounds = gfx.Rect{}
				p.editBt.Bounds = gfx.Rect{}
				if p.isItemPreviewableImage(sel) {
					placeHdrBtn(&p.viewImgBt)
				} else {
					p.viewImgBt.Bounds = gfx.Rect{}
				}
			}
			if sel.Pinned {
				p.pinItemBt.Icon = icons.PinFilled
				p.pinItemBt.Text = i18n.Tr("已置顶")
				p.pinItemBt.Tooltip = i18n.Tr("已置顶：不会被条数上限或自动清空删除 (Ctrl+P 取消)")
				p.pinItemBt.Active = true
			} else {
				p.pinItemBt.Icon = icons.Pin
				p.pinItemBt.Text = i18n.Tr("置顶")
				p.pinItemBt.Tooltip = i18n.Tr("置顶后将保留在顶部，不会被条数上限或自动清空删除 (Ctrl+P)")
				p.pinItemBt.Active = false
			}
			placeHdrBtn(&p.pinItemBt)
		} else {
			p.copyBt.Bounds = gfx.Rect{}
			p.translateBt.Bounds = gfx.Rect{}
			p.editBt.Bounds = gfx.Rect{}
			p.viewImgBt.Bounds = gfx.Rect{}
			p.pinItemBt.Bounds = gfx.Rect{}
		}
		p.prevFoot = gfx.Rect{X: p.prevCard.X + 12, Y: p.prevCard.Bottom() - 42, W: p.prevCard.W - 24, H: 32}
		bodyTop := p.prevCard.Y + 38
		availH := max(60, p.prevCard.H-94)
		if p.trOpen && p.editing == 0 {
			srcH := max(52, (availH-10)*0.44)
			p.previewEd.SetBounds(gfx.Rect{
				X: p.prevCard.X + 12,
				Y: bodyTop,
				W: max(40, p.prevCard.W-14),
				H: srcH,
			})
			trY := bodyTop + srcH + 8
			trH := max(84, p.prevCard.Bottom()-56-trY)
			p.trBoxR = gfx.Rect{X: p.prevCard.X + 10, Y: trY, W: max(80, p.prevCard.W-20), H: trH}
			p.closeTrBt.Bounds = gfx.Rect{X: p.trBoxR.Right() - 28, Y: p.trBoxR.Y + 5, W: 22, H: 22}
			p.openTrBt.Bounds = gfx.Rect{X: p.closeTrBt.Bounds.X - 26, Y: p.trBoxR.Y + 5, W: 22, H: 22}
			wCopyTr := uiLinkBtnWidth(&p.copyTrBt)
			p.copyTrBt.Bounds = gfx.Rect{X: p.openTrBt.Bounds.X - 4 - wCopyTr, Y: p.trBoxR.Y + 4, W: wCopyTr, H: 24}
			p.trResultEd.SetBounds(gfx.Rect{
				X: p.trBoxR.X + 10,
				Y: p.trBoxR.Y + 32,
				W: max(40, p.trBoxR.W-12),
				H: max(32, p.trBoxR.H-38),
			})
		} else {
			p.trBoxR = gfx.Rect{}
			p.copyTrBt.Bounds, p.openTrBt.Bounds, p.closeTrBt.Bounds = gfx.Rect{}, gfx.Rect{}, gfx.Rect{}
			p.trResultEd.SetBounds(gfx.Rect{})
			p.previewEd.SetBounds(gfx.Rect{
				X: p.prevCard.X + 12,
				Y: bodyTop,
				W: max(40, p.prevCard.W-14),
				H: availH,
			})
		}
		if p.editing != 0 {
			p.cancelEdBt.Bounds = gfx.Rect{X: p.prevFoot.Right() - 80, Y: p.prevFoot.Y, W: 80, H: 30}
			p.saveEdBt.Bounds = gfx.Rect{X: p.cancelEdBt.Bounds.X - 86, Y: p.prevFoot.Y, W: 80, H: 30}
			p.pasteBt.Bounds, p.pastePlainBt.Bounds, p.noteBt.Bounds = gfx.Rect{}, gfx.Rect{}, gfx.Rect{}
		} else {
			p.saveEdBt.Bounds, p.cancelEdBt.Bounds = gfx.Rect{}, gfx.Rect{}
			x := p.prevFoot.Right()
			x -= 76
			p.pasteBt.Bounds = gfx.Rect{X: x, Y: p.prevFoot.Y, W: 76, H: 30}
			sel, ok := p.selected()
			if ok && (sel.Rich || sel.Kind == cliphist.Files) {
				x -= 114
				p.pastePlainBt.Bounds = gfx.Rect{X: x, Y: p.prevFoot.Y, W: 108, H: 30}
			} else {
				p.pastePlainBt.Bounds = gfx.Rect{}
			}
			p.noteBt.Bounds = gfx.Rect{}
			if ok {
				p.noteBt.Text = sel.Note
				if sel.Note == "" {
					p.noteBt.Text = i18n.Tr("添加备注")
				}
				p.noteBt.Tooltip = i18n.Tr("备注 (Shift+F2)，搜索时也会匹配")
				// Keep at least a little room for the item's time and source on the left;
				// when the footer is too narrow for the text, the button shrinks to its icon
				// and its tooltip carries the note.
				room := x - 6 - p.prevFoot.X - 90
				if nw := min(uiLinkBtnWidth(&p.noteBt)+8, 240, room); nw >= 72 {
					x -= nw + 6
					p.noteBt.Bounds = gfx.Rect{X: x, Y: p.prevFoot.Y, W: nw, H: 30}
				} else if room >= 32 {
					if sel.Note != "" {
						p.noteBt.Tooltip = sel.Note
					}
					p.noteBt.Text = ""
					x -= 32 + 6
					p.noteBt.Bounds = gfx.Rect{X: x, Y: p.prevFoot.Y, W: 32, H: 30}
				}
			}
		}
	}

	p.listView = p.listCard.Inset(1, 1)
	if len(p.rowTop) > 0 {
		p.scroller.SetBounds(p.rowTop[len(p.rowTop)-1], p.listView.H)
	}
}

func (p *clipPage) handleEvent(ev host.Event, th *theme.Theme) (consumed, dirty bool) {
	win := p.ws.win
	now := time.Now()

	if p.onPrompt != nil {
		for _, bt := range []*widget.Button{&p.promptOkBt, &p.promptCancelBt} {
			c, d := bt.HandleEvent(win, ev, th)
			p.ws.buttonTip(bt, ev, now)
			if c {
				return true, true
			} else if d {
				dirty = true
			}
		}
		if c, d := p.promptEd.HandleEvent(win, ev, th); c {
			return true, d || dirty
		}
		if ev.Kind == host.EventKeyDown && ev.VK == 0x1B {
			p.endPrompt(false)
			return true, true
		}
		if ev.Kind == host.EventMouseDown && !p.promptR.Contains(ev.X, ev.Y) && !p.subBarR.Contains(ev.X, ev.Y) {
			p.endPrompt(false)
			dirty = true
		}
	}

	if p.editing != 0 {
		if ev.Kind == host.EventKeyDown {
			if ev.VK == 0x1B {
				p.endEdit(false)
				return true, true
			}
			if (ev.VK == 0x0D || ev.VK == 'S') && ev.Mods.Ctrl {
				p.endEdit(true)
				return true, true
			}
		}
		for _, bt := range []*widget.Button{&p.saveEdBt, &p.cancelEdBt} {
			if c, d := bt.HandleEvent(win, ev, th); c || d {
				if c {
					return true, true
				}
				dirty = true
			}
		}
		if c, d := p.previewEd.HandleEvent(win, ev, th); c || d {
			return c, d || dirty
		}
	}

	// Keyboard shortcuts when not editing
	if ev.Kind == host.EventKeyDown && p.editing == 0 {
		switch {
		case ev.VK == 0x26 && !p.previewEd.Focused(): // Up
			p.setSel(p.sel-1, true)
			return true, true
		case ev.VK == 0x28 && !p.previewEd.Focused(): // Down
			p.setSel(p.sel+1, true)
			return true, true
		case ev.VK == 0x21 && !p.previewEd.Focused(): // PageUp
			p.movePage(-1)
			return true, true
		case ev.VK == 0x22 && !p.previewEd.Focused(): // PageDown
			p.movePage(1)
			return true, true
		case ev.VK == 0x0D && !p.previewEd.Focused(): // Enter / Shift+Enter
			p.paste(ev.Mods.Shift)
			return true, true
		case ev.VK == 0x09 && ev.Mods.Ctrl: // Ctrl+Tab switches clip tabs
			if len(p.tabList) > 1 {
				step := 1
				if ev.Mods.Shift {
					step = -1
				}
				p.switchTab((p.tabIdx + step + len(p.tabList)) % len(p.tabList))
			}
			return true, true
		case ev.VK == 0x43 && ev.Mods.Ctrl && !p.ws.search.HasSelection() && !p.previewEd.HasSelection():
			p.copySelected()
			return true, true
		case ev.VK == 0x54 && ev.Mods.Ctrl: // Ctrl+T translates selected text item
			if sel, ok := p.selected(); ok && sel.Kind == cliphist.Text {
				p.translateItem(sel.ID, ev.Mods.Shift)
			}
			return true, true
		case ev.VK == 0x50 && ev.Mods.Ctrl:
			if sel, ok := p.selected(); ok {
				p.togglePinItem(sel.ID, sel.Pinned)
			}
			return true, true
		case ev.VK == 0x71 && ev.Mods.Shift && !ev.Mods.Ctrl: // Shift+F2: the item's note
			if sel, ok := p.selected(); ok {
				p.editNote(sel)
			}
			return true, true
		case (ev.VK == 0x45 && ev.Mods.Ctrl) || ev.VK == 0x71: // Ctrl+E or F2
			if sel, ok := p.selected(); ok && sel.Kind == cliphist.Text {
				p.startEdit(sel.ID)
			}
			return true, true
		case ev.VK == 0x2E && !p.ws.search.HasSelection() && p.ws.search.Text() == "" && !p.previewEd.Focused():
			if sel, ok := p.selected(); ok {
				p.deleteItem(sel.ID)
			}
			return true, true
		}
	}

	if c, d := p.tabs.HandleEvent(win, ev, th); c {
		if tip, r, ok := p.tabs.HoveredTip(); ok && ev.Kind == host.EventMouseMove {
			p.ws.tooltip.SetTarget(tip, r, now)
		}
		return true, d
	} else if d {
		dirty = true
	}
	if p.sourceDD != nil {
		if c, d := p.sourceDD.HandleEvent(win, ev, th); c {
			return true, true
		} else if d {
			dirty = true
		}
	}
	c, d := p.exportBt.HandleEvent(win, ev, th)
	p.ws.buttonTip(&p.exportBt, ev, now)
	if c {
		return true, true
	} else if d {
		dirty = true
	}
	if ev.Kind == host.EventMouseMove {
		hf := -1
		for i, r := range p.filterPillR {
			if r.Contains(ev.X, ev.Y) {
				hf = i
				win.SetCursor(host.CursorHand)
				break
			}
		}
		hat := p.allTabsR.Contains(ev.X, ev.Y)
		if hat {
			win.SetCursor(host.CursorHand)
		}
		if hf != p.hotFilter || hat != p.hotAllTabs {
			p.hotFilter = hf
			p.hotAllTabs = hat
			dirty = true
		}
	} else if ev.Kind == host.EventMouseLeave && (p.hotFilter != -1 || p.hotAllTabs) {
		p.hotFilter = -1
		p.hotAllTabs = false
		dirty = true
	} else if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft {
		for i, r := range p.filterPillR {
			if r.Contains(ev.X, ev.Y) {
				if p.filterMode != i {
					p.filterMode = i
					p.reload(0)
				}
				return true, true
			}
		}
		if p.allTabsR.Contains(ev.X, ev.Y) {
			p.allTabs = !p.allTabs
			p.reload(0)
			return true, true
		}
	}

	for _, bt := range []*widget.Button{&p.copyBt, &p.translateBt, &p.copyTrBt, &p.openTrBt, &p.closeTrBt, &p.pasteBt, &p.pastePlainBt, &p.noteBt, &p.editBt, &p.viewImgBt, &p.pinItemBt} {
		c, d := bt.HandleEvent(win, ev, th)
		p.ws.buttonTip(bt, ev, now)
		if c {
			return true, true
		} else if d {
			dirty = true
		}
	}

	if !p.prevCard.Empty() && !p.detailImgR.Empty() {
		if ev.Kind == host.EventMouseMove {
			hotImg := p.detailImgR.Contains(ev.X, ev.Y)
			if hotImg {
				win.SetCursor(host.CursorHand)
			}
			if hotImg != p.detailImgHot {
				p.detailImgHot = hotImg
				dirty = true
			}
		} else if ev.Kind == host.EventMouseLeave && p.detailImgHot {
			p.detailImgHot = false
			dirty = true
		} else if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft && p.detailImgR.Contains(ev.X, ev.Y) {
			p.dragArmed = true
			p.dragDetail = true
			p.dragRow = p.sel
			p.dragStartX, p.dragStartY = ev.X, ev.Y
			win.SetCapture()
			return true, false
		}
	}

	if !p.prevCard.Empty() && p.detailItem != nil && !p.isDetailPreviewImage() {
		if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft {
			if !p.previewEd.Bounds().Contains(ev.X, ev.Y) {
				p.previewEd.Focus(win, false, th.ReducedMotion)
			}
			if !p.trResultEd.Bounds().Contains(ev.X, ev.Y) {
				p.trResultEd.Focus(win, false, th.ReducedMotion)
			}
		}
		if c, d := p.previewEd.HandleEvent(win, ev, th); c {
			return true, true
		} else if d {
			dirty = true
		}
		if p.trOpen {
			if c, d := p.trResultEd.HandleEvent(win, ev, th); c {
				return true, true
			} else if d {
				dirty = true
			}
		}
	}

	var ptrKind uint8
	switch ev.Kind {
	case host.EventMouseMove:
		ptrKind = 1
	case host.EventMouseLeave:
		ptrKind = 2
	case host.EventMouseDown:
		ptrKind = 3
	case host.EventMouseUp:
		ptrKind = 4
	}
	if ptrKind != 0 {
		cBar, dBar := p.scroller.HandlePointer(ptrKind, ev.Button == host.ButtonLeft, ev.X, ev.Y, p.listView, now, th.ReducedMotion, func(capOn bool) {
			if win != nil {
				if capOn {
					win.SetCapture()
				} else {
					win.ReleaseCapture()
				}
			}
		})
		if dBar {
			dirty = true
		}
		if cBar {
			if win != nil {
				win.SetCursor(host.CursorArrow)
			}
			return true, true
		}
	}

	if p.dragArmed {
		switch ev.Kind {
		case host.EventMouseMove:
			if math.Hypot(float64(ev.X-p.dragStartX), float64(ev.Y-p.dragStartY)) >= 6 {
				row := p.dragRow
				p.dragArmed = false
				p.dragDetail = false
				win.ReleaseCapture()
				p.startClipRowOLEDrag(row)
				return true, false
			}
			return true, false
		case host.EventMouseUp:
			wasDetail := p.dragDetail
			p.dragArmed = false
			p.dragDetail = false
			win.ReleaseCapture()
			if wasDetail && p.detailImgR.Contains(ev.X, ev.Y) {
				p.openSelectedInViewer()
				return true, true
			}
			return true, false
		}
	}

	switch ev.Kind {
	case host.EventMouseWheel:
		if !ev.Horizontal && p.listView.Contains(ev.X, ev.Y) {
			p.scroller.OnWheel(ev.WheelDelta, host.WheelScrollLines(), now, th.ReducedMotion)
			return true, true
		}
	case host.EventMouseMove:
		row := p.rowAt(ev.Y)
		act := 0
		if row >= 0 {
			win.SetCursor(host.CursorHand)
			it := p.items[row]
			pinR, trR, editR, delR := p.rowActionRects(it, p.rowRectInView(row))
			switch {
			case pinR.Contains(ev.X, ev.Y):
				act = 1
			case !trR.Empty() && trR.Contains(ev.X, ev.Y):
				act = 2
			case !editR.Empty() && editR.Contains(ev.X, ev.Y):
				act = 3
			case delR.Contains(ev.X, ev.Y):
				act = 4
			}
			if act != 0 {
				tip, key, r := p.rowActionTip(it, act, pinR, trR, editR, delR)
				p.ws.tooltip.SetTargetWithShortcut(tip, key, r, now)
			}
		}
		if row != p.hot || act != p.hotAct {
			p.hot, p.hotAct = row, act
			dirty = true
		}
	case host.EventMouseLeave:
		if p.hot != -1 || p.hotAct != 0 {
			p.hot, p.hotAct = -1, 0
			dirty = true
		}
		if p.scroller.SetBarHovered(false, now, th.ReducedMotion) {
			dirty = true
		}
	case host.EventMouseDown:
		if p.listView.Contains(ev.X, ev.Y) {
			row := p.rowAt(ev.Y)
			if ev.Button == host.ButtonRight && row >= 0 {
				p.openItemMenu(row)
				return true, false
			}
			if ev.Button == host.ButtonLeft && row >= 0 {
				it := p.items[row]
				pinR, trR, editR, delR := p.rowActionRects(it, p.rowRectInView(row))
				switch {
				case pinR.Contains(ev.X, ev.Y):
					p.togglePinItem(it.ID, it.Pinned)
					return true, true
				case !trR.Empty() && trR.Contains(ev.X, ev.Y):
					p.setSel(row, false)
					p.translateItem(it.ID, false)
					return true, true
				case !editR.Empty() && editR.Contains(ev.X, ev.Y):
					p.startEdit(it.ID)
					return true, true
				case delR.Contains(ev.X, ev.Y):
					p.deleteItem(it.ID)
					return true, true
				}
				p.setSel(row, true)
				p.previewEd.Focus(win, false, th.ReducedMotion)
				p.ws.search.Focus(win, true, th.ReducedMotion)
				if it.Kind == cliphist.Image || it.Kind == cliphist.Files {
					p.dragArmed = true
					p.dragDetail = false
					p.dragRow = row
					p.dragStartX, p.dragStartY = ev.X, ev.Y
					win.SetCapture()
				}
				return true, true
			}
		}
	case host.EventMouseDoubleClick:
		if ev.Button == host.ButtonLeft && p.listView.Contains(ev.X, ev.Y) {
			if row := p.rowAt(ev.Y); row >= 0 {
				p.sel = row
				p.paste(ev.Mods.Shift)
				return true, true
			}
		}
	}
	return false, dirty
}

func (p *clipPage) movePage(dir int) {
	if len(p.items) == 0 {
		return
	}
	if p.sel < 0 {
		p.setSel(0, true)
		return
	}
	y := p.rowTop[p.sel] + float32(dir)*p.listView.H
	i := sort.Search(len(p.items), func(i int) bool { return p.rowTop[i+1] > y })
	p.setSel(min(max(i, 0), len(p.items)-1), true)
}

func (p *clipPage) draw(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	pal := th.Palette
	tr := i18n.Current()
	keep := false

	if p.tabs.Draw(c, th, now) {
		keep = true
	}

	// Compact type filter pills + source-app dropdown + export button
	filterLabels := [5]string{i18n.Tr("全部"), i18n.Tr("文本"), i18n.Tr("图片"), i18n.Tr("文件"), i18n.Tr("链接")}
	for i, lbl := range filterLabels {
		r := p.filterPillR[i]
		if r.Empty() {
			continue
		}
		widget.DrawChip(c, th, r, lbl, i == p.filterMode, i == p.hotFilter, 12)
	}
	if !p.allTabsR.Empty() {
		// "Search every tab" widens the scope instead of filtering the type, so a hairline
		// sets it apart from the type chips.
		dx := p.allTabsR.X - 6
		c.Line(dx, p.allTabsR.Y+5, dx, p.allTabsR.Bottom()-5, pal.StrokeStrong, 1, false)
		widget.DrawChip(c, th, p.allTabsR, i18n.Tr("所有标签"), p.allTabs, p.hotAllTabs, 12)
	}
	if p.sourceDD != nil && p.sourceDD.Draw(c, th, now) {
		keep = true
	}
	if p.exportBt.Draw(c, th, now) {
		keep = true
	}

	if p.onPrompt != nil && !p.promptR.Empty() {
		c.DrawFluentSurface(p.promptR, 6, pal.LayerStrong, pal.Stroke, pal.Bevel, th.Dark)
		c.DrawText(p.promptLabel, gfx.Rect{X: p.promptR.X + 10, Y: p.promptR.Y, W: 78, H: p.promptR.H}, gfx.TextStyle{
			Family: th.FontSans, Size: 12.5, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter,
		}, pal.Ink)
		if p.promptEd.Draw(c, th, now) {
			keep = true
		}
		if p.promptOkBt.Draw(c, th, now) {
			keep = true
		}
		if p.promptCancelBt.Draw(c, th, now) {
			keep = true
		}
	}

	// Left virtualized list card
	c.DrawFluentSurface(p.listCard, theme.RadiusCard, pal.Layer, pal.Stroke, gfx.Color{}, th.Dark)
	scrollY, sa := p.scroller.Update(now)
	selY, sya := p.selBarY.Sample(now)
	selH, sha := p.selBarH.Sample(now)
	if sa || sya || sha {
		keep = true
	}

	if len(p.items) == 0 {
		icon, title, hint := icons.Clipboard, tr.ClipEmptyDefault, i18n.Tr("复制的文本、图片和文件会出现在这里")
		switch {
		case strings.TrimSpace(p.query) != "":
			icon, title, hint = icons.Search, tr.ClipEmptySearch, i18n.Tr("换个关键词试试")
			if !p.allTabs {
				hint = i18n.Tr("换个关键词，或改为搜索「所有标签」")
			}
		case !p.ws.opts.ClipRecording:
			icon, title, hint = icons.Pause, i18n.Tr("剪贴板记录已关闭"), i18n.Tr("在「设置 › 常规」中开启后，复制的内容会出现在这里")
		case p.tabID() != cliphist.DefaultTab:
			title, hint = tr.ClipEmptyTab, i18n.Trf("右键条目，选择「%s」即可放进这个标签", tr.ClipMenuMoveTo)
		}
		drawEmptyState(c, th, p.listView, icon, title, hint)
	} else {
		c.PushClip(p.listView)
		first := sort.Search(len(p.items), func(i int) bool { return p.rowTop[i+1] > scrollY })
		viewBot := scrollY + p.listView.H
		if p.hasMore && !p.loadingMore && len(p.rowTop) > 0 && viewBot >= p.rowTop[len(p.rowTop)-1]-360 {
			p.loadMore()
		}
		for i := first; i < len(p.items) && p.rowTop[i] < viewBot; i++ {
			p.drawRow(c, th, i, p.rowRectInView(i), now)
		}
		if p.sel >= 0 && p.sel < len(p.items) {
			if !p.selBarInit {
				p.updateSelIndicator(false)
				selY, selH = p.selBarY.Value(), p.selBarH.Value()
			}
			iy := p.listView.Y + selY - scrollY
			if iy+selH > p.listView.Y && iy < p.listView.Bottom() {
				c.FillRoundedRect(gfx.Rect{X: p.listView.X + 6, Y: iy, W: theme.IndicatorThick, H: selH}, 1.5, pal.Accent)
			}
		}
		if thumb, ok := p.scroller.ThumbRect(p.listView); ok {
			op, _ := p.scroller.BarState()
			col := pal.ScrollThumb
			if thumb.W > 5 {
				col = pal.ScrollThumbHover
			}
			c.FillRoundedRect(thumb, thumb.W*0.5, col.MulAlpha(op))
		}
		c.PopClip()
	}

	// Right live preview & inline edit card
	if !p.prevCard.Empty() {
		c.DrawFluentSurface(p.prevCard, theme.RadiusCard, pal.LayerStrong, pal.Stroke, pal.Bevel, th.Dark)
		sel, hasSel := p.selected()
		if !hasSel {
			c.DrawText(tr.WorkspaceSelectPrompt, p.prevCard.Inset(24, 0), gfx.TextStyle{
				Family: th.FontSans, Size: 13, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter, Wrap: true,
			}, pal.Ink3)
		} else {
			heading := tr.WorkspacePreview
			if p.editing != 0 {
				heading = tr.WorkspaceEdit
			}
			hdrMaxW := float32(140)
			if p.editing == 0 && !p.pinItemBt.Bounds.Empty() {
				hdrMaxW = max(36, p.pinItemBt.Bounds.X-(p.prevCard.X+18))
			}
			c.DrawText(heading, gfx.Rect{X: p.prevCard.X + 14, Y: p.prevCard.Y + 8, W: hdrMaxW, H: 22}, gfx.TextStyle{
				Family: th.FontSans, Size: 12, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter, Ellipsis: true,
			}, pal.Ink2)
			if p.editing == 0 {
				for _, bt := range []*widget.Button{&p.pinItemBt, &p.viewImgBt, &p.editBt, &p.translateBt, &p.copyBt} {
					if !bt.Bounds.Empty() && bt.Draw(c, th, now) {
						keep = true
					}
				}
			}

			if p.isItemPreviewableImage(sel) {
				if len(p.detailFrames) > 1 && p.ws != nil && !p.ws.disposed && p.ws.page == PageClipboard && p.ws.win != nil && p.ws.win.ActuallyVisible() && !p.ws.win.Minimized() {
					curEpoch := host.Device().Epoch()
					if p.detailLastTick.IsZero() {
						p.detailLastTick = now
					}
					delay := 100 * time.Millisecond
					if p.detailFrameIdx < len(p.detailDelays) && p.detailDelays[p.detailFrameIdx] > 0 {
						delay = p.detailDelays[p.detailFrameIdx]
					}
					needUpload := p.detailBmp == nil || p.detailEpoch != curEpoch
					if now.Sub(p.detailLastTick) >= delay {
						p.detailFrameIdx = (p.detailFrameIdx + 1) % len(p.detailFrames)
						p.detailLastTick = now
						needUpload = true
						if p.detailFrameIdx < len(p.detailDelays) && p.detailDelays[p.detailFrameIdx] > 0 {
							delay = p.detailDelays[p.detailFrameIdx]
						}
					}
					if needUpload && p.ws.win.Surface() != nil {
						if p.detailEpoch != curEpoch {
							com.Release(&p.detailBmp)
						}
						frm := p.detailFrames[p.detailFrameIdx]
						_ = p.ws.win.Surface().UpdateBitmapFromNRGBA(&p.detailBmp, frm.Bounds().Dx(), frm.Bounds().Dy(), frm.Stride, frm.Pix)
						p.detailEpoch = curEpoch
						p.detailW, p.detailH = frm.Bounds().Dx(), frm.Bounds().Dy()
					}
					rem := delay - now.Sub(p.detailLastTick)
					if rem < 10*time.Millisecond {
						rem = 10 * time.Millisecond
					}
					p.scheduleDetailAnimWake(rem)
				} else {
					p.stopDetailAnim()
				}

				if p.detailNeedsRedecode && p.detailBmp == nil && len(p.detailFrames) == 0 && p.detailItem != nil && p.detailID == sel.ID {
					p.detailNeedsRedecode = false
					p.decodeDetailImageAsync(sel.ID, *p.detailItem)
				}
				area := gfx.Rect{X: p.prevCard.X + 14, Y: p.prevCard.Y + 40, W: p.prevCard.W - 28, H: max(40, p.prevCard.H-100)}
				if p.detailBmp != nil && p.detailEpoch == host.Device().Epoch() {
					sc := min(area.W/float32(max(p.detailW, 1)), area.H/float32(max(p.detailH, 1)), 1)
					dw, dh := float32(p.detailW)*sc, float32(p.detailH)*sc
					dst := gfx.Rect{X: area.X + (area.W-dw)*0.5, Y: area.Y + (area.H-dh)*0.5, W: dw, H: dh}
					p.detailImgR = dst
					c.DrawBitmapRounded(p.detailBmp, dst, 6, 1)
					borderCol := pal.StrokeStrong
					if p.detailImgHot {
						borderCol = pal.Accent
					}
					c.StrokeRoundedRect(dst, 6, borderCol, 1)
					badgeText := i18n.Tr("点击看大图")
					badgeW := float32(88)
					if len(p.detailFrames) > 1 {
						badgeText = i18n.Trf("GIF %d帧 · 看图", len(p.detailFrames))
						badgeW = 114
					}
					if dst.W >= badgeW+12 && dst.H >= 36 {
						badge := gfx.Rect{X: dst.Right() - badgeW - 8, Y: dst.Bottom() - 28, W: badgeW, H: 22}
						bgAlpha := float32(0.62)
						if p.detailImgHot {
							bgAlpha = 0.85
						}
						c.FillRoundedRect(badge, 5, gfx.RGBA(18, 20, 24, bgAlpha))
						icons.Draw(c, icons.Eye, gfx.Rect{X: badge.X + 7, Y: badge.Y + 4, W: 14, H: 14}, gfx.RGBA(255, 255, 255, 0.95))
						c.DrawText(badgeText, gfx.Rect{X: badge.X + 24, Y: badge.Y, W: badge.W - 28, H: badge.H}, gfx.TextStyle{
							Family: th.FontSans, Size: 10.5, VAlign: gfx.VAlignCenter,
						}, gfx.RGBA(255, 255, 255, 0.95))
					}
				} else {
					p.detailImgR = area
					c.FillRoundedRect(area, 6, pal.Hover)
					icons.Draw(c, icons.Image, area.Inset((area.W-28)*0.5, (area.H-28)*0.5), pal.Ink3)
				}
			} else {
				p.stopDetailAnim()
				p.detailImgR = gfx.Rect{}
				if p.previewEd.Draw(c, th, now) {
					keep = true
				}
				if p.trOpen && p.editing == 0 && !p.trBoxR.Empty() {
					trStroke := pal.Stroke
					if p.trErr {
						trStroke = pal.Danger.WithAlpha(0.5)
					}
					c.DrawFluentSurface(p.trBoxR, 6, pal.Layer, trStroke, pal.Bevel, th.Dark)
					if p.trLoading && !th.ReducedMotion {
						keep = true
						phase := float32(math.Mod(now.Sub(p.trShimmer).Seconds()*1.3, 1.0))
						c.PushRoundedClip(p.trBoxR, 6)
						barW := p.trBoxR.W * 0.34
						bx := p.trBoxR.X - barW + (p.trBoxR.W+barW)*phase
						c.FillRoundedRect(gfx.Rect{X: bx, Y: p.trBoxR.Y, W: barW, H: 2.5}, 1.25, pal.Accent)
						c.PopRoundedClip()
					}
					dirCol := pal.Ink2
					if p.trErr {
						dirCol = pal.Danger
					}
					c.DrawText(p.trDir, gfx.Rect{
						X: p.trBoxR.X + 10, Y: p.trBoxR.Y + 4,
						W: max(40, p.copyTrBt.Bounds.X-(p.trBoxR.X+14)), H: 24,
					}, gfx.TextStyle{
						Family: th.FontSans, Size: 11.5, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter, Ellipsis: true,
					}, dirCol)
					if p.copyTrBt.Draw(c, th, now) {
						keep = true
					}
					if p.openTrBt.Draw(c, th, now) {
						keep = true
					}
					if p.closeTrBt.Draw(c, th, now) {
						keep = true
					}
					c.Line(p.trBoxR.X+8, p.trBoxR.Y+30, p.trBoxR.Right()-8, p.trBoxR.Y+30, pal.Stroke, 1, false)
					if p.trResultEd.Draw(c, th, now) {
						keep = true
					}
				}
			}

			// Divider + metadata + action buttons
			divY := p.prevCard.Bottom() - 50
			c.Line(p.prevCard.X+1, divY, p.prevCard.Right()-1, divY, pal.Stroke, 1, false)

			metaLeft := p.prevFoot.X
			metaRight := p.pasteBt.Bounds.X - 8
			if !p.pastePlainBt.Bounds.Empty() {
				metaRight = p.pastePlainBt.Bounds.X - 8
			}
			if !p.noteBt.Bounds.Empty() {
				metaRight = p.noteBt.Bounds.X - 8
			}
			if p.editing != 0 {
				metaRight = p.saveEdBt.Bounds.X - 8
			}
			if metaRight > metaLeft+20 {
				meta := ago(sel.Used, now)
				if sel.Source != "" {
					meta = sel.Source + " · " + meta
				} else if sel.Kind == cliphist.Image {
					meta = fmt.Sprintf("%d×%d · %s", sel.Width, sel.Height, meta)
				}
				if sel.IsImageSet() {
					meta = i18n.Trf("%d 张图片", sel.Count) + " · " + meta
				}
				if sel.Kind == cliphist.Image && strings.TrimSpace(sel.Preview) != "" {
					meta += i18n.Tr(" · OCR 已索引")
				}
				c.DrawText(meta, gfx.Rect{X: metaLeft, Y: p.prevFoot.Y, W: metaRight - metaLeft, H: 30}, gfx.TextStyle{
					Family: th.FontSans, Size: 11, VAlign: gfx.VAlignCenter, Ellipsis: true, Tabular: true,
				}, pal.Ink3)
			}

			if p.editing != 0 {
				if p.saveEdBt.Draw(c, th, now) {
					keep = true
				}
				if p.cancelEdBt.Draw(c, th, now) {
					keep = true
				}
			} else {
				for _, bt := range []*widget.Button{&p.noteBt, &p.pastePlainBt, &p.pasteBt} {
					if !bt.Bounds.Empty() && bt.Draw(c, th, now) {
						keep = true
					}
				}
			}
		}
	}
	return keep
}

func (p *clipPage) drawRow(c *gfx.Canvas, th *theme.Theme, i int, r gfx.Rect, now time.Time) {
	it := p.items[i]
	pal := th.Palette
	switch {
	case i == p.sel:
		c.FillRoundedRect(r, 6, pal.SelectedBg)
	case i == p.hot:
		c.FillRoundedRect(r, 6, pal.Hover)
	}

	rightLimit := r.Right() - 12
	if i == p.hot {
		pinR, trR, editR, delR := p.rowActionRects(it, r)
		rightLimit = pinR.X - 8
		drawQuick := func(br gfx.Rect, id icons.ID, active, hot, danger bool) {
			if hot {
				bg := pal.HoverStrong
				if danger {
					bg = pal.Danger.WithAlpha(0.16)
				}
				c.FillRoundedRect(br, 4, bg)
			}
			fg := pal.Ink2
			if active {
				fg = pal.Accent
			}
			if danger && hot {
				fg = pal.Danger
			}
			icons.Draw(c, id, br.Inset(5, 5), fg)
		}
		pinIc := icons.Pin
		if it.Pinned {
			pinIc = icons.PinFilled
		}
		drawQuick(pinR, pinIc, it.Pinned, p.hotAct == 1, false)
		if !trR.Empty() {
			drawQuick(trR, icons.Translate, false, p.hotAct == 2, false)
		}
		if !editR.Empty() {
			drawQuick(editR, icons.Edit, false, p.hotAct == 3, false)
		}
		drawQuick(delR, icons.Trash, false, p.hotAct == 4, true)
	} else {
		ts := ago(it.Used, now)
		tsSt := gfx.TextStyle{Family: th.FontSans, Size: 11, Align: gfx.AlignTrailing, VAlign: gfx.VAlignCenter, Tabular: true}
		tw, _ := c.Device().MeasureText(ts, tsSt, 130, 20)
		metaW := max(float32(76), tw+6)
		metaX := r.Right() - 12 - metaW
		rightLimit = metaX - 8
		if r.H < 48 {
			c.DrawText(ts, gfx.Rect{X: metaX, Y: r.Y, W: metaW, H: r.H}, tsSt, pal.Ink3)
			if it.Pinned {
				px := r.Right() - 12 - tw - 18
				icons.Draw(c, icons.PinFilled, gfx.Rect{X: px, Y: r.Y + (r.H-12)*0.5, W: 12, H: 12}, pal.Accent)
				rightLimit = min(rightLimit, px-8)
			}
		} else {
			c.DrawText(ts, gfx.Rect{X: metaX, Y: r.Y + 10, W: metaW, H: 16}, tsSt, pal.Ink3)
			if it.Pinned {
				icons.Draw(c, icons.PinFilled, gfx.Rect{X: r.Right() - 24, Y: r.Y + 30, W: 12, H: 12}, pal.Accent)
			}
		}
	}

	body := r // the row without its note line
	if it.Note != "" {
		body.H -= clipNoteH
	}
	contentX := r.X + 14
	contentW := max(1, rightLimit-contentX)
	var meta clipRowMeta
	if i >= 0 && i < len(p.rowMeta) {
		meta = p.rowMeta[i]
	} else {
		meta = makeClipRowMeta(it, i18n.Current())
	}

	switch {
	case it.Kind == cliphist.Image || it.IsImageSet():
		tw, tht := thumbSizeDIP(it)
		dst := gfx.Rect{X: contentX, Y: body.Y + (body.H-tht)*0.5, W: tw, H: tht}
		if bmp := p.ensureThumb(it); bmp != nil {
			c.DrawBitmapRounded(bmp, dst, 4, 1)
			c.StrokeRoundedRect(dst, 4, pal.Stroke, 1)
			if more := it.Count - cliphist.SetStripTiles; it.IsImageSet() && more > 0 {
				// The last tile says how many pictures the strip leaves out.
				last := gfx.Rect{X: dst.Right() - tht, Y: dst.Y, W: tht, H: tht}
				c.FillRoundedRect(last, 4, gfx.RGBA(0, 0, 0, 0.5))
				c.DrawText(fmt.Sprintf("+%d", more), last, gfx.TextStyle{
					Family: th.FontSans, Size: 14, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, Align: gfx.AlignCenter, VAlign: gfx.VAlignCenter,
				}, gfx.RGB(255, 255, 255))
			}
		} else {
			c.FillRoundedRect(dst, 4, pal.HoverStrong)
			icons.Draw(c, icons.Image, dst.Inset((tw-18)*0.5, (tht-18)*0.5), pal.Ink3)
		}
		lx := dst.Right() + 12
		lw := max(1, rightLimit-lx)
		if meta.imgOCR != "" {
			c.DrawText(meta.imgMeta,
				gfx.Rect{X: lx, Y: body.Y + 8, W: lw, H: 18},
				gfx.TextStyle{Family: th.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter, Tabular: true, Ellipsis: true}, pal.Ink2)
			c.DrawText("OCR · "+meta.imgOCR,
				gfx.Rect{X: lx, Y: body.Y + 27, W: lw, H: 18},
				gfx.TextStyle{Family: th.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter, Ellipsis: true}, pal.Ink3)
		} else {
			c.DrawText(meta.imgMeta,
				gfx.Rect{X: lx, Y: body.Y, W: lw, H: body.H},
				gfx.TextStyle{Family: th.FontSans, Size: 12, VAlign: gfx.VAlignCenter, Tabular: true, Ellipsis: true}, pal.Ink2)
		}

	case it.Kind == cliphist.Files:
		icons.Draw(c, icons.File, gfx.Rect{X: contentX, Y: body.Y + 12, W: 16, H: 16}, pal.Ink2)
		tx := contentX + 24
		tw := max(1, rightLimit-tx)
		c.DrawText(meta.fileTitle, gfx.Rect{X: tx, Y: body.Y + 9, W: tw, H: 19}, gfx.TextStyle{
			Family: th.FontSans, Size: 13, Weight: com.DWRITE_FONT_WEIGHT_MEDIUM, VAlign: gfx.VAlignCenter, Ellipsis: true,
		}, pal.Ink)
		c.DrawText(meta.fileDir, gfx.Rect{X: tx, Y: body.Y + 29, W: tw, H: 18}, gfx.TextStyle{
			Family: th.FontMono, Size: 11.5, VAlign: gfx.VAlignCenter, Ellipsis: true,
		}, pal.Ink2)

	default:
		lineH := float32(19.5)
		nLines := max(1, meta.lineCount)
		startY := body.Y + (body.H-float32(nLines)*lineH)*0.5
		for n := 0; n < meta.lineCount; n++ {
			c.DrawText(meta.textLines[n], gfx.Rect{X: contentX, Y: startY + float32(n)*lineH, W: contentW, H: lineH}, gfx.TextStyle{
				Family: th.FontSans, Size: 13, VAlign: gfx.VAlignCenter, Ellipsis: true,
			}, pal.Ink)
		}
	}

	if it.Note != "" {
		ny := body.Bottom() - 8
		icons.Draw(c, icons.Note, gfx.Rect{X: contentX, Y: ny + 3, W: 12, H: 12}, pal.Ink2)
		c.DrawText(it.Note, gfx.Rect{X: contentX + 18, Y: ny, W: max(1, contentW-18), H: 18}, gfx.TextStyle{
			Family: th.FontSans, Size: 11.5, VAlign: gfx.VAlignCenter, Ellipsis: true,
		}, pal.Ink2)
	}
}

func (p *clipPage) ensureThumb(it cliphist.Summary) *com.ID2D1Bitmap1 {
	epoch := host.Device().Epoch()
	p.thumbMu.Lock()
	if ent, ok := p.thumbs[it.ID]; ok {
		if ent != nil && ent.epoch == epoch {
			p.thumbMu.Unlock()
			return ent.bmp
		}
		if ent != nil && ent.bmp != nil {
			com.Release(&ent.bmp)
		}
		delete(p.thumbs, it.ID)
	}
	if p.thumbLoading[it.ID] {
		p.thumbMu.Unlock()
		return nil
	}
	p.thumbLoading[it.ID] = true
	p.thumbMu.Unlock()

	twDIP, thDIP := thumbSizeDIP(it)
	scale := float32(p.ws.win.DPI()) / 96.0
	wPx, hPx := max(1, int(twDIP*scale+0.5)), max(1, int(thDIP*scale+0.5))
	id := it.ID

	go func() {
		ctx, cancel := storeCtx()
		data, err := p.ws.opts.ClipStore.Thumb(ctx, id)
		cancel()
		var nrgba *image.NRGBA
		if err == nil && len(data) > 0 {
			if src, err := imgio.Decode(data); err == nil {
				nrgba, _ = imgio.Scale(src, wPx, hPx, imgio.Bilinear)
			}
		}
		Post(func() {
			p.thumbMu.Lock()
			delete(p.thumbLoading, id)
			p.thumbMu.Unlock()
			if p.ws.disposed || p.ws.win == nil || p.ws.win.Surface() == nil || !p.ws.win.Surface().Attached() {
				return
			}
			var bmp *com.ID2D1Bitmap1
			if nrgba != nil {
				var err error
				bmp, err = p.ws.win.Surface().NewBitmapFromNRGBA(wPx, hPx, nrgba.Pix)
				if err != nil {
					return
				}
			}
			p.storeThumb(id, bmp, wPx, hPx)
			p.ws.invalidate()
		})
	}()
	return nil
}

func (p *clipPage) storeThumb(id int64, bmp *com.ID2D1Bitmap1, w, h int) {
	p.thumbMu.Lock()
	defer p.thumbMu.Unlock()
	old, existed := p.thumbs[id]
	if existed && old != nil {
		com.Release(&old.bmp)
	}
	p.thumbs[id] = &thumbEntry{bmp: bmp, epoch: host.Device().Epoch(), w: w, h: h}
	if !existed {
		p.thumbOrder = append(p.thumbOrder, id)
	}
	for len(p.thumbOrder) > 64 {
		evict := p.thumbOrder[0]
		p.thumbOrder = p.thumbOrder[1:]
		if ent, ok := p.thumbs[evict]; ok {
			if ent != nil {
				com.Release(&ent.bmp)
			}
			delete(p.thumbs, evict)
		}
	}
}

func (p *clipPage) dropThumb(id int64) {
	p.thumbMu.Lock()
	defer p.thumbMu.Unlock()
	if ent, ok := p.thumbs[id]; ok {
		if ent != nil {
			com.Release(&ent.bmp)
		}
		delete(p.thumbs, id)
	}
}

func (p *clipPage) dropThumbs() {
	p.thumbMu.Lock()
	defer p.thumbMu.Unlock()
	for id, ent := range p.thumbs {
		if ent != nil {
			com.Release(&ent.bmp)
		}
		delete(p.thumbs, id)
	}
	p.thumbOrder = nil
}

func (p *clipPage) activeFilter() cliphist.Filter {
	var f cliphist.Filter
	switch p.filterMode {
	case 1:
		f.Kind = cliphist.Text
	case 2:
		f.Kind = cliphist.Image
	case 3:
		f.Kind = cliphist.Files
	case 4:
		f.LinkOnly = true
	}
	f.Source = p.sourceFilter
	f.AllTabs = p.allTabs
	return f
}

func (p *clipPage) loadMore() {
	if p.closed || !p.hasMore || p.loadingMore || p.ws == nil || p.ws.opts.ClipStore == nil {
		return
	}
	p.loadingMore = true
	seq := p.listSeq
	store := p.ws.opts.ClipStore
	tabID := p.tabID()
	query := strings.TrimSpace(p.query)
	filter := p.activeFilter()
	filter.Offset = len(p.items)
	tr := i18n.Current()

	go func() {
		ctx, cancel := storeCtx()
		more, err := store.ListFiltered(ctx, tabID, query, filter, clipPageSize+1)
		cancel()
		hasMore := len(more) > clipPageSize
		if hasMore {
			more = more[:clipPageSize]
		}
		var meta []clipRowMeta
		if err == nil && len(more) > 0 {
			meta = buildClipRowMeta(more, tr)
		}
		host.Post(func() {
			if p.closed || seq != p.listSeq {
				return
			}
			p.loadingMore = false
			if err != nil {
				slog.Warn("load more clipboard items", "offset", filter.Offset, "err", err)
				return
			}
			p.hasMore = hasMore
			if len(more) > 0 {
				p.items = append(p.items, more...)
				p.rowMeta = append(p.rowMeta, meta...)
				p.rebuildRowHeights()
			}
			p.ws.invalidate()
		})
	}()
}

func (p *clipPage) extractAndCopyImageOCR(id int64) {
	if p.ws == nil || p.ws.opts.ClipStore == nil {
		return
	}
	store := p.ws.opts.ClipStore
	recogFn := p.ws.opts.RecognizeImageText
	toastFn := p.ws.opts.OnToast
	notify := func(msg string) {
		if toastFn != nil {
			toastFn(msg)
		}
	}
	go func() {
		ctx, cancel := storeCtx()
		it, err := store.Get(ctx, id)
		cancel()
		if err != nil {
			notify(i18n.Tr("读取图片失败: ") + err.Error())
			return
		}
		// Fast path: reuse already-indexed OCR text for image items.
		if it.Kind == cliphist.Image && strings.TrimSpace(it.Text) != "" {
			txt := strings.TrimSpace(it.Text)
			winclip.SetTextAsync(txt, winclip.WriteOptions{}, func(wErr error) {
				if wErr != nil {
					notify(i18n.Tr("复制文字失败: ") + wErr.Error())
				} else {
					notify(i18n.Tr("已复制图片文字"))
				}
			})
			return
		}
		if recogFn == nil {
			notify(i18n.Tr("OCR 服务不可用"))
			return
		}
		img, _, err := p.loadFullClipImage(id)
		if err != nil || img == nil {
			notify(i18n.Tr("解码图片失败"))
			return
		}
		ocrCtx, ocrCancel := context.WithTimeout(context.Background(), 20*time.Second)
		txt, err := recogFn(ocrCtx, img)
		ocrCancel()
		if err != nil {
			notify(i18n.Tr("提取文字失败: ") + err.Error())
			return
		}
		txt = strings.TrimSpace(txt)
		if txt == "" {
			notify(i18n.Tr("图片中未识别到文字"))
			return
		}
		if it.Kind == cliphist.Image {
			uCtx, uCancel := storeCtx()
			_ = store.UpdateOCRText(uCtx, id, txt)
			uCancel()
			host.Post(func() {
				if !p.closed {
					p.reload(id)
				}
			})
		}
		winclip.SetTextAsync(txt, winclip.WriteOptions{}, func(wErr error) {
			if wErr != nil {
				notify(i18n.Tr("复制文字失败: ") + wErr.Error())
			} else {
				notify(i18n.Tr("已提取并复制图片文字"))
			}
		})
	}()
}

func (p *clipPage) handleOverlay(ev host.Event, th *theme.Theme) bool {
	if p.sourceDD == nil {
		return false
	}
	return p.ws.handleDropdownOverlays(ev, th, p.sourceDD)
}

func (p *clipPage) drawOverlay(c *gfx.Canvas, th *theme.Theme, now time.Time) bool {
	if p.sourceDD != nil && p.sourceDD.IsOpen() {
		return p.sourceDD.DrawOverlay(c, th, now)
	}
	return false
}

func (p *clipPage) exportCurrentList() {
	if p.ws == nil || p.ws.opts.ClipStore == nil {
		return
	}
	store := p.ws.opts.ClipStore
	tabID := p.tabID()
	query := strings.TrimSpace(p.query)
	filter := p.activeFilter()
	listLimit := cliphist.DefaultLimit + 500
	if p.ws.opts.CurrentConfig != nil {
		if cfgLim := p.ws.opts.CurrentConfig().Clipboard.Limit; cfgLim > 0 {
			listLimit = cfgLim + 500
		}
	}
	var hwnd uintptr
	if p.ws.win != nil {
		hwnd = uintptr(p.ws.win.HWND())
	}
	defaultName := fmt.Sprintf("snipglyph_clipboard_%s.md", time.Now().Format("20060102_150405"))
	go func() {
		outPath, ok, err := save.ShowMediaSaveDialog(
			hwnd, "", defaultName, i18n.Tr("导出剪贴板历史"), "md", i18n.Tr("Markdown 文档 (*.md)"), "*.md", i18n.Tr("JSON 文件 (*.json)"), "*.json",
		)
		if err != nil || !ok || strings.TrimSpace(outPath) == "" {
			return
		}
		ctx, cancel := storeCtx()
		recs, err := store.ExportRecords(ctx, tabID, query, filter, listLimit)
		cancel()
		if err != nil {
			host.Post(func() {
				if !p.closed {
					p.statusErr = i18n.Trf("导出失败: %v", err)
					p.ws.invalidate()
				}
			})
			return
		}
		var data []byte
		if strings.EqualFold(filepath.Ext(outPath), ".json") {
			data, err = cliphist.FormatJSON(recs)
		} else {
			data = []byte(cliphist.FormatMarkdown(recs))
		}
		if err == nil {
			err = os.WriteFile(outPath, data, 0o644)
		}
		host.Post(func() {
			if p.closed {
				return
			}
			if err != nil {
				p.statusErr = i18n.Trf("导出失败: %v", err)
			} else {
				p.statusErr = ""
			}
			p.ws.invalidate()
		})
	}()
}

func (p *clipPage) editItemInAnnotator(id int64) {
	if p.ws.opts.OnStitchEdit == nil {
		return
	}
	go func() {
		img, _, err := p.loadFullClipImage(id)
		if err != nil || img == nil {
			return
		}
		Post(func() {
			if !p.ws.disposed && p.ws.opts.OnStitchEdit != nil {
				p.ws.opts.OnStitchEdit(img)
			}
		})
	}()
}

// startClipRowOLEDrag materializes temporary PNG(s) (or reuses file paths) and runs a native
// Win32 OLE CF_HDROP drag-out so clipboard pictures can be dropped straight into external apps.
func (p *clipPage) startClipRowOLEDrag(row int) {
	if row < 0 || row >= len(p.items) || p.ws.opts.ClipStore == nil {
		return
	}
	s := p.items[row]
	var paths []string
	switch {
	case s.IsImageSet():
		ctx, cancel := storeCtx()
		it, err := p.ws.opts.ClipStore.Get(ctx, s.ID)
		cancel()
		if err == nil {
			for i, si := range it.SetImages() {
				if fp, err := writeClipDragPNG(fmt.Sprintf("clip_%d_%d.png", s.ID, i+1), si); err == nil {
					paths = append(paths, fp)
				}
			}
		}
	case s.Kind == cliphist.Files:
		ctx, cancel := storeCtx()
		it, err := p.ws.opts.ClipStore.Get(ctx, s.ID)
		cancel()
		if err == nil {
			for _, f := range it.Paths() {
				if _, stErr := os.Stat(f); stErr == nil {
					paths = append(paths, f)
				}
			}
		}
	case s.Kind == cliphist.Image:
		ctx, cancel := storeCtx()
		it, err := p.ws.opts.ClipStore.Get(ctx, s.ID)
		cancel()
		if err == nil {
			if fp, err := writeClipDragPNG(fmt.Sprintf("clip_%d.png", s.ID), cliphist.SetImage{Data: it.PNG}); err == nil {
				paths = []string{fp}
			}
		}
	}
	if len(paths) > 0 {
		viewer.StartOLEFileDragOut(paths)
	}
}

// writeClipDragPNG writes a picture to a temporary PNG file, as it is when it already is a PNG.
func writeClipDragPNG(name string, si cliphist.SetImage) (string, error) {
	data, err := si.Bytes()
	if err != nil {
		return "", err
	}
	if f := imgcodec.SniffFormat(data); f != "PNG" && f != "APNG" {
		img, err := DecodeImageBytes(data)
		if err != nil {
			return "", err
		}
		if data, err = save.Encode(img, save.FormatPNG, save.EncodeOptions{}); err != nil {
			return "", err
		}
	}
	dir := filepath.Join(os.TempDir(), "SnipGlyphDrag")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, name)
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		return "", err
	}
	return dst, nil
}
