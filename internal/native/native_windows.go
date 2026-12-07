// Package native provides zero-CGO Windows FFI bindings to snipglyph_native.dll
// (RaTeX math rendering/conversion, Blitz HTML/Markdown rendering, resvg SVG
// rasterization, rxing 20+ industrial barcodes, and WebP/GIF encoding).
package native

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const expectedABIVersion = 1

// ErrUnavailable is returned when snipglyph_native.dll cannot be found or loaded.
var ErrUnavailable = errors.New("snipglyph_native.dll unavailable")

// MathFormat selects the target output format for ConvertMath.
type MathFormat uint32

const (
	MathML    MathFormat = 1
	MathOMML  MathFormat = 2
	MathTypst MathFormat = 3
	AsciiMath MathFormat = 4
)

// PointerKind mirrors sg_html_pointer event kinds.
type PointerKind uint32

const (
	PointerMove  PointerKind = 0
	PointerDown  PointerKind = 1
	PointerUp    PointerKind = 2
	PointerLeave PointerKind = 3
)

// BarcodeHit is a single decoded QR or industrial barcode.
type BarcodeHit struct {
	Format string       `json:"format"`
	Text   string       `json:"text"`
	Points [][2]float32 `json:"points"`
}

// BGRAImage holds premultiplied BGRA8888 pixels compatible with Direct2D ID2D1Bitmap1.
type BGRAImage struct {
	Width  int
	Height int
	Pix    []byte
}

type lib struct {
	handle windows.Handle

	abiVersion        uintptr
	free              uintptr
	lastError         uintptr
	mathIsFormula     uintptr
	mathToSVG         uintptr
	mathToBGRA        uintptr
	mathConvert       uintptr
	markdownToHTML    uintptr
	htmlCreate        uintptr
	htmlDestroy       uintptr
	htmlMeasure       uintptr
	htmlRenderBGRA    uintptr
	htmlPointer       uintptr
	htmlSelectedText  uintptr
	htmlPlainText     uintptr
	svgToBGRA         uintptr
	barcodeDecodeBGRA uintptr
	encodeWebPBGRA    uintptr
	gifBegin          uintptr
	gifAddFrameBGRA   uintptr
	gifFinish         uintptr
	gifAbort          uintptr
}

var (
	loadOnce sync.Once
	loaded   *lib
	loadErr  error
)

// Available reports whether snipglyph_native.dll loaded successfully.
func Available() bool {
	l, err := getLib()
	return err == nil && l != nil
}

// LoadError returns any initialization error if snipglyph_native.dll could not load.
func LoadError() error {
	_, err := getLib()
	return err
}

func getLib() (*lib, error) {
	loadOnce.Do(func() {
		loaded, loadErr = openLib()
	})
	return loaded, loadErr
}

func findDLLPath() (string, error) {
	const dllName = "snipglyph_native.dll"
	if env := os.Getenv("SNIPGLYPH_NATIVE_DLL"); env != "" {
		if _, err := os.Stat(env); err == nil {
			return filepath.Abs(env)
		}
	}
	var candidates []string
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(exeDir, dllName),
			filepath.Join(exeDir, "bin", dllName),
		)
	}
	if wd, err := os.Getwd(); err == nil {
		dir := wd
		for i := 0; i < 5; i++ {
			candidates = append(candidates,
				filepath.Join(dir, "bin", dllName),
				filepath.Join(dir, "native", "snipglyph_native", "target", "release", dllName),
				filepath.Join(dir, "native", "snipglyph_native", "target", "debug", dllName),
			)
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return filepath.Abs(c)
		}
	}
	return "", ErrUnavailable
}

