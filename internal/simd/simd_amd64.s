//go:build amd64

#include "textflag.h"

// Shuffle mask swapping R <-> B inside each 4-byte pixel across 16-byte lane:
// [2, 1, 0, 3,  6, 5, 4, 7,  10, 9, 8, 11,  14, 13, 12, 15]
DATA swizzleMask<>+0x00(SB)/8, $0x0704050603000102
DATA swizzleMask<>+0x08(SB)/8, $0x0f0c0d0e0b08090a
DATA swizzleMask<>+0x10(SB)/8, $0x0704050603000102
DATA swizzleMask<>+0x18(SB)/8, $0x0f0c0d0e0b08090a
GLOBL swizzleMask<>(SB), (RODATA|NOPTR), $32

// Opaque alpha mask: 0xFF000000 repeated across 8 uint32 lanes
DATA alphaMask<>+0x00(SB)/8, $0xff000000ff000000
DATA alphaMask<>+0x08(SB)/8, $0xff000000ff000000
DATA alphaMask<>+0x10(SB)/8, $0xff000000ff000000
DATA alphaMask<>+0x18(SB)/8, $0xff000000ff000000
GLOBL alphaMask<>(SB), (RODATA|NOPTR), $32

// func swizzleAVX2(dst, src *byte, nBytes int, forceOpaque uint8)
// Requires nBytes >= 32 && nBytes % 32 == 0. Safe for dst == src (in-place).
TEXT ·swizzleAVX2(SB), NOSPLIT, $0-25
	MOVQ  dst+0(FP), DI
	MOVQ  src+8(FP), SI
	MOVQ  nBytes+16(FP), CX
	MOVBQZX forceOpaque+24(FP), DX

	VMOVDQU swizzleMask<>(SB), Y2
	VPXOR   Y3, Y3, Y3
	TESTQ   DX, DX
	JZ      avx2_loop64
	VMOVDQU alphaMask<>(SB), Y3

avx2_loop64:
	CMPQ    CX, $64
	JL      avx2_tail32
	VMOVDQU 0(SI), Y0
	VMOVDQU 32(SI), Y1
	VPSHUFB Y2, Y0, Y0
	VPSHUFB Y2, Y1, Y1
	VPOR    Y3, Y0, Y0
	VPOR    Y3, Y1, Y1
	VMOVDQU Y0, 0(DI)
	VMOVDQU Y1, 32(DI)
	ADDQ    $64, SI
	ADDQ    $64, DI
	SUBQ    $64, CX
	JMP     avx2_loop64

avx2_tail32:
	CMPQ    CX, $32
	JL      avx2_done
	VMOVDQU 0(SI), Y0
	VPSHUFB Y2, Y0, Y0
	VPOR    Y3, Y0, Y0
	VMOVDQU Y0, 0(DI)

avx2_done:
	VZEROUPPER
	RET

// func swizzleSSSE3(dst, src *byte, nBytes int, forceOpaque uint8)
// Requires nBytes >= 16 && nBytes % 16 == 0.
TEXT ·swizzleSSSE3(SB), NOSPLIT, $0-25
	MOVQ  dst+0(FP), DI
	MOVQ  src+8(FP), SI
	MOVQ  nBytes+16(FP), CX
	MOVBQZX forceOpaque+24(FP), DX

	MOVOU swizzleMask<>(SB), X2
	PXOR  X3, X3
	TESTQ DX, DX
	JZ    ssse3_loop
	MOVOU alphaMask<>(SB), X3

ssse3_loop:
	CMPQ  CX, $16
	JL    ssse3_done
	MOVOU 0(SI), X0
	PSHUFB X2, X0
	POR   X3, X0
	MOVOU X0, 0(DI)
	ADDQ  $16, SI
	ADDQ  $16, DI
	SUBQ  $16, CX
	JMP   ssse3_loop

ssse3_done:
	RET

