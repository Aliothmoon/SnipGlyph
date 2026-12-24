package filesearch

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
	"math/bits"
)

var errPackedExe = errors.New("corrupt packed executable")

// unpackExe reverses pack_exe in build.py: the size and CRC-32 of the file, then the file as a
// raw LZMA stream (lc=4, lp=0, pb=2) with its code offsets made absolute.
func unpackExe(packed []byte, limit int) ([]byte, error) {
	if len(packed) < 8+5 {
		return nil, errPackedExe
	}
	size, sum := binary.LittleEndian.Uint32(packed), binary.LittleEndian.Uint32(packed[4:])
	if int64(size) > int64(limit) {
		return nil, errors.New("packed executable exceeds the size limit")
	}
	out, ok := unpackLZMA(packed[8:], int(size))
	if !ok {
		return nil, errPackedExe
	}
	relativeOffsets(out)
	if crc32.ChecksumIEEE(out) != sum {
		return nil, errPackedExe
	}
	return out, nil
}

// relativeOffsets turns the big-endian absolute targets of calls, jumps and RIP-relative
// operands back into little-endian offsets.
func relativeOffsets(code []byte) {
	size := int32(len(code))
	for i := int32(0); i+8 < size; {
		end := i + 5
		switch code[i] {
		case 0xE8, 0xE9:
		case 0x89, 0x8B, 0x8D, 0xFF:
			if code[i+1]&0xC7 != 5 {
				i++
				continue
			}
			end++
		default:
			i++
			continue
		}
		field := binary.LittleEndian.Uint32(code[end-4:])
		if v := int32(bits.ReverseBytes32(field)); v >= -end && v < size {
			if v < 0 {
				v += size
			} else {
				v -= end
			}
			field = uint32(v)
		} else {
			for v := int32(field); v >= -end && v < size; v = int32(field) {
				if v < size-end {
					v += end
				} else {
					v -= size
				}
				field = bits.ReverseBytes32(uint32(v))
			}
		}
		binary.LittleEndian.PutUint32(code[end-4:], field)
		i = end
	}
}

type lzmaProbs []uint16

func newLZMAProbs(n int) lzmaProbs {
	p := make(lzmaProbs, n)
	for i := range p {
		p[i] = 1 << 10
	}
	return p
}

type lzmaRange struct {
	in          []byte
	width, code uint32
}

func (r *lzmaRange) shift() {
	r.width <<= 8
	r.code <<= 8
	if len(r.in) > 0 {
		r.code |= uint32(r.in[0])
		r.in = r.in[1:]
	}
}

func (r *lzmaRange) bit(p *uint16) (b uint32) {
	bound := r.width >> 11 * uint32(*p)
	if r.code < bound {
		r.width = bound
		*p += (1<<11 - *p) >> 5
	} else {
		r.width -= bound
		r.code -= bound
		*p -= *p >> 5
		b = 1
	}
	if r.width < 1<<24 {
		r.shift()
	}
	return b
}

func (r *lzmaRange) direct(bits uint32) (v uint32) {
	for range bits {
		r.width >>= 1
		v <<= 1
		if r.code >= r.width {
			r.code -= r.width
			v |= 1
		}
		if r.width < 1<<24 {
			r.shift()
		}
	}
	return v
}

func (r *lzmaRange) tree(p lzmaProbs, bits uint32) uint32 {
	m := uint32(1)
	for range bits {
		m = m<<1 | r.bit(&p[m])
	}
	return m - 1<<bits
}

func (r *lzmaRange) reverseTree(p lzmaProbs, bits uint32) (v uint32) {
	m := uint32(1)
	for i := range bits {
		b := r.bit(&p[m])
		m = m<<1 | b
		v |= b << i
	}
	return v
}

// length reads a match length (minus 2) with the probabilities of one length coder:
// two choice bits, then the short, middle and long trees.
func (r *lzmaRange) length(p lzmaProbs, posState int) uint32 {
	if r.bit(&p[0]) == 0 {
		return r.tree(p[2+posState*8:], 3)
	}
	if r.bit(&p[1]) == 0 {
		return 8 + r.tree(p[34+posState*8:], 3)
	}
	return 16 + r.tree(p[66:], 8)
}

func (r *lzmaRange) distance(slots, special, align lzmaProbs, length uint32) uint32 {
	slot := r.tree(slots[min(length, 3)*64:], 6)
	if slot < 4 {
		return slot
	}
	bits := slot>>1 - 1
	dist := (2 | slot&1) << bits
	if slot < 14 {
		return dist + r.reverseTree(special[dist-slot:], bits)
	}
	return dist + r.direct(bits-4)<<4 + r.reverseTree(align, 4)
}

func unpackLZMA(in []byte, size int) (out []byte, ok bool) {
	const lengthProbs = 66 + 256
	r := lzmaRange{in: in[5:], width: 1<<32 - 1, code: binary.BigEndian.Uint32(in[1:])}
	literals := newLZMAProbs(16 * 0x300)
	isMatch, isRep0Long := newLZMAProbs(12*4), newLZMAProbs(12*4)
	isRep, isRepG0, isRepG1, isRepG2 := newLZMAProbs(12), newLZMAProbs(12), newLZMAProbs(12), newLZMAProbs(12)
	matchLen, repLen := newLZMAProbs(lengthProbs), newLZMAProbs(lengthProbs)
	slots, special, align := newLZMAProbs(4*64), newLZMAProbs(115), newLZMAProbs(16)

	out = make([]byte, 0, size)
	var rep [4]uint32
	state := 0
	for len(out) < size {
		posState := len(out) & 3
		if r.bit(&isMatch[state*4+posState]) == 0 {
			lit := literals
			if len(out) > 0 {
				lit = literals[int(out[len(out)-1]>>4)*0x300:]
			}
			sym := uint32(1)
			if state >= 7 {
				match := uint32(out[len(out)-1-int(rep[0])])
				for sym < 0x100 {
					match <<= 1
					want := match & 0x100
					b := r.bit(&lit[0x100+want+sym])
					sym = sym<<1 | b
					if want>>8 != b {
						break
					}
				}
			}
			for sym < 0x100 {
				sym = sym<<1 | r.bit(&lit[sym])
			}
			out = append(out, byte(sym))
			switch {
			case state < 4:
				state = 0
			case state < 10:
				state -= 3
			default:
				state -= 6
			}
			continue
		}

		var n uint32
		afterLiteral := state < 7
		if r.bit(&isRep[state]) == 0 {
			n = 2 + r.length(matchLen, posState)
			rep = [4]uint32{r.distance(slots, special, align, n-2), rep[0], rep[1], rep[2]}
			state = 10
			if afterLiteral {
				state = 7
			}
		} else {
			short := false
			if r.bit(&isRepG0[state]) == 0 {
				short = r.bit(&isRep0Long[state*4+posState]) == 0
			} else if r.bit(&isRepG1[state]) == 0 {
				rep[0], rep[1] = rep[1], rep[0]
			} else if r.bit(&isRepG2[state]) == 0 {
				rep[0], rep[1], rep[2] = rep[2], rep[0], rep[1]
			} else {
				rep = [4]uint32{rep[3], rep[0], rep[1], rep[2]}
			}
			state = 11
			if short {
				n = 1
				if afterLiteral {
					state = 9
				}
			} else {
				n = 2 + r.length(repLen, posState)
				if afterLiteral {
					state = 8
				}
			}
		}
		if int64(rep[0]) >= int64(len(out)) || int64(n) > int64(size-len(out)) {
			return nil, false
		}
		for range n {
			out = append(out, out[len(out)-1-int(rep[0])])
		}
	}
	return out, true
}
