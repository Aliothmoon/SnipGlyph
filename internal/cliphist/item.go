// Package cliphist keeps a history of what was copied to the clipboard:
// text with its HTML and RTF, images (including animated GIFs) and file lists, organised in tabs.
package cliphist

import (
	"crypto/sha256"
	"errors"
	"image"
	"strings"
	"time"

	"SnipGlyph/internal/imgio"
	"SnipGlyph/internal/winclip"
)

// Kind is what an item holds.
type Kind string

const (
	Text  Kind = "text"  // text, maybe with HTML and RTF
	Image Kind = "image" // a picture, stored as PNG (or raw GIF bytes for animated GIFs)
	Files Kind = "files" // file paths, pasted back as a file copy
)

const maxGIFFileBytes = 32 << 20

// Item is one clipboard entry with everything needed to put it back.
type Item struct {
	ID     int64
	Tab    int64
	Kind   Kind
	Text   string // the text; for Files the paths, one per line
	HTML   []byte // "HTML Format" as copied
	RTF    []byte // "Rich Text Format" as copied
	PNG    []byte // PNG bytes, or raw GIF87a/GIF89a bytes when animated GIF
	Thumb  []byte // small PNG for the list
	Width  int    // of the image
	Height int
	Source string // the program that copied it, e.g. "chrome.exe"
	Pinned bool
	Hash   []byte // identifies the content, for spotting copies of it
	Used   time.Time
}

// Paths returns the file paths of a Files item.
func (it Item) Paths() []string {
	if it.Kind != Files || it.Text == "" {
		return nil
	}
	return strings.Split(it.Text, "\n")
}

// Snapshot is what was read from the clipboard, before it becomes an item.
type Snapshot struct {
	// Private means the program asked clipboard managers not to keep it,
	// as password managers do.
	Private bool
	Text    string
	HTML    []byte
	RTF     []byte
	GIF     []byte // raw animated GIF bytes ("GIF", "image/gif", or chat temp .gif)
	PNG     []byte // the "PNG" format, if offered
	DIB     []byte // CF_DIBV5 or CF_DIB, if offered and there is no PNG
	Files   []string
	Source  string
}

var (
	// ErrSkip means the snapshot has nothing worth keeping.
	ErrSkip = errors.New("nothing to keep")
	// ErrTooLarge means an image exceeds MaxPixels.
	ErrTooLarge = errors.New("image too large to keep")
)

// MaxPixels is the largest image kept (64 megapixels, about 8K x 8K).
const MaxPixels = 64 << 20

// Thumbnail bounds, in pixels: crisp at 200% scaling in the list.
const thumbW, thumbH = 320, 200

// Item turns a snapshot into an item. Text wins over an image (Excel and
// Word offer a picture of every copy), several pictures win over the one
// bitmap offered with them, an animated GIF wins over a 1-frame static
// fallback bitmap, and an image wins over a chat app's temp file list.
func (s Snapshot) Item() (Item, error) {
	if !s.Private && strings.TrimSpace(s.Text) == "" {
		if it, ok := imageSetItem(s.Files); ok {
			it.Source = s.Source
			return it, nil
		}
	}
	switch {
	case s.Private:
		return Item{}, ErrSkip
	case strings.TrimSpace(s.Text) != "":
		return Item{Kind: Text, Text: s.Text, HTML: s.HTML, RTF: s.RTF, Source: s.Source,
			Hash: hash(Text, []byte(s.Text))}, nil
	case len(s.GIF) > 0:
		it, err := gifItem(s.GIF)
		if err != nil {
			if len(s.PNG) > 0 || len(s.DIB) > 0 {
				it, err = imageItem(s.PNG, s.DIB)
				if err != nil {
					return Item{}, err
				}
				it.HTML, it.Source = s.HTML, s.Source
				return it, nil
			}
			return Item{}, err
		}
		it.HTML, it.Source = s.HTML, s.Source
		return it, nil
	case len(s.PNG) > 0 || len(s.DIB) > 0:
		if len(s.Files) == 1 {
			if raw := winclip.ReadGIFFileLimited(s.Files[0], maxGIFFileBytes); len(raw) > 0 {
				if it, err := gifItem(raw); err == nil {
					it.HTML, it.Source = s.HTML, s.Source
					return it, nil
				}
			}
		}
		if len(s.HTML) > 0 {
			if p := winclip.ExtractLocalFilePathFromHTML(s.HTML); p != "" {
				if raw := winclip.ReadGIFFileLimited(p, maxGIFFileBytes); len(raw) > 0 {
					if it, err := gifItem(raw); err == nil {
						it.HTML, it.Source = s.HTML, s.Source
						return it, nil
					}
				}
			}
		}
		it, err := imageItem(s.PNG, s.DIB)
		if err != nil {
			return Item{}, err
		}
		it.HTML, it.Source = s.HTML, s.Source
		return it, nil
	case len(s.Files) > 0:
		text := strings.Join(s.Files, "\n")
		return Item{Kind: Files, Text: text, Source: s.Source, Hash: hash(Files, []byte(text))}, nil
	}
	return Item{}, ErrSkip
}

