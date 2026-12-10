//go:build windows

// Package com provides zero-CGo Windows COM bindings for Direct3D 11, DXGI,
// DirectComposition, Direct2D, and DirectWrite.
package com

import (
	"fmt"
	"math"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// GUID is a standard COM 128-bit interface identifier.
type GUID = windows.GUID

// HRESULT represents a Windows COM result code.
type HRESULT int32

const (
	S_OK                      HRESULT = 0
	S_FALSE                   HRESULT = 1
	E_NOINTERFACE             HRESULT = -2147467262 // 0x80004002
	DXGI_ERROR_DEVICE_REMOVED HRESULT = -2005270523 // 0x887A0005
	DXGI_ERROR_DEVICE_RESET   HRESULT = -2005270521 // 0x887A0007
	D2DERR_RECREATE_TARGET    HRESULT = -2003238890 // 0x8899000C
)

func (hr HRESULT) Failed() bool { return hr < 0 }

func (hr HRESULT) Error() string {
	return fmt.Sprintf("HRESULT(0x%08X)", uint32(hr))
}

func (hr HRESULT) Err(op string) error {
	if hr >= 0 {
		return nil
	}
	return fmt.Errorf("%s: %s", op, hr.Error())
}

// IsDeviceLost reports whether hr indicates the GPU device or render target
// must be recreated.
func IsDeviceLost(hr HRESULT) bool {
	return hr == DXGI_ERROR_DEVICE_REMOVED || hr == DXGI_ERROR_DEVICE_RESET || hr == D2DERR_RECREATE_TARGET
}

type callFrame struct {
	fn   uintptr
	args [12]uintptr
}

var trampoline = comTrampolineAddr()

// comTrampolineAddr is implemented in call_amd64.s.
func comTrampolineAddr() uintptr

// vtblSlot returns the function pointer at slot idx in obj's COM vtable.
func vtblSlot(obj unsafe.Pointer, idx uintptr) uintptr {
	vtbl := *(**uintptr)(obj)
	return *(*uintptr)(unsafe.Add(unsafe.Pointer(vtbl), idx*unsafe.Sizeof(uintptr(0))))
}

// Call invokes COM vtable method at slot idx on obj with up to 11 extra arguments.
// Float arguments encoded via F32/F64 work in any slot.
//
// Marked //go:uintptrescapes (matching syscall.Proc.Call) so pointer arguments
// converted via uintptr(unsafe.Pointer(&x)) escape to the non-moving Go heap
// and remain valid even if the COM callee synchronously calls back into Go
// (e.g. WndProc, STA message pump, or a Go-implemented COM method) and grows
// the goroutine stack.
//
//go:uintptrescapes
func Call(obj unsafe.Pointer, idx uintptr, args ...uintptr) uintptr {
	var f callFrame
	f.fn = vtblSlot(obj, idx)
	f.args[0] = uintptr(obj)
	copy(f.args[1:], args)
	r1, _, _ := syscall.SyscallN(trampoline, uintptr(unsafe.Pointer(&f)))
	runtime.KeepAlive(&f)
	return r1
}

// CallFloat invokes COM vtable method at slot idx on obj and returns the raw
// XMM0 bits alongside the integer return register.
//
//go:uintptrescapes
func CallFloat(obj unsafe.Pointer, idx uintptr, args ...uintptr) (uintptr, uint64) {
	var f callFrame
	f.fn = vtblSlot(obj, idx)
	f.args[0] = uintptr(obj)
	copy(f.args[1:], args)
	r1, r2, _ := syscall.SyscallN(trampoline, uintptr(unsafe.Pointer(&f)))
	runtime.KeepAlive(&f)
	return r1, uint64(r2)
}

// CallHR invokes a COM method returning HRESULT.
//
//go:uintptrescapes
func CallHR(obj unsafe.Pointer, idx uintptr, args ...uintptr) HRESULT {
	return HRESULT(Call(obj, idx, args...))
}

// callNoCallback / callNoCallbackHR / callNoCallbackFloat are package-internal
// fast paths strictly for non-reentrant pure-C++ Direct2D / DirectWrite GPU
// command-buffer and text-measurement leaf calls that can never invoke Go
// callbacks or pump Windows messages. Callers passing Go pointers must call
// runtime.KeepAlive on them after the call returns.
//
// They are //go:nosplit (like syscall.SyscallN): their pointer arguments may point to
// the caller's stack, and a stack growth in their prologue would move it after the
// caller converted the pointers, so the callee would read and write the old copy.
//
//go:nosplit
func callNoCallback(obj unsafe.Pointer, idx uintptr, args ...uintptr) uintptr {
	var f callFrame
	f.fn = vtblSlot(obj, idx)
	f.args[0] = uintptr(obj)
	copy(f.args[1:], args)
	r1, _, _ := syscall.SyscallN(trampoline, uintptr(unsafe.Pointer(&f)))
	runtime.KeepAlive(&f)
	return r1
}

//go:nosplit
func callNoCallbackHR(obj unsafe.Pointer, idx uintptr, args ...uintptr) HRESULT {
	return HRESULT(callNoCallback(obj, idx, args...))
}

//go:nosplit
func callNoCallbackFloat(obj unsafe.Pointer, idx uintptr, args ...uintptr) (uintptr, uint64) {
	var f callFrame
	f.fn = vtblSlot(obj, idx)
	f.args[0] = uintptr(obj)
	copy(f.args[1:], args)
	r1, r2, _ := syscall.SyscallN(trampoline, uintptr(unsafe.Pointer(&f)))
	runtime.KeepAlive(&f)
	return r1, uint64(r2)
}

// F32 encodes a float32 argument for Call.
func F32(v float32) uintptr { return uintptr(math.Float32bits(v)) }

// F64 encodes a float64 argument for Call.
func F64(v float64) uintptr { return uintptr(math.Float64bits(v)) }

// Pack2F32 packs two float32 values (e.g. D2D1_POINT_2F, D2D1_SIZE_F) into one
// 64-bit Win64 register argument.
func Pack2F32(a, b float32) uintptr {
	return uintptr(math.Float32bits(a)) | (uintptr(math.Float32bits(b)) << 32)
}

// Pack2U32 packs two uint32 values (e.g. D2D1_SIZE_U, DWRITE_TEXT_RANGE) into
// one 64-bit Win64 register argument.
func Pack2U32(a, b uint32) uintptr {
	return uintptr(a) | (uintptr(b) << 32)
}

// IUnknown is the base COM interface.
type IUnknown struct {
	vtbl *uintptr
}

func (u *IUnknown) QueryInterface(iid *GUID, out unsafe.Pointer) HRESULT {
	return CallHR(unsafe.Pointer(u), 0, uintptr(unsafe.Pointer(iid)), uintptr(out))
}

func (u *IUnknown) Release() uint32 {
	if u == nil {
		return 0
	}
	return uint32(Call(unsafe.Pointer(u), 2))
}

// Release safely releases any COM interface pointer (no-op if nil).
func Release[T any](p **T) {
	if p == nil || *p == nil {
		return
	}
	((*IUnknown)(unsafe.Pointer(*p))).Release()
	*p = nil
}

// BoolToU32 converts a Go bool to a Win32 BOOL (0 or 1).
func BoolToU32(b bool) uintptr {
	if b {
		return 1
	}
	return 0
}

// UTF16Ptr converts s to a NUL-terminated UTF-16 slice and pointer.
func UTF16Ptr(s string) (*uint16, []uint16) {
	u, err := windows.UTF16FromString(s)
	if err != nil {
		u = []uint16{0}
	}
	return &u[0], u
}

// ToUnsafePointer converts any COM pointer to unsafe.Pointer cleanly.
func ToUnsafePointer[T any](p *T) unsafe.Pointer {
	return unsafe.Pointer(p)
}
