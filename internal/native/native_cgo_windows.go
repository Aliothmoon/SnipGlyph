//go:build windows && cgo

package native

/*
#cgo LDFLAGS: ${SRCDIR}/../../native/snipglyph_native/target/link/libsnipglyph_native.a -lapi-ms-win-core-synch-l1-2-0 -lunwind -lbcrypt -ladvapi32 -lkernel32 -lntdll -luserenv -lws2_32 -ldbghelp
#include <stdint.h>
#include <stddef.h>

extern uint32_t sg_abi_version(void);
extern void sg_free(uint8_t* ptr, size_t len);
extern int32_t sg_last_error(uint8_t** out_ptr, size_t* out_len);

extern int32_t sg_math_is_formula(const uint8_t* text_ptr, size_t text_len);
extern int32_t sg_math_to_svg(
    const uint8_t* latex_ptr, size_t latex_len,
    uint32_t display_mode, uint32_t font_size_px, uint32_t color_rgba,
    uint8_t** out_ptr, size_t* out_len);
extern int32_t sg_math_to_bgra(
    const uint8_t* latex_ptr, size_t latex_len,
    uint32_t display_mode, uint32_t font_size_px, uint32_t dpi_scale_x100, uint32_t color_rgba,
    uint32_t* out_w, uint32_t* out_h,
    uint8_t** out_ptr, size_t* out_len);
extern int32_t sg_math_convert(
    const uint8_t* latex_ptr, size_t latex_len,
    uint32_t target_fmt, uint32_t display_mode,
    uint8_t** out_ptr, size_t* out_len);

extern int32_t sg_markdown_to_html(
    const uint8_t* md_ptr, size_t md_len,
    uint32_t render_math_svg, uint32_t dark_mode,
    uint8_t** out_ptr, size_t* out_len);
extern int32_t sg_html_create(
    const uint8_t* content_ptr, size_t content_len,
    uint32_t is_markdown, uint32_t max_width_px, uint32_t dpi_scale_x100, uint32_t dark_mode,
    uint64_t* out_handle);
extern int32_t sg_html_destroy(uint64_t handle);
extern int32_t sg_html_measure(
    uint64_t handle, uint32_t max_width_px, uint32_t dpi_scale_x100,
    uint32_t* out_w, uint32_t* out_h);
extern int32_t sg_html_render_bgra(
    uint64_t handle, uint32_t width_px, uint32_t height_px, int32_t scroll_y_px,
    uint32_t* out_w, uint32_t* out_h,
    uint8_t** out_ptr, size_t* out_len);
extern int32_t sg_html_pointer(
    uint64_t handle, uint32_t kind, int32_t x_px, int32_t y_px,
    uint32_t buttons, uint32_t mods);
extern int32_t sg_html_hit_text(
    uint64_t handle, int32_t x_px, int32_t y_px, uint32_t* out_hit);
extern int32_t sg_html_select_all(uint64_t handle);
extern int32_t sg_html_set_selection_color(uint64_t handle, uint32_t rgba);
extern int32_t sg_html_select_word(
    uint64_t handle, int32_t x_px, int32_t y_px, uint32_t* out_ok);
extern int32_t sg_html_get_selected_text(
    uint64_t handle, uint8_t** out_ptr, size_t* out_len);
extern int32_t sg_html_get_plain_text(
    uint64_t handle, uint8_t** out_ptr, size_t* out_len);

extern int32_t sg_svg_to_bgra(
    const uint8_t* svg_ptr, size_t svg_len,
    uint32_t target_w, uint32_t target_h, uint32_t scale_x100,
    uint32_t* out_w, uint32_t* out_h,
    uint8_t** out_ptr, size_t* out_len);

extern int32_t sg_barcode_decode_bgra(
    const uint8_t* bgra_ptr, uint32_t width, uint32_t height, uint32_t qr_only,
    uint8_t** out_ptr, size_t* out_len);

extern int32_t sg_encode_webp_bgra(
    const uint8_t* bgra_ptr, uint32_t width, uint32_t height, uint32_t quality,
    const uint8_t* exif_ptr, size_t exif_len,
    uint8_t** out_ptr, size_t* out_len);

extern int32_t sg_gif_begin(
    uint32_t width, uint32_t height, uint32_t repeat_count, uint64_t* out_handle);
extern int32_t sg_gif_add_frame_bgra(
    uint64_t handle, const uint8_t* bgra_ptr, size_t byte_len,
    uint32_t delay_cs);
extern int32_t sg_gif_finish(
    uint64_t handle, uint8_t** out_ptr, size_t* out_len);
extern int32_t sg_gif_abort(uint64_t handle);

extern int32_t sg_img_probe(
    const uint8_t* data_ptr, size_t data_len,
    uint8_t** out_meta_ptr, size_t* out_meta_len,
    uint8_t** out_icc_ptr, size_t* out_icc_len);

extern int32_t sg_img_decode_bgra(
    const uint8_t* data_ptr, size_t data_len,
    uint32_t max_dim, uint32_t frame_idx,
    uint32_t* out_w, uint32_t* out_h,
    uint8_t** out_px_ptr, size_t* out_px_len,
    uint8_t** out_meta_ptr, size_t* out_meta_len,
    uint8_t** out_icc_ptr, size_t* out_icc_len);

extern int32_t sg_anim_open(
    const uint8_t* data_ptr, size_t data_len,
    uint64_t* out_handle,
    uint8_t** out_info_ptr, size_t* out_info_len);

extern int32_t sg_anim_next_frame(
    uint64_t handle,
    uint32_t* out_w, uint32_t* out_h,
    uint32_t* out_delay_ms, uint32_t* out_frame_idx,
    uint8_t** out_px_ptr, size_t* out_px_len);

extern int32_t sg_anim_seek(
    uint64_t handle, uint32_t frame_idx,
    uint32_t* out_w, uint32_t* out_h,
    uint32_t* out_delay_ms, uint32_t* out_frame_idx,
    uint8_t** out_px_ptr, size_t* out_px_len);

extern int32_t sg_anim_close(uint64_t handle);

extern int32_t sg_svg_open(
    const uint8_t* svg_ptr, size_t svg_len,
    uint64_t* out_handle, float* out_w, float* out_h);

extern int32_t sg_svg_render_viewport(
    uint64_t handle,
    uint32_t out_w, uint32_t out_h,
    float tx, float ty, float scale,
    uint32_t* res_w, uint32_t* res_h,
    uint8_t** out_px_ptr, size_t* out_px_len);

extern int32_t sg_svg_close(uint64_t handle);

extern int32_t sg_encode_image_rgba(
    const uint8_t* rgba_ptr, size_t rgba_len,
    uint32_t width, uint32_t height,
    const uint8_t* params_ptr, size_t params_len,
    const uint8_t* exif_ptr, size_t exif_len,
    const uint8_t* icc_ptr, size_t icc_len,
    uint8_t** out_ptr, size_t* out_len);

extern int32_t sg_encode_png(
    const uint8_t* px_ptr, size_t px_len,
    uint32_t width, uint32_t height, size_t stride,
    uint32_t is_bgra, uint32_t level,
    uint8_t** out_ptr, size_t* out_len);

extern int32_t sg_img_decode_rgba(
    const uint8_t* data_ptr, size_t data_len,
    uint32_t* out_w, uint32_t* out_h,
    uint8_t** out_px_ptr, size_t* out_px_len);

extern int32_t sg_zlib_pack(
    const uint8_t* src_ptr, size_t src_len, int32_t level,
    uint8_t* dst_ptr, size_t dst_len, size_t* out_len);
extern int32_t sg_zlib_unpack(
    const uint8_t* src_ptr, size_t src_len,
    uint8_t* dst_ptr, size_t dst_len);

extern int32_t sg_rows_begin(
    uint32_t is_jpeg, uint32_t width, uint32_t height, uint32_t setting,
    uint64_t* out_handle);
extern int32_t sg_rows_write(
    uint64_t handle, const uint8_t* rgba_ptr, size_t rgba_len,
    uint8_t** out_ptr, size_t* out_len);
extern int32_t sg_rows_abort(uint64_t handle);

extern int32_t sg_optimize_png(
    const uint8_t* png_ptr, size_t png_len,
    uint8_t effort, uint8_t optimize_alpha,
    const uint8_t* strip_mode_ptr, size_t strip_mode_len,
    uint32_t max_threads,
    uint8_t** out_ptr, size_t* out_len);

extern int32_t sg_resize_rgba(
    const uint8_t* rgba_ptr, size_t rgba_len,
    uint32_t src_w, uint32_t src_h,
    uint32_t dst_w, uint32_t dst_h,
    uint32_t filter,
    uint8_t** out_ptr, size_t* out_len);

extern int32_t sg_dominant_palette_rgba(
    const uint8_t* rgba_ptr, size_t rgba_len,
    uint32_t width, uint32_t height,
    uint8_t max_colors,
    uint8_t** out_ptr, size_t* out_len);

extern int32_t sg_apply_icc_bgra(
    const uint8_t* bgra_ptr, size_t bgra_len,
    const uint8_t* src_icc_ptr, size_t src_icc_len,
    const uint8_t* dst_icc_ptr, size_t dst_icc_len,
    uint8_t** out_ptr, size_t* out_len);

extern int32_t sg_ocr_open(
    const uint8_t* det_ptr, size_t det_len,
    const uint8_t* rec_ptr, size_t rec_len,
    const uint8_t* dict_ptr, size_t dict_len,
    uint32_t threads, uint64_t* out_handle);
extern int32_t sg_ocr_recognize(
    uint64_t handle,
    const uint8_t* bgra_ptr, size_t bgra_len,
    uint32_t width, uint32_t height, uint32_t stride,
    uint8_t** out_ptr, size_t* out_len);
extern int32_t sg_ocr_close(uint64_t handle);
extern int32_t sg_ocr_version(uint8_t** out_ptr, size_t* out_len);
*/
import "C"

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"runtime"
	"sync"
	"unsafe"
)

