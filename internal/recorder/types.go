package recorder

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Mode selects Normal (playback & non-destructive editing) vs Quick Record (direct MP4).
type Mode int

const (
	ModeNormal Mode = iota
	ModeQuickMP4
)

// QualityPreset maps to H.264 target bitrate tiers (Light / Standard / Original).
type QualityPreset int

const (
	QualityLight QualityPreset = iota
	QualityStandard
	QualityOriginal
)

// BitrateBps returns an appropriate H.264 bitrate for width x height x fps.
func (q QualityPreset) BitrateBps(w, h, fps int) uint32 {
	pixelsPerSec := float64(max(1, w*h)) * float64(max(5, fps))
	bpp := 0.14 // Standard
	switch q {
	case QualityLight:
		bpp = 0.07
	case QualityOriginal:
		bpp = 0.30
	}
	br := uint32(pixelsPerSec * bpp)
	if br < 800_000 {
		br = 800_000
	}
	if br > 35_000_000 {
		br = 35_000_000
	}
	return br
}

// ToolbarOverlapMode controls how the recording HUD behaves when overlapping the capture region.
type ToolbarOverlapMode int

const (
	ToolbarOverlapAsk ToolbarOverlapMode = iota
	ToolbarOverlapAlwaysShow
	ToolbarOverlapAlwaysHide
)

// ExportFormat selects the rendered video/animation output container.
type ExportFormat string

const (
	FormatMP4  ExportFormat = "mp4"
	FormatGIF  ExportFormat = "gif"
	FormatWebP ExportFormat = "webp"
)

// Canonical PCM format shared by WASAPI system loopback, microphone, mixer, and Media Foundation AAC.
const (
	AudioSampleRate = 48000
	AudioChannels   = 2
	AudioBits       = 16
)

// Config defines recording session settings matching standard/3.7 defaults.
type Config struct {
	Mode              Mode
	FPS               int // 5, 16, 24 (default), 30, 60
	DelaySec          int // 0, 1, 2, 3, 5, 10
	Quality           QualityPreset
	RecordSystemAudio bool
	RecordMic         bool
	RecordInputEvents bool
	UseHardwareAccel  bool // Windows default false (with TestHardwareAccel probe)
	ToolbarOverlap    ToolbarOverlapMode
	RecoveryRootDir   string
	QuickOutputPath   string
	Webcam            WebcamConfig
	SystemGain        float64 // 0 means default 1.0 (0 dB); range 0.063..15.85 (-24..+24 dB)
	MicGain           float64 // 0 means default 1.0 (0 dB); range 0.063..15.85 (-24..+24 dB)
	FollowMouse       bool    // smooth dead-zone camera tracking for small recording regions
}

// DefaultConfig returns recording defaults.
func DefaultConfig() Config {
	return Config{
		Mode:              ModeNormal,
		FPS:               24,
		DelaySec:          0,
		Quality:           QualityStandard,
		RecordSystemAudio: false, // sound is opt-in: a recording never picks up audio unasked
		RecordMic:         false,
		RecordInputEvents: true,
		UseHardwareAccel:  false,
		ToolbarOverlap:    ToolbarOverlapAlwaysHide,
	}
}

// InputEventKind distinguishes mouse movement, clicks, wheel scrolls, and keystrokes.
type InputEventKind uint8

const (
	EventMouseMove InputEventKind = iota
	EventMouseDown
	EventMouseUp
	EventMouseWheel
	EventKeyDown
)

// KeyCategory classifies recorded keystrokes so playback can toggle each category independently.
type KeyCategory uint8

const (
	KeyCatChar KeyCategory = iota
	KeyCatModifier
	KeyCatCombo
	KeyCatOther
)

// InputEvent is a non-destructive timestamped mouse or keyboard event recorded alongside frames.
type InputEvent struct {
	TimestampMs int64          `json:"ts_ms"`
	Kind        InputEventKind `json:"kind"`
	X           int            `json:"x,omitempty"`      // Relative to capture rect left
	Y           int            `json:"y,omitempty"`      // Relative to capture rect top
	Button      uint8          `json:"button,omitempty"` // 1=Left, 2=Right, 3=Middle
	WheelDelta  int            `json:"wheel,omitempty"`
	VK          uint32         `json:"vk,omitempty"`
	KeyLabel    string         `json:"key,omitempty"`
	KeyCat      KeyCategory    `json:"cat,omitempty"`
}

