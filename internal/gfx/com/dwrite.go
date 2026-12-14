//go:build windows

package com

import (
	"math"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modDWrite               = windows.NewLazySystemDLL("dwrite.dll")
	procDWriteCreateFactory = modDWrite.NewProc("DWriteCreateFactory")
)

var (
	IID_IDWriteFactory = GUID{Data1: 0xb859ee5a, Data2: 0xd838, Data3: 0x4b5b, Data4: [8]byte{0xa2, 0xe8, 0x1a, 0xdc, 0x7d, 0x93, 0xdb, 0x48}}
)

const (
	DWRITE_FACTORY_TYPE_SHARED   uint32 = 0
	DWRITE_FACTORY_TYPE_ISOLATED uint32 = 1

	DWRITE_FONT_WEIGHT_THIN      uint32 = 100
	DWRITE_FONT_WEIGHT_LIGHT     uint32 = 300
	DWRITE_FONT_WEIGHT_REGULAR   uint32 = 400
	DWRITE_FONT_WEIGHT_MEDIUM    uint32 = 500
	DWRITE_FONT_WEIGHT_SEMI_BOLD uint32 = 600
	DWRITE_FONT_WEIGHT_BOLD      uint32 = 700

	DWRITE_FONT_STYLE_NORMAL  uint32 = 0
	DWRITE_FONT_STYLE_OBLIQUE uint32 = 1
	DWRITE_FONT_STYLE_ITALIC  uint32 = 2

	DWRITE_FONT_STRETCH_NORMAL uint32 = 5

	DWRITE_TEXT_ALIGNMENT_LEADING   uint32 = 0
	DWRITE_TEXT_ALIGNMENT_TRAILING  uint32 = 1
	DWRITE_TEXT_ALIGNMENT_CENTER    uint32 = 2
	DWRITE_TEXT_ALIGNMENT_JUSTIFIED uint32 = 3

	DWRITE_PARAGRAPH_ALIGNMENT_NEAR   uint32 = 0
	DWRITE_PARAGRAPH_ALIGNMENT_FAR    uint32 = 1
	DWRITE_PARAGRAPH_ALIGNMENT_CENTER uint32 = 2

	DWRITE_READING_DIRECTION_LEFT_TO_RIGHT uint32 = 0
	DWRITE_READING_DIRECTION_RIGHT_TO_LEFT uint32 = 1
	DWRITE_READING_DIRECTION_TOP_TO_BOTTOM uint32 = 2
	DWRITE_READING_DIRECTION_BOTTOM_TO_TOP uint32 = 3

	DWRITE_WORD_WRAPPING_WRAP            uint32 = 0
	DWRITE_WORD_WRAPPING_NO_WRAP         uint32 = 1
	DWRITE_WORD_WRAPPING_EMERGENCY_BREAK uint32 = 2
	DWRITE_WORD_WRAPPING_WHOLE_WORD      uint32 = 3
	DWRITE_WORD_WRAPPING_CHARACTER       uint32 = 4

	DWRITE_TRIMMING_GRANULARITY_NONE      uint32 = 0
	DWRITE_TRIMMING_GRANULARITY_CHARACTER uint32 = 1
	DWRITE_TRIMMING_GRANULARITY_WORD      uint32 = 2

	DWRITE_LINE_SPACING_METHOD_DEFAULT      uint32 = 0
	DWRITE_LINE_SPACING_METHOD_UNIFORM      uint32 = 1
	DWRITE_LINE_SPACING_METHOD_PROPORTIONAL uint32 = 2

	DWRITE_PIXEL_GEOMETRY_FLAT uint32 = 0
	DWRITE_PIXEL_GEOMETRY_RGB  uint32 = 1

	DWRITE_RENDERING_MODE_DEFAULT           uint32 = 0
	DWRITE_RENDERING_MODE_NATURAL           uint32 = 4
	DWRITE_RENDERING_MODE_NATURAL_SYMMETRIC uint32 = 5

	// OpenType tag 'tnum' (tabular figures) in little-endian: 't' | 'n'<<8 | 'u'<<16 | 'm'<<24
	DWRITE_FONT_FEATURE_TAG_TABULAR_FIGURES uint32 = 't' | ('n' << 8) | ('u' << 16) | ('m' << 24)
)

type DWRITE_TRIMMING struct {
	Granularity    uint32
	Delimiter      uint32
	DelimiterCount uint32
}

