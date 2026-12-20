package ocr

import (
	"encoding/json"
	"fmt"
	"strings"

	"SnipGlyph/internal/native"
)

// Engine choices for WorkerOptions.Engine (config "ocr.engine").
const (
	// EngineAuto uses OneOCR when it loads and the built-in engine otherwise.
	EngineAuto = "auto"
	// EngineOneOCR uses only OneOCR.
	EngineOneOCR = "oneocr"
	// EngineBuiltin uses only the built-in PP-OCRv6 engine.
	EngineBuiltin = "builtin"
)

// NormalizeEngine maps a configured engine name to one of the Engine
// constants; empty or unknown names mean EngineAuto.
func NormalizeEngine(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case EngineOneOCR:
		return EngineOneOCR
	case EngineBuiltin:
		return EngineBuiltin
	}
	return EngineAuto
}

// BuiltinVersion names the built-in engine's models, e.g. "PP-OCRv6", or is
// "" when this build has no built-in engine (CGO_ENABLED=0).
func BuiltinVersion() string { return native.OCRVersion() }

// builtin is the PaddleOCR PP-OCRv6 engine linked into SnipGlyph: slower
// than OneOCR and limited to Chinese, Japanese, English and Latin-script
// text, but present on every machine.
type builtin struct{ e *native.OCREngine }

func openBuiltin() (*builtin, error) {
	if BuiltinVersion() == "" || len(embeddedDetONNX) == 0 || len(embeddedRecONNX) == 0 || len(embeddedDictTxt) == 0 {
		return nil, &Error{Code: ErrCodeBuiltinUnavailable}
	}
	e, err := native.OpenOCR(embeddedDetONNX, embeddedRecONNX, embeddedDictTxt, 0)
	if err != nil {
		return nil, wrapErr(ErrCodeBuiltin, "", err)
	}
	return &builtin{e: e}, nil
}

// RecognizeRaw runs OCR on img and returns the raw UTF-8 JSON for ocr.Result,
// letting ServeWorkerWith forward it over IPC without an extra Unmarshal+Marshal.
func (b *builtin) RecognizeRaw(img Image) ([]byte, error) {
	if img.Width <= 0 || img.Height <= 0 || len(img.Pix) != img.Width*img.Height*4 {
		return nil, fmt.Errorf("invalid image %dx%d with %d bytes", img.Width, img.Height, len(img.Pix))
	}
	return b.e.Recognize(img.Pix, img.Width, img.Height)
}

// Recognize runs OCR on img; boxes refer to img.
func (b *builtin) Recognize(img Image) (Result, error) {
	data, err := b.RecognizeRaw(img)
	if err != nil {
		return Result{}, err
	}
	var res Result
	if err := json.Unmarshal(data, &res); err != nil {
		return Result{}, fmt.Errorf("decode built-in OCR result: %w", err)
	}
	postprocess(&res)
	return res, nil
}

func (b *builtin) Close() { _ = b.e.Close() }
