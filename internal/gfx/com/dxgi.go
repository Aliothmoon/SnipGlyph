//go:build windows

package com

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modDXGI                = windows.NewLazySystemDLL("dxgi.dll")
	procCreateDXGIFactory2 = modDXGI.NewProc("CreateDXGIFactory2")
	procCreateDXGIFactory1 = modDXGI.NewProc("CreateDXGIFactory1")
)

var (
	IID_IDXGIDevice     = GUID{Data1: 0x54ec77fa, Data2: 0x1377, Data3: 0x44e6, Data4: [8]byte{0x8c, 0x32, 0x88, 0xfd, 0x5f, 0x44, 0xc8, 0x4c}}
	IID_IDXGIDevice3    = GUID{Data1: 0x6007896c, Data2: 0x3244, Data3: 0x4afd, Data4: [8]byte{0xbf, 0x18, 0xa6, 0xd3, 0xbe, 0xda, 0x50, 0x23}}
	IID_IDXGISurface    = GUID{Data1: 0xcafcb56c, Data2: 0x6ac3, Data3: 0x4889, Data4: [8]byte{0xbf, 0x47, 0x9e, 0x23, 0xbb, 0xd2, 0x60, 0xec}}
	IID_IDXGIFactory2   = GUID{Data1: 0x50c83a1c, Data2: 0xe072, Data3: 0x4c48, Data4: [8]byte{0x87, 0xb0, 0x36, 0x30, 0xfa, 0x36, 0xa6, 0xd0}}
	IID_IDXGISwapChain1 = GUID{Data1: 0x790a45f7, Data2: 0x0d42, Data3: 0x4876, Data4: [8]byte{0x98, 0x3a, 0x0a, 0x55, 0xcf, 0xe6, 0xf4, 0xaa}}
)

const (
	DXGI_FORMAT_UNKNOWN             uint32 = 0
	DXGI_FORMAT_B8G8R8A8_UNORM      uint32 = 87
	DXGI_USAGE_RENDER_TARGET_OUTPUT uint32 = 1 << (1 + 4) // 0x20

	DXGI_SCALING_STRETCH              uint32 = 0
	DXGI_SCALING_NONE                 uint32 = 1
	DXGI_SCALING_ASPECT_RATIO_STRETCH uint32 = 2

	DXGI_SWAP_EFFECT_FLIP_SEQUENTIAL uint32 = 3
	DXGI_SWAP_EFFECT_FLIP_DISCARD    uint32 = 4

	DXGI_ALPHA_MODE_UNSPECIFIED   uint32 = 0
	DXGI_ALPHA_MODE_PREMULTIPLIED uint32 = 1
	DXGI_ALPHA_MODE_STRAIGHT      uint32 = 2
	DXGI_ALPHA_MODE_IGNORE        uint32 = 3

	DXGI_MWA_NO_ALT_ENTER uint32 = 1 << 1
)

type DXGI_SAMPLE_DESC struct {
	Count   uint32
	Quality uint32
}

type DXGI_SWAP_CHAIN_DESC1 struct {
	Width       uint32
	Height      uint32
	Format      uint32
	Stereo      int32
	SampleDesc  DXGI_SAMPLE_DESC
	BufferUsage uint32
	BufferCount uint32
	Scaling     uint32
	SwapEffect  uint32
	AlphaMode   uint32
	Flags       uint32
}

type IDXGIDevice struct{ IUnknown }
type IDXGIDevice3 struct{ IDXGIDevice }

// Trim calls IDXGIDevice3::Trim (vtable slot 17 per Windows SDK dxgi1_3.h) to release
// idle GPU staging/driver buffers when floating windows hide.
func (d *IDXGIDevice) Trim() {
	if d == nil {
		return
	}
	var dev3 *IDXGIDevice3
	if hr := d.QueryInterface(&IID_IDXGIDevice3, unsafe.Pointer(&dev3)); !hr.Failed() && dev3 != nil {
		Call(unsafe.Pointer(dev3), 17)
		Release(&dev3)
	}
}

type IDXGISurface struct{ IUnknown }
type IDXGIFactory2 struct{ IUnknown }
type IDXGISwapChain1 struct{ IUnknown }

func CreateDXGIFactory2() (*IDXGIFactory2, error) {
	var factory *IDXGIFactory2
	if err := procCreateDXGIFactory2.Find(); err == nil {
		r1, _, _ := procCreateDXGIFactory2.Call(
			0,
			uintptr(unsafe.Pointer(&IID_IDXGIFactory2)),
			uintptr(unsafe.Pointer(&factory)),
		)
		if hr := HRESULT(r1); !hr.Failed() && factory != nil {
			return factory, nil
		}
	}
	r1, _, _ := procCreateDXGIFactory1.Call(
		uintptr(unsafe.Pointer(&IID_IDXGIFactory2)),
		uintptr(unsafe.Pointer(&factory)),
	)
	hr := HRESULT(r1)
	if hr.Failed() {
		return nil, hr.Err("CreateDXGIFactory1(IDXGIFactory2)")
	}
	return factory, nil
}

// CreateSwapChainForComposition creates a premultiplied-alpha DXGI swap chain
// suitable for DirectComposition visual attachment and Windows 11 Mica.
func (f *IDXGIFactory2) CreateSwapChainForComposition(device *IDXGIDevice, desc *DXGI_SWAP_CHAIN_DESC1) (*IDXGISwapChain1, error) {
	var sc *IDXGISwapChain1
	// IDXGIFactory2 slot 24: CreateSwapChainForComposition
	hr := CallHR(unsafe.Pointer(f), 24,
		uintptr(unsafe.Pointer(device)),
		uintptr(unsafe.Pointer(desc)),
		0, // pRestrictToOutput
		uintptr(unsafe.Pointer(&sc)),
	)
	if hr.Failed() {
		return nil, hr.Err("CreateSwapChainForComposition")
	}
	return sc, nil
}

// Present presents the swap chain backbuffer.
func (sc *IDXGISwapChain1) Present(syncInterval, flags uint32) HRESULT {
	// IDXGISwapChain slot 8: Present
	return CallHR(unsafe.Pointer(sc), 8, uintptr(syncInterval), uintptr(flags))
}

// GetBuffer retrieves buffer index 0 as an IDXGISurface.
func (sc *IDXGISwapChain1) GetBuffer(index uint32) (*IDXGISurface, error) {
	var surf *IDXGISurface
	// IDXGISwapChain slot 9: GetBuffer
	hr := CallHR(unsafe.Pointer(sc), 9,
		uintptr(index),
		uintptr(unsafe.Pointer(&IID_IDXGISurface)),
		uintptr(unsafe.Pointer(&surf)),
	)
	if hr.Failed() {
		return nil, hr.Err("IDXGISwapChain1.GetBuffer")
	}
	return surf, nil
}

// ResizeBuffers resizes the swap chain backing buffers.
func (sc *IDXGISwapChain1) ResizeBuffers(bufferCount, width, height, format, flags uint32) HRESULT {
	// IDXGISwapChain slot 13: ResizeBuffers
	return CallHR(unsafe.Pointer(sc), 13,
		uintptr(bufferCount),
		uintptr(width),
		uintptr(height),
		uintptr(format),
		uintptr(flags),
	)
}
