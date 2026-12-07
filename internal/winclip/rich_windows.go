//go:build windows

package winclip

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"os"
	"strings"
)

// RichContent holds decoded multi-format clipboard content for auto-routing.
type RichContent struct {
	Text  string
	HTML  string
	Image *image.NRGBA
	Files []string
}

var (
	cfHTMLFormat uint32
	cfPNGFormat  uint32
)

func ensureRichFormats() {
	if cfHTMLFormat == 0 {
		cfHTMLFormat = RegisterFormat("HTML Format")
	}
	if cfPNGFormat == 0 {
		cfPNGFormat = RegisterFormat("PNG")
	}
}

// ReadRich inspects the current Windows clipboard and extracts files, image, HTML fragment, and plain text.
func ReadRich(ctx context.Context) (RichContent, error) {
	ensureRichFormats()
	cb, err := Open(ctx)
	if err != nil {
		return RichContent{}, err
	}
	defer cb.Close()

	var out RichContent
	if raw, err := cb.Data(CFHDrop); err == nil && len(raw) > 0 {
		if paths, err := DecodeDrop(raw); err == nil {
			out.Files = paths
		}
	}
	if cfPNGFormat != 0 {
		if raw, err := cb.Data(cfPNGFormat); err == nil && len(raw) > 0 {
			if img, err := png.Decode(bytes.NewReader(raw)); err == nil {
				out.Image = toNRGBA(img)
			}
		}
	}
	if out.Image == nil {
		if raw, err := cb.Data(CFDIB); err == nil && len(raw) > 0 {
			if img, err := DecodeDIB(raw); err == nil {
				out.Image = img
			}
		}
	}
	if cfHTMLFormat != 0 {
		if raw, err := cb.Data(cfHTMLFormat); err == nil && len(raw) > 0 {
			out.HTML = extractCFHTMLFragment(string(raw))
		}
	}
	if txt, err := cb.Text(); err == nil {
		out.Text = txt
	}
	return out, nil
}

// SetImage writes an image to the Windows clipboard as DIB + PNG (and optionally attaches a temp PNG file
// when transparent or attachFile is requested, matching `复制图像为文件` setting).
func SetImage(ctx context.Context, img *image.NRGBA, attachFileIfTransparent bool) error {
	if img == nil {
		return nil
	}
	ensureRichFormats()
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, img)
	dib := EncodeDIB(img)

	items := []Item{
		{Format: CFDIB, Data: dib},
	}
	if cfPNGFormat != 0 && pngBuf.Len() > 0 {
		items = append(items, Item{Format: cfPNGFormat, Data: pngBuf.Bytes()})
	}
	if attachFileIfTransparent && !isOpaque(img) && pngBuf.Len() > 0 {
		if tmp, err := os.CreateTemp("", "snipglyph-clip-*.png"); err == nil {
			_, _ = tmp.Write(pngBuf.Bytes())
			path := tmp.Name()
			_ = tmp.Close()
			if drop := EncodeDrop([]string{path}); len(drop) > 0 {
				items = append(items, Item{Format: CFHDrop, Data: drop})
			}
		}
	}
	return Write(ctx, items, WriteOptions{})
}

// SetImageAndFile writes BOTH raster bitmap (DIB/PNG) AND file path (HDROP) to the clipboard simultaneously
//.
func SetImageAndFile(ctx context.Context, img *image.NRGBA, filePath string) error {
	ensureRichFormats()
	var items []Item
	if img != nil {
		items = append(items, Item{Format: CFDIB, Data: EncodeDIB(img)})
		var pngBuf bytes.Buffer
		if png.Encode(&pngBuf, img) == nil && cfPNGFormat != 0 {
			items = append(items, Item{Format: cfPNGFormat, Data: pngBuf.Bytes()})
		}
	}
	if filePath != "" {
		if drop := EncodeDrop([]string{filePath}); len(drop) > 0 {
			items = append(items, Item{Format: CFHDrop, Data: drop})
		}
	}
	if len(items) == 0 {
		return nil
	}
	return Write(ctx, items, WriteOptions{})
}

// SetFiles places local file paths onto the Windows clipboard (CF_HDROP).
func SetFiles(ctx context.Context, paths []string) error {
	drop := EncodeDrop(paths)
	if len(drop) == 0 {
		return nil
	}
	return Write(ctx, []Item{{Format: CFHDrop, Data: drop}}, WriteOptions{})
}

func extractCFHTMLFragment(raw string) string {
	const startTag = "<!--StartFragment-->"
	const endTag = "<!--EndFragment-->"
	if s := strings.Index(raw, startTag); s >= 0 {
		rest := raw[s+len(startTag):]
		if e := strings.Index(rest, endTag); e >= 0 {
			return strings.TrimSpace(rest[:e])
		}
	}
	if idx := strings.Index(raw, "<"); idx >= 0 {
		return strings.TrimSpace(raw[idx:])
	}
	return strings.TrimSpace(raw)
}

func toNRGBA(img image.Image) *image.NRGBA {
	if n, ok := img.(*image.NRGBA); ok {
		return n
	}
	b := img.Bounds()
	dst := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			dst.Set(x, y, img.At(b.Min.X+x, b.Min.Y+y))
		}
	}
	return dst
}