var (
	abiOnce sync.Once
	abiErr  error
)

func validPixelBuf(buf []byte, width, height int) bool {
	if width <= 0 || height <= 0 || width > math.MaxInt32 || height > math.MaxInt32 {
		return false
	}
	need := uint64(width) * uint64(height) * 4
	return need <= uint64(len(buf))
}

func checkABI() error {
	abiOnce.Do(func() {
		ver := uint32(C.sg_abi_version())
		if ver != expectedABIVersion {
			abiErr = fmt.Errorf("snipglyph_native ABI mismatch: got %d want %d", ver, expectedABIVersion)
		}
	})
	return abiErr
}

// Available reports whether the statically linked Rust native engine is ready.
func Available() bool {
	return checkABI() == nil
}

// LoadError returns any ABI verification error for the statically linked native engine.
func LoadError() error {
	return checkABI()
}

func takeBytes(ptr *C.uint8_t, n C.size_t) []byte {
	if ptr == nil || n == 0 {
		if ptr != nil {
			C.sg_free(ptr, n)
		}
		return nil
	}
	defer C.sg_free(ptr, n)
	return bytes.Clone(unsafe.Slice((*byte)(unsafe.Pointer(ptr)), int(n)))
}

func errFrom(op string, code C.int32_t) error {
	var ptr *C.uint8_t
	var n C.size_t
	C.sg_last_error(&ptr, &n)
	msg := string(takeBytes(ptr, n))
	if msg == "" {
		return fmt.Errorf("native %s failed (code=%d)", op, int32(code))
	}
	return fmt.Errorf("native %s: %s", op, msg)
}

// callFFI pins the calling goroutine to its OS thread across the Rust FFI invocation
// and any subsequent sg_last_error lookup so thread-local error messages are never
// lost or mixed across OS thread migrations. Nested LockOSThread calls are reference-
// counted by the Go runtime, preserving any outer UI-thread lock.
func callFFI(op string, fn func() C.int32_t) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	r := fn()
	if r != 0 {
		return errFrom(op, r)
	}
	return nil
}

func cSlicePtrLen(b []byte) (*C.uint8_t, C.size_t) {
	if len(b) == 0 {
		return nil, 0
	}
	return (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(b))), C.size_t(len(b))
}

func cStrPtrLen(s string) (*C.uint8_t, C.size_t) {
	if len(s) == 0 {
		return nil, 0
	}
	return (*C.uint8_t)(unsafe.Pointer(unsafe.StringData(s))), C.size_t(len(s))
}

func cBoolU32(b bool) C.uint32_t {
	if b {
		return 1
	}
	return 0
}

// ---------- Formula Engine ----------

// IsFormula reports whether text is a recognizable LaTeX math formula.
func IsFormula(text string) bool {
	if err := checkABI(); err != nil {
		return false
	}
	p, n := cStrPtrLen(text)
	r := C.sg_math_is_formula(p, n)
	runtime.KeepAlive(text)
	return int32(r) == 1
}

