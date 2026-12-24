package export

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"SnipGlyph/internal/imgcodec"
	"SnipGlyph/internal/native"
	"SnipGlyph/internal/save"
)

// OutputPolicy controls where compressed batch outputs are written.
type OutputPolicy uint8

const (
	PolicySuffix      OutputPolicy = iota // Same folder with suffix (e.g. foo_min.png)
	PolicyOutputDir                       // Dedicated output folder preserving relative tree
	PolicySafeReplace                     // Atomic overwrite + Recycle Bin backup + session Undo ledger
)

// TargetMode selects whether each file keeps its original format or converts to a unified target format.
type TargetMode uint8

const (
	TargetKeepOriginal TargetMode = iota // PNG->PNG, JPG->JPG, WebP->WebP, etc.
	TargetFixedFormat                    // Convert all files to ExportOpts.Format
)

// BatchConfig configures one batch compression run.
type BatchConfig struct {
	TargetMode   TargetMode
	ExportOpts   save.ExportOptions
	SkipIfLarger bool // Never-bloat guard: skip writing when output >= original size (same format)
	OutputPolicy OutputPolicy
	Suffix       string // Default "_min"
	OutputDir    string
	Concurrency  int // 0 = auto (clamped 1..8)
}

// DefaultBatchConfig returns safe high-ROI defaults for batch compression.
func DefaultBatchConfig() BatchConfig {
	opts := save.PresetOptions(save.PresetLosslessArchive)
	opts.MaxThreads = 1
	return BatchConfig{
		TargetMode:   TargetKeepOriginal,
		ExportOpts:   opts,
		SkipIfLarger: true,
		OutputPolicy: PolicySuffix,
		Suffix:       "_min",
	}
}

// ItemStatus tracks per-file progress in the batch queue.
type ItemStatus uint8

const (
	StatusPending ItemStatus = iota
	StatusRunning
	StatusDone
	StatusSkippedLarger
	StatusError
	StatusCanceled
)

// BatchItem represents one queued image file in the batch output panel.
type BatchItem struct {
	ID         int64
	Path       string
	RootDir    string // Non-empty when added from a directory walk; used to preserve subtree in PolicyOutputDir
	OrigSize   int64
	Width      int
	Height     int
	Format     string
	Status     ItemStatus
	OutPath    string
	BackupPath string // Set during PolicySafeReplace so inline Before/After compare reads the original backup
	OutSize    int64
	ElapsedMs  int64
	Err        string
}

// BatchStats aggregates live KPI metrics for the header progress bar.
type BatchStats struct {
	Total      int
	Completed  int
	Done       int
	Skipped    int
	Failed     int
	OrigBytes  int64
	OutBytes   int64
	SavedBytes int64
	SavedPct   float64
	Running    bool
	Paused     bool
	UndoCount  int
}

type undoEntry struct {
	origPath   string
	backupPath string
	outPath    string
}

// IsCompressibleImage reports whether path has an image extension supported for batch compression.
func IsCompressibleImage(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".bmp", ".tif", ".tiff", ".qoi", ".avif", ".jxl", ".heic", ".heif", ".tga", ".ico":
		return true
	default:
		return false
	}
}

func targetFormatFor(srcPath string, cfg BatchConfig) save.Format {
	if cfg.TargetMode == TargetFixedFormat && cfg.ExportOpts.Format != "" {
		return cfg.ExportOpts.Format
	}
	switch strings.ToLower(filepath.Ext(srcPath)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".qoi", ".tif", ".tiff", ".bmp":
		return save.FormatFromExt(srcPath)
	}
	// Modern/exotic inputs (AVIF/JXL/HEIC/TGA/ICO) default to configured format or PNG lossless.
	if cfg.ExportOpts.Format != "" {
		return cfg.ExportOpts.Format
	}
	return save.FormatPNG
}

// BatchEngine runs concurrent bounded batch image compression with pause/resume/cancel
// and session-scoped atomic rollback for Safe Replace operations.
type BatchEngine struct {
	mu         sync.Mutex
	version    atomic.Uint64
	nextID     int64
	items      []BatchItem
	pathSet    map[string]bool
	running    bool
	undoing    bool
	closed     bool
	paused     atomic.Bool
	pauseMu    sync.Mutex
	pauseCnd   *sync.Cond
	cancelFn   context.CancelFunc
	runDone    chan struct{}
	undoDone   chan struct{}
	claimedOut map[string]struct{}

	backupDir string
	undoStack []undoEntry
	lastOut   string
}

