//go:build windows && cgo

package imgio

import (
	"image"
	"io"
	"time"

	"SnipGlyph/internal/native"
	"SnipGlyph/internal/simd"
)

// EncodePNG encodes img losslessly.
func EncodePNG(img *image.NRGBA, level int) ([]byte, error) {
	return native.EncodePNG(img.Pix, img.Rect.Dx(), img.Rect.Dy(), img.Stride, false, level)
}

// EncodeJPEG encodes img over white.
func EncodeJPEG(img *image.NRGBA, quality int) ([]byte, error) {
	return encode(img, native.ExportParams{Format: "jpg", Quality: uint8(quality), MatteRGB: [3]uint8{255, 255, 255}})
}

// EncodeBMP encodes img, with 24 bits per pixel if it is opaque.
func EncodeBMP(img *image.NRGBA) ([]byte, error) {
	return encode(img, native.ExportParams{Format: "bmp"})
}

// EncodeTIFF encodes img losslessly.
func EncodeTIFF(img *image.NRGBA) ([]byte, error) {
	return encode(img, native.ExportParams{Format: "tiff"})
}

func encode(img *image.NRGBA, params native.ExportParams) ([]byte, error) {
	return native.EncodeImageRGBA(Pixels(img), img.Rect.Dx(), img.Rect.Dy(), params, nil, nil)
}

// Decode decodes an image, or the first frame of an animated one.
func Decode(data []byte) (*image.NRGBA, error) {
	px, w, h, err := native.DecodeImageRGBA(data)
	if err != nil {
		return nil, err
	}
	return nrgba(px, w, h), nil
}

// Scale resamples img to w x h pixels.
func Scale(img *image.NRGBA, w, h int, f Filter) (*image.NRGBA, error) {
	px, err := native.ResizeRGBA(Pixels(img), img.Rect.Dx(), img.Rect.Dy(), w, h, native.ResizeFilter(f))
	if err != nil {
		return nil, err
	}
	return nrgba(px, w, h), nil
}

// RowWriter writes an opaque PNG or JPEG too tall to hold in memory, a band of rows at a time.
type RowWriter struct {
	enc *native.RowEncoder
	w   io.Writer
}

// NewRowWriter starts an image; setting is the level of a PNG or the quality of a JPEG.
func NewRowWriter(w io.Writer, jpeg bool, width, height, setting int) (*RowWriter, error) {
	enc, err := native.NewRowEncoder(jpeg, width, height, setting)
	if err != nil {
		return nil, err
	}
	return &RowWriter{enc, w}, nil
}

// Write appends whole rows of RGBA pixels. The last row completes the file.
func (r *RowWriter) Write(rgba []byte) (int, error) {
	file, err := r.enc.Write(rgba)
	if err != nil {
		return 0, err
	}
	if _, err := r.w.Write(file); err != nil {
		return 0, err
	}
	return len(rgba), nil
}

// Close releases the encoder. It does not complete the file.
func (r *RowWriter) Close() { r.enc.Close() }

// GIF plays a GIF frame by frame.
type GIF struct {
	Width, Height, Frames int

	dec *native.AnimDecoder
}

// OpenGIF reads a GIF's headers.
func OpenGIF(data []byte) (*GIF, error) {
	dec, err := native.OpenAnim(data)
	if err != nil {
		return nil, err
	}
	return &GIF{dec.Info.Width, dec.Info.Height, dec.Info.FrameCount, dec}, nil
}

// Next returns the whole picture at the next frame and how long it stays.
func (g *GIF) Next() (*image.NRGBA, time.Duration, error) {
	frame, err := g.dec.NextFrame()
	if err != nil {
		return nil, 0, err
	}
	px := frame.Image.Pix // no GIF pixel is translucent, so premultiplied ones are straight
	simd.SwizzleBGRA(px, px, false)
	return nrgba(px, frame.Image.Width, frame.Image.Height), time.Duration(frame.DelayMs) * time.Millisecond, nil
}

// Close releases the decoder.
func (g *GIF) Close() { g.dec.Close() }
