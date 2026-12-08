//go:build windows

package winclip

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// RichContent holds decoded multi-format clipboard content for auto-routing.
type RichContent struct {
	Text  string
	HTML  string
	Image *image.NRGBA
	Files []string
}

var (
	cfHTMLFormat   uint32
	cfPNGFormat    uint32
	fastPNGEncoder = png.Encoder{CompressionLevel: png.BestSpeed}
	tempClipMu     sync.Mutex
)

func ensureRichFormats() {
	if cfHTMLFormat == 0 {
		cfHTMLFormat = RegisterFormat("HTML Format")
	}
	if cfPNGFormat == 0 {
		cfPNGFormat = RegisterFormat("PNG")
	}
}

func tempClipDir() string {
	return filepath.Join(os.TempDir(), "SnipGlyph", "clip")
}

// CleanupTempFiles removes temporary transparent PNG files created for CF_HDROP clipboard pastes.
func CleanupTempFiles() {
	tempClipMu.Lock()
	defer tempClipMu.Unlock()
	_ = os.RemoveAll(tempClipDir())
}

func writeTempClipPNG(pngBytes []byte) (string, error) {
	tempClipMu.Lock()
	defer tempClipMu.Unlock()

	dir := tempClipDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	// Prune older temporary clipboard PNGs, keeping at most the 2 newest recent files
	// so pasting the previous transparent screenshot still works while preventing temp leaks.
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 2 {
		type fileAge struct {
			path string
			mod  time.Time
		}
		files := make([]fileAge, 0, len(entries))
		cutoff := time.Now().Add(-15 * time.Minute)
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			full := filepath.Join(dir, e.Name())
			fi, err := e.Info()
			if err != nil || fi.ModTime().Before(cutoff) {
				_ = os.Remove(full)
				continue
			}
			files = append(files, fileAge{path: full, mod: fi.ModTime()})
		}
		slices.SortFunc(files, func(a, b fileAge) int {
			return b.mod.Compare(a.mod)
		})
		for i := 2; i < len(files); i++ {
			_ = os.Remove(files[i].path)
		}
	}

	name := fmt.Sprintf("clip-%d.png", time.Now().UnixNano())
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, pngBytes, 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// encodeImagePair encodes CFDIB and BestSpeed PNG concurrently for large images.
func encodeImagePair(img *image.NRGBA) (dib []byte, pngBytes []byte) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w*h >= 256*256 {
		var wg sync.WaitGroup
		var pngBuf bytes.Buffer
		wg.Add(2)
		go func() {
			defer wg.Done()
			dib = EncodeDIB(img)
		}()
		go func() {
			defer wg.Done()
			_ = fastPNGEncoder.Encode(&pngBuf, img)
		}()
		wg.Wait()
		pngBytes = pngBuf.Bytes()
		return dib, pngBytes
	}
	var pngBuf bytes.Buffer
	_ = fastPNGEncoder.Encode(&pngBuf, img)
	return EncodeDIB(img), pngBuf.Bytes()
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
	dib, pngBytes := encodeImagePair(img)

	items := []Item{
		{Format: CFDIB, Data: dib},
	}
	if cfPNGFormat != 0 && len(pngBytes) > 0 {
		items = append(items, Item{Format: cfPNGFormat, Data: pngBytes})
	}
	if attachFileIfTransparent && !isOpaque(img) && len(pngBytes) > 0 {
		if path, err := writeTempClipPNG(pngBytes); err == nil {
			if drop := EncodeDrop([]string{path}); len(drop) > 0 {
				items = append(items, Item{Format: CFHDrop, Data: drop})
			}
		}
	}
	return Write(ctx, items, WriteOptions{})
}

// SetImageAndFile writes BOTH raster bitmap (DIB/PNG) AND file path (HDROP) to the clipboard simultaneously.
func SetImageAndFile(ctx context.Context, img *image.NRGBA, filePath string) error {
	ensureRichFormats()
	var items []Item
	if img != nil {
		dib, pngBytes := encodeImagePair(img)
		items = append(items, Item{Format: CFDIB, Data: dib})
		if len(pngBytes) > 0 && cfPNGFormat != 0 {
			items = append(items, Item{Format: cfPNGFormat, Data: pngBytes})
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
