package save

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"math"
)

// PDFPagePreset selects paper geometry (or original image dimensions).
type PDFPagePreset string

const (
	PDFOriginal PDFPagePreset = "original"
	PDFA4       PDFPagePreset = "a4"
	PDFA3       PDFPagePreset = "a3"
	PDFA5       PDFPagePreset = "a5"
	PDFB5       PDFPagePreset = "b5"
	PDFLetter   PDFPagePreset = "letter"
	PDFCustom   PDFPagePreset = "custom"
)

// PDFTemplate selects single-image pagination, multi-up grids, or centered ID card front/back.
type PDFTemplate string

const (
	PDFSingle PDFTemplate = "single"
	PDFGrid2  PDFTemplate = "grid2"
	PDFGrid4  PDFTemplate = "grid4"
	PDFGrid6  PDFTemplate = "grid6"
	PDFGrid9  PDFTemplate = "grid9"
	PDFIDCard PDFTemplate = "idcard"
)

// PDFLayoutOptions controls multi-page & template PDF output.
type PDFLayoutOptions struct {
	Preset         PDFPagePreset
	CustomWidthMM  float64
	CustomHeightMM float64
	Landscape      bool
	MarginMM       float64
	Template       PDFTemplate
	UseJPEG        bool
	JPEGQuality    int // 1..100, default 90
	DPI            float64
}

// DefaultPDFLayoutOptions returns clean A4 single-image-per-page defaults.
func DefaultPDFLayoutOptions() PDFLayoutOptions {
	return PDFLayoutOptions{
		Preset:      PDFA4,
		MarginMM:    10,
		Template:    PDFSingle,
		UseJPEG:     true,
		JPEGQuality: 90,
		DPI:         96,
	}
}

const mmToPt = 72.0 / 25.4

func pdfPaperSizePt(opts PDFLayoutOptions, imgW, imgH int) (float64, float64) {
	dpi := opts.DPI
	if dpi <= 0 {
		dpi = 96
	}
	var wMM, hMM float64
	switch opts.Preset {
	case PDFOriginal:
		w := float64(max(1, imgW)) * 72.0 / dpi
		h := float64(max(1, imgH)) * 72.0 / dpi
		return w, h
	case PDFA3:
		wMM, hMM = 297, 420
	case PDFA5:
		wMM, hMM = 148, 210
	case PDFB5:
		wMM, hMM = 176, 250
	case PDFLetter:
		wMM, hMM = 215.9, 279.4
	case PDFCustom:
		wMM = opts.CustomWidthMM
		hMM = opts.CustomHeightMM
		if wMM < 20 {
			wMM = 210
		}
		if hMM < 20 {
			hMM = 297
		}
	default:
		wMM, hMM = 210, 297
	}
	if opts.Landscape && opts.Template != PDFIDCard {
		wMM, hMM = hMM, wMM
	}
	return wMM * mmToPt, hMM * mmToPt
}

type pdfPlacedImg struct {
	imgIdx int
	x, y   float64
	w, h   float64
}

type pdfPageSpec struct {
	w, h   float64
	placed []pdfPlacedImg
}

func fitRectInBox(imgW, imgH int, bx, by, bw, bh float64) (x, y, w, h float64) {
	if imgW <= 0 || imgH <= 0 || bw <= 0 || bh <= 0 {
		return bx, by, max(1, bw), max(1, bh)
	}
	scale := math.Min(bw/float64(imgW), bh/float64(imgH))
	w = float64(imgW) * scale
	h = float64(imgH) * scale
	x = bx + (bw-w)*0.5
	y = by + (bh-h)*0.5
	return x, y, w, h
}

