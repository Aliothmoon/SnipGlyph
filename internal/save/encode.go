package save

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/image/bmp"
	"golang.org/x/image/tiff"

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
		var buf bytes.Buffer
		enc := png.Encoder{CompressionLevel: png.DefaultCompression}
		if err := enc.Encode(&buf, img); err != nil {
			return nil, err
		}
		if len(exifBytes) > 0 {
			return injectPNGEXIF(buf.Bytes(), exifBytes), nil
		}
		return buf.Bytes(), nil

	case FormatJPG:
		var buf bytes.Buffer
		flat := flattenOverWhiteReadOnly(img)
		if err := jpeg.Encode(&buf, flat, &jpeg.Options{Quality: q}); err != nil {
			return nil, err
		}
		if len(exifBytes) > 0 {
			return injectJPEGEXIF(buf.Bytes(), exifBytes), nil
		}
		return buf.Bytes(), nil

	case FormatBMP:
		var buf bytes.Buffer
		if err := bmp.Encode(&buf, img); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil

	case FormatTIFF:
		var buf bytes.Buffer
		if err := tiff.Encode(&buf, img, &tiff.Options{Compression: tiff.Deflate, Predictor: true}); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil

	case FormatWebP:
		bgra := nrgbaToBGRA(img)
		return native.EncodeWebPBGRA(bgra, img.Bounds().Dx(), img.Bounds().Dy(), q, exifBytes)

	case FormatQOI:
		rgba := imgToContiguousRGBA(img)
		return native.EncodeImageRGBA(rgba, img.Bounds().Dx(), img.Bounds().Dy(), native.ExportParams{
			Format:       "qoi",
			Lossless:     true,
			MetadataMode: "strip",
		}, nil, nil)

	case FormatPDF:
		return encodeSingleImagePDF(img)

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

