//go:build windows

package com

import (
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modDComp                         = windows.NewLazySystemDLL("dcomp.dll")
	procDCompositionCreateDevice     = modDComp.NewProc("DCompositionCreateDevice")
	procDCompositionWaitForCompClock = modDComp.NewProc("DCompositionWaitForCompositorClock")
)

var (
	IID_IDCompositionDevice = GUID{Data1: 0xC37EA93A, Data2: 0xE7AA, Data3: 0x450D, Data4: [8]byte{0xB1, 0x6F, 0x97, 0x46, 0xCB, 0x04, 0x07, 0xF3}}
	IID_IDCompositionTarget = GUID{Data1: 0xeacdd04c, Data2: 0x117e, Data3: 0x4e17, Data4: [8]byte{0x88, 0xf4, 0xd1, 0xb1, 0x2b, 0x0e, 0x3d, 0x89}}
	IID_IDCompositionVisual = GUID{Data1: 0x4d93059d, Data2: 0x097b, Data3: 0x4651, Data4: [8]byte{0x9a, 0x60, 0xf0, 0xf2, 0x51, 0x16, 0xe2, 0xf3}}
)

type IDCompositionDevice struct{ IUnknown }
type IDCompositionTarget struct{ IUnknown }
type IDCompositionVisual struct{ IUnknown }

func DCompositionCreateDevice(dxgiDevice *IDXGIDevice) (*IDCompositionDevice, error) {
	if err := procDCompositionCreateDevice.Find(); err != nil {
		return nil, err
	}
	var dev *IDCompositionDevice
	r1, _, _ := procDCompositionCreateDevice.Call(
		uintptr(unsafe.Pointer(dxgiDevice)),
		uintptr(unsafe.Pointer(&IID_IDCompositionDevice)),
		uintptr(unsafe.Pointer(&dev)),
	)
	hr := HRESULT(r1)
	if hr.Failed() {
		return nil, hr.Err("DCompositionCreateDevice")
	}
	return dev, nil
}

// Commit commits all pending DirectComposition visual tree updates atomically.
func (d *IDCompositionDevice) Commit() HRESULT {
	// IUnknown(3) + 0 = slot 3
	return CallHR(unsafe.Pointer(d), 3)
}

// CreateTargetForHwnd binds a composition target to hwnd.
func (d *IDCompositionDevice) CreateTargetForHwnd(hwnd uintptr, topMost bool) (*IDCompositionTarget, error) {
	var target *IDCompositionTarget
	// IUnknown(3) + 3 = slot 6
	hr := CallHR(unsafe.Pointer(d), 6,
		hwnd,
		BoolToU32(topMost),
		uintptr(unsafe.Pointer(&target)),
	)
	if hr.Failed() {
		return nil, hr.Err("IDCompositionDevice.CreateTargetForHwnd")
	}
	return target, nil
}

// CreateVisual allocates a new DirectComposition visual node.
func (d *IDCompositionDevice) CreateVisual() (*IDCompositionVisual, error) {
	var visual *IDCompositionVisual
	// IUnknown(3) + 4 = slot 7
	hr := CallHR(unsafe.Pointer(d), 7, uintptr(unsafe.Pointer(&visual)))
	if hr.Failed() {
		return nil, hr.Err("IDCompositionDevice.CreateVisual")
	}
	return visual, nil
}

// SetRoot attaches the root visual to the HWND target.
func (t *IDCompositionTarget) SetRoot(visual *IDCompositionVisual) HRESULT {
	// IUnknown(3) + 0 = slot 3
	return CallHR(unsafe.Pointer(t), 3, uintptr(unsafe.Pointer(visual)))
}

// SetContent binds a DXGI swap chain (or surface) to the visual.
func (v *IDCompositionVisual) SetContent(content unsafe.Pointer) HRESULT {
	// IUnknown(3) + 12 = slot 15
	return CallHR(unsafe.Pointer(v), 15, uintptr(content))
}

// HasCompositorClock reports whether Windows 11 DCompositionWaitForCompositorClock is available.
func HasCompositorClock() bool {
	return procDCompositionWaitForCompClock.Find() == nil
}

// WaitForCompositorClock waits for the next Windows 11 compositor clock tick
// or one of the optional wake handles (up to timeoutMs milliseconds).
// Returns WAIT_OBJECT_0 + count on compositor clock tick, or index of signaled handle.
func WaitForCompositorClock(handles []windows.Handle, timeoutMs uint32) uint32 {
	var ptr unsafe.Pointer
	if len(handles) > 0 {
		ptr = unsafe.Pointer(&handles[0])
	}
	r1, _, _ := procDCompositionWaitForCompClock.Call(
		uintptr(len(handles)),
		uintptr(ptr),
		uintptr(timeoutMs),
	)
	runtime.KeepAlive(handles)
	return uint32(r1)
}
