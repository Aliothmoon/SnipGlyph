//go:build windows

package com

import (
	"math"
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

	DWRITE_FONT_WEIGHT_THIN       uint32 = 100
	DWRITE_FONT_WEIGHT_LIGHT      uint32 = 300
	DWRITE_FONT_WEIGHT_REGULAR    uint32 = 400
	DWRITE_FONT_WEIGHT_MEDIUM     uint32 = 500
	DWRITE_FONT_WEIGHT_SEMI_BOLD  uint32 = 600
	DWRITE_FONT_WEIGHT_BOLD       uint32 = 700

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

	DWRITE_WORD_WRAPPING_WRAP             uint32 = 0
	DWRITE_WORD_WRAPPING_NO_WRAP          uint32 = 1
	DWRITE_WORD_WRAPPING_EMERGENCY_BREAK  uint32 = 2
	DWRITE_WORD_WRAPPING_WHOLE_WORD       uint32 = 3
	DWRITE_WORD_WRAPPING_CHARACTER        uint32 = 4

	DWRITE_TRIMMING_GRANULARITY_NONE      uint32 = 0
	DWRITE_TRIMMING_GRANULARITY_CHARACTER uint32 = 1
	DWRITE_TRIMMING_GRANULARITY_WORD      uint32 = 2

	DWRITE_LINE_SPACING_METHOD_DEFAULT      uint32 = 0
	DWRITE_LINE_SPACING_METHOD_UNIFORM      uint32 = 1
	DWRITE_LINE_SPACING_METHOD_PROPORTIONAL uint32 = 2

	DWRITE_PIXEL_GEOMETRY_FLAT uint32 = 0
	DWRITE_PIXEL_GEOMETRY_RGB  uint32 = 1

	DWRITE_RENDERING_MODE_DEFAULT         uint32 = 0
	DWRITE_RENDERING_MODE_NATURAL         uint32 = 4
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
	var strPtr uintptr
	if len(u16) > 0 {
		strPtr = uintptr(unsafe.Pointer(&u16[0]))
	} else {
		var empty uint16
		strPtr = uintptr(unsafe.Pointer(&empty))
	}
	var tl *IDWriteTextLayout
	hr := CallHR(unsafe.Pointer(f), 18,
		strPtr,
		uintptr(len(u16)),
		uintptr(unsafe.Pointer(tf)),
		F32(maxW),
		F32(maxH),
		uintptr(unsafe.Pointer(&tl)),
	)
	if hr.Failed() {
		return nil, hr.Err("CreateTextLayout")
	}
	return tl, nil
}

// CreateEllipsisTrimmingSign creates the standard "..." inline object (slot 20).
func (f *IDWriteFactory) CreateEllipsisTrimmingSign(tf *IDWriteTextFormat) (*IDWriteInlineObject, error) {
	var obj *IDWriteInlineObject
	hr := CallHR(unsafe.Pointer(f), 20, uintptr(unsafe.Pointer(tf)), uintptr(unsafe.Pointer(&obj)))
	if hr.Failed() {
		return nil, hr.Err("CreateEllipsisTrimmingSign")
	}
	return obj, nil
}

// IDWriteRenderingParams methods
func (rp *IDWriteRenderingParams) GetGamma() float32 {
	_, fRet := CallFloat(unsafe.Pointer(rp), 3)
	return math.Float32frombits(uint32(fRet))
}

func (rp *IDWriteRenderingParams) GetEnhancedContrast() float32 {
	_, fRet := CallFloat(unsafe.Pointer(rp), 4)
	return math.Float32frombits(uint32(fRet))
}

// IDWriteTextFormat methods
func (tf *IDWriteTextFormat) SetTextAlignment(align uint32) HRESULT {
	return CallHR(unsafe.Pointer(tf), 3, uintptr(align))
}

func (tf *IDWriteTextFormat) SetParagraphAlignment(align uint32) HRESULT {
	return CallHR(unsafe.Pointer(tf), 4, uintptr(align))
}

func (tf *IDWriteTextFormat) SetWordWrapping(wrap uint32) HRESULT {
	return CallHR(unsafe.Pointer(tf), 5, uintptr(wrap))
}

func (tf *IDWriteTextFormat) SetTrimming(opt *DWRITE_TRIMMING, sign *IDWriteInlineObject) HRESULT {
	return CallHR(unsafe.Pointer(tf), 9, uintptr(unsafe.Pointer(opt)), uintptr(unsafe.Pointer(sign)))
}

func (tf *IDWriteTextFormat) SetLineSpacing(method uint32, lineSpacing, baseline float32) HRESULT {
	return CallHR(unsafe.Pointer(tf), 10, uintptr(method), F32(lineSpacing), F32(baseline))
}