// func countOpaqueAVX2(src *byte, nBytes int) int
// Returns nBytes if every pixel in src[0:nBytes] has alpha == 0xFF, else returns byte offset where non-opaque was seen.
// Requires nBytes >= 32 && nBytes % 32 == 0.
TEXT ·countOpaqueAVX2(SB), NOSPLIT, $0-24
	MOVQ    src+0(FP), SI
	MOVQ    nBytes+8(FP), CX
	XORQ    AX, AX
	VMOVDQU alphaMask<>(SB), Y2

opq_loop:
	CMPQ    AX, CX
	JGE     opq_all
	VMOVDQU (SI)(AX*1), Y0
	VPAND   Y2, Y0, Y0
	VPCMPEQD Y2, Y0, Y1
	VPMOVMSKB Y1, DX
	CMPL    DX, $-1
	JNE     opq_mismatch
	ADDQ    $32, AX
	JMP     opq_loop

opq_all:
	MOVQ    CX, ret+16(FP)
	VZEROUPPER
	RET

opq_mismatch:
	MOVQ    AX, ret+16(FP)
	VZEROUPPER
	RET

// func darkenAVX2(dst, src *byte, nBytes int, factor uint16)
// Computes dst[c] = (src[c] * factor) >> 8 for RGB and sets A = 0xFF.
// Requires nBytes >= 32 && nBytes % 32 == 0.
TEXT ·darkenAVX2(SB), NOSPLIT, $0-26
	MOVQ    dst+0(FP), DI
	MOVQ    src+8(FP), SI
	MOVQ    nBytes+16(FP), CX
	MOVWQZX factor+24(FP), AX

	// Broadcast 16-bit factor across all 16 uint16 lanes of Y4
	MOVD         AX, X4
	VPBROADCASTW X4, Y4
	VPXOR        Y5, Y5, Y5
	VMOVDQU      alphaMask<>(SB), Y6

dark_loop:
	CMPQ      CX, $32
	JL        dark_done
	VMOVDQU   0(SI), Y0
	VPUNPCKLBW Y5, Y0, Y1
	VPUNPCKHBW Y5, Y0, Y2
	VPMULLW   Y4, Y1, Y1
	VPMULLW   Y4, Y2, Y2
	VPSRLW    $8, Y1, Y1
	VPSRLW    $8, Y2, Y2
	VPACKUSWB Y2, Y1, Y0
	VPOR      Y6, Y0, Y0
	VMOVDQU   Y0, 0(DI)
	ADDQ      $32, SI
	ADDQ      $32, DI
	SUBQ      $32, CX
	JMP       dark_loop

dark_done:
	VZEROUPPER
	RET

// ---------- AVX2 Fused 2x8 RGBA/NRGBA -> BT.601 NV12 Kernel ----------

// Unpack [R, G] bytes of each 32-bit pixel into [int16(R), int16(G)]:
// [0, 0x80, 1, 0x80,  4, 0x80, 5, 0x80,  8, 0x80, 9, 0x80,  12, 0x80, 13, 0x80]
DATA nv12MaskRG<>+0x00(SB)/8, $0x8005800480018000
DATA nv12MaskRG<>+0x08(SB)/8, $0x800d800c80098008
DATA nv12MaskRG<>+0x10(SB)/8, $0x8005800480018000
DATA nv12MaskRG<>+0x18(SB)/8, $0x800d800c80098008
GLOBL nv12MaskRG<>(SB), (RODATA|NOPTR), $32

// Unpack [B, 0] bytes of each 32-bit pixel into [int16(B), 0]:
// [2, 0x80, 0x80, 0x80,  6, 0x80, 0x80, 0x80,  10, 0x80, 0x80, 0x80,  14, 0x80, 0x80, 0x80]
DATA nv12MaskB<>+0x00(SB)/8, $0x8080800680808002
DATA nv12MaskB<>+0x08(SB)/8, $0x8080800e8080800a
DATA nv12MaskB<>+0x10(SB)/8, $0x8080800680808002
DATA nv12MaskB<>+0x18(SB)/8, $0x8080800e8080800a
GLOBL nv12MaskB<>(SB), (RODATA|NOPTR), $32

