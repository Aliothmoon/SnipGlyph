package recorder

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sync"
)

// Pure-Go Pitch-Preserving WSOLA (Waveform Similarity Overlap-Add) Stereo Time-Stretcher
// and O(1)-memory Streaming Dual-Track PCM Mixer (48 kHz stereo S16LE).
//
// Parameters chosen for 48 kHz speech + desktop audio:
//   - Synthesis window W = 960 stereo frames (20 ms)
//   - Synthesis hop   Hs = 480 stereo frames (10 ms, 50% overlap)
//   - Search radius   Sr = 240 stereo frames (±5 ms -> aligns fundamentals down to 100 Hz)
//   - Complementary raised-cosine crossfade: wFall[k] + wRise[k] == 1.0 identically (exact unity DC gain).

const (
	wsolaWinFrames    = 960
	wsolaHopFrames    = wsolaWinFrames / 2
	wsolaSearchFrames = 240
	pcmCacheFrames    = 16384 // 64 KB per chunk read from disk
)

var (
	wsolaOnce  sync.Once
	wsolaWRise [wsolaHopFrames]float32
	wsolaWFall [wsolaHopFrames]float32
)

func initWSOLAWeights() {
	wsolaOnce.Do(func() {
		for k := 0; k < wsolaHopFrames; k++ {
			r := 0.5 * (1.0 - math.Cos(math.Pi*float64(k)/float64(wsolaHopFrames)))
			wsolaWRise[k] = float32(r)
			wsolaWFall[k] = float32(1.0 - r)
		}
	})
}

// AudioStreamMixer streams mixed, trimmed, and WSOLA pitch-preserved stereo 48kHz S16LE
// chunks directly from disk or memory without loading full multi-GB PCM tracks into RAM.
type AudioStreamMixer struct {
	sysR    io.ReaderAt
	sysSize int64
	micR    io.ReaderAt
	micSize int64
	closers []io.Closer

	sysGain float64
	micGain float64
	speed   float64

	startFrame int
	endFrame   int
	srcSpan    int
	outFrames  int

	// Sliding mixed source cache [cacheBase .. cacheBase + len(cacheStereo)/2)
	cacheBase   int
	cacheStereo []float32
	rawSysScratch []byte
	rawMicScratch []byte

	// Streaming synthesis state
	emittedFrames int
	directCursor  int       // used when speed ~= 1.0
	grainIdx      int       // used when speed != 1.0
	prevSrcPos    int       // analysis offset (relative to startFrame) of previous grain
	prevTail      []float32 // wsolaHopFrames * 2 stereo samples awaiting overlap-add
	fifo          []int16   // ready-to-emit interleaved stereo samples
	fifoRead      int
	readErr       error
}

// OpenAudioStreamMixer opens disk-backed system/mic PCM files for bounded-memory streaming export.
// Returns (nil, nil) if neither track has audible samples in [trimStartMs, trimEndMs].
func OpenAudioStreamMixer(sysPath, micPath string, trimStartMs, trimEndMs int64, edit EditParams) (*AudioStreamMixer, error) {
	var sysF, micF *os.File
	var sysSize, micSize int64
	var closers []io.Closer

	closeAll := func() {
		for _, c := range closers {
			_ = c.Close()
		}
	}
	if !edit.SystemMuted && edit.SystemGain > 0 && sysPath != "" {
		f, err := os.Open(sysPath)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				closeAll()
				return nil, fmt.Errorf("打开系统音轨失败: %w", err)
			}
		} else {
			fi, stErr := f.Stat()
			if stErr != nil {
				_ = f.Close()
				closeAll()
				return nil, fmt.Errorf("读取系统音轨信息失败: %w", stErr)
			}
			if fi.Size() >= 4 {
				sysF = f
				sysSize = fi.Size()
				closers = append(closers, f)
			} else {
				_ = f.Close()
			}
		}
	}
	if !edit.MicMuted && edit.MicGain > 0 && micPath != "" {
		f, err := os.Open(micPath)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				closeAll()
				return nil, fmt.Errorf("打开麦克风音轨失败: %w", err)
			}
		} else {
			fi, stErr := f.Stat()
			if stErr != nil {
				_ = f.Close()
				closeAll()
				return nil, fmt.Errorf("读取麦克风音轨信息失败: %w", stErr)
			}
			if fi.Size() >= 4 {
				micF = f
				micSize = fi.Size()
				closers = append(closers, f)
			} else {
				_ = f.Close()
			}
		}
	}

	var sysR, micR io.ReaderAt
	if sysF != nil {
		sysR = sysF
	}
	if micF != nil {
		micR = micF
	}
	m := newAudioStreamMixer(sysR, sysSize, micR, micSize, trimStartMs, trimEndMs, edit, closers)
	if m == nil {
		for _, c := range closers {
			_ = c.Close()
		}
		return nil, nil
	}
	return m, nil
}