// IDWriteTextLayout methods
func (tl *IDWriteTextLayout) SetMaxWidth(w float32) HRESULT {
	return CallHR(unsafe.Pointer(tl), 28, F32(w))
}

func (tl *IDWriteTextLayout) SetMaxHeight(h float32) HRESULT {
	return CallHR(unsafe.Pointer(tl), 29, F32(h))
}

func (tl *IDWriteTextLayout) SetFontWeight(weight, startPos, length uint32) HRESULT {
	return CallHR(unsafe.Pointer(tl), 32, uintptr(weight), Pack2U32(startPos, length))
}

func (tl *IDWriteTextLayout) SetUnderline(hasUnderline bool, startPos, length uint32) HRESULT {
	return CallHR(unsafe.Pointer(tl), 36, BoolToU32(hasUnderline), Pack2U32(startPos, length))
}

func (tl *IDWriteTextLayout) SetTypography(typo *IDWriteTypography, startPos, length uint32) HRESULT {
	return CallHR(unsafe.Pointer(tl), 40, uintptr(unsafe.Pointer(typo)), Pack2U32(startPos, length))
}

func (tl *IDWriteTextLayout) GetMetrics() (DWRITE_TEXT_METRICS, error) {
	var m DWRITE_TEXT_METRICS
	hr := CallHR(unsafe.Pointer(tl), 60, uintptr(unsafe.Pointer(&m)))
	if hr.Failed() {
		return m, hr.Err("IDWriteTextLayout.GetMetrics")
	}
	return m, nil
}

func (tl *IDWriteTextLayout) GetLineMetrics() ([]DWRITE_LINE_METRICS, error) {
	var count uint32
	hr := CallHR(unsafe.Pointer(tl), 59, 0, 0, uintptr(unsafe.Pointer(&count)))
	if count == 0 {
		if hr.Failed() {
			return nil, hr.Err("IDWriteTextLayout.GetLineMetrics(count)")
		}
		return nil, nil
	}
	out := make([]DWRITE_LINE_METRICS, count)
	hr = CallHR(unsafe.Pointer(tl), 59, uintptr(unsafe.Pointer(&out[0])), uintptr(count), uintptr(unsafe.Pointer(&count)))
	if hr.Failed() {
		return nil, hr.Err("IDWriteTextLayout.GetLineMetrics")
	}
	return out[:count], nil
}

func (tl *IDWriteTextLayout) HitTestPoint(x, y float32) (trailing, inside bool, m DWRITE_HIT_TEST_METRICS, err error) {
	var tr, in int32
	hr := CallHR(unsafe.Pointer(tl), 64,
		F32(x),
		F32(y),
		uintptr(unsafe.Pointer(&tr)),
		uintptr(unsafe.Pointer(&in)),
		uintptr(unsafe.Pointer(&m)),
	)
	if hr.Failed() {
		return false, false, m, hr.Err("HitTestPoint")
	}
	return tr != 0, in != 0, m, nil
}

func (tl *IDWriteTextLayout) HitTestTextPosition(pos uint32, trailing bool) (x, y float32, m DWRITE_HIT_TEST_METRICS, err error) {
	hr := CallHR(unsafe.Pointer(tl), 65,
		uintptr(pos),
		BoolToU32(trailing),
		uintptr(unsafe.Pointer(&x)),
		uintptr(unsafe.Pointer(&y)),
		uintptr(unsafe.Pointer(&m)),
	)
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
	CallHR(unsafe.Pointer(tl), 66,
		uintptr(pos),
		uintptr(length),
		F32(originX),
		F32(originY),
		0,
		0,
		uintptr(unsafe.Pointer(&count)),
	)
	if count == 0 {
		return nil, nil
	}
	out := make([]DWRITE_HIT_TEST_METRICS, count)
	hr := CallHR(unsafe.Pointer(tl), 66,
		uintptr(pos),
		uintptr(length),
		F32(originX),
		F32(originY),
		uintptr(unsafe.Pointer(&out[0])),
		uintptr(count),
		uintptr(unsafe.Pointer(&count)),
	)
	if hr.Failed() {
		return nil, hr.Err("HitTestTextRange")
	}
	return out[:count], nil
}

// IDWriteTypography slot 3: AddFontFeature(DWRITE_FONT_FEATURE{nameTag, parameter})
func (t *IDWriteTypography) AddFontFeature(tag, param uint32) HRESULT {
	return CallHR(unsafe.Pointer(t), 3, Pack2U32(tag, param))
}
