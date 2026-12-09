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

	type imgObjInfo struct {
		objID   int
		smaskID int
		dict    string
		data    []byte
		smask   []byte
	}
	imgObjs := make([]imgObjInfo, len(valid))
	for i, img := range valid {
		b := img.Bounds()
		w, h := b.Dx(), b.Dy()
		id := allocID()
		if opts.UseJPEG {
			var buf bytes.Buffer
			if err := jpeg.Encode(&buf, flattenOverWhite(img), &jpeg.Options{Quality: q}); err != nil {
				return nil, err
			}
			imgObjs[i] = imgObjInfo{
				objID: id,
				dict:  fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode", w, h),
				data:  buf.Bytes(),
			}
		} else {
			rgb := make([]byte, w*h*3)
			alpha := make([]byte, w*h)
			hasAlpha := false
			ri, ai := 0, 0
			for y := b.Min.Y; y < b.Max.Y; y++ {
				row := img.Pix[(y-img.Rect.Min.Y)*img.Stride:]
				for x := b.Min.X; x < b.Max.X; x++ {
					o := (x - img.Rect.Min.X) * 4
					rgb[ri], rgb[ri+1], rgb[ri+2] = row[o], row[o+1], row[o+2]
					a := row[o+3]
					alpha[ai] = a
					if a < 255 {
						hasAlpha = true
					}
					ri += 3
					ai++
				}
			}
			zComp := func(raw []byte) ([]byte, error) {
				var zb bytes.Buffer
				zw := zlib.NewWriter(&zb)
				if _, err := zw.Write(raw); err != nil {
					return nil, err
				}
				if err := zw.Close(); err != nil {
					return nil, err
				}
				return zb.Bytes(), nil
			}
			zRGB, err := zComp(rgb)
			if err != nil {
				return nil, err
			}
			info := imgObjInfo{objID: id, data: zRGB}
			if hasAlpha {
				info.smaskID = allocID()
				zA, err := zComp(alpha)
				if err != nil {
					return nil, err
				}
				info.smask = zA
				info.dict = fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /FlateDecode /SMask %d 0 R", w, h, info.smaskID)
			} else {
				info.dict = fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /FlateDecode", w, h)
			}
			imgObjs[i] = info
		}
	}

	pageIDs := make([]int, len(pages))
	contentIDs := make([]int, len(pages))
	for i := range pages {
		pageIDs[i] = allocID()
		contentIDs[i] = allocID()
	}

	offsets := make([]int, nextID)
	writeObj := func(id int, body string) {
		offsets[id] = pdf.Len()
		fmt.Fprintf(&pdf, "%d 0 obj\n%s\nendobj\n", id, body)
	}
	writeStreamObj := func(id int, dict string, stream []byte) {
		offsets[id] = pdf.Len()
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

	for i, info := range imgObjs {
		writeStreamObj(info.objID, info.dict, info.data)
		if info.smaskID > 0 {
			b := valid[i].Bounds()
			smDict := fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceGray /BitsPerComponent 8 /Filter /FlateDecode", b.Dx(), b.Dy())
			writeStreamObj(info.smaskID, smDict, info.smask)
		}
	}

	for pi, pg := range pages {
		var xobj bytes.Buffer
		var content bytes.Buffer
		for _, pl := range pg.placed {
			fmt.Fprintf(&xobj, "/Im%d %d 0 R ", pl.imgIdx, imgObjs[pl.imgIdx].objID)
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

// EncodeSeparatePDFs exports each valid image as its own standalone single-page PDF file.
func EncodeSeparatePDFs(images []*image.NRGBA, opts PDFLayoutOptions) ([][]byte, error) {
	if len(images) == 0 {
		return nil, errors.New("save: no valid images for PDF")
	}
	out := make([][]byte, 0, len(images))
	for _, im := range images {
		if im == nil || im.Bounds().Empty() {
			continue
		}
		singleOpts := opts
		singleOpts.Template = PDFSingle
		b, err := EncodeMultiPagePDF([]*image.NRGBA{im}, singleOpts)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}