func openLib() (*lib, error) {
	dllPath, err := findDLLPath()
	if err != nil {
		return nil, err
	}
	const flags = windows.LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR | windows.LOAD_LIBRARY_SEARCH_SYSTEM32
	h, err := windows.LoadLibraryEx(dllPath, 0, flags)
	if err != nil {
		return nil, fmt.Errorf("%w: LoadLibraryEx(%s): %v", ErrUnavailable, dllPath, err)
	}
	proc := func(name string) (uintptr, error) {
		p, err := windows.GetProcAddress(h, name)
		if err != nil {
			return 0, fmt.Errorf("missing export %s: %w", name, err)
		}
		return p, nil
	}
	l := &lib{handle: h}
	exports := []struct {
		name string
		dst  *uintptr
	}{
		{"sg_abi_version", &l.abiVersion},
		{"sg_free", &l.free},
		{"sg_last_error", &l.lastError},
		{"sg_math_is_formula", &l.mathIsFormula},
		{"sg_math_to_svg", &l.mathToSVG},
		{"sg_math_to_bgra", &l.mathToBGRA},
		{"sg_math_convert", &l.mathConvert},
		{"sg_markdown_to_html", &l.markdownToHTML},
		{"sg_html_create", &l.htmlCreate},
		{"sg_html_destroy", &l.htmlDestroy},
		{"sg_html_measure", &l.htmlMeasure},
		{"sg_html_render_bgra", &l.htmlRenderBGRA},
		{"sg_html_pointer", &l.htmlPointer},
		{"sg_html_get_selected_text", &l.htmlSelectedText},
		{"sg_html_get_plain_text", &l.htmlPlainText},
		{"sg_svg_to_bgra", &l.svgToBGRA},
		{"sg_barcode_decode_bgra", &l.barcodeDecodeBGRA},
		{"sg_encode_webp_bgra", &l.encodeWebPBGRA},
		{"sg_gif_begin", &l.gifBegin},
		{"sg_gif_add_frame_bgra", &l.gifAddFrameBGRA},
		{"sg_gif_finish", &l.gifFinish},
		{"sg_gif_abort", &l.gifAbort},
	}
	for _, ex := range exports {
		p, err := proc(ex.name)
		if err != nil {
			_ = windows.FreeLibrary(h)
			return nil, err
		}
		*ex.dst = p
	}
	ver, _, _ := syscall.SyscallN(l.abiVersion)
	if uint32(ver) != expectedABIVersion {
		_ = windows.FreeLibrary(h)
		return nil, fmt.Errorf("snipglyph_native ABI mismatch: got %d want %d", ver, expectedABIVersion)
	}
	return l, nil
}

func (l *lib) takeBytes(ptr *byte, n uintptr) []byte {
	if ptr == nil || n == 0 {
		return nil
	}
	defer syscall.SyscallN(l.free, uintptr(unsafe.Pointer(ptr)), n)
	src := unsafe.Slice(ptr, int(n))
	out := make([]byte, len(src))
	copy(out, src)
	return out
}

func (l *lib) errFrom(op string, code uintptr) error {
	var ptr *byte
	var n uintptr
	syscall.SyscallN(l.lastError, uintptr(unsafe.Pointer(&ptr)), uintptr(unsafe.Pointer(&n)))
	msg := string(l.takeBytes(ptr, n))
	if msg == "" {
		return fmt.Errorf("native %s failed (code=%d)", op, int32(code))
	}
	return fmt.Errorf("native %s: %s", op, msg)
}

func slicePtrLen(b []byte) (uintptr, uintptr) {
	if len(b) == 0 {
		return 0, 0
	}
	return uintptr(unsafe.Pointer(&b[0])), uintptr(len(b))
}

func strPtrLen(s string) (uintptr, uintptr) {
	if len(s) == 0 {
		return 0, 0
	}
	return uintptr(unsafe.Pointer(unsafe.StringData(s))), uintptr(len(s))
}

func boolU32(b bool) uintptr {
	if b {
		return 1
	}
	return 0
}

// ---------- Formula Engine ----------

// IsFormula reports whether text is a recognizable LaTeX math formula.
func IsFormula(text string) bool {
	l, err := getLib()
	if err != nil {
		return false
	}
	p, n := strPtrLen(text)
	r, _, _ := syscall.SyscallN(l.mathIsFormula, p, n)
	runtime.KeepAlive(text)
	return int32(r) == 1
}

