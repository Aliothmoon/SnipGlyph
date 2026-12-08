// Package simd provides runtime-dispatched AVX2/SSSE3 and 64-bit SWAR pixel
// and cache-blocked matrix primitives with zero CGO dependencies.
package simd

import (
	"encoding/binary"
	"unsafe"
)

// SwizzleBGRA converts 4-byte pixels between BGRA and RGBA/NRGBA (swapping
// byte 0 and byte 2 of every pixel). When forceOpaque is true, byte 3 (alpha)
// is forced to 0xFF. Safe for in-place use (dst and src sharing memory).
func SwizzleBGRA(dst, src []byte, forceOpaque bool) {
	n := min(len(dst), len(src)) &^ 3
	if n <= 0 {
		return
	}
	swizzleArch(dst[:n], src[:n], forceOpaque)
}

// SwizzleBGRADims converts a 2D image between strided BGRA and strided NRGBA.
func SwizzleBGRADims(dst []byte, dstStride int, src []byte, srcStride int, w, h int, forceOpaque bool) {
	if w <= 0 || h <= 0 {
		return
	}
	rowBytes := w * 4
	if dstStride == rowBytes && srcStride == rowBytes {
		SwizzleBGRA(dst[:rowBytes*h], src[:rowBytes*h], forceOpaque)
		return
	}
	for y := 0; y < h; y++ {
		dRow := dst[y*dstStride : y*dstStride+rowBytes]
		sRow := src[y*srcStride : y*srcStride+rowBytes]
		SwizzleBGRA(dRow, sRow, forceOpaque)
	}
}

// PremultiplyNRGBAToBGRA converts straight-alpha NRGBA8888 into premultiplied
// BGRA8888 (Direct2D / DirectComposition native format).
func PremultiplyNRGBAToBGRA(dst, src []byte) {
	n := min(len(dst), len(src)) &^ 3
	if n <= 0 {
		return
	}
	premulArch(dst[:n], src[:n])
}

// DarkenBGRA multiplies RGB channels by factor/256 and sets alpha to 0xFF.
func DarkenBGRA(dst, src []byte, factor uint8) {
	n := min(len(dst), len(src)) &^ 3
	if n <= 0 {
		return
	}
	darkenArch(dst[:n], src[:n], factor)
}

// FillRGBA32 fills dst (length multiple of 4) with a 4-byte RGBA pixel pattern
// using exponential memmove doubling.
func FillRGBA32(dst []byte, r, g, b, a uint8) {
	n := len(dst) &^ 3
	if n <= 0 {
		return
	}
	if r == g && g == b && b == a {
		if r == 0 {
			clear(dst[:n])
			return
		}
		for i := 0; i < n; i++ {
			dst[i] = r
		}
		return
	}
	dst[0], dst[1], dst[2], dst[3] = r, g, b, a
	filled := 4
	for filled < n {
		step := min(filled, n-filled)
		copy(dst[filled:filled+step], dst[:step])
		filled += step
	}
}

// AllOpaque reports whether every 4-byte pixel in src has alpha == 255.
func AllOpaque(src []byte) bool {
	return allOpaqueArch(src)
}

func allOpaqueSWAR(src []byte) bool {
	n := len(src) &^ 3
	i := 0
	for ; i+8 <= n; i += 8 {
		if (binary.LittleEndian.Uint64(src[i:]) & 0xFF000000FF000000) != 0xFF000000FF000000 {
			return false
		}
	}
	for ; i+4 <= n; i += 4 {
		if src[i+3] != 0xFF {
			return false
		}
	}
	return true
}

// RGBA32ToBGR24 packs 4-byte RGBA/NRGBA pixels from src into 3-byte BGR pixels in dst.
func RGBA32ToBGR24(dst, src []byte) {
	rgba32ToBGR24Arch(dst, src)
}

func rgba32ToBGR24SWAR(dst, src []byte) {
	nPx := min(len(src)/4, len(dst)/3)
	i := 0
	for ; i+4 <= nPx; i += 4 {
		so, do := i*4, i*3
		s := src[so : so+16]
		d := dst[do : do+12]
		w0 := uint64(s[2]) | uint64(s[1])<<8 | uint64(s[0])<<16 |
			uint64(s[6])<<24 | uint64(s[5])<<32 | uint64(s[4])<<40 |
			uint64(s[10])<<48 | uint64(s[9])<<56
		w1 := uint32(s[8]) | uint32(s[14])<<8 | uint32(s[13])<<16 | uint32(s[12])<<24
		binary.LittleEndian.PutUint64(d[0:8], w0)
		binary.LittleEndian.PutUint32(d[8:12], w1)
	}
	for ; i < nPx; i++ {
		so, do := i*4, i*3
		dst[do], dst[do+1], dst[do+2] = src[so+2], src[so+1], src[so]
	}
}

// Transpose32 transposes a 2D w x h grid of 32-bit pixels into an h x w grid
// using AVX2 8x8 register shuffles tiled in 32x32 L1D-resident blocks.
func Transpose32(dst []byte, dstStrideBytes int, src []byte, srcStrideBytes int, srcW, srcH int) {
	if srcW <= 0 || srcH <= 0 {
		return
	}
	transpose32Arch(dst, dstStrideBytes, src, srcStrideBytes, srcW, srcH)
}

