//go:build windows

package pin

import (
	"context"
	"fmt"
	"image"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tailscale/win"

	"SnipGlyph/internal/annotate"
	"SnipGlyph/internal/bind"
	"SnipGlyph/internal/capture"
	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/imgcodec"
	"SnipGlyph/internal/imgio"
	"SnipGlyph/internal/imgview"
	"SnipGlyph/internal/ocr"
	"SnipGlyph/internal/save"
	"SnipGlyph/internal/winclip"
)

// ManagerOptions wires callbacks from the Pin system to App/Workspace services.
type ManagerOptions struct {
	StorePath              string
	MaxHistory             int
	DefaultOpacity         float64
	PassthroughOp          float64
	ZoomStepPct            int
	FineZoomStepPct        int
	OpacityStepPct         int
	RestoreByCreated       bool
	RestoreOnStartup       bool
	HideSourceOnWin        bool
	UnpinnedShowsTaskbar   bool
	AutoShrinkOversized    bool
	AutoOCRSelect          bool
	ZoomAnchor             string // "cursor" (default), "center", "topleft"
	DisableWheelToolResize bool
	Shortcuts              *bind.KeyTable
	Gestures               *bind.GestureTable
	GroupSortMode          string
	OnOCR                  func(img *image.NRGBA)
	OnOCRResult            func(img *image.NRGBA) (ocr.Result, error)
	OnTranslate            func(img *image.NRGBA, text string)
	OnTableOCR             func(img *image.NRGBA)
	OnFormulaOCR           func(img *image.NRGBA)
	OnDocOCR               func(img *image.NRGBA)
	OnOpenStitch           func(imgs []*image.NRGBA)
	OnOpenSave             func(img *image.NRGBA)
	OnCloudUpload          func(img *image.NRGBA)
	OnToast                func(msg string)
	// ResolveWebGIF resolves a browser-copied CF_HTML payload to animated GIF bytes when available.
	ResolveWebGIF func(ctx context.Context, rawHTML []byte) []byte
}

// Manager coordinates all live PinWindows, PinGroups, multi-selection, history restore,
// click-through toggling, and startup recovery.
type Manager struct {
	opts          ManagerOptions
	store         *Store
	mu            sync.Mutex
	activeGroupID int64
	pins          map[int64]*PinWindow
	selectedIDs   map[int64]bool
	allHidden     bool
	groupHUD      *host.Window
	ocrSem        chan struct{}
	unsubTheme    func()
}

// NewManager opens pins.db and initializes the Pin Manager.
func NewManager(opts ManagerOptions) (*Manager, error) {
	if opts.DefaultOpacity <= 0 {
		opts.DefaultOpacity = 1.0
	}
	if opts.PassthroughOp <= 0 {
		opts.PassthroughOp = 0.50
	}
	if opts.ZoomStepPct <= 0 {
		opts.ZoomStepPct = 10
	}
	if opts.FineZoomStepPct <= 0 {
		opts.FineZoomStepPct = 1
	}
	if opts.OpacityStepPct <= 0 {
		opts.OpacityStepPct = 5
	}
	st, err := OpenStore(opts.StorePath, opts.MaxHistory)
	if err != nil {
		return nil, err
	}
	m := &Manager{
		opts:          opts,
		store:         st,
		activeGroupID: st.DefaultGroupID(),
		pins:          make(map[int64]*PinWindow),
		selectedIDs:   make(map[int64]bool),
		ocrSem:        make(chan struct{}, 2),
	}
	m.unsubTheme = theme.Subscribe(func(th *theme.Theme) {
		host.Post(func() { m.applyTheme(th) })
	})
	return m, nil
}

// applyTheme shows every pin in theme th. Call it on the UI thread.
func (m *Manager) applyTheme(th *theme.Theme) {
	m.mu.Lock()
	list := make([]*PinWindow, 0, len(m.pins))
	for _, p := range m.pins {
		list = append(list, p)
	}
	m.mu.Unlock()
	for _, p := range list {
		p.applyTheme(th)
	}
}

func (m *Manager) Store() *Store { return m.store }

// UpdateRuntimeConfig updates live shortcut/gesture tables and pin behavior options without restart.
func (m *Manager) UpdateRuntimeConfig(shortcuts *bind.KeyTable, gestures *bind.GestureTable, autoShrink, disableWheelResize, restoreByCreated, unpinnedTaskbar bool) {
	m.mu.Lock()
	m.opts.Shortcuts = shortcuts
	m.opts.Gestures = gestures
	m.opts.AutoShrinkOversized = autoShrink
	m.opts.DisableWheelToolResize = disableWheelResize
	m.opts.RestoreByCreated = restoreByCreated
	m.opts.UnpinnedShowsTaskbar = unpinnedTaskbar
	m.mu.Unlock()
}

