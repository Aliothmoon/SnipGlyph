package simd

import (
	"bytes"
	"testing"
)

func TestSwizzlePremulDarkenTransposeBitExact(t *testing.T) {
	for _, nPx := range []int{1, 3, 7, 8, 9, 15, 16, 17, 31, 32, 33, 1029} {
		src := make([]byte, nPx*4)
		for i := range src {
			src[i] = byte((i*37 + 19) & 0xFF)
		}

		// 1. Swizzle non-opaque
		got := make([]byte, len(src))
		want := make([]byte, len(src))
		SwizzleBGRA(got, src, false)
		swizzleSWAR(want, src, false)
		if !bytes.Equal(got, want) {
			t.Fatalf("SwizzleBGRA(false) mismatch at nPx=%d", nPx)
		}

		// 2. Swizzle forceOpaque + in-place
		copy(got, src)
		SwizzleBGRA(got, got, true)
		swizzleSWAR(want, src, true)
		if !bytes.Equal(got, want) {
			t.Fatalf("SwizzleBGRA(true, in-place) mismatch at nPx=%d", nPx)
		}

		// 3. Premultiply mixed alpha
		PremultiplyNRGBAToBGRA(got, src)
		for i := 0; i < len(src); i += 4 {
			r, g, b, a := uint32(src[i]), uint32(src[i+1]), uint32(src[i+2]), uint32(src[i+3])
			want[i] = byte((b*a + 127) / 255)
			want[i+1] = byte((g*a + 127) / 255)
			want[i+2] = byte((r*a + 127) / 255)
			want[i+3] = byte(a)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("PremultiplyNRGBAToBGRA(mixed) mismatch at nPx=%d", nPx)
		}

		// 4. Premultiply all-opaque
		opqSrc := append([]byte(nil), src...)
		for i := 3; i < len(opqSrc); i += 4 {
			opqSrc[i] = 255
		}
		PremultiplyNRGBAToBGRA(got, opqSrc)
		swizzleSWAR(want, opqSrc, true)
		if !bytes.Equal(got, want) {
			t.Fatalf("PremultiplyNRGBAToBGRA(opaque) mismatch at nPx=%d", nPx)
		}

		// 5. DarkenBGRA
		DarkenBGRA(got, src, 141)
		for i := 0; i < len(src); i += 4 {
			want[i] = byte((uint32(src[i]) * 141) >> 8)
			want[i+1] = byte((uint32(src[i+1]) * 141) >> 8)
			want[i+2] = byte((uint32(src[i+2]) * 141) >> 8)
			want[i+3] = 0xFF
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("DarkenBGRA mismatch at nPx=%d", nPx)
		}
	}

	// 6. Transpose32 roundtrip on non-multiple-of-32 dimensions
	const w, h = 137, 93
	orig := make([]byte, w*h*4)
	for i := range orig {
		orig[i] = byte((i*13 + 7) & 0xFF)
	}
	trans := make([]byte, h*w*4)
	back := make([]byte, w*h*4)
	Transpose32(trans, h*4, orig, w*4, w, h)
	Transpose32(back, w*4, trans, h*4, h, w)
	if !bytes.Equal(orig, back) {
		t.Fatalf("Transpose32 roundtrip mismatch")
	}
}