// MathToSVG renders a LaTeX formula into a self-contained path-only SVG document.
func MathToSVG(latex string, displayMode bool, fontSizePx uint32, colorRGBA uint32) (string, error) {
	l, err := getLib()
	if err != nil {
		return "", err
	}
	p, n := strPtrLen(latex)
	var outPtr *byte
	var outLen uintptr
	r, _, _ := syscall.SyscallN(
		l.mathToSVG,
		p, n,
		boolU32(displayMode),
		uintptr(fontSizePx),
		uintptr(colorRGBA),
		uintptr(unsafe.Pointer(&outPtr)),
		uintptr(unsafe.Pointer(&outLen)),
	)
	runtime.KeepAlive(latex)
	if int32(r) != 0 {
		return "", l.errFrom("math_to_svg", r)
	}
	return string(l.takeBytes(outPtr, outLen)), nil
}

// MathToBGRA renders a LaTeX formula into a premultiplied BGRA8888 bitmap.
func MathToBGRA(latex string, displayMode bool, fontSizePx uint32, dpiScale float32, colorRGBA uint32) (BGRAImage, error) {
	l, err := getLib()
	if err != nil {
		return BGRAImage{}, err
	}
	p, n := strPtrLen(latex)
	var outW, outH uint32
	var outPtr *byte
	var outLen uintptr
	scaleX100 := uint32(dpiScale * 100)
	if scaleX100 == 0 {
		scaleX100 = 100
	}
	r, _, _ := syscall.SyscallN(
		l.mathToBGRA,
		p, n,
		boolU32(displayMode),
		uintptr(fontSizePx),
		uintptr(scaleX100),
		uintptr(colorRGBA),
		uintptr(unsafe.Pointer(&outW)),
		uintptr(unsafe.Pointer(&outH)),
		uintptr(unsafe.Pointer(&outPtr)),
		uintptr(unsafe.Pointer(&outLen)),
	)
	runtime.KeepAlive(latex)
	if int32(r) != 0 {
		return BGRAImage{}, l.errFrom("math_to_bgra", r)
	}
	return BGRAImage{
		Width:  int(outW),
		Height: int(outH),
		Pix:    l.takeBytes(outPtr, outLen),
	}, nil
}

// ConvertMath converts LaTeX to MathML, Word OMML, Typst, or AsciiMath.
func ConvertMath(latex string, target MathFormat, displayMode bool) (string, error) {
	l, err := getLib()
	if err != nil {
		return "", err
	}
	p, n := strPtrLen(latex)
	var outPtr *byte
	var outLen uintptr
	r, _, _ := syscall.SyscallN(
		l.mathConvert,
		p, n,
		uintptr(target),
		boolU32(displayMode),
		uintptr(unsafe.Pointer(&outPtr)),
		uintptr(unsafe.Pointer(&outLen)),
	)
	runtime.KeepAlive(latex)
	if int32(r) != 0 {
		return "", l.errFrom("math_convert", r)
	}
	return string(l.takeBytes(outPtr, outLen)), nil
}

// ---------- HTML & Markdown Engine (Blitz 0.3) ----------

// MarkdownToHTML converts Markdown (optionally rendering $...$/$$...$$ via RaTeX SVG) to styled HTML.
func MarkdownToHTML(md string, renderMathSVG, darkMode bool) (string, error) {
	l, err := getLib()
	if err != nil {
		return "", err
	}
	p, n := strPtrLen(md)
	var outPtr *byte
	var outLen uintptr
	r, _, _ := syscall.SyscallN(
		l.markdownToHTML,
		p, n,
		boolU32(renderMathSVG),
		boolU32(darkMode),
		uintptr(unsafe.Pointer(&outPtr)),
		uintptr(unsafe.Pointer(&outLen)),
	)
	runtime.KeepAlive(md)
	if int32(r) != 0 {
		return "", l.errFrom("markdown_to_html", r)
	}
	return string(l.takeBytes(outPtr, outLen)), nil
}