// MathToSVG renders a LaTeX formula into a self-contained path-only SVG document.
func MathToSVG(latex string, displayMode bool, fontSizePx uint32, colorRGBA uint32) (string, error) {
	if err := checkABI(); err != nil {
		return "", err
	}
	p, n := cStrPtrLen(latex)
	var outPtr *C.uint8_t
	var outLen C.size_t
	err := callFFI("math_to_svg", func() C.int32_t {
		r := C.sg_math_to_svg(
			p, n,
			cBoolU32(displayMode),
			C.uint32_t(fontSizePx),
			C.uint32_t(colorRGBA),
			&outPtr,
			&outLen,
		)
		runtime.KeepAlive(latex)
		return r
	})
	if err != nil {
		return "", err
	}
	return string(takeBytes(outPtr, outLen)), nil
}

// MathToBGRA renders a LaTeX formula into a premultiplied BGRA8888 bitmap.
func MathToBGRA(latex string, displayMode bool, fontSizePx uint32, dpiScale float32, colorRGBA uint32) (BGRAImage, error) {
	if err := checkABI(); err != nil {
		return BGRAImage{}, err
	}
	p, n := cStrPtrLen(latex)
	var outW, outH C.uint32_t
	var outPtr *C.uint8_t
	var outLen C.size_t
	scaleX100 := uint32(dpiScale * 100)
	if scaleX100 == 0 {
		scaleX100 = 100
	}
	err := callFFI("math_to_bgra", func() C.int32_t {
		r := C.sg_math_to_bgra(
			p, n,
			cBoolU32(displayMode),
			C.uint32_t(fontSizePx),
			C.uint32_t(scaleX100),
			C.uint32_t(colorRGBA),
			&outW,
			&outH,
			&outPtr,
			&outLen,
		)
		runtime.KeepAlive(latex)
		return r
	})
	if err != nil {
		return BGRAImage{}, err
	}
	return BGRAImage{
		Width:  int(outW),
		Height: int(outH),
		Pix:    takeBytes(outPtr, outLen),
	}, nil
}

// ConvertMath converts LaTeX to MathML, Word OMML, Typst, or AsciiMath.
func ConvertMath(latex string, target MathFormat, displayMode bool) (string, error) {
	if err := checkABI(); err != nil {
		return "", err
	}
	p, n := cStrPtrLen(latex)
	var outPtr *C.uint8_t
	var outLen C.size_t
	err := callFFI("math_convert", func() C.int32_t {
		r := C.sg_math_convert(
			p, n,
			C.uint32_t(target),
			cBoolU32(displayMode),
			&outPtr,
			&outLen,
		)
		runtime.KeepAlive(latex)
		return r
	})
	if err != nil {
		return "", err
	}
	return string(takeBytes(outPtr, outLen)), nil
}

// ---------- HTML & Markdown Engine (Blitz 0.3) ----------

// MarkdownToHTML converts Markdown (optionally rendering $...$/$$...$$ via RaTeX SVG) to styled HTML.
func MarkdownToHTML(md string, renderMathSVG, darkMode bool) (string, error) {
	if err := checkABI(); err != nil {
		return "", err
	}
	p, n := cStrPtrLen(md)
	var outPtr *C.uint8_t
	var outLen C.size_t
	err := callFFI("markdown_to_html", func() C.int32_t {
		r := C.sg_markdown_to_html(
			p, n,
			cBoolU32(renderMathSVG),
			cBoolU32(darkMode),
			&outPtr,
			&outLen,
		)
		runtime.KeepAlive(md)
		return r
	})
	if err != nil {
		return "", err
	}
	return string(takeBytes(outPtr, outLen)), nil
}

// HTMLSession wraps a live Blitz DOM document for rendering and interactive text selection.
type HTMLSession struct {
	handle uint64
}

// NewHTMLSession creates a Blitz document from raw HTML or Markdown.
func NewHTMLSession(content string, isMarkdown bool, maxWidthPx uint32, dpiScale float32, darkMode bool) (*HTMLSession, error) {
	if err := checkABI(); err != nil {
		return nil, err
	}
	p, n := cStrPtrLen(content)
	scaleX100 := uint32(dpiScale * 100)
	if scaleX100 == 0 {
		scaleX100 = 100
	}
	var handle C.uint64_t
	err := callFFI("html_create", func() C.int32_t {
		r := C.sg_html_create(
			p, n,
			cBoolU32(isMarkdown),
			C.uint32_t(maxWidthPx),
			C.uint32_t(scaleX100),
			cBoolU32(darkMode),
			&handle,
		)
		runtime.KeepAlive(content)
		return r
	})
	if err != nil {
		return nil, err
	}
	return &HTMLSession{handle: uint64(handle)}, nil
}

// Close frees the underlying Blitz document.
func (s *HTMLSession) Close() error {
	if s == nil || s.handle == 0 {
		return nil
	}
	h := s.handle
	s.handle = 0
	return callFFI("html_destroy", func() C.int32_t {
		return C.sg_html_destroy(C.uint64_t(h))
	})
}

// Measure lays the document out to fit its content, at most maxWidthPx wide, and returns the
// size it takes in physical pixels: as wide as its widest line or image, and as tall as it is.
func (s *HTMLSession) Measure(maxWidthPx uint32, dpiScale float32) (widthPx, heightPx int, err error) {
	if s == nil || s.handle == 0 {
		return 0, 0, errors.New("closed html session")
	}
	scaleX100 := uint32(dpiScale * 100)
	if scaleX100 == 0 {
		scaleX100 = 100
	}
	var w, h C.uint32_t
	hnd := s.handle
	if err := callFFI("html_measure", func() C.int32_t {
		return C.sg_html_measure(
			C.uint64_t(hnd),
			C.uint32_t(maxWidthPx),
			C.uint32_t(scaleX100),
			&w,
			&h,
		)
	}); err != nil {
		return 0, 0, err
	}
	return int(w), int(h), nil
}