// [int16(0), int16(1)] repeated across 8 dwords -> 0x00010000
DATA nv12OneHi<>+0x00(SB)/8, $0x0001000000010000
DATA nv12OneHi<>+0x08(SB)/8, $0x0001000000010000
DATA nv12OneHi<>+0x10(SB)/8, $0x0001000000010000
DATA nv12OneHi<>+0x18(SB)/8, $0x0001000000010000
GLOBL nv12OneHi<>(SB), (RODATA|NOPTR), $32

// Y coefficients for [R, G]: [int16(66), int16(129)] = 0x00810042
DATA nv12CoeffYRG<>+0x00(SB)/8, $0x0081004200810042
DATA nv12CoeffYRG<>+0x08(SB)/8, $0x0081004200810042
DATA nv12CoeffYRG<>+0x10(SB)/8, $0x0081004200810042
DATA nv12CoeffYRG<>+0x18(SB)/8, $0x0081004200810042
GLOBL nv12CoeffYRG<>(SB), (RODATA|NOPTR), $32

// Y coefficients for [B, 1]: [int16(25), int16(4224)] = 0x10800019 (4224 = 128 + 16*256)
DATA nv12CoeffYB<>+0x00(SB)/8, $0x1080001910800019
DATA nv12CoeffYB<>+0x08(SB)/8, $0x1080001910800019
DATA nv12CoeffYB<>+0x10(SB)/8, $0x1080001910800019
DATA nv12CoeffYB<>+0x18(SB)/8, $0x1080001910800019
GLOBL nv12CoeffYB<>(SB), (RODATA|NOPTR), $32

// Pack low byte of 4 dwords per lane into bytes 0..3: [0, 4, 8, 12, 0x80...]
DATA nv12PackY<>+0x00(SB)/8, $0x808080800c080400
DATA nv12PackY<>+0x08(SB)/8, $0x8080808080808080
DATA nv12PackY<>+0x10(SB)/8, $0x808080800c080400
DATA nv12PackY<>+0x18(SB)/8, $0x8080808080808080
GLOBL nv12PackY<>(SB), (RODATA|NOPTR), $32

// Unpack even pixel of each 64-bit pair into [uint16(R0), uint16(G0), uint16(B0), 0]
DATA nv12EvenPx<>+0x00(SB)/8, $0x8080800280018000
DATA nv12EvenPx<>+0x08(SB)/8, $0x8080800a80098008
DATA nv12EvenPx<>+0x10(SB)/8, $0x8080800280018000
DATA nv12EvenPx<>+0x18(SB)/8, $0x8080800a80098008
GLOBL nv12EvenPx<>(SB), (RODATA|NOPTR), $32

// Unpack odd pixel of each 64-bit pair into [uint16(R1), uint16(G1), uint16(B1), 0]
DATA nv12OddPx<>+0x00(SB)/8, $0x8080800680058004
DATA nv12OddPx<>+0x08(SB)/8, $0x8080800e800d800c
DATA nv12OddPx<>+0x10(SB)/8, $0x8080800680058004
DATA nv12OddPx<>+0x18(SB)/8, $0x8080800e800d800c
GLOBL nv12OddPx<>(SB), (RODATA|NOPTR), $32

// Rounding bias +2 across all uint16 words for (sum + 2) >> 2
DATA nv12Bias2W<>+0x00(SB)/8, $0x0002000200020002
DATA nv12Bias2W<>+0x08(SB)/8, $0x0002000200020002
DATA nv12Bias2W<>+0x10(SB)/8, $0x0002000200020002
DATA nv12Bias2W<>+0x18(SB)/8, $0x0002000200020002
GLOBL nv12Bias2W<>(SB), (RODATA|NOPTR), $32

