package annotate

import (
	"encoding/binary"
	"hash/maphash"
	"image"
	"math"
	"sync"

	"SnipGlyph/internal/native"
)

// spriteBudget bounds the bytes of one cache generation; the current and the previous one are kept.
const spriteBudget = 16 << 20

var (
	spriteSeed  = maphash.MakeSeed()
	spriteMu    sync.Mutex
	spriteCur   = make(map[uint64]*sprite)
	spriteOld   map[uint64]*sprite
	spriteBytes int
)

// sprite is a rasterized SVG reduced to its visible runs of premultiplied BGRA pixels.
type sprite struct {
	runs []spriteRun
	pix  []byte
}

type spriteRun struct{ x, y, n int32 }

func newSprite(pix []byte, w, h int) *sprite {
	s := new(sprite)
	for y := range h {
		row := pix[y*w*4:][:w*4]
		for x := 0; x < w; {
			for x+2 <= w && binary.LittleEndian.Uint64(row[x*4:]) == 0 {
				x += 2
			}
			start := x
			for x < w && row[x*4+3] != 0 {
				x++
			}
			if x == start {
				x++
				continue
			}
			s.runs = append(s.runs, spriteRun{x: int32(start), y: int32(y), n: int32(x - start)})
			s.pix = append(s.pix, row[start*4:x*4]...)
		}
	}
	return s
}

func (s *sprite) size() int { return cap(s.pix) + cap(s.runs)*12 }

func (s *sprite) draw(dst *image.NRGBA, ox, oy int) {
	w, h := dst.Rect.Dx(), dst.Rect.Dy()
	pix := s.pix
	for _, r := range s.runs {
		src := pix[:r.n*4]
		pix = pix[r.n*4:]
		x, y := ox+int(r.x), oy+int(r.y)
		x0, x1 := max(0, -x), min(int(r.n), w-x)
		if y < 0 || y >= h || x0 >= x1 {
			continue
		}
		blendRun(dst, x+x0, y, src[x0*4:x1*4])
	}
}

// blendRun draws premultiplied BGRA pixels onto the row y of dst from x on.
func blendRun(dst *image.NRGBA, x, y int, src []byte) {
	row := dst.Pix[y*dst.Stride+x*4:]
	for i := 0; i+4 <= len(src); i += 4 {
		s, d := src[i:i+4:i+4], row[i:i+4:i+4]
		sa := uint32(s[3])
		switch {
		case sa == 255:
			d[0], d[1], d[2], d[3] = s[2], s[1], s[0], 255
		case d[3] == 255:
			inv := 255 - sa
			tr := uint32(d[0])*inv + 128
			tg := uint32(d[1])*inv + 128
			tb := uint32(d[2])*inv + 128
			d[0] = byte(min(255, uint32(s[2])+((tr+(tr>>8))>>8)))
			d[1] = byte(min(255, uint32(s[1])+((tg+(tg>>8))>>8)))
			d[2] = byte(min(255, uint32(s[0])+((tb+(tb>>8))>>8)))
		default:
			f := 255.0 / float64(sa)
			straight := func(c byte) byte { return byte(min(255, int(math.Round(float64(c)*f)))) }
			setPixelAlpha(dst, x+i/4, y, Color{R: straight(s[2]), G: straight(s[1]), B: straight(s[0]), A: byte(sa)}, 1.0)
		}
	}
}

func compositeSVGAt(dst *image.NRGBA, svg []byte, ox, oy int) {
	key := maphash.Bytes(spriteSeed, svg)
	spriteMu.Lock()
	s := spriteCur[key]
	if s == nil && spriteOld[key] != nil {
		s = spriteOld[key]
		keepSprite(key, s)
	}
	spriteMu.Unlock()

	if s == nil {
		ras, err := native.SVGToBGRA(svg, 0, 0, 1.0)
		if err != nil || ras.Width <= 0 || ras.Height <= 0 {
			return
		}
		s = newSprite(ras.Pix, ras.Width, ras.Height)
		spriteMu.Lock()
		keepSprite(key, s)
		spriteMu.Unlock()
	}
	s.draw(dst, ox, oy)
}

// keepSprite adds s to the current generation, starting a new one when it is full; spriteMu is held.
func keepSprite(key uint64, s *sprite) {
	if spriteBytes+s.size() > spriteBudget {
		spriteOld, spriteCur, spriteBytes = spriteCur, make(map[uint64]*sprite), 0
	}
	spriteCur[key] = s
	spriteBytes += s.size()
}
