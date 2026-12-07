package longshot

import (
	"bufio"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Direction selects vertical (top-to-bottom) or horizontal (left-to-right) stitching.
type Direction int

const (
	DirVertical Direction = iota
	DirHorizontal
)

func (d Direction) String() string {
	if d == DirHorizontal {
		return "horizontal"
	}
	return "vertical"
}

// EntryBehavior controls what happens immediately after entering long-screenshot mode.
type EntryBehavior int

const (
	EntryVertical EntryBehavior = iota
	EntryHorizontal
	EntryManual
	EntryStartStopButtons
)

// Limits matching standard long-screenshot specifications.
const (
	UltraLongThresholdPx = 29000
	MaxPNGDimensionPx    = 2000000
	MaxJPGDimensionPx    = 65000
)

var (
	// ErrUltraLongSaveOnly is returned when ExportImage is called in ultra-long mode (>29,000 px).
	ErrUltraLongSaveOnly = errors.New("longshot: canvas exceeds 29,000 px (ultra-long save-only mode)")
	// ErrDimensionLimit is returned when output exceeds format limits (PNG 2,000,000 px, JPG 65,000 px).
	ErrDimensionLimit = errors.New("longshot: canvas exceeds format dimension limit")
)

// Config controls the stitching engine and live capture behavior.
type Config struct {
	Direction          Direction
	EntryBehavior      EntryBehavior
	AutoTrim           bool // Reverse scroll automatically trims excess tail (free in SnipGlyph)
	UltraLongThreshold int  // Defaults to UltraLongThresholdPx (29,000)
	SingleKeyShortcuts bool // Enable A/J/K/L/E single-key shortcuts
	ExcludeToolbarWDA  bool // SetWindowDisplayAffinity(WDA_EXCLUDEFROMCAPTURE) on own HUD
	ScrollbarMarginPx  int  // Pixels ignored along scrollbar edge during matching (default 18)
	MinConfidence      float64
	TempDir            string // Optional directory for ultra-long spill file
}

// DefaultConfig returns sensible defaults matching standard.
func DefaultConfig() Config {
	return Config{
		Direction:          DirVertical,
		EntryBehavior:      EntryVertical,
		AutoTrim:           true,
		UltraLongThreshold: UltraLongThresholdPx,
		SingleKeyShortcuts: true,
		ExcludeToolbarWDA:  true,
		ScrollbarMarginPx:  18,
		MinConfidence:      0.84,
	}
}

// MatchResult describes the outcome of feeding a new viewport frame into the Stitcher.
type MatchResult struct {
	Matched      bool    // False if alignment failed (user scrolled too fast / non-overlapping)
	Changed      bool    // True if canvas grew, shrank (auto-trim), or viewport moved
	Delta        int     // Positive = forward scroll, Negative = reverse scroll
	Confidence   float64 // 0..1 similarity score
	ViewportPos  int     // Current viewport start coordinate along the stitch axis (for green preview rect)
	ViewportLen  int     // Viewport size along the stitch axis
	TotalLen     int     // Current total length along the stitch axis
	UltraLong    bool    // True once TotalLen > UltraLongThreshold
	FailMessage  string  // Dismissible hint when !Matched
}

// Stitcher incrementally stitches viewport frames along DirVertical or DirHorizontal,
// automatically ignoring static sticky headers/footers and scrollbars, tracking the live
// viewport position for preview highlighting, supporting reverse auto-trim, J/K manual
// trimming, and streaming disk spillover above 29,000 px.
type Stitcher struct {
	mu sync.Mutex

	cfg Config

	// Fixed cross-axis dimension (width for vertical, height for horizontal) and viewport main-axis length.
	crossLen    int
	viewportLen int

	// Sticky header/footer margins detected across frames so fixed navbars don't duplicate.
	stickyHead int
	stickyTail int

	// Active in-memory canvas along the main axis.
	// In normal mode, spilledLen == 0 and active holds the entire stitched image.
	// In ultra-long mode, spilledLen pixels at the head live on disk in spillFile (raw NRGBA rows/cols)
	// and active holds the remaining tail starting at coordinate spilledLen.
	spilledLen int
	spillFile  *os.File
	spillPath  string

	// Row-major NRGBA buffer for vertical mode (stride = crossLen*4, length = activeLen*crossLen*4).
	// For horizontal mode we store transposed (columns stored sequentially: each "line" is crossLen*4 bytes)
	// so both directions share identical O(1) slice append/truncate and streaming disk spillover!
	activePix []byte
	activeLen int

	// Head trim offset applied logically via J key (in pixels from start of spilled+active).
	headTrim int

	// Last captured frame (transposed into canonical axis: mainLen = viewportLen, cross = crossLen).
	lastFrame []byte
	// Position of the live viewport within the total [0.. spilledLen+activeLen) coordinate space.
	viewportPos int

	frameCount int
	failStreak int
}

// NewStitcher constructs a new incremental long-screenshot stitcher.
func NewStitcher(cfg Config) *Stitcher {
	if cfg.UltraLongThreshold <= 0 {
		cfg.UltraLongThreshold = UltraLongThresholdPx
	}
	if cfg.ScrollbarMarginPx < 0 {
		cfg.ScrollbarMarginPx = 0
	}
	if cfg.MinConfidence <= 0 || cfg.MinConfidence > 1 {
		cfg.MinConfidence = 0.84
	}
	return &Stitcher{cfg: cfg}
}

// Close releases any temporary ultra-long spill file on disk.
func (s *Stitcher) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closeSpillLocked()
}