func nrgbaToBGRA(img *image.NRGBA) []byte {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	out := make([]byte, w*h*4)
	for y := 0; y < h; y++ {
		srcRow := img.Pix[y*img.Stride : y*img.Stride+w*4]
		dstRow := out[y*w*4 : (y+1)*w*4]
		for x := 0; x < w*4; x += 4 {
			dstRow[x] = srcRow[x+2]
			dstRow[x+1] = srcRow[x+1]
			dstRow[x+2] = srcRow[x]
			dstRow[x+3] = srcRow[x+3]
		}
	}
	return out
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

// encodeSingleImagePDF builds a clean, self-contained PDF 1.4 wrapping img losslessly (FlateDecode RGB + optional SMask alpha).
func encodeSingleImagePDF(img *image.NRGBA) ([]byte, error) {
	return encodeSingleImagePDFOpts(img, false, 90, 96, nil)
}

func encodeSingleImagePDFOpts(img *image.NRGBA, useJPEG bool, jpegQuality int, dpi float64, preEncodedJPEG []byte) ([]byte, error) {
	if dpi <= 0 {
		dpi = 96
	}
	if useJPEG {
		b := img.Bounds()
		w, h := b.Dx(), b.Dy()
		jpgData := preEncodedJPEG
		if len(jpgData) == 0 {
			var buf bytes.Buffer
			q := jpegQuality
			if q <= 0 || q > 100 {
				q = 90
			}
			if err := jpeg.Encode(&buf, flattenOverWhiteReadOnly(img), &jpeg.Options{Quality: q}); err != nil {
				return nil, err
			}
			jpgData = buf.Bytes()
		}
		ptW := float64(w) * 72.0 / dpi
		ptH := float64(h) * 72.0 / dpi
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
		imgDict := fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode", w, h)
		writeStreamObj(4, imgDict, jpgData)
		content := fmt.Sprintf("q %.2f 0 0 %.2f 0 0 cm /Im0 Do Q", ptW, ptH)
		writeStreamObj(5, "", []byte(content))
		xrefPos := pdf.Len()
		fmt.Fprintf(&pdf, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
		for _, off := range offsets {
			fmt.Fprintf(&pdf, "%010d 00000 n \n", off)
		}
		fmt.Fprintf(&pdf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xrefPos)
		return pdf.Bytes(), nil
	}
	return encodeSingleImagePDFLossless(img, dpi)
}

func encodeSingleImagePDFLossless(img *image.NRGBA, dpi float64) ([]byte, error) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	rgb := make([]byte, w*h*3)
	alpha := make([]byte, w*h)
	hasAlpha := false
	for y := 0; y < h; y++ {
		row := img.Pix[y*img.Stride : y*img.Stride+w*4]
		for x := 0; x < w; x++ {
			rgb[(y*w+x)*3] = row[x*4]
			rgb[(y*w+x)*3+1] = row[x*4+1]
			rgb[(y*w+x)*3+2] = row[x*4+2]
			a := row[x*4+3]
			alpha[y*w+x] = a
			if a != 255 {
				hasAlpha = true
			}
		}
	}

	zCompress := func(in []byte) ([]byte, error) {
		var zbuf bytes.Buffer
		zw := zlib.NewWriter(&zbuf)
		if _, err := zw.Write(in); err != nil {
			return nil, err
		}
		if err := zw.Close(); err != nil {
			return nil, err
		}
		return zbuf.Bytes(), nil
	}

	zRGB, err := zCompress(rgb)
	if err != nil {
		return nil, err
	}
	var zAlpha []byte
	if hasAlpha {
		zAlpha, err = zCompress(alpha)
		if err != nil {
			return nil, err
		}
	}

	if dpi <= 0 {
		dpi = 96
	}
	ptW := float64(w) * 72.0 / dpi
	ptH := float64(h) * 72.0 / dpi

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

	imgDict := fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /FlateDecode", w, h)
	if hasAlpha {
		imgDict += " /SMask 6 0 R"
	}
	writeStreamObj(4, imgDict, zRGB)

	content := fmt.Sprintf("q %.2f 0 0 %.2f 0 0 cm /Im0 Do Q", ptW, ptH)
	writeStreamObj(5, "", []byte(content))

	if hasAlpha {
		maskDict := fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceGray /BitsPerComponent 8 /Filter /FlateDecode", w, h)
		writeStreamObj(6, maskDict, zAlpha)
	}

	xrefPos := pdf.Len()
	fmt.Fprintf(&pdf, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, off := range offsets {
		fmt.Fprintf(&pdf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&pdf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xrefPos)
	return pdf.Bytes(), nil
}

// flattenOverWhite composites any transparent or semi-transparent pixels onto
// an opaque white (#FFFFFF) background so rounded corners and drop shadows
// never turn black when encoded as JPEG.
// flattenOverWhiteReadOnly returns a zero-copy *image.RGBA view over src when src is
// tightly packed and fully opaque (safe for read-only consumers such as jpeg.Encode).
func flattenOverWhiteReadOnly(src *image.NRGBA) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	ox := b.Min.X - src.Rect.Min.X
	oy := b.Min.Y - src.Rect.Min.Y
	if ox == 0 && w*4 == src.Stride && simd.AllOpaque(src.Pix[oy*src.Stride:(oy+h)*src.Stride]) {
		return &image.RGBA{
			Pix:    src.Pix[oy*src.Stride : (oy+h)*src.Stride],
			Stride: src.Stride,
			Rect:   image.Rect(0, 0, w, h),
		}
	}
	return flattenOverWhite(src)
}

func flattenOverWhite(src *image.NRGBA) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	ox := b.Min.X - src.Rect.Min.X
	oy := b.Min.Y - src.Rect.Min.Y
	if ox == 0 && w*4 == src.Stride && simd.AllOpaque(src.Pix[oy*src.Stride:(oy+h)*src.Stride]) {
		copy(dst.Pix, src.Pix[oy*src.Stride:(oy+h)*src.Stride])
		return dst
	}
	for y := 0; y < h; y++ {
		sRow := src.Pix[(oy+y)*src.Stride+ox*4 : (oy+y)*src.Stride+(ox+w)*4]
		dRow := dst.Pix[y*dst.Stride : y*dst.Stride+w*4]
		if simd.AllOpaque(sRow) {
			copy(dRow, sRow)
			continue
		}
		for i := 0; i < w*4; i += 4 {
			sa := uint32(sRow[i+3])
			switch sa {
			case 255:
				dRow[i] = sRow[i]
				dRow[i+1] = sRow[i+1]
				dRow[i+2] = sRow[i+2]
			case 0:
				dRow[i] = 255
				dRow[i+1] = 255
				dRow[i+2] = 255
			default:
				inv := 255 - sa
				tr := uint32(sRow[i])*sa + 255*inv + 128
				tg := uint32(sRow[i+1])*sa + 255*inv + 128
				tb := uint32(sRow[i+2])*sa + 255*inv + 128
				dRow[i] = uint8((tr + (tr >> 8)) >> 8)
				dRow[i+1] = uint8((tg + (tg >> 8)) >> 8)
				dRow[i+2] = uint8((tb + (tb >> 8)) >> 8)
			}
			dRow[i+3] = 255
		}
	}
	return dst
}
