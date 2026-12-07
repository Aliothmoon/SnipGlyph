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
