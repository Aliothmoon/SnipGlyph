package save

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"image"

	"SnipGlyph/internal/imgio"
	"SnipGlyph/internal/simd"
)

// pdfImage is a picture as PDF streams.
type pdfImage struct {
	width, height int
	filter        string // the dictionary entries that say how data is packed
	data          []byte
	alpha         []byte // the soft mask, nil when opaque
}

func encodePDFImage(img *image.NRGBA, asJPEG bool, quality int) (pdfImage, error) {
	if !asJPEG {
		return losslessPDFImage(img)
	}
	jpg, err := imgio.EncodeJPEG(img, quality)
	return jpegPDFImage(jpg, img.Rect.Dx(), img.Rect.Dy()), err
}

func jpegPDFImage(jpg []byte, w, h int) pdfImage {
	return pdfImage{width: w, height: h, filter: "/Filter /DCTDecode", data: jpg}
}

// losslessPDFImage packs img as a PNG does: PDF readers take PNG image data as it is.
func losslessPDFImage(img *image.NRGBA) (pdfImage, error) {
	px := imgio.Pixels(img)
	w, h := img.Rect.Dx(), img.Rect.Dy()
	var alpha []byte
	if !simd.AllOpaque(px) {
		px = bytes.Clone(px)
		mask := make([]byte, w*h)
		for i := range mask {
			mask[i] = px[i*4+3]
			px[i*4+3] = 255
		}
		var err error
		if alpha, err = deflate(mask); err != nil {
			return pdfImage{}, err
		}
	}
	data, err := imgio.EncodePNG(rgbaToNRGBA(px, w, h), imgio.Small)
	if err != nil {
		return pdfImage{}, err
	}
	filter := fmt.Sprintf("/Filter /FlateDecode /DecodeParms << /Predictor 15 /Colors 3 /BitsPerComponent 8 /Columns %d >>", w)
	return pdfImage{width: w, height: h, filter: filter, data: pngImageData(data), alpha: alpha}, nil
}

// dict returns the image's dictionary entries. maskID is the object of its soft mask.
func (im pdfImage) dict(maskID int) string {
	d := fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceRGB /BitsPerComponent 8 %s", im.width, im.height, im.filter)
	if im.alpha != nil {
		d += fmt.Sprintf(" /SMask %d 0 R", maskID)
	}
	return d
}

func (im pdfImage) maskDict() string {
	return fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceGray /BitsPerComponent 8 /Filter /FlateDecode", im.width, im.height)
}

// pngImageData returns the zlib stream in the IDAT chunks of a well-formed PNG.
func pngImageData(png []byte) []byte {
	var out []byte
	for rest := png[8:]; len(rest) >= 12; {
		n := int(binary.BigEndian.Uint32(rest))
		if string(rest[4:8]) == "IDAT" {
			out = append(out, rest[8:8+n]...)
		}
		rest = rest[12+n:]
	}
	return out
}

func deflate(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
