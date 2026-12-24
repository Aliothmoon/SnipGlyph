package recorder

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sync"

	"SnipGlyph/internal/native"
)

// RFC 9649 (WebP Container Specification) Multi-Frame Animated WebP Muxer & Verifier.
//
// Structure emitted:
//   RIFF <fileSize-8> WEBP
//     VP8X (10 bytes: animation flag 0x02 [+ alpha 0x10], canvasWidth-1, canvasHeight-1)
//     ANIM (6 bytes: BGRA background hint [0,0,0,255], uint16 loopCount)
//     ANMF (16-byte header + [ALPH] + VP8/VP8L frame bitstream subchunk) * N
//
// Optimizations:
//   1. Consecutive identical frames merge their duration directly into the previous ANMF
//      entry (zero WebP encoding work and zero extra frames!).
//   2. Changed frames compute the minimal dirty bounding rectangle snapped to even (X, Y)
//      coordinates (`frame_x = 2*X`, `frame_y = 2*Y` per RFC 9649 Section 3.3) and encode
//      only the changed sub-rectangle with `MUX_NO_BLEND` (bit 1 = 1) + `MUX_DISPOSE_NONE`
//      (bit 0 = 0), cutting static-desktop WebP export sizes dramatically.

const maxWebPDurationMs = 0xFFFFFF

type webpAnimFrame struct {
	x          int
	y          int
	w          int
	h          int
	durationMs uint32
	payload    []byte // verbatim [ALPH] + VP8/VP8L RIFF subchunk(s), already even-padded
	hasAlpha   bool
	err        error
}

// AnimatedWebPEncoder multiplexes BGRA frames into an RFC 9649 Animated WebP container.
type AnimatedWebPEncoder struct {
	width     int
	height    int
	quality   int
	loopCount uint16
	prevBGRA  []byte
	frames    []*webpAnimFrame

	slots chan struct{} // bounds the frames being encoded and the pixels they hold
	jobs  sync.WaitGroup
	free  sync.Pool
}

// NewAnimatedWebPEncoder creates an Animated WebP muxer (`loopCount = 0` loops infinitely).
func NewAnimatedWebPEncoder(width, height, quality int, loopCount uint16) (*AnimatedWebPEncoder, error) {
	if width <= 0 || height <= 0 || width > 16384 || height > 16384 {
		return nil, fmt.Errorf("webp: invalid dimensions %dx%d", width, height)
	}
	if uint64(width)*uint64(height) > (1<<32)-1 {
		return nil, errors.New("webp: canvas area overflow")
	}
	if quality < 1 {
		quality = 1
	} else if quality > 100 {
		quality = 100
	}
	const memoryBudget, bytesPerPixel = 512 << 20, 12
	slots := min(runtime.GOMAXPROCS(0), max(1, memoryBudget/(width*height*bytesPerPixel)))
	return &AnimatedWebPEncoder{
		width:     width,
		height:    height,
		quality:   quality,
		loopCount: loopCount,
		slots:     make(chan struct{}, slots),
	}, nil
}

