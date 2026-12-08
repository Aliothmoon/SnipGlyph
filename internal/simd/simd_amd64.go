//go:build amd64

package simd

import (
	"unsafe"

	"golang.org/x/sys/cpu"
)

var (
	hasAVX2  = cpu.X86.HasAVX2
	hasSSSE3 = cpu.X86.HasSSSE3
)

//go:noescape
func swizzleAVX2(dst, src *byte, nBytes int, forceOpaque uint8)

//go:noescape
func swizzleSSSE3(dst, src *byte, nBytes int, forceOpaque uint8)

//go:noescape
func darkenAVX2(dst, src *byte, nBytes int, factor uint16)

//go:noescape
func countOpaqueAVX2(src *byte, nBytes int) int

func swizzleArch(dst, src []byte, forceOpaque bool) {
	n := len(dst)
	var opq uint8
	if forceOpaque {
		opq = 1
	}
	if hasAVX2 && n >= 32 {
		vec := n &^ 31
		swizzleAVX2(&dst[0], &src[0], vec, opq)
		if vec < n {
			swizzleSWAR(dst[vec:], src[vec:], forceOpaque)
		}
		return
	}
	if hasSSSE3 && n >= 16 {
		vec := n &^ 15
		swizzleSSSE3(&dst[0], &src[0], vec, opq)
		if vec < n {
			swizzleSWAR(dst[vec:], src[vec:], forceOpaque)
		}
		return
	}
	swizzleSWAR(dst, src, forceOpaque)
}

func premulArch(dst, src []byte) {
	n := len(dst)
	if hasAVX2 && n >= 32 {
		vec := n &^ 31
		// Fast check if entire buffer (or 4KB chunks) is opaque — 99.9% of screenshots/video frames!
		const chunk = 4096
		i := 0
		for ; i+chunk <= vec; i += chunk {
			if countOpaqueAVX2(&src[i], chunk) == chunk {
				swizzleAVX2(&dst[i], &src[i], chunk, 1)
			} else {
				premulChunkAVX2Fallback(dst[i:i+chunk], src[i:i+chunk])
			}
		}
		if i < vec {
			rem := vec - i
			if countOpaqueAVX2(&src[i], rem) == rem {
				swizzleAVX2(&dst[i], &src[i], rem, 1)
			} else {
				premulChunkAVX2Fallback(dst[i:vec], src[i:vec])
			}
		}
		if vec < n {
			premulScalar(dst[vec:], src[vec:])
		}
		return
	}
	premulSWAR(dst, src)
}

func premulChunkAVX2Fallback(dst, src []byte) {
	// Granular 32-byte (8-pixel) check so large translucent overlays still fly on opaque spans.
	n := len(dst)
	for i := 0; i < n; i += 32 {
		if countOpaqueAVX2(&src[i], 32) == 32 {
			swizzleAVX2(&dst[i], &src[i], 32, 1)
		} else {
			premulScalar(dst[i:i+32], src[i:i+32])
		}
	}
}

func darkenArch(dst, src []byte, factor uint8) {
	n := len(dst)
	if hasAVX2 && n >= 32 {
		vec := n &^ 31
		darkenAVX2(&dst[0], &src[0], vec, uint16(factor))
		if vec < n {
			darkenSWAR(dst[vec:], src[vec:], factor)
		}
		return
	}
	darkenSWAR(dst, src, factor)
}

//go:noescape
func nv12RowPairAVX2(yRow0, yRow1, uvRow, srcRow0, srcRow1 *byte, nPixels int)

func nv12RowPairArch(yRow0, yRow1, uvRow, srcRow0, srcRow1 []byte, fastW int) {
	if hasAVX2 && fastW >= 8 {
		vecPx := fastW &^ 7
		nv12RowPairAVX2(&yRow0[0], &yRow1[0], &uvRow[0], &srcRow0[0], &srcRow1[0], vecPx)
		if vecPx < fastW {
			nv12RowPairScalar(yRow0[vecPx:], yRow1[vecPx:], uvRow[vecPx:], srcRow0[vecPx*4:], srcRow1[vecPx*4:], fastW-vecPx)
		}
		return
	}
	nv12RowPairScalar(yRow0, yRow1, uvRow, srcRow0, srcRow1, fastW)
}