type DWRITE_TEXT_METRICS struct {
	Left                             float32
	Top                              float32
	Width                            float32
	WidthIncludingTrailingWhitespace float32
	Height                           float32
	LayoutWidth                      float32
	LayoutHeight                     float32
	MaxBidiReorderingDepth           uint32
	LineCount                        uint32
}

type DWRITE_HIT_TEST_METRICS struct {
	TextPosition uint32
	Length       uint32
	Left         float32
	Top          float32
	Width        float32
	Height       float32
	BidiLevel    uint32
	IsText       int32
	IsTrimmed    int32
}

type DWRITE_LINE_METRICS struct {
	Length                   uint32
	TrailingWhitespaceLength uint32
	NewlineLength            uint32
	Height                   float32
	Baseline                 float32
	IsTrimmed                int32
}

type IDWriteFactory struct{ IUnknown }
type IDWriteTextFormat struct{ IUnknown }
type IDWriteTextLayout struct{ IDWriteTextFormat }
type IDWriteInlineObject struct{ IUnknown }
type IDWriteTypography struct{ IUnknown }
type IDWriteRenderingParams struct{ IUnknown }

func DWriteCreateFactory(factoryType uint32) (*IDWriteFactory, error) {
	var factory *IDWriteFactory
	r1, _, _ := procDWriteCreateFactory.Call(
		uintptr(factoryType),
		uintptr(unsafe.Pointer(&IID_IDWriteFactory)),
		uintptr(unsafe.Pointer(&factory)),
	)
	hr := HRESULT(r1)
	if hr.Failed() {
		return nil, hr.Err("DWriteCreateFactory")
	}
	return factory, nil
}

// CreateRenderingParams creates default rendering params for the primary monitor.
func (f *IDWriteFactory) CreateRenderingParams() (*IDWriteRenderingParams, error) {
	var rp *IDWriteRenderingParams
	hr := CallHR(unsafe.Pointer(f), 10, uintptr(unsafe.Pointer(&rp)))
	if hr.Failed() {
		return nil, hr.Err("CreateRenderingParams")
	}
	return rp, nil
}

// CreateCustomRenderingParams creates grayscale/contrast-tuned rendering params
// ideal for sharp DirectWrite glyphs over translucent Mica surfaces.
func (f *IDWriteFactory) CreateCustomRenderingParams(gamma, enhancedContrast, clearTypeLevel float32, pixelGeom, renderingMode uint32) (*IDWriteRenderingParams, error) {
	var rp *IDWriteRenderingParams
	hr := CallHR(unsafe.Pointer(f), 12,
		F32(gamma),
		F32(enhancedContrast),
		F32(clearTypeLevel),
		uintptr(pixelGeom),
		uintptr(renderingMode),
		uintptr(unsafe.Pointer(&rp)),
	)
	if hr.Failed() {
		return nil, hr.Err("CreateCustomRenderingParams")
	}
	return rp, nil
}

// CreateTextFormat creates an IDWriteTextFormat (slot 15).
func (f *IDWriteFactory) CreateTextFormat(family string, weight, style, stretch uint32, sizeDIP float32, locale string) (*IDWriteTextFormat, error) {
	famPtr, famBuf := UTF16Ptr(family)
	locPtr, locBuf := UTF16Ptr(locale)
	var tf *IDWriteTextFormat
	hr := CallHR(unsafe.Pointer(f), 15,
		uintptr(unsafe.Pointer(famPtr)),
		0, // system font collection
		uintptr(weight),
		uintptr(style),
		uintptr(stretch),
		F32(sizeDIP),
		uintptr(unsafe.Pointer(locPtr)),
		uintptr(unsafe.Pointer(&tf)),
	)
	_, _ = famBuf, locBuf
	if hr.Failed() {
		return nil, hr.Err("CreateTextFormat")
	}
	return tf, nil
}

// CreateTypography creates an IDWriteTypography (slot 16).
func (f *IDWriteFactory) CreateTypography() (*IDWriteTypography, error) {
	var typo *IDWriteTypography
	hr := CallHR(unsafe.Pointer(f), 16, uintptr(unsafe.Pointer(&typo)))
	if hr.Failed() {
		return nil, hr.Err("CreateTypography")
	}
	return typo, nil
}