// AddFrameBGRA appends one BGRA frame with display duration `durationMs` and encodes it in the background;
// Finish reports encoding errors.
func (e *AnimatedWebPEncoder) AddFrameBGRA(bgra []byte, durationMs uint32) error {
	if e == nil {
		return errors.New("webp: nil encoder")
	}
	expected := e.width * e.height * 4
	if len(bgra) < expected {
		return errors.New("webp: frame buffer too short")
	}
	if durationMs == 0 {
		durationMs = 1
	} else if durationMs > maxWebPDurationMs {
		durationMs = maxWebPDurationMs
	}
	src := bgra[:expected]

	// Fast zero-encode path: merge duration into previous ANMF when pixels are identical.
	if n := len(e.frames); n > 0 && len(e.prevBGRA) == expected && bytes.Equal(src, e.prevBGRA) {
		if uint64(e.frames[n-1].durationMs)+uint64(durationMs) <= maxWebPDurationMs {
			e.frames[n-1].durationMs += durationMs
			return nil
		}
	}

	subX, subY, subW, subH := 0, 0, e.width, e.height
	if len(e.prevBGRA) != expected {
		e.prevBGRA = make([]byte, expected)
	} else {
		minX, minY := e.width, e.height
		maxX, maxY := -1, -1
		rowBytes := e.width * 4
		for y := 0; y < e.height; y++ {
			ro := y * rowBytes
			sRow := src[ro : ro+rowBytes]
			pRow := e.prevBGRA[ro : ro+rowBytes]
			if bytes.Equal(sRow, pRow) {
				continue
			}
			first := 0
			for first < e.width && sameBGR(sRow, pRow, first) {
				first++
			}
			if first == e.width {
				continue
			}
			last := e.width - 1
			for last > maxX && sameBGR(sRow, pRow, last) {
				last--
			}
			minX, maxX = min(minX, first), max(maxX, last)
			minY, maxY = min(minY, y), y
		}

		if maxX < minX || maxY < minY {
			// Only ignored alpha bytes differed, or previous frame saturated 24-bit duration.
			if n := len(e.frames); n > 0 && uint64(e.frames[n-1].durationMs)+uint64(durationMs) <= maxWebPDurationMs {
				e.frames[n-1].durationMs += durationMs
				return nil
			}
			minX, minY = 0, 0
			maxX = min(e.width-1, 1)
			maxY = min(e.height-1, 1)
		}

		// RFC 9649 ANMF stores frame_x/2 and frame_y/2 -> top-left offsets MUST be even!
		minX &^= 1
		minY &^= 1
		subX, subY = minX, minY
		subW = maxX - minX + 1
		subH = maxY - minY + 1
	}

	e.slots <- struct{}{}
	buf, _ := e.free.Get().(*[]byte)
	if buf == nil {
		buf = new([]byte)
	}
	pix := slices.Grow((*buf)[:0], subW*subH*4)
	for y := subY; y < subY+subH; y++ {
		so := (y*e.width + subX) * 4
		row := src[so : so+subW*4]
		pix = append(pix, row...)
		copy(e.prevBGRA[so:], row)
	}
	*buf = pix

	f := &webpAnimFrame{x: subX, y: subY, w: subW, h: subH, durationMs: durationMs}
	e.frames = append(e.frames, f)
	e.jobs.Go(func() {
		defer func() {
			e.free.Put(buf)
			<-e.slots
		}()
		for i := 3; i < len(pix); i += 4 {
			pix[i] = 0xFF
		}
		single, err := native.EncodeWebPBGRA(pix, subW, subH, e.quality, nil)
		if err != nil {
			f.err = err
			return
		}
		f.payload, f.hasAlpha, f.err = extractWebPFramePayload(single)
	})
	return nil
}

func sameBGR(a, b []byte, x int) bool {
	i := x * 4
	return a[i] == b[i] && a[i+1] == b[i+1] && a[i+2] == b[i+2]
}

