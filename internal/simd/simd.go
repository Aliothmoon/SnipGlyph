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

// Transpose32 transposes a 2D w x h grid of 32-bit pixels into an h x w grid
// using 32x32 L1D-resident cache blocking (4 KB source tile + 4 KB dest tile),
// avoiding L1/L2 cache and dTLB thrashing on wide horizontal screenshots.
func Transpose32(dst []byte, dstStrideBytes int, src []byte, srcStrideBytes int, srcW, srcH int) {
	if srcW <= 0 || srcH <= 0 {
		return
	}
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