func transpose32Scalar(dst []byte, dstStrideBytes int, src []byte, srcStrideBytes int, srcW, srcH int) {
	const tile = 32
	srcStride := srcStrideBytes >> 2
	dstStride := dstStrideBytes >> 2
	src32 := unsafe.Slice((*uint32)(unsafe.Pointer(&src[0])), (srcH-1)*srcStride+srcW)
	dst32 := unsafe.Slice((*uint32)(unsafe.Pointer(&dst[0])), (srcW-1)*dstStride+srcH)

	for by := 0; by < srcH; by += tile {
		yEnd := min(srcH, by+tile)
		for bx := 0; bx < srcW; bx += tile {
			xEnd := min(srcW, bx+tile)
			for y := by; y < yEnd; y++ {
				sRow := src32[y*srcStride:]
				for x := bx; x < xEnd; x++ {
					dst32[x*dstStride+y] = sRow[x]
				}
			}
		}
	}
}

// ---------- Portable 64-bit SWAR & Scalar Fallbacks ----------

func swizzleSWAR(dst, src []byte, forceOpaque bool) {
	n := len(dst)
	i := 0
	if forceOpaque {
		for ; i+8 <= n; i += 8 {
			v := binary.LittleEndian.Uint64(src[i:])
			g := v & 0x0000FF000000FF00
			rb := ((v & 0x000000FF000000FF) << 16) | ((v >> 16) & 0x000000FF000000FF)
			binary.LittleEndian.PutUint64(dst[i:], rb|g|0xFF000000FF000000)
		}
		for ; i+4 <= n; i += 4 {
			r, g, b := src[i], src[i+1], src[i+2]
			dst[i], dst[i+1], dst[i+2], dst[i+3] = b, g, r, 0xFF
		}
		return
	}
	for ; i+8 <= n; i += 8 {
		v := binary.LittleEndian.Uint64(src[i:])
		ag := v & 0xFF00FF00FF00FF00
		rb := ((v & 0x000000FF000000FF) << 16) | ((v >> 16) & 0x000000FF000000FF)
		binary.LittleEndian.PutUint64(dst[i:], rb|ag)
	}
	for ; i+4 <= n; i += 4 {
		r, g, b, a := src[i], src[i+1], src[i+2], src[i+3]
		dst[i], dst[i+1], dst[i+2], dst[i+3] = b, g, r, a
	}
}

func premulSWAR(dst, src []byte) {
	n := len(dst)
	i := 0
	for ; i+8 <= n; i += 8 {
		v := binary.LittleEndian.Uint64(src[i:])
		if (v & 0xFF000000FF000000) == 0xFF000000FF000000 {
			ag := v & 0xFF00FF00FF00FF00
			rb := ((v & 0x000000FF000000FF) << 16) | ((v >> 16) & 0x000000FF000000FF)
			binary.LittleEndian.PutUint64(dst[i:], rb|ag)
			continue
		}
		premulScalar(dst[i:i+8], src[i:i+8])
	}
	if i < n {
		premulScalar(dst[i:], src[i:])
	}
}

func premulScalar(dst, src []byte) {
	for i := 0; i+4 <= len(dst); i += 4 {
		a := uint32(src[i+3])
		if a == 255 {
			r, g, b := src[i], src[i+1], src[i+2]
			dst[i], dst[i+1], dst[i+2], dst[i+3] = b, g, r, 255
		} else if a == 0 {
			dst[i], dst[i+1], dst[i+2], dst[i+3] = 0, 0, 0, 0
		} else {
			r, g, b := uint32(src[i]), uint32(src[i+1]), uint32(src[i+2])
			tb := b*a + 128
			tg := g*a + 128
			tr := r*a + 128
			dst[i] = byte((tb + (tb >> 8)) >> 8)
			dst[i+1] = byte((tg + (tg >> 8)) >> 8)
			dst[i+2] = byte((tr + (tr >> 8)) >> 8)
			dst[i+3] = byte(a)
		}
	}
}

func darkenSWAR(dst, src []byte, factor uint8) {
	const maskRB = uint64(0x00FF00FF00FF00FF)
	const maskG = uint64(0x0000FF000000FF00)
	const alpha2 = uint64(0xFF000000FF000000)
	scale := uint64(factor)
	n := len(dst)
	i := 0
	for ; i+8 <= n; i += 8 {
		v := binary.LittleEndian.Uint64(src[i:])
		rb := (((v & maskRB) * scale) >> 8) & maskRB
		g := (((v & maskG) >> 8) * scale) & maskG
		binary.LittleEndian.PutUint64(dst[i:], rb|g|alpha2)
	}
	for ; i+4 <= n; i += 4 {
		dst[i] = byte((uint32(src[i]) * uint32(factor)) >> 8)
		dst[i+1] = byte((uint32(src[i+1]) * uint32(factor)) >> 8)
		dst[i+2] = byte((uint32(src[i+2]) * uint32(factor)) >> 8)
		dst[i+3] = 0xFF
	}
}