// CreateTextLayout creates an IDWriteTextLayout from a UTF-16 slice (slot 18).
func (f *IDWriteFactory) CreateTextLayoutUTF16(u16 []uint16, tf *IDWriteTextFormat, maxW, maxH float32) (*IDWriteTextLayout, error) {
	var empty uint16
	strPtr := unsafe.Pointer(&empty)
	if len(u16) > 0 {
		strPtr = unsafe.Pointer(&u16[0])
	}
	var tl *IDWriteTextLayout
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(f), 18), uintptr(unsafe.Pointer(f)), uintptr(strPtr),
		uintptr(len(u16)),
		uintptr(unsafe.Pointer(tf)),
		F32(maxW),
		F32(maxH),
		uintptr(unsafe.Pointer(&tl)))
	hr := HRESULT(r1)
	runtime.KeepAlive(u16)
	runtime.KeepAlive(&empty)
	runtime.KeepAlive(&tl)
	if hr.Failed() {
		return nil, hr.Err("CreateTextLayout")
	}
	return tl, nil
}

// CreateEllipsisTrimmingSign creates the standard "..." inline object (slot 20).
func (f *IDWriteFactory) CreateEllipsisTrimmingSign(tf *IDWriteTextFormat) (*IDWriteInlineObject, error) {
	var obj *IDWriteInlineObject
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(f), 20), uintptr(unsafe.Pointer(f)), uintptr(unsafe.Pointer(tf)), uintptr(unsafe.Pointer(&obj)))
	hr := HRESULT(r1)
	runtime.KeepAlive(&obj)
	if hr.Failed() {
		return nil, hr.Err("CreateEllipsisTrimmingSign")
	}
	return obj, nil
}

// IDWriteRenderingParams methods
func (rp *IDWriteRenderingParams) GetGamma() float32 {
	_, fRet, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(rp), 3), uintptr(unsafe.Pointer(rp)))
	return math.Float32frombits(uint32(fRet))
}

func (rp *IDWriteRenderingParams) GetEnhancedContrast() float32 {
	_, fRet, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(rp), 4), uintptr(unsafe.Pointer(rp)))
	return math.Float32frombits(uint32(fRet))
}

// IDWriteTextFormat methods
func (tf *IDWriteTextFormat) SetTextAlignment(align uint32) HRESULT {
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(tf), 3), uintptr(unsafe.Pointer(tf)), uintptr(align))
	return HRESULT(r1)
}

func (tf *IDWriteTextFormat) SetParagraphAlignment(align uint32) HRESULT {
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(tf), 4), uintptr(unsafe.Pointer(tf)), uintptr(align))
	return HRESULT(r1)
}

func (tf *IDWriteTextFormat) SetWordWrapping(wrap uint32) HRESULT {
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(tf), 5), uintptr(unsafe.Pointer(tf)), uintptr(wrap))
	return HRESULT(r1)
}

func (tf *IDWriteTextFormat) SetReadingDirection(dir uint32) HRESULT {
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(tf), 6), uintptr(unsafe.Pointer(tf)), uintptr(dir))
	return HRESULT(r1)
}

func (tf *IDWriteTextFormat) GetReadingDirection() uint32 {
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(tf), 14), uintptr(unsafe.Pointer(tf)))
	return uint32(r1)
}

func (tf *IDWriteTextFormat) SetTrimming(opt *DWRITE_TRIMMING, sign *IDWriteInlineObject) HRESULT {
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(tf), 9), uintptr(unsafe.Pointer(tf)), uintptr(unsafe.Pointer(opt)), uintptr(unsafe.Pointer(sign)))
	hr := HRESULT(r1)
	runtime.KeepAlive(opt)
	return hr
}

func (tf *IDWriteTextFormat) SetLineSpacing(method uint32, lineSpacing, baseline float32) HRESULT {
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(tf), 10), uintptr(unsafe.Pointer(tf)), uintptr(method), F32(lineSpacing), F32(baseline))
	return HRESULT(r1)
}

// IDWriteTextLayout methods
func (tl *IDWriteTextLayout) SetMaxWidth(w float32) HRESULT {
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(tl), 28), uintptr(unsafe.Pointer(tl)), F32(w))
	return HRESULT(r1)
}

func (tl *IDWriteTextLayout) SetMaxHeight(h float32) HRESULT {
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(tl), 29), uintptr(unsafe.Pointer(tl)), F32(h))
	return HRESULT(r1)
}