// SetZoomAnchor updates the wheel zoom anchor mode ("cursor", "center", or "topleft") live.
func (m *Manager) SetZoomAnchor(mode string) {
	m.mu.Lock()
	m.opts.ZoomAnchor = mode
	m.mu.Unlock()
}

// SelectedCount returns the number of currently multi-selected open pins.
func (m *Manager) SelectedCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.selectedIDs)
}

// AlignSelected aligns or distributes all currently multi-selected open pins.
func (m *Manager) AlignSelected(mode AlignMode) {
	m.mu.Lock()
	var targets []*PinWindow
	for id := range m.selectedIDs {
		if p, ok := m.pins[id]; ok && p.win != nil && !p.win.Closed() && !p.rec.Locked {
			targets = append(targets, p)
		}
	}
	m.mu.Unlock()
	if len(targets) < 2 {
		return
	}
	rects := make([]image.Rectangle, len(targets))
	for i, p := range targets {
		rects[i] = p.win.BoundsPx()
	}
	origins := AlignPinRects(rects, mode)
	for i, p := range targets {
		b := rects[i]
		p.inProgResize = true
		p.win.SetBoundsPx(origins[i].X, origins[i].Y, b.Dx(), b.Dy())
		p.inProgResize = false
		p.rec.X, p.rec.Y = origins[i].X, origins[i].Y
		p.repositionCompanionBars()
		p.persistPin("align")
	}
}

// ScaleSelected applies a uniform zoom step (or 100% reset) to all multi-selected pins.
func (m *Manager) ScaleSelected(delta float64, reset bool) {
	m.mu.Lock()
	var targets []*PinWindow
	for id := range m.selectedIDs {
		if p, ok := m.pins[id]; ok && p.win != nil && !p.win.Closed() && !p.rec.Locked {
			targets = append(targets, p)
		}
	}
	m.mu.Unlock()
	for _, p := range targets {
		if reset {
			p.setZoom(1.0)
			p.showHUD(i18n.Tr("缩放: 100%"))
		} else {
			b := p.win.BoundsPx()
			sc := float32(p.win.DPI()) / 96.0
			if sc <= 0 {
				sc = 1
			}
			p.adjustZoomAround(delta, float32(b.Dx())*0.5/sc, float32(b.Dy())*0.5/sc)
		}
	}
}

func (m *Manager) ActiveGroupID() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeGroupID
}

// Close shuts down all open pin windows (preserving unclosed state in SQLite) and closes pins.db.
func (m *Manager) Close() {
	if m.unsubTheme != nil {
		m.unsubTheme()
	}
	m.mu.Lock()
	list := make([]*PinWindow, 0, len(m.pins))
	for _, p := range m.pins {
		list = append(list, p)
	}
	m.pins = make(map[int64]*PinWindow)
	m.mu.Unlock()

	host.Do(func() {
		for _, p := range list {
			p.disposeNoStateChange()
		}
		if m.groupHUD != nil && !m.groupHUD.Closed() {
			m.groupHUD.Close()
		}
	})
	if m.store != nil {
		_ = m.store.Close()
	}
}

// RestoreStartup restores unclosed pins in the active group if RestoreOnStartup is enabled;
// otherwise transitions previously unclosed pins into closed history.
func (m *Manager) RestoreStartup() {
	if !m.opts.RestoreOnStartup {
		_ = m.store.TransitionUnclosedToClosed()
		return
	}
	if recs, err := m.store.ListUnclosed(m.ActiveGroupID()); err == nil {
		m.spawnAll(recs)
	}
}

// spawnAll opens recs in order and returns at once; images are decoded in the background.
func (m *Manager) spawnAll(recs []PinRecord) {
	images := make([]chan *image.NRGBA, len(recs))
	slots := make(chan struct{}, 3)
	for i, rec := range recs {
		if rec.Kind != KindImage || rec.BlobPath == "" {
			continue
		}
		images[i] = make(chan *image.NRGBA, 1)
		go func() {
			slots <- struct{}{}
			img, err := m.store.LoadImage(rec.BlobPath)
			<-slots
			if err != nil {
				slog.Warn("pin image not loaded", "path", rec.BlobPath, "err", err)
			}
			images[i] <- img
		}()
	}
	go func() {
		for i := range recs {
			var img *image.NRGBA
			if images[i] != nil {
				img = <-images[i]
			}
			host.Post(func() {
				rec := &recs[i]
				m.mu.Lock()
				isWanted := m.activeGroupID == rec.GroupID && m.pins[rec.ID] == nil
				m.mu.Unlock()
				if isWanted {
					_, _ = m.spawnFromRecord(rec, img, nil, 0, capture.Rect{})
				}
			})
		}
	}()
}