func planPDFPages(images []*image.NRGBA, opts PDFLayoutOptions) []pdfPageSpec {
	margin := max(0.0, opts.MarginMM) * mmToPt
	if opts.Preset == PDFOriginal && opts.Template == PDFSingle {
		margin = 0
	}
	switch opts.Template {
	case PDFIDCard:
		idOpts := opts
		if idOpts.Preset == "" || idOpts.Preset == PDFOriginal {
			idOpts.Preset = PDFA4
		}
		idOpts.Landscape = false
		pw, ph := pdfPaperSizePt(idOpts, 0, 0)
		cardW := 85.6 * mmToPt
		cardH := 54.0 * mmToPt
		gap := 18.0 * mmToPt
		var pages []pdfPageSpec
		for i := 0; i < len(images); i += 2 {
			var placed []pdfPlacedImg
			cx := (pw - cardW) * 0.5
			topY := ph*0.5 + gap*0.5
			botY := ph*0.5 - gap*0.5 - cardH
			b0 := images[i].Bounds()
			x0, y0, w0, h0 := fitRectInBox(b0.Dx(), b0.Dy(), cx, topY, cardW, cardH)
			placed = append(placed, pdfPlacedImg{imgIdx: i, x: x0, y: y0, w: w0, h: h0})
			if i+1 < len(images) {
				b1 := images[i+1].Bounds()
				x1, y1, w1, h1 := fitRectInBox(b1.Dx(), b1.Dy(), cx, botY, cardW, cardH)
				placed = append(placed, pdfPlacedImg{imgIdx: i + 1, x: x1, y: y1, w: w1, h: h1})
			}
			pages = append(pages, pdfPageSpec{w: pw, h: ph, placed: placed})
		}
		return pages

	case PDFGrid2, PDFGrid4, PDFGrid6, PDFGrid9:
		cols, rows := 1, 2
		switch opts.Template {
		case PDFGrid4:
			cols, rows = 2, 2
		case PDFGrid6:
			cols, rows = 2, 3
		case PDFGrid9:
			cols, rows = 3, 3
		}
		if opts.Landscape && cols < rows {
			cols, rows = rows, cols
		}
		gridOpts := opts
		if gridOpts.Preset == "" || gridOpts.Preset == PDFOriginal {
			gridOpts.Preset = PDFA4
		}
		pw, ph := pdfPaperSizePt(gridOpts, 0, 0)
		gap := 6.0 * mmToPt
		availW := max(10.0, pw-margin*2-gap*float64(cols-1))
		availH := max(10.0, ph-margin*2-gap*float64(rows-1))
		cellW := availW / float64(cols)
		cellH := availH / float64(rows)
		perPage := cols * rows

		var pages []pdfPageSpec
		for start := 0; start < len(images); start += perPage {
			var placed []pdfPlacedImg
			for k := 0; k < perPage && start+k < len(images); k++ {
				r := k / cols
				c := k % cols
				bx := margin + float64(c)*(cellW+gap)
				by := ph - margin - float64(r+1)*cellH - float64(r)*gap
				b := images[start+k].Bounds()
				x, y, w, h := fitRectInBox(b.Dx(), b.Dy(), bx, by, cellW, cellH)
				placed = append(placed, pdfPlacedImg{imgIdx: start + k, x: x, y: y, w: w, h: h})
			}
			pages = append(pages, pdfPageSpec{w: pw, h: ph, placed: placed})
		}
		return pages

	default:
		pages := make([]pdfPageSpec, 0, len(images))
		for i, img := range images {
			b := img.Bounds()
			pw, ph := pdfPaperSizePt(opts, b.Dx(), b.Dy())
			availW := max(10.0, pw-margin*2)
			availH := max(10.0, ph-margin*2)
			x, y, w, h := fitRectInBox(b.Dx(), b.Dy(), margin, margin, availW, availH)
			pages = append(pages, pdfPageSpec{
				w: pw, h: ph,
				placed: []pdfPlacedImg{{imgIdx: i, x: x, y: y, w: w, h: h}},
			})
		}
		return pages
	}
}