func (s *Stitcher) closeSpillLocked() error {
	var err error
	if s.spillFile != nil {
		err = s.spillFile.Close()
		s.spillFile = nil
	}
	if s.spillPath != "" {
		_ = os.Remove(s.spillPath)
		s.spillPath = ""
	}
	s.spilledLen = 0
	return err
}

// Reset clears the accumulated canvas and temp files (`L` key).
func (s *Stitcher) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.closeSpillLocked()
	s.crossLen = 0
	s.viewportLen = 0
	s.stickyHead = 0
	s.stickyTail = 0
	s.activePix = nil
	s.activeLen = 0
	s.headTrim = 0
	s.lastFrame = nil
	s.viewportPos = 0
	s.frameCount = 0
	s.failStreak = 0
}

// SetDirection switches stitching direction and resets accumulated content.
func (s *Stitcher) SetDirection(dir Direction) {
	s.mu.Lock()
	s.cfg.Direction = dir
	s.mu.Unlock()
	s.Reset()
}

// SetAutoTrim toggles reverse-scroll auto-trimming live.
func (s *Stitcher) SetAutoTrim(on bool) {
	s.mu.Lock()
	s.cfg.AutoTrim = on
	s.mu.Unlock()
}

// Direction returns the configured stitching axis.
func (s *Stitcher) Direction() Direction {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.Direction
}

// Dimensions returns current stitched output (width, height) in pixels.
func (s *Stitcher) Dimensions() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := s.logicalLenLocked()
	if s.cfg.Direction == DirHorizontal {
		return total, s.crossLen
	}
	return s.crossLen, total
}

// IsUltraLong reports whether the stitched image has crossed the 29,000 px save-only threshold.
func (s *Stitcher) IsUltraLong() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.logicalLenLocked() > s.cfg.UltraLongThreshold
}

func (s *Stitcher) rawTotalLenLocked() int {
	return s.spilledLen + s.activeLen
}

func (s *Stitcher) logicalLenLocked() int {
	n := s.rawTotalLenLocked() - s.headTrim
	if n < 0 {
		return 0
	}
	return n
}