// NewMemoryAudioStreamMixer creates an AudioStreamMixer over in-memory raw PCM byte slices.
func NewMemoryAudioStreamMixer(sysRaw, micRaw []byte, trimStartMs, trimEndMs int64, edit EditParams) *AudioStreamMixer {
	var sysR, micR io.ReaderAt
	var sysSz, micSz int64
	if !edit.SystemMuted && edit.SystemGain > 0 && len(sysRaw) >= 4 {
		sysR = bytes.NewReader(sysRaw)
		sysSz = int64(len(sysRaw))
	}
	if !edit.MicMuted && edit.MicGain > 0 && len(micRaw) >= 4 {
		micR = bytes.NewReader(micRaw)
		micSz = int64(len(micRaw))
	}
	return newAudioStreamMixer(sysR, sysSz, micR, micSz, trimStartMs, trimEndMs, edit, nil)
}

func newAudioStreamMixer(
	sysR io.ReaderAt, sysSize int64,
	micR io.ReaderAt, micSize int64,
	trimStartMs, trimEndMs int64,
	edit EditParams,
	closers []io.Closer,
) *AudioStreamMixer {
	sysG := edit.SystemGain
	if edit.SystemMuted || sysR == nil || sysSize < 4 {
		sysG = 0
	}
	micG := edit.MicGain
	if edit.MicMuted || micR == nil || micSize < 4 {
		micG = 0
	}
	if sysG <= 0 && micG <= 0 {
		return nil
	}

	speed := edit.Speed
	if speed < 0.2 {
		speed = 0.2
	}
	if speed > 2.0 {
		speed = 2.0
	}

	const bytesPerFrame = AudioChannels * 2
	maxFrames := int(max(sysSize, micSize) / bytesPerFrame)
	startFrame := max(0, int((trimStartMs*AudioSampleRate)/1000))
	endFrame := maxFrames
	if trimEndMs > trimStartMs {
		ef := int((trimEndMs * AudioSampleRate) / 1000)
		if ef < endFrame {
			endFrame = ef
		}
	}
	if endFrame <= startFrame {
		return nil
	}
	srcSpan := endFrame - startFrame
	outFrames := int(math.Round(float64(srcSpan) / speed))
	if outFrames <= 0 {
		return nil
	}

	initWSOLAWeights()
	return &AudioStreamMixer{
		sysR:       sysR,
		sysSize:    sysSize,
		micR:       micR,
		micSize:    micSize,
		closers:    closers,
		sysGain:    sysG,
		micGain:    micG,
		speed:      speed,
		startFrame: startFrame,
		endFrame:   endFrame,
		srcSpan:    srcSpan,
		outFrames:  outFrames,
		cacheBase:  -1,
	}
}

