package winclip

import (
	"bytes"
	"errors"
	"html"
	"image"
	"image/draw"
	"image/gif"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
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

// IsGIFFile peeks only the first 6 bytes of path to check for a GIF87a/GIF89a magic header,
// detecting animated GIFs even when chat clients (such as NTQQ/WeChat) save them with .jpg/.png/.dat extensions.
func IsGIFFile(path string) bool {
	if path == "" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var hdr [6]byte
	n, err := io.ReadFull(f, hdr[:])
	return err == nil && n == 6 && IsGIFBytes(hdr[:])
}

// ReadGIFFileLimited reads path if and only if its first 6 bytes are GIF87a/GIF89a and its size <= maxBytes.
// Non-GIF files (e.g. real JPEGs or PNGs) cost only a 6-byte header peek and return nil immediately.
func ReadGIFFileLimited(path string, maxBytes int64) []byte {
	if path == "" || maxBytes < 6 {
		return nil
	}
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() || fi.Size() < 6 || fi.Size() > maxBytes {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	var hdr [6]byte
	if n, err := io.ReadFull(f, hdr[:]); err != nil || n != 6 || !IsGIFBytes(hdr[:]) {
		return nil
	}
	buf := make([]byte, fi.Size())
	copy(buf[:6], hdr[:])
	if _, err := io.ReadFull(f, buf[6:]); err != nil {
		return nil
	}
	return buf
}

// ExtractLocalFilePathFromHTML extracts a local Windows/POSIX path from an HTML clipboard fragment
// containing <img ... src="file:///..."> (such as NTQQ / Electron rich-image copies).
func ExtractLocalFilePathFromHTML(htmlBytes []byte) string {
	if len(htmlBytes) == 0 {
		return ""
	}
	s := string(htmlBytes)
	lower := strings.ToLower(s)
	idx := strings.Index(lower, "file:///")
	if idx < 0 {
		return ""
	}
	rest := s[idx:]
	end := strings.IndexAny(rest, "\"'>\r\n")
	if end > 0 {
		rest = rest[:end]
	}
	rawURI := html.UnescapeString(strings.TrimSpace(rest))
	body := strings.TrimPrefix(rawURI, "file:///")
	body = strings.TrimPrefix(body, "FILE:///")
	if unescaped, err := url.PathUnescape(body); err == nil && unescaped != "" {
		body = unescaped
	}
	body = filepath.FromSlash(body)
	if len(body) >= 2 && body[1] == ':' {
		return filepath.Clean(body)
	}
	if strings.HasPrefix(rawURI, "file:///") && !strings.HasPrefix(body, "/") {
		return filepath.Clean("/" + filepath.ToSlash(body))
	}
	return filepath.Clean(body)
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
