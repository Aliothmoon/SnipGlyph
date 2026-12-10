//go:build windows && amd64

#include "textflag.h"

// comTrampoline invokes a Win64 COM vtable function on the OS stack (entered
// via syscall.SyscallN). CX holds *callFrame:
//   0(CX)  = fn (COM method pointer)
//   8(CX)  = args[0] (this)
//   16(CX) = args[1]
//   ...
//   96(CX) = args[11]
//
// Register slots 0..3 are loaded into both integer registers (CX, DX, R8, R9)
// and float registers (X0..X3) so Win64 COM methods accepting float32/float64
// arguments work with CGO_ENABLED=0.
//
// IMPORTANT: callFrame is read strictly BEFORE CALL R10 and never touched after
// CALL R10 returns, so a synchronous Go callback that grows and relocates the
// calling goroutine's stack can never invalidate a pointer held by this frame.
// Integer returns stay in AX (r1) and float returns stay in X0 (captured as r2
// by Go's runtime asmstdcall).
TEXT comTrampoline<>(SB), NOSPLIT|NOFRAME, $0
	SUBQ $104, SP
	MOVQ 0(CX), R10
	MOVQ CX, R11

	// Copy stack arguments args[4..11] -> 32(SP)..88(SP).
	MOVQ 40(R11), AX
	MOVQ AX, 32(SP)
	MOVQ 48(R11), AX
	MOVQ AX, 40(SP)
	MOVQ 56(R11), AX
	MOVQ AX, 48(SP)
	MOVQ 64(R11), AX
	MOVQ AX, 56(SP)
	MOVQ 72(R11), AX
	MOVQ AX, 64(SP)
	MOVQ 80(R11), AX
	MOVQ AX, 72(SP)
	MOVQ 88(R11), AX
	MOVQ AX, 80(SP)
	MOVQ 96(R11), AX
	MOVQ AX, 88(SP)

	// Load register arguments args[0..3] into both GP and XMM registers.
	MOVQ 8(R11), CX
	MOVQ 16(R11), DX
	MOVQ 24(R11), R8
	MOVQ 32(R11), R9
	MOVQ CX, X0
	MOVQ DX, X1
	MOVQ R8, X2
	MOVQ R9, X3

	CALL R10

	ADDQ $104, SP
	RET

// comDirectTrampoline invokes a Win64 COM vtable function directly from
// syscall.SyscallN(directTrampoline, fn, this, a1, ..., a11) without any
// Go callFrame wrapper. Entry Win64 ABI registers/stack:
//   CX      = fn (COM method pointer)
//   DX      = args[0] (this)
//   R8      = args[1]
//   R9      = args[2]
//   40(SP)  = args[3]
//   48(SP)  = args[4] .. 104(SP) = args[11]
// Shifts arguments left by 1 slot and mirrors args[0..3] into X0..X3.
TEXT comDirectTrampoline<>(SB), NOSPLIT|NOFRAME, $0
	SUBQ $104, SP
	MOVQ CX, R10

	// Shift caller stack arguments args[4..11] (152(SP)..208(SP)) -> 32(SP)..88(SP).
	MOVQ 152(SP), AX
	MOVQ AX, 32(SP)
	MOVQ 160(SP), AX
	MOVQ AX, 40(SP)
	MOVQ 168(SP), AX
	MOVQ AX, 48(SP)
	MOVQ 176(SP), AX
	MOVQ AX, 56(SP)
	MOVQ 184(SP), AX
	MOVQ AX, 64(SP)
	MOVQ 192(SP), AX
	MOVQ AX, 72(SP)
	MOVQ 200(SP), AX
	MOVQ AX, 80(SP)
	MOVQ 208(SP), AX
	MOVQ AX, 88(SP)

	// Shift args[0..3] into both GP and XMM registers.
	MOVQ DX, CX
	MOVQ R8, DX
	MOVQ R9, R8
	MOVQ 144(SP), R9
	MOVQ CX, X0
	MOVQ DX, X1
	MOVQ R8, X2
	MOVQ R9, X3

	CALL R10

	ADDQ $104, SP
	RET

// func comTrampolineAddr() uintptr
TEXT ·comTrampolineAddr(SB), NOSPLIT, $0-8
	LEAQ comTrampoline<>(SB), AX
	MOVQ AX, ret+0(FP)
	RET

// func comDirectTrampolineAddr() uintptr
TEXT ·comDirectTrampolineAddr(SB), NOSPLIT, $0-8
	LEAQ comDirectTrampoline<>(SB), AX
	MOVQ AX, ret+0(FP)
	RET
