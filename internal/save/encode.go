package save

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"os"
	"path/filepath"
	"strings"
	"time"

	"SnipGlyph/internal/imgio"
	"SnipGlyph/internal/native"
	"SnipGlyph/internal/simd"
)

// Format selects the output container format.
type Format string

const (
	FormatPNG  Format = "png"
	FormatJPG  Format = "jpg"
	FormatBMP  Format = "bmp"
	FormatTIFF Format = "tiff"
	FormatWebP Format = "webp"
	FormatQOI  Format = "qoi"
	FormatPDF  Format = "pdf"
)

// EncodeOptions configures image encoding and metadata embedding.
type EncodeOptions struct {
	Quality    int       // 1..100 (JPG/WebP; PNG/TIFF/BMP lossless)
	WriteEXIF  bool      // Embed minimal EXIF (timestamp, software, dimensions)
	AppVersion string    // Optional app version tag for EXIF
	Now        time.Time // Timestamp for EXIF
}

// FormatFromExt infers a Format from a file extension or filename.
func FormatFromExt(name string) Format {
	if f, ok := formatForExt(filepath.Ext(name)); ok {
		return f
	}
	return FormatPNG
}

// formatForExt maps an extension (with or without the leading dot) to its Format.
func formatForExt(ext string) (Format, bool) {
	switch strings.ToLower(strings.TrimPrefix(ext, ".")) {
	case "png":
		return FormatPNG, true
	case "jpg", "jpeg":
		return FormatJPG, true
	case "bmp":
		return FormatBMP, true
	case "tif", "tiff":
		return FormatTIFF, true
	case "webp":
		return FormatWebP, true
	case "qoi":
		return FormatQOI, true
	case "pdf":
		return FormatPDF, true
	}
	return "", false
}

// EnsureFormatExt makes path's extension match the format actually written. An extension
// that already maps to format is kept (".jpeg" for JPG), another known one is replaced, and
// anything else — no extension, or a dotted stem such as "v1.2" — gets ".<format>" appended.
func EnsureFormatExt(path string, format Format) string {
	if format == "" {
		return path
	}
	ext := filepath.Ext(path)
	if f, ok := formatForExt(ext); ok {
		if f == format {
			return path
		}
		return strings.TrimSuffix(path, ext) + "." + string(format)
	}
	// Windows drops trailing dots and spaces from names, so "shot." would otherwise
	// become "shot..png".
	return strings.TrimRight(path, ". ") + "." + string(format)
}

// Encode encodes img into format bytes.
func Encode(img *image.NRGBA, format Format, opts EncodeOptions) ([]byte, error) {
	if img == nil || img.Bounds().Empty() {
		return nil, fmt.Errorf("empty image")
	}
	q := opts.Quality
	if q <= 0 || q > 100 {
		q = 95
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	ver := opts.AppVersion
	if ver == "" {
		ver = "SnipGlyph"
	}
	var exifBytes []byte
	if opts.WriteEXIF {
		exifBytes = buildMinimalEXIF(now, ver, img.Bounds().Dx(), img.Bounds().Dy())
	}

	switch format {
	case FormatPNG:
		data, err := imgio.EncodePNG(img, imgio.Small)
		if err != nil || len(exifBytes) == 0 {
			return data, err
		}
		return injectPNGEXIF(data, exifBytes), nil

	case FormatJPG:
		data, err := imgio.EncodeJPEG(img, q)
		if err != nil || len(exifBytes) == 0 {
			return data, err
		}
		return injectJPEGEXIF(data, exifBytes), nil

	case FormatBMP:
		return imgio.EncodeBMP(img)

	case FormatTIFF:
		return imgio.EncodeTIFF(img)

	case FormatWebP:
		w, h := img.Bounds().Dx(), img.Bounds().Dy()
		bgra := make([]byte, w*h*4)
		simd.SwizzleBGRADims(bgra, w*4, img.Pix, img.Stride, w, h, false)
		return native.EncodeWebPBGRA(bgra, w, h, q, exifBytes)

	case FormatQOI:
		return native.EncodeImageRGBA(imgio.Pixels(img), img.Bounds().Dx(), img.Bounds().Dy(), native.ExportParams{
			Format:       "qoi",
			Lossless:     true,
			MetadataMode: "strip",
		}, nil, nil)

	case FormatPDF:
		im, err := losslessPDFImage(img)
		if err != nil {
			return nil, err
		}
		return encodeSingleImagePDF(im, 96), nil

	default:
		return nil, fmt.Errorf("unsupported format: %s", format)
	}
}

// WriteImage encodes and writes img to path, creating parent directories and resolving conflicts.
func WriteImage(targetPath string, img *image.NRGBA, format Format, opts EncodeOptions, conflict ConflictPolicy) (string, error) {
	if format == "" {
		format = FormatFromExt(targetPath)
	}
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		return "", err
	}
	data, err := Encode(img, format, opts)
	if err != nil {
		return "", err
	}
	if conflict == ConflictOverwrite {
		if err := os.WriteFile(targetPath, data, 0o644); err != nil {
			return "", err
		}
		return targetPath, nil
	}

	ext := filepath.Ext(targetPath)
	stem := strings.TrimSuffix(targetPath, ext)
	for i := 0; i < 100000; i++ {
		cand := targetPath
		if i > 0 {
			cand = fmt.Sprintf("%s_%d%s", stem, i, ext)
		}
		f, openErr := os.OpenFile(cand, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if openErr != nil {
			if errors.Is(openErr, os.ErrExist) {
				continue
			}
			return "", openErr
		}
		_, wErr := f.Write(data)
		cErr := f.Close()
		if wErr != nil {
			_ = os.Remove(cand)
			return "", wErr
		}
		if cErr != nil {
			return "", cErr
		}
		return cand, nil
	}
	return "", fmt.Errorf("exhausted conflict suffix candidates for %s", targetPath)
}

// buildMinimalEXIF creates a valid little-endian TIFF/EXIF payload with Software, DateTime, ImageWidth, ImageLength.
func buildMinimalEXIF(now time.Time, software string, w, h int) []byte {
	softBytes := append([]byte(software), 0)
	dtBytes := append([]byte(now.Format("2006:01:02 15:04:05")), 0)

	// Header (8) + IFD count (2) + 4 entries (48) + nextIFD (4) = 62 bytes before value heap.
	const dataStart = 62
	softOff := uint32(dataStart)
	dtOff := softOff + uint32(len(softBytes))

	var buf bytes.Buffer
	buf.Write([]byte{'I', 'I'})
	_ = binary.Write(&buf, binary.LittleEndian, uint16(42))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(4))

	writeEntry := func(tag, typ uint16, count, valOrOff uint32) {
		_ = binary.Write(&buf, binary.LittleEndian, tag)
		_ = binary.Write(&buf, binary.LittleEndian, typ)
		_ = binary.Write(&buf, binary.LittleEndian, count)
		_ = binary.Write(&buf, binary.LittleEndian, valOrOff)
	}
	// Tags must be ascending: 0x0100 ImageWidth, 0x0101 ImageLength, 0x0131 Software, 0x0132 DateTime
	writeEntry(0x0100, 4, 1, uint32(w))
	writeEntry(0x0101, 4, 1, uint32(h))
	writeEntry(0x0131, 2, uint32(len(softBytes)), softOff)
	writeEntry(0x0132, 2, uint32(len(dtBytes)), dtOff)
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0)) // next IFD
	buf.Write(softBytes)
	buf.Write(dtBytes)
	return buf.Bytes()
}