// HTMLSession wraps a live Blitz DOM document for rendering and interactive text selection.
type HTMLSession struct {
	l      *lib
	handle uint64
}

// NewHTMLSession creates a Blitz document from raw HTML or Markdown.
func NewHTMLSession(content string, isMarkdown bool, maxWidthPx uint32, dpiScale float32, darkMode bool) (*HTMLSession, error) {
	l, err := getLib()
	if err != nil {
		return nil, err
	}
	p, n := strPtrLen(content)
	scaleX100 := uint32(dpiScale * 100)
	if scaleX100 == 0 {
		scaleX100 = 100
	}
	var handle uint64
	r, _, _ := syscall.SyscallN(
		l.htmlCreate,
		p, n,
		boolU32(isMarkdown),
		uintptr(maxWidthPx),
		uintptr(scaleX100),
		boolU32(darkMode),
		uintptr(unsafe.Pointer(&handle)),
	)
	runtime.KeepAlive(content)
	if int32(r) != 0 {
		return nil, l.errFrom("html_create", r)
	}
	return &HTMLSession{l: l, handle: handle}, nil
}

// Close frees the underlying Blitz document.
func (s *HTMLSession) Close() error {
	if s == nil || s.handle == 0 {
		return nil
	}
	h := s.handle
	s.handle = 0
	r, _, _ := syscall.SyscallN(s.l.htmlDestroy, uintptr(h))
	if int32(r) != 0 {
		return s.l.errFrom("html_destroy", r)
	}
	return nil
}

// Measure computes the document's laid-out physical pixel dimensions for maxWidthPx.
func (s *HTMLSession) Measure(maxWidthPx uint32, dpiScale float32) (widthPx, heightPx int, err error) {
	if s == nil || s.handle == 0 {
		return 0, 0, errors.New("closed html session")
	}
	scaleX100 := uint32(dpiScale * 100)
	if scaleX100 == 0 {
		scaleX100 = 100
	}
	var w, h uint32
	r, _, _ := syscall.SyscallN(
		s.l.htmlMeasure,
		uintptr(s.handle),
		uintptr(maxWidthPx),
		uintptr(scaleX100),
		uintptr(unsafe.Pointer(&w)),
		uintptr(unsafe.Pointer(&h)),
	)
	if int32(r) != 0 {
		return 0, 0, s.l.errFrom("html_measure", r)
	}
	return int(w), int(h), nil
}

// RenderBGRA rasterizes the Blitz viewport to premultiplied BGRA8888 pixels.
func (s *HTMLSession) RenderBGRA(widthPx, heightPx uint32, scrollYPx int32) (BGRAImage, error) {
	if s == nil || s.handle == 0 {
		return BGRAImage{}, errors.New("closed html session")
	}
	var outW, outH uint32
	var outPtr *byte
	var outLen uintptr
	r, _, _ := syscall.SyscallN(
		s.l.htmlRenderBGRA,
		uintptr(s.handle),
		uintptr(widthPx),
		uintptr(heightPx),
		uintptr(scrollYPx),
		uintptr(unsafe.Pointer(&outW)),
		uintptr(unsafe.Pointer(&outH)),
		uintptr(unsafe.Pointer(&outPtr)),
		uintptr(unsafe.Pointer(&outLen)),
	)
	if int32(r) != 0 {
		return BGRAImage{}, s.l.errFrom("html_render_bgra", r)
	}
	return BGRAImage{
		Width:  int(outW),
		Height: int(outH),
		Pix:    s.l.takeBytes(outPtr, outLen),
	}, nil
}

// Pointer forwards a pointer event (physical pixels) for Blitz native text selection.
func (s *HTMLSession) Pointer(kind PointerKind, xPx, yPx int32, buttonsMask, modsMask uint32) error {
	if s == nil || s.handle == 0 {
		return errors.New("closed html session")
	}
	r, _, _ := syscall.SyscallN(
		s.l.htmlPointer,
		uintptr(s.handle),
		uintptr(kind),
		uintptr(xPx),
		uintptr(yPx),
		uintptr(buttonsMask),
		uintptr(modsMask),
	)
	if int32(r) != 0 {
		return s.l.errFrom("html_pointer", r)
	}
	return nil
}