//go:noescape
func rgba32ToBGR24SSSE3(dst, src *byte, nPx int)

//go:noescape
func transpose8x8AVX2(dst, src *byte, dstStrideBytes, srcStrideBytes int)

func allOpaqueArch(src []byte) bool {
	n := len(src) &^ 3
	if n == 0 {
		return true
	}
	if hasAVX2 && n >= 32 {
		vec := n &^ 31
		const chunk = 4096
		i := 0
		for ; i+chunk <= vec; i += chunk {
			if countOpaqueAVX2(&src[i], chunk) != chunk {
				return false
			}
		}
		if i < vec {
			rem := vec - i
			if countOpaqueAVX2(&src[i], rem) != rem {
				return false
			}
		}
		return allOpaqueSWAR(src[vec:n])
	}
	return allOpaqueSWAR(src[:n])
}

func rgba32ToBGR24Arch(dst, src []byte) {
	nPx := min(len(src)/4, len(dst)/3)
	if nPx <= 0 {
		return
	}
	if hasSSSE3 && nPx >= 4 {
		vecPx := nPx &^ 3
		rgba32ToBGR24SSSE3(&dst[0], &src[0], vecPx)
		if vecPx < nPx {
			rgba32ToBGR24SWAR(dst[vecPx*3:], src[vecPx*4:])
		}
		return
	}
	rgba32ToBGR24SWAR(dst, src)
}

func transpose32Arch(dst []byte, dstStrideBytes int, src []byte, srcStrideBytes int, srcW, srcH int) {
	if !hasAVX2 || srcW < 8 || srcH < 8 {
		transpose32Scalar(dst, dstStrideBytes, src, srcStrideBytes, srcW, srcH)
		return
	}
	const tile = 32
	fullW := srcW &^ 7
	fullH := srcH &^ 7
	for by := 0; by < fullH; by += tile {
		yEnd := min(fullH, by+tile)
		for bx := 0; bx < fullW; bx += tile {
			xEnd := min(fullW, bx+tile)
			for y := by; y < yEnd; y += 8 {
				for x := bx; x < xEnd; x += 8 {
					transpose8x8AVX2(
						&dst[x*dstStrideBytes+y*4],
						&src[y*srcStrideBytes+x*4],
						dstStrideBytes,
						srcStrideBytes,
					)
				}
			}
		}
	}
	// Remainder right columns [fullW..srcW) x [0..srcH)
	if fullW < srcW {
		srcStride := srcStrideBytes >> 2
		dstStride := dstStrideBytes >> 2
		src32 := unsafe.Slice((*uint32)(unsafe.Pointer(&src[0])), (srcH-1)*srcStride+srcW)
		dst32 := unsafe.Slice((*uint32)(unsafe.Pointer(&dst[0])), (srcW-1)*dstStride+srcH)
		for y := 0; y < srcH; y++ {
			sRow := src32[y*srcStride:]
			for x := fullW; x < srcW; x++ {
				dst32[x*dstStride+y] = sRow[x]
			}
		}
	}
	// Remainder bottom rows [0..fullW) x [fullH..srcH)
	if fullH < srcH {
		srcStride := srcStrideBytes >> 2
		dstStride := dstStrideBytes >> 2
		src32 := unsafe.Slice((*uint32)(unsafe.Pointer(&src[0])), (srcH-1)*srcStride+srcW)
		dst32 := unsafe.Slice((*uint32)(unsafe.Pointer(&dst[0])), (srcW-1)*dstStride+srcH)
		for y := fullH; y < srcH; y++ {
			sRow := src32[y*srcStride:]
			for x := 0; x < fullW; x++ {
				dst32[x*dstStride+y] = sRow[x]
			}
		}
	}
}
