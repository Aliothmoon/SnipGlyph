//go:build windows && cgo

package ocr

import _ "embed"

// Staged by build.py (packed and gzipped from native/snipglyph_ocr/models.json).
// Embedding here rather than via Rust include_bytes! keeps libsnipglyph_ocr.rlib
// under 1 MiB, keeps 6+ MiB out of LLVM Fat LTO, and avoids linking OCR models
// into unrelated Go test binaries.

//go:embed embedded/det.onnx.gz
var embeddedDetONNX []byte

//go:embed embedded/rec.onnx.gz
var embeddedRecONNX []byte

//go:embed embedded/dict.gz
var embeddedDict []byte