// Feed incorporates a newly captured viewport frame into the stitched canvas.
func (s *Stitcher) Feed(frame *image.NRGBA) MatchResult {
	s.mu.Lock()
	defer s.mu.Unlock()

	if frame == nil || frame.Bounds().Dx() < 8 || frame.Bounds().Dy() < 8 {
		return MatchResult{Matched: false, FailMessage: "无效画面"}
	}

	canon, mainLen, crossLen := canonicalizeFrame(frame, s.cfg.Direction)

	// First frame seeds the canvas.
	if s.frameCount == 0 || s.crossLen != crossLen || s.viewportLen != mainLen {
		_ = s.closeSpillLocked()
		s.crossLen = crossLen
		s.viewportLen = mainLen
		s.stickyHead = 0
		s.stickyTail = 0
		s.headTrim = 0
		s.activePix = append([]byte(nil), canon...)
		s.activeLen = mainLen
		s.lastFrame = append([]byte(nil), canon...)
		s.viewportPos = 0
		s.frameCount = 1
		s.failStreak = 0
		return MatchResult{
			Matched:     true,
			Changed:     true,
			Delta:       0,
			Confidence:  1.0,
			ViewportPos: 0,
			ViewportLen: mainLen,
			TotalLen:    mainLen,
			UltraLong:   mainLen > s.cfg.UltraLongThreshold,
		}
	}

	lineStride := crossLen * 4
	scrollMargin := s.cfg.ScrollbarMarginPx
	if scrollMargin > crossLen/4 {
		scrollMargin = 0
	}
	matchCross := crossLen - scrollMargin

	// 1. Check if frame is practically unchanged from previous frame.
	if sameSim := bandSimilarity(s.lastFrame, canon, 0, 0, mainLen, crossLen, matchCross); sameSim > 0.996 {
		return MatchResult{
			Matched:     true,
			Changed:     false,
			Delta:       0,
			Confidence:  sameSim,
			ViewportPos: max(0, s.viewportPos-s.headTrim),
			ViewportLen: mainLen,
			TotalLen:    s.logicalLenLocked(),
			UltraLong:   s.logicalLenLocked() > s.cfg.UltraLongThreshold,
		}
	}

	// 2. Detect static sticky header / footer strips between previous frame and current frame.
	// Pixels that are virtually identical at the exact same screen Y while the interior moved are sticky bars.
	detHead, detTail := detectStickyMargins(s.lastFrame, canon, mainLen, crossLen, matchCross)
	// Keep sticky detection conservative (max 25% of viewport each).
	if detHead > s.stickyHead && detHead <= mainLen/4 {
		s.stickyHead = detHead
	}
	if detTail > s.stickyTail && detTail <= mainLen/4 {
		s.stickyTail = detTail
	}
	innerStart := s.stickyHead
	innerEnd := mainLen - s.stickyTail
	if innerEnd-innerStart < max(16, mainLen/4) {
		innerStart = 0
		innerEnd = mainLen
	}
	innerLen := innerEnd - innerStart

	// 3. Build search window inside activePix around the current viewportPos.
	// We search both forward (delta > 0, overlap with tail of active) and backward (delta < 0, earlier canvas).
	relVP := s.viewportPos - s.spilledLen
	if relVP < 0 {
		relVP = 0
	}

	bestDelta := 0
	bestConf := -1.0

	// Search candidates in activePix: where does canon[innerStart:innerEnd] match in activePix?
	// Candidate placement `pos` in activePix means canon[0] aligns with activePix[pos - innerStart],
	// so viewportStart = spilledLen + (pos - innerStart), and delta = viewportStart - s.viewportPos.
	// To find forward scrolls beyond the current end of activePix, we match the TOP portion of
	// canon[innerStart:] against the TAIL of activePix (overlap >= minOverlap).
	minOverlap := max(16, innerLen/5)
	if minOverlap > innerLen {
		minOverlap = innerLen
	}

	// Precompute 1D row/line signatures for fast coarse filtering.
	frameSig := computeLineSignatures(canon, mainLen, crossLen, matchCross)
	activeSig := computeLineSignatures(s.activePix, s.activeLen, crossLen, matchCross)

	// Search range for `candVP` (position of frame line 0 inside activePix):
	// Backward search: up to 3 viewports before relVP.
	minCandVP := max(0, relVP-mainLen*3)
	// Forward search: up to activeLen - innerStart - minOverlap (so at least minOverlap lines overlap active tail).
	maxCandVP := s.activeLen - innerStart - minOverlap
	if maxCandVP < minCandVP {
		maxCandVP = minCandVP
	}

	// Coarse pass (step 2 lines) using 1D signatures.
	type candidate struct {
		vp    int
		score float64
	}
	var topCands [8]candidate
	topCount := 0
	insertCand := func(vp int, score float64) {
		if topCount < len(topCands) {
			topCands[topCount] = candidate{vp: vp, score: score}
			topCount++
		} else {
			minIdx := 0
			for i := 1; i < topCount; i++ {
				if topCands[i].score < topCands[minIdx].score {
					minIdx = i
				}
			}
			if score > topCands[minIdx].score {
				topCands[minIdx] = candidate{vp: vp, score: score}
			}
		}
	}

	for candVP := minCandVP; candVP <= maxCandVP; candVP += 2 {
		ovStart := innerStart
		ovEnd := innerEnd
		if candVP+ovEnd > s.activeLen {
			ovEnd = s.activeLen - candVP
		}
		ovLen := ovEnd - ovStart
		if ovLen < minOverlap {
			continue
		}
		// Compare against interior of activePix (also excluding stickyTail of the very end if appending).
		if candVP+ovEnd > s.activeLen-s.stickyTail && candVP > relVP {
			// Trim overlap end so we don't compare moving content against the sticky footer baked at active tail.
			adjEnd := (s.activeLen - s.stickyTail) - candVP
			if adjEnd-ovStart >= minOverlap {
				ovEnd = adjEnd
				ovLen = ovEnd - ovStart
			}
		}
		sigSim := compareSignatures(activeSig, frameSig, candVP+ovStart, ovStart, ovLen)
		if sigSim >= 0.72 {
			insertCand(candVP, sigSim)
		}
	}

	// Fine pass: refine +/- 2 lines around each top coarse candidate using full 2D pixel comparison.
	checked := make(map[int]struct{}, 48)
	for i := 0; i < topCount; i++ {
		base := topCands[i].vp
		for candVP := max(minCandVP, base-2); candVP <= min(maxCandVP, base+2); candVP++ {
			if _, ok := checked[candVP]; ok {
				continue
			}
			checked[candVP] = struct{}{}
			ovStart := innerStart
			ovEnd := innerEnd
			if candVP+ovEnd > s.activeLen {
				ovEnd = s.activeLen - candVP
			}
			if candVP+ovEnd > s.activeLen-s.stickyTail && candVP > relVP {
				adjEnd := (s.activeLen - s.stickyTail) - candVP
				if adjEnd-ovStart >= minOverlap {
					ovEnd = adjEnd
				}
			}
			ovLen := ovEnd - ovStart
			if ovLen < minOverlap {
				continue
			}
			sim := bandSimilarity(s.activePix, canon, candVP+ovStart, ovStart, ovLen, crossLen, matchCross)
			if sim > bestConf {
				bestConf = sim
				bestDelta = (s.spilledLen + candVP) - s.viewportPos
			}
		}
	}

	if bestConf < s.cfg.MinConfidence {
		s.failStreak++
		return MatchResult{
			Matched:     false,
			Changed:     false,
			Delta:       0,
			Confidence:  max(0, bestConf),
			ViewportPos: max(0, s.viewportPos-s.headTrim),
			ViewportLen: mainLen,
			TotalLen:    s.logicalLenLocked(),
			UltraLong:   s.logicalLenLocked() > s.cfg.UltraLongThreshold,
			FailMessage: "拼接匹配失败，请往回滚动直到绿框重新出现",
		}
	}

	s.failStreak = 0
	newVP := s.viewportPos + bestDelta
	if newVP < 0 {
		newVP = 0
	}
	s.viewportPos = newVP
	s.lastFrame = append(s.lastFrame[:0], canon...)
	s.frameCount++

	changed := bestDelta != 0
	relNewVP := newVP - s.spilledLen

	// Forward extension beyond current canvas tail!
	neededActiveLen := relNewVP + mainLen
	if neededActiveLen > s.activeLen {
		// Replace the old stickyTail region at the previous tail with the fresh interior lines from canon,
		// then append the new tail including canon's footer.
		writeFromInFrame := s.activeLen - s.stickyTail - relNewVP
		if writeFromInFrame < innerStart {
			writeFromInFrame = innerStart
		}
		if writeFromInFrame < 0 {
			writeFromInFrame = 0
		}
		writeDstLine := relNewVP + writeFromInFrame
		if writeDstLine < 0 {
			writeDstLine = 0
		}
		// Ensure activePix capacity for neededActiveLen lines.
		neededBytes := neededActiveLen * lineStride
		if cap(s.activePix) < neededBytes {
			newCap := max(neededBytes, len(s.activePix)*2)
			grown := make([]byte, neededBytes, newCap)
			copy(grown, s.activePix)
			s.activePix = grown
		} else {
			s.activePix = s.activePix[:neededBytes]
		}
		copy(s.activePix[writeDstLine*lineStride:neededActiveLen*lineStride], canon[writeFromInFrame*lineStride:mainLen*lineStride])
		s.activeLen = neededActiveLen
		changed = true

		// Check if we crossed UltraLongThreshold and need to spill oldest lines to disk.
		if s.logicalLenLocked() > s.cfg.UltraLongThreshold {
			_ = s.spillExcessLocked()
		}
	} else if bestDelta < 0 && s.cfg.AutoTrim {
		// Reverse scroll with AutoTrim enabled: trim canvas tail back to the current viewport bottom!
		trimTo := relNewVP + mainLen
		if trimTo < s.activeLen && trimTo >= mainLen {
			s.activeLen = trimTo
			s.activePix = s.activePix[:s.activeLen*lineStride]
			// Restore current frame's bottom footer cleanly.
			if s.stickyTail > 0 && s.activeLen >= s.stickyTail {
				copy(s.activePix[(s.activeLen-s.stickyTail)*lineStride:], canon[(mainLen-s.stickyTail)*lineStride:])
			}
			changed = true
		}
	}

	total := s.logicalLenLocked()
	return MatchResult{
		Matched:     true,
		Changed:     changed,
		Delta:       bestDelta,
		Confidence:  bestConf,
		ViewportPos: max(0, s.viewportPos-s.headTrim),
		ViewportLen: mainLen,
		TotalLen:    total,
		UltraLong:   total > s.cfg.UltraLongThreshold,
	}
}