// NewBatchEngine creates an idle BatchEngine.
func NewBatchEngine() *BatchEngine {
	e := &BatchEngine{
		pathSet: make(map[string]bool),
	}
	e.pauseCnd = sync.NewCond(&e.pauseMu)
	return e
}

// Version returns a monotonic counter bumped on every queue/state mutation (for zero-clone UI caching).
func (e *BatchEngine) Version() uint64 {
	if e == nil {
		return 0
	}
	return e.version.Load()
}

// Close cancels any active batch run, waits for in-flight workers/undo to finish, and removes session backups.
func (e *BatchEngine) Close() {
	e.mu.Lock()
	e.closed = true
	cancel := e.cancelFn
	rDone := e.runDone
	uDone := e.undoDone
	e.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	e.Resume()
	if rDone != nil {
		<-rDone
	}
	if uDone != nil {
		<-uDone
	}

	e.mu.Lock()
	bdir := e.backupDir
	e.backupDir = ""
	e.undoStack = nil
	e.version.Add(1)
	e.mu.Unlock()
	if bdir != "" {
		_ = os.RemoveAll(bdir)
	}
}

// AddPaths adds files and recursively walks directories, returning how many new unique images were queued.
func (e *BatchEngine) AddPaths(paths []string) int {
	added := 0
	var toAdd []BatchItem

	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			continue
		}
		st, err := os.Stat(abs)
		if err != nil {
			continue
		}
		if st.IsDir() {
			root := abs
			_ = filepath.WalkDir(root, func(fp string, d fs.DirEntry, werr error) error {
				if werr != nil || d.IsDir() {
					return nil
				}
				if !IsCompressibleImage(fp) {
					return nil
				}
				info, ierr := d.Info()
				if ierr != nil || info.Size() <= 0 {
					return nil
				}
				toAdd = append(toAdd, BatchItem{
					Path:     fp,
					RootDir:  root,
					OrigSize: info.Size(),
					Format:   strings.ToUpper(strings.TrimPrefix(filepath.Ext(fp), ".")),
					Status:   StatusPending,
				})
				return nil
			})
		} else if IsCompressibleImage(abs) && st.Size() > 0 {
			toAdd = append(toAdd, BatchItem{
				Path:     abs,
				OrigSize: st.Size(),
				Format:   strings.ToUpper(strings.TrimPrefix(filepath.Ext(abs), ".")),
				Status:   StatusPending,
			})
		}
	}

	e.mu.Lock()
	for _, it := range toAdd {
		key := strings.ToLower(filepath.Clean(it.Path))
		if e.pathSet[key] {
			continue
		}
		e.pathSet[key] = true
		e.nextID++
		it.ID = e.nextID
		e.items = append(e.items, it)
		added++
	}
	if added > 0 {
		e.version.Add(1)
	}
	e.mu.Unlock()
	return added
}

// Remove deletes one queued item by ID (ignored while running).
func (e *BatchEngine) Remove(id int64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.running || e.undoing {
		return false
	}
	for i, it := range e.items {
		if it.ID == id {
			delete(e.pathSet, strings.ToLower(filepath.Clean(it.Path)))
			e.items = append(e.items[:i], e.items[i+1:]...)
			e.version.Add(1)
			return true
		}
	}
	return false
}

// Clear removes all items from the queue (ignored while running).
func (e *BatchEngine) Clear() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.running || e.undoing {
		return false
	}
	e.items = nil
	e.pathSet = make(map[string]bool)
	e.version.Add(1)
	return true
}

// ResetForRerun resets finished/errored items back to Pending so the user can tweak settings and re-run.
func (e *BatchEngine) ResetForRerun() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.running || e.undoing {
		return
	}
	for i := range e.items {
		e.items[i].Status = StatusPending
		e.items[i].OutPath = ""
		e.items[i].BackupPath = ""
		e.items[i].OutSize = 0
		e.items[i].ElapsedMs = 0
		e.items[i].Err = ""
	}
	e.version.Add(1)
}

// Items returns a snapshot copy of all batch items.
func (e *BatchEngine) Items() []BatchItem {
	e.mu.Lock()
	defer e.mu.Unlock()
	cp := make([]BatchItem, len(e.items))
	copy(cp, e.items)
	return cp
}

