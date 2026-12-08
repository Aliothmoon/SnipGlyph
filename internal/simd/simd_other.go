//go:build !amd64

package simd

func swizzleArch(dst, src []byte, forceOpaque bool) {
	swizzleSWAR(dst, src, forceOpaque)
}

func premulArch(dst, src []byte) {
	premulSWAR(dst, src)
}

func darkenArch(dst, src []byte, factor uint8) {
	darkenSWAR(dst, src, factor)
}

func nv12RowPairArch(yRow0, yRow1, uvRow, srcRow0, srcRow1 []byte, fastW int) {
	nv12RowPairScalar(yRow0, yRow1, uvRow, srcRow0, srcRow1, fastW)
}
