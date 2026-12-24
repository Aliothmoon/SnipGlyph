package save

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"hash/crc32"
	"image"
	"io"
	"testing"

	"SnipGlyph/internal/imgio"
)

func TestLosslessPDFImageKeepsPixels(t *testing.T) {
	const w, h = 97, 61
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := range w * h {
		copy(img.Pix[i*4:], []byte{byte(i), byte(i / w * 3), byte(i * 7), byte(i % 256)})
	}
	im, err := losslessPDFImage(img)
	if err != nil {
		t.Fatal(err)
	}

	// The stream is the image data of an RGB PNG.
	file := []byte("\x89PNG\r\n\x1a\n")
	chunk := func(kind string, data []byte) {
		file = binary.BigEndian.AppendUint32(file, uint32(len(data)))
		start := len(file)
		file = append(append(file, kind...), data...)
		file = binary.BigEndian.AppendUint32(file, crc32.ChecksumIEEE(file[start:]))
	}
	chunk("IHDR", []byte{0, 0, 0, w, 0, 0, 0, h, 8, 2, 0, 0, 0})
	chunk("IDAT", im.data)
	chunk("IEND", nil)
	got, err := imgio.Decode(file)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zlib.NewReader(bytes.NewReader(im.alpha))
	if err != nil {
		t.Fatal(err)
	}
	mask, err := io.ReadAll(zr)
	if err != nil || len(mask) != w*h {
		t.Fatalf("mask is %d bytes: %v", len(mask), err)
	}
	for i, a := range mask {
		got.Pix[i*4+3] = a
	}
	if !bytes.Equal(got.Pix, img.Pix) {
		t.Fatal("pixels differ")
	}
}
