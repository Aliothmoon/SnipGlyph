package longshot

import (
	"bufio"
	"errors"

	"SnipGlyph/internal/bind"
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

	"SnipGlyph/internal/i18n"
	"SnipGlyph/internal/simd"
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
	Shortcuts          *bind.KeyTable
	OnToast            func(msg string)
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
	Matched     bool    // False if alignment failed (user scrolled too fast / non-overlapping)
	Changed     bool    // True if canvas grew, shrank (auto-trim), or viewport moved
	Delta       int     // Positive = forward scroll, Negative = reverse scroll
	Confidence  float64 // 0..1 similarity score
	ViewportPos int     // Current viewport start coordinate along the stitch axis (for green preview rect)
	ViewportLen int     // Viewport size along the stitch axis
	TotalLen    int     // Current total length along the stitch axis
	UltraLong   bool    // True once TotalLen > UltraLongThreshold
	FailMessage string  // Dismissible hint when !Matched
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

	// Reversible logical trim offsets (in pixels from start/end of spilled+active).
	headTrim int
	tailTrim int

	// Cached 1D line signatures for activePix (updated incrementally on append/trim/spill).
	activeSig []lineSig
	// Reusable buffers for incoming frames (zero per-frame heap allocation).
	scratchCanon []byte
	scratchSig   []lineSig
	// Last captured frame (transposed into canonical axis: mainLen = viewportLen, cross = crossLen).
	lastFrame []byte
	// Position of the live viewport within the total [0.. spilledLen+activeLen) coordinate space.
	viewportPos int
	// Previous matched scroll delta for O(1) velocity-predicted matching.
	lastDelta int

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
	if cap(s.activePix) > 32<<20 {
		s.activePix = nil
	} else {
		s.activePix = s.activePix[:0]
	}
	s.activeLen = 0
	if cap(s.activeSig) > 32768 {
		s.activeSig = nil
	} else {
		s.activeSig = s.activeSig[:0]
	}
	s.headTrim = 0
	s.tailTrim = 0
	s.lastFrame = s.lastFrame[:0]
	s.viewportPos = 0
	s.lastDelta = 0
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
	n := s.rawTotalLenLocked() - s.headTrim - s.tailTrim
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
		return MatchResult{Matched: false, FailMessage: i18n.Tr("无效画面")}
	}

	var mainLen, crossLen int
	s.scratchCanon, mainLen, crossLen = canonicalizeFrameInto(s.scratchCanon, frame, s.cfg.Direction)
	canon := s.scratchCanon

	if s.frameCount == 0 || s.crossLen != crossLen || s.viewportLen != mainLen {
		_ = s.closeSpillLocked()
		s.crossLen = crossLen
		s.viewportLen = mainLen
		s.stickyHead = 0
		s.stickyTail = 0
		s.headTrim = 0
		s.tailTrim = 0
		s.activePix = append(s.activePix[:0], canon...)
		s.activeLen = mainLen
		scrollM := s.cfg.ScrollbarMarginPx
		if scrollM > crossLen/4 {
			scrollM = 0
		}
		s.activeSig = computeLineSignaturesInto(s.activeSig[:0], s.activePix, mainLen, crossLen, crossLen-scrollM)
		s.lastFrame = append(s.lastFrame[:0], canon...)
		s.viewportPos = 0
		s.lastDelta = 0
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

	detHead, detTail := detectStickyMargins(s.lastFrame, canon, mainLen, crossLen, matchCross)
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

	relVP := s.viewportPos - s.spilledLen
	if relVP < 0 {
		relVP = 0
	}
	headFloor := max(0, s.headTrim-s.spilledLen)
	minOverlap := max(16, innerLen/5)
	if minOverlap > innerLen {
		minOverlap = innerLen
	}
	minCandVP := max(headFloor, relVP-mainLen*3)
	maxCandVP := s.activeLen - innerStart - minOverlap
	if maxCandVP < minCandVP {
		maxCandVP = minCandVP
	}

	evalCandOverlap := func(candVP int) (ovStart, ovLen int) {
		ovStart = innerStart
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
		return ovStart, ovEnd - ovStart
	}

	bestDelta := 0
	bestConf := -1.0
	var frameSig []lineSig

	// O(1) velocity-predicted fast path: check relVP + lastDelta (and +/-1) first.
	hintMatched := false
	if s.lastDelta != 0 {
		hintBase := relVP + s.lastDelta
		for _, off := range [3]int{0, -1, 1} {
			candVP := hintBase + off
			if candVP < minCandVP || candVP > maxCandVP {
				continue
			}
			ovStart, ovLen := evalCandOverlap(candVP)
			if ovLen < minOverlap {
				continue
			}
			sim := bandSimilarity(s.activePix, canon, candVP+ovStart, ovStart, ovLen, crossLen, matchCross)
			if sim > bestConf {
				bestConf = sim
				bestDelta = (s.spilledLen + candVP) - s.viewportPos
			}
			if sim >= 0.992 {
				hintMatched = true
				break
			}
		}
		if bestConf >= 0.985 {
			hintMatched = true
		}
	}

	if !hintMatched {
		s.scratchSig = computeLineSignaturesInto(s.scratchSig[:0], canon, mainLen, crossLen, matchCross)
		frameSig = s.scratchSig
		if len(s.activeSig) != s.activeLen {
			s.activeSig = computeLineSignaturesInto(s.activeSig[:0], s.activePix, s.activeLen, crossLen, matchCross)
		}
		activeSig := s.activeSig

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
			ovStart, ovLen := evalCandOverlap(candVP)
			if ovLen < minOverlap {
				continue
			}
			sigSim := compareSignatures(activeSig, frameSig, candVP+ovStart, ovStart, ovLen)
			if sigSim >= 0.72 {
				insertCand(candVP, sigSim)
			}
		}

		var checked [48]int
		checkedN := 0
		for i := 0; i < topCount; i++ {
			base := topCands[i].vp
			for candVP := max(minCandVP, base-2); candVP <= min(maxCandVP, base+2); candVP++ {
				dup := false
				for k := 0; k < checkedN; k++ {
					if checked[k] == candVP {
						dup = true
						break
					}
				}
				if dup {
					continue
				}
				if checkedN < len(checked) {
					checked[checkedN] = candVP
					checkedN++
				}
				ovStart, ovLen := evalCandOverlap(candVP)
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
			FailMessage: i18n.Tr("拼接匹配失败，请往回滚动直到绿框重新出现"),
		}
	}

	s.failStreak = 0
	newVP := s.viewportPos + bestDelta
	if newVP < 0 {
		newVP = 0
	}
	s.viewportPos = newVP
	if bestDelta != 0 {
		s.lastDelta = bestDelta
	}
	s.lastFrame = append(s.lastFrame[:0], canon...)
	s.frameCount++

	changed := bestDelta != 0
	relNewVP := newVP - s.spilledLen

	neededActiveLen := relNewVP + mainLen
	if neededActiveLen > s.activeLen {
		writeFromInFrame := s.activeLen - s.stickyTail - relNewVP
		if writeFromInFrame < innerStart {
			writeFromInFrame = innerStart
		}
		if writeFromInFrame < 0 {
			writeFromInFrame = 0
		}
		if s.tailTrim > 0 {
			s.commitTailTrimLocked()
		}
		writeDstLine := relNewVP + writeFromInFrame
		if writeDstLine < 0 {
			writeDstLine = 0
		}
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

		if cap(s.activeSig) < neededActiveLen {
			grownSig := make([]lineSig, neededActiveLen, max(neededActiveLen, cap(s.activeSig)*2))
			copy(grownSig, s.activeSig)
			s.activeSig = grownSig
		} else {
			s.activeSig = s.activeSig[:neededActiveLen]
		}
		if len(frameSig) == mainLen {
			copy(s.activeSig[writeDstLine:neededActiveLen], frameSig[writeFromInFrame:mainLen])
		} else {
			tailLines := neededActiveLen - writeDstLine
			if tailLines > 0 {
				computeLineSignaturesInto(
					s.activeSig[writeDstLine:neededActiveLen],
					s.activePix[writeDstLine*lineStride:neededActiveLen*lineStride],
					tailLines, crossLen, matchCross,
				)
			}
		}
		changed = true

		if s.logicalLenLocked() > s.cfg.UltraLongThreshold {
			_ = s.spillExcessLocked()
		}
	} else if bestDelta < 0 && s.cfg.AutoTrim {
		trimTo := relNewVP + mainLen
		minKeepActive := max(mainLen, s.headTrim-s.spilledLen+16)
		if trimTo < s.activeLen && trimTo >= minKeepActive {
			s.activeLen = trimTo
			s.activePix = s.activePix[:s.activeLen*lineStride]
			if len(s.activeSig) >= s.activeLen {
				s.activeSig = s.activeSig[:s.activeLen]
			}
			if s.stickyTail > 0 && s.activeLen >= s.stickyTail {
				copy(s.activePix[(s.activeLen-s.stickyTail)*lineStride:], canon[(mainLen-s.stickyTail)*lineStride:])
				if len(s.activeSig) == s.activeLen {
					if len(frameSig) == mainLen {
						copy(s.activeSig[s.activeLen-s.stickyTail:], frameSig[mainLen-s.stickyTail:])
					} else {
						computeLineSignaturesInto(
							s.activeSig[s.activeLen-s.stickyTail:s.activeLen],
							s.activePix[(s.activeLen-s.stickyTail)*lineStride:s.activeLen*lineStride],
							s.stickyTail, crossLen, matchCross,
						)
					}
				}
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

// TrimHead adjusts the top (vertical) or left (horizontal) logical trim offset.
// Positive delta trims more; negative delta reversibly restores previously trimmed pixels.
func (s *Stitcher) TrimHead(delta int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if delta == 0 || s.rawTotalLenLocked() <= 16 {
		return false
	}
	if delta > 0 {
		if s.logicalLenLocked() <= 16 {
			return false
		}
		maxTrim := s.logicalLenLocked() - 16
		if delta > maxTrim {
			delta = maxTrim
		}
		s.headTrim += delta
		return true
	}
	// Negative delta restores trimmed head pixels without losing data.
	if s.headTrim <= 0 {
		return false
	}
	restore := -delta
	if restore > s.headTrim {
		restore = s.headTrim
	}
	s.headTrim -= restore
	return true
}

// TrimTail adjusts the bottom (vertical) or right (horizontal) logical trim offset non-destructively.
// Positive delta trims more; negative delta reversibly restores previously trimmed tail pixels.
func (s *Stitcher) TrimTail(delta int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if delta == 0 || s.rawTotalLenLocked() <= 16 {
		return false
	}
	if delta > 0 {
		if s.logicalLenLocked() <= 16 {
			return false
		}
		maxTrim := s.logicalLenLocked() - 16
		if delta > maxTrim {
			delta = maxTrim
		}
		s.tailTrim += delta
		return true
	}
	if s.tailTrim <= 0 {
		return false
	}
	restore := -delta
	if restore > s.tailTrim {
		restore = s.tailTrim
	}
	s.tailTrim -= restore
	return true
}

// ResetTrim clears both head and tail logical trims, restoring the full captured length.
func (s *Stitcher) ResetTrim() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.headTrim == 0 && s.tailTrim == 0 {
		return false
	}
	s.headTrim = 0
	s.tailTrim = 0
	return true
}

// TrimOffsets returns the current non-destructive logical head and tail trim amounts in pixels.
func (s *Stitcher) TrimOffsets() (head, tail int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.headTrim, s.tailTrim
}

func (s *Stitcher) commitTailTrimLocked() {
	if s.tailTrim <= 0 {
		return
	}
	cut := min(s.tailTrim, max(0, s.activeLen-16))
	if cut > 0 {
		s.activeLen -= cut
		s.activePix = s.activePix[:s.activeLen*s.crossLen*4]
		if len(s.activeSig) > s.activeLen {
			s.activeSig = s.activeSig[:s.activeLen]
		}
		maxVP := max(0, s.rawTotalLenLocked()-s.viewportLen)
		if s.viewportPos > maxVP {
			s.viewportPos = maxVP
		}
	}
	s.tailTrim = 0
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
	if len(s.activeSig) == s.activeLen {
		copy(s.activeSig, s.activeSig[toSpill:s.activeLen])
		s.activeSig = s.activeSig[:s.activeLen-toSpill]
	} else {
		s.activeSig = nil
	}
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
	src := s.activePix[s.headTrim*s.crossLen*4 : (s.headTrim+total)*s.crossLen*4]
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
		sxOff := make([]int, tw)
		invScale := 1.0 / scale
		for x := 0; x < tw; x++ {
			sxOff[x] = min(s.crossLen-1, int(float64(x)*invScale)) * 4
		}
		for y := 0; y < th; y++ {
			srcLine := min(total-1, int(float64(y)*invScale))
			line := readLine(srcLine)
			dRow := out.Pix[y*out.Stride:]
			for x := 0; x < tw; x++ {
				so := sxOff[x]
				do := x * 4
				dRow[do], dRow[do+1], dRow[do+2], dRow[do+3] = line[so], line[so+1], line[so+2], line[so+3]
			}
		}
		vpY0 := int(math.Round(float64(max(0, s.viewportPos-s.headTrim)) * scale))
		vpY1 := int(math.Round(float64(min(total, max(0, s.viewportPos-s.headTrim)+s.viewportLen)) * scale))
		return out, image.Rect(0, vpY0, tw, max(vpY0+2, vpY1))
	}

	// Horizontal mode: precompute syOff once.
	invScale := 1.0 / scale
	syOff := make([]int, th)
	for y := 0; y < th; y++ {
		syOff[y] = min(s.crossLen-1, int(float64(y)*invScale)) * 4
	}
	for x := 0; x < tw; x++ {
		srcLine := min(total-1, int(float64(x)*invScale))
		line := readLine(srcLine)
		for y := 0; y < th; y++ {
			so := syOff[y]
			do := y*out.Stride + x*4
			out.Pix[do], out.Pix[do+1], out.Pix[do+2], out.Pix[do+3] = line[so], line[so+1], line[so+2], line[so+3]
		}
	}
	vpX0 := int(math.Round(float64(max(0, s.viewportPos-s.headTrim)) * scale))
	vpX1 := int(math.Round(float64(min(total, max(0, s.viewportPos-s.headTrim)+s.viewportLen)) * scale))
	return out, image.Rect(vpX0, 0, max(vpX0+2, vpX1), th)
}

// PreviewSliceAt extracts a 1:1 full-resolution detail slice of length min(viewLen, total)
// centered around normalized fraction frac (0..1) along the main stitch axis so hovering
// the side thumbnail lets the user inspect stitching seams at native pixel fidelity.
func (s *Stitcher) PreviewSliceAt(frac float64, viewLen int) (*image.NRGBA, int) {
	img, start, _ := s.PreviewSliceAtIfChanged(frac, viewLen, -1)
	return img, start
}

// PreviewSliceAtIfChanged computes the 1:1 preview window for frac and skips disk/memory
// copying when prevStart >= 0 matches the resulting start offset.
func (s *Stitcher) PreviewSliceAtIfChanged(frac float64, viewLen int, prevStart int) (*image.NRGBA, int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := s.logicalLenLocked()
	if total <= 0 || s.crossLen <= 0 || viewLen <= 0 {
		return nil, 0, false
	}
	if frac < 0 {
		frac = 0
	} else if frac > 1 {
		frac = 1
	}
	sliceLen := min(viewLen, total)
	center := int(math.Round(frac * float64(total)))
	start := center - sliceLen/2
	if start < 0 {
		start = 0
	}
	if start+sliceLen > total {
		start = total - sliceLen
	}
	if prevStart >= 0 && start == prevStart {
		return nil, start, false
	}

	lineStride := s.crossLen * 4
	var out *image.NRGBA
	var rawBuf []byte
	if s.cfg.Direction == DirVertical {
		// Vertical canonical layout matches NRGBA row-major layout directly (single allocation).
		out = image.NewNRGBA(image.Rect(0, 0, s.crossLen, sliceLen))
		rawBuf = out.Pix
	} else {
		rawBuf = make([]byte, sliceLen*lineStride)
	}

	rawStart := s.headTrim + start
	rawEnd := rawStart + sliceLen

	// 1. Single coalesced ReadAt for all contiguous spilled rows on disk.
	if rawStart < s.spilledLen && s.spillFile != nil {
		spillEnd := min(rawEnd, s.spilledLen)
		spillRows := spillEnd - rawStart
		if spillRows > 0 {
			want := spillRows * lineStride
			fileOff := int64(rawStart) * int64(lineStride)
			read := 0
			for read < want {
				n, err := s.spillFile.ReadAt(rawBuf[read:want], fileOff+int64(read))
				read += n
				if err != nil || n == 0 {
					break
				}
			}
		}
	}

	// 2. Single coalesced memcpy for all contiguous in-memory active rows.
	actStartRaw := max(rawStart, s.spilledLen)
	if actStartRaw < rawEnd {
		actIdx := actStartRaw - s.spilledLen
		actRows := min(rawEnd-actStartRaw, s.activeLen-actIdx)
		if actIdx >= 0 && actRows > 0 {
			dstOff := (actStartRaw - rawStart) * lineStride
			srcOff := actIdx * lineStride
			copy(rawBuf[dstOff:dstOff+actRows*lineStride], s.activePix[srcOff:srcOff+actRows*lineStride])
		}
	}

	if out != nil {
		return out, start, true
	}
	return decanonicalize(rawBuf, sliceLen, s.crossLen, s.cfg.Direction), start, true
}

// SaveToFile writes the stitched result to PNG or JPEG, supporting streaming ultra-long exports
// (PNG up to 2,000,000 px, JPG up to 65,000 px) without loading the entire canvas into RAM.
func (s *Stitcher) SaveToFile(path string, jpgQuality int) error {
	_, err := s.saveToFile(path, jpgQuality, false)
	return err
}

// SaveToFileUnique writes the stitched result to path using exclusive file creation (`O_CREATE|O_EXCL`),
// appending `_1`, `_2`, ... when a file with the same name already exists so existing captures are never overwritten.
func (s *Stitcher) SaveToFileUnique(path string, jpgQuality int) (string, error) {
	return s.saveToFile(path, jpgQuality, true)
}

func (s *Stitcher) saveToFile(path string, jpgQuality int, unique bool) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	total := s.logicalLenLocked()
	if total <= 0 || s.crossLen <= 0 {
		return "", errors.New("longshot: nothing captured to save")
	}
	ext := strings.ToLower(filepath.Ext(path))
	isJPG := ext == ".jpg" || ext == ".jpeg"

	if isJPG {
		if total > MaxJPGDimensionPx || s.crossLen > MaxJPGDimensionPx {
			return "", fmt.Errorf("%w: JPEG max dimension is %d px (got %dx%d)", ErrDimensionLimit, MaxJPGDimensionPx, total, s.crossLen)
		}
	} else {
		if total > MaxPNGDimensionPx || s.crossLen > MaxPNGDimensionPx {
			return "", fmt.Errorf("%w: PNG max dimension is %d px (got %dx%d)", ErrDimensionLimit, MaxPNGDimensionPx, total, s.crossLen)
		}
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}

	var (
		f         *os.File
		err       error
		finalPath = path
	)
	if !unique {
		f, err = os.Create(path)
		if err != nil {
			return "", err
		}
	} else {
		rawExt := filepath.Ext(path)
		stem := strings.TrimSuffix(path, rawExt)
		for i := 0; i < 100000; i++ {
			cand := path
			if i > 0 {
				cand = fmt.Sprintf("%s_%d%s", stem, i, rawExt)
			}
			f, err = os.OpenFile(cand, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
			if err == nil {
				finalPath = cand
				break
			}
			if !errors.Is(err, os.ErrExist) {
				return "", err
			}
		}
		if f == nil {
			return "", fmt.Errorf("longshot: exhausted unique filename suffixes for %s", path)
		}
	}
	bw := bufio.NewWriterSize(f, 256*1024)

	var srcImg image.Image
	if s.spilledLen == 0 {
		raw := s.activePix[s.headTrim*s.crossLen*4 : (s.headTrim+total)*s.crossLen*4]
		srcImg = decanonicalize(raw, total, s.crossLen, s.cfg.Direction)
	} else {
		blockLines := 64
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
			bandStartY: -1,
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
		_ = os.Remove(finalPath)
		return "", encErr
	}
	if flushErr != nil {
		return "", flushErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	return finalPath, nil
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

	// Horizontal row-band transpose cache (prevents O(crossLen * spillSize) disk re-reads!).
	bandStartY int
	bandRows   int
	bandBuf    []byte
}

func (m *streamingStitchImage) ColorModel() color.Model { return color.NRGBAModel }
func (m *streamingStitchImage) Opaque() bool            { return true }

func (m *streamingStitchImage) Bounds() image.Rectangle {
	if m.dir == DirHorizontal {
		return image.Rect(0, 0, m.total, m.crossLen)
	}
	return image.Rect(0, 0, m.crossLen, m.total)
}

func (m *streamingStitchImage) At(x, y int) color.Color {
	return m.NRGBAAt(x, y)
}

func (m *streamingStitchImage) fillHorizBand(y int) {
	const targetBandBytes = 32 * 1024 * 1024 // ~32 MB max RAM band
	bandH := min(m.crossLen, max(32, targetBandBytes/max(4, m.total*4)))
	startY := (y / bandH) * bandH
	rows := min(bandH, m.crossLen-startY)
	need := m.total * rows * 4
	if cap(m.bandBuf) < need {
		m.bandBuf = make([]byte, need)
	} else {
		m.bandBuf = m.bandBuf[:need]
	}
	m.bandStartY = startY
	m.bandRows = rows

	dstStride := m.total * 4
	colOffBytes := startY * 4
	colSpanBytes := rows * 4

	for mainIdx := 0; mainIdx < m.total; mainIdx++ {
		rawIdx := m.s.headTrim + mainIdx
		var colSlice []byte
		if rawIdx < m.s.spilledLen && m.s.spillFile != nil {
			if m.cacheStart < 0 || rawIdx < m.cacheStart || rawIdx >= m.cacheStart+m.cacheCount {
				bl := max(1, m.blockLines)
				st := (rawIdx / bl) * bl
				cnt := min(bl, m.s.spilledLen-st)
				_, _ = m.s.spillFile.ReadAt(m.cacheBuf[:cnt*m.lineStride], int64(st)*int64(m.lineStride))
				m.cacheStart = st
				m.cacheCount = cnt
			}
			base := (rawIdx - m.cacheStart) * m.lineStride
			colSlice = m.cacheBuf[base+colOffBytes : base+colOffBytes+colSpanBytes]
		} else {
			actIdx := rawIdx - m.s.spilledLen
			if actIdx >= 0 && actIdx < m.s.activeLen {
				base := actIdx * m.lineStride
				colSlice = m.s.activePix[base+colOffBytes : base+colOffBytes+colSpanBytes]
			}
		}
		if len(colSlice) < colSpanBytes {
			continue
		}
		for dy := 0; dy < rows; dy++ {
			so := dy * 4
			do := dy*dstStride + mainIdx*4
			m.bandBuf[do] = colSlice[so]
			m.bandBuf[do+1] = colSlice[so+1]
			m.bandBuf[do+2] = colSlice[so+2]
			m.bandBuf[do+3] = colSlice[so+3]
		}
	}
}

func (m *streamingStitchImage) NRGBAAt(x, y int) color.NRGBA {
	if m.dir == DirHorizontal {
		if x < 0 || x >= m.total || y < 0 || y >= m.crossLen {
			return color.NRGBA{}
		}
		if m.bandStartY < 0 || y < m.bandStartY || y >= m.bandStartY+m.bandRows {
			m.fillHorizBand(y)
		}
		o := (y-m.bandStartY)*m.total*4 + x*4
		return color.NRGBA{R: m.bandBuf[o], G: m.bandBuf[o+1], B: m.bandBuf[o+2], A: m.bandBuf[o+3]}
	}

	mainIdx, crossIdx := y, x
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

func canonicalizeFrameInto(dst []byte, img *image.NRGBA, dir Direction) (pix []byte, mainLen, crossLen int) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	need := w * h * 4
	if cap(dst) < need {
		dst = make([]byte, need)
	} else {
		dst = dst[:need]
	}
	if dir == DirVertical {
		if img.Stride == w*4 && b.Min.X == 0 && b.Min.Y == 0 {
			copy(dst, img.Pix[:need])
		} else {
			for y := 0; y < h; y++ {
				so := (b.Min.Y-img.Rect.Min.Y+y)*img.Stride + (b.Min.X-img.Rect.Min.X)*4
				copy(dst[y*w*4:(y+1)*w*4], img.Pix[so:so+w*4])
			}
		}
		return dst, h, w
	}
	// Horizontal: L1D-blocked 32x32 uint32 matrix transpose (w x h -> w lines of h pixels).
	so := (b.Min.Y-img.Rect.Min.Y)*img.Stride + (b.Min.X-img.Rect.Min.X)*4
	simd.Transpose32(dst, h*4, img.Pix[so:], img.Stride, w, h)
	return dst, w, h
}

func decanonicalize(canon []byte, mainLen, crossLen int, dir Direction) *image.NRGBA {
	if dir == DirVertical {
		img := image.NewNRGBA(image.Rect(0, 0, crossLen, mainLen))
		copy(img.Pix, canon[:mainLen*crossLen*4])
		return img
	}
	img := image.NewNRGBA(image.Rect(0, 0, mainLen, crossLen))
	// Horizontal: L1D-blocked 32x32 uint32 matrix transpose (mainLen x crossLen -> crossLen rows of mainLen pixels).
	simd.Transpose32(img.Pix, img.Stride, canon, crossLen*4, crossLen, mainLen)
	return img
}

type lineSig struct {
	mean uint16 // 0..255 scaled *16
	grad uint16 // average horizontal absolute gradient *16
	left uint16 // left-third luma *16
	mid  uint16 // mid-third luma *16
	rgt  uint16 // right-third luma *16
}

func computeLineSignaturesInto(dst []lineSig, pix []byte, lines, crossLen, matchCross int) []lineSig {
	var sigs []lineSig
	if cap(dst) < lines {
		sigs = make([]lineSig, lines)
	} else {
		sigs = dst[:lines]
		clear(sigs)
	}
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