func BenchmarkSwizzleAVX2_1080p(b *testing.B) {
	src := make([]byte, 1920*1080*4)
	dst := make([]byte, len(src))
	b.SetBytes(int64(len(src)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		SwizzleBGRA(dst, src, true)
	}
}

func BenchmarkPremulOpaqueAVX2_1080p(b *testing.B) {
	src := make([]byte, 1920*1080*4)
	for i := 3; i < len(src); i += 4 {
		src[i] = 255
	}
	dst := make([]byte, len(src))
	b.SetBytes(int64(len(src)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		PremultiplyNRGBAToBGRA(dst, src)
	}
}

func BenchmarkDarkenAVX2_1080p(b *testing.B) {
	src := make([]byte, 1920*1080*4)
	dst := make([]byte, len(src))
	b.SetBytes(int64(len(src)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		DarkenBGRA(dst, src, 141)
	}
}

func TestNRGBAToNV12BitExact(t *testing.T) {
	refNV12 := func(dst []byte, evenW, evenH int, src []byte, stride, sw, sh int) {
		yPlane := dst[:evenW*evenH]
		uvPlane := dst[evenW*evenH : evenW*evenH*3/2]
		for y := 0; y < evenH; y++ {
			sy := min(sh-1, y)
			row := src[sy*stride:]
			yRow := yPlane[y*evenW:]
			for x := 0; x < evenW; x++ {
				sx := min(sw-1, x)
				o := sx * 4
				r, g, b := int(row[o]), int(row[o+1]), int(row[o+2])
				yRow[x] = byte(((66*r + 129*g + 25*b + 128) >> 8) + 16)
			}
		}
		for y := 0; y < evenH; y += 2 {
			sy0, sy1 := min(sh-1, y), min(sh-1, y+1)
			r0 := src[sy0*stride:]
			r1 := src[sy1*stride:]
			uvRow := uvPlane[(y>>1)*evenW:]
			for x := 0; x < evenW; x += 2 {
				sx0, sx1 := min(sw-1, x), min(sw-1, x+1)
				o0, o1 := sx0*4, sx1*4
				ra := (int(r0[o0]) + int(r0[o1]) + int(r1[o0]) + int(r1[o1]) + 2) >> 2
				ga := (int(r0[o0+1]) + int(r0[o1+1]) + int(r1[o0+1]) + int(r1[o1+1]) + 2) >> 2
				ba := (int(r0[o0+2]) + int(r0[o1+2]) + int(r1[o0+2]) + int(r1[o1+2]) + 2) >> 2
				uvRow[x] = byte(((-38*ra - 74*ga + 112*ba + 128) >> 8) + 128)
				uvRow[x+1] = byte(((112*ra - 94*ga - 18*ba + 128) >> 8) + 128)
			}
		}
	}

	for _, tc := range [][2]int{{2, 2}, {6, 4}, {8, 4}, {10, 6}, {15, 9}, {32, 16}, {73, 41}, {320, 180}} {
		sw, sh := tc[0], tc[1]
		evenW, evenH := (sw+1)&^1, (sh+1)&^1
		stride := sw*4 + 16 // non-tight stride
		src := make([]byte, sh*stride)
		for i := range src {
			src[i] = byte((i*53 + 17) & 0xFF)
		}
		got := make([]byte, evenW*evenH*3/2)
		want := make([]byte, evenW*evenH*3/2)
		NRGBAToNV12(got, evenW, evenH, src, stride, sw, sh)
		refNV12(want, evenW, evenH, src, stride, sw, sh)
		if !bytes.Equal(got, want) {
			for idx := range got {
				if got[idx] != want[idx] {
					t.Fatalf("NRGBAToNV12 mismatch at %dx%d byte %d: got=%d want=%d", sw, sh, idx, got[idx], want[idx])
				}
			}
		}
	}
}

func BenchmarkNRGBAToNV12AVX2_1080p(b *testing.B) {
	const w, h = 1920, 1080
	src := make([]byte, w*h*4)
	dst := make([]byte, w*h*3/2)
	b.SetBytes(int64(len(src)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		NRGBAToNV12(dst, w, h, src, w*4, w, h)
	}
}

func TestAllOpaque(t *testing.T) {
	for _, nPx := range []int{0, 1, 2, 7, 8, 9, 31, 32, 33, 1024, 1029} {
		buf := make([]byte, nPx*4)
		for i := 3; i < len(buf); i += 4 {
			buf[i] = 255
		}
		if !AllOpaque(buf) {
			t.Fatalf("nPx=%d: expected AllOpaque=true", nPx)
		}
		if nPx > 0 {
			for _, bad := range []int{0, nPx / 2, nPx - 1} {
				buf[bad*4+3] = 254
				if AllOpaque(buf) {
					t.Fatalf("nPx=%d bad=%d: expected AllOpaque=false", nPx, bad)
				}
				buf[bad*4+3] = 255
			}
		}
	}
}

func TestRGBA32ToBGR24(t *testing.T) {
	for _, nPx := range []int{0, 1, 3, 4, 5, 15, 16, 17, 31, 32, 67, 1920} {
		src := make([]byte, nPx*4)
		for i := range src {
			src[i] = byte((i*37 + 11) & 0xFF)
		}
		// Add sentinel bytes after dst to prove zero out-of-bounds write.
		dstBuf := make([]byte, nPx*3+16)
		for i := range dstBuf {
			dstBuf[i] = 0xA5
		}
		RGBA32ToBGR24(dstBuf[:nPx*3], src)
		for i := 0; i < nPx; i++ {
			so, do := i*4, i*3
			if dstBuf[do] != src[so+2] || dstBuf[do+1] != src[so+1] || dstBuf[do+2] != src[so] {
				t.Fatalf("nPx=%d px=%d: got [%d,%d,%d], want [%d,%d,%d]",
					nPx, i, dstBuf[do], dstBuf[do+1], dstBuf[do+2], src[so+2], src[so+1], src[so])
			}
		}
		for i := nPx * 3; i < len(dstBuf); i++ {
			if dstBuf[i] != 0xA5 {
				t.Fatalf("nPx=%d: out-of-bounds write at sentinel offset %d (got 0x%02x)", nPx, i-nPx*3, dstBuf[i])
			}
		}
	}
}

func TestTranspose32AVX2(t *testing.T) {
	dims := [][2]int{{1, 1}, {7, 9}, {8, 8}, {15, 17}, {32, 32}, {37, 65}, {128, 73}}
	for _, d := range dims {
		w, h := d[0], d[1]
		src := make([]byte, w*h*4)
		for i := range src {
			src[i] = byte((i*13 + 7) & 0xFF)
		}
		got := make([]byte, w*h*4)
		want := make([]byte, w*h*4)
		Transpose32(got, h*4, src, w*4, w, h)
		transpose32Scalar(want, h*4, src, w*4, w, h)
		if !bytes.Equal(got, want) {
			t.Fatalf("Transpose32 %dx%d mismatch vs scalar", w, h)
		}
	}
}

func BenchmarkTranspose32_1080p(b *testing.B) {
	const w, h = 1920, 1080
	src := make([]byte, w*h*4)
	dst := make([]byte, w*h*4)
	b.SetBytes(int64(len(src)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Transpose32(dst, h*4, src, w*4, w, h)
	}
}