// LastOutputDir returns the most recently written output directory (for "打开输出目录").
func (e *BatchEngine) LastOutputDir() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.lastOut != "" {
		return e.lastOut
	}
	if len(e.items) > 0 {
		return filepath.Dir(e.items[0].Path)
	}
	return ""
}

// Stats returns aggregated KPI totals.
func (e *BatchEngine) Stats() BatchStats {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := BatchStats{
		Total:     len(e.items),
		Running:   e.running,
		Paused:    e.paused.Load(),
		UndoCount: len(e.undoStack),
	}
	var doneOrig, doneOut int64
	for _, it := range e.items {
		s.OrigBytes += it.OrigSize
		switch it.Status {
		case StatusDone:
			s.Done++
			s.Completed++
			s.OutBytes += it.OutSize
			doneOrig += it.OrigSize
			doneOut += it.OutSize
		case StatusSkippedLarger:
			s.Skipped++
			s.Completed++
			s.OutBytes += it.OrigSize
			doneOrig += it.OrigSize
			doneOut += it.OrigSize
		case StatusError:
			s.Failed++
			s.Completed++
			s.OutBytes += it.OrigSize
		case StatusCanceled:
			s.OutBytes += it.OrigSize
		}
	}
	if doneOrig > 0 {
		s.SavedBytes = doneOrig - doneOut
		s.SavedPct = float64(s.SavedBytes) / float64(doneOrig) * 100.0
	}
	return s
}

// Start launches the concurrent bounded batch compression run.
// onChange is invoked (throttled/per item transition) whenever UI state should refresh.
func (e *BatchEngine) Start(cfg BatchConfig, onChange func()) error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return errors.New("batch engine closed")
	}
	if e.running || e.undoing {
		e.mu.Unlock()
		return errors.New("batch already running")
	}
	if len(e.items) == 0 {
		e.mu.Unlock()
		return errors.New("no files in batch queue")
	}
	// Reset all non-pending items if user starts a fresh run with no pending items left.
	hasPending := false
	for _, it := range e.items {
		if it.Status == StatusPending {
			hasPending = true
			break
		}
	}
	if !hasPending {
		for i := range e.items {
			e.items[i].Status = StatusPending
			e.items[i].OutPath = ""
			e.items[i].BackupPath = ""
			e.items[i].OutSize = 0
			e.items[i].ElapsedMs = 0
			e.items[i].Err = ""
		}
	}
	indices := make([]int, 0, len(e.items))
	for i, it := range e.items {
		if it.Status == StatusPending {
			indices = append(indices, i)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	e.cancelFn = cancel
	e.runDone = done
	e.claimedOut = make(map[string]struct{}, len(indices))
	e.running = true
	e.paused.Store(false)
	e.version.Add(1)
	e.mu.Unlock()

	workers := cfg.Concurrency
	if workers <= 0 {
		workers = min(16, max(1, runtime.NumCPU()))
	}
	if workers > len(indices) {
		workers = len(indices)
	}
	// Always force single-threaded Rayon inside each outer worker so N workers = N cores cleanly.
	cfg.ExportOpts.MaxThreads = 1
	if cfg.Suffix == "" {
		cfg.Suffix = "_min"
	}

	jobs := make(chan int, len(indices))
	for _, idx := range indices {
		jobs <- idx
	}
	close(jobs)

	notify := func() {
		if onChange != nil {
			onChange()
		}
	}
	notify()

	go func() {
		defer func() {
			e.mu.Lock()
			e.running = false
			e.cancelFn = nil
			e.claimedOut = nil
			e.paused.Store(false)
			e.version.Add(1)
			e.mu.Unlock()
			close(done)
			notify()
		}()
		gate := newMemGate(recodeBudget())
		var wwg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wwg.Add(1)
			go func() {
				defer wwg.Done()
				for idx := range jobs {
					if !e.waitIfPaused(ctx) {
						e.markCanceled(idx)
						notify()
						continue
					}
					if ctx.Err() != nil {
						e.markCanceled(idx)
						notify()
						continue
					}
					e.processOne(ctx, idx, cfg, gate, notify)
				}
			}()
		}
		wwg.Wait()
	}()
	return nil
}