// PinFromClipboard reads clipboard content and auto-routes to Color/Formula/Image/Dynamic/File/Text Pin (Ctrl+2).
func (m *Manager) PinFromClipboard(ctx context.Context) error {
	rich, err := winclip.ReadRich(ctx)
	if err != nil {
		return err
	}
	if len(rich.GIF) > 0 && strings.TrimSpace(rich.Text) == "" {
		title := i18n.Tr("GIF 动图")
		if len(rich.Files) == 1 {
			title = filepath.Base(rich.Files[0])
		}
		return m.PinDynamicBytes(".gif", title, rich.GIF)
	}
	if len(rich.GIF) == 0 && strings.TrimSpace(rich.Text) == "" && len(rich.RawHTML) > 0 && m.opts.ResolveWebGIF != nil {
		if gifRaw := m.opts.ResolveWebGIF(ctx, rich.RawHTML); len(gifRaw) > 0 {
			return m.PinDynamicBytes(".gif", i18n.Tr("GIF 动图"), gifRaw)
		}
	}
	kind := AutoClassifyClipboard(rich.Text, rich.HTML, rich.Image, rich.Files)
	if kind == "" {
		return i18n.Errorf("剪贴板中没有可贴图的内容")
	}

	switch kind {
	case KindImage:
		img := rich.Image
		if img == nil && len(rich.Files) == 1 {
			if loaded, err := loadImageFile(rich.Files[0]); err == nil {
				img = loaded
			}
		}
		if img == nil {
			return i18n.Errorf("无法读取图像")
		}
		return m.PinImage(img, capture.Rect{}, nil)
	case KindDynamic:
		if len(rich.Files) == 1 {
			return m.PinDynamicFile(rich.Files[0])
		}
	case KindFile:
		return m.PinFiles(rich.Files)
	case KindColor:
		return m.PinColor(strings.TrimSpace(rich.Text))
	case KindFormula:
		return m.PinFormula(strings.TrimSpace(rich.Text))
	case KindText:
		return m.PinText(rich.Text, rich.HTML)
	}
	return nil
}

// PinImage creates and displays an Image Pin at screenBounds (or cursor center if empty).
func (m *Manager) PinImage(img *image.NRGBA, screenBounds capture.Rect, doc *annotate.Document) error {
	if img == nil || img.Bounds().Empty() {
		return fmt.Errorf("empty image")
	}
	zoom := 1.0
	wPx, hPx := img.Bounds().Dx(), img.Bounds().Dy()
	if m.opts.AutoShrinkOversized && screenBounds.Empty() && wPx > 0 && hPx > 0 {
		mon := capture.MonitorUnderCursorRect()
		maxW := float64(max(320, mon.Dx())) * 0.85
		maxH := float64(max(240, mon.Dy())) * 0.85
		if float64(wPx) > maxW || float64(hPx) > maxH {
			zoom = max(0.15, min(maxW/float64(wPx), maxH/float64(hPx)))
		}
	}
	dispW := max(1, int(float64(wPx)*zoom))
	dispH := max(1, int(float64(hPx)*zoom))
	x, y := m.defaultPos(dispW, dispH, screenBounds)
	rec := &PinRecord{
		GroupID:   m.ActiveGroupID(),
		Kind:      KindImage,
		State:     StateOpen,
		X:         x,
		Y:         y,
		Width:     wPx,
		Height:    hPx,
		Zoom:      zoom,
		Opacity:   m.opts.DefaultOpacity,
		TopMost:   true,
		Shadow:    true,
		BlobPath:  m.store.SaveImage(img),
		AnnotJSON: doc.MarshalPersistedJSON(),
		CreatedAt: time.Now(),
	}
	if err := m.store.SavePin(rec); err != nil {
		return err
	}
	var spawnErr error
	host.Do(func() {
		_, spawnErr = m.spawnFromRecord(rec, img, doc, 0, capture.Rect{})
	})
	return spawnErr
}