// TrimHead trims `px` pixels from the top (vertical) or left (horizontal) edge (`J` key).
func (s *Stitcher) TrimHead(px int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if px <= 0 || s.logicalLenLocked() <= 16 {
		return false
	}
	maxTrim := s.logicalLenLocked() - 16
	if px > maxTrim {
		px = maxTrim
	}
	s.headTrim += px
	return true
}

// TrimTail trims `px` pixels from the bottom (vertical) or right (horizontal) edge (`K` key).
func (s *Stitcher) TrimTail(px int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if px <= 0 || s.logicalLenLocked() <= 16 {
		return false
	}
	// Only trim within active in-memory tail (or clamp to spilledLen+16).
	minActive := max(16, s.headTrim-s.spilledLen+16)
	if s.activeLen <= minActive {
		return false
	}
	if px > s.activeLen-minActive {
		px = s.activeLen - minActive
	}
	s.activeLen -= px
	s.activePix = s.activePix[:s.activeLen*s.crossLen*4]
	if s.viewportPos+s.viewportLen > s.rawTotalLenLocked() {
		s.viewportPos = max(s.headTrim, s.rawTotalLenLocked()-s.viewportLen)
	}
	return true
}

// spillExcessLocked writes finalized oldest lines to the spill temp file so RAM stays bounded
// in ultra-long mode (>29,000 px), while keeping at least 4 viewports in activePix for matching.
func (s *Stitcher) spillExcessLocked() error {
	keepLines := max(s.viewportLen*4, 2048)
	if s.activeLen <= keepLines+512 {
		return nil
	}
	toSpill := s.activeLen - keepLines
	if s.spillFile == nil {
		dir := s.cfg.TempDir
		if dir == "" {
			dir = os.TempDir()
		}
		f, err := os.CreateTemp(dir, "snipglyph-longshot-*.raw")
		if err != nil {
			return err
		}
		s.spillFile = f
		s.spillPath = f.Name()
	}
	lineStride := s.crossLen * 4
	spillBytes := toSpill * lineStride
	if _, err := s.spillFile.Seek(0, io.SeekEnd); err != nil {
		return err
	}
	if _, err := s.spillFile.Write(s.activePix[:spillBytes]); err != nil {
		return err
	}
	copy(s.activePix, s.activePix[spillBytes:s.activeLen*lineStride])
	s.activeLen -= toSpill
	s.activePix = s.activePix[:s.activeLen*lineStride]
	s.spilledLen += toSpill
	return nil
}