// Wait blocks until the current batch run completes.
func (e *BatchEngine) Wait() {
	e.mu.Lock()
	done := e.runDone
	e.mu.Unlock()
	if done != nil {
		<-done
	}
}

// Pause suspends dispatching new items until Resume or Cancel is called.
func (e *BatchEngine) Pause() {
	e.paused.Store(true)
	e.version.Add(1)
}

// Resume resumes a paused batch run.
func (e *BatchEngine) Resume() {
	e.pauseMu.Lock()
	e.paused.Store(false)
	e.pauseCnd.Broadcast()
	e.pauseMu.Unlock()
	e.version.Add(1)
}

// Cancel stops the active batch run cleanly.
func (e *BatchEngine) Cancel() {
	e.mu.Lock()
	fn := e.cancelFn
	e.mu.Unlock()
	if fn != nil {
		fn()
	}
	e.Resume()
}

func (e *BatchEngine) waitIfPaused(ctx context.Context) bool {
	if !e.paused.Load() {
		return ctx.Err() == nil
	}
	e.pauseMu.Lock()
	defer e.pauseMu.Unlock()
	for e.paused.Load() && ctx.Err() == nil {
		e.pauseCnd.Wait()
	}
	return ctx.Err() == nil
}

func (e *BatchEngine) markCanceled(idx int) {
	e.mu.Lock()
	if idx >= 0 && idx < len(e.items) && (e.items[idx].Status == StatusPending || e.items[idx].Status == StatusRunning) {
		e.items[idx].Status = StatusCanceled
		e.version.Add(1)
	}
	e.mu.Unlock()
}

func (e *BatchEngine) claimUniqueOutPath(cand string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.claimedOut == nil {
		e.claimedOut = make(map[string]struct{})
	}
	clean := filepath.Clean(cand)
	key := strings.ToLower(clean)
	if _, exists := e.claimedOut[key]; !exists {
		e.claimedOut[key] = struct{}{}
		return clean
	}
	ext := filepath.Ext(clean)
	base := strings.TrimSuffix(clean, ext)
	for i := 1; i < 10000; i++ {
		alt := fmt.Sprintf("%s_%d%s", base, i, ext)
		altKey := strings.ToLower(alt)
		if _, exists := e.claimedOut[altKey]; !exists {
			e.claimedOut[altKey] = struct{}{}
			return alt
		}
	}
	return clean
}

func (e *BatchEngine) ensureBackupDir() (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.backupDir != "" {
		return e.backupDir, nil
	}
	dir, err := os.MkdirTemp("", "snipglyph-batch-undo-*")
	if err != nil {
		return "", err
	}
	e.backupDir = dir
	return dir, nil
}

func (e *BatchEngine) computeOutPath(it BatchItem, dstFmt save.Format, cfg BatchConfig) (string, error) {
	ext := "." + string(dstFmt)
	baseName := filepath.Base(it.Path)
	stem := strings.TrimSuffix(baseName, filepath.Ext(baseName))

	switch cfg.OutputPolicy {
	case PolicySafeReplace:
		return filepath.Join(filepath.Dir(it.Path), stem+ext), nil

	case PolicyOutputDir:
		outRoot := strings.TrimSpace(cfg.OutputDir)
		if outRoot == "" {
			outRoot = filepath.Join(filepath.Dir(it.Path), "compressed")
		}
		if it.RootDir != "" {
			if rel, err := filepath.Rel(it.RootDir, filepath.Dir(it.Path)); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
				return filepath.Join(outRoot, rel, stem+ext), nil
			}
		}
		return filepath.Join(outRoot, stem+ext), nil

	default: // PolicySuffix
		return filepath.Join(filepath.Dir(it.Path), stem+cfg.Suffix+ext), nil
	}
}