// PinText creates a Text Pin (DirectWrite plain + Blitz 0.3 rich HTML/Markdown).
func (m *Manager) PinText(plain, htmlStr string) error {
	// A plain text pin opens the size of its text; a rich one is measured as it opens.
	w, h := 420, 180
	if !richTextPin(plain, htmlStr, false) {
		host.Do(func() { w, h = plainTextPinSize(plain) })
	}
	x, y := m.defaultPos(w, h, capture.Rect{})
	rec := &PinRecord{
		GroupID:   m.ActiveGroupID(),
		Kind:      KindText,
		State:     StateOpen,
		X:         x,
		Y:         y,
		Width:     w,
		Height:    h,
		Zoom:      1.0,
		Opacity:   m.opts.DefaultOpacity,
		TopMost:   true,
		Shadow:    true,
		TextBody:  plain,
		HTMLBody:  htmlStr,
		CreatedAt: time.Now(),
	}
	if err := m.store.SavePin(rec); err != nil {
		return err
	}
	var spawnErr error
	host.Do(func() {
		_, spawnErr = m.spawnFromRecord(rec, nil, nil, 0, capture.Rect{})
	})
	return spawnErr
}

// PinColor creates a Color Swatch Pin with 7 raw-value copy options.
func (m *Manager) PinColor(colorStr string) error {
	w, h := 230, 196
	x, y := m.defaultPos(w, h, capture.Rect{})
	rec := &PinRecord{
		GroupID:   m.ActiveGroupID(),
		Kind:      KindColor,
		State:     StateOpen,
		X:         x,
		Y:         y,
		Width:     w,
		Height:    h,
		Zoom:      1.0,
		Opacity:   m.opts.DefaultOpacity,
		TopMost:   true,
		Shadow:    true,
		TextBody:  colorStr,
		CreatedAt: time.Now(),
	}
	if err := m.store.SavePin(rec); err != nil {
		return err
	}
	var spawnErr error
	host.Do(func() {
		_, spawnErr = m.spawnFromRecord(rec, nil, nil, 0, capture.Rect{})
	})
	return spawnErr
}

// PinFiles creates a File Pin referencing local file paths.
func (m *Manager) PinFiles(paths []string) error {
	if len(paths) == 0 {
		return fmt.Errorf("empty file list")
	}
	h := min(360, 44+len(paths)*28)
	w := 320
	x, y := m.defaultPos(w, h, capture.Rect{})
	rec := &PinRecord{
		GroupID:   m.ActiveGroupID(),
		Kind:      KindFile,
		State:     StateOpen,
		X:         x,
		Y:         y,
		Width:     w,
		Height:    h,
		Zoom:      1.0,
		Opacity:   m.opts.DefaultOpacity,
		TopMost:   true,
		Shadow:    true,
		Files:     append([]string(nil), paths...),
		CreatedAt: time.Now(),
	}
	if err := m.store.SavePin(rec); err != nil {
		return err
	}
	var spawnErr error
	host.Do(func() {
		_, spawnErr = m.spawnFromRecord(rec, nil, nil, 0, capture.Rect{})
	})
	return spawnErr
}

// PinDynamicFile copies an animated GIF/WebP/APNG internally and opens a Dynamic Pin.
func (m *Manager) PinDynamicFile(srcPath string) error {
	data, err := os.ReadFile(srcPath)
	if err != nil {
		return err
	}
	return m.PinDynamicBytes(filepath.Ext(srcPath), filepath.Base(srcPath), data)
}

// PinDynamicBytes persists raw animated GIF/WebP/APNG bytes and opens a Dynamic Pin.
func (m *Manager) PinDynamicBytes(ext, title string, data []byte) error {
	if len(data) == 0 {
		return fmt.Errorf("empty dynamic image bytes")
	}
	if ext == "" {
		ext = ".gif"
	}
	blob, err := m.store.SaveBlob(ext, data)
	if err != nil {
		return err
	}
	w, h := imgio.Size(data)
	if w <= 0 || h <= 0 {
		w, h = 360, 260
	}
	x, y := m.defaultPos(w, h, capture.Rect{})
	rec := &PinRecord{
		GroupID:   m.ActiveGroupID(),
		Kind:      KindDynamic,
		State:     StateOpen,
		Title:     title,
		X:         x,
		Y:         y,
		Width:     w,
		Height:    h,
		Zoom:      1.0,
		Opacity:   m.opts.DefaultOpacity,
		TopMost:   true,
		Shadow:    true,
		BlobPath:  blob,
		CreatedAt: time.Now(),
	}
	if err := m.store.SavePin(rec); err != nil {
		return err
	}
	// Pre-decode animation header & frame 0 off the UI thread from in-memory bytes so spawning
	// the dynamic pin never stalls the UI message pump or re-reads the blob from disk.
	var anim *imgview.AnimPlayer
	var still *image.NRGBA
	if stream, err := imgcodec.OpenAnimBytes(data); err == nil {
		anim = imgview.NewAnimPlayer(stream)
	} else {
		still, _ = imgio.Decode(data)
	}
	var spawnErr error
	host.Do(func() {
		_, spawnErr = m.spawnFromRecordWithDynamic(rec, nil, nil, 0, capture.Rect{}, anim, still)
	})
	return spawnErr
}