// RenderBGRA rasterizes the Blitz viewport to premultiplied BGRA8888 pixels.
func (s *HTMLSession) RenderBGRA(widthPx, heightPx uint32, scrollYPx int32) (BGRAImage, error) {
	if s == nil || s.handle == 0 {
		return BGRAImage{}, errors.New("closed html session")
	}
	var outW, outH C.uint32_t
	var outPtr *C.uint8_t
	var outLen C.size_t
	hnd := s.handle
	if err := callFFI("html_render_bgra", func() C.int32_t {
		return C.sg_html_render_bgra(
			C.uint64_t(hnd),
			C.uint32_t(widthPx),
			C.uint32_t(heightPx),
			C.int32_t(scrollYPx),
			&outW,
			&outH,
			&outPtr,
			&outLen,
		)
	}); err != nil {
		return BGRAImage{}, err
	}
	return BGRAImage{
		Width:  int(outW),
		Height: int(outH),
		Pix:    takeBytes(outPtr, outLen),
	}, nil
}

// Pointer forwards a pointer event (physical pixels) for Blitz native text selection.
func (s *HTMLSession) Pointer(kind PointerKind, xPx, yPx int32, buttonsMask, modsMask uint32) error {
	if s == nil || s.handle == 0 {
		return errors.New("closed html session")
	}
	hnd := s.handle
	return callFFI("html_pointer", func() C.int32_t {
		return C.sg_html_pointer(
			C.uint64_t(hnd),
			C.uint32_t(kind),
			C.int32_t(xPx),
			C.int32_t(yPx),
			C.uint32_t(buttonsMask),
			C.uint32_t(modsMask),
		)
	})
}

// HitText reports whether the point, in physical pixels in the rendered viewport, is on
// the document's text.
func (s *HTMLSession) HitText(xPx, yPx int32) (bool, error) {
	if s == nil || s.handle == 0 {
		return false, errors.New("closed html session")
	}
	var hit C.uint32_t
	hnd := s.handle
	err := callFFI("html_hit_text", func() C.int32_t {
		return C.sg_html_hit_text(C.uint64_t(hnd), C.int32_t(xPx), C.int32_t(yPx), &hit)
	})
	return hit != 0, err
}

// SelectWordAt selects the word at the point, in physical pixels in the rendered
// viewport, and reports whether there was one.
func (s *HTMLSession) SelectWordAt(xPx, yPx int32) (bool, error) {
	if s == nil || s.handle == 0 {
		return false, errors.New("closed html session")
	}
	var ok C.uint32_t
	hnd := s.handle
	err := callFFI("html_select_word", func() C.int32_t {
		return C.sg_html_select_word(C.uint64_t(hnd), C.int32_t(xPx), C.int32_t(yPx), &ok)
	})
	return ok != 0, err
}

// SetSelectionColor highlights selected text in rgba, 0xRRGGBBAA with straight alpha.
func (s *HTMLSession) SetSelectionColor(rgba uint32) error {
	if s == nil || s.handle == 0 {
		return errors.New("closed html session")
	}
	hnd := s.handle
	return callFFI("html_set_selection_color", func() C.int32_t {
		return C.sg_html_set_selection_color(C.uint64_t(hnd), C.uint32_t(rgba))
	})
}

// SelectAll selects all the document's text.
func (s *HTMLSession) SelectAll() error {
	if s == nil || s.handle == 0 {
		return errors.New("closed html session")
	}
	hnd := s.handle
	return callFFI("html_select_all", func() C.int32_t {
		return C.sg_html_select_all(C.uint64_t(hnd))
	})
}

// SelectedText returns the currently selected text in the Blitz DOM.
func (s *HTMLSession) SelectedText() (string, error) {
	if s == nil || s.handle == 0 {
		return "", errors.New("closed html session")
	}
	var outPtr *C.uint8_t
	var outLen C.size_t
	hnd := s.handle
	if err := callFFI("html_get_selected_text", func() C.int32_t {
		return C.sg_html_get_selected_text(C.uint64_t(hnd), &outPtr, &outLen)
	}); err != nil {
		return "", err
	}
	return string(takeBytes(outPtr, outLen)), nil
}

// PlainText returns the stripped plain-text version of the document.
func (s *HTMLSession) PlainText() (string, error) {
	if s == nil || s.handle == 0 {
		return "", errors.New("closed html session")
	}
	var outPtr *C.uint8_t
	var outLen C.size_t
	hnd := s.handle
	if err := callFFI("html_get_plain_text", func() C.int32_t {
		return C.sg_html_get_plain_text(C.uint64_t(hnd), &outPtr, &outLen)
	}); err != nil {
		return "", err
	}
	return string(takeBytes(outPtr, outLen)), nil
}

// ---------- General SVG Rasterizer (resvg 0.50) ----------

// SVGToBGRA rasterizes SVG bytes into premultiplied BGRA8888 pixels.
func SVGToBGRA(svg []byte, targetW, targetH uint32, scale float32) (BGRAImage, error) {
	if err := checkABI(); err != nil {
		return BGRAImage{}, err
	}
	p, n := cSlicePtrLen(svg)
	scaleX100 := uint32(scale * 100)
	if scaleX100 == 0 {
		scaleX100 = 100
	}
	var outW, outH C.uint32_t
	var outPtr *C.uint8_t
	var outLen C.size_t
	err := callFFI("svg_to_bgra", func() C.int32_t {
		r := C.sg_svg_to_bgra(
			p, n,
			C.uint32_t(targetW),
			C.uint32_t(targetH),
			C.uint32_t(scaleX100),
			&outW,
			&outH,
			&outPtr,
			&outLen,
		)
		runtime.KeepAlive(svg)
		return r
	})
	if err != nil {
		return BGRAImage{}, err
	}
	return BGRAImage{
		Width:  int(outW),
		Height: int(outH),
		Pix:    takeBytes(outPtr, outLen),
	}, nil
}

// ---------- Industrial Barcodes & QR (rxing 0.9) ----------

// DecodeBarcodesBGRA decodes QR codes and/or 20+ industrial barcodes from BGRA pixels.
func DecodeBarcodesBGRA(bgra []byte, width, height int, qrOnly bool) ([]BarcodeHit, error) {
	if err := checkABI(); err != nil {
		return nil, err
	}
	if !validPixelBuf(bgra, width, height) {
		return nil, errors.New("invalid BGRA dimensions")
	}
	p, _ := cSlicePtrLen(bgra)
	var outPtr *C.uint8_t
	var outLen C.size_t
	err := callFFI("barcode_decode_bgra", func() C.int32_t {
		r := C.sg_barcode_decode_bgra(
			p,
			C.uint32_t(width),
			C.uint32_t(height),
			cBoolU32(qrOnly),
			&outPtr,
			&outLen,
		)
		runtime.KeepAlive(bgra)
		return r
	})
	if err != nil {
		return nil, err
	}
	raw := takeBytes(outPtr, outLen)
	var hits []BarcodeHit
	if err := json.Unmarshal(raw, &hits); err != nil {
		return nil, fmt.Errorf("barcode json decode: %w", err)
	}
	return hits, nil
}