func (e *BatchEngine) processOne(ctx context.Context, idx int, cfg BatchConfig, gate *memGate, notify func()) {
	e.mu.Lock()
	if idx < 0 || idx >= len(e.items) {
		e.mu.Unlock()
		return
	}
	e.items[idx].Status = StatusRunning
	e.items[idx].Err = ""
	e.version.Add(1)
	it := e.items[idx]
	e.mu.Unlock()
	notify()

	start := time.Now()
	raw, err := os.ReadFile(it.Path)
	if err != nil {
		e.finishErr(idx, err, start, notify)
		return
	}
	origSize := int64(len(raw))
	dstFmt := targetFormatFor(it.Path, cfg)
	srcExt := strings.ToLower(strings.TrimPrefix(filepath.Ext(it.Path), "."))
	sameFmt := (srcExt == string(dstFmt)) || (srcExt == "jpeg" && dstFmt == save.FormatJPG) || (srcExt == "tif" && dstFmt == save.FormatTIFF)

	opts := cfg.ExportOpts
	opts.Format = dstFmt
	opts.MaxThreads = 1
	// In TargetKeepOriginal mode, adjust format-specific Lossless flag coherently.
	if cfg.TargetMode == TargetKeepOriginal {
		switch dstFmt {
		case save.FormatJPG:
			opts.Lossless = false
		case save.FormatPNG:
			opts.Lossless = !opts.PNGQuantize
		case save.FormatQOI, save.FormatTIFF, save.FormatBMP:
			opts.Lossless = true
		}
	}

	var src save.ExportSource
	src.SourcePath = it.Path
	src.SourceSize = origSize

	// Fast zero-decode path for lossless PNG-to-PNG without resize or sRGB conversion.
	fastPNG := dstFmt == save.FormatPNG && opts.Lossless && !opts.PNGQuantize && opts.TargetKB <= 0 &&
		opts.ResizeW == 0 && opts.ResizeH == 0 && !opts.ConvertSRGB &&
		len(raw) >= 8 && raw[0] == 0x89 && raw[1] == 'P' && raw[2] == 'N' && raw[3] == 'G'

	pixels := int64(unknownPixels)
	probed, perr := imgcodec.ProbeBytes(ctx, raw, filepath.Ext(it.Path))
	if perr == nil {
		pixels = int64(probed.Width) * int64(probed.Height)
	}
	defer gate.enter(pixels * recodeBytesPerPixel)()
	if ctx.Err() != nil {
		e.markCanceled(idx)
		notify()
		return
	}

	imgW, imgH := probed.Width, probed.Height
	if fastPNG {
		src.SourceBytes = raw
	} else {
		nrgba, meta, derr := imgcodec.DecodeBytesNRGBA(ctx, raw, filepath.Ext(it.Path))
		if derr != nil || nrgba == nil {
			if derr == nil {
				derr = errors.New("decode returned empty image")
			}
			e.finishErr(idx, derr, start, notify)
			return
		}
		imgW, imgH = nrgba.Bounds().Dx(), nrgba.Bounds().Dy()
		src.Image = nrgba
		src.ICCProfile = meta.ICCProfile
	}

	res, err := save.Export(src, opts)
	if err != nil && fastPNG && errors.Is(err, native.ErrUnavailable) {
		// CGO=0 fallback: decode PNG bytes and re-encode via pure Go.
		if nrgba, meta, derr := imgcodec.DecodeBytesNRGBA(ctx, raw, filepath.Ext(it.Path)); derr == nil && nrgba != nil {
			imgW, imgH = nrgba.Bounds().Dx(), nrgba.Bounds().Dy()
			src.Image = nrgba
			src.ICCProfile = meta.ICCProfile
			src.SourceBytes = nil
			res, err = save.Export(src, opts)
		}
	}
	if err != nil {
		e.finishErr(idx, err, start, notify)
		return
	}
	if ctx.Err() != nil {
		e.markCanceled(idx)
		notify()
		return
	}

	outSize := int64(len(res.Data))
	// Never-bloat guard: skip writing when output didn't shrink for same-format compression.
	if cfg.SkipIfLarger && sameFmt && outSize >= origSize {
		e.mu.Lock()
		e.items[idx].OrigSize = origSize
		e.items[idx].Width = imgW
		e.items[idx].Height = imgH
		e.items[idx].OutSize = origSize
		e.items[idx].Status = StatusSkippedLarger
		e.items[idx].ElapsedMs = time.Since(start).Milliseconds()
		e.version.Add(1)
		e.mu.Unlock()
		notify()
		return
	}

	outPath, err := e.computeOutPath(it, dstFmt, cfg)
	if err != nil {
		e.finishErr(idx, err, start, notify)
		return
	}
	outPath = e.claimUniqueOutPath(outPath)

	var bakPath string
	if cfg.OutputPolicy == PolicySafeReplace {
		// Save a verbatim session backup copy BEFORE atomic overwrite so 1-click UndoAll works instantly.
		bdir, berr := e.ensureBackupDir()
		if berr != nil {
			e.finishErr(idx, berr, start, notify)
			return
		}
		var rnd [6]byte
		_, _ = rand.Read(rnd[:])
		bakPath = filepath.Join(bdir, fmt.Sprintf("%s_%s", hex.EncodeToString(rnd[:]), filepath.Base(it.Path)))
		if werr := os.WriteFile(bakPath, raw, 0o644); werr != nil {
			e.finishErr(idx, werr, start, notify)
			return
		}
		if werr := save.WriteFileAtomic(outPath, res.Data, true); werr != nil {
			_ = os.Remove(bakPath)
			e.finishErr(idx, werr, start, notify)
			return
		}
		// If format changed during replace (e.g. foo.png -> foo.webp), recycle the old original cleanly.
		if !strings.EqualFold(filepath.Clean(outPath), filepath.Clean(it.Path)) {
			_ = save.RecycleFile(it.Path)
		}
		e.mu.Lock()
		e.undoStack = append(e.undoStack, undoEntry{
			origPath:   it.Path,
			backupPath: bakPath,
			outPath:    outPath,
		})
		e.mu.Unlock()
	} else {
		written, werr := save.WriteBytes(outPath, res.Data, save.ConflictOverwrite, false)
		if werr != nil {
			e.finishErr(idx, werr, start, notify)
			return
		}
		outPath = written
	}

	e.mu.Lock()
	e.items[idx].OrigSize = origSize
	if res.Width > 0 {
		e.items[idx].Width = res.Width
		e.items[idx].Height = res.Height
	} else {
		e.items[idx].Width = imgW
		e.items[idx].Height = imgH
	}
	e.items[idx].OutPath = outPath
	e.items[idx].BackupPath = bakPath
	e.items[idx].OutSize = outSize
	e.items[idx].Status = StatusDone
	e.items[idx].ElapsedMs = time.Since(start).Milliseconds()
	e.lastOut = filepath.Dir(outPath)
	e.version.Add(1)
	e.mu.Unlock()
	notify()
}

