package save

import (
	"SnipGlyph/internal/i18n"
	"encoding/json"
	"fmt"
	"image"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Trigger identifies which capture action invoked auto-save (all 7 triggers).
type Trigger string

const (
	TriggerCopy      Trigger = "copy"
	TriggerPin       Trigger = "pin"
	TriggerOCR       Trigger = "ocr"
	TriggerTranslate Trigger = "translate"
	TriggerSave      Trigger = "save"
	TriggerLongShot  Trigger = "longshot"
	TriggerEdit      Trigger = "edit"
)

// SizePreset is shared between Custom Screenshot (Alt+1) and the Modern Save Dialog.
type SizePreset struct {
	Title       string  `json:"title"`
	Description string  `json:"description,omitempty"`
	HasSize     bool    `json:"has_size"`
	Width       int     `json:"width,omitempty"`
	Height      int     `json:"height,omitempty"`
	LockAspect  bool    `json:"lock_aspect,omitempty"`
	HasPos      bool    `json:"has_pos,omitempty"`
	X           int     `json:"x,omitempty"`
	Y           int     `json:"y,omitempty"`
	DelaySec    float64 `json:"delay_sec,omitempty"`
}

// DefaultSizePresets returns 5 built-in screenshot/save size presets.
func DefaultSizePresets() []SizePreset {
	return []SizePreset{
		{Title: i18n.Tr("小红书笔记"), Description: i18n.Tr("3:4 竖版图文"), HasSize: true, Width: 1080, Height: 1440, LockAspect: true},
		{Title: i18n.Tr("短视频"), Description: i18n.Tr("9:16 竖屏封面"), HasSize: true, Width: 1080, Height: 1920, LockAspect: true},
		{Title: i18n.Tr("微信文章封面"), Description: i18n.Tr("2.35:1 公众号头图"), HasSize: true, Width: 900, Height: 383, LockAspect: true},
		{Title: i18n.Tr("哔哩哔哩视频封面"), Description: i18n.Tr("16:10 B站封面"), HasSize: true, Width: 1146, Height: 717, LockAspect: true},
		{Title: i18n.Tr("电商商品图"), Description: i18n.Tr("1:1 正方形主图"), HasSize: true, Width: 800, Height: 800, LockAspect: true},
	}
}

// AutoSaveConfig controls automatic saving and old-file cleanup.
type AutoSaveConfig struct {
	Enabled      bool
	PathTemplate string
	Conflict     ConflictPolicy
	CleanupDays  int // 0 disables cleanup; 1..365 cleans non-recursively by extension
	EnabledTypes map[Trigger]bool
	Quality      int
	WriteEXIF    bool
}

// AutoSaver deduplicates auto-saves within a single capture session ID.
type autoSaveFlight struct {
	done chan struct{}
	path string
	err  error
}

type AutoSaver struct {
	mu       sync.Mutex
	savedID  map[string]string
	inFlight map[string]*autoSaveFlight
}

// NewAutoSaver constructs a session-deduplicating AutoSaver.
func NewAutoSaver() *AutoSaver {
	return &AutoSaver{
		savedID:  make(map[string]string),
		inFlight: make(map[string]*autoSaveFlight),
	}
}

// MaybeSave writes img if cfg.Enabled and trigger is enabled, at most once per sessionID.
func (a *AutoSaver) MaybeSave(sessionID string, trig Trigger, img *image.NRGBA, meta Meta, cfg AutoSaveConfig) (string, error) {
	if !cfg.Enabled || img == nil {
		return "", nil
	}
	if cfg.EnabledTypes != nil && !cfg.EnabledTypes[trig] {
		return "", nil
	}
	var flight *autoSaveFlight
	if sessionID != "" {
		a.mu.Lock()
		if prev, ok := a.savedID[sessionID]; ok {
			a.mu.Unlock()
			return prev, nil
		}
		if a.inFlight == nil {
			a.inFlight = make(map[string]*autoSaveFlight)
		}
		if existing, ok := a.inFlight[sessionID]; ok {
			a.mu.Unlock()
			<-existing.done
			return existing.path, existing.err
		}
		flight = &autoSaveFlight{done: make(chan struct{})}
		a.inFlight[sessionID] = flight
		a.mu.Unlock()
	}

	finishFlight := func(path string, err error) (string, error) {
		if flight == nil {
			return path, err
		}
		a.mu.Lock()
		if err == nil && path != "" {
			if a.savedID == nil {
				a.savedID = make(map[string]string)
			}
			a.savedID[sessionID] = path
			if len(a.savedID) > 256 {
				for k := range a.savedID {
					if k != sessionID {
						delete(a.savedID, k)
						break
					}
				}
			}
		}
		delete(a.inFlight, sessionID)
		flight.path = path
		flight.err = err
		close(flight.done)
		a.mu.Unlock()
		return path, err
	}

	if meta.Width == 0 {
		meta.Width = img.Bounds().Dx()
	}
	if meta.Height == 0 {
		meta.Height = img.Bounds().Dy()
	}
	if meta.Now.IsZero() {
		meta.Now = time.Now()
	}

	tmpl := cfg.PathTemplate
	if tmpl == "" {
		tmpl = DefaultAutoSavePath()
	}
	target := ExpandTemplate(tmpl, meta, true)
	finalPath, err := WriteImage(target, img, FormatFromExt(target), EncodeOptions{
		Quality:   cfg.Quality,
		WriteEXIF: cfg.WriteEXIF,
		Now:       meta.Now,
	}, cfg.Conflict)
	if err != nil {
		return finishFlight("", err)
	}
	_ = recordAutoSavedFile(finalPath, meta.Now)

	if cfg.CleanupDays > 0 {
		root := autoSaveCleanupRoot(tmpl, finalPath)
		_ = CleanupOlderFilesTree(root, cfg.CleanupDays, meta.Now)
	}
	return finishFlight(finalPath, nil)
}

// CleanupOlderFiles removes files in dir (non-recursively) matching ext whose mtime is older than days.
const autoSaveManifestName = ".snipglyph_autosave_manifest.json"

var autoSaveManifestMu sync.Mutex

type autoSaveManifest struct {
	Files map[string]int64 `json:"files"`
}

func loadAutoSaveManifestLocked(dir string) (autoSaveManifest, error) {
	raw, err := os.ReadFile(filepath.Join(dir, autoSaveManifestName))
	if err != nil {
		return autoSaveManifest{}, err
	}
	var man autoSaveManifest
	if err := json.Unmarshal(raw, &man); err != nil {
		return autoSaveManifest{}, err
	}
	return man, nil
}

func writeAutoSaveManifestLocked(dir string, man autoSaveManifest) error {
	raw, err := json.Marshal(man)
	if err != nil {
		return err
	}
	dst := filepath.Join(dir, autoSaveManifestName)
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

func recordAutoSavedFile(finalPath string, savedAt time.Time) error {
	dir := filepath.Dir(finalPath)
	base := filepath.Base(finalPath)
	if dir == "" || base == "" || base == "." || base == autoSaveManifestName {
		return nil
	}
	if savedAt.IsZero() {
		savedAt = time.Now()
	}
	autoSaveManifestMu.Lock()
	defer autoSaveManifestMu.Unlock()

	man, err := loadAutoSaveManifestLocked(dir)
	if err != nil || man.Files == nil {
		man.Files = make(map[string]int64)
	}
	man.Files[base] = savedAt.Unix()
	return writeAutoSaveManifestLocked(dir, man)
}

// CleanupOlderFiles removes only files previously auto-saved by SnipGlyph in dir
// (tracked in .snipglyph_autosave_manifest.json) matching ext whose mtime is older than days.
// User files placed in the same folder are never touched.
func CleanupOlderFiles(dir, ext string, days int, now time.Time) error {
	if days <= 0 || dir == "" {
		return nil
	}
	autoSaveManifestMu.Lock()
	defer autoSaveManifestMu.Unlock()

	man, err := loadAutoSaveManifestLocked(dir)
	if err != nil || len(man.Files) == 0 {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	cutoff := now.Add(-time.Duration(days) * 24 * time.Hour)
	wantExt := strings.ToLower(ext)
	dirty := false
	for name := range man.Files {
		if name == "" || filepath.Base(name) != name || name == autoSaveManifestName {
			delete(man.Files, name)
			dirty = true
			continue
		}
		full := filepath.Join(dir, name)
		info, err := os.Stat(full)
		if os.IsNotExist(err) {
			delete(man.Files, name)
			dirty = true
			continue
		}
		if err != nil || info.IsDir() {
			continue
		}
		if wantExt != "" && wantExt != "*" && strings.ToLower(filepath.Ext(name)) != wantExt {
			continue
		}
		if info.ModTime().Before(cutoff) {
			if rmErr := os.Remove(full); rmErr == nil || os.IsNotExist(rmErr) {
				delete(man.Files, name)
				dirty = true
			}
		}
	}
	if dirty {
		return writeAutoSaveManifestLocked(dir, man)
	}
	return nil
}

// DefaultQuickSavePath returns the desktop Quick Save template.
func DefaultQuickSavePath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Desktop", DefaultFilenameTemplate)
}

// DefaultAutoSavePath returns the Pictures\SnipGlyphAutoSave template.
func DefaultAutoSavePath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Pictures", "SnipGlyphAutoSave", DefaultFilenameTemplate)
}

// DefaultQuickRecordPath returns the Videos MP4 template.
func DefaultQuickRecordPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Videos", "SnipGlyph_$yyyy-MM-dd_HH-mm-ss$.mp4")
}