// ---------- WebP & Animated GIF Encoders ----------

// EncodeWebPBGRA encodes BGRA pixels to WebP (quality >= 100 = lossless, 1..99 = lossy).
func EncodeWebPBGRA(bgra []byte, width, height int, quality int, exif []byte) ([]byte, error) {
	if err := checkABI(); err != nil {
		return nil, err
	}
	if !validPixelBuf(bgra, width, height) {
		return nil, errors.New("invalid BGRA dimensions")
	}
	p, _ := cSlicePtrLen(bgra)
	ep, en := cSlicePtrLen(exif)
	if quality < 1 {
		quality = 1
	}
	if quality > 100 {
		quality = 100
	}
	var outPtr *C.uint8_t
	var outLen C.size_t
	err := callFFI("encode_webp_bgra", func() C.int32_t {
		r := C.sg_encode_webp_bgra(
			p,
			C.uint32_t(width),
			C.uint32_t(height),
			C.uint32_t(quality),
			ep, en,
			&outPtr,
			&outLen,
		)
		runtime.KeepAlive(bgra)
		runtime.KeepAlive(exif)
		return r
	})
	if err != nil {
		return nil, err
	}
	return takeBytes(outPtr, outLen), nil
}

// GIFEncoder streams BGRA frames into a quantized animated GIF.
type GIFEncoder struct {
	handle uint64
}

// NewGIFEncoder starts a streaming animated GIF (repeatCount=0 loops forever).
func NewGIFEncoder(width, height int, repeatCount uint32) (*GIFEncoder, error) {
	if err := checkABI(); err != nil {
		return nil, err
	}
	var handle C.uint64_t
	if err := callFFI("gif_begin", func() C.int32_t {
		return C.sg_gif_begin(
			C.uint32_t(width),
			C.uint32_t(height),
			C.uint32_t(repeatCount),
			&handle,
		)
	}); err != nil {
		return nil, err
	}
	return &GIFEncoder{handle: uint64(handle)}, nil
}

// AddFrameBGRA appends a frame shown for delayCS ticks of 10 ms, compressing it in the background.
func (g *GIFEncoder) AddFrameBGRA(bgra []byte, delayCS uint32) error {
	if g == nil || g.handle == 0 {
		return errors.New("closed gif encoder")
	}
	p, n := cSlicePtrLen(bgra)
	hnd := g.handle
	return callFFI("gif_add_frame_bgra", func() C.int32_t {
		r := C.sg_gif_add_frame_bgra(
			C.uint64_t(hnd),
			p, n,
			C.uint32_t(delayCS),
		)
		runtime.KeepAlive(bgra)
		return r
	})
}

// Finish flushes and returns the complete GIF file bytes.
func (g *GIFEncoder) Finish() ([]byte, error) {
	if g == nil || g.handle == 0 {
		return nil, errors.New("closed gif encoder")
	}
	h := g.handle
	g.handle = 0
	var outPtr *C.uint8_t
	var outLen C.size_t
	if err := callFFI("gif_finish", func() C.int32_t {
		return C.sg_gif_finish(C.uint64_t(h), &outPtr, &outLen)
	}); err != nil {
		return nil, err
	}
	return takeBytes(outPtr, outLen), nil
}

// Abort releases an unfinished GIF encoder session.
func (g *GIFEncoder) Abort() {
	if g == nil || g.handle == 0 {
		return
	}
	h := g.handle
	g.handle = 0
	C.sg_gif_abort(C.uint64_t(h))
}

// ProbeImage inspects image headers, EXIF, AI generation prompt, and embedded ICC profile.
func ProbeImage(data []byte) (ImageMeta, []byte, error) {
	if err := checkABI(); err != nil {
		return ImageMeta{}, nil, err
	}
	if len(data) == 0 {
		return ImageMeta{}, nil, errors.New("empty image data")
	}
	p, n := cSlicePtrLen(data)
	var metaPtr, iccPtr *C.uint8_t
	var metaLen, iccLen C.size_t
	if err := callFFI("img_probe", func() C.int32_t {
		r := C.sg_img_probe(p, n, &metaPtr, &metaLen, &iccPtr, &iccLen)
		runtime.KeepAlive(data)
		return r
	}); err != nil {
		return ImageMeta{}, nil, err
	}
	metaBytes := takeBytes(metaPtr, metaLen)
	iccBytes := takeBytes(iccPtr, iccLen)
	var meta ImageMeta
	if len(metaBytes) > 0 {
		if err := json.Unmarshal(metaBytes, &meta); err != nil {
			return ImageMeta{}, nil, err
		}
	}
	return meta, iccBytes, nil
}

// DecodeImageBGRA decodes an image into premultiplied BGRA8888 (optionally downscaled to maxDim)
// along with parsed metadata and optional embedded ICC profile bytes.
func DecodeImageBGRA(data []byte, maxDim, frameIdx uint32) (BGRAImage, ImageMeta, []byte, error) {
	if err := checkABI(); err != nil {
		return BGRAImage{}, ImageMeta{}, nil, err
	}
	if len(data) == 0 {
		return BGRAImage{}, ImageMeta{}, nil, errors.New("empty image data")
	}
	p, n := cSlicePtrLen(data)
	var outW, outH C.uint32_t
	var pxPtr, metaPtr, iccPtr *C.uint8_t
	var pxLen, metaLen, iccLen C.size_t
	if err := callFFI("img_decode_bgra", func() C.int32_t {
		r := C.sg_img_decode_bgra(
			p, n,
			C.uint32_t(maxDim), C.uint32_t(frameIdx),
			&outW, &outH,
			&pxPtr, &pxLen,
			&metaPtr, &metaLen,
			&iccPtr, &iccLen,
		)
		runtime.KeepAlive(data)
		return r
	}); err != nil {
		return BGRAImage{}, ImageMeta{}, nil, err
	}
	px := takeBytes(pxPtr, pxLen)
	metaBytes := takeBytes(metaPtr, metaLen)
	iccBytes := takeBytes(iccPtr, iccLen)
	var meta ImageMeta
	if len(metaBytes) > 0 {
		_ = json.Unmarshal(metaBytes, &meta)
	}
	return BGRAImage{Width: int(outW), Height: int(outH), Pix: px}, meta, iccBytes, nil
}