func (e *BatchEngine) finishErr(idx int, err error, start time.Time, notify func()) {
	e.mu.Lock()
	if idx >= 0 && idx < len(e.items) {
		e.items[idx].Status = StatusError
		e.items[idx].Err = err.Error()
		e.items[idx].ElapsedMs = time.Since(start).Milliseconds()
		e.version.Add(1)
	}
	e.mu.Unlock()
	notify()
}

// UndoAll restores every file overwritten during PolicySafeReplace in reverse order.
func (e *BatchEngine) UndoAll() (int, error) {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return 0, errors.New("batch engine closed")
	}
	if e.running || e.undoing {
		e.mu.Unlock()
		return 0, errors.New("cannot undo while batch is running")
	}
	entries := append([]undoEntry(nil), e.undoStack...)
	e.undoStack = nil
	if len(entries) == 0 {
		e.mu.Unlock()
		return 0, nil
	}
	done := make(chan struct{})
	e.undoing = true
	e.undoDone = done
	e.version.Add(1)
	e.mu.Unlock()

	var failed []undoEntry
	defer func() {
		e.mu.Lock()
		if len(failed) > 0 {
			// Re-retain any failed entries in original chronological order so backups aren't lost.
			for i, j := 0, len(failed)-1; i < j; i, j = i+1, j-1 {
				failed[i], failed[j] = failed[j], failed[i]
			}
			e.undoStack = append(failed, e.undoStack...)
		}
		e.undoing = false
		e.version.Add(1)
		e.mu.Unlock()
		close(done)
	}()

	restored := 0
	var firstErr error
	for i := len(entries) - 1; i >= 0; i-- {
		ent := entries[i]
		origBytes, err := os.ReadFile(ent.backupPath)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			failed = append(failed, ent)
			continue
		}
		if err := save.WriteFileAtomic(ent.origPath, origBytes, false); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			failed = append(failed, ent)
			continue
		}
		// If replace converted extension (e.g. png -> webp), remove the converted output file.
		if !strings.EqualFold(filepath.Clean(ent.outPath), filepath.Clean(ent.origPath)) {
			_ = os.Remove(ent.outPath)
		}
		_ = os.Remove(ent.backupPath)
		restored++
	}
	return restored, firstErr
}
