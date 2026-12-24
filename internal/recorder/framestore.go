package recorder

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"io"
	"runtime"
	"sync"
	"sync/atomic"

	"SnipGlyph/internal/native"
)

// A frame record in `frames.zbin` is stripMagic, the strip count (uint32), the {offset uint64, length uint32}
// of every strip, then the strips that changed since the previous frame. Unchanged strips point into earlier records.
const (
	stripMagic    = "SGF2"
	stripRows     = 64
	stripHeadSize = 8
	stripRefSize  = 12
)

var errBadFrame = errors.New("recorder: damaged frame record")

// stripRef locates one zlib stream holding stripRows rows (fewer at the bottom of the frame).
type stripRef struct {
	off, n int64
}

func stripCount(height int) int { return (height + stripRows - 1) / stripRows }

// eachStrip runs fn for 0..n-1 on several goroutines and returns one of its errors.
func eachStrip(n int, fn func(i int) error) error {
	workers := min(n, runtime.GOMAXPROCS(0), 8)
	var (
		next atomic.Int64
		once sync.Once
		wg   sync.WaitGroup
		err  error
	)
	for range workers {
		wg.Go(func() {
			for {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				if e := fn(i); e != nil {
					once.Do(func() { err = e })
				}
			}
		})
	}
	wg.Wait()
	return err
}

// frameWriter appends frame records, storing only the strips that changed.
type frameWriter struct {
	pix    []byte
	refs   []stripRef
	last   FrameIndexEntry
	off    int64
	crop   []byte
	bufs   [][]byte
	packed [][]byte
	record []byte
}

// add stores img and returns its record, or the previous one when no pixel changed.
func (w *frameWriter) add(f io.WriterAt, img *image.NRGBA, width, height int) (FrameIndexEntry, error) {
	pix, rowBytes := w.pack(img, width, height), width*4
	n := stripCount(height)
	isFirst := len(w.pix) != len(pix) || len(w.refs) != n
	if isFirst {
		w.pix = make([]byte, len(pix))
		w.refs = make([]stripRef, n)
		w.bufs = make([][]byte, n)
		w.packed = make([][]byte, n)
	}
	err := eachStrip(n, func(i int) error {
		from, to := i*stripRows*rowBytes, min((i+1)*stripRows, height)*rowBytes
		w.packed[i] = nil
		if !isFirst && bytes.Equal(w.pix[from:to], pix[from:to]) {
			return nil
		}
		if w.bufs[i] == nil {
			w.bufs[i] = make([]byte, native.ZlibBound(to-from))
		}
		out, err := native.ZlibPack(w.bufs[i], pix[from:to], 1)
		if err != nil {
			return err
		}
		w.packed[i] = out
		copy(w.pix[from:to], pix[from:to])
		return nil
	})
	if err != nil {
		w.refs = nil
		return FrameIndexEntry{}, err
	}

	head := stripHeadSize + n*stripRefSize
	pos := w.off + int64(head)
	for i, p := range w.packed {
		if p != nil {
			w.refs[i] = stripRef{off: pos, n: int64(len(p))}
			pos += int64(len(p))
		}
	}
	if pos == w.off+int64(head) {
		return w.last, nil
	}

	rec := append(w.record[:0], stripMagic...)
	rec = binary.LittleEndian.AppendUint32(rec, uint32(n))
	for _, ref := range w.refs {
		rec = binary.LittleEndian.AppendUint64(rec, uint64(ref.off))
		rec = binary.LittleEndian.AppendUint32(rec, uint32(ref.n))
	}
	for _, p := range w.packed {
		rec = append(rec, p...)
	}
	w.record = rec
	if _, err := f.WriteAt(rec, w.off); err != nil {
		w.refs = nil
		return FrameIndexEntry{}, err
	}
	w.last = FrameIndexEntry{Offset: w.off, Length: int64(len(rec))}
	w.off += int64(len(rec))
	return w.last, nil
}

// pack returns the top-left width x height pixels of img without row padding.
func (w *frameWriter) pack(img *image.NRGBA, width, height int) []byte {
	size := width * height * 4
	if img.Stride == width*4 && len(img.Pix) >= size {
		return img.Pix[:size]
	}
	if len(w.crop) != size {
		w.crop = make([]byte, size)
	}
	rowBytes := min(width, img.Rect.Dx()) * 4
	for y := range min(height, img.Rect.Dy()) {
		copy(w.crop[y*width*4:][:rowBytes], img.Pix[y*img.Stride:])
	}
	return w.crop
}

// frameReader decodes frame records, keeping the last frame so that only strips that differ from it are read.
type frameReader struct {
	pix  []byte
	refs []stripRef
	bufs [][]byte
}

func (r *frameReader) read(f io.ReaderAt, ent FrameIndexEntry, dst []byte, width, height int) error {
	refs, rows, err := readStripRefs(f, ent, height)
	if err != nil {
		return err
	}
	rowBytes := width * 4
	old := r.refs
	if len(old) != len(refs) || len(r.pix) != len(dst) {
		old = nil
		r.pix = make([]byte, len(dst))
		r.bufs = make([][]byte, len(refs))
	}
	err = eachStrip(len(refs), func(i int) error {
		from, to := i*rows*rowBytes, min((i+1)*rows, height)*rowBytes
		if old == nil || old[i] != refs[i] {
			if refs[i].n > int64(native.ZlibBound(to-from)) {
				return errBadFrame
			}
			if int64(cap(r.bufs[i])) < refs[i].n {
				r.bufs[i] = make([]byte, refs[i].n)
			}
			buf := r.bufs[i][:refs[i].n]
			if _, err := f.ReadAt(buf, refs[i].off); err != nil {
				return err
			}
			if err := native.ZlibUnpack(r.pix[from:to], buf); err != nil {
				return err
			}
		}
		copy(dst[from:to], r.pix[from:to])
		return nil
	})
	if err != nil {
		r.refs = nil
		return err
	}
	r.refs = refs
	return nil
}

// readStripRefs returns the strips of a record and their height; a bare zlib stream, as older versions wrote, is one strip.
func readStripRefs(f io.ReaderAt, ent FrameIndexEntry, height int) ([]stripRef, int, error) {
	n := stripCount(height)
	head := make([]byte, min(int64(stripHeadSize+n*stripRefSize), max(ent.Length, 0)))
	if _, err := f.ReadAt(head, ent.Offset); err != nil {
		return nil, 0, err
	}
	if !bytes.HasPrefix(head, []byte(stripMagic)) {
		return []stripRef{{off: ent.Offset, n: ent.Length}}, height, nil
	}
	if len(head) != stripHeadSize+n*stripRefSize || binary.LittleEndian.Uint32(head[4:]) != uint32(n) {
		return nil, 0, errBadFrame
	}
	refs := make([]stripRef, n)
	for i := range refs {
		b := head[stripHeadSize+i*stripRefSize:]
		refs[i] = stripRef{off: int64(binary.LittleEndian.Uint64(b)), n: int64(binary.LittleEndian.Uint32(b[8:]))}
	}
	return refs, stripRows, nil
}