// DecodeImageRGBA decodes the first frame of an image into straight RGBA pixels.
func DecodeImageRGBA(data []byte) (px []byte, width, height int, err error) {
	if err := checkABI(); err != nil {
		return nil, 0, 0, err
	}
	if len(data) == 0 {
		return nil, 0, 0, errors.New("empty image data")
	}
	p, n := cSlicePtrLen(data)
	var outW, outH C.uint32_t
	var pxPtr *C.uint8_t
	var pxLen C.size_t
	if err := callFFI("img_decode_rgba", func() C.int32_t {
		r := C.sg_img_decode_rgba(p, n, &outW, &outH, &pxPtr, &pxLen)
		runtime.KeepAlive(data)
		return r
	}); err != nil {
		return nil, 0, 0, err
	}
	return takeBytes(pxPtr, pxLen), int(outW), int(outH), nil
}

// AnimDecoder streams composited premultiplied BGRA frames for GIF, WebP, APNG, and JXL animations.
type AnimDecoder struct {
	handle uint64
	Info   AnimInfo
}

// OpenAnim opens a streaming animation decoder session in Rust.
func OpenAnim(data []byte) (*AnimDecoder, error) {
	if err := checkABI(); err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, errors.New("empty animation data")
	}
	p, n := cSlicePtrLen(data)
	var handle C.uint64_t
	var infoPtr *C.uint8_t
	var infoLen C.size_t
	if err := callFFI("anim_open", func() C.int32_t {
		r := C.sg_anim_open(p, n, &handle, &infoPtr, &infoLen)
		runtime.KeepAlive(data)
		return r
	}); err != nil {
		return nil, err
	}
	infoBytes := takeBytes(infoPtr, infoLen)
	var info AnimInfo
	if len(infoBytes) > 0 {
		_ = json.Unmarshal(infoBytes, &info)
	}
	return &AnimDecoder{handle: uint64(handle), Info: info}, nil
}

// NextFrame advances the streaming animation by one frame.
func (a *AnimDecoder) NextFrame() (AnimFrame, error) {
	if a == nil || a.handle == 0 {
		return AnimFrame{}, errors.New("closed anim decoder")
	}
	var w, h, delayMs, idx C.uint32_t
	var pxPtr *C.uint8_t
	var pxLen C.size_t
	hnd := a.handle
	if err := callFFI("anim_next_frame", func() C.int32_t {
		return C.sg_anim_next_frame(C.uint64_t(hnd), &w, &h, &delayMs, &idx, &pxPtr, &pxLen)
	}); err != nil {
		return AnimFrame{}, err
	}
	return AnimFrame{
		Image:   BGRAImage{Width: int(w), Height: int(h), Pix: takeBytes(pxPtr, pxLen)},
		DelayMs: int(delayMs),
		Index:   int(idx),
	}, nil
}

// Seek jumps to a specific frame index and returns its composited BGRA frame.
func (a *AnimDecoder) Seek(frameIdx int) (AnimFrame, error) {
	if a == nil || a.handle == 0 {
		return AnimFrame{}, errors.New("closed anim decoder")
	}
	if frameIdx < 0 {
		frameIdx = 0
	}
	var w, h, delayMs, idx C.uint32_t
	var pxPtr *C.uint8_t
	var pxLen C.size_t
	hnd := a.handle
	if err := callFFI("anim_seek", func() C.int32_t {
		return C.sg_anim_seek(C.uint64_t(hnd), C.uint32_t(frameIdx), &w, &h, &delayMs, &idx, &pxPtr, &pxLen)
	}); err != nil {
		return AnimFrame{}, err
	}
	return AnimFrame{
		Image:   BGRAImage{Width: int(w), Height: int(h), Pix: takeBytes(pxPtr, pxLen)},
		DelayMs: int(delayMs),
		Index:   int(idx),
	}, nil
}

// Close frees the underlying Rust animation session.
func (a *AnimDecoder) Close() {
	if a == nil || a.handle == 0 {
		return
	}
	h := a.handle
	a.handle = 0
	C.sg_anim_close(C.uint64_t(h))
}

// SVGDocument holds a cached parsed usvg::Tree for instant viewport re-rasterization at any zoom.
type SVGDocument struct {
	handle uint64
	Width  float32
	Height float32
}

// OpenSVG parses SVG or gzipped SVGZ bytes into a reusable Rust vector tree handle.
func OpenSVG(data []byte) (*SVGDocument, error) {
	if err := checkABI(); err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, errors.New("empty svg data")
	}
	p, n := cSlicePtrLen(data)
	var handle C.uint64_t
	var w, h C.float
	if err := callFFI("svg_open", func() C.int32_t {
		r := C.sg_svg_open(p, n, &handle, &w, &h)
		runtime.KeepAlive(data)
		return r
	}); err != nil {
		return nil, err
	}
	return &SVGDocument{handle: uint64(handle), Width: float32(w), Height: float32(h)}, nil
}

// RenderViewport renders a translated/scaled region of the cached SVG tree at exact output resolution.
func (s *SVGDocument) RenderViewport(outW, outH int, tx, ty, scale float32) (BGRAImage, error) {
	if s == nil || s.handle == 0 {
		return BGRAImage{}, errors.New("closed svg document")
	}
	var rw, rh C.uint32_t
	var pxPtr *C.uint8_t
	var pxLen C.size_t
	hnd := s.handle
	if err := callFFI("svg_render_viewport", func() C.int32_t {
		return C.sg_svg_render_viewport(
			C.uint64_t(hnd),
			C.uint32_t(outW), C.uint32_t(outH),
			C.float(tx), C.float(ty), C.float(scale),
			&rw, &rh, &pxPtr, &pxLen,
		)
	}); err != nil {
		return BGRAImage{}, err
	}
	return BGRAImage{Width: int(rw), Height: int(rh), Pix: takeBytes(pxPtr, pxLen)}, nil
}

// Close releases the cached SVG tree.
func (s *SVGDocument) Close() {
	if s == nil || s.handle == 0 {
		return
	}
	h := s.handle
	s.handle = 0
	C.sg_svg_close(C.uint64_t(h))
}