// ProgressStyle controls the playback/export timeline overlay.
type ProgressStyle int

const (
	ProgressNone ProgressStyle = iota
	ProgressBar
	ProgressText
	ProgressBoth
)

// WebcamConfig controls one of up to 2 optional PiP webcam overlays.
type WebcamConfig struct {
	Enabled     bool        `json:"enabled"`
	DeviceIndex int         `json:"device_index"`
	Circle      bool        `json:"circle"`
	X           int         `json:"x"`
	Y           int         `json:"y"`
	Width       int         `json:"width"`
	Height      int         `json:"height"`
	BorderWidth int         `json:"border_width"`
	BorderColor color.NRGBA `json:"border_color"`
	RotateDeg   int         `json:"rotate_deg"` // 0, 90, 180, 270
	MirrorH     bool        `json:"mirror_h"`
	MirrorV     bool        `json:"mirror_v,omitempty"`
}

// DefaultWebcamConfig returns a privacy-first (disabled) PiP webcam placement in the
// bottom-right corner of a recording region.
func DefaultWebcamConfig(regionW, regionH int) WebcamConfig {
	side := clampInt(min(regionW, regionH)/4, 96, 220)
	if side < 50 {
		side = 50
	}
	margin := 16
	x := max(0, regionW-side-margin)
	y := max(0, regionH-side-margin)
	return WebcamConfig{
		Enabled:     false,
		DeviceIndex: 0,
		Circle:      true,
		X:           x,
		Y:           y,
		Width:       side,
		Height:      side,
		BorderWidth: 3,
		BorderColor: color.NRGBA{R: 255, G: 255, B: 255, A: 235},
		RotateDeg:   0,
		MirrorH:     true,
		MirrorV:     false,
	}
}

// EffectiveGain resolves a stored Config gain (where 0 means neutral 1.0) into linear scale.
func EffectiveGain(g float64) float64 {
	if g <= 0 {
		return 1.0
	}
	if g < 0.063 {
		return 0.063
	}
	if g > 15.85 {
		return 15.85
	}
	return g
}

// GainDBToLinear converts decibels in [-24, +24] to a linear amplitude factor.
func GainDBToLinear(db float64) float64 {
	if db < -24 {
		db = -24
	}
	if db > 24 {
		db = 24
	}
	return mathPow10(db / 20.0)
}

