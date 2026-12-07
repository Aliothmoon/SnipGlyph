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
