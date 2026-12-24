package cliphist

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/draw"
	"os"
	"path/filepath"
	"strings"
	"time"

	"SnipGlyph/internal/imgcodec"
	"SnipGlyph/internal/imgio"
)

// An image set is a Files item whose files are all pictures, as when several images are
// copied at once from a chat or from Explorer. It gets a strip of thumbnails, and pictures
// in a temporary or chat folder, which their program deletes before long, are kept in the
// database too, so the item still pastes them.

const (
	setMinFiles = 2
	setMaxFiles = 200 // longer lists stay plain file lists
	// SetStripTiles is how many pictures the thumbnail strip shows.
	SetStripTiles = 3
	setTilePx     = 112 // a strip tile: 56 DIP at 200% scaling
	setGapPx      = 4
	// Kept pictures of a set take at most this much.
	setKeepBytes = 128 << 20
)

// imageSetMagic starts the blob that packs the kept pictures of a set.
var imageSetMagic = []byte("SGIMGSET\x01")

// SetImage is one picture of an image set.
type SetImage struct {
	Path string // where it was copied from
	Data []byte // the file's bytes, if they were kept
}

// IsImageSet reports whether the item is an image set.
func (it Item) IsImageSet() bool { return it.Kind == Files && len(it.Thumb) > 0 }

// IsImageSet reports whether the listed item is an image set.
func (s Summary) IsImageSet() bool { return s.Kind == Files && s.HasThumb }

// SetImages returns the pictures of an image set in order, with their bytes if kept.
func (it Item) SetImages() []SetImage {
	if !it.IsImageSet() {
		return nil
	}
	paths := it.Paths()
	out := make([]SetImage, len(paths))
	kept := unpackImageSet(it.PNG)
	for i, p := range paths {
		out[i].Path = p
		if i < len(kept) {
			out[i].Data = kept[i]
		}
	}
	return out
}

// Bytes returns the picture's bytes: the kept ones, else the file's.
func (si SetImage) Bytes() ([]byte, error) {
	if len(si.Data) > 0 {
		return si.Data, nil
	}
	return os.ReadFile(si.Path)
}

// imageSetItem makes an image set of files, or reports false when they are not all pictures.
func imageSetItem(files []string) (Item, bool) {
	if len(files) < setMinFiles || len(files) > setMaxFiles {
		return Item{}, false
	}
	keep := false
	var total int64
	for _, f := range files {
		if !imgcodec.IsSupportedPath(f) {
			return Item{}, false
		}
		fi, err := os.Stat(f)
		if err != nil || !fi.Mode().IsRegular() {
			return Item{}, false
		}
		total += fi.Size()
		keep = keep || isChatOrTempClipPath(f)
	}
	keep = keep && total <= setKeepBytes

	var kept [][]byte
	if keep {
		kept = make([][]byte, len(files))
		for i, f := range files {
			data, err := os.ReadFile(f)
			if err != nil {
				return Item{}, false
			}
			kept[i] = data
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	n := min(len(files), SetStripTiles)
	strip := image.NewNRGBA(image.Rect(0, 0, n*setTilePx+(n-1)*setGapPx, setTilePx))
	for i := range n {
		data := []byte(nil)
		if kept != nil {
			data = kept[i]
		} else if b, err := os.ReadFile(files[i]); err == nil {
			data = b
		}
		tile, err := decodeTile(ctx, data, filepath.Ext(files[i]))
		if err != nil {
			return Item{}, false
		}
		x := i * (setTilePx + setGapPx)
		draw.Draw(strip, image.Rect(x, 0, x+setTilePx, setTilePx), tile, image.Point{}, draw.Src)
	}
	thumb, err := imgio.EncodePNG(strip, imgio.Small)
	if err != nil {
		return Item{}, false
	}
	text := strings.Join(files, "\n")
	return Item{
		Kind:   Files,
		Text:   text,
		Thumb:  thumb,
		PNG:    packImageSet(kept),
		Width:  strip.Rect.Dx(),
		Height: strip.Rect.Dy(),
		Hash:   hash(Files, []byte(text)),
	}, true
}

// decodeTile decodes a picture into a square strip tile, cropped to its middle.
func decodeTile(ctx context.Context, data []byte, ext string) (*image.NRGBA, error) {
	if len(data) == 0 {
		return nil, os.ErrNotExist
	}
	d, err := imgcodec.DecodeBytes(ctx, data, ext, imgcodec.DecodeOptions{MaxDim: 4 * setTilePx, FastPreview: true})
	if err != nil {
		return nil, err
	}
	src := d.ToNRGBA()
	if o := d.Meta.Orientation; o >= 2 && o <= 8 {
		src = imgcodec.BakeTransformNRGBA(src, o, 0, false, false)
	}
	b := src.Bounds()
	side := min(b.Dx(), b.Dy())
	if side <= 0 {
		return nil, os.ErrInvalid
	}
	crop := image.Rect(0, 0, side, side).Add(b.Min).Add(image.Pt((b.Dx()-side)/2, (b.Dy()-side)/2))
	scaled, err := imgio.Scale(src.SubImage(crop).(*image.NRGBA), setTilePx, setTilePx, imgio.CatmullRom)
	if err != nil {
		return nil, err
	}
	// Transparent pictures sit on white, as chat apps show them.
	tile := image.NewNRGBA(scaled.Rect)
	draw.Draw(tile, tile.Rect, image.White, image.Point{}, draw.Src)
	draw.Draw(tile, tile.Rect, scaled, image.Point{}, draw.Over)
	return tile, nil
}

// packImageSet packs the kept pictures of a set (nil when none were kept):
// the magic, then per picture its length and bytes.
func packImageSet(kept [][]byte) []byte {
	if len(kept) == 0 {
		return nil
	}
	var buf bytes.Buffer
	buf.Write(imageSetMagic)
	var n [8]byte
	binary.LittleEndian.PutUint32(n[:4], uint32(len(kept)))
	buf.Write(n[:4])
	for _, data := range kept {
		binary.LittleEndian.PutUint64(n[:], uint64(len(data)))
		buf.Write(n[:])
		buf.Write(data)
	}
	return buf.Bytes()
}

// unpackImageSet returns the pictures packImageSet packed, or nil.
func unpackImageSet(b []byte) [][]byte {
	if !bytes.HasPrefix(b, imageSetMagic) || len(b) < len(imageSetMagic)+4 {
		return nil
	}
	b = b[len(imageSetMagic):]
	count := int(binary.LittleEndian.Uint32(b))
	b = b[4:]
	if count > setMaxFiles {
		return nil
	}
	out := make([][]byte, 0, count)
	for range count {
		if len(b) < 8 {
			return nil
		}
		size := binary.LittleEndian.Uint64(b)
		b = b[8:]
		if size > uint64(len(b)) {
			return nil
		}
		out = append(out, b[:size:size])
		b = b[size:]
	}
	return out
}