// LinearToGainDB converts a linear amplitude factor to decibels clamped to [-24, +24].
func LinearToGainDB(lin float64) float64 {
	lin = EffectiveGain(lin)
	db := 20.0 * mathLog10(lin)
	if db < -24 {
		return -24
	}
	if db > 24 {
		return 24
	}
	return db
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// OverlayStyle configures non-destructive mouse, keystroke, progress, and dual-webcam overlays.
type OverlayStyle struct {
	ShowCursor        bool
	CursorScale       float64 // 0.5.. 3.0
	ShowClickRipple   bool
	SimplifyMouseAnim bool
	SmoothCursor      bool

	ShowKeys        bool
	ShowKeyChar     bool
	ShowKeyModifier bool
	ShowKeyCombo    bool
	ShowKeyOther    bool
	KeyHistoryCount int // 1..10, default 5
	KeyDurationSec  int // 1..10, default 2
	KeyMergeChars   int // 1..50, default 5

	Progress ProgressStyle
	Webcams  [2]WebcamConfig
}

// DefaultOverlayStyle returns default non-destructive overlay settings.
func DefaultOverlayStyle() OverlayStyle {
	return OverlayStyle{
		ShowCursor:      true,
		CursorScale:     1.0,
		ShowClickRipple: true,
		SmoothCursor:    true,
		ShowKeys:        true,
		ShowKeyChar:     true,
		ShowKeyModifier: true,
		ShowKeyCombo:    true,
		ShowKeyOther:    true,
		KeyHistoryCount: 5,
		KeyDurationSec:  2,
		KeyMergeChars:   5,
		Progress:        ProgressNone,
	}
}

// CropInsets defines 4-edge spatial cropping in pixels from each side of the recorded frame.
type CropInsets struct {
	Left   int `json:"left"`
	Top    int `json:"top"`
	Right  int `json:"right"`
	Bottom int `json:"bottom"`
}

// EditParams captures all non-destructive adjustments configured in the Playback & Edit window.
type EditParams struct {
	TrimStartMs         int64
	TrimEndMs           int64 // 0 = full duration
	Crop                CropInsets
	Speed               float64 // 0.2.. 2.0 (default 1.0)
	SystemGain          float64 // 0.0.. 2.0 (default 1.0)
	SystemMuted         bool
	MicGain             float64 // 0.0.. 2.0 (default 1.0)
	MicMuted            bool
	SeparateAudioTracks bool // export System Audio and Mic as 2 independent MP4 AAC streams
	Quality             QualityPreset
	UseHardwareAccel    bool
	Overlay             OverlayStyle
}

// DefaultEditParams returns non-destructive neutral defaults.
func DefaultEditParams(durationMs int64) EditParams {
	return EditParams{
		TrimStartMs: 0,
		TrimEndMs:   durationMs,
		Speed:       1.0,
		SystemGain:  1.0,
		MicGain:     1.0,
		Quality:     QualityStandard,
		Overlay:     DefaultOverlayStyle(),
	}
}

// FrameIndexEntry locates one zlib-compressed NRGBA frame inside `frames.zbin`.
type FrameIndexEntry struct {
	TimestampMs int64 `json:"ts_ms"`
	Offset      int64 `json:"offset"`
	Length      int64 `json:"length"`
	OriginX     int   `json:"ox,omitempty"`
	OriginY     int   `json:"oy,omitempty"`
}

// SessionManifest is written incrementally so crashed recordings can be recovered on next launch.
type SessionManifest struct {
	ID             string            `json:"id"`
	CreatedAt      time.Time         `json:"created_at"`
	Width          int               `json:"width"`
	Height         int               `json:"height"`
	FPS            int               `json:"fps"`
	DurationMs     int64             `json:"duration_ms"`
	RecordingEnded bool              `json:"recording_ended,omitempty"`
	Completed      bool              `json:"completed"`
	HasSysAudio    bool              `json:"has_sys_audio"`
	HasMicAudio    bool              `json:"has_mic_audio"`
	Frames         []FrameIndexEntry `json:"frames"`
}

// SessionArchive stores a recorded session on disk (compressed frames + dual PCM tracks + events.json)
// allowing instant scrubbing, non-destructive editing, and crash recovery.
type countWriter struct {
	w io.Writer
	n int64
}

func (cw *countWriter) Write(p []byte) (int, error) {
	k, err := cw.w.Write(p)
	cw.n += int64(k)
	return k, err
}

type SessionArchive struct {
	mu       sync.Mutex
	Dir      string
	Manifest SessionManifest
	Events   []InputEvent

	frameFile *os.File
	writeBuf  *bufio.Writer
	writeOff  int64
	indexFile *os.File
	indexBuf  *bufio.Writer
	zw        *zlib.Writer
	lastPix   []byte
	packBuf   []byte

	readFile    *os.File
	readRefs    int
	readBuf     *bufio.Reader
	zr          io.ReadCloser
	lastReadOff int64
	lastReadLen int64
	lastReadPix []byte
}

// CreateArchive initializes a new disk-backed recording archive inside `rootDir`.
func CreateArchive(rootDir string, width, height, fps int) (*SessionArchive, error) {
	if rootDir == "" {
		rootDir = filepath.Join(os.TempDir(), "snipglyph_recordings")
	}
	id := fmt.Sprintf("rec_%d", time.Now().UnixNano())
	dir := filepath.Join(rootDir, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.Create(filepath.Join(dir, "frames.zbin"))
	if err != nil {
		return nil, err
	}
	idxF, err := os.Create(filepath.Join(dir, "frames.idx"))
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	a := &SessionArchive{
		Dir: dir,
		Manifest: SessionManifest{
			ID:        id,
			CreatedAt: time.Now(),
			Width:     width,
			Height:    height,
			FPS:       max(5, fps),
		},
		frameFile:   f,
		writeBuf:    bufio.NewWriterSize(f, 128*1024),
		indexFile:   idxF,
		indexBuf:    bufio.NewWriterSize(idxF, 4096),
		lastReadOff: -1,
	}
	_ = a.SaveCheckpoint()
	return a, nil
}

// AppendFrame compresses and appends a captured NRGBA frame at `tsMs` reusing
// the session's zlib.Writer, and deduplicates consecutive identical frames by
// pointing the new FrameIndexEntry at the previous {Offset, Length} with zero
// zlib CPU work and zero disk bytes written.
func (a *SessionArchive) AppendFrame(tsMs int64, img *image.NRGBA) error {
	return a.AppendFrameAt(tsMs, img, 0, 0)
}

// AppendFrameAt records a frame along with its virtual-screen capture origin (for follow-mouse panning).
func (a *SessionArchive) AppendFrameAt(tsMs int64, img *image.NRGBA, originX, originY int) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.frameFile == nil || img == nil {
		return nil
	}
	w, h := a.Manifest.Width, a.Manifest.Height
	needBytes := w * h * 4
	if needBytes <= 0 {
		return nil
	}

	var pix []byte
	b := img.Bounds()
	if img.Stride == w*4 && b.Min.X == img.Rect.Min.X && b.Min.Y == img.Rect.Min.Y && len(img.Pix) >= needBytes {
		pix = img.Pix[:needBytes]
	} else {
		if cap(a.packBuf) < needBytes {
			a.packBuf = make([]byte, needBytes)
		}
		pix = a.packBuf[:needBytes]
		copyH := min(h, b.Dy())
		rowBytes := min(w, b.Dx()) * 4
		for y := 0; y < copyH; y++ {
			so := (b.Min.Y-img.Rect.Min.Y+y)*img.Stride + (b.Min.X-img.Rect.Min.X)*4
			copy(pix[y*w*4:y*w*4+rowBytes], img.Pix[so:so+rowBytes])
		}
	}

	if n := len(a.Manifest.Frames); n > 0 && len(a.lastPix) == needBytes && bytes.Equal(pix, a.lastPix) {
		prev := a.Manifest.Frames[n-1]
		ent := FrameIndexEntry{
			TimestampMs: tsMs,
			Offset:      prev.Offset,
			Length:      prev.Length,
			OriginX:     originX,
			OriginY:     originY,
		}
		a.Manifest.Frames = append(a.Manifest.Frames, ent)
		if tsMs > a.Manifest.DurationMs {
			a.Manifest.DurationMs = tsMs
		}
		_ = a.appendIndexLocked(ent)
		return nil
	}

	if a.writeBuf == nil {
		off, err := a.frameFile.Seek(0, io.SeekEnd)
		if err != nil {
			return err
		}
		a.writeOff = off
		a.writeBuf = bufio.NewWriterSize(a.frameFile, 128*1024)
	}
	cw := countWriter{w: a.writeBuf}
	if a.zw == nil {
		zw, err := zlib.NewWriterLevel(&cw, zlib.BestSpeed)
		if err != nil {
			return err
		}
		a.zw = zw
	} else {
		a.zw.Reset(&cw)
	}
	if _, err := a.zw.Write(pix); err != nil {
		_ = a.zw.Close()
		return err
	}
	if err := a.zw.Close(); err != nil {
		return err
	}
	if err := a.writeBuf.Flush(); err != nil {
		return err
	}

	if cap(a.lastPix) < needBytes {
		a.lastPix = make([]byte, needBytes)
	} else {
		a.lastPix = a.lastPix[:needBytes]
	}
	copy(a.lastPix, pix)

	off := a.writeOff
	a.writeOff += cw.n
	ent := FrameIndexEntry{
		TimestampMs: tsMs,
		Offset:      off,
		Length:      cw.n,
		OriginX:     originX,
		OriginY:     originY,
	}
	a.Manifest.Frames = append(a.Manifest.Frames, ent)
	if tsMs > a.Manifest.DurationMs {
		a.Manifest.DurationMs = tsMs
	}
	_ = a.appendIndexLocked(ent)
	return nil
}

func (a *SessionArchive) PinReader() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.readFile == nil {
		rf, err := os.Open(filepath.Join(a.Dir, "frames.zbin"))
		if err != nil {
			return err
		}
		a.readFile = rf
	}
	a.readRefs++
	return nil
}