// EncodeMultiPagePDF builds a self-contained PDF 1.4 document laying out images across one or
// more pages according to opts (paper size, orientation, margin, single/grid/ID-card template).
// Image streams are written sequentially into the output buffer while reusing encoding scratch
// buffers and a single zlib.Writer to minimize peak heap retention.
func EncodeMultiPagePDF(images []*image.NRGBA, opts PDFLayoutOptions) ([]byte, error) {
	valid := make([]*image.NRGBA, 0, len(images))
	for _, im := range images {
		if im != nil && !im.Bounds().Empty() {
			valid = append(valid, im)
		}
	}
	if len(valid) == 0 {
		return nil, errors.New("save: no valid images for PDF")
	}
	if opts.Preset == "" {
		opts.Preset = PDFA4
	}
	if opts.Template == "" {
		opts.Template = PDFSingle
	}
	q := opts.JPEGQuality
	if q <= 0 || q > 100 {
		q = 90
	}

	pages := planPDFPages(valid, opts)

	var pdf bytes.Buffer
	pdf.WriteString("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	nextID := 1
	allocID := func() int {
		id := nextID
		nextID++
		return id
	}
	catID := allocID()
	pagesID := allocID()
	pageIDs := make([]int, len(pages))
	contentIDs := make([]int, len(pages))
	for i := range pages {
		pageIDs[i] = allocID()
		contentIDs[i] = allocID()
	}

	offsets := make([]int, 2+len(pages)*2+len(valid)*2+1)
	setOffset := func(id, off int) {
		if id >= len(offsets) {
			grown := make([]int, id+16)
			copy(grown, offsets)
			offsets = grown
		}
		offsets[id] = off
	}
	writeObj := func(id int, body string) {
		setOffset(id, pdf.Len())
		fmt.Fprintf(&pdf, "%d 0 obj\n%s\nendobj\n", id, body)
	}
	writeStreamObj := func(id int, dict string, stream []byte) {
		setOffset(id, pdf.Len())
		if dict != "" {
			fmt.Fprintf(&pdf, "%d 0 obj\n<< %s /Length %d >>\nstream\n", id, dict, len(stream))
		} else {
			fmt.Fprintf(&pdf, "%d 0 obj\n<< /Length %d >>\nstream\n", id, len(stream))
		}
		pdf.Write(stream)
		pdf.WriteString("\nendstream\nendobj\n")
	}

	writeObj(catID, fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R >>", pagesID))
	var kids bytes.Buffer
	kids.WriteByte('[')
	for i, pid := range pageIDs {
		if i > 0 {
			kids.WriteByte(' ')
		}
		fmt.Fprintf(&kids, "%d 0 R", pid)
	}
	kids.WriteByte(']')
	writeObj(pagesID, fmt.Sprintf("<< /Type /Pages /Kids %s /Count %d >>", kids.String(), len(pageIDs)))

	imgObjIDs := make([]int, len(valid))
	var (
		rgbBuf   []byte
		alphaBuf []byte
		compBuf  bytes.Buffer
		zw       *zlib.Writer
	)
	zCompressInto := func(raw []byte) ([]byte, error) {
		compBuf.Reset()
		if zw == nil {
			zw = zlib.NewWriter(&compBuf)
		} else {
			zw.Reset(&compBuf)
		}
		if _, err := zw.Write(raw); err != nil {
			_ = zw.Close()
			return nil, err
		}
		if err := zw.Close(); err != nil {
			return nil, err
		}
		return compBuf.Bytes(), nil
	}

	for i, img := range valid {
		b := img.Bounds()
		w, h := b.Dx(), b.Dy()
		id := allocID()
		imgObjIDs[i] = id
		if opts.UseJPEG {
			compBuf.Reset()
			if err := jpeg.Encode(&compBuf, flattenOverWhiteReadOnly(img), &jpeg.Options{Quality: q}); err != nil {
				return nil, err
			}
			dict := fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode", w, h)
			writeStreamObj(id, dict, compBuf.Bytes())
			continue
		}

		needRGB := w * h * 3
		if cap(rgbBuf) < needRGB {
			rgbBuf = make([]byte, needRGB)
		} else {
			rgbBuf = rgbBuf[:needRGB]
		}
		needAlpha := w * h
		if cap(alphaBuf) < needAlpha {
			alphaBuf = make([]byte, needAlpha)
		} else {
			alphaBuf = alphaBuf[:needAlpha]
		}
		hasAlpha := false
		ri, ai := 0, 0
		ox := (b.Min.X - img.Rect.Min.X) * 4
		for y := b.Min.Y; y < b.Max.Y; y++ {
			row := img.Pix[(y-img.Rect.Min.Y)*img.Stride+ox:]
			for x := 0; x < w; x++ {
				o := x * 4
				rgbBuf[ri] = row[o]
				rgbBuf[ri+1] = row[o+1]
				rgbBuf[ri+2] = row[o+2]
				a := row[o+3]
				alphaBuf[ai] = a
				if a < 255 {
					hasAlpha = true
				}
				ri += 3
				ai++
			}
		}

		zRGB, err := zCompressInto(rgbBuf)
		if err != nil {
			return nil, err
		}
		if hasAlpha {
			smaskID := allocID()
			dict := fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /FlateDecode /SMask %d 0 R", w, h, smaskID)
			writeStreamObj(id, dict, zRGB)
			zA, err := zCompressInto(alphaBuf)
			if err != nil {
				return nil, err
			}
			smDict := fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceGray /BitsPerComponent 8 /Filter /FlateDecode", w, h)
			writeStreamObj(smaskID, smDict, zA)
		} else {
			dict := fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /FlateDecode", w, h)
			writeStreamObj(id, dict, zRGB)
		}
	}

	var xobj bytes.Buffer
	var content bytes.Buffer
	for pi, pg := range pages {
		xobj.Reset()
		content.Reset()
		for _, pl := range pg.placed {
			fmt.Fprintf(&xobj, "/Im%d %d 0 R ", pl.imgIdx, imgObjIDs[pl.imgIdx])
			fmt.Fprintf(&content, "q %.2f 0 0 %.2f %.2f %.2f cm /Im%d Do Q\n", pl.w, pl.h, pl.x, pl.y, pl.imgIdx)
		}
		pageBody := fmt.Sprintf(
			"<< /Type /Page /Parent %d 0 R /MediaBox [0 0 %.2f %.2f] /Resources << /XObject << %s>> >> /Contents %d 0 R >>",
			pagesID, pg.w, pg.h, xobj.String(), contentIDs[pi],
		)
		writeObj(pageIDs[pi], pageBody)
		writeStreamObj(contentIDs[pi], "", content.Bytes())
	}

	xrefPos := pdf.Len()
	fmt.Fprintf(&pdf, "xref\n0 %d\n0000000000 65535 f \n", nextID)
	for id := 1; id < nextID; id++ {
		fmt.Fprintf(&pdf, "%010d 00000 n \n", offsets[id])
	}
	fmt.Fprintf(&pdf, "trailer\n<< /Size %d /Root %d 0 R >>\nstartxref\n%d\n%%%%EOF\n", nextID, catID, xrefPos)
	return pdf.Bytes(), nil
}

// EncodeSeparatePDFsStream encodes each valid image into a standalone single-page PDF and
// passes it to onFile immediately so callers writing to disk avoid holding all PDFs in RAM.
func EncodeSeparatePDFsStream(images []*image.NRGBA, opts PDFLayoutOptions, onFile func(idx int, pdf []byte) error) error {
	if len(images) == 0 {
		return errors.New("save: no valid images for PDF")
	}
	singleOpts := opts
	singleOpts.Template = PDFSingle
	var single [1]*image.NRGBA
	idx := 0
	for _, im := range images {
		if im == nil || im.Bounds().Empty() {
			continue
		}
		single[0] = im
		b, err := EncodeMultiPagePDF(single[:], singleOpts)
		if err != nil {
			return err
		}
		if onFile != nil {
			if err := onFile(idx, b); err != nil {
				return err
			}
		}
		idx++
	}
	return nil
}

// EncodeSeparatePDFs exports each valid image as its own standalone single-page PDF file.
func EncodeSeparatePDFs(images []*image.NRGBA, opts PDFLayoutOptions) ([][]byte, error) {
	if len(images) == 0 {
		return nil, errors.New("save: no valid images for PDF")
	}
	out := make([][]byte, 0, len(images))
	err := EncodeSeparatePDFsStream(images, opts, func(_ int, b []byte) error {
		out = append(out, b)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
