// Package imgio encodes, decodes and scales images with the native engine, or with Go's own
// codecs in builds that lack it.
package imgio

import (
	"bytes"
	"encoding/binary"
	"image"
)

// Compression levels of EncodePNG and RowWriter.
const (
	Fast  = 4 // for the clipboard and the database
	Small = 6 // for files the user keeps
)

// Filter is how Scale resamples. Its values are those of native.ResizeFilter.
type Filter uint32

const (
	CatmullRom Filter = 1
	Bilinear   Filter = 2
)

// Pixels returns img's pixels without gaps between rows: its own ones if they have none.
func Pixels(img *image.NRGBA) []byte {
	row, h := img.Rect.Dx()*4, img.Rect.Dy()
	if img.Stride == row {
		return img.Pix[:row*h]
	}
	out := make([]byte, 0, row*h)
	for y := range h {
		out = append(out, img.Pix[y*img.Stride:][:row]...)
	}
	return out
}

// Size reads the dimensions of a PNG or GIF from its header, or returns zeros.
func Size(data []byte) (w, h int) {
	switch {
	case len(data) >= 24 && bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return int(binary.BigEndian.Uint32(data[16:])), int(binary.BigEndian.Uint32(data[20:]))
	case len(data) >= 10 && bytes.HasPrefix(data, []byte("GIF8")):
		return int(binary.LittleEndian.Uint16(data[6:])), int(binary.LittleEndian.Uint16(data[8:]))
	}
	return 0, 0
}

func nrgba(px []byte, w, h int) *image.NRGBA {
	return &image.NRGBA{Pix: px, Stride: w * 4, Rect: image.Rect(0, 0, w, h)}
}