func (a *SessionArchive) UnpinReader() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.readRefs > 0 {
		a.readRefs--
	}
	if a.readRefs == 0 {
		if a.zr != nil {
			_ = a.zr.Close()
			a.zr = nil
		}
		if a.readFile != nil {
			_ = a.readFile.Close()
			a.readFile = nil
		}
		a.lastReadPix = nil
		a.lastReadOff = -1
		a.lastReadLen = 0
	}
}

// ReadFrame decodes frame index `idx` from disk into a fresh *image.NRGBA.
func (a *SessionArchive) ReadFrame(idx int) (*image.NRGBA, int64, error) {
	return a.ReadFrameInto(idx, nil)
}

// ReadFrameInto decodes frame index `idx` into `dst` (reusing `dst` if dimensions match,
// reusing the archive's `zlib.Resetter` decompressor, and serving deduplicated identical
// frames directly from `lastReadPix` with zero disk I/O or zlib inflate).
func (a *SessionArchive) ReadFrameInto(idx int, dst *image.NRGBA) (*image.NRGBA, int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if idx < 0 || idx >= len(a.Manifest.Frames) {
		return nil, 0, fmt.Errorf("recorder: frame index %d out of range", idx)
	}
	ent := a.Manifest.Frames[idx]
	w, h := a.Manifest.Width, a.Manifest.Height
	needBytes := w * h * 4
	if dst == nil || dst.Bounds().Dx() != w || dst.Bounds().Dy() != h || dst.Stride != w*4 {
		dst = image.NewNRGBA(image.Rect(0, 0, w, h))
	}

	if ent.Offset == a.lastReadOff && ent.Length == a.lastReadLen && len(a.lastReadPix) == needBytes {
		copy(dst.Pix[:needBytes], a.lastReadPix)
		return dst, ent.TimestampMs, nil
	}

	f := a.frameFile
	if f == nil {
		f = a.readFile
	}
	if f == nil {
		opened, err := os.Open(filepath.Join(a.Dir, "frames.zbin"))
		if err != nil {
			return nil, 0, err
		}
		defer opened.Close()
		f = opened
	}
	sr := io.NewSectionReader(f, ent.Offset, ent.Length)
	if a.readBuf == nil {
		a.readBuf = bufio.NewReaderSize(sr, 32*1024)
	} else {
		a.readBuf.Reset(sr)
	}
	if a.zr == nil {
		zr, err := zlib.NewReader(a.readBuf)
		if err != nil {
			return nil, 0, err
		}
		a.zr = zr
	} else if resetter, ok := a.zr.(zlib.Resetter); ok {
		if err := resetter.Reset(a.readBuf, nil); err != nil {
			return nil, 0, err
		}
	} else {
		_ = a.zr.Close()
		zr, err := zlib.NewReader(a.readBuf)
		if err != nil {
			return nil, 0, err
		}
		a.zr = zr
	}

	if _, err := io.ReadFull(a.zr, dst.Pix[:needBytes]); err != nil {
		return nil, 0, err
	}
	if cap(a.lastReadPix) < needBytes {
		a.lastReadPix = make([]byte, needBytes)
	} else {
		a.lastReadPix = a.lastReadPix[:needBytes]
	}
	copy(a.lastReadPix, dst.Pix[:needBytes])
	a.lastReadOff = ent.Offset
	a.lastReadLen = ent.Length
	return dst, ent.TimestampMs, nil
}