// PinFormula creates a RaTeX vector Formula Pin with SVG/MathML/Typst/Word OMML exports.
func (m *Manager) PinFormula(latex string) error {
	x, y := m.defaultPos(340, 120, capture.Rect{})
	rec := &PinRecord{
		GroupID:   m.ActiveGroupID(),
		Kind:      KindFormula,
		State:     StateOpen,
		X:         x,
		Y:         y,
		Width:     340,
		Height:    120,
		Zoom:      1.0,
		Opacity:   m.opts.DefaultOpacity,
		TopMost:   true,
		Shadow:    true,
		TextBody:  latex,
		CreatedAt: time.Now(),
	}
	if err := m.store.SavePin(rec); err != nil {
		return err
	}
	var spawnErr error
	host.Do(func() {
		_, spawnErr = m.spawnFromRecord(rec, nil, nil, 0, capture.Rect{})
	})
	return spawnErr
}

// PinWindowRegion creates a Windows-exclusive Live Window Pin (`Alt+W`, non-persisted ).
func (m *Manager) PinWindowRegion(srcHWND win.HWND, screenCrop capture.Rect) error {
	if srcHWND == 0 || screenCrop.Empty() {
		return fmt.Errorf("invalid window pin target")
	}
	rec := &PinRecord{
		ID:        -time.Now().UnixNano(), // transient negative ID (not stored in SQLite)
		GroupID:   m.ActiveGroupID(),
		Kind:      KindWindow,
		State:     StateOpen,
		X:         screenCrop.Left,
		Y:         screenCrop.Top,
		Width:     screenCrop.Dx(),
		Height:    screenCrop.Dy(),
		Zoom:      1.0,
		Opacity:   m.opts.DefaultOpacity,
		TopMost:   true,
		Shadow:    true,
		CreatedAt: time.Now(),
	}
	var spawnErr error
	host.Do(func() {
		_, spawnErr = m.spawnFromRecord(rec, nil, nil, srcHWND, screenCrop)
	})
	return spawnErr
}

// PinLiveWindow creates a floating Picture-in-Picture live DWM monitor for a whole window
// (for example, a background window minimized to tray in live-keep mode).
func (m *Manager) PinLiveWindow(srcHWND win.HWND, title string) error {
	if srcHWND == 0 || !isWindowAlive(srcHWND) {
		return i18n.Errorf("目标窗口已关闭或不可用")
	}
	var wr win.RECT
	if !win.GetWindowRect(srcHWND, &wr) {
		return i18n.Errorf("无法获取目标窗口尺寸")
	}
	srcW := max(160, int(wr.Right-wr.Left))
	srcH := max(120, int(wr.Bottom-wr.Top))
	// Fit initial PiP monitor comfortably inside 560x380 while preserving aspect ratio.
	w, h := srcW, srcH
	const maxW, maxH = 560, 380
	if w > maxW || h > maxH {
		sx := float64(maxW) / float64(w)
		sy := float64(maxH) / float64(h)
		scale := sx
		if sy < scale {
			scale = sy
		}
		w = max(200, int(float64(w)*scale))
		h = max(130, int(float64(h)*scale))
	}
	x, y := m.defaultPos(w, h, capture.Rect{})
	rec := &PinRecord{
		ID:        -time.Now().UnixNano(), // transient negative ID (not stored in SQLite)
		GroupID:   m.ActiveGroupID(),
		Kind:      KindWindow,
		State:     StateOpen,
		Title:     title,
		X:         x,
		Y:         y,
		Width:     w,
		Height:    h,
		Zoom:      1.0,
		Opacity:   m.opts.DefaultOpacity,
		TopMost:   true,
		Shadow:    true,
		CreatedAt: time.Now(),
	}
	var spawnErr error
	host.Do(func() {
		_, spawnErr = m.spawnFromRecord(rec, nil, nil, srcHWND, capture.Rect{})
	})
	return spawnErr
}