// QuickSave writes img immediately using pathTemplate with no dialog.
func QuickSave(pathTemplate string, img *image.NRGBA, meta Meta, quality int, writeEXIF bool, conflict ConflictPolicy) (string, error) {
	if img == nil {
		return "", fmt.Errorf("nil image")
	}
	if meta.Width == 0 {
		meta.Width = img.Bounds().Dx()
	}
	if meta.Height == 0 {
		meta.Height = img.Bounds().Dy()
	}
	if meta.Now.IsZero() {
		meta.Now = time.Now()
	}
	if pathTemplate == "" {
		pathTemplate = DefaultQuickSavePath()
	}
	target := ExpandTemplate(pathTemplate, meta, true)
	return WriteImage(target, img, FormatFromExt(target), EncodeOptions{
		Quality:   quality,
		WriteEXIF: writeEXIF,
		Now:       meta.Now,
	}, conflict)
}

// autoSaveCleanupRoot derives the static directory prefix of tmpl before any
// dynamic `{...}` or `$...$` placeholders so cleanup covers date subdirectories
// (e.g. `{YYYY}/{MM}`) without ever escaping above the configured autosave root.
func autoSaveCleanupRoot(tmpl, finalPath string) string {
	fallback := filepath.Dir(finalPath)
	cleanTmpl := filepath.Clean(strings.TrimSpace(tmpl))
	if cleanTmpl == "" || cleanTmpl == "." {
		return fallback
	}
	dirPart := filepath.Dir(cleanTmpl)
	if dirPart == "" || dirPart == "." {
		return fallback
	}
	idx := strings.IndexAny(dirPart, "{$")
	if idx < 0 {
		return fallback
	}
	staticPrefix := strings.TrimRight(dirPart[:idx], `/\`)
	if staticPrefix == "" {
		return fallback
	}
	staticPrefix = filepath.Clean(staticPrefix)
	volRoot := filepath.VolumeName(staticPrefix) + string(os.PathSeparator)
	if staticPrefix == volRoot || staticPrefix == string(os.PathSeparator) || staticPrefix == "." {
		return fallback
	}
	// Verify finalPath actually resides inside staticPrefix.
	rel, err := filepath.Rel(staticPrefix, fallback)
	if err != nil || strings.HasPrefix(rel, "..") {
		return fallback
	}
	return staticPrefix
}

// CleanupOlderFilesTree walks rootDir and cleans all expired SnipGlyph-tracked
// auto-saved files (across all image extensions) recorded in any
// `.snipglyph_autosave_manifest.json` beneath rootDir. Untracked user files are never touched.
func CleanupOlderFilesTree(rootDir string, days int, now time.Time) error {
	if days <= 0 || rootDir == "" {
		return nil
	}
	var firstErr error
	_ = filepath.WalkDir(rootDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if d.Name() == autoSaveManifestName {
			if cErr := CleanupOlderFiles(filepath.Dir(path), "*", days, now); cErr != nil && firstErr == nil {
				firstErr = cErr
			}
		}
		return nil
	})
	return firstErr
}
