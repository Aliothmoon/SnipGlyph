package winclip

import (
	"bytes"
	"errors"
	"image"
	"image/draw"
	"image/gif"
	"time"

	xdraw "golang.org/x/image/draw"
)

const (
	maxGIFCanvasPixels      = 64 << 20
	maxGIFTotalDecodedBytes = 256 << 20
)

// IsGIFBytes reports whether data starts with a GIF87a or GIF89a header.
func IsGIFBytes(data []byte) bool {
	return len(data) >= 6 &&
		(bytes.HasPrefix(data, []byte("GIF87a")) || bytes.HasPrefix(data, []byte("GIF89a")))
}

// DecodeGIFAnimation composites every frame of a GIF according to GIF89a disposal rules
// (DisposalNone, DisposalBackground, DisposalPrevious) and clamps sub-20ms frame delays to
// 100ms per the HTML5 / browser GIF rendering specification.
// When maxDim > 0, composited frames are proportionally scaled down so max(width, height) <= maxDim.
func DecodeGIFAnimation(data []byte, maxDim int) (frames []*image.NRGBA, delays []time.Duration, origW, origH int, err error) {
	if !IsGIFBytes(data) {
		return nil, nil, 0, 0, errors.New("not a GIF stream")
	}
	g, err := gif.DecodeAll(bytes.NewReader(data))
	if err != nil {
		return nil, nil, 0, 0, err
	}
	if len(g.Image) == 0 {
		return nil, nil, 0, 0, errors.New("empty GIF")
	}

	origW, origH = g.Config.Width, g.Config.Height
	for _, frm := range g.Image {
		b := frm.Bounds()
		if b.Max.X > origW {
			origW = b.Max.X
		}
		if b.Max.Y > origH {
			origH = b.Max.Y
		}
	}
	if origW <= 0 || origH <= 0 {
		return nil, nil, 0, 0, errors.New("invalid GIF dimensions")
	}
	if int64(origW)*int64(origH) > maxGIFCanvasPixels {
		return nil, nil, 0, 0, errors.New("GIF dimensions exceed pixel limit")
	}

	dw, dh := origW, origH
	if maxDim > 0 && (origW > maxDim || origH > maxDim) {
		sc := min(float64(maxDim)/float64(origW), float64(maxDim)/float64(origH))
		dw = max(1, int(float64(origW)*sc))
		dh = max(1, int(float64(origH)*sc))
	}
	// Bound total decoded RGBA buffer footprint for huge multi-hundred-frame GIFs.
	frameBytes := int64(dw) * int64(dh) * 4
	if frameBytes*int64(len(g.Image)) > maxGIFTotalDecodedBytes && frameBytes > 0 {
		ratio := float64(maxGIFTotalDecodedBytes) / float64(frameBytes*int64(len(g.Image)))
		if ratio > 0 && ratio < 1 {
			// Shrink target frame dimensions so all frames fit comfortably in budget.
			sc := ratio
			if sc < 0.25 {
				sc = 0.25
			}
			dw = max(1, int(float64(dw)*sc))
			dh = max(1, int(float64(dh)*sc))
		}
	}

	canvas := image.NewNRGBA(image.Rect(0, 0, origW, origH))
	var prevPix []byte

	frames = make([]*image.NRGBA, 0, len(g.Image))
	delays = make([]time.Duration, 0, len(g.Image))

	for i, frm := range g.Image {
		var disposal byte
		if i < len(g.Disposal) {
			disposal = g.Disposal[i]
		}
		fb := frm.Bounds().Intersect(canvas.Bounds())
		if disposal == gif.DisposalPrevious {
			if len(prevPix) != len(canvas.Pix) {
				prevPix = make([]byte, len(canvas.Pix))
			}
			copy(prevPix, canvas.Pix)
		}

		if !fb.Empty() {
			draw.Draw(canvas, fb, frm, fb.Min, draw.Over)
		}

		var out *image.NRGBA
		if dw == origW && dh == origH {
			out = image.NewNRGBA(canvas.Bounds())
			copy(out.Pix, canvas.Pix)
		} else {
			out = image.NewNRGBA(image.Rect(0, 0, dw, dh))
			xdraw.BiLinear.Scale(out, out.Rect, canvas, canvas.Rect, xdraw.Src, nil)
		}
		frames = append(frames, out)

		rawDelay := 0
		if i < len(g.Delay) {
			rawDelay = g.Delay[i]
		}
		d := 100 * time.Millisecond
		if rawDelay >= 2 {
			d = time.Duration(rawDelay) * 10 * time.Millisecond
		}
		delays = append(delays, d)

		switch disposal {
		case gif.DisposalBackground:
			if !fb.Empty() {
				rowBytes := fb.Dx() * 4
				for y := fb.Min.Y; y < fb.Max.Y; y++ {
					off := y*canvas.Stride + fb.Min.X*4
					clear(canvas.Pix[off : off+rowBytes])
				}
			}
		case gif.DisposalPrevious:
			if len(prevPix) == len(canvas.Pix) {
				copy(canvas.Pix, prevPix)
			}
		}
	}
	return frames, delays, origW, origH, nil
}
