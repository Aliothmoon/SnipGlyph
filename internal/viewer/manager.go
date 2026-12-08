//go:build windows

package viewer

import (
	"image"
	"sync"

	"SnipGlyph/internal/bind"
	"SnipGlyph/internal/imgcodec"
	"SnipGlyph/internal/imglist"
	"SnipGlyph/internal/save"
)

// Settings holds runtime-configurable Image Viewer preferences (mapped from config.ViewerSettings).
type Settings struct {
	MultiWindow          bool
	DefaultZoomMode      string  // "auto", "fit", "lock", "fill", "width", "height", "actual"
	FreePan              bool
	NearestThreshold     float32 // physical zoom >= this uses NearestNeighbor (default 2.0)
	CheckerMode          int     // 0=none, 1=image, 2=canvas
	CheckerSize          int     // DIP cell size (default 10)
	CacheMemoryMB        int     // SpiralPreloader RAM budget in MB (default 256)
	ShowToolbar          bool
	ShowFilmstrip        bool
	ShowStatusBar        bool
	WatchDirectory       bool
	ColorManagement      bool
	WheelAction          string // "zoom" | "nav"
	SortField            string // "name" | "date" | "size" | "ext" | "random"
	SortDesc             bool
	SlideshowIntervalSec int
	WindowWidth          int
	WindowHeight         int
	ExternalEditors      []string
	FavoriteFolders      []string
}

func DefaultSettings() Settings {
	return Settings{
		MultiWindow:          false, // Single-instance reuse by default (configurable to multi-window)
		DefaultZoomMode:      "auto",
		FreePan:              true,
		NearestThreshold:     2.0,
		CheckerMode:          1,
		CheckerSize:          10,
		CacheMemoryMB:        256,
		ShowToolbar:          true,
		ShowFilmstrip:        true,
		ShowStatusBar:        true,
		WatchDirectory:       true,
		ColorManagement:      true,
		WheelAction:          "zoom",
		SortField:            "name",
		SortDesc:             false,
		SlideshowIntervalSec: 4,
		WindowWidth:          1080,
		WindowHeight:         740,
	}
}

// OpenOptions customizes one launch request (CLI / IPC / internal handoff).
type OpenOptions struct {
	Fullscreen     bool
	ForceNewWindow bool
	Slideshow      bool
}

// Callbacks connects the Viewer window back into SnipGlyph's ecosystem (Pin, OCR, Translate, Annotate, Save, Workbench, BBox).
type Callbacks struct {
	OnPin            func(img *image.NRGBA)
	OnPinGIF         func(gifBytes []byte, title string)
	OnOCR            func(img *image.NRGBA)
	OnTranslate      func(img *image.NRGBA)
	OnEdit           func(img *image.NRGBA)
	OnSave           func(img *image.NRGBA)
	OnSaveSource     func(src save.ExportSource)
	OnOpenBatch      func(paths []string)
	OnOpenBench      func(img *image.NRGBA, name string)
	OnOpenBBox       func(img *image.NRGBA, name string)
	OnScanBarcode    func(img *image.NRGBA)
	OnOpenSettings   func()
	OnToast          func(msg string)
	OnWindowSizeSave func(wDIP, hDIP int)
}

// Manager owns open GPU Image Viewer windows, enforcing single-instance reuse or multi-window policy.
// All window methods must be called on the UI thread (host.Loop).
type Manager struct {
	mu       sync.Mutex
	settings Settings
	keys     *bind.KeyTable
	cb       Callbacks
	windows  []*Window
}

func NewManager(settings Settings, keys *bind.KeyTable, cb Callbacks) *Manager {
	if settings.WindowWidth < 640 {
		settings.WindowWidth = 1080
	}
	if settings.WindowHeight < 440 {
		settings.WindowHeight = 740
	}
	return &Manager{
		settings: settings,
		keys:     keys,
		cb:       cb,
	}
}

// UpdateConfig pushes updated Settings and KeyTable to the manager and all open viewer windows.
func (m *Manager) UpdateConfig(settings Settings, keys *bind.KeyTable) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.settings = settings
	m.keys = keys
	wins := append([]*Window(nil), m.windows...)
	m.mu.Unlock()

	for _, w := range wins {
		w.applySettings(settings, keys)
	}
}

func (m *Manager) SetCallbacks(cb Callbacks) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.cb = cb
	wins := append([]*Window(nil), m.windows...)
	m.mu.Unlock()
	for _, w := range wins {
		w.cb = cb
	}
}

// OpenFiles opens one or more file/folder paths in the reused active viewer window (single-instance)
// or a brand-new viewer window (when MultiWindow or opts.ForceNewWindow is set).
func (m *Manager) OpenFiles(paths []string, opts OpenOptions) (*Window, error) {
	w, err := m.acquireWindow(opts.ForceNewWindow)
	if err != nil {
		return nil, err
	}
	w.LoadFiles(paths)
	w.applyOpenOptions(opts)
	w.Activate()
	return w, nil
}

// OpenMemory opens an in-memory image or lazy gallery (Clipboard History / Formula / Stitch).
func (m *Manager) OpenMemory(initial *image.NRGBA, title string, gallery []imglist.Entry, initialIdx int, opts OpenOptions) (*Window, error) {
	w, err := m.acquireWindow(opts.ForceNewWindow)
	if err != nil {
		return nil, err
	}
	if len(gallery) > 0 {
		w.LoadMemoryGallery(gallery, initialIdx)
	} else if initial != nil {
		w.LoadMemoryImage(imgcodec.FromNRGBA(initial), title)
	}
	w.applyOpenOptions(opts)
	w.Activate()
	return w, nil
}

func (m *Manager) acquireWindow(forceNew bool) (*Window, error) {
	m.mu.Lock()
	settings := m.settings
	keys := m.keys
	cb := m.cb
	var reuse *Window
	if !forceNew && !settings.MultiWindow && len(m.windows) > 0 {
		reuse = m.windows[len(m.windows)-1]
	}
	m.mu.Unlock()

	if reuse != nil && !reuse.IsClosed() {
		return reuse, nil
	}
	w, err := newViewerWindow(m, settings, keys, cb)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.windows = append(m.windows, w)
	m.mu.Unlock()
	return w, nil
}

func (m *Manager) removeWindow(target *Window) {
	if m == nil || target == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, w := range m.windows {
		if w == target {
			m.windows = append(m.windows[:i], m.windows[i+1:]...)
			break
		}
	}
}

func (m *Manager) CloseAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	wins := append([]*Window(nil), m.windows...)
	m.windows = nil
	m.mu.Unlock()
	for _, w := range wins {
		w.Close()
	}
}