// ApplyICCBGRA converts premultiplied BGRA pixels from srcICC to dstICC (or sRGB if dstICC is empty).
func ApplyICCBGRA(bgra, srcICC, dstICC []byte) ([]byte, error) {
	if err := checkABI(); err != nil {
		return nil, err
	}
	if len(bgra) == 0 || len(srcICC) == 0 {
		return bgra, nil
	}
	bp, bn := cSlicePtrLen(bgra)
	sp, sn := cSlicePtrLen(srcICC)
	dp, dn := cSlicePtrLen(dstICC)
	var outPtr *C.uint8_t
	var outLen C.size_t
	if err := callFFI("apply_icc_bgra", func() C.int32_t {
		r := C.sg_apply_icc_bgra(bp, bn, sp, sn, dp, dn, &outPtr, &outLen)
		runtime.KeepAlive(bgra)
		runtime.KeepAlive(srcICC)
		runtime.KeepAlive(dstICC)
		return r
	}); err != nil {
		return nil, err
	}
	return takeBytes(outPtr, outLen), nil
}

// EncodeImageRGBA encodes straight RGBA8 pixels via SnipGlyph's native Rust + C compression engine
// (oxipng+libdeflate/zopfli, libwebp VP8L/VP8, quantette/exoquant PNG-8, jpeg-encoder, QOI, TIFF, BMP).
func EncodeImageRGBA(rgba []byte, width, height int, params ExportParams, exif, icc []byte) ([]byte, error) {
	if err := checkABI(); err != nil {
		return nil, err
	}
	if !validPixelBuf(rgba, width, height) {
		return nil, errors.New("invalid RGBA dimensions")
	}
	if params.PNGColors == 0 {
		params.PNGColors = 256
	}
	if params.Quality == 0 {
		params.Quality = 85
	}
	if params.MetadataMode == "" {
		params.MetadataMode = "privacy"
	}
	paramsBytes, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	rp, rn := cSlicePtrLen(rgba)
	pp, pn := cSlicePtrLen(paramsBytes)
	ep, en := cSlicePtrLen(exif)
	ip, in := cSlicePtrLen(icc)
	var outPtr *C.uint8_t
	var outLen C.size_t
	if err := callFFI("encode_image_rgba", func() C.int32_t {
		r := C.sg_encode_image_rgba(
			rp, rn,
			C.uint32_t(width), C.uint32_t(height),
			pp, pn,
			ep, en,
			ip, in,
			&outPtr, &outLen,
		)
		runtime.KeepAlive(rgba)
		runtime.KeepAlive(paramsBytes)
		runtime.KeepAlive(exif)
		runtime.KeepAlive(icc)
		return r
	}); err != nil {
		return nil, err
	}
	return takeBytes(outPtr, outLen), nil
}

// EncodePNG compresses straight-alpha 32-bit pixels on every core. Level runs from 1 (fast) to 9 (small);
// opaque images are stored as RGB.
func EncodePNG(px []byte, width, height, stride int, bgra bool, level int) ([]byte, error) {
	if err := checkABI(); err != nil {
		return nil, err
	}
	if width <= 0 || height <= 0 || stride <= 0 || width > math.MaxInt32 || height > math.MaxInt32 {
		return nil, errors.New("invalid PNG dimensions")
	}
	p, n := cSlicePtrLen(px)
	var outPtr *C.uint8_t
	var outLen C.size_t
	if err := callFFI("encode_png", func() C.int32_t {
		r := C.sg_encode_png(p, n, C.uint32_t(width), C.uint32_t(height), C.size_t(stride), cBoolU32(bgra), C.uint32_t(level), &outPtr, &outLen)
		runtime.KeepAlive(px)
		return r
	}); err != nil {
		return nil, err
	}
	return takeBytes(outPtr, outLen), nil
}

// ZlibPack compresses src as a zlib stream into dst, for which ZlibBound(len(src)) bytes suffice. Level runs from 1 to 12.
func ZlibPack(dst, src []byte, level int) ([]byte, error) {
	d, dn := cSlicePtrLen(dst)
	s, sn := cSlicePtrLen(src)
	var n C.size_t
	if err := callFFI("zlib_pack", func() C.int32_t {
		r := C.sg_zlib_pack(s, sn, C.int32_t(level), d, dn, &n)
		runtime.KeepAlive(src)
		runtime.KeepAlive(dst)
		return r
	}); err != nil {
		return nil, err
	}
	return dst[:n], nil
}

// ZlibUnpack expands a zlib stream that must fill dst exactly.
func ZlibUnpack(dst, src []byte) error {
	d, dn := cSlicePtrLen(dst)
	s, sn := cSlicePtrLen(src)
	return callFFI("zlib_unpack", func() C.int32_t {
		r := C.sg_zlib_unpack(s, sn, d, dn)
		runtime.KeepAlive(src)
		runtime.KeepAlive(dst)
		return r
	})
}

// RowEncoder writes a PNG or JPEG too tall to hold in memory, whose rows arrive from top to bottom.
type RowEncoder struct {
	handle uint64
}

// NewRowEncoder starts an image; setting is the deflate level of a PNG or the quality of a JPEG.
func NewRowEncoder(jpeg bool, width, height, setting int) (*RowEncoder, error) {
	if err := checkABI(); err != nil {
		return nil, err
	}
	if width <= 0 || height <= 0 || width > math.MaxInt32 || height > math.MaxInt32 {
		return nil, errors.New("invalid image dimensions")
	}
	var handle C.uint64_t
	if err := callFFI("rows_begin", func() C.int32_t {
		return C.sg_rows_begin(cBoolU32(jpeg), C.uint32_t(width), C.uint32_t(height), C.uint32_t(setting), &handle)
	}); err != nil {
		return nil, err
	}
	return &RowEncoder{handle: uint64(handle)}, nil
}

// Write appends whole rows of opaque RGBA pixels and returns the next bytes of the file.
func (r *RowEncoder) Write(rgba []byte) ([]byte, error) {
	p, n := cSlicePtrLen(rgba)
	var outPtr *C.uint8_t
	var outLen C.size_t
	if err := callFFI("rows_write", func() C.int32_t {
		res := C.sg_rows_write(C.uint64_t(r.handle), p, n, &outPtr, &outLen)
		runtime.KeepAlive(rgba)
		return res
	}); err != nil {
		return nil, err
	}
	return takeBytes(outPtr, outLen), nil
}

// Close abandons an image whose last row was not written; it does nothing to a finished one.
func (r *RowEncoder) Close() {
	C.sg_rows_abort(C.uint64_t(r.handle))
}