// injectPNGEXIF inserts a PNG 1.5 eXIf chunk immediately after IHDR.
func injectPNGEXIF(pngBytes, exif []byte) []byte {
	// PNG signature (8) + IHDR chunk (4 len + 4 type + 13 data + 4 crc = 25) = 33 bytes.
	if len(pngBytes) < 33 {
		return pngBytes
	}
	var chunk bytes.Buffer
	_ = binary.Write(&chunk, binary.BigEndian, uint32(len(exif)))
	chunk.WriteString("eXIf")
	chunk.Write(exif)
	crc := crc32.NewIEEE()
	_, _ = crc.Write([]byte("eXIf"))
	_, _ = crc.Write(exif)
	_ = binary.Write(&chunk, binary.BigEndian, crc.Sum32())

	out := make([]byte, 0, len(pngBytes)+chunk.Len())
	out = append(out, pngBytes[:33]...)
	out = append(out, chunk.Bytes()...)
	out = append(out, pngBytes[33:]...)
	return out
}

// injectJPEGEXIF inserts an APP1 Exif\0\0 segment immediately after the SOI marker (0xFFD8).
func injectJPEGEXIF(jpgBytes, exif []byte) []byte {
	if len(jpgBytes) < 2 || jpgBytes[0] != 0xFF || jpgBytes[1] != 0xD8 {
		return jpgBytes
	}
	payloadLen := 6 + len(exif) + 2
	if payloadLen > 65535 {
		return jpgBytes
	}
	var seg bytes.Buffer
	seg.Write([]byte{0xFF, 0xE1})
	_ = binary.Write(&seg, binary.BigEndian, uint16(payloadLen))
	seg.Write([]byte{'E', 'x', 'i', 'f', 0, 0})
	seg.Write(exif)

	out := make([]byte, 0, len(jpgBytes)+seg.Len())
	out = append(out, jpgBytes[:2]...)
	out = append(out, seg.Bytes()...)
	out = append(out, jpgBytes[2:]...)
	return out
}

// encodeSingleImagePDF builds a one-page PDF 1.4 with the picture at its own size.
func encodeSingleImagePDF(im pdfImage, dpi float64) []byte {
	if dpi <= 0 {
		dpi = 96
	}
	ptW := float64(im.width) * 72.0 / dpi
	ptH := float64(im.height) * 72.0 / dpi

	var pdf bytes.Buffer
	pdf.WriteString("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	var offsets []int
	writeObj := func(id int, body string) {
		offsets = append(offsets, pdf.Len())
		fmt.Fprintf(&pdf, "%d 0 obj\n%s\nendobj\n", id, body)
	}
	writeStreamObj := func(id int, dict string, stream []byte) {
		offsets = append(offsets, pdf.Len())
		fmt.Fprintf(&pdf, "%d 0 obj\n<< %s /Length %d >>\nstream\n", id, dict, len(stream))
		pdf.Write(stream)
		pdf.WriteString("\nendstream\nendobj\n")
	}

	writeObj(1, "<< /Type /Catalog /Pages 2 0 R >>")
	writeObj(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	writeObj(3, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %.2f %.2f] /Resources << /XObject << /Im0 4 0 R >> >> /Contents 5 0 R >>", ptW, ptH))

	writeStreamObj(4, im.dict(6), im.data)
	writeStreamObj(5, "", fmt.Appendf(nil, "q %.2f 0 0 %.2f 0 0 cm /Im0 Do Q", ptW, ptH))
	if im.alpha != nil {
		writeStreamObj(6, im.maskDict(), im.alpha)
	}

	xrefPos := pdf.Len()
	fmt.Fprintf(&pdf, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, off := range offsets {
		fmt.Fprintf(&pdf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&pdf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xrefPos)
	return pdf.Bytes()
}