// FrameIndexAtMs returns the closest frame index at or before `tsMs`.
func (a *SessionArchive) FrameIndexAtMs(tsMs int64) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := len(a.Manifest.Frames)
	if n == 0 {
		return -1
	}
	i := sort.Search(n, func(k int) bool { return a.Manifest.Frames[k].TimestampMs > tsMs })
	if i == 0 {
		return 0
	}
	return i - 1
}

// Stats returns a thread-safe snapshot of the recorded duration and frame count.
func (a *SessionArchive) Stats() (durationMs int64, frameCount int) {
	if a == nil {
		return 0, 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.Manifest.DurationMs, len(a.Manifest.Frames)
}

// SetRecordingEnded marks that active frame capture has ended while keeping the archive recoverable until exported or discarded.
func (a *SessionArchive) SetRecordingEnded(ended bool) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.Manifest.RecordingEnded = ended
	a.mu.Unlock()
}

// MarkCompleted marks the session as exported or explicitly discarded so crash-recovery scanning skips it.
func (a *SessionArchive) MarkCompleted() error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	a.Manifest.RecordingEnded = true
	a.Manifest.Completed = true
	a.mu.Unlock()
	return a.SaveManifest()
}

// SystemAudioPath returns the disk path of the system loopback PCM file.
func (a *SessionArchive) SystemAudioPath() string { return filepath.Join(a.Dir, "system.pcm") }