// Close closes any underlying OS file handles opened by OpenAudioStreamMixer.
func (m *AudioStreamMixer) Close() error {
	if m == nil {
		return nil
	}
	var firstErr error
	for _, c := range m.closers {
		if err := c.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	m.closers = nil
	return firstErr
}

// Err returns the first I/O error encountered while streaming PCM samples from disk.
func (m *AudioStreamMixer) Err() error {
	if m == nil {
		return nil
	}
	return m.readErr
}

// HasAudio reports whether the mixer has non-empty output audio to produce.
func (m *AudioStreamMixer) HasAudio() bool {
	return m != nil && m.outFrames > 0
}

// OutputFrames returns the total number of stereo frames that will be emitted.
func (m *AudioStreamMixer) OutputFrames() int {
	if m == nil {
		return 0
	}
	return m.outFrames
}

// EmittedHns returns the output timestamp (in 100-ns Media Foundation units) reached so far.
func (m *AudioStreamMixer) EmittedHns() int64 {
	if m == nil {
		return 0
	}
	return (int64(m.emittedFrames) * 10_000_000) / AudioSampleRate
}

// Done reports whether all output audio frames have been emitted.
func (m *AudioStreamMixer) Done() bool {
	return m == nil || m.emittedFrames >= m.outFrames
}

// ReadAll drains the entire stream into a single stereo int16 slice (used by MixDualTrackPCM).
func (m *AudioStreamMixer) ReadAll() []int16 {
	if m == nil || m.outFrames <= 0 {
		return nil
	}
	out := make([]int16, 0, m.outFrames*AudioChannels)
	for !m.Done() {
		chunk, ok := m.NextChunk(AudioSampleRate / 5) // 200ms chunks
		if !ok {
			break
		}
		out = append(out, chunk...)
	}
	return out
}

// ensureCache loads [relStart .. relStart+needFrames) (relative to startFrame, clamped to srcSpan)
// into m.cacheStereo with O(1) memory footprint.
func (m *AudioStreamMixer) ensureCache(relStart, needFrames int) {
	if relStart < 0 {
		relStart = 0
	}
	cacheFrames := len(m.cacheStereo) / AudioChannels
	if m.cacheBase >= 0 && relStart >= m.cacheBase && relStart+needFrames <= m.cacheBase+cacheFrames {
		return
	}

	loadStart := max(0, relStart-wsolaSearchFrames)
	loadCount := max(pcmCacheFrames, needFrames+wsolaSearchFrames*2)
	if loadStart+loadCount > m.srcSpan {
		loadCount = max(0, m.srcSpan-loadStart)
	}
	if cap(m.cacheStereo) < loadCount*AudioChannels {
		m.cacheStereo = make([]float32, loadCount*AudioChannels)
	} else {
		m.cacheStereo = m.cacheStereo[:loadCount*AudioChannels]
	}
	clear(m.cacheStereo)
	m.cacheBase = loadStart
	if loadCount == 0 {
		return
	}

	const bytesPerFrame = AudioChannels * 2
	byteOff := int64(m.startFrame+loadStart) * bytesPerFrame
	wantBytes := loadCount * bytesPerFrame

	if m.sysGain > 0 && m.sysR != nil && byteOff < m.sysSize {
		avail := int(min(int64(wantBytes), m.sysSize-byteOff)) &^ 3
		if avail > 0 {
			if cap(m.rawSysScratch) < avail {
				m.rawSysScratch = make([]byte, avail)
			}
			buf := m.rawSysScratch[:avail]
			n, err := m.sysR.ReadAt(buf, byteOff)
			if err != nil && !errors.Is(err, io.EOF) && m.readErr == nil {
				m.readErr = fmt.Errorf("读取系统音轨数据失败: %w", err)
			}
			n &^= 3
			g := float32(m.sysGain)
			for i := 0; i < n/4; i++ {
				l := int16(binary.LittleEndian.Uint16(buf[i*4 : i*4+2]))
				r := int16(binary.LittleEndian.Uint16(buf[i*4+2 : i*4+4]))
				m.cacheStereo[i*2] += float32(l) * g
				m.cacheStereo[i*2+1] += float32(r) * g
			}
		}
	}

	if m.micGain > 0 && m.micR != nil && byteOff < m.micSize {
		avail := int(min(int64(wantBytes), m.micSize-byteOff)) &^ 3
		if avail > 0 {
			if cap(m.rawMicScratch) < avail {
				m.rawMicScratch = make([]byte, avail)
			}
			buf := m.rawMicScratch[:avail]
			n, err := m.micR.ReadAt(buf, byteOff)
			if err != nil && !errors.Is(err, io.EOF) && m.readErr == nil {
				m.readErr = fmt.Errorf("读取麦克风音轨数据失败: %w", err)
			}
			n &^= 3
			g := float32(m.micGain)
			for i := 0; i < n/4; i++ {
				l := int16(binary.LittleEndian.Uint16(buf[i*4 : i*4+2]))
				r := int16(binary.LittleEndian.Uint16(buf[i*4+2 : i*4+4]))
				m.cacheStereo[i*2] += float32(l) * g
				m.cacheStereo[i*2+1] += float32(r) * g
			}
		}
	}
}

func (m *AudioStreamMixer) sampleAt(relFrame int) (float32, float32) {
	if m.srcSpan <= 0 {
		return 0, 0
	}
	if relFrame < 0 {
		relFrame = 0
	} else if relFrame >= m.srcSpan {
		relFrame = m.srcSpan - 1
	}
	idx := relFrame - m.cacheBase
	cacheFrames := len(m.cacheStereo) / AudioChannels
	if idx < 0 || idx >= cacheFrames {
		m.ensureCache(relFrame, wsolaWinFrames+wsolaSearchFrames)
		idx = relFrame - m.cacheBase
		cacheFrames = len(m.cacheStereo) / AudioChannels
		if idx < 0 || idx >= cacheFrames {
			return 0, 0
		}
	}
	return m.cacheStereo[idx*2], m.cacheStereo[idx*2+1]
}

// NextChunk produces up to `maxStereoFrames` (e.g., 4800 = 100ms) of interleaved stereo S16LE samples.
func (m *AudioStreamMixer) NextChunk(maxStereoFrames int) ([]int16, bool) {
	if m == nil || m.emittedFrames >= m.outFrames {
		return nil, false
	}
	if maxStereoFrames <= 0 {
		maxStereoFrames = AudioSampleRate / 10
	}
	rem := m.outFrames - m.emittedFrames
	want := min(maxStereoFrames, rem)

	// Fast unity-speed path (no WSOLA windowing needed when speed == 1.0).
	if math.Abs(m.speed-1.0) < 1e-3 {
		m.ensureCache(m.directCursor, want)
		out := make([]int16, want*AudioChannels)
		for i := 0; i < want; i++ {
			l, r := m.sampleAt(m.directCursor + i)
			out[i*2] = clampFloat32ToInt16(l)
			out[i*2+1] = clampFloat32ToInt16(r)
		}
		m.directCursor += want
		m.emittedFrames += want
		return out, true
	}

	// Very short clip fallback (< 1 full WSOLA window): linear interpolation.
	if m.srcSpan <= wsolaWinFrames || m.outFrames <= wsolaHopFrames {
		m.ensureCache(0, m.srcSpan)
		out := make([]int16, want*AudioChannels)
		for i := 0; i < want; i++ {
			pos := float64(m.emittedFrames+i) * m.speed
			i0 := min(m.srcSpan-1, int(pos))
			i1 := min(m.srcSpan-1, i0+1)
			frac := float32(pos - float64(i0))
			l0, r0 := m.sampleAt(i0)
			l1, r1 := m.sampleAt(i1)
			out[i*2] = clampFloat32ToInt16(l0 + (l1-l0)*frac)
			out[i*2+1] = clampFloat32ToInt16(r0 + (r1-r0)*frac)
		}
		m.emittedFrames += want
		return out, true
	}

	// Stateful WSOLA synthesis into m.fifo until at least `want` stereo frames are available.
	for (len(m.fifo)-m.fifoRead)/AudioChannels < want {
		m.synthesizeNextWSOLAHop()
	}

	takeSamples := want * AudioChannels
	out := make([]int16, takeSamples)
	copy(out, m.fifo[m.fifoRead:m.fifoRead+takeSamples])
	m.fifoRead += takeSamples
	if m.fifoRead >= len(m.fifo) {
		m.fifo = m.fifo[:0]
		m.fifoRead = 0
	} else if m.fifoRead >= 9600*AudioChannels {
		copy(m.fifo, m.fifo[m.fifoRead:])
		m.fifo = m.fifo[:len(m.fifo)-m.fifoRead]
		m.fifoRead = 0
	}
	m.emittedFrames += want
	return out, true
}

func (m *AudioStreamMixer) synthesizeNextWSOLAHop() {
	maxStart := max(0, m.srcSpan-wsolaWinFrames)

	if m.grainIdx == 0 {
		m.ensureCache(0, wsolaWinFrames+wsolaSearchFrames)
		// Emit first half-window [0..wsolaHopFrames) at unity weight (preserves t=0 onset & DC).
		for k := 0; k < wsolaHopFrames; k++ {
			l, r := m.sampleAt(k)
			m.fifo = append(m.fifo, clampFloat32ToInt16(l), clampFloat32ToInt16(r))
		}
		m.prevTail = make([]float32, wsolaHopFrames*AudioChannels)
		for k := 0; k < wsolaHopFrames; k++ {
			l, r := m.sampleAt(wsolaHopFrames + k)
			m.prevTail[k*2] = l
			m.prevTail[k*2+1] = r
		}
		m.prevSrcPos = 0
		m.grainIdx = 1
		return
	}

	nominal := int(math.Round(float64(m.grainIdx*wsolaHopFrames) * m.speed))
	nominal = max(0, min(maxStart, nominal))
	natPos := min(maxStart, m.prevSrcPos+wsolaHopFrames)

	lo := max(0, nominal-wsolaSearchFrames)
	hi := min(maxStart, nominal+wsolaSearchFrames)
	minNeed := min(lo, natPos)
	maxNeed := max(hi+wsolaWinFrames, natPos+wsolaHopFrames)
	m.ensureCache(minNeed, maxNeed-minNeed+4)

	bestPos := m.findBestWSOLAOffset(natPos, nominal, lo, hi)

	// Crossfade previous grain's second half (`m.prevTail`) with bestPos's first half.
	for k := 0; k < wsolaHopFrames; k++ {
		wf := wsolaWFall[k]
		wr := wsolaWRise[k]
		cl, cr := m.sampleAt(bestPos + k)
		l := m.prevTail[k*2]*wf + cl*wr
		r := m.prevTail[k*2+1]*wf + cr*wr
		m.fifo = append(m.fifo, clampFloat32ToInt16(l), clampFloat32ToInt16(r))
	}

	// Save bestPos's second half as the new prevTail.
	for k := 0; k < wsolaHopFrames; k++ {
		l, r := m.sampleAt(bestPos + wsolaHopFrames + k)
		m.prevTail[k*2] = l
		m.prevTail[k*2+1] = r
	}
	m.prevSrcPos = bestPos
	m.grainIdx++
}

// findBestWSOLAOffset finds cand in [lo..hi] whose waveform best matches the natural
// continuation at `natPos` across `wsolaHopFrames` stereo samples using normalized
// similarity (coarse 2-frame stride + ±1 single-sample refinement).
func (m *AudioStreamMixer) findBestWSOLAOffset(natPos, nominal, lo, hi int) int {
	if lo >= hi {
		return lo
	}
	cacheFrames := len(m.cacheStereo) / AudioChannels
	natIdx := natPos - m.cacheBase
	if natIdx < 0 || natIdx+wsolaHopFrames > cacheFrames {
		return nominal
	}

	// Check if natural continuation is nearly silent/DC -> prefer nominal directly to avoid drift.
	var natMin, natMax float32
	for k := 0; k < wsolaHopFrames; k += 4 {
		s := m.cacheStereo[(natIdx+k)*2] + m.cacheStereo[(natIdx+k)*2+1]
		if k == 0 {
			natMin, natMax = s, s
		} else {
			if s < natMin {
				natMin = s
			}
			if s > natMax {
				natMax = s
			}
		}
	}
	if natMax-natMin < 8.0 {
		return nominal
	}

	scoreAt := func(cand int) float64 {
		cIdx := cand - m.cacheBase
		if cIdx < 0 || cIdx+wsolaHopFrames > cacheFrames {
			return math.MaxFloat64
		}
		// Subsample every 2nd stereo frame (240 points across 10ms = 24 kHz effective correlation rate)
		// using L1 waveform difference (immune to zero-mean energy division singularities and super fast).
		var diff float64
		for k := 0; k < wsolaHopFrames; k += 2 {
			ni := (natIdx + k) * 2
			ci := (cIdx + k) * 2
			dl := math.Abs(float64(m.cacheStereo[ni] - m.cacheStereo[ci]))
			dr := math.Abs(float64(m.cacheStereo[ni+1] - m.cacheStereo[ci+1]))
			diff += dl + dr
		}
		return diff
	}

	bestPos := nominal
	bestDiff := scoreAt(nominal)
	for cand := lo; cand <= hi; cand += 2 {
		d := scoreAt(cand)
		if d < bestDiff {
			bestDiff = d
			bestPos = cand
		}
	}
	// ±1 frame fine refinement around coarse winner.
	for _, adj := range [2]int{bestPos - 1, bestPos + 1} {
		if adj >= lo && adj <= hi {
			if d := scoreAt(adj); d < bestDiff {
				bestDiff = d
				bestPos = adj
			}
		}
	}
	return bestPos
}

func clampFloat32ToInt16(v float32) int16 {
	if v >= 32767.0 {
		return 32767
	}
	if v <= -32768.0 {
		return -32768
	}
	return int16(math.Round(float64(v)))
}