// NRGBAToNV12 converts a strided 2D NRGBA/RGBA image (srcW x srcH) into BT.601
// studio-swing NV12 (evenW x evenH Y plane followed by evenW x (evenH/2) interleaved
// UV plane), replicating edge pixels when evenW > srcW or evenH > srcH.
func NRGBAToNV12(dst []byte, evenW, evenH int, src []byte, srcStride, srcW, srcH int) {
	if srcW <= 0 || srcH <= 0 || evenW <= 0 || evenH <= 0 {
		return
	}
	evenW &^= 1
	evenH &^= 1
	if evenW == 0 || evenH == 0 || len(dst) < evenW*evenH*3/2 {
		return
	}
	yPlane := dst[:evenW*evenH]
	uvPlane := dst[evenW*evenH : evenW*evenH*3/2]

	fastW := min(evenW, srcW) &^ 1
	fastH := min(evenH, srcH) &^ 1

	for y := 0; y < fastH; y += 2 {
		r0 := src[y*srcStride : y*srcStride+fastW*4]
		r1 := src[(y+1)*srcStride : (y+1)*srcStride+fastW*4]
		yRow0 := yPlane[y*evenW : y*evenW+fastW]
		yRow1 := yPlane[(y+1)*evenW : (y+1)*evenW+fastW]
		uvRow := uvPlane[(y>>1)*evenW : (y>>1)*evenW+fastW]
		nv12RowPairArch(yRow0, yRow1, uvRow, r0, r1, fastW)
	}

	if fastW < evenW || fastH < evenH {
		for y := 0; y < evenH; y++ {
			xStart := 0
			if y < fastH {
				xStart = fastW
			}
			if xStart >= evenW {
				continue
			}
			sy := min(srcH-1, y)
			row := src[sy*srcStride:]
			yRow := yPlane[y*evenW:]
			for x := xStart; x < evenW; x++ {
				sx := min(srcW-1, x)
				o := sx * 4
				r, g, b := int(row[o]), int(row[o+1]), int(row[o+2])
				yRow[x] = byte(((66*r + 129*g + 25*b + 128) >> 8) + 16)
			}
		}
		for y := 0; y < evenH; y += 2 {
			xStart := 0
			if y < fastH {
				xStart = fastW
			}
			if xStart >= evenW {
				continue
			}
			sy0, sy1 := min(srcH-1, y), min(srcH-1, y+1)
			r0 := src[sy0*srcStride:]
			r1 := src[sy1*srcStride:]
			uvRow := uvPlane[(y>>1)*evenW:]
			for x := xStart; x < evenW; x += 2 {
				sx0, sx1 := min(srcW-1, x), min(srcW-1, x+1)
				o0, o1 := sx0*4, sx1*4
				ra := (int(r0[o0]) + int(r0[o1]) + int(r1[o0]) + int(r1[o1]) + 2) >> 2
				ga := (int(r0[o0+1]) + int(r0[o1+1]) + int(r1[o0+1]) + int(r1[o1+1]) + 2) >> 2
				ba := (int(r0[o0+2]) + int(r0[o1+2]) + int(r1[o0+2]) + int(r1[o1+2]) + 2) >> 2
				uvRow[x] = byte(((-38*ra - 74*ga + 112*ba + 128) >> 8) + 128)
				uvRow[x+1] = byte(((112*ra - 94*ga - 18*ba + 128) >> 8) + 128)
			}
		}
	}
}

func nv12RowPairScalar(yRow0, yRow1, uvRow, r0, r1 []byte, fastW int) {
	for x := 0; x < fastW; x += 2 {
		o := x * 4
		r00, g00, b00 := int(r0[o]), int(r0[o+1]), int(r0[o+2])
		r01, g01, b01 := int(r0[o+4]), int(r0[o+5]), int(r0[o+6])
		r10, g10, b10 := int(r1[o]), int(r1[o+1]), int(r1[o+2])
		r11, g11, b11 := int(r1[o+4]), int(r1[o+5]), int(r1[o+6])

		yRow0[x] = byte(((66*r00 + 129*g00 + 25*b00 + 128) >> 8) + 16)
		yRow0[x+1] = byte(((66*r01 + 129*g01 + 25*b01 + 128) >> 8) + 16)
		yRow1[x] = byte(((66*r10 + 129*g10 + 25*b10 + 128) >> 8) + 16)
		yRow1[x+1] = byte(((66*r11 + 129*g11 + 25*b11 + 128) >> 8) + 16)

		ra := (r00 + r01 + r10 + r11 + 2) >> 2
		ga := (g00 + g01 + g10 + g11 + 2) >> 2
		ba := (b00 + b01 + b10 + b11 + 2) >> 2
		uvRow[x] = byte(((-38*ra - 74*ga + 112*ba + 128) >> 8) + 128)
		uvRow[x+1] = byte(((112*ra - 94*ga - 18*ba + 128) >> 8) + 128)
	}
}
