//go:build windows && !cgo

package native

import (
	"bytes"
	"compress/zlib"
	"io"
)

// Available reports false when built with CGO_ENABLED=0 (without static libsnipglyph_native.a).
func Available() bool { return false }

// LoadError returns ErrUnavailable when built without CGO static linking.
func LoadError() error { return ErrUnavailable }

func IsFormula(string) bool { return false }

func MathToSVG(string, bool, uint32, uint32) (string, error) {
	return "", ErrUnavailable
}

func MathToBGRA(string, bool, uint32, float32, uint32) (BGRAImage, error) {
	return BGRAImage{}, ErrUnavailable
}

func ConvertMath(string, MathFormat, bool) (string, error) {
	return "", ErrUnavailable
}

func MarkdownToHTML(string, bool, bool) (string, error) {
	return "", ErrUnavailable
}

type HTMLSession struct{}

func NewHTMLSession(string, bool, uint32, float32, bool) (*HTMLSession, error) {
	return nil, ErrUnavailable
}

func (*HTMLSession) Close() error                              { return nil }
func (*HTMLSession) Measure(uint32, float32) (int, int, error) { return 0, 0, ErrUnavailable }
func (*HTMLSession) RenderBGRA(uint32, uint32, int32) (BGRAImage, error) {
	return BGRAImage{}, ErrUnavailable
}
func (*HTMLSession) Pointer(PointerKind, int32, int32, uint32, uint32) error { return ErrUnavailable }
func (*HTMLSession) SelectedText() (string, error)                           { return "", ErrUnavailable }
func (*HTMLSession) HitText(int32, int32) (bool, error)                      { return false, ErrUnavailable }
func (*HTMLSession) SelectAll() error                                        { return ErrUnavailable }
func (*HTMLSession) SetSelectionColor(uint32) error                          { return ErrUnavailable }
func (*HTMLSession) SelectWordAt(int32, int32) (bool, error)                 { return false, ErrUnavailable }
func (*HTMLSession) PlainText() (string, error)                              { return "", ErrUnavailable }

func SVGToBGRA([]byte, uint32, uint32, float32) (BGRAImage, error) {
	return BGRAImage{}, ErrUnavailable
}

func DecodeBarcodesBGRA([]byte, int, int, bool) ([]BarcodeHit, error) {
	return nil, ErrUnavailable
}

func EncodeWebPBGRA([]byte, int, int, int, []byte) ([]byte, error) {
	return nil, ErrUnavailable
}

type GIFEncoder struct{}

func NewGIFEncoder(int, int, uint32) (*GIFEncoder, error) { return nil, ErrUnavailable }
func (*GIFEncoder) AddFrameBGRA([]byte, uint32) error     { return ErrUnavailable }
func (*GIFEncoder) Finish() ([]byte, error)               { return nil, ErrUnavailable }
func (*GIFEncoder) Abort()                                {}

func ProbeImage([]byte) (ImageMeta, []byte, error) {
	return ImageMeta{}, nil, ErrUnavailable
}

func DecodeImageBGRA([]byte, uint32, uint32) (BGRAImage, ImageMeta, []byte, error) {
	return BGRAImage{}, ImageMeta{}, nil, ErrUnavailable
}

func DecodeImageRGBA([]byte) ([]byte, int, int, error) { return nil, 0, 0, ErrUnavailable }

type AnimDecoder struct{ Info AnimInfo }

func OpenAnim([]byte) (*AnimDecoder, error)        { return nil, ErrUnavailable }
func (*AnimDecoder) NextFrame() (AnimFrame, error) { return AnimFrame{}, ErrUnavailable }
func (*AnimDecoder) Seek(int) (AnimFrame, error)   { return AnimFrame{}, ErrUnavailable }
func (*AnimDecoder) Close()                        {}

type SVGDocument struct {
	Width  float32
	Height float32
}

func OpenSVG([]byte) (*SVGDocument, error) { return nil, ErrUnavailable }
func (*SVGDocument) RenderViewport(int, int, float32, float32, float32) (BGRAImage, error) {
	return BGRAImage{}, ErrUnavailable
}
func (*SVGDocument) Close() {}

func ApplyICCBGRA([]byte, []byte, []byte) ([]byte, error) { return nil, ErrUnavailable }

func EncodeImageRGBA([]byte, int, int, ExportParams, []byte, []byte) ([]byte, error) {
	return nil, ErrUnavailable
}

func EncodePNG([]byte, int, int, int, bool, int) ([]byte, error) { return nil, ErrUnavailable }

func ZlibPack(dst, src []byte, level int) ([]byte, error) {
	buf := bytes.NewBuffer(dst[:0])
	zw, err := zlib.NewWriterLevel(buf, min(level, zlib.BestCompression))
	if err != nil {
		return nil, err
	}
	if _, err := zw.Write(src); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func ZlibUnpack(dst, src []byte) error {
	zr, err := zlib.NewReader(bytes.NewReader(src))
	if err != nil {
		return err
	}
	_, err = io.ReadFull(zr, dst)
	return err
}

type RowEncoder struct{}

func NewRowEncoder(bool, int, int, int) (*RowEncoder, error) { return nil, ErrUnavailable }
func (*RowEncoder) Write([]byte) ([]byte, error)             { return nil, ErrUnavailable }
func (*RowEncoder) Close()                                   {}

func OptimizePNG([]byte, uint8, bool, string, uint32) ([]byte, error) {
	return nil, ErrUnavailable
}

func ResizeRGBA([]byte, int, int, int, int, ResizeFilter) ([]byte, error) {
	return nil, ErrUnavailable
}

func DominantPaletteRGBA([]byte, int, int, uint8) ([][3]uint8, error) {
	return nil, ErrUnavailable
}

type OCREngine struct{}

func OpenOCR([]byte, []byte, []byte, int) (*OCREngine, error) { return nil, ErrUnavailable }
func (*OCREngine) Recognize([]byte, int, int) ([]byte, error) { return nil, ErrUnavailable }
func (*OCREngine) Close() error                               { return nil }
func OCRVersion() string                                      { return "" }
