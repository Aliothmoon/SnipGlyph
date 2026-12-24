//go:build !windows || !cgo

package imgio

import (
	"bytes"
	"errors"
	"image"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"time"

	"golang.org/x/image/bmp"
	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

// EncodePNG encodes img losslessly.
func EncodePNG(img *image.NRGBA, level int) ([]byte, error) {
	enc := png.Encoder{CompressionLevel: png.DefaultCompression}
	if level <= Fast {
		enc.CompressionLevel = png.BestSpeed
	}
	return encode(func(w io.Writer) error { return enc.Encode(w, img) })
}

// EncodeJPEG encodes img over white.
func EncodeJPEG(img *image.NRGBA, quality int) ([]byte, error) {
	flat := image.NewRGBA(image.Rect(0, 0, img.Rect.Dx(), img.Rect.Dy()))
	draw.Draw(flat, flat.Rect, image.White, image.Point{}, draw.Src)
	draw.Draw(flat, flat.Rect, img, img.Rect.Min, draw.Over)
	return encode(func(w io.Writer) error { return jpeg.Encode(w, flat, &jpeg.Options{Quality: quality}) })
}

// EncodeBMP encodes img, with 24 bits per pixel if it is opaque.
func EncodeBMP(img *image.NRGBA) ([]byte, error) {
	return encode(func(w io.Writer) error { return bmp.Encode(w, img) })
}

// EncodeTIFF encodes img losslessly.
func EncodeTIFF(img *image.NRGBA) ([]byte, error) {
	return encode(func(w io.Writer) error {
		return tiff.Encode(w, img, &tiff.Options{Compression: tiff.Deflate, Predictor: true})
	})
}

func encode(write func(io.Writer) error) ([]byte, error) {
	var buf bytes.Buffer
	if err := write(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Decode decodes an image, or the first frame of an animated one.
func Decode(data []byte) (*image.NRGBA, error) {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if n, ok := img.(*image.NRGBA); ok {
		return n, nil
	}
	b := img.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Rect, img, b.Min, draw.Src)
	return out, nil
}

// Scale resamples img to w x h pixels.
func Scale(img *image.NRGBA, w, h int, f Filter) (*image.NRGBA, error) {
	if w <= 0 || h <= 0 || img.Rect.Empty() {
		return nil, errors.New("invalid image size")
	}
	kernel := xdraw.CatmullRom
	if f == Bilinear {
		kernel = xdraw.BiLinear
	}
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	kernel.Scale(out, out.Rect, img, img.Rect, draw.Src, nil)
	return out, nil
}

// RowWriter writes an opaque PNG or JPEG, a band of rows at a time.
type RowWriter struct {
	w       io.Writer
	jpeg    bool
	setting int
	img     *image.NRGBA
	filled  int
}

// NewRowWriter starts an image; setting is the level of a PNG or the quality of a JPEG.
func NewRowWriter(w io.Writer, jpeg bool, width, height, setting int) (*RowWriter, error) {
	if width <= 0 || height <= 0 {
		return nil, errors.New("invalid image size")
	}
	return &RowWriter{w: w, jpeg: jpeg, setting: setting, img: image.NewNRGBA(image.Rect(0, 0, width, height))}, nil
}

// Write appends whole rows of RGBA pixels. The last row completes the file.
func (r *RowWriter) Write(rgba []byte) (int, error) {
	if len(rgba) > len(r.img.Pix)-r.filled {
		return 0, errors.New("too many rows")
	}
	r.filled += copy(r.img.Pix[r.filled:], rgba)
	if r.filled < len(r.img.Pix) {
		return len(rgba), nil
	}
	encode := EncodePNG
	if r.jpeg {
		encode = EncodeJPEG
	}
	file, err := encode(r.img, r.setting)
	if err != nil {
		return 0, err
	}
	_, err = r.w.Write(file)
	return len(rgba), err
}

// Close releases the encoder. It does not complete the file.
func (r *RowWriter) Close() {}

// GIF plays a GIF frame by frame.
type GIF struct {
	Width, Height, Frames int

	src    *gif.GIF
	next   int
	canvas *image.NRGBA
}

// OpenGIF decodes a GIF.
func OpenGIF(data []byte) (*GIF, error) {
	src, err := gif.DecodeAll(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	w, h := src.Config.Width, src.Config.Height
	return &GIF{Width: w, Height: h, Frames: len(src.Image), src: src, canvas: image.NewNRGBA(image.Rect(0, 0, w, h))}, nil
}

// Next returns the whole picture at the next frame and how long it stays.
func (g *GIF) Next() (*image.NRGBA, time.Duration, error) {
	if g.next == g.Frames {
		return nil, 0, io.EOF
	}
	frame, disposal, delay := g.src.Image[g.next], g.src.Disposal[g.next], g.src.Delay[g.next]
	g.next++
	before := bytes.Clone(g.canvas.Pix)
	draw.Draw(g.canvas, frame.Rect, frame, frame.Rect.Min, draw.Over)
	out := nrgba(bytes.Clone(g.canvas.Pix), g.Width, g.Height)
	switch disposal {
	case gif.DisposalBackground:
		draw.Draw(g.canvas, frame.Rect, image.Transparent, image.Point{}, draw.Src)
	case gif.DisposalPrevious:
		g.canvas.Pix = before
	}
	// Browsers play frames shorter than 20 ms at 100 ms.
	if delay < 2 {
		delay = 10
	}
	return out, time.Duration(delay) * 10 * time.Millisecond, nil
}

// Close releases the decoder.
func (g *GIF) Close() {}