// SelectedText returns the currently selected text in the Blitz DOM.
func (s *HTMLSession) SelectedText() (string, error) {
	if s == nil || s.handle == 0 {
		return "", errors.New("closed html session")
	}
	var outPtr *byte
	var outLen uintptr
	r, _, _ := syscall.SyscallN(
		s.l.htmlSelectedText,
		uintptr(s.handle),
		uintptr(unsafe.Pointer(&outPtr)),
		uintptr(unsafe.Pointer(&outLen)),
	)
	if int32(r) != 0 {
		return "", s.l.errFrom("html_get_selected_text", r)
	}
	return string(s.l.takeBytes(outPtr, outLen)), nil
}

// PlainText returns the stripped plain-text version of the document.
func (s *HTMLSession) PlainText() (string, error) {
	if s == nil || s.handle == 0 {
		return "", errors.New("closed html session")
	}
	var outPtr *byte
	var outLen uintptr
	r, _, _ := syscall.SyscallN(
		s.l.htmlPlainText,
		uintptr(s.handle),
		uintptr(unsafe.Pointer(&outPtr)),
		uintptr(unsafe.Pointer(&outLen)),
	)
	if int32(r) != 0 {
		return "", s.l.errFrom("html_get_plain_text", r)
	}
	return string(s.l.takeBytes(outPtr, outLen)), nil
}

// ---------- General SVG Rasterizer (resvg 0.50) ----------

// SVGToBGRA rasterizes SVG bytes into premultiplied BGRA8888 pixels.
func SVGToBGRA(svg []byte, targetW, targetH uint32, scale float32) (BGRAImage, error) {
	l, err := getLib()
	if err != nil {
		return BGRAImage{}, err
	}
	p, n := slicePtrLen(svg)
	scaleX100 := uint32(scale * 100)
	if scaleX100 == 0 {
		scaleX100 = 100
	}
	var outW, outH uint32
	var outPtr *byte
	var outLen uintptr
	r, _, _ := syscall.SyscallN(
		l.svgToBGRA,
		p, n,
		uintptr(targetW),
		uintptr(targetH),
		uintptr(scaleX100),
		uintptr(unsafe.Pointer(&outW)),
		uintptr(unsafe.Pointer(&outH)),
		uintptr(unsafe.Pointer(&outPtr)),
		uintptr(unsafe.Pointer(&outLen)),
	)
	runtime.KeepAlive(svg)
	if int32(r) != 0 {
		return BGRAImage{}, l.errFrom("svg_to_bgra", r)
	}
	return BGRAImage{
		Width:  int(outW),
		Height: int(outH),
		Pix:    l.takeBytes(outPtr, outLen),
	}, nil
}

// ---------- Industrial Barcodes & QR (rxing 0.9) ----------

// DecodeBarcodesBGRA decodes QR codes and/or 20+ industrial barcodes from BGRA pixels.
func DecodeBarcodesBGRA(bgra []byte, width, height int, qrOnly bool) ([]BarcodeHit, error) {
	l, err := getLib()
	if err != nil {
		return nil, err
	}
	if width <= 0 || height <= 0 || len(bgra) < width*height*4 {
		return nil, errors.New("invalid BGRA dimensions")
	}
	p, _ := slicePtrLen(bgra)
	var outPtr *byte
	var outLen uintptr
	r, _, _ := syscall.SyscallN(
		l.barcodeDecodeBGRA,
		p,
		uintptr(uint32(width)),
		uintptr(uint32(height)),
		boolU32(qrOnly),
		uintptr(unsafe.Pointer(&outPtr)),
		uintptr(unsafe.Pointer(&outLen)),
	)
	runtime.KeepAlive(bgra)
	if int32(r) != 0 {
		return nil, l.errFrom("barcode_decode_bgra", r)
	}
	raw := l.takeBytes(outPtr, outLen)
	var hits []BarcodeHit
	if err := json.Unmarshal(raw, &hits); err != nil {
		return nil, fmt.Errorf("barcode json decode: %w", err)
	}
	return hits, nil
}

