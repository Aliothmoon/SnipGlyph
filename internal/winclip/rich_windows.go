//go:build windows

package winclip

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"SnipGlyph/internal/imgio"
)

// RichContent holds decoded multi-format clipboard content for auto-routing.
type RichContent struct {
	Text string
	// HTML is the copied HTML document: the fragment in the context it was copied from,
	// with the style sheets and ancestors it needs to show as it did.
	HTML string
	// RawHTML holds the verbatim Windows CF_HTML bytes (including SourceURL header).
	RawHTML []byte
	Image   *image.NRGBA
	GIF     []byte
	Files   []string
}

var (
	cfHTMLFormat    uint32
	cfPNGFormat     uint32
	cfGIFFormat     uint32
	cfMimeGIFFormat uint32
	cfDropEffectFmt uint32
	tempClipMu      sync.Mutex
)

func ensureRichFormats() {
	if cfHTMLFormat == 0 {
		cfHTMLFormat = RegisterFormat("HTML Format")
	}
	if cfPNGFormat == 0 {
		cfPNGFormat = RegisterFormat("PNG")
	}
	if cfGIFFormat == 0 {
		cfGIFFormat = RegisterFormat("GIF")
	}
	if cfMimeGIFFormat == 0 {
		cfMimeGIFFormat = RegisterFormat("image/gif")
	}
	if cfDropEffectFmt == 0 {
		cfDropEffectFmt = RegisterFormat("Preferred DropEffect")
	}
}

func tempClipDir() string {
	return filepath.Join(os.TempDir(), "SnipGlyph", "clip")
}

// CleanupTempFiles removes temporary transparent PNG/GIF files created for CF_HDROP clipboard pastes.
func CleanupTempFiles() {
	tempClipMu.Lock()
	defer tempClipMu.Unlock()
	_ = os.RemoveAll(tempClipDir())
}

func pruneTempClipDirLocked(dir string, keep int, maxAge time.Duration) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) <= keep {
		return
	}
	type fileAge struct {
		path string
		mod  time.Time
	}
	files := make([]fileAge, 0, len(entries))
	cutoff := time.Now().Add(-maxAge)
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
	for i := keep; i < len(files); i++ {
		_ = os.Remove(files[i].path)
	}
}

