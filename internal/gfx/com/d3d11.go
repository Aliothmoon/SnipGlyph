//go:build windows

package com

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modD3D11              = windows.NewLazySystemDLL("d3d11.dll")
	procD3D11CreateDevice = modD3D11.NewProc("D3D11CreateDevice")
)

const (
	D3D_DRIVER_TYPE_HARDWARE = 1
	D3D_DRIVER_TYPE_WARP     = 5

	D3D11_CREATE_DEVICE_SINGLETHREADED = 0x1
	D3D11_CREATE_DEVICE_BGRA_SUPPORT   = 0x20

	D3D11_SDK_VERSION = 7

	D3D_FEATURE_LEVEL_11_1 = 0xb100
	D3D_FEATURE_LEVEL_11_0 = 0xb000
	D3D_FEATURE_LEVEL_10_1 = 0xa100
	D3D_FEATURE_LEVEL_10_0 = 0xa000
	D3D_FEATURE_LEVEL_9_3  = 0x9300
	D3D_FEATURE_LEVEL_9_2  = 0x9200
	D3D_FEATURE_LEVEL_9_1  = 0x9100
)

type ID3D11Device struct{ IUnknown }
type ID3D11DeviceContext struct{ IUnknown }

// CreateD3D11Device creates a BGRA-capable Direct3D 11 device, preferring
// hardware acceleration and falling back to WARP software rendering.
func CreateD3D11Device(preferWARP bool) (*ID3D11Device, *ID3D11DeviceContext, bool, error) {
	levels := [...]uint32{
		D3D_FEATURE_LEVEL_11_1,
		D3D_FEATURE_LEVEL_11_0,
		D3D_FEATURE_LEVEL_10_1,
		D3D_FEATURE_LEVEL_10_0,
		D3D_FEATURE_LEVEL_9_3,
		D3D_FEATURE_LEVEL_9_2,
		D3D_FEATURE_LEVEL_9_1,
	}
	tryCreate := func(driverType uintptr) (*ID3D11Device, *ID3D11DeviceContext, HRESULT) {
		var dev *ID3D11Device
		var ctx *ID3D11DeviceContext
		var actual uint32
		r1, _, _ := procD3D11CreateDevice.Call(
			0, // default adapter
			driverType,
			0,
			D3D11_CREATE_DEVICE_BGRA_SUPPORT,
			uintptr(unsafe.Pointer(&levels[0])),
			uintptr(len(levels)),
			D3D11_SDK_VERSION,
			uintptr(unsafe.Pointer(&dev)),
			uintptr(unsafe.Pointer(&actual)),
			uintptr(unsafe.Pointer(&ctx)),
		)
		return dev, ctx, HRESULT(r1)
	}

	if !preferWARP {
		if dev, ctx, hr := tryCreate(D3D_DRIVER_TYPE_HARDWARE); !hr.Failed() && dev != nil {
			return dev, ctx, false, nil
		}
	}
	dev, ctx, hr := tryCreate(D3D_DRIVER_TYPE_WARP)
	if hr.Failed() || dev == nil {
		return nil, nil, true, fmt.Errorf("D3D11CreateDevice(WARP): %s", hr.Error())
	}
	return dev, ctx, true, nil
}

// QueryDXGIDevice retrieves the underlying IDXGIDevice interface.
func (d *ID3D11Device) QueryDXGIDevice() (*IDXGIDevice, error) {
	var out *IDXGIDevice
	hr := d.QueryInterface(&IID_IDXGIDevice, unsafe.Pointer(&out))
	if hr.Failed() {
		return nil, hr.Err("ID3D11Device.QueryInterface(IDXGIDevice)")
	}
	return out, nil
}

// ClearState unbinds all pipeline state and clears pending references on the immediate context.
func (c *ID3D11DeviceContext) ClearState() {
	if c == nil {
		return
	}
	// IUnknown(3) + ID3D11DeviceChild(4) + 103 = slot 110
	Call(unsafe.Pointer(c), 110)
}

// Flush submits queued commands and forces deferred destruction of released GPU resources.
func (c *ID3D11DeviceContext) Flush() {
	if c == nil {
		return
	}
	// IUnknown(3) + ID3D11DeviceChild(4) + 104 = slot 111
	Call(unsafe.Pointer(c), 111)
}