// ExportImage materializes the stitched canvas as an *image.NRGBA.
// Returns ErrUltraLongSaveOnly if the canvas exceeds UltraLongThresholdPx.
func (s *Stitcher) ExportImage() (*image.NRGBA, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := s.logicalLenLocked()
	if total <= 0 || s.crossLen <= 0 {
		return nil, errors.New("longshot: empty canvas")
	}
	if total > s.cfg.UltraLongThreshold || s.spilledLen > 0 {
		return nil, ErrUltraLongSaveOnly
	}
	src := s.activePix[s.headTrim*s.crossLen*4 : s.activeLen*s.crossLen*4]
	return decanonicalize(src, total, s.crossLen, s.cfg.Direction), nil
}

// PreviewThumbnail generates a downscaled preview image (fit within maxW x maxH) together with
// the scaled viewport highlight rectangle (green box) for the live side preview window.
func (s *Stitcher) PreviewThumbnail(maxW, maxH int) (*image.NRGBA, image.Rectangle) {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := s.logicalLenLocked()
	if total <= 0 || s.crossLen <= 0 || maxW <= 0 || maxH <= 0 {
		return nil, image.Rectangle{}
	}
	var imgW, imgH int
	if s.cfg.Direction == DirHorizontal {
		imgW, imgH = total, s.crossLen
	} else {
		imgW, imgH = s.crossLen, total
	}
	scale := math.Min(float64(maxW)/float64(imgW), float64(maxH)/float64(imgH))
	if scale > 1.0 {
		scale = 1.0
	}
	tw := max(1, int(math.Round(float64(imgW)*scale)))
	th := max(1, int(math.Round(float64(imgH)*scale)))
	out := image.NewNRGBA(image.Rect(0, 0, tw, th))
	lineStride := s.crossLen * 4
	rowBuf := make([]byte, lineStride)

	readLine := func(logicalIdx int) []byte {
		rawIdx := s.headTrim + logicalIdx
		if rawIdx < s.spilledLen && s.spillFile != nil {
			off := int64(rawIdx) * int64(lineStride)
			if _, err := s.spillFile.ReadAt(rowBuf, off); err == nil {
				return rowBuf
			}
			return rowBuf
		}
		actIdx := rawIdx - s.spilledLen
		if actIdx >= 0 && actIdx < s.activeLen {
			return s.activePix[actIdx*lineStride : (actIdx+1)*lineStride]
		}
		return rowBuf
	}

	if s.cfg.Direction == DirVertical {
		for y := 0; y < th; y++ {
			srcLine := min(total-1, int(float64(y)/scale))
			line := readLine(srcLine)
			for x := 0; x < tw; x++ {
				sx := min(s.crossLen-1, int(float64(x)/scale))
				copy(out.Pix[y*out.Stride+x*4:y*out.Stride+x*4+4], line[sx*4:sx*4+4])
			}
		}
		vpY0 := int(math.Round(float64(max(0, s.viewportPos-s.headTrim)) * scale))
		vpY1 := int(math.Round(float64(min(total, max(0, s.viewportPos-s.headTrim)+s.viewportLen)) * scale))
		return out, image.Rect(0, vpY0, tw, max(vpY0+2, vpY1))
	}

	// Horizontal mode.
	for x := 0; x < tw; x++ {
		srcLine := min(total-1, int(float64(x)/scale))
		line := readLine(srcLine)
		for y := 0; y < th; y++ {
			sy := min(s.crossLen-1, int(float64(y)/scale))
			copy(out.Pix[y*out.Stride+x*4:y*out.Stride+x*4+4], line[sy*4:sy*4+4])
		}
	}
	vpX0 := int(math.Round(float64(max(0, s.viewportPos-s.headTrim)) * scale))
	vpX1 := int(math.Round(float64(min(total, max(0, s.viewportPos-s.headTrim)+s.viewportLen)) * scale))
	return out, image.Rect(vpX0, 0, max(vpX0+2, vpX1), th)
}