// ResolveGIFBytes returns raw GIF87a/GIF89a bytes for an item, handling:
// 1) Image items storing raw GIF bytes directly in it.PNG,
// 2) Legacy Image items whose HTML fragment points to a local file (e.g. NTQQ .jpg emoji) that is actually a GIF on disk,
// 3) Single-file Files items whose file header on disk is GIF87a/GIF89a (regardless of file extension).
func ResolveGIFBytes(it Item) []byte {
	switch it.Kind {
	case Image:
		if winclip.IsGIFBytes(it.PNG) {
			return it.PNG
		}
		if len(it.HTML) > 0 {
			if p := winclip.ExtractLocalFilePathFromHTML(it.HTML); p != "" {
				if raw := winclip.ReadGIFFileLimited(p, maxGIFFileBytes); len(raw) > 0 {
					return raw
				}
			}
		}
	case Files:
		if paths := it.Paths(); len(paths) == 1 {
			return winclip.ReadGIFFileLimited(paths[0], maxGIFFileBytes)
		}
	}
	return nil
}

func gifItem(gifData []byte) (Item, error) {
	if !winclip.IsGIFBytes(gifData) {
		return Item{}, errors.New("invalid gif header")
	}
	w, h := imgio.Size(gifData)
	if w <= 0 || h <= 0 {
		return Item{}, errors.New("invalid gif dimensions")
	}
	if w*h > MaxPixels {
		return Item{}, ErrTooLarge
	}
	firstFrame, err := imgio.Decode(gifData)
	if err != nil {
		return Item{}, err
	}
	thumb, err := thumbnail(firstFrame)
	if err != nil {
		return Item{}, err
	}
	return Item{
		Kind:   Image,
		Text:   "GIF",
		PNG:    gifData,
		Thumb:  thumb,
		Width:  w,
		Height: h,
		Hash:   hash(Image, gifData),
	}, nil
}

func imageItem(pngData, dib []byte) (Item, error) {
	if winclip.IsGIFBytes(pngData) {
		return gifItem(pngData)
	}
	var img *image.NRGBA
	var err error
	if len(pngData) > 0 {
		if w, h := imgio.Size(pngData); w*h > MaxPixels {
			return Item{}, ErrTooLarge
		}
		img, err = imgio.Decode(pngData)
	} else {
		img, err = winclip.DecodeDIB(dib)
	}
	if err != nil {
		return Item{}, err
	}
	b := img.Bounds()
	if b.Dx()*b.Dy() > MaxPixels {
		return Item{}, ErrTooLarge
	}
	if len(pngData) == 0 {
		if pngData, err = imgio.EncodePNG(img, imgio.Fast); err != nil {
			return Item{}, err
		}
	}
	thumb, err := thumbnail(img)
	if err != nil {
		return Item{}, err
	}
	size := []byte{byte(b.Dx() >> 8), byte(b.Dx()), byte(b.Dy() >> 8), byte(b.Dy())}
	return Item{Kind: Image, PNG: pngData, Thumb: thumb, Width: b.Dx(), Height: b.Dy(),
		Hash: hash(Image, size, img.Pix)}, nil
}

func hash(k Kind, parts ...[]byte) []byte {
	h := sha256.New()
	h.Write([]byte(k))
	h.Write([]byte{0})
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

// thumbnail returns img as a PNG, scaled down to fit thumbW x thumbH.
func thumbnail(img *image.NRGBA) ([]byte, error) {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	if w > thumbW || h > thumbH {
		scale := min(float64(thumbW)/float64(w), float64(thumbH)/float64(h))
		var err error
		img, err = imgio.Scale(img, max(1, int(float64(w)*scale)), max(1, int(float64(h)*scale)), imgio.Bilinear)
		if err != nil {
			return nil, err
		}
	}
	return imgio.EncodePNG(img, imgio.Small)
}

// Preview returns up to n non-blank lines of text, each with its runs of
// spaces and tabs squeezed, for showing in a list.
func Preview(text string, n int) []string {
	var out []string
	for line := range strings.Lines(text) {
		line = strings.Join(strings.Fields(line), " ")
		if line == "" {
			continue
		}
		if out = append(out, line); len(out) == n {
			break
		}
	}
	return out
}