// PinSelectedExplorerFiles queries File Explorer's selected items via PowerShell COM Shell.Application and pins them.
func (m *Manager) PinSelectedExplorerFiles() error {
	cmd := exec.Command("powershell.exe", "-NoProfile", "-WindowStyle", "Hidden", "-Command",
		`$s = New-Object -ComObject Shell.Application; foreach ($w in $s.Windows()) { if ($w.Document -and $w.Document.SelectedItems) { foreach ($i in $w.Document.SelectedItems()) { Write-Output $i.Path } } }`)
	out, err := cmd.Output()
	if err != nil {
		return err
	}
	var paths []string
	for _, ln := range strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n") {
		p := strings.TrimSpace(ln)
		if p != "" {
			if _, err := os.Stat(p); err == nil {
				paths = append(paths, p)
			}
		}
	}
	if len(paths) == 0 {
		return i18n.Errorf("未检测到资源管理器选中的文件")
	}
	return m.PinPathsAuto(paths)
}

// PinPathsAuto pins one or more local file paths, promoting a single static image
// to an Image Pin or a single GIF/WebP/APNG to a Dynamic Pin before falling back to File Pin.
func (m *Manager) PinPathsAuto(paths []string) error {
	if len(paths) == 0 {
		return fmt.Errorf("empty file list")
	}
	if len(paths) == 1 {
		kind := AutoClassifyClipboard("", "", nil, paths)
		if kind == KindImage {
			if img, err := loadImageFile(paths[0]); err == nil {
				return m.PinImage(img, capture.Rect{}, nil)
			}
		}
		if kind == KindDynamic {
			return m.PinDynamicFile(paths[0])
		}
	}
	return m.PinFiles(paths)
}

// RestoreLastClosed pops the next closed pin in the active group and opens it (`Ctrl+3`).
func (m *Manager) RestoreLastClosed() bool {
	rec, ok, err := m.store.PopLastClosed(m.ActiveGroupID(), m.opts.RestoreByCreated)
	if err != nil || !ok {
		return false
	}
	host.Do(func() {
		_, _ = m.spawnFromRecord(&rec, nil, nil, 0, capture.Rect{})
	})
	return true
}

// SwitchGroup changes the active Pin Group (`Ctrl+\“), hiding old group pins and showing target group's unclosed pins.
func (m *Manager) SwitchGroup(targetGroupID int64) error {
	if targetGroupID == m.ActiveGroupID() {
		return nil
	}
	m.mu.Lock()
	oldPins := make([]*PinWindow, 0, len(m.pins))
	for _, p := range m.pins {
		oldPins = append(oldPins, p)
	}
	m.pins = make(map[int64]*PinWindow)
	m.selectedIDs = make(map[int64]bool)
	m.activeGroupID = targetGroupID
	m.mu.Unlock()

	recs, err := m.store.ListUnclosed(targetGroupID)
	if err != nil {
		return err
	}
	host.Do(func() {
		for _, p := range oldPins {
			p.disposeNoStateChange()
		}
	})
	m.spawnAll(recs)
	return nil
}

// CycleNextGroup switches to the next Pin Group in list order (`Ctrl+\“).
func (m *Manager) CycleNextGroup() string {
	groups, err := m.store.Groups(m.opts.GroupSortMode)
	if err != nil || len(groups) <= 1 {
		return ""
	}
	cur := m.ActiveGroupID()
	for i, g := range groups {
		if g.ID == cur {
			next := groups[(i+1)%len(groups)]
			_ = m.SwitchGroup(next.ID)
			return next.Name
		}
	}
	return ""
}

// CloseAll closes every open pin into closed history (recoverable via Ctrl+3).
func (m *Manager) CloseAll() {
	m.mu.Lock()
	list := make([]*PinWindow, 0, len(m.pins))
	for _, p := range m.pins {
		list = append(list, p)
	}
	m.mu.Unlock()
	host.Do(func() {
		for _, p := range list {
			p.CloseToHistory()
		}
	})
}