func (tl *IDWriteTextLayout) SetFontWeight(weight, startPos, length uint32) HRESULT {
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(tl), 32), uintptr(unsafe.Pointer(tl)), uintptr(weight), Pack2U32(startPos, length))
	return HRESULT(r1)
}

func (tl *IDWriteTextLayout) SetUnderline(hasUnderline bool, startPos, length uint32) HRESULT {
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(tl), 36), uintptr(unsafe.Pointer(tl)), BoolToU32(hasUnderline), Pack2U32(startPos, length))
	return HRESULT(r1)
}

func (tl *IDWriteTextLayout) SetTypography(typo *IDWriteTypography, startPos, length uint32) HRESULT {
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(tl), 40), uintptr(unsafe.Pointer(tl)), uintptr(unsafe.Pointer(typo)), Pack2U32(startPos, length))
	return HRESULT(r1)
}

func (tl *IDWriteTextLayout) GetMetrics() (DWRITE_TEXT_METRICS, error) {
	var m DWRITE_TEXT_METRICS
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(tl), 60), uintptr(unsafe.Pointer(tl)), uintptr(unsafe.Pointer(&m)))
	hr := HRESULT(r1)
	runtime.KeepAlive(&m)
	if hr.Failed() {
		return m, hr.Err("IDWriteTextLayout.GetMetrics")
	}
	return m, nil
}

func (tl *IDWriteTextLayout) HitTestPoint(x, y float32) (trailing, inside bool, m DWRITE_HIT_TEST_METRICS, err error) {
	var tr, in int32
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(tl), 64), uintptr(unsafe.Pointer(tl)), F32(x),
		F32(y),
		uintptr(unsafe.Pointer(&tr)),
		uintptr(unsafe.Pointer(&in)),
		uintptr(unsafe.Pointer(&m)))
	hr := HRESULT(r1)
	runtime.KeepAlive(&tr)
	runtime.KeepAlive(&in)
	runtime.KeepAlive(&m)
	if hr.Failed() {
		return false, false, m, hr.Err("HitTestPoint")
	}
	return tr != 0, in != 0, m, nil
}

func (tl *IDWriteTextLayout) HitTestTextPosition(pos uint32, trailing bool) (x, y float32, m DWRITE_HIT_TEST_METRICS, err error) {
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(tl), 65), uintptr(unsafe.Pointer(tl)), uintptr(pos),
		BoolToU32(trailing),
		uintptr(unsafe.Pointer(&x)),
		uintptr(unsafe.Pointer(&y)),
		uintptr(unsafe.Pointer(&m)))
	hr := HRESULT(r1)
	runtime.KeepAlive(&x)
	runtime.KeepAlive(&y)
	runtime.KeepAlive(&m)
	if hr.Failed() {
		return 0, 0, m, hr.Err("HitTestTextPosition")
	}
	return x, y, m, nil
}

func (tl *IDWriteTextLayout) HitTestTextRange(pos, length uint32, originX, originY float32) ([]DWRITE_HIT_TEST_METRICS, error) {
	if length == 0 {
		return nil, nil
	}
	var count uint32
	_, _, _ = syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(tl), 66), uintptr(unsafe.Pointer(tl)), uintptr(pos),
		uintptr(length),
		F32(originX),
		F32(originY),
		0,
		0,
		uintptr(unsafe.Pointer(&count)))
	runtime.KeepAlive(&count)
	if count == 0 {
		return nil, nil
	}
	out := make([]DWRITE_HIT_TEST_METRICS, count)
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(tl), 66), uintptr(unsafe.Pointer(tl)), uintptr(pos),
		uintptr(length),
		F32(originX),
		F32(originY),
		uintptr(unsafe.Pointer(&out[0])),
		uintptr(count),
		uintptr(unsafe.Pointer(&count)))
	hr := HRESULT(r1)
	runtime.KeepAlive(out)
	runtime.KeepAlive(&count)
	if hr.Failed() {
		return nil, hr.Err("HitTestTextRange")
	}
	return out[:count], nil
}

// IDWriteTypography slot 3: AddFontFeature(DWRITE_FONT_FEATURE{nameTag, parameter})
func (t *IDWriteTypography) AddFontFeature(tag, param uint32) HRESULT {
	r1, _, _ := syscall.SyscallN(directTrampoline, vtblSlot(unsafe.Pointer(t), 3), uintptr(unsafe.Pointer(t)), Pack2U32(tag, param))
	return HRESULT(r1)
}