// Set word 3 of each qword to int16(1): [0, 0, 0, 1] -> 0x0001_0000_0000_0000
DATA nv12SetW3One<>+0x00(SB)/8, $0x0001000000000000
DATA nv12SetW3One<>+0x08(SB)/8, $0x0001000000000000
DATA nv12SetW3One<>+0x10(SB)/8, $0x0001000000000000
DATA nv12SetW3One<>+0x18(SB)/8, $0x0001000000000000
GLOBL nv12SetW3One<>(SB), (RODATA|NOPTR), $32

// U coefficients for [ra, ga, ba, 1]: [-38, -74, 112, 128] = [0xffda, 0xffb6, 0x0070, 0x0080]
DATA nv12CoeffU<>+0x00(SB)/8, $0x00800070ffb6ffda
DATA nv12CoeffU<>+0x08(SB)/8, $0x00800070ffb6ffda
DATA nv12CoeffU<>+0x10(SB)/8, $0x00800070ffb6ffda
DATA nv12CoeffU<>+0x18(SB)/8, $0x00800070ffb6ffda
GLOBL nv12CoeffU<>(SB), (RODATA|NOPTR), $32

// V coefficients for [ra, ga, ba, 1]: [112, -94, -18, 128] = [0x0070, 0xffa2, 0xffee, 0x0080]
DATA nv12CoeffV<>+0x00(SB)/8, $0x0080ffeeffa20070
DATA nv12CoeffV<>+0x08(SB)/8, $0x0080ffeeffa20070
DATA nv12CoeffV<>+0x10(SB)/8, $0x0080ffeeffa20070
DATA nv12CoeffV<>+0x18(SB)/8, $0x0080ffeeffa20070
GLOBL nv12CoeffV<>(SB), (RODATA|NOPTR), $32

// int32(128) broadcast across 8 dwords
DATA nv12Add128D<>+0x00(SB)/8, $0x0000008000000080
DATA nv12Add128D<>+0x08(SB)/8, $0x0000008000000080
DATA nv12Add128D<>+0x10(SB)/8, $0x0000008000000080
DATA nv12Add128D<>+0x18(SB)/8, $0x0000008000000080
GLOBL nv12Add128D<>(SB), (RODATA|NOPTR), $32

// Interleave [U0, U1, V0, V1] low bytes (at 0, 4, 8, 12) -> [U0, V0, U1, V1] = [0, 8, 4, 12, 0x80...]
DATA nv12PackUV<>+0x00(SB)/8, $0x808080800c040800
DATA nv12PackUV<>+0x08(SB)/8, $0x8080808080808080
DATA nv12PackUV<>+0x10(SB)/8, $0x808080800c040800
DATA nv12PackUV<>+0x18(SB)/8, $0x8080808080808080
GLOBL nv12PackUV<>(SB), (RODATA|NOPTR), $32

// func nv12RowPairAVX2(yRow0, yRow1, uvRow, srcRow0, srcRow1 *byte, nPixels int)
// Requires nPixels >= 8 && nPixels % 8 == 0.
TEXT ·nv12RowPairAVX2(SB), NOSPLIT, $0-48
	MOVQ yRow0+0(FP), DI
	MOVQ yRow1+8(FP), DX
	MOVQ uvRow+16(FP), R8
	MOVQ srcRow0+24(FP), SI
	MOVQ srcRow1+32(FP), R9
	MOVQ nPixels+40(FP), CX

	VMOVDQU nv12MaskRG<>(SB), Y8
	VMOVDQU nv12MaskB<>(SB), Y9
	VMOVDQU nv12OneHi<>(SB), Y10
	VMOVDQU nv12CoeffYRG<>(SB), Y11
	VMOVDQU nv12CoeffYB<>(SB), Y12
	VMOVDQU nv12PackY<>(SB), Y13
	VMOVDQU nv12EvenPx<>(SB), Y14
	VMOVDQU nv12OddPx<>(SB), Y15