// DestroyAll permanently deletes every open pin.
func (m *Manager) DestroyAll() {
	m.mu.Lock()
	list := make([]*PinWindow, 0, len(m.pins))
	for _, p := range m.pins {
		list = append(list, p)
	}
	m.mu.Unlock()
	host.Do(func() {
		for _, p := range list {
			p.Destroy()
		}
	})
}

// HideOrShowAll toggles visibility of all open pins (`隐藏/显示所有贴图窗口`).
func (m *Manager) HideOrShowAll() {
	m.mu.Lock()
	m.allHidden = !m.allHidden
	hide := m.allHidden
	list := make([]*PinWindow, 0, len(m.pins))
	for _, p := range m.pins {
		list = append(list, p)
	}
	m.mu.Unlock()
	host.Do(func() {
		for _, p := range list {
			p.SetHidden(hide)
		}
	})
}

// IsAllHidden reports whether pins are globally hidden.

// HideOrShowExcept hides/restores all pins except keepIDs (`V` key or shake-hide-others).
func (m *Manager) HideOrShowExcept(keepID int64) {
	m.mu.Lock()
	anyOtherVisible := false
	list := make([]*PinWindow, 0, len(m.pins))
	for id, p := range m.pins {
		list = append(list, p)
		if id != keepID && !m.selectedIDs[id] && p.rec.State == StateOpen {
			anyOtherVisible = true
		}
	}
	selCopy := make(map[int64]bool, len(m.selectedIDs))
	for k, v := range m.selectedIDs {
		selCopy[k] = v
	}
	m.mu.Unlock()

	host.Do(func() {
		for _, p := range list {
			if p.rec.ID == keepID || selCopy[p.rec.ID] {
				continue
			}
			p.SetHidden(anyOtherVisible)
		}
	})
}

// ToggleClickThroughUnderCursor toggles mouse click-through on the pin under cursor (or disables on all pins).
func (m *Manager) ToggleClickThroughUnderCursor() {
	var pt win.POINT
	win.GetCursorPos(&pt)
	m.mu.Lock()
	list := make([]*PinWindow, 0, len(m.pins))
	for _, p := range m.pins {
		list = append(list, p)
	}
	m.mu.Unlock()

	host.Do(func() {
		for _, p := range list {
			if p.win == nil || p.win.Closed() {
				continue
			}
			b := p.win.BoundsPx()
			if int(pt.X) >= b.Min.X && int(pt.X) < b.Max.X && int(pt.Y) >= b.Min.Y && int(pt.Y) < b.Max.Y {
				p.SetClickThrough(!p.clickThrough)
				return
			}
		}
		// Cursor not over any pin -> disable click-through on all pins.
		for _, p := range list {
			if p.clickThrough {
				p.SetClickThrough(false)
			}
		}
	})
}

// SetAllThumbnailMode turns Thumbnail/ROI mode on or off for all non-window pins.
func (m *Manager) SetAllThumbnailMode(on bool) {
	m.mu.Lock()
	list := make([]*PinWindow, 0, len(m.pins))
	for _, p := range m.pins {
		if p.rec.Kind != KindWindow {
			list = append(list, p)
		}
	}
	m.mu.Unlock()
	host.Do(func() {
		for _, p := range list {
			p.SetThumbnailMode(on)
		}
	})
}

// SaveAllImagesTo exports every active image/formula/dynamic pin as numbered PNGs in folder.
func (m *Manager) SaveAllImagesTo(folder string) (int, error) {
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return 0, err
	}
	m.mu.Lock()
	list := make([]*PinWindow, 0, len(m.pins))
	for _, p := range m.pins {
		list = append(list, p)
	}
	m.mu.Unlock()
	saved := 0
	for i, p := range list {
		img := p.ExportImage(true)
		if img == nil {
			continue
		}
		target := filepath.Join(folder, fmt.Sprintf("SnipGlyph_Pin_%02d.png", i+1))
		if _, err := save.WriteImage(target, img, save.FormatPNG, save.EncodeOptions{Quality: 100}, save.ConflictSuffix); err == nil {
			saved++
		}
	}
	return saved, nil
}

func (m *Manager) defaultPos(w, h int, bounds capture.Rect) (int, int) {
	if !bounds.Empty() {
		return bounds.Left, bounds.Top
	}
	mon := capture.MonitorUnderCursorRect()
	return mon.Left + max(20, (mon.Dx()-w)/2), mon.Top + max(20, (mon.Dy()-h)/2)
}

func (m *Manager) registerPin(p *PinWindow) {
	m.mu.Lock()
	m.pins[p.rec.ID] = p
	m.mu.Unlock()
}