// Finish serializes the complete RFC 9649 Animated WebP container.
func (e *AnimatedWebPEncoder) Finish() ([]byte, error) {
	if e == nil || len(e.frames) == 0 {
		return nil, errors.New("webp: no frames encoded")
	}
	e.jobs.Wait()

	// Calculate total RIFF payload size:
	//   "WEBP" (4) + VP8X chunk (8+10=18) + ANIM chunk (8+6=14) + sum(ANMF chunks)
	riffPayload := 4 + 18 + 14
	anyAlpha := false
	for _, f := range e.frames {
		if f.err != nil {
			return nil, f.err
		}
		anyAlpha = anyAlpha || f.hasAlpha
		anmfDataLen := 16 + len(f.payload)
		riffPayload += 8 + anmfDataLen + (anmfDataLen & 1)
	}

	out := make([]byte, 0, 8+riffPayload)
	out = append(out, "RIFF"...)
	out = binary.LittleEndian.AppendUint32(out, uint32(riffPayload))
	out = append(out, "WEBP"...)

	// 1. VP8X extended header chunk (10 bytes)
	flags := byte(0x02) // Animation bit (1 << 1)
	if anyAlpha {
		flags |= 0x10 // Alpha bit (1 << 4)
	}
	out = append(out, "VP8X"...)
	out = binary.LittleEndian.AppendUint32(out, 10)
	out = append(out, flags, 0, 0, 0)
	out = appendUint24LE(out, uint32(e.width-1))
	out = appendUint24LE(out, uint32(e.height-1))

	// 2. ANIM global animation parameters chunk (6 bytes)
	out = append(out, "ANIM"...)
	out = binary.LittleEndian.AppendUint32(out, 6)
	out = append(out, 0, 0, 0, 255) // Background color hint (BGRA opaque black)
	out = binary.LittleEndian.AppendUint16(out, e.loopCount)

	// 3. ANMF frame chunks
	for _, f := range e.frames {
		anmfSize := uint32(16 + len(f.payload))
		out = append(out, "ANMF"...)
		out = binary.LittleEndian.AppendUint32(out, anmfSize)
		out = appendUint24LE(out, uint32(f.x/2))
		out = appendUint24LE(out, uint32(f.y/2))
		out = appendUint24LE(out, uint32(f.w-1))
		out = appendUint24LE(out, uint32(f.h-1))
		out = appendUint24LE(out, f.durationMs)
		// Bit 1 = 1 (do NOT alpha-blend; overwrite dirty sub-rect directly)
		// Bit 0 = 0 (do NOT dispose to background; retain canvas for next delta frame)
		out = append(out, 0x02)
		out = append(out, f.payload...)
		if anmfSize&1 == 1 {
			out = append(out, 0)
		}
	}

	return out, nil
}

// extractWebPFramePayload strips the outer single-image RIFF/WEBP/VP8X wrapper emitted by
// `native.EncodeWebPBGRA` and returns the inner [ALPH] + VP8/VP8L subchunk(s) (even-padded).
func extractWebPFramePayload(singleWebP []byte) ([]byte, bool, error) {
	if len(singleWebP) < 20 || string(singleWebP[0:4]) != "RIFF" || string(singleWebP[8:12]) != "WEBP" {
		return nil, false, errors.New("webp: invalid single-frame RIFF header")
	}
	riffEnd := min(len(singleWebP), 8+int(binary.LittleEndian.Uint32(singleWebP[4:8])))
	pos := 12
	var out []byte
	hasAlpha := false
	hasBitstream := false

	for pos+8 <= riffEnd {
		fourCC := string(singleWebP[pos : pos+4])
		cLen := int(binary.LittleEndian.Uint32(singleWebP[pos+4 : pos+8]))
		padded := cLen + (cLen & 1)
		if pos+8+cLen > riffEnd {
			return nil, false, fmt.Errorf("webp: truncated subchunk %q", fourCC)
		}
		switch fourCC {
		case "ALPH":
			hasAlpha = true
			out = append(out, singleWebP[pos:pos+8+cLen]...)
			if cLen&1 == 1 {
				out = append(out, 0)
			}
		case "VP8 ":
			hasBitstream = true
			out = append(out, singleWebP[pos:pos+8+cLen]...)
			if cLen&1 == 1 {
				out = append(out, 0)
			}
		case "VP8L":
			hasBitstream = true
			if cLen >= 5 && (singleWebP[pos+8+4]&(1<<4)) != 0 {
				hasAlpha = true
			}
			out = append(out, singleWebP[pos:pos+8+cLen]...)
			if cLen&1 == 1 {
				out = append(out, 0)
			}
		}
		pos += 8 + padded
	}
	if !hasBitstream {
		return nil, false, errors.New("webp: missing VP8/VP8L bitstream chunk")
	}
	return out, hasAlpha, nil
}

func appendUint24LE(dst []byte, v uint32) []byte {
	return append(dst, byte(v), byte(v>>8), byte(v>>16))
}

func readUint24LE(b []byte) uint32 {
	return uint32(b[0]) | (uint32(b[1]) << 8) | (uint32(b[2]) << 16)
}

// AnimatedWebPFrameMeta summarizes one ANMF chunk inside an Animated WebP container.
type AnimatedWebPFrameMeta struct {
	X, Y       int
	Width      int
	Height     int
	DurationMs uint32
	Codec      string
}