// ---------- WebP & Animated GIF Encoders ----------

// EncodeWebPBGRA encodes BGRA pixels to WebP (quality >= 100 = lossless, 1..99 = lossy).
func EncodeWebPBGRA(bgra []byte, width, height int, quality int, exif []byte) ([]byte, error) {
	l, err := getLib()
	if err != nil {
		return nil, err
	}
	if width <= 0 || height <= 0 || len(bgra) < width*height*4 {
		return nil, errors.New("invalid BGRA dimensions")
	}
	p, _ := slicePtrLen(bgra)
	ep, en := slicePtrLen(exif)
	if quality < 1 {
		quality = 1
	}
	if quality > 100 {
		quality = 100
	}
	var outPtr *byte
	var outLen uintptr
	r, _, _ := syscall.SyscallN(
		l.encodeWebPBGRA,
		p,
		uintptr(uint32(width)),
		uintptr(uint32(height)),
		uintptr(uint32(quality)),
		ep, en,
		uintptr(unsafe.Pointer(&outPtr)),
		uintptr(unsafe.Pointer(&outLen)),
	)
	runtime.KeepAlive(bgra)
	runtime.KeepAlive(exif)
	if int32(r) != 0 {
		return nil, l.errFrom("encode_webp_bgra", r)
	}
	return l.takeBytes(outPtr, outLen), nil
}

// GIFEncoder streams BGRA frames into a quantized animated GIF.
type GIFEncoder struct {
	l      *lib
	handle uint64
}

// NewGIFEncoder starts a streaming animated GIF (repeatCount=0 loops forever).
func NewGIFEncoder(width, height int, repeatCount uint32) (*GIFEncoder, error) {
	l, err := getLib()
	if err != nil {
		return nil, err
	}
	var handle uint64
	r, _, _ := syscall.SyscallN(
		l.gifBegin,
		uintptr(uint32(width)),
		uintptr(uint32(height)),
		uintptr(repeatCount),
		uintptr(unsafe.Pointer(&handle)),
	)
	if int32(r) != 0 {
		return nil, l.errFrom("gif_begin", r)
	}
	return &GIFEncoder{l: l, handle: handle}, nil
}

// AddFrameBGRA appends a frame (delayCS in 10ms ticks, speed 1..30 where 10 is balanced).
func (g *GIFEncoder) AddFrameBGRA(bgra []byte, delayCS, speed uint32) error {
	if g == nil || g.handle == 0 {
		return errors.New("closed gif encoder")
	}
	p, n := slicePtrLen(bgra)
	r, _, _ := syscall.SyscallN(
		g.l.gifAddFrameBGRA,
		uintptr(g.handle),
		p, n,
		uintptr(delayCS),
		uintptr(speed),
	)
	runtime.KeepAlive(bgra)
	if int32(r) != 0 {
		return g.l.errFrom("gif_add_frame_bgra", r)
	}
	return nil
}

// Finish flushes and returns the complete GIF file bytes.
func (g *GIFEncoder) Finish() ([]byte, error) {
	if g == nil || g.handle == 0 {
		return nil, errors.New("closed gif encoder")
	}
	h := g.handle
	g.handle = 0
	var outPtr *byte
	var outLen uintptr
	r, _, _ := syscall.SyscallN(
		g.l.gifFinish,
		uintptr(h),
		uintptr(unsafe.Pointer(&outPtr)),
		uintptr(unsafe.Pointer(&outLen)),
	)
	if int32(r) != 0 {
		return nil, g.l.errFrom("gif_finish", r)
	}
	return g.l.takeBytes(outPtr, outLen), nil
}

// Abort releases an unfinished GIF encoder session.
func (g *GIFEncoder) Abort() {
	if g == nil || g.handle == 0 {
		return
	}
	h := g.handle
	g.handle = 0
	syscall.SyscallN(g.l.gifAbort, uintptr(h))
}