// MicAudioPath returns the disk path of the microphone PCM file.
func (a *SessionArchive) MicAudioPath() string { return filepath.Join(a.Dir, "mic.pcm") }

// SaveManifest writes `manifest.json` and `events.json` for crash recovery.
const frameIndexRecordSize = 24

func (a *SessionArchive) appendIndexLocked(ent FrameIndexEntry) error {
	if a.Dir == "" {
		return nil
	}
	if a.indexFile == nil {
		f, err := os.OpenFile(filepath.Join(a.Dir, "frames.idx"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return err
		}
		a.indexFile = f
		a.indexBuf = bufio.NewWriterSize(f, 4096)
	}
	var rec [frameIndexRecordSize]byte
	binary.LittleEndian.PutUint64(rec[0:8], uint64(ent.TimestampMs))
	binary.LittleEndian.PutUint64(rec[8:16], uint64(ent.Offset))
	binary.LittleEndian.PutUint64(rec[16:24], uint64(ent.Length))
	_, err := a.indexBuf.Write(rec[:])
	return err
}

// FlushIndex flushes newly appended 24-byte frame index records to `frames.idx` in O(1) time.
func (a *SessionArchive) FlushIndex() error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.indexBuf != nil {
		return a.indexBuf.Flush()
	}
	return nil
}

func writeRecorderFileAtomic(dst string, data []byte) error {
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

func (a *SessionArchive) hasCompleteIndexJournalLocked() bool {
	if a.Dir == "" {
		return false
	}
	wantBytes := int64(len(a.Manifest.Frames)) * frameIndexRecordSize
	if wantBytes == 0 {
		_, err := os.Stat(filepath.Join(a.Dir, "frames.idx"))
		return err == nil
	}
	info, err := os.Stat(filepath.Join(a.Dir, "frames.idx"))
	return err == nil && info.Size() >= wantBytes
}

// SaveCheckpoint flushes `frames.idx` and atomically writes the lightweight `manifest.json` header
// (omitting the frame list when `frames.idx` holds the journal) so live recording never rewrites O(N) JSON.
func (a *SessionArchive) SaveCheckpoint() error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	if a.indexBuf != nil {
		_ = a.indexBuf.Flush()
	}
	man := a.Manifest
	if a.hasCompleteIndexJournalLocked() {
		man.Frames = nil
	}
	dir := a.Dir
	a.mu.Unlock()

	raw, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		return err
	}
	return writeRecorderFileAtomic(filepath.Join(dir, "manifest.json"), raw)
}