// SaveToFile writes the stitched result to PNG or JPEG, supporting streaming ultra-long exports
// (PNG up to 2,000,000 px, JPG up to 65,000 px) without loading the entire canvas into RAM.
func (s *Stitcher) SaveToFile(path string, jpgQuality int) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	total := s.logicalLenLocked()
	if total <= 0 || s.crossLen <= 0 {
		return errors.New("longshot: nothing captured to save")
	}
	ext := strings.ToLower(filepath.Ext(path))
	isJPG := ext == ".jpg" || ext == ".jpeg"

	if isJPG {
		if total > MaxJPGDimensionPx || s.crossLen > MaxJPGDimensionPx {
			return fmt.Errorf("%w: JPEG max dimension is %d px (got %dx%d)", ErrDimensionLimit, MaxJPGDimensionPx, total, s.crossLen)
		}
	} else {
		if total > MaxPNGDimensionPx || s.crossLen > MaxPNGDimensionPx {
			return fmt.Errorf("%w: PNG max dimension is %d px (got %dx%d)", ErrDimensionLimit, MaxPNGDimensionPx, total, s.crossLen)
		}
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(f, 256*1024)

	var srcImg image.Image
	if s.spilledLen == 0 {
		raw := s.activePix[s.headTrim*s.crossLen*4 : s.activeLen*s.crossLen*4]
		srcImg = decanonicalize(raw, total, s.crossLen, s.cfg.Direction)
	} else {
		blockLines := 1
		if s.cfg.Direction == DirHorizontal {
			blockLines = 256
		}
		srcImg = &streamingStitchImage{
			s:          s,
			total:      total,
			crossLen:   s.crossLen,
			dir:        s.cfg.Direction,
			lineStride: s.crossLen * 4,
			blockLines: blockLines,
			cacheStart: -1,
			cacheBuf:   make([]byte, s.crossLen*4*blockLines),
		}
	}

	var encErr error
	if isJPG {
		if jpgQuality <= 0 || jpgQuality > 100 {
			jpgQuality = 92
		}
		encErr = jpeg.Encode(bw, srcImg, &jpeg.Options{Quality: jpgQuality})
	} else {
		enc := &png.Encoder{CompressionLevel: png.BestSpeed}
		encErr = enc.Encode(bw, srcImg)
	}
	flushErr := bw.Flush()
	closeErr := f.Close()
	if encErr != nil {
		_ = os.Remove(path)
		return encErr
	}
	if flushErr != nil {
		return flushErr
	}
	return closeErr
}

// streamingStitchImage adapts spilled disk rows + active memory tail as an image.Image
// so standard Go encoders can stream arbitrarily tall PNGs (up to 2,000,000 px) with O(1) RAM.
type streamingStitchImage struct {
	s          *Stitcher
	total      int
	crossLen   int
	dir        Direction
	lineStride int
	blockLines int
	cacheStart int
	cacheCount int
	cacheBuf   []byte
}

func (m *streamingStitchImage) ColorModel() color.Model { return color.NRGBAModel }

func (m *streamingStitchImage) Bounds() image.Rectangle {
	if m.dir == DirHorizontal {
		return image.Rect(0, 0, m.total, m.crossLen)
	}
	return image.Rect(0, 0, m.crossLen, m.total)
}