func writeTempClipPNG(pngBytes []byte) (string, error) {
	tempClipMu.Lock()
	defer tempClipMu.Unlock()

	dir := tempClipDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	pruneTempClipDirLocked(dir, 2, 15*time.Minute)

	name := fmt.Sprintf("clip-%d.png", time.Now().UnixNano())
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, pngBytes, 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// WriteTempClipGIF materializes raw animated GIF bytes into %TEMP%\SnipGlyph\clip\clip-<hash>.gif
// so chat clients, browsers, and Explorer receive a real .gif file via CF_HDROP.
func WriteTempClipGIF(gifBytes []byte) (string, error) {
	if !IsGIFBytes(gifBytes) {
		return "", errors.New("not a valid GIF stream")
	}
	tempClipMu.Lock()
	defer tempClipMu.Unlock()

	dir := tempClipDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	pruneTempClipDirLocked(dir, 2, 15*time.Minute)

	sum := sha256.Sum256(gifBytes)
	name := "clip-" + hex.EncodeToString(sum[:8]) + ".gif"
	path := filepath.Join(dir, name)
	if fi, err := os.Stat(path); err == nil && fi.Size() == int64(len(gifBytes)) {
		now := time.Now()
		_ = os.Chtimes(path, now, now)
		return path, nil
	}
	if err := os.WriteFile(path, gifBytes, 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// WriteTempClipFiles writes files back under %TEMP%\SnipGlyph\clip\set-<hash>, keeping their
// names, so they can be pasted as a file copy after their originals were deleted. Folders
// written over an hour ago are removed.
func WriteTempClipFiles(names []string, data [][]byte) ([]string, error) {
	if len(names) != len(data) {
		return nil, errors.New("names and data differ in length")
	}
	sum := sha256.New()
	for i := range data {
		sum.Write([]byte(names[i]))
		sum.Write(data[i])
	}
	tempClipMu.Lock()
	defer tempClipMu.Unlock()
	root := tempClipDir()
	setName := "set-" + hex.EncodeToString(sum.Sum(nil)[:8])
	if entries, err := os.ReadDir(root); err == nil {
		cutoff := time.Now().Add(-time.Hour)
		for _, e := range entries {
			if fi, err := e.Info(); err == nil && e.IsDir() && strings.HasPrefix(e.Name(), "set-") &&
				e.Name() != setName && fi.ModTime().Before(cutoff) {
				_ = os.RemoveAll(filepath.Join(root, e.Name()))
			}
		}
	}
	dir := filepath.Join(root, setName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	now := time.Now()
	_ = os.Chtimes(dir, now, now)
	used := make(map[string]bool, len(names))
	out := make([]string, len(names))
	for i, name := range names {
		name = filepath.Base(name)
		if name == "." || name == string(filepath.Separator) || used[strings.ToLower(name)] {
			name = fmt.Sprintf("%d-%s", i+1, name)
		}
		used[strings.ToLower(name)] = true
		path := filepath.Join(dir, name)
		if fi, err := os.Stat(path); err != nil || fi.Size() != int64(len(data[i])) {
			if err := os.WriteFile(path, data[i], 0o644); err != nil {
				return nil, err
			}
		}
		out[i] = path
	}
	return out, nil
}

// GIFClipboardItems builds the ordered clipboard format slice for an animated GIF:
// 1. CF_HDROP (.gif file) + Preferred DropEffect (DROPEFFECT_COPY) — preferred by NTQQ, WeChat, Telegram, Feishu, Explorer, Chromium
// 2. "GIF" & "image/gif" — preferred by rich web/native GIF stream consumers
// Static "PNG" and CF_DIB are intentionally omitted so Electron/Chromium apps (NTQQ, Discord, Chrome, Feishu)
// never take a 1-frame static bitmap branch instead of pasting the animated .gif file.
func GIFClipboardItems(gifBytes []byte, existingFilePath string) ([]Item, error) {
	if !IsGIFBytes(gifBytes) {
		return nil, errors.New("not a valid GIF stream")
	}
	ensureRichFormats()
	if w, h := imgio.Size(gifBytes); w == 0 || h == 0 {
		return nil, errors.New("invalid GIF dimensions")
	}

	filePath := ""
	if existingFilePath != "" && strings.EqualFold(filepath.Ext(existingFilePath), ".gif") {
		if fi, err := os.Stat(existingFilePath); err == nil && !fi.IsDir() {
			filePath = existingFilePath
		}
	}
	if filePath == "" {
		p, err := WriteTempClipGIF(gifBytes)
		if err != nil {
			return nil, err
		}
		filePath = p
	}

	var items []Item
	if drop := EncodeDrop([]string{filePath}); len(drop) > 0 {
		items = append(items, Item{Format: CFHDrop, Data: drop})
		if cfDropEffectFmt != 0 {
			items = append(items, Item{Format: cfDropEffectFmt, Data: []byte{1, 0, 0, 0}})
		}
	}
	if cfGIFFormat != 0 {
		items = append(items, Item{Format: cfGIFFormat, Data: gifBytes})
	}
	if cfMimeGIFFormat != 0 {
		items = append(items, Item{Format: cfMimeGIFFormat, Data: gifBytes})
	}
	return items, nil
}

// SetGIFBytes writes an animated GIF to the Windows clipboard across CF_HDROP, "GIF", "image/gif", and fallback CF_DIB.
func SetGIFBytes(ctx context.Context, gifBytes []byte) error {
	items, err := GIFClipboardItems(gifBytes, "")
	if err != nil || len(items) == 0 {
		return err
	}
	return Write(ctx, items, WriteOptions{})
}

// encodeImagePair encodes img as a DIB and a PNG at once. The PNG is nil if it fails.
func encodeImagePair(img *image.NRGBA) (dib []byte, pngBytes []byte) {
	var wg sync.WaitGroup
	wg.Go(func() { dib = EncodeDIB(img) })
	pngBytes, _ = imgio.EncodePNG(img, imgio.Fast)
	wg.Wait()
	return dib, pngBytes
}

// ReadRich inspects the current Windows clipboard and extracts files, animated GIF, image, HTML fragment, and plain text.
// It copies raw bytes and closes the global Windows clipboard lock before doing any disk reads or image decoding.
func ReadRich(ctx context.Context) (RichContent, error) {
	ensureRichFormats()
	cb, err := Open(ctx)
	if err != nil {
		return RichContent{}, err
	}
	var (
		rawDrop  []byte
		rawHTML  []byte
		rawGIF   []byte
		rawPNG   []byte
		rawDIBV5 []byte
		rawDIB   []byte
		text     string
	)
	if raw, err := cb.Data(CFHDrop); err == nil && len(raw) > 0 {
		rawDrop = raw
	}
	if cfHTMLFormat != 0 {
		if raw, err := cb.Data(cfHTMLFormat); err == nil && len(raw) > 0 {
			rawHTML = raw
		}
	}
	if cfGIFFormat != 0 {
		if raw, err := cb.Data(cfGIFFormat); err == nil && IsGIFBytes(raw) {
			rawGIF = raw
		}
	}
	if len(rawGIF) == 0 && cfMimeGIFFormat != 0 {
		if raw, err := cb.Data(cfMimeGIFFormat); err == nil && IsGIFBytes(raw) {
			rawGIF = raw
		}
	}
	if cfPNGFormat != 0 {
		if raw, err := cb.Data(cfPNGFormat); err == nil && len(raw) > 0 {
			rawPNG = raw
		}
	}
	if len(rawPNG) == 0 {
		if raw, err := cb.Data(CFDIBV5); err == nil && len(raw) > 0 {
			rawDIBV5 = raw
		}
		if len(rawDIBV5) == 0 {
			if raw, err := cb.Data(CFDIB); err == nil && len(raw) > 0 {
				rawDIB = raw
			}
		}
	}
	if txt, err := cb.Text(); err == nil {
		text = txt
	}
	cb.Close()

	out := RichContent{
		Text:    text,
		RawHTML: rawHTML,
		GIF:     rawGIF,
	}
	if len(rawDrop) > 0 {
		if paths, err := DecodeDrop(rawDrop); err == nil {
			out.Files = paths
		}
	}
	if len(rawHTML) > 0 {
		out.HTML = extractCFHTMLDocument(string(rawHTML))
	}
	if len(out.GIF) == 0 && len(out.Files) == 1 {
		if raw := ReadGIFFileLimited(out.Files[0], 64<<20); len(raw) > 0 {
			out.GIF = raw
		}
	}
	if len(out.GIF) == 0 && len(rawHTML) > 0 {
		if p := ExtractLocalFilePathFromHTML(rawHTML); p != "" {
			if raw := ReadGIFFileLimited(p, 64<<20); len(raw) > 0 {
				out.GIF = raw
			}
		}
	}
	// When an animated GIF is ready for pinning, skip redundant bitmap decoding.
	if len(out.GIF) > 0 && strings.TrimSpace(out.Text) == "" {
		return out, nil
	}
	if len(rawPNG) > 0 {
		out.Image, _ = imgio.Decode(rawPNG)
	}
	if out.Image == nil && len(rawDIBV5) > 0 {
		if img, err := DecodeDIB(rawDIBV5); err == nil {
			out.Image = img
		}
	}
	if out.Image == nil && len(rawDIB) > 0 {
		if img, err := DecodeDIB(rawDIB); err == nil {
			out.Image = img
		}
	}
	if out.Image == nil && len(out.GIF) > 0 {
		out.Image, _ = imgio.Decode(out.GIF)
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
// When filePath is an animated .gif, CF_HDROP + "GIF" + "image/gif" are placed ahead of CF_DIB so target apps paste the animation.
func SetImageAndFile(ctx context.Context, img *image.NRGBA, filePath string) error {
	ensureRichFormats()
	if raw := ReadGIFFileLimited(filePath, 64<<20); len(raw) > 0 {
		if items, err := GIFClipboardItems(raw, filePath); err == nil && len(items) > 0 {
			return Write(ctx, items, WriteOptions{})
		}
	}
	var items []Item
	if filePath != "" {
		if drop := EncodeDrop([]string{filePath}); len(drop) > 0 {
			items = append(items, Item{Format: CFHDrop, Data: drop})
			if cfDropEffectFmt != 0 {
				items = append(items, Item{Format: cfDropEffectFmt, Data: []byte{1, 0, 0, 0}})
			}
		}
	}
	if img != nil {
		dib, pngBytes := encodeImagePair(img)
		items = append(items, Item{Format: CFDIB, Data: dib})
		if len(pngBytes) > 0 && cfPNGFormat != 0 {
			items = append(items, Item{Format: cfPNGFormat, Data: pngBytes})
		}
	}
	if len(items) == 0 {
		return nil
	}
	return Write(ctx, items, WriteOptions{})
}

// SetFiles places local file paths onto the Windows clipboard (CF_HDROP).
func SetFiles(ctx context.Context, paths []string) error {
	ensureRichFormats()
	drop := EncodeDrop(paths)
	if len(drop) == 0 {
		return nil
	}
	items := []Item{{Format: CFHDrop, Data: drop}}
	if cfDropEffectFmt != 0 {
		items = append(items, Item{Format: cfDropEffectFmt, Data: []byte{1, 0, 0, 0}})
	}
	return Write(ctx, items, WriteOptions{})
}

// HTMLFragment returns the copied HTML inside a "HTML Format" clipboard payload, without
// its header and surrounding document.
func HTMLFragment(raw string) string { return extractCFHTMLFragment(raw) }

// extractCFHTMLDocument returns the HTML document of a "HTML Format" clipboard payload,
// without its header. Beside the fragment, it holds what the fragment needs to show as
// it did: Word's and Excel's style sheets, whose classes carry their formatting, and the
// ancestors of the fragment, such as the table round the rows copied from Excel.
func extractCFHTMLDocument(raw string) string {
	raw = strings.TrimRight(raw, "\x00")
	start, end := cfHTMLOffset(raw, "StartHTML:"), cfHTMLOffset(raw, "EndHTML:")
	if start > 0 && start < len(raw) && raw[start] == '<' {
		if end > start && end <= len(raw) {
			return strings.TrimSpace(raw[start:end])
		}
		return strings.TrimSpace(raw[start:])
	}
	if idx := strings.Index(raw, "<"); idx >= 0 {
		return strings.TrimSpace(raw[idx:])
	}
	return strings.TrimSpace(raw)
}

// cfHTMLOffset reads a byte offset of a "HTML Format" header, or -1.
func cfHTMLOffset(raw, key string) int {
	i := strings.Index(raw, key)
	if i < 0 || i > strings.Index(raw, "<") && strings.Contains(raw, "<") {
		return -1
	}
	n, j := 0, i+len(key)
	if j >= len(raw) || raw[j] < '0' || raw[j] > '9' {
		return -1
	}
	for ; j < len(raw) && raw[j] >= '0' && raw[j] <= '9'; j++ {
		n = n*10 + int(raw[j]-'0')
		if n > len(raw) {
			return -1
		}
	}
	return n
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