nv12_loop8:
	CMPQ CX, $8
	JL   nv12_done

	VMOVDQU 0(SI), Y0
	VMOVDQU 0(R9), Y1

	// --- Row 0 Y (8 pixels) ---
	VPSHUFB  Y8, Y0, Y2
	VPMADDWD Y11, Y2, Y2
	VPSHUFB  Y9, Y0, Y3
	VPOR     Y10, Y3, Y3
	VPMADDWD Y12, Y3, Y3
	VPADDD   Y3, Y2, Y2
	VPSRAD   $8, Y2, Y2
	VPSHUFB  Y13, Y2, Y2
	MOVL     X2, 0(DI)
	VEXTRACTI128 $1, Y2, X4
	MOVL     X4, 4(DI)

	// --- Row 1 Y (8 pixels) ---
	VPSHUFB  Y8, Y1, Y2
	VPMADDWD Y11, Y2, Y2
	VPSHUFB  Y9, Y1, Y3
	VPOR     Y10, Y3, Y3
	VPMADDWD Y12, Y3, Y3
	VPADDD   Y3, Y2, Y2
	VPSRAD   $8, Y2, Y2
	VPSHUFB  Y13, Y2, Y2
	MOVL     X2, 0(DX)
	VEXTRACTI128 $1, Y2, X4
	MOVL     X4, 4(DX)

	// --- 2x2 Subsampled UV (4 blocks = 8 bytes) ---
	VPSHUFB Y14, Y0, Y2
	VPSHUFB Y15, Y0, Y3
	VPADDW  Y3, Y2, Y2
	VPSHUFB Y14, Y1, Y3
	VPADDW  Y3, Y2, Y2
	VPSHUFB Y15, Y1, Y3
	VPADDW  Y3, Y2, Y2
	VPADDW  nv12Bias2W<>(SB), Y2, Y2
	VPSRLW  $2, Y2, Y2
	VPOR    nv12SetW3One<>(SB), Y2, Y2

	VPMADDWD nv12CoeffU<>(SB), Y2, Y3
	VPMADDWD nv12CoeffV<>(SB), Y2, Y4
	VPHADDD  Y4, Y3, Y3
	VPSRAD   $8, Y3, Y3
	VPADDD   nv12Add128D<>(SB), Y3, Y3
	VPSHUFB  nv12PackUV<>(SB), Y3, Y3
	MOVL     X3, 0(R8)
	VEXTRACTI128 $1, Y3, X4
	MOVL     X4, 4(R8)

	ADDQ $32, SI
	ADDQ $32, R9
	ADDQ $8, DI
	ADDQ $8, DX
	ADDQ $8, R8
	SUBQ $8, CX
	JMP  nv12_loop8

nv12_done:
	VZEROUPPER
	RET

// Shuffle mask packing 4 RGBA32 pixels (16 bytes) -> 4 BGR24 pixels (12 bytes):
// [2,1,0, 6,5,4, 10,9,8, 14,13,12, 0x80,0x80,0x80,0x80]
DATA bgr24Mask<>+0x00(SB)/8, $0x090a040506000102
DATA bgr24Mask<>+0x08(SB)/8, $0x808080800c0d0e08
GLOBL bgr24Mask<>(SB), (RODATA|NOPTR), $16

// func rgba32ToBGR24SSSE3(dst, src *byte, nPx int)
// Requires nPx >= 4 && nPx % 4 == 0. Never writes past dst + 3*nPx.
TEXT ·rgba32ToBGR24SSSE3(SB), NOSPLIT, $0-24
	MOVQ  dst+0(FP), DI
	MOVQ  src+8(FP), SI
	MOVQ  nPx+16(FP), CX
	MOVOU bgr24Mask<>(SB), X4

bgr24_loop16:
	CMPQ   CX, $16
	JL     bgr24_loop4
	MOVOU  0(SI), X0
	MOVOU  16(SI), X1
	MOVOU  32(SI), X2
	MOVOU  48(SI), X3
	PSHUFB X4, X0
	PSHUFB X4, X1
	PSHUFB X4, X2
	PSHUFB X4, X3
	MOVOU  X0, 0(DI)
	MOVOU  X1, 12(DI)
	MOVOU  X2, 24(DI)
	MOVQ   X3, 36(DI)
	PSRLDQ $8, X3
	MOVL   X3, 44(DI)
	ADDQ   $64, SI
	ADDQ   $48, DI
	SUBQ   $16, CX
	JMP    bgr24_loop16