func (m *streamingStitchImage) At(x, y int) color.Color {
	return m.NRGBAAt(x, y)
}

func (m *streamingStitchImage) NRGBAAt(x, y int) color.NRGBA {
	mainIdx, crossIdx := y, x
	if m.dir == DirHorizontal {
		mainIdx, crossIdx = x, y
	}
	if mainIdx < 0 || mainIdx >= m.total || crossIdx < 0 || crossIdx >= m.crossLen {
		return color.NRGBA{}
	}
	rawIdx := m.s.headTrim + mainIdx
	if rawIdx < m.s.spilledLen && m.s.spillFile != nil {
		if m.cacheStart < 0 || rawIdx < m.cacheStart || rawIdx >= m.cacheStart+m.cacheCount {
			bl := max(1, m.blockLines)
			start := (rawIdx / bl) * bl
			cnt := min(bl, m.s.spilledLen-start)
			_, _ = m.s.spillFile.ReadAt(m.cacheBuf[:cnt*m.lineStride], int64(start)*int64(m.lineStride))
			m.cacheStart = start
			m.cacheCount = cnt
		}
		o := (rawIdx-m.cacheStart)*m.lineStride + crossIdx*4
		return color.NRGBA{R: m.cacheBuf[o], G: m.cacheBuf[o+1], B: m.cacheBuf[o+2], A: m.cacheBuf[o+3]}
	}
	actIdx := rawIdx - m.s.spilledLen
	if actIdx < 0 || actIdx >= m.s.activeLen {
		return color.NRGBA{}
	}
	o := actIdx*m.lineStride + crossIdx*4
	p := m.s.activePix
	return color.NRGBA{R: p[o], G: p[o+1], B: p[o+2], A: p[o+3]}
}

// ---------- Canonical Axis Helpers & Fast Matching Primitives ----------

func canonicalizeFrame(img *image.NRGBA, dir Direction) (pix []byte, mainLen, crossLen int) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if dir == DirVertical {
		out := make([]byte, w*h*4)
		for y := 0; y < h; y++ {
			copy(out[y*w*4:(y+1)*w*4], img.Pix[y*img.Stride:y*img.Stride+w*4])
		}
		return out, h, w
	}
	// Horizontal: transpose so each column x becomes a contiguous "line" of height h.
	out := make([]byte, w*h*4)
	for x := 0; x < w; x++ {
		dstLine := x * h * 4
		for y := 0; y < h; y++ {
			so := y*img.Stride + x*4
			do := dstLine + y*4
			out[do] = img.Pix[so]
			out[do+1] = img.Pix[so+1]
			out[do+2] = img.Pix[so+2]
			out[do+3] = img.Pix[so+3]
		}
	}
	return out, w, h
}

func decanonicalize(canon []byte, mainLen, crossLen int, dir Direction) *image.NRGBA {
	if dir == DirVertical {
		img := image.NewNRGBA(image.Rect(0, 0, crossLen, mainLen))
		copy(img.Pix, canon[:mainLen*crossLen*4])
		return img
	}
	img := image.NewNRGBA(image.Rect(0, 0, mainLen, crossLen))
	for x := 0; x < mainLen; x++ {
		srcLine := x * crossLen * 4
		for y := 0; y < crossLen; y++ {
			so := srcLine + y*4
			do := y*img.Stride + x*4
			img.Pix[do] = canon[so]
			img.Pix[do+1] = canon[so+1]
			img.Pix[do+2] = canon[so+2]
			img.Pix[do+3] = canon[so+3]
		}
	}
	return img
}

type lineSig struct {
	mean uint16 // 0..255 scaled *16
	grad uint16 // average horizontal absolute gradient *16
	left uint16 // left-third luma *16
	mid  uint16 // mid-third luma *16
	rgt  uint16 // right-third luma *16
}

func computeLineSignatures(pix []byte, lines, crossLen, matchCross int) []lineSig {
	sigs := make([]lineSig, lines)
	stride := crossLen * 4
	step := max(1, matchCross/96)
	t1 := matchCross / 3
	t2 := (matchCross * 2) / 3
	for l := 0; l < lines; l++ {
		row := pix[l*stride : l*stride+matchCross*4]
		var sum, gsum, ls, ms, rs, cnt, lc, mc, rc int
		prevLuma := -1
		for x := 0; x < matchCross; x += step {
			o := x * 4
			y := (int(row[o])*77 + int(row[o+1])*150 + int(row[o+2])*29) >> 8
			sum += y
			cnt++
			if prevLuma >= 0 {
				d := y - prevLuma
				if d < 0 {
					d = -d
				}
				gsum += d
			}
			prevLuma = y
			if x < t1 {
				ls += y
				lc++
			} else if x < t2 {
				ms += y
				mc++
			} else {
				rs += y
				rc++
			}
		}
		if cnt == 0 {
			continue
		}
		sigs[l] = lineSig{
			mean: uint16((sum * 16) / cnt),
			grad: uint16((gsum * 16) / max(1, cnt-1)),
			left: uint16((ls * 16) / max(1, lc)),
			mid:  uint16((ms * 16) / max(1, mc)),
			rgt:  uint16((rs * 16) / max(1, rc)),
		}
	}
	return sigs
}