// SaveManifest atomically writes `manifest.json` and `events.json` for crash recovery.
func (a *SessionArchive) SaveManifest() error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	if a.indexBuf != nil {
		_ = a.indexBuf.Flush()
	}
	man := a.Manifest
	if a.hasCompleteIndexJournalLocked() {
		man.Frames = nil
	} else {
		man.Frames = append([]FrameIndexEntry(nil), a.Manifest.Frames...)
	}
	evs := append([]InputEvent(nil), a.Events...)
	dir := a.Dir
	a.mu.Unlock()

	raw, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		return err
	}
	if err := writeRecorderFileAtomic(filepath.Join(dir, "manifest.json"), raw); err != nil {
		return err
	}
	evRaw, err := json.Marshal(evs)
	if err != nil {
		return err
	}
	return writeRecorderFileAtomic(filepath.Join(dir, "events.json"), evRaw)
}

// Close closes the open frame file handle without deleting the archive (call Cleanup to delete).
func (a *SessionArchive) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	var firstErr error
	if a.writeBuf != nil {
		if err := a.writeBuf.Flush(); err != nil && firstErr == nil {
			firstErr = err
		}
		a.writeBuf = nil
	}
	if a.indexBuf != nil {
		if err := a.indexBuf.Flush(); err != nil && firstErr == nil {
			firstErr = err
		}
		a.indexBuf = nil
	}
	a.zw = nil
	a.lastPix = nil
	a.packBuf = nil
	a.lastReadPix = nil
	a.lastReadOff = -1
	a.lastReadLen = 0
	if a.zr != nil {
		_ = a.zr.Close()
		a.zr = nil
	}
	if a.frameFile != nil {
		if err := a.frameFile.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		a.frameFile = nil
	}
	if a.indexFile != nil {
		if err := a.indexFile.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		a.indexFile = nil
	}
	if a.readFile != nil {
		if err := a.readFile.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		a.readFile = nil
	}
	a.readRefs = 0
	return firstErr
}

// Cleanup closes and deletes the temporary recording archive directory.
func (a *SessionArchive) Cleanup() error {
	_ = a.Close()
	if a.Dir != "" {
		return os.RemoveAll(a.Dir)
	}
	return nil
}

// OpenArchive reloads a persisted recording session (e.g., after crash recovery).
func OpenArchive(dir string) (*SessionArchive, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, err
	}
	var man SessionManifest
	if err := json.Unmarshal(raw, &man); err != nil {
		return nil, err
	}
	if idxRaw, err := os.ReadFile(filepath.Join(dir, "frames.idx")); err == nil && len(idxRaw) >= frameIndexRecordSize {
		n := len(idxRaw) / frameIndexRecordSize
		frames := make([]FrameIndexEntry, 0, n)
		for i := 0; i < n; i++ {
			rec := idxRaw[i*frameIndexRecordSize : (i+1)*frameIndexRecordSize]
			ts := int64(binary.LittleEndian.Uint64(rec[0:8]))
			off := int64(binary.LittleEndian.Uint64(rec[8:16]))
			length := int64(binary.LittleEndian.Uint64(rec[16:24]))
			if off < 0 || length < 0 {
				break
			}
			frames = append(frames, FrameIndexEntry{
				TimestampMs: ts,
				Offset:      off,
				Length:      length,
			})
		}
		if len(frames) >= len(man.Frames) {
			man.Frames = frames
			if len(frames) > 0 && frames[len(frames)-1].TimestampMs > man.DurationMs {
				man.DurationMs = frames[len(frames)-1].TimestampMs
			}
		}
	}
	var evs []InputEvent
	if evRaw, err := os.ReadFile(filepath.Join(dir, "events.json")); err == nil {
		_ = json.Unmarshal(evRaw, &evs)
	}
	return &SessionArchive{
		Dir:         dir,
		Manifest:    man,
		Events:      evs,
		lastReadOff: -1,
	}, nil
}

// ListRecoverableSessions returns archive directories under `rootDir` that have recorded frames.
func ListRecoverableSessions(rootDir string) []string {
	entries, err := os.ReadDir(rootDir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(rootDir, e.Name())
		if a, err := OpenArchive(dir); err == nil && !a.Manifest.Completed && len(a.Manifest.Frames) > 0 {
			out = append(out, dir)
		}
	}
	return out
}

func mathPow10(x float64) float64 { return math.Pow(10, x) }
func mathLog10(x float64) float64 { return math.Log10(x) }