bgr24_loop4:
	CMPQ   CX, $4
	JL     bgr24_done
	MOVOU  0(SI), X0
	PSHUFB X4, X0
	MOVQ   X0, 0(DI)
	PSRLDQ $8, X0
	MOVL   X0, 8(DI)
	ADDQ   $16, SI
	ADDQ   $12, DI
	SUBQ   $4, CX
	JMP    bgr24_loop4

bgr24_done:
	RET

// func transpose8x8AVX2(dst, src *byte, dstStrideBytes, srcStrideBytes int)
// Transposes an 8x8 block of 32-bit pixels using AVX2 register shuffles.
TEXT ·transpose8x8AVX2(SB), NOSPLIT, $0-32
	MOVQ dst+0(FP), DI
	MOVQ src+8(FP), SI
	MOVQ dstStrideBytes+16(FP), R9
	MOVQ srcStrideBytes+24(FP), R8

	VMOVDQU 0(SI), Y0
	ADDQ    R8, SI
	VMOVDQU 0(SI), Y1
	ADDQ    R8, SI
	VMOVDQU 0(SI), Y2
	ADDQ    R8, SI
	VMOVDQU 0(SI), Y3
	ADDQ    R8, SI
	VMOVDQU 0(SI), Y4
	ADDQ    R8, SI
	VMOVDQU 0(SI), Y5
	ADDQ    R8, SI
	VMOVDQU 0(SI), Y6
	ADDQ    R8, SI
	VMOVDQU 0(SI), Y7

	VPUNPCKLDQ Y1, Y0, Y8
	VPUNPCKHDQ Y1, Y0, Y9
	VPUNPCKLDQ Y3, Y2, Y10
	VPUNPCKHDQ Y3, Y2, Y11
	VPUNPCKLDQ Y5, Y4, Y12
	VPUNPCKHDQ Y5, Y4, Y13
	VPUNPCKLDQ Y7, Y6, Y14
	VPUNPCKHDQ Y7, Y6, Y15

	VPUNPCKLQDQ Y10, Y8, Y0
	VPUNPCKHQDQ Y10, Y8, Y1
	VPUNPCKLQDQ Y11, Y9, Y2
	VPUNPCKHQDQ Y11, Y9, Y3
	VPUNPCKLQDQ Y14, Y12, Y4
	VPUNPCKHQDQ Y14, Y12, Y5
	VPUNPCKLQDQ Y15, Y13, Y6
	VPUNPCKHQDQ Y15, Y13, Y7

	VPERM2I128 $0x20, Y4, Y0, Y8
	VPERM2I128 $0x20, Y5, Y1, Y9
	VPERM2I128 $0x20, Y6, Y2, Y10
	VPERM2I128 $0x20, Y7, Y3, Y11
	VPERM2I128 $0x31, Y4, Y0, Y12
	VPERM2I128 $0x31, Y5, Y1, Y13
	VPERM2I128 $0x31, Y6, Y2, Y14
	VPERM2I128 $0x31, Y7, Y3, Y15

	VMOVDQU Y8, 0(DI)
	ADDQ    R9, DI
	VMOVDQU Y9, 0(DI)
	ADDQ    R9, DI
	VMOVDQU Y10, 0(DI)
	ADDQ    R9, DI
	VMOVDQU Y11, 0(DI)
	ADDQ    R9, DI
	VMOVDQU Y12, 0(DI)
	ADDQ    R9, DI
	VMOVDQU Y13, 0(DI)
	ADDQ    R9, DI
	VMOVDQU Y14, 0(DI)
	ADDQ    R9, DI
	VMOVDQU Y15, 0(DI)

	VZEROUPPER
	RET
