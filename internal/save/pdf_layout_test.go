package save

import (
	"bytes"
	"image"
	"image/color"
	"testing"
)

func makeTestPDFImg(w, h int, c color.NRGBA) *image.NRGBA {
	im := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			im.SetNRGBA(x, y, c)
		}
	}
	return im
}

func TestEncodeMultiPagePDFSingleAndGrid(t *testing.T) {
	imgs := []*image.NRGBA{
		makeTestPDFImg(200, 120, color.NRGBA{R: 220, G: 60, B: 60, A: 255}),
		makeTestPDFImg(200, 120, color.NRGBA{R: 60, G: 180, B: 90, A: 255}),
		makeTestPDFImg(200, 120, color.NRGBA{R: 60, G: 100, B: 220, A: 255}),
		makeTestPDFImg(200, 120, color.NRGBA{R: 230, G: 190, B: 40, A: 255}),
		makeTestPDFImg(200, 120, color.NRGBA{R: 150, G: 80, B: 200, A: 255}),
	}

	opts := DefaultPDFLayoutOptions()
	pdf, err := EncodeMultiPagePDF(imgs, opts)
	if err != nil {
		t.Fatalf("EncodeMultiPagePDF single: %v", err)
	}
	if !bytes.HasPrefix(pdf, []byte("%PDF-1.4")) || !bytes.Contains(pdf, []byte("/Count 5")) || !bytes.Contains(pdf, []byte("%%EOF")) {
		t.Fatalf("invalid 5-page PDF output (len=%d)", len(pdf))
	}

	gridOpts := opts
	gridOpts.Template = PDFGrid4
	gridOpts.UseJPEG = false
	pdfGrid, err := EncodeMultiPagePDF(imgs, gridOpts)
	if err != nil {
		t.Fatalf("EncodeMultiPagePDF grid4: %v", err)
	}
	if !bytes.Contains(pdfGrid, []byte("/Count 2")) {
		t.Fatalf("expected 2 pages for 5 images in grid4")
	}

	idOpts := DefaultPDFLayoutOptions()
	idOpts.Template = PDFIDCard
	pdfID, err := EncodeMultiPagePDF(imgs[:2], idOpts)
	if err != nil {
		t.Fatalf("EncodeMultiPagePDF idcard: %v", err)
	}
	if !bytes.Contains(pdfID, []byte("/Count 1")) || !bytes.Contains(pdfID, []byte("/Im0 Do")) || !bytes.Contains(pdfID, []byte("/Im1 Do")) {
		t.Fatalf("expected both front & back images on 1 ID card page")
	}

	sep, err := EncodeSeparatePDFs(imgs[:3], opts)
	if err != nil || len(sep) != 3 {
		t.Fatalf("EncodeSeparatePDFs = (%d, %v), want 3", len(sep), err)
	}
}

func TestEncodeMultiPagePDFAlphaSMaskAndStreamSeparate(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 32, 24))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = 40, 120, 220, 128
	}
	opts := DefaultPDFLayoutOptions()
	opts.UseJPEG = false
	pdf, err := EncodeMultiPagePDF([]*image.NRGBA{img}, opts)
	if err != nil {
		t.Fatalf("EncodeMultiPagePDF flate alpha: %v", err)
	}
	if !bytes.Contains(pdf, []byte("/SMask ")) || !bytes.Contains(pdf, []byte("%%EOF")) {
		t.Fatalf("expected /SMask in semi-transparent flate PDF")
	}

	count := 0
	if err := EncodeSeparatePDFsStream([]*image.NRGBA{img, img}, opts, func(idx int, b []byte) error {
		if idx != count || !bytes.HasPrefix(b, []byte("%PDF-1.4")) {
			t.Fatalf("unexpected stream callback idx=%d len=%d", idx, len(b))
		}
		count++
		return nil
	}); err != nil || count != 2 {
		t.Fatalf("EncodeSeparatePDFsStream = (%d, %v), want 2", count, err)
	}
}