func compareSignatures(a, b []lineSig, offA, offB, length int) float64 {
	step := max(1, length/48)
	var diff int64
	var samples int64
	for i := 0; i < length; i += step {
		sa := a[offA+i]
		sb := b[offB+i]
		diff += absDiff16(sa.mean, sb.mean) +
			absDiff16(sa.grad, sb.grad) +
			absDiff16(sa.left, sb.left) +
			absDiff16(sa.mid, sb.mid) +
			absDiff16(sa.rgt, sb.rgt)
		samples += 5
	}
	if samples == 0 {
		return 0
	}
	avgDiff := float64(diff) / float64(samples*16)
	sim := 1.0 - avgDiff/255.0
	if sim < 0 {
		return 0
	}
	return sim
}

func absDiff16(a, b uint16) int64 {
	if a > b {
		return int64(a - b)
	}
	return int64(b - a)
}

func bandSimilarity(a, b []byte, offA, offB, length, crossLen, matchCross int) float64 {
	if length <= 0 || matchCross <= 0 {
		return 0
	}
	stride := crossLen * 4
	yStep := max(1, length/64)
	xStep := max(1, matchCross/96)
	var diff int64
	var cnt int64
	for dy := 0; dy < length; dy += yStep {
		ra := a[(offA+dy)*stride:]
		rb := b[(offB+dy)*stride:]
		for x := 0; x < matchCross; x += xStep {
			o := x * 4
			d0 := int(ra[o]) - int(rb[o])
			d1 := int(ra[o+1]) - int(rb[o+1])
			d2 := int(ra[o+2]) - int(rb[o+2])
			if d0 < 0 {
				d0 = -d0
			}
			if d1 < 0 {
				d1 = -d1
			}
			if d2 < 0 {
				d2 = -d2
			}
			diff += int64(d0 + d1 + d2)
			cnt += 3
		}
	}
	if cnt == 0 {
		return 0
	}
	sim := 1.0 - (float64(diff)/float64(cnt))/255.0
	if sim < 0 {
		return 0
	}
	return sim
}

func detectStickyMargins(prev, cur []byte, mainLen, crossLen, matchCross int) (head, tail int) {
	maxSticky := mainLen / 4
	if maxSticky < 4 {
		return 0, 0
	}
	lineEq := func(l int) bool {
		return bandSimilarity(prev, cur, l, l, 1, crossLen, matchCross) > 0.996
	}
	// Check if lines are stationary from the very top AND the line right after changed.
	for l := 0; l < maxSticky; l++ {
		if !lineEq(l) {
			break
		}
		head = l + 1
	}
	// If the head is a uniform solid margin or very tiny (<4 px), don't treat it as sticky unless >= 8 px
	// and has non-trivial content (otherwise a white background margin would falsely trigger).
	if head < 8 || lineVariance(cur, 0, head, crossLen, matchCross) < 3.0 {
		head = 0
	}
	for l := 0; l < maxSticky; l++ {
		if !lineEq(mainLen - 1 - l) {
			break
		}
		tail = l + 1
	}
	if tail < 8 || lineVariance(cur, mainLen-tail, mainLen, crossLen, matchCross) < 3.0 {
		tail = 0
	}
	return head, tail
}

func lineVariance(pix []byte, startLine, endLine, crossLen, matchCross int) float64 {
	if endLine <= startLine {
		return 0
	}
	stride := crossLen * 4
	step := max(1, matchCross/48)
	var sum, sumSq, cnt float64
	for l := startLine; l < endLine; l += max(1, (endLine-startLine)/8) {
		row := pix[l*stride:]
		for x := 0; x < matchCross; x += step {
			o := x * 4
			y := float64(int(row[o])*77+int(row[o+1])*150+int(row[o+2])*29) / 256.0
			sum += y
			sumSq += y * y
			cnt++
		}
	}
	if cnt <= 1 {
		return 0
	}
	mean := sum / cnt
	v := sumSq/cnt - mean*mean
	if v < 0 {
		return 0
	}
	return math.Sqrt(v)
}