func (m *Manager) unregisterPin(id int64) {
	m.mu.Lock()
	delete(m.pins, id)
	delete(m.selectedIDs, id)
	m.mu.Unlock()
}

func (m *Manager) toggleSelectPin(id int64) {
	m.mu.Lock()
	if m.selectedIDs[id] {
		delete(m.selectedIDs, id)
	} else {
		m.selectedIDs[id] = true
	}
	m.mu.Unlock()
}

func (m *Manager) openStitchForSelection(primary *PinWindow) {
	if m.opts.OnOpenStitch == nil {
		return
	}
	m.mu.Lock()
	var imgs []*image.NRGBA
	if len(m.selectedIDs) > 1 {
		for id := range m.selectedIDs {
			if p := m.pins[id]; p != nil {
				if im := p.ExportImage(true); im != nil {
					imgs = append(imgs, im)
				}
			}
		}
	}
	m.mu.Unlock()
	if len(imgs) == 0 && primary != nil {
		if im := primary.ExportImage(true); im != nil {
			imgs = append(imgs, im)
		}
	}
	if len(imgs) > 0 {
		go m.opts.OnOpenStitch(imgs)
	}
}

// ShowGroupSwitcherHUD opens a quick Fluent overlay listing all groups (`Ctrl+\“).
func (m *Manager) ShowGroupSwitcherHUD() {
	groups, err := m.store.Groups(m.opts.GroupSortMode)
	if err != nil || len(groups) == 0 {
		return
	}
	host.Do(func() {
		if m.groupHUD != nil && !m.groupHUD.Closed() {
			m.groupHUD.Close()
		}
		th := theme.Current()
		w, h := 280, min(420, 44+len(groups)*38)
		curID := m.ActiveGroupID()
		var hud *host.Window
		hud, _ = host.NewWindow(host.WindowConfig{
			Title:       i18n.Tr("切换贴图组"),
			WidthDIP:    w,
			HeightDIP:   h,
			Frameless:   true,
			OwnedHidden: true,
			TopMost:     true,
			Backdrop:    host.BackdropAcrylic,
			Dark:        th.Dark,
			Round:       host.RoundDefault,
			OnEvent: func(ev host.Event) {
				if ev.Kind == host.EventKeyDown && ev.VK == 0x1B {
					hud.FadeClose(th.ReducedMotion, nil)
					return
				}
				if ev.Kind == host.EventMouseDown && ev.Button == host.ButtonLeft {
					idx := int((ev.Y - 36) / 36)
					if idx >= 0 && idx < len(groups) {
						gid := groups[idx].ID
						hud.FadeClose(th.ReducedMotion, nil)
						go m.SwitchGroup(gid)
					}
				}
			},
			OnRender: func(c *gfx.Canvas, now time.Time) bool {
				curTh := theme.Current()
				pal := curTh.Palette
				if !hud.Transparent() {
					c.FillRect(c.Bounds(), pal.WindowBg)
				}
				c.DrawText(i18n.Tr("贴图分组 (点击切换)"), gfx.Rect{X: 12, Y: 8, W: float32(w - 24), H: 24}, gfx.TextStyle{
					Family: curTh.FontSans, Size: 12.5, Weight: 500, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter,
				}, pal.Ink2)
				y := float32(36)
				for _, g := range groups {
					row := gfx.Rect{X: 8, Y: y, W: float32(w - 16), H: 32}
					if g.ID == curID {
						c.FillRoundedRect(row, 6, pal.SelectedBg)
					}
					c.DrawText(fmt.Sprintf("%s  (%d/%d)", g.Name, g.UnclosedCount, g.TotalCount), row.Inset(10, 0), gfx.TextStyle{
						Family: curTh.FontSans, Size: 13, Weight: 500, Align: gfx.AlignLeading, VAlign: gfx.VAlignCenter, Ellipsis: true,
					}, pal.Ink)
					y += 36
				}
				return false
			},
		})
		if hud != nil {
			wa, dpi := host.WorkAreaForPoint(host.CursorPos())
			if dpi <= 0 {
				dpi = hud.DPI()
			}
			wPx, hPx := w*dpi/96, h*dpi/96
			hud.SetBoundsPx(wa.Min.X+(wa.Dx()-wPx)/2, wa.Min.Y+(wa.Dy()-hPx)/2, wPx, hPx)
			m.groupHUD = hud
			hud.FadeShow(true, th.ReducedMotion)
		}
	})
}