// OptimizePNG losslessly re-optimizes existing PNG file bytes via oxipng + libdeflate/zopfli.
func OptimizePNG(pngBytes []byte, effort uint8, optimizeAlpha bool, stripMode string, maxThreads uint32) ([]byte, error) {
	if err := checkABI(); err != nil {
		return nil, err
	}
	if len(pngBytes) == 0 {
		return nil, errors.New("empty png data")
	}
	if stripMode == "" {
		stripMode = "privacy"
	}
	stripBytes := []byte(stripMode)
	p, n := cSlicePtrLen(pngBytes)
	sp, sn := cSlicePtrLen(stripBytes)
	var alphaFlag C.uint8_t
	if optimizeAlpha {
		alphaFlag = 1
	}
	var outPtr *C.uint8_t
	var outLen C.size_t
	if err := callFFI("optimize_png", func() C.int32_t {
		r := C.sg_optimize_png(p, n, C.uint8_t(effort), alphaFlag, sp, sn, C.uint32_t(maxThreads), &outPtr, &outLen)
		runtime.KeepAlive(pngBytes)
		runtime.KeepAlive(stripBytes)
		return r
	}); err != nil {
		return nil, err
	}
	return takeBytes(outPtr, outLen), nil
}

// ResizeRGBA performs premultiplied-alpha-safe SIMD resizing (Lanczos3 / CatmullRom / Bilinear / Nearest).
func ResizeRGBA(rgba []byte, srcW, srcH, dstW, dstH int, filter ResizeFilter) ([]byte, error) {
	if err := checkABI(); err != nil {
		return nil, err
	}
	if !validPixelBuf(rgba, srcW, srcH) || dstW <= 0 || dstH <= 0 || dstW > math.MaxInt32 || dstH > math.MaxInt32 {
		return nil, errors.New("invalid resize RGBA dimensions")
	}
	p, n := cSlicePtrLen(rgba)
	var outPtr *C.uint8_t
	var outLen C.size_t
	if err := callFFI("resize_rgba", func() C.int32_t {
		r := C.sg_resize_rgba(p, n, C.uint32_t(srcW), C.uint32_t(srcH), C.uint32_t(dstW), C.uint32_t(dstH), C.uint32_t(filter), &outPtr, &outLen)
		runtime.KeepAlive(rgba)
		return r
	}); err != nil {
		return nil, err
	}
	return takeBytes(outPtr, outLen), nil
}

// DominantPaletteRGBA extracts up to maxColors dominant RGB swatches from straight RGBA8 pixels.
func DominantPaletteRGBA(rgba []byte, width, height int, maxColors uint8) ([][3]uint8, error) {
	if err := checkABI(); err != nil {
		return nil, err
	}
	if !validPixelBuf(rgba, width, height) || maxColors == 0 {
		return nil, nil
	}
	p, n := cSlicePtrLen(rgba)
	var outPtr *C.uint8_t
	var outLen C.size_t
	if err := callFFI("dominant_palette_rgba", func() C.int32_t {
		r := C.sg_dominant_palette_rgba(p, n, C.uint32_t(width), C.uint32_t(height), C.uint8_t(maxColors), &outPtr, &outLen)
		runtime.KeepAlive(rgba)
		return r
	}); err != nil {
		return nil, err
	}
	raw := takeBytes(outPtr, outLen)
	count := len(raw) / 3
	out := make([][3]uint8, count)
	for i := 0; i < count; i++ {
		out[i] = [3]uint8{raw[i*3], raw[i*3+1], raw[i*3+2]}
	}
	return out, nil
}

// OCREngine is the built-in OCR engine (PaddleOCR PP-OCRv6 on rten) linked
// into the binary, with its models embedded.
type OCREngine struct {
	handle uint64
}

// OpenOCR loads the built-in OCR models from caller-supplied ONNX & dictionary bytes.
// threads sizes the inference pool; 0 means rten's default physical-core pool.
func OpenOCR(detONNX, recONNX, dictTxt []byte, threads int) (*OCREngine, error) {
	if err := checkABI(); err != nil {
		return nil, err
	}
	if len(detONNX) == 0 || len(recONNX) == 0 || len(dictTxt) == 0 {
		return nil, errors.New("native ocr: empty model or dictionary bytes")
	}
	dp, dn := cSlicePtrLen(detONNX)
	rp, rn := cSlicePtrLen(recONNX)
	cp, cn := cSlicePtrLen(dictTxt)
	var handle C.uint64_t
	if err := callFFI("ocr_open", func() C.int32_t {
		r := C.sg_ocr_open(dp, dn, rp, rn, cp, cn, C.uint32_t(max(threads, 0)), &handle)
		runtime.KeepAlive(detONNX)
		runtime.KeepAlive(recONNX)
		runtime.KeepAlive(dictTxt)
		return r
	}); err != nil {
		return nil, err
	}
	return &OCREngine{handle: uint64(handle)}, nil
}

// Recognize runs OCR on a top-down BGRA bitmap without row padding and
// returns the result as JSON shaped like ocr.Result.
func (e *OCREngine) Recognize(bgra []byte, width, height int) ([]byte, error) {
	if e == nil || e.handle == 0 {
		return nil, errors.New("native ocr: engine closed")
	}
	if !validPixelBuf(bgra, width, height) {
		return nil, fmt.Errorf("native ocr: invalid image %dx%d with %d bytes", width, height, len(bgra))
	}
	p, n := cSlicePtrLen(bgra)
	var outPtr *C.uint8_t
	var outLen C.size_t
	if err := callFFI("ocr_recognize", func() C.int32_t {
		r := C.sg_ocr_recognize(C.uint64_t(e.handle), p, n, C.uint32_t(width), C.uint32_t(height),
			C.uint32_t(width*4), &outPtr, &outLen)
		runtime.KeepAlive(bgra)
		return r
	}); err != nil {
		return nil, err
	}
	return takeBytes(outPtr, outLen), nil
}

// Close releases the engine's models.
func (e *OCREngine) Close() error {
	if e == nil || e.handle == 0 {
		return nil
	}
	h := e.handle
	e.handle = 0
	return callFFI("ocr_close", func() C.int32_t { return C.sg_ocr_close(C.uint64_t(h)) })
}

var cachedOCRVersion = sync.OnceValue(func() string {
	if checkABI() != nil {
		return ""
	}
	var outPtr *C.uint8_t
	var outLen C.size_t
	if err := callFFI("ocr_version", func() C.int32_t { return C.sg_ocr_version(&outPtr, &outLen) }); err != nil {
		return ""
	}
	return string(takeBytes(outPtr, outLen))
})

// OCRVersion names the built-in OCR models, e.g. "PP-OCRv6", or "" when the
// native engine is unavailable.
func OCRVersion() string {
	return cachedOCRVersion()
}