// AnimatedWebPInfo summarizes a parsed RFC 9649 Animated WebP container.
type AnimatedWebPInfo struct {
	CanvasWidth     int
	CanvasHeight    int
	LoopCount       uint16
	TotalDurationMs uint64
	Frames          []AnimatedWebPFrameMeta
}

// ParseAnimatedWebPInfo validates an RFC 9649 Animated WebP container and returns its frame metadata.
func ParseAnimatedWebPInfo(data []byte) (AnimatedWebPInfo, error) {
	var info AnimatedWebPInfo
	if len(data) < 32 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return info, errors.New("webp: not a RIFF WEBP container")
	}
	riffSize := int(binary.LittleEndian.Uint32(data[4:8]))
	if 8+riffSize != len(data) {
		return info, fmt.Errorf("webp: RIFF size mismatch (%d vs %d)", 8+riffSize, len(data))
	}
	if string(data[12:16]) != "VP8X" || binary.LittleEndian.Uint32(data[16:20]) != 10 {
		return info, errors.New("webp: missing leading 10-byte VP8X chunk")
	}
	flags := data[20]
	if flags&0x02 == 0 {
		return info, errors.New("webp: VP8X animation flag not set")
	}
	info.CanvasWidth = int(readUint24LE(data[24:27])) + 1
	info.CanvasHeight = int(readUint24LE(data[27:30])) + 1

	pos := 30
	sawANIM := false
	for pos+8 <= len(data) {
		fourCC := string(data[pos : pos+4])
		cLen := int(binary.LittleEndian.Uint32(data[pos+4 : pos+8]))
		padded := cLen + (cLen & 1)
		if pos+8+padded > len(data) {
			return info, fmt.Errorf("webp: chunk %q overflows file", fourCC)
		}
		body := data[pos+8 : pos+8+cLen]
		switch fourCC {
		case "ANIM":
			if cLen != 6 {
				return info, fmt.Errorf("webp: invalid ANIM size %d", cLen)
			}
			info.LoopCount = binary.LittleEndian.Uint16(body[4:6])
			sawANIM = true
		case "ANMF":
			if !sawANIM {
				return info, errors.New("webp: ANMF appeared before ANIM")
			}
			if cLen < 24 {
				return info, fmt.Errorf("webp: ANMF chunk too small (%d)", cLen)
			}
			fx := int(readUint24LE(body[0:3])) * 2
			fy := int(readUint24LE(body[3:6])) * 2
			fw := int(readUint24LE(body[6:9])) + 1
			fh := int(readUint24LE(body[9:12])) + 1
			dur := readUint24LE(body[12:15])
			if fx+fw > info.CanvasWidth || fy+fh > info.CanvasHeight {
				return info, fmt.Errorf("webp: ANMF rect (%d,%d %dx%d) exceeds canvas %dx%d", fx, fy, fw, fh, info.CanvasWidth, info.CanvasHeight)
			}
			subPos := 16
			codec := ""
			for subPos+8 <= len(body) {
				subCC := string(body[subPos : subPos+4])
				subLen := int(binary.LittleEndian.Uint32(body[subPos+4 : subPos+8]))
				subPad := subLen + (subLen & 1)
				if subPos+8+subLen > len(body) {
					return info, fmt.Errorf("webp: ANMF subchunk %q truncated", subCC)
				}
				if subCC == "VP8 " || subCC == "VP8L" {
					codec = subCC
				}
				subPos += 8 + subPad
			}
			if codec == "" {
				return info, errors.New("webp: ANMF missing VP8/VP8L subchunk")
			}
			info.Frames = append(info.Frames, AnimatedWebPFrameMeta{
				X:          fx,
				Y:          fy,
				Width:      fw,
				Height:     fh,
				DurationMs: dur,
				Codec:      codec,
			})
			info.TotalDurationMs += uint64(dur)
		}
		pos += 8 + padded
	}
	if !sawANIM || len(info.Frames) == 0 {
		return info, errors.New("webp: missing ANIM or ANMF chunks")
	}
	return info, nil
}
